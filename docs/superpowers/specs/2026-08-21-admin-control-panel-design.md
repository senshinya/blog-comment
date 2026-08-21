# 站长控制面板设计

日期：2026-08-21
状态：实现完成，待终审
范围：在现有 `blog-comment serve` 中增加仅站长可访问的管理控制面板

## 1. 背景与目标

现有服务已经具备 GitHub OAuth、服务端 session、`OWNER_GITHUB_ID` 站长判定，以及封禁、解封和封禁列表 API，但没有生产可用的管理界面。站长仍需依赖 API、数据库或 CLI 完成评论审核、邮件排障、giscus 导入和 rerender。

本次增加一个与评论服务同进程、同域部署的 `/admin` 控制面板。它只允许 `OWNER_GITHUB_ID` 对应的 GitHub 用户登录，并覆盖以下工作：

- 查看核心统计、近期活动和服务状态。
- 搜索、删除和恢复评论。
- 搜索用户，封禁或解封用户。
- 按完整或部分邮箱搜索用户和邮件，直接显示完整邮箱。
- 查看邮件 outbox，取消待发邮件或重试死信。
- 从面板执行 giscus dry-run、正式导入和 rerender。
- 查看后台任务进度、结果、取消、失败和重试记录。
- 查看只读配置状态与管理操作审计。

控制面板应现代、简洁、响应式且可通过键盘完整操作。它不引入新的运行时服务或 Node 构建链。

## 2. 明确不做

- 不增加第二个管理员、角色表或权限编辑功能；唯一站长仍由 `OWNER_GITHUB_ID` 决定。
- 不允许在面板修改环境变量、密钥或其他运行时配置。
- 不把 GitHub token、SMTP 密码、数据库 DSN 或 session secret 发送到浏览器或写入数据库。
- 不提供用户、邮箱、评论或邮件的全量导出。
- 不展示邮件正文，也不允许强制重发已发送或系统取消的邮件。
- 不提供评论批量删除、用户批量封禁等高误操作风险能力。
- 不支持多实例竞争执行管理任务；当前部署模型仍是单个 `serve` 实例。
- 不增加 WebSocket、实时推送或时序指标系统；任务进度使用短轮询。
- 不把控制面板拆成独立前端仓库、独立域名或独立服务。

## 3. 总体架构

控制面板继续由现有 Go 二进制提供：

```text
浏览器
  ├─ GET /admin/*             服务端渲染的管理页面
  ├─ GET /admin/assets/*      embed 的 CSS 与原生 JavaScript
  └─ /api/admin/*             owner-only JSON API
                                  │
                                  ▼
                             internal/admin
                         ┌────────┼────────┐
                         ▼        ▼        ▼
                       store   job runner  health checks
                         │        │        │
                         └────────┴────────┘
                                  │
                              PostgreSQL
```

### 3.1 代码边界

- `internal/httpapi`：路由、模板响应、JSON binding、HTTP 错误映射和安全响应头。
- `internal/admin`：概览、查询、审核命令、任务状态机、任务 runner、连通检查和审计语义。
- `internal/store`：管理查询、任务与审计的 SQL，以及现有评论、用户和 outbox 写操作。
- `internal/httpapi/adminui`：嵌入模板、CSS、JavaScript 和图标资源。
- `internal/importer` 与现有 rerender 核心逻辑：提取可注入的进度回调，由 CLI 和管理任务共同复用，不复制业务实现。

管理 handler 不直接编排长任务，也不持有 GitHub token。所有长任务由 `internal/admin` 的 runner 执行。

### 3.2 前端技术

页面使用 Go `html/template` 生成完整 HTML，交互由小型 ES module 完成。筛选、分页、确认框、toast 和任务进度通过 `fetch` 局部更新；不使用 React、Vue、HTMX、CDN、第三方字体或远端脚本。

CSS 和 JavaScript 作为静态文件嵌入二进制。管理 HTML 使用 `Cache-Control: no-store`；带内容 hash 的静态资源可以长期缓存。

## 4. 管理登录与授权

### 4.1 登录入口

