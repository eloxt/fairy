// Fairy Tab Group isolation + chrome.debugger lifecycle manager.
import { isAllowedNavigationURL } from "./ssrf.js";

const GROUP_TITLE = "Fairy";
const GROUP_COLOR = "grey";
const IDLE_MS = 20_000;
const CDP_VER = "1.3";
const STATE_KEY = "fairyTabManagerState";
const err = (msg, code) => Object.assign(new Error(msg), { code });
const isAbsPath = (p) => typeof p === "string" && p.length > 0 && !p.includes("\0") && (p.startsWith("/") || /^[A-Za-z]:[\\/]/.test(p));

export const ALLOWED_CDP_METHODS = new Set([
  "Page.navigate", "Page.captureScreenshot", "Page.getNavigationHistory", "Page.navigateToHistoryEntry",
  "Page.getFrameTree", "Accessibility.getFullAXTree", "DOM.scrollIntoViewIfNeeded", "DOM.getBoxModel",
  "DOM.resolveNode", "DOM.focus", "DOM.setFileInputFiles", "Input.dispatchMouseEvent",
  "Input.insertText", "Input.dispatchKeyEvent", "Runtime.evaluate", "Runtime.callFunctionOn",
]);

export class FairyTabManager {
  constructor(chromeApi, cb = {}) {
    this.chrome = chromeApi;
    this.onEvent = cb.onEvent || (() => {});
    this.onFetchCheck = cb.onFetchCheck || null;
    this.idleDetachMs = typeof cb.idleDetachMs === "number" ? cb.idleDetachMs : IDLE_MS;
    this.fairyGroupId = null;
    this.managedTabs = new Map();
    this.activeTabId = null;
    this.restorePromise = null;
  }

  get managedTabCount() { return this.managedTabs.size; }
  get noneGroupId() { return this.chrome.tabGroups?.TAB_GROUP_ID_NONE ?? -1; }

  makeEntry(tabId, url = "about:blank", title = "", initializing = false) {
    return { tabId, attached: false, attachPromise: null, initializing, inFlightCount: 0, idleTimer: null, childSessions: new Set(), url, title };
  }

  persistSessionState() {
    this.chrome?.storage?.session?.set?.({
      [STATE_KEY]: { fairyGroupId: this.fairyGroupId, managedTabIds: [...this.managedTabs.keys()], activeTabId: this.activeTabId },
    }).catch(() => {});
  }

  ensureRestored() {
    if (!this.restorePromise) this.restorePromise = this.restoreSessionState().catch(() => {});
    return this.restorePromise;
  }

  async restoreSessionState() {
    const store = this.chrome?.storage?.session;
    if (!store?.get) return;
    let saved;
    try { saved = (await store.get([STATE_KEY]))?.[STATE_KEY]; } catch { return; }
    if (!saved || !Number.isInteger(saved.fairyGroupId) || saved.fairyGroupId === this.noneGroupId || saved.fairyGroupId < 0) return;
    const savedIds = (Array.isArray(saved.managedTabIds) ? saved.managedTabIds : []).map(Number).filter((n) => Number.isInteger(n) && n > 0);
    let g;
    try { g = await this.chrome.tabGroups.get(saved.fairyGroupId); } catch {
      this.fairyGroupId = null;
      this.persistSessionState();
      for (const tid of savedIds) this.onEvent({ type: "human_takeover", reason: "tab_group_removed", tab_id: String(tid) });
      return;
    }
    if (!g || g.id !== saved.fairyGroupId) return;
    this.fairyGroupId = g.id;
    const movedOut = [];
    for (const tid of savedIds) {
      if (this.managedTabs.has(tid)) continue;
      try {
        const t = await this.chrome.tabs.get(tid);
        if (t && t.groupId === g.id) this.managedTabs.set(tid, this.makeEntry(tid, t.url || t.pendingUrl || "", t.title || ""));
        else if (t) movedOut.push(tid);
      } catch {}
    }
    if (this.managedTabs.size === 0) { this.fairyGroupId = null; this.activeTabId = null; }
    else this.activeTabId = Number.isInteger(saved.activeTabId) && this.managedTabs.has(saved.activeTabId) ? saved.activeTabId : (this.managedTabs.keys().next().value ?? null);
    this.persistSessionState();
    for (const tid of movedOut) this.onEvent({ type: "human_takeover", reason: "tab_moved_out_of_group", tab_id: String(tid) });
  }

