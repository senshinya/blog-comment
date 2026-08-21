package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func enqueue(t *testing.T, s *store.Store, commentID *int64, kind, to string, at time.Time) bool {
	t.Helper()
	ok, err := s.EnqueueEmail(context.Background(), store.EnqueueEmailParams{
		ToEmail: to, Subject: "主题", BodyText: "文本", BodyHTML: "<p>html</p>", Kind: kind, CommentID: commentID,
		Headers: map[string]string{"Reply-To": "a@b.com"}, NextAttemptAt: at,
	})
	require.NoError(t, err)
	return ok
}

func TestOutbox_EnqueueDedupAndGet(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 1)
	pg := mkPage(t, s, "/p")
	c, err := s.InsertComment(ctx, store.InsertCommentParams{PageID: pg.ID, UserID: u.ID, BodyMD: "x", BodyHTML: "x"})
	require.NoError(t, err)
	now := time.Now().Truncate(time.Microsecond)

	assert.True(t, enqueue(t, s, &c.ID, "owner_new_comment", "o@x.com", now))
	assert.False(t, enqueue(t, s, &c.ID, "owner_new_comment", "o@x.com", now), "同 (comment_id, kind, to) 不重复入队")
	assert.True(t, enqueue(t, s, &c.ID, "reply", "o@x.com", now), "kind 不同可以")

	list, err := s.ListOutboxByComment(ctx, c.ID)
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, "owner_new_comment", list[0].Kind)
	assert.Equal(t, "pending", list[0].Status)
	assert.Equal(t, map[string]string{"Reply-To": "a@b.com"}, list[0].Headers)
	assert.Equal(t, 0, list[0].Attempts)

	got, err := s.GetOutboxEmail(ctx, list[0].ID)
	require.NoError(t, err)
	assert.Equal(t, "主题", got.Subject)
	_, err = s.GetOutboxEmail(ctx, 9999)
	assert.ErrorIs(t, err, apperr.ErrNotFound)
}

func TestOutbox_ClaimAndMark(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Microsecond)
	enqueue(t, s, nil, "reply", "a@x.com", now.Add(-time.Minute)) // 到期
	enqueue(t, s, nil, "reply", "b@x.com", now.Add(-time.Second)) // 到期
	enqueue(t, s, nil, "reply", "c@x.com", now.Add(time.Hour))    // 未到期

	var claimed []store.OutboxEmail
	err := s.Tx(ctx, func(tx *store.Store) error {
		var err error
		claimed, err = tx.ClaimPendingEmails(ctx, now, 10)
		return err
	})
	require.NoError(t, err)
	require.Len(t, claimed, 2)
	assert.Equal(t, "a@x.com", claimed[0].ToEmail)
	assert.Equal(t, "b@x.com", claimed[1].ToEmail)

	// limit 生效
	err = s.Tx(ctx, func(tx *store.Store) error {
		got, err := tx.ClaimPendingEmails(ctx, now, 1)
		require.Len(t, got, 1)
		return err
	})
	require.NoError(t, err)

	require.NoError(t, s.MarkEmailSent(ctx, claimed[0].ID, now))
	require.NoError(t, s.MarkEmailFailed(ctx, claimed[1].ID, "boom", now.Add(time.Minute), false))

	a, _ := s.GetOutboxEmail(ctx, claimed[0].ID)
	assert.Equal(t, "sent", a.Status)
	require.NotNil(t, a.SentAt)
	assert.WithinDuration(t, now, *a.SentAt, time.Second)

	b, _ := s.GetOutboxEmail(ctx, claimed[1].ID)
	assert.Equal(t, "pending", b.Status)
	assert.Equal(t, 1, b.Attempts)
	require.NotNil(t, b.LastError)
	assert.Equal(t, "boom", *b.LastError)
	assert.WithinDuration(t, now.Add(time.Minute), b.NextAttemptAt, time.Second)

	require.NoError(t, s.MarkEmailFailed(ctx, claimed[1].ID, "boom2", now.Add(time.Hour), true))
	b, _ = s.GetOutboxEmail(ctx, claimed[1].ID)
	assert.Equal(t, "dead", b.Status)
	assert.Equal(t, 2, b.Attempts)

	// sent / dead 的不会再被取到
	err = s.Tx(ctx, func(tx *store.Store) error {
		got, err := tx.ClaimPendingEmails(ctx, now.Add(2*time.Hour), 10)
		require.Len(t, got, 1)
		assert.Equal(t, "c@x.com", got[0].ToEmail)
		require.NoError(t, tx.MarkEmailCancelled(ctx, got[0].ID))
		return err
	})
	require.NoError(t, err)
	c, _ := s.GetOutboxEmail(ctx, claimed[1].ID+1)
	assert.Equal(t, "cancelled", c.Status)

	assert.ErrorIs(t, s.MarkEmailSent(ctx, 9999, now), apperr.ErrNotFound)
}