- `GET /admin`：匿名访问时渲染简洁登录页；owner session 进入概览；非 owner session 返回管理专用 403 页面。
- `GET /admin/login`：发起管理用途的 GitHub OAuth。
- GitHub OAuth App 的 callback 仍是现有 `/auth/github/callback`，无需增加或修改 callback URL。

OAuth state 增加签名字段 `purpose`。合法值只有 `comment` 和 `admin`；旧的空值按 `comment` 处理。管理入口生成 `purpose=admin`，目标固定为同源 `/admin`，不接受调用方提供的任意管理返回地址。

### 4.2 callback 行为

callback 在校验 state、交换 code 并读取 GitHub `/user` 后分流：

- `purpose=comment`：保持现有行为，读取邮箱、upsert 用户、签发 session，并返回博客站点。
- `purpose=admin` 且 GitHub 数字 ID 等于 `OWNER_GITHUB_ID`：读取邮箱、upsert owner、签发现有 `bc_session`，303 到 `/admin`。
- `purpose=admin` 且 ID 不匹配：不读取邮箱、不 upsert 用户、不签发 session，303 到通用的 `/admin/access-denied` 页面。

管理登录失败不在 URL 中携带 GitHub login、ID 或错误详情。详细原因只进入脱敏的服务端结构化日志。

### 4.3 每请求授权

登录成功不是永久授权证明。每个 `/admin` 页面和 `/api/admin/*` 请求都通过现有 session middleware 重新读取用户，并要求 `viewer.IsOwner`。运行时改变 `OWNER_GITHUB_ID` 后，旧 owner session 会立即失去管理权限。

普通评论登录保持不变。普通用户访问管理入口不会被登出，也不会获得任何管理数据。

## 5. 页面与交互设计

### 5.1 视觉系统

界面采用中性背景、克制的强调色、清晰字级、充足留白和轻量边框，不使用装饰性渐变或大面积卡片堆叠。使用系统字体与 CSS custom properties，跟随 `prefers-color-scheme` 支持深浅色。

- 桌面端：固定左侧导航，右侧为最大宽度内容区。
- 平板与手机：导航折叠为顶部菜单，表格切换为紧凑列表卡片。
- 所有交互有可见 focus ring、明确 disabled/loading 状态和屏幕阅读器标签。
- 动画尊重 `prefers-reduced-motion`。
- 图标为本地内嵌资源，不从第三方加载。

### 5.2 GitHub 头像

用户和评论记录允许显示 GitHub 头像。展示层只接受：

- scheme 为 `https`；
- host 精确为 `avatars.githubusercontent.com`；
- URL 不含 userinfo。

不合法或加载失败时使用 login 首字母头像。图片使用固定宽高、`loading="lazy"`、`decoding="async"` 和 `referrerpolicy="no-referrer"`，避免布局跳动和管理页面地址泄露。

### 5.3 概览

概览只展示有行动价值的信息：

- 评论总数、24 小时新增、软删除数。
- 用户总数、封禁数、24 小时活跃用户。
- pending、dead 邮件数和最早待发时间。
- 当前或最近一次维护任务。
- 数据库、SMTP、GitHub 导入能力的状态摘要。
- 服务版本、启动时间和最近管理操作。

概览不引入复杂图表。统计查询必须有固定上限和数据库超时。

### 5.4 评论

评论页面支持：

- 按正文、作者 login、页面 key 搜索。
- 按正常/已删除、页面和时间范围筛选。
- 按最近创建排序，使用稳定 cursor 分页。
- 查看纯文本正文、父评论上下文、作者、页面和时间。
- 跳转到博客原页面。
- 软删除正常评论，恢复已软删除评论。

评论正文永远通过 text node 展示，不把库存 `body_html` 插入管理 DOM。恢复评论不恢复或补发其历史通知邮件。

### 5.5 用户

用户页面支持：

- 按 login、GitHub 数字 ID 或邮箱搜索。
- 邮箱大小写不敏感，支持完整或部分匹配。
- 搜索结果直接显示完整邮箱，不做脱敏。
- 查看头像、显示名、login、GitHub ID、邮箱来源、通知状态、评论数、最近活动和封禁信息。
- 封禁、解封；封禁时可以选择同时软删除其评论。

部分邮箱搜索至少输入 3 个字符；不足 3 个字符时只执行精确匹配。搜索词长度有上限并使用 SQL 参数，不写 URL、日志或审计表。