  async ensureFairyGroup(tabId) {
    if (this.fairyGroupId !== null && this.fairyGroupId !== this.noneGroupId) {
      let g = null;
      try { g = await this.chrome.tabGroups.get(this.fairyGroupId); } catch { this.fairyGroupId = null; }
      if (g && g.id === this.fairyGroupId) {
        if (typeof g.windowId === "number" && this.chrome.tabs?.move) {
          const t = await this.chrome.tabs.get(tabId);
          if (t && typeof t.windowId === "number" && t.windowId !== g.windowId) {
            await this.chrome.tabs.move(tabId, { windowId: g.windowId, index: -1 });
          }
        }
        await this.chrome.tabs.group({ tabIds: [tabId], groupId: this.fairyGroupId });
        this.persistSessionState();
        return this.fairyGroupId;
      }
      this.fairyGroupId = null;
    }
    const gid = await this.chrome.tabs.group({ tabIds: [tabId] });
    this.fairyGroupId = gid;
    if (this.chrome.tabGroups?.update) await this.chrome.tabGroups.update(gid, { title: GROUP_TITLE, color: GROUP_COLOR });
    this.persistSessionState();
    return gid;
  }

  async assertManagedTab(tabId) {
    const id = Number(tabId);
    if (!Number.isInteger(id) || id <= 0) throw err("Invalid tab ID.", "INVALID_TAB_ID");
    const entry = this.managedTabs.get(id);
    if (!entry) throw err("Tab is outside Fairy tab group.", "TAB_NOT_MANAGED");
    let tab;
    try { tab = await this.chrome.tabs.get(id); } catch {
      this.forgetTab(id);
      throw err("Managed tab not found.", "TAB_NOT_FOUND");
    }
    if (!tab || this.fairyGroupId === null || tab.groupId === this.noneGroupId || tab.groupId !== this.fairyGroupId) {
      await this.detachAndForget(id, "tab_moved_out_of_group");
      throw err("Tab moved out of Fairy group.", "TAB_NOT_MANAGED");
    }
    entry.url = tab.url || tab.pendingUrl || entry.url || "";
    entry.title = tab.title || entry.title || "";
    return { entry, tab };
  }

  async verifyTabUrl(id, tab, checkDNS = false) {
    const urls = [...new Set([tab?.url, tab?.pendingUrl].map((v) => String(v || "").trim()).filter((v) => v && v !== "about:blank"))];
    for (const cur of urls) {
      if (!isAllowedNavigationURL(cur, { allowBlank: true })) {
        await this.chrome.tabs.update(id, { url: "about:blank" }).catch(() => {});
        throw err("Blocked browser URL.", "ssrf_blocked");
      }
      if (checkDNS && /^https?:/i.test(cur) && typeof this.onFetchCheck === "function") {
        let ok = false;
        try { ok = (await this.onFetchCheck({ tab_id: String(id), url: cur, resource_type: "Document" })) === true; } catch { ok = false; }
        if (!ok) {
          await this.chrome.tabs.update(id, { url: "about:blank" }).catch(() => {});
          throw err("Blocked browser URL by DNS re-check.", "ssrf_blocked");
        }
      }
    }
  }

  async listManagedTabs() {
    const out = [];
    for (const id of [...this.managedTabs.keys()]) {
      let tab;
      try { tab = await this.chrome.tabs.get(id); } catch { this.forgetTab(id); continue; }
      if (!tab || this.fairyGroupId === null || tab.groupId === this.noneGroupId || tab.groupId !== this.fairyGroupId) {
        await this.detachAndForget(id, "tab_moved_out_of_group");
        continue;
      }
      const entry = this.managedTabs.get(id);
      if (entry) { entry.url = tab.url || tab.pendingUrl || ""; entry.title = tab.title || ""; }
      out.push({ tab_id: String(id), url: tab.url || tab.pendingUrl || "", title: tab.title || "", active: id === this.activeTabId });
    }
    return { active_tab_id: this.activeTabId ? String(this.activeTabId) : "", tabs: out };
  }

