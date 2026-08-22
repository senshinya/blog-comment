# Public Comment Experience Design

**Date:** 2026-08-22
**Status:** Implemented and verified; v0.1.3 publication pending

## 1. Goal

Complete the public comment experience before the first client integration:

- make notification deep links resolve without scanning every comment page;
- render Markdown previews through the same server pipeline used by publish and edit;
- support ascending and descending root-thread order with stable cursors;
- return machine-readable validation fields;
- expose a safe public recent-comments feed;
- add per-page discussion subscriptions while retaining a global mail switch;
- make viewer-independent count/feed responses safely cacheable;
- provide a cached GitHub avatar proxy.

The API has no production consumer yet. Existing public API and cursor compatibility are therefore not requirements. The implementation should replace the current contracts directly instead of adding `/api/v2` or compatibility shims.

## 2. Non-goals

- Do not change Markdown image rendering.
- Do not add image upload, object storage, image migration statistics, or image proxying for comment bodies.
- Do not infer page subscriptions from existing `users.notify_replies` values.
- Do not add a public RSS document; the recent-comments JSON endpoint is the data source for a future RSS or sidebar client.
- Do not preserve existing thread cursors.

## 3. Public API

### 3.1 Validation errors

Validation responses become:

```json
{
  "error": {
    "code": "validation",
    "field": "body_md",
    "message": "不能为空",
    "request_id": "0123456789abcdef"
  }
}
```

`field` is present only for `apperr.Validation`. The HTTP layer uses `Validation.Field` and `Validation.Msg` directly; clients must not parse a field name from `message`. All field values are server-defined identifiers and never contain request data.

### 3.2 Thread listing and order

`GET /api/pages/thread` accepts:

| Parameter | Required | Meaning |
|---|---:|---|
| `key` | yes | normalized page pathname |
| `order` | no | `asc` or `desc`; default `asc` |
| `cursor` | no | opaque cursor returned for the same key and order |
| `limit` | no | number of root comments; default 50, range 1–100 |

Only root comments change direction. Descendants are always returned in chronological `(created_at, id)` ascending order so replies remain readable as a conversation.

The new opaque cursor contains a version, order, timestamp, and root comment ID. A malformed cursor or a cursor whose embedded order differs from the request returns `validation` with `field: "cursor"`. The old cursor format is rejected.

The existing rule remains: pagination limits root comments, and each selected root brings its complete visible subtree. Deleted nodes are pruned only when neither the node nor any descendant is visible.

`ThreadView.page` adds:

```json
{"viewer_subscribed": true}
```

Anonymous viewers receive `false`.

### 3.3 Focused thread context

`GET /api/pages/thread/focus?key=/post&comment_id=42` resolves a notification anchor.

The server:

1. validates and normalizes `key` and `comment_id`;
2. verifies that the target comment belongs to the page;
3. walks parent links to the root comment;
4. loads the complete root subtree;
5. applies the same deletion pruning, viewer permissions, and reaction projection as the normal thread endpoint;
6. returns the page, flattened subtree, `focus_comment_id`, and current page comment count.

If the focused comment is a deleted leaf that is pruned from the visible tree, the endpoint returns `not_found`. A deleted placeholder that still has a visible descendant remains focusable.

The blog client reads `#comment-<id>`, calls this endpoint, renders the returned context, and then scrolls to the matching node. It never scans cursor pages to locate an email target.

### 3.4 Markdown preview

`POST /api/comments/preview` requires a logged-in, non-banned viewer, an allowed Origin, and JSON content type.

Request:

```json
{"body_md":"**hello**"}
```

Response:

```json
{"body_html":"<p><strong>hello</strong></p>\n"}
```

The endpoint calls `comment.NormalizeBody` and `markdown.Render`, exactly like publish and edit. It performs no database write, does not create an outbox row, and does not consume the publish rate quota. A dedicated in-process limiter permits 30 previews per user per minute.

### 3.5 Recent comments

`GET /api/comments/recent?cursor=&limit=` is sessionless and viewer-independent. It returns live comments in `(created_at, id)` descending order. The default limit is 20 and the maximum is 50.

Each item contains only:

- comment `id`, `parent_id`, and `created_at`;
- page `key` and `title`;
- public author `id`, `login`, `name`, and proxied `avatar_url`;
- sanitized `body_html`.

