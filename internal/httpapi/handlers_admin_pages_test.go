package httpapi

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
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
	accessDenied := e.do(http.MethodGet, "/admin/access-denied", nil)
	require.Equal(t, http.StatusForbidden, accessDenied.Code, accessDenied.Body.String())
	assert.Equal(t, accessDenied.Body.String(), w.Body.String(), "非 owner 页面不得渲染 viewer 数据")
	assertAdminHTMLHeaders(t, w.Header())
}

func TestAdminPages_RenderOwnerOnlyPageSpecificShells(t *testing.T) {
	e := newTestEnv(t)
	_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	_, memberCookie := e.loginAs(42, "member")
	pages := []struct {
		path, page, title, module string
	}{
		{"/admin", "overview", "概览", "overview"},
		{"/admin/comments", "comments", "评论", "comments"},
		{"/admin/users", "users", "用户", "users"},
		{"/admin/outbox", "mail", "邮件", "mail"},
		{"/admin/jobs", "jobs", "维护任务", "jobs"},
		{"/admin/system", "system", "系统", "system"},
	}

	for _, page := range pages {
		t.Run(page.page, func(t *testing.T) {
			w := e.do(http.MethodGet, page.path, nil, ownerCookie)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			body := w.Body.String()
			assert.Contains(t, body, `data-admin-page="`+page.page+`"`)
			assert.Contains(t, body, `<h1>`+page.title+`</h1>`)
			assert.Contains(t, body, `id="main-content"`)
			assert.Contains(t, body, `href="#main-content"`)
			assert.Contains(t, body, `aria-current="page"`)
			assert.Regexp(t, `<script src="/admin/assets/`+page.module+`\.[a-f0-9]{12}\.js" type="module"></script>`, body)
			assert.Contains(t, body, `role="status" aria-live="polite"`)
			assert.NotContains(t, body, "onclick=")
			assert.NotContains(t, body, "<style")
			assert.NotContains(t, body, "<script>")
			assertAdminHTMLHeaders(t, w.Header())

			w = e.do(http.MethodGet, page.path, nil, memberCookie)
			require.Equal(t, http.StatusForbidden, w.Code)
			assert.NotContains(t, w.Body.String(), `data-admin-page="`+page.page+`"`)
		})
	}
}

func TestAdminPages_RenderAccessibleFormsAndDialogs(t *testing.T) {
	e := newTestEnv(t)
	_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")

	for _, path := range []string{"/admin/comments", "/admin/users", "/admin/outbox", "/admin/jobs", "/admin/system"} {
		w := e.do(http.MethodGet, path, nil, ownerCookie)
		require.Equal(t, http.StatusOK, w.Code, path)
		body := w.Body.String()
		assert.Contains(t, body, `<label`, path)
		assert.Contains(t, body, `aria-live="polite"`, path)
	}

	for _, path := range []string{"/admin/comments", "/admin/users", "/admin/outbox", "/admin/jobs"} {
		w := e.do(http.MethodGet, path, nil, ownerCookie)
		body := w.Body.String()
		assert.Contains(t, body, `<dialog`, path)
		assert.Contains(t, body, `aria-labelledby="confirm-title"`, path)
		assert.Contains(t, body, `data-dialog-confirm`, path)
		assert.Contains(t, body, `data-dialog-cancel`, path)
	}
}

func TestAdminPages_FormsFailClosedWithoutJavaScript(t *testing.T) {
	e := newTestEnv(t)
	_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")

	for _, path := range []string{"/admin/comments", "/admin/users", "/admin/outbox", "/admin/jobs", "/admin/system"} {
		w := e.do(http.MethodGet, path, nil, ownerCookie)
		require.Equal(t, http.StatusOK, w.Code, path)
		forms := strings.Split(w.Body.String(), "<form")[1:]
		require.NotEmpty(t, forms, path)
		for _, form := range forms {
			opening, _, ok := strings.Cut(form, ">")
			require.True(t, ok, path)
			assert.True(t, strings.Contains(opening, `method="post"`) || strings.Contains(opening, `method="dialog"`), "%s form must not fall back to GET: %s", path, opening)
		}
	}
}

func TestAdminCommentsPage_ProvidesOnlyConfiguredBlogOriginForLinks(t *testing.T) {
	e := newTestEnv(t)
	_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	w := e.do(http.MethodGet, "/admin/comments", nil, ownerCookie)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `data-site-origin="https://blog.example.com"`)
	assert.Contains(t, w.Body.String(), `type="datetime-local" name="created_after"`)
	assert.Contains(t, w.Body.String(), `type="datetime-local" name="created_before"`)
	assert.Contains(t, w.Body.String(), `data-field-error="created_before"`)
	assert.Contains(t, w.Body.String(), `class="filter-bar filter-bar-wide page-enter"`)
}

func TestAdminPages_ContainNoRemoteOrInlineExecutableContent(t *testing.T) {
	e := newTestEnv(t)
	_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	for _, path := range []string{"/admin", "/admin/comments", "/admin/users", "/admin/outbox", "/admin/jobs", "/admin/system"} {
		w := e.do(http.MethodGet, path, nil, ownerCookie)
		require.Equal(t, http.StatusOK, w.Code)
		body := strings.ToLower(w.Body.String())
		assert.NotRegexp(t, `<(?:script|link)[^>]+https?://`, body, path)
		assert.NotRegexp(t, `\son[a-z]+\s*=`, body, path)
		assert.NotRegexp(t, `\sstyle\s*=`, body, path)
	}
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
