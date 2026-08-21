package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTimeout_DeadlineReachesHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(Timeout(10 * time.Millisecond))

	var ctxErr error
	r.GET("/slow", func(c *gin.Context) {
		select {
		case <-c.Request.Context().Done():
		case <-time.After(2 * time.Second): // 兜底，避免中间件失效时挂死
		}
		ctxErr = c.Request.Context().Err()
		c.Status(http.StatusOK)
	})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/slow", nil))
	require.ErrorIs(t, ctxErr, context.DeadlineExceeded, "handler 里应看到已超时的 context")
}

func TestAPI_CacheControlNoStore(t *testing.T) {
	e := newTestEnv(t)
	w := e.do(http.MethodGet, "/api/me", nil)
	require.Equal(t, 200, w.Code, w.Body.String())
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
}

func TestCheckOrigins_RequiresExactAllowedOriginAndJSONBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(CheckOrigins("https://comment.example.com", "https://blog.example.com"))
	r.POST("/write", func(c *gin.Context) { c.Status(http.StatusNoContent) })

	tests := []struct {
		name, origin, contentType string
		want                      int
	}{
		{name: "public", origin: "https://comment.example.com", contentType: "application/json", want: http.StatusNoContent},
		{name: "site", origin: "https://blog.example.com", contentType: "application/json; charset=utf-8", want: http.StatusNoContent},
		{name: "missing", contentType: "application/json", want: http.StatusForbidden},
		{name: "suffix", origin: "https://comment.example.com.evil.test", contentType: "application/json", want: http.StatusForbidden},
		{name: "prefix", origin: "https://evil-comment.example.com", contentType: "application/json", want: http.StatusForbidden},
		{name: "attacker", origin: "https://evil.example", contentType: "application/json", want: http.StatusForbidden},
		{name: "non json", origin: "https://comment.example.com", contentType: "text/plain", want: http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/write", strings.NewReader(`{}`))
			if tt.origin != "" {
				req.Header.Set("Origin", tt.origin)
			}
			req.Header.Set("Content-Type", tt.contentType)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			assert.Equal(t, tt.want, w.Code, w.Body.String())
		})
	}
}

func TestCheckOrigins_AllowsSafeMethodsWithoutOrigin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(CheckOrigins("https://comment.example.com"))
	r.GET("/read", func(c *gin.Context) { c.Status(http.StatusNoContent) })

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/read", nil))
	assert.Equal(t, http.StatusNoContent, w.Code)
}
