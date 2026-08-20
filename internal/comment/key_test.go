package comment

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/apperr"
)

func TestNormalizeKey(t *testing.T) {
	cases := []struct{ in, want string }{
		{"/a", "/a"},
		{"/a/", "/a"},
		{"/a?x=1#c", "/a"},
		{"//a//b/", "/a/b"},
		{"/", "/"},
		{"///", "/"},
		{"/A/B", "/A/B"},
		{"/memos/abc-123", "/memos/abc-123"},
	}
	for _, c := range cases {
		got, err := NormalizeKey(c.in)
		require.NoError(t, err, c.in)
		assert.Equal(t, c.want, got, c.in)
	}
}

func TestNormalizeKey_Invalid(t *testing.T) {
	for _, in := range []string{"", "a", "a/b", "/a/../b", "/a b", "/a\tb", "/\xff", "/" + strings.Repeat("x", 600)} {
		_, err := NormalizeKey(in)
		var v *apperr.Validation
		require.True(t, errors.As(err, &v), "%q 应返回 Validation 错误", in)
		assert.Equal(t, "key", v.Field)
	}
}

func TestValidEmoji(t *testing.T) {
	for _, e := range Emojis {
		assert.True(t, ValidEmoji(e), e)
	}
	assert.False(t, ValidEmoji("thumbsup"))
	assert.False(t, ValidEmoji(""))
}
