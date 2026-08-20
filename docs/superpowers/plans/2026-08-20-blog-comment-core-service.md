# blog-comment 核心服务实施计划（Plan 1 / 3）

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 跑起一个可部署的 Go 评论服务：GitHub OAuth 登录与 90 天滑动会话、无限层级评论（顶层分页 + 整棵子树）、页面级与评论级 reaction、博主删评与封禁、健康检查、Docker 镜像与 GitHub Actions CI。邮件通知在 Plan 2，giscus 导入与 `rerender` 在 Plan 3。

**Architecture:** 单二进制 Gin 服务；`internal/store` 用 pgx 手写 SQL，goose 管理 embed 的 migration；`internal/comment` 承载全部领域规则与权限判断，HTTP 层只做编解码、中间件与错误映射。评论创建在事务内调用 `comment.Notifier` 接口，本计划提供 `NopNotifier`，Plan 2 用真实实现替换。

**Tech Stack:** Go 1.26（go.mod 声明 `go 1.24`）、gin、pgx/v5、goose/v3、goldmark、bluemonday、golang.org/x/oauth2、testify、PostgreSQL ≥ 14

**Spec:** `docs/superpowers/specs/2026-08-20-blog-comment-backend-design.md`

## Global Constraints

- Module path：`github.com/senshinya/blog-comment`。go.mod `go 1.24`（spec 下限 ≥ 1.22；本机 go1.26.1）。
- PostgreSQL ≥ 14；全部 SQL 参数化；时间列一律 `timestamptz`；主键 `bigint GENERATED ALWAYS AS IDENTITY`。
- 错误码只有：`unauthorized` `forbidden` `banned` `not_found` `validation` `rate_limited` `internal`。
- 表情集合只有：`+1` `-1` `laugh` `hooray` `confused` `heart` `rocket` `eyes`。
- 上限：`body_md` trim 后 1–10,000 字符；`title` ≤ 200；`key` ≤ 512；`reason` ≤ 500；请求体 ≤ 64 KB；counts ≤ 50 个 key；thread `limit` 1–100，默认 50；`depth` ≤ 50。
- 会话：cookie `bc_session`，host-only、`Path=/`、`HttpOnly`、`Secure`（受 `COOKIE_SECURE`）、`SameSite=Lax`、90 天，距上次续期超过 1 天才续。
- 限速：`/auth/github/login` 每 IP 10 次/分钟；发评论每用户 15 秒 1 条且每小时 20 条；reaction 每用户 60 次/分钟。
- CSRF：非 GET 的 `/api/*` 与 `POST /auth/logout` 必须 `Origin == SITE_ORIGIN`；带 body 的必须 `Content-Type: application/json`。
- 邮箱只在 `GET /api/me` 返回本人的，其他任何接口不出现。
- 博主 = `user.github_id == OWNER_GITHUB_ID`，不落库。
- 提交信息用 Conventional Commits 前缀 + 中文描述。每个任务：先写失败测试 → 跑确认失败 → 最小实现 → 跑通过 → 提交。
- 集成测试读 `TEST_DATABASE_URL`，未设置则 `t.Skip`。多个包共用一个测试库并各自 TRUNCATE，所以**必须 `go test -p 1 ./...` 串行跑包**（Makefile 与 CI 都这样写）。
- 本机没有 Docker。本地 PostgreSQL 用 Homebrew（Task 3 步骤 0）；`docker build` 只在 CI 验证。

---

## 文件结构

| 路径 | 职责 |
|---|---|
| `cmd/blog-comment/main.go` | 入口、子命令分发、`version` 变量 |
| `cmd/blog-comment/serve.go` | `serve` 子命令：装配依赖、启动 HTTP、会话清理、优雅退出 |
| `cmd/blog-comment/migrate.go` | `migrate` 子命令 |
| `migrations/embed.go` | `//go:embed *.sql` 导出 `FS` |
| `migrations/00001_init.sql` | 六张表 |
| `internal/config/config.go` | 环境变量 → `Config`，整体校验 |
| `internal/apperr/apperr.go` | 领域错误类型 |
| `internal/ratelimit/ratelimit.go` | 进程内令牌桶 |
| `internal/markdown/markdown.go` | goldmark + bluemonday |
| `internal/store/store.go` | 连接池、`DB` 接口、`Tx` |
| `internal/store/migrate.go` | goose Provider |
| `internal/store/users.go` `sessions.go` `pages.go` `comments.go` `reactions.go` | 各领域 SQL |
| `internal/store/storetest/storetest.go` | 测试用：连接、迁移、TRUNCATE |
| `internal/auth/viewer.go` | `Viewer` 与 gin context 存取 |
| `internal/auth/session.go` | token 生成/哈希、cookie、会话中间件、登出 |
| `internal/auth/state.go` | OAuth state 签名 |
| `internal/auth/github.go` | GitHub OAuth login/callback |
| `internal/comment/key.go` | page key 规范化、表情校验 |
| `internal/comment/view.go` | JSON 视图类型 |
| `internal/comment/tree.go` | 拼树、裁剪、拍平 |
| `internal/comment/service.go` | `Service`：创建/编辑/删除/线程/计数/reaction/封禁 |
| `internal/httpapi/errors.go` | 错误 → HTTP |
| `internal/httpapi/middleware.go` | RequestID、Logger、SecurityHeaders、CORS、CheckOrigin、Require* |
| `internal/httpapi/server.go` | `NewRouter`、`/healthz`、路由表 |
| `internal/httpapi/handlers_me.go` `handlers_comments.go` `handlers_reactions.go` `handlers_admin.go` | handler |
| `internal/httpapi/dev.go` + `dev/index.html` | 开发用手工验收页 |
| `Dockerfile` `docker-compose.yml` `Makefile` `.golangci.yml` `.github/workflows/ci.yml` `.github/workflows/docker.yml` `README.md` | 构建、本地环境、CI |

---

### Task 1: 项目骨架与子命令分发

**Files:**
- Create: `go.mod`, `.gitignore`, `Makefile`, `.golangci.yml`, `docker-compose.yml`
- Create: `cmd/blog-comment/main.go`, `cmd/blog-comment/serve.go`, `cmd/blog-comment/migrate.go`
- Test: `cmd/blog-comment/main_test.go`

**Interfaces:**
- Produces: `run(ctx context.Context, args []string, stdout io.Writer) error`；`runServe` / `runMigrate` 同签名（本任务先返回「未实现」，Task 21 填充）；包级 `var version = "dev"`。

- [ ] **Step 1: 初始化 module 与依赖**

```bash
cd /Users/shinya/Downloads/blog-comment
go mod init github.com/senshinya/blog-comment
go get github.com/stretchr/testify@latest
```

然后把 go.mod 第二行 `go 1.26.1` 这类改为 `go 1.24`（保留 `toolchain` 行如果有）。后续 `go get` 若因依赖要求自动抬高了 `go` 指令，接受即可，不要手动改回。

- [ ] **Step 2: 写失败测试**

`cmd/blog-comment/main_test.go`：

```go
package main

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRun_NoArgsPrintsUsageAndFails(t *testing.T) {
	var out bytes.Buffer
	err := run(context.Background(), nil, &out)
	require.Error(t, err)
	assert.Contains(t, out.String(), "serve")
	assert.Contains(t, out.String(), "migrate")
}

func TestRun_UnknownCommand(t *testing.T) {
	var out bytes.Buffer
	err := run(context.Background(), []string{"bogus"}, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bogus")
}

func TestRun_Version(t *testing.T) {
	var out bytes.Buffer
	require.NoError(t, run(context.Background(), []string{"version"}, &out))
	assert.Equal(t, "dev\n", out.String())
}

func TestRun_Help(t *testing.T) {
	var out bytes.Buffer
	require.NoError(t, run(context.Background(), []string{"help"}, &out))
	assert.Contains(t, out.String(), "用法")
}
```

- [ ] **Step 3: 跑测试确认失败**

Run: `go test ./cmd/...`
Expected: 编译错误 `undefined: run`

- [ ] **Step 4: 实现**

`cmd/blog-comment/main.go`：

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

// version 由构建时 -ldflags "-X main.version=..." 注入。
var version = "dev"

type command struct {
	name string
	desc string
	run  func(ctx context.Context, args []string, stdout io.Writer) error
}

func commands() []command {
	return []command{
		{"serve", "启动 HTTP 服务", runServe},
		{"migrate", "执行数据库 migration 后退出", runMigrate},
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		usage(stdout)
		return errors.New("缺少子命令")
	}
	switch args[0] {
	case "help", "-h", "--help":
		usage(stdout)
		return nil
	case "version":
		fmt.Fprintln(stdout, version)
		return nil
	}
	for _, c := range commands() {
		if c.name == args[0] {
			return c.run(ctx, args[1:], stdout)
		}
	}
	usage(stdout)
	return fmt.Errorf("未知子命令 %q", args[0])
}

func usage(w io.Writer) {
	fmt.Fprintln(w, "用法: blog-comment <子命令>")
	for _, c := range commands() {
		fmt.Fprintf(w, "  %-14s %s\n", c.name, c.desc)
	}
	fmt.Fprintf(w, "  %-14s %s\n", "version", "打印版本")
}
```

`cmd/blog-comment/serve.go`：

```go
package main

import (
	"context"
	"errors"
	"io"
)

func runServe(ctx context.Context, args []string, stdout io.Writer) error {
	return errors.New("serve 尚未实现")
}
```

`cmd/blog-comment/migrate.go`：

```go
package main

import (
	"context"
	"errors"
	"io"
)

func runMigrate(ctx context.Context, args []string, stdout io.Writer) error {
	return errors.New("migrate 尚未实现")
}
```

- [ ] **Step 5: 跑测试确认通过**

Run: `go test ./cmd/...`
Expected: PASS

- [ ] **Step 6: 辅助文件**

`.gitignore`：

```
/bin/
/dist/
.env
*.test
coverage.out
```

`Makefile`：

```makefile
.PHONY: build test lint run

build:
	go build -ldflags "-X main.version=$$(git describe --tags --always --dirty)" -o bin/blog-comment ./cmd/blog-comment

# -p 1：多个包共用一个测试库并各自 TRUNCATE，必须串行
test:
	go test -race -p 1 ./...

lint:
	go vet ./...
	golangci-lint run

run:
	go run ./cmd/blog-comment serve
```

`.golangci.yml`：

```yaml
version: "2"
linters:
  default: standard
  enable:
    - misspell
    - bodyclose
```

`docker-compose.yml`（本地依赖；服务自身的 compose 条目在 Task 22 加）：

```yaml
services:
  postgres:
    image: postgres:16-alpine
    environment:
      POSTGRES_USER: blog
      POSTGRES_PASSWORD: blog
      POSTGRES_DB: blog_comment
    ports:
      - "5432:5432"
    volumes:
      - pgdata:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U blog"]
      interval: 5s
      timeout: 5s
      retries: 10

  mailpit:
    image: axllent/mailpit
    ports:
      - "1025:1025"
      - "8025:8025"

volumes:
  pgdata:
```

- [ ] **Step 7: 提交**

```bash
git add -A
git commit -m "chore: 项目骨架与子命令分发"
```

---

### Task 2: 配置加载与校验

**Files:**
- Create: `internal/config/config.go`
- Test: `internal/config/config_test.go`

**Interfaces:**
- Produces:
  ```go
  type SMTP struct { Host string; Port int; Username, Password, From string }
  type Config struct {
      DatabaseURL string; SessionSecret []byte
      GitHubClientID, GitHubClientSecret, GitHubBaseURL, GitHubAPIBaseURL string
      SiteOrigin, PublicURL string
      OwnerGitHubID int64; OwnerEmail string
      SMTP SMTP
      CookieSecure bool; Env, ListenAddr string; AutoMigrate bool
      LogLevel slog.Level; TrustedProxies []string
  }
  func (c *Config) Development() bool
  type Lookup func(key string) (string, bool)
  func Load(lookup Lookup) (*Config, error)
  func FromEnv() (*Config, error)
  ```

- [ ] **Step 1: 写失败测试**

`internal/config/config_test.go`：

```go
package config

import (
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func validEnv() map[string]string {
	return map[string]string{
		"DATABASE_URL":         "postgres://u:p@localhost:5432/db",
		"SESSION_SECRET":       "0123456789abcdef0123456789abcdef",
		"GITHUB_CLIENT_ID":     "id",
		"GITHUB_CLIENT_SECRET": "secret",
		"SITE_ORIGIN":          "https://blog.example.com",
		"PUBLIC_URL":           "https://comment.example.com/",
		"OWNER_GITHUB_ID":      "12345",
		"SMTP_HOST":            "smtp.example.com",
		"SMTP_PORT":            "587",
		"SMTP_USERNAME":        "user",
		"SMTP_PASSWORD":        "pass",
		"SMTP_FROM":            "Blog <noreply@example.com>",
	}
}

func lookupFrom(m map[string]string) Lookup {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestLoad_ValidWithDefaults(t *testing.T) {
	cfg, err := Load(lookupFrom(validEnv()))
	require.NoError(t, err)
	assert.Equal(t, "https://github.com", cfg.GitHubBaseURL)
	assert.Equal(t, "https://api.github.com", cfg.GitHubAPIBaseURL)
	assert.Equal(t, "https://comment.example.com", cfg.PublicURL, "末尾斜杠应被去掉")
	assert.Equal(t, int64(12345), cfg.OwnerGitHubID)
	assert.Equal(t, 587, cfg.SMTP.Port)
	assert.True(t, cfg.CookieSecure)
	assert.Equal(t, "production", cfg.Env)
	assert.False(t, cfg.Development())
	assert.Equal(t, ":8080", cfg.ListenAddr)
	assert.True(t, cfg.AutoMigrate)
	assert.Equal(t, slog.LevelInfo, cfg.LogLevel)
	assert.Equal(t, []string{"127.0.0.1/32", "::1/128", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"}, cfg.TrustedProxies)
	assert.Empty(t, cfg.OwnerEmail)
}

func TestLoad_Overrides(t *testing.T) {
	env := validEnv()
	env["COOKIE_SECURE"] = "false"
	env["ENV"] = "development"
	env["LOG_LEVEL"] = "debug"
	env["TRUSTED_PROXIES"] = "10.1.0.0/16, 192.168.1.1/32"
	env["OWNER_EMAIL"] = "me@example.com"
	cfg, err := Load(lookupFrom(env))
	require.NoError(t, err)
	assert.False(t, cfg.CookieSecure)
	assert.True(t, cfg.Development())
	assert.Equal(t, slog.LevelDebug, cfg.LogLevel)
	assert.Equal(t, []string{"10.1.0.0/16", "192.168.1.1/32"}, cfg.TrustedProxies)
	assert.Equal(t, "me@example.com", cfg.OwnerEmail)
}

func TestLoad_ReportsAllProblems(t *testing.T) {
	env := validEnv()
	delete(env, "DATABASE_URL")
	delete(env, "SMTP_HOST")
	env["SESSION_SECRET"] = "short"
	env["ENV"] = "staging"
	env["SITE_ORIGIN"] = "https://blog.example.com/path"
	env["OWNER_GITHUB_ID"] = "abc"
	_, err := Load(lookupFrom(env))
	require.Error(t, err)
	msg := err.Error()
	for _, want := range []string{"DATABASE_URL", "SMTP_HOST", "SESSION_SECRET", "ENV", "SITE_ORIGIN", "OWNER_GITHUB_ID"} {
		assert.Contains(t, msg, want)
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/config/`
Expected: 编译错误 `undefined: Load`

- [ ] **Step 3: 实现**

`internal/config/config.go`：

```go
// Package config 从环境变量加载服务配置并一次性校验。
package config

import (
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
)

type SMTP struct {
	Host     string
	Port     int
	Username string
	Password string
	From     string
}

type Config struct {
	DatabaseURL        string
	SessionSecret      []byte
	GitHubClientID     string
	GitHubClientSecret string
	GitHubBaseURL      string
	GitHubAPIBaseURL   string
	SiteOrigin         string
	PublicURL          string
	OwnerGitHubID      int64
	OwnerEmail         string
	SMTP               SMTP
	CookieSecure       bool
	Env                string
	ListenAddr         string
	AutoMigrate        bool
	LogLevel           slog.Level
	TrustedProxies     []string
}

func (c *Config) Development() bool { return c.Env == "development" }

// Lookup 抽象 os.LookupEnv，便于测试。
type Lookup func(key string) (string, bool)

func FromEnv() (*Config, error) { return Load(os.LookupEnv) }

var defaultTrustedProxies = []string{"127.0.0.1/32", "::1/128", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"}

// Load 读取全部配置；任何问题都收集起来一次性返回。
func Load(lookup Lookup) (*Config, error) {
	var problems []string
	problem := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }

	get := func(key string) string {
		v, _ := lookup(key)
		return strings.TrimSpace(v)
	}
	require := func(key string) string {
		v := get(key)
		if v == "" {
			problem("%s 未设置", key)
		}
		return v
	}
	optional := func(key, def string) string {
		if v := get(key); v != "" {
			return v
		}
		return def
	}
	parseBool := func(key string, def bool) bool {
		v := get(key)
		if v == "" {
			return def
		}
		b, err := strconv.ParseBool(v)
		if err != nil {
			problem("%s 必须是 true/false", key)
			return def
		}
		return b
	}
	requireInt := func(key string) int {
		v := require(key)
		if v == "" {
			return 0
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			problem("%s 必须是整数", key)
		}
		return n
	}
	requireOrigin := func(key string) string {
		v := require(key)
		if v == "" {
			return ""
		}
		u, err := url.Parse(v)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			problem("%s 必须是 http(s)://host 形式", key)
			return ""
		}
		if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
			problem("%s 不能带路径、query 或 fragment", key)
			return ""
		}
		return u.Scheme + "://" + u.Host
	}

	cfg := &Config{}
	cfg.DatabaseURL = require("DATABASE_URL")

	secret := require("SESSION_SECRET")
	if secret != "" && len(secret) < 32 {
		problem("SESSION_SECRET 至少 32 字节")
	}
	cfg.SessionSecret = []byte(secret)

	cfg.GitHubClientID = require("GITHUB_CLIENT_ID")
	cfg.GitHubClientSecret = require("GITHUB_CLIENT_SECRET")
	cfg.GitHubBaseURL = strings.TrimRight(optional("GITHUB_BASE_URL", "https://github.com"), "/")
	cfg.GitHubAPIBaseURL = strings.TrimRight(optional("GITHUB_API_BASE_URL", "https://api.github.com"), "/")

	cfg.SiteOrigin = requireOrigin("SITE_ORIGIN")
	cfg.PublicURL = requireOrigin("PUBLIC_URL")

	if v := require("OWNER_GITHUB_ID"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			problem("OWNER_GITHUB_ID 必须是正整数")
		}
		cfg.OwnerGitHubID = id
	}
	cfg.OwnerEmail = get("OWNER_EMAIL")

	cfg.SMTP.Host = require("SMTP_HOST")
	cfg.SMTP.Port = requireInt("SMTP_PORT")
	cfg.SMTP.Username = require("SMTP_USERNAME")
	cfg.SMTP.Password = require("SMTP_PASSWORD")
	cfg.SMTP.From = require("SMTP_FROM")

	cfg.CookieSecure = parseBool("COOKIE_SECURE", true)
	cfg.Env = optional("ENV", "production")
	if cfg.Env != "production" && cfg.Env != "development" {
		problem("ENV 只能是 production 或 development")
	}
	cfg.ListenAddr = optional("LISTEN_ADDR", ":8080")
	cfg.AutoMigrate = parseBool("AUTO_MIGRATE", true)

	switch strings.ToLower(optional("LOG_LEVEL", "info")) {
	case "debug":
		cfg.LogLevel = slog.LevelDebug
	case "info":
		cfg.LogLevel = slog.LevelInfo
	case "warn":
		cfg.LogLevel = slog.LevelWarn
	case "error":
		cfg.LogLevel = slog.LevelError
	default:
		problem("LOG_LEVEL 只能是 debug/info/warn/error")
	}

	if v := get("TRUSTED_PROXIES"); v != "" {
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				cfg.TrustedProxies = append(cfg.TrustedProxies, p)
			}
		}
	} else {
		cfg.TrustedProxies = append([]string(nil), defaultTrustedProxies...)
	}

	if len(problems) > 0 {
		return nil, fmt.Errorf("配置错误：\n  - %s", strings.Join(problems, "\n  - "))
	}
	return cfg, nil
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/config/`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add internal/config
git commit -m "feat(config): 环境变量加载与整体校验"
```

---

### Task 3: migration 与 store 基座

**Files:**
- Create: `migrations/embed.go`, `migrations/00001_init.sql`
- Create: `internal/store/store.go`, `internal/store/migrate.go`, `internal/store/storetest/storetest.go`
- Test: `internal/store/migrate_test.go`

**Interfaces:**
- Produces:
  ```go
  // store
  type DB interface { Exec(...); Query(...); QueryRow(...) }   // *pgxpool.Pool 与 pgx.Tx 都满足
  type Store struct{ /* pool, db */ }
  func New(ctx context.Context, databaseURL string) (*Store, error)
  func (s *Store) Close()
  func (s *Store) Ping(ctx context.Context) error
  func (s *Store) Migrate(ctx context.Context) error
  func (s *Store) Tx(ctx context.Context, fn func(tx *Store) error) error
  // storetest
  func Open(t *testing.T) *store.Store   // 未设 TEST_DATABASE_URL 则 Skip；迁移一次；每次 TRUNCATE
  ```

- [ ] **Step 0: 准备本地 PostgreSQL（只做一次）**

本机没有 Docker。用 Homebrew：

```bash
brew install postgresql@17
brew services start postgresql@17
/opt/homebrew/opt/postgresql@17/bin/createdb blog_comment_test
/opt/homebrew/opt/postgresql@17/bin/createdb blog_comment
```

Homebrew 的 PG 默认本地 trust 认证，超级用户是当前 macOS 用户名。之后所有测试命令前导出：

```bash
export TEST_DATABASE_URL="postgres://$USER@localhost:5432/blog_comment_test?sslmode=disable"
```

验证：`go run github.com/jackc/pgx/v5/...` 不需要；直接在 Step 4 跑测试即可。若机器上已有 Docker，则 `docker compose up -d postgres` 并用 `postgres://blog:blog@localhost:5432/blog_comment?sslmode=disable`。

- [ ] **Step 1: 添加依赖**

```bash
go get github.com/jackc/pgx/v5@latest github.com/pressly/goose/v3@latest
```

- [ ] **Step 2: 写 migration**

`migrations/embed.go`：

```go
// Package migrations 把 SQL migration 文件 embed 进二进制。
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
```

`migrations/00001_init.sql`：

```sql
-- +goose Up
CREATE TABLE users (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    github_id      bigint NOT NULL UNIQUE,
    login          text NOT NULL,
    name           text NOT NULL DEFAULT '',
    avatar_url     text NOT NULL,
    email          text,
    email_source   text CHECK (email_source IN ('oauth', 'public_profile', 'commit')),
    notify_replies boolean NOT NULL DEFAULT true,
    banned_at      timestamptz,
    ban_reason     text,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE sessions (
    token_hash bytea PRIMARY KEY,
    user_id    bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL
);
CREATE INDEX sessions_expires_at_idx ON sessions (expires_at);

CREATE TABLE pages (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    key        text NOT NULL UNIQUE,
    title      text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE comments (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    page_id        bigint NOT NULL REFERENCES pages(id),
    parent_id      bigint REFERENCES comments(id),
    user_id        bigint NOT NULL REFERENCES users(id),
    depth          int NOT NULL CHECK (depth >= 0 AND depth <= 50),
    body_md        text NOT NULL,
    body_html      text NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    edited_at      timestamptz,
    deleted_at     timestamptz,
    github_node_id text UNIQUE
);
CREATE INDEX comments_page_created_idx ON comments (page_id, created_at, id);
CREATE INDEX comments_parent_idx ON comments (parent_id);
CREATE INDEX comments_user_created_idx ON comments (user_id, created_at);

CREATE TABLE reactions (
    user_id     bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    target_type text NOT NULL CHECK (target_type IN ('page', 'comment')),
    target_id   bigint NOT NULL,
    emoji       text NOT NULL CHECK (emoji IN ('+1', '-1', 'laugh', 'hooray', 'confused', 'heart', 'rocket', 'eyes')),
    created_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, target_type, target_id, emoji)
);
CREATE INDEX reactions_target_idx ON reactions (target_type, target_id);

CREATE TABLE email_outbox (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    to_email        text NOT NULL,
    subject         text NOT NULL,
    body_text       text NOT NULL,
    body_html       text NOT NULL,
    kind            text NOT NULL CHECK (kind IN ('owner_new_comment', 'reply')),
    comment_id      bigint REFERENCES comments(id),
    status          text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'sent', 'dead', 'cancelled')),
    attempts        int NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    last_error      text,
    created_at      timestamptz NOT NULL DEFAULT now(),
    sent_at         timestamptz,
    UNIQUE (comment_id, kind, to_email)
);
CREATE INDEX email_outbox_pending_idx ON email_outbox (next_attempt_at) WHERE status = 'pending';

-- +goose Down
DROP TABLE email_outbox;
DROP TABLE reactions;
DROP TABLE comments;
DROP TABLE pages;
DROP TABLE sessions;
DROP TABLE users;
```

- [ ] **Step 3: 写失败测试**

`internal/store/migrate_test.go`：

```go
package store_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestMigrate_CreatesTablesAndIsIdempotent(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()

	// storetest.Open 已经迁移过一次；再跑一次必须无错。
	require.NoError(t, s.Migrate(ctx))

	for _, table := range []string{"users", "sessions", "pages", "comments", "reactions", "email_outbox"} {
		var exists bool
		err := s.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists)
		require.NoError(t, err)
		assert.True(t, exists, "表 %s 应存在", table)
	}
}
```

- [ ] **Step 4: 跑测试确认失败**

Run: `go test ./internal/store/...`
Expected: 编译错误（`storetest` 不存在）

- [ ] **Step 5: 实现 store 基座**

`internal/store/store.go`：

```go
// Package store 是 PostgreSQL 访问层：手写 SQL，pgx 直连。
package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DB 是 *pgxpool.Pool 与 pgx.Tx 的公共子集。
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type Store struct {
	pool *pgxpool.Pool
	db   DB
}

func New(ctx context.Context, databaseURL string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("解析 DATABASE_URL: %w", err)
	}
	cfg.MaxConns = 10
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("创建连接池: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("连接数据库: %w", err)
	}
	return &Store{pool: pool, db: pool}, nil
}

func (s *Store) Close()                         { s.pool.Close() }
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// QueryRow 暴露给测试做断言；业务代码应通过各领域方法访问。
func (s *Store) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return s.db.QueryRow(ctx, sql, args...)
}

// Tx 在一个事务里执行 fn；fn 拿到的 Store 绑定该事务。
// 已处于事务中的 Store 再调用 Tx 时直接复用当前事务。
func (s *Store) Tx(ctx context.Context, fn func(tx *Store) error) error {
	if _, inTx := s.db.(pgx.Tx); inTx {
		return fn(s)
	}
	pgtx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer pgtx.Rollback(ctx) //nolint:errcheck // 提交后回滚是 no-op
	if err := fn(&Store{pool: s.pool, db: pgtx}); err != nil {
		return err
	}
	return pgtx.Commit(ctx)
}
```

`internal/store/migrate.go`：

```go
package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/senshinya/blog-comment/migrations"
)

// Migrate 执行所有尚未运行的 migration。
func (s *Store) Migrate(ctx context.Context) error {
	db := stdlib.OpenDBFromPool(s.pool)
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS)
	if err != nil {
		return fmt.Errorf("初始化 goose: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("执行 migration: %w", err)
	}
	return nil
}
```

`internal/store/storetest/storetest.go`：

```go
// Package storetest 为集成测试提供真实 PostgreSQL 连接。
package storetest

import (
	"context"
	"os"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/store"
)

var (
	migrateOnce sync.Once
	migrateErr  error
)

// Open 连接 TEST_DATABASE_URL，首次调用执行 migration，每次调用清空全部表。
// 未设置 TEST_DATABASE_URL 时跳过测试。
func Open(t *testing.T) *store.Store {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL 未设置，跳过数据库集成测试")
	}
	ctx := context.Background()

	s, err := store.New(ctx, url)
	require.NoError(t, err)
	t.Cleanup(s.Close)

	migrateOnce.Do(func() { migrateErr = s.Migrate(ctx) })
	require.NoError(t, migrateErr)

	conn, err := pgx.Connect(ctx, url)
	require.NoError(t, err)
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, `TRUNCATE email_outbox, reactions, comments, pages, sessions, users RESTART IDENTITY CASCADE`)
	require.NoError(t, err)

	return s
}
```

- [ ] **Step 6: 跑测试确认通过**

Run: `TEST_DATABASE_URL="postgres://$USER@localhost:5432/blog_comment_test?sslmode=disable" go test ./internal/store/...`
Expected: PASS。再跑一次 `go test ./internal/store/...`（不带环境变量）应显示 SKIP。

- [ ] **Step 7: 提交**

```bash
git add migrations internal/store go.mod go.sum
git commit -m "feat(store): 初始 migration 与 store 基座"
```

---

### Task 4: Markdown 渲染与消毒

**Files:**
- Create: `internal/markdown/markdown.go`
- Test: `internal/markdown/markdown_test.go`

**Interfaces:**
- Produces: `func Render(src string) (string, error)` —— 输入 Markdown 源码，返回消毒后的 HTML。

- [ ] **Step 1: 添加依赖**

```bash
go get github.com/yuin/goldmark@latest github.com/microcosm-cc/bluemonday@latest
```

- [ ] **Step 2: 写失败测试**

`internal/markdown/markdown_test.go`：

```go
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
```

- [ ] **Step 3: 跑测试确认失败**

Run: `go test ./internal/markdown/`
Expected: 编译错误 `undefined: Render`

- [ ] **Step 4: 实现**

`internal/markdown/markdown.go`：

```go
// Package markdown 把评论 Markdown 渲染成消毒后的 HTML。只在写入时调用。
package markdown

import (
	"bytes"
	"regexp"

	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// linkAttrs 给所有链接加 rel/target，由 goldmark 渲染出来后再经 bluemonday 白名单放行。
type linkAttrs struct{}

func (linkAttrs) Transform(doc *ast.Document, _ text.Reader, _ parser.Context) {
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n.Kind() {
		case ast.KindLink, ast.KindAutoLink:
			n.SetAttributeString("rel", []byte("nofollow noopener ugc"))
			n.SetAttributeString("target", []byte("_blank"))
		}
		return ast.WalkContinue, nil
	})
}

var md = goldmark.New(
	goldmark.WithExtensions(
		extension.Table,
		extension.Strikethrough,
		extension.Linkify,
		extension.TaskList,
	),
	goldmark.WithParserOptions(
		parser.WithASTTransformers(util.Prioritized(linkAttrs{}, 100)),
	),
	goldmark.WithRendererOptions(
		html.WithHardWraps(),
		extension.WithTableCellAlignMethod(extension.TableCellAlignAttribute),
	),
)

var policy = func() *bluemonday.Policy {
	p := bluemonday.NewPolicy()
	p.AllowElements(
		"p", "br", "a", "strong", "em", "del", "code", "pre", "blockquote",
		"ul", "ol", "li", "h1", "h2", "h3", "h4", "h5", "h6",
		"table", "thead", "tbody", "tr", "th", "td", "hr",
	)
	p.AllowAttrs("href").OnElements("a")
	p.AllowAttrs("rel").Matching(regexp.MustCompile(`^nofollow noopener ugc$`)).OnElements("a")
	p.AllowAttrs("target").Matching(regexp.MustCompile(`^_blank$`)).OnElements("a")
	p.AllowURLSchemes("http", "https", "mailto")
	p.RequireParseableURLs(true)
	p.AllowRelativeURLs(false)

	p.AllowAttrs("class").Matching(regexp.MustCompile(`^language-[a-zA-Z0-9_+-]+$`)).OnElements("code")
	p.AllowAttrs("align").Matching(regexp.MustCompile(`^(left|center|right)$`)).OnElements("th", "td")

	p.AllowElements("input")
	p.AllowAttrs("type").Matching(regexp.MustCompile(`^checkbox$`)).OnElements("input")
	p.AllowAttrs("checked", "disabled").Matching(regexp.MustCompile(`^(|checked|disabled)$`)).OnElements("input")
	return p
}()

// Render 渲染并消毒。
func Render(src string) (string, error) {
	var buf bytes.Buffer
	if err := md.Convert([]byte(src), &buf); err != nil {
		return "", err
	}
	return policy.SanitizeReader(&buf).String(), nil
}
```

- [ ] **Step 5: 跑测试确认通过**

Run: `go test ./internal/markdown/`
Expected: PASS。两个可能的环境差异：
- `TestRender_BlockElements` 里 `disabled` 断言失败 → 检查 goldmark 输出的是 `disabled=""` 还是裸 `disabled`，相应调整正则（保持允许两种）。
- `TestRender_AutolinkAndMailto` 里自动链接缺 `rel` → 说明当前 goldmark 版本的 AutoLink 渲染器不输出属性。此时把 `linkAttrs` 保留给普通链接，另在 `Render` 末尾对输出做一次 `strings.ReplaceAll(out, "<a href=", "<a rel=\"nofollow noopener ugc\" target=\"_blank\" href=")`（bluemonday 已保证每个 `<a` 都带 href 且没有其他属性），并相应更新测试说明。

- [ ] **Step 6: 提交**

```bash
git add internal/markdown go.mod go.sum
git commit -m "feat(markdown): goldmark 渲染 + bluemonday 消毒"
```

---

### Task 5: 领域错误、key 规范化与表情校验

**Files:**
- Create: `internal/apperr/apperr.go`, `internal/comment/key.go`
- Test: `internal/comment/key_test.go`

**Interfaces:**
- Produces:
  ```go
  // apperr
  var ErrUnauthorized, ErrForbidden, ErrBanned, ErrNotFound error
  type RateLimited struct{ RetryAfter time.Duration }   // 实现 error
  type Validation struct{ Field, Msg string }            // 实现 error
  func Invalid(field, msg string) error
  // comment
  const MaxKeyLen = 512
  func NormalizeKey(raw string) (string, error)
  var Emojis = []string{"+1", "-1", "laugh", "hooray", "confused", "heart", "rocket", "eyes"}
  func ValidEmoji(e string) bool
  ```

- [ ] **Step 1: 写失败测试**

`internal/comment/key_test.go`：

```go
package comment

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/apperr"
)

func TestNormalizeKey(t *testing.T) {
	cases := []struct{ in, want string }{
		{"/a", "/a"},
		{"/a/", "/a"},
		{"/a?x=1#c", "/a"},
		{"//a//b/", "/a/b"},
		{"/", "/"},
		{"///", "/"},
		{"/A/B", "/A/B"},
		{"/memos/abc-123", "/memos/abc-123"},
	}
	for _, c := range cases {
		got, err := NormalizeKey(c.in)
		require.NoError(t, err, c.in)
		assert.Equal(t, c.want, got, c.in)
	}
}

func TestNormalizeKey_Invalid(t *testing.T) {
	for _, in := range []string{"", "a", "a/b", "/a/../b", "/a b", "/a\tb", "/" + strings.Repeat("x", 600)} {
		_, err := NormalizeKey(in)
		var v *apperr.Validation
		require.True(t, errors.As(err, &v), "%q 应返回 Validation 错误", in)
		assert.Equal(t, "key", v.Field)
	}
}

func TestValidEmoji(t *testing.T) {
	for _, e := range Emojis {
		assert.True(t, ValidEmoji(e), e)
	}
	assert.False(t, ValidEmoji("thumbsup"))
	assert.False(t, ValidEmoji(""))
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/comment/`
Expected: 编译错误

- [ ] **Step 3: 实现**

`internal/apperr/apperr.go`：

```go
// Package apperr 定义跨层共享的领域错误；HTTP 层据此映射状态码。
package apperr

import (
	"errors"
	"fmt"
	"math"
	"time"
)

var (
	ErrUnauthorized = errors.New("需要登录")
	ErrForbidden    = errors.New("没有权限")
	ErrBanned       = errors.New("账号已被封禁")
	ErrNotFound     = errors.New("不存在")
)

// RateLimited 表示触发限速，RetryAfter 为建议等待时长。
type RateLimited struct{ RetryAfter time.Duration }

func (e *RateLimited) Error() string {
	return fmt.Sprintf("发太快了，%d 秒后再试", e.RetryAfterSeconds())
}

// RetryAfterSeconds 向上取整且至少 1 秒。
func (e *RateLimited) RetryAfterSeconds() int {
	s := int(math.Ceil(e.RetryAfter.Seconds()))
	if s < 1 {
		s = 1
	}
	return s
}

// Validation 表示某个字段不合法。
type Validation struct{ Field, Msg string }

func (e *Validation) Error() string { return e.Field + ": " + e.Msg }

func Invalid(field, msg string) error { return &Validation{Field: field, Msg: msg} }
```

`internal/comment/key.go`：

```go
// Package comment 承载评论、页面、reaction、封禁的领域规则。
package comment

import (
	"strings"
	"unicode"

	"github.com/senshinya/blog-comment/internal/apperr"
)

const MaxKeyLen = 512

// NormalizeKey 把客户端传来的 pathname 规范化成 page key。
func NormalizeKey(raw string) (string, error) {
	k := raw
	if i := strings.IndexAny(k, "?#"); i >= 0 {
		k = k[:i]
	}
	if !strings.HasPrefix(k, "/") {
		return "", apperr.Invalid("key", "必须以 / 开头")
	}
	for _, r := range k {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return "", apperr.Invalid("key", "不能包含空白或控制字符")
		}
	}
	for strings.Contains(k, "//") {
		k = strings.ReplaceAll(k, "//", "/")
	}
	for _, seg := range strings.Split(k, "/") {
		if seg == ".." {
			return "", apperr.Invalid("key", "不能包含 .. 段")
		}
	}
	if len(k) > 1 {
		k = strings.TrimRight(k, "/")
	}
	if len(k) > MaxKeyLen {
		return "", apperr.Invalid("key", "过长")
	}
	return k, nil
}

// Emojis 是允许的 reaction 集合，名字沿用 GitHub。
var Emojis = []string{"+1", "-1", "laugh", "hooray", "confused", "heart", "rocket", "eyes"}

func ValidEmoji(e string) bool {
	for _, x := range Emojis {
		if x == e {
			return true
		}
	}
	return false
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/comment/ ./internal/apperr/`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add internal/apperr internal/comment
git commit -m "feat: 领域错误类型与 page key 规范化"
```

---

### Task 6: store — users

**Files:**
- Create: `internal/store/users.go`, `internal/store/helpers_test.go`
- Test: `internal/store/users_test.go`

**Interfaces:**
- Produces:
  ```go
  type User struct { ID, GitHubID int64; Login, Name, AvatarURL string; Email, EmailSource *string; NotifyReplies bool; BannedAt *time.Time; BanReason *string; CreatedAt, UpdatedAt time.Time }
  func (u *User) Banned() bool
  type UpsertUserParams struct { GitHubID int64; Login, Name, AvatarURL string; Email *string }
  func (s *Store) UpsertUserFromOAuth(ctx, p UpsertUserParams) (*User, error)
  func (s *Store) GetUser(ctx, id int64) (*User, error)                    // apperr.ErrNotFound
  func (s *Store) SetNotifyReplies(ctx, userID int64, on bool) error       // apperr.ErrNotFound
  func (s *Store) BanUser(ctx, userID int64, reason string) (*User, error)
  func (s *Store) UnbanUser(ctx, userID int64) (*User, error)
  func (s *Store) ListBannedUsers(ctx) ([]User, error)
  // 包内复用：userCols(alias) string, (*User).scanDests() []any, prefixCols(alias, cols)
  ```

- [ ] **Step 1: 写测试辅助与失败测试**

`internal/store/helpers_test.go`：

```go
package store_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/store"
)

func ptr[T any](v T) *T { return &v }

func mkUser(t *testing.T, s *store.Store, githubID int64) *store.User {
	t.Helper()
	u, err := s.UpsertUserFromOAuth(context.Background(), store.UpsertUserParams{
		GitHubID:  githubID,
		Login:     fmt.Sprintf("user%d", githubID),
		Name:      fmt.Sprintf("User %d", githubID),
		AvatarURL: fmt.Sprintf("https://avatars.example.com/%d", githubID),
	})
	require.NoError(t, err)
	return u
}
```

`internal/store/users_test.go`：

```go
package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestUpsertUserFromOAuth_CreateThenRefresh(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()

	u, err := s.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: 42, Login: "alice", Name: "Alice", AvatarURL: "https://a/1", Email: ptr("a@x.com")})
	require.NoError(t, err)
	assert.Equal(t, "alice", u.Login)
	require.NotNil(t, u.Email)
	assert.Equal(t, "a@x.com", *u.Email)
	require.NotNil(t, u.EmailSource)
	assert.Equal(t, "oauth", *u.EmailSource)
	assert.True(t, u.NotifyReplies)
	assert.False(t, u.Banned())

	// 再次登录没取到邮箱：资料刷新，邮箱与来源保留
	u2, err := s.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: 42, Login: "alice2", Name: "A", AvatarURL: "https://a/2"})
	require.NoError(t, err)
	assert.Equal(t, u.ID, u2.ID)
	assert.Equal(t, "alice2", u2.Login)
	assert.Equal(t, "https://a/2", u2.AvatarURL)
	assert.Equal(t, "a@x.com", *u2.Email)
	assert.Equal(t, "oauth", *u2.EmailSource)
}

