package main

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMigrate_RejectsWhitespaceDatabaseURL(t *testing.T) {
	t.Setenv("DATABASE_URL", " \t \n")

	err := run(context.Background(), []string{"migrate"}, io.Discard)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "DATABASE_URL 未设置")
}

func TestMigrate_DatabaseErrorDoesNotLeakConfiguration(t *testing.T) {
	const secret = "migrate-database-secret"
	t.Setenv("DATABASE_URL", "postgres://db.example.invalid/blog?connect_timeout="+secret)

	err := run(context.Background(), []string{"migrate"}, io.Discard)
	require.Error(t, err)
	assert.Equal(t, "连接数据库失败（检查 DATABASE_URL 与数据库状态）", err.Error())
	assert.NotContains(t, err.Error(), secret)
	assert.NotContains(t, err.Error(), "db.example.invalid")
	assert.NotContains(t, err.Error(), "connect_timeout")
}

func TestMigrate_DatabaseContextCancellationIsPreservedWithoutConfig(t *testing.T) {
	const secret = "migrate-database-password"
	t.Setenv("DATABASE_URL", "postgres://user:"+secret+"@127.0.0.1:1/blog?sslmode=disable&application_name=private-app")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := run(ctx, []string{"migrate"}, io.Discard)
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
	assert.NotContains(t, err.Error(), secret)
	assert.NotContains(t, err.Error(), "private-app")
	assert.NotContains(t, err.Error(), "127.0.0.1")
}

func TestMigrate_DatabaseDeadlineIsPreservedWithoutConfig(t *testing.T) {
	const secret = "migrate-deadline-password"
	t.Setenv("DATABASE_URL", "postgres://user:"+secret+"@127.0.0.1:1/blog?sslmode=disable&application_name=private-app")
	ctx, cancel := context.WithDeadline(context.Background(), time.Unix(1, 0))
	defer cancel()

	err := run(ctx, []string{"migrate"}, io.Discard)
	require.Error(t, err)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.NotContains(t, err.Error(), secret)
	assert.NotContains(t, err.Error(), "private-app")
	assert.NotContains(t, err.Error(), "127.0.0.1")
}
