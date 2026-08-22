# Public Comment Experience Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace the pre-integration public API with focusable/ordered threads, server preview, page subscriptions, safe public feeds/caching, and a GitHub avatar proxy, then ship v0.1.3.

**Status:** Implemented and verified; release steps remain until v0.1.3 artifacts are published.

**Architecture:** Keep domain rules in `internal/comment` and `internal/notify`, PostgreSQL state and locking in `internal/store`, and HTTP parsing/caching in `internal/httpapi`. Viewer-independent cached routes are registered before session middleware; viewer-dependent routes remain in the no-store API group. A single v4 migration owns subscription/outbox schema and the recent-comments index.

**Tech Stack:** Go 1.26, Gin, pgx/PostgreSQL, Goose SQL migrations, Goldmark/Bluemonday, testify, standard `net/http`.

---

### Task 1: Migrate subscriptions, outbox recipients, and recent index

**Files:**
- Create: `migrations/00004_public_comment_features.sql`
- Modify: `internal/store/migrate_test.go`
- Modify: `internal/store/outbox.go`
- Test: `internal/store/outbox_test.go`

- [x] **Step 1: Write failing migration and outbox projection tests**

Add tests that migrate a v3 fixture containing owner/reply outbox rows, assert reply `recipient_user_id` equals the replied-to parent author, owner fields stay null, statuses/content remain byte-identical, the new kind/check/table/indexes exist, and Down→v3→Up succeeds. Add an `OutboxEmail` round-trip test for both new nullable IDs.

- [x] **Step 2: Run the RED tests**

Run:

```bash
env -u GOROOT TEST_DATABASE_URL="$TEST_DATABASE_URL" go test -race -count=1 -p 1 ./internal/store -run 'TestMigrate.*PublicComment|TestOutboxRecipientProjection' -v
```

Expected: FAIL because migration v4 and the outbox fields do not exist.

- [x] **Step 3: Add the migration**

Use the following schema contract:

```sql
CREATE TABLE page_subscriptions (
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    page_id bigint NOT NULL REFERENCES pages(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, page_id)
);
CREATE INDEX page_subscriptions_page_user_idx ON page_subscriptions (page_id, user_id);

ALTER TABLE email_outbox ADD COLUMN recipient_user_id bigint REFERENCES users(id);
ALTER TABLE email_outbox ADD COLUMN subscription_page_id bigint REFERENCES pages(id);
ALTER TABLE email_outbox DROP CONSTRAINT email_outbox_kind_check;
ALTER TABLE email_outbox ADD CONSTRAINT email_outbox_kind_check
    CHECK (kind IN ('owner_new_comment', 'reply', 'page_subscription'));

UPDATE email_outbox e
SET recipient_user_id = parent.user_id
FROM comments child
JOIN comments parent ON parent.id = child.parent_id
WHERE e.kind = 'reply' AND e.comment_id = child.id;

CREATE INDEX email_outbox_recipient_unsent_idx
    ON email_outbox (recipient_user_id, subscription_page_id, id)
    WHERE status IN ('pending', 'dead');
CREATE INDEX comments_recent_live_idx
    ON comments (created_at DESC, id DESC)
    WHERE deleted_at IS NULL;
```

Down deletes `page_subscription` rows before restoring the old kind constraint, then drops the new indexes, columns, and table.

- [x] **Step 4: Extend `OutboxEmail` and enqueue parameters**

Add:

```go
RecipientUserID   *int64
SubscriptionPageID *int64
```

to `OutboxEmail` and `EnqueueEmailParams`, include them in column/scan/insert lists, and keep nil valid for owner notifications.

- [x] **Step 5: Run GREEN and commit**

Run the RED command plus all store tests, then commit:

```bash
git add migrations/00004_public_comment_features.sql internal/store/migrate_test.go internal/store/outbox.go internal/store/outbox_test.go
git commit -m "feat(store): 添加页面订阅与通知收件人结构"
```

### Task 2: Replace thread cursors and add focus context

**Files:**
- Modify: `internal/store/comments.go`
- Modify: `internal/store/comments_test.go`
- Modify: `internal/comment/service.go`
- Modify: `internal/comment/service_test.go`
- Modify: `internal/httpapi/handlers_comments.go`
- Modify: `internal/httpapi/handlers_comments_test.go`
- Modify: `internal/httpapi/server.go`

- [x] **Step 1: Write RED tests for order and focus**