func TestUpsertUserFromOAuth_NoEmailStaysNull(t *testing.T) {
	s := storetest.Open(t)
	u, err := s.UpsertUserFromOAuth(context.Background(), store.UpsertUserParams{GitHubID: 7, Login: "bob", AvatarURL: "https://a/7"})
	require.NoError(t, err)
	assert.Nil(t, u.Email)
	assert.Nil(t, u.EmailSource)
}

func TestGetUser_NotFound(t *testing.T) {
	s := storetest.Open(t)
	_, err := s.GetUser(context.Background(), 999)
	assert.True(t, errors.Is(err, apperr.ErrNotFound))
}

func TestBanUnbanList(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	a := mkUser(t, s, 1)
	b := mkUser(t, s, 2)

	banned, err := s.BanUser(ctx, a.ID, "刷屏")
	require.NoError(t, err)
	assert.True(t, banned.Banned())
	require.NotNil(t, banned.BanReason)
	assert.Equal(t, "刷屏", *banned.BanReason)

	_, err = s.BanUser(ctx, b.ID, "")
	require.NoError(t, err)

	list, err := s.ListBannedUsers(ctx)
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, b.ID, list[0].ID, "最近封禁的排前面")
	assert.Nil(t, list[0].BanReason, "空原因存 NULL")

	un, err := s.UnbanUser(ctx, a.ID)
	require.NoError(t, err)
	assert.False(t, un.Banned())
	assert.Nil(t, un.BanReason)

	list, err = s.ListBannedUsers(ctx)
	require.NoError(t, err)
	assert.Len(t, list, 1)
}

func TestSetNotifyReplies(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 1)
	require.NoError(t, s.SetNotifyReplies(ctx, u.ID, false))
	got, err := s.GetUser(ctx, u.ID)
	require.NoError(t, err)
	assert.False(t, got.NotifyReplies)
	assert.True(t, errors.Is(s.SetNotifyReplies(ctx, 999, true), apperr.ErrNotFound))
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/store/`
Expected: 编译错误 `undefined: store.UpsertUserParams`

- [ ] **Step 3: 实现**

`internal/store/users.go`：

```go
package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/senshinya/blog-comment/internal/apperr"
)

type User struct {
	ID            int64
	GitHubID      int64
	Login         string
	Name          string
	AvatarURL     string
	Email         *string
	EmailSource   *string
	NotifyReplies bool
	BannedAt      *time.Time
	BanReason     *string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

func (u *User) Banned() bool { return u.BannedAt != nil }

var userColumns = []string{
	"id", "github_id", "login", "name", "avatar_url", "email", "email_source",
	"notify_replies", "banned_at", "ban_reason", "created_at", "updated_at",
}

// prefixCols 生成带别名的列清单：prefixCols("u", [a b]) → "u.a, u.b"。
func prefixCols(alias string, cols []string) string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = alias + "." + c
	}
	return strings.Join(out, ", ")
}

func userCols(alias string) string { return prefixCols(alias, userColumns) }

func (u *User) scanDests() []any {
	return []any{
		&u.ID, &u.GitHubID, &u.Login, &u.Name, &u.AvatarURL, &u.Email, &u.EmailSource,
		&u.NotifyReplies, &u.BannedAt, &u.BanReason, &u.CreatedAt, &u.UpdatedAt,
	}
}

func scanUser(row pgx.Row) (*User, error) {
	var u User
	if err := row.Scan(u.scanDests()...); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, apperr.ErrNotFound
		}
		return nil, err
	}
	return &u, nil
}

type UpsertUserParams struct {
	GitHubID  int64
	Login     string
	Name      string
	AvatarURL string
	Email     *string // 已验证的主邮箱；nil 表示没取到
}

// UpsertUserFromOAuth 登录时调用：按 github_id 新建或刷新资料。
// 取到邮箱则覆盖并标记来源 oauth；没取到则保留库中现有值。
func (s *Store) UpsertUserFromOAuth(ctx context.Context, p UpsertUserParams) (*User, error) {
	row := s.db.QueryRow(ctx, `
		INSERT INTO users (github_id, login, name, avatar_url, email, email_source)
		VALUES ($1, $2, $3, $4, $5, CASE WHEN $5::text IS NULL THEN NULL ELSE 'oauth' END)
		ON CONFLICT (github_id) DO UPDATE SET
			login        = EXCLUDED.login,
			name         = EXCLUDED.name,
			avatar_url   = EXCLUDED.avatar_url,
			email        = COALESCE(EXCLUDED.email, users.email),
			email_source = CASE WHEN EXCLUDED.email IS NOT NULL THEN 'oauth' ELSE users.email_source END,
			updated_at   = now()
		RETURNING `+userCols("users"),
		p.GitHubID, p.Login, p.Name, p.AvatarURL, p.Email)
	return scanUser(row)
}

func (s *Store) GetUser(ctx context.Context, id int64) (*User, error) {
	return scanUser(s.db.QueryRow(ctx, `SELECT `+userCols("u")+` FROM users u WHERE u.id = $1`, id))
}

func (s *Store) SetNotifyReplies(ctx context.Context, userID int64, on bool) error {
	tag, err := s.db.Exec(ctx, `UPDATE users SET notify_replies = $2, updated_at = now() WHERE id = $1`, userID, on)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return apperr.ErrNotFound
	}
	return nil
}

func (s *Store) BanUser(ctx context.Context, userID int64, reason string) (*User, error) {
	return scanUser(s.db.QueryRow(ctx, `
		UPDATE users SET banned_at = now(), ban_reason = NULLIF($2, ''), updated_at = now()
		WHERE id = $1
		RETURNING `+userCols("users"), userID, reason))
}

func (s *Store) UnbanUser(ctx context.Context, userID int64) (*User, error) {
	return scanUser(s.db.QueryRow(ctx, `
		UPDATE users SET banned_at = NULL, ban_reason = NULL, updated_at = now()
		WHERE id = $1
		RETURNING `+userCols("users"), userID))
}

func (s *Store) ListBannedUsers(ctx context.Context) ([]User, error) {
	rows, err := s.db.Query(ctx, `SELECT `+userCols("u")+` FROM users u WHERE u.banned_at IS NOT NULL ORDER BY u.banned_at DESC, u.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		var u User
		if err := rows.Scan(u.scanDests()...); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/store/`（带 `TEST_DATABASE_URL`）
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add internal/store
git commit -m "feat(store): users 表读写"
```

---

### Task 7: store — sessions

**Files:**
- Create: `internal/store/sessions.go`
- Test: `internal/store/sessions_test.go`

**Interfaces:**
- Produces:
  ```go
  type Session struct { TokenHash []byte; UserID int64; CreatedAt, ExpiresAt time.Time }
  func (s *Store) CreateSession(ctx, tokenHash []byte, userID int64, expiresAt time.Time) error
  func (s *Store) GetSession(ctx, tokenHash []byte, now time.Time) (*Session, *User, error)  // 过期/不存在 → apperr.ErrNotFound
  func (s *Store) ExtendSession(ctx, tokenHash []byte, expiresAt time.Time) error
  func (s *Store) DeleteSession(ctx, tokenHash []byte) error
  func (s *Store) DeleteExpiredSessions(ctx, now time.Time) (int64, error)
  ```

- [ ] **Step 1: 写失败测试**

`internal/store/sessions_test.go`：

```go
package store_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func hash(s string) []byte { h := sha256.Sum256([]byte(s)); return h[:] }

func TestSession_CreateGetExtendDelete(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 1)
	now := time.Now()

	require.NoError(t, s.CreateSession(ctx, hash("tok"), u.ID, now.Add(time.Hour)))

	sess, user, err := s.GetSession(ctx, hash("tok"), now)
	require.NoError(t, err)
	assert.Equal(t, u.ID, sess.UserID)
	assert.Equal(t, u.ID, user.ID)
	assert.Equal(t, "user1", user.Login)

	// 过期后取不到
	_, _, err = s.GetSession(ctx, hash("tok"), now.Add(2*time.Hour))
	assert.True(t, errors.Is(err, apperr.ErrNotFound))

	require.NoError(t, s.ExtendSession(ctx, hash("tok"), now.Add(3*time.Hour)))
	_, _, err = s.GetSession(ctx, hash("tok"), now.Add(2*time.Hour))
	require.NoError(t, err)

	require.NoError(t, s.DeleteSession(ctx, hash("tok")))
	_, _, err = s.GetSession(ctx, hash("tok"), now)
	assert.True(t, errors.Is(err, apperr.ErrNotFound))

	// 删除不存在的会话不报错
	require.NoError(t, s.DeleteSession(ctx, hash("nope")))
	assert.True(t, errors.Is(s.ExtendSession(ctx, hash("nope"), now), apperr.ErrNotFound))
}

func TestSession_DeleteExpired(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 1)
	now := time.Now()
	require.NoError(t, s.CreateSession(ctx, hash("old"), u.ID, now.Add(-time.Minute)))
	require.NoError(t, s.CreateSession(ctx, hash("new"), u.ID, now.Add(time.Minute)))

	n, err := s.DeleteExpiredSessions(ctx, now)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)
	_, _, err = s.GetSession(ctx, hash("new"), now)
	require.NoError(t, err)
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/store/ -run Session`
Expected: 编译错误

- [ ] **Step 3: 实现**

`internal/store/sessions.go`：

```go
package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/senshinya/blog-comment/internal/apperr"
)

type Session struct {
	TokenHash []byte
	UserID    int64
	CreatedAt time.Time
	ExpiresAt time.Time
}

func (s *Store) CreateSession(ctx context.Context, tokenHash []byte, userID int64, expiresAt time.Time) error {
	_, err := s.db.Exec(ctx, `INSERT INTO sessions (token_hash, user_id, expires_at) VALUES ($1, $2, $3)`, tokenHash, userID, expiresAt)
	return err
}

// GetSession 返回未过期的会话及其用户；不存在或已过期返回 apperr.ErrNotFound。
func (s *Store) GetSession(ctx context.Context, tokenHash []byte, now time.Time) (*Session, *User, error) {
	var sess Session
	var u User
	dests := append([]any{&sess.TokenHash, &sess.UserID, &sess.CreatedAt, &sess.ExpiresAt}, u.scanDests()...)
	err := s.db.QueryRow(ctx, `
		SELECT s.token_hash, s.user_id, s.created_at, s.expires_at, `+userCols("u")+`
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = $1 AND s.expires_at > $2`, tokenHash, now).Scan(dests...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, apperr.ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	return &sess, &u, nil
}

func (s *Store) ExtendSession(ctx context.Context, tokenHash []byte, expiresAt time.Time) error {
	tag, err := s.db.Exec(ctx, `UPDATE sessions SET expires_at = $2 WHERE token_hash = $1`, tokenHash, expiresAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return apperr.ErrNotFound
	}
	return nil
}

func (s *Store) DeleteSession(ctx context.Context, tokenHash []byte) error {
	_, err := s.db.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, tokenHash)
	return err
}

