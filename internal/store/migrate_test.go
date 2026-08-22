package store_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
	"github.com/senshinya/blog-comment/migrations"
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

func TestMigrate_PublicCommentFeatures(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()

	var subscriptions bool
	require.NoError(t, s.QueryRow(ctx, `SELECT to_regclass('page_subscriptions') IS NOT NULL`).Scan(&subscriptions))
	assert.True(t, subscriptions)

	for _, column := range []string{"recipient_user_id", "subscription_page_id"} {
		var exists bool
		require.NoError(t, s.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM information_schema.columns
				WHERE table_schema = current_schema()
				  AND table_name = 'email_outbox'
				  AND column_name = $1
			)`, column).Scan(&exists))
		assert.True(t, exists, "email_outbox.%s 应存在", column)
	}

	for _, index := range []string{
		"page_subscriptions_page_user_idx",
		"email_outbox_recipient_unsent_idx",
		"comments_recent_live_idx",
	} {
		var exists bool
		require.NoError(t, s.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, index).Scan(&exists))
		assert.True(t, exists, "索引 %s 应存在", index)
	}
}

func TestMigrate_PublicCommentFeaturesBackfillsExistingReplyRecipients(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL 未设置，跳过数据库集成测试")
	}
	ctx := context.Background()
	baseConfig, err := pgx.ParseConfig(databaseURL)
	require.NoError(t, err)
	adminConfig := baseConfig.Copy()
	adminConfig.Database = "postgres"
	adminDB := stdlib.OpenDB(*adminConfig)
	t.Cleanup(func() {
		if closeErr := adminDB.Close(); closeErr != nil {
			t.Errorf("close migration admin database: %v", closeErr)
		}
	})
	require.NoError(t, adminDB.PingContext(ctx))

	databaseName := fmt.Sprintf("blog_comment_migrate_%d", time.Now().UnixNano())
	_, err = adminDB.ExecContext(ctx, `CREATE DATABASE `+pgx.Identifier{databaseName}.Sanitize())
	require.NoError(t, err)
	tempConfig := baseConfig.Copy()
	tempConfig.Database = databaseName
	db := stdlib.OpenDB(*tempConfig)
	t.Cleanup(func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Errorf("close temporary migration database: %v", closeErr)
		}
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		_, terminateErr := adminDB.ExecContext(cleanupCtx, `
			SELECT pg_terminate_backend(pid) FROM pg_stat_activity
			WHERE datname = $1 AND pid <> pg_backend_pid()`, databaseName)
		if terminateErr != nil {
			t.Errorf("terminate temporary migration database sessions: %v", terminateErr)
		}
		_, dropErr := adminDB.ExecContext(cleanupCtx, `DROP DATABASE `+pgx.Identifier{databaseName}.Sanitize())
		if dropErr != nil {
			t.Errorf("drop temporary migration database %s: %v", databaseName, dropErr)
		}
	})
	require.NoError(t, db.PingContext(ctx))

	goose.SetBaseFS(migrations.FS)
	require.NoError(t, goose.SetDialect("postgres"))
	require.NoError(t, goose.UpToContext(ctx, db, ".", 3))

	var parentID, authorID, pageID, rootID, replyID int64
	require.NoError(t, db.QueryRowContext(ctx, `
		INSERT INTO users (github_id, login, name, avatar_url)
		VALUES (81001, 'parent', 'Parent', 'https://avatars.githubusercontent.com/u/81001')
		RETURNING id`).Scan(&parentID))
	require.NoError(t, db.QueryRowContext(ctx, `
		INSERT INTO users (github_id, login, name, avatar_url)
		VALUES (81002, 'author', 'Author', 'https://avatars.githubusercontent.com/u/81002')
		RETURNING id`).Scan(&authorID))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO pages (key, title) VALUES ('/migration-backfill', 'M') RETURNING id`).Scan(&pageID))
	require.NoError(t, db.QueryRowContext(ctx, `
		INSERT INTO comments (page_id, user_id, depth, body_md, body_html)
		VALUES ($1, $2, 0, 'root', '<p>root</p>') RETURNING id`, pageID, parentID).Scan(&rootID))
	require.NoError(t, db.QueryRowContext(ctx, `
		INSERT INTO comments (page_id, parent_id, user_id, depth, body_md, body_html)
		VALUES ($1, $2, $3, 1, 'reply', '<p>reply</p>') RETURNING id`, pageID, rootID, authorID).Scan(&replyID))
	_, err = db.ExecContext(ctx, `
		INSERT INTO email_outbox (
			to_email, subject, body_text, body_html, kind, comment_id, status,
			attempts, next_attempt_at, last_error, created_at, sent_at
		) VALUES
			('pending@example.com', 'pending subject', 'pending text', '<p>pending mail</p>', 'reply', $1, 'pending', 1,
			 '2026-08-22 01:02:03+00', 'pending error', '2026-08-20 01:00:00+00', NULL),
			('sent@example.com', 'sent subject', 'sent text', '<p>sent mail</p>', 'reply', $1, 'sent', 2,
			 '2026-08-22 02:02:03+00', NULL, '2026-08-20 02:00:00+00', '2026-08-21 02:00:00+00'),
			('dead@example.com', 'dead subject', 'dead text', '<p>dead mail</p>', 'reply', $1, 'dead', 5,
			 '2026-08-22 03:02:03+00', 'terminal', '2026-08-20 03:00:00+00', NULL),
			('owner@example.com', 'owner subject', 'owner text', '<p>owner mail</p>', 'owner_new_comment', $1, 'sent', 1,
			 '2026-08-22 04:02:03+00', NULL, '2026-08-20 04:00:00+00', '2026-08-21 04:00:00+00')`, replyID)
	require.NoError(t, err)

	var before string
	require.NoError(t, db.QueryRowContext(ctx, `
		SELECT jsonb_agg(to_jsonb(e) ORDER BY e.id)::text FROM email_outbox e`).Scan(&before))

	require.NoError(t, goose.UpContext(ctx, db, "."))
	require.NoError(t, goose.UpContext(ctx, db, "."), "第二次 up 必须幂等")
	var after string
	require.NoError(t, db.QueryRowContext(ctx, `
		SELECT jsonb_agg(to_jsonb(e) - 'recipient_user_id' - 'subscription_page_id' ORDER BY e.id)::text
		FROM email_outbox e`).Scan(&after))
	assert.JSONEq(t, before, after, "v4 只能增加投影列，不得改写已有 outbox 字段")

	rows, err := db.QueryContext(ctx, `SELECT kind, recipient_user_id, subscription_page_id FROM email_outbox ORDER BY id`)
	require.NoError(t, err)
	defer rows.Close()
	for index := range 4 {
		require.True(t, rows.Next())
		var kind string
		var recipient, subscriptionPage sql.NullInt64
		require.NoError(t, rows.Scan(&kind, &recipient, &subscriptionPage))
		assert.False(t, subscriptionPage.Valid)
		if index < 3 {
			assert.Equal(t, "reply", kind)
			assert.Equal(t, parentID, recipient.Int64)
			assert.True(t, recipient.Valid)
		} else {
			assert.Equal(t, "owner_new_comment", kind)
			assert.False(t, recipient.Valid)
		}
	}
	require.False(t, rows.Next())
	require.NoError(t, rows.Err())
	require.NoError(t, rows.Close())

	require.NoError(t, goose.DownToContext(ctx, db, ".", 3))
	var subscriptions bool
	require.NoError(t, db.QueryRowContext(ctx, `SELECT to_regclass('page_subscriptions') IS NOT NULL`).Scan(&subscriptions))
	assert.False(t, subscriptions)
	require.NoError(t, goose.UpContext(ctx, db, "."), "down 到 v3 后必须能重新升级")
	var recipientCount int
	require.NoError(t, db.QueryRowContext(ctx, `
		SELECT count(*) FROM email_outbox WHERE kind = 'reply' AND recipient_user_id = $1`, parentID).Scan(&recipientCount))
	assert.Equal(t, 3, recipientCount)
}
