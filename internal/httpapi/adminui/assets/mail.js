const { api } = window.AdminAPI;
const { element, clear, formatTime, emptyState, errorMessage, toast, setBusy, confirmAction } = window.AdminUI;

const form = document.querySelector("[data-mail-filter]");
const list = document.querySelector("[data-mail-list]");
const more = document.querySelector("[data-load-more]");
const count = document.querySelector("[data-result-count]");
let cursor = 0;
let loading = false;
let appliedFilters = null;
let pendingLoad = null;

function iso(value) {
  if (!value) return null;
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? "" : date.toISOString();
}

function filterValues() {
  const data = new FormData(form);
  return {
    search: String(data.get("search") || "").trim(), status: String(data.get("status") || ""), kind: String(data.get("kind") || ""),
    created_after: iso(data.get("created_after")), created_before: iso(data.get("created_before")),
  };
}

function validate(query) {
  const searchError = form.querySelector('[data-field-error="search"]');
  const dateError = form.querySelector('[data-field-error="created_before"]');
  searchError.textContent = ""; dateError.textContent = "";
  const exactEmail = /^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(query.search);
  if (query.search && Array.from(query.search).length < 3 && !exactEmail) {
    searchError.textContent = "短于 3 个字符时仅支持完整邮箱";
    form.elements.search.focus(); return false;
  }
  if (form.elements.created_after.value && !query.created_after) {
    dateError.textContent = "请输入有效的开始时间";
    form.elements.created_after.focus(); return false;
  }
  if (form.elements.created_before.value && !query.created_before) {
    dateError.textContent = "请输入有效的结束时间";
    form.elements.created_before.focus(); return false;
  }
  if (query.created_after && query.created_before && query.created_after > query.created_before) {
    dateError.textContent = "结束时间不能早于开始时间";
    form.elements.created_before.focus(); return false;
  }
  return true;
}

const statusLabels = { pending: "待发送", sent: "已发送", dead: "失败", cancelled: "已取消" };
const kindLabels = { owner_new_comment: "新评论通知", reply: "回复通知" };

function mailRecord(item) {
  const article = element("article", "record mail-record");
  const head = element("header", "record-head");
  const title = element("div", "mail-title");
  title.append(element("strong", "email-value", item.to_email), element("span", "subject-value", item.subject));
  head.append(title, element("span", `badge badge-${item.status === "dead" ? "danger" : item.status === "sent" ? "ok" : "neutral"}`, statusLabels[item.status] || item.status));
  const facts = element("dl", "facts facts-mail");
  for (const [label, value] of [
    ["类型", kindLabels[item.kind] || item.kind], ["尝试", item.attempts], ["创建", formatTime(item.created_at)],
    [item.status === "sent" ? "发送" : "下次尝试", formatTime(item.sent_at || item.next_attempt_at)], ["错误分类", item.error_class || "—"],
  ]) { const pair = element("div"); pair.append(element("dt", "", label), element("dd", "", value)); facts.append(pair); }
  const actions = element("div", "record-actions");
  actions.append(element("span", "mono", `#${item.id}${item.comment_id ? ` · 评论 #${item.comment_id}` : ""}`));
  if (item.status === "pending" || item.status === "dead") {
    const button = element("button", item.status === "dead" ? "button button-primary" : "button button-danger", item.status === "dead" ? "重试" : "取消");
    button.type = "button"; button.dataset.mailAction = item.status === "dead" ? "retry" : "cancel"; button.dataset.mailId = String(item.id); button.dataset.mailEmail = item.to_email; actions.append(button);
  }
  article.append(head, facts, actions);
  return article;
}

async function load({ append = false, reuseApplied = false, preparedFilters = null } = {}) {
  const reuseFilters = (append || reuseApplied) && appliedFilters;
  const filters = preparedFilters || (reuseFilters ? appliedFilters : filterValues());
  if (!preparedFilters && !reuseFilters && !validate(filters)) return;
  if (loading) {
    if (!append) pendingLoad = { reuseApplied, preparedFilters: filters };
    return;
  }
  if (!append) { cursor = 0; more.hidden = true; count.textContent = ""; }
  if (!append && !reuseApplied) appliedFilters = Object.freeze({ ...filters });
  const query = { ...filters, before_id: cursor, limit: 50 };
  loading = true; list.setAttribute("aria-busy", "true");
  const control = append ? more : form.querySelector('button[type="submit"]'); setBusy(control, true, append ? "加载中…" : "搜索中…");
  if (!append) { clear(list); list.append(element("div", "loading-row", "正在读取邮件队列…")); }
  try {
    const page = await api("/api/admin/outbox/query", { method: "POST", body: query });
    if (!append) clear(list);
    for (const item of page.items || []) list.append(mailRecord(item));
    if (!append && !(page.items || []).length) list.append(emptyState("没有匹配邮件", "调整收件邮箱、状态或时间范围后再试。"));
    cursor = page.next_before_id || 0; more.hidden = !cursor;
    count.textContent = append ? `已加载 ${list.querySelectorAll(".record").length} 封` : `${(page.items || []).length} 封`;
  } catch (error) {
    if (!append) { clear(list); list.append(emptyState("无法读取邮件", errorMessage(error))); }
    toast(errorMessage(error), "danger");
  } finally {
    loading = false; list.removeAttribute("aria-busy"); setBusy(control, false);
    const next = pendingLoad;
    pendingLoad = null;
    if (next) void load(next);
  }
}

form.addEventListener("submit", (event) => { event.preventDefault(); load(); });
more.addEventListener("click", () => load({ append: true }));
list.addEventListener("click", async (event) => {
  const button = event.target.closest("[data-mail-action]"); if (!button) return;
  const retry = button.dataset.mailAction === "retry";
  const confirmed = await confirmAction({ title: retry ? "重试这封邮件？" : "取消这封待发邮件？", description: `${button.dataset.mailEmail} · 邮件 #${button.dataset.mailId}。${retry ? "它会回到待发送队列。" : "取消后不能从面板重发。"}`, confirmLabel: retry ? "确认重试" : "确认取消", danger: !retry });
  if (!confirmed) return;
  setBusy(button, true);
  try {
    await api(`/api/admin/outbox/${button.dataset.mailId}/${button.dataset.mailAction}`, { method: "POST" });
    toast(retry ? "邮件已回到待发送队列" : "邮件已取消", "success"); await load({ reuseApplied: true });
  } catch (error) { toast(errorMessage(error), "danger"); }
  finally { setBusy(button, false); }
});
document.querySelector("[data-refresh]")?.addEventListener("click", () => load());
load();
