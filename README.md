# blog-comment

自托管的博客评论服务（Go + Gin + PostgreSQL），用于替代 giscus。GitHub 登录、无限层级评论、reaction、封禁、邮件通知、giscus 一次性导入与中英日评论翻译均已实现。

设计文档：`docs/superpowers/specs/2026-08-20-blog-comment-backend-design.md`、`docs/superpowers/specs/2026-08-21-admin-control-panel-design.md`、`docs/superpowers/specs/2026-08-22-public-comment-experience-design.md`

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

打开 http://localhost:8080/dev 手工验收评论功能，或打开 http://localhost:8080/admin 以站长身份验收控制面板。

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
| `SESSION_SECRET` | 是 | ≥ 32 字节随机串；签名 OAuth state、派生退订密钥和公开头像 capability，并派生 AI Key 加密密钥；轮换会使旧头像 URL 失效，AI Key 需在管理网页重新输入 |
| `GITHUB_CLIENT_ID` / `GITHUB_CLIENT_SECRET` | 是 | GitHub OAuth App |
| `GITHUB_BASE_URL` | 否，默认 `https://github.com` | 测试时可指向伪造服务 |
| `GITHUB_API_BASE_URL` | 否，默认 `https://api.github.com` | 测试时可指向伪造服务 |
| `SITE_ORIGIN` | 服务必填；导入可选 | 博客站点 origin（`http(s)://host`，不能带路径/query/fragment）；用于 CORS 白名单、`return_to` 校验，导入时还可用于抓取页面 `og:title` |
| `TRUSTED_SITE_ORIGINS` | 否，默认空 | 额外允许调用普通评论 API 和作为 OAuth `return_to` 的精确 Origin，逗号分隔；不授予站长 API 权限。例如 `http://localhost:3000` |
| `PUBLIC_URL` | 是 | 本服务对外可访问的 origin；用于 OAuth 回调地址 |
| `OWNER_GITHUB_ID` | 是 | 博主的 GitHub 数字 ID（正整数，`curl https://api.github.com/users/<login>` 返回的 `id`） |
| `OWNER_EMAIL` | 否，默认空 | 博主通知收件地址；未设置时启动日志会 warn「博主通知已关闭」 |
| `SMTP_HOST` / `SMTP_PORT` / `SMTP_USERNAME` / `SMTP_PASSWORD` / `SMTP_FROM` | 是 | SMTP 连接与发件人配置；用户名非空时自动协商 AUTH |
| `COOKIE_SECURE` | 否，默认 `true` | 本地 http 开发需设为 `false` |
| `COOKIE_SAME_SITE` | 否，默认 `lax` | `lax`/`strict`/`none`；跨站前端调用需设 `none`，此时强制要求 `COOKIE_SECURE=true` |
| `ENV` | 否，默认 `production` | `production` 或 `development`；`development` 会额外挂载 `/dev` 手工验收页 |
| `LISTEN_ADDR` | 否，默认 `:8080` | HTTP 监听地址 |
| `AUTO_MIGRATE` | 否，默认 `true` | 启动时是否自动执行 migration |
| `LOG_LEVEL` | 否，默认 `info` | `debug`/`info`/`warn`/`error` |
| `TRUSTED_PROXIES` | 否，默认 `127.0.0.1/32,::1/128,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16` | 反向代理 IP/CIDR 列表，逗号分隔；非法条目会导致启动失败，详见「部署」 |
| `GITHUB_TOKEN` | `serve` 可选，`import-giscus` 必填 | GitHub token；服务未配置时仍可启动，但控制面板导入不可用；所需权限见「导入 giscus 历史数据」 |
| `GITHUB_GRAPHQL_URL` | 否，默认 `https://api.github.com/graphql` | `import-giscus` 的 GraphQL 端点；主要供测试/本地开发覆盖，生产应保持 HTTPS，只有 localhost 或回环 IP 允许 HTTP |

以上环境配置在启动时一次性校验，缺失或非法项会全部列出后拒绝启动；日志中不打印配置值。AI 翻译的启停、Base URL、Key 和 model 全部在管理网页配置并即时生效，不增加环境变量。

## 站长控制面板

