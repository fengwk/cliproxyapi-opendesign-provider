"use strict";

/*
 * Node built-in tests for the OpenDesign dependency-free UI.
 * Run with: node --test internal/web/ui.test.cjs
 *
 * Pure helpers are required directly from ui.js; full management flows run
 * against a minimal fake DOM and a scripted CPA/plugin backend.
 */

const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");

const ui = require("./ui.js");
const DIR = __dirname;
const readAsset = (name) => fs.readFileSync(path.join(DIR, name), "utf8");

const PLUGIN_ID = "cliproxyapi-opendesign-provider";
const BASE_LOCATION = {
  protocol: "https:",
  hostname: "cpa.example.com",
  pathname: "/v0/resource/plugins/cliproxyapi-opendesign-provider/ui"
};
const ROOT_NAMESPACE = PLUGIN_ID + ".management-key:/v0/management/plugins/cliproxyapi-opendesign-provider/accounts";
const PREFIX_NAMESPACE = PLUGIN_ID + ".management-key:/gateway/cpa/v0/management/plugins/cliproxyapi-opendesign-provider/accounts";

/* ---------------------------------------------------------------- pure helpers */

test("deriveEndpoints keeps a reverse-proxy prefix and maps all routes", () => {
  const endpoints = ui.deriveEndpoints({
    pathname: "/gateway/cpa/v0/resource/plugins/cliproxyapi-opendesign-provider/ui"
  });
  assert.equal(endpoints.prefix, "/gateway/cpa");
  const base = "/gateway/cpa/v0/management/plugins/cliproxyapi-opendesign-provider";
  assert.equal(endpoints.accountsUrl, base + "/accounts");
  assert.equal(endpoints.keysUrl, base + "/keys");
  assert.equal(endpoints.loginUrl, base + "/accounts/login");
  assert.equal(endpoints.loginStatusUrl, base + "/accounts/login/status");
  assert.equal(endpoints.loginCancelUrl, base + "/accounts/login/cancel");
  assert.equal(endpoints.refreshModelsUrl, base + "/accounts/refresh-models");
  assert.equal(endpoints.signoutUrl, base + "/accounts/signout");
  assert.equal(endpoints.quotaUrl, base + "/accounts/quota");
  assert.equal(endpoints.credentialsUrl, "/gateway/cpa/v0/management/auth-files");
  assert.equal(endpoints.statusUrl, "/gateway/cpa/v0/management/auth-files/status");
  assert.equal(ui.storageNamespace(endpoints), PREFIX_NAMESPACE);
});

test("deriveEndpoints works at the origin root and unknown paths", () => {
  const root = ui.deriveEndpoints({ pathname: "/v0/resource/plugins/cliproxyapi-opendesign-provider/ui" });
  assert.equal(root.prefix, "");
  assert.equal(root.accountsUrl, "/v0/management/plugins/cliproxyapi-opendesign-provider/accounts");
  assert.equal(ui.storageNamespace(root), ROOT_NAMESPACE);
  const fallback = ui.deriveEndpoints({ pathname: "/some/stub" });
  assert.equal(fallback.accountsUrl, "/v0/management/plugins/cliproxyapi-opendesign-provider/accounts");
});

test("plaintext HTTP is only allowed on loopback", () => {
  assert.equal(ui.isSecureUiContext({ protocol: "https:", hostname: "cpa.example.com" }), true);
  assert.equal(ui.isSecureUiContext({ protocol: "http:", hostname: "localhost" }), true);
  assert.equal(ui.isSecureUiContext({ protocol: "http:", hostname: "127.0.0.1" }), true);
  assert.equal(ui.isSecureUiContext({ protocol: "http:", hostname: "[::1]" }), true);
  assert.equal(ui.isSecureUiContext({ protocol: "http:", hostname: "cpa.example.com" }), false);
  assert.equal(ui.isSecureUiContext({ protocol: "file:", hostname: "" }), false);
});

test("parseKeysInput splits lines, trims, dedupes and rejects whitespace/control", () => {
  const parsed = ui.parseKeysInput("sk-amr-a\n  sk-amr-b  \n\nsk-amr-a\nbad key\nsk-amr-\u0001x\n");
  assert.deepEqual(parsed.keys, ["sk-amr-a", "sk-amr-b"]);
  assert.equal(parsed.duplicates, 1);
  assert.equal(parsed.invalid, 2);
  assert.equal(parsed.empty, 2);
  assert.deepEqual(ui.parseKeysInput(undefined), { keys: [], invalid: 0, duplicates: 0, empty: 1 });
});

test("formatImportSummary combines server and client counts and keeps failed visible", () => {
  const summary = ui.formatImportSummary(
    { imported: 1, duplicates: 2, invalid: 1, failed: 1 },
    { duplicates: 1, invalid: 2 }
  );
  assert.equal(summary.imported, 1);
  assert.equal(summary.duplicates, 3);
  assert.equal(summary.invalid, 3);
  assert.equal(summary.failed, 1);
  assert.equal(summary.message, "导入 1 个，重复 3 个，无效 3 个，失败 1 个");
  assert.equal(summary.level, "warn");

  const clean = ui.formatImportSummary({ imported: 2, duplicates: 0, invalid: 0, failed: 0 }, { duplicates: 0, invalid: 0 });
  assert.equal(clean.message, "导入 2 个，重复 0 个，无效 0 个");
  assert.equal(clean.level, "ok");
  assert.equal(ui.formatImportSummary({ imported: 0, failed: 2 }, null).level, "error");
});

test("normalizeAccountsPayload drops malformed rows and clamps fields", () => {
  const accounts = ui.normalizeAccountsPayload({
    accounts: [
      null,
      { auth_index: "", name: "x.json" },
      {
        auth_index: "idx-1",
        name: "opendesign-u.json",
        label: "Work",
        mode: "responses",
        mode_valid: true,
        provider: "codex",
        disabled: false,
        signed_in: true,
        model_count: "3",
        model_revision: 2,
        email: "u@example.com"
      },
      { auth_index: "idx-2", name: "opendesign-key.json", mode: "bogus", mode_valid: true, model_count: -1 }
    ]
  });
  assert.equal(accounts.length, 2);
  assert.equal(accounts[0].mode, "responses");
  assert.equal(accounts[0].model_count, 3);
  assert.equal(accounts[0].model_revision, 2);
  assert.equal(accounts[1].mode, "");
  assert.equal(accounts[1].mode_valid, false);
  assert.equal(accounts[1].model_count, 0);
  assert.deepEqual(ui.normalizeAccountsPayload(null), []);
});

test("normalizeQuotaPayload keeps only known windows and never fabricates values", () => {
  const quota = ui.normalizeQuotaPayload({
    ok: true,
    stale: true,
    workspace_id: "ws",
    workspace_name: "Personal",
    quota: {
      subscription: { plan: "Pro" },
      summary: [{ key: "balance", value: 12.5, currency: "USD", format: "currency" }],
      groups: [{
        buckets: [
          { window: "5h", remainingFraction: 0.9, resetTime: "2026-01-01T05:00:00Z" },
          { window: "7d", remainingFraction: 0.8 },
          { window: "monthly", remainingFraction: 0.5 },
          { window: "5h", remainingFraction: "bad" }
        ]
      }]
    }
  });
  assert.equal(quota.ok, true);
  assert.equal(quota.stale, true);
  assert.equal(quota.plan, "Pro");
  assert.equal(quota.balance, "12.5 USD");
  assert.equal(quota.buckets.length, 2);
  assert.equal(quota.buckets[0].label, "5 小时");
  assert.equal(quota.buckets[0].percent, "90%");
  assert.equal(quota.buckets[0].fraction, 0.9);
  assert.match(quota.buckets[0].resetTime, /^\d{2}-\d{2} \d{2}:\d{2}$/);
  assert.equal(quota.buckets[1].label, "7 天");
  assert.equal(quota.buckets[1].percent, "80%");
  assert.equal(quota.buckets[1].resetTime, "");
  assert.ok(quota.note.length > 0);

  const empty = ui.normalizeQuotaPayload({ ok: false, error_code: "not_signed_in", error_message: "未登录" });
  assert.equal(empty.ok, false);
  assert.equal(empty.errorMessage, "未登录");
  assert.equal(empty.buckets.length, 0);
  assert.equal(empty.balance, "");
  assert.equal(empty.plan, "");
  assert.equal(ui.formatPercent(1.7), "100%");
  assert.equal(ui.formatPercent(-1), "0%");
  assert.equal(ui.formatPercent(undefined), "—");
  assert.equal(ui.formatBalance([{ key: "other", value: 1 }]), "");
});

test("normalizeLoginView validates state, URLs and the server polling interval", () => {
  const view = ui.normalizeLoginView({
    id: "login-1",
    state: "pending",
    activation_url: "https://open-design.ai/device?code=ABCD",
    user_code: "ABCD",
    interval_seconds: 99,
    expires_at: "2026-01-01T00:10:00Z"
  });
  assert.equal(view.state, "pending");
  assert.equal(view.activation_url, "https://open-design.ai/device?code=ABCD");
  assert.equal(view.interval_seconds, 30);
  assert.equal(ui.normalizeLoginView({ state: "pending", interval_seconds: 5 }).interval_seconds, 5);
  assert.equal(ui.normalizeLoginView({ state: "pending", interval_seconds: 0 }).interval_seconds, 1);
  assert.equal(ui.normalizeLoginView({ state: "bogus" }).state, "failed");
  assert.equal(ui.normalizeLoginView({ state: "pending", activation_url: "javascript:alert(1)" }).activation_url, "");
  assert.equal(ui.isSafeHttpUrl("javascript:alert(1)"), false);
  assert.equal(ui.isSafeHttpUrl("https://open-design.ai"), true);
});

test("describeHttpFailure distinguishes 401, 403 and server failures", () => {
  assert.match(ui.describeHttpFailure(401), /无效或已过期/);
  assert.match(ui.describeHttpFailure(403), /远程管理|网络\/IP/);
  assert.equal(ui.describeHttpFailure(403).includes("无效"), false);
  assert.match(ui.describeHttpFailure(500), /500/);
  assert.match(ui.describeHttpFailure(0), /无法连接/);
});

/* ------------------------------------------------------------------ theming */

test("resolveAppliedTheme mirrors parent theme or falls back to system dark/white", () => {
  assert.equal(ui.resolveAppliedTheme("dark", false), "dark");
  assert.equal(ui.resolveAppliedTheme("white", true), "white");
  assert.equal(ui.resolveAppliedTheme("light", true), "light");
  assert.equal(ui.resolveAppliedTheme(null, true), "dark");
  assert.equal(ui.resolveAppliedTheme(null, false), "white");
  assert.equal(ui.resolveAppliedTheme(undefined, false), "white");
  assert.equal(ui.resolveAppliedTheme("custom-unknown", false), "white");
});

test("readParentTheme reads data-theme from same-origin parent", () => {
  assert.equal(ui.readParentTheme(null), null);
  const parentDark = { document: { documentElement: { getAttribute: (attr) => (attr === "data-theme" ? "dark" : null) } } };
  assert.equal(ui.readParentTheme(parentDark), "dark");
  const parentWhite = { document: { documentElement: { getAttribute: (attr) => (attr === "data-theme" ? "white" : null) } } };
  assert.equal(ui.readParentTheme(parentWhite), "white");
  const parentDefault = { document: { documentElement: { getAttribute: () => null } } };
  assert.equal(ui.readParentTheme(parentDefault), "light");
  const crossOrigin = {
    get document() {
      throw new Error("Blocked by cross-origin policy");
    }
  };
  assert.equal(ui.readParentTheme(crossOrigin), null);
});