func (s *Store) DeleteExpiredSessions(ctx context.Context, now time.Time) (int64, error) {
	tag, err := s.db.Exec(ctx, `DELETE FROM sessions WHERE expires_at <= $1`, now)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/store/ -run Session`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add internal/store
git commit -m "feat(store): sessions 表读写"
```

---

### Task 8: store — pages

**Files:**
- Create: `internal/store/pages.go`
- Modify: `internal/store/helpers_test.go`（加 `mkPage`）
- Test: `internal/store/pages_test.go`

**Interfaces:**
- Produces:
  ```go
  type Page struct { ID int64; Key, Title string; CreatedAt, UpdatedAt time.Time }
  func (s *Store) UpsertPage(ctx, key, title string) (*Page, error)     // title 为空时保留旧值
  func (s *Store) GetPageByKey(ctx, key string) (*Page, error)          // apperr.ErrNotFound
  func (s *Store) GetPagesByKeys(ctx, keys []string) (map[string]*Page, error)
  ```

- [ ] **Step 1: 写失败测试**

在 `internal/store/helpers_test.go` 追加：

```go
func mkPage(t *testing.T, s *store.Store, key string) *store.Page {
	t.Helper()
	p, err := s.UpsertPage(context.Background(), key, "标题 "+key)
	require.NoError(t, err)
	return p
}
```

`internal/store/pages_test.go`：

```go
package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestUpsertPage_TitleRules(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()

	p, err := s.UpsertPage(ctx, "/post-a", "A")
	require.NoError(t, err)
	assert.Equal(t, "A", p.Title)

	p2, err := s.UpsertPage(ctx, "/post-a", "")
	require.NoError(t, err)
	assert.Equal(t, p.ID, p2.ID)
	assert.Equal(t, "A", p2.Title, "空标题不覆盖")

	p3, err := s.UpsertPage(ctx, "/post-a", "A2")
	require.NoError(t, err)
	assert.Equal(t, "A2", p3.Title, "新标题覆盖")
}

func TestGetPageByKey(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	mkPage(t, s, "/x")
	p, err := s.GetPageByKey(ctx, "/x")
	require.NoError(t, err)
	assert.Equal(t, "/x", p.Key)
	_, err = s.GetPageByKey(ctx, "/nope")
	assert.True(t, errors.Is(err, apperr.ErrNotFound))
}

func TestGetPagesByKeys(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	mkPage(t, s, "/a")
	mkPage(t, s, "/b")
	m, err := s.GetPagesByKeys(ctx, []string{"/a", "/b", "/c"})
	require.NoError(t, err)
	assert.Len(t, m, 2)
	assert.Equal(t, "/a", m["/a"].Key)
	assert.Nil(t, m["/c"])
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/store/ -run Page`
Expected: 编译错误

- [ ] **Step 3: 实现**

`internal/store/pages.go`：

```go
package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/senshinya/blog-comment/internal/apperr"
)

type Page struct {
	ID        int64
	Key       string
	Title     string
	CreatedAt time.Time
	UpdatedAt time.Time
}

var pageColumns = []string{"id", "key", "title", "created_at", "updated_at"}

func pageCols(alias string) string { return prefixCols(alias, pageColumns) }

func (p *Page) scanDests() []any {
	return []any{&p.ID, &p.Key, &p.Title, &p.CreatedAt, &p.UpdatedAt}
}

func scanPage(row pgx.Row) (*Page, error) {
	var p Page
	if err := row.Scan(p.scanDests()...); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, apperr.ErrNotFound
		}
		return nil, err
	}
	return &p, nil
}

// UpsertPage 新建或刷新页面；title 为空时保留已有标题。
func (s *Store) UpsertPage(ctx context.Context, key, title string) (*Page, error) {
	return scanPage(s.db.QueryRow(ctx, `
		INSERT INTO pages (key, title) VALUES ($1, $2)
		ON CONFLICT (key) DO UPDATE SET
			title      = CASE WHEN EXCLUDED.title <> '' THEN EXCLUDED.title ELSE pages.title END,
			updated_at = now()
		RETURNING `+pageCols("pages"), key, title))
}

func (s *Store) GetPageByKey(ctx context.Context, key string) (*Page, error) {
	return scanPage(s.db.QueryRow(ctx, `SELECT `+pageCols("p")+` FROM pages p WHERE p.key = $1`, key))
}

func (s *Store) GetPagesByKeys(ctx context.Context, keys []string) (map[string]*Page, error) {
	out := map[string]*Page{}
	if len(keys) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `SELECT `+pageCols("p")+` FROM pages p WHERE p.key = ANY($1::text[])`, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p Page
		if err := rows.Scan(p.scanDests()...); err != nil {
			return nil, err
		}
		out[p.Key] = &p
	}
	return out, rows.Err()
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/store/ -run Page`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add internal/store
git commit -m "feat(store): pages 表读写"
```

---

### Task 9: store — comments

**Files:**
- Create: `internal/store/comments.go`
- Test: `internal/store/comments_test.go`

**Interfaces:**
- Produces:
  ```go
  type Comment struct { ID, PageID int64; ParentID *int64; UserID int64; Depth int; BodyMD, BodyHTML string; CreatedAt time.Time; EditedAt, DeletedAt *time.Time; GitHubNodeID *string }
  func (c *Comment) Deleted() bool
  type CommentWithUser struct { Comment; Author User }
  type InsertCommentParams struct { PageID int64; ParentID *int64; UserID int64; Depth int; BodyMD, BodyHTML string; CreatedAt *time.Time; GitHubNodeID *string }
  func (s *Store) InsertComment(ctx, p InsertCommentParams) (*Comment, error)
  func (s *Store) GetComment(ctx, id int64) (*Comment, error)
  func (s *Store) GetCommentWithUser(ctx, id int64) (*CommentWithUser, error)
  func (s *Store) UpdateCommentBody(ctx, id int64, bodyMD, bodyHTML string) (*Comment, error)  // 已删除 → ErrNotFound
  func (s *Store) SoftDeleteComment(ctx, id int64) error                                         // 已删除 → ErrNotFound
  func (s *Store) SoftDeleteUserComments(ctx, userID int64) (int64, error)
  func (s *Store) UserCommentTimesSince(ctx, userID int64, since time.Time) ([]time.Time, error) // 升序，含已删除
  type Cursor struct { CreatedAt time.Time; ID int64 }
  func (s *Store) ListRootComments(ctx, pageID int64, after *Cursor, limit int) ([]CommentWithUser, error)
  func (s *Store) ListDescendants(ctx, rootIDs []int64) ([]CommentWithUser, error)             // created_at, id 升序
  func (s *Store) CountPageComments(ctx, pageID int64) (int, error)                            // 未删除
  func (s *Store) CountCommentsByPageKeys(ctx, keys []string) (map[string]int, error)          // 未删除；不存在的 key 不出现
  ```

- [ ] **Step 1: 写失败测试**

`internal/store/comments_test.go`：

```go
package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func insert(t *testing.T, s *store.Store, p store.InsertCommentParams) *store.Comment {
	t.Helper()
	if p.BodyMD == "" {
		p.BodyMD, p.BodyHTML = "hi", "<p>hi</p>"
	}
	c, err := s.InsertComment(context.Background(), p)
	require.NoError(t, err)
	return c
}

func TestComment_InsertGetUpdateDelete(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 1)
	pg := mkPage(t, s, "/p")

	root := insert(t, s, store.InsertCommentParams{PageID: pg.ID, UserID: u.ID, Depth: 0, BodyMD: "root", BodyHTML: "<p>root</p>"})
	assert.Nil(t, root.ParentID)
	assert.False(t, root.Deleted())

	child := insert(t, s, store.InsertCommentParams{PageID: pg.ID, ParentID: &root.ID, UserID: u.ID, Depth: 1})
	require.NotNil(t, child.ParentID)
	assert.Equal(t, root.ID, *child.ParentID)

	cw, err := s.GetCommentWithUser(ctx, child.ID)
	require.NoError(t, err)
	assert.Equal(t, "user1", cw.Author.Login)

	upd, err := s.UpdateCommentBody(ctx, root.ID, "new", "<p>new</p>")
	require.NoError(t, err)
	assert.Equal(t, "new", upd.BodyMD)
	assert.NotNil(t, upd.EditedAt)

	require.NoError(t, s.SoftDeleteComment(ctx, root.ID))
	got, err := s.GetComment(ctx, root.ID)
	require.NoError(t, err)
	assert.True(t, got.Deleted())
	assert.True(t, errors.Is(s.SoftDeleteComment(ctx, root.ID), apperr.ErrNotFound), "重复删除视为不存在")
	_, err = s.UpdateCommentBody(ctx, root.ID, "x", "x")
	assert.True(t, errors.Is(err, apperr.ErrNotFound), "已删除不可编辑")

	_, err = s.GetComment(ctx, 9999)
	assert.True(t, errors.Is(err, apperr.ErrNotFound))
}

func TestComment_ExplicitCreatedAtAndNodeID(t *testing.T) {
	s := storetest.Open(t)
	u := mkUser(t, s, 1)
	pg := mkPage(t, s, "/p")
	at := time.Date(2023, 1, 2, 3, 4, 5, 0, time.UTC)
	c := insert(t, s, store.InsertCommentParams{PageID: pg.ID, UserID: u.ID, CreatedAt: &at, GitHubNodeID: ptr("DC_abc")})
	assert.True(t, c.CreatedAt.Equal(at))
	require.NotNil(t, c.GitHubNodeID)
	assert.Equal(t, "DC_abc", *c.GitHubNodeID)
}

func TestComment_SoftDeleteUserCommentsAndTimes(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	a := mkUser(t, s, 1)
	b := mkUser(t, s, 2)
	pg := mkPage(t, s, "/p")
	now := time.Now()
	for i := 0; i < 3; i++ {
		at := now.Add(time.Duration(-i) * time.Minute)
		insert(t, s, store.InsertCommentParams{PageID: pg.ID, UserID: a.ID, CreatedAt: &at})
	}
	insert(t, s, store.InsertCommentParams{PageID: pg.ID, UserID: b.ID})

	times, err := s.UserCommentTimesSince(ctx, a.ID, now.Add(-90*time.Second))
	require.NoError(t, err)
	require.Len(t, times, 2)
	assert.True(t, times[0].Before(times[1]), "升序")

	n, err := s.SoftDeleteUserComments(ctx, a.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(3), n)
	cnt, err := s.CountPageComments(ctx, pg.ID)
	require.NoError(t, err)
	assert.Equal(t, 1, cnt)

	times, err = s.UserCommentTimesSince(ctx, a.ID, now.Add(-time.Hour))
	require.NoError(t, err)
	assert.Len(t, times, 3, "限速统计包含已删除的")
}

func TestComment_RootsPaginationAndDescendants(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 1)
	pg := mkPage(t, s, "/p")
	other := mkPage(t, s, "/other")
	base := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

	var roots []*store.Comment
	for i := 0; i < 5; i++ {
		at := base.Add(time.Duration(i) * time.Second)
		roots = append(roots, insert(t, s, store.InsertCommentParams{PageID: pg.ID, UserID: u.ID, CreatedAt: &at}))
	}
	insert(t, s, store.InsertCommentParams{PageID: other.ID, UserID: u.ID})

	// roots[0] 下挂三层
	l1 := insert(t, s, store.InsertCommentParams{PageID: pg.ID, ParentID: &roots[0].ID, UserID: u.ID, Depth: 1})
	l2 := insert(t, s, store.InsertCommentParams{PageID: pg.ID, ParentID: &l1.ID, UserID: u.ID, Depth: 2})
	l3 := insert(t, s, store.InsertCommentParams{PageID: pg.ID, ParentID: &l2.ID, UserID: u.ID, Depth: 3})
	insert(t, s, store.InsertCommentParams{PageID: pg.ID, ParentID: &roots[1].ID, UserID: u.ID, Depth: 1})

	page1, err := s.ListRootComments(ctx, pg.ID, nil, 2)
	require.NoError(t, err)
	require.Len(t, page1, 2)
	assert.Equal(t, roots[0].ID, page1[0].ID)
	assert.Equal(t, roots[1].ID, page1[1].ID)

	last := page1[len(page1)-1]
	page2, err := s.ListRootComments(ctx, pg.ID, &store.Cursor{CreatedAt: last.CreatedAt, ID: last.ID}, 10)
	require.NoError(t, err)
	require.Len(t, page2, 3)
	assert.Equal(t, roots[2].ID, page2[0].ID)

	desc, err := s.ListDescendants(ctx, []int64{roots[0].ID})
	require.NoError(t, err)
	require.Len(t, desc, 3)
	assert.Equal(t, []int64{l1.ID, l2.ID, l3.ID}, []int64{desc[0].ID, desc[1].ID, desc[2].ID})
	assert.Equal(t, "user1", desc[0].Author.Login)

	desc, err = s.ListDescendants(ctx, nil)
	require.NoError(t, err)
	assert.Empty(t, desc)

	total, err := s.CountPageComments(ctx, pg.ID)
	require.NoError(t, err)
	assert.Equal(t, 9, total)

	counts, err := s.CountCommentsByPageKeys(ctx, []string{"/p", "/other", "/none"})
	require.NoError(t, err)
	assert.Equal(t, 9, counts["/p"])
	assert.Equal(t, 1, counts["/other"])
	_, ok := counts["/none"]
	assert.False(t, ok)
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/store/ -run Comment`
Expected: 编译错误

- [ ] **Step 3: 实现**

`internal/store/comments.go`：

```go
package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/senshinya/blog-comment/internal/apperr"
)

type Comment struct {
	ID           int64
	PageID       int64
	ParentID     *int64
	UserID       int64
	Depth        int
	BodyMD       string
	BodyHTML     string
	CreatedAt    time.Time
	EditedAt     *time.Time
	DeletedAt    *time.Time
	GitHubNodeID *string
}

func (c *Comment) Deleted() bool { return c.DeletedAt != nil }

type CommentWithUser struct {
	Comment
	Author User
}

var commentColumns = []string{
	"id", "page_id", "parent_id", "user_id", "depth", "body_md", "body_html",
	"created_at", "edited_at", "deleted_at", "github_node_id",
}

func commentCols(alias string) string { return prefixCols(alias, commentColumns) }

func (c *Comment) scanDests() []any {
	return []any{
		&c.ID, &c.PageID, &c.ParentID, &c.UserID, &c.Depth, &c.BodyMD, &c.BodyHTML,
		&c.CreatedAt, &c.EditedAt, &c.DeletedAt, &c.GitHubNodeID,
	}
}

func scanComment(row pgx.Row) (*Comment, error) {
	var c Comment
	if err := row.Scan(c.scanDests()...); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, apperr.ErrNotFound
		}
		return nil, err
	}
	return &c, nil
}

func scanCommentsWithUsers(rows pgx.Rows) ([]CommentWithUser, error) {
	defer rows.Close()
	var out []CommentWithUser
	for rows.Next() {
		var cw CommentWithUser
		if err := rows.Scan(append(cw.Comment.scanDests(), cw.Author.scanDests()...)...); err != nil {
			return nil, err
		}
		out = append(out, cw)
	}
	return out, rows.Err()
}

type InsertCommentParams struct {
	PageID       int64
	ParentID     *int64
	UserID       int64
	Depth        int
	BodyMD       string
	BodyHTML     string
	CreatedAt    *time.Time // nil → now()；导入器传原始时间
	GitHubNodeID *string    // 仅导入器使用
}

func (s *Store) InsertComment(ctx context.Context, p InsertCommentParams) (*Comment, error) {
	return scanComment(s.db.QueryRow(ctx, `
		INSERT INTO comments (page_id, parent_id, user_id, depth, body_md, body_html, created_at, github_node_id)
		VALUES ($1, $2, $3, $4, $5, $6, COALESCE($7::timestamptz, now()), $8)
		RETURNING `+commentCols("comments"),
		p.PageID, p.ParentID, p.UserID, p.Depth, p.BodyMD, p.BodyHTML, p.CreatedAt, p.GitHubNodeID))
}

func (s *Store) GetComment(ctx context.Context, id int64) (*Comment, error) {
	return scanComment(s.db.QueryRow(ctx, `SELECT `+commentCols("c")+` FROM comments c WHERE c.id = $1`, id))
}

func (s *Store) GetCommentWithUser(ctx context.Context, id int64) (*CommentWithUser, error) {
	var cw CommentWithUser
	err := s.db.QueryRow(ctx, `
		SELECT `+commentCols("c")+`, `+userCols("u")+`
		FROM comments c JOIN users u ON u.id = c.user_id
		WHERE c.id = $1`, id).Scan(append(cw.Comment.scanDests(), cw.Author.scanDests()...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &cw, nil
}

func (s *Store) UpdateCommentBody(ctx context.Context, id int64, bodyMD, bodyHTML string) (*Comment, error) {
	return scanComment(s.db.QueryRow(ctx, `
		UPDATE comments SET body_md = $2, body_html = $3, edited_at = now()
		WHERE id = $1 AND deleted_at IS NULL
		RETURNING `+commentCols("comments"), id, bodyMD, bodyHTML))
}

func (s *Store) SoftDeleteComment(ctx context.Context, id int64) error {
	tag, err := s.db.Exec(ctx, `UPDATE comments SET deleted_at = now() WHERE id = $1 AND deleted_at IS NULL`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return apperr.ErrNotFound
	}
	return nil
}

func (s *Store) SoftDeleteUserComments(ctx context.Context, userID int64) (int64, error) {
	tag, err := s.db.Exec(ctx, `UPDATE comments SET deleted_at = now() WHERE user_id = $1 AND deleted_at IS NULL`, userID)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// UserCommentTimesSince 返回该用户自 since 起的评论时间（升序，含已删除），供限速判断。
func (s *Store) UserCommentTimesSince(ctx context.Context, userID int64, since time.Time) ([]time.Time, error) {
	rows, err := s.db.Query(ctx, `SELECT created_at FROM comments WHERE user_id = $1 AND created_at >= $2 ORDER BY created_at`, userID, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []time.Time
	for rows.Next() {
		var t time.Time
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Cursor 是顶层评论分页游标：上一页最后一条的 (created_at, id)。
type Cursor struct {
	CreatedAt time.Time
	ID        int64
}

// ListRootComments 按 (created_at, id) 升序取顶层评论（含已删除），after 为 nil 表示从头开始。
func (s *Store) ListRootComments(ctx context.Context, pageID int64, after *Cursor, limit int) ([]CommentWithUser, error) {
	var cAt *time.Time
	var cID *int64
	if after != nil {
		cAt, cID = &after.CreatedAt, &after.ID
	}
	rows, err := s.db.Query(ctx, `
		SELECT `+commentCols("c")+`, `+userCols("u")+`
		FROM comments c JOIN users u ON u.id = c.user_id
		WHERE c.page_id = $1 AND c.parent_id IS NULL
		  AND ($2::timestamptz IS NULL OR (c.created_at, c.id) > ($2::timestamptz, $3::bigint))
		ORDER BY c.created_at, c.id
		LIMIT $4`, pageID, cAt, cID, limit)
	if err != nil {
		return nil, err
	}
	return scanCommentsWithUsers(rows)
}

// ListDescendants 用递归 CTE 取这些顶层评论的全部后代（含已删除），按 (created_at, id) 升序。
func (s *Store) ListDescendants(ctx context.Context, rootIDs []int64) ([]CommentWithUser, error) {
	if len(rootIDs) == 0 {
		return nil, nil
	}
	rows, err := s.db.Query(ctx, `
		WITH RECURSIVE sub AS (
			SELECT c.* FROM comments c WHERE c.parent_id = ANY($1::bigint[])
			UNION ALL
			SELECT c.* FROM comments c JOIN sub ON c.parent_id = sub.id
		)
		SELECT `+commentCols("c")+`, `+userCols("u")+`
		FROM sub c JOIN users u ON u.id = c.user_id
		ORDER BY c.created_at, c.id`, rootIDs)
	if err != nil {
		return nil, err
	}
	return scanCommentsWithUsers(rows)
}

func (s *Store) CountPageComments(ctx context.Context, pageID int64) (int, error) {
	var n int
	err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM comments WHERE page_id = $1 AND deleted_at IS NULL`, pageID).Scan(&n)
	return n, err
}

func (s *Store) CountCommentsByPageKeys(ctx context.Context, keys []string) (map[string]int, error) {
	out := map[string]int{}
	if len(keys) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT p.key, COUNT(c.id)
		FROM pages p LEFT JOIN comments c ON c.page_id = p.id AND c.deleted_at IS NULL
		WHERE p.key = ANY($1::text[])
		GROUP BY p.key`, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var n int
		if err := rows.Scan(&key, &n); err != nil {
			return nil, err
		}
		out[key] = n
	}
	return out, rows.Err()
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/store/ -run Comment`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add internal/store
git commit -m "feat(store): comments 表读写、顶层分页与递归后代查询"
```

---

### Task 10: store — reactions

**Files:**
- Create: `internal/store/reactions.go`
- Test: `internal/store/reactions_test.go`

**Interfaces:**
- Produces:
  ```go
  type TargetType string
  const TargetPage TargetType = "page"; const TargetComment TargetType = "comment"
  type Target struct { Type TargetType; ID int64 }
  func (s *Store) AddReaction(ctx, userID int64, t Target, emoji string) error      // 幂等
  func (s *Store) RemoveReaction(ctx, userID int64, t Target, emoji string) error   // 幂等
  func (s *Store) ReactionSummaries(ctx, targets []Target) (map[Target]map[string]int, error)
  func (s *Store) ViewerReactions(ctx, userID int64, targets []Target) (map[Target][]string, error)
  ```

- [ ] **Step 1: 写失败测试**

`internal/store/reactions_test.go`：

```go
package store_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestReactions(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	a := mkUser(t, s, 1)
	b := mkUser(t, s, 2)
	pg := mkPage(t, s, "/p")
	c := insert(t, s, store.InsertCommentParams{PageID: pg.ID, UserID: a.ID})

	pageT := store.Target{Type: store.TargetPage, ID: pg.ID}
	cmtT := store.Target{Type: store.TargetComment, ID: c.ID}

	require.NoError(t, s.AddReaction(ctx, a.ID, pageT, "heart"))
	require.NoError(t, s.AddReaction(ctx, a.ID, pageT, "heart"), "重复添加幂等")
	require.NoError(t, s.AddReaction(ctx, b.ID, pageT, "heart"))
	require.NoError(t, s.AddReaction(ctx, a.ID, pageT, "rocket"))
	require.NoError(t, s.AddReaction(ctx, b.ID, cmtT, "+1"))

	sums, err := s.ReactionSummaries(ctx, []store.Target{pageT, cmtT, {Type: store.TargetComment, ID: 9999}})
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"heart": 2, "rocket": 1}, sums[pageT])
	assert.Equal(t, map[string]int{"+1": 1}, sums[cmtT])
	assert.Nil(t, sums[store.Target{Type: store.TargetComment, ID: 9999}])

	mine, err := s.ViewerReactions(ctx, a.ID, []store.Target{pageT, cmtT})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"heart", "rocket"}, mine[pageT])
	assert.Empty(t, mine[cmtT])

	require.NoError(t, s.RemoveReaction(ctx, a.ID, pageT, "heart"))
	require.NoError(t, s.RemoveReaction(ctx, a.ID, pageT, "heart"), "重复移除幂等")
	sums, err = s.ReactionSummaries(ctx, []store.Target{pageT})
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"heart": 1, "rocket": 1}, sums[pageT])

	empty, err := s.ReactionSummaries(ctx, nil)
	require.NoError(t, err)
	assert.Empty(t, empty)
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/store/ -run Reactions`
Expected: 编译错误

- [ ] **Step 3: 实现**

`internal/store/reactions.go`：

```go
package store

import "context"

type TargetType string

const (
	TargetPage    TargetType = "page"
	TargetComment TargetType = "comment"
)

// Target 是 reaction 的对象：页面或评论。
type Target struct {
	Type TargetType
	ID   int64
}

func (s *Store) AddReaction(ctx context.Context, userID int64, t Target, emoji string) error {
	_, err := s.db.Exec(ctx, `
		INSERT INTO reactions (user_id, target_type, target_id, emoji) VALUES ($1, $2, $3, $4)
		ON CONFLICT DO NOTHING`, userID, string(t.Type), t.ID, emoji)
	return err
}

func (s *Store) RemoveReaction(ctx context.Context, userID int64, t Target, emoji string) error {
	_, err := s.db.Exec(ctx, `
		DELETE FROM reactions WHERE user_id = $1 AND target_type = $2 AND target_id = $3 AND emoji = $4`,
		userID, string(t.Type), t.ID, emoji)
	return err
}

func groupTargets(targets []Target) map[TargetType][]int64 {
	g := map[TargetType][]int64{}
	for _, t := range targets {
		g[t.Type] = append(g[t.Type], t.ID)
	}
	return g
}

// ReactionSummaries 返回每个目标的 emoji → 人数；没有任何 reaction 的目标不出现在结果里。
func (s *Store) ReactionSummaries(ctx context.Context, targets []Target) (map[Target]map[string]int, error) {
	out := map[Target]map[string]int{}
	for typ, ids := range groupTargets(targets) {
		rows, err := s.db.Query(ctx, `
			SELECT target_id, emoji, COUNT(*)
			FROM reactions WHERE target_type = $1 AND target_id = ANY($2::bigint[])
			GROUP BY target_id, emoji`, string(typ), ids)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var emoji string
			var n int
			if err := rows.Scan(&id, &emoji, &n); err != nil {
				rows.Close()
				return nil, err
			}
			key := Target{Type: typ, ID: id}
			if out[key] == nil {
				out[key] = map[string]int{}
			}
			out[key][emoji] = n
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ViewerReactions 返回某用户在这些目标上点过的 emoji。
func (s *Store) ViewerReactions(ctx context.Context, userID int64, targets []Target) (map[Target][]string, error) {
	out := map[Target][]string{}
	for typ, ids := range groupTargets(targets) {
		rows, err := s.db.Query(ctx, `
			SELECT target_id, emoji FROM reactions
			WHERE user_id = $1 AND target_type = $2 AND target_id = ANY($3::bigint[])
			ORDER BY created_at`, userID, string(typ), ids)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var emoji string
			if err := rows.Scan(&id, &emoji); err != nil {
				rows.Close()
				return nil, err
			}
			key := Target{Type: typ, ID: id}
			out[key] = append(out[key], emoji)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/store/ -run Reactions`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add internal/store
git commit -m "feat(store): reactions 表读写与汇总"
```

---

### Task 11: 进程内限速器

**Files:**
- Create: `internal/ratelimit/ratelimit.go`
- Test: `internal/ratelimit/ratelimit_test.go`

**Interfaces:**
- Produces:
  ```go
  type Limiter struct{ /* ... */ }
  func New(limit int, window time.Duration) *Limiter         // 每 window 最多 limit 次，令牌桶平滑补充
  func (l *Limiter) Allow(key string) (ok bool, retryAfter time.Duration)
  ```

- [ ] **Step 1: 写失败测试**

`internal/ratelimit/ratelimit_test.go`：

```go
package ratelimit

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestLimiter_AllowAndRefill(t *testing.T) {
	now := time.Unix(0, 0)
	l := newWithClock(3, time.Minute, func() time.Time { return now })

	for i := 0; i < 3; i++ {
		ok, _ := l.Allow("a")
		assert.True(t, ok, "第 %d 次应放行", i+1)
	}
	ok, wait := l.Allow("a")
	assert.False(t, ok)
	assert.InDelta(t, 20, wait.Seconds(), 0.01, "3 次/分钟 → 补一个令牌要 20 秒")

	ok, _ = l.Allow("b")
	assert.True(t, ok, "不同 key 互不影响")

	now = now.Add(20 * time.Second)
	ok, _ = l.Allow("a")
	assert.True(t, ok, "20 秒后补回一个令牌")
	ok, _ = l.Allow("a")
	assert.False(t, ok)

	now = now.Add(10 * time.Minute)
	for i := 0; i < 3; i++ {
		ok, _ := l.Allow("a")
		assert.True(t, ok, "长时间后桶满，最多 3 个，不会超发")
	}
	ok, _ = l.Allow("a")
	assert.False(t, ok)
}

func TestLimiter_SweepsIdleBuckets(t *testing.T) {
	now := time.Unix(0, 0)
	l := newWithClock(1, time.Minute, func() time.Time { return now })
	l.Allow("idle")
	now = now.Add(2 * time.Minute)
	l.Allow("active")
	assert.NotContains(t, l.buckets, "idle")
	assert.Contains(t, l.buckets, "active")
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/ratelimit/`
Expected: 编译错误

- [ ] **Step 3: 实现**

`internal/ratelimit/ratelimit.go`：

```go
// Package ratelimit 提供按 key 的进程内令牌桶限速。单实例部署下足够。
package ratelimit

import (
	"sync"
	"time"
)

type Limiter struct {
	mu      sync.Mutex
	limit   float64
	refill  float64 // 每秒补充的令牌数
	window  time.Duration
	now     func() time.Time
	buckets map[string]*bucket
	swept   time.Time
}

type bucket struct {
	tokens  float64
	updated time.Time
}

// New 创建限速器：每 window 内每个 key 最多 limit 次。
func New(limit int, window time.Duration) *Limiter {
	return newWithClock(limit, window, time.Now)
}

func newWithClock(limit int, window time.Duration, now func() time.Time) *Limiter {
	return &Limiter{
		limit:   float64(limit),
		refill:  float64(limit) / window.Seconds(),
		window:  window,
		now:     now,
		buckets: map[string]*bucket{},
		swept:   now(),
	}
}

// Allow 消耗一个令牌；不够时返回 false 与建议等待时长。
func (l *Limiter) Allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	l.sweep(now)

	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{tokens: l.limit, updated: now}
		l.buckets[key] = b
	}
	elapsed := now.Sub(b.updated).Seconds()
	b.tokens = min(l.limit, b.tokens+elapsed*l.refill)
	b.updated = now

	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	wait := time.Duration((1 - b.tokens) / l.refill * float64(time.Second))
	return false, wait
}

// sweep 每个 window 清理一次长期不活跃的桶，避免 map 无限增长。
func (l *Limiter) sweep(now time.Time) {
	if now.Sub(l.swept) < l.window {
		return
	}
	for k, b := range l.buckets {
		if now.Sub(b.updated) >= l.window {
			delete(l.buckets, k)
		}
	}
	l.swept = now
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/ratelimit/`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add internal/ratelimit
git commit -m "feat(ratelimit): 进程内令牌桶"
```

---

### Task 12: 会话：token、cookie、Viewer、中间件、登出

**Files:**
- Create: `internal/auth/viewer.go`, `internal/auth/session.go`
- Test: `internal/auth/session_test.go`

**Interfaces:**
- Produces:
  ```go
  type Viewer struct { User *store.User; IsOwner bool }
  func (v *Viewer) LoggedIn() bool; func (v *Viewer) Banned() bool; func (v *Viewer) IsUser(id int64) bool
  func SetViewer(c *gin.Context, v *Viewer); func ViewerFrom(c *gin.Context) *Viewer   // 未设置时返回匿名 Viewer
  const CookieName = "bc_session"; const SessionTTL = 90 * 24 * time.Hour
  func NewToken() (string, error); func HashToken(raw string) []byte
  type Sessions struct { Now func() time.Time /* 可注入 */ }
  func NewSessions(st *store.Store, secure bool, ownerGitHubID int64) *Sessions
  func (s *Sessions) Issue(c *gin.Context, userID int64) error
  func (s *Sessions) Clear(c *gin.Context) error
  func (s *Sessions) Middleware() gin.HandlerFunc
  func (s *Sessions) LogoutHandler(c *gin.Context)   // 204
  ```

- [ ] **Step 1: 添加依赖**

```bash
go get github.com/gin-gonic/gin@latest
```

- [ ] **Step 2: 写失败测试**

`internal/auth/session_test.go`：

```go
package auth_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func newEngine(t *testing.T, s *auth.Sessions) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(s.Middleware())
	r.GET("/whoami", func(c *gin.Context) {
		v := auth.ViewerFrom(c)
		if !v.LoggedIn() {
			c.JSON(200, gin.H{"user": nil})
			return
		}
		c.JSON(200, gin.H{"user": v.User.Login, "owner": v.IsOwner})
	})
	r.POST("/login/:id", func(c *gin.Context) {
		id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
		require.NoError(t, s.Issue(c, id))
		c.Status(204)
	})
	r.POST("/logout", s.LogoutHandler)
	return r
}

func cookieNamed(w *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, ck := range w.Result().Cookies() {
		if ck.Name == name {
			return ck
		}
	}
	return nil
}

func mkUser(t *testing.T, s *store.Store, githubID int64, login string) *store.User {
	t.Helper()
	u, err := s.UpsertUserFromOAuth(context.Background(), store.UpsertUserParams{GitHubID: githubID, Login: login, AvatarURL: "https://a/" + login})
	require.NoError(t, err)
	return u
}

func TestSessions_IssueAndResolve(t *testing.T) {
	st := storetest.Open(t)
	sessions := auth.NewSessions(st, false, 999)
	r := newEngine(t, sessions)
	u := mkUser(t, st, 1, "alice")

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/login/"+strconv.FormatInt(u.ID, 10), nil))
	require.Equal(t, 204, w.Code)
	ck := cookieNamed(w, auth.CookieName)
	require.NotNil(t, ck)
	assert.True(t, ck.HttpOnly)
	assert.Equal(t, http.SameSiteLaxMode, ck.SameSite)
	assert.Equal(t, "/", ck.Path)
	assert.Empty(t, ck.Domain, "host-only")
	assert.Equal(t, int(auth.SessionTTL.Seconds()), ck.MaxAge)
	assert.False(t, ck.Secure, "测试里 secure=false")

	req := httptest.NewRequest("GET", "/whoami", nil)
	req.AddCookie(ck)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.JSONEq(t, `{"user":"alice","owner":false}`, w.Body.String())
	assert.Nil(t, cookieNamed(w, auth.CookieName), "刚签发的会话不该立刻续期")

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/whoami", nil))
	assert.JSONEq(t, `{"user":null}`, w.Body.String())
}

func TestSessions_OwnerDetection(t *testing.T) {
	st := storetest.Open(t)
	sessions := auth.NewSessions(st, false, 42)
	r := newEngine(t, sessions)
	u := mkUser(t, st, 42, "owner")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/login/"+strconv.FormatInt(u.ID, 10), nil))
	ck := cookieNamed(w, auth.CookieName)
	req := httptest.NewRequest("GET", "/whoami", nil)
	req.AddCookie(ck)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.JSONEq(t, `{"user":"owner","owner":true}`, w.Body.String())
}

func TestSessions_ExpiredClearsCookie(t *testing.T) {
	st := storetest.Open(t)
	sessions := auth.NewSessions(st, false, 999)
	r := newEngine(t, sessions)
	u := mkUser(t, st, 1, "alice")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/login/"+strconv.FormatInt(u.ID, 10), nil))
	ck := cookieNamed(w, auth.CookieName)

	sessions.Now = func() time.Time { return time.Now().Add(91 * 24 * time.Hour) }
	req := httptest.NewRequest("GET", "/whoami", nil)
	req.AddCookie(ck)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.JSONEq(t, `{"user":null}`, w.Body.String())
	cleared := cookieNamed(w, auth.CookieName)
	require.NotNil(t, cleared)
	assert.Less(t, cleared.MaxAge, 0, "过期会话应清 cookie")
}

func TestSessions_SlidingRenewal(t *testing.T) {
	st := storetest.Open(t)
	sessions := auth.NewSessions(st, false, 999)
	r := newEngine(t, sessions)
	u := mkUser(t, st, 1, "alice")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/login/"+strconv.FormatInt(u.ID, 10), nil))
	ck := cookieNamed(w, auth.CookieName)

	later := time.Now().Add(2 * 24 * time.Hour)
	sessions.Now = func() time.Time { return later }
	req := httptest.NewRequest("GET", "/whoami", nil)
	req.AddCookie(ck)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.JSONEq(t, `{"user":"alice","owner":false}`, w.Body.String())
	renewed := cookieNamed(w, auth.CookieName)
	require.NotNil(t, renewed, "超过一天应续期并重发 cookie")
	assert.Equal(t, ck.Value, renewed.Value)

	sess, _, err := st.GetSession(context.Background(), auth.HashToken(ck.Value), later)
	require.NoError(t, err)
	assert.WithinDuration(t, later.Add(auth.SessionTTL), sess.ExpiresAt, time.Minute)
}

func TestSessions_Logout(t *testing.T) {
	st := storetest.Open(t)
	sessions := auth.NewSessions(st, false, 999)
	r := newEngine(t, sessions)
	u := mkUser(t, st, 1, "alice")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/login/"+strconv.FormatInt(u.ID, 10), nil))
	ck := cookieNamed(w, auth.CookieName)

	req := httptest.NewRequest("POST", "/logout", nil)
	req.AddCookie(ck)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, 204, w.Code)
	assert.Less(t, cookieNamed(w, auth.CookieName).MaxAge, 0)

	_, _, err := st.GetSession(context.Background(), auth.HashToken(ck.Value), time.Now())
	assert.True(t, errors.Is(err, apperr.ErrNotFound))
}
```

- [ ] **Step 3: 跑测试确认失败**

Run: `go test ./internal/auth/`
Expected: 编译错误

- [ ] **Step 4: 实现**

`internal/auth/viewer.go`：

```go
// Package auth 负责 GitHub OAuth 登录与服务端会话。
package auth

import (
	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/store"
)

// Viewer 是当前请求的访问者；匿名时 User 为 nil。
type Viewer struct {
	User    *store.User
	IsOwner bool
}

func (v *Viewer) LoggedIn() bool        { return v != nil && v.User != nil }
func (v *Viewer) Banned() bool          { return v.LoggedIn() && v.User.Banned() }
func (v *Viewer) IsUser(id int64) bool  { return v.LoggedIn() && v.User.ID == id }

const viewerKey = "auth.viewer"

func SetViewer(c *gin.Context, v *Viewer) { c.Set(viewerKey, v) }

// ViewerFrom 取当前 Viewer；中间件未运行时返回匿名。
func ViewerFrom(c *gin.Context) *Viewer {
	if v, ok := c.Get(viewerKey); ok {
		if vv, ok := v.(*Viewer); ok && vv != nil {
			return vv
		}
	}
	return &Viewer{}
}
```

`internal/auth/session.go`：

```go
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store"
)

const (
	CookieName    = "bc_session"
	SessionTTL    = 90 * 24 * time.Hour
	renewInterval = 24 * time.Hour // 距上次续期超过这么久才再续，避免每个请求都写库
)

type Sessions struct {
	store         *store.Store
	secure        bool
	ownerGitHubID int64
	Now           func() time.Time
}

func NewSessions(st *store.Store, secure bool, ownerGitHubID int64) *Sessions {
	return &Sessions{store: st, secure: secure, ownerGitHubID: ownerGitHubID, Now: time.Now}
}

// NewToken 生成 32 字节随机 token 的 base64url 表示。
func NewToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// HashToken 返回库里存的 SHA-256。
func HashToken(raw string) []byte {
	h := sha256.Sum256([]byte(raw))
	return h[:]
}

// Issue 为用户创建会话并写 cookie。
func (s *Sessions) Issue(c *gin.Context, userID int64) error {
	raw, err := NewToken()
	if err != nil {
		return err
	}
	if err := s.store.CreateSession(c.Request.Context(), HashToken(raw), userID, s.Now().Add(SessionTTL)); err != nil {
		return err
	}
	s.setCookie(c, raw, int(SessionTTL.Seconds()))
	return nil
}

// Clear 删除当前会话并清 cookie。
func (s *Sessions) Clear(c *gin.Context) error {
	var err error
	if raw, cerr := c.Cookie(CookieName); cerr == nil && raw != "" {
		err = s.store.DeleteSession(c.Request.Context(), HashToken(raw))
	}
	s.setCookie(c, "", -1)
	return err
}

func (s *Sessions) setCookie(c *gin.Context, value string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     CookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   s.secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// Middleware 解析会话 cookie，把 Viewer 放进 context。匿名、过期都放行，只是 Viewer 为空。
func (s *Sessions) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		raw, err := c.Cookie(CookieName)
		if err != nil || raw == "" {
			SetViewer(c, &Viewer{})
			c.Next()
			return
		}
		hash := HashToken(raw)
		now := s.Now()
		sess, user, err := s.store.GetSession(c.Request.Context(), hash, now)
		if err != nil {
			if errors.Is(err, apperr.ErrNotFound) {
				s.setCookie(c, "", -1)
				SetViewer(c, &Viewer{})
				c.Next()
				return
			}
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": gin.H{"code": "internal", "message": "会话读取失败"}})
			return
		}
		if sess.ExpiresAt.Sub(now) < SessionTTL-renewInterval {
			if err := s.store.ExtendSession(c.Request.Context(), hash, now.Add(SessionTTL)); err == nil {
				s.setCookie(c, raw, int(SessionTTL.Seconds()))
			}
		}
		SetViewer(c, &Viewer{User: user, IsOwner: user.GitHubID == s.ownerGitHubID})
		c.Next()
	}
}

// LogoutHandler 处理 POST /auth/logout。
func (s *Sessions) LogoutHandler(c *gin.Context) {
	if err := s.Clear(c); err != nil {
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": gin.H{"code": "internal", "message": "退出失败"}})
		return
	}
	c.Status(http.StatusNoContent)
}
```

- [ ] **Step 5: 跑测试确认通过**

Run: `go test ./internal/auth/`
Expected: PASS

- [ ] **Step 6: 提交**

```bash
git add internal/auth go.mod go.sum
git commit -m "feat(auth): 服务端会话、cookie 与 Viewer 中间件"
```

---

### Task 13: GitHub OAuth 登录

**Files:**
- Create: `internal/auth/state.go`, `internal/auth/github.go`
- Test: `internal/auth/github_test.go`

**Interfaces:**
- Produces:
  ```go
  type GitHubConfig struct { ClientID, ClientSecret, BaseURL, APIBaseURL, PublicURL, SiteOrigin string; Secret []byte; CookieSecure bool }
  type GitHub struct { Client *http.Client; Now func() time.Time /* 可注入 */ }
  func NewGitHub(cfg GitHubConfig, st *store.Store, sessions *Sessions) *GitHub
  func (g *GitHub) Login(c *gin.Context)     // GET /auth/github/login?return_to=
  func (g *GitHub) Callback(c *gin.Context)  // GET /auth/github/callback
  ```

- [ ] **Step 1: 添加依赖**

```bash
go get golang.org/x/oauth2@latest
```

- [ ] **Step 2: 写失败测试**

`internal/auth/github_test.go`：

```go
package auth_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func fakeGitHub(t *testing.T) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		assert.NoError(t, r.ParseForm()) // handler 跑在 server goroutine 里，不能用 require
		if r.Form.Get("code") != "good-code" {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"bad_verification_code"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"access_token":"tok-123","token_type":"bearer","scope":"user:email"}`)
	})
	mux.HandleFunc("/user", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer tok-123", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":4242,"login":"octo","name":"Octo Cat","avatar_url":"https://a/octo"}`)
	})
	mux.HandleFunc("/user/emails", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"email":"secondary@x.com","primary":false,"verified":true},{"email":"octo@x.com","primary":true,"verified":true}]`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

type oauthEnv struct {
	store  *store.Store
	router *gin.Engine
	gh     *httptest.Server
}

func newOAuthEnv(t *testing.T) *oauthEnv {
	st := storetest.Open(t)
	gh := fakeGitHub(t)
	sessions := auth.NewSessions(st, false, 4242)
	g := auth.NewGitHub(auth.GitHubConfig{
		ClientID: "cid", ClientSecret: "csec",
		BaseURL: gh.URL, APIBaseURL: gh.URL,
		PublicURL: "https://comment.example.com", SiteOrigin: "https://blog.example.com",
		Secret: []byte(strings.Repeat("k", 32)),
	}, st, sessions)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/auth/github/login", g.Login)
	r.GET("/auth/github/callback", g.Callback)
	return &oauthEnv{store: st, router: r, gh: gh}
}

// startLogin 发起登录，返回 GitHub 授权 URL 的 query 与 state cookie。
func (e *oauthEnv) startLogin(t *testing.T, returnTo string) (url.Values, *http.Cookie) {
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, httptest.NewRequest("GET", "/auth/github/login?return_to="+url.QueryEscape(returnTo), nil))
	require.Equal(t, http.StatusFound, w.Code)
	loc, err := url.Parse(w.Header().Get("Location"))
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(loc.String(), e.gh.URL+"/login/oauth/authorize"))
	ck := cookieNamed(w, "oauth_state")
	require.NotNil(t, ck)
	assert.True(t, ck.HttpOnly)
	return loc.Query(), ck
}

func (e *oauthEnv) callback(t *testing.T, code, state string, ck *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/auth/github/callback?code="+code+"&state="+state, nil)
	if ck != nil {
		req.AddCookie(ck)
	}
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	return w
}

func TestGitHub_FullFlow(t *testing.T) {
	e := newOAuthEnv(t)
	q, ck := e.startLogin(t, "https://blog.example.com/post#comment")
	assert.Equal(t, "user:email", q.Get("scope"))
	assert.Equal(t, "https://comment.example.com/auth/github/callback", q.Get("redirect_uri"))
	assert.Equal(t, "cid", q.Get("client_id"))
	require.NotEmpty(t, q.Get("state"))

	w := e.callback(t, "good-code", q.Get("state"), ck)
	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "https://blog.example.com/post#comment", w.Header().Get("Location"))

	sess := cookieNamed(w, auth.CookieName)
	require.NotNil(t, sess)
	cleared := cookieNamed(w, "oauth_state")
	require.NotNil(t, cleared)
	assert.Less(t, cleared.MaxAge, 0, "state cookie 用完即清")

	_, user, err := e.store.GetSession(context.Background(), auth.HashToken(sess.Value), time.Now())
	require.NoError(t, err)
	assert.Equal(t, int64(4242), user.GitHubID)
	assert.Equal(t, "octo", user.Login)
	assert.Equal(t, "Octo Cat", user.Name)
	require.NotNil(t, user.Email)
	assert.Equal(t, "octo@x.com", *user.Email, "取 primary && verified")
}

