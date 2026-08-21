package adminui

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSafeAvatarURL(t *testing.T) {
	tests := []struct {
		name, raw, want string
	}{
		{name: "github avatar", raw: "https://avatars.githubusercontent.com/u/123?v=4", want: "https://avatars.githubusercontent.com/u/123?v=4"},
		{name: "http", raw: "http://avatars.githubusercontent.com/u/123"},
		{name: "host suffix", raw: "https://avatars.githubusercontent.com.evil.test/u/123"},
		{name: "host prefix", raw: "https://evil-avatars.githubusercontent.com/u/123"},
		{name: "userinfo", raw: "https://owner@avatars.githubusercontent.com/u/123"},
		{name: "custom port", raw: "https://avatars.githubusercontent.com:444/u/123"},
		{name: "other host", raw: "https://github.com/avatar.png"},
		{name: "relative", raw: "/avatar.png"},
		{name: "malformed", raw: "://"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, SafeAvatarURL(tt.raw))
		})
	}
}

func TestAvatarFallbackInitializesBeforeAndAfterImageErrors(t *testing.T) {
	path := AssetPath("common.js")
	body, _, ok := Asset(path)
	assert.True(t, ok)
	script := string(body)

	assert.Contains(t, script, "function showAvatarFallback(avatar)")
	assert.Contains(t, script, `document.querySelectorAll("[data-avatar]").forEach`)
	listener := strings.Index(script, `avatar.addEventListener("error"`)
	alreadyFailed := strings.Index(script, "avatar.complete && avatar.naturalWidth === 0")
	assert.GreaterOrEqual(t, listener, 0)
	assert.Greater(t, alreadyFailed, listener, "必须先监听后检查，避免初始化期间再次丢失 error")
}

func TestEmbeddedAssetsHaveStableFingerprintPaths(t *testing.T) {
	css := AssetPath("admin.css")
	js := AssetPath("common.js")
	assert.Regexp(t, `^/admin/assets/admin\.[a-f0-9]{12}\.css$`, css)
	assert.Regexp(t, `^/admin/assets/common\.[a-f0-9]{12}\.js$`, js)
	assert.NotEqual(t, css, js)

	_, contentType, ok := Asset(css)
	assert.True(t, ok)
	assert.Equal(t, "text/css; charset=utf-8", contentType)
	_, contentType, ok = Asset(js)
	assert.True(t, ok)
	assert.Equal(t, "text/javascript; charset=utf-8", contentType)
	_, _, ok = Asset("/admin/assets/admin.css")
	assert.False(t, ok)
}

func TestAdminUIAssetsExposeEveryPageModule(t *testing.T) {
	for _, name := range []string{
		"admin.css", "common.js", "api.js", "overview.js", "comments.js",
		"users.js", "mail.js", "jobs.js", "system.js",
	} {
		path := AssetPath(name)
		assert.Regexp(t, `^/admin/assets/[a-z]+\.[a-f0-9]{12}\.(?:css|js)$`, path, name)
		body, contentType, ok := Asset(path)
		assert.True(t, ok, name)
		assert.NotEmpty(t, body, name)
		if strings.HasSuffix(name, ".js") {
			assert.Equal(t, "text/javascript; charset=utf-8", contentType, name)
		}
	}
}

func TestAdminUIJavaScriptKeepsUserDataOutOfMarkupAndURLs(t *testing.T) {
	for _, name := range []string{
		"common.js", "api.js", "overview.js", "comments.js", "users.js",
		"mail.js", "jobs.js", "system.js",
	} {
		body, _, ok := Asset(AssetPath(name))
		require.True(t, ok, name)
		script := string(body)
		for _, forbidden := range []string{
			"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(",
			"onclick=", "onerror=", "location.search", "history.pushState", "URLSearchParams",
		} {
			assert.NotContains(t, script, forbidden, "%s must reject %s", name, forbidden)
		}
		assert.False(t, regexp.MustCompile(`fetch\([^\n]*\?`).MatchString(script), "%s 不得把搜索条件拼进 URL", name)
	}
}

