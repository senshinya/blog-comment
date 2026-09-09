package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/senshinya/blog-comment/internal/apperr"
)

type Comment struct {
	ID           int64
	PageID       int64
	ParentID     *int64
	UserID       int64
	Depth        int
	BodyMD       string
	BodyHTML     string
	CreatedAt    time.Time
	EditedAt     *time.Time
	DeletedAt    *time.Time
	GitHubNodeID *string
}

func (c *Comment) Deleted() bool { return c.DeletedAt != nil }

type CommentWithUser struct {
	Comment
	Author User
}

var commentColumns = []string{
	"id", "page_id", "parent_id", "user_id", "depth", "body_md", "body_html",
	"created_at", "edited_at", "deleted_at", "github_node_id",
}

func commentCols(alias string) string { return prefixCols(alias, commentColumns) }

func (c *Comment) scanDests() []any {
	return []any{
		&c.ID, &c.PageID, &c.ParentID, &c.UserID, &c.Depth, &c.BodyMD, &c.BodyHTML,
		&c.CreatedAt, &c.EditedAt, &c.DeletedAt, &c.GitHubNodeID,
	}
}

func scanComment(row pgx.Row) (*Comment, error) {
	var c Comment
	if err := row.Scan(c.scanDests()...); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, apperr.ErrNotFound
		}
		return nil, err
	}
	return &c, nil
}

func scanCommentsWithUsers(rows pgx.Rows) ([]CommentWithUser, error) {
	defer rows.Close()
	var out []CommentWithUser
	for rows.Next() {
		var cw CommentWithUser
		if err := rows.Scan(append(cw.scanDests(), cw.Author.scanDests()...)...); err != nil {
			return nil, err
		}
		out = append(out, cw)
	}
	return out, rows.Err()
}

type InsertCommentParams struct {
	PageID       int64
	ParentID     *int64
	UserID       int64
	Depth        int
	BodyMD       string
	BodyHTML     string
	CreatedAt    *time.Time // nil → now()；导入器传原始时间
	EditedAt     *time.Time // 仅导入器使用（lastEditedAt）
	GitHubNodeID *string    // 仅导入器使用
}

func (s *Store) InsertComment(ctx context.Context, p InsertCommentParams) (*Comment, error) {
	return scanComment(s.db.QueryRow(ctx, `
		INSERT INTO comments (page_id, parent_id, user_id, depth, body_md, body_html, created_at, github_node_id, edited_at)
		VALUES ($1, $2, $3, $4, $5, $6, COALESCE($7::timestamptz, now()), $8, $9)
		RETURNING `+commentCols("comments"),
		p.PageID, p.ParentID, p.UserID, p.Depth, p.BodyMD, p.BodyHTML, p.CreatedAt, p.GitHubNodeID, p.EditedAt))
}

// InsertCommentIfAbsent 按 github_node_id 幂等插入；已存在时返回现有行与 false。
func (s *Store) InsertCommentIfAbsent(ctx context.Context, p InsertCommentParams) (*Comment, bool, error) {
	if p.GitHubNodeID == nil || strings.TrimSpace(*p.GitHubNodeID) == "" {
		return nil, false, errors.New("InsertCommentIfAbsent 需要非空白 GitHubNodeID")
	}
	c, err := scanComment(s.db.QueryRow(ctx, `
		INSERT INTO comments (page_id, parent_id, user_id, depth, body_md, body_html, created_at, github_node_id, edited_at)
		VALUES ($1, $2, $3, $4, $5, $6, COALESCE($7::timestamptz, now()), $8, $9)
		ON CONFLICT (github_node_id) DO NOTHING
		RETURNING `+commentCols("comments"),
		p.PageID, p.ParentID, p.UserID, p.Depth, p.BodyMD, p.BodyHTML, p.CreatedAt, p.GitHubNodeID, p.EditedAt))
	if err == nil {
		return c, true, nil
	}
	if !errors.Is(err, apperr.ErrNotFound) {
		return nil, false, err
	}
	existing, err := s.GetCommentByNodeID(ctx, *p.GitHubNodeID)
	if err != nil {
		return nil, false, err
	}
	return existing, false, nil
}

func (s *Store) GetCommentByNodeID(ctx context.Context, nodeID string) (*Comment, error) {
	return scanComment(s.db.QueryRow(ctx, `SELECT `+commentCols("c")+` FROM comments c WHERE c.github_node_id = $1`, nodeID))
}