func TestGitHub_ReturnToOutsideSiteFallsBack(t *testing.T) {
	e := newOAuthEnv(t)
	q, ck := e.startLogin(t, "https://evil.example.com/")
	w := e.callback(t, "good-code", q.Get("state"), ck)
	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "https://blog.example.com/", w.Header().Get("Location"))
}

func TestGitHub_StateMismatch(t *testing.T) {
	e := newOAuthEnv(t)
	_, ck := e.startLogin(t, "https://blog.example.com/p")
	w := e.callback(t, "good-code", "wrong", ck)
	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "https://blog.example.com/p?comment_login=failed", w.Header().Get("Location"))
	assert.Nil(t, cookieNamed(w, auth.CookieName))
}

func TestGitHub_MissingStateCookie(t *testing.T) {
	e := newOAuthEnv(t)
	q, _ := e.startLogin(t, "https://blog.example.com/p")
	w := e.callback(t, "good-code", q.Get("state"), nil)
	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "https://blog.example.com/?comment_login=failed", w.Header().Get("Location"))
}

func TestGitHub_BadCode(t *testing.T) {
	e := newOAuthEnv(t)
	q, ck := e.startLogin(t, "https://blog.example.com/p")
	w := e.callback(t, "bad-code", q.Get("state"), ck)
	assert.Equal(t, "https://blog.example.com/p?comment_login=failed", w.Header().Get("Location"))
}

func TestGitHub_LoginRateLimited(t *testing.T) {
	e := newOAuthEnv(t)
	var last *httptest.ResponseRecorder
	for i := 0; i < 11; i++ {
		last = httptest.NewRecorder()
		e.router.ServeHTTP(last, httptest.NewRequest("GET", "/auth/github/login", nil))
	}
	assert.Equal(t, http.StatusTooManyRequests, last.Code)
	assert.NotEmpty(t, last.Header().Get("Retry-After"))
}
```

- [ ] **Step 3: 跑测试确认失败**

Run: `go test ./internal/auth/ -run GitHub`
Expected: 编译错误

- [ ] **Step 4: 实现**

`internal/auth/state.go`：

```go
package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// oauthState 放在签名 cookie 里，随 OAuth 往返。
type oauthState struct {
	State    string `json:"s"`
	ReturnTo string `json:"r"`
	Exp      int64  `json:"e"`
}

// stateKey 从 SESSION_SECRET 派生专用密钥，和别的签名用途隔离。
func stateKey(secret []byte) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte("oauth-state"))
	return m.Sum(nil)
}

func signState(secret []byte, st oauthState) (string, error) {
	payload, err := json.Marshal(st)
	if err != nil {
		return "", err
	}
	p := base64.RawURLEncoding.EncodeToString(payload)
	m := hmac.New(sha256.New, stateKey(secret))
	m.Write([]byte(p))
	return p + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil)), nil
}

func verifyState(secret []byte, cookie string, now time.Time) (*oauthState, error) {
	p, sig, ok := strings.Cut(cookie, ".")
	if !ok {
		return nil, errors.New("state cookie 格式错误")
	}
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return nil, errors.New("state 签名不可解码")
	}
	m := hmac.New(sha256.New, stateKey(secret))
	m.Write([]byte(p))
	if !hmac.Equal(got, m.Sum(nil)) {
		return nil, errors.New("state 签名不匹配")
	}
	payload, err := base64.RawURLEncoding.DecodeString(p)
	if err != nil {
		return nil, errors.New("state 载荷不可解码")
	}
	var st oauthState
	if err := json.Unmarshal(payload, &st); err != nil {
		return nil, err
	}
	if now.Unix() > st.Exp {
		return nil, errors.New("state 已过期")
	}
	return &st, nil
}
```

`internal/auth/github.go`：

```go
package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/oauth2"

	"github.com/senshinya/blog-comment/internal/ratelimit"
	"github.com/senshinya/blog-comment/internal/store"
)

const (
	stateCookieName = "oauth_state"
	stateTTL        = 10 * time.Minute
)

type GitHubConfig struct {
	ClientID     string
	ClientSecret string
	BaseURL      string // 默认 https://github.com；测试指向伪造服务
	APIBaseURL   string // 默认 https://api.github.com
	PublicURL    string
	SiteOrigin   string
	Secret       []byte
	CookieSecure bool
}

type GitHub struct {
	oauth      *oauth2.Config
	apiBase    string
	siteOrigin string
	secret     []byte
	secure     bool
	sessions   *Sessions
	store      *store.Store
	limiter    *ratelimit.Limiter
	Client     *http.Client
	Now        func() time.Time
}

func NewGitHub(cfg GitHubConfig, st *store.Store, sessions *Sessions) *GitHub {
	return &GitHub{
		oauth: &oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			Scopes:       []string{"user:email"},
			RedirectURL:  cfg.PublicURL + "/auth/github/callback",
			Endpoint: oauth2.Endpoint{
				AuthURL:  cfg.BaseURL + "/login/oauth/authorize",
				TokenURL: cfg.BaseURL + "/login/oauth/access_token",
			},
		},
		apiBase:    cfg.APIBaseURL,
		siteOrigin: cfg.SiteOrigin,
		secret:     cfg.Secret,
		secure:     cfg.CookieSecure,
		sessions:   sessions,
		store:      st,
		limiter:    ratelimit.New(10, time.Minute),
		Client:     &http.Client{Timeout: 10 * time.Second},
		Now:        time.Now,
	}
}

// safeReturnTo 只接受博客站内地址，否则回落到站点首页。
func (g *GitHub) safeReturnTo(raw string) string {
	if raw == g.siteOrigin || strings.HasPrefix(raw, g.siteOrigin+"/") {
		return raw
	}
	return g.siteOrigin + "/"
}

// Login 处理 GET /auth/github/login?return_to=
func (g *GitHub) Login(c *gin.Context) {
	if ok, wait := g.limiter.Allow(c.ClientIP()); !ok {
		c.Header("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": gin.H{"code": "rate_limited", "message": "登录请求过于频繁"}})
		return
	}
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": gin.H{"code": "internal", "message": "生成 state 失败"}})
		return
	}
	state := hex.EncodeToString(buf)
	signed, err := signState(g.secret, oauthState{
		State:    state,
		ReturnTo: g.safeReturnTo(c.Query("return_to")),
		Exp:      g.Now().Add(stateTTL).Unix(),
	})
	if err != nil {
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": gin.H{"code": "internal", "message": "签名 state 失败"}})
		return
	}
	g.setStateCookie(c, signed, int(stateTTL.Seconds()))
	c.Redirect(http.StatusFound, g.oauth.AuthCodeURL(state))
}

func (g *GitHub) setStateCookie(c *gin.Context, value string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     stateCookieName,
		Value:    value,
		Path:     "/auth/github",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   g.secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// Callback 处理 GET /auth/github/callback?code=&state=
func (g *GitHub) Callback(c *gin.Context) {
	returnTo := g.siteOrigin + "/"
	fail := func(reason string, err error) {
		slog.Warn("GitHub 登录失败", "reason", reason, "err", err)
		c.Redirect(http.StatusSeeOther, withQuery(returnTo, "comment_login", "failed"))
	}

	cookie, err := c.Cookie(stateCookieName)
	if err != nil || cookie == "" {
		fail("缺少 state cookie", err)
		return
	}
	g.setStateCookie(c, "", -1)

	st, err := verifyState(g.secret, cookie, g.Now())
	if err != nil {
		fail("state 校验失败", err)
		return
	}
	returnTo = st.ReturnTo
	if c.Query("state") != st.State {
		fail("state 不匹配", nil)
		return
	}
	code := c.Query("code")
	if code == "" {
		fail("缺少 code", nil)
		return
	}

	ctx := context.WithValue(c.Request.Context(), oauth2.HTTPClient, g.Client)
	tok, err := g.oauth.Exchange(ctx, code)
	if err != nil {
		fail("换取 token 失败", err)
		return
	}
	gu, err := g.fetchUser(ctx, tok.AccessToken)
	if err != nil {
		fail("读取用户资料失败", err)
		return
	}
	email, err := g.fetchPrimaryEmail(ctx, tok.AccessToken)
	if err != nil {
		slog.Warn("读取 GitHub 邮箱失败，继续登录", "err", err)
	}

	name := ""
	if gu.Name != nil {
		name = *gu.Name
	}
	user, err := g.store.UpsertUserFromOAuth(c.Request.Context(), store.UpsertUserParams{
		GitHubID: gu.ID, Login: gu.Login, Name: name, AvatarURL: gu.AvatarURL, Email: email,
	})
	if err != nil {
		fail("写入用户失败", err)
		return
	}
	if err := g.sessions.Issue(c, user.ID); err != nil {
		fail("创建会话失败", err)
		return
	}
	c.Redirect(http.StatusSeeOther, returnTo)
}

type githubUser struct {
	ID        int64   `json:"id"`
	Login     string  `json:"login"`
	Name      *string `json:"name"`
	AvatarURL string  `json:"avatar_url"`
}

type githubEmail struct {
	Email    string `json:"email"`
	Primary  bool   `json:"primary"`
	Verified bool   `json:"verified"`
}

func (g *GitHub) getJSON(ctx context.Context, token, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.apiBase+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := g.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub %s 返回 %s", path, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (g *GitHub) fetchUser(ctx context.Context, token string) (*githubUser, error) {
	var u githubUser
	if err := g.getJSON(ctx, token, "/user", &u); err != nil {
		return nil, err
	}
	if u.ID == 0 || u.Login == "" {
		return nil, fmt.Errorf("GitHub 用户资料不完整")
	}
	return &u, nil
}

// fetchPrimaryEmail 取 primary && verified 的邮箱；没有则任一 verified；都没有返回 nil。
func (g *GitHub) fetchPrimaryEmail(ctx context.Context, token string) (*string, error) {
	var emails []githubEmail
	if err := g.getJSON(ctx, token, "/user/emails", &emails); err != nil {
		return nil, err
	}
	var verified *string
	for i := range emails {
		e := emails[i]
		if !e.Verified {
			continue
		}
		if e.Primary {
			return &e.Email, nil
		}
		if verified == nil {
			verified = &e.Email
		}
	}
	return verified, nil
}

func withQuery(rawURL, key, value string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	q := u.Query()
	q.Set(key, value)
	u.RawQuery = q.Encode()
	return u.String()
}
```

- [ ] **Step 5: 跑测试确认通过**

Run: `go test ./internal/auth/`
Expected: PASS

- [ ] **Step 6: 提交**

```bash
git add internal/auth go.mod go.sum
git commit -m "feat(auth): GitHub OAuth 登录流程"
```

---

### Task 14: HTTP 骨架：错误映射、中间件、路由、healthz

**Files:**
- Create: `internal/httpapi/errors.go`, `internal/httpapi/middleware.go`, `internal/httpapi/server.go`
- Test: `internal/httpapi/helpers_test.go`, `internal/httpapi/errors_test.go`, `internal/httpapi/server_test.go`

**Interfaces:**
- Produces:
  ```go
  type Deps struct { Cfg *config.Config; Store *store.Store; Sessions *auth.Sessions; GitHub *auth.GitHub; Log *slog.Logger; Version string }
  func NewRouter(d Deps) *gin.Engine
  func registerAPI(api *gin.RouterGroup, d Deps)       // 后续任务往里加路由
  func writeError(c *gin.Context, err error)           // 领域错误 → 状态码 + JSON，并 Abort
  func RequestID() / Logger(log) / SecurityHeaders() / CORS(siteOrigin) / CheckOrigin(siteOrigin) / MaxBody(n) / RequireLogin() / RequireNotBanned() / RequireOwner() gin.HandlerFunc
  // 测试辅助：newTestEnv(t) *testEnv；(e *testEnv).do(method, path, body, cookies...)；(e *testEnv).loginAs(githubID, login)；decodeJSON[T](t, w)；errCode(t, w)
  ```

- [ ] **Step 1: 写测试辅助与失败测试**

`internal/httpapi/helpers_test.go`：

```go
package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/config"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

type testEnv struct {
	t        *testing.T
	router   *gin.Engine
	store    *store.Store
	cfg      *config.Config
	sessions *auth.Sessions
}

func testConfig() *config.Config {
	return &config.Config{
		SiteOrigin:       "https://blog.example.com",
		PublicURL:        "https://comment.example.com",
		OwnerGitHubID:    1000,
		SessionSecret:    []byte(strings.Repeat("s", 32)),
		Env:              "production",
		GitHubBaseURL:    "http://github.invalid",
		GitHubAPIBaseURL: "http://api.github.invalid",
	}
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	st := storetest.Open(t)
	cfg := testConfig()
	sessions := auth.NewSessions(st, false, cfg.OwnerGitHubID)
	gh := auth.NewGitHub(auth.GitHubConfig{
		ClientID: "id", ClientSecret: "secret",
		BaseURL: cfg.GitHubBaseURL, APIBaseURL: cfg.GitHubAPIBaseURL,
		PublicURL: cfg.PublicURL, SiteOrigin: cfg.SiteOrigin, Secret: cfg.SessionSecret,
	}, st, sessions)
	r := NewRouter(Deps{
		Cfg: cfg, Store: st, Sessions: sessions, GitHub: gh,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Version: "test",
	})
	return &testEnv{t: t, router: r, store: st, cfg: cfg, sessions: sessions}
}

// do 发请求：非 GET 自动带 Origin；body 非 nil 时 JSON 编码并设 Content-Type。
func (e *testEnv) do(method, path string, body any, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		require.NoError(e.t, err)
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method != http.MethodGet {
		req.Header.Set("Origin", e.cfg.SiteOrigin)
	}
	for _, ck := range cookies {
		req.AddCookie(ck)
	}
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	return w
}

// loginAs 直接造用户与会话，返回会话 cookie。githubID == cfg.OwnerGitHubID 即博主。
func (e *testEnv) loginAs(githubID int64, login string) (*store.User, *http.Cookie) {
	e.t.Helper()
	ctx := context.Background()
	u, err := e.store.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: githubID, Login: login, Name: login, AvatarURL: "https://a/" + login})
	require.NoError(e.t, err)
	raw, err := auth.NewToken()
	require.NoError(e.t, err)
	require.NoError(e.t, e.store.CreateSession(ctx, auth.HashToken(raw), u.ID, time.Now().Add(time.Hour)))
	return u, &http.Cookie{Name: auth.CookieName, Value: raw}
}

