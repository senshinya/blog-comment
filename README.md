# blog-comment

自托管的博客评论服务（Go + Gin + PostgreSQL），用于替代 giscus。GitHub 登录、无限层级评论、reaction、封禁、邮件通知与 giscus 一次性导入均已实现。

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

服务配置与 `internal/config/config.go` 中的校验逻辑一一对应；导入命令专用变量在表中另行注明。

| 变量 | 必填 | 说明 |
|---|---|---|
| `DATABASE_URL` | 服务、migration、正式导入、rerender 时必填 | PostgreSQL 连接串；`import-giscus --dry-run` 不读取 |
| `SESSION_SECRET` | 是 | ≥ 32 字节随机串；签名 OAuth state、派生退订密钥 |
| `GITHUB_CLIENT_ID` / `GITHUB_CLIENT_SECRET` | 是 | GitHub OAuth App |
| `GITHUB_BASE_URL` | 否，默认 `https://github.com` | 测试时可指向伪造服务 |
| `GITHUB_API_BASE_URL` | 否，默认 `https://api.github.com` | 测试时可指向伪造服务 |
| `SITE_ORIGIN` | 服务必填；导入可选 | 博客站点 origin（`http(s)://host`，不能带路径/query/fragment）；用于 CORS 白名单、`return_to` 校验，导入时还可用于抓取页面 `og:title` |
| `PUBLIC_URL` | 是 | 本服务对外可访问的 origin；用于 OAuth 回调地址 |
| `OWNER_GITHUB_ID` | 是 | 博主的 GitHub 数字 ID（正整数，`curl https://api.github.com/users/<login>` 返回的 `id`） |
| `OWNER_EMAIL` | 否，默认空 | 博主通知收件地址；未设置时启动日志会 warn「博主通知已关闭」 |
| `SMTP_HOST` / `SMTP_PORT` / `SMTP_USERNAME` / `SMTP_PASSWORD` / `SMTP_FROM` | 是 | SMTP 连接与发件人配置；用户名非空时自动协商 AUTH |
| `COOKIE_SECURE` | 否，默认 `true` | 本地 http 开发需设为 `false` |
| `ENV` | 否，默认 `production` | `production` 或 `development`；`development` 会额外挂载 `/dev` 手工验收页 |
| `LISTEN_ADDR` | 否，默认 `:8080` | HTTP 监听地址 |
| `AUTO_MIGRATE` | 否，默认 `true` | 启动时是否自动执行 migration |
| `LOG_LEVEL` | 否，默认 `info` | `debug`/`info`/`warn`/`error` |
| `TRUSTED_PROXIES` | 否，默认 `127.0.0.1/32,::1/128,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16` | 反向代理 IP/CIDR 列表，逗号分隔；非法条目会导致启动失败，详见「部署」 |
| `GITHUB_TOKEN` | 导入时必填 | GitHub token，仅由 `import-giscus` 读取；所需权限见「导入 giscus 历史数据」 |
| `GITHUB_GRAPHQL_URL` | 否，默认 `https://api.github.com/graphql` | `import-giscus` 的 GraphQL 端点；主要供测试/本地开发覆盖，生产应保持 HTTPS，只有 localhost 或回环 IP 允许 HTTP |

配置在启动时一次性校验，缺失或非法项会全部列出后拒绝启动；日志中不打印配置值。

## 邮件通知

邮件只在评论创建成功时触发；编辑、删除、reaction 和导入均不发信。一条评论最多产生以下两封邮件，并且只通知直接父评论作者：

- `owner_new_comment` 发往 `OWNER_EMAIL`，条件是该地址已配置且评论者不是博主。
- `reply` 发往父评论作者，条件是评论有 `parent_id`、父作者不是评论者本人、父作者有邮箱、已开启 `notify_replies` 且未被封禁。父作者是博主且已配置 `OWNER_EMAIL` 时，由上一封博主通知覆盖，不再重复发送；未配置 `OWNER_EMAIL` 时，博主按普通用户处理。

`OWNER_EMAIL` 为空只会关闭 `owner_new_comment`；符合上述条件的普通回复通知仍会发送。SMTP 端口 `465` 使用隐式 TLS，`587` 强制 STARTTLS，其他端口（包括本地 Mailpit 的 `1025`）使用机会式 TLS。

邮件先写入 outbox，再由后台 worker 发送。失败后分别等待 1 分钟、5 分钟、30 分钟和 2 小时重试；第 5 次发送失败后状态变为 `dead`，不再重试。回复通知带有 `/unsubscribe` 退订链接，访问后会关闭该用户的回复通知。

