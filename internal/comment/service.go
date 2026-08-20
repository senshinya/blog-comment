package comment

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/markdown"
	"github.com/senshinya/blog-comment/internal/store"
)

const (
	MaxBodyChars  = 10000
	MaxTitleChars = 200
	MaxDepth      = 50
	burstInterval = 15 * time.Second
	hourlyLimit   = 20
)

// CreatedEvent 是评论创建成功后交给 Notifier 的上下文。
type CreatedEvent struct {
	Comment *store.Comment
	Parent  *store.Comment // 顶层评论为 nil
	Page    *store.Page
	Author  *store.User
}

// Notifier 在创建评论的事务内被调用；返回错误会让整个事务回滚。
// Plan 2 的邮件通知实现它，本计划只有 NopNotifier。
type Notifier interface {
	CommentCreated(ctx context.Context, tx *store.Store, ev CreatedEvent) error
}

type NopNotifier struct{}

func (NopNotifier) CommentCreated(context.Context, *store.Store, CreatedEvent) error { return nil }

type Service struct {
	store         *store.Store
	notifier      Notifier
	ownerGitHubID int64
	Now           func() time.Time
}

func NewService(st *store.Store, n Notifier, ownerGitHubID int64) *Service {
	if n == nil {
		n = NopNotifier{}
	}
	return &Service{store: st, notifier: n, ownerGitHubID: ownerGitHubID, Now: time.Now}
}

type CreateParams struct {
	Key      string
	Title    string
	ParentID *int64
	BodyMD   string
}

func validateBody(raw string) (string, error) {
	body := strings.TrimSpace(raw)
	n := utf8.RuneCountInString(body)
	if n == 0 {
		return "", apperr.Invalid("body_md", "不能为空")
	}
	if n > MaxBodyChars {
		return "", apperr.Invalid("body_md", fmt.Sprintf("不能超过 %d 字符", MaxBodyChars))
	}
	return body, nil
}

func validateTitle(raw string) (string, error) {
	title := strings.TrimSpace(raw)
	if utf8.RuneCountInString(title) > MaxTitleChars {
		return "", apperr.Invalid("title", fmt.Sprintf("不能超过 %d 字符", MaxTitleChars))
	}
	return title, nil
}

// Create 发表评论：校验 → 限速 → 渲染 → 事务内 upsert 页面、校验父评论、插入、通知。
func (s *Service) Create(ctx context.Context, v *auth.Viewer, p CreateParams) (*CommentView, error) {
	if !v.LoggedIn() {
		return nil, apperr.ErrUnauthorized
	}
	if v.Banned() {
		return nil, apperr.ErrBanned
	}
	key, err := NormalizeKey(p.Key)
	if err != nil {
		return nil, err
	}
	title, err := validateTitle(p.Title)
	if err != nil {
		return nil, err
	}
	body, err := validateBody(p.BodyMD)
	if err != nil {
		return nil, err
	}
	if err := s.checkRate(ctx, v.User.ID); err != nil {
		return nil, err
	}
	html, err := markdown.Render(body)
	if err != nil {
		return nil, fmt.Errorf("渲染 Markdown: %w", err)
	}

	var created *store.Comment
	err = s.store.Tx(ctx, func(tx *store.Store) error {
		page, err := tx.UpsertPage(ctx, key, title)
		if err != nil {
			return err
		}
		var parent *store.Comment
		depth := 0
		if p.ParentID != nil {
			parent, err = tx.GetComment(ctx, *p.ParentID)
			if errors.Is(err, apperr.ErrNotFound) {
				return apperr.Invalid("parent_id", "父评论不存在")
			}
			if err != nil {
				return err
			}
			switch {
			case parent.PageID != page.ID:
				return apperr.Invalid("parent_id", "父评论不属于该页面")
			case parent.Deleted():
				return apperr.Invalid("parent_id", "父评论已删除")
			case parent.Depth >= MaxDepth:
				return apperr.Invalid("parent_id", "嵌套太深，请回复上一层")
			}
			depth = parent.Depth + 1
		}
		created, err = tx.InsertComment(ctx, store.InsertCommentParams{
			PageID: page.ID, ParentID: p.ParentID, UserID: v.User.ID, Depth: depth, BodyMD: body, BodyHTML: html,
		})
		if err != nil {
			return err
		}
		return s.notifier.CommentCreated(ctx, tx, CreatedEvent{Comment: created, Parent: parent, Page: page, Author: v.User})
	})
	if err != nil {
		return nil, err
	}
	return s.view(store.CommentWithUser{Comment: *created, Author: *v.User}, v, nil, nil), nil
}

// checkRate：15 秒内 1 条，1 小时内 20 条。统计含已删除评论，删了再发也不行。
func (s *Service) checkRate(ctx context.Context, userID int64) error {
	now := s.Now()
	times, err := s.store.UserCommentTimesSince(ctx, userID, now.Add(-time.Hour))
	if err != nil {
		return err
	}
	n := len(times)
	if n == 0 {
		return nil
	}
	if since := now.Sub(times[n-1]); since < burstInterval {
		return &apperr.RateLimited{RetryAfter: burstInterval - since}
	}
	if n >= hourlyLimit {
		return &apperr.RateLimited{RetryAfter: times[n-hourlyLimit].Add(time.Hour).Sub(now)}
	}
	return nil
}

// view 把一条评论转成给当前访问者看的视图；权限字段在这里算。
func (s *Service) view(c store.CommentWithUser, v *auth.Viewer, reactions map[string]int, mine []string) *CommentView {
	if c.Deleted() {
		return &CommentView{ID: c.ID, ParentID: c.ParentID, Depth: c.Depth, Deleted: true}
	}
	isAuthor := v.IsUser(c.UserID)
	canEdit := isAuthor && !v.Banned()
	canDelete := canEdit || (v.LoggedIn() && v.IsOwner)
	cv := &CommentView{
		ID:       c.ID,
		ParentID: c.ParentID,
		Depth:    c.Depth,
		User: &UserView{
			ID: c.Author.ID, Login: c.Author.Login, Name: c.Author.Name, AvatarURL: c.Author.AvatarURL,
			IsOwner: c.Author.GitHubID == s.ownerGitHubID,
		},
		BodyHTML:        c.BodyHTML,
		CreatedAt:       c.CreatedAt,
		EditedAt:        c.EditedAt,
		Reactions:       emptyIfNil(reactions),
		ViewerReactions: emptySliceIfNil(mine),
		CanEdit:         canEdit,
		CanDelete:       canDelete,
	}
	if canEdit {
		md := c.BodyMD
		cv.BodyMD = &md
	}
	return cv
}
