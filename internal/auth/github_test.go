package auth_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

type fakeGitHubOptions struct {
	userID       int64
	tokenFailure string
	userFailure  string
	emailFailure string
}

type fakeGitHubServer struct {
	*httptest.Server
	tokenCalls atomic.Int64
	userCalls  atomic.Int64
	emailCalls atomic.Int64
}

func fakeGitHub(t *testing.T, opts fakeGitHubOptions) *fakeGitHubServer {
	if opts.userID == 0 {
		opts.userID = 4242
	}
	fake := &fakeGitHubServer{}
	mux := http.NewServeMux()
	mux.HandleFunc("/login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		fake.tokenCalls.Add(1)
		assert.NoError(t, r.ParseForm()) // handler 跑在 server goroutine 里，不能用 require
		if opts.tokenFailure != "" {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, opts.tokenFailure)
			return
		}
		if r.Form.Get("code") != "good-code" {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"bad_verification_code"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"access_token":"tok-123","token_type":"bearer","scope":"user:email"}`)
	})
	mux.HandleFunc("/user", func(w http.ResponseWriter, r *http.Request) {
		fake.userCalls.Add(1)
		assert.Equal(t, "Bearer tok-123", r.Header.Get("Authorization"))
		if opts.userFailure != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprint(w, opts.userFailure)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":%d,"login":"octo","name":"Octo Cat","avatar_url":"https://avatars.githubusercontent.com/u/4242"}`, opts.userID)
	})
	mux.HandleFunc("/user/emails", func(w http.ResponseWriter, r *http.Request) {
		fake.emailCalls.Add(1)
		if opts.emailFailure != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprint(w, opts.emailFailure)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"email":"secondary@x.com","primary":false,"verified":true},{"email":"octo@x.com","primary":true,"verified":true}]`)
	})
	fake.Server = httptest.NewServer(mux)
	t.Cleanup(fake.Close)
	return fake
}

type oauthEnv struct {
	store  *store.Store
	router *gin.Engine
	gh     *fakeGitHubServer
	github *auth.GitHub
	logs   *bytes.Buffer
}

func newOAuthEnv(t *testing.T) *oauthEnv {
	return newOAuthEnvWithOptions(t, fakeGitHubOptions{})
}

func newOAuthEnvWithOptions(t *testing.T, opts fakeGitHubOptions) *oauthEnv {
	st := storetest.Open(t)
	gh := fakeGitHub(t, opts)
	logs := &bytes.Buffer{}
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	sessions := auth.NewSessions(st, false, 4242)
	g := auth.NewGitHub(auth.GitHubConfig{
		ClientID: "cid", ClientSecret: "csec",
		BaseURL: gh.URL, APIBaseURL: gh.URL,
		PublicURL: "https://comment.example.com", SiteOrigin: "https://blog.example.com",
		SiteOrigins:   []string{"https://blog.example.com", "http://localhost:3000"},
		Secret:        []byte(strings.Repeat("k", 32)),
		OwnerGitHubID: 4242, Logger: logger,
	}, st, sessions)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/auth/github/login", g.Login)
	r.GET("/admin/login", g.AdminLogin)
	r.GET("/auth/github/callback", g.Callback)
	return &oauthEnv{store: st, router: r, gh: gh, github: g, logs: logs}
}

// startLogin 发起登录，返回 GitHub 授权 URL 的 query 与 state cookie。
func (e *oauthEnv) startLogin(t *testing.T, returnTo string) (url.Values, *http.Cookie) {
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, httptest.NewRequest("GET", "/auth/github/login?return_to="+url.QueryEscape(returnTo), nil))
	require.Equal(t, http.StatusFound, w.Code)
	loc, err := url.Parse(w.Header().Get("Location"))
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(loc.String(), e.gh.URL+"/login/oauth/authorize"))
	ck := cookieNamed(w, "oauth_state")
	require.NotNil(t, ck)
	assert.True(t, ck.HttpOnly)
	assert.Equal(t, http.SameSiteLaxMode, ck.SameSite)
	return loc.Query(), ck
}

func (e *oauthEnv) startAdminLogin(t *testing.T) (url.Values, *http.Cookie) {
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, httptest.NewRequest("GET", "/admin/login?return_to=https://evil.example.com/", nil))
	require.Equal(t, http.StatusFound, w.Code)
	loc, err := url.Parse(w.Header().Get("Location"))
	require.NoError(t, err)
	ck := cookieNamed(w, "oauth_state")
	require.NotNil(t, ck)
	return loc.Query(), ck
}

func (e *oauthEnv) callback(t *testing.T, code, state string, ck *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/auth/github/callback?code="+code+"&state="+state, nil)
	if ck != nil {
		req.AddCookie(ck)
	}
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	return w
}

func TestGitHub_FullFlow(t *testing.T) {
	e := newOAuthEnv(t)
	q, ck := e.startLogin(t, "https://blog.example.com/post#comment")
	assert.Equal(t, "user:email", q.Get("scope"))
	assert.Equal(t, "https://comment.example.com/auth/github/callback", q.Get("redirect_uri"))
	assert.Equal(t, "cid", q.Get("client_id"))
	require.NotEmpty(t, q.Get("state"))

	w := e.callback(t, "good-code", q.Get("state"), ck)
	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "https://blog.example.com/post#comment", w.Header().Get("Location"))

	sess := cookieNamed(w, auth.CookieName)
	require.NotNil(t, sess)
	cleared := cookieNamed(w, "oauth_state")
	require.NotNil(t, cleared)
	assert.Less(t, cleared.MaxAge, 0, "state cookie 用完即清")

	_, user, err := e.store.GetSession(context.Background(), auth.HashToken(sess.Value), time.Now())
	require.NoError(t, err)
	assert.Equal(t, int64(4242), user.GitHubID)
	assert.Equal(t, "octo", user.Login)
	assert.Equal(t, "Octo Cat", user.Name)
	require.NotNil(t, user.Email)
	assert.Equal(t, "octo@x.com", *user.Email, "取 primary && verified")
}

func TestGitHub_AdminOwnerLogin(t *testing.T) {
	e := newOAuthEnv(t)
	q, ck := e.startAdminLogin(t)

	w := e.callback(t, "good-code", q.Get("state"), ck)
	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "https://comment.example.com/admin", w.Header().Get("Location"))
	require.NotNil(t, cookieNamed(w, auth.CookieName))
	assert.Equal(t, int64(1), e.gh.emailCalls.Load())

	var users int
	require.NoError(t, e.store.QueryRow(context.Background(), `SELECT COUNT(*) FROM users`).Scan(&users))
	assert.Equal(t, 1, users)
}

func TestGitHub_AdminNonOwnerHasNoSideEffects(t *testing.T) {
	e := newOAuthEnvWithOptions(t, fakeGitHubOptions{userID: 4343})
	q, ck := e.startAdminLogin(t)

	w := e.callback(t, "good-code", q.Get("state"), ck)
	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "https://comment.example.com/admin/access-denied", w.Header().Get("Location"))
	assert.Nil(t, cookieNamed(w, auth.CookieName))
	assert.Equal(t, int64(0), e.gh.emailCalls.Load())
	cleared := cookieNamed(w, "oauth_state")
	require.NotNil(t, cleared)
	assert.Less(t, cleared.MaxAge, 0)

	var users, sessions int
	require.NoError(t, e.store.QueryRow(context.Background(), `SELECT COUNT(*) FROM users`).Scan(&users))
	require.NoError(t, e.store.QueryRow(context.Background(), `SELECT COUNT(*) FROM sessions`).Scan(&sessions))
	assert.Zero(t, users)
	assert.Zero(t, sessions)
}

func TestGitHub_AdminInvalidStateHasNoSideEffects(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*oauthEnv, *http.Cookie)
	}{
		{
			name: "tampered signature",
			mutate: func(_ *oauthEnv, ck *http.Cookie) {
				signatureStart := strings.IndexByte(ck.Value, '.') + 1
				replacement := byte('A')
				if ck.Value[signatureStart] == replacement {
					replacement = 'B'
				}
				ck.Value = ck.Value[:signatureStart] + string(replacement) + ck.Value[signatureStart+1:]
			},
		},
		{
			name: "expired",
			mutate: func(e *oauthEnv, _ *http.Cookie) {
				e.github.Now = func() time.Time { return time.Unix(1_700_000_000, 0).Add(11 * time.Minute) }
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newOAuthEnv(t)
			if tt.name == "expired" {
				e.github.Now = func() time.Time { return time.Unix(1_700_000_000, 0) }
			}
			q, ck := e.startAdminLogin(t)
			tt.mutate(e, ck)

			w := e.callback(t, "good-code", q.Get("state"), ck)
			assert.Equal(t, http.StatusSeeOther, w.Code)
			cleared := cookieNamed(w, "oauth_state")
			require.NotNil(t, cleared)
			assert.Less(t, cleared.MaxAge, 0)
			assert.Nil(t, cookieNamed(w, auth.CookieName))
			assert.Zero(t, e.gh.tokenCalls.Load())
			assert.Zero(t, e.gh.userCalls.Load())
			assert.Zero(t, e.gh.emailCalls.Load())

			var users, sessions int
			require.NoError(t, e.store.QueryRow(context.Background(), `SELECT COUNT(*) FROM users`).Scan(&users))
			require.NoError(t, e.store.QueryRow(context.Background(), `SELECT COUNT(*) FROM sessions`).Scan(&sessions))
			assert.Zero(t, users)
			assert.Zero(t, sessions)
			assert.Contains(t, e.logs.String(), `"class":"state_invalid"`)
		})
	}
}

func TestGitHub_CallbackFailureLogsAreSanitized(t *testing.T) {
	const (
		secretCode  = "code-sensitive-fixture"
		secretToken = "token-sensitive-fixture"
		secretEmail = "owner-sensitive@example.com"
	)

	tests := []struct {
		name      string
		opts      fakeGitHubOptions
		code      string
		wantClass string
	}{
		{
			name:      "token exchange",
			opts:      fakeGitHubOptions{tokenFailure: `{"error":"` + secretToken + `","error_description":"` + secretEmail + `"}`},
			code:      secretCode,
			wantClass: "token_exchange",
		},
		{
			name:      "user endpoint",
			opts:      fakeGitHubOptions{userFailure: `{"message":"` + secretToken + ` ` + secretEmail + `"}`},
			code:      "good-code",
			wantClass: "user_fetch",
		},
		{
			name:      "email endpoint",
			opts:      fakeGitHubOptions{emailFailure: `{"message":"` + secretToken + ` ` + secretEmail + `"}`},
			code:      "good-code",
			wantClass: "email_fetch",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newOAuthEnvWithOptions(t, tt.opts)
			q, ck := e.startAdminLogin(t)
			w := e.callback(t, tt.code, q.Get("state"), ck)
			assert.Equal(t, http.StatusSeeOther, w.Code)
			if tt.wantClass == "email_fetch" {
				assert.Equal(t, "https://comment.example.com/admin", w.Header().Get("Location"))
				require.NotNil(t, cookieNamed(w, auth.CookieName))
			} else {
				assert.Equal(t, "https://comment.example.com/admin/access-denied", w.Header().Get("Location"))
			}

			logged, err := io.ReadAll(e.logs)
			require.NoError(t, err)
			logText := string(logged)
			assert.Contains(t, logText, `"reason"`)
			assert.Contains(t, logText, `"class":"`+tt.wantClass+`"`)
			for _, fixture := range []string{secretCode, secretToken, secretEmail} {
				assert.NotContains(t, logText, fixture)
			}
		})
	}
}

func TestGitHub_ReturnToOutsideSiteFallsBack(t *testing.T) {
	e := newOAuthEnv(t)
	q, ck := e.startLogin(t, "https://evil.example.com/")
	w := e.callback(t, "good-code", q.Get("state"), ck)
	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "https://blog.example.com/", w.Header().Get("Location"))
}

func TestGitHub_ReturnToAcceptsAdditionalTrustedSiteOrigin(t *testing.T) {
	e := newOAuthEnv(t)
	q, ck := e.startLogin(t, "http://localhost:3000/post?id=1#comments")
	w := e.callback(t, "good-code", q.Get("state"), ck)
	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "http://localhost:3000/post?id=1#comments", w.Header().Get("Location"))

	q, ck = e.startLogin(t, "https://blog.example.com:443/default-port")
	w = e.callback(t, "good-code", q.Get("state"), ck)
	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "https://blog.example.com:443/default-port", w.Header().Get("Location"))

	q, ck = e.startLogin(t, "http://localhost:03000/leading-zero-port")
	w = e.callback(t, "good-code", q.Get("state"), ck)
	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "http://localhost:03000/leading-zero-port", w.Header().Get("Location"))
}

func TestGitHub_ReturnToRejectsOriginConfusion(t *testing.T) {
	for _, returnTo := range []string{
		"http://localhost:3001/post",
		"http://localhost:3000.evil.test/post",
		"http://user@localhost:3000/post",
		"//localhost:3000/post",
		"http://localhost:3000\\@evil.test/post",
		"http://localhost:/post",
		"http://localhost:65536/post",
	} {
		t.Run(returnTo, func(t *testing.T) {
			e := newOAuthEnv(t)
			q, ck := e.startLogin(t, returnTo)
			w := e.callback(t, "good-code", q.Get("state"), ck)
			require.Equal(t, http.StatusSeeOther, w.Code)
			assert.Equal(t, "https://blog.example.com/", w.Header().Get("Location"))
		})
	}
}

func TestGitHub_StateMismatch(t *testing.T) {
	e := newOAuthEnv(t)
	_, ck := e.startLogin(t, "https://blog.example.com/p")
	w := e.callback(t, "good-code", "wrong", ck)
	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "https://blog.example.com/p?comment_login=failed", w.Header().Get("Location"))
	assert.Nil(t, cookieNamed(w, auth.CookieName))
}

func TestGitHub_MissingStateCookie(t *testing.T) {
	e := newOAuthEnv(t)
	q, _ := e.startLogin(t, "https://blog.example.com/p")
	w := e.callback(t, "good-code", q.Get("state"), nil)
	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "https://blog.example.com/?comment_login=failed", w.Header().Get("Location"))
}

func TestGitHub_BadCode(t *testing.T) {
	e := newOAuthEnv(t)
	q, ck := e.startLogin(t, "https://blog.example.com/p")
	w := e.callback(t, "bad-code", q.Get("state"), ck)
	assert.Equal(t, "https://blog.example.com/p?comment_login=failed", w.Header().Get("Location"))
}

func TestGitHub_LoginRateLimited(t *testing.T) {
	e := newOAuthEnv(t)
	var last *httptest.ResponseRecorder
	for i := 0; i < 11; i++ {
		last = httptest.NewRecorder()
		e.router.ServeHTTP(last, httptest.NewRequest("GET", "/auth/github/login", nil))
	}
	assert.Equal(t, http.StatusTooManyRequests, last.Code)
	assert.NotEmpty(t, last.Header().Get("Retry-After"))
}
