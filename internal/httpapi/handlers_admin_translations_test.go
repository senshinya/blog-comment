package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/senshinya/blog-comment/internal/admin"
	"github.com/senshinya/blog-comment/internal/markdown"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/translation"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type adminLanguageVersion struct {
	Language  string `json:"language"`
	Available bool   `json:"available"`
	Machine   bool   `json:"is_machine_translated"`
	HTML      string `json:"body_html"`
}

func TestAdminCommentLanguageVersions(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	u, owner := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	_, member := e.loginAs(23, "member")
	p, err := e.store.UpsertPage(ctx, "/versions", "")
	require.NoError(t, err)
	c, err := e.store.InsertComment(ctx, store.InsertCommentParams{PageID: p.ID, UserID: u.ID, BodyMD: "**Hello**", BodyHTML: "<p><strong>Hello</strong></p>"})
	require.NoError(t, err)
	query := func(status string) []adminLanguageVersion {
		t.Helper()
		w := e.doFrom(http.MethodPost, "/api/admin/comments/query", map[string]any{}, e.cfg.PublicURL, owner)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var page struct {
			Items []struct {
				BodyMD   string                 `json:"body_md"`
				Status   string                 `json:"translation_status"`
				Source   string                 `json:"source_language"`
				Versions []adminLanguageVersion `json:"translations"`
			} `json:"items"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
		require.Len(t, page.Items, 1)
		assert.Equal(t, c.BodyMD, page.Items[0].BodyMD)
		assert.Equal(t, status, page.Items[0].Status)
		require.Len(t, page.Items[0].Versions, 3)
		for i, lang := range []string{"zh", "en", "jp"} {
			assert.Equal(t, lang, page.Items[0].Versions[i].Language)
		}
		return page.Items[0].Versions
	}
	for _, version := range query("untranslated") {
		assert.False(t, version.Available)
		assert.Empty(t, version.HTML)
	}
	rows, err := e.store.GetCommentTranslations(ctx, []int64{c.ID})
	require.NoError(t, err)
	assert.Empty(t, rows, "admin reads must not enqueue translations")
	require.NoError(t, e.store.QueueCommentTranslations(ctx, []int64{c.ID}))
	query("pending")
	job, err := e.store.ClaimCommentTranslation(ctx, time.Now().Add(time.Second), time.Now().Add(time.Minute), "versions")
	require.NoError(t, err)
	require.NotNil(t, job)
	query("running")
	ok, err := e.store.FinishCommentTranslation(ctx, *job, "en", map[string]string{"zh": "<p>你好</p>", "en": "AI-rewritten original must not be used", "jp": "<p>こんにちは</p>"})
	require.NoError(t, err)
	require.True(t, ok)
	versions := query("ready") // Inspection works with automatic translation disabled.
	assert.Equal(t, "<p>你好</p>", versions[0].HTML)
	assert.True(t, versions[0].Machine)
	assert.Equal(t, c.BodyHTML, versions[1].HTML)
	assert.False(t, versions[1].Machine)
	assert.Equal(t, "<p>こんにちは</p>", versions[2].HTML)
	for _, version := range versions {
		assert.True(t, version.Available)
	}
	for _, origin := range []string{e.cfg.PublicURL, "http://localhost:3000"} {
		cookie := member
		if origin != e.cfg.PublicURL {
			cookie = owner
		}
		w := e.doFrom(http.MethodPost, "/api/admin/comments/query", map[string]any{}, origin, cookie)
		assert.Equal(t, http.StatusForbidden, w.Code)
	}
	// A renderer-only edit must hide the old cache too.
	c, err = e.store.UpdateAdminCommentBody(ctx, c.ID, c.BodyMD, "<p>new render</p>")
	require.NoError(t, err)
	for _, version := range query("untranslated") {
		assert.False(t, version.Available)
		assert.Empty(t, version.HTML)
	}
	require.NoError(t, e.store.QueueCommentTranslations(ctx, []int64{c.ID}))
	job, err = e.store.ClaimCommentTranslation(ctx, time.Now().Add(time.Second), time.Now().Add(time.Minute), "failed")
	require.NoError(t, err)
	require.NotNil(t, job)
	require.NoError(t, e.store.FailCommentTranslation(ctx, *job, time.Now().Add(time.Hour)))
	for _, version := range query("failed") {
		assert.False(t, version.Available)
	}
	require.NoError(t, e.store.SoftDeleteComment(ctx, c.ID))
	for _, version := range query("deleted") {
		assert.False(t, version.Available)
		assert.Empty(t, version.HTML)
	}
}

func TestAdminBulkTranslationRefresh(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	u, owner := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	_, member := e.loginAs(23, "member")
	p, err := e.store.UpsertPage(ctx, "/bulk-translation", "")
	require.NoError(t, err)
	var ids []int64
	for i := 0; i < 4; i++ {
		c, err := e.store.InsertComment(ctx, store.InsertCommentParams{PageID: p.ID, UserID: u.ID, BodyMD: "hello", BodyHTML: "<p>hello</p>"})
		require.NoError(t, err)
		ids = append(ids, c.ID)
	}
	require.NoError(t, e.store.SoftDeleteComment(ctx, ids[3]))
	path := "/api/admin/translation/refresh"
	w := e.doFrom(http.MethodPost, path, map[string]any{}, e.cfg.PublicURL, member)
	assert.Equal(t, http.StatusForbidden, w.Code)
	w = e.doFrom(http.MethodPost, path, map[string]any{}, "http://localhost:3000", owner)
	assert.Equal(t, http.StatusForbidden, w.Code)
	w = e.doFrom(http.MethodPost, path, map[string]any{}, e.cfg.PublicURL, owner)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	key := "key"
	svc := translation.NewService(e.store, e.cfg.SessionSecret)
	require.NoError(t, svc.SaveSettings(ctx, u.ID, "bulk-config", translation.SettingsInput{Enabled: true, BaseURL: "https://provider.example/v1", APIKey: &key, Model: "model"}))
	require.NoError(t, e.store.QueueCommentTranslations(ctx, ids[:2]))
	ready, err := e.store.ClaimCommentTranslation(ctx, time.Now().Add(time.Second), time.Now().Add(time.Minute), "ready")
	require.NoError(t, err)
	require.NotNil(t, ready)
	ok, err := e.store.FinishCommentTranslation(ctx, *ready, "en", map[string]string{"zh": "old", "en": "hello", "jp": "old"})
	require.NoError(t, err)
	require.True(t, ok)
	running, err := e.store.ClaimCommentTranslation(ctx, time.Now().Add(time.Second), time.Now().Add(time.Minute), "running")
	require.NoError(t, err)
	require.NotNil(t, running)
	// Invalid audit actor must roll back the entire refresh.
	_, err = e.admin.RefreshAllCommentTranslations(ctx, admin.Actor{UserID: 999999, Owner: true}, "rollback")
	require.Error(t, err)
	rows, err := e.store.GetCommentTranslations(ctx, ids)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	states := map[int64]string{}
	for _, row := range rows {
		states[row.CommentID] = row.Status
	}
	assert.Equal(t, "ready", states[ready.CommentID])
	assert.Equal(t, "running", states[running.CommentID])
	w = e.doFrom(http.MethodPost, path, map[string]any{}, e.cfg.PublicURL, owner)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	assert.JSONEq(t, `{"status":"pending","queued_count":3}`, w.Body.String())
	rows, err = e.store.GetCommentTranslations(ctx, ids)
	require.NoError(t, err)
	require.Len(t, rows, 3)
	for _, row := range rows {
		assert.Equal(t, "pending", row.Status)
		assert.Zero(t, row.Attempts)
		assert.Empty(t, row.Bodies)
		assert.Empty(t, row.LeaseToken)
	}
	ok, err = e.store.FinishCommentTranslation(ctx, *running, "en", map[string]string{"zh": "stale"})
	require.NoError(t, err)
	assert.False(t, ok)
	audits, err := e.store.QueryAdminAudit(ctx, store.AdminAuditQuery{Action: "translation.refresh_all", Limit: 10})
	require.NoError(t, err)
	require.Len(t, audits, 1)
	for _, id := range ids {
		c, err := e.store.GetComment(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, "hello", c.BodyMD)
		assert.Nil(t, c.EditedAt)
	}
}

func TestAdminTranslationVersionsUseSanitizedHTML(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	u, owner := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	p, err := e.store.UpsertPage(ctx, "/safe-versions", "")
	require.NoError(t, err)
	source := `**Hello** <img src=x onerror="alert(1)"><script>alert(2)</script>`
	originalHTML, err := markdown.Render(source)
	require.NoError(t, err)
	c, err := e.store.InsertComment(ctx, store.InsertCommentParams{PageID: p.ID, UserID: u.ID, BodyMD: source, BodyHTML: originalHTML})
	require.NoError(t, err)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		content, err := json.Marshal(translation.Output{SourceLanguage: "en", Translations: map[string]string{
			"zh": `**你好** <img src=x onerror="alert(3)"><script>alert(4)</script>`,
			"en": source,
			"jp": `**こんにちは** [click](javascript:alert(5))`,
		}})
		require.NoError(t, err)
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]string{"content": string(content)}}}}))
	}))
	defer upstream.Close()
	key := "test-key"
	svc := translation.NewService(e.store, e.cfg.SessionSecret)
	require.NoError(t, svc.SaveSettings(ctx, u.ID, "safe-config", translation.SettingsInput{Enabled: true, BaseURL: upstream.URL, APIKey: &key, Model: "model"}))
	require.NoError(t, e.store.QueueCommentTranslations(ctx, []int64{c.ID}))
	worked, err := svc.RunOnce(ctx)
	require.NoError(t, err)
	require.True(t, worked)
	w := e.doFrom(http.MethodPost, "/api/admin/comments/query", map[string]any{}, e.cfg.PublicURL, owner)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var page struct {
		Items []struct {
			BodyMD   string                 `json:"body_md"`
			Versions []adminLanguageVersion `json:"translations"`
		} `json:"items"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	require.Len(t, page.Items, 1)
	assert.Equal(t, source, page.Items[0].BodyMD, "original Markdown remains unchanged for textContent/editor")
	require.Len(t, page.Items[0].Versions, 3)
	for _, version := range page.Items[0].Versions {
		assert.True(t, version.Available)
		assert.Contains(t, version.HTML, "<strong>")
		for _, forbidden := range []string{"<script", "onerror=", "javascript:"} {
			assert.NotContains(t, version.HTML, forbidden)
		}
	}
}
