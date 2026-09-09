const { api } = window.AdminAPI;
const { element, clear, formatTime, avatar, emptyState, errorMessage, toast, setBusy, confirmAction } = window.AdminUI;

const form = document.querySelector("[data-comment-filter]");
const list = document.querySelector("[data-comment-list]");
const more = document.querySelector("[data-load-more]");
const count = document.querySelector("[data-result-count]");
const editDialog = document.querySelector("[data-comment-edit-dialog]");
const editForm = document.querySelector("[data-comment-edit-form]");
const editBody = editForm.elements.body_md;
const editError = document.querySelector("[data-comment-edit-error]");
const editCancel = document.querySelector("[data-comment-edit-cancel]");
const editSave = editForm.querySelector('button[type="submit"]');
let editingCommentID = null;
let cursor = 0;
let loading = false;
let appliedFilters = null;
let pendingLoad = null;

function filterValues() {
  const data = new FormData(form);
  return {
    search: String(data.get("search") || "").trim(),
    state: String(data.get("state") || ""),
    page_key: String(data.get("page_key") || "").trim(),
    created_after: localISO(String(data.get("created_after") || "")),
    created_before: localISO(String(data.get("created_before") || "")),
  };
}

function localISO(value) {
  if (!value) return null;
  const parsed = new Date(value);
  return Number.isNaN(parsed.getTime()) ? "" : parsed.toISOString();
}

