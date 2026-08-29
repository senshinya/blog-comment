package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/auth"
)

func TestHealthz(t *testing.T) {
	e := newTestEnv(t)
	w := e.do(http.MethodGet, "/healthz", nil)
	require.Equal(t, 200, w.Code)
	body := decodeJSON[map[string]string](t, w)
	assert.Equal(t, "ok", body["status"])
	assert.Equal(t, "test", body["version"])
	assert.NotEmpty(t, w.Header().Get("X-Request-ID"))
	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	assert.Equal(t, "strict-origin-when-cross-origin", w.Header().Get("Referrer-Policy"))
}

func TestRequestID_Echoed(t *testing.T) {
	e := newTestEnv(t)
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("X-Request-ID", "abc-123")
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	assert.Equal(t, "abc-123", w.Header().Get("X-Request-ID"))
}

func TestCORS_PreflightAndHeaders(t *testing.T) {
	e := newTestEnv(t)

	for _, origin := range e.cfg.SiteOrigins() {
		req := httptest.NewRequest(http.MethodOptions, "/api/me", nil)
		req.Header.Set("Origin", origin)
		req.Header.Set("Access-Control-Request-Method", "PATCH")
		w := httptest.NewRecorder()
		e.router.ServeHTTP(w, req)
		assert.Equal(t, 204, w.Code)
		assert.Equal(t, origin, w.Header().Get("Access-Control-Allow-Origin"))
		assert.Equal(t, "true", w.Header().Get("Access-Control-Allow-Credentials"))
		assert.Equal(t, "X-Request-ID", w.Header().Get("Access-Control-Expose-Headers"))
		assert.Contains(t, w.Header().Get("Access-Control-Allow-Methods"), "PATCH")
		assert.Equal(t, "Content-Type, X-Request-ID", w.Header().Get("Access-Control-Allow-Headers"))
		assert.Equal(t, "86400", w.Header().Get("Access-Control-Max-Age"))
		assert.Equal(t, "Origin", w.Header().Get("Vary"))
	}

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("Origin", "https://evil.example.com")
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"), "非白名单 Origin 不给 CORS 头")
	assert.Equal(t, "Origin", w.Header().Get("Vary"), "Vary 无条件带上，避免缓存串味")

	localOrigin := e.cfg.TrustedSiteOrigins[0]
	for _, path := range []string{"/healthz", "/unsubscribe?token=invalid", "/auth/github/callback", "/api/future", "/api/admin-v2"} {
		req = httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Origin", localOrigin)
		w = httptest.NewRecorder()
		e.router.ServeHTTP(w, req)
		assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"), path)
	}

	req = httptest.NewRequest(http.MethodGet, "/auth/github/login?return_to=http%3A%2F%2Flocalhost%3A3000%2F", nil)
	req.Header.Set("Origin", localOrigin)
	w = httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusFound, w.Code)
	assert.Equal(t, localOrigin, w.Header().Get("Access-Control-Allow-Origin"))
}

func TestTrustedSiteOrigin_CanUsePublicAPIAndLogout(t *testing.T) {
	e := newTestEnv(t)
	localOrigin := e.cfg.TrustedSiteOrigins[0]
	_, cookie := e.loginAs(42, "local-user")

	w := e.doFrom(http.MethodPatch, "/api/me", map[string]any{"notify_replies": false}, localOrigin, cookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, localOrigin, w.Header().Get("Access-Control-Allow-Origin"))
	assert.Equal(t, "true", w.Header().Get("Access-Control-Allow-Credentials"))

	w = e.doFrom(http.MethodPost, "/auth/logout", nil, localOrigin, cookie)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	assert.Equal(t, localOrigin, w.Header().Get("Access-Control-Allow-Origin"))
}

