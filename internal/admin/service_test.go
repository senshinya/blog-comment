package admin_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/admin"
	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestOverviewRequiresOwnerBeforeUsingStore(t *testing.T) {
	svc := &admin.Service{}
	_, err := svc.Overview(context.Background(), admin.Actor{UserID: 7})
	assert.ErrorIs(t, err, apperr.ErrForbidden)
}

func TestQueryAuditRequiresOwnerBeforeValidationOrStore(t *testing.T) {
	svc := &admin.Service{}
	_, err := svc.QueryAudit(context.Background(), admin.Actor{UserID: 7}, admin.AuditQuery{Limit: -1})
	assert.ErrorIs(t, err, apperr.ErrForbidden)
}

func TestOverviewReturnsBoundedSafeActivity(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	owner := serviceUser(t, st, 1000, "owner")
	other := serviceUser(t, st, 1001, "other")

	job, err := st.CreateAdminJob(ctx, store.CreateAdminJobParams{
		Kind: "rerender", RequestedBy: owner.ID,
		Params: map[string]any{"token": "job-secret-fixture", "email": "hidden@example.com"},
	})
	require.NoError(t, err)
	for i := 0; i < 7; i++ {
		resourceID := "42"
		require.NoError(t, st.InsertAdminAudit(ctx, store.AdminAudit{
			ActorUserID: owner.ID, Action: "comment.delete", ResourceType: "comment", ResourceID: &resourceID,
			Outcome: "succeeded", RequestID: "request-" + string(rune('a'+i)),
			Metadata: map[string]any{"email": "audit@example.com", "body": "private-comment-body"},
		}))
	}

	startedAt := now.Add(-90 * time.Second)
	svc := &admin.Service{Store: st, Version: "test-version", StartedAt: startedAt, Now: func() time.Time { return now }}
	got, err := svc.Overview(ctx, admin.Actor{UserID: owner.ID, Owner: true})
	require.NoError(t, err)
	assert.Equal(t, "test-version", got.Version)
	assert.Equal(t, int64(90), got.UptimeSeconds)
	require.NotNil(t, got.LatestJob)
	assert.Equal(t, job.ID, got.LatestJob.ID)
	assert.Equal(t, "rerender", got.LatestJob.Kind)
	assert.Len(t, got.RecentAudit, 5)

	b, err := json.Marshal(got)
	require.NoError(t, err)
	response := string(b)
	for _, secret := range []string{"job-secret-fixture", "hidden@example.com", "audit@example.com", "private-comment-body"} {
		assert.NotContains(t, response, secret)
	}
	assert.NotContains(t, strings.ToLower(response), "error_summary")
	assert.NotContains(t, strings.ToLower(response), "params")
	assert.NotEqual(t, owner.ID, other.ID)
}

func TestQueryAuditFiltersCapsAndPaginates(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	owner := serviceUser(t, st, 1000, "owner")
	resourceID := "9"
	for _, audit := range []store.AdminAudit{
		{ActorUserID: owner.ID, Action: "comment.restore", ResourceType: "comment", ResourceID: &resourceID, Outcome: "succeeded", RequestID: "r1"},
		{ActorUserID: owner.ID, Action: "comment.delete", ResourceType: "comment", ResourceID: &resourceID, Outcome: "failed", RequestID: "r2"},
		{ActorUserID: owner.ID, Action: "comment.delete", ResourceType: "comment", ResourceID: &resourceID, Outcome: "succeeded", RequestID: "r3", Metadata: map[string]any{"email": "never-return@example.com"}},
	} {
		require.NoError(t, st.InsertAdminAudit(ctx, audit))
	}

	svc := &admin.Service{Store: st}
	actor := admin.Actor{UserID: owner.ID, Owner: true}
	first, err := svc.QueryAudit(ctx, actor, admin.AuditQuery{Limit: 1, Action: "comment.delete", ResourceType: "comment"})
	require.NoError(t, err)
	require.Len(t, first.Items, 1)
	assert.Equal(t, "r3", first.Items[0].RequestID)
	assert.Equal(t, first.Items[0].ID, first.NextBeforeID)

	second, err := svc.QueryAudit(ctx, actor, admin.AuditQuery{Limit: 1, Action: "comment.delete", ResourceType: "comment", BeforeID: first.NextBeforeID})
	require.NoError(t, err)
	require.Len(t, second.Items, 1)
	assert.Equal(t, "r2", second.Items[0].RequestID)
	assert.Zero(t, second.NextBeforeID, "last page must not advertise an empty next page")

	all, err := svc.QueryAudit(ctx, actor, admin.AuditQuery{Limit: 1000})
	require.NoError(t, err)
	assert.LessOrEqual(t, len(all.Items), 100)
	b, err := json.Marshal(all)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "never-return@example.com")
}

