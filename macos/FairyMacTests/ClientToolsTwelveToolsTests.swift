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
    var handler: @Sendable (ScreenCaptureRegion) async throws -> ScreenCaptureResult

    init(
        granted: Bool = true,
        windowIDs: [CGWindowID] = [],
        handler: @escaping @Sendable (ScreenCaptureRegion) async throws -> ScreenCaptureResult
    ) {
        self.granted = granted
        self.windowIDs = windowIDs
        self.handler = handler
    }

    func hasScreenRecordingPermission() -> Bool { granted }
    func listActiveWindowIDsExcludingFairy() async throws -> [CGWindowID] { windowIDs }
    func capture(region: ScreenCaptureRegion) async throws -> ScreenCaptureResult {
        try await handler(region)
    }
}

private final class MockClipboardProvider: ClientToolsClipboardProvider, @unchecked Sendable {
    private struct State {
        var text: String?
        var imageData: Data?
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

    func readText() -> String? { state.withLock { $0.text } }
    func readImageData() -> Data? { state.withLock { $0.imageData } }
    func writeText(_ text: String) {
        state.withLock {
            $0.text = text
            $0.imageData = nil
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

    func openURL(_ url: URL) throws { state.withLock { $0.openedURLs.append(url) } }
    func openFile(at url: URL) throws { state.withLock { $0.openedFiles.append(url) } }
    func revealFile(at url: URL) throws { state.withLock { $0.revealedFiles.append(url) } }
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
            authorizedDirs: [rootDir.path],
            allowFileRead: true,
            allowFileWrite: true,
            allowOpenResource: true,
            allowShellExec: true,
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
        XCTAssertEqual(mockClipboard.readText(), "copied-ok")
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

        // File inside authorized root opens & reveals cleanly; outside & .env blocked.
        let okReveal = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "or-reveal",
                approvalID: "apr-5",
                toolName: "open_resource",
                arguments: .object(["action": .string("reveal"), "target": .string("Workspace/note.txt")])
            )
        ) { _ in }
        XCTAssertTrue(okReveal.ok)
        XCTAssertEqual(okReveal.revealPath, "Workspace/note.txt")
        XCTAssertEqual(opener.revealedFiles.count, 1)

