package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/store"
)

func TestRecentComments_PublicCacheSafeProjectionAndETag(t *testing.T) {
	e := newTestEnv(t)
	user, validCookie := e.loginAs(8220, "recent-author")
	ctx := context.Background()
	page, err := e.store.UpsertPage(ctx, "/recent-public", "Recent public")
	require.NoError(t, err)
	commentRow, err := e.store.InsertComment(ctx, store.InsertCommentParams{
		PageID: page.ID, UserID: user.ID, BodyMD: "private markdown", BodyHTML: "<p>safe html</p>",
	})
	require.NoError(t, err)
	e.sessions.Now = func() time.Time { return time.Now().Add(30 * time.Minute) }

	w := e.doFrom(http.MethodGet, "/api/comments/recent?limit=1", nil, e.cfg.TrustedSiteOrigins[0], validCookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "public, max-age=30, stale-while-revalidate=60", w.Header().Get("Cache-Control"))
	etag := w.Header().Get("ETag")
	assert.NotEmpty(t, etag)
	assert.Equal(t, e.cfg.TrustedSiteOrigins[0], w.Header().Get("Access-Control-Allow-Origin"))
	assert.Empty(t, w.Header().Get("Access-Control-Allow-Credentials"))
	assert.Contains(t, w.Header().Values("Vary"), "Origin")
	assert.Empty(t, w.Header().Values("Set-Cookie"), "公开路由不得读取或续期会话")
	assert.Empty(t, w.Header().Get("X-Request-ID"), "公开缓存响应不得缓存请求级追踪 ID")
	assert.Equal(t, "ETag", w.Header().Get("Access-Control-Expose-Headers"))
	body := w.Body.String()
	assert.Contains(t, body, `"id":`+strconv.FormatInt(commentRow.ID, 10))
	assert.Contains(t, body, `"avatar_url":"https://comment.example.com/avatar/`)
	for _, forbidden := range []string{"private markdown", "body_md", "email", "can_edit", "viewer_reactions", "banned"} {
		assert.NotContains(t, body, forbidden)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/comments/recent?limit=1", nil)
	req.Header.Set("Origin", e.cfg.TrustedSiteOrigins[0])
	req.Header.Set("If-None-Match", etag)
	req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: "forged"})
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusNotModified, rec.Code)
	assert.Empty(t, rec.Body.String())
	assert.Equal(t, etag, rec.Header().Get("ETag"))
	assert.Empty(t, rec.Header().Values("Set-Cookie"))
	assert.Empty(t, rec.Header().Get("X-Request-ID"))
}

func TestPublicCountsCache_IsSessionlessAndOriginExact(t *testing.T) {
	e := newTestEnv(t)
	user, cookie := e.loginAs(8221, "counts-author")
	page, err := e.store.UpsertPage(context.Background(), "/counts-cache", "")
	require.NoError(t, err)
	_, err = e.store.InsertComment(context.Background(), store.InsertCommentParams{
		PageID: page.ID, UserID: user.ID, BodyMD: "x", BodyHTML: "x",
	})
	require.NoError(t, err)

	w := e.doFrom(http.MethodGet, "/api/pages/counts?key=/counts-cache", nil, e.cfg.SiteOrigin, cookie)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "public, max-age=30, stale-while-revalidate=60", w.Header().Get("Cache-Control"))
	assert.NotEmpty(t, w.Header().Get("ETag"))
	assert.Empty(t, w.Header().Get("Access-Control-Allow-Credentials"))
	assert.Empty(t, w.Header().Values("Set-Cookie"))
	assert.Empty(t, w.Header().Get("X-Request-ID"))

	w = e.doFrom(http.MethodGet, "/api/pages/counts?key=/counts-cache", nil, "https://evil.example", cookie)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
	assert.Empty(t, w.Header().Get("Access-Control-Allow-Credentials"))
	assert.Empty(t, w.Header().Values("Set-Cookie"))
}

func TestPublicReadsIgnoreValidExpiredAndForgedSessions(t *testing.T) {
	e := newTestEnv(t)
	_, valid := e.loginAs(8222, "public-cookie")
	for _, tc := range []struct {
		name   string
		cookie *http.Cookie
		now    time.Time
	}{
		{"valid", valid, time.Now()},
		{"expired", valid, time.Now().Add(365 * 24 * time.Hour)},
		{"forged", &http.Cookie{Name: auth.CookieName, Value: "forged"}, time.Now()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e.sessions.Now = func() time.Time { return tc.now }
			for _, path := range []string{"/api/pages/counts?key=/none", "/api/comments/recent?limit=1"} {
				w := e.doFrom(http.MethodGet, path, nil, e.cfg.SiteOrigin, tc.cookie)
				require.Equal(t, http.StatusOK, w.Code, "%s: %s", path, w.Body.String())
				assert.Empty(t, w.Header().Values("Set-Cookie"), path)
				assert.Empty(t, w.Header().Get("X-Request-ID"), path)
			}
		})
	}
}
