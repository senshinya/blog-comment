# blog-comment 后端设计

日期：2026-08-20
状态：已实现；公开评论接口由 `2026-08-22-public-comment-experience-design.md` 修订
范围：Go 评论服务 + giscus 导入器。博客侧（blog-clarity）的前端接入另开 spec，本文第 7 节的 API 即其契约。

## 1. 目标与范围

用一个自托管的 Go 服务替代 blog.shinya.click 正在使用的 giscus，提供：

- GitHub OAuth 登录，一次登录全站有效（90 天滑动会话）。
- 无限层级评论（数据模型无上限；写入时 depth ≤ 50 作护栏）。
- 页面级与评论级 reaction，表情集沿用 GitHub 的 8 个。
- 邮件通知：任何新评论通知博主；回复通知被回复者。
- 博主可删除任意评论、封禁用户。
- 从 giscus（GitHub Discussions）一次性导入历史评论、用户与 reaction。
- PostgreSQL 作为唯一持久化存储，Docker 部署。

### 1.1 不做的事

- 博客前端组件（下一份 spec）。
- 多站点租户、独立管理后台（封禁等操作通过 API，将来由博客评论区内的小面板调用）。
- 实时推送、图片上传、匿名评论、@ 提及、祖先链通知。
- 评论 HTML 的语法高亮（服务端给出素 `<pre><code class="language-x">`）。
- 子树懒加载（schema 已能支持，需要时再加 `GET /api/comments/:id/thread`）。
- metrics 端点。

## 2. 架构与部署

### 2.1 形状

单个 Go 二进制，四个子命令：

| 子命令 | 作用 |
|---|---|
| `serve` | 启动 HTTP 服务与 outbox 邮件 worker |
| `migrate` | 执行未运行的数据库 migration 后退出 |
| `import-giscus` | 从 GitHub Discussions 导入历史数据 |
| `rerender` | 分批用当前渲染规则重新生成所有评论的 `body_html` |

运行时只有一个进程：Gin HTTP server + 一个 outbox worker goroutine。唯一外部依赖是 PostgreSQL ≥ 14。没有 Redis、没有外部队列。

`serve` 启动顺序：加载并校验配置 → 连接 PG → （`AUTO_MIGRATE=true` 时）执行 migration → 启动 worker → 监听。任一步失败直接退出并说明原因。

### 2.2 仓库布局

```
cmd/blog-comment/main.go       入口，子命令分发
internal/
  config/        环境变量 → Config，启动时整体校验
  httpapi/       Gin 路由、handler、中间件（CORS、session、限速、错误映射）
  auth/          GitHub OAuth 流程、session 签发与校验
  comment/       评论、页面、reaction、封禁的领域逻辑与权限判断
  markdown/      goldmark 渲染 + bluemonday 消毒
  notify/        事件 → 收件人 → 写 outbox；worker 取件经 SMTP 发出；邮件模板
  store/         pgx 访问层，手写 SQL，一个领域一个文件
  importer/      giscus → PG 导入逻辑（GitHub GraphQL）
migrations/      带序号的 SQL 文件，embed 进二进制
Dockerfile       多阶段构建，最终镜像 distroless/static
docker-compose.yml   本地开发：postgres + mailpit（+ 服务本身可选）
.github/workflows/ci.yml        测试与静态检查
.github/workflows/docker.yml    构建并推送镜像到 GHCR
```

### 2.3 技术选型

- Go ≥ 1.22
- HTTP：`github.com/gin-gonic/gin`
- PostgreSQL：`github.com/jackc/pgx/v5`（`pgxpool`），手写 SQL，不用 ORM / sqlc
- Migration：`github.com/pressly/goose/v3` 库模式，SQL 文件 embed
- OAuth：`golang.org/x/oauth2` + GitHub endpoint
- Markdown：`github.com/yuin/goldmark`（GFM 扩展）+ `github.com/microcosm-cc/bluemonday`
- SMTP：`github.com/wneessen/go-mail`
- 日志：标准库 `log/slog`，JSON 到 stdout

### 2.4 部署

- 生产：`comment.shinya.click` → 反向代理（TLS 终结）→ 容器 `:8080`。与博客 `blog.shinya.click` 同站不同源（eTLD+1 都是 `shinya.click`）。
- 本地：`docker compose up` 起 PostgreSQL 与 mailpit（SMTP `:1025`，Web UI `:8025`）；Go 服务本地 `go run` 或也进 compose。GitHub OAuth App 开发与生产各建一个，回调分别为 `http://localhost:8080/auth/github/callback` 与 `https://comment.shinya.click/auth/github/callback`。
- 健康检查 `GET /healthz`：PG 可达返回 200，否则 503。
- 优雅退出：收到 SIGTERM/SIGINT → `http.Server.Shutdown` 最多等 10 秒 → worker 发完手上这批 → 关闭连接池。

### 2.5 配置（环境变量）

