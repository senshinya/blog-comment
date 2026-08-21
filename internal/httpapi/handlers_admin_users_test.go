package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/admin"
	"github.com/senshinya/blog-comment/internal/store"
)

func TestAdminUsersQueryReturnsFullEmailOnlyToOwner(t *testing.T) {
	e := newTestEnv(t)
	_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	target, targetCookie := e.loginAs(51, "email-target")
	email := "Full.Case@Example.COM"
	_, err := e.store.UpsertUserFromOAuth(context.Background(), store.UpsertUserParams{
		GitHubID: target.GitHubID, Login: target.Login, Name: target.Name,
		AvatarURL: "https://avatars.githubusercontent.com/u/51", Email: &email,
	})
	require.NoError(t, err)

	query := admin.UserQuery{Search: "full.case@example.com"}
	for _, tc := range []struct {
		name   string
		cookie *http.Cookie
		status int
	}{
		{name: "anonymous", status: http.StatusUnauthorized},
		{name: "non-owner", cookie: targetCookie, status: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := e.doFrom(http.MethodPost, "/api/admin/users/query", query, e.cfg.PublicURL, tc.cookie)
			assert.Equal(t, tc.status, w.Code)
			assert.NotContains(t, w.Body.String(), email)
			assert.NotContains(t, strings.ToLower(w.Body.String()), "full.case")
			assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		})
	}

	w := e.doFrom(http.MethodPost, "/api/admin/users/query", query, e.cfg.PublicURL, ownerCookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	page := decodeJSON[admin.UserPage](t, w)
	require.Len(t, page.Items, 1)
	assert.Equal(t, target.ID, page.Items[0].ID)
	require.NotNil(t, page.Items[0].Email)
	assert.Equal(t, email, *page.Items[0].Email)
	require.NotNil(t, page.Items[0].EmailSource)
	assert.Equal(t, "oauth", *page.Items[0].EmailSource)
	assert.True(t, page.Items[0].NotifyReplies)
	assert.Contains(t, w.Body.String(), `"email_source":"oauth"`)
	assert.Contains(t, w.Body.String(), `"notify_replies":true`)
	assert.Equal(t, "https://avatars.githubusercontent.com/u/51", page.Items[0].AvatarURL)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
}

func TestAdminUsersQueryOriginJSONAndSafeErrors(t *testing.T) {
	e := newTestEnv(t)
	_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	secretSearch := "private@example.com"

	for _, origin := range []string{e.cfg.PublicURL, e.cfg.SiteOrigin} {
		w := e.doFrom(http.MethodPost, "/api/admin/users/query", admin.UserQuery{Search: secretSearch}, origin, ownerCookie)
		assert.Equal(t, http.StatusOK, w.Code, origin)
	}
	for _, origin := range []string{"", "https://evil.example"} {
		w := e.doFrom(http.MethodPost, "/api/admin/users/query", admin.UserQuery{Search: secretSearch}, origin, ownerCookie)
		assert.Equal(t, http.StatusForbidden, w.Code, origin)
		assert.NotContains(t, w.Body.String(), secretSearch)
		assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	}

	req := httptest.NewRequest(http.MethodPost, "/api/admin/users/query", strings.NewReader("{"))
	req.Header.Set("Origin", e.cfg.PublicURL)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(ownerCookie)
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	req = httptest.NewRequest(http.MethodPost, "/api/admin/users/query", strings.NewReader(`{"search":"private@example.com"}`))
	req.Header.Set("Origin", e.cfg.PublicURL)
	req.Header.Set("Content-Type", "text/plain")
	req.AddCookie(ownerCookie)
	w = httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.NotContains(t, w.Body.String(), secretSearch)
}

func TestAdminBanHTTPUsesAdminServiceReturnsEmailAndHidesSensitiveErrors(t *testing.T) {
	e := newTestEnv(t)
	_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	target, targetCookie := e.loginAs(61, "ban-target")
	email := "Ban.Target@Example.COM"
	_, err := e.store.UpsertUserFromOAuth(context.Background(), store.UpsertUserParams{
		GitHubID: target.GitHubID, Login: target.Login, Name: target.Name,
		AvatarURL: "https://avatars.githubusercontent.com/u/61", Email: &email,
	})
	require.NoError(t, err)
	path := fmt.Sprintf("/api/admin/users/%d/ban", target.ID)
	reason := "private reason " + email

	for _, tc := range []struct {
		name   string
		cookie *http.Cookie
		status int
	}{
		{name: "anonymous", status: http.StatusUnauthorized},
		{name: "non-owner", cookie: targetCookie, status: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := e.doFrom(http.MethodPost, path, map[string]any{"reason": reason}, e.cfg.PublicURL, tc.cookie)
			assert.Equal(t, tc.status, w.Code)
			assert.NotContains(t, w.Body.String(), email)
			assert.NotContains(t, w.Body.String(), reason)
		})
	}

	w := e.doFrom(http.MethodPost, path, map[string]any{"reason": strings.Repeat("界", 501)}, e.cfg.PublicURL, ownerCookie)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.NotContains(t, w.Body.String(), "界界界")

	w = e.doFrom(http.MethodPost, path, map[string]any{"reason": reason, "delete_comments": false}, e.cfg.PublicURL, ownerCookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	view := decodeJSON[admin.UserEntry](t, w)
	require.NotNil(t, view.Email)
	assert.Equal(t, email, *view.Email)
	assert.NotNil(t, view.BannedAt)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))

	w = e.doFrom(http.MethodDelete, path, nil, e.cfg.PublicURL, ownerCookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	view = decodeJSON[admin.UserEntry](t, w)
	assert.Nil(t, view.BannedAt)
	require.NotNil(t, view.Email)
	assert.Equal(t, email, *view.Email)
}

func TestAdminUserLegacyListPaginatesBeyondOneHundred(t *testing.T) {
	e := newTestEnv(t)
	_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	for i := int64(1); i <= 101; i++ {
		user, _ := e.loginAs(7000+i, "banned-list-"+strconv.FormatInt(i, 10))
		_, err := e.store.BanUser(context.Background(), user.ID, "spam")
		require.NoError(t, err)
	}
	type legacyPage struct {
		Users        []admin.UserEntry `json:"users"`
		NextBeforeID int64             `json:"next_before_id"`
	}

	w := e.do(http.MethodGet, "/api/admin/bans", nil, ownerCookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	first := decodeJSON[legacyPage](t, w)
	require.Len(t, first.Users, 100)
	require.NotZero(t, first.NextBeforeID)

	w = e.do(http.MethodGet, "/api/admin/bans?before_id="+strconv.FormatInt(first.NextBeforeID, 10), nil, ownerCookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	last := decodeJSON[legacyPage](t, w)
	assert.Len(t, last.Users, 1)
	assert.Zero(t, last.NextBeforeID)
}
