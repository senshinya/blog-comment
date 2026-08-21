package httpapi

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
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

func enqueueHTTPAdminOutbox(t *testing.T, e *testEnv, to, subject, status, raw string, now time.Time) int64 {
	t.Helper()
	inserted, err := e.store.EnqueueEmail(context.Background(), store.EnqueueEmailParams{
		ToEmail: to, Subject: subject, BodyText: "private body text", BodyHTML: "<p>private body html</p>",
		Kind: "reply", Headers: map[string]string{"Authorization": "private header"}, NextAttemptAt: now,
	})
	require.NoError(t, err)
	require.True(t, inserted)
	var id int64
	require.NoError(t, e.store.QueryRow(context.Background(), `
		UPDATE email_outbox
		SET status = $1, attempts = CASE WHEN $1 = 'dead' THEN 5 ELSE attempts END,
		    last_error = NULLIF($2, ''), created_at = $3
		WHERE id = (SELECT max(id) FROM email_outbox)
		RETURNING id`, status, raw, now).Scan(&id))
	return id
}

func TestAdminOutboxQueryHTTPIsOwnerOnlyNoStoreAndNeverLeaksSecrets(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	e := newTestEnv(t, withLogger(log))
	_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	_, userCookie := e.loginAs(2201, "ordinary")
	now := time.Date(2026, 8, 22, 11, 0, 0, 0, time.UTC)
	recipient := "Recipient.Full@Example.COM"
	raw := "535 Authentication failed for " + recipient + "\r\npassword=secret dsn=postgres://user:pass@db/private SMTP server text"
	id := enqueueHTTPAdminOutbox(t, e, recipient, "Safe subject", "dead", raw, now)
	query := admin.OutboxQuery{Search: "recipient.full@example.com", Status: "dead"}

	for _, tc := range []struct {
		name   string
		cookie *http.Cookie
		status int
	}{
		{name: "anonymous", status: http.StatusUnauthorized},
		{name: "non-owner", cookie: userCookie, status: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := e.doFrom(http.MethodPost, "/api/admin/outbox/query", query, e.cfg.PublicURL, tc.cookie)
			assert.Equal(t, tc.status, w.Code)
			assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
			for _, secret := range []string{recipient, raw, "password=secret", "postgres://", "Safe subject"} {
				assert.NotContains(t, w.Body.String(), secret)
			}
		})
	}

	for _, origin := range []string{e.cfg.PublicURL, e.cfg.SiteOrigin} {
		w := e.doFrom(http.MethodPost, "/api/admin/outbox/query", query, origin, ownerCookie)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		page := decodeJSON[admin.OutboxPage](t, w)
		require.Len(t, page.Items, 1)
		assert.Equal(t, id, page.Items[0].ID)
		assert.Equal(t, recipient, page.Items[0].ToEmail)
		assert.Equal(t, "authentication_failed", page.Items[0].ErrorClass)
		assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		for _, secret := range []string{raw, "password=secret", "postgres://", "private body text", "private body html", "private header", "body_text", "body_html", "last_error", "headers"} {
			assert.NotContains(t, w.Body.String(), secret)
		}
	}

	for _, origin := range []string{"", "https://evil.example"} {
		w := e.doFrom(http.MethodPost, "/api/admin/outbox/query", query, origin, ownerCookie)
		assert.Equal(t, http.StatusForbidden, w.Code)
		assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		assert.NotContains(t, w.Body.String(), recipient)
		assert.NotContains(t, w.Body.String(), raw)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/admin/outbox/query", strings.NewReader("{"))
	req.Header.Set("Origin", e.cfg.PublicURL)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(ownerCookie)
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.NotContains(t, w.Body.String(), recipient)
	assert.NotContains(t, w.Body.String(), raw)

	req = httptest.NewRequest(http.MethodPost, "/api/admin/outbox/query", strings.NewReader(`{"search":"recipient.full@example.com"}`))
	req.Header.Set("Origin", e.cfg.PublicURL)
	req.Header.Set("Content-Type", "text/plain")
	req.AddCookie(ownerCookie)
	w = httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.NotContains(t, w.Body.String(), recipient)
	assert.NotContains(t, w.Body.String(), raw)

	logText := logs.String()
	assert.NotContains(t, logText, "recipient.full@example.com", "POST search must not enter request URLs or request logs")
	assert.NotContains(t, logText, recipient)
	assert.NotContains(t, logText, raw)
	assert.NotContains(t, logText, "password=secret")
	assert.NotContains(t, logText, "postgres://")
}

func TestAdminOutboxCancelRetryHTTPStatesAuditOriginAndJSON(t *testing.T) {
	e := newTestEnv(t)
	owner, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	_, userCookie := e.loginAs(2202, "ordinary")
	now := time.Date(2026, 8, 22, 12, 0, 0, 0, time.UTC)
	raw := "dial tcp private@example.com:25 connection refused\r\npassword=secret dsn=postgres://user:pass@db/private SMTP server text"
	pendingID := enqueueHTTPAdminOutbox(t, e, "pending@example.com", "pending subject", "pending", "", now)
	deadID := enqueueHTTPAdminOutbox(t, e, "dead@example.com", "dead subject", "dead", raw, now)
	sentID := enqueueHTTPAdminOutbox(t, e, "sent@example.com", "sent subject", "sent", "", now)
	cancelledID := enqueueHTTPAdminOutbox(t, e, "cancelled@example.com", "cancelled subject", "cancelled", "", now)

	for _, tc := range []struct {
		name   string
		cookie *http.Cookie
		status int
	}{
		{name: "anonymous", status: http.StatusUnauthorized},
		{name: "non-owner", cookie: userCookie, status: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := e.doFrom(http.MethodPost, fmt.Sprintf("/api/admin/outbox/%d/cancel", pendingID), nil, e.cfg.PublicURL, tc.cookie)
			assert.Equal(t, tc.status, w.Code)
			for _, secret := range []string{"pending@example.com", raw, "password=secret", "postgres://"} {
				assert.NotContains(t, w.Body.String(), secret)
			}
		})
	}

	plainReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/admin/outbox/%d/cancel", pendingID), strings.NewReader("{}"))
	plainReq.Header.Set("Origin", e.cfg.PublicURL)
	plainReq.Header.Set("Content-Type", "text/plain")
	plainReq.AddCookie(ownerCookie)
	plainW := httptest.NewRecorder()
	e.router.ServeHTTP(plainW, plainReq)
	assert.Equal(t, http.StatusForbidden, plainW.Code)

	for _, origin := range []string{"", "https://evil.example"} {
		w := e.doFrom(http.MethodPost, fmt.Sprintf("/api/admin/outbox/%d/cancel", pendingID), nil, origin, ownerCookie)
		assert.Equal(t, http.StatusForbidden, w.Code)
	}

	w := e.doFrom(http.MethodPost, fmt.Sprintf("/api/admin/outbox/%d/cancel", pendingID), nil, e.cfg.PublicURL, ownerCookie)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	w = e.doFrom(http.MethodPost, fmt.Sprintf("/api/admin/outbox/%d/cancel", pendingID), nil, e.cfg.SiteOrigin, ownerCookie)
	assert.Equal(t, http.StatusConflict, w.Code)
	w = e.doFrom(http.MethodPost, fmt.Sprintf("/api/admin/outbox/%d/cancel", deadID), nil, e.cfg.PublicURL, ownerCookie)
	assert.Equal(t, http.StatusConflict, w.Code)
	w = e.doFrom(http.MethodPost, "/api/admin/outbox/999999/cancel", nil, e.cfg.PublicURL, ownerCookie)
	assert.Equal(t, http.StatusNotFound, w.Code)
	w = e.doFrom(http.MethodPost, "/api/admin/outbox/not-an-id/cancel", nil, e.cfg.PublicURL, ownerCookie)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	w = e.doFrom(http.MethodPost, fmt.Sprintf("/api/admin/outbox/%d/retry", deadID), nil, e.cfg.PublicURL, ownerCookie)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	w = e.doFrom(http.MethodPost, fmt.Sprintf("/api/admin/outbox/%d/retry", deadID), nil, e.cfg.PublicURL, ownerCookie)
	assert.Equal(t, http.StatusConflict, w.Code)
	w = e.doFrom(http.MethodPost, fmt.Sprintf("/api/admin/outbox/%d/retry", sentID), nil, e.cfg.PublicURL, ownerCookie)
	assert.Equal(t, http.StatusConflict, w.Code)
	w = e.doFrom(http.MethodPost, fmt.Sprintf("/api/admin/outbox/%d/retry", cancelledID), nil, e.cfg.PublicURL, ownerCookie)
	assert.Equal(t, http.StatusConflict, w.Code)
	w = e.doFrom(http.MethodPost, "/api/admin/outbox/999999/retry", nil, e.cfg.PublicURL, ownerCookie)
	assert.Equal(t, http.StatusNotFound, w.Code)
	for _, secret := range []string{"dead@example.com", raw, "password=secret", "postgres://", "SMTP server text"} {
		assert.NotContains(t, w.Body.String(), secret)
	}

	audits, err := e.store.QueryAdminAudit(context.Background(), store.AdminAuditQuery{ResourceType: "outbox", Limit: 10})
	require.NoError(t, err)
	require.Len(t, audits, 2)
	assert.Equal(t, owner.ID, audits[0].ActorUserID)
	assert.Equal(t, "outbox.retry", audits[0].Action)
	assert.Equal(t, "connection_failed", audits[0].Metadata["error_class"])
	assert.Equal(t, "outbox.cancel", audits[1].Action)
}
