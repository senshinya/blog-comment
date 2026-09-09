package admin

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/comment"
	"github.com/senshinya/blog-comment/internal/markdown"
	"github.com/senshinya/blog-comment/internal/store"
)

const maxCommentSearchRunes = 200

type CommentQuery struct {
	Search        string     `json:"search"`
	State         string     `json:"state"`
	PageKey       string     `json:"page_key"`
	CreatedAfter  *time.Time `json:"created_after"`
	CreatedBefore *time.Time `json:"created_before"`
	BeforeID      int64      `json:"before_id"`
	Limit         int        `json:"limit"`
	Page          *int64     `json:"page,omitempty"`
}

type CommentAuthor struct {
	ID        int64  `json:"id"`
	GitHubID  int64  `json:"github_id"`
	Login     string `json:"login"`
	Name      string `json:"name"`
	AvatarURL string `json:"avatar_url,omitempty"`
}

type CommentEntry struct {
	ID                int64                    `json:"id"`
	ParentID          *int64                   `json:"parent_id"`
	Depth             int                      `json:"depth"`
	BodyMD            string                   `json:"body_md"`
	PageKey           string                   `json:"page_key"`
	PageTitle         string                   `json:"page_title"`
	Author            CommentAuthor            `json:"author"`
	CreatedAt         time.Time                `json:"created_at"`
	EditedAt          *time.Time               `json:"edited_at"`
	DeletedAt         *time.Time               `json:"deleted_at"`
	Parent            *CommentParentContext    `json:"parent,omitempty"`
	SourceLanguage    string                   `json:"source_language"`
	TranslationStatus string                   `json:"translation_status"`
	Translations      []CommentLanguageVersion `json:"translations"`
}

type CommentLanguageVersion struct {
	Language            string `json:"language"`
	Available           bool   `json:"available"`
	IsMachineTranslated bool   `json:"is_machine_translated"`
	BodyHTML            string `json:"body_html,omitempty"`
}

type CommentParentAuthor struct {
	Login string `json:"login"`
	Name  string `json:"name"`
}

type CommentParentContext struct {
	ID        int64               `json:"id"`
	BodyMD    string              `json:"body_md"`
	Author    CommentParentAuthor `json:"author"`
	CreatedAt time.Time           `json:"created_at"`
	DeletedAt *time.Time          `json:"deleted_at"`
}

type CommentPage struct {
	Items        []CommentEntry     `json:"items"`
	NextBeforeID int64              `json:"next_before_id,omitempty"`
	Pagination   *CommentPagination `json:"pagination,omitempty"`
}

type CommentPagination struct {
	Page       int64 `json:"page"`
	PageSize   int   `json:"page_size"`
	Total      int64 `json:"total"`
	TotalPages int64 `json:"total_pages"`
}

