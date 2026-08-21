const { api } = window.AdminAPI;
const { element, clear, formatTime, formatDuration, emptyState, errorMessage, toast } = window.AdminUI;

const metrics = document.querySelector("[data-overview-metrics]");
const service = document.querySelector("[data-overview-service]");
const latestJob = document.querySelector("[data-overview-latest-job]");
const attention = document.querySelector("[data-overview-attention]");
const auditList = document.querySelector("[data-overview-audit]");
let loadGeneration = 0;

function metric(label, value, note, tone = "neutral") {
  const item = element("article", "metric-item");
  item.dataset.tone = tone;
  item.append(element("span", "metric-label", label), element("strong", "metric-value", value), element("small", "metric-note", note));
  return item;
}

function renderMetrics(data) {
  clear(metrics);
  metrics.append(
    metric("评论", data.comments.total, `24 小时新增 ${data.comments.recent}`),
    metric("已删除", data.comments.deleted, "可在评论页恢复", data.comments.deleted ? "warning" : "neutral"),
    metric("用户", data.users.total, `24 小时活跃 ${data.users.recent_active}`),
    metric("已封禁", data.users.banned, "用户权限状态", data.users.banned ? "warning" : "neutral"),
    metric("待发邮件", data.mail.pending, data.mail.oldest_pending_at ? `最早 ${formatTime(data.mail.oldest_pending_at)}` : "队列为空", data.mail.pending ? "accent" : "neutral"),
    metric("失败邮件", data.mail.dead, "需要手动检查", data.mail.dead ? "danger" : "neutral"),
  );
}

function serviceItem(label, value, tone = "") {
  const item = element("div");
  item.append(element("dt", "", label), element("dd", tone ? `badge badge-${tone}` : "mono", value));
  return item;
}

function capability(system, key, configuredKey = key) {
  if (!system.configured[configuredKey]) return ["未配置", "danger"];
  const result = system.checks?.[key];
  if (!result) return ["已配置 · 未检查", "neutral"];
  return result.status === "ok" ? ["正常", "ok"] : ["检查失败", "danger"];
}

function renderService(data, system) {
  clear(service);
  const [database, databaseTone] = capability(system, "database");
  const [smtp, smtpTone] = capability(system, "smtp");
  const [github, githubTone] = capability(system, "github", "github_import");
  service.append(
    serviceItem("版本", data.version || "未标记"),
    serviceItem("启动", formatTime(data.started_at)),
    serviceItem("已运行", formatDuration(data.uptime_seconds)),
    serviceItem("数据库", database, databaseTone),
    serviceItem("SMTP", smtp, smtpTone),
    serviceItem("GitHub 导入", github, githubTone),
  );
  clear(latestJob);
  latestJob.append(element("span", "", "最近任务"));
  if (!data.latest_job) {
    latestJob.append(element("strong", "", "尚无维护任务"));
    return;
  }
  latestJob.append(
    element("strong", "", `#${data.latest_job.id} · ${data.latest_job.kind}`),
    element("span", `badge badge-${["failed", "interrupted"].includes(data.latest_job.status) ? "danger" : data.latest_job.status === "succeeded" ? "ok" : "neutral"}`, data.latest_job.status),
    element("time", "mono", formatTime(data.latest_job.updated_at)),
  );
}

function renderAttention(data, system) {
  clear(attention);
  attention.removeAttribute("aria-busy");
  const rows = [];
  if (data.mail.dead) rows.push(["邮件", `${data.mail.dead} 封邮件已进入失败状态`, "/admin/outbox"]);
  if (data.latest_job && ["queued", "running", "failed", "interrupted"].includes(data.latest_job.status)) {
    rows.push(["维护", `#${data.latest_job.id} · ${data.latest_job.kind} · ${data.latest_job.status}`, "/admin/jobs"]);
  }
  if (system) {
    for (const [key, label, configuredKey] of [["database", "数据库", "database"], ["smtp", "SMTP", "smtp"], ["github", "GitHub 导入", "github_import"]]) {
      if (!system.configured[configuredKey]) rows.push(["配置", `${label}尚未配置`, "/admin/system"]);
      else if (system.checks?.[key]?.status === "failed") rows.push(["检查", `${label}最近一次检查失败`, "/admin/system"]);
    }
  }
  if (!rows.length) {
    attention.append(emptyState("暂无待处理异常", "邮件、任务与关键配置目前没有需要立即介入的事项。"));
    return;
  }
  const list = element("ul", "attention-list");
  for (const [label, copy, href] of rows) {
    const link = element("a", "attention-link");
    link.setAttribute("href", href);
    link.append(element("span", "status-dot", label), element("strong", "", copy), element("span", "link-arrow", "查看"));
    const item = document.createElement("li");
    item.append(link);
    list.append(item);
  }
  attention.append(list);
}

function renderAudit(items) {
  clear(auditList);
  if (!items.length) {
    auditList.append(emptyState("还没有管理操作", "写操作完成后会在这里出现。"));
    return;
  }
  for (const item of items) {
    const row = element("li", "activity-item");
    const copy = element("div", "activity-copy");
    copy.append(element("strong", "", item.action), element("span", "", `${item.resource_type || "system"}${item.resource_id ? ` #${item.resource_id}` : ""}`));
    row.append(copy, element("time", "mono", formatTime(item.created_at)));
    auditList.append(row);
  }
}

async function load() {
  const generation = ++loadGeneration;
  try {
    const [data, system] = await Promise.all([
      api("/api/admin/overview"),
      api("/api/admin/system"),
    ]);
    if (generation !== loadGeneration) return;
    renderMetrics(data);
    renderService(data, system);
    renderAttention(data, system);
    renderAudit(data.recent_audit || []);
  } catch (error) {
    if (generation !== loadGeneration) return;
    clear(metrics);
    metrics.append(emptyState("无法读取概览", errorMessage(error)));
    clear(service);
    service.append(emptyState("服务摘要不可用", errorMessage(error)));
    clear(latestJob);
    latestJob.append(element("strong", "", "最近任务不可用"));
    clear(attention);
    attention.append(emptyState("状态暂不可用", errorMessage(error)));
    clear(auditList);
    auditList.append(emptyState("审计暂不可用", errorMessage(error)));
    toast(errorMessage(error), "danger");
  }
}

document.querySelector("[data-refresh]")?.addEventListener("click", load);
load();
