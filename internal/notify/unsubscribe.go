// Package notify 负责评论创建后的邮件通知：收件人计算、模板渲染、outbox 入队与发送 worker。
package notify

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strconv"
)

var ErrBadToken = errors.New("无效的退订 token")

// unsubscribeKey 从 SESSION_SECRET 派生退订专用密钥，与 OAuth state 等用途隔离。
func unsubscribeKey(secret []byte) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte("unsubscribe"))
	return m.Sum(nil)
}

func unsubscribeMAC(secret []byte, id string) []byte {
	m := hmac.New(sha256.New, unsubscribeKey(secret))
	m.Write([]byte("unsub:" + id))
	return m.Sum(nil)
}

// UnsubscribeToken 生成 base64url(user_id + "." + HMAC-SHA256(K, "unsub:" + user_id))，不过期。
func UnsubscribeToken(secret []byte, userID int64) string {
	id := strconv.FormatInt(userID, 10)
	payload := append([]byte(id+"."), unsubscribeMAC(secret, id)...)
	return base64.RawURLEncoding.EncodeToString(payload)
}

// ParseUnsubscribeToken 校验签名并返回 user_id；任何不合法都返回 ErrBadToken。
func ParseUnsubscribeToken(secret []byte, token string) (int64, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return 0, ErrBadToken
	}
	idPart, mac, ok := bytes.Cut(raw, []byte("."))
	if !ok {
		return 0, ErrBadToken
	}
	id, err := strconv.ParseInt(string(idPart), 10, 64)
	if err != nil || id <= 0 {
		return 0, ErrBadToken
	}
	if !hmac.Equal(mac, unsubscribeMAC(secret, string(idPart))) {
		return 0, ErrBadToken
	}
	return id, nil
}
