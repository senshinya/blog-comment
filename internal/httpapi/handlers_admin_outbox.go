package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/admin"
	"github.com/senshinya/blog-comment/internal/apperr"
)

// POST /api/admin/outbox/query
func (h *adminHandlers) outboxQuery(c *gin.Context) {
	var query admin.OutboxQuery
	if err := c.ShouldBindJSON(&query); err != nil {
		writeError(c, apperr.Invalid("body", "JSON 格式错误"))
		return
	}
	page, err := h.service.QueryOutbox(c.Request.Context(), actorFrom(c), query)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, page)
}

// POST /api/admin/outbox/:id/cancel
func (h *adminHandlers) cancelOutbox(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	if err := h.service.CancelOutbox(c.Request.Context(), actorFrom(c), id, requestID(c)); err != nil {
		writeError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// POST /api/admin/outbox/:id/retry
func (h *adminHandlers) retryOutbox(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	if err := h.service.RetryOutbox(c.Request.Context(), actorFrom(c), id, requestID(c)); err != nil {
		writeError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
