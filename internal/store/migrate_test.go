package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestMigrate_CreatesTablesAndIsIdempotent(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()

	// storetest.Open 已经迁移过一次；再跑一次必须无错。
	require.NoError(t, s.Migrate(ctx))

	for _, table := range []string{"users", "sessions", "pages", "comments", "reactions", "email_outbox", "admin_jobs", "admin_audit_logs"} {
		var exists bool
		err := s.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists)
		require.NoError(t, err)
		assert.True(t, exists, "表 %s 应存在", table)
	}

	owner, err := s.UpsertUserFromOAuth(ctx, store.UpsertUserParams{
		GitHubID: 1, Login: "owner", Name: "Owner", AvatarURL: "https://a/owner",
	})
	require.NoError(t, err)

	var queuedID int64
	require.NoError(t, s.QueryRow(ctx, `
		INSERT INTO admin_jobs (kind, status, requested_by)
		VALUES ('import_giscus', 'queued', $1)
		RETURNING id`, owner.ID).Scan(&queuedID))
	require.NotZero(t, queuedID)

	var runningID int64
	err = s.QueryRow(ctx, `
		INSERT INTO admin_jobs (kind, status, requested_by)
		VALUES ('rerender', 'running', $1)
		RETURNING id`, owner.ID).Scan(&runningID)
	require.Error(t, err)
	var pgErr *pgconn.PgError
	require.True(t, errors.As(err, &pgErr))
	assert.Equal(t, "23505", pgErr.Code)
	assert.Equal(t, "admin_jobs_one_active_idx", pgErr.ConstraintName)

	var succeededID int64
	require.NoError(t, s.QueryRow(ctx, `
		INSERT INTO admin_jobs (kind, status, requested_by)
		VALUES ('rerender', 'succeeded', $1)
		RETURNING id`, owner.ID).Scan(&succeededID))
	require.NotZero(t, succeededID)
}
