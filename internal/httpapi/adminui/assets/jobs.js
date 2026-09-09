const { api } = window.AdminAPI;
const { element, clear, formatTime, emptyState, errorMessage, toast, setBusy, confirmAction } = window.AdminUI;

const importForm = document.querySelector("[data-import-form]");
const formalButton = document.querySelector("[data-formal-import]");
const rerenderForm = document.querySelector("[data-rerender-form]");
const filterForm = document.querySelector("[data-job-filter]");
const list = document.querySelector("[data-job-list]");
const detail = document.querySelector("[data-job-detail]");
const more = document.querySelector("[data-load-more]");
const commentTotal = document.querySelector("[data-comment-total]");
const translationRefresh = document.querySelector("[data-translation-bulk-refresh]");
const translationStatus = document.querySelector("[data-translation-bulk-status]");
let cursor = 0;
let selectedID = 0;
let selectedJob = null;
let pollTimer = 0;
let dryRunTimer = 0;
let pollPaused = false;
let loading = false;
let appliedFilters = null;
let pendingLoad = null;
const dryRunExpiries = new Map();
const terminal = new Set(["succeeded", "failed", "cancelled", "interrupted"]);
const dryRunWindow = 30 * 60 * 1000;

function importValues(dryRun) {
  const data = new FormData(importForm);
  const categories = String(data.get("categories") || "").split("\n").map((value) => value.trim()).filter(Boolean);
  return { repo: String(data.get("repo") || "").trim(), categories: [...new Set(categories)], dry_run: dryRun };
}

function importKey(request) {
  return JSON.stringify({ repo: request.repo, categories: request.categories });
}

function rememberDryRun(job) {
  if (job.kind !== "import_giscus" || job.status !== "succeeded" || !job.params?.dry_run || !job.finished_at) return;
  const expiresAt = new Date(job.finished_at).getTime() + dryRunWindow;
  if (!Number.isFinite(expiresAt) || expiresAt <= Date.now()) return;
  const key = importKey({ repo: job.params.repo || "", categories: job.params.categories || [] });
  dryRunExpiries.set(key, expiresAt);
}

function freshDryRunExpiry(request) {
  const key = importKey(request);
  const expiresAt = dryRunExpiries.get(key) || 0;
  if (Date.now() >= expiresAt) {
    dryRunExpiries.delete(key);
    return 0;
  }
  return expiresAt;
}

function validGitHubRepo(value) {
  const parts = value.split("/");
  if (parts.length !== 2) return false;
  const [owner, repo] = parts;
  if (!owner || owner.length > 39 || !repo || repo.length > 100) return false;
  if (!/^[A-Za-z0-9-]+$/.test(owner) || owner.startsWith("-") || owner.endsWith("-") || owner.includes("--")) return false;
  if (repo === "." || repo === "..") return false;
  return /^[A-Za-z0-9_.-]+$/.test(repo);
}

function validateImport(request) {
  const repoError = importForm.querySelector('[data-field-error="repo"]');
  const categoryError = importForm.querySelector('[data-field-error="categories"]');
  repoError.textContent = ""; categoryError.textContent = "";
  if (!validGitHubRepo(request.repo)) { repoError.textContent = "请输入有效的 owner/repo"; importForm.elements.repo.focus(); return false; }
  if (!request.categories.length || request.categories.length > 20) { categoryError.textContent = "请输入 1–20 个 category，每行一个"; importForm.elements.categories.focus(); return false; }
  if (request.categories.some((value) => Array.from(value).length > 100 || /[\p{Cc}\p{Zl}\p{Zp}]/u.test(value))) { categoryError.textContent = "每个 category 需为 1–100 个安全字符"; importForm.elements.categories.focus(); return false; }
  return true;
}

function syncFormalButton() {
  window.clearTimeout(dryRunTimer);
  for (const [key, expiresAt] of dryRunExpiries) {
    if (Date.now() >= expiresAt) dryRunExpiries.delete(key);
  }
  const expiresAt = freshDryRunExpiry(importValues(false));
  formalButton.disabled = !expiresAt;
  if (expiresAt) dryRunTimer = window.setTimeout(syncFormalButton, Math.max(25, expiresAt - Date.now() + 25));
}
importForm.addEventListener("input", syncFormalButton);

function filterValues() {
  const data = new FormData(filterForm);
  return { kind: String(data.get("kind") || ""), status: String(data.get("status") || "") };
}

