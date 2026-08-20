package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/comment"
)

type createCommentRequest struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	ParentID *int64 `json:"parent_id"`
	BodyMD   string `json:"body_md"`
}

// POST /api/comments
func (h *handlers) createComment(c *gin.Context) {
	var req createCommentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, apperr.Invalid("body", "JSON 格式错误"))
		return
	}
	view, err := h.comments.Create(c.Request.Context(), auth.ViewerFrom(c), comment.CreateParams{
		Key: req.Key, Title: req.Title, ParentID: req.ParentID, BodyMD: req.BodyMD,
	})
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusCreated, view)
}
