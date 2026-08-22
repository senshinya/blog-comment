// Package httpapi 是 HTTP 层：路由、中间件、编解码、错误映射。不含业务规则。
package httpapi

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/apperr"
)

type errorDetail struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	Field      string `json:"field,omitempty"`
	RetryAfter *int   `json:"retry_after,omitempty"`
	RequestID  string `json:"request_id,omitempty"`
}

type errorBody struct {
	Error errorDetail `json:"error"`
}

// writeError 把领域错误映射成状态码与错误体，并中止后续 handler。
func writeError(c *gin.Context, err error) {
	var (
		rl *apperr.RateLimited
		v  *apperr.Validation
	)
	status, code, msg := http.StatusInternalServerError, "internal", "服务器内部错误"
	var retry *int
	var field string

	switch {
	case errors.As(err, &v):
		status, code, msg = http.StatusBadRequest, "validation", v.Msg
		field = v.Field
	case errors.As(err, &rl):
		s := rl.RetryAfterSeconds()
		retry = &s
		c.Header("Retry-After", strconv.Itoa(s))
		status, code, msg = http.StatusTooManyRequests, "rate_limited", rl.Error()
	case errors.Is(err, apperr.ErrUnauthorized):
		status, code, msg = http.StatusUnauthorized, "unauthorized", err.Error()
	case errors.Is(err, apperr.ErrBanned):
		status, code, msg = http.StatusForbidden, "banned", err.Error()
	case errors.Is(err, apperr.ErrForbidden):
		status, code, msg = http.StatusForbidden, "forbidden", err.Error()
	case errors.Is(err, apperr.ErrNotFound):
		status, code, msg = http.StatusNotFound, "not_found", err.Error()
	case errors.Is(err, apperr.ErrConflict):
		status, code, msg = http.StatusConflict, "conflict", apperr.ErrConflict.Error()
	}

	body := errorBody{Error: errorDetail{Code: code, Message: msg, Field: field, RetryAfter: retry}}
	body.Error.RequestID = requestID(c)
	if status == http.StatusInternalServerError {
		slog.Error("请求处理失败", "err", err, "request_id", body.Error.RequestID, "method", c.Request.Method, "path", c.Request.URL.Path)
	}
	c.AbortWithStatusJSON(status, body)
}