控制面板与评论 API 同进程、同域部署，生产入口是 `${PUBLIC_URL}/admin`。页面使用 GitHub OAuth 登录，但只有 GitHub 数字 ID 严格等于 `OWNER_GITHUB_ID` 的用户才会得到站长 session。普通用户不能访问管理页或任何管理数据；其普通评论登录不会因此被注销。授权在每个请求上重新检查，不以 GitHub login 字符串作为站长身份。

### GitHub OAuth App 与 Origin

部署时在 GitHub OAuth App 中设置：

- Homepage URL：填可公开访问的应用落地页，例如博客首页 `SITE_ORIGIN` 或 `${PUBLIC_URL}/admin`；GitHub 不要求它等于 `PUBLIC_URL`。
- Authorization callback URL：必须配置本服务使用的 `${PUBLIC_URL}/auth/github/callback`。评论登录和控制面板共用这一个 callback。
- 把 GitHub 生成的 Client ID 和 Client Secret 通过 `GITHUB_CLIENT_ID` 与 `GITHUB_CLIENT_SECRET` 注入运行环境，不写入镜像、配置仓库或文档。

`PUBLIC_URL` 是评论服务及 `/admin` 的浏览器对外 origin，也用于 OAuth callback 和控制面板请求的 Origin 校验。`SITE_ORIGIN` 是嵌入评论的主博客 origin，用于博客 API、`return_to` 与可选的导入页面标题抓取。两者可以相同，也可以分开；都必须是不含 path、query 或 fragment 的精确 `http(s)://host` origin。管理端 API 只接受 `PUBLIC_URL` 与主 `SITE_ORIGIN`，不继承额外可信 Origin。

需要让 `http://localhost:3000` 的前端连接线上普通评论、reaction 和 GitHub 登录接口时，在线上服务增加：

```env
TRUSTED_SITE_ORIGINS=http://localhost:3000
COOKIE_SAME_SITE=none
COOKIE_SECURE=true
```

前端请求必须设置 `credentials: "include"`。服务会对主站和额外 Origin 做精确 CORS/Origin 匹配，不接受通配符；OAuth callback 仍使用线上 `${PUBLIC_URL}/auth/github/callback`，完成后可返回 localhost。额外 Origin 不能读取或写入 `/api/admin/*`；即使当前 GitHub 账号是站长，普通 API 也会把该请求降级为普通用户权限，不能借 `/api/comments/:id` 删除他人评论。这等于授权本机 3000 端口上的代码使用线上普通用户登录态，只应在可信开发机上启用。

### 管理数据与隐私边界

- 用户和邮件页面允许站长按完整或部分邮箱搜索，并直接显示完整邮箱，不脱敏。这是 owner-only 排障能力，不提供全量导出。搜索使用 POST JSON，搜索词不进入 URL、访问日志或管理审计。
- GitHub 头像只从精确的 `https://avatars.githubusercontent.com` 加载，请求使用 `referrerpolicy="no-referrer"`；非法 URL 或加载失败时回退到 login 首字母。
- 评论可按状态、页面和时间筛选，且可查看父评论上下文。软删除本身只标记评论：`pending` 通知下次被 worker 领取时会因评论已删除而取消，删除不会立即把 dead 通知改为 `cancelled`。恢复时会永久取消当时的 `pending`/`dead` 历史通知；如果不恢复而手工重试 dead，worker 也会在领取后取消。恢复不创建或补发历史邮件。
- 评论列表每页 50 条，提供页码、上一页、下一页和筛选后的总条数。搜索回到第一页；刷新、编辑或删除后保留当前筛选和页码，删除导致页码超出范围时自动返回末页。翻页失败保留原列表，可重试。
- 每条评论提供「编辑」入口，站长可修改任意作者的 Markdown 正文，包括已删除评论；保存保持原有删除状态，不创建通知邮件。编辑与审计同事务提交，失败保留草稿，列表显示编辑时间。普通评论接口仍只允许作者本人编辑。
- 未删除评论另有「刷新翻译」入口，可按当前原文重新生成中文、英文和日文译文；刷新期间公开接口返回原文与 `pending` 状态，不改原评论、不发邮件。已删除评论不支持刷新翻译。
- 每条评论可直接切换「原文 / 中文 / English / 日本語」。未生成的语言显示为虚线禁用按钮，译文标注「机器翻译」；编辑始终使用原始 Markdown。查看管理列表不会触发翻译，稍后点击页面顶部「刷新」可读取已完成版本。关闭自动翻译后仍可查看有效缓存。
- 邮件页不返回正文或原始 SMTP 错误。`pending` 可取消，`dead` 可重置后重试，`sent` 和 `cancelled` 不可强制重发。邮件 outbox 是 at-least-once 交付：如果 SMTP 已接受邮件，但状态提交结果不可确认，后续重试可能造成重复投递。

