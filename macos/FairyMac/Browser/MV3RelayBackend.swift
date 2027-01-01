import Darwin
import FairyCore
import Foundation
import Observation

// MARK: - Observable Relay Controller (UI & Coordinator Bridge)

public enum MV3ExtensionConnectionStatus: Sendable, Equatable {
    case stopped
    case waiting
    case connected(browserName: String, extensionID: String, managedTabCount: Int)

    public var isConnected: Bool {
        if case .connected = self { return true }
        return false
    }

    public var browserName: String? {
        if case .connected(let name, _, _) = self { return name }
        return nil
    }

    public var managedTabCount: Int {
        if case .connected(_, _, let count) = self { return count }
        return 0
    }
}

/// `@MainActor @Observable` controller managing the local `MV3RelayServer` lifecycle,
/// pairing code rotation, live connection status for Settings Section 5, and extension bundle export.
@MainActor
@Observable
public final class MV3ExtensionRelayController {
    public let relayServer: MV3RelayServer
    public private(set) var status: MV3ExtensionConnectionStatus = .stopped
    public private(set) var pairingCode: String = ""
    public private(set) var lastErrorMessage: String?

    public var onHumanTakeover: (@MainActor (_ reason: String, _ tabID: String) -> Void)?
    public var onTabClosed: (@MainActor (_ tabID: String) -> Void)?

    private let bundledExtensionSourceProvider: (@Sendable () -> URL?)?
    private let allowMainBundleFallback: Bool
    private var stateObservers: [UUID: @MainActor (MV3ExtensionConnectionStatus) -> Void] = [:]
    private var lifecycleGeneration: UInt64 = 0
    private var lifecycleTask: Task<Void, Never>?

    public var isConnected: Bool { status.isConnected }
    public var connectedBrowserName: String? { status.browserName }
    public var managedTabCount: Int { status.managedTabCount }

    public init(
        relayServer: MV3RelayServer? = nil,
        bundledExtensionSourceProvider: (@Sendable () -> URL?)? = nil,
        allowMainBundleFallback: Bool = true
    ) {
        self.relayServer = relayServer ?? MV3RelayServer()
        self.bundledExtensionSourceProvider = bundledExtensionSourceProvider
        self.allowMainBundleFallback = allowMainBundleFallback
        installRelayEventBridge()
    }

    @discardableResult
    public func addStateObserver(
        _ observer: @escaping @MainActor (MV3ExtensionConnectionStatus) -> Void
    ) -> UUID {
        let id = UUID()
        stateObservers[id] = observer
        return id
    }

    public func removeStateObserver(id: UUID) {
        stateObservers.removeValue(forKey: id)
    }

    /// Awaits any queued lifecycle transition (useful for deterministic test synchronization).
    public func waitForPendingLifecycleTransitions() async {
        await lifecycleTask?.value
    }

    private func enqueueLifecycle(
        skipIfSuperseded: Bool = true,
        _ operation: @escaping @MainActor (_ generation: UInt64) async -> Void
    ) -> Task<Void, Never> {
        lifecycleGeneration &+= 1
        let gen = lifecycleGeneration
        let previous = lifecycleTask
        let task = Task { @MainActor [weak self] in
            await previous?.value
            guard let self else { return }
            if skipIfSuperseded, self.lifecycleGeneration != gen { return }
            await operation(gen)
        }
        lifecycleTask = task
        return task
    }

    /// Starts the loopback relay if not already running and publishes the one-time pairing code.
    public func ensureRelayRunning() {
        lastErrorMessage = nil
        if status != .stopped, !pairingCode.isEmpty {
            return
        }
        let server = relayServer
        _ = enqueueLifecycle { [weak self] gen in
            guard let self else { return }
            do {
                let code = try await server.start()
                guard self.lifecycleGeneration == gen else { return }
                self.pairingCode = code
                let connected = await server.isClientConnected
                guard self.lifecycleGeneration == gen else { return }
                if connected {
                    let browser = await server.connectedBrowserName
                    let extID = await server.connectedExtensionID
                    guard self.lifecycleGeneration == gen else { return }
                    self.updateStatus(.connected(browserName: browser, extensionID: extID, managedTabCount: self.managedTabCount))
                } else {
                    self.updateStatus(.waiting)
                }
            } catch {
                guard self.lifecycleGeneration == gen else { return }
                self.lastErrorMessage = "browser.settings.extension.relay_error"
                self.updateStatus(.stopped)
            }
        }
    }

    /// Async variant of `ensureRelayRunning()` for deterministic lifecycle/test synchronization.
    @discardableResult
    public func startRelayAndWait() async throws -> String {
        lastErrorMessage = nil
        let previous = lifecycleTask
        lifecycleGeneration &+= 1
        let gen = lifecycleGeneration
        let server = relayServer
        var capturedResult: Result<String, Error> = .failure(MV3RelayError.notRunning)
        let task = Task { @MainActor [weak self] in
            await previous?.value
            guard let self, self.lifecycleGeneration == gen else { return }
            do {
                let code = try await server.start()
                guard self.lifecycleGeneration == gen else { return }
                self.pairingCode = code
                if await server.isClientConnected {
                    let browser = await server.connectedBrowserName
                    let extID = await server.connectedExtensionID
                    guard self.lifecycleGeneration == gen else { return }
                    self.updateStatus(.connected(browserName: browser, extensionID: extID, managedTabCount: self.managedTabCount))
                } else {
                    self.updateStatus(.waiting)
                }
                capturedResult = .success(code)
            } catch {
                guard self.lifecycleGeneration == gen else { return }
                self.lastErrorMessage = "browser.settings.extension.relay_error"
                self.updateStatus(.stopped)
                capturedResult = .failure(error)
            }
        }
        lifecycleTask = task
        await task.value
        return try capturedResult.get()
    }

    /// Stops the loopback relay and releases its bound localhost port immediately.
    public func stopRelay() {
        pairingCode = ""
        lastErrorMessage = nil
        updateStatus(.stopped)
        let server = relayServer
        _ = enqueueLifecycle(skipIfSuperseded: false) { _ in
            await server.stop()
        }
    }

    public func stopRelayAndWait() async {
        pairingCode = ""
        lastErrorMessage = nil
        updateStatus(.stopped)
        let server = relayServer
        let task = enqueueLifecycle(skipIfSuperseded: false) { _ in
            await server.stop()
        }
        await task.value
    }

    public nonisolated func stopRelaySynchronously() {
        relayServer.stopSynchronously()
    }

    /// Rotates the pairing secret, disconnects any currently paired extension, and publishes a new pairing code.
    public func refreshPairingCode() {
        lastErrorMessage = nil
        let server = relayServer
        _ = enqueueLifecycle { [weak self] gen in
            guard let self else { return }
            do {
                let code = try await server.refreshPairingCode()
                guard self.lifecycleGeneration == gen else { return }
                self.pairingCode = code
                self.updateStatus(.waiting)
            } catch {
                guard self.lifecycleGeneration == gen else { return }
                self.lastErrorMessage = "browser.settings.extension.refresh_error"
            }
        }
    }

    /// Disconnects the currently paired extension and rotates the secret so it cannot silently reconnect.
    public func disconnectExtension() {
        lastErrorMessage = nil
        let server = relayServer
        _ = enqueueLifecycle(skipIfSuperseded: false) { [weak self] gen in
            let rotated = await server.disconnectClient()
            guard let self, self.lifecycleGeneration == gen else { return }
            self.pairingCode = rotated
            self.updateStatus(rotated.isEmpty ? .stopped : .waiting)
        }
    }

    /// Exports the bundled MV3 extension folder (`FairyBrowserExtension`) into `destinationParentDirectory`
    /// atomically via a staging sibling directory + `replaceItemAt`, stripping `tests/` and `.DS_Store`.
    @discardableResult
    public func exportExtensionBundle(to destinationParentDirectory: URL) throws -> URL {
        guard let sourceDir = resolveBundledExtensionDirectory() else {
            throw NSError(
                domain: "MV3ExtensionRelayController",
                code: -1,
                userInfo: [
                    NSLocalizedDescriptionKey: FairyL10n.string("browser.settings.extension.bundle_missing"),
                    "l10nKey": "browser.settings.extension.bundle_missing",
                ]
            )
        }
        return try Self.copyExtensionBundleAtomically(from: sourceDir, into: destinationParentDirectory)
    }