  async createManagedTab(targetUrl = "about:blank", opts = {}) {
    const finalUrl = (typeof targetUrl === "string" ? targetUrl.trim() : "") || "about:blank";
    if (finalUrl !== "about:blank" && !isAllowedNavigationURL(finalUrl, { allowBlank: false })) throw err("Blocked browser URL.", "ssrf_blocked");
    const createOpts = { url: "about:blank", active: opts.active === true };
    if (this.fairyGroupId !== null && this.fairyGroupId !== this.noneGroupId) {
      try {
        const g = await this.chrome.tabGroups.get(this.fairyGroupId);
        if (g && typeof g.windowId === "number") createOpts.windowId = g.windowId;
      } catch { this.fairyGroupId = null; }
    }
    const created = await this.chrome.tabs.create(createOpts);
    const id = created.id;
    const entry = this.makeEntry(id, "about:blank", created.title || "", true);
    this.managedTabs.set(id, entry);
    try {
      await this.ensureFairyGroup(id);
      entry.initializing = false;
      await this.attachDebugger(id);
      this.activeTabId = id;
      this.persistSessionState();
      if (finalUrl !== "about:blank") {
        await this.sendCDP(id, "Page.navigate", { url: finalUrl });
        entry.url = finalUrl;
      }
      this.emitStatus();
      return { tab_id: String(id), url: entry.url, title: entry.title };
    } catch (e) {
      entry.initializing = false;
      await this.detachDebugger(id);
      this.forgetTab(id);
      await this.chrome.tabs.remove(id).catch(() => {});
      throw e;
    }
  }

  async activateManagedTab(tabId) {
    const { tab } = await this.assertManagedTab(tabId);
    const id = Number(tabId);
    this.activeTabId = id;
    this.persistSessionState();
    await this.chrome.tabs.update(id, { active: true });
    if (tab.windowId !== undefined && this.chrome.windows?.update) {
      await this.chrome.windows.update(tab.windowId, { focused: true }).catch(() => {});
    }
    return { tab_id: String(id), url: tab.url || tab.pendingUrl || "", title: tab.title || "" };
  }

  async closeManagedTab(tabId) {
    const id = Number(tabId);
    await this.assertManagedTab(id);
    await this.detachDebugger(id);
    this.forgetTab(id);
    await this.chrome.tabs.remove(id).catch(() => {});
    this.emitStatus();
    return { closed_tab_id: String(id), active_tab_id: this.activeTabId ? String(this.activeTabId) : "" };
  }

  async attachDebugger(tabId, opts = {}) {
    const id = Number(tabId);
    const { entry, tab } = await this.assertManagedTab(id);
    this.clearIdleTimer(entry);
    if (entry.attached) return;
    if (entry.attachPromise) {
      await entry.attachPromise;
      if (opts.navigatingToSafeUrl !== true) {
        const latest = await this.chrome.tabs.get(id).catch(() => tab);
        await this.verifyTabUrl(id, latest, true);
      }
      return;
    }
    const task = (async () => {
      if (opts.navigatingToSafeUrl === true) {
        const urls = [tab?.url, tab?.pendingUrl].map((v) => String(v || "").trim()).filter((v) => v && v !== "about:blank");
        if (urls.some((u) => !isAllowedNavigationURL(u, { allowBlank: true }))) {
          await this.chrome.tabs.update(id, { url: "about:blank" }).catch(() => {});
        }
      } else {
        await this.verifyTabUrl(id, tab, true);
      }
      await this.chrome.debugger.attach({ tabId: id }, CDP_VER);
      entry.attached = true;
      entry.childSessions.clear();
      try {
        await this.rawSend(id, "Page.enable", {});
        await this.rawSend(id, "DOM.enable", {});
        await this.rawSend(id, "Accessibility.enable", {});
        await this.rawSend(id, "Fetch.enable", { patterns: [{ urlPattern: "*", requestStage: "Request" }] });
        await this.rawSend(id, "Target.setAutoAttach", { autoAttach: true, waitForDebuggerOnStart: true, flatten: true });
      } catch (e) {
        await this.detachDebugger(id);
        throw e;
      }
      this.scheduleIdleDetach(id);
    })();
    entry.attachPromise = task;
    try { await task; } finally { if (entry.attachPromise === task) entry.attachPromise = null; }
  }

  async detachDebugger(tabId) {
    const id = Number(tabId);
    const entry = this.managedTabs.get(id);
    if (entry) { this.clearIdleTimer(entry); entry.childSessions.clear(); }
    if (!entry || !entry.attached) return;
    entry.attached = false;
    await this.chrome.debugger.detach({ tabId: id }).catch(() => {});
  }

  async detachAll() { for (const id of [...this.managedTabs.keys()]) await this.detachDebugger(id); }

