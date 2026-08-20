package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/senshinya/blog-comment/internal/store"
)

// runMigrate 只需要 DATABASE_URL，不要求完整配置。
func runMigrate(ctx context.Context, _ []string, stdout io.Writer) error {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return errors.New("DATABASE_URL 未设置")
	}
	st, err := store.New(ctx, url)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "migration 完成")
	return nil
}