function validate(query) {
  const error = form.querySelector('[data-field-error="search"]');
  const afterError = form.querySelector('[data-field-error="created_after"]');
  const beforeError = form.querySelector('[data-field-error="created_before"]');
  error.textContent = "";
  afterError.textContent = "";
  beforeError.textContent = "";
  if (query.search && Array.from(query.search).length < 3) {
    error.textContent = "至少输入 3 个字符";
    form.elements.search.focus();
    return false;
  }
  if (form.elements.created_after.value && !query.created_after) {
    afterError.textContent = "请输入有效时间";
    form.elements.created_after.focus();
    return false;
  }
  if (form.elements.created_before.value && !query.created_before) {
    beforeError.textContent = "请输入有效时间";
    form.elements.created_before.focus();
    return false;
  }
  if (query.created_after && query.created_before && query.created_after > query.created_before) {
    beforeError.textContent = "结束时间不能早于开始时间";
    form.elements.created_before.focus();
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

function commentContent(item) {
  const content = element("div", "comment-content");
  const toolbar = element("div", "comment-language-bar");
  const languages = element("div", "comment-languages");
  languages.setAttribute("role", "group");
  languages.setAttribute("aria-label", `评论 #${item.id} 的显示语言`);
  const status = element("span", "translation-state");
  status.dataset.translationStatus = "";
  const machine = element("span", "badge badge-neutral", "机器翻译");
  machine.dataset.machineTranslation = "";
  machine.hidden = true;
  const body = element("div", "comment-body", item.body_md);
  body.dataset.commentBody = "";
  const versions = new Map((item.translations || []).map((version) => [version.language, version]));
  const buttons = new Map();
  const languageTags = { zh: "zh", en: "en", jp: "ja" };
  const statusLabels = { untranslated: "尚未翻译", pending: "翻译排队中", running: "翻译中", ready: "译文已就绪", failed: "翻译失败", deleted: "已删除，不生成译文" };

  function select(language) {
    const original = language === "original";
    const version = versions.get(language);
    if (!original && (!version?.available || typeof version.body_html !== "string")) return;
    body.classList.toggle("comment-body-rendered", !original);
    if (original) body.textContent = item.body_md;
    // Available versions contain HTML sanitized by the admin API.
    else body.innerHTML = version.body_html;
    const tag = languageTags[original ? item.source_language : language];
    if (tag) body.lang = tag;
    else body.removeAttribute("lang");
    machine.hidden = original || !version.is_machine_translated;
    for (const [key, button] of buttons) button.setAttribute("aria-pressed", String(key === language));
  }

  for (const [language, label] of [["original", "原文"], ["zh", "中文"], ["en", "English"], ["jp", "日本語"]]) {
    const button = element("button", "button button-quiet comment-language", label);
    button.type = "button";
    button.dataset.commentLanguage = language;
    const version = versions.get(language);
    button.disabled = language !== "original" && (!version?.available || typeof version.body_html !== "string");
    if (button.disabled) button.title = "此语言版本暂不可用";
    button.addEventListener("click", () => select(language));
    buttons.set(language, button);
    languages.append(button);
  }
  status.textContent = statusLabels[item.translation_status] || statusLabels.untranslated;
  select("original");
  toolbar.append(languages, status, machine);
  content.append(toolbar, body);
  return {
    content,
    reset() {
      select("original");
      versions.clear();
      for (const [language, button] of buttons) {
        if (language === "original") continue;
        button.disabled = true;
        button.title = "翻译排队中，请稍后使用页面顶部的刷新按钮";
      }
      status.textContent = statusLabels.pending;
    },
  };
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

  const translation = commentContent(item);
  const meta = element("div", "record-meta");
  meta.append(pageLink(item.page_key, item.page_title), element("span", "mono", `#${item.id}`), element("time", "mono", formatTime(item.created_at)));
  if (item.parent_id) meta.append(element("span", "", `回复 #${item.parent_id}`));
  if (item.edited_at) meta.append(element("time", "mono", `已编辑 ${formatTime(item.edited_at)}`));
  const actions = element("div", "record-actions");
  const edit = element("button", "button button-quiet", "编辑");
  edit.type = "button";
  edit.dataset.commentEdit = String(item.id);
  edit.addEventListener("click", () => openCommentEditor(item));
  const action = element("button", item.deleted_at ? "button button-quiet" : "button button-danger", item.deleted_at ? "恢复" : "删除");
  action.type = "button";
  action.dataset.commentAction = item.deleted_at ? "restore" : "delete";
  action.dataset.commentId = String(item.id);
  action.dataset.commentAuthor = item.author.login;
  const refreshTranslation = element("button", "button button-quiet", "刷新翻译");
  refreshTranslation.type = "button";
  refreshTranslation.dataset.translationRefresh = String(item.id);
  refreshTranslation.disabled = Boolean(item.deleted_at);
  if (item.deleted_at) refreshTranslation.title = "已删除评论不生成译文";
  refreshTranslation.addEventListener("click", async () => {
    if (refreshTranslation.disabled) return;
    setBusy(refreshTranslation, true, "正在提交…");
    try {
      await api(`/api/admin/comments/${item.id}/translation/refresh`, { method: "POST", body: {} });
      translation.reset();
      toast("翻译已重新排队，当前显示原文；稍后使用页面顶部的刷新按钮读取新译文。", "success");
    } catch (error) {
      toast(errorMessage(error), "danger");
    } finally {
      setBusy(refreshTranslation, false);
    }
  });
  actions.append(refreshTranslation, edit, action);
  if (item.parent) {
    const parent = element("aside", "parent-context");
    parent.setAttribute("aria-label", "父评论上下文");
    const login = item.parent.author.login;
    const parentName = item.parent.author.name || login;
    const parentHead = element("div", "record-meta");
    parentHead.append(
      element("strong", "", `回复 ${parentName}${login ? `（@${login}）` : ""}`),
      element("span", "mono", `#${item.parent.id}`),
      element("time", "mono", formatTime(item.parent.created_at)),
    );
    if (item.parent.deleted_at) parentHead.append(element("span", "badge badge-danger", "父评论已删除"));
    parent.append(parentHead, element("p", "comment-body", item.parent.body_md));
    article.append(head, parent, translation.content, meta, actions);
  } else {
    article.append(head, translation.content, meta, actions);
  }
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
    const next = pendingLoad;
    pendingLoad = null;
    if (next) void load(next);
  }
}

function openCommentEditor(item) {
  editingCommentID = item.id;
  editBody.value = item.body_md;
  editBody.removeAttribute("aria-invalid");
  editError.textContent = "";
  editDialog.querySelector("[data-comment-edit-description]").textContent =
    `评论 #${item.id} · ${item.author.name || item.author.login}${item.deleted_at ? " · 已删除，保存后仍保持删除状态" : ""}`;
  editDialog.showModal();
  editBody.focus();
}

editCancel.addEventListener("click", () => editDialog.close());
editDialog.addEventListener("cancel", (event) => { if (editSave.disabled) event.preventDefault(); });
editForm.addEventListener("submit", async (event) => {
  event.preventDefault();
  if (editSave.disabled) return;
  const body = editBody.value.trim();
  const length = Array.from(body).length;
  editError.textContent = "";
  editBody.removeAttribute("aria-invalid");
  if (length === 0 || length > 10000) {
    editError.textContent = length === 0 ? "评论内容不能为空" : "评论内容不能超过 10,000 字符";
    editBody.setAttribute("aria-invalid", "true");
    editBody.focus();
    return;
  }
  const id = editingCommentID;
  setBusy(editSave, true, "保存中…");
  editCancel.disabled = true;
  editBody.disabled = true;
  try {
    await api(`/api/admin/comments/${id}`, { method: "PATCH", body: { body_md: body } });
    editDialog.close();
    toast("评论已更新", "success");
    await load({ reuseApplied: true });
    (list.querySelector(`[data-comment-edit="${id}"]`) || form.querySelector('button[type="submit"]')).focus();
  } catch (error) {
    editError.textContent = errorMessage(error);
  } finally {
    setBusy(editSave, false);
    editCancel.disabled = false;
    editBody.disabled = false;
    if (editDialog.open) editBody.focus();
  }
});

form.addEventListener("submit", (event) => { event.preventDefault(); load(); });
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
    await load({ reuseApplied: true });
  } catch (error) {
    toast(errorMessage(error), "danger");
  } finally {
    setBusy(button, false);
  }
});
document.querySelector("[data-refresh]")?.addEventListener("click", () => load());
load();
