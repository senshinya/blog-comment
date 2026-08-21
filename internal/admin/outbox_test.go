package admin_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/admin"
	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func enqueueServiceOutbox(t *testing.T, st *store.Store, to, subject, kind string, createdAt time.Time) int64 {
	t.Helper()
	inserted, err := st.EnqueueEmail(context.Background(), store.EnqueueEmailParams{
		ToEmail: to, Subject: subject, BodyText: "private body text", BodyHTML: "<p>private body html</p>",
		Kind: kind, Headers: map[string]string{"Authorization": "private header"}, NextAttemptAt: createdAt,
	})
	require.NoError(t, err)
	require.True(t, inserted)
	var id int64
	require.NoError(t, st.QueryRow(context.Background(), `
		UPDATE email_outbox SET created_at = $1
		WHERE id = (SELECT max(id) FROM email_outbox)
		RETURNING id`, createdAt).Scan(&id))
	return id
}

func makeServiceOutboxDead(t *testing.T, st *store.Store, id int64, raw string, now time.Time) {
	t.Helper()
	require.NoError(t, st.QueryRow(context.Background(), `
		UPDATE email_outbox
		SET status = 'dead', attempts = 5, last_error = $2, next_attempt_at = $3
		WHERE id = $1 RETURNING id`, id, raw, now.Add(-time.Hour)).Scan(new(int64)))
}

func TestAdminOutboxMethodsRequireOwnerBeforeValidationOrStore(t *testing.T) {
	svc := &admin.Service{}
	actor := admin.Actor{UserID: 7}
	_, err := svc.QueryOutbox(context.Background(), actor, admin.OutboxQuery{
		Search: "x", BeforeID: -1, CreatedAfter: adminTimePtr(time.Now()), CreatedBefore: adminTimePtr(time.Now().Add(-time.Hour)),
	})
	assert.ErrorIs(t, err, apperr.ErrForbidden)
	assert.ErrorIs(t, svc.CancelOutbox(context.Background(), actor, -1, "bad request id"), apperr.ErrForbidden)
	assert.ErrorIs(t, svc.RetryOutbox(context.Background(), actor, -1, "bad request id"), apperr.ErrForbidden)
}

func TestAdminOutboxQueryValidatesFiltersReturnsFullEmailAndSafeProjection(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	owner := serviceUser(t, st, 1000, "owner")
	base := time.Date(2026, 8, 22, 6, 0, 0, 0, time.UTC)
	raw := "535 Authentication failed for private@example.com\r\npassword=secret dsn=postgres://user:pass@db/private SMTP text"
	firstID := enqueueServiceOutbox(t, st, "Recipient@Example.com", "Safe subject one", "reply", base)
	secondID := enqueueServiceOutbox(t, st, "prefix-recipient@example.com", "Safe subject two", "owner_new_comment", base.Add(time.Minute))
	makeServiceOutboxDead(t, st, secondID, raw, base)
	shortID := enqueueServiceOutbox(t, st, "A@B", "Short email", "reply", base.Add(2*time.Minute))
	svc := &admin.Service{Store: st}
	actor := admin.Actor{UserID: owner.ID, Owner: true}

	exact, err := svc.QueryOutbox(ctx, actor, admin.OutboxQuery{Search: "  recipient@example.COM  "})
	require.NoError(t, err)
	require.Len(t, exact.Items, 1)
	assert.Equal(t, firstID, exact.Items[0].ID)
	assert.Equal(t, "Recipient@Example.com", exact.Items[0].ToEmail)

	partial, err := svc.QueryOutbox(ctx, actor, admin.OutboxQuery{Search: "RECIPIENT@", Limit: 1})
	require.NoError(t, err)
	require.Len(t, partial.Items, 1)
	assert.Equal(t, secondID, partial.Items[0].ID)
	assert.Equal(t, secondID, partial.NextBeforeID)
	assert.Equal(t, "authentication_failed", partial.Items[0].ErrorClass)
	assert.Equal(t, "Safe subject two", partial.Items[0].Subject)
	assert.Equal(t, 5, partial.Items[0].Attempts)

	next, err := svc.QueryOutbox(ctx, actor, admin.OutboxQuery{Search: "RECIPIENT@", Limit: 1, BeforeID: partial.NextBeforeID})
	require.NoError(t, err)
	require.Len(t, next.Items, 1)
	assert.Equal(t, firstID, next.Items[0].ID)
	assert.Zero(t, next.NextBeforeID)

	short, err := svc.QueryOutbox(ctx, actor, admin.OutboxQuery{Search: "  a@b  "})
	require.NoError(t, err)
	require.Len(t, short.Items, 1, "complete email shorter than three runes is allowed")
	assert.Equal(t, shortID, short.Items[0].ID)

	filtered, err := svc.QueryOutbox(ctx, actor, admin.OutboxQuery{
		Status: "dead", Kind: "owner_new_comment", CreatedAfter: adminTimePtr(base.Add(time.Minute)),
		CreatedBefore: adminTimePtr(base.Add(time.Minute)),
	})
	require.NoError(t, err)
	require.Len(t, filtered.Items, 1, "created_at boundaries are inclusive")
	assert.Equal(t, secondID, filtered.Items[0].ID)

	encoded, err := json.Marshal(partial)
	require.NoError(t, err)
	response := string(encoded)
	assert.Contains(t, response, "prefix-recipient@example.com", "owners see the complete recipient")
	for _, secret := range []string{"private body text", "private body html", "private header", raw, "password=secret", "postgres://", "last_error", "body_text", "body_html", "headers"} {
		assert.NotContains(t, response, secret)
	}
}

