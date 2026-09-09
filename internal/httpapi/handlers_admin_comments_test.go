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

func TestAdminCommentsEditOwnerOnlyAndPreservesDeletedState(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	owner, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	author, authorCookie := e.loginAs(23, "author")
	page, err := e.store.UpsertPage(ctx, "/admin-edit", "Admin edit")
	require.NoError(t, err)
	comment, err := e.store.InsertComment(ctx, store.InsertCommentParams{PageID: page.ID, UserID: author.ID, BodyMD: "original", BodyHTML: "original"})
	require.NoError(t, err)
	path := fmt.Sprintf("/api/admin/comments/%d", comment.ID)
	body := map[string]string{"body_md": "  **edited** <script>alert(1)</script>  "}
	for _, tc := range []struct {
		name   string
		cookie *http.Cookie
		origin string
		status int
	}{
		{"anonymous", nil, e.cfg.PublicURL, http.StatusUnauthorized},
		{"author", authorCookie, e.cfg.PublicURL, http.StatusForbidden},
		{"foreign origin", ownerCookie, "https://evil.example", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := e.doFrom(http.MethodPatch, path, body, tc.origin, tc.cookie)
			assert.Equal(t, tc.status, w.Code, w.Body.String())
		})
	}
	// The public endpoint remains author-only, even for the owner.
	w := e.doFrom(http.MethodPatch, fmt.Sprintf("/api/comments/%d", comment.ID), body, e.cfg.SiteOrigin, ownerCookie)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())

	w = e.doFrom(http.MethodPatch, path, body, e.cfg.PublicURL, ownerCookie)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	stored, err := e.store.GetComment(ctx, comment.ID)
	require.NoError(t, err)
	assert.Equal(t, strings.TrimSpace(body["body_md"]), stored.BodyMD)
	assert.Contains(t, stored.BodyHTML, "<strong>edited</strong>")
	assert.NotContains(t, stored.BodyHTML, "<script>")
	assert.Equal(t, author.ID, stored.UserID)
	require.NotNil(t, stored.EditedAt)
	assert.False(t, stored.Deleted())

	require.NoError(t, e.store.SoftDeleteComment(ctx, comment.ID))
	w = e.doFrom(http.MethodPatch, path, map[string]string{"body_md": "edited while deleted"}, e.cfg.PublicURL, ownerCookie)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	stored, err = e.store.GetComment(ctx, comment.ID)
	require.NoError(t, err)
	assert.True(t, stored.Deleted())
	assert.Equal(t, "edited while deleted", stored.BodyMD)

	audits, err := e.store.QueryAdminAudit(ctx, store.AdminAuditQuery{ResourceType: "comment", Limit: 10})
	require.NoError(t, err)
	require.Len(t, audits, 2)
	for _, audit := range audits {
		assert.Equal(t, owner.ID, audit.ActorUserID)
		assert.Equal(t, "comment.edit", audit.Action)
		assert.Equal(t, "succeeded", audit.Outcome)
		assert.NotEmpty(t, audit.RequestID)
		assert.NotContains(t, audit.Metadata, "body_md")
	}
	var mailCount int
	require.NoError(t, e.store.QueryRow(ctx, "SELECT count(*) FROM email_outbox").Scan(&mailCount))
	assert.Zero(t, mailCount, "editing must not enqueue notifications")
}

func TestAdminCommentsEditRejectsInvalidInput(t *testing.T) {
	e := newTestEnv(t)
	_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	for _, tc := range []struct {
		name, id, body string
		status         int
	}{
		{"invalid id", "abc", `{"body_md":"text"}`, http.StatusBadRequest},
		{"missing", "99999", `{"body_md":"text"}`, http.StatusNotFound},
		{"empty", "1", `{"body_md":"   "}`, http.StatusBadRequest},
		{"too long", "1", `{"body_md":"` + strings.Repeat("界", 10001) + `"}`, http.StatusBadRequest},
		{"malformed", "1", `{`, http.StatusBadRequest},
		{"missing body", "1", `{}`, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPatch, "/api/admin/comments/"+tc.id, strings.NewReader(tc.body))
			req.Header.Set("Origin", e.cfg.PublicURL)
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(ownerCookie)
			w := httptest.NewRecorder()
			e.router.ServeHTTP(w, req)
			assert.Equal(t, tc.status, w.Code, w.Body.String())
		})
	}
}
