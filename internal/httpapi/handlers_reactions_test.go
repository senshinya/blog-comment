package httpapi

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

func TestReactions_RateLimited(t *testing.T) {
	e := newTestEnv(t)
	_, ck := e.loginAs(1, "alice")
	var last int
	for i := 0; i < 61; i++ {
		w := e.do(http.MethodPut, "/api/reactions", map[string]any{"target_type": "page", "key": "/post", "emoji": "heart"}, ck)
		last = w.Code
	}
	assert.Equal(t, 429, last)
}