    /// Off-main-thread atomic bundle export for UI actions (`P2-12`).
    @discardableResult
    public func exportExtensionBundleAsync(to destinationParentDirectory: URL) async throws -> URL {
        guard let sourceDir = resolveBundledExtensionDirectory() else {
            throw NSError(
                domain: "MV3ExtensionRelayController",
                code: -1,
                userInfo: [
                    NSLocalizedDescriptionKey: FairyL10n.string("browser.settings.extension.bundle_missing"),
                    "l10nKey": "browser.settings.extension.bundle_missing",
                ]
            )
        }
        return try await Task.detached(priority: .userInitiated) {
            try Self.copyExtensionBundleAtomically(from: sourceDir, into: destinationParentDirectory)
        }.value
    }

    private nonisolated static func copyExtensionBundleAtomically(
        from sourceDir: URL,
        into destinationParentDirectory: URL
    ) throws -> URL {
        let fm = FileManager.default
        try fm.createDirectory(at: destinationParentDirectory, withIntermediateDirectories: true)
        let targetDir = destinationParentDirectory.appendingPathComponent("FairyBrowserExtension", isDirectory: true)
        let stagingDir = destinationParentDirectory.appendingPathComponent(
            ".FairyBrowserExtension.staging.\(UUID().uuidString)",
            isDirectory: true
        )
        defer {
            if fm.fileExists(atPath: stagingDir.path) {
                try? fm.removeItem(at: stagingDir)
            }
        }
        try fm.copyItem(at: sourceDir, to: stagingDir)
        let testsDir = stagingDir.appendingPathComponent("tests", isDirectory: true)
        if fm.fileExists(atPath: testsDir.path) {
            try? fm.removeItem(at: testsDir)
        }
        let dsStore = stagingDir.appendingPathComponent(".DS_Store")
        if fm.fileExists(atPath: dsStore.path) {
            try? fm.removeItem(at: dsStore)
        }
        if fm.fileExists(atPath: targetDir.path) {
            _ = try fm.replaceItemAt(targetDir, withItemAt: stagingDir)
            return targetDir
        } else {
            try fm.moveItem(at: stagingDir, to: targetDir)
            return targetDir
        }
    }

    public func resolveBundledExtensionDirectory() -> URL? {
        let fm = FileManager.default
        if let provided = bundledExtensionSourceProvider?(),
           fm.fileExists(atPath: provided.appendingPathComponent("manifest.json").path)
        {
            return provided
        }
        if allowMainBundleFallback,
           let bundled = Bundle.main.resourceURL?.appendingPathComponent("FairyBrowserExtension", isDirectory: true),
           fm.fileExists(atPath: bundled.appendingPathComponent("manifest.json").path)
        {
            return bundled
        }
        return nil
    }

    /// Deterministic state injection strictly for SwiftUI visual previews and unit tests.
    internal func pinStateForTesting(
        status: MV3ExtensionConnectionStatus,
        pairingCode: String,
        lastErrorMessage: String? = nil
    ) {
        self.pairingCode = pairingCode
        self.lastErrorMessage = lastErrorMessage
        self.updateStatus(status)
    }

    private func installRelayEventBridge() {
        let server = relayServer
        Task { [weak self] in
            await server.setEventHandler { [weak self] event in
                Task { @MainActor [weak self] in
                    self?.handleRelayEvent(event)
                }
            }
        }
    }

    internal func handleRelayEvent(_ event: MV3RelayEvent) {
        switch event {
        case .connected(let browserName, let extensionID, _):
            // P1-10: Never resurrect stopped controller from late connect event.
            guard status != .stopped else { return }
            lastErrorMessage = nil
            updateStatus(.connected(browserName: browserName, extensionID: extensionID, managedTabCount: 0))

        case .disconnected:
            if status != .stopped {
                updateStatus(.waiting)
            }

        case .statusUpdated(let managedTabCount, _):
            if case .connected(let browserName, let extensionID, _) = status {
                updateStatus(.connected(browserName: browserName, extensionID: extensionID, managedTabCount: managedTabCount))
            }

        case .humanTakeover(let reason, let tabID):
            onHumanTakeover?(reason, tabID)

        case .tabClosed(let tabID):
            onTabClosed?(tabID)
        }
    }

    private func updateStatus(_ next: MV3ExtensionConnectionStatus) {
        guard status != next else { return }
        status = next
        for observer in stateObservers.values {
            observer(next)
        }
    }
}

// MARK: - MV3RelayBackend (`BrowserDriverBackend` over Authenticated Loopback Extension)

