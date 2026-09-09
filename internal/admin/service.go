// Package admin 编排站长控制面板的短请求与安全响应视图。
package admin

import (
	"context"
	"time"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/translation"
)

const (
	defaultQueryLimit = 50
	maxQueryLimit     = 100
	maxAuditActionLen = 64
)

// Actor 是管理服务进行纵深授权所需的最小身份信息。
type Actor struct {
	UserID int64
	Owner  bool
}

func (a Actor) requireOwner() error {
	if !a.Owner || a.UserID <= 0 {
		return apperr.ErrForbidden
	}
	return nil
}

// Service 是控制面板的业务边界。
type Service struct {
	Translations         *translation.Service
	Store                *store.Store
	Version              string
	StartedAt            time.Time
	Now                  func() time.Time
	GitHubTokenAvailable bool
	Wake                 func()
}

type CommentCounts struct {
	Total   int64 `json:"total"`
	Recent  int64 `json:"recent"`
	Deleted int64 `json:"deleted"`
}

type UserCounts struct {
	Total        int64 `json:"total"`
	Banned       int64 `json:"banned"`
	RecentActive int64 `json:"recent_active"`
}

type MailCounts struct {
	Pending         int64      `json:"pending"`
	Dead            int64      `json:"dead"`
	OldestPendingAt *time.Time `json:"oldest_pending_at"`
}

