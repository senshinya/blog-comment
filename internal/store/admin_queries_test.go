package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestAdminOverviewCounts(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	since := now.Add(-24 * time.Hour)

	alice := overviewUser(t, st, 1, "alice")
	bob := overviewUser(t, st, 2, "bob")
	carol := overviewUser(t, st, 3, "carol")
	_, err := st.BanUser(ctx, carol.ID, "spam")
	require.NoError(t, err)
	page, err := st.UpsertPage(ctx, "/post", "Post")
	require.NoError(t, err)

	oldAt := since.Add(-time.Second)
	recentAt := since.Add(time.Second)
	oldComment, err := st.InsertComment(ctx, store.InsertCommentParams{
		PageID: page.ID, UserID: carol.ID, BodyMD: "old", BodyHTML: "<p>old</p>", CreatedAt: &oldAt,
	})
	require.NoError(t, err)
	_, err = st.InsertComment(ctx, store.InsertCommentParams{
		PageID: page.ID, UserID: alice.ID, BodyMD: "recent", BodyHTML: "<p>recent</p>", CreatedAt: &recentAt,
	})
	require.NoError(t, err)
	_, err = st.InsertComment(ctx, store.InsertCommentParams{
		PageID: page.ID, UserID: alice.ID, BodyMD: "another recent", BodyHTML: "<p>another recent</p>", CreatedAt: &recentAt,
	})
	require.NoError(t, err)
	deleted, err := st.InsertComment(ctx, store.InsertCommentParams{
		PageID: page.ID, UserID: bob.ID, BodyMD: "deleted", BodyHTML: "<p>deleted</p>", CreatedAt: &recentAt,
	})
	require.NoError(t, err)
	require.NoError(t, st.SoftDeleteComment(ctx, deleted.ID))
	assert.NotZero(t, oldComment.ID)

	oldestPending := now.Add(-2 * time.Hour)
	newerPending := now.Add(-time.Hour)
	deadAt := now.Add(-3 * time.Hour)
	for i, p := range []store.EnqueueEmailParams{
		{ToEmail: "oldest@example.com", Subject: "pending", BodyText: "x", BodyHTML: "x", Kind: "reply", NextAttemptAt: oldestPending},
		{ToEmail: "newer@example.com", Subject: "pending", BodyText: "x", BodyHTML: "x", Kind: "reply", NextAttemptAt: newerPending},
		{ToEmail: "dead@example.com", Subject: "dead", BodyText: "x", BodyHTML: "x", Kind: "reply", NextAttemptAt: deadAt},
	} {
		inserted, enqueueErr := st.EnqueueEmail(ctx, p)
		require.NoError(t, enqueueErr, "email %d", i)
		require.True(t, inserted)
	}
	dead, err := st.ClaimPendingEmails(ctx, now, 10)
	require.NoError(t, err)
	var deadID int64
	for _, email := range dead {
		if email.ToEmail == "dead@example.com" {
			deadID = email.ID
		}
	}
	require.NotZero(t, deadID)
	require.NoError(t, st.MarkEmailFailed(ctx, deadID, "raw smtp secret", now, true))

	got, err := st.GetAdminOverview(ctx, since)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, int64(4), got.CommentsTotal)
	assert.Equal(t, int64(3), got.CommentsRecent, "recent includes newly-created soft-deleted comments")
	assert.Equal(t, int64(1), got.CommentsDeleted)
	assert.Equal(t, int64(3), got.UsersTotal)
	assert.Equal(t, int64(1), got.UsersBanned)
	assert.Equal(t, int64(2), got.UsersRecentActive, "activity is distinct recent comment authors")
	assert.Equal(t, int64(2), got.MailPending)
	assert.Equal(t, int64(1), got.MailDead)
	require.NotNil(t, got.OldestPendingAt)
	assert.WithinDuration(t, oldestPending, *got.OldestPendingAt, time.Second)
}

func TestAdminOverviewHasNilOldestPendingWhenQueueEmpty(t *testing.T) {
	st := storetest.Open(t)
	got, err := st.GetAdminOverview(context.Background(), time.Now().Add(-24*time.Hour))
	require.NoError(t, err)
	assert.Nil(t, got.OldestPendingAt)
}

func overviewUser(t *testing.T, st *store.Store, githubID int64, login string) *store.User {
	t.Helper()
	u, err := st.UpsertUserFromOAuth(context.Background(), store.UpsertUserParams{
		GitHubID: githubID, Login: login, Name: login, AvatarURL: "https://avatars.githubusercontent.com/u/1",
	})
	require.NoError(t, err)
	return u
}
