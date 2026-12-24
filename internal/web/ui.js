"use strict";

/*
 * OpenDesign account management UI for the cliproxyapi-opendesign-provider
 * CPA plugin.
 *
 * Security invariants:
 * - The CPA management key is only ever sent in the Authorization header.
 * - The verified CPA management key may be remembered only in this plugin's
 *   prefix-scoped namespace, or kept in the current tab session when the user
 *   does not opt in to remembering it; storage failures fall back to memory.
 * - OpenDesign API keys, control keys and device secrets are never requested
 *   or rendered; the management API returns only non-secret account fields.
 * - All endpoints are derived relative to the current location so an upstream
 *   proxy prefix works.
 * - The page never renders server-provided HTML: every value is assigned via
 *   textContent / setAttribute on a validated attribute.
 */

var PLUGIN_ID = "cliproxyapi-opendesign-provider";
var LEGACY_STORAGE_KEY = PLUGIN_ID + ".management-key";
var MAX_IMPORT_KEYS = 100;
var MAX_KEY_LENGTH = 4096;
var MAX_CELL_LENGTH = 200;
var MAX_LABEL_LENGTH = 200;
var MODES = ["chat", "responses", "messages"];
var MODE_LABELS = {
  chat: "Chat（OpenAI 兼容）",
  responses: "Responses（Codex）",
  messages: "Messages（Claude）"
};

var CONTROL_CHARS_RE = /[\u0000-\u001f\u007f-\u009f]/;
var CONTROL_CHARS_RE_GLOBAL = /[\u0000-\u001f\u007f-\u009f]/g;
var WHITESPACE_RE = /\s/;

/* ---------------------------------------------------------------- pure helpers */

