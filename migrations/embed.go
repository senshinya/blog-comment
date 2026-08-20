// Package migrations 把 SQL migration 文件 embed 进二进制。
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
