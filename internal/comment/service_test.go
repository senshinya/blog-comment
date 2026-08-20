package comment_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/comment"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

const ownerGitHubID = 1000

func newService(t *testing.T, n comment.Notifier) (*comment.Service, *store.Store) {
	t.Helper()
	st := storetest.Open(t)
	return comment.NewService(st, n, ownerGitHubID), st
}

func mkUser(t *testing.T, st *store.Store, githubID int64) *store.User {
	t.Helper()
	u, err := st.UpsertUserFromOAuth(context.Background(), store.UpsertUserParams{
		GitHubID: githubID, Login: fmt.Sprintf("u%d", githubID), Name: fmt.Sprintf("U%d", githubID), AvatarURL: "https://a/x",
	})
	require.NoError(t, err)
	return u
}

func viewer(u *store.User) *auth.Viewer {
	return &auth.Viewer{User: u, IsOwner: u.GitHubID == ownerGitHubID}
}

func TestCreate_RootAndReply(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	u := mkUser(t, st, 1)

	root, err := svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/post?utm=1", Title: "帖子", BodyMD: "**hi**"})
	require.NoError(t, err)
	assert.Nil(t, root.ParentID)
	assert.Equal(t, 0, root.Depth)
	assert.Contains(t, root.BodyHTML, "<strong>hi</strong>")
	require.NotNil(t, root.BodyMD)
	assert.Equal(t, "**hi**", *root.BodyMD)
	assert.True(t, root.CanEdit)
	assert.True(t, root.CanDelete)
	assert.Equal(t, "u1", root.User.Login)
	assert.False(t, root.User.IsOwner)
	assert.Equal(t, map[string]int{}, root.Reactions)
	assert.Equal(t, []string{}, root.ViewerReactions)

	page, err := st.GetPageByKey(ctx, "/post")
	require.NoError(t, err, "key 已规范化")
	assert.Equal(t, "帖子", page.Title)

	svc.Now = func() time.Time { return time.Now().Add(time.Minute) } // 绕过 15 秒限速
	reply, err := svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/post", ParentID: &root.ID, BodyMD: "re"})
	require.NoError(t, err)
	require.NotNil(t, reply.ParentID)
	assert.Equal(t, root.ID, *reply.ParentID)
	assert.Equal(t, 1, reply.Depth)
}

func TestCreate_Validation(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	u := mkUser(t, st, 1)
	cases := []struct {
		name  string
		p     comment.CreateParams
		field string
	}{
		{"空内容", comment.CreateParams{Key: "/p", BodyMD: "   "}, "body_md"},
		{"过长", comment.CreateParams{Key: "/p", BodyMD: strings.Repeat("字", comment.MaxBodyChars+1)}, "body_md"},
		{"坏 key", comment.CreateParams{Key: "nope", BodyMD: "x"}, "key"},
		{"标题过长", comment.CreateParams{Key: "/p", Title: strings.Repeat("t", 201), BodyMD: "x"}, "title"},
		{"父评论不存在", comment.CreateParams{Key: "/p", ParentID: ptr(int64(9999)), BodyMD: "x"}, "parent_id"},
	}
	for _, tc := range cases {
		_, err := svc.Create(ctx, viewer(u), tc.p)
		var v *apperr.Validation
		require.True(t, errors.As(err, &v), tc.name)
		assert.Equal(t, tc.field, v.Field, tc.name)
	}
}

func ptr[T any](v T) *T { return &v }

func TestCreate_ParentRules(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	u := mkUser(t, st, 1)
	a, err := svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/a", BodyMD: "a"})
	require.NoError(t, err)
	svc.Now = func() time.Time { return time.Now().Add(time.Minute) } // 绕过 15 秒限速，后面两次都在插入前失败

	_, err = svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/b", ParentID: &a.ID, BodyMD: "x"})
	var v *apperr.Validation
	require.True(t, errors.As(err, &v))
	assert.Contains(t, v.Msg, "不属于该页面")

	require.NoError(t, st.SoftDeleteComment(ctx, a.ID))
	_, err = svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/a", ParentID: &a.ID, BodyMD: "x"})
	require.True(t, errors.As(err, &v))
	assert.Contains(t, v.Msg, "已删除")
}