func decodeJSON[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v), w.Body.String())
	return v
}

func errCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	return decodeJSON[errorBody](t, w).Error.Code
}
```

`internal/httpapi/errors_test.go`（纯单元，不需要数据库）：

```go
package httpapi

import (
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"

	"github.com/senshinya/blog-comment/internal/apperr"
)

func TestWriteError_Mapping(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{apperr.Invalid("key", "bad"), 400, "validation"},
		{&apperr.RateLimited{RetryAfter: 9 * time.Second}, 429, "rate_limited"},
		{apperr.ErrUnauthorized, 401, "unauthorized"},
		{apperr.ErrBanned, 403, "banned"},
		{apperr.ErrForbidden, 403, "forbidden"},
		{apperr.ErrNotFound, 404, "not_found"},
		{errors.New("boom"), 500, "internal"},
	}
	for _, tc := range cases {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/x", nil)
		c.Set(requestIDKey, "rid-1")
		writeError(c, tc.err)
		assert.Equal(t, tc.status, w.Code, tc.code)
		body := decodeJSON[errorBody](t, w)
		assert.Equal(t, tc.code, body.Error.Code)
		assert.True(t, c.IsAborted())
		switch tc.code {
		case "rate_limited":
			assert.Equal(t, "9", w.Header().Get("Retry-After"))
			assert.Equal(t, 9, *body.Error.RetryAfter)
		case "internal":
			assert.Equal(t, "rid-1", body.Error.RequestID)
			assert.NotContains(t, body.Error.Message, "boom", "内部错误细节不外泄")
		}
	}
}
```

`internal/httpapi/server_test.go`：

```go
package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/auth"
)

func TestHealthz(t *testing.T) {
	e := newTestEnv(t)
	w := e.do(http.MethodGet, "/healthz", nil)
	require.Equal(t, 200, w.Code)
	body := decodeJSON[map[string]string](t, w)
	assert.Equal(t, "ok", body["status"])
	assert.Equal(t, "test", body["version"])
	assert.NotEmpty(t, w.Header().Get("X-Request-ID"))
	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	assert.Equal(t, "strict-origin-when-cross-origin", w.Header().Get("Referrer-Policy"))
}

func TestRequestID_Echoed(t *testing.T) {
	e := newTestEnv(t)
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("X-Request-ID", "abc-123")
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	assert.Equal(t, "abc-123", w.Header().Get("X-Request-ID"))
}

func TestCORS_PreflightAndHeaders(t *testing.T) {
	e := newTestEnv(t)

	req := httptest.NewRequest(http.MethodOptions, "/api/me", nil)
	req.Header.Set("Origin", e.cfg.SiteOrigin)
	req.Header.Set("Access-Control-Request-Method", "PATCH")
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	assert.Equal(t, 204, w.Code)
	assert.Equal(t, e.cfg.SiteOrigin, w.Header().Get("Access-Control-Allow-Origin"))
	assert.Equal(t, "true", w.Header().Get("Access-Control-Allow-Credentials"))
	assert.Contains(t, w.Header().Get("Access-Control-Allow-Methods"), "PATCH")
	assert.Equal(t, "Content-Type", w.Header().Get("Access-Control-Allow-Headers"))
	assert.Equal(t, "86400", w.Header().Get("Access-Control-Max-Age"))

	req = httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("Origin", "https://evil.example.com")
	w = httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"), "非白名单 Origin 不给 CORS 头")
}

func TestCheckOrigin_OnLogout(t *testing.T) {
	e := newTestEnv(t)
	_, ck := e.loginAs(1, "alice")

	// 没有 Origin → 403
	req := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	req.AddCookie(ck)
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	assert.Equal(t, 403, w.Code)
	assert.Equal(t, "forbidden", errCode(t, w))

	// Origin 正确但带了非 JSON 的 body → 403
	req = httptest.NewRequest(http.MethodPost, "/auth/logout", strings.NewReader("a=b"))
	req.Header.Set("Origin", e.cfg.SiteOrigin)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(ck)
	w = httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	assert.Equal(t, 403, w.Code)

	// 正常退出
	w = e.do(http.MethodPost, "/auth/logout", nil, ck)
	require.Equal(t, 204, w.Code)
	_, _, err := e.store.GetSession(context.Background(), auth.HashToken(ck.Value), time.Now())
	assert.True(t, errors.Is(err, apperr.ErrNotFound))
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/httpapi/`
Expected: 编译错误

- [ ] **Step 3: 实现**

`internal/httpapi/errors.go`：

```go
// Package httpapi 是 HTTP 层：路由、中间件、编解码、错误映射。不含业务规则。
package httpapi

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/apperr"
)

type errorDetail struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	RetryAfter *int   `json:"retry_after,omitempty"`
	RequestID  string `json:"request_id,omitempty"`
}

type errorBody struct {
	Error errorDetail `json:"error"`
}

// writeError 把领域错误映射成状态码与错误体，并中止后续 handler。
func writeError(c *gin.Context, err error) {
	var (
		rl *apperr.RateLimited
		v  *apperr.Validation
	)
	status, code, msg := http.StatusInternalServerError, "internal", "服务器内部错误"
	var retry *int

	switch {
	case errors.As(err, &v):
		status, code, msg = http.StatusBadRequest, "validation", v.Error()
	case errors.As(err, &rl):
		s := rl.RetryAfterSeconds()
		retry = &s
		c.Header("Retry-After", strconv.Itoa(s))
		status, code, msg = http.StatusTooManyRequests, "rate_limited", rl.Error()
	case errors.Is(err, apperr.ErrUnauthorized):
		status, code, msg = http.StatusUnauthorized, "unauthorized", err.Error()
	case errors.Is(err, apperr.ErrBanned):
		status, code, msg = http.StatusForbidden, "banned", err.Error()
	case errors.Is(err, apperr.ErrForbidden):
		status, code, msg = http.StatusForbidden, "forbidden", err.Error()
	case errors.Is(err, apperr.ErrNotFound):
		status, code, msg = http.StatusNotFound, "not_found", err.Error()
	}

	body := errorBody{Error: errorDetail{Code: code, Message: msg, RetryAfter: retry}}
	if status == http.StatusInternalServerError {
		body.Error.RequestID = requestID(c)
		slog.Error("请求处理失败", "err", err, "request_id", body.Error.RequestID, "method", c.Request.Method, "path", c.Request.URL.Path)
	}
	c.AbortWithStatusJSON(status, body)
}
```

`internal/httpapi/middleware.go`：

```go
package httpapi

import (
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/auth"
)

const requestIDKey = "request_id"

// RequestID 接受或生成 X-Request-ID，并回写到响应头。
func RequestID() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.GetHeader("X-Request-ID")
		if id == "" || len(id) > 64 {
			b := make([]byte, 8)
			_, _ = rand.Read(b)
			id = hex.EncodeToString(b)
		}
		c.Set(requestIDKey, id)
		c.Header("X-Request-ID", id)
		c.Next()
	}
}

func requestID(c *gin.Context) string { return c.GetString(requestIDKey) }

// Logger 每个请求一行 JSON 日志。
func Logger(log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		attrs := []any{
			"method", c.Request.Method,
			"path", c.Request.URL.Path,
			"status", c.Writer.Status(),
			"duration_ms", time.Since(start).Milliseconds(),
			"request_id", requestID(c),
		}
		if v := auth.ViewerFrom(c); v.LoggedIn() {
			attrs = append(attrs, "user_id", v.User.ID)
		}
		log.Info("request", attrs...)
	}
}

func SecurityHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Referrer-Policy", "strict-origin-when-cross-origin")
		c.Next()
	}
}

// CORS 只放行 siteOrigin 并允许携带 cookie；其他 Origin 不加任何 CORS 头。
// 预检请求在此直接返回 204。
func CORS(siteOrigin string) gin.HandlerFunc {
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if origin == siteOrigin {
			h := c.Writer.Header()
			h.Set("Access-Control-Allow-Origin", siteOrigin)
			h.Set("Access-Control-Allow-Credentials", "true")
			h.Add("Vary", "Origin")
			if c.Request.Method == http.MethodOptions {
				h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE")
				h.Set("Access-Control-Allow-Headers", "Content-Type")
				h.Set("Access-Control-Max-Age", "86400")
				c.AbortWithStatus(http.StatusNoContent)
				return
			}
		} else if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

// CheckOrigin：非 GET/HEAD/OPTIONS 必须 Origin == siteOrigin；带 body 的必须是 application/json。
func CheckOrigin(siteOrigin string) gin.HandlerFunc {
	return func(c *gin.Context) {
		switch c.Request.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			c.Next()
			return
		}
		if c.GetHeader("Origin") != siteOrigin {
			writeError(c, apperr.ErrForbidden)
			return
		}
		if c.Request.ContentLength != 0 && c.ContentType() != "application/json" {
			writeError(c, apperr.ErrForbidden)
			return
		}
		c.Next()
	}
}

// MaxBody 限制请求体大小；超出时后续 JSON 解析会报错并映射为 validation。
func MaxBody(n int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, n)
		c.Next()
	}
}

func RequireLogin() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !auth.ViewerFrom(c).LoggedIn() {
			writeError(c, apperr.ErrUnauthorized)
			return
		}
		c.Next()
	}
}

func RequireNotBanned() gin.HandlerFunc {
	return func(c *gin.Context) {
		if auth.ViewerFrom(c).Banned() {
			writeError(c, apperr.ErrBanned)
			return
		}
		c.Next()
	}
}

func RequireOwner() gin.HandlerFunc {
	return func(c *gin.Context) {
		v := auth.ViewerFrom(c)
		if !v.LoggedIn() {
			writeError(c, apperr.ErrUnauthorized)
			return
		}
		if !v.IsOwner {
			writeError(c, apperr.ErrForbidden)
			return
		}
		c.Next()
	}
}
```

`internal/httpapi/server.go`：

```go
package httpapi

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/config"
	"github.com/senshinya/blog-comment/internal/store"
)

type Deps struct {
	Cfg      *config.Config
	Store    *store.Store
	Sessions *auth.Sessions
	GitHub   *auth.GitHub
	Log      *slog.Logger
	Version  string
}

const maxBodyBytes = 64 << 10

// NewRouter 组装中间件链与路由表。
func NewRouter(d Deps) *gin.Engine {
	if d.Cfg.Development() {
		gin.SetMode(gin.DebugMode)
	} else {
		gin.SetMode(gin.ReleaseMode)
	}
	r := gin.New()
	_ = r.SetTrustedProxies(d.Cfg.TrustedProxies)
	r.Use(
		gin.CustomRecovery(func(c *gin.Context, err any) { writeError(c, fmt.Errorf("panic: %v", err)) }),
		RequestID(),
		Logger(d.Log),
		SecurityHeaders(),
		CORS(d.Cfg.SiteOrigin),
		MaxBody(maxBodyBytes),
		d.Sessions.Middleware(),
	)

	r.GET("/healthz", healthz(d))
	r.GET("/auth/github/login", d.GitHub.Login)
	r.GET("/auth/github/callback", d.GitHub.Callback)
	r.POST("/auth/logout", CheckOrigin(d.Cfg.SiteOrigin), d.Sessions.LogoutHandler)

	api := r.Group("/api", CheckOrigin(d.Cfg.SiteOrigin))
	registerAPI(api, d)
	return r
}

// registerAPI 挂载 /api 下的路由；后续任务逐步填充。
func registerAPI(api *gin.RouterGroup, d Deps) {}

func healthz(d Deps) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()
		if err := d.Store.Ping(ctx); err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"status": "down", "version": d.Version})
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "ok", "version": d.Version})
	}
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/httpapi/`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add internal/httpapi
git commit -m "feat(httpapi): 路由骨架、中间件链与错误映射"
```

---

### Task 15: `GET/PATCH /api/me`

**Files:**
- Create: `internal/httpapi/handlers_me.go`
- Modify: `internal/httpapi/server.go`（`registerAPI` 挂路由）
- Test: `internal/httpapi/handlers_me_test.go`

**Interfaces:**
- Produces: `type handlers struct { store *store.Store }`（后续任务加字段）；`(h *handlers) getMe`、`(h *handlers) patchMe`。
- 响应形状：匿名 `{"user":null}`；已登录 `{"user":{id,login,name,avatar_url,email},"is_owner","notify_replies","banned","ban_reason"}`。

- [ ] **Step 1: 写失败测试**

`internal/httpapi/handlers_me_test.go`：

```go
package httpapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMe_Anonymous(t *testing.T) {
	e := newTestEnv(t)
	w := e.do(http.MethodGet, "/api/me", nil)
	require.Equal(t, 200, w.Code)
	assert.JSONEq(t, `{"user":null}`, w.Body.String())
}

func TestMe_LoggedInAndOwner(t *testing.T) {
	e := newTestEnv(t)
	_, ck := e.loginAs(1, "alice")
	w := e.do(http.MethodGet, "/api/me", nil, ck)
	require.Equal(t, 200, w.Code)
	body := decodeJSON[meResponse](t, w)
	assert.Equal(t, "alice", body.User.Login)
	assert.False(t, body.IsOwner)
	assert.True(t, body.NotifyReplies)
	assert.False(t, body.Banned)
	assert.Nil(t, body.User.Email)

	_, ownerCk := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	w = e.do(http.MethodGet, "/api/me", nil, ownerCk)
	assert.True(t, decodeJSON[meResponse](t, w).IsOwner)
}

func TestMe_Patch(t *testing.T) {
	e := newTestEnv(t)
	_, ck := e.loginAs(1, "alice")

	w := e.do(http.MethodPatch, "/api/me", map[string]any{"notify_replies": false}, ck)
	require.Equal(t, 200, w.Code, w.Body.String())
	assert.False(t, decodeJSON[meResponse](t, w).NotifyReplies)

	w = e.do(http.MethodGet, "/api/me", nil, ck)
	assert.False(t, decodeJSON[meResponse](t, w).NotifyReplies)

	w = e.do(http.MethodPatch, "/api/me", map[string]any{}, ck)
	assert.Equal(t, 400, w.Code)
	assert.Equal(t, "validation", errCode(t, w))

	w = e.do(http.MethodPatch, "/api/me", map[string]any{"notify_replies": true})
	assert.Equal(t, 401, w.Code)
	assert.Equal(t, "unauthorized", errCode(t, w))
}

func TestMe_Banned(t *testing.T) {
	e := newTestEnv(t)
	u, ck := e.loginAs(1, "alice")
	_, err := e.store.BanUser(context.Background(), u.ID, "刷屏")
	require.NoError(t, err)

	w := e.do(http.MethodGet, "/api/me", nil, ck)
	body := decodeJSON[meResponse](t, w)
	assert.True(t, body.Banned)
	require.NotNil(t, body.BanReason)
	assert.Equal(t, "刷屏", *body.BanReason)

	w = e.do(http.MethodPatch, "/api/me", map[string]any{"notify_replies": false}, ck)
	assert.Equal(t, 403, w.Code)
	assert.Equal(t, "banned", errCode(t, w))
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/httpapi/ -run Me`
Expected: 编译错误 `undefined: meResponse`

- [ ] **Step 3: 实现**

`internal/httpapi/handlers_me.go`：

```go
package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/store"
)

// handlers 持有 handler 需要的依赖。
type handlers struct {
	store *store.Store
}

type meUser struct {
	ID        int64   `json:"id"`
	Login     string  `json:"login"`
	Name      string  `json:"name"`
	AvatarURL string  `json:"avatar_url"`
	Email     *string `json:"email"`
}

type meResponse struct {
	User          meUser  `json:"user"`
	IsOwner       bool    `json:"is_owner"`
	NotifyReplies bool    `json:"notify_replies"`
	Banned        bool    `json:"banned"`
	BanReason     *string `json:"ban_reason"`
}

func meFromViewer(v *auth.Viewer) meResponse {
	u := v.User
	return meResponse{
		User:          meUser{ID: u.ID, Login: u.Login, Name: u.Name, AvatarURL: u.AvatarURL, Email: u.Email},
		IsOwner:       v.IsOwner,
		NotifyReplies: u.NotifyReplies,
		Banned:        u.Banned(),
		BanReason:     u.BanReason,
	}
}

// GET /api/me —— 匿名也返回 200，免得前端控制台红字。
func (h *handlers) getMe(c *gin.Context) {
	v := auth.ViewerFrom(c)
	if !v.LoggedIn() {
		c.JSON(http.StatusOK, gin.H{"user": nil})
		return
	}
	c.JSON(http.StatusOK, meFromViewer(v))
}

type patchMeRequest struct {
	NotifyReplies *bool `json:"notify_replies"`
}

// PATCH /api/me
func (h *handlers) patchMe(c *gin.Context) {
	var req patchMeRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.NotifyReplies == nil {
		writeError(c, apperr.Invalid("notify_replies", "必须是布尔值"))
		return
	}
	v := auth.ViewerFrom(c)
	ctx := c.Request.Context()
	if err := h.store.SetNotifyReplies(ctx, v.User.ID, *req.NotifyReplies); err != nil {
		writeError(c, err)
		return
	}
	u, err := h.store.GetUser(ctx, v.User.ID)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, meFromViewer(&auth.Viewer{User: u, IsOwner: v.IsOwner}))
}
```

修改 `internal/httpapi/server.go` 的 `registerAPI`：

```go
func registerAPI(api *gin.RouterGroup, d Deps) {
	h := &handlers{store: d.Store}
	api.GET("/me", h.getMe)
	api.PATCH("/me", RequireLogin(), RequireNotBanned(), h.patchMe)
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/httpapi/`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add internal/httpapi
git commit -m "feat(httpapi): GET/PATCH /api/me"
```

---

### Task 16: 评论服务 —— 创建评论与 `POST /api/comments`

**Files:**
- Create: `internal/comment/view.go`, `internal/comment/service.go`, `internal/httpapi/handlers_comments.go`
- Modify: `internal/httpapi/server.go`（Deps 加 `Comments`，handlers 加字段，挂路由）、`internal/httpapi/helpers_test.go`（构造 Service）
- Test: `internal/comment/service_test.go`, `internal/httpapi/handlers_comments_test.go`

**Interfaces:**
- Produces:
  ```go
  // comment
  const MaxBodyChars = 10000; const MaxTitleChars = 200; const MaxDepth = 50
  type CreatedEvent struct { Comment *store.Comment; Parent *store.Comment; Page *store.Page; Author *store.User }
  type Notifier interface { CommentCreated(ctx context.Context, tx *store.Store, ev CreatedEvent) error }
  type NopNotifier struct{}
  type Service struct { Now func() time.Time /* 可注入 */ }
  func NewService(st *store.Store, n Notifier, ownerGitHubID int64) *Service
  type CreateParams struct { Key, Title string; ParentID *int64; BodyMD string }
  func (s *Service) Create(ctx, v *auth.Viewer, p CreateParams) (*CommentView, error)
  type UserView struct { ID int64; Login, Name, AvatarURL string; IsOwner bool }
  type CommentView struct { ID int64; ParentID *int64; Depth int; Deleted bool; User *UserView; BodyHTML string; BodyMD *string; CreatedAt time.Time; EditedAt *time.Time; Reactions map[string]int; ViewerReactions []string; CanEdit, CanDelete bool }  // 自定义 MarshalJSON：Deleted 时只输出 id/parent_id/depth/deleted
  // httpapi
  Deps.Comments *comment.Service；handlers.comments
  ```

- [ ] **Step 1: 写失败测试（服务层）**

`internal/comment/service_test.go`：

```go
package comment_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/comment"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

const ownerGitHubID = 1000

func newService(t *testing.T, n comment.Notifier) (*comment.Service, *store.Store) {
	t.Helper()
	st := storetest.Open(t)
	return comment.NewService(st, n, ownerGitHubID), st
}

func mkUser(t *testing.T, st *store.Store, githubID int64) *store.User {
	t.Helper()
	u, err := st.UpsertUserFromOAuth(context.Background(), store.UpsertUserParams{
		GitHubID: githubID, Login: fmt.Sprintf("u%d", githubID), Name: fmt.Sprintf("U%d", githubID), AvatarURL: "https://a/x",
	})
	require.NoError(t, err)
	return u
}

func viewer(u *store.User) *auth.Viewer {
	return &auth.Viewer{User: u, IsOwner: u.GitHubID == ownerGitHubID}
}

func TestCreate_RootAndReply(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	u := mkUser(t, st, 1)

	root, err := svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/post?utm=1", Title: "帖子", BodyMD: "**hi**"})
	require.NoError(t, err)
	assert.Nil(t, root.ParentID)
	assert.Equal(t, 0, root.Depth)
	assert.Contains(t, root.BodyHTML, "<strong>hi</strong>")
	require.NotNil(t, root.BodyMD)
	assert.Equal(t, "**hi**", *root.BodyMD)
	assert.True(t, root.CanEdit)
	assert.True(t, root.CanDelete)
	assert.Equal(t, "u1", root.User.Login)
	assert.False(t, root.User.IsOwner)
	assert.Equal(t, map[string]int{}, root.Reactions)
	assert.Equal(t, []string{}, root.ViewerReactions)

	page, err := st.GetPageByKey(ctx, "/post")
	require.NoError(t, err, "key 已规范化")
	assert.Equal(t, "帖子", page.Title)

	reply, err := svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/post", ParentID: &root.ID, BodyMD: "re"})
	require.NoError(t, err)
	require.NotNil(t, reply.ParentID)
	assert.Equal(t, root.ID, *reply.ParentID)
	assert.Equal(t, 1, reply.Depth)
}

func TestCreate_Validation(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	u := mkUser(t, st, 1)
	cases := []struct {
		name  string
		p     comment.CreateParams
		field string
	}{
		{"空内容", comment.CreateParams{Key: "/p", BodyMD: "   "}, "body_md"},
		{"过长", comment.CreateParams{Key: "/p", BodyMD: strings.Repeat("字", comment.MaxBodyChars+1)}, "body_md"},
		{"坏 key", comment.CreateParams{Key: "nope", BodyMD: "x"}, "key"},
		{"标题过长", comment.CreateParams{Key: "/p", Title: strings.Repeat("t", 201), BodyMD: "x"}, "title"},
		{"父评论不存在", comment.CreateParams{Key: "/p", ParentID: ptr(int64(9999)), BodyMD: "x"}, "parent_id"},
	}
	for _, tc := range cases {
		_, err := svc.Create(ctx, viewer(u), tc.p)
		var v *apperr.Validation
		require.True(t, errors.As(err, &v), tc.name)
		assert.Equal(t, tc.field, v.Field, tc.name)
	}
}

func ptr[T any](v T) *T { return &v }

func TestCreate_ParentRules(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	u := mkUser(t, st, 1)
	a, err := svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/a", BodyMD: "a"})
	require.NoError(t, err)
	svc.Now = func() time.Time { return time.Now().Add(time.Minute) } // 绕过 15 秒限速，后面两次都在插入前失败

	_, err = svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/b", ParentID: &a.ID, BodyMD: "x"})
	var v *apperr.Validation
	require.True(t, errors.As(err, &v))
	assert.Contains(t, v.Msg, "不属于该页面")

	require.NoError(t, st.SoftDeleteComment(ctx, a.ID))
	_, err = svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/a", ParentID: &a.ID, BodyMD: "x"})
	require.True(t, errors.As(err, &v))
	assert.Contains(t, v.Msg, "已删除")
}

func TestCreate_DepthCap(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	u := mkUser(t, st, 1)
	pg, err := st.UpsertPage(ctx, "/deep", "")
	require.NoError(t, err)
	hourAgo := time.Now().Add(-time.Hour) // 放在限速窗口外，免得触发 15 秒限制
	deep, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: pg.ID, UserID: u.ID, Depth: comment.MaxDepth, BodyMD: "x", BodyHTML: "x", CreatedAt: &hourAgo})
	require.NoError(t, err)

	_, err = svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/deep", ParentID: &deep.ID, BodyMD: "too deep"})
	var v *apperr.Validation
	require.True(t, errors.As(err, &v))
	assert.Contains(t, v.Msg, "嵌套太深")
}

func TestCreate_BurstRateLimit(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	u := mkUser(t, st, 1)
	_, err := svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/p", BodyMD: "1"})
	require.NoError(t, err)
	_, err = svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/p", BodyMD: "2"})
	var rl *apperr.RateLimited
	require.True(t, errors.As(err, &rl))
	assert.LessOrEqual(t, rl.RetryAfter, 15*time.Second)
	assert.Greater(t, rl.RetryAfter, time.Duration(0))
}

func TestCreate_HourlyRateLimit(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	u := mkUser(t, st, 1)
	pg, err := st.UpsertPage(ctx, "/p", "")
	require.NoError(t, err)
	now := time.Now()
	for i := 0; i < 20; i++ {
		at := now.Add(-time.Duration(59-i*2) * time.Minute) // 59 分钟前到 21 分钟前，每 2 分钟一条
		_, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: pg.ID, UserID: u.ID, BodyMD: "x", BodyHTML: "x", CreatedAt: &at})
		require.NoError(t, err)
	}
	_, err = svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/p", BodyMD: "21"})
	var rl *apperr.RateLimited
	require.True(t, errors.As(err, &rl))
	assert.InDelta(t, 60, rl.RetryAfter.Seconds(), 5, "最早那条 59 分钟前发的，约 1 分钟后释放额度")
}

func TestCreate_AnonymousAndBanned(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	_, err := svc.Create(ctx, &auth.Viewer{}, comment.CreateParams{Key: "/p", BodyMD: "x"})
	assert.True(t, errors.Is(err, apperr.ErrUnauthorized))

	u := mkUser(t, st, 1)
	banned, err := st.BanUser(ctx, u.ID, "")
	require.NoError(t, err)
	_, err = svc.Create(ctx, viewer(banned), comment.CreateParams{Key: "/p", BodyMD: "x"})
	assert.True(t, errors.Is(err, apperr.ErrBanned))
}

type recordingNotifier struct {
	events []comment.CreatedEvent
	err    error
}

func (r *recordingNotifier) CommentCreated(_ context.Context, _ *store.Store, ev comment.CreatedEvent) error {
	r.events = append(r.events, ev)
	return r.err
}

func TestCreate_NotifierInTransaction(t *testing.T) {
	rec := &recordingNotifier{}
	svc, st := newService(t, rec)
	ctx := context.Background()
	u := mkUser(t, st, 1)

	root, err := svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/p", Title: "T", BodyMD: "root"})
	require.NoError(t, err)
	require.Len(t, rec.events, 1)
	assert.Equal(t, root.ID, rec.events[0].Comment.ID)
	assert.Nil(t, rec.events[0].Parent)
	assert.Equal(t, "T", rec.events[0].Page.Title)
	assert.Equal(t, u.ID, rec.events[0].Author.ID)

	// 通知失败 → 整个事务回滚，评论不落库
	svc.Now = func() time.Time { return time.Now().Add(time.Minute) } // 绕过 15 秒限速
	rec.err = errors.New("smtp down")
	_, err = svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/p", ParentID: &root.ID, BodyMD: "reply"})
	require.Error(t, err)
	page, err := st.GetPageByKey(ctx, "/p")
	require.NoError(t, err)
	n, err := st.CountPageComments(ctx, page.ID)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	require.Len(t, rec.events, 2)
	assert.Equal(t, root.ID, rec.events[1].Parent.ID)
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/comment/`
Expected: 编译错误

- [ ] **Step 3: 实现服务层**

`internal/comment/view.go`：

```go
package comment

import (
	"encoding/json"
	"time"
)

type UserView struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	Name      string `json:"name"`
	AvatarURL string `json:"avatar_url"`
	IsOwner   bool   `json:"is_owner"`
}

// CommentView 是下发给前端的评论。Deleted 为真时只序列化占位字段。
type CommentView struct {
	ID              int64          `json:"id"`
	ParentID        *int64         `json:"parent_id"`
	Depth           int            `json:"depth"`
	Deleted         bool           `json:"-"`
	User            *UserView      `json:"user"`
	BodyHTML        string         `json:"body_html"`
	BodyMD          *string        `json:"body_md,omitempty"`
	CreatedAt       time.Time      `json:"created_at"`
	EditedAt        *time.Time     `json:"edited_at"`
	Reactions       map[string]int `json:"reactions"`
	ViewerReactions []string       `json:"viewer_reactions"`
	CanEdit         bool           `json:"can_edit"`
	CanDelete       bool           `json:"can_delete"`
}

