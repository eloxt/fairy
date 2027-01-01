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
            "https://user:pass@example.com/",
            "https://alice@example.com/path",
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
            "http://[fec0::1]/",
            "http://[::ffff:127.0.0.1]/",
            "http://[::127.0.0.1]/",
            "http://[64:ff9b::127.0.0.1]/",
            "http://[64:ff9b:1::10.0.0.1]/",
            "http://[2002:7f00:0001::1]/",
            "http://[2001::1]/",
            "http://[ff02::1]/",
            "http://0.0.0.0/",
        ]

        for raw in blockedURLs {
            XCTAssertThrowsError(
                try BrowserSSRFGuard.validateURLString(raw, dnsResolver: { _ in ["93.184.216.34"] }),
                "Expected SSRF guard to block \(raw)"
            )
        }

        // Embedded credentials must emit forbidden_credentials specifically
        do {
            _ = try BrowserSSRFGuard.validateURLString("https://admin:secret@example.com/", dnsResolver: { _ in ["93.184.216.34"] })
            XCTFail("Expected embedded credentials to be rejected")
        } catch let err as BrowserSSRFError {
            XCTAssertEqual(err.errorCode, "forbidden_credentials")
        } catch {
            XCTFail("Unexpected error: \(error)")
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

    // MARK: - 2. CDPFraming, CDPPipeConnection & POSIXPipeProcess Tests

    func testCDPFramingHandlesSplitAndCoalescedChunksAndEnforcesMaxFrameCap() throws {
        let f1 = Data(#"{"id":1,"result":{"ok":true}}"#.utf8)
        let f2 = Data(#"{"method":"Page.loadEventFired","params":{}}"#.utf8)
        let wire = CDPFraming.encodeFrame(f1) + CDPFraming.encodeFrame(f2)

        var decoder = CDPFraming.FrameDecoder()
        let split1 = wire.prefix(10)
        let split2 = wire.dropFirst(10).prefix(25)
        let split3 = wire.dropFirst(35)

        var extracted: [Data] = []
        extracted.append(contentsOf: try decoder.append(Data(split1)))
        extracted.append(contentsOf: try decoder.append(Data(split2)))
        extracted.append(contentsOf: try decoder.append(Data(split3)))

        XCTAssertEqual(extracted.count, 2)
        XCTAssertEqual(extracted[0], f1)
        XCTAssertEqual(extracted[1], f2)
        XCTAssertEqual(decoder.bufferedByteCount, 0)

        // Unterminated oversized frame must fail with CDPError.frameTooLarge
        var cappedDecoder = CDPFraming.FrameDecoder(maxFrameBytes: 64)
        XCTAssertThrowsError(try cappedDecoder.append(Data(repeating: 0x41, count: 65))) { error in
            guard case CDPError.frameTooLarge(let limit) = error else {
                XCTFail("Expected frameTooLarge, got \(error)")
                return
            }
            XCTAssertEqual(limit, 64)
        }
    }

    func testPOSIXPipeProcessFD34RoundTripAndConcurrentTerminationSafety() async throws {
        // Spawn /bin/sh reading from FD 3 and echoing to FD 4, verifying FD 3/4 wiring and clean reaping.
        let proc = try POSIXPipeProcess(
            executablePath: "/bin/sh",
            arguments: ["-c", "dd bs=1 count=5 <&3 >&4 2>/dev/null; sleep 10"]
        )
        try proc.writeAll(Data("hello".utf8))
        var received = Data()
        while received.count < 5 {
            let chunk = try proc.readChunk()
            if chunk.isEmpty { break }
            received.append(chunk)
        }
        XCTAssertEqual(String(data: received, encoding: .utf8), "hello")

        // Start a concurrent blocked reader and immediately terminate the process group cleanly
        let readerTask = Task.detached {
            try? proc.readChunk()
        }
        try await Task.sleep(nanoseconds: 30_000_000)
        proc.terminateProcessGroupSynchronously(gracePeriod: 0.2)
        _ = await readerTask.value
        XCTAssertFalse(proc.isRunning)
    }

    func testBrowserAXSnapshotBuilderRedactsProtectedFields() {
        let axResult: JSONValue = .object([
            "nodes": .array([
                .object([
                    "nodeId": .string("n1"),
                    "backendDOMNodeId": .int(101),
                    "role": .object(["value": .string("textbox")]),
                    "name": .object(["value": .string("Password")]),
                    "value": .object(["value": .string("SuperSecret123!")]),
                    "properties": .array([
                        .object([
                            "name": .string("protected"),
                            "value": .object(["value": .bool(true)]),
                        ]),
                    ]),
                ]),
                .object([
                    "nodeId": .string("n2"),
                    "backendDOMNodeId": .int(102),
                    "role": .object(["value": .string("textbox")]),
                    "name": .object(["value": .string("Username")]),
                    "value": .object(["value": .string("alice@example.com")]),
                ]),
            ]),
        ])

        let nodes = BrowserAXSnapshotBuilder.parseCDPAXTree(axResult)
        let built = BrowserAXSnapshotBuilder.build(nodes: nodes)
        XCTAssertFalse(built.tree.contains("SuperSecret123!"))
        XCTAssertTrue(built.tree.contains("[redacted]"))
        XCTAssertTrue(built.tree.contains("alice@example.com"))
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
                    case "Page.getFrameTree":
                        res = ["frameTree": ["frame": ["url": "https://example.com/"]]]
                    case "Target.getTargetInfo":
                        res = ["targetInfo": ["targetId": "t-1", "url": "https://example.com/"]]
                    case "Runtime.evaluate":
                        res = ["result": ["value": ["url": "https://example.com/", "title": "Example"]]]
                    case "Accessibility.getFullAXTree":
                        res = [
                            "nodes": [
                                [
                                    "nodeId": "1",
                                    "role": ["value": "button"],
                                    "name": ["value": "Choose File"],
                                    "backendDOMNodeId": 101,
                                ]
                            ]
                        ]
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

        // 2. Bump session epoch -> stale epoch 1 AND omitted session_epoch must return EPOCH_STALE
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

        let omittedEpochReq = WSToolInvokePayload(
            callID: "req-stale-nil",
            toolName: "browser_click",
            arguments: .object(["ref": .string("e1")])
        )
        let omittedEpochRes = await driver.execute(omittedEpochReq, policy: policy)
        XCTAssertFalse(omittedEpochRes.ok)
        XCTAssertEqual(omittedEpochRes.errorCode, "EPOCH_STALE")

        // 2b. browser_upload_file unconditionally requires non-empty approval_id even in allow_all mode,
        //     and strictly blocks replay of a consumed approval_id.
        let allowAllPolicy = LocalToolsRuntimePolicy(
            permissionMode: .allowAll,
            allowBrowserAutomation: true,
            browserEngine: BrowserEngineID.systemChromiumPipe,
            browserMode: BrowserModeID.systemChromium,
            browserRuntimeInstalled: true
        )
        let regularFileForApproval = tmpRoot.appendingPathComponent("approved-upload.pdf")
        try Data("approved-pdf-data".utf8).write(to: regularFileForApproval)

        let missingApprovalRes = await driver.execute(
            WSToolInvokePayload(
                callID: "req-upload-missing-approval",
                toolName: "browser_upload_file",
                arguments: .object([
                    "ref": .string("e1"),
                    "files": .array([.string(regularFileForApproval.path)]),
                    "site_origin": .string("https://example.com"),
                    "session_epoch": .int(2),
                ])
            ),
            policy: allowAllPolicy
        )
        XCTAssertFalse(missingApprovalRes.ok)
        XCTAssertEqual(missingApprovalRes.errorCode, "approval_required")

        let blankApprovalRes = await driver.execute(
            WSToolInvokePayload(
                callID: "req-upload-blank-approval",
                approvalID: "   ",
                toolName: "browser_upload_file",
                arguments: .object([
                    "ref": .string("e1"),
                    "files": .array([.string(regularFileForApproval.path)]),
                    "site_origin": .string("https://example.com"),
                    "session_epoch": .int(2),
                ])
            ),
            policy: allowAllPolicy
        )
        XCTAssertFalse(blankApprovalRes.ok)
        XCTAssertEqual(blankApprovalRes.errorCode, "approval_required")

        // Populate tab refMap["e1"] via snapshot at epoch 2 so the single-use approved upload reaches DOM.setFileInputFiles.
        let snapRes = await driver.execute(
            WSToolInvokePayload(
                callID: "req-snap-for-upload",
                toolName: "browser_snapshot",
                arguments: .object(["session_epoch": .int(2)])
            ),
            policy: allowAllPolicy
        )
        XCTAssertTrue(snapRes.ok, "Expected snapshot before upload to succeed: \(snapRes.errorMessage ?? "")")

        let firstApprovedRes = await driver.execute(
            WSToolInvokePayload(
                callID: "req-upload-approved-once",
                approvalID: "apr-upload-single-use-1",
                toolName: "browser_upload_file",
                arguments: .object([
                    "ref": .string("e1"),
                    "files": .array([.string(regularFileForApproval.path)]),
                    "site_origin": .string("https://example.com"),
                    "session_epoch": .int(2),
                ])
            ),
            policy: allowAllPolicy
        )
        XCTAssertTrue(firstApprovedRes.ok, "Expected single-use approved upload to succeed: \(firstApprovedRes.errorMessage ?? "")")

        let replayedApprovalRes = await driver.execute(
            WSToolInvokePayload(
                callID: "req-upload-replayed",
                approvalID: "apr-upload-single-use-1",
                toolName: "browser_upload_file",
                arguments: .object([
                    "ref": .string("e1"),
                    "files": .array([.string(regularFileForApproval.path)]),
                    "site_origin": .string("https://example.com"),
                    "session_epoch": .int(2),
                ])
            ),
            policy: allowAllPolicy
        )
        XCTAssertFalse(replayedApprovalRes.ok)
        XCTAssertEqual(replayedApprovalRes.errorCode, "approval_replayed")

        // 3. browser_upload_file rejects omitted site_origin (mandatory origin binding)
        let regularFileForOrigin = tmpRoot.appendingPathComponent("origin-check.pdf")
        try Data("pdf-data".utf8).write(to: regularFileForOrigin)
        let missingOriginRes = await driver.execute(
            WSToolInvokePayload(
                callID: "req-upload-no-origin",
                approvalID: "apr-upload-no-origin",
                toolName: "browser_upload_file",
                arguments: .object([
                    "ref": .string("e1"),
                    "files": .array([.string(regularFileForOrigin.path)]),
                    "session_epoch": .int(2),
                ])
            ),
            policy: policy
        )
        XCTAssertFalse(missingOriginRes.ok)
        XCTAssertEqual(missingOriginRes.errorCode, "origin_mismatch")

        // 3b. browser_upload_file rejects sensitive .env file even inside authorized directory
        let uploadSensitiveReq = WSToolInvokePayload(
            callID: "req-upload-env",
            approvalID: "apr-upload-env",
            toolName: "browser_upload_file",
            arguments: .object([
                "ref": .string("e1"),
                "files": .array([.string(envFile.path)]),
                "site_origin": .string("https://example.com"),
                "session_epoch": .int(2),
            ])
        )
        let uploadSensitiveRes = await driver.execute(uploadSensitiveReq, policy: policy)
        XCTAssertFalse(uploadSensitiveRes.ok)
        XCTAssertEqual(uploadSensitiveRes.errorCode, "sensitive_file_blocked")

        // 4. browser_upload_file rejects symlink escaping into sensitive file (.env) and ~otheruser paths
        let symlinkToEnv = tmpRoot.appendingPathComponent("innocent-resume.pdf")
        try FileManager.default.createSymbolicLink(at: symlinkToEnv, withDestinationURL: envFile)

        let uploadSymlinkSensitiveReq = WSToolInvokePayload(
            callID: "req-upload-symlink-sensitive",
            approvalID: "apr-upload-symlink-sensitive",
            toolName: "browser_upload_file",
            arguments: .object([
                "ref": .string("e1"),
                "files": .array([.string(symlinkToEnv.path)]),
                "site_origin": .string("https://example.com"),
                "session_epoch": .int(2),
            ])
        )
        let uploadSymlinkSensitiveRes = await driver.execute(uploadSymlinkSensitiveReq, policy: policy)
        XCTAssertFalse(uploadSymlinkSensitiveRes.ok)
        XCTAssertEqual(uploadSymlinkSensitiveRes.errorCode, "sensitive_file_blocked")

        let otherUserTildeRes = await driver.execute(
            WSToolInvokePayload(
                callID: "req-upload-otheruser",
                approvalID: "apr-upload-otheruser",
                toolName: "browser_upload_file",
                arguments: .object([
                    "ref": .string("e1"),
                    "files": .array([.string("~otheruser/secret.txt")]),
                    "site_origin": .string("https://example.com"),
                    "session_epoch": .int(2),
                ])
            ),
            policy: policy
        )
        XCTAssertFalse(otherUserTildeRes.ok)
        XCTAssertEqual(otherUserTildeRes.errorCode, "invalid_path")

        // 5. Ephemeral login QR capture stays strictly within 256 KiB budget in memory
        let qrResp = await driver.captureEphemeralLoginQR(tabID: nil)
        XCTAssertTrue(qrResp.ok, "Expected QR capture to succeed: \(qrResp.errorMessage ?? "")")
        let qrData = try XCTUnwrap(qrResp.imageBase64.flatMap { Data(base64Encoded: $0) })
        XCTAssertLessThanOrEqual(qrData.count, NativeCDPDriver.maxEphemeralQRBytes)

        // 6. browser_upload_file rejects named pipe (FIFO / non-regular file)
        let fifoPath = tmpRoot.appendingPathComponent("sneaky.fifo").path
        XCTAssertEqual(mkfifo(fifoPath, 0o600), 0)
        let fifoRes = await driver.execute(
            WSToolInvokePayload(
                callID: "req-upload-fifo",
                approvalID: "apr-upload-fifo",
                toolName: "browser_upload_file",
                arguments: .object([
                    "ref": .string("e1"),
                    "files": .array([.string(fifoPath)]),
                    "site_origin": .string("https://example.com"),
                    "session_epoch": .int(2),
                ])
            ),
            policy: policy
        )
        XCTAssertFalse(fifoRes.ok)
        XCTAssertEqual(fifoRes.errorCode, "invalid_path")

        // 7. browser_upload_file rejects site_origin mismatch against live tab origin
        let regularFile = tmpRoot.appendingPathComponent("report.pdf")
        try Data("pdf-data".utf8).write(to: regularFile)
        let mismatchRes = await driver.execute(
            WSToolInvokePayload(
                callID: "req-upload-origin",
                approvalID: "apr-upload-origin",
                toolName: "browser_upload_file",
                arguments: .object([
                    "ref": .string("e1"),
                    "files": .array([.string(regularFile.path)]),
                    "site_origin": .string("https://other-site.example.com"),
                    "session_epoch": .int(2),
                ])
            ),
            policy: policy
        )
        XCTAssertFalse(mismatchRes.ok)
        XCTAssertEqual(mismatchRes.errorCode, "origin_mismatch")

        // 8. FileSecurity blocks browser profile directories
        XCTAssertTrue(FileSecurity.checkSensitivePath("/Users/tester/Library/Application Support/Google/Chrome/Default/Cookies").blocked)
        XCTAssertTrue(FileSecurity.checkSensitivePath("/Users/tester/Library/Application Support/Fairy/browser-profile/Cookies").blocked)

        await driver.shutdown()

        // 9. captureEphemeralLoginQR refuses cold browser launch when no active session exists
        let coldDriver = NativeCDPDriver(
            executablePathProvider: { "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" },
            profileDirProvider: { NSTemporaryDirectory() + "fairy-v44-cold-\(UUID().uuidString)" },
            connectionFactory: { _, _ in
                XCTFail("captureEphemeralLoginQR must never cold-launch a browser")
                throw CDPError.closed
            }
        )
        let coldQR = await coldDriver.captureEphemeralLoginQR(tabID: nil)
        XCTAssertFalse(coldQR.ok)
        XCTAssertEqual(coldQR.errorCode, "no_active_session")
    }

    func testNativeCDPDriverFetchRequestPausedBlocksSSRFAndTypeBlocksPassword() async throws {
        let transportBox = OSAllocatedUnfairLock<MockCDPTransport?>(initialState: nil)
        let driver = NativeCDPDriver(
            executablePathProvider: { "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" },
            profileDirProvider: { NSTemporaryDirectory() + "fairy-v44-ssrf-\(UUID().uuidString)" },
            dnsResolver: { host in
                if host == "example.com" { return ["93.184.216.34"] }
                return ["169.254.169.254"]
            },
            connectionFactory: { _, _ in
                let transport = MockCDPTransport { id, method, sessionId, params in
                    var res: [String: Any] = [:]
                    switch method {
                    case "Target.getTargets":
                        res = ["targetInfos": [["targetId": "t-1", "type": "page", "url": "https://example.com/", "title": "Login"]]]
                    case "Target.attachToTarget":
                        res = ["sessionId": "s-1"]
                    case "Accessibility.getFullAXTree":
                        res = [
                            "nodes": [
                                [
                                    "nodeId": "n-pw",
                                    "backendDOMNodeId": 77,
                                    "role": ["value": "textbox"],
                                    "name": ["value": "Password"],
                                ],
                            ],
                        ]
                    case "DOM.resolveNode":
                        res = ["object": ["objectId": "obj-pw"]]
                    case "Runtime.callFunctionOn":
                        let fn = params["functionDeclaration"]?.stringValue ?? ""
                        if fn.contains("autocomplete") {
                            res = ["result": ["value": "password"]]
                        } else {
                            res = ["result": ["value": true]]
                        }
                    case "Runtime.evaluate":
                        res = ["result": ["value": ["url": "https://example.com/login", "title": "Login"]]]
                    default:
                        res = [:]
                    }
                    var env: [String: Any] = ["id": id, "result": res]
                    if let sessionId { env["sessionId"] = sessionId }
                    return env
                }
                transportBox.withLock { $0 = transport }
                let conn = CDPPipeConnection(transport: transport, autoDismissDialogs: true)
                await conn.start()
                return (conn, nil)
            }
        )

        let policy = LocalToolsRuntimePolicy(
            permissionMode: .tiered,
            allowBrowserAutomation: true,
            browserEngine: BrowserEngineID.systemChromiumPipe,
            browserMode: BrowserModeID.systemChromium,
            browserRuntimeInstalled: false
        )

        // Snapshot populates ref e1 -> backendDOMNodeId 77
        let snapRes = await driver.execute(
            WSToolInvokePayload(callID: "snap-pw", toolName: "browser_snapshot", arguments: .object([:])),
            policy: policy
        )
        XCTAssertTrue(snapRes.ok, "Expected snapshot to succeed: \(snapRes.errorMessage ?? "")")

        // Verify Fetch.enable was registered on target attach
        let transport = try XCTUnwrap(transportBox.withLock { $0 })
        XCTAssertTrue(transport.recordedMethods.contains("Fetch.enable"))

        // Inject Fetch.requestPaused for metadata IP -> must respond with Fetch.failRequest (no deadlock)
        let pausedBlocked = try JSONSerialization.data(withJSONObject: [
            "method": "Fetch.requestPaused",
            "sessionId": "s-1",
            "params": [
                "requestId": "req-ssrf-1",
                "request": ["url": "http://169.254.169.254/latest/meta-data/"],
            ],
        ])
        transport.enqueueIncomingChunk(CDPFraming.encodeFrame(pausedBlocked))

        // Inject Fetch.requestPaused for public URL -> must respond with Fetch.continueRequest
        let pausedAllowed = try JSONSerialization.data(withJSONObject: [
            "method": "Fetch.requestPaused",
            "sessionId": "s-1",
            "params": [
                "requestId": "req-ok-1",
                "request": ["url": "https://example.com/api"],
            ],
        ])
        transport.enqueueIncomingChunk(CDPFraming.encodeFrame(pausedAllowed))
        try await Task.sleep(nanoseconds: 150_000_000)

        XCTAssertTrue(transport.recordedMethods.contains("Fetch.failRequest"))
        XCTAssertTrue(transport.recordedMethods.contains("Fetch.continueRequest"))

        // browser_type into password field must be blocked with sensitive_input_requires_human
        let typeRes = await driver.execute(
            WSToolInvokePayload(
                callID: "type-pw",
                toolName: "browser_type",
                arguments: .object(["ref": .string("e1"), "text": .string("hunter2")])
            ),
            policy: policy
        )
        XCTAssertFalse(typeRes.ok)
        XCTAssertEqual(typeRes.errorCode, "sensitive_input_requires_human")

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

        // Epoch fencing in ReadOnlyWebViewFallback
        let bumped = await fallback.bumpSessionEpoch()
        XCTAssertEqual(bumped, 2)
        let staleNav = await fallback.execute(
            WSToolInvokePayload(
                callID: "ro-stale",
                toolName: "browser_navigate",
                arguments: .object(["url": .string("https://example.com"), "session_epoch": .int(1)])
            ),
            policy: policy
        )
        XCTAssertFalse(staleNav.ok)
        XCTAssertEqual(staleNav.errorCode, "EPOCH_STALE")

        // Main-frame AND iframe SSRF navigation policy both reject private/metadata URLs
        let allowPublicMain = await fallback.evaluateNavigationPolicyForTesting(
            url: URL(string: "https://example.com/page"),
            isMainFrame: true
        )
        let allowPublicIframe = await fallback.evaluateNavigationPolicyForTesting(
            url: URL(string: "https://example.com/embed"),
            isMainFrame: false
        )
        let allowPrivateMain = await fallback.evaluateNavigationPolicyForTesting(
            url: URL(string: "http://169.254.169.254/latest/meta-data/"),
            isMainFrame: true
        )
        let allowPrivateIframe = await fallback.evaluateNavigationPolicyForTesting(
            url: URL(string: "http://127.0.0.1:8080/internal"),
            isMainFrame: false
        )
        XCTAssertTrue(allowPublicMain)
        XCTAssertTrue(allowPublicIframe)
        XCTAssertFalse(allowPrivateMain)
        XCTAssertFalse(allowPrivateIframe)
    }

    // MARK: - 5. BrowserRuntimeManager 3-Tier Priority, Mirror Fallback & SHA-256

    @MainActor
    func testBrowserRuntimeManagerThreeTierPriorityMirrorFallbackAndSHA256() async throws {
        let appSupport = URL(fileURLWithPath: NSTemporaryDirectory(), isDirectory: true)
            .appendingPathComponent("fairy-v44-rt-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: appSupport) }

        // Tier 1: system Chromium takes priority; runtimeInstalled is false because managed CfT is not active
        let sysMgr = BrowserRuntimeManager(
            appSupportRoot: appSupport,
            probe: FakeRuntimeProbe(
                systemBrowser: DetectedSystemBrowser(displayName: "Google Chrome", executablePath: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"),
                managedBrowser: ("131.0.0", "/tmp/cft")
            )
        )
        XCTAssertEqual(sysMgr.status.mode, BrowserModeID.systemChromium)
        XCTAssertEqual(sysMgr.status.engine, BrowserEngineID.systemChromiumPipe)
        XCTAssertFalse(sysMgr.status.runtimeInstalled)

        // Tier 2: managed CfT when no system browser
        let managedMgr = BrowserRuntimeManager(
            appSupportRoot: appSupport,
            probe: FakeRuntimeProbe(systemBrowser: nil, managedBrowser: ("131.0.6778.204", "/tmp/cft-bin"))
        )
        XCTAssertEqual(managedMgr.status.mode, BrowserModeID.managedCfT)
        XCTAssertEqual(managedMgr.status.engine, BrowserEngineID.cftPipe)
        XCTAssertTrue(managedMgr.status.runtimeInstalled)
        XCTAssertEqual(managedMgr.status.runtimeVersion, "131.0.6778.204")

        // Tier 3: readonly fallback + mirror->official download + SHA-256 failure & success
        // Build a tiny valid ZIP archive (stored entry) so validateZipArchiveForExtraction passes
        let zipRoot = appSupport.appendingPathComponent("zip-src", isDirectory: true)
        try FileManager.default.createDirectory(at: zipRoot, withIntermediateDirectories: true)
        try Data("ok".utf8).write(to: zipRoot.appendingPathComponent("readme.txt"))
        let sampleZipURL = appSupport.appendingPathComponent("sample-cft.zip")
        let zipProc = Process()
        zipProc.executableURL = URL(fileURLWithPath: "/usr/bin/ditto")
        zipProc.arguments = ["-c", "-k", "--keepParent", zipRoot.path, sampleZipURL.path]
        try zipProc.run()
        zipProc.waitUntilExit()
        XCTAssertEqual(zipProc.terminationStatus, 0)
        let archiveBytes = try Data(contentsOf: sampleZipURL)
        let goodSHA = SHA256.hash(data: archiveBytes).map { String(format: "%02x", $0) }.joined()

        let downloader = MockDownloader { url, dest, onProgress in
            if url.host == "mirror.example.com" {
                throw NSError(domain: "Test", code: 503, userInfo: [NSLocalizedDescriptionKey: "Mirror down"])
            }
            try archiveBytes.write(to: dest)
            onProgress(1.0, Int64(archiveBytes.count), Int64(archiveBytes.count))
        }

        // 5a: Missing SHA-256 (neither arg nor config) must fail closed
        let missingSHAMgr = BrowserRuntimeManager(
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
        missingSHAMgr.startManagedInstall(expectedSHA256: nil)
        try await Task.sleep(nanoseconds: 250_000_000)
        if case .failed = missingSHAMgr.installState {
            // Expected fail-closed
        } else {
            XCTFail("Expected missing SHA-256 to fail closed, got \(missingSHAMgr.installState)")
        }

        // 5b: Bad SHA-256 fails verification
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

        // 5c: Config-supplied sha256MacArm64 succeeds without explicit expectedSHA256 arg, then stop-first cleanup works
        var beforeStopCalls = 0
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
                    manifestURL: "",
                    sha256MacArm64: goodSHA,
                    sha256MacX64: goodSHA
                )
            }
        )
        goodMgr.onBeforeStopBrowser = { beforeStopCalls += 1 }
        goodMgr.startManagedInstall()
        try await Task.sleep(nanoseconds: 250_000_000)
        XCTAssertEqual(goodMgr.status.mode, BrowserModeID.managedCfT)
        XCTAssertTrue(goodMgr.installState.isReady)
        XCTAssertGreaterThan(goodMgr.managedRuntimeDiskUsageBytes(), 0)

        // Clear site data and remove managed component via stop-first hooks
        try goodMgr.ensureIsolatedProfileDirectory()
        let marker = goodMgr.profileDirectory.appendingPathComponent("Cookies")
        try Data("cookie".utf8).write(to: marker)
        try await goodMgr.stopBrowserAndClearSiteData()
        XCTAssertFalse(FileManager.default.fileExists(atPath: marker.path))
        XCTAssertEqual(beforeStopCalls, 1)

        try await goodMgr.stopBrowserAndRemoveManagedRuntime()
        XCTAssertEqual(beforeStopCalls, 2)
        XCTAssertEqual(goodMgr.status.mode, BrowserModeID.readOnlyFallback)
        XCTAssertEqual(goodMgr.installState, BrowserRuntimeInstallState.notInstalled)
    }

    func testBrowserRuntimeSecurityValidationsZipSlipNumericVersionAndVivaldi() throws {
        // Numeric version sorting: 135.0.10.0 > 135.0.2.0
        XCTAssertGreaterThan(
            DefaultBrowserRuntimeFileSystemProbe.compareVersionStrings("135.0.10.0", "135.0.2.0"),
            0
        )
        XCTAssertEqual(DefaultBrowserRuntimeFileSystemProbe.compareVersionStrings("135.0.2.0", "135.0.2.0"), 0)
        XCTAssertLessThan(DefaultBrowserRuntimeFileSystemProbe.compareVersionStrings("135.0.2.0", "135.0.10.0"), 0)

        // Version traversal and non-HTTPS URLs rejected
        XCTAssertTrue(BrowserRuntimeManager.isValidVersion("135.0.7049.42"))
        XCTAssertFalse(BrowserRuntimeManager.isValidVersion("../evil"))
        XCTAssertFalse(BrowserRuntimeManager.isValidVersion("135.0/../../etc"))

        let httpCfg = BrowserRuntimeConfigDTO(
            version: "135.0.7049.42",
            mirrorBaseURL: "http://insecure.example.com/cft",
            officialBaseURL: "https://official.example.com/cft",
            manifestURL: ""
        )
        let urls = BrowserRuntimeManager.candidateDownloadURLs(config: httpCfg, architecture: "mac-arm64")
        XCTAssertEqual(urls.count, 1)
        XCTAssertEqual(urls.first?.url.scheme, "https")
        XCTAssertEqual(urls.first?.url.host, "official.example.com")

        // Path traversal & symlink safety checks
        XCTAssertFalse(BrowserRuntimeManager.isSafeArchiveEntryPath("../escape.txt"))
        XCTAssertFalse(BrowserRuntimeManager.isSafeArchiveEntryPath("/etc/passwd"))
        XCTAssertTrue(BrowserRuntimeManager.isSafeArchiveEntryPath("chrome-mac-arm64/app/Info.plist"))
        XCTAssertFalse(BrowserRuntimeManager.isSafeRelativeSymlink(entryPath: "a/link", target: "../../etc/passwd"))
        XCTAssertTrue(BrowserRuntimeManager.isSafeRelativeSymlink(entryPath: "a/b/link", target: "../sibling"))

        // Synthetic Zip-Slip archive (central directory containing "../pwn.txt") is rejected
        func makeMinimalZip(entryName: String) -> Data {
            let nameData = Data(entryName.utf8)
            var local = Data()
            func appendU16(_ d: inout Data, _ v: UInt16) {
                var le = v.littleEndian
                withUnsafeBytes(of: &le) { d.append(contentsOf: $0) }
            }
            func appendU32(_ d: inout Data, _ v: UInt32) {
                var le = v.littleEndian
                withUnsafeBytes(of: &le) { d.append(contentsOf: $0) }
            }
            appendU32(&local, 0x04034B50) // local header sig
            appendU16(&local, 20); appendU16(&local, 0); appendU16(&local, 0)
            appendU16(&local, 0); appendU16(&local, 0); appendU32(&local, 0)
            appendU32(&local, 0); appendU32(&local, 0)
            appendU16(&local, UInt16(nameData.count)); appendU16(&local, 0)
            local.append(nameData)

            let cdOffset = UInt32(local.count)
            var cd = Data()
            appendU32(&cd, 0x02014B50) // central directory sig
            appendU16(&cd, (3 << 8) | 20); appendU16(&cd, 20)
            appendU16(&cd, 0); appendU16(&cd, 0)
            appendU16(&cd, 0); appendU16(&cd, 0); appendU32(&cd, 0)
            appendU32(&cd, 0); appendU32(&cd, 0)
            appendU16(&cd, UInt16(nameData.count)); appendU16(&cd, 0); appendU16(&cd, 0)
            appendU16(&cd, 0); appendU16(&cd, 0)
            appendU32(&cd, UInt32(0o100644) << 16)
            appendU32(&cd, 0)
            cd.append(nameData)

            var eocd = Data()
            appendU32(&eocd, 0x06054B50)
            appendU16(&eocd, 0); appendU16(&eocd, 0)
            appendU16(&eocd, 1); appendU16(&eocd, 1)
            appendU32(&eocd, UInt32(cd.count))
            appendU32(&eocd, cdOffset)
            appendU16(&eocd, 0)

            return local + cd + eocd
        }

        let tmpZip = FileManager.default.temporaryDirectory
            .appendingPathComponent("zipslip-\(UUID().uuidString).zip")
        defer { try? FileManager.default.removeItem(at: tmpZip) }
        try makeMinimalZip(entryName: "../pwn.txt").write(to: tmpZip)
        XCTAssertThrowsError(try BrowserRuntimeManager.validateZipArchiveForExtraction(archiveURL: tmpZip))

        // Vivaldi detection in DefaultBrowserRuntimeFileSystemProbe
        let fakeApps = FileManager.default.temporaryDirectory
            .appendingPathComponent("fake-apps-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: fakeApps) }
        let vivaldiBin = fakeApps
            .appendingPathComponent("Vivaldi.app/Contents/MacOS/Vivaldi")
        try FileManager.default.createDirectory(at: vivaldiBin.deletingLastPathComponent(), withIntermediateDirectories: true)
        try Data("#!/bin/sh\n".utf8).write(to: vivaldiBin)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: vivaldiBin.path)
        let probe = DefaultBrowserRuntimeFileSystemProbe(searchRoots: [fakeApps.path])
        let detected = probe.detectSystemChromium()
        XCTAssertEqual(detected?.displayName, "Vivaldi")
    }

    // MARK: - 6. CapabilitiesBuilder, LocalPermissionsStore & ToolDispatcher Registration

    @MainActor
    func testCapabilitiesBuilderPermissionsDefaultAndToolDispatcherBrowserTools() {
        let suite = "com.eloxt.fairy.tests.v44perms.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        // Fresh install defaults to Local Actions OFF (zero silent escalation even when Chrome exists).
        let store = LocalPermissionsStore(userID: "u-perm-1", defaults: defaults)
        XCTAssertFalse(store.config.actionsUnifiedEnabled)
        XCTAssertFalse(store.config.allowBrowserAutomation)

        // Enabling unified Local Actions turns on all 5 capabilities including browser automation.
        store.setActionsUnified(true)
        XCTAssertTrue(store.config.actionsUnifiedEnabled)
        XCTAssertTrue(store.config.allowBrowserAutomation)

        // Disabling unified Local Actions turns off all 5 capabilities including allowFileRead & browser automation.
        store.setActionsUnified(false)
        XCTAssertFalse(store.config.actionsUnifiedEnabled)
        XCTAssertFalse(store.config.allowBrowserAutomation)

        // Legacy browser-only auto-enabled config MUST migrate to OFF without silent escalation.
        let legacyKey = "com.eloxt.fairy.localPermissions.v1.u-legacy-browser-only"
        let legacyJSON = Data(#"{"permission_mode":"tiered","authorized_dirs":["/tmp/x"],"browser_control_mode":"user_extension","allow_browser_automation":true,"allow_browser_automation_set":true}"#.utf8)
        defaults.set(legacyJSON, forKey: legacyKey)
        let upgradedStore = LocalPermissionsStore(userID: "u-legacy-browser-only", defaults: defaults)
        XCTAssertFalse(upgradedStore.config.actionsUnifiedEnabled)
        XCTAssertFalse(upgradedStore.config.allowBrowserAutomation)
        XCTAssertFalse(upgradedStore.config.allowShellExec)

        // CapabilitiesBuilder emits all 5 browser capability fields when enabled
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

        // BrowserRuntimeInstallGuideCardView triggers ONLY on structured ToolTraceDTO.errorCode
        // (never on raw plain-text message content).
        let fallbackTrace = ToolTraceDTO(
            callID: "tc-ro-1",
            toolName: "browser_click",
            sourceKey: "client:browser",
            riskLevel: "L2_WRITE",
            capsuleMode: "receipt",
            actionLabel: "Read-only web mode",
            succeeded: false,
            errorCode: ReadOnlyWebViewFallback.readOnlyErrorCode,
            summary: "Only read-only web browsing is currently available"
        )
        let fallbackMsg = MessageDTO(
            id: "msg-guide-1",
            botID: "bot-1",
            userID: "u-mac-1",
            role: .assistant,
            content: "Only read-only browsing is available right now.",
            status: .completed,
            toolTraces: [fallbackTrace],
            createdAt: Date()
        )
        XCTAssertTrue(BrowserRuntimeInstallGuideCardView.shouldDisplay(for: fallbackMsg))

        // Plain-text mention of BROWSER_READONLY_FALLBACK in content MUST NOT trigger the card!
        let plainTextOnlyMsg = MessageDTO(
            id: "msg-guide-plain",
            botID: "bot-1",
            userID: "u-mac-1",
            role: .assistant,
            content: "Documentation mentions BROWSER_READONLY_FALLBACK as an error code.",
            status: .completed,
            createdAt: Date()
        )
        XCTAssertFalse(BrowserRuntimeInstallGuideCardView.shouldDisplay(for: plainTextOnlyMsg))

        let normalMsg = MessageDTO(
            id: "msg-guide-2",
            botID: "bot-1",
            userID: "u-mac-1",
            role: .assistant,
            content: "All done!",
            status: .completed,
            createdAt: Date()
        )
        XCTAssertFalse(BrowserRuntimeInstallGuideCardView.shouldDisplay(for: normalMsg))
    }

    func testToolDispatcherRoutesSystemChromiumWithoutManagedRuntimeAndCancelsBrowserCalls() async {
        actor SpyBrowserBackend: BrowserDriverBackend {
            let label: String
            let delayNanoseconds: UInt64
            private(set) var callCount = 0

            init(label: String, delayNanoseconds: UInt64 = 0) {
                self.label = label
                self.delayNanoseconds = delayNanoseconds
            }

            func execute(_ request: WSToolInvokePayload, policy: LocalToolsRuntimePolicy) async -> WSToolResultPayload {
                callCount += 1
                if delayNanoseconds > 0 {
                    do {
                        try await Task.sleep(nanoseconds: delayNanoseconds)
                    } catch {
                        return .failure(for: request, code: "canceled", message: "canceled")
                    }
                }
                return WSToolResultPayload(
                    callID: request.callID,
                    approvalID: request.approvalID,
                    toolName: request.toolName,
                    ok: true,
                    content: label
                )
            }

            func captureEphemeralLoginQR(tabID: String?) async -> WSBrowserQRResponsePayload {
                WSBrowserQRResponsePayload(requestID: "", ok: false, errorCode: "not_implemented", errorMessage: "stub")
            }

            func currentSessionState() async -> (url: String, tabID: String, sessionEpoch: Int) {
                ("https://example.com", "tab-1", 1)
            }

            func bumpSessionEpoch() async -> Int { 2 }
            func activateBrowserWindow() async {}
            func shutdown() async {}
            nonisolated func terminateProcessGroupSynchronously(gracePeriod: TimeInterval) {}
        }

        let mainBackend = SpyBrowserBackend(label: "cdp")
        let fallbackBackend = SpyBrowserBackend(label: "readonly")
        let systemPolicy = LocalToolsRuntimePolicy(
            permissionMode: .tiered,
            allowBrowserAutomation: true,
            browserEngine: BrowserEngineID.systemChromiumPipe,
            browserMode: BrowserModeID.systemChromium,
            browserRuntimeInstalled: false
        )
        let dispatcher = ToolDispatcher(
            policyProvider: { systemPolicy },
            browserBackend: mainBackend,
            readOnlyBrowserFallback: fallbackBackend
        )

        let res = await dispatcher.execute(
            WSToolInvokePayload(callID: "call-sys-1", toolName: "browser_navigate", arguments: .object(["url": .string("https://example.com")])),
            onProgress: { _ in }
        )
        XCTAssertTrue(res.ok)
        XCTAssertEqual(res.content, "cdp")
        let mainCalls = await mainBackend.callCount
        let fallbackCalls = await fallbackBackend.callCount
        XCTAssertEqual(mainCalls, 1)
        XCTAssertEqual(fallbackCalls, 0)

        // cancelBrowserCalls cancels in-flight browser execution cleanly
        let slowBackend = SpyBrowserBackend(label: "slow-cdp", delayNanoseconds: 5_000_000_000)
        let cancelDispatcher = ToolDispatcher(
            policyProvider: { systemPolicy },
            browserBackend: slowBackend,
            readOnlyBrowserFallback: fallbackBackend
        )
        let task = Task {
            await cancelDispatcher.execute(
                WSToolInvokePayload(callID: "call-slow-1", toolName: "browser_click", arguments: .object(["ref": .string("e1")])),
                onProgress: { _ in }
            )
        }
        try? await Task.sleep(nanoseconds: 80_000_000)
        await cancelDispatcher.cancelBrowserCalls()
        let canceledRes = await task.value
        XCTAssertFalse(canceledRes.ok)
        XCTAssertEqual(canceledRes.errorCode, "canceled")
    }

    // MARK: - 7. Offscreen @2x Visual Proof Generator (6 PNGs + Zero System-Blue Assertion)

    @MainActor
    func testGenerateV44Phase1VisualProofPNGs() async throws {
        let env = ProcessInfo.processInfo.environment
        let configuredProofPath = (env["TEST_RUNNER_FAIRY_V44_P1_VISUAL_PROOF_DIR"] ?? env["FAIRY_V44_P1_VISUAL_PROOF_DIR"] ?? "")
            .trimmingCharacters(in: .whitespacesAndNewlines)
        let usesTemporaryProofDir = configuredProofPath.isEmpty
        let proofDir = usesTemporaryProofDir
            ? FileManager.default.temporaryDirectory
                .appendingPathComponent("fairy-v44-p1-visual-\(UUID().uuidString)", isDirectory: true)
            : URL(fileURLWithPath: configuredProofPath, isDirectory: true)
        let managedPreviewSupportRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-v44-p1-rt-preview-\(UUID().uuidString)", isDirectory: true)
        defer {
            try? FileManager.default.removeItem(at: managedPreviewSupportRoot)
            if usesTemporaryProofDir {
                try? FileManager.default.removeItem(at: proofDir)
            }
        }
        let dummyRuntimeFile = managedPreviewSupportRoot
            .appendingPathComponent("browser-runtime/131.0.6778.204/chrome-mac-arm64/runtime.bin")
        try FileManager.default.createDirectory(at: dummyRuntimeFile.deletingLastPathComponent(), withIntermediateDirectories: true)
        try Data(repeating: 0, count: 2_621_440).write(to: dummyRuntimeFile)

        let (zhSession, zhDefaults, zhSuite) = try await makeSession(language: .zhCN)
        let (enSession, enDefaults, enSuite) = try await makeSession(language: .en)
        defer {
            zhDefaults.removePersistentDomain(forName: zhSuite)
            enDefaults.removePersistentDomain(forName: enSuite)
        }

        // --- PNG 01 & 02: PermissionsSettingsView Section 5 (All 6 Runtime States, Unified ON Switches) ---
        func makeBrowserStatesGallery(session: AppSessionController, dark: Bool) -> some View {
            let states: [(String, BrowserRuntimeInstallState, Bool)] = [
                ("1. systemReady", .systemReady(browserName: "Google Chrome", executablePath: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"), true),
                ("2. managedReady", .managedReady(version: "131.0.6778.204", executablePath: dummyRuntimeFile.path), true),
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
                        let _ = store.setActionsUnified(item.2)
                        let mgr = BrowserRuntimeManager(
                            appSupportRoot: managedPreviewSupportRoot,
                            probe: FakeRuntimeProbe(systemBrowser: nil, managedBrowser: nil)
                        )
                        let _ = mgr.pinInstallStateForTesting(item.1)
                        PermissionsBrowserSectionPreviewView(
                            session: session,
                            store: store,
                            browserRuntimeManager: mgr
                        )
                        .frame(height: 292)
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
            size: NSSize(width: 980, height: 940),
            dark: false,
            saveTo: proofDir.appendingPathComponent("01-permissions-browser-section-states-light-zh.png")
        )
        XCTAssertEqual(countSystemBluePixels(in: rep01), 0, "PNG 01 must have 0 system-blue leak pixels")

        let rep02 = try renderOffscreenView(
            makeBrowserStatesGallery(session: enSession, dark: true),
            size: NSSize(width: 980, height: 940),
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
                        .frame(width: 540, height: 28)

                        BrowserHandoffBarView(
                            mode: .waitingHuman(handoffID: "ho-login-1", kind: .login, siteHost: "portal.example.com"),
                            l10n: l10n
                        )
                        .frame(width: 540, height: 28)
                    }

                    // Active Handoff Cards (with Open Browser Window button + high-contrast Monochrome CTA)
                    BrowserHandoffCardView(handoff: activeLogin, l10n: l10n, onOpenBrowserWindow: {})
                    BrowserHandoffCardView(handoff: activePayment, l10n: l10n, onOpenBrowserWindow: {})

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
            size: NSSize(width: 580, height: 570),
            dark: false,
            saveTo: proofDir.appendingPathComponent("03-browser-handoff-card-and-bar-light-zh.png")
        )
        XCTAssertEqual(countSystemBluePixels(in: rep03), 0, "PNG 03 must have 0 system-blue leak pixels")

        let rep04 = try renderOffscreenView(
            makeHandoffAndBarGallery(l10n: enSession.languageCoordinator, dark: true),
            size: NSSize(width: 580, height: 570),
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

    @MainActor
    func testClientToolsCoordinatorBuffersPendingEpochBumpWhenOffline() async throws {
        let (session, defaults, suite) = try await makeSession(language: .en)
        defer { defaults.removePersistentDomain(forName: suite) }

        let runtimeDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-v44-coord-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: runtimeDir) }

        let runtimeMgr = BrowserRuntimeManager(
            appSupportRoot: runtimeDir,
            probe: FakeRuntimeProbe(systemBrowser: nil, managedBrowser: nil)
        )
        final class FailingWSFactory: ClientToolsWebSocketFactory, @unchecked Sendable {
            func connect(
                request: URLRequest,
                maximumMessageSize: Int
            ) async throws -> any ClientToolsWebSocketConnection {
                throw URLError(.notConnectedToInternet)
            }
        }

        let coordinator = ClientToolsCoordinator(
            session: session,
            browserRuntimeManager: runtimeMgr,
            defaults: defaults,
            wsFactory: FailingWSFactory(),
            installSystemWakeHooks: false,
            autoManageSessionLifecycle: false
        )
        await coordinator.startIfAuthenticated()
        try await Task.sleep(nanoseconds: 50_000_000)
        XCTAssertFalse(coordinator.hasPendingEpochBumpForTesting)

        // While offline (WS failing to connect), human takeover bumps local epoch and buffers pendingEpochBump for reconnect flush
        await coordinator.triggerHumanBrowserTakeOver()
        XCTAssertTrue(coordinator.hasPendingEpochBumpForTesting)

        await coordinator.stop()
        XCTAssertFalse(coordinator.hasPendingEpochBumpForTesting)
    }

    // MARK: - 9. R3 Security Hardening & Regression Tests

    @MainActor
    func testR3ReadOnlyWebViewContentRuleListCompilesPrecisionMatchesAndEpochNilFailsClosed() async throws {
        // 1. Real WebKit WKContentRuleListStore compilation MUST succeed with zero errors!
        let compiled = try await ReadOnlyWebViewFallback.compileSSRFContentRuleListForTesting()
        XCTAssertEqual(compiled.identifier, "com.eloxt.fairy.readonly.ssrf.v2")

        // 2. Rules JSON must contain ZERO `|` alternations and ZERO `{n}` quantifiers in url-filter strings
        let rulesJSON = ReadOnlyWebViewFallback.ssrfSubresourceBlockRulesJSONForTesting
        let parsed = try XCTUnwrap(
            try JSONSerialization.jsonObject(with: Data(rulesJSON.utf8)) as? [[String: Any]]
        )
        XCTAssertFalse(parsed.isEmpty)
        var regexes: [NSRegularExpression] = []
        for rule in parsed {
            let trigger = try XCTUnwrap(rule["trigger"] as? [String: Any])
            let pattern = try XCTUnwrap(trigger["url-filter"] as? String)
            XCTAssertFalse(pattern.contains("|"), "WebKit Content Blocker forbids alternation '|': \(pattern)")
            XCTAssertFalse(pattern.contains("{"), "WebKit Content Blocker forbids '{n}' quantifier: \(pattern)")
            regexes.append(try NSRegularExpression(pattern: pattern, options: [.caseInsensitive]))
        }

        func matchesAny(_ urlString: String) -> Bool {
            let range = NSRange(urlString.startIndex..<urlString.endIndex, in: urlString)
            return regexes.contains { $0.firstMatch(in: urlString, options: [], range: range) != nil }
        }

        // Private / loopback / metadata / file / CGNAT / bracketed IPv6 MUST match
        for blocked in [
            "file:///etc/passwd",
            "http://localhost:8080/admin",
            "http://127.0.0.1/api",
            "http://0.0.0.0:3000/",
            "http://169.254.169.254/latest/meta-data/",
            "http://10.0.0.1/internal",
            "http://172.16.5.4/internal",
            "http://192.168.1.1/router",
            "http://100.64.0.1/cgnat",
            "http://100.127.255.254/cgnat",
            "http://[::1]/",
            "http://[fc00::1]/secret",
            "http://[fe80::1]/link",
            "http://[::ffff:127.0.0.1]/v4",
        ] {
            XCTAssertTrue(matchesAny(blocked), "Expected content blocker rules to match \(blocked)")
        }

        // Public hosts (including fc00.org, fe80.com, 100.128.0.1) MUST NOT match!
        for allowed in [
            "https://fc00.org/",
            "https://fe80.com/docs",
            "https://100.128.0.1/api",
            "https://172.15.0.1/ok",
            "https://172.32.0.1/ok",
            "https://example.com/page",
        ] {
            XCTAssertFalse(matchesAny(allowed), "Content blocker rules must NOT over-block public host \(allowed)")
        }

        // 3. ReadOnlyWebViewFallback fails closed with EPOCH_STALE when sessionEpoch > 1 and request omits session_epoch
        let fallback = ReadOnlyWebViewFallback(dnsResolver: { _ in ["93.184.216.34"] })
        let policy = LocalToolsRuntimePolicy(
            permissionMode: .tiered,
            allowBrowserAutomation: true,
            browserEngine: BrowserEngineID.wkWebViewReadOnly,
            browserMode: BrowserModeID.readOnlyFallback,
            browserRuntimeInstalled: false
        )
        let bumped = await fallback.bumpSessionEpoch()
        XCTAssertEqual(bumped, 2)
        let nilEpochRes = await fallback.execute(
            WSToolInvokePayload(
                callID: "ro-nil-ep",
                toolName: "browser_navigate",
                arguments: .object(["url": .string("https://example.com")])
            ),
            policy: policy
        )
        XCTAssertFalse(nilEpochRes.ok)
        XCTAssertEqual(nilEpochRes.errorCode, "EPOCH_STALE")
    }

    func testR3NativeCDPDriverAutoAttachPopupFailClosedProtectedInputAndPressKey() async throws {
        let stateLock = OSAllocatedUnfairLock(initialState: (
            transport: MockCDPTransport?.none,
            failFetchOnSession: String?.none,
            activeElementKind: "",
            methodLog: [(method: String, sessionId: String?, url: String?)]()
        ))

        let driver = NativeCDPDriver(
            executablePathProvider: { "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" },
            profileDirProvider: { NSTemporaryDirectory() + "fairy-v44-r3-cdp-\(UUID().uuidString)" },
            dnsResolver: { _ in ["93.184.216.34"] },
            connectionFactory: { _, _ in
                let transport = MockCDPTransport { id, method, sessionId, params in
                    let urlArg = params["url"]?.stringValue
                    let (failSess, activeKind) = stateLock.withLock { s -> (String?, String) in
                        s.methodLog.append((method, sessionId, urlArg))
                        return (s.failFetchOnSession, s.activeElementKind)
                    }
                    if method == "Fetch.enable", let failSess, sessionId == failSess {
                        var errEnv: [String: Any] = ["id": id, "error": ["code": -32000, "message": "Fetch.enable failed"]]
                        if let sessionId { errEnv["sessionId"] = sessionId }
                        return errEnv
                    }
                    var res: [String: Any] = [:]
                    switch method {
                    case "Target.getTargets":
                        res = ["targetInfos": [["targetId": "t-1", "type": "page", "url": "https://example.com/login", "title": "Login"]]]
                    case "Target.attachToTarget":
                        let tid = params["targetId"]?.stringValue ?? "t-1"
                        res = ["sessionId": "sess-\(tid)"]
                    case "Target.createTarget":
                        res = ["targetId": "t-new"]
                    case "Accessibility.getFullAXTree":
                        res = [
                            "nodes": [
                                [
                                    "nodeId": "n-prot",
                                    "backendDOMNodeId": 101,
                                    "role": ["value": "textbox"],
                                    "name": ["value": "PIN"],
                                    "properties": [
                                        ["name": "protected", "value": ["value": true]],
                                    ],
                                ],
                                [
                                    "nodeId": "n-label",
                                    "backendDOMNodeId": 102,
                                    "role": ["value": "button"],
                                    "name": ["value": "Password Label"],
                                ],
                            ],
                        ]
                    case "DOM.resolveNode":
                        res = ["object": ["objectId": "obj-102"]]
                    case "Runtime.callFunctionOn":
                        let fn = params["functionDeclaration"]?.stringValue ?? ""
                        if fn.contains("autocomplete") {
                            // <label> itself is not sensitive, but focusing/clicking it moves focus to password input
                            res = ["result": ["value": ""]]
                        } else {
                            res = ["result": ["value": true]]
                        }
                    case "Runtime.evaluate":
                        let expr = params["expression"]?.stringValue ?? ""
                        if expr.contains("document.activeElement") {
                            res = ["result": ["value": activeKind]]
                        } else {
                            res = ["result": ["value": ["url": "https://example.com/login", "title": "Login"]]]
                        }
                    default:
                        res = [:]
                    }
                    var env: [String: Any] = ["id": id, "result": res]
                    if let sessionId { env["sessionId"] = sessionId }
                    return env
                }
                stateLock.withLock { $0.transport = transport }
                let conn = CDPPipeConnection(transport: transport, autoDismissDialogs: true)
                await conn.start()
                return (conn, nil)
            }
        )

        let policy = LocalToolsRuntimePolicy(
            permissionMode: .tiered,
            allowBrowserAutomation: true,
            browserEngine: BrowserEngineID.systemChromiumPipe,
            browserMode: BrowserModeID.systemChromium,
            browserRuntimeInstalled: true
        )

        // 1. Snapshot initializes connection (Target.setAutoAttach) and populates e1 (isProtected=true) and e2 (label)
        let snapRes = await driver.execute(
            WSToolInvokePayload(callID: "r3-snap", toolName: "browser_snapshot", arguments: .object([:])),
            policy: policy
        )
        XCTAssertTrue(snapRes.ok, "Expected snapshot ok: \(snapRes.errorMessage ?? "")")
        let transport = try XCTUnwrap(stateLock.withLock { $0.transport })
        XCTAssertTrue(transport.recordedMethods.contains("Target.setAutoAttach"))

        // 2. Child popup Target.attachedToTarget: Fetch.enable MUST precede Runtime.runIfWaitingForDebugger
        let popupAttachOK = try JSONSerialization.data(withJSONObject: [
            "method": "Target.attachedToTarget",
            "params": [
                "sessionId": "sess-popup-ok",
                "waitingForDebugger": true,
                "targetInfo": ["targetId": "t-popup-ok", "type": "page", "url": "https://example.com/popup"],
            ],
        ])
        transport.enqueueIncomingChunk(CDPFraming.encodeFrame(popupAttachOK))
        try await Task.sleep(nanoseconds: 120_000_000)

        let popupMethods = stateLock.withLock { s in
            s.methodLog.filter { $0.sessionId == "sess-popup-ok" }.map(\.method)
        }
        let fetchIdx = try XCTUnwrap(popupMethods.firstIndex(of: "Fetch.enable"))
        let runIdx = try XCTUnwrap(popupMethods.firstIndex(of: "Runtime.runIfWaitingForDebugger"))
        XCTAssertLessThan(fetchIdx, runIdx, "Fetch.enable must complete before resuming child target")

        // 3. Child popup where Fetch.enable fails MUST close the target fail-closed (never resume it)
        stateLock.withLock { $0.failFetchOnSession = "sess-popup-fail" }
        let popupAttachFail = try JSONSerialization.data(withJSONObject: [
            "method": "Target.attachedToTarget",
            "params": [
                "sessionId": "sess-popup-fail",
                "waitingForDebugger": true,
                "targetInfo": ["targetId": "t-popup-fail", "type": "page", "url": "http://169.254.169.254/"],
            ],
        ])
        transport.enqueueIncomingChunk(CDPFraming.encodeFrame(popupAttachFail))
        try await Task.sleep(nanoseconds: 120_000_000)

        let failPopupMethods = stateLock.withLock { s in
            s.methodLog.filter { $0.sessionId == "sess-popup-fail" }.map(\.method)
        }
        XCTAssertFalse(failPopupMethods.contains("Runtime.runIfWaitingForDebugger"))
        XCTAssertTrue(transport.recordedMethods.contains("Target.closeTarget"))

        // 4. browser_tabs new MUST create about:blank first, attach (Fetch.enable), then Page.navigate
        stateLock.withLock { $0.methodLog.removeAll() }
        let newTabRes = await driver.execute(
            WSToolInvokePayload(
                callID: "r3-newtab",
                toolName: "browser_tabs",
                arguments: .object(["action": .string("new"), "url": .string("https://example.com/tab2")])
            ),
            policy: policy
        )
        XCTAssertTrue(newTabRes.ok, "Expected new tab ok: \(newTabRes.errorMessage ?? "")")
        let newTabLog = stateLock.withLock { $0.methodLog }
        let createEntry = try XCTUnwrap(newTabLog.first(where: { $0.method == "Target.createTarget" }))
        XCTAssertEqual(createEntry.url, "about:blank", "browser_tabs new must create about:blank before attaching Fetch")
        let navEntry = try XCTUnwrap(newTabLog.first(where: { $0.method == "Page.navigate" }))
        XCTAssertEqual(navEntry.url, "https://example.com/tab2")

        // Re-snapshot on active tab to test input protections
        _ = await driver.execute(
            WSToolInvokePayload(callID: "r3-snap2", toolName: "browser_snapshot", arguments: .object([:])),
            policy: policy
        )

        // 5. browser_type into AX-protected ref e1 is blocked immediately
        let protTypeRes = await driver.execute(
            WSToolInvokePayload(
                callID: "r3-type-prot",
                toolName: "browser_type",
                arguments: .object(["ref": .string("e1"), "text": .string("1234")])
            ),
            policy: policy
        )
        XCTAssertFalse(protTypeRes.ok)
        XCTAssertEqual(protTypeRes.errorCode, "sensitive_input_requires_human")

        // 6. browser_type into <label> e2 that shifts document.activeElement to a password field is blocked post-focus!
        stateLock.withLock { $0.activeElementKind = "password" }
        let labelBypassRes = await driver.execute(
            WSToolInvokePayload(
                callID: "r3-type-label-bypass",
                toolName: "browser_type",
                arguments: .object(["ref": .string("e2"), "text": .string("hunter2")])
            ),
            policy: policy
        )
        XCTAssertFalse(labelBypassRes.ok)
        XCTAssertEqual(labelBypassRes.errorCode, "sensitive_input_requires_human")

        // 7. browser_press_key blocks typing/Enter while password field is focused, but allows Escape & Tab
        let blockedKeyRes = await driver.execute(
            WSToolInvokePayload(
                callID: "r3-key-enter",
                toolName: "browser_press_key",
                arguments: .object(["key": .string("Enter")])
            ),
            policy: policy
        )
        XCTAssertFalse(blockedKeyRes.ok)
        XCTAssertEqual(blockedKeyRes.errorCode, "sensitive_input_requires_human")

        let escKeyRes = await driver.execute(
            WSToolInvokePayload(
                callID: "r3-key-esc",
                toolName: "browser_press_key",
                arguments: .object(["key": .string("Escape")])
            ),
            policy: policy
        )
        XCTAssertTrue(escKeyRes.ok, "Escape should remain allowed on sensitive input: \(escKeyRes.errorMessage ?? "")")

        let tabKeyRes = await driver.execute(
            WSToolInvokePayload(
                callID: "r3-key-tab",
                toolName: "browser_press_key",
                arguments: .object(["key": .string("Tab")])
            ),
            policy: policy
        )
        XCTAssertTrue(tabKeyRes.ok, "Tab should remain allowed on sensitive input: \(tabKeyRes.errorMessage ?? "")")

        await driver.shutdown()
    }

    func testR3BrowserRuntimeZipHardeningDanglingSymlinkSSRFAndFileSecurity() async throws {
        func appendU16(_ d: inout Data, _ v: UInt16) {
            var le = v.littleEndian
            withUnsafeBytes(of: &le) { d.append(contentsOf: $0) }
        }
        func appendU32(_ d: inout Data, _ v: UInt32) {
            var le = v.littleEndian
            withUnsafeBytes(of: &le) { d.append(contentsOf: $0) }
        }
        func buildCustomZip(
            lfhName: String,
            cdName: String,
            payload: Data,
            versionMadeByHigh: UInt16 = 3,
            mode: UInt32 = 0o100644,
            eocdTotalEntriesOverride: UInt16? = nil
        ) -> Data {
            let lfhNameData = Data(lfhName.utf8)
            let cdNameData = Data(cdName.utf8)
            var local = Data()
            appendU32(&local, 0x04034B50)
            appendU16(&local, 20); appendU16(&local, 0); appendU16(&local, 0)
            appendU16(&local, 0); appendU16(&local, 0); appendU32(&local, 0)
            appendU32(&local, UInt32(payload.count)); appendU32(&local, UInt32(payload.count))
            appendU16(&local, UInt16(lfhNameData.count)); appendU16(&local, 0)
            local.append(lfhNameData)
            local.append(payload)

            let cdOffset = UInt32(local.count)
            var cd = Data()
            appendU32(&cd, 0x02014B50)
            appendU16(&cd, (versionMadeByHigh << 8) | 20); appendU16(&cd, 20)
            appendU16(&cd, 0); appendU16(&cd, 0)
            appendU16(&cd, 0); appendU16(&cd, 0); appendU32(&cd, 0)
            appendU32(&cd, UInt32(payload.count)); appendU32(&cd, UInt32(payload.count))
            appendU16(&cd, UInt16(cdNameData.count)); appendU16(&cd, 0); appendU16(&cd, 0)
            appendU16(&cd, 0); appendU16(&cd, 0)
            appendU32(&cd, mode << 16)
            appendU32(&cd, 0)
            cd.append(cdNameData)

            var eocd = Data()
            appendU32(&eocd, 0x06054B50)
            appendU16(&eocd, 0); appendU16(&eocd, 0)
            let count = eocdTotalEntriesOverride ?? 1
            appendU16(&eocd, count); appendU16(&eocd, count)
            appendU32(&eocd, UInt32(cd.count))
            appendU32(&eocd, cdOffset)
            appendU16(&eocd, 0)
            return local + cd + eocd
        }

        let tmpDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-v44-r3-zip-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: tmpDir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tmpDir) }

        // 1. Darwin (versionMadeByHigh == 19) escaping symlink ZIP MUST be rejected
        let darwinSymZip = tmpDir.appendingPathComponent("darwin-sym.zip")
        try buildCustomZip(
            lfhName: "a/escape-link",
            cdName: "a/escape-link",
            payload: Data("../../etc/passwd".utf8),
            versionMadeByHigh: 19,
            mode: 0o120777
        ).write(to: darwinSymZip)
        XCTAssertThrowsError(try BrowserRuntimeManager.validateZipArchiveForExtraction(archiveURL: darwinSymZip))

        // 2. LFH vs Central Directory filename mismatch MUST be rejected
        let mismatchZip = tmpDir.appendingPathComponent("lfh-cd-mismatch.zip")
        try buildCustomZip(
            lfhName: "../evil.sh",
            cdName: "safe/readme.txt",
            payload: Data("ok".utf8)
        ).write(to: mismatchZip)
        XCTAssertThrowsError(try BrowserRuntimeManager.validateZipArchiveForExtraction(archiveURL: mismatchZip))

        // 3. ZIP64 sentinel (0xFFFF) MUST be rejected
        let zip64Sentinel = tmpDir.appendingPathComponent("zip64-sentinel.zip")
        try buildCustomZip(
            lfhName: "safe/file.txt",
            cdName: "safe/file.txt",
            payload: Data("ok".utf8),
            eocdTotalEntriesOverride: 0xFFFF
        ).write(to: zip64Sentinel)
        XCTAssertThrowsError(try BrowserRuntimeManager.validateZipArchiveForExtraction(archiveURL: zip64Sentinel))

        // 4. Dangling escaping symlink in extracted directory MUST fail verifyExtractedDirectoryContainment (lstat/readlink)
        let extractedDir = tmpDir.appendingPathComponent("extracted", isDirectory: true)
        try FileManager.default.createDirectory(at: extractedDir, withIntermediateDirectories: true)
        let danglingLink = extractedDir.appendingPathComponent("dangling-escape")
        try FileManager.default.createSymbolicLink(
            atPath: danglingLink.path,
            withDestinationPath: "../../nonexistent-outside-target"
        )
        XCTAssertThrowsError(try BrowserRuntimeManager.verifyExtractedDirectoryContainment(directory: extractedDir))

        // 5. URLSessionBrowserRuntimeDownloader rejects SSRF URL (private/metadata DNS) before download
        let ssrfDownloader = URLSessionBrowserRuntimeDownloader(dnsResolver: { _ in ["169.254.169.254"] })
        let destFile = tmpDir.appendingPathComponent("ssrf-dl.zip")
        do {
            try await ssrfDownloader.downloadArchive(
                from: URL(string: "https://evil-mirror.example.com/131.0/mac-arm64/chrome-mac-arm64.zip")!,
                destinationFile: destFile,
                onProgress: { _, _, _ in }
            )
            XCTFail("Expected SSRF download URL to be blocked")
        } catch {
            // Expected BrowserSSRFError
        }

        // 6. FileSecurity: allows normal project directory `src/arc/main.go`, blocks Arc/Vivaldi/Chromium/Chrome Canary profiles
        XCTAssertFalse(FileSecurity.checkSensitivePath("/Users/tester/workspace/src/arc/main.go").blocked)
        XCTAssertTrue(FileSecurity.checkSensitivePath("/Users/tester/Library/Application Support/Arc/User Data/Default/Cookies").blocked)
        XCTAssertTrue(FileSecurity.checkSensitivePath("/Users/tester/Library/Application Support/Vivaldi/Default/Cookies").blocked)
        XCTAssertTrue(FileSecurity.checkSensitivePath("/Users/tester/Library/Application Support/Chromium/Default/Cookies").blocked)
        XCTAssertTrue(FileSecurity.checkSensitivePath("/Users/tester/Library/Application Support/Google/Chrome Canary/Default/Cookies").blocked)
    }

    @MainActor
    func testR3BrowserRuntimeInstallGuideCardZeroSystemBlueAndLocalizedErrors() async throws {
        let (zhSession, zhDefaults, zhSuite) = try await makeSession(language: .zhCN)
        let (enSession, enDefaults, enSuite) = try await makeSession(language: .en)
        defer {
            zhDefaults.removePersistentDomain(forName: zhSuite)
            enDefaults.removePersistentDomain(forName: enSuite)
        }

        let zhErr = BrowserRuntimeInstallGuideCardView.localizedRuntimeError(
            "browser.runtime.error.checksum_mismatch",
            l10n: zhSession.languageCoordinator
        )
        let enErr = BrowserRuntimeInstallGuideCardView.localizedRuntimeError(
            "browser.runtime.error.checksum_mismatch",
            l10n: enSession.languageCoordinator
        )
        XCTAssertFalse(zhErr.isEmpty)
        XCTAssertFalse(enErr.isEmpty)
        XCTAssertFalse(FairyL10n.containsHan(enErr))
        XCTAssertNotEqual(enErr, "browser.runtime.error.checksum_mismatch")

        let tmpDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-v44-r3-guide-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tmpDir) }

        let mgr = BrowserRuntimeManager(
            appSupportRoot: tmpDir,
            probe: FakeRuntimeProbe(systemBrowser: nil, managedBrowser: nil)
        )
        mgr.pinInstallStateForTesting(.failed(message: "browser.runtime.error.checksum_mismatch"))

        let repZH = try renderOffscreenView(
            BrowserRuntimeInstallGuideCardView(
                runtimeManager: mgr,
                l10n: zhSession.languageCoordinator
            )
            .padding(16),
            size: NSSize(width: 520, height: 180),
            dark: false,
            saveTo: tmpDir.appendingPathComponent("guide-light-zh.png")
        )
        XCTAssertEqual(countSystemBluePixels(in: repZH), 0, "Install guide card light ZH must have 0 system-blue pixels")

        let repEN = try renderOffscreenView(
            BrowserRuntimeInstallGuideCardView(
                runtimeManager: mgr,
                l10n: enSession.languageCoordinator
            )
            .padding(16),
            size: NSSize(width: 520, height: 180),
            dark: true,
            saveTo: tmpDir.appendingPathComponent("guide-dark-en.png")
        )
        XCTAssertEqual(countSystemBluePixels(in: repEN), 0, "Install guide card dark EN must have 0 system-blue pixels")
    }
}
