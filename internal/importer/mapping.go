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
// 标题按 §3.7 规范化。不符合返回 ok=false。
//
// pathname 标题的前导 / 是可选的：giscus 是否把它写进 Discussion 标题取决于站点侧怎么传 term，
// 两种形态都得接受，否则整个分类会被静默跳过。缺前导 / 时补上再走同一套校验——补 / 不放松任何
// 安全判定，`..`/反斜杠/百分号转义段仍由 validPathnameTitle 拒绝，空白与控制字符仍由
// NormalizeKey 拒绝（所以散文标题不会被误当成页面）。
//
// 代价是「单个词」的标题（如 `Welcome`）会映射成 `/Welcome` 而不再被拒。这是有意的：
// 无法在标题层面区分它是页面还是随便写的讨论。防线是「只导入显式选中的分类」加上
// --dry-run 先看逐条映射结果。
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
		if title == "" {
			return "", false
		}
		if !strings.HasPrefix(title, "/") {
			title = "/" + title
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
