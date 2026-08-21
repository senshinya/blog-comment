package httpapi

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDevPage_OnlyInDevelopment(t *testing.T) {
	e := newTestEnv(t)
	w := e.do(http.MethodGet, "/dev", nil)
	assert.Equal(t, 404, w.Code, "生产模式不挂载")

	e.cfg.Env = "development"
	e.router = NewRouter(Deps{Cfg: e.cfg, Store: e.store, Sessions: e.sessions, GitHub: e.github, Comments: e.comments, Admin: e.admin, Log: e.log, Version: "test"})
	w = e.do(http.MethodGet, "/dev", nil)
	assert.Equal(t, 200, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "text/html")
	assert.Contains(t, w.Header().Get("Content-Security-Policy"), "default-src 'self'")
	assert.Contains(t, w.Body.String(), "/dev/app.js")

	w = e.do(http.MethodGet, "/dev/app.js", nil)
	assert.Equal(t, 200, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "javascript")
}
