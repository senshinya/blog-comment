package httpapi

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreateComment(t *testing.T) {
	e := newTestEnv(t)
	_, ck := e.loginAs(1, "alice")

	w := e.do(http.MethodPost, "/api/comments", map[string]any{"key": "/post", "title": "帖子", "body_md": "**hi**"}, ck)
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
	_, hasDeleted := body["deleted"]
	assert.False(t, hasDeleted)
}

func TestCreateComment_Errors(t *testing.T) {
	e := newTestEnv(t)
	_, ck := e.loginAs(1, "alice")

	w := e.do(http.MethodPost, "/api/comments", map[string]any{"key": "/post", "body_md": "x"})
	assert.Equal(t, 401, w.Code)

	w = e.do(http.MethodPost, "/api/comments", map[string]any{"key": "nope", "body_md": "x"}, ck)
	assert.Equal(t, 400, w.Code)
	assert.Equal(t, "validation", errCode(t, w))

	w = e.do(http.MethodPost, "/api/comments", map[string]any{"key": "/post", "body_md": "1"}, ck)
	require.Equal(t, 201, w.Code)
	w = e.do(http.MethodPost, "/api/comments", map[string]any{"key": "/post", "body_md": "2"}, ck)
	assert.Equal(t, 429, w.Code)
	assert.Equal(t, "rate_limited", errCode(t, w))
	assert.NotEmpty(t, w.Header().Get("Retry-After"))
	assert.NotNil(t, decodeJSON[errorBody](t, w).Error.RetryAfter)
}
