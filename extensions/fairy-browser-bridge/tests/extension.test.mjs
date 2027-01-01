import test from "node:test";
import assert from "node:assert/strict";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { computeAuthResponse, detectBrowserName, encodeBase64Url, parsePairingCode } from "../protocol.js";
import { isAllowedNavigationURL } from "../ssrf.js";
import { ALLOWED_CDP_METHODS, FairyTabManager } from "../tab-manager.js";
import { createBridgeRuntime } from "../background.js";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const EXT_ROOT = path.resolve(__dirname, "..");

function walkExtensionRuntimeFiles(dir, files = []) {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    if (entry.name === "tests" || entry.name === ".DS_Store") continue;
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      walkExtensionRuntimeFiles(full, files);
    } else if (entry.isFile()) {
      files.push(full);
    }
  }
  return files;
}

function makePairingCode(port, secretBytes) {
  const buf = new Uint8Array(34);
  buf[0] = (port >>> 8) & 0xff;
  buf[1] = port & 0xff;
  buf.set(secretBytes, 2);
  return `FRY1-${encodeBase64Url(buf)}`;
}

// ---------------------------------------------------------------------------
// 1. Manifest, Locales, Size Budget, Zero Jargon & Zero System-Blue Scan
// ---------------------------------------------------------------------------

test("manifest.json uses minimal MV3 permissions and respects < 60,000 B runtime budget", () => {
  const manifest = JSON.parse(fs.readFileSync(path.join(EXT_ROOT, "manifest.json"), "utf8"));
  assert.equal(manifest.manifest_version, 3);
  assert.equal(manifest.minimum_chrome_version, "116");
  assert.equal(manifest.default_locale, "en");
  assert.deepEqual(manifest.permissions, ["debugger", "tabs", "tabGroups", "storage", "alarms"]);
  assert.equal(manifest.host_permissions, undefined);
  assert.equal(JSON.stringify(manifest).includes("<all_urls>"), false);

  const runtimeFiles = walkExtensionRuntimeFiles(EXT_ROOT);
  const totalBytes = runtimeFiles.reduce((sum, f) => sum + fs.statSync(f).size, 0);
  assert.ok(totalBytes > 10_000 && totalBytes < 60_000, `Expected lightweight package < 60,000 B, got ${totalBytes} bytes`);
});

