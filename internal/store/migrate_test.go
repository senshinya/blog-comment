package store_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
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
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL 未设置，跳过数据库集成测试")
	}
	ctx := context.Background()
	db, err := sql.Open("pgx", url)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	goose.SetBaseFS(migrations.FS)
	require.NoError(t, goose.SetDialect("postgres"))
	require.NoError(t, goose.UpContext(ctx, db, "."))
	require.NoError(t, goose.DownToContext(ctx, db, ".", 3))
	t.Cleanup(func() { require.NoError(t, goose.UpContext(context.Background(), db, ".")) })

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
			to_email, subject, body_text, body_html, kind, comment_id, status, next_attempt_at
		) VALUES
			('parent@example.com', 'reply subject', 'reply text', '<p>reply mail</p>', 'reply', $1, 'dead', now()),
			('owner@example.com', 'owner subject', 'owner text', '<p>owner mail</p>', 'owner_new_comment', $1, 'sent', now())`, replyID)
	require.NoError(t, err)

	require.NoError(t, goose.UpContext(ctx, db, "."))
	rows, err := db.QueryContext(ctx, `
		SELECT kind, recipient_user_id, subscription_page_id, status, subject, body_text
		FROM email_outbox ORDER BY id`)
	require.NoError(t, err)
	defer rows.Close()

	require.True(t, rows.Next())
	var kind, status, subject, bodyText string
	var recipient, subscriptionPage sql.NullInt64
	require.NoError(t, rows.Scan(&kind, &recipient, &subscriptionPage, &status, &subject, &bodyText))
	assert.Equal(t, "reply", kind)
	assert.Equal(t, parentID, recipient.Int64)
	assert.True(t, recipient.Valid)
	assert.False(t, subscriptionPage.Valid)
	assert.Equal(t, "dead", status)
	assert.Equal(t, "reply subject", subject)
	assert.Equal(t, "reply text", bodyText)

	require.True(t, rows.Next())
	require.NoError(t, rows.Scan(&kind, &recipient, &subscriptionPage, &status, &subject, &bodyText))
	assert.Equal(t, "owner_new_comment", kind)
	assert.False(t, recipient.Valid)
	assert.False(t, subscriptionPage.Valid)
	assert.Equal(t, "sent", status)
	assert.Equal(t, "owner subject", subject)
	assert.Equal(t, "owner text", bodyText)
	assert.False(t, rows.Next())
}
