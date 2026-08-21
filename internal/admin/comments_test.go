package admin_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/admin"
	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestAdminCommentMethodsRequireOwnerBeforeValidationOrStore(t *testing.T) {
	svc := &admin.Service{}
	actor := admin.Actor{UserID: 7}
	_, err := svc.QueryComments(context.Background(), actor, admin.CommentQuery{BeforeID: -1, Search: "x"})
	assert.ErrorIs(t, err, apperr.ErrForbidden)
	assert.ErrorIs(t, svc.DeleteComment(context.Background(), actor, 1, "request-1"), apperr.ErrForbidden)
	assert.ErrorIs(t, svc.RestoreComment(context.Background(), actor, 1, "request-1"), apperr.ErrForbidden)
}

func TestAdminQueryCommentsValidatesCapsPaginatesAndSanitizesAvatar(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	owner := serviceUser(t, st, 1000, "owner")
	unsafe := serviceUser(t, st, 1001, "unsafe")
	err := st.QueryRow(ctx, `UPDATE users SET avatar_url = $2 WHERE id = $1 RETURNING id`, unsafe.ID, "https://evil.example/avatar").Scan(new(int64))
	require.NoError(t, err)
	page, err := st.UpsertPage(ctx, "/admin-comments", "Admin comments")
	require.NoError(t, err)
	var ids []int64
	for _, body := range []string{"needle one", "needle two", "needle three"} {
		comment, insertErr := st.InsertComment(ctx, store.InsertCommentParams{PageID: page.ID, UserID: unsafe.ID, BodyMD: body, BodyHTML: "secret-html"})
		require.NoError(t, insertErr)
		ids = append(ids, comment.ID)
	}
	svc := &admin.Service{Store: st}
	actor := admin.Actor{UserID: owner.ID, Owner: true}

	first, err := svc.QueryComments(ctx, actor, admin.CommentQuery{Search: "  NEEDLE  ", State: "live", Limit: 2})
	require.NoError(t, err)
	require.Len(t, first.Items, 2)
	assert.Equal(t, []int64{ids[2], ids[1]}, []int64{first.Items[0].ID, first.Items[1].ID})
	assert.Equal(t, ids[1], first.NextBeforeID)
	assert.Empty(t, first.Items[0].Author.AvatarURL)

	second, err := svc.QueryComments(ctx, actor, admin.CommentQuery{Search: "needle", State: "live", Limit: 2, BeforeID: first.NextBeforeID})
	require.NoError(t, err)
	require.Len(t, second.Items, 1)
	assert.Equal(t, ids[0], second.Items[0].ID)
	assert.Zero(t, second.NextBeforeID)

	encoded, err := json.Marshal(first)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), "secret-html")
	assert.NotContains(t, string(encoded), "email")
}

func TestAdminQueryCommentsDefaultsAndCapsLimitAndAllowsGitHubAvatar(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	owner := serviceUser(t, st, 1000, "owner")
	author := serviceUser(t, st, 1001, "author")
	validAvatar := "https://avatars.githubusercontent.com/u/1001?v=4"
	err := st.QueryRow(ctx, `UPDATE users SET avatar_url = $2 WHERE id = $1 RETURNING id`, author.ID, validAvatar).Scan(new(int64))
	require.NoError(t, err)
	page, err := st.UpsertPage(ctx, "/limits", "Limits")
	require.NoError(t, err)
	for i := 0; i < 101; i++ {
		_, err = st.InsertComment(ctx, store.InsertCommentParams{PageID: page.ID, UserID: author.ID, BodyMD: "body", BodyHTML: "html"})
		require.NoError(t, err)
	}
	svc := &admin.Service{Store: st}
	actor := admin.Actor{UserID: owner.ID, Owner: true}

	defaultPage, err := svc.QueryComments(ctx, actor, admin.CommentQuery{})
	require.NoError(t, err)
	require.Len(t, defaultPage.Items, 50)
	assert.NotZero(t, defaultPage.NextBeforeID)
	assert.Equal(t, validAvatar, defaultPage.Items[0].Author.AvatarURL)

	cappedPage, err := svc.QueryComments(ctx, actor, admin.CommentQuery{Limit: 1000})
	require.NoError(t, err)
	require.Len(t, cappedPage.Items, 100)
	assert.NotZero(t, cappedPage.NextBeforeID)
}

