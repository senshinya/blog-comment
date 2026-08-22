package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/store"
)

type avatarRoundTripper func(*http.Request) (*http.Response, error)

func (f avatarRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func avatarResponse(status int, contentType string, body []byte, headers ...http.Header) *http.Response {
	header := make(http.Header)
	header.Set("Content-Type", contentType)
	if len(headers) != 0 {
		header = headers[0]
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(bytes.NewReader(body))}
}

func avatarPNG(t *testing.T) []byte {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")
	require.NoError(t, err)
	return data
}

func TestAvatarProxy_HardenedFetchCacheAndNoSession(t *testing.T) {
	image := avatarPNG(t)
	var requests atomic.Int32
	client := &http.Client{Transport: avatarRoundTripper(func(req *http.Request) (*http.Response, error) {
		requests.Add(1)
		assert.Equal(t, "https", req.URL.Scheme)
		assert.Equal(t, "avatars.githubusercontent.com", req.URL.Host)
		assert.Equal(t, "image/avif,image/webp,image/png,image/jpeg,image/gif,*/*;q=0.1", req.Header.Get("Accept"))
		assert.Empty(t, req.Header.Get("Authorization"))
		assert.Empty(t, req.Header.Get("Cookie"))
		return avatarResponse(http.StatusOK, "application/octet-stream", image), nil
	})}
	e := newTestEnv(t, withAvatarClient(client))
	user, err := e.store.UpsertUserFromOAuth(context.Background(), store.UpsertUserParams{
		GitHubID: 8301, Login: "avatar", Name: "Avatar", AvatarURL: "https://avatars.githubusercontent.com/u/8301?v=4",
	})
	require.NoError(t, err)

	w := e.doFrom(http.MethodGet, "/avatar/"+strconv.FormatInt(user.ID, 10), nil, e.cfg.TrustedSiteOrigins[0], &http.Cookie{
		Name: auth.CookieName, Value: "forged-session",
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, image, w.Body.Bytes())
	assert.Equal(t, "image/png", w.Header().Get("Content-Type"))
	assert.Equal(t, "public, max-age=3600, stale-while-revalidate=86400", w.Header().Get("Cache-Control"))
	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	etag := w.Header().Get("ETag")
	assert.NotEmpty(t, etag)
	assert.Empty(t, w.Header().Values("Set-Cookie"))
	assert.Empty(t, w.Header().Get("Access-Control-Allow-Credentials"))

	req := httptest.NewRequest(http.MethodGet, "/avatar/"+strconv.FormatInt(user.ID, 10), nil)
	req.Header.Set("If-None-Match", etag)
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusNotModified, rec.Code)
	assert.Equal(t, int32(2), requests.Load(), "ETag 来源是上游内容，条件请求仍需安全抓取")
}

func TestAvatarProxy_RejectsUnsafeSourcesRedirectsSizeAndMIME(t *testing.T) {
	var requests atomic.Int32
	client := &http.Client{Transport: avatarRoundTripper(func(req *http.Request) (*http.Response, error) {
		requests.Add(1)
		switch req.URL.Path {
		case "/redirect":
			header := make(http.Header)
			header.Set("Location", "https://evil.example/avatar.png")
			return avatarResponse(http.StatusFound, "", nil, header), nil
		case "/large":
			return avatarResponse(http.StatusOK, "image/png", bytes.Repeat([]byte("x"), maxAvatarBytes+1)), nil
		case "/text":
			return avatarResponse(http.StatusOK, "text/plain", []byte("not an image")), nil
		default:
			return nil, errors.New("unexpected request")
		}
	})}
	e := newTestEnv(t, withAvatarClient(client))
	unsafe := []string{
		"http://avatars.githubusercontent.com/u/1",
		"https://owner@avatars.githubusercontent.com/u/1",
		"https://avatars.githubusercontent.com:444/u/1",
		"https://avatars.githubusercontent.com.evil.test/u/1",
	}
	for i, raw := range unsafe {
		user, err := e.store.UpsertUserFromOAuth(context.Background(), store.UpsertUserParams{
			GitHubID: int64(8310 + i), Login: "unsafe", AvatarURL: raw,
		})
		require.NoError(t, err)
		w := e.do(http.MethodGet, "/avatar/"+strconv.FormatInt(user.ID, 10), nil)
		assert.Equal(t, http.StatusNotFound, w.Code)
	}
	assert.Zero(t, requests.Load(), "不安全 URL 不得接触网络")

	for i, path := range []string{"redirect", "large", "text"} {
		user, err := e.store.UpsertUserFromOAuth(context.Background(), store.UpsertUserParams{
			GitHubID: int64(8320 + i), Login: path, AvatarURL: "https://avatars.githubusercontent.com/" + path,
		})
		require.NoError(t, err)
		w := e.do(http.MethodGet, "/avatar/"+strconv.FormatInt(user.ID, 10), nil)
		assert.Equal(t, http.StatusBadGateway, w.Code, path)
		assert.NotContains(t, w.Body.String(), "evil.example")
		assert.NotContains(t, w.Body.String(), "not an image")
	}
	assert.Equal(t, int32(3), requests.Load(), "跨源重定向的目标不得被请求")
}

func TestAvatarProxy_Timeout(t *testing.T) {
	client := &http.Client{
		Timeout: 50 * time.Millisecond,
		Transport: avatarRoundTripper(func(req *http.Request) (*http.Response, error) {
			<-req.Context().Done()
			return nil, req.Context().Err()
		}),
	}
	e := newTestEnv(t, withAvatarClient(client))
	user, err := e.store.UpsertUserFromOAuth(context.Background(), store.UpsertUserParams{
		GitHubID: 8330, Login: "timeout", AvatarURL: "https://avatars.githubusercontent.com/timeout",
	})
	require.NoError(t, err)
	started := time.Now()
	w := e.do(http.MethodGet, "/avatar/"+strconv.FormatInt(user.ID, 10), nil)
	assert.Equal(t, http.StatusBadGateway, w.Code)
	assert.Less(t, time.Since(started), time.Second)
}
