package comment

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/markdown"
	"github.com/senshinya/blog-comment/internal/store"
)

const (
	MaxBodyChars   = 10000
	MaxTitleChars  = 200
	MaxDepth       = 50
	MaxReasonChars = 500
	burstInterval  = 15 * time.Second
	hourlyLimit    = 20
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

// Waker 是 Notifier 的可选扩展：Create 在事务提交成功后调用 Wake，用于唤醒发送 worker。
type Waker interface{ Wake() }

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

// NormalizeBody trims a comment body and enforces the canonical body_md rune limit.
func NormalizeBody(raw string) (string, error) {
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
	body, err := NormalizeBody(p.BodyMD)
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
	if waker, ok := s.notifier.(Waker); ok {
		waker.Wake()
	}
	return s.view(store.CommentWithUser{Comment: *created, Author: *v.User}, v, nil, nil), nil
}

// Edit 编辑自己的评论；博主也不能改别人的。
func (s *Service) Edit(ctx context.Context, v *auth.Viewer, id int64, bodyMD string) (*CommentView, error) {
	if !v.LoggedIn() {
		return nil, apperr.ErrUnauthorized
	}
	if v.Banned() {
		return nil, apperr.ErrBanned
	}
	body, err := NormalizeBody(bodyMD)
	if err != nil {
		return nil, err
	}
	cw, err := s.store.GetCommentWithUser(ctx, id)
	if err != nil {
		return nil, err
	}
	if cw.Deleted() {
		return nil, apperr.ErrNotFound
	}
	if !v.IsUser(cw.UserID) {
		return nil, apperr.ErrForbidden
	}
	html, err := markdown.Render(body)
	if err != nil {
		return nil, fmt.Errorf("渲染 Markdown: %w", err)
	}
	updated, err := s.store.UpdateCommentBody(ctx, id, body, html)
	if err != nil {
		return nil, err
	}
	t := store.Target{Type: store.TargetComment, ID: id}
	sums, mine, err := s.reactionsFor(ctx, v, []store.Target{t})
	if err != nil {
		return nil, err
	}
	return s.view(store.CommentWithUser{Comment: *updated, Author: cw.Author}, v, sums[t], mine[t]), nil
}

// Delete 软删除：作者（未封禁）或博主。
func (s *Service) Delete(ctx context.Context, v *auth.Viewer, id int64) error {
	if !v.LoggedIn() {
		return apperr.ErrUnauthorized
	}
	c, err := s.store.GetComment(ctx, id)
	if err != nil {
		return err
	}
	if c.Deleted() {
		return apperr.ErrNotFound
	}
	isAuthor := v.IsUser(c.UserID)
	if v.Banned() {
		return apperr.ErrBanned
	}
	if !isAuthor && !v.IsOwner {
		return apperr.ErrForbidden
	}
	return s.store.SoftDeleteComment(ctx, id)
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
	canDelete := !v.Banned() && (isAuthor || (v.LoggedIn() && v.IsOwner))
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

type ReactParams struct {
	TargetType string // "page" | "comment"
	TargetID   int64  // comment 时使用
	Key        string // page 时使用
	Title      string // page 时可选
	Emoji      string
}

type ReactionView struct {
	Reactions       map[string]int `json:"reactions"`
	ViewerReactions []string       `json:"viewer_reactions"`
}

// React 添加（add=true）或移除某个 reaction，返回该目标最新汇总。幂等。
func (s *Service) React(ctx context.Context, v *auth.Viewer, p ReactParams, add bool) (*ReactionView, error) {
	if !v.LoggedIn() {
		return nil, apperr.ErrUnauthorized
	}
	if v.Banned() {
		return nil, apperr.ErrBanned
	}
	if !ValidEmoji(p.Emoji) {
		return nil, apperr.Invalid("emoji", "不支持的表情")
	}

	var t store.Target
	switch p.TargetType {
	case string(store.TargetComment):
		c, err := s.store.GetComment(ctx, p.TargetID)
		if err != nil {
			return nil, err
		}
		if c.Deleted() {
			return nil, apperr.ErrNotFound
		}
		t = store.Target{Type: store.TargetComment, ID: c.ID}
	case string(store.TargetPage):
		key, err := NormalizeKey(p.Key)
		if err != nil {
			return nil, err
		}
		title, err := validateTitle(p.Title)
		if err != nil {
			return nil, err
		}
		page, err := s.store.UpsertPage(ctx, key, title)
		if err != nil {
			return nil, err
		}
		t = store.Target{Type: store.TargetPage, ID: page.ID}
	default:
		return nil, apperr.Invalid("target_type", "只能是 page 或 comment")
	}

	var err error
	if add {
		err = s.store.AddReaction(ctx, v.User.ID, t, p.Emoji)
	} else {
		err = s.store.RemoveReaction(ctx, v.User.ID, t, p.Emoji)
	}
	if err != nil {
		return nil, err
	}
	sums, mine, err := s.reactionsFor(ctx, v, []store.Target{t})
	if err != nil {
		return nil, err
	}
	return &ReactionView{Reactions: emptyIfNil(sums[t]), ViewerReactions: emptySliceIfNil(mine[t])}, nil
}

const (
	DefaultPageSize = 50
	MaxPageSize     = 100
	MaxCountKeys    = 50
)

type PageView struct {
	ID              int64          `json:"id"`
	Key             string         `json:"key"`
	Title           string         `json:"title"`
	Reactions       map[string]int `json:"reactions"`
	ViewerReactions []string       `json:"viewer_reactions"`
}

type ThreadView struct {
	Page          *PageView      `json:"page"`
	Comments      []*CommentView `json:"comments"`
	NextCursor    *string        `json:"next_cursor"`
	TotalComments int            `json:"total_comments"`
}

func encodeCursor(c store.Cursor) string {
	raw := c.CreatedAt.UTC().Format(time.RFC3339Nano) + "|" + strconv.FormatInt(c.ID, 10)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeCursor(s string) (*store.Cursor, error) {
	if s == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, apperr.Invalid("cursor", "无效")
	}
	ts, idStr, ok := strings.Cut(string(raw), "|")
	if !ok {
		return nil, apperr.Invalid("cursor", "无效")
	}
	at, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return nil, apperr.Invalid("cursor", "无效")
	}
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		return nil, apperr.Invalid("cursor", "无效")
	}
	return &store.Cursor{CreatedAt: at, ID: id}, nil
}

