package comment

import (
	"encoding/json"
	"github.com/senshinya/blog-comment/internal/translation"
	"time"
)

type UserView struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	Name      string `json:"name"`
	AvatarURL string `json:"avatar_url"`
	IsOwner   bool   `json:"is_owner"`
}

// CommentView 是下发给前端的评论。Deleted 为真时只序列化占位字段。
type CommentView struct {
	translation.Metadata
	ID              int64          `json:"id"`
	ParentID        *int64         `json:"parent_id"`
	Depth           int            `json:"depth"`
	Deleted         bool           `json:"-"`
	User            *UserView      `json:"user"`
	BodyHTML        string         `json:"body_html"`
	BodyMD          *string        `json:"body_md,omitempty"`
	CreatedAt       time.Time      `json:"created_at"`
	EditedAt        *time.Time     `json:"edited_at"`
	Reactions       map[string]int `json:"reactions"`
	ViewerReactions []string       `json:"viewer_reactions"`
	CanEdit         bool           `json:"can_edit"`
	CanDelete       bool           `json:"can_delete"`
}

type deletedView struct {
	ID       int64  `json:"id"`
	ParentID *int64 `json:"parent_id"`
	Depth    int    `json:"depth"`
	Deleted  bool   `json:"deleted"`
}

func (v CommentView) MarshalJSON() ([]byte, error) {
	if v.Deleted {
		return json.Marshal(deletedView{ID: v.ID, ParentID: v.ParentID, Depth: v.Depth, Deleted: true})
	}
	type plain CommentView // 去掉方法集，避免递归
	return json.Marshal(plain(v))
}

func emptyIfNil(m map[string]int) map[string]int {
	if m == nil {
		return map[string]int{}
	}
	return m
}

func emptySliceIfNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
