import AppKit
import Darwin
import FairyCore
import Foundation
import os

// MARK: - Browser Driver Backend Protocol

/// Unified backend interface implemented by `NativeCDPDriver` (full Chromium via FD 3/4 pipe)
/// and `ReadOnlyWebViewFallback` (non-persistent `WKWebView` read-only fallback).
public protocol BrowserDriverBackend: Sendable {
    func execute(
        _ request: WSToolInvokePayload,
        policy: LocalToolsRuntimePolicy
    ) async -> WSToolResultPayload

    func captureEphemeralLoginQR(tabID: String?) async -> WSBrowserQRResponsePayload
    func currentSessionState() async -> (url: String, tabID: String, sessionEpoch: Int)
    func bumpSessionEpoch() async -> Int
    func activateBrowserWindow() async
    func shutdown() async
    nonisolated func terminateProcessGroupSynchronously(gracePeriod: TimeInterval)
}

public extension BrowserDriverBackend {
    func activateBrowserWindow() async {}
}

// MARK: - NativeCDPDriver

/// Pure-Swift 6 native macOS Chromium automation driver communicating over FD 3 / FD 4 pipes
/// (`--remote-debugging-pipe`, zero TCP ports, zero Node.js/Playwright dependency).
///
/// Security & reliability guarantees:
/// - Enforces `BrowserSSRFGuard` on every navigation and new-tab URL.
/// - Enforces monotonic `session_epoch` fencing (`EPOCH_STALE` when human takes over).
/// - Enforces secondary `FileSecurity.resolveAndValidateLocalPath` + sensitive-credential blocklist
///   on every `browser_upload_file` path before `DOM.setFileInputFiles`.
/// - Compresses screenshots (`<= 500 KiB`) and ephemeral login QR previews (`<= 256 KiB`)
///   strictly in memory via `ImageBudgetCompressor` with zero disk writes.
public actor NativeCDPDriver: BrowserDriverBackend {
    public typealias ConnectionFactory = @Sendable (_ executablePath: String, _ profileDir: String) async throws -> (
        connection: CDPPipeConnection,
        process: POSIXPipeProcess?
    )

    public static let maxScreenshotBytes = ImageBudgetCompressor.defaultMaxBytes // 500 KiB
    public static let maxEphemeralQRBytes = 256 * 1024                           // 256 KiB
    private static let uploadApprovalReplayTTL: TimeInterval = 3600              // 1 hour
    private static let maxTrackedUploadApprovals = 512

    private struct TabSession: Sendable {
        let targetId: String
        let sessionId: String
        var url: String
        var title: String
        var refMap: [String: BrowserElementRefTarget]
    }

    private let executablePathProvider: @Sendable () -> String?
    private let profileDirProvider: @Sendable () -> String
    private let connectionFactory: ConnectionFactory
    private let dnsResolver: BrowserSSRFGuard.DNSResolver?
    private let activeProcessLock = OSAllocatedUnfairLock<POSIXPipeProcess?>(initialState: nil)

    private var connection: CDPPipeConnection?
    private var tabs: [String: TabSession] = [:]
    private var activeTabID: String?
    private var sessionEpoch: Int = 1
    private var consumedUploadApprovalIDs: [String: Date] = [:]

    public init(
        executablePathProvider: @escaping @Sendable () -> String?,
        profileDirProvider: @escaping @Sendable () -> String,
        dnsResolver: BrowserSSRFGuard.DNSResolver? = nil,
        connectionFactory: ConnectionFactory? = nil
    ) {
        self.executablePathProvider = executablePathProvider
        self.profileDirProvider = profileDirProvider
        self.dnsResolver = dnsResolver
        self.connectionFactory = connectionFactory ?? Self.defaultConnectionFactory
    }

    public static func defaultConnectionFactory(
        executablePath: String,
        profileDir: String
    ) async throws -> (connection: CDPPipeConnection, process: POSIXPipeProcess?) {
        let fm = FileManager.default
        if !fm.fileExists(atPath: profileDir) {
            try fm.createDirectory(
                atPath: profileDir,
                withIntermediateDirectories: true,
                attributes: [.posixPermissions: 0o700]
            )
        } else {
            try? fm.setAttributes([.posixPermissions: 0o700], ofItemAtPath: profileDir)
        }

        let args = [
            "--remote-debugging-pipe",
            "--user-data-dir=\(profileDir)",
            "--no-first-run",
            "--no-default-browser-check",
            "--disable-background-networking",
            "--disable-sync",
            "--disable-component-update",
            "--window-size=1280,860",
            "about:blank",
        ]
        let process = try POSIXPipeProcess(executablePath: executablePath, arguments: args)
        let transport = POSIXPipeCDPTransport(process: process)
        let conn = CDPPipeConnection(transport: transport, autoDismissDialogs: true)
        await conn.start()
        return (conn, process)
    }

    // MARK: - Session Epoch & State

    public func currentSessionState() async -> (url: String, tabID: String, sessionEpoch: Int) {
        let tabID = activeTabID ?? ""
        let url = activeTabID.flatMap { tabs[$0]?.url } ?? ""
        return (url, tabID, sessionEpoch)
    }

    public func bumpSessionEpoch() async -> Int {
        sessionEpoch += 1
        return sessionEpoch
    }

    public func activateBrowserWindow() async {
        if let conn = connection, let tabID = activeTabID, !tabID.isEmpty {
            _ = try? await conn.send(
                method: "Target.activateTarget",
                params: ["targetId": .string(tabID)],
                timeoutSeconds: 3.0
            )
        }
        let pid = activeProcessLock.withLock { $0?.pid ?? 0 }
        if pid > 0 {
            _ = await MainActor.run {
                NSRunningApplication(processIdentifier: pid)?.activate()
            }
        }
    }

    public func shutdown() async {
        let conn = connection
        connection = nil
        tabs.removeAll()
        activeTabID = nil
        await conn?.close()
        terminateProcessGroupSynchronously(gracePeriod: 0.2)
    }

    public nonisolated func terminateProcessGroupSynchronously(gracePeriod: TimeInterval = 0.2) {
        let proc = activeProcessLock.withLock { stored -> POSIXPipeProcess? in
            let current = stored
            stored = nil
            return current
        }
        proc?.terminateProcessGroupSynchronously(gracePeriod: gracePeriod)
    }

    // MARK: - Tool Execution Router

    public func execute(
        _ request: WSToolInvokePayload,
        policy: LocalToolsRuntimePolicy
    ) async -> WSToolResultPayload {
        guard policy.allowBrowserAutomation else {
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

        // Validate browser_upload_file paths BEFORE touching the browser process (fail-closed defense-in-depth).
        if tool == "browser_upload_file" {
            return await executeUploadFile(request: request, policy: policy)
        }

        do {
            let conn = try await ensureConnected()
            switch tool {
            case "browser_navigate":
                return try await executeNavigate(request: request, conn: conn)
            case "browser_snapshot":
                return try await executeSnapshot(request: request, conn: conn)
            case "browser_screenshot":
                return try await executeScreenshot(request: request, conn: conn)
            case "browser_scroll":
                return try await executeScroll(request: request, conn: conn)
            case "browser_click":
                return try await executeClick(request: request, conn: conn)
            case "browser_type":
                return try await executeType(request: request, conn: conn)
            case "browser_press_key":
                return try await executePressKey(request: request, conn: conn)
            case "browser_select":
                return try await executeSelect(request: request, conn: conn)
            case "browser_wait_for":
                return try await executeWaitFor(request: request, conn: conn)
            case "browser_back":
                return try await executeBack(request: request, conn: conn)
            case "browser_tabs":
                return try await executeTabs(request: request, conn: conn)
            default:
                return .failure(
                    for: request,
                    code: "unsupported_tool",
                    message: "Unsupported browser tool: \(tool)."
                )
            }
        } catch let ssrf as BrowserSSRFError {
            return .failure(for: request, code: ssrf.errorCode, message: ssrf.localizedDescription)
        } catch let cdp as CDPError {
            if case .closed = cdp {
                connection = nil
                tabs.removeAll()
                activeTabID = nil
            }
            return .failure(for: request, code: "browser_cdp_error", message: cdp.localizedDescription)
        } catch {
            return .failure(for: request, code: "browser_error", message: error.localizedDescription)
        }
    }

    // MARK: - Ephemeral Memory-Only Login QR Capture

    public func captureEphemeralLoginQR(tabID: String?) async -> WSBrowserQRResponsePayload {
        guard let conn = connection, !tabs.isEmpty else {
            return WSBrowserQRResponsePayload(
                requestID: "",
                ok: false,
                errorCode: "no_active_session",
                errorMessage: "No active browser session is running."
            )
        }

        let tab: TabSession
        if let requested = tabID?.trimmingCharacters(in: .whitespacesAndNewlines),
           !requested.isEmpty,
           let existing = tabs[requested]
        {
            tab = existing
        } else if let current = activeTabID, let existing = tabs[current] {
            tab = existing
        } else if let first = tabs.values.first {
            tab = first
        } else {
            return WSBrowserQRResponsePayload(
                requestID: "",
                ok: false,
                errorCode: "no_active_session",
                errorMessage: "No active browser session is running."
            )
        }

        do {
            let result = try await conn.send(
                method: "Page.captureScreenshot",
                params: [
                    "format": .string("png"),
                    "fromSurface": .bool(true),
                ],
                sessionId: tab.sessionId,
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
                    errorMessage: "Browser returned empty screenshot data."
                )
            }

            // Compress strictly in memory <= 256 KiB, zero disk writes.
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

    // MARK: - Connection & Tab Lifecycle

    private func ensureConnected() async throws -> CDPPipeConnection {
        if let existing = connection {
            return existing
        }
        guard let execPath = executablePathProvider(), !execPath.isEmpty else {
            throw CDPError.transportError("No Chromium browser executable is installed.")
        }
        let profileDir = profileDirProvider()
        let launched = try await connectionFactory(execPath, profileDir)
        activeProcessLock.withLock { $0 = launched.process }
        connection = launched.connection

        let resolver = self.dnsResolver
        let connRef = launched.connection
        await connRef.addEventHandler { [weak connRef] event in
            guard event.method == "Fetch.requestPaused",
                  let conn = connRef,
                  let requestId = event.params["requestId"]?.stringValue,
                  !requestId.isEmpty
            else { return }
            let reqURLStr = event.params["request"]?["url"]?.stringValue ?? ""
            let resourceType = event.params["resourceType"]?.stringValue ?? ""
            let allowed: Bool
            if reqURLStr == "about:blank" {
                allowed = true
            } else if (reqURLStr.hasPrefix("data:") || reqURLStr.hasPrefix("blob:"))
                && resourceType != "Document"
            {
                allowed = true
            } else if let parsed = URL(string: reqURLStr) {
                do {
                    try await BrowserSSRFGuard.validateURLAsync(parsed, resolveDNS: true, dnsResolver: resolver)
                    allowed = true
                } catch {
                    allowed = false
                }
            } else {
                allowed = false
            }

            if allowed {
                _ = try? await conn.send(
                    method: "Fetch.continueRequest",
                    params: ["requestId": .string(requestId)],
                    sessionId: event.sessionId,
                    timeoutSeconds: 5.0
                )
            } else {
                _ = try? await conn.send(
                    method: "Fetch.failRequest",
                    params: [
                        "requestId": .string(requestId),
                        "errorReason": .string("BlockedByClient"),
                    ],
                    sessionId: event.sessionId,
                    timeoutSeconds: 5.0
                )
            }
        }

        // Auto-attach fail-closed handler for popups, iframes, and workers: enable Fetch interception
        // BEFORE releasing paused execution; if Fetch.enable fails, close the target immediately.
        await connRef.addEventHandler { [weak connRef] event in
            guard event.method == "Target.attachedToTarget",
                  let conn = connRef,
                  let childSessionId = event.params["sessionId"]?.stringValue,
                  !childSessionId.isEmpty
            else { return }
            let targetInfo = event.params["targetInfo"]
            let targetId = targetInfo?["targetId"]?.stringValue ?? ""
            let waitingForDebugger = event.params["waitingForDebugger"]?.boolValue ?? false

            do {
                _ = try await conn.send(
                    method: "Fetch.enable",
                    params: [
                        "patterns": .array([
                            .object([
                                "urlPattern": .string("*"),
                                "requestStage": .string("Request"),
                            ])
                        ])
                    ],
                    sessionId: childSessionId,
                    timeoutSeconds: 5.0
                )
                if waitingForDebugger {
                    _ = try? await conn.send(
                        method: "Runtime.runIfWaitingForDebugger",
                        sessionId: childSessionId,
                        timeoutSeconds: 5.0
                    )
                }
            } catch {
                // Fail-closed: never resume a child target whose SSRF Fetch interception could not be armed.
                if !targetId.isEmpty {
                    _ = try? await conn.send(
                        method: "Target.closeTarget",
                        params: ["targetId": .string(targetId)],
                        timeoutSeconds: 5.0
                    )
                }
            }
        }

        _ = try? await launched.connection.send(
            method: "Target.setDiscoverTargets",
            params: ["discover": .bool(true)],
            timeoutSeconds: 10.0
        )
        _ = try await launched.connection.send(
            method: "Target.setAutoAttach",
            params: [
                "autoAttach": .bool(true),
                "waitForDebuggerOnStart": .bool(true),
                "flatten": .bool(true),
            ],
            timeoutSeconds: 10.0
        )

        _ = try await attachInitialOrNewTab(conn: launched.connection)
        return launched.connection
    }

    private func attachInitialOrNewTab(conn: CDPPipeConnection) async throws -> TabSession {
        let targetsResp = try await conn.send(method: "Target.getTargets", timeoutSeconds: 10.0)
        if case .array(let infos) = targetsResp["targetInfos"] {
            for info in infos {
                guard case .object(let obj) = info,
                      obj["type"]?.stringValue == "page",
                      let targetId = obj["targetId"]?.stringValue,
                      !targetId.isEmpty
                else { continue }
                let session = try await attachTarget(targetId: targetId, url: obj["url"]?.stringValue ?? "", title: obj["title"]?.stringValue ?? "", conn: conn)
                return session
            }
        }
        let created = try await conn.send(
            method: "Target.createTarget",
            params: ["url": .string("about:blank")],
            timeoutSeconds: 10.0
        )
        guard let targetId = created["targetId"]?.stringValue, !targetId.isEmpty else {
            throw CDPError.invalidResponse("Target.createTarget did not return targetId")
        }
        return try await attachTarget(targetId: targetId, url: "about:blank", title: "", conn: conn)
    }

    private func attachTarget(
        targetId: String,
        url: String,
        title: String,
        conn: CDPPipeConnection
    ) async throws -> TabSession {
        if let existing = tabs[targetId] {
            activeTabID = targetId
            return existing
        }
        let attached = try await conn.send(
            method: "Target.attachToTarget",
            params: [
                "targetId": .string(targetId),
                "flatten": .bool(true),
            ],
            timeoutSeconds: 10.0
        )
        guard let sessionId = attached["sessionId"]?.stringValue, !sessionId.isEmpty else {
            throw CDPError.invalidResponse("Target.attachToTarget did not return sessionId")
        }
        _ = try? await conn.send(method: "Page.enable", sessionId: sessionId, timeoutSeconds: 5.0)
        _ = try? await conn.send(method: "DOM.enable", sessionId: sessionId, timeoutSeconds: 5.0)
        _ = try? await conn.send(method: "Accessibility.enable", sessionId: sessionId, timeoutSeconds: 5.0)
        _ = try? await conn.send(method: "Runtime.enable", sessionId: sessionId, timeoutSeconds: 5.0)
        // Fail-closed: SSRF Fetch interception MUST be armed on every attached target before any navigation.
        do {
            _ = try await conn.send(
                method: "Fetch.enable",
                params: [
                    "patterns": .array([
                        .object([
                            "urlPattern": .string("*"),
                            "requestStage": .string("Request"),
                        ])
                    ])
                ],
                sessionId: sessionId,
                timeoutSeconds: 5.0
            )
        } catch {
            _ = try? await conn.send(
                method: "Target.closeTarget",
                params: ["targetId": .string(targetId)],
                timeoutSeconds: 5.0
            )
            throw error
        }

        let session = TabSession(
            targetId: targetId,
            sessionId: sessionId,
            url: url,
            title: title,
            refMap: [:]
        )
        tabs[targetId] = session
        activeTabID = targetId
        return session
    }

    private func resolveTab(requestedTabID: String?, conn: CDPPipeConnection) async throws -> TabSession {
        if let requested = requestedTabID?.trimmingCharacters(in: .whitespacesAndNewlines),
           !requested.isEmpty
        {
            if let existing = tabs[requested] {
                return existing
            }
            return try await attachTarget(targetId: requested, url: "", title: "", conn: conn)
        }
        if let current = activeTabID, let existing = tabs[current] {
            return existing
        }
        return try await attachInitialOrNewTab(conn: conn)
    }

    // MARK: - 12 Browser Tool Implementations

    private func executeNavigate(request: WSToolInvokePayload, conn: CDPPipeConnection) async throws -> WSToolResultPayload {
        let rawURL = request.arguments?["url"]?.stringValue ?? ""
        let safeURL = try await BrowserSSRFGuard.validateURLStringAsync(rawURL, resolveDNS: true, dnsResolver: dnsResolver)
        let tab = try await resolveTab(requestedTabID: request.arguments?["tab_id"]?.stringValue, conn: conn)

        _ = try await conn.send(
            method: "Page.navigate",
            params: ["url": .string(safeURL.absoluteString)],
            sessionId: tab.sessionId,
            timeoutSeconds: 25.0
        )

        try? await Task.sleep(nanoseconds: 250_000_000)

        // Verify post-redirect URL against SSRF guard and force about:blank on violation.
        _ = try await verifyCurrentTabURLOrBlank(sessionId: tab.sessionId, conn: conn)

        return try await captureAndBuildSnapshotResult(
            request: request,
            tabID: tab.targetId,
            sessionId: tab.sessionId,
            maxLines: BrowserAXSnapshotBuilder.defaultMaxLines,
            startLine: 1,
            interactiveOnly: false,
            fallbackURL: safeURL.absoluteString,
            conn: conn
        )
    }

    private func executeSnapshot(request: WSToolInvokePayload, conn: CDPPipeConnection) async throws -> WSToolResultPayload {
        let tab = try await resolveTab(requestedTabID: request.arguments?["tab_id"]?.stringValue, conn: conn)
        let maxLines = request.arguments?["max_lines"]?.intValue ?? BrowserAXSnapshotBuilder.defaultMaxLines
        let startLine = request.arguments?["start_line"]?.intValue ?? 1
        let interactiveOnly = request.arguments?["interactive_only"]?.boolValue ?? false

        return try await captureAndBuildSnapshotResult(
            request: request,
            tabID: tab.targetId,
            sessionId: tab.sessionId,
            maxLines: maxLines,
            startLine: startLine,
            interactiveOnly: interactiveOnly,
            fallbackURL: tab.url,
            conn: conn
        )
    }

    private func executeScreenshot(request: WSToolInvokePayload, conn: CDPPipeConnection) async throws -> WSToolResultPayload {
        let tab = try await resolveTab(requestedTabID: request.arguments?["tab_id"]?.stringValue, conn: conn)
        let fullPage = request.arguments?["full_page"]?.boolValue ?? false

        var params: [String: JSONValue] = [
            "format": .string("png"),
            "fromSurface": .bool(true),
        ]
        if fullPage {
            params["captureBeyondViewport"] = .bool(true)
        }

        let resp = try await conn.send(
            method: "Page.captureScreenshot",
            params: params,
            sessionId: tab.sessionId,
            timeoutSeconds: 20.0
        )
        guard let b64 = resp["data"]?.stringValue,
              let rawBytes = Data(base64Encoded: b64),
              !rawBytes.isEmpty
        else {
            return .failure(for: request, code: "screenshot_empty", message: "Browser returned empty screenshot.")
        }

        let compressed = try ImageBudgetCompressor.compressToBudget(
            imageData: rawBytes,
            maxBytes: Self.maxScreenshotBytes
        )
        let metadata = try await verifyCurrentTabURLOrBlank(sessionId: tab.sessionId, conn: conn)
        let effectiveURL = metadata.url.isEmpty ? tab.url : metadata.url
        let origin = URL(string: effectiveURL).map(BrowserSSRFGuard.originString(for:)) ?? ""

        let metaDict: [String: JSONValue] = [
            "ok": .bool(true),
            "origin": .string(origin),
            "url": .string(effectiveURL),
            "title": .string(metadata.title),
            "tab_id": .string(tab.targetId),
            "session_epoch": .int(Int64(sessionEpoch)),
            "width": .int(Int64(compressed.width)),
            "height": .int(Int64(compressed.height)),
            "bytes": .int(Int64(compressed.data.count)),
            "media_type": .string(compressed.mediaType),
        ]
        let contentJSON = encodeJSONString(metaDict)

        return WSToolResultPayload(
            callID: request.callID,
            approvalID: request.approvalID,
            toolName: request.toolName,
            ok: true,
            content: contentJSON,
            mediaType: compressed.mediaType,
            imageBase64: compressed.data.base64EncodedString()
        )
    }

    private func executeScroll(request: WSToolInvokePayload, conn: CDPPipeConnection) async throws -> WSToolResultPayload {
        let tab = try await resolveTab(requestedTabID: request.arguments?["tab_id"]?.stringValue, conn: conn)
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

        _ = try await conn.send(
            method: "Runtime.evaluate",
            params: [
                "expression": .string("window.scrollBy(\(dx), \(dy)); true;"),
                "returnByValue": .bool(true),
            ],
            sessionId: tab.sessionId,
            timeoutSeconds: 10.0
        )

        return try await captureAndBuildSnapshotResult(
            request: request,
            tabID: tab.targetId,
            sessionId: tab.sessionId,
            maxLines: BrowserAXSnapshotBuilder.defaultMaxLines,
            startLine: 1,
            interactiveOnly: false,
            fallbackURL: tab.url,
            conn: conn
        )
    }

    private func executeClick(request: WSToolInvokePayload, conn: CDPPipeConnection) async throws -> WSToolResultPayload {
        let tab = try await resolveTab(requestedTabID: request.arguments?["tab_id"]?.stringValue, conn: conn)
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

        _ = try? await conn.send(
            method: "DOM.scrollIntoViewIfNeeded",
            params: ["backendNodeId": .int(Int64(backendId))],
            sessionId: tab.sessionId,
            timeoutSeconds: 5.0
        )

        let box = try await conn.send(
            method: "DOM.getBoxModel",
            params: ["backendNodeId": .int(Int64(backendId))],
            sessionId: tab.sessionId,
            timeoutSeconds: 8.0
        )
        let center = extractQuadCenter(from: box)

        let clickCount = doubleClick ? 2 : 1
        for step in 1...clickCount {
            _ = try await conn.send(
                method: "Input.dispatchMouseEvent",
                params: [
                    "type": .string("mousePressed"),
                    "x": .double(center.x),
                    "y": .double(center.y),
                    "button": .string(button),
                    "clickCount": .int(Int64(step)),
                ],
                sessionId: tab.sessionId,
                timeoutSeconds: 8.0
            )
            _ = try await conn.send(
                method: "Input.dispatchMouseEvent",
                params: [
                    "type": .string("mouseReleased"),
                    "x": .double(center.x),
                    "y": .double(center.y),
                    "button": .string(button),
                    "clickCount": .int(Int64(step)),
                ],
                sessionId: tab.sessionId,
                timeoutSeconds: 8.0
            )
        }

        try? await Task.sleep(nanoseconds: 150_000_000)
        return try await captureAndBuildSnapshotResult(
            request: request,
            tabID: tab.targetId,
            sessionId: tab.sessionId,
            maxLines: BrowserAXSnapshotBuilder.defaultMaxLines,
            startLine: 1,
            interactiveOnly: false,
            fallbackURL: tab.url,
            conn: conn
        )
    }

    private func executeType(request: WSToolInvokePayload, conn: CDPPipeConnection) async throws -> WSToolResultPayload {
        let tab = try await resolveTab(requestedTabID: request.arguments?["tab_id"]?.stringValue, conn: conn)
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

        // Fail-closed sensitivity check BEFORE focus: refuse automated typing into password / OTP / payment fields.
        let resolvedNode = try await conn.send(
            method: "DOM.resolveNode",
            params: ["backendNodeId": .int(Int64(backendId))],
            sessionId: tab.sessionId,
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
        let inspectResp = try await conn.send(
            method: "Runtime.callFunctionOn",
            params: [
                "objectId": .string(resolvedObjectId),
                "functionDeclaration": .string(sensitivityFn),
                "returnByValue": .bool(true),
            ],
            sessionId: tab.sessionId,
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

        _ = try await conn.send(
            method: "DOM.focus",
            params: ["backendNodeId": .int(Int64(backendId))],
            sessionId: tab.sessionId,
            timeoutSeconds: 8.0
        )

        // Post-focus fail-closed check on document.activeElement to block <label for="pw"> focus-forwarding bypasses.
        if let activeSensitive = try await checkActiveElementSensitivity(sessionId: tab.sessionId, conn: conn) {
            return .failure(
                for: request,
                code: "sensitive_input_requires_human",
                message: "Refusing to type into focused sensitive field (\(activeSensitive)). Request human handoff instead."
            )
        }

        if clear {
            _ = try? await conn.send(
                method: "Runtime.callFunctionOn",
                params: [
                    "objectId": .string(resolvedObjectId),
                    "functionDeclaration": .string("function(){ if ('value' in this) { this.value = ''; this.dispatchEvent(new Event('input', {bubbles:true})); } }"),
                ],
                sessionId: tab.sessionId,
                timeoutSeconds: 5.0
            )
        }

        if !text.isEmpty {
            _ = try await conn.send(
                method: "Input.insertText",
                params: ["text": .string(text)],
                sessionId: tab.sessionId,
                timeoutSeconds: 8.0
            )
        }

        if submit {
            try await dispatchKeyPress(key: "Enter", sessionId: tab.sessionId, conn: conn)
        }

        return try await captureAndBuildSnapshotResult(
            request: request,
            tabID: tab.targetId,
            sessionId: tab.sessionId,
            maxLines: BrowserAXSnapshotBuilder.defaultMaxLines,
            startLine: 1,
            interactiveOnly: false,
            fallbackURL: tab.url,
            conn: conn
        )
    }

    private static let allowedSensitiveNavigationKeys: Set<String> = [
        "escape",
        "tab",
        "shift+tab",
    ]

    private func checkActiveElementSensitivity(
        sessionId: String,
        conn: CDPPipeConnection
    ) async throws -> String? {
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
        let eval = try await conn.send(
            method: "Runtime.evaluate",
            params: [
                "expression": .string(expr),
                "returnByValue": .bool(true),
            ],
            sessionId: sessionId,
            timeoutSeconds: 5.0
        )
        guard let result = eval["result"]?["value"]?.stringValue else {
            throw CDPError.invalidResponse("Failed to inspect document.activeElement sensitivity.")
        }
        return result.isEmpty ? nil : result
    }

    private func executePressKey(request: WSToolInvokePayload, conn: CDPPipeConnection) async throws -> WSToolResultPayload {
        let tab = try await resolveTab(requestedTabID: request.arguments?["tab_id"]?.stringValue, conn: conn)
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
                _ = try? await conn.send(
                    method: "DOM.focus",
                    params: ["backendNodeId": .int(Int64(backendId))],
                    sessionId: tab.sessionId,
                    timeoutSeconds: 5.0
                )
            }
        }

        // Fail-closed activeElement sensitivity guard: only Escape / Tab / Shift+Tab are permitted on sensitive inputs.
        if let activeSensitive = try await checkActiveElementSensitivity(sessionId: tab.sessionId, conn: conn),
           !isAllowedNavKey
        {
            return .failure(
                for: request,
                code: "sensitive_input_requires_human",
                message: "Refusing to send key '\(key)' into focused sensitive field (\(activeSensitive)). Request human handoff instead."
            )
        }

        try await dispatchKeyPress(key: key, sessionId: tab.sessionId, conn: conn)

        return try await captureAndBuildSnapshotResult(
            request: request,
            tabID: tab.targetId,
            sessionId: tab.sessionId,
            maxLines: BrowserAXSnapshotBuilder.defaultMaxLines,
            startLine: 1,
            interactiveOnly: false,
            fallbackURL: tab.url,
            conn: conn
        )
    }

    private func executeSelect(request: WSToolInvokePayload, conn: CDPPipeConnection) async throws -> WSToolResultPayload {
        let tab = try await resolveTab(requestedTabID: request.arguments?["tab_id"]?.stringValue, conn: conn)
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

        let resolved = try await conn.send(
            method: "DOM.resolveNode",
            params: ["backendNodeId": .int(Int64(backendId))],
            sessionId: tab.sessionId,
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
        let inspectSelect = try await conn.send(
            method: "Runtime.callFunctionOn",
            params: [
                "objectId": .string(objectId),
                "functionDeclaration": .string(selectSensitivityFn),
                "returnByValue": .bool(true),
            ],
            sessionId: tab.sessionId,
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
        _ = try await conn.send(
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
            sessionId: tab.sessionId,
            timeoutSeconds: 8.0
        )

        return try await captureAndBuildSnapshotResult(
            request: request,
            tabID: tab.targetId,
            sessionId: tab.sessionId,
            maxLines: BrowserAXSnapshotBuilder.defaultMaxLines,
            startLine: 1,
            interactiveOnly: false,
            fallbackURL: tab.url,
            conn: conn
        )
    }

    private func executeWaitFor(request: WSToolInvokePayload, conn: CDPPipeConnection) async throws -> WSToolResultPayload {
        let tab = try await resolveTab(requestedTabID: request.arguments?["tab_id"]?.stringValue, conn: conn)
        let text = request.arguments?["text"]?.stringValue ?? ""
        let selector = request.arguments?["selector"]?.stringValue ?? ""
        let urlContains = request.arguments?["url_contains"]?.stringValue ?? ""
        let timeoutSec = max(1, min(30, Int(request.arguments?["timeout_seconds"]?.intValue ?? 10)))

        let deadline = Date().addingTimeInterval(TimeInterval(timeoutSec))
        while Date() < deadline {
            try Task.checkCancellation()
            let metadata = await readPageMetadata(sessionId: tab.sessionId, conn: conn)
            var matched = true
            if !urlContains.isEmpty && !metadata.url.contains(urlContains) {
                matched = false
            }
            if matched && !selector.isEmpty {
                let escaped = encodeJSONStringLiteral(selector)
                let eval = try? await conn.send(
                    method: "Runtime.evaluate",
                    params: [
                        "expression": .string("Boolean(document.querySelector(\(escaped)))"),
                        "returnByValue": .bool(true),
                    ],
                    sessionId: tab.sessionId,
                    timeoutSeconds: 5.0
                )
                if eval?["result"]?["value"]?.boolValue != true {
                    matched = false
                }
            }
            if matched && !text.isEmpty {
                let escaped = encodeJSONStringLiteral(text)
                let eval = try? await conn.send(
                    method: "Runtime.evaluate",
                    params: [
                        "expression": .string("Boolean(document.body && document.body.innerText.includes(\(escaped)))"),
                        "returnByValue": .bool(true),
                    ],
                    sessionId: tab.sessionId,
                    timeoutSeconds: 5.0
                )
                if eval?["result"]?["value"]?.boolValue != true {
                    matched = false
                }
            }
            if matched {
                return try await captureAndBuildSnapshotResult(
                    request: request,
                    tabID: tab.targetId,
                    sessionId: tab.sessionId,
                    maxLines: BrowserAXSnapshotBuilder.defaultMaxLines,
                    startLine: 1,
                    interactiveOnly: false,
                    fallbackURL: tab.url,
                    conn: conn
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

    private func executeBack(request: WSToolInvokePayload, conn: CDPPipeConnection) async throws -> WSToolResultPayload {
        let tab = try await resolveTab(requestedTabID: request.arguments?["tab_id"]?.stringValue, conn: conn)
        let history = try await conn.send(
            method: "Page.getNavigationHistory",
            sessionId: tab.sessionId,
            timeoutSeconds: 8.0
        )
        let currentIndex = Int(history["currentIndex"]?.intValue ?? 0)
        if currentIndex > 0,
           case .array(let entries) = history["entries"],
           currentIndex - 1 < entries.count,
           let entryId = entries[currentIndex - 1]["id"]?.intValue
        {
            if let targetURLStr = entries[currentIndex - 1]["url"]?.stringValue,
               let parsed = URL(string: targetURLStr),
               parsed.scheme?.lowercased() == "http" || parsed.scheme?.lowercased() == "https"
            {
                try await BrowserSSRFGuard.validateURLAsync(parsed, resolveDNS: true, dnsResolver: dnsResolver)
            }
            _ = try await conn.send(
                method: "Page.navigateToHistoryEntry",
                params: ["entryId": .int(Int64(entryId))],
                sessionId: tab.sessionId,
                timeoutSeconds: 15.0
            )
            try? await Task.sleep(nanoseconds: 200_000_000)
        }

        return try await captureAndBuildSnapshotResult(
            request: request,
            tabID: tab.targetId,
            sessionId: tab.sessionId,
            maxLines: BrowserAXSnapshotBuilder.defaultMaxLines,
            startLine: 1,
            interactiveOnly: false,
            fallbackURL: tab.url,
            conn: conn
        )
    }

    private func executeTabs(request: WSToolInvokePayload, conn: CDPPipeConnection) async throws -> WSToolResultPayload {
        let action = (request.arguments?["action"]?.stringValue ?? "list").lowercased()
        switch action {
        case "list":
            let resp = try await conn.send(method: "Target.getTargets", timeoutSeconds: 8.0)
            var list: [JSONValue] = []
            if case .array(let infos) = resp["targetInfos"] {
                for info in infos {
                    guard info["type"]?.stringValue == "page",
                          let tid = info["targetId"]?.stringValue
                    else { continue }
                    list.append(.object([
                        "tab_id": .string(tid),
                        "url": .string(info["url"]?.stringValue ?? ""),
                        "title": .string(info["title"]?.stringValue ?? ""),
                        "active": .bool(tid == activeTabID),
                    ]))
                }
            }
            let payload: [String: JSONValue] = [
                "ok": .bool(true),
                "active_tab_id": .string(activeTabID ?? ""),
                "tabs": .array(list),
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
            // Create blank tab first, attach & arm Fetch.enable fail-closed, then navigate to targetURL.
            let created = try await conn.send(
                method: "Target.createTarget",
                params: ["url": .string("about:blank")],
                timeoutSeconds: 10.0
            )
            guard let targetId = created["targetId"]?.stringValue, !targetId.isEmpty else {
                return .failure(for: request, code: "tab_create_failed", message: "Failed to create new browser tab.")
            }
            let session = try await attachTarget(targetId: targetId, url: "about:blank", title: "", conn: conn)
            if targetURL != "about:blank" {
                _ = try await conn.send(
                    method: "Page.navigate",
                    params: ["url": .string(targetURL)],
                    sessionId: session.sessionId,
                    timeoutSeconds: 25.0
                )
                try? await Task.sleep(nanoseconds: 250_000_000)
                _ = try await verifyCurrentTabURLOrBlank(sessionId: session.sessionId, conn: conn)
            }
            return try await captureAndBuildSnapshotResult(
                request: request,
                tabID: session.targetId,
                sessionId: session.sessionId,
                maxLines: BrowserAXSnapshotBuilder.defaultMaxLines,
                startLine: 1,
                interactiveOnly: false,
                fallbackURL: targetURL,
                conn: conn
            )

        case "switch":
            let targetId = (request.arguments?["tab_id"]?.stringValue ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
            guard !targetId.isEmpty else {
                return .failure(for: request, code: "invalid_arguments", message: "browser_tabs switch requires 'tab_id'.")
            }
            _ = try await conn.send(
                method: "Target.activateTarget",
                params: ["targetId": .string(targetId)],
                timeoutSeconds: 8.0
            )
            let session = try await resolveTab(requestedTabID: targetId, conn: conn)
            activeTabID = session.targetId
            return try await captureAndBuildSnapshotResult(
                request: request,
                tabID: session.targetId,
                sessionId: session.sessionId,
                maxLines: BrowserAXSnapshotBuilder.defaultMaxLines,
                startLine: 1,
                interactiveOnly: false,
                fallbackURL: session.url,
                conn: conn
            )

        case "close":
            let targetId = (request.arguments?["tab_id"]?.stringValue ?? activeTabID ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
            guard !targetId.isEmpty else {
                return .failure(for: request, code: "invalid_arguments", message: "browser_tabs close requires 'tab_id'.")
            }
            _ = try await conn.send(
                method: "Target.closeTarget",
                params: ["targetId": .string(targetId)],
                timeoutSeconds: 8.0
            )
            tabs.removeValue(forKey: targetId)
            if activeTabID == targetId {
                activeTabID = tabs.keys.first
            }
            let payload: [String: JSONValue] = [
                "ok": .bool(true),
                "closed_tab_id": .string(targetId),
                "active_tab_id": .string(activeTabID ?? ""),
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

    private func pruneExpiredUploadApprovalIDs(now: Date) {
        let cutoff = now.addingTimeInterval(-Self.uploadApprovalReplayTTL)
        consumedUploadApprovalIDs = consumedUploadApprovalIDs.filter { $0.value > cutoff }
        if consumedUploadApprovalIDs.count >= Self.maxTrackedUploadApprovals {
            let overflow = consumedUploadApprovalIDs.count - Self.maxTrackedUploadApprovals + 1
            let oldestKeys = consumedUploadApprovalIDs
                .sorted { $0.value < $1.value }
                .prefix(overflow)
                .map(\.key)
            for key in oldestKeys {
                consumedUploadApprovalIDs.removeValue(forKey: key)
            }
        }
    }

    private func executeUploadFile(
        request: WSToolInvokePayload,
        policy: LocalToolsRuntimePolicy
    ) async -> WSToolResultPayload {
        // Zero-trust client defense: browser_upload_file ALWAYS requires a non-empty, single-use approval_id,
        // never exempted even when permissionMode == .allowAll.
        let approvalID = (request.approvalID ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        guard !approvalID.isEmpty else {
            return .failure(
                for: request,
                code: "approval_required",
                message: "browser_upload_file requires a valid non-empty approval_id."
            )
        }
        let now = Date()
        pruneExpiredUploadApprovalIDs(now: now)
        if consumedUploadApprovalIDs[approvalID] != nil {
            return .failure(
                for: request,
                code: "approval_replayed",
                message: "Approval '\(approvalID)' has already been consumed for browser_upload_file."
            )
        }
        consumedUploadApprovalIDs[approvalID] = now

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

        // Secondary desktop defense-in-depth: validate EVERY file against dual sensitive blocklist,
        // tilde expansion rules, symlink escape defense, and regular-file check.
        var validatedRealPaths: [String] = []
        var displayNames: [String] = []

        for rawFile in rawFiles {
            do {
                let resolved = try FileSecurity.resolveAndValidateLocalPath(
                    rawPath: rawFile,
                    options: ResolveOptions(allowNonExistent: false, requireDir: false)
                )
                try FileSecurity.rejectEscapingSymlinkAncestorsLocal(path: resolved.realPath)
                var st = stat()
                guard Darwin.lstat(resolved.realPath, &st) == 0,
                      (st.st_mode & S_IFMT) == S_IFREG
                else {
                    return .failure(
                        for: request,
                        code: "invalid_path",
                        message: "Upload target must be an existing regular file."
                    )
                }
                validatedRealPaths.append(resolved.realPath)
                displayNames.append(resolved.displayPath)
            } catch let secErr as FileSecurityError {
                return .failure(
                    for: request,
                    code: secErr.protocolErrorCode,
                    message: secErr.userMessage
                )
            } catch {
                return .failure(
                    for: request,
                    code: "path_denied",
                    message: error.localizedDescription
                )
            }
        }

        // Fail-closed: browser_upload_file MUST specify the approved site_origin.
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

        do {
            let conn = try await ensureConnected()
            let tab = try await resolveTab(requestedTabID: request.arguments?["tab_id"]?.stringValue, conn: conn)

            // Read authoritative browser-process URL via Page.getFrameTree / Target.getTargetInfo (not spoofable page JS)
            // and re-verify against SSRF guard AND approved site_origin before touching DOM.
            let authURL = await readAuthoritativeTabURL(targetId: tab.targetId, sessionId: tab.sessionId, conn: conn)
            let liveMeta = try await verifyCurrentTabURLOrBlank(sessionId: tab.sessionId, conn: conn)
            let liveURL = !authURL.isEmpty ? authURL : (liveMeta.url.isEmpty ? tab.url : liveMeta.url)
            if !liveURL.isEmpty && liveURL != "about:blank" {
                _ = try await BrowserSSRFGuard.validateURLStringAsync(liveURL, resolveDNS: true, dnsResolver: dnsResolver)
            }
            let liveOrigin = URL(string: liveURL).map(BrowserSSRFGuard.originString(for:)) ?? ""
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

            _ = try await conn.send(
                method: "DOM.setFileInputFiles",
                params: [
                    "backendNodeId": .int(Int64(backendId)),
                    "files": .array(validatedRealPaths.map { .string($0) }),
                ],
                sessionId: tab.sessionId,
                timeoutSeconds: 15.0
            )

            let payload: [String: JSONValue] = [
                "ok": .bool(true),
                "origin": .string(liveOrigin),
                "url": .string(liveURL),
                "tab_id": .string(tab.targetId),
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

    // MARK: - Snapshot & Metadata Helpers

    private func captureAndBuildSnapshotResult(
        request: WSToolInvokePayload,
        tabID: String,
        sessionId: String,
        maxLines: Int,
        startLine: Int,
        interactiveOnly: Bool,
        fallbackURL: String,
        conn: CDPPipeConnection
    ) async throws -> WSToolResultPayload {
        let axRaw = try await conn.send(
            method: "Accessibility.getFullAXTree",
            sessionId: sessionId,
            timeoutSeconds: 15.0
        )
        let parsedNodes = BrowserAXSnapshotBuilder.parseCDPAXTree(axRaw)
        let snapshot = BrowserAXSnapshotBuilder.build(
            nodes: parsedNodes,
            maxLines: maxLines,
            startLine: startLine,
            interactiveOnly: interactiveOnly
        )
        let meta = try await verifyCurrentTabURLOrBlank(sessionId: sessionId, conn: conn)
        let effectiveURL = meta.url.isEmpty ? fallbackURL : meta.url
        let origin = URL(string: effectiveURL).map(BrowserSSRFGuard.originString(for:)) ?? ""

        if var existingTab = tabs[tabID] {
            existingTab.url = effectiveURL
            existingTab.title = meta.title
            existingTab.refMap = snapshot.refMap
            tabs[tabID] = existingTab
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

    private func readAuthoritativeTabURL(
        targetId: String,
        sessionId: String,
        conn: CDPPipeConnection
    ) async -> String {
        if let tree = try? await conn.send(
            method: "Page.getFrameTree",
            sessionId: sessionId,
            timeoutSeconds: 5.0
        ),
           let frameURL = tree["frameTree"]?["frame"]?["url"]?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines),
           !frameURL.isEmpty
        {
            return frameURL
        }
        if let info = try? await conn.send(
            method: "Target.getTargetInfo",
            params: ["targetId": .string(targetId)],
            timeoutSeconds: 5.0
        ),
           let targetURL = info["targetInfo"]?["url"]?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines),
           !targetURL.isEmpty
        {
            return targetURL
        }
        return ""
    }

    private func verifyCurrentTabURLOrBlank(
        sessionId: String,
        conn: CDPPipeConnection
    ) async throws -> (url: String, title: String, viewportWidth: Int, viewportHeight: Int, scrollY: Int) {
        let meta = await readPageMetadata(sessionId: sessionId, conn: conn)
        let trimmedURL = meta.url.trimmingCharacters(in: .whitespacesAndNewlines)
        if !trimmedURL.isEmpty && trimmedURL != "about:blank" {
            do {
                _ = try await BrowserSSRFGuard.validateURLStringAsync(
                    trimmedURL,
                    resolveDNS: true,
                    dnsResolver: dnsResolver
                )
            } catch {
                _ = try? await conn.send(
                    method: "Page.navigate",
                    params: ["url": .string("about:blank")],
                    sessionId: sessionId,
                    timeoutSeconds: 5.0
                )
                throw error
            }
        }
        return meta
    }

    private func readPageMetadata(
        sessionId: String,
        conn: CDPPipeConnection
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
        guard let eval = try? await conn.send(
            method: "Runtime.evaluate",
            params: [
                "expression": .string(js),
                "returnByValue": .bool(true),
            ],
            sessionId: sessionId,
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

    private func dispatchKeyPress(key: String, sessionId: String, conn: CDPPipeConnection) async throws {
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
        _ = try await conn.send(method: "Input.dispatchKeyEvent", params: downParams, sessionId: sessionId, timeoutSeconds: 8.0)
        _ = try await conn.send(
            method: "Input.dispatchKeyEvent",
            params: [
                "type": .string("keyUp"),
                "key": .string(key),
                "code": .string(code),
                "windowsVirtualKeyCode": .int(Int64(vk)),
            ],
            sessionId: sessionId,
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
                let cx = xs.reduce(0, +) / Double(xs.count)
                let cy = ys.reduce(0, +) / Double(ys.count)
                return (cx, cy)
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
