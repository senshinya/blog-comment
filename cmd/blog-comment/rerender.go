package main

import (
	"context"
	"flag"
	"fmt"
	"io"

	"github.com/senshinya/blog-comment/internal/maintenance"
)

const (
	defaultRerenderBatch = maintenance.DefaultRerenderBatch
	maxRerenderBatch     = maintenance.MaxRerenderBatch
)

// runRerender 分批用当前渲染管线重算全部评论的 body_html（含已删除），不改 edited_at。
// 用于 Markdown 规则或消毒策略变更后刷新历史数据。
func runRerender(ctx context.Context, args []string, stdout io.Writer) error {
	if stdout == nil {
		stdout = io.Discard
	}
	fs := flag.NewFlagSet("rerender", flag.ContinueOnError)
	fs.SetOutput(stdout)
	batch := fs.Int("batch", defaultRerenderBatch, "每批条数（1-10000）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *batch <= 0 || *batch > maxRerenderBatch {
		return fmt.Errorf("--batch 必须在 1 到 %d 之间", maxRerenderBatch)
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("多余参数: %s", fs.Arg(0))
	}

	databaseURL, err := databaseURLFromEnv()
	if err != nil {
		return err
	}
	st, err := openCommandDatabase(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer st.Close()

	result, err := maintenance.Rerender(ctx, st, maintenance.RerenderOptions{
		Batch:    *batch,
		Reporter: textRerenderReporter{writer: stdout},
	})
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(stdout, "rerender 完成：共 %d 条，更新 %d 条\n", result.Processed, result.Updated); err != nil {
		return fmt.Errorf("写 rerender 汇总失败（数据库更新已提交，可安全重跑）: %w", err)
	}
	return nil
}

type textRerenderReporter struct {
	writer io.Writer
}

func (r textRerenderReporter) ReportRerender(_ context.Context, progress maintenance.RerenderProgress) error {
	_, err := fmt.Fprintf(r.writer, "已处理 %d 条…\n", progress.Processed)
	return err
}
