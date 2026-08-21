package notify_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/notify"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func quietLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func captureLog() (*slog.Logger, *bytes.Buffer) {
	var output bytes.Buffer
	return slog.New(slog.NewTextHandler(&output, nil)), &output
}

type waitForCancelSender struct {
	elapsed chan time.Duration
}

func (s *waitForCancelSender) Send(ctx context.Context, msgs []notify.Message) []error {
	started := time.Now()
	<-ctx.Done()
	s.elapsed <- time.Since(started)
	errs := make([]error, len(msgs))
	for i := range errs {
		errs[i] = ctx.Err()
	}
	return errs
}

func enqueueRaw(t *testing.T, st *store.Store, to, subject, text string, commentID *int64, nextAttemptAt time.Time) int64 {
	t.Helper()
	ctx := context.Background()
	inserted, err := st.EnqueueEmail(ctx, store.EnqueueEmailParams{
		ToEmail:       to,
		Subject:       subject,
		BodyText:      text,
		BodyHTML:      "<p>h</p>",
		Kind:          notify.KindReply,
		CommentID:     commentID,
		Headers:       map[string]string{"List-Unsubscribe": "<x>"},
		NextAttemptAt: nextAttemptAt,
	})
	require.NoError(t, err)
	require.True(t, inserted)

	if commentID != nil {
		rows, err := st.ListOutboxByComment(ctx, *commentID)
		require.NoError(t, err)
		require.NotEmpty(t, rows)
		return rows[len(rows)-1].ID
	}

	var id int64
	require.NoError(t, st.QueryRow(ctx, `SELECT max(id) FROM email_outbox`).Scan(&id))
	return id
}

func derefOr[T any](value *T, fallback T) T {
	if value == nil {
		return fallback
	}
	return *value
}

func TestNextAttempt(t *testing.T) {
	now := time.Date(2026, 8, 21, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name     string
		attempts int
		want     time.Duration
		dead     bool
	}{
		{name: "first", attempts: 1, want: time.Minute},
		{name: "second", attempts: 2, want: 5 * time.Minute},
		{name: "third", attempts: 3, want: 30 * time.Minute},
		{name: "fourth", attempts: 4, want: 2 * time.Hour},
		{name: "fifth is dead", attempts: 5, dead: true},
		{name: "later is dead", attempts: 9, dead: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			next, dead := notify.NextAttempt(now, tt.attempts)
			assert.Equal(t, tt.dead, dead)
			if !tt.dead {
				assert.Equal(t, now.Add(tt.want), next)
			}
		})
	}
}

func TestWorker_SendsAndMarks(t *testing.T) {
	st := storetest.Open(t)
	sender := &notify.MemorySender{}
	worker := notify.NewWorker(st, sender, quietLog())
	now := time.Date(2026, 8, 21, 8, 9, 10, 123456000, time.UTC)
	worker.Now = func() time.Time { return now }

	id1 := enqueueRaw(t, st, "a@x.com", "subject 1", "text 1", nil, now.Add(-time.Second))
	id2 := enqueueRaw(t, st, "b@x.com", "subject 2", "text 2", nil, now.Add(time.Hour))

	claimed, err := worker.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, claimed)
	require.Len(t, sender.Sent, 1)
	assert.Equal(t, "a@x.com", sender.Sent[0].To)
	assert.Equal(t, "<x>", sender.Sent[0].Headers["List-Unsubscribe"])
	assert.Equal(t, id1, sender.Sent[0].ID)

	first, err := st.GetOutboxEmail(context.Background(), id1)
	require.NoError(t, err)
	assert.Equal(t, "sent", first.Status)
	require.NotNil(t, first.SentAt)

	second, err := st.GetOutboxEmail(context.Background(), id2)
	require.NoError(t, err)
	assert.Equal(t, "pending", second.Status)

	claimed, err = worker.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Zero(t, claimed)
}

