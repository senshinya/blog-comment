package httpapi

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/comment"
)

type reactionRequest struct {
	TargetType string `json:"target_type"`
	TargetID   int64  `json:"target_id"`
	Key        string `json:"key"`
	Title      string `json:"title"`
	Emoji      string `json:"emoji"`
}

// PUT /api/reactions（add=true）与 DELETE /api/reactions（add=false）
func (h *handlers) react(add bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		v := auth.ViewerFrom(c)
		if ok, wait := h.reactLimiter.Allow(strconv.FormatInt(v.User.ID, 10)); !ok {
			writeError(c, &apperr.RateLimited{RetryAfter: wait})
			return
		}
		var req reactionRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			writeError(c, apperr.Invalid("body", "JSON 格式错误"))
			return
		}
		view, err := h.comments.React(c.Request.Context(), v, comment.ReactParams{
			TargetType: req.TargetType, TargetID: req.TargetID, Key: req.Key, Title: req.Title, Emoji: req.Emoji,
		}, add)
		if err != nil {
			writeError(c, err)
			return
		}
		c.JSON(http.StatusOK, view)
	}
}
