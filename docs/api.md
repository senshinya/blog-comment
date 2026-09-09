# HTTP API

本文档描述 `blog-comment` 当前实现的 HTTP 接口。服务使用 GitHub OAuth 和 Cookie
会话，不提供 Bearer Token 或 API Key 认证。

示例中的地址约定：

- `https://comments.example.com`：服务的 `PUBLIC_URL`
- `https://blog.example.com`：博客的 `SITE_ORIGIN`
- `http://localhost:3000`：可选的额外 `TRUSTED_SITE_ORIGINS`

## 通用约定

### 会话与 Origin

GitHub OAuth 登录成功后，服务签发 `bc_session` Cookie。浏览器跨源调用 API 时必须
携带 Cookie：

```js
fetch("https://comments.example.com/api/me", {
  credentials: "include",
});
```

`bc_session` 是 bearer credential，应像密码一样保护，不要写入日志、提交到仓库或
发送给其他人。

除明确的公开缓存读取接口外，所有 `/api/*` 响应都带 `Cache-Control: no-store`。
非安全方法（`POST`、`PUT`、`PATCH`、`DELETE`）还必须满足：

- 普通 API 的 `Origin` 必须精确等于 `SITE_ORIGIN` 或 `TRUSTED_SITE_ORIGINS` 中的一项。
- `/api/admin/*` 的 `Origin` 必须精确等于 `PUBLIC_URL` 或 `SITE_ORIGIN`。
- 有请求体时，`Content-Type` 必须是 `application/json`。
- 请求体上限为 64 KiB。

服务只为精确匹配的普通站点 Origin 返回 CORS 凭据响应头，不使用通配符。额外可信
Origin 仅适用于普通评论 API、reaction、评论登录与退出；即使携带站长 Cookie，也不能
调用或读取 `/api/admin/*`，普通 API 中的 owner 专属分支也会被降级，因此不能删除他人
评论。站长控制面板通常与服务同源，因此不依赖跨源 CORS。

`GET /api/pages/counts`、`GET /api/comments/recent` 和 `/avatar/:user_id/:token` 在 session
中间件之前注册，不读取、续期或清理 Cookie。前两个 JSON 接口应使用：

```js
fetch(url, {credentials: "omit"});
```

它们只对精确可信 Origin 返回无凭据 CORS，响应带 ETag 与
`Cache-Control: public, max-age=30, stale-while-revalidate=60`。头像响应缓存一小时。

localhost 跨站连接线上接口时，服务端需要配置：

```env
TRUSTED_SITE_ORIGINS=http://localhost:3000
COOKIE_SAME_SITE=none
COOKIE_SECURE=true
```

`SameSite=None` 让浏览器在 `credentials: "include"` 请求中携带线上 session Cookie；
服务仍以精确 Origin 校验写请求。未设置这些变量时保持原有 Lax Cookie 和单主站行为。

### 数据格式

- 除 OAuth 跳转、管理页面和退订页外，响应均为 JSON 或空响应体。
- ID 是正整数，数据库类型为 `bigint`。
- 时间使用 RFC 3339，例如 `2026-08-22T05:38:25Z`。
- 可空字段使用 `null`；列表接口保证 `items` 为数组。
- 每个响应都带 `X-Request-ID`。客户端可传入 1–64 字节的
  `[A-Za-z0-9._:-]`；无效值会被替换为服务端生成的 16 位十六进制值。

### 错误

标准错误体：

```json
{
  "error": {
    "code": "validation",
    "message": "不能为空",
    "field": "body_md",
    "request_id": "7b2b64ffb814d4a1"
  }
}
```

只有 `validation` 错误带稳定的 `field`；其他错误省略该字段。客户端不应解析中文
`message` 来定位表单字段。

| HTTP | `code` | 含义 |
|---:|---|---|
| 400 | `validation` | 请求字段或 JSON 不合法 |
| 401 | `unauthorized` | 需要登录 |
| 403 | `forbidden` | 没有权限或 Origin/Content-Type 不符合要求 |
| 403 | `banned` | 当前账号已被封禁 |
| 404 | `not_found` | 资源不存在或已删除 |
| 409 | `conflict` | 当前资源状态不允许该操作 |
| 429 | `rate_limited` | 触发限速；同时返回 `Retry-After`，错误体含 `retry_after` |
| 500 | `internal` | 服务内部错误；响应不包含原始数据库、GitHub 或 SMTP 错误 |

### 分页

评论线程使用不透明字符串 `cursor`。管理列表默认使用倒序 ID 游标：首次请求传
`before_id: 0`，后续请求原样传回响应中的 `next_before_id`。管理列表默认返回 50
条，最多 100 条。管理评论查询还支持 `page` 页码模式，供网页分页器直接跳页；
其响应提供总条数和总页数，与游标模式二选一。

## 路由总览

### 运行状态、认证与退订

| 方法 | 路径 | 认证 | 成功响应 |
|---|---|---|---|
| GET | `/healthz` | 无 | 200 或 503 JSON |
| GET | `/auth/github/login` | 无 | 302 跳转 GitHub |
| GET | `/auth/github/callback` | OAuth state | 303 跳转站内地址 |
| POST | `/auth/logout` | 可选 | 204 |
| GET | `/admin/login` | 无 | 302 跳转 GitHub，仅允许站长身份 |
| GET | `/unsubscribe?token=...` | 退订 token | 200 HTML |
| POST | `/unsubscribe?token=...` | 退订 token | 200 HTML |

### 评论区 API

