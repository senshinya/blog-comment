const { api } = window.AdminAPI;
const { element, clear, formatTime, formatDuration, emptyState, errorMessage, toast, setBusy } = window.AdminUI;

const summary = document.querySelector("[data-system-summary]");
const checks = document.querySelector("[data-check-list]");
const auditForm = document.querySelector("[data-audit-filter]");
const auditList = document.querySelector("[data-audit-list]");
const auditMore = document.querySelector("[data-audit-more]");
let systemData = null;
let auditCursor = 0;

const checkNames = { database: "数据库", smtp: "SMTP", github: "GitHub 导入" };
const checkStatus = { ok: "正常", failed: "失败", unavailable: "不可用" };

function summaryItem(label, value, state) {
  const item = element("div", "summary-row");
  item.append(element("dt", "", label), element("dd", state ? `badge badge-${state}` : "mono", value));
  return item;
}

function renderSystem(data) {
  systemData = data; clear(summary); summary.removeAttribute("aria-busy");
  const publicInfo = element("section", "system-panel"); publicInfo.append(element("p", "eyebrow", "公开运行信息"), element("h2", "", "服务"));
  const publicList = element("dl", "summary-list");
  publicList.append(summaryItem("版本", data.version || "未标记"), summaryItem("已运行", formatDuration(data.uptime_seconds)), summaryItem("SITE_ORIGIN", data.site_origin), summaryItem("PUBLIC_URL", data.public_url)); publicInfo.append(publicList);
  const configured = element("section", "system-panel system-panel-muted"); configured.append(element("p", "eyebrow", "仅显示布尔状态"), element("h2", "", "配置"));
  const configList = element("dl", "summary-list");
  configList.append(summaryItem("数据库", data.configured.database ? "已配置" : "未配置", data.configured.database ? "ok" : "danger"), summaryItem("SMTP", data.configured.smtp ? "已配置" : "未配置", data.configured.smtp ? "ok" : "danger"), summaryItem("GitHub token", data.configured.github_import ? "已配置" : "未配置", data.configured.github_import ? "ok" : "danger")); configured.append(configList);
  summary.append(publicInfo, configured); renderChecks(data);
}

function renderChecks(data) {
  clear(checks);
  for (const kind of ["database", "smtp", "github"]) {
    const result = data.checks?.[kind];
    const row = element("article", "check-row");
    const copy = element("div", "check-copy"); copy.append(element("strong", "", checkNames[kind]), element("span", "", result ? `${checkStatus[result.status] || result.status} · ${formatTime(result.checked_at)}${result.code ? ` · ${result.code}` : ""}` : "尚未手动检查"));
    const button = element("button", "button button-quiet", "立即检查"); button.type = "button"; button.dataset.checkKind = kind; button.disabled = !data.configured[kind === "github" ? "github_import" : kind];
    row.append(copy, button); checks.append(row);
  }
}

async function loadSystem() {
  try { renderSystem(await api("/api/admin/system")); }
  catch (error) { clear(summary); summary.append(emptyState("无法读取系统状态", errorMessage(error))); clear(checks); checks.append(emptyState("检查状态不可用", errorMessage(error))); toast(errorMessage(error), "danger"); }
}

checks.addEventListener("click", async (event) => {
  const button = event.target.closest("[data-check-kind]"); if (!button) return;
  setBusy(button, true, "检查中…");
  try { const result = await api(`/api/admin/system/checks/${button.dataset.checkKind}`, { method: "POST" }); systemData.checks[button.dataset.checkKind] = result; renderChecks(systemData); toast(`${checkNames[button.dataset.checkKind]}检查完成`, result.status === "ok" ? "success" : "danger"); }
  catch (error) { toast(errorMessage(error), "danger"); setBusy(button, false); }
});

function auditValues() {
  const data = new FormData(auditForm);
  return { before_id: auditCursor, limit: 50, resource_type: String(data.get("resource_type") || ""), outcome: String(data.get("outcome") || "") };
}

function auditRecord(item) {
  const row = element("article", "record audit-record");
  const main = element("div", "audit-main"); main.append(element("strong", "", item.action), element("span", "", `${item.resource_type || "system"}${item.resource_id ? ` #${item.resource_id}` : ""}`));
  const meta = element("div", "record-meta"); meta.append(element("span", `badge badge-${item.outcome === "succeeded" ? "ok" : item.outcome === "failed" ? "danger" : "neutral"}`, item.outcome), element("span", "mono", item.request_id || "无 request ID"), element("time", "mono", formatTime(item.created_at)));
  row.append(main, meta); return row;
}

async function loadAudit({ append = false } = {}) {
  const control = append ? auditMore : auditForm.querySelector('button[type="submit"]'); setBusy(control, true, append ? "加载中…" : "筛选中…"); auditList.setAttribute("aria-busy", "true");
  if (!append) { clear(auditList); auditList.append(element("div", "loading-row", "正在读取审计日志…")); }
  try {
    const page = await api("/api/admin/audit/query", { method: "POST", body: auditValues() }); if (!append) clear(auditList);
    for (const item of page.items || []) auditList.append(auditRecord(item));
    if (!append && !(page.items || []).length) auditList.append(emptyState("没有匹配操作", "审计记录不会保存邮箱、正文、搜索词或凭据。"));
    auditCursor = page.next_before_id || 0; auditMore.hidden = !auditCursor;
  } catch (error) { if (!append) { clear(auditList); auditList.append(emptyState("无法读取审计日志", errorMessage(error))); } toast(errorMessage(error), "danger"); }
  finally { auditList.removeAttribute("aria-busy"); setBusy(control, false); }
}

auditForm.addEventListener("submit", (event) => { event.preventDefault(); auditCursor = 0; loadAudit(); });
auditMore.addEventListener("click", () => loadAudit({ append: true }));
document.querySelector("[data-refresh]")?.addEventListener("click", () => { loadSystem(); auditCursor = 0; loadAudit(); });
loadSystem(); loadAudit();
