package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/admin"
)

type adminSystemHandlers struct {
	service *admin.SystemService
}

// GET /api/admin/system
func (h *adminSystemHandlers) system(c *gin.Context) {
	status, err := h.service.System(c.Request.Context(), actorFrom(c))
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, status)
}

// POST /api/admin/system/checks/:kind
func (h *adminSystemHandlers) check(c *gin.Context) {
	result, err := h.service.Check(c.Request.Context(), actorFrom(c), admin.CheckKind(c.Param("kind")), requestID(c))
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}
