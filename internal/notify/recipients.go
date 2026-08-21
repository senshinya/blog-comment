package notify

import "github.com/senshinya/blog-comment/internal/store"

const (
	KindOwnerNewComment = "owner_new_comment"
	KindReply           = "reply"
)

// Recipient 是一封待发通知的收件人；User 为 nil 表示发往 OWNER_EMAIL。
type Recipient struct {
	Kind  string
	Email string
	User  *store.User
}

// Policy 封装收件人规则需要的配置。
type Policy struct {
	OwnerEmail    string
	OwnerGitHubID int64
}

func (p Policy) isOwner(u *store.User) bool { return u != nil && u.GitHubID == p.OwnerGitHubID }

// Recipients 按设计文档 §8.1 计算收件人，顺序固定：先博主，后父作者。
func (p Policy) Recipients(author, parentAuthor *store.User) []Recipient {
	out := []Recipient{}
	if p.OwnerEmail != "" && !p.isOwner(author) {
		out = append(out, Recipient{Kind: KindOwnerNewComment, Email: p.OwnerEmail})
	}
	if parentAuthor == nil || parentAuthor.ID == author.ID {
		return out
	}
	if parentAuthor.Email == nil || !parentAuthor.NotifyReplies || parentAuthor.Banned() {
		return out
	}
	if p.isOwner(parentAuthor) && p.OwnerEmail != "" {
		return out // 上一封博主通知已覆盖
	}
	out = append(out, Recipient{Kind: KindReply, Email: *parentAuthor.Email, User: parentAuthor})
	return out
}
