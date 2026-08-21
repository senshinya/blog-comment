package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/admin"
	"github.com/senshinya/blog-comment/internal/auth"
)

type adminHandlers struct {
	service *admin.Service
}

// GET /api/admin/overview
func (h *adminHandlers) overview(c *gin.Context) {
	overview, err := h.service.Overview(c.Request.Context(), actorFrom(c))
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, overview)
}

func actorFrom(c *gin.Context) admin.Actor {
	viewer := auth.ViewerFrom(c)
	if !viewer.LoggedIn() {
		return admin.Actor{}
	}
	return admin.Actor{UserID: viewer.User.ID, Owner: viewer.IsOwner}
}
