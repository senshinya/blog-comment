package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/admin"
	"github.com/senshinya/blog-comment/internal/store"
)

func TestAdminAuditQueryFiltersAndCursorPagination(t *testing.T) {
	e := newTestEnv(t)
	owner, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	resourceID := "17"
	unsafeResourceID := "audit-resource@example.com"
	for _, audit := range []store.AdminAudit{
		{ActorUserID: owner.ID, Action: "comment.restore", ResourceType: "comment", ResourceID: &resourceID, Outcome: "succeeded", RequestID: "audit-1"},
		{ActorUserID: owner.ID, Action: "comment.delete", ResourceType: "comment", ResourceID: &resourceID, Outcome: "failed", RequestID: "audit-2"},
		{ActorUserID: owner.ID, Action: "comment.delete", ResourceType: "comment", ResourceID: &unsafeResourceID, Outcome: "succeeded", RequestID: "audit-request@example.com", Metadata: map[string]any{
			"email": "audit-query@example.com", "search": "private-search", "body": "private-body",
		}},
	} {
		require.NoError(t, e.store.InsertAdminAudit(context.Background(), audit))
	}

	w := e.doFrom(http.MethodPost, "/api/admin/audit/query", admin.AuditQuery{
		Limit: 1, Action: "comment.delete", ResourceType: "comment",
	}, e.cfg.PublicURL, ownerCookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	first := decodeJSON[admin.AuditPage](t, w)
	require.Len(t, first.Items, 1)
	assert.Empty(t, first.Items[0].RequestID)
	assert.Nil(t, first.Items[0].ResourceID)
	assert.NotZero(t, first.NextBeforeID)
	for _, secret := range []string{"audit-query@example.com", "audit-resource@example.com", "audit-request@example.com", "private-search", "private-body"} {
		assert.NotContains(t, w.Body.String(), secret)
	}

	w = e.doFrom(http.MethodPost, "/api/admin/audit/query", admin.AuditQuery{
		Limit: 1, Action: "comment.delete", ResourceType: "comment", BeforeID: first.NextBeforeID,
	}, e.cfg.SiteOrigin, ownerCookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	second := decodeJSON[admin.AuditPage](t, w)
	require.Len(t, second.Items, 1)
	assert.Equal(t, "audit-2", second.Items[0].RequestID)
}

func TestAdminAuditQueryOwnerJSONAndOriginGuards(t *testing.T) {
	e := newTestEnv(t)
	_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	_, userCookie := e.loginAs(22, "user")

	for _, tc := range []struct {
		name   string
		cookie *http.Cookie
		status int
	}{
		{name: "anonymous", status: http.StatusUnauthorized},
		{name: "non-owner", cookie: userCookie, status: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := e.do(http.MethodPost, "/api/admin/audit/query", admin.AuditQuery{}, tc.cookie)
			assert.Equal(t, tc.status, w.Code)
			assert.NotContains(t, w.Body.String(), `"items"`)
		})
	}

	w := e.doFrom(http.MethodPost, "/api/admin/audit/query", admin.AuditQuery{}, "https://evil.example", ownerCookie)
	assert.Equal(t, http.StatusForbidden, w.Code)

	req := httptest.NewRequest(http.MethodPost, "/api/admin/audit/query", strings.NewReader("{}"))
	req.Header.Set("Origin", e.cfg.PublicURL)
	req.Header.Set("Content-Type", "text/plain")
	req.AddCookie(ownerCookie)
	recorder := httptest.NewRecorder()
	e.router.ServeHTTP(recorder, req)
	assert.Equal(t, http.StatusForbidden, recorder.Code)
}