### 5.6 邮件

邮件页面支持：

- 按完整或部分收件邮箱搜索，规则与用户邮箱搜索一致。
- 按 `pending`、`sent`、`dead`、`cancelled`、kind 和时间筛选。
- 显示完整收件邮箱、subject、kind、状态、attempts、时间和脱敏错误摘要。
- 取消 `pending` 邮件。
- 把 `dead` 邮件重新置为待处理。

不返回或展示 `body_text`、`body_html` 与原始 SMTP 错误。`sent` 不允许重发；`cancelled` 可能来自评论删除或业务取消，也不允许从面板重发。

### 5.7 维护任务

维护页面提供两个任务入口：

**giscus 导入**

- 输入 `owner/repo` 和一个或多个 category。
- 先运行 dry-run，展示映射、跳过项与统计。
- 首次创建正式导入时，只接受 30 分钟内、由同一 owner 完成且参数完全一致的成功 dry-run。
- token 只从服务端环境变量 `GITHUB_TOKEN` 读取；浏览器没有 token 输入框。

**rerender**

- 显示总评论数、当前 batch 参数和锁表/写入影响说明。
- 二次确认后创建后台任务。
- 保持现有单事务、全量成功或全量回滚语义。

任务详情展示结构化进度、开始/结束时间、摘要和脱敏错误。运行中任务可以请求取消；失败、取消或中断的任务可以用原参数创建新任务重试。

### 5.8 系统与审计

系统页显示：

- 版本、启动时间、`SITE_ORIGIN`、`PUBLIC_URL` 等非敏感运行信息。
- 数据库、SMTP、GitHub 导入 token 等配置的“已配置/未配置”。
- 数据库 ping、SMTP 连接与认证、GitHub token 验证的最近检查结果。

SMTP 检查不发送邮件。GitHub 检查只执行最小只读请求。每项检查有独立短超时，原始上游响应不返回浏览器。

审计页按时间倒序展示管理写操作的动作、目标、结果、request ID 和时间。它不保存邮箱、搜索词、正文、token、凭据或环境变量值。

## 6. 管理 API

所有管理 API 位于 `/api/admin`，经过 `Timeout`、`NoStore` 和 `RequireOwner`。管理 API 与普通评论 API 注册为 `/api` 下的两个平级路由组，避免继承只接受 `SITE_ORIGIN` 的现有 `CheckOrigin`。

管理 API 的 POST/DELETE 等非安全方法，以及携带邮箱或正文搜索条件的 POST query，只接受精确匹配 `PUBLIC_URL` origin 或现有 `SITE_ORIGIN` 的 `Origin`，并要求 JSON body。保留 `SITE_ORIGIN` 是为了不破坏已经发布的站长封禁 API；两个 origin 都来自启动配置，不接受通配、调用方传值或缺失 Origin。控制面板自身始终从 `PUBLIC_URL` 同源调用。

建议接口如下：

| 方法与路径 | 作用 |
|---|---|
| `GET /api/admin/overview` | 概览统计与近期活动 |
| `POST /api/admin/comments/query` | 评论筛选、搜索与分页 |
| `DELETE /api/admin/comments/:id` | 软删除评论 |
| `POST /api/admin/comments/:id/restore` | 恢复评论 |
| `POST /api/admin/users/query` | 用户、login、GitHub ID、邮箱搜索 |
| `POST /api/admin/users/:id/ban` | 封禁用户，可选软删除评论 |
| `DELETE /api/admin/users/:id/ban` | 解封用户 |
| `POST /api/admin/outbox/query` | 邮件筛选、邮箱搜索与分页 |
| `POST /api/admin/outbox/:id/cancel` | 取消 pending 邮件 |
| `POST /api/admin/outbox/:id/retry` | 重试 dead 邮件 |
| `POST /api/admin/jobs/query` | 任务筛选与分页 |
| `POST /api/admin/jobs/import-giscus` | 创建 dry-run 或正式导入任务 |
| `POST /api/admin/jobs/rerender` | 创建 rerender 任务 |
| `GET /api/admin/jobs/:id` | 读取任务进度与结果 |
| `POST /api/admin/jobs/:id/cancel` | 请求取消任务 |
| `POST /api/admin/jobs/:id/retry` | 按原参数创建重试任务 |
| `GET /api/admin/system` | 配置状态和最近连通检查 |
| `POST /api/admin/system/checks/:kind` | 执行单项短时连通检查 |
| `POST /api/admin/audit/query` | 审计筛选与分页 |

