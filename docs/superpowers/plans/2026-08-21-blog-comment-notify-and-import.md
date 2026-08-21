# blog-comment 邮件通知 + giscus 导入实施计划（Plan 2+3 合并）

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 在 Plan 1 的核心服务之上补齐邮件通知（outbox + worker + SMTP + 退订）与历史数据导入（`import-giscus` 子命令）以及 `rerender` 子命令，使服务可以正式替换 giscus。

**Architecture:** `internal/notify` 实现 `comment.Notifier`：在创建评论的事务内计算收件人、渲染模板、写 `email_outbox`，事务提交后唤醒进程内 worker；worker 以 `FOR UPDATE SKIP LOCKED` 取批、经 `Sender` 接口（生产 go-mail SMTP，测试内存实现）发出，按退避表重试。`internal/importer` 用 `net/http` 直接调 GitHub GraphQL，把 Discussions 映射为 pages / comments / reactions / users，幂等写入，不经过 notify。两个新子命令挂在 `cmd/blog-comment`。

**Tech Stack:** Go 1.25（go.mod `go 1.25.7`）、gin、pgx/v5、goose/v3、goldmark、`github.com/wneessen/go-mail` v0.8、`text/template` + `html/template`、testify、PostgreSQL ≥ 14

**Spec:** `docs/superpowers/specs/2026-08-20-blog-comment-backend-design.md`（§2.1 子命令、§2.5 配置、§3.1/§3.6 表、§7.8 退订、§8 邮件、§9 导入器、§10–13）

## Global Constraints

- Module `github.com/senshinya/blog-comment`；全部 SQL 参数化；时间列 `timestamptz`。提交信息 Conventional Commits 前缀 + 中文描述。每个任务：先写失败测试 → 跑确认失败 → 最小实现 → 跑通过 → 提交。
- 提交前：`gofmt -l .` 为空、`go vet ./...`、`golangci-lint run ./...` 0 issues、`go test -race -p 1 ./...` 全绿（`export TEST_DATABASE_URL="postgres://$USER@localhost:5432/blog_comment_test?sslmode=disable"`，本机 PostgreSQL 17 已在跑）。**必须 `-p 1`**：各包共用测试库并各自 TRUNCATE。
- 邮件：唯一触发点是评论创建成功；一条评论最多两封（`owner_new_comment`、`reply`）；唯一约束 `(comment_id, kind, to_email)`；主题与正文在入队事务内渲染；只通知直接父评论作者。
- 收件人规则（§8.1）：`owner_new_comment` → `OWNER_EMAIL` 已配置且评论者不是博主；`reply` → `parent_id` 非空、父作者 ≠ 评论者、父作者有邮箱、`notify_replies = true`、未封禁；父作者是博主且 `OWNER_EMAIL` 已配置时跳过；`OWNER_EMAIL` 未配置时博主按普通用户处理。
- worker（§8.3）：唤醒或 5 秒轮询；每轮事务内 `SELECT … WHERE status='pending' AND next_attempt_at <= now() ORDER BY id LIMIT 10 FOR UPDATE SKIP LOCKED`；发送前重查评论，已删除 → `cancelled`；一批一条 SMTP 连接；成功 → `sent` + `sent_at`；失败 → `attempts+1`、`last_error`，退避 1m → 5m → 30m → 2h → 12h；**第 5 次失败后 → `dead`**（因此 12h 档在默认上限下不会用到，保留表项）。失败 warn，dead error，每轮数量 debug。
- 主题（§8.4）精确为：博主通知 `[博客评论] {昵称} 评论了《{title}》`，回复时 `[博客评论] {昵称} 回复了 {父作者昵称} 在《{title}》下的评论`；回复通知 `{昵称} 回复了你在《{title}》的评论`。`title` 为空用 `key`。昵称 = `name` 非空取 `name`，否则 `login`。正文 zh-CN，text + HTML 双版本，HTML 只用内联样式、无图片、不含任何写操作链接。引用父评论 `body_md` 前 200 字。链接 `{SITE_ORIGIN}{key}#comment-{id}`。博主通知 `Reply-To` = 评论者邮箱（有则设）。回复通知头部 `List-Unsubscribe: <{PUBLIC_URL}/unsubscribe?token=…>`、`List-Unsubscribe-Post: List-Unsubscribe=One-Click`。
- 退订 token（§8.5）：`base64url(user_id + "." + HMAC-SHA256(K, "unsub:" + user_id))`，`K = HMAC-SHA256(SESSION_SECRET, "unsubscribe")`；不过期；常量时间比较；效果仅 `notify_replies = false`。`/unsubscribe` GET/POST 均可、不做 Origin 校验、HTML 带 `Content-Security-Policy: default-src 'self'`。
- SMTP：`github.com/wneessen/go-mail`；465 隐式 TLS，587 STARTTLS（强制），其他端口（如 mailpit 1025）机会式 TLS；`SMTP_USERNAME` 非空才做 AUTH（自动协商）。
- **对 spec §3.6 的补充**：`email_outbox` 增加 `headers jsonb NOT NULL DEFAULT '{}'` 列（migration `00002`），存 `Reply-To` / `List-Unsubscribe` 等头，避免 worker 再反查。
- 导入器（§9）：只用 `net/http` 调 GraphQL，每层 100 条一页、处理全部 cursor；分类 `Memos` 的标题 `memo/<id>` → `/memos/<id>`，其他分类标题须以 `/` 开头并按 §3.7 规范化；不符合的跳过并打印；`page.title` 从 `SITE_ORIGIN + key` 抓 `og:title`，失败留空；comment → depth 0，reply → depth 1；`body_html` 用本服务渲染管线重算；`createdAt → created_at`、`lastEditedAt → edited_at`、`id → github_node_id`；作者为 null / 非 User → ghost（`github_id = 10137`，`login = ghost`，`avatar_url = https://avatars.githubusercontent.com/u/10137`）；reaction 枚举 `THUMBS_UP → +1`、`THUMBS_DOWN → -1`、`LAUGH → laugh`、`HOORAY → hooray`、`CONFUSED → confused`、`HEART → heart`、`ROCKET → rocket`、`EYES → eyes`；邮箱解析三级（公开邮箱 → `public_profile`；否则最近 10 个自有非 fork 仓库默认分支各 30 条该作者 commit 的 `author.email`，过滤空与 `@users.noreply.github.com`，取众数 → `commit`；否则 NULL），每用户一次、运行内缓存，已是 `oauth` 来源的不覆盖；幂等：users 按 `github_id` upsert 不降级邮箱、pages 按 `key` upsert、comments 按 `github_node_id` `ON CONFLICT DO NOTHING`、reactions 按主键 `ON CONFLICT DO NOTHING`；导入不经过 notify、不产生 outbox；`--dry-run` 只打印映射与汇总、不连库。
- `rerender`：分批（默认 500 条）按 id 升序重渲染全部评论的 `body_html`（含已删除），不改 `edited_at`，只需 `DATABASE_URL`。
- 邮箱只在 `GET /api/me` 返回本人的；任何新接口/日志不得输出邮箱（日志里只打 outbox id、kind、user_id）。密钥不进日志。
- 保留 Plan 1 的 `sessionJanitor`（spec §8.3 说 worker「顺带」清理 sessions；本计划不把它并入 worker，功能等价）。
- 本机无 Docker：mailpit 不能本地跑；SMTP 发送器用测试内的最小 SMTP 假服务器验证；compose 里的 mailpit 配置仅供有 Docker 的环境。

---

## 文件结构

| 路径 | 职责 |
|---|---|
| `migrations/00002_outbox_headers.sql` | `email_outbox.headers jsonb` |
| `internal/store/outbox.go` | outbox SQL：入队、取批（SKIP LOCKED）、标记 sent / failed / cancelled |
| `internal/store/users.go`（改） | `UpsertUserFromImport` |
| `internal/store/comments.go`（改） | `InsertCommentParams.EditedAt`、`InsertCommentIfAbsent`、`GetCommentByNodeID`、`ListCommentsAfter`、`UpdateCommentHTML` |
| `internal/store/reactions.go`（改） | `InsertReactionIfAbsent` |
| `internal/notify/unsubscribe.go` | 退订 token 签发/校验 |
| `internal/notify/recipients.go` | 收件人规则（纯函数） |
| `internal/notify/template.go` + `templates/*.txt|html` | 主题与正文渲染 |
| `internal/notify/notifier.go` | `comment.Notifier` 实现：事务内入队 + `Wake` |
| `internal/notify/sender.go` | `Message`、`Sender` 接口、`MemorySender` |
| `internal/notify/smtp.go` | go-mail 实现 |
| `internal/notify/worker.go` | outbox worker |
| `internal/comment/service.go`（改） | `Waker` 接口；`Create` 提交后唤醒 |
| `internal/httpapi/handlers_unsubscribe.go` + `server.go`（改） | `/unsubscribe` |
| `internal/importer/graphql.go` | GraphQL 客户端 |
| `internal/importer/mapping.go` | 标题 → key、reaction 枚举 |
| `internal/importer/emails.go` | 邮箱三级解析 |
| `internal/importer/ogtitle.go` | 抓 `og:title` |
| `internal/importer/importer.go` | `Run`、`Summary` |
| `cmd/blog-comment/import_giscus.go`、`rerender.go`、`main.go`（改）、`serve.go`（改） | 子命令与装配 |
| `docker-compose.yml`（改）、`README.md`（改） | mailpit 认证、文档 |

---

### Task 1: migration 00002 与 outbox store

**Files:**
- Create: `migrations/00002_outbox_headers.sql`, `internal/store/outbox.go`
- Test: `internal/store/outbox_test.go`

**Interfaces:**
- Consumes: `Store.db`、`Store.Tx`、`storetest.Open`、`helpers_test.go` 的 `mkUser` / `mkPage`。
- Produces:
  ```go
  type OutboxEmail struct { ID int64; ToEmail, Subject, BodyText, BodyHTML, Kind string; CommentID *int64; Status string; Attempts int; NextAttemptAt time.Time; LastError *string; Headers map[string]string; CreatedAt time.Time; SentAt *time.Time }
  type EnqueueEmailParams struct { ToEmail, Subject, BodyText, BodyHTML, Kind string; CommentID *int64; Headers map[string]string; NextAttemptAt time.Time }
  func (s *Store) EnqueueEmail(ctx, p EnqueueEmailParams) (bool, error)                    // 重复 → false, nil
  func (s *Store) ClaimPendingEmails(ctx, now time.Time, limit int) ([]OutboxEmail, error) // 必须在 Tx 内调用
  func (s *Store) MarkEmailSent(ctx, id int64, sentAt time.Time) error
  func (s *Store) MarkEmailFailed(ctx, id int64, lastErr string, nextAttemptAt time.Time, dead bool) error
  func (s *Store) MarkEmailCancelled(ctx, id int64) error
  func (s *Store) GetOutboxEmail(ctx, id int64) (*OutboxEmail, error)
  func (s *Store) ListOutboxByComment(ctx, commentID int64) ([]OutboxEmail, error)        // 按 id 升序
  ```

- [ ] **Step 1: migration**

`migrations/00002_outbox_headers.sql`：

```sql
-- +goose Up
ALTER TABLE email_outbox ADD COLUMN headers jsonb NOT NULL DEFAULT '{}'::jsonb;

-- +goose Down
ALTER TABLE email_outbox DROP COLUMN headers;
```

- [ ] **Step 2: 失败测试**

`internal/store/outbox_test.go`：

```go
package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func enqueue(t *testing.T, s *store.Store, commentID *int64, kind, to string, at time.Time) bool {
	t.Helper()
	ok, err := s.EnqueueEmail(context.Background(), store.EnqueueEmailParams{
		ToEmail: to, Subject: "主题", BodyText: "文本", BodyHTML: "<p>html</p>", Kind: kind, CommentID: commentID,
		Headers: map[string]string{"Reply-To": "a@b.com"}, NextAttemptAt: at,
	})
	require.NoError(t, err)
	return ok
}

func TestOutbox_EnqueueDedupAndGet(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 1)
	pg := mkPage(t, s, "/p")
	c, err := s.InsertComment(ctx, store.InsertCommentParams{PageID: pg.ID, UserID: u.ID, BodyMD: "x", BodyHTML: "x"})
	require.NoError(t, err)
	now := time.Now().Truncate(time.Microsecond)

	assert.True(t, enqueue(t, s, &c.ID, "owner_new_comment", "o@x.com", now))
	assert.False(t, enqueue(t, s, &c.ID, "owner_new_comment", "o@x.com", now), "同 (comment_id, kind, to) 不重复入队")
	assert.True(t, enqueue(t, s, &c.ID, "reply", "o@x.com", now), "kind 不同可以")

	list, err := s.ListOutboxByComment(ctx, c.ID)
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, "owner_new_comment", list[0].Kind)
	assert.Equal(t, "pending", list[0].Status)
	assert.Equal(t, map[string]string{"Reply-To": "a@b.com"}, list[0].Headers)
	assert.Equal(t, 0, list[0].Attempts)

	got, err := s.GetOutboxEmail(ctx, list[0].ID)
	require.NoError(t, err)
	assert.Equal(t, "主题", got.Subject)
	_, err = s.GetOutboxEmail(ctx, 9999)
	assert.ErrorIs(t, err, apperr.ErrNotFound)
}

func TestOutbox_ClaimAndMark(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Microsecond)
	enqueue(t, s, nil, "reply", "a@x.com", now.Add(-time.Minute)) // 到期
	enqueue(t, s, nil, "reply", "b@x.com", now.Add(-time.Second)) // 到期
	enqueue(t, s, nil, "reply", "c@x.com", now.Add(time.Hour))    // 未到期

	var claimed []store.OutboxEmail
	err := s.Tx(ctx, func(tx *store.Store) error {
		var err error
		claimed, err = tx.ClaimPendingEmails(ctx, now, 10)
		return err
	})
	require.NoError(t, err)
	require.Len(t, claimed, 2)
	assert.Equal(t, "a@x.com", claimed[0].ToEmail)
	assert.Equal(t, "b@x.com", claimed[1].ToEmail)

	// limit 生效
	err = s.Tx(ctx, func(tx *store.Store) error {
		got, err := tx.ClaimPendingEmails(ctx, now, 1)
		require.Len(t, got, 1)
		return err
	})
	require.NoError(t, err)

	require.NoError(t, s.MarkEmailSent(ctx, claimed[0].ID, now))
	require.NoError(t, s.MarkEmailFailed(ctx, claimed[1].ID, "boom", now.Add(time.Minute), false))

	a, _ := s.GetOutboxEmail(ctx, claimed[0].ID)
	assert.Equal(t, "sent", a.Status)
	require.NotNil(t, a.SentAt)
	assert.WithinDuration(t, now, *a.SentAt, time.Second)

	b, _ := s.GetOutboxEmail(ctx, claimed[1].ID)
	assert.Equal(t, "pending", b.Status)
	assert.Equal(t, 1, b.Attempts)
	require.NotNil(t, b.LastError)
	assert.Equal(t, "boom", *b.LastError)
	assert.WithinDuration(t, now.Add(time.Minute), b.NextAttemptAt, time.Second)

	require.NoError(t, s.MarkEmailFailed(ctx, claimed[1].ID, "boom2", now.Add(time.Hour), true))
	b, _ = s.GetOutboxEmail(ctx, claimed[1].ID)
	assert.Equal(t, "dead", b.Status)
	assert.Equal(t, 2, b.Attempts)

	// sent / dead 的不会再被取到
	err = s.Tx(ctx, func(tx *store.Store) error {
		got, err := tx.ClaimPendingEmails(ctx, now.Add(2*time.Hour), 10)
		require.Len(t, got, 1)
		assert.Equal(t, "c@x.com", got[0].ToEmail)
		require.NoError(t, tx.MarkEmailCancelled(ctx, got[0].ID))
		return err
	})
	require.NoError(t, err)
	c, _ := s.GetOutboxEmail(ctx, claimed[1].ID+1)
	assert.Equal(t, "cancelled", c.Status)

	assert.ErrorIs(t, s.MarkEmailSent(ctx, 9999, now), apperr.ErrNotFound)
}
```

- [ ] **Step 3: 跑测试确认失败**

Run: `go test ./internal/store/ -run TestOutbox`
Expected: 编译错误 `s.EnqueueEmail undefined`

- [ ] **Step 4: 实现**

`internal/store/outbox.go`：

