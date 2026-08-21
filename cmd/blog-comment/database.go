package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/senshinya/blog-comment/internal/store"
)

var errDatabaseURLMissing = errors.New("DATABASE_URL 未设置")

// databaseURLFromEnv validates presence without rewriting the DSN that will be
// passed to pgx. In particular, nonblank surrounding whitespace is not trimmed.
func databaseURLFromEnv() (string, error) {
	databaseURL := os.Getenv("DATABASE_URL")
	if strings.TrimSpace(databaseURL) == "" {
		return "", errDatabaseURLMissing
	}
	return databaseURL, nil
}

// openCommandDatabase keeps connection details out of command errors while
// preserving cancellation and deadline causes for callers using errors.Is.
func openCommandDatabase(ctx context.Context, databaseURL string) (*store.Store, error) {
	st, err := store.New(ctx, databaseURL)
	if err == nil {
		return st, nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, fmt.Errorf("连接数据库: %w", ctxErr)
	}
	if errors.Is(err, context.Canceled) {
		return nil, fmt.Errorf("连接数据库: %w", context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, fmt.Errorf("连接数据库: %w", context.DeadlineExceeded)
	}
	return nil, errors.New("连接数据库失败（检查 DATABASE_URL 与数据库状态）")
}