func TestAdminOutboxQueryDefaultsCapsAndRejectsInvalidInputs(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	owner := serviceUser(t, st, 1000, "owner")
	base := time.Date(2026, 8, 22, 7, 0, 0, 0, time.UTC)
	for i := 0; i < 101; i++ {
		enqueueServiceOutbox(t, st, fmt.Sprintf("person-%03d@example.com", i), "subject", "reply", base.Add(time.Duration(i)*time.Second))
	}
	svc := &admin.Service{Store: st}
	actor := admin.Actor{UserID: owner.ID, Owner: true}

	page, err := svc.QueryOutbox(ctx, actor, admin.OutboxQuery{})
	require.NoError(t, err)
	assert.Len(t, page.Items, 50)
	assert.NotZero(t, page.NextBeforeID)
	page, err = svc.QueryOutbox(ctx, actor, admin.OutboxQuery{Limit: 1000})
	require.NoError(t, err)
	assert.Len(t, page.Items, 100)
	assert.NotZero(t, page.NextBeforeID)

	after := base.Add(time.Hour)
	before := base
	for name, query := range map[string]admin.OutboxQuery{
		"short fragment":  {Search: "ab"},
		"long search":     {Search: strings.Repeat("界", 201)},
		"bad status":      {Status: "all"},
		"bad kind":        {Kind: "unknown"},
		"negative cursor": {BeforeID: -1},
		"negative limit":  {Limit: -1},
		"reversed time":   {CreatedAfter: &after, CreatedBefore: &before},
	} {
		t.Run(name, func(t *testing.T) {
			_, queryErr := svc.QueryOutbox(ctx, actor, query)
			var validation *apperr.Validation
			assert.True(t, errors.As(queryErr, &validation), "got %v", queryErr)
		})
	}
}

