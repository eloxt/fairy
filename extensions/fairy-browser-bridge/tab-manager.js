// Fairy Tab Group isolation + chrome.debugger lifecycle manager.
import { isAllowedNavigationURL } from "./ssrf.js";

const FAIRY_GROUP_TITLE = "Fairy";
const FAIRY_GROUP_COLOR = "grey";
const IDLE_DETACH_MS = 20_000;
const DEBUGGER_PROTOCOL_VERSION = "1.3";

export class FairyTabManager {
  constructor(chromeApi, callbacks = {}) {
    this.chrome = chromeApi;
    this.onEvent = callbacks.onEvent || (() => {});
    this.onFetchCheck = callbacks.onFetchCheck || null;
    this.idleDetachMs = typeof callbacks.idleDetachMs === "number" ? callbacks.idleDetachMs : IDLE_DETACH_MS;
    this.fairyGroupId = null;
    this.managedTabs = new Map();
    this.activeTabId = null;
  }

  get managedTabCount() { return this.managedTabs.size; }

  async ensureFairyGroup(tabId) {
    const none = this.chrome.tabGroups?.TAB_GROUP_ID_NONE ?? -1;
    if (this.fairyGroupId !== null && this.fairyGroupId !== none) {
      try {
        const g = await this.chrome.tabGroups.get(this.fairyGroupId);
        if (g && g.id === this.fairyGroupId) {
          await this.chrome.tabs.group({ tabIds: [tabId], groupId: this.fairyGroupId });
          return this.fairyGroupId;
        }
      } catch { this.fairyGroupId = null; }
    }
    const gid = await this.chrome.tabs.group({ tabIds: [tabId] });
    this.fairyGroupId = gid;
    if (this.chrome.tabGroups?.update) {
      await this.chrome.tabGroups.update(gid, { title: FAIRY_GROUP_TITLE, color: FAIRY_GROUP_COLOR });
    }
    return gid;
  }

  async assertManagedTab(tabId) {
    const id = Number(tabId);
    if (!Number.isInteger(id) || id <= 0) throw Object.assign(new Error("Invalid tab identifier."), { code: "INVALID_TAB_ID" });
    const entry = this.managedTabs.get(id);
    if (!entry) throw Object.assign(new Error("Access denied: tab is outside Fairy's dedicated tab group."), { code: "TAB_NOT_MANAGED" });
    let tab;
    try { tab = await this.chrome.tabs.get(id); } catch {
      this.forgetTab(id);
      throw Object.assign(new Error("Managed tab no longer exists."), { code: "TAB_NOT_FOUND" });
    }
    const none = this.chrome.tabGroups?.TAB_GROUP_ID_NONE ?? -1;
    if (!tab || this.fairyGroupId === null || tab.groupId === none || tab.groupId !== this.fairyGroupId) {
      await this.detachAndForget(id, "tab_moved_out_of_group");
      throw Object.assign(new Error("Access denied: tab was moved out of Fairy's tab group."), { code: "TAB_NOT_MANAGED" });
    }
    entry.url = tab.url || tab.pendingUrl || entry.url || "";
    entry.title = tab.title || entry.title || "";
    return { entry, tab };
  }

  async listManagedTabs() {
    const out = [];
    const none = this.chrome.tabGroups?.TAB_GROUP_ID_NONE ?? -1;
    for (const id of Array.from(this.managedTabs.keys())) {
      let tab = null;
      try { tab = await this.chrome.tabs.get(id); } catch { this.forgetTab(id); continue; }
      if (!tab || this.fairyGroupId === null || tab.groupId === none || tab.groupId !== this.fairyGroupId) {
        await this.detachAndForget(id, "tab_moved_out_of_group");
        continue;
      }
      const entry = this.managedTabs.get(id);
      if (entry) { entry.url = tab.url || tab.pendingUrl || ""; entry.title = tab.title || ""; }
      out.push({ tab_id: String(id), url: tab.url || tab.pendingUrl || "", title: tab.title || "", active: id === this.activeTabId });
    }
    return { active_tab_id: this.activeTabId ? String(this.activeTabId) : "", tabs: out };
  }

