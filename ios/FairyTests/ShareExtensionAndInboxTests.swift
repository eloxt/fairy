import FairyCore
import Foundation
import XCTest
@testable import Fairy

@MainActor
final class ShareExtensionAndInboxTests: XCTestCase {
    private func makeTempDir() throws -> URL {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("FairyShareTests-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        return dir
    }

    private func makeIsolatedDefaults() -> UserDefaults {
        let suite = "com.fairy.share.tests.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defaults.removePersistentDomain(forName: suite)
        return defaults
    }

    func testSafariURLAndIdenticalTextDeduplicationAndAtomicManifest() throws {
        let root = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: root) }

        let fixedNow = Date(timeIntervalSince1970: 1_780_000_000)
        let inbox = ShareInbox(rootDirectory: root, nowProvider: { fixedNow })
        let manifest = try inbox.stageBatch(
            texts: ["https://fairy.example.com/docs/", "附带一段说明文字"],
            urls: ["https://fairy.example.com/docs"],
            files: []
        )

        XCTAssertEqual(manifest.items.count, 2, "Safari duplicate URL text must be deduplicated")
        XCTAssertEqual(manifest.items[0].kind, .url)
        XCTAssertEqual(manifest.items[0].urlString, "https://fairy.example.com/docs")
        XCTAssertEqual(manifest.items[1].kind, .text)
        XCTAssertEqual(manifest.items[1].text, "附带一段说明文字")

        let resolved = try XCTUnwrap(try inbox.readBatch(batchID: manifest.batchID))
        XCTAssertEqual(resolved.manifest, manifest)
    }

    func testMultiImageStagingPathTraversalRejectionAnd24HourGC() throws {
        let root = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: root) }

        let srcDir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: srcDir) }

        let img1 = srcDir.appendingPathComponent("img1.jpg")
        let img2 = srcDir.appendingPathComponent("img2.png")
        try Data([0xFF, 0xD8, 0xFF, 0xE0]).write(to: img1)
        try Data([0x89, 0x50, 0x4E, 0x47]).write(to: img2)

        // 1) Path traversal rejection
        let inbox = ShareInbox(rootDirectory: root)
        XCTAssertThrowsError(try inbox.readBatch(batchID: "../etc/passwd"))
        XCTAssertThrowsError(try inbox.readBatch(batchID: "not-a-uuid"))
        XCTAssertThrowsError(try inbox.deleteBatch(batchID: "../../secret"))

        // 2) Stage 2 images into an "expired" batch (25 hours old) and 1 fresh batch
        let expiredClock = Date().addingTimeInterval(-(25 * 3600))
        let oldInbox = ShareInbox(rootDirectory: root, nowProvider: { expiredClock })
        let oldManifest = try oldInbox.stageBatch(
            files: [
                ShareFileInput(sourceURL: img1, filename: "img1.jpg", mimeType: "image/jpeg"),
                ShareFileInput(sourceURL: img2, filename: "img2.png", mimeType: "image/png"),
            ]
        )

        let freshManifest = try inbox.stageBatch(texts: ["fresh share"])
        XCTAssertEqual(inbox.listReadyBatches().count, 2)

        let removed = inbox.garbageCollect(maxAge: ShareInbox.defaultGCMaxAge)
        XCTAssertEqual(removed, 1)
        XCTAssertNil(try inbox.readBatch(batchID: oldManifest.batchID))
        XCTAssertNotNil(try inbox.readBatch(batchID: freshManifest.batchID))
    }

    func testShareBatchSelectionPrefillsComposerWithoutAutoSendingAndDeletesBatch() async throws {
        let cacheDir = try makeTempDir()
        let shareDir = try makeTempDir()
        let srcDir = try makeTempDir()
        defer {
            try? FileManager.default.removeItem(at: cacheDir)
            try? FileManager.default.removeItem(at: shareDir)
            try? FileManager.default.removeItem(at: srcDir)
        }

        let pdfURL = srcDir.appendingPathComponent("report.pdf")
        try Data("%PDF-1.4 sample".utf8).write(to: pdfURL)

        let inbox = ShareInbox(rootDirectory: shareDir)
        let manifest = try inbox.stageBatch(
            texts: ["请帮我总结这篇文档"],
            urls: ["https://fairy.example.com/article"],
            files: [ShareFileInput(sourceURL: pdfURL, filename: "report.pdf", mimeType: "application/pdf")]
        )

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(initial: nil),
            defaults: makeIsolatedDefaults(),
            cacheDirectory: cacheDir,
            shareInboxDirectory: shareDir,
            bindAppDelegateHooks: false
        )

        // Simulate `fairy://share?batch=<uuid>` cold/warm handoff
        let route = DeepLinkRouter.route(url: URL(string: "fairy://share?batch=\(manifest.batchID)")!)
        XCTAssertEqual(route, .shareBatch(batchID: manifest.batchID))

        session.loadShareBatch(batchID: manifest.batchID)
        XCTAssertEqual(session.activeShareBatch?.manifest.batchID, manifest.batchID)

        // Selecting target bot must pre-fill composer & navigate, NEVER auto-send, and delete ShareInbox batch
        session.selectShareTargetBot(botID: "bot-target")

        XCTAssertNil(session.activeShareBatch)
        XCTAssertEqual(session.navigationPath, ["bot-target"])
        XCTAssertNil(session.ledgersByBotID["bot-target"], "ShareTargetSheet MUST NOT auto-send messages")

        let prefill = try XCTUnwrap(session.pendingSharePrefillByBotID["bot-target"])
        XCTAssertTrue(prefill.text.contains("https://fairy.example.com/article"))
        XCTAssertTrue(prefill.text.contains("请帮我总结这篇文档"))
        XCTAssertEqual(prefill.files.count, 1)
        XCTAssertEqual(prefill.files[0].filename, "report.pdf")
        XCTAssertTrue(FileManager.default.fileExists(atPath: prefill.files[0].stagedURL.path))
        AttachmentStagingStore.removeStagedFile(at: prefill.files[0].stagedURL)

        // Original App Group batch must be deleted immediately upon consumption
        XCTAssertNil(try inbox.readBatch(batchID: manifest.batchID))
    }
}
