package httpapi

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/admin"
	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/comment"
	"github.com/senshinya/blog-comment/internal/config"
	"github.com/senshinya/blog-comment/internal/ratelimit"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/translation"
)

type Deps struct {
	Cfg          *config.Config
	Store        *store.Store
	Sessions     *auth.Sessions
	GitHub       *auth.GitHub
	Comments     *comment.Service
	Admin        *admin.Service
	System       *admin.SystemService
	Log          *slog.Logger
	Version      string
	AvatarClient *http.Client
	// ReactLimiter 为空时用默认的 60 次/分钟；测试可注入固定时钟的限速器。
	ReactLimiter *ratelimit.Limiter
	// PreviewLimiter 为空时用默认的 30 次/分钟；与发表评论限速相互独立。
	PreviewLimiter *ratelimit.Limiter
}

const (
	maxBodyBytes = 64 << 10
	// requestTimeout 是单个 API 请求的处理上限（设计文档 §10）。
	requestTimeout = 5 * time.Second
)

// NewRouter 组装中间件链与路由表。
func NewRouter(d Deps) *gin.Engine {
	if d.Log == nil {
		d.Log = slog.Default()
	}
	if d.Cfg.Development() {
		gin.SetMode(gin.DebugMode)
	} else {
		gin.SetMode(gin.ReleaseMode)
	}
	siteOrigins := d.Cfg.SiteOrigins()
	adminOrigins := []string{d.Cfg.PublicURL, d.Cfg.SiteOrigin}
	logoutOrigins := append([]string{d.Cfg.PublicURL}, siteOrigins...)
	r := gin.New()
	if err := r.SetTrustedProxies(d.Cfg.TrustedProxies); err != nil {
		d.Log.Error("TRUSTED_PROXIES 解析失败", "err", err)
	}
	r.Use(
		gin.CustomRecovery(func(c *gin.Context, err any) { writeError(c, fmt.Errorf("panic: %v", err)) }),
		RequestID(),
		Logger(d.Log),
		SecurityHeaders(),
		SiteCORS(d.Cfg.SiteOrigin, d.Cfg.TrustedSiteOrigins, adminOrigins),
		MaxBody(maxBodyBytes),
	)
	// 指纹资源可公开长期缓存，必须在 session middleware 前注册，避免缓存 Set-Cookie。
	registerAdminAssets(r)
	registerAvatar(r, d)

	// 退订链接来自邮件客户端：无 Origin、无会话依赖；GET 供人点，POST 供一键退订。
	r.GET("/unsubscribe", Timeout(requestTimeout), unsubscribe(d))
	r.POST("/unsubscribe", Timeout(requestTimeout), unsubscribe(d))
	registerPublicReads(r, d)

	// Gin 在注册路由时固化中间件链；后续路由继续解析会话，退订路由不会续期或清理 cookie。
	r.Use(d.Sessions.Middleware())

	r.GET("/healthz", healthz(d))
	r.GET("/auth/github/login", d.GitHub.Login)
	r.GET("/auth/github/callback", d.GitHub.Callback)
	// /auth/github/* 不加 Timeout：GitHub 往返自带 10s 客户端超时；/healthz 自己有 2s。
	r.POST("/auth/logout", Timeout(requestTimeout), CheckOrigins(logoutOrigins...), d.Sessions.LogoutHandler)

	registerAdminPages(r, d)

	api := r.Group("/api", NoStore())
	publicAPI := api.Group("", Timeout(requestTimeout), DowngradeOwnerOrigins(d.Cfg.TrustedSiteOrigins...), CheckOrigins(siteOrigins...))
	registerAPI(publicAPI, d)
	adminAPI := api.Group("/admin", CheckBrowserOrigins(adminOrigins...), CheckOrigins(adminOrigins...), RequireOwner())
	adminAPI.Use(func(c *gin.Context) {
		timeout := requestTimeout
		if c.FullPath() == "/api/admin/translation/check" {
			timeout = 25 * time.Second
		}
		Timeout(timeout)(c)
	})
	registerAdminAPI(adminAPI, d)

	if d.Cfg.Development() {
		registerDev(r)
	}
	return r
}

