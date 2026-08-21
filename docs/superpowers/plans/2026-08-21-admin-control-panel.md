# Owner Control Panel Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build a modern `/admin` control panel that only the configured GitHub owner can enter and that covers moderation, email operations, persistent import/rerender jobs, system checks, and audit history.

**Architecture:** Keep one Go binary and one PostgreSQL database. Server-render the owner-only shell from embedded templates, use small same-origin JavaScript modules for tables and job polling, and put management rules in a new `internal/admin` package. Persist long-running jobs and audit entries in PostgreSQL; reuse the existing importer and rerender engines through structured reporter interfaces.

**Tech Stack:** Go 1.25, Gin, `html/template`, embedded CSS/ES modules, pgx/PostgreSQL, existing GitHub OAuth, existing importer/Markdown/SMTP packages, Testify, real-PostgreSQL integration tests.

---

## Execution notes

- Baseline commit: `e6574b1` (`docs: 设计站长控制面板`).
- Design source: `docs/superpowers/specs/2026-08-21-admin-control-panel-design.md`.
- Run Go commands with `env -u GOROOT`; the local shell may contain a stale `GOROOT`.
- Database tests use `TEST_DATABASE_URL=postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable`.
- Any multi-package database test must include `-p 1`; packages share and truncate one test database.
- Do not log or persist GitHub tokens, OAuth codes, SMTP credentials, database DSNs, email search terms, comment search terms, mail bodies, or raw SMTP/upstream errors.
- The local machine has no Docker. Run Docker build in CI or another Docker-capable environment and report that distinction accurately.
- After each task, inspect `git status --short` and stage only the files named by that task.

## Locked file map

### Database and store

- `migrations/00003_admin_control_panel.sql`: `admin_jobs`, `admin_audit_logs`, constraints, active-job uniqueness, and admin search indexes.
- `internal/store/admin_jobs.go`: job CRUD, transitions, cancellation, dry-run lookup, advisory runner lock.
- `internal/store/admin_audit.go`: append-only audit writes and cursor query.
- `internal/store/admin_queries.go`: overview, comments, users, and outbox admin queries.
- Existing `internal/store/comments.go`, `users.go`, and `outbox.go`: state-changing primitives needed by the panel.

### Domain and long-running work

- `internal/admin/service.go`: owner authorization, validation, moderation commands, mail controls, and audit orchestration.
- `internal/admin/jobs.go`: job parameter normalization, enqueue/cancel/retry rules, dry-run gate.
- `internal/admin/runner.go`: singleton runner, claim loop, cancellation, recovery, progress persistence.
- `internal/admin/executors.go`: importer/rerender adapters and dependency construction.
- `internal/admin/system.go`: safe config status and bounded connectivity checks.
- `internal/admin/sanitize.go`: bounded public operational error classifications.
- `internal/maintenance/rerender.go`: reusable rerender engine shared by CLI and admin jobs.
- `internal/importer/reporter.go`: structured, bounded import progress.
- `internal/importer/runtime.go`: reusable GraphQL endpoint validation and HTTP client construction.

### HTTP and UI

- `internal/httpapi/handlers_admin_*.go`: page, overview, query, mutation, jobs, and system handlers split by responsibility.
- `internal/httpapi/adminui/`: embedded templates, styles, ES modules, and local icons.
- `internal/httpapi/server.go`: route groups, exact-origin policy, admin pages/API.
- `internal/httpapi/middleware.go`: multi-origin admin check and admin CSP/no-store headers.
- `internal/auth/state.go`, `github.go`: signed admin OAuth purpose and strict owner branch.
- `cmd/blog-comment/serve.go`: construct admin service/runner and join lifecycle.
- `cmd/blog-comment/import_giscus.go`, `rerender.go`: thin CLI adapters over shared engines.

## Phase 1 — Data and strict owner entry

### Task 1: Add the admin schema

**Files:**
- Create: `migrations/00003_admin_control_panel.sql`
- Modify: `internal/store/storetest/storetest.go`
- Modify: `internal/store/migrate_test.go`

- [ ] **Step 1: Write the failing migration assertions**

Extend `TestMigrate_CreatesTablesAndIsIdempotent` with both new tables and add constraint assertions:

```go
for _, table := range []string{
	"users", "sessions", "pages", "comments", "reactions", "email_outbox",
	"admin_jobs", "admin_audit_logs",
} {
	var exists bool
	err := s.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists)
	require.NoError(t, err)
	assert.True(t, exists, "表 %s 应存在", table)
}

owner, err := s.UpsertUserFromOAuth(ctx, store.UpsertUserParams{
	GitHubID: 1, Login: "owner", AvatarURL: "https://avatars.githubusercontent.com/u/1",
})
require.NoError(t, err)
var firstID int64
err = s.QueryRow(ctx, `
	INSERT INTO admin_jobs (kind, status, params, requested_by)
	VALUES ('rerender', 'queued', '{}'::jsonb, $1)
	RETURNING id`, owner.ID).Scan(&firstID)
require.NoError(t, err)
var secondID int64
err = s.QueryRow(ctx, `
	INSERT INTO admin_jobs (kind, status, params, requested_by)
	VALUES ('import_giscus', 'running', '{}'::jsonb, $1)
	RETURNING id`, owner.ID).Scan(&secondID)
require.Error(t, err, "queued/running 全表只能有一条")
```

Seed user `id=1` before the constraint assertion. Update `storetest.Open` to truncate `admin_audit_logs, admin_jobs` before tables they reference.

- [ ] **Step 2: Run the migration test and observe RED**

