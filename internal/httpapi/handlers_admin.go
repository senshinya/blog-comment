package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/auth"
)

type banRequest struct {
	Reason         string `json:"reason"`
	DeleteComments bool   `json:"delete_comments"`
}

// POST /api/admin/users/:id/ban
func (h *handlers) banUser(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	var req banRequest
	if c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			writeError(c, apperr.Invalid("body", "JSON 格式错误"))
			return
		}
	}
	view, err := h.comments.Ban(c.Request.Context(), auth.ViewerFrom(c), id, req.Reason, req.DeleteComments)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

// DELETE /api/admin/users/:id/ban
func (h *handlers) unbanUser(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	view, err := h.comments.Unban(c.Request.Context(), auth.ViewerFrom(c), id)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

// GET /api/admin/bans
func (h *handlers) listBans(c *gin.Context) {
	list, err := h.comments.ListBans(c.Request.Context(), auth.ViewerFrom(c))
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"users": list})
}
