package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

const systemSecretFixture = "SYSTEM-TOKEN-secret@example.com-private-body-postgres://db/session-secret"

type checkerFunc func(context.Context) error

func (f checkerFunc) Check(ctx context.Context) error { return f(ctx) }

func TestSystemStatusReturnsOnlySafeConfigurationAndDeepCopiedChecks(t *testing.T) {
	startedAt := time.Date(2026, 8, 22, 10, 0, 0, 0, time.UTC)
	now := startedAt.Add(2*time.Minute + 3*time.Second)
	svc := NewSystemService(SystemServiceConfig{
		Version: "v1.2.3", StartedAt: startedAt,
		SiteOrigin: "https://blog.example.com", PublicURL: "https://comments.example.com",
		Configured: SystemConfigured{Database: true, SMTP: true, GitHubImport: true},
		Checkers: map[CheckKind]Checker{
			CheckGitHub: checkerFunc(func(context.Context) error { return errors.New(systemSecretFixture) }),
		},
		Now: func() time.Time { return now },
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	owner := Actor{UserID: 1, Owner: true}
	result, err := svc.Check(context.Background(), owner, CheckGitHub, "request-1")
	require.NoError(t, err)
	assert.Equal(t, CheckResult{Kind: CheckGitHub, Status: "failed", Code: "github_check_failed", CheckedAt: now}, result)

	status, err := svc.System(context.Background(), owner)
	require.NoError(t, err)
	assert.Equal(t, "v1.2.3", status.Version)
	assert.Equal(t, startedAt, status.StartedAt)
	assert.Equal(t, int64(123), status.UptimeSeconds)
	assert.Equal(t, "https://blog.example.com", status.SiteOrigin)
	assert.Equal(t, "https://comments.example.com", status.PublicURL)
	assert.Equal(t, SystemConfigured{Database: true, SMTP: true, GitHubImport: true}, status.Configured)
	assert.Equal(t, result, status.Checks[CheckGitHub])

	encoded, err := json.Marshal(status)
	require.NoError(t, err)
	text := string(encoded)
	assert.NotContains(t, text, systemSecretFixture)
	for _, forbidden := range []string{
		"token", "password", "username", "smtp_host", "smtp_from", "database_url",
		"dsn", "session_secret", "owner_email",
	} {
		assert.NotContains(t, strings.ToLower(text), forbidden)
	}
	var object map[string]any
	require.NoError(t, json.Unmarshal(encoded, &object))
	assert.ElementsMatch(t,
		[]string{"version", "started_at", "uptime_seconds", "site_origin", "public_url", "configured", "checks"},
		mapKeys(object),
	)

	status.Checks[CheckGitHub] = CheckResult{Kind: CheckGitHub, Status: systemSecretFixture}
	delete(status.Checks, CheckGitHub)
	again, err := svc.System(context.Background(), owner)
	require.NoError(t, err)
	assert.Equal(t, result, again.Checks[CheckGitHub], "调用方不得改写服务内最近检查结果")
}

func TestSystemCheckRequiresOwnerBeforeKindOrDependencyAndAuditsSafeResults(t *testing.T) {
	st := storetest.Open(t)
	ownerUser, err := st.UpsertUserFromOAuth(context.Background(), store.UpsertUserParams{
		GitHubID: 1000, Login: "owner", AvatarURL: "https://example.com/owner.png",
	})
	require.NoError(t, err)
	var calls atomic.Int64
	svc := NewSystemService(SystemServiceConfig{
		Store:      st,
		Configured: SystemConfigured{Database: true, SMTP: true, GitHubImport: false},
		Checkers: map[CheckKind]Checker{
			CheckDatabase: checkerFunc(func(ctx context.Context) error {
				calls.Add(1)
				return st.Ping(ctx)
			}),
			CheckSMTP: checkerFunc(func(context.Context) error {
				calls.Add(1)
				return errors.New(systemSecretFixture)
			}),
			CheckGitHub: checkerFunc(func(context.Context) error {
				calls.Add(1)
				return nil
			}),
		},
		Now: func() time.Time { return time.Date(2026, 8, 22, 12, 0, 0, 0, time.UTC) },
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	_, err = svc.Check(context.Background(), Actor{}, CheckKind("invalid"), systemSecretFixture)
	assert.ErrorIs(t, err, apperr.ErrForbidden)
	assert.Zero(t, calls.Load(), "非 owner 不得验证 kind 或调用依赖")
	_, err = svc.Check(context.Background(), Actor{UserID: ownerUser.ID, Owner: true}, CheckKind("invalid"), "request-invalid")
	var validation *apperr.Validation
	assert.ErrorAs(t, err, &validation)
	assert.Zero(t, calls.Load())

	owner := Actor{UserID: ownerUser.ID, Owner: true}
	database, err := svc.Check(context.Background(), owner, CheckDatabase, "request-db")
	require.NoError(t, err)
	assert.Equal(t, "ok", database.Status)
	assert.Empty(t, database.Code)
	smtp, err := svc.Check(context.Background(), owner, CheckSMTP, systemSecretFixture)
	require.NoError(t, err)
	assert.Equal(t, "failed", smtp.Status)
	assert.Equal(t, "smtp_check_failed", smtp.Code)
	github, err := svc.Check(context.Background(), owner, CheckGitHub, "request-github")
	require.NoError(t, err)
	assert.Equal(t, "unavailable", github.Status)
	assert.Equal(t, "not_configured", github.Code)
	assert.Equal(t, int64(2), calls.Load(), "未配置 GitHub 时不得调用 checker")

	audits, err := st.QueryAdminAudit(context.Background(), store.AdminAuditQuery{Action: "system.check", Limit: 10})
	require.NoError(t, err)
	require.Len(t, audits, 3)
	byKind := make(map[string]store.AdminAudit, len(audits))
	for _, audit := range audits {
		require.Equal(t, "system", audit.ResourceType)
		assert.Nil(t, audit.ResourceID)
		assert.NotContains(t, mustJSON(t, audit.Metadata), systemSecretFixture)
		kind, ok := audit.Metadata["kind"].(string)
		require.True(t, ok)
		byKind[kind] = audit
	}
	assert.Equal(t, "succeeded", byKind["database"].Outcome)
	assert.Equal(t, map[string]any{"kind": "database", "status": "ok", "code": ""}, byKind["database"].Metadata)
	assert.Equal(t, "failed", byKind["smtp"].Outcome)
	assert.Empty(t, byKind["smtp"].RequestID, "不合法 request ID 不得进入审计")
	assert.Equal(t, map[string]any{"kind": "smtp", "status": "failed", "code": "smtp_check_failed"}, byKind["smtp"].Metadata)
	assert.Equal(t, "rejected", byKind["github"].Outcome)
	assert.Equal(t, map[string]any{"kind": "github", "status": "unavailable", "code": "not_configured"}, byKind["github"].Metadata)
}

func TestSystemCheckUsesFreshThreeSecondContextWithoutExtendingParent(t *testing.T) {
	deadlines := make(chan time.Duration, 3)
	probe := checkerFunc(func(ctx context.Context) error {
		deadline, ok := ctx.Deadline()
		if !ok {
			return errors.New("missing deadline")
		}
		deadlines <- time.Until(deadline)
		return nil
	})
	blocked := checkerFunc(func(ctx context.Context) error {
		deadline, ok := ctx.Deadline()
		if !ok {
			return errors.New("missing deadline")
		}
		deadlines <- time.Until(deadline)
		<-ctx.Done()
		return ctx.Err()
	})
	svc := NewSystemService(SystemServiceConfig{
		Configured: SystemConfigured{Database: true, SMTP: true},
		Checkers:   map[CheckKind]Checker{CheckDatabase: probe, CheckSMTP: blocked},
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	owner := Actor{UserID: 1, Owner: true}

	for range 2 {
		result, err := svc.Check(context.Background(), owner, CheckDatabase, "request")
		require.NoError(t, err)
		assert.Equal(t, "ok", result.Status)
		remaining := <-deadlines
		assert.Greater(t, remaining, 2500*time.Millisecond)
		assert.LessOrEqual(t, remaining, 3*time.Second)
	}

	parent, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	result, err := svc.Check(parent, owner, CheckSMTP, "request")
	require.NoError(t, err)
	assert.Equal(t, "failed", result.Status)
	assert.Less(t, time.Since(started), 500*time.Millisecond)
	remaining := <-deadlines
	assert.Greater(t, remaining, time.Duration(0))
	assert.LessOrEqual(t, remaining, 110*time.Millisecond, "3 秒 child 不得延长更早的 parent deadline")
}

func TestSystemCheckCacheIsConcurrentAndAuditFailureLoggingIsSafe(t *testing.T) {
	st := storetest.Open(t)
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	var calls atomic.Int64
	svc := NewSystemService(SystemServiceConfig{
		Store: st, Configured: SystemConfigured{Database: true},
		Checkers: map[CheckKind]Checker{CheckDatabase: checkerFunc(func(context.Context) error {
			calls.Add(1)
			return errors.New(systemSecretFixture)
		})},
		Log: log,
	})
	// 该 owner ID 不存在，使审计 FK 写入失败；响应与日志都不能带 checker/数据库原始错误。
	owner := Actor{UserID: 999999, Owner: true}

	const workers = 20
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			result, err := svc.Check(context.Background(), owner, CheckDatabase, systemSecretFixture)
			assert.NoError(t, err)
			assert.Equal(t, "database_check_failed", result.Code)
			status, statusErr := svc.System(context.Background(), owner)
			assert.NoError(t, statusErr)
			if cached, ok := status.Checks[CheckDatabase]; ok {
				assert.Equal(t, CheckDatabase, cached.Kind)
			}
		}()
	}
	wg.Wait()
	assert.Equal(t, int64(workers), calls.Load())
	assert.Contains(t, logs.String(), "系统连通检查审计不可用")
	assert.Contains(t, logs.String(), "kind=database")
	assert.NotContains(t, logs.String(), systemSecretFixture)
}

func TestGitHubCheckerUsesMinimalViewerQueryAndNeverFollowsRedirectsOrLeaksErrors(t *testing.T) {
	const token = "github-health-token"
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "Bearer "+token, r.Header.Get("Authorization"))
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		rawBody, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		assert.NotContains(t, string(rawBody), token)
		var body struct {
			Query         string `json:"query"`
			OperationName string `json:"operationName"`
		}
		require.NoError(t, json.Unmarshal(rawBody, &body))
		assert.Equal(t, "AdminSystemViewer", body.OperationName)
		assert.Equal(t, "query AdminSystemViewer { viewer { login } }", body.Query)
		assert.NotContains(t, body.Query, token)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"viewer":{"login":"owner"}}}`)
	}))
	defer server.Close()

	checker, err := NewGitHubChecker(token, server.URL)
	require.NoError(t, err)
	require.NoError(t, checker.Check(context.Background()))
	assert.Equal(t, int64(1), requests.Load())

	redirected := atomic.Bool{}
	destination := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		redirected.Store(true)
	}))
	defer destination.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Redirect(w, httptest.NewRequest(http.MethodGet, destination.URL, nil), destination.URL, http.StatusFound)
	}))
	defer redirect.Close()
	redirectChecker, err := NewGitHubChecker(token, redirect.URL)
	require.NoError(t, err)
	err = redirectChecker.Check(context.Background())
	assert.EqualError(t, err, "GitHub 连通检查失败")
	assert.False(t, redirected.Load(), "GitHub 检查不得跟随 redirect")

	errorServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, systemSecretFixture)
	}))
	defer errorServer.Close()
	errorChecker, err := NewGitHubChecker(token, errorServer.URL)
	require.NoError(t, err)
	err = errorChecker.Check(context.Background())
	assert.EqualError(t, err, "GitHub 连通检查失败")
	assert.NotContains(t, err.Error(), token)
	assert.NotContains(t, err.Error(), systemSecretFixture)
}

func mapKeys(object map[string]any) []string {
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	return keys
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	require.NoError(t, err)
	return string(encoded)
}
