"use strict";

/*
 * OpenDesign account management UI for the fengwk-cliproxyapi-opendesign-provider
 * CPA plugin.
 *
 * Security invariants:
 * - The CPA management key is only ever sent in the Authorization header and is
 *   kept in memory or the current tab's sessionStorage; never in URLs or page text.
 * - OpenDesign api_key / control_key values are never requested or rendered; the
 *   management API returns only non-secret account fields.
 * - All endpoints are derived relative to the current location so an upstream
 *   proxy prefix works.
 * - The page never renders server-provided HTML: every value is assigned via
 *   textContent / setAttribute on a validated attribute.
 * - No inline scripts, inline styles, eval or frameworks; CSP-safe.
 */

var PLUGIN_ID = "fengwk-cliproxyapi-opendesign-provider";
var STORAGE_KEY = PLUGIN_ID + ".management-key";
var MAX_IMPORT_KEYS = 100;
var MAX_KEY_LENGTH = 4096;
var MAX_CELL_LENGTH = 200;
var CONTROL_CHARS_RE = /[\u0000-\u001f\u007f-\u009f]/g;
var WHITESPACE_RE = /\s/;
var MODES = ["chat", "responses", "messages"];
var MODE_LABELS = {
  chat: "Chat（OpenAI 兼容）",
  responses: "Responses（Codex）",
  messages: "Messages（Claude）"
};

/* ---------------------------------------------------------------- pure helpers */

