package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/comment"
	"github.com/senshinya/blog-comment/internal/ratelimit"
	"github.com/senshinya/blog-comment/internal/store"
)

// handlers 持有 handler 需要的依赖。
type handlers struct {
	store          *store.Store
	comments       *comment.Service
	reactLimiter   *ratelimit.Limiter
	previewLimiter *ratelimit.Limiter
}

type meUser struct {
	ID        int64   `json:"id"`
	Login     string  `json:"login"`
	Name      string  `json:"name"`
	AvatarURL string  `json:"avatar_url"`
	Email     *string `json:"email"`
}

type meResponse struct {
	User          *meUser `json:"user"`
	IsOwner       bool    `json:"is_owner"`
	NotifyReplies bool    `json:"notify_replies"`
	Banned        bool    `json:"banned"`
	BanReason     *string `json:"ban_reason"`
}

func (h *handlers) meFromViewer(v *auth.Viewer) meResponse {
	u := v.User
	return meResponse{
		User:          &meUser{ID: u.ID, Login: u.Login, Name: u.Name, AvatarURL: h.comments.PublicAvatarURL(u.ID), Email: u.Email},
		IsOwner:       v.IsOwner,
		NotifyReplies: u.NotifyReplies,
		Banned:        u.Banned(),
		BanReason:     u.BanReason,
	}
}

// GET /api/me —— 匿名也返回 200，免得前端控制台红字。
func (h *handlers) getMe(c *gin.Context) {
	v := auth.ViewerFrom(c)
	if !v.LoggedIn() {
		c.JSON(http.StatusOK, gin.H{"user": nil})
		return
	}
	c.JSON(http.StatusOK, h.meFromViewer(v))
}

type patchMeRequest struct {
	NotifyReplies *bool `json:"notify_replies"`
}

// PATCH /api/me
func (h *handlers) patchMe(c *gin.Context) {
	var req patchMeRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.NotifyReplies == nil {
		writeError(c, apperr.Invalid("notify_replies", "必须是布尔值"))
		return
	}
	v := auth.ViewerFrom(c)
	ctx := c.Request.Context()
	if err := h.store.SetNotifyReplies(ctx, v.User.ID, *req.NotifyReplies); err != nil {
		writeError(c, err)
		return
	}
	u, err := h.store.GetUser(ctx, v.User.ID)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, h.meFromViewer(&auth.Viewer{User: u, IsOwner: v.IsOwner}))
}