test("collectThemeTokens extracts only whitelisted properties", () => {
  const read = (name) => {
    if (name === "--bg-primary") return "  #123456  ";
    if (name === "--danger-color") return "#ff0000";
    if (name === "--evil-secret") return "secret";
    return "";
  };
  const tokens = ui.collectThemeTokens(read);
  assert.equal(tokens["--bg-primary"], "#123456");
  assert.equal(tokens["--danger-color"], "#ff0000");
  assert.equal(tokens["--evil-secret"], undefined);
});

test("applyThemeToRoot sets the resolved theme and copies whitelisted host tokens", () => {
  const root = {
    attributes: {},
    style: {
      values: {},
      setProperty(name, value) { this.values[name] = value; },
      removeProperty(name) { delete this.values[name]; }
    },
    setAttribute(name, value) { this.attributes[name] = value; }
  };
  const hostElement = {};
  const hostWindow = {
    document: { documentElement: hostElement }
  };
  const fakeWindow = {
    getComputedStyle(element) {
      assert.equal(element, hostElement);
      return {
        getPropertyValue(name) {
          if (name === "--bg-primary") return "#000000";
          if (name === "--text-primary") return "#ffffff";
          if (name === "--evil") return "no";
          return "";
        }
      };
    }
  };
  ui.applyThemeToRoot(root, "dark", hostWindow, fakeWindow);
  assert.equal(root.attributes["data-theme"], "dark");
  assert.equal(root.style.values["--bg-primary"], "#000000");
  assert.equal(root.style.values["--text-primary"], "#ffffff");
  assert.equal(root.style.values["--evil"], undefined);
});

/* -------------------------------------------------------- credentials helper */

test("managementCredentials remembers only opted-in keys in its own namespace", () => {
  const local = new Map();
  const session = new Map();
  const win = makeStorageWindow(local, session);
  const credentials = ui.managementCredentials(win, ROOT_NAMESPACE);

  assert.equal(credentials.read(), null);
  const remembered = credentials.save("mgmt-key-1", true);
  assert.equal(remembered.mode, "已记住管理登录");
  assert.equal(remembered.warning, "");
  assert.equal(local.get(ROOT_NAMESPACE), "mgmt-key-1");
  assert.equal(session.has(ROOT_NAMESPACE), false);
  assert.deepEqual(credentials.read(), { key: "mgmt-key-1", persistent: true, legacy: false });

  const sessionOnly = credentials.save("mgmt-key-2", false);
  assert.equal(sessionOnly.mode, "仅当前标签页会话");
  assert.equal(sessionOnly.warning, "");
  assert.equal(local.has(ROOT_NAMESPACE), false);
  assert.equal(session.get(ROOT_NAMESPACE), "mgmt-key-2");
  assert.deepEqual(credentials.read(), { key: "mgmt-key-2", persistent: false, legacy: false });
});

test("managementCredentials falls back to session then memory with visible warnings", () => {
  const local = new Map();
  const session = new Map();
  const win = makeStorageWindow(local, session, { localUnavailable: true });
  const credentials = ui.managementCredentials(win, ROOT_NAMESPACE);
  const fallback = credentials.save("mgmt-key", true);
  assert.equal(fallback.mode, "仅当前标签页会话");
  assert.match(fallback.warning, /本地存储不可用/);
  assert.equal(session.get(ROOT_NAMESPACE), "mgmt-key");
  assert.equal(local.has(ROOT_NAMESPACE), false);

  const blockedWin = makeStorageWindow(local, session, { localUnavailable: true, sessionUnavailable: true });
  const memoryOnly = ui.managementCredentials(blockedWin, ROOT_NAMESPACE);
  const memory = memoryOnly.save("mgmt-key", false);
  assert.equal(memory.mode, "仅当前页面内存");
  assert.match(memory.warning, /浏览器存储不可用/);
  assert.equal(memoryOnly.read(), null);
});

test("managementCredentials isolates proxy prefixes and never reads unrelated keys", () => {
  const local = new Map([
    ["other-plugin.management-key", "other"],
    ["management-key", "host"],
    [PREFIX_NAMESPACE, "prefixed"]
  ]);
  const session = new Map();
  const win = makeStorageWindow(local, session);
  const rootCredentials = ui.managementCredentials(win, ROOT_NAMESPACE);
  const prefixedCredentials = ui.managementCredentials(win, PREFIX_NAMESPACE);
  assert.equal(rootCredentials.read(), null);
  assert.deepEqual(prefixedCredentials.read(), { key: "prefixed", persistent: true, legacy: false });

  prefixedCredentials.clear();
  assert.equal(prefixedCredentials.read(), null);
  assert.equal(local.get("other-plugin.management-key"), "other");
  assert.equal(local.get("management-key"), "host");
  // clear() also removes this plugin's legacy key, not any unrelated key.
  assert.equal(session.has(PLUGIN_ID + ".management-key"), false);
  assert.equal(session.has(PREFIX_NAMESPACE), false);
});

test("managementCredentials migrates and clears only this plugin's legacy session key", () => {
  const local = new Map();
  const session = new Map([[PLUGIN_ID + ".management-key", "legacy-key"]]);
  const win = makeStorageWindow(local, session);
  const credentials = ui.managementCredentials(win, ROOT_NAMESPACE);
  assert.deepEqual(credentials.read(), { key: "legacy-key", persistent: false, legacy: true });
  const saved = credentials.save("legacy-key", false);
  assert.equal(saved.mode, "仅当前标签页会话");
  assert.equal(session.get(ROOT_NAMESPACE), "legacy-key");
  assert.equal(session.has(PLUGIN_ID + ".management-key"), false);
  session.set(PLUGIN_ID + ".management-key", "legacy-key");
  credentials.clear();
  assert.equal(session.has(ROOT_NAMESPACE), false);
  assert.equal(session.has(PLUGIN_ID + ".management-key"), false);
});

/* ------------------------------------------------------ static asset checks */

