package httpapi

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/notify"
	"github.com/senshinya/blog-comment/internal/store"
)

const unsubscribePage = `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>%s</title></head>
<body style="font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Helvetica,Arial,sans-serif;max-width:520px;margin:80px auto;padding:0 16px;color:#24292f;">
<h1 style="font-size:20px;">%s</h1><p style="color:#57606a;">%s</p></body></html>`

func unsubscribeHTML(c *gin.Context, status int, title, desc string) {
	c.Header("Content-Security-Policy", "default-src 'self'")
	c.Header("Cache-Control", "no-store")
	c.Data(status, "text/html; charset=utf-8", []byte(fmtPage(title, desc)))
}

func fmtPage(title, desc string) string {
	// 只插入常量文案，无用户输入，不需要转义。
	return fmt.Sprintf(unsubscribePage, title, title, desc)
}

// unsubscribe 处理邮件里的退订链接：GET 给人点，POST 供 List-Unsubscribe-Post 一键退订。
// 不做 Origin 校验（来源是邮件客户端），效果只有 notify_replies = false。
func unsubscribe(d Deps) gin.HandlerFunc {
	return func(c *gin.Context) {
		scope, err := notify.ParseUnsubscribeToken(d.Cfg.SessionSecret, c.Query("token"))
		if err != nil {
			unsubscribeHTML(c, http.StatusBadRequest, "退订链接无效", "链接可能不完整或已被篡改。你也可以在评论区的通知开关中关闭回复通知。")
			return
		}
		description := "你不会再收到回复或讨论订阅通知。如需重新开启，可在评论区的通知开关中打开。"
		err = d.Store.Tx(c.Request.Context(), func(tx *store.Store) error {
			switch scope.Kind {
			case notify.UnsubscribeGlobal:
				err := tx.SetNotifyReplies(c.Request.Context(), scope.UserID, false)
				if errors.Is(err, apperr.ErrNotFound) {
					return nil
				}
				return err
			case notify.UnsubscribePage:
				if scope.PageID == nil {
					return notify.ErrBadToken
				}
				if err := tx.SetPageSubscription(c.Request.Context(), scope.UserID, *scope.PageID, false); err != nil {
					return err
				}
				return tx.CancelPageSubscriptionMail(c.Request.Context(), scope.UserID, *scope.PageID)
			default:
				return notify.ErrBadToken
			}
		})
		if err != nil {
			writeError(c, err)
			return
		}
		if scope.Kind == notify.UnsubscribePage {
			description = "你不会再收到这篇讨论的订阅通知；全局通知开关与其他讨论订阅保持不变。"
		}
		unsubscribeHTML(c, http.StatusOK, "已退订", description)
	}
}
