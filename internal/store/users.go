package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/senshinya/blog-comment/internal/apperr"
)

type User struct {
	ID            int64
	GitHubID      int64
	Login         string
	Name          string
	AvatarURL     string
	Email         *string
	EmailSource   *string
	NotifyReplies bool
	BannedAt      *time.Time
	BanReason     *string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

func (u *User) Banned() bool { return u.BannedAt != nil }

var userColumns = []string{
	"id", "github_id", "login", "name", "avatar_url", "email", "email_source",
	"notify_replies", "banned_at", "ban_reason", "created_at", "updated_at",
}

// prefixCols 生成带别名的列清单：prefixCols("u", [a b]) → "u.a, u.b"。
func prefixCols(alias string, cols []string) string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = alias + "." + c
	}
	return strings.Join(out, ", ")
}

func userCols(alias string) string { return prefixCols(alias, userColumns) }

func (u *User) scanDests() []any {
	return []any{
		&u.ID, &u.GitHubID, &u.Login, &u.Name, &u.AvatarURL, &u.Email, &u.EmailSource,
		&u.NotifyReplies, &u.BannedAt, &u.BanReason, &u.CreatedAt, &u.UpdatedAt,
	}
}

func scanUser(row pgx.Row) (*User, error) {
	var u User
	if err := row.Scan(u.scanDests()...); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, apperr.ErrNotFound
		}
		return nil, err
	}
	return &u, nil
}

type UpsertUserParams struct {
	GitHubID  int64
	Login     string
	Name      string
	AvatarURL string
	Email     *string // 已验证的主邮箱；nil 表示没取到
}

// UpsertUserFromOAuth 登录时调用：按 github_id 新建或刷新资料。
// 取到邮箱则覆盖并标记来源 oauth；没取到则保留库中现有值。
func (s *Store) UpsertUserFromOAuth(ctx context.Context, p UpsertUserParams) (*User, error) {
	row := s.db.QueryRow(ctx, `
		INSERT INTO users (github_id, login, name, avatar_url, email, email_source)
		VALUES ($1, $2, $3, $4, $5, CASE WHEN $5::text IS NULL THEN NULL ELSE 'oauth' END)
		ON CONFLICT (github_id) DO UPDATE SET
			login        = EXCLUDED.login,
			name         = EXCLUDED.name,
			avatar_url   = EXCLUDED.avatar_url,
			email        = COALESCE(EXCLUDED.email, users.email),
			email_source = CASE WHEN EXCLUDED.email IS NOT NULL THEN 'oauth' ELSE users.email_source END,
			updated_at   = now()
		RETURNING `+userCols("users"),
		p.GitHubID, p.Login, p.Name, p.AvatarURL, p.Email)
	return scanUser(row)
}

func (s *Store) GetUser(ctx context.Context, id int64) (*User, error) {
	return scanUser(s.db.QueryRow(ctx, `SELECT `+userCols("u")+` FROM users u WHERE u.id = $1`, id))
}

func (s *Store) SetNotifyReplies(ctx context.Context, userID int64, on bool) error {
	tag, err := s.db.Exec(ctx, `UPDATE users SET notify_replies = $2, updated_at = now() WHERE id = $1`, userID, on)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return apperr.ErrNotFound
	}
	return nil
}

func (s *Store) BanUser(ctx context.Context, userID int64, reason string) (*User, error) {
	return scanUser(s.db.QueryRow(ctx, `
		UPDATE users SET banned_at = now(), ban_reason = NULLIF($2, ''), updated_at = now()
		WHERE id = $1
		RETURNING `+userCols("users"), userID, reason))
}

func (s *Store) UnbanUser(ctx context.Context, userID int64) (*User, error) {
	return scanUser(s.db.QueryRow(ctx, `
		UPDATE users SET banned_at = NULL, ban_reason = NULL, updated_at = now()
		WHERE id = $1
		RETURNING `+userCols("users"), userID))
}

func (s *Store) ListBannedUsers(ctx context.Context) ([]User, error) {
	rows, err := s.db.Query(ctx, `SELECT `+userCols("u")+` FROM users u WHERE u.banned_at IS NOT NULL ORDER BY u.banned_at DESC, u.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		var u User
		if err := rows.Scan(u.scanDests()...); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}
