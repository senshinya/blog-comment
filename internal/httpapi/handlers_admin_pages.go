package httpapi

import (
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/httpapi/adminui"
)

const adminCSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' https://avatars.githubusercontent.com; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

type adminPageData struct {
	CSSPath     string
	JSPath      string
	APIPath     string
	ModulePath  string
	Page        string
	Title       string
	Eyebrow     string
	Description string
	SiteOrigin  string
	ViewerName  string
	ViewerLogin string
	AvatarURL   string
	Initial     string
}

func registerAdminPages(r *gin.Engine, d Deps) {
	r.GET("/admin/login", d.GitHub.AdminLogin)
	r.GET("/admin/access-denied", adminAccessDenied(d))
	for _, page := range []struct {
		path, name, title, eyebrow, description string
	}{
		{"/admin", "overview", "概览", "今日工作台", "先看异常，再处理需要站长介入的事项。"},
		{"/admin/comments", "comments", "评论", "内容管理", "管理评论与原始 Markdown，切换查看已生成的各语言版本。"},
		{"/admin/users", "users", "用户", "身份与权限", "按 login、GitHub ID 或完整邮箱定位用户。"},
		{"/admin/outbox", "mail", "邮件", "投递队列", "查看完整收件邮箱与安全投递状态。"},
		{"/admin/jobs", "jobs", "维护任务", "后台作业", "预演导入、执行正式任务并观察持久化进度。"},
		{"/admin/system", "system", "系统", "运行环境", "检查公开配置、外部连通性与最近管理操作。"},
	} {
		r.GET(page.path, adminPage(d, page.name, page.title, page.eyebrow, page.description))
	}
}

func registerAdminAssets(r *gin.Engine) {
	r.GET("/admin/assets/:name", adminAsset)
}

func adminPage(d Deps, page, title, eyebrow, description string) gin.HandlerFunc {
	return func(c *gin.Context) {
		viewer := auth.ViewerFrom(c)
		if !viewer.LoggedIn() {
			renderAdminHTML(c, http.StatusOK, "login.html", newAdminPageData(d))
			return
		}
		if !viewer.IsOwner {
			renderAdminHTML(c, http.StatusForbidden, "access_denied.html", newAdminPageData(d))
			return
		}
		data := newAdminPageData(d)
		data.Page = page
		data.Title = title
		data.Eyebrow = eyebrow
		data.Description = description
		data.ModulePath = adminui.AssetPath(page + ".js")
		data.ViewerLogin = viewer.User.Login
		data.ViewerName = strings.TrimSpace(viewer.User.Name)
		if data.ViewerName == "" {
			data.ViewerName = viewer.User.Login
		}
		data.AvatarURL = adminui.SafeAvatarURL(viewer.User.AvatarURL)
		data.Initial = initial(viewer.User.Login)
		renderAdminHTML(c, http.StatusOK, page+".html", data)
	}
}

func adminAccessDenied(d Deps) gin.HandlerFunc {
	return func(c *gin.Context) {
		renderAdminHTML(c, http.StatusForbidden, "access_denied.html", newAdminPageData(d))
	}
}

func adminAsset(c *gin.Context) {
	path := "/admin/assets/" + c.Param("name")
	body, contentType, ok := adminui.Asset(path)
	if !ok {
		c.Status(http.StatusNotFound)
		return
	}
	c.Header("Cache-Control", "public, max-age=31536000, immutable")
	c.Data(http.StatusOK, contentType, body)
}

func renderAdminHTML(c *gin.Context, status int, name string, data adminPageData) {
	c.Header("Cache-Control", "no-store")
	c.Header("Content-Security-Policy", adminCSP)
	c.Header("Content-Type", "text/html; charset=utf-8")
	c.Header("Referrer-Policy", "no-referrer")
	c.Status(status)
	if err := adminui.Execute(c.Writer, name, data); err != nil {
		_ = c.Error(err)
	}
}

func newAdminPageData(d Deps) adminPageData {
	return adminPageData{
		CSSPath:    adminui.AssetPath("admin.css"),
		JSPath:     adminui.AssetPath("common.js"),
		APIPath:    adminui.AssetPath("api.js"),
		SiteOrigin: d.Cfg.SiteOrigin,
	}
}

func initial(value string) string {
	r, _ := utf8.DecodeRuneInString(strings.TrimSpace(value))
	if r == utf8.RuneError || r == 0 {
		return "?"
	}
	return string(unicode.ToUpper(r))
}
