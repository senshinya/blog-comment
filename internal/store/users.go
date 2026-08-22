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

type ImportUserParams struct {
	GitHubID    int64
	Login       string
	Name        string
	AvatarURL   string
	Email       *string // 导入器解析到的邮箱；nil 表示没解析到
	EmailSource *string // public_profile / commit；与 Email 同时为 nil 或同时非 nil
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

// UpsertUserFromImport 导入器用：刷新资料；邮箱按 oauth > public_profile > commit 的优先级写入，同级可刷新。
// 第二个返回值表示是否新建了用户。
func (s *Store) UpsertUserFromImport(ctx context.Context, p ImportUserParams) (*User, bool, error) {
	if (p.Email == nil) != (p.EmailSource == nil) {
		return nil, false, errors.New("导入用户的 Email 与 EmailSource 必须同时提供")
	}
	if p.Email != nil {
		if strings.TrimSpace(*p.Email) == "" {
			return nil, false, errors.New("导入用户的 Email 不能为空白")
		}
		if *p.EmailSource != "public_profile" && *p.EmailSource != "commit" {
			return nil, false, errors.New("导入用户的 EmailSource 必须是 public_profile 或 commit")
		}
	}

	var u User
	var inserted bool
	err := s.db.QueryRow(ctx, `
		INSERT INTO users (github_id, login, name, avatar_url, email, email_source)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (github_id) DO UPDATE SET
			login        = EXCLUDED.login,
			name         = EXCLUDED.name,
			avatar_url   = EXCLUDED.avatar_url,
			email        = CASE WHEN users.email_source = 'oauth' THEN users.email
			                    WHEN users.email_source = 'public_profile' AND EXCLUDED.email_source = 'commit' THEN users.email
			                    WHEN EXCLUDED.email IS NOT NULL THEN EXCLUDED.email
			                    ELSE users.email END,
			email_source = CASE WHEN users.email_source = 'oauth' THEN users.email_source
			                    WHEN users.email_source = 'public_profile' AND EXCLUDED.email_source = 'commit' THEN users.email_source
			                    WHEN EXCLUDED.email IS NOT NULL THEN EXCLUDED.email_source
			                    ELSE users.email_source END,
			updated_at   = now()
		RETURNING `+userCols("users")+`, (xmax = 0) AS inserted`,
		p.GitHubID, p.Login, p.Name, p.AvatarURL, p.Email, p.EmailSource,
	).Scan(append(u.scanDests(), &inserted)...)
	if err != nil {
		return nil, false, err
	}
	return &u, inserted, nil
}

func (s *Store) GetUser(ctx context.Context, id int64) (*User, error) {
	return scanUser(s.db.QueryRow(ctx, `SELECT `+userCols("u")+` FROM users u WHERE u.id = $1`, id))
}

func (s *Store) SetNotifyReplies(ctx context.Context, userID int64, on bool) error {
	return s.Tx(ctx, func(tx *Store) error {
		if err := tx.lockNotificationState(ctx); err != nil {
			return err
		}
		tag, err := tx.db.Exec(ctx, `UPDATE users SET notify_replies = $2, updated_at = now() WHERE id = $1`, userID, on)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.ErrNotFound
		}
		if on {
			return nil
		}
		_, err = tx.db.Exec(ctx, `
			UPDATE email_outbox
			SET status = 'cancelled'
			WHERE recipient_user_id = $1
			  AND kind IN ('reply', 'page_subscription')
			  AND status IN ('pending', 'dead')`, userID)
		return err
	})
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
