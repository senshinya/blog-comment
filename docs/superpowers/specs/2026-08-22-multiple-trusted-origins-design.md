# 多可信站点 Origin 设计

日期：2026-08-22

## 目标

在保留现有生产博客 `SITE_ORIGIN` 的同时，允许显式配置的额外浏览器 Origin（首个场景为 `http://localhost:3000`）调用线上普通评论 API、reaction API、GitHub 评论登录和退出。额外 Origin 不得获得站长控制面板 API 的浏览器访问能力。

## 配置

- `SITE_ORIGIN` 继续表示主博客的 canonical origin，保持必填和现有语义。
- 新增可选 `TRUSTED_SITE_ORIGINS`，使用逗号分隔多个额外 Origin。每项 trim 后必须是精确的 `http(s)://host[:port]`，不得包含 userinfo、path、query、fragment 或通配符；空项忽略，结果去重，且自动排除与 `SITE_ORIGIN` 重复的项。
- 新增 `COOKIE_SAME_SITE`，可选 `lax`、`strict`、`none`，默认 `lax`。配置为 `none` 时必须同时满足 `COOKIE_SECURE=true`，否则服务启动失败。
- 线上后端供 localhost 使用时推荐：

  ```env
  TRUSTED_SITE_ORIGINS=http://localhost:3000
  COOKIE_SAME_SITE=none
  COOKIE_SECURE=true
  ```

配置不会提供通配 Origin，也不会根据请求动态信任未知 localhost 端口。

## HTTP 与认证行为

### 普通 API

普通 `/api/*` 接受 `SITE_ORIGIN` 和 `TRUSTED_SITE_ORIGINS` 中的 Origin。CORS 中间件按请求的精确 Origin 回写 `Access-Control-Allow-Origin`，继续返回 `Access-Control-Allow-Credentials: true` 和 `Vary: Origin`。预检只对可信 Origin返回允许方法、`Content-Type` 和 24 小时缓存；不可信预检仍不返回任何允许头。

普通写请求继续要求 JSON，并用同一可信集合做精确 Origin 校验。localhost 前端必须使用 `credentials: "include"`。

### GitHub 评论登录与退出

评论登录的 `return_to` 可位于主 `SITE_ORIGIN` 或任一额外可信 Origin。校验通过解析 URL 并比较精确 scheme/host；允许站内 path、query 和 fragment，拒绝 userinfo、协议相对 URL、相似前缀域名和未知端口。非法值仍回落到 `SITE_ORIGIN/`。

OAuth callback 继续固定为 `${PUBLIC_URL}/auth/github/callback`。OAuth state cookie 保持 `SameSite=Lax`，以支持从 GitHub 顶层导航回 callback；登录成功后的 session cookie 使用 `COOKIE_SAME_SITE`。`/auth/logout` 接受 `PUBLIC_URL`、主站和额外可信 Origin。

### 管理接口隔离

额外可信 Origin 只用于普通站点能力，不能用于 `/api/admin/*`。管理 API 保持 `PUBLIC_URL` 与主 `SITE_ORIGIN` 两个既有 Origin：

- 非安全方法继续通过精确 Origin 校验。
- 对带 `Origin` 的安全方法也校验；来自额外 Origin 的跨站 GET/HEAD 会被拒绝。
- 无 `Origin` 的同源请求仍可工作，站长 session 和 owner 检查保持不变。

这项额外保护是必要的：启用 `SameSite=None` 后 localhost 会携带 owner session；仅放宽全局 CORS 而不收紧管理 GET 会让 localhost 读取管理数据。

同理，额外 Origin 进入普通 API 时必须把请求级 `Viewer.IsOwner` 降级为 `false`，但不修改服务端 session。否则站长 session 仍可通过普通 `DELETE /api/comments/:id` 的 owner 分支删除任意评论。主 `SITE_ORIGIN` 上的站长能力保持不变。

## 代码边界

- `internal/config`：解析、规范化和验证额外 Origin 与 SameSite 配置。
- `internal/httpapi`：多 Origin CORS、普通 API Origin 集合、管理 API 浏览器 Origin 隔离。
- `internal/auth`：session cookie SameSite 配置、评论 OAuth 的多 Origin `return_to`、logout Origin 集合。
- `cmd/blog-comment`：把新配置注入 Sessions、GitHub 和 Router。
- `README.md`、`docs/api.md`、Docker 示例：记录配置、浏览器调用方式和管理端隔离边界。

不修改数据库 schema，不允许额外 Origin 访问管理 API，不引入通配 CORS，也不把 session cookie 改成非 HttpOnly。

## 错误处理

- 任一无效额外 Origin 都使配置加载失败，错误只指出配置项和非法值，不包含密钥。
- `COOKIE_SAME_SITE=none` 且未启用 Secure cookie 时使配置加载失败。
- 未知 `COOKIE_SAME_SITE` 值使配置加载失败。
- 不可信普通写请求和不可信管理浏览器请求返回现有固定 403 错误结构。

## 测试

按 TDD 覆盖：

1. 配置列表 trim、去重、主站排除、非法 URL/通配符/userinfo/path/空列表以及 SameSite 安全组合。
2. 主站与 localhost 的 CORS GET/OPTIONS、credentials 头、`Vary`，以及未知 Origin 不获允许头。
3. localhost 普通评论/reaction 写请求成功，未知 Origin 403。
4. localhost 对所有管理方法（包括 GET）均被拒绝；`PUBLIC_URL`、主站和无 Origin 的现有管理请求保持兼容。
5. OAuth `return_to` 接受主站和 localhost 路径，拒绝相似域名、未知端口、userinfo 和协议相对地址。
6. session cookie 在 `none` 配置下精确为 `SameSite=None; Secure; HttpOnly`，默认仍为 Lax；state cookie仍为 Lax。
7. localhost logout 成功，未知 Origin 403。
8. 全仓 race、vet、lint、tidy、格式与 diff 门禁。

## 上线说明

新增配置不改变旧部署：未设置 `TRUSTED_SITE_ORIGINS` 和 `COOKIE_SAME_SITE` 时，行为与当前版本一致。允许 localhost 等于明确授权本机页面使用线上普通用户登录态；开发者应只在可信机器上运行 localhost 前端，并避免安装或运行来源不明的前端代码。
