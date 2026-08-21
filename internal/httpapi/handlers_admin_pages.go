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
	SiteOrigin  string
	ViewerName  string
	ViewerLogin string
	AvatarURL   string
	Initial     string
}

func registerAdminPages(r *gin.Engine, d Deps) {
	r.GET("/admin/login", d.GitHub.AdminLogin)
	r.GET("/admin/access-denied", adminAccessDenied(d))
	r.GET("/admin", adminPage(d))
}

func registerAdminAssets(r *gin.Engine) {
	r.GET("/admin/assets/:name", adminAsset)
}

func adminPage(d Deps) gin.HandlerFunc {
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
		data.ViewerLogin = viewer.User.Login
		data.ViewerName = strings.TrimSpace(viewer.User.Name)
		if data.ViewerName == "" {
			data.ViewerName = viewer.User.Login
		}
		data.AvatarURL = adminui.SafeAvatarURL(viewer.User.AvatarURL)
		data.Initial = initial(viewer.User.Login)
		renderAdminHTML(c, http.StatusOK, "shell.html", data)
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
