package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/admin"
	"github.com/senshinya/blog-comment/internal/apperr"
)

// POST /api/admin/audit/query
func (h *adminHandlers) auditQuery(c *gin.Context) {
	var query admin.AuditQuery
	if err := c.ShouldBindJSON(&query); err != nil {
		writeError(c, apperr.Invalid("body", "JSON 格式错误"))
		return
	}
	page, err := h.service.QueryAudit(c.Request.Context(), actorFrom(c), query)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, page)
}
