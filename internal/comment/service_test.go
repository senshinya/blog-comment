package comment_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/admin"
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
	return comment.NewService(st, n, ownerGitHubID, "https://comment.example.com", []byte("avatar-test-key")), st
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
	assert.Equal(t, "https://comment.example.com/avatar/"+strconv.FormatInt(u.ID, 10)+"/"+
		comment.PublicAvatarToken([]byte("avatar-test-key"), u.ID), root.User.AvatarURL)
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

func TestNormalizeBody_Boundaries(t *testing.T) {
	want := strings.Repeat("界", comment.MaxBodyChars)
	got, err := comment.NormalizeBody(" \n" + want + "\t ")
	require.NoError(t, err)
	assert.Equal(t, want, got)

	for _, raw := range []string{" \t\n ", strings.Repeat("界", comment.MaxBodyChars+1)} {
		got, err := comment.NormalizeBody(raw)
		assert.Empty(t, got)
		var validation *apperr.Validation
		require.ErrorAs(t, err, &validation)
		assert.Equal(t, "body_md", validation.Field)
		assert.Less(t, len(err.Error()), 100, "validation errors must be bounded and content-free")
		assert.NotContains(t, err.Error(), raw)
	}
}

func TestPreview_UsesCanonicalPublishRendererWithoutWrites(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	u := mkUser(t, st, 7501)
	raw := "  **preview**\nsecond  "

	preview, err := svc.Preview(raw)
	require.NoError(t, err)
	created, err := svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/preview", BodyMD: raw})
	require.NoError(t, err)
	assert.Equal(t, created.BodyHTML, preview)
	editRaw := "~~edited~~\nwith break"
	editPreview, err := svc.Preview(editRaw)
	require.NoError(t, err)
	edited, err := svc.Edit(ctx, viewer(u), created.ID, editRaw)
	require.NoError(t, err)
	assert.Equal(t, edited.BodyHTML, editPreview, "preview 和 edit 必须复用完全相同的渲染路径")

	var beforeComments, beforeOutbox int
	require.NoError(t, st.QueryRow(ctx, `SELECT count(*) FROM comments`).Scan(&beforeComments))
	require.NoError(t, st.QueryRow(ctx, `SELECT count(*) FROM email_outbox`).Scan(&beforeOutbox))
	_, err = svc.Preview(strings.Repeat("界", comment.MaxBodyChars))
	require.NoError(t, err)
	_, err = svc.Preview(strings.Repeat("界", comment.MaxBodyChars+1))
	var validation *apperr.Validation
	require.ErrorAs(t, err, &validation)
	assert.Equal(t, "body_md", validation.Field)
	var afterComments, afterOutbox int
	require.NoError(t, st.QueryRow(ctx, `SELECT count(*) FROM comments`).Scan(&afterComments))
	require.NoError(t, st.QueryRow(ctx, `SELECT count(*) FROM email_outbox`).Scan(&afterOutbox))
	assert.Equal(t, beforeComments, afterComments)
	assert.Equal(t, beforeOutbox, afterOutbox)
}

func TestPageSubscription_CreateDesiredStateAndThreadProjection(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	user := mkUser(t, st, 7520)

	_, err := svc.Create(ctx, viewer(user), comment.CreateParams{
		Key: "/subscribed", Title: "Subscribed", BodyMD: "first", SubscribePage: true,
	})
	require.NoError(t, err)
	thread, err := svc.Thread(ctx, viewer(user), "/subscribed", "asc", "", 0)
	require.NoError(t, err)
	require.NotNil(t, thread.Page)
	assert.True(t, thread.Page.ViewerSubscribed)
	anonymous, err := svc.Thread(ctx, &auth.Viewer{}, "/subscribed", "asc", "", 0)
	require.NoError(t, err)
	assert.False(t, anonymous.Page.ViewerSubscribed)

	svc.Now = func() time.Time { return time.Now().Add(time.Minute) }
	_, err = svc.Create(ctx, viewer(user), comment.CreateParams{
		Key: "/subscribed", BodyMD: "second", SubscribePage: false,
	})
	require.NoError(t, err)
	thread, err = svc.Thread(ctx, viewer(user), "/subscribed", "asc", "", 0)
	require.NoError(t, err)
	assert.False(t, thread.Page.ViewerSubscribed)
}

