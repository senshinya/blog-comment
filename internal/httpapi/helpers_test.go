package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/admin"
	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/comment"
	"github.com/senshinya/blog-comment/internal/config"
	"github.com/senshinya/blog-comment/internal/ratelimit"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

type testEnv struct {
	t        *testing.T
	router   *gin.Engine
	store    *store.Store
	cfg      *config.Config
	sessions *auth.Sessions
	github   *auth.GitHub
	comments *comment.Service
	admin    *admin.Service
	log      *slog.Logger
}

func testConfig() *config.Config {
	return &config.Config{
		SiteOrigin:         "https://blog.example.com",
		TrustedSiteOrigins: []string{"http://localhost:3000"},
		PublicURL:          "https://comment.example.com",
		OwnerGitHubID:      1000,
		SessionSecret:      []byte(strings.Repeat("s", 32)),
		CookieSameSite:     http.SameSiteLaxMode,
		Env:                "production",
		GitHubBaseURL:      "http://github.invalid",
		GitHubAPIBaseURL:   "http://api.github.invalid",
	}
}

// envOption 在建 Deps 时按需覆盖依赖。
type envOption func(*Deps)

func withReactLimiter(l *ratelimit.Limiter) envOption {
	return func(d *Deps) { d.ReactLimiter = l }
}

func withPreviewLimiter(l *ratelimit.Limiter) envOption {
	return func(d *Deps) { d.PreviewLimiter = l }
}

func withAvatarClient(client *http.Client) envOption {
	return func(d *Deps) { d.AvatarClient = client }
}

func withLogger(log *slog.Logger) envOption {
	return func(d *Deps) { d.Log = log }
}

func withAdminClock(startedAt time.Time, now func() time.Time) envOption {
	return func(d *Deps) {
		d.Admin.StartedAt = startedAt
		d.Admin.Now = now
	}
}

func newTestEnv(t *testing.T, opts ...envOption) *testEnv {
	t.Helper()
	st := storetest.Open(t)
	cfg := testConfig()
	sessions := auth.NewSessionsWithSameSite(st, false, cfg.CookieSameSite, cfg.OwnerGitHubID)
	gh := auth.NewGitHub(auth.GitHubConfig{
		ClientID: "id", ClientSecret: "secret",
		BaseURL: cfg.GitHubBaseURL, APIBaseURL: cfg.GitHubAPIBaseURL,
		PublicURL: cfg.PublicURL, SiteOrigin: cfg.SiteOrigin, SiteOrigins: cfg.SiteOrigins(), Secret: cfg.SessionSecret,
	}, st, sessions)
	svc := comment.NewService(st, comment.NopNotifier{}, cfg.OwnerGitHubID, cfg.PublicURL, cfg.SessionSecret)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	adminSvc := &admin.Service{Store: st, Version: "test", StartedAt: time.Now()}
	d := Deps{
		Cfg: cfg, Store: st, Sessions: sessions, GitHub: gh, Comments: svc,
		Admin: adminSvc, Log: log, Version: "test",
	}
	for _, o := range opts {
		o(&d)
	}
	r := NewRouter(d)
	return &testEnv{t: t, router: r, store: st, cfg: cfg, sessions: sessions, github: gh, comments: svc, admin: d.Admin, log: log}
}

// do 发请求：默认使用 SITE_ORIGIN；body 非 nil 时 JSON 编码并设 Content-Type。
func (e *testEnv) do(method, path string, body any, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	return e.doFrom(method, path, body, e.cfg.SiteOrigin, cookies...)
}

// doFrom 发请求并允许测试显式指定 Origin；空字符串表示不发送 Origin。
func (e *testEnv) doFrom(method, path string, body any, origin string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		require.NoError(e.t, err)
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	for _, ck := range cookies {
		if ck != nil {
			req.AddCookie(ck)
		}
	}
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	return w
}

// loginAs 直接造用户与会话，返回会话 cookie。githubID == cfg.OwnerGitHubID 即博主。
func (e *testEnv) loginAs(githubID int64, login string) (*store.User, *http.Cookie) {
	e.t.Helper()
	ctx := context.Background()
	u, err := e.store.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: githubID, Login: login, Name: login, AvatarURL: "https://a/" + login})
	require.NoError(e.t, err)
	raw, err := auth.NewToken()
	require.NoError(e.t, err)
	require.NoError(e.t, e.store.CreateSession(ctx, auth.HashToken(raw), u.ID, time.Now().Add(time.Hour)))
	return u, &http.Cookie{Name: auth.CookieName, Value: raw}
}

func decodeJSON[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v), w.Body.String())
	return v
}

func errCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	return decodeJSON[errorBody](t, w).Error.Code
}
