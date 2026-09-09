package translation

import (
	"context"
	"encoding/json"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLocalizationDefaultsFallbackCacheAndEdits(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	s := NewService(st, []byte(strings.Repeat("s", 32)))
	u, err := st.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: 1, Login: "owner"})
	require.NoError(t, err)
	p, err := st.UpsertPage(ctx, "/translation", "")
	require.NoError(t, err)
	c, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: p.ID, UserID: u.ID, BodyMD: "你好", BodyHTML: "<p>你好</p>"})
	require.NoError(t, err)
	inputs := []Input{{ID: c.ID, BodyHTML: c.BodyHTML}}
	views, err := s.Localize(ctx, inputs, "")
	require.NoError(t, err)
	assert.Equal(t, "zh", views[c.ID].RequestedLanguage)
	assert.Equal(t, "disabled", views[c.ID].TranslationStatus)
	assert.False(t, views[c.ID].IsMachineTranslated)
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		content, _ := json.Marshal(map[string]any{"source_language": "zh", "translations": map[string]string{"zh": "你好", "en": "**Hello** <script>bad()</script>", "jp": "こんにちは"}})
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"content": string(content)}}}})
	}))
	defer server.Close()
	key := "test-key"
	require.NoError(t, s.SaveSettings(ctx, u.ID, "config", SettingsInput{Enabled: true, BaseURL: server.URL, APIKey: &key, Model: "specified-model"}))
	views, err = s.Localize(ctx, inputs, "en")
	require.NoError(t, err)
	assert.Equal(t, "pending", views[c.ID].TranslationStatus)
	assert.Equal(t, c.BodyHTML, views[c.ID].BodyHTML)
	worked, err := s.RunOnce(ctx)
	require.NoError(t, err)
	assert.True(t, worked)
	views, err = s.Localize(ctx, inputs, "en")
	require.NoError(t, err)
	assert.True(t, views[c.ID].IsMachineTranslated)
	assert.Equal(t, "en", views[c.ID].Language)
	assert.Contains(t, views[c.ID].BodyHTML, "<strong>Hello</strong>")
	assert.NotContains(t, views[c.ID].BodyHTML, "<script>")
	views, err = s.Localize(ctx, inputs, "")
	require.NoError(t, err)
	assert.Equal(t, "original", views[c.ID].TranslationStatus)
	assert.Equal(t, c.BodyHTML, views[c.ID].BodyHTML)
	assert.False(t, views[c.ID].IsMachineTranslated)
	views, err = s.Localize(ctx, inputs, "ja")
	require.NoError(t, err)
	assert.Equal(t, "jp", views[c.ID].Language)
	assert.Contains(t, views[c.ID].BodyHTML, "こんにちは")
	worked, err = s.RunOnce(ctx)
	require.NoError(t, err)
	assert.False(t, worked)
	assert.Equal(t, 1, calls)
	_, err = st.UpdateAdminCommentBody(ctx, c.ID, "再见", "<p>再见</p>")
	require.NoError(t, err)
	views, err = s.Localize(ctx, []Input{{ID: c.ID, BodyHTML: "<p>再见</p>"}}, "en")
	require.NoError(t, err)
	assert.Equal(t, "pending", views[c.ID].TranslationStatus)
	assert.False(t, views[c.ID].IsMachineTranslated)
	_, err = s.Localize(ctx, inputs, "fr")
	require.Error(t, err)
}

func TestDisablingTranslationReturnsOriginalEvenWhenCached(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	s := NewService(st, []byte(strings.Repeat("s", 32)))
	u, err := st.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: 1, Login: "owner"})
	require.NoError(t, err)
	p, err := st.UpsertPage(ctx, "/disabled", "")
	require.NoError(t, err)
	c, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: p.ID, UserID: u.ID, BodyMD: "Hello", BodyHTML: "<p>Hello</p>"})
	require.NoError(t, err)
	require.NoError(t, st.QueueCommentTranslations(ctx, []int64{c.ID}))
	job, err := st.ClaimCommentTranslation(ctx, time.Now().Add(time.Second), time.Now().Add(time.Minute), "lease")
	require.NoError(t, err)
	require.NotNil(t, job)
	_, err = st.FinishCommentTranslation(ctx, *job, "en", map[string]string{"zh": "<p>你好</p>"})
	require.NoError(t, err)
	views, err := s.Localize(ctx, []Input{{ID: c.ID, BodyHTML: c.BodyHTML}}, "zh")
	require.NoError(t, err)
	assert.Equal(t, c.BodyHTML, views[c.ID].BodyHTML)
	assert.False(t, views[c.ID].IsMachineTranslated)
	assert.Equal(t, "disabled", views[c.ID].TranslationStatus)
}

func TestWorkerClaimsWithCurrentConfigurationSnapshot(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	s := NewService(st, []byte(strings.Repeat("s", 32)))
	u, err := st.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: 1, Login: "owner"})
	require.NoError(t, err)
	p, err := st.UpsertPage(ctx, "/model-change", "")
	require.NoError(t, err)
	c, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: p.ID, UserID: u.ID, BodyMD: "Hello", BodyHTML: "Hello"})
	require.NoError(t, err)
	models := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		models <- req.Model
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"source_language\":\"en\",\"translations\":{\"zh\":\"你好\",\"en\":\"Hello\",\"jp\":\"こんにちは\"}}"}}]}`))
	}))
	defer server.Close()
	key := "key"
	require.NoError(t, s.SaveSettings(ctx, u.ID, "initial", SettingsInput{Enabled: true, BaseURL: server.URL, Model: "old-model", APIKey: &key}))
	require.NoError(t, st.QueueCommentTranslations(ctx, []int64{c.ID}))
	done := make(chan error, 1)
	err = st.Tx(ctx, func(tx *store.Store) error {
		cfg, err := tx.LockTranslationSettings(ctx)
		if err != nil {
			return err
		}
		if err := tx.RestartCommentTranslations(ctx); err != nil {
			return err
		}
		go func() { _, err := s.RunOnce(ctx); done <- err }()
		require.Eventually(t, func() bool {
			var count int
			err := st.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'`).Scan(&count)
			return err == nil && count > 0
		}, time.Second, 10*time.Millisecond)
		cfg.Model = "new-model"
		return tx.SaveTranslationSettings(ctx, cfg)
	})
	require.NoError(t, err)
	require.NoError(t, <-done)
	assert.Equal(t, "new-model", <-models)
}