function validateFilters(filters) {
  const kinds = new Set(["", "import_giscus", "rerender"]);
  const statuses = new Set(["", "queued", "running", "succeeded", "failed", "cancelled", "interrupted"]);
  if (kinds.has(filters.kind) && statuses.has(filters.status)) return true;
  toast("任务筛选条件无效，请重新选择", "danger");
  return false;
}

const labels = { import_giscus: "giscus 导入", rerender: "重渲染", queued: "排队中", running: "运行中", succeeded: "成功", failed: "失败", cancelled: "已取消", interrupted: "已中断" };

function jobRecord(job) {
  const button = element("button", "job-row");
  button.type = "button"; button.dataset.jobId = String(job.id); button.setAttribute("aria-pressed", String(job.id === selectedID));
  button.append(element("span", `status-beacon status-${job.status}`, ""), element("strong", "", labels[job.kind] || job.kind), element("span", "badge", labels[job.status] || job.status), element("time", "mono", formatTime(job.created_at)));
  return button;
}

async function loadJobs({ append = false, reuseApplied = false, preparedFilters = null } = {}) {
  const reuseFilters = (append || reuseApplied) && appliedFilters;
  const filters = preparedFilters || (reuseFilters ? appliedFilters : filterValues());
  if (!preparedFilters && !reuseFilters && !validateFilters(filters)) return;
  if (loading) {
    if (!append) pendingLoad = { reuseApplied, preparedFilters: filters };
    return;
  }
  if (!append) { cursor = 0; more.hidden = true; }
  if (!append && !reuseApplied) appliedFilters = Object.freeze({ ...filters });
  const query = { ...filters, before_id: cursor, limit: 50 };
  loading = true; list.setAttribute("aria-busy", "true");
  const control = append ? more : filterForm.querySelector('button[type="submit"]'); setBusy(control, true, append ? "加载中…" : "筛选中…");
  if (!append) { clear(list); list.append(element("div", "loading-row", "正在读取任务…")); }
  try {
    const page = await api("/api/admin/jobs/query", { method: "POST", body: query });
    if (!append) clear(list);
    for (const job of page.items || []) list.append(jobRecord(job));
    if (!append && !(page.items || []).length) list.append(emptyState("还没有任务", "可以先运行一次 giscus 预演或创建重渲染任务。"));
    cursor = page.next_before_id || 0; more.hidden = !cursor;
    for (const job of page.items || []) rememberDryRun(job);
    syncFormalButton();
  } catch (error) {
    if (!append) { clear(list); list.append(emptyState("无法读取任务", errorMessage(error))); }
    toast(errorMessage(error), "danger");
  } finally {
    loading = false; list.removeAttribute("aria-busy"); setBusy(control, false);
    const next = pendingLoad;
    pendingLoad = null;
    if (next) void loadJobs(next);
  }
}

function dataRows(value) {
  const rows = element("dl", "job-data");
  const source = value && typeof value === "object" ? value : {};
  for (const [key, raw] of Object.entries(source)) {
    const pair = element("div");
    const shown = raw && typeof raw === "object" ? JSON.stringify(raw) : String(raw);
    pair.append(element("dt", "", key), element("dd", "mono", shown)); rows.append(pair);
  }
  if (!rows.children.length) rows.append(element("div", "empty-copy", "暂无结构化数据"));
  return rows;
}

function buildDetail(job) {
  clear(detail);
  const head = element("div", "job-detail-head");
  head.append(element("div", "", ""), element("span", "badge", labels[job.status] || job.status));
  head.firstElementChild.append(element("p", "eyebrow", `任务 #${job.id}`), element("h2", "", labels[job.kind] || job.kind));
  const status = head.lastElementChild;
  status.dataset.jobStatus = "";
  status.setAttribute("role", "status");
  status.setAttribute("aria-live", "polite");
  status.setAttribute("aria-atomic", "true");
  const timeline = element("dl", "facts"); timeline.dataset.jobTimeline = "";
  const progress = element("section", "job-progress"); progress.dataset.jobProgress = "";
  const actions = element("div", "record-actions");
  const cancel = element("button", "button button-danger", "请求取消"); cancel.type = "button"; cancel.dataset.jobAction = "cancel";
  const retry = element("button", "button button-primary", "按原参数重试"); retry.type = "button"; retry.dataset.jobAction = "retry";
  actions.append(cancel, retry);
  detail.append(head, timeline, progress, actions);
  updateDetail(job);
}

