package maintenance

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/markdown"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestRerender_ConstantsAndBatchBounds(t *testing.T) {
	assert.Equal(t, 500, DefaultRerenderBatch)
	assert.Equal(t, 10_000, MaxRerenderBatch)

	for _, batch := range []int{1, MaxRerenderBatch} {
		t.Run("accepts_"+strconv.Itoa(batch), func(t *testing.T) {
			st := storetest.Open(t)

			result, err := Rerender(context.Background(), st, RerenderOptions{Batch: batch})
			require.NoError(t, err)
			assert.Equal(t, RerenderResult{}, result)
		})
	}

	for _, batch := range []int{0, -1, MaxRerenderBatch + 1} {
		t.Run("rejects_"+strconv.Itoa(batch), func(t *testing.T) {
			result, err := Rerender(context.Background(), nil, RerenderOptions{Batch: batch})
			require.EqualError(t, err, "rerender batch 必须在 1 到 10000 之间")
			assert.Equal(t, RerenderResult{}, result)
		})
	}
}

func TestRerender_NilStoreReturnsSafeError(t *testing.T) {
	result, err := Rerender(context.Background(), nil, RerenderOptions{Batch: DefaultRerenderBatch})

	require.EqualError(t, err, "rerender Store 不能为空")
	assert.Equal(t, RerenderResult{}, result)
}

func TestRerender_NilReporterIsNoop(t *testing.T) {
	st := storetest.Open(t)
	comment := insertRerenderComment(t, st, "**new**", "stale", nil)

	result, err := Rerender(context.Background(), st, RerenderOptions{
		Batch:    DefaultRerenderBatch,
		Reporter: nil,
	})

	require.NoError(t, err)
	assert.Equal(t, RerenderResult{Processed: 1, Updated: 1}, result)
	stored, err := st.GetComment(context.Background(), comment.ID)
	require.NoError(t, err)
	assert.Equal(t, "<p><strong>new</strong></p>\n", stored.BodyHTML)
}

func TestRerender_BatchProgressIncludesDeletedAndIsIdempotent(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	editedAt := time.Date(2024, 2, 3, 4, 5, 6, 0, time.UTC)
	comments := []*store.Comment{
		insertRerenderComment(t, st, "**b**", "<p>stale-1</p>", nil),
		insertRerenderComment(t, st, "**b**", "<p>stale-2</p>", &editedAt),
		insertRerenderComment(t, st, "**b**", "<p>stale-3</p>", nil),
	}
	require.NoError(t, st.SoftDeleteComment(ctx, comments[1].ID))
	reporter := &recordingRerenderReporter{}

	result, err := Rerender(ctx, st, RerenderOptions{Batch: 2, Reporter: reporter})

	require.NoError(t, err)
	assert.Equal(t, RerenderResult{Processed: 3, Updated: 3}, result)
	assert.Equal(t, []RerenderProgress{
		{Processed: 2, Updated: 2},
		{Processed: 3, Updated: 3},
	}, reporter.progress)
	for i, comment := range comments {
		stored, getErr := st.GetComment(ctx, comment.ID)
		require.NoError(t, getErr)
		assert.Equal(t, "<p><strong>b</strong></p>\n", stored.BodyHTML)
		if i == 1 {
			assert.True(t, stored.Deleted(), "软删除评论也应被重渲染")
			require.NotNil(t, stored.EditedAt)
			assert.True(t, stored.EditedAt.Equal(editedAt), "重渲染不得改动 edited_at")
		} else {
			assert.Nil(t, stored.EditedAt)
		}
	}

	reporter.progress = nil
	result, err = Rerender(ctx, st, RerenderOptions{Batch: 2, Reporter: reporter})
	require.NoError(t, err)
	assert.Equal(t, RerenderResult{Processed: 3, Updated: 0}, result)
	assert.Equal(t, []RerenderProgress{
		{Processed: 2, Updated: 0},
		{Processed: 3, Updated: 0},
	}, reporter.progress)
}

func TestRerender_EmptyDatabaseDoesNotReportProgress(t *testing.T) {
	st := storetest.Open(t)
	reporter := &recordingRerenderReporter{}

	result, err := Rerender(context.Background(), st, RerenderOptions{
		Batch:    DefaultRerenderBatch,
		Reporter: reporter,
	})

	require.NoError(t, err)
	assert.Equal(t, RerenderResult{}, result)
	assert.Empty(t, reporter.progress)
}