// registerAPI 挂载 /api 下的路由；后续任务逐步填充。
func registerAPI(api *gin.RouterGroup, d Deps) {
	reactLimiter := d.ReactLimiter
	if reactLimiter == nil {
		reactLimiter = ratelimit.New(60, time.Minute)
	}
	previewLimiter := d.PreviewLimiter
	if previewLimiter == nil {
		previewLimiter = ratelimit.New(30, time.Minute)
	}
	h := &handlers{
		store:          d.Store,
		comments:       d.Comments,
		reactLimiter:   reactLimiter,
		previewLimiter: previewLimiter,
	}
	api.GET("/me", h.getMe)
	api.PATCH("/me", RequireLogin(), RequireNotBanned(), h.patchMe)
	api.GET("/pages/thread", h.getThread)
	api.GET("/pages/thread/focus", h.getFocusedThread)
	api.GET("/pages/viewer-reactions", h.getPageViewerReactions)
	api.PUT("/pages/subscription", RequireLogin(), RequireNotBanned(), h.putPageSubscription)
	api.POST("/comments/preview", RequireLogin(), RequireNotBanned(), h.previewComment)
	api.POST("/comments", RequireLogin(), RequireNotBanned(), h.createComment)
	api.PATCH("/comments/:id", RequireLogin(), RequireNotBanned(), h.editComment)
	api.DELETE("/comments/:id", RequireLogin(), RequireNotBanned(), h.deleteComment)
	api.PUT("/reactions", RequireLogin(), RequireNotBanned(), h.react(true))
	api.DELETE("/reactions", RequireLogin(), RequireNotBanned(), h.react(false))
}

func registerAdminAPI(api *gin.RouterGroup, d Deps) {
	if d.Admin != nil && d.Admin.Translations == nil {
		d.Admin.Translations = translation.NewService(d.Store, d.Cfg.SessionSecret)
	}
	handlers := &adminHandlers{service: d.Admin}
	systemService := d.System
	if systemService == nil {
		startedAt := time.Time{}
		version := d.Version
		if d.Admin != nil {
			startedAt = d.Admin.StartedAt
			if version == "" {
				version = d.Admin.Version
			}
		}
		checkers := make(map[admin.CheckKind]admin.Checker)
		if d.Store != nil {
			checkers[admin.CheckDatabase] = admin.NewDatabaseChecker(d.Store)
		}
		systemService = admin.NewSystemService(admin.SystemServiceConfig{
			Store: d.Store, Version: version, StartedAt: startedAt,
			SiteOrigin: d.Cfg.SiteOrigin, PublicURL: d.Cfg.PublicURL,
			Configured: admin.SystemConfigured{Database: d.Store != nil},
			Checkers:   checkers, Log: d.Log,
		})
	}
	system := &adminSystemHandlers{service: systemService}
	api.GET("/translation/config", handlers.translationConfig)
	api.PUT("/translation/config", handlers.saveTranslationConfig)
	api.POST("/translation/check", handlers.checkTranslation)
	api.POST("/translation/refresh", handlers.refreshAllCommentTranslations)
	api.GET("/overview", handlers.overview)
	api.POST("/audit/query", handlers.auditQuery)
	api.POST("/comments/query", handlers.commentsQuery)
	api.PATCH("/comments/:id", handlers.editComment)
	api.POST("/comments/:id/translation/refresh", handlers.refreshCommentTranslation)
	api.DELETE("/comments/:id", handlers.deleteComment)
	api.POST("/comments/:id/restore", handlers.restoreComment)
	api.POST("/users/query", handlers.usersQuery)
	api.POST("/users/:id/ban", handlers.banUser)
	api.DELETE("/users/:id/ban", handlers.unbanUser)
	api.GET("/bans", handlers.listBans)
	api.POST("/outbox/query", handlers.outboxQuery)
	api.POST("/outbox/:id/cancel", handlers.cancelOutbox)
	api.POST("/outbox/:id/retry", handlers.retryOutbox)
	api.POST("/jobs/import", handlers.enqueueImportJob)
	api.POST("/jobs/rerender", handlers.enqueueRerenderJob)
	api.POST("/jobs/query", handlers.queryJobs)
	api.GET("/jobs/:id", handlers.getJob)
	api.POST("/jobs/:id/cancel", handlers.cancelJob)
	api.POST("/jobs/:id/retry", handlers.retryJob)
	api.GET("/system", system.system)
	api.POST("/system/checks/:kind", system.check)
}

func healthz(d Deps) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()
		if err := d.Store.Ping(ctx); err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"status": "down", "version": d.Version})
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "ok", "version": d.Version})
	}
}
