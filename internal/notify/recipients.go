package notify

import (
	"strings"

	"github.com/senshinya/blog-comment/internal/store"
)

const (
	KindOwnerNewComment  = "owner_new_comment"
	KindReply            = "reply"
	KindPageSubscription = "page_subscription"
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

// Recipients 按优先级计算收件人：博主、父作者、页面订阅者。邮箱经 trim 后大小写不敏感去重。
func (p Policy) Recipients(author, parentAuthor *store.User, pageSubscribers []store.User) []Recipient {
	out := []Recipient{}
	seen := map[string]struct{}{}
	appendRecipient := func(recipient Recipient) {
		email := strings.TrimSpace(recipient.Email)
		if email == "" {
			return
		}
		key := strings.ToLower(email)
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		recipient.Email = email
		out = append(out, recipient)
	}
	ownerEmail := strings.TrimSpace(p.OwnerEmail)
	if ownerEmail != "" && !p.isOwner(author) {
		appendRecipient(Recipient{Kind: KindOwnerNewComment, Email: ownerEmail})
	}
	if parentAuthor != nil && parentAuthor.ID != author.ID && parentAuthor.Email != nil && parentAuthor.NotifyReplies && !parentAuthor.Banned() {
		if !p.isOwner(parentAuthor) || ownerEmail == "" {
			appendRecipient(Recipient{Kind: KindReply, Email: *parentAuthor.Email, User: parentAuthor})
		}
	}
	for i := range pageSubscribers {
		subscriber := &pageSubscribers[i]
		if subscriber.ID == author.ID || subscriber.Email == nil || !subscriber.NotifyReplies || subscriber.Banned() {
			continue
		}
		if p.isOwner(subscriber) && ownerEmail != "" {
			continue
		}
		appendRecipient(Recipient{Kind: KindPageSubscription, Email: *subscriber.Email, User: subscriber})
	}
	return out
}