```go
package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/senshinya/blog-comment/internal/apperr"
)

// OutboxEmail 是 email_outbox 的一行。
type OutboxEmail struct {
	ID            int64
	ToEmail       string
	Subject       string
	BodyText      string
	BodyHTML      string
	Kind          string
	CommentID     *int64
	Status        string
	Attempts      int
	NextAttemptAt time.Time
	LastError     *string
	Headers       map[string]string
	CreatedAt     time.Time
	SentAt        *time.Time
}

var outboxColumns = []string{
	"id", "to_email", "subject", "body_text", "body_html", "kind", "comment_id", "status",
	"attempts", "next_attempt_at", "last_error", "headers", "created_at", "sent_at",
}

func outboxCols(alias string) string { return prefixCols(alias, outboxColumns) }

func (e *OutboxEmail) scanDests() []any {
	return []any{
		&e.ID, &e.ToEmail, &e.Subject, &e.BodyText, &e.BodyHTML, &e.Kind, &e.CommentID, &e.Status,
		&e.Attempts, &e.NextAttemptAt, &e.LastError, &e.Headers, &e.CreatedAt, &e.SentAt,
	}
}

type EnqueueEmailParams struct {
	ToEmail       string
	Subject       string
	BodyText      string
	BodyHTML      string
	Kind          string
	CommentID     *int64
	Headers       map[string]string
	NextAttemptAt time.Time
}

// EnqueueEmail 写入一封待发邮件；命中唯一约束 (comment_id, kind, to_email) 时返回 false。
func (s *Store) EnqueueEmail(ctx context.Context, p EnqueueEmailParams) (bool, error) {
	if p.Headers == nil {
		p.Headers = map[string]string{}
	}
	tag, err := s.db.Exec(ctx, `
		INSERT INTO email_outbox (to_email, subject, body_text, body_html, kind, comment_id, headers, next_attempt_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (comment_id, kind, to_email) DO NOTHING`,
		p.ToEmail, p.Subject, p.BodyText, p.BodyHTML, p.Kind, p.CommentID, p.Headers, p.NextAttemptAt)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// ClaimPendingEmails 取一批到期的待发邮件并加行锁（FOR UPDATE SKIP LOCKED）。
// 必须在 Tx 内调用，锁随事务结束释放。
func (s *Store) ClaimPendingEmails(ctx context.Context, now time.Time, limit int) ([]OutboxEmail, error) {
	rows, err := s.db.Query(ctx, `
		SELECT `+outboxCols("e")+`
		FROM email_outbox e
		WHERE e.status = 'pending' AND e.next_attempt_at <= $1
		ORDER BY e.id
		LIMIT $2
		FOR UPDATE SKIP LOCKED`, now, limit)
	if err != nil {
		return nil, err
	}
	return scanOutbox(rows)
}

func scanOutbox(rows pgx.Rows) ([]OutboxEmail, error) {
	defer rows.Close()
	var out []OutboxEmail
	for rows.Next() {
		var e OutboxEmail
		if err := rows.Scan(e.scanDests()...); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) MarkEmailSent(ctx context.Context, id int64, sentAt time.Time) error {
	return s.markOutbox(ctx, `UPDATE email_outbox SET status = 'sent', sent_at = $2 WHERE id = $1`, id, sentAt)
}

// MarkEmailFailed 记一次失败；dead 为 true 时状态置 dead，否则保持 pending 等待 nextAttemptAt。
func (s *Store) MarkEmailFailed(ctx context.Context, id int64, lastErr string, nextAttemptAt time.Time, dead bool) error {
	return s.markOutbox(ctx, `
		UPDATE email_outbox
		SET attempts = attempts + 1, last_error = $2, next_attempt_at = $3,
		    status = CASE WHEN $4 THEN 'dead' ELSE status END
		WHERE id = $1`, id, lastErr, nextAttemptAt, dead)
}

func (s *Store) MarkEmailCancelled(ctx context.Context, id int64) error {
	return s.markOutbox(ctx, `UPDATE email_outbox SET status = 'cancelled' WHERE id = $1`, id)
}

func (s *Store) markOutbox(ctx context.Context, sql string, args ...any) error {
	tag, err := s.db.Exec(ctx, sql, args...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return apperr.ErrNotFound
	}
	return nil
}

func (s *Store) GetOutboxEmail(ctx context.Context, id int64) (*OutboxEmail, error) {
	var e OutboxEmail
	err := s.db.QueryRow(ctx, `SELECT `+outboxCols("e")+` FROM email_outbox e WHERE e.id = $1`, id).Scan(e.scanDests()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &e, nil
}

func (s *Store) ListOutboxByComment(ctx context.Context, commentID int64) ([]OutboxEmail, error) {
	rows, err := s.db.Query(ctx, `SELECT `+outboxCols("e")+` FROM email_outbox e WHERE e.comment_id = $1 ORDER BY e.id`, commentID)
	if err != nil {
		return nil, err
	}
	return scanOutbox(rows)
}
```

说明：pgx v5 对 `jsonb` 列可以直接用 `map[string]string` 作参数与扫描目标（内部走 `encoding/json`）。

- [ ] **Step 5: 跑测试确认通过**

Run: `go test ./internal/store/ -run TestOutbox -v`
Expected: PASS（`storetest.Open` 首次会跑 00002 migration；`migrate_test.go` 的幂等测试仍应通过）

- [ ] **Step 6: 全量检查并提交**

```bash
gofmt -l . && go vet ./... && golangci-lint run ./... && go test -race -p 1 ./...
git add migrations/00002_outbox_headers.sql internal/store/outbox.go internal/store/outbox_test.go
git commit -m "feat(store): email_outbox 读写与 headers 列"
```

---

### Task 2: 退订 token 与收件人规则（纯逻辑）

**Files:**
- Create: `internal/notify/unsubscribe.go`, `internal/notify/recipients.go`
- Test: `internal/notify/unsubscribe_test.go`, `internal/notify/recipients_test.go`

**Interfaces:**
- Consumes: `store.User`（`ID`、`GitHubID`、`Email`、`NotifyReplies`、`Banned()`）。
- Produces:
  ```go
  const KindOwnerNewComment = "owner_new_comment"; const KindReply = "reply"
  var ErrBadToken = errors.New("无效的退订 token")
  func UnsubscribeToken(secret []byte, userID int64) string
  func ParseUnsubscribeToken(secret []byte, token string) (int64, error)
  type Recipient struct { Kind string; Email string; User *store.User } // User 为 nil 表示博主邮箱
  type Policy struct { OwnerEmail string; OwnerGitHubID int64 }
  func (p Policy) Recipients(author, parentAuthor *store.User) []Recipient // parentAuthor 为 nil 表示顶层评论
  ```

- [ ] **Step 1: 失败测试**

`internal/notify/unsubscribe_test.go`：

```go
package notify_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/notify"
)

var secret = []byte(strings.Repeat("k", 32))

func TestUnsubscribeToken_RoundTrip(t *testing.T) {
	tok := notify.UnsubscribeToken(secret, 42)
	assert.NotContains(t, tok, "=")
	assert.NotContains(t, tok, "+")
	assert.NotContains(t, tok, "/")
	id, err := notify.ParseUnsubscribeToken(secret, tok)
	require.NoError(t, err)
	assert.Equal(t, int64(42), id)
	assert.Equal(t, tok, notify.UnsubscribeToken(secret, 42), "确定性")
}

func TestUnsubscribeToken_Invalid(t *testing.T) {
	tok := notify.UnsubscribeToken(secret, 42)
	for name, bad := range map[string]string{
		"空":        "",
		"乱码":       "@@@",
		"无分隔":      "NDI",
		"密钥不同":     notify.UnsubscribeToken([]byte(strings.Repeat("z", 32)), 42),
		"篡改 id":    strings.Replace(tok, tok[:1], "X", 1),
		"id 非正整数": notify.UnsubscribeToken(secret, 0),
	} {
		_, err := notify.ParseUnsubscribeToken(secret, bad)
		assert.ErrorIs(t, err, notify.ErrBadToken, name)
	}
}
```

`internal/notify/recipients_test.go`：

```go
package notify_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/senshinya/blog-comment/internal/notify"
	"github.com/senshinya/blog-comment/internal/store"
)

func ptr[T any](v T) *T { return &v }

func user(id, gh int64, email *string) *store.User {
	return &store.User{ID: id, GitHubID: gh, Login: "u", Email: email, NotifyReplies: true}
}

func kinds(rs []notify.Recipient) []string {
	out := []string{}
	for _, r := range rs {
		out = append(out, r.Kind+":"+r.Email)
	}
	return out
}

func TestRecipients(t *testing.T) {
	const ownerGH = 1000
	owner := user(1, ownerGH, ptr("owner-acct@x.com"))
	alice := user(2, 2, ptr("alice@x.com"))
	bob := user(3, 3, ptr("bob@x.com"))
	noEmail := user(4, 4, nil)
	optedOut := user(5, 5, ptr("out@x.com"))
	optedOut.NotifyReplies = false
	banned := user(6, 6, ptr("banned@x.com"))
	banned.BannedAt = ptr(owner.CreatedAt)

	withOwner := notify.Policy{OwnerEmail: "owner@x.com", OwnerGitHubID: ownerGH}
	noOwner := notify.Policy{OwnerGitHubID: ownerGH}

	cases := []struct {
		name   string
		p      notify.Policy
		author *store.User
		parent *store.User
		want   []string
	}{
		{"顶层评论 → 只通知博主", withOwner, alice, nil, []string{"owner_new_comment:owner@x.com"}},
		{"博主自己评论 → 不通知博主", withOwner, owner, nil, []string{}},
		{"回复别人 → 博主 + 父作者", withOwner, bob, alice, []string{"owner_new_comment:owner@x.com", "reply:alice@x.com"}},
		{"回复自己 → 只通知博主", withOwner, alice, alice, []string{"owner_new_comment:owner@x.com"}},
		{"回复博主且 OWNER_EMAIL 已配 → 只一封博主信", withOwner, alice, owner, []string{"owner_new_comment:owner@x.com"}},
		{"回复博主但 OWNER_EMAIL 未配 → 博主按普通用户收 reply", noOwner, alice, owner, []string{"reply:owner-acct@x.com"}},
		{"OWNER_EMAIL 未配 → 顶层评论无人收", noOwner, alice, nil, []string{}},
		{"父作者无邮箱 → 跳过", withOwner, bob, noEmail, []string{"owner_new_comment:owner@x.com"}},
		{"父作者退订 → 跳过", withOwner, bob, optedOut, []string{"owner_new_comment:owner@x.com"}},
		{"父作者被封禁 → 跳过", withOwner, bob, banned, []string{"owner_new_comment:owner@x.com"}},
		{"博主回复别人 → 只有 reply", withOwner, owner, alice, []string{"reply:alice@x.com"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.p.Recipients(tc.author, tc.parent)
			assert.Equal(t, tc.want, kinds(got))
			for _, r := range got {
				if r.Kind == notify.KindReply {
					assert.NotNil(t, r.User, "reply 必须带收件用户")
				} else {
					assert.Nil(t, r.User)
				}
			}
		})
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/notify/`
Expected: 编译错误（包不存在 / `undefined: notify.UnsubscribeToken`）

- [ ] **Step 3: 实现**

`internal/notify/unsubscribe.go`：

```go
// Package notify 负责评论创建后的邮件通知：收件人计算、模板渲染、outbox 入队与发送 worker。
package notify

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strconv"
)

var ErrBadToken = errors.New("无效的退订 token")

// unsubscribeKey 从 SESSION_SECRET 派生退订专用密钥，与 OAuth state 等用途隔离。
func unsubscribeKey(secret []byte) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte("unsubscribe"))
	return m.Sum(nil)
}

func unsubscribeMAC(secret []byte, id string) []byte {
	m := hmac.New(sha256.New, unsubscribeKey(secret))
	m.Write([]byte("unsub:" + id))
	return m.Sum(nil)
}

// UnsubscribeToken 生成 base64url(user_id + "." + HMAC-SHA256(K, "unsub:" + user_id))，不过期。
func UnsubscribeToken(secret []byte, userID int64) string {
	id := strconv.FormatInt(userID, 10)
	payload := append([]byte(id+"."), unsubscribeMAC(secret, id)...)
	return base64.RawURLEncoding.EncodeToString(payload)
}

// ParseUnsubscribeToken 校验签名并返回 user_id；任何不合法都返回 ErrBadToken。
func ParseUnsubscribeToken(secret []byte, token string) (int64, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return 0, ErrBadToken
	}
	idPart, mac, ok := bytes.Cut(raw, []byte("."))
	if !ok {
		return 0, ErrBadToken
	}
	id, err := strconv.ParseInt(string(idPart), 10, 64)
	if err != nil || id <= 0 {
		return 0, ErrBadToken
	}
	if !hmac.Equal(mac, unsubscribeMAC(secret, string(idPart))) {
		return 0, ErrBadToken
	}
	return id, nil
}
```

`internal/notify/recipients.go`：

```go
package notify

import "github.com/senshinya/blog-comment/internal/store"

const (
	KindOwnerNewComment = "owner_new_comment"
	KindReply           = "reply"
)

// Recipient 是一封待发通知的收件人；User 为 nil 表示发往 OWNER_EMAIL。
type Recipient struct {
	Kind  string
	Email string
	User  *store.User
}

// Policy 封装收件人规则需要的配置。
type Policy struct {
	OwnerEmail    string
	OwnerGitHubID int64
}

func (p Policy) isOwner(u *store.User) bool { return u != nil && u.GitHubID == p.OwnerGitHubID }

// Recipients 按设计文档 §8.1 计算收件人，顺序固定：先博主，后父作者。
func (p Policy) Recipients(author, parentAuthor *store.User) []Recipient {
	out := []Recipient{}
	if p.OwnerEmail != "" && !p.isOwner(author) {
		out = append(out, Recipient{Kind: KindOwnerNewComment, Email: p.OwnerEmail})
	}
	if parentAuthor == nil || parentAuthor.ID == author.ID {
		return out
	}
	if parentAuthor.Email == nil || !parentAuthor.NotifyReplies || parentAuthor.Banned() {
		return out
	}
	if p.isOwner(parentAuthor) && p.OwnerEmail != "" {
		return out // 上一封博主通知已覆盖
	}
	out = append(out, Recipient{Kind: KindReply, Email: *parentAuthor.Email, User: parentAuthor})
	return out
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/notify/ -v`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
gofmt -l . && go vet ./... && golangci-lint run ./...
git add internal/notify/unsubscribe.go internal/notify/unsubscribe_test.go internal/notify/recipients.go internal/notify/recipients_test.go
git commit -m "feat(notify): 退订 token 与收件人规则"
```

---

### Task 3: 邮件模板与渲染（golden 测试）

**Files:**
- Create: `internal/notify/template.go`, `internal/notify/templates/owner_new_comment.txt`, `internal/notify/templates/owner_new_comment.html`, `internal/notify/templates/reply.txt`, `internal/notify/templates/reply.html`
- Test: `internal/notify/template_test.go`, `internal/notify/testdata/*.golden`（由测试 `-update` 生成后提交）

**Interfaces:**
- Produces:
  ```go
  type EmailData struct { AuthorName, AuthorURL, ParentAuthorName, Title, Time, BodyMD string; BodyHTML template.HTML; ParentQuote, Link, UnsubscribeURL string; IsReply bool }
  type Rendered struct { Subject, Text, HTML string }
  func Render(kind string, d EmailData) (Rendered, error)
  func Subject(kind string, d EmailData) string
  func Nickname(u *store.User) string        // name 非空取 name，否则 login
  func Quote(md string) string               // 折叠空白，取前 200 个 rune，截断加 "…"
  func FormatTime(t time.Time) string        // Asia/Shanghai，"2006-01-02 15:04 (UTC+8)"
  ```

- [ ] **Step 1: 失败测试**

`internal/notify/template_test.go`：

```go
package notify_test

import (
	"flag"
	"html/template"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/notify"
	"github.com/senshinya/blog-comment/internal/store"
)

var update = flag.Bool("update", false, "重新生成 golden 文件")

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if *update {
		require.NoError(t, os.MkdirAll("testdata", 0o755))
		require.NoError(t, os.WriteFile(path, []byte(got), 0o644))
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "缺少 golden：先跑 go test ./internal/notify/ -run TestRender -update")
	assert.Equal(t, string(want), got)
}

func sampleData(reply bool) notify.EmailData {
	d := notify.EmailData{
		AuthorName: "Alice", AuthorURL: "https://github.com/alice",
		Title: "关于 Go 的并发", Time: "2026-08-21 10:30 (UTC+8)",
		BodyMD: "**同意**，不过 <b>注意</b> 这里。", BodyHTML: template.HTML("<p><strong>同意</strong>，不过 &lt;b&gt;注意&lt;/b&gt; 这里。</p>"),
		Link: "https://blog.example.com/posts/go-concurrency#comment-42",
	}
	if reply {
		d.IsReply = true
		d.ParentAuthorName = "Bob <script>"
		d.ParentQuote = "我觉得 channel 更清晰 & 更安全"
		d.UnsubscribeURL = "https://comment.example.com/unsubscribe?token=abc"
	}
	return d
}

func TestRender_Golden(t *testing.T) {
	cases := []struct{ name, kind string; reply bool }{
		{"owner_root", notify.KindOwnerNewComment, false},
		{"owner_reply", notify.KindOwnerNewComment, true},
		{"reply", notify.KindReply, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, err := notify.Render(tc.kind, sampleData(tc.reply))
			require.NoError(t, err)
			golden(t, tc.name+".txt", r.Text)
			golden(t, tc.name+".html", r.HTML)
			golden(t, tc.name+".subject", r.Subject)
		})
	}
}

func TestRender_Subjects(t *testing.T) {
	assert.Equal(t, "[博客评论] Alice 评论了《关于 Go 的并发》", notify.Subject(notify.KindOwnerNewComment, sampleData(false)))
	assert.Equal(t, "[博客评论] Alice 回复了 Bob <script> 在《关于 Go 的并发》下的评论", notify.Subject(notify.KindOwnerNewComment, sampleData(true)))
	assert.Equal(t, "Alice 回复了你在《关于 Go 的并发》的评论", notify.Subject(notify.KindReply, sampleData(true)))
}

func TestRender_ContentRules(t *testing.T) {
	r, err := notify.Render(notify.KindReply, sampleData(true))
	require.NoError(t, err)
	// 文本版用 body_md，HTML 版嵌入 body_html
	assert.Contains(t, r.Text, "**同意**")
	assert.Contains(t, r.HTML, "<strong>同意</strong>")
	// 父作者昵称与引用在 HTML 里被转义
	assert.NotContains(t, r.HTML, "<script>")
	assert.Contains(t, r.HTML, "&lt;script&gt;")
	assert.Contains(t, r.HTML, "&amp; 更安全")
	// 链接与退订
	assert.Contains(t, r.Text, "https://blog.example.com/posts/go-concurrency#comment-42")
	assert.Contains(t, r.HTML, `href="https://comment.example.com/unsubscribe?token=abc"`)
	assert.Contains(t, r.Text, "退订：https://comment.example.com/unsubscribe?token=abc")
	assert.NotContains(t, r.HTML, "<img", "不含图片")
	assert.NotContains(t, r.HTML, "<style", "只用内联样式")

	o, err := notify.Render(notify.KindOwnerNewComment, sampleData(false))
	require.NoError(t, err)
	assert.NotContains(t, o.HTML, "unsubscribe", "博主通知没有退订链接")
	assert.Contains(t, o.HTML, `href="https://github.com/alice"`)

	_, err = notify.Render("bogus", sampleData(false))
	assert.Error(t, err)
}

func TestHelpers(t *testing.T) {
	assert.Equal(t, "Alice", notify.Nickname(&store.User{Login: "alice", Name: "Alice"}))
	assert.Equal(t, "alice", notify.Nickname(&store.User{Login: "alice"}))

	assert.Equal(t, "a b c", notify.Quote("a\n\nb\t c  "))
	long := strings.Repeat("字", 250)
	q := notify.Quote(long)
	assert.Equal(t, 201, len([]rune(q)))
	assert.True(t, strings.HasSuffix(q, "…"))
	assert.Equal(t, strings.Repeat("字", 200), notify.Quote(strings.Repeat("字", 200)))

	ts := time.Date(2026, 8, 21, 2, 30, 0, 0, time.UTC)
	assert.Equal(t, "2026-08-21 10:30 (UTC+8)", notify.FormatTime(ts))
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/notify/ -run 'TestRender|TestHelpers'`
Expected: 编译错误 `undefined: notify.Render`

- [ ] **Step 3: 模板**

`internal/notify/templates/owner_new_comment.txt`：

```
{{.AuthorName}}（{{.AuthorURL}}）于 {{.Time}}{{if .IsReply}} 回复了 {{.ParentAuthorName}} 在《{{.Title}}》下的评论{{else}} 在《{{.Title}}》下发表了评论{{end}}。
{{if .IsReply}}
被回复的评论：
> {{.ParentQuote}}
{{end}}
评论内容：
{{.BodyMD}}

查看：{{.Link}}
```

`internal/notify/templates/owner_new_comment.html`：

```html
<!doctype html>
<html lang="zh-CN"><body style="margin:0;padding:24px;background:#f6f8fa;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Helvetica,Arial,sans-serif;color:#24292f;">
<div style="max-width:640px;margin:0 auto;background:#fff;border:1px solid #d0d7de;border-radius:6px;padding:24px;">
  <p style="margin:0 0 16px;font-size:15px;line-height:1.6;">
    <a href="{{.AuthorURL}}" style="color:#0969da;text-decoration:none;font-weight:600;">{{.AuthorName}}</a>
    于 {{.Time}}{{if .IsReply}} 回复了 <strong>{{.ParentAuthorName}}</strong> 在《{{.Title}}》下的评论{{else}} 在《{{.Title}}》下发表了评论{{end}}。
  </p>
  {{if .IsReply}}<blockquote style="margin:0 0 16px;padding:8px 12px;border-left:3px solid #d0d7de;color:#57606a;font-size:14px;line-height:1.6;">{{.ParentQuote}}</blockquote>{{end}}
  <div style="font-size:15px;line-height:1.7;word-break:break-word;">{{.BodyHTML}}</div>
  <p style="margin:24px 0 0;"><a href="{{.Link}}" style="display:inline-block;padding:8px 14px;background:#1f883d;color:#fff;border-radius:6px;text-decoration:none;font-size:14px;">查看评论</a></p>
</div>
</body></html>
```

`internal/notify/templates/reply.txt`：

```
{{.AuthorName}} 于 {{.Time}} 回复了你在《{{.Title}}》的评论。

你的评论：
> {{.ParentQuote}}

回复内容：
{{.BodyMD}}

查看：{{.Link}}

——
不想再收到回复通知？退订：{{.UnsubscribeURL}}
也可在评论区的通知开关中关闭。
```

`internal/notify/templates/reply.html`：

```html
<!doctype html>
<html lang="zh-CN"><body style="margin:0;padding:24px;background:#f6f8fa;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Helvetica,Arial,sans-serif;color:#24292f;">
<div style="max-width:640px;margin:0 auto;background:#fff;border:1px solid #d0d7de;border-radius:6px;padding:24px;">
  <p style="margin:0 0 16px;font-size:15px;line-height:1.6;">
    <a href="{{.AuthorURL}}" style="color:#0969da;text-decoration:none;font-weight:600;">{{.AuthorName}}</a>
    于 {{.Time}} 回复了你在《{{.Title}}》的评论。
  </p>
  <p style="margin:0 0 4px;font-size:13px;color:#57606a;">你的评论：</p>
  <blockquote style="margin:0 0 16px;padding:8px 12px;border-left:3px solid #d0d7de;color:#57606a;font-size:14px;line-height:1.6;">{{.ParentQuote}}</blockquote>
  <div style="font-size:15px;line-height:1.7;word-break:break-word;">{{.BodyHTML}}</div>
  <p style="margin:24px 0 0;"><a href="{{.Link}}" style="display:inline-block;padding:8px 14px;background:#1f883d;color:#fff;border-radius:6px;text-decoration:none;font-size:14px;">查看回复</a></p>
  <p style="margin:32px 0 0;padding-top:16px;border-top:1px solid #d8dee4;font-size:12px;color:#6e7781;line-height:1.6;">
    不想再收到回复通知？<a href="{{.UnsubscribeURL}}" style="color:#6e7781;">退订</a> · 也可在评论区的通知开关中关闭。
  </p>
</div>
</body></html>
```

- [ ] **Step 4: 渲染代码**

`internal/notify/template.go`：

```go
package notify

import (
	"bytes"
	"embed"
	"fmt"
	htmltpl "html/template"
	"strings"
	texttpl "text/template"
	"time"
	_ "time/tzdata" // distroless 镜像没有 zoneinfo，内嵌时区数据
	"unicode"

	"github.com/senshinya/blog-comment/internal/store"
)

//go:embed templates/*.txt templates/*.html
var templateFS embed.FS

var (
	textTemplates = texttpl.Must(texttpl.ParseFS(templateFS, "templates/*.txt"))
	htmlTemplates = htmltpl.Must(htmltpl.ParseFS(templateFS, "templates/*.html"))
	shanghai      = mustLoadLocation("Asia/Shanghai")
)

func mustLoadLocation(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.FixedZone("UTC+8", 8*3600)
	}
	return loc
}

// EmailData 是两种邮件共用的模板数据；BodyHTML 已经过本服务的消毒管线，按原样嵌入。
type EmailData struct {
	AuthorName       string
	AuthorURL        string
	ParentAuthorName string
	Title            string
	Time             string
	BodyMD           string
	BodyHTML         htmltpl.HTML
	ParentQuote      string
	Link             string
	UnsubscribeURL   string
	IsReply          bool
}

type Rendered struct {
	Subject string
	Text    string
	HTML    string
}

// Subject 按设计文档 §8.4 生成主题。
func Subject(kind string, d EmailData) string {
	switch kind {
	case KindOwnerNewComment:
		if d.IsReply {
			return fmt.Sprintf("[博客评论] %s 回复了 %s 在《%s》下的评论", d.AuthorName, d.ParentAuthorName, d.Title)
		}
		return fmt.Sprintf("[博客评论] %s 评论了《%s》", d.AuthorName, d.Title)
	case KindReply:
		return fmt.Sprintf("%s 回复了你在《%s》的评论", d.AuthorName, d.Title)
	}
	return ""
}

// Render 渲染主题、纯文本与 HTML 三份内容；kind 未知返回错误。
func Render(kind string, d EmailData) (Rendered, error) {
	if kind != KindOwnerNewComment && kind != KindReply {
		return Rendered{}, fmt.Errorf("未知邮件类型 %q", kind)
	}
	var text, html bytes.Buffer
	if err := textTemplates.ExecuteTemplate(&text, kind+".txt", d); err != nil {
		return Rendered{}, fmt.Errorf("渲染文本模板: %w", err)
	}
	if err := htmlTemplates.ExecuteTemplate(&html, kind+".html", d); err != nil {
		return Rendered{}, fmt.Errorf("渲染 HTML 模板: %w", err)
	}
	return Rendered{Subject: Subject(kind, d), Text: text.String(), HTML: html.String()}, nil
}

// Nickname 显示名：name 非空用 name，否则 login。
func Nickname(u *store.User) string {
	if u.Name != "" {
		return u.Name
	}
	return u.Login
}

const quoteRunes = 200

// Quote 把 Markdown 原文折叠成单行并截到 200 个字符，截断时追加省略号。
func Quote(md string) string {
	s := strings.Join(strings.FieldsFunc(md, unicode.IsSpace), " ")
	r := []rune(s)
	if len(r) <= quoteRunes {
		return s
	}
	return string(r[:quoteRunes]) + "…"
}

// FormatTime 用东八区展示时间。
func FormatTime(t time.Time) string {
	return t.In(shanghai).Format("2006-01-02 15:04") + " (UTC+8)"
}
```

- [ ] **Step 5: 生成 golden 并跑测试**

Run: `go test ./internal/notify/ -run TestRender_Golden -update && go test ./internal/notify/ -v`
Expected: 第一次生成 `internal/notify/testdata/{owner_root,owner_reply,reply}.{txt,html,subject}.golden`（9 个文件），第二次全部 PASS。打开 `reply.html.golden` 目视确认：无 `<script>`、有退订链接、HTML 正文为 `<strong>` 形式。

- [ ] **Step 6: 提交**

```bash
gofmt -l . && go vet ./... && golangci-lint run ./...
git add internal/notify/template.go internal/notify/templates internal/notify/template_test.go internal/notify/testdata
git commit -m "feat(notify): 邮件主题与 text/HTML 模板（golden）"
```

---

### Task 4: Notifier（事务内入队）与提交后唤醒

**Files:**
- Create: `internal/notify/notifier.go`
- Modify: `internal/comment/service.go`（加 `Waker` 接口；`Create` 提交后调用）
- Test: `internal/notify/notifier_test.go`, `internal/comment/service_test.go`（追加 `TestCreate_WakesNotifier`）

**Interfaces:**
- Consumes: `comment.CreatedEvent{Comment, Parent, Page, Author}`、`store.EnqueueEmail`、`store.GetUser`、Task 2/3 的函数。
- Produces:
  ```go
  // comment
  type Waker interface { Wake() } // Notifier 可选实现；Create 在事务提交后调用
  // notify
  type Config struct { OwnerEmail string; OwnerGitHubID int64; SiteOrigin, PublicURL string; Secret []byte }
  type Notifier struct { Now func() time.Time }
  func NewNotifier(cfg Config, wake func()) *Notifier
  func (n *Notifier) CommentCreated(ctx, tx *store.Store, ev comment.CreatedEvent) error
  func (n *Notifier) Wake()
  ```

- [ ] **Step 1: 失败测试**

`internal/notify/notifier_test.go`：

```go
package notify_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/auth"
	"github.com/senshinya/blog-comment/internal/comment"
	"github.com/senshinya/blog-comment/internal/notify"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

const ownerGH = 1000

type fixture struct {
	st    *store.Store
	svc   *comment.Service
	wakes atomic.Int32
}

func newFixture(t *testing.T, ownerEmail string) *fixture {
	t.Helper()
	f := &fixture{st: storetest.Open(t)}
	n := notify.NewNotifier(notify.Config{
		OwnerEmail: ownerEmail, OwnerGitHubID: ownerGH,
		SiteOrigin: "https://blog.example.com", PublicURL: "https://comment.example.com", Secret: secret,
	}, func() { f.wakes.Add(1) })
	f.svc = comment.NewService(f.st, n, ownerGH)
	// 绕过 15 秒限速：每次调用时钟前进 1 分钟
	var tick int
	f.svc.Now = func() time.Time { tick++; return time.Now().Add(time.Duration(tick) * time.Minute) }
	return f
}

func (f *fixture) user(t *testing.T, gh int64, email *string) *store.User {
	t.Helper()
	u, err := f.st.UpsertUserFromOAuth(context.Background(), store.UpsertUserParams{
		GitHubID: gh, Login: "u" + string(rune('0'+gh%10)), Name: "", AvatarURL: "https://a/x", Email: email,
	})
	require.NoError(t, err)
	return u
}

func viewer(u *store.User) *auth.Viewer { return &auth.Viewer{User: u, IsOwner: u.GitHubID == ownerGH} }

func (f *fixture) create(t *testing.T, u *store.User, parent *int64, body string) *comment.CommentView {
	t.Helper()
	v, err := f.svc.Create(context.Background(), viewer(u), comment.CreateParams{Key: "/post", Title: "帖子", ParentID: parent, BodyMD: body})
	require.NoError(t, err)
	return v
}

func TestNotifier_RootCommentNotifiesOwner(t *testing.T) {
	f := newFixture(t, "owner@x.com")
	alice := f.user(t, 2, ptr("alice@x.com"))
	c := f.create(t, alice, nil, "**hello**")

	rows, err := f.st.ListOutboxByComment(context.Background(), c.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	r := rows[0]
	assert.Equal(t, notify.KindOwnerNewComment, r.Kind)
	assert.Equal(t, "owner@x.com", r.ToEmail)
	assert.Equal(t, "[博客评论] u2 评论了《帖子》", r.Subject)
	assert.Contains(t, r.BodyHTML, "<strong>hello</strong>")
	assert.Contains(t, r.BodyText, "**hello**")
	assert.Contains(t, r.BodyText, "https://blog.example.com/post#comment-")
	assert.Equal(t, "alice@x.com", r.Headers["Reply-To"])
	assert.Empty(t, r.Headers["List-Unsubscribe"])
	assert.Equal(t, "pending", r.Status)
	assert.Equal(t, int32(1), f.wakes.Load(), "提交后唤醒一次")
}

func TestNotifier_ReplyNotifiesOwnerAndParent(t *testing.T) {
	f := newFixture(t, "owner@x.com")
	alice := f.user(t, 2, ptr("alice@x.com"))
	bob := f.user(t, 3, nil)
	root := f.create(t, alice, nil, "root body")
	reply := f.create(t, bob, &root.ID, "reply body")

	rows, err := f.st.ListOutboxByComment(context.Background(), reply.ID)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	owner, rep := rows[0], rows[1]
	assert.Equal(t, notify.KindOwnerNewComment, owner.Kind)
	assert.Equal(t, "[博客评论] u3 回复了 u2 在《帖子》下的评论", owner.Subject)
	assert.Contains(t, owner.BodyText, "> root body")
	_, hasReplyTo := owner.Headers["Reply-To"]
	assert.False(t, hasReplyTo, "评论者没邮箱就不设 Reply-To")

	assert.Equal(t, notify.KindReply, rep.Kind)
	assert.Equal(t, "alice@x.com", rep.ToEmail)
	assert.Equal(t, "u3 回复了你在《帖子》的评论", rep.Subject)
	assert.Equal(t, "List-Unsubscribe=One-Click", rep.Headers["List-Unsubscribe-Post"])
	lu := rep.Headers["List-Unsubscribe"]
	require.True(t, strings.HasPrefix(lu, "<https://comment.example.com/unsubscribe?token="), lu)
	tok := strings.TrimSuffix(strings.TrimPrefix(lu, "<https://comment.example.com/unsubscribe?token="), ">")
	id, err := notify.ParseUnsubscribeToken(secret, tok)
	require.NoError(t, err)
	assert.Equal(t, alice.ID, id)
	assert.Contains(t, rep.BodyText, "退订：https://comment.example.com/unsubscribe?token="+tok)
	assert.Equal(t, int32(2), f.wakes.Load())
}

func TestNotifier_Rules(t *testing.T) {
	f := newFixture(t, "owner@x.com")
	owner := f.user(t, ownerGH, ptr("owner-acct@x.com"))
	alice := f.user(t, 2, ptr("alice@x.com"))
	ctx := context.Background()

	// 博主自己发顶层评论：无信
	c := f.create(t, owner, nil, "owner root")
	rows, _ := f.st.ListOutboxByComment(ctx, c.ID)
	assert.Empty(t, rows)

	// 回复博主且 OWNER_EMAIL 已配：只有博主信
	r := f.create(t, alice, &c.ID, "to owner")
	rows, _ = f.st.ListOutboxByComment(ctx, r.ID)
	require.Len(t, rows, 1)
	assert.Equal(t, notify.KindOwnerNewComment, rows[0].Kind)

	// 父作者退订：只有博主信
	require.NoError(t, f.st.SetNotifyReplies(ctx, alice.ID, false))
	r2 := f.create(t, owner, &r.ID, "owner replies")
	rows, _ = f.st.ListOutboxByComment(ctx, r2.ID)
	assert.Empty(t, rows, "博主回复 + 父作者退订 → 无信")
}

func TestNotifier_NoOwnerEmail(t *testing.T) {
	f := newFixture(t, "")
	owner := f.user(t, ownerGH, ptr("owner-acct@x.com"))
	alice := f.user(t, 2, ptr("alice@x.com"))
	ctx := context.Background()
	c := f.create(t, owner, nil, "owner root")
	rows, _ := f.st.ListOutboxByComment(ctx, c.ID)
	assert.Empty(t, rows)
	r := f.create(t, alice, &c.ID, "hi owner")
	rows, _ = f.st.ListOutboxByComment(ctx, r.ID)
	require.Len(t, rows, 1)
	assert.Equal(t, notify.KindReply, rows[0].Kind)
	assert.Equal(t, "owner-acct@x.com", rows[0].ToEmail)
}

func TestNotifier_TitleFallsBackToKey(t *testing.T) {
	f := newFixture(t, "owner@x.com")
	alice := f.user(t, 2, nil)
	v, err := f.svc.Create(context.Background(), viewer(alice), comment.CreateParams{Key: "/no-title", BodyMD: "x"})
	require.NoError(t, err)
	rows, _ := f.st.ListOutboxByComment(context.Background(), v.ID)
	require.Len(t, rows, 1)
	assert.Equal(t, "[博客评论] u2 评论了《/no-title》", rows[0].Subject)
}
```

`internal/comment/service_test.go` 追加：

```go
type wakingNotifier struct {
	comment.NopNotifier
	wakes int
	fail  bool
}

func (w *wakingNotifier) CommentCreated(context.Context, *store.Store, comment.CreatedEvent) error {
	if w.fail {
		return errors.New("enqueue failed")
	}
	return nil
}
func (w *wakingNotifier) Wake() { w.wakes++ }

func TestCreate_WakesNotifierOnlyAfterCommit(t *testing.T) {
	n := &wakingNotifier{}
	svc, st := newService(t, n)
	ctx := context.Background()
	u := mkUser(t, st, 1)
	_, err := svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/p", BodyMD: "a"})
	require.NoError(t, err)
	assert.Equal(t, 1, n.wakes)

	n.fail = true
	svc.Now = func() time.Time { return time.Now().Add(time.Minute) }
	_, err = svc.Create(ctx, viewer(u), comment.CreateParams{Key: "/p", BodyMD: "b"})
	require.Error(t, err)
	assert.Equal(t, 1, n.wakes, "事务回滚不唤醒")
	cnt, err := st.CountPageComments(ctx, 1)
	require.NoError(t, err)
	assert.Equal(t, 1, cnt, "失败的创建已回滚")
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/notify/ -run TestNotifier; go test ./internal/comment/ -run TestCreate_WakesNotifier`
Expected: 编译错误 `undefined: notify.NewNotifier` / `wakes` 断言失败（`Wake` 未被调用）

- [ ] **Step 3: 实现**

`internal/comment/service.go`：在 `NopNotifier` 定义后加

```go
// Waker 是 Notifier 的可选扩展：Create 在事务提交成功后调用 Wake，用于唤醒发送 worker。
type Waker interface{ Wake() }
```

`Create` 末尾把

```go
	if err != nil {
		return nil, err
	}
	return s.view(...)
```

改为

```go
	if err != nil {
		return nil, err
	}
	if w, ok := s.notifier.(Waker); ok {
		w.Wake()
	}
	return s.view(store.CommentWithUser{Comment: *created, Author: *v.User}, v, nil, nil), nil
```

`internal/notify/notifier.go`：

```go
package notify

import (
	"context"
	"fmt"
	htmltpl "html/template"
	"strconv"
	"time"

	"github.com/senshinya/blog-comment/internal/comment"
	"github.com/senshinya/blog-comment/internal/store"
)

// Config 是通知需要的配置子集。
type Config struct {
	OwnerEmail    string
	OwnerGitHubID int64
	SiteOrigin    string
	PublicURL     string
	Secret        []byte
}

// Notifier 实现 comment.Notifier：在创建评论的事务内写 outbox，提交后唤醒 worker。
type Notifier struct {
	cfg    Config
	policy Policy
	wake   func()
	Now    func() time.Time
}

func NewNotifier(cfg Config, wake func()) *Notifier {
	return &Notifier{
		cfg:    cfg,
		policy: Policy{OwnerEmail: cfg.OwnerEmail, OwnerGitHubID: cfg.OwnerGitHubID},
		wake:   wake,
		Now:    time.Now,
	}
}

// Wake 非阻塞地通知 worker；由 comment.Service 在事务提交后调用。
func (n *Notifier) Wake() {
	if n.wake != nil {
		n.wake()
	}
}

// CommentCreated 计算收件人并把渲染好的邮件写入 outbox（与评论同一事务）。
func (n *Notifier) CommentCreated(ctx context.Context, tx *store.Store, ev comment.CreatedEvent) error {
	var parentAuthor *store.User
	if ev.Parent != nil {
		u, err := tx.GetUser(ctx, ev.Parent.UserID)
		if err != nil {
			return fmt.Errorf("读取父评论作者: %w", err)
		}
		parentAuthor = u
	}
	for _, r := range n.policy.Recipients(ev.Author, parentAuthor) {
		data := n.emailData(ev, parentAuthor, r)
		rendered, err := Render(r.Kind, data)
		if err != nil {
			return err
		}
		headers := map[string]string{}
		switch r.Kind {
		case KindOwnerNewComment:
			if ev.Author.Email != nil {
				headers["Reply-To"] = *ev.Author.Email
			}
		case KindReply:
			headers["List-Unsubscribe"] = "<" + data.UnsubscribeURL + ">"
			headers["List-Unsubscribe-Post"] = "List-Unsubscribe=One-Click"
		}
		if _, err := tx.EnqueueEmail(ctx, store.EnqueueEmailParams{
			ToEmail: r.Email, Subject: rendered.Subject, BodyText: rendered.Text, BodyHTML: rendered.HTML,
			Kind: r.Kind, CommentID: &ev.Comment.ID, Headers: headers, NextAttemptAt: n.Now(),
		}); err != nil {
			return fmt.Errorf("写入 outbox: %w", err)
		}
	}
	return nil
}

func (n *Notifier) emailData(ev comment.CreatedEvent, parentAuthor *store.User, r Recipient) EmailData {
	title := ev.Page.Title
	if title == "" {
		title = ev.Page.Key
	}
	d := EmailData{
		AuthorName: Nickname(ev.Author),
		AuthorURL:  "https://github.com/" + ev.Author.Login,
		Title:      title,
		Time:       FormatTime(ev.Comment.CreatedAt),
		BodyMD:     ev.Comment.BodyMD,
		BodyHTML:   htmltpl.HTML(ev.Comment.BodyHTML), // 已经过 markdown 包消毒，按原样嵌入
		Link:       n.cfg.SiteOrigin + ev.Page.Key + "#comment-" + strconv.FormatInt(ev.Comment.ID, 10),
	}
	if ev.Parent != nil && parentAuthor != nil {
		d.IsReply = true
		d.ParentAuthorName = Nickname(parentAuthor)
		d.ParentQuote = Quote(ev.Parent.BodyMD)
	}
	if r.Kind == KindReply && r.User != nil {
		d.UnsubscribeURL = n.cfg.PublicURL + "/unsubscribe?token=" + UnsubscribeToken(n.cfg.Secret, r.User.ID)
	}
	return d
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/notify/ ./internal/comment/ -v -run 'TestNotifier|TestCreate'`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
gofmt -l . && go vet ./... && golangci-lint run ./... && go test -race -p 1 ./...
git add internal/notify/notifier.go internal/notify/notifier_test.go internal/comment/service.go internal/comment/service_test.go
git commit -m "feat(notify): 事务内入队的 Notifier 与提交后唤醒"
```

---

### Task 5: Sender 接口、内存实现与 go-mail SMTP 实现

**Files:**
- Create: `internal/notify/sender.go`, `internal/notify/smtp.go`
- Test: `internal/notify/smtp_test.go`（含一个最小 SMTP 假服务器）

**Interfaces:**
- Consumes: `config.SMTP{Host, Port, Username, Password, From}`。
- Produces:
  ```go
  type Message struct { ID int64; To, Subject, Text, HTML string; Headers map[string]string }
  type Sender interface { Send(ctx context.Context, msgs []Message) []error } // 返回值长度 == len(msgs)，nil 表示成功
  type MemorySender struct { Sent []Message; FailTo map[string]error; FailAll error }
  func (m *MemorySender) Send(ctx, msgs) []error
  func NewSMTPSender(cfg config.SMTP) *SMTPSender   // 字段 Timeout（默认 10s）
  func (s *SMTPSender) Send(ctx, msgs) []error      // 一批复用一条连接
  ```

- [ ] **Step 1: 加依赖**

```bash
go get github.com/wneessen/go-mail@v0.8.1
```

- [ ] **Step 2: 失败测试**

`internal/notify/smtp_test.go`：

```go
package notify_test

import (
	"bufio"
	"context"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/config"
	"github.com/senshinya/blog-comment/internal/notify"
)

// fakeSMTP 是只够 go-mail 走完明文 + AUTH PLAIN 流程的最小服务器。
type fakeSMTP struct {
	ln    net.Listener
	mu    sync.Mutex
	conns int
	mails []string // 每封信的 DATA 内容
	reject string // 非空时，RCPT TO 含该地址返回 550
}

func newFakeSMTP(t *testing.T) *fakeSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	f := &fakeSMTP{ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return f
}

func (f *fakeSMTP) port() int { return f.ln.Addr().(*net.TCPAddr).Port }

func (f *fakeSMTP) serve(c net.Conn) {
	defer c.Close()
	f.mu.Lock()
	f.conns++
	f.mu.Unlock()
	r := bufio.NewReader(c)
	w := func(s string) { _, _ = c.Write([]byte(s + "\r\n")) }
	w("220 fake ESMTP")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		verb := strings.ToUpper(strings.SplitN(line, " ", 2)[0])
		switch verb {
		case "EHLO", "HELO":
			w("250-fake")
			w("250-AUTH PLAIN")
			w("250 OK")
		case "AUTH":
			w("235 2.7.0 ok")
		case "RCPT":
			if f.reject != "" && strings.Contains(line, f.reject) {
				w("550 5.1.1 no such user")
			} else {
				w("250 OK")
			}
		case "DATA":
			w("354 go ahead")
			var b strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				b.WriteString(l)
			}
			f.mu.Lock()
			f.mails = append(f.mails, b.String())
			f.mu.Unlock()
			w("250 queued")
		case "QUIT":
			w("221 bye")
			return
		default: // MAIL, RSET, NOOP...
			w("250 OK")
		}
	}
}

func TestSMTPSender_SendsBatchOverOneConnection(t *testing.T) {
	srv := newFakeSMTP(t)
	s := notify.NewSMTPSender(config.SMTP{Host: "127.0.0.1", Port: srv.port(), Username: "u", Password: "p", From: "信也のブログ <noreply@example.com>"})
	s.Timeout = 5 * time.Second

	errs := s.Send(context.Background(), []notify.Message{
		{ID: 1, To: "a@example.com", Subject: "第一封", Text: "t1", HTML: "<p>h1</p>", Headers: map[string]string{"Reply-To": "alice@example.com"}},
		{ID: 2, To: "b@example.com", Subject: "second", Text: "t2", HTML: "<p>h2</p>", Headers: map[string]string{
			"List-Unsubscribe": "<https://comment.example.com/unsubscribe?token=x>", "List-Unsubscribe-Post": "List-Unsubscribe=One-Click"}},
	})
	require.Len(t, errs, 2)
	assert.NoError(t, errs[0])
	assert.NoError(t, errs[1])

	srv.mu.Lock()
	defer srv.mu.Unlock()
	assert.Equal(t, 1, srv.conns, "一批只开一条连接")
	require.Len(t, srv.mails, 2)
	assert.Contains(t, srv.mails[0], "Reply-To: <alice@example.com>")
	assert.Contains(t, srv.mails[0], "Content-Type: multipart/alternative")
	assert.Contains(t, srv.mails[0], "t1")
	assert.Contains(t, srv.mails[0], "<p>h1</p>")
	assert.Contains(t, srv.mails[1], "Subject: second")
	assert.Contains(t, srv.mails[1], "List-Unsubscribe: <https://comment.example.com/unsubscribe?token=x>")
	assert.Contains(t, srv.mails[1], "List-Unsubscribe-Post: List-Unsubscribe=One-Click")
	assert.NotContains(t, srv.mails[1], "Reply-To")
}

func TestSMTPSender_PerMessageFailure(t *testing.T) {
	srv := newFakeSMTP(t)
	srv.reject = "bad@example.com"
	s := notify.NewSMTPSender(config.SMTP{Host: "127.0.0.1", Port: srv.port(), From: "noreply@example.com"})
	errs := s.Send(context.Background(), []notify.Message{
		{ID: 1, To: "bad@example.com", Subject: "x", Text: "t", HTML: "<p>h</p>"},
		{ID: 2, To: "good@example.com", Subject: "y", Text: "t", HTML: "<p>h</p>"},
	})
	require.Len(t, errs, 2)
	assert.Error(t, errs[0])
	assert.NoError(t, errs[1], "一封失败不影响同批其他信")
}

func TestSMTPSender_ConnectFailureFailsAll(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close() // 端口随即关闭 → 连接被拒
	s := notify.NewSMTPSender(config.SMTP{Host: "127.0.0.1", Port: port, From: "noreply@example.com"})
	s.Timeout = time.Second
	errs := s.Send(context.Background(), []notify.Message{{ID: 1, To: "a@x.com"}, {ID: 2, To: "b@x.com"}})
	require.Len(t, errs, 2)
	assert.Error(t, errs[0])
	assert.Error(t, errs[1])
}

func TestMemorySender(t *testing.T) {
	m := &notify.MemorySender{FailTo: map[string]error{"bad@x.com": assert.AnError}}
	errs := m.Send(context.Background(), []notify.Message{{ID: 1, To: "ok@x.com"}, {ID: 2, To: "bad@x.com"}})
	assert.NoError(t, errs[0])
	assert.ErrorIs(t, errs[1], assert.AnError)
	assert.Len(t, m.Sent, 1)
	m.FailAll = assert.AnError
	errs = m.Send(context.Background(), []notify.Message{{ID: 3, To: "ok@x.com"}})
	assert.Error(t, errs[0])
	assert.Len(t, m.Sent, 1)
}
```

- [ ] **Step 3: 跑测试确认失败**

Run: `go test ./internal/notify/ -run 'TestSMTPSender|TestMemorySender'`
Expected: 编译错误 `undefined: notify.NewSMTPSender`

- [ ] **Step 4: 实现**

`internal/notify/sender.go`：

```go
package notify

import (
	"context"
	"sync"
)

// Message 是交给 Sender 的一封信；Headers 里的 Reply-To 会作为地址头处理，其余为普通头。
type Message struct {
	ID      int64
	To      string
	Subject string
	Text    string
	HTML    string
	Headers map[string]string
}

// Sender 发送一批邮件，返回与 msgs 等长的错误切片；nil 表示该封成功。
// 实现应在一批内复用一条连接。
type Sender interface {
	Send(ctx context.Context, msgs []Message) []error
}

// MemorySender 供测试：记录发出的信，可按收件人或整体注入失败。
type MemorySender struct {
	mu      sync.Mutex
	Sent    []Message
	FailTo  map[string]error
	FailAll error
}

func (m *MemorySender) Send(_ context.Context, msgs []Message) []error {
	m.mu.Lock()
	defer m.mu.Unlock()
	errs := make([]error, len(msgs))
	for i, msg := range msgs {
		if m.FailAll != nil {
			errs[i] = m.FailAll
			continue
		}
		if err, ok := m.FailTo[msg.To]; ok {
			errs[i] = err
			continue
		}
		m.Sent = append(m.Sent, msg)
	}
	return errs
}

// Count 线程安全地返回已发送数量。
func (m *MemorySender) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.Sent)
}
```

`internal/notify/smtp.go`：

```go
package notify

import (
	"context"
	"fmt"
	"time"

	"github.com/wneessen/go-mail"

	"github.com/senshinya/blog-comment/internal/config"
)

// SMTPSender 用 go-mail 发信：465 隐式 TLS，587 强制 STARTTLS，其他端口机会式 TLS。
type SMTPSender struct {
	cfg     config.SMTP
	Timeout time.Duration
}

func NewSMTPSender(cfg config.SMTP) *SMTPSender {
	return &SMTPSender{cfg: cfg, Timeout: 10 * time.Second}
}

func (s *SMTPSender) client() (*mail.Client, error) {
	opts := []mail.Option{mail.WithPort(s.cfg.Port), mail.WithTimeout(s.Timeout)}
	switch s.cfg.Port {
	case 465:
		opts = append(opts, mail.WithSSL())
	case 587:
		opts = append(opts, mail.WithTLSPortPolicy(mail.TLSMandatory))
	default:
		opts = append(opts, mail.WithTLSPolicy(mail.TLSOpportunistic))
	}
	if s.cfg.Username != "" {
		opts = append(opts, mail.WithSMTPAuth(mail.SMTPAuthAutoDiscover),
			mail.WithUsername(s.cfg.Username), mail.WithPassword(s.cfg.Password))
	}
	return mail.NewClient(s.cfg.Host, opts...)
}

func buildMsg(from string, m Message) (*mail.Msg, error) {
	msg := mail.NewMsg()
	if err := msg.From(from); err != nil {
		return nil, fmt.Errorf("发件人 %q: %w", from, err)
	}
	if err := msg.To(m.To); err != nil {
		return nil, fmt.Errorf("收件人: %w", err)
	}
	msg.Subject(m.Subject)
	msg.SetBodyString(mail.TypeTextPlain, m.Text)
	msg.AddAlternativeString(mail.TypeTextHTML, m.HTML)
	for k, v := range m.Headers {
		if k == "Reply-To" {
			if err := msg.ReplyTo(v); err != nil {
				return nil, fmt.Errorf("Reply-To: %w", err)
			}
			continue
		}
		msg.SetGenHeader(mail.Header(k), v)
	}
	return msg, nil
}

// Send 一次拨号发完整批；每封信的结果单独返回。
func (s *SMTPSender) Send(ctx context.Context, msgs []Message) []error {
	errs := make([]error, len(msgs))
	fillAll := func(err error) []error {
		for i := range errs {
			if errs[i] == nil {
				errs[i] = err
			}
		}
		return errs
	}

	mails := make([]*mail.Msg, len(msgs))
	var toSend []*mail.Msg
	for i, m := range msgs {
		built, err := buildMsg(s.cfg.From, m)
		if err != nil {
			errs[i] = err
			continue
		}
		mails[i] = built
		toSend = append(toSend, built)
	}
	if len(toSend) == 0 {
		return errs
	}

	c, err := s.client()
	if err != nil {
		return fillAll(fmt.Errorf("创建 SMTP 客户端: %w", err))
	}
	if err := c.DialWithContext(ctx); err != nil {
		return fillAll(fmt.Errorf("连接 SMTP: %w", err))
	}
	defer c.Close() //nolint:errcheck // 发送结果已按封统计

	_ = c.Send(toSend...) // 汇总错误忽略，逐封看 SendError
	for i, m := range mails {
		if m != nil && m.HasSendError() {
			errs[i] = m.SendError()
		}
	}
	return errs
}
```

go-mail 要点：`Client.Send` 把每封信的失败挂在 `Msg` 上（`HasSendError`/`SendError`），一封被拒不影响其他信；`SMTPAuthAutoDiscover` 按服务器 EHLO 广播的机制自动选。

- [ ] **Step 5: 跑测试确认通过**

Run: `go test ./internal/notify/ -run 'TestSMTPSender|TestMemorySender' -v`
Expected: PASS。若 `TestSMTPSender_SendsBatchOverOneConnection` 在 `Reply-To` 断言失败，打印 `srv.mails[0]` 看 go-mail 的实际头格式（可能是 `Reply-To: alice@example.com` 不带尖括号）并按实际输出修正断言——断言的目的只是「头存在且值正确」。

- [ ] **Step 6: 提交**

```bash
gofmt -l . && go vet ./... && golangci-lint run ./... && go test -race -p 1 ./...
git add go.mod go.sum internal/notify/sender.go internal/notify/smtp.go internal/notify/smtp_test.go
git commit -m "feat(notify): Sender 接口、内存实现与 go-mail SMTP 发送"
```

---

### Task 6: outbox worker

**Files:**
- Create: `internal/notify/worker.go`
- Test: `internal/notify/worker_test.go`

**Interfaces:**
- Consumes: Task 1 的 outbox store、`store.GetComment`、Task 5 的 `Sender`。
- Produces:
  ```go
  var Backoff = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 12 * time.Hour}
  const MaxAttempts = 5
  type Worker struct { Now func() time.Time; PollInterval time.Duration; BatchSize int; BatchTimeout time.Duration }
  func NewWorker(st *store.Store, sender Sender, log *slog.Logger) *Worker
  func (w *Worker) Wake()
  func (w *Worker) RunOnce(ctx context.Context) (int, error) // 处理一批，返回取到的条数
  func (w *Worker) Run(ctx context.Context)                   // 循环直到 ctx 取消；当前这批发完才返回
  func NextAttempt(now time.Time, attempts int) (next time.Time, dead bool) // attempts 为本次失败后的累计次数
  ```

- [ ] **Step 1: 失败测试**

`internal/notify/worker_test.go`：

```go
package notify_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/notify"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func enqueueRaw(t *testing.T, st *store.Store, commentID *int64, to string, at time.Time) int64 {
	t.Helper()
	ok, err := st.EnqueueEmail(context.Background(), store.EnqueueEmailParams{
		ToEmail: to, Subject: "s", BodyText: "t", BodyHTML: "<p>h</p>", Kind: notify.KindReply, CommentID: commentID,
		Headers: map[string]string{"List-Unsubscribe": "<x>"}, NextAttemptAt: at,
	})
	require.NoError(t, err)
	require.True(t, ok)
	rows, err := st.ListOutboxByComment(context.Background(), derefOr(commentID, 0))
	require.NoError(t, err)
	if commentID == nil {
		// 无 comment 的行用最新 id
		var id int64
		require.NoError(t, st.QueryRow(context.Background(), `SELECT max(id) FROM email_outbox`).Scan(&id))
		return id
	}
	return rows[len(rows)-1].ID
}

func derefOr(p *int64, d int64) int64 {
	if p == nil {
		return d
	}
	return *p
}

func TestNextAttempt(t *testing.T) {
	now := time.Date(2026, 8, 21, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		attempts int
		wantNext time.Duration
		dead     bool
	}{
		{1, time.Minute, false}, {2, 5 * time.Minute, false}, {3, 30 * time.Minute, false}, {4, 2 * time.Hour, false}, {5, 0, true}, {9, 0, true},
	}
	for _, tc := range cases {
		next, dead := notify.NextAttempt(now, tc.attempts)
		assert.Equal(t, tc.dead, dead, "attempts=%d", tc.attempts)
		if !dead {
			assert.Equal(t, now.Add(tc.wantNext), next, "attempts=%d", tc.attempts)
		}
	}
}

func TestWorker_SendsAndMarks(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	sender := &notify.MemorySender{}
	w := notify.NewWorker(st, sender, quietLog())
	now := time.Now().Truncate(time.Microsecond)
	w.Now = func() time.Time { return now }

	id1 := enqueueRaw(t, st, nil, "a@x.com", now.Add(-time.Second))
	id2 := enqueueRaw(t, st, nil, "b@x.com", now.Add(time.Hour)) // 未到期

	n, err := w.RunOnce(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	require.Len(t, sender.Sent, 1)
	assert.Equal(t, "a@x.com", sender.Sent[0].To)
	assert.Equal(t, "<x>", sender.Sent[0].Headers["List-Unsubscribe"])
	assert.Equal(t, id1, sender.Sent[0].ID)

	e1, _ := st.GetOutboxEmail(ctx, id1)
	assert.Equal(t, "sent", e1.Status)
	require.NotNil(t, e1.SentAt)
	e2, _ := st.GetOutboxEmail(ctx, id2)
	assert.Equal(t, "pending", e2.Status)

	n, err = w.RunOnce(ctx)
	require.NoError(t, err)
	assert.Equal(t, 0, n, "没有到期的就什么都不做")
}

func TestWorker_RetryBackoffThenDead(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	sender := &notify.MemorySender{FailAll: errors.New("smtp down")}
	w := notify.NewWorker(st, sender, quietLog())
	now := time.Now().Truncate(time.Microsecond)
	w.Now = func() time.Time { return now }
	id := enqueueRaw(t, st, nil, "a@x.com", now)

	want := []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour}
	for i, d := range want {
		n, err := w.RunOnce(ctx)
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		e, _ := st.GetOutboxEmail(ctx, id)
		assert.Equal(t, "pending", e.Status)
		assert.Equal(t, i+1, e.Attempts)
		assert.Equal(t, "smtp down", *e.LastError)
		assert.WithinDuration(t, now.Add(d), e.NextAttemptAt, time.Second)
		now = e.NextAttemptAt // 时间推进到下一次尝试点
	}
	n, err := w.RunOnce(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	e, _ := st.GetOutboxEmail(ctx, id)
	assert.Equal(t, "dead", e.Status)
	assert.Equal(t, 5, e.Attempts)

	now = now.Add(24 * time.Hour)
	n, _ = w.RunOnce(ctx)
	assert.Equal(t, 0, n, "dead 不再取")
	assert.Equal(t, 0, sender.Count())
}

func TestWorker_RecoversAfterFailure(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	sender := &notify.MemorySender{FailAll: errors.New("x")}
	w := notify.NewWorker(st, sender, quietLog())
	now := time.Now()
	w.Now = func() time.Time { return now }
	id := enqueueRaw(t, st, nil, "a@x.com", now)
	_, _ = w.RunOnce(ctx)
	sender.FailAll = nil
	now = now.Add(2 * time.Minute)
	_, _ = w.RunOnce(ctx)
	e, _ := st.GetOutboxEmail(ctx, id)
	assert.Equal(t, "sent", e.Status)
	assert.Equal(t, 1, e.Attempts)
}

func TestWorker_CancelsWhenCommentDeleted(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	u, err := st.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: 1, Login: "u", AvatarURL: "a"})
	require.NoError(t, err)
	pg, err := st.UpsertPage(ctx, "/p", "")
	require.NoError(t, err)
	c, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: pg.ID, UserID: u.ID, BodyMD: "x", BodyHTML: "x"})
	require.NoError(t, err)
	sender := &notify.MemorySender{}
	w := notify.NewWorker(st, sender, quietLog())
	now := time.Now()
	w.Now = func() time.Time { return now }
	id := enqueueRaw(t, st, &c.ID, "a@x.com", now)
	require.NoError(t, st.SoftDeleteComment(ctx, c.ID))

	n, err := w.RunOnce(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.Equal(t, 0, sender.Count())
	e, _ := st.GetOutboxEmail(ctx, id)
	assert.Equal(t, "cancelled", e.Status)
}

func TestWorker_BatchSizeAndWake(t *testing.T) {
	st := storetest.Open(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sender := &notify.MemorySender{}
	w := notify.NewWorker(st, sender, quietLog())
	w.BatchSize = 2
	w.PollInterval = time.Hour // 只靠唤醒
	now := time.Now()
	for i := 0; i < 5; i++ {
		enqueueRaw(t, st, nil, "a@x.com", now.Add(-time.Minute))
	}
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	w.Wake()
	require.Eventually(t, func() bool { return sender.Count() == 5 }, 5*time.Second, 20*time.Millisecond, "唤醒后连续取批直到清空")
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run 未在 ctx 取消后返回")
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/notify/ -run 'TestWorker|TestNextAttempt'`
Expected: 编译错误 `undefined: notify.NewWorker`

- [ ] **Step 3: 实现**

`internal/notify/worker.go`：

```go
package notify

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store"
)

// Backoff 是第 n 次失败后的等待时间（n 从 1 起）；达到 MaxAttempts 次失败即放弃。
var Backoff = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 12 * time.Hour}

const MaxAttempts = 5

// NextAttempt 给出第 attempts 次失败后的下一次尝试时间；attempts >= MaxAttempts 时 dead。
func NextAttempt(now time.Time, attempts int) (time.Time, bool) {
	if attempts >= MaxAttempts {
		return time.Time{}, true
	}
	idx := min(attempts-1, len(Backoff)-1)
	if idx < 0 {
		idx = 0
	}
	return now.Add(Backoff[idx]), false
}

// Worker 从 email_outbox 取批发送。单实例设计：一个进程一个 Worker。
type Worker struct {
	store  *store.Store
	sender Sender
	log    *slog.Logger
	wake   chan struct{}

	Now          func() time.Time
	PollInterval time.Duration // 兜底轮询间隔
	BatchSize    int
	BatchTimeout time.Duration // 单批（含 SMTP）的总超时，独立于关停 ctx
}

func NewWorker(st *store.Store, sender Sender, log *slog.Logger) *Worker {
	return &Worker{
		store: st, sender: sender, log: log,
		wake:         make(chan struct{}, 1),
		Now:          time.Now,
		PollInterval: 5 * time.Second,
		BatchSize:    10,
		BatchTimeout: 60 * time.Second,
	}
}

// Wake 非阻塞唤醒；多次唤醒合并为一次。
func (w *Worker) Wake() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Run 循环处理直到 ctx 取消。当前这批总是做完（用不受 ctx 取消影响的批上下文）。
func (w *Worker) Run(ctx context.Context) {
	ticker := time.NewTicker(w.PollInterval)
	defer ticker.Stop()
	for {
		for {
			if ctx.Err() != nil {
				return
			}
			n, err := w.runBatch(ctx)
			if err != nil {
				w.log.Warn("outbox 处理失败", "err", err)
				break
			}
			if n < w.BatchSize {
				break // 没取满说明暂时清空
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-w.wake:
		case <-ticker.C:
		}
	}
}

func (w *Worker) runBatch(ctx context.Context) (int, error) {
	batchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), w.BatchTimeout)
	defer cancel()
	return w.RunOnce(batchCtx)
}

// RunOnce 在一个事务里取一批到期邮件、逐封判定后发送并记录结果。返回取到的条数。
func (w *Worker) RunOnce(ctx context.Context) (int, error) {
	now := w.Now()
	var claimed int
	err := w.store.Tx(ctx, func(tx *store.Store) error {
		items, err := tx.ClaimPendingEmails(ctx, now, w.BatchSize)
		if err != nil {
			return err
		}
		claimed = len(items)
		if claimed == 0 {
			return nil
		}

		var msgs []Message
		var live []store.OutboxEmail
		for _, it := range items {
			if it.CommentID != nil {
				c, err := tx.GetComment(ctx, *it.CommentID)
				if err != nil && !errors.Is(err, apperr.ErrNotFound) {
					return err
				}
				if err != nil || c.Deleted() {
					if err := tx.MarkEmailCancelled(ctx, it.ID); err != nil {
						return err
					}
					w.log.Info("评论已删除，取消通知", "outbox_id", it.ID, "kind", it.Kind)
					continue
				}
			}
			msgs = append(msgs, Message{ID: it.ID, To: it.ToEmail, Subject: it.Subject, Text: it.BodyText, HTML: it.BodyHTML, Headers: it.Headers})
			live = append(live, it)
		}
		if len(msgs) == 0 {
			return nil
		}

		results := w.sender.Send(ctx, msgs)
		for i, it := range live {
			if results[i] == nil {
				if err := tx.MarkEmailSent(ctx, it.ID, now); err != nil {
					return err
				}
				continue
			}
			attempts := it.Attempts + 1
			next, dead := NextAttempt(now, attempts)
			if err := tx.MarkEmailFailed(ctx, it.ID, results[i].Error(), next, dead); err != nil {
				return err
			}
			if dead {
				w.log.Error("邮件发送失败，已放弃", "outbox_id", it.ID, "kind", it.Kind, "attempts", attempts, "err", results[i])
			} else {
				w.log.Warn("邮件发送失败，稍后重试", "outbox_id", it.ID, "kind", it.Kind, "attempts", attempts, "next_attempt_at", next, "err", results[i])
			}
		}
		w.log.Debug("outbox 处理一批", "claimed", claimed, "sent_or_failed", len(live))
		return nil
	})
	return claimed, err
}
```

说明：`MarkEmailFailed` 在 dead 时 `next_attempt_at` 写入零值时间无意义但无害；状态为 dead 后不会再被取到。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/notify/ -run 'TestWorker|TestNextAttempt' -v -race`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
gofmt -l . && go vet ./... && golangci-lint run ./... && go test -race -p 1 ./...
git add internal/notify/worker.go internal/notify/worker_test.go
git commit -m "feat(notify): outbox worker（取批、重试退避、dead、已删评论取消）"
```

---

### Task 7: `/unsubscribe` 端点

**Files:**
- Create: `internal/httpapi/handlers_unsubscribe.go`
- Modify: `internal/httpapi/server.go`（挂 GET/POST `/unsubscribe`）
- Test: `internal/httpapi/handlers_unsubscribe_test.go`

**Interfaces:**
- Consumes: `notify.ParseUnsubscribeToken`、`store.SetNotifyReplies`、`Deps.Cfg.SessionSecret`。
- Produces: `func unsubscribe(d Deps) gin.HandlerFunc`；路由 `GET|POST /unsubscribe?token=`（带 `Timeout`，**不带** `CheckOrigin`）。

- [ ] **Step 1: 失败测试**

`internal/httpapi/handlers_unsubscribe_test.go`：

```go
package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/notify"
)

func TestUnsubscribe_GetAndPost(t *testing.T) {
	e := newTestEnv(t)
	u, _ := e.loginAs(7, "alice")
	require.True(t, u.NotifyReplies)
	tok := notify.UnsubscribeToken(e.cfg.SessionSecret, u.ID)

	w := e.do(http.MethodGet, "/unsubscribe?token="+tok, nil)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "default-src 'self'", w.Header().Get("Content-Security-Policy"))
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assert.True(t, strings.HasPrefix(w.Header().Get("Content-Type"), "text/html"))
	assert.Contains(t, w.Body.String(), "已退订")
	got, err := e.store.GetUser(context.Background(), u.ID)
	require.NoError(t, err)
	assert.False(t, got.NotifyReplies)

	// 重新打开后，POST（一键退订，无 Origin、表单体）同样生效
	require.NoError(t, e.store.SetNotifyReplies(context.Background(), u.ID, true))
	req := httptest.NewRequest(http.MethodPost, "/unsubscribe?token="+tok, strings.NewReader("List-Unsubscribe=One-Click"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)
	got, _ = e.store.GetUser(context.Background(), u.ID)
	assert.False(t, got.NotifyReplies)
}

func TestUnsubscribe_BadToken(t *testing.T) {
	e := newTestEnv(t)
	for _, tok := range []string{"", "garbage", notify.UnsubscribeToken([]byte(strings.Repeat("x", 32)), 1)} {
		w := e.do(http.MethodGet, "/unsubscribe?token="+tok, nil)
		assert.Equal(t, http.StatusBadRequest, w.Code, tok)
		assert.Equal(t, "default-src 'self'", w.Header().Get("Content-Security-Policy"))
		assert.Contains(t, w.Body.String(), "无效")
	}
}

func TestUnsubscribe_UnknownUserIsStill200(t *testing.T) {
	e := newTestEnv(t)
	tok := notify.UnsubscribeToken(e.cfg.SessionSecret, 424242)
	w := e.do(http.MethodGet, "/unsubscribe?token="+tok, nil)
	assert.Equal(t, http.StatusOK, w.Code, "不暴露用户是否存在")
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/httpapi/ -run TestUnsubscribe`
Expected: 404（路由不存在）

- [ ] **Step 3: 实现**

`internal/httpapi/handlers_unsubscribe.go`：

```go
package httpapi

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/notify"
)

const unsubscribePage = `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>%s</title></head>
<body style="font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Helvetica,Arial,sans-serif;max-width:520px;margin:80px auto;padding:0 16px;color:#24292f;">
<h1 style="font-size:20px;">%s</h1><p style="color:#57606a;">%s</p></body></html>`

func unsubscribeHTML(c *gin.Context, status int, title, desc string) {
	c.Header("Content-Security-Policy", "default-src 'self'")
	c.Header("Cache-Control", "no-store")
	c.Data(status, "text/html; charset=utf-8", []byte(fmtPage(title, desc)))
}

func fmtPage(title, desc string) string {
	// 只插入常量文案，无用户输入，不需要转义
	return fmt.Sprintf(unsubscribePage, title, title, desc)
}

// unsubscribe 处理邮件里的退订链接：GET 给人点，POST 供 List-Unsubscribe-Post 一键退订。
// 不做 Origin 校验（来源是邮件客户端），效果只有 notify_replies = false。
func unsubscribe(d Deps) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, err := notify.ParseUnsubscribeToken(d.Cfg.SessionSecret, c.Query("token"))
		if err != nil {
			unsubscribeHTML(c, http.StatusBadRequest, "退订链接无效", "链接可能不完整或已被篡改。你也可以在评论区的通知开关中关闭回复通知。")
			return
		}
		if err := d.Store.SetNotifyReplies(c.Request.Context(), id, false); err != nil && !errors.Is(err, apperr.ErrNotFound) {
			writeError(c, err)
			return
		}
		unsubscribeHTML(c, http.StatusOK, "已退订", "你不会再收到回复通知。如需重新开启，可在评论区的通知开关中打开。")
	}
}
```

`internal/httpapi/server.go`：在 `r.POST("/auth/logout", ...)` 之后加

```go
	// 退订链接来自邮件客户端：无 Origin，不走 CheckOrigin；GET 供人点，POST 供一键退订。
	r.GET("/unsubscribe", Timeout(requestTimeout), unsubscribe(d))
	r.POST("/unsubscribe", Timeout(requestTimeout), unsubscribe(d))
```

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/httpapi/ -run TestUnsubscribe -v`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
gofmt -l . && go vet ./... && golangci-lint run ./... && go test -race -p 1 ./...
git add internal/httpapi/handlers_unsubscribe.go internal/httpapi/handlers_unsubscribe_test.go internal/httpapi/server.go
git commit -m "feat(httpapi): /unsubscribe 退订端点"
```

---

### Task 8: `serve` 装配 worker 与 SMTP、compose mailpit、README 邮件章节

**Files:**
- Modify: `cmd/blog-comment/serve.go`, `docker-compose.yml`, `README.md`
- Test: `cmd/blog-comment/serve_test.go`（新建，只测装配辅助函数）

**Interfaces:**
- Consumes: `notify.NewSMTPSender`、`notify.NewWorker`、`notify.NewNotifier`、`comment.NewService`。
- Produces: `serve` 启动 worker；优雅退出顺序：`srv.Shutdown` → 等 worker 发完当前批（最多 `BatchTimeout`）→ 关闭连接池。`func buildNotify(cfg *config.Config, st *store.Store, log *slog.Logger) (*notify.Notifier, *notify.Worker)`。

- [ ] **Step 1: 失败测试**

`cmd/blog-comment/serve_test.go`：

```go
package main

import (
	"io"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/config"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestBuildNotify(t *testing.T) {
	st := storetest.Open(t)
	cfg := &config.Config{OwnerEmail: "o@x.com", OwnerGitHubID: 1, SiteOrigin: "https://b", PublicURL: "https://c", SessionSecret: []byte("0123456789abcdef0123456789abcdef"),
		SMTP: config.SMTP{Host: "localhost", Port: 1025, From: "x@y"}}
	n, w := buildNotify(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NotNil(t, n)
	require.NotNil(t, w)
	assert.NotPanics(t, n.Wake, "Notifier 的 Wake 已接到 worker")
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./cmd/... -run TestBuildNotify`
Expected: 编译错误 `undefined: buildNotify`

- [ ] **Step 3: 实现**

`cmd/blog-comment/serve.go`：

1. import 加 `"github.com/senshinya/blog-comment/internal/notify"`。
2. 加函数：

```go
// buildNotify 组装通知链路：SMTP 发送器 → worker → 事务内入队并在提交后唤醒 worker 的 Notifier。
func buildNotify(cfg *config.Config, st *store.Store, log *slog.Logger) (*notify.Notifier, *notify.Worker) {
	worker := notify.NewWorker(st, notify.NewSMTPSender(cfg.SMTP), log)
	notifier := notify.NewNotifier(notify.Config{
		OwnerEmail: cfg.OwnerEmail, OwnerGitHubID: cfg.OwnerGitHubID,
		SiteOrigin: cfg.SiteOrigin, PublicURL: cfg.PublicURL, Secret: cfg.SessionSecret,
	}, worker.Wake)
	return notifier, worker
}
```

3. `runServe` 里把 `svc := comment.NewService(st, comment.NopNotifier{}, cfg.OwnerGitHubID)` 改为

```go
	notifier, worker := buildNotify(cfg, st, log)
	svc := comment.NewService(st, notifier, cfg.OwnerGitHubID)
```

4. 在 `go sessionJanitor(ctx, st, log)` 旁启动 worker，并在关停时等待：

```go
	workerDone := make(chan struct{})
	go func() {
		worker.Run(ctx)
		close(workerDone)
	}()
```

把 `case <-ctx.Done():` 分支改为

```go
	case <-ctx.Done():
		log.Info("收到退出信号，开始优雅关闭")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := srv.Shutdown(shutdownCtx)
		select {
		case <-workerDone:
		case <-time.After(worker.BatchTimeout):
			log.Warn("等待 outbox worker 超时，强制退出")
		}
		return err
```

（`defer st.Close()` 在函数返回时才执行，因此连接池在 worker 结束之后关闭。）

5. `docker-compose.yml` 的 `mailpit` 服务加环境变量，让 compose 里的 app（`SMTP_USERNAME=x`）能通过 AUTH：

```yaml
  mailpit:
    image: axllent/mailpit
    environment:
      MP_SMTP_AUTH_ACCEPT_ANY: "1"
      MP_SMTP_AUTH_ALLOW_INSECURE: "1"
    ports:
      - "1025:1025"
      - "8025:8025"
```

6. `README.md`：在「环境变量」之后新增一节「邮件通知」：触发规则（§8.1 两条）、`OWNER_EMAIL` 未设时的行为、SMTP 端口与 TLS 的对应、outbox 重试退避与 dead、`/unsubscribe`、本地用 mailpit（`docker compose up -d mailpit`，Web UI `http://localhost:8025`）。在「未实现的功能」里删掉邮件通知条目。

- [ ] **Step 4: 跑测试与构建**

Run: `go build ./... && go test ./cmd/... -run TestBuildNotify -v && ruby -ryaml -e 'YAML.load_file("docker-compose.yml"); puts "yaml ok"'`
Expected: PASS / `yaml ok`

- [ ] **Step 5: 冒烟（无 SMTP 服务器也能做）**

```bash
go build -o bin/blog-comment ./cmd/blog-comment
DATABASE_URL="postgres://$USER@localhost:5432/blog_comment?sslmode=disable" ./bin/blog-comment migrate
ENV=development SITE_ORIGIN=http://localhost:8080 PUBLIC_URL=http://localhost:8080 GITHUB_CLIENT_ID=dummy GITHUB_CLIENT_SECRET=dummy \
SESSION_SECRET=0123456789abcdef0123456789abcdef OWNER_GITHUB_ID=1 OWNER_EMAIL=owner@example.com \
SMTP_HOST=127.0.0.1 SMTP_PORT=2525 SMTP_USERNAME=x SMTP_PASSWORD=x SMTP_FROM=noreply@example.com \
DATABASE_URL="postgres://$USER@localhost:5432/blog_comment?sslmode=disable" ./bin/blog-comment serve &
sleep 1; curl -s localhost:8080/healthz; echo
# 手工造一条待发邮件，观察 worker 5 秒内尝试连接 127.0.0.1:2525 失败并打 warn、next_attempt_at 推后 1 分钟：
/opt/homebrew/opt/postgresql@17/bin/psql -h localhost -d blog_comment -c "INSERT INTO email_outbox (to_email, subject, body_text, body_html, kind) VALUES ('a@example.com','s','t','<p>h</p>','reply')"
sleep 7
/opt/homebrew/opt/postgresql@17/bin/psql -h localhost -d blog_comment -Atc "SELECT status, attempts, last_error IS NOT NULL, next_attempt_at > now() FROM email_outbox ORDER BY id DESC LIMIT 1"
# 期望: pending|1|t|t
kill -INT %1; wait
/opt/homebrew/opt/postgresql@17/bin/psql -h localhost -d blog_comment -c "DELETE FROM email_outbox"
```

把输出贴进报告；确认日志里没有出现邮箱以外的敏感值（不应出现 SESSION_SECRET / SMTP_PASSWORD）。

- [ ] **Step 6: 提交**

```bash
gofmt -l . && go vet ./... && golangci-lint run ./... && go test -race -p 1 ./...
git add cmd/blog-comment/serve.go cmd/blog-comment/serve_test.go docker-compose.yml README.md
git commit -m "feat(serve): 装配邮件 worker 与 SMTP；compose mailpit 认证；README 邮件章节"
```

---

### Task 9: store — 导入与 rerender 需要的 SQL

**Files:**
- Modify: `internal/store/users.go`（`UpsertUserFromImport`）、`internal/store/comments.go`（`InsertCommentParams.EditedAt`、`InsertCommentIfAbsent`、`GetCommentByNodeID`、`ListCommentsAfter`、`UpdateCommentHTML`）、`internal/store/reactions.go`（`InsertReactionIfAbsent`）
- Test: `internal/store/import_test.go`

**Interfaces:**
- Produces:
  ```go
  type ImportUserParams struct { GitHubID int64; Login, Name, AvatarURL string; Email, EmailSource *string }
  func (s *Store) UpsertUserFromImport(ctx, p ImportUserParams) (*User, bool, error)   // bool: 是否新建；email_source 已是 oauth 时不改邮箱
  // InsertCommentParams 新增字段 EditedAt *time.Time
  func (s *Store) InsertCommentIfAbsent(ctx, p InsertCommentParams) (*Comment, bool, error) // 按 github_node_id 幂等；p.GitHubNodeID 必须非 nil
  func (s *Store) GetCommentByNodeID(ctx, nodeID string) (*Comment, error)
  func (s *Store) ListCommentsAfter(ctx, afterID int64, limit int) ([]Comment, error)      // id 升序，含已删除
  func (s *Store) UpdateCommentHTML(ctx, id int64, bodyHTML string) error                  // 不改 edited_at
  func (s *Store) InsertReactionIfAbsent(ctx, userID int64, t Target, emoji string, createdAt time.Time) (bool, error)
  ```

- [ ] **Step 1: 失败测试**

`internal/store/import_test.go`：

```go
package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestUpsertUserFromImport_EmailPriority(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()

	u, created, err := s.UpsertUserFromImport(ctx, store.ImportUserParams{GitHubID: 1, Login: "a", Name: "A", AvatarURL: "av", Email: ptr("a@commit.com"), EmailSource: ptr("commit")})
	require.NoError(t, err)
	assert.True(t, created)
	assert.Equal(t, "a@commit.com", *u.Email)
	assert.Equal(t, "commit", *u.EmailSource)

	// 再导入：没有邮箱 → 保留；有更高优先级（public_profile）→ 覆盖
	u, created, err = s.UpsertUserFromImport(ctx, store.ImportUserParams{GitHubID: 1, Login: "a2", Name: "A2", AvatarURL: "av2"})
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, "a2", u.Login)
	assert.Equal(t, "a@commit.com", *u.Email)
	u, _, err = s.UpsertUserFromImport(ctx, store.ImportUserParams{GitHubID: 1, Login: "a", AvatarURL: "av", Email: ptr("a@public.com"), EmailSource: ptr("public_profile")})
	require.NoError(t, err)
	assert.Equal(t, "a@public.com", *u.Email)
	assert.Equal(t, "public_profile", *u.EmailSource)

	// 已经 oauth 的用户：导入不覆盖邮箱，但刷新资料
	o, err := s.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: 2, Login: "b", AvatarURL: "av", Email: ptr("b@oauth.com")})
	require.NoError(t, err)
	o2, created, err := s.UpsertUserFromImport(ctx, store.ImportUserParams{GitHubID: 2, Login: "b-new", AvatarURL: "av", Email: ptr("b@commit.com"), EmailSource: ptr("commit")})
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, o.ID, o2.ID)
	assert.Equal(t, "b-new", o2.Login)
	assert.Equal(t, "b@oauth.com", *o2.Email)
	assert.Equal(t, "oauth", *o2.EmailSource)
}

func TestInsertCommentIfAbsent_AndNodeLookup(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 1)
	pg := mkPage(t, s, "/p")
	created := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	edited := created.Add(time.Hour)
	p := store.InsertCommentParams{PageID: pg.ID, UserID: u.ID, BodyMD: "x", BodyHTML: "<p>x</p>", CreatedAt: &created, EditedAt: &edited, GitHubNodeID: ptr("DC_node1")}

	c, inserted, err := s.InsertCommentIfAbsent(ctx, p)
	require.NoError(t, err)
	assert.True(t, inserted)
	assert.True(t, c.CreatedAt.Equal(created))
	require.NotNil(t, c.EditedAt)
	assert.True(t, c.EditedAt.Equal(edited))

	again, inserted, err := s.InsertCommentIfAbsent(ctx, p)
	require.NoError(t, err)
	assert.False(t, inserted)
	assert.Equal(t, c.ID, again.ID)

	got, err := s.GetCommentByNodeID(ctx, "DC_node1")
	require.NoError(t, err)
	assert.Equal(t, c.ID, got.ID)
	_, err = s.GetCommentByNodeID(ctx, "nope")
	assert.ErrorIs(t, err, apperr.ErrNotFound)

	// 普通 InsertComment 仍可不传 EditedAt
	c2, err := s.InsertComment(ctx, store.InsertCommentParams{PageID: pg.ID, UserID: u.ID, BodyMD: "y", BodyHTML: "y"})
	require.NoError(t, err)
	assert.Nil(t, c2.EditedAt)
}

func TestListCommentsAfter_AndUpdateHTML(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 1)
	pg := mkPage(t, s, "/p")
	var ids []int64
	for i := 0; i < 5; i++ {
		c, err := s.InsertComment(ctx, store.InsertCommentParams{PageID: pg.ID, UserID: u.ID, BodyMD: "m", BodyHTML: "old"})
		require.NoError(t, err)
		ids = append(ids, c.ID)
	}
	require.NoError(t, s.SoftDeleteComment(ctx, ids[2]))

	page1, err := s.ListCommentsAfter(ctx, 0, 2)
	require.NoError(t, err)
	require.Len(t, page1, 2)
	assert.Equal(t, ids[0], page1[0].ID)
	page2, err := s.ListCommentsAfter(ctx, page1[1].ID, 10)
	require.NoError(t, err)
	require.Len(t, page2, 3, "含已删除")
	assert.Equal(t, ids[2], page2[0].ID)

	require.NoError(t, s.UpdateCommentHTML(ctx, ids[0], "new"))
	c, err := s.GetComment(ctx, ids[0])
	require.NoError(t, err)
	assert.Equal(t, "new", c.BodyHTML)
	assert.Nil(t, c.EditedAt, "rerender 不算编辑")
	assert.ErrorIs(t, s.UpdateCommentHTML(ctx, 9999, "x"), apperr.ErrNotFound)
}

func TestInsertReactionIfAbsent(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 1)
	pg := mkPage(t, s, "/p")
	at := time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)
	ok, err := s.InsertReactionIfAbsent(ctx, u.ID, store.Target{Type: store.TargetPage, ID: pg.ID}, "heart", at)
	require.NoError(t, err)
	assert.True(t, ok)
	ok, err = s.InsertReactionIfAbsent(ctx, u.ID, store.Target{Type: store.TargetPage, ID: pg.ID}, "heart", at)
	require.NoError(t, err)
	assert.False(t, ok)
	var created time.Time
	require.NoError(t, s.QueryRow(ctx, `SELECT created_at FROM reactions WHERE user_id = $1`, u.ID).Scan(&created))
	assert.True(t, created.Equal(at))
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/store/ -run 'TestUpsertUserFromImport|TestInsertCommentIfAbsent|TestListCommentsAfter|TestInsertReactionIfAbsent'`
Expected: 编译错误

- [ ] **Step 3: 实现**

`internal/store/users.go` 追加：

```go
type ImportUserParams struct {
	GitHubID    int64
	Login       string
	Name        string
	AvatarURL   string
	Email       *string // 导入器解析到的邮箱；nil 表示没解析到
	EmailSource *string // public_profile / commit；与 Email 同时为 nil 或同时非 nil
}

// UpsertUserFromImport 导入器用：刷新资料；邮箱只在现有来源不是 oauth 且新值非空时写入。
// 第二个返回值表示是否新建了用户。
func (s *Store) UpsertUserFromImport(ctx context.Context, p ImportUserParams) (*User, bool, error) {
	var u User
	var inserted bool
	err := s.db.QueryRow(ctx, `
		INSERT INTO users (github_id, login, name, avatar_url, email, email_source)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (github_id) DO UPDATE SET
			login        = EXCLUDED.login,
			name         = EXCLUDED.name,
			avatar_url   = EXCLUDED.avatar_url,
			email        = CASE WHEN users.email_source = 'oauth' THEN users.email
			                    WHEN EXCLUDED.email IS NOT NULL THEN EXCLUDED.email
			                    ELSE users.email END,
			email_source = CASE WHEN users.email_source = 'oauth' THEN users.email_source
			                    WHEN EXCLUDED.email IS NOT NULL THEN EXCLUDED.email_source
			                    ELSE users.email_source END,
			updated_at   = now()
		RETURNING `+userCols("users")+`, (xmax = 0) AS inserted`,
		p.GitHubID, p.Login, p.Name, p.AvatarURL, p.Email, p.EmailSource,
	).Scan(append(u.scanDests(), &inserted)...)
	if err != nil {
		return nil, false, err
	}
	return &u, inserted, nil
}
```

`internal/store/comments.go`：

1. `InsertCommentParams` 加 `EditedAt *time.Time // 仅导入器使用（lastEditedAt）`，`InsertComment` 的 SQL 改为

```go
	return scanComment(s.db.QueryRow(ctx, `
		INSERT INTO comments (page_id, parent_id, user_id, depth, body_md, body_html, created_at, github_node_id, edited_at)
		VALUES ($1, $2, $3, $4, $5, $6, COALESCE($7::timestamptz, now()), $8, $9)
		RETURNING `+commentCols("comments"),
		p.PageID, p.ParentID, p.UserID, p.Depth, p.BodyMD, p.BodyHTML, p.CreatedAt, p.GitHubNodeID, p.EditedAt))
```

2. 追加：

```go
// InsertCommentIfAbsent 按 github_node_id 幂等插入；已存在时返回现有行与 false。
func (s *Store) InsertCommentIfAbsent(ctx context.Context, p InsertCommentParams) (*Comment, bool, error) {
	if p.GitHubNodeID == nil {
		return nil, false, errors.New("InsertCommentIfAbsent 需要 GitHubNodeID")
	}
	c, err := scanComment(s.db.QueryRow(ctx, `
		INSERT INTO comments (page_id, parent_id, user_id, depth, body_md, body_html, created_at, github_node_id, edited_at)
		VALUES ($1, $2, $3, $4, $5, $6, COALESCE($7::timestamptz, now()), $8, $9)
		ON CONFLICT (github_node_id) DO NOTHING
		RETURNING `+commentCols("comments"),
		p.PageID, p.ParentID, p.UserID, p.Depth, p.BodyMD, p.BodyHTML, p.CreatedAt, p.GitHubNodeID, p.EditedAt))
	if err == nil {
		return c, true, nil
	}
	if !errors.Is(err, apperr.ErrNotFound) {
		return nil, false, err
	}
	existing, err := s.GetCommentByNodeID(ctx, *p.GitHubNodeID)
	if err != nil {
		return nil, false, err
	}
	return existing, false, nil
}

func (s *Store) GetCommentByNodeID(ctx context.Context, nodeID string) (*Comment, error) {
	return scanComment(s.db.QueryRow(ctx, `SELECT `+commentCols("c")+` FROM comments c WHERE c.github_node_id = $1`, nodeID))
}

// ListCommentsAfter 按 id 升序分页读全部评论（含已删除），供 rerender 用。
func (s *Store) ListCommentsAfter(ctx context.Context, afterID int64, limit int) ([]Comment, error) {
	rows, err := s.db.Query(ctx, `SELECT `+commentCols("c")+` FROM comments c WHERE c.id > $1 ORDER BY c.id LIMIT $2`, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Comment
	for rows.Next() {
		var c Comment
		if err := rows.Scan(c.scanDests()...); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// UpdateCommentHTML 只改 body_html，不碰 edited_at（重渲染不是编辑）。
func (s *Store) UpdateCommentHTML(ctx context.Context, id int64, bodyHTML string) error {
	tag, err := s.db.Exec(ctx, `UPDATE comments SET body_html = $2 WHERE id = $1`, id, bodyHTML)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return apperr.ErrNotFound
	}
	return nil
}
```

`internal/store/reactions.go` 追加（import 加 `"time"`）：

```go
// InsertReactionIfAbsent 导入器用：带原始时间写入，已存在返回 false。
func (s *Store) InsertReactionIfAbsent(ctx context.Context, userID int64, t Target, emoji string, createdAt time.Time) (bool, error) {
	tag, err := s.db.Exec(ctx, `
		INSERT INTO reactions (user_id, target_type, target_id, emoji, created_at) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT DO NOTHING`, userID, string(t.Type), t.ID, emoji, createdAt)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/store/ -v -run 'TestUpsertUserFromImport|TestInsertCommentIfAbsent|TestListCommentsAfter|TestInsertReactionIfAbsent'`
Expected: PASS；顺带跑 `go test ./internal/store/ ./internal/comment/` 确认 `InsertComment` 改动没有影响既有测试。

- [ ] **Step 5: 提交**

```bash
gofmt -l . && go vet ./... && golangci-lint run ./... && go test -race -p 1 ./...
git add internal/store/users.go internal/store/comments.go internal/store/reactions.go internal/store/import_test.go
git commit -m "feat(store): 导入与 rerender 所需的幂等写入与分页读取"
```

---

### Task 10: importer — GraphQL 客户端与映射规则

**Files:**
- Create: `internal/importer/graphql.go`, `internal/importer/mapping.go`
- Test: `internal/importer/graphql_test.go`, `internal/importer/mapping_test.go`

**Interfaces:**
- Consumes: `comment.NormalizeKey`、`comment.ValidEmoji`。
- Produces:
  ```go
  type GraphQLClient struct { Endpoint, Token string; HTTP *http.Client }
  func (c *GraphQLClient) Do(ctx, operation, query string, vars map[string]any, out any) error // 非 200 或 errors 非空 → error
  func MapTitle(category, title string) (key string, ok bool)   // Memos: memo/<id> → /memos/<id>；其他: 以 / 开头的 pathname
  func MapReaction(content string) (emoji string, ok bool)
  const GhostGitHubID int64 = 10137; const GhostLogin = "ghost"; const GhostAvatarURL = "https://avatars.githubusercontent.com/u/10137"
  ```

- [ ] **Step 1: 失败测试**

`internal/importer/graphql_test.go`：

```go
package importer_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/importer"
)

func TestGraphQLClient_Do(t *testing.T) {
	var seen struct {
		auth, ct, op string
		vars         map[string]any
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.auth = r.Header.Get("Authorization")
		seen.ct = r.Header.Get("Content-Type")
		var body struct {
			Query         string         `json:"query"`
			Variables     map[string]any `json:"variables"`
			OperationName string         `json:"operationName"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		seen.op, seen.vars = body.OperationName, body.Variables
		switch body.OperationName {
		case "Ok":
			_, _ = w.Write([]byte(`{"data":{"viewer":{"login":"me"}}}`))
		case "GqlErr":
			_, _ = w.Write([]byte(`{"data":null,"errors":[{"message":"Could not resolve"},{"message":"second"}]}`))
		default:
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("nope"))
		}
	}))
	defer srv.Close()
	c := &importer.GraphQLClient{Endpoint: srv.URL, Token: "tok", HTTP: srv.Client()}

	var out struct {
		Viewer struct{ Login string } `json:"viewer"`
	}
	require.NoError(t, c.Do(context.Background(), "Ok", "query Ok { viewer { login } }", map[string]any{"a": 1}, &out))
	assert.Equal(t, "me", out.Viewer.Login)
	assert.Equal(t, "Bearer tok", seen.auth)
	assert.Equal(t, "application/json", seen.ct)
	assert.Equal(t, "Ok", seen.op)
	assert.Equal(t, float64(1), seen.vars["a"])

	err := c.Do(context.Background(), "GqlErr", "q", nil, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Could not resolve")
	assert.Contains(t, err.Error(), "second")

	err = c.Do(context.Background(), "Boom", "q", nil, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "502")
}
```

`internal/importer/mapping_test.go`：

```go
package importer_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/senshinya/blog-comment/internal/importer"
)

func TestMapTitle(t *testing.T) {
	cases := []struct {
		category, title, want string
		ok                    bool
	}{
		{"Announcements", "/posts/hello", "/posts/hello", true},
		{"Announcements", "/posts/hello/", "/posts/hello", true},
		{"Announcements", "  /a//b?x=1#h ", "/a/b", true},
		{"Announcements", "/", "/", true},
		{"Announcements", "posts/hello", "", false},
		{"Announcements", "memo/12", "", false},
		{"Announcements", "Some random title", "", false},
		{"Memos", "memo/12", "/memos/12", true},
		{"Memos", "memo/abc-DEF", "/memos/abc-DEF", true},
		{"Memos", "memo/", "", false},
		{"Memos", "memo/a/b", "", false},
		{"Memos", "/memos/12", "", false},
		{"Memos", "12", "", false},
	}
	for _, tc := range cases {
		got, ok := importer.MapTitle(tc.category, tc.title)
		assert.Equal(t, tc.ok, ok, "%s %q", tc.category, tc.title)
		assert.Equal(t, tc.want, got, "%s %q", tc.category, tc.title)
	}
}

func TestMapReaction(t *testing.T) {
	want := map[string]string{
		"THUMBS_UP": "+1", "THUMBS_DOWN": "-1", "LAUGH": "laugh", "HOORAY": "hooray",
		"CONFUSED": "confused", "HEART": "heart", "ROCKET": "rocket", "EYES": "eyes",
	}
	for in, out := range want {
		got, ok := importer.MapReaction(in)
		assert.True(t, ok, in)
		assert.Equal(t, out, got)
	}
	_, ok := importer.MapReaction("PARTY")
	assert.False(t, ok)
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/importer/`
Expected: 编译错误（包不存在）

- [ ] **Step 3: 实现**

`internal/importer/graphql.go`：

```go
// Package importer 把 giscus 使用的 GitHub Discussions 导入本服务（设计文档 §9）。
package importer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// GraphQLClient 用 net/http 直接调 GitHub GraphQL，不引客户端库。
type GraphQLClient struct {
	Endpoint string // 默认 https://api.github.com/graphql；测试指向 httptest
	Token    string
	HTTP     *http.Client
}

type gqlRequest struct {
	Query         string         `json:"query"`
	Variables     map[string]any `json:"variables,omitempty"`
	OperationName string         `json:"operationName,omitempty"`
}

type gqlResponse struct {
	Data   json.RawMessage `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

// Do 发送一个查询并把 data 解码进 out。HTTP 非 200 或返回 errors 都视为失败。
func (c *GraphQLClient) Do(ctx context.Context, operation, query string, vars map[string]any, out any) error {
	body, err := json.Marshal(gqlRequest{Query: query, Variables: vars, OperationName: operation})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("GraphQL %s: %w", operation, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("GraphQL %s: 读响应: %w", operation, err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GraphQL %s: HTTP %d: %s", operation, resp.StatusCode, truncate(string(raw), 200))
	}
	var gr gqlResponse
	if err := json.Unmarshal(raw, &gr); err != nil {
		return fmt.Errorf("GraphQL %s: 解析响应: %w", operation, err)
	}
	if len(gr.Errors) > 0 {
		msgs := make([]string, len(gr.Errors))
		for i, e := range gr.Errors {
			msgs[i] = e.Message
		}
		return fmt.Errorf("GraphQL %s: %s", operation, strings.Join(msgs, "; "))
	}
	if out == nil {
		return nil
	}
	if len(gr.Data) == 0 || string(gr.Data) == "null" {
		return errors.New("GraphQL " + operation + ": 响应没有 data")
	}
	return json.Unmarshal(gr.Data, out)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// pageInfo 是所有分页连接共用的游标信息。
type pageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}
```

`internal/importer/mapping.go`：

```go
package importer

import (
	"regexp"
	"strings"

	"github.com/senshinya/blog-comment/internal/comment"
)

const (
	GhostGitHubID  int64 = 10137
	GhostLogin           = "ghost"
	GhostAvatarURL       = "https://avatars.githubusercontent.com/u/10137"

	categoryMemos = "Memos"
)

var memoTitle = regexp.MustCompile(`^memo/([^/\s]+)$`)

// MapTitle 把 Discussion 标题映射为 page.key：
// 分类 Memos 用 giscus 的 specific 映射 `memo/<id>` → `/memos/<id>`；其他分类用 pathname 映射，
// 标题必须以 / 开头，并按 §3.7 规范化。不符合返回 ok=false。
func MapTitle(category, title string) (string, bool) {
	title = strings.TrimSpace(title)
	var raw string
	if category == categoryMemos {
		m := memoTitle.FindStringSubmatch(title)
		if m == nil {
			return "", false
		}
		raw = "/memos/" + m[1]
	} else {
		if !strings.HasPrefix(title, "/") {
			return "", false
		}
		raw = title
	}
	key, err := comment.NormalizeKey(raw)
	if err != nil {
		return "", false
	}
	return key, true
}

var reactionNames = map[string]string{
	"THUMBS_UP": "+1", "THUMBS_DOWN": "-1", "LAUGH": "laugh", "HOORAY": "hooray",
	"CONFUSED": "confused", "HEART": "heart", "ROCKET": "rocket", "EYES": "eyes",
}

// MapReaction 把 GitHub ReactionContent 枚举换成本服务的 emoji 名。
func MapReaction(content string) (string, bool) {
	e, ok := reactionNames[content]
	return e, ok && comment.ValidEmoji(e)
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/importer/ -v`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
gofmt -l . && go vet ./... && golangci-lint run ./...
git add internal/importer/graphql.go internal/importer/mapping.go internal/importer/graphql_test.go internal/importer/mapping_test.go
git commit -m "feat(importer): GraphQL 客户端与标题/reaction 映射"
```

---

### Task 11: importer — 邮箱三级解析

**Files:**
- Create: `internal/importer/emails.go`
- Test: `internal/importer/emails_test.go`

**Interfaces:**
- Produces:
  ```go
  type ghUser struct { ID string; DatabaseID int64; Login string; Name *string; AvatarURL string; Email string }  // GraphQL 的 User 片段（json tag 见实现）
  type resolvedEmail struct { Email, Source *string }
  type emailResolver struct{ /* gql, cache */ }
  func newEmailResolver(gql *GraphQLClient, log *slog.Logger) *emailResolver
  func (r *emailResolver) Resolve(ctx, u ghUser) resolvedEmail   // 每个 login 只查一次；GraphQL 出错时 warn 并当作未解析
  const userFragment = `fragment UserFields on User { id databaseId login name avatarUrl email }`
  const queryCommitEmails = `...`
  ```

- [ ] **Step 1: 失败测试**

`internal/importer/emails_test.go`：

```go
package importer

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// commitEmailsServer 回放 CommitEmails 查询：login → 各仓库各 commit 的 author.email 列表。
func commitEmailsServer(t *testing.T, data map[string][][]string, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req gqlRequest
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		assert.Equal(t, "CommitEmails", req.OperationName)
		login, _ := req.Variables["login"].(string)
		repos, ok := data[login]
		if !ok {
			_, _ = w.Write([]byte(`{"data":null,"errors":[{"message":"Could not resolve to a User"}]}`))
			return
		}
		type commit struct {
			Author struct {
				Email string `json:"email"`
			} `json:"author"`
		}
		type repo struct {
			DefaultBranchRef *struct {
				Target struct {
					History struct {
						Nodes []commit `json:"nodes"`
					} `json:"history"`
				} `json:"target"`
			} `json:"defaultBranchRef"`
		}
		var nodes []repo
		for _, emails := range repos {
			var rp repo
			if emails != nil { // nil 表示空仓库（没有默认分支）
				rp.DefaultBranchRef = &struct {
					Target struct {
						History struct {
							Nodes []commit `json:"nodes"`
						} `json:"history"`
					} `json:"target"`
				}{}
				for _, e := range emails {
					var c commit
					c.Author.Email = e
					rp.DefaultBranchRef.Target.History.Nodes = append(rp.DefaultBranchRef.Target.History.Nodes, c)
				}
			}
			nodes = append(nodes, rp)
		}
		resp := map[string]any{"data": map[string]any{"user": map[string]any{"repositories": map[string]any{"nodes": nodes}}}}
		assert.NoError(t, json.NewEncoder(w).Encode(resp))
	}))
}

