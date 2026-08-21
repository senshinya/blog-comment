package notify_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/notify"
)

var secret = []byte(strings.Repeat("k", 32))

func TestUnsubscribeToken_RoundTrip(t *testing.T) {
	tok := notify.UnsubscribeToken(secret, 42)
	assert.NotContains(t, tok, "=")
	assert.NotContains(t, tok, "+")
	assert.NotContains(t, tok, "/")
	id, err := notify.ParseUnsubscribeToken(secret, tok)
	require.NoError(t, err)
	assert.Equal(t, int64(42), id)
	assert.Equal(t, tok, notify.UnsubscribeToken(secret, 42), "确定性")
}

func TestUnsubscribeToken_Invalid(t *testing.T) {
	tok := notify.UnsubscribeToken(secret, 42)
	for name, bad := range map[string]string{
		"空":       "",
		"乱码":      "@@@",
		"无分隔":     "NDI",
		"密钥不同":    notify.UnsubscribeToken([]byte(strings.Repeat("z", 32)), 42),
		"篡改 id":   strings.Replace(tok, tok[:1], "X", 1),
		"id 非正整数": notify.UnsubscribeToken(secret, 0),
	} {
		_, err := notify.ParseUnsubscribeToken(secret, bad)
		assert.ErrorIs(t, err, notify.ErrBadToken, name)
	}
}
