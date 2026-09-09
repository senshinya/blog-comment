package store

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/senshinya/blog-comment/internal/apperr"
)

type AdminCommentPage struct {
	Rows                    []AdminCommentRow
	Page, Total, TotalPages int64
}

// QueryAdminCommentsPage uses one read-only snapshot for the count and rows.
// Its short transaction ends before the response is rendered or another page is requested.
func (s *Store) QueryAdminCommentsPage(ctx context.Context, q AdminCommentQuery, page int64) (*AdminCommentPage, error) {
	if page < 1 {
		return nil, apperr.Invalid("page", "必须是正整数")
	}
	if q.Limit < 1 || q.Limit > 100 {
		return nil, apperr.Invalid("limit", "必须在 1–100 之间")
	}
	if q.BeforeID != 0 {
		return nil, apperr.Invalid("before_id", "不能与 page 同时使用")
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	view := &AdminCommentPage{Page: page}
	err = tx.QueryRow(ctx, `SELECT count(*) FROM comments c JOIN pages p ON p.id = c.page_id
 JOIN users u ON u.id = c.user_id `+adminCommentWhere, adminCommentFilterArgs(q)...).Scan(&view.Total)
	if err != nil {
		return nil, err
	}
	if view.Total == 0 {
		view.Page = 1
	} else {
		view.TotalPages = (view.Total-1)/int64(q.Limit) + 1
		if view.Page > view.TotalPages {
			view.Page = view.TotalPages
		}
	}
	q.offset = (view.Page - 1) * int64(q.Limit)
	snapshot := &Store{pool: s.pool, db: tx}
	view.Rows, err = snapshot.QueryAdminComments(ctx, q)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return view, nil
}