func TestEmailResolver(t *testing.T) {
	var calls atomic.Int32
	srv := commitEmailsServer(t, map[string][][]string{
		"alice": {{"a@x.com", "a@x.com", "1@users.noreply.github.com"}, {"b@x.com", "a@x.com"}, nil},
		"bob":   {{"", "2@users.noreply.github.com"}},
		"carol": {},
		"tie":   {{"z@x.com", "a@x.com"}},
	}, &calls)
	defer srv.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	r := newEmailResolver(&GraphQLClient{Endpoint: srv.URL, Token: "t", HTTP: srv.Client()}, log)
	ctx := context.Background()

	// 1. 公开邮箱优先，不打 GraphQL
	got := r.Resolve(ctx, ghUser{ID: "U1", Login: "pub", Email: "pub@x.com"})
	assert.Equal(t, "pub@x.com", *got.Email)
	assert.Equal(t, "public_profile", *got.Source)
	assert.Equal(t, int32(0), calls.Load())

	// 2. commit 众数
	got = r.Resolve(ctx, ghUser{ID: "U2", Login: "alice"})
	assert.Equal(t, "a@x.com", *got.Email)
	assert.Equal(t, "commit", *got.Source)
	assert.Equal(t, int32(1), calls.Load())

	// 缓存：同一 login 再查不打请求
	got = r.Resolve(ctx, ghUser{ID: "U2", Login: "alice"})
	assert.Equal(t, "a@x.com", *got.Email)
	assert.Equal(t, int32(1), calls.Load())

	// 3. 只有空/noreply → 未解析
	got = r.Resolve(ctx, ghUser{ID: "U3", Login: "bob"})
	assert.Nil(t, got.Email)
	assert.Nil(t, got.Source)

	// 没仓库 → 未解析
	got = r.Resolve(ctx, ghUser{ID: "U4", Login: "carol"})
	assert.Nil(t, got.Email)

	// 平局取字典序最小，结果确定
	got = r.Resolve(ctx, ghUser{ID: "U5", Login: "tie"})
	assert.Equal(t, "a@x.com", *got.Email)

	// GraphQL 出错 → 未解析，不 panic
	got = r.Resolve(ctx, ghUser{ID: "U6", Login: "ghost-like"})
	assert.Nil(t, got.Email)
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/importer/ -run TestEmailResolver`
Expected: 编译错误 `undefined: newEmailResolver`

- [ ] **Step 3: 实现**

`internal/importer/emails.go`：

```go
package importer

import (
	"context"
	"log/slog"
	"sort"
	"strings"
)

// ghUser 是 GraphQL 里 `... on User { id databaseId login name avatarUrl email }` 的投影。
type ghUser struct {
	ID         string  `json:"id"`         // node ID，供 commit 查询的 author.id 过滤
	DatabaseID int64   `json:"databaseId"` // 即 github_id
	Login      string  `json:"login"`
	Name       *string `json:"name"`
	AvatarURL  string  `json:"avatarUrl"`
	Email      string  `json:"email"` // 公开邮箱，可能为空串
}

const userFragment = `fragment UserFields on User { id databaseId login name avatarUrl email }`

const queryCommitEmails = `
query CommitEmails($login: String!, $id: ID!) {
  user(login: $login) {
    repositories(first: 10, orderBy: {field: PUSHED_AT, direction: DESC}, ownerAffiliations: OWNER, isFork: false) {
      nodes {
        defaultBranchRef {
          target {
            ... on Commit {
              history(first: 30, author: {id: $id}) {
                nodes { author { email } }
              }
            }
          }
        }
      }
    }
  }
}`

type resolvedEmail struct {
	Email  *string
	Source *string
}

type emailResolver struct {
	gql   *GraphQLClient
	log   *slog.Logger
	cache map[string]resolvedEmail // login → 结果
}

func newEmailResolver(gql *GraphQLClient, log *slog.Logger) *emailResolver {
	return &emailResolver{gql: gql, log: log, cache: map[string]resolvedEmail{}}
}

// Resolve 按 §9.3 三级解析邮箱；每个 login 只解析一次。
func (r *emailResolver) Resolve(ctx context.Context, u ghUser) resolvedEmail {
	if got, ok := r.cache[u.Login]; ok {
		return got
	}
	res := r.resolve(ctx, u)
	r.cache[u.Login] = res
	return res
}

func (r *emailResolver) resolve(ctx context.Context, u ghUser) resolvedEmail {
	if e := strings.TrimSpace(u.Email); e != "" {
		return resolvedEmail{Email: &e, Source: strPtr("public_profile")}
	}
	var out struct {
		User *struct {
			Repositories struct {
				Nodes []struct {
					DefaultBranchRef *struct {
						Target struct {
							History struct {
								Nodes []struct {
									Author struct {
										Email string `json:"email"`
									} `json:"author"`
								} `json:"nodes"`
							} `json:"history"`
						} `json:"target"`
					} `json:"defaultBranchRef"`
				} `json:"nodes"`
			} `json:"repositories"`
		} `json:"user"`
	}
	err := r.gql.Do(ctx, "CommitEmails", queryCommitEmails, map[string]any{"login": u.Login, "id": u.ID}, &out)
	if err != nil {
		r.log.Warn("解析 commit 邮箱失败，跳过", "login", u.Login, "err", err)
		return resolvedEmail{}
	}
	if out.User == nil {
		return resolvedEmail{}
	}
	counts := map[string]int{}
	for _, repo := range out.User.Repositories.Nodes {
		if repo.DefaultBranchRef == nil {
			continue
		}
		for _, c := range repo.DefaultBranchRef.Target.History.Nodes {
			e := strings.ToLower(strings.TrimSpace(c.Author.Email))
			if e == "" || strings.HasSuffix(e, "@users.noreply.github.com") {
				continue
			}
			counts[e]++
		}
	}
	if len(counts) == 0 {
		return resolvedEmail{}
	}
	emails := make([]string, 0, len(counts))
	for e := range counts {
		emails = append(emails, e)
	}
	sort.Slice(emails, func(i, j int) bool {
		if counts[emails[i]] != counts[emails[j]] {
			return counts[emails[i]] > counts[emails[j]]
		}
		return emails[i] < emails[j]
	})
	return resolvedEmail{Email: &emails[0], Source: strPtr("commit")}
}

func strPtr(s string) *string { return &s }
```

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/importer/ -run TestEmailResolver -v`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
gofmt -l . && go vet ./... && golangci-lint run ./...
git add internal/importer/emails.go internal/importer/emails_test.go
git commit -m "feat(importer): 邮箱三级解析（公开邮箱 → commit 众数 → 无）"
```

---

### Task 12: importer — 抓 `og:title`

**Files:**
- Create: `internal/importer/ogtitle.go`
- Test: `internal/importer/ogtitle_test.go`

**Interfaces:**
- Produces: `func FetchOGTitle(ctx context.Context, client *http.Client, pageURL string) string` — 任何失败返回空串。

- [ ] **Step 1: 失败测试**

`internal/importer/ogtitle_test.go`：

```go
package importer_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/senshinya/blog-comment/internal/importer"
)