func TestPageSubscription_StandaloneAndCreateRollback(t *testing.T) {
	ctx := context.Background()
	recorder := &recordingNotifier{err: errors.New("enqueue failed")}
	svc, st := newService(t, recorder)
	user := mkUser(t, st, 7521)

	subscribed, err := svc.SubscribePage(ctx, viewer(user), "/unknown", false)
	require.NoError(t, err)
	assert.False(t, subscribed)
	_, err = st.GetPageByKey(ctx, "/unknown")
	assert.ErrorIs(t, err, apperr.ErrNotFound)

	_, err = svc.SubscribePage(ctx, viewer(user), "/standalone", true)
	assert.ErrorIs(t, err, apperr.ErrNotFound)
	page, err := st.UpsertPage(ctx, "/standalone", "Standalone")
	require.NoError(t, err)
	subscribed, err = svc.SubscribePage(ctx, viewer(user), "/standalone", true)
	require.NoError(t, err)
	assert.True(t, subscribed)
	isSubscribed, err := st.IsPageSubscribed(ctx, user.ID, page.ID)
	require.NoError(t, err)
	assert.True(t, isSubscribed)

	rollbackPage, err := st.UpsertPage(ctx, "/rollback-subscription", "")
	require.NoError(t, err)
	_, err = svc.Create(ctx, viewer(user), comment.CreateParams{
		Key: "/rollback-subscription", BodyMD: "not committed", SubscribePage: true,
	})
	require.Error(t, err)
	isSubscribed, err = st.IsPageSubscribed(ctx, user.ID, rollbackPage.ID)
	require.NoError(t, err)
	assert.False(t, isSubscribed)
	count, err := st.CountPageComments(ctx, rollbackPage.ID)
	require.NoError(t, err)
	assert.Zero(t, count)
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

type wakingNotifier struct {
	comment.NopNotifier
	wakes int
	fail  bool
}

func (w *wakingNotifier) CommentCreated(context.Context, *store.Store, comment.CreatedEvent) error {
	if w.fail {
		return errors.New("enqueue failed")
	}
	return nil
}

func (w *wakingNotifier) Wake() { w.wakes++ }

func TestCreate_WakesNotifierOnlyAfterCommit(t *testing.T) {
	n := &wakingNotifier{}
	svc, st := newService(t, n)
	ctx := context.Background()
	u := mkUser(t, st, 1)
	_, err := svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/p", BodyMD: "a"})
	require.NoError(t, err)
	assert.Equal(t, 1, n.wakes)
	n.fail = true
	svc.Now = func() time.Time { return time.Now().Add(time.Minute) }
	_, err = svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/p", BodyMD: "b"})
	require.Error(t, err)
	assert.Equal(t, 1, n.wakes, "事务回滚不唤醒")
	cnt, err := st.CountPageComments(ctx, 1)
	require.NoError(t, err)
	assert.Equal(t, 1, cnt, "失败的创建已回滚")
}

type txOutboxNotifier struct {
	entered chan struct{}
	release chan struct{}
}

func (n *txOutboxNotifier) CommentCreated(ctx context.Context, tx *store.Store, ev comment.CreatedEvent) error {
	_, err := tx.EnqueueEmail(ctx, store.EnqueueEmailParams{
		ToEmail: "moderation@example.com", Subject: "created", BodyText: "created", BodyHTML: "<p>created</p>",
		Kind: "reply", CommentID: &ev.Comment.ID, NextAttemptAt: time.Now(),
	})
	if err != nil || n.entered == nil {
		return err
	}
	close(n.entered)
	select {
	case <-n.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type createResult struct {
	view *comment.CommentView
	err  error
}

func TestPreferenceFirstLocksNotificationStateBeforeUser(t *testing.T) {
	base := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	blocker := openCommentServiceStore(t, ctx, "notification_user_blocker")
	preferenceStore := openCommentServiceStore(t, ctx, "notification_preference_first")
	createStore := openCommentServiceStore(t, ctx, "notification_state_create")
	user := mkUser(t, base, 5150)

	userLocked := make(chan struct{})
	releaseUser := make(chan struct{})
	preferenceUpdated := make(chan struct{})
	releasePreference := make(chan struct{})
	closeOnce := func(ch chan struct{}) {
		select {
		case <-ch:
		default:
			close(ch)
		}
	}
	t.Cleanup(func() {
		closeOnce(releaseUser)
		closeOnce(releasePreference)
	})
	blockerDone := make(chan error, 1)
	go func() {
		blockerDone <- blocker.Tx(ctx, func(tx *store.Store) error {
			if _, err := tx.LockUserForUpdate(ctx, user.ID); err != nil {
				return err
			}
			close(userLocked)
			select {
			case <-releaseUser:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	select {
	case <-userLocked:
	case <-ctx.Done():
		t.Fatal("user blocker did not acquire the row lock")
	}

	preferenceDone := make(chan error, 1)
	go func() {
		preferenceDone <- preferenceStore.Tx(ctx, func(tx *store.Store) error {
			if err := tx.SetNotifyReplies(ctx, user.ID, false); err != nil {
				return err
			}
			close(preferenceUpdated)
			select {
			case <-releasePreference:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	waitForCommentServiceLock(t, ctx, base, "notification_preference_first")

	svc := comment.NewService(createStore, comment.NopNotifier{}, ownerGitHubID, "https://comment.example.com", []byte("avatar-test-key"))
	createDone := make(chan createResult, 1)
	go func() {
		view, err := svc.Create(ctx, viewer(user), comment.CreateParams{Key: "/notification-order", BodyMD: "x"})
		createDone <- createResult{view: view, err: err}
	}()
	waitForCommentServiceLock(t, ctx, base, "notification_state_create")
	require.Eventually(t, func() bool {
		var waitEvent string
		err := base.QueryRow(ctx, `
			SELECT wait_event FROM pg_stat_activity
			WHERE application_name = 'notification_state_create' AND state = 'active'`).Scan(&waitEvent)
		return err == nil && strings.EqualFold(waitEvent, "advisory")
	}, 2*time.Second, 10*time.Millisecond, "Create must wait on advisory before attempting the user row")

	closeOnce(releaseUser)
	require.NoError(t, <-blockerDone)
	select {
	case <-preferenceUpdated:
	case <-ctx.Done():
		t.Fatal("preference update did not acquire the user row after the blocker released")
	}
	closeOnce(releasePreference)
	require.NoError(t, <-preferenceDone)
	created := <-createDone
	require.NoError(t, created.err)
	require.NotNil(t, created.view)
	updated, err := base.GetUser(ctx, user.ID)
	require.NoError(t, err)
	assert.False(t, updated.NotifyReplies)
}

func TestPreferenceChangeWaitsForInFlightCreate(t *testing.T) {
	base := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	createStore := openCommentServiceStore(t, ctx, "notification_create_first")
	preferenceStore := openCommentServiceStore(t, ctx, "notification_preference_wait")
	user := mkUser(t, base, 5151)
	notifier := &txOutboxNotifier{entered: make(chan struct{}), release: make(chan struct{})}
	svc := comment.NewService(createStore, notifier, ownerGitHubID, "https://comment.example.com", []byte("avatar-test-key"))

	createDone := make(chan createResult, 1)
	go func() {
		view, err := svc.Create(ctx, viewer(user), comment.CreateParams{Key: "/notification-create-first", BodyMD: "x"})
		createDone <- createResult{view: view, err: err}
	}()
	select {
	case <-notifier.entered:
	case <-ctx.Done():
		t.Fatal("create did not reach notifier barrier")
	}

	preferenceDone := make(chan error, 1)
	go func() { preferenceDone <- preferenceStore.SetNotifyReplies(ctx, user.ID, false) }()
	waitForCommentServiceLock(t, ctx, base, "notification_preference_wait")

	close(notifier.release)
	created := <-createDone
	require.NoError(t, created.err)
	require.NoError(t, <-preferenceDone)
	updated, err := base.GetUser(ctx, user.ID)
	require.NoError(t, err)
	assert.False(t, updated.NotifyReplies)
}

func TestCreateWaitsForBanAndRejectsStaleViewer(t *testing.T) {
	base := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	blockerStore := openCommentServiceStore(t, ctx, "comment_create_ban_blocker")
	banStore := openCommentServiceStore(t, ctx, "comment_create_ban_mutation")
	createStore := openCommentServiceStore(t, ctx, "comment_create_ban_late_create")
	owner := mkUser(t, base, ownerGitHubID)
	target := mkUser(t, base, 5101)
	staleViewer := viewer(target)
	page, err := base.UpsertPage(ctx, "/ban-seed", "Ban seed")
	require.NoError(t, err)
	old := time.Now().Add(-2 * time.Hour)
	seed, err := base.InsertComment(ctx, store.InsertCommentParams{
		PageID: page.ID, UserID: target.ID, BodyMD: "seed", BodyHTML: "<p>seed</p>", CreatedAt: &old,
	})
	require.NoError(t, err)

	seedLocked := make(chan struct{})
	releaseSeed := make(chan struct{})
	blockerDone := make(chan error, 1)
	go func() {
		blockerDone <- blockerStore.Tx(ctx, func(tx *store.Store) error {
			var id int64
			if lockErr := tx.QueryRow(ctx, `SELECT id FROM comments WHERE id = $1 FOR UPDATE`, seed.ID).Scan(&id); lockErr != nil {
				return lockErr
			}
			close(seedLocked)
			select {
			case <-releaseSeed:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	select {
	case <-seedLocked:
	case <-ctx.Done():
		t.Fatal("seed comment lock was not acquired")
	}

	banDone := make(chan error, 1)
	go func() {
		_, banErr := (&admin.Service{Store: banStore}).BanUser(
			ctx, admin.Actor{UserID: owner.ID, Owner: true}, target.ID, "spam", true, "ban-before-create",
		)
		banDone <- banErr
	}()
	waitForCommentServiceLock(t, ctx, base, "comment_create_ban_mutation")

	createSvc := comment.NewService(createStore, &txOutboxNotifier{}, ownerGitHubID, "https://comment.example.com", []byte("avatar-test-key"))
	createDone := make(chan createResult, 1)
	go func() {
		view, createErr := createSvc.Create(ctx, staleViewer, comment.CreateParams{Key: "/ban-late", BodyMD: "late"})
		createDone <- createResult{view: view, err: createErr}
	}()
	var earlyCreate *createResult
	require.Eventually(t, func() bool {
		select {
		case result := <-createDone:
			earlyCreate = &result
			return true
		default:
			return commentServiceApplicationWaiting(ctx, base, "comment_create_ban_late_create")
		}
	}, 2*time.Second, 10*time.Millisecond, "late create neither completed nor waited on the user lock")

	close(releaseSeed)
	require.NoError(t, <-blockerDone)
	require.NoError(t, <-banDone)
	result := createResult{}
	if earlyCreate != nil {
		result = *earlyCreate
	} else {
		result = <-createDone
	}
	assert.Nil(t, result.view)
	assert.ErrorIs(t, result.err, apperr.ErrBanned)
	assertNoLiveUserCommentsOrOutbox(t, ctx, base, target.ID)
}

func TestBanWaitsForCreateThenDeletesNewComment(t *testing.T) {
	base := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	createStore := openCommentServiceStore(t, ctx, "comment_create_first")
	banStore := openCommentServiceStore(t, ctx, "comment_ban_after_create")
	owner := mkUser(t, base, ownerGitHubID)
	target := mkUser(t, base, 5201)
	notifier := &txOutboxNotifier{entered: make(chan struct{}), release: make(chan struct{})}
	createSvc := comment.NewService(createStore, notifier, ownerGitHubID, "https://comment.example.com", []byte("avatar-test-key"))
	createDone := make(chan createResult, 1)
	go func() {
		view, createErr := createSvc.Create(ctx, viewer(target), comment.CreateParams{Key: "/create-first", BodyMD: "new"})
		createDone <- createResult{view: view, err: createErr}
	}()
	select {
	case <-notifier.entered:
	case <-ctx.Done():
		t.Fatal("create did not reach its transaction barrier")
	}

	banDone := make(chan error, 1)
	go func() {
		_, banErr := (&admin.Service{Store: banStore}).BanUser(
			ctx, admin.Actor{UserID: owner.ID, Owner: true}, target.ID, "spam", true, "ban-after-create",
		)
		banDone <- banErr
	}()
	banWaited := false
	var earlyBan *error
	require.Eventually(t, func() bool {
		select {
		case banErr := <-banDone:
			earlyBan = &banErr
			return true
		default:
			banWaited = commentServiceApplicationWaiting(ctx, base, "comment_ban_after_create")
			return banWaited
		}
	}, 2*time.Second, 10*time.Millisecond, "ban neither completed nor waited on create's user lock")

	close(notifier.release)
	created := <-createDone
	require.NoError(t, created.err)
	require.NotNil(t, created.view)
	var banErr error
	if earlyBan != nil {
		banErr = *earlyBan
	} else {
		banErr = <-banDone
	}
	require.NoError(t, banErr)
	assert.True(t, banWaited, "ban must wait for the create transaction's user lock")
	var live int64
	require.NoError(t, base.QueryRow(ctx, `SELECT count(*) FROM comments WHERE user_id = $1 AND deleted_at IS NULL`, target.ID).Scan(&live))
	assert.Zero(t, live)
}

func openCommentServiceStore(t *testing.T, ctx context.Context, application string) *store.Store {
	t.Helper()
	databaseURL, err := url.Parse(os.Getenv("TEST_DATABASE_URL"))
	require.NoError(t, err)
	query := databaseURL.Query()
	query.Set("application_name", application)
	databaseURL.RawQuery = query.Encode()
	st, err := store.New(ctx, databaseURL.String())
	require.NoError(t, err)
	t.Cleanup(st.Close)
	return st
}

func commentServiceApplicationWaiting(ctx context.Context, observer *store.Store, application string) bool {
	var waiting bool
	err := observer.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM pg_stat_activity
		WHERE application_name = $1 AND state = 'active' AND wait_event_type = 'Lock'
	)`, application).Scan(&waiting)
	return err == nil && waiting
}

func waitForCommentServiceLock(t *testing.T, ctx context.Context, observer *store.Store, application string) {
	t.Helper()
	require.Eventually(t, func() bool {
		return commentServiceApplicationWaiting(ctx, observer, application)
	}, 2*time.Second, 10*time.Millisecond, "%s did not enter a database lock wait", application)
}

func assertNoLiveUserCommentsOrOutbox(t *testing.T, ctx context.Context, st *store.Store, userID int64) {
	t.Helper()
	var liveComments, outbox int64
	require.NoError(t, st.QueryRow(ctx, `SELECT count(*) FROM comments WHERE user_id = $1 AND deleted_at IS NULL`, userID).Scan(&liveComments))
	require.NoError(t, st.QueryRow(ctx, `
		SELECT count(*) FROM email_outbox e
		JOIN comments c ON c.id = e.comment_id
		WHERE c.user_id = $1`, userID).Scan(&outbox))
	assert.Zero(t, liveComments)
	assert.Zero(t, outbox)
}

func TestThread_PaginationAndViews(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	alice := mkUser(t, st, 1)
	bob := mkUser(t, st, 2)
	pg, err := st.UpsertPage(ctx, "/p", "P")
	require.NoError(t, err)
	base := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	mk := func(u *store.User, parent *int64, depth int, i int) *store.Comment {
		at := base.Add(time.Duration(i) * time.Second)
		c, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: pg.ID, ParentID: parent, UserID: u.ID, Depth: depth, BodyMD: "m", BodyHTML: "<p>m</p>", CreatedAt: &at})
		require.NoError(t, err)
		return c
	}
	r1 := mk(alice, nil, 0, 1)
	r2 := mk(bob, nil, 0, 2)
	r3 := mk(alice, nil, 0, 3)
	c1 := mk(bob, &r1.ID, 1, 4)
	mk(alice, &c1.ID, 2, 5)
	require.NoError(t, st.SoftDeleteComment(ctx, c1.ID)) // 有活后代 → 占位
	require.NoError(t, st.AddReaction(ctx, bob.ID, store.Target{Type: store.TargetPage, ID: pg.ID}, "heart"))
	require.NoError(t, st.AddReaction(ctx, bob.ID, store.Target{Type: store.TargetComment, ID: r1.ID}, "+1"))

	// 空页面
	empty, err := svc.Thread(ctx, &auth.Viewer{}, "/none", "asc", "", 0)
	require.NoError(t, err)
	assert.Nil(t, empty.Page)
	assert.Empty(t, empty.Comments)
	assert.Nil(t, empty.NextCursor)
	assert.Equal(t, 0, empty.TotalComments)

	// 第一页：limit 2 → r1 及其子树 + r2
	p1, err := svc.Thread(ctx, viewer(bob), "/p/", "asc", "", 2)
	require.NoError(t, err)
	require.NotNil(t, p1.Page)
	assert.Equal(t, "/p", p1.Page.Key)
	assert.Equal(t, map[string]int{"heart": 1}, p1.Page.Reactions)
	assert.Equal(t, []string{"heart"}, p1.Page.ViewerReactions)
	assert.Equal(t, 4, p1.TotalComments, "5 条减去 1 条已删除")
	require.NotNil(t, p1.NextCursor)
	got := make([]int64, 0)
	for _, c := range p1.Comments {
		got = append(got, c.ID)
	}
	assert.Equal(t, []int64{r1.ID, c1.ID, c1.ID + 1, r2.ID}, got)

	assert.Equal(t, map[string]int{"+1": 1}, p1.Comments[0].Reactions)
	assert.Equal(t, []string{"+1"}, p1.Comments[0].ViewerReactions)
	assert.Nil(t, p1.Comments[0].BodyMD, "别人的评论不带源码")
	assert.False(t, p1.Comments[0].CanEdit)
	assert.True(t, p1.Comments[1].Deleted)
	assert.NotNil(t, p1.Comments[3].BodyMD, "自己的带源码")
	assert.True(t, p1.Comments[3].CanEdit)

	// 第二页
	p2, err := svc.Thread(ctx, viewer(bob), "/p", "asc", *p1.NextCursor, 2)
	require.NoError(t, err)
	require.Len(t, p2.Comments, 1)
	assert.Equal(t, r3.ID, p2.Comments[0].ID)
	assert.Nil(t, p2.NextCursor)

	// 博主能删任何人的
	owner := mkUser(t, st, ownerGitHubID)
	po, err := svc.Thread(ctx, viewer(owner), "/p", "asc", "", 0)
	require.NoError(t, err)
	assert.True(t, po.Comments[0].CanDelete)
	assert.False(t, po.Comments[0].CanEdit)

	_, err = svc.Thread(ctx, &auth.Viewer{}, "/p", "asc", "garbage", 0)
	var v *apperr.Validation
	assert.True(t, errors.As(err, &v))
	_, err = svc.Thread(ctx, &auth.Viewer{}, "/p", "asc", "", 101)
	assert.True(t, errors.As(err, &v))
}

func TestThread_OrderCursorAndFocusedContext(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	alice := mkUser(t, st, 7301)
	pg, err := st.UpsertPage(ctx, "/focus", "Focus")
	require.NoError(t, err)
	other, err := st.UpsertPage(ctx, "/other-focus", "Other")
	require.NoError(t, err)
	base := time.Date(2026, 8, 22, 11, 0, 0, 0, time.UTC)
	insertAt := func(pageID int64, parent *int64, depth, offset int) *store.Comment {
		at := base.Add(time.Duration(offset) * time.Second)
		c, insertErr := st.InsertComment(ctx, store.InsertCommentParams{
			PageID: pageID, ParentID: parent, UserID: alice.ID, Depth: depth,
			BodyMD: fmt.Sprintf("comment-%d", offset), BodyHTML: fmt.Sprintf("<p>comment-%d</p>", offset), CreatedAt: &at,
		})
		require.NoError(t, insertErr)
		return c
	}
	r1 := insertAt(pg.ID, nil, 0, 1)
	r2 := insertAt(pg.ID, nil, 0, 2)
	r3 := insertAt(pg.ID, nil, 0, 3)
	child := insertAt(pg.ID, &r2.ID, 1, 4)
	deep := insertAt(pg.ID, &child.ID, 2, 5)
	lateSibling := insertAt(pg.ID, &r2.ID, 1, 7)
	earlySibling := insertAt(pg.ID, &r2.ID, 1, 6)
	otherComment := insertAt(other.ID, nil, 0, 8)

	desc, err := svc.Thread(ctx, viewer(alice), "/focus", "desc", "", 2)
	require.NoError(t, err)
	require.NotNil(t, desc.NextCursor)
	assert.Equal(t, []int64{r3.ID, r2.ID, child.ID, deep.ID, earlySibling.ID, lateSibling.ID}, commentViewIDs(desc.Comments),
		"desc 只反转顶层评论；同层回复仍按 created_at,id 升序")

	page2, err := svc.Thread(ctx, viewer(alice), "/focus", "desc", *desc.NextCursor, 2)
	require.NoError(t, err)
	assert.Equal(t, []int64{r1.ID}, commentViewIDs(page2.Comments))
	_, err = svc.Thread(ctx, viewer(alice), "/focus", "asc", *desc.NextCursor, 2)
	var validation *apperr.Validation
	require.ErrorAs(t, err, &validation)
	assert.Equal(t, "cursor", validation.Field)
	legacy := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(
		`{"created_at":%q,"id":%d}`, r2.CreatedAt.UTC().Format(time.RFC3339Nano), r2.ID,
	)))
	_, err = svc.Thread(ctx, viewer(alice), "/focus", "asc", legacy, 2)
	require.ErrorAs(t, err, &validation)
	assert.Equal(t, "cursor", validation.Field, "旧版无 version/order 的 cursor 必须明确失效")

	focused, err := svc.FocusThread(ctx, viewer(alice), "/focus", deep.ID)
	require.NoError(t, err)
	assert.Equal(t, deep.ID, focused.FocusCommentID)
	assert.Equal(t, []int64{r2.ID, child.ID, deep.ID, earlySibling.ID, lateSibling.ID}, commentViewIDs(focused.Comments))
	_, err = svc.FocusThread(ctx, viewer(alice), "/focus", otherComment.ID)
	assert.ErrorIs(t, err, apperr.ErrNotFound)

	require.NoError(t, st.SoftDeleteComment(ctx, child.ID))
	focused, err = svc.FocusThread(ctx, viewer(alice), "/focus", child.ID)
	require.NoError(t, err)
	assert.Equal(t, []int64{r2.ID, child.ID, deep.ID, earlySibling.ID, lateSibling.ID}, commentViewIDs(focused.Comments))
	assert.True(t, focused.Comments[1].Deleted)

	require.NoError(t, st.SoftDeleteComment(ctx, deep.ID))
	_, err = svc.FocusThread(ctx, viewer(alice), "/focus", deep.ID)
	assert.ErrorIs(t, err, apperr.ErrNotFound)
}

func commentViewIDs(views []*comment.CommentView) []int64 {
	ids := make([]int64, 0, len(views))
	for _, view := range views {
		ids = append(ids, view.ID)
	}
	return ids
}

func TestThread_DeletedPlaceholderJSON(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	u := mkUser(t, st, 1)
	root, err := svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/p", BodyMD: "root"})
	require.NoError(t, err)
	svc.Now = func() time.Time { return time.Now().Add(time.Minute) }
	_, err = svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/p", ParentID: &root.ID, BodyMD: "child"})
	require.NoError(t, err)
	require.NoError(t, st.SoftDeleteComment(ctx, root.ID))

	th, err := svc.Thread(ctx, &auth.Viewer{}, "/p", "asc", "", 0)
	require.NoError(t, err)
	raw, err := json.Marshal(th.Comments[0])
	require.NoError(t, err)
	assert.JSONEq(t, fmt.Sprintf(`{"id":%d,"parent_id":null,"depth":0,"deleted":true}`, root.ID), string(raw))
}

func TestPageViewerReactions_ProjectsCurrentUserByNormalizedKey(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	mine := mkUser(t, st, 8301)
	other := mkUser(t, st, 8302)
	pageA, err := st.UpsertPage(ctx, "/memo-a", "")
	require.NoError(t, err)
	pageB, err := st.UpsertPage(ctx, "/memo-b", "")
	require.NoError(t, err)
	require.NoError(t, st.AddReaction(ctx, mine.ID, store.Target{Type: store.TargetPage, ID: pageA.ID}, "heart"))
	require.NoError(t, st.AddReaction(ctx, other.ID, store.Target{Type: store.TargetPage, ID: pageA.ID}, "eyes"))
	require.NoError(t, st.AddReaction(ctx, other.ID, store.Target{Type: store.TargetPage, ID: pageB.ID}, "laugh"))

	got, err := svc.PageViewerReactions(ctx, viewer(mine), []string{"/memo-a/", "/memo-b", "/missing", "/memo-a"})
	require.NoError(t, err)
	assert.Equal(t, map[string][]string{
		"/memo-a":  {"heart"},
		"/memo-b":  {},
		"/missing": {},
	}, got)
}

func TestPageViewerReactions_AnonymousGetsEmptyProjection(t *testing.T) {
	svc, _ := newService(t, nil)

	got, err := svc.PageViewerReactions(context.Background(), &auth.Viewer{}, []string{"/memo-a/", "/memo-b"})
	require.NoError(t, err)
	assert.Equal(t, map[string][]string{
		"/memo-a": {},
		"/memo-b": {},
	}, got)
}

func TestPageViewerReactions_ValidatesBatch(t *testing.T) {
	svc, _ := newService(t, nil)
	ctx := context.Background()

	_, err := svc.PageViewerReactions(ctx, &auth.Viewer{}, nil)
	var validation *apperr.Validation
	require.ErrorAs(t, err, &validation)
	assert.Equal(t, "key", validation.Field)

	many := make([]string, comment.MaxCountKeys+1)
	for i := range many {
		many[i] = fmt.Sprintf("/k%d", i)
	}
	_, err = svc.PageViewerReactions(ctx, &auth.Viewer{}, many)
	require.ErrorAs(t, err, &validation)
	assert.Equal(t, "key", validation.Field)
}

func TestCounts(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	u := mkUser(t, st, 1)
	pg, err := st.UpsertPage(ctx, "/a", "")
	require.NoError(t, err)
	for i := 0; i < 3; i++ {
		_, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: pg.ID, UserID: u.ID, BodyMD: "x", BodyHTML: "x"})
		require.NoError(t, err)
	}
	require.NoError(t, st.AddReaction(ctx, u.ID, store.Target{Type: store.TargetPage, ID: pg.ID}, "rocket"))

	counts, err := svc.Counts(ctx, []string{"/a/", "/b"})
	require.NoError(t, err)
	assert.Equal(t, comment.CountView{Comments: 3, Reactions: map[string]int{"rocket": 1}}, counts["/a"])
	assert.Equal(t, comment.CountView{Comments: 0, Reactions: map[string]int{}}, counts["/b"])

	_, err = svc.Counts(ctx, nil)
	var v *apperr.Validation
	assert.True(t, errors.As(err, &v))
	many := make([]string, 51)
	for i := range many {
		many[i] = fmt.Sprintf("/k%d", i)
	}
	_, err = svc.Counts(ctx, many)
	assert.True(t, errors.As(err, &v))
}

func TestRecentComments_SafeProjectionLimitsAndCursor(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	user := mkUser(t, st, 8210)
	page, err := st.UpsertPage(ctx, "/recent-service", "Recent")
	require.NoError(t, err)
	base := time.Date(2026, 8, 22, 9, 0, 0, 0, time.UTC)
	for i := range 3 {
		at := base.Add(time.Duration(i) * time.Second)
		_, err = st.InsertComment(ctx, store.InsertCommentParams{
			PageID: page.ID, UserID: user.ID, BodyMD: "private", BodyHTML: "<p>public</p>", CreatedAt: &at,
		})
		require.NoError(t, err)
	}

	first, err := svc.Recent(ctx, "", 2)
	require.NoError(t, err)
	require.Len(t, first.Items, 2)
	require.NotNil(t, first.NextCursor)
	assert.Equal(t, "/recent-service", first.Items[0].Page.Key)
	assert.Equal(t, "https://comment.example.com/avatar/"+strconv.FormatInt(user.ID, 10)+"/"+
		comment.PublicAvatarToken([]byte("avatar-test-key"), user.ID), first.Items[0].Author.AvatarURL)
	encoded, err := json.Marshal(first.Items[0])
	require.NoError(t, err)
	for _, forbidden := range []string{"body_md", "email", "can_edit", "viewer_reactions", "banned"} {
		assert.NotContains(t, string(encoded), forbidden)
	}

	second, err := svc.Recent(ctx, *first.NextCursor, 2)
	require.NoError(t, err)
	require.Len(t, second.Items, 1)
	assert.Nil(t, second.NextCursor)
	for _, limit := range []int{-1, comment.MaxRecentPageSize + 1} {
		_, err = svc.Recent(ctx, "", limit)
		var validation *apperr.Validation
		require.ErrorAs(t, err, &validation)
		assert.Equal(t, "limit", validation.Field)
	}
	_, err = svc.Recent(ctx, "old-cursor", 0)
	var validation *apperr.Validation
	require.ErrorAs(t, err, &validation)
	assert.Equal(t, "cursor", validation.Field)
}

func TestEdit(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	alice := mkUser(t, st, 1)
	bob := mkUser(t, st, 2)
	owner := mkUser(t, st, ownerGitHubID)
	c, err := svc.Create(ctx, viewer(alice), comment.CreateParams{Key: "/p", BodyMD: "v1"})
	require.NoError(t, err)

	edited, err := svc.Edit(ctx, viewer(alice), c.ID, "*v2*")
	require.NoError(t, err)
	assert.Contains(t, edited.BodyHTML, "<em>v2</em>")
	assert.NotNil(t, edited.EditedAt)
	assert.Equal(t, "*v2*", *edited.BodyMD)

	_, err = svc.Edit(ctx, viewer(bob), c.ID, "hack")
	assert.True(t, errors.Is(err, apperr.ErrForbidden))
	_, err = svc.Edit(ctx, viewer(owner), c.ID, "owner cannot edit others")
	assert.True(t, errors.Is(err, apperr.ErrForbidden), "博主也不能改别人的话")
	_, err = svc.Edit(ctx, &auth.Viewer{}, c.ID, "x")
	assert.True(t, errors.Is(err, apperr.ErrUnauthorized))
	_, err = svc.Edit(ctx, viewer(alice), c.ID, "  ")
	var v *apperr.Validation
	assert.True(t, errors.As(err, &v))

	require.NoError(t, st.SoftDeleteComment(ctx, c.ID))
	_, err = svc.Edit(ctx, viewer(alice), c.ID, "after delete")
	assert.True(t, errors.Is(err, apperr.ErrNotFound))
	_, err = svc.Edit(ctx, viewer(alice), 9999, "x")
	assert.True(t, errors.Is(err, apperr.ErrNotFound))

	bannedAlice, err := st.BanUser(ctx, alice.ID, "")
	require.NoError(t, err)
	_, err = svc.Edit(ctx, viewer(bannedAlice), c.ID, "still banned")
	assert.True(t, errors.Is(err, apperr.ErrBanned), "被封禁的作者也不能改自己的")
}

func TestDelete(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	alice := mkUser(t, st, 1)
	bob := mkUser(t, st, 2)
	owner := mkUser(t, st, ownerGitHubID)
	a, err := svc.Create(ctx, viewer(alice), comment.CreateParams{Key: "/p", BodyMD: "a"})
	require.NoError(t, err)
	b, err := svc.Create(ctx, viewer(bob), comment.CreateParams{Key: "/p", BodyMD: "b"})
	require.NoError(t, err)

	assert.True(t, errors.Is(svc.Delete(ctx, viewer(bob), a.ID), apperr.ErrForbidden))
	assert.True(t, errors.Is(svc.Delete(ctx, &auth.Viewer{}, a.ID), apperr.ErrUnauthorized))
	require.NoError(t, svc.Delete(ctx, viewer(alice), a.ID), "作者删自己的")
	require.NoError(t, svc.Delete(ctx, viewer(owner), b.ID), "博主删别人的")
	assert.True(t, errors.Is(svc.Delete(ctx, viewer(alice), a.ID), apperr.ErrNotFound), "重复删除")
	assert.True(t, errors.Is(svc.Delete(ctx, viewer(alice), 9999), apperr.ErrNotFound))

	banned, err := st.BanUser(ctx, bob.ID, "")
	require.NoError(t, err)
	pg, err := st.GetPageByKey(ctx, "/p")
	require.NoError(t, err)
	c, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: pg.ID, UserID: bob.ID, BodyMD: "x", BodyHTML: "x"})
	require.NoError(t, err)
	assert.True(t, errors.Is(svc.Delete(ctx, viewer(banned), c.ID), apperr.ErrBanned), "被封禁者不能删自己的")

	bannedOwner, err := st.BanUser(ctx, owner.ID, "")
	require.NoError(t, err)
	assert.True(t, errors.Is(svc.Delete(ctx, viewer(bannedOwner), c.ID), apperr.ErrBanned), "被封禁的博主也不能删别人的")
	stillThere, err := st.GetComment(ctx, c.ID)
	require.NoError(t, err)
	assert.False(t, stillThere.Deleted(), "被拒绝的删除不应生效")
}

func TestReact(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	alice := mkUser(t, st, 1)
	bob := mkUser(t, st, 2)

	// 页面还不存在 → 顺手建
	rv, err := svc.React(ctx, viewer(alice), comment.ReactParams{TargetType: "page", Key: "/new/", Title: "New", Emoji: "heart"}, true)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"heart": 1}, rv.Reactions)
	assert.Equal(t, []string{"heart"}, rv.ViewerReactions)
	page, err := st.GetPageByKey(ctx, "/new")
	require.NoError(t, err)
	assert.Equal(t, "New", page.Title)

	rv, err = svc.React(ctx, viewer(bob), comment.ReactParams{TargetType: "page", Key: "/new", Emoji: "heart"}, true)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"heart": 2}, rv.Reactions)
	assert.Equal(t, []string{"heart"}, rv.ViewerReactions)

	rv, err = svc.React(ctx, viewer(alice), comment.ReactParams{TargetType: "page", Key: "/new", Emoji: "heart"}, false)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"heart": 1}, rv.Reactions)
	assert.Equal(t, []string{}, rv.ViewerReactions)
	rv, err = svc.React(ctx, viewer(alice), comment.ReactParams{TargetType: "page", Key: "/new", Emoji: "heart"}, false)
	require.NoError(t, err, "重复移除幂等")
	assert.Equal(t, map[string]int{"heart": 1}, rv.Reactions)

	// 评论级
	c, err := svc.Create(ctx, viewer(alice), comment.CreateParams{Key: "/new", BodyMD: "x"})
	require.NoError(t, err)
	rv, err = svc.React(ctx, viewer(bob), comment.ReactParams{TargetType: "comment", TargetID: c.ID, Emoji: "+1"}, true)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"+1": 1}, rv.Reactions)

	// 错误
	var v *apperr.Validation
	_, err = svc.React(ctx, viewer(bob), comment.ReactParams{TargetType: "comment", TargetID: c.ID, Emoji: "thumbsup"}, true)
	assert.True(t, errors.As(err, &v))
	_, err = svc.React(ctx, viewer(bob), comment.ReactParams{TargetType: "star", TargetID: c.ID, Emoji: "+1"}, true)
	assert.True(t, errors.As(err, &v))
	_, err = svc.React(ctx, viewer(bob), comment.ReactParams{TargetType: "comment", TargetID: 9999, Emoji: "+1"}, true)
	assert.True(t, errors.Is(err, apperr.ErrNotFound))
	require.NoError(t, st.SoftDeleteComment(ctx, c.ID))
	_, err = svc.React(ctx, viewer(bob), comment.ReactParams{TargetType: "comment", TargetID: c.ID, Emoji: "+1"}, true)
	assert.True(t, errors.Is(err, apperr.ErrNotFound), "已删除评论不能点")
	_, err = svc.React(ctx, &auth.Viewer{}, comment.ReactParams{TargetType: "page", Key: "/new", Emoji: "+1"}, true)
	assert.True(t, errors.Is(err, apperr.ErrUnauthorized))
	banned, err := st.BanUser(ctx, bob.ID, "")
	require.NoError(t, err)
	_, err = svc.React(ctx, viewer(banned), comment.ReactParams{TargetType: "page", Key: "/new", Emoji: "+1"}, true)
	assert.True(t, errors.Is(err, apperr.ErrBanned))
}
