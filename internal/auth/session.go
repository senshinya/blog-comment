package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store"
)

const (
	CookieName    = "bc_session"
	SessionTTL    = 90 * 24 * time.Hour
	renewInterval = 24 * time.Hour // 距上次续期超过这么久才再续，避免每个请求都写库
)

type Sessions struct {
	store         *store.Store
	secure        bool
	sameSite      http.SameSite
	ownerGitHubID int64
	Now           func() time.Time
}

func NewSessions(st *store.Store, secure bool, ownerGitHubID int64) *Sessions {
	return NewSessionsWithSameSite(st, secure, http.SameSiteLaxMode, ownerGitHubID)
}

// NewSessionsWithSameSite 创建会话服务；跨站嵌入需显式传入 SameSite=None。
func NewSessionsWithSameSite(st *store.Store, secure bool, sameSite http.SameSite, ownerGitHubID int64) *Sessions {
	return &Sessions{store: st, secure: secure, sameSite: sameSite, ownerGitHubID: ownerGitHubID, Now: time.Now}
}

// NewToken 生成 32 字节随机 token 的 base64url 表示。
func NewToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// HashToken 返回库里存的 SHA-256。
func HashToken(raw string) []byte {
	h := sha256.Sum256([]byte(raw))
	return h[:]
}

// Issue 为用户创建会话并写 cookie。
func (s *Sessions) Issue(c *gin.Context, userID int64) error {
	raw, err := NewToken()
	if err != nil {
		return err
	}
	if err := s.store.CreateSession(c.Request.Context(), HashToken(raw), userID, s.Now().Add(SessionTTL)); err != nil {
		return err
	}
	s.setCookie(c, raw, int(SessionTTL.Seconds()))
	return nil
}

// Clear 删除当前会话并清 cookie。
func (s *Sessions) Clear(c *gin.Context) error {
	var err error
	if raw, cerr := c.Cookie(CookieName); cerr == nil && raw != "" {
		err = s.store.DeleteSession(c.Request.Context(), HashToken(raw))
	}
	s.setCookie(c, "", -1)
	return err
}

func (s *Sessions) setCookie(c *gin.Context, value string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     CookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   s.secure,
		SameSite: s.sameSite,
	})
}

// Middleware 解析会话 cookie，把 Viewer 放进 context。匿名、过期都放行，只是 Viewer 为空。
func (s *Sessions) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		raw, err := c.Cookie(CookieName)
		if err != nil || raw == "" {
			SetViewer(c, &Viewer{})
			c.Next()
			return
		}
		hash := HashToken(raw)
		now := s.Now()
		sess, user, err := s.store.GetSession(c.Request.Context(), hash, now)
		if err != nil {
			if errors.Is(err, apperr.ErrNotFound) {
				s.setCookie(c, "", -1)
				SetViewer(c, &Viewer{})
				c.Next()
				return
			}
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": gin.H{"code": "internal", "message": "会话读取失败"}})
			return
		}
		if sess.ExpiresAt.Sub(now) < SessionTTL-renewInterval {
			if err := s.store.ExtendSession(c.Request.Context(), hash, now.Add(SessionTTL)); err == nil {
				s.setCookie(c, raw, int(SessionTTL.Seconds()))
			}
		}
		SetViewer(c, &Viewer{User: user, IsOwner: user.GitHubID == s.ownerGitHubID})
		c.Next()
	}
}

// LogoutHandler 处理 POST /auth/logout。
func (s *Sessions) LogoutHandler(c *gin.Context) {
	if err := s.Clear(c); err != nil {
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": gin.H{"code": "internal", "message": "退出失败"}})
		return
	}
	c.Status(http.StatusNoContent)
}
