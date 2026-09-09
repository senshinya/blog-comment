package store

import (
	"context"
	"net/mail"
	"strconv"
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
	Search, State, PageKey      string
	CreatedAfter, CreatedBefore *time.Time
	BeforeID                    int64
	Limit                       int
	offset                      int64
}

// AdminCommentParentRow 是回复列表所需的有界父评论上下文；不读取 HTML 或邮箱。
type AdminCommentParentRow struct {
	ID          int64
	BodyMD      string
	AuthorLogin string
	AuthorName  string
	CreatedAt   time.Time
	DeletedAt   *time.Time
}

// AdminCommentRow includes only management fields and translations matching the current source.
// OriginalHTML and cached bodies are internal inputs to the admin response projection.
type AdminCommentRow struct {
	ID                int64
	ParentID          *int64
	Depth             int
	BodyMD            string
	CreatedAt         time.Time
	EditedAt          *time.Time
	DeletedAt         *time.Time
	PageKey           string
	PageTitle         string
	AuthorID          int64
	AuthorGitHubID    int64
	AuthorLogin       string
	AuthorName        string
	AuthorAvatarURL   string
	Parent            *AdminCommentParentRow
	OriginalHTML      string            `json:"-"`
	TranslationStatus string            `json:"-"`
	SourceLanguage    string            `json:"-"`
	TranslationBodies map[string]string `json:"-"`
}

// QueryAdminComments 按 ID 倒序查询评论。Search 中 SQL 通配符按普通字符处理。
func (s *Store) QueryAdminComments(ctx context.Context, q AdminCommentQuery) ([]AdminCommentRow, error) {
	args := append(adminCommentFilterArgs(q), q.Limit, q.offset)
	rows, err := s.db.Query(ctx, `
		SELECT c.id, c.parent_id, c.depth, c.body_md, c.created_at, c.edited_at, c.deleted_at,
		       p.key, p.title, u.id, u.github_id, u.login, u.name, u.avatar_url,
		       parent.id, parent.body_md, parent.created_at, parent.deleted_at,
		       parent_author.login, parent_author.name,
		       CASE WHEN t.status = 'ready' THEN c.body_html ELSE '' END,
		       CASE WHEN c.deleted_at IS NOT NULL THEN 'deleted' ELSE COALESCE(t.status, 'untranslated') END,
		       CASE WHEN t.status = 'ready' THEN t.source_language ELSE 'und' END,
		       CASE WHEN t.status = 'ready' THEN t.bodies ELSE '{}'::jsonb END
		FROM comments c
		JOIN pages p ON p.id = c.page_id
		JOIN users u ON u.id = c.user_id
		LEFT JOIN comments parent ON parent.id = c.parent_id
		LEFT JOIN users parent_author ON parent_author.id = parent.user_id
		LEFT JOIN comment_translations t ON t.comment_id = c.id AND c.deleted_at IS NULL
		  AND t.source_md = c.body_md AND t.source_html = c.body_html
		`+adminCommentWhere+`
		ORDER BY c.id DESC
		LIMIT $7 OFFSET $8`, args...)
	if err != nil {
		return nil, err
	}
	return scanAdminComments(rows)
}

// Count and rows share exactly the same filters in numbered pagination.
const adminCommentWhere = `WHERE ($1 = '' OR c.body_md ILIKE $1 ESCAPE '\' OR u.login ILIKE $1 ESCAPE '\' OR p.key ILIKE $1 ESCAPE '\')
 AND ($2 = '' OR ($2 = 'live' AND c.deleted_at IS NULL) OR ($2 = 'deleted' AND c.deleted_at IS NOT NULL))
 AND ($3 = '' OR p.key = $3)
 AND ($4::timestamptz IS NULL OR c.created_at >= $4)
 AND ($5::timestamptz IS NULL OR c.created_at <= $5)
 AND ($6 = 0 OR c.id < $6)`

