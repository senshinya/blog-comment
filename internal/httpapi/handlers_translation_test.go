package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/translation"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTranslationSettingsAndCheckOwnerOnly(t *testing.T) {
	e := newTestEnv(t)
	_, owner := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	_, user := e.loginAs(23, "user")
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		assert.Equal(t, "Bearer private-key", r.Header.Get("Authorization"))
		var req struct {
			Model string `json:"model"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		assert.Equal(t, "my-model", req.Model)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"private-key must stay secret"}}`))
	}))
	defer server.Close()
	config := map[string]any{"enabled": true, "base_url": server.URL, "api_key": "private-key", "model": "my-model"}
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		w := e.doFrom(method, "/api/admin/translation/config", config, e.cfg.PublicURL, user)
		assert.Equal(t, http.StatusForbidden, w.Code)
	}
	w := e.doFrom(http.MethodPut, "/api/admin/translation/config", config, e.cfg.PublicURL, owner)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.NotContains(t, w.Body.String(), "private-key")
	w = e.doFrom(http.MethodGet, "/api/admin/translation/config", nil, e.cfg.PublicURL, owner)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"has_api_key":true`)
	assert.NotContains(t, w.Body.String(), "private-key")
	w = e.doFrom(http.MethodPost, "/api/admin/translation/check", map[string]any{}, e.cfg.PublicURL, user)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Zero(t, calls)
	w = e.doFrom(http.MethodPost, "/api/admin/translation/check", map[string]any{}, "http://localhost:3000", owner)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Zero(t, calls)
	w = e.doFrom(http.MethodPost, "/api/admin/translation/check", map[string]any{}, e.cfg.PublicURL, owner)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"code":"authentication_failed"`)
	assert.NotContains(t, w.Body.String(), "private-key")
	assert.Equal(t, 1, calls)
}

func TestCommentLanguageHTTPDefaultMachineFlagsAndOriginalMarkdown(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	u, cookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	p, err := e.store.UpsertPage(ctx, "/i18n-http", "")
	require.NoError(t, err)
	c, err := e.store.InsertComment(ctx, store.InsertCommentParams{PageID: p.ID, UserID: u.ID, BodyMD: "Hello", BodyHTML: "<p>Hello</p>"})
	require.NoError(t, err)
	require.NoError(t, e.store.QueueCommentTranslations(ctx, []int64{c.ID}))
	// Use real queue and completion rules to prepare persisted translations.
	svc := translation.NewService(e.store, e.cfg.SessionSecret)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"source_language\":\"en\",\"translations\":{\"zh\":\"你好\",\"en\":\"Hello\",\"jp\":\"こんにちは\"}}"}}]}`))
	}))
	defer server.Close()
	key := "key"
	require.NoError(t, svc.SaveSettings(ctx, u.ID, "config", translation.SettingsInput{Enabled: true, BaseURL: server.URL, APIKey: &key, Model: "model"}))
	worked, err := svc.RunOnce(ctx)
	require.NoError(t, err)
	require.True(t, worked)
	for _, path := range []string{"/api/pages/thread?key=/i18n-http", fmt.Sprintf("/api/pages/thread/focus?key=/i18n-http&comment_id=%d", c.ID), "/api/comments/recent?limit=10"} {
		w := e.do(http.MethodGet, path, nil, cookie)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Contains(t, w.Body.String(), "你好")
		assert.Contains(t, w.Body.String(), `"is_machine_translated":true`)
		assert.Contains(t, w.Body.String(), `"requested_language":"zh"`)
		if !strings.Contains(path, "recent") {
			assert.Contains(t, w.Body.String(), `"body_md":"Hello"`)
		}
		w = e.do(http.MethodGet, path+"&lang=en", nil, cookie)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), `"is_machine_translated":false`)
		w = e.do(http.MethodGet, path+"&lang=jp", nil, cookie)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), "こんにちは")
		w = e.do(http.MethodGet, path+"&lang=de", nil, cookie)
		assert.Equal(t, http.StatusBadRequest, w.Code)
	}
	zh := e.do(http.MethodGet, "/api/comments/recent", nil)
	en := e.do(http.MethodGet, "/api/comments/recent?lang=en", nil)
	assert.NotEqual(t, zh.Header().Get("ETag"), en.Header().Get("ETag"))
}

func TestTranslationRefreshResetsCacheAndRequiresOwner(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	owner, cookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	_, member := e.loginAs(23, "member")
	p, err := e.store.UpsertPage(ctx, "/refresh-translation", "")
	require.NoError(t, err)
	c, err := e.store.InsertComment(ctx, store.InsertCommentParams{PageID: p.ID, UserID: owner.ID, BodyMD: "original", BodyHTML: "original"})
	require.NoError(t, err)
	path := fmt.Sprintf("/api/admin/comments/%d/translation/refresh", c.ID)
	w := e.doFrom(http.MethodPost, path, map[string]any{}, e.cfg.PublicURL, member)
	assert.Equal(t, http.StatusForbidden, w.Code)
	w = e.doFrom(http.MethodPost, path, map[string]any{}, e.cfg.PublicURL, cookie)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	key := "key"
	svc := translation.NewService(e.store, e.cfg.SessionSecret)
	require.NoError(t, svc.SaveSettings(ctx, owner.ID, "config", translation.SettingsInput{Enabled: true, BaseURL: "https://provider.example/v1", Model: "model", APIKey: &key}))
	require.NoError(t, e.store.QueueCommentTranslations(ctx, []int64{c.ID}))
	old, err := e.store.ClaimCommentTranslation(ctx, time.Now().Add(time.Second), time.Now().Add(time.Minute), "old-lease")
	require.NoError(t, err)
	require.NotNil(t, old)
	w = e.doFrom(http.MethodPost, path, map[string]any{}, e.cfg.PublicURL, cookie)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"status":"pending"`)
	ok, err := e.store.FinishCommentTranslation(ctx, *old, "en", map[string]string{"zh": "obsolete"})
	require.NoError(t, err)
	assert.False(t, ok)
	rows, err := e.store.GetCommentTranslations(ctx, []int64{c.ID})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "pending", rows[0].Status)
	assert.Zero(t, rows[0].Attempts)
	stored, err := e.store.GetComment(ctx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, "original", stored.BodyMD)
	assert.Nil(t, stored.EditedAt)
	audits, err := e.store.QueryAdminAudit(ctx, store.AdminAuditQuery{Action: "translation.refresh", Limit: 10})
	require.NoError(t, err)
	require.Len(t, audits, 1)
	require.NoError(t, e.store.SoftDeleteComment(ctx, c.ID))
	w = e.doFrom(http.MethodPost, path, map[string]any{}, e.cfg.PublicURL, cookie)
	assert.Equal(t, http.StatusConflict, w.Code)
	w = e.doFrom(http.MethodPost, "/api/admin/comments/99999/translation/refresh", map[string]any{}, e.cfg.PublicURL, cookie)
	assert.Equal(t, http.StatusNotFound, w.Code)
}