func TestRerender_PreCanceledContextDoesNotChangeData(t *testing.T) {
	st := storetest.Open(t)
	comment := insertRerenderComment(t, st, "**private pre-cancel body**", "stale", nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	result, err := Rerender(ctx, st, RerenderOptions{Batch: DefaultRerenderBatch})

	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
	assert.NotContains(t, err.Error(), comment.BodyMD)
	assert.Equal(t, RerenderResult{}, result)
	stored, getErr := st.GetComment(context.Background(), comment.ID)
	require.NoError(t, getErr)
	assert.Equal(t, "stale", stored.BodyHTML)
}

func TestRerender_ContextCancellationDuringProcessingRollsBack(t *testing.T) {
	st := storetest.Open(t)
	first := insertRerenderComment(t, st, "**first**", "stale-first", nil)
	second := insertRerenderComment(t, st, "**second**", "stale-second", nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reporter := reporterFunc(func(context.Context, RerenderProgress) error {
		cancel()
		return nil
	})

	result, err := Rerender(ctx, st, RerenderOptions{Batch: 1, Reporter: reporter})

	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, RerenderResult{}, result)
	for id, want := range map[int64]string{first.ID: "stale-first", second.ID: "stale-second"} {
		stored, getErr := st.GetComment(context.Background(), id)
		require.NoError(t, getErr)
		assert.Equal(t, want, stored.BodyHTML)
	}
}

func TestRerender_RenderFailureIdentifiesCommentWithoutBodyAndRollsBack(t *testing.T) {
	st := storetest.Open(t)
	first := insertRerenderComment(t, st, "**first**", "stale-first", nil)
	const privateBody = "private render-failure body"
	failed := insertRerenderComment(t, st, privateBody, "stale-failed", nil)
	renderer := func(src string) (string, error) {
		if src == privateBody {
			return "", errors.New("sentinel render failure")
		}
		return markdown.Render(src)
	}

	result, err := rerenderWithRenderer(context.Background(), st, RerenderOptions{Batch: 2}, renderer)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "渲染评论 "+strconv.FormatInt(failed.ID, 10))
	assert.Contains(t, err.Error(), "sentinel render failure")
	assert.NotContains(t, err.Error(), privateBody)
	assert.Equal(t, RerenderResult{}, result)
	for id, want := range map[int64]string{first.ID: "stale-first", failed.ID: "stale-failed"} {
		stored, getErr := st.GetComment(context.Background(), id)
		require.NoError(t, getErr)
		assert.Equal(t, want, stored.BodyHTML)
	}
}

func TestRerender_CancellationAfterRenderIdentifiesCommentWithoutBodyAndRollsBack(t *testing.T) {
	st := storetest.Open(t)
	first := insertRerenderComment(t, st, "**first**", "stale-first", nil)
	const privateBody = "private post-render cancellation body"
	canceled := insertRerenderComment(t, st, privateBody, "stale-canceled", nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	renderer := func(src string) (string, error) {
		html, err := markdown.Render(src)
		if src == privateBody {
			cancel()
		}
		return html, err
	}

	result, err := rerenderWithRenderer(ctx, st, RerenderOptions{Batch: 2}, renderer)

	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, err.Error(), "重渲染评论 "+strconv.FormatInt(canceled.ID, 10))
	assert.NotContains(t, err.Error(), privateBody)
	assert.Equal(t, RerenderResult{}, result)
	for id, want := range map[int64]string{first.ID: "stale-first", canceled.ID: "stale-canceled"} {
		stored, getErr := st.GetComment(context.Background(), id)
		require.NoError(t, getErr)
		assert.Equal(t, want, stored.BodyHTML)
	}
}

func TestRerender_DatabaseFailureIdentifiesCommentWithoutBodyAndRollsBack(t *testing.T) {
	st := storetest.Open(t)
	first := insertRerenderComment(t, st, "**first**", "stale-first", nil)
	const privateBody = "private database-failure body"
	failed := insertRerenderComment(t, st, privateBody, "stale-failed", nil)
	installRerenderUpdateFailure(t, failed.ID)

	result, err := Rerender(context.Background(), st, RerenderOptions{Batch: 2})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "更新评论 "+strconv.FormatInt(failed.ID, 10))
	assert.Contains(t, err.Error(), "sentinel database failure")
	assert.NotContains(t, err.Error(), privateBody)
	assert.Equal(t, RerenderResult{}, result)
	for id, want := range map[int64]string{first.ID: "stale-first", failed.ID: "stale-failed"} {
		stored, getErr := st.GetComment(context.Background(), id)
		require.NoError(t, getErr)
		assert.Equal(t, want, stored.BodyHTML)
	}
}

