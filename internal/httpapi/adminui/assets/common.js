"use strict";

document.addEventListener("error", (event) => {
  const avatar = event.target;
  if (!(avatar instanceof HTMLImageElement) || !avatar.matches("[data-avatar]")) return;

  const fallback = avatar.parentElement.querySelector("[data-avatar-fallback]");
  avatar.hidden = true;
  if (fallback) fallback.hidden = false;
}, true);

document.addEventListener("click", async (event) => {
  const button = event.target.closest("[data-logout]");
  if (!button || button.disabled) return;

  button.disabled = true;
  button.setAttribute("aria-busy", "true");
  try {
    const response = await fetch("/auth/logout", {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json" },
      body: "{}",
    });
    if (!response.ok) throw new Error("logout failed");
    window.location.assign("/admin");
  } catch (_) {
    button.disabled = false;
    button.removeAttribute("aria-busy");
    button.textContent = "重试退出";
  }
});
