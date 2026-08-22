package httpapi

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"

	"github.com/senshinya/blog-comment/internal/apperr"
)

func TestWriteError_Mapping(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{apperr.Invalid("key", "bad"), 400, "validation"},
		{&apperr.RateLimited{RetryAfter: 9 * time.Second}, 429, "rate_limited"},
		{apperr.ErrUnauthorized, 401, "unauthorized"},
		{apperr.ErrBanned, 403, "banned"},
		{apperr.ErrForbidden, 403, "forbidden"},
		{apperr.ErrNotFound, 404, "not_found"},
		{apperr.ErrConflict, 409, "conflict"},
		{errors.New("boom"), 500, "internal"},
	}
	for _, tc := range cases {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/x", nil)
		c.Set(requestIDKey, "rid-1")
		writeError(c, tc.err)
		assert.Equal(t, tc.status, w.Code, tc.code)
		body := decodeJSON[errorBody](t, w)
		assert.Equal(t, tc.code, body.Error.Code)
		assert.Equal(t, "rid-1", body.Error.RequestID, "每种错误响应体都应带 request_id，不止 500")
		assert.True(t, c.IsAborted())
		switch tc.code {
		case "rate_limited":
			assert.Equal(t, "9", w.Header().Get("Retry-After"))
			assert.Equal(t, 9, *body.Error.RetryAfter)
		case "internal":
			assert.NotContains(t, body.Error.Message, "boom", "内部错误细节不外泄")
		}
	}
}

func TestErrors_Conflict(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/x", nil)
	writeError(c, apperr.ErrConflict)

	assert.Equal(t, 409, w.Code)
	assert.Equal(t, "conflict", decodeJSON[errorBody](t, w).Error.Code)
}

func TestErrors_ConflictHidesWrappedDatabaseDetails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/x", nil)
	err := fmt.Errorf("ERROR: duplicate key violates admin_jobs_one_active_idx: %w", apperr.ErrConflict)
	writeError(c, err)

	assert.Equal(t, 409, w.Code)
	body := decodeJSON[errorBody](t, w)
	assert.Equal(t, "conflict", body.Error.Code)
	assert.Equal(t, apperr.ErrConflict.Error(), body.Error.Message)
	assert.NotContains(t, body.Error.Message, "admin_jobs_one_active_idx")
}

func TestErrors_ValidationHasMachineReadableField(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/x", nil)
	writeError(c, apperr.Invalid("body_md", "不能为空"))

	requireBody := decodeJSON[map[string]map[string]any](t, w)["error"]
	assert.Equal(t, "validation", requireBody["code"])
	assert.Equal(t, "body_md", requireBody["field"])
	assert.Equal(t, "不能为空", requireBody["message"])

	w = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/x", nil)
	writeError(c, apperr.ErrForbidden)
	nonValidation := decodeJSON[map[string]map[string]any](t, w)["error"]
	_, hasField := nonValidation["field"]
	assert.False(t, hasField)
}