func TestAdminUIAPIContractIsCredentialedJSON(t *testing.T) {
	body, _, ok := Asset(AssetPath("api.js"))
	require.True(t, ok)
	script := string(body)
	assert.Contains(t, script, `credentials: "include"`)
	assert.Contains(t, script, `"Content-Type": "application/json"`)
	assert.Contains(t, script, "request_id")
	assert.Contains(t, script, "error.code")
	assert.Contains(t, script, `if (response.status === 401 || response.status === 403)`)
	assert.Contains(t, script, `window.location.assign("/admin")`)
}

func TestAdminUIPageModulesUseSafeDOMAndRequiredAPIs(t *testing.T) {
	expected := map[string][]string{
		"overview.js": {"/api/admin/overview", "data.latest_job", "[data-overview-latest-job]"},
		"comments.js": {"/api/admin/comments/query", "/api/admin/comments/", "textContent"},
		"users.js":    {"/api/admin/users/query", "/api/admin/users/", "textContent"},
		"mail.js":     {"/api/admin/outbox/query", "/api/admin/outbox/", "textContent"},
		"jobs.js":     {"/api/admin/jobs/query", "/api/admin/jobs/import", "/api/admin/jobs/rerender", "2000", "visibilityState"},
		"system.js":   {"/api/admin/system", "/api/admin/system/checks/"},
	}
	for name, fragments := range expected {
		body, _, ok := Asset(AssetPath(name))
		require.True(t, ok, name)
		for _, fragment := range fragments {
			assert.Contains(t, string(body), fragment, name)
		}
		comments, _, ok := Asset(AssetPath("comments.js"))
		require.True(t, ok)
		assert.Contains(t, string(comments), "destination.origin !== allowed.origin")
		jobs, _, ok := Asset(AssetPath("jobs.js"))
		require.True(t, ok)
		assert.NotContains(t, string(jobs), "repo.toLowerCase()", "formal import matching must preserve backend's case-sensitive normalized repo")
		assert.Contains(t, string(jobs), "[...new Set(categories)]", "categories must match backend deduplication")
	}
	common, _, ok := Asset(AssetPath("common.js"))
	require.True(t, ok)
	assert.Contains(t, string(common), `candidate.host !== "avatars.githubusercontent.com"`)
	assert.Contains(t, string(common), "referrerPolicy")
	assert.Contains(t, string(common), "no-referrer")
}

func TestAdminUIConfirmDialogCannotReuseAPreviousConfirmation(t *testing.T) {
	body, _, ok := Asset(AssetPath("common.js"))
	require.True(t, ok)
	script := string(body)

	reset := strings.Index(script, `dialog.returnValue = ""`)
	open := strings.Index(script, "dialog.showModal()")
	resolve := strings.Index(script, `resolve(dialog.returnValue === "confirm")`)
	require.GreaterOrEqual(t, reset, 0, "each dialog opening must discard the previous close result")
	require.Greater(t, open, reset, "returnValue must be reset before opening")
	require.Greater(t, resolve, open, "the fresh close result must be read after opening")
}

func TestAdminUIUserDialogResetsAndDisablesBanOnlyFields(t *testing.T) {
	body, _, ok := Asset(AssetPath("users.js"))
	require.True(t, ok)
	script := string(body)

	resetReason := strings.Index(script, `reason.value = ""`)
	resetDelete := strings.Index(script, "deleteComments.checked = false")
	configureDisabled := strings.Index(script, "field.disabled = !banning")
	open := strings.Index(script, "await confirmAction")
	require.GreaterOrEqual(t, resetReason, 0)
	require.GreaterOrEqual(t, resetDelete, 0)
	require.GreaterOrEqual(t, configureDisabled, 0)
	require.Greater(t, open, resetReason, "ban reason must be cleared before opening for another user")
	require.Greater(t, open, resetDelete, "delete-comments opt-in must be cleared before opening for another user")
	require.Greater(t, open, configureDisabled, "unban must hide and disable ban-only fields before opening")
}

