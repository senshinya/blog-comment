package store_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestUpsertUserFromImport_EmailPriority(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()

	u, created, err := s.UpsertUserFromImport(ctx, store.ImportUserParams{
		GitHubID: 1, Login: "a", Name: "A", AvatarURL: "av",
		Email: ptr("a@commit.com"), EmailSource: ptr("commit"),
	})
	require.NoError(t, err)
	assert.True(t, created)
	assert.Equal(t, "a@commit.com", *u.Email)
	assert.Equal(t, "commit", *u.EmailSource)

	// 没解析到邮箱时保留旧值，但仍刷新资料。
	u, created, err = s.UpsertUserFromImport(ctx, store.ImportUserParams{
		GitHubID: 1, Login: "a2", Name: "A2", AvatarURL: "av2",
	})
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, "a2", u.Login)
	assert.Equal(t, "A2", u.Name)
	assert.Equal(t, "av2", u.AvatarURL)
	assert.Equal(t, "a@commit.com", *u.Email)
	assert.Equal(t, "commit", *u.EmailSource)

	// 同级的新值可刷新，commit 也可升级为 public_profile。
	u, created, err = s.UpsertUserFromImport(ctx, store.ImportUserParams{
		GitHubID: 1, Login: "a3", Name: "A3", AvatarURL: "av3",
		Email: ptr("a@commit-new.com"), EmailSource: ptr("commit"),
	})
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, "a@commit-new.com", *u.Email)
	assert.Equal(t, "commit", *u.EmailSource)

	u, created, err = s.UpsertUserFromImport(ctx, store.ImportUserParams{
		GitHubID: 1, Login: "a4", Name: "A4", AvatarURL: "av4",
		Email: ptr("a@public.com"), EmailSource: ptr("public_profile"),
	})
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, "a@public.com", *u.Email)
	assert.Equal(t, "public_profile", *u.EmailSource)

	// public_profile 不降级为 commit，但同级的新值仍可刷新。
	u, created, err = s.UpsertUserFromImport(ctx, store.ImportUserParams{
		GitHubID: 1, Login: "a5", Name: "A5", AvatarURL: "av5",
		Email: ptr("a@commit-downgrade.com"), EmailSource: ptr("commit"),
	})
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, "a5", u.Login)
	assert.Equal(t, "a@public.com", *u.Email)
	assert.Equal(t, "public_profile", *u.EmailSource)

	u, created, err = s.UpsertUserFromImport(ctx, store.ImportUserParams{
		GitHubID: 1, Login: "a6", Name: "A6", AvatarURL: "av6",
		Email: ptr("a@public-new.com"), EmailSource: ptr("public_profile"),
	})
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, "a@public-new.com", *u.Email)
	assert.Equal(t, "public_profile", *u.EmailSource)

	// OAuth 邮箱永不被导入覆盖，资料仍刷新。
	o, err := s.UpsertUserFromOAuth(ctx, store.UpsertUserParams{
		GitHubID: 2, Login: "b", Name: "B", AvatarURL: "oauth-av", Email: ptr("b@oauth.com"),
	})
	require.NoError(t, err)
	o2, created, err := s.UpsertUserFromImport(ctx, store.ImportUserParams{
		GitHubID: 2, Login: "b-new", Name: "B New", AvatarURL: "import-av",
		Email: ptr("b@commit.com"), EmailSource: ptr("commit"),
	})
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, o.ID, o2.ID)
	assert.Equal(t, "b-new", o2.Login)
	assert.Equal(t, "B New", o2.Name)
	assert.Equal(t, "import-av", o2.AvatarURL)
	assert.Equal(t, "b@oauth.com", *o2.Email)
	assert.Equal(t, "oauth", *o2.EmailSource)
}

func TestUpsertUserFromImport_NullEmailAndSourceStayConsistent(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()

	u, created, err := s.UpsertUserFromImport(ctx, store.ImportUserParams{
		GitHubID: 1, Login: "a", Name: "A", AvatarURL: "av",
	})
	require.NoError(t, err)
	assert.True(t, created)
	assert.Nil(t, u.Email)
	assert.Nil(t, u.EmailSource)

	_, _, err = s.UpsertUserFromImport(ctx, store.ImportUserParams{
		GitHubID: 2, Login: "b", AvatarURL: "av", Email: ptr("b@example.com"),
	})
	assert.Error(t, err)
	_, _, err = s.UpsertUserFromImport(ctx, store.ImportUserParams{
		GitHubID: 3, Login: "c", AvatarURL: "av", EmailSource: ptr("commit"),
	})
	assert.Error(t, err)

	var inconsistent int
	require.NoError(t, s.QueryRow(ctx, `
		SELECT COUNT(*) FROM users
		WHERE (email IS NULL) <> (email_source IS NULL)`).Scan(&inconsistent))
	assert.Zero(t, inconsistent)
}

