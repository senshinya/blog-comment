package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/notify"
	"github.com/senshinya/blog-comment/internal/store"
)

func TestUnsubscribe_GetAndPost(t *testing.T) {
	e := newTestEnv(t)
	u, _ := e.loginAs(7, "alice")
	require.True(t, u.NotifyReplies)
	tok := notify.GlobalUnsubscribeToken(e.cfg.SessionSecret, u.ID)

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

	for _, tok := range []string{"", "garbage", notify.GlobalUnsubscribeToken([]byte(strings.Repeat("x", 32)), u.ID)} {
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
	tok := notify.GlobalUnsubscribeToken(e.cfg.SessionSecret, 424242)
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
		tok := notify.GlobalUnsubscribeToken(e.cfg.SessionSecret, u.ID)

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

func TestScopedUnsubscribe_PageOnlyAndCancelsUnsent(t *testing.T) {
	e := newTestEnv(t)
	user, _ := e.loginAs(71, "page-unsubscribe")
	ctx := context.Background()
	for _, key := range []string{"/one", "/two"} {
		page, err := e.store.UpsertPage(ctx, key, key)
		require.NoError(t, err)
		require.NoError(t, e.store.Tx(ctx, func(tx *store.Store) error {
			return tx.SetPageSubscription(ctx, user.ID, page.ID, true)
		}))
	}
	one, err := e.store.GetPageByKey(ctx, "/one")
	require.NoError(t, err)
	commentRow, err := e.store.InsertComment(ctx, store.InsertCommentParams{
		PageID: one.ID, UserID: user.ID, BodyMD: "x", BodyHTML: "x",
	})
	require.NoError(t, err)
	_, err = e.store.EnqueueEmail(ctx, store.EnqueueEmailParams{
		ToEmail: "page@example.com", Subject: "x", BodyText: "x", BodyHTML: "x",
		Kind: notify.KindPageSubscription, CommentID: &commentRow.ID, RecipientUserID: &user.ID,
		SubscriptionPageID: &one.ID, NextAttemptAt: time.Now(),
	})
	require.NoError(t, err)

	token := notify.PageUnsubscribeToken(e.cfg.SessionSecret, user.ID, one.ID)
	w := e.do(http.MethodGet, "/unsubscribe?token="+token, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assertUnsubscribeHTML(t, w, "已退订")
	assert.Contains(t, w.Body.String(), "这篇讨论")
	userAfter, err := e.store.GetUser(ctx, user.ID)
	require.NoError(t, err)
	assert.True(t, userAfter.NotifyReplies, "单篇退订不修改全局开关")
	two, err := e.store.GetPageByKey(ctx, "/two")
	require.NoError(t, err)
	subscribed, err := e.store.IsPageSubscribed(ctx, user.ID, one.ID)
	require.NoError(t, err)
	assert.False(t, subscribed)
	subscribed, err = e.store.IsPageSubscribed(ctx, user.ID, two.ID)
	require.NoError(t, err)
	assert.True(t, subscribed)
	outbox, err := e.store.ListOutboxByComment(ctx, commentRow.ID)
	require.NoError(t, err)
	require.Len(t, outbox, 1)
	assert.Equal(t, "cancelled", outbox[0].Status)
}

func assertUnsubscribeHTML(t *testing.T, w *httptest.ResponseRecorder, bodyContains string) {
	t.Helper()
	assert.Equal(t, "default-src 'self'", w.Header().Get("Content-Security-Policy"))
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assert.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"))
	assert.Contains(t, w.Body.String(), bodyContains)
}
