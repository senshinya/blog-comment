package notify_test

import (
	"flag"
	"html/template"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/notify"
	"github.com/senshinya/blog-comment/internal/store"
)

var update = flag.Bool("update", false, "重新生成 golden 文件")

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if *update {
		require.NoError(t, os.MkdirAll("testdata", 0o755))
		require.NoError(t, os.WriteFile(path, []byte(got), 0o644))
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "缺少 golden：先跑 go test ./internal/notify/ -run TestRender -update")
	assert.Equal(t, string(want), got)
}

func sampleData(reply bool) notify.EmailData {
	d := notify.EmailData{
		AuthorName: "Alice", AuthorURL: "https://github.com/alice",
		Title: "关于 Go 的并发", Time: "2026-08-21 10:30 (UTC+8)",
		BodyMD: "**同意**，不过 <b>注意</b> 这里。", BodyHTML: template.HTML("<p><strong>同意</strong>，不过 &lt;b&gt;注意&lt;/b&gt; 这里。</p>"),
		Link: "https://blog.example.com/posts/go-concurrency#comment-42",
	}
	if reply {
		d.IsReply = true
		d.ParentAuthorName = "Bob <script>"
		d.ParentQuote = "我觉得 channel 更清晰 & 更安全"
		d.UnsubscribeURL = "https://comment.example.com/unsubscribe?token=abc"
	}
	return d
}

func TestRender_Golden(t *testing.T) {
	cases := []struct {
		name, kind string
		reply      bool
	}{
		{"owner_root", notify.KindOwnerNewComment, false},
		{"owner_reply", notify.KindOwnerNewComment, true},
		{"reply", notify.KindReply, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, err := notify.Render(tc.kind, sampleData(tc.reply))
			require.NoError(t, err)
			golden(t, tc.name+".txt", r.Text)
			golden(t, tc.name+".html", r.HTML)
			golden(t, tc.name+".subject", r.Subject)
		})
	}
}

func TestRender_Subjects(t *testing.T) {
	assert.Equal(t, "[博客评论] Alice 评论了《关于 Go 的并发》", notify.Subject(notify.KindOwnerNewComment, sampleData(false)))
	assert.Equal(t, "[博客评论] Alice 回复了 Bob <script> 在《关于 Go 的并发》下的评论", notify.Subject(notify.KindOwnerNewComment, sampleData(true)))
	assert.Equal(t, "Alice 回复了你在《关于 Go 的并发》的评论", notify.Subject(notify.KindReply, sampleData(true)))
}

func TestRender_ContentRules(t *testing.T) {
	r, err := notify.Render(notify.KindReply, sampleData(true))
	require.NoError(t, err)
	// 文本版用 body_md，HTML 版嵌入 body_html
	assert.Contains(t, r.Text, "**同意**")
	assert.Contains(t, r.HTML, "<strong>同意</strong>")
	// 引用在 HTML 里被转义（reply 邮件按 spec §8.4 不重复出现父作者昵称，见下方 oReply 用例）
	assert.Contains(t, r.HTML, "&amp; 更安全")
	// 链接与退订
	assert.Contains(t, r.Text, "https://blog.example.com/posts/go-concurrency#comment-42")
	assert.Contains(t, r.HTML, `href="https://comment.example.com/unsubscribe?token=abc"`)
	assert.Contains(t, r.Text, "退订：https://comment.example.com/unsubscribe?token=abc")
	assert.NotContains(t, r.HTML, "<img", "不含图片")
	assert.NotContains(t, r.HTML, "<style", "只用内联样式")

	o, err := notify.Render(notify.KindOwnerNewComment, sampleData(false))
	require.NoError(t, err)
	assert.NotContains(t, o.HTML, "unsubscribe", "博主通知没有退订链接")
	assert.Contains(t, o.HTML, `href="https://github.com/alice"`)

	// 博主通知在回复场景下会展示父作者昵称，须转义
	oReply, err := notify.Render(notify.KindOwnerNewComment, sampleData(true))
	require.NoError(t, err)
	assert.NotContains(t, oReply.HTML, "<script>")
	assert.Contains(t, oReply.HTML, "&lt;script&gt;")

	_, err = notify.Render("bogus", sampleData(false))
	assert.Error(t, err)
}

func TestRender_HTMLHasNoTrailingWhitespace(t *testing.T) {
	for _, tc := range []struct {
		kind  string
		reply bool
	}{
		{kind: notify.KindOwnerNewComment, reply: false},
		{kind: notify.KindOwnerNewComment, reply: true},
		{kind: notify.KindReply, reply: true},
	} {
		rendered, err := notify.Render(tc.kind, sampleData(tc.reply))
		require.NoError(t, err)
		for _, line := range strings.Split(rendered.HTML, "\n") {
			assert.Equal(t, strings.TrimRight(line, " \t"), line)
		}
	}
}

func TestHelpers(t *testing.T) {
	assert.Equal(t, "Alice", notify.Nickname(&store.User{Login: "alice", Name: "Alice"}))
	assert.Equal(t, "alice", notify.Nickname(&store.User{Login: "alice"}))

	assert.Equal(t, "a b c", notify.Quote("a\n\nb\t c  "))
	long := strings.Repeat("字", 250)
	q := notify.Quote(long)
	assert.Equal(t, 201, len([]rune(q)))
	assert.True(t, strings.HasSuffix(q, "…"))
	assert.Equal(t, strings.Repeat("字", 200), notify.Quote(strings.Repeat("字", 200)))

	ts := time.Date(2026, 8, 21, 2, 30, 0, 0, time.UTC)
	assert.Equal(t, "2026-08-21 10:30 (UTC+8)", notify.FormatTime(ts))
}