func TestRerender_ReporterRunsInsideTransactionAndFailureRollsBack(t *testing.T) {
	observer := storetest.Open(t)
	comment := insertRerenderComment(t, observer, "**private reporter body**", "stale", nil)
	const applicationName = "maintenance_rerender_reporter_tx"
	runner, err := store.New(context.Background(), databaseURLWithApplicationName(t, os.Getenv("TEST_DATABASE_URL"), applicationName))
	require.NoError(t, err)
	t.Cleanup(runner.Close)
	sentinel := errors.New("sentinel reporter failure")
	contextMarker := new(int)
	callerCtx := context.WithValue(context.Background(), rerenderContextKey{}, contextMarker)
	reporter := reporterFunc(func(ctx context.Context, progress RerenderProgress) error {
		assert.Same(t, contextMarker, ctx.Value(rerenderContextKey{}), "reporter 必须收到调用方 context")
		assert.Equal(t, RerenderProgress{Processed: 1, Updated: 1}, progress)
		assert.True(t, hasTableLock(t, observer, applicationName, "ShareRowExclusiveLock", true))
		stored, getErr := observer.GetComment(ctx, comment.ID)
		require.NoError(t, getErr)
		assert.Equal(t, "stale", stored.BodyHTML, "事务外不得看见尚未提交的更新")
		return sentinel
	})

	result, err := Rerender(callerCtx, runner, RerenderOptions{Batch: 1, Reporter: reporter})

	require.Error(t, err)
	assert.ErrorIs(t, err, sentinel)
	assert.Contains(t, err.Error(), "写 rerender 进度")
	assert.NotContains(t, err.Error(), comment.BodyMD)
	assert.Equal(t, RerenderResult{}, result)
	stored, getErr := observer.GetComment(context.Background(), comment.ID)
	require.NoError(t, getErr)
	assert.Equal(t, "stale", stored.BodyHTML)
}

func TestRerender_CommitFailureIsPropagatedAndRollsBack(t *testing.T) {
	st := storetest.Open(t)
	comment := insertRerenderComment(t, st, "**private commit body**", "stale", nil)
	installRerenderCommitFailure(t)

	result, err := Rerender(context.Background(), st, RerenderOptions{Batch: 1})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "sentinel commit failure")
	assert.NotContains(t, err.Error(), comment.BodyMD)
	assert.Equal(t, RerenderResult{}, result)
	stored, getErr := st.GetComment(context.Background(), comment.ID)
	require.NoError(t, getErr)
	assert.Equal(t, "stale", stored.BodyHTML)
}

func TestRerender_WaitsForEarlierUncommittedInsertAndIncludesIt(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	user, page := insertRerenderParentRecords(t, st)

	type insertResult struct {
		id  int64
		err error
	}
	inserted := make(chan insertResult, 1)
	commitInsert := make(chan struct{})
	var releaseOnce sync.Once
	releaseInsert := func() { releaseOnce.Do(func() { close(commitInsert) }) }
	t.Cleanup(releaseInsert)
	insertDone := make(chan error, 1)
	go func() {
		insertDone <- st.Tx(ctx, func(tx *store.Store) error {
			comment, err := tx.InsertComment(ctx, store.InsertCommentParams{
				PageID: page.ID, UserID: user.ID, BodyMD: "**late**", BodyHTML: "stale",
			})
			if err != nil {
				inserted <- insertResult{err: err}
				return err
			}
			inserted <- insertResult{id: comment.ID}
			<-commitInsert
			return nil
		})
	}()
	insertResultValue := <-inserted
	require.NoError(t, insertResultValue.err)

	const rerenderApp = "maintenance_rerender_earlier_insert"
	runner, err := store.New(ctx, databaseURLWithApplicationName(t, os.Getenv("TEST_DATABASE_URL"), rerenderApp))
	require.NoError(t, err)
	t.Cleanup(runner.Close)
	runDone := make(chan error, 1)
	go func() {
		_, runErr := Rerender(ctx, runner, RerenderOptions{Batch: DefaultRerenderBatch})
		runDone <- runErr
	}()
	waitForTableLock(t, st, rerenderApp, "ShareRowExclusiveLock", false)

	releaseInsert()
	require.NoError(t, <-insertDone)
	require.NoError(t, <-runDone)
	comment, err := st.GetComment(ctx, insertResultValue.id)
	require.NoError(t, err)
	assert.Equal(t, "<p><strong>late</strong></p>\n", comment.BodyHTML)
}