func TestAuditViewsFailClosedForUnsafeStoredIdentifiers(t *testing.T) {
	st := storetest.Open(t)
	owner := serviceUser(t, st, 1000, "owner")
	unsafeResourceID := "owner@example.com"
	require.NoError(t, st.InsertAdminAudit(context.Background(), store.AdminAudit{
		ActorUserID: owner.ID, Action: "owner@example.com", ResourceType: "user", ResourceID: &unsafeResourceID,
		Outcome: "succeeded", RequestID: "request@example.com",
	}))

	svc := &admin.Service{Store: st}
	page, err := svc.QueryAudit(context.Background(), admin.Actor{UserID: owner.ID, Owner: true}, admin.AuditQuery{})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	assert.Equal(t, "unknown", page.Items[0].Action)
	assert.Nil(t, page.Items[0].ResourceID)
	assert.Empty(t, page.Items[0].RequestID)
	b, err := json.Marshal(page)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "owner@example.com")
	assert.NotContains(t, string(b), "request@example.com")
}

func TestQueryAuditCapsResponseAtOneHundred(t *testing.T) {
	st := storetest.Open(t)
	owner := serviceUser(t, st, 1000, "owner")
	resourceID := "1"
	for i := 0; i < 101; i++ {
		require.NoError(t, st.InsertAdminAudit(context.Background(), store.AdminAudit{
			ActorUserID: owner.ID, Action: "comment.delete", ResourceType: "comment", ResourceID: &resourceID,
			Outcome: "succeeded", RequestID: "request-safe",
		}))
	}
	svc := &admin.Service{Store: st}
	actor := admin.Actor{UserID: owner.ID, Owner: true}
	first, err := svc.QueryAudit(context.Background(), actor, admin.AuditQuery{Limit: 1000})
	require.NoError(t, err)
	require.Len(t, first.Items, 100)
	assert.NotZero(t, first.NextBeforeID)
	last, err := svc.QueryAudit(context.Background(), actor, admin.AuditQuery{Limit: 1000, BeforeID: first.NextBeforeID})
	require.NoError(t, err)
	assert.Len(t, last.Items, 1)
	assert.Zero(t, last.NextBeforeID)
}

func TestQueryAuditRejectsInvalidCursorLimitAndFilters(t *testing.T) {
	svc := &admin.Service{Store: storetest.Open(t)}
	actor := admin.Actor{UserID: 1, Owner: true}
	for name, query := range map[string]admin.AuditQuery{
		"negative cursor": {BeforeID: -1},
		"negative limit":  {Limit: -1},
		"unsafe action":   {Action: "comment.delete\nsecret"},
		"unicode action":  {Action: "café.delete"},
		"resource":        {ResourceType: "email"},
		"outcome":         {Outcome: "unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := svc.QueryAudit(context.Background(), actor, query)
			var validation *apperr.Validation
			assert.True(t, errors.As(err, &validation), "got %v", err)
		})
	}
}

func serviceUser(t *testing.T, st *store.Store, githubID int64, login string) *store.User {
	t.Helper()
	u, err := st.UpsertUserFromOAuth(context.Background(), store.UpsertUserParams{
		GitHubID: githubID, Login: login, Name: login, AvatarURL: "https://avatars.githubusercontent.com/u/1",
	})
	require.NoError(t, err)
	return u
}
