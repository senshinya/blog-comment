package httpapi

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/comment"
	"github.com/senshinya/blog-comment/internal/translation"
)

type createCommentRequest struct {
	Key           string `json:"key"`
	Title         string `json:"title"`
	ParentID      *int64 `json:"parent_id"`
	BodyMD        string `json:"body_md"`
	SubscribePage *bool  `json:"subscribe_page"`
}

type previewCommentRequest struct {
	BodyMD string `json:"body_md"`
}

// POST /api/comments/preview
func (h *handlers) previewComment(c *gin.Context) {
	var req previewCommentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, apperr.Invalid("body", "JSON 格式错误"))
		return
	}
	viewer := auth.ViewerFrom(c)
	allowed, retryAfter := h.previewLimiter.Allow(strconv.FormatInt(viewer.User.ID, 10))
	if !allowed {
		writeError(c, &apperr.RateLimited{RetryAfter: retryAfter})
		return
	}
	html, err := h.comments.Preview(req.BodyMD)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"body_html": html})
}

// POST /api/comments
func (h *handlers) createComment(c *gin.Context) {
	var req createCommentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, apperr.Invalid("body", "JSON 格式错误"))
		return
	}
	if req.SubscribePage == nil {
		writeError(c, apperr.Invalid("subscribe_page", "必须是布尔值"))
		return
	}
	view, err := h.comments.Create(c.Request.Context(), auth.ViewerFrom(c), comment.CreateParams{
		Key: req.Key, Title: req.Title, ParentID: req.ParentID, BodyMD: req.BodyMD, SubscribePage: *req.SubscribePage,
	})
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusCreated, view)
}

type pageSubscriptionRequest struct {
	Key        string `json:"key"`
	Subscribed *bool  `json:"subscribed"`
}

// PUT /api/pages/subscription
func (h *handlers) putPageSubscription(c *gin.Context) {
	var req pageSubscriptionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, apperr.Invalid("body", "JSON 格式错误"))
		return
	}
	if req.Subscribed == nil {
		writeError(c, apperr.Invalid("subscribed", "必须是布尔值"))
		return
	}
	subscribed, err := h.comments.SubscribePage(
		c.Request.Context(), auth.ViewerFrom(c), req.Key, *req.Subscribed,
	)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"subscribed": subscribed})
}

// GET /api/pages/thread?key=&cursor=&limit=
func (h *handlers) getThread(c *gin.Context) {
	language, langErr := translation.ParseLanguage(c.Query("lang"))
	if langErr != nil {
		writeError(c, langErr)
		return
	}
	limit := 0
	if s := c.Query("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			writeError(c, apperr.Invalid("limit", "必须是整数"))
			return
		}
		limit = n
	}
	view, err := h.comments.Thread(
		c.Request.Context(), auth.ViewerFrom(c), c.Query("key"), c.Query("order"), c.Query("cursor"), limit,
	)
	if err != nil {
		writeError(c, err)
		return
	}
	if err := h.comments.LocalizeComments(c.Request.Context(), view.Comments, language); err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

// GET /api/pages/viewer-reactions?key=&key=...
func (h *handlers) getPageViewerReactions(c *gin.Context) {
	view, err := h.comments.PageViewerReactions(
		c.Request.Context(), auth.ViewerFrom(c), c.QueryArray("key"),
	)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

// GET /api/pages/thread/focus?key=&comment_id=
func (h *handlers) getFocusedThread(c *gin.Context) {
	language, langErr := translation.ParseLanguage(c.Query("lang"))
	if langErr != nil {
		writeError(c, langErr)
		return
	}
	commentID, err := strconv.ParseInt(c.Query("comment_id"), 10, 64)
	if err != nil || commentID <= 0 {
		writeError(c, apperr.Invalid("comment_id", "必须是正整数"))
		return
	}
	view, err := h.comments.FocusThread(c.Request.Context(), auth.ViewerFrom(c), c.Query("key"), commentID)
	if err != nil {
		writeError(c, err)
		return
	}
	if err := h.comments.LocalizeComments(c.Request.Context(), view.Comments, language); err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

func parseID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, apperr.Invalid("id", "必须是正整数"))
		return 0, false
	}
	return id, true
}

type editCommentRequest struct {
	BodyMD string `json:"body_md"`
}

// PATCH /api/comments/:id
func (h *handlers) editComment(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	var req editCommentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, apperr.Invalid("body", "JSON 格式错误"))
		return
	}
	view, err := h.comments.Edit(c.Request.Context(), auth.ViewerFrom(c), id, req.BodyMD)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

// DELETE /api/comments/:id
func (h *handlers) deleteComment(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	if err := h.comments.Delete(c.Request.Context(), auth.ViewerFrom(c), id); err != nil {
		writeError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
