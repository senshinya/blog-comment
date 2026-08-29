package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/auth"
)

const requestIDKey = "request_id"

// RequestID 接受或生成 X-Request-ID，并回写到响应头。
func RequestID() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.GetHeader("X-Request-ID")
		if !validRequestID(id) {
			b := make([]byte, 8)
			_, _ = rand.Read(b)
			id = hex.EncodeToString(b)
		}
		c.Set(requestIDKey, id)
		c.Header("X-Request-ID", id)
		c.Next()
	}
}

func validRequestID(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		b := id[i]
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '.' || b == '_' || b == '-' || b == ':' {
			continue
		}
		return false
	}
	return true
}

func requestID(c *gin.Context) string { return c.GetString(requestIDKey) }

// Logger 每个请求一行 JSON 日志。
func Logger(log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		attrs := []any{
			"method", c.Request.Method,
			"path", c.Request.URL.Path,
			"status", c.Writer.Status(),
			"duration_ms", time.Since(start).Milliseconds(),
			"request_id", requestID(c),
		}
		if v := auth.ViewerFrom(c); v.LoggedIn() {
			attrs = append(attrs, "user_id", v.User.ID)
		}
		log.Info("request", attrs...)
	}
}

// Timeout 给单个请求的 context 加上限，超时后进行中的 DB 调用会立刻返回。
func Timeout(d time.Duration) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), d)
		defer cancel()
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}

// NoStore 让接口响应不被任何缓存留存（响应体因人而异）。
func NoStore() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Next()
	}
}

func SecurityHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Referrer-Policy", "strict-origin-when-cross-origin")
		c.Next()
	}
}

// CORS 只放行明确列出的 Origin 并允许携带 cookie；其他 Origin 不加任何 CORS 头。
// 预检请求在此直接返回 204。
func CORS(origins ...string) gin.HandlerFunc {
	allowed := originSet(origins)
	return corsWithOrigins(func(string) (map[string]struct{}, bool) { return allowed, true })
}

// SiteCORS 仅对普通 API、评论登录和退出开放额外 Origin；其他路径保持主站单 Origin。
func SiteCORS(siteOrigin string, extraSiteOrigins, adminOrigins []string) gin.HandlerFunc {
	primaryAllowed := originSet([]string{siteOrigin})
	siteAllowed := originSet(append([]string{siteOrigin}, extraSiteOrigins...))
	adminAllowed := originSet(adminOrigins)
	return corsWithOrigins(func(path string) (map[string]struct{}, bool) {
		if isPublicReadPath(path) {
			return siteAllowed, false
		}
		if isAdminPath(path) {
			return adminAllowed, true
		}
		if isExtraSiteCORSPath(path) {
			return siteAllowed, true
		}
		return primaryAllowed, true
	})
}

