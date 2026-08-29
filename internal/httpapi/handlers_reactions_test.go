package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/ratelimit"
)

func TestReactions_PutDelete(t *testing.T) {
	e := newTestEnv(t)
	_, ck := e.loginAs(1, "alice")

	w := e.do(http.MethodPut, "/api/reactions", map[string]any{"target_type": "page", "key": "/post", "title": "P", "emoji": "heart"}, ck)
	require.Equal(t, 200, w.Code, w.Body.String())
	assert.JSONEq(t, `{"reactions":{"heart":1},"viewer_reactions":["heart"]}`, w.Body.String())

	w = e.do(http.MethodGet, "/api/pages/thread?key=/post", nil, ck)
	th := decodeJSON[map[string]any](t, w)
	assert.Equal(t, map[string]any{"heart": 1.0}, th["page"].(map[string]any)["reactions"])

	w = e.do(http.MethodDelete, "/api/reactions", map[string]any{"target_type": "page", "key": "/post", "emoji": "heart"}, ck)
	require.Equal(t, 200, w.Code)
	assert.JSONEq(t, `{"reactions":{},"viewer_reactions":[]}`, w.Body.String())

	w = e.do(http.MethodPut, "/api/reactions", map[string]any{"target_type": "page", "key": "/post", "emoji": "nope"}, ck)
	assert.Equal(t, 400, w.Code)
	w = e.do(http.MethodPut, "/api/reactions", map[string]any{"target_type": "page", "key": "/post", "emoji": "heart"})
	assert.Equal(t, 401, w.Code)
}

func TestPageViewerReactions_BatchAndAnonymousProjection(t *testing.T) {
	e := newTestEnv(t)
	_, mine := e.loginAs(8303, "mine")
	_, other := e.loginAs(8304, "other")

	w := e.do(http.MethodPut, "/api/reactions", map[string]any{
		"target_type": "page", "key": "/a", "emoji": "heart",
	}, mine)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = e.do(http.MethodPut, "/api/reactions", map[string]any{
		"target_type": "page", "key": "/a", "emoji": "eyes",
	}, other)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = e.do(http.MethodPut, "/api/reactions", map[string]any{
		"target_type": "page", "key": "/b", "emoji": "laugh",
	}, other)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	w = e.do(http.MethodGet, "/api/pages/viewer-reactions?key=/a/&key=/b&key=/missing&key=/a", nil, mine)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assert.JSONEq(t, `{ "/a": ["heart"], "/b": [], "/missing": [] }`, w.Body.String())

	w = e.do(http.MethodGet, "/api/pages/viewer-reactions?key=/a/&key=/b", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.JSONEq(t, `{ "/a": [], "/b": [] }`, w.Body.String())

	w = e.doFrom(http.MethodGet, "/api/pages/viewer-reactions?key=/a", nil, "https://evil.example", mine)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
	assert.Empty(t, w.Header().Get("Access-Control-Allow-Credentials"))
}

func TestReactions_RateLimited(t *testing.T) {
	// 固定时钟：不管墙上时间跑多快，60 次之后都不会补回令牌。
	fixed := time.Unix(1700000000, 0)
	e := newTestEnv(t, withReactLimiter(ratelimit.NewWithClock(60, time.Minute, func() time.Time { return fixed })))
	_, ck := e.loginAs(1, "alice")

	var w *httptest.ResponseRecorder
	for i := 0; i < 61; i++ {
		w = e.do(http.MethodPut, "/api/reactions", map[string]any{"target_type": "page", "key": "/post", "emoji": "heart"}, ck)
		if i < 60 {
			require.Equal(t, 200, w.Code, "第 %d 次应放行：%s", i+1, w.Body.String())
		}
	}
	require.Equal(t, 429, w.Code, w.Body.String())
	assert.Equal(t, "rate_limited", errCode(t, w))
	retry, err := strconv.Atoi(w.Header().Get("Retry-After"))
	require.NoError(t, err, "Retry-After 必须存在且是整数")
	assert.GreaterOrEqual(t, retry, 1)
}
