package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/oauth2"

	"github.com/senshinya/blog-comment/internal/ratelimit"
	"github.com/senshinya/blog-comment/internal/store"
)

const (
	stateCookieName = "oauth_state"
	stateTTL        = 10 * time.Minute
	// maxGitHubBody 限制 GitHub API 响应体，避免异常上游把内存吃满。
	maxGitHubBody = 1 << 20
)

type GitHubConfig struct {
	ClientID     string
	ClientSecret string
	BaseURL      string // 默认 https://github.com；测试指向伪造服务
	APIBaseURL   string // 默认 https://api.github.com
	PublicURL    string
	SiteOrigin   string
	Secret       []byte
	CookieSecure bool
}

type GitHub struct {
	oauth      *oauth2.Config
	apiBase    string
	siteOrigin string
	secret     []byte
	secure     bool
	sessions   *Sessions
	store      *store.Store
	limiter    *ratelimit.Limiter
	Client     *http.Client
	Now        func() time.Time
}

func NewGitHub(cfg GitHubConfig, st *store.Store, sessions *Sessions) *GitHub {
	return &GitHub{
		oauth: &oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			Scopes:       []string{"user:email"},
			RedirectURL:  cfg.PublicURL + "/auth/github/callback",
			Endpoint: oauth2.Endpoint{
				AuthURL:  cfg.BaseURL + "/login/oauth/authorize",
				TokenURL: cfg.BaseURL + "/login/oauth/access_token",
			},
		},
		apiBase:    cfg.APIBaseURL,
		siteOrigin: cfg.SiteOrigin,
		secret:     cfg.Secret,
		secure:     cfg.CookieSecure,
		sessions:   sessions,
		store:      st,
		limiter:    ratelimit.New(10, time.Minute),
		Client:     &http.Client{Timeout: 10 * time.Second},
		Now:        time.Now,
	}
}

// safeReturnTo 只接受博客站内地址，否则回落到站点首页。
func (g *GitHub) safeReturnTo(raw string) string {
	if raw == g.siteOrigin || strings.HasPrefix(raw, g.siteOrigin+"/") {
		return raw
	}
	return g.siteOrigin + "/"
}

// Login 处理 GET /auth/github/login?return_to=
func (g *GitHub) Login(c *gin.Context) {
	if ok, wait := g.limiter.Allow(c.ClientIP()); !ok {
		c.Header("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": gin.H{"code": "rate_limited", "message": "登录请求过于频繁"}})
		return
	}
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": gin.H{"code": "internal", "message": "生成 state 失败"}})
		return
	}
	state := hex.EncodeToString(buf)
	signed, err := signState(g.secret, oauthState{
		State:    state,
		ReturnTo: g.safeReturnTo(c.Query("return_to")),
		Exp:      g.Now().Add(stateTTL).Unix(),
	})
	if err != nil {
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": gin.H{"code": "internal", "message": "签名 state 失败"}})
		return
	}
	g.setStateCookie(c, signed, int(stateTTL.Seconds()))
	c.Redirect(http.StatusFound, g.oauth.AuthCodeURL(state))
}

func (g *GitHub) setStateCookie(c *gin.Context, value string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     stateCookieName,
		Value:    value,
		Path:     "/auth/github",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   g.secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// Callback 处理 GET /auth/github/callback?code=&state=
func (g *GitHub) Callback(c *gin.Context) {
	returnTo := g.siteOrigin + "/"
	fail := func(reason string, err error) {
		slog.Warn("GitHub 登录失败", "reason", reason, "err", err)
		c.Redirect(http.StatusSeeOther, withQuery(returnTo, "comment_login", "failed"))
	}

	cookie, err := c.Cookie(stateCookieName)
	if err != nil || cookie == "" {
		fail("缺少 state cookie", err)
		return
	}
	g.setStateCookie(c, "", -1)

	st, err := verifyState(g.secret, cookie, g.Now())
	if err != nil {
		fail("state 校验失败", err)
		return
	}
	returnTo = st.ReturnTo
	if c.Query("state") != st.State {
		fail("state 不匹配", nil)
		return
	}
	code := c.Query("code")
	if code == "" {
		fail("缺少 code", nil)
		return
	}

	ctx := context.WithValue(c.Request.Context(), oauth2.HTTPClient, g.Client)
	tok, err := g.oauth.Exchange(ctx, code)
	if err != nil {
		fail("换取 token 失败", err)
		return
	}
	gu, err := g.fetchUser(ctx, tok.AccessToken)
	if err != nil {
		fail("读取用户资料失败", err)
		return
	}
	email, err := g.fetchPrimaryEmail(ctx, tok.AccessToken)
	if err != nil {
		slog.Warn("读取 GitHub 邮箱失败，继续登录", "err", err)
	}

	name := ""
	if gu.Name != nil {
		name = *gu.Name
	}
	user, err := g.store.UpsertUserFromOAuth(c.Request.Context(), store.UpsertUserParams{
		GitHubID: gu.ID, Login: gu.Login, Name: name, AvatarURL: gu.AvatarURL, Email: email,
	})
	if err != nil {
		fail("写入用户失败", err)
		return
	}
	if err := g.sessions.Issue(c, user.ID); err != nil {
		fail("创建会话失败", err)
		return
	}
	c.Redirect(http.StatusSeeOther, returnTo)
}

type githubUser struct {
	ID        int64   `json:"id"`
	Login     string  `json:"login"`
	Name      *string `json:"name"`
	AvatarURL string  `json:"avatar_url"`
}

type githubEmail struct {
	Email    string `json:"email"`
	Primary  bool   `json:"primary"`
	Verified bool   `json:"verified"`
}

func (g *GitHub) getJSON(ctx context.Context, token, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.apiBase+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := g.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub %s 返回 %s", path, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxGitHubBody)).Decode(out)
}

func (g *GitHub) fetchUser(ctx context.Context, token string) (*githubUser, error) {
	var u githubUser
	if err := g.getJSON(ctx, token, "/user", &u); err != nil {
		return nil, err
	}
	if u.ID == 0 || u.Login == "" {
		return nil, fmt.Errorf("GitHub 用户资料不完整")
	}
	return &u, nil
}

// fetchPrimaryEmail 取 primary && verified 的邮箱；没有则任一 verified；都没有返回 nil。
func (g *GitHub) fetchPrimaryEmail(ctx context.Context, token string) (*string, error) {
	var emails []githubEmail
	if err := g.getJSON(ctx, token, "/user/emails", &emails); err != nil {
		return nil, err
	}
	var verified *string
	for i := range emails {
		e := emails[i]
		if !e.Verified {
			continue
		}
		if e.Primary {
			return &e.Email, nil
		}
		if verified == nil {
			verified = &e.Email
		}
	}
	return verified, nil
}

func withQuery(rawURL, key, value string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	q := u.Query()
	q.Set(key, value)
	u.RawQuery = q.Encode()
	return u.String()
}