function updateDetail(job) {
  selectedJob = job;
  pollPaused = false;
  detail.querySelector("[data-poll-error]")?.remove();
  const status = detail.querySelector("[data-job-status]");
  if (!status) return buildDetail(job);
  status.className = `badge badge-${job.status === "failed" ? "danger" : job.status === "succeeded" ? "ok" : "neutral"}`;
  const nextStatus = labels[job.status] || job.status;
  if (status.textContent !== nextStatus) status.textContent = nextStatus;
  const timeline = detail.querySelector("[data-job-timeline]"); clear(timeline);
  for (const [label, value] of [["创建", formatTime(job.created_at)], ["开始", formatTime(job.started_at)], ["结束", formatTime(job.finished_at)]]) { const pair = element("div"); pair.append(element("dt", "", label), element("dd", "mono", value)); timeline.append(pair); }
  const progress = detail.querySelector("[data-job-progress]"); clear(progress);
  progress.append(element("h3", "", "参数"), dataRows(job.params), element("h3", "", "进度"), dataRows(job.progress));
  if (job.error_summary) progress.append(element("p", "inline-error", `${job.error_summary}${job.error_code ? ` · ${job.error_code}` : ""}`));
  if (terminal.has(job.status)) progress.append(element("h3", "", "结果"), dataRows(job.result));
  const cancel = detail.querySelector('[data-job-action="cancel"]'); const retry = detail.querySelector('[data-job-action="retry"]');
  cancel.dataset.jobId = String(job.id); retry.dataset.jobId = String(job.id);
  cancel.hidden = !["queued", "running"].includes(job.status); retry.hidden = !["failed", "cancelled", "interrupted"].includes(job.status);
  rememberDryRun(job); syncFormalButton();
  schedulePoll(job);
}

function schedulePoll(job) {
  window.clearTimeout(pollTimer);
  if (pollPaused || terminal.has(job.status) || document.visibilityState !== "visible") return;
  pollTimer = window.setTimeout(pollSelected, 2000);
}

async function pollSelected() {
  if (!selectedID || document.visibilityState !== "visible") return;
  const requestedID = selectedID;
  try {
    const job = await api(`/api/admin/jobs/${requestedID}`);
    if (selectedID !== requestedID || Number(job.id) !== requestedID) return;
    updateDetail(job);
  } catch (error) {
    if (selectedID !== requestedID) return;
    pollPaused = true;
    let message = detail.querySelector("[data-poll-error]");
    if (!message) { message = element("p", "inline-error"); message.dataset.pollError = ""; detail.append(message); }
    message.textContent = "自动刷新已暂停。请使用页面顶部的刷新按钮重试。";
    toast(errorMessage(error), "danger");
  }
}

async function selectJob(id) {
  const requestedID = Number(id);
  selectedID = requestedID; pollPaused = false; window.clearTimeout(pollTimer);
  for (const row of list.querySelectorAll("[data-job-id]")) row.setAttribute("aria-pressed", String(Number(row.dataset.jobId) === selectedID));
  detail.setAttribute("aria-busy", "true");
  try {
    const job = await api(`/api/admin/jobs/${requestedID}`);
    if (selectedID !== requestedID || Number(job.id) !== requestedID) return;
    buildDetail(job);
  } catch (error) {
    if (selectedID === requestedID) { clear(detail); detail.append(emptyState("无法读取任务", errorMessage(error))); }
  } finally {
    if (selectedID === requestedID) detail.removeAttribute("aria-busy");
  }
}

async function enqueueImport(dryRun, control) {
  const request = importValues(dryRun); if (!validateImport(request)) return;
  if (!dryRun && !freshDryRunExpiry(request)) {
    syncFormalButton(); toast("匹配的预演已过期或尚未成功，请重新运行预演", "danger"); importForm.elements.repo.focus(); return;
  }
  if (!dryRun) {
    const confirmed = await confirmAction({ title: "开始正式导入？", description: `${request.repo} · ${request.categories.length} 个 category。仅会使用服务端配置的 token。`, confirmLabel: "正式导入", danger: true });
    if (!confirmed) return;
  }
  setBusy(control, true, dryRun ? "创建预演…" : "创建导入…");
  try {
    const job = await api("/api/admin/jobs/import", { method: "POST", body: request });
    formalButton.disabled = true; toast(dryRun ? "预演任务已创建" : "正式导入任务已创建", "success"); await loadJobs({ reuseApplied: true }); await selectJob(job.id);
  } catch (error) { toast(errorMessage(error), "danger"); }
  finally { setBusy(control, false); syncFormalButton(); }
}

