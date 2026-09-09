package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/admin"
	"github.com/senshinya/blog-comment/internal/apperr"
)

// POST /api/admin/comments/query
func (h *adminHandlers) commentsQuery(c *gin.Context) {
	var query admin.CommentQuery
	if err := c.ShouldBindJSON(&query); err != nil {
		writeError(c, apperr.Invalid("body", "JSON 格式错误"))
		return
	}
	page, err := h.service.QueryComments(c.Request.Context(), actorFrom(c), query)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, page)
}

// PATCH /api/admin/comments/:id
func (h *adminHandlers) editComment(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	var req editCommentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, apperr.Invalid("body", "JSON 格式错误"))
		return
	}
	if err := h.service.EditComment(c.Request.Context(), actorFrom(c), id, req.BodyMD, requestID(c)); err != nil {
		writeError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// DELETE /api/admin/comments/:id
func (h *adminHandlers) deleteComment(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	if err := h.service.DeleteComment(c.Request.Context(), actorFrom(c), id, requestID(c)); err != nil {
		writeError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// POST /api/admin/comments/:id/restore
func (h *adminHandlers) restoreComment(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	if err := h.service.RestoreComment(c.Request.Context(), actorFrom(c), id, requestID(c)); err != nil {
		writeError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
