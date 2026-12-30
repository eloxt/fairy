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
    ]

    private struct ActiveCallEntry {
        let approvalID: String?
        let task: Task<WSToolResultPayload, Never>
    }

    private let policyProvider: @Sendable () -> LocalToolsRuntimePolicy
    private let screenClipboardTools: ScreenClipboardTools
    private let openResourceTool: OpenResourceTool
    private let fileTools: FileTools
    public let shellManager: ShellToolManager

    private var activeCalls: [String: ActiveCallEntry] = [:]

    public init(
        policyProvider: @escaping @Sendable () -> LocalToolsRuntimePolicy,
        screenCapturer: any ClientToolsScreenCapturer = NativeClientToolsScreenCapturer(),
        clipboard: any ClientToolsClipboardProvider = NativePasteboardClipboardProvider(),
        workspaceOpener: any ClientToolsWorkspaceOpener = NativeWorkspaceResourceOpener(),
        shellConfig: ShellToolManagerConfig = ShellToolManagerConfig()
    ) {
        self.policyProvider = policyProvider
        self.screenClipboardTools = ScreenClipboardTools(
            screenCapturer: screenCapturer,
            clipboard: clipboard
        )
        self.openResourceTool = OpenResourceTool(opener: workspaceOpener)
        self.fileTools = FileTools()
        self.shellManager = ShellToolManager(config: shellConfig)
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

        let policy = policyProvider().normalizedWithoutEscalation()
        let callID = request.callID
        let screenClipboard = self.screenClipboardTools
        let openResource = self.openResourceTool
        let files = self.fileTools
        let shells = self.shellManager

        let task = Task<WSToolResultPayload, Never> {
            let startedAt = Date()
            var result = await Self.route(
                request: request,
                policy: policy,
                screenClipboard: screenClipboard,
                openResource: openResource,
                files: files,
                shells: shells,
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

        if !callID.isEmpty {
            activeCalls[callID] = ActiveCallEntry(approvalID: request.approvalID, task: task)
        }

        let result = await withTaskCancellationHandler {
            await task.value
        } onCancel: {
            task.cancel()
        }

        if !callID.isEmpty {
            activeCalls.removeValue(forKey: callID)
        }
        return result
    }

    public func cancelCall(callID: String, approvalID: String?) async {
        let trimmedCall = callID.trimmingCharacters(in: .whitespacesAndNewlines)
        let trimmedApproval = approvalID?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""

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

    /// Shuts down all active tool invocations AND kills every foreground and background shell session.
    public func shutdown() async {
        let entries = Array(activeCalls.values)
        activeCalls.removeAll()
        for entry in entries {
            entry.task.cancel()
        }
        await shellManager.shutdownAll()
    }

    // MARK: - Routing

    private static func route(
        request: WSToolInvokePayload,
        policy: LocalToolsRuntimePolicy,
        screenClipboard: ScreenClipboardTools,
        openResource: OpenResourceTool,
        files: FileTools,
        shells: ShellToolManager,
        onProgress: @escaping @Sendable (WSToolProgressPayload) -> Void
    ) async -> WSToolResultPayload {
        if Task.isCancelled {
            return .failure(for: request, code: "canceled", message: "Local tool invocation was canceled.")
        }

        switch request.toolName.trimmingCharacters(in: .whitespacesAndNewlines) {
        case "screen_capture":
            return await screenClipboard.executeScreenCapture(policy: policy, request: request)
        case "clipboard_read":
            return screenClipboard.executeClipboardRead(policy: policy, request: request)
        case "clipboard_write":
            return screenClipboard.executeClipboardWrite(policy: policy, request: request)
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
        default:
            return .failure(
                for: request,
                code: "unsupported_tool",
                message: "Unsupported local client tool: \(request.toolName)."
            )
        }
    }
}