所有 query 接口默认返回 50 条、最大 100 条，并采用稳定 cursor。响应只包含当前页面所需字段，不提供无界 limit。

## 7. 数据模型

### 7.1 `admin_jobs`

| 列 | 类型 | 说明 |
|---|---|---|
| `id` | bigint identity PK | 任务 ID |
| `kind` | text | `import_giscus` / `rerender` |
| `status` | text | `queued` / `running` / `succeeded` / `failed` / `cancelled` / `interrupted` |
| `params` | jsonb | repo、categories、dry_run、batch 等安全参数；绝不含 token |
| `progress` | jsonb | 有界结构化进度 |
| `result` | jsonb | 有界结构化结果摘要 |
| `error_code` | text NULL | 稳定错误码 |
| `error_summary` | text NULL | 有长度上限的脱敏摘要 |
| `requested_by` | bigint FK users | 发起 owner |
| `retry_of` | bigint FK admin_jobs NULL | 被重试任务 |
| `cancel_requested_at` | timestamptz NULL | 取消请求时间 |
| `started_at` / `finished_at` | timestamptz NULL | 执行时间 |
| `created_at` / `updated_at` | timestamptz | 记录时间 |

用 partial unique index 保证全表最多一个 `status IN ('queued', 'running')` 的任务。`params`、`progress`、`result` 和错误摘要在应用层与数据库层限制大小。进度和结果使用字段白名单，只保存页数、计数、category、repo、page key 和跳过原因等管理信息，不保存作者邮箱、评论正文或远端响应体。

### 7.2 `admin_audit_logs`

| 列 | 类型 | 说明 |
|---|---|---|
| `id` | bigint identity PK | |
| `actor_user_id` | bigint FK users | owner 用户 |
| `action` | text | 稳定动作名 |
| `resource_type` | text | comment/user/outbox/job/system |
| `resource_id` | text NULL | 目标 ID；不使用邮箱作 ID |
| `outcome` | text | succeeded/rejected/failed |
| `metadata` | jsonb | 仅允许经过白名单的非敏感字段 |
| `request_id` | text | 对应请求 ID |
| `created_at` | timestamptz | |

直接管理写操作的成功审计与业务变更尽量在同一数据库事务提交。数据库不可用等无法写审计的失败仍进入结构化服务日志，但日志同样不含敏感字段。

## 8. 后台任务状态机

### 8.1 创建与领取

API 在事务中校验参数、权限、dry-run 前置条件与“无活动任务”约束，再写 `queued`。runner 使用 `FOR UPDATE SKIP LOCKED` 领取任务并改为 `running`。

页面每两秒读取任务详情。关闭或刷新页面不会影响任务。轮询在任务进入终态后停止。

### 8.2 进度

importer 与 rerender 使用结构化 reporter，而不是解析 CLI 输出。进度更新节流写入数据库，避免每条评论都产生一次 UPDATE。CLI 仍可通过 reporter adapter 保持现有文本输出。

### 8.3 取消与重启

取消 API 写入 `cancel_requested_at`。runner 同时维护运行任务的 cancel function，并定期从数据库观察取消标记：

- giscus import 在 GraphQL 请求、Discussion 边界和数据库操作中响应 context；已经提交的 Discussion 保留，当前事务回滚。
- rerender 在读取、渲染和写入中响应 context；任何取消或执行错误回滚整个事务。

runner 先取得 PostgreSQL session advisory lock，再恢复任务和开始领取；这避免误启动的第二个实例把仍在运行的任务标为中断。取得锁的 runner 会把此前遗留的 `running` 任务标为 `interrupted`。由于导入幂等、rerender 可安全重跑，owner 可以从终态任务创建一个引用 `retry_of` 的新任务。任务记录本身不被复用或覆盖。

### 8.4 dry-run 前置条件