func TestAdminUIImportValidationMatchesBackendBoundaries(t *testing.T) {
	body, _, ok := Asset(AssetPath("jobs.js"))
	require.True(t, ok)
	script := string(body)

	for _, fragment := range []string{
		"function validGitHubRepo(value)",
		`owner.startsWith("-")`,
		`owner.endsWith("-")`,
		`owner.includes("--")`,
		`repo === "." || repo === ".."`,
		`/[\p{Cc}\p{Zl}\p{Zp}]/u`,
	} {
		assert.Contains(t, script, fragment)
	}
	assert.NotContains(t, script, "if (dryRun) dryRunKey", "a successful formal import must consume the matching dry run")
}

func TestAdminUIImportGateTracksEveryKeyAndExpiresWhileOpen(t *testing.T) {
	body, _, ok := Asset(AssetPath("jobs.js"))
	require.True(t, ok)
	script := string(body)

	for _, fragment := range []string{
		"const dryRunExpiries = new Map()",
		"dryRunExpiries.set(key, expiresAt)",
		"dryRunExpiries.delete(key)",
		"function freshDryRunExpiry(request)",
		"window.setTimeout(syncFormalButton",
		"if (!dryRun && !freshDryRunExpiry(request))",
	} {
		assert.Contains(t, script, fragment)
	}
	assert.NotContains(t, script, "let dryRunKey", "one key cannot represent multiple successful previews")
}

func TestAdminUIJobPollingFailureIsVisibleAndRecoverable(t *testing.T) {
	body, _, ok := Asset(AssetPath("jobs.js"))
	require.True(t, ok)
	script := string(body)

	assert.Contains(t, script, "pollPaused = true")
	assert.Contains(t, script, "自动刷新已暂停")
	assert.Contains(t, script, "pollPaused = false")
	assert.Contains(t, script, "if (pollPaused")
}

func TestAdminUIJobDetailRejectsOutOfOrderResponsesAndStaleActions(t *testing.T) {
	body, _, ok := Asset(AssetPath("jobs.js"))
	require.True(t, ok)
	script := string(body)

	guard := "selectedID !== requestedID || Number(job.id) !== requestedID"
	assert.GreaterOrEqual(t, strings.Count(script, guard), 2, "both selection and polling responses must match the current job")
	assert.Contains(t, script, "cancel.dataset.jobId = String(job.id)")
	assert.Contains(t, script, "Number(button.dataset.jobId) !== selectedID")
	assert.Contains(t, script, "Number(selectedJob.id) !== selectedID")
	assert.Contains(t, script, `selectedJob.kind === "rerender"`)
	assert.Contains(t, script, "单事务会回滚")
	assert.Contains(t, script, "loadCommentTotal(); if (selectedID)", "top-level refresh must also refresh the rerender scope")
}

func TestAdminUIUsesAllAvailableOperationalContextWithoutInventingFields(t *testing.T) {
	overview, _, ok := Asset(AssetPath("overview.js"))
	require.True(t, ok)
	for _, fragment := range []string{"data.version", "data.started_at", "data.uptime_seconds", "database", "smtp", "github_import"} {
		assert.Contains(t, string(overview), fragment)
	}
	assert.NotContains(t, string(overview), "/api/admin/audit/query", "Overview already returns a bounded recent_audit list")

	jobs, _, ok := Asset(AssetPath("jobs.js"))
	require.True(t, ok)
	assert.Contains(t, string(jobs), "/api/admin/overview")
	assert.Contains(t, string(jobs), "[data-comment-total]")

	users, _, ok := Asset(AssetPath("users.js"))
	require.True(t, ok)
	assert.Contains(t, string(users), "item.ban_reason")
	for _, fragment := range []string{"item.email_source", "item.notify_replies", "GitHub 登录授权", "GitHub 公开资料", "提交记录", "回复通知"} {
		assert.Contains(t, string(users), fragment)
	}

	comments, _, ok := Asset(AssetPath("comments.js"))
	require.True(t, ok)
	for _, fragment := range []string{"created_after", "created_before", "item.parent.body_md", "item.parent.author.login", "item.parent.deleted_at"} {
		assert.Contains(t, string(comments), fragment)
	}
}

