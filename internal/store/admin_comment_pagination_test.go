package store_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAdminCommentPageCountAndRowsUseSameSnapshot(t *testing.T) {
	st := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	u, err := st.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: 42, Login: "author"})
	require.NoError(t, err)
	p, err := st.UpsertPage(ctx, "/snapshot", "")
	require.NoError(t, err)
	c, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: p.ID, UserID: u.ID, BodyMD: "original", BodyHTML: "<p>original</p>"})
	require.NoError(t, err)
	conn, err := pgx.Connect(ctx, os.Getenv("TEST_DATABASE_URL"))
	require.NoError(t, err)
	defer conn.Close(context.Background()) //nolint:errcheck
	lock, err := conn.Begin(ctx)
	require.NoError(t, err)
	defer lock.Rollback(context.Background()) //nolint:errcheck
	_, err = lock.Exec(ctx, "LOCK TABLE comment_translations IN ACCESS EXCLUSIVE MODE")
	require.NoError(t, err)
	type result struct {
		page *store.AdminCommentPage
		err  error
	}
	done := make(chan result, 1)
	go func() {
		page, err := st.QueryAdminCommentsPage(ctx, store.AdminCommentQuery{State: "live", Limit: 50}, 1)
		done <- result{page, err}
	}()
	// The count can complete; the row read then waits for the translations table.
	require.Eventually(t, func() bool {
		var waiting bool
		err := st.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_locks WHERE relation='comment_translations'::regclass AND NOT granted)`).Scan(&waiting)
		return err == nil && waiting
	}, 3*time.Second, 10*time.Millisecond)
	require.NoError(t, st.SoftDeleteComment(ctx, c.ID))
	require.NoError(t, lock.Commit(ctx))
	got := <-done
	require.NoError(t, got.err)
	require.NotNil(t, got.page)
	assert.EqualValues(t, 1, got.page.Total)
	require.Len(t, got.page.Rows, 1, "count and rows must both see the pre-deletion snapshot")
	assert.Nil(t, got.page.Rows[0].DeletedAt)
	after, err := st.QueryAdminCommentsPage(ctx, store.AdminCommentQuery{State: "live", Limit: 50}, 1)
	require.NoError(t, err)
	assert.Zero(t, after.Total)
	assert.Empty(t, after.Rows)
}
