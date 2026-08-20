# blog-comment

自托管的博客评论服务（Go + Gin + PostgreSQL），用于替代 giscus。GitHub 登录、无限层级评论、reaction、封禁均已实现；邮件通知与 giscus 一次性导入评论是后续计划，见下文「未实现的功能」。

设计文档：`docs/superpowers/specs/2026-08-20-blog-comment-backend-design.md`

## 本地开发

依赖：Go ≥ 1.25、PostgreSQL ≥ 14。有 Docker 时 `docker compose up -d` 起 PostgreSQL 与 mailpit；没有时用 Homebrew：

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

也可以用 compose 直接起完整服务（构建镜像并加 `postgres`、`mailpit` 依赖）：

```bash
docker compose --profile app up -d --build
```

`app` 服务默认不随 `docker compose up` 启动（见 `docker-compose.yml` 里的 `profiles: ["app"]`），只起 `postgres` 与 `mailpit` 供本机 `go run` 使用；要连服务本身一起起来才加 `--profile app`。

## 环境变量

与 `internal/config/config.go` 中的校验逻辑一一对应；未列出的变量该文件不会读取。

| 变量 | 必填 | 说明 |
|---|---|---|
| `DATABASE_URL` | 是 | PostgreSQL 连接串 |
| `SESSION_SECRET` | 是 | ≥ 32 字节随机串；签名 OAuth state、派生退订密钥 |
| `GITHUB_CLIENT_ID` / `GITHUB_CLIENT_SECRET` | 是 | GitHub OAuth App |
| `GITHUB_BASE_URL` | 否，默认 `https://github.com` | 测试时可指向伪造服务 |
| `GITHUB_API_BASE_URL` | 否，默认 `https://api.github.com` | 测试时可指向伪造服务 |
| `SITE_ORIGIN` | 是 | 博客站点 origin（`http(s)://host`，不能带路径/query/fragment）；用于 CORS 白名单、`return_to` 校验 |
| `PUBLIC_URL` | 是 | 本服务对外可访问的 origin；用于 OAuth 回调地址 |
| `OWNER_GITHUB_ID` | 是 | 博主的 GitHub 数字 ID（正整数，`curl https://api.github.com/users/<login>` 返回的 `id`） |
| `OWNER_EMAIL` | 否，默认空 | 未设置时启动日志会 warn「博主通知已关闭」；邮件通知功能本身尚未实现，见下文 |
| `SMTP_HOST` / `SMTP_PORT` / `SMTP_USERNAME` / `SMTP_PASSWORD` / `SMTP_FROM` | 是 | 目前必须提供合法值才能通过启动校验，但服务尚未实际发信（见下文「未实现的功能」） |
| `COOKIE_SECURE` | 否，默认 `true` | 本地 http 开发需设为 `false` |
| `ENV` | 否，默认 `production` | `production` 或 `development`；`development` 会额外挂载 `/dev` 手工验收页 |
| `LISTEN_ADDR` | 否，默认 `:8080` | HTTP 监听地址 |
| `AUTO_MIGRATE` | 否，默认 `true` | 启动时是否自动执行 migration |
| `LOG_LEVEL` | 否，默认 `info` | `debug`/`info`/`warn`/`error` |
| `TRUSTED_PROXIES` | 否，默认 `127.0.0.1/32,::1/128,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16` | 反向代理 IP/CIDR 列表，逗号分隔；非法条目会导致启动失败，详见「部署」 |

配置在启动时一次性校验，缺失或非法项会全部列出后拒绝启动；日志中不打印配置值。

## 子命令

| 命令 | 作用 |
|---|---|
| `serve` | 启动 HTTP 服务 |
| `migrate` | 只执行数据库 migration 后退出（只需 `DATABASE_URL`） |
| `version` | 打印版本号 |

## 测试

```bash
export TEST_DATABASE_URL="postgres://$USER@localhost:5432/blog_comment_test?sslmode=disable"
make test      # go test -race -p 1 ./...
make lint
```

未设置 `TEST_DATABASE_URL` 时，需要数据库的集成测试会跳过。测试必须以 `-p 1` 串行运行：多个包共用同一个测试库，各自在用例前后 `TRUNCATE`，并行会互相踩踏。

## 部署

镜像：`ghcr.io/senshinya/blog-comment`（标签 `latest`、`sha-<short>`，`v*` tag 上还会打 `X.Y.Z` 与 `X.Y`），支持 `linux/amd64` 与 `linux/arm64`，基于 `gcr.io/distroless/static-debian12:nonroot` 以非 root 用户运行。

```bash
docker run -d --name blog-comment -p 8080:8080 --env-file .env ghcr.io/senshinya/blog-comment:latest
```

环境变量见上表。`AUTO_MIGRATE=true`（默认）时启动即执行 migration，无需单独跑 `migrate` 子命令。健康检查 `GET /healthz`，响应体带当前版本号。

### 反向代理与 `TRUSTED_PROXIES`

服务在反向代理后面时，`TRUSTED_PROXIES` 必须列出该代理的 IP 或 CIDR，`X-Forwarded-For` 才会被采信；否则所有请求的客户端 IP 都是代理自己的地址。登录限速（10 次/分钟）按客户端 IP 计数，一旦取不到真实 IP，全站访客会共用同一个桶，一个人多点几下就把其他人挡在门外。

代理前面还挂着 Cloudflare 时，回源 IP 是 Cloudflare 的边缘节点：要么在代理层用 `CF-Connecting-IP` 覆写 `X-Forwarded-For`（推荐，列表只需信任本地代理），要么把 Cloudflare 的[公开 IP 段](https://www.cloudflare.com/ips/)一并写进 `TRUSTED_PROXIES`。

`TRUSTED_PROXIES` 的每个条目在启动时校验，必须能被解析成 IP（如 `192.168.1.1`）或 CIDR（如 `10.0.0.0/8`）；出现非法条目、或设置了但一个有效条目都没有（例如只写了逗号），启动会直接失败并列出问题条目。

## 未实现的功能

以下能力在设计文档中有描述，但本仓库当前代码尚未实现，属于后续计划：

- **邮件通知**：`comment.Notifier` 接口已预留（`internal/comment/service.go`），当前服务始终使用空实现 `NopNotifier`，不会真正发信；outbox、worker、SMTP 发送、退订等在后续计划中落地。
- **giscus 导入器**：一次性从 giscus/GitHub Discussions 导入历史评论的 `import-giscus` 子命令尚未实现；数据模型中的 `CreatedAt`、`GitHubNodeID` 等字段已为此预留。

## CI 与镜像

`.github/workflows/ci.yml`：push / PR 上跑 `go vet`、`golangci-lint`、`go test -race -p 1 ./...`（`services: postgres` 提供 `TEST_DATABASE_URL`）、`govulncheck`，以及只构建不推送的 `docker build`（验证 Dockerfile）。

`.github/workflows/docker.yml`：push 到 `main` 或 `v*` tag 时，先复用 `ci.yml` 确认测试通过，再用 `GITHUB_TOKEN` 推送多架构镜像到 GHCR。
