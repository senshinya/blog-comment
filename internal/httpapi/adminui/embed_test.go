package adminui

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSafeAvatarURL(t *testing.T) {
	tests := []struct {
		name, raw, want string
	}{
		{name: "github avatar", raw: "https://avatars.githubusercontent.com/u/123?v=4", want: "https://avatars.githubusercontent.com/u/123?v=4"},
		{name: "http", raw: "http://avatars.githubusercontent.com/u/123"},
		{name: "host suffix", raw: "https://avatars.githubusercontent.com.evil.test/u/123"},
		{name: "host prefix", raw: "https://evil-avatars.githubusercontent.com/u/123"},
		{name: "userinfo", raw: "https://owner@avatars.githubusercontent.com/u/123"},
		{name: "other host", raw: "https://github.com/avatar.png"},
		{name: "relative", raw: "/avatar.png"},
		{name: "malformed", raw: "://"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, SafeAvatarURL(tt.raw))
		})
	}
}

func TestEmbeddedAssetsHaveStableFingerprintPaths(t *testing.T) {
	css := AssetPath("admin.css")
	js := AssetPath("common.js")
	assert.Regexp(t, `^/admin/assets/admin\.[a-f0-9]{12}\.css$`, css)
	assert.Regexp(t, `^/admin/assets/common\.[a-f0-9]{12}\.js$`, js)
	assert.NotEqual(t, css, js)

	_, contentType, ok := Asset(css)
	assert.True(t, ok)
	assert.Equal(t, "text/css; charset=utf-8", contentType)
	_, contentType, ok = Asset(js)
	assert.True(t, ok)
	assert.Equal(t, "text/javascript; charset=utf-8", contentType)
	_, _, ok = Asset("/admin/assets/admin.css")
	assert.False(t, ok)
}
