// Package comment 承载评论、页面、reaction、封禁的领域规则。
package comment

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/senshinya/blog-comment/internal/apperr"
)

const MaxKeyLen = 512

// NormalizeKey 把客户端传来的 pathname 规范化成 page key。
func NormalizeKey(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", apperr.Invalid("key", "不是合法 UTF-8")
	}
	k := raw
	if i := strings.IndexAny(k, "?#"); i >= 0 {
		k = k[:i]
	}
	if !strings.HasPrefix(k, "/") {
		return "", apperr.Invalid("key", "必须以 / 开头")
	}
	for _, r := range k {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return "", apperr.Invalid("key", "不能包含空白或控制字符")
		}
	}
	for strings.Contains(k, "//") {
		k = strings.ReplaceAll(k, "//", "/")
	}
	for _, seg := range strings.Split(k, "/") {
		if seg == ".." {
			return "", apperr.Invalid("key", "不能包含 .. 段")
		}
	}
	if len(k) > 1 {
		k = strings.TrimRight(k, "/")
	}
	if len(k) > MaxKeyLen {
		return "", apperr.Invalid("key", "过长")
	}
	return k, nil
}

// Emojis 是允许的 reaction 集合，名字沿用 GitHub。
var Emojis = []string{"+1", "-1", "laugh", "hooray", "confused", "heart", "rocket", "eyes"}

func ValidEmoji(e string) bool {
	for _, x := range Emojis {
		if x == e {
			return true
		}
	}
	return false
}