func TestUpsertUserFromImport_RejectsInvalidEmailMetadataWithoutWriting(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()

	tests := []struct {
		name        string
		email       *string
		emailSource *string
		wantError   string
	}{
		{name: "email without source", email: ptr("a@example.com"), wantError: "必须同时提供"},
		{name: "source without email", emailSource: ptr("commit"), wantError: "必须同时提供"},
		{name: "empty email", email: ptr(""), emailSource: ptr("commit"), wantError: "Email 不能为空白"},
		{name: "whitespace email", email: ptr(" \t\n"), emailSource: ptr("commit"), wantError: "Email 不能为空白"},
		{name: "oauth source", email: ptr("a@example.com"), emailSource: ptr("oauth"), wantError: "EmailSource 必须是 public_profile 或 commit"},
		{name: "unknown source", email: ptr("a@example.com"), emailSource: ptr("unknown"), wantError: "EmailSource 必须是 public_profile 或 commit"},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u, created, err := s.UpsertUserFromImport(ctx, store.ImportUserParams{
				GitHubID: int64(i + 10), Login: "invalid", AvatarURL: "av",
				Email: tt.email, EmailSource: tt.emailSource,
			})
			assert.ErrorContains(t, err, tt.wantError)
			assert.Nil(t, u)
			assert.False(t, created)
		})
	}

	var count int
	require.NoError(t, s.QueryRow(ctx, `SELECT COUNT(*) FROM users`).Scan(&count))
	assert.Zero(t, count)
}

func TestUpsertUserFromImport_ConcurrentCreatedFlag(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	const workers = 8

	start := make(chan struct{})
	results := make(chan bool, workers)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, created, err := s.UpsertUserFromImport(ctx, store.ImportUserParams{
				GitHubID: 1, Login: "a", Name: "A", AvatarURL: "av",
			})
			results <- created
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	close(errs)

	createdCount := 0
	for created := range results {
		if created {
			createdCount++
		}
	}
	for err := range errs {
		require.NoError(t, err)
	}
	assert.Equal(t, 1, createdCount)
}

func TestInsertCommentIfAbsent_AndNodeLookup(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 1)
	pg := mkPage(t, s, "/p")
	created := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	edited := created.Add(time.Hour)
	p := store.InsertCommentParams{
		PageID: pg.ID, UserID: u.ID, BodyMD: "x", BodyHTML: "<p>x</p>",
		CreatedAt: &created, EditedAt: &edited, GitHubNodeID: ptr("DC_node1"),
	}

	c, inserted, err := s.InsertCommentIfAbsent(ctx, p)
	require.NoError(t, err)
	assert.True(t, inserted)
	assert.True(t, c.CreatedAt.Equal(created))
	require.NotNil(t, c.EditedAt)
	assert.True(t, c.EditedAt.Equal(edited))

	different := p
	different.BodyMD = "must not replace existing"
	different.BodyHTML = "must not replace existing"
	again, inserted, err := s.InsertCommentIfAbsent(ctx, different)
	require.NoError(t, err)
	assert.False(t, inserted)
	assert.Equal(t, c.ID, again.ID)
	assert.Equal(t, "x", again.BodyMD)

	got, err := s.GetCommentByNodeID(ctx, "DC_node1")
	require.NoError(t, err)
	assert.Equal(t, c.ID, got.ID)
	_, err = s.GetCommentByNodeID(ctx, "nope")
	assert.ErrorIs(t, err, apperr.ErrNotFound)

	// 普通 InsertComment 保持兼容：不传 EditedAt 时仍用数据库默认 created_at，且 edited_at 为 NULL。
	c2, err := s.InsertComment(ctx, store.InsertCommentParams{
		PageID: pg.ID, UserID: u.ID, BodyMD: "y", BodyHTML: "y",
	})
	require.NoError(t, err)
	assert.False(t, c2.CreatedAt.IsZero())
	assert.Nil(t, c2.EditedAt)
}

func TestInsertCommentIfAbsent_RequiresNodeID(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 1)
	pg := mkPage(t, s, "/p")

	c, inserted, err := s.InsertCommentIfAbsent(ctx, store.InsertCommentParams{
		PageID: pg.ID, UserID: u.ID, BodyMD: "x", BodyHTML: "x",
	})
	assert.Error(t, err)
	assert.Nil(t, c)
	assert.False(t, inserted)

	var count int
	require.NoError(t, s.QueryRow(ctx, `SELECT COUNT(*) FROM comments`).Scan(&count))
	assert.Zero(t, count)
}

func TestInsertCommentIfAbsent_RejectsBlankNodeID(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 1)
	pg := mkPage(t, s, "/p")

	for _, nodeID := range []string{"", " \t\n"} {
		c, inserted, err := s.InsertCommentIfAbsent(ctx, store.InsertCommentParams{
			PageID: pg.ID, UserID: u.ID, BodyMD: "x", BodyHTML: "x", GitHubNodeID: ptr(nodeID),
		})
		assert.Error(t, err)
		assert.Nil(t, c)
		assert.False(t, inserted)
	}

	var count int
	require.NoError(t, s.QueryRow(ctx, `SELECT COUNT(*) FROM comments`).Scan(&count))
	assert.Zero(t, count)
}