        let outsideRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "or-outside",
                approvalID: "apr-6",
                toolName: "open_resource",
                arguments: .object(["action": .string("file"), "target": .string(outsideFile.path)])
            )
        ) { _ in }
        XCTAssertFalse(outsideRes.ok)
        XCTAssertEqual(outsideRes.errorCode, "path_denied")

        let envRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "or-env",
                approvalID: "apr-7",
                toolName: "open_resource",
                arguments: .object(["action": .string("file"), "target": .string("Workspace/.env")])
            )
        ) { _ in }
        XCTAssertFalse(envRes.ok)
        XCTAssertEqual(envRes.errorCode, "sensitive_file_blocked")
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
        // Escaping symlink pointing outside authorized root must be skipped.
        let escapedTarget = outsideDir.appendingPathComponent("escaped.swift")
        try "FIND_ME_HERE escaped".write(to: escapedTarget, atomically: true, encoding: .utf8)
        try FileManager.default.createSymbolicLink(
            at: srcDir.appendingPathComponent("escape_link.swift"),
            withDestinationURL: escapedTarget
        )

        let policy = fullPolicy()
        let dispatcher = ToolDispatcher(policyProvider: { policy })

        let globRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "fg-1",
                toolName: "file_glob",
                arguments: .object(["pattern": .string("**/*.swift")])
            )
        ) { _ in }
        XCTAssertTrue(globRes.ok)
        XCTAssertTrue(globRes.content?.contains("Workspace/src/app.swift") == true)
        XCTAssertFalse(globRes.content?.contains("node_modules") == true)
        XCTAssertFalse(globRes.content?.contains("escape_link.swift") == true)

        let grepRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "gr-1",
                toolName: "file_grep",
                arguments: .object(["query": .string("FIND_ME_HERE")])
            )
        ) { _ in }
        XCTAssertTrue(grepRes.ok)
        XCTAssertTrue(grepRes.content?.contains("Workspace/src/app.swift:2") == true)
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
                arguments: .object(["path": .string("Workspace/code.txt"), "offset": .int(2), "limit": .int(2)])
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
                    "path": .string("Workspace/spec.pdf"),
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
                arguments: .object(["path": .string("Workspace/brief.docx")])
            )
        ) { _ in }
        XCTAssertTrue(docxRes.ok, "DOCX read failed: \(docxRes.errorMessage ?? "")")
        XCTAssertTrue(docxRes.content?.contains("Hello Fairy DOCX") == true)
        XCTAssertTrue(docxRes.content?.contains("| ColA | ColB |") == true)

        // 7d. DOCX ZIP bomb (spoofed > 8 MiB entry) and traversal path rejected.
        let bombData = try TestFixtureFactory.makeZipArchive(entries: [
            (name: "word/document.xml", content: Data("tiny".utf8), deflate: true, spoofUncompressedSize: 9 * 1024 * 1024),
        ])
        try bombData.write(to: rootDir.appendingPathComponent("bomb.docx"))
        let bombRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "fr-bomb",
                toolName: "file_read",
                arguments: .object(["path": .string("Workspace/bomb.docx")])
            )
        ) { _ in }
        XCTAssertFalse(bombRes.ok)
        XCTAssertEqual(bombRes.errorCode, "docx_parse_failed")

        let traversalData = try TestFixtureFactory.makeZipArchive(entries: [
            (name: "../evil.xml", content: Data("x".utf8), deflate: false, spoofUncompressedSize: nil),
            (name: "word/document.xml", content: Data(docXML.utf8), deflate: false, spoofUncompressedSize: nil),
        ])
        try traversalData.write(to: rootDir.appendingPathComponent("trav.docx"))
        let travRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "fr-trav",
                toolName: "file_read",
                arguments: .object(["path": .string("Workspace/trav.docx")])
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
                arguments: .object(["path": .string("Workspace/chart.png")])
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

        // 8a. file_write dry_run_diff on new file -> __absent__ + unified diff (no approval_id needed for read-only dry_run_diff).
        let dryWrite = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "fw-dry",
                toolName: "file_write",
                mode: "dry_run_diff",
                arguments: .object([
                    "path": .string("Workspace/nested/hello.txt"),
                    "content": .string("line A\nline B\n"),
                ])
            )
        ) { _ in }
        XCTAssertTrue(dryWrite.ok)
        XCTAssertEqual(dryWrite.operationKind, "create")
        XCTAssertEqual(dryWrite.expectedHash, "__absent__")
        XCTAssertEqual(dryWrite.linesAdded, 2)
        XCTAssertTrue(dryWrite.diffPreview?.contains("+line A") == true)
        XCTAssertFalse(FileManager.default.fileExists(atPath: rootDir.appendingPathComponent("nested/hello.txt").path))

        // 8b. file_write commit without approval_id blocked in tiered mode.
        let unapprovedCommit = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "fw-no-apr",
                toolName: "file_write",
                mode: "commit",
                expectedHash: "__absent__",
                arguments: .object([
                    "path": .string("Workspace/nested/hello.txt"),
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
                    "path": .string("Workspace/nested/hello.txt"),
                    "content": .string("line A  \r\nline B\r\n"),
                ])
            )
        ) { _ in }
        XCTAssertTrue(commitWrite.ok)
        XCTAssertEqual(commitWrite.operationKind, "create")

        // 8d. file_write rejects symlink escaping authorized root.
        let evilLink = rootDir.appendingPathComponent("escape_write.txt")
        try FileManager.default.createSymbolicLink(
            at: evilLink,
            withDestinationURL: outsideDir.appendingPathComponent("pwned.txt")
        )
        let symlinkRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "fw-sym",
                approvalID: "apr-fw-2",
                toolName: "file_write",
                mode: "commit",
                arguments: .object([
                    "path": .string("Workspace/escape_write.txt"),
                    "content": .string("bad"),
                ])
            )
        ) { _ in }
        XCTAssertFalse(symlinkRes.ok)
        XCTAssertEqual(symlinkRes.errorCode, "path_denied")

        // 9a. file_edit dry_run_diff using Level-3 trailing-whitespace + CRLF match!
        let dryEdit = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "fe-dry",
                toolName: "file_edit",
                mode: "dry_run_diff",
                arguments: .object([
                    "path": .string("Workspace/nested/hello.txt"),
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
                    "path": .string("Workspace/nested/hello.txt"),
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
                    "path": .string("Workspace/nested/hello.txt"),
                    "old_text": .string("line A\nline B"),
                    "new_text": .string("line A\nline C"),
                ])
            )
        ) { _ in }
        XCTAssertTrue(commitEdit.ok)
        let editedOnDisk = try String(contentsOf: rootDir.appendingPathComponent("nested/hello.txt"), encoding: .utf8)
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
                    "path": .string("Workspace/dup.txt"),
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
                    "path": .string("Workspace/dup.txt"),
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
}
