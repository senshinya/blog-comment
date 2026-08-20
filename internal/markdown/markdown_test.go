package markdown

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func render(t *testing.T, src string) string {
	t.Helper()
	out, err := Render(src)
	require.NoError(t, err)
	return out
}

func TestRender_BasicInline(t *testing.T) {
	out := render(t, "**粗** *斜* `code` ~~删~~")
	assert.Contains(t, out, "<strong>粗</strong>")
	assert.Contains(t, out, "<em>斜</em>")
	assert.Contains(t, out, "<code>code</code>")
	assert.Contains(t, out, "<del>删</del>")
}

func TestRender_LinkGetsRelAndTarget(t *testing.T) {
	out := render(t, "[站](https://example.com/a?b=1)")
	assert.Contains(t, out, `href="https://example.com/a?b=1"`)
	assert.Contains(t, out, `rel="nofollow noopener ugc"`)
	assert.Contains(t, out, `target="_blank"`)
}

func TestRender_AutolinkAndMailto(t *testing.T) {
	out := render(t, "见 https://example.com 或 mailto:a@b.com")
	assert.Contains(t, out, `href="https://example.com"`)
	assert.Contains(t, out, `rel="nofollow noopener ugc"`)
}

func TestRender_DangerousSchemeDropped(t *testing.T) {
	out := render(t, "[x](javascript:alert(1))")
	assert.NotContains(t, out, "javascript:")
}

func TestRender_RawHTMLAndScriptStripped(t *testing.T) {
	out := render(t, "hi <script>alert(1)</script> <b onclick=\"x()\">b</b>")
	assert.NotContains(t, out, "<script")
	assert.NotContains(t, out, "onclick")
	assert.Contains(t, out, "hi")
}

func TestRender_ImageStripped(t *testing.T) {
	out := render(t, "![alt](https://example.com/x.png)")
	assert.NotContains(t, out, "<img")
}

func TestRender_CodeBlockKeepsLanguageClass(t *testing.T) {
	out := render(t, "```go\nfmt.Println(1)\n```")
	assert.Contains(t, out, `<pre><code class="language-go">`)
	assert.Contains(t, out, "fmt.Println(1)")
}

func TestRender_SoftBreakBecomesBr(t *testing.T) {
	out := render(t, "第一行\n第二行")
	assert.Contains(t, out, "<br>")
}

func TestRender_BlockElements(t *testing.T) {
	out := render(t, "## 标题\n\n> 引用\n\n- a\n- b\n\n1. x\n\n---\n\n| h | i |\n|---|:-:|\n| 1 | 2 |\n\n- [x] done")
	for _, want := range []string{"<h2>", "<blockquote>", "<ul>", "<ol>", "<li>", "<hr>", "<table>", "<th", "<td", `type="checkbox"`, "disabled"} {
		assert.Contains(t, out, want)
	}
	assert.NotContains(t, out, "style=")
	assert.Contains(t, out, `align="center"`)
}

func TestRender_StripsIdAndUnknownClass(t *testing.T) {
	out := render(t, "text {#myid .myclass}")
	assert.NotContains(t, out, `id="`)
	assert.NotContains(t, out, `class="myclass"`)
}
