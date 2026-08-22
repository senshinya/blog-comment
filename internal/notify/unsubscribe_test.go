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
	global := notify.GlobalUnsubscribeToken(secret, 42)
	page := notify.PageUnsubscribeToken(secret, 42, 9)
	for _, token := range []string{global, page} {
		assert.NotContains(t, token, "=")
		assert.NotContains(t, token, "+")
		assert.NotContains(t, token, "/")
	}
	scope, err := notify.ParseUnsubscribeToken(secret, global)
	require.NoError(t, err)
	assert.Equal(t, notify.UnsubscribeScope{Kind: notify.UnsubscribeGlobal, UserID: 42}, scope)
	scope, err = notify.ParseUnsubscribeToken(secret, page)
	require.NoError(t, err)
	require.NotNil(t, scope.PageID)
	assert.Equal(t, notify.UnsubscribePage, scope.Kind)
	assert.Equal(t, int64(42), scope.UserID)
	assert.Equal(t, int64(9), *scope.PageID)
	assert.Equal(t, global, notify.GlobalUnsubscribeToken(secret, 42), "确定性")
	assert.NotEqual(t, global, page, "作用域必须分离")
}

func TestUnsubscribeToken_Invalid(t *testing.T) {
	tok := notify.GlobalUnsubscribeToken(secret, 42)
	for name, bad := range map[string]string{
		"空":       "",
		"乱码":      "@@@",
		"无分隔":     "NDI",
		"密钥不同":    notify.GlobalUnsubscribeToken([]byte(strings.Repeat("z", 32)), 42),
		"篡改 id":   strings.Replace(tok, tok[:1], "X", 1),
		"id 非正整数": notify.GlobalUnsubscribeToken(secret, 0),
	} {
		_, err := notify.ParseUnsubscribeToken(secret, bad)
		assert.ErrorIs(t, err, notify.ErrBadToken, name)
	}
}