| 方法 | 路径 | 认证 | 成功响应 |
|---|---|---|---|
| GET | `/api/me` | 可选 | 200 |
| PATCH | `/api/me` | 登录且未封禁 | 200 |
| GET | `/api/pages/thread` | 可选 | 200 |
| GET | `/api/pages/thread/focus` | 可选 | 200 |
| GET | `/api/pages/counts` | 无 | 200 |
| GET | `/api/comments/recent` | 无 | 200 |
| GET | `/avatar/:user_id/:token` | 无 | 200 图片 |
| PUT | `/api/pages/subscription` | 登录且未封禁 | 200 |
| POST | `/api/comments/preview` | 登录且未封禁 | 200 |
| POST | `/api/comments` | 登录且未封禁 | 201 |
| PATCH | `/api/comments/:id` | 作者且未封禁 | 200 |
| DELETE | `/api/comments/:id` | 作者或站长，且未封禁 | 204 |
| PUT | `/api/reactions` | 登录且未封禁 | 200 |
| DELETE | `/api/reactions` | 登录且未封禁 | 200 |

### 站长 API

以下接口全部要求当前 GitHub 用户等于 `OWNER_GITHUB_ID`。

| 方法 | 路径 | 成功响应 |
|---|---|---|
| GET | `/api/admin/overview` | 200 |
| POST | `/api/admin/audit/query` | 200 |
| POST | `/api/admin/comments/query` | 200 |
| PATCH | `/api/admin/comments/:id` | 204 |
| DELETE | `/api/admin/comments/:id` | 204 |
| POST | `/api/admin/comments/:id/restore` | 204 |
| POST | `/api/admin/comments/:id/translation/refresh` | 202 |
| POST | `/api/admin/users/query` | 200 |
| POST | `/api/admin/users/:id/ban` | 200 |
| DELETE | `/api/admin/users/:id/ban` | 200 |
| GET | `/api/admin/bans` | 200 |
| POST | `/api/admin/outbox/query` | 200 |
| POST | `/api/admin/outbox/:id/cancel` | 204 |
| POST | `/api/admin/outbox/:id/retry` | 204 |
| POST | `/api/admin/jobs/import` | 201 |
| POST | `/api/admin/jobs/rerender` | 201 |
| POST | `/api/admin/jobs/query` | 200 |
| GET | `/api/admin/jobs/:id` | 200 |
| POST | `/api/admin/jobs/:id/cancel` | 202 |
| POST | `/api/admin/jobs/:id/retry` | 201 |
| GET | `/api/admin/system` | 200 |
| POST | `/api/admin/system/checks/:kind` | 200 |
| GET | `/api/admin/translation/config` | 200 |
| PUT | `/api/admin/translation/config` | 200 |
| POST | `/api/admin/translation/check` | 200 |
| POST | `/api/admin/translation/refresh` | 202 |

## 运行状态与认证

### `GET /healthz`

数据库在 2 秒内可连接时：

```json
{
  "status": "ok",
  "version": "v1.2.3"
}
```

数据库不可用时返回 503，`status` 为 `down`。

### `GET /auth/github/login`

开始普通评论用户的 GitHub OAuth 登录。

查询参数：

| 参数 | 必需 | 说明 |
|---|---|---|
| `return_to` | 否 | 登录后返回地址；只接受 `SITE_ORIGIN` 或 `TRUSTED_SITE_ORIGINS` 中任一 Origin 的站内地址，其他值回落到主站首页 |

该入口按客户端 IP 限制为每分钟 10 次。服务设置 10 分钟有效的 HttpOnly OAuth
state Cookie，并以 302 跳转到 GitHub。

### `GET /auth/github/callback`

由 GitHub OAuth App 调用，应用客户端不应直接调用。回调会校验 state、读取 GitHub
用户资料与主邮箱、写入用户和会话，然后以 303 跳转到 `return_to`。失败时普通登录
返回站内地址并附加 `comment_login=failed`；站长登录失败跳转
`/admin/access-denied`。

### `GET /admin/login`

开始站长专用 OAuth 登录，成功后固定返回 `PUBLIC_URL/admin`。如果 GitHub numeric
ID 不等于 `OWNER_GITHUB_ID`，不会创建会话。

### `POST /auth/logout`

删除当前服务端会话并清除 Cookie。无请求体，成功返回 204。

```bash
curl -i -X POST 'https://comments.example.com/auth/logout' \
  -H 'Origin: https://blog.example.com' \
  -b cookies.txt
```

### `GET|POST /unsubscribe`

邮件中的作用域退订入口，查询参数 `token` 必需。该接口不依赖会话，也不校验 Origin。
直接回复邮件使用全局 token：关闭 `notify_replies` 并取消该用户 pending/dead 的 reply
与页面订阅邮件；页面订阅邮件使用单篇 token：只删除对应页面订阅并取消该页未发邮件。
两个作用域签名互不替换，操作均幂等并返回不可缓存的 HTML；无效或被篡改的 token
返回 400 HTML。

## 当前用户

### `GET /api/me`

匿名访问：

```json
{
  "user": null
}
```

登录后：

```json
{
  "user": {
    "id": 12,
    "login": "octocat",
    "name": "The Octocat",
    "avatar_url": "https://comments.example.com/avatar/12/<signed-token>",
    "email": "octocat@example.com"
  },
  "is_owner": false,
  "notify_replies": true,
  "banned": false,
  "ban_reason": null
}
```

`email` 仅在当前用户自己的响应中出现。

### `PATCH /api/me`

```json
{
  "notify_replies": false
}
```

`notify_replies` 必须是布尔值。响应结构与登录后的 `GET /api/me` 相同。

## 页面与评论

页面 `key` 是博客 pathname，必须以 `/` 开头，最长 512 字节。服务会丢弃 query 和
hash、折叠重复 `/`、移除末尾 `/`，并拒绝空白、控制字符和 `..` 路径段。

### 评论语言与机器翻译