func TestAdminCommentsPaginationUsesAppliedFilterSnapshot(t *testing.T) {
	body, _, ok := Asset(AssetPath("comments.js"))
	require.True(t, ok)
	script := string(body)
	for _, fragment := range []string{
		"let appliedFilters = null;",
		"const reuseFilters = (append || reuseApplied) && appliedFilters;",
		"const filters = preparedFilters || (reuseFilters ? appliedFilters : filterValues());",
		"if (!preparedFilters && !reuseFilters && !validate(filters)) return;",
		"appliedFilters = Object.freeze({ ...filters });",
		"await load({ reuseApplied: true });",
	} {
		assert.Contains(t, script, fragment)
	}
	assert.NotContains(t, script, "event.preventDefault(); cursor = 0; load();")
	assert.NotContains(t, script, "() => { cursor = 0; load(); }")
}

func TestAdminListModulesUseAtomicAppliedFilterSnapshots(t *testing.T) {
	for _, name := range []string{"comments.js", "users.js", "mail.js", "jobs.js"} {
		body, _, ok := Asset(AssetPath(name))
		require.True(t, ok, name)
		script := string(body)
		for _, fragment := range []string{
			"let appliedFilters = null;",
			"const reuseFilters = (append || reuseApplied) && appliedFilters;",
			"const filters = preparedFilters || (reuseFilters ? appliedFilters : filterValues());",
			"if (!append) { cursor = 0; more.hidden = true; }",
			"appliedFilters = Object.freeze({ ...filters });",
		} {
			assert.Contains(t, script, fragment, name)
		}
		assert.NotContains(t, script, "cursor = 0; load", name)
	}

	systemBody, _, ok := Asset(AssetPath("system.js"))
	require.True(t, ok)
	systemScript := string(systemBody)
	for _, fragment := range []string{
		"let auditAppliedFilters = null;",
		"const reuseFilters = (append || reuseApplied) && auditAppliedFilters;",
		"const filters = reuseFilters ? auditAppliedFilters : auditFilterValues();",
		"if (!append) { auditCursor = 0; auditMore.hidden = true; }",
		"auditAppliedFilters = Object.freeze({ ...filters });",
	} {
		assert.Contains(t, systemScript, fragment)
	}
	assert.NotContains(t, systemScript, "auditCursor = 0; loadAudit()")
}

func TestAdminListModulesQueueLatestNonAppendIntentDuringAppend(t *testing.T) {
	for _, name := range []string{"comments.js", "users.js", "mail.js", "jobs.js"} {
		body, _, ok := Asset(AssetPath(name))
		require.True(t, ok, name)
		script := string(body)
		for _, fragment := range []string{
			"let pendingLoad = null;",
			"preparedFilters = null",
			"const filters = preparedFilters || (reuseFilters ? appliedFilters : filterValues());",
			"if (!preparedFilters && !reuseFilters && !validate",
			"if (loading) {",
			"if (!append) pendingLoad = { reuseApplied, preparedFilters: filters };",
			"const next = pendingLoad;",
			"pendingLoad = null;",
			"if (next) void load",
		} {
			assert.Contains(t, script, fragment, name)
		}
		assert.Less(t, strings.Index(script, "const filters = preparedFilters"), strings.Index(script, "if (loading) {"), name)
	}
}

