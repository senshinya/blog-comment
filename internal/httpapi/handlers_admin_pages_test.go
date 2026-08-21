package httpapi

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/httpapi/adminui"
	"github.com/senshinya/blog-comment/internal/store"
)

func TestAdminPage_RendersByViewer(t *testing.T) {
	e := newTestEnv(t)

	w := e.do(http.MethodGet, "/admin", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Header().Get("Content-Type"), "text/html")
	assert.Contains(t, w.Body.String(), `/admin/login`)
	assert.NotContains(t, w.Body.String(), `data-admin-page="overview"`)
	assertAdminHTMLHeaders(t, w.Header())

	_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	w = e.do(http.MethodGet, "/admin", nil, ownerCookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `data-admin-page="overview"`)
	assert.Contains(t, w.Body.String(), `id="main-content"`)
	assert.Contains(t, w.Body.String(), `href="#main-content"`)
	assert.Contains(t, w.Body.String(), `data-mobile-logout`, "移动导航必须保留退出入口")
	assert.Regexp(t, `<script src="/admin/assets/common\.[a-f0-9]{12}\.js" type="module"></script>`, w.Body.String())
	assert.NotRegexp(t, `<script[^>]+defer`, w.Body.String())
	assert.NotContains(t, w.Body.String(), "<script>")
	assert.NotContains(t, w.Body.String(), "<style")
	assert.NotContains(t, w.Body.String(), "<img", "非法头像地址必须回退到首字母")
	assertAdminHTMLHeaders(t, w.Header())

	_, memberCookie := e.loginAs(42, "member")
	w = e.do(http.MethodGet, "/admin", nil, memberCookie)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Contains(t, w.Header().Get("Content-Type"), "text/html")
	assert.NotContains(t, w.Body.String(), "member")
	assert.NotContains(t, w.Body.String(), "42")
	assertAdminHTMLHeaders(t, w.Header())
}

func TestAdminPage_RendersOnlySafeGitHubAvatar(t *testing.T) {
	e := newTestEnv(t)
	_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	_, err := e.store.UpsertUserFromOAuth(context.Background(), store.UpsertUserParams{
		GitHubID:  e.cfg.OwnerGitHubID,
		Login:     "owner",
		Name:      "Owner",
		AvatarURL: "https://avatars.githubusercontent.com/u/1000?v=4",
	})
	require.NoError(t, err)

	w := e.do(http.MethodGet, "/admin", nil, ownerCookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `src="https://avatars.githubusercontent.com/u/1000?v=4"`)
	assert.Contains(t, w.Body.String(), `data-avatar`)
	assert.Contains(t, w.Body.String(), `data-avatar-fallback hidden`, "合法 URL 加载失败时仍需首字母回退")
	assert.Contains(t, w.Body.String(), `width="36" height="36"`)
	assert.Contains(t, w.Body.String(), `loading="lazy" decoding="async" referrerpolicy="no-referrer"`)
}

func TestAdminAccessDenied_IsGeneric(t *testing.T) {
	e := newTestEnv(t)
	w := e.do(http.MethodGet, "/admin/access-denied?login=github-private-login&id=987654321", nil)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.NotContains(t, w.Body.String(), "github-private-login")
	assert.NotContains(t, w.Body.String(), "987654321")
	assertAdminHTMLHeaders(t, w.Header())
}

func TestAdminLogin_UsesAdminOAuthState(t *testing.T) {
	e := newTestEnv(t)
	w := e.do(http.MethodGet, "/admin/login?return_to=https://evil.example/", nil)
	require.Equal(t, http.StatusFound, w.Code, w.Body.String())
	location, err := url.Parse(w.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "http://github.invalid/login/oauth/authorize", location.Scheme+"://"+location.Host+location.Path)
	assert.NotEmpty(t, location.Query().Get("state"))
	assert.NotContains(t, w.Header().Get("Location"), "evil.example")
}

func TestAdminAssets_AreFingerprintCached(t *testing.T) {
	e := newTestEnv(t)
	_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	page := e.do(http.MethodGet, "/admin", nil, ownerCookie)
	require.Equal(t, http.StatusOK, page.Code)
	paths := regexp.MustCompile(`/admin/assets/(?:admin|common)\.[a-f0-9]{12}\.(?:css|js)`).FindAllString(page.Body.String(), -1)
	require.Len(t, paths, 2, page.Body.String())
	for _, path := range paths {
		w := e.do(http.MethodGet, path, nil)
		require.Equal(t, http.StatusOK, w.Code, path)
		assert.Equal(t, "public, max-age=31536000, immutable", w.Header().Get("Cache-Control"))
		assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
		if w.Header().Get("Content-Type") == "text/javascript; charset=utf-8" {
			assert.Contains(t, w.Body.String(), `addEventListener("error"`)
			assert.Contains(t, w.Body.String(), `[data-avatar]`)
		}
	}

	w := e.do(http.MethodGet, "/admin/assets/admin.css", nil)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestAdminAssets_NeverReadOrRenewSessions(t *testing.T) {
	e := newTestEnv(t)
	_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	path := adminui.AssetPath("admin.css")

	for _, cookie := range []*http.Cookie{
		ownerCookie,
		{Name: auth.CookieName, Value: "invalid-session-token"},
	} {
		w := e.do(http.MethodGet, path, nil, cookie)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "public, max-age=31536000, immutable", w.Header().Get("Cache-Control"))
		assert.Empty(t, w.Header().Values("Set-Cookie"), "公开 immutable 资源不得续期或清理会话")
	}
}

func TestRequestLogger_DoesNotRecordOAuthQuery(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	e := newTestEnv(t, withLogger(log))
	w := e.do(http.MethodGet, "/auth/github/callback?code=top-secret-code&state=private-state", nil)
	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Contains(t, logs.String(), `"path":"/auth/github/callback"`)
	assert.NotContains(t, logs.String(), "top-secret-code")
	assert.NotContains(t, logs.String(), "private-state")
	assert.NotContains(t, logs.String(), "?code=")
}

func assertAdminHTMLHeaders(t *testing.T, h http.Header) {
	t.Helper()
	assert.Equal(t, "no-store", h.Get("Cache-Control"))
	assert.Equal(t, "nosniff", h.Get("X-Content-Type-Options"))
	assert.Equal(t, "no-referrer", h.Get("Referrer-Policy"))
	csp := h.Get("Content-Security-Policy")
	for _, directive := range []string{
		"default-src 'none'", "script-src 'self'", "style-src 'self'",
		"img-src 'self' https://avatars.githubusercontent.com",
		"connect-src 'self'", "form-action 'self'", "frame-ancestors 'none'", "base-uri 'none'",
	} {
		assert.Contains(t, csp, directive)
	}
	assert.NotContains(t, csp, "unsafe-inline")
	assert.NotContains(t, csp, "data:")
}