func TestWorker_RetryBackoffThenDead(t *testing.T) {
	st := storetest.Open(t)
	sender := &notify.MemorySender{FailAll: errors.New("smtp down")}
	worker := notify.NewWorker(st, sender, quietLog())
	now := time.Date(2026, 8, 21, 8, 0, 0, 123456000, time.UTC)
	worker.Now = func() time.Time { return now }
	id := enqueueRaw(t, st, "a@x.com", "subject", "text", nil, now.Add(-time.Second))

	wants := []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour}
	for i, want := range wants {
		claimed, err := worker.RunOnce(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 1, claimed)

		got, err := st.GetOutboxEmail(context.Background(), id)
		require.NoError(t, err)
		assert.Equal(t, "pending", got.Status)
		assert.Equal(t, i+1, got.Attempts)
		assert.Equal(t, "smtp down", derefOr(got.LastError, ""))
		assert.WithinDuration(t, now.Add(want), got.NextAttemptAt, time.Second)
		now = got.NextAttemptAt
	}

	claimed, err := worker.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, claimed)
	got, err := st.GetOutboxEmail(context.Background(), id)
	require.NoError(t, err)
	assert.Equal(t, "dead", got.Status)
	assert.Equal(t, 5, got.Attempts)

	now = now.Add(24 * time.Hour)
	claimed, err = worker.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Zero(t, claimed)
	assert.Zero(t, sender.Count())
}

func TestWorker_FailureLogDoesNotLeakRecipientOrError(t *testing.T) {
	st := storetest.Open(t)
	sensitiveError := "SMTP failure for private-recipient@example.com: secret-token"
	sender := &notify.MemorySender{FailAll: errors.New(sensitiveError)}
	log, output := captureLog()
	worker := notify.NewWorker(st, sender, log)
	now := time.Date(2026, 8, 21, 8, 30, 0, 123456000, time.UTC)
	worker.Now = func() time.Time { return now }
	id := enqueueRaw(t, st, "private-recipient@example.com", "subject", "text", nil, now.Add(-time.Second))

	claimed, err := worker.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, claimed)

	logs := output.String()
	assert.NotContains(t, logs, "private-recipient@example.com")
	assert.NotContains(t, logs, "secret-token")
	assert.NotContains(t, logs, sensitiveError)
	assert.Contains(t, logs, fmt.Sprintf("outbox_id=%d", id))
	assert.Contains(t, logs, "kind=reply")
	assert.Contains(t, logs, "attempts=1")
	assert.Contains(t, logs, "next_attempt_at=")

	got, err := st.GetOutboxEmail(context.Background(), id)
	require.NoError(t, err)
	assert.Equal(t, sensitiveError, derefOr(got.LastError, ""), "完整错误仍应留在数据库供排障")
}

func TestWorker_RecoversAfterFailure(t *testing.T) {
	st := storetest.Open(t)
	sender := &notify.MemorySender{FailAll: errors.New("x")}
	worker := notify.NewWorker(st, sender, quietLog())
	now := time.Date(2026, 8, 21, 9, 0, 0, 123456000, time.UTC)
	worker.Now = func() time.Time { return now }
	id := enqueueRaw(t, st, "a@x.com", "subject", "text", nil, now.Add(-time.Second))

	claimed, err := worker.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, claimed)

	sender.FailAll = nil
	now = now.Add(2 * time.Minute)
	claimed, err = worker.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, claimed)

	got, err := st.GetOutboxEmail(context.Background(), id)
	require.NoError(t, err)
	assert.Equal(t, "sent", got.Status)
	assert.Equal(t, 1, got.Attempts)
}

func TestWorker_CancelsWhenCommentDeleted(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	user, err := st.UpsertUserFromOAuth(ctx, store.UpsertUserParams{
		GitHubID: 1, Login: "user", Name: "User", AvatarURL: "https://example.com/avatar",
	})
	require.NoError(t, err)
	page, err := st.UpsertPage(ctx, "/worker", "Worker")
	require.NoError(t, err)
	comment, err := st.InsertComment(ctx, store.InsertCommentParams{
		PageID: page.ID, UserID: user.ID, BodyMD: "body", BodyHTML: "<p>body</p>",
	})
	require.NoError(t, err)

	sender := &notify.MemorySender{}
	worker := notify.NewWorker(st, sender, quietLog())
	now := time.Date(2026, 8, 21, 10, 0, 0, 123456000, time.UTC)
	worker.Now = func() time.Time { return now }
	id := enqueueRaw(t, st, "a@x.com", "subject", "text", &comment.ID, now.Add(-time.Second))
	require.NoError(t, st.SoftDeleteComment(ctx, comment.ID))

	claimed, err := worker.RunOnce(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, claimed)
	assert.Zero(t, sender.Count())
	got, err := st.GetOutboxEmail(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, "cancelled", got.Status)
}