function isPlainObject(value) {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function toCellText(value) {
  if (typeof value !== "string") {
    return "";
  }
  var cleaned = value.replace(CONTROL_CHARS_RE_GLOBAL, "");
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

function storageNamespace(endpoints) {
  return PLUGIN_ID + ".management-key:" + endpoints.accountsUrl;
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

function formatImportSummary(payload, parsed) {
  var source = isPlainObject(payload) ? payload : {};
  var imported = toNonNegativeInt(source.imported);
  var duplicates = toNonNegativeInt(source.duplicates) + (parsed ? toNonNegativeInt(parsed.duplicates) : 0);
  var invalid = toNonNegativeInt(source.invalid) + (parsed ? toNonNegativeInt(parsed.invalid) : 0);
  var failed = toNonNegativeInt(source.failed);
  var message = "导入 " + imported + " 个，重复 " + duplicates + " 个，无效 " + invalid + " 个";
  if (failed > 0) {
    message += "，失败 " + failed + " 个";
  }
  var level = failed > 0 ? (imported > 0 ? "warn" : "error") : "ok";
  return {
    imported: imported,
    duplicates: duplicates,
    invalid: invalid,
    failed: failed,
    message: message,
    level: level
  };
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

function formatClock(date) {
  var value = date instanceof Date ? date : new Date();
  return pad2(value.getHours()) + ":" + pad2(value.getMinutes()) + ":" + pad2(value.getSeconds());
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
  if (interval > 30) {
    interval = 30;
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
  var code = toNonNegativeInt(status);
  if (code === 0) {
    return "无法连接 CPA 管理接口，请确认地址与网络。";
  }
  if (code === 400) {
    return "请求参数无效（400）。";
  }
  if (code === 401) {
    return "CPA 管理密钥无效或已过期，请重新登录（401）。";
  }
  if (code === 403) {
    return "管理访问被拒绝（403），请检查 CPA 远程管理权限或网络/IP 限制。";
  }
  if (code === 404) {
    return "目标不存在或插件未加载（404）。";
  }
  if (code === 409) {
    return "账号状态已变更（409），请刷新后重试。";
  }
  if (code === 429) {
    return "操作过于频繁（429），请稍后再试。";
  }
  if (code >= 500) {
    return "CPA 服务端错误（" + code + "），请稍后重试。";
  }
  return "请求失败（HTTP " + code + "）。";
}

// Compose the management request. The key is only ever placed in the Authorization header.
function buildManagementRequest(key, options) {
  var opts = isPlainObject(options) ? options : {};
  var headers = { Accept: "application/json" };
  if (typeof key === "string" && key.length > 0) {
    headers.Authorization = "Bearer " + key;
  }
  var init = {
    method: typeof opts.method === "string" ? opts.method : "GET",
    credentials: "omit",
    cache: "no-store",
    mode: "same-origin",
    redirect: "error",
    headers: headers
  };
  if (typeof opts.body === "string") {
    init.body = opts.body;
    headers["Content-Type"] = "application/json";
  }
  return init;
}

/* ------------------------------------------------------------------- theming */

// Only these non-secret design tokens may ever be copied from the host page.
var THEME_TOKENS = [
  "--bg-secondary", "--bg-primary", "--bg-tertiary", "--bg-hover",
  "--text-primary", "--text-secondary", "--text-tertiary",
  "--muted-bg", "--muted-foreground", "--accent-bg",
  "--border-color", "--border-primary", "--border-hover",
  "--primary-color", "--primary-hover", "--primary-active", "--primary-contrast",
  "--success-color", "--warning-color", "--error-color", "--danger-color",
  "--radius-md", "--radius-lg", "--shadow", "--shadow-lg", "--header-height"
];

function resolveAppliedTheme(parentTheme, systemPrefersDark) {
  if (parentTheme === "dark" || parentTheme === "white" || parentTheme === "light") {
    return parentTheme;
  }
  return systemPrefersDark ? "dark" : "white";
}

function readParentTheme(parentWindow, currentWindow) {
  try {
    var self = currentWindow || (typeof window !== "undefined" ? window : null);
    if (!parentWindow || (self && parentWindow === self)) {
      return null;
    }
    var parentDocument = parentWindow.document;
    if (!parentDocument || !parentDocument.documentElement) {
      return null;
    }
    var theme = parentDocument.documentElement.getAttribute("data-theme");
    if (theme === "dark" || theme === "white") {
      return theme;
    }
    return "light";
  } catch (err) {
    return null;
  }
}

function collectThemeTokens(readToken) {
  var tokens = {};
  if (typeof readToken !== "function") {
    return tokens;
  }
  for (var i = 0; i < THEME_TOKENS.length; i++) {
    var name = THEME_TOKENS[i];
    var value = readToken(name);
    if (typeof value === "string") {
      value = value.trim();
      if (value) {
        tokens[name] = value;
      }
    }
  }
  return tokens;
}

function applyThemeToRoot(root, applied, parentWindow, currentWindow) {
  root.setAttribute("data-theme", applied);
  if (!parentWindow) {
    return;
  }
  var self = currentWindow || (typeof window !== "undefined" ? window : null);
  if (!self || typeof self.getComputedStyle !== "function") {
    return;
  }
  var tokens = {};
  try {
    var hostRoot = parentWindow.document.documentElement;
    var hostStyle = self.getComputedStyle(hostRoot);
    tokens = collectThemeTokens(function (name) {
      return hostStyle.getPropertyValue(name);
    });
  } catch (err) {
    tokens = {};
  }
  for (var i = 0; i < THEME_TOKENS.length; i++) {
    var name = THEME_TOKENS[i];
    if (root.style && typeof root.style.removeProperty === "function") {
      root.style.removeProperty(name);
    }
    if (root.style && typeof root.style.setProperty === "function" && Object.prototype.hasOwnProperty.call(tokens, name)) {
      root.style.setProperty(name, tokens[name]);
    }
  }
}

function prefersDarkScheme(win) {
  try {
    var target = win || (typeof window !== "undefined" ? window : null);
    return !!(target && target.matchMedia && target.matchMedia("(prefers-color-scheme: dark)").matches);
  } catch (err) {
    return false;
  }
}

function initTheme(win, doc) {
  win = win || (typeof window !== "undefined" ? window : null);
  doc = doc || (typeof document !== "undefined" ? document : null);
  if (!win || !doc || !doc.documentElement) {
    return;
  }
  var root = doc.documentElement;
  var hostWindow = win.parent && win.parent !== win ? win.parent : null;
  var hostTheme = readParentTheme(hostWindow, win);
  var choice = "auto";
  if (hostWindow) {
    root.setAttribute("data-embedded", "true");
  }

  var themeSelect = doc.getElementById("theme-select");
  var loginTheme = doc.getElementById("login-theme");

  function normalizeChoice(value) {
    return ["auto", "light", "white", "dark"].indexOf(value) >= 0 ? value : "auto";
  }

  function reapply() {
    var observed = readParentTheme(hostWindow, win);
    var applied = observed === null && choice !== "auto"
      ? choice
      : resolveAppliedTheme(observed, prefersDarkScheme(win));
    applyThemeToRoot(root, applied, observed === null ? null : hostWindow, win);
  }

  function syncControl(select) {
    if (!select || !select.dispatchEvent) {
      return;
    }
    try {
      var event;
      if (win && typeof win.Event === "function") {
        event = new win.Event("cpa-select-sync");
      } else if (doc && typeof doc.createEvent === "function") {
        event = doc.createEvent("Event");
        event.initEvent("cpa-select-sync", false, false);
      }
      if (event) {
        select.dispatchEvent(event);
      }
    } catch (err) {
      // Visual trigger sync is best-effort.
    }
  }

  function onThemeChange(elem) {
    if (!elem) {
      return;
    }
    choice = normalizeChoice(elem.value);
    [themeSelect, loginTheme].forEach(function (select) {
      if (select && select !== elem) {
        select.value = choice;
        syncControl(select);
      }
    });
    reapply();
  }

  if (themeSelect) themeSelect.addEventListener("change", function () { onThemeChange(themeSelect); });
  if (loginTheme) loginTheme.addEventListener("change", function () { onThemeChange(loginTheme); });

  reapply();

  if (hostTheme !== null) {
    var Observer = win.MutationObserver || (typeof MutationObserver !== "undefined" ? MutationObserver : null);
    if (Observer && typeof Observer === "function") {
      try {
        var observer = new Observer(reapply);
        observer.observe(hostWindow.document.documentElement, {
          attributes: true,
          attributeFilter: ["data-theme"]
        });
      } catch (err) {
        // Cross-origin: keep static tokens
      }
    }
  } else {
    try {
      var media = win.matchMedia && win.matchMedia("(prefers-color-scheme: dark)");
      if (media && typeof media.addEventListener === "function") {
        media.addEventListener("change", reapply);
      }
    } catch (err) {
      // No live system sync
    }
  }
}

/* ----------------------------------------------- dependency-free CPA select */

var SELECT_MARGIN = 8;
var SELECT_OFFSET = 6;
var SELECT_MAX_HEIGHT = 240;

function selectClassList(node) {
  var value = typeof node.className === "string" ? node.className : "";
  var parts = value ? value.split(/\s+/).filter(Boolean) : [];
  return {
    contains: function (name) {
      return parts.indexOf(name) >= 0;
    },
    add: function (name) {
      if (parts.indexOf(name) < 0) {
        parts.push(name);
        node.className = parts.join(" ");
      }
    },
    remove: function (name) {
      var index = parts.indexOf(name);
      if (index >= 0) {
        parts.splice(index, 1);
        node.className = parts.join(" ");
      }
    }
  };
}

function selectEnabledOptions(select) {
  var enabled = [];
  var options = select.options || [];
  for (var i = 0; i < options.length; i++) {
    var group = options[i].parentNode;
    if (!options[i].disabled && !(group && group.tagName === "OPTGROUP" && group.disabled)) {
      enabled.push(options[i]);
    }
  }
  return enabled;
}

function createSelectController(win, doc) {
  var entries = [];
  var serial = 0;
  var active = null;
  var menu = null;
  var highlighted = -1;
  var outsideBound = false;
  var viewportBound = false;

  function clamp(value, min, max) {
    return Math.min(Math.max(value, min), max);
  }

  function viewportSize() {
    var width = 0;
    var height = 0;
    if (win) {
      width = win.innerWidth || 0;
      height = win.innerHeight || 0;
    }
    if ((!width || !height) && doc.documentElement) {
      width = width || doc.documentElement.clientWidth || 0;
      height = height || doc.documentElement.clientHeight || 0;
    }
    var top = 0;
    var left = 0;
    var right = width;
    var bottom = height;
    try {
      if (win.frameElement && win.parent && win.parent !== win) {
        var rect = win.frameElement.getBoundingClientRect();
        top = Math.max(0, -rect.top);
        left = Math.max(0, -rect.left);
        right = Math.min(width, win.parent.innerWidth - rect.left);
        bottom = Math.min(height, win.parent.innerHeight - rect.top);
      }
    } catch (_) { /* Cross-origin hosts use the plugin viewport. */ }
    return { top: top, left: left, right: right, bottom: bottom, height: height };
  }

  function entryFor(select) {
    for (var i = 0; i < entries.length; i++) {
      if (entries[i].select === select) {
        return entries[i];
      }
    }
    return null;
  }

  function closeMenu(restoreFocus) {
    if (outsideBound) {
      doc.removeEventListener("mousedown", onOutsidePointer, true);
      outsideBound = false;
    }
    if (viewportBound) {
      win.removeEventListener("resize", onViewportChange);
      win.removeEventListener("scroll", onViewportChange, true);
      try {
        if (win.parent && win.parent !== win) {
          win.parent.removeEventListener("resize", onViewportChange);
          win.parent.removeEventListener("scroll", onViewportChange, true);
          win.parent.removeEventListener("mousedown", onOutsidePointer, true);
        }
      } catch (_) { /* Cross-origin parent events are unavailable. */ }
      viewportBound = false;
    }
    if (menu && menu.parentNode) {
      menu.parentNode.removeChild(menu);
    }
    menu = null;
    highlighted = -1;
    var current = active;
    active = null;
    if (current) {
      syncEntry(current);
      if (restoreFocus && current.trigger && typeof current.trigger.focus === "function") {
        current.trigger.focus();
      }
    }
  }

  function positionMenu() {
    if (!active || !menu || typeof active.trigger.getBoundingClientRect !== "function") {
      return;
    }
    var rect = active.trigger.getBoundingClientRect();
    var viewport = viewportSize();
    var width = Math.min(rect.width, Math.max(0, viewport.right - viewport.left - SELECT_MARGIN * 2));
    var left = clamp(rect.left, viewport.left + SELECT_MARGIN,
      Math.max(viewport.left + SELECT_MARGIN, viewport.right - width - SELECT_MARGIN));
    var below = viewport.bottom - rect.bottom - SELECT_MARGIN - SELECT_OFFSET;
    var above = rect.top - viewport.top - SELECT_MARGIN - SELECT_OFFSET;
    var downward = below >= SELECT_MAX_HEIGHT || below >= above;
    var maxHeight = Math.max(0, Math.min(SELECT_MAX_HEIGHT, downward ? below : above));
    if (menu.style) {
      menu.style.left = left + "px";
      menu.style.width = width + "px";
      menu.style.maxHeight = maxHeight + "px";
      menu.style.top = downward ? rect.bottom + SELECT_OFFSET + "px" : "auto";
      menu.style.bottom = downward ? "auto" : viewport.height - rect.top + SELECT_OFFSET + "px";
    }
  }

  function paintHighlight() {
    if (!menu) {
      return;
    }
    var options = menu.querySelectorAll("[role='option']");
    for (var i = 0; i < options.length; i++) {
      var classes = selectClassList(options[i]);
      if (i === highlighted) {
        classes.add("is-highlighted");
      } else {
        classes.remove("is-highlighted");
      }
      if (i === highlighted) {
        active.trigger.setAttribute("aria-activedescendant", options[i].id);
      }
    }
    if (highlighted < 0) {
      active.trigger.removeAttribute("aria-activedescendant");
    } else if (options[highlighted]) {
      var current = options[highlighted];
      if (current.offsetTop < menu.scrollTop) menu.scrollTop = current.offsetTop;
      else if (current.offsetTop + current.offsetHeight > menu.scrollTop + menu.clientHeight) {
        menu.scrollTop = current.offsetTop + current.offsetHeight - menu.clientHeight;
      }
    }
  }

  function moveHighlight(step) {
    var options = selectEnabledOptions(active.select);
    if (!options.length) {
      return;
    }
    if (highlighted < 0) {
      highlighted = step > 0 ? 0 : options.length - 1;
    } else {
      highlighted = (highlighted + step + options.length) % options.length;
    }
    paintHighlight();
  }

  function commitIndex(index) {
    if (!active || active.select.disabled) return;
    var options = selectEnabledOptions(active.select);
    var option = options[index];
    if (!option) {
      return;
    }
    var select = active.select;
    var previous = select.value;
    select.value = option.value;
    closeMenu(true);
    if (select.value !== previous && typeof select.dispatchEvent === "function") {
      var change;
      if (typeof win.Event === "function") {
        change = new win.Event("change", { bubbles: true });
      } else {
        change = doc.createEvent("Event");
        change.initEvent("change", true, true);
      }
      select.dispatchEvent(change);
    }
  }

  function openMenu(entry) {
    if (!entry || entry.select.disabled) {
      return;
    }
    if (active) {
      closeMenu(false);
    }
    active = entry;
    highlighted = -1;
    var enabled = selectEnabledOptions(entry.select);
    for (var i = 0; i < enabled.length; i++) {
      if (enabled[i].value === entry.select.value) {
        highlighted = i;
        break;
      }
    }
    if (highlighted < 0 && enabled.length) {
      highlighted = 0;
    }
    menu = doc.createElement("div");
    menu.className = "cpa-select-menu";
    if (menu.style && typeof menu.style === "object") {
      menu.style.position = "fixed";
    }
    menu.id = entry.listId;
    menu.setAttribute("role", "listbox");
    var labelledBy = entry.trigger.getAttribute("aria-labelledby");
    if (labelledBy) menu.setAttribute("aria-labelledby", labelledBy);
    var label = entry.select.getAttribute("aria-label");
    if (label) menu.setAttribute("aria-label", label);
    for (var n = 0; n < enabled.length; n++) {
      (function (index) {
        var option = doc.createElement("button");
        option.type = "button";
        option.tabIndex = -1;
        option.className = "cpa-select-option";
        option.id = entry.listId + "-option-" + index;
        option.setAttribute("role", "option");
        option.setAttribute("aria-selected", enabled[index].value === entry.select.value ? "true" : "false");
        option.textContent = enabled[index].textContent || enabled[index].label || enabled[index].value || "";
        option.setAttribute("data-index", String(index));
        option.addEventListener("mousedown", function (event) {
          if (event.preventDefault) {
            event.preventDefault();
          }
        });
        option.addEventListener("mouseenter", function (event) {
          var target = event.currentTarget || event.target;
          highlighted = Number(target.getAttribute("data-index"));
          paintHighlight();
        });
        option.addEventListener("click", function (event) {
          var target = event.currentTarget || event.target;
          commitIndex(Number(target.getAttribute("data-index")));
        });
        menu.appendChild(option);
      })(n);
    }
    doc.body.appendChild(menu);
    positionMenu();
    syncEntry(entry);
    paintHighlight();
    bindShared();
  }

  function onTriggerKey(event) {
    var trigger = event.currentTarget;
    var entry = entryFor(trigger && trigger.cpaSelectSource);
    if (!entry || entry.select.disabled) {
      return;
    }
    var key = event.key;
    if (key === "ArrowDown" || key === "ArrowUp") {
      event.preventDefault();
      if (active !== entry) {
        openMenu(entry);
        return;
      }
      moveHighlight(key === "ArrowDown" ? 1 : -1);
    } else if (key === "Home" || key === "End") {
      if (active !== entry) {
        return;
      }
      event.preventDefault();
      var count = selectEnabledOptions(entry.select).length;
      highlighted = key === "Home" ? 0 : Math.max(0, count - 1);
      paintHighlight();
    } else if (key === "Enter" || key === " ") {
      event.preventDefault();
      if (active !== entry) {
        openMenu(entry);
      } else if (highlighted >= 0) {
        commitIndex(highlighted);
      }
    } else if (key === "Escape") {
      if (active === entry) {
        event.preventDefault();
        closeMenu(true);
      }
    } else if (key === "Tab" && active === entry) {
      closeMenu(false);
    }
  }

  function onOutsidePointer(event) {
    if (!active) {
      return;
    }
    var target = event.target;
    if (active.wrap && active.wrap.contains && active.wrap.contains(target)) {
      return;
    }
    if (menu && menu.contains && menu.contains(target)) {
      return;
    }
    closeMenu(false);
  }

  function onViewportChange() {
    if (active) {
      positionMenu();
    }
  }

  function bindShared() {
    if (!outsideBound) {
      doc.addEventListener("mousedown", onOutsidePointer, true);
      outsideBound = true;
    }
    if (!viewportBound && win) {
      win.addEventListener("resize", onViewportChange);
      win.addEventListener("scroll", onViewportChange, true);
      try {
        if (win.parent && win.parent !== win) {
          win.parent.addEventListener("resize", onViewportChange);
          win.parent.addEventListener("scroll", onViewportChange, true);
          win.parent.addEventListener("mousedown", onOutsidePointer, true);
        }
      } catch (_) { /* Cross-origin parent events are unavailable. */ }
      viewportBound = true;
    }
  }

  function syncEntry(entry) {
    if (!entry.trigger || !entry.text) {
      return;
    }
    var selected = null;
    var options = entry.select.options || [];
    for (var i = 0; i < options.length; i++) {
      if (options[i].value === entry.select.value) {
        selected = options[i];
        break;
      }
    }
    var text = selected ? selected.textContent || selected.label || selected.value || "" : "";
    entry.text.textContent = text;
    var classes = selectClassList(entry.text);
    if (selected) {
      classes.remove("cpa-select-placeholder");
    } else {
      classes.add("cpa-select-placeholder");
    }
    entry.trigger.disabled = !!entry.select.disabled;
    entry.trigger.title = text;
    var described = entry.select.getAttribute("aria-describedby");
    if (described) {
      entry.trigger.setAttribute("aria-describedby", described);
    } else {
      entry.trigger.removeAttribute("aria-describedby");
    }
    var invalid = entry.select.getAttribute("aria-invalid");
    if (invalid) {
      entry.trigger.setAttribute("aria-invalid", invalid);
    } else {
      entry.trigger.removeAttribute("aria-invalid");
    }
    var expanded = active === entry;
    entry.trigger.setAttribute("aria-expanded", expanded ? "true" : "false");
    if (expanded) {
      entry.trigger.setAttribute("aria-controls", entry.listId);
    } else {
      entry.trigger.removeAttribute("aria-controls");
      entry.trigger.removeAttribute("aria-activedescendant");
    }
  }

  function enhance(select) {
    if (!select || select.cpaSelectEntry) {
      return select.cpaSelectEntry || null;
    }
    var parent = select.parentNode;
    if (!parent) {
      return null;
    }
    if (!select.id) select.id = "cpa-select-" + (++serial);
    var compact = selectClassList(select).contains("select-mode");
    var wrap = doc.createElement("span");
    wrap.className = compact ? "cpa-select cpa-select-sm" : "cpa-select cpa-select-full";
    var trigger = doc.createElement("button");
    trigger.type = "button";
    trigger.id = select.id + "-trigger";
    trigger.className = "btn cpa-select-trigger";
    trigger.setAttribute("role", "combobox");
    trigger.setAttribute("aria-haspopup", "listbox");
    trigger.setAttribute("aria-expanded", "false");
    var fieldLabel = select.id && doc.querySelector ? doc.querySelector("label[for='" + select.id + "']") : null;
    if (fieldLabel) {
      if (!fieldLabel.id) {
        fieldLabel.id = select.id + "-label";
      }
      trigger.setAttribute("aria-labelledby", fieldLabel.id);
    }
    var ownLabel = select.getAttribute("aria-label");
    if (ownLabel) {
      trigger.setAttribute("aria-label", ownLabel);
    }
    var labelledBy = select.getAttribute("aria-labelledby");
    if (labelledBy) trigger.setAttribute("aria-labelledby", labelledBy);
    var text = doc.createElement("span");
    text.className = "cpa-select-text";
    var chevron = doc.createElement("span");
    chevron.className = "cpa-select-chevron";
    chevron.setAttribute("aria-hidden", "true");
    trigger.appendChild(text);
    trigger.appendChild(chevron);
    var entry = {
      select: select,
      wrap: wrap,
      trigger: trigger,
      text: text,
      listId: select.id + "-listbox"
    };
    trigger.cpaSelectSource = select;
    select.cpaSelectEntry = entry;
    selectClassList(select).add("cpa-select-native");
    select.setAttribute("aria-hidden", "true");
    select.tabIndex = -1;
    trigger.addEventListener("click", function () {
      if (select.disabled) {
        return;
      }
      if (active === entry) {
        closeMenu(false);
      } else {
        openMenu(entry);
      }
    });
    trigger.addEventListener("keydown", onTriggerKey);
    select.addEventListener("change", function () {
      syncEntry(entry);
    });
    select.addEventListener("cpa-select-sync", function () {
      syncEntry(entry);
    });
    select.addEventListener("focus", function () { trigger.focus(); });
    parent.insertBefore(wrap, select);
    wrap.appendChild(trigger);
    wrap.appendChild(select);
    syncEntry(entry);
    entries.push(entry);
    return entry;
  }

  function refresh() {
    closeMenu(false);
    var live = [];
    for (var i = 0; i < entries.length; i++) {
      var entry = entries[i];
      if (!entry.select || entry.select.isConnected === false) {
        if (active === entry) {
          closeMenu(false);
        }
        if (entry.wrap && entry.wrap.parentNode) {
          entry.wrap.parentNode.removeChild(entry.wrap);
        }
        if (entry.select) {
          entry.select.cpaSelectEntry = null;
          if (entry.select.parentNode === entry.wrap) entry.wrap.removeChild(entry.select);
          selectClassList(entry.select).remove("cpa-select-native");
          entry.select.removeAttribute("aria-hidden");
        }
        continue;
      }
      live.push(entry);
      syncEntry(entry);
    }
    entries = live;
    var selects = doc.querySelectorAll("select");
    for (var s = 0; s < selects.length; s++) {
      if (!selects[s].cpaSelectEntry && selects[s].isConnected !== false) {
        enhance(selects[s]);
      }
    }
    if (active && entries.indexOf(active) < 0) {
      closeMenu(false);
    }
  }

  return { refresh: refresh };
}

/* -------------------------------------------------------------- credentials */

// Only this plugin's verified management login may enter browser storage.
function managementCredentials(win, namespace) {
  function store(name) {
    try { return win[name]; } catch (_) { return null; }
  }
  function removeKey(name, key) {
    try {
      var target = store(name);
      if (target) target.removeItem(key);
    } catch (_) { /* unavailable */ }
  }
  function removeNamespace() {
    removeKey("localStorage", namespace);
    removeKey("sessionStorage", namespace);
  }
  function removeLegacy() {
    removeKey("localStorage", LEGACY_STORAGE_KEY);
    removeKey("sessionStorage", LEGACY_STORAGE_KEY);
  }
  return {
    read: function () {
      for (var i = 0; i < 2; i++) {
        try {
          var target = store(i === 0 ? "localStorage" : "sessionStorage");
          var value = target && target.getItem(namespace);
          if (typeof value === "string" && value) {
            return { key: value, persistent: i === 0, legacy: false };
          }
        } catch (_) { /* try the session store */ }
      }
      // Old builds stored this plugin's session key under a legacy sessionStorage key.
      try {
        var session = store("sessionStorage");
        var legacy = session && session.getItem(LEGACY_STORAGE_KEY);
        if (typeof legacy === "string" && legacy) {
          return { key: legacy, persistent: false, legacy: true };
        }
      } catch (_) { /* unavailable */ }
      return null;
    },
    clear: function () {
      removeNamespace();
      removeLegacy();
    },
    save: function (key, remember) {
      removeNamespace();
      removeLegacy();
      if (remember) {
        try {
          var local = store("localStorage");
          if (!local) throw new Error();
          local.setItem(namespace, key);
          return { mode: "已记住管理登录", warning: "" };
        } catch (_) { /* fall back to session only */ }
      }
      try {
        var session = store("sessionStorage");
        if (!session) throw new Error();
        session.setItem(namespace, key);
        return {
          mode: "仅当前标签页会话",
          warning: remember ? "本地存储不可用，无法记住登录；仅在当前会话有效。" : ""
        };
      } catch (_) {
        return { mode: "仅当前页面内存", warning: "浏览器存储不可用，管理登录仅在当前页面内存有效。" };
      }
    }
  };
}

/* ------------------------------------------------------------------ UI core */

function initUi(win, doc) {
  win = win || (typeof window !== "undefined" ? window : null);
  doc = doc || (typeof document !== "undefined" ? document : null);
  if (!win || !doc) {
    return null;
  }
  function byId(id) {
    return doc.getElementById(id);
  }

  var el = {
    workspace: byId("workspace"),
    loginView: byId("login-view"),
    restoringView: byId("restoring-view"),
    appShell: byId("app-shell"),
    mgmtKey: byId("mgmt-key"),
    authForm: byId("auth-form"),
    loginSubmit: byId("login-submit"),
    toggleKeyVisibility: byId("toggle-key-visibility"),
    rememberLogin: byId("remember-login"),
    insecureWarning: byId("insecure-warning"),
    loginError: byId("login-error"),
    restoreRetry: byId("restore-retry"),
    restoreForget: byId("restore-forget"),
    restoreActions: byId("restore-actions"),
    restoreStatus: byId("restore-status"),
    restoreError: byId("restore-error"),
    restoreSpinner: byId("restore-spinner"),
    storageWarningApp: byId("storage-warning-app"),
    status: byId("status"),
    accountsBody: byId("accounts-body"),
    tableWrap: byId("table-wrap"),
    accountsEmpty: byId("accounts-empty"),
    accountsSearch: byId("accounts-search"),
    accountsStatusFilter: byId("accounts-status-filter"),
    accountsModeFilter: byId("accounts-mode-filter"),
    accountsCount: byId("accounts-count"),
    accountsUpdated: byId("accounts-updated"),
    statTotal: byId("stat-total"),
    statSignedIn: byId("stat-signed-in"),
    statApiKey: byId("stat-api-key"),
    statDisabled: byId("stat-disabled"),
    reloadBtn: byId("reload-btn"),
    keysImport: byId("keys-import"),
    emptyImport: byId("empty-import"),
    loginOpen: byId("login-open"),
    emptyLogin: byId("empty-login"),
    logoutBtn: byId("logout-btn"),
    sessionState: byId("session-state"),
    importModal: byId("import-modal"),
    importForm: byId("import-form"),
    importClose: byId("import-close"),
    importCancel: byId("import-cancel"),
    importBtn: byId("import-btn"),
    importProgress: byId("import-progress"),
    importStatus: byId("import-status"),
    keysInput: byId("keys-input"),
    keysLabel: byId("keys-label"),
    keysMode: byId("keys-mode"),
    quotaModal: byId("quota-modal"),
    quotaClose: byId("quota-close"),
    quotaCloseFooter: byId("quota-close-footer"),
    quotaRefresh: byId("quota-refresh"),
    quotaAccount: byId("quota-account"),
    quotaStatus: byId("quota-status"),
    quotaNote: byId("quota-note"),
    quotaError: byId("quota-error"),
    quotaPanel: byId("quota-panel"),
    quotaPlan: byId("quota-plan"),
    quotaBalance: byId("quota-balance"),
    quotaWorkspace: byId("quota-workspace"),
    quotaTableWrap: byId("quota-table-wrap"),
    quotaBody: byId("quota-body"),
    quotaNoBuckets: byId("quota-no-buckets"),
    signinModal: byId("signin-modal"),
    signinClose: byId("signin-close"),
    signinDismiss: byId("signin-dismiss"),
    loginMode: byId("login-mode"),
    loginPanel: byId("login-panel"),
    loginCode: byId("login-code"),
    loginLink: byId("login-link"),
    loginProgress: byId("login-progress"),
    loginExpiry: byId("login-expiry"),
    loginRefresh: byId("login-refresh"),
    loginCancel: byId("login-cancel"),
    signinStatus: byId("signin-status"),
    loginStart: byId("login-start"),
    deleteModal: byId("delete-modal"),
    deleteClose: byId("delete-close"),
    deleteCancel: byId("delete-cancel"),
    deleteConfirm: byId("delete-confirm"),
    deleteMessage: byId("delete-message"),
    deleteStatus: byId("delete-status")
  };

  if (!el.mgmtKey || !el.accountsBody || !el.status) {
    return null;
  }

  function hide(node) {
    if (node) node.hidden = true;
  }

  [
    el.insecureWarning, el.loginError, el.restoreError, el.restoreActions,
    el.loginPanel, el.loginRefresh, el.loginCancel, el.importStatus,
    el.importProgress, el.signinStatus, el.quotaPanel, el.quotaNote,
    el.quotaError, el.quotaNoBuckets, el.quotaTableWrap, el.deleteStatus,
    el.storageWarningApp, el.accountsEmpty, el.importModal, el.quotaModal,
    el.signinModal, el.deleteModal
  ].forEach(hide);

  var locationLike = win.location || {};
  var endpoints = deriveEndpoints(locationLike);
  var credentials = managementCredentials(win, storageNamespace(endpoints));
  var selects = createSelectController(win, doc);
  var secureContext = false;
  var busy = false;
  var sessionKey = "";
  var generation = 0;
  var requests = [];
  var activeTab = "accounts";
  var activeModal = null;
  var modalOpener = null;
  var restored = null;
  var pendingDelete = null;
  var selectedQuota = null;
  var quotaSeq = 0;
  var loginState = null;
  var loginTimer = null;
  var loginPollInFlight = false;
  var state = {
    accounts: [],
    loaded: false
  };

  /* ---- generic helpers ---- */

  function syncSelects() {
    selects.refresh();
  }

  function clearChildren(node) {
    if (!node) return;
    while (node.firstChild) {
      node.removeChild(node.firstChild);
    }
  }

  function isVisibleInTree(node, stopAt) {
    var current = node;
    while (current && current !== stopAt) {
      if (current.hidden || current.disabled) {
        return false;
      }
      current = current.parentNode;
    }
    if (stopAt && stopAt.hidden) {
      return false;
    }
    if (typeof node.getClientRects === "function" && node.getClientRects().length === 0) {
      return false;
    }
    return true;
  }

  function collectFocusables(root, out) {
    if (!root || !root.children) return;
    for (var i = 0; i < root.children.length; i++) {
      var child = root.children[i];
      var tag = String(child.tagName || "").toUpperCase();
      if (isFocusableTag(child, tag)) {
        out.push(child);
      }
      collectFocusables(child, out);
    }
  }

  function isFocusableTag(node, tag) {
    if (!node || node.disabled) return false;
    if (tag === "A") return !!node.getAttribute("href");
    if (tag === "SELECT" && selectClassList(node).contains("cpa-select-native")) return false;
    if (tag === "INPUT" && String(node.type || "").toLowerCase() === "hidden") return false;
    return tag === "BUTTON" || tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || tag === "A";
  }

  function visibleFocusables(modal) {
    var all = [];
    collectFocusables(modal, all);
    var visible = [];
    for (var i = 0; i < all.length; i++) {
      if (isVisibleInTree(all[i], modal)) {
        visible.push(all[i]);
      }
    }
    return visible;
  }

  function focusNode(node) {
    if (!node) return;
    if (node.cpaSelectEntry && node.cpaSelectEntry.trigger) {
      node = node.cpaSelectEntry.trigger;
    }
    if (typeof node.focus === "function") {
      node.focus();
    }
  }

  function openModal(modalElem, focusElem) {
    if (!modalElem) return;
    if (activeModal) closeModal();
    modalOpener = doc.activeElement || null;
    activeModal = modalElem;
    modalElem.hidden = false;
    if (el.workspace) el.workspace.inert = true;
    syncSelects();
    var target = focusElem || visibleFocusables(modalElem)[0];
    focusNode(target);
  }

  function closeModal() {
    if (activeModal) activeModal.hidden = true;
    activeModal = null;
    if (el.workspace) el.workspace.inert = false;
    var opener = modalOpener;
    modalOpener = null;
    if (opener && opener.isConnected !== false && !opener.disabled && (!opener.parentNode || isVisibleInTree(opener, null))) {
      focusNode(opener);
    }
    syncSelects();
  }

  function setStatus(message, level) {
    if (!el.status) return;
    el.status.textContent = message || "";
    el.status.className = "status" + (level ? " " + level : "");
  }

  function setImportStatus(message, level) {
    if (!el.importStatus) return;
    el.importStatus.textContent = message || "";
    el.importStatus.className = "status" + (level ? " " + level : "");
    el.importStatus.hidden = !message;
  }

  function setSigninStatus(message, level) {
    if (!el.signinStatus) return;
    el.signinStatus.textContent = message || "";
    el.signinStatus.className = "status" + (level ? " " + level : "");
    el.signinStatus.hidden = !message;
  }

  function setDeleteStatus(message, level) {
    if (!el.deleteStatus) return;
    el.deleteStatus.textContent = message || "";
    el.deleteStatus.className = "status" + (level ? " " + level : "");
    el.deleteStatus.hidden = !message;
  }

  function setQuotaStatus(message, level) {
    if (!el.quotaStatus) return;
    el.quotaStatus.textContent = message || "";
    el.quotaStatus.className = "status" + (level ? " " + level : "");
  }

  function setLoginError(message) {
    if (!el.loginError) return;
    el.loginError.textContent = message || "";
    el.loginError.hidden = !message;
  }

  /* ---- views ---- */

  function showLogin(restoring) {
    if (el.appShell) el.appShell.hidden = true;
    if (el.workspace) el.workspace.inert = false;
    if (restoring) {
      if (el.loginView) el.loginView.hidden = true;
      if (el.restoringView) el.restoringView.hidden = false;
      if (el.restoreSpinner) el.restoreSpinner.hidden = false;
      if (el.restoreStatus) {
        el.restoreStatus.hidden = false;
        el.restoreStatus.textContent = "正在验证已保存的登录。";
      }
      hide(el.restoreError);
      hide(el.restoreActions);
      return;
    }
    if (el.loginView) el.loginView.hidden = false;
    if (el.restoringView) el.restoringView.hidden = true;
  }

  function showRestoringError(message) {
    if (el.appShell) el.appShell.hidden = true;
    if (el.loginView) el.loginView.hidden = true;
    if (el.restoringView) el.restoringView.hidden = false;
    if (el.workspace) el.workspace.inert = false;
    if (el.restoreSpinner) el.restoreSpinner.hidden = true;
    if (el.restoreStatus) el.restoreStatus.hidden = true;
    if (el.restoreError) {
      el.restoreError.textContent = message || "无法验证已保存的登录。";
      el.restoreError.hidden = false;
    }
    if (el.restoreActions) el.restoreActions.hidden = false;
  }

  function applyStoredState(stored) {
    var info = stored || { mode: "仅当前页面内存", warning: "" };
    if (el.sessionState) el.sessionState.textContent = info.mode || "";
    if (el.storageWarningApp) {
      el.storageWarningApp.textContent = info.warning || "";
      el.storageWarningApp.hidden = !info.warning;
    }
  }

  /* ---- quota UI ---- */

  function clearQuotaUI() {
    hide(el.quotaPanel);
    hide(el.quotaNote);
    hide(el.quotaError);
    hide(el.quotaTableWrap);
    hide(el.quotaNoBuckets);
    if (el.quotaNote) el.quotaNote.textContent = "";
    if (el.quotaError) el.quotaError.textContent = "";
    if (el.quotaAccount) el.quotaAccount.textContent = "";
    if (el.quotaPlan) el.quotaPlan.textContent = "—";
    if (el.quotaBalance) el.quotaBalance.textContent = "—";
    if (el.quotaWorkspace) el.quotaWorkspace.textContent = "—";
    clearChildren(el.quotaBody);
    setQuotaStatus("", "");
  }

  /* ---- login panel ---- */

  function stopLoginTimer() {
    if (loginTimer !== null) {
      if (win && typeof win.clearTimeout === "function") {
        win.clearTimeout(loginTimer);
      } else if (typeof clearTimeout === "function") {
        clearTimeout(loginTimer);
      }
      loginTimer = null;
    }
  }

  function resetSignInView() {
    stopLoginTimer();
    loginState = null;
    loginPollInFlight = false;
    if (el.loginCode) el.loginCode.textContent = "";
    if (el.loginLink) {
      el.loginLink.removeAttribute("href");
      el.loginLink.textContent = "";
    }
    if (el.loginProgress) el.loginProgress.textContent = "";
    if (el.loginExpiry) el.loginExpiry.textContent = "";
    hide(el.loginPanel);
    setSigninStatus("", "");
  }

  function renderLogin() {
    var view = loginState;
    if (!view) {
      hide(el.loginPanel);
      hide(el.loginRefresh);
      hide(el.loginCancel);
      if (el.loginProgress) el.loginProgress.textContent = "";
      if (el.loginCode) el.loginCode.textContent = "";
      if (el.loginLink) {
        el.loginLink.removeAttribute("href");
        el.loginLink.textContent = "";
      }
      if (el.loginExpiry) el.loginExpiry.textContent = "";
      if (el.loginStart) el.loginStart.disabled = busy || !secureContext;
      if (el.loginMode) el.loginMode.disabled = busy || !secureContext;
      syncSelects();
      return;
    }
    if (el.loginPanel) el.loginPanel.hidden = false;
    if (el.loginCode) el.loginCode.textContent = view.user_code || "—";
    if (el.loginLink) {
      if (view.activation_url) {
        el.loginLink.setAttribute("href", view.activation_url);
        el.loginLink.textContent = view.activation_url;
      } else {
        el.loginLink.removeAttribute("href");
        el.loginLink.textContent = "未提供激活地址";
      }
    }
    var progress;
    if (view.state === "pending") {
      progress = "等待确认…";
    } else if (view.state === "approved") {
      progress = "登录成功。";
    } else if (view.state === "cancelled") {
      progress = view.message || "登录已取消。";
    } else if (view.state === "expired") {
      progress = view.message || "登录已过期，请重新开始。";
    } else {
      progress = view.message || "登录失败，请重新开始。";
    }
    if (el.loginProgress) el.loginProgress.textContent = progress;
    if (el.loginExpiry) {
      var expiry = formatDateTime(view.expires_at);
      el.loginExpiry.textContent = view.state === "pending" && expiry ? "有效期至 " + expiry : "";
    }
    var pending = view.state === "pending";
    if (el.loginRefresh) {
      el.loginRefresh.hidden = !pending;
      el.loginRefresh.disabled = busy || !secureContext;
    }
    if (el.loginCancel) {
      el.loginCancel.hidden = !pending;
      el.loginCancel.disabled = busy || !secureContext;
    }
    if (el.loginStart) el.loginStart.disabled = busy || !secureContext || pending;
    if (el.loginMode) el.loginMode.disabled = busy || !secureContext || pending;
    syncSelects();
  }

  /* ---- modals ---- */

  function closeImportModal() {
    if (el.importProgress) el.importProgress.hidden = true;
    closeModal();
  }

  function closeDeleteModal() {
    pendingDelete = null;
    setDeleteStatus("", "");
    closeModal();
  }

  function closeQuotaModal() {
    quotaSeq++;
    selectedQuota = null;
    closeModal();
  }

  function closeSignInModal() {
    if (busy) return;
    var pendingId = loginState && loginState.state === "pending" ? loginState.id : "";
    resetSignInView();
    closeModal();
    renderLogin();
    if (pendingId && currentKey()) cancelClosedSignIn(pendingId);
  }

  // The user may have confirmed just before closing, so report what the plugin says.
  async function cancelClosedSignIn(id) {
    setStatus("已取消 OpenDesign 登录。", "info");
    try {
      var response = await managementFetch(endpoints.loginCancelUrl, buildManagementRequest(currentKey(), {
        method: "POST",
        body: JSON.stringify({ id: id })
      }));
      var view = response.ok ? normalizeLoginView(await response.json()) : null;
      if (view && view.state !== "cancelled") {
        await fetchAccounts();
        if (view.state === "approved") setStatus("登录成功，账号已写入 CPA。", "ok");
      }
    } catch (_) { /* the device code expires on its own */ }
  }

  function requestCloseModal() {
    if (!activeModal || busy) return;
    if (activeModal === el.signinModal) {
      closeSignInModal();
      return;
    }
    if (activeModal === el.quotaModal) {
      closeQuotaModal();
      return;
    }
    if (activeModal === el.deleteModal) {
      closeDeleteModal();
      return;
    }
    if (activeModal === el.importModal) {
      closeImportModal();
      return;
    }
    closeModal();
  }

  function openSignInModal() {
    if (busy || !secureContext || !currentKey()) return;
    resetSignInView();
    openModal(el.signinModal, el.loginMode);
    renderLogin();
  }

  function openImportModal() {
    if (busy || !secureContext || !currentKey()) return;
    setImportStatus("", "");
    if (el.importProgress) el.importProgress.hidden = true;
    openModal(el.importModal, el.keysInput);
  }

  /* ---- session ---- */

  function currentKey() {
    return sessionKey;
  }

  function disconnect(reason) {
    generation++;
    sessionKey = "";
    for (var i = 0; i < requests.length; i++) {
      try { requests[i].abort(); } catch (_) { /* ignore */ }
    }
    requests = [];
    credentials.clear();
    restored = null;
    pendingDelete = null;
    selectedQuota = null;
    quotaSeq++;
    if (el.mgmtKey) {
      el.mgmtKey.value = "";
      el.mgmtKey.type = "password";
    }
    if (el.toggleKeyVisibility) {
      el.toggleKeyVisibility.setAttribute("aria-label", "显示密钥");
      el.toggleKeyVisibility.setAttribute("aria-pressed", "false");
      el.toggleKeyVisibility.title = "显示密钥";
    }
    if (el.keysInput) el.keysInput.value = "";
    if (el.keysLabel) el.keysLabel.value = "";
    if (el.sessionState) el.sessionState.textContent = "";
    resetSignInView();
    setImportStatus("", "");
    setDeleteStatus("", "");
    setSigninStatus("", "");
    setLoginError(reason || "");
    hide(el.storageWarningApp);
    closeModal();
    clearQuotaUI();
    state.accounts = [];
    state.loaded = false;
    if (el.accountsUpdated) el.accountsUpdated.textContent = "尚未更新";
    renderAccounts();
    showLogin(false);
    setBusy(false);
    syncSelects();
  }

  function fetchCall(url, init) {
    if (win && typeof win.fetch === "function") {
      return win.fetch(url, init);
    }
    if (typeof fetch === "function") {
      return fetch(url, init);
    }
    return Promise.reject(new Error("fetch unavailable"));
  }

  async function managementFetch(url, init) {
    var ticket = generation;
    var controller = null;
    var AbortCtor = (win && typeof win.AbortController === "function")
      ? win.AbortController
      : (typeof AbortController === "function" ? AbortController : null);
    if (AbortCtor) {
      controller = new AbortCtor();
    }
    var opts = {};
    if (init) {
      for (var name in init) {
        if (Object.prototype.hasOwnProperty.call(init, name)) {
          opts[name] = init[name];
        }
      }
    }
    if (controller) {
      opts.signal = controller.signal;
    }
    opts.redirect = "error";
    opts.credentials = "omit";
    opts.cache = "no-store";
    var entry = controller || { abort: function () {} };
    requests.push(entry);
    var timedOut = false;
    var timer = null;
    var setTimer = win && typeof win.setTimeout === "function" ? win.setTimeout.bind(win) : setTimeout;
    var clearTimer = win && typeof win.clearTimeout === "function" ? win.clearTimeout.bind(win) : clearTimeout;
    timer = setTimer(function () {
      timedOut = true;
      try { entry.abort(); } catch (_) { /* ignore */ }
    }, 60000); // sign-in and quota requests may wait for several upstream calls

    function staleError() {
      var err = new Error("管理会话已结束。");
      err.stale = true;
      return err;
    }
    function networkError() {
      var err = new Error(timedOut ? "管理请求超时，请确认地址与网络。" : "无法连接 CPA 管理接口，请确认地址与网络。");
      err.status = 0;
      return err;
    }
    function timeoutError() {
      var err = new Error("管理请求超时，请确认地址与网络。");
      err.status = 0;
      return err;
    }

    try {
      var response;
      try {
        response = await fetchCall(url, opts);
      } catch (err) {
        if (ticket !== generation) throw staleError();
        if (timedOut) throw timeoutError();
        throw networkError();
      }
      if (ticket !== generation) throw staleError();
      if (timedOut) throw timeoutError();
      if (response.status === 401) {
        disconnect("CPA 管理密钥无效或已过期，请重新登录（401）。");
        var unauthorized = new Error("管理认证失败。");
        unauthorized.status = 401;
        throw unauthorized;
      }
      var text;
      try {
        text = await response.text();
      } catch (readErr) {
        if (ticket !== generation) throw staleError();
        if (timedOut) throw timeoutError();
        throw networkError();
      }
      if (ticket !== generation) throw staleError();
      if (timedOut) throw timeoutError();
      return {
        status: response.status,
        ok: response.ok,
        text: function () { return Promise.resolve(text); },
        json: function () { return Promise.resolve().then(function () { return JSON.parse(text); }); }
      };
    } finally {
      clearTimer(timer);
      var next = [];
      for (var i = 0; i < requests.length; i++) {
        if (requests[i] !== entry) next.push(requests[i]);
      }
      requests = next;
    }
  }

  // The plugin explains most failures itself; a 403 comes from CPA's own access control.
  async function failureMessage(response) {
    if (response.status !== 403) {
      try {
        var payload = JSON.parse(await response.text());
        var message = isPlainObject(payload) ? toCellText(payload.error) : "";
        if (message) return message;
      } catch (_) { /* no JSON body */ }
    }
    return describeHttpFailure(response.status);
  }

  function isStaleOrUnauthorized(err) {
    return !!(err && (err.stale || err.status === 401));
  }

  function setBusy(flag) {
    busy = !!flag;
    var disabled = busy || !secureContext;
    [
      el.loginSubmit, el.mgmtKey, el.toggleKeyVisibility, el.rememberLogin,
      el.restoreRetry, el.restoreForget,
      el.reloadBtn, el.keysImport, el.emptyImport, el.loginOpen, el.emptyLogin, el.logoutBtn,
      el.importBtn, el.keysInput, el.keysLabel, el.keysMode, el.importCancel, el.importClose,
      el.signinClose, el.signinDismiss, el.loginStart, el.loginCancel, el.loginRefresh,
      el.quotaClose, el.quotaCloseFooter, el.quotaRefresh,
      el.deleteClose, el.deleteCancel, el.deleteConfirm
    ].forEach(function (node) {
      if (node) node.disabled = disabled;
    });
    if (el.importProgress) {
      el.importProgress.hidden = !(busy && activeModal === el.importModal);
    }
    var tabs = doc.querySelectorAll("[data-tab]");
    for (var t = 0; t < tabs.length; t++) {
      tabs[t].disabled = disabled;
    }
    var actionButtons = el.accountsBody.querySelectorAll("button[data-action]");
    for (var b = 0; b < actionButtons.length; b++) {
      actionButtons[b].disabled = disabled;
    }
    var modeSelects = el.accountsBody.querySelectorAll("select[data-role='mode-select']");
    for (var s = 0; s < modeSelects.length; s++) {
      modeSelects[s].disabled = disabled;
    }
    syncSelects();
  }

  function applySecurityGate() {
    secureContext = isSecureUiContext(locationLike);
    if (el.insecureWarning) el.insecureWarning.hidden = secureContext;
    clearQuotaUI();
    showLogin(false);
    if (!secureContext) {
      setStatus("当前环境不安全，已禁用操作。", "error");
    }
    setBusy(false);
    renderLogin();
    syncSelects();
  }

  async function authenticate(key, persistent, restoring, restoredEntry) {
    if (busy || !secureContext) return;
    key = typeof key === "string" ? key.trim() : "";
    if (!key) {
      if (el.loginView) el.loginView.hidden = false;
      if (el.restoringView) el.restoringView.hidden = true;
      if (el.appShell) el.appShell.hidden = true;
      setLoginError("请输入 CPA 管理密钥。");
      if (el.mgmtKey && typeof el.mgmtKey.focus === "function") el.mgmtKey.focus();
      return;
    }
    generation++;
    var ticket = generation;
    sessionKey = key;
    setLoginError("");
    // Both fresh login and saved-session verification use the restoring view while the key is checked.
    showLogin(true);
    setBusy(true);
    try {
      var response = await managementFetch(endpoints.accountsUrl, buildManagementRequest(key, { method: "GET" }));
      if (!response.ok) {
        var httpErr = new Error(await failureMessage(response));
        httpErr.status = response.status;
        throw httpErr;
      }
      var text = await response.text();
      if (ticket !== generation) return;
      var payload;
      try {
        payload = JSON.parse(text);
      } catch (_) {
        throw new Error("账号列表响应格式无效。");
      }
      if (!isPlainObject(payload) || !Array.isArray(payload.accounts)) {
        throw new Error("账号列表响应格式无效。");
      }
      if (ticket !== generation) return;
      var accounts = normalizeAccountsPayload(payload);
      var stored;
      if (restoring) {
        if (restoredEntry && restoredEntry.legacy) {
          stored = credentials.save(key, false);
        } else {
          stored = {
            mode: persistent ? "已记住管理登录" : "仅当前标签页会话",
            warning: ""
          };
        }
      } else {
        stored = credentials.save(key, persistent);
      }
      restored = null;
      sessionKey = key;
      if (el.loginView) el.loginView.hidden = true;
      if (el.restoringView) el.restoringView.hidden = true;
      if (el.appShell) el.appShell.hidden = false;
      if (el.workspace) el.workspace.inert = false;
      if (el.mgmtKey) el.mgmtKey.value = "";
      applyStoredState(stored);
      applyAccounts(accounts, true);
      selectTab("accounts");
      setStatus(accounts.length ? "已加载 " + accounts.length + " 个账号。" : "暂无 OpenDesign 账号。", "ok");
    } catch (error) {
      if (isStaleOrUnauthorized(error)) return;
      sessionKey = "";
      var msg = (error && error.message) || "无法连接 CPA 管理接口，请手动重试。";
      if (restoring) {
        restored = restoredEntry || { key: key, persistent: persistent, legacy: false };
        showRestoringError(msg);
      } else {
        showLogin(false);
        setLoginError(msg);
      }
    } finally {
      key = "";
      setBusy(false);
      renderLogin();
      syncSelects();
    }
  }

  /* ---- account rendering ---- */

  function accountDisplayName(account) {
    // CPA reports the file name as the label of an account without one.
    var label = account.label !== account.name ? account.label : "";
    return label || account.email || account.user_name || account.name;
  }

  function accountMeta(account) {
    var title = accountDisplayName(account);
    return [account.email || account.user_name, account.workspace_name].filter(function (part) {
      return part && part !== title;
    }).join(" · ");
  }

  function updateSummary() {
    var total = state.accounts.length;
    var signedIn = 0;
    var disabled = 0;
    for (var i = 0; i < state.accounts.length; i++) {
      if (state.accounts[i].signed_in) signedIn++;
      if (state.accounts[i].disabled) disabled++;
    }
    if (el.statTotal) el.statTotal.textContent = String(total);
    if (el.statSignedIn) el.statSignedIn.textContent = String(signedIn);
    if (el.statApiKey) el.statApiKey.textContent = String(total - signedIn);
    if (el.statDisabled) el.statDisabled.textContent = String(disabled);
  }

  function buildAccountRow(account) {
    var tr = doc.createElement("tr");
    tr.setAttribute("data-auth-index", account.auth_index);

    var credential = doc.createElement("td");
    credential.className = "col-credential cell-credential";
    var nameEl = doc.createElement("p");
    nameEl.className = "credential-name";
    nameEl.textContent = accountDisplayName(account);
    credential.appendChild(nameEl);
    var fileEl = doc.createElement("p");
    fileEl.className = "credential-file";
    fileEl.textContent = account.name;
    fileEl.title = account.name;
    if (nameEl.textContent !== account.name) credential.appendChild(fileEl);
    var meta = accountMeta(account);
    if (meta) {
      var metaEl = doc.createElement("p");
      metaEl.className = "credential-meta";
      metaEl.textContent = meta;
      credential.appendChild(metaEl);
    }
    tr.appendChild(credential);

    var modeCell = doc.createElement("td");
    modeCell.className = "col-mode cell-mode";
    var modeSelect = doc.createElement("select");
    modeSelect.className = "select-mode";
    modeSelect.setAttribute("data-role", "mode-select");
    modeSelect.setAttribute("data-auth-index", account.auth_index);
    modeSelect.setAttribute("aria-label", "修改账号 " + (account.label || account.name) + " 的模式");
    if (!account.mode_valid) {
      var invalidOption = doc.createElement("option");
      invalidOption.value = "";
      invalidOption.textContent = "无效模式";
      invalidOption.disabled = true;
      invalidOption.selected = true;
      modeSelect.appendChild(invalidOption);
    }
    for (var m = 0; m < MODES.length; m++) {
      var option = doc.createElement("option");
      option.value = MODES[m];
      option.textContent = formatModeLabel(MODES[m]);
      if (account.mode_valid && account.mode === MODES[m]) {
        option.selected = true;
      }
      modeSelect.appendChild(option);
    }
    modeSelect.value = account.mode_valid ? account.mode : "";
    modeSelect.disabled = busy || !secureContext;
    modeSelect.addEventListener("change", function () {
      onModeChange(account, modeSelect);
    });
    modeCell.appendChild(modeSelect);
    if (!account.mode_valid) {
      var modeBadge = doc.createElement("span");
      modeBadge.className = "mode-source is-error";
      modeBadge.textContent = "模式无效";
      modeCell.appendChild(modeBadge);
    }
    tr.appendChild(modeCell);

    var statusCell = doc.createElement("td");
    statusCell.className = "col-status cell-status";
    var badges = doc.createElement("div");
    badges.className = "badges";
    var loginBadge = doc.createElement("span");
    loginBadge.className = "badge " + (account.signed_in ? "badge-success" : "badge-muted");
    loginBadge.textContent = account.signed_in ? "已登录" : "仅 API key";
    badges.appendChild(loginBadge);
    if (account.disabled) {
      var disabledBadge = doc.createElement("span");
      disabledBadge.className = "badge badge-warning";
      disabledBadge.textContent = "已停用";
      badges.appendChild(disabledBadge);
    }
    statusCell.appendChild(badges);
    tr.appendChild(statusCell);

    var modelsCell = doc.createElement("td");
    modelsCell.className = "col-models cell-models";
    var modelCount = doc.createElement("span");
    modelCount.className = "model-count";
    modelCount.textContent = String(account.model_count);
    modelsCell.appendChild(modelCount);
    tr.appendChild(modelsCell);

    var quotaCell = doc.createElement("td");
    quotaCell.className = "col-quota cell-quota";
    if (account.signed_in) {
      var quotaButton = doc.createElement("button");
      quotaButton.type = "button";
      quotaButton.className = "btn btn-secondary btn-sm";
      quotaButton.setAttribute("data-action", "quota");
      quotaButton.setAttribute("data-auth-index", account.auth_index);
      quotaButton.textContent = "查看配额";
      quotaButton.setAttribute("aria-label", "查看账号 " + accountDisplayName(account) + " 的配额");
      quotaButton.disabled = busy || !secureContext;
      quotaButton.addEventListener("click", function () {
        openQuota(account, false);
      });
      quotaCell.appendChild(quotaButton);
    } else {
      var noQuota = doc.createElement("span");
      noQuota.className = "quota-muted";
      noQuota.textContent = "无配额";
      noQuota.title = "仅 API key 账号没有配额信息";
      quotaCell.appendChild(noQuota);
    }
    tr.appendChild(quotaCell);

    var actions = doc.createElement("td");
    actions.className = "col-actions cell-actions";

    function addAction(action, label, className, ariaLabel, handler) {
      var button = doc.createElement("button");
      button.type = "button";
      button.className = "btn btn-ghost btn-sm" + (className ? " " + className : "");
      button.setAttribute("data-action", action);
      button.setAttribute("data-auth-index", account.auth_index);
      button.textContent = label;
      button.setAttribute("aria-label", ariaLabel);
      button.disabled = busy || !secureContext;
      button.addEventListener("click", handler);
      actions.appendChild(button);
      return button;
    }

    addAction("refresh-models", "刷新模型", "",
      "刷新账号 " + accountDisplayName(account) + " 的模型列表",
      function () { refreshModels(account); });
    addAction("toggle", account.disabled ? "启用" : "停用", "",
      (account.disabled ? "启用" : "停用") + "账号 " + accountDisplayName(account),
      function () { toggleDisabled(account); });
    if (account.signed_in) {
      addAction("signout", "退出 OpenDesign 账号", "",
        "退出 OpenDesign 账号 " + accountDisplayName(account) + " 的登录",
        function () { signOutAccount(account); });
    }
    addAction("delete", "删除", "btn-danger-text",
      "删除账号 " + accountDisplayName(account),
      function () { openDeleteModal(account); });
    tr.appendChild(actions);
    return tr;
  }

  function renderAccounts() {
    updateSummary();
    var query = el.accountsSearch ? String(el.accountsSearch.value || "").toLowerCase().trim() : "";
    var statusFilter = el.accountsStatusFilter ? String(el.accountsStatusFilter.value || "all") : "all";
    if (["all", "signed-in", "api-key", "disabled", "invalid"].indexOf(statusFilter) < 0) {
      statusFilter = "all";
    }
    var modeFilter = el.accountsModeFilter ? String(el.accountsModeFilter.value || "all") : "all";
    if (["all", "chat", "responses", "messages", "invalid"].indexOf(modeFilter) < 0) {
      modeFilter = "all";
    }
    var filtered = state.accounts.filter(function (account) {
      if (query) {
        var haystack = [
          account.label, account.name, account.email, account.user_name,
          account.workspace_name, account.provider
        ].join(" ").toLowerCase();
        if (haystack.indexOf(query) < 0) return false;
      }
      if (statusFilter === "signed-in" && !account.signed_in) return false;
      if (statusFilter === "api-key" && account.signed_in) return false;
      if (statusFilter === "disabled" && !account.disabled) return false;
      if (statusFilter === "invalid" && account.mode_valid) return false;
      if (modeFilter === "invalid" && account.mode_valid) return false;
      if (modeFilter !== "all" && modeFilter !== "invalid" && (!account.mode_valid || account.mode !== modeFilter)) {
        return false;
      }
      return true;
    });

    if (el.tableWrap) el.tableWrap.hidden = state.accounts.length === 0;
    if (el.accountsEmpty) el.accountsEmpty.hidden = !(state.loaded && state.accounts.length === 0);
    if (el.accountsCount) el.accountsCount.textContent = filtered.length + " 个账号";
    clearChildren(el.accountsBody);
    if (!filtered.length) {
      var emptyRow = doc.createElement("tr");
      var emptyCell = doc.createElement("td");
      emptyCell.colSpan = 6;
      emptyCell.className = "empty-cell";
      emptyCell.textContent = state.accounts.length ? "没有匹配的账号。" : "正在加载…";
      emptyRow.appendChild(emptyCell);
      el.accountsBody.appendChild(emptyRow);
    } else {
      for (var i = 0; i < filtered.length; i++) {
        el.accountsBody.appendChild(buildAccountRow(filtered[i]));
      }
    }
    syncSelects();
  }

  function applyAccounts(accounts, touchTime) {
    state.accounts = accounts;
    state.loaded = true;
    if (touchTime && el.accountsUpdated) {
      el.accountsUpdated.textContent = "更新于 " + formatClock(new Date());
    }
    renderAccounts();
  }

  async function fetchAccounts() {
    var response = await managementFetch(endpoints.accountsUrl, buildManagementRequest(currentKey(), { method: "GET" }));
    if (!response.ok) {
      var err = new Error(await failureMessage(response));
      err.status = response.status;
      throw err;
    }
    var text = await response.text();
    var payload;
    try {
      payload = JSON.parse(text);
    } catch (_) {
      throw new Error("账号列表响应格式无效。");
    }
    if (!isPlainObject(payload) || !Array.isArray(payload.accounts)) {
      throw new Error("账号列表响应格式无效。");
    }
    var accounts = normalizeAccountsPayload(payload);
    applyAccounts(accounts, true);
    return accounts;
  }

  async function refreshAccounts() {
    if (busy || !secureContext || !currentKey()) return;
    setBusy(true);
    setStatus("正在刷新账号…", "info");
    try {
      var accounts = await fetchAccounts();
      setStatus(accounts.length ? "已加载 " + accounts.length + " 个账号。" : "暂无 OpenDesign 账号。", "ok");
    } catch (err) {
      if (isStaleOrUnauthorized(err)) return;
      setStatus((err && err.message) || "刷新账号失败。", "error");
    } finally {
      setBusy(false);
      syncSelects();
    }
  }

  /* ---- account actions ---- */

  function onModeChange(account, select) {
    if (busy || !secureContext) return;
    var mode = select ? select.value : "";
    if (MODES.indexOf(mode) < 0) {
      if (select) select.value = account.mode_valid ? account.mode : "";
      setStatus("请选择有效的模式。", "error");
      syncSelects();
      return;
    }
    if (account.mode_valid && mode === account.mode) return;
    patchMode(account, select, mode);
  }

  async function patchMode(account, select, mode) {
    if (busy || !secureContext) return;
    setBusy(true);
    setStatus("正在切换模式…", "info");
    try {
      var response = await managementFetch(endpoints.accountsUrl, buildManagementRequest(currentKey(), {
        method: "PATCH",
        body: JSON.stringify({ auth_index: account.auth_index, mode: mode })
      }));
      if (!response.ok) {
        var err = new Error(await failureMessage(response));
        err.status = response.status;
        throw err;
      }
      await fetchAccounts();
      setStatus("已切换模式。", "ok");
    } catch (error) {
      if (isStaleOrUnauthorized(error)) return;
      if (select) select.value = account.mode_valid ? account.mode : "";
      setStatus((error && error.message) || "切换模式失败。", "error");
    } finally {
      setBusy(false);
      syncSelects();
    }
  }

  async function toggleDisabled(account) {
    if (busy || !secureContext) return;
    var targetDisabled = !account.disabled;
    setBusy(true);
    setStatus("正在更新账号状态…", "info");
    try {
      var response = await managementFetch(endpoints.statusUrl, buildManagementRequest(currentKey(), {
        method: "PATCH",
        body: JSON.stringify({ name: account.name, auth_index: account.auth_index, disabled: targetDisabled })
      }));
      if (!response.ok) {
        var err = new Error(await failureMessage(response));
        err.status = response.status;
        throw err;
      }
      await fetchAccounts();
      setStatus(targetDisabled ? "已停用账号。" : "已启用账号。", "ok");
    } catch (error) {
      if (isStaleOrUnauthorized(error)) return;
      setStatus((error && error.message) || "更新账号状态失败。", "error");
    } finally {
      setBusy(false);
      syncSelects();
    }
  }

  async function refreshModels(account) {
    if (busy || !secureContext) return;
    setBusy(true);
    setStatus("正在刷新模型列表…", "info");
    try {
      var response = await managementFetch(endpoints.refreshModelsUrl, buildManagementRequest(currentKey(), {
        method: "POST",
        body: JSON.stringify({ auth_index: account.auth_index })
      }));
      if (!response.ok) {
        var err = new Error(await failureMessage(response));
        err.status = response.status;
        throw err;
      }
      var text = await response.text();
      var payload = {};
      if (text) {
        try {
          payload = JSON.parse(text);
        } catch (_) {
          throw new Error("刷新模型响应格式无效。");
        }
      }
      var count = toNonNegativeInt(payload && payload.count);
      var changed = payload && payload.changed === true;
      var message = "模型列表已刷新：" + count + " 个" + (changed ? "（有变化）" : "（无变化）");
      await fetchAccounts();
      setStatus(message, "ok");
    } catch (error) {
      if (isStaleOrUnauthorized(error)) return;
      setStatus((error && error.message) || "刷新模型列表失败。", "error");
    } finally {
      setBusy(false);
      syncSelects();
    }
  }

  async function signOutAccount(account) {
    if (busy || !secureContext) return;
    setBusy(true);
    setStatus("正在退出 OpenDesign 账号…", "info");
    try {
      var response = await managementFetch(endpoints.signoutUrl, buildManagementRequest(currentKey(), {
        method: "POST",
        body: JSON.stringify({ auth_index: account.auth_index })
      }));
      if (!response.ok) {
        var err = new Error(await failureMessage(response));
        err.status = response.status;
        throw err;
      }
      var text = await response.text();
      var payload = {};
      if (text) {
        try { payload = JSON.parse(text); } catch (_) { payload = {}; }
      }
      var message = payload && payload.revoked === true
        ? "已退出 OpenDesign 账号，API key 仍保存在 CPA。"
        : (toCellText(payload && payload.message) || "账号当前未登录。");
      await fetchAccounts();
      setStatus(message, "ok");
    } catch (error) {
      if (isStaleOrUnauthorized(error)) return;
      setStatus((error && error.message) || "退出 OpenDesign 账号失败。", "error");
    } finally {
      setBusy(false);
      syncSelects();
    }
  }

  function openDeleteModal(account) {
    if (busy || !secureContext) return;
    pendingDelete = account;
    var title = account.label || account.name;
    var detail = account.label && account.label !== account.name ? "（" + account.name + "）" : "";
    if (el.deleteMessage) {
      el.deleteMessage.textContent = "将删除“" + title + "”" + detail + "，此操作不可撤销。";
    }
    setDeleteStatus("", "");
    if (el.deleteConfirm) el.deleteConfirm.textContent = "删除";
    openModal(el.deleteModal, el.deleteCancel);
  }

  async function confirmDelete() {
    if (busy || !secureContext || !pendingDelete) return;
    var account = pendingDelete;
    setBusy(true);
    setDeleteStatus("正在删除…", "info");
    if (el.deleteConfirm) el.deleteConfirm.textContent = "删除中…";
    try {
      var url = endpoints.credentialsUrl + "?name=" + encodeURIComponent(account.name);
      var response = await managementFetch(url, buildManagementRequest(currentKey(), { method: "DELETE" }));
      if (!response.ok) {
        var err = new Error(await failureMessage(response));
        err.status = response.status;
        throw err;
      }
      await fetchAccounts();
      pendingDelete = null;
      closeModal();
      setStatus("已删除账号文件。", "ok");
    } catch (error) {
      if (isStaleOrUnauthorized(error)) return;
      var msg = (error && error.message) || "删除账号失败。";
      setDeleteStatus(msg, "error");
      setStatus(msg, "error");
    } finally {
      if (el.deleteConfirm) el.deleteConfirm.textContent = "删除";
      setBusy(false);
      syncSelects();
    }
  }

  /* ---- quota ---- */

  function renderQuota(parsed) {
    var hasData = parsed.plan !== "" || parsed.balance !== "" || parsed.workspaceName !== "" || parsed.buckets.length > 0;
    var showPanel = parsed.ok || parsed.stale || hasData;
    if (el.quotaPanel) el.quotaPanel.hidden = !showPanel;
    if (el.quotaPlan) el.quotaPlan.textContent = parsed.plan || "—";
    if (el.quotaBalance) el.quotaBalance.textContent = parsed.balance || "—";
    if (el.quotaWorkspace) el.quotaWorkspace.textContent = parsed.workspaceName || "—";

    clearChildren(el.quotaBody);
    if (parsed.buckets.length > 0) {
      if (el.quotaTableWrap) el.quotaTableWrap.hidden = false;
      if (el.quotaNoBuckets) el.quotaNoBuckets.hidden = true;
      for (var i = 0; i < parsed.buckets.length; i++) {
        var bucket = parsed.buckets[i];
        var tr = doc.createElement("tr");
        var windowCell = doc.createElement("td");
        windowCell.className = "quota-window";
        windowCell.textContent = bucket.label;
        tr.appendChild(windowCell);

        var progressCell = doc.createElement("td");
        var wrap = doc.createElement("div");
        wrap.className = "progress-wrap";
        var progress = doc.createElement("progress");
        progress.max = 1;
        progress.value = bucket.fraction;
        progress.setAttribute("aria-label", bucket.label + "剩余 " + bucket.percent);
        var value = doc.createElement("span");
        value.className = "progress-value";
        value.textContent = bucket.percent;
        wrap.appendChild(progress);
        wrap.appendChild(value);
        progressCell.appendChild(wrap);
        tr.appendChild(progressCell);

        var resetCell = doc.createElement("td");
        resetCell.textContent = bucket.resetTime || "—";
        if (bucket.description) resetCell.title = bucket.description;
        tr.appendChild(resetCell);
        el.quotaBody.appendChild(tr);
      }
    } else {
      if (el.quotaTableWrap) el.quotaTableWrap.hidden = true;
      if (el.quotaNoBuckets) {
        el.quotaNoBuckets.hidden = !showPanel;
        el.quotaNoBuckets.textContent = parsed.ok ? "暂无配额窗口信息。" : "没有可显示的配额窗口信息。";
      }
    }

    if (el.quotaNote) {
      if (parsed.stale) {
        el.quotaNote.textContent = parsed.note || "配额暂时不可用，显示上次成功获取的结果。";
        el.quotaNote.hidden = false;
      } else {
        el.quotaNote.textContent = "";
        el.quotaNote.hidden = true;
      }
    }
    if (el.quotaError) {
      if (!parsed.ok && !parsed.stale) {
        el.quotaError.textContent = parsed.errorMessage || "配额暂时不可用。";
        el.quotaError.hidden = false;
      } else {
        el.quotaError.textContent = "";
        el.quotaError.hidden = true;
      }
    }
    if (parsed.stale) {
      setQuotaStatus("配额数据已过期。", "warn");
    } else if (!parsed.ok) {
      setQuotaStatus("配额查询失败。", "error");
    } else {
      setQuotaStatus("已读取配额。", "ok");
    }
  }

  function quotaAccountLabel(account) {
    var title = accountDisplayName(account);
    return title === account.name ? title : title + " · " + account.name;
  }

  async function openQuota(account, force) {
    if (busy || !secureContext || !account) return;
    if (!account.signed_in) {
      setStatus("仅 API key 账号没有配额信息。", "info");
      return;
    }
    selectedQuota = { authIndex: account.auth_index, name: account.name };
    var seq = ++quotaSeq;
    var wasOpen = activeModal === el.quotaModal;
    clearQuotaUI();
    if (el.quotaAccount) el.quotaAccount.textContent = quotaAccountLabel(account);
    if (!wasOpen) openModal(el.quotaModal, el.quotaCloseFooter);
    setBusy(true);
    setQuotaStatus("正在查询配额…", "info");
    try {
      var response = await managementFetch(endpoints.quotaUrl, buildManagementRequest(currentKey(), {
        method: "POST",
        body: JSON.stringify({ auth_index: account.auth_index, force: force === true })
      }));
      if (!response.ok) {
        var err = new Error(await failureMessage(response));
        err.status = response.status;
        throw err;
      }
      var text = await response.text();
      var payload;
      try {
        payload = JSON.parse(text);
      } catch (_) {
        throw new Error("配额响应格式无效。");
      }
      if (seq !== quotaSeq || !selectedQuota || selectedQuota.authIndex !== account.auth_index) return;
      renderQuota(normalizeQuotaPayload(payload));
    } catch (error) {
      if (isStaleOrUnauthorized(error)) return;
      if (seq !== quotaSeq || !selectedQuota || selectedQuota.authIndex !== account.auth_index) return;
      var msg = (error && error.message) || "配额暂时不可用。";
      setQuotaStatus(msg, "error");
      if (el.quotaError) {
        el.quotaError.textContent = msg;
        el.quotaError.hidden = false;
      }
    } finally {
      setBusy(false);
      syncSelects();
    }
  }

  function refreshSelectedQuota() {
    if (busy || !secureContext || !selectedQuota) return;
    var account = null;
    for (var i = 0; i < state.accounts.length; i++) {
      if (state.accounts[i].auth_index === selectedQuota.authIndex) {
        account = state.accounts[i];
        break;
      }
    }
    if (!account) {
      var msg = "账号已不存在，请关闭后刷新列表。";
      setQuotaStatus(msg, "error");
      if (el.quotaError) {
        el.quotaError.textContent = msg;
        el.quotaError.hidden = false;
      }
      return;
    }
    openQuota(account, true);
  }

  /* ---- import ---- */

  async function importKeys() {
    if (busy || !secureContext) return;
    var parsed = parseKeysInput(el.keysInput ? el.keysInput.value : "");
    if (parsed.keys.length === 0) {
      var noKeyMsg = parsed.invalid > 0
        ? "没有可导入的有效 API key（无效 " + parsed.invalid + " 个）。"
        : "请粘贴至少一个 API key。";
      setImportStatus(noKeyMsg, "error");
      return;
    }
    if (parsed.keys.length > MAX_IMPORT_KEYS) {
      setImportStatus("一次最多导入 " + MAX_IMPORT_KEYS + " 个 API key。", "error");
      return;
    }
    var mode = el.keysMode && MODES.indexOf(el.keysMode.value) >= 0 ? el.keysMode.value : "chat";
    var label = String((el.keysLabel && el.keysLabel.value) || "").trim();
    if (label.length > MAX_LABEL_LENGTH) {
      setImportStatus("备注过长（最多 200 个字符）。", "error");
      return;
    }
    var body = { keys: parsed.keys, mode: mode };
    if (label) {
      body.label = label;
    }
    setStatus("正在导入 API key…", "info");
    setImportStatus("正在提交…", "info");
    setBusy(true);
    try {
      var response = await managementFetch(endpoints.keysUrl, buildManagementRequest(currentKey(), {
        method: "POST",
        body: JSON.stringify(body)
      }));
      if (!response.ok) {
        var err = new Error(await failureMessage(response));
        err.status = response.status;
        throw err;
      }
      var text = await response.text();
      var payload = {};
      if (text) {
        try {
          payload = JSON.parse(text);
        } catch (_) {
          throw new Error("导入结果响应格式无效。");
        }
      }
      var summary = formatImportSummary(payload, parsed);
      var refreshError = "";
      try {
        await fetchAccounts();
      } catch (refreshErr) {
        if (isStaleOrUnauthorized(refreshErr)) return;
        refreshError = (refreshErr && refreshErr.message) || "刷新账号列表失败。";
      }
      var message = summary.message + "。";
      if (refreshError) {
        message += " " + refreshError;
      }
      if (summary.failed > 0) {
        setStatus(message, summary.level);
        setImportStatus(message, summary.level);
      } else {
        if (el.keysInput) el.keysInput.value = "";
        setImportStatus("", "");
        closeImportModal();
        setStatus(message, refreshError ? "warn" : summary.level);
      }
    } catch (error) {
      if (isStaleOrUnauthorized(error)) return;
      var msg = (error && error.message) || "导入 API key 失败。";
      setStatus(msg, "error");
      setImportStatus(msg, "error");
    } finally {
      setBusy(false);
      syncSelects();
    }
  }

  /* ---- device sign-in ---- */

  async function startLogin() {
    if (busy || !secureContext || !currentKey()) return;
    var mode = el.loginMode && MODES.indexOf(el.loginMode.value) >= 0 ? el.loginMode.value : "chat";
    stopLoginTimer();
    setSigninStatus("", "");
    setStatus("正在生成登录验证码…", "info");
    setBusy(true);
    try {
      var response = await managementFetch(endpoints.loginUrl, buildManagementRequest(currentKey(), {
        method: "POST",
        body: JSON.stringify({ mode: mode })
      }));
      if (!response.ok) {
        var err = new Error(await failureMessage(response));
        err.status = response.status;
        throw err;
      }
      var text = await response.text();
      var payload;
      try {
        payload = JSON.parse(text);
      } catch (_) {
        throw new Error("登录响应格式无效。");
      }
      var view = normalizeLoginView(payload);
      if (view.state === "pending" && !view.id) {
        view.state = "failed";
        view.message = "登录响应缺少会话标识。";
      }
      loginState = view;
      renderLogin();
      if (view.state === "pending") {
        setStatus("等待确认登录…", "info");
        scheduleLoginPoll();
      } else {
        var failedMsg = view.message || "无法开始登录。";
        setSigninStatus(failedMsg, "error");
        setStatus(failedMsg, "error");
      }
    } catch (error) {
      if (isStaleOrUnauthorized(error)) return;
      loginState = null;
      renderLogin();
      var msg = (error && error.message) || "无法开始 OpenDesign 登录。";
      setSigninStatus(msg, "error");
      setStatus(msg, "error");
    } finally {
      setBusy(false);
      renderLogin();
      syncSelects();
    }
  }

  function scheduleLoginPoll() {
    stopLoginTimer();
    if (!loginState || loginState.state !== "pending" || !loginState.id) return;
    var delay = Math.max(1, loginState.interval_seconds || 1) * 1000;
    if (win && typeof win.setTimeout === "function") {
      loginTimer = win.setTimeout(function () {
        loginTimer = null;
        pollLogin(false);
      }, delay);
    } else {
      loginTimer = setTimeout(function () {
        loginTimer = null;
        pollLogin(false);
      }, delay);
    }
  }

  async function finishApprovedLogin() {
    resetSignInView();
    closeModal();
    renderLogin();
    var refreshMsg = "";
    try {
      await fetchAccounts();
    } catch (refreshErr) {
      if (isStaleOrUnauthorized(refreshErr)) return;
      refreshMsg = (refreshErr && refreshErr.message) || "刷新账号列表失败。";
    }
    setStatus(refreshMsg ? "登录成功，但刷新账号列表失败：" + refreshMsg : "登录成功，账号已写入 CPA。", refreshMsg ? "warn" : "ok");
  }

  async function pollLogin(manual) {
    if (!loginState || loginState.state !== "pending" || !loginState.id) return;
    if (loginPollInFlight) return;
    if (busy) {
      scheduleLoginPoll();
      return;
    }
    var id = loginState.id;
    var previousInterval = loginState.interval_seconds;
    var ticket = generation;
    stopLoginTimer();
    loginPollInFlight = true;
    if (el.loginRefresh) el.loginRefresh.disabled = true;
    if (manual) setSigninStatus("", "");
    try {
      var url = endpoints.loginStatusUrl + "?id=" + encodeURIComponent(id);
      var response = await managementFetch(url, buildManagementRequest(currentKey(), { method: "GET" }));
      if (!response.ok) {
        var err = new Error(await failureMessage(response));
        err.status = response.status;
        throw err;
      }
      var text = await response.text();
      var payload;
      try {
        payload = JSON.parse(text);
      } catch (_) {
        throw new Error("登录状态响应格式无效。");
      }
      if (ticket !== generation || !loginState || loginState.id !== id || loginState.state !== "pending") return;
      var view = normalizeLoginView(payload);
      if (!view.id) view.id = id;
      if (view.state === "pending" && !(isPlainObject(payload) && typeof payload.interval_seconds === "number" && payload.interval_seconds > 0) && previousInterval > 0) {
        view.interval_seconds = previousInterval;
      }
      if (view.state === "approved") {
        await finishApprovedLogin();
        return;
      }
      loginState = view;
      renderLogin();
      if (view.state === "pending") {
        setSigninStatus("", "");
        setStatus("等待确认登录…", "info");
        scheduleLoginPoll();
      } else {
        var level = view.state === "cancelled" ? "info" : "error";
        var message = view.state === "cancelled"
          ? (view.message || "登录已取消。")
          : (view.message || (view.state === "expired" ? "登录已过期，请重新开始。" : "登录失败，请重新开始。"));
        setStatus(message, level);
      }
    } catch (error) {
      if (isStaleOrUnauthorized(error)) return;
      if (!loginState || loginState.id !== id) return;
      var msg = (error && error.message) || "查询登录状态失败。";
      setSigninStatus(msg, "error");
      setStatus(msg, "error");
      // The plugin stores the account only when polled, so keep polling after a failure.
      scheduleLoginPoll();
    } finally {
      loginPollInFlight = false;
      if (loginState && loginState.id === id) {
        renderLogin();
      }
      syncSelects();
    }
  }

  async function cancelLogin() {
    if (busy || !secureContext || !loginState || loginState.state !== "pending") return;
    var id = loginState.id;
    var ticket = generation;
    stopLoginTimer();
    setSigninStatus("", "");
    setStatus("正在取消登录…", "info");
    setBusy(true);
    try {
      var response = await managementFetch(endpoints.loginCancelUrl, buildManagementRequest(currentKey(), {
        method: "POST",
        body: JSON.stringify({ id: id })
      }));
      if (!response.ok) {
        var err = new Error(await failureMessage(response));
        err.status = response.status;
        throw err;
      }
      var text = await response.text();
      var payload;
      try {
        payload = JSON.parse(text);
      } catch (_) {
        throw new Error("取消登录响应格式无效。");
      }
      if (ticket !== generation || !loginState || loginState.id !== id) return;
      var view = normalizeLoginView(payload);
      if (!view.id) view.id = id;
      if (view.state === "approved") {
        await finishApprovedLogin();
        return;
      }
      loginState = view;
      renderLogin();
      setStatus(view.state === "cancelled" ? "已取消登录。" : (view.message || "登录状态已更新。"), "info");
    } catch (error) {
      if (isStaleOrUnauthorized(error)) return;
      var msg = (error && error.message) || "取消登录失败。";
      setSigninStatus(msg, "error");
      setStatus(msg, "error");
    } finally {
      setBusy(false);
      scheduleLoginPoll();
      renderLogin();
      syncSelects();
    }
  }

  /* ---- tabs ---- */

  function selectTab(tab) {
    var names = ["accounts", "settings"];
    if (names.indexOf(tab) < 0) tab = "accounts";
    names.forEach(function (name) {
      var page = byId("page-" + name);
      if (page) page.hidden = name !== tab;
    });
    var buttons = doc.querySelectorAll("[data-tab]");
    for (var i = 0; i < buttons.length; i++) {
      var button = buttons[i];
      var selected = button.getAttribute("data-tab") === tab;
      button.classList.toggle("is-active", selected);
      button.setAttribute("aria-selected", String(selected));
      if (selected) {
        button.setAttribute("aria-current", "page");
        button.tabIndex = 0;
      } else {
        button.removeAttribute("aria-current");
        button.tabIndex = -1;
      }
    }
    activeTab = tab;
    var mainContent = byId("main-content");
    if (mainContent) mainContent.scrollTop = 0;
    syncSelects();
  }

  /* ---- event wiring ---- */

  if (el.authForm) {
    el.authForm.addEventListener("submit", function (event) {
      if (event && event.preventDefault) event.preventDefault();
      authenticate(
        el.mgmtKey ? el.mgmtKey.value : "",
        el.rememberLogin ? !!el.rememberLogin.checked : false,
        false,
        null
      );
    });
  }

  if (el.toggleKeyVisibility) {
    el.toggleKeyVisibility.addEventListener("click", function () {
      if (busy || !secureContext || !el.mgmtKey) return;
      var visible = el.mgmtKey.type === "password";
      el.mgmtKey.type = visible ? "text" : "password";
      el.toggleKeyVisibility.setAttribute("aria-label", visible ? "隐藏密钥" : "显示密钥");
      el.toggleKeyVisibility.setAttribute("aria-pressed", String(visible));
      el.toggleKeyVisibility.title = visible ? "隐藏密钥" : "显示密钥";
    });
  }

  if (el.importForm) {
    el.importForm.addEventListener("submit", function (event) {
      if (event && event.preventDefault) event.preventDefault();
      importKeys();
    });
  }

  if (el.reloadBtn) {
    el.reloadBtn.addEventListener("click", function () { refreshAccounts(); });
  }
  [el.keysImport, el.emptyImport].forEach(function (button) {
    if (!button) return;
    button.addEventListener("click", function () { openImportModal(); });
  });
  [el.loginOpen, el.emptyLogin].forEach(function (button) {
    if (!button) return;
    button.addEventListener("click", function () { openSignInModal(); });
  });

  var tabNames = ["accounts", "settings"];
  tabNames.forEach(function (tab, index) {
    var tabButton = doc.querySelector("[data-tab='" + tab + "']");
    if (!tabButton) return;
    tabButton.addEventListener("click", function () {
      if (busy || !secureContext || tab === activeTab) return;
      selectTab(tab);
    });
    tabButton.addEventListener("keydown", function (event) {
      if (!event || ["ArrowLeft", "ArrowRight", "Home", "End"].indexOf(event.key) < 0 || busy || !secureContext) return;
      if (event.preventDefault) event.preventDefault();
      var next;
      if (event.key === "Home") next = 0;
      else if (event.key === "End") next = tabNames.length - 1;
      else next = (index + (event.key === "ArrowRight" ? 1 : -1) + tabNames.length) % tabNames.length;
      var nextButton = doc.querySelector("[data-tab='" + tabNames[next] + "']");
      if (nextButton) {
        if (typeof nextButton.click === "function") nextButton.click();
        else nextButton.dispatchEvent && nextButton.dispatchEvent({ type: "click" });
        focusNode(nextButton);
      }
    });
  });

  if (el.logoutBtn) {
    el.logoutBtn.addEventListener("click", function () {
      if (busy || !secureContext) return;
      disconnect("");
      setBusy(false);
      syncSelects();
    });
  }

  if (el.restoreRetry) {
    el.restoreRetry.addEventListener("click", function () {
      if (busy || !secureContext || !restored) return;
      authenticate(restored.key, restored.persistent, true, restored);
    });
  }
  if (el.restoreForget) {
    el.restoreForget.addEventListener("click", function () {
      if (busy) return;
      disconnect("");
      setBusy(false);
      syncSelects();
    });
  }

  if (el.loginStart) {
    el.loginStart.addEventListener("click", function () { startLogin(); });
  }
  if (el.loginRefresh) {
    el.loginRefresh.addEventListener("click", function () { pollLogin(true); });
  }
  if (el.loginCancel) {
    el.loginCancel.addEventListener("click", function () { cancelLogin(); });
  }

  if (el.quotaRefresh) {
    el.quotaRefresh.addEventListener("click", function () { refreshSelectedQuota(); });
  }
  if (el.deleteConfirm) {
    el.deleteConfirm.addEventListener("click", function () { confirmDelete(); });
  }

  [el.importClose, el.importCancel].forEach(function (button) {
    if (!button) return;
    button.addEventListener("click", function () {
      if (!busy) closeImportModal();
    });
  });
  [el.quotaClose, el.quotaCloseFooter].forEach(function (button) {
    if (!button) return;
    button.addEventListener("click", function () {
      if (!busy) closeQuotaModal();
    });
  });
  [el.signinClose, el.signinDismiss].forEach(function (button) {
    if (!button) return;
    button.addEventListener("click", function () {
      if (!busy) closeSignInModal();
    });
  });
  [el.deleteClose, el.deleteCancel].forEach(function (button) {
    if (!button) return;
    button.addEventListener("click", function () {
      if (!busy) closeDeleteModal();
    });
  });

  if (el.accountsSearch) el.accountsSearch.addEventListener("input", renderAccounts);
  if (el.accountsStatusFilter) el.accountsStatusFilter.addEventListener("change", renderAccounts);
  if (el.accountsModeFilter) el.accountsModeFilter.addEventListener("change", renderAccounts);

  [el.importModal, el.quotaModal, el.signinModal, el.deleteModal].forEach(function (modal) {
    if (!modal) return;
    modal.addEventListener("click", function (event) {
      if (busy) return;
      var target = event && event.target;
      // A stray click next to the dialog must not cancel a sign-in in progress.
      if (modal === el.signinModal && loginState && loginState.state === "pending") return;
      if (target && target.getAttribute && target.getAttribute("data-modal-overlay")) {
        requestCloseModal();
      }
    });
  });

  doc.addEventListener("keydown", function (event) {
    if (!activeModal || !event || event.defaultPrevented || busy) return;
    if (event.key === "Escape") {
      if (event.preventDefault) event.preventDefault();
      requestCloseModal();
      return;
    }
    if (event.key !== "Tab") return;
    var controls = visibleFocusables(activeModal);
    if (!controls.length) return;
    var first = controls[0];
    var last = controls[controls.length - 1];
    var active = doc.activeElement;
    var inside = active && activeModal.contains && activeModal.contains(active);
    if (event.shiftKey && (active === first || !inside)) {
      if (event.preventDefault) event.preventDefault();
      focusNode(last);
    } else if (!event.shiftKey && active === last) {
      if (event.preventDefault) event.preventDefault();
      focusNode(first);
    }
  });

  applySecurityGate();

  if (secureContext) {
    restored = credentials.read();
    if (restored) {
      if (el.rememberLogin) el.rememberLogin.checked = restored.persistent;
      authenticate(restored.key, restored.persistent, true, restored);
    }
  }

  return { state: state, endpoints: endpoints };
}

/* -------------------------------------------------------------------- exports */

var api = {
  PLUGIN_ID: PLUGIN_ID,
  LEGACY_STORAGE_KEY: LEGACY_STORAGE_KEY,
  MODES: MODES,
  THEME_TOKENS: THEME_TOKENS,
  deriveEndpoints: deriveEndpoints,
  storageNamespace: storageNamespace,
  isSecureUiContext: isSecureUiContext,
  isSafeHttpUrl: isSafeHttpUrl,
  parseKeysInput: parseKeysInput,
  formatImportSummary: formatImportSummary,
  normalizeAccountsPayload: normalizeAccountsPayload,
  normalizeQuotaPayload: normalizeQuotaPayload,
  normalizeLoginView: normalizeLoginView,
  formatModeLabel: formatModeLabel,
  formatBucketLabel: formatBucketLabel,
  formatPercent: formatPercent,
  formatBalance: formatBalance,
  formatResetTime: formatResetTime,
  describeHttpFailure: describeHttpFailure,
  buildManagementRequest: buildManagementRequest,
  resolveAppliedTheme: resolveAppliedTheme,
  readParentTheme: readParentTheme,
  collectThemeTokens: collectThemeTokens,
  applyThemeToRoot: applyThemeToRoot,
  initTheme: initTheme,
  createSelectController: createSelectController,
  managementCredentials: managementCredentials,
  initApp: function (win, doc) {
    initTheme(win, doc);
    return initUi(win, doc);
  }
};

if (typeof module !== "undefined" && module.exports) {
  module.exports = api;
}

if (typeof window !== "undefined" && typeof document !== "undefined" && typeof document.getElementById === "function") {
  initTheme(window, document);
  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", function () {
      initUi(window, document);
    });
  } else {
    initUi(window, document);
  }
}