func TestAdminOutboxCancelRetryAuditSameTransactionAndStrictStates(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	owner := serviceUser(t, st, 1000, "owner")
	now := time.Date(2026, 8, 22, 8, 0, 0, 0, time.UTC)
	raw := "SMTP 535 auth failed private@example.com\r\npassword=secret dsn=postgres://user:pass@db/private"
	pendingID := enqueueServiceOutbox(t, st, "pending@example.com", "pending subject", "reply", now)
	deadID := enqueueServiceOutbox(t, st, "dead@example.com", "dead subject", "reply", now)
	makeServiceOutboxDead(t, st, deadID, raw, now)
	sentID := enqueueServiceOutbox(t, st, "sent@example.com", "sent subject", "reply", now)
	require.NoError(t, st.MarkEmailSent(ctx, sentID, now))
	cancelledID := enqueueServiceOutbox(t, st, "cancelled@example.com", "cancelled subject", "reply", now)
	require.NoError(t, st.MarkEmailCancelled(ctx, cancelledID))
	svc := &admin.Service{Store: st, Now: func() time.Time { return now }}
	actor := admin.Actor{UserID: owner.ID, Owner: true}

	var validation *apperr.Validation
	assert.ErrorAs(t, svc.CancelOutbox(ctx, actor, -1, "request"), &validation)
	assert.ErrorAs(t, svc.RetryOutbox(ctx, actor, deadID, "bad request id"), &validation)
	require.NoError(t, svc.CancelOutbox(ctx, actor, pendingID, "cancel-request"))
	assert.ErrorIs(t, svc.CancelOutbox(ctx, actor, pendingID, "cancel-again"), apperr.ErrConflict)
	assert.ErrorIs(t, svc.CancelOutbox(ctx, actor, deadID, "cancel-dead"), apperr.ErrConflict)
	require.NoError(t, svc.RetryOutbox(ctx, actor, deadID, "retry-request"))
	assert.ErrorIs(t, svc.RetryOutbox(ctx, actor, deadID, "retry-again"), apperr.ErrConflict)
	assert.ErrorIs(t, svc.RetryOutbox(ctx, actor, sentID, "retry-sent"), apperr.ErrConflict)
	assert.ErrorIs(t, svc.RetryOutbox(ctx, actor, cancelledID, "retry-cancelled"), apperr.ErrConflict)
	assert.ErrorIs(t, svc.CancelOutbox(ctx, actor, 999999, "cancel-missing"), apperr.ErrNotFound)
	assert.ErrorIs(t, svc.RetryOutbox(ctx, actor, 999999, "retry-missing"), apperr.ErrNotFound)

	retried, err := st.GetOutboxEmail(ctx, deadID)
	require.NoError(t, err)
	assert.Equal(t, "pending", retried.Status)
	assert.Zero(t, retried.Attempts)
	assert.Nil(t, retried.LastError)
	assert.True(t, now.Equal(retried.NextAttemptAt), "%s != %s", now, retried.NextAttemptAt)

	audits, err := st.QueryAdminAudit(ctx, store.AdminAuditQuery{ResourceType: "outbox", Limit: 10})
	require.NoError(t, err)
	require.Len(t, audits, 2, "only successful transitions are audited")
	assert.Equal(t, "outbox.retry", audits[0].Action)
	assert.Equal(t, fmt.Sprint(deadID), *audits[0].ResourceID)
	assert.Equal(t, "pending", audits[0].Metadata["status"])
	assert.Equal(t, "authentication_failed", audits[0].Metadata["error_class"])
	assert.Equal(t, "outbox.cancel", audits[1].Action)
	assert.Equal(t, "cancelled", audits[1].Metadata["status"])
	for _, audit := range audits {
		metadata, marshalErr := json.Marshal(audit.Metadata)
		require.NoError(t, marshalErr)
		for _, secret := range []string{"@example.com", "subject", "password=secret", "postgres://", "SMTP", "search"} {
			assert.NotContains(t, string(metadata), secret)
		}
		assert.Equal(t, "succeeded", audit.Outcome)
	}
}

func TestAdminOutboxAuditFailureRollsBackState(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	owner := serviceUser(t, st, 1000, "owner")
	now := time.Date(2026, 8, 22, 9, 0, 0, 0, time.UTC)
	pendingID := enqueueServiceOutbox(t, st, "rollback-pending@example.com", "subject", "reply", now)
	deadID := enqueueServiceOutbox(t, st, "rollback-dead@example.com", "subject", "reply", now)
	makeServiceOutboxDead(t, st, deadID, "connection refused private@example.com password=secret", now)
	svc := &admin.Service{Store: st, Now: func() time.Time { return now }}
	missingActor := admin.Actor{UserID: owner.ID + 999999, Owner: true}

	assert.Error(t, svc.CancelOutbox(ctx, missingActor, pendingID, "cancel-rollback"))
	pending, err := st.GetOutboxEmail(ctx, pendingID)
	require.NoError(t, err)
	assert.Equal(t, "pending", pending.Status, "cancel must roll back when audit insert fails")
	assert.Error(t, svc.RetryOutbox(ctx, missingActor, deadID, "retry-rollback"))
	dead, err := st.GetOutboxEmail(ctx, deadID)
	require.NoError(t, err)
	assert.Equal(t, "dead", dead.Status, "retry must roll back when audit insert fails")
	assert.Equal(t, 5, dead.Attempts)
	assert.NotNil(t, dead.LastError)
}