func (s *Service) QueryComments(ctx context.Context, actor Actor, query CommentQuery) (*CommentPage, error) {
	if err := actor.requireOwner(); err != nil {
		return nil, err
	}
	query.Search = strings.TrimSpace(query.Search)
	if n := utf8.RuneCountInString(query.Search); n > 0 && n < 3 {
		return nil, apperr.Invalid("search", "至少输入 3 个字符")
	} else if n > maxCommentSearchRunes {
		return nil, apperr.Invalid("search", "不能超过 200 个字符")
	}
	query.PageKey = strings.TrimSpace(query.PageKey)
	if query.State != "" && query.State != "live" && query.State != "deleted" {
		return nil, apperr.Invalid("state", "值不正确")
	}
	if query.CreatedAfter != nil && query.CreatedBefore != nil && query.CreatedAfter.After(*query.CreatedBefore) {
		return nil, apperr.Invalid("created_before", "不能早于开始时间")
	}
	if query.BeforeID < 0 {
		return nil, apperr.Invalid("before_id", "不能为负数")
	}
	if query.Limit < 0 {
		return nil, apperr.Invalid("limit", "不能为负数")
	}
	if query.Page != nil {
		if *query.Page < 1 {
			return nil, apperr.Invalid("page", "必须是正整数")
		}
		if query.BeforeID != 0 {
			return nil, apperr.Invalid("before_id", "不能与 page 同时使用")
		}
	}
	limit := query.Limit
	if limit == 0 {
		limit = defaultQueryLimit
	} else if limit > maxQueryLimit {
		limit = maxQueryLimit
	}
	storeQuery := store.AdminCommentQuery{
		Search: query.Search, State: query.State, PageKey: query.PageKey,
		CreatedAfter: query.CreatedAfter, CreatedBefore: query.CreatedBefore,
		BeforeID: query.BeforeID, Limit: limit + 1,
	}
	if query.Page != nil {
		storeQuery.Limit = limit
		result, err := s.Store.QueryAdminCommentsPage(ctx, storeQuery, *query.Page)
		if err != nil {
			return nil, err
		}
		page := &CommentPage{Items: make([]CommentEntry, len(result.Rows)), Pagination: &CommentPagination{
			Page: result.Page, PageSize: limit, Total: result.Total, TotalPages: result.TotalPages,
		}}
		for i, row := range result.Rows {
			page.Items[i] = commentEntry(row)
		}
		return page, nil
	}
	rows, err := s.Store.QueryAdminComments(ctx, storeQuery)
	if err != nil {
		return nil, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	page := &CommentPage{Items: make([]CommentEntry, len(rows))}
	for i, row := range rows {
		page.Items[i] = commentEntry(row)
	}
	if hasMore {
		page.NextBeforeID = page.Items[len(page.Items)-1].ID
	}
	return page, nil
}

// EditComment edits any author's comment without changing its visibility or sending mail.
func (s *Service) EditComment(ctx context.Context, actor Actor, commentID int64, bodyMD, requestID string) error {
	if err := actor.requireOwner(); err != nil {
		return err
	}
	if commentID <= 0 {
		return apperr.Invalid("id", "必须是正整数")
	}
	if safeRequestID(requestID) == "" {
		return apperr.Invalid("request_id", "格式不正确")
	}
	body, err := comment.NormalizeBody(bodyMD)
	if err != nil {
		return err
	}
	html, err := markdown.Render(body)
	if err != nil {
		return fmt.Errorf("渲染 Markdown: %w", err)
	}
	resourceID := strconv.FormatInt(commentID, 10)
	return s.Store.Tx(ctx, func(tx *store.Store) error {
		if _, err := tx.UpdateAdminCommentBody(ctx, commentID, body, html); err != nil {
			return err
		}
		return tx.InsertAdminAudit(ctx, store.AdminAudit{
			ActorUserID: actor.UserID, Action: "comment.edit", ResourceType: "comment", ResourceID: &resourceID,
			Outcome: "succeeded", RequestID: requestID,
		})
	})
}

func (s *Service) DeleteComment(ctx context.Context, actor Actor, commentID int64, requestID string) error {
	return s.mutateComment(ctx, actor, commentID, requestID, "comment.delete", "deleted", func(tx *store.Store) error {
		return tx.SoftDeleteComment(ctx, commentID)
	})
}

func (s *Service) RestoreComment(ctx context.Context, actor Actor, commentID int64, requestID string) error {
	return s.mutateComment(ctx, actor, commentID, requestID, "comment.restore", "live", func(tx *store.Store) error {
		return tx.RestoreComment(ctx, commentID)
	})
}

func (s *Service) mutateComment(
	ctx context.Context,
	actor Actor,
	commentID int64,
	requestID, action, state string,
	mutate func(*store.Store) error,
) error {
	if err := actor.requireOwner(); err != nil {
		return err
	}
	if commentID <= 0 {
		return apperr.Invalid("id", "必须是正整数")
	}
	if safeRequestID(requestID) == "" {
		return apperr.Invalid("request_id", "格式不正确")
	}
	resourceID := strconv.FormatInt(commentID, 10)
	return s.Store.Tx(ctx, func(tx *store.Store) error {
		if err := mutate(tx); err != nil {
			return err
		}
		return tx.InsertAdminAudit(ctx, store.AdminAudit{
			ActorUserID: actor.UserID, Action: action, ResourceType: "comment", ResourceID: &resourceID,
			Outcome: "succeeded", RequestID: requestID, Metadata: map[string]any{"state": state},
		})
	})
}

func commentEntry(row store.AdminCommentRow) CommentEntry {
	entry := CommentEntry{
		ID: row.ID, ParentID: row.ParentID, Depth: row.Depth, BodyMD: row.BodyMD,
		PageKey: row.PageKey, PageTitle: row.PageTitle,
		Author: CommentAuthor{
			ID: row.AuthorID, GitHubID: row.AuthorGitHubID, Login: row.AuthorLogin,
			Name: row.AuthorName, AvatarURL: safeGitHubAvatar(row.AuthorAvatarURL),
		},
		CreatedAt: row.CreatedAt, EditedAt: row.EditedAt, DeletedAt: row.DeletedAt,
		SourceLanguage: row.SourceLanguage, TranslationStatus: row.TranslationStatus,
		Translations: make([]CommentLanguageVersion, 0, 3),
	}
	for _, language := range []string{"zh", "en", "jp"} {
		version := CommentLanguageVersion{Language: language}
		if row.TranslationStatus == "ready" && row.DeletedAt == nil {
			body := row.TranslationBodies[language]
			if language == row.SourceLanguage {
				body = row.OriginalHTML
			}
			if strings.TrimSpace(body) != "" {
				version.Available = true
				version.BodyHTML = body
				version.IsMachineTranslated = language != row.SourceLanguage
			}
		}
		entry.Translations = append(entry.Translations, version)
	}
	if row.Parent != nil {
		entry.Parent = &CommentParentContext{
			ID: row.Parent.ID, BodyMD: row.Parent.BodyMD,
			Author:    CommentParentAuthor{Login: row.Parent.AuthorLogin, Name: row.Parent.AuthorName},
			CreatedAt: row.Parent.CreatedAt, DeletedAt: row.Parent.DeletedAt,
		}
	}
	return entry
}

func safeGitHubAvatar(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Host != "avatars.githubusercontent.com" || parsed.User != nil {
		return ""
	}
	return parsed.String()
}
