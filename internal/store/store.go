// Package store 是 PostgreSQL 访问层：手写 SQL，pgx 直连。
package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DB 是 *pgxpool.Pool 与 pgx.Tx 的公共子集。
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type Store struct {
	pool *pgxpool.Pool
	db   DB
}

func New(ctx context.Context, databaseURL string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("解析 DATABASE_URL: %w", err)
	}
	cfg.MaxConns = 10
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("创建连接池: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("连接数据库: %w", err)
	}
	return &Store{pool: pool, db: pool}, nil
}

func (s *Store) Close()                         { s.pool.Close() }
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// QueryRow 暴露给测试做断言；业务代码应通过各领域方法访问。
func (s *Store) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return s.db.QueryRow(ctx, sql, args...)
}

// Tx 在一个事务里执行 fn；fn 拿到的 *Store 只有 Exec/Query/QueryRow（以及基于它们的
// 各领域方法）绑定该事务，返回 error 即回滚，返回 nil 即提交。
// 注意：该 *Store 上的 Close、Ping、Migrate 作用于共享的连接池而非事务，
// 不得在 fn 内调用——Close 会关掉整个池。
// 已处于事务中的 Store 再调用 Tx 时直接复用当前事务。
func (s *Store) Tx(ctx context.Context, fn func(tx *Store) error) error {
	if _, inTx := s.db.(pgx.Tx); inTx {
		return fn(s)
	}
	pgtx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer pgtx.Rollback(ctx) //nolint:errcheck // 提交后回滚是 no-op
	if err := fn(&Store{pool: s.pool, db: pgtx}); err != nil {
		return err
	}
	return pgtx.Commit(ctx)
}
