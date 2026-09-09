# Admin translation controls implementation plan

> For agentic workers: use subagent-driven-development to implement the bounded UI task alongside backend work, then review the integrated result.

**Goal:** Show every comment's language versions inline and let the owner refresh all live comment translations from Maintenance.

**Architecture:** Extend the existing admin comment query with a single snapshot-consistent join to current translation cache. Reuse the existing persistent per-comment queue for bulk refresh; enqueueing and audit write share one short transaction. No new migration or parallel job engine.

**Tech Stack:** Go, Gin, PostgreSQL, embedded vanilla JavaScript/CSS.

## API contract

- `POST /api/admin/comments/query` retains original `body_md` and adds `source_language`, `translation_status` (`untranslated`, `pending`, `running`, `ready`, `failed`, `deleted`) and `translations`, always an ordered array for `zh`, `en`, `jp`.
- Each version is `{language, available, is_machine_translated, body_html?}`. Unavailable versions omit HTML. Ready source-language version uses stored original HTML and is not marked machine-translated. Ready other languages use sanitized cached HTML. Deleted comments and caches that no longer match current Markdown/HTML have no available versions. Admin can inspect valid cached versions even when automatic translation is disabled. Reading the admin list does not queue work or reset retries.
- `POST /api/admin/translation/refresh` accepts `{}` and returns HTTP 202 `{status:"pending",queued_count:N}`. Owner and existing admin Origin rules apply. Translation must be enabled, otherwise 400. Reset every live comment's cache, attempts and lease using current source; skip deleted comments. Record `translation.refresh_all` with count in the same transaction. HTTP failure rolls back queue changes.

## Tasks

- [x] Add failing HTTP/store tests: three versions and original semantics, unavailable/failed/deleted/stale states, read-only admin query, owner/Origin and disabled bulk rejection, live-only count, stale worker fencing, audit transaction rollback.
- [x] Extend `internal/store/admin_queries.go` and `internal/admin/comments.go` for translations in the existing list response. Add bulk queue method to `internal/store/translations.go`, owner action to `internal/admin/translation.go`, and route/handler in `internal/httpapi`.
- [x] Extend `comments.js` with inline 原文 / 中文 / English / 日本語 controls; selected state uses aria-pressed, unavailable buttons use disabled plus dashed borders. Preserve original editor content and parent quote. A successful per-comment refresh clears that row's cached display. Page refresh retrieves completed versions.
- [x] Add a Maintenance action panel and confirmation describing all live comments, cache reset and API usage; show returned queued count and distinguish queued from translation complete. Preserve existing import/rerender workflows.
- [x] Update README and API docs for response fields, cached admin visibility, bulk endpoint and its queue semantics.
- [x] Run `env -u GOROOT TEST_DATABASE_URL='postgres://localhost/blog_comment_i18n_test?sslmode=disable' go test -race -p 1 ./...`, vet/lint/build, JS checks, and light/dark desktop/375px UI verification with mocked responses. Do not call the real AI service during development verification.
- [x] Review diff for permission, stale-cache and XSS regressions. Independent review found no blocking issues; all automated and UI checks passed.

Release authorization: commit, push and release v0.2.1 as explicitly requested. Verify tagged CI and both Docker image architectures before publishing the release.
