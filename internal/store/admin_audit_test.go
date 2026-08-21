package store_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestAdminAudit_InsertQueryFiltersOrdersAndPaginates(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	owner := mkUser(t, s, 1)

	resourceID := "comment-7"
	first := store.AdminAudit{
		ActorUserID: owner.ID, Action: "comment.delete", ResourceType: "comment", ResourceID: &resourceID,
		Outcome: "succeeded", Metadata: map[string]any{"reason": "spam", "count": 1}, RequestID: "req-1",
	}
	require.NoError(t, s.InsertAdminAudit(ctx, first))
	second := store.AdminAudit{
		ActorUserID: owner.ID, Action: "user.ban", ResourceType: "user", Outcome: "rejected",
		Metadata: map[string]any{"reason": "owner"}, RequestID: "req-2",
	}
	require.NoError(t, s.InsertAdminAudit(ctx, second))
	third := store.AdminAudit{
		ActorUserID: owner.ID, Action: "comment.delete", ResourceType: "comment", Outcome: "failed",
		Metadata: map[string]any{}, RequestID: "req-3",
	}
	require.NoError(t, s.InsertAdminAudit(ctx, third))

	all, err := s.QueryAdminAudit(ctx, store.AdminAuditQuery{Limit: 10})
	require.NoError(t, err)
	require.Len(t, all, 3)
	assert.Greater(t, all[0].ID, all[1].ID)
	assert.Greater(t, all[1].ID, all[2].ID)
	assert.Equal(t, "comment.delete", all[0].Action)
	assert.Equal(t, map[string]any{}, all[0].Metadata)

	filtered, err := s.QueryAdminAudit(ctx, store.AdminAuditQuery{Limit: 10, Action: "comment.delete", ResourceType: "comment", Outcome: "succeeded"})
	require.NoError(t, err)
	require.Len(t, filtered, 1)
	assert.Equal(t, first.Action, filtered[0].Action)
	assert.Equal(t, first.ResourceID, filtered[0].ResourceID)
	assert.Equal(t, map[string]any{"reason": "spam", "count": float64(1)}, filtered[0].Metadata)
	assert.False(t, filtered[0].CreatedAt.IsZero())

	paged, err := s.QueryAdminAudit(ctx, store.AdminAuditQuery{BeforeID: all[0].ID, Limit: 1})
	require.NoError(t, err)
	require.Len(t, paged, 1)
	assert.Equal(t, all[1].ID, paged[0].ID)
}

func TestAdminAudit_RejectsOversizedMetadataRequestIDAndInvalidEnums(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	owner := mkUser(t, s, 1)

	valid := store.AdminAudit{ActorUserID: owner.ID, Action: "job.create", ResourceType: "job", Outcome: "succeeded", RequestID: "request"}
	tooBigMetadata := valid
	tooBigMetadata.Metadata = map[string]any{"x": string(make([]byte, 8_193))}
	assert.Error(t, s.InsertAdminAudit(ctx, tooBigMetadata))

	tooLongRequestID := valid
	tooLongRequestID.RequestID = string(make([]byte, 65))
	assert.Error(t, s.InsertAdminAudit(ctx, tooLongRequestID))

	invalidResourceType := valid
	invalidResourceType.ResourceType = "unknown"
	assert.Error(t, s.InsertAdminAudit(ctx, invalidResourceType))
	invalidOutcome := valid
	invalidOutcome.Outcome = "unknown"
	assert.Error(t, s.InsertAdminAudit(ctx, invalidOutcome))
}

func TestAdminAudit_QueryUsesCreatedAtCursorOrderAcrossTransactions(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	owner := mkUser(t, s, 1)

	releaseA, doneA := holdTimestampedInsert(t, s, func(tx *store.Store) (int64, error) {
		return insertAdminAuditForOrder(ctx, tx, owner.ID, "audit-a")
	})
	bID, err := insertAdminAuditInTransaction(ctx, s, owner.ID, "audit-b")
	require.NoError(t, err)
	close(releaseA)
	a := <-doneA
	require.NoError(t, a.err)
	assert.Greater(t, a.id, bID, "A 在 B 提交后插入，应获得更大的 ID")

	all, err := s.QueryAdminAudit(ctx, store.AdminAuditQuery{Limit: 10})
	require.NoError(t, err)
	require.Len(t, all, 2)
	assert.Equal(t, []int64{bID, a.id}, []int64{all[0].ID, all[1].ID})
	assert.True(t, all[0].CreatedAt.After(all[1].CreatedAt), "B 应有较新的 created_at")

	firstPage, err := s.QueryAdminAudit(ctx, store.AdminAuditQuery{Limit: 1})
	require.NoError(t, err)
	require.Len(t, firstPage, 1)
	secondPage, err := s.QueryAdminAudit(ctx, store.AdminAuditQuery{BeforeID: firstPage[0].ID, Limit: 1})
	require.NoError(t, err)
	require.Len(t, secondPage, 1)
	assert.Equal(t, []int64{bID, a.id}, []int64{firstPage[0].ID, secondPage[0].ID})

	filtered, err := s.QueryAdminAudit(ctx, store.AdminAuditQuery{BeforeID: bID, Limit: 1, Action: "audit-a"})
	require.NoError(t, err)
	require.Len(t, filtered, 1, "cursor lookup must not apply result filters")
	assert.Equal(t, a.id, filtered[0].ID)

	absent, err := s.QueryAdminAudit(ctx, store.AdminAuditQuery{BeforeID: 9999, Limit: 10})
	require.NoError(t, err)
	assert.Empty(t, absent)
}

func TestAdminAudit_InsertNilMetadataRoundTripsAsEmptyObject(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	owner := mkUser(t, s, 1)

	require.NoError(t, s.InsertAdminAudit(ctx, store.AdminAudit{
		ActorUserID: owner.ID, Action: "job.create", ResourceType: "job", Outcome: "succeeded", RequestID: "request",
	}))

	audits, err := s.QueryAdminAudit(ctx, store.AdminAuditQuery{Limit: 1})
	require.NoError(t, err)
	require.Len(t, audits, 1)
	assert.Equal(t, map[string]any{}, audits[0].Metadata)
}

func insertAdminAuditInTransaction(ctx context.Context, s *store.Store, actorID int64, action string) (int64, error) {
	var id int64
	err := s.Tx(ctx, func(tx *store.Store) error {
		var err error
		id, err = insertAdminAuditForOrder(ctx, tx, actorID, action)
		return err
	})
	return id, err
}

func insertAdminAuditForOrder(ctx context.Context, s *store.Store, actorID int64, action string) (int64, error) {
	var id int64
	err := s.QueryRow(ctx, `
		INSERT INTO admin_audit_logs (actor_user_id, action, resource_type, outcome, request_id)
		VALUES ($1, $2, 'system', 'succeeded', $2)
		RETURNING id`, actorID, action).Scan(&id)
	return id, err
}
