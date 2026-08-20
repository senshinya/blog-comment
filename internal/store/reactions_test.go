package store_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestReactions(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	a := mkUser(t, s, 1)
	b := mkUser(t, s, 2)
	pg := mkPage(t, s, "/p")
	c := insert(t, s, store.InsertCommentParams{PageID: pg.ID, UserID: a.ID})

	pageT := store.Target{Type: store.TargetPage, ID: pg.ID}
	cmtT := store.Target{Type: store.TargetComment, ID: c.ID}

	require.NoError(t, s.AddReaction(ctx, a.ID, pageT, "heart"))
	require.NoError(t, s.AddReaction(ctx, a.ID, pageT, "heart"), "重复添加幂等")
	require.NoError(t, s.AddReaction(ctx, b.ID, pageT, "heart"))
	require.NoError(t, s.AddReaction(ctx, a.ID, pageT, "rocket"))
	require.NoError(t, s.AddReaction(ctx, b.ID, cmtT, "+1"))

	sums, err := s.ReactionSummaries(ctx, []store.Target{pageT, cmtT, {Type: store.TargetComment, ID: 9999}})
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"heart": 2, "rocket": 1}, sums[pageT])
	assert.Equal(t, map[string]int{"+1": 1}, sums[cmtT])
	assert.Nil(t, sums[store.Target{Type: store.TargetComment, ID: 9999}])

	mine, err := s.ViewerReactions(ctx, a.ID, []store.Target{pageT, cmtT})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"heart", "rocket"}, mine[pageT])
	assert.Empty(t, mine[cmtT])

	require.NoError(t, s.RemoveReaction(ctx, a.ID, pageT, "heart"))
	require.NoError(t, s.RemoveReaction(ctx, a.ID, pageT, "heart"), "重复移除幂等")
	sums, err = s.ReactionSummaries(ctx, []store.Target{pageT})
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"heart": 1, "rocket": 1}, sums[pageT])

	empty, err := s.ReactionSummaries(ctx, nil)
	require.NoError(t, err)
	assert.Empty(t, empty)
}
