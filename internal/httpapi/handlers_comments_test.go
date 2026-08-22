package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/ratelimit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreateComment(t *testing.T) {
	e := newTestEnv(t)
	_, ck := e.loginAs(1, "alice")

	w := e.do(http.MethodPost, "/api/comments", map[string]any{"key": "/post", "title": "帖子", "body_md": "**hi**", "subscribe_page": false}, ck)
	require.Equal(t, 201, w.Code, w.Body.String())
	body := decodeJSON[map[string]any](t, w)
	assert.Greater(t, body["id"].(float64), 0.0)
	assert.Nil(t, body["parent_id"])
	assert.Equal(t, 0.0, body["depth"])
	assert.Contains(t, body["body_html"], "<strong>hi</strong>")
	assert.Equal(t, "**hi**", body["body_md"])
	assert.Equal(t, true, body["can_edit"])
	assert.Equal(t, map[string]any{}, body["reactions"])
	assert.Equal(t, []any{}, body["viewer_reactions"])
	assert.Equal(t, "alice", body["user"].(map[string]any)["login"])
	userID := int64(body["user"].(map[string]any)["id"].(float64))
	assert.Equal(t, e.comments.PublicAvatarURL(userID), body["user"].(map[string]any)["avatar_url"])
	_, hasDeleted := body["deleted"]
	assert.False(t, hasDeleted)
}

func TestCreateComment_Errors(t *testing.T) {
	e := newTestEnv(t)
	_, ck := e.loginAs(1, "alice")

	w := e.do(http.MethodPost, "/api/comments", map[string]any{"key": "/post", "body_md": "x"})
	assert.Equal(t, 401, w.Code)

	w = e.do(http.MethodPost, "/api/comments", map[string]any{"key": "nope", "body_md": "x", "subscribe_page": false}, ck)
	assert.Equal(t, 400, w.Code)
	assert.Equal(t, "validation", errCode(t, w))

	w = e.do(http.MethodPost, "/api/comments", map[string]any{"key": "/post", "body_md": "1", "subscribe_page": false}, ck)
	require.Equal(t, 201, w.Code)
	w = e.do(http.MethodPost, "/api/comments", map[string]any{"key": "/post", "body_md": "2", "subscribe_page": false}, ck)
	assert.Equal(t, 429, w.Code)
	assert.Equal(t, "rate_limited", errCode(t, w))
	assert.NotEmpty(t, w.Header().Get("Retry-After"))
	assert.NotNil(t, decodeJSON[errorBody](t, w).Error.RetryAfter)
}

func TestPreviewComment_AuthRenderingAndIndependentRateLimit(t *testing.T) {
	fixed := time.Date(2026, 8, 22, 12, 0, 0, 0, time.UTC)
	e := newTestEnv(t, withPreviewLimiter(ratelimit.NewWithClock(1, time.Minute, func() time.Time { return fixed })))
	previewUser, cookie := e.loginAs(7601, "preview-user")

	w := e.do(http.MethodPost, "/api/comments/preview", map[string]any{"body_md": "**hello**"})
	require.Equal(t, http.StatusUnauthorized, w.Code)

	w = e.do(http.MethodPost, "/api/comments/preview", map[string]any{"body_md": "**hello**"}, cookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "<p><strong>hello</strong></p>\n", decodeJSON[map[string]string](t, w)["body_html"])

	w = e.do(http.MethodPost, "/api/comments/preview", map[string]any{"body_md": "second"}, cookie)
	require.Equal(t, http.StatusTooManyRequests, w.Code)

	e.comments.Now = func() time.Time { return fixed.Add(time.Hour) }
	w = e.do(http.MethodPost, "/api/comments", map[string]any{"key": "/preview-independent", "body_md": "published", "subscribe_page": false}, cookie)
	require.Equal(t, http.StatusCreated, w.Code, "preview limiter must not consume publish quota: %s", w.Body.String())

	w = e.doFrom(http.MethodPost, "/api/comments/preview", map[string]any{"body_md": "x"}, "https://evil.example", cookie)
	assert.Equal(t, http.StatusForbidden, w.Code)
	req := httptest.NewRequest(http.MethodPost, "/api/comments/preview", strings.NewReader(`{"body_md":"x"}`))
	req.Header.Set("Origin", e.cfg.SiteOrigin)
	req.Header.Set("Content-Type", "text/plain")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	_, err := e.store.BanUser(context.Background(), previewUser.ID, "preview banned")
	require.NoError(t, err)
	w = e.do(http.MethodPost, "/api/comments/preview", map[string]any{"body_md": "x"}, cookie)
	assert.Equal(t, http.StatusForbidden, w.Code)
}

