package main

import (
	"context"
	"fmt"
	"io"
)

// runMigrate 只需要 DATABASE_URL，不要求完整配置。
func runMigrate(ctx context.Context, _ []string, stdout io.Writer) error {
	databaseURL, err := databaseURLFromEnv()
	if err != nil {
		return err
	}
	st, err := openCommandDatabase(ctx, databaseURL)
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