type deletedView struct {
	ID       int64  `json:"id"`
	ParentID *int64 `json:"parent_id"`
	Depth    int    `json:"depth"`
	Deleted  bool   `json:"deleted"`
}

func (v CommentView) MarshalJSON() ([]byte, error) {
	if v.Deleted {
		return json.Marshal(deletedView{ID: v.ID, ParentID: v.ParentID, Depth: v.Depth, Deleted: true})
	}
	type plain CommentView // 去掉方法集，避免递归
	return json.Marshal(plain(v))
}

func emptyIfNil(m map[string]int) map[string]int {
	if m == nil {
		return map[string]int{}
	}
	return m
}

func emptySliceIfNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
```

`internal/comment/service.go`：

```go
package comment

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/markdown"
	"github.com/senshinya/blog-comment/internal/store"
)

const (
	MaxBodyChars  = 10000
	MaxTitleChars = 200
	MaxDepth      = 50
	burstInterval = 15 * time.Second
	hourlyLimit   = 20
)

// CreatedEvent 是评论创建成功后交给 Notifier 的上下文。
type CreatedEvent struct {
	Comment *store.Comment
	Parent  *store.Comment // 顶层评论为 nil
	Page    *store.Page
	Author  *store.User
}

// Notifier 在创建评论的事务内被调用；返回错误会让整个事务回滚。
// Plan 2 的邮件通知实现它，本计划只有 NopNotifier。
type Notifier interface {
	CommentCreated(ctx context.Context, tx *store.Store, ev CreatedEvent) error
}

type NopNotifier struct{}

func (NopNotifier) CommentCreated(context.Context, *store.Store, CreatedEvent) error { return nil }

type Service struct {
	store         *store.Store
	notifier      Notifier
	ownerGitHubID int64
	Now           func() time.Time
}

func NewService(st *store.Store, n Notifier, ownerGitHubID int64) *Service {
	if n == nil {
		n = NopNotifier{}
	}
	return &Service{store: st, notifier: n, ownerGitHubID: ownerGitHubID, Now: time.Now}
}

type CreateParams struct {
	Key      string
	Title    string
	ParentID *int64
	BodyMD   string
}

func validateBody(raw string) (string, error) {
	body := strings.TrimSpace(raw)
	n := utf8.RuneCountInString(body)
	if n == 0 {
		return "", apperr.Invalid("body_md", "不能为空")
	}
	if n > MaxBodyChars {
		return "", apperr.Invalid("body_md", fmt.Sprintf("不能超过 %d 字符", MaxBodyChars))
	}
	return body, nil
}

func validateTitle(raw string) (string, error) {
	title := strings.TrimSpace(raw)
	if utf8.RuneCountInString(title) > MaxTitleChars {
		return "", apperr.Invalid("title", fmt.Sprintf("不能超过 %d 字符", MaxTitleChars))
	}
	return title, nil
}

// Create 发表评论：校验 → 限速 → 渲染 → 事务内 upsert 页面、校验父评论、插入、通知。
func (s *Service) Create(ctx context.Context, v *auth.Viewer, p CreateParams) (*CommentView, error) {
	if !v.LoggedIn() {
		return nil, apperr.ErrUnauthorized
	}
	if v.Banned() {
		return nil, apperr.ErrBanned
	}
	key, err := NormalizeKey(p.Key)
	if err != nil {
		return nil, err
	}
	title, err := validateTitle(p.Title)
	if err != nil {
		return nil, err
	}
	body, err := validateBody(p.BodyMD)
	if err != nil {
		return nil, err
	}
	if err := s.checkRate(ctx, v.User.ID); err != nil {
		return nil, err
	}
	html, err := markdown.Render(body)
	if err != nil {
		return nil, fmt.Errorf("渲染 Markdown: %w", err)
	}

	var created *store.Comment
	err = s.store.Tx(ctx, func(tx *store.Store) error {
		page, err := tx.UpsertPage(ctx, key, title)
		if err != nil {
			return err
		}
		var parent *store.Comment
		depth := 0
		if p.ParentID != nil {
			parent, err = tx.GetComment(ctx, *p.ParentID)
			if errors.Is(err, apperr.ErrNotFound) {
				return apperr.Invalid("parent_id", "父评论不存在")
			}
			if err != nil {
				return err
			}
			switch {
			case parent.PageID != page.ID:
				return apperr.Invalid("parent_id", "父评论不属于该页面")
			case parent.Deleted():
				return apperr.Invalid("parent_id", "父评论已删除")
			case parent.Depth >= MaxDepth:
				return apperr.Invalid("parent_id", "嵌套太深，请回复上一层")
			}
			depth = parent.Depth + 1
		}
		created, err = tx.InsertComment(ctx, store.InsertCommentParams{
			PageID: page.ID, ParentID: p.ParentID, UserID: v.User.ID, Depth: depth, BodyMD: body, BodyHTML: html,
		})
		if err != nil {
			return err
		}
		return s.notifier.CommentCreated(ctx, tx, CreatedEvent{Comment: created, Parent: parent, Page: page, Author: v.User})
	})
	if err != nil {
		return nil, err
	}
	return s.view(store.CommentWithUser{Comment: *created, Author: *v.User}, v, nil, nil), nil
}

// checkRate：15 秒内 1 条，1 小时内 20 条。统计含已删除评论，删了再发也不行。
func (s *Service) checkRate(ctx context.Context, userID int64) error {
	now := s.Now()
	times, err := s.store.UserCommentTimesSince(ctx, userID, now.Add(-time.Hour))
	if err != nil {
		return err
	}
	n := len(times)
	if n == 0 {
		return nil
	}
	if since := now.Sub(times[n-1]); since < burstInterval {
		return &apperr.RateLimited{RetryAfter: burstInterval - since}
	}
	if n >= hourlyLimit {
		return &apperr.RateLimited{RetryAfter: times[n-hourlyLimit].Add(time.Hour).Sub(now)}
	}
	return nil
}

// view 把一条评论转成给当前访问者看的视图；权限字段在这里算。
func (s *Service) view(c store.CommentWithUser, v *auth.Viewer, reactions map[string]int, mine []string) *CommentView {
	if c.Deleted() {
		return &CommentView{ID: c.ID, ParentID: c.ParentID, Depth: c.Depth, Deleted: true}
	}
	isAuthor := v.IsUser(c.UserID)
	canEdit := isAuthor && !v.Banned()
	canDelete := canEdit || (v.LoggedIn() && v.IsOwner)
	cv := &CommentView{
		ID:       c.ID,
		ParentID: c.ParentID,
		Depth:    c.Depth,
		User: &UserView{
			ID: c.Author.ID, Login: c.Author.Login, Name: c.Author.Name, AvatarURL: c.Author.AvatarURL,
			IsOwner: c.Author.GitHubID == s.ownerGitHubID,
		},
		BodyHTML:        c.BodyHTML,
		CreatedAt:       c.CreatedAt,
		EditedAt:        c.EditedAt,
		Reactions:       emptyIfNil(reactions),
		ViewerReactions: emptySliceIfNil(mine),
		CanEdit:         canEdit,
		CanDelete:       canDelete,
	}
	if canEdit {
		md := c.BodyMD
		cv.BodyMD = &md
	}
	return cv
}
```

- [ ] **Step 4: 跑服务层测试**

Run: `go test ./internal/comment/`
Expected: PASS

- [ ] **Step 5: 写失败测试（HTTP 层）**

`internal/httpapi/handlers_comments_test.go`：

```go
package httpapi

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreateComment(t *testing.T) {
	e := newTestEnv(t)
	_, ck := e.loginAs(1, "alice")

	w := e.do(http.MethodPost, "/api/comments", map[string]any{"key": "/post", "title": "帖子", "body_md": "**hi**"}, ck)
	require.Equal(t, 201, w.Code, w.Body.String())
	body := decodeJSON[map[string]any](t, w)
	assert.Greater(t, body["id"].(float64), 0.0)
	assert.Nil(t, body["parent_id"])
	assert.Equal(t, 0.0, body["depth"])
	assert.Contains(t, body["body_html"], "<strong>hi</strong>")
	assert.Equal(t, "**hi**", body["body_md"])
	assert.Equal(t, true, body["can_edit"])
	assert.Equal(t, map[string]any{}, body["reactions"])
	assert.Equal(t, []any{}, body["viewer_reactions"])
	assert.Equal(t, "alice", body["user"].(map[string]any)["login"])
	_, hasDeleted := body["deleted"]
	assert.False(t, hasDeleted)
}

func TestCreateComment_Errors(t *testing.T) {
	e := newTestEnv(t)
	_, ck := e.loginAs(1, "alice")

	w := e.do(http.MethodPost, "/api/comments", map[string]any{"key": "/post", "body_md": "x"})
	assert.Equal(t, 401, w.Code)

	w = e.do(http.MethodPost, "/api/comments", map[string]any{"key": "nope", "body_md": "x"}, ck)
	assert.Equal(t, 400, w.Code)
	assert.Equal(t, "validation", errCode(t, w))

	w = e.do(http.MethodPost, "/api/comments", map[string]any{"key": "/post", "body_md": "1"}, ck)
	require.Equal(t, 201, w.Code)
	w = e.do(http.MethodPost, "/api/comments", map[string]any{"key": "/post", "body_md": "2"}, ck)
	assert.Equal(t, 429, w.Code)
	assert.Equal(t, "rate_limited", errCode(t, w))
	assert.NotEmpty(t, w.Header().Get("Retry-After"))
	assert.NotNil(t, decodeJSON[errorBody](t, w).Error.RetryAfter)
}
```

- [ ] **Step 6: 实现 HTTP 层**

`internal/httpapi/handlers_comments.go`：

```go
package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/comment"
)

type createCommentRequest struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	ParentID *int64 `json:"parent_id"`
	BodyMD   string `json:"body_md"`
}

// POST /api/comments
func (h *handlers) createComment(c *gin.Context) {
	var req createCommentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, apperr.Invalid("body", "JSON 格式错误"))
		return
	}
	view, err := h.comments.Create(c.Request.Context(), auth.ViewerFrom(c), comment.CreateParams{
		Key: req.Key, Title: req.Title, ParentID: req.ParentID, BodyMD: req.BodyMD,
	})
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusCreated, view)
}
```

修改 `internal/httpapi/handlers_me.go` 的 `handlers`：

```go
type handlers struct {
	store    *store.Store
	comments *comment.Service
}
```

（并 import `github.com/senshinya/blog-comment/internal/comment`。）

修改 `internal/httpapi/server.go`：`Deps` 加 `Comments *comment.Service`；`registerAPI`：

```go
func registerAPI(api *gin.RouterGroup, d Deps) {
	h := &handlers{store: d.Store, comments: d.Comments}
	api.GET("/me", h.getMe)
	api.PATCH("/me", RequireLogin(), RequireNotBanned(), h.patchMe)
	api.POST("/comments", RequireLogin(), RequireNotBanned(), h.createComment)
}
```

修改 `internal/httpapi/helpers_test.go` 的 `newTestEnv`：构造 `gh` 之后加

```go
	svc := comment.NewService(st, comment.NopNotifier{}, cfg.OwnerGitHubID)
```

并把 `Comments: svc` 传进 `Deps`；import `github.com/senshinya/blog-comment/internal/comment`。

- [ ] **Step 7: 跑全部测试**

Run: `go test -p 1 ./...`
Expected: PASS

- [ ] **Step 8: 提交**

```bash
git add internal/comment internal/httpapi
git commit -m "feat(comment): 创建评论（校验、限速、深度、事务内通知钩子）与 POST /api/comments"
```

---

### Task 17: 线程读取（分页 + 拼树）与计数

**Files:**
- Create: `internal/comment/tree.go`
- Modify: `internal/comment/service.go`（加 Thread、Counts、cursor）、`internal/httpapi/handlers_comments.go`（加 getThread、getCounts）、`internal/httpapi/server.go`（路由）
- Test: `internal/comment/tree_test.go`, `internal/comment/service_test.go`（追加）, `internal/httpapi/handlers_comments_test.go`（追加）

**Interfaces:**
- Produces:
  ```go
  func Assemble(roots, descendants []store.CommentWithUser) []store.CommentWithUser   // 先序拍平 + 裁掉无活后代的已删除节点
  type PageView struct { ID int64; Key, Title string; Reactions map[string]int; ViewerReactions []string }
  type ThreadView struct { Page *PageView; Comments []*CommentView; NextCursor *string; TotalComments int }
  func (s *Service) Thread(ctx, v *auth.Viewer, rawKey, cursor string, limit int) (*ThreadView, error)  // limit 0 → 50
  type CountView struct { Comments int; Reactions map[string]int }
  func (s *Service) Counts(ctx, rawKeys []string) (map[string]CountView, error)
  ```

- [ ] **Step 1: 写失败测试（拼树，纯单元）**

`internal/comment/tree_test.go`：

```go
package comment

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/senshinya/blog-comment/internal/store"
)

func node(id int64, parent *int64, deleted bool) store.CommentWithUser {
	c := store.CommentWithUser{}
	c.ID = id
	c.ParentID = parent
	c.CreatedAt = time.Unix(id, 0)
	if deleted {
		now := time.Now()
		c.DeletedAt = &now
	}
	return c
}

func ids(list []store.CommentWithUser) []int64 {
	out := make([]int64, 0, len(list))
	for _, c := range list {
		out = append(out, c.ID)
	}
	return out
}

func p(v int64) *int64 { return &v }

func TestAssemble_PreOrderAndPrune(t *testing.T) {
	// 1            (活)
	//   2          (已删，有活后代 4 → 保留占位)
	//     3        (已删，无活后代 → 裁掉)
	//     4        (活)
	//   5          (已删，叶子 → 裁掉)
	// 6            (已删，只有已删子 7 → 整棵裁掉)
	//   7          (已删)
	// 8            (活)
	roots := []store.CommentWithUser{node(1, nil, false), node(6, nil, true), node(8, nil, false)}
	desc := []store.CommentWithUser{
		node(2, p(1), true), node(3, p(2), true), node(4, p(2), false), node(5, p(1), true), node(7, p(6), true),
	}
	got := Assemble(roots, desc)
	assert.Equal(t, []int64{1, 2, 4, 8}, ids(got))
	assert.NotNil(t, got[1].DeletedAt, "2 作为占位保留")
}

func TestAssemble_SiblingOrderFollowsInput(t *testing.T) {
	roots := []store.CommentWithUser{node(1, nil, false)}
	desc := []store.CommentWithUser{node(2, p(1), false), node(3, p(1), false), node(4, p(2), false)}
	assert.Equal(t, []int64{1, 2, 4, 3}, ids(Assemble(roots, desc)))
}

func TestAssemble_DeepChainDoesNotRecurse(t *testing.T) {
	roots := []store.CommentWithUser{node(1, nil, false)}
	var desc []store.CommentWithUser
	for i := int64(2); i <= 5000; i++ {
		prev := i - 1
		desc = append(desc, node(i, &prev, false))
	}
	got := Assemble(roots, desc)
	assert.Len(t, got, 5000)
	assert.Equal(t, int64(5000), got[4999].ID)
}

func TestAssemble_Empty(t *testing.T) {
	assert.Empty(t, Assemble(nil, nil))
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/comment/ -run Assemble`
Expected: 编译错误 `undefined: Assemble`

- [ ] **Step 3: 实现拼树**

`internal/comment/tree.go`：

```go
package comment

import "github.com/senshinya/blog-comment/internal/store"

// Assemble 把顶层评论与其全部后代拼成先序列表，并裁掉「已删除且没有未删除后代」的节点。
// 输入的顺序就是同层的输出顺序（调用方已按 created_at, id 排好）。全程用显式栈，不递归。
func Assemble(roots, descendants []store.CommentWithUser) []store.CommentWithUser {
	children := map[int64][]*store.CommentWithUser{}
	for i := range descendants {
		d := &descendants[i]
		if d.ParentID == nil {
			continue
		}
		children[*d.ParentID] = append(children[*d.ParentID], d)
	}

	type frame struct {
		n       *store.CommentWithUser
		visited bool
	}
	live := map[int64]bool{}
	out := make([]store.CommentWithUser, 0, len(roots)+len(descendants))

	for i := range roots {
		root := &roots[i]

		// 后序遍历：live[n] = n 未删除 || 任一子节点 live
		stack := []frame{{root, false}}
		for len(stack) > 0 {
			f := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if !f.visited {
				stack = append(stack, frame{f.n, true})
				for _, ch := range children[f.n.ID] {
					stack = append(stack, frame{ch, false})
				}
				continue
			}
			l := !f.n.Deleted()
			if !l {
				for _, ch := range children[f.n.ID] {
					if live[ch.ID] {
						l = true
						break
					}
				}
			}
			live[f.n.ID] = l
		}
		if !live[root.ID] {
			continue
		}

		// 先序拍平，跳过非 live 节点；子节点倒序压栈以保持输入顺序
		pre := []*store.CommentWithUser{root}
		for len(pre) > 0 {
			n := pre[len(pre)-1]
			pre = pre[:len(pre)-1]
			out = append(out, *n)
			ch := children[n.ID]
			for j := len(ch) - 1; j >= 0; j-- {
				if live[ch[j].ID] {
					pre = append(pre, ch[j])
				}
			}
		}
	}
	return out
}
```

- [ ] **Step 4: 跑拼树测试**

Run: `go test ./internal/comment/ -run Assemble`
Expected: PASS

- [ ] **Step 5: 写失败测试（服务层 Thread / Counts）**

追加到 `internal/comment/service_test.go`：

```go
func TestThread_PaginationAndViews(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	alice := mkUser(t, st, 1)
	bob := mkUser(t, st, 2)
	pg, err := st.UpsertPage(ctx, "/p", "P")
	require.NoError(t, err)
	base := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	mk := func(u *store.User, parent *int64, depth int, i int) *store.Comment {
		at := base.Add(time.Duration(i) * time.Second)
		c, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: pg.ID, ParentID: parent, UserID: u.ID, Depth: depth, BodyMD: "m", BodyHTML: "<p>m</p>", CreatedAt: &at})
		require.NoError(t, err)
		return c
	}
	r1 := mk(alice, nil, 0, 1)
	r2 := mk(bob, nil, 0, 2)
	r3 := mk(alice, nil, 0, 3)
	c1 := mk(bob, &r1.ID, 1, 4)
	mk(alice, &c1.ID, 2, 5)
	require.NoError(t, st.SoftDeleteComment(ctx, c1.ID)) // 有活后代 → 占位
	require.NoError(t, st.AddReaction(ctx, bob.ID, store.Target{Type: store.TargetPage, ID: pg.ID}, "heart"))
	require.NoError(t, st.AddReaction(ctx, bob.ID, store.Target{Type: store.TargetComment, ID: r1.ID}, "+1"))

	// 空页面
	empty, err := svc.Thread(ctx, &auth.Viewer{}, "/none", "", 0)
	require.NoError(t, err)
	assert.Nil(t, empty.Page)
	assert.Empty(t, empty.Comments)
	assert.Nil(t, empty.NextCursor)
	assert.Equal(t, 0, empty.TotalComments)

	// 第一页：limit 2 → r1 及其子树 + r2
	p1, err := svc.Thread(ctx, viewer(bob), "/p/", "", 2)
	require.NoError(t, err)
	require.NotNil(t, p1.Page)
	assert.Equal(t, "/p", p1.Page.Key)
	assert.Equal(t, map[string]int{"heart": 1}, p1.Page.Reactions)
	assert.Equal(t, []string{"heart"}, p1.Page.ViewerReactions)
	assert.Equal(t, 4, p1.TotalComments, "5 条减去 1 条已删除")
	require.NotNil(t, p1.NextCursor)
	got := make([]int64, 0)
	for _, c := range p1.Comments {
		got = append(got, c.ID)
	}
	assert.Equal(t, []int64{r1.ID, c1.ID, c1.ID + 1, r2.ID}, got)

	assert.Equal(t, map[string]int{"+1": 1}, p1.Comments[0].Reactions)
	assert.Equal(t, []string{"+1"}, p1.Comments[0].ViewerReactions)
	assert.Nil(t, p1.Comments[0].BodyMD, "别人的评论不带源码")
	assert.False(t, p1.Comments[0].CanEdit)
	assert.True(t, p1.Comments[1].Deleted)
	assert.NotNil(t, p1.Comments[3].BodyMD, "自己的带源码")
	assert.True(t, p1.Comments[3].CanEdit)

	// 第二页
	p2, err := svc.Thread(ctx, viewer(bob), "/p", *p1.NextCursor, 2)
	require.NoError(t, err)
	require.Len(t, p2.Comments, 1)
	assert.Equal(t, r3.ID, p2.Comments[0].ID)
	assert.Nil(t, p2.NextCursor)

	// 博主能删任何人的
	owner := mkUser(t, st, ownerGitHubID)
	po, err := svc.Thread(ctx, viewer(owner), "/p", "", 0)
	require.NoError(t, err)
	assert.True(t, po.Comments[0].CanDelete)
	assert.False(t, po.Comments[0].CanEdit)

	_, err = svc.Thread(ctx, &auth.Viewer{}, "/p", "garbage", 0)
	var v *apperr.Validation
	assert.True(t, errors.As(err, &v))
	_, err = svc.Thread(ctx, &auth.Viewer{}, "/p", "", 101)
	assert.True(t, errors.As(err, &v))
}

func TestThread_DeletedPlaceholderJSON(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	u := mkUser(t, st, 1)
	root, err := svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/p", BodyMD: "root"})
	require.NoError(t, err)
	svc.Now = func() time.Time { return time.Now().Add(time.Minute) }
	_, err = svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/p", ParentID: &root.ID, BodyMD: "child"})
	require.NoError(t, err)
	require.NoError(t, st.SoftDeleteComment(ctx, root.ID))

	th, err := svc.Thread(ctx, &auth.Viewer{}, "/p", "", 0)
	require.NoError(t, err)
	raw, err := json.Marshal(th.Comments[0])
	require.NoError(t, err)
	assert.JSONEq(t, fmt.Sprintf(`{"id":%d,"parent_id":null,"depth":0,"deleted":true}`, root.ID), string(raw))
}

func TestCounts(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	u := mkUser(t, st, 1)
	pg, err := st.UpsertPage(ctx, "/a", "")
	require.NoError(t, err)
	for i := 0; i < 3; i++ {
		_, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: pg.ID, UserID: u.ID, BodyMD: "x", BodyHTML: "x"})
		require.NoError(t, err)
	}
	require.NoError(t, st.AddReaction(ctx, u.ID, store.Target{Type: store.TargetPage, ID: pg.ID}, "rocket"))

	counts, err := svc.Counts(ctx, []string{"/a/", "/b"})
	require.NoError(t, err)
	assert.Equal(t, comment.CountView{Comments: 3, Reactions: map[string]int{"rocket": 1}}, counts["/a"])
	assert.Equal(t, comment.CountView{Comments: 0, Reactions: map[string]int{}}, counts["/b"])

	_, err = svc.Counts(ctx, nil)
	var v *apperr.Validation
	assert.True(t, errors.As(err, &v))
	many := make([]string, 51)
	for i := range many {
		many[i] = fmt.Sprintf("/k%d", i)
	}
	_, err = svc.Counts(ctx, many)
	assert.True(t, errors.As(err, &v))
}
```

（`service_test.go` 的 import 需增加 `"encoding/json"`。）

- [ ] **Step 6: 实现服务层**

追加到 `internal/comment/service.go`（import 增加 `"encoding/base64"`、`"strconv"`）：

```go
const (
	DefaultPageSize = 50
	MaxPageSize     = 100
	MaxCountKeys    = 50
)

type PageView struct {
	ID              int64          `json:"id"`
	Key             string         `json:"key"`
	Title           string         `json:"title"`
	Reactions       map[string]int `json:"reactions"`
	ViewerReactions []string       `json:"viewer_reactions"`
}

type ThreadView struct {
	Page          *PageView      `json:"page"`
	Comments      []*CommentView `json:"comments"`
	NextCursor    *string        `json:"next_cursor"`
	TotalComments int            `json:"total_comments"`
}

func encodeCursor(c store.Cursor) string {
	raw := c.CreatedAt.UTC().Format(time.RFC3339Nano) + "|" + strconv.FormatInt(c.ID, 10)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeCursor(s string) (*store.Cursor, error) {
	if s == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, apperr.Invalid("cursor", "无效")
	}
	ts, idStr, ok := strings.Cut(string(raw), "|")
	if !ok {
		return nil, apperr.Invalid("cursor", "无效")
	}
	at, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return nil, apperr.Invalid("cursor", "无效")
	}
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		return nil, apperr.Invalid("cursor", "无效")
	}
	return &store.Cursor{CreatedAt: at, ID: id}, nil
}

// reactionsFor 取一组目标的汇总与当前用户自己的 reaction。
func (s *Service) reactionsFor(ctx context.Context, v *auth.Viewer, targets []store.Target) (map[store.Target]map[string]int, map[store.Target][]string, error) {
	sums, err := s.store.ReactionSummaries(ctx, targets)
	if err != nil {
		return nil, nil, err
	}
	mine := map[store.Target][]string{}
	if v.LoggedIn() {
		mine, err = s.store.ViewerReactions(ctx, v.User.ID, targets)
		if err != nil {
			return nil, nil, err
		}
	}
	return sums, mine, nil
}

// Thread 读取页面线程：顶层分页，子树整棵带。limit 为 0 用默认值。
func (s *Service) Thread(ctx context.Context, v *auth.Viewer, rawKey, cursor string, limit int) (*ThreadView, error) {
	key, err := NormalizeKey(rawKey)
	if err != nil {
		return nil, err
	}
	if limit == 0 {
		limit = DefaultPageSize
	}
	if limit < 1 || limit > MaxPageSize {
		return nil, apperr.Invalid("limit", fmt.Sprintf("必须在 1 到 %d 之间", MaxPageSize))
	}
	after, err := decodeCursor(cursor)
	if err != nil {
		return nil, err
	}

	page, err := s.store.GetPageByKey(ctx, key)
	if errors.Is(err, apperr.ErrNotFound) {
		return &ThreadView{Comments: []*CommentView{}}, nil
	}
	if err != nil {
		return nil, err
	}

	roots, err := s.store.ListRootComments(ctx, page.ID, after, limit+1)
	if err != nil {
		return nil, err
	}
	var next *string
	if len(roots) > limit {
		roots = roots[:limit]
		last := roots[limit-1]
		cur := encodeCursor(store.Cursor{CreatedAt: last.CreatedAt, ID: last.ID})
		next = &cur
	}
	rootIDs := make([]int64, len(roots))
	for i, r := range roots {
		rootIDs[i] = r.ID
	}
	desc, err := s.store.ListDescendants(ctx, rootIDs)
	if err != nil {
		return nil, err
	}
	flat := Assemble(roots, desc)

	pageTarget := store.Target{Type: store.TargetPage, ID: page.ID}
	targets := []store.Target{pageTarget}
	for _, c := range flat {
		if !c.Deleted() {
			targets = append(targets, store.Target{Type: store.TargetComment, ID: c.ID})
		}
	}
	sums, mine, err := s.reactionsFor(ctx, v, targets)
	if err != nil {
		return nil, err
	}
	total, err := s.store.CountPageComments(ctx, page.ID)
	if err != nil {
		return nil, err
	}

	views := make([]*CommentView, 0, len(flat))
	for _, c := range flat {
		t := store.Target{Type: store.TargetComment, ID: c.ID}
		views = append(views, s.view(c, v, sums[t], mine[t]))
	}
	return &ThreadView{
		Page: &PageView{
			ID: page.ID, Key: page.Key, Title: page.Title,
			Reactions: emptyIfNil(sums[pageTarget]), ViewerReactions: emptySliceIfNil(mine[pageTarget]),
		},
		Comments:      views,
		NextCursor:    next,
		TotalComments: total,
	}, nil
}

type CountView struct {
	Comments  int            `json:"comments"`
	Reactions map[string]int `json:"reactions"`
}

