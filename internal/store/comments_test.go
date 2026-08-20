package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/apperr"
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
	assert.True(t, errors.Is(s.SoftDeleteComment(ctx, root.ID), apperr.ErrNotFound), "重复删除视为不存在")
	_, err = s.UpdateCommentBody(ctx, root.ID, "x", "x")
	assert.True(t, errors.Is(err, apperr.ErrNotFound), "已删除不可编辑")

	_, err = s.GetComment(ctx, 9999)
	assert.True(t, errors.Is(err, apperr.ErrNotFound))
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

	n, err := s.SoftDeleteUserComments(ctx, a.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(3), n)
	cnt, err := s.CountPageComments(ctx, pg.ID)
	require.NoError(t, err)
	assert.Equal(t, 1, cnt)

	times, err = s.UserCommentTimesSince(ctx, a.ID, now.Add(-time.Hour))
	require.NoError(t, err)
	assert.Len(t, times, 3, "限速统计包含已删除的")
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

	page1, err := s.ListRootComments(ctx, pg.ID, nil, 2)
	require.NoError(t, err)
	require.Len(t, page1, 2)
	assert.Equal(t, roots[0].ID, page1[0].ID)
	assert.Equal(t, roots[1].ID, page1[1].ID)

	last := page1[len(page1)-1]
	page2, err := s.ListRootComments(ctx, pg.ID, &store.Cursor{CreatedAt: last.CreatedAt, ID: last.ID}, 10)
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
