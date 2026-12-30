import Foundation
#if canImport(ImageIO)
import CoreGraphics
import ImageIO
#endif
import Testing
@testable import FairyCore

@Suite("Share Module Tests")
struct ShareTests {
    @Test("ShareInbox rejects path traversal and invalid UUID batch IDs")
    func pathTraversalRejection() {
        let invalidIDs = [
            "",
            "../etc/passwd",
            "../../secret",
            "550e8400-e29b-41d4-a716-446655440000/../../evil",
            "550e8400-e29b-41d4-a716-446655440000\\evil",
            "not-a-uuid",
            " 550e8400-e29b-41d4-a716-446655440000 ",
        ]
        for bad in invalidIDs {
            #expect(throws: ShareInboxError.self) {
                _ = try ShareInbox.validateBatchID(bad)
            }
        }

        let valid = try? ShareInbox.validateBatchID("550E8400-E29B-41D4-A716-446655440000")
        #expect(valid == "550e8400-e29b-41d4-a716-446655440000")
    }

    @Test("ShareInbox deduplicates Safari URL + identical plain-text copy while keeping distinct notes")
    func safariURLAndTextDeduplication() {
        let items: [SharePayloadItem] = [
            SharePayloadItem(kind: .url, urlString: "https://example.com/article/"),
            SharePayloadItem(kind: .text, text: "https://example.com/article"),
            SharePayloadItem(kind: .text, text: "请帮我总结这篇长文"),
            SharePayloadItem(kind: .text, text: "请帮我总结这篇长文"),
        ]
        let deduped = ShareInbox.deduplicateItems(items)
        #expect(deduped.count == 2)
        #expect(deduped[0].kind == .url)
        #expect(deduped[1].kind == .text)
        #expect(deduped[1].text == "请帮我总结这篇长文")
    }

    @Test("ShareInbox stages files via streaming copy, hides incomplete directories without manifest, and deletes on consume")
    func atomicManifestVisibilityAndConsume() throws {
        let rootDir = FileManager.default.temporaryDirectory.appendingPathComponent("fairy-share-\(UUID().uuidString)")
        let srcDir = FileManager.default.temporaryDirectory.appendingPathComponent("fairy-share-src-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: rootDir, withIntermediateDirectories: true)
        try FileManager.default.createDirectory(at: srcDir, withIntermediateDirectories: true)
        defer {
            try? FileManager.default.removeItem(at: rootDir)
            try? FileManager.default.removeItem(at: srcDir)
        }

        let inbox = ShareInbox(rootDirectory: rootDir)

        // Create an incomplete/crashed batch directory without manifest.json -> must be invisible!
        let incompleteID = UUID().uuidString.lowercased()
        let incompleteDir = rootDir.appendingPathComponent(incompleteID, isDirectory: true)
        try FileManager.default.createDirectory(at: incompleteDir, withIntermediateDirectories: true)
        try Data("partial".utf8).write(to: incompleteDir.appendingPathComponent("temp.png"))
        #expect(inbox.listReadyBatches().isEmpty)
        #expect(try inbox.readBatch(batchID: incompleteID) == nil)

        // Stage a valid batch with file + Safari duplicate URL/text
        let sampleFile = srcDir.appendingPathComponent("notes.txt")
        let sampleContent = Data("Hello from Share Extension!".utf8)
        try sampleContent.write(to: sampleFile)

        let manifest = try inbox.stageBatch(
            texts: ["https://fairy.example.com/doc", "附带说明"],
            urls: ["https://fairy.example.com/doc/"],
            files: [ShareFileInput(sourceURL: sampleFile, filename: "../evil/notes.txt", mimeType: "text/plain")]
        )
        #expect(manifest.items.count == 3) // 1 url + 1 distinct text + 1 file
        #expect(inbox.listReadyBatches().count == 1)

        let resolved = try #require(try inbox.readBatch(batchID: manifest.batchID))
        let fileItem = try #require(resolved.manifest.items.first(where: { $0.kind == .file }))
        #expect(fileItem.filename == "notes.txt")
        let rel = try #require(fileItem.relativeFilePath)
        let stagedFileURL = try #require(resolved.fileURLsByRelativePath[rel])
        #expect(try Data(contentsOf: stagedFileURL) == sampleContent)

        // Consume & delete batch
        try inbox.deleteBatch(batchID: manifest.batchID)
        #expect(inbox.listReadyBatches().isEmpty)
    }

    @Test("ShareInbox 24-hour garbage collection cleans expired batches and preserves fresh ones")
    func twentyFourHourGarbageCollection() throws {
        let rootDir = FileManager.default.temporaryDirectory.appendingPathComponent("fairy-share-gc-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: rootDir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: rootDir) }

        let t0 = Date(timeIntervalSince1970: 1_700_000_000)
        let oldInbox = ShareInbox(rootDirectory: rootDir, nowProvider: { t0 })
        let oldBatch = try oldInbox.stageBatch(texts: ["old batch"])

        let t23h = t0.addingTimeInterval(23 * 3600)
        let freshInbox = ShareInbox(rootDirectory: rootDir, nowProvider: { t23h })
        let freshBatch = try freshInbox.stageBatch(texts: ["fresh batch"])

        // At t0 + 25h: oldBatch is 25h old (>24h -> purged), freshBatch is 2h old (<24h -> kept)
        let t25h = t0.addingTimeInterval(25 * 3600)
        let gcInbox = ShareInbox(rootDirectory: rootDir, nowProvider: { t25h })
        let removed = gcInbox.garbageCollect()
        #expect(removed == 1)

        let remaining = gcInbox.listReadyBatches()
        #expect(remaining.map(\.batchID) == [freshBatch.batchID])
        #expect(try gcInbox.readBatch(batchID: oldBatch.batchID) == nil)
    }

    @Test("ShareInbox deleteAllBatches wipes all directories and safely ignores missing root")
    func deleteAllBatchesAndMissingRoot() throws {
        let missingRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-share-missing-\(UUID().uuidString)")
        let missingInbox = ShareInbox(rootDirectory: missingRoot)
        try missingInbox.deleteAllBatches()

        let rootDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-share-wipe-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: rootDir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: rootDir) }

        let inbox = ShareInbox(rootDirectory: rootDir)
        _ = try inbox.stageBatch(texts: ["batch 1"])
        _ = try inbox.stageBatch(texts: ["batch 2"])
        #expect(inbox.listReadyBatches().count == 2)

        try inbox.deleteAllBatches()
        #expect(inbox.listReadyBatches().isEmpty)
    }

    @Test("ShareAttachmentTypeSelector prioritizes PDF over generic fileURL")
    func pdfPrioritizedOverFileURL() {
        let supported: Set<String> = [
            ShareAttachmentTypeSelector.fileURLTypeIdentifier,
            ShareAttachmentTypeSelector.pdfTypeIdentifier,
            ShareAttachmentTypeSelector.dataTypeIdentifier,
        ]
        let ordered = ShareAttachmentTypeSelector.orderedBranches { supported.contains($0) }
        #expect(ordered.first == .pdf)
        #expect(ordered == [.pdf, .fileURL, .data])
    }

    @Test("ImageUploadNormalizer sniffs magic bytes and transcodes non-whitelisted TIFF/HEIC to JPEG")
    func imageUploadNormalizerTranscodesNonWhitelistedImage() throws {
        #expect(ImageUploadNormalizer.detectSupportedImageMagic(prefix: Data([0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A])) == "image/png")
        #expect(ImageUploadNormalizer.detectSupportedImageMagic(prefix: Data([0xFF, 0xD8, 0xFF, 0xE0])) == "image/jpeg")
        #expect(ImageUploadNormalizer.detectSupportedImageMagic(prefix: Data("GIF89a".utf8)) == "image/gif")
        #expect(ImageUploadNormalizer.detectSupportedImageMagic(prefix: Data("RIFF\u{00}\u{00}\u{00}\u{00}WEBP".utf8)) == "image/webp")
        #expect(ImageUploadNormalizer.detectSupportedImageMagic(prefix: Data("%PDF-1.7".utf8)) == nil)

        #if canImport(ImageIO)
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-norm-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let tiffURL = dir.appendingPathComponent("photo.tiff")
        let colorSpace = CGColorSpaceCreateDeviceRGB()
        let ctx = try #require(CGContext(
            data: nil,
            width: 128,
            height: 96,
            bitsPerComponent: 8,
            bytesPerRow: 128 * 4,
            space: colorSpace,
            bitmapInfo: CGImageAlphaInfo.noneSkipLast.rawValue
        ))
        ctx.setFillColor(red: 0.4, green: 0.3, blue: 0.8, alpha: 1.0)
        ctx.fill(CGRect(x: 0, y: 0, width: 128, height: 96))
        let cgImage = try #require(ctx.makeImage())
        let dest = try #require(CGImageDestinationCreateWithURL(tiffURL as CFURL, "public.tiff" as CFString, 1, nil))
        CGImageDestinationAddImage(dest, cgImage, nil)
        #expect(CGImageDestinationFinalize(dest))

        let result = ImageUploadNormalizer.normalizeIfNeeded(
            fileURL: tiffURL,
            filename: "photo.tiff",
            mimeType: "image/tiff",
            outputDirectory: dir,
            deleteSourceOnTranscode: true
        )
        #expect(result.didTranscode == true)
        #expect(result.filename == "photo.jpg")
        #expect(result.mimeType == "image/jpeg")
        #expect(ImageUploadNormalizer.detectSupportedImageMagic(at: result.fileURL) == "image/jpeg")
        #expect(!FileManager.default.fileExists(atPath: tiffURL.path))
        #endif
    }
}