管理 HTML 返回 `Cache-Control: no-store`、CSP、`X-Content-Type-Options: nosniff`、`Referrer-Policy: no-referrer` 和禁止嵌入的响应头。除受限的 GitHub 头像外，页面不加载第三方脚本、样式、字体或 CDN 资源。

### 持久化维护任务

数据库在全局范围最多保留一个维护任务为 `queued` 或 `running`；giscus 导入和 rerender 共用这个限制。runner 使用 PostgreSQL session advisory lock 保证只有一个实例执行任务，未取得锁的实例保持被动。取得锁后，启动恢复会把上次进程遗留的 `running` 标记为 `interrupted`。失败、取消或中断任务的重试会新建记录，并用 `retry_of` 指向旧任务，不覆盖原记录。

**giscus 导入：** 首次创建正式任务时，必须找到同一站长在过去 30 分钟内成功完成的 dry-run，且规范化后的 `owner/repo` 和有序去重 category 参数完全一致。已进入 `failed`、`cancelled` 或 `interrupted` 的正式任务可以复制原参数并建立 `retry_of` 重试；重试不重新检查 dry-run 或 30 分钟窗口，但仍要求服务端 `GITHUB_TOKEN` 可用且当前没有其他活动任务。正式导入按 Discussion 分事务提交；失败或取消时，已完成的 Discussion 保留，当前 Discussion 回滚。重试依赖导入器的幂等约束。`GITHUB_TOKEN` 只由服务端环境读取，不出现在浏览器、job 参数、数据库或日志中。对 `serve` 它是可选的：未配置时服务仍启动，但新建或重试导入任务不可用。

**rerender：** 执行时会对 `comments` 取 `SHARE ROW EXCLUSIVE` 表锁，并在一个数据库事务中扫描与更新全部评论。执行错误或取消会全部回滚，因此应在维护窗口运行，并预期期间的评论写请求可能等待或超时。失败、取消或中断后可按原参数重试。如果连接在 `COMMIT` 前后中断，提交结果可能无法确认；rerender 是幂等的，可安全重跑。

**全量刷新翻译：** 在「维护」页触发。需先启用 AI 翻译；确认后，将当前全部未删除评论重新入队，清空已有译文、重试次数和旧任务租约，返回入队数量。后台逐条生成三语内容，期间公开读取回退原文，会重新产生 AI API 用量。此操作复用翻译队列并记录 `translation.refresh_all` 审计，不创建导入/重渲染任务历史，也不受其单任务限制。入队和审计同事务提交，数据库失败或超时会回滚；已经发给上游的旧请求可能仍产生用量，但不能覆盖新结果。

### 系统页与连通检查

系统页显示 version、启动时间、uptime、`SITE_ORIGIN`、`PUBLIC_URL`、敏感配置的布尔「已配置/未配置」和最近检查状态，并提供 AI 翻译配置表单。不显示密钥明文、token、数据库 DSN、SMTP host/用户名/密码/发件人、session secret 或原始上游错误/响应体。每次数据库、SMTP 或 GitHub 检查都有独立 3 秒超时；SMTP 检查只连接、认证和 `NOOP`，不发信。这三类检查结果只保存在当前进程内，重启后可能为空。

AI 翻译默认关闭。在系统页填写 OpenAI 兼容的 Base URL（如 `https://api.example.com/v1`）、API Key 和供应商实际 model ID，启用并保存，再点击模型检测。检测使用已保存配置实际调用指定 model，验证最小三语 JSON 翻译响应，会产生供应商 API 用量；AI 调用最长 20 秒，该路由整体超时为 25 秒，其他 API 保持 5 秒。页面显示成功或认证失败、model 不可用、限流、超时、响应格式错误等固定结果分类。

