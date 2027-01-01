// Fairy Browser MV3 Service Worker: authenticated loopback bridge & Fairy Tab Group manager.
import { computeAuthResponse, detectBrowserName, parsePairingCode } from "./protocol.js";
import { FairyTabManager } from "./tab-manager.js";

const STORAGE_PAIRING_KEY = "fairyPairingCode";
const SESSION_STATUS_KEY = "fairyRelayStatus";
const KEEPALIVE_ALARM = "fairy-bridge-keepalive";
const PING_INTERVAL_MS = 20_000;
const STALE_SILENCE_MS = 60_000;
const FETCH_CHECK_TIMEOUT_MS = 5_000;

let ws = null;
let authenticated = false;
let connecting = false;
let activePairing = null;
let reconnectDelayMs = 1_000;
let reconnectTimer = null;
let lastHeardAt = 0;
let pendingFetchSeq = 1;
const pendingFetchChecks = new Map();

let currentStatus = {
  state: "disconnected",
  managedTabCount: 0,
  browserName: detectBrowserName(globalThis.navigator?.userAgent || "", globalThis.navigator?.userAgentData?.brands || []),
  errorKey: "",
};

const tabManager = new FairyTabManager(chrome, {
  onEvent: (event) => {
    if (event.type === "status") updateStatus({ managedTabCount: event.managed_tab_count });
    if (authenticated) sendWS(event);
  },
  onFetchCheck: (payload) => requestDesktopFetchCheck(payload),
});

function updateStatus(patch) {
  currentStatus = { ...currentStatus, ...patch };
  chrome.storage.session.set({ [SESSION_STATUS_KEY]: currentStatus }).catch(() => {});
  chrome.action.setBadgeText({ text: "" }).catch(() => {});
}

function sendWS(message) {
  if (ws && ws.readyState === WebSocket.OPEN) {
    ws.send(JSON.stringify(message));
    return true;
  }
  return false;
}

function failAllPendingFetchChecks() {
  for (const [, p] of pendingFetchChecks) {
    clearTimeout(p.timer);
    p.resolve(false);
  }
  pendingFetchChecks.clear();
}

function requestDesktopFetchCheck({ tab_id, url, resource_type }) {
  if (!authenticated || !ws || ws.readyState !== WebSocket.OPEN) return Promise.resolve(false);
  const checkId = `fc_${pendingFetchSeq++}`;
  return new Promise((resolve) => {
    const timer = setTimeout(() => {
      pendingFetchChecks.delete(checkId);
      resolve(false);
    }, FETCH_CHECK_TIMEOUT_MS);
    pendingFetchChecks.set(checkId, { resolve, timer });
    if (!sendWS({ type: "fetch_check", check_id: checkId, tab_id, url, resource_type })) {
      clearTimeout(timer);
      pendingFetchChecks.delete(checkId);
      resolve(false);
    }
  });
}

async function loadSavedPairingCode() {
  try {
    const stored = await chrome.storage.local.get([STORAGE_PAIRING_KEY]);
    const raw = stored?.[STORAGE_PAIRING_KEY];
    return typeof raw === "string" && raw ? parsePairingCode(raw) : null;
  } catch { return null; }
}

function clearReconnectTimer() {
  if (reconnectTimer !== null) {
    clearTimeout(reconnectTimer);
    reconnectTimer = null;
  }
}

function scheduleReconnect() {
  clearReconnectTimer();
  if (!activePairing) return;
  reconnectTimer = setTimeout(() => {
    reconnectTimer = null;
    connectWithCurrentPairing().catch(() => {});
  }, reconnectDelayMs);
  reconnectDelayMs = Math.min(reconnectDelayMs * 2, 15_000);
}

async function connectWithCurrentPairing() {
  if (connecting || (ws && (ws.readyState === WebSocket.OPEN || ws.readyState === WebSocket.CONNECTING))) return;
  if (!activePairing) activePairing = await loadSavedPairingCode();
  if (!activePairing) {
    updateStatus({ state: "disconnected", errorKey: "" });
    return;
  }

  connecting = true;
  authenticated = false;
  updateStatus({ state: "connecting", errorKey: "" });

  let socket;
  try {
    socket = new WebSocket(activePairing.wsUrl);
  } catch {
    connecting = false;
    updateStatus({ state: "disconnected", errorKey: "errorInvalidCode" });
    scheduleReconnect();
    return;
  }

  ws = socket;
  const openGuard = setTimeout(() => {
    if (socket.readyState === WebSocket.CONNECTING) { try { socket.close(); } catch {} }
  }, 10_000);

  socket.onopen = () => {
    clearTimeout(openGuard);
    lastHeardAt = Date.now();
  };

  socket.onmessage = async (event) => {
    lastHeardAt = Date.now();
    let msg;
    try { msg = JSON.parse(String(event.data || "")); } catch { return; }

    if (msg.type === "auth_challenge") {
      try {
        const proof = await computeAuthResponse(activePairing.secretBytes, msg.nonce, chrome.runtime.id);
        sendWS({
          type: "auth_response",
          extension_id: chrome.runtime.id,
          browser_name: currentStatus.browserName,
          version: chrome.runtime.getManifest().version || "1.0.0",
          hmac: proof,
        });
      } catch { socket.close(); }
      return;
    }

    if (msg.type === "auth_ok") {
      connecting = false;
      authenticated = true;
      reconnectDelayMs = 1_000;
      updateStatus({ state: "connected", managedTabCount: tabManager.managedTabCount, errorKey: "" });
      tabManager.emitStatus();
      return;
    }

    if (msg.type === "auth_error") {
      connecting = false;
      authenticated = false;
      activePairing = null;
      clearReconnectTimer();
      await chrome.storage.local.remove([STORAGE_PAIRING_KEY]).catch(() => {});
      updateStatus({ state: "disconnected", errorKey: "errorAuthFailed" });
      try { socket.close(); } catch {}
      return;
    }

    if (!authenticated) return;
    if (msg.type === "ping") { sendWS({ type: "pong" }); return; }
    if (msg.type === "pong") return;

    if (msg.type === "fetch_decision" && msg.check_id) {
      const pending = pendingFetchChecks.get(msg.check_id);
      if (pending) {
        clearTimeout(pending.timer);
        pendingFetchChecks.delete(msg.check_id);
        pending.resolve(msg.allow === true);
      }
      return;
    }

    if (msg.type === "rpc_request" && msg.id && msg.method) {
      handleRPC(msg.method, msg.params || {}).then(
        (result) => sendWS({ type: "rpc_response", id: msg.id, result }),
        (err) => sendWS({
          type: "rpc_response",
          id: msg.id,
          error: { code: err?.code || "extension_error", message: err?.message || String(err) },
        }),
      );
    }
  };

  socket.onclose = () => {
    clearTimeout(openGuard);
    if (ws !== socket) return;
    ws = null;
    connecting = false;
    authenticated = false;
    failAllPendingFetchChecks();
    updateStatus({ state: "disconnected" });
    if (activePairing) scheduleReconnect();
  };
  socket.onerror = () => {};
}