| 变量 | 必填 | 说明 |
|---|---|---|
| `DATABASE_URL` | 是 | PostgreSQL 连接串 |
| `SESSION_SECRET` | 是 | ≥ 32 字节随机串；签名 OAuth state、派生退订密钥 |
| `GITHUB_CLIENT_ID` / `GITHUB_CLIENT_SECRET` | 是 | OAuth App |
| `GITHUB_BASE_URL` | 否 | 默认 `https://github.com`，测试时指向伪造服务 |
| `GITHUB_API_BASE_URL` | 否 | 默认 `https://api.github.com`，测试时指向伪造服务 |
| `SITE_ORIGIN` | 是 | 博客 origin，如 `https://blog.shinya.click`。CORS 白名单、`return_to` 校验、邮件链接前缀 |
| `PUBLIC_URL` | 是 | 本服务对外 URL，如 `https://comment.shinya.click`。OAuth 回调与退订链接前缀 |
| `OWNER_GITHUB_ID` | 是 | 博主的 GitHub 数字 ID（`curl https://api.github.com/users/<login>` 返回的 `id`） |
| `OWNER_EMAIL` | 否 | 博主收通知的邮箱；未设则关闭博主通知并在启动时 warn |
| `SMTP_HOST` / `SMTP_PORT` / `SMTP_USERNAME` / `SMTP_PASSWORD` / `SMTP_FROM` | 是 | 465 隐式 TLS，587 STARTTLS，按端口自动选。`SMTP_FROM` 如 `信也のブログ <noreply@shinya.click>` |
| `COOKIE_SECURE` | 否 | 默认 `true`；本地 http 开发设 `false` |
| `ENV` | 否 | `production`（默认）或 `development`；后者挂载 `/dev` 页面 |
| `LISTEN_ADDR` | 否 | 默认 `:8080` |
| `AUTO_MIGRATE` | 否 | 默认 `true` |
| `LOG_LEVEL` | 否 | 默认 `info` |
| `TRUSTED_PROXIES` | 否 | 信任的反向代理 CIDR 列表，逗号分隔；默认 `127.0.0.1/32,::1/128,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16` |
| `GITHUB_TOKEN` | 导入时必填 | `import-giscus` 调 GraphQL 用；公开仓库无需 scope |

配置校验在启动时一次性完成，错误信息列出全部缺失或非法项。日志中不打印配置值。

### 2.6 CI 与镜像自动构建

两个 GitHub Actions workflow：

**`ci.yml`** — push 与 pull request 触发：`go vet`、`golangci-lint`、`go test -race`（`services: postgres` 提供 `TEST_DATABASE_URL`）、`govulncheck`、`docker build`（只构建不推送，验证 Dockerfile）。

**`docker.yml`** — push 到 `main` 与 `v*` tag 触发，`ci.yml` 通过后运行：

- 推送到 `ghcr.io/senshinya/blog-comment`，认证用 workflow 自带的 `GITHUB_TOKEN`（`permissions: packages: write`），无需额外 secret。
- 平台 `linux/amd64` 与 `linux/arm64`。Dockerfile 构建阶段用 `--platform=$BUILDPLATFORM` 在宿主架构上交叉编译（`CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH`），不走 QEMU，两个架构加起来和单架构一样快。
- 标签由 `docker/metadata-action` 生成：`main` 分支 → `latest` 与 `sha-<short>`；`v1.2.3` tag → `1.2.3`、`1.2`、`latest`。
- `docker/setup-buildx-action` + `docker/build-push-action`，层缓存用 `cache-from/to: type=gha`。
- 镜像带 OCI 标签（`org.opencontainers.image.source` 指向仓库、`revision`、`version`），二进制编译时注入 `-ldflags "-X main.version=…"`，`/healthz` 响应与启动日志里带版本号。

**Dockerfile**：第一阶段 `golang:<当前 Go 版本>-alpine`（必须 ≥ go.mod 的 go 指令，目前为 1.26）下载依赖并编译静态二进制；第二阶段 `gcr.io/distroless/static-debian12:nonroot`，只复制二进制，非 root 运行，暴露 `8080`，`ENTRYPOINT ["/blog-comment"]`，`CMD ["serve"]`。镜像体积在 20 MB 以内。

部署端只需 `docker pull ghcr.io/senshinya/blog-comment:latest` 并重启容器；镜像包含 migration，`AUTO_MIGRATE=true` 时启动即升级 schema。

## 3. 数据模型

6 张表。时间列全部 `timestamptz`，主键 `bigint` 自增（`GENERATED ALWAYS AS IDENTITY`）。

### 3.1 users

| 列 | 类型 | 说明 |
|---|---|---|
| id | bigint PK | |
| github_id | bigint UNIQUE NOT NULL | 身份锚点。导入的作者与日后真人登录靠它合并 |
| login | text NOT NULL | 每次登录刷新 |
| name | text NOT NULL DEFAULT '' | |
| avatar_url | text NOT NULL | |
| email | text NULL | 导入时可能为 NULL |
| email_source | text NULL | `oauth` / `public_profile` / `commit`；CHECK |
| notify_replies | boolean NOT NULL DEFAULT true | 退订置 false |
| banned_at | timestamptz NULL | 非空即封禁 |
| ban_reason | text NULL | |
| created_at, updated_at | timestamptz NOT NULL | |