首次创建正式导入时，数据库必须存在一条满足以下条件的成功 dry-run：

- `kind=import_giscus` 且 `params.dry_run=true`；
- normalized repo 与有序去重后的 categories 完全一致；
- `requested_by` 为当前 owner；
- `finished_at` 在过去 30 分钟内。

该校验和正式任务入队在同一事务内完成。

已进入 `failed`、`cancelled` 或 `interrupted` 的正式导入任务可以复制安全参数并建立 `retry_of` 重试。该重试不重新检查 dry-run 或 30 分钟窗口，但仍受服务端 token 可用性和单活动任务约束，并依赖导入器的幂等语义。

## 9. 搜索、隐私与日志

### 9.1 邮箱搜索

用户邮箱和 outbox 收件邮箱均支持大小写不敏感的精确与部分搜索。搜索接口使用 POST JSON，避免搜索词进入 URL、浏览器历史和常见反向代理 access log。SQL 使用参数化查询，输入会 trim、限制长度；短于 3 字符时只允许精确匹配。

owner 结果直接显示完整邮箱。这是明确的产品选择，因此通过更严格的认证、CSP、no-store、无第三方脚本和无全量导出降低意外泄露面。

### 9.2 不进入日志或审计的内容

- 邮箱与邮箱搜索词。
- 评论正文与正文搜索词。
- 邮件正文、原始 SMTP 错误和收件地址。
- GitHub token、OAuth code/access token。
- 数据库 DSN、SMTP 密码、session secret。
- 原始 GitHub/SMTP/数据库响应体。

HTTP request logger 继续只记录 path，不记录 query 或 body。管理操作日志使用稳定 action、资源数字 ID、结果和 request ID。

## 10. Web 安全

### 10.1 CSP 与响应头

管理 HTML 至少使用：

```text
default-src 'none';
script-src 'self';
style-src 'self';
img-src 'self' https://avatars.githubusercontent.com data:;
connect-src 'self';
form-action 'self';
frame-ancestors 'none';
base-uri 'none'
```

不使用内联脚本或内联事件处理器。页面同时返回 `Cache-Control: no-store`、`X-Content-Type-Options: nosniff` 和严格 referrer policy。

### 10.2 CSRF 与 XSS

- session cookie 继续使用 HttpOnly、Secure、SameSite=Lax。
- 管理路由不继承普通评论 API 的单一 Origin middleware；它只接受配置中的 `PUBLIC_URL` origin 与 `SITE_ORIGIN`，以兼容现有站长 API。控制面板请求使用前者，博客侧已有站长调用使用后者。
- 带 body 的请求必须为 `application/json`。
- Go 模板默认 escaping；JavaScript 只通过 `textContent` 和 DOM API 写用户数据。
- 评论 markdown 与邮件 subject 不进入 `innerHTML`。
- 所有状态更改在服务端重新检查当前状态，不依赖按钮是否 disabled。

### 10.3 高风险确认

封禁并删除评论、正式导入、rerender、任务取消等操作显示目标和影响范围，并要求明确确认。确认 UI 不是安全边界，服务端仍执行全部校验。

## 11. 错误处理

API 返回稳定错误码、用户可理解的短消息和 request ID。上游、数据库与 SMTP 原始错误不会直接返回。错误摘要经过控制字符清理、敏感模式过滤和长度限制。

UI 为四类状态提供独立呈现：

- validation：在字段旁显示并保留其他输入。
- forbidden/unauthorized：进入登录或无权限页面，不暴露资源是否存在。
- conflict：说明当前状态，例如已有活动任务或邮件已不再 pending。
- internal/unavailable：显示可重试提示和 request ID，不展示内部细节。

任务失败不会把浏览器请求保持到任务结束。失败信息写入有界、脱敏的 job 字段，完整排障信息只通过同样脱敏规则的服务端日志提供。

## 12. 配置与部署

`GITHUB_TOKEN` 对 `serve` 为可选配置：

- 未配置时服务正常启动，控制面板显示导入不可用，创建导入任务返回明确 validation/conflict 错误。
- 已配置时只存于进程内，不写数据库、不返回 API、不进入日志。
- 所需权限与现有 `import-giscus` CLI 相同。

