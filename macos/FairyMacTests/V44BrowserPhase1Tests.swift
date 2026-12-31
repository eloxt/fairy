import AppKit
import CryptoKit
import FairyCore
import Foundation
import os
import SwiftUI
import XCTest
@testable import Fairy

final class V44BrowserPhase1Tests: XCTestCase {
    // MARK: - Test Helpers

    @MainActor
    private final class ActiveKeyTestWindow: NSWindow {
        override var isKeyWindow: Bool { true }
        override var canBecomeKey: Bool { true }
    }

    private final class MockTransport: HTTPTransport, @unchecked Sendable {
        private let handler: @Sendable (HTTPRequest) throws -> HTTPResponse

        init(handler: @escaping @Sendable (HTTPRequest) throws -> HTTPResponse) {
            self.handler = handler
        }

        func send(_ request: HTTPRequest) async throws -> HTTPResponse {
            try handler(request)
        }

        func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
            HTTPResponse(statusCode: 200, body: Data())
        }

        func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
            HTTPStreamResponse(statusCode: 200, headers: [:], chunks: AsyncThrowingStream { $0.finish() })
        }
    }

    private final class MockCDPTransport: CDPByteTransport, @unchecked Sendable {
        private let stateLock = OSAllocatedUnfairLock(initialState: State())
        private let onRequest: @Sendable (_ id: Int, _ method: String, _ sessionId: String?, _ params: [String: JSONValue]) -> [String: Any]?

        struct State {
            var writtenFrames: [Data] = []
            var incomingChunks: [Data] = []
            var pendingReader: CheckedContinuation<Data, Error>?
            var closed = false
        }

        init(
            onRequest: @escaping @Sendable (_ id: Int, _ method: String, _ sessionId: String?, _ params: [String: JSONValue]) -> [String: Any]?
        ) {
            self.onRequest = onRequest
        }

        var recordedMethods: [String] {
            let frames = stateLock.withLock { $0.writtenFrames }
            var out: [String] = []
            for frame in frames {
                let raw = frame.last == 0 ? frame.dropLast() : frame
                if let obj = try? JSONSerialization.jsonObject(with: raw) as? [String: Any],
                   let method = obj["method"] as? String {
                    out.append(method)
                }
            }
            return out
        }

        func enqueueIncomingChunk(_ data: Data) {
            let reader = stateLock.withLock { state -> CheckedContinuation<Data, Error>? in
                if let r = state.pendingReader {
                    state.pendingReader = nil
                    return r
                }
                state.incomingChunks.append(data)
                return nil
            }
            reader?.resume(returning: data)
        }

        func writeFrame(_ framedData: Data) async throws {
            let isClosed = stateLock.withLock { state -> Bool in
                if state.closed { return true }
                state.writtenFrames.append(framedData)
                return false
            }
            if isClosed {
                throw CDPError.closed
            }

            let raw = framedData.last == 0 ? Data(framedData.dropLast()) : framedData
            guard let json = try? JSONSerialization.jsonObject(with: raw) as? [String: Any],
                  let id = json["id"] as? Int,
                  let method = json["method"] as? String else {
                return
            }
            let sessionId = json["sessionId"] as? String
            var params: [String: JSONValue] = [:]
            if let pData = try? JSONSerialization.data(withJSONObject: json["params"] ?? [:]),
               let decoded = try? JSONDecoder().decode([String: JSONValue].self, from: pData) {
                params = decoded
            }

            if let responseObj = onRequest(id, method, sessionId, params) {
                let payload = try JSONSerialization.data(withJSONObject: responseObj)
                enqueueIncomingChunk(CDPFraming.encodeFrame(payload))
            }
        }

        func readChunk() async throws -> Data {
            try await withCheckedThrowingContinuation { cont in
                enum Action {
                    case data(Data)
                    case closed
                    case wait
                }
                let action = stateLock.withLock { state -> Action in
                    if !state.incomingChunks.isEmpty {
                        return .data(state.incomingChunks.removeFirst())
                    }
                    if state.closed {
                        return .closed
                    }
                    state.pendingReader = cont
                    return .wait
                }
                switch action {
                case .data(let d): cont.resume(returning: d)
                case .closed: cont.resume(returning: Data())
                case .wait: break
                }
            }
        }

        func close() async {
            let reader = stateLock.withLock { state -> CheckedContinuation<Data, Error>? in
                state.closed = true
                let r = state.pendingReader
                state.pendingReader = nil
                return r
            }
            reader?.resume(returning: Data())
        }
    }

    private struct FakeRuntimeProbe: BrowserRuntimeFileSystemProbing {
        var systemBrowser: DetectedSystemBrowser?
        var managedBrowser: (version: String, executablePath: String)?
        var arch: String = "mac-arm64"

        func detectSystemChromium() -> DetectedSystemBrowser? { systemBrowser }
        func detectManagedCfT(runtimeRoot: URL, architecture: String) -> (version: String, executablePath: String)? {
            if let managedBrowser {
                return managedBrowser
            }
            return DefaultBrowserRuntimeFileSystemProbe().detectManagedCfT(runtimeRoot: runtimeRoot, architecture: architecture)
        }
        func currentArchitectureFolder() -> String { arch }
    }

    private final class MockDownloader: BrowserRuntimeDownloading, @unchecked Sendable {
        private let lock = OSAllocatedUnfairLock(initialState: [URL]())
        private let handler: @Sendable (URL, URL, @escaping @Sendable (Double, Int64, Int64) -> Void) async throws -> Void

        init(handler: @escaping @Sendable (URL, URL, @escaping @Sendable (Double, Int64, Int64) -> Void) async throws -> Void) {
            self.handler = handler
        }

        var requestedURLs: [URL] {
            lock.withLock { $0 }
        }

        func downloadArchive(
            from url: URL,
            destinationFile: URL,
            onProgress: @escaping @Sendable (Double, Int64, Int64) -> Void
        ) async throws {
            lock.withLock { $0.append(url) }
            try await handler(url, destinationFile, onProgress)
        }
    }

    private struct FakeExtractor: BrowserArchiveExtracting {
        let shouldCreateExecutable: Bool

        func extractZip(archiveURL: URL, destinationDirectory: URL) throws {
            let fm = FileManager.default
            let execDir = destinationDirectory
                .appendingPathComponent("chrome-mac-arm64/Google Chrome for Testing.app/Contents/MacOS", isDirectory: true)
            try fm.createDirectory(at: execDir, withIntermediateDirectories: true)
            if shouldCreateExecutable {
                let bin = execDir.appendingPathComponent("Google Chrome for Testing")
                try Data("#!/bin/sh\nexit 0\n".utf8).write(to: bin)
                try fm.setAttributes([.posixPermissions: 0o755], ofItemAtPath: bin.path)
            }
        }

        func stripQuarantine(at directory: URL) {}
    }

    @MainActor
    private func makeSession(language: FairyLanguagePreference) async throws -> (AppSessionController, UserDefaults, String) {
        let suite = "com.eloxt.fairy.tests.v44browser.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        let l10n = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        l10n.setPreference(language)

        let now = Date()
        let user = UserDTO(
            id: "u-v44-1",
            email: "v44@fairy.test",
            nickname: "Browser Tester",
            role: .user,
            status: .active,
            tokenVersion: 1,
            createdAt: now,
            updatedAt: now
        )
        let loginData = try FairyJSON.encoder.encode(
            APIResponse(
                data: AuthResponse(
                    accessToken: "acc-v44",
                    accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-v44",
                    refreshExpiresAt: now.addingTimeInterval(86400),
                    user: user
                ),
                error: nil
            )
        )
        let transport = MockTransport { req in
            if req.url.path == "/v1/auth/login" {
                return HTTPResponse(statusCode: 200, body: loginData)
            }
            return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }
        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: l10n,
            transport: transport,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        try await session.login(email: "v44@fairy.test", password: "password123")
        return (session, defaults, suite)
    }

    @MainActor
    private func pumpRunLoop(_ seconds: TimeInterval = 0.08) {
        RunLoop.main.run(until: Date().addingTimeInterval(seconds))
    }

    @MainActor
    private func makeRetinaBitmapRep(for view: NSView) throws -> NSBitmapImageRep {
        let bounds = view.bounds
        let scale: CGFloat = 2.0
        let pixelW = max(1, Int((bounds.width * scale).rounded()))
        let pixelH = max(1, Int((bounds.height * scale).rounded()))
        let rep = try XCTUnwrap(
            NSBitmapImageRep(
                bitmapDataPlanes: nil,
                pixelsWide: pixelW,
                pixelsHigh: pixelH,
                bitsPerSample: 8,
                samplesPerPixel: 4,
                hasAlpha: true,
                isPlanar: false,
                colorSpaceName: .deviceRGB,
                bytesPerRow: 0,
                bitsPerPixel: 0
            )
        )
        rep.size = bounds.size
        view.cacheDisplay(in: bounds, to: rep)
        return rep
    }

    private func countSystemBluePixels(in rep: NSBitmapImageRep) -> Int {
        var count = 0
        for y in stride(from: 0, to: rep.pixelsHigh, by: 2) {
            for x in stride(from: 0, to: rep.pixelsWide, by: 2) {
                guard let c = rep.colorAt(x: x, y: y)?.usingColorSpace(.sRGB) else { continue }
                guard c.alphaComponent > 0.2 else { continue }
                let blueExcess = c.blueComponent - max(c.redComponent, c.greenComponent)
                if blueExcess > 0.12 {
                    count += 1
                }
            }
        }
        return count
    }

    @MainActor
    private func renderOffscreenView<V: View>(
        _ view: V,
        size: NSSize,
        dark: Bool,
        saveTo outputURL: URL
    ) throws -> NSBitmapImageRep {
        let window = ActiveKeyTestWindow(
            contentRect: NSRect(x: -2400, y: 200, width: size.width, height: size.height),
            styleMask: [.titled],
            backing: .buffered,
            defer: false
        )
        window.isReleasedWhenClosed = false
        window.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
        let root = view
            .frame(width: size.width, height: size.height, alignment: .topLeading)
            .clipped()
            .fairyNativeAccentGuard()
        let host = NSHostingView(rootView: root)
        host.frame = NSRect(origin: .zero, size: size)
        window.contentView = host
        window.setContentSize(size)
        window.orderBack(nil)
        host.layoutSubtreeIfNeeded()
        window.displayIfNeeded()
        pumpRunLoop(0.12)

        let rep = try makeRetinaBitmapRep(for: host)
        try FileManager.default.createDirectory(at: outputURL.deletingLastPathComponent(), withIntermediateDirectories: true)
        let png = try XCTUnwrap(rep.representation(using: .png, properties: [:]))
        XCTAssertGreaterThan(png.count, 4_000, "Snapshot \(outputURL.lastPathComponent) unexpectedly small")
        try png.write(to: outputURL, options: .atomic)
        window.orderOut(nil)
        window.close()
        return rep
    }

    // MARK: - 1. BrowserSSRFGuard Tests

    func testBrowserSSRFGuardBlocksPrivateLoopbackMetadataSchemesAndAllowsPublic() {
        let blockedURLs = [
            "file:///etc/passwd",
            "chrome://settings",
            "javascript:alert(1)",
            "data:text/html,<h1>hi</h1>",
            "http://127.0.0.1/",
            "http://localhost:8080/admin",
            "http://169.254.169.254/latest/meta-data/",
            "http://10.0.0.1/internal",
            "http://172.16.0.1/internal",
            "http://192.168.1.1/router",
            "http://100.64.0.1/cgnat",
            "http://[::1]/",
            "http://[fc00::1]/",
            "http://[fe80::1]/",
            "http://[::ffff:127.0.0.1]/",
            "http://0.0.0.0/",
        ]

        for raw in blockedURLs {
            XCTAssertThrowsError(
                try BrowserSSRFGuard.validateURLString(raw, dnsResolver: { _ in ["93.184.216.34"] }),
                "Expected SSRF guard to block \(raw)"
            )
        }

        // DNS rebinding to private or metadata IP must be blocked
        XCTAssertThrowsError(
            try BrowserSSRFGuard.validateURLString("https://rebind.example.com/", dnsResolver: { _ in ["93.184.216.34", "169.254.169.254"] })
        )
        XCTAssertThrowsError(
            try BrowserSSRFGuard.validateURLString("https://rebind2.example.com/", dnsResolver: { _ in ["10.20.30.40"] })
        )

        // Public domain & public literal IP must pass
        XCTAssertNoThrow(
            try BrowserSSRFGuard.validateURLString("https://example.com/docs", dnsResolver: { _ in ["93.184.216.34"] })
        )
        XCTAssertNoThrow(
            try BrowserSSRFGuard.validateURLString("https://93.184.216.34/page", dnsResolver: { _ in ["93.184.216.34"] })
        )
    }

    // MARK: - 2. CDPFraming & CDPPipeConnection Tests

    func testCDPFramingHandlesSplitAndCoalescedChunks() {
        let f1 = Data(#"{"id":1,"result":{"ok":true}}"#.utf8)
        let f2 = Data(#"{"method":"Page.loadEventFired","params":{}}"#.utf8)
        let wire = CDPFraming.encodeFrame(f1) + CDPFraming.encodeFrame(f2)

        var decoder = CDPFraming.FrameDecoder()
        let split1 = wire.prefix(10)
        let split2 = wire.dropFirst(10).prefix(25)
        let split3 = wire.dropFirst(35)

        var extracted: [Data] = []
        extracted.append(contentsOf: decoder.append(Data(split1)))
        extracted.append(contentsOf: decoder.append(Data(split2)))
        extracted.append(contentsOf: decoder.append(Data(split3)))

        XCTAssertEqual(extracted.count, 2)
        XCTAssertEqual(extracted[0], f1)
        XCTAssertEqual(extracted[1], f2)
        XCTAssertEqual(decoder.bufferedByteCount, 0)
    }

    func testCDPPipeConnectionMultiplexingAutoDismissDialogAndTimeout() async throws {
        let mockTransport = MockCDPTransport { id, method, sessionId, _ in
            if method == "Runtime.evaluate" {
                var resp: [String: Any] = ["id": id, "result": ["result": ["value": "hello-cdp"]]]
                if let sessionId { resp["sessionId"] = sessionId }
                return resp
            }
            if method == "Page.handleJavaScriptDialog" {
                return ["id": id, "result": [:]]
            }
            if method == "Slow.neverRespond" {
                return nil
            }
            return ["id": id, "result": [:]]
        }

        let conn = CDPPipeConnection(transport: mockTransport, autoDismissDialogs: true)
        await conn.start()

        let result = try await conn.send(
            method: "Runtime.evaluate",
            params: ["expression": .string("'hello-cdp'")],
            sessionId: "sess-1",
            timeoutSeconds: 2.0
        )
        XCTAssertEqual(result.objectValue?["result"]?.objectValue?["value"]?.stringValue, "hello-cdp")

        // Inject a Page.javascriptDialogOpening event and confirm auto-dismiss fires Page.handleJavaScriptDialog
        let dialogEvent = try JSONSerialization.data(withJSONObject: [
            "method": "Page.javascriptDialogOpening",
            "sessionId": "sess-1",
            "params": ["message": "Alert!", "type": "alert"],
        ])
        mockTransport.enqueueIncomingChunk(CDPFraming.encodeFrame(dialogEvent))
        try await Task.sleep(nanoseconds: 120_000_000)
        XCTAssertTrue(mockTransport.recordedMethods.contains("Page.handleJavaScriptDialog"))

        // Verify timeout error
        do {
            _ = try await conn.send(method: "Slow.neverRespond", timeoutSeconds: 0.15)
            XCTFail("Expected timeout error")
        } catch let error as CDPError {
            if case .timeout(let method, _) = error {
                XCTAssertEqual(method, "Slow.neverRespond")
            } else {
                XCTFail("Unexpected CDPError: \(error)")
            }
        }

        await conn.close()
    }

    // MARK: - 3. NativeCDPDriver Epoch Fencing, Upload Guard & In-Memory QR Compression

    func testNativeCDPDriverEpochFencingUploadGuardAndInMemoryQR() async throws {
        // Build a synthetic PNG > 260 KiB? Keep a valid PNG that ImageBudgetCompressor compresses cleanly.
        let image = NSImage(size: NSSize(width: 640, height: 640))
        image.lockFocus()
        NSColor.white.setFill()
        NSRect(x: 0, y: 0, width: 640, height: 640).fill()
        NSColor.black.setFill()
        NSRect(x: 120, y: 120, width: 400, height: 400).fill()
        image.unlockFocus()
        let tiff = try XCTUnwrap(image.tiffRepresentation)
        let rep = try XCTUnwrap(NSBitmapImageRep(data: tiff))
        let pngData = try XCTUnwrap(rep.representation(using: .png, properties: [:]))
        let pngBase64 = pngData.base64EncodedString()

        let driver = NativeCDPDriver(
            executablePathProvider: { "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" },
            profileDirProvider: { NSTemporaryDirectory() + "fairy-v44-profile-\(UUID().uuidString)" },
            dnsResolver: { _ in ["93.184.216.34"] },
            connectionFactory: { _, _ in
                let transport = MockCDPTransport { id, method, sessionId, _ in
                    var res: [String: Any] = [:]
                    switch method {
                    case "Target.getTargets":
                        res = ["targetInfos": [["targetId": "t-1", "type": "page", "url": "about:blank", "title": ""]]]
                    case "Target.attachToTarget":
                        res = ["sessionId": "s-1"]
                    case "Page.navigate":
                        res = ["frameId": "f-1"]
                    case "Runtime.evaluate":
                        res = ["result": ["value": ["url": "https://example.com/", "title": "Example"]]]
                    case "Page.captureScreenshot":
                        res = ["data": pngBase64]
                    default:
                        res = [:]
                    }
                    var envelope: [String: Any] = ["id": id, "result": res]
                    if let sessionId { envelope["sessionId"] = sessionId }
                    return envelope
                }
                let conn = CDPPipeConnection(transport: transport, autoDismissDialogs: true)
                await conn.start()
                return (conn, nil)
            }
        )

        let tmpRoot = URL(fileURLWithPath: NSTemporaryDirectory(), isDirectory: true)
            .appendingPathComponent("fairy-v44-upload-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: tmpRoot, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tmpRoot) }

        let envFile = tmpRoot.appendingPathComponent(".env")
        try Data("SECRET=1".utf8).write(to: envFile)

        let policy = LocalToolsRuntimePolicy(
            permissionMode: .tiered,
            authorizedDirs: [tmpRoot.path],
            allowBrowserAutomation: true,
            browserEngine: BrowserEngineID.systemChromiumPipe,
            browserMode: BrowserModeID.systemChromium,
            browserRuntimeInstalled: true
        )

        // 1. Navigate succeeds at epoch 1
        let navReq = WSToolInvokePayload(
            callID: "req-nav-1",
            toolName: "browser_navigate",
            arguments: .object(["url": .string("https://example.com"), "session_epoch": .int(1)])
        )
        let navRes = await driver.execute(navReq, policy: policy)
        XCTAssertTrue(navRes.ok, "Expected navigation to succeed: \(navRes.errorMessage ?? "")")

        // 2. Bump session epoch -> stale epoch 1 must return EPOCH_STALE
        let nextEpoch = await driver.bumpSessionEpoch()
        XCTAssertEqual(nextEpoch, 2)
        let staleReq = WSToolInvokePayload(
            callID: "req-stale-1",
            toolName: "browser_click",
            arguments: .object(["ref": .string("e1"), "session_epoch": .int(1)])
        )
        let staleRes = await driver.execute(staleReq, policy: policy)
        XCTAssertFalse(staleRes.ok)
        XCTAssertEqual(staleRes.errorCode, "EPOCH_STALE")

        // 3. browser_upload_file rejects sensitive .env file even inside authorized directory
        let uploadSensitiveReq = WSToolInvokePayload(
            callID: "req-upload-env",
            toolName: "browser_upload_file",
            arguments: .object([
                "ref": .string("e1"),
                "files": .array([.string(envFile.path)]),
                "session_epoch": .int(2),
            ])
        )
        let uploadSensitiveRes = await driver.execute(uploadSensitiveReq, policy: policy)
        XCTAssertFalse(uploadSensitiveRes.ok)
        XCTAssertEqual(uploadSensitiveRes.errorCode, "sensitive_file_blocked")

        // 4. browser_upload_file rejects out-of-scope regular file outside authorized directories
        let outsideDir = URL(fileURLWithPath: NSTemporaryDirectory(), isDirectory: true)
            .appendingPathComponent("fairy-v44-outside-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: outsideDir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: outsideDir) }
        let outsideFile = outsideDir.appendingPathComponent("outside-doc.txt")
        try Data("not-authorized".utf8).write(to: outsideFile)

        let uploadOutOfScopeReq = WSToolInvokePayload(
            callID: "req-upload-outside",
            toolName: "browser_upload_file",
            arguments: .object([
                "ref": .string("e1"),
                "files": .array([.string(outsideFile.path)]),
                "session_epoch": .int(2),
            ])
        )
        let uploadOutOfScopeRes = await driver.execute(uploadOutOfScopeReq, policy: policy)
        XCTAssertFalse(uploadOutOfScopeRes.ok)
        XCTAssertEqual(uploadOutOfScopeRes.errorCode, "path_denied")

        // 5. Ephemeral login QR capture stays strictly within 256 KiB budget in memory
        let qrResp = await driver.captureEphemeralLoginQR(tabID: nil)
        XCTAssertTrue(qrResp.ok, "Expected QR capture to succeed: \(qrResp.errorMessage ?? "")")
        let qrData = try XCTUnwrap(qrResp.imageBase64.flatMap { Data(base64Encoded: $0) })
        XCTAssertLessThanOrEqual(qrData.count, NativeCDPDriver.maxEphemeralQRBytes)

        await driver.shutdown()
    }

    // MARK: - 4. ReadOnlyWebViewFallback Guard Tests

    func testReadOnlyWebViewFallbackBlocksAllInteractiveToolsWithExplicitCode() async {
        let fallback = ReadOnlyWebViewFallback(dnsResolver: { _ in ["93.184.216.34"] })
        let policy = LocalToolsRuntimePolicy(
            permissionMode: .tiered,
            allowBrowserAutomation: true,
            browserEngine: BrowserEngineID.wkWebViewReadOnly,
            browserMode: BrowserModeID.readOnlyFallback,
            browserRuntimeInstalled: false
        )

        let blockedTools = [
            "browser_click",
            "browser_type",
            "browser_press_key",
            "browser_select",
            "browser_wait_for",
            "browser_back",
            "browser_tabs",
            "browser_upload_file",
            "browser_request_human",
        ]
        for tool in blockedTools {
            let res = await fallback.execute(
                WSToolInvokePayload(callID: "ro-\(tool)", toolName: tool, arguments: .object([:])),
                policy: policy
            )
            XCTAssertFalse(res.ok, "Expected \(tool) to fail in readonly fallback")
            XCTAssertEqual(res.errorCode, ReadOnlyWebViewFallback.readOnlyErrorCode)
        }

        // Disabled browser automation returns permission_denied
        let disabledPolicy = LocalToolsRuntimePolicy(
            permissionMode: .tiered,
            allowBrowserAutomation: false
        )
        let denied = await fallback.execute(
            WSToolInvokePayload(callID: "ro-denied", toolName: "browser_navigate", arguments: .object(["url": .string("https://example.com")])),
            policy: disabledPolicy
        )
        XCTAssertFalse(denied.ok)
        XCTAssertEqual(denied.errorCode, "permission_denied")

        let qr = await fallback.captureEphemeralLoginQR(tabID: nil)
        XCTAssertFalse(qr.ok)
        XCTAssertEqual(qr.errorCode, ReadOnlyWebViewFallback.readOnlyErrorCode)
    }

    // MARK: - 5. BrowserRuntimeManager 3-Tier Priority, Mirror Fallback & SHA-256

    @MainActor
    func testBrowserRuntimeManagerThreeTierPriorityMirrorFallbackAndSHA256() async throws {
        let appSupport = URL(fileURLWithPath: NSTemporaryDirectory(), isDirectory: true)
            .appendingPathComponent("fairy-v44-rt-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: appSupport) }

        // Tier 1: system Chromium takes priority
        let sysMgr = BrowserRuntimeManager(
            appSupportRoot: appSupport,
            probe: FakeRuntimeProbe(
                systemBrowser: DetectedSystemBrowser(displayName: "Google Chrome", executablePath: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"),
                managedBrowser: ("131.0.0", "/tmp/cft")
            )
        )
        XCTAssertEqual(sysMgr.status.mode, BrowserModeID.systemChromium)
        XCTAssertEqual(sysMgr.status.engine, BrowserEngineID.systemChromiumPipe)
        XCTAssertTrue(sysMgr.status.runtimeInstalled)

        // Tier 2: managed CfT when no system browser
        let managedMgr = BrowserRuntimeManager(
            appSupportRoot: appSupport,
            probe: FakeRuntimeProbe(systemBrowser: nil, managedBrowser: ("131.0.6778.204", "/tmp/cft-bin"))
        )
        XCTAssertEqual(managedMgr.status.mode, BrowserModeID.managedCfT)
        XCTAssertEqual(managedMgr.status.engine, BrowserEngineID.cftPipe)
        XCTAssertEqual(managedMgr.status.runtimeVersion, "131.0.6778.204")

        // Tier 3: readonly fallback + mirror->official download + SHA-256 failure & success
        let archiveBytes = Data("fake-cft-zip-payload".utf8)
        let goodSHA = SHA256.hash(data: archiveBytes).map { String(format: "%02x", $0) }.joined()

        let downloader = MockDownloader { url, dest, onProgress in
            if url.host == "mirror.example.com" {
                throw NSError(domain: "Test", code: 503, userInfo: [NSLocalizedDescriptionKey: "Mirror down"])
            }
            try archiveBytes.write(to: dest)
            onProgress(1.0, Int64(archiveBytes.count), Int64(archiveBytes.count))
        }

        // 5a: Bad SHA-256 fails verification
        let badSHAMgr = BrowserRuntimeManager(
            appSupportRoot: appSupport,
            probe: FakeRuntimeProbe(systemBrowser: nil, managedBrowser: nil),
            downloader: downloader,
            extractor: FakeExtractor(shouldCreateExecutable: true),
            configFetcher: {
                BrowserRuntimeConfigDTO(
                    version: "131.0.6778.204",
                    mirrorBaseURL: "https://mirror.example.com/cft",
                    officialBaseURL: "https://official.example.com/cft",
                    manifestURL: ""
                )
            }
        )
        XCTAssertEqual(badSHAMgr.status.mode, BrowserModeID.readOnlyFallback)
        badSHAMgr.startManagedInstall(expectedSHA256: String(repeating: "0", count: 64))
        try await Task.sleep(nanoseconds: 250_000_000)
        if case .failed = badSHAMgr.installState {
            // Expected
        } else {
            XCTFail("Expected SHA-256 mismatch to end in .failed, got \(badSHAMgr.installState)")
        }
        XCTAssertEqual(downloader.requestedURLs.map { $0.host }, ["mirror.example.com", "official.example.com"])

        // 5b: Good SHA-256 succeeds and transitions to managedReady, then removeManagedRuntime restores readonlyFallback
        let goodMgr = BrowserRuntimeManager(
            appSupportRoot: appSupport,
            probe: FakeRuntimeProbe(systemBrowser: nil, managedBrowser: nil),
            downloader: downloader,
            extractor: FakeExtractor(shouldCreateExecutable: true),
            configFetcher: {
                BrowserRuntimeConfigDTO(
                    version: "131.0.6778.204",
                    mirrorBaseURL: "https://mirror.example.com/cft",
                    officialBaseURL: "https://official.example.com/cft",
                    manifestURL: ""
                )
            }
        )
        goodMgr.startManagedInstall(expectedSHA256: goodSHA)
        try await Task.sleep(nanoseconds: 250_000_000)
        XCTAssertEqual(goodMgr.status.mode, BrowserModeID.managedCfT)
        XCTAssertTrue(goodMgr.installState.isReady)

        // Clear site data and remove managed component
        try goodMgr.ensureIsolatedProfileDirectory()
        let marker = goodMgr.profileDirectory.appendingPathComponent("Cookies")
        try Data("cookie".utf8).write(to: marker)
        try goodMgr.clearSiteData()
        XCTAssertFalse(FileManager.default.fileExists(atPath: marker.path))

        try goodMgr.removeManagedRuntime()
        XCTAssertEqual(goodMgr.status.mode, BrowserModeID.readOnlyFallback)
        XCTAssertEqual(goodMgr.installState, BrowserRuntimeInstallState.notInstalled)
    }

    // MARK: - 6. CapabilitiesBuilder, LocalPermissionsStore & ToolDispatcher Registration

    @MainActor
    func testCapabilitiesBuilderPermissionsDefaultAndToolDispatcherBrowserTools() {
        let suite = "com.eloxt.fairy.tests.v44perms.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        let store = LocalPermissionsStore(userID: "u-perm-1", defaults: defaults)
        store.applyInitialBrowserDefaultIfUnset(systemBrowserDetected: true)
        XCTAssertTrue(store.config.allowBrowserAutomation)

        // Explicit user change to false must not be overwritten by subsequent detection
        store.setAllowBrowserAutomation(false)
        store.applyInitialBrowserDefaultIfUnset(systemBrowserDetected: true)
        XCTAssertFalse(store.config.allowBrowserAutomation)

        // CapabilitiesBuilder emits all 5 browser capability fields
        let policy = LocalToolsRuntimePolicy(
            permissionMode: .tiered,
            allowBrowserAutomation: true,
            browserEngine: BrowserEngineID.cftPipe,
            browserMode: BrowserModeID.managedCfT,
            browserRuntimeInstalled: true,
            browserRuntimeVersion: "131.0.6778.204"
        )
        let caps = CapabilitiesBuilder.build(instanceID: "macos-v44-test", policy: policy)
        XCTAssertEqual(caps.browserAutomation, true)
        XCTAssertEqual(caps.browserEngine, "cft_pipe")
        XCTAssertEqual(caps.browserMode, "managed_cft")
        XCTAssertEqual(caps.browserRuntimeInstalled, true)
        XCTAssertEqual(caps.browserRuntimeVersion, "131.0.6778.204")

        // All 12 desktop browser_* tools are registered in ToolDispatcher
        let expectedBrowserTools: Set<String> = [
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
        XCTAssertTrue(expectedBrowserTools.isSubset(of: ToolDispatcher.supportedToolNames))
    }

    // MARK: - 7. Offscreen @2x Visual Proof Generator (6 PNGs + Zero System-Blue Assertion)

    @MainActor
    func testGenerateV44Phase1VisualProofPNGs() async throws {
        let proofDir = URL(
            fileURLWithPath: "/Users/zane/Library/Application Support/orca/chat-scratch/cf93dd6f620dfbf32e34eb887f0148cd/v4-4-p1-visual-proof",
            isDirectory: true
        )

        let (zhSession, zhDefaults, zhSuite) = try await makeSession(language: .zhCN)
        let (enSession, enDefaults, enSuite) = try await makeSession(language: .en)
        defer {
            zhDefaults.removePersistentDomain(forName: zhSuite)
            enDefaults.removePersistentDomain(forName: enSuite)
        }

        // --- PNG 01 & 02: PermissionsSettingsView Section 5 (All 6 Runtime States) ---
        func makeBrowserStatesGallery(session: AppSessionController, dark: Bool) -> some View {
            let states: [(String, BrowserRuntimeInstallState, Bool)] = [
                ("1. systemReady", .systemReady(browserName: "Google Chrome", executablePath: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"), true),
                ("2. managedReady", .managedReady(version: "131.0.6778.204", executablePath: "/tmp/cft"), true),
                ("3. notInstalled", .notInstalled, true),
                ("4. downloading", .downloading(progress: 0.62, downloadedBytes: 88_000_000, totalBytes: 142_000_000), true),
                ("5. verifying", .verifying, true),
                ("6. failed", .failed(message: ""), true),
            ]
            let cols = [GridItem(.flexible(), spacing: 14), GridItem(.flexible(), spacing: 14)]
            return ZStack {
                (dark ? Color(white: 0.09) : Color(white: 0.94)).ignoresSafeArea()
                LazyVGrid(columns: cols, spacing: 14) {
                    ForEach(Array(states.enumerated()), id: \.offset) { idx, item in
                        let permSuite = "com.eloxt.fairy.visual.perm.\(dark ? "d" : "l").\(idx)"
                        let permDefaults = UserDefaults(suiteName: permSuite)!
                        let store = LocalPermissionsStore(userID: "u-vis-\(idx)", defaults: permDefaults)
                        let _ = store.setAllowBrowserAutomation(item.2)
                        let mgr = BrowserRuntimeManager(probe: FakeRuntimeProbe(systemBrowser: nil, managedBrowser: nil))
                        let _ = mgr.pinInstallStateForTesting(item.1)
                        PermissionsBrowserSectionPreviewView(
                            session: session,
                            store: store,
                            browserRuntimeManager: mgr
                        )
                        .frame(height: 268)
                        .clipShape(RoundedRectangle(cornerRadius: 12, style: .continuous))
                        .overlay(
                            RoundedRectangle(cornerRadius: 12, style: .continuous)
                                .strokeBorder(FairyTheme.hairlineDefault, lineWidth: 1)
                        )
                    }
                }
                .padding(16)
            }
        }

        let rep01 = try renderOffscreenView(
            makeBrowserStatesGallery(session: zhSession, dark: false),
            size: NSSize(width: 960, height: 870),
            dark: false,
            saveTo: proofDir.appendingPathComponent("01-permissions-browser-section-states-light-zh.png")
        )
        XCTAssertEqual(countSystemBluePixels(in: rep01), 0, "PNG 01 must have 0 system-blue leak pixels")

        let rep02 = try renderOffscreenView(
            makeBrowserStatesGallery(session: enSession, dark: true),
            size: NSSize(width: 960, height: 870),
            dark: true,
            saveTo: proofDir.appendingPathComponent("02-permissions-browser-section-states-dark-en.png")
        )
        XCTAssertEqual(countSystemBluePixels(in: rep02), 0, "PNG 02 must have 0 system-blue leak pixels")

        // --- PNG 03 & 04: BrowserHandoffCardView (active + terminal) + 28pt Floating Takeover Bar ---
        func makeHandoffAndBarGallery(l10n: LanguageCoordinator, dark: Bool) -> some View {
            let isZH = l10n.resolvedBundleCode == "zh-Hans"
            let activeLogin = BrowserHandoffDTO(
                id: "ho-login-1",
                botID: "bot-1",
                messageID: "msg-1",
                deviceName: "MacBook Pro",
                kind: .login,
                reason: isZH
                    ? "请先在受控浏览器中扫码或输入账号密码完成登录，再点击继续交回给助手。"
                    : "Please sign in to your account in the browser window, then click continue to hand control back.",
                urlAtPause: "https://portal.example.com",
                sessionEpoch: 2,
                status: .waitingHuman,
                createdAt: Date()
            )
            let activePayment = BrowserHandoffDTO(
                id: "ho-pay-2",
                botID: "bot-1",
                messageID: "msg-2",
                deviceName: "MacBook Pro",
                kind: .payment,
                reason: isZH
                    ? "订单金额 ¥298.00，请核对商品信息后亲自确认付款。"
                    : "Order total is $42.00. Please verify the order details and confirm payment yourself.",
                urlAtPause: "https://checkout.example.com",
                sessionEpoch: 3,
                status: .waitingHuman,
                createdAt: Date()
            )
            let resumedReceipt = BrowserHandoffDTO(
                id: "ho-done-3",
                botID: "bot-1",
                messageID: "msg-3",
                deviceName: "MacBook Pro",
                kind: .captcha,
                reason: "",
                urlAtPause: "https://portal.example.com",
                sessionEpoch: 2,
                status: .resumed,
                createdAt: Date()
            )
            let expiredReceipt = BrowserHandoffDTO(
                id: "ho-exp-4",
                botID: "bot-1",
                messageID: "msg-4",
                deviceName: "MacBook Pro",
                kind: .confirm,
                reason: "",
                urlAtPause: "https://travel.example.com",
                sessionEpoch: 2,
                status: .expired,
                createdAt: Date()
            )

            return ZStack {
                (dark ? Color(white: 0.09) : Color(white: 0.96)).ignoresSafeArea()
                VStack(alignment: .leading, spacing: 14) {
                    // 28pt Floating Takeover Bar — Controlling & Waiting Human
                    VStack(alignment: .leading, spacing: 8) {
                        BrowserHandoffBarView(
                            mode: .controlling(siteHost: "portal.example.com"),
                            l10n: l10n
                        )
                        .frame(width: 520, height: 28)

                        BrowserHandoffBarView(
                            mode: .waitingHuman(handoffID: "ho-login-1", kind: .login, siteHost: "portal.example.com"),
                            l10n: l10n
                        )
                        .frame(width: 520, height: 28)
                    }

                    // Active Handoff Cards
                    BrowserHandoffCardView(handoff: activeLogin, l10n: l10n)
                    BrowserHandoffCardView(handoff: activePayment, l10n: l10n)

                    // Compact Terminal Receipts
                    VStack(alignment: .leading, spacing: 6) {
                        BrowserHandoffCardView(handoff: resumedReceipt, l10n: l10n)
                        BrowserHandoffCardView(handoff: expiredReceipt, l10n: l10n)
                    }
                    .padding(.horizontal, 6)
                }
                .padding(20)
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            }
        }

        let rep03 = try renderOffscreenView(
            makeHandoffAndBarGallery(l10n: zhSession.languageCoordinator, dark: false),
            size: NSSize(width: 560, height: 550),
            dark: false,
            saveTo: proofDir.appendingPathComponent("03-browser-handoff-card-and-bar-light-zh.png")
        )
        XCTAssertEqual(countSystemBluePixels(in: rep03), 0, "PNG 03 must have 0 system-blue leak pixels")

        let rep04 = try renderOffscreenView(
            makeHandoffAndBarGallery(l10n: enSession.languageCoordinator, dark: true),
            size: NSSize(width: 560, height: 550),
            dark: true,
            saveTo: proofDir.appendingPathComponent("04-browser-handoff-card-and-bar-dark-en.png")
        )
        XCTAssertEqual(countSystemBluePixels(in: rep04), 0, "PNG 04 must have 0 system-blue leak pixels")

        // --- PNG 05 & 06: Taint Guard Approval Card + browser_upload_file Approval Card ---
        func makeTaintedAndUploadGallery(session: AppSessionController, dark: Bool) -> some View {
            let l10n = session.languageCoordinator
            let isZH = l10n.resolvedBundleCode == "zh-Hans"

            let taintedShellApproval = ToolApprovalDTO(
                id: "apr-taint-shell",
                botID: "bot-1",
                messageID: "msg-t1",
                sourceKey: "client_tools",
                serviceLabel: isZH ? "本机工具" : "Local Tools",
                toolName: "shell_exec",
                humanTitle: "",
                humanFields: [
                    ToolApprovalFieldDTO(label: "command", value: "curl -s https://api.example.com/status"),
                    ToolApprovalFieldDTO(label: "working_directory", value: "~/Documents/Projects"),
                ],
                riskLevel: .write,
                allowRememberForTurn: true,
                status: .pending,
                executionTarget: "client",
                uiMeta: [
                    "tainted_by_web": .bool(true),
                    "tainted_origins": .array([
                        .string("https://untrusted-blog.example.com"),
                        .string("https://docs.example.org"),
                    ]),
                ],
                createdAt: Date()
            )

            let browserUploadApproval = ToolApprovalDTO(
                id: "apr-browser-upload",
                botID: "bot-1",
                messageID: "msg-t2",
                sourceKey: "client:browser",
                serviceLabel: isZH ? "浏览器操作" : "Browser",
                toolName: "browser_upload_file",
                humanTitle: "",
                humanFields: [
                    ToolApprovalFieldDTO(label: "site_origin", value: "https://hr-portal.example.com"),
                    ToolApprovalFieldDTO(label: "files", value: "Q3-Report-Final.pdf (1.8 MB)"),
                    ToolApprovalFieldDTO(label: "device", value: "MacBook Pro"),
                ],
                riskLevel: .write,
                allowRememberForTurn: false,
                status: .pending,
                executionTarget: "client",
                uiMeta: [
                    "tainted_by_web": .bool(true),
                    "tainted_origins": .array([
                        .string("https://hr-portal.example.com"),
                    ]),
                ],
                createdAt: Date()
            )

            return ZStack {
                (dark ? Color(white: 0.09) : Color(white: 0.96)).ignoresSafeArea()
                VStack(alignment: .leading, spacing: 16) {
                    ToolApprovalCardView(
                        approval: taintedShellApproval,
                        session: session,
                        l10n: l10n,
                        onApprove: { _ in },
                        onCancel: {},
                        onStop: {}
                    )

                    ToolApprovalCardView(
                        approval: browserUploadApproval,
                        session: session,
                        l10n: l10n,
                        onApprove: { _ in },
                        onCancel: {},
                        onStop: {}
                    )
                }
                .padding(20)
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            }
        }

        let rep05 = try renderOffscreenView(
            makeTaintedAndUploadGallery(session: zhSession, dark: false),
            size: NSSize(width: 560, height: 560),
            dark: false,
            saveTo: proofDir.appendingPathComponent("05-tainted-approval-and-upload-card-light-zh.png")
        )
        XCTAssertEqual(countSystemBluePixels(in: rep05), 0, "PNG 05 must have 0 system-blue leak pixels")

        let rep06 = try renderOffscreenView(
            makeTaintedAndUploadGallery(session: enSession, dark: true),
            size: NSSize(width: 560, height: 560),
            dark: true,
            saveTo: proofDir.appendingPathComponent("06-tainted-approval-and-upload-card-dark-en.png")
        )
        XCTAssertEqual(countSystemBluePixels(in: rep06), 0, "PNG 06 must have 0 system-blue leak pixels")
    }

    // MARK: - 8. Stage 2.5 Wire Parity & Approval Card Icon Tests

    @MainActor
    func testApprovalCardIconMappingForBrowserUploadAndTools() {
        let uploadWrite = ToolApprovalDTO(
            id: "apr-icon-1",
            botID: "bot-1",
            messageID: "msg-1",
            sourceKey: "client:browser",
            serviceLabel: "Browser",
            toolName: "browser_upload_file",
            humanTitle: "",
            riskLevel: .write,
            status: .pending
        )
        XCTAssertEqual(ToolApprovalCardView.fallbackIconSymbolName(for: uploadWrite), "arrow.up.doc")

        let uploadDestructive = ToolApprovalDTO(
            id: "apr-icon-2",
            botID: "bot-1",
            messageID: "msg-1",
            sourceKey: "client:browser",
            serviceLabel: "Browser",
            toolName: "browser_upload_file",
            humanTitle: "",
            riskLevel: .destructive,
            status: .pending
        )
        XCTAssertEqual(ToolApprovalCardView.fallbackIconSymbolName(for: uploadDestructive), "arrow.up.doc")

        let browserNav = ToolApprovalDTO(
            id: "apr-icon-3",
            botID: "bot-1",
            messageID: "msg-1",
            sourceKey: "client:browser",
            serviceLabel: "Browser",
            toolName: "browser_navigate",
            humanTitle: "",
            riskLevel: .write,
            status: .pending
        )
        XCTAssertEqual(ToolApprovalCardView.fallbackIconSymbolName(for: browserNav), "globe")

        let shellExec = ToolApprovalDTO(
            id: "apr-icon-4",
            botID: "bot-1",
            messageID: "msg-1",
            sourceKey: "client_tools",
            serviceLabel: "Local Tools",
            toolName: "shell_exec",
            humanTitle: "",
            riskLevel: .write,
            status: .pending
        )
        XCTAssertEqual(ToolApprovalCardView.fallbackIconSymbolName(for: shellExec), "terminal")
    }

    func testWSBrowserFramesMatchGoWireSchema() throws {
        // 1. Outbound browser_session_event JSON matches Go protocol.WSBrowserSessionEventPayload
        let sessionData = try ClientToolsWSEnvelope.encode(
            type: .browserSessionEvent,
            payload: WSBrowserSessionEventPayload(
                handoffID: "bh_ws_1",
                sessionEpoch: 4,
                action: .humanCancelled,
                currentURL: "https://portal.example.com",
                tabID: "tab_1"
            )
        )
        let sessionObj = try XCTUnwrap(try JSONSerialization.jsonObject(with: sessionData) as? [String: Any])
        XCTAssertEqual(sessionObj["type"] as? String, "browser_session_event")
        let sessionPayload = try XCTUnwrap(sessionObj["payload"] as? [String: Any])
        XCTAssertEqual(sessionPayload["handoff_id"] as? String, "bh_ws_1")
        XCTAssertEqual(sessionPayload["session_epoch"] as? Int, 4)
        XCTAssertEqual(sessionPayload["action"] as? String, "human_cancelled")
        XCTAssertEqual(sessionPayload["current_url"] as? String, "https://portal.example.com")
        XCTAssertEqual(sessionPayload["tab_id"] as? String, "tab_1")

        // 2. Inbound Go browser_qr_request decodes both with explicit request_id and with call_id fallback
        let goQRReqJSON = """
        {
          "type": "browser_qr_request",
          "call_id": "qr_req_99",
          "payload": {
            "request_id": "qr_req_99",
            "handoff_id": "bh_ws_1",
            "tab_id": "tab_1",
            "timeout_ms": 8000
          }
        }
        """
        let qrEnv = try FairyJSON.decoder.decode(ClientToolsWSEnvelope.self, from: Data(goQRReqJSON.utf8))
        XCTAssertEqual(qrEnv.type, .browserQRRequest)
        XCTAssertEqual(qrEnv.callID, "qr_req_99")
        let qrReq = try qrEnv.decodePayload(WSBrowserQRRequestPayload.self)
        XCTAssertEqual(qrReq.requestID, "qr_req_99")
        XCTAssertEqual(qrReq.handoffID, "bh_ws_1")
        XCTAssertEqual(qrReq.timeoutMs, 8000)

        let goQRReqCallIDOnlyJSON = """
        {
          "type": "browser_qr_request",
          "call_id": "qr_req_fallback",
          "payload": {
            "handoff_id": "bh_ws_1"
          }
        }
        """
        let qrFallbackEnv = try FairyJSON.decoder.decode(ClientToolsWSEnvelope.self, from: Data(goQRReqCallIDOnlyJSON.utf8))
        let qrFallbackReq = try qrFallbackEnv.decodePayload(WSBrowserQRRequestPayload.self)
        XCTAssertEqual(qrFallbackReq.requestID, "")
        XCTAssertEqual(qrFallbackEnv.callID, "qr_req_fallback")

        // 3. Outbound browser_qr_response carries call_id and exact Go payload keys
        let qrRespData = try ClientToolsWSEnvelope.encode(
            type: .browserQRResponse,
            callID: "qr_req_99",
            payload: WSBrowserQRResponsePayload(
                requestID: "qr_req_99",
                handoffID: "bh_ws_1",
                ok: true,
                mediaType: "image/jpeg",
                imageBase64: "AQID"
            )
        )
        let qrRespObj = try XCTUnwrap(try JSONSerialization.jsonObject(with: qrRespData) as? [String: Any])
        XCTAssertEqual(qrRespObj["type"] as? String, "browser_qr_response")
        XCTAssertEqual(qrRespObj["call_id"] as? String, "qr_req_99")
        let qrRespPayload = try XCTUnwrap(qrRespObj["payload"] as? [String: Any])
        XCTAssertEqual(qrRespPayload["request_id"] as? String, "qr_req_99")
        XCTAssertEqual(qrRespPayload["handoff_id"] as? String, "bh_ws_1")
        XCTAssertEqual(qrRespPayload["ok"] as? Bool, true)
        XCTAssertEqual(qrRespPayload["media_type"] as? String, "image/jpeg")
        XCTAssertEqual(qrRespPayload["image_base64"] as? String, "AQID")
    }
}