博主身份不落库，运行时按 `github_id == OWNER_GITHUB_ID` 判断。

邮箱写入优先级：`oauth` > `public_profile` / `commit`。登录时若从 GitHub 取到已验证邮箱则覆盖并置 `oauth`；未取到则保留现有值。导入器不覆盖 `oauth` 来源的邮箱。

### 3.2 sessions

| 列 | 类型 | 说明 |
|---|---|---|
| token_hash | bytea PK | cookie 中随机 token 的 SHA-256 |
| user_id | bigint FK users ON DELETE CASCADE | |
| created_at | timestamptz NOT NULL | |
| expires_at | timestamptz NOT NULL | 索引 |

### 3.3 pages

| 列 | 类型 | 说明 |
|---|---|---|
| id | bigint PK | |
| key | text UNIQUE NOT NULL | 规范化后的 pathname（见 3.7） |
| title | text NOT NULL DEFAULT '' | 客户端在发评论 / 页面 reaction 时带上并刷新；用于邮件主题 |
| created_at, updated_at | timestamptz NOT NULL | |

页面 URL 不存，始终由 `SITE_ORIGIN + key` 拼出，客户端无法让邮件链接指向别处。评论数不做冗余列。

### 3.4 comments

| 列 | 类型 | 说明 |
|---|---|---|
| id | bigint PK | |
| page_id | bigint FK pages NOT NULL | |
| parent_id | bigint FK comments NULL | NULL 为顶层 |
| user_id | bigint FK users NOT NULL | |
| depth | int NOT NULL | 顶层 0，否则 parent.depth + 1；写入时 > 50 拒绝 |
| body_md | text NOT NULL | 原文，≤ 10,000 字符 |
| body_html | text NOT NULL | 写入时渲染并消毒后的快照 |
| created_at | timestamptz NOT NULL | |
| edited_at | timestamptz NULL | |
| deleted_at | timestamptz NULL | 软删除 |
| github_node_id | text UNIQUE NULL | giscus 导入来源的 node ID，导入幂等依据 |

索引：`(page_id, created_at, id)`、`(parent_id)`、`(user_id, created_at)`。

### 3.5 reactions

| 列 | 类型 | 说明 |
|---|---|---|
| user_id | bigint FK users ON DELETE CASCADE | |
| target_type | text NOT NULL | `page` / `comment`；CHECK |
| target_id | bigint NOT NULL | pages.id 或 comments.id |
| emoji | text NOT NULL | CHECK 八选一：`+1` `-1` `laugh` `hooray` `confused` `heart` `rocket` `eyes` |
| created_at | timestamptz NOT NULL | |

主键 `(user_id, target_type, target_id, emoji)`；索引 `(target_type, target_id)`。`target_id` 不设外键（多态）；评论只软删不物理删，页面不删，不会产生悬挂行。

### 3.6 email_outbox

| 列 | 类型 | 说明 |
|---|---|---|
| id | bigint PK | |
| to_email | text NOT NULL | |
| subject | text NOT NULL | |
| body_text | text NOT NULL | |
| body_html | text NOT NULL | |
| kind | text NOT NULL | `owner_new_comment` / `reply` / `page_subscription`；CHECK |
| comment_id | bigint FK comments NULL | 触发这封信的评论 |
| recipient_user_id | bigint FK users NULL | 用户定向通知的收件用户；用于原子退订与封禁取消 |
| subscription_page_id | bigint FK pages NULL | 单篇订阅通知所属页面 |
| status | text NOT NULL DEFAULT 'pending' | `pending` / `sent` / `dead` / `cancelled`；CHECK |
| attempts | int NOT NULL DEFAULT 0 | |
| next_attempt_at | timestamptz NOT NULL | |
| last_error | text NULL | |
| created_at | timestamptz NOT NULL | |
| sent_at | timestamptz NULL | |

唯一约束 `(comment_id, kind, to_email)`；部分索引 `(next_attempt_at) WHERE status = 'pending'`。

### 3.7 page_subscriptions

`(user_id, page_id)` 为主键，均为级联删除外键；记录登录用户对单篇页面讨论的订阅。
`notify_replies` 是所有用户定向邮件的全局总开关，单篇订阅不能绕过它。通知状态变更、
收件人选择与 outbox 取消统一先取得事务级 advisory lock，再取得 user/subscription/outbox
行锁，避免并发订阅、全局关闭、封禁与投递出现锁序反转。

### 3.8 page key 规范化

服务端对所有入口（发评论、页面 reaction、thread、counts、导入）统一规范化：

1. 去掉 query 与 hash。
2. 必须以 `/` 开头；折叠连续 `/`。
3. 去掉末尾 `/`（根路径 `/` 除外）。
4. 含 `..` 段、空白或控制字符、长度 > 512 → `validation` 错误。
5. 大小写保留。

### 3.9 不建表的部分