  // Blank-first: about:blank -> Fairy group -> debugger attach -> fail-closed Fetch.enable -> navigate.
  async createManagedTab(targetUrl = "about:blank", options = {}) {
    const finalUrl = (typeof targetUrl === "string" ? targetUrl.trim() : "") || "about:blank";
    if (finalUrl !== "about:blank" && !isAllowedNavigationURL(finalUrl, { allowBlank: false })) {
      throw Object.assign(new Error("Blocked browser URL: only public http and https addresses are allowed."), { code: "ssrf_blocked" });
    }
    const created = await this.chrome.tabs.create({ url: "about:blank", active: options.active === true });
    const id = created.id;
    const entry = { tabId: id, attached: false, inFlightCount: 0, idleTimer: null, url: "about:blank", title: created.title || "" };
    this.managedTabs.set(id, entry);
    try {
      await this.ensureFairyGroup(id);
      await this.attachDebugger(id);
      this.activeTabId = id;
      if (finalUrl !== "about:blank") {
        await this.sendCDP(id, "Page.navigate", { url: finalUrl });
        entry.url = finalUrl;
      }
      this.emitStatus();
      return { tab_id: String(id), url: entry.url, title: entry.title };
    } catch (err) {
      await this.detachDebugger(id);
      this.forgetTab(id);
      await this.chrome.tabs.remove(id).catch(() => {});
      throw err;
    }
  }

