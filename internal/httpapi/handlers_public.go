package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/comment"
	"github.com/senshinya/blog-comment/internal/translation"
)

const publicReadCacheControl = "public, max-age=30, stale-while-revalidate=60"

type publicHandlers struct{ comments *comment.Service }

func writePublicJSON(c *gin.Context, value any) {
	body, err := json.Marshal(value)
	if err != nil {
		c.Header("Cache-Control", "no-store")
		writeError(c, err)
		return
	}
	hash := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(hash[:]) + `"`
	c.Header("Cache-Control", publicReadCacheControl)
	c.Header("ETag", etag)
	c.Writer.Header().Del("X-Request-ID")
	if c.GetHeader("If-None-Match") == etag {
		c.Status(http.StatusNotModified)
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", body)
}

func (h publicHandlers) counts(c *gin.Context) {
	view, err := h.comments.Counts(c.Request.Context(), c.QueryArray("key"))
	if err != nil {
		c.Header("Cache-Control", "no-store")
		writeError(c, err)
		return
	}
	writePublicJSON(c, view)
}

func (h publicHandlers) recent(c *gin.Context) {
	language, langErr := translation.ParseLanguage(c.Query("lang"))
	if langErr != nil {
		c.Header("Cache-Control", "no-store")
		writeError(c, langErr)
		return
	}
	limit := 0
	if raw := c.Query("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil {
			c.Header("Cache-Control", "no-store")
			writeError(c, apperr.Invalid("limit", "必须是整数"))
			return
		}
		limit = parsed
	}
	view, err := h.comments.Recent(c.Request.Context(), c.Query("cursor"), limit)
	if err != nil {
		c.Header("Cache-Control", "no-store")
		writeError(c, err)
		return
	}
	if err := h.comments.LocalizeRecent(c.Request.Context(), view.Items, language); err != nil {
		c.Header("Cache-Control", "no-store")
		writeError(c, err)
		return
	}
	writePublicJSON(c, view)
}

func registerPublicReads(r *gin.Engine, d Deps) {
	h := publicHandlers{comments: d.Comments}
	r.GET("/api/pages/counts", Timeout(requestTimeout), h.counts)
	r.GET("/api/comments/recent", Timeout(requestTimeout), h.recent)
}