现有 `PUBLIC_URL` 必须是控制面板的对外 origin。管理 Origin 校验从 `PUBLIC_URL` 解析 origin；博客 API 继续使用 `SITE_ORIGIN`。新 migration 由现有 auto-migrate 流程创建表和索引。

控制面板资源随现有镜像发布，不增加容器、端口或运行时依赖。README 说明管理 URL、严格 owner 登录、token 权限、维护任务语义、邮箱可见性和备份建议。

## 13. 测试策略

### 13.1 认证与权限

- fake GitHub 覆盖 owner 管理登录成功、非 owner 拒绝、篡改/过期 state、上游失败。
- 证明非 owner 管理登录不调用邮箱 API、不 upsert 用户、不创建 session。
- 匿名、普通用户和 owner 对每个页面/API 的权限矩阵。
- 现有评论 OAuth、session 续期、logout 和 API 行为回归。

### 13.2 Store 与任务

使用真实 PostgreSQL 覆盖：

- 评论、用户、邮箱和 outbox 搜索、排序与 cursor 分页。
- 部分邮箱大小写、短查询规则和输入边界。
- 单活动任务约束、并发入队、claim、进度、取消、终态和重试。
- 启动恢复把遗留 running 标为 interrupted。
- dry-run 参数规范化与 30 分钟有效期。
- audit 与业务写操作的事务语义。
- params/progress/result/audit 不包含 token、邮箱搜索词或正文。

### 13.3 HTTP 与安全

- CSP、no-store、frame 禁止、Origin 与 JSON content type。
- 模板 escaping、DOM 安全契约和非法头像 URL 回退。
- 完整邮箱只出现在 owner 响应；匿名和普通用户无法观察记录数量或存在性。
- 错误不回显 token、邮箱搜索词、DSN、SMTP 凭据或上游响应。

### 13.4 任务集成

- giscus dry-run、正式导入、Discussion 级部分提交、取消和幂等重试。
- rerender 成功、取消、writer/reporter 错误和全事务回滚。
- UI 创建任务后请求立即返回，任务进度可从新 session/页面继续读取。
- SMTP 检查只连接认证，不产生邮件。

### 13.5 UI 验收

- 1440px、1024px、390px 三档视口。
- 系统深色与浅色主题。
- 仅键盘完成导航、搜索、分页、确认和退出。
- loading、empty、validation、forbidden、conflict、internal 状态。
- GitHub 头像成功、CSP 拒绝与网络失败回退。
- 任务轮询不重置筛选、焦点或滚动位置。
- 检查 WCAG AA 文本对比度、label、焦点顺序和 reduced motion。

### 13.6 全仓门禁

- `go test -race -count=1 -p 1 ./...`
- `go vet ./...`
- `golangci-lint run ./...`
- `gofmt -l .`、`go mod tidy -diff`、`git diff --check`
- `go build ./...`、`govulncheck ./...`
- Docker build 与从旧 schema 执行 migration 的升级验证。
- 最终独立规格、质量和安全评审。

## 14. 验收标准

满足以下条件才视为完成：

1. 只有 `OWNER_GITHUB_ID` 对应用户能完成管理登录并读取任何管理数据。
2. 普通评论 OAuth 与现有公开 API 无行为回归。
3. 控制面板覆盖概览、评论、用户、邮件、维护任务、系统和审计六个区域。
4. 用户与邮件均可按完整或部分邮箱搜索，并向 owner 显示完整邮箱。
5. 评论可软删除和恢复；恢复不补发历史邮件。
6. pending 邮件可取消，dead 邮件可重试，sent/cancelled 不可强制重发。
7. 首次创建正式 giscus 导入必须有 30 分钟内同参数成功 dry-run；终态重试复制原参数且不重查时间窗口，token 只来自服务端环境。
8. 长任务记录持久化、同一时间最多一个、可取消、可观察并可从终态重试。
9. giscus 保持 Discussion 级提交，rerender 保持全事务回滚。
10. 邮箱搜索词、正文和所有凭据不进入 URL、日志、审计或 job 参数。
11. UI 现代简洁，在桌面、移动端、深浅色和键盘操作下均可用。
12. 所有新增 migration、测试、静态检查、漏洞检查和镜像构建门禁通过。
