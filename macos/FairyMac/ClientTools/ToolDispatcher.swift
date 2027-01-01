import FairyCore
import Foundation

// MARK: - ToolDispatcher (Authoritative 12-Tool Router & Lifecycle Coordinator)

/// Central dispatcher routing all 12 local client tools over `/v1/client-tools/ws`:
/// 1. `screen_capture`
/// 2. `clipboard_read`
/// 3. `clipboard_write`
/// 4. `open_resource`
/// 5. `file_glob`
/// 6. `file_grep`
/// 7. `file_read`
/// 8. `file_write`
/// 9. `file_edit`
/// 10. `shell_exec`
/// 11. `shell_output`
/// 12. `shell_kill`
///
/// Tracks `activeCalls` for immediate `tool_cancel` teardown and isolates foreground cancellation
/// (on transient WS disconnects) from background `shell_exec` sessions (10-minute TTL).
public actor ToolDispatcher: ClientToolsToolExecutor {
    public static let supportedToolNames: [String] = [
        "screen_capture",
        "clipboard_read",
        "clipboard_write",
        "open_resource",
        "file_glob",
        "file_grep",
        "file_read",
        "file_write",
        "file_edit",
        "shell_exec",
        "shell_output",
        "shell_kill",
        "browser_navigate",
        "browser_snapshot",
        "browser_screenshot",
        "browser_scroll",
        "browser_click",
        "browser_type",
        "browser_press_key",
        "browser_select",
        "browser_wait_for",
        "browser_back",
        "browser_tabs",
        "browser_upload_file",
    ]

    public static let defaultToolTimeoutMs = 30_000
    public static let preCancelTombstoneTTL: TimeInterval = 60.0

    private struct ActiveCallEntry {
        let token: UUID
        let toolName: String
        let approvalID: String?
        let task: Task<WSToolResultPayload, Never>
    }

    private let policyProvider: @Sendable () -> LocalToolsRuntimePolicy
    private let screenClipboardTools: ScreenClipboardTools
    private let openResourceTool: OpenResourceTool
    private let fileTools: FileTools
    private let shellConfig: ShellToolManagerConfig
    private let onBrowserToolActivityChanged: (@Sendable (Bool) -> Void)?
    public let shellManager: ShellToolManager
    public let browserBackend: (any BrowserDriverBackend)?
    public let readOnlyBrowserFallback: (any BrowserDriverBackend)?
    public let extensionBrowserBackend: (any BrowserDriverBackend)?

    private var activeCalls: [String: ActiveCallEntry] = [:]
    private var activeBrowserCallCount: Int = 0
    private var preCanceledCallIDs: [String: Date] = [:]
    private var preCanceledApprovalIDs: [String: Date] = [:]

    public init(
        policyProvider: @escaping @Sendable () -> LocalToolsRuntimePolicy,
        screenCapturer: any ClientToolsScreenCapturer = NativeClientToolsScreenCapturer(),
        clipboard: any ClientToolsClipboardProvider = NativePasteboardClipboardProvider(),
        workspaceOpener: any ClientToolsWorkspaceOpener = NativeWorkspaceResourceOpener(),
        shellConfig: ShellToolManagerConfig = ShellToolManagerConfig(),
        browserBackend: (any BrowserDriverBackend)? = nil,
        readOnlyBrowserFallback: (any BrowserDriverBackend)? = nil,
        extensionBrowserBackend: (any BrowserDriverBackend)? = nil,
        onBrowserToolActivityChanged: (@Sendable (Bool) -> Void)? = nil
    ) {
        self.policyProvider = policyProvider
        self.screenClipboardTools = ScreenClipboardTools(
            screenCapturer: screenCapturer,
            clipboard: clipboard
        )
        self.openResourceTool = OpenResourceTool(opener: workspaceOpener)
        self.fileTools = FileTools()
        self.shellConfig = shellConfig
        self.onBrowserToolActivityChanged = onBrowserToolActivityChanged
        self.shellManager = ShellToolManager(config: shellConfig)
        self.browserBackend = browserBackend
        self.readOnlyBrowserFallback = readOnlyBrowserFallback
        self.extensionBrowserBackend = extensionBrowserBackend
    }

    public func activeCallCount() -> Int {
        activeCalls.count
    }

    public func execute(
        _ request: WSToolInvokePayload,
        onProgress: @escaping @Sendable (WSToolProgressPayload) -> Void
    ) async -> WSToolResultPayload {
        if Task.isCancelled {
            return .failure(for: request, code: "canceled", message: "Local tool invocation was canceled.")
        }

        let callID = request.callID.trimmingCharacters(in: .whitespacesAndNewlines)
        let approvalID = request.approvalID?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if isPreCanceled(callID: callID, approvalID: approvalID) {
            return .failure(for: request, code: "canceled", message: "Local tool invocation was canceled before start.")
        }

        let policy = policyProvider().normalizedWithoutEscalation()
        let screenClipboard = self.screenClipboardTools
        let openResource = self.openResourceTool
        let files = self.fileTools
        let shells = self.shellManager
        let activeBrowser = self.activeBrowserBackend(for: policy)
        let effectiveTimeoutMs = Self.resolveOuterTimeoutMs(for: request, shellConfig: self.shellConfig)
        let executionToken = UUID()

        let task = Task<WSToolResultPayload, Never> {
            let startedAt = Date()
            var result = await Self.routeWithTimeout(
                request: request,
                timeoutMs: effectiveTimeoutMs,
                policy: policy,
                screenClipboard: screenClipboard,
                openResource: openResource,
                files: files,
                shells: shells,
                browser: activeBrowser,
                onProgress: onProgress
            )
            if result.durationMs == nil {
                result.durationMs = max(0, Int64((Date().timeIntervalSince(startedAt) * 1000.0).rounded()))
            }
            if result.callID.isEmpty {
                result.callID = request.callID
            }
            if result.approvalID == nil {
                result.approvalID = request.approvalID
            }
            if result.toolName == nil {
                result.toolName = request.toolName
            }
            return result
        }

        let trimmedTool = request.toolName.trimmingCharacters(in: .whitespacesAndNewlines)
        let isBrowserTool = trimmedTool.hasPrefix("browser_")
        if isBrowserTool {
            activeBrowserCallCount += 1
            if activeBrowserCallCount == 1 {
                onBrowserToolActivityChanged?(true)
            }
        }

        if !callID.isEmpty {
            activeCalls[callID] = ActiveCallEntry(
                token: executionToken,
                toolName: trimmedTool,
                approvalID: request.approvalID,
                task: task
            )
        }

        let result = await withTaskCancellationHandler {
            await task.value
        } onCancel: {
            task.cancel()
        }

        if !callID.isEmpty, activeCalls[callID]?.token == executionToken {
            activeCalls.removeValue(forKey: callID)
        }
        if isBrowserTool && activeBrowserCallCount > 0 {
            activeBrowserCallCount -= 1
            if activeBrowserCallCount == 0 {
                onBrowserToolActivityChanged?(false)
            }
        }
        return result
    }

    public func cancelCall(callID: String, approvalID: String?) async {
        let trimmedCall = callID.trimmingCharacters(in: .whitespacesAndNewlines)
        let trimmedApproval = approvalID?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        recordPreCancelTombstone(callID: trimmedCall, approvalID: trimmedApproval)

        if !trimmedCall.isEmpty, let entry = activeCalls[trimmedCall] {
            entry.task.cancel()
        }
        if !trimmedApproval.isEmpty {
            for (_, entry) in activeCalls where entry.approvalID == trimmedApproval {
                entry.task.cancel()
            }
        }
        _ = await shellManager.killMatching(callID: trimmedCall, approvalID: trimmedApproval)
    }

    /// Cancels all active foreground tool calls (e.g., on transient WS disconnect) while preserving
    /// running/completed background shell sessions so `shell_output` / `shell_kill` survive reconnect.
    public func cancelForegroundCalls() async {
        let entries = Array(activeCalls.values)
        for entry in entries {
            entry.task.cancel()
        }
        await shellManager.cancelForegroundSessions()
    }

    /// Shuts down all active shell sessions (both foreground and background) without disconnecting
    /// the WebSocket daemon. Invoked on runtime permission revocation (`allowShellExec` / `authorizedDirs`).
    public func shutdownShellSessions() async {
        await shellManager.shutdownAll()
    }

    /// Cancels all in-flight `browser_*` tool calls immediately (e.g. when human clicks "Take Over").
    public func cancelBrowserCalls() async {
        for (_, entry) in activeCalls where entry.toolName.hasPrefix("browser_") {
            entry.task.cancel()
        }
    }

    /// Shuts down active browser calls and terminates running browser engines without tearing down the daemon.
    public func shutdownBrowserSession() async {
        await cancelBrowserCalls()
        await browserBackend?.shutdown()
        await readOnlyBrowserFallback?.shutdown()
        await extensionBrowserBackend?.shutdown()
    }

    /// Brings the active controlled browser window/tab to the foreground.
    public func activateBrowserWindow() async {
        let policy = policyProvider().normalizedWithoutEscalation()
        await activeBrowserBackend(for: policy)?.activateBrowserWindow()
    }

    /// Shuts down all active tool invocations AND kills every foreground and background shell session
    /// as well as any spawned browser engine process group.
    public func shutdown() async {
        let entries = Array(activeCalls.values)
        activeCalls.removeAll()
        if activeBrowserCallCount > 0 {
            activeBrowserCallCount = 0
            onBrowserToolActivityChanged?(false)
        }
        preCanceledCallIDs.removeAll()
        preCanceledApprovalIDs.removeAll()
        for entry in entries {
            entry.task.cancel()
        }
        await shellManager.shutdownAll()
        await browserBackend?.shutdown()
        await readOnlyBrowserFallback?.shutdown()
        await extensionBrowserBackend?.shutdown()
    }

    public func handleBrowserQRRequest(_ request: WSBrowserQRRequestPayload) async -> WSBrowserQRResponsePayload {
        let policy = policyProvider().normalizedWithoutEscalation()
        if policy.isWaitingForBrowserExtension {
            return WSBrowserQRResponsePayload(
                requestID: request.requestID,
                handoffID: request.handoffID,
                ok: false,
                errorCode: "extension_not_connected",
                errorMessage: "Daily browser extension is not connected."
            )
        }
        guard policy.allowBrowserAutomation else {
            return WSBrowserQRResponsePayload(
                requestID: request.requestID,
                handoffID: request.handoffID,
                ok: false,
                errorCode: "browser_unavailable",
                errorMessage: "Browser automation is currently disabled or unavailable."
            )
        }
        guard let backend = activeBrowserBackend(for: policy) else {
            if policy.browserMode == BrowserModeID.userExtension {
                return WSBrowserQRResponsePayload(
                    requestID: request.requestID,
                    handoffID: request.handoffID,
                    ok: false,
                    errorCode: "extension_not_connected",
                    errorMessage: "Daily browser extension is not connected."
                )
            }
            return WSBrowserQRResponsePayload(
                requestID: request.requestID,
                handoffID: request.handoffID,
                ok: false,
                errorCode: "browser_unavailable",
                errorMessage: "Browser automation is currently disabled or unavailable."
            )
        }
        var resp = await backend.captureEphemeralLoginQR(tabID: request.tabID)
        resp.requestID = request.requestID
        resp.handoffID = request.handoffID
        return resp
    }

    public func bumpBrowserSessionEpoch() async -> (url: String, tabID: String, sessionEpoch: Int)? {
        let policy = policyProvider().normalizedWithoutEscalation()
        guard let backend = activeBrowserBackend(for: policy) else { return nil }
        let newEpoch = await backend.bumpSessionEpoch()
        let state = await backend.currentSessionState()
        return (state.url, state.tabID, newEpoch)
    }

    public func currentBrowserSessionState() async -> (url: String, tabID: String, sessionEpoch: Int)? {
        let policy = policyProvider().normalizedWithoutEscalation()
        guard let backend = activeBrowserBackend(for: policy) else { return nil }
        return await backend.currentSessionState()
    }

    /// Synchronously terminates all tracked shell and browser process groups for `applicationWillTerminate`
    /// without waiting for an actor hop.
    public nonisolated func terminateAllProcessGroupsSynchronously(gracePeriod: TimeInterval = 0.2) {
        shellManager.terminateAllProcessGroupsSynchronously(gracePeriod: gracePeriod)
        browserBackend?.terminateProcessGroupSynchronously(gracePeriod: gracePeriod)
        readOnlyBrowserFallback?.terminateProcessGroupSynchronously(gracePeriod: gracePeriod)
        extensionBrowserBackend?.terminateProcessGroupSynchronously(gracePeriod: gracePeriod)
    }

    private func activeBrowserBackend(for policy: LocalToolsRuntimePolicy) -> (any BrowserDriverBackend)? {
        if policy.browserMode == BrowserModeID.userExtension {
            // Never silently fall back to isolated browser when the user chose daily browser extension mode.
            return extensionBrowserBackend
        }
        if policy.browserMode == BrowserModeID.systemChromium || policy.browserMode == BrowserModeID.managedCfT {
            return browserBackend ?? readOnlyBrowserFallback
        }
        return readOnlyBrowserFallback ?? browserBackend
    }

    private func recordPreCancelTombstone(callID: String, approvalID: String) {
        let now = Date()
        prunePreCancelTombstones(now: now)
        if !callID.isEmpty {
            preCanceledCallIDs[callID] = now
        }
        if !approvalID.isEmpty {
            preCanceledApprovalIDs[approvalID] = now
        }
    }

    private func isPreCanceled(callID: String, approvalID: String) -> Bool {
        let now = Date()
        prunePreCancelTombstones(now: now)
        if !callID.isEmpty && preCanceledCallIDs[callID] != nil {
            return true
        }
        if !approvalID.isEmpty && preCanceledApprovalIDs[approvalID] != nil {
            return true
        }
        return false
    }

    private func prunePreCancelTombstones(now: Date) {
        let cutoff = now.addingTimeInterval(-Self.preCancelTombstoneTTL)
        preCanceledCallIDs = preCanceledCallIDs.filter { $0.value >= cutoff }
        preCanceledApprovalIDs = preCanceledApprovalIDs.filter { $0.value >= cutoff }
    }

    private static func resolveOuterTimeoutMs(
        for request: WSToolInvokePayload,
        shellConfig: ShellToolManagerConfig
    ) -> Int {
        let tool = request.toolName.trimmingCharacters(in: .whitespacesAndNewlines)
        if tool == "shell_exec" {
            let effectiveSec: Int
            if let rawSec = request.arguments?["timeout_seconds"]?.intValue, rawSec > 0 {
                effectiveSec = min(shellConfig.maxTimeoutSeconds, Int(rawSec))
            } else if let reqMs = request.timeoutMs, reqMs > 0 {
                effectiveSec = min(shellConfig.maxTimeoutSeconds, max(1, (reqMs + 999) / 1000))
            } else {
                effectiveSec = shellConfig.defaultTimeoutSeconds
            }
            return (effectiveSec * 1000) + 5_000
        }
        if let reqMs = request.timeoutMs, reqMs > 0 {
            return min(600_000, max(50, reqMs))
        }
        return defaultToolTimeoutMs
    }

    private static func routeWithTimeout(
        request: WSToolInvokePayload,
        timeoutMs: Int,
        policy: LocalToolsRuntimePolicy,
        screenClipboard: ScreenClipboardTools,
        openResource: OpenResourceTool,
        files: FileTools,
        shells: ShellToolManager,
        browser: (any BrowserDriverBackend)?,
        onProgress: @escaping @Sendable (WSToolProgressPayload) -> Void
    ) async -> WSToolResultPayload {
        let timeoutNs = UInt64(max(50, timeoutMs)) * 1_000_000

        return await withTaskGroup(of: WSToolResultPayload?.self) { group in
            group.addTask {
                await Self.route(
                    request: request,
                    policy: policy,
                    screenClipboard: screenClipboard,
                    openResource: openResource,
                    files: files,
                    shells: shells,
                    browser: browser,
                    onProgress: onProgress
                )
            }
            group.addTask {
                do {
                    try await Task.sleep(nanoseconds: timeoutNs)
                    return .failure(
                        for: request,
                        code: "timeout",
                        message: "Local tool \(request.toolName) exceeded timeout of \(timeoutMs)ms."
                    )
                } catch {
                    return nil
                }
            }

            while let next = await group.next() {
                if let resolved = next {
                    group.cancelAll()
                    return resolved
                }
            }
            group.cancelAll()
            return .failure(for: request, code: "canceled", message: "Local tool invocation was canceled.")
        }
    }

    // MARK: - Routing

    private static func route(
        request: WSToolInvokePayload,
        policy: LocalToolsRuntimePolicy,
        screenClipboard: ScreenClipboardTools,
        openResource: OpenResourceTool,
        files: FileTools,
        shells: ShellToolManager,
        browser: (any BrowserDriverBackend)?,
        onProgress: @escaping @Sendable (WSToolProgressPayload) -> Void
    ) async -> WSToolResultPayload {
        if Task.isCancelled {
            return .failure(for: request, code: "canceled", message: "Local tool invocation was canceled.")
        }

        switch request.toolName.trimmingCharacters(in: .whitespacesAndNewlines) {
        case "screen_capture":
            return await screenClipboard.executeScreenCapture(policy: policy, request: request)
        case "clipboard_read":
            return await screenClipboard.executeClipboardRead(policy: policy, request: request)
        case "clipboard_write":
            return await screenClipboard.executeClipboardWrite(policy: policy, request: request)
        case "open_resource":
            return await openResource.execute(policy: policy, request: request)
        case "file_glob":
            return await files.executeFileGlob(policy: policy, request: request)
        case "file_grep":
            return await files.executeFileGrep(policy: policy, request: request)
        case "file_read":
            return await files.executeFileRead(policy: policy, request: request)
        case "file_write":
            return await files.executeFileWrite(policy: policy, request: request)
        case "file_edit":
            return await files.executeFileEdit(policy: policy, request: request)
        case "shell_exec":
            return await shells.executeShellExec(policy: policy, request: request, onProgress: onProgress)
        case "shell_output":
            return await shells.executeShellOutput(policy: policy, request: request)
        case "shell_kill":
            return await shells.executeShellKill(policy: policy, request: request)
        case "browser_navigate", "browser_snapshot", "browser_screenshot", "browser_scroll",
             "browser_click", "browser_type", "browser_press_key", "browser_select",
             "browser_wait_for", "browser_back", "browser_tabs", "browser_upload_file":
            if policy.isWaitingForBrowserExtension {
                return .failure(
                    for: request,
                    code: "extension_not_connected",
                    message: "Daily browser extension is not connected. Open Fairy Settings -> Permissions -> Browser control to pair your browser extension."
                )
            }
            guard let browser else {
                if policy.allowBrowserAutomation && policy.browserMode == BrowserModeID.userExtension {
                    return .failure(
                        for: request,
                        code: "extension_not_connected",
                        message: "Daily browser extension is not connected. Open Fairy Settings -> Permissions -> Browser control to pair your browser extension."
                    )
                }
                return .failure(
                    for: request,
                    code: "browser_unavailable",
                    message: "Browser automation backend is not initialized."
                )
            }
            return await browser.execute(request, policy: policy)
        default:
            return .failure(
                for: request,
                code: "unsupported_tool",
                message: "Unsupported local client tool: \(request.toolName)."
            )
        }
    }
}