function isPlainObject(value) {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function toCellText(value) {
  if (typeof value !== "string") {
    return "";
  }
  var cleaned = value.replace(CONTROL_CHARS_RE, "");
  if (cleaned.length > MAX_CELL_LENGTH) {
    cleaned = cleaned.slice(0, MAX_CELL_LENGTH);
  }
  return cleaned;
}

function toNonNegativeInt(value) {
  var n = typeof value === "number" ? value : Number(value);
  if (!Number.isFinite(n) || n < 0) {
    return 0;
  }
  return Math.floor(n);
}

// Derive management endpoints from the page location, keeping any proxy prefix.
function deriveEndpoints(locationLike) {
  var pathname = locationLike && typeof locationLike.pathname === "string" ? locationLike.pathname : "";
  var marker = "/v0/resource/plugins/" + PLUGIN_ID + "/";
  var index = pathname.indexOf(marker);
  var prefix = index >= 0 ? pathname.slice(0, index) : "";
  var base = prefix + "/v0/management/plugins/" + PLUGIN_ID;
  return {
    prefix: prefix,
    accountsUrl: base + "/accounts",
    keysUrl: base + "/keys",
    loginUrl: base + "/accounts/login",
    loginStatusUrl: base + "/accounts/login/status",
    loginCancelUrl: base + "/accounts/login/cancel",
    refreshModelsUrl: base + "/accounts/refresh-models",
    signoutUrl: base + "/accounts/signout",
    quotaUrl: base + "/accounts/quota",
    credentialsUrl: prefix + "/v0/management/auth-files",
    statusUrl: prefix + "/v0/management/auth-files/status"
  };
}

// Plaintext HTTP is only tolerated on loopback; everything else needs HTTPS.
function isSecureUiContext(locationLike) {
  var protocol = locationLike && typeof locationLike.protocol === "string" ? locationLike.protocol : "";
  var hostname = String((locationLike && locationLike.hostname) || "").toLowerCase();
  if (protocol === "https:") {
    return true;
  }
  if (protocol !== "http:") {
    return false;
  }
  return hostname === "localhost" || hostname === "127.0.0.1" || hostname === "[::1]" || hostname === "::1";
}

function isSafeHttpUrl(raw) {
  if (typeof raw !== "string") {
    return false;
  }
  var value = raw.trim();
  if (!value || value.length > 2048 || CONTROL_CHARS_RE.test(value) || WHITESPACE_RE.test(value)) {
    return false;
  }
  return /^https?:\/\//i.test(value);
}

// Parse the import textarea: one key per line, trimmed, deduplicated.
function parseKeysInput(raw) {
  var text = typeof raw === "string" ? raw : "";
  var lines = text.split(/\r\n|\r|\n/);
  var seen = new Set();
  var keys = [];
  var invalid = 0;
  var duplicates = 0;
  var empty = 0;
  for (var i = 0; i < lines.length; i++) {
    var value = lines[i].trim();
    if (!value) {
      empty++;
      continue;
    }
    if (CONTROL_CHARS_RE.test(value) || WHITESPACE_RE.test(value) || value.length > MAX_KEY_LENGTH) {
      invalid++;
      continue;
    }
    if (seen.has(value)) {
      duplicates++;
      continue;
    }
    seen.add(value);
    keys.push(value);
  }
  return { keys: keys, invalid: invalid, duplicates: duplicates, empty: empty };
}

function normalizeAccountsPayload(payload) {
  var out = [];
  if (!isPlainObject(payload) || !Array.isArray(payload.accounts)) {
    return out;
  }
  for (var i = 0; i < payload.accounts.length; i++) {
    var entry = payload.accounts[i];
    if (!isPlainObject(entry)) {
      continue;
    }
    var authIndex = typeof entry.auth_index === "string" ? entry.auth_index.trim() : "";
    var name = typeof entry.name === "string" ? entry.name.trim() : "";
    if (!authIndex || !name) {
      continue;
    }
    var mode = typeof entry.mode === "string" && MODES.indexOf(entry.mode) >= 0 ? entry.mode : "";
    out.push({
      auth_index: authIndex,
      name: toCellText(name),
      id: toCellText(entry.id),
      label: toCellText(entry.label),
      mode: mode,
      mode_valid: entry.mode_valid === true && mode !== "",
      provider: toCellText(entry.provider),
      disabled: entry.disabled === true,
      status: toCellText(entry.status),
      signed_in: entry.signed_in === true,
      email: toCellText(entry.email),
      user_name: toCellText(entry.user_name),
      workspace_id: toCellText(entry.workspace_id),
      workspace_name: toCellText(entry.workspace_name),
      model_count: toNonNegativeInt(entry.model_count),
      model_revision: toNonNegativeInt(entry.model_revision)
    });
  }
  return out;
}

function formatModeLabel(mode) {
  return MODE_LABELS[mode] || "";
}

function formatBucketLabel(window) {
  if (window === "5h") {
    return "5 小时";
  }
  if (window === "7d") {
    return "7 天";
  }
  return toCellText(window) || "窗口";
}

function formatPercent(fraction) {
  if (typeof fraction !== "number" || !Number.isFinite(fraction)) {
    return "—";
  }
  var clamped = Math.max(0, Math.min(1, fraction));
  return Math.round(clamped * 100) + "%";
}

function formatBalance(summary) {
  if (!Array.isArray(summary)) {
    return "";
  }
  for (var i = 0; i < summary.length; i++) {
    var metric = summary[i];
    if (!isPlainObject(metric)) {
      continue;
    }
    if (metric.key !== "balance" && metric.format !== "currency") {
      continue;
    }
    if (typeof metric.value !== "number" || !Number.isFinite(metric.value)) {
      continue;
    }
    var currency = toCellText(metric.currency) || toCellText(metric.unit);
    return currency ? metric.value + " " + currency : String(metric.value);
  }
  return "";
}

function pad2(value) {
  return value < 10 ? "0" + value : String(value);
}

function formatResetTime(raw) {
  var text = typeof raw === "string" ? raw.trim() : "";
  if (!text) {
    return "";
  }
  var parsed = new Date(text);
  if (Number.isNaN(parsed.getTime())) {
    return "";
  }
  return pad2(parsed.getMonth() + 1) + "-" + pad2(parsed.getDate()) + " " +
    pad2(parsed.getHours()) + ":" + pad2(parsed.getMinutes());
}

function formatDateTime(raw) {
  var text = typeof raw === "string" ? raw.trim() : "";
  if (!text) {
    return "";
  }
  var parsed = new Date(text);
  if (Number.isNaN(parsed.getTime())) {
    return "";
  }
  return parsed.getFullYear() + "-" + pad2(parsed.getMonth() + 1) + "-" + pad2(parsed.getDate()) + " " +
    pad2(parsed.getHours()) + ":" + pad2(parsed.getMinutes());
}

function normalizeQuotaPayload(payload) {
  var out = {
    ok: false,
    stale: false,
    errorCode: "",
    errorMessage: "",
    workspaceId: "",
    workspaceName: "",
    plan: "",
    balance: "",
    buckets: [],
    note: ""
  };
  if (!isPlainObject(payload)) {
    out.errorMessage = "配额暂时不可用。";
    return out;
  }
  out.ok = payload.ok === true;
  out.stale = payload.stale === true;
  out.errorCode = toCellText(payload.error_code);
  out.errorMessage = toCellText(payload.error_message);
  out.workspaceId = toCellText(payload.workspace_id);
  out.workspaceName = toCellText(payload.workspace_name);
  var quota = isPlainObject(payload.quota) ? payload.quota : {};
  if (isPlainObject(quota.subscription)) {
    out.plan = toCellText(quota.subscription.plan);
  }
  out.balance = formatBalance(quota.summary);
  if (Array.isArray(quota.groups)) {
    for (var g = 0; g < quota.groups.length; g++) {
      var group = quota.groups[g];
      if (!isPlainObject(group) || !Array.isArray(group.buckets)) {
        continue;
      }
      for (var b = 0; b < group.buckets.length; b++) {
        var bucket = group.buckets[b];
        if (!isPlainObject(bucket)) {
          continue;
        }
        var window = toCellText(bucket.window);
        if (window !== "5h" && window !== "7d") {
          continue;
        }
        if (typeof bucket.remainingFraction !== "number" || !Number.isFinite(bucket.remainingFraction)) {
          continue;
        }
        var fraction = Math.max(0, Math.min(1, bucket.remainingFraction));
        out.buckets.push({
          window: window,
          label: formatBucketLabel(window),
          fraction: fraction,
          percent: formatPercent(fraction),
          resetTime: formatResetTime(bucket.resetTime),
          description: toCellText(bucket.description)
        });
      }
    }
  }
  if (out.stale) {
    out.note = "配额暂时不可用，显示上次成功获取的结果。";
  }
  if (!out.ok && !out.errorMessage) {
    out.errorMessage = "配额暂时不可用。";
  }
  return out;
}

function normalizeLoginView(payload) {
  var source = isPlainObject(payload) ? payload : {};
  var state = typeof source.state === "string" ? source.state : "failed";
  if (["pending", "approved", "failed", "cancelled", "expired"].indexOf(state) < 0) {
    state = "failed";
  }
  var activationUrl = typeof source.activation_url === "string" && isSafeHttpUrl(source.activation_url)
    ? source.activation_url.trim()
    : "";
  var interval = toNonNegativeInt(source.interval_seconds);
  if (interval < 1) {
    interval = 1;
  }
  if (interval > 10) {
    interval = 10;
  }
  return {
    id: typeof source.id === "string" ? source.id.trim() : "",
    state: state,
    message: toCellText(source.message),
    email: toCellText(source.email),
    user_name: toCellText(source.user_name),
    activation_url: activationUrl,
    user_code: toCellText(source.user_code),
    expires_at: toCellText(source.expires_at),
    interval_seconds: interval
  };
}

function describeHttpFailure(status) {
  if (status === 400) {
    return "请求参数无效。";
  }
  if (status === 401 || status === 403) {
    return "CPA 管理密钥无效或已过期，请重新连接。";
  }
  if (status === 404) {
    return "目标不存在或插件未加载。";
  }
  if (status === 429) {
    return "操作过于频繁，请稍后再试。";
  }
  return "请求失败（HTTP " + toNonNegativeInt(status) + "）。";
}

/* ---------------------------------------------------------------- DOM app */

function initApp(win, doc) {
  var root = doc.getElementById("app");
  if (!root) {
    return null;
  }
  while (root.firstChild) {
    root.removeChild(root.firstChild);
  }

  var locationLike = win.location || {};
  var endpoints = deriveEndpoints(locationLike);
  var secure = isSecureUiContext(locationLike);
  var state = {
    key: "",
    connected: false,
    accounts: [],
    renderGeneration: 0,
    login: null,
    loginTimer: null
  };

  function el(tag, className, text) {
    var node = doc.createElement(tag);
    if (className) {
      node.className = className;
    }
    if (text !== undefined && text !== null) {
      node.textContent = String(text);
    }
    return node;
  }

  function clear(node) {
    while (node.firstChild) {
      node.removeChild(node.firstChild);
    }
  }

  function field(labelText, control) {
    var wrap = el("div", "field");
    var label = el("label", "", labelText);
    wrap.appendChild(label);
    wrap.appendChild(control);
    return wrap;
  }

  function makeSelect(id, value) {
    var select = el("select");
    select.id = id;
    for (var i = 0; i < MODES.length; i++) {
      var option = el("option", "", formatModeLabel(MODES[i]));
      option.value = MODES[i];
      if (MODES[i] === value) {
        option.selected = true;
      }
      select.appendChild(option);
    }
    select.value = MODES.indexOf(value) >= 0 ? value : MODES[0];
    return select;
  }

  /* ---- skeleton ---- */

  var header = el("header", "app-header");
  var brand = el("div", "brand");
  brand.appendChild(el("span", "brand-mark", "OD"));
  var brandCopy = el("div");
  brandCopy.appendChild(el("p", "brand-name", "OpenDesign"));
  var support = el("p", "brand-support");
  support.appendChild(el("code", "", PLUGIN_ID));
  brandCopy.appendChild(support);
  brand.appendChild(brandCopy);
  header.appendChild(brand);
  root.appendChild(header);

  var keyCard = el("section", "card");
  var keyBar = el("div", "key-bar");
  var keyInput = el("input");
  keyInput.id = "mgmt-key";
  keyInput.type = "password";
  keyInput.autocomplete = "off";
  keyInput.spellcheck = false;
  keyInput.placeholder = "输入 CPA 管理密钥";
  keyBar.appendChild(field("CPA 管理密钥", keyInput));
  var connectBtn = el("button", "btn btn-primary", "连接");
  connectBtn.id = "connect-btn";
  connectBtn.type = "button";
  keyBar.appendChild(connectBtn);
  var clearBtn = el("button", "btn", "清除");
  clearBtn.id = "clear-btn";
  clearBtn.type = "button";
  clearBtn.hidden = true;
  keyBar.appendChild(clearBtn);
  var keyStatus = el("span", "key-status", "未连接");
  keyStatus.id = "key-status";
  keyBar.appendChild(keyStatus);
  keyCard.appendChild(keyBar);
  keyCard.appendChild(el("p", "hint", "管理密钥只随请求头发送，并仅保存在当前标签页会话中；OpenDesign 密钥不会进入页面文本或浏览器存储。"));
  root.appendChild(keyCard);

  var statusLine = el("p", "status", "尚未连接 CPA 管理接口。");
  statusLine.id = "status";
  statusLine.setAttribute("role", "status");
  statusLine.setAttribute("aria-live", "polite");
  root.appendChild(statusLine);

  // Sign-in card
  var loginCard = el("section", "card");
  var loginHead = el("div", "card-head");
  loginHead.appendChild(el("h2", "card-title", "登录 OpenDesign 账号"));
  loginHead.appendChild(el("p", "card-description", "通过设备授权登录；激活地址与验证码由本页显示，确认后账号自动写入 CPA。"));
  loginCard.appendChild(loginHead);
  var loginRow = el("div", "row");
  var loginMode = makeSelect("login-mode", "chat");
  loginRow.appendChild(field("账号模式", loginMode));
  var loginStart = el("button", "btn btn-primary", "开始登录");
  loginStart.id = "login-start";
  loginStart.type = "button";
  loginRow.appendChild(loginStart);
  loginCard.appendChild(loginRow);

  var loginPanel = el("div", "login-panel");
  loginPanel.id = "login-panel";
  loginPanel.hidden = true;
  loginPanel.appendChild(el("p", "hint", "验证码"));
  var loginCode = el("p", "login-code", "");
  loginCode.id = "login-code";
  loginPanel.appendChild(loginCode);
  loginPanel.appendChild(el("p", "hint", "激活地址"));
  var loginLink = el("a", "login-link", "");
  loginLink.id = "login-link";
  loginLink.setAttribute("target", "_blank");
  loginLink.setAttribute("rel", "noopener noreferrer");
  loginPanel.appendChild(loginLink);
  var loginProgress = el("p", "login-progress", "");
  loginProgress.id = "login-progress";
  loginPanel.appendChild(loginProgress);
  var loginExpiry = el("p", "hint", "");
  loginExpiry.id = "login-expiry";
  loginPanel.appendChild(loginExpiry);
  var loginActions = el("div", "login-actions");
  var loginRefresh = el("button", "btn", "刷新状态");
  loginRefresh.id = "login-refresh";
  loginRefresh.type = "button";
  loginActions.appendChild(loginRefresh);
  var loginCancel = el("button", "btn btn-danger", "取消登录");
  loginCancel.id = "login-cancel";
  loginCancel.type = "button";
  loginActions.appendChild(loginCancel);
  loginPanel.appendChild(loginActions);
  loginCard.appendChild(loginPanel);
  root.appendChild(loginCard);

  // Import card
  var importCard = el("section", "card");
  var importHead = el("div", "card-head");
  importHead.appendChild(el("h2", "card-title", "导入 API key"));
  importHead.appendChild(el("p", "card-description", "每行一个 sk-amr- 开头的 API key；仅导入 API key 的账号没有配额信息。"));
  importCard.appendChild(importHead);
  var importGrid = el("div", "import-grid");
  var keysInput = el("textarea");
  keysInput.id = "keys-input";
  keysInput.placeholder = "每行一个 sk-amr-...";
  keysInput.spellcheck = false;
  keysInput.setAttribute("aria-label", "OpenDesign API key 列表");
  importGrid.appendChild(keysInput);
  var importOptions = el("div", "import-options");
  var keysLabel = el("input");
  keysLabel.id = "keys-label";
  keysLabel.type = "text";
  keysLabel.maxLength = 200;
  keysLabel.placeholder = "可选";
  importOptions.appendChild(field("备注（可选）", keysLabel));
  var keysMode = makeSelect("keys-mode", "chat");
  importOptions.appendChild(field("模式", keysMode));
  var importBtn = el("button", "btn btn-primary", "导入");
  importBtn.id = "import-btn";
  importBtn.type = "button";
  importOptions.appendChild(importBtn);
  importGrid.appendChild(importOptions);
  importCard.appendChild(importGrid);
  importCard.appendChild(el("p", "hint", "重复的 API key 会被拒绝；导入的 key 只保存在 CPA 的 auth 文件中。"));
  root.appendChild(importCard);

  // Accounts card
  var accountsCard = el("section", "card");
  var accountsHead = el("div", "card-head");
  accountsHead.appendChild(el("h2", "card-title", "账号"));
  var reloadBtn = el("button", "btn", "刷新账号");
  reloadBtn.id = "reload-btn";
  reloadBtn.type = "button";
  accountsHead.appendChild(reloadBtn);
  accountsCard.appendChild(accountsHead);
  var accountsNode = el("div", "accounts");
  accountsNode.id = "accounts";
  accountsCard.appendChild(accountsNode);
  root.appendChild(accountsCard);

  /* ---- helpers ---- */

  function setStatus(message, kind) {
    statusLine.textContent = toCellText(message) || "";
    statusLine.className = "status" + (kind ? " " + kind : "");
  }

  function setKeyStatus(text, connected) {
    keyStatus.textContent = text;
    keyStatus.className = "key-status" + (connected ? " connected" : "");
  }

  function updateKeyUI() {
    if (state.connected) {
      setKeyStatus("已连接（当前标签页会话）", true);
      clearBtn.hidden = false;
      keyInput.placeholder = "已连接；输入新密钥可重新连接";
    } else {
      setKeyStatus("未连接", false);
      clearBtn.hidden = true;
      keyInput.placeholder = "输入 CPA 管理密钥";
    }
  }

  function handleError(err, fallback) {
    var message = err && err.message ? err.message : fallback;
    setStatus(message || fallback || "操作失败。", "error");
  }

  function storedKey() {
    try {
      return win.sessionStorage && typeof win.sessionStorage.getItem === "function"
        ? win.sessionStorage.getItem(STORAGE_KEY) || ""
        : "";
    } catch (err) {
      return "";
    }
  }

  function storeKey(value) {
    try {
      if (!win.sessionStorage) {
        return;
      }
      if (value) {
        win.sessionStorage.setItem(STORAGE_KEY, value);
      } else {
        win.sessionStorage.removeItem(STORAGE_KEY);
      }
    } catch (err) {
      // Storage may be disabled; the key stays in memory only.
    }
  }

  function apiFetch(url, options) {
    var opts = options || {};
    var headers = { Accept: "application/json" };
    if (state.key) {
      headers.Authorization = "Bearer " + state.key;
    }
    var init = {
      method: opts.method || "GET",
      headers: headers,
      cache: "no-store",
      credentials: "same-origin"
    };
    if (opts.body !== undefined) {
      headers["Content-Type"] = "application/json";
      init.body = JSON.stringify(opts.body);
    }
    return Promise.resolve().then(function () {
      return win.fetch(url, init);
    }).catch(function () {
      var netErr = new Error("无法连接 CPA 管理接口，请确认地址与网络。");
      netErr.status = 0;
      throw netErr;
    }).then(function (response) {
      return response.text().then(function (text) {
        var payload = null;
        if (text) {
          try {
            payload = JSON.parse(text);
          } catch (err) {
            payload = null;
          }
        }
        if (response.status === 401 || response.status === 403) {
          state.connected = false;
          state.key = "";
          storeKey("");
          updateKeyUI();
          var authErr = new Error(describeHttpFailure(response.status));
          authErr.status = response.status;
          throw authErr;
        }
        if (!response.ok) {
          var message = payload && typeof payload.error === "string" && payload.error
            ? payload.error
            : describeHttpFailure(response.status);
          var httpErr = new Error(message);
          httpErr.status = response.status;
          throw httpErr;
        }
        return payload === null ? {} : payload;
      });
    });
  }

  /* ---- quota rendering ---- */

  function renderQuotaInto(container, quota) {
    clear(container);
    var line = el("div", "quota-line");
    if (quota.plan) {
      line.appendChild(el("span", "quota-plan", quota.plan));
    }
    if (quota.balance !== "") {
      line.appendChild(el("span", "", "余额 " + quota.balance));
    }
    if (quota.workspaceName) {
      line.appendChild(el("span", "quota-muted", "工作区 " + quota.workspaceName));
    }
    if (line.firstChild) {
      container.appendChild(line);
    }
    if (quota.buckets.length > 0) {
      var buckets = el("div", "quota-buckets");
      for (var i = 0; i < quota.buckets.length; i++) {
        var bucket = quota.buckets[i];
        var row = el("div", "bucket");
        row.appendChild(el("span", "bucket-window", bucket.label));
        var progress = el("progress");
        progress.max = 1;
        progress.value = bucket.fraction;
        progress.setAttribute("aria-label", bucket.label + "剩余 " + bucket.percent);
        row.appendChild(progress);
        row.appendChild(el("span", "bucket-percent", bucket.percent));
        row.appendChild(el("span", "bucket-reset", bucket.resetTime ? "重置 " + bucket.resetTime : "重置时间未知"));
        if (bucket.description) {
          row.setAttribute("title", bucket.description);
        }
        buckets.appendChild(row);
      }
      container.appendChild(buckets);
    } else if (quota.ok) {
      container.appendChild(el("p", "quota-muted", "暂无配额窗口信息。"));
    }
    if (quota.errorMessage && !quota.ok) {
      container.appendChild(el("p", "quota-error", quota.errorMessage));
    }
    if (quota.note) {
      container.appendChild(el("p", "quota-note", quota.note));
    }
  }

  function renderQuotaMessage(container, message, className) {
    clear(container);
    container.appendChild(el("p", className || "quota-muted", message));
  }

  function fetchQuota(account, force, container, generation) {
    return apiFetch(endpoints.quotaUrl, {
      method: "POST",
      body: { auth_index: account.auth_index, force: force === true }
    }).then(function (payload) {
      if (generation !== state.renderGeneration) {
        return;
      }
      renderQuotaInto(container, normalizeQuotaPayload(payload));
    }).catch(function (err) {
      if (generation !== state.renderGeneration) {
        return;
      }
      renderQuotaMessage(container, err && err.message ? err.message : "配额暂时不可用。", "quota-error");
    });
  }

  /* ---- account actions ---- */

  function patchMode(account, select, mode) {
    apiFetch(endpoints.accountsUrl, {
      method: "PATCH",
      body: { auth_index: account.auth_index, mode: mode }
    }).then(function () {
      return loadAccounts().then(function () {
        setStatus("已切换模式，立即生效。", "ok");
      });
    }).catch(function (err) {
      select.value = account.mode || MODES[0];
      handleError(err, "切换模式失败。");
    });
  }

  function toggleDisabled(account) {
    apiFetch(endpoints.statusUrl, {
      method: "PATCH",
      body: { name: account.name, auth_index: account.auth_index, disabled: !account.disabled }
    }).then(function () {
      var message = account.disabled ? "已启用账号。" : "已停用账号。";
      return loadAccounts().then(function () {
        setStatus(message, "ok");
      });
    }).catch(function (err) {
      handleError(err, "更新账号状态失败。");
    });
  }

  function refreshModels(account) {
    setStatus("正在刷新模型列表…", "info");
    apiFetch(endpoints.refreshModelsUrl, {
      method: "POST",
      body: { auth_index: account.auth_index }
    }).then(function (payload) {
      var count = toNonNegativeInt(payload && payload.count);
      var changed = payload && payload.changed === true;
      var message = "模型列表已刷新：" + count + " 个" + (changed ? "（有变化）" : "（无变化）");
      return loadAccounts().then(function () {
        setStatus(message, "ok");
      });
    }).catch(function (err) {
      handleError(err, "刷新模型列表失败。");
    });
  }

  function signOut(account) {
    apiFetch(endpoints.signoutUrl, {
      method: "POST",
      body: { auth_index: account.auth_index }
    }).then(function (payload) {
      var message = payload && payload.revoked === true
        ? "已退出登录并撤销 OpenDesign 凭据。"
        : (toCellText(payload && payload.message) || "账号未登录，无需撤销。");
      return loadAccounts().then(function () {
        setStatus(message, "ok");
      });
    }).catch(function (err) {
      handleError(err, "退出登录失败。");
    });
  }

  function deleteAccount(account) {
    var prompt = '确定删除账号文件 "' + account.name + '" 吗？此操作不可撤销。';
    if (typeof win.confirm === "function" && !win.confirm(prompt)) {
      return;
    }
    apiFetch(endpoints.credentialsUrl + "?name=" + encodeURIComponent(account.name), {
      method: "DELETE"
    }).then(function () {
      return loadAccounts().then(function () {
        setStatus("已删除账号文件。", "ok");
      });
    }).catch(function (err) {
      handleError(err, "删除账号失败。");
    });
  }

  function renderAccounts() {
    state.renderGeneration++;
    var generation = state.renderGeneration;
    clear(accountsNode);
    if (state.accounts.length === 0) {
      accountsNode.appendChild(el("p", "empty", "还没有 OpenDesign 账号。先登录或导入 API key。"));
      return;
    }
    for (var i = 0; i < state.accounts.length; i++) {
      (function (account) {
        var card = el("article", "account");
        card.setAttribute("data-auth-index", account.auth_index);

        var head = el("div", "account-head");
        var titleWrap = el("div");
        titleWrap.appendChild(el("h3", "account-title", account.label || account.name));
        var metaParts = [account.name];
        if (account.email) {
          metaParts.push(account.email);
        } else if (account.user_name) {
          metaParts.push(account.user_name);
        }
        if (account.workspace_name) {
          metaParts.push("工作区 " + account.workspace_name);
        }
        titleWrap.appendChild(el("p", "account-meta", metaParts.join(" · ")));
        head.appendChild(titleWrap);

        var badges = el("div", "badges");
        if (account.signed_in) {
          badges.appendChild(el("span", "badge ok", "已登录"));
        } else {
          badges.appendChild(el("span", "badge", "仅 API key"));
        }
        if (account.disabled) {
          badges.appendChild(el("span", "badge warn", "已停用"));
        }
        if (!account.mode_valid) {
          badges.appendChild(el("span", "badge warn", "模式无效"));
        }
        if (account.provider) {
          badges.appendChild(el("span", "badge", account.provider));
        }
        badges.appendChild(el("span", "badge", "模型 " + account.model_count));
        head.appendChild(badges);
        card.appendChild(head);

        var controls = el("div", "account-controls");
        var modeSelect = el("select");
        modeSelect.setAttribute("aria-label", "账号模式");
        if (!account.mode_valid) {
          var unknown = el("option", "", "未知模式（请选择）");
          unknown.value = "";
          unknown.selected = true;
          modeSelect.appendChild(unknown);
        }
        for (var m = 0; m < MODES.length; m++) {
          var option = el("option", "", formatModeLabel(MODES[m]));
          option.value = MODES[m];
          if (account.mode_valid && MODES[m] === account.mode) {
            option.selected = true;
          }
          modeSelect.appendChild(option);
        }
        modeSelect.value = account.mode_valid ? account.mode : "";
        modeSelect.addEventListener("change", function () {
          if (MODES.indexOf(modeSelect.value) >= 0) {
            patchMode(account, modeSelect, modeSelect.value);
          }
        });
        controls.appendChild(modeSelect);

        var toggleBtn = el("button", "btn", account.disabled ? "启用" : "停用");
        toggleBtn.type = "button";
        toggleBtn.addEventListener("click", function () { toggleDisabled(account); });
        controls.appendChild(toggleBtn);

        var refreshBtn = el("button", "btn", "刷新模型");
        refreshBtn.type = "button";
        refreshBtn.addEventListener("click", function () { refreshModels(account); });
        controls.appendChild(refreshBtn);

        var quotaBtn = el("button", "btn", "刷新配额");
        quotaBtn.type = "button";
        quotaBtn.addEventListener("click", function () {
          if (account.signed_in) {
            fetchQuota(account, true, quotaBox, generation);
          }
        });
        quotaBtn.hidden = !account.signed_in;
        controls.appendChild(quotaBtn);

        var signoutBtn = el("button", "btn", "退出登录");
        signoutBtn.type = "button";
        signoutBtn.hidden = !account.signed_in;
        signoutBtn.addEventListener("click", function () { signOut(account); });
        controls.appendChild(signoutBtn);

        var deleteBtn = el("button", "btn btn-danger", "删除");
        deleteBtn.type = "button";
        deleteBtn.addEventListener("click", function () { deleteAccount(account); });
        controls.appendChild(deleteBtn);
        card.appendChild(controls);

        var quotaBox = el("div", "quota");
        card.appendChild(quotaBox);
        accountsNode.appendChild(card);

        if (account.signed_in) {
          renderQuotaMessage(quotaBox, "正在读取配额…");
          fetchQuota(account, false, quotaBox, generation);
        } else {
          renderQuotaMessage(quotaBox, "仅导入 API key，没有配额信息。");
        }
      })(state.accounts[i]);
    }
  }

  function loadAccounts() {
    return apiFetch(endpoints.accountsUrl, { method: "GET" }).then(function (payload) {
      state.accounts = normalizeAccountsPayload(payload);
      state.connected = true;
      updateKeyUI();
      renderAccounts();
      setStatus("已加载 " + state.accounts.length + " 个账号。", "ok");
      return payload;
    });
  }

  /* ---- sign-in flow ---- */

  function stopLoginTimer() {
    if (state.loginTimer) {
      win.clearTimeout(state.loginTimer);
      state.loginTimer = null;
    }
  }

  function renderLogin() {
    var view = state.login;
    if (!view) {
      loginPanel.hidden = true;
      loginStart.disabled = !secure;
      return;
    }
    loginPanel.hidden = false;
    loginCode.textContent = view.user_code || "—";
    if (view.activation_url) {
      loginLink.setAttribute("href", view.activation_url);
      loginLink.textContent = view.activation_url;
    } else {
      loginLink.removeAttribute("href");
      loginLink.textContent = "（未提供激活地址）";
    }
    var progress = "";
    if (view.state === "pending") {
      progress = "等待在浏览器中打开激活地址并确认…";
    } else if (view.state === "approved") {
      progress = "登录成功。";
    } else if (view.state === "cancelled") {
      progress = view.message || "登录已取消。";
    } else if (view.state === "expired") {
      progress = view.message || "登录已过期，请重新开始。";
    } else {
      progress = view.message || "登录失败，请重新开始。";
    }
    loginProgress.textContent = progress;
    var expiry = formatDateTime(view.expires_at);
    loginExpiry.textContent = expiry && view.state === "pending" ? "有效期至 " + expiry : "";
    var pending = view.state === "pending";
    loginRefresh.hidden = !pending;
    loginCancel.hidden = !pending;
    loginStart.disabled = !secure || pending;
  }

  function scheduleLoginPoll() {
    stopLoginTimer();
    if (!state.login || state.login.state !== "pending") {
      return;
    }
    var delay = Math.max(1, state.login.interval_seconds) * 1000;
    state.loginTimer = win.setTimeout(function () {
      state.loginTimer = null;
      pollLogin();
    }, delay);
  }

  function pollLogin() {
    if (!state.login || state.login.state !== "pending") {
      return Promise.resolve();
    }
    var id = state.login.id;
    return apiFetch(endpoints.loginStatusUrl + "?id=" + encodeURIComponent(id), {
      method: "GET"
    }).then(function (payload) {
      if (!state.login || state.login.id !== id) {
        return;
      }
      var view = normalizeLoginView(payload);
      if (view.state === "approved") {
        state.login = null;
        stopLoginTimer();
        renderLogin();
        return loadAccounts().then(function () {
          setStatus("登录成功，账号已写入 CPA。", "ok");
        });
      }
      state.login = view;
      renderLogin();
      if (view.state === "pending") {
        scheduleLoginPoll();
      } else if (view.state === "failed") {
        setStatus(view.message || "登录失败，请重新开始。", "error");
      } else {
        setStatus(view.message || "登录未完成。", "info");
      }
    }).catch(function (err) {
      handleError(err, "查询登录状态失败。");
      if ((!err || err.status !== 401) && state.login && state.login.state === "pending") {
        scheduleLoginPoll();
      }
    });
  }

  function startLogin() {
    stopLoginTimer();
    loginStart.disabled = true;
    setStatus("正在生成登录验证码…", "info");
    apiFetch(endpoints.loginUrl, {
      method: "POST",
      body: { mode: loginMode.value }
    }).then(function (payload) {
      state.login = normalizeLoginView(payload);
      renderLogin();
      if (state.login.state === "pending") {
        setStatus("已生成登录验证码，请在浏览器中打开激活地址完成确认。", "info");
        scheduleLoginPoll();
      } else {
        setStatus(state.login.message || "无法开始登录。", "error");
      }
    }).catch(function (err) {
      state.login = null;
      renderLogin();
      handleError(err, "无法开始 OpenDesign 登录。");
    });
  }

  function cancelLogin() {
    if (!state.login) {
      return;
    }
    var id = state.login.id;
    stopLoginTimer();
    apiFetch(endpoints.loginCancelUrl, {
      method: "POST",
      body: { id: id }
    }).then(function (payload) {
      if (!state.login || state.login.id !== id) {
        return;
      }
      state.login = normalizeLoginView(payload);
      renderLogin();
      setStatus("已取消登录。", "info");
    }).catch(function (err) {
      handleError(err, "取消登录失败。");
      scheduleLoginPoll();
    });
  }

  /* ---- import ---- */

  function importKeys() {
    var parsed = parseKeysInput(keysInput.value);
    if (parsed.keys.length === 0 && parsed.invalid === 0) {
      setStatus("请先粘贴至少一个 API key。", "error");
      return;
    }
    if (parsed.keys.length > MAX_IMPORT_KEYS) {
      setStatus("一次最多导入 " + MAX_IMPORT_KEYS + " 个 API key。", "error");
      return;
    }
    var body = { keys: parsed.keys, mode: keysMode.value };
    var label = String(keysLabel.value || "").trim();
    if (label) {
      body.label = label;
    }
    setStatus("正在导入 API key…", "info");
    apiFetch(endpoints.keysUrl, {
      method: "POST",
      body: body
    }).then(function (payload) {
      var imported = toNonNegativeInt(payload && payload.imported);
      var duplicates = toNonNegativeInt(payload && payload.duplicates) + parsed.duplicates;
      var invalid = toNonNegativeInt(payload && payload.invalid) + parsed.invalid;
      var failed = toNonNegativeInt(payload && payload.failed);
      var message = "导入 " + imported + " 个，重复 " + duplicates + " 个，无效 " + invalid + " 个";
      if (failed > 0) {
        message += "，失败 " + failed + " 个";
      }
      keysInput.value = "";
      return loadAccounts().then(function () {
        setStatus(message + "。", "ok");
      });
    }).catch(function (err) {
      handleError(err, "导入 API key 失败。");
    });
  }

  /* ---- wiring ---- */

  function connect() {
    if (!secure) {
      return;
    }
    var key = String(keyInput.value || "").trim();
    if (!key) {
      setStatus("请输入 CPA 管理密钥。", "error");
      return;
    }
    state.key = key;
    state.connected = false;
    updateKeyUI();
    loadAccounts().then(function () {
      storeKey(key);
      keyInput.value = "";
      updateKeyUI();
      setStatus("已连接，共 " + state.accounts.length + " 个账号。", "ok");
    }).catch(function (err) {
      state.key = "";
      state.connected = false;
      updateKeyUI();
      handleError(err, "无法连接 CPA 管理接口，请确认管理密钥与地址。");
    });
  }

  function clearKey() {
    stopLoginTimer();
    state.key = "";
    state.connected = false;
    state.accounts = [];
    state.login = null;
    state.renderGeneration++;
    storeKey("");
    clear(accountsNode);
    renderLogin();
    updateKeyUI();
    setStatus("已清除当前标签页的登录。", "info");
  }

  function setDisabledControls(disabled) {
    keyInput.disabled = disabled;
    connectBtn.disabled = disabled;
    loginStart.disabled = disabled;
    loginMode.disabled = disabled;
    importBtn.disabled = disabled;
    keysInput.disabled = disabled;
    keysLabel.disabled = disabled;
    keysMode.disabled = disabled;
    reloadBtn.disabled = disabled;
    if (disabled) {
      loginStart.disabled = true;
    }
  }

  connectBtn.addEventListener("click", connect);
  clearBtn.addEventListener("click", clearKey);
  keyInput.addEventListener("keydown", function (event) {
    if (event && event.key === "Enter") {
      if (typeof event.preventDefault === "function") {
        event.preventDefault();
      }
      connect();
    }
  });
  loginStart.addEventListener("click", startLogin);
  loginCancel.addEventListener("click", cancelLogin);
  loginRefresh.addEventListener("click", function () { pollLogin(); });
  importBtn.addEventListener("click", importKeys);
  reloadBtn.addEventListener("click", function () {
    loadAccounts().catch(function (err) {
      handleError(err, "刷新账号失败。");
    });
  });

  updateKeyUI();
  renderLogin();

  if (!secure) {
    setDisabledControls(true);
    setStatus("当前页面既非 HTTPS，也不是本机地址，出于安全考虑已禁用操作。", "error");
    return { state: state, endpoints: endpoints };
  }

  var saved = storedKey();
  if (saved) {
    state.key = saved;
    setStatus("正在验证当前标签页的管理会话…", "info");
    loadAccounts().catch(function (err) {
      state.key = "";
      state.connected = false;
      updateKeyUI();
      if (!err || err.status !== 401) {
        handleError(err, "无法验证已保存的管理会话，请重新连接。");
      }
    });
  }
  return { state: state, endpoints: endpoints };
}

/* ---------------------------------------------------------------- exports */

var api = {
  PLUGIN_ID: PLUGIN_ID,
  STORAGE_KEY: STORAGE_KEY,
  MODES: MODES,
  deriveEndpoints: deriveEndpoints,
  isSecureUiContext: isSecureUiContext,
  isSafeHttpUrl: isSafeHttpUrl,
  parseKeysInput: parseKeysInput,
  normalizeAccountsPayload: normalizeAccountsPayload,
  normalizeQuotaPayload: normalizeQuotaPayload,
  normalizeLoginView: normalizeLoginView,
  formatModeLabel: formatModeLabel,
  formatBucketLabel: formatBucketLabel,
  formatPercent: formatPercent,
  formatBalance: formatBalance,
  formatResetTime: formatResetTime,
  describeHttpFailure: describeHttpFailure,
  initApp: initApp
};

if (typeof module !== "undefined" && module.exports) {
  module.exports = api;
}

if (typeof window !== "undefined" && typeof document !== "undefined") {
  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", function () {
      initApp(window, document);
    });
  } else {
    initApp(window, document);
  }
}
