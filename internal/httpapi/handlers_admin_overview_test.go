package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/admin"
	"github.com/senshinya/blog-comment/internal/store"
)

func TestAdminOverviewOwnerOnlyAndSafe(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	e := newTestEnv(t, withAdminClock(now.Add(-2*time.Minute), func() time.Time { return now }))
	owner, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	user, userCookie := e.loginAs(22, "user")
	_, err := e.store.BanUser(context.Background(), user.ID, "spam")
	require.NoError(t, err)
	page, err := e.store.UpsertPage(context.Background(), "/post", "Post")
	require.NoError(t, err)
	oldAt := now.Add(-24*time.Hour - time.Second)
	recentAt := now.Add(-time.Hour)
	_, err = e.store.InsertComment(context.Background(), store.InsertCommentParams{
		PageID: page.ID, UserID: owner.ID, BodyMD: "old", BodyHTML: "<p>old</p>", CreatedAt: &oldAt,
	})
	require.NoError(t, err)
	_, err = e.store.InsertComment(context.Background(), store.InsertCommentParams{
		PageID: page.ID, UserID: user.ID, BodyMD: "recent", BodyHTML: "<p>recent</p>", CreatedAt: &recentAt,
	})
	require.NoError(t, err)
	deleted, err := e.store.InsertComment(context.Background(), store.InsertCommentParams{
		PageID: page.ID, UserID: owner.ID, BodyMD: "deleted", BodyHTML: "<p>deleted</p>", CreatedAt: &recentAt,
	})
	require.NoError(t, err)
	require.NoError(t, e.store.SoftDeleteComment(context.Background(), deleted.ID))

	oldestPending := now.Add(-2 * time.Hour)
	for _, email := range []store.EnqueueEmailParams{
		{ToEmail: "oldest@example.com", Subject: "pending", BodyText: "x", BodyHTML: "x", Kind: "reply", NextAttemptAt: oldestPending},
		{ToEmail: "newer@example.com", Subject: "pending", BodyText: "x", BodyHTML: "x", Kind: "reply", NextAttemptAt: now.Add(-time.Hour)},
		{ToEmail: "dead@example.com", Subject: "dead", BodyText: "x", BodyHTML: "x", Kind: "reply", NextAttemptAt: now.Add(-3 * time.Hour)},
	} {
		inserted, enqueueErr := e.store.EnqueueEmail(context.Background(), email)
		require.NoError(t, enqueueErr)
		require.True(t, inserted)
	}
	claimed, err := e.store.ClaimPendingEmails(context.Background(), now, 10)
	require.NoError(t, err)
	for _, email := range claimed {
		if email.ToEmail == "dead@example.com" {
			require.NoError(t, e.store.MarkEmailFailed(context.Background(), email.ID, "raw secret", now, true))
		}
	}

	job, err := e.store.CreateAdminJob(context.Background(), store.CreateAdminJobParams{
		Kind: "rerender", RequestedBy: owner.ID,
		Params: map[string]any{"token": "job-secret-http", "email": "hidden-http@example.com"},
	})
	require.NoError(t, err)
	resourceID := "1"
	require.NoError(t, e.store.InsertAdminAudit(context.Background(), store.AdminAudit{
		ActorUserID: owner.ID, Action: "comment.delete", ResourceType: "comment", ResourceID: &resourceID,
		Outcome: "succeeded", RequestID: "overview-request",
		Metadata: map[string]any{"email": "audit-http@example.com", "body": "secret comment body"},
	}))

	w := e.do(http.MethodGet, "/api/admin/overview", nil, ownerCookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	body := decodeJSON[admin.Overview](t, w)
	assert.Equal(t, "test", body.Version)
	assert.Equal(t, int64(120), body.UptimeSeconds)
	assert.Equal(t, int64(3), body.Comments.Total)
	assert.Equal(t, int64(2), body.Comments.Recent)
	assert.Equal(t, int64(1), body.Comments.Deleted)
	assert.Equal(t, int64(2), body.Users.Total)
	assert.Equal(t, int64(1), body.Users.Banned)
	assert.Equal(t, int64(2), body.Users.RecentActive)
	assert.Equal(t, int64(2), body.Mail.Pending)
	assert.Equal(t, int64(1), body.Mail.Dead)
	require.NotNil(t, body.Mail.OldestPendingAt)
	assert.WithinDuration(t, oldestPending, *body.Mail.OldestPendingAt, time.Second)
	require.NotNil(t, body.LatestJob)
	assert.Equal(t, job.ID, body.LatestJob.ID)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	for _, secret := range []string{"job-secret-http", "hidden-http@example.com", "audit-http@example.com", "secret comment body"} {
		assert.NotContains(t, w.Body.String(), secret)
	}
	assert.NotContains(t, strings.ToLower(w.Body.String()), "error_summary")

	for _, tc := range []struct {
		name   string
		cookie *http.Cookie
		status int
	}{
		{name: "anonymous", status: http.StatusUnauthorized},
		{name: "non-owner", cookie: userCookie, status: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := e.do(http.MethodGet, "/api/admin/overview", nil, tc.cookie)
			assert.Equal(t, tc.status, w.Code)
			var response map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
			_, hasCounts := response["comments"]
			assert.False(t, hasCounts)
		})
	}
}