func TestRerender_BlocksConcurrentCommentWritersAndRerenderUntilCommit(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	user, page := insertRerenderParentRecords(t, st)
	comment, err := st.InsertComment(ctx, store.InsertCommentParams{
		PageID: page.ID, UserID: user.ID, BodyMD: "**old**", BodyHTML: "stale",
	})
	require.NoError(t, err)

	blocking := newBlockingRerenderReporter()
	t.Cleanup(blocking.Release)
	const firstRerenderApp = "maintenance_rerender_hold"
	firstRunner, err := store.New(ctx, databaseURLWithApplicationName(t, os.Getenv("TEST_DATABASE_URL"), firstRerenderApp))
	require.NoError(t, err)
	t.Cleanup(firstRunner.Close)
	firstDone := make(chan error, 1)
	go func() {
		_, runErr := Rerender(ctx, firstRunner, RerenderOptions{Batch: 1, Reporter: blocking})
		firstDone <- runErr
	}()
	waitForSignal(t, blocking.entered, "rerender reporter")

	const secondRerenderApp = "maintenance_rerender_wait"
	secondRunner, err := store.New(ctx, databaseURLWithApplicationName(t, os.Getenv("TEST_DATABASE_URL"), secondRerenderApp))
	require.NoError(t, err)
	t.Cleanup(secondRunner.Close)
	secondDone := make(chan error, 1)
	go func() {
		_, runErr := Rerender(ctx, secondRunner, RerenderOptions{Batch: 1})
		secondDone <- runErr
	}()

	const updateApp = "maintenance_update_wait"
	updateStore, err := store.New(ctx, databaseURLWithApplicationName(t, os.Getenv("TEST_DATABASE_URL"), updateApp))
	require.NoError(t, err)
	t.Cleanup(updateStore.Close)
	newHTML, err := markdown.Render("**new**")
	require.NoError(t, err)
	updateDone := make(chan error, 1)
	go func() {
		_, updateErr := updateStore.UpdateCommentBody(ctx, comment.ID, "**new**", newHTML)
		updateDone <- updateErr
	}()

	const insertApp = "maintenance_insert_wait"
	insertStore, err := store.New(ctx, databaseURLWithApplicationName(t, os.Getenv("TEST_DATABASE_URL"), insertApp))
	require.NoError(t, err)
	t.Cleanup(insertStore.Close)
	t.Cleanup(blocking.Release)
	type createdResult struct {
		comment *store.Comment
		err     error
	}
	insertDone := make(chan createdResult, 1)
	go func() {
		created, insertErr := insertStore.InsertComment(ctx, store.InsertCommentParams{
			PageID: page.ID, UserID: user.ID, BodyMD: "**inserted**", BodyHTML: "<p><strong>inserted</strong></p>\n",
		})
		insertDone <- createdResult{comment: created, err: insertErr}
	}()

	waitForTableLock(t, st, secondRerenderApp, "ShareRowExclusiveLock", false)
	waitForTableLock(t, st, updateApp, "RowExclusiveLock", false)
	waitForTableLock(t, st, insertApp, "RowExclusiveLock", false)
	blocking.Release()
	require.NoError(t, <-firstDone)
	require.NoError(t, <-secondDone)
	require.NoError(t, <-updateDone)
	created := <-insertDone
	require.NoError(t, created.err)
	require.NotNil(t, created.comment)

	stored, err := st.GetComment(ctx, comment.ID)
	require.NoError(t, err)
	assert.Equal(t, "**new**", stored.BodyMD)
	assert.Equal(t, newHTML, stored.BodyHTML)
	inserted, err := st.GetComment(ctx, created.comment.ID)
	require.NoError(t, err)
	assert.Equal(t, "<p><strong>inserted</strong></p>\n", inserted.BodyHTML)
}

func insertRerenderParentRecords(t *testing.T, st *store.Store) (*store.User, *store.Page) {
	t.Helper()
	ctx := context.Background()
	user, err := st.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: 1, Login: "u", AvatarURL: "a"})
	require.NoError(t, err)
	page, err := st.UpsertPage(ctx, "/p", "")
	require.NoError(t, err)
	return user, page
}

func insertRerenderComment(t *testing.T, st *store.Store, bodyMD, bodyHTML string, editedAt *time.Time) *store.Comment {
	t.Helper()
	user, page := insertRerenderParentRecords(t, st)
	comment, err := st.InsertComment(context.Background(), store.InsertCommentParams{
		PageID: page.ID, UserID: user.ID, BodyMD: bodyMD, BodyHTML: bodyHTML, EditedAt: editedAt,
	})
	require.NoError(t, err)
	return comment
}

type recordingRerenderReporter struct {
	progress []RerenderProgress
}

func (r *recordingRerenderReporter) ReportRerender(_ context.Context, progress RerenderProgress) error {
	r.progress = append(r.progress, progress)
	return nil
}

type reporterFunc func(context.Context, RerenderProgress) error

type rerenderContextKey struct{}

