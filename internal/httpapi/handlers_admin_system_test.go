package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/admin"
)

const httpSystemSecretFixture = "HTTP-SYSTEM-TOKEN-secret@example.com-private-body-postgres://db/session-secret"

type systemHTTPCheckerFunc func(context.Context) error

func (f systemHTTPCheckerFunc) Check(ctx context.Context) error { return f(ctx) }

func TestAdminSystemHTTPReturnsSafeStatusAndCachesExplicitChecks(t *testing.T) {
	var checkCalls atomic.Int64
	checkedAt := time.Date(2026, 8, 22, 12, 30, 0, 0, time.UTC)
	var system *admin.SystemService
	e := newTestEnv(t, func(d *Deps) {
		system = admin.NewSystemService(admin.SystemServiceConfig{
			Store: d.Store, Version: "system-test", StartedAt: checkedAt.Add(-time.Minute),
			SiteOrigin: d.Cfg.SiteOrigin, PublicURL: d.Cfg.PublicURL,
			Configured: admin.SystemConfigured{Database: true, SMTP: true, GitHubImport: true},
			Checkers: map[admin.CheckKind]admin.Checker{
				admin.CheckDatabase: systemHTTPCheckerFunc(func(context.Context) error {
					checkCalls.Add(1)
					return nil
				}),
				admin.CheckSMTP: systemHTTPCheckerFunc(func(context.Context) error {
					checkCalls.Add(1)
					return errors.New(httpSystemSecretFixture)
				}),
			},
			Now: func() time.Time { return checkedAt }, Log: d.Log,
		})
		d.System = system
	})
	_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")

	w := e.do(http.MethodGet, "/api/admin/system", nil, ownerCookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	status := decodeJSON[admin.SystemStatus](t, w)
	assert.Equal(t, "system-test", status.Version)
	assert.Equal(t, checkedAt.Add(-time.Minute), status.StartedAt)
	assert.Equal(t, int64(60), status.UptimeSeconds)
	assert.Contains(t, w.Body.String(), `"started_at":"2026-08-22T12:29:00Z"`)
	assert.Equal(t, e.cfg.SiteOrigin, status.SiteOrigin)
	assert.Equal(t, e.cfg.PublicURL, status.PublicURL)
	assert.Empty(t, status.Checks)
	assert.NotContains(t, w.Body.String(), httpSystemSecretFixture)

	w = e.doFrom(http.MethodPost, "/api/admin/system/checks/database", map[string]any{}, e.cfg.PublicURL, ownerCookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	database := decodeJSON[admin.CheckResult](t, w)
	assert.Equal(t, admin.CheckDatabase, database.Kind)
	assert.Equal(t, "ok", database.Status)
	assert.Equal(t, checkedAt, database.CheckedAt)

	w = e.doFrom(http.MethodPost, "/api/admin/system/checks/smtp", map[string]any{}, e.cfg.SiteOrigin, ownerCookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	smtp := decodeJSON[admin.CheckResult](t, w)
	assert.Equal(t, "failed", smtp.Status)
	assert.Equal(t, "smtp_check_failed", smtp.Code)
	assert.NotContains(t, w.Body.String(), httpSystemSecretFixture)
	assert.Equal(t, int64(2), checkCalls.Load())

	w = e.do(http.MethodGet, "/api/admin/system", nil, ownerCookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	status = decodeJSON[admin.SystemStatus](t, w)
	assert.Equal(t, database, status.Checks[admin.CheckDatabase])
	assert.Equal(t, smtp, status.Checks[admin.CheckSMTP])
	assert.NotContains(t, w.Body.String(), httpSystemSecretFixture)

}

func TestAdminSystemHTTPRequiresOwnerBeforeDependenciesAndEnforcesPostOriginJSON(t *testing.T) {
	var calls atomic.Int64
	e := newTestEnv(t, func(d *Deps) {
		d.System = admin.NewSystemService(admin.SystemServiceConfig{
			Store: d.Store, Configured: admin.SystemConfigured{Database: true},
			Checkers: map[admin.CheckKind]admin.Checker{
				admin.CheckDatabase: systemHTTPCheckerFunc(func(context.Context) error {
					calls.Add(1)
					return nil
				}),
			},
			Log: d.Log,
		})
	})
	_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	_, memberCookie := e.loginAs(2000, "member")

	for _, tc := range []struct {
		name   string
		method string
		path   string
		cookie *http.Cookie
		status int
	}{
		{name: "anonymous get", method: http.MethodGet, path: "/api/admin/system", status: http.StatusUnauthorized},
		{name: "member get", method: http.MethodGet, path: "/api/admin/system", cookie: memberCookie, status: http.StatusForbidden},
		{name: "anonymous invalid check", method: http.MethodPost, path: "/api/admin/system/checks/not-a-kind", status: http.StatusUnauthorized},
		{name: "member check", method: http.MethodPost, path: "/api/admin/system/checks/database", cookie: memberCookie, status: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := e.doFrom(tc.method, tc.path, map[string]any{}, e.cfg.PublicURL, tc.cookie)
			assert.Equal(t, tc.status, w.Code, w.Body.String())
			assert.NotContains(t, w.Body.String(), httpSystemSecretFixture)
		})
	}
	assert.Zero(t, calls.Load(), "匿名和非 owner 必须在依赖与 kind 校验前被拒绝")

	w := e.doFrom(http.MethodPost, "/api/admin/system/checks/not-a-kind", map[string]any{}, e.cfg.PublicURL, ownerCookie)
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Equal(t, "validation", errCode(t, w))
	assert.Zero(t, calls.Load())

	for _, origin := range []string{"", "https://evil.example", e.cfg.PublicURL + ".evil"} {
		w = e.doFrom(http.MethodPost, "/api/admin/system/checks/database", map[string]any{}, origin, ownerCookie)
		assert.Equal(t, http.StatusForbidden, w.Code, origin)
	}
	assert.Zero(t, calls.Load())

	plain := httptest.NewRequest(http.MethodPost, "/api/admin/system/checks/database", strings.NewReader(`{}`))
	plain.Header.Set("Origin", e.cfg.PublicURL)
	plain.Header.Set("Content-Type", "text/plain")
	plain.AddCookie(ownerCookie)
	plainW := httptest.NewRecorder()
	e.router.ServeHTTP(plainW, plain)
	assert.Equal(t, http.StatusForbidden, plainW.Code)
	assert.Zero(t, calls.Load())

	for _, origin := range []string{e.cfg.PublicURL, e.cfg.SiteOrigin} {
		w = e.doFrom(http.MethodPost, "/api/admin/system/checks/database", map[string]any{}, origin, ownerCookie)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	}
	assert.Equal(t, int64(2), calls.Load())
}