func TestCreate_DepthCap(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	u := mkUser(t, st, 1)
	pg, err := st.UpsertPage(ctx, "/deep", "")
	require.NoError(t, err)
	hourAgo := time.Now().Add(-time.Hour) // 放在限速窗口外，免得触发 15 秒限制
	deep, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: pg.ID, UserID: u.ID, Depth: comment.MaxDepth, BodyMD: "x", BodyHTML: "x", CreatedAt: &hourAgo})
	require.NoError(t, err)

	_, err = svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/deep", ParentID: &deep.ID, BodyMD: "too deep"})
	var v *apperr.Validation
	require.True(t, errors.As(err, &v))
	assert.Contains(t, v.Msg, "嵌套太深")
}

func TestCreate_BurstRateLimit(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	u := mkUser(t, st, 1)
	_, err := svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/p", BodyMD: "1"})
	require.NoError(t, err)
	_, err = svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/p", BodyMD: "2"})
	var rl *apperr.RateLimited
	require.True(t, errors.As(err, &rl))
	assert.LessOrEqual(t, rl.RetryAfter, 15*time.Second)
	assert.Greater(t, rl.RetryAfter, time.Duration(0))
}

func TestCreate_HourlyRateLimit(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	u := mkUser(t, st, 1)
	pg, err := st.UpsertPage(ctx, "/p", "")
	require.NoError(t, err)
	now := time.Now()
	for i := 0; i < 20; i++ {
		at := now.Add(-time.Duration(59-i*2) * time.Minute) // 59 分钟前到 21 分钟前，每 2 分钟一条
		_, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: pg.ID, UserID: u.ID, BodyMD: "x", BodyHTML: "x", CreatedAt: &at})
		require.NoError(t, err)
	}
	_, err = svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/p", BodyMD: "21"})
	var rl *apperr.RateLimited
	require.True(t, errors.As(err, &rl))
	assert.InDelta(t, 60, rl.RetryAfter.Seconds(), 5, "最早那条 59 分钟前发的，约 1 分钟后释放额度")
}

func TestCreate_AnonymousAndBanned(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	_, err := svc.Create(ctx, &auth.Viewer{}, comment.CreateParams{Key: "/p", BodyMD: "x"})
	assert.True(t, errors.Is(err, apperr.ErrUnauthorized))

	u := mkUser(t, st, 1)
	banned, err := st.BanUser(ctx, u.ID, "")
	require.NoError(t, err)
	_, err = svc.Create(ctx, viewer(banned), comment.CreateParams{Key: "/p", BodyMD: "x"})
	assert.True(t, errors.Is(err, apperr.ErrBanned))
}

type recordingNotifier struct {
	events []comment.CreatedEvent
	err    error
}

func (r *recordingNotifier) CommentCreated(_ context.Context, _ *store.Store, ev comment.CreatedEvent) error {
	r.events = append(r.events, ev)
	return r.err
}

func TestCreate_NotifierInTransaction(t *testing.T) {
	rec := &recordingNotifier{}
	svc, st := newService(t, rec)
	ctx := context.Background()
	u := mkUser(t, st, 1)

	root, err := svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/p", Title: "T", BodyMD: "root"})
	require.NoError(t, err)
	require.Len(t, rec.events, 1)
	assert.Equal(t, root.ID, rec.events[0].Comment.ID)
	assert.Nil(t, rec.events[0].Parent)
	assert.Equal(t, "T", rec.events[0].Page.Title)
	assert.Equal(t, u.ID, rec.events[0].Author.ID)

	// 通知失败 → 整个事务回滚，评论不落库
	svc.Now = func() time.Time { return time.Now().Add(time.Minute) } // 绕过 15 秒限速
	rec.err = errors.New("smtp down")
	_, err = svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/p", ParentID: &root.ID, BodyMD: "reply"})
	require.Error(t, err)
	page, err := st.GetPageByKey(ctx, "/p")
	require.NoError(t, err)
	n, err := st.CountPageComments(ctx, page.ID)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	require.Len(t, rec.events, 2)
	assert.Equal(t, root.ID, rec.events[1].Parent.ID)
}
