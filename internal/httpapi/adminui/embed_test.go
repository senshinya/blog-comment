package adminui

import (
	"strings"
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

func TestAvatarFallbackInitializesBeforeAndAfterImageErrors(t *testing.T) {
	path := AssetPath("common.js")
	body, _, ok := Asset(path)
	assert.True(t, ok)
	script := string(body)

	assert.Contains(t, script, "function showAvatarFallback(avatar)")
	assert.Contains(t, script, `document.querySelectorAll("[data-avatar]").forEach`)
	listener := strings.Index(script, `avatar.addEventListener("error"`)
	alreadyFailed := strings.Index(script, "avatar.complete && avatar.naturalWidth === 0")
	assert.GreaterOrEqual(t, listener, 0)
	assert.Greater(t, alreadyFailed, listener, "必须先监听后检查，避免初始化期间再次丢失 error")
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
