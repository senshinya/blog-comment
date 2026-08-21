package httpapi

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/admin"
	"github.com/senshinya/blog-comment/internal/apperr"
)

type bannedUsersResponse struct {
	Users        []admin.UserEntry `json:"users"`
	NextBeforeID int64             `json:"next_before_id,omitempty"`
}

// POST /api/admin/users/query
func (h *adminHandlers) usersQuery(c *gin.Context) {
	var query admin.UserQuery
	if err := c.ShouldBindJSON(&query); err != nil {
		writeError(c, apperr.Invalid("body", "JSON 格式错误"))
		return
	}
	page, err := h.service.QueryUsers(c.Request.Context(), actorFrom(c), query)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, page)
}

// POST /api/admin/users/:id/ban
func (h *adminHandlers) banUser(c *gin.Context) {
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
	view, err := h.service.BanUser(c.Request.Context(), actorFrom(c), id, req.Reason, req.DeleteComments, requestID(c))
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

// DELETE /api/admin/users/:id/ban
func (h *adminHandlers) unbanUser(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	view, err := h.service.UnbanUser(c.Request.Context(), actorFrom(c), id, requestID(c))
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

// GET /api/admin/bans 保留旧入口，数据来自统一的用户查询服务。
func (h *adminHandlers) listBans(c *gin.Context) {
	var beforeID int64
	if raw := c.Query("before_id"); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			writeError(c, apperr.Invalid("before_id", "格式不正确"))
			return
		}
		beforeID = parsed
	}
	page, err := h.service.QueryUsers(c.Request.Context(), actorFrom(c), admin.UserQuery{
		State: "banned", BeforeID: beforeID, Limit: 100,
	})
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, bannedUsersResponse{Users: page.Items, NextBeforeID: page.NextBeforeID})
}
