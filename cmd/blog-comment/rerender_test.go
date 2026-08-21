package main

import (
	"bytes"
	"context"
	"io"
	"net/url"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/markdown"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestRerender_UpdatesAllCommentsInBatchesAndIsIdempotent(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	u, err := st.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: 1, Login: "u", AvatarURL: "a"})
	require.NoError(t, err)
	page, err := st.UpsertPage(ctx, "/p", "")
	require.NoError(t, err)

	editedAt := time.Date(2024, 2, 3, 4, 5, 6, 0, time.UTC)
	comments := []store.InsertCommentParams{
		{PageID: page.ID, UserID: u.ID, BodyMD: "**b**", BodyHTML: "<p>stale-1</p>"},
		{PageID: page.ID, UserID: u.ID, BodyMD: "**b**", BodyHTML: "<p>stale-2</p>", EditedAt: &editedAt},
		{PageID: page.ID, UserID: u.ID, BodyMD: "**b**", BodyHTML: "<p>stale-3</p>"},
	}
	ids := make([]int64, 0, len(comments))
	for _, params := range comments {
		comment, err := st.InsertComment(ctx, params)
		require.NoError(t, err)
		ids = append(ids, comment.ID)
	}
	require.NoError(t, st.SoftDeleteComment(ctx, ids[1]))

	t.Setenv("DATABASE_URL", os.Getenv("TEST_DATABASE_URL"))
	var out bytes.Buffer
	require.NoError(t, run(ctx, []string{"rerender", "--batch", "2"}, &out))
	assert.Contains(t, out.String(), "已处理 2 条")
	assert.Contains(t, out.String(), "已处理 3 条")
	assert.Contains(t, out.String(), "rerender 完成：共 3 条，更新 3 条")

	for i, id := range ids {
		comment, err := st.GetComment(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, "<p><strong>b</strong></p>\n", comment.BodyHTML)
		if i == 1 {
			assert.True(t, comment.Deleted(), "软删除评论也应被重渲染")
			require.NotNil(t, comment.EditedAt)
			assert.True(t, comment.EditedAt.Equal(editedAt), "重渲染不得改动 edited_at")
		} else {
			assert.Nil(t, comment.EditedAt)
		}
	}

	out.Reset()
	require.NoError(t, run(ctx, []string{"rerender"}, &out))
	assert.Contains(t, out.String(), "rerender 完成：共 3 条，更新 0 条")
}

func TestRerender_EmptyDatabaseAndNilStdout(t *testing.T) {
	storetest.Open(t)
	t.Setenv("DATABASE_URL", os.Getenv("TEST_DATABASE_URL"))

	require.NoError(t, run(context.Background(), []string{"rerender"}, nil))

	var out bytes.Buffer
	require.NoError(t, run(context.Background(), []string{"rerender"}, &out))
	assert.Equal(t, "rerender 完成：共 0 条，更新 0 条\n", out.String())
}

func TestRerender_ValidatesFlagsBeforeDatabase(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	for _, batch := range []string{"0", "-1", strconv.Itoa(maxRerenderBatch + 1)} {
		err := run(context.Background(), []string{"rerender", "--batch", batch}, io.Discard)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--batch")
		assert.NotContains(t, err.Error(), "DATABASE_URL")
	}
	err := run(context.Background(), []string{"rerender", "--batch", strconv.Itoa(maxRerenderBatch)}, io.Discard)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "DATABASE_URL")
	assert.NotContains(t, err.Error(), "--batch")

	err = run(context.Background(), []string{"rerender", "--batch", "nope"}, io.Discard)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid value")

	err = run(context.Background(), []string{"rerender", "extra"}, io.Discard)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "多余参数")
}

func TestRerender_RejectsWhitespaceDatabaseURL(t *testing.T) {
	t.Setenv("DATABASE_URL", " \t \n")

	err := run(context.Background(), []string{"rerender"}, io.Discard)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "DATABASE_URL 未设置")
}

func TestRerender_DatabaseErrorDoesNotLeakConfiguration(t *testing.T) {
	const secret = "rerender-database-secret"
	t.Setenv("DATABASE_URL", "postgres://db.example.invalid/blog?connect_timeout="+secret)

	err := run(context.Background(), []string{"rerender"}, io.Discard)
	require.Error(t, err)
	assert.Equal(t, "连接数据库失败（检查 DATABASE_URL 与数据库状态）", err.Error())
	assert.NotContains(t, err.Error(), secret)
	assert.NotContains(t, err.Error(), "db.example.invalid")
	assert.NotContains(t, err.Error(), "connect_timeout")
}

