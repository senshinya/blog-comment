package auth_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func newEngine(t *testing.T, s *auth.Sessions) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(s.Middleware())
	r.GET("/whoami", func(c *gin.Context) {
		v := auth.ViewerFrom(c)
		if !v.LoggedIn() {
			c.JSON(200, gin.H{"user": nil})
			return
		}
		c.JSON(200, gin.H{"user": v.User.Login, "owner": v.IsOwner})
	})
	r.POST("/login/:id", func(c *gin.Context) {
		id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
		require.NoError(t, s.Issue(c, id))
		c.Status(204)
	})
	r.POST("/logout", s.LogoutHandler)
	return r
}

func cookieNamed(w *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, ck := range w.Result().Cookies() {
		if ck.Name == name {
			return ck
		}
	}
	return nil
}

func mkUser(t *testing.T, s *store.Store, githubID int64, login string) *store.User {
	t.Helper()
	u, err := s.UpsertUserFromOAuth(context.Background(), store.UpsertUserParams{GitHubID: githubID, Login: login, AvatarURL: "https://a/" + login})
	require.NoError(t, err)
	return u
}

func TestSessions_IssueAndResolve(t *testing.T) {
	st := storetest.Open(t)
	sessions := auth.NewSessions(st, false, 999)
	r := newEngine(t, sessions)
	u := mkUser(t, st, 1, "alice")

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/login/"+strconv.FormatInt(u.ID, 10), nil))
	require.Equal(t, 204, w.Code)
	ck := cookieNamed(w, auth.CookieName)
	require.NotNil(t, ck)
	assert.True(t, ck.HttpOnly)
	assert.Equal(t, http.SameSiteLaxMode, ck.SameSite)
	assert.Equal(t, "/", ck.Path)
	assert.Empty(t, ck.Domain, "host-only")
	assert.Equal(t, int(auth.SessionTTL.Seconds()), ck.MaxAge)
	assert.False(t, ck.Secure, "测试里 secure=false")

	req := httptest.NewRequest("GET", "/whoami", nil)
	req.AddCookie(ck)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.JSONEq(t, `{"user":"alice","owner":false}`, w.Body.String())
	assert.Nil(t, cookieNamed(w, auth.CookieName), "刚签发的会话不该立刻续期")

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/whoami", nil))
	assert.JSONEq(t, `{"user":null}`, w.Body.String())
}

func TestSessions_IssueSupportsCrossSiteCookie(t *testing.T) {
	st := storetest.Open(t)
	sessions := auth.NewSessionsWithSameSite(st, true, http.SameSiteNoneMode, 999)
	r := newEngine(t, sessions)
	u := mkUser(t, st, 1, "cross-site")

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/login/"+strconv.FormatInt(u.ID, 10), nil))
	require.Equal(t, http.StatusNoContent, w.Code)
	ck := cookieNamed(w, auth.CookieName)
	require.NotNil(t, ck)
	assert.True(t, ck.HttpOnly)
	assert.True(t, ck.Secure)
	assert.Equal(t, http.SameSiteNoneMode, ck.SameSite)
}

func TestSessions_OwnerDetection(t *testing.T) {
	st := storetest.Open(t)
	sessions := auth.NewSessions(st, false, 42)
	r := newEngine(t, sessions)
	u := mkUser(t, st, 42, "owner")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/login/"+strconv.FormatInt(u.ID, 10), nil))
	ck := cookieNamed(w, auth.CookieName)
	req := httptest.NewRequest("GET", "/whoami", nil)
	req.AddCookie(ck)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.JSONEq(t, `{"user":"owner","owner":true}`, w.Body.String())
}

func TestSessions_ExpiredClearsCookie(t *testing.T) {
	st := storetest.Open(t)
	sessions := auth.NewSessions(st, false, 999)
	r := newEngine(t, sessions)
	u := mkUser(t, st, 1, "alice")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/login/"+strconv.FormatInt(u.ID, 10), nil))
	ck := cookieNamed(w, auth.CookieName)

	sessions.Now = func() time.Time { return time.Now().Add(91 * 24 * time.Hour) }
	req := httptest.NewRequest("GET", "/whoami", nil)
	req.AddCookie(ck)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.JSONEq(t, `{"user":null}`, w.Body.String())
	cleared := cookieNamed(w, auth.CookieName)
	require.NotNil(t, cleared)
	assert.Less(t, cleared.MaxAge, 0, "过期会话应清 cookie")
}

func TestSessions_SlidingRenewal(t *testing.T) {
	st := storetest.Open(t)
	sessions := auth.NewSessions(st, false, 999)
	r := newEngine(t, sessions)
	u := mkUser(t, st, 1, "alice")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/login/"+strconv.FormatInt(u.ID, 10), nil))
	ck := cookieNamed(w, auth.CookieName)

	later := time.Now().Add(2 * 24 * time.Hour)
	sessions.Now = func() time.Time { return later }
	req := httptest.NewRequest("GET", "/whoami", nil)
	req.AddCookie(ck)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.JSONEq(t, `{"user":"alice","owner":false}`, w.Body.String())
	renewed := cookieNamed(w, auth.CookieName)
	require.NotNil(t, renewed, "超过一天应续期并重发 cookie")
	assert.Equal(t, ck.Value, renewed.Value)

	sess, _, err := st.GetSession(context.Background(), auth.HashToken(ck.Value), later)
	require.NoError(t, err)
	assert.WithinDuration(t, later.Add(auth.SessionTTL), sess.ExpiresAt, time.Minute)
}

func TestSessions_Logout(t *testing.T) {
	st := storetest.Open(t)
	sessions := auth.NewSessions(st, false, 999)
	r := newEngine(t, sessions)
	u := mkUser(t, st, 1, "alice")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/login/"+strconv.FormatInt(u.ID, 10), nil))
	ck := cookieNamed(w, auth.CookieName)

	req := httptest.NewRequest("POST", "/logout", nil)
	req.AddCookie(ck)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, 204, w.Code)
	assert.Less(t, cookieNamed(w, auth.CookieName).MaxAge, 0)

	_, _, err := st.GetSession(context.Background(), auth.HashToken(ck.Value), time.Now())
	assert.True(t, errors.Is(err, apperr.ErrNotFound))
}
