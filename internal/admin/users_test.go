package admin_test

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/admin"
	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestAdminUserMethodsRequireOwnerBeforeValidationOrStore(t *testing.T) {
	svc := &admin.Service{}
	actor := admin.Actor{UserID: 7}
	_, err := svc.QueryUsers(context.Background(), actor, admin.UserQuery{Search: "x", BeforeID: -1})
	assert.ErrorIs(t, err, apperr.ErrForbidden)
	_, err = svc.BanUser(context.Background(), actor, -1, strings.Repeat("secret", 100), true, "bad request id")
	assert.ErrorIs(t, err, apperr.ErrForbidden)
	_, err = svc.UnbanUser(context.Background(), actor, -1, "bad request id")
	assert.ErrorIs(t, err, apperr.ErrForbidden)
}

func TestAdminUserQueryValidatesSearchAndReturnsFullEmailOnlyToOwner(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	owner := serviceUser(t, st, 1000, "owner")
	shortEmail := "A@B"
	target, err := st.UpsertUserFromOAuth(ctx, store.UpsertUserParams{
		GitHubID: 7, Login: "search-target", Name: "Target", AvatarURL: "https://avatars.githubusercontent.com/u/7", Email: &shortEmail,
	})
	require.NoError(t, err)
	svc := &admin.Service{Store: st}
	actor := admin.Actor{UserID: owner.ID, Owner: true}

	page, err := svc.QueryUsers(ctx, actor, admin.UserQuery{Search: "  a@b  "})
	require.NoError(t, err, "a syntactically complete short email is allowed")
	require.Len(t, page.Items, 1)
	assert.Equal(t, target.ID, page.Items[0].ID)
	require.NotNil(t, page.Items[0].Email)
	assert.Equal(t, shortEmail, *page.Items[0].Email)
	require.NotNil(t, page.Items[0].EmailSource)
	assert.Equal(t, "oauth", *page.Items[0].EmailSource)
	assert.True(t, page.Items[0].NotifyReplies)
	assert.Equal(t, "https://avatars.githubusercontent.com/u/7", page.Items[0].AvatarURL)

	page, err = svc.QueryUsers(ctx, actor, admin.UserQuery{Search: "7"})
	require.NoError(t, err, "a short numeric GitHub ID is allowed")
	require.Len(t, page.Items, 1)
	assert.Equal(t, target.ID, page.Items[0].ID)

	for name, query := range map[string]admin.UserQuery{
		"short fragment":  {Search: "ab"},
		"long search":     {Search: strings.Repeat("界", 201)},
		"negative cursor": {BeforeID: -1},
		"negative limit":  {Limit: -1},
		"bad state":       {State: "all"},
	} {
		t.Run(name, func(t *testing.T) {
			_, queryErr := svc.QueryUsers(ctx, actor, query)
			var validation *apperr.Validation
			assert.True(t, errors.As(queryErr, &validation), "got %v", queryErr)
		})
	}
}

func TestAdminUserQueryPaginatesCapsAndSanitizesAvatar(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	owner := serviceUser(t, st, 1000, "owner")
	for i := int64(1); i <= 101; i++ {
		user := serviceUser(t, st, 2000+i, "query-user-"+strconv.FormatInt(i, 10))
		if i == 101 {
			err := st.QueryRow(ctx, `UPDATE users SET avatar_url = $2 WHERE id = $1 RETURNING id`, user.ID, "https://evil.example/avatar").Scan(new(int64))
			require.NoError(t, err)
		}
	}
	svc := &admin.Service{Store: st}
	actor := admin.Actor{UserID: owner.ID, Owner: true}

	defaultPage, err := svc.QueryUsers(ctx, actor, admin.UserQuery{})
	require.NoError(t, err)
	require.Len(t, defaultPage.Items, 50)
	assert.NotZero(t, defaultPage.NextBeforeID)
	assert.Empty(t, defaultPage.Items[0].AvatarURL)

	capped, err := svc.QueryUsers(ctx, actor, admin.UserQuery{Limit: 1000})
	require.NoError(t, err)
	require.Len(t, capped.Items, 100)
	assert.NotZero(t, capped.NextBeforeID)

	last, err := svc.QueryUsers(ctx, actor, admin.UserQuery{Limit: 100, BeforeID: capped.NextBeforeID})
	require.NoError(t, err)
	assert.Len(t, last.Items, 2)
	assert.Zero(t, last.NextBeforeID)
}

