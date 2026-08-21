package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
	for _, batch := range []string{"0", "-1"} {
		err := run(context.Background(), []string{"rerender", "--batch", batch}, io.Discard)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--batch 必须为正整数")
	}

	err := run(context.Background(), []string{"rerender", "--batch", "nope"}, io.Discard)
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
		_, err = st.InsertComment(ctx, store.InsertCommentParams{
			PageID: page.ID, UserID: u.ID, BodyMD: "**b**", BodyHTML: "stale",
		})
		require.NoError(t, err)
		t.Setenv("DATABASE_URL", os.Getenv("TEST_DATABASE_URL"))

		err = run(ctx, []string{"rerender"}, &failOnWrite{failAt: 1})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "写 rerender 进度")
	})

	t.Run("final", func(t *testing.T) {
		storetest.Open(t)
		t.Setenv("DATABASE_URL", os.Getenv("TEST_DATABASE_URL"))

		err := run(context.Background(), []string{"rerender"}, &failOnWrite{failAt: 1})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "写 rerender 汇总")
	})
}