- 评论限速：查 `comments` 表该用户最近时间窗的条数。
- 登录与 reaction 的限速：进程内内存（单实例）。
- 退订 token：HMAC 签名，无状态。
- OAuth state：签名的短期 cookie。

## 4. 认证与会话

### 4.1 登录流程

1. 客户端整页跳转到 `GET {PUBLIC_URL}/auth/github/login?return_to=<URL>`。
2. 服务端：`return_to` 必须以 `SITE_ORIGIN` 开头，否则回落到 `SITE_ORIGIN/`。生成 32 字节随机 `state`，把 `state + return_to` 用 `SESSION_SECRET` HMAC 签名后写入 cookie `oauth_state`（HttpOnly、Secure、Lax、10 分钟）。302 到 GitHub 授权页，scope 仅 `user:email`。
3. `GET /auth/github/callback?code=&state=`：校验 `state` 与 cookie 一致且未过期 → 用 code 换 access token → `GET /user` 取 `id, login, name, avatar_url` → `GET /user/emails` 取 `primary && verified`，退而取任一 `verified`，再没有则 NULL。GitHub access token 用完即弃，不落库。
4. 按 `github_id` upsert users（刷新 login / name / avatar_url；邮箱按 3.1 规则）。
5. 生成 32 字节随机 session token；库存 SHA-256；cookie 存 base64url 原文。清除 `oauth_state`。303 到 `return_to`。
6. 任一步失败：303 到 `return_to` 并附 `?comment_login=failed`，错误详情只进日志。

### 4.2 会话 cookie

`bc_session`：host-only（不设 `Domain`）、`Path=/`、`HttpOnly`、`Secure`（受 `COOKIE_SECURE` 控制）、`SameSite=Lax`、`Max-Age` 90 天。

滑动续期：请求到达时若 `expires_at - now < 89 天`（即距上次续期超过一天），把 `expires_at` 更新为 `now + 90 天`并重发 cookie。

同站不同源的 fetch 带 `credentials: 'include'` 时 Lax cookie 会随请求发送。本地开发 `localhost:3000` 与 `localhost:8080` 同理。

### 4.3 会话中间件

读 cookie → SHA-256 → `sessions JOIN users` → 把 `viewer`（用户 + `is_owner` + `banned`）挂到 Gin context。cookie 缺失、查不到或已过期 → 视为匿名，过期时顺手清 cookie，不返回错误。

每日一次后台清理 `expires_at < now()` 的 sessions 行（worker goroutine 顺带做）。

### 4.4 退出

`POST /auth/logout`：删除当前 session 行，清 cookie，204。

### 4.5 权限规则

领域层强制，与 UI 无关。

| 操作 | 谁可以 |
|---|---|
| 读 thread、counts、reaction 汇总 | 任何人（含被封禁者） |
| 发评论、点 reaction | 已登录且未封禁 |
| 编辑评论 | 仅作者，且未封禁 |
| 删除评论 | 作者或博主；作者需未封禁 |
| 改通知开关（`PATCH /api/me`） | 本人且未封禁 |
| 退订链接 | 持有效 token 者，无需登录，封禁与否都生效 |
| 封禁 / 解封 / 封禁名单 | 仅博主；博主不能封自己 |

博主 = `viewer.github_id == OWNER_GITHUB_ID`。

### 4.6 封禁

- `banned_at` 非空即封禁。被封禁者仍可登录与读取；`/api/me` 返回 `banned: true` 与 `ban_reason`；所有写操作 403 `banned`。
- 封禁时可选 `delete_comments: true`：把该用户所有未删除评论置 `deleted_at = now()`。解封不恢复。
- 被封禁者不再收到回复通知（收件人计算时排除）。

### 4.7 限速

| 对象 | 规则 | 实现 |
|---|---|---|
| `GET /auth/github/login` | 每 IP 10 次 / 分钟 | 进程内令牌桶 |
| `POST /api/comments` | 每用户 15 秒 1 条且每小时 20 条 | 查 `comments` 表 |
| `PUT/DELETE /api/reactions` | 每用户 60 次 / 分钟 | 进程内令牌桶 |

超限返回 429 `rate_limited`，`retry_after` 为秒数。IP 取自反向代理设置的 `X-Forwarded-For`，Gin `SetTrustedProxies` 只信任 `TRUSTED_PROXIES` 中的地址。

## 5. Markdown 渲染

渲染只在写入时发生：`POST /api/comments`、`PATCH /api/comments/:id`、导入器、`rerender` 子命令。读接口原样返回 `body_html`。

- goldmark：启用 GFM 扩展（表格、删除线、自动链接、任务列表）；**不启用** `html.WithUnsafe`，原始 HTML 原样转义。
- bluemonday：在 `UGCPolicy` 基础上收紧。
  - 允许元素：`p br a strong em del code pre blockquote ul ol li h1 h2 h3 h4 h5 h6 table thead tbody tr th td hr`，以及任务列表的 `input[type=checkbox][disabled]`。
  - 不允许 `img`。
  - `a`：仅 `http` / `https` / `mailto`；强制 `rel="nofollow noopener ugc"`、`target="_blank"`。
  - `class` 只保留 `code` 元素上匹配 `^language-[a-zA-Z0-9_+-]+$` 的值。
  - 去掉所有 `id`、`style`、事件属性。
