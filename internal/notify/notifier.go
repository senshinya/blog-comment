package notify

import (
	"context"
	"fmt"
	"html/template"
	"strconv"
	"time"

	"github.com/senshinya/blog-comment/internal/comment"
	"github.com/senshinya/blog-comment/internal/store"
)

type Config struct {
	OwnerEmail    string
	OwnerGitHubID int64
	SiteOrigin    string
	PublicURL     string
	Secret        []byte
}

type Notifier struct {
	cfg    Config
	policy Policy
	wake   func()
	Now    func() time.Time
}

func NewNotifier(cfg Config, wake func()) *Notifier {
	return &Notifier{
		cfg:    cfg,
		policy: Policy{OwnerEmail: cfg.OwnerEmail, OwnerGitHubID: cfg.OwnerGitHubID},
		wake:   wake,
		Now:    time.Now,
	}
}

func (n *Notifier) Wake() {
	if n.wake != nil {
		n.wake()
	}
}

func (n *Notifier) CommentCreated(ctx context.Context, tx *store.Store, ev comment.CreatedEvent) error {
	var parentAuthor *store.User
	if ev.Parent != nil {
		var err error
		parentAuthor, err = tx.GetUser(ctx, ev.Parent.UserID)
		if err != nil {
			return fmt.Errorf("读取父评论作者: %w", err)
		}
	}

	for _, recipient := range n.policy.Recipients(ev.Author, parentAuthor) {
		data := n.emailData(ev, parentAuthor, recipient)
		rendered, err := Render(recipient.Kind, data)
		if err != nil {
			return err
		}
		headers := map[string]string{}
		switch recipient.Kind {
		case KindOwnerNewComment:
			if ev.Author.Email != nil {
				headers["Reply-To"] = *ev.Author.Email
			}
		case KindReply:
			headers["List-Unsubscribe"] = "<" + data.UnsubscribeURL + ">"
			headers["List-Unsubscribe-Post"] = "List-Unsubscribe=One-Click"
		}
		_, err = tx.EnqueueEmail(ctx, store.EnqueueEmailParams{
			ToEmail:       recipient.Email,
			Subject:       rendered.Subject,
			BodyText:      rendered.Text,
			BodyHTML:      rendered.HTML,
			Kind:          recipient.Kind,
			CommentID:     &ev.Comment.ID,
			Headers:       headers,
			NextAttemptAt: n.Now(),
		})
		if err != nil {
			return fmt.Errorf("写入 outbox: %w", err)
		}
	}
	return nil
}

func (n *Notifier) emailData(ev comment.CreatedEvent, parentAuthor *store.User, recipient Recipient) EmailData {
	title := ev.Page.Title
	if title == "" {
		title = ev.Page.Key
	}
	data := EmailData{
		AuthorName: Nickname(ev.Author),
		AuthorURL:  "https://github.com/" + ev.Author.Login,
		Title:      title,
		Time:       FormatTime(ev.Comment.CreatedAt),
		BodyMD:     ev.Comment.BodyMD,
		BodyHTML:   template.HTML(ev.Comment.BodyHTML), //nolint:gosec // 评论 HTML 已经过 sanitizer
		Link:       n.cfg.SiteOrigin + ev.Page.Key + "#comment-" + strconv.FormatInt(ev.Comment.ID, 10),
		IsReply:    ev.Parent != nil,
	}
	if ev.Parent != nil {
		data.ParentAuthorName = Nickname(parentAuthor)
		data.ParentQuote = Quote(ev.Parent.BodyMD)
	}
	if recipient.Kind == KindReply {
		data.UnsubscribeURL = n.cfg.PublicURL + "/unsubscribe?token=" + UnsubscribeToken(n.cfg.Secret, recipient.User.ID)
	}
	return data
}