本地可启动 Mailpit 接收测试邮件；compose 配置允许 app 使用任意开发凭据完成 SMTP AUTH：

```bash
docker compose up -d mailpit
```

Web UI：http://localhost:8025

## 子命令

| 命令 | 作用 |
|---|---|
| `serve` | 启动 HTTP 服务 |
| `migrate` | 只执行数据库 migration 后退出（只需 `DATABASE_URL`） |
| `import-giscus` | 从 GitHub Discussions 导入 giscus 历史数据 |
| `rerender` | 用当前渲染规则重新生成全部评论的 `body_html` |
| `version` | 打印版本号 |

## 导入 giscus 历史数据

先用 `--dry-run` 检查各 Discussion 标题到页面路径的映射；确认无误后去掉该参数正式写入数据库。`--category` 可重复指定，处理顺序与命令行顺序一致。

```bash
printf 'GitHub token: '
IFS= read -rs GITHUB_TOKEN
printf '\n'
export GITHUB_TOKEN

blog-comment import-giscus \
  --repo owner/blog \
  --category Announcements \
  --category Memos \
  --dry-run

export DATABASE_URL="postgres://$USER@localhost:5432/blog_comment?sslmode=disable"
blog-comment import-giscus \
  --repo owner/blog \
  --category Announcements \
  --category Memos
```

不要把真实 token 直接写进命令行或 shell 历史；上例用隐藏输入，部署环境应交给 secret manager 注入。GitHub token 的最小权限取决于类型：classic PAT 导入公开仓库需 `public_repo`，私有仓库需 `repo`；fine-grained PAT 需选择目标仓库并授予 `Discussions: read`，另因导入器会检查 commit 历史来补全用户邮箱，还需 `Contents: read`。权限依据见 GitHub 的 [GraphQL Discussions 指南](https://docs.github.com/en/graphql/guides/using-the-graphql-api-for-discussions) 和 [GraphQL 认证说明](https://docs.github.com/en/graphql/guides/forming-calls-with-graphql)。

可选设置 `SITE_ORIGIN=https://blog.example.com`，导入器会按映射后的页面路径抓取 `og:title`；不设置时，新建页面的标题为空，且空标题不会覆盖数据库中已有标题。命令会逐条打印 Discussion 编号、标题与映射结果，私有标题敏感时不要共享完整输出。

正式导入可安全重跑：同一 GitHub node 的评论和相同 reaction 不会重复；页面标题、用户资料以及相同优先级的导入邮箱可能随最新数据刷新，OAuth 写入的邮箱不会被导入覆盖。导入过程不会产生邮件通知。以后渲染规则变化时，可用 `blog-comment rerender` 重新生成全部评论的 `body_html`。

## 重新渲染评论

Markdown 渲染或消毒规则变化后，使用 `rerender` 按当前规则重新生成全部评论（包括已软删除评论）的 `body_html`。命令只需要 `DATABASE_URL`；`--batch` 控制每批读取条数，默认 500，范围为 1–10000。

```bash
export DATABASE_URL="postgres://$USER@localhost:5432/blog_comment?sslmode=disable"
blog-comment rerender --batch 500
```

命令只写入 HTML 确实变化的评论，不改 `body_md` 或 `edited_at`，并在每批后打印进度。整个扫描与更新在同一事务中进行，并持有 `comments` 写锁：它会先等待正在执行的评论写入完成，随后阻塞新的评论发布、编辑、删除及其他 rerender，直到整次操作提交。应先确认所有应用实例都已使用新渲染规则，并优先在维护窗口执行；期间评论写请求可能等待或超时。

提交前发生的渲染、数据库、上下文或进度输出错误会回滚全部更新。若在 COMMIT 前后发生网络中断或上下文取消，命令可能无法确定事务是否已提交；rerender 是幂等的，可安全重跑。最终汇总在确认事务提交后输出；若只有最终汇总写入失败，命令会明确提示数据库已提交。再次运行会跳过已经符合当前规则的评论。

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

## CI 与镜像

`.github/workflows/ci.yml`：push / PR 上跑 `go vet`、`golangci-lint`、`go test -race -p 1 ./...`（`services: postgres` 提供 `TEST_DATABASE_URL`）、`govulncheck`，以及只构建不推送的 `docker build`（验证 Dockerfile）。

`.github/workflows/docker.yml`：push 到 `main` 或 `v*` tag 时，先复用 `ci.yml` 确认测试通过，再用 `GITHUB_TOKEN` 推送多架构镜像到 GHCR。
