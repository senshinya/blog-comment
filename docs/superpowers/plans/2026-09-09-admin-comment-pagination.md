# Admin comment pagination implementation plan

**Goal:** Replace the admin comment list's load-more interaction with an explicit numbered paginator.

**Design:** Keep 50 comments per page. Show previous/next and bounded page numbers with ellipses, total count and total pages. Replace the list when navigating. Search starts at page 1; refresh/edit/delete retain the current page using applied filters. Failed navigation preserves the current list and page. Empty results disable navigation. Existing language switching and editing remain intact.

**API:** `POST /api/admin/comments/query` accepts optional positive integer `page`. When supplied, `before_id` must be zero/omitted; response adds `pagination: {page,page_size,total,total_pages}` and omits the cursor. Out-of-range page clamps to the last page; empty results use page 1 and total_pages 0. Omitting `page` preserves existing cursor behavior. Filtered count and page rows are read in one short repeatable-read transaction. No schema changes.

- [x] Write meaningful HTTP tests for total counts, filters, page jumps/clamping, zero rows, validation and backward-compatible cursors; observe missing-feature failure.
- [x] Implement counted page reads in store, input validation and safe response metadata in admin service.
- [x] Replace load-more with a responsive accessible paginator; handle queued search/navigation and errors without stale page labels.
- [x] Verify first/middle/last/empty pages, failed navigation, search resets, refresh/edit/delete retention, language controls, mobile and dark mode.
- [x] Update API documentation and README. Run full Go race suite, lint/build and JS/browser verification; review final diff.

Release authorized: commit and push the completed pagination change, then publish v0.2.2 after tagged CI and both Docker architectures pass verification.