// LockCommentsForRerender 在整个重渲染期间阻止 comments 的并发写入。
// 只能对 Store.Tx 回调收到的事务 Store 调用；锁持续到该事务提交或回滚。
func (s *Store) LockCommentsForRerender(ctx context.Context) error {
	if _, inTx := s.db.(pgx.Tx); !inTx {
		return errors.New("LockCommentsForRerender 必须在 Store.Tx 内调用")
	}
	_, err := s.db.Exec(ctx, `LOCK TABLE comments IN SHARE ROW EXCLUSIVE MODE`)
	return err
}

// ListCommentsAfter 按 id 升序分页读全部评论（含已删除），供 rerender 用。
func (s *Store) ListCommentsAfter(ctx context.Context, afterID int64, limit int) ([]Comment, error) {
	rows, err := s.db.Query(ctx, `SELECT `+commentCols("c")+` FROM comments c WHERE c.id > $1 ORDER BY c.id LIMIT $2`, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Comment
	for rows.Next() {
		var c Comment
		if err := rows.Scan(c.scanDests()...); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// UpdateCommentHTML 只改 body_html，不碰 edited_at（重渲染不是编辑）。
func (s *Store) UpdateCommentHTML(ctx context.Context, id int64, bodyHTML string) error {
	tag, err := s.db.Exec(ctx, `UPDATE comments SET body_html = $2 WHERE id = $1`, id, bodyHTML)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return apperr.ErrNotFound
	}
	return nil
}

func (s *Store) GetComment(ctx context.Context, id int64) (*Comment, error) {
	return scanComment(s.db.QueryRow(ctx, `SELECT `+commentCols("c")+` FROM comments c WHERE c.id = $1`, id))
}

// GetCommentsForShare reads and locks comments in id order until the current transaction finishes.
// The outbox worker uses this to linearize deletion with the decision to send notifications.
func (s *Store) GetCommentsForShare(ctx context.Context, ids []int64) (map[int64]Comment, error) {
	if _, inTx := s.db.(pgx.Tx); !inTx {
		return nil, errors.New("GetCommentsForShare 必须在 Store.Tx 内调用")
	}
	comments := make(map[int64]Comment, len(ids))
	if len(ids) == 0 {
		return comments, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT `+commentCols("c")+`
		FROM comments c
		WHERE c.id = ANY($1)
		ORDER BY c.id
		FOR SHARE`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var comment Comment
		if err := rows.Scan(comment.scanDests()...); err != nil {
			return nil, err
		}
		comments[comment.ID] = comment
	}
	return comments, rows.Err()
}

func (s *Store) GetCommentWithUser(ctx context.Context, id int64) (*CommentWithUser, error) {
	var cw CommentWithUser
	err := s.db.QueryRow(ctx, `
		SELECT `+commentCols("c")+`, `+userCols("u")+`
		FROM comments c JOIN users u ON u.id = c.user_id
		WHERE c.id = $1`, id).Scan(append(cw.scanDests(), cw.Author.scanDests()...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &cw, nil
}

func (s *Store) UpdateCommentBody(ctx context.Context, id int64, bodyMD, bodyHTML string) (*Comment, error) {
	return scanComment(s.db.QueryRow(ctx, `
		UPDATE comments SET body_md = $2, body_html = $3, edited_at = now()
		WHERE id = $1 AND deleted_at IS NULL
		RETURNING `+commentCols("comments"), id, bodyMD, bodyHTML))
}

// UpdateAdminCommentBody also permits editing soft-deleted comments without restoring them.
// Callers must authorize the owner and include the edit in an audited transaction.
func (s *Store) UpdateAdminCommentBody(ctx context.Context, id int64, bodyMD, bodyHTML string) (*Comment, error) {
	return scanComment(s.db.QueryRow(ctx, `
		UPDATE comments SET body_md = $2, body_html = $3, edited_at = now()
		WHERE id = $1
		RETURNING `+commentCols("comments"), id, bodyMD, bodyHTML))
}

func (s *Store) SoftDeleteComment(ctx context.Context, id int64) error {
	tag, err := s.db.Exec(ctx, `UPDATE comments SET deleted_at = now() WHERE id = $1 AND deleted_at IS NULL`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return s.commentStateError(ctx, id)
	}
	return nil
}

// RestoreComment 只恢复当前已软删除的评论，并永久取消尚未发送的历史通知。
func (s *Store) RestoreComment(ctx context.Context, id int64) error {
	// worker 按 outbox → comment 的顺序加锁；恢复沿用同一顺序，避免锁顺序反转。
	var restored bool
	var cancelled int64
	err := s.db.QueryRow(ctx, `
		WITH locked_mail AS MATERIALIZED (
			SELECT id
			FROM email_outbox
			WHERE comment_id = $1 AND status IN ('pending', 'dead')
			ORDER BY id
			FOR UPDATE
		), restored_comment AS MATERIALIZED (
			UPDATE comments
			SET deleted_at = NULL
			WHERE id = $1 AND deleted_at IS NOT NULL
			  AND (SELECT count(*) FROM locked_mail) >= 0
			RETURNING id
		), cancelled_mail AS (
			UPDATE email_outbox
			SET status = 'cancelled'
			WHERE id IN (SELECT id FROM locked_mail)
			  AND EXISTS (SELECT 1 FROM restored_comment)
			RETURNING id
		)
		SELECT EXISTS (SELECT 1 FROM restored_comment), (SELECT count(*) FROM cancelled_mail)`, id).Scan(&restored, &cancelled)
	if err != nil {
		return err
	}
	if !restored {
		return s.commentStateError(ctx, id)
	}
	return nil
}

func (s *Store) commentStateError(ctx context.Context, id int64) error {
	var exists bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM comments WHERE id = $1)`, id).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return apperr.ErrConflict
	}
	return apperr.ErrNotFound
}

func (s *Store) SoftDeleteUserComments(ctx context.Context, userID int64) (int64, error) {
	if _, inTx := s.db.(pgx.Tx); !inTx {
		return 0, errors.New("SoftDeleteUserComments 必须在 Store.Tx 内调用")
	}
	// 先取得写意向表锁再锁行，避免与 rerender 的更强表锁形成锁升级环。
	if _, err := s.db.Exec(ctx, `LOCK TABLE comments IN ROW EXCLUSIVE MODE`); err != nil {
		return 0, err
	}
	rows, err := s.db.Query(ctx, `
		SELECT id
		FROM comments
		WHERE user_id = $1 AND deleted_at IS NULL
		ORDER BY id
		FOR UPDATE`, userID)
	if err != nil {
		return 0, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	tag, err := s.db.Exec(ctx, `UPDATE comments SET deleted_at = now() WHERE id = ANY($1)`, ids)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// UserCommentTimesSince 返回该用户自 since 起的评论时间（升序，含已删除），供限速判断。
func (s *Store) UserCommentTimesSince(ctx context.Context, userID int64, since time.Time) ([]time.Time, error) {
	rows, err := s.db.Query(ctx, `SELECT created_at FROM comments WHERE user_id = $1 AND created_at >= $2 ORDER BY created_at`, userID, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []time.Time
	for rows.Next() {
		var t time.Time
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Cursor 是顶层评论分页游标：上一页最后一条的 (created_at, id)。
type Cursor struct {
	CreatedAt time.Time
	ID        int64
}

// RecentCommentRow 是公开最近评论所需的固定安全投影，不读取邮箱、Markdown 或用户状态。
type RecentCommentRow struct {
	ID          int64
	ParentID    *int64
	CreatedAt   time.Time
	BodyHTML    string
	PageKey     string
	PageTitle   string
	AuthorID    int64
	AuthorLogin string
	AuthorName  string
}

// ListRecentComments 按 (created_at,id) 倒序读取未删除评论。
func (s *Store) ListRecentComments(ctx context.Context, after *Cursor, limit int) ([]RecentCommentRow, error) {
	var createdAt *time.Time
	var id int64
	if after != nil {
		createdAt = &after.CreatedAt
		id = after.ID
	}
	rows, err := s.db.Query(ctx, `
		SELECT c.id, c.parent_id, c.created_at, c.body_html,
		       p.key, p.title, u.id, u.login, u.name
		FROM comments c
		JOIN pages p ON p.id = c.page_id
		JOIN users u ON u.id = c.user_id
		WHERE c.deleted_at IS NULL
		  AND ($1::timestamptz IS NULL OR (c.created_at, c.id) < ($1::timestamptz, $2::bigint))
		ORDER BY c.created_at DESC, c.id DESC
		LIMIT $3`, createdAt, id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RecentCommentRow{}
	for rows.Next() {
		var row RecentCommentRow
		if err := rows.Scan(
			&row.ID, &row.ParentID, &row.CreatedAt, &row.BodyHTML,
			&row.PageKey, &row.PageTitle, &row.AuthorID, &row.AuthorLogin, &row.AuthorName,
		); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

type CommentOrder string

const (
	CommentOrderAsc  CommentOrder = "asc"
	CommentOrderDesc CommentOrder = "desc"
)

// ListRootComments 按 (created_at, id) 和指定方向取顶层评论（含已删除），after 为 nil 表示从头开始。
// order 必须来自 CommentOrderAsc/CommentOrderDesc，不能直接使用请求文本。
func (s *Store) ListRootComments(ctx context.Context, pageID int64, order CommentOrder, after *Cursor, limit int) ([]CommentWithUser, error) {
	var cAt *time.Time
	var cID *int64
	if after != nil {
		cAt, cID = &after.CreatedAt, &after.ID
	}
	comparison, direction := ">", "ASC"
	if order == CommentOrderDesc {
		comparison, direction = "<", "DESC"
	}
	rows, err := s.db.Query(ctx, fmt.Sprintf(`
		SELECT `+commentCols("c")+`, `+userCols("u")+`
		FROM comments c JOIN users u ON u.id = c.user_id
		WHERE c.page_id = $1 AND c.parent_id IS NULL
		  AND ($2::timestamptz IS NULL OR (c.created_at, c.id) %s ($2::timestamptz, $3::bigint))
		ORDER BY c.created_at %s, c.id %s
		LIMIT $4`, comparison, direction, direction), pageID, cAt, cID, limit)
	if err != nil {
		return nil, err
	}
	return scanCommentsWithUsers(rows)
}

// FindRootCommentID 返回页面内目标评论所属的顶层评论。目标不在该页面或父链无合法根时返回 NotFound。
func (s *Store) FindRootCommentID(ctx context.Context, pageID, commentID int64) (int64, error) {
	var rootID int64
	err := s.db.QueryRow(ctx, `
		WITH RECURSIVE ancestors AS (
			SELECT id, parent_id, page_id
			FROM comments
			WHERE id = $2 AND page_id = $1
			UNION ALL
			SELECT parent.id, parent.parent_id, parent.page_id
			FROM comments parent
			JOIN ancestors child ON child.parent_id = parent.id
			WHERE parent.page_id = $1
		)
		SELECT id
		FROM ancestors
		WHERE parent_id IS NULL
		LIMIT 1`, pageID, commentID).Scan(&rootID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, apperr.ErrNotFound
	}
	return rootID, err
}

// ListDescendants 用递归 CTE 取这些顶层评论的全部后代（含已删除），按 (created_at, id) 升序。
func (s *Store) ListDescendants(ctx context.Context, rootIDs []int64) ([]CommentWithUser, error) {
	if len(rootIDs) == 0 {
		return nil, nil
	}
	rows, err := s.db.Query(ctx, `
		WITH RECURSIVE sub AS (
			SELECT c.* FROM comments c WHERE c.parent_id = ANY($1::bigint[])
			UNION ALL
			SELECT c.* FROM comments c JOIN sub ON c.parent_id = sub.id
		)
		SELECT `+commentCols("c")+`, `+userCols("u")+`
		FROM sub c JOIN users u ON u.id = c.user_id
		ORDER BY c.created_at, c.id`, rootIDs)
	if err != nil {
		return nil, err
	}
	return scanCommentsWithUsers(rows)
}

func (s *Store) CountPageComments(ctx context.Context, pageID int64) (int, error) {
	var n int
	err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM comments WHERE page_id = $1 AND deleted_at IS NULL`, pageID).Scan(&n)
	return n, err
}

func (s *Store) CountCommentsByPageKeys(ctx context.Context, keys []string) (map[string]int, error) {
	out := map[string]int{}
	if len(keys) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT p.key, COUNT(c.id)
		FROM pages p LEFT JOIN comments c ON c.page_id = p.id AND c.deleted_at IS NULL
		WHERE p.key = ANY($1::text[])
		GROUP BY p.key`, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var n int
		if err := rows.Scan(&key, &n); err != nil {
			return nil, err
		}
		out[key] = n
	}
	return out, rows.Err()
}