func TestFetchOGTitle(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a":
			_, _ = w.Write([]byte(`<html><head><meta property="og:title" content="你好 &amp; 世界" /></head></html>`))
		case "/b":
			_, _ = w.Write([]byte(`<html><head><meta content='Reversed' property='og:title'></head></html>`))
		case "/c":
			_, _ = w.Write([]byte(`<html><head><title>no og</title></head></html>`))
		case "/big":
			_, _ = w.Write([]byte(strings.Repeat("x", 300<<10) + `<meta property="og:title" content="too late">`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	assert.Equal(t, "你好 & 世界", importer.FetchOGTitle(ctx, srv.Client(), srv.URL+"/a"))
	assert.Equal(t, "Reversed", importer.FetchOGTitle(ctx, srv.Client(), srv.URL+"/b"))
	assert.Equal(t, "", importer.FetchOGTitle(ctx, srv.Client(), srv.URL+"/c"))
	assert.Equal(t, "", importer.FetchOGTitle(ctx, srv.Client(), srv.URL+"/missing"))
	assert.Equal(t, "", importer.FetchOGTitle(ctx, srv.Client(), srv.URL+"/big"), "只读前 256KB")
	assert.Equal(t, "", importer.FetchOGTitle(ctx, srv.Client(), "http://127.0.0.1:1/"))
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/importer/ -run TestFetchOGTitle`
Expected: 编译错误 `undefined: importer.FetchOGTitle`

- [ ] **Step 3: 实现**

`internal/importer/ogtitle.go`：

```go
package importer

import (
	"context"
	"html"
	"io"
	"net/http"
	"regexp"
	"strings"
)

var ogTitlePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?is)<meta[^>]+property=["']og:title["'][^>]*\scontent=["']([^"']*)["']`),
	regexp.MustCompile(`(?is)<meta[^>]+content=["']([^"']*)["'][^>]*\sproperty=["']og:title["']`),
}

const ogTitleMaxBytes = 256 << 10

// FetchOGTitle 抓取页面的 og:title；网络错误、非 200、没找到都返回空串（调用方留空标题）。
func FetchOGTitle(ctx context.Context, client *http.Client, pageURL string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", "blog-comment-importer")
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, ogTitleMaxBytes))
	if err != nil {
		return ""
	}
	for _, re := range ogTitlePatterns {
		if m := re.FindSubmatch(body); m != nil {
			return strings.TrimSpace(html.UnescapeString(string(m[1])))
		}
	}
	return ""
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/importer/ -run TestFetchOGTitle -v`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
gofmt -l . && go vet ./... && golangci-lint run ./...
git add internal/importer/ogtitle.go internal/importer/ogtitle_test.go
git commit -m "feat(importer): 抓取页面 og:title"
```

---

### Task 13: importer — `Run`：拉取、映射、幂等写入、汇总

**Files:**
- Create: `internal/importer/importer.go`, `internal/importer/queries.go`
- Test: `internal/importer/importer_test.go`

**Interfaces:**
- Consumes: Task 9 的 store 方法、Task 10–12 的函数、`markdown.Render`。
- Produces:
  ```go
  type Options struct { Repo string; Categories []string; DryRun bool; SiteOrigin string }
  type CategorySummary struct { Name string; Found, Mapped, Skipped int }
  type Summary struct { DryRun bool; Categories []CategorySummary; CommentsNew, CommentsExisting, UsersNew, EmailsPublic, EmailsCommit, EmailsNone, ReactionsNew int }
  func (s *Summary) String() string
  type Importer struct { Store *store.Store; GQL *GraphQLClient; HTTP *http.Client; Log *slog.Logger; Out io.Writer }
  func (im *Importer) Run(ctx context.Context, opts Options) (*Summary, error)
  ```

- [ ] **Step 1: 失败测试**

`internal/importer/importer_test.go`：

```go
package importer_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/importer"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

// ---- 假 GitHub：按 operationName + 变量回放 fixture ----

type userNode struct {
	Typename   string  `json:"__typename,omitempty"`
	ID         string  `json:"id"`
	DatabaseID int64   `json:"databaseId"`
	Login      string  `json:"login"`
	Name       *string `json:"name"`
	AvatarURL  string  `json:"avatarUrl"`
	Email      string  `json:"email"`
}

type commentNode struct {
	ID           string     `json:"id"`
	Body         string     `json:"body"`
	CreatedAt    time.Time  `json:"createdAt"`
	LastEditedAt *time.Time `json:"lastEditedAt"`
	Author       *userNode  `json:"author"`
}

type reactionNode struct {
	Content   string    `json:"content"`
	CreatedAt time.Time `json:"createdAt"`
	User      *userNode `json:"user"`
}

type page[T any] struct {
	PageInfo struct {
		HasNextPage bool   `json:"hasNextPage"`
		EndCursor   string `json:"endCursor"`
	} `json:"pageInfo"`
	Nodes []T `json:"nodes"`
}

func onePage[T any](nodes ...T) []page[T] {
	p := page[T]{Nodes: nodes}
	return []page[T]{p}
}

func twoPages[T any](first, second T) []page[T] {
	p1 := page[T]{Nodes: []T{first}}
	p1.PageInfo.HasNextPage, p1.PageInfo.EndCursor = true, "cur1"
	p2 := page[T]{Nodes: []T{second}}
	return []page[T]{p1, p2}
}

var (
	t0    = time.Date(2024, 3, 1, 10, 0, 0, 0, time.UTC)
	alice = &userNode{Typename: "User", ID: "U_alice", DatabaseID: 11, Login: "alice", Name: ptrS("Alice"), AvatarURL: "https://a/alice", Email: "a@x.com"}
	bob   = &userNode{Typename: "User", ID: "U_bob", DatabaseID: 12, Login: "bob", AvatarURL: "https://a/bob"}
	carol = &userNode{Typename: "User", ID: "U_carol", DatabaseID: 13, Login: "carol", AvatarURL: "https://a/carol", Email: "c@x.com"}
	botty = &userNode{Typename: "Bot", ID: "B_1", Login: "some-bot", AvatarURL: "https://a/bot"}
)

func ptrS(s string) *string { return &s }
func ptrT(t time.Time) *time.Time { return &t }

type fixture struct {
	categories  []map[string]string
	discussions map[string][]page[map[string]any] // categoryID → pages of {id, number, title}
	comments    map[string][]page[commentNode]    // discussionID → pages
	replies     map[string][]page[commentNode]    // commentID → pages
	reactions   map[string][]page[reactionNode]   // node id → pages
	commitMails map[string][]string               // login → commit emails
	calls       map[string]int
}

func defaultFixture() *fixture {
	edited := t0.Add(2 * time.Hour)
	return &fixture{
		categories: []map[string]string{{"id": "CAT1", "name": "Announcements"}, {"id": "CAT2", "name": "Memos"}, {"id": "CAT3", "name": "Other"}},
		discussions: map[string][]page[map[string]any]{
			"CAT1": onePage(map[string]any{"id": "D1", "number": 1, "title": "/posts/hello"}, map[string]any{"id": "D2", "number": 2, "title": "Not a path"}),
			"CAT2": onePage(map[string]any{"id": "D3", "number": 3, "title": "memo/7"}),
		},
		comments: map[string][]page[commentNode]{
			"D1": twoPages(
				commentNode{ID: "C1", Body: "**hi** from alice", CreatedAt: t0, Author: alice},
				commentNode{ID: "C2", Body: "deleted account", CreatedAt: t0.Add(time.Minute), Author: nil},
			),
			"D3": onePage(commentNode{ID: "C3", Body: "memo comment", CreatedAt: t0.Add(time.Hour), Author: alice}),
		},
		replies: map[string][]page[commentNode]{
			"C2": onePage(commentNode{ID: "R1", Body: "bob reply", CreatedAt: t0.Add(5 * time.Minute), LastEditedAt: &edited, Author: bob},
				commentNode{ID: "R2", Body: "bot reply", CreatedAt: t0.Add(6 * time.Minute), Author: botty}),
		},
		reactions: map[string][]page[reactionNode]{
			"D1": onePage(reactionNode{Content: "THUMBS_UP", CreatedAt: t0, User: carol}),
			"C1": onePage(reactionNode{Content: "HEART", CreatedAt: t0, User: bob}),
			"R1": onePage(reactionNode{Content: "ROCKET", CreatedAt: t0, User: alice}, reactionNode{Content: "PARTY", CreatedAt: t0, User: alice}, reactionNode{Content: "EYES", CreatedAt: t0, User: nil}),
		},
		commitMails: map[string][]string{"bob": {"b@x.com", "b@x.com", "12@users.noreply.github.com"}},
		calls:       map[string]int{},
	}
}

func (f *fixture) server(t *testing.T) *httptest.Server {
	t.Helper()
	pageOf := func(pages any, after string) any {
		// pages 是 []page[T]；after 为空取第 0 页，否则取 EndCursor 匹配的下一页
		raw, _ := json.Marshal(pages)
		var generic []map[string]any
		_ = json.Unmarshal(raw, &generic)
		if len(generic) == 0 {
			return map[string]any{"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil}, "nodes": []any{}}
		}
		if after == "" {
			return generic[0]
		}
		for i := 0; i < len(generic)-1; i++ {
			if generic[i]["pageInfo"].(map[string]any)["endCursor"] == after {
				return generic[i+1]
			}
		}
		t.Errorf("未知游标 %q", after)
		return generic[len(generic)-1]
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer test-token", r.Header.Get("Authorization"))
		var req struct {
			OperationName string         `json:"operationName"`
			Variables     map[string]any `json:"variables"`
		}
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		f.calls[req.OperationName]++
		after, _ := req.Variables["after"].(string)
		id, _ := req.Variables["id"].(string)
		var data any
		switch req.OperationName {
		case "Categories":
			data = map[string]any{"repository": map[string]any{"discussionCategories": map[string]any{"nodes": f.categories}}}
		case "Discussions":
			cat, _ := req.Variables["category"].(string)
			data = map[string]any{"repository": map[string]any{"discussions": pageOf(f.discussions[cat], after)}}
		case "Comments":
			data = map[string]any{"node": map[string]any{"comments": pageOf(f.comments[id], after)}}
		case "Replies":
			data = map[string]any{"node": map[string]any{"replies": pageOf(f.replies[id], after)}}
		case "DiscussionReactions", "CommentReactions":
			data = map[string]any{"node": map[string]any{"reactions": pageOf(f.reactions[id], after)}}
		case "CommitEmails":
			login, _ := req.Variables["login"].(string)
			var nodes []map[string]any
			for _, e := range f.commitMails[login] {
				nodes = append(nodes, map[string]any{"author": map[string]any{"email": e}})
			}
			data = map[string]any{"user": map[string]any{"repositories": map[string]any{"nodes": []any{
				map[string]any{"defaultBranchRef": map[string]any{"target": map[string]any{"history": map[string]any{"nodes": nodes}}}},
			}}}}
		default:
			t.Errorf("未知操作 %s", req.OperationName)
		}
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"data": data}))
	}))
}

func siteServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/posts/hello" {
			_, _ = w.Write([]byte(`<html><head><meta property="og:title" content="Hello 标题"></head></html>`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
}

func newImporter(t *testing.T, st *store.Store, gh *httptest.Server, out io.Writer) *importer.Importer {
	t.Helper()
	return &importer.Importer{
		Store: st,
		GQL:   &importer.GraphQLClient{Endpoint: gh.URL, Token: "test-token", HTTP: gh.Client()},
		HTTP:  &http.Client{Timeout: 5 * time.Second},
		Log:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Out:   out,
	}
}

func TestImporter_FullRunAndRerun(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	f := defaultFixture()
	gh := f.server(t)
	defer gh.Close()
	site := siteServer(t)
	defer site.Close()
	var out bytes.Buffer
	im := newImporter(t, st, gh, &out)
	opts := importer.Options{Repo: "senshinya/blog", Categories: []string{"Announcements", "Memos"}, SiteOrigin: site.URL}

	sum, err := im.Run(ctx, opts)
	require.NoError(t, err)
	require.Len(t, sum.Categories, 2)
	assert.Equal(t, importer.CategorySummary{Name: "Announcements", Found: 2, Mapped: 1, Skipped: 1}, sum.Categories[0])
	assert.Equal(t, importer.CategorySummary{Name: "Memos", Found: 1, Mapped: 1, Skipped: 0}, sum.Categories[1])
	assert.Equal(t, 5, sum.CommentsNew, "C1 C2 R1 R2 C3")
	assert.Equal(t, 0, sum.CommentsExisting)
	assert.Equal(t, 4, sum.UsersNew, "alice bob carol ghost")
	assert.Equal(t, 2, sum.EmailsPublic)
	assert.Equal(t, 1, sum.EmailsCommit)
	assert.Equal(t, 1, sum.EmailsNone, "ghost")
	assert.Equal(t, 3, sum.ReactionsNew, "THUMBS_UP HEART ROCKET；PARTY 未知、EYES 无用户 → 跳过")
	assert.Contains(t, out.String(), `[Announcements] #2 "Not a path" → 跳过`)
	assert.Contains(t, out.String(), `[Memos] #3 "memo/7" → /memos/7`)
	assert.Equal(t, 3, f.calls["Comments"], "D1 两页 + D3 一页")

	// 页面与标题
	hello, err := st.GetPageByKey(ctx, "/posts/hello")
	require.NoError(t, err)
	assert.Equal(t, "Hello 标题", hello.Title)
	memo, err := st.GetPageByKey(ctx, "/memos/7")
	require.NoError(t, err)
	assert.Equal(t, "", memo.Title, "og:title 抓不到留空")

	// 评论层级与字段
	c1, err := st.GetCommentByNodeID(ctx, "C1")
	require.NoError(t, err)
	assert.Equal(t, hello.ID, c1.PageID)
	assert.Equal(t, 0, c1.Depth)
	assert.Nil(t, c1.ParentID)
	assert.Contains(t, c1.BodyHTML, "<strong>hi</strong>", "body_html 用本服务渲染")
	assert.True(t, c1.CreatedAt.Equal(t0))
	c2, _ := st.GetCommentByNodeID(ctx, "C2")
	r1, err := st.GetCommentByNodeID(ctx, "R1")
	require.NoError(t, err)
	assert.Equal(t, 1, r1.Depth)
	assert.Equal(t, c2.ID, *r1.ParentID)
	require.NotNil(t, r1.EditedAt)
	assert.True(t, r1.EditedAt.Equal(t0.Add(2*time.Hour)))

	// 用户与邮箱
	var ghostLogin, bobEmail, bobSrc, aliceSrc string
	require.NoError(t, st.QueryRow(ctx, `SELECT login FROM users WHERE id = $1`, c2.UserID).Scan(&ghostLogin))
	assert.Equal(t, "ghost", ghostLogin)
	r2, _ := st.GetCommentByNodeID(ctx, "R2")
	assert.Equal(t, c2.UserID, r2.UserID, "Bot 作者也归到 ghost")
	require.NoError(t, st.QueryRow(ctx, `SELECT email, email_source FROM users WHERE github_id = 12`).Scan(&bobEmail, &bobSrc))
	assert.Equal(t, "b@x.com", bobEmail)
	assert.Equal(t, "commit", bobSrc)
	require.NoError(t, st.QueryRow(ctx, `SELECT email_source FROM users WHERE github_id = 11`).Scan(&aliceSrc))
	assert.Equal(t, "public_profile", aliceSrc)
	var ghostCount int
	require.NoError(t, st.QueryRow(ctx, `SELECT count(*) FROM users WHERE github_id = 10137`).Scan(&ghostCount))
	assert.Equal(t, 1, ghostCount)

	// reaction
	sums, err := st.ReactionSummaries(ctx, []store.Target{{Type: store.TargetPage, ID: hello.ID}, {Type: store.TargetComment, ID: c1.ID}, {Type: store.TargetComment, ID: r1.ID}})
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"+1": 1}, sums[store.Target{Type: store.TargetPage, ID: hello.ID}])
	assert.Equal(t, map[string]int{"heart": 1}, sums[store.Target{Type: store.TargetComment, ID: c1.ID}])
	assert.Equal(t, map[string]int{"rocket": 1}, sums[store.Target{Type: store.TargetComment, ID: r1.ID}])

	// 没有 outbox 记录
	var outbox int
	require.NoError(t, st.QueryRow(ctx, `SELECT count(*) FROM email_outbox`).Scan(&outbox))
	assert.Equal(t, 0, outbox)

	// 期间 bob 用 OAuth 登录过，邮箱来源变成 oauth；重跑只补缺、不覆盖
	_, err = st.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: 12, Login: "bob", AvatarURL: "x", Email: ptrS("bob@oauth.com")})
	require.NoError(t, err)
	out.Reset()
	sum2, err := im.Run(ctx, opts)
	require.NoError(t, err)
	assert.Equal(t, 0, sum2.CommentsNew)
	assert.Equal(t, 5, sum2.CommentsExisting)
	assert.Equal(t, 0, sum2.UsersNew)
	assert.Equal(t, 0, sum2.ReactionsNew)
	require.NoError(t, st.QueryRow(ctx, `SELECT email, email_source FROM users WHERE github_id = 12`).Scan(&bobEmail, &bobSrc))
	assert.Equal(t, "bob@oauth.com", bobEmail)
	assert.Equal(t, "oauth", bobSrc)
	var total int
	require.NoError(t, st.QueryRow(ctx, `SELECT count(*) FROM comments`).Scan(&total))
	assert.Equal(t, 5, total)
}

