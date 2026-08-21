package admin

import (
	"context"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store"
)

const maxOutboxSearchRunes = 200

type OutboxQuery struct {
	Search        string     `json:"search"`
	Status        string     `json:"status"`
	Kind          string     `json:"kind"`
	CreatedAfter  *time.Time `json:"created_after"`
	CreatedBefore *time.Time `json:"created_before"`
	BeforeID      int64      `json:"before_id"`
	Limit         int        `json:"limit"`
}

// OutboxEntry 是邮件管理 API 的安全响应；它刻意不含正文、headers 或原始投递错误。
type OutboxEntry struct {
	ID            int64      `json:"id"`
	ToEmail       string     `json:"to_email"`
	Subject       string     `json:"subject"`
	Kind          string     `json:"kind"`
	CommentID     *int64     `json:"comment_id"`
	Status        string     `json:"status"`
	Attempts      int        `json:"attempts"`
	NextAttemptAt time.Time  `json:"next_attempt_at"`
	CreatedAt     time.Time  `json:"created_at"`
	SentAt        *time.Time `json:"sent_at"`
	ErrorClass    string     `json:"error_class,omitempty"`
}

type OutboxPage struct {
	Items        []OutboxEntry `json:"items"`
	NextBeforeID int64         `json:"next_before_id,omitempty"`
}

func (s *Service) QueryOutbox(ctx context.Context, actor Actor, query OutboxQuery) (*OutboxPage, error) {
	if err := actor.requireOwner(); err != nil {
		return nil, err
	}
	query.Search = strings.TrimSpace(query.Search)
	searchRunes := utf8.RuneCountInString(query.Search)
	if searchRunes > maxOutboxSearchRunes {
		return nil, apperr.Invalid("search", "不能超过 200 个字符")
	}
	if searchRunes > 0 && searchRunes < 3 && !isCompleteEmail(query.Search) {
		return nil, apperr.Invalid("search", "至少输入 3 个字符")
	}
	if !validOutboxStatus(query.Status) {
		return nil, apperr.Invalid("status", "值不正确")
	}
	if !validOutboxKind(query.Kind) {
		return nil, apperr.Invalid("kind", "值不正确")
	}
	if query.CreatedAfter != nil && query.CreatedBefore != nil && query.CreatedAfter.After(*query.CreatedBefore) {
		return nil, apperr.Invalid("created_after", "不能晚于 created_before")
	}
	if query.BeforeID < 0 {
		return nil, apperr.Invalid("before_id", "不能为负数")
	}
	if query.Limit < 0 {
		return nil, apperr.Invalid("limit", "不能为负数")
	}
	limit := query.Limit
	if limit == 0 {
		limit = defaultQueryLimit
	} else if limit > maxQueryLimit {
		limit = maxQueryLimit
	}
	rows, err := s.Store.QueryAdminOutbox(ctx, store.AdminOutboxQuery{
		Search: query.Search, Status: query.Status, Kind: query.Kind,
		CreatedAfter: query.CreatedAfter, CreatedBefore: query.CreatedBefore,
		BeforeID: query.BeforeID, Limit: limit + 1,
	})
	if err != nil {
		return nil, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	page := &OutboxPage{Items: make([]OutboxEntry, len(rows))}
	for i := range rows {
		page.Items[i] = outboxEntry(rows[i])
	}
	if hasMore {
		page.NextBeforeID = page.Items[len(page.Items)-1].ID
	}
	return page, nil
}

func (s *Service) CancelOutbox(ctx context.Context, actor Actor, id int64, requestID string) error {
	if err := actor.requireOwner(); err != nil {
		return err
	}
	if err := validateOutboxCommand(id, requestID); err != nil {
		return err
	}
	resourceID := strconv.FormatInt(id, 10)
	return s.Store.Tx(ctx, func(tx *store.Store) error {
		if err := tx.CancelPendingEmail(ctx, id); err != nil {
			return err
		}
		return tx.InsertAdminAudit(ctx, store.AdminAudit{
			ActorUserID: actor.UserID, Action: "outbox.cancel", ResourceType: "outbox", ResourceID: &resourceID,
			Outcome: "succeeded", RequestID: requestID, Metadata: map[string]any{"status": "cancelled"},
		})
	})
}

func (s *Service) RetryOutbox(ctx context.Context, actor Actor, id int64, requestID string) error {
	if err := actor.requireOwner(); err != nil {
		return err
	}
	if err := validateOutboxCommand(id, requestID); err != nil {
		return err
	}
	resourceID := strconv.FormatInt(id, 10)
	return s.Store.Tx(ctx, func(tx *store.Store) error {
		lastError, err := tx.RetryDeadEmailWithLastError(ctx, id, s.now())
		if err != nil {
			return err
		}
		return tx.InsertAdminAudit(ctx, store.AdminAudit{
			ActorUserID: actor.UserID, Action: "outbox.retry", ResourceType: "outbox", ResourceID: &resourceID,
			Outcome: "succeeded", RequestID: requestID,
			Metadata: map[string]any{"status": "pending", "error_class": ClassifyDeliveryError(lastError)},
		})
	})
}

func validateOutboxCommand(id int64, requestID string) error {
	if id <= 0 {
		return apperr.Invalid("id", "必须是正整数")
	}
	if safeRequestID(requestID) == "" {
		return apperr.Invalid("request_id", "格式不正确")
	}
	return nil
}

func outboxEntry(row store.AdminOutboxRow) OutboxEntry {
	return OutboxEntry{
		ID: row.ID, ToEmail: row.ToEmail, Subject: row.Subject, Kind: row.Kind, CommentID: row.CommentID,
		Status: row.Status, Attempts: row.Attempts, NextAttemptAt: row.NextAttemptAt,
		CreatedAt: row.CreatedAt, SentAt: row.SentAt, ErrorClass: ClassifyDeliveryError(row.RawLastError),
	}
}

func validOutboxStatus(status string) bool {
	switch status {
	case "", "pending", "sent", "dead", "cancelled":
		return true
	default:
		return false
	}
}

func validOutboxKind(kind string) bool {
	switch kind {
	case "", "owner_new_comment", "reply":
		return true
	default:
		return false
	}
}
