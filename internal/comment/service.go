package comment

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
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
	"github.com/senshinya/blog-comment/internal/translation"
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

// Waker 是 Notifier 的可选扩展：Create 在事务提交成功后调用 Wake，用于唤醒发送 worker。
type Waker interface{ Wake() }

type Service struct {
	store         *store.Store
	notifier      Notifier
	ownerGitHubID int64
	publicURL     string
	avatarKey     []byte
	Now           func() time.Time
}

func NewService(st *store.Store, n Notifier, ownerGitHubID int64, publicURL string, avatarKey []byte) *Service {
	if n == nil {
		n = NopNotifier{}
	}
	return &Service{
		store: st, notifier: n, ownerGitHubID: ownerGitHubID, publicURL: strings.TrimRight(publicURL, "/"),
		avatarKey: append([]byte(nil), avatarKey...), Now: time.Now,
	}
}

func (s *Service) PublicAvatarURL(userID int64) string {
	id := strconv.FormatInt(userID, 10)
	return s.publicURL + "/avatar/" + id + "/" + PublicAvatarToken(s.avatarKey, userID)
}

// PublicAvatarToken returns a stable, purpose-bound capability for a single public avatar.
func PublicAvatarToken(secret []byte, userID int64) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte("avatar-v1:" + strconv.FormatInt(userID, 10)))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// VerifyPublicAvatarToken prevents sequential database user IDs from becoming an enumeration API.
func VerifyPublicAvatarToken(secret []byte, userID int64, token string) bool {
	provided, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(provided) != sha256.Size {
		return false
	}
	expected, err := base64.RawURLEncoding.DecodeString(PublicAvatarToken(secret, userID))
	return err == nil && hmac.Equal(provided, expected)
}