配置保存在数据库，保存后无需重启。API Key 只在输入时提交，之后只显示「已配置」；省略 Key 时保留旧值。Key 使用已有 `SESSION_SECRET` 派生的密钥以 AES-GCM 加密，轮换该 secret 后需重新输入 Key。管理配置与检测接口同样仅允许站长从 `PUBLIC_URL` 或主 `SITE_ORIGIN` 访问，额外可信 Origin 无此权限。

### 常见运维故障

- `/admin` 返回 403：确认当前 GitHub 账号的数字 ID 与 `OWNER_GITHUB_ID` 一致，且 OAuth App callback 与 `PUBLIC_URL` 一致。不要用可变的 login 名替代数字 ID。
- 导入显示不可用：检查服务进程是否配置 `GITHUB_TOKEN`、token 权限与 `GITHUB_GRAPHQL_URL`；修正后重启服务。未配 token 不影响评论、邮件或其他管理页。
- 创建任务冲突：先检查已有的 `queued`/`running` 任务。进程崩溃后，runner 取得 advisory lock 会把遗留任务标为 `interrupted`，站长可从该终态创建重试。
- SMTP 检查失败：检查网络、端口、TLS 策略和认证；健康检查不会产生测试邮件。投递状态不确定时，先查收件端再手工重试 dead 记录。
- 翻译检测失败：先在系统页核对并保存 Base URL、Key 与实际 model ID，再重新检测；无需新增环境变量或重启。修正配置会重置失败和执行中的翻译任务，已完成译文可在评论页逐条刷新。
- rerender 期间评论写入变慢：这是表锁的预期影响；不要通过杀掉数据库连接强制「完成」。可在面板请求取消，等待整个事务回滚，并在维护窗口重试。

## 公开评论接口

评论线程支持顶层 `asc`/`desc` 排序和定向评论上下文接口，邮件中的
`#comment-<id>` 不再依赖目标恰好位于第一页。登录用户可以调用服务端 Markdown 预览，
渲染及消毒结果与实际发布一致；验证错误会单独返回稳定字段名。

`GET /api/pages/counts` 和 `GET /api/comments/recent` 是不读取 session 的公开安全投影，
带内容 ETag 与 `Cache-Control: public, max-age=30, stale-while-revalidate=60`；跨源前端应
用 `credentials: "omit"`。公开作者头像统一使用本服务签名 capability 路径
`/avatar/<user_id>/<token>`，顺序用户 ID 不能单独用于枚举账号；代理只接受
精确 GitHub HTTPS 头像源、同源重定向、JPEG/PNG/WebP/GIF，最多读取 2 MiB，上游错误
不会回显。

发表评论请求中的 `subscribe_page` 是必需布尔值，表示事务提交后的单篇讨论订阅状态；
也可用 `PUT /api/pages/subscription` 单独设置。`notify_replies` 仍是全部用户定向邮件的全局
总开关。评论目前不支持图片：Markdown 图片会被消毒移除，且没有上传接口；导入的
giscus 图片原始 Markdown 仍保留，未来可在规则变化后 rerender。

### 评论语言与机器翻译

`GET /api/pages/thread`、`GET /api/pages/thread/focus` 与 `GET /api/comments/recent` 支持
`lang=zh|en|jp`，省略默认中文；`ja` 是 `jp` 的别名，其他值返回 400。英文或日文原文
也可在默认中文请求中被翻译。首次读取按需排队，后台一次生成三种语言，请求先返回原文。

每条未删除评论返回 `requested_language`、`language`、`source_language`、
`is_machine_translated` 和 `translation_status`。前端用 `is_machine_translated` 显示
「机器翻译」标识：`translated` 返回已消毒的译文；目标语言与检测源语言相同则返回
`original`，标识为 false。`pending`、`failed`、`disabled` 均返回原文，未检测语言为
`und`。尚未配置或禁用时为 `disabled`，即使存在已完成译文也不应用。作者可见的
`body_md` 永远是原始 Markdown；管理列表默认显示原文，可切换查看已生成的各语言版本，邮件不翻译，公开已删除占位不增加语言字段。

