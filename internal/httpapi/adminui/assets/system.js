const { api } = window.AdminAPI;
const { element, clear, formatTime, formatDuration, emptyState, errorMessage, toast, setBusy } = window.AdminUI;

const summary = document.querySelector("[data-system-summary]");
const checks = document.querySelector("[data-check-list]");
const auditForm = document.querySelector("[data-audit-filter]");
const auditList = document.querySelector("[data-audit-list]");
const auditMore = document.querySelector("[data-audit-more]");
let systemData = null;
let auditCursor = 0;
let auditAppliedFilters = null;
let systemLoadGeneration = 0;
let auditGeneration = 0;
let auditBusyControl = null;
const checkGenerations = new Map();
const checkingKinds = new Set();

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
  publicList.append(summaryItem("版本", data.version || "未标记"), summaryItem("启动时间", formatTime(data.started_at)), summaryItem("已运行", formatDuration(data.uptime_seconds)), summaryItem("SITE_ORIGIN", data.site_origin), summaryItem("PUBLIC_URL", data.public_url)); publicInfo.append(publicList);
  const configured = element("section", "system-panel system-panel-muted"); configured.append(element("p", "eyebrow", "仅显示布尔状态"), element("h2", "", "配置"));
  const configList = element("dl", "summary-list");
  configList.append(summaryItem("数据库", data.configured.database ? "已配置" : "未配置", data.configured.database ? "ok" : "danger"), summaryItem("SMTP", data.configured.smtp ? "已配置" : "未配置", data.configured.smtp ? "ok" : "danger"), summaryItem("GitHub token", data.configured.github_import ? "已配置" : "未配置", data.configured.github_import ? "ok" : "danger")); configured.append(configList);
  summary.append(publicInfo, configured); renderChecks(data);
}

function renderChecks(data) {
  clear(checks);
  for (const kind of ["database", "smtp", "github"]) {
    const result = data.checks?.[kind];
    const checking = checkingKinds.has(kind);
    const configured = data.configured[kind === "github" ? "github_import" : kind];
    const row = element("article", "check-row");
    const copy = element("div", "check-copy"); copy.append(element("strong", "", checkNames[kind]), element("span", "", result ? `${checkStatus[result.status] || result.status} · ${formatTime(result.checked_at)}${result.code ? ` · ${result.code}` : ""}` : "尚未手动检查"));
    const button = element("button", "button button-quiet"); button.type = "button"; button.dataset.checkKind = kind;
    button.textContent = checking ? "检查中…" : "立即检查";
    button.disabled = !configured || checking;
    if (checking) button.setAttribute("aria-busy", "true");
    row.append(copy, button); checks.append(row);
  }
}

async function loadSystem() {
  const generation = ++systemLoadGeneration;
  try {
    const data = await api("/api/admin/system");
    if (generation !== systemLoadGeneration) return;
    renderSystem(data);
  } catch (error) {
    if (generation !== systemLoadGeneration) return;
    clear(summary); summary.append(emptyState("无法读取系统状态", errorMessage(error)));
    clear(checks); checks.append(emptyState("检查状态不可用", errorMessage(error)));
    toast(errorMessage(error), "danger");
  }
}

checks.addEventListener("click", async (event) => {
  const button = event.target.closest("[data-check-kind]"); if (!button) return;
  const kind = button.dataset.checkKind;
  if (checkingKinds.has(kind)) return;
  const checkGeneration = (checkGenerations.get(kind) || 0) + 1;
  checkGenerations.set(kind, checkGeneration);
  checkingKinds.add(kind);
  systemLoadGeneration += 1;
  renderChecks(systemData);
  try {
    const result = await api(`/api/admin/system/checks/${kind}`, { method: "POST" });
    if (checkGenerations.get(kind) !== checkGeneration) return;
    systemData = { ...systemData, checks: { ...(systemData.checks || {}), [kind]: result } };
    toast(`${checkNames[kind]}检查完成`, result.status === "ok" ? "success" : "danger");
    void loadAudit({ reuseApplied: true });
  } catch (error) {
    if (checkGenerations.get(kind) !== checkGeneration) return;
    toast(errorMessage(error), "danger");
  } finally {
    if (checkGenerations.get(kind) === checkGeneration) {
      checkingKinds.delete(kind);
      systemLoadGeneration += 1;
      renderChecks(systemData);
    }
  }
});