// reactionsFor 取一组目标的汇总与当前用户自己的 reaction。
func (s *Service) reactionsFor(ctx context.Context, v *auth.Viewer, targets []store.Target) (map[store.Target]map[string]int, map[store.Target][]string, error) {
	sums, err := s.store.ReactionSummaries(ctx, targets)
	if err != nil {
		return nil, nil, err
	}
	mine := map[store.Target][]string{}
	if v.LoggedIn() {
		mine, err = s.store.ViewerReactions(ctx, v.User.ID, targets)
		if err != nil {
			return nil, nil, err
		}
	}
	return sums, mine, nil
}

// Thread 读取页面线程：顶层分页，子树整棵带。limit 为 0 用默认值。
func (s *Service) Thread(ctx context.Context, v *auth.Viewer, rawKey, cursor string, limit int) (*ThreadView, error) {
	key, err := NormalizeKey(rawKey)
	if err != nil {
		return nil, err
	}
	if limit == 0 {
		limit = DefaultPageSize
	}
	if limit < 1 || limit > MaxPageSize {
		return nil, apperr.Invalid("limit", fmt.Sprintf("必须在 1 到 %d 之间", MaxPageSize))
	}
	after, err := decodeCursor(cursor)
	if err != nil {
		return nil, err
	}

	page, err := s.store.GetPageByKey(ctx, key)
	if errors.Is(err, apperr.ErrNotFound) {
		return &ThreadView{Comments: []*CommentView{}}, nil
	}
	if err != nil {
		return nil, err
	}

	roots, err := s.store.ListRootComments(ctx, page.ID, after, limit+1)
	if err != nil {
		return nil, err
	}
	var next *string
	if len(roots) > limit {
		roots = roots[:limit]
		last := roots[limit-1]
		cur := encodeCursor(store.Cursor{CreatedAt: last.CreatedAt, ID: last.ID})
		next = &cur
	}
	rootIDs := make([]int64, len(roots))
	for i, r := range roots {
		rootIDs[i] = r.ID
	}
	desc, err := s.store.ListDescendants(ctx, rootIDs)
	if err != nil {
		return nil, err
	}
	flat := Assemble(roots, desc)

	pageTarget := store.Target{Type: store.TargetPage, ID: page.ID}
	targets := []store.Target{pageTarget}
	for _, c := range flat {
		if !c.Deleted() {
			targets = append(targets, store.Target{Type: store.TargetComment, ID: c.ID})
		}
	}
	sums, mine, err := s.reactionsFor(ctx, v, targets)
	if err != nil {
		return nil, err
	}
	total, err := s.store.CountPageComments(ctx, page.ID)
	if err != nil {
		return nil, err
	}

	views := make([]*CommentView, 0, len(flat))
	for _, c := range flat {
		t := store.Target{Type: store.TargetComment, ID: c.ID}
		views = append(views, s.view(c, v, sums[t], mine[t]))
	}
	return &ThreadView{
		Page: &PageView{
			ID: page.ID, Key: page.Key, Title: page.Title,
			Reactions: emptyIfNil(sums[pageTarget]), ViewerReactions: emptySliceIfNil(mine[pageTarget]),
		},
		Comments:      views,
		NextCursor:    next,
		TotalComments: total,
	}, nil
}

