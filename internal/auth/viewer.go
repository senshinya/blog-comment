// Package auth 负责 GitHub OAuth 登录与服务端会话。
package auth

import (
	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/store"
)

// Viewer 是当前请求的访问者；匿名时 User 为 nil。
type Viewer struct {
	User    *store.User
	IsOwner bool
}

func (v *Viewer) LoggedIn() bool       { return v != nil && v.User != nil }
func (v *Viewer) Banned() bool         { return v.LoggedIn() && v.User.Banned() }
func (v *Viewer) IsUser(id int64) bool { return v.LoggedIn() && v.User.ID == id }

const viewerKey = "auth.viewer"

func SetViewer(c *gin.Context, v *Viewer) { c.Set(viewerKey, v) }

// ViewerFrom 取当前 Viewer；中间件未运行时返回匿名。
func ViewerFrom(c *gin.Context) *Viewer {
	if v, ok := c.Get(viewerKey); ok {
		if vv, ok := v.(*Viewer); ok && vv != nil {
			return vv
		}
	}
	return &Viewer{}
}