func TestInsertCommentIfAbsent_Concurrent(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 1)
	pg := mkPage(t, s, "/p")
	p := store.InsertCommentParams{
		PageID: pg.ID, UserID: u.ID, BodyMD: "x", BodyHTML: "x", GitHubNodeID: ptr("DC_concurrent"),
	}
	const workers = 8

	start := make(chan struct{})
	type result struct {
		comment  *store.Comment
		inserted bool
		err      error
	}
	results := make(chan result, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			c, inserted, err := s.InsertCommentIfAbsent(ctx, p)
			results <- result{comment: c, inserted: inserted, err: err}
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	var firstID int64
	insertedCount := 0
	for result := range results {
		require.NoError(t, result.err)
		require.NotNil(t, result.comment)
		if firstID == 0 {
			firstID = result.comment.ID
		}
		assert.Equal(t, firstID, result.comment.ID)
		if result.inserted {
			insertedCount++
		}
	}
	assert.Equal(t, 1, insertedCount)

	var count int
	require.NoError(t, s.QueryRow(ctx, `SELECT COUNT(*) FROM comments WHERE github_node_id = $1`, "DC_concurrent").Scan(&count))
	assert.Equal(t, 1, count)
}

func TestListCommentsAfter_AndUpdateHTML(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 1)
	pg := mkPage(t, s, "/p")
	var ids []int64
	for range 5 {
		c, err := s.InsertComment(ctx, store.InsertCommentParams{
			PageID: pg.ID, UserID: u.ID, BodyMD: "m", BodyHTML: "old",
		})
		require.NoError(t, err)
		ids = append(ids, c.ID)
	}
	require.NoError(t, s.SoftDeleteComment(ctx, ids[2]))

	page1, err := s.ListCommentsAfter(ctx, 0, 2)
	require.NoError(t, err)
	require.Len(t, page1, 2)
	assert.Equal(t, ids[0], page1[0].ID)
	assert.Equal(t, ids[1], page1[1].ID)
	page2, err := s.ListCommentsAfter(ctx, page1[1].ID, 10)
	require.NoError(t, err)
	require.Len(t, page2, 3, "含已删除")
	assert.Equal(t, ids[2], page2[0].ID)
	assert.True(t, page2[0].Deleted())
	assert.Equal(t, []int64{ids[2], ids[3], ids[4]}, []int64{page2[0].ID, page2[1].ID, page2[2].ID})

	// rerender 只更新 HTML，不把导入的 edited_at 清空或改为当前时间。
	edited := time.Date(2024, 2, 3, 4, 5, 6, 0, time.UTC)
	withEdited, err := s.InsertComment(ctx, store.InsertCommentParams{
		PageID: pg.ID, UserID: u.ID, BodyMD: "source", BodyHTML: "old", EditedAt: &edited,
	})
	require.NoError(t, err)
	require.NoError(t, s.UpdateCommentHTML(ctx, withEdited.ID, "new"))
	c, err := s.GetComment(ctx, withEdited.ID)
	require.NoError(t, err)
	assert.Equal(t, "new", c.BodyHTML)
	require.NotNil(t, c.EditedAt)
	assert.True(t, c.EditedAt.Equal(edited))
	assert.ErrorIs(t, s.UpdateCommentHTML(ctx, 9999, "x"), apperr.ErrNotFound)
}

func TestLockCommentsForRerender_RequiresTransaction(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()

	err := s.LockCommentsForRerender(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Store.Tx")
	require.NoError(t, s.Tx(ctx, func(tx *store.Store) error {
		return tx.LockCommentsForRerender(ctx)
	}))
}

func TestInsertReactionIfAbsent(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 1)
	pg := mkPage(t, s, "/p")
	at := time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)
	ok, err := s.InsertReactionIfAbsent(ctx, u.ID, store.Target{Type: store.TargetPage, ID: pg.ID}, "heart", at)
	require.NoError(t, err)
	assert.True(t, ok)
	ok, err = s.InsertReactionIfAbsent(ctx, u.ID, store.Target{Type: store.TargetPage, ID: pg.ID}, "heart", at.Add(time.Hour))
	require.NoError(t, err)
	assert.False(t, ok)
	var created time.Time
	require.NoError(t, s.QueryRow(ctx, `SELECT created_at FROM reactions WHERE user_id = $1`, u.ID).Scan(&created))
	assert.True(t, created.Equal(at), "重复导入不得覆盖原始 created_at")
}

func TestInsertReactionIfAbsent_Concurrent(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 1)
	pg := mkPage(t, s, "/p")
	target := store.Target{Type: store.TargetPage, ID: pg.ID}
	at := time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)
	const workers = 8

	start := make(chan struct{})
	results := make(chan bool, workers)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			inserted, err := s.InsertReactionIfAbsent(ctx, u.ID, target, "heart", at)
			results <- inserted
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	close(errs)

	insertedCount := 0
	for inserted := range results {
		if inserted {
			insertedCount++
		}
	}
	for err := range errs {
		require.NoError(t, err)
	}
	assert.Equal(t, 1, insertedCount)
}