func (f reporterFunc) ReportRerender(ctx context.Context, progress RerenderProgress) error {
	return f(ctx, progress)
}

func installRerenderUpdateFailure(t *testing.T, failedID int64) {
	t.Helper()
	admin := openRerenderTestConnection(t)
	_, err := admin.Exec(context.Background(), fmt.Sprintf(`
		DROP TRIGGER IF EXISTS test_rerender_fail_update_trigger ON comments;
		DROP FUNCTION IF EXISTS test_rerender_fail_update();
		CREATE OR REPLACE FUNCTION test_rerender_fail_update() RETURNS trigger LANGUAGE plpgsql AS $fn$
		BEGIN
			IF NEW.id = %d THEN
				RAISE EXCEPTION 'sentinel database failure';
			END IF;
			RETURN NEW;
		END
		$fn$;
		CREATE TRIGGER test_rerender_fail_update_trigger
		BEFORE UPDATE OF body_html ON comments
		FOR EACH ROW EXECUTE FUNCTION test_rerender_fail_update();`, failedID))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, cleanupErr := admin.Exec(context.Background(), `
			DROP TRIGGER IF EXISTS test_rerender_fail_update_trigger ON comments;
			DROP FUNCTION IF EXISTS test_rerender_fail_update();`)
		assert.NoError(t, cleanupErr)
	})
}

func installRerenderCommitFailure(t *testing.T) {
	t.Helper()
	admin := openRerenderTestConnection(t)
	_, err := admin.Exec(context.Background(), `
		DROP TRIGGER IF EXISTS test_rerender_fail_commit_trigger ON comments;
		DROP FUNCTION IF EXISTS test_rerender_fail_commit();
		CREATE OR REPLACE FUNCTION test_rerender_fail_commit() RETURNS trigger LANGUAGE plpgsql AS $fn$
		BEGIN
			RAISE EXCEPTION 'sentinel commit failure';
		END
		$fn$;
		CREATE CONSTRAINT TRIGGER test_rerender_fail_commit_trigger
		AFTER UPDATE OF body_html ON comments
		DEFERRABLE INITIALLY DEFERRED
		FOR EACH ROW EXECUTE FUNCTION test_rerender_fail_commit();`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, cleanupErr := admin.Exec(context.Background(), `
			DROP TRIGGER IF EXISTS test_rerender_fail_commit_trigger ON comments;
			DROP FUNCTION IF EXISTS test_rerender_fail_commit();`)
		assert.NoError(t, cleanupErr)
	})
}

func openRerenderTestConnection(t *testing.T) *pgx.Conn {
	t.Helper()
	admin, err := pgx.Connect(context.Background(), os.Getenv("TEST_DATABASE_URL"))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	return admin
}

func databaseURLWithApplicationName(t *testing.T, databaseURL, applicationName string) string {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	require.NoError(t, err)
	query := parsed.Query()
	query.Set("application_name", applicationName)
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func hasTableLock(t *testing.T, observer *store.Store, applicationName, mode string, granted bool) bool {
	t.Helper()
	var found bool
	err := observer.QueryRow(context.Background(), `
		SELECT EXISTS (
			SELECT 1
			FROM pg_locks l
			JOIN pg_class c ON c.oid = l.relation
			JOIN pg_stat_activity a ON a.pid = l.pid
			WHERE c.relname = 'comments'
			  AND a.application_name = $1
			  AND l.mode = $2
			  AND l.granted = $3
		)`, applicationName, mode, granted).Scan(&found)
	require.NoError(t, err)
	return found
}

func waitForTableLock(t *testing.T, observer *store.Store, applicationName, mode string, granted bool) {
	t.Helper()
	require.Eventually(t, func() bool {
		return hasTableLock(t, observer, applicationName, mode, granted)
	}, 5*time.Second, 10*time.Millisecond, "%s should have granted=%t %s on comments", applicationName, granted, mode)
}

func waitForSignal(t *testing.T, signal <-chan struct{}, name string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", name)
	}
}

type blockingRerenderReporter struct {
	entered     chan struct{}
	release     chan struct{}
	enteredOnce sync.Once
	releaseOnce sync.Once
}

func newBlockingRerenderReporter() *blockingRerenderReporter {
	return &blockingRerenderReporter{entered: make(chan struct{}), release: make(chan struct{})}
}

func (r *blockingRerenderReporter) ReportRerender(context.Context, RerenderProgress) error {
	r.enteredOnce.Do(func() {
		close(r.entered)
		<-r.release
	})
	return nil
}

func (r *blockingRerenderReporter) Release() {
	r.releaseOnce.Do(func() { close(r.release) })
}
