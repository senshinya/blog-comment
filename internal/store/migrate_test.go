package store_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestMigrate_CreatesTablesAndIsIdempotent(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()

	// storetest.Open 已经迁移过一次；再跑一次必须无错。
	require.NoError(t, s.Migrate(ctx))

	for _, table := range []string{"users", "sessions", "pages", "comments", "reactions", "email_outbox"} {
		var exists bool
		err := s.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists)
		require.NoError(t, err)
		assert.True(t, exists, "表 %s 应存在", table)
	}
}