func TestAdminRefreshesRejectOutOfOrderResponses(t *testing.T) {
	overviewBody, _, ok := Asset(AssetPath("overview.js"))
	require.True(t, ok)
	overview := string(overviewBody)
	assert.Contains(t, overview, "let loadGeneration = 0;")
	assert.Contains(t, overview, "const generation = ++loadGeneration;")
	assert.GreaterOrEqual(t, strings.Count(overview, "generation !== loadGeneration"), 2)

	systemBody, _, ok := Asset(AssetPath("system.js"))
	require.True(t, ok)
	system := string(systemBody)
	for _, fragment := range []string{
		"let systemLoadGeneration = 0;",
		"const generation = ++systemLoadGeneration;",
		"generation !== systemLoadGeneration",
		"let auditGeneration = 0;",
		"const generation = ++auditGeneration;",
		"generation !== auditGeneration",
	} {
		assert.Contains(t, system, fragment)
	}
	assert.Contains(t, system, "data.started_at")
	assert.Contains(t, system, "启动时间")
}

func TestAdminSystemChecksKeepIndependentInflightState(t *testing.T) {
	body, _, ok := Asset(AssetPath("system.js"))
	require.True(t, ok)
	script := string(body)
	for _, fragment := range []string{
		"const checkGenerations = new Map();",
		"const checkingKinds = new Set();",
		"const checking = checkingKinds.has(kind);",
		"button.disabled = !configured || checking;",
		`button.textContent = checking ? "检查中…" : "立即检查";`,
		"if (checkingKinds.has(kind)) return;",
		"const checkGeneration = (checkGenerations.get(kind) || 0) + 1;",
		"checkGenerations.set(kind, checkGeneration);",
		"checkingKinds.add(kind);",
		"checkGenerations.get(kind) !== checkGeneration",
		"checkingKinds.delete(kind);",
	} {
		assert.Contains(t, script, fragment)
	}
	assert.GreaterOrEqual(t, strings.Count(script, "systemLoadGeneration += 1;"), 2, "check start and finish both invalidate pending GETs")
	assert.NotContains(t, script, "let systemGeneration = 0;")
}

func TestAdminUICSSResponsiveAccessibleAndMotionSafe(t *testing.T) {
	body, _, ok := Asset(AssetPath("admin.css"))
	require.True(t, ok)
	stylesheet := string(body)
	for _, fragment := range []string{
		"oklch(", "--accent", "width: 248px", "max-width: 1040px", "@media (max-width: 760px)",
		"@media (prefers-color-scheme: dark)", "@media (prefers-reduced-motion: reduce)",
		":focus-visible", "min-height: 40px", "font-variant-numeric: tabular-nums", "env(safe-area-inset-",
	} {
		assert.Contains(t, stylesheet, fragment)
	}
	assert.NotContains(t, stylesheet, "transition: all")
	assert.NotContains(t, stylesheet, "linear-gradient")
	assert.NotContains(t, stylesheet, "backdrop-filter")
	assert.Contains(t, stylesheet, ".filter-bar-wide .field-grow { flex: none; }")
	assert.Contains(t, stylesheet, ".record-actions { flex-wrap: wrap;")
	assert.Contains(t, stylesheet, ".email-value { min-width: 0;")
	assert.Contains(t, stylesheet, "--danger-solid:")
	assert.Contains(t, stylesheet, "--accent-solid:")
	assert.Contains(t, stylesheet, ".button-danger { background: var(--danger-solid);")
	assert.Contains(t, stylesheet, ".toast[data-tone=\"success\"] { background: var(--accent-solid);")
	assert.GreaterOrEqual(t, strings.Count(stylesheet, "--surface-muted:"), 2, "light and dark themes both need a neutral surface step")
	assert.Contains(t, stylesheet, ".button[disabled] { cursor: not-allowed;")
	assert.Contains(t, stylesheet, ".button[aria-busy=\"true\"] { cursor: wait;")
}