type CountView struct {
	Comments  int            `json:"comments"`
	Reactions map[string]int `json:"reactions"`
}

// Counts 批量返回页面的评论数与页面级 reaction 汇总；未知 key 给零值。
func (s *Service) Counts(ctx context.Context, rawKeys []string) (map[string]CountView, error) {
	if len(rawKeys) == 0 {
		return nil, apperr.Invalid("key", "至少一个")
	}
	if len(rawKeys) > MaxCountKeys {
		return nil, apperr.Invalid("key", fmt.Sprintf("一次最多 %d 个", MaxCountKeys))
	}
	seen := map[string]bool{}
	keys := make([]string, 0, len(rawKeys))
	for _, raw := range rawKeys {
		k, err := NormalizeKey(raw)
		if err != nil {
			return nil, err
		}
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}

	pages, err := s.store.GetPagesByKeys(ctx, keys)
	if err != nil {
		return nil, err
	}
	counts, err := s.store.CountCommentsByPageKeys(ctx, keys)
	if err != nil {
		return nil, err
	}
	targets := make([]store.Target, 0, len(pages))
	for _, p := range pages {
		targets = append(targets, store.Target{Type: store.TargetPage, ID: p.ID})
	}
	sums, err := s.store.ReactionSummaries(ctx, targets)
	if err != nil {
		return nil, err
	}

	out := make(map[string]CountView, len(keys))
	for _, k := range keys {
		cv := CountView{Comments: counts[k], Reactions: map[string]int{}}
		if p := pages[k]; p != nil {
			cv.Reactions = emptyIfNil(sums[store.Target{Type: store.TargetPage, ID: p.ID}])
		}
		out[k] = cv
	}
	return out, nil
}

// AdminUserView 是封禁相关接口返回的用户；刻意不含邮箱。
type AdminUserView struct {
	ID        int64      `json:"id"`
	Login     string     `json:"login"`
	Name      string     `json:"name"`
	AvatarURL string     `json:"avatar_url"`
	BannedAt  *time.Time `json:"banned_at"`
	BanReason *string    `json:"ban_reason"`
}

func adminView(u *store.User) *AdminUserView {
	return &AdminUserView{ID: u.ID, Login: u.Login, Name: u.Name, AvatarURL: u.AvatarURL, BannedAt: u.BannedAt, BanReason: u.BanReason}
}

func requireOwner(v *auth.Viewer) error {
	if !v.LoggedIn() {
		return apperr.ErrUnauthorized
	}
	if !v.IsOwner {
		return apperr.ErrForbidden
	}
	return nil
}

// Ban 封禁用户；deleteComments 为真时同时软删除其全部评论。仅博主。
func (s *Service) Ban(ctx context.Context, v *auth.Viewer, userID int64, reason string, deleteComments bool) (*AdminUserView, error) {
	if err := requireOwner(v); err != nil {
		return nil, err
	}
	if v.User.ID == userID {
		return nil, apperr.Invalid("id", "不能封禁自己")
	}
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) > MaxReasonChars {
		return nil, apperr.Invalid("reason", fmt.Sprintf("不能超过 %d 字符", MaxReasonChars))
	}
	var banned *store.User
	err := s.store.Tx(ctx, func(tx *store.Store) error {
		u, err := tx.BanUser(ctx, userID, reason)
		if err != nil {
			return err
		}
		if deleteComments {
			if _, err := tx.SoftDeleteUserComments(ctx, userID); err != nil {
				return err
			}
		}
		banned = u
		return nil
	})
	if err != nil {
		return nil, err
	}
	return adminView(banned), nil
}

// Unban 解封；不恢复已删除的评论。仅博主。
func (s *Service) Unban(ctx context.Context, v *auth.Viewer, userID int64) (*AdminUserView, error) {
	if err := requireOwner(v); err != nil {
		return nil, err
	}
	u, err := s.store.UnbanUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	return adminView(u), nil
}

// ListBans 返回封禁名单。仅博主。
func (s *Service) ListBans(ctx context.Context, v *auth.Viewer) ([]*AdminUserView, error) {
	if err := requireOwner(v); err != nil {
		return nil, err
	}
	users, err := s.store.ListBannedUsers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*AdminUserView, 0, len(users))
	for i := range users {
		out = append(out, adminView(&users[i]))
	}
	return out, nil
}
