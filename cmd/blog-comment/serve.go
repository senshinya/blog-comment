package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/senshinya/blog-comment/internal/admin"
	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/comment"
	"github.com/senshinya/blog-comment/internal/config"
	"github.com/senshinya/blog-comment/internal/httpapi"
	"github.com/senshinya/blog-comment/internal/notify"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/translation"
)

// buildNotify 组装通知链路：SMTP 发送器 → worker → 事务内入队并在提交后唤醒 worker 的 Notifier。
func buildNotify(cfg *config.Config, st *store.Store, log *slog.Logger) (*notify.Notifier, *notify.Worker) {
	worker := notify.NewWorker(st, notify.NewSMTPSender(cfg.SMTP), log)
	notifier := notify.NewNotifier(notify.Config{
		OwnerEmail: cfg.OwnerEmail, OwnerGitHubID: cfg.OwnerGitHubID,
		SiteOrigin: cfg.SiteOrigin, PublicURL: cfg.PublicURL, Secret: cfg.SessionSecret,
	}, worker.Wake)
	return notifier, worker
}

func githubConfig(cfg *config.Config, log *slog.Logger) auth.GitHubConfig {
	return auth.GitHubConfig{
		ClientID: cfg.GitHubClientID, ClientSecret: cfg.GitHubClientSecret,
		BaseURL: cfg.GitHubBaseURL, APIBaseURL: cfg.GitHubAPIBaseURL,
		PublicURL: cfg.PublicURL, SiteOrigin: cfg.SiteOrigin, OwnerGitHubID: cfg.OwnerGitHubID,
		SiteOrigins: cfg.SiteOrigins(),
		Secret:      cfg.SessionSecret, CookieSecure: cfg.CookieSecure, Logger: log,
	}
}

func buildAdminService(st *store.Store, buildVersion string, startedAt time.Time, githubTokenAvailable bool, wake func()) *admin.Service {
	return &admin.Service{
		Store: st, Version: buildVersion, StartedAt: startedAt,
		GitHubTokenAvailable: githubTokenAvailable, Wake: wake,
	}
}

func runServe(ctx context.Context, _ []string, _ io.Writer) error {
	startedAt := time.Now()
	cfg, err := config.FromEnv()
	if err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(log)

	st, err := openCommandDatabase(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()
	if cfg.AutoMigrate {
		if err := st.Migrate(ctx); err != nil {
			return err
		}
	}

	sessions := auth.NewSessionsWithSameSite(st, cfg.CookieSecure, cfg.CookieSameSite, cfg.OwnerGitHubID)
	gh := auth.NewGitHub(githubConfig(cfg, log), st, sessions)
	notifier, worker := buildNotify(cfg, st, log)
	svc := comment.NewService(st, notifier, cfg.OwnerGitHubID, cfg.PublicURL, cfg.SessionSecret)
	systemCheckers := map[admin.CheckKind]admin.Checker{
		admin.CheckDatabase: admin.NewDatabaseChecker(st),
		admin.CheckSMTP:     notify.NewSMTPSender(cfg.SMTP),
	}
	executors := map[string]admin.Executor{
		"rerender": admin.NewRerenderExecutor(st),
	}
	if cfg.GitHubToken != "" {
		githubChecker, err := admin.NewGitHubChecker(cfg.GitHubToken, cfg.GitHubGraphQLURL)
		if err != nil {
			return err
		}
		systemCheckers[admin.CheckGitHub] = githubChecker
		importExecutor, err := admin.NewImportExecutor(st, cfg.GitHubToken, cfg.GitHubGraphQLURL, cfg.SiteOrigin, log)
		if err != nil {
			return err
		}
		executors["import_giscus"] = importExecutor
	}
	runner := admin.NewRunner(st, executors, log)
	adminSvc := buildAdminService(st, version, startedAt, cfg.GitHubToken != "", runner.Wake)
	systemSvc := admin.NewSystemService(admin.SystemServiceConfig{
		Store: st, Version: version, StartedAt: startedAt,
		SiteOrigin: cfg.SiteOrigin, PublicURL: cfg.PublicURL,
		Configured: admin.SystemConfigured{
			Database: cfg.DatabaseURL != "",
			SMTP: cfg.SMTP.Host != "" && cfg.SMTP.Port > 0 && cfg.SMTP.Username != "" &&
				cfg.SMTP.Password != "" && cfg.SMTP.From != "",
			GitHubImport: cfg.GitHubToken != "",
		},
		Checkers: systemCheckers, Log: log,
	})
	router := httpapi.NewRouter(httpapi.Deps{
		Cfg: cfg, Store: st, Sessions: sessions, GitHub: gh, Comments: svc,
		Admin: adminSvc, System: systemSvc, Log: log, Version: version,
	})

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	runtimeCtx, cancelRuntime := context.WithCancel(ctx)
	defer cancelRuntime()
	janitorDone := make(chan struct{})
	go func() {
		sessionJanitor(runtimeCtx, st, log)
		close(janitorDone)
	}()
	workerDone := make(chan struct{})
	go func() {
		worker.Run(runtimeCtx)
		close(workerDone)
	}()
	translationDone := make(chan struct{})
	go func() { translation.NewService(st, cfg.SessionSecret).Run(runtimeCtx, log); close(translationDone) }()
	runnerDone := make(chan struct{})
	go func() {
		runner.Run(runtimeCtx)
		close(runnerDone)
	}()
	backgroundGrace := worker.BatchTimeout
	if backgroundGrace < 10*time.Second {
		backgroundGrace = 10 * time.Second
	}
	waitBackground := func() {
		if !waitBackgroundLoops([]<-chan struct{}{runnerDone, workerDone, janitorDone, translationDone}, backgroundGrace) {
			log.Warn("等待后台任务超时，强制退出")
		}
	}

	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
	log.Info("blog-comment 启动", "addr", cfg.ListenAddr, "version", version, "env", cfg.Env)
	if cfg.OwnerEmail == "" {
		log.Warn("OWNER_EMAIL 未设置，博主通知已关闭")
	}

	select {
	case err := <-errCh:
		cancelRuntime()
		waitBackground()
		if !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("HTTP 服务退出: %w", err)
		}
		return nil
	case <-ctx.Done():
		log.Info("收到退出信号，开始优雅关闭")
		cancelRuntime()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := srv.Shutdown(shutdownCtx)
		waitBackground()
		return err
	}
}

func waitBackgroundLoops(done []<-chan struct{}, grace time.Duration) bool {
	if grace <= 0 {
		for _, ch := range done {
			select {
			case <-ch:
			default:
				return false
			}
		}
		return true
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	for _, ch := range done {
		select {
		case <-ch:
		case <-timer.C:
			return false
		}
	}
	return true
}

// sessionJanitor 启动时和之后每天清理一次过期会话。
func sessionJanitor(ctx context.Context, st *store.Store, log *slog.Logger) {
	run := func() {
		n, err := st.DeleteExpiredSessions(ctx, time.Now())
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return
			}
			log.Warn("清理过期会话失败", "err", err)
			return
		}
		if n > 0 {
			log.Info("清理过期会话", "count", n)
		}
	}
	run()
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}