async function disconnectAndClearCredentials() {
  clearReconnectTimer();
  activePairing = null;
  connecting = false;
  authenticated = false;
  failAllPendingFetchChecks();
  await chrome.storage.local.remove([STORAGE_PAIRING_KEY]).catch(() => {});
  await tabManager.detachAll().catch(() => {});
  const old = ws;
  ws = null;
  if (old) { try { old.close(); } catch {} }
  updateStatus({ state: "disconnected", managedTabCount: tabManager.managedTabCount, errorKey: "" });
}

async function handleRPC(method, params) {
  switch (method) {
    case "tabs.list": return await tabManager.listManagedTabs();
    case "tabs.create": return await tabManager.createManagedTab(params.url || "about:blank", { active: params.active === true });
    case "tabs.activate": return await tabManager.activateManagedTab(params.tab_id);
    case "tabs.close": return await tabManager.closeManagedTab(params.tab_id);
    case "cdp.send": return await tabManager.sendCDP(params.tab_id, params.method, params.params || {}, params.session_id);
    case "session.shutdown": await tabManager.detachAll(); return { ok: true };
    default: throw Object.assign(new Error(`Unsupported method: ${method}`), { code: "unsupported_method" });
  }
}

chrome.tabs.onUpdated.addListener((id, info, tab) => { tabManager.handleTabUpdated(id, info, tab).catch(() => {}); });
chrome.tabs.onDetached.addListener((id) => { tabManager.handleTabDetached(id).catch(() => {}); });
chrome.tabs.onRemoved.addListener((id) => { tabManager.handleTabRemoved(id).catch(() => {}); });
chrome.debugger.onDetach.addListener((src, reason) => { tabManager.handleDebuggerDetached(src, reason).catch(() => {}); });
chrome.debugger.onEvent.addListener((src, method, params) => { tabManager.handleDebuggerEvent(src, method, params).catch(() => {}); });

setInterval(() => {
  if (!ws || ws.readyState !== WebSocket.OPEN || !authenticated) return;
  if (Date.now() - lastHeardAt > STALE_SILENCE_MS) { try { ws.close(); } catch {} return; }
  sendWS({ type: "ping" });
}, PING_INTERVAL_MS);

chrome.alarms.create(KEEPALIVE_ALARM, { periodInMinutes: 0.5 });
chrome.alarms.onAlarm.addListener((a) => { if (a?.name === KEEPALIVE_ALARM) connectWithCurrentPairing().catch(() => {}); });
chrome.runtime.onStartup.addListener(() => { connectWithCurrentPairing().catch(() => {}); });
chrome.runtime.onInstalled.addListener(() => { connectWithCurrentPairing().catch(() => {}); });

chrome.runtime.onMessage.addListener((msg, _sender, sendResponse) => {
  (async () => {
    if (!msg || typeof msg.type !== "string") { sendResponse({ ok: false }); return; }
    switch (msg.type) {
      case "get_status":
        sendResponse({ ok: true, status: currentStatus });
        return;
      case "connect": {
        let parsed;
        try { parsed = parsePairingCode(msg.code || ""); } catch {
          updateStatus({ errorKey: "errorInvalidCode" });
          sendResponse({ ok: false, errorKey: "errorInvalidCode", status: currentStatus });
          return;
        }
        clearReconnectTimer();
        const prev = ws;
        ws = null;
        authenticated = false;
        connecting = false;
        if (prev) { try { prev.close(); } catch {} }
        activePairing = parsed;
        reconnectDelayMs = 1_000;
        await chrome.storage.local.set({ [STORAGE_PAIRING_KEY]: String(msg.code).trim() }).catch(() => {});
        connectWithCurrentPairing().catch(() => {});
        sendResponse({ ok: true, status: currentStatus });
        return;
      }
      case "disconnect":
        await disconnectAndClearCredentials();
        sendResponse({ ok: true, status: currentStatus });
        return;
      case "take_over":
        if (authenticated) {
          sendWS({ type: "human_takeover", reason: "user_popup_takeover", tab_id: tabManager.activeTabId ? String(tabManager.activeTabId) : "" });
        }
        await tabManager.detachAll().catch(() => {});
        sendResponse({ ok: true, status: currentStatus });
        return;
      default:
        sendResponse({ ok: false });
    }
  })().catch(() => sendResponse({ ok: false }));
  return true;
});

connectWithCurrentPairing().catch(() => {});
