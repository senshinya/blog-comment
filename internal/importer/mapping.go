package importer

import (
	"regexp"
	"strings"

	"github.com/senshinya/blog-comment/internal/comment"
)

const (
	GhostGitHubID  int64 = 10137
	GhostLogin           = "ghost"
	GhostAvatarURL       = "https://avatars.githubusercontent.com/u/10137"

	categoryMemos = "Memos"
)

var memoTitle = regexp.MustCompile(`^memo/([A-Za-z0-9_-]+)$`)

// MapTitle 把 Discussion 标题映射为 page.key：
// 分类 Memos 用 giscus 的 specific 映射 `memo/<id>` → `/memos/<id>`；其他分类用 pathname 映射，
// 标题必须以 / 开头，并按 §3.7 规范化。不符合返回 ok=false。
func MapTitle(category, title string) (string, bool) {
	title = strings.TrimSpace(title)
	var raw string
	if category == categoryMemos {
		match := memoTitle.FindStringSubmatch(title)
		if match == nil {
			return "", false
		}
		raw = "/memos/" + match[1]
	} else {
		if !strings.HasPrefix(title, "/") {
			return "", false
		}
		if !validPathnameTitle(title) {
			return "", false
		}
		raw = title
	}
	key, err := comment.NormalizeKey(raw)
	if err != nil {
		return "", false
	}
	return key, true
}

// validPathnameTitle 拒绝浏览器会按特殊 URL 语义重写的 pathname。
// query/hash 由 NormalizeKey 丢弃，因此不参与 pathname 安全检查。
func validPathnameTitle(title string) bool {
	pathname := title
	if i := strings.IndexAny(pathname, "?#"); i >= 0 {
		pathname = pathname[:i]
	}
	if strings.Contains(pathname, `\`) {
		return false
	}
	for _, segment := range strings.Split(pathname, "/") {
		switch strings.ToLower(segment) {
		case ".", "..", "%2e", ".%2e", "%2e.", "%2e%2e":
			return false
		}
	}
	return true
}

var reactionNames = map[string]string{
	"THUMBS_UP":   "+1",
	"THUMBS_DOWN": "-1",
	"LAUGH":       "laugh",
	"HOORAY":      "hooray",
	"CONFUSED":    "confused",
	"HEART":       "heart",
	"ROCKET":      "rocket",
	"EYES":        "eyes",
}

// MapReaction 把 GitHub ReactionContent 枚举换成本服务的 emoji 名。
func MapReaction(content string) (string, bool) {
	emoji, ok := reactionNames[content]
	return emoji, ok && comment.ValidEmoji(emoji)
}
