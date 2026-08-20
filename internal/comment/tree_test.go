package comment

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/senshinya/blog-comment/internal/store"
)

func node(id int64, parent *int64, deleted bool) store.CommentWithUser {
	c := store.CommentWithUser{}
	c.ID = id
	c.ParentID = parent
	c.CreatedAt = time.Unix(id, 0)
	if deleted {
		now := time.Now()
		c.DeletedAt = &now
	}
	return c
}

func ids(list []store.CommentWithUser) []int64 {
	out := make([]int64, 0, len(list))
	for _, c := range list {
		out = append(out, c.ID)
	}
	return out
}

func p(v int64) *int64 { return &v }

func TestAssemble_PreOrderAndPrune(t *testing.T) {
	// 1            (活)
	//   2          (已删，有活后代 4 → 保留占位)
	//     3        (已删，无活后代 → 裁掉)
	//     4        (活)
	//   5          (已删，叶子 → 裁掉)
	// 6            (已删，只有已删子 7 → 整棵裁掉)
	//   7          (已删)
	// 8            (活)
	roots := []store.CommentWithUser{node(1, nil, false), node(6, nil, true), node(8, nil, false)}
	desc := []store.CommentWithUser{
		node(2, p(1), true), node(3, p(2), true), node(4, p(2), false), node(5, p(1), true), node(7, p(6), true),
	}
	got := Assemble(roots, desc)
	assert.Equal(t, []int64{1, 2, 4, 8}, ids(got))
	assert.NotNil(t, got[1].DeletedAt, "2 作为占位保留")
}

func TestAssemble_SiblingOrderFollowsInput(t *testing.T) {
	roots := []store.CommentWithUser{node(1, nil, false)}
	desc := []store.CommentWithUser{node(2, p(1), false), node(3, p(1), false), node(4, p(2), false)}
	assert.Equal(t, []int64{1, 2, 4, 3}, ids(Assemble(roots, desc)))
}

func TestAssemble_DeepChainDoesNotRecurse(t *testing.T) {
	roots := []store.CommentWithUser{node(1, nil, false)}
	var desc []store.CommentWithUser
	for i := int64(2); i <= 5000; i++ {
		prev := i - 1
		desc = append(desc, node(i, &prev, false))
	}
	got := Assemble(roots, desc)
	assert.Len(t, got, 5000)
	assert.Equal(t, int64(5000), got[4999].ID)
}

func TestAssemble_Empty(t *testing.T) {
	assert.Empty(t, Assemble(nil, nil))
}