func adminCommentFilterArgs(q AdminCommentQuery) []any {
	pattern := ""
	if q.Search != "" {
		pattern = "%" + escapeLike(q.Search) + "%"
	}
	return []any{pattern, q.State, q.PageKey, q.CreatedAfter, q.CreatedBefore, q.BeforeID}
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
		var parentID *int64
		var parentBody *string
		var parentCreatedAt *time.Time
		var parentDeletedAt *time.Time
		var parentAuthorLogin *string
		var parentAuthorName *string
		if err := rows.Scan(
			&row.ID, &row.ParentID, &row.Depth, &row.BodyMD, &row.CreatedAt, &row.EditedAt, &row.DeletedAt,
			&row.PageKey, &row.PageTitle, &row.AuthorID, &row.AuthorGitHubID, &row.AuthorLogin, &row.AuthorName, &row.AuthorAvatarURL,
			&parentID, &parentBody, &parentCreatedAt, &parentDeletedAt, &parentAuthorLogin, &parentAuthorName,
			&row.OriginalHTML, &row.TranslationStatus, &row.SourceLanguage, &row.TranslationBodies,
		); err != nil {
			return nil, err
		}
		if parentID != nil {
			row.Parent = &AdminCommentParentRow{
				ID:          *parentID,
				BodyMD:      parentString(parentBody),
				AuthorLogin: parentString(parentAuthorLogin),
				AuthorName:  parentString(parentAuthorName),
				CreatedAt:   parentTime(parentCreatedAt),
				DeletedAt:   parentDeletedAt,
			}
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func parentString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func parentTime(value *time.Time) time.Time {
	if value == nil {
		return time.Time{}
	}
	return *value
}

// AdminUserQuery 是站长用户列表的有界筛选条件。
type AdminUserQuery struct {
	Search, State string
	BeforeID      int64
	Limit         int
}

// AdminUserRow 包含用户资料及其全部评论（含软删除）的聚合统计。
type AdminUserRow struct {
	User          User
	CommentCount  int64
	LastCommentAt *time.Time
}

// QueryAdminUsers 按用户 ID 倒序查询。完整邮箱精确匹配；其他文本部分匹配；
// 可解析的正整数只精确匹配 GitHub numeric ID。评论统计包含软删除记录。
func (s *Store) QueryAdminUsers(ctx context.Context, q AdminUserQuery) ([]AdminUserRow, error) {
	search := strings.ToLower(q.Search)
	pattern := "%" + escapeLike(search) + "%"
	githubID, numeric := parsedPositiveInt64(search)
	exactEmail := completeEmail(search)
	rows, err := s.db.Query(ctx, `
		SELECT `+userCols("u")+`, count(c.id), max(c.created_at)
		FROM users u
		LEFT JOIN comments c ON c.user_id = u.id
		WHERE ($1 = ''
		       OR ($2 AND u.github_id = $3)
		       OR (NOT $2 AND $4 AND lower(u.email) = $1)
		       OR (NOT $2 AND NOT $4 AND (
		           lower(u.email) LIKE $5 ESCAPE '\'
		           OR lower(u.login) LIKE $5 ESCAPE '\'
		       )))
		  AND ($6 = '' OR ($6 = 'live' AND u.banned_at IS NULL) OR ($6 = 'banned' AND u.banned_at IS NOT NULL))
		  AND ($7 = 0 OR u.id < $7)
		GROUP BY u.id
		ORDER BY u.id DESC
		LIMIT $8`, search, numeric, githubID, exactEmail, pattern, q.State, q.BeforeID, q.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AdminUserRow
	for rows.Next() {
		var row AdminUserRow
		dests := append(row.User.scanDests(), &row.CommentCount, &row.LastCommentAt)
		if err := rows.Scan(dests...); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// LockUserForUpdate serializes operations that must observe a user's current ban state.
func (s *Store) LockUserForUpdate(ctx context.Context, userID int64) (*User, error) {
	return scanUser(s.db.QueryRow(ctx, `SELECT `+userCols("u")+` FROM users u WHERE u.id = $1 FOR UPDATE`, userID))
}

func parsedPositiveInt64(value string) (int64, bool) {
	id, err := strconv.ParseInt(value, 10, 64)
	return id, err == nil && id > 0
}

func completeEmail(value string) bool {
	address, err := mail.ParseAddress(value)
	return err == nil && address.Name == "" && strings.EqualFold(address.Address, value)
}

// AdminOutboxQuery 是站长邮件列表的有界筛选条件。
type AdminOutboxQuery struct {
	Search, Status, Kind        string
	CreatedAfter, CreatedBefore *time.Time
	BeforeID                    int64
	Limit                       int
}

// AdminOutboxRow 只投影管理列表所需字段。RawLastError 仅用于生成稳定分类，禁止序列化。
type AdminOutboxRow struct {
	ID            int64
	ToEmail       string
	Subject       string
	Kind          string
	CommentID     *int64
	Status        string
	Attempts      int
	NextAttemptAt time.Time
	RawLastError  *string `json:"-"`
	CreatedAt     time.Time
	SentAt        *time.Time
}

// QueryAdminOutbox 按 ID 倒序查询邮件。完整邮箱精确匹配，其他文本部分匹配；
// Search 中 SQL 通配符按普通字符处理，时间边界均为 inclusive。
func (s *Store) QueryAdminOutbox(ctx context.Context, q AdminOutboxQuery) ([]AdminOutboxRow, error) {
	search := strings.ToLower(q.Search)
	pattern := "%" + escapeLike(search) + "%"
	exactEmail := completeEmail(search)
	rows, err := s.db.Query(ctx, `
		SELECT e.id, e.to_email, e.subject, e.kind, e.comment_id, e.status, e.attempts,
		       e.next_attempt_at, e.last_error, e.created_at, e.sent_at
		FROM email_outbox e
		WHERE ($1 = ''
		       OR ($2 AND lower(e.to_email) = $1)
		       OR (NOT $2 AND lower(e.to_email) LIKE $3 ESCAPE '\'))
		  AND ($4 = '' OR e.status = $4)
		  AND ($5 = '' OR e.kind = $5)
		  AND ($6::timestamptz IS NULL OR e.created_at >= $6)
		  AND ($7::timestamptz IS NULL OR e.created_at <= $7)
		  AND ($8 = 0 OR e.id < $8)
		ORDER BY e.id DESC
		LIMIT $9`, search, exactEmail, pattern, q.Status, q.Kind, q.CreatedAfter, q.CreatedBefore, q.BeforeID, q.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AdminOutboxRow
	for rows.Next() {
		var row AdminOutboxRow
		if err := rows.Scan(
			&row.ID, &row.ToEmail, &row.Subject, &row.Kind, &row.CommentID, &row.Status, &row.Attempts,
			&row.NextAttemptAt, &row.RawLastError, &row.CreatedAt, &row.SentAt,
		); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}
