package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/senshinya/blog-comment/internal/apperr"
)

type Page struct {
	ID        int64
	Key       string
	Title     string
	CreatedAt time.Time
	UpdatedAt time.Time
}

var pageColumns = []string{"id", "key", "title", "created_at", "updated_at"}

func pageCols(alias string) string { return prefixCols(alias, pageColumns) }

func (p *Page) scanDests() []any {
	return []any{&p.ID, &p.Key, &p.Title, &p.CreatedAt, &p.UpdatedAt}
}

func scanPage(row pgx.Row) (*Page, error) {
	var p Page
	if err := row.Scan(p.scanDests()...); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, apperr.ErrNotFound
		}
		return nil, err
	}
	return &p, nil
}

// UpsertPage 新建或刷新页面；title 为空时保留已有标题。
func (s *Store) UpsertPage(ctx context.Context, key, title string) (*Page, error) {
	return scanPage(s.db.QueryRow(ctx, `
		INSERT INTO pages (key, title) VALUES ($1, $2)
		ON CONFLICT (key) DO UPDATE SET
			title      = CASE WHEN EXCLUDED.title <> '' THEN EXCLUDED.title ELSE pages.title END,
			updated_at = now()
		RETURNING `+pageCols("pages"), key, title))
}

func (s *Store) GetPageByKey(ctx context.Context, key string) (*Page, error) {
	return scanPage(s.db.QueryRow(ctx, `SELECT `+pageCols("p")+` FROM pages p WHERE p.key = $1`, key))
}

func (s *Store) GetPagesByKeys(ctx context.Context, keys []string) (map[string]*Page, error) {
	out := map[string]*Page{}
	if len(keys) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `SELECT `+pageCols("p")+` FROM pages p WHERE p.key = ANY($1::text[])`, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p Page
		if err := rows.Scan(p.scanDests()...); err != nil {
			return nil, err
		}
		out[p.Key] = &p
	}
	return out, rows.Err()
}