Run:

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 ./internal/store -run TestMigrate -v
```

Expected: FAIL because `admin_jobs` and `admin_audit_logs` do not exist.

- [ ] **Step 3: Create migration `00003_admin_control_panel.sql`**

Use these exact invariants:

```sql
-- +goose Up
CREATE TABLE admin_jobs (
    id                  bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind                text NOT NULL CHECK (kind IN ('import_giscus', 'rerender')),
    status              text NOT NULL CHECK (status IN ('queued', 'running', 'succeeded', 'failed', 'cancelled', 'interrupted')),
    params              jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (octet_length(params::text) <= 16384),
    progress            jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (octet_length(progress::text) <= 65536),
    result              jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (octet_length(result::text) <= 65536),
    error_code          text,
    error_summary       text CHECK (char_length(error_summary) <= 2048),
    requested_by        bigint NOT NULL REFERENCES users(id),
    retry_of            bigint REFERENCES admin_jobs(id),
    cancel_requested_at timestamptz,
    started_at          timestamptz,
    finished_at         timestamptz,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX admin_jobs_one_active_idx
    ON admin_jobs ((true)) WHERE status IN ('queued', 'running');
CREATE INDEX admin_jobs_created_idx ON admin_jobs (created_at DESC, id DESC);

CREATE TABLE admin_audit_logs (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    actor_user_id bigint NOT NULL REFERENCES users(id),
    action        text NOT NULL,
    resource_type text NOT NULL CHECK (resource_type IN ('comment', 'user', 'outbox', 'job', 'system')),
    resource_id   text,
    outcome       text NOT NULL CHECK (outcome IN ('succeeded', 'rejected', 'failed')),
    metadata      jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (octet_length(metadata::text) <= 8192),
    request_id    text NOT NULL CHECK (char_length(request_id) <= 64),
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX admin_audit_created_idx ON admin_audit_logs (created_at DESC, id DESC);
CREATE INDEX users_lower_email_idx ON users (lower(email)) WHERE email IS NOT NULL;
CREATE INDEX outbox_lower_email_idx ON email_outbox (lower(to_email));

-- +goose Down
DROP INDEX outbox_lower_email_idx;
DROP INDEX users_lower_email_idx;
DROP TABLE admin_audit_logs;
DROP TABLE admin_jobs;
```

- [ ] **Step 4: Run migration and full store tests**

Run:

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 ./internal/store/... -v
```

Expected: PASS, including migration idempotence and truncation of the two new tables.

- [ ] **Step 5: Commit**

```bash
git add migrations/00003_admin_control_panel.sql internal/store/storetest/storetest.go internal/store/migrate_test.go
git commit -m "feat(store): 添加管理任务与审计表"
```

### Task 2: Implement job and audit persistence primitives

**Files:**
- Create: `internal/store/admin_jobs.go`
- Create: `internal/store/admin_jobs_test.go`
- Create: `internal/store/admin_audit.go`
- Create: `internal/store/admin_audit_test.go`
- Modify: `internal/apperr/apperr.go`
- Modify: `internal/httpapi/errors.go`
- Modify: `internal/httpapi/errors_test.go`

- [ ] **Step 1: Write RED tests for transitions, concurrency, audit, and conflict mapping**

Define tests that prove:

```go
job, err := st.CreateAdminJob(ctx, store.CreateAdminJobParams{
	Kind: "rerender", Params: map[string]any{"batch": 500}, RequestedBy: owner.ID,
})
require.NoError(t, err)
assert.Equal(t, "queued", job.Status)

_, err = st.CreateAdminJob(ctx, store.CreateAdminJobParams{
	Kind: "import_giscus", Params: map[string]any{"repo": "a/b", "dry_run": true}, RequestedBy: owner.ID,
})
assert.ErrorIs(t, err, apperr.ErrConflict)

claimed, err := st.ClaimAdminJob(ctx)
require.NoError(t, err)
require.NotNil(t, claimed)
assert.Equal(t, "running", claimed.Status)

status, err := st.CancelOrRequestAdminJob(ctx, claimed.ID)
require.NoError(t, err)
assert.Equal(t, "running", status)
require.NoError(t, st.FinishAdminJob(ctx, claimed.ID, store.FinishAdminJobParams{
	Status: "cancelled", Result: map[string]any{"processed": 4},
}))
```

Also race two goroutines creating active jobs and assert exactly one succeeds; insert/query audit entries by descending `(created_at,id)`; assert oversized JSON and invalid transitions fail; assert `apperr.ErrConflict` maps to HTTP 409 with code `conflict`.

- [ ] **Step 2: Run focused tests and observe RED**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 ./internal/store ./internal/httpapi \
  -run 'TestAdminJob|TestAdminAudit|TestErrors_Conflict' -v
```

Expected: compile failure for missing store types and `apperr.ErrConflict`.

- [ ] **Step 3: Implement the store API and stable conflict error**

Use these public shapes:

```go
type AdminJob struct {
	ID int64
	Kind, Status string
	Params, Progress, Result map[string]any
	ErrorCode, ErrorSummary *string
	RequestedBy int64
	RetryOf *int64
	CancelRequestedAt, StartedAt, FinishedAt *time.Time
	CreatedAt, UpdatedAt time.Time
}

type CreateAdminJobParams struct {
	Kind string
	Params map[string]any
	RequestedBy int64
	RetryOf *int64
}

type FinishAdminJobParams struct {
	Status string
	Result map[string]any
	ErrorCode, ErrorSummary *string
}

func (s *Store) CreateAdminJob(context.Context, CreateAdminJobParams) (*AdminJob, error)
func (s *Store) ClaimAdminJob(context.Context) (*AdminJob, error)
func (s *Store) GetAdminJob(context.Context, int64) (*AdminJob, error)
func (s *Store) UpdateAdminJobProgress(context.Context, int64, map[string]any) error
func (s *Store) CancelOrRequestAdminJob(context.Context, int64) (string, error)
func (s *Store) FinishAdminJob(context.Context, int64, FinishAdminJobParams) error
func (s *Store) InterruptRunningAdminJobs(context.Context) (int64, error)
func (s *Store) HasRecentImportDryRun(context.Context, int64, map[string]any, time.Time) (bool, error)
func (s *Store) ListAdminJobs(context.Context, int64, int, string, string) ([]AdminJob, error)
```

Map PostgreSQL unique violation `admin_jobs_one_active_idx` to `apperr.ErrConflict`. `ClaimAdminJob` must change `queued` to `running` in one `UPDATE ... WHERE id=(SELECT ... FOR UPDATE SKIP LOCKED) RETURNING` statement. `CancelOrRequestAdminJob` changes queued directly to cancelled with `finished_at`, but only sets `cancel_requested_at` for running work and returns the prior status. Finish only accepts terminal states and only updates a `running` row.

Audit API:

```go
type AdminAudit struct {
	ID, ActorUserID int64
	Action, ResourceType, Outcome, RequestID string
	ResourceID *string
	Metadata map[string]any
	CreatedAt time.Time
}

type AdminAuditQuery struct {
	BeforeID int64
	Limit int
	Action, ResourceType, Outcome string
}

func (s *Store) InsertAdminAudit(context.Context, AdminAudit) error
func (s *Store) QueryAdminAudit(context.Context, AdminAuditQuery) ([]AdminAudit, error)
```

Add `ErrConflict = errors.New("状态冲突")` and map it to HTTP 409.

- [ ] **Step 4: Run focused and package tests**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 -p 1 ./internal/store/... ./internal/httpapi/... -v
```

Expected: PASS; concurrency test reports one success and one conflict without a race.

- [ ] **Step 5: Commit**

```bash
git add internal/store/admin_jobs.go internal/store/admin_jobs_test.go \
  internal/store/admin_audit.go internal/store/admin_audit_test.go \
  internal/apperr/apperr.go internal/httpapi/errors.go internal/httpapi/errors_test.go
git commit -m "feat(store): 实现管理任务与审计状态机"
```

### Task 3: Add strict owner-only admin OAuth intent

**Files:**
- Modify: `internal/auth/state.go`
- Modify: `internal/auth/state_test.go`
- Modify: `internal/auth/github.go`
- Modify: `internal/auth/github_test.go`
- Modify: `cmd/blog-comment/serve.go`
- Modify: `cmd/blog-comment/serve_test.go`

- [ ] **Step 1: Write RED tests for owner and non-owner admin login**

Add a fake GitHub server whose `/user` ID is configurable and whose `/user/emails` calls are counted. Assert:

```go
q, stateCookie := e.startAdminLogin(t)
w := e.callback(t, "good-code", q.Get("state"), stateCookie)
require.Equal(t, http.StatusSeeOther, w.Code)
assert.Equal(t, "https://comment.example.com/admin", w.Header().Get("Location"))
require.NotNil(t, cookieNamed(w, auth.CookieName))
```

For a non-owner ID, assert redirect to `/admin/access-denied`, no session cookie, zero email requests, and zero users in the database. Feed OAuth/token/user errors containing code, token, and email fixtures into a captured logger and assert none appear. Keep all existing comment-login tests unchanged and green.

- [ ] **Step 2: Run auth tests and observe RED**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 ./internal/auth -run 'TestGitHub_(Admin|FullFlow)' -v
```

Expected: compile failure because `AdminLogin` and OAuth purpose do not exist.

- [ ] **Step 3: Implement signed purpose and owner branch**

Add:

```go
type oauthPurpose string

const (
	purposeComment oauthPurpose = "comment"
	purposeAdmin   oauthPurpose = "admin"
)

type oauthState struct {
	State string `json:"s"`
	ReturnTo string `json:"r"`
	Exp int64 `json:"e"`
	Purpose oauthPurpose `json:"p,omitempty"`
}
```

`verifyState` must treat an empty purpose as `comment` and reject every other value. Extend `GitHubConfig`/`GitHub` with `OwnerGitHubID` and `PublicURL`. Refactor login creation into an unexported `login(c, purpose, returnTo)`; existing `Login` uses safe blog `return_to`, while `AdminLogin` always uses `PublicURL + "/admin"`.

In `Callback`, fetch `/user` first. For admin purpose and a mismatched ID, clear the state cookie and redirect without fetching emails, upserting, or issuing a session. Add an injected logger to `GitHubConfig`; callback failures log only the fixed reason and a stable error class, never raw OAuth/upstream errors. Pass `OwnerGitHubID` and the service logger from `serve.go`.

- [ ] **Step 4: Run auth, command, and full focused regression tests**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 -p 1 ./internal/auth ./internal/httpapi ./cmd/blog-comment -v
```

Expected: PASS; existing comment callback still returns to `SITE_ORIGIN`.

- [ ] **Step 5: Commit**

```bash
git add internal/auth/state.go internal/auth/state_test.go internal/auth/github.go \
  internal/auth/github_test.go cmd/blog-comment/serve.go cmd/blog-comment/serve_test.go
git commit -m "feat(auth): 增加仅站长可用的管理登录"
```

### Task 4: Serve a secure admin shell and preserve both exact origins

**Files:**
- Create: `internal/httpapi/adminui/embed.go`
- Create: `internal/httpapi/adminui/templates/shell.html`
- Create: `internal/httpapi/adminui/templates/login.html`
- Create: `internal/httpapi/adminui/templates/access_denied.html`
- Create: `internal/httpapi/adminui/assets/admin.css`
- Create: `internal/httpapi/adminui/assets/common.js`
- Create: `internal/httpapi/adminui/embed_test.go`
- Create: `internal/httpapi/handlers_admin_pages.go`
- Create: `internal/httpapi/handlers_admin_pages_test.go`
- Modify: `internal/httpapi/middleware.go`
- Modify: `internal/httpapi/middleware_test.go`
- Modify: `internal/httpapi/server.go`
- Modify: `internal/httpapi/server_test.go`
- Modify: `internal/httpapi/helpers_test.go`

- [ ] **Step 1: Write RED route, header, render, and origin tests**

Cover:

```go
w := e.do(http.MethodGet, "/admin", nil)
assert.Equal(t, http.StatusOK, w.Code)
assert.Contains(t, w.Body.String(), "/admin/login")
assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
assert.Contains(t, w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'")

_, ownerCookie := e.loginAs(e.cfg.OwnerGitHubID, "owner")
w = e.do(http.MethodGet, "/admin", nil, ownerCookie)
assert.Equal(t, http.StatusOK, w.Code)
assert.Contains(t, w.Body.String(), "data-admin-page=\"overview\"")
```

Assert non-owner receives 403 HTML, `/admin/login` redirects to GitHub with admin state, assets contain immutable cache headers, `POST /api/admin/users/:id/ban` accepts both exact `SITE_ORIGIN` and exact `PUBLIC_URL` but rejects missing, suffix, prefix, and attacker origins. Add the same dual-origin test for `POST /auth/logout`, because the admin shell must be able to end its session from `PUBLIC_URL` without breaking blog-origin logout.

- [ ] **Step 2: Run HTTP tests and observe RED**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 ./internal/httpapi -run 'TestAdminPage|TestAdminOrigin|TestAdminUI' -v
```

Expected: 404s for `/admin` and missing admin assets.

- [ ] **Step 3: Implement route groups and secure rendering**

Add a strict helper:

```go
func CheckOrigins(origins ...string) gin.HandlerFunc {
	allowed := make(map[string]struct{}, len(origins))
	for _, origin := range origins {
		allowed[origin] = struct{}{}
	}
	return func(c *gin.Context) {
		if c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead || c.Request.Method == http.MethodOptions {
			c.Next()
			return
		}
		if _, ok := allowed[c.GetHeader("Origin")]; !ok {
			writeError(c, apperr.ErrForbidden)
			return
		}
		if c.Request.ContentLength != 0 && c.ContentType() != "application/json" {
			writeError(c, apperr.ErrForbidden)
			return
		}
		c.Next()
	}
}
```

Keep `CheckOrigin(origin)` as a wrapper. Register ordinary `/api` routes with `SITE_ORIGIN`; register `/api/admin` as a sibling group with `CheckOrigins(PUBLIC_URL, SITE_ORIGIN)` and `RequireOwner`. Change `/auth/logout` to the same two exact configured origins. Register `/admin/login` to `GitHub.AdminLogin`; render login for anonymous `/admin`, shell for owner, and generic 403 for other sessions.

Extend the HTTP test helper with `doFrom(method, path string, body any, origin string, cookies ...*http.Cookie)`; keep `do` delegating to `doFrom` with `SITE_ORIGIN` so every existing test retains its behavior.

Admin HTML CSP must contain only self scripts/styles/connect, GitHub avatar images, no frames/base, and no inline script. Validate avatar URLs in `adminui.SafeAvatarURL`; only `https://avatars.githubusercontent.com` without userinfo passes.

- [ ] **Step 4: Run HTTP and auth regression tests**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 -p 1 ./internal/httpapi/... ./internal/auth/... -v
```

Expected: PASS; existing blog-origin writes remain accepted.

- [ ] **Step 5: Commit**

```bash
git add internal/httpapi/adminui internal/httpapi/handlers_admin_pages.go \
  internal/httpapi/handlers_admin_pages_test.go internal/httpapi/middleware.go \
  internal/httpapi/middleware_test.go internal/httpapi/server.go \
  internal/httpapi/server_test.go internal/httpapi/helpers_test.go
git commit -m "feat(httpapi): 提供安全的站长控制面板入口"
```

## Phase 2 — Moderation, email search, and audit

### Task 5: Add overview statistics and the admin service boundary

**Files:**
- Create: `internal/store/admin_queries.go`
- Create: `internal/store/admin_queries_test.go`
- Create: `internal/admin/service.go`
- Create: `internal/admin/service_test.go`
- Create: `internal/httpapi/handlers_admin_overview.go`
- Create: `internal/httpapi/handlers_admin_overview_test.go`
- Create: `internal/httpapi/handlers_admin_audit.go`
- Create: `internal/httpapi/handlers_admin_audit_test.go`
- Modify: `internal/httpapi/server.go`
- Modify: `internal/httpapi/helpers_test.go`
- Modify: `cmd/blog-comment/serve.go`
- Modify: `cmd/blog-comment/serve_test.go`

- [ ] **Step 1: Write RED overview tests**

Seed live/deleted comments, users, bans, pending/dead mail, audit entries, and a job. Assert exact totals and owner-only JSON:

```go
w := e.do(http.MethodGet, "/api/admin/overview", nil, ownerCookie)
require.Equal(t, http.StatusOK, w.Code)
body := decodeJSON[admin.Overview](t, w)
assert.Equal(t, int64(3), body.Comments.Total)
assert.Equal(t, int64(1), body.Comments.Deleted)
assert.Equal(t, int64(1), body.Mail.Dead)
assert.Equal(t, "test", body.Version)
```

Anonymous and non-owner must receive 401/403 without count fields.

Add `POST /api/admin/audit/query` coverage for descending cursor pagination and filters by safe action/resource/outcome fields. Assert the response contains no email, search text, comment body, or job secret fixture.

- [ ] **Step 2: Run focused tests and observe RED**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 -p 1 ./internal/store ./internal/admin ./internal/httpapi \
  -run 'TestAdminOverview|TestOverview' -v
```

Expected: missing package/type failures.

- [ ] **Step 3: Implement overview query and service**

Use:

```go
type AdminOverviewCounts struct {
	CommentsTotal, CommentsRecent, CommentsDeleted int64
	UsersTotal, UsersBanned, UsersRecentActive int64
	MailPending, MailDead int64
	OldestPendingAt *time.Time
}

func (s *Store) GetAdminOverview(ctx context.Context, since time.Time) (*AdminOverviewCounts, error)
```

Return the counts from one bounded SQL statement with scalar subqueries. Define `admin.Actor{UserID int64; Owner bool}` and `Service{Store *store.Store; Version string; StartedAt time.Time}`. Every service method starts with `actor.requireOwner()` even though HTTP also checks.

`Overview` includes counts, latest job, five recent audit rows, version, and uptime; it never includes email addresses or raw errors. Add `Service.QueryAudit` over `QueryAdminAudit`, cap the limit at 100, and register the owner-only POST audit query handler.

- [ ] **Step 4: Run focused and full package tests**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 -p 1 ./internal/store/... ./internal/admin/... ./internal/httpapi/... ./cmd/blog-comment -v
```

Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/store/admin_queries.go internal/store/admin_queries_test.go \
  internal/admin/service.go internal/admin/service_test.go \
  internal/httpapi/handlers_admin_overview.go internal/httpapi/handlers_admin_overview_test.go \
  internal/httpapi/handlers_admin_audit.go internal/httpapi/handlers_admin_audit_test.go \
  internal/httpapi/server.go internal/httpapi/helpers_test.go cmd/blog-comment/serve.go cmd/blog-comment/serve_test.go
git commit -m "feat(admin): 添加控制面板概览"
```

### Task 6: Add comment search, delete, restore, and audit

**Files:**
- Modify: `internal/store/admin_queries.go`
- Modify: `internal/store/admin_queries_test.go`
- Modify: `internal/store/comments.go`
- Modify: `internal/store/comments_test.go`
- Create: `internal/admin/comments.go`
- Create: `internal/admin/comments_test.go`
- Create: `internal/httpapi/handlers_admin_comments.go`
- Create: `internal/httpapi/handlers_admin_comments_test.go`
- Modify: `internal/httpapi/server.go`

- [ ] **Step 1: Write RED search and state-transition tests**

Test body/login/page substring filters, live/deleted states, before-ID pagination, a 3-character search minimum where applicable, owner delete/restore, second delete/restore conflict, and audit rows. The response record must contain plain `body_md`, page key/title, parent ID, author data, and safe avatar URL, never `body_html`.

```go
result, err := svc.QueryComments(ctx, ownerActor, admin.CommentQuery{
	Search: "needle", State: "live", Limit: 50,
})
require.NoError(t, err)
require.Len(t, result.Items, 1)
assert.Equal(t, comment.ID, result.Items[0].ID)

require.NoError(t, svc.DeleteComment(ctx, ownerActor, comment.ID, "req-delete"))
require.NoError(t, svc.RestoreComment(ctx, ownerActor, comment.ID, "req-restore"))
```

- [ ] **Step 2: Run focused tests and observe RED**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 -p 1 ./internal/store ./internal/admin ./internal/httpapi \
  -run 'TestAdminComment|TestRestoreComment' -v
```

Expected: compile failures for comment query and restore APIs.

- [ ] **Step 3: Implement query and audited commands**

Define:

```go
type AdminCommentQuery struct {
	Search, State, PageKey string
	BeforeID int64
	Limit int
}

type AdminCommentRow struct {
	Comment Comment
	Author User
	PageKey, PageTitle string
}

func (s *Store) QueryAdminComments(context.Context, AdminCommentQuery) ([]AdminCommentRow, error)
func (s *Store) RestoreComment(context.Context, int64) error
```

The query uses parameterized `ILIKE` against `body_md`, login, and page key, orders by `c.id DESC`, and fetches `limit+1` for cursor detection. `RestoreComment` updates only `deleted_at IS NOT NULL` and maps no row to conflict after distinguishing a missing ID.

`admin.Service` performs delete/restore and `InsertAdminAudit` in the same `Store.Tx`. Audit metadata contains only `{"state":"deleted"}` or `{"state":"live"}`. HTTP query binds POST JSON and caps search at 200 runes and limit at 100.

- [ ] **Step 4: Run comment, admin, and worker regressions**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 -p 1 ./internal/store ./internal/admin ./internal/httpapi ./internal/comment ./internal/notify -v
```

Expected: PASS; restoring a comment does not change cancelled outbox rows.

- [ ] **Step 5: Commit**

```bash
git add internal/store/admin_queries.go internal/store/admin_queries_test.go \
  internal/store/comments.go internal/store/comments_test.go \
  internal/admin/comments.go internal/admin/comments_test.go \
  internal/httpapi/handlers_admin_comments.go internal/httpapi/handlers_admin_comments_test.go \
  internal/httpapi/server.go
git commit -m "feat(admin): 支持评论搜索删除与恢复"
```

### Task 7: Add user and full-email search with audited bans

**Files:**
- Modify: `internal/store/admin_queries.go`
- Modify: `internal/store/admin_queries_test.go`
- Create: `internal/admin/users.go`
- Create: `internal/admin/users_test.go`
- Create: `internal/httpapi/handlers_admin_users.go`
- Create: `internal/httpapi/handlers_admin_users_test.go`
- Modify: `internal/httpapi/handlers_admin.go`
- Modify: `internal/httpapi/handlers_admin_test.go`
- Modify: `internal/httpapi/server.go`
- Modify: `internal/comment/service.go`
- Modify: `internal/comment/service_test.go`

- [ ] **Step 1: Write RED email/privacy/search tests**

Cover case-insensitive exact and partial email, login, GitHub numeric ID, banned state, before-ID pagination, full email in owner results, and no email in 401/403 responses. Assert a fragment shorter than three characters is rejected, while a syntactically complete email uses exact matching even when its local part or domain is short.

```go
w := e.doFrom(http.MethodPost, "/api/admin/users/query", map[string]any{
	"search": "ALICE@EXAMPLE", "limit": 50,
}, e.cfg.PublicURL, ownerCookie)
require.Equal(t, http.StatusOK, w.Code)
assert.Contains(t, w.Body.String(), "Alice@example.com")
```

Ban/unban tests assert the user mutation and audit insert commit together, self-ban is rejected, reason is at most 500 runes, and `delete_comments=true` preserves existing lock-order tests.

- [ ] **Step 2: Run focused tests and observe RED**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 -p 1 ./internal/store ./internal/admin ./internal/httpapi \
  -run 'TestAdminUser|TestAdminBan' -v
```

Expected: user query and audited service methods are missing.

- [ ] **Step 3: Implement user query and move owner mutations into `internal/admin`**

Use:

```go
type AdminUserQuery struct {
	Search, State string
	BeforeID int64
	Limit int
}

type AdminUserRow struct {
	User User
	CommentCount int64
	LastCommentAt *time.Time
}

func (s *Store) QueryAdminUsers(context.Context, AdminUserQuery) ([]AdminUserRow, error)
```

Search `lower(email)`, `lower(login)`, or an exact parsed GitHub ID. Keep the original email casing in results. Implement `admin.Service.BanUser` and `UnbanUser` with owner validation and same-transaction audit. Move production handlers from `comment.Service` to `admin.Service`, then remove the now-duplicate owner ban/list methods and `AdminUserView` from `internal/comment`.

Do not include email/search text in audit metadata. Audit records use numeric user ID, action `user.ban`/`user.unban`, and safe booleans such as `delete_comments`.

- [ ] **Step 4: Run high-risk lock and full focused tests**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=20 -p 1 ./internal/store ./internal/admin ./internal/notify \
  -run 'Test.*(Ban|SoftDeleteUserComments|Reverse|Rerender)' -v
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 -p 1 ./internal/comment ./internal/httpapi -v
```

Expected: PASS with no deadlocks and no email in unauthorized responses.

- [ ] **Step 5: Commit**

```bash
git add internal/store/admin_queries.go internal/store/admin_queries_test.go \
  internal/admin/users.go internal/admin/users_test.go \
  internal/httpapi/handlers_admin_users.go internal/httpapi/handlers_admin_users_test.go \
  internal/httpapi/handlers_admin.go internal/httpapi/handlers_admin_test.go internal/httpapi/server.go \
  internal/comment/service.go internal/comment/service_test.go
git commit -m "feat(admin): 支持用户邮箱搜索与审计封禁"
```

### Task 8: Add outbox search, cancel, retry, and safe error classes

**Files:**
- Modify: `internal/store/admin_queries.go`
- Modify: `internal/store/admin_queries_test.go`
- Modify: `internal/store/outbox.go`
- Modify: `internal/store/outbox_test.go`
- Create: `internal/admin/outbox.go`
- Create: `internal/admin/outbox_test.go`
- Create: `internal/admin/sanitize.go`
- Create: `internal/admin/sanitize_test.go`
- Create: `internal/httpapi/handlers_admin_outbox.go`
- Create: `internal/httpapi/handlers_admin_outbox_test.go`
- Modify: `internal/httpapi/server.go`

- [ ] **Step 1: Write RED search, state, and secret-boundary tests**

Test full/partial case-insensitive recipient search, status/kind/time filters, full recipient email in owner results, absence of body fields, stable cursor, pending cancel, dead retry, and conflicts for sent/cancelled/wrong state.

Raw `last_error` fixtures must include an email, CRLF, `password=secret`, a DSN, and SMTP server text. Assert the API only returns one of `timeout`, `authentication_failed`, `connection_failed`, or `delivery_failed`, never raw text.

```go
w := e.doFrom(http.MethodPost, "/api/admin/outbox/query", map[string]any{
	"search": "Recipient@Example", "status": "dead", "limit": 50,
}, e.cfg.PublicURL, ownerCookie)
require.Equal(t, http.StatusOK, w.Code)
assert.Contains(t, w.Body.String(), "Recipient@Example.com")
assert.NotContains(t, w.Body.String(), "password=secret")
assert.NotContains(t, w.Body.String(), "body_text")
```

- [ ] **Step 2: Run focused tests and observe RED**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 -p 1 ./internal/store ./internal/admin ./internal/httpapi \
  -run 'TestAdminOutbox|TestClassifyDeliveryError' -v
```

Expected: missing query/control/classifier failures.

- [ ] **Step 3: Implement atomic controls and public classification**

Add:

```go
type AdminOutboxQuery struct {
	Search, Status, Kind string
	BeforeID int64
	Limit int
}

func (s *Store) QueryAdminOutbox(context.Context, AdminOutboxQuery) ([]OutboxEmail, error)
func (s *Store) CancelPendingEmail(context.Context, int64) error
func (s *Store) RetryDeadEmail(context.Context, int64, time.Time) error
```

`RetryDeadEmail` atomically changes only `dead` to `pending`, resets attempts to 0, clears `last_error` and `sent_at`, and sets `next_attempt_at=now`. Wrong states map to conflict after distinguishing missing ID.

`ClassifyDeliveryError` must never return raw input:

```go
func ClassifyDeliveryError(raw *string) string {
	if raw == nil { return "" }
	s := strings.ToLower(*raw)
	switch {
	case strings.Contains(s, "deadline"), strings.Contains(s, "timeout"):
		return "timeout"
	case strings.Contains(s, "auth"), strings.Contains(s, "535"):
		return "authentication_failed"
	case strings.Contains(s, "connect"), strings.Contains(s, "connection"):
		return "connection_failed"
	default:
		return "delivery_failed"
	}
}
```

Admin commands and audit writes share one transaction. Do not expose `BodyText`, `BodyHTML`, `Headers`, or raw `LastError` in HTTP response types.

- [ ] **Step 4: Run outbox, notify, and admin regressions**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 -p 1 ./internal/store ./internal/admin ./internal/httpapi ./internal/notify -v
```

Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/store/admin_queries.go internal/store/admin_queries_test.go \
  internal/store/outbox.go internal/store/outbox_test.go \
  internal/admin/outbox.go internal/admin/outbox_test.go internal/admin/sanitize.go internal/admin/sanitize_test.go \
  internal/httpapi/handlers_admin_outbox.go internal/httpapi/handlers_admin_outbox_test.go internal/httpapi/server.go
git commit -m "feat(admin): 支持邮件搜索取消与重试"
```

## Phase 3 — Reusable maintenance engines and persistent jobs

### Task 9: Extract a reusable transactional rerender engine

**Files:**
- Create: `internal/maintenance/rerender.go`
- Create: `internal/maintenance/rerender_test.go`
- Modify: `cmd/blog-comment/rerender.go`
- Modify: `cmd/blog-comment/rerender_test.go`

- [ ] **Step 1: Write RED engine tests before moving CLI logic**

Define a reporter and test exact transactional behavior:

```go
type RerenderProgress struct { Processed, Updated int }
type RerenderReporter interface {
	ReportRerender(context.Context, RerenderProgress) error
}

result, err := maintenance.Rerender(ctx, st, maintenance.RerenderOptions{
	Batch: 2, Reporter: reporter,
})
require.NoError(t, err)
assert.Equal(t, maintenance.RerenderResult{Processed: 3, Updated: 2}, result)
```

Cover batch range 1..10000, soft-deleted comments, idempotence, context cancellation, reporter failure rollback, lock behavior, and exact progress counts.

- [ ] **Step 2: Run engine tests and observe RED**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 ./internal/maintenance -v
```

Expected: package or symbol missing.

- [ ] **Step 3: Move the engine without changing CLI semantics**

Implement:

```go
const DefaultRerenderBatch = 500
const MaxRerenderBatch = 10_000

type RerenderOptions struct {
	Batch int
	Reporter RerenderReporter
}

type RerenderResult struct { Processed, Updated int }

func Rerender(context.Context, *store.Store, RerenderOptions) (RerenderResult, error)
```

Keep `LockCommentsForRerender`, scan, render, compare, update, and reporter calls inside one `Store.Tx`. `cmd/blog-comment/rerender.go` becomes flag validation, database open, a text reporter adapter, engine call, and final summary write. Preserve every current CLI error and writer test.

- [ ] **Step 4: Run maintenance, CLI, and lock regressions**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=10 -p 1 ./internal/maintenance ./cmd/blog-comment ./internal/store \
  -run 'TestRerender|TestLockCommentsForRerender' -v
```

Expected: PASS with existing CLI output unchanged.

- [ ] **Step 5: Commit**

```bash
git add internal/maintenance/rerender.go internal/maintenance/rerender_test.go \
  cmd/blog-comment/rerender.go cmd/blog-comment/rerender_test.go
git commit -m "refactor: 复用事务化 rerender 引擎"
```

### Task 10: Add bounded structured importer reporting and shared runtime validation

**Files:**
- Create: `internal/importer/reporter.go`
- Create: `internal/importer/reporter_test.go`
- Create: `internal/importer/runtime.go`
- Create: `internal/importer/runtime_test.go`
- Modify: `internal/importer/importer.go`
- Modify: `internal/importer/importer_test.go`
- Modify: `cmd/blog-comment/import_giscus.go`
- Modify: `cmd/blog-comment/import_giscus_test.go`
- Modify: `internal/config/config.go`
- Modify: `internal/config/config_test.go`

- [ ] **Step 1: Write RED reporter, config, and compatibility tests**

Add tests for ordered category/mapping progress, summary progress, reporter error cancellation, title/control-character bounding, max 500 retained mapping records, unchanged CLI output, optional `GITHUB_TOKEN`, and validated `GITHUB_GRAPHQL_URL`.

```go
type ImportProgress struct {
	Phase string
	Category string
	DiscussionNumber int
	Title string
	PageKey string
	Outcome string
	Found, Mapped, Skipped int
	Summary *Summary
}
```

Assert token whitespace/control is rejected without echoing the token, while a missing token keeps `serve` config valid and reports import unavailable.

- [ ] **Step 2: Run importer/config tests and observe RED**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 -p 1 ./internal/importer ./internal/config ./cmd/blog-comment \
  -run 'Test.*(Reporter|GraphQLEndpoint|GitHubToken|ImportGiscus)' -v
```

Expected: missing reporter/runtime API.

- [ ] **Step 3: Implement reporter and reusable endpoint/client helpers**

Add:

```go
type Reporter interface { ReportImport(context.Context, ImportProgress) error }
type ReporterFunc func(context.Context, ImportProgress) error
func (f ReporterFunc) ReportImport(ctx context.Context, p ImportProgress) error { return f(ctx, p) }
```

Add `Reporter Reporter` to `Importer`. Report each bounded mapping event, completed category, and final summary. Reporter errors stop the run and preserve existing per-Discussion transaction boundaries. Keep `Out` and `Summary.String()` for CLI compatibility.

Move endpoint validation and the no-redirect 60-second HTTP client into exported `importer.ValidateGraphQLEndpoint` and `importer.NewGraphQLHTTPClient`. Add `GitHubToken` and `GitHubGraphQLURL` to config; token is optional but, when non-empty, must contain no whitespace/control. Do not trim or log it.

- [ ] **Step 4: Run importer, config, and CLI regression tests**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=10 -p 1 ./internal/importer ./internal/config ./cmd/blog-comment -v
```

Expected: PASS; existing import CLI output and validation order remain unchanged.

- [ ] **Step 5: Commit**

```bash
git add internal/importer/reporter.go internal/importer/reporter_test.go \
  internal/importer/runtime.go internal/importer/runtime_test.go internal/importer/importer.go internal/importer/importer_test.go \
  cmd/blog-comment/import_giscus.go cmd/blog-comment/import_giscus_test.go \
  internal/config/config.go internal/config/config_test.go
git commit -m "feat(importer): 提供结构化有界导入进度"
```

### Task 11: Implement the persistent job service and HTTP API

**Files:**
- Create: `internal/admin/jobs.go`
- Create: `internal/admin/jobs_test.go`
- Create: `internal/httpapi/handlers_admin_jobs.go`
- Create: `internal/httpapi/handlers_admin_jobs_test.go`
- Modify: `internal/httpapi/server.go`

- [ ] **Step 1: Write RED validation, dry-run gate, cancel, retry, and privacy tests**

Cover normalized `owner/repo`, trimmed/deduplicated categories preserving first order, category count/length caps, batch 1..10000, missing server token, one active task, 30-minute same-parameter dry-run gate, cancel only queued/running, and retry only terminal non-success jobs.

```go
dry, err := svc.EnqueueImport(ctx, ownerActor, admin.ImportJobRequest{
	Repo: " senshinya/blog ", Categories: []string{" Memos ", "Memos"}, DryRun: true,
}, "req-1")
require.NoError(t, err)
assert.Equal(t, map[string]any{
	"repo": "senshinya/blog", "categories": []string{"Memos"}, "dry_run": true,
}, dry.Params)
```

Marshal stored params/progress/result/audit and assert they contain no token, email, body, or search term fixture.

- [ ] **Step 2: Run focused tests and observe RED**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 -p 1 ./internal/admin ./internal/httpapi \
  -run 'Test.*AdminJob' -v
```

Expected: missing service and endpoints.

- [ ] **Step 3: Implement normalized job commands and responses**

Use request shapes:

```go
type ImportJobRequest struct { Repo string; Categories []string; DryRun bool }
type RerenderJobRequest struct { Batch int }

func (s *Service) EnqueueImport(context.Context, Actor, ImportJobRequest, string) (*store.AdminJob, error)
func (s *Service) EnqueueRerender(context.Context, Actor, RerenderJobRequest, string) (*store.AdminJob, error)
func (s *Service) CancelJob(context.Context, Actor, int64, string) error
func (s *Service) RetryJob(context.Context, Actor, int64, string) (*store.AdminJob, error)
func (s *Service) GetJob(context.Context, Actor, int64) (*JobView, error)
func (s *Service) QueryJobs(context.Context, Actor, JobQuery) (*JobPage, error)
```

The service has an injected `Wake func()` that defaults to a no-op. Call it only after the enqueue transaction commits, so Task 12 can wake the runner without risking observation of an uncommitted job.

Formal import verifies a succeeded matching dry-run completed no earlier than `Now()-30m` in the same transaction as job creation. `GITHUB_TOKEN` availability is a boolean dependency; the token never enters service requests or job params. Each command writes a safe audit row. `QueryJobs` delegates to the `ListAdminJobs` store API defined in Task 2.

HTTP returns 201 for new jobs, 202 for cancellation requests, 409 for an active job or stale/missing dry-run, and bounded job views.

- [ ] **Step 4: Run job service, API, and concurrency tests**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=20 -p 1 ./internal/admin ./internal/httpapi \
  -run 'Test.*AdminJob' -v
```

Expected: PASS; exactly one concurrent enqueue wins.

- [ ] **Step 5: Commit**

```bash
git add internal/admin/jobs.go internal/admin/jobs_test.go \
  internal/httpapi/handlers_admin_jobs.go internal/httpapi/handlers_admin_jobs_test.go internal/httpapi/server.go
git commit -m "feat(admin): 提供持久化维护任务接口"
```

### Task 12: Execute, cancel, recover, and retry maintenance jobs

**Files:**
- Create: `internal/admin/executors.go`
- Create: `internal/admin/executors_test.go`
- Create: `internal/admin/runner.go`
- Create: `internal/admin/runner_test.go`
- Modify: `internal/store/admin_jobs.go`
- Modify: `internal/store/admin_jobs_test.go`
- Modify: `cmd/blog-comment/serve.go`
- Modify: `cmd/blog-comment/serve_test.go`

- [ ] **Step 1: Write RED singleton, recovery, progress, cancellation, and lifecycle tests**

Use fake executors and real PostgreSQL to prove:

- one runner owns the advisory lock; a second runner stays passive;
- the lock owner marks inherited `running` jobs `interrupted` before claiming queued work;
- progress updates are bounded and throttled;
- an API cancellation reaches the in-flight context;
- import cancellation preserves prior committed Discussion results;
- rerender cancellation rolls back every HTML update;
- shutdown waits for the runner up to its configured grace period;
- executor errors become stable `error_code`/safe summary without raw fixture data.

```go
runner := admin.NewRunner(st, executors, log)
done := make(chan struct{})
go func() { runner.Run(ctx); close(done) }()
runner.Wake()
require.Eventually(t, func() bool {
	job, err := st.GetAdminJob(context.Background(), id)
	return err == nil && job.Status == "succeeded"
}, 3*time.Second, 10*time.Millisecond)
```

- [ ] **Step 2: Run runner tests and observe RED**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 -p 1 ./internal/admin ./internal/store ./cmd/blog-comment \
  -run 'Test.*(Runner|Executor|AdminLifecycle)' -v
```

Expected: runner, advisory lock, and executor APIs are missing.

- [ ] **Step 3: Implement advisory ownership and concrete executors**

Store owns the pool connection:

```go
type AdminRunnerLock struct { conn *pgxpool.Conn }
func (s *Store) AcquireAdminRunnerLock(context.Context) (*AdminRunnerLock, bool, error)
func (l *AdminRunnerLock) Release(context.Context) error
```

Use one fixed signed 64-bit advisory key. The lock is session-scoped and held for the runner lifetime.

Runner shape:

```go
type Executor interface {
	Execute(context.Context, *store.AdminJob, ProgressSink) (map[string]any, error)
}

type Runner struct {
	Store *store.Store
	Executors map[string]Executor
	PollInterval time.Duration
	wake chan struct{}
}

func (r *Runner) Run(context.Context)
func (r *Runner) Wake()
```

Claim one job, derive a cancelable context, poll `cancel_requested_at`, execute synchronously, then finish with `succeeded`, `cancelled`, or `failed`. Progress sink writes at most once per 500ms plus the final update and caps mapping records at 500 with an omitted count.

Concrete import executor constructs `importer.Importer` with server token, validated endpoint, store only for formal import, 10-second site client, and structured reporter. Concrete rerender executor calls `maintenance.Rerender`.

Start runner beside notify worker in `runServe`; cancel both from `runtimeCtx`, wait for both before closing the Store, and retain the existing HTTP-listener-error safety.

- [ ] **Step 4: Run high-count cancellation and full lifecycle tests**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=20 -p 1 ./internal/admin ./internal/store ./internal/maintenance \
  -run 'Test.*(Runner|Cancel|Recover|Advisory|Rerender)' -v
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 ./cmd/blog-comment -run 'Test.*Serve' -v
```

Expected: PASS without goroutine, connection, or advisory-lock leaks.

- [ ] **Step 5: Commit**

```bash
git add internal/admin/executors.go internal/admin/executors_test.go \
  internal/admin/runner.go internal/admin/runner_test.go \
  internal/store/admin_jobs.go internal/store/admin_jobs_test.go \
  cmd/blog-comment/serve.go cmd/blog-comment/serve_test.go
git commit -m "feat(admin): 执行并恢复持久化维护任务"
```

## Phase 4 — System status and modern UI

### Task 13: Add safe config status and bounded connectivity checks

**Files:**
- Create: `internal/admin/system.go`
- Create: `internal/admin/system_test.go`
- Modify: `internal/notify/smtp.go`
- Modify: `internal/notify/smtp_test.go`
- Create: `internal/httpapi/handlers_admin_system.go`
- Create: `internal/httpapi/handlers_admin_system_test.go`
- Modify: `internal/httpapi/server.go`
- Modify: `cmd/blog-comment/serve.go`

- [ ] **Step 1: Write RED config and checker tests**

Assert system response contains version, uptime, `SITE_ORIGIN`, `PUBLIC_URL`, and booleans for sensitive configuration, but no token, SMTP username/password, sender, host, DSN, or session secret.

Test database ping, SMTP dial/auth-without-send, and GitHub `viewer` query with 3-second contexts. Fake SMTP must record zero `MAIL FROM` commands and include stalled greeting, NOOP, and QUIT cases that all return within the context deadline. Fake GitHub errors containing token/email/body must map to a stable safe result.

```go
ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
defer cancel()
started := time.Now()
err := sender.Check(ctx)
require.Error(t, err)
assert.Less(t, time.Since(started), 500*time.Millisecond)
assert.Equal(t, 0, fake.MailFromCount())
```

- [ ] **Step 2: Run focused tests and observe RED**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 -p 1 ./internal/admin ./internal/notify ./internal/httpapi \
  -run 'Test.*(System|Check|SMTPHealth)' -v
```

Expected: missing system/check API.

- [ ] **Step 3: Implement safe status and in-memory last results**

Add `SMTPSender.Check(ctx)` that builds the same client, dials/authenticates, closes synchronously, and never sends a message. Reuse the same immutable deadline connection and cancellation pattern as `Send`, keeping cancellation active until synchronous close returns so greeting, NOOP, and QUIT are all bounded. Add checker interfaces:

```go
type CheckKind string
const (
	CheckDatabase CheckKind = "database"
	CheckSMTP CheckKind = "smtp"
	CheckGitHub CheckKind = "github"
)

type CheckResult struct {
	Kind CheckKind `json:"kind"`
	Status string `json:"status"`
	Code string `json:"code,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
}
```

Keep last results in a mutex-protected map; restart may clear them. Each explicit check uses a fresh 3-second child context. Audit the action with kind and safe result only. The API returns configured booleans, never configuration values except version and the two public origins.

- [ ] **Step 4: Run system, SMTP, and full admin tests**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=20 -p 1 ./internal/admin ./internal/notify ./internal/httpapi \
  -run 'Test.*(System|Check|SMTP)' -v
```

Expected: PASS; SMTP fake receives no envelope/data commands.

- [ ] **Step 5: Commit**

```bash
git add internal/admin/system.go internal/admin/system_test.go \
  internal/notify/smtp.go internal/notify/smtp_test.go \
  internal/httpapi/handlers_admin_system.go internal/httpapi/handlers_admin_system_test.go \
  internal/httpapi/server.go cmd/blog-comment/serve.go
git commit -m "feat(admin): 添加安全的系统配置与连通检查"
```

### Task 14: Build the complete modern responsive admin UI

**Files:**
- Create: `internal/httpapi/adminui/templates/overview.html`
- Create: `internal/httpapi/adminui/templates/comments.html`
- Create: `internal/httpapi/adminui/templates/users.html`
- Create: `internal/httpapi/adminui/templates/mail.html`
- Create: `internal/httpapi/adminui/templates/jobs.html`
- Create: `internal/httpapi/adminui/templates/system.html`
- Create: `internal/httpapi/adminui/assets/api.js`
- Create: `internal/httpapi/adminui/assets/overview.js`
- Create: `internal/httpapi/adminui/assets/comments.js`
- Create: `internal/httpapi/adminui/assets/users.js`
- Create: `internal/httpapi/adminui/assets/mail.js`
- Create: `internal/httpapi/adminui/assets/jobs.js`
- Create: `internal/httpapi/adminui/assets/system.js`
- Modify: `internal/httpapi/adminui/assets/admin.css`
- Modify: `internal/httpapi/adminui/assets/common.js`
- Modify: `internal/httpapi/adminui/embed.go`
- Modify: `internal/httpapi/adminui/embed_test.go`
- Modify: `internal/httpapi/handlers_admin_pages.go`
- Modify: `internal/httpapi/handlers_admin_pages_test.go`

- [ ] **Step 1: Write RED render and behavior-contract tests**

Table-drive every page route and assert owner-only status, active navigation, page-specific module, no inline scripts/styles/events, semantic heading, main landmark, skip link, dialog labels, and CSP-safe asset URLs.

```go
for _, page := range []string{"overview", "comments", "users", "mail", "jobs", "system"} {
	w := e.do(http.MethodGet, "/admin/"+page, nil, ownerCookie)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `data-admin-page="`+page+`"`)
	assert.NotContains(t, w.Body.String(), "onclick=")
	assert.NotContains(t, w.Body.String(), "<style")
}
```

Add static asset contract tests that reject `innerHTML`, inline event handlers, remote script/style URLs, and query-string construction for search terms. Browser verification in Step 4 covers full-email rendering through `textContent`, avatar fallback, loading/empty/error states, and stopping job polls at terminal status.

- [ ] **Step 2: Run UI/HTTP tests and observe RED**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 ./internal/httpapi/... -run 'TestAdmin(Page|UI|Asset)' -v
```

Expected: page routes/templates/modules missing.

- [ ] **Step 3: Implement the visual system and page modules**

Use CSS variables with this palette contract:

```css
:root {
  color-scheme: light dark;
  --bg: #f6f7f9;
  --surface: #ffffff;
  --surface-muted: #f0f2f5;
  --text: #171a1f;
  --muted: #667085;
  --line: #dfe3e8;
  --accent: #2563eb;
  --danger: #c2413b;
  --radius: 12px;
  --shadow: 0 1px 2px rgb(16 24 40 / 0.06);
}
@media (prefers-color-scheme: dark) {
  :root {
    --bg: #111318;
    --surface: #191c22;
    --surface-muted: #20242c;
    --text: #f2f4f7;
    --muted: #aab2c0;
    --line: #303641;
    --accent: #7aa2ff;
    --danger: #ff8a80;
  }
}
```

Desktop uses a restrained 240px rail and max-width content; under 760px, use a horizontal top nav and stacked records. Add visible `:focus-visible`, reduced-motion rules, native `<dialog>` confirmations, skeletons, empty states, inline field errors, toast region with `aria-live`, and disabled/loading controls.

`api.js` always sends `credentials:'include'`, JSON, and handles stable error bodies. Search terms remain JavaScript state and POST bodies, never URL parameters. Page modules render through `createElement`/`textContent`; no user value reaches `innerHTML`. Users and mail show complete emails. Avatar `<img>` uses server-approved URL, fixed size, lazy/async/no-referrer, and swaps to initials on error.

Jobs poll every two seconds only while visible and running, stop at a terminal state, and update only the progress region so filters/focus/scroll remain intact. Formal import button stays disabled until a fresh matching dry-run is returned by the API.

- [ ] **Step 4: Perform automated and visual/accessibility verification**

Run:

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 -p 1 ./internal/httpapi/... ./internal/admin/... -v
```

Then start a seeded local server and inspect 1440px, 1024px, and 390px widths in light and dark mode. Verify keyboard-only navigation, skip link, focus order, dialogs, loading/empty/error states, long email wrapping, long CJK content, avatar failure, reduced motion, and WCAG AA text contrast. Save screenshots or a concise QA ledger under `.superpowers/` only; do not commit generated local artifacts.

Expected: automated tests pass and no horizontal overflow, clipped action, hidden focus, CSP violation, or inaccessible dialog remains.

- [ ] **Step 5: Commit**

```bash
git add internal/httpapi/adminui internal/httpapi/handlers_admin_pages.go internal/httpapi/handlers_admin_pages_test.go
git commit -m "feat(admin): 完成现代响应式控制面板"
```

### Task 15: Document operations, privacy, and deployment

**Files:**
- Modify: `README.md`
- Modify: `docs/superpowers/specs/2026-08-21-admin-control-panel-design.md`
- Modify: `cmd/blog-comment/main_test.go`
- Modify: `.github/workflows/ci.yml` only if the new verification needs an explicit command not covered by `./...`

- [ ] **Step 1: Write documentation assertions first**

Add a small table-driven README test in `cmd/blog-comment/main_test.go` that reads `../../README.md` and requires these literal topics: `/admin`, `OWNER_GITHUB_ID`, optional `GITHUB_TOKEN`, owner-only OAuth, full email visibility, dry-run within 30 minutes, one active task, import partial commit, rerender full rollback, and no secret values in the system page.

```go
func TestREADME_AdminControlPanel(t *testing.T) {
	body, err := os.ReadFile("../../README.md")
	require.NoError(t, err)
	text := string(body)
	for _, phrase := range []string{
		"/admin", "OWNER_GITHUB_ID", "GITHUB_TOKEN", "GitHub OAuth",
		"完整邮箱", "30 分钟", "一个维护任务", "Discussion", "全部回滚", "不显示密钥",
	} {
		assert.Contains(t, text, phrase)
	}
}
```

- [ ] **Step 2: Run the documentation test and observe RED**

```bash
env -u GOROOT go test -count=1 ./cmd/blog-comment -run TestREADME_AdminControlPanel -v
```

Expected: FAIL for missing README sections.

- [ ] **Step 3: Update README and mark the design ready for final review**

Document:

```text
/admin deployment URL and strict GitHub owner login
PUBLIC_URL versus SITE_ORIGIN for admin/browser requests
GITHUB_TOKEN optional-at-serve behavior and least privileges
full-email display and no-export/search-log privacy boundary
pending cancel, dead retry, and non-retryable sent/cancelled mail
giscus dry-run/formal import timing and partial commit semantics
rerender table lock, full rollback, cancellation, and safe retry
single active maintenance task and interrupted restart status
read-only config/system checks and absence of secret values
```

Change the design status to `实现完成，待终审`. Task 16 changes it to `已实现` only after every gate and independent review passes. If CI already runs the new packages through `./...`, do not edit the workflow.

- [ ] **Step 4: Run docs, config, and command regressions**

```bash
env -u GOROOT go test -count=1 ./cmd/blog-comment ./internal/config -v
git diff --check
```

Expected: PASS and clean whitespace check.

- [ ] **Step 5: Commit**

```bash
git add README.md docs/superpowers/specs/2026-08-21-admin-control-panel-design.md cmd/blog-comment/main_test.go
git commit -m "docs: 说明站长控制面板运维与隐私边界"
```

## Phase 5 — Release gates and independent review

### Task 16: Run complete verification and close review findings

**Files:**
- Modify: only files required by confirmed review findings
- Test: all packages, nested go-mail module, migrations, image build

- [ ] **Step 1: Run formatting, static, module, and build gates**

```bash
test -z "$(env -u GOROOT gofmt -l .)"
env -u GOROOT go vet ./...
env -u GOROOT golangci-lint run ./...
env -u GOROOT go mod tidy -diff
env -u GOROOT go mod verify
env -u GOROOT go build ./...
git diff --check
```

Expected: no output from gofmt/tidy/diff checks, zero lint issues, all modules verified, build succeeds.

- [ ] **Step 2: Run root and nested-module dynamic gates**

```bash
env -u GOROOT TEST_DATABASE_URL='postgres://shinya@localhost:5432/blog_comment_test?sslmode=disable' \
  go test -race -count=1 -p 1 ./...
(
  cd third_party/go-mail
  env -u GOROOT go test ./...
  env -u GOROOT go vet ./...
  env -u GOROOT go mod tidy -diff
  env -u GOROOT go run golang.org/x/vuln/cmd/govulncheck@latest ./...
)
```

Expected: all packages pass and nested module remains clean.

- [ ] **Step 3: Run vulnerability and migration upgrade gates**

```bash
env -u GOROOT go run golang.org/x/vuln/cmd/govulncheck@latest ./...
```

Run migrations from a database at schema version 2, verify both admin tables/indexes/constraints, then rerun migration to prove idempotence. Expected: zero vulnerabilities affecting called code and successful upgrade.

- [ ] **Step 4: Verify the production image and UI in a Docker-capable environment**

```bash
docker build -t blog-comment:admin-panel .
```

Start the image against PostgreSQL, confirm `/healthz`, `/admin`, owner OAuth callback configuration, embedded assets, and graceful shutdown. On the current non-Docker machine, leave this step for CI and do not claim a local image build.

- [ ] **Step 5: Request independent spec, quality, security, and UI review**

Review from the baseline through HEAD. Require explicit severity classification and re-run the focused RED/GREEN test for every Critical or Important finding. The review must inspect:

```text
admin OAuth non-owner side effects
exact Origin and CSP behavior
full-email search privacy boundary
SQL pagination/search and audit transactionality
job active uniqueness/advisory lock/restart recovery
import partial-commit and rerender rollback cancellation
token/DSN/SMTP/upstream error non-disclosure
responsive layout, keyboard access, and avatar allowlist
```

- [ ] **Step 6: Commit only confirmed fixes and rerun all gates**

Use a separate fix commit per coherent finding set; do not amend reviewed commits. After Critical and Important are zero, change the design status from `实现完成，待终审` to `已实现` and commit that documentation change. Repeat Steps 1–4 after the last code fix and run `git diff --check` after the status commit. Final readiness requires Critical 0 and Important 0.

- [ ] **Step 7: Present integration options**

Report commit range, tests, review results, Docker limitation/evidence, operational migration notes, and any remaining non-blocking Minor findings. Then use the finishing-a-development-branch workflow to offer merge, PR, keep, or discard choices; never push or merge without the user's selected option.