/// `BrowserDriverBackend` implementation forwarding all 12 desktop `browser_*` tools and
/// memory-only login QR capture to Fairy's MV3 browser extension through `MV3RelayServer`.
///
/// Security guarantees (parity with `NativeCDPDriver`):
/// - Never falls back to isolated browser when extension is disconnected (returns `extension_not_connected`).
/// - Enforces monotonic `session_epoch` fencing (`EPOCH_STALE`).
/// - Enforces `BrowserSSRFGuard` (with DNS resolution) on every navigation, new tab, back history,
///   post-redirect URL verification, and extension `fetch_check` callback.
/// - Enforces pre-focus and post-focus sensitive input checks (`password`, `one-time-code`, `cc-number`,
///   `cc-csc`, `cc-exp`, `cc-exp-month`, `cc-exp-year`) and AX snapshot redaction.
/// - Enforces `FileSecurity.resolveAndValidateFS` + regular-file `lstat` + approved `site_origin`
///   verification against authoritative `Page.getFrameTree` URL before `DOM.setFileInputFiles`.
/// - Compresses screenshots (`<= 500 KiB`) and ephemeral QR previews (`<= 256 KiB`) strictly in memory.
public actor MV3RelayBackend: BrowserDriverBackend {
    public static let maxScreenshotBytes = ImageBudgetCompressor.defaultMaxBytes // 500 KiB
    public static let maxEphemeralQRBytes = 256 * 1024                           // 256 KiB

    private static let allowedSensitiveNavigationKeys: Set<String> = [
        "escape",
        "tab",
        "shift+tab",
    ]

    private struct ManagedTabState: Sendable {
        let tabId: String
        var url: String
        var title: String
        var refMap: [String: BrowserElementRefTarget]
    }

    private let transport: any MV3RelayTransport
    private let dnsResolver: BrowserSSRFGuard.DNSResolver?
    private var tabs: [String: ManagedTabState] = [:]
    private var activeTabID: String?
    private var sessionEpoch: Int = 1

    public init(
        transport: any MV3RelayTransport,
        dnsResolver: BrowserSSRFGuard.DNSResolver? = nil
    ) {
        self.transport = transport
        self.dnsResolver = dnsResolver
    }

    // MARK: - Session State & Epoch

    public func currentSessionState() async -> (url: String, tabID: String, sessionEpoch: Int) {
        let tabID = activeTabID ?? ""
        let url = activeTabID.flatMap { tabs[$0]?.url } ?? ""
        return (url, tabID, sessionEpoch)
    }

    public func bumpSessionEpoch() async -> Int {
        sessionEpoch += 1
        return sessionEpoch
    }

    public func handleTabClosed(tabID: String) {
        guard !tabID.isEmpty else { return }
        tabs.removeValue(forKey: tabID)
        if activeTabID == tabID {
            activeTabID = tabs.keys.first
        }
    }

    public func handleTabGroupRemoved() {
        tabs.removeAll()
        activeTabID = nil
    }

    public func activateBrowserWindow() async {
        guard await transport.isClientConnected,
              let tabID = activeTabID,
              !tabID.isEmpty
        else { return }
        _ = try? await transport.sendRPC(
            method: "tabs.activate",
            params: ["tab_id": .string(tabID)],
            timeoutSeconds: 5.0
        )
    }

    public func shutdown() async {
        if await transport.isClientConnected {
            _ = try? await transport.sendRPC(
                method: "session.shutdown",
                params: [:],
                timeoutSeconds: 5.0
            )
        }
        tabs.removeAll()
        activeTabID = nil
    }

    public nonisolated func terminateProcessGroupSynchronously(gracePeriod: TimeInterval = 0.2) {
        _ = gracePeriod
        transport.stopSynchronously()
    }

    // MARK: - Tool Execution Router

    public func execute(
        _ request: WSToolInvokePayload,
        policy: LocalToolsRuntimePolicy
    ) async -> WSToolResultPayload {
        if !policy.allowBrowserAutomation {
            if policy.isWaitingForBrowserExtension {
                return .failure(
                    for: request,
                    code: "extension_not_connected",
                    message: "Daily browser extension is not connected. Open Fairy Settings -> Permissions -> Browser control to pair your browser extension."
                )
            }
            return .failure(
                for: request,
                code: "permission_denied",
                message: "Browser automation is disabled in macOS Settings."
            )
        }

        if let requestedEpoch = request.effectiveSessionEpoch {
            if requestedEpoch < sessionEpoch {
                return .failure(
                    for: request,
                    code: "EPOCH_STALE",
                    message: "Browser session epoch \(requestedEpoch) is stale (current epoch \(sessionEpoch)); human takeover occurred."
                )
            }
        } else if sessionEpoch > 1 {
            return .failure(
                for: request,
                code: "EPOCH_STALE",
                message: "Missing browser session_epoch while current session epoch is \(sessionEpoch); human takeover occurred."
            )
        }

        let tool = request.toolName.trimmingCharacters(in: .whitespacesAndNewlines)

        // Validate browser_upload_file paths BEFORE checking/touching browser (fail-closed defense-in-depth).
        if tool == "browser_upload_file" {
            return await executeUploadFile(request: request, policy: policy)
        }

        guard await transport.isClientConnected else {
            return .failure(
                for: request,
                code: "extension_not_connected",
                message: "Daily browser extension is not connected. Open Fairy Settings -> Permissions -> Browser control to pair your browser extension."
            )
        }

        do {
            switch tool {
            case "browser_navigate":
                return try await executeNavigate(request: request)
            case "browser_snapshot":
                return try await executeSnapshot(request: request)
            case "browser_screenshot":
                return try await executeScreenshot(request: request)
            case "browser_scroll":
                return try await executeScroll(request: request)
            case "browser_click":
                return try await executeClick(request: request)
            case "browser_type":
                return try await executeType(request: request)
            case "browser_press_key":
                return try await executePressKey(request: request)
            case "browser_select":
                return try await executeSelect(request: request)
            case "browser_wait_for":
                return try await executeWaitFor(request: request)
            case "browser_back":
                return try await executeBack(request: request)
            case "browser_tabs":
                return try await executeTabs(request: request)
            default:
                return .failure(
                    for: request,
                    code: "unsupported_tool",
                    message: "Unsupported browser tool: \(tool)."
                )
            }
        } catch let ssrf as BrowserSSRFError {
            return .failure(for: request, code: ssrf.errorCode, message: ssrf.localizedDescription)
        } catch let relayErr as MV3RelayError {
            switch relayErr {
            case .notConnected, .notRunning:
                return .failure(
                    for: request,
                    code: "extension_not_connected",
                    message: "Daily browser extension is not connected. Open Fairy Settings -> Permissions -> Browser control to pair your browser extension."
                )
            case .rpcError(let code, let message):
                return .failure(for: request, code: code, message: message)
            default:
                return .failure(for: request, code: "browser_extension_error", message: relayErr.localizedDescription)
            }
        } catch {
            return .failure(for: request, code: "browser_error", message: error.localizedDescription)
        }
    }

    // MARK: - Ephemeral Memory-Only Login QR Capture

    public func captureEphemeralLoginQR(tabID: String?) async -> WSBrowserQRResponsePayload {
        guard await transport.isClientConnected else {
            return WSBrowserQRResponsePayload(
                requestID: "",
                ok: false,
                errorCode: "extension_not_connected",
                errorMessage: "Daily browser extension is not connected."
            )
        }

        let resolvedTabID: String
        if let requested = tabID?.trimmingCharacters(in: .whitespacesAndNewlines),
           !requested.isEmpty,
           tabs[requested] != nil
        {
            resolvedTabID = requested
        } else if let current = activeTabID, tabs[current] != nil {
            resolvedTabID = current
        } else if let first = tabs.keys.first {
            resolvedTabID = first
        } else {
            return WSBrowserQRResponsePayload(
                requestID: "",
                ok: false,
                errorCode: "no_active_session",
                errorMessage: "No active Fairy browser tab is open."
            )
        }

        do {
            let result = try await sendCDP(
                tabID: resolvedTabID,
                method: "Page.captureScreenshot",
                params: [
                    "format": .string("png"),
                    "fromSurface": .bool(true),
                ],
                timeoutSeconds: 10.0
            )
            guard let rawB64 = result["data"]?.stringValue,
                  let pngData = Data(base64Encoded: rawB64),
                  !pngData.isEmpty
            else {
                return WSBrowserQRResponsePayload(
                    requestID: "",
                    ok: false,
                    errorCode: "qr_capture_empty",
                    errorMessage: "Browser extension returned empty screenshot data."
                )
            }
            let compressed = try ImageBudgetCompressor.compressToBudget(
                imageData: pngData,
                maxBytes: Self.maxEphemeralQRBytes
            )
            return WSBrowserQRResponsePayload(
                requestID: "",
                ok: true,
                mediaType: compressed.mediaType,
                imageBase64: compressed.data.base64EncodedString()
            )
        } catch {
            return WSBrowserQRResponsePayload(
                requestID: "",
                ok: false,
                errorCode: "qr_capture_failed",
                errorMessage: error.localizedDescription
            )
        }
    }

    // MARK: - Managed Tab Resolution & CDP Helper

    private func sendCDP(
        tabID: String,
        method: String,
        params: [String: JSONValue] = [:],
        timeoutSeconds: TimeInterval = 15.0
    ) async throws -> JSONValue {
        do {
            return try await transport.sendRPC(
                method: "cdp.send",
                params: [
                    "tab_id": .string(tabID),
                    "method": .string(method),
                    "params": .object(params),
                ],
                timeoutSeconds: timeoutSeconds
            )
        } catch let MV3RelayError.rpcError(code, message) {
            if code == "TAB_NOT_MANAGED" || code == "TAB_NOT_FOUND" {
                handleTabClosed(tabID: tabID)
            }
            throw MV3RelayError.rpcError(code: code, message: message)
        }
    }

    private func resolveManagedTab(requestedTabID: String?) async throws -> ManagedTabState {
        if let requested = requestedTabID?.trimmingCharacters(in: .whitespacesAndNewlines),
           !requested.isEmpty
        {
            if let existing = tabs[requested] {
                return existing
            }
            // Verify against extension's managed tab list (extension enforces Fairy Tab Group isolation).
            let listResp = try await transport.sendRPC(method: "tabs.list", params: [:], timeoutSeconds: 8.0)
            if case .array(let arr) = listResp["tabs"] {
                for item in arr {
                    if item["tab_id"]?.stringValue == requested {
                        let state = ManagedTabState(
                            tabId: requested,
                            url: item["url"]?.stringValue ?? "",
                            title: item["title"]?.stringValue ?? "",
                            refMap: [:]
                        )
                        tabs[requested] = state
                        activeTabID = requested
                        return state
                    }
                }
            }
            throw MV3RelayError.rpcError(
                code: "TAB_NOT_MANAGED",
                message: "Tab '\(requested)' is not in Fairy's dedicated tab group."
            )
        }

        if let current = activeTabID, let existing = tabs[current] {
            return existing
        }

        // Check if extension already has managed tabs in the Fairy group.
        let listResp = try await transport.sendRPC(method: "tabs.list", params: [:], timeoutSeconds: 8.0)
        if case .array(let arr) = listResp["tabs"], let first = arr.first,
           let tid = first["tab_id"]?.stringValue, !tid.isEmpty
        {
            let preferred = listResp["active_tab_id"]?.stringValue
            let chosen = arr.first(where: { $0["tab_id"]?.stringValue == preferred }) ?? first
            let chosenID = chosen["tab_id"]?.stringValue ?? tid
            let state = ManagedTabState(
                tabId: chosenID,
                url: chosen["url"]?.stringValue ?? "",
                title: chosen["title"]?.stringValue ?? "",
                refMap: [:]
            )
            tabs[chosenID] = state
            activeTabID = chosenID
            return state
        }

        // Blank-first managed tab creation in Fairy Tab Group.
        let created = try await transport.sendRPC(
            method: "tabs.create",
            params: [
                "url": .string("about:blank"),
                "active": .bool(true),
            ],
            timeoutSeconds: 15.0
        )
        guard let newID = created["tab_id"]?.stringValue, !newID.isEmpty else {
            throw MV3RelayError.invalidResponse("tabs.create did not return tab_id")
        }
        let state = ManagedTabState(
            tabId: newID,
            url: created["url"]?.stringValue ?? "about:blank",
            title: created["title"]?.stringValue ?? "",
            refMap: [:]
        )
        tabs[newID] = state
        activeTabID = newID
        return state
    }

    // MARK: - 12 Browser Tool Implementations

    private func executeNavigate(request: WSToolInvokePayload) async throws -> WSToolResultPayload {
        let rawURL = request.arguments?["url"]?.stringValue ?? ""
        let safeURL = try await BrowserSSRFGuard.validateURLStringAsync(rawURL, resolveDNS: true, dnsResolver: dnsResolver)
        let tab = try await resolveManagedTab(requestedTabID: request.arguments?["tab_id"]?.stringValue)

        _ = try await sendCDP(
            tabID: tab.tabId,
            method: "Page.navigate",
            params: ["url": .string(safeURL.absoluteString)],
            timeoutSeconds: 25.0
        )
        try? await Task.sleep(nanoseconds: 250_000_000)

        _ = try await verifyCurrentTabURLOrBlank(tabID: tab.tabId)

        return try await captureAndBuildSnapshotResult(
            request: request,
            tabID: tab.tabId,
            maxLines: BrowserAXSnapshotBuilder.defaultMaxLines,
            startLine: 1,
            interactiveOnly: false,
            fallbackURL: safeURL.absoluteString
        )
    }

    private func executeSnapshot(request: WSToolInvokePayload) async throws -> WSToolResultPayload {
        let tab = try await resolveManagedTab(requestedTabID: request.arguments?["tab_id"]?.stringValue)
        let maxLines = request.arguments?["max_lines"]?.intValue ?? BrowserAXSnapshotBuilder.defaultMaxLines
        let startLine = request.arguments?["start_line"]?.intValue ?? 1
        let interactiveOnly = request.arguments?["interactive_only"]?.boolValue ?? false

        return try await captureAndBuildSnapshotResult(
            request: request,
            tabID: tab.tabId,
            maxLines: maxLines,
            startLine: startLine,
            interactiveOnly: interactiveOnly,
            fallbackURL: tab.url
        )
    }

    private func executeScreenshot(request: WSToolInvokePayload) async throws -> WSToolResultPayload {
        let tab = try await resolveManagedTab(requestedTabID: request.arguments?["tab_id"]?.stringValue)
        let fullPage = request.arguments?["full_page"]?.boolValue ?? false

        var params: [String: JSONValue] = [
            "format": .string("png"),
            "fromSurface": .bool(true),
        ]
        if fullPage {
            params["captureBeyondViewport"] = .bool(true)
        }

        let resp = try await sendCDP(
            tabID: tab.tabId,
            method: "Page.captureScreenshot",
            params: params,
            timeoutSeconds: 20.0
        )
        guard let b64 = resp["data"]?.stringValue,
              let rawBytes = Data(base64Encoded: b64),
              !rawBytes.isEmpty
        else {
            return .failure(for: request, code: "screenshot_empty", message: "Browser extension returned empty screenshot.")
        }

        let compressed = try ImageBudgetCompressor.compressToBudget(
            imageData: rawBytes,
            maxBytes: Self.maxScreenshotBytes
        )
        let metadata = try await verifyCurrentTabURLOrBlank(tabID: tab.tabId)
        let effectiveURL = metadata.url.isEmpty ? tab.url : metadata.url
        let origin = URL(string: effectiveURL).map(BrowserSSRFGuard.originString(for:)) ?? ""

        let metaDict: [String: JSONValue] = [
            "ok": .bool(true),
            "origin": .string(origin),
            "url": .string(effectiveURL),
            "title": .string(metadata.title),
            "tab_id": .string(tab.tabId),
            "session_epoch": .int(Int64(sessionEpoch)),
            "width": .int(Int64(compressed.width)),
            "height": .int(Int64(compressed.height)),
            "bytes": .int(Int64(compressed.data.count)),
            "media_type": .string(compressed.mediaType),
        ]

        return WSToolResultPayload(
            callID: request.callID,
            approvalID: request.approvalID,
            toolName: request.toolName,
            ok: true,
            content: encodeJSONString(metaDict),
            mediaType: compressed.mediaType,
            imageBase64: compressed.data.base64EncodedString()
        )
    }

    private func executeScroll(request: WSToolInvokePayload) async throws -> WSToolResultPayload {
        let tab = try await resolveManagedTab(requestedTabID: request.arguments?["tab_id"]?.stringValue)
        let direction = (request.arguments?["direction"]?.stringValue ?? "down").lowercased()
        let amount = max(50, min(4000, Int(request.arguments?["amount"]?.intValue ?? 600)))

        var dx = 0
        var dy = 0
        switch direction {
        case "up": dy = -amount
        case "left": dx = -amount
        case "right": dx = amount
        default: dy = amount
        }

        _ = try await sendCDP(
            tabID: tab.tabId,
            method: "Runtime.evaluate",
            params: [
                "expression": .string("window.scrollBy(\(dx), \(dy)); true;"),
                "returnByValue": .bool(true),
            ],
            timeoutSeconds: 10.0
        )

        return try await captureAndBuildSnapshotResult(
            request: request,
            tabID: tab.tabId,
            maxLines: BrowserAXSnapshotBuilder.defaultMaxLines,
            startLine: 1,
            interactiveOnly: false,
            fallbackURL: tab.url
        )
    }

    private func executeClick(request: WSToolInvokePayload) async throws -> WSToolResultPayload {
        let tab = try await resolveManagedTab(requestedTabID: request.arguments?["tab_id"]?.stringValue)
        let ref = (request.arguments?["ref"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        guard let target = tab.refMap[ref], let backendId = target.backendDOMNodeId else {
            return .failure(
                for: request,
                code: "ref_not_found",
                message: "Element ref '\(ref)' not found in latest snapshot. Call browser_snapshot first."
            )
        }

        let button = request.arguments?["button"]?.stringValue ?? "left"
        let doubleClick = request.arguments?["double_click"]?.boolValue ?? false

        _ = try? await sendCDP(
            tabID: tab.tabId,
            method: "DOM.scrollIntoViewIfNeeded",
            params: ["backendNodeId": .int(Int64(backendId))],
            timeoutSeconds: 5.0
        )

        let box = try await sendCDP(
            tabID: tab.tabId,
            method: "DOM.getBoxModel",
            params: ["backendNodeId": .int(Int64(backendId))],
            timeoutSeconds: 8.0
        )
        let center = extractQuadCenter(from: box)

        let clickCount = doubleClick ? 2 : 1
        for step in 1...clickCount {
            _ = try await sendCDP(
                tabID: tab.tabId,
                method: "Input.dispatchMouseEvent",
                params: [
                    "type": .string("mousePressed"),
                    "x": .double(center.x),
                    "y": .double(center.y),
                    "button": .string(button),
                    "clickCount": .int(Int64(step)),
                ],
                timeoutSeconds: 8.0
            )
            _ = try await sendCDP(
                tabID: tab.tabId,
                method: "Input.dispatchMouseEvent",
                params: [
                    "type": .string("mouseReleased"),
                    "x": .double(center.x),
                    "y": .double(center.y),
                    "button": .string(button),
                    "clickCount": .int(Int64(step)),
                ],
                timeoutSeconds: 8.0
            )
        }

        try? await Task.sleep(nanoseconds: 150_000_000)
        return try await captureAndBuildSnapshotResult(
            request: request,
            tabID: tab.tabId,
            maxLines: BrowserAXSnapshotBuilder.defaultMaxLines,
            startLine: 1,
            interactiveOnly: false,
            fallbackURL: tab.url
        )
    }

    private func executeType(request: WSToolInvokePayload) async throws -> WSToolResultPayload {
        let tab = try await resolveManagedTab(requestedTabID: request.arguments?["tab_id"]?.stringValue)
        let ref = (request.arguments?["ref"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        let text = request.arguments?["text"]?.stringValue ?? ""
        let clear = request.arguments?["clear"]?.boolValue ?? true
        let submit = request.arguments?["submit"]?.boolValue ?? false

        guard let target = tab.refMap[ref], let backendId = target.backendDOMNodeId else {
            return .failure(
                for: request,
                code: "ref_not_found",
                message: "Input element ref '\(ref)' not found in latest snapshot. Call browser_snapshot first."
            )
        }

        if target.isProtected {
            return .failure(
                for: request,
                code: "sensitive_input_requires_human",
                message: "Refusing to type into a protected field. Request human handoff instead."
            )
        }

        let resolvedNode = try await sendCDP(
            tabID: tab.tabId,
            method: "DOM.resolveNode",
            params: ["backendNodeId": .int(Int64(backendId))],
            timeoutSeconds: 5.0
        )
        guard let resolvedObjectId = resolvedNode["object"]?["objectId"]?.stringValue,
              !resolvedObjectId.isEmpty
        else {
            return .failure(
                for: request,
                code: "sensitive_check_failed",
                message: "Unable to resolve input element to verify field sensitivity."
            )
        }

        let sensitivityFn = """
        function() {
            const t = (this.type || '').toLowerCase();
            if (t === 'password') return 'password';
            const ac = (this.getAttribute && (this.getAttribute('autocomplete') || '') || '').toLowerCase();
            const tokens = ac.split(/\\s+/).filter(Boolean);
            const sensitive = ['current-password', 'new-password', 'one-time-code', 'cc-number', 'cc-csc', 'cc-exp', 'cc-exp-month', 'cc-exp-year'];
            for (const tok of tokens) {
                if (sensitive.includes(tok)) return tok;
            }
            return '';
        }
        """
        let inspectResp = try await sendCDP(
            tabID: tab.tabId,
            method: "Runtime.callFunctionOn",
            params: [
                "objectId": .string(resolvedObjectId),
                "functionDeclaration": .string(sensitivityFn),
                "returnByValue": .bool(true),
            ],
            timeoutSeconds: 5.0
        )
        guard let preSensitiveKind = inspectResp["result"]?["value"]?.stringValue else {
            return .failure(
                for: request,
                code: "sensitive_check_failed",
                message: "Unable to verify input element sensitivity before typing."
            )
        }
        if !preSensitiveKind.isEmpty {
            return .failure(
                for: request,
                code: "sensitive_input_requires_human",
                message: "Refusing to type into a sensitive field (\(preSensitiveKind)). Request human handoff instead."
            )
        }

        _ = try await sendCDP(
            tabID: tab.tabId,
            method: "DOM.focus",
            params: ["backendNodeId": .int(Int64(backendId))],
            timeoutSeconds: 8.0
        )

        if let activeSensitive = try await checkActiveElementSensitivity(tabID: tab.tabId) {
            return .failure(
                for: request,
                code: "sensitive_input_requires_human",
                message: "Refusing to type into focused sensitive field (\(activeSensitive)). Request human handoff instead."
            )
        }

        if clear {
            _ = try? await sendCDP(
                tabID: tab.tabId,
                method: "Runtime.callFunctionOn",
                params: [
                    "objectId": .string(resolvedObjectId),
                    "functionDeclaration": .string("function(){ if ('value' in this) { this.value = ''; this.dispatchEvent(new Event('input', {bubbles:true})); } }"),
                ],
                timeoutSeconds: 5.0
            )
        }

        if !text.isEmpty {
            _ = try await sendCDP(
                tabID: tab.tabId,
                method: "Input.insertText",
                params: ["text": .string(text)],
                timeoutSeconds: 8.0
            )
        }

        if submit {
            try await dispatchKeyPress(key: "Enter", tabID: tab.tabId)
        }

        return try await captureAndBuildSnapshotResult(
            request: request,
            tabID: tab.tabId,
            maxLines: BrowserAXSnapshotBuilder.defaultMaxLines,
            startLine: 1,
            interactiveOnly: false,
            fallbackURL: tab.url
        )
    }

    private func executePressKey(request: WSToolInvokePayload) async throws -> WSToolResultPayload {
        let tab = try await resolveManagedTab(requestedTabID: request.arguments?["tab_id"]?.stringValue)
        let key = (request.arguments?["key"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        guard !key.isEmpty else {
            return .failure(for: request, code: "invalid_arguments", message: "browser_press_key requires a non-empty 'key'.")
        }
        let isAllowedNavKey = Self.allowedSensitiveNavigationKeys.contains(key.lowercased())

        if let ref = request.arguments?["ref"]?.stringValue,
           !ref.isEmpty,
           let target = tab.refMap[ref]
        {
            if target.isProtected && !isAllowedNavKey {
                return .failure(
                    for: request,
                    code: "sensitive_input_requires_human",
                    message: "Refusing to send key '\(key)' into a protected field. Request human handoff instead."
                )
            }
            if let backendId = target.backendDOMNodeId {
                _ = try? await sendCDP(
                    tabID: tab.tabId,
                    method: "DOM.focus",
                    params: ["backendNodeId": .int(Int64(backendId))],
                    timeoutSeconds: 5.0
                )
            }
        }

        if let activeSensitive = try await checkActiveElementSensitivity(tabID: tab.tabId),
           !isAllowedNavKey
        {
            return .failure(
                for: request,
                code: "sensitive_input_requires_human",
                message: "Refusing to send key '\(key)' into focused sensitive field (\(activeSensitive)). Request human handoff instead."
            )
        }

        try await dispatchKeyPress(key: key, tabID: tab.tabId)

        return try await captureAndBuildSnapshotResult(
            request: request,
            tabID: tab.tabId,
            maxLines: BrowserAXSnapshotBuilder.defaultMaxLines,
            startLine: 1,
            interactiveOnly: false,
            fallbackURL: tab.url
        )
    }

    private func executeSelect(request: WSToolInvokePayload) async throws -> WSToolResultPayload {
        let tab = try await resolveManagedTab(requestedTabID: request.arguments?["tab_id"]?.stringValue)
        let ref = (request.arguments?["ref"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        let targetValue = request.arguments?["value"]?.stringValue ?? ""
        let targetLabel = request.arguments?["label"]?.stringValue ?? ""

        guard let target = tab.refMap[ref], let backendId = target.backendDOMNodeId else {
            return .failure(for: request, code: "ref_not_found", message: "Select element ref '\(ref)' not found.")
        }

        if target.isProtected {
            return .failure(
                for: request,
                code: "sensitive_input_requires_human",
                message: "Refusing to change a protected select field. Request human handoff instead."
            )
        }

        let resolved = try await sendCDP(
            tabID: tab.tabId,
            method: "DOM.resolveNode",
            params: ["backendNodeId": .int(Int64(backendId))],
            timeoutSeconds: 8.0
        )
        guard let objectId = resolved["object"]?["objectId"]?.stringValue else {
            return .failure(for: request, code: "resolve_failed", message: "Failed to resolve select element.")
        }

        let selectSensitivityFn = """
        function() {
            const ac = (this.getAttribute && (this.getAttribute('autocomplete') || '') || '').toLowerCase();
            const tokens = ac.split(/\\s+/).filter(Boolean);
            const sensitive = ['current-password', 'new-password', 'one-time-code', 'cc-number', 'cc-csc', 'cc-exp', 'cc-exp-month', 'cc-exp-year'];
            for (const tok of tokens) {
                if (sensitive.includes(tok)) return tok;
            }
            return '';
        }
        """
        let inspectSelect = try await sendCDP(
            tabID: tab.tabId,
            method: "Runtime.callFunctionOn",
            params: [
                "objectId": .string(objectId),
                "functionDeclaration": .string(selectSensitivityFn),
                "returnByValue": .bool(true),
            ],
            timeoutSeconds: 5.0
        )
        guard let sensitiveSelectKind = inspectSelect["result"]?["value"]?.stringValue else {
            return .failure(
                for: request,
                code: "sensitive_check_failed",
                message: "Unable to verify select element sensitivity before modifying."
            )
        }
        if !sensitiveSelectKind.isEmpty {
            return .failure(
                for: request,
                code: "sensitive_input_requires_human",
                message: "Refusing to change sensitive select field (\(sensitiveSelectKind)). Request human handoff instead."
            )
        }

        let fn = """
        function(val, lbl) {
            if (!this.options) return false;
            for (const opt of this.options) {
                if ((val && opt.value === val) || (lbl && opt.text.trim() === lbl)) {
                    this.value = opt.value;
                    this.dispatchEvent(new Event('input', {bubbles: true}));
                    this.dispatchEvent(new Event('change', {bubbles: true}));
                    return true;
                }
            }
            return false;
        }
        """
        _ = try await sendCDP(
            tabID: tab.tabId,
            method: "Runtime.callFunctionOn",
            params: [
                "objectId": .string(objectId),
                "functionDeclaration": .string(fn),
                "arguments": .array([
                    .object(["value": .string(targetValue)]),
                    .object(["value": .string(targetLabel)]),
                ]),
                "returnByValue": .bool(true),
            ],
            timeoutSeconds: 8.0
        )

        return try await captureAndBuildSnapshotResult(
            request: request,
            tabID: tab.tabId,
            maxLines: BrowserAXSnapshotBuilder.defaultMaxLines,
            startLine: 1,
            interactiveOnly: false,
            fallbackURL: tab.url
        )
    }

    private func executeWaitFor(request: WSToolInvokePayload) async throws -> WSToolResultPayload {
        let tab = try await resolveManagedTab(requestedTabID: request.arguments?["tab_id"]?.stringValue)
        let text = request.arguments?["text"]?.stringValue ?? ""
        let selector = request.arguments?["selector"]?.stringValue ?? ""
        let urlContains = request.arguments?["url_contains"]?.stringValue ?? ""
        let timeoutSec = max(1, min(30, Int(request.arguments?["timeout_seconds"]?.intValue ?? 10)))

        let deadline = Date().addingTimeInterval(TimeInterval(timeoutSec))
        while Date() < deadline {
            try Task.checkCancellation()
            let metadata = await readPageMetadata(tabID: tab.tabId)
            var matched = true
            if !urlContains.isEmpty && !metadata.url.contains(urlContains) {
                matched = false
            }
            if matched && !selector.isEmpty {
                let escaped = encodeJSONStringLiteral(selector)
                let eval = try? await sendCDP(
                    tabID: tab.tabId,
                    method: "Runtime.evaluate",
                    params: [
                        "expression": .string("Boolean(document.querySelector(\(escaped)))"),
                        "returnByValue": .bool(true),
                    ],
                    timeoutSeconds: 5.0
                )
                if eval?["result"]?["value"]?.boolValue != true {
                    matched = false
                }
            }
            if matched && !text.isEmpty {
                let escaped = encodeJSONStringLiteral(text)
                let eval = try? await sendCDP(
                    tabID: tab.tabId,
                    method: "Runtime.evaluate",
                    params: [
                        "expression": .string("Boolean(document.body && document.body.innerText.includes(\(escaped)))"),
                        "returnByValue": .bool(true),
                    ],
                    timeoutSeconds: 5.0
                )
                if eval?["result"]?["value"]?.boolValue != true {
                    matched = false
                }
            }
            if matched {
                return try await captureAndBuildSnapshotResult(
                    request: request,
                    tabID: tab.tabId,
                    maxLines: BrowserAXSnapshotBuilder.defaultMaxLines,
                    startLine: 1,
                    interactiveOnly: false,
                    fallbackURL: tab.url
                )
            }
            try await Task.sleep(nanoseconds: 250_000_000)
        }

        return .failure(
            for: request,
            code: "wait_timeout",
            message: "Timed out waiting \(timeoutSec)s for browser condition."
        )
    }

    private func executeBack(request: WSToolInvokePayload) async throws -> WSToolResultPayload {
        let tab = try await resolveManagedTab(requestedTabID: request.arguments?["tab_id"]?.stringValue)
        let history = try await sendCDP(
            tabID: tab.tabId,
            method: "Page.getNavigationHistory",
            timeoutSeconds: 8.0
        )
        let currentIndex = Int(history["currentIndex"]?.intValue ?? 0)
        if currentIndex > 0,
           case .array(let entries) = history["entries"],
           currentIndex - 1 < entries.count,
           let entryId = entries[currentIndex - 1]["id"]?.intValue
        {
            if let rawTargetURL = entries[currentIndex - 1]["url"]?.stringValue {
                let trimmedTarget = rawTargetURL.trimmingCharacters(in: .whitespacesAndNewlines)
                if !trimmedTarget.isEmpty && trimmedTarget != "about:blank" {
                    _ = try await BrowserSSRFGuard.validateURLStringAsync(
                        trimmedTarget,
                        resolveDNS: true,
                        dnsResolver: dnsResolver
                    )
                }
            }
            _ = try await sendCDP(
                tabID: tab.tabId,
                method: "Page.navigateToHistoryEntry",
                params: ["entryId": .int(Int64(entryId))],
                timeoutSeconds: 15.0
            )
            try? await Task.sleep(nanoseconds: 200_000_000)
        }

        return try await captureAndBuildSnapshotResult(
            request: request,
            tabID: tab.tabId,
            maxLines: BrowserAXSnapshotBuilder.defaultMaxLines,
            startLine: 1,
            interactiveOnly: false,
            fallbackURL: tab.url
        )
    }

    private func executeTabs(request: WSToolInvokePayload) async throws -> WSToolResultPayload {
        let action = (request.arguments?["action"]?.stringValue ?? "list").lowercased()
        switch action {
        case "list":
            let resp = try await transport.sendRPC(method: "tabs.list", params: [:], timeoutSeconds: 8.0)
            let listedTabs = resp["tabs"] ?? .array([])
            let active = resp["active_tab_id"]?.stringValue ?? activeTabID ?? ""
            if !active.isEmpty {
                activeTabID = active
            }
            let payload: [String: JSONValue] = [
                "ok": .bool(true),
                "active_tab_id": .string(active),
                "tabs": listedTabs,
                "session_epoch": .int(Int64(sessionEpoch)),
            ]
            return WSToolResultPayload(
                callID: request.callID,
                approvalID: request.approvalID,
                toolName: request.toolName,
                ok: true,
                content: encodeJSONString(payload)
            )

        case "new":
            let rawURL = request.arguments?["url"]?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            let targetURL: String
            if !rawURL.isEmpty {
                let safe = try await BrowserSSRFGuard.validateURLStringAsync(rawURL, resolveDNS: true, dnsResolver: dnsResolver)
                targetURL = safe.absoluteString
            } else {
                targetURL = "about:blank"
            }
            // Extension strictly enforces blank-first -> Fairy Tab Group -> debugger attach -> Fetch.enable -> navigate.
            let created = try await transport.sendRPC(
                method: "tabs.create",
                params: [
                    "url": .string(targetURL),
                    "active": .bool(true),
                ],
                timeoutSeconds: 25.0
            )
            guard let tabID = created["tab_id"]?.stringValue, !tabID.isEmpty else {
                return .failure(for: request, code: "tab_create_failed", message: "Failed to create new Fairy browser tab.")
            }
            tabs[tabID] = ManagedTabState(
                tabId: tabID,
                url: created["url"]?.stringValue ?? targetURL,
                title: created["title"]?.stringValue ?? "",
                refMap: [:]
            )
            activeTabID = tabID
            if targetURL != "about:blank" {
                try? await Task.sleep(nanoseconds: 250_000_000)
                _ = try await verifyCurrentTabURLOrBlank(tabID: tabID)
            }
            return try await captureAndBuildSnapshotResult(
                request: request,
                tabID: tabID,
                maxLines: BrowserAXSnapshotBuilder.defaultMaxLines,
                startLine: 1,
                interactiveOnly: false,
                fallbackURL: targetURL
            )

        case "switch":
            let targetID = (request.arguments?["tab_id"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
            guard !targetID.isEmpty else {
                return .failure(for: request, code: "invalid_arguments", message: "browser_tabs switch requires 'tab_id'.")
            }
            let activated: JSONValue
            do {
                activated = try await transport.sendRPC(
                    method: "tabs.activate",
                    params: ["tab_id": .string(targetID)],
                    timeoutSeconds: 8.0
                )
            } catch let MV3RelayError.rpcError(code, message) {
                if code == "TAB_NOT_MANAGED" || code == "TAB_NOT_FOUND" {
                    handleTabClosed(tabID: targetID)
                }
                throw MV3RelayError.rpcError(code: code, message: message)
            }
            let url = activated["url"]?.stringValue ?? tabs[targetID]?.url ?? ""
            let title = activated["title"]?.stringValue ?? tabs[targetID]?.title ?? ""
            if var existing = tabs[targetID] {
                existing.url = url
                existing.title = title
                tabs[targetID] = existing
            } else {
                tabs[targetID] = ManagedTabState(tabId: targetID, url: url, title: title, refMap: [:])
            }
            activeTabID = targetID
            return try await captureAndBuildSnapshotResult(
                request: request,
                tabID: targetID,
                maxLines: BrowserAXSnapshotBuilder.defaultMaxLines,
                startLine: 1,
                interactiveOnly: false,
                fallbackURL: url
            )

        case "close":
            let targetID = (request.arguments?["tab_id"]?.stringValue ?? activeTabID ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
            guard !targetID.isEmpty else {
                return .failure(for: request, code: "invalid_arguments", message: "browser_tabs close requires 'tab_id'.")
            }
            let closed: JSONValue
            do {
                closed = try await transport.sendRPC(
                    method: "tabs.close",
                    params: ["tab_id": .string(targetID)],
                    timeoutSeconds: 8.0
                )
            } catch let MV3RelayError.rpcError(code, message) {
                if code == "TAB_NOT_MANAGED" || code == "TAB_NOT_FOUND" {
                    handleTabClosed(tabID: targetID)
                }
                throw MV3RelayError.rpcError(code: code, message: message)
            }
            tabs.removeValue(forKey: targetID)
            let nextActive = closed["active_tab_id"]?.stringValue ?? tabs.keys.first ?? ""
            activeTabID = nextActive.isEmpty ? nil : nextActive
            let payload: [String: JSONValue] = [
                "ok": .bool(true),
                "closed_tab_id": .string(targetID),
                "active_tab_id": .string(nextActive),
                "session_epoch": .int(Int64(sessionEpoch)),
            ]
            return WSToolResultPayload(
                callID: request.callID,
                approvalID: request.approvalID,
                toolName: request.toolName,
                ok: true,
                content: encodeJSONString(payload)
            )

        default:
            return .failure(for: request, code: "invalid_arguments", message: "Unsupported browser_tabs action '\(action)'.")
        }
    }

    private func executeUploadFile(
        request: WSToolInvokePayload,
        policy: LocalToolsRuntimePolicy
    ) async -> WSToolResultPayload {
        let ref = (request.arguments?["ref"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        guard !ref.isEmpty else {
            return .failure(for: request, code: "invalid_arguments", message: "browser_upload_file requires 'ref'.")
        }

        var rawFiles: [String] = []
        if case .array(let arr) = request.arguments?["files"] {
            rawFiles = arr.compactMap { $0.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines) }.filter { !$0.isEmpty }
        }
        guard !rawFiles.isEmpty, rawFiles.count <= 10 else {
            return .failure(for: request, code: "invalid_arguments", message: "browser_upload_file requires between 1 and 10 local files.")
        }

        // Secondary desktop defense-in-depth BEFORE touching the extension.
        let authorizedDirs = policy.resolvedAuthorizedDirs
        var validatedRealPaths: [String] = []
        var displayNames: [String] = []

        for rawFile in rawFiles {
            do {
                let resolved = try FileSecurity.resolveAndValidateFS(
                    dirs: authorizedDirs,
                    rawPath: rawFile,
                    options: ResolveOptions(allowNonExistent: false, requireDir: false)
                )
                var st = stat()
                guard Darwin.lstat(resolved.realPath, &st) == 0,
                      (st.st_mode & S_IFMT) == S_IFREG
                else {
                    return .failure(
                        for: request,
                        code: "invalid_path",
                        message: "Upload target must be an existing regular file inside an authorized folder."
                    )
                }
                validatedRealPaths.append(resolved.realPath)
                displayNames.append(resolved.displayPath)
            } catch let secErr as FileSecurityError {
                return .failure(for: request, code: secErr.protocolErrorCode, message: secErr.userMessage)
            } catch {
                return .failure(for: request, code: "path_denied", message: error.localizedDescription)
            }
        }

        guard let rawApprovedOrigin = request.arguments?["site_origin"]?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines),
              !rawApprovedOrigin.isEmpty
        else {
            return .failure(
                for: request,
                code: "origin_mismatch",
                message: "browser_upload_file requires a non-empty approved site_origin."
            )
        }
        let approvedOrigin = URL(string: rawApprovedOrigin).map(BrowserSSRFGuard.originString(for:))
            ?? rawApprovedOrigin.lowercased()
        guard !approvedOrigin.isEmpty else {
            return .failure(
                for: request,
                code: "origin_mismatch",
                message: "Invalid approved site_origin '\(rawApprovedOrigin)'."
            )
        }

        guard await transport.isClientConnected else {
            return .failure(
                for: request,
                code: "extension_not_connected",
                message: "Daily browser extension is not connected. Open Fairy Settings -> Permissions -> Browser control to pair your browser extension."
            )
        }

        do {
            let tab = try await resolveManagedTab(requestedTabID: request.arguments?["tab_id"]?.stringValue)
            // P2-9: Fail closed if authoritative Page.getFrameTree URL is unavailable.
            let authURL = await readAuthoritativeTabURL(tabID: tab.tabId)
            guard !authURL.isEmpty else {
                return .failure(
                    for: request,
                    code: "origin_mismatch",
                    message: "Unable to verify authoritative page origin from browser frame tree before uploading."
                )
            }
            _ = try await verifyCurrentTabURLOrBlank(tabID: tab.tabId)
            if authURL != "about:blank" {
                _ = try await BrowserSSRFGuard.validateURLStringAsync(authURL, resolveDNS: true, dnsResolver: dnsResolver)
            }
            let liveOrigin = URL(string: authURL).map(BrowserSSRFGuard.originString(for:)) ?? ""
            guard !liveOrigin.isEmpty,
                  liveOrigin.lowercased() == approvedOrigin.lowercased()
            else {
                return .failure(
                    for: request,
                    code: "origin_mismatch",
                    message: "Active page origin '\(liveOrigin)' does not match approved upload origin '\(approvedOrigin)'."
                )
            }

            guard let target = tab.refMap[ref], let backendId = target.backendDOMNodeId else {
                return .failure(
                    for: request,
                    code: "ref_not_found",
                    message: "File input ref '\(ref)' not found in latest snapshot."
                )
            }

            _ = try await sendCDP(
                tabID: tab.tabId,
                method: "DOM.setFileInputFiles",
                params: [
                    "backendNodeId": .int(Int64(backendId)),
                    "files": .array(validatedRealPaths.map { .string($0) }),
                ],
                timeoutSeconds: 15.0
            )

            let payload: [String: JSONValue] = [
                "ok": .bool(true),
                "origin": .string(liveOrigin),
                "url": .string(authURL),
                "tab_id": .string(tab.tabId),
                "session_epoch": .int(Int64(sessionEpoch)),
                "uploaded_files": .int(Int64(validatedRealPaths.count)),
                "files": .array(displayNames.map { .string($0) }),
            ]
            return WSToolResultPayload(
                callID: request.callID,
                approvalID: request.approvalID,
                toolName: request.toolName,
                ok: true,
                content: encodeJSONString(payload)
            )
        } catch let ssrf as BrowserSSRFError {
            return .failure(for: request, code: ssrf.errorCode, message: ssrf.localizedDescription)
        } catch {
            return .failure(for: request, code: "browser_upload_failed", message: error.localizedDescription)
        }
    }

    // MARK: - Snapshot & Sensitivity Helpers

    private func captureAndBuildSnapshotResult(
        request: WSToolInvokePayload,
        tabID: String,
        maxLines: Int,
        startLine: Int,
        interactiveOnly: Bool,
        fallbackURL: String
    ) async throws -> WSToolResultPayload {
        let axRaw = try await sendCDP(
            tabID: tabID,
            method: "Accessibility.getFullAXTree",
            timeoutSeconds: 15.0
        )
        let parsedNodes = BrowserAXSnapshotBuilder.parseCDPAXTree(axRaw)
        let snapshot = BrowserAXSnapshotBuilder.build(
            nodes: parsedNodes,
            maxLines: maxLines,
            startLine: startLine,
            interactiveOnly: interactiveOnly
        )
        let meta = try await verifyCurrentTabURLOrBlank(tabID: tabID)
        let effectiveURL = meta.url.isEmpty ? fallbackURL : meta.url
        let origin = URL(string: effectiveURL).map(BrowserSSRFGuard.originString(for:)) ?? ""

        if var existingTab = tabs[tabID] {
            existingTab.url = effectiveURL
            existingTab.title = meta.title
            existingTab.refMap = snapshot.refMap
            tabs[tabID] = existingTab
        } else {
            tabs[tabID] = ManagedTabState(
                tabId: tabID,
                url: effectiveURL,
                title: meta.title,
                refMap: snapshot.refMap
            )
        }

        let contentDict: [String: JSONValue] = [
            "ok": .bool(true),
            "origin": .string(origin),
            "url": .string(effectiveURL),
            "title": .string(meta.title),
            "document_version": .string(snapshot.documentVersion),
            "viewport": .object([
                "width": .int(Int64(meta.viewportWidth)),
                "height": .int(Int64(meta.viewportHeight)),
                "scroll_y": .int(Int64(meta.scrollY)),
            ]),
            "tree": .string(snapshot.tree),
            "total_lines": .int(Int64(snapshot.totalLines)),
            "returned_lines": .int(Int64(snapshot.returnedLines)),
            "start_line": .int(Int64(snapshot.startLine)),
            "truncated": .bool(snapshot.truncated),
            "tab_id": .string(tabID),
            "session_epoch": .int(Int64(sessionEpoch)),
        ]

        return WSToolResultPayload(
            callID: request.callID,
            approvalID: request.approvalID,
            toolName: request.toolName,
            ok: true,
            content: encodeJSONString(contentDict)
        )
    }

    private func readAuthoritativeTabURL(tabID: String) async -> String {
        if let tree = try? await sendCDP(
            tabID: tabID,
            method: "Page.getFrameTree",
            timeoutSeconds: 5.0
        ),
           let frameURL = tree["frameTree"]?["frame"]?["url"]?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines),
           !frameURL.isEmpty
        {
            return frameURL
        }
        return ""
    }

    private func verifyCurrentTabURLOrBlank(
        tabID: String
    ) async throws -> (url: String, title: String, viewportWidth: Int, viewportHeight: Int, scrollY: Int) {
        let meta = await readPageMetadata(tabID: tabID)
        let trimmedURL = meta.url.trimmingCharacters(in: .whitespacesAndNewlines)
        if !trimmedURL.isEmpty && trimmedURL != "about:blank" {
            do {
                _ = try await BrowserSSRFGuard.validateURLStringAsync(
                    trimmedURL,
                    resolveDNS: true,
                    dnsResolver: dnsResolver
                )
            } catch {
                _ = try? await sendCDP(
                    tabID: tabID,
                    method: "Page.navigate",
                    params: ["url": .string("about:blank")],
                    timeoutSeconds: 5.0
                )
                throw error
            }
        }
        return meta
    }

    private func readPageMetadata(
        tabID: String
    ) async -> (url: String, title: String, viewportWidth: Int, viewportHeight: Int, scrollY: Int) {
        let js = """
        JSON.stringify({
            url: String(window.location.href || ''),
            title: String(document.title || ''),
            w: Number(window.innerWidth || 0),
            h: Number(window.innerHeight || 0),
            sy: Number(Math.round(window.scrollY || 0))
        })
        """
        guard let eval = try? await sendCDP(
            tabID: tabID,
            method: "Runtime.evaluate",
            params: [
                "expression": .string(js),
                "returnByValue": .bool(true),
            ],
            timeoutSeconds: 5.0
        ),
              let jsonStr = eval["result"]?["value"]?.stringValue,
              let parsed = try? FairyJSON.decoder.decode(JSONValue.self, from: Data(jsonStr.utf8))
        else {
            return ("", "", 1280, 860, 0)
        }
        return (
            parsed["url"]?.stringValue ?? "",
            parsed["title"]?.stringValue ?? "",
            Int(parsed["w"]?.intValue ?? 1280),
            Int(parsed["h"]?.intValue ?? 860),
            Int(parsed["sy"]?.intValue ?? 0)
        )
    }

    private func checkActiveElementSensitivity(tabID: String) async throws -> String? {
        let expr = """
        (function() {
            const el = document.activeElement;
            if (!el) return '';
            const t = (el.type || '').toLowerCase();
            if (t === 'password') return 'password';
            const ac = (el.getAttribute && (el.getAttribute('autocomplete') || '') || '').toLowerCase();
            const tokens = ac.split(/\\s+/).filter(Boolean);
            const sensitive = ['current-password', 'new-password', 'one-time-code', 'cc-number', 'cc-csc', 'cc-exp', 'cc-exp-month', 'cc-exp-year'];
            for (const tok of tokens) {
                if (sensitive.includes(tok)) return tok;
            }
            return '';
        })()
        """
        let eval = try await sendCDP(
            tabID: tabID,
            method: "Runtime.evaluate",
            params: [
                "expression": .string(expr),
                "returnByValue": .bool(true),
            ],
            timeoutSeconds: 5.0
        )
        guard let result = eval["result"]?["value"]?.stringValue else {
            throw MV3RelayError.invalidResponse("Failed to inspect document.activeElement sensitivity.")
        }
        return result.isEmpty ? nil : result
    }

    private func dispatchKeyPress(key: String, tabID: String) async throws {
        let (code, vk) = Self.keyMetadata(for: key)
        var downParams: [String: JSONValue] = [
            "type": .string("keyDown"),
            "key": .string(key),
            "code": .string(code),
            "windowsVirtualKeyCode": .int(Int64(vk)),
        ]
        if key == "Enter" {
            downParams["text"] = .string("\r")
        }
        _ = try await sendCDP(tabID: tabID, method: "Input.dispatchKeyEvent", params: downParams, timeoutSeconds: 8.0)
        _ = try await sendCDP(
            tabID: tabID,
            method: "Input.dispatchKeyEvent",
            params: [
                "type": .string("keyUp"),
                "key": .string(key),
                "code": .string(code),
                "windowsVirtualKeyCode": .int(Int64(vk)),
            ],
            timeoutSeconds: 8.0
        )
    }

    private static func keyMetadata(for key: String) -> (code: String, virtualKey: Int) {
        switch key {
        case "Enter": return ("Enter", 13)
        case "Tab": return ("Tab", 9)
        case "Escape": return ("Escape", 27)
        case "Backspace": return ("Backspace", 8)
        case "ArrowUp": return ("ArrowUp", 38)
        case "ArrowDown": return ("ArrowDown", 40)
        case "ArrowLeft": return ("ArrowLeft", 37)
        case "ArrowRight": return ("ArrowRight", 39)
        case " ": return ("Space", 32)
        default: return (key, 0)
        }
    }

    private func extractQuadCenter(from boxModelResponse: JSONValue) -> (x: Double, y: Double) {
        if case .array(let quad) = boxModelResponse["model"]?["content"], quad.count >= 8 {
            let toDouble: (JSONValue) -> Double? = { value in
                switch value {
                case .double(let d): return d
                case .int(let i): return Double(i)
                default: return nil
                }
            }
            let xs = [quad[0], quad[2], quad[4], quad[6]].compactMap(toDouble)
            let ys = [quad[1], quad[3], quad[5], quad[7]].compactMap(toDouble)
            if !xs.isEmpty && !ys.isEmpty {
                return (xs.reduce(0, +) / Double(xs.count), ys.reduce(0, +) / Double(ys.count))
            }
        }
        return (10.0, 10.0)
    }

    private func encodeJSONString(_ dict: [String: JSONValue]) -> String {
        guard let data = try? FairyJSON.encoder.encode(JSONValue.object(dict)),
              let str = String(data: data, encoding: .utf8)
        else {
            return "{}"
        }
        return str
    }

    private func encodeJSONStringLiteral(_ value: String) -> String {
        guard let data = try? FairyJSON.encoder.encode(value),
              let str = String(data: data, encoding: .utf8)
        else {
            return "\"\""
        }
        return str
    }
}
