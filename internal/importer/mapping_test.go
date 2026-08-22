package importer_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/senshinya/blog-comment/internal/importer"
)

func TestMapTitle(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		category string
		title    string
		want     string
		ok       bool
	}{
		{name: "pathname", category: "Announcements", title: "/posts/hello", want: "/posts/hello", ok: true},
		{name: "trailing slash", category: "Announcements", title: "/posts/hello/", want: "/posts/hello", ok: true},
		{name: "whitespace query hash and duplicate slash", category: "Announcements", title: "  /a//b?x=1#h ", want: "/a/b", ok: true},
		{name: "root", category: "Announcements", title: "/", want: "/", ok: true},
		{name: "blank", category: "Announcements", title: "   ", ok: false},
		{name: "random title", category: "Announcements", title: "Some random title", ok: false},
		{name: "invalid utf8", category: "Announcements", title: "/\xff", ok: false},

		// giscus 是否把前导 / 写进标题取决于站点侧怎么传 term，两种形态都要接受。
		{name: "no leading slash", category: "Announcements", title: "posts/hello", want: "/posts/hello", ok: true},
		{name: "no leading slash trailing slash", category: "Announcements", title: "fiddling/macos-26-trial/", want: "/fiddling/macos-26-trial", ok: true},
		{name: "no leading slash nested", category: "Announcements", title: "projects/mydb/mydb7", want: "/projects/mydb/mydb7", ok: true},
		{name: "no leading slash single segment", category: "Announcements", title: "friends/", want: "/friends", ok: true},
		{name: "no leading slash underscore segment", category: "Announcements", title: "notes/system_architect/knowledge/knowledge1", want: "/notes/system_architect/knowledge/knowledge1", ok: true},
		{name: "no leading slash query and hash", category: "Announcements", title: "  a//b?x=1#h ", want: "/a/b", ok: true},
		// 补前导 / 不放松任何安全判定。
		{name: "no leading slash parent segment", category: "Announcements", title: "../etc/passwd", ok: false},
		{name: "no leading slash percent encoded parent segment", category: "Announcements", title: "%2e%2e/etc/passwd", ok: false},
		{name: "no leading slash backslash", category: "Announcements", title: `posts\hello`, ok: false},
		{name: "no leading slash invalid utf8", category: "Announcements", title: "posts/\xff", ok: false},
		// memo 语义仍然只在 Memos 分类生效：这里只当成普通 pathname，不会变成 /memos/12。
		{name: "memo syntax outside category", category: "Announcements", title: "memo/12", want: "/memo/12", ok: true},
		{name: "memo numeric", category: "Memos", title: "memo/12", want: "/memos/12", ok: true},
		{name: "memo opaque id", category: "Memos", title: "memo/abc-DEF", want: "/memos/abc-DEF", ok: true},
		{name: "memo underscore id", category: "Memos", title: "memo/abc_DEF", want: "/memos/abc_DEF", ok: true},
		{name: "memo surrounding whitespace", category: "Memos", title: "  memo/12  ", want: "/memos/12", ok: true},
		{name: "memo empty id", category: "Memos", title: "memo/", ok: false},
		{name: "memo nested id", category: "Memos", title: "memo/a/b", ok: false},
		{name: "memo pathname", category: "Memos", title: "/memos/12", ok: false},
		{name: "memo bare id", category: "Memos", title: "12", ok: false},
		{name: "memo blank in id", category: "Memos", title: "memo/a b", ok: false},
		{name: "memo query would collide", category: "Memos", title: "memo/a?b", ok: false},
		{name: "memo hash would collide", category: "Memos", title: "memo/a#b", ok: false},
		{name: "memo dot", category: "Memos", title: "memo/.", ok: false},
		{name: "memo parent segment", category: "Memos", title: "memo/..", ok: false},
		{name: "memo percent encoded parent segment", category: "Memos", title: "memo/%2e%2e", ok: false},
		{name: "memo percent escape", category: "Memos", title: "memo/%41", ok: false},
		{name: "memo backslash", category: "Memos", title: `memo/a\b`, ok: false},
		{name: "memo unicode", category: "Memos", title: "memo/你好", ok: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok := importer.MapTitle(tt.category, tt.title)
			assert.Equal(t, tt.ok, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestMapTitle_RejectsBrowserDotSegmentsAndBackslashes(t *testing.T) {
	t.Parallel()

	for _, title := range []string{
		`/a\b`,
		`/a/\../b`,
		"/a/./b",
		"/a/../b",
		"/a/%2e/b",
		"/a/%2E/b",
		"/a/.%2e/b",
		"/a/%2e./b",
		"/a/%2e%2e/b",
		"/a/%2E%2E/b",
	} {
		title := title
		t.Run(title, func(t *testing.T) {
			t.Parallel()
			got, ok := importer.MapTitle("Announcements", title)
			assert.False(t, ok)
			assert.Empty(t, got)
		})
	}
}

func TestMapTitle_PreservesSafePercentEscapesAndNormalization(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		title string
		want  string
	}{
		{title: "/a/%2F/b", want: "/a/%2F/b"},
		{title: "/a/%5C/b", want: "/a/%5C/b"},
		{title: "/a/foo%2e/b", want: "/a/foo%2e/b"},
		{title: "/a/.../b", want: "/a/.../b"},
		{title: "/a//b?next=/../unsafe#fragment", want: "/a/b"},
	} {
		tt := tt
		t.Run(tt.title, func(t *testing.T) {
			t.Parallel()
			got, ok := importer.MapTitle("Announcements", tt.title)
			assert.True(t, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestMapReaction(t *testing.T) {
	t.Parallel()

	want := map[string]string{
		"THUMBS_UP":   "+1",
		"THUMBS_DOWN": "-1",
		"LAUGH":       "laugh",
		"HOORAY":      "hooray",
		"CONFUSED":    "confused",
		"HEART":       "heart",
		"ROCKET":      "rocket",
		"EYES":        "eyes",
	}
	for in, out := range want {
		got, ok := importer.MapReaction(in)
		assert.True(t, ok, in)
		assert.Equal(t, out, got, in)
	}
	for _, in := range []string{"PARTY", "thumbs_up", " THUMBS_UP", ""} {
		got, ok := importer.MapReaction(in)
		assert.False(t, ok, in)
		assert.Empty(t, got, in)
	}
}

func TestGhostConstants(t *testing.T) {
	t.Parallel()

	assert.Equal(t, int64(10137), importer.GhostGitHubID)
	assert.Equal(t, "ghost", importer.GhostLogin)
	assert.Equal(t, "https://avatars.githubusercontent.com/u/10137", importer.GhostAvatarURL)
}
