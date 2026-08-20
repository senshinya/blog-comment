package auth_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func fakeGitHub(t *testing.T) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		assert.NoError(t, r.ParseForm()) // handler 跑在 server goroutine 里，不能用 require
		if r.Form.Get("code") != "good-code" {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"bad_verification_code"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"access_token":"tok-123","token_type":"bearer","scope":"user:email"}`)
	})
	mux.HandleFunc("/user", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer tok-123", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":4242,"login":"octo","name":"Octo Cat","avatar_url":"https://a/octo"}`)
	})
	mux.HandleFunc("/user/emails", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"email":"secondary@x.com","primary":false,"verified":true},{"email":"octo@x.com","primary":true,"verified":true}]`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

type oauthEnv struct {
	store  *store.Store
	router *gin.Engine
	gh     *httptest.Server
}

func newOAuthEnv(t *testing.T) *oauthEnv {
	st := storetest.Open(t)
	gh := fakeGitHub(t)
	sessions := auth.NewSessions(st, false, 4242)
	g := auth.NewGitHub(auth.GitHubConfig{
		ClientID: "cid", ClientSecret: "csec",
		BaseURL: gh.URL, APIBaseURL: gh.URL,
		PublicURL: "https://comment.example.com", SiteOrigin: "https://blog.example.com",
		Secret: []byte(strings.Repeat("k", 32)),
	}, st, sessions)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/auth/github/login", g.Login)
	r.GET("/auth/github/callback", g.Callback)
	return &oauthEnv{store: st, router: r, gh: gh}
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

func TestGitHub_ReturnToOutsideSiteFallsBack(t *testing.T) {
	e := newOAuthEnv(t)
	q, ck := e.startLogin(t, "https://evil.example.com/")
	w := e.callback(t, "good-code", q.Get("state"), ck)
	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "https://blog.example.com/", w.Header().Get("Location"))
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
