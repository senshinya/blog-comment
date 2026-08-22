package notify_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/comment"
	"github.com/senshinya/blog-comment/internal/notify"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

const ownerGH = 1000

type fixture struct {
	st    *store.Store
	svc   *comment.Service
	wakes atomic.Int32
}

func newFixture(t *testing.T, ownerEmail string) *fixture {
	t.Helper()
	f := &fixture{st: storetest.Open(t)}
	n := notify.NewNotifier(notify.Config{
		OwnerEmail: ownerEmail, OwnerGitHubID: ownerGH,
		SiteOrigin: "https://blog.example.com", PublicURL: "https://comment.example.com", Secret: secret,
	}, func() { f.wakes.Add(1) })
	f.svc = comment.NewService(f.st, n, ownerGH, "https://comment.example.com", []byte("avatar-test-key"))
	var tick int
	f.svc.Now = func() time.Time { tick++; return time.Now().Add(time.Duration(tick) * time.Minute) }
	return f
}

func (f *fixture) user(t *testing.T, gh int64, email *string) *store.User {
	t.Helper()
	u, err := f.st.UpsertUserFromOAuth(context.Background(), store.UpsertUserParams{
		GitHubID: gh, Login: "u" + string(rune('0'+gh%10)), Name: "", AvatarURL: "https://a/x", Email: email,
	})
	require.NoError(t, err)
	return u
}

func viewer(u *store.User) *auth.Viewer {
	return &auth.Viewer{User: u, IsOwner: u.GitHubID == ownerGH}
}

func (f *fixture) create(t *testing.T, u *store.User, parent *int64, body string) *comment.CommentView {
	t.Helper()
	v, err := f.svc.Create(context.Background(), viewer(u), comment.CreateParams{
		Key: "/post", Title: "帖子", ParentID: parent, BodyMD: body, SubscribePage: false,
	})
	require.NoError(t, err)
	return v
}