It does not return email, `body_md`, ban state, edit/delete permissions, viewer reactions, or raw errors. The cursor is opaque, versioned, and fixed to descending order.

## 4. Page subscriptions

### 4.1 Data model

Migration `00004_public_comment_features.sql` creates:

```sql
CREATE TABLE page_subscriptions (
    user_id    bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    page_id    bigint NOT NULL REFERENCES pages(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, page_id)
);
CREATE INDEX page_subscriptions_page_user_idx
    ON page_subscriptions (page_id, user_id);
```

No existing user is subscribed automatically. `users.notify_replies` remains the global master switch for all user-directed email.

### 4.2 Subscription API

`PUT /api/pages/subscription` requires login, non-banned state, allowed Origin, and JSON:

```json
{"key":"/post","subscribed":true}
```

Subscribing requires an existing page and never changes its title, preventing the standalone endpoint from becoming an unbounded page-creation or title-overwrite primitive. Unsubscribing an unknown page is idempotent and returns `subscribed: false`.

`POST /api/comments` replaces its request contract with a required `subscribe_page` boolean. That value is the desired final subscription state. Page upsert, comment insertion, subscription update, recipient resolution, and outbox insertion commit or roll back together.

### 4.3 Recipient rules and deduplication

For each new root comment or reply, recipient priority is:

1. configured owner notification;
2. direct reply notification;
3. page subscription notification.

Page subscribers receive every future live root comment or reply on the page, excluding comments they authored. A recipient must have an email, have `notify_replies = true`, and not be banned.

Email addresses are trimmed and compared case-insensitively for deduplication. The first matching priority wins. A direct-reply recipient who also subscribes to the page receives only the direct-reply message. The existing rule that a configured owner notification covers the owner remains unchanged.

The new outbox kind is `page_subscription`. Its subject distinguishes a new comment from a new reply, and its body includes the same sanitized comment content and deep link used by other notifications.

### 4.4 Global and page-specific unsubscribe

Unsubscribe tokens become purpose-scoped HMAC tokens:

- global token: user ID; sets `notify_replies = false`;
- page token: user ID and page ID; deletes one `page_subscriptions` row.

Both work with the existing sessionless `GET /unsubscribe` and one-click `POST /unsubscribe`. Tokens remain deterministic, unexpired, purpose-separated, and constant-time verified. Valid v0.1.2 unscoped tokens remain accepted as global tokens so delivered mail survives the upgrade.

Direct-reply email uses a global token. Page-subscription email uses a page token. Completing a page unsubscribe never changes the global switch or subscriptions for other pages.

## 5. Outbox consistency

Migration 00004 adds nullable `recipient_user_id` and `subscription_page_id` columns to `email_outbox`, adds `page_subscription` to the kind constraint, and adds an index for unsent recipient rows.

Existing `reply` rows are backfilled deterministically through:

`email_outbox.comment_id -> replied comment.parent_id -> parent comment.user_id`.

Existing `owner_new_comment` rows retain null recipient fields. No existing status, attempts, timestamps, content, or headers change.

Setting the global switch to false cancels pending/dead `reply` and `page_subscription` rows for that recipient. Removing a page subscription cancels pending/dead page-subscription rows for that recipient and page. Sent rows never change.

Recipient selection locks the relevant subscription/user state before inserting outbox rows. Unsubscribe and notification creation use the same state-before-outbox lock order. Therefore:

- if notification creation linearizes first, unsubscribe waits and then cancels the queued row;
- if unsubscribe linearizes first, recipient selection observes the disabled/deleted state and does not enqueue;
- an email already locked for external SMTP delivery may finish before unsubscribe returns, but no send begins after unsubscribe has completed.

The implementation must include deterministic PostgreSQL concurrency tests for both orders and must not use timing sleeps as proof of lock acquisition.

## 6. Public caching

### 6.1 Sessionless route boundary

The following routes are registered before `Sessions.Middleware` and never read, renew, or clear a session cookie:

- `GET /api/pages/counts`;
- `GET /api/comments/recent`;
- `GET /avatar/:user_id/:token`.

Counts and recent use an exact-origin public CORS middleware without `Access-Control-Allow-Credentials`. Browser clients call them with `credentials: "omit"`. Responses vary on Origin.