线程、定向线程和最近评论支持查询参数 `lang=zh|en|jp`，省略或空值默认 `zh`；
`ja` 是 `jp` 的别名，响应统一使用 `jp`。其他值返回 400 validation，`field` 为 `lang`。
默认中文同样会将英文、日文原文翻成中文，并非只翻译原本的中文评论。

这三个读取接口的每条未删除评论新增以下字段：

| 字段 | 含义 |
|---|---|
| `requested_language` | 规范化后的目标语言：`zh`、`en` 或 `jp` |
| `language` | 当前 `body_html` 的语言；尚未检测时为 `und` |
| `source_language` | AI 检测的原文语言：`zh`、`en`、`jp` 或 `und` |
| `is_machine_translated` | 当前正文是否为机器译文；前端据此显示「机器翻译」标识 |
| `translation_status` | 下表中的展示状态 |

| `translation_status` | `body_html` | 语言字段与机器翻译标识 |
|---|---|---|
| `original` | 原文；目标语言与已检测的源语言相同 | `language = source_language = requested_language`，标识为 `false` |
| `translated` | 已完成并消毒的目标语言译文 | `language = requested_language`，标识为 `true` |
| `pending` | 原文；任务排队或执行中 | `language`、`source_language` 为 `und`，标识为 `false` |
| `failed` | 原文；本次翻译失败，包括等待自动重试期间 | `language`、`source_language` 为 `und`，标识为 `false` |
| `disabled` | 原文；尚未配置或已关闭翻译，即使已有译文缓存也不使用 | `language`、`source_language` 为 `und`，标识为 `false` |

首次读取按需排队，HTTP 请求不等待 AI；后台一次检测源语言并翻译三种语言。
`body_md` 仍仅在作者可编辑时返回，始终是原始 Markdown，编辑器不可从译文还原正文。
管理列表默认显示原文，可通过语言按钮查看已有译文；管理读取本身不触发翻译。
Markdown 预览和通知邮件不翻译，公开软删除占位不增加语言字段。

缓存持久化并绑定当前原始 Markdown 与 HTML；作者或站长编辑、rerender 改变原文后，
旧译文不再适用。每个内容版本最多尝试三次，前两次失败分别等待 1、2 分钟后重试；
第三次失败停止自动重试，后续 GET 不会重置次数。保存有效配置会重置失败和执行中的
任务，保留已完成缓存；可由站长逐条手动刷新已完成或失败的翻译。

### `GET /api/pages/thread`

查询参数：

| 参数 | 必需 | 说明 |
|---|---|---|
| `key` | 是 | 页面 pathname |
| `order` | 否 | `asc` 或 `desc`，默认 `asc`；可简写为 `order=asc\|desc` 的二选一 |
| `cursor` | 否 | 响应中的不透明 `next_cursor` |
| `limit` | 否 | 每页顶层评论数，默认 50，范围 1–100 |
| `lang` | 否 | `zh`（默认）、`en`、`jp`；`ja` 是 `jp` 的别名 |

分页只限制顶层评论；每个已选顶层评论的完整回复子树会一起返回。`order` 只改变顶层
评论方向（查询写作 `order=asc|desc`），回复始终按时间升序。cursor 绑定方向且带版本；旧格式、损坏值或跨方向复用
都会返回 `field: "cursor"` 的 validation。

```json
{
  "page": {
    "id": 8,
    "key": "/posts/hello",
    "title": "Hello",
    "reactions": {"heart": 3},
    "viewer_reactions": ["heart"],
    "viewer_subscribed": true
  },
  "comments": [
    {
      "id": 42,
      "parent_id": null,
      "depth": 0,
      "user": {
        "id": 12,
        "login": "octocat",
        "name": "The Octocat",
        "avatar_url": "https://comments.example.com/avatar/12/<signed-token>",
        "is_owner": false
      },
      "body_html": "<p>你好</p>\n",
      "body_md": "Hello",
      "requested_language": "zh",
      "language": "zh",
      "source_language": "en",
      "is_machine_translated": true,
      "translation_status": "translated",
      "created_at": "2026-08-22T05:38:25Z",
      "edited_at": null,
      "reactions": {"+1": 2},
      "viewer_reactions": ["+1"],
      "can_edit": true,
      "can_delete": true
    }
  ],
  "next_cursor": null,
  "total_comments": 1
}
```

上述示例为默认 `lang=zh` 且英文原文已译好的响应。只有当前用户可以编辑该评论时
才返回原始 `body_md`。软删除评论只返回占位字段：

```json
{
  "id": 42,
  "parent_id": null,
  "depth": 0,
  "deleted": true
}
```

页面尚不存在时，`page` 和 `next_cursor` 为 `null`，`comments` 为空数组，
`total_comments` 为 0。

### `GET /api/pages/thread/focus`

邮件深链接中的 `#comment-42` 应由客户端解析后调用：

```http
GET /api/pages/thread/focus?key=/posts/hello&comment_id=42&lang=jp
```

`lang` 可省略（默认中文），语言字段与普通线程一致。

接口验证评论属于该页面，沿父链定位顶层评论，并返回包含目标的完整可见子树、当前页面
评论总数和 `focus_comment_id`。删除后仍有可见后代的占位节点可定位；被裁掉的已删除
叶子返回 404。客户端渲染响应后再滚动到 `comment-42`，无需扫描普通分页。

### `GET /api/pages/counts`

同名查询参数 `key` 可重复，至少 1 个、最多 50 个。响应按规范化后的 key 建索引；
未知页面返回零值。

```http
GET /api/pages/counts?key=/posts/hello&key=/posts/other
```

```json
{
  "/posts/hello": {
    "comments": 12,
    "reactions": {"heart": 3, "rocket": 1}
  },
  "/posts/other": {
    "comments": 0,
    "reactions": {}
  }
}
```

