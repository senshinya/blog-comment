package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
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

// CORS 只放行 siteOrigin 并允许携带 cookie；其他 Origin 不加任何 CORS 头。
// 预检请求在此直接返回 204。
func CORS(siteOrigin string) gin.HandlerFunc {
	return func(c *gin.Context) {
		h := c.Writer.Header()
		// 无条件带上：响应随 Origin 变化，缓存不能跨 Origin 复用。
		h.Add("Vary", "Origin")
		if origin := c.GetHeader("Origin"); origin == siteOrigin {
			h.Set("Access-Control-Allow-Origin", siteOrigin)
			h.Set("Access-Control-Allow-Credentials", "true")
			if c.Request.Method == http.MethodOptions {
				h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE")
				h.Set("Access-Control-Allow-Headers", "Content-Type")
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

// CheckOrigins 要求非安全方法来自明确配置的精确 Origin；带 body 的请求必须使用 JSON。
func CheckOrigins(origins ...string) gin.HandlerFunc {
	allowed := make(map[string]struct{}, len(origins))
	for _, origin := range origins {
		if origin != "" {
			allowed[origin] = struct{}{}
		}
	}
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