Counts and recent return a content-derived ETag and:

```http
Cache-Control: public, max-age=30, stale-while-revalidate=60
```

A matching `If-None-Match` returns 304. These routes can be cached by an edge because they cannot emit `Set-Cookie` and contain no viewer state.

### 6.2 Avatar proxy

All public user projections expose `{PUBLIC_URL}/avatar/{internal_user_id}/{signed_token}` as `avatar_url`. The HMAC capability is bound to one user ID, so sequential IDs alone cannot enumerate OAuth users. The proxy looks up the stored GitHub avatar URL and accepts only:

- `https`;
- exact hostname `avatars.githubusercontent.com`;
- no userinfo;
- no custom port.

The outbound request forwards no cookie, authorization, or client headers. It uses a short timeout, permits redirects only to the same validated origin, reads at most 2 MiB, and allows only JPEG, PNG, WebP, and GIF. SVG and ambiguous MIME are rejected. Upstream status/body/error text is never returned or logged with user data.

Successful responses use a content ETag and:

```http
Cache-Control: public, max-age=3600, stale-while-revalidate=86400
X-Content-Type-Options: nosniff
```

Failures use fixed local error classes so the client can show its existing initial-letter fallback.

## 7. Database migration and rollback

Migration 00004 performs, in one Goose migration transaction where PostgreSQL permits:

1. create `page_subscriptions` and its page-oriented index;
2. add outbox recipient/page columns;
3. replace the outbox kind constraint;
4. backfill recipient IDs for existing reply rows;
5. add the unsent-recipient outbox index;
6. add `comments_recent_live_idx` on `(created_at DESC, id DESC) WHERE deleted_at IS NULL`.

Down migration first deletes `page_subscription` outbox rows, then drops new indexes/columns/table and restores the previous outbox kind constraint. Existing comments, reactions, users, page rows, Markdown, rendered HTML, and old owner/reply outbox content remain unchanged.

Required migration verification:

- clean database to v4;
- v3 fixture to v4 with live/pending/dead/sent reply rows;
- exact backfill assertions;
- second Up is idempotent through Goose versioning;
- Down to v3 and Up to v4 again.

## 8. Store and service behavior

Store additions are separated by responsibility:

- ordered root queries accept a typed order and matching cursor;
- focus resolution returns the root for a page-bound comment;
- recent query uses the partial descending index and a fixed safe projection;
- subscription mutations and subscriber selection expose transaction-only locking methods;
- outbox cancellation uses recipient/page identifiers and strict pending/dead predicates.

Service additions reuse existing projection paths for deletion pruning, reactions, and viewer permissions. Preview does not duplicate Markdown configuration. HTTP handlers contain parsing/serialization only; notification policy remains in `internal/notify`.

## 9. Verification

Implementation follows test-first RED-GREEN cycles. Required coverage includes:

1. asc/desc root pagination with no duplicates or omissions, while descendant sibling order stays ascending;
2. malformed, legacy, and order-mismatched cursors;
3. focused roots, deep replies, cross-page IDs, deleted leaves, and deleted placeholders with live descendants;
4. preview equality with publish/edit rendering, 1/10,000-rune boundaries, auth/ban/Origin, and independent rate limiting;
5. validation `field` presence and absence for non-validation errors;
6. recent safe projection, cursor stability, deletion filtering, empty arrays, and limits;
7. page subscribe/unsubscribe, comment-time desired state, global-off behavior, recipient priority, case-insensitive email deduplication, and missing-email/banned exclusions;
8. audit-free public mutations, transaction rollback, outbox constraint mapping, and worker/unsubscribe concurrency in both orders;
9. sessionless routes under valid, expired, and forged cookies with no `Set-Cookie`;
10. CORS without credentials, ETag/304, cache headers, and `Vary: Origin`;
11. avatar valid content, same-origin redirects, timeout, oversized response, bad MIME, invalid stored URL, upstream privacy, ETag, and cache headers;
12. full PostgreSQL race suite, `go vet`, `golangci-lint`, `go mod tidy -diff`, `go mod verify`, build, migration round trip, and vulnerability scan.

`docs/api.md`, README configuration/operations text, and the backend design document must be updated with the final API, cache, subscription, and unsubscribe contracts.
