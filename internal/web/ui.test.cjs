"use strict";

/*
 * Node built-in tests for the OpenDesign dependency-free UI.
 * Run with: node --test internal/web/ui.test.cjs
 *
 * ui.js is loaded as a CommonJS module (pure helpers) and via vm with a minimal
 * fake DOM + scripted fetch for the full management flows.
 */

const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const ui = require("./ui.js");
const DIR = __dirname;
const readAsset = (name) => fs.readFileSync(path.join(DIR, name), "utf8");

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
  assert.equal(endpoints.fieldsUrl, "/gateway/cpa/v0/management/auth-files/fields");
  assert.equal(endpoints.statusUrl, "/gateway/cpa/v0/management/auth-files/status");
});

test("deriveEndpoints works at the origin root and unknown paths", () => {
  const root = ui.deriveEndpoints({ pathname: "/v0/resource/plugins/cliproxyapi-opendesign-provider/ui" });
  assert.equal(root.prefix, "");
  assert.equal(root.accountsUrl, "/v0/management/plugins/cliproxyapi-opendesign-provider/accounts");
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

test("normalizeLoginView validates state and URLs", () => {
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
  assert.equal(view.interval_seconds, 10);
  assert.equal(ui.normalizeLoginView({ state: "bogus" }).state, "failed");
  assert.equal(ui.normalizeLoginView({ state: "pending", activation_url: "javascript:alert(1)" }).activation_url, "");
  assert.equal(ui.isSafeHttpUrl("javascript:alert(1)"), false);
  assert.equal(ui.isSafeHttpUrl("https://open-design.ai"), true);
});

test("assets contain no inline scripts, inline handlers, innerHTML or unsafe CSP patterns", () => {
  const html = readAsset("ui.html");
  const js = readAsset("ui.js");
  const css = readAsset("ui.css");
  assert.ok(!/<script(?![^>]*\bsrc=)/i.test(html), "inline script found");
  assert.ok(!/\son[a-z]+\s*=/i.test(html), "inline event handler found");
  assert.ok(!/\sstyle\s*=/i.test(html), "inline style found");
  assert.ok(!/innerHTML|outerHTML|insertAdjacentHTML|document\.write|eval\s*\(|new\s+Function/i.test(js), "unsafe DOM/eval API found");
  assert.ok(!/\.style\b/.test(js), "inline style mutation found");
  assert.ok(!/localStorage/.test(js), "management key must not be stored in localStorage");
  assert.ok(!/@import|url\s*\(\s*['"]?https?:/i.test(css), "external CSS resource found");
  assert.ok(html.includes('src="./ui.js"') && html.includes('href="./ui.css"'));
});

/* ---------------------------------------------------------------- fake DOM */

class FakeElement {
  constructor(tag, doc) {
    this.tagName = String(tag).toUpperCase();
    this.doc = doc;
    this.children = [];
    this.parentNode = null;
    this.attributes = {};
    this.listeners = {};
    this._text = "";
    this._id = "";
    this.className = "";
    this.hidden = false;
    this.disabled = false;
    this.value = "";
    this.checked = false;
    this.placeholder = "";
    this.type = "";
    this.title = "";
    this.maxLength = 0;
    this.spellcheck = true;
    this.autocomplete = "";
    this.selected = false;
    this.max = 0;
  }
  get id() { return this._id; }
  set id(value) {
    this._id = String(value);
    if (this._id && this.doc) {
      this.doc.elementsById[this._id] = this;
    }
  }
  get firstChild() { return this.children[0] || null; }
  get textContent() {
    return this._text + this.children.map((child) => child.textContent).join("");
  }
  set textContent(value) {
    this._text = String(value);
    this.children = [];
  }
  appendChild(child) {
    child.parentNode = this;
    this.children.push(child);
    return child;
  }
  removeChild(child) {
    const index = this.children.indexOf(child);
    if (index >= 0) {
      this.children.splice(index, 1);
      child.parentNode = null;
    }
    return child;
  }
  setAttribute(name, value) {
    this.attributes[name] = String(value);
    if (name === "id") this.id = value;
    if (name === "class") this.className = String(value);
    if (name === "type") this.type = String(value);
    if (name === "href") this.href = String(value);
  }
  getAttribute(name) {
    if (name === "id") return this._id || null;
    if (name === "class") return this.className || null;
    return Object.prototype.hasOwnProperty.call(this.attributes, name) ? this.attributes[name] : null;
  }
  removeAttribute(name) {
    delete this.attributes[name];
    if (name === "href") delete this.href;
  }
  addEventListener(type, fn) {
    if (!this.listeners[type]) this.listeners[type] = [];
    this.listeners[type].push(fn);
  }
  dispatch(type, event) {
    const ev = Object.assign({ type, target: this, preventDefault() {} }, event || {});
    for (const fn of (this.listeners[type] || []).slice()) {
      fn(ev);
    }
  }
  click() { this.dispatch("click"); }
}

function makeDoc() {
  const doc = {
    elementsById: {},
    createElement(tag) { return new FakeElement(tag, doc); },
    getElementById(id) { return doc.elementsById[id] || null; },
    addEventListener() {}
  };
  const app = new FakeElement("div", doc);
  app.id = "app";
  return doc;
}

function makeWin(location, fetchImpl) {
  const storage = new Map();
  const timers = [];
  const win = {
    location,
    sessionStorage: {
      getItem: (key) => (storage.has(key) ? storage.get(key) : null),
      setItem: (key, value) => storage.set(key, String(value)),
      removeItem: (key) => storage.delete(key)
    },
    fetch: fetchImpl,
    confirm: () => true,
    setTimeout: (fn, ms) => {
      timers.push({ fn, ms, cleared: false });
      return timers.length;
    },
    clearTimeout: (id) => {
      if (timers[id - 1]) timers[id - 1].cleared = true;
    }
  };
  return { win, storage, timers };
}

function makeResponse(status, payload) {
  return {
    ok: status >= 200 && status < 300,
    status,
    text: async () => (payload === undefined ? "" : JSON.stringify(payload))
  };
}

async function flush(rounds = 12) {
  for (let i = 0; i < rounds; i++) {
    await new Promise((resolve) => setImmediate(resolve));
  }
}

function findAll(root, predicate, out = []) {
  for (const child of root.children) {
    if (predicate(child)) out.push(child);
    findAll(child, predicate, out);
  }
  return out;
}

function findById(root, id) {
  return findAll(root, (node) => node.id === id)[0] || null;
}

function findButton(root, label) {
  return findAll(root, (node) => node.tagName === "BUTTON" && node.textContent === label)[0] || null;
}

/* ---------------------------------------------------------------- DOM flows */

function loadUiInVm() {
  const source = fs.readFileSync(path.join(DIR, "ui.js"), "utf8");
  const sandbox = { module: { exports: {} }, exports: {}, console, Date, Set, Promise, Math, Number, String, JSON, Array, Object, Error, encodeURIComponent, setTimeout, clearTimeout };
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(source, sandbox, { filename: "ui.js" });
  return sandbox.module.exports;
}

function scriptedBackend() {
  const requests = [];
  const state = {
    accounts: [
      {
        auth_index: "idx-1", name: "opendesign-u.json", label: "Work", mode: "chat", mode_valid: true,
        provider: "openai-compatible-opendesign", disabled: false, status: "active", signed_in: true,
        email: "u@example.com", workspace_name: "Personal", model_count: 2, model_revision: 1
      },
      {
        auth_index: "idx-2", name: "opendesign-key-a.json", label: "", mode: "responses", mode_valid: true,
        provider: "codex", disabled: false, signed_in: false, model_count: 1
      }
    ],
    loginPolls: 0
  };
  const fetchImpl = async (url, init) => {
    const body = init.body ? JSON.parse(init.body) : null;
    requests.push({ url, method: init.method, headers: init.headers, body });
    if (!init.headers || init.headers.Authorization !== "Bearer test-mgmt") {
      return makeResponse(401, { error: "unauthorized" });
    }
    if (url.endsWith("/accounts") && init.method === "GET") {
      return makeResponse(200, { accounts: state.accounts });
    }
    if (url.endsWith("/v0/management/auth-files/fields") && init.method === "PATCH") {
      const account = state.accounts.find((item) => item.name === body.name);
      if (account) account.mode = body.mode;
      return makeResponse(200, { status: "ok" });
    }
    if (url.endsWith("/accounts/quota")) {
      if (body.auth_index === "idx-1") {
        return makeResponse(200, {
          ok: true,
          stale: false,
          workspace_id: "ws-1",
          workspace_name: "Personal",
          quota: {
            subscription: { plan: "Pro" },
            summary: [{ key: "balance", label: "Balance", value: 12.5, unit: "USD", format: "currency", currency: "USD" }],
            groups: [{
              buckets: [
                { window: "5h", remainingFraction: 0.9, resetTime: "2026-01-01T05:00:00Z" },
                { window: "7d", remainingFraction: 0.8, resetTime: "2026-01-08T00:00:00Z" }
              ]
            }]
          }
        });
      }
      return makeResponse(200, { ok: false, error_code: "not_signed_in", error_message: "未登录 OpenDesign 账号；仅导入 API key 的账号没有配额信息" });
    }
    if (url.endsWith("/keys") && init.method === "POST") {
      return makeResponse(200, { imported: body.keys.length, duplicates: 0, invalid: 0, failed: 0 });
    }
    if (url.endsWith("/accounts/login") && init.method === "POST") {
      return makeResponse(201, {
        id: "login-1",
        state: "pending",
        activation_url: "https://open-design.ai/device?code=ABCD-1234",
        user_code: "ABCD-1234",
        expires_at: "2026-01-01T00:10:00Z",
        interval_seconds: 1
      });
    }
    if (url.includes("/accounts/login/status")) {
      state.loginPolls++;
      return makeResponse(200, {
        id: "login-1",
        state: "approved",
        message: "",
        email: "u@example.com",
        user_name: "User One"
      });
    }
    if (url.endsWith("/accounts/login/cancel") && init.method === "POST") {
      return makeResponse(200, { id: body.id, state: "cancelled", message: "OpenDesign 登录已取消" });
    }
    if (url.endsWith("/accounts/refresh-models") && init.method === "POST") {
      return makeResponse(200, { ok: true, changed: true, count: 2, model_revision: 2 });
    }
    if (url.endsWith("/accounts/signout") && init.method === "POST") {
      state.accounts.find(item => item.auth_index === body.auth_index).signed_in = false;
      return makeResponse(200, { ok: true, revoked: true });
    }
    if (url.includes("/v0/management/auth-files/status") && init.method === "PATCH") {
      return makeResponse(200, { status: "ok", disabled: body.disabled });
    }
    if (url.includes("/v0/management/auth-files?name=") && init.method === "DELETE") {
      return makeResponse(200, { status: "ok" });
    }
    return makeResponse(404, { error: "not found" });
  };
  return { requests, state, fetchImpl };
}

test("DOM flow: connect, accounts, quota, mode change, import, login and account actions", async () => {
  const api = loadUiInVm();
  const backend = scriptedBackend();
  const doc = makeDoc();
  const { win, storage, timers } = makeWin(
    { protocol: "https:", hostname: "cpa.example.com", pathname: "/v0/resource/plugins/cliproxyapi-opendesign-provider/ui" },
    backend.fetchImpl
  );
  api.initApp(win, doc);
  const app = doc.getElementById("app");

  const keyInput = doc.getElementById("mgmt-key");
  const connectBtn = doc.getElementById("connect-btn");
  keyInput.value = "test-mgmt";
  connectBtn.click();
  await flush();

  assert.equal(storage.get(ui.STORAGE_KEY), "test-mgmt");
  assert.ok(backend.requests.every((req) => req.headers.Authorization === "Bearer test-mgmt"));
  assert.ok(!backend.requests.some((req) => req.url.includes("test-mgmt")), "management key leaked into URL");
  assert.match(doc.getElementById("key-status").textContent, /已连接/);
  assert.equal(doc.getElementById("clear-btn").hidden, false);
  assert.match(doc.getElementById("status").textContent, /已连接/);

  let cards = findAll(app, (node) => node.className === "account");
  assert.equal(cards.length, 2);
  const firstText = cards[0].textContent;
  assert.match(firstText, /Work/);
  assert.match(firstText, /已登录/);
  assert.match(firstText, /模型 2/);
  assert.match(firstText, /Pro/);
  assert.match(firstText, /余额 12\.5 USD/);
  assert.match(firstText, /5 小时/);
  assert.match(firstText, /90%/);
  assert.match(firstText, /7 天/);
  assert.match(firstText, /80%/);
  assert.match(firstText, /重置 /);
  assert.ok(!firstText.includes("sk-amr-"), "secret leaked into account text");
  assert.match(cards[1].textContent, /仅 API key/);
  assert.match(cards[1].textContent, /仅 API key，没有配额信息/);
  const progressBars = findAll(cards[0], (node) => node.tagName === "PROGRESS");
  assert.equal(progressBars.length, 2);
  assert.equal(progressBars[0].value, 0.9);

  // Mode change via select.
  const modeSelect = findAll(cards[0], (node) => node.tagName === "SELECT")[0];
  assert.equal(modeSelect.value, "chat");
  modeSelect.value = "messages";
  modeSelect.dispatch("change");
  await flush();
  const patch = backend.requests.find((req) => req.method === "PATCH" && req.url.endsWith("/auth-files/fields"));
  assert.deepEqual(patch.body, { name: "opendesign-u.json", mode: "messages" });
  assert.match(doc.getElementById("status").textContent, /已切换模式/);
  cards = findAll(app, (node) => node.className === "account");
  assert.equal(findAll(cards[0], (node) => node.tagName === "SELECT")[0].value, "messages");

  // Import keys: client dedupes, server counts returned, textarea cleared.
  const keysInput = doc.getElementById("keys-input");
  keysInput.value = "sk-amr-new1\nsk-amr-new1\nbad key";
  doc.getElementById("keys-label").value = "Batch";
  doc.getElementById("keys-mode").value = "messages";
  doc.getElementById("import-btn").click();
  await flush();
  const importReq = backend.requests.find((req) => req.method === "POST" && req.url.endsWith("/keys"));
  assert.deepEqual(importReq.body, { keys: ["sk-amr-new1"], mode: "messages", label: "Batch" });
  assert.equal(keysInput.value, "");
  assert.match(doc.getElementById("status").textContent, /导入 1 个，重复 1 个，无效 1 个/);
  assert.ok(!app.textContent.includes("sk-amr-new1"), "imported key leaked into page");

  // Start sign-in: code and activation URL are shown by the page itself.
  doc.getElementById("login-mode").value = "responses";
  doc.getElementById("login-start").click();
  await flush();
  const loginReq = backend.requests.find((req) => req.method === "POST" && req.url.endsWith("/accounts/login"));
  assert.deepEqual(loginReq.body, { mode: "responses" });
  const loginPanel = doc.getElementById("login-panel");
  assert.equal(loginPanel.hidden, false);
  assert.equal(doc.getElementById("login-code").textContent, "ABCD-1234");
  const loginLink = doc.getElementById("login-link");
  assert.equal(loginLink.getAttribute("href"), "https://open-design.ai/device?code=ABCD-1234");
  assert.equal(loginLink.textContent, "https://open-design.ai/device?code=ABCD-1234");
  assert.match(doc.getElementById("login-progress").textContent, /等待/);
  assert.equal(timers.length, 1);
  assert.equal(timers[0].ms, 1000);

  // Poll once: approved, panel hidden, accounts reloaded.
  timers[0].fn();
  await flush();
  assert.ok(backend.requests.some((req) => req.url.includes("/accounts/login/status?id=login-1")));
  assert.equal(loginPanel.hidden, true);
  assert.match(doc.getElementById("status").textContent, /登录成功/);

  // Start again and cancel.
  doc.getElementById("login-start").click();
  await flush();
  assert.equal(loginPanel.hidden, false);
  doc.getElementById("login-cancel").click();
  await flush();
  const cancelReq = backend.requests.find((req) => req.method === "POST" && req.url.endsWith("/accounts/login/cancel"));
  assert.deepEqual(cancelReq.body, { id: "login-1" });
  assert.match(doc.getElementById("login-progress").textContent, /已取消/);
  assert.equal(loginPanel.hidden, false);

  // Account actions: toggle, refresh models, sign out, delete.
  cards = findAll(app, (node) => node.className === "account");
  findButton(cards[0], "停用").click();
  await flush();
  const statusPatch = backend.requests.find((req) => req.method === "PATCH" && req.url.endsWith("/auth-files/status"));
  assert.deepEqual(statusPatch.body, { name: "opendesign-u.json", auth_index: "idx-1", disabled: true });

  cards = findAll(app, (node) => node.className === "account");
  findButton(cards[0], "刷新模型").click();
  await flush();
  const refreshReq = backend.requests.find((req) => req.method === "POST" && req.url.endsWith("/refresh-models"));
  assert.deepEqual(refreshReq.body, { auth_index: "idx-1" });
  assert.match(doc.getElementById("status").textContent, /模型列表已刷新：2 个/);

  // Refresh quota button forces a fresh fetch.
  const beforeQuota = backend.requests.filter((req) => req.url.endsWith("/accounts/quota")).length;
  cards = findAll(app, (node) => node.className === "account");
  findButton(cards[0], "刷新配额").click();
  await flush();
  const quotaRequests = backend.requests.filter((req) => req.url.endsWith("/accounts/quota"));
  assert.equal(quotaRequests.length, beforeQuota + 1);
  assert.equal(quotaRequests[quotaRequests.length - 1].body.force, true);

  cards = findAll(app, (node) => node.className === "account");
  findButton(cards[0], "退出登录").click();
  await flush();
  const signoutReq = backend.requests.find((req) => req.method === "POST" && req.url.endsWith("/signout"));
  assert.deepEqual(signoutReq.body, { auth_index: "idx-1" });
  assert.match(doc.getElementById("status").textContent, /已退出登录/);

  cards = findAll(app, (node) => node.className === "account");
  assert.equal(findButton(cards[0], "退出登录").hidden, true);
  assert.equal(findButton(cards[0], "刷新配额").hidden, true);
  findButton(cards[0], "删除").click();
  await flush();
  const deleteReq = backend.requests.find((req) => req.method === "DELETE");
  assert.equal(deleteReq.url, "/v0/management/auth-files?name=opendesign-u.json");

  // Clear key wipes the tab session and account list.
  doc.getElementById("clear-btn").click();
  await flush();
  assert.equal(storage.has(ui.STORAGE_KEY), false);
  assert.equal(findAll(app, (node) => node.className === "account").length, 0);
  assert.match(doc.getElementById("key-status").textContent, /未连接/);
});

test("DOM flow: invalid management key is rejected and never stored", async () => {
  const api = loadUiInVm();
  const backend = scriptedBackend();
  const doc = makeDoc();
  const { win, storage } = makeWin(
    { protocol: "http:", hostname: "127.0.0.1", pathname: "/v0/resource/plugins/cliproxyapi-opendesign-provider/ui" },
    async () => makeResponse(401, { error: "unauthorized" })
  );
  api.initApp(win, doc);
  const keyInput = doc.getElementById("mgmt-key");
  keyInput.value = "wrong-key";
  doc.getElementById("connect-btn").click();
  await flush();
  assert.equal(storage.has(ui.STORAGE_KEY), false);
  assert.match(doc.getElementById("status").textContent, /无效或已过期/);
  assert.match(doc.getElementById("key-status").textContent, /未连接/);
  assert.ok(backend.requests.length === 0);
});

test("DOM flow: restored session from sessionStorage is verified and used", async () => {
  const api = loadUiInVm();
  const backend = scriptedBackend();
  const doc = makeDoc();
  const { win, storage } = makeWin(
    { protocol: "https:", hostname: "cpa.example.com", pathname: "/v0/resource/plugins/cliproxyapi-opendesign-provider/ui" },
    backend.fetchImpl
  );
  storage.set(ui.STORAGE_KEY, "test-mgmt");
  api.initApp(win, doc);
  await flush();
  assert.equal(doc.getElementById("key-status").textContent.includes("已连接"), true);
  assert.equal(findAll(doc.getElementById("app"), (node) => node.className === "account").length, 2);
});

test("DOM flow: insecure non-loopback HTTP disables all actions", async () => {
  const api = loadUiInVm();
  const backend = scriptedBackend();
  const doc = makeDoc();
  const { win } = makeWin(
    { protocol: "http:", hostname: "cpa.example.com", pathname: "/v0/resource/plugins/cliproxyapi-opendesign-provider/ui" },
    backend.fetchImpl
  );
  api.initApp(win, doc);
  assert.match(doc.getElementById("status").textContent, /禁用操作/);
  assert.equal(doc.getElementById("mgmt-key").disabled, true);
  assert.equal(doc.getElementById("connect-btn").disabled, true);
  assert.equal(doc.getElementById("import-btn").disabled, true);
  assert.equal(doc.getElementById("login-start").disabled, true);
  assert.equal(backend.requests.length, 0);
});
