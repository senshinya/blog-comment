package httpapi

import (
	"context"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/notify"
	"github.com/senshinya/blog-comment/internal/store"
)

func TestMe_Anonymous(t *testing.T) {
	e := newTestEnv(t)
	w := e.do(http.MethodGet, "/api/me", nil)
	require.Equal(t, 200, w.Code)
	assert.JSONEq(t, `{"user":null}`, w.Body.String())
}

func TestMe_LoggedInAndOwner(t *testing.T) {
	e := newTestEnv(t)
	_, ck := e.loginAs(1, "alice")
	w := e.do(http.MethodGet, "/api/me", nil, ck)
	require.Equal(t, 200, w.Code)
	body := decodeJSON[meResponse](t, w)
	assert.Equal(t, "alice", body.User.Login)
	assert.Equal(t, e.cfg.PublicURL+"/avatar/"+strconv.FormatInt(body.User.ID, 10), body.User.AvatarURL)
	assert.False(t, body.IsOwner)
	assert.True(t, body.NotifyReplies)
	assert.False(t, body.Banned)
	assert.Nil(t, body.User.Email)

	_, ownerCk := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	w = e.do(http.MethodGet, "/api/me", nil, ownerCk)
	assert.True(t, decodeJSON[meResponse](t, w).IsOwner)
}

func TestMe_Patch(t *testing.T) {
	e := newTestEnv(t)
	_, ck := e.loginAs(1, "alice")

	w := e.do(http.MethodPatch, "/api/me", map[string]any{"notify_replies": false}, ck)
	require.Equal(t, 200, w.Code, w.Body.String())
	assert.False(t, decodeJSON[meResponse](t, w).NotifyReplies)

	w = e.do(http.MethodGet, "/api/me", nil, ck)
	assert.False(t, decodeJSON[meResponse](t, w).NotifyReplies)

	w = e.do(http.MethodPatch, "/api/me", map[string]any{}, ck)
	assert.Equal(t, 400, w.Code)
	assert.Equal(t, "validation", errCode(t, w))

	w = e.do(http.MethodPatch, "/api/me", map[string]any{"notify_replies": true})
	assert.Equal(t, 401, w.Code)
	assert.Equal(t, "unauthorized", errCode(t, w))
}

func TestNotifyRepliesCancelsUserDirectedUnsentMail(t *testing.T) {
	e := newTestEnv(t)
	user, cookie := e.loginAs(18, "cancel-mail")
	ctx := context.Background()
	page, err := e.store.UpsertPage(ctx, "/cancel-mail", "")
	require.NoError(t, err)
	commentRow, err := e.store.InsertComment(ctx, store.InsertCommentParams{
		PageID: page.ID, UserID: user.ID, BodyMD: "x", BodyHTML: "x",
	})
	require.NoError(t, err)
	for _, kind := range []string{notify.KindReply, notify.KindPageSubscription} {
		_, err = e.store.EnqueueEmail(ctx, store.EnqueueEmailParams{
			ToEmail: kind + "@example.com", Subject: "x", BodyText: "x", BodyHTML: "x", Kind: kind,
			CommentID: &commentRow.ID, RecipientUserID: &user.ID, SubscriptionPageID: &page.ID, NextAttemptAt: time.Now(),
		})
		require.NoError(t, err)
	}

	w := e.do(http.MethodPatch, "/api/me", map[string]any{"notify_replies": false}, cookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	rows, err := e.store.ListOutboxByComment(ctx, commentRow.ID)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	for _, row := range rows {
		assert.Equal(t, "cancelled", row.Status)
	}
}

func TestMe_Banned(t *testing.T) {
	e := newTestEnv(t)
	u, ck := e.loginAs(1, "alice")
	_, err := e.store.BanUser(context.Background(), u.ID, "刷屏")
	require.NoError(t, err)

	w := e.do(http.MethodGet, "/api/me", nil, ck)
	body := decodeJSON[meResponse](t, w)
	assert.True(t, body.Banned)
	require.NotNil(t, body.BanReason)
	assert.Equal(t, "刷屏", *body.BanReason)

	w = e.do(http.MethodPatch, "/api/me", map[string]any{"notify_replies": false}, ck)
	assert.Equal(t, 403, w.Code)
	assert.Equal(t, "banned", errCode(t, w))
}
