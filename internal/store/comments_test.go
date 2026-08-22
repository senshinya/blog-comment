package store_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/notify"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func insert(t *testing.T, s *store.Store, p store.InsertCommentParams) *store.Comment {
	t.Helper()
	if p.BodyMD == "" {
		p.BodyMD, p.BodyHTML = "hi", "<p>hi</p>"
	}
	c, err := s.InsertComment(context.Background(), p)
	require.NoError(t, err)
	return c
}

func openCommentTestStore(t *testing.T, ctx context.Context, application string) *store.Store {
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

func waitForCommentTestLock(t *testing.T, ctx context.Context, observer *store.Store, application string) {
	t.Helper()
	require.Eventually(t, func() bool {
		var waiting bool
		err := observer.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity
			WHERE application_name = $1 AND state = 'active' AND wait_event_type = 'Lock'
		)`, application).Scan(&waiting)
		return err == nil && waiting
	}, 2*time.Second, 10*time.Millisecond, "%s did not enter a database lock wait", application)
}

func TestComment_InsertGetUpdateDelete(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 1)
	pg := mkPage(t, s, "/p")

	root := insert(t, s, store.InsertCommentParams{PageID: pg.ID, UserID: u.ID, Depth: 0, BodyMD: "root", BodyHTML: "<p>root</p>"})
	assert.Nil(t, root.ParentID)
	assert.False(t, root.Deleted())

	child := insert(t, s, store.InsertCommentParams{PageID: pg.ID, ParentID: &root.ID, UserID: u.ID, Depth: 1})
	require.NotNil(t, child.ParentID)
	assert.Equal(t, root.ID, *child.ParentID)

	cw, err := s.GetCommentWithUser(ctx, child.ID)
	require.NoError(t, err)
	assert.Equal(t, "user1", cw.Author.Login)

	upd, err := s.UpdateCommentBody(ctx, root.ID, "new", "<p>new</p>")
	require.NoError(t, err)
	assert.Equal(t, "new", upd.BodyMD)
	assert.NotNil(t, upd.EditedAt)

	require.NoError(t, s.SoftDeleteComment(ctx, root.ID))
	got, err := s.GetComment(ctx, root.ID)
	require.NoError(t, err)
	assert.True(t, got.Deleted())
	assert.ErrorIs(t, s.SoftDeleteComment(ctx, root.ID), apperr.ErrConflict, "重复删除是状态冲突")
	_, err = s.UpdateCommentBody(ctx, root.ID, "x", "x")
	assert.True(t, errors.Is(err, apperr.ErrNotFound), "已删除不可编辑")
	require.NoError(t, s.RestoreComment(ctx, root.ID))
	got, err = s.GetComment(ctx, root.ID)
	require.NoError(t, err)
	assert.False(t, got.Deleted())
	assert.ErrorIs(t, s.RestoreComment(ctx, root.ID), apperr.ErrConflict, "重复恢复是状态冲突")

	_, err = s.GetComment(ctx, 9999)
	assert.True(t, errors.Is(err, apperr.ErrNotFound))
	assert.ErrorIs(t, s.SoftDeleteComment(ctx, 9999), apperr.ErrNotFound)
	assert.ErrorIs(t, s.RestoreComment(ctx, 9999), apperr.ErrNotFound)
}

func TestRestoreCommentDoesNotReviveCancelledOutbox(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 13)
	pg := mkPage(t, s, "/restore-mail")
	comment := insert(t, s, store.InsertCommentParams{PageID: pg.ID, UserID: u.ID})
	inserted, err := s.EnqueueEmail(ctx, store.EnqueueEmailParams{
		ToEmail: "reader@example.com", Subject: "subject", BodyText: "body", BodyHTML: "<p>body</p>",
		Kind: "reply", CommentID: &comment.ID, NextAttemptAt: time.Now(),
	})
	require.NoError(t, err)
	require.True(t, inserted)
	require.NoError(t, s.SoftDeleteComment(ctx, comment.ID))
	outbox, err := s.ListOutboxByComment(ctx, comment.ID)
	require.NoError(t, err)
	require.Len(t, outbox, 1)
	assert.Equal(t, "pending", outbox[0].Status)
	require.NoError(t, s.RestoreComment(ctx, comment.ID))

	mail, err := s.GetOutboxEmail(ctx, outbox[0].ID)
	require.NoError(t, err)
	assert.Equal(t, "cancelled", mail.Status)
}

func TestRestoreCommentAfterBulkDeleteCancelsHistoricalOutbox(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 14)
	pg := mkPage(t, s, "/restore-bulk-mail")
	comment := insert(t, s, store.InsertCommentParams{PageID: pg.ID, UserID: u.ID})
	now := time.Now()
	for _, params := range []store.EnqueueEmailParams{
		{ToEmail: "pending@example.com", Subject: "pending", BodyText: "body", BodyHTML: "<p>body</p>", Kind: "reply", CommentID: &comment.ID, NextAttemptAt: now},
		{ToEmail: "dead@example.com", Subject: "dead", BodyText: "body", BodyHTML: "<p>body</p>", Kind: "owner_new_comment", CommentID: &comment.ID, NextAttemptAt: now},
	} {
		inserted, enqueueErr := s.EnqueueEmail(ctx, params)
		require.NoError(t, enqueueErr)
		require.True(t, inserted)
	}
	before, err := s.ListOutboxByComment(ctx, comment.ID)
	require.NoError(t, err)
	require.Len(t, before, 2)
	for _, email := range before {
		if email.ToEmail == "dead@example.com" {
			require.NoError(t, s.MarkEmailFailed(ctx, email.ID, "failed", now, true))
		}
	}
	require.NoError(t, s.Tx(ctx, func(tx *store.Store) error {
		_, deleteErr := tx.SoftDeleteUserComments(ctx, u.ID)
		return deleteErr
	}))

	require.NoError(t, s.RestoreComment(ctx, comment.ID))
	assert.ErrorIs(t, s.RestoreComment(ctx, comment.ID), apperr.ErrConflict)
	outbox, err := s.ListOutboxByComment(ctx, comment.ID)
	require.NoError(t, err)
	require.Len(t, outbox, 2)
	for _, email := range outbox {
		assert.Equal(t, "cancelled", email.Status, email.ToEmail)
	}
}

func TestRestoreCommentRacesWorkerWithoutDeadlockOrHistoricalSend(t *testing.T) {
	for _, first := range []string{"restore", "worker"} {
		t.Run(first+" first", func(t *testing.T) {
			base := storetest.Open(t)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			t.Cleanup(cancel)
			blocker := openCommentTestStore(t, ctx, "restore_worker_blocker_"+first)
			restoreApplication := "restore_worker_restore_" + first
			workerApplication := "restore_worker_worker_" + first
			restoreStore := openCommentTestStore(t, ctx, restoreApplication)
			workerStore := openCommentTestStore(t, ctx, workerApplication)

			user := mkUser(t, base, 100)
			page := mkPage(t, base, "/restore-worker-"+first)
			comment := insert(t, base, store.InsertCommentParams{PageID: page.ID, UserID: user.ID})
			now := time.Now()
			inserted, err := base.EnqueueEmail(ctx, store.EnqueueEmailParams{
				ToEmail: "reader@example.com", Subject: "subject", BodyText: "body", BodyHTML: "<p>body</p>",
				Kind: "reply", CommentID: &comment.ID, NextAttemptAt: now.Add(-time.Second),
			})
			require.NoError(t, err)
			require.True(t, inserted)
			require.NoError(t, base.SoftDeleteComment(ctx, comment.ID))
			outbox, err := base.ListOutboxByComment(ctx, comment.ID)
			require.NoError(t, err)
			require.Len(t, outbox, 1)

			locked := make(chan struct{})
			release := make(chan struct{})
			blockerDone := make(chan error, 1)
			go func() {
				blockerDone <- blocker.Tx(ctx, func(tx *store.Store) error {
					var id int64
					if lockErr := tx.QueryRow(ctx, `SELECT id FROM comments WHERE id = $1 FOR UPDATE`, comment.ID).Scan(&id); lockErr != nil {
						return lockErr
					}
					close(locked)
					select {
					case <-release:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				})
			}()
			select {
			case <-locked:
			case <-ctx.Done():
				t.Fatal("blocker did not acquire comment lock")
			}

			sender := &notify.MemorySender{}
			worker := notify.NewWorker(workerStore, sender, slog.New(slog.NewTextHandler(io.Discard, nil)))
			worker.Now = func() time.Time { return now }
			restoreDone := make(chan error, 1)
			type workerResult struct {
				claimed int
				err     error
			}
			workerDone := make(chan workerResult, 1)
			startRestore := func() { go func() { restoreDone <- restoreStore.RestoreComment(ctx, comment.ID) }() }
			startWorker := func() {
				go func() {
					claimed, runErr := worker.RunOnce(ctx)
					workerDone <- workerResult{claimed: claimed, err: runErr}
				}()
			}
			workerFinished := false
			if first == "restore" {
				startRestore()
				waitForCommentTestLock(t, ctx, base, restoreApplication)
				startWorker()
				select {
				case result := <-workerDone:
					require.NoError(t, result.err)
					assert.Zero(t, result.claimed, "worker must skip the outbox row locked by restore")
					workerFinished = true
				case <-ctx.Done():
					t.Fatal("worker did not skip restore-locked outbox row")
				}
			} else {
				startWorker()
				waitForCommentTestLock(t, ctx, base, workerApplication)
				startRestore()
				waitForCommentTestLock(t, ctx, base, restoreApplication)
			}

			close(release)
			require.NoError(t, <-blockerDone)
			require.NoError(t, <-restoreDone)
			if !workerFinished {
				result := <-workerDone
				require.NoError(t, result.err)
				assert.Equal(t, 1, result.claimed)
			}
			assert.Zero(t, sender.Count(), "restoring a deleted comment must never send historical mail")
			storedComment, err := base.GetComment(ctx, comment.ID)
			require.NoError(t, err)
			assert.False(t, storedComment.Deleted())
			storedEmail, err := base.GetOutboxEmail(ctx, outbox[0].ID)
			require.NoError(t, err)
			assert.Equal(t, "cancelled", storedEmail.Status)
		})
	}
}

func TestRestoreLiveCommentConflictDoesNotCancelOutbox(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 15)
	pg := mkPage(t, s, "/restore-live")
	comment := insert(t, s, store.InsertCommentParams{PageID: pg.ID, UserID: u.ID})
	inserted, err := s.EnqueueEmail(ctx, store.EnqueueEmailParams{
		ToEmail: "reader@example.com", Subject: "subject", BodyText: "body", BodyHTML: "<p>body</p>",
		Kind: "reply", CommentID: &comment.ID, NextAttemptAt: time.Now(),
	})
	require.NoError(t, err)
	require.True(t, inserted)

	assert.ErrorIs(t, s.RestoreComment(ctx, comment.ID), apperr.ErrConflict)
	outbox, err := s.ListOutboxByComment(ctx, comment.ID)
	require.NoError(t, err)
	require.Len(t, outbox, 1)
	assert.Equal(t, "pending", outbox[0].Status)
}

func TestComment_ExplicitCreatedAtAndNodeID(t *testing.T) {
	s := storetest.Open(t)
	u := mkUser(t, s, 1)
	pg := mkPage(t, s, "/p")
	at := time.Date(2023, 1, 2, 3, 4, 5, 0, time.UTC)
	c := insert(t, s, store.InsertCommentParams{PageID: pg.ID, UserID: u.ID, CreatedAt: &at, GitHubNodeID: ptr("DC_abc")})
	assert.True(t, c.CreatedAt.Equal(at))
	require.NotNil(t, c.GitHubNodeID)
	assert.Equal(t, "DC_abc", *c.GitHubNodeID)
}

func TestComment_SoftDeleteUserCommentsAndTimes(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	a := mkUser(t, s, 1)
	b := mkUser(t, s, 2)
	pg := mkPage(t, s, "/p")
	now := time.Now()
	for i := 0; i < 3; i++ {
		at := now.Add(time.Duration(-i) * time.Minute)
		insert(t, s, store.InsertCommentParams{PageID: pg.ID, UserID: a.ID, CreatedAt: &at})
	}
	insert(t, s, store.InsertCommentParams{PageID: pg.ID, UserID: b.ID})

	times, err := s.UserCommentTimesSince(ctx, a.ID, now.Add(-90*time.Second))
	require.NoError(t, err)
	require.Len(t, times, 2)
	assert.True(t, times[0].Before(times[1]), "升序")

	_, err = s.SoftDeleteUserComments(ctx, a.ID)
	require.EqualError(t, err, "SoftDeleteUserComments 必须在 Store.Tx 内调用")
	var n int64
	err = s.Tx(ctx, func(tx *store.Store) error {
		var deleteErr error
		n, deleteErr = tx.SoftDeleteUserComments(ctx, a.ID)
		return deleteErr
	})
	require.NoError(t, err)
	assert.Equal(t, int64(3), n)
	cnt, err := s.CountPageComments(ctx, pg.ID)
	require.NoError(t, err)
	assert.Equal(t, 1, cnt)

	times, err = s.UserCommentTimesSince(ctx, a.ID, now.Add(-time.Hour))
	require.NoError(t, err)
	assert.Len(t, times, 3, "限速统计包含已删除的")
}

func TestComment_BulkDeleteDoesNotDeadlockRerender(t *testing.T) {
	base := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	rerenderStore := openCommentTestStore(t, ctx, "comments_rerender_lock_upgrade")
	deleteStore := openCommentTestStore(t, ctx, "comments_bulk_delete_lock_upgrade")
	t.Cleanup(cancel)

	user := mkUser(t, base, 20)
	page := mkPage(t, base, "/bulk-delete-rerender")
	comment := insert(t, base, store.InsertCommentParams{
		PageID: page.ID, UserID: user.ID, BodyMD: "body", BodyHTML: "<p>old</p>",
	})

	rerenderLocked := make(chan struct{})
	allowRerenderUpdate := make(chan struct{})
	rerenderDone := make(chan error, 1)
	go func() {
		rerenderDone <- rerenderStore.Tx(ctx, func(tx *store.Store) error {
			if err := tx.LockCommentsForRerender(ctx); err != nil {
				return err
			}
			close(rerenderLocked)
			select {
			case <-allowRerenderUpdate:
			case <-ctx.Done():
				return ctx.Err()
			}
			return tx.UpdateCommentHTML(ctx, comment.ID, "<p>new</p>")
		})
	}()
	select {
	case <-rerenderLocked:
	case <-ctx.Done():
		t.Fatal("rerender transaction did not acquire its table lock")
	}

	deleteDone := make(chan error, 1)
	go func() {
		deleteDone <- deleteStore.Tx(ctx, func(tx *store.Store) error {
			_, err := tx.SoftDeleteUserComments(ctx, user.ID)
			return err
		})
	}()
	waitForCommentTestLock(t, ctx, base, "comments_bulk_delete_lock_upgrade")
	close(allowRerenderUpdate)

	require.NoError(t, <-rerenderDone)
	require.NoError(t, <-deleteDone)
	stored, err := base.GetComment(ctx, comment.ID)
	require.NoError(t, err)
	assert.True(t, stored.Deleted())
	assert.Equal(t, "<p>new</p>", stored.BodyHTML)
}

func TestComment_RootsPaginationAndDescendants(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 1)
	pg := mkPage(t, s, "/p")
	other := mkPage(t, s, "/other")
	base := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

	var roots []*store.Comment
	for i := 0; i < 5; i++ {
		at := base.Add(time.Duration(i) * time.Second)
		roots = append(roots, insert(t, s, store.InsertCommentParams{PageID: pg.ID, UserID: u.ID, CreatedAt: &at}))
	}
	insert(t, s, store.InsertCommentParams{PageID: other.ID, UserID: u.ID})

	// roots[0] 下挂三层
	l1 := insert(t, s, store.InsertCommentParams{PageID: pg.ID, ParentID: &roots[0].ID, UserID: u.ID, Depth: 1})
	l2 := insert(t, s, store.InsertCommentParams{PageID: pg.ID, ParentID: &l1.ID, UserID: u.ID, Depth: 2})
	l3 := insert(t, s, store.InsertCommentParams{PageID: pg.ID, ParentID: &l2.ID, UserID: u.ID, Depth: 3})
	insert(t, s, store.InsertCommentParams{PageID: pg.ID, ParentID: &roots[1].ID, UserID: u.ID, Depth: 1})

	page1, err := s.ListRootComments(ctx, pg.ID, store.CommentOrderAsc, nil, 2)
	require.NoError(t, err)
	require.Len(t, page1, 2)
	assert.Equal(t, roots[0].ID, page1[0].ID)
	assert.Equal(t, roots[1].ID, page1[1].ID)

	last := page1[len(page1)-1]
	page2, err := s.ListRootComments(ctx, pg.ID, store.CommentOrderAsc, &store.Cursor{CreatedAt: last.CreatedAt, ID: last.ID}, 10)
	require.NoError(t, err)
	require.Len(t, page2, 3)
	assert.Equal(t, roots[2].ID, page2[0].ID)

	desc, err := s.ListDescendants(ctx, []int64{roots[0].ID})
	require.NoError(t, err)
	require.Len(t, desc, 3)
	assert.Equal(t, []int64{l1.ID, l2.ID, l3.ID}, []int64{desc[0].ID, desc[1].ID, desc[2].ID})
	assert.Equal(t, "user1", desc[0].Author.Login)

	desc, err = s.ListDescendants(ctx, nil)
	require.NoError(t, err)
	assert.Empty(t, desc)

	total, err := s.CountPageComments(ctx, pg.ID)
	require.NoError(t, err)
	assert.Equal(t, 9, total)

	counts, err := s.CountCommentsByPageKeys(ctx, []string{"/p", "/other", "/none"})
	require.NoError(t, err)
	assert.Equal(t, 9, counts["/p"])
	assert.Equal(t, 1, counts["/other"])
	_, ok := counts["/none"]
	assert.False(t, ok)
}

func TestComment_RootsSupportStableDescendingOrder(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 7101)
	pg := mkPage(t, s, "/ordered-roots")
	base := time.Date(2026, 8, 22, 10, 0, 0, 0, time.UTC)
	var roots []*store.Comment
	for i := range 4 {
		at := base.Add(time.Duration(i) * time.Second)
		roots = append(roots, insert(t, s, store.InsertCommentParams{
			PageID: pg.ID, UserID: u.ID, CreatedAt: &at,
		}))
	}

	page1, err := s.ListRootComments(ctx, pg.ID, store.CommentOrderDesc, nil, 2)
	require.NoError(t, err)
	require.Len(t, page1, 2)
	assert.Equal(t, []int64{roots[3].ID, roots[2].ID}, []int64{page1[0].ID, page1[1].ID})

	last := page1[1]
	page2, err := s.ListRootComments(ctx, pg.ID, store.CommentOrderDesc, &store.Cursor{CreatedAt: last.CreatedAt, ID: last.ID}, 2)
	require.NoError(t, err)
	require.Len(t, page2, 2)
	assert.Equal(t, []int64{roots[1].ID, roots[0].ID}, []int64{page2[0].ID, page2[1].ID})
}

func TestRecentComments_StableDescendingLiveProjection(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	user := mkUser(t, s, 8201)
	page := mkPage(t, s, "/recent")
	base := time.Date(2026, 8, 22, 8, 0, 0, 0, time.UTC)
	rows := make([]*store.Comment, 0, 4)
	for i := range 4 {
		at := base.Add(time.Duration(i) * time.Second)
		rows = append(rows, insert(t, s, store.InsertCommentParams{
			PageID: page.ID, UserID: user.ID, BodyMD: "private markdown", BodyHTML: "<p>safe</p>", CreatedAt: &at,
		}))
	}
	require.NoError(t, s.SoftDeleteComment(ctx, rows[2].ID))

	first, err := s.ListRecentComments(ctx, nil, 2)
	require.NoError(t, err)
	require.Len(t, first, 2)
	assert.Equal(t, []int64{rows[3].ID, rows[1].ID}, []int64{first[0].ID, first[1].ID})
	assert.Equal(t, "/recent", first[0].PageKey)
	assert.Equal(t, user.Login, first[0].AuthorLogin)
	assert.Equal(t, "<p>safe</p>", first[0].BodyHTML)

	after := &store.Cursor{CreatedAt: first[1].CreatedAt, ID: first[1].ID}
	second, err := s.ListRecentComments(ctx, after, 2)
	require.NoError(t, err)
	require.Len(t, second, 1)
	assert.Equal(t, rows[0].ID, second[0].ID)
}