func TestTrustedSiteOrigin_CannotAccessAdmin(t *testing.T) {
	e := newTestEnv(t)
	localOrigin := e.cfg.TrustedSiteOrigins[0]
	_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")

	w := e.doFrom(http.MethodGet, "/api/admin/overview", nil, localOrigin, ownerCookie)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))

	w = e.doFrom(http.MethodPost, "/api/admin/audit/query", map[string]any{}, localOrigin, ownerCookie)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))

	req := httptest.NewRequest(http.MethodOptions, "/api/admin/audit/query", nil)
	req.Header.Set("Origin", localOrigin)
	req.Header.Set("Access-Control-Request-Method", http.MethodPost)
	w = httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))

	// 同源 GET 可能不带 Origin，仍由 owner session 正常授权。
	w = e.doFrom(http.MethodGet, "/api/admin/overview", nil, "", ownerCookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

func TestTrustedSiteOrigin_CannotUseOwnerPowersOnPublicAPI(t *testing.T) {
	e := newTestEnv(t)
	localOrigin := e.cfg.TrustedSiteOrigins[0]
	_, authorCookie := e.loginAs(42, "author")
	_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")

	w := e.do(http.MethodPost, "/api/comments", map[string]any{"key": "/post", "body_md": "keep", "subscribe_page": false}, authorCookie)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	commentID := int64(decodeJSON[map[string]any](t, w)["id"].(float64))
	commentPath := fmt.Sprintf("/api/comments/%d", commentID)

	w = e.doFrom(http.MethodGet, "/api/me", nil, localOrigin, ownerCookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.False(t, decodeJSON[meResponse](t, w).IsOwner, "额外 Origin 只获得普通用户能力")

	w = e.doFrom(http.MethodDelete, commentPath, nil, localOrigin, ownerCookie)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())

	// 主站上的同一 owner session 保持既有站长能力。
	w = e.do(http.MethodDelete, commentPath, nil, ownerCookie)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
}

func TestTrustedSiteOrigin_CoversFocusPreviewAndSubscription(t *testing.T) {
	e := newTestEnv(t)
	origin := e.cfg.TrustedSiteOrigins[0]

	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/pages/thread/focus?key=/missing&comment_id=1"},
		{http.MethodGet, "/api/pages/viewer-reactions?key=/missing"},
		{http.MethodOptions, "/api/pages/subscription"},
		{http.MethodOptions, "/api/comments/preview"},
	} {
		w := e.doFrom(tc.method, tc.path, nil, origin)
		assert.Equal(t, origin, w.Header().Get("Access-Control-Allow-Origin"), tc.path)
		assert.Equal(t, "true", w.Header().Get("Access-Control-Allow-Credentials"), tc.path)
		if tc.method == http.MethodOptions {
			assert.Equal(t, http.StatusNoContent, w.Code, tc.path)
		}
	}
}

func TestCheckOrigin_OnLogout(t *testing.T) {
	e := newTestEnv(t)
	_, ck := e.loginAs(1, "alice")

	// 没有 Origin → 403
	req := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	req.AddCookie(ck)
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	assert.Equal(t, 403, w.Code)
	assert.Equal(t, "forbidden", errCode(t, w))

	// Origin 正确但带了非 JSON 的 body → 403
	req = httptest.NewRequest(http.MethodPost, "/auth/logout", strings.NewReader("a=b"))
	req.Header.Set("Origin", e.cfg.SiteOrigin)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(ck)
	w = httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	assert.Equal(t, 403, w.Code)

	// 正常退出
	w = e.do(http.MethodPost, "/auth/logout", nil, ck)
	require.Equal(t, 204, w.Code)
	_, _, err := e.store.GetSession(context.Background(), auth.HashToken(ck.Value), time.Now())
	assert.True(t, errors.Is(err, apperr.ErrNotFound))
}

func TestAdminOrigin_AcceptsOnlyBothConfiguredExactOrigins(t *testing.T) {
	e := newTestEnv(t)
	user, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	path := fmt.Sprintf("/api/admin/users/%d/ban", user.ID+99)

	for _, origin := range []string{e.cfg.SiteOrigin, e.cfg.PublicURL} {
		w := e.doFrom(http.MethodPost, path, map[string]any{"reason": "x"}, origin, ownerCookie)
		assert.NotEqual(t, http.StatusForbidden, w.Code, origin)
	}
	for _, origin := range []string{"", e.cfg.PublicURL + ".evil.test", "https://evil-" + strings.TrimPrefix(e.cfg.PublicURL, "https://"), "https://evil.example"} {
		w := e.doFrom(http.MethodPost, path, map[string]any{"reason": "x"}, origin, ownerCookie)
		assert.Equal(t, http.StatusForbidden, w.Code, origin)
	}
}

func TestLogout_AcceptsBothConfiguredExactOrigins(t *testing.T) {
	e := newTestEnv(t)
	origins := append([]string{e.cfg.PublicURL}, e.cfg.SiteOrigins()...)
	for i, origin := range origins {
		_, cookie := e.loginAs(int64(10+i), fmt.Sprintf("user-%d", i))
		w := e.doFrom(http.MethodPost, "/auth/logout", nil, origin, cookie)
		assert.Equal(t, http.StatusNoContent, w.Code, origin)
	}
}

func TestLogout_RejectsOtherOriginsWithoutDeletingSession(t *testing.T) {
	e := newTestEnv(t)
	origins := []string{
		"",
		e.cfg.PublicURL + ".evil.test",
		"https://evil-" + strings.TrimPrefix(e.cfg.PublicURL, "https://"),
		"https://evil.example",
	}
	for i, origin := range origins {
		_, cookie := e.loginAs(int64(100+i), fmt.Sprintf("logout-reject-%d", i))
		w := e.doFrom(http.MethodPost, "/auth/logout", nil, origin, cookie)
		require.Equal(t, http.StatusForbidden, w.Code, origin)

		_, _, err := e.store.GetSession(context.Background(), auth.HashToken(cookie.Value), time.Now())
		require.NoError(t, err, "拒绝 Origin 不能产生 logout 副作用: %s", origin)
	}
}