importForm.addEventListener("submit", (event) => { event.preventDefault(); enqueueImport(true, importForm.querySelector("[data-dry-run]")); });
formalButton.addEventListener("click", () => enqueueImport(false, formalButton));
translationRefresh.addEventListener("click", async () => {
  if (translationRefresh.disabled) return;
  setBusy(translationRefresh, true, "等待确认…");
  try {
    const confirmed = await confirmAction({
      title: "全量刷新翻译？",
      description: "全部未删除评论将重新排队翻译。现有译文缓存会清空，生成完成前回退为原文；此操作会调用翻译 API 并产生相应费用。",
      confirmLabel: "全量刷新翻译",
      danger: true,
    });
    if (!confirmed) return;
    translationRefresh.textContent = "正在提交…";
    const result = await api("/api/admin/translation/refresh", { method: "POST", body: {} });
    translationStatus.className = "translation-help";
    translationStatus.textContent = `已将 ${result.queued_count} 条评论加入翻译队列。后台将逐条生成译文；可稍后在评论页刷新查看。`;
    translationStatus.hidden = false;
    toast("全量翻译刷新已排队", "success");
  } catch (error) {
    translationStatus.className = "inline-error";
    translationStatus.textContent = errorMessage(error);
    translationStatus.hidden = false;
    toast(errorMessage(error), "danger");
  } finally {
    setBusy(translationRefresh, false);
    translationRefresh.focus();
  }
});
rerenderForm.addEventListener("submit", async (event) => {
  event.preventDefault(); const batch = Number(new FormData(rerenderForm).get("batch")); const error = rerenderForm.querySelector('[data-field-error="batch"]'); error.textContent = "";
  if (!Number.isInteger(batch) || batch < 1 || batch > 10000) { error.textContent = "Batch 必须在 1–10000 之间"; rerenderForm.elements.batch.focus(); return; }
  const confirmed = await confirmAction({ title: "创建重渲染任务？", description: `Batch ${batch}。任务以单事务运行，期间评论写入可能等待。`, confirmLabel: "创建重渲染", danger: true }); if (!confirmed) return;
  const control = rerenderForm.querySelector('button[type="submit"]'); setBusy(control, true, "创建中…");
  try { const job = await api("/api/admin/jobs/rerender", { method: "POST", body: { batch } }); toast("重渲染任务已创建", "success"); await loadJobs({ reuseApplied: true }); await selectJob(job.id); }
  catch (errorValue) { toast(errorMessage(errorValue), "danger"); }
  finally { setBusy(control, false); }
});
filterForm.addEventListener("submit", (event) => { event.preventDefault(); loadJobs(); });
more.addEventListener("click", () => loadJobs({ append: true }));
list.addEventListener("click", (event) => { const row = event.target.closest("[data-job-id]"); if (row) selectJob(row.dataset.jobId); });
detail.addEventListener("click", async (event) => {
  const button = event.target.closest("[data-job-action]");
  if (!button || !selectedJob || Number(button.dataset.jobId) !== selectedID || Number(selectedJob.id) !== selectedID) return;
  const actionJobID = Number(button.dataset.jobId);
  const retry = button.dataset.jobAction === "retry";
  const cancelImpact = selectedJob.kind === "rerender" ? "停止时整个重渲染单事务会回滚。" : "已提交的导入批次不会回滚。";
  const confirmed = await confirmAction({ title: retry ? "按原参数重试？" : "请求取消任务？", description: retry ? `任务 #${actionJobID} 的安全参数会复制到新任务。` : `任务 #${actionJobID} 将尽快停止；${cancelImpact}`, confirmLabel: retry ? "创建重试" : "请求取消", danger: !retry }); if (!confirmed) return;
  setBusy(button, true);
  try {
    const result = await api(`/api/admin/jobs/${actionJobID}/${button.dataset.jobAction}`, { method: "POST" });
    toast(retry ? "重试任务已创建" : "取消请求已登记", "success"); await loadJobs({ reuseApplied: true });
    if (selectedID !== actionJobID) return;
    if (retry && result) await selectJob(result.id); else await selectJob(actionJobID);
  }
  catch (error) { toast(errorMessage(error), "danger"); }
  finally { setBusy(button, false); }
});
document.addEventListener("visibilitychange", () => { if (document.visibilityState === "visible" && selectedJob) schedulePoll(selectedJob); else window.clearTimeout(pollTimer); });
document.querySelector("[data-refresh]")?.addEventListener("click", () => { pollPaused = false; loadJobs(); loadCommentTotal(); if (selectedID) pollSelected(); });
async function loadCommentTotal() {
  try { const overview = await api("/api/admin/overview"); commentTotal.textContent = `${overview.comments.total} 条评论可纳入重渲染`; }
  catch (_) { commentTotal.textContent = "评论总数暂不可用"; }
}
loadJobs(); loadCommentTotal();
