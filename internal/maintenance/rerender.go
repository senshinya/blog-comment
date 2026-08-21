// Package maintenance 提供可复用的数据库维护任务。
package maintenance

import (
	"context"
	"errors"
	"fmt"

	"github.com/senshinya/blog-comment/internal/markdown"
	"github.com/senshinya/blog-comment/internal/store"
)

const (
	DefaultRerenderBatch = 500
	// 单条记录同时载入 Markdown 与 HTML；一万条足够大，同时限制单批内存占用。
	MaxRerenderBatch = 10_000
)

type RerenderProgress struct {
	Processed int
	Updated   int
}

type RerenderReporter interface {
	ReportRerender(context.Context, RerenderProgress) error
}

type RerenderOptions struct {
	Batch    int
	Reporter RerenderReporter
}

type RerenderResult struct {
	Processed int
	Updated   int
}

// Rerender 在单个事务中分批重算全部评论的 body_html（含已删除），不改 edited_at。
func Rerender(ctx context.Context, st *store.Store, options RerenderOptions) (RerenderResult, error) {
	return rerenderWithRenderer(ctx, st, options, markdown.Render)
}

func rerenderWithRenderer(
	ctx context.Context,
	st *store.Store,
	options RerenderOptions,
	render func(string) (string, error),
) (RerenderResult, error) {
	if options.Batch <= 0 || options.Batch > MaxRerenderBatch {
		return RerenderResult{}, fmt.Errorf("rerender batch 必须在 1 到 %d 之间", MaxRerenderBatch)
	}
	if st == nil {
		return RerenderResult{}, errors.New("rerender Store 不能为空")
	}
	if err := ctx.Err(); err != nil {
		return RerenderResult{}, err
	}

	var result RerenderResult
	err := st.Tx(ctx, func(tx *store.Store) error {
		if err := tx.LockCommentsForRerender(ctx); err != nil {
			return fmt.Errorf("锁定评论表: %w", err)
		}
		var after int64
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			comments, err := tx.ListCommentsAfter(ctx, after, options.Batch)
			if err != nil {
				return fmt.Errorf("读取评论: %w", err)
			}
			if len(comments) == 0 {
				return nil
			}
			for _, comment := range comments {
				changed, err := rerenderComment(ctx, tx, comment, render)
				if err != nil {
					return err
				}
				if changed {
					result.Updated++
				}
				result.Processed++
				after = comment.ID
			}
			if options.Reporter != nil {
				progress := RerenderProgress(result)
				if err := options.Reporter.ReportRerender(ctx, progress); err != nil {
					return fmt.Errorf("写 rerender 进度: %w", err)
				}
			}
		}
	})
	if err != nil {
		return RerenderResult{}, err
	}
	return result, nil
}

func rerenderComment(
	ctx context.Context,
	st *store.Store,
	comment store.Comment,
	render func(string) (string, error),
) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, fmt.Errorf("重渲染评论 %d: %w", comment.ID, err)
	}
	html, err := render(comment.BodyMD)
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