test("_locales EN and ZH_CN have 100% key parity, zero Han in EN, and zero technical jargon", () => {
  const en = JSON.parse(fs.readFileSync(path.join(EXT_ROOT, "_locales/en/messages.json"), "utf8"));
  const zh = JSON.parse(fs.readFileSync(path.join(EXT_ROOT, "_locales/zh_CN/messages.json"), "utf8"));

  const enKeys = Object.keys(en).sort();
  const zhKeys = Object.keys(zh).sort();
  assert.deepEqual(enKeys, zhKeys);

  const forbiddenJargon = /\b(cdp|websocket|token|hmac|port|127\.0\.0\.1|mv3|loopback|nonce|ssrf)\b/i;
  const hanRegex = /[\u4e00-\u9fff]/;

  for (const key of enKeys) {
    const enMsg = en[key]?.message || "";
    const zhMsg = zh[key]?.message || "";
    assert.ok(enMsg.length > 0, `Empty EN message for ${key}`);
    assert.ok(zhMsg.length > 0, `Empty ZH message for ${key}`);
    assert.equal(hanRegex.test(enMsg), false, `Han character leaked into EN key ${key}: ${enMsg}`);
    assert.equal(forbiddenJargon.test(enMsg), false, `Technical jargon in EN key ${key}: ${enMsg}`);
    assert.equal(forbiddenJargon.test(zhMsg), false, `Technical jargon in ZH key ${key}: ${zhMsg}`);
  }

  const popupHtml = fs.readFileSync(path.join(EXT_ROOT, "popup.html"), "utf8");
  assert.equal(forbiddenJargon.test(popupHtml), false, "Technical jargon found in popup.html");
  assert.equal(/https?:\/\//i.test(popupHtml), false, "External remote resource URL found in popup.html");
});

test("popup.css strictly enforces monochrome palette with zero system-blue colors", () => {
  const css = fs.readFileSync(path.join(EXT_ROOT, "popup.css"), "utf8");
  const systemBluePatterns = [
    /#007aff/i,
    /#0a84ff/i,
    /#0066cc/i,
    /#0051d5/i,
    /#3b82f6/i,
    /#2563eb/i,
    /rgb\(\s*0\s*,\s*122\s*,\s*255\s*\)/i,
    /rgb\(\s*10\s*,\s*132\s*,\s*255\s*\)/i,
    /\b(dodgerblue|royalblue|deepskyblue|cornflowerblue)\b/i,
  ];
  for (const pat of systemBluePatterns) {
    assert.equal(pat.test(css), false, `System blue color matched in popup.css: ${pat}`);
  }
});

// ---------------------------------------------------------------------------
// 2. Pairing Code Parsing & HMAC-SHA256 Challenge-Response (P2-3)
// ---------------------------------------------------------------------------

test("parsePairingCode validates FRY1 46-char payload and uniformly throws invalid_pairing_code", () => {
  const secret = crypto.randomBytes(32);
  const code = makePairingCode(54321, secret);
  assert.equal(code.slice(5).length, 46);
  const parsed = parsePairingCode(code);

  assert.equal(parsed.version, 1);
  assert.equal(parsed.port, 54321);
  assert.equal(parsed.wsUrl, "ws://127.0.0.1:54321/relay");
  assert.equal(parsed.wsUrl.includes("?"), false);
  assert.deepEqual(Buffer.from(parsed.secretBytes), secret);

  for (const bad of [
    "",
    "FRY2-abc",
    "FRY1-" + "A".repeat(45),
    "FRY1-" + "A".repeat(47),
    "ws://192.168.1.5:8080/relay",
    makePairingCode(80, secret),
    makePairingCode(0, secret),
    makePairingCode(1023, secret),
    makePairingCode(45000, new Uint8Array(32)),
  ]) {
    assert.throws(() => parsePairingCode(bad), /^Error: invalid_pairing_code$/);
  }
});

test("computeAuthResponse matches Node HMAC-SHA256(secret, nonce|extensionId)", async () => {
  const secret = crypto.randomBytes(32);
  const nonce = crypto.randomBytes(32).toString("hex");
  const extensionId = "abcdefghijklmnopabcdefghijklmnop";

  const got = await computeAuthResponse(new Uint8Array(secret), nonce, extensionId);
  const expected = crypto.createHmac("sha256", secret).update(`${nonce}|${extensionId}`).digest("hex");
  assert.equal(got, expected);
  assert.equal(got.length, 64);

  await assert.rejects(() => computeAuthResponse(new Uint8Array(secret), nonce, "invalid-id"), /invalid_extension_id/);
  await assert.rejects(() => computeAuthResponse(new Uint8Array(16), nonce, extensionId), /invalid_secret/);
});

test("detectBrowserName identifies Chrome, Edge, Arc, Brave, and Vivaldi", () => {
  assert.equal(detectBrowserName("Mozilla/5.0 ... Edg/131.0"), "Microsoft Edge");
  assert.equal(detectBrowserName("Mozilla/5.0 ... Vivaldi/7.0"), "Vivaldi");
  assert.equal(detectBrowserName("Mozilla/5.0", [{ brand: "Brave" }]), "Brave");
  assert.equal(detectBrowserName("Mozilla/5.0", [{ brand: "Arc" }]), "Arc");
  assert.equal(detectBrowserName("Mozilla/5.0 Chrome/131.0", [{ brand: "Google Chrome" }]), "Google Chrome");
});

// ---------------------------------------------------------------------------
// 3. SSRF Scheme, Private/Special Ranges & Blob Subresource Guard (P2-1, P2-3)
// ---------------------------------------------------------------------------

test("isAllowedNavigationURL blocks non-http(s), credentials, private/special IPv4/IPv6, and private blob URLs", () => {
  const allowed = [
    "https://example.com",
    "https://portal.example.org/orders?id=42",
    "http://93.184.216.34/index.html",
  ];
  for (const url of allowed) {
    assert.equal(isAllowedNavigationURL(url), true, `Expected allowed: ${url}`);
  }

  assert.equal(isAllowedNavigationURL("about:blank", { allowBlank: false }), false);
  assert.equal(isAllowedNavigationURL("about:blank", { allowBlank: true }), true);
  assert.equal(isAllowedNavigationURL("data:image/png;base64,AA==", { isSubresource: false }), false);
  assert.equal(isAllowedNavigationURL("data:image/png;base64,AA==", { isSubresource: true }), true);
  assert.equal(isAllowedNavigationURL("blob:https://example.com/1234", { isSubresource: false }), false);
  assert.equal(isAllowedNavigationURL("blob:https://example.com/1234", { isSubresource: true }), true);
  assert.equal(isAllowedNavigationURL("blob:http://127.0.0.1:8080/secret", { isSubresource: true }), false);
  assert.equal(isAllowedNavigationURL("blob:null/1234", { isSubresource: true }), false);

  const blocked = [
    "",
    "file:///etc/passwd",
    "chrome://settings",
    "edge://settings",
    "chrome-extension://abcdefghijklmnopabcdefghijklmnop/popup.html",
    "javascript:alert(1)",
    "https://user:pass@example.com/",
    "http://localhost:8080/",
    "http://sub.localhost/",
    "http://printer.local/",
    "http://metadata.google.internal/computeMetadata/v1/",
    "http://127.0.0.1:9222/json",
    "http://10.0.0.1/",
    "http://172.16.0.1/",
    "http://172.31.255.254/",
    "http://192.0.0.1/",
    "http://192.168.1.1/",
    "http://198.18.0.1/",
    "http://198.19.255.254/",
    "http://169.254.169.254/latest/meta-data/",
    "http://100.64.0.1/",
    "http://0.0.0.0/",
    "http://0x7f000001/",
    "http://2130706433/",
    "http://0177.0.0.1/",
    "http://[::1]/",
    "http://[::ffff:127.0.0.1]/",
    "http://[::ffff:7f00:1]/",
    "http://[::ffff:93.184.216.34]/",
    "http://[::ffff:0:127.0.0.1]/",
    "http://[::ffff:0:169.254.169.254]/",
    "http://[::ffff:0:93.184.216.34]/",
    "http://[100::1]/",
    "http://[fe80::1]/",
    "http://[fc00::1]/",
    "http://[64:ff9b::1]/",
  ];
  for (const url of blocked) {
    assert.equal(isAllowedNavigationURL(url), false, `Expected blocked: ${url}`);
  }
});

// ---------------------------------------------------------------------------
// 4. Mock Chrome Helper
// ---------------------------------------------------------------------------

function createMockChrome({
  failFetchEnable = false,
  failSetAutoAttach = false,
  failTabsGroup = null,
  failTabsMove = null,
  onTabsCreate = null,
  storageLocalDelayMs = 0,
  storageSessionGetPromise = null,
  debuggerAttachDelayMs = 0,
} = {}) {
  let nextTabId = 100;
  let nextGroupId = 10;
  const tabs = new Map([
    [1, { id: 1, url: "https://mail.personal.example", title: "Personal Inbox", groupId: -1, windowId: 1 }],
    [2, { id: 2, url: "https://bank.personal.example", title: "Personal Bank", groupId: 99, windowId: 1 }],
  ]);
  const groups = new Map([[99, { id: 99, title: "Work", color: "blue", windowId: 1 }]]);
  const localStore = new Map();
  const sessionStore = new Map();
  const callLog = [];
  const listeners = {
    tabsOnCreated: [],
    tabsOnUpdated: [],
    tabsOnDetached: [],
    tabsOnRemoved: [],
    tabGroupsOnRemoved: [],
    debuggerOnDetach: [],
    debuggerOnEvent: [],
    runtimeOnMessage: [],
  };

  const api = {
    runtime: {
      id: "abcdefghijklmnopabcdefghijklmnop",
      getManifest: () => ({ version: "1.0.0" }),
      onStartup: { addListener() {} },
      onInstalled: { addListener() {} },
      onMessage: { addListener(fn) { listeners.runtimeOnMessage.push(fn); } },
    },
    action: {
      async setBadgeText() {},
    },
    alarms: {
      create() {},
      onAlarm: { addListener() {} },
    },
    storage: {
      local: {
        async get(keys) {
          if (storageLocalDelayMs > 0) await new Promise((r) => setTimeout(r, storageLocalDelayMs));
          const out = {};
          for (const k of keys) out[k] = localStore.get(k);
          return out;
        },
        async set(obj) {
          for (const [k, v] of Object.entries(obj)) localStore.set(k, v);
        },
        async remove(keys) {
          for (const k of keys) localStore.delete(k);
        },
      },
      session: {
        async get(keys) {
          if (storageSessionGetPromise) await storageSessionGetPromise;
          const out = {};
          for (const k of keys) out[k] = sessionStore.get(k);
          return out;
        },
        async set(obj) {
          for (const [k, v] of Object.entries(obj)) sessionStore.set(k, v);
        },
      },
    },
    tabs: {
      onCreated: { addListener(fn) { listeners.tabsOnCreated.push(fn); } },
      onUpdated: { addListener(fn) { listeners.tabsOnUpdated.push(fn); } },
      onDetached: { addListener(fn) { listeners.tabsOnDetached.push(fn); } },
      onRemoved: { addListener(fn) { listeners.tabsOnRemoved.push(fn); } },
      async create(opts) {
        const id = nextTabId++;
        const windowId = opts.windowId ?? 1;
        callLog.push({ op: "tabs.create", id, url: opts.url, active: opts.active, windowId: opts.windowId });
        const tab = { id, url: opts.url, title: "", groupId: -1, windowId, active: !!opts.active };
        tabs.set(id, tab);
        if (onTabsCreate) await onTabsCreate(tab);
        return { ...tab };
      },
      async get(id) {
        const t = tabs.get(id);
        if (!t) throw new Error("No tab");
        return { ...t };
      },
      async move(id, { windowId, index }) {
        if (typeof failTabsMove === "function" && failTabsMove(id, windowId)) {
          throw new Error("Cannot move popup tab across windows");
        }
        const t = tabs.get(id);
        if (!t) throw new Error("No tab");
        if (typeof windowId === "number") t.windowId = windowId;
        callLog.push({ op: "tabs.move", id, windowId, index });
        return { ...t };
      },
      async group({ tabIds, groupId }) {
        if (typeof failTabsGroup === "function" && failTabsGroup(tabIds, groupId)) {
          throw new Error("Cannot group tab from popup window");
        }
        const gid = groupId ?? nextGroupId++;
        const firstTab = tabs.get(tabIds[0]);
        if (!groups.has(gid)) groups.set(gid, { id: gid, title: "", color: "grey", windowId: firstTab?.windowId ?? 1 });
        for (const tid of tabIds) {
          const t = tabs.get(tid);
          if (t) t.groupId = gid;
        }
        callLog.push({ op: "tabs.group", tabIds, groupId: gid });
        return gid;
      },
      async update(id, patch) {
        const t = tabs.get(id);
        if (!t) throw new Error("No tab");
        Object.assign(t, patch);
        callLog.push({ op: "tabs.update", id, patch });
        return { ...t };
      },
      async remove(id) {
        tabs.delete(id);
        callLog.push({ op: "tabs.remove", id });
      },
    },
    tabGroups: {
      TAB_GROUP_ID_NONE: -1,
      onRemoved: { addListener(fn) { listeners.tabGroupsOnRemoved.push(fn); } },
      async get(gid) {
        const g = groups.get(gid);
        if (!g) throw new Error("No group");
        return { ...g };
      },
      async update(gid, patch) {
        const g = groups.get(gid);
        if (!g) throw new Error("No group");
        Object.assign(g, patch);
        callLog.push({ op: "tabGroups.update", gid, patch });
        return { ...g };
      },
    },
    windows: {
      async update(windowId, patch) {
        callLog.push({ op: "windows.update", windowId, patch });
      },
    },
    debugger: {
      onDetach: { addListener(fn) { listeners.debuggerOnDetach.push(fn); } },
      onEvent: { addListener(fn) { listeners.debuggerOnEvent.push(fn); } },
      async attach(target, version) {
        if (debuggerAttachDelayMs > 0) await new Promise((r) => setTimeout(r, debuggerAttachDelayMs));
        callLog.push({ op: "debugger.attach", tabId: target.tabId, version });
      },
      async detach(target) {
        callLog.push({ op: "debugger.detach", tabId: target.tabId });
      },
      async sendCommand(target, method, params) {
        callLog.push({ op: "debugger.sendCommand", tabId: target.tabId, sessionId: target.sessionId, method, params });
        if (failFetchEnable && method === "Fetch.enable") {
          throw new Error("Fetch.enable rejected");
        }
        if (failSetAutoAttach && method === "Target.setAutoAttach") {
          throw new Error("Target.setAutoAttach rejected");
        }
        if (method === "Page.navigate" && params?.url) {
          const t = tabs.get(target.tabId);
          if (t) t.url = params.url;
        }
        return { ok: true };
      },
    },
  };

  return { api, tabs, groups, localStore, sessionStore, callLog, listeners };
}

// ---------------------------------------------------------------------------
// 5. P0-1, P0-2, P1-1, P1-3, P1-4, P2-1, P2-2 Tab Manager Tests
// ---------------------------------------------------------------------------

test("FairyTabManager enforces blank-first order, Fairy group isolation, and auto-detach on drag-out", async () => {
  const { api, tabs, callLog } = createMockChrome();
  const events = [];
  const mgr = new FairyTabManager(api, {
    onEvent: (ev) => events.push(ev),
    onFetchCheck: async ({ url }) => !url.includes("evil-redirect.example"),
    idleDetachMs: 0,
  });

  // Personal tabs 1 and 2 must NEVER be listed or accessible
  const initialList = await mgr.listManagedTabs();
  assert.deepEqual(initialList.tabs, []);
  await assert.rejects(() => mgr.sendCDP(1, "Page.captureScreenshot"), { code: "TAB_NOT_MANAGED" });
  await assert.rejects(() => mgr.closeManagedTab(2), { code: "TAB_NOT_MANAGED" });

  // Blank-first creation order
  const created = await mgr.createManagedTab("https://example.com/dashboard");
  const tabId = Number(created.tab_id);
  const ops = callLog.map((c) => (c.op === "debugger.sendCommand" ? c.method : c.op));
  assert.equal(callLog[ops.indexOf("tabs.create")].url, "about:blank");
  assert.ok(ops.indexOf("tabs.create") < ops.indexOf("tabs.group"));
  assert.ok(ops.indexOf("tabs.group") < ops.indexOf("tabGroups.update"));
  assert.ok(ops.indexOf("tabGroups.update") < ops.indexOf("debugger.attach"));
  assert.ok(ops.indexOf("debugger.attach") < ops.indexOf("Fetch.enable"));
  assert.ok(ops.indexOf("Fetch.enable") < ops.indexOf("Target.setAutoAttach"));
  assert.ok(ops.indexOf("Target.setAutoAttach") < ops.indexOf("Page.navigate"));

  // Fetch.requestPaused blocks local SSRF, empty resourceType data/blob, private blob, and desktop-denied redirects
  callLog.length = 0;
  await mgr.handleDebuggerEvent({ tabId }, "Fetch.requestPaused", { requestId: "r1", resourceType: "Document", request: { url: "http://127.0.0.1:8080/admin" } });
  await mgr.handleDebuggerEvent({ tabId }, "Fetch.requestPaused", { requestId: "r2", resourceType: "Document", request: { url: "https://evil-redirect.example/x" } });
  await mgr.handleDebuggerEvent({ tabId }, "Fetch.requestPaused", { requestId: "r3", resourceType: "", request: { url: "data:text/html,<h1>x</h1>" } });
  await mgr.handleDebuggerEvent({ tabId }, "Fetch.requestPaused", { requestId: "r4", resourceType: "Script", request: { url: "blob:http://127.0.0.1:8080/abc" } });
  await mgr.handleDebuggerEvent({ tabId }, "Fetch.requestPaused", { requestId: "r5", resourceType: "Document", request: { url: "https://example.com/ok" } });
  assert.equal(callLog[0].method, "Fetch.failRequest");
  assert.equal(callLog[1].method, "Fetch.failRequest");
  assert.equal(callLog[2].method, "Fetch.failRequest");
  assert.equal(callLog[3].method, "Fetch.failRequest");
  assert.equal(callLog[4].method, "Fetch.continueRequest");

  // Drag out -> auto-detach + human_takeover
  tabs.get(tabId).groupId = -1;
  await mgr.handleTabUpdated(tabId, { groupId: -1 }, tabs.get(tabId));
  assert.equal(mgr.managedTabCount, 0);
  assert.ok(events.some((e) => e.type === "human_takeover" && e.reason === "tab_moved_out_of_group"));
});

test("P0-1: Target.setAutoAttach fails closed, nested OOPIF recurses setAutoAttach, target=_blank is contained, and tabGroups.onRemoved cleans all", async () => {
  // 1. Target.setAutoAttach failure closes tab fail-closed
  const failMock = createMockChrome({ failSetAutoAttach: true });
  const failMgr = new FairyTabManager(failMock.api, { idleDetachMs: 0 });
  await assert.rejects(() => failMgr.createManagedTab("https://example.com"), /Target\.setAutoAttach rejected/);
  assert.equal(failMgr.managedTabCount, 0);
  assert.equal(failMock.tabs.size, 2);

  // 2. Nested OOPIF recursive setAutoAttach
  const { api, tabs, groups, callLog } = createMockChrome();
  const events = [];
  const mgr = new FairyTabManager(api, { onEvent: (e) => events.push(e), idleDetachMs: 0 });
  const created = await mgr.createManagedTab("https://example.com");
  const tabId = Number(created.tab_id);

  callLog.length = 0;
  await mgr.handleDebuggerEvent(
    { tabId },
    "Target.attachedToTarget",
    { sessionId: "child-oopif-1", waitingForDebugger: true, targetInfo: { targetId: "t-1", type: "iframe" } },
  );
  const childCalls = callLog.filter((c) => c.sessionId === "child-oopif-1").map((c) => c.method);
  assert.deepEqual(childCalls, ["Fetch.enable", "Target.setAutoAttach", "Runtime.runIfWaitingForDebugger"]);

  // 3. target="_blank" / window.open escape: blocked SSRF tab is removed; allowed tab is adopted into Fairy group
  tabs.set(201, { id: 201, openerTabId: tabId, pendingUrl: "http://127.0.0.1:9222/json", groupId: -1, windowId: 1 });
  await mgr.handleTabCreated(tabs.get(201));
  assert.equal(tabs.has(201), false);
  assert.equal(mgr.managedTabCount, 1);

  tabs.set(202, { id: 202, openerTabId: tabId, pendingUrl: "https://sub.example.com/popup", groupId: -1, windowId: 1 });
  await mgr.handleTabCreated(tabs.get(202));
  assert.equal(mgr.managedTabCount, 2);
  assert.equal(tabs.get(202).groupId, mgr.fairyGroupId);

  // Unrelated user-opened tab (openerTabId=1) is never touched
  tabs.set(203, { id: 203, openerTabId: 1, pendingUrl: "https://personal.example", groupId: -1, windowId: 1 });
  await mgr.handleTabCreated(tabs.get(203));
  assert.equal(mgr.managedTabCount, 2);

  // 4. tabGroups.onRemoved atomically detaches & forgets all managed tabs and clears fairyGroupId
  const gid = mgr.fairyGroupId;
  groups.delete(gid);
  events.length = 0;
  await mgr.handleTabGroupRemoved({ id: gid });
  assert.equal(mgr.fairyGroupId, null);
  assert.equal(mgr.managedTabCount, 0);
  const groupRemovedEvents = events.filter((e) => e.type === "human_takeover" && e.reason === "tab_group_removed");
  assert.equal(groupRemovedEvents.length, 2);
});

test("P0-2: cdp.send enforces 16-method allowlist, URL/file-path checks, and registered child sessionId only", async () => {
  assert.equal(ALLOWED_CDP_METHODS.size, 16);
  const { api } = createMockChrome();
  const mgr = new FairyTabManager(api, { idleDetachMs: 0 });
  const created = await mgr.createManagedTab("https://example.com");
  const tabId = Number(created.tab_id);

  // Disallowed CDP methods rejected
  await assert.rejects(() => mgr.sendCDP(tabId, "Network.getAllCookies", {}), { code: "CDP_METHOD_NOT_ALLOWED" });
  await assert.rejects(() => mgr.sendCDP(tabId, "Page.addScriptToEvaluateOnNewDocument", { source: "alert(1)" }), { code: "CDP_METHOD_NOT_ALLOWED" });
  await assert.rejects(() => mgr.sendCDP(tabId, "Target.getTargets", {}), { code: "CDP_METHOD_NOT_ALLOWED" });

  // Page.navigate enforces SSRF
  await assert.rejects(() => mgr.sendCDP(tabId, "Page.navigate", { url: "file:///etc/passwd" }), { code: "ssrf_blocked" });
  await assert.rejects(() => mgr.sendCDP(tabId, "Page.navigate", { url: "http://127.0.0.1:8080" }), { code: "ssrf_blocked" });
  await mgr.sendCDP(tabId, "Page.navigate", { url: "https://example.org/ok" });

  // DOM.setFileInputFiles validates 1..10 non-empty absolute paths without NUL bytes
  await assert.rejects(() => mgr.sendCDP(tabId, "DOM.setFileInputFiles", { files: [] }), { code: "INVALID_CDP_PARAMS" });
  await assert.rejects(() => mgr.sendCDP(tabId, "DOM.setFileInputFiles", { files: ["relative/path.txt"] }), { code: "INVALID_CDP_PARAMS" });
  await assert.rejects(() => mgr.sendCDP(tabId, "DOM.setFileInputFiles", { files: ["/tmp/a\0b.txt"] }), { code: "INVALID_CDP_PARAMS" });
  await assert.rejects(
    () => mgr.sendCDP(tabId, "DOM.setFileInputFiles", { files: Array.from({ length: 11 }, (_, i) => `/tmp/f${i}.txt`) }),
    { code: "INVALID_CDP_PARAMS" },
  );
  await mgr.sendCDP(tabId, "DOM.setFileInputFiles", { backendNodeId: 1, files: ["/Users/zane/Documents/report.pdf"] });

  // sessionId must be undefined or a registered child session
  await assert.rejects(() => mgr.sendCDP(tabId, "Runtime.evaluate", { expression: "1" }, "forged-sid"), { code: "CDP_SESSION_NOT_ALLOWED" });
  await mgr.handleDebuggerEvent(
    { tabId },
    "Target.attachedToTarget",
    { sessionId: "child-ok-1", waitingForDebugger: false, targetInfo: { targetId: "t-ok", type: "iframe" } },
  );
  await mgr.sendCDP(tabId, "Runtime.evaluate", { expression: "1" }, "child-ok-1");
  await mgr.handleDebuggerEvent({ tabId }, "Target.detachedFromTarget", { sessionId: "child-ok-1" });
  await assert.rejects(() => mgr.sendCDP(tabId, "Runtime.evaluate", { expression: "1" }, "child-ok-1"), { code: "CDP_SESSION_NOT_ALLOWED" });
});

test("P1-1: Multi-tab creation race does not evict initializing tab and preserves Fairy group windowId", async () => {
  let mgr;
  const { api, groups, callLog } = createMockChrome({
    onTabsCreate: async (tab) => {
      // Simulate Chrome firing tabs.onUpdated(groupId=-1) before tabs.group finishes
      if (mgr) await mgr.handleTabUpdated(tab.id, { status: "loading" }, tab);
    },
  });
  mgr = new FairyTabManager(api, { idleDetachMs: 0 });
  const t1 = await mgr.createManagedTab("https://example.com/1");
  assert.equal(mgr.managedTabCount, 1);

  // Move group to windowId=7 and verify second tab creation passes windowId=7
  groups.get(mgr.fairyGroupId).windowId = 7;
  callLog.length = 0;
  const t2 = await mgr.createManagedTab("https://example.com/2");
  assert.equal(mgr.managedTabCount, 2);
  const createCall = callLog.find((c) => c.op === "tabs.create");
  assert.equal(createCall.windowId, 7);
  assert.notEqual(t1.tab_id, t2.tab_id);
});

test("P1-3 & P1-4 & P2-1 & P2-2: Session restore uses exact numeric ID, detached tab SSRF re-check blocks, beforeunload accepts, and in-flight fetch check defers idle detach", async () => {
  const { api, tabs, groups, callLog } = createMockChrome();
  // Create a decoy user group also titled "Fairy" (id=77)
  groups.set(77, { id: 77, title: "Fairy", color: "grey", windowId: 1 });
  tabs.set(770, { id: 770, url: "https://decoy.example", title: "Decoy", groupId: 77, windowId: 1 });

  let fetchDecision = true;
  let fetchDelayMs = 0;
  const mgr = new FairyTabManager(api, {
    idleDetachMs: 40,
    onFetchCheck: async () => {
      if (fetchDelayMs > 0) await new Promise((r) => setTimeout(r, fetchDelayMs));
      return fetchDecision;
    },
  });

  // 1. about:blank tab created with NO subsequent Page.navigate still auto-detaches after idleDetachMs
  const blank = await mgr.createManagedTab("about:blank");
  const blankId = Number(blank.tab_id);
  await new Promise((r) => setTimeout(r, 85));
  assert.equal(callLog.some((c) => c.op === "debugger.detach" && c.tabId === blankId), true);

  // 2. Restore into a fresh FairyTabManager (simulating MV3 SW wake) recovers exact groupId only, never decoy group 77
  const restored = new FairyTabManager(api, {
    idleDetachMs: 40,
    onFetchCheck: async () => {
      if (fetchDelayMs > 0) await new Promise((r) => setTimeout(r, fetchDelayMs));
      return fetchDecision;
    },
  });
  await restored.restoreSessionState();
  assert.equal(restored.fairyGroupId, mgr.fairyGroupId);
  assert.equal(restored.managedTabCount, 1);
  assert.equal(restored.managedTabs.has(770), false);

  // 3. P1-4: Detached tab manually navigated to 127.0.0.1 is blocked on sendCDP and reset to about:blank
  tabs.get(blankId).url = "http://127.0.0.1:8080/internal";
  await assert.rejects(() => restored.sendCDP(blankId, "Page.captureScreenshot"), { code: "ssrf_blocked" });
  assert.equal(tabs.get(blankId).url, "about:blank");

  // 4. P1-4: Detached tab on public URL whose DNS re-check fails is blocked and reset to about:blank
  tabs.get(blankId).url = "https://rebinding.example/admin";
  fetchDecision = false;
  await assert.rejects(() => restored.sendCDP(blankId, "Page.captureScreenshot"), { code: "ssrf_blocked" });
  assert.equal(tabs.get(blankId).url, "about:blank");

  // 5. P2-1: Concurrent attachDebugger deduplicates chrome.debugger.attach
  fetchDecision = true;
  callLog.length = 0;
  await Promise.all([restored.attachDebugger(blankId), restored.attachDebugger(blankId)]);
  assert.equal(callLog.filter((c) => c.op === "debugger.attach").length, 1);

  // 6. P2-2: beforeunload dialog is accepted (accept: true) while confirm is dismissed (accept: false)
  callLog.length = 0;
  await restored.handleDebuggerEvent({ tabId: blankId }, "Page.javascriptDialogOpening", { type: "beforeunload", message: "Leave?" });
  await restored.handleDebuggerEvent({ tabId: blankId }, "Page.javascriptDialogOpening", { type: "confirm", message: "Sure?" });
  const dialogs = callLog.filter((c) => c.method === "Page.handleJavaScriptDialog");
  assert.deepEqual(dialogs[0].params, { accept: true });
  assert.deepEqual(dialogs[1].params, { accept: false });

  // 7. P2-1: Slow onFetchCheck increments inFlightCount so idle timer does NOT detach mid-check
  fetchDelayMs = 70;
  callLog.length = 0;
  await restored.handleDebuggerEvent(
    { tabId: blankId },
    "Fetch.requestPaused",
    { requestId: "slow-1", resourceType: "Document", request: { url: "https://example.com/slow" } },
  );
  assert.equal(callLog.some((c) => c.op === "debugger.detach"), false);
  assert.equal(callLog.some((c) => c.method === "Fetch.continueRequest" && c.params.requestId === "slow-1"), true);
});

// ---------------------------------------------------------------------------
// 6. P1-2, P1-3, P2-1: background.js WS State Machine Tests
// ---------------------------------------------------------------------------

test("background.js prevents duplicate sockets, ignores stale auth_error, detaches on close/auth_error, and caps pending fetch checks", async () => {
  const { api, localStore, callLog } = createMockChrome({ storageLocalDelayMs: 15 });
  const secret1 = crypto.randomBytes(32);
  const secret2 = crypto.randomBytes(32);
  const code1 = makePairingCode(51001, secret1);
  const code2 = makePairingCode(51002, secret2);
  localStore.set("fairyPairingCode", code1);

  const createdSockets = [];
  class FakeWS {
    static CONNECTING = 0;
    static OPEN = 1;
    static CLOSED = 3;
    constructor(url) {
      this.url = url;
      this.readyState = FakeWS.CONNECTING;
      this.sent = [];
      createdSockets.push(this);
    }
    send(data) { this.sent.push(JSON.parse(data)); }
    close() {
      if (this.readyState === FakeWS.CLOSED) return;
      this.readyState = FakeWS.CLOSED;
      if (this.onclose) this.onclose();
    }
    open() {
      this.readyState = FakeWS.OPEN;
      if (this.onopen) this.onopen();
    }
    receive(obj) {
      if (this.onmessage) return this.onmessage({ data: JSON.stringify(obj) });
    }
  }

  const rt = createBridgeRuntime(api, {
    WebSocket: FakeWS,
    authTimeoutMs: 60,
    fetchCheckTimeoutMs: 500,
    maxPendingFetchChecks: 2,
    idleDetachMs: 0,
    enableTimers: false,
  });

  // 1. Concurrent connectWithCurrentPairing calls during async storage load create ONLY ONE socket
  await Promise.all([rt.connectWithCurrentPairing(), rt.connectWithCurrentPairing()]);
  assert.equal(createdSockets.length, 1);
  const sock1 = createdSockets[0];
  sock1.open();

  // 2. Auth challenge succeeds -> authenticated
  await sock1.receive({ type: "auth_challenge", nonce: "0123456789abcdef0123456789abcdef" });
  assert.equal(sock1.sent[0].type, "auth_response");
  await sock1.receive({ type: "auth_ok" });
  assert.equal(rt.getState().authenticated, true);

  // 3. pendingFetchChecks cap (2): 3rd concurrent check fails closed immediately
  const p1 = rt.requestDesktopFetchCheck({ tab_id: "1", url: "https://a.example", resource_type: "Document" });
  const p2 = rt.requestDesktopFetchCheck({ tab_id: "1", url: "https://b.example", resource_type: "Document" });
  const p3 = rt.requestDesktopFetchCheck({ tab_id: "1", url: "https://c.example", resource_type: "Document" });
  assert.equal(await p3, false);

  // 4. Create managed tab, then switch to code2; stale sock1 auth_error MUST NOT wipe code2!
  await rt.tabManager.createManagedTab("https://example.com");
  await rt.handleRuntimeMessage({ type: "connect", code: code2 });
  assert.equal(await p1, false);
  assert.equal(await p2, false);
  assert.equal(createdSockets.length, 2);
  const sock2 = createdSockets[1];
  await sock1.receive({ type: "auth_error", code: "revoked" });
  assert.equal(localStore.get("fairyPairingCode"), code2);

  // 5. Auth timeout closes sock2 if auth_ok never arrives
  sock2.open();
  await new Promise((r) => setTimeout(r, 90));
  assert.equal(sock2.readyState, FakeWS.CLOSED);

  // 6. Socket close detaches all active debuggers (P1-3)
  assert.equal(callLog.some((c) => c.op === "debugger.detach"), true);

  rt.dispose();
});

// ---------------------------------------------------------------------------
// 7. V4.4 Phase 2 R3 Regression Tests (R2-P1-1, R2-P1-2, R2-P2-1, R2-P2-2)
// ---------------------------------------------------------------------------

test("R2-P1-1: MV3 SW wake single-flight ensureRestored blocks early SSRF popup and reports dragged-out takeover", async () => {
  let releaseSessionGet;
  const sessionGate = new Promise((resolve) => { releaseSessionGet = resolve; });
  const { api, tabs, groups, sessionStore, localStore, listeners } = createMockChrome({
    storageSessionGetPromise: sessionGate,
  });

  // Pre-seed persisted session state (before SW sleep): fairyGroupId=10 with managed tabs 100, 101, 102
  groups.set(10, { id: 10, title: "Fairy", color: "grey", windowId: 1 });
  tabs.set(100, { id: 100, url: "https://example.com", title: "App", groupId: 10, windowId: 1 });
  tabs.set(101, { id: 101, url: "https://example.com/2", title: "App 2", groupId: 10, windowId: 1 });
  // Tab 102 was dragged out by the user while SW was asleep (groupId = -1 already)
  tabs.set(102, { id: 102, url: "https://example.com/3", title: "Dragged While Asleep", groupId: -1, windowId: 1 });
  sessionStore.set("fairyTabManagerState", { fairyGroupId: 10, managedTabIds: [100, 101, 102], activeTabId: 100 });

  const secret = crypto.randomBytes(32);
  localStore.set("fairyPairingCode", makePairingCode(51099, secret));
  const sockets = [];
  class FakeWS {
    static CONNECTING = 0; static OPEN = 1; static CLOSED = 3;
    constructor(url) { this.url = url; this.readyState = FakeWS.CONNECTING; this.sent = []; sockets.push(this); }
    send(d) { this.sent.push(JSON.parse(d)); }
    close() { this.readyState = FakeWS.CLOSED; if (this.onclose) this.onclose(); }
    open() { this.readyState = FakeWS.OPEN; if (this.onopen) this.onopen(); }
    receive(obj) { if (this.onmessage) return this.onmessage({ data: JSON.stringify(obj) }); }
  }

  const rt = createBridgeRuntime(api, { WebSocket: FakeWS, enableTimers: false, idleDetachMs: 0 });
  rt.installListeners();
  const startPromise = rt.start();

  // While storage.session.get is STILL pending, Chrome fires:
  // (a) tabs.onCreated for an SSRF popup opened by managed tab 100
  const ssrfPopup = { id: 301, openerTabId: 100, pendingUrl: "http://127.0.0.1:8080/admin", groupId: -1, windowId: 1 };
  tabs.set(301, ssrfPopup);
  for (const fn of listeners.tabsOnCreated) fn(ssrfPopup);

  // (b) tabs.onUpdated for managed tab 101 dragged out by user
  tabs.get(101).groupId = -1;
  for (const fn of listeners.tabsOnUpdated) fn(101, { status: "complete" }, { ...tabs.get(101) });

  // Before session restore resolves, tab 301 is still present (waiting on ensureRestored)
  assert.equal(tabs.has(301), true);

  // Now release storage.session.get and await startup + microtasks
  releaseSessionGet();
  await startPromise;
  await new Promise((r) => setTimeout(r, 20));

  // SSRF popup 301 must be intercepted & removed; tab 100 stays managed; tabs 101 & 102 removed from managedTabs
  assert.equal(tabs.has(301), false, "Early SSRF popup fired during SW restore must be blocked & removed");
  assert.equal(rt.tabManager.fairyGroupId, 10);
  assert.equal(rt.tabManager.managedTabs.has(100), true);
  assert.equal(rt.tabManager.managedTabs.has(101), false);
  assert.equal(rt.tabManager.managedTabs.has(102), false);

  // Once WS authenticates, buffered human_takeover events (for tabs 101 & 102) must flush so desktop bumps session_epoch
  assert.equal(sockets.length, 1);
  sockets[0].open();
  await sockets[0].receive({ type: "auth_challenge", nonce: "0123456789abcdef0123456789abcdef" });
  await sockets[0].receive({ type: "auth_ok" });

  const takeovers = sockets[0].sent.filter((m) => m.type === "human_takeover" && m.reason === "tab_moved_out_of_group");
  const takeoverIds = new Set(takeovers.map((m) => m.tab_id));
  assert.equal(takeoverIds.has("101"), true, "Expected human_takeover for dragged-out tab 101");
  assert.equal(takeoverIds.has("102"), true, "Expected human_takeover for tab 102 dragged out while SW asleep");

  rt.dispose();
});

test("R2-P1-2: Cross-window OAuth/payment popup tabs.group failure closes popup fail-closed without clearing valid fairyGroupId", async () => {
  const { api, tabs, groups, callLog } = createMockChrome({
    failTabsGroup: (tabIds) => tabIds.includes(202),
  });
  const mgr = new FairyTabManager(api, { idleDetachMs: 0 });
  const created = await mgr.createManagedTab("https://example.com");
  const tabId = Number(created.tab_id);
  const originalGroupId = mgr.fairyGroupId;
  assert.equal(originalGroupId, 10);
  assert.equal(tabId, 100);

  // Managed tab 100 opens a cross-window popup 202 (windowId=2) whose tabs.group throws
  tabs.set(202, { id: 202, openerTabId: tabId, pendingUrl: "https://oauth.example.com/authorize", groupId: -1, windowId: 2 });
  await mgr.handleTabCreated(tabs.get(202));

  // Popup 202 is closed fail-closed, tabs.move was attempted first, fairyGroupId stays 10, original tab 100 stays healthy
  assert.equal(tabs.has(202), false, "Failed popup tab 202 must be removed fail-closed");
  assert.equal(callLog.some((c) => c.op === "tabs.move" && c.id === 202 && c.windowId === 1), true);
  assert.equal(mgr.fairyGroupId, originalGroupId, "Valid fairyGroupId must NOT be cleared on popup group failure");
  assert.equal(mgr.managedTabCount, 1);
  assert.equal(mgr.managedTabs.has(tabId), true);
  await mgr.sendCDP(tabId, "Page.captureScreenshot");

  // Cross-window popup 203 where tabs.move + tabs.group succeed is migrated to group windowId=1 and adopted into group 10
  tabs.set(203, { id: 203, openerTabId: tabId, pendingUrl: "https://sub.example.com/ok", groupId: -1, windowId: 2 });
  await mgr.handleTabCreated(tabs.get(203));
  assert.equal(tabs.get(203).windowId, 1);
  assert.equal(tabs.get(203).groupId, originalGroupId);
  assert.equal(mgr.managedTabCount, 2);
  assert.equal(groups.has(originalGroupId), true);
});

test("R2-P2-1: verifyTabUrl checks both url and pendingUrl without short-circuit, and concurrent attachPromise reuse re-checks non-nav callers", async () => {
  const { api, tabs } = createMockChrome({ debuggerAttachDelayMs: 30 });
  let dnsAllowed = true;
  const mgr = new FairyTabManager(api, {
    idleDetachMs: 0,
    onFetchCheck: async ({ url }) => {
      if (url.includes("rebinding.example")) return dnsAllowed;
      return true;
    },
  });
  const created = await mgr.createManagedTab("https://example.com");
  const tabId = Number(created.tab_id);

  // 1. Safe tab.url + private tab.pendingUrl must NOT be short-circuited by `tab.url || tab.pendingUrl`
  tabs.get(tabId).url = "https://example.com";
  tabs.get(tabId).pendingUrl = "http://127.0.0.1:9000/internal";
  await assert.rejects(() => mgr.sendCDP(tabId, "Page.captureScreenshot"), { code: "ssrf_blocked" });
  assert.equal(tabs.get(tabId).url, "about:blank");

  // 2. Detach debugger, set tab to rebinding URL with failing DNS, then concurrently run:
  //    (a) Page.navigate (navigatingToSafeUrl=true, skips pre-attach DNS check on old URL)
  //    (b) Page.captureScreenshot (!isNav) reusing the same in-flight attachPromise
  await mgr.detachDebugger(tabId);
  tabs.get(tabId).url = "https://rebinding.example/secret";
  tabs.get(tabId).pendingUrl = "";
  dnsAllowed = false;

  const navPromise = mgr.sendCDP(tabId, "Page.navigate", { url: "https://example.com/safe" });
  const shotPromise = mgr.sendCDP(tabId, "Page.captureScreenshot");
  await navPromise;
  await assert.rejects(() => shotPromise, { code: "ssrf_blocked" });
});
