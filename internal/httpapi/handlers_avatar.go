package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/comment"
	"github.com/senshinya/blog-comment/internal/store"
)

const (
	maxAvatarBytes       = 2 << 20
	avatarCacheControl   = "public, max-age=3600, stale-while-revalidate=86400"
	defaultAvatarTimeout = 3 * time.Second
	maxAvatarRedirects   = 5
	avatarAccept         = "image/avif,image/webp,image/png,image/jpeg,image/gif,*/*;q=0.1"
)

type avatarHandler struct {
	store  *store.Store
	client *http.Client
	key    []byte
}

func validAvatarSource(raw string) (*url.URL, bool) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() != "avatars.githubusercontent.com" ||
		parsed.Port() != "" || parsed.User != nil || parsed.Fragment != "" {
		return nil, false
	}
	return parsed, true
}

func newAvatarClient(base *http.Client) *http.Client {
	if base == nil {
		base = &http.Client{}
	}
	client := *base
	client.Jar = nil
	if client.Transport == nil {
		client.Transport = http.DefaultTransport
	}
	if client.Timeout <= 0 {
		client.Timeout = defaultAvatarTimeout
	}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxAvatarRedirects {
			return http.ErrUseLastResponse
		}
		if _, ok := validAvatarSource(req.URL.String()); !ok {
			return http.ErrUseLastResponse
		}
		return nil
	}
	return &client
}

func avatarFailure(c *gin.Context, status int, code, message string) {
	c.Header("Cache-Control", "no-store")
	c.AbortWithStatusJSON(status, errorBody{Error: errorDetail{
		Code: code, Message: message, RequestID: requestID(c),
	}})
}

func (h avatarHandler) get(c *gin.Context) {
	userID, err := strconv.ParseInt(c.Param("user_id"), 10, 64)
	if err != nil || userID <= 0 {
		writeError(c, apperr.Invalid("user_id", "必须是正整数"))
		return
	}
	if !comment.VerifyPublicAvatarToken(h.key, userID, c.Param("token")) {
		avatarFailure(c, http.StatusNotFound, "not_found", "头像不存在")
		return
	}
	user, err := h.store.GetUser(c.Request.Context(), userID)
	if errors.Is(err, apperr.ErrNotFound) {
		avatarFailure(c, http.StatusNotFound, "not_found", "头像不存在")
		return
	}
	if err != nil {
		writeError(c, err)
		return
	}
	source, ok := validAvatarSource(user.AvatarURL)
	if !ok {
		avatarFailure(c, http.StatusNotFound, "not_found", "头像不存在")
		return
	}
	req, err := http.NewRequestWithContext(c.Request.Context(), http.MethodGet, source.String(), nil)
	if err != nil {
		avatarFailure(c, http.StatusBadGateway, "bad_gateway", "头像暂时不可用")
		return
	}
	req.Header.Set("Accept", avatarAccept)
	response, err := h.client.Do(req)
	if err != nil {
		avatarFailure(c, http.StatusBadGateway, "bad_gateway", "头像暂时不可用")
		return
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		avatarFailure(c, http.StatusBadGateway, "bad_gateway", "头像暂时不可用")
		return
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxAvatarBytes+1))
	if err != nil || len(body) == 0 || len(body) > maxAvatarBytes {
		avatarFailure(c, http.StatusBadGateway, "bad_gateway", "头像暂时不可用")
		return
	}
	contentType := http.DetectContentType(body)
	switch contentType {
	case "image/jpeg", "image/png", "image/webp", "image/gif":
	default:
		avatarFailure(c, http.StatusBadGateway, "bad_gateway", "头像暂时不可用")
		return
	}
	hash := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(hash[:]) + `"`
	c.Header("Cache-Control", avatarCacheControl)
	c.Header("ETag", etag)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Writer.Header().Del("X-Request-ID")
	if c.GetHeader("If-None-Match") == etag {
		c.Status(http.StatusNotModified)
		return
	}
	c.Data(http.StatusOK, contentType, body)
}

func registerAvatar(r *gin.Engine, d Deps) {
	h := avatarHandler{store: d.Store, client: newAvatarClient(d.AvatarClient), key: append([]byte(nil), d.Cfg.SessionSecret...)}
	r.GET("/avatar/:user_id/:token", Timeout(requestTimeout), h.get)
}
