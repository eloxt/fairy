import Compression
import CoreGraphics
import Darwin
import FairyCore
@testable import Fairy
import Foundation
import ImageIO
import os
import PDFKit
import UniformTypeIdentifiers
import XCTest

// MARK: - Injectable Test Doubles (Zero Real TCC/Keychain/NSWorkspace Side Effects)

private final class MockScreenCapturer: ClientToolsScreenCapturer, @unchecked Sendable {
    var granted: Bool
    var windowIDs: [CGWindowID]
    var windows: [ClientToolsWindowDescriptor]?
    var handler: @Sendable (ScreenCaptureRegion) async throws -> ScreenCaptureResult

    init(
        granted: Bool = true,
        windowIDs: [CGWindowID] = [],
        windows: [ClientToolsWindowDescriptor]? = nil,
        handler: @escaping @Sendable (ScreenCaptureRegion) async throws -> ScreenCaptureResult
    ) {
        self.granted = granted
        self.windowIDs = windowIDs
        self.windows = windows
        self.handler = handler
    }

    func hasScreenRecordingPermission() -> Bool { granted }
    func listActiveWindowIDsExcludingFairy() async throws -> [CGWindowID] { windowIDs }
    func listShareableWindows() async throws -> [ClientToolsWindowDescriptor] {
        if let windows {
            return windows
        }
        return windowIDs.map {
            ClientToolsWindowDescriptor(windowID: $0, title: "", bundleID: "", appName: "", windowLayer: 0, isOnScreen: true)
        }
    }
    func capture(region: ScreenCaptureRegion) async throws -> ScreenCaptureResult {
        try await handler(region)
    }
}

private final class MockClipboardProvider: ClientToolsClipboardProvider, @unchecked Sendable {
    private struct State {
        var text: String?
        var imageData: Data?
        var writeShouldFail: Bool = false
    }
    private let state = OSAllocatedUnfairLock(initialState: State())

    func setText(_ text: String?) {
        state.withLock {
            $0.text = text
            $0.imageData = nil
        }
    }

    func setImageData(_ data: Data?) {
        state.withLock {
            $0.text = nil
            $0.imageData = data
        }
    }

    func setWriteShouldFail(_ fail: Bool) {
        state.withLock { $0.writeShouldFail = fail }
    }

    func readText() async -> String? { state.withLock { $0.text } }
    func readImageData() async -> Data? { state.withLock { $0.imageData } }
    func writeText(_ text: String) async -> Bool {
        state.withLock { s in
            if s.writeShouldFail { return false }
            s.text = text
            s.imageData = nil
            return true
        }
    }
}

private final class MockWorkspaceOpener: ClientToolsWorkspaceOpener, @unchecked Sendable {
    private struct State {
        var openedURLs: [URL] = []
        var openedFiles: [URL] = []
        var revealedFiles: [URL] = []
        var launchedApps: [String] = []
    }
    private let state = OSAllocatedUnfairLock(initialState: State())

    func openURL(_ url: URL) async throws { state.withLock { $0.openedURLs.append(url) } }
    func openFile(at url: URL) async throws { state.withLock { $0.openedFiles.append(url) } }
    func revealFile(at url: URL) async throws { state.withLock { $0.revealedFiles.append(url) } }
    func launchApplication(named appName: String) async throws { state.withLock { $0.launchedApps.append(appName) } }

    var openedURLs: [URL] { state.withLock { $0.openedURLs } }
    var openedFiles: [URL] { state.withLock { $0.openedFiles } }
    var revealedFiles: [URL] { state.withLock { $0.revealedFiles } }
    var launchedApps: [String] { state.withLock { $0.launchedApps } }
}

// MARK: - Helper Generators (Images, PDF, DOCX ZIP+Deflate)

private enum TestFixtureFactory {
    static func makeSolidPNG(width: Int, height: Int, seed: UInt8 = 120) throws -> Data {
        let colorSpace = CGColorSpaceCreateDeviceRGB()
        var pixels = [UInt8](repeating: 0, count: width * height * 4)
        for i in 0..<(width * height) {
            pixels[i * 4 + 0] = UInt8((i &+ Int(seed)) & 0xFF)
            pixels[i * 4 + 1] = UInt8(((i / max(1, width)) &* 7) & 0xFF)
            pixels[i * 4 + 2] = UInt8(((i &* 13) ^ Int(seed)) & 0xFF)
            pixels[i * 4 + 3] = 255
        }
        guard let ctx = CGContext(
            data: &pixels,
            width: width,
            height: height,
            bitsPerComponent: 8,
            bytesPerRow: width * 4,
            space: colorSpace,
            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
        ), let cgImage = ctx.makeImage() else {
            throw NSError(domain: "TestFixtureFactory", code: 1)
        }
        let data = NSMutableData()
        guard let dst = CGImageDestinationCreateWithData(data as CFMutableData, UTType.png.identifier as CFString, 1, nil) else {
            throw NSError(domain: "TestFixtureFactory", code: 2)
        }
        CGImageDestinationAddImage(dst, cgImage, nil)
        guard CGImageDestinationFinalize(dst) else {
            throw NSError(domain: "TestFixtureFactory", code: 3)
        }
        return data as Data
    }

    static func makePDF(pages: [String]) throws -> Data {
        let pdfData = NSMutableData()
        var mediaBox = CGRect(x: 0, y: 0, width: 612, height: 792)
        guard let consumer = CGDataConsumer(data: pdfData as CFMutableData),
              let ctx = CGContext(consumer: consumer, mediaBox: &mediaBox, nil)
        else {
            throw NSError(domain: "TestFixtureFactory", code: 4)
        }

        let font = CTFontCreateWithName("Helvetica" as CFString, 14, nil)
        for text in pages {
            ctx.beginPDFPage(nil)
            let attrs: [CFString: Any] = [kCTFontAttributeName: font]
            let attrStr = CFAttributedStringCreate(nil, text as CFString, attrs as CFDictionary)!
            let line = CTLineCreateWithAttributedString(attrStr)
            ctx.textPosition = CGPoint(x: 48, y: 720)
            CTLineDraw(line, ctx)
            ctx.endPDFPage()
        }
        ctx.closePDF()
        return pdfData as Data
    }

    /// Builds a valid ZIP/DOCX archive using Stored (0) or raw Deflate (8 via Apple `Compression`).
    static func makeZipArchive(
        entries: [(name: String, content: Data, deflate: Bool, spoofUncompressedSize: UInt32?)]
    ) throws -> Data {
        var archive = Data()
        var centralDirectory = Data()

        for entry in entries {
            let nameBytes = Data(entry.name.utf8)
            let method: UInt16 = entry.deflate ? 8 : 0
            let payload: Data
            if entry.deflate {
                payload = try rawDeflate(entry.content)
            } else {
                payload = entry.content
            }
            let localOffset = UInt32(archive.count)
            let compSize = UInt32(payload.count)
            let uncompSize = entry.spoofUncompressedSize ?? UInt32(entry.content.count)

            // Local File Header
            appendUInt32LE(&archive, 0x04034B50)
            appendUInt16LE(&archive, 20) // version needed
            appendUInt16LE(&archive, 0)  // flags
            appendUInt16LE(&archive, method)
            appendUInt16LE(&archive, 0)  // mod time
            appendUInt16LE(&archive, 0)  // mod date
            appendUInt32LE(&archive, 0)  // crc32 (unused by reader)
            appendUInt32LE(&archive, compSize)
            appendUInt32LE(&archive, uncompSize)
            appendUInt16LE(&archive, UInt16(nameBytes.count))
            appendUInt16LE(&archive, 0)  // extra len
            archive.append(nameBytes)
            archive.append(payload)

            // Central Directory File Header
            appendUInt32LE(&centralDirectory, 0x02014B50)
            appendUInt16LE(&centralDirectory, 20)
            appendUInt16LE(&centralDirectory, 20)
            appendUInt16LE(&centralDirectory, 0)
            appendUInt16LE(&centralDirectory, method)
            appendUInt16LE(&centralDirectory, 0)
            appendUInt16LE(&centralDirectory, 0)
            appendUInt32LE(&centralDirectory, 0)
            appendUInt32LE(&centralDirectory, compSize)
            appendUInt32LE(&centralDirectory, uncompSize)
            appendUInt16LE(&centralDirectory, UInt16(nameBytes.count))
            appendUInt16LE(&centralDirectory, 0)
            appendUInt16LE(&centralDirectory, 0)
            appendUInt16LE(&centralDirectory, 0)
            appendUInt16LE(&centralDirectory, 0)
            appendUInt32LE(&centralDirectory, 0)
            appendUInt32LE(&centralDirectory, localOffset)
            centralDirectory.append(nameBytes)
        }

        let cdOffset = UInt32(archive.count)
        let cdSize = UInt32(centralDirectory.count)
        archive.append(centralDirectory)

        // End of Central Directory
        appendUInt32LE(&archive, 0x06054B50)
        appendUInt16LE(&archive, 0)
        appendUInt16LE(&archive, 0)
        appendUInt16LE(&archive, UInt16(entries.count))
        appendUInt16LE(&archive, UInt16(entries.count))
        appendUInt32LE(&archive, cdSize)
        appendUInt32LE(&archive, cdOffset)
        appendUInt16LE(&archive, 0)
        return archive
    }

    private static func rawDeflate(_ input: Data) throws -> Data {
        if input.isEmpty { return Data() }
        let dstCapacity = max(1024, input.count + 1024)
        var dst = [UInt8](repeating: 0, count: dstCapacity)
        let written: Int = input.withUnsafeBytes { rawSrc in
            guard let srcPtr = rawSrc.bindMemory(to: UInt8.self).baseAddress else { return 0 }
            return dst.withUnsafeMutableBufferPointer { dstBuf in
                compression_encode_buffer(
                    dstBuf.baseAddress!,
                    dstCapacity,
                    srcPtr,
                    input.count,
                    nil,
                    COMPRESSION_ZLIB
                )
            }
        }
        guard written > 0 else {
            throw NSError(domain: "TestFixtureFactory", code: 5)
        }
        return Data(dst[0..<written])
    }

    private static func appendUInt16LE(_ data: inout Data, _ value: UInt16) {
        data.append(UInt8(value & 0xFF))
        data.append(UInt8((value >> 8) & 0xFF))
    }

    private static func appendUInt32LE(_ data: inout Data, _ value: UInt32) {
        data.append(UInt8(value & 0xFF))
        data.append(UInt8((value >> 8) & 0xFF))
        data.append(UInt8((value >> 16) & 0xFF))
        data.append(UInt8((value >> 24) & 0xFF))
    }
}

// MARK: - 12 Local Tools Comprehensive Test Suite

final class ClientToolsTwelveToolsTests: XCTestCase {
    private var rootDir: URL!
    private var outsideDir: URL!

    override func setUpWithError() throws {
        try super.setUpWithError()
        let base = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-12tools-\(UUID().uuidString)", isDirectory: true)
        rootDir = base.appendingPathComponent("Workspace", isDirectory: true)
        outsideDir = base.appendingPathComponent("Outside", isDirectory: true)
        try FileManager.default.createDirectory(at: rootDir, withIntermediateDirectories: true)
        try FileManager.default.createDirectory(at: outsideDir, withIntermediateDirectories: true)
    }

    override func tearDownWithError() throws {
        if let rootDir {
            try? FileManager.default.removeItem(at: rootDir.deletingLastPathComponent())
        }
        try super.tearDownWithError()
    }

    private func fullPolicy(mode: ClientPermissionMode = .tiered, confirmHighRiskShell: Bool = true) -> LocalToolsRuntimePolicy {
        LocalToolsRuntimePolicy(
            permissionMode: mode,
            confirmHighRiskShell: confirmHighRiskShell,
            allowScreenCapture: true,
            allowClipboardRead: true,
            allowClipboardWrite: true,
            allowFileRead: true,
            allowFileWrite: true,
            allowOpenResource: true,
            allowShellExec: true,
            allowBrowserAutomation: true,
            actionsUnifiedV220: true
        )
    }

    // MARK: - 1. screen_capture

    func testScreenCapturePreflightFallbackBudgetAndBusyMapping() async throws {
        let pngBytes = try TestFixtureFactory.makeSolidPNG(width: 1400, height: 900)
        let compressed = try ImageBudgetCompressor.compressToBudget(imageData: pngBytes)

        // 1a. Silent TCC preflight denied -> permission_required without prompting OS.
        let deniedCap = MockScreenCapturer(granted: false) { _ in
            XCTFail("capture() must not be called when preflight is denied")
            return ScreenCaptureResult(image: compressed, regionActual: .full)
        }
        let policy = fullPolicy()
        let deniedDispatcher = ToolDispatcher(
            policyProvider: { policy },
            screenCapturer: deniedCap
        )
        let deniedRes = await deniedDispatcher.execute(
            WSToolInvokePayload(callID: "sc-1", toolName: "screen_capture")
        ) { _ in }
        XCTAssertFalse(deniedRes.ok)
        XCTAssertEqual(deniedRes.errorCode, "permission_required")
        XCTAssertEqual(deniedRes.uiMeta?["permission_required"]?.stringValue, "screen_recording")

        // 1b. window region with zero non-Fairy windows -> degrades to full with fallback_note & <= 500 KiB.
        let fallbackCap = MockScreenCapturer(granted: true, windowIDs: []) { region in
            XCTAssertEqual(region, .full(displayID: nil))
            return ScreenCaptureResult(image: compressed, regionActual: .full)
        }
        let fallbackDispatcher = ToolDispatcher(
            policyProvider: { policy },
            screenCapturer: fallbackCap
        )
        let fallbackRes = await fallbackDispatcher.execute(
            WSToolInvokePayload(
                callID: "sc-2",
                toolName: "screen_capture",
                arguments: .object(["region": .string("window")])
            )
        ) { _ in }
        XCTAssertTrue(fallbackRes.ok)
        XCTAssertEqual(fallbackRes.mediaType, "image/jpeg")
        XCTAssertEqual(fallbackRes.regionActual, "full")
        XCTAssertNotNil(fallbackRes.fallbackNote)
        let decodedJPEG = try XCTUnwrap(Data(base64Encoded: try XCTUnwrap(fallbackRes.imageBase64)))
        XCTAssertLessThanOrEqual(decodedJPEG.count, 500 * 1024)

        // 1c. capture_busy circuit breaker error mapping.
        let busyCap = MockScreenCapturer(granted: true) { _ in
            throw ScreenCaptureError.captureBusy(operation: "capture_display", elapsedSeconds: 8.2)
        }
        let busyDispatcher = ToolDispatcher(
            policyProvider: { policy },
            screenCapturer: busyCap
        )
        let busyRes = await busyDispatcher.execute(
            WSToolInvokePayload(callID: "sc-3", toolName: "screen_capture")
        ) { _ in }
        XCTAssertFalse(busyRes.ok)
        XCTAssertEqual(busyRes.errorCode, "capture_busy")
    }