func TestAdminBanUserValidatesStateDeletesCommentsAndAuditsSafely(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	owner := serviceUser(t, st, 1000, "owner")
	target := serviceUser(t, st, 2001, "target")
	other := serviceUser(t, st, 2002, "other")
	tooLong := serviceUser(t, st, 2003, "too-long")
	page, err := st.UpsertPage(ctx, "/user-ban", "User ban")
	require.NoError(t, err)
	comment, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: page.ID, UserID: target.ID, BodyMD: "private body", BodyHTML: "private html"})
	require.NoError(t, err)
	svc := &admin.Service{Store: st}
	actor := admin.Actor{UserID: owner.ID, Owner: true}

	_, err = svc.BanUser(ctx, actor, owner.ID, "self", false, "ban-self")
	var validation *apperr.Validation
	assert.ErrorAs(t, err, &validation)
	_, err = svc.BanUser(ctx, actor, 99999, "missing", false, "ban-missing")
	assert.ErrorIs(t, err, apperr.ErrNotFound)
	_, err = svc.BanUser(ctx, actor, tooLong.ID, strings.Repeat("界", 501), false, "ban-too-long")
	assert.ErrorAs(t, err, &validation)

	longReason := strings.Repeat("界", 500)
	banned, err := svc.BanUser(ctx, actor, target.ID, "  "+longReason+"  ", true, "ban-request")
	require.NoError(t, err)
	require.NotNil(t, banned.BannedAt)
	require.NotNil(t, banned.BanReason)
	assert.Equal(t, longReason, *banned.BanReason)
	assert.Equal(t, int64(1), banned.CommentCount)
	assert.NotNil(t, banned.LastCommentAt)
	storedComment, err := st.GetComment(ctx, comment.ID)
	require.NoError(t, err)
	assert.True(t, storedComment.Deleted())
	storedTarget, err := st.GetUser(ctx, target.ID)
	require.NoError(t, err)
	assert.False(t, storedTarget.NotifyReplies, "封禁同时关闭并取消用户通知")
	_, err = svc.BanUser(ctx, actor, target.ID, "again", false, "ban-conflict")
	assert.ErrorIs(t, err, apperr.ErrConflict)

	unbanned, err := svc.UnbanUser(ctx, actor, target.ID, "unban-request")
	require.NoError(t, err)
	assert.Nil(t, unbanned.BannedAt)
	assert.Equal(t, int64(1), unbanned.CommentCount)
	assert.NotNil(t, unbanned.LastCommentAt)
	storedComment, err = st.GetComment(ctx, comment.ID)
	require.NoError(t, err)
	assert.True(t, storedComment.Deleted(), "unban does not restore comments")
	_, err = svc.UnbanUser(ctx, actor, target.ID, "unban-conflict")
	assert.ErrorIs(t, err, apperr.ErrConflict)
	_, err = svc.UnbanUser(ctx, actor, 99999, "unban-missing")
	assert.ErrorIs(t, err, apperr.ErrNotFound)

	_, err = svc.BanUser(ctx, actor, other.ID, "secret reason other@example.com", false, "ban-other")
	require.NoError(t, err)
	audits, err := st.QueryAdminAudit(ctx, store.AdminAuditQuery{ResourceType: "user", Limit: 10})
	require.NoError(t, err)
	require.Len(t, audits, 3)
	assert.Equal(t, "user.ban", audits[0].Action)
	assert.Equal(t, "user.unban", audits[1].Action)
	assert.Equal(t, "user.ban", audits[2].Action)
	assert.Equal(t, strconv.FormatInt(other.ID, 10), *audits[0].ResourceID)
	assert.Equal(t, false, audits[0].Metadata["delete_comments"])
	assert.Equal(t, true, audits[2].Metadata["delete_comments"])
	for _, audit := range audits {
		encoded, marshalErr := json.Marshal(audit.Metadata)
		require.NoError(t, marshalErr)
		metadata := string(encoded)
		assert.NotContains(t, metadata, "email")
		assert.NotContains(t, metadata, "reason")
		assert.NotContains(t, metadata, "secret")
		assert.NotContains(t, metadata, "private")
		assert.Equal(t, "succeeded", audit.Outcome)
	}
}

func TestAdminBanUserAuditFailureRollsBackUserAndDeletedComments(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	target := serviceUser(t, st, 3001, "rollback-target")
	page, err := st.UpsertPage(ctx, "/user-ban-rollback", "Rollback")
	require.NoError(t, err)
	comment, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: page.ID, UserID: target.ID, BodyMD: "body", BodyHTML: "html"})
	require.NoError(t, err)
	svc := &admin.Service{Store: st}

	_, err = svc.BanUser(ctx, admin.Actor{UserID: target.ID + 9999, Owner: true}, target.ID, "secret", true, "ban-rollback")
	require.Error(t, err, "audit FK failure must fail the transaction")
	storedUser, getErr := st.GetUser(ctx, target.ID)
	require.NoError(t, getErr)
	assert.False(t, storedUser.Banned(), "user mutation must roll back with audit")
	storedComment, getErr := st.GetComment(ctx, comment.ID)
	require.NoError(t, getErr)
	assert.False(t, storedComment.Deleted(), "comment deletion must roll back with audit")
}

func TestAdminUnbanUserAuditFailureRollsBackUser(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	target := serviceUser(t, st, 4001, "unban-rollback-target")
	_, err := st.BanUser(ctx, target.ID, "spam")
	require.NoError(t, err)
	svc := &admin.Service{Store: st}

	_, err = svc.UnbanUser(ctx, admin.Actor{UserID: target.ID + 9999, Owner: true}, target.ID, "unban-rollback")
	require.Error(t, err)
	stored, getErr := st.GetUser(ctx, target.ID)
	require.NoError(t, getErr)
	assert.True(t, stored.Banned(), "unban must roll back with audit")
}
