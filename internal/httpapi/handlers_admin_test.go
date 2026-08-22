package httpapi

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAdminBanFlow(t *testing.T) {
	e := newTestEnv(t)
	alice, aliceCk := e.loginAs(1, "alice")
	_, bobCk := e.loginAs(2, "bob")
	owner, ownerCk := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	banPath := fmt.Sprintf("/api/admin/users/%d/ban", alice.ID)

	// 非博主 / 匿名
	w := e.do(http.MethodPost, banPath, map[string]any{"reason": "x"}, bobCk)
	assert.Equal(t, 403, w.Code)
	assert.Equal(t, "forbidden", errCode(t, w))
	w = e.do(http.MethodGet, "/api/admin/bans", nil, bobCk)
	assert.Equal(t, 403, w.Code)
	w = e.do(http.MethodGet, "/api/admin/bans", nil)
	assert.Equal(t, 401, w.Code)

	// 博主封禁并删评论
	w = e.do(http.MethodPost, "/api/comments", map[string]any{"key": "/p", "body_md": "spam", "subscribe_page": false}, aliceCk)
	require.Equal(t, 201, w.Code)
	w = e.do(http.MethodPost, banPath, map[string]any{"reason": "刷屏", "delete_comments": true}, ownerCk)
	require.Equal(t, 200, w.Code, w.Body.String())
	body := decodeJSON[map[string]any](t, w)
	assert.NotNil(t, body["banned_at"])
	assert.Equal(t, "刷屏", body["ban_reason"])
	_, hasEmail := body["email"]
	assert.True(t, hasEmail, "owner 管理接口返回完整邮箱字段")

	w = e.do(http.MethodPost, "/api/comments", map[string]any{"key": "/p", "body_md": "again", "subscribe_page": false}, aliceCk)
	assert.Equal(t, 403, w.Code)
	assert.Equal(t, "banned", errCode(t, w))

	w = e.do(http.MethodGet, "/api/pages/thread?key=/p", nil)
	assert.Equal(t, 0.0, decodeJSON[map[string]any](t, w)["total_comments"])

	w = e.do(http.MethodGet, "/api/admin/bans", nil, ownerCk)
	require.Equal(t, 200, w.Code)
	list := decodeJSON[map[string][]map[string]any](t, w)["users"]
	require.Len(t, list, 1)
	assert.Equal(t, "alice", list[0]["login"])
	_, hasEmail = list[0]["email"]
	assert.True(t, hasEmail)

	// 解封
	w = e.do(http.MethodDelete, banPath, nil, ownerCk)
	require.Equal(t, 200, w.Code)
	assert.Nil(t, decodeJSON[map[string]any](t, w)["banned_at"])

	// 封自己
	w = e.do(http.MethodPost, fmt.Sprintf("/api/admin/users/%d/ban", owner.ID), map[string]any{}, ownerCk)
	assert.Equal(t, 400, w.Code)
}