    // MARK: - 2 & 3. clipboard_read & clipboard_write

    func testClipboardRead3070ImageEmptyAndWriteApprovalLimit() async throws {
        let mockClipboard = MockClipboardProvider()
        let policy = fullPolicy(mode: .tiered)
        let dispatcher = ToolDispatcher(
            policyProvider: { policy },
            clipboard: mockClipboard
        )

        // Empty clipboard -> ok = true, content = ""
        let emptyRes = await dispatcher.execute(
            WSToolInvokePayload(callID: "cb-0", toolName: "clipboard_read")
        ) { _ in }
        XCTAssertTrue(emptyRes.ok)
        XCTAssertEqual(emptyRes.content, "")

        // 30/70 truncation on 40,000-rune string
        let headMarker = "HEAD_MARKER_"
        let tailMarker = "_TAIL_MARKER"
        let hugeText = headMarker + String(repeating: "A", count: 40_000) + tailMarker
        mockClipboard.setText(hugeText)
        let textRes = await dispatcher.execute(
            WSToolInvokePayload(callID: "cb-1", toolName: "clipboard_read")
        ) { _ in }
        XCTAssertTrue(textRes.ok)
        XCTAssertEqual(textRes.outputTruncated, true)
        XCTAssertTrue(textRes.content?.hasPrefix(headMarker) == true)
        XCTAssertTrue(textRes.content?.hasSuffix(tailMarker) == true)
        XCTAssertTrue(textRes.content?.contains("30% head") == true)

        // Image clipboard -> compressed JPEG <= 500 KiB
        mockClipboard.setImageData(try TestFixtureFactory.makeSolidPNG(width: 800, height: 600))
        let imgRes = await dispatcher.execute(
            WSToolInvokePayload(callID: "cb-2", toolName: "clipboard_read")
        ) { _ in }
        XCTAssertTrue(imgRes.ok)
        XCTAssertEqual(imgRes.mediaType, "image/jpeg")
        let imgBytes = try XCTUnwrap(Data(base64Encoded: try XCTUnwrap(imgRes.imageBase64)))
        XCTAssertLessThanOrEqual(imgBytes.count, 500 * 1024)

        // clipboard_write: tiered mode rejects missing approval_id even if remote sends permission_mode = allow_all!
        let unapprovedWrite = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "cb-3",
                toolName: "clipboard_write",
                arguments: .object(["text": .string("hello")]),
                permissionMode: .allowAll
            )
        ) { _ in }
        XCTAssertFalse(unapprovedWrite.ok)
        XCTAssertEqual(unapprovedWrite.errorCode, "approval_required")

        // clipboard_write: rejects > 200,000 runes
        let tooLargeWrite = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "cb-4",
                approvalID: "apr-cb-4",
                toolName: "clipboard_write",
                arguments: .object(["text": .string(String(repeating: "x", count: 200_001))])
            )
        ) { _ in }
        XCTAssertFalse(tooLargeWrite.ok)
        XCTAssertEqual(tooLargeWrite.errorCode, "too_large")

        // clipboard_write: succeeds with approval_id
        let okWrite = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "cb-5",
                approvalID: "apr-cb-5",
                toolName: "clipboard_write",
                arguments: .object(["text": .string("copied-ok")])
            )
        ) { _ in }
        XCTAssertTrue(okWrite.ok)
        let savedText = await mockClipboard.readText()
        XCTAssertEqual(savedText, "copied-ok")
    }

    // MARK: - 4. open_resource

    func testOpenResourceSecurityURLAppFileRevealAndApproval() async throws {
        let opener = MockWorkspaceOpener()
        let sampleFile = rootDir.appendingPathComponent("note.txt")
        try "hello".write(to: sampleFile, atomically: true, encoding: .utf8)
        let secretEnv = rootDir.appendingPathComponent(".env")
        try "SECRET=1".write(to: secretEnv, atomically: true, encoding: .utf8)
        let outsideFile = outsideDir.appendingPathComponent("outside.txt")
        try "nope".write(to: outsideFile, atomically: true, encoding: .utf8)

        let policy = fullPolicy(mode: .tiered)
        let dispatcher = ToolDispatcher(
            policyProvider: { policy },
            workspaceOpener: opener
        )

        // Missing approval_id blocked in tiered mode.
        let unapproved = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "or-0",
                toolName: "open_resource",
                arguments: .object(["action": .string("url"), "target": .string("https://example.com")])
            )
        ) { _ in }
        XCTAssertFalse(unapproved.ok)
        XCTAssertEqual(unapproved.errorCode, "approval_required")

        // Unsafe URLs rejected (javascript:, file:, userinfo spoofing).
        for badURL in ["javascript:alert(1)", "file:///etc/passwd", "https://trusted.com@evil.com/path", "ssh://host"] {
            let res = await dispatcher.execute(
                WSToolInvokePayload(
                    callID: "or-bad-url",
                    approvalID: "apr-1",
                    toolName: "open_resource",
                    arguments: .object(["action": .string("url"), "target": .string(badURL)])
                )
            ) { _ in }
            XCTAssertFalse(res.ok, "Expected \(badURL) to be rejected")
            XCTAssertEqual(res.errorCode, "unsafe_url")
        }

        // Valid HTTPS URL succeeds.
        let okURL = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "or-url",
                approvalID: "apr-2",
                toolName: "open_resource",
                arguments: .object(["action": .string("url"), "target": .string("https://example.com/docs")])
            )
        ) { _ in }
        XCTAssertTrue(okURL.ok)
        XCTAssertEqual(opener.openedURLs.last?.absoluteString, "https://example.com/docs")

        // Unsafe app names rejected.
        for badApp in ["-a", "Notes;rm -rf /", "../Finder", "Bad/App"] {
            let res = await dispatcher.execute(
                WSToolInvokePayload(
                    callID: "or-bad-app",
                    approvalID: "apr-3",
                    toolName: "open_resource",
                    arguments: .object(["action": .string("app"), "target": .string(badApp)])
                )
            ) { _ in }
            XCTAssertFalse(res.ok, "Expected \(badApp) to be rejected")
            XCTAssertEqual(res.errorCode, "unsafe_app")
        }

        // Valid app launch succeeds via opener.
        let okApp = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "or-app",
                approvalID: "apr-4",
                toolName: "open_resource",
                arguments: .object(["action": .string("app"), "target": .string("Notes")])
            )
        ) { _ in }
        XCTAssertTrue(okApp.ok)
        XCTAssertEqual(opener.launchedApps, ["Notes"])

        // Normal local files open & reveal cleanly across full directories; .env & symlink to .env blocked.
        let okReveal = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "or-reveal",
                approvalID: "apr-5",
                toolName: "open_resource",
                arguments: .object(["action": .string("reveal"), "target": .string(sampleFile.path)])
            )
        ) { _ in }
        XCTAssertTrue(okReveal.ok)
        XCTAssertEqual(
            URL(fileURLWithPath: try XCTUnwrap(okReveal.revealPath)).resolvingSymlinksInPath().path,
            sampleFile.resolvingSymlinksInPath().path
        )
        XCTAssertEqual(opener.revealedFiles.count, 1)

        let outsideRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "or-outside",
                approvalID: "apr-6",
                toolName: "open_resource",
                arguments: .object(["action": .string("file"), "target": .string(outsideFile.path)])
            )
        ) { _ in }
        XCTAssertTrue(outsideRes.ok, "Non-sensitive local files are accessible without directory whitelist")

        let envRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "or-env",
                approvalID: "apr-7",
                toolName: "open_resource",
                arguments: .object(["action": .string("file"), "target": .string(secretEnv.path)])
            )
        ) { _ in }
        XCTAssertFalse(envRes.ok)
        XCTAssertEqual(envRes.errorCode, "sensitive_file_blocked")

        let envSymlink = rootDir.appendingPathComponent("harmless_link.txt")
        try FileManager.default.createSymbolicLink(at: envSymlink, withDestinationURL: secretEnv)
        let envSymlinkRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "or-env-sym",
                approvalID: "apr-8",
                toolName: "open_resource",
                arguments: .object(["action": .string("file"), "target": .string(envSymlink.path)])
            )
        ) { _ in }
        XCTAssertFalse(envSymlinkRes.ok)
        XCTAssertEqual(envSymlinkRes.errorCode, "sensitive_file_blocked")
    }

    // MARK: - 5 & 6. file_glob & file_grep

    func testFileGlobAndFileGrepSkipSensitiveBinaryAndEscapingSymlinks() async throws {
        let srcDir = rootDir.appendingPathComponent("src", isDirectory: true)
        let ignoredDir = rootDir.appendingPathComponent("node_modules", isDirectory: true)
        try FileManager.default.createDirectory(at: srcDir, withIntermediateDirectories: true)
        try FileManager.default.createDirectory(at: ignoredDir, withIntermediateDirectories: true)

        try "alpha\nFIND_ME_HERE token\nomega\n".write(
            to: srcDir.appendingPathComponent("app.swift"),
            atomically: true,
            encoding: .utf8
        )
        try "FIND_ME_HERE in ignored dir".write(
            to: ignoredDir.appendingPathComponent("dep.swift"),
            atomically: true,
            encoding: .utf8
        )
        try "FIND_ME_HERE in secret env".write(
            to: rootDir.appendingPathComponent(".env"),
            atomically: true,
            encoding: .utf8
        )
        // Binary file with NUL bytes containing the search text must be skipped by grep.
        try Data([0x00, 0x01, 0x02] + Array("FIND_ME_HERE".utf8)).write(
            to: srcDir.appendingPathComponent("blob.bin")
        )
        // Symlink pointing to sensitive file must be skipped by glob & grep.
        let sensitiveTarget = outsideDir.appendingPathComponent(".env")
        try "FIND_ME_HERE escaped".write(to: sensitiveTarget, atomically: true, encoding: .utf8)
        try FileManager.default.createSymbolicLink(
            at: srcDir.appendingPathComponent("escape_link.swift"),
            withDestinationURL: sensitiveTarget
        )

        let policy = fullPolicy()
        let dispatcher = ToolDispatcher(policyProvider: { policy })

        let globRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "fg-1",
                toolName: "file_glob",
                arguments: .object(["path": .string(rootDir.path), "pattern": .string("**/*.swift")])
            )
        ) { _ in }
        XCTAssertTrue(globRes.ok)
        XCTAssertTrue(globRes.content?.contains("src/app.swift") == true)
        XCTAssertFalse(globRes.content?.contains("node_modules") == true)
        XCTAssertFalse(globRes.content?.contains("escape_link.swift") == true)

        let grepRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "gr-1",
                toolName: "file_grep",
                arguments: .object(["path": .string(rootDir.path), "query": .string("FIND_ME_HERE")])
            )
        ) { _ in }
        XCTAssertTrue(grepRes.ok)
        XCTAssertTrue(grepRes.content?.contains("src/app.swift:2") == true)
        XCTAssertTrue(grepRes.content?.contains("> L2: FIND_ME_HERE token") == true)
        XCTAssertFalse(grepRes.content?.contains(".env") == true)
        XCTAssertFalse(grepRes.content?.contains("node_modules") == true)
        XCTAssertFalse(grepRes.content?.contains("blob.bin") == true)
        XCTAssertFalse(grepRes.content?.contains("escape_link.swift") == true)
    }

    // MARK: - 7. file_read (Text L0001:, PDFKit, DOCX + Anti-ZIP-Bomb/Anti-XXE, Image)

    func testFileReadTextPDFDocxZipBombAndImage() async throws {
        let policy = fullPolicy()
        let dispatcher = ToolDispatcher(policyProvider: { policy })

        // 7a. Text pagination with L0001: numbering
        let textURL = rootDir.appendingPathComponent("code.txt")
        try "line1\nline2\nline3\nline4\n".write(to: textURL, atomically: true, encoding: .utf8)
        let textRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "fr-text",
                toolName: "file_read",
                arguments: .object(["path": .string(textURL.path), "offset": .int(2), "limit": .int(2)])
            )
        ) { _ in }
        XCTAssertTrue(textRes.ok)
        XCTAssertTrue(textRes.content?.contains("L0002: line2") == true)
        XCTAssertTrue(textRes.content?.contains("L0003: line3") == true)
        XCTAssertFalse(textRes.content?.contains("L0004:") == true)

        // 7b. Native PDFKit extraction with page_start / page_end
        let pdfData = try TestFixtureFactory.makePDF(pages: ["Alpha Page One", "Beta Page Two", "Gamma Page Three"])
        let pdfURL = rootDir.appendingPathComponent("spec.pdf")
        try pdfData.write(to: pdfURL)
        let pdfRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "fr-pdf",
                toolName: "file_read",
                arguments: .object([
                    "path": .string(pdfURL.path),
                    "page_start": .int(2),
                    "page_end": .int(2),
                ])
            )
        ) { _ in }
        XCTAssertTrue(pdfRes.ok)
        XCTAssertTrue(pdfRes.content?.contains("Beta Page Two") == true)
        XCTAssertFalse(pdfRes.content?.contains("Alpha Page One") == true)

        // 7c. Pure-Swift Deflate DOCX extraction (paragraphs + table)
        let docXML = """
        <?xml version="1.0" encoding="UTF-8"?>
        <w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
          <w:body>
            <w:p><w:r><w:t>Hello Fairy DOCX</w:t></w:r></w:p>
            <w:tbl>
              <w:tr>
                <w:tc><w:p><w:r><w:t>ColA</w:t></w:r></w:p></w:tc>
                <w:tc><w:p><w:r><w:t>ColB</w:t></w:r></w:p></w:tc>
              </w:tr>
            </w:tbl>
          </w:body>
        </w:document>
        """
        let docxData = try TestFixtureFactory.makeZipArchive(entries: [
            (name: "word/document.xml", content: Data(docXML.utf8), deflate: true, spoofUncompressedSize: nil),
        ])
        let docxURL = rootDir.appendingPathComponent("brief.docx")
        try docxData.write(to: docxURL)
        let docxRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "fr-docx",
                toolName: "file_read",
                arguments: .object(["path": .string(docxURL.path)])
            )
        ) { _ in }
        XCTAssertTrue(docxRes.ok, "DOCX read failed: \(docxRes.errorMessage ?? "")")
        XCTAssertTrue(docxRes.content?.contains("Hello Fairy DOCX") == true)
        XCTAssertTrue(docxRes.content?.contains("| ColA | ColB |") == true)

        // 7d. DOCX ZIP bomb (spoofed > 8 MiB entry) and traversal path rejected.
        let bombData = try TestFixtureFactory.makeZipArchive(entries: [
            (name: "word/document.xml", content: Data("tiny".utf8), deflate: true, spoofUncompressedSize: 9 * 1024 * 1024),
        ])
        let bombDocxURL = rootDir.appendingPathComponent("bomb.docx")
        try bombData.write(to: bombDocxURL)
        let bombRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "fr-bomb",
                toolName: "file_read",
                arguments: .object(["path": .string(bombDocxURL.path)])
            )
        ) { _ in }
        XCTAssertFalse(bombRes.ok)
        XCTAssertEqual(bombRes.errorCode, "docx_parse_failed")

        let traversalData = try TestFixtureFactory.makeZipArchive(entries: [
            (name: "../evil.xml", content: Data("x".utf8), deflate: false, spoofUncompressedSize: nil),
            (name: "word/document.xml", content: Data(docXML.utf8), deflate: false, spoofUncompressedSize: nil),
        ])
        let travDocxURL = rootDir.appendingPathComponent("trav.docx")
        try traversalData.write(to: travDocxURL)
        let travRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "fr-trav",
                toolName: "file_read",
                arguments: .object(["path": .string(travDocxURL.path)])
            )
        ) { _ in }
        XCTAssertFalse(travRes.ok)
        XCTAssertEqual(travRes.errorCode, "docx_parse_failed")

        // 7e. Image read compressed <= 500 KiB
        let pngURL = rootDir.appendingPathComponent("chart.png")
        try TestFixtureFactory.makeSolidPNG(width: 900, height: 600).write(to: pngURL)
        let imgRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "fr-img",
                toolName: "file_read",
                arguments: .object(["path": .string(pngURL.path)])
            )
        ) { _ in }
        XCTAssertTrue(imgRes.ok)
        XCTAssertEqual(imgRes.mediaType, "image/jpeg")
        let jpegBytes = try XCTUnwrap(Data(base64Encoded: try XCTUnwrap(imgRes.imageBase64)))
        XCTAssertLessThanOrEqual(jpegBytes.count, 500 * 1024)
    }

    // MARK: - 8 & 9. file_write & file_edit (dry_run_diff, __absent__, CAS hash_mismatch, 3-level match, symlink defense)

    func testFileWriteAndEditDryRunCASThreeLevelMatchAndSymlinkDefense() async throws {
        let policy = fullPolicy(mode: .tiered)
        let dispatcher = ToolDispatcher(policyProvider: { policy })

        let helloURL = rootDir.appendingPathComponent("nested/hello.txt")

        // 8a. file_write dry_run_diff on new file -> __absent__ + unified diff (no approval_id needed for read-only dry_run_diff).
        let dryWrite = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "fw-dry",
                toolName: "file_write",
                mode: "dry_run_diff",
                arguments: .object([
                    "path": .string(helloURL.path),
                    "content": .string("line A\nline B\n"),
                ])
            )
        ) { _ in }
        XCTAssertTrue(dryWrite.ok)
        XCTAssertEqual(dryWrite.operationKind, "create")
        XCTAssertEqual(dryWrite.expectedHash, "__absent__")
        XCTAssertEqual(dryWrite.linesAdded, 2)
        XCTAssertTrue(dryWrite.diffPreview?.contains("+line A") == true)
        XCTAssertFalse(FileManager.default.fileExists(atPath: helloURL.path))

        // 8b. file_write commit without approval_id blocked in tiered mode.
        let unapprovedCommit = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "fw-no-apr",
                toolName: "file_write",
                mode: "commit",
                expectedHash: "__absent__",
                arguments: .object([
                    "path": .string(helloURL.path),
                    "content": .string("line A\nline B\n"),
                ])
            )
        ) { _ in }
        XCTAssertFalse(unapprovedCommit.ok)
        XCTAssertEqual(unapprovedCommit.errorCode, "approval_required")

        // 8c. file_write commit with approval_id + expected_hash succeeds atomically.
        let commitWrite = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "fw-commit",
                approvalID: "apr-fw-1",
                toolName: "file_write",
                mode: "commit",
                expectedHash: "__absent__",
                arguments: .object([
                    "path": .string(helloURL.path),
                    "content": .string("line A  \r\nline B\r\n"),
                ])
            )
        ) { _ in }
        XCTAssertTrue(commitWrite.ok)
        XCTAssertEqual(commitWrite.operationKind, "create")

        // 8d. file_write rejects symlink escaping to sensitive file (.env) or system target (/etc/passwd).
        let evilLink = rootDir.appendingPathComponent("escape_write.txt")
        try FileManager.default.createSymbolicLink(
            at: evilLink,
            withDestinationURL: outsideDir.appendingPathComponent(".env")
        )
        let symlinkRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "fw-sym",
                approvalID: "apr-fw-2",
                toolName: "file_write",
                mode: "commit",
                arguments: .object([
                    "path": .string(evilLink.path),
                    "content": .string("bad"),
                ])
            )
        ) { _ in }
        XCTAssertFalse(symlinkRes.ok)
        XCTAssertEqual(symlinkRes.errorCode, "sensitive_file_blocked")

        // 9a. file_edit dry_run_diff using Level-3 trailing-whitespace + CRLF match!
        let dryEdit = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "fe-dry",
                toolName: "file_edit",
                mode: "dry_run_diff",
                arguments: .object([
                    "path": .string(helloURL.path),
                    "old_text": .string("line A\nline B"),
                    "new_text": .string("line A\nline C"),
                ])
            )
        ) { _ in }
        XCTAssertTrue(dryEdit.ok)
        XCTAssertEqual(dryEdit.operationKind, "edit")
        let initialHash = try XCTUnwrap(dryEdit.expectedHash)
        XCTAssertTrue(dryEdit.diffPreview?.contains("+line C") == true)

        // 9b. Stale expected_hash triggers hash_mismatch.
        let mismatchEdit = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "fe-cas",
                approvalID: "apr-fe-1",
                toolName: "file_edit",
                mode: "commit",
                expectedHash: "0000000000000000",
                arguments: .object([
                    "path": .string(helloURL.path),
                    "old_text": .string("line A\nline B"),
                    "new_text": .string("line A\nline C"),
                ])
            )
        ) { _ in }
        XCTAssertFalse(mismatchEdit.ok)
        XCTAssertEqual(mismatchEdit.errorCode, "hash_mismatch")

        // 9c. Matching expected_hash commits cleanly.
        let commitEdit = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "fe-commit",
                approvalID: "apr-fe-2",
                toolName: "file_edit",
                mode: "commit",
                expectedHash: initialHash,
                arguments: .object([
                    "path": .string(helloURL.path),
                    "old_text": .string("line A\nline B"),
                    "new_text": .string("line A\nline C"),
                ])
            )
        ) { _ in }
        XCTAssertTrue(commitEdit.ok)
        let editedOnDisk = try String(contentsOf: helloURL, encoding: .utf8)
        XCTAssertTrue(editedOnDisk.contains("line C"))

        // 9d. Ambiguous old_text -> old_text_ambiguous; missing -> old_text_not_found.
        let dupURL = rootDir.appendingPathComponent("dup.txt")
        try "repeat\nrepeat\n".write(to: dupURL, atomically: true, encoding: .utf8)
        let ambigRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "fe-ambig",
                toolName: "file_edit",
                mode: "dry_run_diff",
                arguments: .object([
                    "path": .string(dupURL.path),
                    "old_text": .string("repeat"),
                    "new_text": .string("once"),
                ])
            )
        ) { _ in }
        XCTAssertFalse(ambigRes.ok)
        XCTAssertEqual(ambigRes.errorCode, "old_text_ambiguous")

        let notFoundRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "fe-miss",
                toolName: "file_edit",
                mode: "dry_run_diff",
                arguments: .object([
                    "path": .string(dupURL.path),
                    "old_text": .string("does-not-exist"),
                    "new_text": .string("x"),
                ])
            )
        ) { _ in }
        XCTAssertFalse(notFoundRes.ok)
        XCTAssertEqual(notFoundRes.errorCode, "old_text_not_found")
    }

    // MARK: - 10, 11, 12. shell_exec, shell_output, shell_kill (Anti-64 KiB Pipe Deadlock, Dual-Token, Env Sanitize, 4-Session Cap, RingBuffer, Bot Isolation, Zero Orphans)

    func testShellConcurrent128KiBStdoutStderrNoDeadlockAndANSIAndEnvSanitize() async throws {
        // Inject sensitive env vars into current process temporarily? Even better: verify __CFBundleIdentifier
        // and FAIRY_ / _SECRET stripping via ShellRisk.sanitizeShellEnv + real spawned shell env check.
        let policy = fullPolicy(mode: .allowAll, confirmHighRiskShell: true)
        let dispatcher = ToolDispatcher(
            policyProvider: { policy },
            shellConfig: ShellToolManagerConfig(progressInterval: 0.05, silentHeartbeatInterval: 0.1)
        )

        // 10a. Write >128 KiB to stdout AND >128 KiB to stderr concurrently from the same command!
        // If stdout and stderr were drained sequentially, the 64 KiB macOS pipe buffer would deadlock.
        let heavyCmd = """
        python3 -c 'import sys
        out = ("OUT_" + "X"*1000 + "\\n") * 140
        err = ("\\x1b[31mERR_" + "Y"*1000 + "\\x1b[0m\\n") * 140
        sys.stdout.write(out); sys.stdout.flush()
        sys.stderr.write(err); sys.stderr.flush()
        '
        """
        let progressCount = OSAllocatedUnfairLock(initialState: 0)
        let res = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "sh-128k",
                approvalID: "apr-sh-1",
                approvalToken: "tok-sh-1",
                botID: "bot-1",
                toolName: "shell_exec",
                arguments: .object([
                    "command": .string(heavyCmd),
                    "timeout_seconds": .int(10),
                ])
            )
        ) { _ in
            progressCount.withLock { $0 += 1 }
        }

        XCTAssertTrue(res.ok, "128 KiB concurrent stdout+stderr failed: \(res.errorMessage ?? "")")
        XCTAssertEqual(res.exitCode, 0)
        let content = try XCTUnwrap(res.content)
        XCTAssertTrue(content.contains("OUT_XXXX"), "stdout content missing")
        XCTAssertTrue(content.contains("[stderr] ERR_YYYY"), "stderr [stderr] prefix missing")
        XCTAssertFalse(content.contains("\u{1B}[31m"), "ANSI escape codes must be stripped")
        XCTAssertEqual(res.outputTruncated, true)

        // 10b. Verify __CFBundleIdentifier is absent from child shell environment.
        let envRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "sh-env",
                approvalID: "apr-sh-2",
                approvalToken: "tok-sh-2",
                botID: "bot-1",
                toolName: "shell_exec",
                arguments: .object([
                    "command": .string("env"),
                    "timeout_seconds": .int(5),
                ])
            )
        ) { _ in }
        XCTAssertTrue(envRes.ok)
        XCTAssertFalse(envRes.content?.contains("__CFBundleIdentifier=") == true)
        XCTAssertFalse(envRes.content?.contains("OPENAI_API_KEY=") == true)

        await dispatcher.shutdown()
    }

    func testShellDualTokenGuardFourSessionCapBotIsolationRingBufferAndZeroOrphanTreeKill() async throws {
        // 1. Dual-token guard in tiered mode + high-risk guard even in allow_all mode.
        let tieredPolicy = fullPolicy(mode: .tiered, confirmHighRiskShell: true)
        let tieredDispatcher = ToolDispatcher(
            policyProvider: { tieredPolicy }
        )
        let missingToken = await tieredDispatcher.execute(
            WSToolInvokePayload(
                callID: "sh-dt-1",
                approvalID: "apr-only",
                approvalToken: nil,
                toolName: "shell_exec",
                arguments: .object(["command": .string("echo hi")])
            )
        ) { _ in }
        XCTAssertFalse(missingToken.ok)
        XCTAssertEqual(missingToken.errorCode, "approval_required")

        let allowAllHighRiskPolicy = fullPolicy(mode: .allowAll, confirmHighRiskShell: true)
        let allowAllHighRisk = ToolDispatcher(
            policyProvider: { allowAllHighRiskPolicy }
        )
        let unapprovedHighRisk = await allowAllHighRisk.execute(
            WSToolInvokePayload(
                callID: "sh-hr-1",
                toolName: "shell_exec",
                arguments: .object(["command": .string("rm -rf ./tmp_dir")])
            )
        ) { _ in }
        XCTAssertFalse(unapprovedHighRisk.ok)
        XCTAssertEqual(unapprovedHighRisk.errorCode, "high_risk_approval_required")

        // 2. RingBuffer 2 MiB wrap-around & cursor tracking test.
        let smallRing = ShellRingBuffer(capacity: 2048)
        smallRing.append(String(repeating: "A", count: 1500))
        smallRing.append(String(repeating: "B", count: 1500))
        let (chunk, nextCursor, dropped) = smallRing.readFrom(cursor: 0, limitBytes: 4096)
        XCTAssertTrue(dropped, "Reading stale cursor 0 after wrap-around must set truncated_head = true")
        XCTAssertEqual(nextCursor, 3000)
        XCTAssertEqual(chunk.utf8.count, 2048)
        XCTAssertTrue(chunk.hasSuffix(String(repeating: "B", count: 1500)))

        // 3. Background sessions: 4-session cap, bot_id isolation, and -pgid process tree kill (0 orphans).
        let bgPolicy = fullPolicy(mode: .allowAll, confirmHighRiskShell: false)
        let dispatcher = ToolDispatcher(
            policyProvider: { bgPolicy }
        )
        defer {
            Task { await dispatcher.shutdown() }
        }

        let pidFile = rootDir.appendingPathComponent("grandchild.pid")
        let treeCmd = "sleep 60 & echo $! > \"\(pidFile.path)\"; echo TREE_READY; wait"

        let bg1 = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "sh-bg-1",
                botID: "bot-owner",
                toolName: "shell_exec",
                arguments: .object(["command": .string(treeCmd), "background": .bool(true)])
            )
        ) { _ in }
        XCTAssertTrue(bg1.ok)
        let session1 = try XCTUnwrap(bg1.sessionID)

        // Start 3 more background sessions to hit the 4-session cap.
        var extraSessions: [String] = []
        for idx in 2...4 {
            let res = await dispatcher.execute(
                WSToolInvokePayload(
                    callID: "sh-bg-\(idx)",
                    botID: "bot-owner",
                    toolName: "shell_exec",
                    arguments: .object(["command": .string("sleep 60"), "background": .bool(true)])
                )
            ) { _ in }
            XCTAssertTrue(res.ok, "Session \(idx) should start within 4-session limit")
            extraSessions.append(try XCTUnwrap(res.sessionID))
        }

        // 5th concurrent session MUST be rejected with session_limit_exceeded.
        let fifth = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "sh-bg-5",
                botID: "bot-owner",
                toolName: "shell_exec",
                arguments: .object(["command": .string("sleep 60"), "background": .bool(true)])
            )
        ) { _ in }
        XCTAssertFalse(fifth.ok)
        XCTAssertEqual(fifth.errorCode, "session_limit_exceeded")

        // Wait until grandchild PID file is written and TREE_READY appears in shell_output.
        var grandchildPID: pid_t = 0
        for _ in 0..<40 {
            if let pidText = try? String(contentsOf: pidFile, encoding: .utf8).trimmingCharacters(in: .whitespacesAndNewlines),
               let parsed = Int32(pidText), parsed > 0
            {
                grandchildPID = parsed
                break
            }
            try? await Task.sleep(nanoseconds: 50_000_000)
        }
        XCTAssertGreaterThan(grandchildPID, 0, "Grandchild sleep process should have started")
        XCTAssertTrue(ProcessGroupRunner.isProcessAlive(pid: grandchildPID))

        // Cross-bot isolation: another bot CANNOT read or kill bot-owner's session!
        let crossRead = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "sh-xread",
                botID: "bot-intruder",
                toolName: "shell_output",
                arguments: .object(["session_id": .string(session1), "cursor": .int(0)])
            )
        ) { _ in }
        XCTAssertFalse(crossRead.ok)
        XCTAssertEqual(crossRead.errorCode, "permission_denied")

        let crossKill = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "sh-xkill",
                botID: "bot-intruder",
                toolName: "shell_kill",
                arguments: .object(["session_id": .string(session1)])
            )
        ) { _ in }
        XCTAssertFalse(crossKill.ok)
        XCTAssertEqual(crossKill.errorCode, "permission_denied")

        // Owner reads output via shell_output.
        let ownerRead = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "sh-oread",
                botID: "bot-owner",
                toolName: "shell_output",
                arguments: .object(["session_id": .string(session1), "cursor": .int(0)])
            )
        ) { _ in }
        XCTAssertTrue(ownerRead.ok)
        XCTAssertTrue(ownerRead.content?.contains("TREE_READY") == true)

        // Owner kills session1 via shell_kill -> BOTH shell leader AND grandchild sleep MUST die (0 orphans)!
        let ownerKill = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "sh-okill",
                botID: "bot-owner",
                toolName: "shell_kill",
                arguments: .object(["session_id": .string(session1)])
            )
        ) { _ in }
        XCTAssertTrue(ownerKill.ok)
        XCTAssertFalse(
            ProcessGroupRunner.isProcessAlive(pid: grandchildPID),
            "Grandchild PID \(grandchildPID) survived shell_kill — orphan process leaked!"
        )

        // Clean up remaining extra sessions cleanly.
        await dispatcher.shutdown()
        let remaining = await dispatcher.shellManager.activeSessionCount()
        XCTAssertEqual(remaining, 0)
    }

    // MARK: - Red-Team #4: Foreground shell_exec Timeout (< 2.5s, Zero Deadlock, Zero Orphans)

    func testRedTeamForegroundShellTimeoutCompletesFastAndZeroOrphans() async throws {
        let policy = fullPolicy(mode: .allowAll, confirmHighRiskShell: false)
        let dispatcher = ToolDispatcher(
            policyProvider: { policy },
            shellConfig: ShellToolManagerConfig(progressInterval: 0.05, silentHeartbeatInterval: 0.1)
        )
        defer { Task { await dispatcher.shutdown() } }

        let pidFile = rootDir.appendingPathComponent("timeout_child.pid")
        let cmd = "sleep 30 & echo $! > \"\(pidFile.path)\"; sleep 30"

        let start = Date()
        let res = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "rt-sh-timeout",
                botID: "bot-rt",
                toolName: "shell_exec",
                arguments: .object([
                    "command": .string(cmd),
                    "timeout_seconds": .int(1),
                ])
            )
        ) { _ in }
        let elapsed = Date().timeIntervalSince(start)

        XCTAssertFalse(res.ok)
        XCTAssertEqual(res.errorCode, "timeout")
        XCTAssertLessThan(elapsed, 2.5, "Foreground shell_exec timeout must not deadlock (took \(elapsed)s)")

        let pidText = try String(contentsOf: pidFile, encoding: .utf8).trimmingCharacters(in: .whitespacesAndNewlines)
        let childPID = try XCTUnwrap(Int32(pidText))
        XCTAssertGreaterThan(childPID, 0)
        XCTAssertFalse(
            ProcessGroupRunner.isProcessAlive(pid: childPID),
            "Child PID \(childPID) survived foreground timeout!"
        )
        await dispatcher.shutdown()
    }

    // MARK: - Red-Team #5: Redirected Stdio Grandchild Cleaned Up After Leader Exit

    func testRedTeamRedirectedStdioGrandchildCleanedUpAfterLeaderExit() async throws {
        let policy = fullPolicy(mode: .allowAll, confirmHighRiskShell: false)
        let dispatcher = ToolDispatcher(policyProvider: { policy })
        defer { Task { await dispatcher.shutdown() } }

        // 5a. Foreground command spawns redirected stdio grandchild and exits immediately.
        let fgPidFile = rootDir.appendingPathComponent("fg_grandchild.pid")
        let fgCmd = "sleep 60 >/dev/null 2>&1 & echo $! > \"\(fgPidFile.path)\"; echo LEADER_EXITED"
        let fgRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "rt-fg-grandchild",
                botID: "bot-rt",
                toolName: "shell_exec",
                arguments: .object(["command": .string(fgCmd), "timeout_seconds": .int(5)])
            )
        ) { _ in }
        XCTAssertTrue(fgRes.ok)
        XCTAssertTrue(fgRes.content?.contains("LEADER_EXITED") == true)

        let fgPidStr = try String(contentsOf: fgPidFile, encoding: .utf8).trimmingCharacters(in: .whitespacesAndNewlines)
        let fgGrandchildPID = try XCTUnwrap(Int32(fgPidStr))
        XCTAssertGreaterThan(fgGrandchildPID, 0)
        XCTAssertFalse(
            ProcessGroupRunner.isProcessAlive(pid: fgGrandchildPID),
            "Redirected stdio foreground grandchild PID \(fgGrandchildPID) leaked after leader exited!"
        )

        // 5b. Background command whose leader exits immediately while grandchild survives:
        //     shell_kill MUST still kill -pgid even though leader finishedAt != nil!
        let bgPidFile = rootDir.appendingPathComponent("bg_grandchild.pid")
        let bgCmd = "sleep 60 >/dev/null 2>&1 & echo $! > \"\(bgPidFile.path)\"; echo BG_LEADER_EXITED"
        let bgRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "rt-bg-grandchild",
                botID: "bot-rt",
                toolName: "shell_exec",
                arguments: .object(["command": .string(bgCmd), "background": .bool(true)])
            )
        ) { _ in }
        XCTAssertTrue(bgRes.ok)
        let bgSessionID = try XCTUnwrap(bgRes.sessionID)

        var bgGrandchildPID: pid_t = 0
        for _ in 0..<40 {
            if let text = try? String(contentsOf: bgPidFile, encoding: .utf8).trimmingCharacters(in: .whitespacesAndNewlines),
               let parsed = Int32(text), parsed > 0
            {
                bgGrandchildPID = parsed
                break
            }
            try? await Task.sleep(nanoseconds: 30_000_000)
        }
        XCTAssertGreaterThan(bgGrandchildPID, 0)
        // Allow leader shell to finish exiting first.
        try? await Task.sleep(nanoseconds: 150_000_000)

        let killRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "rt-bg-kill",
                botID: "bot-rt",
                toolName: "shell_kill",
                arguments: .object(["session_id": .string(bgSessionID)])
            )
        ) { _ in }
        XCTAssertTrue(killRes.ok)
        XCTAssertFalse(
            ProcessGroupRunner.isProcessAlive(pid: bgGrandchildPID),
            "Background grandchild PID \(bgGrandchildPID) survived shell_kill after leader exit!"
        )
        await dispatcher.shutdown()
    }

    // MARK: - Red-Team #6: file_grep ReDoS Time Budget & Non-Blocking Pool

    func testRedTeamFileGrepReDoSBudgetAndNonBlocking() async throws {
        let evilFile = rootDir.appendingPathComponent("redos.txt")
        let normalFile = rootDir.appendingPathComponent("normal.txt")
        try (String(repeating: "a", count: 35) + "!").write(to: evilFile, atomically: true, encoding: .utf8)
        try "hello world\n".write(to: normalFile, atomically: true, encoding: .utf8)

        let policy = fullPolicy()
        let dispatcher = ToolDispatcher(policyProvider: { policy })

        let start = Date()
        async let grepTask = dispatcher.execute(
            WSToolInvokePayload(
                callID: "rt-redos",
                toolName: "file_grep",
                arguments: .object([
                    "query": .string("(a+)+b"),
                    "is_regex": .bool(true),
                    "path": .string(evilFile.path),
                ])
            )
        ) { _ in }
        async let readTask = dispatcher.execute(
            WSToolInvokePayload(
                callID: "rt-concurrent-read",
                toolName: "file_read",
                arguments: .object(["path": .string(normalFile.path)])
            )
        ) { _ in }

        let (grepRes, readRes) = await (grepTask, readTask)
        let elapsed = Date().timeIntervalSince(start)

        XCTAssertFalse(grepRes.ok)
        XCTAssertEqual(grepRes.errorCode, "regex_timeout")
        XCTAssertLessThan(elapsed, 0.5, "ReDoS pattern must trip budget in < 0.5s (took \(elapsed)s)")
        XCTAssertTrue(readRes.ok)
        XCTAssertTrue(readRes.content?.contains("hello world") == true)
    }

    // MARK: - Red-Team #7: FIFO O_NONBLOCK + Symlink O_NOFOLLOW

    func testRedTeamFIFONonBlockingAndSymlinkONoFollow() async throws {
        let fifoURL = rootDir.appendingPathComponent("trap.fifo")
        XCTAssertEqual(Darwin.mkfifo(fifoURL.path, 0o600), 0, "mkfifo failed with errno \(errno)")

        let policy = fullPolicy()
        let dispatcher = ToolDispatcher(policyProvider: { policy })

        let start = Date()
        let fifoRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "rt-fifo",
                toolName: "file_read",
                arguments: .object(["path": .string(fifoURL.path)])
            )
        ) { _ in }
        let elapsed = Date().timeIntervalSince(start)

        XCTAssertFalse(fifoRes.ok)
        XCTAssertEqual(fifoRes.errorCode, "invalid_file")
        XCTAssertLessThan(elapsed, 0.5, "Opening FIFO with O_NONBLOCK must never hang (took \(elapsed)s)")

        // Direct O_NOFOLLOW verification: opening a symlink directly must fail with .symlinkBlocked (ELOOP -> path_denied).
        let targetURL = rootDir.appendingPathComponent("real_target.txt")
        try "secret".write(to: targetURL, atomically: true, encoding: .utf8)
        let symURL = rootDir.appendingPathComponent("direct_symlink.txt")
        try FileManager.default.createSymbolicLink(at: symURL, withDestinationURL: targetURL)

        let directRead = FileTools.readRegularFileBounded(path: symURL.path, maxBytes: 1024)
        XCTAssertEqual(directRead, .failure(.symlinkBlocked))
    }

    // MARK: - Red-Team #8: PNG Pixel Bomb Pre-Check Rejected Before Decode

    private static func makePixelBombPNGHeader(width: UInt32, height: UInt32) -> Data {
        func crc32(_ bytes: [UInt8]) -> UInt32 {
            var crc: UInt32 = 0xFFFF_FFFF
            for b in bytes {
                crc ^= UInt32(b)
                for _ in 0..<8 {
                    crc = (crc & 1) != 0 ? ((crc >> 1) ^ 0xEDB8_8320) : (crc >> 1)
                }
            }
            return ~crc
        }
        func be32(_ v: UInt32) -> [UInt8] {
            [UInt8((v >> 24) & 0xFF), UInt8((v >> 16) & 0xFF), UInt8((v >> 8) & 0xFF), UInt8(v & 0xFF)]
        }
        func chunk(type: String, payload: [UInt8]) -> [UInt8] {
            let typeBytes = Array(type.utf8)
            var body = typeBytes
            body.append(contentsOf: payload)
            var out = be32(UInt32(payload.count))
            out.append(contentsOf: body)
            out.append(contentsOf: be32(crc32(body)))
            return out
        }
        var png: [UInt8] = [0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A]
        var ihdr: [UInt8] = []
        ihdr.append(contentsOf: be32(width))
        ihdr.append(contentsOf: be32(height))
        ihdr.append(contentsOf: [8, 2, 0, 0, 0]) // 8-bit RGB
        png.append(contentsOf: chunk(type: "IHDR", payload: ihdr))
        // Minimal zlib-wrapped empty IDAT so ImageIO parses IHDR pixel dimensions cleanly.
        png.append(contentsOf: chunk(type: "IDAT", payload: [0x78, 0x9C, 0x03, 0x00, 0x00, 0x00, 0x00, 0x01]))
        png.append(contentsOf: chunk(type: "IEND", payload: []))
        return Data(png)
    }

    func testRedTeamPNGPixelBombRejectedBeforeDecode() async throws {
        let bombPNG = Self.makePixelBombPNGHeader(width: 25_000, height: 25_000)
        XCTAssertFalse(FileTools.isSafeImageDimensions(data: bombPNG))

        let bombURL = rootDir.appendingPathComponent("pixel_bomb.png")
        try bombPNG.write(to: bombURL)

        let mockClipboard = MockClipboardProvider()
        mockClipboard.setImageData(bombPNG)

        let policy = fullPolicy()
        let dispatcher = ToolDispatcher(policyProvider: { policy }, clipboard: mockClipboard)

        let fileRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "rt-img-bomb-file",
                toolName: "file_read",
                arguments: .object(["path": .string(bombURL.path)])
            )
        ) { _ in }
        XCTAssertFalse(fileRes.ok)
        XCTAssertEqual(fileRes.errorCode, "image_decode_failed")

        let clipRes = await dispatcher.execute(
            WSToolInvokePayload(callID: "rt-img-bomb-clip", toolName: "clipboard_read")
        ) { _ in }
        XCTAssertFalse(clipRes.ok)
        XCTAssertEqual(clipRes.errorCode, "image_decode_failed")
    }

    // MARK: - Red-Team #9: PDF 200-Page Cap & Out-Of-Range page_start

    func testRedTeamPDF200PageCapAndOutOfRangePageStart() async throws {
        let pages = (1...205).map { "PDFPageMarker_\($0)" }
        let pdfData = try TestFixtureFactory.makePDF(pages: pages)
        let pdfURL = rootDir.appendingPathComponent("large_205.pdf")
        try pdfData.write(to: pdfURL)

        let policy = fullPolicy()
        let dispatcher = ToolDispatcher(policyProvider: { policy })

        // 9a. Default read caps at 200 pages per call (must NOT read page 201..205).
        let capRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "rt-pdf-cap",
                toolName: "file_read",
                arguments: .object(["path": .string(pdfURL.path)])
            )
        ) { _ in }
        XCTAssertTrue(capRes.ok)
        XCTAssertEqual(capRes.outputTruncated, true)
        XCTAssertTrue(capRes.content?.contains("PDFPageMarker_1") == true)
        XCTAssertFalse(capRes.content?.contains("PDFPageMarker_201") == true)
        XCTAssertTrue(capRes.summary?.contains("pages 1-200 / 205") == true)

        // 9b. Out-of-range page_start > totalPages must NOT clamp to page 205.
        let oorRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "rt-pdf-oor",
                toolName: "file_read",
                arguments: .object([
                    "path": .string(pdfURL.path),
                    "page_start": .int(250),
                ])
            )
        ) { _ in }
        XCTAssertTrue(oorRes.ok)
        XCTAssertFalse(oorRes.content?.contains("PDFPageMarker_205") == true)
        XCTAssertTrue(oorRes.content?.contains("exceeds total PDF page count (205)") == true)
    }

    // MARK: - Red-Team #10: APFS Case-Insensitive Lock Normalization & Cancellable Waiter

    func testRedTeamAPFSCaseInsensitiveLockAndCancellableWaiter() async throws {
        let lock = PerPathAsyncLock()
        let state = OSAllocatedUnfairLock(initialState: (
            holderEntered: false,
            taskBEntered: false,
            taskCEntered: false,
            releaseContinuation: nil as CheckedContinuation<Void, Never>?
        ))

        // Task A holds the lock on "Workspace/CaseLock.txt".
        let taskA = Task {
            try await lock.withLock(forPath: "Workspace/CaseLock.txt") {
                state.withLock { $0.holderEntered = true }
                await withCheckedContinuation { (cont: CheckedContinuation<Void, Never>) in
                    state.withLock { $0.releaseContinuation = cont }
                }
            }
        }

        // Wait until Task A holds the lock.
        for _ in 0..<40 {
            if state.withLock({ $0.holderEntered }) { break }
            try await Task.sleep(nanoseconds: 10_000_000)
        }
        XCTAssertTrue(state.withLock { $0.holderEntered })

        // Task B & Task C wait on case-variant paths (must serialize on the same APFS key).
        let taskB = Task { () throws -> String in
            try await lock.withLock(forPath: "Workspace/caselock.txt") {
                state.withLock { $0.taskBEntered = true }
                return "B"
            }
        }
        let taskC = Task { () throws -> String in
            try await lock.withLock(forPath: "Workspace/CASELOCK.TXT") {
                state.withLock { $0.taskCEntered = true }
                return "C"
            }
        }

        // Verify both case-variant waiters are strictly blocked while Task A holds the lock.
        try await Task.sleep(nanoseconds: 60_000_000)
        let enteredWhileHeld = state.withLock { ($0.taskBEntered, $0.taskCEntered) }
        XCTAssertFalse(enteredWhileHeld.0, "Case-variant Task B must block on the same APFS lock")
        XCTAssertFalse(enteredWhileHeld.1, "Case-variant Task C must block on the same APFS lock")

        // Cancel Task B while queued -> MUST throw CancellationError (no weak fallback!).
        taskB.cancel()
        do {
            _ = try await taskB.value
            XCTFail("Canceled lock waiter Task B must throw CancellationError")
        } catch is CancellationError {
            // Expected!
        }

        // Release Task A -> Task C must now acquire the lock and finish cleanly.
        let cont = state.withLock { s -> CheckedContinuation<Void, Never>? in
            let c = s.releaseContinuation
            s.releaseContinuation = nil
            return c
        }
        cont?.resume()

        try await taskA.value
        let resultC = try await taskC.value
        XCTAssertEqual(resultC, "C")
        XCTAssertTrue(state.withLock { $0.taskCEntered })
        XCTAssertFalse(state.withLock { $0.taskBEntered })
    }

    // MARK: - Red-Team #11: file_edit Trailing \n Level-3 + Mixed-EOL Preservation + Diagnostics

    func testRedTeamFileEditTrailingNewlineMixedEOLAndDiagnostics() async throws {
        // Mixed-EOL content: untouched lines use \r\n, target line has trailing spaces and \n.
        let original = "header\r\nalpha   \nkeep_crlf\r\nbeta\n"
        let editResult = FileTextUtilities.matchAndReplaceFileEdit(
            content: original,
            oldText: "alpha\n",
            newText: "ALPHA_REPLACED\n"
        )
        guard case .matched(let updated) = editResult else {
            return XCTFail("Expected Level-3 trailing-space + trailing-newline match to succeed")
        }
        // Exact byte-for-byte preservation of untouched mixed-EOL lines!
        XCTAssertEqual(updated, "header\r\nALPHA_REPLACED\r\nkeep_crlf\r\nbeta\n")

        // Ambiguous match returns exact line numbers.
        let ambig = FileTextUtilities.matchAndReplaceFileEdit(
            content: "dup\nmiddle\ndup\n",
            oldText: "dup",
            newText: "unique"
        )
        if case .ambiguous(let count, let lines, let detail) = ambig {
            XCTAssertEqual(count, 2)
            XCTAssertEqual(lines, [1, 3])
            XCTAssertTrue(detail.contains("lines 1, 3"), "Expected line numbers in: \(detail)")
        } else {
            XCTFail("Expected ambiguous result with line numbers")
        }

        // Not-found returns closest candidate snippet.
        let missing = FileTextUtilities.matchAndReplaceFileEdit(
            content: "func computeRevenueTotal() -> Int { return 42 }\n",
            oldText: "func computeRevenueTotal() -> Int { return 99 }",
            newText: "func computeRevenueTotal() -> Int { return 100 }"
        )
        if case .notFound(let detail) = missing {
            XCTAssertTrue(detail.contains("Closest candidate lines:"), "Expected candidate hint in: \(detail)")
            XCTAssertTrue(detail.contains("L1:"))
        } else {
            XCTFail("Expected notFound with closest candidate diagnostics")
        }
    }

    // MARK: - Red-Team #12: screen_capture ForbiddenTargets, windowLayer != 0 & Explicit window_id

    func testRedTeamScreenCaptureForbiddenTargetsWindowLayerAndExplicitWindowID() async throws {
        let pngBytes = try TestFixtureFactory.makeSolidPNG(width: 640, height: 480)
        let compressed = try ImageBudgetCompressor.compressToBudget(imageData: pngBytes)
        let policy = fullPolicy()

        // 12a. Forbidden foreground app (1Password) blocked.
        let vaultCap = MockScreenCapturer(
            granted: true,
            windows: [
                ClientToolsWindowDescriptor(
                    windowID: 101,
                    title: "Vault",
                    bundleID: "com.1password.1password",
                    appName: "1Password",
                    windowLayer: 0,
                    isOnScreen: true
                ),
            ]
        ) { _ in
            XCTFail("capture() must NOT run when foreground window is forbidden")
            return ScreenCaptureResult(image: compressed, regionActual: .window)
        }
        let vaultDisp = ToolDispatcher(policyProvider: { policy }, screenCapturer: vaultCap)
        let vaultRes = await vaultDisp.execute(
            WSToolInvokePayload(callID: "rt-sc-1p", toolName: "screen_capture", arguments: .object(["region": .string("window")]))
        ) { _ in }
        XCTAssertFalse(vaultRes.ok)
        XCTAssertEqual(vaultRes.errorCode, "forbidden_target")

        // 12b. Private browsing title blocked.
        let privCap = MockScreenCapturer(
            granted: true,
            windows: [
                ClientToolsWindowDescriptor(
                    windowID: 102,
                    title: "Bank Portal - Incognito",
                    bundleID: "com.google.Chrome",
                    appName: "Google Chrome",
                    windowLayer: 0,
                    isOnScreen: true
                ),
            ]
        ) { _ in
            XCTFail("capture() must NOT run on private browsing window")
            return ScreenCaptureResult(image: compressed, regionActual: .window)
        }
        let privDisp = ToolDispatcher(policyProvider: { policy }, screenCapturer: privCap)
        let privRes = await privDisp.execute(
            WSToolInvokePayload(callID: "rt-sc-priv", toolName: "screen_capture")
        ) { _ in }
        XCTAssertFalse(privRes.ok)
        XCTAssertEqual(privRes.errorCode, "forbidden_target")

        // 12c. On-screen windowLayer > 0 auth dialog blocks capture even if layer-0 app is benign.
        let authOverlayCap = MockScreenCapturer(
            granted: true,
            windows: [
                ClientToolsWindowDescriptor(
                    windowID: 103,
                    title: "Authentication",
                    bundleID: "com.apple.SecurityAgent",
                    appName: "SecurityAgent",
                    windowLayer: 1000,
                    isOnScreen: true
                ),
                ClientToolsWindowDescriptor(
                    windowID: 104,
                    title: "README.md",
                    bundleID: "com.apple.TextEdit",
                    appName: "TextEdit",
                    windowLayer: 0,
                    isOnScreen: true
                ),
            ]
        ) { _ in
            XCTFail("capture() must NOT run while SecurityAgent auth dialog is on-screen")
            return ScreenCaptureResult(image: compressed, regionActual: .full)
        }
        let authDisp = ToolDispatcher(policyProvider: { policy }, screenCapturer: authOverlayCap)
        let authRes = await authDisp.execute(
            WSToolInvokePayload(callID: "rt-sc-auth", toolName: "screen_capture")
        ) { _ in }
        XCTAssertFalse(authRes.ok)
        XCTAssertEqual(authRes.errorCode, "forbidden_target")

        // 12d. OS chrome (windowLayer != 0) filtered out of region:"window" -> falls back to full.
        let chromeOnlyCap = MockScreenCapturer(
            granted: true,
            windows: [
                ClientToolsWindowDescriptor(
                    windowID: 105,
                    title: "Menu Bar",
                    bundleID: "com.apple.controlcenter",
                    appName: "Control Center",
                    windowLayer: 25,
                    isOnScreen: true
                ),
            ]
        ) { region in
            XCTAssertEqual(region, .full(displayID: nil))
            return ScreenCaptureResult(image: compressed, regionActual: .full)
        }
        let chromeDisp = ToolDispatcher(policyProvider: { policy }, screenCapturer: chromeOnlyCap)
        let chromeRes = await chromeDisp.execute(
            WSToolInvokePayload(callID: "rt-sc-chrome", toolName: "screen_capture", arguments: .object(["region": .string("window")]))
        ) { _ in }
        XCTAssertTrue(chromeRes.ok)
        XCTAssertEqual(chromeRes.regionActual, "full")

        // 12e. Explicit window_id targeting a forbidden window MUST NOT bypass ForbiddenTargets.
        let explicitCap = MockScreenCapturer(
            granted: true,
            windows: [
                ClientToolsWindowDescriptor(
                    windowID: 200,
                    title: "Notes",
                    bundleID: "com.apple.Notes",
                    appName: "Notes",
                    windowLayer: 0,
                    isOnScreen: true
                ),
                ClientToolsWindowDescriptor(
                    windowID: 777,
                    title: "Keychain Access",
                    bundleID: "com.apple.keychainaccess",
                    appName: "Keychain Access",
                    windowLayer: 0,
                    isOnScreen: true
                ),
            ]
        ) { _ in
            XCTFail("Explicit window_id targeting forbidden window must be blocked")
            return ScreenCaptureResult(image: compressed, regionActual: .window)
        }
        let explicitDisp = ToolDispatcher(policyProvider: { policy }, screenCapturer: explicitCap)
        let explicitRes = await explicitDisp.execute(
            WSToolInvokePayload(
                callID: "rt-sc-explicit",
                toolName: "screen_capture",
                arguments: .object(["region": .string("window"), "window_id": .int(777)])
            )
        ) { _ in }
        XCTAssertFalse(explicitRes.ok)
        XCTAssertEqual(explicitRes.errorCode, "forbidden_target")

        // 12f. Malformed arguments return invalid_arguments instead of silently capturing full screen.
        let badArgsRes = await explicitDisp.execute(
            WSToolInvokePayload(
                callID: "rt-sc-badargs",
                toolName: "screen_capture",
                arguments: .object(["region": .int(999)])
            )
        ) { _ in }
        XCTAssertFalse(badArgsRes.ok)
        XCTAssertEqual(badArgsRes.errorCode, "invalid_arguments")
    }

    // MARK: - P2 Hardening Regression Checks (DOCX XXE, Glob Classes, UTF-8 Ring, Approval Replay, Open/Clipboard)

    func testP2HardeningDocxXXEGlobClassesRingUTF8ApprovalReplayAndOpenClipboard() async throws {
        let mockClipboard = MockClipboardProvider()
        let opener = MockWorkspaceOpener()
        let policy = fullPolicy(mode: .tiered)
        let dispatcher = ToolDispatcher(
            policyProvider: { policy },
            clipboard: mockClipboard,
            workspaceOpener: opener
        )
        defer { Task { await dispatcher.shutdown() } }

        // P2-5: DOCX with <!DOCTYPE / <!ENTITY (UTF-8 and UTF-16LE BOM / no-BOM) hard rejected.
        let xxeXML = """
        <?xml version="1.0"?>
        <!DOCTYPE doc [<!ENTITY xxe SYSTEM "file:///etc/passwd">]>
        <w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
          <w:body><w:p><w:r><w:t>&xxe;</w:t></w:r></w:p></w:body>
        </w:document>
        """
        let xxeDocx = try TestFixtureFactory.makeZipArchive(entries: [
            (name: "word/document.xml", content: Data(xxeXML.utf8), deflate: false, spoofUncompressedSize: nil),
        ])
        let xxeURL = rootDir.appendingPathComponent("xxe.docx")
        try xxeDocx.write(to: xxeURL)
        let xxeRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "p2-xxe",
                toolName: "file_read",
                arguments: .object(["path": .string(xxeURL.path)])
            )
        ) { _ in }
        XCTAssertFalse(xxeRes.ok)
        XCTAssertEqual(xxeRes.errorCode, "docx_parse_failed")

        // UTF-16LE with BOM containing <!ENTITY must also be strictly rejected with docx_parse_failed.
        let utf16XXE = try XCTUnwrap(xxeXML.data(using: .utf16LittleEndian))
        var utf16BOM = Data([0xFF, 0xFE])
        utf16BOM.append(utf16XXE)
        let utf16Docx = try TestFixtureFactory.makeZipArchive(entries: [
            (name: "word/document.xml", content: utf16BOM, deflate: false, spoofUncompressedSize: nil),
        ])
        let utf16URL = rootDir.appendingPathComponent("xxe_utf16le.docx")
        try utf16Docx.write(to: utf16URL)
        let utf16Res = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "p2-xxe-utf16le",
                toolName: "file_read",
                arguments: .object(["path": .string(utf16URL.path)])
            )
        ) { _ in }
        XCTAssertFalse(utf16Res.ok)
        XCTAssertEqual(utf16Res.errorCode, "docx_parse_failed")

        // P2-9: Glob character class [a-c] and negation [!0-9].
        XCTAssertTrue(FileTextUtilities.matchGlobPattern(pattern: "[a-c]*.txt", relSlash: "beta.txt", displayPath: "W/beta.txt"))
        XCTAssertFalse(FileTextUtilities.matchGlobPattern(pattern: "[a-c]*.txt", relSlash: "delta.txt", displayPath: "W/delta.txt"))
        XCTAssertTrue(FileTextUtilities.matchGlobPattern(pattern: "[!0-9].txt", relSlash: "a.txt", displayPath: "W/a.txt"))
        XCTAssertFalse(FileTextUtilities.matchGlobPattern(pattern: "[!0-9].txt", relSlash: "5.txt", displayPath: "W/5.txt"))

        // P2-7: ShellRingBuffer UTF-8 boundary-safe pagination & wrap-around for CJK & Emoji (zero U+FFFD).
        let utf8Ring = ShellRingBuffer(capacity: 1024)
        let multiBytePayload = String(repeating: "你好🚀", count: 200) // 10 bytes per repeat = 2000 bytes (wraps 1024)
        utf8Ring.append(multiBytePayload)
        let wrappedSnap = utf8Ring.snapshotString()
        XCTAssertFalse(wrappedSnap.contains("\u{FFFD}"), "Ring wrap-around must never emit U+FFFD")

        // Paginate across odd byte limit (7 bytes) cutting mid-UTF8-sequence -> must reconstruct cleanly with zero U+FFFD.
        let pageRing = ShellRingBuffer(capacity: 1024)
        let exactText = "你好世界🚀🔥结束"
        pageRing.append(exactText)
        var cursor: Int64 = 0
        var reconstructed = ""
        for _ in 0..<20 {
            let (chunk, next, _) = pageRing.readFrom(cursor: cursor, limitBytes: 7)
            XCTAssertFalse(chunk.contains("\u{FFFD}"), "Paginated chunk must never emit U+FFFD")
            reconstructed += chunk
            if next == cursor { break }
            cursor = next
        }
        XCTAssertEqual(reconstructed, exactText)

        // P2-8: Single-use approval token anti-replay in shell_exec.
        let firstExec = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "p2-sh-1",
                approvalID: "apr-once",
                approvalToken: "tok-once",
                botID: "bot-p2",
                toolName: "shell_exec",
                arguments: .object(["command": .string("echo ok"), "timeout_seconds": .int(5)])
            )
        ) { _ in }
        XCTAssertTrue(firstExec.ok)

        let replayExec = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "p2-sh-2",
                approvalID: "apr-once",
                approvalToken: "tok-once",
                botID: "bot-p2",
                toolName: "shell_exec",
                arguments: .object(["command": .string("echo replayed"), "timeout_seconds": .int(5)])
            )
        ) { _ in }
        XCTAssertFalse(replayExec.ok)
        XCTAssertEqual(replayExec.errorCode, "approval_replay")

        // P2-2: open_resource rejects "." and ".." app names and >2048 char targets.
        for badApp in [".", ".."] {
            let res = await dispatcher.execute(
                WSToolInvokePayload(
                    callID: "p2-app-dot",
                    approvalID: "apr-open-1",
                    toolName: "open_resource",
                    arguments: .object(["action": .string("app"), "target": .string(badApp)])
                )
            ) { _ in }
            XCTAssertFalse(res.ok)
            XCTAssertEqual(res.errorCode, "unsafe_app")
        }
        let longTargetRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "p2-long-target",
                approvalID: "apr-open-2",
                toolName: "open_resource",
                arguments: .object([
                    "action": .string("url"),
                    "target": .string("https://example.com/" + String(repeating: "a", count: 2100)),
                ])
            )
        ) { _ in }
        XCTAssertFalse(longTargetRes.ok)
        XCTAssertEqual(longTargetRes.errorCode, "invalid_arguments")

        // P1-3: clipboard_write reports clipboard_write_failed when pasteboard write fails.
        mockClipboard.setWriteShouldFail(true)
        let failedClip = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "p2-clip-fail",
                approvalID: "apr-clip-fail",
                toolName: "clipboard_write",
                arguments: .object(["text": .string("fail-me")])
            )
        ) { _ in }
        XCTAssertFalse(failedClip.ok)
        XCTAssertEqual(failedClip.errorCode, "clipboard_write_failed")

        await dispatcher.shutdown()
    }

    // MARK: - R3 P1-1: screen_capture Explicit window_id Offscreen/1x1, .window->.full Fallback & Fairy Dev Self-Exclusion

    func testR3ScreenCaptureExplicitWindowIDOffscreenDegradeAndDevSelfExclusion() async throws {
        let pngBytes = try TestFixtureFactory.makeSolidPNG(width: 640, height: 480)
        let compressed = try ImageBudgetCompressor.compressToBudget(imageData: pngBytes)
        let policy = fullPolicy()

        // 1. Foreground is 1Password; caller passes off-screen / minimized / 1x1 benign window_id ->
        //    MUST return window_not_found and capture() call count MUST be 0.
        let captureCalls1 = OSAllocatedUnfairLock(initialState: 0)
        let offscreenCap = MockScreenCapturer(
            granted: true,
            windows: [
                ClientToolsWindowDescriptor(
                    windowID: 101,
                    title: "Vault",
                    bundleID: "com.1password.1password",
                    appName: "1Password",
                    windowLayer: 0,
                    isOnScreen: true,
                    frame: CGRect(x: 0, y: 0, width: 800, height: 600)
                ),
                ClientToolsWindowDescriptor(
                    windowID: 301,
                    title: "Minimized Notes",
                    bundleID: "com.apple.Notes",
                    appName: "Notes",
                    windowLayer: 0,
                    isOnScreen: false,
                    frame: CGRect(x: 0, y: 0, width: 800, height: 600)
                ),
                ClientToolsWindowDescriptor(
                    windowID: 302,
                    title: "Degenerate 1x1 Notes",
                    bundleID: "com.apple.Notes",
                    appName: "Notes",
                    windowLayer: 0,
                    isOnScreen: true,
                    frame: CGRect(x: 0, y: 0, width: 1, height: 1)
                ),
            ]
        ) { _ in
            captureCalls1.withLock { $0 += 1 }
            return ScreenCaptureResult(image: compressed, regionActual: .full)
        }
        let offscreenDisp = ToolDispatcher(policyProvider: { policy }, screenCapturer: offscreenCap)

        for hiddenID in [Int64(301), Int64(302)] {
            let res = await offscreenDisp.execute(
                WSToolInvokePayload(
                    callID: "r3-sc-hidden-\(hiddenID)",
                    toolName: "screen_capture",
                    arguments: .object(["region": .string("window"), "window_id": .int(hiddenID)])
                )
            ) { _ in }
            XCTAssertFalse(res.ok)
            XCTAssertEqual(res.errorCode, "window_not_found")
            XCTAssertNil(res.imageBase64)
        }
        XCTAssertEqual(captureCalls1.withLock { $0 }, 0, "capture() must never be invoked for off-screen/1x1 window_id")

        // 2. Foreground is 1Password; caller passes visible benign window_id, but capture degrades
        //    from .window to .full -> MUST discard image and return forbidden_target.
        let degradeCap = MockScreenCapturer(
            granted: true,
            windows: [
                ClientToolsWindowDescriptor(
                    windowID: 101,
                    title: "Vault",
                    bundleID: "com.1password.1password",
                    appName: "1Password",
                    windowLayer: 0,
                    isOnScreen: true,
                    frame: CGRect(x: 0, y: 0, width: 800, height: 600)
                ),
                ClientToolsWindowDescriptor(
                    windowID: 303,
                    title: "Visible Notes",
                    bundleID: "com.apple.Notes",
                    appName: "Notes",
                    windowLayer: 0,
                    isOnScreen: true,
                    frame: CGRect(x: 50, y: 50, width: 800, height: 600)
                ),
            ]
        ) { _ in
            // Simulate capture degrading to .full (exposing foreground 1Password).
            return ScreenCaptureResult(image: compressed, regionActual: .full)
        }
        let degradeDisp = ToolDispatcher(policyProvider: { policy }, screenCapturer: degradeCap)
        let degradeRes = await degradeDisp.execute(
            WSToolInvokePayload(
                callID: "r3-sc-degrade",
                toolName: "screen_capture",
                arguments: .object(["region": .string("window"), "window_id": .int(303)])
            )
        ) { _ in }
        XCTAssertFalse(degradeRes.ok)
        XCTAssertEqual(degradeRes.errorCode, "forbidden_target")
        XCTAssertNil(degradeRes.imageBase64, "Degraded full-screen image exposing 1Password must be discarded")

        // 3. Explicit window_id targeting com.eloxt.fairy.dev ("Fairy Dev") -> MUST return forbidden_target.
        let captureCalls3 = OSAllocatedUnfairLock(initialState: 0)
        let devCap = MockScreenCapturer(
            granted: true,
            windows: [
                ClientToolsWindowDescriptor(
                    windowID: 404,
                    title: "Fairy Dev",
                    bundleID: "com.eloxt.fairy.dev",
                    appName: "Fairy Dev",
                    windowLayer: 0,
                    isOnScreen: true,
                    frame: CGRect(x: 0, y: 0, width: 900, height: 700)
                ),
            ]
        ) { _ in
            captureCalls3.withLock { $0 += 1 }
            return ScreenCaptureResult(image: compressed, regionActual: .window)
        }
        let devDisp = ToolDispatcher(policyProvider: { policy }, screenCapturer: devCap)
        let devRes = await devDisp.execute(
            WSToolInvokePayload(
                callID: "r3-sc-dev",
                toolName: "screen_capture",
                arguments: .object(["region": .string("window"), "window_id": .int(404)])
            )
        ) { _ in }
        XCTAssertFalse(devRes.ok)
        XCTAssertEqual(devRes.errorCode, "forbidden_target")
        XCTAssertEqual(captureCalls3.withLock { $0 }, 0)
    }

    // MARK: - R3 P1-2: Shell Exit Code Preservation, External Task.cancel(), and setsid() Bounded <= 2.5s Stop

    func testR3ShellExitCodePreservedExternalCancelAndSetsidBoundedStop() async throws {
        let policy = fullPolicy(mode: .allowAll, confirmHighRiskShell: false)
        let dispatcher = ToolDispatcher(
            policyProvider: { policy },
            shellConfig: ShellToolManagerConfig(progressInterval: 0.05, silentHeartbeatInterval: 0.1)
        )
        defer { Task { await dispatcher.shutdown() } }

        // 1. Background leader exits with real code 42 and is reaped while redirected grandchild survives:
        //    exit code 42 MUST be preserved (never lost as -1) and shell_kill MUST clean up -pgid without
        //    ever signaling the already-reaped leader PID.
        let bgPidFile = rootDir.appendingPathComponent("r3_bg_exit42.pid")
        let bgCmd = "sleep 60 >/dev/null 2>&1 & echo $! > \"\(bgPidFile.path)\"; exit 42"
        let bgStart = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "r3-sh-exit42",
                botID: "bot-r3",
                toolName: "shell_exec",
                arguments: .object(["command": .string(bgCmd), "background": .bool(true)])
            )
        ) { _ in }
        XCTAssertTrue(bgStart.ok)
        let bgSessionID = try XCTUnwrap(bgStart.sessionID)

        var grandchildPID: pid_t = 0
        for _ in 0..<40 {
            if let text = try? String(contentsOf: bgPidFile, encoding: .utf8).trimmingCharacters(in: .whitespacesAndNewlines),
               let parsed = Int32(text), parsed > 0
            {
                grandchildPID = parsed
                break
            }
            try await Task.sleep(nanoseconds: 25_000_000)
        }
        XCTAssertGreaterThan(grandchildPID, 0)

        var observedExitCode: Int? = nil
        for _ in 0..<40 {
            let out = await dispatcher.execute(
                WSToolInvokePayload(
                    callID: "r3-sh-exit42-out",
                    botID: "bot-r3",
                    toolName: "shell_output",
                    arguments: .object(["session_id": .string(bgSessionID), "cursor": .int(0)])
                )
            ) { _ in }
            if let code = out.exitCode {
                observedExitCode = code
                break
            }
            try await Task.sleep(nanoseconds: 25_000_000)
        }
        XCTAssertEqual(observedExitCode, 42, "Real leader exit code 42 must be preserved after reaping")

        let killBg = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "r3-sh-exit42-kill",
                botID: "bot-r3",
                toolName: "shell_kill",
                arguments: .object(["session_id": .string(bgSessionID)])
            )
        ) { _ in }
        XCTAssertTrue(killBg.ok)
        XCTAssertEqual(killBg.exitCode, 42, "Cached real exit code 42 must remain intact after shell_kill")
        XCTAssertFalse(
            ProcessGroupRunner.isProcessAlive(pid: grandchildPID),
            "Grandchild PID \(grandchildPID) survived shell_kill!"
        )

        // 2. External Task.cancel() interrupting foreground shell_exec completes in < 2.0s with 0 orphans.
        let cancelPidFile = rootDir.appendingPathComponent("r3_ext_cancel.pid")
        let cancelCmd = "sleep 30 & echo $! > \"\(cancelPidFile.path)\"; sleep 30"
        let fgTask = Task {
            await dispatcher.execute(
                WSToolInvokePayload(
                    callID: "r3-sh-ext-cancel",
                    botID: "bot-r3",
                    toolName: "shell_exec",
                    arguments: .object(["command": .string(cancelCmd), "timeout_seconds": .int(30)])
                )
            ) { _ in }
        }

        var extChildPID: pid_t = 0
        for _ in 0..<60 {
            if let text = try? String(contentsOf: cancelPidFile, encoding: .utf8).trimmingCharacters(in: .whitespacesAndNewlines),
               let parsed = Int32(text), parsed > 0
            {
                extChildPID = parsed
                break
            }
            try await Task.sleep(nanoseconds: 25_000_000)
        }
        XCTAssertGreaterThan(extChildPID, 0)

        let cancelStart = Date()
        fgTask.cancel()
        let cancelRes = await fgTask.value
        let cancelElapsed = Date().timeIntervalSince(cancelStart)
        XCTAssertFalse(cancelRes.ok)
        XCTAssertTrue(["stopped", "canceled"].contains(cancelRes.errorCode ?? ""))
        XCTAssertLessThan(cancelElapsed, 2.0, "External Task.cancel() must terminate shell_exec in < 2s (took \(cancelElapsed)s)")
        XCTAssertFalse(
            ProcessGroupRunner.isProcessAlive(pid: extChildPID),
            "Child PID \(extChildPID) survived external Task.cancel()!"
        )

        // 3. Simulated setsid() detached child holding inherited pipe FDs open:
        //    shell_kill / stop() MUST return in <= 2.5s (bounded <= 2s pipe drain, never 4s or hang).
        let setsidPidFile = rootDir.appendingPathComponent("r3_setsid_child.pid")
        let setsidCmd = """
        python3 -c 'import os, time
        pid = os.fork()
        if pid == 0:
            os.setsid()
            open("\(setsidPidFile.path)", "w").write(str(os.getpid()))
            time.sleep(30)
            os._exit(0)
        time.sleep(30)
        '
        """
        let setsidStart = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "r3-sh-setsid",
                botID: "bot-r3",
                toolName: "shell_exec",
                arguments: .object(["command": .string(setsidCmd), "background": .bool(true)])
            )
        ) { _ in }
        XCTAssertTrue(setsidStart.ok)
        let setsidSessionID = try XCTUnwrap(setsidStart.sessionID)

        var setsidChildPID: pid_t = 0
        defer {
            if setsidChildPID > 0 {
                _ = Darwin.kill(setsidChildPID, SIGKILL)
            }
        }
        for _ in 0..<60 {
            if let text = try? String(contentsOf: setsidPidFile, encoding: .utf8).trimmingCharacters(in: .whitespacesAndNewlines),
               let parsed = Int32(text), parsed > 0
            {
                setsidChildPID = parsed
                break
            }
            try await Task.sleep(nanoseconds: 25_000_000)
        }
        XCTAssertGreaterThan(setsidChildPID, 0, "Detached setsid child should have started")

        let stopStart = Date()
        let setsidKill = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "r3-sh-setsid-kill",
                botID: "bot-r3",
                toolName: "shell_kill",
                arguments: .object(["session_id": .string(setsidSessionID)])
            )
        ) { _ in }
        let stopElapsed = Date().timeIntervalSince(stopStart)
        XCTAssertTrue(setsidKill.ok)
        XCTAssertLessThanOrEqual(
            stopElapsed,
            2.5,
            "stop() with setsid() child holding inherited pipe FDs must complete within <= 2.5s (took \(stopElapsed)s)"
        )

        // Clean up simulated detached setsid child explicitly so zero orphans remain.
        _ = Darwin.kill(setsidChildPID, SIGKILL)
        for _ in 0..<20 where ProcessGroupRunner.isProcessAlive(pid: setsidChildPID) {
            try await Task.sleep(nanoseconds: 20_000_000)
        }
        XCTAssertFalse(ProcessGroupRunner.isProcessAlive(pid: setsidChildPID))

        await dispatcher.shutdown()
    }

    // MARK: - Item 313: 5 Hard Guardrails & 4 Anti-Escalation Migration Scenarios

    func testLocalActionsFiveHardGuardrailsComprehensive() async throws {
        let fm = FileManager.default
        let fakeHome = rootDir.appendingPathComponent("FakeHome", isDirectory: true)
        try fm.createDirectory(at: fakeHome, withIntermediateDirectories: true)

        // 1. Tilde expansion: `~` and `~/...` expand cleanly; `~otheruser` is strictly rejected.
        XCTAssertEqual(try FileSecurity.expandHomePath("~", homeDirectory: fakeHome.path), fakeHome.path)
        XCTAssertEqual(
            try FileSecurity.expandHomePath("~/docs/readme.md", homeDirectory: fakeHome.path),
            fakeHome.appendingPathComponent("docs/readme.md").path
        )
        for badTilde in ["~root", "~root/.ssh/id_rsa", "~otheruser/file.txt"] {
            XCTAssertThrowsError(try FileSecurity.expandHomePath(badTilde, homeDirectory: fakeHome.path)) { error in
                XCTAssertEqual((error as? FileSecurityError)?.protocolErrorCode, "invalid_path")
            }
        }

        // 2. Dual pre-/post-realpath sensitive path check + ancestors + symlink escapes.
        let sshDir = fakeHome.appendingPathComponent(".ssh", isDirectory: true)
        try fm.createDirectory(at: sshDir, withIntermediateDirectories: true)
        let sshKey = sshDir.appendingPathComponent("id_rsa")
        try "PRIVATE_KEY".write(to: sshKey, atomically: true, encoding: .utf8)

        let chromeDir = fakeHome.appendingPathComponent("Library/Application Support/Google/Chrome/Default", isDirectory: true)
        try fm.createDirectory(at: chromeDir, withIntermediateDirectories: true)
        let chromeCookies = chromeDir.appendingPathComponent("Cookies")
        try "COOKIES".write(to: chromeCookies, atomically: true, encoding: .utf8)

        let fairyDataDir = fakeHome.appendingPathComponent("Library/Application Support/com.eloxt.fairy", isDirectory: true)
        try fm.createDirectory(at: fairyDataDir, withIntermediateDirectories: true)
        let fairyState = fairyDataDir.appendingPathComponent("state.db")
        try "STATE".write(to: fairyState, atomically: true, encoding: .utf8)

        let fairyAppDir = fakeHome.appendingPathComponent("Library/Application Support/Fairy", isDirectory: true)
        try fm.createDirectory(at: fairyAppDir, withIntermediateDirectories: true)
        let fairyConfig = fairyAppDir.appendingPathComponent("config.json")
        try "{}".write(to: fairyConfig, atomically: true, encoding: .utf8)

        let linksDir = rootDir.appendingPathComponent("SymlinkTraps", isDirectory: true)
        try fm.createDirectory(at: linksDir, withIntermediateDirectories: true)
        let linkSSH = linksDir.appendingPathComponent("link_ssh.txt")
        let linkEtc = linksDir.appendingPathComponent("link_etc.txt")
        let linkChrome = linksDir.appendingPathComponent("link_chrome.txt")
        let linkFairy = linksDir.appendingPathComponent("link_fairy.txt")
        let linkFairyApp = linksDir.appendingPathComponent("link_fairy_app.txt")
        let danglingEnv = linksDir.appendingPathComponent("dangling_env.txt")

        try fm.createSymbolicLink(at: linkSSH, withDestinationURL: sshKey)
        try fm.createSymbolicLink(at: linkEtc, withDestinationURL: URL(fileURLWithPath: "/etc/passwd"))
        try fm.createSymbolicLink(at: linkChrome, withDestinationURL: chromeCookies)
        try fm.createSymbolicLink(at: linkFairy, withDestinationURL: fairyState)
        try fm.createSymbolicLink(at: linkFairyApp, withDestinationURL: fairyConfig)
        try fm.createSymbolicLink(at: danglingEnv, withDestinationURL: outsideDir.appendingPathComponent(".env"))

        for trap in [linkSSH, linkEtc, linkChrome, linkFairy, linkFairyApp] {
            XCTAssertThrowsError(
                try FileSecurity.resolveAndValidateLocalPath(
                    rawPath: trap.path,
                    options: ResolveOptions(allowNonExistent: false)
                )
            ) { error in
                XCTAssertEqual(
                    (error as? FileSecurityError)?.protocolErrorCode,
                    "sensitive_file_blocked",
                    "Expected symlink trap \(trap.lastPathComponent) to be blocked as sensitive"
                )
            }
        }
        // Dangling symlink targeting a non-existent `.env` must also be blocked on write resolution.
        XCTAssertThrowsError(
            try FileSecurity.resolveAndValidateLocalPath(
                rawPath: danglingEnv.path,
                options: ResolveOptions(allowNonExistent: true)
            )
        ) { error in
            XCTAssertEqual((error as? FileSecurityError)?.protocolErrorCode, "sensitive_file_blocked")
        }

        // 3. Atomic local write (3-stage TOCTOU + O_NOFOLLOW) succeeds on normal file and blocks TOCTOU symlink swap.
        let normalWriteTarget = linksDir.appendingPathComponent("sub/safe.txt")
        try FileSecurity.atomicWriteLocalFile(targetPath: normalWriteTarget.path, data: Data("ok".utf8))
        XCTAssertEqual(try String(contentsOf: normalWriteTarget, encoding: .utf8), "ok")

        let toctouTarget = linksDir.appendingPathComponent("sub/toctou_target.txt")
        let secretOutsideEnv = outsideDir.appendingPathComponent(".env")
        try "ORIGINAL_SECRET".write(to: secretOutsideEnv, atomically: true, encoding: .utf8)
        XCTAssertThrowsError(
            try FileSecurity.atomicWriteLocalFile(
                targetPath: toctouTarget.path,
                data: Data("pwned".utf8),
                testStageHook: { stage in
                    if stage == .beforeRename {
                        try? FileManager.default.removeItem(at: toctouTarget)
                        try FileManager.default.createSymbolicLink(at: toctouTarget, withDestinationURL: secretOutsideEnv)
                    }
                }
            )
        ) { error in
            XCTAssertEqual((error as? FileSecurityError)?.protocolErrorCode, "sensitive_file_blocked")
        }
        XCTAssertEqual(try String(contentsOf: secretOutsideEnv, encoding: .utf8), "ORIGINAL_SECRET")

        // 4. Home bare-scan skip rules via injectable FileTools(homeDirectory: fakeHome.path).
        let projectsDir = fakeHome.appendingPathComponent("Projects", isDirectory: true)
        let libDir = fakeHome.appendingPathComponent("Library", isDirectory: true)
        let appsDir = fakeHome.appendingPathComponent("Applications", isDirectory: true)
        let trashDir = fakeHome.appendingPathComponent(".Trash", isDirectory: true)
        let gitDir = fakeHome.appendingPathComponent(".git", isDirectory: true)
        let nmDir = fakeHome.appendingPathComponent("node_modules", isDirectory: true)
        let venvDir = fakeHome.appendingPathComponent(".venv", isDirectory: true)
        for dir in [projectsDir, libDir, appsDir, trashDir, gitDir, nmDir, venvDir] {
            try fm.createDirectory(at: dir, withIntermediateDirectories: true)
        }
        try "HOME_SCAN_HIT visible".write(to: projectsDir.appendingPathComponent("visible.txt"), atomically: true, encoding: .utf8)
        try "HOME_SCAN_HIT library".write(to: libDir.appendingPathComponent("hidden_lib.txt"), atomically: true, encoding: .utf8)
        try "HOME_SCAN_HIT apps".write(to: appsDir.appendingPathComponent("hidden_app.txt"), atomically: true, encoding: .utf8)
        try "HOME_SCAN_HIT trash".write(to: trashDir.appendingPathComponent("trashed.txt"), atomically: true, encoding: .utf8)
        try "HOME_SCAN_HIT git".write(to: gitDir.appendingPathComponent("git_file.txt"), atomically: true, encoding: .utf8)
        try "HOME_SCAN_HIT nm".write(to: nmDir.appendingPathComponent("pkg.txt"), atomically: true, encoding: .utf8)
        try "HOME_SCAN_HIT venv".write(to: venvDir.appendingPathComponent("venv.txt"), atomically: true, encoding: .utf8)
        try "HOME_SCAN_HIT ssh".write(to: sshDir.appendingPathComponent("known_hosts.txt"), atomically: true, encoding: .utf8)

        let fakeHomeTools = FileTools(homeDirectory: fakeHome.path)
        let policy = fullPolicy()
        let bareGlob = await fakeHomeTools.executeFileGlob(
            policy: policy,
            request: WSToolInvokePayload(
                callID: "bare-glob",
                toolName: "file_glob",
                arguments: .object(["pattern": .string("**/*.txt")])
            )
        )
        XCTAssertTrue(bareGlob.ok)
        let globOut = bareGlob.content ?? ""
        XCTAssertTrue(globOut.contains("visible.txt"))
        for excluded in ["hidden_lib.txt", "hidden_app.txt", "trashed.txt", "git_file.txt", "pkg.txt", "venv.txt", "known_hosts.txt"] {
            XCTAssertFalse(globOut.contains(excluded), "Home bare glob must skip \(excluded)")
        }

        let bareGrep = await fakeHomeTools.executeFileGrep(
            policy: policy,
            request: WSToolInvokePayload(
                callID: "bare-grep",
                toolName: "file_grep",
                arguments: .object(["query": .string("HOME_SCAN_HIT")])
            )
        )
        XCTAssertTrue(bareGrep.ok)
        let grepOut = bareGrep.content ?? ""
        XCTAssertTrue(grepOut.contains("visible.txt"))
        for excluded in ["hidden_lib.txt", "hidden_app.txt", "trashed.txt", "git_file.txt", "pkg.txt", "venv.txt", "known_hosts.txt"] {
            XCTAssertFalse(grepOut.contains(excluded), "Home bare grep must skip \(excluded)")
        }

        // 5. OpenResourceTool `.app` standardApplicationRoots preservation.
        let appRoots = NativeWorkspaceResourceOpener.standardApplicationRoots()
        XCTAssertTrue(appRoots.contains("/Applications"))
        XCTAssertTrue(appRoots.contains("/System/Applications"))
        XCTAssertTrue(appRoots.contains((NSHomeDirectory() as NSString).appendingPathComponent("Applications")))

        // 6. P0 allowFileRead trap fix & unified 5-capability toggle parity.
        let offConfig = LocalToolsPermissionsConfig(
            allowFileWrite: false,
            allowOpenResource: false,
            allowShellExec: false,
            allowBrowserAutomation: false,
            actionsUnifiedV220: false
        )
        let offPolicy = LocalToolsRuntimePolicy(permissionsConfig: offConfig)
        XCTAssertFalse(offPolicy.allowFileRead, "P0: allowFileRead MUST be false when Local Actions is OFF")
        XCTAssertFalse(offPolicy.allowFileWrite)
        XCTAssertFalse(offPolicy.allowOpenResource)
        XCTAssertFalse(offPolicy.allowShellExec)
        XCTAssertFalse(offPolicy.allowBrowserAutomation)
        let offCaps = CapabilitiesBuilder.build(instanceID: "inst-test-off", policy: offPolicy)
        XCTAssertFalse(offCaps.fileRead)
        XCTAssertFalse(offCaps.fileWrite)
        XCTAssertFalse(offCaps.openResource)
        XCTAssertFalse(offCaps.shellExec)
        XCTAssertFalse(offCaps.browserAutomation)
        XCTAssertEqual(offCaps.authorizedDirCount, 0)

        let offDispatcher = ToolDispatcher(policyProvider: { offPolicy })
        let blockedRead = await offDispatcher.execute(
            WSToolInvokePayload(
                callID: "p0-read-off",
                toolName: "file_read",
                arguments: .object(["path": .string(normalWriteTarget.path)])
            )
        ) { _ in }
        XCTAssertFalse(blockedRead.ok)
        XCTAssertEqual(blockedRead.errorCode, "disabled")

        let onConfig = LocalToolsPermissionsConfig(
            allowFileWrite: true,
            allowOpenResource: true,
            allowShellExec: true,
            allowBrowserAutomation: true,
            actionsUnifiedV220: true
        )
        let onCaps = CapabilitiesBuilder.build(
            instanceID: "inst-test-on",
            policy: LocalToolsRuntimePolicy(permissionsConfig: onConfig)
        )
        XCTAssertTrue(onCaps.fileRead)
        XCTAssertTrue(onCaps.fileWrite)
        XCTAssertTrue(onCaps.openResource)
        XCTAssertTrue(onCaps.shellExec)
        XCTAssertTrue(onCaps.browserAutomation)
    }

    func testFourAntiEscalationMigrationScenarios() throws {
        // Scenario 1: Fresh install -> OFF.
        var fresh = LocalToolsPermissionsConfig()
        fresh.normalizeLegacyWithoutEscalation()
        XCTAssertFalse(fresh.actionsUnifiedEnabled)
        XCTAssertFalse(fresh.allowBrowserAutomation)
        XCTAssertFalse(fresh.hasLegacyPartialActions)

        // Scenario 2: Legacy browser-only auto-enabled -> OFF (NO silent privilege escalation!).
        let browserOnlyJSON = Data(#"""
        {
          "permission_mode": "tiered",
          "authorized_dirs": ["/Users/alice/Work"],
          "allow_file_write": false,
          "allow_open_resource": false,
          "allow_shell_exec": false,
          "allow_browser_automation": true,
          "allow_browser_automation_set": true,
          "browser_control_mode": "user_extension",
          "actions_unified_v220": false
        }
        """#.utf8)
        var browserOnly = try JSONDecoder().decode(LocalToolsPermissionsConfig.self, from: browserOnlyJSON)
        browserOnly.normalizeLegacyWithoutEscalation()
        XCTAssertFalse(browserOnly.actionsUnifiedEnabled)
        XCTAssertFalse(browserOnly.allowFileWrite)
        XCTAssertFalse(browserOnly.allowOpenResource)
        XCTAssertFalse(browserOnly.allowShellExec)
        XCTAssertFalse(browserOnly.allowBrowserAutomation)
        XCTAssertFalse(browserOnly.hasLegacyPartialActions)

        // Scenario 3: Legacy partial actions -> OFF + hasLegacyPartialActions == true.
        let partialJSON = Data(#"""
        {
          "permission_mode": "tiered",
          "allow_file_write": true,
          "allow_open_resource": true,
          "allow_shell_exec": false,
          "allow_browser_automation": true,
          "actions_unified_v220": false
        }
        """#.utf8)
        var partial = try JSONDecoder().decode(LocalToolsPermissionsConfig.self, from: partialJSON)
        partial.normalizeLegacyWithoutEscalation()
        XCTAssertFalse(partial.actionsUnifiedEnabled)
        XCTAssertFalse(partial.allowShellExec)
        XCTAssertFalse(partial.allowBrowserAutomation)
        XCTAssertTrue(partial.hasLegacyPartialActions)

        // Scenario 4: Legacy all-3 enabled -> ON + allowBrowserAutomation == true.
        let allThreeJSON = Data(#"""
        {
          "permission_mode": "tiered",
          "allow_file_write": true,
          "allow_open_resource": true,
          "allow_shell_exec": true,
          "allow_browser_automation": false,
          "actions_unified_v220": true
        }
        """#.utf8)
        var allThree = try JSONDecoder().decode(LocalToolsPermissionsConfig.self, from: allThreeJSON)
        allThree.normalizeLegacyWithoutEscalation()
        XCTAssertTrue(allThree.actionsUnifiedEnabled)
        XCTAssertTrue(allThree.allowBrowserAutomation)
        XCTAssertFalse(allThree.hasLegacyPartialActions)
    }

    func testR2SecurityAndMigrationEdgeCases() async throws {
        // 1. APFS mixed-case sensitive paths must be blocked case-insensitively.
        let mixedCaseSensitivePaths = [
            "/Users/alice/.SSH/ID_RSA",
            "/Users/alice/Library/Application Support/GOOGLE/CHROME/Default/Cookies",
            "/Users/alice/Library/Application Support/FAIRY/browser-profile/Cookies",
            "/Users/alice/Work/.Env.Local",
            "/Users/alice/Library/KEYCHAINS/login.keychain-db",
        ]
        for path in mixedCaseSensitivePaths {
            let verdict = FileSecurity.checkSensitivePath(path)
            XCTAssertTrue(verdict.blocked, "Expected APFS mixed-case sensitive path to be blocked: \(path)")
        }

        // 2. Creating a new leaf file under a symlinked parent directory escaping to a sensitive dir must fail.
        let sensitiveDir = outsideDir.appendingPathComponent(".ssh", isDirectory: true)
        try FileManager.default.createDirectory(at: sensitiveDir, withIntermediateDirectories: true)
        let symlinkParent = rootDir.appendingPathComponent("linked-dir")
        try FileManager.default.createSymbolicLink(at: symlinkParent, withDestinationURL: sensitiveDir)
        let newLeafUnderSymlinkParent = symlinkParent.appendingPathComponent("authorized_keys")

        let policy = fullPolicy(mode: .allowAll)
        let dispatcher = ToolDispatcher(policyProvider: { policy })
        let writeUnderSymlink = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "r2-symlink-parent-leaf",
                toolName: "file_write",
                mode: "commit",
                expectedHash: "__absent__",
                arguments: .object([
                    "path": .string(newLeafUnderSymlinkParent.path),
                    "content": .string("ssh-ed25519 AAAA..."),
                ])
            )
        ) { _ in }
        XCTAssertFalse(writeUnderSymlink.ok, "Writing new leaf under symlinked parent to .ssh must fail")
        XCTAssertEqual(writeUnderSymlink.errorCode, "sensitive_file_blocked")
        XCTAssertFalse(FileManager.default.fileExists(atPath: sensitiveDir.appendingPathComponent("authorized_keys").path))

        // 3. file_glob and file_grep must skip directory symlink escapes into sensitive directories.
        let secretInsideSsh = sensitiveDir.appendingPathComponent("secret.txt")
        try "TOP_SECRET_MARKER_R2".write(to: secretInsideSsh, atomically: true, encoding: .utf8)
        let benignFile = rootDir.appendingPathComponent("benign.txt")
        try "TOP_SECRET_MARKER_R2 benign".write(to: benignFile, atomically: true, encoding: .utf8)

        let globRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "r2-glob-dir-symlink",
                toolName: "file_glob",
                arguments: .object(["path": .string(rootDir.path), "pattern": .string("**/*.txt")])
            )
        ) { _ in }
        XCTAssertTrue(globRes.ok)
        XCTAssertTrue(globRes.content?.contains("benign.txt") == true)
        XCTAssertFalse(globRes.content?.contains("secret.txt") == true, "file_glob must not traverse directory symlink escape into .ssh")
        XCTAssertFalse(globRes.content?.contains("linked-dir") == true)

        let grepRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "r2-grep-dir-symlink",
                toolName: "file_grep",
                arguments: .object(["path": .string(rootDir.path), "query": .string("TOP_SECRET_MARKER_R2")])
            )
        ) { _ in }
        XCTAssertTrue(grepRes.ok)
        XCTAssertTrue(grepRes.content?.contains("benign.txt") == true)
        XCTAssertFalse(grepRes.content?.contains("secret.txt") == true, "file_grep must not traverse directory symlink escape into .ssh")
        XCTAssertFalse(grepRes.content?.contains("linked-dir") == true)

        // 4. Legacy JSON containing retired "browser_control_mode": "daily_browser_extension" decodes cleanly without escalation.
        let legacyExtensionJSON = Data(#"""
        {
          "permission_mode": "tiered",
          "allow_file_write": false,
          "allow_open_resource": false,
          "allow_shell_exec": false,
          "allow_browser_automation": true,
          "browser_control_mode": "daily_browser_extension",
          "actions_unified_v220": false
        }
        """#.utf8)
        var legacyDecoded = try JSONDecoder().decode(LocalToolsPermissionsConfig.self, from: legacyExtensionJSON)
        legacyDecoded.normalizeLegacyWithoutEscalation()
        XCTAssertFalse(legacyDecoded.actionsUnifiedEnabled)
        XCTAssertFalse(legacyDecoded.allowBrowserAutomation)
        XCTAssertFalse(legacyDecoded.allowFileWrite)
        XCTAssertFalse(legacyDecoded.allowShellExec)
        XCTAssertFalse(legacyDecoded.hasLegacyPartialActions)
    }
}
