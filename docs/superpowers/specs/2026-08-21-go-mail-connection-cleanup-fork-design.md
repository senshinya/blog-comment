# go-mail v0.8.1 连接清理本地 Fork 设计

## 背景与目标

Plan 2+3 的 SMTP Sender 使用 `github.com/wneessen/go-mail v0.8.1`。该版本在
`DialToSMTPClientWithContext` 已建立 TCP 连接、但后续 `SetDeadline`、SMTP client 初始化、
EHLO、STARTTLS 或 AUTH 失败时，部分错误路径不会关闭底层连接；`DialWithContext` 又只在全部
握手成功后保存 `smtpClient`，调用方无法补做关闭。持续配置错误可能重复泄漏 socket。另一个
资源所有权缺陷位于正常发送后的关闭流程：`smtp.Client.Quit` 收到非 221 响应时不会关闭底层
连接，而 go-mail 的 `CloseWithSMTPClient` 会直接返回该错误，因此调用方也无法回收 socket。

目标是只修复这两个资源所有权缺陷，不改变 go-mail v0.8.1 的公开 API、SMTP 行为、TLS 策略、
认证机制选择或邮件编码。T5 已完成的会话级错误传播和 `IsDelivered` 优先语义保持不变。

## 已评估方案

1. **仓库内最小 fork（采用）**：以 v0.8.1 运行时源码为基线，只补错误路径关闭，并用
   `replace` 固定到本地模块。优点是 465 隐式 TLS、587 STARTTLS 和 AutoDiscover 语义完全沿用
   上游；代价是需要维护一份小型依赖快照。
2. **应用层 tracking dialer**：普通端口可行，但自定义 dialer 会让 v0.8.1 的 465 路径把已建立
   的 TLS 连接当成未加密连接，从而改变 AutoDiscover 选择。拒绝该方案。
3. **只修非 465 或接受泄漏**：不能关闭质量评审的 Important，不采用。

截至 2026-08-21，上游没有 v0.8.1 之后的正式版本，官方 `main` 的相同函数仍保留该错误路径，
因此暂时不能通过升级解决。

## 文件与依赖边界

- 新增 `third_party/go-mail/`，基线严格来自上游 tag `v0.8.1`。
- 只保留构建所需的运行时 Go 源码（根包、`smtp/`、`log/`，以及被这些包直接引用的
  `internal/dkim/`、`internal/ntlm/`、`internal/pkcs7/`）、上游 `go.mod`/`go.sum`，以及
  `LICENSE` 和 `LICENSES/` 中适用的完整许可证文本；不复制测试、示例、文档、CI、assets 或
  testdata。
- 新增 `third_party/go-mail/PATCHES.md`，记录上游版本、两处资源所有权补丁、验证命令和移除条件。
- 根 `go.mod` 保留 `require github.com/wneessen/go-mail v0.8.1` 作为来源版本，并新增：

  ```go
  replace github.com/wneessen/go-mail v0.8.1 => ./third_party/go-mail
  ```

- 最终容器镜像携带 fork 的 `LICENSE` 和 `LICENSES/`，使运行制品保留依赖许可证文本。
- 不修改模块路径，不改项目内 `notify` 的公开接口。

## 两处资源所有权补丁

只修改 fork 内的 `client.go`。第一处是 `DialToSMTPClientWithContext` 在成功取得 `net.Conn` 后立即建立
“失败即关闭”的所有权保护；只有函数成功返回已配置的 `smtp.Client` 时才转移所有权并取消该
保护。

概念形式如下：

```go
connection, err := dialContextFunc(...)
if err != nil {
    return nil, err
}
owned := true
defer func() {
    if owned {
        _ = connection.Close()
    }
}()

// 原有 SetDeadline / smtp.NewClient / Hello / TLS / Auth 流程保持逐字语义。

owned = false
return client, nil
```

该补丁不吞掉原错误；关闭错误不覆盖握手错误。即使某个下游初始化步骤已关闭连接，重复关闭也应
保持幂等。成功路径仍由 go-mail `Client.Close` 管理连接。

第二处是 `CloseWithSMTPClient`：正常 `QUIT` 成功时完全沿用上游路径；若 `QUIT` 返回错误，则
调用 `smtp.Client.Close` 强制关闭底层连接。若强制关闭也失败，使用 `errors.Join` 同时保留
`QUIT` 与关闭错误，避免为了修复资源泄漏而丢失诊断信息。该路径不改变邮件已送达的判定。

## 测试与验收

在 `internal/notify/smtp_test.go` 增加两项应用层回归测试：假 SMTP 完成 TCP greeting/EHLO 后提供
会触发 AUTH 失败的能力；`SMTPSender.Send` 返回连接错误后，服务端必须在短超时内读到 EOF，
而不是超时。另一项在邮件 DATA 已成功后让 `QUIT` 返回非 221；发送结果仍须保持成功，服务端
同时必须读到 EOF。两项测试都必须先在对应未补丁 fork 上观察 RED，再补最小修复观察 GREEN。

同时重新运行：

- T5 全部 SMTP/MemorySender 测试（含 race）；
- `go vet ./...`；
- `golangci-lint run ./...`；
- `go test -race -count=1 -p 1 ./...`；
- `git diff --check`；
- `go mod tidy -diff`，确保根模块元数据一致。

两阶段评审仍然适用：先检查 fork 内容、许可证、补丁范围与规格符合性，再检查资源所有权、TLS/Auth
语义和维护成本。T5 只有在两道评审均无 Critical/Important 后完成；此前不派发 T6。

## 维护与移除

`PATCHES.md` 必须注明：一旦上游正式版本同时修复全部 post-connect 错误路径与失败 `QUIT` 的
连接关闭，删除本地 `replace` 和 `third_party/go-mail/`，升级到该版本，并保留两项应用层 EOF
回归测试验证行为。除这两处资源所有权补丁外，不在 fork 中积累项目定制。
