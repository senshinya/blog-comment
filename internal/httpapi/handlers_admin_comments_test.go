package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/admin"
	"github.com/senshinya/blog-comment/internal/store"
)

func TestAdminCommentsQueryOwnerOnlyAndSafeProjection(t *testing.T) {
	e := newTestEnv(t)
	_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	user, userCookie := e.loginAs(22, "needle-author")
	page, err := e.store.UpsertPage(context.Background(), "/needle-page", "Needle page")
	require.NoError(t, err)
	parentAt := time.Date(2026, 8, 22, 9, 0, 0, 0, time.FixedZone("UTC+09", 9*60*60))
	childAt := parentAt.Add(time.Minute)
	parent, err := e.store.InsertComment(context.Background(), store.InsertCommentParams{
		PageID: page.ID, UserID: user.ID, BodyMD: "parent context", BodyHTML: "parent-html-secret", CreatedAt: &parentAt,
	})
	require.NoError(t, err)
	comment, err := e.store.InsertComment(context.Background(), store.InsertCommentParams{
		PageID: page.ID, ParentID: &parent.ID, UserID: user.ID, Depth: 1, BodyMD: "needle body", BodyHTML: "body-html-secret", CreatedAt: &childAt,
	})
	require.NoError(t, err)
	require.NoError(t, e.store.SoftDeleteComment(context.Background(), parent.ID))

	for _, tc := range []struct {
		name   string
		cookie *http.Cookie
		status int
	}{
		{name: "anonymous", status: http.StatusUnauthorized},
		{name: "non-owner", cookie: userCookie, status: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := e.doFrom(http.MethodPost, "/api/admin/comments/query", admin.CommentQuery{Search: "needle"}, e.cfg.PublicURL, tc.cookie)
			assert.Equal(t, tc.status, w.Code)
			assert.NotContains(t, w.Body.String(), "items")
			assert.NotContains(t, w.Body.String(), "needle body")
		})
	}

	w := e.doFrom(http.MethodPost, "/api/admin/comments/query", admin.CommentQuery{Search: "needle", CreatedAfter: &childAt, CreatedBefore: &childAt}, e.cfg.PublicURL, ownerCookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	pageResult := decodeJSON[admin.CommentPage](t, w)
	require.Len(t, pageResult.Items, 1)
	assert.Equal(t, comment.ID, pageResult.Items[0].ID)
	assert.Equal(t, "needle body", pageResult.Items[0].BodyMD)
	require.NotNil(t, pageResult.Items[0].Parent)
	assert.Equal(t, parent.ID, pageResult.Items[0].Parent.ID)
	assert.Equal(t, "parent context", pageResult.Items[0].Parent.BodyMD)
	assert.Equal(t, user.Login, pageResult.Items[0].Parent.Author.Login)
	require.NotNil(t, pageResult.Items[0].Parent.DeletedAt)
	assert.NotContains(t, w.Body.String(), "body-html-secret")
	assert.NotContains(t, w.Body.String(), "parent-html-secret")
	assert.NotContains(t, w.Body.String(), "email")
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))

	w = e.doFrom(http.MethodPost, "/api/admin/comments/query", admin.CommentQuery{Search: "needle"}, e.cfg.SiteOrigin, ownerCookie)
	assert.Equal(t, http.StatusOK, w.Code)
	w = e.doFrom(http.MethodPost, "/api/admin/comments/query", admin.CommentQuery{Search: "needle"}, "https://evil.example", ownerCookie)
	assert.Equal(t, http.StatusForbidden, w.Code)
}

func TestAdminCommentsDeleteRestoreHTTPStateAuditAndValidation(t *testing.T) {
	e := newTestEnv(t)
	owner, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	user, userCookie := e.loginAs(23, "author")
	page, err := e.store.UpsertPage(context.Background(), "/moderation", "Moderation")
	require.NoError(t, err)
	comment, err := e.store.InsertComment(context.Background(), store.InsertCommentParams{PageID: page.ID, UserID: user.ID, BodyMD: "body", BodyHTML: "html"})
	require.NoError(t, err)
	path := fmt.Sprintf("/api/admin/comments/%d", comment.ID)

	w := e.doFrom(http.MethodDelete, path, nil, e.cfg.PublicURL, userCookie)
	assert.Equal(t, http.StatusForbidden, w.Code)
	w = e.doFrom(http.MethodDelete, path, nil, e.cfg.PublicURL)
	assert.Equal(t, http.StatusUnauthorized, w.Code)

	reqID := "comment-delete-request"
	req := httptest.NewRequest(http.MethodDelete, path, nil)
	req.Header.Set("Origin", e.cfg.PublicURL)
	req.Header.Set("X-Request-ID", reqID)
	req.AddCookie(ownerCookie)
	w = httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())

	w = e.doFrom(http.MethodDelete, path, nil, e.cfg.PublicURL, ownerCookie)
	assert.Equal(t, http.StatusConflict, w.Code)
	w = e.doFrom(http.MethodPost, path+"/restore", nil, e.cfg.PublicURL, ownerCookie)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	w = e.doFrom(http.MethodPost, path+"/restore", nil, e.cfg.PublicURL, ownerCookie)
	assert.Equal(t, http.StatusConflict, w.Code)
	w = e.doFrom(http.MethodDelete, "/api/admin/comments/99999", nil, e.cfg.PublicURL, ownerCookie)
	assert.Equal(t, http.StatusNotFound, w.Code)
	w = e.doFrom(http.MethodDelete, "/api/admin/comments/not-an-id", nil, e.cfg.PublicURL, ownerCookie)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	audits, err := e.store.QueryAdminAudit(context.Background(), store.AdminAuditQuery{ResourceType: "comment", Limit: 10})
	require.NoError(t, err)
	require.Len(t, audits, 2)
	assert.Equal(t, owner.ID, audits[0].ActorUserID)
	assert.Equal(t, reqID, audits[1].RequestID)
}

func TestAdminCommentsQueryRejectsMalformedJSONAndWrongContentType(t *testing.T) {
	e := newTestEnv(t)
	_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")

	req := httptest.NewRequest(http.MethodPost, "/api/admin/comments/query", strings.NewReader("{"))
	req.Header.Set("Origin", e.cfg.PublicURL)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(ownerCookie)
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	req = httptest.NewRequest(http.MethodPost, "/api/admin/comments/query", strings.NewReader("{}"))
	req.Header.Set("Origin", e.cfg.PublicURL)
	req.Header.Set("Content-Type", "text/plain")
	req.AddCookie(ownerCookie)
	w = httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
}
