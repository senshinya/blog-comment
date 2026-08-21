package store

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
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

// AdminCommentQuery 是站长评论列表的有界筛选条件。
type AdminCommentQuery struct {
	Search, State, PageKey string
	BeforeID               int64
	Limit                  int
}

// AdminCommentRow 只投影管理列表需要的安全字段；不读取 body_html 或用户邮箱。
type AdminCommentRow struct {
	ID              int64
	ParentID        *int64
	Depth           int
	BodyMD          string
	CreatedAt       time.Time
	EditedAt        *time.Time
	DeletedAt       *time.Time
	PageKey         string
	PageTitle       string
	AuthorID        int64
	AuthorGitHubID  int64
	AuthorLogin     string
	AuthorName      string
	AuthorAvatarURL string
}

// QueryAdminComments 按 ID 倒序查询评论。Search 中 SQL 通配符按普通字符处理。
func (s *Store) QueryAdminComments(ctx context.Context, q AdminCommentQuery) ([]AdminCommentRow, error) {
	pattern := ""
	if q.Search != "" {
		pattern = "%" + escapeLike(q.Search) + "%"
	}
	rows, err := s.db.Query(ctx, `
		SELECT c.id, c.parent_id, c.depth, c.body_md, c.created_at, c.edited_at, c.deleted_at,
		       p.key, p.title, u.id, u.github_id, u.login, u.name, u.avatar_url
		FROM comments c
		JOIN pages p ON p.id = c.page_id
		JOIN users u ON u.id = c.user_id
		WHERE ($1 = '' OR c.body_md ILIKE $1 ESCAPE '\' OR u.login ILIKE $1 ESCAPE '\' OR p.key ILIKE $1 ESCAPE '\')
		  AND ($2 = '' OR ($2 = 'live' AND c.deleted_at IS NULL) OR ($2 = 'deleted' AND c.deleted_at IS NOT NULL))
		  AND ($3 = '' OR p.key = $3)
		  AND ($4 = 0 OR c.id < $4)
		ORDER BY c.id DESC
		LIMIT $5`, pattern, q.State, q.PageKey, q.BeforeID, q.Limit)
	if err != nil {
		return nil, err
	}
	return scanAdminComments(rows)
}

func escapeLike(value string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return replacer.Replace(value)
}

func scanAdminComments(rows pgx.Rows) ([]AdminCommentRow, error) {
	defer rows.Close()
	var out []AdminCommentRow
	for rows.Next() {
		var row AdminCommentRow
		if err := rows.Scan(
			&row.ID, &row.ParentID, &row.Depth, &row.BodyMD, &row.CreatedAt, &row.EditedAt, &row.DeletedAt,
			&row.PageKey, &row.PageTitle, &row.AuthorID, &row.AuthorGitHubID, &row.AuthorLogin, &row.AuthorName, &row.AuthorAvatarURL,
		); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}
