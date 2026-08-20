package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestUpsertPage_TitleRules(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()

	p, err := s.UpsertPage(ctx, "/post-a", "A")
	require.NoError(t, err)
	assert.Equal(t, "A", p.Title)

	p2, err := s.UpsertPage(ctx, "/post-a", "")
	require.NoError(t, err)
	assert.Equal(t, p.ID, p2.ID)
	assert.Equal(t, "A", p2.Title, "空标题不覆盖")

	p3, err := s.UpsertPage(ctx, "/post-a", "A2")
	require.NoError(t, err)
	assert.Equal(t, "A2", p3.Title, "新标题覆盖")
}

func TestGetPageByKey(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	mkPage(t, s, "/x")
	p, err := s.GetPageByKey(ctx, "/x")
	require.NoError(t, err)
	assert.Equal(t, "/x", p.Key)
	_, err = s.GetPageByKey(ctx, "/nope")
	assert.True(t, errors.Is(err, apperr.ErrNotFound))
}

func TestGetPagesByKeys(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	mkPage(t, s, "/a")
	mkPage(t, s, "/b")
	m, err := s.GetPagesByKeys(ctx, []string{"/a", "/b", "/c"})
	require.NoError(t, err)
	assert.Len(t, m, 2)
	assert.Equal(t, "/a", m["/a"].Key)
	assert.Nil(t, m["/c"])
}