function auditFilterValues() {
  const data = new FormData(auditForm);
  return { resource_type: String(data.get("resource_type") || ""), outcome: String(data.get("outcome") || "") };
}

function validateAuditFilters(filters) {
  const resources = new Set(["", "comment", "user", "outbox", "job", "system"]);
  const outcomes = new Set(["", "succeeded", "rejected", "failed"]);
  if (resources.has(filters.resource_type) && outcomes.has(filters.outcome)) return true;
  toast("审计筛选条件无效，请重新选择", "danger");
  return false;
}

function auditRecord(item) {
  const row = element("article", "record audit-record");
  const main = element("div", "audit-main"); main.append(element("strong", "", item.action), element("span", "", `${item.resource_type || "system"}${item.resource_id ? ` #${item.resource_id}` : ""}`));
  const meta = element("div", "record-meta"); meta.append(element("span", `badge badge-${item.outcome === "succeeded" ? "ok" : item.outcome === "failed" ? "danger" : "neutral"}`, item.outcome), element("span", "mono", item.request_id || "无 request ID"), element("time", "mono", formatTime(item.created_at)));
  row.append(main, meta); return row;
}

async function loadAudit({ append = false, reuseApplied = false } = {}) {
  const reuseFilters = (append || reuseApplied) && auditAppliedFilters;
  const filters = reuseFilters ? auditAppliedFilters : auditFilterValues();
  if (!reuseFilters && !validateAuditFilters(filters)) return;
  if (!append) { auditCursor = 0; auditMore.hidden = true; }
  if (!append && !reuseApplied) auditAppliedFilters = Object.freeze({ ...filters });
  const query = { ...filters, before_id: auditCursor, limit: 50 };
  const generation = ++auditGeneration;
  if (auditBusyControl) setBusy(auditBusyControl, false);
  const control = append ? auditMore : auditForm.querySelector('button[type="submit"]');
  auditBusyControl = control;
  setBusy(control, true, append ? "加载中…" : "筛选中…"); auditList.setAttribute("aria-busy", "true");
  if (!append) { clear(auditList); auditList.append(element("div", "loading-row", "正在读取审计日志…")); }
  try {
    const page = await api("/api/admin/audit/query", { method: "POST", body: query });
    if (generation !== auditGeneration) return;
    if (!append) clear(auditList);
    for (const item of page.items || []) auditList.append(auditRecord(item));
    if (!append && !(page.items || []).length) auditList.append(emptyState("没有匹配操作", "审计记录不会保存邮箱、正文、搜索词或凭据。"));
    auditCursor = page.next_before_id || 0; auditMore.hidden = !auditCursor;
  } catch (error) {
    if (generation !== auditGeneration) return;
    if (!append) { clear(auditList); auditList.append(emptyState("无法读取审计日志", errorMessage(error))); }
    toast(errorMessage(error), "danger");
  } finally {
    if (generation === auditGeneration) {
      auditList.removeAttribute("aria-busy"); setBusy(control, false); auditBusyControl = null;
    }
  }
}

auditForm.addEventListener("submit", (event) => { event.preventDefault(); loadAudit(); });
auditMore.addEventListener("click", () => loadAudit({ append: true }));
document.querySelector("[data-refresh]")?.addEventListener("click", () => { loadSystem(); loadAudit(); });
loadSystem(); loadAudit();

const translationForm = document.querySelector("[data-translation-form]");
const translationFields = document.querySelector("[data-translation-fields]");
const translationError = document.querySelector("[data-translation-error]");
const translationStatus = document.querySelector("[data-translation-status]");
const translationCheck = document.querySelector("[data-translation-check]");
const translationSave = translationForm.querySelector('button[type="submit"]');
let translationSaved = null;
let translationDirty = false;
let translationBusy = false;
let translationGeneration = 0;
const translationCodes = {
  not_configured: "请先启用并保存翻译配置。",
  authentication_failed: "鉴权失败，请检查 API Key。",
  model_unavailable: "指定模型不可用，请检查 model 和账号权限。",
  rate_limited: "接口限流，请稍后重试。",
  timeout: "检测超时，请稍后重试。",
  invalid_config: "配置无效，请检查端点、Key 和 model。",
  invalid_response: "返回格式不兼容，模型需要支持 JSON 格式的三语翻译。",
  canceled: "检测已取消，请重试。",
  upstream_error: "无法调用接口，请检查端点和服务状态。",
  translation_check_failed: "检测失败，请重新保存 API Key 后重试。",
};

function showTranslationSettings(data) {
  translationSaved = data;
  translationForm.elements.enabled.checked = data.enabled;
  translationForm.elements.base_url.value = data.base_url;
  translationForm.elements.model.value = data.model;
  translationForm.elements.api_key.value = "";
  document.querySelector("[data-translation-key-status]").textContent = data.has_api_key ? "（已配置）" : "（未配置）";
  translationDirty = false;
  translationCheck.disabled = !data.enabled;
  translationFields.disabled = false;
}

async function loadTranslationSettings() {
  if (translationDirty || translationBusy) return;
  const generation = ++translationGeneration;
  try {
    const data = await api("/api/admin/translation/config");
    if (generation !== translationGeneration || translationDirty || translationBusy) return;
    showTranslationSettings(data);
    translationStatus.textContent = data.enabled ? "翻译已启用。" : "翻译未启用，评论显示原文。";
  } catch (error) {
    if (generation !== translationGeneration || translationDirty || translationBusy) return;
    translationStatus.textContent = errorMessage(error);
  }
}

translationForm.addEventListener("input", () => {
  translationGeneration += 1;
  translationDirty = true;
  translationCheck.disabled = true;
  translationStatus.textContent = "有未保存的修改，请先保存再检测。";
});
translationForm.addEventListener("submit", async (event) => {
  event.preventDefault();
  if (translationBusy) return;
  translationGeneration += 1;
  const data = new FormData(translationForm);
  const body = { enabled: translationForm.elements.enabled.checked, base_url: String(data.get("base_url") || "").trim(), model: String(data.get("model") || "").trim() };
  const key = String(data.get("api_key") || "");
  if (key) body.api_key = key;
  translationError.textContent = "";
  translationBusy = true;
  translationFields.disabled = true;
  setBusy(translationSave, true, "保存中…");
  try {
    const saved = await api("/api/admin/translation/config", { method: "PUT", body });
    showTranslationSettings(saved);
    translationStatus.textContent = "配置已保存并生效。";
    void loadAudit({ reuseApplied: true });
  } catch (error) {
    translationError.textContent = errorMessage(error);
  } finally {
    translationBusy = false;
    translationFields.disabled = false;
    setBusy(translationSave, false);
    translationCheck.disabled = translationDirty || !translationSaved?.enabled;
  }
});
translationCheck.addEventListener("click", async () => {
  if (translationBusy || translationDirty || !translationSaved?.enabled) return;
  translationBusy = true;
  translationFields.disabled = true;
  setBusy(translationCheck, true, "检测中…");
  translationStatus.textContent = "正在调用已配置模型，最多等待 20 秒…";
  try {
    const result = await api("/api/admin/translation/check", { method: "POST", body: {} });
    translationStatus.textContent = `${result.status === "ok" ? "接口和模型可用。" : (translationCodes[result.code] || "检测失败，请稍后重试。")} · ${formatTime(result.checked_at)}`;
    void loadAudit({ reuseApplied: true });
  } catch (error) {
    translationStatus.textContent = errorMessage(error);
  } finally {
    translationBusy = false;
    translationFields.disabled = false;
    setBusy(translationCheck, false);
  }
});
document.querySelector("[data-refresh]")?.addEventListener("click", loadTranslationSettings);
loadTranslationSettings();
