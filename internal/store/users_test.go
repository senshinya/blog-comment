package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestUpsertUserFromOAuth_CreateThenRefresh(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()

	u, err := s.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: 42, Login: "alice", Name: "Alice", AvatarURL: "https://a/1", Email: ptr("a@x.com")})
	require.NoError(t, err)
	assert.Equal(t, "alice", u.Login)
	require.NotNil(t, u.Email)
	assert.Equal(t, "a@x.com", *u.Email)
	require.NotNil(t, u.EmailSource)
	assert.Equal(t, "oauth", *u.EmailSource)
	assert.True(t, u.NotifyReplies)
	assert.False(t, u.Banned())

	// 再次登录没取到邮箱：资料刷新，邮箱与来源保留
	u2, err := s.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: 42, Login: "alice2", Name: "A", AvatarURL: "https://a/2"})
	require.NoError(t, err)
	assert.Equal(t, u.ID, u2.ID)
	assert.Equal(t, "alice2", u2.Login)
	assert.Equal(t, "https://a/2", u2.AvatarURL)
	assert.Equal(t, "a@x.com", *u2.Email)
	assert.Equal(t, "oauth", *u2.EmailSource)
}

func TestUpsertUserFromOAuth_NoEmailStaysNull(t *testing.T) {
	s := storetest.Open(t)
	u, err := s.UpsertUserFromOAuth(context.Background(), store.UpsertUserParams{GitHubID: 7, Login: "bob", AvatarURL: "https://a/7"})
	require.NoError(t, err)
	assert.Nil(t, u.Email)
	assert.Nil(t, u.EmailSource)
}

func TestGetUser_NotFound(t *testing.T) {
	s := storetest.Open(t)
	_, err := s.GetUser(context.Background(), 999)
	assert.True(t, errors.Is(err, apperr.ErrNotFound))
}

func TestBanUnbanList(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	a := mkUser(t, s, 1)
	b := mkUser(t, s, 2)

	banned, err := s.BanUser(ctx, a.ID, "刷屏")
	require.NoError(t, err)
	assert.True(t, banned.Banned())
	require.NotNil(t, banned.BanReason)
	assert.Equal(t, "刷屏", *banned.BanReason)

	_, err = s.BanUser(ctx, b.ID, "")
	require.NoError(t, err)

	list, err := s.ListBannedUsers(ctx)
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, b.ID, list[0].ID, "最近封禁的排前面")
	assert.Nil(t, list[0].BanReason, "空原因存 NULL")

	un, err := s.UnbanUser(ctx, a.ID)
	require.NoError(t, err)
	assert.False(t, un.Banned())
	assert.Nil(t, un.BanReason)

	list, err = s.ListBannedUsers(ctx)
	require.NoError(t, err)
	assert.Len(t, list, 1)
}

func TestSetNotifyReplies(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 1)
	require.NoError(t, s.SetNotifyReplies(ctx, u.ID, false))
	got, err := s.GetUser(ctx, u.ID)
	require.NoError(t, err)
	assert.False(t, got.NotifyReplies)
	assert.True(t, errors.Is(s.SetNotifyReplies(ctx, 999, true), apperr.ErrNotFound))
}
