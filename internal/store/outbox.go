package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/senshinya/blog-comment/internal/apperr"
)

// OutboxEmail 是 email_outbox 的一行。
type OutboxEmail struct {
	ID                 int64
	ToEmail            string
	Subject            string
	BodyText           string
	BodyHTML           string
	Kind               string
	CommentID          *int64
	RecipientUserID    *int64
	SubscriptionPageID *int64
	Status             string
	Attempts           int
	NextAttemptAt      time.Time
	LastError          *string
	Headers            map[string]string
	CreatedAt          time.Time
	SentAt             *time.Time
}

var outboxColumns = []string{
	"id", "to_email", "subject", "body_text", "body_html", "kind", "comment_id",
	"recipient_user_id", "subscription_page_id", "status",
	"attempts", "next_attempt_at", "last_error", "headers", "created_at", "sent_at",
}

func outboxCols(alias string) string { return prefixCols(alias, outboxColumns) }

func (e *OutboxEmail) scanDests() []any {
	return []any{
		&e.ID, &e.ToEmail, &e.Subject, &e.BodyText, &e.BodyHTML, &e.Kind, &e.CommentID,
		&e.RecipientUserID, &e.SubscriptionPageID, &e.Status,
		&e.Attempts, &e.NextAttemptAt, &e.LastError, &e.Headers, &e.CreatedAt, &e.SentAt,
	}
}

type EnqueueEmailParams struct {
	ToEmail            string
	Subject            string
	BodyText           string
	BodyHTML           string
	Kind               string
	CommentID          *int64
	RecipientUserID    *int64
	SubscriptionPageID *int64
	Headers            map[string]string
	NextAttemptAt      time.Time
}

// EnqueueEmail 写入一封待发邮件；命中唯一约束 (comment_id, kind, to_email) 时返回 false。
func (s *Store) EnqueueEmail(ctx context.Context, p EnqueueEmailParams) (bool, error) {
	if p.Headers == nil {
		p.Headers = map[string]string{}
	}
	tag, err := s.db.Exec(ctx, `
		INSERT INTO email_outbox (
			to_email, subject, body_text, body_html, kind, comment_id,
			recipient_user_id, subscription_page_id, headers, next_attempt_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (comment_id, kind, to_email) DO NOTHING`,
		p.ToEmail, p.Subject, p.BodyText, p.BodyHTML, p.Kind, p.CommentID,
		p.RecipientUserID, p.SubscriptionPageID, p.Headers, p.NextAttemptAt)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// ClaimPendingEmails 取一批到期的待发邮件并加行锁（FOR UPDATE SKIP LOCKED）。
// 必须在 Tx 内调用，锁随事务结束释放。
func (s *Store) ClaimPendingEmails(ctx context.Context, now time.Time, limit int) ([]OutboxEmail, error) {
	rows, err := s.db.Query(ctx, `
		SELECT `+outboxCols("e")+`
		FROM email_outbox e
		WHERE e.status = 'pending' AND e.next_attempt_at <= $1
		ORDER BY e.id
		LIMIT $2
		FOR UPDATE SKIP LOCKED`, now, limit)
	if err != nil {
		return nil, err
	}
	return scanOutbox(rows)
}

func scanOutbox(rows pgx.Rows) ([]OutboxEmail, error) {
	defer rows.Close()
	var out []OutboxEmail
	for rows.Next() {
		var e OutboxEmail
		if err := rows.Scan(e.scanDests()...); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) MarkEmailSent(ctx context.Context, id int64, sentAt time.Time) error {
	return s.markOutbox(ctx, `UPDATE email_outbox SET status = 'sent', sent_at = $2 WHERE id = $1`, id, sentAt)
}

// MarkEmailFailed 记一次失败；dead 为 true 时状态置 dead，否则保持 pending 等待 nextAttemptAt。
func (s *Store) MarkEmailFailed(ctx context.Context, id int64, lastErr string, nextAttemptAt time.Time, dead bool) error {
	return s.markOutbox(ctx, `
		UPDATE email_outbox
		SET attempts = attempts + 1, last_error = $2, next_attempt_at = $3,
		    status = CASE WHEN $4 THEN 'dead' ELSE status END
		WHERE id = $1`, id, lastErr, nextAttemptAt, dead)
}

func (s *Store) MarkEmailCancelled(ctx context.Context, id int64) error {
	return s.markOutbox(ctx, `UPDATE email_outbox SET status = 'cancelled' WHERE id = $1`, id)
}

// CancelPendingEmail 原子地只取消 pending 邮件。
func (s *Store) CancelPendingEmail(ctx context.Context, id int64) error {
	tag, err := s.db.Exec(ctx, `UPDATE email_outbox SET status = 'cancelled' WHERE id = $1 AND status = 'pending'`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return s.outboxStateError(ctx, id)
	}
	return nil
}

// RetryDeadEmail 原子地把 dead 邮件重置为立即可领取的 pending 邮件。
func (s *Store) RetryDeadEmail(ctx context.Context, id int64, now time.Time) error {
	_, err := s.RetryDeadEmailWithLastError(ctx, id, now)
	return err
}

// RetryDeadEmailWithLastError 与 RetryDeadEmail 的状态迁移相同，并原子返回被清除的
// terminal 错误供管理审计分类。CTE 只读取 id 与 last_error，不加载邮件内容或 headers。
func (s *Store) RetryDeadEmailWithLastError(ctx context.Context, id int64, now time.Time) (*string, error) {
	var lastError *string
	err := s.db.QueryRow(ctx, `
		WITH target AS MATERIALIZED (
			SELECT id, last_error
			FROM email_outbox
			WHERE id = $1 AND status = 'dead'
			FOR UPDATE
		), updated AS (
			UPDATE email_outbox e
			SET status = 'pending', attempts = 0, last_error = NULL, sent_at = NULL, next_attempt_at = $2
			FROM target t
			WHERE e.id = t.id
			RETURNING t.last_error
		)
		SELECT last_error FROM updated`, id, now).Scan(&lastError)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, s.outboxStateError(ctx, id)
	}
	if err != nil {
		return nil, err
	}
	return lastError, nil
}

func (s *Store) outboxStateError(ctx context.Context, id int64) error {
	var exists bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM email_outbox WHERE id = $1)`, id).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return apperr.ErrConflict
	}
	return apperr.ErrNotFound
}

func (s *Store) markOutbox(ctx context.Context, sql string, args ...any) error {
	tag, err := s.db.Exec(ctx, sql, args...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return apperr.ErrNotFound
	}
	return nil
}

func (s *Store) GetOutboxEmail(ctx context.Context, id int64) (*OutboxEmail, error) {
	var e OutboxEmail
	err := s.db.QueryRow(ctx, `SELECT `+outboxCols("e")+` FROM email_outbox e WHERE e.id = $1`, id).Scan(e.scanDests()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &e, nil
}

func (s *Store) ListOutboxByComment(ctx context.Context, commentID int64) ([]OutboxEmail, error) {
	rows, err := s.db.Query(ctx, `SELECT `+outboxCols("e")+` FROM email_outbox e WHERE e.comment_id = $1 ORDER BY e.id`, commentID)
	if err != nil {
		return nil, err
	}
	return scanOutbox(rows)
}
