package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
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
	wake := func() {}
	svc := buildAdminService(st, "build-version", startedAt, true, wake)
	require.NotNil(t, svc)
	assert.Same(t, st, svc.Store)
	assert.Equal(t, "build-version", svc.Version)
	assert.Equal(t, startedAt, svc.StartedAt)
	assert.True(t, svc.GitHubTokenAvailable)
	assert.NotNil(t, svc.Wake)
}

func TestAdminLifecycleWaitsForEveryBackgroundLoop(t *testing.T) {
	first := make(chan struct{})
	second := make(chan struct{})
	close(first)
	assert.False(t, waitBackgroundLoops([]<-chan struct{}{first, second}, 20*time.Millisecond),
		"one closed loop is not enough")
	close(second)
	assert.True(t, waitBackgroundLoops([]<-chan struct{}{first, second}, time.Second))
}

func TestAdminLifecycleRunServeShutdownReleasesRunnerLock(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL 未设置，跳过数据库集成测试")
	}
	setServeEnv(t, databaseURL)
	t.Setenv("GITHUB_TOKEN", "server-token")
	t.Setenv("GITHUB_GRAPHQL_URL", "https://api.github.com/graphql")
	t.Setenv("LISTEN_ADDR", "127.0.0.1:0")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runServe(ctx, nil, io.Discard) }()

	probe := storetest.Open(t)
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		lock, acquired, err := probe.AcquireAdminRunnerLock(context.Background())
		require.NoError(t, err)
		if !acquired {
			break
		}
		require.NoError(t, lock.Release(context.Background()))
		select {
		case <-ticker.C:
		case <-deadline.C:
			t.Fatal("serve runner never acquired advisory lock")
		}
	}

	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("runServe did not finish graceful shutdown")
	}
	lock, acquired, err := probe.AcquireAdminRunnerLock(context.Background())
	require.NoError(t, err)
	require.True(t, acquired, "runner advisory lock leaked after shutdown")
	require.NoError(t, lock.Release(context.Background()))
}

func TestAdminLifecycleRunServeListenerErrorStopsBackgroundBeforeStoreClose(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL 未设置，跳过数据库集成测试")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer listener.Close()

	setServeEnv(t, databaseURL)
	t.Setenv("LISTEN_ADDR", listener.Addr().String())
	started := time.Now()
	err = runServe(context.Background(), nil, io.Discard)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "HTTP 服务退出")
	assert.NotContains(t, strings.ToLower(err.Error()), "postgres://")
	assert.Less(t, time.Since(started), 5*time.Second, "listener failure must cancel and join background loops promptly")

	probe := storetest.Open(t)
	lock, acquired, lockErr := probe.AcquireAdminRunnerLock(context.Background())
	require.NoError(t, lockErr)
	require.True(t, acquired, "listener-error path leaked runner lock")
	require.NoError(t, lock.Release(context.Background()))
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
