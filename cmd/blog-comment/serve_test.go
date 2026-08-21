package main

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/config"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestBuildNotify(t *testing.T) {
	st := storetest.Open(t)
	cfg := &config.Config{OwnerEmail: "o@x.com", OwnerGitHubID: 1, SiteOrigin: "https://b", PublicURL: "https://c", SessionSecret: []byte("0123456789abcdef0123456789abcdef"),
		SMTP: config.SMTP{Host: "localhost", Port: 1025, From: "x@y"}}
	n, w := buildNotify(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NotNil(t, n)
	require.NotNil(t, w)
	assert.NotPanics(t, n.Wake, "Notifier 的 Wake 已接到 worker")
}

func TestGitHubConfigUsesPublicOwnerContract(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := &config.Config{
		GitHubClientID: "client", GitHubClientSecret: "secret",
		GitHubBaseURL: "https://github.example.com", GitHubAPIBaseURL: "https://api.github.example.com",
		PublicURL: "https://comments.example.com", SiteOrigin: "https://blog.example.com",
		SessionSecret: []byte("0123456789abcdef0123456789abcdef"), CookieSecure: true,
		OwnerGitHubID: 987654,
	}

	got := githubConfig(cfg, log)
	assert.Equal(t, cfg.PublicURL, got.PublicURL)
	assert.Equal(t, cfg.OwnerGitHubID, got.OwnerGitHubID)
	assert.Same(t, log, got.Logger)
}

func TestBuildAdminServiceUsesProcessLifecycle(t *testing.T) {
	st := storetest.Open(t)
	startedAt := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	svc := buildAdminService(st, "build-version", startedAt)
	require.NotNil(t, svc)
	assert.Same(t, st, svc.Store)
	assert.Equal(t, "build-version", svc.Version)
	assert.Equal(t, startedAt, svc.StartedAt)
}

func TestRunServe_DatabaseErrorDoesNotLeakConfiguration(t *testing.T) {
	const secret = "serve-database-secret"
	setServeEnv(t, "postgres://db.example.invalid/blog?connect_timeout="+secret)
	previousLogger := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	err := runServe(context.Background(), nil, io.Discard)
	require.Error(t, err)
	assert.Equal(t, "连接数据库失败（检查 DATABASE_URL 与数据库状态）", err.Error())
	assert.NotContains(t, err.Error(), secret)
	assert.NotContains(t, err.Error(), "db.example.invalid")
	assert.NotContains(t, err.Error(), "connect_timeout")
}

func setServeEnv(t *testing.T, databaseURL string) {
	t.Helper()
	env := map[string]string{
		"DATABASE_URL":         databaseURL,
		"SESSION_SECRET":       "0123456789abcdef0123456789abcdef",
		"GITHUB_CLIENT_ID":     "id",
		"GITHUB_CLIENT_SECRET": "secret",
		"GITHUB_BASE_URL":      "",
		"GITHUB_API_BASE_URL":  "",
		"SITE_ORIGIN":          "https://blog.example.com",
		"PUBLIC_URL":           "https://comments.example.com",
		"OWNER_GITHUB_ID":      "1",
		"OWNER_EMAIL":          "",
		"SMTP_HOST":            "smtp.example.com",
		"SMTP_PORT":            "587",
		"SMTP_USERNAME":        "user",
		"SMTP_PASSWORD":        "password",
		"SMTP_FROM":            "Blog <noreply@example.com>",
		"COOKIE_SECURE":        "true",
		"ENV":                  "production",
		"LISTEN_ADDR":          ":0",
		"AUTO_MIGRATE":         "false",
		"LOG_LEVEL":            "info",
		"TRUSTED_PROXIES":      "",
	}
	for key, value := range env {
		t.Setenv(key, value)
	}
}
