package store_test

import (
	"context"
	"errors"
	"sync"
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

func TestOutbox_RecipientProjectionRoundTrip(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	recipient := mkUser(t, s, 9001)
	author := mkUser(t, s, 9002)
	pg := mkPage(t, s, "/recipient-projection")
	c, err := s.InsertComment(ctx, store.InsertCommentParams{
		PageID: pg.ID, UserID: author.ID, BodyMD: "x", BodyHTML: "x",
	})
	require.NoError(t, err)
	now := time.Now().Truncate(time.Microsecond)

	ok, err := s.EnqueueEmail(ctx, store.EnqueueEmailParams{
		ToEmail: "recipient@example.com", Subject: "主题", BodyText: "文本", BodyHTML: "<p>html</p>",
		Kind: "page_subscription", CommentID: &c.ID, RecipientUserID: &recipient.ID,
		SubscriptionPageID: &pg.ID, NextAttemptAt: now,
	})
	require.NoError(t, err)
	assert.True(t, ok)

	rows, err := s.ListOutboxByComment(ctx, c.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, &recipient.ID, rows[0].RecipientUserID)
	assert.Equal(t, &pg.ID, rows[0].SubscriptionPageID)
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

func TestAdminOutboxCancelAndRetryEnforceStrictStates(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	now := time.Date(2026, 8, 22, 3, 4, 5, 123456000, time.UTC)
	raw := "535 AUTH failed for recipient@example.com password=secret"
	pendingID := insertAdminOutboxFixture(t, st, adminOutboxFixture{ToEmail: "pending@example.com", Status: "pending", CreatedAt: now})
	deadID := insertAdminOutboxFixture(t, st, adminOutboxFixture{
		ToEmail: "dead@example.com", Status: "dead", Attempts: 5, LastError: &raw,
		CreatedAt: now, NextAttemptAt: now.Add(-time.Hour), SentAt: timePtr(now.Add(-time.Minute)),
	})
	sentID := insertAdminOutboxFixture(t, st, adminOutboxFixture{ToEmail: "sent@example.com", Status: "sent", CreatedAt: now, SentAt: timePtr(now)})
	cancelledID := insertAdminOutboxFixture(t, st, adminOutboxFixture{ToEmail: "cancelled@example.com", Status: "cancelled", CreatedAt: now})

	require.NoError(t, st.CancelPendingEmail(ctx, pendingID))
	pending, err := st.GetOutboxEmail(ctx, pendingID)
	require.NoError(t, err)
	assert.Equal(t, "cancelled", pending.Status)
	assert.ErrorIs(t, st.CancelPendingEmail(ctx, pendingID), apperr.ErrConflict)
	assert.ErrorIs(t, st.CancelPendingEmail(ctx, deadID), apperr.ErrConflict)
	assert.ErrorIs(t, st.CancelPendingEmail(ctx, 999999), apperr.ErrNotFound)

	retryAt := now.Add(time.Hour)
	require.NoError(t, st.RetryDeadEmail(ctx, deadID, retryAt))
	dead, err := st.GetOutboxEmail(ctx, deadID)
	require.NoError(t, err)
	assert.Equal(t, "pending", dead.Status)
	assert.Zero(t, dead.Attempts)
	assert.Nil(t, dead.LastError)
	assert.Nil(t, dead.SentAt)
	assert.True(t, retryAt.Equal(dead.NextAttemptAt), "%s != %s", retryAt, dead.NextAttemptAt)
	assert.ErrorIs(t, st.RetryDeadEmail(ctx, deadID, retryAt), apperr.ErrConflict)
	assert.ErrorIs(t, st.RetryDeadEmail(ctx, sentID, retryAt), apperr.ErrConflict)
	assert.ErrorIs(t, st.RetryDeadEmail(ctx, cancelledID, retryAt), apperr.ErrConflict)
	assert.ErrorIs(t, st.RetryDeadEmail(ctx, 999999, retryAt), apperr.ErrNotFound)
}

func TestAdminOutboxRetryReturnsTerminalErrorAtomically(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	now := time.Date(2026, 8, 22, 3, 45, 0, 0, time.UTC)
	raw := "dial tcp smtp.internal:25: connection refused for terminal@example.com"
	deadID := insertAdminOutboxFixture(t, st, adminOutboxFixture{
		ToEmail: "terminal@example.com", Status: "dead", Attempts: 5, LastError: &raw, CreatedAt: now,
	})
	pendingID := insertAdminOutboxFixture(t, st, adminOutboxFixture{
		ToEmail: "pending-terminal@example.com", Status: "pending", CreatedAt: now,
	})

	cleared, err := st.RetryDeadEmailWithLastError(ctx, deadID, now.Add(time.Minute))
	require.NoError(t, err)
	require.NotNil(t, cleared)
	assert.Equal(t, raw, *cleared)
	email, err := st.GetOutboxEmail(ctx, deadID)
	require.NoError(t, err)
	assert.Equal(t, "pending", email.Status)
	assert.Nil(t, email.LastError)
	_, err = st.RetryDeadEmailWithLastError(ctx, pendingID, now)
	assert.ErrorIs(t, err, apperr.ErrConflict)
	_, err = st.RetryDeadEmailWithLastError(ctx, 999999, now)
	assert.ErrorIs(t, err, apperr.ErrNotFound)
}

func TestAdminOutboxConcurrentCommandsLinearize(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	now := time.Date(2026, 8, 22, 4, 0, 0, 0, time.UTC)
	pendingID := insertAdminOutboxFixture(t, st, adminOutboxFixture{ToEmail: "pending@example.com", Status: "pending", CreatedAt: now})
	deadID := insertAdminOutboxFixture(t, st, adminOutboxFixture{ToEmail: "dead@example.com", Status: "dead", CreatedAt: now})

	assertOneSuccessOneConflict := func(t *testing.T, command func() error) {
		t.Helper()
		start := make(chan struct{})
		errs := make(chan error, 2)
		var wg sync.WaitGroup
		wg.Add(2)
		for i := 0; i < 2; i++ {
			go func() {
				defer wg.Done()
				<-start
				errs <- command()
			}()
		}
		close(start)
		wg.Wait()
		close(errs)
		var succeeded, conflicted int
		for err := range errs {
			switch {
			case err == nil:
				succeeded++
			case errors.Is(err, apperr.ErrConflict):
				conflicted++
			default:
				t.Fatalf("unexpected error: %v", err)
			}
		}
		assert.Equal(t, 1, succeeded)
		assert.Equal(t, 1, conflicted)
	}

	assertOneSuccessOneConflict(t, func() error { return st.CancelPendingEmail(ctx, pendingID) })
	assertOneSuccessOneConflict(t, func() error { return st.RetryDeadEmail(ctx, deadID, now) })
}

func TestAdminOutboxWorkerClaimInterleavesWithCancelAndRetry(t *testing.T) {
	st := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	now := time.Date(2026, 8, 22, 5, 0, 0, 0, time.UTC)
	pendingID := insertAdminOutboxFixture(t, st, adminOutboxFixture{
		ToEmail: "claimed@example.com", Status: "pending", CreatedAt: now, NextAttemptAt: now.Add(-time.Second),
	})

	workerLocked := make(chan struct{})
	finishWorker := make(chan struct{})
	workerDone := make(chan error, 1)
	go func() {
		workerDone <- st.Tx(ctx, func(tx *store.Store) error {
			claimed, err := tx.ClaimPendingEmails(ctx, now, 10)
			if err != nil {
				return err
			}
			if len(claimed) != 1 || claimed[0].ID != pendingID {
				return errors.New("worker did not claim expected message")
			}
			close(workerLocked)
			select {
			case <-finishWorker:
			case <-ctx.Done():
				return ctx.Err()
			}
			return tx.MarkEmailSent(ctx, pendingID, now)
		})
	}()
	<-workerLocked
	cancelDone := make(chan error, 1)
	go func() { cancelDone <- st.CancelPendingEmail(ctx, pendingID) }()
	select {
	case err := <-cancelDone:
		t.Fatalf("cancel returned before claimed worker transaction completed: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(finishWorker)
	require.NoError(t, <-workerDone)
	assert.ErrorIs(t, <-cancelDone, apperr.ErrConflict)
	claimedEmail, err := st.GetOutboxEmail(ctx, pendingID)
	require.NoError(t, err)
	assert.Equal(t, "sent", claimedEmail.Status, "cancel must not report success after worker sent the claimed message")

	deadID := insertAdminOutboxFixture(t, st, adminOutboxFixture{
		ToEmail: "retry@example.com", Status: "dead", Attempts: 5, CreatedAt: now, NextAttemptAt: now.Add(-time.Hour),
	})
	retryUpdated := make(chan struct{})
	commitRetry := make(chan struct{})
	retryDone := make(chan error, 1)
	go func() {
		retryDone <- st.Tx(ctx, func(tx *store.Store) error {
			if err := tx.RetryDeadEmail(ctx, deadID, now); err != nil {
				return err
			}
			close(retryUpdated)
			select {
			case <-commitRetry:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	<-retryUpdated
	var beforeCommit []store.OutboxEmail
	err = st.Tx(ctx, func(tx *store.Store) error {
		var claimErr error
		beforeCommit, claimErr = tx.ClaimPendingEmails(ctx, now, 10)
		return claimErr
	})
	require.NoError(t, err)
	assert.Empty(t, beforeCommit, "worker must not observe an uncommitted retry")
	close(commitRetry)
	require.NoError(t, <-retryDone)
	err = st.Tx(ctx, func(tx *store.Store) error {
		claimed, claimErr := tx.ClaimPendingEmails(ctx, now, 10)
		require.Len(t, claimed, 1)
		assert.Equal(t, deadID, claimed[0].ID)
		return claimErr
	})
	require.NoError(t, err)
}
