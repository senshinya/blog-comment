package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

type oauthPurpose string

const (
	purposeComment oauthPurpose = "comment"
	purposeAdmin   oauthPurpose = "admin"
)

// oauthState 放在签名 cookie 里，随 OAuth 往返。
type oauthState struct {
	State    string       `json:"s"`
	ReturnTo string       `json:"r"`
	Exp      int64        `json:"e"`
	Purpose  oauthPurpose `json:"p,omitempty"`
}

// stateKey 从 SESSION_SECRET 派生专用密钥，和别的签名用途隔离。
func stateKey(secret []byte) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte("oauth-state"))
	return m.Sum(nil)
}

func signState(secret []byte, st oauthState) (string, error) {
	payload, err := json.Marshal(st)
	if err != nil {
		return "", err
	}
	p := base64.RawURLEncoding.EncodeToString(payload)
	m := hmac.New(sha256.New, stateKey(secret))
	m.Write([]byte(p))
	return p + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil)), nil
}

func verifyState(secret []byte, cookie string, now time.Time) (*oauthState, error) {
	p, sig, ok := strings.Cut(cookie, ".")
	if !ok {
		return nil, errors.New("state cookie 格式错误")
	}
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return nil, errors.New("state 签名不可解码")
	}
	m := hmac.New(sha256.New, stateKey(secret))
	m.Write([]byte(p))
	if !hmac.Equal(got, m.Sum(nil)) {
		return nil, errors.New("state 签名不匹配")
	}
	payload, err := base64.RawURLEncoding.DecodeString(p)
	if err != nil {
		return nil, errors.New("state 载荷不可解码")
	}
	var st oauthState
	if err := json.Unmarshal(payload, &st); err != nil {
		return nil, err
	}
	if now.Unix() > st.Exp {
		return nil, errors.New("state 已过期")
	}
	switch st.Purpose {
	case "":
		st.Purpose = purposeComment
	case purposeComment, purposeAdmin:
	default:
		return nil, errors.New("state purpose 无效")
	}
	return &st, nil
}
