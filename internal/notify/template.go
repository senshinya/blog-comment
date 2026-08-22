package notify

import (
	"bytes"
	"embed"
	"fmt"
	htmltpl "html/template"
	"strings"
	texttpl "text/template"
	"time"
	_ "time/tzdata" // distroless 镜像没有 zoneinfo，内嵌时区数据
	"unicode"

	"github.com/senshinya/blog-comment/internal/store"
)

//go:embed templates/*.txt templates/*.html
var templateFS embed.FS

var (
	textTemplates = texttpl.Must(texttpl.ParseFS(templateFS, "templates/*.txt"))
	htmlTemplates = htmltpl.Must(htmltpl.ParseFS(templateFS, "templates/*.html"))
	shanghai      = mustLoadLocation("Asia/Shanghai")
)

func mustLoadLocation(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.FixedZone("UTC+8", 8*3600)
	}
	return loc
}

// EmailData 是两种邮件共用的模板数据；BodyHTML 已经过本服务的消毒管线，按原样嵌入。
type EmailData struct {
	AuthorName       string
	AuthorURL        string
	ParentAuthorName string
	Title            string
	Time             string
	BodyMD           string
	BodyHTML         htmltpl.HTML
	ParentQuote      string
	Link             string
	UnsubscribeURL   string
	IsReply          bool
}

type Rendered struct {
	Subject string
	Text    string
	HTML    string
}

// Subject 按设计文档 §8.4 生成主题。
func Subject(kind string, d EmailData) string {
	switch kind {
	case KindOwnerNewComment:
		if d.IsReply {
			return fmt.Sprintf("[博客评论] %s 回复了 %s 在《%s》下的评论", d.AuthorName, d.ParentAuthorName, d.Title)
		}
		return fmt.Sprintf("[博客评论] %s 评论了《%s》", d.AuthorName, d.Title)
	case KindReply:
		return fmt.Sprintf("%s 回复了你在《%s》的评论", d.AuthorName, d.Title)
	case KindPageSubscription:
		if d.IsReply {
			return fmt.Sprintf("%s 在《%s》发表了新回复", d.AuthorName, d.Title)
		}
		return fmt.Sprintf("%s 在《%s》发表了新评论", d.AuthorName, d.Title)
	}
	return ""
}

// Render 渲染主题、纯文本与 HTML 三份内容；kind 未知返回错误。
func Render(kind string, d EmailData) (Rendered, error) {
	if kind != KindOwnerNewComment && kind != KindReply && kind != KindPageSubscription {
		return Rendered{}, fmt.Errorf("未知邮件类型 %q", kind)
	}
	var text, html bytes.Buffer
	if err := textTemplates.ExecuteTemplate(&text, kind+".txt", d); err != nil {
		return Rendered{}, fmt.Errorf("渲染文本模板: %w", err)
	}
	if err := htmlTemplates.ExecuteTemplate(&html, kind+".html", d); err != nil {
		return Rendered{}, fmt.Errorf("渲染 HTML 模板: %w", err)
	}
	return Rendered{Subject: Subject(kind, d), Text: text.String(), HTML: html.String()}, nil
}

// Nickname 显示名：name 非空用 name，否则 login。
func Nickname(u *store.User) string {
	if u.Name != "" {
		return u.Name
	}
	return u.Login
}

const quoteRunes = 200

// Quote 把 Markdown 原文折叠成单行并截到 200 个字符，截断时追加省略号。
func Quote(md string) string {
	s := strings.Join(strings.FieldsFunc(md, unicode.IsSpace), " ")
	r := []rune(s)
	if len(r) <= quoteRunes {
		return s
	}
	return string(r[:quoteRunes]) + "…"
}

// FormatTime 用东八区展示时间。
func FormatTime(t time.Time) string {
	return t.In(shanghai).Format("2006-01-02 15:04") + " (UTC+8)"
}