  validateCDP(entry, method, params, sid) {
    if (typeof method !== "string" || !ALLOWED_CDP_METHODS.has(method)) throw err("CDP method not allowed.", "CDP_METHOD_NOT_ALLOWED");
    if (sid !== undefined && (typeof sid !== "string" || !sid || !entry.childSessions.has(sid))) throw err("CDP sessionId not allowed.", "CDP_SESSION_NOT_ALLOWED");
    if (method === "Page.navigate" && !isAllowedNavigationURL(params?.url, { allowBlank: true })) throw err("Blocked browser URL.", "ssrf_blocked");
    if (method === "DOM.setFileInputFiles") {
      const f = params?.files;
      if (!Array.isArray(f) || f.length < 1 || f.length > 10 || !f.every(isAbsPath)) throw err("Invalid file paths.", "INVALID_CDP_PARAMS");
    }
  }

  async sendCDP(tabId, method, params = {}, sessionId = undefined) {
    const id = Number(tabId);
    const { entry, tab } = await this.assertManagedTab(id);
    this.validateCDP(entry, method, params, sessionId);
    const isNav = method === "Page.navigate";
    if (!entry.attached) await this.attachDebugger(id, { navigatingToSafeUrl: isNav });
    else if (!isNav) await this.verifyTabUrl(id, tab, false);
    if (sessionId !== undefined && !entry.childSessions.has(sessionId)) throw err("CDP sessionId not allowed.", "CDP_SESSION_NOT_ALLOWED");
    this.clearIdleTimer(entry);
    entry.inFlightCount += 1;
    try {
      return (await this.chrome.debugger.sendCommand(sessionId ? { tabId: id, sessionId } : { tabId: id }, method, params || {})) || {};
    } finally {
      entry.inFlightCount = Math.max(0, entry.inFlightCount - 1);
      this.scheduleIdleDetach(id);
    }
  }

  async rawSend(tabId, method, params = {}, sessionId = undefined) {
    return (await this.chrome.debugger.sendCommand(sessionId ? { tabId, sessionId } : { tabId }, method, params || {})) || {};
  }

  scheduleIdleDetach(tabId) {
    if (this.idleDetachMs <= 0) return;
    const entry = this.managedTabs.get(tabId);
    if (!entry || !entry.attached || entry.inFlightCount > 0) return;
    this.clearIdleTimer(entry);
    entry.idleTimer = setTimeout(() => {
      const cur = this.managedTabs.get(tabId);
      if (cur && cur.attached && cur.inFlightCount === 0) this.detachDebugger(tabId).catch(() => {});
    }, this.idleDetachMs);
  }

  clearIdleTimer(entry) { if (entry?.idleTimer) { clearTimeout(entry.idleTimer); entry.idleTimer = null; } }

  forgetTab(tabId) {
    const entry = this.managedTabs.get(tabId);
    if (entry) { this.clearIdleTimer(entry); entry.childSessions.clear(); this.managedTabs.delete(tabId); }
    if (this.activeTabId === tabId) this.activeTabId = this.managedTabs.keys().next().value ?? null;
    if (this.managedTabs.size === 0) this.fairyGroupId = null;
    this.persistSessionState();
  }

  async detachAndForget(tabId, reason) {
    if (!this.managedTabs.has(tabId)) return;
    await this.detachDebugger(tabId);
    this.forgetTab(tabId);
    this.emitStatus();
    this.onEvent({ type: "human_takeover", reason, tab_id: String(tabId) });
  }

  async handleTabCreated(tab) {
    if (!tab || !Number.isInteger(tab.id) || this.managedTabs.has(tab.id)) return;
    if (!Number.isInteger(tab.openerTabId) || !this.managedTabs.has(tab.openerTabId)) return;
    const urls = [tab.url, tab.pendingUrl].map((v) => String(v || "").trim()).filter((v) => v && v !== "about:blank");
    if (urls.some((u) => !isAllowedNavigationURL(u, { allowBlank: true }))) {
      await this.chrome.tabs.remove(tab.id).catch(() => {});
      return;
    }
    const u = String(tab.pendingUrl || tab.url || "").trim();
    const entry = this.makeEntry(tab.id, u || "about:blank", tab.title || "", true);
    this.managedTabs.set(tab.id, entry);
    try {
      await this.ensureFairyGroup(tab.id);
      entry.initializing = false;
      await this.attachDebugger(tab.id);
      this.persistSessionState();
      this.emitStatus();
    } catch {
      entry.initializing = false;
      await this.detachDebugger(tab.id);
      this.forgetTab(tab.id);
      await this.chrome.tabs.remove(tab.id).catch(() => {});
    }
  }