该接口不读取会话，响应带内容 ETag 与
`Cache-Control: public, max-age=30, stale-while-revalidate=60`。客户端必须用
`credentials: "omit"`；`If-None-Match` 命中返回 304。

### `GET /api/comments/recent`

返回未删除评论，固定按 `(created_at,id)` 倒序。`limit` 默认 20、最大 50；`cursor`
为仅适用于本接口的不透明版本化游标。`lang` 规则与线程一致，默认中文：

```http
GET /api/comments/recent?limit=20&lang=en
```

以下示例为英文原文已检测完成、请求英文的响应：

```json
{
  "items": [{
    "id": 42,
    "parent_id": null,
    "created_at": "2026-08-22T05:38:25Z",
    "page": {"key": "/posts/hello", "title": "Hello"},
    "author": {
      "id": 12,
      "login": "octocat",
      "name": "The Octocat",
      "avatar_url": "https://comments.example.com/avatar/12/<signed-token>"
    },
    "body_html": "<p>Hello</p>\n",
    "requested_language": "en",
    "language": "en",
    "source_language": "en",
    "is_machine_translated": false,
    "translation_status": "original"
  }],
  "next_cursor": null
}
```

该安全投影不含邮箱、`body_md`、封禁状态、编辑/删除权限或 viewer reaction，缓存与
`credentials: "omit"` 规则和 counts 相同。ETag 根据包含语言、译文和翻译状态的响应
内容生成；客户端缓存的 pending 响应在 30 秒 freshness 窗口内可能仍显示原文，
随后按原有 stale-while-revalidate 规则更新。切换语言时应使用对应的 `lang` URL。

### `GET /avatar/:user_id/:token`

公开、sessionless 的 GitHub 头像代理。`token` 是绑定单个内部用户 ID 的 HMAC
capability，客户端只应使用 API 返回的完整 `avatar_url`，裸顺序 ID 或伪造 token 返回
404 且不接触上游。服务只抓取数据库中的精确
`https://avatars.githubusercontent.com` URL，不转发 Cookie/Authorization，只允许同源
重定向，正文最多 2 MiB，且只接受 JPEG、PNG、WebP、GIF。成功响应带内容 ETag 与
`Cache-Control: public, max-age=3600, stale-while-revalidate=86400`；非法源返回固定 404，
上游失败返回固定 502，不回显上游正文或错误。

### `PUT /api/pages/subscription`

设置单篇讨论订阅的最终状态：

```json
{"key":"/posts/hello","subscribed":true}
```

`subscribed` 必须是布尔值。订阅只操作已有页面，不能创建页面或修改标题；订阅未知页面
返回 404，取消未知页面幂等返回 `{"subscribed":false}`。订阅状态不要求当前已有邮箱；实际发信仍要求全局
`notify_replies=true`、有邮箱且未封禁。

### `POST /api/comments/preview`

```json
{"body_md":"**hello**"}
```

成功返回 `{"body_html":"<p><strong>hello</strong></p>\n"}`。预览与发布使用同一
`NormalizeBody`、Markdown 渲染及消毒规则，不写数据库、不创建 outbox，也不消耗
发表评论额度；独立限速为每用户每分钟 30 次。

### `POST /api/comments`

```json
{
  "key": "/posts/hello",
  "title": "Hello",
  "parent_id": null,
  "body_md": "支持 **Markdown**。",
  "subscribe_page": true
}
```

| 字段 | 约束 |
|---|---|
| `key` | 必需，页面 pathname |
| `title` | 可为空，最多 200 个 Unicode 字符 |
| `parent_id` | 可空；非空时父评论必须属于同一页面且未删除 |
| `body_md` | trim 后 1–10000 个 Unicode 字符 |
| `subscribe_page` | 必需布尔值；作为本次事务提交后的单篇订阅最终状态 |

最大回复深度为 50。每个用户 15 秒内只能创建 1 条评论，滚动 1 小时内最多 20 条；
统计包含之后被软删除的评论。成功返回 201 和新建的评论对象。

评论目前不支持图片：Markdown 图片会被消毒器移除，也没有上传接口。历史 giscus
图片的 `body_md` 会保留，未来若放开规则可 rerender，但当前 `body_html` 不显示图片。

### `PATCH /api/comments/:id`

此公开接口仅允许评论作者编辑。站长编辑其他作者的评论须使用管理接口
`PATCH /api/admin/comments/:id`。

```json
{
  "body_md": "更新后的 Markdown"
}
```

成功返回 200 和更新后的评论对象。编辑不会发送邮件。

### `DELETE /api/comments/:id`

作者或站长可以软删除未删除的评论，成功返回 204。封禁用户不能删除。重复删除返回
404。删除不会直接删除回复；读取线程时该评论显示为占位节点。

## Reactions

支持的 emoji 名称与 GitHub 对齐：

```text
+1  -1  laugh  hooray  confused  heart  rocket  eyes
```

### `PUT /api/reactions`

幂等添加 reaction。评论目标：

```json
{
  "target_type": "comment",
  "target_id": 42,
  "emoji": "heart"
}
```

页面目标使用 `key`；`title` 可选，页面不存在时会创建：

```json
{
  "target_type": "page",
  "key": "/posts/hello",
  "title": "Hello",
  "emoji": "rocket"
}
```

### `DELETE /api/reactions`

请求体与 `PUT` 相同，幂等移除 reaction。两个接口都返回目标的最新汇总：

```json
{
  "reactions": {"heart": 3, "rocket": 1},
  "viewer_reactions": ["heart"]
}
```

reaction 修改按用户限制为每分钟 60 次。匿名或封禁用户不能修改；已删除评论返回 404。
reaction 不触发邮件通知。

### giscus 导入

`import-giscus` 和站长导入任务会导入 Discussion、评论及回复上的 reactions，并分页
读取全部数据。映射如下：