type CreateParams struct {
	Key           string
	Title         string
	ParentID      *int64
	BodyMD        string
	SubscribePage bool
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

// Preview 使用与发布评论完全相同的规范化与渲染规则生成预览，不读写数据库。
func (s *Service) Preview(raw string) (string, error) {
	body, err := NormalizeBody(raw)
	if err != nil {
		return "", err
	}
	html, err := markdown.Render(body)
	if err != nil {
		return "", fmt.Errorf("渲染 Markdown: %w", err)
	}
	return html, nil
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
	var author *store.User
	err = s.store.Tx(ctx, func(tx *store.Store) error {
		if err := tx.LockNotificationState(ctx); err != nil {
			return err
		}
		author, err = tx.LockUserForUpdate(ctx, v.User.ID)
		if err != nil {
			return err
		}
		if author.Banned() {
			return apperr.ErrBanned
		}
		page, err := tx.UpsertPage(ctx, key, title)
		if err != nil {
			return err
		}
		if err := tx.SetPageSubscription(ctx, author.ID, page.ID, p.SubscribePage); err != nil {
			return err
		}
		if !p.SubscribePage {
			if err := tx.CancelPageSubscriptionMail(ctx, author.ID, page.ID); err != nil {
				return err
			}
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
		return s.notifier.CommentCreated(ctx, tx, CreatedEvent{Comment: created, Parent: parent, Page: page, Author: author})
	})
	if err != nil {
		return nil, err
	}
	if waker, ok := s.notifier.(Waker); ok {
		waker.Wake()
	}
	return s.view(store.CommentWithUser{Comment: *created, Author: *author}, v, nil, nil), nil
}

// SubscribePage 把当前用户对单篇讨论的订阅设置为 desired state。
func (s *Service) SubscribePage(ctx context.Context, v *auth.Viewer, rawKey string, subscribed bool) (bool, error) {
	if !v.LoggedIn() {
		return false, apperr.ErrUnauthorized
	}
	if v.Banned() {
		return false, apperr.ErrBanned
	}
	key, err := NormalizeKey(rawKey)
	if err != nil {
		return false, err
	}
	result := false
	err = s.store.Tx(ctx, func(tx *store.Store) error {
		if err := tx.LockNotificationState(ctx); err != nil {
			return err
		}
		user, err := tx.LockUserForUpdate(ctx, v.User.ID)
		if err != nil {
			return err
		}
		if user.Banned() {
			return apperr.ErrBanned
		}
		page, err := tx.GetPageByKey(ctx, key)
		if errors.Is(err, apperr.ErrNotFound) {
			if subscribed {
				return apperr.ErrNotFound
			}
			return nil
		}
		if err != nil {
			return err
		}
		if err := tx.SetPageSubscription(ctx, user.ID, page.ID, subscribed); err != nil {
			return err
		}
		if !subscribed {
			if err := tx.CancelPageSubscriptionMail(ctx, user.ID, page.ID); err != nil {
				return err
			}
		}
		result = subscribed
		return nil
	})
	return result, err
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
		Metadata: translation.Metadata{RequestedLanguage: "zh", Language: "und", SourceLanguage: "und", TranslationStatus: "original"},
		ID:       c.ID,
		ParentID: c.ParentID,
		Depth:    c.Depth,
		User: &UserView{
			ID: c.Author.ID, Login: c.Author.Login, Name: c.Author.Name, AvatarURL: s.PublicAvatarURL(c.Author.ID),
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
	ID               int64          `json:"id"`
	Key              string         `json:"key"`
	Title            string         `json:"title"`
	Reactions        map[string]int `json:"reactions"`
	ViewerReactions  []string       `json:"viewer_reactions"`
	ViewerSubscribed bool           `json:"viewer_subscribed"`
}

type ThreadView struct {
	Page          *PageView      `json:"page"`
	Comments      []*CommentView `json:"comments"`
	NextCursor    *string        `json:"next_cursor"`
	TotalComments int            `json:"total_comments"`
}

type FocusThreadView struct {
	Page           *PageView      `json:"page"`
	Comments       []*CommentView `json:"comments"`
	FocusCommentID int64          `json:"focus_comment_id"`
	TotalComments  int            `json:"total_comments"`
}

type threadCursor struct {
	Version   int    `json:"v"`
	Order     string `json:"order"`
	CreatedAt string `json:"created_at"`
	ID        int64  `json:"id"`
}

func parseCommentOrder(raw string) (store.CommentOrder, error) {
	switch raw {
	case "", string(store.CommentOrderAsc):
		return store.CommentOrderAsc, nil
	case string(store.CommentOrderDesc):
		return store.CommentOrderDesc, nil
	default:
		return "", apperr.Invalid("order", "只能是 asc 或 desc")
	}
}

func encodeCursor(order store.CommentOrder, c store.Cursor) string {
	payload, _ := json.Marshal(threadCursor{
		Version: 1, Order: string(order), CreatedAt: c.CreatedAt.UTC().Format(time.RFC3339Nano), ID: c.ID,
	})
	return base64.RawURLEncoding.EncodeToString(payload)
}

func decodeCursor(s string, order store.CommentOrder) (*store.Cursor, error) {
	if s == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, apperr.Invalid("cursor", "无效")
	}
	var payload threadCursor
	if err := json.Unmarshal(raw, &payload); err != nil || payload.Version != 1 || payload.Order != string(order) || payload.ID <= 0 {
		return nil, apperr.Invalid("cursor", "无效")
	}
	at, err := time.Parse(time.RFC3339Nano, payload.CreatedAt)
	if err != nil {
		return nil, apperr.Invalid("cursor", "无效")
	}
	return &store.Cursor{CreatedAt: at, ID: payload.ID}, nil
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

// Thread 读取页面线程：顶层按 order 分页，子树整棵带。limit 为 0 用默认值。
func (s *Service) Thread(ctx context.Context, v *auth.Viewer, rawKey, rawOrder, cursor string, limit int) (*ThreadView, error) {
	key, err := NormalizeKey(rawKey)
	if err != nil {
		return nil, err
	}
	order, err := parseCommentOrder(rawOrder)
	if err != nil {
		return nil, err
	}
	if limit == 0 {
		limit = DefaultPageSize
	}
	if limit < 1 || limit > MaxPageSize {
		return nil, apperr.Invalid("limit", fmt.Sprintf("必须在 1 到 %d 之间", MaxPageSize))
	}
	after, err := decodeCursor(cursor, order)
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

	roots, err := s.store.ListRootComments(ctx, page.ID, order, after, limit+1)
	if err != nil {
		return nil, err
	}
	var next *string
	if len(roots) > limit {
		roots = roots[:limit]
		last := roots[limit-1]
		cur := encodeCursor(order, store.Cursor{CreatedAt: last.CreatedAt, ID: last.ID})
		next = &cur
	}
	pageView, _, views, err := s.projectThread(ctx, v, page, roots)
	if err != nil {
		return nil, err
	}
	total, err := s.store.CountPageComments(ctx, page.ID)
	if err != nil {
		return nil, err
	}

	return &ThreadView{
		Page:          pageView,
		Comments:      views,
		NextCursor:    next,
		TotalComments: total,
	}, nil
}

// FocusThread 返回目标评论所属顶层评论的完整可见子树。
func (s *Service) FocusThread(ctx context.Context, v *auth.Viewer, rawKey string, commentID int64) (*FocusThreadView, error) {
	if commentID <= 0 {
		return nil, apperr.Invalid("comment_id", "必须是正整数")
	}
	key, err := NormalizeKey(rawKey)
	if err != nil {
		return nil, err
	}
	page, err := s.store.GetPageByKey(ctx, key)
	if err != nil {
		return nil, err
	}
	rootID, err := s.store.FindRootCommentID(ctx, page.ID, commentID)
	if err != nil {
		return nil, err
	}
	root, err := s.store.GetCommentWithUser(ctx, rootID)
	if err != nil {
		return nil, err
	}
	pageView, flat, views, err := s.projectThread(ctx, v, page, []store.CommentWithUser{*root})
	if err != nil {
		return nil, err
	}
	found := false
	for _, c := range flat {
		if c.ID == commentID {
			found = true
			break
		}
	}
	if !found {
		return nil, apperr.ErrNotFound
	}
	total, err := s.store.CountPageComments(ctx, page.ID)
	if err != nil {
		return nil, err
	}
	return &FocusThreadView{
		Page: pageView, Comments: views, FocusCommentID: commentID, TotalComments: total,
	}, nil
}

func (s *Service) projectThread(
	ctx context.Context,
	v *auth.Viewer,
	page *store.Page,
	roots []store.CommentWithUser,
) (*PageView, []store.CommentWithUser, []*CommentView, error) {
	rootIDs := make([]int64, len(roots))
	for i, root := range roots {
		rootIDs[i] = root.ID
	}
	desc, err := s.store.ListDescendants(ctx, rootIDs)
	if err != nil {
		return nil, nil, nil, err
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
		return nil, nil, nil, err
	}
	views := make([]*CommentView, 0, len(flat))
	for _, c := range flat {
		target := store.Target{Type: store.TargetComment, ID: c.ID}
		views = append(views, s.view(c, v, sums[target], mine[target]))
	}
	viewerSubscribed := false
	if v.LoggedIn() {
		viewerSubscribed, err = s.store.IsPageSubscribed(ctx, v.User.ID, page.ID)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	pageView := &PageView{
		ID: page.ID, Key: page.Key, Title: page.Title,
		Reactions: emptyIfNil(sums[pageTarget]), ViewerReactions: emptySliceIfNil(mine[pageTarget]),
		ViewerSubscribed: viewerSubscribed,
	}
	return pageView, flat, views, nil
}

type CountView struct {
	Comments  int            `json:"comments"`
	Reactions map[string]int `json:"reactions"`
}

const (
	DefaultRecentPageSize = 20
	MaxRecentPageSize     = 50
)

type RecentPageView struct {
	Key   string `json:"key"`
	Title string `json:"title"`
}

type RecentAuthorView struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	Name      string `json:"name"`
	AvatarURL string `json:"avatar_url"`
}

type RecentCommentView struct {
	translation.Metadata
	ID        int64            `json:"id"`
	ParentID  *int64           `json:"parent_id"`
	CreatedAt time.Time        `json:"created_at"`
	Page      RecentPageView   `json:"page"`
	Author    RecentAuthorView `json:"author"`
	BodyHTML  string           `json:"body_html"`
}

type RecentView struct {
	Items      []RecentCommentView `json:"items"`
	NextCursor *string             `json:"next_cursor"`
}

type recentCursor struct {
	Version   int    `json:"v"`
	CreatedAt string `json:"created_at"`
	ID        int64  `json:"id"`
}

func encodeRecentCursor(c store.Cursor) string {
	payload, _ := json.Marshal(recentCursor{Version: 1, CreatedAt: c.CreatedAt.UTC().Format(time.RFC3339Nano), ID: c.ID})
	return base64.RawURLEncoding.EncodeToString(payload)
}

func decodeRecentCursor(raw string) (*store.Cursor, error) {
	if raw == "" {
		return nil, nil
	}
	payload, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, apperr.Invalid("cursor", "无效")
	}
	var cursor recentCursor
	if err := json.Unmarshal(payload, &cursor); err != nil || cursor.Version != 1 || cursor.ID <= 0 {
		return nil, apperr.Invalid("cursor", "无效")
	}
	createdAt, err := time.Parse(time.RFC3339Nano, cursor.CreatedAt)
	if err != nil {
		return nil, apperr.Invalid("cursor", "无效")
	}
	return &store.Cursor{CreatedAt: createdAt, ID: cursor.ID}, nil
}

// Recent 返回 viewer-independent 的公开最近评论投影。
func (s *Service) Recent(ctx context.Context, rawCursor string, limit int) (*RecentView, error) {
	if limit == 0 {
		limit = DefaultRecentPageSize
	}
	if limit < 1 || limit > MaxRecentPageSize {
		return nil, apperr.Invalid("limit", fmt.Sprintf("必须在 1 到 %d 之间", MaxRecentPageSize))
	}
	after, err := decodeRecentCursor(rawCursor)
	if err != nil {
		return nil, err
	}
	rows, err := s.store.ListRecentComments(ctx, after, limit+1)
	if err != nil {
		return nil, err
	}
	var next *string
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[limit-1]
		cursor := encodeRecentCursor(store.Cursor{CreatedAt: last.CreatedAt, ID: last.ID})
		next = &cursor
	}
	items := make([]RecentCommentView, 0, len(rows))
	for _, row := range rows {
		items = append(items, RecentCommentView{
			ID: row.ID, ParentID: row.ParentID, CreatedAt: row.CreatedAt, BodyHTML: row.BodyHTML,
			Page: RecentPageView{Key: row.PageKey, Title: row.PageTitle},
			Author: RecentAuthorView{
				ID: row.AuthorID, Login: row.AuthorLogin, Name: row.AuthorName,
				AvatarURL: s.PublicAvatarURL(row.AuthorID),
			},
		})
	}
	return &RecentView{Items: items, NextCursor: next}, nil
}

func normalizePageKeys(rawKeys []string) ([]string, error) {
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
	return keys, nil
}

// PageViewerReactions 批量返回当前用户在页面上点过的 reaction；匿名用户得到空投影。
func (s *Service) PageViewerReactions(ctx context.Context, v *auth.Viewer, rawKeys []string) (map[string][]string, error) {
	keys, err := normalizePageKeys(rawKeys)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]string, len(keys))
	for _, key := range keys {
		out[key] = []string{}
	}
	if !v.LoggedIn() {
		return out, nil
	}

	pages, err := s.store.GetPagesByKeys(ctx, keys)
	if err != nil {
		return nil, err
	}
	targets := make([]store.Target, 0, len(pages))
	for _, page := range pages {
		targets = append(targets, store.Target{Type: store.TargetPage, ID: page.ID})
	}
	mine, err := s.store.ViewerReactions(ctx, v.User.ID, targets)
	if err != nil {
		return nil, err
	}
	for key, page := range pages {
		target := store.Target{Type: store.TargetPage, ID: page.ID}
		out[key] = emptySliceIfNil(mine[target])
	}
	return out, nil
}

// Counts 批量返回页面的评论数与页面级 reaction 汇总；未知 key 给零值。
func (s *Service) Counts(ctx context.Context, rawKeys []string) (map[string]CountView, error) {
	keys, err := normalizePageKeys(rawKeys)
	if err != nil {
		return nil, err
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