// Counts 批量返回页面的评论数与页面级 reaction 汇总；未知 key 给零值。
func (s *Service) Counts(ctx context.Context, rawKeys []string) (map[string]CountView, error) {
	if len(rawKeys) == 0 {
		return nil, apperr.Invalid("key", "至少一个")
	}
	if len(rawKeys) > MaxCountKeys {
		return nil, apperr.Invalid("key", fmt.Sprintf("一次最多 %d 个", MaxCountKeys))
	}
	seen := map[string]bool{}
	keys := make([]string, 0, len(rawKeys))
	for _, raw := range rawKeys {
		k, err := NormalizeKey(raw)
		if err != nil {
			return nil, err
		}
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}

	pages, err := s.store.GetPagesByKeys(ctx, keys)
	if err != nil {
		return nil, err
	}
	counts, err := s.store.CountCommentsByPageKeys(ctx, keys)
	if err != nil {
		return nil, err
	}
	targets := make([]store.Target, 0, len(pages))
	for _, p := range pages {
		targets = append(targets, store.Target{Type: store.TargetPage, ID: p.ID})
	}
	sums, err := s.store.ReactionSummaries(ctx, targets)
	if err != nil {
		return nil, err
	}

	out := make(map[string]CountView, len(keys))
	for _, k := range keys {
		cv := CountView{Comments: counts[k], Reactions: map[string]int{}}
		if p := pages[k]; p != nil {
			cv.Reactions = emptyIfNil(sums[store.Target{Type: store.TargetPage, ID: p.ID}])
		}
		out[k] = cv
	}
	return out, nil
}
```

- [ ] **Step 7: 跑服务层测试**

Run: `go test ./internal/comment/`
Expected: PASS

- [ ] **Step 8: HTTP 层测试与实现**

追加到 `internal/httpapi/handlers_comments_test.go`：

```go
func TestThreadAndCounts(t *testing.T) {
	e := newTestEnv(t)
	alice, ck := e.loginAs(1, "alice")

	w := e.do(http.MethodPost, "/api/comments", map[string]any{"key": "/post", "title": "T", "body_md": "root"}, ck)
	require.Equal(t, 201, w.Code)
	root := decodeJSON[map[string]any](t, w)
	rootID := int64(root["id"].(float64))

	// 匿名读线程
	w = e.do(http.MethodGet, "/api/pages/thread?key=/post/", nil)
	require.Equal(t, 200, w.Code, w.Body.String())
	th := decodeJSON[map[string]any](t, w)
	page := th["page"].(map[string]any)
	assert.Equal(t, "/post", page["key"])
	assert.Equal(t, "T", page["title"])
	assert.Equal(t, 1.0, th["total_comments"])
	assert.Nil(t, th["next_cursor"])
	comments := th["comments"].([]any)
	require.Len(t, comments, 1)
	_, hasMD := comments[0].(map[string]any)["body_md"]
	assert.False(t, hasMD, "匿名看不到 body_md")

	// 删除后无子评论 → 整条消失
	require.NoError(t, e.store.SoftDeleteComment(context.Background(), rootID))
	_ = alice
	w = e.do(http.MethodGet, "/api/pages/thread?key=/post", nil)
	th = decodeJSON[map[string]any](t, w)
	assert.Empty(t, th["comments"])
	assert.Equal(t, 0.0, th["total_comments"])

	// 空页面
	w = e.do(http.MethodGet, "/api/pages/thread?key=/nothing", nil)
	require.Equal(t, 200, w.Code)
	assert.Nil(t, decodeJSON[map[string]any](t, w)["page"])

	// 参数错误
	w = e.do(http.MethodGet, "/api/pages/thread?key=/post&limit=abc", nil)
	assert.Equal(t, 400, w.Code)
	w = e.do(http.MethodGet, "/api/pages/thread?key=bad", nil)
	assert.Equal(t, 400, w.Code)

	// counts
	w = e.do(http.MethodGet, "/api/pages/counts?key=/post&key=/other", nil)
	require.Equal(t, 200, w.Code, w.Body.String())
	counts := decodeJSON[map[string]map[string]any](t, w)
	assert.Equal(t, 0.0, counts["/post"]["comments"])
	assert.Equal(t, map[string]any{}, counts["/other"]["reactions"])
	w = e.do(http.MethodGet, "/api/pages/counts", nil)
	assert.Equal(t, 400, w.Code)
}
```

（该测试文件 import 增加 `"context"`。）

追加到 `internal/httpapi/handlers_comments.go`（import 增加 `"strconv"`）：

```go
// GET /api/pages/thread?key=&cursor=&limit=
func (h *handlers) getThread(c *gin.Context) {
	limit := 0
	if s := c.Query("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			writeError(c, apperr.Invalid("limit", "必须是整数"))
			return
		}
		limit = n
	}
	view, err := h.comments.Thread(c.Request.Context(), auth.ViewerFrom(c), c.Query("key"), c.Query("cursor"), limit)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

// GET /api/pages/counts?key=a&key=b
func (h *handlers) getCounts(c *gin.Context) {
	view, err := h.comments.Counts(c.Request.Context(), c.QueryArray("key"))
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}
```

`registerAPI` 增加：

```go
	api.GET("/pages/thread", h.getThread)
	api.GET("/pages/counts", h.getCounts)
```

- [ ] **Step 9: 跑全部测试**

Run: `go test -p 1 ./...`
Expected: PASS

- [ ] **Step 10: 提交**

```bash
git add internal/comment internal/httpapi
git commit -m "feat(comment): 线程读取（顶层分页、递归子树、裁剪拍平）与批量计数"
```

---

### Task 18: 编辑与删除评论

**Files:**
- Modify: `internal/comment/service.go`（Edit、Delete）、`internal/httpapi/handlers_comments.go`（editComment、deleteComment）、`internal/httpapi/server.go`（路由）
- Test: `internal/comment/service_test.go`（追加）, `internal/httpapi/handlers_comments_test.go`（追加）

**Interfaces:**
- Produces:
  ```go
  func (s *Service) Edit(ctx, v *auth.Viewer, id int64, bodyMD string) (*CommentView, error)   // 仅作者
  func (s *Service) Delete(ctx, v *auth.Viewer, id int64) error                                 // 作者或博主
  ```

- [ ] **Step 1: 写失败测试（服务层）**

追加到 `internal/comment/service_test.go`：

```go
func TestEdit(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	alice := mkUser(t, st, 1)
	bob := mkUser(t, st, 2)
	owner := mkUser(t, st, ownerGitHubID)
	c, err := svc.Create(ctx, viewer(alice), comment.CreateParams{Key: "/p", BodyMD: "v1"})
	require.NoError(t, err)

	edited, err := svc.Edit(ctx, viewer(alice), c.ID, "*v2*")
	require.NoError(t, err)
	assert.Contains(t, edited.BodyHTML, "<em>v2</em>")
	assert.NotNil(t, edited.EditedAt)
	assert.Equal(t, "*v2*", *edited.BodyMD)

	_, err = svc.Edit(ctx, viewer(bob), c.ID, "hack")
	assert.True(t, errors.Is(err, apperr.ErrForbidden))
	_, err = svc.Edit(ctx, viewer(owner), c.ID, "owner cannot edit others")
	assert.True(t, errors.Is(err, apperr.ErrForbidden), "博主也不能改别人的话")
	_, err = svc.Edit(ctx, &auth.Viewer{}, c.ID, "x")
	assert.True(t, errors.Is(err, apperr.ErrUnauthorized))
	_, err = svc.Edit(ctx, viewer(alice), c.ID, "  ")
	var v *apperr.Validation
	assert.True(t, errors.As(err, &v))

	require.NoError(t, st.SoftDeleteComment(ctx, c.ID))
	_, err = svc.Edit(ctx, viewer(alice), c.ID, "after delete")
	assert.True(t, errors.Is(err, apperr.ErrNotFound))
	_, err = svc.Edit(ctx, viewer(alice), 9999, "x")
	assert.True(t, errors.Is(err, apperr.ErrNotFound))
}

func TestDelete(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	alice := mkUser(t, st, 1)
	bob := mkUser(t, st, 2)
	owner := mkUser(t, st, ownerGitHubID)
	a, err := svc.Create(ctx, viewer(alice), comment.CreateParams{Key: "/p", BodyMD: "a"})
	require.NoError(t, err)
	b, err := svc.Create(ctx, viewer(bob), comment.CreateParams{Key: "/p", BodyMD: "b"})
	require.NoError(t, err)

	assert.True(t, errors.Is(svc.Delete(ctx, viewer(bob), a.ID), apperr.ErrForbidden))
	assert.True(t, errors.Is(svc.Delete(ctx, &auth.Viewer{}, a.ID), apperr.ErrUnauthorized))
	require.NoError(t, svc.Delete(ctx, viewer(alice), a.ID), "作者删自己的")
	require.NoError(t, svc.Delete(ctx, viewer(owner), b.ID), "博主删别人的")
	assert.True(t, errors.Is(svc.Delete(ctx, viewer(alice), a.ID), apperr.ErrNotFound), "重复删除")
	assert.True(t, errors.Is(svc.Delete(ctx, viewer(alice), 9999), apperr.ErrNotFound))

	banned, err := st.BanUser(ctx, bob.ID, "")
	require.NoError(t, err)
	pg, err := st.GetPageByKey(ctx, "/p")
	require.NoError(t, err)
	c, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: pg.ID, UserID: bob.ID, BodyMD: "x", BodyHTML: "x"})
	require.NoError(t, err)
	assert.True(t, errors.Is(svc.Delete(ctx, viewer(banned), c.ID), apperr.ErrBanned), "被封禁者不能删自己的")
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/comment/ -run 'Edit|Delete'`
Expected: 编译错误

- [ ] **Step 3: 实现服务层**

追加到 `internal/comment/service.go`：

```go
// Edit 编辑自己的评论；博主也不能改别人的。
func (s *Service) Edit(ctx context.Context, v *auth.Viewer, id int64, bodyMD string) (*CommentView, error) {
	if !v.LoggedIn() {
		return nil, apperr.ErrUnauthorized
	}
	if v.Banned() {
		return nil, apperr.ErrBanned
	}
	body, err := validateBody(bodyMD)
	if err != nil {
		return nil, err
	}
	cw, err := s.store.GetCommentWithUser(ctx, id)
	if err != nil {
		return nil, err
	}
	if cw.Deleted() {
		return nil, apperr.ErrNotFound
	}
	if !v.IsUser(cw.UserID) {
		return nil, apperr.ErrForbidden
	}
	html, err := markdown.Render(body)
	if err != nil {
		return nil, fmt.Errorf("渲染 Markdown: %w", err)
	}
	updated, err := s.store.UpdateCommentBody(ctx, id, body, html)
	if err != nil {
		return nil, err
	}
	t := store.Target{Type: store.TargetComment, ID: id}
	sums, mine, err := s.reactionsFor(ctx, v, []store.Target{t})
	if err != nil {
		return nil, err
	}
	return s.view(store.CommentWithUser{Comment: *updated, Author: cw.Author}, v, sums[t], mine[t]), nil
}

// Delete 软删除：作者（未封禁）或博主。
func (s *Service) Delete(ctx context.Context, v *auth.Viewer, id int64) error {
	if !v.LoggedIn() {
		return apperr.ErrUnauthorized
	}
	c, err := s.store.GetComment(ctx, id)
	if err != nil {
		return err
	}
	if c.Deleted() {
		return apperr.ErrNotFound
	}
	isAuthor := v.IsUser(c.UserID)
	switch {
	case isAuthor && v.Banned():
		return apperr.ErrBanned
	case !isAuthor && !v.IsOwner:
		return apperr.ErrForbidden
	}
	return s.store.SoftDeleteComment(ctx, id)
}
```

- [ ] **Step 4: 跑服务层测试**

Run: `go test ./internal/comment/`
Expected: PASS

- [ ] **Step 5: HTTP 层测试与实现**

追加到 `internal/httpapi/handlers_comments_test.go`：

```go
func TestEditAndDeleteComment(t *testing.T) {
	e := newTestEnv(t)
	_, alice := e.loginAs(1, "alice")
	_, bob := e.loginAs(2, "bob")
	_, owner := e.loginAs(e.cfg.OwnerGitHubID, "owner")

	w := e.do(http.MethodPost, "/api/comments", map[string]any{"key": "/post", "body_md": "v1"}, alice)
	require.Equal(t, 201, w.Code)
	id := int64(decodeJSON[map[string]any](t, w)["id"].(float64))
	path := fmt.Sprintf("/api/comments/%d", id)

	w = e.do(http.MethodPatch, path, map[string]any{"body_md": "v2"}, alice)
	require.Equal(t, 200, w.Code, w.Body.String())
	assert.Contains(t, decodeJSON[map[string]any](t, w)["body_html"], "v2")

	w = e.do(http.MethodPatch, path, map[string]any{"body_md": "v3"}, bob)
	assert.Equal(t, 403, w.Code)
	assert.Equal(t, "forbidden", errCode(t, w))

	w = e.do(http.MethodPatch, "/api/comments/abc", map[string]any{"body_md": "v3"}, alice)
	assert.Equal(t, 400, w.Code)

	w = e.do(http.MethodDelete, path, nil, bob)
	assert.Equal(t, 403, w.Code)
	w = e.do(http.MethodDelete, path, nil, owner)
	assert.Equal(t, 204, w.Code)
	w = e.do(http.MethodDelete, path, nil, alice)
	assert.Equal(t, 404, w.Code)
	w = e.do(http.MethodDelete, path, nil)
	assert.Equal(t, 401, w.Code)
}
```

（import 增加 `"fmt"`。）

追加到 `internal/httpapi/handlers_comments.go`：

```go
func parseID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, apperr.Invalid("id", "必须是正整数"))
		return 0, false
	}
	return id, true
}

type editCommentRequest struct {
	BodyMD string `json:"body_md"`
}

// PATCH /api/comments/:id
func (h *handlers) editComment(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	var req editCommentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, apperr.Invalid("body", "JSON 格式错误"))
		return
	}
	view, err := h.comments.Edit(c.Request.Context(), auth.ViewerFrom(c), id, req.BodyMD)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

// DELETE /api/comments/:id
func (h *handlers) deleteComment(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	if err := h.comments.Delete(c.Request.Context(), auth.ViewerFrom(c), id); err != nil {
		writeError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
```

`registerAPI` 增加：

```go
	api.PATCH("/comments/:id", RequireLogin(), RequireNotBanned(), h.editComment)
	api.DELETE("/comments/:id", RequireLogin(), RequireNotBanned(), h.deleteComment)
```

- [ ] **Step 6: 跑全部测试**

Run: `go test -p 1 ./...`
Expected: PASS

- [ ] **Step 7: 提交**

```bash
git add internal/comment internal/httpapi
git commit -m "feat(comment): 编辑与软删除评论"
```

---

### Task 19: Reaction（页面级 + 评论级）

**Files:**
- Create: `internal/httpapi/handlers_reactions.go`
- Modify: `internal/comment/service.go`（React）、`internal/httpapi/handlers_me.go`（handlers 加 `reactLimiter`）、`internal/httpapi/server.go`（路由）
- Test: `internal/comment/service_test.go`（追加）, `internal/httpapi/handlers_reactions_test.go`

**Interfaces:**
- Produces:
  ```go
  type ReactParams struct { TargetType string; TargetID int64; Key, Title, Emoji string }
  type ReactionView struct { Reactions map[string]int; ViewerReactions []string }
  func (s *Service) React(ctx, v *auth.Viewer, p ReactParams, add bool) (*ReactionView, error)
  // httpapi: handlers.reactLimiter *ratelimit.Limiter（60 次/分钟/用户）
  ```

- [ ] **Step 1: 写失败测试（服务层）**

追加到 `internal/comment/service_test.go`：

```go
func TestReact(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	alice := mkUser(t, st, 1)
	bob := mkUser(t, st, 2)

	// 页面还不存在 → 顺手建
	rv, err := svc.React(ctx, viewer(alice), comment.ReactParams{TargetType: "page", Key: "/new/", Title: "New", Emoji: "heart"}, true)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"heart": 1}, rv.Reactions)
	assert.Equal(t, []string{"heart"}, rv.ViewerReactions)
	page, err := st.GetPageByKey(ctx, "/new")
	require.NoError(t, err)
	assert.Equal(t, "New", page.Title)

	rv, err = svc.React(ctx, viewer(bob), comment.ReactParams{TargetType: "page", Key: "/new", Emoji: "heart"}, true)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"heart": 2}, rv.Reactions)
	assert.Equal(t, []string{"heart"}, rv.ViewerReactions)

	rv, err = svc.React(ctx, viewer(alice), comment.ReactParams{TargetType: "page", Key: "/new", Emoji: "heart"}, false)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"heart": 1}, rv.Reactions)
	assert.Equal(t, []string{}, rv.ViewerReactions)
	rv, err = svc.React(ctx, viewer(alice), comment.ReactParams{TargetType: "page", Key: "/new", Emoji: "heart"}, false)
	require.NoError(t, err, "重复移除幂等")
	assert.Equal(t, map[string]int{"heart": 1}, rv.Reactions)

	// 评论级
	c, err := svc.Create(ctx, viewer(alice), comment.CreateParams{Key: "/new", BodyMD: "x"})
	require.NoError(t, err)
	rv, err = svc.React(ctx, viewer(bob), comment.ReactParams{TargetType: "comment", TargetID: c.ID, Emoji: "+1"}, true)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"+1": 1}, rv.Reactions)

	// 错误
	var v *apperr.Validation
	_, err = svc.React(ctx, viewer(bob), comment.ReactParams{TargetType: "comment", TargetID: c.ID, Emoji: "thumbsup"}, true)
	assert.True(t, errors.As(err, &v))
	_, err = svc.React(ctx, viewer(bob), comment.ReactParams{TargetType: "star", TargetID: c.ID, Emoji: "+1"}, true)
	assert.True(t, errors.As(err, &v))
	_, err = svc.React(ctx, viewer(bob), comment.ReactParams{TargetType: "comment", TargetID: 9999, Emoji: "+1"}, true)
	assert.True(t, errors.Is(err, apperr.ErrNotFound))
	require.NoError(t, st.SoftDeleteComment(ctx, c.ID))
	_, err = svc.React(ctx, viewer(bob), comment.ReactParams{TargetType: "comment", TargetID: c.ID, Emoji: "+1"}, true)
	assert.True(t, errors.Is(err, apperr.ErrNotFound), "已删除评论不能点")
	_, err = svc.React(ctx, &auth.Viewer{}, comment.ReactParams{TargetType: "page", Key: "/new", Emoji: "+1"}, true)
	assert.True(t, errors.Is(err, apperr.ErrUnauthorized))
	banned, err := st.BanUser(ctx, bob.ID, "")
	require.NoError(t, err)
	_, err = svc.React(ctx, viewer(banned), comment.ReactParams{TargetType: "page", Key: "/new", Emoji: "+1"}, true)
	assert.True(t, errors.Is(err, apperr.ErrBanned))
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/comment/ -run React`
Expected: 编译错误

- [ ] **Step 3: 实现服务层**

追加到 `internal/comment/service.go`：

```go
type ReactParams struct {
	TargetType string // "page" | "comment"
	TargetID   int64  // comment 时使用
	Key        string // page 时使用
	Title      string // page 时可选
	Emoji      string
}

type ReactionView struct {
	Reactions       map[string]int `json:"reactions"`
	ViewerReactions []string       `json:"viewer_reactions"`
}

// React 添加（add=true）或移除某个 reaction，返回该目标最新汇总。幂等。
func (s *Service) React(ctx context.Context, v *auth.Viewer, p ReactParams, add bool) (*ReactionView, error) {
	if !v.LoggedIn() {
		return nil, apperr.ErrUnauthorized
	}
	if v.Banned() {
		return nil, apperr.ErrBanned
	}
	if !ValidEmoji(p.Emoji) {
		return nil, apperr.Invalid("emoji", "不支持的表情")
	}

	var t store.Target
	switch p.TargetType {
	case string(store.TargetComment):
		c, err := s.store.GetComment(ctx, p.TargetID)
		if err != nil {
			return nil, err
		}
		if c.Deleted() {
			return nil, apperr.ErrNotFound
		}
		t = store.Target{Type: store.TargetComment, ID: c.ID}
	case string(store.TargetPage):
		key, err := NormalizeKey(p.Key)
		if err != nil {
			return nil, err
		}
		title, err := validateTitle(p.Title)
		if err != nil {
			return nil, err
		}
		page, err := s.store.UpsertPage(ctx, key, title)
		if err != nil {
			return nil, err
		}
		t = store.Target{Type: store.TargetPage, ID: page.ID}
	default:
		return nil, apperr.Invalid("target_type", "只能是 page 或 comment")
	}

	var err error
	if add {
		err = s.store.AddReaction(ctx, v.User.ID, t, p.Emoji)
	} else {
		err = s.store.RemoveReaction(ctx, v.User.ID, t, p.Emoji)
	}
	if err != nil {
		return nil, err
	}
	sums, mine, err := s.reactionsFor(ctx, v, []store.Target{t})
	if err != nil {
		return nil, err
	}
	return &ReactionView{Reactions: emptyIfNil(sums[t]), ViewerReactions: emptySliceIfNil(mine[t])}, nil
}
```

- [ ] **Step 4: 跑服务层测试**

Run: `go test ./internal/comment/`
Expected: PASS

- [ ] **Step 5: 写失败测试（HTTP 层）**

`internal/httpapi/handlers_reactions_test.go`：

```go
package httpapi

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReactions_PutDelete(t *testing.T) {
	e := newTestEnv(t)
	_, ck := e.loginAs(1, "alice")

	w := e.do(http.MethodPut, "/api/reactions", map[string]any{"target_type": "page", "key": "/post", "title": "P", "emoji": "heart"}, ck)
	require.Equal(t, 200, w.Code, w.Body.String())
	assert.JSONEq(t, `{"reactions":{"heart":1},"viewer_reactions":["heart"]}`, w.Body.String())

	w = e.do(http.MethodGet, "/api/pages/thread?key=/post", nil, ck)
	th := decodeJSON[map[string]any](t, w)
	assert.Equal(t, map[string]any{"heart": 1.0}, th["page"].(map[string]any)["reactions"])

	w = e.do(http.MethodDelete, "/api/reactions", map[string]any{"target_type": "page", "key": "/post", "emoji": "heart"}, ck)
	require.Equal(t, 200, w.Code)
	assert.JSONEq(t, `{"reactions":{},"viewer_reactions":[]}`, w.Body.String())

	w = e.do(http.MethodPut, "/api/reactions", map[string]any{"target_type": "page", "key": "/post", "emoji": "nope"}, ck)
	assert.Equal(t, 400, w.Code)
	w = e.do(http.MethodPut, "/api/reactions", map[string]any{"target_type": "page", "key": "/post", "emoji": "heart"})
	assert.Equal(t, 401, w.Code)
}

func TestReactions_RateLimited(t *testing.T) {
	e := newTestEnv(t)
	_, ck := e.loginAs(1, "alice")
	var last int
	for i := 0; i < 61; i++ {
		w := e.do(http.MethodPut, "/api/reactions", map[string]any{"target_type": "page", "key": "/post", "emoji": "heart"}, ck)
		last = w.Code
	}
	assert.Equal(t, 429, last)
}
```

- [ ] **Step 6: 实现 HTTP 层**

`internal/httpapi/handlers_reactions.go`：

```go
package httpapi

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/comment"
)

type reactionRequest struct {
	TargetType string `json:"target_type"`
	TargetID   int64  `json:"target_id"`
	Key        string `json:"key"`
	Title      string `json:"title"`
	Emoji      string `json:"emoji"`
}

// PUT /api/reactions（add=true）与 DELETE /api/reactions（add=false）
func (h *handlers) react(add bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		v := auth.ViewerFrom(c)
		if ok, wait := h.reactLimiter.Allow(strconv.FormatInt(v.User.ID, 10)); !ok {
			writeError(c, &apperr.RateLimited{RetryAfter: wait})
			return
		}
		var req reactionRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			writeError(c, apperr.Invalid("body", "JSON 格式错误"))
			return
		}
		view, err := h.comments.React(c.Request.Context(), v, comment.ReactParams{
			TargetType: req.TargetType, TargetID: req.TargetID, Key: req.Key, Title: req.Title, Emoji: req.Emoji,
		}, add)
		if err != nil {
			writeError(c, err)
			return
		}
		c.JSON(http.StatusOK, view)
	}
}
```

修改 `internal/httpapi/handlers_me.go` 的 `handlers`（import `ratelimit`）：

```go
type handlers struct {
	store        *store.Store
	comments     *comment.Service
	reactLimiter *ratelimit.Limiter
}
```

修改 `internal/httpapi/server.go` 的 `registerAPI`（import `ratelimit`、`time`）：

```go
func registerAPI(api *gin.RouterGroup, d Deps) {
	h := &handlers{
		store:        d.Store,
		comments:     d.Comments,
		reactLimiter: ratelimit.New(60, time.Minute),
	}
	api.GET("/me", h.getMe)
	api.PATCH("/me", RequireLogin(), RequireNotBanned(), h.patchMe)
	api.GET("/pages/thread", h.getThread)
	api.GET("/pages/counts", h.getCounts)
	api.POST("/comments", RequireLogin(), RequireNotBanned(), h.createComment)
	api.PATCH("/comments/:id", RequireLogin(), RequireNotBanned(), h.editComment)
	api.DELETE("/comments/:id", RequireLogin(), RequireNotBanned(), h.deleteComment)
	api.PUT("/reactions", RequireLogin(), RequireNotBanned(), h.react(true))
	api.DELETE("/reactions", RequireLogin(), RequireNotBanned(), h.react(false))
}
```

- [ ] **Step 7: 跑全部测试**

Run: `go test -p 1 ./...`
Expected: PASS

- [ ] **Step 8: 提交**

```bash
git add internal/comment internal/httpapi
git commit -m "feat(comment): 页面级与评论级 reaction"
```

---

### Task 20: 管理接口：封禁 / 解封 / 封禁名单

**Files:**
- Create: `internal/httpapi/handlers_admin.go`
- Modify: `internal/comment/service.go`（Ban、Unban、ListBans）、`internal/httpapi/server.go`（路由）
- Test: `internal/comment/service_test.go`（追加）, `internal/httpapi/handlers_admin_test.go`

**Interfaces:**
- Produces:
  ```go
  const MaxReasonChars = 500
  type AdminUserView struct { ID int64; Login, Name, AvatarURL string; BannedAt *time.Time; BanReason *string }   // 无邮箱
  func (s *Service) Ban(ctx, v *auth.Viewer, userID int64, reason string, deleteComments bool) (*AdminUserView, error)
  func (s *Service) Unban(ctx, v *auth.Viewer, userID int64) (*AdminUserView, error)
  func (s *Service) ListBans(ctx, v *auth.Viewer) ([]*AdminUserView, error)
  ```

- [ ] **Step 1: 写失败测试（服务层）**

追加到 `internal/comment/service_test.go`：

```go
func TestBanUnbanList(t *testing.T) {
	svc, st := newService(t, nil)
	ctx := context.Background()
	owner := mkUser(t, st, ownerGitHubID)
	alice := mkUser(t, st, 1)
	bob := mkUser(t, st, 2)
	c, err := svc.Create(ctx, viewer(alice), comment.CreateParams{Key: "/p", BodyMD: "spam"})
	require.NoError(t, err)

	_, err = svc.Ban(ctx, viewer(bob), alice.ID, "x", false)
	assert.True(t, errors.Is(err, apperr.ErrForbidden), "非博主不能封")
	_, err = svc.Ban(ctx, &auth.Viewer{}, alice.ID, "x", false)
	assert.True(t, errors.Is(err, apperr.ErrUnauthorized))
	_, err = svc.Ban(ctx, viewer(owner), owner.ID, "x", false)
	var v *apperr.Validation
	assert.True(t, errors.As(err, &v), "不能封自己")
	_, err = svc.Ban(ctx, viewer(owner), alice.ID, strings.Repeat("r", comment.MaxReasonChars+1), false)
	assert.True(t, errors.As(err, &v))
	_, err = svc.Ban(ctx, viewer(owner), 9999, "x", false)
	assert.True(t, errors.Is(err, apperr.ErrNotFound))

	banned, err := svc.Ban(ctx, viewer(owner), alice.ID, " 刷屏 ", true)
	require.NoError(t, err)
	assert.NotNil(t, banned.BannedAt)
	assert.Equal(t, "刷屏", *banned.BanReason)
	got, err := st.GetComment(ctx, c.ID)
	require.NoError(t, err)
	assert.True(t, got.Deleted(), "delete_comments=true 连带软删")

	list, err := svc.ListBans(ctx, viewer(owner))
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, alice.ID, list[0].ID)
	_, err = svc.ListBans(ctx, viewer(bob))
	assert.True(t, errors.Is(err, apperr.ErrForbidden))

	un, err := svc.Unban(ctx, viewer(owner), alice.ID)
	require.NoError(t, err)
	assert.Nil(t, un.BannedAt)
	got, err = st.GetComment(ctx, c.ID)
	require.NoError(t, err)
	assert.True(t, got.Deleted(), "解封不恢复评论")
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/comment/ -run Ban`
Expected: 编译错误

- [ ] **Step 3: 实现服务层**

追加到 `internal/comment/service.go`：

```go
const MaxReasonChars = 500

