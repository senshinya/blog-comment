package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/senshinya/blog-comment/internal/markdown"
	"github.com/senshinya/blog-comment/internal/store"
)

// runRerender 分批用当前渲染管线重算全部评论的 body_html（含已删除），不改 edited_at。
// 用于 Markdown 规则或消毒策略变更后刷新历史数据。
func runRerender(ctx context.Context, args []string, stdout io.Writer) error {
	if stdout == nil {
		stdout = io.Discard
	}
	fs := flag.NewFlagSet("rerender", flag.ContinueOnError)
	fs.SetOutput(stdout)
	batch := fs.Int("batch", 500, "每批条数")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *batch <= 0 {
		return errors.New("--batch 必须为正整数")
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

	var after int64
	total, updated := 0, 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		comments, err := st.ListCommentsAfter(ctx, after, *batch)
		if err != nil {
			return fmt.Errorf("读取评论: %w", err)
		}
		if len(comments) == 0 {
			break
		}
		for _, comment := range comments {
			changed, err := rerenderComment(ctx, st, comment)
			if err != nil {
				return err
			}
			if changed {
				updated++
			}
			total++
			after = comment.ID
		}
		if _, err := fmt.Fprintf(stdout, "已处理 %d 条…\n", total); err != nil {
			return fmt.Errorf("写 rerender 进度: %w", err)
		}
	}
	if _, err := fmt.Fprintf(stdout, "rerender 完成：共 %d 条，更新 %d 条\n", total, updated); err != nil {
		return fmt.Errorf("写 rerender 汇总: %w", err)
	}
	return nil
}

func rerenderComment(ctx context.Context, st *store.Store, comment store.Comment) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, fmt.Errorf("重渲染评论 %d: %w", comment.ID, err)
	}
	html, err := markdown.Render(comment.BodyMD)
	if err != nil {
		return false, fmt.Errorf("渲染评论 %d: %w", comment.ID, err)
	}
	if err := ctx.Err(); err != nil {
		return false, fmt.Errorf("重渲染评论 %d: %w", comment.ID, err)
	}
	if html == comment.BodyHTML {
		return false, nil
	}
	if err := st.UpdateCommentHTML(ctx, comment.ID, html); err != nil {
		return false, fmt.Errorf("更新评论 %d: %w", comment.ID, err)
	}
	return true, nil
}
