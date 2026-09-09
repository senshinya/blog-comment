package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTranslationsQueueFencesEditsAndExpiredLeases(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	u, err := st.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: 10, Login: "author"})
	require.NoError(t, err)
	p, err := st.UpsertPage(ctx, "/i18n", "i18n")
	require.NoError(t, err)
	c, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: p.ID, UserID: u.ID, BodyMD: "你好", BodyHTML: "<p>你好</p>"})
	require.NoError(t, err)
	ids := []int64{c.ID}
	now := time.Now().Add(time.Second)
	require.NoError(t, st.QueueCommentTranslations(ctx, ids))
	first, err := st.ClaimCommentTranslation(ctx, now, now.Add(time.Minute), "lease-1")
	require.NoError(t, err)
	require.NotNil(t, first)
	require.NoError(t, st.QueueCommentTranslations(ctx, ids))
	none, err := st.ClaimCommentTranslation(ctx, now, now.Add(time.Minute), "lease-2")
	require.NoError(t, err)
	assert.Nil(t, none)
	// A reclaimed lease must reject the previous worker's completion.
	second, err := st.ClaimCommentTranslation(ctx, now.Add(2*time.Minute), now.Add(3*time.Minute), "lease-2")
	require.NoError(t, err)
	require.NotNil(t, second)
	ok, err := st.FinishCommentTranslation(ctx, *first, "zh", map[string]string{"en": "old"})
	require.NoError(t, err)
	assert.False(t, ok)
	ok, err = st.FinishCommentTranslation(ctx, *second, "zh", map[string]string{"en": "Hello"})
	require.NoError(t, err)
	assert.True(t, ok)
	records, err := st.GetCommentTranslations(ctx, ids)
	require.NoError(t, err)
	require.Len(t, records, 1)
	assert.Equal(t, "ready", records[0].Status)
	_, err = st.UpdateAdminCommentBody(ctx, c.ID, "再见", "<p>再见</p>")
	require.NoError(t, err)
	records, err = st.GetCommentTranslations(ctx, ids)
	require.NoError(t, err)
	assert.Empty(t, records, "edited source invalidates cached translations immediately")
	require.NoError(t, st.QueueCommentTranslations(ctx, ids))
	next, err := st.ClaimCommentTranslation(ctx, now, now.Add(time.Minute), "lease-new")
	require.NoError(t, err)
	require.NotNil(t, next)
	assert.Equal(t, 1, next.Attempts)
	require.NoError(t, st.SoftDeleteComment(ctx, c.ID))
	ok, err = st.FinishCommentTranslation(ctx, *next, "zh", map[string]string{"en": "Goodbye"})
	require.NoError(t, err)
	assert.False(t, ok)
	records, err = st.GetCommentTranslations(ctx, ids)
	require.NoError(t, err)
	assert.Empty(t, records)
}

func TestTranslationsFailuresDoNotRetryOnEveryRead(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	u, err := st.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: 10, Login: "a"})
	require.NoError(t, err)
	p, err := st.UpsertPage(ctx, "/retry", "")
	require.NoError(t, err)
	c, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: p.ID, UserID: u.ID, BodyMD: "你好", BodyHTML: "你好"})
	require.NoError(t, err)
	now := time.Now().Add(time.Second)
	require.NoError(t, st.QueueCommentTranslations(ctx, []int64{c.ID}))
	for i := 0; i < 3; i++ {
		job, err := st.ClaimCommentTranslation(ctx, now, now.Add(time.Minute), "lease")
		require.NoError(t, err)
		require.NotNil(t, job)
		require.NoError(t, st.FailCommentTranslation(ctx, *job, now.Add(time.Minute)))
		require.NoError(t, st.QueueCommentTranslations(ctx, []int64{c.ID}))
		next, err := st.ClaimCommentTranslation(ctx, now, now.Add(time.Minute), "early")
		require.NoError(t, err)
		assert.Nil(t, next)
		now = now.Add(2 * time.Minute)
	}
	next, err := st.ClaimCommentTranslation(ctx, now, now.Add(time.Minute), "exhausted")
	require.NoError(t, err)
	assert.Nil(t, next)
}
