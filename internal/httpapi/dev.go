package httpapi

import (
	"embed"
	"net/http"

	"github.com/gin-gonic/gin"
)

//go:embed dev/index.html dev/app.js
var devFS embed.FS

const devCSP = "default-src 'self'; style-src 'self' 'unsafe-inline'"

// registerDev 挂载开发用手工验收页，只在 ENV=development 时被调用。
func registerDev(r *gin.Engine) {
	serve := func(name, contentType string) gin.HandlerFunc {
		return func(c *gin.Context) {
			b, err := devFS.ReadFile(name)
			if err != nil {
				c.Status(http.StatusNotFound)
				return
			}
			c.Header("Content-Security-Policy", devCSP)
			c.Data(http.StatusOK, contentType, b)
		}
	}
	r.GET("/dev", serve("dev/index.html", "text/html; charset=utf-8"))
	r.GET("/dev/app.js", serve("dev/app.js", "text/javascript; charset=utf-8"))
}