func TestRerender_DatabaseContextCancellationIsPreservedWithoutConfig(t *testing.T) {
	const secret = "rerender-database-password"
	t.Setenv("DATABASE_URL", "postgres://user:"+secret+"@127.0.0.1:1/blog?sslmode=disable&application_name=private-app")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := run(ctx, []string{"rerender"}, io.Discard)
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
	assert.NotContains(t, err.Error(), secret)
	assert.NotContains(t, err.Error(), "private-app")
	assert.NotContains(t, err.Error(), "127.0.0.1")
}

func TestRerenderComment_CancellationIdentifiesCommentWithoutBody(t *testing.T) {
	st := storetest.Open(t)
	setupCtx := context.Background()
	u, err := st.UpsertUserFromOAuth(setupCtx, store.UpsertUserParams{GitHubID: 1, Login: "u", AvatarURL: "a"})
	require.NoError(t, err)
	page, err := st.UpsertPage(setupCtx, "/p", "")
	require.NoError(t, err)
	const privateBody = "private body must not appear in errors"
	comment, err := st.InsertComment(setupCtx, store.InsertCommentParams{
		PageID: page.ID, UserID: u.ID, BodyMD: privateBody, BodyHTML: "stale",
	})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	changed, err := rerenderComment(ctx, st, *comment)
	require.Error(t, err)
	assert.False(t, changed)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, err.Error(), strconv.FormatInt(comment.ID, 10))
	assert.NotContains(t, err.Error(), privateBody)
}

func TestRerender_DoesNotTrimNonblankDatabaseURL(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL 未设置")
	}
	t.Setenv("DATABASE_URL", " "+databaseURL)

	err := run(context.Background(), []string{"rerender"}, io.Discard)
	require.Error(t, err)
	assert.Equal(t, "连接数据库失败（检查 DATABASE_URL 与数据库状态）", err.Error())
}

func TestRerender_PropagatesProgressAndFinalWriterErrors(t *testing.T) {
	t.Run("progress", func(t *testing.T) {
		st := storetest.Open(t)
		ctx := context.Background()
		u, err := st.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: 1, Login: "u", AvatarURL: "a"})
		require.NoError(t, err)
		page, err := st.UpsertPage(ctx, "/p", "")
		require.NoError(t, err)
		comment, err := st.InsertComment(ctx, store.InsertCommentParams{
			PageID: page.ID, UserID: u.ID, BodyMD: "**b**", BodyHTML: "stale",
		})
		require.NoError(t, err)
		t.Setenv("DATABASE_URL", os.Getenv("TEST_DATABASE_URL"))

		err = run(ctx, []string{"rerender"}, &failOnWrite{failAt: 1})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "写 rerender 进度")
		stored, getErr := st.GetComment(ctx, comment.ID)
		require.NoError(t, getErr)
		assert.Equal(t, "stale", stored.BodyHTML, "进度输出失败必须回滚整次 rerender")
	})

	t.Run("final", func(t *testing.T) {
		st := storetest.Open(t)
		ctx := context.Background()
		u, err := st.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: 1, Login: "u", AvatarURL: "a"})
		require.NoError(t, err)
		page, err := st.UpsertPage(ctx, "/p", "")
		require.NoError(t, err)
		comment, err := st.InsertComment(ctx, store.InsertCommentParams{
			PageID: page.ID, UserID: u.ID, BodyMD: "**b**", BodyHTML: "stale",
		})
		require.NoError(t, err)
		t.Setenv("DATABASE_URL", os.Getenv("TEST_DATABASE_URL"))

		err = run(ctx, []string{"rerender"}, &failOnWrite{failAt: 2})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "写 rerender 汇总")
		assert.Contains(t, err.Error(), "已提交")
		stored, getErr := st.GetComment(ctx, comment.ID)
		require.NoError(t, getErr)
		assert.Equal(t, "<p><strong>b</strong></p>\n", stored.BodyHTML, "最终汇总失败发生在提交后")
	})
}

