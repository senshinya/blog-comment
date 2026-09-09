package httpapi

import (
	"github.com/gin-gonic/gin"
	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/translation"
	"net/http"
)

func (h *adminHandlers) translationConfig(c *gin.Context) {
	view, err := h.service.TranslationSettings(c.Request.Context(), actorFrom(c))
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

func (h *adminHandlers) saveTranslationConfig(c *gin.Context) {
	var req struct {
		Enabled *bool   `json:"enabled"`
		BaseURL string  `json:"base_url"`
		Model   string  `json:"model"`
		APIKey  *string `json:"api_key"`
	}
	if c.ShouldBindJSON(&req) != nil {
		writeError(c, apperr.Invalid("body", "JSON 格式错误"))
		return
	}
	if req.Enabled == nil {
		writeError(c, apperr.Invalid("enabled", "必须是布尔值"))
		return
	}
	err := h.service.SaveTranslationSettings(c.Request.Context(), actorFrom(c), requestID(c), translation.SettingsInput{Enabled: *req.Enabled, BaseURL: req.BaseURL, Model: req.Model, APIKey: req.APIKey})
	if err != nil {
		writeError(c, err)
		return
	}
	h.translationConfig(c)
}

func (h *adminHandlers) checkTranslation(c *gin.Context) {
	result, err := h.service.CheckTranslation(c.Request.Context(), actorFrom(c), requestID(c))
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}

func (h *adminHandlers) refreshCommentTranslation(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	if err := h.service.RefreshCommentTranslation(c.Request.Context(), actorFrom(c), id, requestID(c)); err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, gin.H{"status": "pending"})
}

func (h *adminHandlers) refreshAllCommentTranslations(c *gin.Context) {
	count, err := h.service.RefreshAllCommentTranslations(c.Request.Context(), actorFrom(c), requestID(c))
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, gin.H{"status": "pending", "queued_count": count})
}
