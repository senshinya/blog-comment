class AdminAPIError extends Error {
  constructor(status, details) {
    const error = details && details.error ? details.error : {};
    super(error.message || "请求失败，请稍后重试");
    this.name = "AdminAPIError";
    this.status = status;
    this.code = error.code || "internal";
    this.requestID = error.request_id || "";
  }
}

async function api(path, options = {}) {
  const request = {
    method: options.method || "GET",
    credentials: "include",
    headers: { "Accept": "application/json", "Content-Type": "application/json" },
  };
  if (options.signal) request.signal = options.signal;
  if (options.body !== undefined) request.body = JSON.stringify(options.body);

  let response;
  try {
    response = await fetch(path, request);
  } catch (_) {
    throw new AdminAPIError(0, { error: { code: "unavailable", message: "无法连接服务，请检查网络后重试" } });
  }
  if (response.status === 204) return null;

  let details = null;
  try {
    details = await response.json();
  } catch (_) {
    details = null;
  }
  if (response.status === 401 || response.status === 403) {
    window.location.assign("/admin");
  }
  if (!response.ok) throw new AdminAPIError(response.status, details);
  return details;
}

window.AdminAPI = Object.freeze({ api, AdminAPIError });
