const { api } = window.AdminAPI;
const { element, clear, formatTime, avatar, emptyState, errorMessage, toast, setBusy, confirmAction } = window.AdminUI;

const form = document.querySelector("[data-comment-filter]");
const list = document.querySelector("[data-comment-list]");
const more = document.querySelector("[data-load-more]");
const count = document.querySelector("[data-result-count]");
let cursor = 0;
let loading = false;

function values() {
  const data = new FormData(form);
  return { search: String(data.get("search") || "").trim(), state: String(data.get("state") || ""), page_key: String(data.get("page_key") || "").trim(), before_id: cursor, limit: 50 };
}

function validate(query) {
  const error = form.querySelector('[data-field-error="search"]');
  error.textContent = "";
  if (query.search && Array.from(query.search).length < 3) {
    error.textContent = "至少输入 3 个字符";
    form.elements.search.focus();
    return false;
  }
  return true;
}

function pageLink(pageKey, title) {
  const safe = String(pageKey || "");
  if (!safe.startsWith("/") || safe.startsWith("//")) return element("span", "record-page", title || safe || "未知页面");
  let destination;
  try {
    const allowed = new URL(document.body.dataset.siteOrigin);
    destination = new URL(safe, allowed);
    if (destination.origin !== allowed.origin) return element("span", "record-page", title || safe);
  } catch (_) {
    return element("span", "record-page", title || safe);
  }
  const link = element("a", "record-page", title || safe);
  link.setAttribute("href", destination.href);
  link.setAttribute("target", "_blank");
  link.setAttribute("rel", "noopener noreferrer");
  return link;
}

function commentRecord(item) {
  const article = element("article", "record comment-record");
  article.dataset.id = String(item.id);
  const head = element("header", "record-head");
  const identity = element("div", "identity");
  const name = element("div", "identity-copy");
  name.append(element("strong", "", item.author.name || item.author.login), element("span", "", `@${item.author.login} · GitHub ${item.author.github_id}`));
  identity.append(avatar(item.author), name);
  const status = element("span", `badge ${item.deleted_at ? "badge-danger" : "badge-ok"}`, item.deleted_at ? "已删除" : "正常");
  head.append(identity, status);

  const body = element("p", "comment-body", item.body_md);
  const meta = element("div", "record-meta");
  meta.append(pageLink(item.page_key, item.page_title), element("span", "mono", `#${item.id}`), element("time", "mono", formatTime(item.created_at)));
  if (item.parent_id) meta.append(element("span", "", `回复 #${item.parent_id}`));
  const actions = element("div", "record-actions");
  const action = element("button", item.deleted_at ? "button button-quiet" : "button button-danger", item.deleted_at ? "恢复" : "删除");
  action.type = "button";
  action.dataset.commentAction = item.deleted_at ? "restore" : "delete";
  action.dataset.commentId = String(item.id);
  action.dataset.commentAuthor = item.author.login;
  actions.append(action);
  article.append(head, body, meta, actions);
  return article;
}

async function load({ append = false } = {}) {
  if (loading) return;
  const query = values();
  if (!validate(query)) return;
  loading = true;
  list.setAttribute("aria-busy", "true");
  setBusy(append ? more : form.querySelector('button[type="submit"]'), true, append ? "加载中…" : "搜索中…");
  if (!append) {
    clear(list);
    list.append(element("div", "loading-row", "正在读取评论…"));
  }
  try {
    const page = await api("/api/admin/comments/query", { method: "POST", body: query });
    if (!append) clear(list);
    for (const item of page.items || []) list.append(commentRecord(item));
    if (!append && !(page.items || []).length) list.append(emptyState("没有匹配评论", "调整搜索词或状态后再试。"));
    cursor = page.next_before_id || 0;
    more.hidden = !cursor;
    count.textContent = append ? `已加载 ${list.querySelectorAll(".record").length} 条` : `${(page.items || []).length} 条`;
  } catch (error) {
    if (!append) {
      clear(list);
      list.append(emptyState("无法读取评论", errorMessage(error)));
    }
    toast(errorMessage(error), "danger");
  } finally {
    loading = false;
    list.removeAttribute("aria-busy");
    setBusy(append ? more : form.querySelector('button[type="submit"]'), false);
  }
}

form.addEventListener("submit", (event) => { event.preventDefault(); cursor = 0; load(); });
more.addEventListener("click", () => load({ append: true }));
list.addEventListener("click", async (event) => {
  const button = event.target.closest("[data-comment-action]");
  if (!button) return;
  const restoring = button.dataset.commentAction === "restore";
  const confirmed = await confirmAction({
    title: restoring ? "恢复这条评论？" : "软删除这条评论？",
    description: restoring ? `评论 #${button.dataset.commentId} 将重新公开；历史通知不会补发。` : `评论 #${button.dataset.commentId}（@${button.dataset.commentAuthor}）将从公开页面隐藏，待发通知会取消。`,
    confirmLabel: restoring ? "恢复评论" : "删除评论",
    danger: !restoring,
  });
  if (!confirmed) return;
  setBusy(button, true);
  const id = button.dataset.commentId;
  try {
    await api(`/api/admin/comments/${id}${restoring ? "/restore" : ""}`, { method: restoring ? "POST" : "DELETE" });
    toast(restoring ? "评论已恢复" : "评论已删除", "success");
    cursor = 0;
    await load();
  } catch (error) {
    toast(errorMessage(error), "danger");
  } finally {
    setBusy(button, false);
  }
});
document.querySelector("[data-refresh]")?.addEventListener("click", () => { cursor = 0; load(); });
load();