  async activateManagedTab(tabId) {
    const { tab } = await this.assertManagedTab(tabId);
    const id = Number(tabId);
    this.activeTabId = id;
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

  async attachDebugger(tabId) {
    const id = Number(tabId);
    const { entry } = await this.assertManagedTab(id);
    this.clearIdleTimer(entry);
    if (entry.attached) return;
    await this.chrome.debugger.attach({ tabId: id }, DEBUGGER_PROTOCOL_VERSION);
    entry.attached = true;
    try {
      await this.rawSend(id, "Page.enable", {});
      await this.rawSend(id, "DOM.enable", {});
      await this.rawSend(id, "Accessibility.enable", {});
      await this.rawSend(id, "Fetch.enable", { patterns: [{ urlPattern: "*", requestStage: "Request" }] });
      await this.rawSend(id, "Target.setAutoAttach", { autoAttach: true, waitForDebuggerOnStart: true, flatten: true }).catch(() => {});
    } catch (err) {
      await this.detachDebugger(id);
      throw err;
    }
  }

  async detachDebugger(tabId) {
    const id = Number(tabId);
    const entry = this.managedTabs.get(id);
    if (entry) this.clearIdleTimer(entry);
    if (!entry || !entry.attached) return;
    entry.attached = false;
    await this.chrome.debugger.detach({ tabId: id }).catch(() => {});
  }

  async detachAll() {
    for (const id of Array.from(this.managedTabs.keys())) await this.detachDebugger(id);
  }

  async sendCDP(tabId, method, params = {}, sessionId = undefined) {
    const id = Number(tabId);
    const { entry } = await this.assertManagedTab(id);
    if (!entry.attached) await this.attachDebugger(id);
    this.clearIdleTimer(entry);
    entry.inFlightCount += 1;
    try {
      const target = sessionId ? { tabId: id, sessionId } : { tabId: id };
      return (await this.chrome.debugger.sendCommand(target, method, params || {})) || {};
    } finally {
      entry.inFlightCount = Math.max(0, entry.inFlightCount - 1);
      this.scheduleIdleDetach(id);
    }
  }

  async rawSend(tabId, method, params = {}, sessionId = undefined) {
    const target = sessionId ? { tabId, sessionId } : { tabId };
    return (await this.chrome.debugger.sendCommand(target, method, params || {})) || {};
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

  clearIdleTimer(entry) {
    if (entry?.idleTimer) { clearTimeout(entry.idleTimer); entry.idleTimer = null; }
  }

  forgetTab(tabId) {
    const entry = this.managedTabs.get(tabId);
    if (entry) { this.clearIdleTimer(entry); this.managedTabs.delete(tabId); }
    if (this.activeTabId === tabId) {
      const next = this.managedTabs.keys().next();
      this.activeTabId = next.done ? null : next.value;
    }
    if (this.managedTabs.size === 0) this.fairyGroupId = null;
  }

  async detachAndForget(tabId, reason) {
    if (!this.managedTabs.has(tabId)) return;
    await this.detachDebugger(tabId);
    this.forgetTab(tabId);
    this.emitStatus();
    this.onEvent({ type: "human_takeover", reason, tab_id: String(tabId) });
  }

  async handleTabUpdated(tabId, changeInfo, tab) {
    const entry = this.managedTabs.get(tabId);
    if (!entry) return;
    const none = this.chrome.tabGroups?.TAB_GROUP_ID_NONE ?? -1;
    if (tab && typeof tab.groupId === "number" && this.fairyGroupId !== null && (tab.groupId === none || tab.groupId !== this.fairyGroupId)) {
      await this.detachAndForget(tabId, "tab_moved_out_of_group");
      return;
    }
    if (changeInfo?.url) entry.url = changeInfo.url;
    if (changeInfo?.title) entry.title = changeInfo.title;
  }

  async handleTabDetached(tabId) { if (this.managedTabs.has(tabId)) await this.detachAndForget(tabId, "tab_detached"); }

  async handleTabRemoved(tabId) {
    const entry = this.managedTabs.get(tabId);
    if (!entry) return;
    entry.attached = false;
    this.forgetTab(tabId);
    this.emitStatus();
    this.onEvent({ type: "tab_closed", tab_id: String(tabId) });
  }

  async handleDebuggerDetached(source, reason) {
    const id = source?.tabId;
    const entry = id ? this.managedTabs.get(id) : null;
    if (!entry) return;
    this.clearIdleTimer(entry);
    entry.attached = false;
    if (reason === "canceled_by_user") {
      this.onEvent({ type: "human_takeover", reason: "debugger_detached_by_user", tab_id: String(id) });
    }
  }

  async handleDebuggerEvent(source, method, params = {}) {
    const id = source?.tabId;
    if (!id || !this.managedTabs.has(id)) return;
    const sid = source.sessionId;
    if (method === "Page.javascriptDialogOpening") {
      await this.rawSend(id, "Page.handleJavaScriptDialog", { accept: params.type === "alert" }, sid).catch(() => {});
      return;
    }
    if (method === "Target.attachedToTarget") {
      const childSid = params.sessionId;
      if (!childSid) return;
      try {
        await this.rawSend(id, "Fetch.enable", { patterns: [{ urlPattern: "*", requestStage: "Request" }] }, childSid);
        if (params.waitingForDebugger === true) {
          await this.rawSend(id, "Runtime.runIfWaitingForDebugger", {}, childSid).catch(() => {});
        }
      } catch {
        const tid = params.targetInfo?.targetId;
        if (tid) await this.rawSend(id, "Target.closeTarget", { targetId: tid }).catch(() => {});
      }
      return;
    }
    if (method === "Fetch.requestPaused") {
      const requestId = params.requestId;
      if (!requestId) return;
      const reqUrl = params.request?.url || "";
      const resourceType = params.resourceType || "";
      let allowed = isAllowedNavigationURL(reqUrl, { allowBlank: true, isSubresource: resourceType !== "Document" });
      if (allowed && reqUrl !== "about:blank" && /^https?:/i.test(reqUrl) && typeof this.onFetchCheck === "function") {
        try {
          allowed = (await this.onFetchCheck({ tab_id: String(id), url: reqUrl, resource_type: resourceType })) === true;
        } catch { allowed = false; }
      }
      await this.rawSend(
        id,
        allowed ? "Fetch.continueRequest" : "Fetch.failRequest",
        allowed ? { requestId } : { requestId, errorReason: "BlockedByClient" },
        sid,
      ).catch(() => {});
    }
  }

  emitStatus() {
    this.onEvent({ type: "status", managed_tab_count: this.managedTabs.size, active_tab_id: this.activeTabId ? String(this.activeTabId) : "" });
  }
}
