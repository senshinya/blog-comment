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