| GitHub `ReactionContent` | 本服务 `emoji` |
|---|---|
| `THUMBS_UP` | `+1` |
| `THUMBS_DOWN` | `-1` |
| `LAUGH` | `laugh` |
| `HOORAY` | `hooray` |
| `CONFUSED` | `confused` |
| `HEART` | `heart` |
| `ROCKET` | `rocket` |
| `EYES` | `eyes` |

Discussion reaction 写到页面，评论和回复 reaction 写到对应评论。同一用户、目标和 emoji
重复导入时不会重复计数。未知类型或缺少用户的 reaction 会被跳过；仅参与 reaction 的
用户也会被导入。

## 站长 API

站长响应可能包含完整用户邮箱或收件邮箱，因此仅允许站长会话访问，并且全部禁止
缓存。管理查询中的 `before_id` 默认传 0，`limit` 为 0 时使用 50，大于 100 时按
100 处理。

### 概览

#### `GET /api/admin/overview`

```json
{
  "comments": {"total": 120, "recent": 8, "deleted": 3},
  "users": {"total": 40, "banned": 1, "recent_active": 6},
  "mail": {
    "pending": 2,
    "dead": 1,
    "oldest_pending_at": "2026-08-22T05:30:00Z"
  },
  "latest_job": {
    "id": 9,
    "kind": "import_giscus",
    "status": "succeeded",
    "started_at": "2026-08-22T05:31:00Z",
    "finished_at": "2026-08-22T05:32:00Z",
    "created_at": "2026-08-22T05:30:59Z",
    "updated_at": "2026-08-22T05:32:00Z"
  },
  "recent_audit": [],
  "version": "v1.2.3",
  "started_at": "2026-08-22T04:00:00Z",
  "uptime_seconds": 5890
}
```

`recent` 和 `recent_active` 使用最近 24 小时口径，评论后来被软删除仍计入当时活动。

### 审计日志

#### `POST /api/admin/audit/query`

```json
{
  "before_id": 0,
  "limit": 50,
  "action": "comment.delete",
  "resource_type": "comment",
  "outcome": "succeeded"
}
```

`resource_type` 可选值：`comment`、`user`、`outbox`、`job`、`system`。
`outcome` 可选值：`succeeded`、`rejected`、`failed`。`action` 为空表示全部；非空时
允许小写字母、数字及 `._-:`，最长 64 字节。

```json
{
  "items": [
    {
      "id": 28,
      "actor_user_id": 1,
      "action": "comment.delete",
      "resource_type": "comment",
      "resource_id": "42",
      "outcome": "succeeded",
      "request_id": "admin-7",
      "created_at": "2026-08-22T05:38:25Z"
    }
  ],
  "next_before_id": 28
}
```

响应不会返回审计 metadata。

### 评论管理

#### `POST /api/admin/comments/query`

管理网页使用页码模式，每页 50 条；以下示例请求第一页：

```json
{
  "search": "hello",
  "state": "live",
  "page_key": "/posts/hello",
  "created_after": "2026-08-01T00:00:00Z",
  "created_before": "2026-08-31T23:59:59Z",
  "page": 1,
  "limit": 50
}
```

- `search` 为空表示全部；非空时 3–200 个字符，不区分大小写地部分匹配正文、作者
  login 或页面 key。`%`、`_` 和反斜杠按普通字符处理。
- `state` 可为 `live`、`deleted` 或空。
- 时间边界均包含端点，且开始时间不能晚于结束时间。
- `page_key` 非空时精确匹配。
- `page`：可选正整数。提供时按 ID 倒序返回指定页，`before_id` 必须省略或为 0；
  同时提供非零游标返回 400 validation。超出末页时返回实际最后一页，避免删除后停留在空页。
- `limit`：每页条数，省略或为 0 时使用 50，大于 100 时按 100；负数返回 400。
- 省略 `page`（或传 `null`）保留原有 `before_id` 游标模式，继续返回 `next_before_id`。

页码模式响应额外包含 `pagination`，不返回 `next_before_id`：

```json
{
  "items": [],
  "pagination": {"page": 1, "page_size": 50, "total": 0, "total_pages": 0}
}
```

`total` 为当前筛选条件下的评论总数，`total_pages` 为按 `page_size` 计算的总页数，
`page` 为实际返回页。无匹配评论时固定 `page: 1`、`total_pages: 0`、`items: []`。
计数和本页内容使用同一个只读数据库快照；每次翻页重新读取，期间新增、删除或修改
筛选相关内容可能改变总数与页面分布。网页搜索从第一页开始，刷新、编辑和删除后保留
当前已应用的筛选条件与页码；翻页失败保留原页面，允许重试。

响应的 `items` 包含原始 `body_md`、页面、作者、可选的父评论上下文，以及各语言版本。
不返回用户邮箱；HTML 只存在于可用版本的 `translations[].body_html`：

```json
{
  "items": [
    {
      "id": 43,
      "parent_id": 42,
      "depth": 1,
      "body_md": "回复内容",
      "source_language": "zh",
      "translation_status": "ready",
      "translations": [
        {"language": "zh", "available": true, "is_machine_translated": false, "body_html": "<p>回复内容</p>"},
        {"language": "en", "available": true, "is_machine_translated": true, "body_html": "<p>Reply content</p>"},
        {"language": "jp", "available": true, "is_machine_translated": true, "body_html": "<p>返信内容</p>"}
      ],
      "page_key": "/posts/hello",
      "page_title": "Hello",
      "author": {
        "id": 13,
        "github_id": 583232,
        "login": "reply-user",
        "name": "Reply User",
        "avatar_url": "https://avatars.githubusercontent.com/u/583232"
      },
      "created_at": "2026-08-22T05:38:25Z",
      "edited_at": null,
      "deleted_at": null,
      "parent": {
        "id": 42,
        "body_md": "父评论",
        "author": {"login": "octocat", "name": "The Octocat"},
        "created_at": "2026-08-22T05:30:00Z",
        "deleted_at": null
      }
    }
  ],
  "pagination": {"page": 1, "page_size": 50, "total": 1, "total_pages": 1}
}
```

