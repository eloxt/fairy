// Fairy Browser MV3 Service Worker: authenticated loopback bridge & Fairy Tab Group manager.
import { computeAuthResponse, detectBrowserName, parsePairingCode } from "./protocol.js";
import { FairyTabManager } from "./tab-manager.js";

const PAIRING_KEY = "fairyPairingCode";
const STATUS_KEY = "fairyRelayStatus";
const KEEPALIVE = "fairy-bridge-keepalive";

export function createBridgeRuntime(chromeApi, opts = {}) {
  const WS = opts.WebSocket || globalThis.WebSocket;
  const authTimeoutMs = typeof opts.authTimeoutMs === "number" ? opts.authTimeoutMs : 10_000;
  const fetchTimeoutMs = typeof opts.fetchCheckTimeoutMs === "number" ? opts.fetchCheckTimeoutMs : 5_000;
  const maxPendingFetch = typeof opts.maxPendingFetchChecks === "number" ? opts.maxPendingFetchChecks : 128;

  let ws = null, authenticated = false, connecting = false, connectGen = 0;
  let activePairing = null, reconnectDelayMs = 1_000, reconnectTimer = null, lastHeardAt = 0, fetchSeq = 1;
  const pendingFetch = new Map();
  const pendingTakeovers = [];
  let status = {
    state: "disconnected",
    managedTabCount: 0,
    browserName: detectBrowserName(globalThis.navigator?.userAgent || "", globalThis.navigator?.userAgentData?.brands || []),
    errorKey: "",
  };

  const tabManager = new FairyTabManager(chromeApi, {
    idleDetachMs: opts.idleDetachMs,
    onEvent: (ev) => {
      if (ev.type === "status") updateStatus({ managedTabCount: ev.managed_tab_count });
      if (authenticated) sendWS(ev);
      else if (ev.type === "human_takeover" && pendingTakeovers.length < 32) pendingTakeovers.push(ev);
    },
    onFetchCheck: (p) => requestDesktopFetchCheck(p),
  });
  const ensureRestored = () => tabManager.ensureRestored();

  function updateStatus(patch) {
    status = { ...status, ...patch };
    chromeApi.storage?.session?.set?.({ [STATUS_KEY]: status }).catch(() => {});
    chromeApi.action?.setBadgeText?.({ text: "" }).catch(() => {});
  }

  function sendWS(msg, sock = ws) {
    if (sock && sock === ws && sock.readyState === WS.OPEN) { sock.send(JSON.stringify(msg)); return true; }
    return false;
  }

  function failPendingFetch() {
    for (const [, p] of pendingFetch) { clearTimeout(p.timer); p.resolve(false); }
    pendingFetch.clear();
  }

  function requestDesktopFetchCheck({ tab_id, url, resource_type }) {
    if (!authenticated || !ws || ws.readyState !== WS.OPEN || pendingFetch.size >= maxPendingFetch) return Promise.resolve(false);
    const id = `fc_${fetchSeq++}`;
    return new Promise((resolve) => {
      const timer = setTimeout(() => { pendingFetch.delete(id); resolve(false); }, fetchTimeoutMs);
      pendingFetch.set(id, { resolve, timer });
      if (!sendWS({ type: "fetch_check", check_id: id, tab_id, url, resource_type })) {
        clearTimeout(timer); pendingFetch.delete(id); resolve(false);
      }
    });
  }

  async function loadPairing() {
    try {
      const raw = (await chromeApi.storage.local.get([PAIRING_KEY]))?.[PAIRING_KEY];
      return typeof raw === "string" && raw ? parsePairingCode(raw) : null;
    } catch { return null; }
  }

  function clearReconnect() { if (reconnectTimer !== null) { clearTimeout(reconnectTimer); reconnectTimer = null; } }

  function scheduleReconnect() {
    clearReconnect();
    if (!activePairing) return;
    reconnectTimer = setTimeout(() => { reconnectTimer = null; connectWithCurrentPairing().catch(() => {}); }, reconnectDelayMs);
    reconnectDelayMs = Math.min(reconnectDelayMs * 2, 15_000);
  }

  async function connectWithCurrentPairing() {
    if (connecting || (ws && (ws.readyState === WS.OPEN || ws.readyState === WS.CONNECTING))) return;
    connecting = true;
    authenticated = false;
    const myGen = ++connectGen;
    if (!activePairing) {
      const loaded = await loadPairing();
      if (myGen !== connectGen) return;
      activePairing = loaded;
    }
    if (!activePairing) { connecting = false; updateStatus({ state: "disconnected", errorKey: "" }); return; }

    const snap = activePairing;
    updateStatus({ state: "connecting", errorKey: "" });
    let sock;
    try { sock = new WS(snap.wsUrl); } catch {
      if (myGen !== connectGen) return;
      connecting = false;
      updateStatus({ state: "disconnected", errorKey: "errorInvalidCode" });
      scheduleReconnect();
      return;
    }
    if (myGen !== connectGen) { try { sock.close(); } catch {} return; }

    ws = sock;
    const guard = setTimeout(() => { if (ws === sock && !authenticated) { try { sock.close(); } catch {} } }, authTimeoutMs);

    sock.onopen = () => { if (ws !== sock) return; lastHeardAt = Date.now(); };

    sock.onmessage = async (ev) => {
      if (ws !== sock) return;
      lastHeardAt = Date.now();
      let msg;
      try { msg = JSON.parse(String(ev.data || "")); } catch { return; }

      if (msg.type === "auth_challenge") {
        try {
          const proof = await computeAuthResponse(snap.secretBytes, msg.nonce, chromeApi.runtime.id);
          if (ws !== sock || myGen !== connectGen) return;
          sock.send(JSON.stringify({
            type: "auth_response",
            extension_id: chromeApi.runtime.id,
            browser_name: status.browserName,
            version: chromeApi.runtime.getManifest?.()?.version || "1.0.0",
            hmac: proof,
          }));
        } catch { if (ws === sock) { try { sock.close(); } catch {} } }
        return;
      }

      if (msg.type === "auth_ok") {
        if (ws !== sock || myGen !== connectGen) return;
        clearTimeout(guard);
        connecting = false;
        authenticated = true;
        reconnectDelayMs = 1_000;
        updateStatus({ state: "connected", managedTabCount: tabManager.managedTabCount, errorKey: "" });
        while (pendingTakeovers.length > 0) sendWS(pendingTakeovers.shift(), sock);
        tabManager.emitStatus();
        return;
      }

      if (msg.type === "auth_error") {
        clearTimeout(guard);
        if (ws !== sock || myGen !== connectGen) return;
        connecting = false;
        authenticated = false;
        activePairing = null;
        pendingTakeovers.length = 0;
        clearReconnect();
        failPendingFetch();
        await chromeApi.storage.local.remove([PAIRING_KEY]).catch(() => {});
        await tabManager.detachAll().catch(() => {});
        if (myGen !== connectGen) return;
        updateStatus({ state: "disconnected", errorKey: "errorAuthFailed" });
        try { sock.close(); } catch {}
        return;
      }

      if (!authenticated) return;
      if (msg.type === "ping") { sendWS({ type: "pong" }, sock); return; }
      if (msg.type === "pong") return;

      if (msg.type === "fetch_decision" && msg.check_id) {
        const p = pendingFetch.get(msg.check_id);
        if (p) { clearTimeout(p.timer); pendingFetch.delete(msg.check_id); p.resolve(msg.allow === true); }
        return;
      }

      if (msg.type === "rpc_request" && msg.id && msg.method) {
        handleRPC(msg.method, msg.params || {}).then(
          (result) => sendWS({ type: "rpc_response", id: msg.id, result }, sock),
          (e) => sendWS({ type: "rpc_response", id: msg.id, error: { code: e?.code || "extension_error", message: e?.message || String(e) } }, sock),
        );
      }
    };

    sock.onclose = () => {
      clearTimeout(guard);
      if (ws !== sock) return;
      ws = null;
      connecting = false;
      authenticated = false;
      failPendingFetch();
      tabManager.detachAll().catch(() => {});
      updateStatus({ state: "disconnected" });
      if (activePairing && myGen === connectGen) scheduleReconnect();
    };
    sock.onerror = () => {};
  }

  async function disconnectAndClearCredentials() {
    clearReconnect();
    connectGen += 1;
    activePairing = null;
    connecting = false;
    authenticated = false;
    pendingTakeovers.length = 0;
    failPendingFetch();
    await chromeApi.storage.local.remove([PAIRING_KEY]).catch(() => {});
    await tabManager.detachAll().catch(() => {});
    const old = ws;
    ws = null;
    if (old) { try { old.close(); } catch {} }
    updateStatus({ state: "disconnected", managedTabCount: tabManager.managedTabCount, errorKey: "" });
  }

  async function handleRPC(method, params) {
    await ensureRestored();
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

  async function handleRuntimeMessage(msg) {
    await ensureRestored();
    if (!msg || typeof msg.type !== "string") return { ok: false };
    if (msg.type === "get_status") return { ok: true, status };
    if (msg.type === "connect") {
      let parsed;
      try { parsed = parsePairingCode(msg.code || ""); } catch {
        updateStatus({ errorKey: "errorInvalidCode" });
        return { ok: false, errorKey: "errorInvalidCode", status };
      }
      clearReconnect();
      connectGen += 1;
      const prev = ws;
      ws = null; authenticated = false; connecting = false;
      failPendingFetch();
      if (prev) { try { prev.close(); } catch {} }
      activePairing = parsed;
      reconnectDelayMs = 1_000;
      await chromeApi.storage.local.set({ [PAIRING_KEY]: String(msg.code).trim() }).catch(() => {});
      connectWithCurrentPairing().catch(() => {});
      return { ok: true, status };
    }
    if (msg.type === "disconnect") { await disconnectAndClearCredentials(); return { ok: true, status }; }
    if (msg.type === "take_over") {
      if (authenticated) sendWS({ type: "human_takeover", reason: "user_popup_takeover", tab_id: tabManager.activeTabId ? String(tabManager.activeTabId) : "" });
      await tabManager.detachAll().catch(() => {});
      return { ok: true, status };
    }
    return { ok: false };
  }

  let pingTimer = null;
  const runAfterRestore = (fn) => ensureRestored().then(fn).catch(() => {});
  function installListeners() {
    chromeApi.tabs?.onCreated?.addListener((t) => { runAfterRestore(() => tabManager.handleTabCreated(t)); });
    chromeApi.tabs?.onUpdated?.addListener((id, info, t) => { runAfterRestore(() => tabManager.handleTabUpdated(id, info, t)); });
    chromeApi.tabs?.onDetached?.addListener((id) => { runAfterRestore(() => tabManager.handleTabDetached(id)); });
    chromeApi.tabs?.onRemoved?.addListener((id) => { runAfterRestore(() => tabManager.handleTabRemoved(id)); });
    chromeApi.tabGroups?.onRemoved?.addListener((g) => { runAfterRestore(() => tabManager.handleTabGroupRemoved(g)); });
    chromeApi.debugger?.onDetach?.addListener((s, r) => { runAfterRestore(() => tabManager.handleDebuggerDetached(s, r)); });
    chromeApi.debugger?.onEvent?.addListener((s, m, p) => { runAfterRestore(() => tabManager.handleDebuggerEvent(s, m, p)); });
    if (opts.enableTimers !== false) {
      pingTimer = setInterval(() => {
        if (!ws || ws.readyState !== WS.OPEN || !authenticated) return;
        if (Date.now() - lastHeardAt > 60_000) { try { ws.close(); } catch {} return; }
        sendWS({ type: "ping" });
      }, 20_000);
      chromeApi.alarms?.create?.(KEEPALIVE, { periodInMinutes: 0.5 });
      chromeApi.alarms?.onAlarm?.addListener((a) => { if (a?.name === KEEPALIVE) runAfterRestore(() => connectWithCurrentPairing()); });
    }
    chromeApi.runtime?.onStartup?.addListener(() => { start().catch(() => {}); });
    chromeApi.runtime?.onInstalled?.addListener(() => { start().catch(() => {}); });
    chromeApi.runtime?.onMessage?.addListener((m, _s, send) => { handleRuntimeMessage(m).then(send, () => send({ ok: false })); return true; });
  }

  async function start() { await ensureRestored(); await connectWithCurrentPairing(); }
  function dispose() { clearReconnect(); if (pingTimer) { clearInterval(pingTimer); pingTimer = null; } failPendingFetch(); }

  return {
    tabManager, ensureRestored, connectWithCurrentPairing, disconnectAndClearCredentials, handleRPC,
    handleRuntimeMessage, requestDesktopFetchCheck, installListeners, start, dispose,
    getState: () => ({ ws, authenticated, connecting, connectGen, currentStatus: status, pendingFetchCount: pendingFetch.size }),
  };
}

if (typeof globalThis.chrome !== "undefined" && globalThis.chrome?.runtime?.id && !globalThis.__FAIRY_BRIDGE_TEST__) {
  const rt = createBridgeRuntime(globalThis.chrome);
  rt.installListeners();
  rt.start().catch(() => {});
}