// JobSummary 故意不包含 params、result 或原始错误。
type JobSummary struct {
	ID         int64      `json:"id"`
	Kind       string     `json:"kind"`
	Status     string     `json:"status"`
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

// AuditEntry 只投影审计页需要的稳定字段，不返回可被误写入敏感信息的 metadata。
type AuditEntry struct {
	ID           int64     `json:"id"`
	ActorUserID  int64     `json:"actor_user_id"`
	Action       string    `json:"action"`
	ResourceType string    `json:"resource_type"`
	ResourceID   *string   `json:"resource_id"`
	Outcome      string    `json:"outcome"`
	RequestID    string    `json:"request_id"`
	CreatedAt    time.Time `json:"created_at"`
}

type Overview struct {
	Comments      CommentCounts `json:"comments"`
	Users         UserCounts    `json:"users"`
	Mail          MailCounts    `json:"mail"`
	LatestJob     *JobSummary   `json:"latest_job"`
	RecentAudit   []AuditEntry  `json:"recent_audit"`
	Version       string        `json:"version"`
	StartedAt     time.Time     `json:"started_at"`
	UptimeSeconds int64         `json:"uptime_seconds"`
}

// Overview 返回概览计数及固定数量的最近活动。
func (s *Service) Overview(ctx context.Context, actor Actor) (*Overview, error) {
	if err := actor.requireOwner(); err != nil {
		return nil, err
	}
	now := s.now()
	counts, err := s.Store.GetAdminOverview(ctx, now.Add(-24*time.Hour))
	if err != nil {
		return nil, err
	}
	jobs, err := s.Store.ListAdminJobs(ctx, 0, 1, "", "")
	if err != nil {
		return nil, err
	}
	audits, err := s.Store.QueryAdminAudit(ctx, store.AdminAuditQuery{Limit: 5})
	if err != nil {
		return nil, err
	}

	uptime := now.Sub(s.StartedAt)
	if s.StartedAt.IsZero() || uptime < 0 {
		uptime = 0
	}
	overview := &Overview{
		Comments:    CommentCounts{Total: counts.CommentsTotal, Recent: counts.CommentsRecent, Deleted: counts.CommentsDeleted},
		Users:       UserCounts{Total: counts.UsersTotal, Banned: counts.UsersBanned, RecentActive: counts.UsersRecentActive},
		Mail:        MailCounts{Pending: counts.MailPending, Dead: counts.MailDead, OldestPendingAt: counts.OldestPendingAt},
		RecentAudit: auditsToEntries(audits),
		Version:     s.Version, StartedAt: s.StartedAt, UptimeSeconds: int64(uptime / time.Second),
	}
	if len(jobs) != 0 {
		overview.LatestJob = jobToSummary(jobs[0])
	}
	return overview, nil
}

type AuditQuery struct {
	BeforeID     int64  `json:"before_id"`
	Limit        int    `json:"limit"`
	Action       string `json:"action"`
	ResourceType string `json:"resource_type"`
	Outcome      string `json:"outcome"`
}

type AuditPage struct {
	Items        []AuditEntry `json:"items"`
	NextBeforeID int64        `json:"next_before_id,omitempty"`
}

// QueryAudit 校验并限制筛选条件，再返回稳定游标页。
func (s *Service) QueryAudit(ctx context.Context, actor Actor, query AuditQuery) (*AuditPage, error) {
	if err := actor.requireOwner(); err != nil {
		return nil, err
	}
	if query.BeforeID < 0 {
		return nil, apperr.Invalid("before_id", "不能为负数")
	}
	if query.Limit < 0 {
		return nil, apperr.Invalid("limit", "不能为负数")
	}
	if query.Action != "" && !validAction(query.Action) {
		return nil, apperr.Invalid("action", "格式不正确")
	}
	if !validResourceType(query.ResourceType) {
		return nil, apperr.Invalid("resource_type", "值不正确")
	}
	if !validOutcome(query.Outcome) {
		return nil, apperr.Invalid("outcome", "值不正确")
	}
	limit := query.Limit
	if limit == 0 {
		limit = defaultQueryLimit
	} else if limit > maxQueryLimit {
		limit = maxQueryLimit
	}
	audits, err := s.Store.QueryAdminAudit(ctx, store.AdminAuditQuery{
		BeforeID: query.BeforeID, Limit: limit + 1, Action: query.Action,
		ResourceType: query.ResourceType, Outcome: query.Outcome,
	})
	if err != nil {
		return nil, err
	}
	hasMore := len(audits) > limit
	if hasMore {
		audits = audits[:limit]
	}
	page := &AuditPage{Items: auditsToEntries(audits)}
	if hasMore {
		page.NextBeforeID = page.Items[len(page.Items)-1].ID
	}
	return page, nil
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func jobToSummary(job store.AdminJob) *JobSummary {
	return &JobSummary{
		ID: job.ID, Kind: job.Kind, Status: job.Status,
		StartedAt: job.StartedAt, FinishedAt: job.FinishedAt,
		CreatedAt: job.CreatedAt, UpdatedAt: job.UpdatedAt,
	}
}

func auditsToEntries(audits []store.AdminAudit) []AuditEntry {
	entries := make([]AuditEntry, len(audits))
	for i, audit := range audits {
		action := audit.Action
		if !validAction(action) {
			action = "unknown"
		}
		entries[i] = AuditEntry{
			ID: audit.ID, ActorUserID: audit.ActorUserID, Action: action,
			ResourceType: audit.ResourceType, ResourceID: safeResourceID(audit.ResourceID), Outcome: audit.Outcome,
			RequestID: safeRequestID(audit.RequestID), CreatedAt: audit.CreatedAt,
		}
	}
	return entries
}

func safeResourceID(resourceID *string) *string {
	if resourceID == nil || *resourceID == "" {
		return nil
	}
	for _, r := range *resourceID {
		if r < '0' || r > '9' {
			return nil
		}
	}
	return resourceID
}

func safeRequestID(id string) string {
	if id == "" || len(id) > 64 {
		return ""
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' || r == ':' {
			continue
		}
		return ""
	}
	return id
}

func validAction(action string) bool {
	if len(action) == 0 || len(action) > maxAuditActionLen {
		return false
	}
	for _, r := range action {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' || r == ':' {
			continue
		}
		return false
	}
	return true
}

func validResourceType(resourceType string) bool {
	switch resourceType {
	case "", "comment", "user", "outbox", "job", "system":
		return true
	default:
		return false
	}
}

func validOutcome(outcome string) bool {
	switch outcome {
	case "", "succeeded", "rejected", "failed":
		return true
	default:
		return false
	}
}
