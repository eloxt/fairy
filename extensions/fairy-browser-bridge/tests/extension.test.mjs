import test from "node:test";
import assert from "node:assert/strict";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { computeAuthResponse, detectBrowserName, encodeBase64Url, parsePairingCode } from "../protocol.js";
import { isAllowedNavigationURL } from "../ssrf.js";
import { FairyTabManager } from "../tab-manager.js";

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

test("manifest.json uses minimal MV3 permissions and respects package size budget", () => {
  const manifest = JSON.parse(fs.readFileSync(path.join(EXT_ROOT, "manifest.json"), "utf8"));
  assert.equal(manifest.manifest_version, 3);
  assert.equal(manifest.minimum_chrome_version, "116");
  assert.equal(manifest.default_locale, "en");
  assert.deepEqual(manifest.permissions, ["debugger", "tabs", "tabGroups", "storage", "alarms"]);
  assert.equal(manifest.host_permissions, undefined);
  assert.equal(JSON.stringify(manifest).includes("<all_urls>"), false);

  const runtimeFiles = walkExtensionRuntimeFiles(EXT_ROOT);
  const totalBytes = runtimeFiles.reduce((sum, f) => sum + fs.statSync(f).size, 0);
  assert.ok(totalBytes > 10_000 && totalBytes <= 60_000, `Expected lightweight package <= 60 KB, got ${totalBytes} bytes`);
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
// 2. Pairing Code Parsing & HMAC-SHA256 Challenge-Response
// ---------------------------------------------------------------------------

test("parsePairingCode validates FRY1 code and never puts secrets in query strings", () => {
  const secret = crypto.randomBytes(32);
  const code = makePairingCode(54321, secret);
  const parsed = parsePairingCode(code);

  assert.equal(parsed.version, 1);
  assert.equal(parsed.port, 54321);
  assert.equal(parsed.wsUrl, "ws://127.0.0.1:54321/relay");
  assert.equal(parsed.wsUrl.includes("?"), false);
  assert.deepEqual(Buffer.from(parsed.secretBytes), secret);

  // Reject malformed codes
  assert.throws(() => parsePairingCode(""), /invalid_pairing_code/);
  assert.throws(() => parsePairingCode("FRY2-abc"), /invalid_pairing_code/);
  assert.throws(() => parsePairingCode("ws://192.168.1.5:8080/relay"), /invalid_pairing_code/);
  assert.throws(() => parsePairingCode(makePairingCode(80, secret)), /invalid_pairing_port/);
  assert.throws(() => parsePairingCode(makePairingCode(0, secret)), /invalid_pairing_port/);
  assert.throws(() => parsePairingCode(makePairingCode(1023, secret)), /invalid_pairing_port/);
  assert.throws(() => parsePairingCode(makePairingCode(45000, new Uint8Array(32))), /invalid_pairing_secret/);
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
// 3. SSRF Scheme & Private Network Blocking
// ---------------------------------------------------------------------------

test("isAllowedNavigationURL blocks non-http(s), credentials, loopback, private IPv4/IPv6, and metadata hosts", () => {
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
    "http://192.168.1.1/",
    "http://169.254.169.254/latest/meta-data/",
    "http://100.64.0.1/",
    "http://0.0.0.0/",
    "http://0x7f000001/",
    "http://2130706433/",
    "http://0177.0.0.1/",
    "http://[::1]/",
    "http://[::ffff:127.0.0.1]/",
    "http://[::ffff:7f00:1]/",
    "http://[fe80::1]/",
    "http://[fc00::1]/",
    "http://[64:ff9b::1]/",
  ];
  for (const url of blocked) {
    assert.equal(isAllowedNavigationURL(url), false, `Expected blocked: ${url}`);
  }
});

// ---------------------------------------------------------------------------
// 4. Fairy Tab Group Hard Isolation & Blank-First Lifecycle
// ---------------------------------------------------------------------------

function createMockChrome({ failFetchEnable = false } = {}) {
  let nextTabId = 100;
  let nextGroupId = 10;
  const tabs = new Map([
    [1, { id: 1, url: "https://mail.personal.example", title: "Personal Inbox", groupId: -1, windowId: 1 }],
    [2, { id: 2, url: "https://bank.personal.example", title: "Personal Bank", groupId: 99, windowId: 1 }],
  ]);
  const groups = new Map([[99, { id: 99, title: "Work", color: "blue" }]]);
  const callLog = [];

  const api = {
    tabs: {
      async create({ url, active }) {
        const id = nextTabId++;
        callLog.push({ op: "tabs.create", id, url, active });
        const tab = { id, url, title: "", groupId: -1, windowId: 1, active: !!active };
        tabs.set(id, tab);
        return { ...tab };
      },
      async get(id) {
        const t = tabs.get(id);
        if (!t) throw new Error("No tab");
        return { ...t };
      },
      async group({ tabIds, groupId }) {
        const gid = groupId ?? nextGroupId++;
        if (!groups.has(gid)) groups.set(gid, { id: gid, title: "", color: "grey" });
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
      async attach(target, version) {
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
        if (method === "Page.navigate" && params?.url) {
          const t = tabs.get(target.tabId);
          if (t) t.url = params.url;
        }
        return { ok: true };
      },
    },
  };

  return { api, tabs, groups, callLog };
}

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

  // Blank-first creation order: about:blank -> group -> title=Fairy,color=grey -> attach -> Fetch.enable -> Page.navigate
  const created = await mgr.createManagedTab("https://example.com/dashboard");
  const tabId = Number(created.tab_id);
  const ops = callLog.map((c) => (c.op === "debugger.sendCommand" ? c.method : c.op));
  const createIdx = ops.indexOf("tabs.create");
  const groupIdx = ops.indexOf("tabs.group");
  const groupUpdateIdx = ops.indexOf("tabGroups.update");
  const attachIdx = ops.indexOf("debugger.attach");
  const fetchEnableIdx = ops.indexOf("Fetch.enable");
  const navigateIdx = ops.indexOf("Page.navigate");

  assert.equal(callLog[createIdx].url, "about:blank");
  assert.ok(createIdx < groupIdx);
  assert.ok(groupIdx < groupUpdateIdx);
  assert.deepEqual(callLog[groupUpdateIdx].patch, { title: "Fairy", color: "grey" });
  assert.ok(groupUpdateIdx < attachIdx);
  assert.ok(attachIdx < fetchEnableIdx);
  assert.ok(fetchEnableIdx < navigateIdx);

  // List returns ONLY the Fairy-group tab (personal tabs 1 & 2 remain hidden)
  const afterList = await mgr.listManagedTabs();
  assert.equal(afterList.tabs.length, 1);
  assert.equal(afterList.tabs[0].tab_id, String(tabId));

  // Fetch.requestPaused blocks local SSRF and desktop-denied redirects fail-closed
  callLog.length = 0;
  await mgr.handleDebuggerEvent(
    { tabId },
    "Fetch.requestPaused",
    { requestId: "req-1", resourceType: "Document", request: { url: "http://127.0.0.1:8080/admin" } },
  );
  await mgr.handleDebuggerEvent(
    { tabId },
    "Fetch.requestPaused",
    { requestId: "req-2", resourceType: "Document", request: { url: "https://evil-redirect.example/x" } },
  );
  await mgr.handleDebuggerEvent(
    { tabId },
    "Fetch.requestPaused",
    { requestId: "req-3", resourceType: "Document", request: { url: "https://example.com/ok" } },
  );
  assert.equal(callLog[0].method, "Fetch.failRequest");
  assert.equal(callLog[0].params.requestId, "req-1");
  assert.equal(callLog[1].method, "Fetch.failRequest");
  assert.equal(callLog[1].params.requestId, "req-2");
  assert.equal(callLog[2].method, "Fetch.continueRequest");
  assert.equal(callLog[2].params.requestId, "req-3");

  // User drags tab out of Fairy group -> auto-detach + human_takeover event + access denied
  tabs.get(tabId).groupId = -1;
  await mgr.handleTabUpdated(tabId, { groupId: -1 }, tabs.get(tabId));
  assert.equal(mgr.managedTabCount, 0);
  assert.ok(events.some((e) => e.type === "human_takeover" && e.reason === "tab_moved_out_of_group"));
  await assert.rejects(() => mgr.sendCDP(tabId, "Runtime.evaluate", { expression: "1" }), { code: "TAB_NOT_MANAGED" });
});

test("FairyTabManager fails closed and closes tab if Fetch.enable fails during creation", async () => {
  const { api, tabs, callLog } = createMockChrome({ failFetchEnable: true });
  const mgr = new FairyTabManager(api, { idleDetachMs: 0 });

  await assert.rejects(() => mgr.createManagedTab("https://example.com"), /Fetch\.enable rejected/);
  assert.equal(mgr.managedTabCount, 0);
  assert.equal(tabs.size, 2); // Only the 2 personal tabs remain untouched
  assert.equal(callLog.some((c) => c.method === "Page.navigate"), false);
});

test("FairyTabManager auto-detaches idle debugger and auto-dismisses JS dialogs", async () => {
  const { api, callLog } = createMockChrome();
  const mgr = new FairyTabManager(api, { idleDetachMs: 30 });
  const created = await mgr.createManagedTab("https://example.com");
  const tabId = Number(created.tab_id);

  await mgr.handleDebuggerEvent({ tabId }, "Page.javascriptDialogOpening", { type: "confirm", message: "Leave?" });
  const dialogCall = callLog.find((c) => c.method === "Page.handleJavaScriptDialog");
  assert.ok(dialogCall);
  assert.deepEqual(dialogCall.params, { accept: false });

  await new Promise((r) => setTimeout(r, 80));
  assert.equal(callLog.some((c) => c.op === "debugger.detach" && c.tabId === tabId), true);
});