译文持久化绑定原始 Markdown 与 HTML；编辑或 rerender 改变原文后不会继续显示旧译文。
每个内容版本最多尝试三次，前两次失败后分别等待 1、2 分钟，第三次失败停止自动重试；
反复 GET 不会重启失败任务。保存有效配置会重置失败和执行中的任务，已完成缓存保留，
可在管理评论页手动刷新。配置更改使旧任务结果失效；已发给上游的调用无法撤销其用量。
最近评论按语言 URL 缓存，ETag 随响应语言、译文和状态变化；pending 响应可能在原有
30 秒 freshness 窗口内继续展示，之后按 stale-while-revalidate 规则更新。

完整请求与响应见 [`docs/api.md`](docs/api.md)。

## 邮件通知

邮件只在评论创建成功时触发；编辑、删除、reaction 和导入均不发信。收件人按固定优先级选择并按 trim 后、大小写不敏感的邮箱去重：

- `owner_new_comment` 发往 `OWNER_EMAIL`，条件是该地址已配置且评论者不是博主。
- `reply` 发往父评论作者，条件是评论有 `parent_id`、父作者不是评论者本人、父作者有邮箱、已开启 `notify_replies` 且未被封禁。父作者是博主且已配置 `OWNER_EMAIL` 时，由上一封博主通知覆盖，不再重复发送；未配置 `OWNER_EMAIL` 时，博主按普通用户处理。
- `page_subscription` 发往该页面的其他订阅者；根评论与回复都会触发，要求有邮箱、全局开关已开启且未封禁。已由 owner 或直接回复通知覆盖的同一邮箱不重复发送。

`OWNER_EMAIL` 为空只会关闭 `owner_new_comment`；符合上述条件的普通回复通知仍会发送。SMTP 端口 `465` 使用隐式 TLS，`587` 强制 STARTTLS，其他端口（包括本地 Mailpit 的 `1025`）使用机会式 TLS。

邮件先写入 outbox，再由后台 worker 发送。失败后分别等待 1 分钟、5 分钟、30 分钟和 2 小时重试；第 5 次发送失败后状态变为 `dead`，不再重试。作用域退订 token 相互隔离：reply 链接关闭全局开关并取消该用户未发的 reply/page 邮件；页面订阅链接只取消这一篇。封禁用户也会关闭并取消用户通知。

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

标题按分类走两套映射：

| 分类 | Discussion 标题 | page.key |
|---|---|---|
| `Memos`（giscus specific 映射） | `memo/<id>`，`<id>` 限 `A-Za-z0-9_-` | `/memos/<id>` |
| 其他分类（giscus pathname 映射） | `/posts/hello` 或 `posts/hello`（**前导 `/` 可选**，giscus 是否写入取决于站点侧怎么传 term） | 规范化后的 pathname，如 `/posts/hello` |

pathname 映射会丢弃 query 与 hash、折叠重复 `/`、去掉末尾 `/`。含空白或控制字符（散文标题）、`..` 段、百分号转义的 `..`、反斜杠、非法 UTF-8 的标题一律跳过并打印。注意「单个词」的标题（如 `Welcome`）会被当作 pathname 映射成 `/Welcome`——标题层面无法区分它是页面还是随手开的讨论，所以要靠**只选真正承载评论的分类** + 先跑 `--dry-run` 看逐条结果来把关。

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

不要把真实 token 直接写进命令行或 shell 历史；上例用隐藏输入，部署环境应交给 secret manager 注入。GitHub token 的最小权限取决于类型：classic PAT 导入公开仓库需 `public_repo`，私有仓库需 `repo`。fine-grained PAT 自带所有公开仓库的只读访问，因此读公开 Discussion 和公开 commit 历史不需为邮箱补全另行放宽 `Contents`。导入目标是私有仓库时，选择该仓库的单一 resource owner 和目标仓库，授予 `Discussions: read`；只有确实需要查询 token 可访问的私有 commit 历史时，才对这些已选私有仓库增加 `Contents: read`。

