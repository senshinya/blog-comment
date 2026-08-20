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

	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/comment"
	"github.com/senshinya/blog-comment/internal/config"
	"github.com/senshinya/blog-comment/internal/httpapi"
	"github.com/senshinya/blog-comment/internal/store"
)

func runServe(ctx context.Context, _ []string, _ io.Writer) error {
	cfg, err := config.FromEnv()
	if err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(log)

	st, err := store.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()
	if cfg.AutoMigrate {
		if err := st.Migrate(ctx); err != nil {
			return err
		}
	}

	sessions := auth.NewSessions(st, cfg.CookieSecure, cfg.OwnerGitHubID)
	gh := auth.NewGitHub(auth.GitHubConfig{
		ClientID: cfg.GitHubClientID, ClientSecret: cfg.GitHubClientSecret,
		BaseURL: cfg.GitHubBaseURL, APIBaseURL: cfg.GitHubAPIBaseURL,
		PublicURL: cfg.PublicURL, SiteOrigin: cfg.SiteOrigin,
		Secret: cfg.SessionSecret, CookieSecure: cfg.CookieSecure,
	}, st, sessions)
	svc := comment.NewService(st, comment.NopNotifier{}, cfg.OwnerGitHubID)
	router := httpapi.NewRouter(httpapi.Deps{
		Cfg: cfg, Store: st, Sessions: sessions, GitHub: gh, Comments: svc, Log: log, Version: version,
	})

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go sessionJanitor(ctx, st, log)

	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
	log.Info("blog-comment 启动", "addr", cfg.ListenAddr, "version", version, "env", cfg.Env)
	if cfg.OwnerEmail == "" {
		log.Warn("OWNER_EMAIL 未设置，博主通知已关闭")
	}

	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("HTTP 服务退出: %w", err)
		}
		return nil
	case <-ctx.Done():
		log.Info("收到退出信号，开始优雅关闭")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}

// sessionJanitor 启动时和之后每天清理一次过期会话。Plan 2 的 outbox worker 落地后可并入。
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
