package admin

import (
	"context"
	"net/mail"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store"
)

const (
	maxUserSearchRunes = 200
	maxBanReasonRunes  = 500
)

type UserQuery struct {
	Search   string `json:"search"`
	State    string `json:"state"`
	BeforeID int64  `json:"before_id"`
	Limit    int    `json:"limit"`
}

type UserEntry struct {
	ID            int64      `json:"id"`
	GitHubID      int64      `json:"github_id"`
	Login         string     `json:"login"`
	Name          string     `json:"name"`
	AvatarURL     string     `json:"avatar_url,omitempty"`
	Email         *string    `json:"email"`
	EmailSource   *string    `json:"email_source"`
	NotifyReplies bool       `json:"notify_replies"`
	BannedAt      *time.Time `json:"banned_at"`
	BanReason     *string    `json:"ban_reason"`
	CommentCount  int64      `json:"comment_count"`
	LastCommentAt *time.Time `json:"last_comment_at"`
}

type UserPage struct {
	Items        []UserEntry `json:"items"`
	NextBeforeID int64       `json:"next_before_id,omitempty"`
}

func (s *Service) QueryUsers(ctx context.Context, actor Actor, query UserQuery) (*UserPage, error) {
	if err := actor.requireOwner(); err != nil {
		return nil, err
	}
	query.Search = strings.TrimSpace(query.Search)
	searchRunes := utf8.RuneCountInString(query.Search)
	if searchRunes > maxUserSearchRunes {
		return nil, apperr.Invalid("search", "不能超过 200 个字符")
	}
	if searchRunes > 0 && searchRunes < 3 && !isCompleteEmail(query.Search) && !isPositiveNumericID(query.Search) {
		return nil, apperr.Invalid("search", "至少输入 3 个字符")
	}
	if query.State != "" && query.State != "live" && query.State != "banned" {
		return nil, apperr.Invalid("state", "值不正确")
	}
	if query.BeforeID < 0 {
		return nil, apperr.Invalid("before_id", "不能为负数")
	}
	if query.Limit < 0 {
		return nil, apperr.Invalid("limit", "不能为负数")
	}
	limit := query.Limit
	if limit == 0 {
		limit = defaultQueryLimit
	} else if limit > maxQueryLimit {
		limit = maxQueryLimit
	}
	rows, err := s.Store.QueryAdminUsers(ctx, store.AdminUserQuery{
		Search: query.Search, State: query.State, BeforeID: query.BeforeID, Limit: limit + 1,
	})
	if err != nil {
		return nil, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	page := &UserPage{Items: make([]UserEntry, len(rows))}
	for i := range rows {
		page.Items[i] = userEntry(rows[i])
	}
	if hasMore {
		page.NextBeforeID = page.Items[len(page.Items)-1].ID
	}
	return page, nil
}

func (s *Service) BanUser(
	ctx context.Context,
	actor Actor,
	userID int64,
	reason string,
	deleteComments bool,
	requestID string,
) (*UserEntry, error) {
	if err := actor.requireOwner(); err != nil {
		return nil, err
	}
	if userID <= 0 {
		return nil, apperr.Invalid("id", "必须是正整数")
	}
	if actor.UserID == userID {
		return nil, apperr.Invalid("id", "不能封禁自己")
	}
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) > maxBanReasonRunes {
		return nil, apperr.Invalid("reason", "不能超过 500 个字符")
	}
	if safeRequestID(requestID) == "" {
		return nil, apperr.Invalid("request_id", "格式不正确")
	}
	var result UserEntry
	err := s.Store.Tx(ctx, func(tx *store.Store) error {
		if err := tx.LockNotificationState(ctx); err != nil {
			return err
		}
		current, err := tx.LockUserForUpdate(ctx, userID)
		if err != nil {
			return err
		}
		if current.Banned() {
			return apperr.ErrConflict
		}
		updated, err := tx.BanUser(ctx, userID, reason)
		if err != nil {
			return err
		}
		if err := tx.SetNotifyReplies(ctx, userID, false); err != nil {
			return err
		}
		if deleteComments {
			if _, err := tx.SoftDeleteUserComments(ctx, userID); err != nil {
				return err
			}
		}
		resourceID := strconv.FormatInt(userID, 10)
		if err := tx.InsertAdminAudit(ctx, store.AdminAudit{
			ActorUserID: actor.UserID, Action: "user.ban", ResourceType: "user", ResourceID: &resourceID,
			Outcome: "succeeded", RequestID: requestID, Metadata: map[string]any{"delete_comments": deleteComments},
		}); err != nil {
			return err
		}
		result, err = loadUserEntry(ctx, tx, updated.GitHubID)
		if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *Service) UnbanUser(ctx context.Context, actor Actor, userID int64, requestID string) (*UserEntry, error) {
	if err := actor.requireOwner(); err != nil {
		return nil, err
	}
	if userID <= 0 {
		return nil, apperr.Invalid("id", "必须是正整数")
	}
	if safeRequestID(requestID) == "" {
		return nil, apperr.Invalid("request_id", "格式不正确")
	}
	var result UserEntry
	err := s.Store.Tx(ctx, func(tx *store.Store) error {
		current, err := tx.LockUserForUpdate(ctx, userID)
		if err != nil {
			return err
		}
		if !current.Banned() {
			return apperr.ErrConflict
		}
		updated, err := tx.UnbanUser(ctx, userID)
		if err != nil {
			return err
		}
		resourceID := strconv.FormatInt(userID, 10)
		if err := tx.InsertAdminAudit(ctx, store.AdminAudit{
			ActorUserID: actor.UserID, Action: "user.unban", ResourceType: "user", ResourceID: &resourceID,
			Outcome: "succeeded", RequestID: requestID, Metadata: map[string]any{},
		}); err != nil {
			return err
		}
		result, err = loadUserEntry(ctx, tx, updated.GitHubID)
		if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func userEntry(row store.AdminUserRow) UserEntry {
	u := row.User
	return UserEntry{
		ID: u.ID, GitHubID: u.GitHubID, Login: u.Login, Name: u.Name,
		AvatarURL: safeGitHubAvatar(u.AvatarURL), Email: u.Email, EmailSource: u.EmailSource,
		NotifyReplies: u.NotifyReplies, BannedAt: u.BannedAt, BanReason: u.BanReason,
		CommentCount: row.CommentCount, LastCommentAt: row.LastCommentAt,
	}
}

func loadUserEntry(ctx context.Context, st *store.Store, githubID int64) (UserEntry, error) {
	rows, err := st.QueryAdminUsers(ctx, store.AdminUserQuery{Search: strconv.FormatInt(githubID, 10), Limit: 1})
	if err != nil {
		return UserEntry{}, err
	}
	if len(rows) != 1 {
		return UserEntry{}, apperr.ErrNotFound
	}
	return userEntry(rows[0]), nil
}

func isPositiveNumericID(value string) bool {
	id, err := strconv.ParseInt(value, 10, 64)
	return err == nil && id > 0
}

func isCompleteEmail(value string) bool {
	address, err := mail.ParseAddress(value)
	return err == nil && address.Name == "" && strings.EqualFold(address.Address, value)
}
