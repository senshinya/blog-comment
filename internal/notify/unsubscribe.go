// Package notify 负责评论创建后的邮件通知：收件人计算、模板渲染、outbox 入队与发送 worker。
package notify

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
)

var ErrBadToken = errors.New("无效的退订 token")

const (
	UnsubscribeGlobal = "global"
	UnsubscribePage   = "page"
)

type UnsubscribeScope struct {
	Kind   string
	UserID int64
	PageID *int64
}

// unsubscribeKey 从 SESSION_SECRET 派生退订专用密钥，与 OAuth state 等用途隔离。
func unsubscribeKey(secret []byte) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte("unsubscribe"))
	return m.Sum(nil)
}

func unsubscribeMAC(secret []byte, payload string) []byte {
	m := hmac.New(sha256.New, unsubscribeKey(secret))
	m.Write([]byte("unsub-v2:" + payload))
	return m.Sum(nil)
}

func legacyUnsubscribeMAC(secret []byte, userID string) []byte {
	m := hmac.New(sha256.New, unsubscribeKey(secret))
	m.Write([]byte("unsub:" + userID))
	return m.Sum(nil)
}

func encodeUnsubscribeToken(secret []byte, payload string) string {
	raw := append([]byte(payload+"."), unsubscribeMAC(secret, payload)...)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func GlobalUnsubscribeToken(secret []byte, userID int64) string {
	return encodeUnsubscribeToken(secret, UnsubscribeGlobal+":"+strconv.FormatInt(userID, 10))
}

func PageUnsubscribeToken(secret []byte, userID, pageID int64) string {
	return encodeUnsubscribeToken(secret, UnsubscribePage+":"+strconv.FormatInt(userID, 10)+":"+strconv.FormatInt(pageID, 10))
}

// UnsubscribeToken 保留为全局退订 token 的兼容别名。
func UnsubscribeToken(secret []byte, userID int64) string {
	return GlobalUnsubscribeToken(secret, userID)
}

// ParseUnsubscribeToken 校验签名并返回明确作用域；任何不合法都返回 ErrBadToken。
func ParseUnsubscribeToken(secret []byte, token string) (UnsubscribeScope, error) {
	bad := func() (UnsubscribeScope, error) { return UnsubscribeScope{}, ErrBadToken }
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return bad()
	}
	payloadPart, mac, ok := bytes.Cut(raw, []byte("."))
	if !ok || len(mac) != sha256.Size {
		return bad()
	}
	payload := string(payloadPart)
	if !hmac.Equal(mac, unsubscribeMAC(secret, payload)) {
		// v0.1.2 tokens were unscoped user IDs. Treat a valid legacy token as the
		// global scope so already-delivered unsubscribe links survive the upgrade.
		userID, parseErr := strconv.ParseInt(payload, 10, 64)
		if parseErr != nil || userID <= 0 || !hmac.Equal(mac, legacyUnsubscribeMAC(secret, payload)) {
			return bad()
		}
		return UnsubscribeScope{Kind: UnsubscribeGlobal, UserID: userID}, nil
	}
	parts := strings.Split(payload, ":")
	if len(parts) < 2 {
		return bad()
	}
	userID, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || userID <= 0 {
		return bad()
	}
	switch parts[0] {
	case UnsubscribeGlobal:
		if len(parts) != 2 {
			return bad()
		}
		return UnsubscribeScope{Kind: UnsubscribeGlobal, UserID: userID}, nil
	case UnsubscribePage:
		if len(parts) != 3 {
			return bad()
		}
		pageID, parseErr := strconv.ParseInt(parts[2], 10, 64)
		if parseErr != nil || pageID <= 0 {
			return bad()
		}
		return UnsubscribeScope{Kind: UnsubscribePage, UserID: userID, PageID: &pageID}, nil
	default:
		return bad()
	}
}
