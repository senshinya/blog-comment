package store

import (
	"context"
	"time"
)

// AdminOverviewCounts 是控制面板概览所需的有界聚合统计。
type AdminOverviewCounts struct {
	CommentsTotal, CommentsRecent, CommentsDeleted int64
	UsersTotal, UsersBanned, UsersRecentActive     int64
	MailPending, MailDead                          int64
	OldestPendingAt                                *time.Time
}

// GetAdminOverview 用一个固定形状的 SQL 语句读取概览统计。
// RecentActive 指 since 之后创建评论的去重作者；评论后来被软删除仍属于当时的活动。
func (s *Store) GetAdminOverview(ctx context.Context, since time.Time) (*AdminOverviewCounts, error) {
	var counts AdminOverviewCounts
	err := s.db.QueryRow(ctx, `
		SELECT
			(SELECT count(*) FROM comments),
			(SELECT count(*) FROM comments WHERE created_at >= $1),
			(SELECT count(*) FROM comments WHERE deleted_at IS NOT NULL),
			(SELECT count(*) FROM users),
			(SELECT count(*) FROM users WHERE banned_at IS NOT NULL),
			(SELECT count(DISTINCT user_id) FROM comments WHERE created_at >= $1),
			(SELECT count(*) FROM email_outbox WHERE status = 'pending'),
			(SELECT count(*) FROM email_outbox WHERE status = 'dead'),
			(SELECT min(next_attempt_at) FROM email_outbox WHERE status = 'pending')`, since).Scan(
		&counts.CommentsTotal,
		&counts.CommentsRecent,
		&counts.CommentsDeleted,
		&counts.UsersTotal,
		&counts.UsersBanned,
		&counts.UsersRecentActive,
		&counts.MailPending,
		&counts.MailDead,
		&counts.OldestPendingAt,
	)
	if err != nil {
		return nil, err
	}
	return &counts, nil
}