func TestPageSubscription_HTTPDesiredStateAndGuards(t *testing.T) {
	e := newTestEnv(t)
	user, cookie := e.loginAs(7620, "subscriber")

	w := e.do(http.MethodPost, "/api/comments", map[string]any{"key": "/missing-desired", "body_md": "x"}, cookie)
	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, "subscribe_page", decodeJSON[errorBody](t, w).Error.Field)

	w = e.do(http.MethodPost, "/api/comments", map[string]any{
		"key": "/subscription-http", "title": "Subscription", "body_md": "x", "subscribe_page": true,
	}, cookie)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	w = e.do(http.MethodGet, "/api/pages/thread?key=/subscription-http", nil, cookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	thread := decodeJSON[map[string]any](t, w)
	assert.Equal(t, true, thread["page"].(map[string]any)["viewer_subscribed"])

	w = e.do(http.MethodPut, "/api/pages/subscription", map[string]any{
		"key": "/subscription-http", "subscribed": false,
	}, cookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, false, decodeJSON[map[string]any](t, w)["subscribed"])

	w = e.do(http.MethodPut, "/api/pages/subscription", map[string]any{
		"key": "/new-subscription", "subscribed": true,
	}, cookie)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	_, err := e.store.GetPageByKey(context.Background(), "/new-subscription")
	assert.ErrorIs(t, err, apperr.ErrNotFound, "订阅接口不得创建任意页面")

	w = e.do(http.MethodPut, "/api/pages/subscription", map[string]any{
		"key": "/subscription-http", "title": "Attacker title", "subscribed": true,
	}, cookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	page, err := e.store.GetPageByKey(context.Background(), "/subscription-http")
	require.NoError(t, err)
	assert.Equal(t, "Subscription", page.Title, "订阅接口不得覆写页面标题")
	subscribed, err := e.store.IsPageSubscribed(context.Background(), user.ID, page.ID)
	require.NoError(t, err)
	assert.True(t, subscribed)

	w = e.do(http.MethodPut, "/api/pages/subscription", map[string]any{"key": "/x", "subscribed": true})
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	w = e.doFrom(http.MethodPut, "/api/pages/subscription", map[string]any{"key": "/x", "subscribed": true}, "https://evil.example", cookie)
	assert.Equal(t, http.StatusForbidden, w.Code)
	_, err = e.store.BanUser(context.Background(), user.ID, "")
	require.NoError(t, err)
	w = e.do(http.MethodPut, "/api/pages/subscription", map[string]any{"key": "/x", "subscribed": true}, cookie)
	assert.Equal(t, http.StatusForbidden, w.Code)
}

func TestThread_InvalidUTF8Key(t *testing.T) {
	e := newTestEnv(t)
	w := e.do(http.MethodGet, "/api/pages/thread?key=/%FF", nil)
	require.Equal(t, 400, w.Code, w.Body.String())
	assert.Equal(t, "validation", errCode(t, w))
}

func TestThreadAndCounts(t *testing.T) {
	e := newTestEnv(t)
	alice, ck := e.loginAs(1, "alice")

	w := e.do(http.MethodPost, "/api/comments", map[string]any{"key": "/post", "title": "T", "body_md": "root", "subscribe_page": false}, ck)
	require.Equal(t, 201, w.Code)
	root := decodeJSON[map[string]any](t, w)
	rootID := int64(root["id"].(float64))

	// 匿名读线程
	w = e.do(http.MethodGet, "/api/pages/thread?key=/post/", nil)
	require.Equal(t, 200, w.Code, w.Body.String())
	th := decodeJSON[map[string]any](t, w)
	page := th["page"].(map[string]any)
	assert.Equal(t, "/post", page["key"])
	assert.Equal(t, "T", page["title"])
	assert.Equal(t, 1.0, th["total_comments"])
	assert.Nil(t, th["next_cursor"])
	comments := th["comments"].([]any)
	require.Len(t, comments, 1)
	_, hasMD := comments[0].(map[string]any)["body_md"]
	assert.False(t, hasMD, "匿名看不到 body_md")

	// 删除后无子评论 → 整条消失
	require.NoError(t, e.store.SoftDeleteComment(context.Background(), rootID))
	_ = alice
	w = e.do(http.MethodGet, "/api/pages/thread?key=/post", nil)
	th = decodeJSON[map[string]any](t, w)
	assert.Empty(t, th["comments"])
	assert.Equal(t, 0.0, th["total_comments"])

	// 空页面
	w = e.do(http.MethodGet, "/api/pages/thread?key=/nothing", nil)
	require.Equal(t, 200, w.Code)
	assert.Nil(t, decodeJSON[map[string]any](t, w)["page"])

	// 参数错误
	w = e.do(http.MethodGet, "/api/pages/thread?key=/post&limit=abc", nil)
	assert.Equal(t, 400, w.Code)
	w = e.do(http.MethodGet, "/api/pages/thread?key=bad", nil)
	assert.Equal(t, 400, w.Code)

	// counts
	w = e.do(http.MethodGet, "/api/pages/counts?key=/post&key=/other", nil)
	require.Equal(t, 200, w.Code, w.Body.String())
	counts := decodeJSON[map[string]map[string]any](t, w)
	assert.Equal(t, 0.0, counts["/post"]["comments"])
	assert.Equal(t, map[string]any{}, counts["/other"]["reactions"])
	w = e.do(http.MethodGet, "/api/pages/counts", nil)
	assert.Equal(t, 400, w.Code)
}

func TestThreadOrderAndFocusHTTP(t *testing.T) {
	e := newTestEnv(t)
	_, cookie := e.loginAs(7401, "focus-user")

	var ids []int64
	for i := range 3 {
		w := e.do(http.MethodPost, "/api/comments", map[string]any{
			"key": "/focus-http", "title": "Focus", "body_md": fmt.Sprintf("root-%d", i), "subscribe_page": false,
		}, cookie)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		ids = append(ids, int64(decodeJSON[map[string]any](t, w)["id"].(float64)))
		e.comments.Now = func() time.Time { return time.Now().Add(time.Duration(i+1) * time.Minute) }
	}

	w := e.do(http.MethodGet, "/api/pages/thread?key=/focus-http&order=desc&limit=2", nil, cookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	thread := decodeJSON[map[string]any](t, w)
	comments := thread["comments"].([]any)
	require.Len(t, comments, 2)
	assert.Equal(t, float64(ids[2]), comments[0].(map[string]any)["id"])

	w = e.do(http.MethodGet, fmt.Sprintf("/api/pages/thread/focus?key=/focus-http&comment_id=%d", ids[1]), nil, cookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	focus := decodeJSON[map[string]any](t, w)
	assert.Equal(t, float64(ids[1]), focus["focus_comment_id"])

	w = e.do(http.MethodGet, "/api/pages/thread?key=/focus-http&order=newest", nil)
	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestEditAndDeleteComment(t *testing.T) {
	e := newTestEnv(t)
	_, alice := e.loginAs(1, "alice")
	_, bob := e.loginAs(2, "bob")
	_, owner := e.loginAs(e.cfg.OwnerGitHubID, "owner")

	w := e.do(http.MethodPost, "/api/comments", map[string]any{"key": "/post", "body_md": "v1", "subscribe_page": false}, alice)
	require.Equal(t, 201, w.Code)
	id := int64(decodeJSON[map[string]any](t, w)["id"].(float64))
	path := fmt.Sprintf("/api/comments/%d", id)

	w = e.do(http.MethodPatch, path, map[string]any{"body_md": "v2"}, alice)
	require.Equal(t, 200, w.Code, w.Body.String())
	assert.Contains(t, decodeJSON[map[string]any](t, w)["body_html"], "v2")

	w = e.do(http.MethodPatch, path, map[string]any{"body_md": "v3"}, bob)
	assert.Equal(t, 403, w.Code)
	assert.Equal(t, "forbidden", errCode(t, w))

	w = e.do(http.MethodPatch, "/api/comments/abc", map[string]any{"body_md": "v3"}, alice)
	assert.Equal(t, 400, w.Code)

	w = e.do(http.MethodDelete, path, nil, bob)
	assert.Equal(t, 403, w.Code)
	w = e.do(http.MethodDelete, path, nil, owner)
	assert.Equal(t, 204, w.Code)
	w = e.do(http.MethodDelete, path, nil, alice)
	assert.Equal(t, 404, w.Code)
	w = e.do(http.MethodDelete, path, nil)
	assert.Equal(t, 401, w.Code)
}