导入器在用户公开邮箱缺失时，会查询该用户最近 10 个自有非 fork 仓库的默认分支 commit 来补全邮箱。fine-grained PAT 只能为一个 resource owner 和其已选仓库授予私有资源权限，不能因此访问任意评论者的私有仓库。不要为补全邮箱扩大私有仓库范围；可读的公开 commit 仍会被解析，越权或不可见的私有 commit 邮箱保持未解析且不阻断导入，可在正式导入汇总中检查数量。权限依据见 GitHub 的 [GraphQL Discussions 指南](https://docs.github.com/en/graphql/guides/using-the-graphql-api-for-discussions)、[GraphQL 认证说明](https://docs.github.com/en/graphql/guides/forming-calls-with-graphql) 和 [fine-grained PAT 资源选择说明](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/managing-your-personal-access-tokens#creating-a-fine-grained-personal-access-token)。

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

### 备份与升级

升级前对 PostgreSQL 做完整备份，并把备份按含邮箱的敏感数据保护：

```bash
pg_dump --format=custom --file=blog-comment-before-admin.dump "$DATABASE_URL"
```

控制面板 schema 由 `migrations/00003_admin_control_panel.sql` 创建。使用默认 `AUTO_MIGRATE=true` 时，新版 `serve` 在开始接受请求前自动执行所有尚未运行的 migration。如果生产环境设为 `AUTO_MIGRATE=false`，先用新版二进制执行以下命令，确认成功后再切换 `serve`：

```bash
DATABASE_URL="postgres://..." blog-comment migrate
```

不要在未完成 migration v3 时启用控制面板流量。v0.1.3 的 migration v4 会新增
`page_subscriptions`、outbox 收件用户/订阅页面字段和最近评论索引；已有 reply outbox
会按子评论的父作者回填收件用户，不会从现有全局通知开关推断任何单篇订阅；v0.1.2
已经发出的合法全局退订链接仍可使用。升级不改
已有评论、reaction 或 Markdown。migration v5 新增持久化翻译缓存、队列与管理配置表，
默认不启用 AI，完成 migration 后在系统页配置。备份中包含加密的 AI Key，恢复时须使用
对应的 `SESSION_SECRET`，或在管理网页重新输入 Key。回滚应使用已演练的 `pg_restore`/平台快照流程恢复
数据库与对应版本应用，不应只替换二进制却保留未确认兼容的 schema。

### 本地无 Docker 的限制

本机没有 Docker 时，可按「本地开发」的 Homebrew 步骤运行 PostgreSQL；邮件单元/集成测试使用内置假 SMTP 服务器，不需要 Mailpit。Mailpit 联调需在有 Docker 的开发环境执行 `docker compose up -d mailpit`；现有 compose 会把 SMTP `1025` 和 Web UI `8025` 端口绑定到本机，仅供开发使用，不要作为生产 SMTP 部署。

### 反向代理与 `TRUSTED_PROXIES`

服务在反向代理后面时，`TRUSTED_PROXIES` 必须列出该代理的 IP 或 CIDR，`X-Forwarded-For` 才会被采信；否则所有请求的客户端 IP 都是代理自己的地址。登录限速（10 次/分钟）按客户端 IP 计数，一旦取不到真实 IP，全站访客会共用同一个桶，一个人多点几下就把其他人挡在门外。

代理前面还挂着 Cloudflare 时，回源 IP 是 Cloudflare 的边缘节点：要么在代理层用 `CF-Connecting-IP` 覆写 `X-Forwarded-For`（推荐，列表只需信任本地代理），要么把 Cloudflare 的[公开 IP 段](https://www.cloudflare.com/ips/)一并写进 `TRUSTED_PROXIES`。

`TRUSTED_PROXIES` 的每个条目在启动时校验，必须能被解析成 IP（如 `192.168.1.1`）或 CIDR（如 `10.0.0.0/8`）；出现非法条目、或设置了但一个有效条目都没有（例如只写了逗号），启动会直接失败并列出问题条目。

## CI 与镜像

`.github/workflows/ci.yml`：push / PR 上跑 `go vet`、`golangci-lint`、`go test -race -p 1 ./...`（`services: postgres` 提供 `TEST_DATABASE_URL`）、`govulncheck`，以及只构建不推送的 `docker build`（验证 Dockerfile）。

`.github/workflows/docker.yml`：push 到 `main` 或 `v*` tag 时，先复用 `ci.yml` 确认测试通过，再用 `GITHUB_TOKEN` 推送多架构镜像到 GHCR。