- 输入限制：`body_md` trim 后 1–10,000 个 Unicode 字符。

`rerender` 子命令：按 id 升序每批 500 条，`SELECT id, body_md` → 渲染 → `UPDATE body_html`，幂等，可随时重跑。渲染或消毒规则变更后执行。

## 6. 评论树的读取

`GET /api/pages/thread` 采用**顶层分页、子树整棵带**：

1. 按 `order=asc|desc` 选择 `(created_at, id)` 方向取顶层评论（`parent_id IS NULL`，含已删除），`LIMIT limit + 1` 判断是否还有下一页。cursor 是带版本和方向的 base64url JSON；旧格式、损坏值和跨方向复用均拒绝。
2. 用一条递归 CTE 取这批顶层评论的全部后代。
3. 在 Go 中用显式栈（不递归）拼树，自底向上裁掉「已删除且没有未删除后代」的节点；仍有未删除后代的已删除节点保留为占位符。
4. 拍平成数组下发，顺序为先序遍历、同层按 `created_at` 升序。

因为裁剪在取数之后，一页返回的顶层评论可能少于 `limit`；`next_cursor` 仍按第 1 步取到的最后一条计算。

`total_comments` 为该页面未删除评论总数。

邮件深链接使用 `GET /api/pages/thread/focus?key=&comment_id=`。服务端验证目标属于页面、
沿父链找到顶层根并返回目标所在完整可见子树；客户端渲染后再滚动到锚点，不依赖目标
恰好在普通分页第一页。

## 7. API

前缀 `{PUBLIC_URL}`。请求与响应均为 JSON。所有非 GET 的 `/api/*` 请求以及 `POST /auth/logout` 必须携带 `Origin: {SITE_ORIGIN}`；带请求体的必须为 `Content-Type: application/json`。不满足则 403 `forbidden`。`/unsubscribe` 不做此校验（请求来自邮件客户端）。

### 7.1 错误格式

```json
{ "error": { "code": "rate_limited", "message": "发太快了", "retry_after": 12, "request_id": "…" } }
```

| code | HTTP | 场景 |
|---|---|---|
| `unauthorized` | 401 | 需要登录 |
| `forbidden` | 403 | 无权限、Origin 不符 |
| `banned` | 403 | 已封禁用户的写操作 |
| `not_found` | 404 | |
| `validation` | 400 | 参数非法，`message` 指出字段 |
| `rate_limited` | 429 | 带 `retry_after` |
| `internal` | 500 | 带 `request_id` |

### 7.2 认证

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/auth/github/login?return_to=` | 302 到 GitHub |
| GET | `/auth/github/callback` | 建会话，303 回 `return_to` |
| POST | `/auth/logout` | 204 |

### 7.3 当前用户

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/me` | 匿名：`200 { "user": null }`。已登录：`{ "user": { "id", "login", "name", "avatar_url", "email" }, "is_owner", "notify_replies", "banned", "ban_reason" }`。`email` 只在此处返回本人的 |
| PATCH | `/api/me` | `{ "notify_replies": bool }` → 同上结构 |