func TestNotifier_RootCommentNotifiesOwner(t *testing.T) {
	f := newFixture(t, "owner@x.com")
	alice := f.user(t, 2, ptr("alice@x.com"))
	c := f.create(t, alice, nil, "**hello**")
	rows, err := f.st.ListOutboxByComment(context.Background(), c.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	r := rows[0]
	assert.Equal(t, notify.KindOwnerNewComment, r.Kind)
	assert.Equal(t, "owner@x.com", r.ToEmail)
	assert.Equal(t, "[博客评论] u2 评论了《帖子》", r.Subject)
	assert.Contains(t, r.BodyHTML, "<strong>hello</strong>")
	assert.Contains(t, r.BodyText, "**hello**")
	assert.Contains(t, r.BodyText, "https://blog.example.com/post#comment-")
	assert.Equal(t, "alice@x.com", r.Headers["Reply-To"])
	assert.Empty(t, r.Headers["List-Unsubscribe"])
	assert.Equal(t, "pending", r.Status)
	assert.Equal(t, int32(1), f.wakes.Load(), "提交后唤醒一次")
}

func TestNotifier_ReplyNotifiesOwnerAndParent(t *testing.T) {
	f := newFixture(t, "owner@x.com")
	alice := f.user(t, 2, ptr("alice@x.com"))
	bob := f.user(t, 3, nil)
	root := f.create(t, alice, nil, "root body")
	reply := f.create(t, bob, &root.ID, "reply body")
	rows, err := f.st.ListOutboxByComment(context.Background(), reply.ID)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	owner, rep := rows[0], rows[1]
	assert.Equal(t, notify.KindOwnerNewComment, owner.Kind)
	assert.Equal(t, "[博客评论] u3 回复了 u2 在《帖子》下的评论", owner.Subject)
	assert.Contains(t, owner.BodyText, "> root body")
	_, hasReplyTo := owner.Headers["Reply-To"]
	assert.False(t, hasReplyTo, "评论者没邮箱就不设 Reply-To")
	assert.Equal(t, notify.KindReply, rep.Kind)
	assert.Equal(t, "alice@x.com", rep.ToEmail)
	assert.Equal(t, "u3 回复了你在《帖子》的评论", rep.Subject)
	assert.Equal(t, "List-Unsubscribe=One-Click", rep.Headers["List-Unsubscribe-Post"])
	lu := rep.Headers["List-Unsubscribe"]
	require.True(t, strings.HasPrefix(lu, "<https://comment.example.com/unsubscribe?token="), lu)
	tok := strings.TrimSuffix(strings.TrimPrefix(lu, "<https://comment.example.com/unsubscribe?token="), ">")
	scope, err := notify.ParseUnsubscribeToken(secret, tok)
	require.NoError(t, err)
	assert.Equal(t, notify.UnsubscribeScope{Kind: notify.UnsubscribeGlobal, UserID: alice.ID}, scope)
	assert.Contains(t, rep.BodyText, "退订：https://comment.example.com/unsubscribe?token="+tok)
	assert.Equal(t, int32(2), f.wakes.Load())
}

func TestNotifier_Rules(t *testing.T) {
	f := newFixture(t, "owner@x.com")
	owner := f.user(t, ownerGH, ptr("owner-acct@x.com"))
	alice := f.user(t, 2, ptr("alice@x.com"))
	ctx := context.Background()
	c := f.create(t, owner, nil, "owner root")
	rows, _ := f.st.ListOutboxByComment(ctx, c.ID)
	assert.Empty(t, rows)
	r := f.create(t, alice, &c.ID, "to owner")
	rows, _ = f.st.ListOutboxByComment(ctx, r.ID)
	require.Len(t, rows, 1)
	assert.Equal(t, notify.KindOwnerNewComment, rows[0].Kind)
	require.NoError(t, f.st.SetNotifyReplies(ctx, alice.ID, false))
	r2 := f.create(t, owner, &r.ID, "owner replies")
	rows, _ = f.st.ListOutboxByComment(ctx, r2.ID)
	assert.Empty(t, rows, "博主回复 + 父作者退订 → 无信")
}

func TestNotifier_NoOwnerEmail(t *testing.T) {
	f := newFixture(t, "")
	owner := f.user(t, ownerGH, ptr("owner-acct@x.com"))
	alice := f.user(t, 2, ptr("alice@x.com"))
	ctx := context.Background()
	c := f.create(t, owner, nil, "owner root")
	rows, _ := f.st.ListOutboxByComment(ctx, c.ID)
	assert.Empty(t, rows)
	r := f.create(t, alice, &c.ID, "hi owner")
	rows, _ = f.st.ListOutboxByComment(ctx, r.ID)
	require.Len(t, rows, 1)
	assert.Equal(t, notify.KindReply, rows[0].Kind)
	assert.Equal(t, "owner-acct@x.com", rows[0].ToEmail)
}

func TestNotifier_TitleFallsBackToKey(t *testing.T) {
	f := newFixture(t, "owner@x.com")
	alice := f.user(t, 2, nil)
	v, err := f.svc.Create(context.Background(), viewer(alice), comment.CreateParams{Key: "/no-title", BodyMD: "x", SubscribePage: false})
	require.NoError(t, err)
	rows, _ := f.st.ListOutboxByComment(context.Background(), v.ID)
	require.Len(t, rows, 1)
	assert.Equal(t, "[博客评论] u2 评论了《/no-title》", rows[0].Subject)
}

func TestNotifier_PageSubscriptionAndDirectReplyPriority(t *testing.T) {
	f := newFixture(t, "owner@example.com")
	author := f.user(t, 31, ptr("author@example.com"))
	parent := f.user(t, 32, ptr("parent@example.com"))
	pageSubscriber := f.user(t, 33, ptr("page@example.com"))
	duplicateReply := f.user(t, 34, ptr(" PARENT@EXAMPLE.COM "))
	ctx := context.Background()
	_, err := f.st.UpsertPage(ctx, "/post", "帖子")
	require.NoError(t, err)

	for _, subscriber := range []*store.User{parent, pageSubscriber, duplicateReply} {
		subscribed, err := f.svc.SubscribePage(ctx, viewer(subscriber), "/post", true)
		require.NoError(t, err)
		assert.True(t, subscribed)
	}
	root := f.create(t, parent, nil, "root")
	reply := f.create(t, author, &root.ID, "reply")
	rows, err := f.st.ListOutboxByComment(ctx, reply.ID)
	require.NoError(t, err)
	require.Len(t, rows, 3)
	assert.Equal(t, []string{
		notify.KindOwnerNewComment,
		notify.KindReply,
		notify.KindPageSubscription,
	}, []string{rows[0].Kind, rows[1].Kind, rows[2].Kind})
	assert.Equal(t, "page@example.com", rows[2].ToEmail)
	assert.Equal(t, pageSubscriber.ID, *rows[2].RecipientUserID)
	page, err := f.st.GetPageByKey(ctx, "/post")
	require.NoError(t, err)
	assert.Equal(t, page.ID, *rows[2].SubscriptionPageID)
	assert.Contains(t, rows[2].Subject, "新回复")
	assert.Equal(t, "List-Unsubscribe=One-Click", rows[2].Headers["List-Unsubscribe-Post"])
	lu := rows[2].Headers["List-Unsubscribe"]
	token := strings.TrimSuffix(strings.TrimPrefix(lu, "<https://comment.example.com/unsubscribe?token="), ">")
	scope, err := notify.ParseUnsubscribeToken(secret, token)
	require.NoError(t, err)
	require.NotNil(t, scope.PageID)
	assert.Equal(t, notify.UnsubscribePage, scope.Kind)
	assert.Equal(t, pageSubscriber.ID, scope.UserID)
	assert.Equal(t, page.ID, *scope.PageID)
}