func corsWithOrigins(allowedForPath func(string) (map[string]struct{}, bool)) gin.HandlerFunc {
	return func(c *gin.Context) {
		h := c.Writer.Header()
		// 无条件带上：响应随 Origin 变化，缓存不能跨 Origin 复用。
		h.Add("Vary", "Origin")
		origin := c.GetHeader("Origin")
		allowedOrigins, credentials := allowedForPath(c.Request.URL.Path)
		_, allowed := allowedOrigins[origin]
		if origin != "" && allowed {
			h.Set("Access-Control-Allow-Origin", origin)
			if credentials {
				h.Set("Access-Control-Allow-Credentials", "true")
				h.Set("Access-Control-Expose-Headers", "X-Request-ID")
			} else {
				h.Set("Access-Control-Expose-Headers", "ETag")
			}
			if c.Request.Method == http.MethodOptions {
				h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE")
				h.Set("Access-Control-Allow-Headers", "Content-Type, X-Request-ID")
				h.Set("Access-Control-Max-Age", "86400")
				c.AbortWithStatus(http.StatusNoContent)
				return
			}
		} else if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

func isPublicReadPath(path string) bool {
	if path == "/api/pages/counts" || path == "/api/comments/recent" {
		return true
	}
	avatarPath := strings.TrimPrefix(path, "/avatar/")
	if avatarPath == path {
		return false
	}
	parts := strings.Split(avatarPath, "/")
	return len(parts) == 2 && parts[0] != "" && parts[1] != ""
}

func originSet(origins []string) map[string]struct{} {
	allowed := make(map[string]struct{}, len(origins))
	for _, origin := range origins {
		if origin != "" {
			allowed[origin] = struct{}{}
		}
	}
	return allowed
}

func isAdminPath(path string) bool {
	return path == "/admin" || strings.HasPrefix(path, "/admin/") ||
		path == "/api/admin" || strings.HasPrefix(path, "/api/admin/")
}

func isExtraSiteCORSPath(path string) bool {
	switch path {
	case "/api/me", "/api/pages/thread", "/api/pages/thread/focus", "/api/pages/counts", "/api/pages/viewer-reactions",
		"/api/pages/subscription", "/api/comments", "/api/comments/preview", "/api/reactions",
		"/auth/github/login", "/auth/logout":
		return true
	}
	if id := strings.TrimPrefix(path, "/api/comments/"); id != path && id != "" && !strings.Contains(id, "/") {
		return true
	}
	return false
}

// CheckOrigins 要求非安全方法来自明确配置的精确 Origin；带 body 的请求必须使用 JSON。
func CheckOrigins(origins ...string) gin.HandlerFunc {
	allowed := originSet(origins)
	return func(c *gin.Context) {
		switch c.Request.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			c.Next()
			return
		}
		if _, ok := allowed[c.GetHeader("Origin")]; !ok {
			writeError(c, apperr.ErrForbidden)
			return
		}
		if c.Request.ContentLength != 0 && c.ContentType() != "application/json" {
			writeError(c, apperr.ErrForbidden)
			return
		}
		c.Next()
	}
}

// CheckBrowserOrigins 拒绝浏览器从非允许 Origin 读取安全方法；无 Origin 的同源请求保持兼容。
func CheckBrowserOrigins(origins ...string) gin.HandlerFunc {
	allowed := originSet(origins)
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if origin != "" {
			if _, ok := allowed[origin]; !ok {
				writeError(c, apperr.ErrForbidden)
				return
			}
		}
		c.Next()
	}
}

// DowngradeOwnerOrigins 让额外站点 Origin 只获得普通用户能力，不改变服务端 session。
// 这样即使 owner session 使用 SameSite=None，普通 API 也不能触发站长专属分支。
func DowngradeOwnerOrigins(origins ...string) gin.HandlerFunc {
	downgraded := originSet(origins)
	return func(c *gin.Context) {
		if _, ok := downgraded[c.GetHeader("Origin")]; ok {
			viewer := auth.ViewerFrom(c)
			if viewer.IsOwner {
				copy := *viewer
				copy.IsOwner = false
				auth.SetViewer(c, &copy)
			}
		}
		c.Next()
	}
}

// CheckOrigin 是单一可信来源的兼容包装。
func CheckOrigin(origin string) gin.HandlerFunc { return CheckOrigins(origin) }

// MaxBody 限制请求体大小；超出时后续 JSON 解析会报错并映射为 validation。
func MaxBody(n int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, n)
		c.Next()
	}
}

func RequireLogin() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !auth.ViewerFrom(c).LoggedIn() {
			writeError(c, apperr.ErrUnauthorized)
			return
		}
		c.Next()
	}
}

func RequireNotBanned() gin.HandlerFunc {
	return func(c *gin.Context) {
		if auth.ViewerFrom(c).Banned() {
			writeError(c, apperr.ErrBanned)
			return
		}
		c.Next()
	}
}

func RequireOwner() gin.HandlerFunc {
	return func(c *gin.Context) {
		v := auth.ViewerFrom(c)
		if !v.LoggedIn() {
			writeError(c, apperr.ErrUnauthorized)
			return
		}
		if !v.IsOwner {
			writeError(c, apperr.ErrForbidden)
			return
		}
		c.Next()
	}
}