func TestImporter_DryRunWritesNothing(t *testing.T) {
	f := defaultFixture()
	gh := f.server(t)
	defer gh.Close()
	var out bytes.Buffer
	im := newImporter(t, nil, gh, &out) // dry-run 不需要 store
	sum, err := im.Run(context.Background(), importer.Options{Repo: "senshinya/blog", Categories: []string{"Announcements"}, DryRun: true})
	require.NoError(t, err)
	assert.True(t, sum.DryRun)
	assert.Equal(t, importer.CategorySummary{Name: "Announcements", Found: 2, Mapped: 1, Skipped: 1}, sum.Categories[0])
	assert.Equal(t, 0, sum.CommentsNew)
	assert.Contains(t, out.String(), `[Announcements] #1 "/posts/hello" → /posts/hello`)
	assert.Contains(t, sum.String(), "dry-run")
	assert.Equal(t, 0, f.calls["Comments"], "dry-run 不拉评论")
	assert.Equal(t, 0, f.calls["CommitEmails"], "dry-run 不解析邮箱")
}

func TestImporter_Errors(t *testing.T) {
	f := defaultFixture()
	gh := f.server(t)
	defer gh.Close()
	im := newImporter(t, nil, gh, io.Discard)
	_, err := im.Run(context.Background(), importer.Options{Repo: "senshinya/blog", Categories: []string{"Nope"}, DryRun: true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Nope")
	_, err = im.Run(context.Background(), importer.Options{Repo: "bad", Categories: []string{"Memos"}, DryRun: true})
	require.Error(t, err)
	_, err = im.Run(context.Background(), importer.Options{Repo: "a/b", DryRun: true})
	require.Error(t, err, "至少一个分类")
}

func TestSummary_String(t *testing.T) {
	s := &importer.Summary{Categories: []importer.CategorySummary{{Name: "Memos", Found: 3, Mapped: 2, Skipped: 1}}, CommentsNew: 4, CommentsExisting: 1, UsersNew: 2, EmailsPublic: 1, EmailsCommit: 1, ReactionsNew: 5}
	str := s.String()
	assert.Contains(t, str, "Memos：发现 3，映射 2，跳过 1")
	assert.Contains(t, str, "评论：新增 4，已存在 1")
	assert.Contains(t, str, "用户：新增 2")
	assert.Contains(t, str, "public_profile 1，commit 1，未解析 0")
	assert.Contains(t, str, "reaction：新增 5")
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/importer/ -run 'TestImporter|TestSummary'`
Expected: 编译错误 `undefined: importer.Importer`

- [ ] **Step 3: 查询常量**

`internal/importer/queries.go`：

```go
package importer

const queryCategories = `
query Categories($owner: String!, $name: String!) {
  repository(owner: $owner, name: $name) {
    discussionCategories(first: 25) { nodes { id name } }
  }
}`

const queryDiscussions = `
query Discussions($owner: String!, $name: String!, $category: ID!, $after: String) {
  repository(owner: $owner, name: $name) {
    discussions(first: 100, after: $after, categoryId: $category, orderBy: {field: CREATED_AT, direction: ASC}) {
      pageInfo { hasNextPage endCursor }
      nodes { id number title }
    }
  }
}`

const queryComments = userFragment + `
query Comments($id: ID!, $after: String) {
  node(id: $id) {
    ... on Discussion {
      comments(first: 100, after: $after) {
        pageInfo { hasNextPage endCursor }
        nodes { id body createdAt lastEditedAt author { __typename ...UserFields } }
      }
    }
  }
}`

const queryReplies = userFragment + `
query Replies($id: ID!, $after: String) {
  node(id: $id) {
    ... on DiscussionComment {
      replies(first: 100, after: $after) {
        pageInfo { hasNextPage endCursor }
        nodes { id body createdAt lastEditedAt author { __typename ...UserFields } }
      }
    }
  }
}`

const queryDiscussionReactions = userFragment + `
query DiscussionReactions($id: ID!, $after: String) {
  node(id: $id) {
    ... on Discussion {
      reactions(first: 100, after: $after) {
        pageInfo { hasNextPage endCursor }
        nodes { content createdAt user { ...UserFields } }
      }
    }
  }
}`

const queryCommentReactions = userFragment + `
query CommentReactions($id: ID!, $after: String) {
  node(id: $id) {
    ... on DiscussionComment {
      reactions(first: 100, after: $after) {
        pageInfo { hasNextPage endCursor }
        nodes { content createdAt user { ...UserFields } }
      }
    }
  }
}`
```

- [ ] **Step 4: 实现 `Run`**

`internal/importer/importer.go`：

```go
package importer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/senshinya/blog-comment/internal/markdown"
	"github.com/senshinya/blog-comment/internal/store"
)

type Options struct {
	Repo       string   // owner/name
	Categories []string // 分类名，按给定顺序处理
	DryRun     bool     // 只打印映射与汇总，不连库
	SiteOrigin string   // 非空时抓 og:title
}

type CategorySummary struct {
	Name    string
	Found   int
	Mapped  int
	Skipped int
}

type Summary struct {
	DryRun           bool
	Categories       []CategorySummary
	CommentsNew      int
	CommentsExisting int
	UsersNew         int
	EmailsPublic     int
	EmailsCommit     int
	EmailsNone       int
	ReactionsNew     int
}

func (s *Summary) String() string {
	var b strings.Builder
	if s.DryRun {
		b.WriteString("导入汇总（dry-run，未写库）：\n")
	} else {
		b.WriteString("导入汇总：\n")
	}
	for _, c := range s.Categories {
		fmt.Fprintf(&b, "  分类 %s：发现 %d，映射 %d，跳过 %d\n", c.Name, c.Found, c.Mapped, c.Skipped)
	}
	fmt.Fprintf(&b, "  评论：新增 %d，已存在 %d\n", s.CommentsNew, s.CommentsExisting)
	fmt.Fprintf(&b, "  用户：新增 %d\n", s.UsersNew)
	fmt.Fprintf(&b, "  邮箱：public_profile %d，commit %d，未解析 %d\n", s.EmailsPublic, s.EmailsCommit, s.EmailsNone)
	fmt.Fprintf(&b, "  reaction：新增 %d\n", s.ReactionsNew)
	return b.String()
}

// Importer 把 GitHub Discussions 导入本服务。Store 在 DryRun 时可为 nil。
type Importer struct {
	Store *store.Store
	GQL   *GraphQLClient
	HTTP  *http.Client // 抓 og:title
	Log   *slog.Logger
	Out   io.Writer
}

// ---- GraphQL 投影 ----

type connection[T any] struct {
	PageInfo pageInfo `json:"pageInfo"`
	Nodes    []T      `json:"nodes"`
}

type ghDiscussion struct {
	ID     string `json:"id"`
	Number int    `json:"number"`
	Title  string `json:"title"`
}

// ghActor 对应 author { __typename ...UserFields }；非 User（Bot、Organization、null）归 ghost。
type ghActor struct {
	Typename string `json:"__typename"`
	ghUser
}

type ghComment struct {
	ID           string     `json:"id"`
	Body         string     `json:"body"`
	CreatedAt    time.Time  `json:"createdAt"`
	LastEditedAt *time.Time `json:"lastEditedAt"`
	Author       *ghActor   `json:"author"`
}

type ghReaction struct {
	Content   string    `json:"content"`
	CreatedAt time.Time `json:"createdAt"`
	User      *ghUser   `json:"user"`
}

// ---- 拉取后的内存结构（一个 Discussion 一份，拉完再写库）----

type commentData struct {
	ghComment
	Replies   []commentData
	Reactions []ghReaction
}

type discussionData struct {
	Key       string
	Title     string
	Comments  []commentData
	Reactions []ghReaction
}

type runState struct {
	opts     Options
	sum      *Summary
	resolver *emailResolver
	userIDs  map[int64]int64 // github_id → users.id（本次运行内缓存）
	emailSeen map[int64]bool // 邮箱统计去重
}

func splitRepo(repo string) (string, string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", fmt.Errorf("--repo 必须是 owner/name 形式，收到 %q", repo)
	}
	return owner, name, nil
}

// Run 按分类拉取 Discussions 并写入；返回汇总。
func (im *Importer) Run(ctx context.Context, opts Options) (*Summary, error) {
	owner, name, err := splitRepo(opts.Repo)
	if err != nil {
		return nil, err
	}
	if len(opts.Categories) == 0 {
		return nil, errors.New("至少指定一个 --category")
	}
	if !opts.DryRun && im.Store == nil {
		return nil, errors.New("非 dry-run 需要数据库连接")
	}
	if im.Log == nil {
		im.Log = slog.Default()
	}
	if im.Out == nil {
		im.Out = io.Discard
	}
	st := &runState{opts: opts, sum: &Summary{DryRun: opts.DryRun}, resolver: newEmailResolver(im.GQL, im.Log), userIDs: map[int64]int64{}}

	catIDs, err := im.categoryIDs(ctx, owner, name, opts.Categories)
	if err != nil {
		return nil, err
	}
	for _, catName := range opts.Categories {
		cs := CategorySummary{Name: catName}
		err := im.paginate(ctx, func(after *string) (pageInfo, error) {
			var out struct {
				Repository struct {
					Discussions connection[ghDiscussion] `json:"discussions"`
				} `json:"repository"`
			}
			vars := map[string]any{"owner": owner, "name": name, "category": catIDs[catName]}
			if after != nil {
				vars["after"] = *after
			}
			if err := im.GQL.Do(ctx, "Discussions", queryDiscussions, vars, &out); err != nil {
				return pageInfo{}, err
			}
			for _, d := range out.Repository.Discussions.Nodes {
				cs.Found++
				key, ok := MapTitle(catName, d.Title)
				if !ok {
					cs.Skipped++
					fmt.Fprintf(im.Out, "[%s] #%d %q → 跳过（标题不符合映射规则）\n", catName, d.Number, d.Title)
					continue
				}
				cs.Mapped++
				fmt.Fprintf(im.Out, "[%s] #%d %q → %s\n", catName, d.Number, d.Title, key)
				if opts.DryRun {
					continue
				}
				if err := im.importDiscussion(ctx, st, d, key); err != nil {
					return pageInfo{}, fmt.Errorf("导入 #%d (%s): %w", d.Number, key, err)
				}
			}
			return out.Repository.Discussions.PageInfo, nil
		})
		if err != nil {
			return nil, err
		}
		st.sum.Categories = append(st.sum.Categories, cs)
	}
	return st.sum, nil
}

func (im *Importer) categoryIDs(ctx context.Context, owner, name string, wanted []string) (map[string]string, error) {
	var out struct {
		Repository struct {
			DiscussionCategories struct {
				Nodes []struct {
					ID   string `json:"id"`
					Name string `json:"name"`
				} `json:"nodes"`
			} `json:"discussionCategories"`
		} `json:"repository"`
	}
	if err := im.GQL.Do(ctx, "Categories", queryCategories, map[string]any{"owner": owner, "name": name}, &out); err != nil {
		return nil, err
	}
	byName := map[string]string{}
	for _, c := range out.Repository.DiscussionCategories.Nodes {
		byName[c.Name] = c.ID
	}
	ids := map[string]string{}
	for _, w := range wanted {
		id, ok := byName[w]
		if !ok {
			return nil, fmt.Errorf("仓库里没有名为 %q 的 Discussion 分类", w)
		}
		ids[w] = id
	}
	return ids, nil
}

// paginate 反复调用 fetch 直到 hasNextPage 为 false。
func (im *Importer) paginate(ctx context.Context, fetch func(after *string) (pageInfo, error)) error {
	var after *string
	for {
		pi, err := fetch(after)
		if err != nil {
			return err
		}
		if !pi.HasNextPage {
			return nil
		}
		cursor := pi.EndCursor
		after = &cursor
	}
}

// importDiscussion 先把一个 Discussion 的评论、回复、reaction 全拉进内存并解析邮箱，再用一个事务写库。
func (im *Importer) importDiscussion(ctx context.Context, st *runState, d ghDiscussion, key string) error {
	data, err := im.fetchDiscussion(ctx, d, key)
	if err != nil {
		return err
	}
	if st.opts.SiteOrigin != "" && im.HTTP != nil {
		data.Title = FetchOGTitle(ctx, im.HTTP, strings.TrimRight(st.opts.SiteOrigin, "/")+key)
	}
	// 事务外先把所有用户的邮箱解析好（网络调用），事务内只做写入。
	params := map[int64]store.ImportUserParams{}
	for _, a := range collectActors(data) {
		p := im.userParams(ctx, st, a)
		params[p.GitHubID] = p
	}
	return im.Store.Tx(ctx, func(tx *store.Store) error {
		page, err := tx.UpsertPage(ctx, data.Key, data.Title)
		if err != nil {
			return err
		}
		ensure := func(gh int64) (int64, error) {
			if id, ok := st.userIDs[gh]; ok {
				return id, nil
			}
			u, created, err := tx.UpsertUserFromImport(ctx, params[gh])
			if err != nil {
				return 0, err
			}
			if created {
				st.sum.UsersNew++
			}
			st.userIDs[gh] = u.ID
			return u.ID, nil
		}
		writeReactions := func(target store.Target, rs []ghReaction) error {
			for _, r := range rs {
				emoji, ok := MapReaction(r.Content)
				if !ok || r.User == nil {
					continue
				}
				uid, err := ensure(r.User.DatabaseID)
				if err != nil {
					return err
				}
				added, err := tx.InsertReactionIfAbsent(ctx, uid, target, emoji, r.CreatedAt)
				if err != nil {
					return err
				}
				if added {
					st.sum.ReactionsNew++
				}
			}
			return nil
		}
		writeComment := func(c commentData, parentID *int64, depth int) (*store.Comment, error) {
			uid, err := ensure(actorGitHubID(c.Author))
			if err != nil {
				return nil, err
			}
			html, err := markdown.Render(c.Body)
			if err != nil {
				return nil, fmt.Errorf("渲染 %s: %w", c.ID, err)
			}
			nodeID := c.ID
			created := c.CreatedAt
			cm, inserted, err := tx.InsertCommentIfAbsent(ctx, store.InsertCommentParams{
				PageID: page.ID, ParentID: parentID, UserID: uid, Depth: depth,
				BodyMD: c.Body, BodyHTML: html, CreatedAt: &created, EditedAt: c.LastEditedAt, GitHubNodeID: &nodeID,
			})
			if err != nil {
				return nil, err
			}
			if inserted {
				st.sum.CommentsNew++
			} else {
				st.sum.CommentsExisting++
			}
			if err := writeReactions(store.Target{Type: store.TargetComment, ID: cm.ID}, c.Reactions); err != nil {
				return nil, err
			}
			return cm, nil
		}
		for _, c := range data.Comments {
			cm, err := writeComment(c, nil, 0)
			if err != nil {
				return err
			}
			for _, r := range c.Replies {
				if _, err := writeComment(r, &cm.ID, 1); err != nil {
					return err
				}
			}
		}
		return writeReactions(store.Target{Type: store.TargetPage, ID: page.ID}, data.Reactions)
	})
}

func (im *Importer) fetchDiscussion(ctx context.Context, d ghDiscussion, key string) (*discussionData, error) {
	data := &discussionData{Key: key}
	var err error
	if data.Reactions, err = im.fetchReactions(ctx, "DiscussionReactions", queryDiscussionReactions, d.ID); err != nil {
		return nil, err
	}
	comments, err := im.fetchComments(ctx, "Comments", queryComments, "comments", d.ID)
	if err != nil {
		return nil, err
	}
	for _, c := range comments {
		cd := commentData{ghComment: c}
		if cd.Reactions, err = im.fetchReactions(ctx, "CommentReactions", queryCommentReactions, c.ID); err != nil {
			return nil, err
		}
		replies, err := im.fetchComments(ctx, "Replies", queryReplies, "replies", c.ID)
		if err != nil {
			return nil, err
		}
		for _, r := range replies {
			rd := commentData{ghComment: r}
			if rd.Reactions, err = im.fetchReactions(ctx, "CommentReactions", queryCommentReactions, r.ID); err != nil {
				return nil, err
			}
			cd.Replies = append(cd.Replies, rd)
		}
		data.Comments = append(data.Comments, cd)
	}
	return data, nil
}

// fetchComments 拉取 node(id) 下名为 field（comments / replies）的连接的全部页。
func (im *Importer) fetchComments(ctx context.Context, op, query, field, nodeID string) ([]ghComment, error) {
	var all []ghComment
	err := im.paginate(ctx, func(after *string) (pageInfo, error) {
		var out struct {
			Node map[string]connection[ghComment] `json:"node"`
		}
		vars := map[string]any{"id": nodeID}
		if after != nil {
			vars["after"] = *after
		}
		if err := im.GQL.Do(ctx, op, query, vars, &out); err != nil {
			return pageInfo{}, err
		}
		conn := out.Node[field]
		all = append(all, conn.Nodes...)
		return conn.PageInfo, nil
	})
	return all, err
}

func (im *Importer) fetchReactions(ctx context.Context, op, query, nodeID string) ([]ghReaction, error) {
	var all []ghReaction
	err := im.paginate(ctx, func(after *string) (pageInfo, error) {
		var out struct {
			Node struct {
				Reactions connection[ghReaction] `json:"reactions"`
			} `json:"node"`
		}
		vars := map[string]any{"id": nodeID}
		if after != nil {
			vars["after"] = *after
		}
		if err := im.GQL.Do(ctx, op, query, vars, &out); err != nil {
			return pageInfo{}, err
		}
		all = append(all, out.Node.Reactions.Nodes...)
		return out.Node.Reactions.PageInfo, nil
	})
	return all, err
}

// collectActors 收集一个 Discussion 里出现的全部作者与 reaction 用户（去重按 github_id）。
func collectActors(d *discussionData) []*ghActor {
	seen := map[int64]bool{}
	var out []*ghActor
	add := func(a *ghActor) {
		gh := actorGitHubID(a)
		if seen[gh] {
			return
		}
		seen[gh] = true
		out = append(out, a)
	}
	addUser := func(u *ghUser) {
		if u == nil {
			return
		}
		add(&ghActor{Typename: "User", ghUser: *u})
	}
	for _, r := range d.Reactions {
		addUser(r.User)
	}
	for _, c := range d.Comments {
		add(c.Author)
		for _, r := range c.Reactions {
			addUser(r.User)
		}
		for _, rep := range c.Replies {
			add(rep.Author)
			for _, r := range rep.Reactions {
				addUser(r.User)
			}
		}
	}
	return out
}

// actorGitHubID：User 取 databaseId；null / Bot / Organization 等归 ghost。
func actorGitHubID(a *ghActor) int64 {
	if a == nil || a.Typename != "User" || a.DatabaseID == 0 {
		return GhostGitHubID
	}
	return a.DatabaseID
}

// userParams 生成 upsert 参数并解析邮箱；ghost 不查邮箱。邮箱统计只在首次遇到该用户时计一次。
func (im *Importer) userParams(ctx context.Context, st *runState, a *ghActor) store.ImportUserParams {
	gh := actorGitHubID(a)
	if gh == GhostGitHubID {
		if !st.seenEmail(gh) {
			st.sum.EmailsNone++
		}
		return store.ImportUserParams{GitHubID: GhostGitHubID, Login: GhostLogin, Name: "", AvatarURL: GhostAvatarURL}
	}
	name := ""
	if a.Name != nil {
		name = *a.Name
	}
	p := store.ImportUserParams{GitHubID: gh, Login: a.Login, Name: name, AvatarURL: a.AvatarURL}
	first := !st.seenEmail(gh)
	res := st.resolver.Resolve(ctx, a.ghUser)
	p.Email, p.EmailSource = res.Email, res.Source
	if first {
		switch {
		case res.Source == nil:
			st.sum.EmailsNone++
		case *res.Source == "public_profile":
			st.sum.EmailsPublic++
		default:
			st.sum.EmailsCommit++
		}
	}
	return p
}

// seenEmail 记录某 github_id 是否已计入邮箱统计。
func (st *runState) seenEmail(gh int64) bool {
	if st.emailSeen == nil {
		st.emailSeen = map[int64]bool{}
	}
	if st.emailSeen[gh] {
		return true
	}
	st.emailSeen[gh] = true
	return false
}
```

说明：
- 每个 Discussion 一个事务，失败时整条 Discussion 回滚，重跑补齐；已提交的不受影响。
- 统计口径：`UsersNew` 来自 `UpsertUserFromImport` 的 inserted；邮箱统计按本次运行首次遇到的用户各计一次（含 ghost 计入「未解析」），与 `UsersNew` 无关（重跑时用户不新建但邮箱仍会统计一次——这是运行内的解析结果汇总）。

- [ ] **Step 5: 跑测试确认通过**

Run: `go test ./internal/importer/ -v -run 'TestImporter|TestSummary'`
Expected: PASS。若 `TestImporter_FullRunAndRerun` 的 `EmailsNone` 断言失败，检查 ghost 与 `seenEmail` 的计数只发生一次。

- [ ] **Step 6: 提交**

```bash
gofmt -l . && go vet ./... && golangci-lint run ./... && go test -race -p 1 ./...
git add internal/importer/importer.go internal/importer/queries.go internal/importer/importer_test.go
git commit -m "feat(importer): Discussions 拉取、映射、幂等写入与汇总"
```

---

### Task 14: `import-giscus` 子命令

**Files:**
- Create: `cmd/blog-comment/import_giscus.go`
- Modify: `cmd/blog-comment/main.go`（注册子命令）、`cmd/blog-comment/main_test.go`（help 含新命令）、`README.md`（导入章节与 `GITHUB_TOKEN`）
- Test: `cmd/blog-comment/import_giscus_test.go`

**Interfaces:**
- Consumes: `importer.Importer`、`importer.Options`、`store.New`。
- Produces: `func runImportGiscus(ctx, args []string, stdout io.Writer) error`；环境变量 `GITHUB_TOKEN`（必填）、`DATABASE_URL`（非 dry-run 必填）、`SITE_ORIGIN`（可选，抓 og:title）、`GITHUB_GRAPHQL_URL`（可选，默认 `https://api.github.com/graphql`，测试用）；flags `--repo`、`--category`（可重复）、`--dry-run`。

- [ ] **Step 1: 失败测试**

`cmd/blog-comment/import_giscus_test.go`：

```go
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestImportGiscus_FlagAndEnvValidation(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("DATABASE_URL", "")
	var out bytes.Buffer
	err := run(context.Background(), []string{"import-giscus", "--category", "Memos", "--dry-run"}, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--repo")

	err = run(context.Background(), []string{"import-giscus", "--repo", "a/b", "--dry-run"}, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--category")

	err = run(context.Background(), []string{"import-giscus", "--repo", "a/b", "--category", "Memos", "--dry-run"}, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "GITHUB_TOKEN")

	t.Setenv("GITHUB_TOKEN", "x")
	err = run(context.Background(), []string{"import-giscus", "--repo", "a/b", "--category", "Memos"}, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "DATABASE_URL")

	err = run(context.Background(), []string{"import-giscus", "--bogus"}, &out)
	require.Error(t, err)
}

func TestImportGiscus_DryRunAgainstFakeGraphQL(t *testing.T) {
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			OperationName string         `json:"operationName"`
			Variables     map[string]any `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var data any
		switch req.OperationName {
		case "Categories":
			data = map[string]any{"repository": map[string]any{"discussionCategories": map[string]any{"nodes": []map[string]string{{"id": "C", "name": "Memos"}}}}}
		case "Discussions":
			data = map[string]any{"repository": map[string]any{"discussions": map[string]any{
				"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil},
				"nodes":    []map[string]any{{"id": "D1", "number": 9, "title": "memo/9"}, {"id": "D2", "number": 10, "title": "junk"}},
			}}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer gh.Close()
	t.Setenv("GITHUB_TOKEN", "tok")
	t.Setenv("GITHUB_GRAPHQL_URL", gh.URL)
	var out bytes.Buffer
	err := run(context.Background(), []string{"import-giscus", "--repo", "senshinya/blog", "--category", "Memos", "--dry-run"}, &out)
	require.NoError(t, err)
	assert.Contains(t, out.String(), `[Memos] #9 "memo/9" → /memos/9`)
	assert.Contains(t, out.String(), `#10 "junk" → 跳过`)
	assert.Contains(t, out.String(), "发现 2，映射 1，跳过 1")
	assert.Contains(t, out.String(), "dry-run")
}
```

并把 `main_test.go` 的 `TestRun_Help` 加两行：

```go
	assert.Contains(t, out.String(), "import-giscus")
	assert.Contains(t, out.String(), "rerender")
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./cmd/... -run 'TestImportGiscus|TestRun_Help'`
Expected: `未知子命令 "import-giscus"` / help 缺少条目

- [ ] **Step 3: 实现**

`cmd/blog-comment/import_giscus.go`：

```go
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/senshinya/blog-comment/internal/importer"
	"github.com/senshinya/blog-comment/internal/store"
)

const defaultGraphQLURL = "https://api.github.com/graphql"

// runImportGiscus 把 GitHub Discussions（giscus 数据）导入数据库。
//
//	GITHUB_TOKEN=… blog-comment import-giscus --repo owner/name --category Announcements --category Memos [--dry-run]
func runImportGiscus(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("import-giscus", flag.ContinueOnError)
	fs.SetOutput(stdout)
	repo := fs.String("repo", "", "GitHub 仓库，owner/name")
	var categories []string
	fs.Func("category", "Discussion 分类名，可重复", func(s string) error {
		if s = strings.TrimSpace(s); s != "" {
			categories = append(categories, s)
		}
		return nil
	})
	dryRun := fs.Bool("dry-run", false, "只打印映射与汇总，不写库")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *repo == "" {
		return errors.New("缺少 --repo owner/name")
	}
	if len(categories) == 0 {
		return errors.New("至少指定一个 --category")
	}
	token := os.Getenv("GITHUB_TOKEN")
	if token == "" {
		return errors.New("GITHUB_TOKEN 未设置")
	}
	endpoint := os.Getenv("GITHUB_GRAPHQL_URL")
	if endpoint == "" {
		endpoint = defaultGraphQLURL
	}

	var st *store.Store
	if !*dryRun {
		url := os.Getenv("DATABASE_URL")
		if url == "" {
			return errors.New("DATABASE_URL 未设置（--dry-run 可不连库）")
		}
		var err error
		if st, err = store.New(ctx, url); err != nil {
			return err
		}
		defer st.Close()
	}

	im := &importer.Importer{
		Store: st,
		GQL:   &importer.GraphQLClient{Endpoint: endpoint, Token: token, HTTP: &http.Client{Timeout: 60 * time.Second}},
		HTTP:  &http.Client{Timeout: 10 * time.Second},
		Log:   slog.Default(),
		Out:   stdout,
	}
	sum, err := im.Run(ctx, importer.Options{
		Repo: *repo, Categories: categories, DryRun: *dryRun,
		SiteOrigin: strings.TrimRight(os.Getenv("SITE_ORIGIN"), "/"),
	})
	if err != nil {
		return err
	}
	fmt.Fprint(stdout, sum.String())
	return nil
}
```

`cmd/blog-comment/main.go` 的 `commands()` 加两项（`rerender` 的函数在 Task 15 实现，本任务先加占位以便编译——**不要**留到 Task 15 才注册，否则 help 测试对不上）：

```go
		{"import-giscus", "从 GitHub Discussions 导入 giscus 历史数据", runImportGiscus},
		{"rerender", "用当前渲染规则重新生成全部评论的 body_html", runRerender},
```

并新建 `cmd/blog-comment/rerender.go` 占位：

```go
package main

import (
	"context"
	"errors"
	"io"
)

func runRerender(context.Context, []string, io.Writer) error { return errors.New("rerender 尚未实现") }
```

`README.md`：「子命令」表加 `import-giscus` 与 `rerender`；新增「导入 giscus 历史数据」一节：命令示例、`GITHUB_TOKEN`（公开仓库无需 scope）、`SITE_ORIGIN` 用于抓标题、先 `--dry-run` 核对映射再正式导入、重跑只补缺、导入不发邮件；环境变量表加 `GITHUB_TOKEN`（导入时必填）。把「未实现的功能」里的导入器条目删掉。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./cmd/... -v -run 'TestImportGiscus|TestRun'`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
gofmt -l . && go vet ./... && golangci-lint run ./... && go test -race -p 1 ./...
git add cmd/blog-comment/import_giscus.go cmd/blog-comment/import_giscus_test.go cmd/blog-comment/rerender.go cmd/blog-comment/main.go cmd/blog-comment/main_test.go README.md
git commit -m "feat(cmd): import-giscus 子命令"
```

---

### Task 15: `rerender` 子命令

**Files:**
- Modify: `cmd/blog-comment/rerender.go`（替换占位）、`README.md`（子命令说明）
- Test: `cmd/blog-comment/rerender_test.go`

**Interfaces:**
- Consumes: `store.ListCommentsAfter`、`store.UpdateCommentHTML`、`markdown.Render`。
- Produces: `func runRerender(ctx, args, stdout) error`；flag `--batch`（默认 500）；只需 `DATABASE_URL`。

- [ ] **Step 1: 失败测试**

`cmd/blog-comment/rerender_test.go`：

```go
package main

import (
	"bytes"
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestRerender(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	u, err := st.UpsertUserFromOAuth(ctx, store.UpsertUserParams{GitHubID: 1, Login: "u", AvatarURL: "a"})
	require.NoError(t, err)
	pg, err := st.UpsertPage(ctx, "/p", "")
	require.NoError(t, err)
	var ids []int64
	for i := 0; i < 3; i++ {
		c, err := st.InsertComment(ctx, store.InsertCommentParams{PageID: pg.ID, UserID: u.ID, BodyMD: "**b**", BodyHTML: "<p>stale</p>"})
		require.NoError(t, err)
		ids = append(ids, c.ID)
	}
	require.NoError(t, st.SoftDeleteComment(ctx, ids[1]))

	t.Setenv("DATABASE_URL", os.Getenv("TEST_DATABASE_URL"))
	var out bytes.Buffer
	require.NoError(t, run(ctx, []string{"rerender", "--batch", "2"}, &out))
	assert.Contains(t, out.String(), "共 3 条")
	assert.Contains(t, out.String(), "更新 3 条")

	for _, id := range ids {
		c, err := st.GetComment(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, "<p><strong>b</strong></p>\n", c.BodyHTML)
		assert.Nil(t, c.EditedAt)
	}

	// 第二次：内容一致，不更新
	out.Reset()
	require.NoError(t, run(ctx, []string{"rerender"}, &out))
	assert.Contains(t, out.String(), "更新 0 条")

	t.Setenv("DATABASE_URL", "")
	assert.Error(t, run(ctx, []string{"rerender"}, &out))
}
```

（`markdown.Render("**b**")` 的精确输出以 `internal/markdown` 的现有测试为准；若不是 `<p><strong>b</strong></p>\n`，按 `go test ./internal/markdown -run TestRender -v` 打印的实际值改断言。）

- [ ] **Step 2: 跑测试确认失败**

Run: `TEST_DATABASE_URL=... go test ./cmd/... -run TestRerender`
Expected: FAIL `rerender 尚未实现`

- [ ] **Step 3: 实现**

`cmd/blog-comment/rerender.go`：

```go
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/senshinya/blog-comment/internal/markdown"
	"github.com/senshinya/blog-comment/internal/store"
)

// runRerender 分批用当前渲染管线重算全部评论的 body_html（含已删除），不改 edited_at。
// 用于 Markdown 规则或消毒策略变更后刷新历史数据。
func runRerender(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("rerender", flag.ContinueOnError)
	fs.SetOutput(stdout)
	batch := fs.Int("batch", 500, "每批条数")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *batch <= 0 {
		return errors.New("--batch 必须为正整数")
	}
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return errors.New("DATABASE_URL 未设置")
	}
	st, err := store.New(ctx, url)
	if err != nil {
		return err
	}
	defer st.Close()

	var after int64
	total, updated := 0, 0
	for {
		comments, err := st.ListCommentsAfter(ctx, after, *batch)
		if err != nil {
			return err
		}
		if len(comments) == 0 {
			break
		}
		for _, c := range comments {
			html, err := markdown.Render(c.BodyMD)
			if err != nil {
				return fmt.Errorf("渲染评论 %d: %w", c.ID, err)
			}
			if html != c.BodyHTML {
				if err := st.UpdateCommentHTML(ctx, c.ID, html); err != nil {
					return fmt.Errorf("更新评论 %d: %w", c.ID, err)
				}
				updated++
			}
			total++
			after = c.ID
		}
		fmt.Fprintf(stdout, "已处理 %d 条…\n", total)
	}
	fmt.Fprintf(stdout, "rerender 完成：共 %d 条，更新 %d 条\n", total, updated)
	return nil
}
```

`README.md`「子命令」一节补 `rerender` 的用途与 `--batch`。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./cmd/... -v -run 'TestRerender|TestRun'`
Expected: PASS