Cover asc/desc roots across pages, descendants always ascending, opaque cursors embedding order, legacy/malformed/mismatched cursors, deep focused replies, cross-page focus, deleted leaf 404, and a deleted placeholder with live descendants.

Use the target service API:

```go
func (s *Service) Thread(ctx context.Context, v *auth.Viewer, rawKey, rawOrder, cursor string, limit int) (*ThreadView, error)
func (s *Service) FocusThread(ctx context.Context, v *auth.Viewer, rawKey string, commentID int64) (*FocusThreadView, error)
```

- [x] **Step 2: Run RED**

```bash
env -u GOROOT TEST_DATABASE_URL="$TEST_DATABASE_URL" go test -race -count=1 -p 1 ./internal/store ./internal/comment ./internal/httpapi -run 'Test.*(ThreadOrder|FocusThread|CursorOrder)' -v
```

Expected: compile failures for the new order/focus APIs.

- [x] **Step 3: Implement ordered roots and versioned cursors**

Define a typed `store.CommentOrder` with only `asc` and `desc`. Build the SQL order/comparison from the validated enum, never raw request text. Encode new cursors as base64url JSON containing `v`, `order`, RFC3339Nano time, and ID. Reject old or mismatched cursors as `apperr.Invalid("cursor", "无效")`.

- [x] **Step 4: Implement focus root resolution**

Add a recursive parent CTE constrained by page ID that returns the root comment ID for a target. Load that root plus descendants, run `Assemble`, require the focused ID to survive pruning, and reuse the normal reactions/view projection.

- [x] **Step 5: Add HTTP parsing and routes**

Add `order` parsing to `/api/pages/thread` and register:

```go
api.GET("/pages/thread/focus", h.getFocusedThread)
```

The response contains `page`, `comments`, `focus_comment_id`, and `total_comments`.

- [x] **Step 6: Run GREEN and commit**

Run the focused command and full store/comment/httpapi race suites, then commit:

```bash
git add internal/store/comments.go internal/store/comments_test.go internal/comment/service.go internal/comment/service_test.go internal/httpapi/handlers_comments.go internal/httpapi/handlers_comments_test.go internal/httpapi/server.go
git commit -m "feat(api): 支持评论排序与深链接定位"
```

### Task 3: Add validation fields and server Markdown preview

**Files:**
- Modify: `internal/httpapi/errors.go`
- Modify: `internal/httpapi/errors_test.go`
- Modify: `internal/httpapi/handlers_comments.go`
- Modify: `internal/httpapi/handlers_comments_test.go`
- Modify: `internal/httpapi/helpers_test.go`
- Modify: `internal/httpapi/server.go`
- Modify: `internal/comment/service.go`
- Modify: `internal/comment/service_test.go`

- [x] **Step 1: Write RED tests**

Assert validation JSON uses `field` plus `Validation.Msg` without a field prefix, while non-validation errors omit `field`. Preview tests cover auth, ban, Origin/JSON, empty/10,000/10,001 rune bodies, exact equality with publish rendering, no DB/outbox writes, and 30/min independent limiting.

- [x] **Step 2: Run RED**

```bash
env -u GOROOT TEST_DATABASE_URL="$TEST_DATABASE_URL" go test -race -count=1 -p 1 ./internal/comment ./internal/httpapi -run 'Test.*(ValidationField|Preview)' -v
```

- [x] **Step 3: Implement error projection and preview**

Extend `errorDetail` with:

```go
Field string `json:"field,omitempty"`
```

For `apperr.Validation`, set `Field=v.Field` and `Message=v.Msg`. Add `Service.Preview` that calls only `NormalizeBody` and `markdown.Render`. Add a dedicated injectable `PreviewLimiter` defaulting to `ratelimit.New(30, time.Minute)` and route `POST /api/comments/preview` behind login/not-banned middleware.

- [x] **Step 4: Run GREEN and commit**

```bash
git add internal/httpapi/errors.go internal/httpapi/errors_test.go internal/httpapi/handlers_comments.go internal/httpapi/handlers_comments_test.go internal/httpapi/helpers_test.go internal/httpapi/server.go internal/comment/service.go internal/comment/service_test.go
git commit -m "feat(api): 添加一致的 Markdown 预览与字段错误"
```

### Task 4: Implement page subscriptions and comment-time desired state

**Files:**
- Create: `internal/store/subscriptions.go`
- Create: `internal/store/subscriptions_test.go`
- Modify: `internal/comment/service.go`
- Modify: `internal/comment/service_test.go`
- Modify: `internal/comment/view.go`
- Modify: `internal/httpapi/handlers_comments.go`
- Modify: `internal/httpapi/handlers_comments_test.go`
- Modify: `internal/httpapi/server.go`

