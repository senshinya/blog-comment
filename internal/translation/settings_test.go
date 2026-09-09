package translation

import (
	"context"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
	"time"
)

func TestSettingsEncryptKeyPreserveItAndAudit(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	owner, err := st.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: 1, Login: "owner"})
	require.NoError(t, err)
	svc := NewService(st, []byte(strings.Repeat("s", 32)))
	key := "private-provider-key"
	input := SettingsInput{Enabled: true, BaseURL: "https://api.example.com/v1", Model: "chosen-model", APIKey: &key}
	require.NoError(t, svc.SaveSettings(ctx, owner.ID, "req-config", input))
	saved, err := svc.Settings(ctx)
	require.NoError(t, err)
	assert.True(t, saved.HasAPIKey)
	assert.Equal(t, "chosen-model", saved.Model)
	record, err := st.GetTranslationSettings(ctx)
	require.NoError(t, err)
	assert.NotContains(t, string(record.EncryptedAPIKey), key)
	clientCfg, enabled, err := svc.clientConfig(ctx)
	require.NoError(t, err)
	assert.True(t, enabled)
	assert.Equal(t, key, clientCfg.APIKey)
	input.APIKey = nil
	input.Model = "another-model"
	require.NoError(t, svc.SaveSettings(ctx, owner.ID, "req-config2", input))
	clientCfg, _, err = svc.clientConfig(ctx)
	require.NoError(t, err)
	assert.Equal(t, key, clientCfg.APIKey)
	assert.Equal(t, "another-model", clientCfg.Model)
	audits, err := st.QueryAdminAudit(ctx, store.AdminAuditQuery{ResourceType: "system", Limit: 10})
	require.NoError(t, err)
	require.Len(t, audits, 2)
	assert.Empty(t, audits[0].Metadata)
	// Audit failure rolls back settings too.
	input.Model = "rolled-back"
	require.Error(t, svc.SaveSettings(ctx, owner.ID+9999, "req-fail", input))
	saved, err = svc.Settings(ctx)
	require.NoError(t, err)
	assert.Equal(t, "another-model", saved.Model)
	_, _, err = NewService(st, []byte("wrong-secret")).clientConfig(ctx)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), key)
}

func TestSettingsChangeRetriesExhaustedJobsAndCanDisableAfterKeyRotation(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	secret := []byte(strings.Repeat("s", 32))
	svc := NewService(st, secret)
	owner, err := st.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: 1, Login: "owner"})
	require.NoError(t, err)
	p, err := st.UpsertPage(ctx, "/failed", "")
	require.NoError(t, err)
	c, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: p.ID, UserID: owner.ID, BodyMD: "Hello", BodyHTML: "Hello"})
	require.NoError(t, err)
	require.NoError(t, st.QueueCommentTranslations(ctx, []int64{c.ID}))
	var id int64
	require.NoError(t, st.QueryRow(ctx, `UPDATE comment_translations SET status='failed',attempts=3 WHERE comment_id=$1 RETURNING comment_id`, c.ID).Scan(&id))
	key := "fixed-key"
	input := SettingsInput{Enabled: true, BaseURL: "https://example.com/v1", Model: "fixed-model", APIKey: &key}
	require.NoError(t, svc.SaveSettings(ctx, owner.ID, "req-fixed", input))
	records, err := st.GetCommentTranslations(ctx, []int64{c.ID})
	require.NoError(t, err)
	require.Len(t, records, 1)
	assert.Equal(t, 0, records[0].Attempts)
	assert.Equal(t, "pending", records[0].Status)
	input.Enabled = false
	input.APIKey = nil
	require.NoError(t, NewService(st, []byte("rotated-secret")).SaveSettings(ctx, owner.ID, "req-disable", input))
}

func TestSettingsConcurrentSaveWithoutKeyPreservesLatestKey(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	svc := NewService(st, []byte(strings.Repeat("s", 32)))
	owner, err := st.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: 1, Login: "owner"})
	require.NoError(t, err)
	key := "old-key"
	input := SettingsInput{Enabled: true, BaseURL: "https://example.com/v1", Model: "model", APIKey: &key}
	require.NoError(t, svc.SaveSettings(ctx, owner.ID, "initial", input))
	replacement, err := svc.encrypt("new-key")
	require.NoError(t, err)
	saved := make(chan error, 1)
	err = st.Tx(ctx, func(tx *store.Store) error {
		cfg, err := tx.LockTranslationSettings(ctx)
		if err != nil {
			return err
		}
		input.APIKey = nil
		input.Model = "changed-model"
		go func() { saved <- svc.SaveSettings(ctx, owner.ID, "concurrent", input) }()
		require.Eventually(t, func() bool {
			var count int
			err := st.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'`).Scan(&count)
			return err == nil && count > 0
		}, time.Second, 10*time.Millisecond)
		cfg.EncryptedAPIKey = replacement
		return tx.SaveTranslationSettings(ctx, cfg)
	})
	require.NoError(t, err)
	require.NoError(t, <-saved)
	cfg, _, err := svc.clientConfig(ctx)
	require.NoError(t, err)
	assert.Equal(t, "new-key", cfg.APIKey)
	assert.Equal(t, "changed-model", cfg.Model)
}
