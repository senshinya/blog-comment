package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/notify"
)

func TestUnsubscribe_GetAndPost(t *testing.T) {
	e := newTestEnv(t)
	u, _ := e.loginAs(7, "alice")
	require.True(t, u.NotifyReplies)
	tok := notify.UnsubscribeToken(e.cfg.SessionSecret, u.ID)

	w := e.do(http.MethodGet, "/unsubscribe?token="+tok, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assertUnsubscribeHTML(t, w, "已退订")
	assert.NotContains(t, w.Body.String(), tok)
	assert.NotContains(t, w.Body.String(), "alice")
	assert.NotContains(t, w.Body.String(), string(e.cfg.SessionSecret))
	got, err := e.store.GetUser(context.Background(), u.ID)
	require.NoError(t, err)
	assert.False(t, got.NotifyReplies)

	// 重新打开后，POST（一键退订，无 Origin、表单体）同样生效。
	require.NoError(t, e.store.SetNotifyReplies(context.Background(), u.ID, true))
	req := httptest.NewRequest(http.MethodPost, "/unsubscribe?token="+tok, strings.NewReader("List-Unsubscribe=One-Click"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assertUnsubscribeHTML(t, rec, "已退订")
	assert.NotContains(t, rec.Body.String(), tok)
	assert.NotContains(t, rec.Body.String(), "alice")
	assert.NotContains(t, rec.Body.String(), string(e.cfg.SessionSecret))
	got, err = e.store.GetUser(context.Background(), u.ID)
	require.NoError(t, err)
	assert.False(t, got.NotifyReplies)
}

func TestUnsubscribe_BadToken(t *testing.T) {
	e := newTestEnv(t)
	u, _ := e.loginAs(7, "alice")
	require.True(t, u.NotifyReplies)

	for _, tok := range []string{"", "garbage", notify.UnsubscribeToken([]byte(strings.Repeat("x", 32)), u.ID)} {
		w := e.do(http.MethodGet, "/unsubscribe?token="+tok, nil)
		require.Equal(t, http.StatusBadRequest, w.Code, "token %q: %s", tok, w.Body.String())
		assertUnsubscribeHTML(t, w, "无效")
		if tok != "" {
			assert.NotContains(t, w.Body.String(), tok)
		}
		assert.NotContains(t, w.Body.String(), "alice")
		assert.NotContains(t, w.Body.String(), string(e.cfg.SessionSecret))
	}

	got, err := e.store.GetUser(context.Background(), u.ID)
	require.NoError(t, err)
	assert.True(t, got.NotifyReplies)
}

func TestUnsubscribe_UnknownUserIsStill200(t *testing.T) {
	e := newTestEnv(t)
	tok := notify.UnsubscribeToken(e.cfg.SessionSecret, 424242)
	w := e.do(http.MethodGet, "/unsubscribe?token="+tok, nil)
	require.Equal(t, http.StatusOK, w.Code, "不暴露用户是否存在: %s", w.Body.String())
	assertUnsubscribeHTML(t, w, "已退订")
	assert.NotContains(t, w.Body.String(), tok)
	assert.NotContains(t, w.Body.String(), "424242")
	assert.NotContains(t, w.Body.String(), string(e.cfg.SessionSecret))
}

func TestUnsubscribe_IgnoresSessionCookies(t *testing.T) {
	t.Run("有效会话不续期", func(t *testing.T) {
		e := newTestEnv(t)
		u, sessionCookie := e.loginAs(7, "alice")
		tok := notify.UnsubscribeToken(e.cfg.SessionSecret, u.ID)

		w := e.do(http.MethodGet, "/unsubscribe?token="+tok, nil, sessionCookie)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assertUnsubscribeHTML(t, w, "已退订")
		assert.Empty(t, w.Header().Values("Set-Cookie"), "退订端点不应读取或续期会话")
		got, err := e.store.GetUser(context.Background(), u.ID)
		require.NoError(t, err)
		assert.False(t, got.NotifyReplies)
	})

	t.Run("无效会话不清 cookie", func(t *testing.T) {
		e := newTestEnv(t)
		invalidCookie := &http.Cookie{Name: auth.CookieName, Value: "not-a-session"}

		w := e.do(http.MethodGet, "/unsubscribe?token=garbage", nil, invalidCookie)
		require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
		assertUnsubscribeHTML(t, w, "无效")
		assert.Empty(t, w.Header().Values("Set-Cookie"), "退订端点不应读取或清理会话")
	})
}

func assertUnsubscribeHTML(t *testing.T, w *httptest.ResponseRecorder, bodyContains string) {
	t.Helper()
	assert.Equal(t, "default-src 'self'", w.Header().Get("Content-Security-Policy"))
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assert.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"))
	assert.Contains(t, w.Body.String(), bodyContains)
}