test("ui.html is CSP-safe, uses the shared CPA markup and has no inline assets", () => {
  const html = readAsset("ui.html");
  assert.equal(/<style[\s>]/i.test(html), false, "no inline <style> block");
  assert.equal(/\sstyle\s*=/i.test(html), false, "no inline style attribute");
  assert.equal(/\son[a-z]+\s*=/i.test(html), false, "no inline event handler");
  assert.equal(/<script(?![^>]*\ssrc=)/i.test(html), false, "scripts must have a src (no inline JS)");
  assert.equal(html.includes('href="./ui.css"'), true);
  assert.equal(html.includes('src="./ui.js" defer'), true);
  assert.equal(/https?:\/\//.test(html), false, "no external resource URLs in HTML");
  assert.match(html, /type="password"[^>]*autocomplete="off"/);
  assert.match(html, /rel="noopener noreferrer"/);
  assert.ok(html.includes("<title>OpenDesign · 账号管理</title>"));
  assert.ok(html.includes('class="brand-mark" aria-hidden="true">OD</span>'));
  assert.ok(html.includes("记住登录（仅限可信设备）"));
  assert.ok(html.includes("退出 OpenDesign 账号") === false, "account row copy is built by ui.js");
  assert.ok(html.includes("退出管理登录"));
  assert.ok(html.includes('data-tab="accounts"'));
  assert.ok(html.includes('data-tab="settings"'));
  assert.equal(html.includes("手动模型"), false);
  for (const id of ["mgmt-key", "keys-input"]) {
    const controls = html.match(new RegExp(`<(?:input|textarea)\\b[^>]*\\bid=["']${id}["'][^>]*>`, "gi"));
    assert.equal(controls && controls.length, 1, `expected one sensitive control: ${id}`);
    assert.doesNotMatch(controls[0], /\sname(?:\s|=|\/?>)/i, `${id} must not have a name attribute`);
  }
});

test("ui.css uses the shared neutral tokens and has no external resources", () => {
  const css = readAsset("ui.css");
  assert.ok(css.includes("OpenDesign"));
  assert.equal(/@import|url\s*\(\s*['"]?https?:/i.test(css), false);
  assert.equal(/\sstyle\s*=/.test(css), false);
  for (const token of ["--bg-primary", "--text-primary", "--action-primary-bg", "--radius-lg"]) {
    assert.ok(css.includes(token), "missing token " + token);
  }
  for (const selector of [
    ".btn", ".btn-primary", ".btn-secondary", ".btn-danger-outline",
    ".cpa-select-trigger", ".table-wrap", ".stat-grid", ".filter-bar",
    ".modal-root", ".modal-overlay", ".alert-error", ".status.warn"
  ]) {
    assert.ok(css.includes(selector), "missing selector " + selector);
  }
  assert.ok(css.includes('[data-embedded="true"] .app-header'));
  assert.ok(css.includes("@media (max-width: 640px), (pointer: coarse)"));
});

test("ui.js contains no HTML injection, eval, logging or external-request primitives", () => {
  const source = readAsset("ui.js");
  for (const forbidden of [
    "document.cookie",
    "indexedDB",
    "innerHTML",
    "outerHTML",
    "insertAdjacentHTML",
    "document.write",
    "eval(",
    "new Function",
    "console."
  ]) {
    assert.equal(source.includes(forbidden), false, "ui.js must not reference " + forbidden);
  }
  assert.equal(/https?:\/\//.test(source), false, "ui.js must not contain absolute URLs");
  assert.equal(source.includes('credentials: "omit"'), true);
  assert.equal(source.includes('cache: "no-store"'), true);
  assert.equal(/setAttribute\(\s*["']style["']/.test(source), false, "no inline style attribute writes");
  assert.equal(/\.cssText\b/.test(source), false, "no cssText writes");
  // Browser storage is only referenced inside the verified-credential helper.
  const credentialsStart = source.indexOf("function managementCredentials");
  const uiCoreStart = source.indexOf("/* ------------------------------------------------------------------ UI core */");
  assert.ok(credentialsStart > 0 && uiCoreStart > credentialsStart);
  const outsideCredentials = source.slice(0, credentialsStart) + source.slice(uiCoreStart);
  assert.equal(/\b(?:localStorage|sessionStorage)\b/.test(outsideCredentials), false,
    "storage must only be accessed through managementCredentials");
  assert.equal(/\b(?:window|win)\.(?:localStorage|sessionStorage)\b/.test(source), false,
    "storage must not be accessed as a direct property outside the helper");
});

/* ---------------------------------------------------------------- fake DOM */

function matchesSelector(element, selector) {
  if (!element || !element.tagName) return false;
  const parts = selector.split(",");
  for (const raw of parts) {
    const spec = /^([a-zA-Z0-9_-]+)?(?:\.([a-zA-Z0-9_-]+))?(?:\[([^\]=]+)(?:=(?:'([^']*)'|"([^"]*)"|([^\]]*)))?\])?$/.exec(raw.trim());
    if (!spec) continue;
    const tag = spec[1];
    const cls = spec[2];
    const attr = spec[3];
    const value = spec[4] !== undefined ? spec[4] : (spec[5] !== undefined ? spec[5] : spec[6]);
    if (tag && element.tagName !== tag.toUpperCase()) continue;
    if (cls && !element.classList.contains(cls)) continue;
    if (attr) {
      const got = element.getAttribute(attr);
      if (got === null) continue;
      if (value !== undefined && got !== value) continue;
    }
    return true;
  }
  return false;
}

function makeElement(tag, doc) {
  const el = {
    tagName: String(tag).toUpperCase(),
    doc,
    children: [],
    parentNode: null,
    attributes: {},
    listeners: {},
    style: {},
    _text: "",
    _id: "",
    className: "",
    hidden: false,
    disabled: false,
    checked: false,
    value: "",
    type: "",
    title: "",
    placeholder: "",
    maxLength: 0,
    spellcheck: false,
    max: 0,
    tabIndex: 0,
    colSpan: 1,
    scrollTop: 0,
    clientWidth: 800,
    clientHeight: 600,
    offsetTop: 0,
    offsetHeight: 0,
    focusCount: 0,
    get id() { return this._id; },
    set id(value) {
      this._id = String(value);
      if (this._id) this.attributes.id = this._id;
    },
    get firstChild() { return this.children[0] || null; },
    get textContent() {
      return this._text + this.children.map((child) => child.textContent).join("");
    },
    set textContent(value) {
      this._text = String(value);
      this.children = [];
    },
    get options() {
      return this.children.filter((child) => child.tagName === "OPTION");
    },
    get isConnected() {
      let current = this;
      while (current) {
        if (current === doc.documentElement) return true;
        current = current.parentNode;
      }
      return false;
    },
    appendChild(child) {
      child.parentNode = this;
      this.children.push(child);
      return child;
    },
    insertBefore(child, reference) {
      const index = reference ? this.children.indexOf(reference) : -1;
      if (index < 0) this.children.push(child);
      else this.children.splice(index, 0, child);
      child.parentNode = this;
      return child;
    },
    removeChild(child) {
      const index = this.children.indexOf(child);
      if (index >= 0) this.children.splice(index, 1);
      child.parentNode = null;
      return child;
    },
    remove() {
      if (this.parentNode) this.parentNode.removeChild(this);
    },
    contains(node) {
      let current = node;
      while (current) {
        if (current === this) return true;
        current = current.parentNode;
      }
      return false;
    },
    setAttribute(name, value) {
      this.attributes[name] = String(value);
      if (name === "id") this.id = value;
      if (name === "class") this.className = String(value);
      if (name === "type") this.type = String(value);
      if (name === "href") this.href = String(value);
      if (name === "tabindex") this.tabIndex = Number(value);
      if (name === "maxlength") this.maxLength = Number(value);
    },
    getAttribute(name) {
      if (name === "id") return this._id || null;
      if (name === "class") return this.className || null;
      return Object.prototype.hasOwnProperty.call(this.attributes, name) ? this.attributes[name] : null;
    },
    removeAttribute(name) {
      delete this.attributes[name];
      if (name === "href") delete this.href;
    },
    addEventListener(type, fn) {
      if (!this.listeners[type]) this.listeners[type] = [];
      this.listeners[type].push(fn);
    },
    removeEventListener(type, fn) {
      if (!this.listeners[type]) return;
      this.listeners[type] = this.listeners[type].filter((entry) => entry !== fn);
    },
    dispatchEvent(event) {
      const ev = typeof event === "string" ? { type: event } : event;
      if (!ev.type) return true;
      if (ev.target === undefined) ev.target = this;
      ev.currentTarget = this;
      if (!ev.defaultPrevented) ev.defaultPrevented = false;
      if (typeof ev.preventDefault !== "function") {
        ev.preventDefault = function () { this.defaultPrevented = true; };
      }
      for (const fn of (this.listeners[ev.type] || []).slice()) {
        fn.call(this, ev);
      }
      return !ev.defaultPrevented;
    },
    dispatch(type, extra) {
      return this.dispatchEvent(Object.assign({ type, target: this }, extra || {}));
    },
    click() { return this.dispatch("click", {}); },
    focus() {
      this.focusCount++;
      if (this.doc) this.doc.activeElement = this;
    },
    getBoundingClientRect() {
      return { left: 16, top: 40, right: 216, bottom: 74, width: 200, height: 34 };
    },
    getClientRects() {
      return this.isConnected ? [this.getBoundingClientRect()] : [];
    },
    querySelectorAll(selector) {
      const found = [];
      const walk = (node) => {
        for (const child of node.children) {
          if (matchesSelector(child, selector)) found.push(child);
          walk(child);
        }
      };
      walk(this);
      return found;
    },
    querySelector(selector) {
      return this.querySelectorAll(selector)[0] || null;
    }
  };
  el.attributes.id = "";
  el.style = {
    _values: {},
    removeProperty(name) { delete this._values[name]; delete this[name]; },
    setProperty(name, value) { this._values[name] = String(value); this[name] = String(value); },
    getPropertyValue(name) { return this._values[name] || ""; }
  };
  el.classList = {
    add(name) { this.toggle(name, true); },
    remove(name) { this.toggle(name, false); },
    contains(name) { return el.className.split(/\s+/).filter(Boolean).indexOf(name) >= 0; },
    toggle(name, force) {
      const parts = el.className ? el.className.split(/\s+/).filter(Boolean) : [];
      const has = parts.indexOf(name) >= 0;
      const on = force === undefined ? !has : Boolean(force);
      if (on && !has) parts.push(name);
      if (!on && has) parts.splice(parts.indexOf(name), 1);
      el.className = parts.join(" ");
      return on;
    }
  };
  return el;
}

const THEME_OPTIONS = [["auto", "跟随系统"], ["light", "暖灰"], ["white", "纯白"], ["dark", "深色"]];
const STATIC_SELECTS = {
  "theme-select": { options: THEME_OPTIONS, value: "auto" },
  "login-theme": { options: THEME_OPTIONS, value: "auto" },
  "accounts-status-filter": {
    options: [["all", "全部状态"], ["signed-in", "已登录"], ["api-key", "仅 API key"], ["disabled", "已停用"], ["invalid", "模式异常"]],
    value: "all"
  },
  "accounts-mode-filter": {
    options: [["all", "全部模式"], ["chat", "Chat"], ["responses", "Responses"], ["messages", "Messages"], ["invalid", "模式异常"]],
    value: "all"
  },
  "keys-mode": {
    options: [["chat", "Chat（OpenAI 兼容）"], ["responses", "Responses（Codex）"], ["messages", "Messages（Claude）"]],
    value: "chat"
  },
  "login-mode": {
    options: [["chat", "Chat（OpenAI 兼容）"], ["responses", "Responses（Codex）"], ["messages", "Messages（Claude）"]],
    value: "chat"
  }
};
const STATIC_INPUTS = {
  "mgmt-key": { type: "password" },
  "remember-login": { type: "checkbox", checked: true },
  "keys-label": { type: "text" },
  "accounts-search": { type: "search" }
};
const STATIC_TEXTAREAS = new Set(["keys-input"]);
const STATIC_FORMS = new Set(["auth-form", "import-form"]);
const STATIC_ANCHORS = new Set(["login-link"]);
const STATIC_BUTTONS = new Set([
  "login-submit", "toggle-key-visibility", "restore-retry", "restore-forget",
  "reload-btn", "keys-import", "empty-import", "login-open", "empty-login",
  "logout-btn", "import-close", "import-cancel", "import-btn",
  "quota-close", "quota-close-footer", "quota-refresh",
  "signin-close", "signin-dismiss", "login-refresh", "login-cancel", "login-start",
  "delete-close", "delete-cancel", "delete-confirm"
]);
const STATIC_TBODIES = new Set(["accounts-body", "quota-body"]);

function createAppDom() {
  const registry = new Map();
  const doc = {
    readyState: "complete",
    activeElement: null,
    elementsById: registry,
    listeners: {},
    createElement(tag) { return makeElement(tag, doc); },
    createEvent() {
      return { initEvent(type) { this.type = type; } };
    },
    addEventListener(type, fn) {
      if (!doc.listeners[type]) doc.listeners[type] = [];
      doc.listeners[type].push(fn);
    },
    removeEventListener(type, fn) {
      if (!doc.listeners[type]) return;
      doc.listeners[type] = doc.listeners[type].filter((entry) => entry !== fn);
    },
    dispatchEvent(event) {
      const ev = Object.assign({ target: doc, preventDefault() { this.defaultPrevented = true; } }, event || {});
      if (ev.defaultPrevented === undefined) ev.defaultPrevented = false;
      for (const fn of (doc.listeners[ev.type] || []).slice()) fn(ev);
      return ev;
    },
    dispatch(type, extra) { return doc.dispatchEvent(Object.assign({ type }, extra || {})); },
    querySelectorAll(selector) {
      const found = [];
      const walk = (node) => {
        for (const child of node.children) {
          if (matchesSelector(child, selector)) found.push(child);
          walk(child);
        }
      };
      walk(doc.documentElement);
      return found;
    },
    querySelector(selector) {
      return doc.querySelectorAll(selector)[0] || null;
    },
    getElementById(id) {
      if (!registry.has(id)) {
        const element = createStaticElement(id, doc);
        registry.set(id, element);
        doc.body.appendChild(element);
      }
      return registry.get(id);
    }
  };
  doc.documentElement = makeElement("html", doc);
  doc.body = makeElement("body", doc);
  doc.documentElement.appendChild(doc.body);
  doc.documentElement.clientWidth = 1280;
  doc.documentElement.clientHeight = 800;
  for (const tab of ["accounts", "settings"]) {
    const button = makeElement("button", doc);
    button.className = tab === "accounts" ? "tab is-active" : "tab";
    button.textContent = tab === "accounts" ? "账号" : "设置";
    button.setAttribute("data-tab", tab);
    button.setAttribute("role", "tab");
    doc.body.appendChild(button);
  }
  return doc;
}

function createStaticElement(id, doc) {
  if (STATIC_SELECTS[id]) {
    const spec = STATIC_SELECTS[id];
    const select = makeElement("select", doc);
    select.id = id;
    for (const [value, label] of spec.options) {
      const option = makeElement("option", doc);
      option.value = value;
      option.textContent = label;
      select.appendChild(option);
    }
    select.value = spec.value;
    return select;
  }
  if (STATIC_INPUTS[id]) {
    const input = makeElement("input", doc);
    input.id = id;
    input.type = STATIC_INPUTS[id].type;
    if (STATIC_INPUTS[id].checked) input.checked = true;
    return input;
  }
  if (STATIC_TEXTAREAS.has(id)) {
    const area = makeElement("textarea", doc);
    area.id = id;
    return area;
  }
  if (STATIC_FORMS.has(id)) {
    const form = makeElement("form", doc);
    form.id = id;
    return form;
  }
  if (STATIC_ANCHORS.has(id)) {
    const anchor = makeElement("a", doc);
    anchor.id = id;
    return anchor;
  }
  if (STATIC_BUTTONS.has(id)) {
    const button = makeElement("button", doc);
    button.id = id;
    return button;
  }
  if (STATIC_TBODIES.has(id)) {
    const tbody = makeElement("tbody", doc);
    tbody.id = id;
    return tbody;
  }
  const div = makeElement("div", doc);
  div.id = id;
  if (id === "insecure-warning") {
    div.textContent = "当前页面既非 HTTPS，也不是本机地址，出于安全考虑已禁用登录和全部操作。请改用 HTTPS，或在本机（localhost / 127.0.0.1 / [::1]）打开本页面。";
  }
  return div;
}

/* ------------------------------------------------------------ fake window/io */

function makeStorage(map, mode) {
  return {
    getItem(key) {
      if (mode === "get-throws") throw new Error("storage get blocked");
      return map.has(key) ? map.get(key) : null;
    },
    setItem(key, value) {
      if (mode === "set-throws") throw new Error("storage set blocked");
      map.set(key, String(value));
    },
    removeItem(key) {
      if (mode === "remove-throws") throw new Error("storage remove blocked");
      map.delete(key);
    }
  };
}

function makeStorageWindow(localMap, sessionMap, options) {
  const opts = options || {};
  const win = {};
  if (opts.localUnavailable) {
    Object.defineProperty(win, "localStorage", { get() { throw new Error("localStorage blocked"); } });
  } else {
    win.localStorage = makeStorage(localMap, opts.localMode || "ok");
  }
  if (opts.sessionUnavailable) {
    Object.defineProperty(win, "sessionStorage", { get() { throw new Error("sessionStorage blocked"); } });
  } else {
    win.sessionStorage = makeStorage(sessionMap, opts.sessionMode || "ok");
  }
  return win;
}

function makeWin(location, fetchImpl, options) {
  const opts = options || {};
  const localMap = opts.localMap || new Map();
  const sessionMap = opts.sessionMap || new Map();
  const timers = [];
  let timerSeq = 0;
  const win = {
    location,
    innerWidth: 1280,
    innerHeight: 800,
    fetch: fetchImpl,
    AbortController,
    setTimeout(fn, ms) {
      const id = ++timerSeq;
      timers.push({ id, fn, ms: Number(ms), cleared: false });
      return id;
    },
    clearTimeout(id) {
      const timer = timers.find((entry) => entry.id === id);
      if (timer) timer.cleared = true;
    },
    addEventListener() {},
    removeEventListener() {},
    parent: null,
    matchMedia() { return { matches: false, addEventListener() {} }; }
  };
  if (opts.localUnavailable) {
    Object.defineProperty(win, "localStorage", { get() { throw new Error("localStorage blocked"); } });
  } else {
    win.localStorage = makeStorage(localMap, opts.localMode || "ok");
  }
  if (opts.sessionUnavailable) {
    Object.defineProperty(win, "sessionStorage", { get() { throw new Error("sessionStorage blocked"); } });
  } else {
    win.sessionStorage = makeStorage(sessionMap, opts.sessionMode || "ok");
  }
  return { win, localMap, sessionMap, timers };
}

function makeResponse(status, payload) {
  return {
    ok: status >= 200 && status < 300,
    status,
    text: async () => (payload === undefined ? "" : JSON.stringify(payload))
  };
}

async function flush(rounds = 25) {
  for (let i = 0; i < rounds; i++) {
    await new Promise((resolve) => setImmediate(resolve));
  }
}

function activeTimers(timers) {
  return timers.filter((entry) => !entry.cleared);
}

function defaultAccounts() {
  return [
    {
      auth_index: "idx-1",
      name: "opendesign-u.json",
      label: "Work",
      mode: "chat",
      mode_valid: true,
      provider: "openai-compatible-opendesign",
      disabled: false,
      status: "active",
      signed_in: true,
      email: "u@example.com",
      workspace_name: "Personal",
      model_count: 2,
      model_revision: 1
    },
    {
      auth_index: "idx-2",
      name: "opendesign-key-a.json",
      label: "",
      mode: "responses",
      mode_valid: true,
      provider: "codex",
      disabled: false,
      signed_in: false,
      model_count: 1
    }
  ];
}

function defaultQuotaPayload() {
  return {
    ok: true,
    stale: false,
    workspace_id: "ws-1",
    workspace_name: "Personal",
    quota: {
      subscription: { plan: "Pro" },
      summary: [{ key: "balance", label: "Balance", value: 12.5, currency: "USD", format: "currency" }],
      groups: [{
        buckets: [
          { window: "5h", remainingFraction: 0.9, resetTime: "2026-01-01T05:00:00Z" },
          { window: "7d", remainingFraction: 0.8, resetTime: "2026-01-08T00:00:00Z" }
        ]
      }]
    }
  };
}

function scriptedBackend(options) {
  const opts = options || {};
  const state = {
    expectedKey: opts.expectedKey || "test-mgmt",
    accounts: opts.accounts ? opts.accounts.map((account) => Object.assign({}, account)) : defaultAccounts(),
    accountsStatuses: [],
    loginPollQueue: [],
    loginStartResponse: null,
    importResponse: null,
    quotaResponder: null,
    loginPolls: 0
  };
  const requests = [];
  const fetchImpl = async (url, init) => {
    const method = (init && init.method) || "GET";
    let body = null;
    if (init && typeof init.body === "string" && init.body) {
      try {
        body = JSON.parse(init.body);
      } catch (_) {
        body = init.body;
      }
    }
    const headers = (init && init.headers) || {};
    requests.push({
      url,
      method,
      headers,
      body,
      credentials: init && init.credentials,
      cache: init && init.cache,
      mode: init && init.mode,
      redirect: init && init.redirect
    });
    if (headers.Authorization !== "Bearer " + state.expectedKey) {
      return makeResponse(401, { error: "unauthorized" });
    }
    if (url.endsWith("/accounts") && method === "GET") {
      if (state.accountsStatuses.length) {
        const status = state.accountsStatuses.shift();
        if (status === 0) throw new Error("network failure");
        if (status >= 400) return makeResponse(status, { error: "forced " + status });
      }
      return makeResponse(200, { accounts: state.accounts });
    }
    if (url.endsWith("/accounts") && method === "PATCH") {
      const account = state.accounts.find((item) => item.auth_index === body.auth_index);
      if (account) {
        account.mode = body.mode;
        account.mode_valid = true;
      }
      return makeResponse(200, { ok: true, mode: body.mode });
    }
    if (url.endsWith("/keys") && method === "POST") {
      if (typeof state.importResponse === "function") return state.importResponse(body);
      if (state.importResponse) {
        return makeResponse(state.importResponse.status || 200, state.importResponse.body);
      }
      return makeResponse(200, { imported: body.keys.length, duplicates: 0, invalid: 0, failed: 0 });
    }
    if (url.endsWith("/accounts/login") && method === "POST") {
      if (typeof state.loginStartResponse === "function") return state.loginStartResponse(body);
      if (state.loginStartResponse) {
        return makeResponse(state.loginStartResponse.status || 201, state.loginStartResponse.body);
      }
      return makeResponse(201, {
        id: "login-1",
        state: "pending",
        activation_url: "https://open-design.ai/device?code=ABCD-1234",
        user_code: "ABCD-1234",
        expires_at: "2026-01-01T00:10:00Z",
        interval_seconds: 5
      });
    }
    if (url.includes("/accounts/login/status")) {
      state.loginPolls++;
      if (state.loginPollQueue.length) {
        const item = state.loginPollQueue.shift();
        if (typeof item === "number") {
          if (item === 0) throw new Error("network failure");
          return makeResponse(item, { error: "forced " + item });
        }
        if (typeof item === "string") {
          return makeResponse(200, {
            id: "login-1",
            state: item,
            message: item === "expired" ? "OpenDesign 登录已过期" : (item === "cancelled" ? "OpenDesign 登录已取消" : "")
          });
        }
        if (item.status && item.body) return makeResponse(item.status, item.body);
        return makeResponse(200, Object.assign({ id: "login-1" }, item));
      }
      return makeResponse(200, { id: "login-1", state: "approved", message: "", email: "u@example.com", user_name: "User One" });
    }
    if (url.endsWith("/accounts/login/cancel") && method === "POST") {
      if (state.cancelResponse) return makeResponse(state.cancelResponse.status, state.cancelResponse.body);
      return makeResponse(200, { id: body.id, state: "cancelled", message: "OpenDesign 登录已取消" });
    }
    if (url.endsWith("/accounts/refresh-models") && method === "POST") {
      return makeResponse(200, { ok: true, changed: true, count: 2, model_revision: 2 });
    }
    if (url.endsWith("/accounts/signout") && method === "POST") {
      const account = state.accounts.find((item) => item.auth_index === body.auth_index);
      if (state.signoutError) return makeResponse(502, { error: state.signoutError });
      if (account) account.signed_in = false;
      return makeResponse(200, { ok: true, revoked: true });
    }
    if (url.endsWith("/accounts/quota") && method === "POST") {
      if (state.quotaResponder) return state.quotaResponder(body, state.accounts);
      const account = state.accounts.find((item) => item.auth_index === body.auth_index);
      if (!account || !account.signed_in) {
        return makeResponse(200, {
          ok: false,
          error_code: "not_signed_in",
          error_message: "未登录 OpenDesign 账号；仅导入 API key 的账号没有配额信息"
        });
      }
      return makeResponse(200, defaultQuotaPayload());
    }
    if (url.includes("/v0/management/auth-files/status") && method === "PATCH") {
      const account = state.accounts.find((item) => item.auth_index === body.auth_index || item.name === body.name);
      if (account && typeof body.disabled === "boolean") {
        account.disabled = body.disabled;
      }
      return makeResponse(200, { status: "ok", disabled: body.disabled });
    }
    if (url.includes("/v0/management/auth-files?name=") && method === "DELETE") {
      const name = decodeURIComponent(url.split("?name=")[1] || "");
      state.accounts = state.accounts.filter((item) => item.name !== name);
      return makeResponse(200, { status: "ok" });
    }
    return makeResponse(404, { error: "not found" });
  };
  return { requests, state, fetchImpl };
}

function mountApp(options) {
  const opts = options || {};
  const backend = opts.backend || scriptedBackend();
  const doc = createAppDom();
  const localMap = opts.localMap || new Map(Object.entries(opts.local || {}));
  const sessionMap = opts.sessionMap || new Map(Object.entries(opts.session || {}));
  const location = opts.location || BASE_LOCATION;
  const { win, timers } = makeWin(location, opts.fetch || backend.fetchImpl, Object.assign({}, opts, { localMap, sessionMap }));
  if (opts.embeddedParent) {
    win.parent = opts.embeddedParent;
  }
  ui.initApp(win, doc);
  return {
    doc,
    win,
    localMap,
    sessionMap,
    timers,
    backend,
    requests: backend.requests,
    get(id) { return doc.getElementById(id); }
  };
}

function findRow(get, authIndex) {
  const rows = get("accounts-body").querySelectorAll("tr[data-auth-index]");
  return rows.find((row) => row.getAttribute("data-auth-index") === authIndex) || null;
}

function rowAction(row, action) {
  return row.querySelectorAll("button[data-action]").find((button) => button.getAttribute("data-action") === action) || null;
}

function rowModeSelect(row) {
  return row.querySelectorAll("select").find((select) => select.getAttribute("data-role") === "mode-select") || null;
}

function submitForm(get, formId) {
  return get(formId).dispatch("submit", {});
}

async function login(ctx, key, remember) {
  ctx.get("mgmt-key").value = key === undefined ? "test-mgmt" : key;
  ctx.get("remember-login").checked = remember !== false;
  submitForm(ctx.get, "auth-form");
  await flush();
}

function overlayTarget(kind) {
  return {
    getAttribute(name) {
      return name === "data-modal-overlay" ? kind : null;
    }
  };
}

/* -------------------------------------------------------------- DOM flows */

test("DOM flow: remember login saves only after verification, renders accounts and switches mode via CPA accounts endpoint", async () => {
  const ctx = mountApp();
  const get = ctx.get;
  assert.equal(get("login-view").hidden, false);
  assert.equal(get("app-shell").hidden, true);
  assert.equal(get("restoring-view").hidden, true);

  get("mgmt-key").value = "test-mgmt";
  get("remember-login").checked = true;
  submitForm(get, "auth-form");
  // Verification has not resolved yet: nothing may be written before success.
  assert.equal(ctx.localMap.size, 0);
  assert.equal(ctx.sessionMap.size, 0);
  await flush();

  assert.equal(ctx.localMap.get(ROOT_NAMESPACE), "test-mgmt");
  assert.equal(ctx.sessionMap.has(ROOT_NAMESPACE), false);
  assert.equal(ctx.sessionMap.has(PLUGIN_ID + ".management-key"), false);
  assert.equal(get("login-view").hidden, true);
  assert.equal(get("restoring-view").hidden, true);
  assert.equal(get("app-shell").hidden, false);
  assert.equal(get("session-state").textContent, "已记住管理登录");
  assert.equal(get("storage-warning-app").hidden, true);
  assert.ok(ctx.requests.length >= 1);
  for (const request of ctx.requests) {
    assert.equal(request.headers.Authorization, "Bearer test-mgmt");
    assert.equal(request.url.includes("test-mgmt"), false);
    assert.equal(request.credentials, "omit");
    assert.equal(request.cache, "no-store");
  }
  assert.equal(get("app-shell").textContent.includes("test-mgmt"), false);
  assert.equal(get("app-shell").textContent.includes("sk-amr-"), false);

  assert.equal(get("stat-total").textContent, "2");
  assert.equal(get("stat-signed-in").textContent, "1");
  assert.equal(get("stat-api-key").textContent, "1");
  assert.equal(get("stat-disabled").textContent, "0");
  assert.equal(get("accounts-count").textContent, "2 个账号");
  assert.match(get("accounts-updated").textContent, /^更新于 \d{2}:\d{2}:\d{2}$/);
  assert.match(get("status").textContent, /已加载 2 个账号/);

  let rows = get("accounts-body").querySelectorAll("tr[data-auth-index]");
  assert.equal(rows.length, 2);
  const first = findRow(get, "idx-1");
  assert.match(first.textContent, /Work/);
  assert.match(first.textContent, /opendesign-u\.json/);
  assert.match(first.textContent, /u@example\.com/);
  assert.match(first.textContent, /Personal/);
  assert.match(first.textContent, /已登录/);
  assert.equal(rowModeSelect(first).value, "chat");
  assert.equal(rowAction(first, "quota").textContent, "查看配额");
  assert.equal(rowAction(first, "refresh-models").textContent, "刷新模型");
  assert.equal(rowAction(first, "toggle").textContent, "停用");
  assert.equal(rowAction(first, "signout").textContent, "退出 OpenDesign 账号");
  assert.equal(rowAction(first, "delete").textContent, "删除");
  const second = findRow(get, "idx-2");
  assert.match(second.textContent, /仅 API key/);
  assert.match(second.textContent, /无配额/);
  assert.equal(rowAction(second, "quota"), null);
  assert.equal(rowAction(second, "signout"), null);
  assert.equal(second.querySelectorAll("button[data-action]").length, 3);

  // Filters narrow visible rows without refetching.
  const requestCountBeforeFilters = ctx.requests.length;
  get("accounts-search").value = "personal";
  get("accounts-search").dispatch("input", {});
  rows = get("accounts-body").querySelectorAll("tr[data-auth-index]");
  assert.equal(rows.length, 1);
  assert.equal(rows[0].getAttribute("data-auth-index"), "idx-1");
  assert.equal(get("accounts-count").textContent, "1 个账号");
  get("accounts-search").value = "";
  get("accounts-search").dispatch("input", {});
  get("accounts-status-filter").value = "disabled";
  get("accounts-status-filter").dispatch("change", {});
  assert.equal(get("accounts-body").querySelectorAll("tr[data-auth-index]").length, 0);
  assert.match(get("accounts-body").textContent, /没有匹配的账号/);
  get("accounts-status-filter").value = "all";
  get("accounts-status-filter").dispatch("change", {});
  get("accounts-mode-filter").value = "responses";
  get("accounts-mode-filter").dispatch("change", {});
  rows = get("accounts-body").querySelectorAll("tr[data-auth-index]");
  assert.equal(rows.length, 1);
  assert.equal(rows[0].getAttribute("data-auth-index"), "idx-2");
  get("accounts-mode-filter").value = "all";
  get("accounts-mode-filter").dispatch("change", {});
  assert.equal(ctx.requests.length, requestCountBeforeFilters);

  // Mode switch uses PATCH /accounts with auth_index + mode only.
  const firstSelect = rowModeSelect(findRow(get, "idx-1"));
  firstSelect.value = "messages";
  firstSelect.dispatch("change", {});
  await flush();
  const patch = ctx.requests.find((request) => request.method === "PATCH" && request.url.endsWith("/accounts"));
  assert.ok(patch);
  assert.deepEqual(patch.body, { auth_index: "idx-1", mode: "messages" });
  assert.equal(ctx.requests.some((request) => request.url.includes("/auth-files/fields")), false);
  assert.equal(ctx.backend.state.accounts[0].mode, "messages");
  assert.equal(rowModeSelect(findRow(get, "idx-1")).value, "messages");
  assert.match(get("status").textContent, /已切换模式/);
});

test("DOM flow: session-only login, proxy-prefixed namespace and logout clear saved and legacy keys only", async () => {
  const backend = scriptedBackend();
  const ctx = mountApp({
    backend,
    location: {
      protocol: "https:",
      hostname: "cpa.example.com",
      pathname: "/gateway/cpa/v0/resource/plugins/cliproxyapi-opendesign-provider/ui"
    }
  });
  const get = ctx.get;
  await login(ctx, "test-mgmt", false);
  assert.equal(ctx.sessionMap.get(PREFIX_NAMESPACE), "test-mgmt");
  assert.equal(ctx.localMap.has(PREFIX_NAMESPACE), false);
  assert.equal(get("session-state").textContent, "仅当前标签页会话");
  assert.ok(ctx.requests.every((request) => request.url.startsWith("/gateway/cpa/")));

  ctx.localMap.set("other-plugin.management-key", "other-plugin-key");
  ctx.sessionMap.set("management-key", "host-key");
  ctx.sessionMap.set(PLUGIN_ID + ".management-key", "old-session-key");
  get("logout-btn").click();
  await flush();

  assert.equal(ctx.localMap.has(PREFIX_NAMESPACE), false);
  assert.equal(ctx.sessionMap.has(PREFIX_NAMESPACE), false);
  assert.equal(ctx.sessionMap.has(PLUGIN_ID + ".management-key"), false);
  assert.equal(ctx.localMap.has(PLUGIN_ID + ".management-key"), false);
  assert.equal(ctx.localMap.get("other-plugin.management-key"), "other-plugin-key");
  assert.equal(ctx.sessionMap.get("management-key"), "host-key");
  assert.equal(get("login-view").hidden, false);
  assert.equal(get("app-shell").hidden, true);
  assert.equal(get("accounts-body").querySelectorAll("tr[data-auth-index]").length, 0);
  assert.equal(get("login-error").hidden, true);
});

test("DOM flow: legacy session key is verified and migrated to the namespaced session key", async () => {
  const ctx = mountApp({
    session: { [PLUGIN_ID + ".management-key"]: "test-mgmt" }
  });
  assert.equal(ctx.get("restoring-view").hidden, false);
  await flush();
  assert.equal(ctx.get("app-shell").hidden, false);
  assert.equal(ctx.sessionMap.get(ROOT_NAMESPACE), "test-mgmt");
  assert.equal(ctx.sessionMap.has(PLUGIN_ID + ".management-key"), false);
  assert.equal(ctx.localMap.has(ROOT_NAMESPACE), false);
  assert.equal(ctx.get("remember-login").checked, false);
  assert.equal(ctx.get("session-state").textContent, "仅当前标签页会话");
});

test("DOM flow: stored remembered session is verified once on open and restored across page loads", async () => {
  const first = mountApp();
  await login(first, "test-mgmt", true);
  const rememberedKey = first.localMap.get(ROOT_NAMESPACE);
  assert.equal(rememberedKey, "test-mgmt");

  const backend = scriptedBackend();
  const second = mountApp({
    backend,
    local: { [ROOT_NAMESPACE]: rememberedKey }
  });
  // Synchronous initial state: restoring view is shown before verification resolves.
  assert.equal(second.get("login-view").hidden, true);
  assert.equal(second.get("restoring-view").hidden, false);
  assert.equal(second.get("restore-spinner").hidden, false);
  assert.equal(second.get("app-shell").hidden, true);
  assert.equal(second.get("remember-login").checked, true);
  assert.equal(second.localMap.get(ROOT_NAMESPACE), rememberedKey);
  await flush();
  assert.equal(backend.requests.filter((request) => request.url.endsWith("/accounts") && request.method === "GET").length, 1);
  assert.equal(second.get("app-shell").hidden, false);
  assert.equal(second.get("restoring-view").hidden, true);
  assert.equal(second.localMap.get(ROOT_NAMESPACE), rememberedKey);
  assert.equal(second.sessionMap.has(ROOT_NAMESPACE), false);
  assert.equal(second.get("session-state").textContent, "已记住管理登录");
  assert.equal(second.get("accounts-body").querySelectorAll("tr[data-auth-index]").length, 2);
});

test("DOM flow: storage fallback shows a visible warning and keeps working in session or memory", async () => {
  const sessionFallback = mountApp({ localUnavailable: true });
  await login(sessionFallback, "test-mgmt", true);
  assert.equal(sessionFallback.sessionMap.get(ROOT_NAMESPACE), "test-mgmt");
  assert.equal(sessionFallback.localMap.has(ROOT_NAMESPACE), false);
  assert.equal(sessionFallback.get("storage-warning-app").hidden, false);
  assert.match(sessionFallback.get("storage-warning-app").textContent, /本地存储不可用/);
  assert.equal(sessionFallback.get("session-state").textContent, "仅当前标签页会话");
  assert.equal(sessionFallback.get("app-shell").hidden, false);

  const memoryFallback = mountApp({ localUnavailable: true, sessionUnavailable: true });
  await login(memoryFallback, "test-mgmt", true);
  assert.equal(memoryFallback.localMap.size, 0);
  assert.equal(memoryFallback.sessionMap.size, 0);
  assert.equal(memoryFallback.get("storage-warning-app").hidden, false);
  assert.match(memoryFallback.get("storage-warning-app").textContent, /浏览器存储不可用/);
  assert.equal(memoryFallback.get("session-state").textContent, "仅当前页面内存");
  assert.equal(memoryFallback.get("accounts-body").querySelectorAll("tr[data-auth-index]").length, 2);
});

test("DOM flow: restore 403, network and 5xx keep the saved key and allow manual retry", async () => {
  const backend = scriptedBackend();
  backend.state.accountsStatuses = [403, 0, 503, 200];
  const ctx = mountApp({
    backend,
    local: { [ROOT_NAMESPACE]: "test-mgmt" }
  });
  const get = ctx.get;
  await flush();

  assert.equal(get("restoring-view").hidden, false);
  assert.equal(get("app-shell").hidden, true);
  assert.equal(get("restore-error").hidden, false);
  assert.match(get("restore-error").textContent, /403/);
  assert.match(get("restore-error").textContent, /远程管理|权限/);
  assert.equal(get("restore-error").textContent.includes("无效"), false);
  assert.equal(get("restore-actions").hidden, false);
  assert.equal(get("restore-retry").disabled, false);
  assert.equal(get("restore-forget").disabled, false);
  assert.equal(ctx.localMap.get(ROOT_NAMESPACE), "test-mgmt");
  assert.equal(backend.requests.length, 1, "no automatic retry after 403");

  get("restore-retry").click();
  await flush();
  assert.equal(backend.requests.length, 2);
  assert.match(get("restore-error").textContent, /无法连接/);
  assert.equal(ctx.localMap.get(ROOT_NAMESPACE), "test-mgmt");
  assert.equal(get("app-shell").hidden, true);

  get("restore-retry").click();
  await flush();
  assert.equal(backend.requests.length, 3);
  assert.match(get("restore-error").textContent, /503/);
  assert.equal(ctx.localMap.get(ROOT_NAMESPACE), "test-mgmt");

  get("restore-retry").click();
  await flush();
  assert.equal(backend.requests.length, 4);
  assert.equal(get("app-shell").hidden, false);
  assert.equal(get("restoring-view").hidden, true);
  assert.equal(ctx.localMap.get(ROOT_NAMESPACE), "test-mgmt");

  // Clear-and-login-again removes the saved key and shows the login view.
  const forgetBackend = scriptedBackend();
  forgetBackend.state.accountsStatuses = [403];
  const forgetCtx = mountApp({
    backend: forgetBackend,
    local: { [ROOT_NAMESPACE]: "test-mgmt" }
  });
  await flush();
  assert.equal(forgetCtx.get("restore-actions").hidden, false);
  forgetCtx.get("restore-forget").click();
  await flush();
  assert.equal(forgetCtx.localMap.has(ROOT_NAMESPACE), false);
  assert.equal(forgetCtx.sessionMap.has(ROOT_NAMESPACE), false);
  assert.equal(forgetCtx.get("login-view").hidden, false);
  assert.equal(forgetCtx.get("login-error").hidden, true);
});

test("DOM flow: restore 401 clears every saved key and returns to login", async () => {
  const ctx = mountApp({
    local: { [ROOT_NAMESPACE]: "wrong-stored-key" },
    session: { [PLUGIN_ID + ".management-key"]: "legacy-stale", "management-key": "host-key" }
  });
  await flush();
  const get = ctx.get;
  assert.equal(ctx.localMap.has(ROOT_NAMESPACE), false);
  assert.equal(ctx.sessionMap.has(ROOT_NAMESPACE), false);
  assert.equal(ctx.sessionMap.has(PLUGIN_ID + ".management-key"), false);
  assert.equal(ctx.sessionMap.get("management-key"), "host-key");
  assert.equal(get("login-view").hidden, false);
  assert.equal(get("restoring-view").hidden, true);
  assert.equal(get("app-shell").hidden, true);
  assert.equal(get("login-error").hidden, false);
  assert.match(get("login-error").textContent, /401/);
  assert.match(get("login-error").textContent, /无效或已过期/);
});

test("DOM flow: later 401 logs out while 403 keeps the session and saved key", async () => {
  const backend = scriptedBackend();
  const ctx = mountApp({ backend });
  const get = ctx.get;
  await login(ctx, "test-mgmt", true);
  assert.equal(ctx.localMap.get(ROOT_NAMESPACE), "test-mgmt");

  // 403 on refresh keeps the session and key.
  backend.state.accountsStatuses = [403];
  get("reload-btn").click();
  await flush();
  assert.equal(get("app-shell").hidden, false);
  assert.equal(get("login-view").hidden, true);
  assert.equal(ctx.localMap.get(ROOT_NAMESPACE), "test-mgmt");
  assert.match(get("status").textContent, /403/);
  assert.match(get("status").textContent, /远程管理|权限/);

  // 401 on refresh clears the key and returns to login.
  backend.state.accountsStatuses = [401];
  get("reload-btn").click();
  await flush();
  assert.equal(ctx.localMap.has(ROOT_NAMESPACE), false);
  assert.equal(ctx.sessionMap.has(ROOT_NAMESPACE), false);
  assert.equal(get("app-shell").hidden, true);
  assert.equal(get("login-view").hidden, false);
  assert.match(get("login-error").textContent, /401/);
});

test("DOM flow: stale sign-in poll response after logout and re-login is ignored", async () => {
  const backend = scriptedBackend();
  let holdPoll = false;
  let releasePoll = null;
  const baseFetch = backend.fetchImpl;
  const fetchImpl = async (url, init) => {
    if (holdPoll && url.includes("/accounts/login/status")) {
      holdPoll = false;
      return await new Promise((resolve) => {
        releasePoll = () => resolve(makeResponse(200, { id: "login-1", state: "approved" }));
      });
    }
    return baseFetch(url, init);
  };
  const ctx = mountApp({ backend, fetch: fetchImpl });
  const get = ctx.get;
  await login(ctx, "test-mgmt", true);

  get("login-open").click();
  get("login-start").click();
  await flush();
  const pollTimer = activeTimers(ctx.timers)[0];
  assert.ok(pollTimer);
  holdPoll = true;
  pollTimer.cleared = true;
  pollTimer.fn();
  await flush();
  assert.equal(typeof releasePoll, "function");

  // Close the pending sign-in (cancels the flow), log out, then log in again.
  ctx.doc.dispatch("keydown", { key: "Escape" });
  await flush();
  assert.equal(get("signin-modal").hidden, true);
  get("logout-btn").click();
  await flush();
  await login(ctx, "test-mgmt", true);
  assert.equal(get("app-shell").hidden, false);
  assert.equal(get("status").textContent, "已加载 2 个账号。");

  releasePoll();
  await flush();
  assert.equal(get("app-shell").hidden, false);
  assert.equal(get("status").textContent, "已加载 2 个账号。");
  assert.equal(get("accounts-body").querySelectorAll("tr[data-auth-index]").length, 2);
  assert.equal(get("login-view").hidden, true);
  assert.equal(ctx.localMap.get(ROOT_NAMESPACE), "test-mgmt");
  assert.equal(activeTimers(ctx.timers).length, 0);
});

test("DOM flow: quota modal renders plan, balance, windows and reset time, forces refresh, shows stale/error states and skips API-key accounts", async () => {
  const backend = scriptedBackend();
  const ctx = mountApp({ backend });
  const get = ctx.get;
  await login(ctx, "test-mgmt", true);
  const quotaRequestsBefore = ctx.requests.filter((request) => request.url.endsWith("/accounts/quota")).length;
  assert.equal(quotaRequestsBefore, 0, "quota is loaded on demand, not automatically");
  const apiKeyRow = findRow(get, "idx-2");
  assert.equal(rowAction(apiKeyRow, "quota"), null);
  assert.match(apiKeyRow.textContent, /无配额/);

  rowAction(findRow(get, "idx-1"), "quota").click();
  await flush();
  assert.equal(get("quota-modal").hidden, false);
  assert.match(get("quota-account").textContent, /Work/);
  assert.equal(get("quota-status").textContent, "已读取配额。");
  assert.equal(get("quota-panel").hidden, false);
  assert.equal(get("quota-note").hidden, true);
  assert.equal(get("quota-error").hidden, true);
  assert.equal(get("quota-plan").textContent, "Pro");
  assert.equal(get("quota-balance").textContent, "12.5 USD");
  assert.equal(get("quota-workspace").textContent, "Personal");
  const rows = get("quota-body").querySelectorAll("tr");
  assert.equal(rows.length, 2);
  assert.match(rows[0].textContent, /5 小时/);
  assert.match(rows[0].textContent, /90%/);
  assert.match(rows[0].textContent, /\d{2}-\d{2} \d{2}:\d{2}/);
  assert.match(rows[1].textContent, /7 天/);
  assert.match(rows[1].textContent, /80%/);
  const progress = rows[0].querySelectorAll("progress");
  assert.equal(progress.length, 1);
  assert.equal(progress[0].max, 1);
  assert.equal(progress[0].value, 0.9);
  let quotaRequests = ctx.requests.filter((request) => request.url.endsWith("/accounts/quota"));
  assert.equal(quotaRequests.length, 1);
  assert.deepEqual(quotaRequests[0].body, { auth_index: "idx-1", force: false });

  // Forced refresh.
  get("quota-refresh").click();
  await flush();
  quotaRequests = ctx.requests.filter((request) => request.url.endsWith("/accounts/quota"));
  assert.equal(quotaRequests.length, 2);
  assert.deepEqual(quotaRequests[1].body, { auth_index: "idx-1", force: true });
  assert.equal(get("quota-modal").hidden, false);

  // Stale cached data keeps the data and shows a stale note.
  backend.state.quotaResponder = () => makeResponse(200, {
    ok: false,
    stale: true,
    workspace_name: "Personal",
    error_message: "OpenDesign 配额暂时不可用",
    quota: {
      subscription: { plan: "Pro" },
      summary: [{ key: "balance", value: 9, currency: "USD", format: "currency" }],
      groups: [{ buckets: [{ window: "5h", remainingFraction: 0.5, resetTime: "2026-01-01T05:00:00Z" }] }]
    }
  });
  get("quota-refresh").click();
  await flush();
  assert.equal(get("quota-note").hidden, false);
  assert.match(get("quota-note").textContent, /显示上次成功获取的结果/);
  assert.equal(get("quota-error").hidden, true);
  assert.equal(get("quota-status").className.includes("warn"), true);
  assert.equal(get("quota-plan").textContent, "Pro");
  assert.match(get("quota-body").textContent, /50%/);

  // Error without cached data hides the panel and shows the error.
  backend.state.quotaResponder = () => makeResponse(200, {
    ok: false,
    error_code: "not_signed_in",
    error_message: "未登录 OpenDesign 账号；仅导入 API key 的账号没有配额信息"
  });
  get("quota-refresh").click();
  await flush();
  assert.equal(get("quota-panel").hidden, true);
  assert.equal(get("quota-error").hidden, false);
  assert.match(get("quota-error").textContent, /未登录 OpenDesign 账号/);
  assert.equal(get("quota-status").textContent, "配额查询失败。");

  // HTTP 403 on quota keeps the management session and saved key.
  backend.state.quotaResponder = () => makeResponse(403, { error: "forbidden" });
  get("quota-refresh").click();
  await flush();
  assert.equal(get("quota-error").hidden, false);
  assert.match(get("quota-error").textContent, /403/);
  assert.equal(ctx.localMap.get(ROOT_NAMESPACE), "test-mgmt");
  assert.equal(get("app-shell").hidden, false);
  assert.equal(get("quota-modal").hidden, false);

  // Escape closes the quota modal.
  ctx.doc.dispatch("keydown", { key: "Escape" });
  assert.equal(get("quota-modal").hidden, true);
});

test("DOM flow: import modal validates input, combines counts, keeps keys on partial failure and closes on success", async () => {
  const backend = scriptedBackend();
  const ctx = mountApp({ backend });
  const get = ctx.get;
  await login(ctx, "test-mgmt", true);

  get("keys-import").click();
  assert.equal(get("import-modal").hidden, false);
  assert.equal(ctx.doc.activeElement, get("keys-input"));
  assert.equal(get("workspace").inert, true);

  get("keys-input").value = "sk-amr-new1\nsk-amr-new1\nbad key\n";
  get("keys-label").value = "Batch";
  get("keys-mode").value = "messages";
  submitForm(get, "import-form");
  await flush();
  const importRequest = ctx.requests.find((request) => request.method === "POST" && request.url.endsWith("/keys"));
  assert.deepEqual(importRequest.body, { keys: ["sk-amr-new1"], mode: "messages", label: "Batch" });
  assert.equal(get("import-modal").hidden, true);
  assert.equal(get("workspace").inert, false);
  assert.equal(get("keys-input").value, "");
  assert.equal(get("keys-label").value, "Batch");
  assert.match(get("status").textContent, /导入 1 个，重复 1 个，无效 1 个/);
  assert.equal(get("app-shell").textContent.includes("sk-amr-new1"), false);
  for (const value of [...ctx.localMap.values(), ...ctx.sessionMap.values()]) {
    assert.equal(String(value).includes("sk-amr-"), false, "upstream API keys must never enter storage");
  }

  // Empty / invalid-only input is rejected locally without a POST.
  const keyPostCount = ctx.requests.filter((request) => request.method === "POST" && request.url.endsWith("/keys")).length;
  get("keys-import").click();
  assert.equal(get("import-status").hidden, true);
  get("keys-input").value = "bad key only";
  submitForm(get, "import-form");
  await flush();
  assert.equal(ctx.requests.filter((request) => request.method === "POST" && request.url.endsWith("/keys")).length, keyPostCount);
  assert.match(get("import-status").textContent, /没有可导入的有效 API key/);
  assert.equal(get("import-modal").hidden, false);

  // Partial failure (207) keeps the textarea and modal open for review.
  backend.state.importResponse = { status: 207, body: { imported: 1, duplicates: 0, invalid: 0, failed: 1 } };
  get("keys-input").value = "sk-amr-ok\nsk-amr-fail";
  submitForm(get, "import-form");
  await flush();
  assert.equal(get("import-modal").hidden, false);
  assert.equal(get("keys-input").value, "sk-amr-ok\nsk-amr-fail");
  assert.equal(get("import-status").hidden, false);
  assert.match(get("import-status").textContent, /导入 1 个，重复 0 个，无效 0 个，失败 1 个/);
  assert.match(get("status").textContent, /失败 1 个/);

  // Server-reported duplicate/invalid counts are included on success.
  backend.state.importResponse = { status: 200, body: { imported: 1, duplicates: 2, invalid: 3, failed: 0 } };
  get("keys-input").value = "sk-amr-second";
  submitForm(get, "import-form");
  await flush();
  assert.equal(get("import-modal").hidden, true);
  assert.match(get("status").textContent, /导入 1 个，重复 2 个，无效 3 个/);

  // 403 keeps the session/key and shows the error inside the modal.
  backend.state.importResponse = { status: 403, body: { error: "forbidden" } };
  get("keys-import").click();
  get("keys-input").value = "sk-amr-third";
  submitForm(get, "import-form");
  await flush();
  assert.equal(get("import-modal").hidden, false);
  assert.match(get("import-status").textContent, /403/);
  assert.match(get("import-status").textContent, /远程管理|权限/);
  assert.equal(ctx.localMap.get(ROOT_NAMESPACE), "test-mgmt");
  assert.equal(get("app-shell").hidden, false);

  // Overlay click closes the modal and clears its transient status on next open.
  get("import-modal").dispatch("click", { target: overlayTarget("import") });
  assert.equal(get("import-modal").hidden, true);
  assert.equal(get("workspace").inert, false);
  get("keys-import").click();
  assert.equal(get("import-status").hidden, true);
});

test("DOM flow: sign-in modal polls at the server interval, supports manual refresh, cancel, expiry and close-to-cancel", async () => {
  const backend = scriptedBackend();
  const ctx = mountApp({ backend });
  const get = ctx.get;
  await login(ctx, "test-mgmt", true);

  get("login-open").click();
  assert.equal(get("signin-modal").hidden, false);
  assert.equal(get("login-panel").hidden, true);
  assert.equal(get("workspace").inert, true);
  assert.equal(ctx.doc.activeElement.id, "login-mode-trigger");

  get("login-mode").value = "responses";
  get("login-start").click();
  await flush();
  const startRequest = ctx.requests.find((request) => request.method === "POST" && request.url.endsWith("/accounts/login"));
  assert.deepEqual(startRequest.body, { mode: "responses" });
  assert.equal(get("login-panel").hidden, false);
  assert.equal(get("login-code").textContent, "ABCD-1234");
  const link = get("login-link");
  assert.equal(link.getAttribute("href"), "https://open-design.ai/device?code=ABCD-1234");
  assert.equal(link.textContent, "https://open-design.ai/device?code=ABCD-1234");
  assert.match(get("login-progress").textContent, /等待/);
  assert.match(get("login-expiry").textContent, /有效期至/);
  assert.equal(get("signin-modal").textContent.includes("login-1"), false);
  assert.equal(ctx.localMap.get(ROOT_NAMESPACE).includes("login-1"), false);
  assert.equal(ctx.sessionMap.has(ROOT_NAMESPACE), false);
  for (const value of [...ctx.localMap.values(), ...ctx.sessionMap.values()]) {
    assert.equal(String(value).includes("login-1"), false, "login id must never enter storage");
    assert.equal(String(value).includes("ABCD-1234"), false, "device code must never enter storage");
    assert.equal(String(value).includes("sk-amr-"), false, "OpenDesign API keys must never enter storage");
  }
  let timers = activeTimers(ctx.timers);
  assert.equal(timers.length, 1);
  assert.equal(timers[0].ms, 5000);

  // Auto poll at the server interval: pending reschedules the same interval.
  backend.state.loginPollQueue = [{ id: "login-1", state: "pending", user_code: "ABCD-1234" }];
  timers[0].cleared = true;
  timers[0].fn();
  await flush();
  assert.equal(get("login-panel").hidden, false);
  assert.match(get("login-progress").textContent, /等待/);
  timers = activeTimers(ctx.timers);
  assert.equal(timers.length, 1);
  assert.equal(timers[0].ms, 5000);
  const firstPoll = ctx.requests.filter((request) => request.url.includes("/accounts/login/status"));
  assert.equal(firstPoll.length, 1);
  assert.ok(firstPoll[0].url.endsWith("/accounts/login/status?id=login-1"));
  assert.equal(get("signin-modal").textContent.includes("login-1"), false);

  // Next auto poll approves and closes the modal.
  timers[0].cleared = true;
  timers[0].fn();
  await flush();
  assert.equal(get("signin-modal").hidden, true);
  assert.equal(get("workspace").inert, false);
  assert.match(get("status").textContent, /登录成功/);
  assert.equal(activeTimers(ctx.timers).length, 0);
  assert.equal(get("accounts-body").querySelectorAll("tr[data-auth-index]").length, 2);

  // Manual refresh works before the timer fires and clears that timer.
  get("login-open").click();
  get("login-start").click();
  await flush();
  assert.equal(activeTimers(ctx.timers).length, 1);
  backend.state.loginPollQueue = [{ id: "login-1", state: "approved", message: "", email: "u@example.com" }];
  const pollsBeforeManual = backend.state.loginPolls;
  get("login-refresh").click();
  await flush();
  assert.equal(backend.state.loginPolls, pollsBeforeManual + 1);
  assert.equal(get("signin-modal").hidden, true);
  assert.equal(activeTimers(ctx.timers).length, 0);
  assert.match(get("status").textContent, /登录成功/);

  // Explicit cancel keeps the modal on the cancelled state and stops polling.
  get("login-open").click();
  get("login-start").click();
  await flush();
  assert.equal(activeTimers(ctx.timers).length, 1);
  get("login-cancel").click();
  await flush();
  const cancelRequest = ctx.requests.find((request) => request.method === "POST" && request.url.endsWith("/accounts/login/cancel"));
  assert.deepEqual(cancelRequest.body, { id: "login-1" });
  assert.equal(get("signin-modal").hidden, false);
  assert.equal(get("login-panel").hidden, false);
  assert.match(get("login-progress").textContent, /OpenDesign 登录已取消/);
  assert.equal(get("login-start").disabled, false);
  assert.equal(get("login-refresh").hidden, true);
  assert.equal(activeTimers(ctx.timers).length, 0);
  assert.match(get("status").textContent, /已取消登录/);
  get("signin-dismiss").click();
  assert.equal(get("signin-modal").hidden, true);

  // Expiry stops polling and allows starting again.
  get("login-open").click();
  get("login-start").click();
  await flush();
  backend.state.loginPollQueue = [{ id: "login-1", state: "expired", message: "OpenDesign 登录已过期" }];
  const expiryTimer = activeTimers(ctx.timers)[0];
  expiryTimer.cleared = true;
  expiryTimer.fn();
  await flush();
  assert.equal(get("signin-modal").hidden, false);
  assert.equal(get("login-panel").hidden, false);
  assert.match(get("login-progress").textContent, /已过期/);
  assert.equal(get("login-start").disabled, false);
  assert.equal(activeTimers(ctx.timers).length, 0);
  assert.equal(get("status").className.includes("error"), true);
  get("signin-dismiss").click();

  // Closing the modal while pending cancels the pending login and stops the timer.
  get("login-open").click();
  get("login-start").click();
  await flush();
  assert.equal(activeTimers(ctx.timers).length, 1);
  const cancelsBeforeClose = ctx.requests.filter((request) => request.method === "POST" && request.url.endsWith("/accounts/login/cancel")).length;
  get("signin-close").click();
  await flush();
  assert.equal(get("signin-modal").hidden, true);
  assert.equal(activeTimers(ctx.timers).length, 0);
  const cancelsAfterClose = ctx.requests.filter((request) => request.method === "POST" && request.url.endsWith("/accounts/login/cancel"));
  assert.equal(cancelsAfterClose.length, cancelsBeforeClose + 1);
  assert.deepEqual(cancelsAfterClose[cancelsAfterClose.length - 1].body, { id: "login-1" });
  assert.match(get("status").textContent, /已取消 OpenDesign 登录/);
  assert.equal(get("signin-modal").textContent.includes("login-1"), false);

  // A failed poll keeps the key and keeps polling: the account is stored only when polled.
  get("login-open").click();
  get("login-start").click();
  await flush();
  backend.state.loginPollQueue = [403];
  const pollErrorTimer = activeTimers(ctx.timers)[0];
  pollErrorTimer.cleared = true;
  pollErrorTimer.fn();
  await flush();
  assert.equal(get("signin-status").hidden, false);
  assert.match(get("signin-status").textContent, /403/);
  assert.equal(activeTimers(ctx.timers).length, 1);
  assert.equal(ctx.localMap.get(ROOT_NAMESPACE), "test-mgmt");
  assert.equal(get("login-refresh").hidden, false);
  assert.equal(get("login-refresh").disabled, false);
  backend.state.loginPollQueue = [{ id: "login-1", state: "approved" }];
  get("login-refresh").click();
  await flush();
  assert.equal(get("signin-modal").hidden, true);
  assert.match(get("status").textContent, /登录成功/);

  // Unsafe activation URLs are dropped instead of becoming links.
  backend.state.loginStartResponse = {
    status: 201,
    body: {
      id: "login-1",
      state: "pending",
      activation_url: "javascript:alert(1)",
      user_code: "WXYZ-0000",
      expires_at: "2026-01-01T00:10:00Z",
      interval_seconds: 5
    }
  };
  get("login-open").click();
  get("login-start").click();
  await flush();
  assert.equal(get("login-link").getAttribute("href"), null);
  assert.equal(get("login-link").textContent, "未提供激活地址");
  get("signin-close").click();
  await flush();
  assert.equal(activeTimers(ctx.timers).length, 0);

  // Start failure (403) keeps the session/key and shows the error in the modal.
  backend.state.loginStartResponse = { status: 403, body: { error: "forbidden" } };
  get("login-open").click();
  get("login-start").click();
  await flush();
  assert.equal(get("signin-modal").hidden, false);
  assert.match(get("signin-status").textContent, /403/);
  assert.match(get("signin-status").textContent, /远程管理|权限/);
  assert.equal(ctx.localMap.get(ROOT_NAMESPACE), "test-mgmt");
  assert.equal(get("login-start").disabled, false);
  get("signin-dismiss").click();
});

test("DOM flow: account enable/disable, refresh models, sign out account and delete confirmation", async () => {
  const backend = scriptedBackend();
  const ctx = mountApp({ backend });
  const get = ctx.get;
  await login(ctx, "test-mgmt", true);

  // Disable / enable.
  rowAction(findRow(get, "idx-1"), "toggle").click();
  await flush();
  let statusPatch = ctx.requests.find((request) => request.method === "PATCH" && request.url.endsWith("/auth-files/status"));
  assert.deepEqual(statusPatch.body, { name: "opendesign-u.json", auth_index: "idx-1", disabled: true });
  assert.match(get("status").textContent, /已停用账号/);
  assert.match(findRow(get, "idx-1").textContent, /已停用/);
  assert.equal(get("stat-disabled").textContent, "1");
  assert.equal(rowAction(findRow(get, "idx-1"), "toggle").textContent, "启用");
  rowAction(findRow(get, "idx-1"), "toggle").click();
  await flush();
  statusPatch = ctx.requests.filter((request) => request.method === "PATCH" && request.url.endsWith("/auth-files/status")).pop();
  assert.deepEqual(statusPatch.body, { name: "opendesign-u.json", auth_index: "idx-1", disabled: false });
  assert.match(get("status").textContent, /已启用账号/);
  assert.equal(get("stat-disabled").textContent, "0");

  // Refresh models.
  rowAction(findRow(get, "idx-1"), "refresh-models").click();
  await flush();
  const refreshRequest = ctx.requests.find((request) => request.method === "POST" && request.url.endsWith("/refresh-models"));
  assert.deepEqual(refreshRequest.body, { auth_index: "idx-1" });
  assert.match(get("status").textContent, /模型列表已刷新：2 个/);

  // Sign out of the OpenDesign account (not the page session).
  rowAction(findRow(get, "idx-1"), "signout").click();
  await flush();
  const signoutRequest = ctx.requests.find((request) => request.method === "POST" && request.url.endsWith("/signout"));
  assert.deepEqual(signoutRequest.body, { auth_index: "idx-1" });
  assert.match(get("status").textContent, /已退出 OpenDesign 账号/);
  assert.equal(ctx.localMap.get(ROOT_NAMESPACE), "test-mgmt");
  assert.equal(get("app-shell").hidden, false);
  let row = findRow(get, "idx-1");
  assert.match(row.textContent, /仅 API key/);
  assert.match(row.textContent, /无配额/);
  assert.equal(rowAction(row, "quota"), null);
  assert.equal(rowAction(row, "signout"), null);

  // Delete uses an accessible confirmation modal; cancel/Escape/overlay do not delete.
  rowAction(row, "delete").click();
  assert.equal(get("delete-modal").hidden, false);
  assert.match(get("delete-message").textContent, /Work/);
  assert.match(get("delete-message").textContent, /opendesign-u\.json/);
  assert.equal(ctx.doc.activeElement, get("delete-cancel"));
  get("delete-cancel").click();
  assert.equal(get("delete-modal").hidden, true);
  assert.equal(ctx.requests.some((request) => request.method === "DELETE"), false);

  rowAction(findRow(get, "idx-1"), "delete").click();
  ctx.doc.dispatch("keydown", { key: "Escape" });
  assert.equal(get("delete-modal").hidden, true);
  assert.equal(ctx.requests.some((request) => request.method === "DELETE"), false);

  rowAction(findRow(get, "idx-1"), "delete").click();
  get("delete-modal").dispatch("click", { target: overlayTarget("delete") });
  assert.equal(get("delete-modal").hidden, true);
  assert.equal(ctx.requests.some((request) => request.method === "DELETE"), false);

  rowAction(findRow(get, "idx-1"), "delete").click();
  get("delete-confirm").click();
  await flush();
  const deleteRequest = ctx.requests.find((request) => request.method === "DELETE");
  assert.equal(deleteRequest.url, "/v0/management/auth-files?name=opendesign-u.json");
  assert.equal(get("delete-modal").hidden, true);
  assert.equal(get("accounts-body").querySelectorAll("tr[data-auth-index]").length, 1);
  assert.equal(findRow(get, "idx-1"), null);
  assert.match(get("status").textContent, /已删除账号文件/);
  assert.equal(ctx.localMap.get(ROOT_NAMESPACE), "test-mgmt");
});

test("DOM flow: insecure non-loopback HTTP disables login and never touches storage", async () => {
  const backend = scriptedBackend();
  const ctx = mountApp({
    backend,
    location: {
      protocol: "http:",
      hostname: "cpa.example.com",
      pathname: "/v0/resource/plugins/cliproxyapi-opendesign-provider/ui"
    }
  });
  const get = ctx.get;
  assert.equal(get("insecure-warning").hidden, false);
  assert.match(get("insecure-warning").textContent, /HTTPS|本机/);
  assert.equal(get("login-view").hidden, false);
  assert.equal(get("app-shell").hidden, true);
  assert.equal(get("mgmt-key").disabled, true);
  assert.equal(get("login-submit").disabled, true);
  assert.equal(get("keys-import").disabled, true);
  assert.equal(get("login-start").disabled, true);

  get("mgmt-key").value = "test-mgmt";
  submitForm(get, "auth-form");
  await flush();
  assert.equal(backend.requests.length, 0);
  assert.equal(ctx.localMap.size, 0);
  assert.equal(ctx.sessionMap.size, 0);
  assert.equal(get("login-view").hidden, false);
});

test("DOM flow: tabs, theme sync and session settings work with the shared select controller", async () => {
  const backend = scriptedBackend();
  const ctx = mountApp({ backend });
  const get = ctx.get;
  await login(ctx, "test-mgmt", true);

  // Theme selection propagates across all theme selects and their visual triggers.
  const loginTheme = get("login-theme");
  loginTheme.value = "dark";
  loginTheme.dispatch("change", {});
  assert.equal(ctx.doc.documentElement.getAttribute("data-theme"), "dark");
  assert.equal(get("theme-select").value, "dark");
  const headerTrigger = get("theme-select").parentNode.querySelector("[role='combobox']");
  assert.ok(headerTrigger);
  assert.equal(headerTrigger.querySelector(".cpa-select-text").textContent, "深色");

  // Switch to settings tab, verify session state and arrow-key tab navigation.
  const settingsTab = ctx.doc.querySelector("[data-tab='settings']");
  const accountsTab = ctx.doc.querySelector("[data-tab='accounts']");
  settingsTab.click();
  assert.equal(get("page-settings").hidden, false);
  assert.equal(get("page-accounts").hidden, true);
  assert.equal(settingsTab.getAttribute("aria-selected"), "true");
  assert.equal(settingsTab.getAttribute("aria-current"), "page");
  assert.equal(accountsTab.getAttribute("aria-selected"), "false");
  assert.equal(get("session-state").textContent, "已记住管理登录");
  settingsTab.dispatch("keydown", { key: "ArrowLeft" });
  assert.equal(get("page-accounts").hidden, false);
  assert.equal(get("page-settings").hidden, true);
  assert.equal(accountsTab.getAttribute("aria-selected"), "true");
});

test("DOM flow: embedded iframe inherits the host theme tokens", () => {
  const hostElement = {};
  const parentWindow = {
    innerWidth: 1280,
    innerHeight: 800,
    addEventListener() {},
    removeEventListener() {},
    document: {
      documentElement: {
        getAttribute(name) { return name === "data-theme" ? "dark" : null; }
      }
    }
  };
  const ctx = mountApp({
    embeddedParent: parentWindow,
    skipLogin: true
  });
  ctx.win.getComputedStyle = () => ({
    getPropertyValue(name) {
      if (name === "--bg-primary") return "#101010";
      if (name === "--text-primary") return "#fafafa";
      return "";
    }
  });
  // Re-run theme init with the simulated host window.
  ui.initTheme(ctx.win, ctx.doc);
  assert.equal(ctx.doc.documentElement.getAttribute("data-embedded"), "true");
  assert.equal(ctx.doc.documentElement.getAttribute("data-theme"), "dark");
  assert.equal(ctx.doc.documentElement.style.getPropertyValue("--bg-primary"), "#101010");
  assert.equal(ctx.doc.getElementById("login-view").hidden, false);
});

/* ------------------------------------------------------ select controller */

test("select controller commits one native change and cleans up option nodes", () => {
  const doc = createAppDom();
  const select = doc.createElement("select");
  select.id = "import-mode";
  for (const [value, label] of [["cli", "CLI"], ["provider", "Provider"]]) {
    const option = doc.createElement("option");
    option.value = value;
    option.textContent = label;
    select.appendChild(option);
  }
  select.value = "cli";
  doc.body.appendChild(select);
  let changes = 0;
  select.addEventListener("change", () => { changes += 1; });
  const win = {
    innerWidth: 390,
    innerHeight: 700,
    addEventListener() {},
    removeEventListener() {}
  };
  const controller = ui.createSelectController(win, doc);
  controller.refresh();
  const trigger = select.parentNode.children.find((child) => child.getAttribute("role") === "combobox");
  assert.ok(trigger);
  assert.equal(trigger.getAttribute("aria-expanded"), "false");
  trigger.dispatch("click", {});
  const listboxes = () => doc.body.querySelectorAll("[role='listbox']");
  const optionNodes = () => doc.body.querySelectorAll("[role='option']");
  assert.equal(listboxes().length, 1);
  const options = optionNodes();
  options[1].dispatch("mouseenter", {});
  assert.equal(options[1].className.includes("is-highlighted"), true);
  options[1].dispatch("click", {});
  assert.equal(select.value, "provider");
  assert.equal(changes, 1);
  assert.equal(listboxes().length, 0);
  assert.equal(optionNodes().length, 0);

  trigger.dispatch("keydown", { key: "ArrowDown" });
  trigger.dispatch("keydown", { key: "Escape" });
  assert.equal(select.value, "provider");
  assert.equal(changes, 1);
  assert.equal(listboxes().length, 0);

  select.disabled = true;
  controller.refresh();
  trigger.dispatch("click", {});
  assert.equal(trigger.disabled, true);
  assert.equal(listboxes().length, 0);

  select.remove();
  controller.refresh();
  assert.equal(select.parentNode, null);
  assert.equal(doc.body.querySelectorAll(".cpa-select-menu").length, 0);
});

test("DOM flow: a pending sign-in survives stray clicks, failed cancels and late approval", async () => {
  const backend = scriptedBackend();
  const ctx = mountApp({ backend });
  const get = ctx.get;
  await login(ctx, "test-mgmt", true);
  const start = async () => {
    get("login-open").click();
    get("login-start").click();
    await flush();
  };
  const cancels = () => ctx.requests.filter((request) => request.url.endsWith("/accounts/login/cancel")).length;

  await start();
  const overlay = { getAttribute: (name) => (name === "data-modal-overlay" ? "signin" : null) };
  get("signin-modal").dispatch("click", { target: overlay });
  await flush();
  assert.equal(get("signin-modal").hidden, false);
  assert.equal(cancels(), 0);

  backend.state.cancelResponse = { status: 502, body: { error: "upstream" } };
  get("login-cancel").click();
  await flush();
  assert.equal(get("signin-status").textContent, "upstream");
  assert.equal(activeTimers(ctx.timers).length, 1, "polling resumes after a failed cancel");

  // The user confirmed in the other tab just before closing the dialog.
  backend.state.cancelResponse = { status: 200, body: { id: "login-1", state: "approved" } };
  const lists = () => ctx.requests.filter((request) => request.method === "GET" && request.url.endsWith("/accounts")).length;
  const before = lists();
  get("signin-close").click();
  await flush();
  assert.equal(get("signin-modal").hidden, true);
  assert.equal(lists(), before + 1);
  assert.match(get("status").textContent, /登录成功/);
  assert.equal(activeTimers(ctx.timers).length, 0);
});

test("DOM flow: the plugin's own error message is shown", async () => {
  const backend = scriptedBackend();
  backend.state.signoutError = "无法确认 OpenDesign 已撤销登录，请重试";
  const ctx = mountApp({ backend });
  await login(ctx, "test-mgmt", true);
  const button = ctx.get("accounts-body").querySelectorAll("button").find((node) => /退出 OpenDesign/.test(node.textContent) && !node.hidden);
  button.click();
  await flush();
  assert.equal(ctx.get("status").textContent, backend.state.signoutError);
});

test("DOM flow: an account without a label is titled by its email, never by a repeated file name", async () => {
  const backend = scriptedBackend();
  backend.state.accounts[0].label = backend.state.accounts[0].name;
  const ctx = mountApp({ backend });
  await login(ctx, "test-mgmt", true);
  const { name, email, auth_index: index } = backend.state.accounts[0];
  const row = ctx.get("accounts-body").querySelectorAll("tr[data-auth-index]").find((node) => node.getAttribute("data-auth-index") === index);
  assert.equal(row.querySelector(".credential-name").textContent, email);
  assert.equal(row.querySelector(".credential-file").textContent, name);
  assert.equal(row.querySelector(".credential-meta").textContent.includes(email), false);
});
