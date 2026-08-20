package httpapi

import (
	"net/http"
	"strconv"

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

// GET /api/pages/thread?key=&cursor=&limit=
func (h *handlers) getThread(c *gin.Context) {
	limit := 0
	if s := c.Query("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			writeError(c, apperr.Invalid("limit", "必须是整数"))
			return
		}
		limit = n
	}
	view, err := h.comments.Thread(c.Request.Context(), auth.ViewerFrom(c), c.Query("key"), c.Query("cursor"), limit)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

// GET /api/pages/counts?key=a&key=b
func (h *handlers) getCounts(c *gin.Context) {
	view, err := h.comments.Counts(c.Request.Context(), c.QueryArray("key"))
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}
