// Fairy Browser popup controller (bilingual via _locales, zero technical jargon).

const msg = (key, fallback = "") => {
  try {
    return chrome.i18n.getMessage(key) || fallback;
  } catch {
    return fallback;
  }
};

const byId = (id) => document.getElementById(id);

function localizeStaticUI() {
  byId("extName").textContent = msg("extName", "Fairy Browser");
  byId("pairingLabel").textContent = msg("pairingLabel", "One-time pairing code");
  byId("codeInput").placeholder = msg("pairingPlaceholder", "Paste code from Fairy Settings");
  byId("connectBtn").textContent = msg("connectButton", "Connect");
  byId("disconnectBtn").textContent = msg("disconnectButton", "Disconnect");
  byId("takeOverBtn").textContent = msg("takeOverButton", "Take over");
  byId("managedTabsLabel").textContent = msg("managedTabsLabel", "Fairy tabs");
  byId("disconnectedHint").textContent = msg("hintDisconnected", "");
  byId("connectedHint").textContent = msg("hintConnected", "");
}

function renderStatus(status) {
  const state = status?.state || "disconnected";
  const isConnected = state === "connected";
  const isConnecting = state === "connecting";

  byId("statusDot").classList.toggle("connected", isConnected);
  byId("statusText").textContent = isConnected
    ? msg("statusConnected", "Connected")
    : isConnecting
      ? msg("statusConnecting", "Connecting…")
      : msg("statusDisconnected", "Not connected");

  byId("disconnectedView").hidden = isConnected;
  byId("connectedView").hidden = !isConnected;
  byId("managedTabsCount").textContent = String(status?.managedTabCount || 0);

  const errorEl = byId("errorText");
  if (status?.errorKey) {
    errorEl.textContent = msg(status.errorKey, "");
    errorEl.hidden = !errorEl.textContent;
  } else {
    errorEl.textContent = "";
    errorEl.hidden = true;
  }
}

async function refresh() {
  try {
    const resp = await chrome.runtime.sendMessage({ type: "get_status" });
    if (resp?.status) {
      renderStatus(resp.status);
    }
  } catch {
    renderStatus({ state: "disconnected", managedTabCount: 0 });
  }
}

localizeStaticUI();

byId("connectBtn").addEventListener("click", async () => {
  const code = byId("codeInput").value.trim();
  const resp = await chrome.runtime.sendMessage({ type: "connect", code }).catch(() => null);
  if (resp?.status) {
    renderStatus(resp.status);
  }
});

byId("codeInput").addEventListener("keydown", (ev) => {
  if (ev.key === "Enter") {
    byId("connectBtn").click();
  }
});

byId("disconnectBtn").addEventListener("click", async () => {
  byId("codeInput").value = "";
  const resp = await chrome.runtime.sendMessage({ type: "disconnect" }).catch(() => null);
  if (resp?.status) {
    renderStatus(resp.status);
  }
});

byId("takeOverBtn").addEventListener("click", async () => {
  await chrome.runtime.sendMessage({ type: "take_over" }).catch(() => null);
  const notice = byId("takeOverNotice");
  notice.textContent = msg("takeOverDone", "Handed back to you");
  notice.hidden = false;
  setTimeout(() => {
    notice.hidden = true;
  }, 2500);
});

chrome.storage.onChanged.addListener((changes, area) => {
  if (area === "session" && changes.fairyRelayStatus?.newValue) {
    renderStatus(changes.fairyRelayStatus.newValue);
  }
});

refresh();