func TestWorker_BatchSizeAndWake(t *testing.T) {
	st := storetest.Open(t)
	sender := &notify.MemorySender{}
	worker := notify.NewWorker(st, sender, quietLog())
	now := time.Date(2026, 8, 21, 11, 0, 0, 123456000, time.UTC)
	worker.Now = func() time.Time { return now }
	worker.BatchSize = 2
	worker.PollInterval = time.Hour
	for i := 0; i < 5; i++ {
		enqueueRaw(t, st, "a@x.com", "subject", "text", nil, now.Add(-time.Second))
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		worker.Run(ctx)
		close(done)
	}()
	worker.Wake()

	require.Eventually(t, func() bool { return sender.Count() == 5 }, 5*time.Second, 10*time.Millisecond)
	cancel()
	require.Eventually(t, func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}, 5*time.Second, 10*time.Millisecond)
}

func TestWorker_BatchTimeoutPersistsFailure(t *testing.T) {
	st := storetest.Open(t)
	sender := &waitForCancelSender{elapsed: make(chan time.Duration, 1)}
	worker := notify.NewWorker(st, sender, quietLog())
	now := time.Date(2026, 8, 21, 12, 0, 0, 123456000, time.UTC)
	worker.Now = func() time.Time { return now }
	worker.BatchTimeout = 300 * time.Millisecond
	worker.PollInterval = time.Hour
	id := enqueueRaw(t, st, "a@x.com", "subject", "text", nil, now.Add(-time.Second))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("worker did not stop")
		}
	})
	started := time.Now()
	go func() {
		worker.Run(ctx)
		close(done)
	}()

	var sendElapsed time.Duration
	select {
	case sendElapsed = <-sender.elapsed:
	case <-time.After(worker.BatchTimeout + time.Second):
		t.Fatal("sender did not observe its deadline")
	}
	assert.Less(t, sendElapsed, worker.BatchTimeout, "发送 deadline 必须早于批次总 deadline")
	require.Eventually(t, func() bool {
		got, err := st.GetOutboxEmail(context.Background(), id)
		return err == nil && got.Attempts == 1 && got.Status == "pending"
	}, worker.BatchTimeout, 10*time.Millisecond)

	cancel()
	select {
	case <-done:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("worker did not return within the batch timeout budget")
	}
	assert.LessOrEqual(t, time.Since(started), worker.BatchTimeout+100*time.Millisecond)
}

func TestWorker_MixedCancelledAndLiveResultsStayAligned(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	user, err := st.UpsertUserFromOAuth(ctx, store.UpsertUserParams{
		GitHubID: 2, Login: "user2", Name: "User 2", AvatarURL: "https://example.com/avatar2",
	})
	require.NoError(t, err)
	page, err := st.UpsertPage(ctx, "/worker-mixed", "Worker Mixed")
	require.NoError(t, err)
	comment, err := st.InsertComment(ctx, store.InsertCommentParams{
		PageID: page.ID, UserID: user.ID, BodyMD: "body", BodyHTML: "<p>body</p>",
	})
	require.NoError(t, err)

	sender := &notify.MemorySender{FailTo: map[string]error{"failed@x.com": errors.New("failed")}}
	worker := notify.NewWorker(st, sender, quietLog())
	now := time.Date(2026, 8, 21, 13, 0, 0, 123456000, time.UTC)
	worker.Now = func() time.Time { return now }
	cancelledID := enqueueRaw(t, st, "cancelled@x.com", "cancelled", "text", &comment.ID, now.Add(-time.Second))
	failedID := enqueueRaw(t, st, "failed@x.com", "failed", "text", nil, now.Add(-time.Second))
	sentID := enqueueRaw(t, st, "sent@x.com", "sent", "text", nil, now.Add(-time.Second))
	require.NoError(t, st.SoftDeleteComment(ctx, comment.ID))

	claimed, err := worker.RunOnce(ctx)
	require.NoError(t, err)
	assert.Equal(t, 3, claimed)
	assert.Equal(t, 1, sender.Count())

	cancelled, err := st.GetOutboxEmail(ctx, cancelledID)
	require.NoError(t, err)
	failed, err := st.GetOutboxEmail(ctx, failedID)
	require.NoError(t, err)
	sent, err := st.GetOutboxEmail(ctx, sentID)
	require.NoError(t, err)
	assert.Equal(t, "cancelled", cancelled.Status)
	assert.Equal(t, "pending", failed.Status)
	assert.Equal(t, 1, failed.Attempts)
	assert.Equal(t, "sent", sent.Status)
}
