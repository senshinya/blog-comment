package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/admin"
	"github.com/senshinya/blog-comment/internal/store"
)

func TestAdminJobHTTPCreateGetQueryCancelAndRetry(t *testing.T) {
	e := newTestEnv(t)
	e.admin.GitHubTokenAvailable = true
	owner, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")

	dryRequest := admin.ImportJobRequest{
		Repo: " owner/repo ", Categories: []string{" Memos ", "Memos", " Announcements "}, DryRun: true,
	}
	w := e.doFrom(http.MethodPost, "/api/admin/jobs/import", dryRequest, e.cfg.PublicURL, ownerCookie)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	dry := decodeJSON[admin.JobView](t, w)
	assert.Equal(t, "owner/repo", dry.Params["repo"])
	assert.Equal(t, []any{"Memos", "Announcements"}, dry.Params["categories"])
	assert.Equal(t, owner.ID, mustStoredJob(t, e, dry.ID).RequestedBy)

	w = e.do(http.MethodGet, fmt.Sprintf("/api/admin/jobs/%d", dry.ID), nil, ownerCookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, dry.ID, decodeJSON[admin.JobView](t, w).ID)
	w = e.doFrom(http.MethodPost, "/api/admin/jobs/query", admin.JobQuery{Kind: "import_giscus", Status: "queued"}, e.cfg.SiteOrigin, ownerCookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	query := decodeJSON[admin.JobPage](t, w)
	require.Len(t, query.Items, 1)
	assert.Equal(t, dry.ID, query.Items[0].ID)

	w = e.doFrom(http.MethodPost, "/api/admin/jobs/rerender", admin.RerenderJobRequest{Batch: 500}, e.cfg.PublicURL, ownerCookie)
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, "conflict", errCode(t, w))
	w = e.doFrom(http.MethodPost, fmt.Sprintf("/api/admin/jobs/%d/cancel", dry.ID), nil, e.cfg.PublicURL, ownerCookie)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())

	w = e.doFrom(http.MethodPost, fmt.Sprintf("/api/admin/jobs/%d/retry", dry.ID), nil, e.cfg.PublicURL, ownerCookie)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	retried := decodeJSON[admin.JobView](t, w)
	require.NotNil(t, retried.RetryOf)
	assert.Equal(t, dry.ID, *retried.RetryOf)
	w = e.doFrom(http.MethodPost, fmt.Sprintf("/api/admin/jobs/%d/retry", retried.ID), nil, e.cfg.PublicURL, ownerCookie)
	assert.Equal(t, http.StatusConflict, w.Code)
	w = e.doFrom(http.MethodPost, fmt.Sprintf("/api/admin/jobs/%d/cancel", retried.ID), nil, e.cfg.PublicURL, ownerCookie)
	require.Equal(t, http.StatusAccepted, w.Code)

	w = e.doFrom(http.MethodPost, "/api/admin/jobs/rerender", admin.RerenderJobRequest{Batch: 10_000}, e.cfg.SiteOrigin, ownerCookie)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	rerender := decodeJSON[admin.JobView](t, w)
	assert.Equal(t, "rerender", rerender.Kind)
	assert.EqualValues(t, 10_000, rerender.Params["batch"])
	w = e.doFrom(http.MethodPost, fmt.Sprintf("/api/admin/jobs/%d/cancel", rerender.ID), nil, e.cfg.PublicURL, ownerCookie)
	require.Equal(t, http.StatusAccepted, w.Code)

	w = e.do(http.MethodGet, "/api/admin/jobs/not-an-id", nil, ownerCookie)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	w = e.do(http.MethodGet, "/api/admin/jobs/999999", nil, ownerCookie)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestAdminJobHTTPRequiresOwnerExactOriginAndJSONWithoutLeakingInputs(t *testing.T) {
	e := newTestEnv(t)
	_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	_, memberCookie := e.loginAs(2000, "member")
	secret := "HTTP-SECRET-TOKEN recipient@example.com private-body search-fixture"
	path := "/api/admin/jobs/import"
	body := admin.ImportJobRequest{Repo: "owner/" + secret, Categories: []string{"Memos"}, DryRun: true}

	for _, tc := range []struct {
		name   string
		cookie *http.Cookie
		status int
	}{
		{name: "anonymous", status: http.StatusUnauthorized},
		{name: "non-owner", cookie: memberCookie, status: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := e.doFrom(http.MethodPost, path, body, e.cfg.PublicURL, tc.cookie)
			assert.Equal(t, tc.status, w.Code)
			assert.NotContains(t, w.Body.String(), secret)
		})
	}

	for _, origin := range []string{"", "https://evil.example", e.cfg.PublicURL + ".evil"} {
		w := e.doFrom(http.MethodPost, path, body, origin, ownerCookie)
		assert.Equal(t, http.StatusForbidden, w.Code)
		assert.NotContains(t, w.Body.String(), secret)
	}
	for _, origin := range []string{e.cfg.PublicURL, e.cfg.SiteOrigin} {
		w := e.doFrom(http.MethodPost, "/api/admin/jobs/rerender", admin.RerenderJobRequest{Batch: 0}, origin, ownerCookie)
		assert.Equal(t, http.StatusBadRequest, w.Code, origin)
	}

	plainReq := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"repo":"owner/repo","categories":["Memos"],"dry_run":true}`))
	plainReq.Header.Set("Origin", e.cfg.PublicURL)
	plainReq.Header.Set("Content-Type", "text/plain")
	plainReq.AddCookie(ownerCookie)
	plainW := httptest.NewRecorder()
	e.router.ServeHTTP(plainW, plainReq)
	assert.Equal(t, http.StatusForbidden, plainW.Code)

	badJSON := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{"))
	badJSON.Header.Set("Origin", e.cfg.PublicURL)
	badJSON.Header.Set("Content-Type", "application/json")
	badJSON.AddCookie(ownerCookie)
	badW := httptest.NewRecorder()
	e.router.ServeHTTP(badW, badJSON)
	assert.Equal(t, http.StatusBadRequest, badW.Code)

	w := e.doFrom(http.MethodPost, path, body, e.cfg.PublicURL, ownerCookie)
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.NotContains(t, w.Body.String(), secret)
	e.admin.GitHubTokenAvailable = false
	w = e.doFrom(http.MethodPost, path, admin.ImportJobRequest{Repo: "owner/repo", Categories: []string{"Memos"}, DryRun: true}, e.cfg.PublicURL, ownerCookie)
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.NotContains(t, w.Body.String(), secret)
}

func TestAdminJobHTTPSafeViewKeepsExpectedImportAndRerenderProgress(t *testing.T) {
	e := newTestEnv(t)
	owner, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	secret := "PROGRESS-SECRET-TOKEN recipient@example.com private-body search-fixture"
	importJob, err := e.store.CreateAdminJob(context.Background(), store.CreateAdminJobParams{
		Kind: "import_giscus", RequestedBy: owner.ID,
		Params: map[string]any{"repo": "owner/repo", "categories": []string{"Memos"}, "dry_run": true},
	})
	require.NoError(t, err)
	_, err = e.store.ClaimAdminJob(context.Background())
	require.NoError(t, err)
	importProgress := map[string]any{
		"mappings": []any{map[string]any{
			"phase": "mapping", "category": "Memos", "discussion_number": 7, "title": "Title", "page_key": "/memos/7", "outcome": "mapped",
		}},
		"categories": []any{map[string]any{
			"phase": "category", "category": "Memos", "outcome": "completed", "found": 1, "mapped": 1, "skipped": 0,
		}},
		"final": map[string]any{
			"phase": "summary", "outcome": "completed",
			"summary": map[string]any{
				"dry_run": true, "categories": []any{map[string]any{"name": "Memos", "found": 1, "mapped": 1, "skipped": 0}},
				"comments_new": 1, "comments_existing": 2, "users_new": 3, "emails_public": 4,
				"emails_commit": 5, "emails_none": 6, "reactions_new": 7,
			},
		},
		"omitted": 2, "token": secret,
	}
	require.NoError(t, e.store.UpdateAdminJobProgress(context.Background(), importJob.ID, importProgress))
	require.NoError(t, e.store.FinishAdminJob(context.Background(), importJob.ID, store.FinishAdminJobParams{
		Status: "succeeded", Result: importProgress,
	}))

	w := e.do(http.MethodGet, fmt.Sprintf("/api/admin/jobs/%d", importJob.ID), nil, ownerCookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"mappings"`)
	assert.Contains(t, w.Body.String(), `"comments_existing":2`)
	assert.Contains(t, w.Body.String(), `"reactions_new":7`)
	assert.NotContains(t, w.Body.String(), secret)

	rerender, err := e.store.CreateAdminJob(context.Background(), store.CreateAdminJobParams{
		Kind: "rerender", RequestedBy: owner.ID, Params: map[string]any{"batch": 500},
	})
	require.NoError(t, err)
	_, err = e.store.ClaimAdminJob(context.Background())
	require.NoError(t, err)
	require.NoError(t, e.store.UpdateAdminJobProgress(context.Background(), rerender.ID, map[string]any{
		"processed": 20, "updated": 10, "body": secret,
	}))
	w = e.do(http.MethodGet, fmt.Sprintf("/api/admin/jobs/%d", rerender.ID), nil, ownerCookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"processed":20`)
	assert.Contains(t, w.Body.String(), `"updated":10`)
	assert.NotContains(t, w.Body.String(), secret)
}

func mustStoredJob(t *testing.T, e *testEnv, id int64) *store.AdminJob {
	t.Helper()
	job, err := e.store.GetAdminJob(context.Background(), id)
	require.NoError(t, err)
	return job
}

func TestAdminJobHTTPCreateReturnsCommittedViewWhenWakeCancelsRequestContext(t *testing.T) {
	e := newTestEnv(t)
	_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	ctx, cancel := context.WithCancel(context.Background())
	e.admin.Wake = cancel
	body, err := json.Marshal(admin.RerenderJobRequest{Batch: 500})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/api/admin/jobs/rerender", strings.NewReader(string(body))).WithContext(ctx)
	req.Header.Set("Origin", e.cfg.PublicURL)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(ownerCookie)
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	view := decodeJSON[admin.JobView](t, w)
	stored, err := e.store.GetAdminJob(context.Background(), view.ID)
	require.NoError(t, err)
	assert.Equal(t, "queued", stored.Status)
	jobs, err := e.store.ListAdminJobs(context.Background(), 0, 10, "", "")
	require.NoError(t, err)
	assert.Len(t, jobs, 1)
}
