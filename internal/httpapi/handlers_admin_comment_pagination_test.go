package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/senshinya/blog-comment/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAdminCommentNumberedPagination(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	u, owner := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	p, err := e.store.UpsertPage(ctx, "/numbered", "")
	require.NoError(t, err)
	for i := 0; i < 7; i++ {
		body := "matching comment"
		if i == 0 {
			body = "other comment"
		}
		c, err := e.store.InsertComment(ctx, store.InsertCommentParams{PageID: p.ID, UserID: u.ID, BodyMD: body, BodyHTML: "<p>comment</p>"})
		require.NoError(t, err)
		if i == 2 {
			require.NoError(t, e.store.SoftDeleteComment(ctx, c.ID))
		}
	}
	type response struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
		NextBeforeID int64 `json:"next_before_id"`
		Pagination   *struct {
			Page       int64 `json:"page"`
			PageSize   int   `json:"page_size"`
			Total      int64 `json:"total"`
			TotalPages int64 `json:"total_pages"`
		} `json:"pagination"`
	}
	query := func(body map[string]any) response {
		t.Helper()
		w := e.doFrom(http.MethodPost, "/api/admin/comments/query", body, e.cfg.PublicURL, owner)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var page response
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
		return page
	}
	for _, tc := range []struct {
		requested, actual int64
		ids               []int64
	}{
		{1, 1, []int64{7, 6}}, {2, 2, []int64{5, 4}}, {3, 3, []int64{3, 2}}, {4, 4, []int64{1}}, {999999999999, 4, []int64{1}},
	} {
		page := query(map[string]any{"page": tc.requested, "limit": 2})
		require.NotNil(t, page.Pagination, "page metadata required for numbered navigation")
		assert.Equal(t, tc.actual, page.Pagination.Page)
		assert.EqualValues(t, 7, page.Pagination.Total)
		assert.EqualValues(t, 4, page.Pagination.TotalPages)
		assert.Equal(t, 2, page.Pagination.PageSize)
		assert.Zero(t, page.NextBeforeID)
		var ids []int64
		for _, item := range page.Items {
			ids = append(ids, item.ID)
		}
		assert.Equal(t, tc.ids, ids)
	}
	filtered := query(map[string]any{"page": 2, "limit": 2, "state": "live", "search": "matching", "page_key": "/numbered"})
	require.NotNil(t, filtered.Pagination)
	assert.EqualValues(t, 5, filtered.Pagination.Total)
	assert.EqualValues(t, 3, filtered.Pagination.TotalPages)
	assert.EqualValues(t, 5, filtered.Items[0].ID)
	assert.EqualValues(t, 4, filtered.Items[1].ID)
	empty := query(map[string]any{"page": 9, "limit": 2, "search": "no results"})
	require.NotNil(t, empty.Pagination)
	assert.EqualValues(t, 1, empty.Pagination.Page)
	assert.Zero(t, empty.Pagination.Total)
	assert.Zero(t, empty.Pagination.TotalPages)
	assert.Empty(t, empty.Items)
	defaults := query(map[string]any{"page": 1})
	require.NotNil(t, defaults.Pagination)
	assert.Equal(t, 50, defaults.Pagination.PageSize)
	capped := query(map[string]any{"page": 1, "limit": 1000})
	assert.Equal(t, 100, capped.Pagination.PageSize)
	legacy := query(map[string]any{"limit": 2})
	assert.Nil(t, legacy.Pagination)
	assert.EqualValues(t, 6, legacy.NextBeforeID)
	legacyNext := query(map[string]any{"limit": 2, "before_id": legacy.NextBeforeID})
	assert.Nil(t, legacyNext.Pagination)
	assert.EqualValues(t, 5, legacyNext.Items[0].ID)
	// Deleting the only matching record on the last page clamps to the new last page.
	require.NoError(t, e.store.SoftDeleteComment(ctx, 2))
	afterDelete := query(map[string]any{"page": 3, "limit": 2, "state": "live", "search": "matching"})
	assert.EqualValues(t, 2, afterDelete.Pagination.Page)
	assert.EqualValues(t, 4, afterDelete.Pagination.Total)
	assert.Len(t, afterDelete.Items, 2)
	for _, invalid := range []map[string]any{{"page": 0}, {"page": -1}, {"page": 1.5}, {"page": 1, "before_id": 1}} {
		w := e.doFrom(http.MethodPost, "/api/admin/comments/query", invalid, e.cfg.PublicURL, owner)
		assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	}
}