`translations` 固定按 `zh`、`en`、`jp` 排列。`available: false` 时省略 `body_html`，
`is_machine_translated` 为 `false`；管理页将这些语言显示为虚线禁用按钮。
可用版本的 HTML 已消毒，源语言版本使用实际原文 HTML，其他语言标注机翻。
切换显示不改变 `body_md` 或编辑内容。

管理列表的 `translation_status` 描述缓存和队列状态，与公开接口的展示状态不同：

| 状态 | 语言版本 |
|---|---|
| `untranslated` | 没有与当前 Markdown 和 HTML 都匹配的缓存，全部不可用 |
| `pending` | 已排队，全部不可用 |
| `running` | 正在翻译，全部不可用 |
| `ready` | 返回已完成版本，源语言标识为 `zh`、`en`、`jp` 或 `und` |
| `failed` | 翻译失败，包括等待自动重试期间，全部不可用 |
| `deleted` | 已删除评论，仅可查看原始 Markdown，所有语言版本不可用 |

非 `ready` 状态的 `source_language` 为 `und`。管理读取不创建任务或重置重试次数，
也不等待 AI。关闭自动翻译后站长仍可检查有效缓存；公开接口关闭时仍返回原文。
原文编辑或重渲染后立即隐藏旧缓存，查询使用同一数据库快照保证版本对应当前正文。
完成翻译后使用管理页顶部「刷新」读取最新版本。

#### `PATCH /api/admin/comments/:id`

站长可以编辑任意作者的评论，包括已软删除的评论。请求体：

```json
{"body_md": "修改后的 **Markdown** 正文"}
```

正文去除首尾空白后须为 1–10,000 个 Unicode 字符，使用与普通评论相同的 Markdown
渲染和消毒规则。成功返回 204，同时更新 `body_md`、`body_html` 和 `edited_at`；
作者、创建时间、回复关系及删除状态保持原值。不存在返回 404，非法正文返回 400。
编辑与 `comment.edit` 审计记录在同一事务提交，审计不记录正文，不创建通知邮件。
管理面板每条评论的「编辑」按钮提供 Markdown 编辑、保存和取消，保存失败保留草稿。

#### `DELETE /api/admin/comments/:id`

软删除当前仍为 live 的评论，成功返回 204；不存在返回 404，已删除返回 409。操作和
审计日志在同一事务提交。

#### `POST /api/admin/comments/:id/restore`

恢复软删除评论，成功返回 204；不存在返回 404，当前已是 live 返回 409。恢复时会将
该评论仍为 `pending` 或 `dead` 的历史邮件永久改为 `cancelled`，不会补发。

#### `POST /api/admin/comments/:id/translation/refresh`

站长可从评论管理页对每条未删除评论点击「刷新翻译」，按当前原文重新生成三种语言。
请求示例：

```http
POST /api/admin/comments/42/translation/refresh
Origin: https://comments.example.com
Content-Type: application/json

{}
```

成功返回 202：

```json
{"status":"pending"}
```

刷新会重置该评论的译文缓存、尝试次数和工作租约，旧任务结果不能覆盖本次刷新。
在新译文完成前，公开读取回退原文并返回 `pending`。未启用翻译返回 400 validation，
评论不存在返回 404，已删除评论返回 409。操作记录 `translation.refresh` 审计，
不修改原评论、不发送通知。此接口与其他管理接口一样仅限站长，允许主 `SITE_ORIGIN`
和 `PUBLIC_URL`，不允许额外 `TRUSTED_SITE_ORIGINS`。

#### `POST /api/admin/translation/refresh`

在「维护」页触发全量刷新翻译，站长确认后提交：

```http
POST /api/admin/translation/refresh
Origin: https://comments.example.com
Content-Type: application/json

{}
```

成功返回 202：

```json
{"status":"pending","queued_count":233}
```

`queued_count` 是入队快照中的未删除评论数，可以为 0；202 仅表示入队完成，
不表示三语翻译已经生成。操作包括尚未翻译、已完成、失败和正在执行的评论，
清空其缓存、重试次数和旧任务租约，按当前原文重新生成三语内容。
已删除评论跳过，原文、编辑时间和邮件通知不变。后台继续处理持久化翻译队列，
期间公开读取回退原文，管理页各语言按钮暂不可用。

需要启用 AI 翻译，否则返回 400 validation。沿用站长会话和管理 Origin 规则；
额外 `TRUSTED_SITE_ORIGINS` 不可调用。入队与 `translation.refresh_all` 审计在
同一事务提交，数据库错误或超时会全部回滚。该端点保持 5 秒超时，不等待 AI。
操作不创建 `admin_jobs` 历史，不受导入/重渲染的单任务限制，也不提供任务取消接口。
重复调用会再次重置全部译文并产生新 API 用量；已经发给上游的旧请求无法撤销用量，
但其结果不能覆盖新一轮翻译。

### 用户管理

#### `POST /api/admin/users/query`

```json
{
  "search": "octocat@example.com",
  "state": "live",
  "before_id": 0,
  "limit": 50
}
```

- 完整邮箱不区分大小写精确匹配。
- 正整数精确匹配 GitHub numeric ID。
- 其他文本不区分大小写地部分匹配 login 或邮箱，非空时至少 3 个字符。
- `state` 可为 `live`、`banned` 或空。

