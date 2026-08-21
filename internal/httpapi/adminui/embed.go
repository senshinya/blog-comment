// Package adminui owns the embedded, dependency-free admin shell.
package adminui

import (
	"crypto/sha256"
	"embed"
	"fmt"
	"html/template"
	"io"
	"net/url"
	"path/filepath"
)

//go:embed templates/*.html assets/*
var files embed.FS

type embeddedAsset struct {
	body        []byte
	contentType string
}

var (
	templates = template.Must(template.ParseFS(files, "templates/*.html"))
	assets    map[string]embeddedAsset
	paths     map[string]string
)

func init() {
	assets = make(map[string]embeddedAsset, 9)
	paths = make(map[string]string, 9)
	for _, item := range []struct {
		name, contentType string
	}{
		{name: "admin.css", contentType: "text/css; charset=utf-8"},
		{name: "common.js", contentType: "text/javascript; charset=utf-8"},
		{name: "api.js", contentType: "text/javascript; charset=utf-8"},
		{name: "overview.js", contentType: "text/javascript; charset=utf-8"},
		{name: "comments.js", contentType: "text/javascript; charset=utf-8"},
		{name: "users.js", contentType: "text/javascript; charset=utf-8"},
		{name: "mail.js", contentType: "text/javascript; charset=utf-8"},
		{name: "jobs.js", contentType: "text/javascript; charset=utf-8"},
		{name: "system.js", contentType: "text/javascript; charset=utf-8"},
	} {
		body, err := files.ReadFile("assets/" + item.name)
		if err != nil {
			panic(err)
		}
		sum := sha256.Sum256(body)
		ext := filepath.Ext(item.name)
		base := item.name[:len(item.name)-len(ext)]
		path := fmt.Sprintf("/admin/assets/%s.%x%s", base, sum[:6], ext)
		paths[item.name] = path
		assets[path] = embeddedAsset{body: body, contentType: item.contentType}
	}
}

// Execute renders a named admin template using html/template escaping.
func Execute(w io.Writer, name string, data any) error {
	return templates.ExecuteTemplate(w, name, data)
}

// AssetPath returns the content-addressed public path for an embedded asset.
func AssetPath(name string) string { return paths[name] }

// Asset resolves only a complete content-addressed public path.
func Asset(path string) ([]byte, string, bool) {
	a, ok := assets[path]
	return a.body, a.contentType, ok
}

// SafeAvatarURL accepts only GitHub's dedicated HTTPS avatar host without userinfo.
func SafeAvatarURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != "avatars.githubusercontent.com" || u.User != nil {
		return ""
	}
	return u.String()
}