func TestAdminQueryCommentsRejectsInvalidInputs(t *testing.T) {
	st := storetest.Open(t)
	svc := &admin.Service{Store: st}
	actor := admin.Actor{UserID: 1, Owner: true}
	for name, query := range map[string]admin.CommentQuery{
		"short search":    {Search: "ab"},
		"long search":     {Search: strings.Repeat("界", 201)},
		"negative cursor": {BeforeID: -1},
		"negative limit":  {Limit: -1},
		"bad state":       {State: "all"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := svc.QueryComments(context.Background(), actor, query)
			var validation *apperr.Validation
			assert.True(t, errors.As(err, &validation), "got %v", err)
		})
	}
}

func TestAdminDeleteRestoreAuditSameTransactionAndStrictStates(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	owner := serviceUser(t, st, 1000, "owner")
	page, err := st.UpsertPage(ctx, "/moderate", "Moderate")
	require.NoError(t, err)
	comment, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: page.ID, UserID: owner.ID, BodyMD: "body", BodyHTML: "html"})
	require.NoError(t, err)
	svc := &admin.Service{Store: st}
	actor := admin.Actor{UserID: owner.ID, Owner: true}

	var validation *apperr.Validation
	assert.ErrorAs(t, svc.DeleteComment(ctx, actor, comment.ID, ""), &validation)
	assert.ErrorAs(t, svc.RestoreComment(ctx, actor, comment.ID, "unsafe request id"), &validation)
	require.NoError(t, svc.DeleteComment(ctx, actor, comment.ID, "req-delete"))
	assert.ErrorIs(t, svc.DeleteComment(ctx, actor, comment.ID, "req-delete-second"), apperr.ErrConflict)
	require.NoError(t, svc.RestoreComment(ctx, actor, comment.ID, "req-restore"))
	assert.ErrorIs(t, svc.RestoreComment(ctx, actor, comment.ID, "req-restore-second"), apperr.ErrConflict)
	assert.ErrorIs(t, svc.DeleteComment(ctx, actor, 99999, "req-missing"), apperr.ErrNotFound)

	audits, err := st.QueryAdminAudit(ctx, store.AdminAuditQuery{ResourceType: "comment", Limit: 10})
	require.NoError(t, err)
	require.Len(t, audits, 2, "only successful transitions are audited")
	assert.Equal(t, "comment.restore", audits[0].Action)
	assert.Equal(t, "live", audits[0].Metadata["state"])
	assert.Equal(t, "comment.delete", audits[1].Action)
	assert.Equal(t, "deleted", audits[1].Metadata["state"])
	for _, audit := range audits {
		assert.Equal(t, "succeeded", audit.Outcome)
		assert.NotContains(t, audit.Metadata, "body")
		assert.NotContains(t, audit.Metadata, "search")
	}
}

func TestAdminDeleteRollsBackWhenAuditInsertFails(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	user := serviceUser(t, st, 2000, "author")
	page, err := st.UpsertPage(ctx, "/rollback", "Rollback")
	require.NoError(t, err)
	comment, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: page.ID, UserID: user.ID, BodyMD: "body", BodyHTML: "html"})
	require.NoError(t, err)

	svc := &admin.Service{Store: st}
	err = svc.DeleteComment(ctx, admin.Actor{UserID: user.ID + 9999, Owner: true}, comment.ID, "req-rollback")
	require.Error(t, err, "audit FK failure must fail the transaction")
	stored, getErr := st.GetComment(ctx, comment.ID)
	require.NoError(t, getErr)
	assert.False(t, stored.Deleted(), "business change must roll back with audit failure")
}
