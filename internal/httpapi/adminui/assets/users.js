const { api } = window.AdminAPI;
const { element, clear, formatTime, avatar, emptyState, errorMessage, toast, setBusy, confirmAction } = window.AdminUI;

const form = document.querySelector("[data-user-filter]");
const list = document.querySelector("[data-user-list]");
const more = document.querySelector("[data-load-more]");
const count = document.querySelector("[data-result-count]");
let cursor = 0;
let loading = false;
let appliedFilters = null;
let pendingLoad = null;

function filterValues() {
  const data = new FormData(form);
  return { search: String(data.get("search") || "").trim(), state: String(data.get("state") || "") };
}

function validate(query) {
  const target = form.querySelector('[data-field-error="search"]');
  target.textContent = "";
  const length = Array.from(query.search).length;
  const exactEmail = /^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(query.search);
  const numericID = /^[1-9][0-9]*$/.test(query.search);
  if (length > 0 && length < 3 && !exactEmail && !numericID) {
    target.textContent = "短于 3 个字符时仅支持完整邮箱或 GitHub ID";
    form.elements.search.focus();
    return false;
  }
  return true;
}

function userRecord(item) {
  const article = element("article", "record user-record");
  article.dataset.id = String(item.id);
  const main = element("div", "user-main");
  const identity = element("div", "identity");
  const copy = element("div", "identity-copy");
  copy.append(element("strong", "", item.name || item.login), element("span", "", `@${item.login} · GitHub ${item.github_id}`));
  identity.append(avatar(item), copy);
  const email = element("span", "email-value", item.email || "未公开邮箱");
  main.append(identity, email);
  const facts = element("dl", "facts");
  const emailSources = { oauth: "GitHub 登录授权", public_profile: "GitHub 公开资料", commit: "提交记录" };
  const emailSource = item.email ? (emailSources[item.email_source] || "来源未知") : "不可用";
  const factValues = [
    ["评论", item.comment_count],
    ["最近活动", formatTime(item.last_comment_at)],
    ["邮箱来源", emailSource],
    ["回复通知", item.notify_replies ? "开启" : "关闭"],
  ];
  if (item.banned_at) factValues.push(["封禁原因", item.ban_reason || "未填写"]);
  for (const [label, value] of factValues) {
    const pair = element("div"); pair.append(element("dt", "", label), element("dd", "", value)); facts.append(pair);
  }
  const footer = element("div", "record-actions");
  if (item.banned_at) {
    footer.append(element("span", "badge badge-danger", `封禁于 ${formatTime(item.banned_at)}`));
    const unban = element("button", "button button-quiet", "解除封禁"); unban.type = "button"; unban.dataset.userAction = "unban"; unban.dataset.userId = String(item.id); unban.dataset.userLogin = item.login; footer.append(unban);
  } else {
    footer.append(element("span", "badge badge-ok", "正常"));
    const ban = element("button", "button button-danger", "封禁"); ban.type = "button"; ban.dataset.userAction = "ban"; ban.dataset.userId = String(item.id); ban.dataset.userLogin = item.login; footer.append(ban);
  }
  article.append(main, facts, footer);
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
  loading = true;
  list.setAttribute("aria-busy", "true");
  const control = append ? more : form.querySelector('button[type="submit"]');
  setBusy(control, true, append ? "加载中…" : "搜索中…");
  if (!append) { clear(list); list.append(element("div", "loading-row", "正在读取用户…")); }
  try {
    const page = await api("/api/admin/users/query", { method: "POST", body: query });
    if (!append) clear(list);
    for (const item of page.items || []) list.append(userRecord(item));
    if (!append && !(page.items || []).length) list.append(emptyState("没有匹配用户", "可输入 login、GitHub 数字 ID 或邮箱。"));
    cursor = page.next_before_id || 0;
    more.hidden = !cursor;
    count.textContent = append ? `已加载 ${list.querySelectorAll(".record").length} 位` : `${(page.items || []).length} 位`;
  } catch (error) {
    if (!append) { clear(list); list.append(emptyState("无法读取用户", errorMessage(error))); }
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
  const button = event.target.closest("[data-user-action]");
  if (!button) return;
  const banning = button.dataset.userAction === "ban";
  const dialog = document.querySelector("[data-confirm-dialog]");
  const reason = dialog.querySelector("[data-ban-reason]");
  const deleteComments = dialog.querySelector("[data-delete-comments]");
  reason.value = "";
  deleteComments.checked = false;
  for (const field of [reason, deleteComments]) {
    field.disabled = !banning;
    field.closest("label").hidden = !banning;
  }
  const confirmed = await confirmAction({
    title: banning ? `封禁 @${button.dataset.userLogin}？` : `解除 @${button.dataset.userLogin} 的封禁？`,
    description: banning ? "该用户将无法继续发表评论。可选择同时软删除其现有评论。" : "该用户将恢复发表评论权限；历史评论不会自动恢复。",
    confirmLabel: banning ? "确认封禁" : "解除封禁",
    danger: banning,
  });
  if (!confirmed) return;
  const id = button.dataset.userId;
  const body = banning ? { reason: reason.value, delete_comments: deleteComments.checked } : undefined;
  setBusy(button, true);
  try {
    await api(`/api/admin/users/${id}/ban`, { method: banning ? "POST" : "DELETE", body });
    toast(banning ? "用户已封禁" : "用户已解除封禁", "success");
    await load({ reuseApplied: true });
  } catch (error) { toast(errorMessage(error), "danger"); }
  finally { setBusy(button, false); }
});
document.querySelector("[data-refresh]")?.addEventListener("click", () => load());
load();