- [x] **Step 1: Write RED store/service/HTTP tests**

Cover idempotent subscribe/unsubscribe, unknown page behavior, `viewer_subscribed`, required `subscribe_page`, comment+subscription rollback, no-email subscription persistence, ban/auth/origin rules, and rejection of standalone page creation/title overwrite.

- [x] **Step 2: Run RED**

```bash
env -u GOROOT TEST_DATABASE_URL="$TEST_DATABASE_URL" go test -race -count=1 -p 1 ./internal/store ./internal/comment ./internal/httpapi -run 'Test.*(PageSubscription|SubscribePage)' -v
```

- [x] **Step 3: Implement transaction-only store methods**

Provide exact methods:

```go
func (s *Store) SetPageSubscription(ctx context.Context, userID, pageID int64, subscribed bool) error
func (s *Store) IsPageSubscribed(ctx context.Context, userID, pageID int64) (bool, error)
func (s *Store) LockPageSubscribers(ctx context.Context, pageID, excludeUserID int64) ([]User, error)
func (s *Store) CancelPageSubscriptionMail(ctx context.Context, userID, pageID int64) error
```

Mutation/locking methods reject non-transaction stores where atomicity requires it. Subscriber rows and joined users are locked in stable user-ID order before outbox insertion.

- [x] **Step 4: Update comment and standalone subscription APIs**

Add `SubscribePage bool` to create params/request and make it the desired final state inside the existing create transaction. Add `ViewerSubscribed` to `PageView`. Implement `PUT /api/pages/subscription` with `{key,subscribed}` for existing pages and return `{subscribed}`.

- [x] **Step 5: Run GREEN and commit**

```bash
git add internal/store/subscriptions.go internal/store/subscriptions_test.go internal/comment/service.go internal/comment/service_test.go internal/comment/view.go internal/httpapi/handlers_comments.go internal/httpapi/handlers_comments_test.go internal/httpapi/server.go
git commit -m "feat(comments): 添加单篇讨论订阅"
```

### Task 5: Extend notification policy, templates, and scoped unsubscribe

**Files:**
- Modify: `internal/notify/recipients.go`
- Modify: `internal/notify/recipients_test.go`
- Modify: `internal/notify/notifier.go`
- Modify: `internal/notify/notifier_test.go`
- Modify: `internal/notify/template.go`
- Modify: `internal/notify/template_test.go`
- Create: `internal/notify/templates/page_subscription.txt`
- Create: `internal/notify/templates/page_subscription.html`
- Modify: `internal/notify/unsubscribe.go`
- Modify: `internal/notify/unsubscribe_test.go`
- Modify: `internal/httpapi/handlers_unsubscribe.go`
- Modify: `internal/httpapi/handlers_unsubscribe_test.go`
- Modify: `internal/httpapi/handlers_me.go`
- Modify: `internal/httpapi/handlers_me_test.go`
- Modify: `internal/store/users.go`
- Modify: `internal/store/users_test.go`

- [x] **Step 1: Write RED policy and transaction tests**

Cover owner→reply→subscription priority, case-insensitive trimmed-email dedupe, author/banned/no-email/global-off exclusion, root/reply page subjects, scoped token purpose separation, page-only unsubscribe, global-off cancellation, audit-free rollback, and reverse worker/unsubscribe interleavings using DB-observable lock waits rather than sleeps.

- [x] **Step 2: Run RED**

```bash
env -u GOROOT TEST_DATABASE_URL="$TEST_DATABASE_URL" go test -race -count=1 -p 1 ./internal/store ./internal/notify ./internal/httpapi -run 'Test.*(PageSubscription|ScopedUnsubscribe|NotifyRepliesCancels)' -v
```

- [x] **Step 3: Add notification kind and recipient projection**

Add `KindPageSubscription`. Resolve base owner/reply recipients, load locked page subscribers, and deduplicate by `strings.ToLower(strings.TrimSpace(email))` in priority order. Enqueue user/page identifiers for reply/page rows.

- [x] **Step 4: Add page template and scoped tokens**

Represent parsed tokens as:

```go
type UnsubscribeScope struct {
    Kind string
    UserID int64
    PageID *int64
}
```

Sign distinct canonical payloads for `global` and `page`. Page email gets page-specific List-Unsubscribe headers; reply retains global scope.

