import FairyCore
import Foundation
import UniformTypeIdentifiers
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
        XCTAssertEqual(session.activeBotID, "bot-target")
        XCTAssertFalse(session.isDrawerOpen)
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

    // MARK: - R2 Regression Tests (P0-2, P1-3, P2-6)

    func testR2_P0_2_LogoutTeardownWipesShareInboxSoNextAccountNeverSeesPreviousBatch() async throws {
        let cacheDir = try makeTempDir()
        let shareDir = try makeTempDir()
        defer {
            try? FileManager.default.removeItem(at: cacheDir)
            try? FileManager.default.removeItem(at: shareDir)
        }

        let inbox = ShareInbox(rootDirectory: shareDir)
        let secretBatch = try inbox.stageBatch(texts: ["账号 A 的私密分享内容"])
        XCTAssertEqual(inbox.listReadyBatches().count, 1)

        let sessionA = AppSessionController(
            tokenStore: InMemoryTokenStore(
                initial: AuthCredentials(
                    accessToken: "tok-a",
                    accessExpiresAt: Date().addingTimeInterval(3600),
                    refreshToken: "ref-a",
                    refreshExpiresAt: Date().addingTimeInterval(86400),
                    deviceID: "dev-a",
                    userID: "user-a"
                )
            ),
            defaults: makeIsolatedDefaults(),
            cacheDirectory: cacheDir,
            shareInboxDirectory: shareDir,
            bindAppDelegateHooks: false
        )

        // Logout Account A -> must wipe all batches from ShareInbox disk
        await sessionA.logout()
        XCTAssertTrue(inbox.listReadyBatches().isEmpty, "Logout must delete all on-disk ShareInbox batches")
        XCTAssertNil(try inbox.readBatch(batchID: secretBatch.batchID))

        // Account B launches and scans pending ShareInbox batches -> must NOT pop up Account A's share
        let sessionB = AppSessionController(
            tokenStore: InMemoryTokenStore(
                initial: AuthCredentials(
                    accessToken: "tok-b",
                    accessExpiresAt: Date().addingTimeInterval(3600),
                    refreshToken: "ref-b",
                    refreshExpiresAt: Date().addingTimeInterval(86400),
                    deviceID: "dev-b",
                    userID: "user-b"
                )
            ),
            defaults: makeIsolatedDefaults(),
            cacheDirectory: cacheDir,
            shareInboxDirectory: shareDir,
            bindAppDelegateHooks: false
        )
        sessionB.scanPendingShareBatches()
        XCTAssertNil(sessionB.activeShareBatch, "Account B must never see Account A's share batch")

        // Verify GC excludes currently active batch (P2-6)
        let expiredClock = Date().addingTimeInterval(-(25 * 3600))
        let oldInbox = ShareInbox(rootDirectory: shareDir, nowProvider: { expiredClock })
        let activeBatch = try oldInbox.stageBatch(texts: ["正在展示中的分享"])
        let orphanBatch = try oldInbox.stageBatch(texts: ["孤儿过期分享"])
        let removed = inbox.garbageCollect(
            maxAge: ShareInbox.defaultGCMaxAge,
            excludingBatchIDs: [activeBatch.batchID]
        )
        XCTAssertEqual(removed, 1)
        XCTAssertNotNil(try inbox.readBatch(batchID: activeBatch.batchID), "Active batch must be excluded from GC")
        XCTAssertNil(try inbox.readBatch(batchID: orphanBatch.batchID))
    }

    func testR2_P1_3_DualConformingFileURLAndPDFPrioritizesPDFBranch() {
        let provider = NSItemProvider()
        // Register `public.file-url` BEFORE `com.adobe.pdf` to prove priority order is independent of registration order.
        provider.registerDataRepresentation(forTypeIdentifier: UTType.fileURL.identifier, visibility: .all) { completion in
            completion(Data("file:///tmp/report.pdf".utf8), nil)
            return nil
        }
        provider.registerDataRepresentation(forTypeIdentifier: UTType.pdf.identifier, visibility: .all) { completion in
            completion(Data("%PDF-1.7".utf8), nil)
            return nil
        }

        let branches = ShareAttachmentTypeSelector.orderedBranches { typeID in
            provider.hasItemConformingToTypeIdentifier(typeID)
        }
        XCTAssertEqual(branches.first, .pdf, "Dual-conforming fileURL + PDF provider must select .pdf branch first")
        let pdfIndex = branches.firstIndex(of: .pdf)
        let fileURLIndex = branches.firstIndex(of: .fileURL)
        XCTAssertNotNil(pdfIndex)
        XCTAssertNotNil(fileURLIndex)
        XCTAssertLessThan(pdfIndex!, fileURLIndex!)
    }
}
