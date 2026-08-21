function showAvatarFallback(avatar) {
  const fallback = avatar.parentElement.querySelector("[data-avatar-fallback]");
  avatar.hidden = true;
  if (fallback) fallback.hidden = false;
}

document.querySelectorAll("[data-avatar]").forEach((avatar) => {
  avatar.addEventListener("error", () => showAvatarFallback(avatar), { once: true });
  if (avatar.complete && avatar.naturalWidth === 0) showAvatarFallback(avatar);
});

function element(tag, className, text) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text !== undefined && text !== null) node.textContent = String(text);
  return node;
}

function clear(node) {
  node.replaceChildren();
}

function formatTime(value) {
  if (!value) return "—";
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return "—";
  return new Intl.DateTimeFormat("zh-CN", {
    year: "numeric", month: "2-digit", day: "2-digit",
    hour: "2-digit", minute: "2-digit", second: "2-digit",
  }).format(date);
}

function formatDuration(seconds) {
  const safe = Math.max(0, Number(seconds) || 0);
  const days = Math.floor(safe / 86400);
  const hours = Math.floor((safe % 86400) / 3600);
  const minutes = Math.floor((safe % 3600) / 60);
  if (days) return `${days} 天 ${hours} 小时`;
  if (hours) return `${hours} 小时 ${minutes} 分`;
  return `${minutes} 分`;
}

function initials(value) {
  const text = String(value || "?").trim();
  return Array.from(text)[0]?.toUpperCase() || "?";
}

function safeAvatarURL(raw) {
  try {
    const candidate = new URL(String(raw));
    if (candidate.protocol !== "https:" || candidate.host !== "avatars.githubusercontent.com" || candidate.username || candidate.password) return "";
    return candidate.href;
  } catch (_) {
    return "";
  }
}

function avatar(user, size = 40) {
  const wrapper = element("span", "record-avatar");
  const fallback = element("span", "avatar-fallback", initials(user.login || user.name));
  fallback.dataset.avatarFallback = "";
  fallback.setAttribute("aria-hidden", "true");
  wrapper.append(fallback);
  const approvedURL = safeAvatarURL(user.avatar_url);
  if (!approvedURL) return wrapper;

  const image = document.createElement("img");
  image.dataset.avatar = "";
  image.src = approvedURL;
  image.alt = "";
  image.width = size;
  image.height = size;
  image.loading = "lazy";
  image.decoding = "async";
  image.referrerPolicy = "no-referrer";
  image.addEventListener("error", () => showAvatarFallback(image), { once: true });
  fallback.hidden = true;
  wrapper.prepend(image);
  if (image.complete && image.naturalWidth === 0) showAvatarFallback(image);
  return wrapper;
}

let toastTimer;
function toast(message, tone = "neutral") {
  const region = document.querySelector("[data-toast]");
  if (!region) return;
  window.clearTimeout(toastTimer);
  region.textContent = message;
  region.dataset.tone = tone;
  region.hidden = false;
  toastTimer = window.setTimeout(() => { region.hidden = true; }, 5000);
}

function errorMessage(error) {
  const request = error && error.requestID ? ` 请求 ID：${error.requestID}` : "";
  if (error && error.code === "validation") return error.message;
  if (error && error.code === "conflict") return `当前状态已变化，请刷新后重试。${request}`;
  if (error && (error.code === "unauthorized" || error.code === "forbidden")) return "当前会话已无管理权限，请重新登录。";
  return `暂时无法完成请求，请稍后重试。${request}`;
}

function emptyState(title, copy) {
  const wrapper = element("div", "empty-state");
  wrapper.append(element("strong", "", title), element("p", "", copy));
  return wrapper;
}

function setBusy(control, busy, busyText) {
  if (!control) return;
  if (busy) {
    control.dataset.idleLabel = control.textContent;
    control.textContent = busyText || "处理中…";
    control.disabled = true;
    control.setAttribute("aria-busy", "true");
  } else {
    control.textContent = control.dataset.idleLabel || control.textContent;
    control.disabled = false;
    control.removeAttribute("aria-busy");
  }
}

function confirmAction({ title, description, confirmLabel = "确认", danger = true }) {
  const dialog = document.querySelector("[data-confirm-dialog]");
  if (!dialog) return Promise.resolve(false);
  const active = document.activeElement;
  dialog.querySelector("[data-dialog-title]").textContent = title;
  dialog.querySelector("[data-dialog-description]").textContent = description;
  const confirmButton = dialog.querySelector("[data-dialog-confirm]");
  confirmButton.textContent = confirmLabel;
  confirmButton.className = danger ? "button button-danger" : "button button-primary";
  dialog.returnValue = "";
  dialog.showModal();
  confirmButton.focus();
  return new Promise((resolve) => {
    dialog.addEventListener("close", () => {
      if (active && active.focus) active.focus();
      resolve(dialog.returnValue === "confirm");
    }, { once: true });
  });
}

window.AdminUI = Object.freeze({
  element, clear, formatTime, formatDuration, avatar, toast, errorMessage,
  emptyState, setBusy, confirmAction,
});

document.addEventListener("click", async (event) => {
  const button = event.target.closest("[data-logout]");
  if (!button || button.disabled) return;

  button.disabled = true;
  button.setAttribute("aria-busy", "true");
  try {
    const response = await fetch("/auth/logout", {
      method: "POST",
      credentials: "include",
      headers: { "Content-Type": "application/json" },
      body: "{}",
    });
    if (!response.ok) throw new Error("logout failed");
    window.location.assign("/admin");
  } catch (_) {
    button.disabled = false;
    button.removeAttribute("aria-busy");
    button.textContent = "重试退出";
    toast("退出失败，请重试", "danger");
  }
});