// AdminUserView 是封禁相关接口返回的用户；刻意不含邮箱。
type AdminUserView struct {
	ID        int64      `json:"id"`
	Login     string     `json:"login"`
	Name      string     `json:"name"`
	AvatarURL string     `json:"avatar_url"`
	BannedAt  *time.Time `json:"banned_at"`
	BanReason *string    `json:"ban_reason"`
}

func adminView(u *store.User) *AdminUserView {
	return &AdminUserView{ID: u.ID, Login: u.Login, Name: u.Name, AvatarURL: u.AvatarURL, BannedAt: u.BannedAt, BanReason: u.BanReason}
}

func requireOwner(v *auth.Viewer) error {
	if !v.LoggedIn() {
		return apperr.ErrUnauthorized
	}
	if !v.IsOwner {
		return apperr.ErrForbidden
	}
	return nil
}

// Ban 封禁用户；deleteComments 为真时同时软删除其全部评论。仅博主。
func (s *Service) Ban(ctx context.Context, v *auth.Viewer, userID int64, reason string, deleteComments bool) (*AdminUserView, error) {
	if err := requireOwner(v); err != nil {
		return nil, err
	}
	if v.User.ID == userID {
		return nil, apperr.Invalid("id", "不能封禁自己")
	}
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) > MaxReasonChars {
		return nil, apperr.Invalid("reason", fmt.Sprintf("不能超过 %d 字符", MaxReasonChars))
	}
	var banned *store.User
	err := s.store.Tx(ctx, func(tx *store.Store) error {
		u, err := tx.BanUser(ctx, userID, reason)
		if err != nil {
			return err
		}
		if deleteComments {
			if _, err := tx.SoftDeleteUserComments(ctx, userID); err != nil {
				return err
			}
		}
		banned = u
		return nil
	})
	if err != nil {
		return nil, err
	}
	return adminView(banned), nil
}

// Unban 解封；不恢复已删除的评论。仅博主。
func (s *Service) Unban(ctx context.Context, v *auth.Viewer, userID int64) (*AdminUserView, error) {
	if err := requireOwner(v); err != nil {
		return nil, err
	}
	u, err := s.store.UnbanUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	return adminView(u), nil
}

// ListBans 返回封禁名单。仅博主。
func (s *Service) ListBans(ctx context.Context, v *auth.Viewer) ([]*AdminUserView, error) {
	if err := requireOwner(v); err != nil {
		return nil, err
	}
	users, err := s.store.ListBannedUsers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*AdminUserView, 0, len(users))
	for i := range users {
		out = append(out, adminView(&users[i]))
	}
	return out, nil
}
```

- [ ] **Step 4: 跑服务层测试**

Run: `go test ./internal/comment/`
Expected: PASS

- [ ] **Step 5: 写失败测试（HTTP 层）**

`internal/httpapi/handlers_admin_test.go`：

```go
package httpapi

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAdminBanFlow(t *testing.T) {
	e := newTestEnv(t)
	alice, aliceCk := e.loginAs(1, "alice")
	_, bobCk := e.loginAs(2, "bob")
	owner, ownerCk := e.loginAs(e.cfg.OwnerGitHubID, "owner")
	banPath := fmt.Sprintf("/api/admin/users/%d/ban", alice.ID)

	// 非博主 / 匿名
	w := e.do(http.MethodPost, banPath, map[string]any{"reason": "x"}, bobCk)
	assert.Equal(t, 403, w.Code)
	assert.Equal(t, "forbidden", errCode(t, w))
	w = e.do(http.MethodGet, "/api/admin/bans", nil, bobCk)
	assert.Equal(t, 403, w.Code)
	w = e.do(http.MethodGet, "/api/admin/bans", nil)
	assert.Equal(t, 401, w.Code)

	// 博主封禁并删评论
	w = e.do(http.MethodPost, "/api/comments", map[string]any{"key": "/p", "body_md": "spam"}, aliceCk)
	require.Equal(t, 201, w.Code)
	w = e.do(http.MethodPost, banPath, map[string]any{"reason": "刷屏", "delete_comments": true}, ownerCk)
	require.Equal(t, 200, w.Code, w.Body.String())
	body := decodeJSON[map[string]any](t, w)
	assert.NotNil(t, body["banned_at"])
	assert.Equal(t, "刷屏", body["ban_reason"])
	_, hasEmail := body["email"]
	assert.False(t, hasEmail, "管理接口不返回邮箱")

	w = e.do(http.MethodPost, "/api/comments", map[string]any{"key": "/p", "body_md": "again"}, aliceCk)
	assert.Equal(t, 403, w.Code)
	assert.Equal(t, "banned", errCode(t, w))

	w = e.do(http.MethodGet, "/api/pages/thread?key=/p", nil)
	assert.Equal(t, 0.0, decodeJSON[map[string]any](t, w)["total_comments"])

	w = e.do(http.MethodGet, "/api/admin/bans", nil, ownerCk)
	require.Equal(t, 200, w.Code)
	list := decodeJSON[map[string][]map[string]any](t, w)["users"]
	require.Len(t, list, 1)
	assert.Equal(t, "alice", list[0]["login"])
	assert.False(t, strings.Contains(w.Body.String(), `"email"`))

	// 解封
	w = e.do(http.MethodDelete, banPath, nil, ownerCk)
	require.Equal(t, 200, w.Code)
	assert.Nil(t, decodeJSON[map[string]any](t, w)["banned_at"])

	// 封自己
	w = e.do(http.MethodPost, fmt.Sprintf("/api/admin/users/%d/ban", owner.ID), map[string]any{}, ownerCk)
	assert.Equal(t, 400, w.Code)
}
```

- [ ] **Step 6: 实现 HTTP 层**

`internal/httpapi/handlers_admin.go`：

```go
package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/auth"
)

type banRequest struct {
	Reason         string `json:"reason"`
	DeleteComments bool   `json:"delete_comments"`
}

// POST /api/admin/users/:id/ban
func (h *handlers) banUser(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	var req banRequest
	if c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			writeError(c, apperr.Invalid("body", "JSON 格式错误"))
			return
		}
	}
	view, err := h.comments.Ban(c.Request.Context(), auth.ViewerFrom(c), id, req.Reason, req.DeleteComments)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

// DELETE /api/admin/users/:id/ban
func (h *handlers) unbanUser(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		return
	}
	view, err := h.comments.Unban(c.Request.Context(), auth.ViewerFrom(c), id)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

// GET /api/admin/bans
func (h *handlers) listBans(c *gin.Context) {
	list, err := h.comments.ListBans(c.Request.Context(), auth.ViewerFrom(c))
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"users": list})
}
```

`registerAPI` 末尾增加：

```go
	admin := api.Group("/admin", RequireOwner())
	admin.POST("/users/:id/ban", h.banUser)
	admin.DELETE("/users/:id/ban", h.unbanUser)
	admin.GET("/bans", h.listBans)
```

- [ ] **Step 7: 跑全部测试**

Run: `go test -p 1 ./...`
Expected: PASS

- [ ] **Step 8: 提交**

```bash
git add internal/comment internal/httpapi
git commit -m "feat(admin): 封禁、解封与封禁名单（仅博主）"
```

---

### Task 21: `serve` / `migrate` 子命令、会话清理、`/dev` 页面

**Files:**
- Modify: `cmd/blog-comment/serve.go`, `cmd/blog-comment/migrate.go`
- Create: `internal/httpapi/dev.go`, `internal/httpapi/dev/index.html`, `internal/httpapi/dev/app.js`
- Modify: `internal/httpapi/helpers_test.go`（`testEnv` 加 `github`、`comments`、`log` 字段）
- Test: `internal/httpapi/dev_test.go`

**Interfaces:**
- Consumes：`config.FromEnv`、`store.New/Migrate`、`auth.NewSessions/NewGitHub`、`comment.NewService`、`httpapi.NewRouter`。
- Produces：可运行的 `blog-comment serve` 与 `blog-comment migrate`；`ENV=development` 时 `GET /dev`、`GET /dev/app.js`。

- [ ] **Step 1: 写失败测试（dev 页）**

`internal/httpapi/dev_test.go`：

```go
package httpapi

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDevPage_OnlyInDevelopment(t *testing.T) {
	e := newTestEnv(t)
	w := e.do(http.MethodGet, "/dev", nil)
	assert.Equal(t, 404, w.Code, "生产模式不挂载")

	e.cfg.Env = "development"
	e.router = NewRouter(Deps{Cfg: e.cfg, Store: e.store, Sessions: e.sessions, GitHub: e.github, Comments: e.comments, Log: e.log, Version: "test"})
	w = e.do(http.MethodGet, "/dev", nil)
	assert.Equal(t, 200, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "text/html")
	assert.Contains(t, w.Header().Get("Content-Security-Policy"), "default-src 'self'")
	assert.Contains(t, w.Body.String(), "/dev/app.js")

	w = e.do(http.MethodGet, "/dev/app.js", nil)
	assert.Equal(t, 200, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "javascript")
}
```

为此把 `testEnv` 补上字段 `github *auth.GitHub`、`comments *comment.Service`、`log *slog.Logger`，在 `newTestEnv` 里赋值（`log := slog.New(slog.NewTextHandler(io.Discard, nil))`，并把它传给 `Deps.Log`）。

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/httpapi/ -run DevPage`
Expected: 编译错误或 404 断言失败

- [ ] **Step 3: 实现 dev 页**

`internal/httpapi/dev/index.html`：

```html
<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<title>blog-comment 开发页</title>
<style>
  body { font-family: system-ui, sans-serif; max-width: 720px; margin: 2rem auto; padding: 0 1rem; }
  label { display: block; margin: .4rem 0; }
  input, textarea { width: 100%; box-sizing: border-box; }
  textarea { height: 6rem; }
  pre { background: #f4f4f4; padding: .6rem; overflow: auto; max-height: 24rem; }
  button { margin: .2rem .3rem .2rem 0; }
</style>
</head>
<body>
<h1>blog-comment 开发页</h1>
<p>仅 ENV=development 时可见。需要 SITE_ORIGIN 与 PUBLIC_URL 同为本服务地址（如 http://localhost:8080）。</p>
<p id="me">…</p>
<p><a id="login" href="#">用 GitHub 登录</a> · <button id="logout">退出</button></p>

<h2>评论</h2>
<label>页面 key <input id="key" value="/dev-post"></label>
<label>父评论 ID（可选）<input id="parent"></label>
<label>内容 <textarea id="body">**hello** from /dev</textarea></label>
<button id="post">发表</button>
<button id="load">读取线程</button>
<button id="react">给页面点 ❤️</button>
<button id="unreact">取消 ❤️</button>

<h2>结果</h2>
<pre id="out"></pre>
<script src="/dev/app.js"></script>
</body>
</html>
```

`internal/httpapi/dev/app.js`：

```js
const out = document.getElementById('out');
const $ = (id) => document.getElementById(id);
const show = (x) => { out.textContent = typeof x === 'string' ? x : JSON.stringify(x, null, 2); };

async function api(method, path, body) {
  const res = await fetch(path, {
    method,
    credentials: 'include',
    headers: body ? { 'Content-Type': 'application/json' } : {},
    body: body ? JSON.stringify(body) : undefined,
  });
  const text = await res.text();
  let data;
  try { data = JSON.parse(text); } catch { data = text; }
  show({ status: res.status, data });
  return data;
}

async function refreshMe() {
  const me = await api('GET', '/api/me');
  $('me').textContent = me && me.user
    ? `已登录：${me.user.login}${me.is_owner ? '（博主）' : ''}${me.banned ? '（已封禁）' : ''}`
    : '未登录';
}

$('login').href = '/auth/github/login?return_to=' + encodeURIComponent(location.origin + '/dev');
$('logout').onclick = () => api('POST', '/auth/logout').then(refreshMe);
$('post').onclick = () => {
  const parent = $('parent').value.trim();
  api('POST', '/api/comments', {
    key: $('key').value,
    title: 'Dev Post',
    parent_id: parent ? Number(parent) : null,
    body_md: $('body').value,
  });
};
$('load').onclick = () => api('GET', '/api/pages/thread?key=' + encodeURIComponent($('key').value));
$('react').onclick = () => api('PUT', '/api/reactions', { target_type: 'page', key: $('key').value, title: 'Dev Post', emoji: 'heart' });
$('unreact').onclick = () => api('DELETE', '/api/reactions', { target_type: 'page', key: $('key').value, emoji: 'heart' });
refreshMe();
```

`internal/httpapi/dev.go`：

```go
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
```

在 `NewRouter` 的 `registerAPI(api, d)` 之后加：

```go
	if d.Cfg.Development() {
		registerDev(r)
	}
```

- [ ] **Step 4: 跑测试**

Run: `go test ./internal/httpapi/`
Expected: PASS

- [ ] **Step 5: 实现 serve 与 migrate**

`cmd/blog-comment/serve.go`：

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/comment"
	"github.com/senshinya/blog-comment/internal/config"
	"github.com/senshinya/blog-comment/internal/httpapi"
	"github.com/senshinya/blog-comment/internal/store"
)

func runServe(ctx context.Context, _ []string, _ io.Writer) error {
	cfg, err := config.FromEnv()
	if err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(log)

	st, err := store.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()
	if cfg.AutoMigrate {
		if err := st.Migrate(ctx); err != nil {
			return err
		}
	}

	sessions := auth.NewSessions(st, cfg.CookieSecure, cfg.OwnerGitHubID)
	gh := auth.NewGitHub(auth.GitHubConfig{
		ClientID: cfg.GitHubClientID, ClientSecret: cfg.GitHubClientSecret,
		BaseURL: cfg.GitHubBaseURL, APIBaseURL: cfg.GitHubAPIBaseURL,
		PublicURL: cfg.PublicURL, SiteOrigin: cfg.SiteOrigin,
		Secret: cfg.SessionSecret, CookieSecure: cfg.CookieSecure,
	}, st, sessions)
	svc := comment.NewService(st, comment.NopNotifier{}, cfg.OwnerGitHubID)
	router := httpapi.NewRouter(httpapi.Deps{
		Cfg: cfg, Store: st, Sessions: sessions, GitHub: gh, Comments: svc, Log: log, Version: version,
	})

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go sessionJanitor(ctx, st, log)

	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
	log.Info("blog-comment 启动", "addr", cfg.ListenAddr, "version", version, "env", cfg.Env)
	if cfg.OwnerEmail == "" {
		log.Warn("OWNER_EMAIL 未设置，博主通知已关闭")
	}

	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("HTTP 服务退出: %w", err)
		}
		return nil
	case <-ctx.Done():
		log.Info("收到退出信号，开始优雅关闭")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}

// sessionJanitor 启动时和之后每天清理一次过期会话。Plan 2 的 outbox worker 落地后可并入。
func sessionJanitor(ctx context.Context, st *store.Store, log *slog.Logger) {
	run := func() {
		n, err := st.DeleteExpiredSessions(ctx, time.Now())
		if err != nil {
			log.Warn("清理过期会话失败", "err", err)
			return
		}
		if n > 0 {
			log.Info("清理过期会话", "count", n)
		}
	}
	run()
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}
```

`cmd/blog-comment/migrate.go`：

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/senshinya/blog-comment/internal/store"
)

// runMigrate 只需要 DATABASE_URL，不要求完整配置。
func runMigrate(ctx context.Context, _ []string, stdout io.Writer) error {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return errors.New("DATABASE_URL 未设置")
	}
	st, err := store.New(ctx, url)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "migration 完成")
	return nil
}
```

- [ ] **Step 6: 编译与手动冒烟**

```bash
go build ./... && go vet ./...
```

在 GitHub 上建一个开发用 OAuth App（Homepage `http://localhost:8080`，callback `http://localhost:8080/auth/github/callback`），然后：

```bash
export DATABASE_URL="postgres://$USER@localhost:5432/blog_comment?sslmode=disable"
export SESSION_SECRET="$(openssl rand -hex 32)"
export GITHUB_CLIENT_ID=... GITHUB_CLIENT_SECRET=...
export SITE_ORIGIN=http://localhost:8080 PUBLIC_URL=http://localhost:8080
export OWNER_GITHUB_ID=$(curl -s https://api.github.com/users/senshinya | python3 -c 'import sys,json;print(json.load(sys.stdin)["id"])')
export SMTP_HOST=localhost SMTP_PORT=1025 SMTP_USERNAME=x SMTP_PASSWORD=x SMTP_FROM="Blog <noreply@localhost>"
export COOKIE_SECURE=false ENV=development
go run ./cmd/blog-comment migrate
go run ./cmd/blog-comment serve
```

另开终端：`curl -s localhost:8080/healthz` 应返回 `{"status":"ok","version":"dev"}`。浏览器打开 `http://localhost:8080/dev`，点登录走完 GitHub 授权回到 /dev 显示「已登录」，发一条评论、读线程、点 ❤️ 都应返回 2xx。Ctrl-C 后日志出现「开始优雅关闭」。

- [ ] **Step 7: 提交**

```bash
git add cmd internal/httpapi
git commit -m "feat: serve/migrate 子命令、会话清理与 /dev 验收页"
```

---

### Task 22: Dockerfile、compose 服务条目、CI、README

**Files:**
- Create: `Dockerfile`, `.dockerignore`, `.github/workflows/ci.yml`, `.github/workflows/docker.yml`, `README.md`
- Modify: `docker-compose.yml`（加 `app` 服务）

**Interfaces:**
- Produces：`ghcr.io/senshinya/blog-comment` 多架构镜像；CI 在 push/PR 上跑测试与构建。

- [ ] **Step 1: Dockerfile**

`Dockerfile`：

```dockerfile
# syntax=docker/dockerfile:1

# 在宿主架构上交叉编译，不走 QEMU
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /out/blog-comment ./cmd/blog-comment

FROM gcr.io/distroless/static-debian12:nonroot
LABEL org.opencontainers.image.source="https://github.com/senshinya/blog-comment"
COPY --from=build /out/blog-comment /blog-comment
EXPOSE 8080
ENTRYPOINT ["/blog-comment"]
CMD ["serve"]
```

`.dockerignore`：

```
.git
.github
bin
dist
docs
*.md
.env
```

- [ ] **Step 2: compose 加服务条目**

在 `docker-compose.yml` 的 `services:` 下追加（`profiles` 让默认 `docker compose up` 只起依赖，`--profile app` 才起服务）：

```yaml
  app:
    build: .
    profiles: ["app"]
    ports:
      - "8080:8080"
    environment:
      DATABASE_URL: postgres://blog:blog@postgres:5432/blog_comment?sslmode=disable
      SESSION_SECRET: ${SESSION_SECRET:-dev-secret-change-me-0123456789abcdef}
      GITHUB_CLIENT_ID: ${GITHUB_CLIENT_ID}
      GITHUB_CLIENT_SECRET: ${GITHUB_CLIENT_SECRET}
      SITE_ORIGIN: http://localhost:8080
      PUBLIC_URL: http://localhost:8080
      OWNER_GITHUB_ID: ${OWNER_GITHUB_ID}
      SMTP_HOST: mailpit
      SMTP_PORT: "1025"
      SMTP_USERNAME: x
      SMTP_PASSWORD: x
      SMTP_FROM: "Blog <noreply@localhost>"
      COOKIE_SECURE: "false"
      ENV: development
    depends_on:
      postgres:
        condition: service_healthy
```

- [ ] **Step 3: CI workflow**

`.github/workflows/ci.yml`：

```yaml
name: CI

on:
  push:
  pull_request:
  workflow_call:

jobs:
  test:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: postgres:16-alpine
        env:
          POSTGRES_USER: blog
          POSTGRES_PASSWORD: blog
          POSTGRES_DB: blog_comment_test
        ports:
          - 5432:5432
        options: >-
          --health-cmd "pg_isready -U blog"
          --health-interval 5s
          --health-timeout 5s
          --health-retries 10
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version: stable
      - run: go vet ./...
      - uses: golangci/golangci-lint-action@v7
        with:
          version: latest
      - run: go test -race -p 1 ./...
        env:
          TEST_DATABASE_URL: postgres://blog:blog@localhost:5432/blog_comment_test?sslmode=disable
      - run: go run golang.org/x/vuln/cmd/govulncheck@latest ./...

  docker-build:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: docker/setup-buildx-action@v3
      - uses: docker/build-push-action@v6
        with:
          context: .
          push: false
          platforms: linux/amd64
          cache-from: type=gha
          cache-to: type=gha,mode=max
```

`.github/workflows/docker.yml`：

```yaml
name: Docker

on:
  push:
    branches: [main]
    tags: ['v*']

jobs:
  ci:
    uses: ./.github/workflows/ci.yml

  push:
    needs: ci
    runs-on: ubuntu-latest
    permissions:
      contents: read
      packages: write
    steps:
      - uses: actions/checkout@v4
      - uses: docker/setup-buildx-action@v3
      - uses: docker/login-action@v3
        with:
          registry: ghcr.io
          username: ${{ github.actor }}
          password: ${{ secrets.GITHUB_TOKEN }}
      - id: meta
        uses: docker/metadata-action@v5
        with:
          images: ghcr.io/${{ github.repository }}
          tags: |
            type=raw,value=latest,enable={{is_default_branch}}
            type=sha,prefix=sha-
            type=semver,pattern={{version}}
            type=semver,pattern={{major}}.{{minor}}
      - uses: docker/build-push-action@v6
        with:
          context: .
          platforms: linux/amd64,linux/arm64
          push: true
          tags: ${{ steps.meta.outputs.tags }}
          labels: ${{ steps.meta.outputs.labels }}
          build-args: VERSION=${{ steps.meta.outputs.version }}
          cache-from: type=gha
          cache-to: type=gha,mode=max
```

- [ ] **Step 4: README**

`README.md`：

````markdown
# blog-comment

自托管的博客评论服务（Go + Gin + PostgreSQL），用于替代 giscus。GitHub 登录、无限层级评论、reaction、邮件通知、封禁。

设计文档：`docs/superpowers/specs/2026-08-20-blog-comment-backend-design.md`

## 本地开发

依赖：Go ≥ 1.24、PostgreSQL ≥ 14。有 Docker 时 `docker compose up -d` 起 PostgreSQL 与 mailpit；没有时用 Homebrew：

```bash
brew install postgresql@17 && brew services start postgresql@17
/opt/homebrew/opt/postgresql@17/bin/createdb blog_comment
/opt/homebrew/opt/postgresql@17/bin/createdb blog_comment_test
```

在 GitHub 建一个开发用 OAuth App：Homepage `http://localhost:8080`，callback `http://localhost:8080/auth/github/callback`。

```bash
export DATABASE_URL="postgres://$USER@localhost:5432/blog_comment?sslmode=disable"
export SESSION_SECRET="$(openssl rand -hex 32)"
export GITHUB_CLIENT_ID=... GITHUB_CLIENT_SECRET=...
export SITE_ORIGIN=http://localhost:8080 PUBLIC_URL=http://localhost:8080   # 用 /dev 页时两者相同
export OWNER_GITHUB_ID=<你的 GitHub 数字 ID>
export SMTP_HOST=localhost SMTP_PORT=1025 SMTP_USERNAME=x SMTP_PASSWORD=x SMTP_FROM="Blog <noreply@localhost>"
export COOKIE_SECURE=false ENV=development
go run ./cmd/blog-comment serve
```

打开 http://localhost:8080/dev 手工验收。

## 测试

```bash
export TEST_DATABASE_URL="postgres://$USER@localhost:5432/blog_comment_test?sslmode=disable"
make test      # go test -race -p 1 ./...
make lint
```

未设置 `TEST_DATABASE_URL` 时数据库集成测试会跳过。

## 部署

镜像：`ghcr.io/senshinya/blog-comment`（`latest`、`sha-<short>`、`vX.Y.Z`），`linux/amd64` 与 `linux/arm64`。

```bash
docker run -d --name blog-comment -p 8080:8080 --env-file .env ghcr.io/senshinya/blog-comment:latest
```

环境变量见设计文档 2.5 节。`AUTO_MIGRATE=true`（默认）时启动即执行 migration。健康检查 `GET /healthz`。

## 子命令

| 命令 | 作用 |
|---|---|
| `serve` | 启动服务 |
| `migrate` | 只跑 migration（只需 `DATABASE_URL`） |
| `version` | 打印版本 |
````

- [ ] **Step 5: 验证**

```bash
go build ./... && go vet ./... && go test -p 1 ./...
```

本机没有 Docker，`docker build` 由 CI 的 `docker-build` job 验证。推送到 GitHub 后确认 CI 两个 job 均绿；推到 `main` 后 `Docker` workflow 应在 GHCR 产出 `latest` 与 `sha-*` 标签。

- [ ] **Step 6: 提交**

```bash
git add Dockerfile .dockerignore docker-compose.yml .github README.md
git commit -m "build: Dockerfile、compose 服务条目、CI 与 GHCR 镜像推送"
```

---

## 自检记录

**Spec 覆盖（本计划范围内）**

| Spec 节 | 任务 |
|---|---|
| 2.1 子命令 serve/migrate | Task 1, 21（import-giscus、rerender → Plan 3） |
| 2.2 仓库布局 | 文件结构表 |
| 2.3 选型 | Task 1, 3, 4, 12, 13 |
| 2.4 部署、healthz、优雅退出 | Task 14, 21, 22 |
| 2.5 配置 | Task 2 |
| 2.6 CI 与镜像 | Task 22 |
| 3.1–3.6 六张表 | Task 3（DDL）、6–10（读写） |
| 3.7 key 规范化 | Task 5 |
| 3.8 不建表的部分 | Task 11（内存限速）、13（state cookie）、16（评论限速查表） |
| 4.1 登录流程 | Task 13 |
| 4.2–4.4 cookie、中间件、清理、退出 | Task 12, 21 |
| 4.5 权限规则 | Task 16–20 的 service 方法 |
| 4.6 封禁 | Task 20 |
| 4.7 限速 | Task 11, 13, 16, 19 |
| 5 Markdown 渲染 | Task 4（rerender → Plan 3） |
| 6 评论树读取 | Task 9, 17 |
| 7.1 错误格式 | Task 14 |
| 7.2–7.7 API | Task 13, 14, 15, 16, 17, 18, 19, 20 |
| 7.8 /unsubscribe | Plan 2；/healthz、/dev → Task 14, 21 |
| 7.9 中间件顺序、CORS | Task 14 |
| 7.10 校验上限 | Task 5, 16, 17, 20 |
| 8 邮件 | Plan 2（Task 16 留 Notifier 钩子） |
| 9 导入器 | Plan 3（Task 9 的 CreatedAt / GitHubNodeID 已预留） |
| 10 错误处理 | Task 14, 21 |
| 11 安全 | Task 4, 12, 13, 14, 20 |
| 12 可观测性 | Task 14, 21 |
| 13 测试 | 每个任务；CI → Task 22 |

**与 spec 的两处已知偏差**
- 过期会话清理：spec 写由 outbox worker 顺带做；Plan 1 没有 worker，先放在 `serve` 的独立 goroutine 里（Task 21），Plan 2 可并入。
- `/dev` 页的 CSP 在 `default-src 'self'` 之外放行了内联样式（`style-src 'self' 'unsafe-inline'`），仅开发环境挂载，不影响生产。

**下一步**：Plan 2（邮件通知：outbox、worker、SMTP、模板、退订，实现 `comment.Notifier`）与 Plan 3（giscus 导入器 + `rerender`）在本计划落地后另写。