### 7.4 页面线程

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/pages/thread?key=&order=&cursor=&limit=` | `order` 默认 `asc`；`limit` 默认 50，最大 100 |
| GET | `/api/pages/thread/focus?key=&comment_id=` | 返回目标评论所在完整可见子树 |
| GET | `/api/pages/counts?key=&key=…` | 最多 50 个 key；sessionless 公共缓存 |
| GET | `/api/comments/recent?cursor=&limit=` | 最近未删除评论的安全公共投影 |
| GET | `/avatar/:user_id/:token` | HMAC capability 保护的 sessionless GitHub 头像代理 |

thread 响应：

```json
{
  "page": { "id": 1, "key": "/some-post", "title": "…", "reactions": { "+1": 3 }, "viewer_reactions": ["+1"], "viewer_subscribed": true },
  "comments": [ … ],
  "next_cursor": "…",
  "total_comments": 42
}
```

页面尚无记录时 `page: null, comments: [], next_cursor: null, total_comments: 0`。

评论对象：

```json
{
  "id": 12, "parent_id": 3, "depth": 1,
  "user": { "id": 7, "login": "x", "name": "X", "avatar_url": "…", "is_owner": false },
  "body_html": "<p>…</p>",
  "body_md": "…",
  "created_at": "…", "edited_at": null,
  "reactions": { "heart": 1 }, "viewer_reactions": [],
  "can_edit": false, "can_delete": false
}
```

- `body_md` 仅在 `can_edit` 为 true 时出现。
- 软删除占位：`{ "id", "parent_id", "depth", "deleted": true }`，无其他字段。

counts 响应：`{ "/a": { "comments": 3, "reactions": { "heart": 2 } }, "/b": { "comments": 0, "reactions": {} } }`。`comments` 为未删除评论数，`reactions` 为页面级汇总。未知 key 给零值。

### 7.5 评论

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | `/api/comments/preview` | `{ "body_md" }` → 与发布一致的消毒后 `body_html`；登录且独立限速 |
| POST | `/api/comments` | `{ "key", "title", "parent_id"?, "body_md", "subscribe_page" }` → 201 评论对象 |
| PATCH | `/api/comments/:id` | `{ "body_md" }` → 200 评论对象。仅作者 |
| DELETE | `/api/comments/:id` | 204。作者或博主。软删除 |
| PUT | `/api/pages/subscription` | `{ "key", "subscribed" }`；只操作已有页面，不创建页面或改标题 |

POST 的服务端顺序：登录 → 未封禁 → 限速 → 规范化和渲染 → 开事务并按统一通知锁序锁定状态与用户 → upsert 页面（刷新 title）→ 设置 `subscribe_page` 最终状态 → 校验父评论 → 插入评论、写 outbox → 提交 → 叫醒 worker → 返回。

PATCH 不设时限；重新渲染，置 `edited_at`。编辑不发邮件。

### 7.6 Reaction

| 方法 | 路径 | 说明 |
|---|---|---|
| PUT | `/api/reactions` | 添加 |
| DELETE | `/api/reactions` | 移除 |

请求体二选一：

- 评论：`{ "target_type": "comment", "target_id": 12, "emoji": "heart" }`，评论必须存在且未删除。
- 页面：`{ "target_type": "page", "key": "/some-post", "title": "…", "emoji": "heart" }`，页面不存在则 upsert。

响应：`{ "reactions": { … }, "viewer_reactions": [ … ] }` 为该目标的最新汇总。PUT / DELETE 均幂等。

### 7.7 管理（仅博主）

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | `/api/admin/users/:id/ban` | `{ "reason"?, "delete_comments"?: bool }` → 200 用户对象（含 `banned_at`、`ban_reason`） |
| DELETE | `/api/admin/users/:id/ban` | 解封 → 200 用户对象 |
| GET | `/api/admin/bans` | `{ "users": [ { "id", "login", "name", "avatar_url", "banned_at", "ban_reason" } ] }`，不含邮箱 |

`:id` 为 `users.id`。封自己 → 400 `validation`。

### 7.8 邮件与运维

| 方法 | 路径 | 说明 |
|---|---|---|
| GET / POST | `/unsubscribe?token=` | 校验作用域 HMAC：reply 关闭全局通知并取消未发用户邮件；page 只取消对应页面订阅与未发邮件。POST 供一键退订 |
| GET | `/healthz` | 200 / 503 |
| GET | `/dev` | 仅 `ENV=development`。embed 的静态 HTML：登录按钮、textarea、几个按钮直接 fetch 本机 API，用于手工跑通 OAuth → 发评论 → mailpit 收信 |

### 7.9 中间件顺序

Recovery → 请求 ID（接受或生成 `X-Request-ID`，回写响应头）+ slog 访问日志 → 安全响应头 → CORS → 会话解析 → 路由级 `CheckOrigin`（非 GET 的 `/api/*` 与 `POST /auth/logout`）、`RequireLogin`、`RequireNotBanned`、`RequireOwner`。

CORS：普通 viewer API 精确允许 `SITE_ORIGIN` 与 `TRUSTED_SITE_ORIGINS` 并携带凭据；额外
Origin 上的 owner session 按普通用户降权。counts/recent/avatar 不读 session、不允许凭据，
带 ETag 和公共缓存。管理 API 仅允许控制面板双 Origin。

### 7.10 校验上限

| 字段 | 限制 |
|---|---|
| `body_md` | trim 后 1–10,000 字符 |
| `title` | ≤ 200 字符 |
| `key` | 见 3.7，≤ 512 |
| `reason` | ≤ 500 字符 |
| 请求体 | ≤ 64 KB |
| counts 的 key 数 | ≤ 50 |
| thread `limit` | 1–100 |

## 8. 邮件通知

### 8.1 触发与收件人

唯一触发点：评论创建成功。编辑、删除、reaction、导入均不发信。一条评论最多两封：

| 信 | 收件人 | 条件 |
|---|---|---|
| `owner_new_comment` | `OWNER_EMAIL` | 已配置，且评论者不是博主 |
| `reply` | 父评论作者 | `parent_id` 非空；父作者 ≠ 评论者；父作者有邮箱、`notify_replies = true`、未封禁。若父作者是博主且 `OWNER_EMAIL` 已配置，则跳过（上一封已覆盖）；`OWNER_EMAIL` 未配置时博主按普通用户处理 |

只通知直接父评论作者。

### 8.2 入队

在创建评论的同一事务内渲染主题与正文并写入 `email_outbox`，`next_attempt_at = now()`。唯一约束 `(comment_id, kind, to_email)` 保证不重复入队。事务提交后向进程内 channel 非阻塞发送唤醒信号。

### 8.3 worker

- 触发：唤醒信号或 5 秒兜底轮询。
- 每轮在事务中 `SELECT … FROM email_outbox WHERE status = 'pending' AND next_attempt_at <= now() ORDER BY id LIMIT 10 FOR UPDATE SKIP LOCKED`。
- 发送前重查 `comment_id` 对应评论：已删除 → `status = 'cancelled'`，不发。
- 一批复用一条 SMTP 连接。成功 → `sent`，记 `sent_at`。失败 → `attempts + 1`，`last_error`，按 1m → 5m → 30m → 2h → 12h 设 `next_attempt_at`；第 5 次失败后 → `dead`。
- 失败 warn 日志，进入 dead 打 error 日志。
- 顺带每日清理过期 sessions。

`Sender` 接口抽象发送动作：生产为 SMTP 实现，测试为内存实现。

### 8.4 内容

zh-CN，text + HTML 双版本（`text/template` + `html/template`，模板 embed 于 `internal/notify/templates/`）。HTML 只用内联样式，无图片。

**博主通知**

- 主题：`[博客评论] {昵称} 评论了《{title}》`；回复时 `[博客评论] {昵称} 回复了 {父作者昵称} 在《{title}》下的评论`。`title` 为空时用 `key`。
- 正文：作者昵称与 GitHub 主页链接、时间、评论内容（HTML 版嵌入 `body_html`，文本版用 `body_md`）、若是回复则引用父评论 `body_md` 前 200 字、链接 `{SITE_ORIGIN}{key}#comment-{id}`。
- `Reply-To` 设为评论者邮箱（有则设）。
- 不含任何执行写操作的链接。

**回复通知**

- 主题：`{昵称} 回复了你在《{title}》的评论`。
- 正文：引用收件人原评论 `body_md` 前 200 字、回复全文、链接 `{SITE_ORIGIN}{key}#comment-{id}`、页脚「不想再收到回复通知？退订 · 也可在评论区的通知开关中关闭」。
- 头部：`List-Unsubscribe: <{PUBLIC_URL}/unsubscribe?token=…>`、`List-Unsubscribe-Post: List-Unsubscribe=One-Click`。

### 8.5 退订 token

v2 token 对 `global:user_id` 或 `page:user_id:page_id` payload 做用途隔离的 HMAC-SHA256，
不设过期并用常量时间比较；两个作用域不可互换。为保证已发送邮件可用，解析器仍接受
v0.1.2 的合法无作用域 token，并只映射为 global。全局关闭可由 `PATCH /api/me` 重开，
单篇订阅可由 `PUT /api/pages/subscription` 重开。

## 9. giscus 导入器

```
GITHUB_TOKEN=… blog-comment import-giscus \
  --repo senshinya/blog \
  --category Announcements --category Memos \
  [--dry-run]
```

### 9.1 数据源

GitHub GraphQL。按分类翻页取 Discussion → comments → replies，每层 100 条一页，处理全部 cursor。reaction 同样分页。用 `net/http` 直接发查询，不引客户端库。

### 9.2 映射

| giscus 分类 | Discussion 标题 | page.key |
|---|---|---|
| Announcements（pathname 映射） | `/some-post` 或 `some-post` | 规范化后原样 |
| Memos（specific 映射） | `memo/<id>` | `/memos/<id>` |

pathname 映射的**前导 `/` 可选**：giscus 是否把它写进 Discussion 标题取决于站点侧怎么传 term，两种形态都接受，缺失时补上再走同一套校验。补 `/` 不放松安全判定——`..` 段、百分号转义的 `..`、反斜杠仍拒；空白、控制字符、非法 UTF-8 由 §3.7 的 key 规范化拒。副作用是单段标题（`Welcome`）会映射成 `/Welcome`，靠「只导入显式选中的分类」+ `--dry-run` 预览把关。

标题不符合任一模式的 Discussion 跳过并打印。`page.title` 从 `SITE_ORIGIN + key` 抓 `og:title`（失败留空）。

评论：

- Discussion 的 comment → `depth 0`；reply → `depth 1`，parent 为所属 comment。
- `body` → `body_md`；`body_html` 用本服务的渲染管线重新生成，不用 GitHub 的 `bodyHTML`。
- `createdAt` → `created_at`；`lastEditedAt` → `edited_at`；`id` → `github_node_id`。
- 作者 `... on User { id databaseId login name avatarUrl email }` upsert 到 users（`id` 为 node ID，供 9.3 的 commit 查询过滤用）。`author` 为 null（账号已注销）或非 User 类型 → 归到 ghost 用户（`github_id = 10137`，`login = ghost`，`avatar_url = https://avatars.githubusercontent.com/u/10137`）。

reaction：Discussion 上的 → 页面级；comment / reply 上的 → 评论级。`content` 枚举换名：`THUMBS_UP → +1`、`THUMBS_DOWN → -1`、`LAUGH → laugh`、`HOORAY → hooray`、`CONFUSED → confused`、`HEART → heart`、`ROCKET → rocket`、`EYES → eyes`。只点过 reaction 的用户同样建 users 行。

### 9.3 邮箱解析

每用户一次，运行内缓存：

1. `User.email`（公开邮箱）非空 → 存，`email_source = 'public_profile'`。
2. 否则：`repositories(first: 10, orderBy: {field: PUSHED_AT, direction: DESC}, ownerAffiliations: OWNER, isFork: false)`，每个仓库默认分支 `history(first: 30, author: {id: <用户 node id>})` 的 `author.email`；过滤空值与 `@users.noreply.github.com`；取出现次数最多者 → `email_source = 'commit'`。
3. 都没有 → NULL。

已有 `email_source = 'oauth'` 的用户不覆盖。

### 9.4 幂等

- users：按 `github_id` upsert（不降级邮箱）。
- pages：按 `key` upsert。
- comments：按 `github_node_id` `ON CONFLICT DO NOTHING`。
- reactions：按主键 `ON CONFLICT DO NOTHING`。

重跑只补缺，不改已有。导入不经过 notify 层，不产生 outbox 记录。

### 9.5 输出

结束时打印汇总：每个分类的 Discussion 发现 / 映射 / 跳过数；评论新增 / 已存在数；用户新增数；邮箱按来源各多少、未解析多少；reaction 新增数。`--dry-run` 只打印映射与汇总，不写库。

### 9.6 切换步骤

1. 部署服务，`--dry-run` 核对映射，再正式导入。
2. 博客侧切到新组件（下一份 spec）。
3. 再跑一次导入，补上窗口期内落在 giscus 的评论。
4. GitHub Discussions 原地留作存档。

## 10. 错误处理

- 领域层错误类型：`ErrNotFound`、`ErrForbidden`、`ErrBanned`、`RateLimited{RetryAfter}`、`Validation{Field, Msg}`。HTTP 层一张映射表转成状态码与 `code`，handler 不手写状态码。
- 未识别错误 → 500 `internal`，响应体只带 `request_id`，细节进日志。Gin Recovery 接住 panic 走同一路径。
- 每个请求的 DB 操作带 5 秒 context 超时。
- PG 不可用：`/healthz` 503，业务接口 500。
- 配置校验失败、migration 失败 → 启动退出。

## 11. 安全

- 会话：256 位随机 token，库存 SHA-256；cookie `HttpOnly + Secure + SameSite=Lax`。
- OAuth：签名 state cookie；`return_to` 白名单；access token 不落库。
- CORS 精确匹配；CSRF 三层：Lax cookie、Origin 校验、JSON Content-Type 强制预检。
- 请求体 ≤ 64 KB。
- 响应头：`X-Content-Type-Options: nosniff`、`Referrer-Policy: strict-origin-when-cross-origin`；`/unsubscribe` 与 `/dev` 的 HTML 加 `Content-Security-Policy: default-src 'self'`。
- 邮箱不出现在任何列表接口；仅 `/api/me` 返回本人的。
- 全部 SQL 参数化。密钥只从环境变量来，不进日志。
- 管理接口仅博主；博主身份只来自配置。
- CI 跑 `govulncheck`。

## 12. 可观测性

`slog` JSON 到 stdout。每个请求一行：method、path、status、耗时、request_id、user_id（若有）。outbox 失败 warn，dead 为 error。worker 每轮处理数量 debug 级。

## 13. 测试

| 层 | 方式 |
|---|---|
| 纯逻辑（单元） | Markdown 渲染与消毒（表驱动 + golden）、key 规范化、退订 token、收件人计算、树裁剪与拍平、退避时间表、depth 上限、权限规则 |
| store（集成） | 真 PostgreSQL：读 `TEST_DATABASE_URL`，未设则 `t.Skip`。测试前应用 migration；每个测试开始时 TRUNCATE 全部业务表（被测代码自己开事务，不能再包一层外层事务回滚）。本地用 compose 的 PG，CI 用 GitHub Actions `services: postgres` |
| HTTP handler（集成） | `httptest` + Gin + 真 store。覆盖：会话中间件、CORS / Origin 拒绝、封禁 403、限速 429、创建评论与 outbox 行同事务、软删除占位符、分页 cursor、管理接口权限 |
| OAuth | `httptest.Server` 伪造 GitHub 的 authorize / token / `/user` / `/user/emails`，通过 `GITHUB_BASE_URL` 与 `GITHUB_API_BASE_URL` 指向它 |
| 邮件 worker | 内存 `Sender`。覆盖重试、退避、dead、发送前评论已删除 → cancelled |
| 导入器 | 伪造 GraphQL server 回放 JSON fixture。覆盖两种分类映射、跳过非法标题、ghost 作者、邮箱三级解析、重跑幂等 |
| 邮件模板 | golden file |
| CI | 见 2.6：`ci.yml` 跑 `go vet`、`golangci-lint`、`go test -race`、`govulncheck`、`docker build`；`docker.yml` 推送多架构镜像到 GHCR |

实现遵循 TDD：先写失败测试，再写实现。

## 14. 待后续 spec 的事项

- blog-clarity 前端接入：替换 `UtilGiscus`、`useGiscusCount`，新增评论组件，清理 giscus 相关配置与代理。
- 如单条评论下出现大量后代，增加子树懒加载接口。
