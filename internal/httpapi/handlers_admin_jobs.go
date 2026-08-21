package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/admin"
	"github.com/senshinya/blog-comment/internal/apperr"
)

// POST /api/admin/jobs/import
func (h *adminHandlers) enqueueImportJob(c *gin.Context) {
	var request admin.ImportJobRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		writeError(c, apperr.Invalid("body", "JSON 格式错误"))
		return
	}
	job, err := h.service.EnqueueImport(c.Request.Context(), actorFrom(c), request, requestID(c))
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusCreated, admin.SafeJobView(*job))
}

// POST /api/admin/jobs/rerender
func (h *adminHandlers) enqueueRerenderJob(c *gin.Context) {
	var request admin.RerenderJobRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		writeError(c, apperr.Invalid("body", "JSON 格式错误"))
		return
	}
	job, err := h.service.EnqueueRerender(c.Request.Context(), actorFrom(c), request, requestID(c))
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusCreated, admin.SafeJobView(*job))
}

// GET /api/admin/jobs/:id
func (h *adminHandlers) getJob(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	view, err := h.service.GetJob(c.Request.Context(), actorFrom(c), id)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

// POST /api/admin/jobs/query
func (h *adminHandlers) queryJobs(c *gin.Context) {
	var query admin.JobQuery
	if err := c.ShouldBindJSON(&query); err != nil {
		writeError(c, apperr.Invalid("body", "JSON 格式错误"))
		return
	}
	page, err := h.service.QueryJobs(c.Request.Context(), actorFrom(c), query)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, page)
}

// POST /api/admin/jobs/:id/cancel
func (h *adminHandlers) cancelJob(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	if err := h.service.CancelJob(c.Request.Context(), actorFrom(c), id, requestID(c)); err != nil {
		writeError(c, err)
		return
	}
	c.Status(http.StatusAccepted)
}

// POST /api/admin/jobs/:id/retry
func (h *adminHandlers) retryJob(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	job, err := h.service.RetryJob(c.Request.Context(), actorFrom(c), id, requestID(c))
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusCreated, admin.SafeJobView(*job))
}