```json
{
  "items": [
    {
      "id": 12,
      "github_id": 583231,
      "login": "octocat",
      "name": "The Octocat",
      "avatar_url": "https://avatars.githubusercontent.com/u/583231",
      "email": "octocat@example.com",
      "email_source": "oauth",
      "notify_replies": true,
      "banned_at": null,
      "ban_reason": null,
      "comment_count": 12,
      "last_comment_at": "2026-08-22T05:30:00Z"
    }
  ]
}
```

评论统计包含软删除评论。响应中的邮箱保留原始大小写，不脱敏。
`email_source` 可为 `oauth`、`public_profile`、`commit` 或 `null`。

#### `POST /api/admin/users/:id/ban`

请求体可省略；存在时：

```json
{
  "reason": "spam",
  "delete_comments": true
}
```

`reason` trim 后最多 500 个字符。站长不能封禁自己。`delete_comments` 为 true 时，
同一事务内软删除该用户全部评论。成功返回更新后的用户对象；已经封禁返回 409。

#### `DELETE /api/admin/users/:id/ban`

解除封禁并返回更新后的用户对象。当前未封禁返回 409。该操作不会自动恢复评论。

#### `GET /api/admin/bans`

兼容接口，仅返回封禁用户。可选查询参数 `before_id`；每页固定最多 100 条。

```json
{
  "users": []
}
```

末页会省略 `next_before_id`。

### 邮件队列

#### `POST /api/admin/outbox/query`

```json
{
  "search": "reader@example.com",
  "status": "dead",
  "kind": "reply",
  "created_after": null,
  "created_before": null,
  "before_id": 0,
  "limit": 50
}
```

- 完整邮箱精确匹配；其他文本部分匹配收件邮箱，非空时至少 3 个字符。
- `status`：`pending`、`sent`、`dead`、`cancelled` 或空。
- `kind`：`owner_new_comment`、`reply`、`page_subscription` 或空。
- 时间边界均包含端点。

```json
{
  "items": [
    {
      "id": 31,
      "to_email": "reader@example.com",
      "subject": "有新回复",
      "kind": "reply",
      "comment_id": 43,
      "status": "dead",
      "attempts": 5,
      "next_attempt_at": "2026-08-22T05:40:00Z",
      "created_at": "2026-08-22T05:30:00Z",
      "sent_at": null,
      "error_class": "connection_failed"
    }
  ]
}
```

响应不包含邮件正文、headers 或原始 SMTP 错误。`error_class` 是稳定分类。
非空分类只会是 `timeout`、`authentication_failed`、`connection_failed` 或
`delivery_failed`。

#### `POST /api/admin/outbox/:id/cancel`

仅 `pending` 邮件可取消，成功返回 204；其他状态返回 409。

#### `POST /api/admin/outbox/:id/retry`

仅 `dead` 邮件可重试。成功将其置为 `pending` 并返回 204；其他状态返回 409。

### 维护任务

系统同一时间最多有一个 `queued` 或 `running` 任务；冲突时返回 409。

#### `POST /api/admin/jobs/import`

```json
{
  "repo": "owner/blog",
  "categories": ["Announcements", "Memos"],
  "dry_run": true
}
```

- `repo` 必须是有效的 `owner/repo`。
- `categories` trim、去重并保序；至少 1 项、最多 20 项，每项最多 100 个字符。
- `dry_run: true` 只检查映射，不写业务数据。
- 首次直接创建正式任务前，必须由同一站长在最近 30 分钟内完成参数完全匹配的成功
  预演。重试既有终态任务不重新检查该 30 分钟门禁。
- 服务端未配置 `GITHUB_TOKEN` 时返回 409。

成功返回 201 和任务对象。

#### `POST /api/admin/jobs/rerender`

```json
{
  "batch": 500
}
```

`batch` 范围为 1–10000。任务会在一个数据库事务和 comments 表写锁内重新渲染全部
评论；提交前失败会回滚全部更新。

#### `POST /api/admin/jobs/query`

```json
{
  "before_id": 0,
  "limit": 50,
  "kind": "import_giscus",
  "status": "running"
}
```

`kind` 可为 `import_giscus`、`rerender` 或空。`status` 可为 `queued`、`running`、
`succeeded`、`failed`、`cancelled`、`interrupted` 或空。

#### `GET /api/admin/jobs/:id`

返回单个安全任务视图。查询列表与单个任务使用相同结构：

```json
{
  "id": 9,
  "kind": "import_giscus",
  "status": "succeeded",
  "params": {
    "repo": "owner/blog",
    "categories": ["Announcements"],
    "dry_run": false
  },
  "progress": {},
  "result": {
    "comments_new": 20,
    "comments_existing": 0,
    "users_new": 8,
    "emails_public": 5,
    "emails_commit": 2,
    "emails_none": 1,
    "reactions_new": 14
  },
  "started_at": "2026-08-22T05:31:00Z",
  "finished_at": "2026-08-22T05:32:00Z",
  "created_at": "2026-08-22T05:30:59Z",
  "updated_at": "2026-08-22T05:32:00Z"
}
```

失败任务可能包含固定的 `error_code` 与脱敏 `error_summary`。任务响应不会返回 GitHub
token、邮箱、评论正文或原始远端/数据库错误。

#### `POST /api/admin/jobs/:id/cancel`

返回 202。`queued` 任务直接变为 `cancelled`；`running` 任务记录取消请求，由 runner
协作终止。终态任务返回 409。

#### `POST /api/admin/jobs/:id/retry`

仅 `failed`、`cancelled` 或 `interrupted` 任务可重试，成功创建新任务并返回 201。
响应中的 `retry_of` 指向原任务。导入任务仍要求服务端配置 GitHub token。

### 系统状态与连通检查

#### `GET /api/admin/system`

仅返回公开配置、布尔能力和进程内最近检查结果，不返回数据库 DSN、SMTP 密码或
GitHub token。

