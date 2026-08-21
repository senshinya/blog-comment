// Package apperr 定义跨层共享的领域错误；HTTP 层据此映射状态码。
package apperr

import (
	"errors"
	"fmt"
	"math"
	"time"
)

var (
	ErrUnauthorized = errors.New("需要登录")
	ErrForbidden    = errors.New("没有权限")
	ErrBanned       = errors.New("账号已被封禁")
	ErrNotFound     = errors.New("不存在")
	ErrConflict     = errors.New("状态冲突")
)

// RateLimited 表示触发限速，RetryAfter 为建议等待时长。
type RateLimited struct{ RetryAfter time.Duration }

func (e *RateLimited) Error() string {
	return fmt.Sprintf("发太快了，%d 秒后再试", e.RetryAfterSeconds())
}

// RetryAfterSeconds 向上取整且至少 1 秒。
func (e *RateLimited) RetryAfterSeconds() int {
	s := int(math.Ceil(e.RetryAfter.Seconds()))
	if s < 1 {
		s = 1
	}
	return s
}

// Validation 表示某个字段不合法。
type Validation struct{ Field, Msg string }

func (e *Validation) Error() string { return e.Field + ": " + e.Msg }

func Invalid(field, msg string) error { return &Validation{Field: field, Msg: msg} }
