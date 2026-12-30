import FairyCore
import Foundation
import ImageIO
import UIKit
import UniformTypeIdentifiers
import XCTest
@testable import Fairy

@MainActor
final class AttachmentUploaderTests: XCTestCase {
    private func makeTempDir() throws -> URL {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("FairyAttachmentTests-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        return dir
    }

    /// Generates a genuine 4000×3000 JPEG on disk with an optional EXIF orientation tag
    /// using CoreGraphics + ImageIO so we can verify `CGImageSource` thumbnail downsampling (INV-10 / PM-460).
    private func createHighResJPEG(
        at url: URL,
        width: Int = 4000,
        height: Int = 3000,
        exifOrientation: Int = 1
    ) throws {
        let colorSpace = CGColorSpaceCreateDeviceRGB()
        let bitmapInfo = CGImageAlphaInfo.noneSkipLast.rawValue
        guard let ctx = CGContext(
            data: nil,
            width: width,
            height: height,
            bitsPerComponent: 8,
            bytesPerRow: width * 4,
            space: colorSpace,
            bitmapInfo: bitmapInfo
        ) else {
            XCTFail("Failed to allocate CGContext")
            return
        }
        ctx.setFillColor(red: 0.15, green: 0.45, blue: 0.78, alpha: 1.0)
        ctx.fill(CGRect(x: 0, y: 0, width: width, height: height))
        ctx.setFillColor(red: 0.92, green: 0.25, blue: 0.22, alpha: 1.0)
        ctx.fill(CGRect(x: 0, y: 0, width: width / 2, height: height / 3))

        guard let cgImage = ctx.makeImage(),
              let dest = CGImageDestinationCreateWithURL(
                url as CFURL,
                UTType.jpeg.identifier as CFString,
                1,
                nil
              ) else {
            XCTFail("Failed to create CGImageDestination")
            return
        }

        let props: [CFString: Any] = [
            kCGImageDestinationLossyCompressionQuality: 0.7,
            kCGImagePropertyOrientation: exifOrientation,
        ]
        CGImageDestinationAddImage(dest, cgImage, props as CFDictionary)
        XCTAssertTrue(CGImageDestinationFinalize(dest))
    }

    func testCGImageSourceDownsamplesMultiple4000x3000JPEGsTo256pxWithExifTransform() async throws {
        let dir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: dir) }