func TestRerender_ContextCancellationAfterProgressRollsBack(t *testing.T) {
	st := storetest.Open(t)
	setupCtx := context.Background()
	u, err := st.UpsertUserFromOAuth(setupCtx, store.UpsertUserParams{GitHubID: 1, Login: "u", AvatarURL: "a"})
	require.NoError(t, err)
	page, err := st.UpsertPage(setupCtx, "/p", "")
	require.NoError(t, err)
	comment, err := st.InsertComment(setupCtx, store.InsertCommentParams{
		PageID: page.ID, UserID: u.ID, BodyMD: "**b**", BodyHTML: "stale",
	})
	require.NoError(t, err)
	t.Setenv("DATABASE_URL", os.Getenv("TEST_DATABASE_URL"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := writerFunc(func(p []byte) (int, error) {
		cancel()
		return len(p), nil
	})

	err = run(ctx, []string{"rerender"}, out)
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
	stored, getErr := st.GetComment(setupCtx, comment.ID)
	require.NoError(t, getErr)
	assert.Equal(t, "stale", stored.BodyHTML)
}

func TestRerender_WaitsForEarlierUncommittedInsertAndIncludesIt(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	u, err := st.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: 1, Login: "u", AvatarURL: "a"})
	require.NoError(t, err)
	page, err := st.UpsertPage(ctx, "/p", "")
	require.NoError(t, err)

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
				PageID: page.ID, UserID: u.ID, BodyMD: "**late**", BodyHTML: "stale",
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
	result := <-inserted
	require.NoError(t, result.err)

	const rerenderApp = "t15_rerender_late"
	t.Setenv("DATABASE_URL", databaseURLWithApplicationName(t, os.Getenv("TEST_DATABASE_URL"), rerenderApp))
	runDone := make(chan error, 1)
	go func() { runDone <- run(ctx, []string{"rerender"}, io.Discard) }()
	waitForTableLock(t, st, rerenderApp, "ShareRowExclusiveLock", false)

	releaseInsert()
	require.NoError(t, <-insertDone)
	require.NoError(t, <-runDone)
	comment, err := st.GetComment(ctx, result.id)
	require.NoError(t, err)
	assert.Equal(t, "<p><strong>late</strong></p>\n", comment.BodyHTML)
}

func TestRerender_BlocksConcurrentCommentWritersUntilCommit(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	u, err := st.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: 1, Login: "u", AvatarURL: "a"})
	require.NoError(t, err)
	page, err := st.UpsertPage(ctx, "/p", "")
	require.NoError(t, err)
	comment, err := st.InsertComment(ctx, store.InsertCommentParams{
		PageID: page.ID, UserID: u.ID, BodyMD: "**old**", BodyHTML: "stale",
	})
	require.NoError(t, err)

	writer := newBlockingProgressWriter()
	t.Cleanup(writer.Release)
	const rerenderApp = "t15_rerender_hold"
	t.Setenv("DATABASE_URL", databaseURLWithApplicationName(t, os.Getenv("TEST_DATABASE_URL"), rerenderApp))
	runDone := make(chan error, 1)
	go func() { runDone <- run(ctx, []string{"rerender", "--batch", "1"}, writer) }()
	waitForSignal(t, writer.entered, "rerender progress writer")

	const updateApp = "t15_update_wait"
	updateStore, err := store.New(ctx, databaseURLWithApplicationName(t, os.Getenv("TEST_DATABASE_URL"), updateApp))
	require.NoError(t, err)
	t.Cleanup(updateStore.Close)
	newHTML, err := markdown.Render("**new**")
	require.NoError(t, err)
	updateDone := make(chan error, 1)
	go func() {
		_, err := updateStore.UpdateCommentBody(ctx, comment.ID, "**new**", newHTML)
		updateDone <- err
	}()

	const insertApp = "t15_insert_wait"
	insertStore, err := store.New(ctx, databaseURLWithApplicationName(t, os.Getenv("TEST_DATABASE_URL"), insertApp))
	require.NoError(t, err)
	t.Cleanup(insertStore.Close)
	// Cleanup is LIFO: release the rerender transaction before closing stores
	// whose writers may be waiting on its table lock.
	t.Cleanup(writer.Release)
	type createdResult struct {
		comment *store.Comment
		err     error
	}
	insertDone := make(chan createdResult, 1)
	go func() {
		created, err := insertStore.InsertComment(ctx, store.InsertCommentParams{
			PageID: page.ID, UserID: u.ID, BodyMD: "**inserted**", BodyHTML: "<p><strong>inserted</strong></p>\n",
		})
		insertDone <- createdResult{comment: created, err: err}
	}()

	waitForTableLock(t, st, updateApp, "RowExclusiveLock", false)
	waitForTableLock(t, st, insertApp, "RowExclusiveLock", false)
	writer.Release()
	require.NoError(t, <-runDone)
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

func databaseURLWithApplicationName(t *testing.T, databaseURL, applicationName string) string {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	require.NoError(t, err)
	query := parsed.Query()
	query.Set("application_name", applicationName)
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func waitForTableLock(t *testing.T, observer *store.Store, applicationName, mode string, granted bool) {
	t.Helper()
	require.Eventually(t, func() bool {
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
		return err == nil && found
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

type blockingProgressWriter struct {
	entered     chan struct{}
	release     chan struct{}
	enteredOnce sync.Once
	releaseOnce sync.Once
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func newBlockingProgressWriter() *blockingProgressWriter {
	return &blockingProgressWriter{entered: make(chan struct{}), release: make(chan struct{})}
}

func (w *blockingProgressWriter) Write(p []byte) (int, error) {
	w.enteredOnce.Do(func() {
		close(w.entered)
		<-w.release
	})
	return len(p), nil
}

func (w *blockingProgressWriter) Release() {
	w.releaseOnce.Do(func() { close(w.release) })
}