  async handleTabGroupRemoved(group) {
    if (!group || this.fairyGroupId === null || group.id !== this.fairyGroupId) return;
    const ids = [...this.managedTabs.keys()];
    this.fairyGroupId = null;
    for (const id of ids) await this.detachAndForget(id, "tab_group_removed");
    if (ids.length === 0) {
      this.persistSessionState();
      this.emitStatus();
      this.onEvent({ type: "human_takeover", reason: "tab_group_removed", tab_id: "" });
    }
  }

  async handleTabUpdated(tabId, info, tab) {
    const entry = this.managedTabs.get(tabId);
    if (!entry) return;
    if (!entry.initializing && tab && typeof tab.groupId === "number" && this.fairyGroupId !== null && (tab.groupId === this.noneGroupId || tab.groupId !== this.fairyGroupId)) {
      await this.detachAndForget(tabId, "tab_moved_out_of_group");
      return;
    }
    if (info?.url) entry.url = info.url;
    if (info?.title) entry.title = info.title;
  }

  async handleTabDetached(tabId) {
    const entry = this.managedTabs.get(tabId);
    if (entry && !entry.initializing) await this.detachAndForget(tabId, "tab_detached");
  }

  async handleTabRemoved(tabId) {
    const entry = this.managedTabs.get(tabId);
    if (!entry) return;
    entry.attached = false;
    this.forgetTab(tabId);
    this.emitStatus();
    this.onEvent({ type: "tab_closed", tab_id: String(tabId) });
  }

  async handleDebuggerDetached(src, reason) {
    const id = src?.tabId;
    const entry = id ? this.managedTabs.get(id) : null;
    if (!entry) return;
    this.clearIdleTimer(entry);
    entry.attached = false;
    entry.childSessions.clear();
    if (reason === "canceled_by_user") this.onEvent({ type: "human_takeover", reason: "debugger_detached_by_user", tab_id: String(id) });
  }

  async handleDebuggerEvent(src, method, params = {}) {
    const id = src?.tabId;
    const entry = id ? this.managedTabs.get(id) : null;
    if (!id || !entry) return;
    const sid = src.sessionId;
    if (method === "Page.javascriptDialogOpening") {
      await this.rawSend(id, "Page.handleJavaScriptDialog", { accept: params.type === "alert" || params.type === "beforeunload" }, sid).catch(() => {});
      return;
    }
    if (method === "Target.detachedFromTarget") {
      if (params.sessionId) entry.childSessions.delete(params.sessionId);
      return;
    }
    if (method === "Target.attachedToTarget") {
      const csid = params.sessionId;
      if (!csid) return;
      entry.childSessions.add(csid);
      try {
        await this.rawSend(id, "Fetch.enable", { patterns: [{ urlPattern: "*", requestStage: "Request" }] }, csid);
        const ttype = params.targetInfo?.type || "";
        if (!ttype || ttype === "iframe" || ttype === "page") {
          await this.rawSend(id, "Target.setAutoAttach", { autoAttach: true, waitForDebuggerOnStart: true, flatten: true }, csid);
        }
        if (params.waitingForDebugger === true) await this.rawSend(id, "Runtime.runIfWaitingForDebugger", {}, csid).catch(() => {});
      } catch {
        entry.childSessions.delete(csid);
        const tid = params.targetInfo?.targetId;
        if (tid) await this.rawSend(id, "Target.closeTarget", { targetId: tid }).catch(() => {});
      }
      return;
    }
    if (method === "Fetch.requestPaused" && params.requestId) {
      const reqUrl = params.request?.url || "";
      const rt = params.resourceType || "";
      const isSub = Boolean(rt) && rt !== "Document";
      this.clearIdleTimer(entry);
      entry.inFlightCount += 1;
      try {
        let ok = isAllowedNavigationURL(reqUrl, { allowBlank: true, isSubresource: isSub });
        if (ok && reqUrl !== "about:blank" && /^https?:/i.test(reqUrl) && typeof this.onFetchCheck === "function") {
          try { ok = (await this.onFetchCheck({ tab_id: String(id), url: reqUrl, resource_type: rt })) === true; } catch { ok = false; }
        }
        await this.rawSend(id, ok ? "Fetch.continueRequest" : "Fetch.failRequest", ok ? { requestId: params.requestId } : { requestId: params.requestId, errorReason: "BlockedByClient" }, sid).catch(() => {});
      } finally {
        entry.inFlightCount = Math.max(0, entry.inFlightCount - 1);
        this.scheduleIdleDetach(id);
      }
    }
  }

  emitStatus() {
    this.onEvent({ type: "status", managed_tab_count: this.managedTabs.size, active_tab_id: this.activeTabId ? String(this.activeTabId) : "" });
  }
}