- [ ] **Step 5: 冒烟**

```bash
go build -o bin/blog-comment ./cmd/blog-comment
DATABASE_URL="postgres://$USER@localhost:5432/blog_comment?sslmode=disable" ./bin/blog-comment rerender
./bin/blog-comment help
```

Expected: `rerender 完成：共 N 条，更新 0 条`；help 列出 `serve migrate import-giscus rerender version`。

- [ ] **Step 6: 提交**

```bash
gofmt -l . && go vet ./... && golangci-lint run ./... && go test -race -p 1 ./...
git add cmd/blog-comment/rerender.go cmd/blog-comment/rerender_test.go README.md
git commit -m "feat(cmd): rerender 子命令"
```

---

## 运行与切换（README 已覆盖，这里给执行者）

1. 部署新版本（`serve` 自带 worker）；确认 `OWNER_EMAIL` 与 SMTP 配置后日志里没有 `OWNER_EMAIL 未设置` 的 warn。
2. `GITHUB_TOKEN=… SITE_ORIGIN=https://blog.shinya.click blog-comment import-giscus --repo senshinya/blog --category Announcements --category Memos --dry-run`，核对映射。
3. 去掉 `--dry-run` 正式导入（需 `DATABASE_URL`）。
4. 博客切到新组件（下一份 spec）后再跑一次导入补窗口期评论。