- [x] **Step 5: Make disable/unsubscribe atomic with outbox cancellation**

Global disable updates the user and cancels pending/dead reply/page rows in one transaction. Page unsubscribe deletes the subscription and cancels matching unsent page rows in one transaction. Preserve sent rows and return idempotent success for absent subscriptions/users where the existing unsubscribe endpoint did so.

- [x] **Step 6: Run high-count concurrency GREEN and commit**

```bash
env -u GOROOT TEST_DATABASE_URL="$TEST_DATABASE_URL" go test -race -count=20 -p 1 ./internal/store ./internal/notify ./internal/httpapi -run 'Test.*(PageSubscription|ScopedUnsubscribe|NotifyRepliesCancels)' -v
git add internal/store/users.go internal/store/users_test.go internal/notify internal/httpapi/handlers_unsubscribe.go internal/httpapi/handlers_unsubscribe_test.go internal/httpapi/handlers_me.go internal/httpapi/handlers_me_test.go
git commit -m "feat(notify): 支持单篇订阅通知与作用域退订"
```

### Task 6: Add sessionless recent/count caching

**Files:**
- Modify: `internal/store/comments.go`
- Modify: `internal/store/comments_test.go`
- Modify: `internal/comment/service.go`
- Modify: `internal/comment/service_test.go`
- Create: `internal/httpapi/handlers_public.go`
- Create: `internal/httpapi/handlers_public_test.go`
- Modify: `internal/httpapi/middleware.go`
- Modify: `internal/httpapi/middleware_test.go`
- Modify: `internal/httpapi/server.go`

- [x] **Step 1: Write RED safe-projection and cache tests**

Recent tests cover stable desc pagination, live-only filtering, default/max limits, no email/body_md/viewer fields, and empty arrays. HTTP tests send valid-near-expiry, expired, and forged session cookies and assert no `Set-Cookie`, no credential CORS header, exact Origin/Vary, ETag/304, and cache directives for both recent and counts.

- [x] **Step 2: Run RED**

```bash
env -u GOROOT TEST_DATABASE_URL="$TEST_DATABASE_URL" go test -race -count=1 -p 1 ./internal/store ./internal/comment ./internal/httpapi -run 'Test.*(RecentComments|PublicCountsCache)' -v
```

- [x] **Step 3: Implement recent store/service projection**

Query the partial index by `(created_at,id) < cursor`, join page/user, and expose a dedicated DTO. The public author avatar is the proxy URL based on `PUBLIC_URL`, internal user ID, and a purpose-bound HMAC capability.

- [x] **Step 4: Register exact public routes before sessions**

Register counts and recent before `r.Use(d.Sessions.Middleware())`. Use exact allowed Origins, omit `Access-Control-Allow-Credentials`, set `Vary: Origin`, marshal deterministic JSON, derive a quoted SHA-256 ETag, honor `If-None-Match`, and set `public, max-age=30, stale-while-revalidate=60`.

- [x] **Step 5: Run GREEN and commit**

```bash
git add internal/store/comments.go internal/store/comments_test.go internal/comment/service.go internal/comment/service_test.go internal/httpapi/handlers_public.go internal/httpapi/handlers_public_test.go internal/httpapi/middleware.go internal/httpapi/middleware_test.go internal/httpapi/server.go
git commit -m "feat(api): 添加可缓存的公开评论读取接口"
```

### Task 7: Add the hardened avatar proxy and public avatar URLs

**Files:**
- Create: `internal/httpapi/handlers_avatar.go`
- Create: `internal/httpapi/handlers_avatar_test.go`
- Modify: `internal/httpapi/server.go`
- Modify: `internal/httpapi/helpers_test.go`
- Modify: `internal/comment/service.go`
- Modify: `internal/comment/view.go`
- Modify: `internal/httpapi/handlers_me.go`
- Modify: `internal/httpapi/handlers_me_test.go`

- [x] **Step 1: Write RED proxy and projection tests**

Use an injected `AvatarClient`. Test HMAC capability validation, exact HTTPS host validation, no userinfo/custom port, no auth/cookie forwarding, same-origin redirect only, timeout, 2 MiB+1 rejection, JPEG/PNG/WebP/GIF acceptance, SVG/text rejection, fixed private errors, ETag/304, one-hour cache, and no session cookie mutation. Assert thread/focus/recent/me user projections use `{PUBLIC_URL}/avatar/{id}/{token}`.

- [x] **Step 2: Run RED**