```json
{
  "version": "v1.2.3",
  "started_at": "2026-08-22T04:00:00Z",
  "uptime_seconds": 5890,
  "site_origin": "https://blog.example.com",
  "public_url": "https://comments.example.com",
  "configured": {
    "database": true,
    "smtp": true,
    "github_import": true
  },
  "checks": {
    "database": {
      "kind": "database",
      "status": "ok",
      "checked_at": "2026-08-22T05:35:00Z"
    }
  }
}
```

检查结果保存在当前进程内，重启后清空。

#### `POST /api/admin/system/checks/:kind`

`kind` 可为 `database`、`smtp` 或 `github`。每次检查最多运行 3 秒，并写入审计日志。

```json
{
  "kind": "smtp",
  "status": "failed",
  "code": "smtp_check_failed",
  "checked_at": "2026-08-22T05:38:25Z"
}
```

`status` 可为：

- `ok`：检查成功。
- `failed`：已配置但连接或请求失败；`code` 为固定分类，不包含原始错误。
- `unavailable`：未配置或当前没有对应 checker；`code` 为 `not_configured` 或
  `checker_unavailable`。

### AI 翻译配置与模型检测

这些接口与系统页共用站长会话和 Origin 规则。所有 AI 参数通过管理网页保存到数据库，
不增加环境变量；保存后即时生效，无需重启。API 不返回明文 Key，审计和错误不包含
Key 或原始上游响应。Key 使用已有 `SESSION_SECRET` 派生的密钥以 AES-GCM 加密；
轮换 `SESSION_SECRET` 后需在网页重新输入 AI Key。

#### `GET /api/admin/translation/config`

返回安全配置视图（初始 `enabled`、`has_api_key` 为 `false`，字符串为空）：

```json
{
  "enabled": true,
  "base_url": "https://api.example.com/v1",
  "model": "your-model-id",
  "has_api_key": true
}
```

#### `PUT /api/admin/translation/config`

```json
{
  "enabled": true,
  "base_url": "https://api.example.com/v1",
  "model": "your-model-id",
  "api_key": "<在管理网页输入供应商 Key>"
}
```

`enabled` 必须明确传布尔值。启用时需要有效的 Base URL、Key 和 model；Base URL
是 OpenAI 兼容 API 前缀，服务追加 `/chat/completions`。URL 不能含用户凭据、query
或 fragment；model trim 后为 1–200 个字符。填写供应商提供的实际 model ID。
`api_key` 省略时保留当前 Key；网页不回填已保存 Key。只更新 model 或关闭翻译时，
仍传回 `base_url` 和 `model`，例如：

```json
{
  "enabled": false,
  "base_url": "https://api.example.com/v1",
  "model": "your-model-id"
}
```

成功返回 200，结构与 GET 的安全视图相同。无效字段返回 400 validation。
保存配置记录 `translation.configure` 审计，并使旧工作租约失效。保存后新领取的任务使用
新配置；此前已领取的任务可能仍完成远端请求，但旧租约不能提交结果。
现有已完成缓存保留；启用后可逐评论刷新，以改用新 model 生成译文。

#### `POST /api/admin/translation/check`

先保存配置，再发送 `{}`。检测使用已保存的 Base URL、Key 和指定 model，实际执行
一次最小三语 JSON 翻译请求，并验证响应格式；仅模型列表可见或端点可连接不算成功。
检测可能产生供应商 API 用量。AI 调用最长 20 秒，本路由整体超时为 25 秒；其他
API 保持 5 秒超时。

成功检查返回 200：

```json
{
  "kind": "translation",
  "status": "ok",
  "checked_at": "2026-09-09T05:38:25Z"
}
```

检测失败仍返回 200 的检查结果，例如：

```json
{
  "kind": "translation",
  "status": "failed",
  "code": "model_unavailable",
  "checked_at": "2026-09-09T05:38:25Z"
}
```

| `status` | `code` | 含义 |
|---|---|---|
| `ok` | 省略 | 指定 model 完成实际翻译并返回有效 JSON |
| `unavailable` | `not_configured` | 尚未启用翻译配置 |
| `failed` | `authentication_failed` | 上游拒绝凭据或权限 |
| `failed` | `model_unavailable` | 上游报告指定 model 不存在或不可用 |
| `failed` | `rate_limited` | 上游限流 |
| `failed` | `timeout` | 调用超时 |
| `failed` | `invalid_response` | 响应为空、截断或不满足翻译 JSON 格式 |
| `failed` | `upstream_error` | 其他上游或连接错误 |
| `failed` | `invalid_config`、`canceled`、`translation_check_failed` | 配置不可用、请求取消或其他检测失败 |

检测记录 `translation.check` 审计。认证、Origin、JSON 或服务自身错误仍按通用 HTTP
错误约定返回，前端须分别处理 HTTP 错误与 200 响应中的 `status`。

## 调用示例

浏览器登录后，可以使用导出的 Cookie 调试普通 API：

```bash
curl 'https://comments.example.com/api/pages/thread?key=/posts/hello&limit=20' \
  -b cookies.txt
```

修改请求必须发送精确 Origin 和 JSON Content-Type：

```bash
curl -X PUT 'https://comments.example.com/api/reactions' \
  -H 'Origin: https://blog.example.com' \
  -H 'Content-Type: application/json' \
  -b cookies.txt \
  --data '{"target_type":"comment","target_id":42,"emoji":"heart"}'
```

站长 API 使用同一个 `bc_session` Cookie，但该会话必须属于 `OWNER_GITHUB_ID`：

```bash
curl -X POST 'https://comments.example.com/api/admin/users/query' \
  -H 'Origin: https://comments.example.com' \
  -H 'Content-Type: application/json' \
  -b owner-cookies.txt \
  --data '{"search":"reader@example.com","state":"","before_id":0,"limit":50}'
```