## 自检记录

**Spec 覆盖：**

| spec | 任务 |
|---|---|
| §2.1 四个子命令、serve 启动 worker | T8, T14, T15 |
| §2.5 `GITHUB_TOKEN`；SMTP 端口规则 | T14, T5 |
| §3.1 邮箱优先级、导入不覆盖 oauth | T9 |
| §3.6 email_outbox（+ headers 列，spec 补充） | T1 |
| §7.8 `/unsubscribe` GET/POST、CSP | T7 |
| §8.1 收件人规则 | T2, T4 |
| §8.2 同事务入队、唯一约束、提交后唤醒 | T1, T4 |
| §8.3 worker：唤醒/轮询、SKIP LOCKED、已删除取消、一批一连接、退避与 dead、日志级别 | T5, T6 |
| §8.4 主题/正文/Reply-To/List-Unsubscribe | T3, T4 |
| §8.5 退订 token | T2 |
| §9.1 GraphQL via net/http、分页 | T10, T13 |
| §9.2 映射、depth、body_html 重算、时间字段、ghost、reaction 枚举、只点 reaction 的用户 | T10, T13 |
| §9.3 邮箱三级解析、缓存、不覆盖 oauth | T11, T9 |
| §9.4 幂等 | T9, T13 |
| §9.5 汇总、dry-run | T13, T14 |
| §11 `/unsubscribe` CSP；邮箱不出现在日志 | T7, T6 |
| §12 worker 日志级别 | T6 |
| §13 测试矩阵：退订 token、收件人、退避表（单元）；worker 内存 Sender（重试/退避/dead/cancelled）；导入器假 GraphQL（两种映射、跳过、ghost、邮箱三级、重跑幂等）；模板 golden | T2, T3, T6, T11, T13 |
| `rerender` 子命令 | T15 |

**已知偏差（有意）：** sessions 清理保留在 `serve.go` 的 `sessionJanitor`，未并入 worker；`email_outbox.headers` 列为 spec 之外的补充；退避表第 5 档（12h）在 `MaxAttempts = 5` 下不可达。

**类型一致性：** `store.EnqueueEmailParams` / `OutboxEmail`（T1）↔ `notify.Notifier`、`Worker`（T4、T6）；`notify.Message`/`Sender`（T5）↔ `Worker`（T6）；`comment.Waker`（T4）↔ `serve.go`（T8）；`store.ImportUserParams`、`InsertCommentIfAbsent`、`InsertReactionIfAbsent`（T9）↔ `importer.Run`（T13）；`importer.Options`/`Summary`（T13）↔ `runImportGiscus`（T14）；`ListCommentsAfter`/`UpdateCommentHTML`（T9）↔ `runRerender`（T15）。