```bash
env -u GOROOT TEST_DATABASE_URL="$TEST_DATABASE_URL" go test -race -count=1 -p 1 ./internal/comment ./internal/httpapi -run 'Test.*Avatar' -v
```

- [x] **Step 3: Implement proxy boundary**

Add `AvatarClient *http.Client` to `Deps`, defaulting to a clone with a short timeout and exact-origin redirect policy. Parse stored URLs before requesting, set only `Accept`, use `io.LimitReader` with a 2 MiB+1 sentinel, detect/validate MIME, hash bytes for ETag, and return fixed `not_found`/`bad_gateway` bodies without upstream text.

- [x] **Step 4: Replace public avatar projections**

Centralize in `internal/comment/view.go`:

```go
func AvatarProxyURL(publicURL string, userID int64) string
```

and use it in comment/focus/recent/me responses. Do not change stored GitHub avatar URLs or importer behavior.

- [x] **Step 5: Run GREEN and commit**

```bash
git add internal/httpapi/handlers_avatar.go internal/httpapi/handlers_avatar_test.go internal/httpapi/server.go internal/httpapi/helpers_test.go internal/comment/service.go internal/comment/view.go internal/httpapi/handlers_me.go internal/httpapi/handlers_me_test.go
git commit -m "feat(api): 添加安全缓存的 GitHub 头像代理"
```

### Task 8: Documentation, adversarial review, and release verification

**Files:**
- Modify: `docs/api.md`
- Modify: `README.md`
- Modify: `docs/superpowers/specs/2026-08-20-blog-comment-backend-design.md`
- Modify: `docs/superpowers/specs/2026-08-22-public-comment-experience-design.md`
- Modify: `docs/superpowers/plans/2026-08-22-public-comment-experience.md`

- [x] **Step 1: Update documentation tests first**

Extend README/API literal contract tests to require order/focus/preview/recent/subscription/error field/cache/avatar/scoped unsubscribe and to retain the explicit no-image policy.

- [x] **Step 2: Run docs RED, then update docs**

Document complete request/response examples, breaking cursor behavior, `credentials: "omit"` for cached reads, migration/backfill, delivery dedupe, and operational cache/avatar limits. Mark the new spec implemented only after all gates pass.

- [x] **Step 3: Run full verification**

```bash
env -u GOROOT TEST_DATABASE_URL="$TEST_DATABASE_URL" go test -race -count=1 -p 1 ./...
env -u GOROOT go vet ./...
env -u GOROOT golangci-lint run ./...
env -u GOROOT go mod tidy -diff
env -u GOROOT go mod verify
env -u GOROOT go build ./...
git diff --check
go run golang.org/x/vuln/cmd/govulncheck@latest ./...
```

Run migration v3→v4→v3→v4 in a unique temporary database and prove cleanup. Run high-risk notification/thread/session/cache tests with `-race -count=20 -p 1`.

- [x] **Step 4: Perform independent spec and quality/security review**

Review every requirement against the design, then review auth/CORS/cache/outbox locks/SSRF/privacy adversarially. Fix every Critical or Important with a new RED test and separate commit; rerun all gates.

- [x] **Step 5: Commit docs**

```bash
git add README.md docs/api.md docs/superpowers/specs/2026-08-20-blog-comment-backend-design.md docs/superpowers/specs/2026-08-22-public-comment-experience-design.md docs/superpowers/plans/2026-08-22-public-comment-experience.md
git commit -m "docs: 说明公开评论体验与订阅接口"
```

### Task 9: Publish v0.1.3

**Files:**
- No source changes unless release review finds a required fix.

- [ ] **Step 1: Verify release state**

Confirm clean `main`, remote URL, commits since v0.1.2, CI/release workflow tag rules, and no version manifest drift.

- [ ] **Step 2: Push main and wait for CI/Docker main build**

```bash
git push origin main
gh run list --branch main --limit 10
```

Wait for required main workflows to succeed before tagging. The main run alone publishes `latest`; the later tag run publishes semver tags and deterministically refreshes the shared `sha-*` tag without a concurrent writer.

- [ ] **Step 3: Tag and create the release**

```bash
gh release create v0.1.3 --target main --title 'v0.1.3' --generate-notes
```

- [ ] **Step 4: Verify published artifacts**

Wait for the tag Docker workflow. Verify the GitHub release and `ghcr.io/senshinya/blog-comment:0.1.3` multi-architecture manifest (`linux/amd64`, `linux/arm64`) plus the expected `0.1` and `latest` tags. Re-read external state after any network failure.