        // Test 3 consecutive 4000×3000 photos including EXIF orientation 6 (90° CW rotation: 4000x3000 -> 3000x4000)
        let orientations = [1, 6, 3]
        for (idx, orientation) in orientations.enumerated() {
            let fileURL = dir.appendingPathComponent("highres-\(idx).jpg")
            try autoreleasepool {
                try createHighResJPEG(at: fileURL, width: 4000, height: 3000, exifOrientation: orientation)
            }

            let thumb = await AttachmentThumbnailGenerator.generateThumbnailAsync(
                from: fileURL,
                maxPixelSize: 256
            )
            let image = try XCTUnwrap(thumb, "Expected thumbnail for highres-\(idx).jpg")
            let cg = try XCTUnwrap(image.cgImage)

            XCTAssertLessThanOrEqual(max(cg.width, cg.height), 256, "Longest edge must not exceed 256px")
            XCTAssertGreaterThanOrEqual(max(cg.width, cg.height), 200)

            if orientation == 6 {
                // 90° rotated 4000x3000 should become portrait (height > width) when kCGImageSourceCreateThumbnailWithTransform is enabled
                XCTAssertGreaterThan(cg.height, cg.width, "EXIF orientation 6 must apply transform")
            } else {
                XCTAssertGreaterThan(cg.width, cg.height)
            }
        }
    }

    func testStreamingMultipartFileAssemblyAndStagingCleanup() async throws {
        let dir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: dir) }

        let photoURL = dir.appendingPathComponent("sample.jpg")
        try createHighResJPEG(at: photoURL, width: 640, height: 480, exifOrientation: 1)

        // Verify FairyAPIClient.buildMultipartFile produces valid RFC 7578 multipart with field "file"
        let boundary = "FairyBoundary-Test123"
        let multipartURL = try FairyAPIClient.buildMultipartFile(
            sourceFileURL: photoURL,
            fieldName: "file",
            filename: "sample.jpg",
            mimeType: "image/jpeg",
            boundary: boundary
        )
        defer { try? FileManager.default.removeItem(at: multipartURL) }

        let multipartData = try Data(contentsOf: multipartURL)
        let prefixStr = String(decoding: multipartData.prefix(256), as: UTF8.self)
        XCTAssertTrue(prefixStr.contains("--\(boundary)"))
        XCTAssertTrue(prefixStr.contains("name=\"file\""))
        XCTAssertTrue(prefixStr.contains("filename=\"sample.jpg\""))
        XCTAssertTrue(prefixStr.contains("Content-Type: image/jpeg"))

        // Verify AttachmentUploader stages file, reports progress, generates thumbnail, and cleans up staged file on send
        let uploader = AttachmentUploader(
            botID: "bot-attach",
            uploadRunner: { botID, fileURL, filename, mimeType, onProgress in
                XCTAssertEqual(botID, "bot-attach")
                XCTAssertTrue(FileManager.default.fileExists(atPath: fileURL.path))
                onProgress(0.5)
                try? await Task.sleep(nanoseconds: 15_000_000)
                onProgress(1.0)
                return AttachmentDTO(
                    id: "att-1",
                    botID: botID,
                    kind: .image,
                    filename: filename,
                    mimeType: mimeType,
                    sizeBytes: 12345,
                    width: 640,
                    height: 480,
                    thumbnailURL: "/v1/attachments/att-1/thumbnail",
                    contentURL: "/v1/attachments/att-1/content"
                )
            }
        )

        let itemID = try XCTUnwrap(
            uploader.stageAndUpload(
                sourceURL: photoURL,
                filename: "sample.jpg",
                mimeType: "image/jpeg",
                copyIntoStaging: true
            )
        )
        let stagedURL = try XCTUnwrap(uploader.items.first(where: { $0.id == itemID })?.stagedURL)
        XCTAssertTrue(FileManager.default.fileExists(atPath: stagedURL.path))

        for _ in 0..<40 {
            if uploader.uploadedAttachments.count == 1 && uploader.items.first?.thumbnail != nil {
                break
            }
            try? await Task.sleep(nanoseconds: 20_000_000)
        }

        XCTAssertEqual(uploader.uploadedAttachments.map(\.id), ["att-1"])
        XCTAssertNotNil(uploader.items.first?.thumbnail)
        XCTAssertTrue(uploader.canSendAttachments)

        let consumed = uploader.consumeUploadedAttachmentsForSend()
        XCTAssertEqual(consumed.count, 1)
        XCTAssertTrue(uploader.items.isEmpty)
        XCTAssertFalse(
            FileManager.default.fileExists(atPath: stagedURL.path),
            "Local staging temp file must be removed after send"
        )
    }

    func testAttachmentPolicyRejectsOversizedImageAndEnforcesMaxFiveAttachments() throws {
        let dir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: dir) }

        let hugeURL = dir.appendingPathComponent("huge.jpg")
        // Write > 10MB file
        let chunk = Data(repeating: 0xAA, count: 1024 * 1024)
        FileManager.default.createFile(atPath: hugeURL.path, contents: nil)
        let handle = try FileHandle(forWritingTo: hugeURL)
        for _ in 0..<11 {
            try handle.write(contentsOf: chunk)
        }
        try handle.close()

        let uploader = AttachmentUploader(
            botID: "bot-limit",
            uploadRunner: { botID, _, filename, mimeType, _ in
                AttachmentDTO(
                    id: UUID().uuidString,
                    botID: botID,
                    kind: .document,
                    filename: filename,
                    mimeType: mimeType,
                    sizeBytes: 10,
                    contentURL: "/v1/attachments/x/content"
                )
            }
        )

        let rejected = uploader.stageAndUpload(sourceURL: hugeURL, filename: "huge.jpg", mimeType: "image/jpeg")
        XCTAssertNil(rejected)
        XCTAssertNotNil(uploader.validationError)

        // Stage 5 valid docs -> 6th must be rejected
        let smallDoc = dir.appendingPathComponent("note.txt")
        try Data("hello".utf8).write(to: smallDoc)
        for i in 1...5 {
            let id = uploader.stageAndUpload(sourceURL: smallDoc, filename: "note-\(i).txt", mimeType: "text/plain")
            XCTAssertNotNil(id)
        }
        let sixth = uploader.stageAndUpload(sourceURL: smallDoc, filename: "note-6.txt", mimeType: "text/plain")
        XCTAssertNil(sixth)
        XCTAssertEqual(uploader.items.count, 5)
        uploader.cleanupAllLocalStaging()
    }
}
