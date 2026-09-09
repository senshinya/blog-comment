// Package storetest 为集成测试提供真实 PostgreSQL 连接。
package storetest

import (
	"context"
	"os"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/store"
)

var (
	migrateOnce sync.Once
	migrateErr  error
)

// Open 连接 TEST_DATABASE_URL，首次调用执行 migration，每次调用清空全部表。
// 未设置 TEST_DATABASE_URL 时跳过测试。
func Open(t *testing.T) *store.Store {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL 未设置，跳过数据库集成测试")
	}
	ctx := context.Background()

	s, err := store.New(ctx, url)
	require.NoError(t, err)
	t.Cleanup(s.Close)

	migrateOnce.Do(func() { migrateErr = s.Migrate(ctx) })
	require.NoError(t, migrateErr)

	conn, err := pgx.Connect(ctx, url)
	require.NoError(t, err)
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, `TRUNCATE translation_settings, admin_audit_logs, admin_jobs, email_outbox, reactions, comments, pages, sessions, users RESTART IDENTITY CASCADE`)
	require.NoError(t, err)

	return s
}