func TestAdminOutboxConcurrentCancelWritesOneAudit(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	owner := serviceUser(t, st, 1000, "owner")
	now := time.Date(2026, 8, 22, 10, 0, 0, 0, time.UTC)
	id := enqueueServiceOutbox(t, st, "concurrent@example.com", "subject", "reply", now)
	svc := &admin.Service{Store: st}
	actor := admin.Actor{UserID: owner.ID, Owner: true}

	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			errs <- svc.CancelOutbox(ctx, actor, id, fmt.Sprintf("concurrent-%d", i))
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	var succeeded, conflicted int
	for err := range errs {
		if err == nil {
			succeeded++
		} else if errors.Is(err, apperr.ErrConflict) {
			conflicted++
		} else {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	assert.Equal(t, 1, succeeded)
	assert.Equal(t, 1, conflicted)
	audits, err := st.QueryAdminAudit(ctx, store.AdminAuditQuery{ResourceType: "outbox", Limit: 10})
	require.NoError(t, err)
	assert.Len(t, audits, 1)
}

func TestAdminOutboxRetryRacingWorkerRequiresCommittedDeadStateAndAuditsTerminalError(t *testing.T) {
	st := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	owner := serviceUser(t, st, 1000, "owner")
	now := time.Date(2026, 8, 22, 10, 30, 0, 0, time.UTC)
	oldRaw := "535 authentication failed for old@example.com password=secret"
	terminalRaw := "dial tcp smtp.internal:25: connection refused for new@example.com"
	id := enqueueServiceOutbox(t, st, "worker-race@example.com", "subject", "reply", now.Add(-time.Hour))
	require.NoError(t, st.QueryRow(ctx, `
		UPDATE email_outbox
		SET attempts = 4, last_error = $2, next_attempt_at = $3
		WHERE id = $1 RETURNING id`, id, oldRaw, now.Add(-time.Minute)).Scan(new(int64)))
	svc := &admin.Service{Store: st, Now: func() time.Time { return now }}
	actor := admin.Actor{UserID: owner.ID, Owner: true}

	workerLocked := make(chan struct{})
	finishWorker := make(chan struct{})
	workerDone := make(chan error, 1)
	go func() {
		workerDone <- st.Tx(ctx, func(tx *store.Store) error {
			claimed, err := tx.ClaimPendingEmails(ctx, now, 1)
			if err != nil {
				return err
			}
			if len(claimed) != 1 || claimed[0].ID != id {
				return fmt.Errorf("unexpected claim: %+v", claimed)
			}
			close(workerLocked)
			select {
			case <-finishWorker:
			case <-ctx.Done():
				return ctx.Err()
			}
			return tx.MarkEmailFailed(ctx, id, terminalRaw, now, true)
		})
	}()
	<-workerLocked

	retryDone := make(chan error, 1)
	go func() { retryDone <- svc.RetryOutbox(ctx, actor, id, "retry-after-worker") }()
	select {
	case err := <-retryDone:
		assert.ErrorIs(t, err, apperr.ErrConflict, "a message that is still pending cannot be retried")
	case <-time.After(time.Second):
		t.Fatal("retry deadlocked behind a worker even though the committed row did not match status=dead")
	}
	close(finishWorker)
	require.NoError(t, <-workerDone)
	audits, err := st.QueryAdminAudit(ctx, store.AdminAuditQuery{ResourceType: "outbox", Limit: 10})
	require.NoError(t, err)
	assert.Empty(t, audits, "the conflicting retry must not write an audit")
	require.NoError(t, svc.RetryOutbox(ctx, actor, id, "retry-after-dead"))

	email, err := st.GetOutboxEmail(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, "pending", email.Status)
	assert.Zero(t, email.Attempts)
	assert.Nil(t, email.LastError)
	audits, err = st.QueryAdminAudit(ctx, store.AdminAuditQuery{ResourceType: "outbox", Limit: 10})
	require.NoError(t, err)
	require.Len(t, audits, 1)
	assert.Equal(t, "connection_failed", audits[0].Metadata["error_class"], "audit must classify the terminal error written by the worker")
}

func adminTimePtr(value time.Time) *time.Time { return &value }
