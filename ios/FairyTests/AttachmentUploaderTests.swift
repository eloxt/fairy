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

    // MARK: - R2 Regression Tests (P0-1, P0-2, P2-2, P2-3)

    private func createImage(
        at url: URL,
        typeIdentifier: String,
        width: Int = 320,
        height: Int = 240
    ) -> Bool {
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
            return false
        }
        ctx.setFillColor(red: 0.2, green: 0.6, blue: 0.4, alpha: 1.0)
        ctx.fill(CGRect(x: 0, y: 0, width: width, height: height))
        guard let cgImage = ctx.makeImage(),
              let dest = CGImageDestinationCreateWithURL(url as CFURL, typeIdentifier as CFString, 1, nil) else {
            return false
        }
        CGImageDestinationAddImage(dest, cgImage, nil)
        return CGImageDestinationFinalize(dest)
    }

    func testR2_P0_1_HEICOrTIFFTranscodesOffMainToValidJPEGAndNarrowDocumentPickerTypes() async throws {
        // 1) Verify DocumentPickerSheet excludes `.rtf` and broad `.image`, and includes explicit image types.
        let allowed = DocumentPickerSheet.supportedContentTypes
        XCTAssertFalse(allowed.contains(.rtf), "DocumentPickerSheet must not allow unsupported .rtf")
        XCTAssertFalse(allowed.contains(.image), "DocumentPickerSheet must not allow broad .image")
        XCTAssertTrue(allowed.contains(.png))
        XCTAssertTrue(allowed.contains(.jpeg))
        XCTAssertTrue(allowed.contains(.webP))
        XCTAssertTrue(allowed.contains(.gif))
        XCTAssertTrue(allowed.contains(.heic))
        XCTAssertTrue(allowed.contains(.heif))

        // 2) Generate a real HEIC (falling back to TIFF if simulator codec unavailable) and verify off-main transcode.
        let dir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: dir) }

        let heicURL = dir.appendingPathComponent("iphone_photo.heic")
        let sourceURL: URL
        let sourceFilename: String
        let sourceMIME: String
        if createImage(at: heicURL, typeIdentifier: UTType.heic.identifier, width: 400, height: 300) {
            sourceURL = heicURL
            sourceFilename = "iphone_photo.heic"
            sourceMIME = "image/heic"
        } else {
            let tiffURL = dir.appendingPathComponent("raw_photo.tiff")
            XCTAssertTrue(createImage(at: tiffURL, typeIdentifier: UTType.tiff.identifier, width: 400, height: 300))
            sourceURL = tiffURL
            sourceFilename = "raw_photo.tiff"
            sourceMIME = "image/tiff"
        }

        // Confirm original file does NOT have PNG/JPEG/WebP/GIF magic bytes
        XCTAssertNil(ImageUploadNormalizer.detectSupportedImageMagic(at: sourceURL))

        final class CapturedUpload: @unchecked Sendable {
            private let lock = NSLock()
            var filename: String?
            var mimeType: String?
            var magicPrefix: Data?
            func record(filename: String, mimeType: String, fileURL: URL) {
                let prefix = try? Data(contentsOf: fileURL).prefix(12)
                lock.withLock {
                    self.filename = filename
                    self.mimeType = mimeType
                    self.magicPrefix = prefix
                }
            }
        }
        let captured = CapturedUpload()

        let uploader = AttachmentUploader(
            botID: "bot-heic",
            uploadRunner: { botID, fileURL, filename, mimeType, onProgress in
                captured.record(filename: filename, mimeType: mimeType, fileURL: fileURL)
                onProgress(1.0)
                return AttachmentDTO(
                    id: "att-heic-jpg",
                    botID: botID,
                    kind: .image,
                    filename: filename,
                    mimeType: mimeType,
                    sizeBytes: 4096,
                    width: 400,
                    height: 300,
                    thumbnailURL: "/v1/attachments/att-heic-jpg/thumbnail",
                    contentURL: "/v1/attachments/att-heic-jpg/content"
                )
            }
        )

        let itemID = try XCTUnwrap(
            uploader.stageAndUpload(
                sourceURL: sourceURL,
                filename: sourceFilename,
                mimeType: sourceMIME,
                copyIntoStaging: true
            )
        )
        let originalStagedURL = try XCTUnwrap(uploader.items.first(where: { $0.id == itemID })?.stagedURL)

        for _ in 0..<60 where uploader.uploadedAttachments.isEmpty {
            try? await Task.sleep(nanoseconds: 20_000_000)
        }

        XCTAssertEqual(uploader.uploadedAttachments.count, 1)
        XCTAssertTrue(captured.filename?.hasSuffix(".jpg") == true, "Transcoded filename must end with .jpg")
        XCTAssertEqual(captured.mimeType, "image/jpeg", "Transcoded MIME must be image/jpeg")
        let magic = try XCTUnwrap(captured.magicPrefix)
        XCTAssertEqual(ImageUploadNormalizer.detectSupportedImageMagic(prefix: magic), "image/jpeg")
        XCTAssertFalse(
            FileManager.default.fileExists(atPath: originalStagedURL.path),
            "Original staged HEIC/TIFF temp file must be removed after transcode"
        )

        uploader.cleanupPendingStagedFiles()
    }

    func testR2_P2_2_And_P2_3_StreamingMultipartUploader401RefreshRetryHeadersAndDeinitCleanup() async throws {
        let dir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: dir) }

        let sampleURL = dir.appendingPathComponent("retry.jpg")
        try createHighResJPEG(at: sampleURL, width: 120, height: 90)

        // Setup custom URLProtocol to intercept real StreamingMultipartUploader requests without sockets.
        final class MockUploadURLProtocol: URLProtocol, @unchecked Sendable {
            static let lock = NSLock()
            nonisolated(unsafe) static var capturedRequests: [URLRequest] = []
            nonisolated(unsafe) static var responseHandler: (@Sendable (URLRequest, Int) -> (Int, Data))?

            override class func canInit(with request: URLRequest) -> Bool { true }
            override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

            override func startLoading() {
                let (attempt, handler) = Self.lock.withLock { () -> (Int, (@Sendable (URLRequest, Int) -> (Int, Data))?) in
                    Self.capturedRequests.append(request)
                    return (Self.capturedRequests.count, Self.responseHandler)
                }
                let (status, body) = handler?(request, attempt) ?? (500, Data())
                let resp = HTTPURLResponse(
                    url: request.url ?? URL(string: "https://fairy.example.com")!,
                    statusCode: status,
                    httpVersion: "HTTP/1.1",
                    headerFields: ["Content-Type": "application/json"]
                )!
                client?.urlProtocol(self, didReceive: resp, cacheStoragePolicy: .notAllowed)
                client?.urlProtocol(self, didLoad: body)
                client?.urlProtocolDidFinishLoading(self)
            }

            override func stopLoading() {}
        }

        MockUploadURLProtocol.lock.withLock {
            MockUploadURLProtocol.capturedRequests = []
        }

        let uploadedDTO = AttachmentDTO(
            id: "att-retry-ok",
            botID: "bot-safe",
            kind: .image,
            filename: "retry.jpg",
            mimeType: "image/jpeg",
            sizeBytes: 512,
            contentURL: "/v1/attachments/att-retry-ok/content"
        )
        struct Envelope<T: Encodable>: Encodable { let ok = true; let data: T }
        let okData = try FairyJSON.encoder.encode(Envelope(data: uploadedDTO))

        MockUploadURLProtocol.lock.withLock {
            MockUploadURLProtocol.responseHandler = { _, attempt in
                if attempt == 1 {
                    return (401, Data(#"{"ok":false,"error":{"code":"UNAUTHORIZED","message":"expired"}}"#.utf8))
                }
                return (200, okData)
            }
        }

        let store = InMemoryTokenStore(
            initial: AuthCredentials(
                accessToken: "expired-access",
                accessExpiresAt: Date().addingTimeInterval(3600),
                refreshToken: "valid-refresh",
                refreshExpiresAt: Date().addingTimeInterval(86400),
                deviceID: "dev-up",
                userID: "u-up"
            )
        )
        let authActor = AuthTokenActor(store: store)
        await authActor.setRefreshHandler { _, deviceID in
            AuthCredentials(
                accessToken: "refreshed-access",
                accessExpiresAt: Date().addingTimeInterval(3600),
                refreshToken: "new-refresh",
                refreshExpiresAt: Date().addingTimeInterval(86400),
                deviceID: deviceID,
                userID: "u-up"
            )
        }

        let apiClient = try FairyAPIClient(
            baseURLString: "https://fairy.example.com",
            authActor: authActor,
            timezoneIdentifier: "Asia/Shanghai"
        )

        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [MockUploadURLProtocol.self]

        // Traversal botID must be rejected via FairyAPIClient.escapePathSegment
        do {
            _ = try await StreamingMultipartUploader.upload(
                apiClient: apiClient,
                botID: "../evil",
                fileURL: sampleURL,
                filename: "retry.jpg",
                mimeType: "image/jpeg",
                sessionConfiguration: config,
                onProgress: { _ in }
            )
            XCTFail("Expected traversal botID to throw invalidPathParameter")
        } catch FairyAPIError.invalidPathParameter {
            // Expected
        }

        // Valid upload must hit 401 -> refresh -> retry strictly once with platform & timezone headers
        let dto = try await StreamingMultipartUploader.upload(
            apiClient: apiClient,
            botID: "bot-safe",
            fileURL: sampleURL,
            filename: "retry.jpg",
            mimeType: "image/jpeg",
            sessionConfiguration: config,
            onProgress: { _ in }
        )
        XCTAssertEqual(dto.id, "att-retry-ok")

        let requests = MockUploadURLProtocol.lock.withLock { MockUploadURLProtocol.capturedRequests }
        XCTAssertEqual(requests.count, 2, "401 must refresh and retry strictly once")
        XCTAssertEqual(requests[0].value(forHTTPHeaderField: "Authorization"), "Bearer expired-access")
        XCTAssertEqual(requests[1].value(forHTTPHeaderField: "Authorization"), "Bearer refreshed-access")
        XCTAssertEqual(requests[1].value(forHTTPHeaderField: FairyAPIClient.clientPlatformHeader), "ios")
        XCTAssertEqual(requests[1].value(forHTTPHeaderField: FairyAPIClient.timezoneHeader), "Asia/Shanghai")

        // Verify AttachmentUploader.deinit cleans up unsent staged files from FairyUploadStaging (P2-3)
        var stagedPathOnDeinit: URL?
        do {
            let tempUploader = AttachmentUploader(
                botID: "bot-deinit",
                uploadRunner: { _, _, _, _, _ in
                    try await Task.sleep(nanoseconds: 5_000_000_000)
                    throw CancellationError()
                }
            )
            let id = try XCTUnwrap(
                tempUploader.stageAndUpload(
                    sourceURL: sampleURL,
                    filename: "unsent.jpg",
                    mimeType: "image/jpeg",
                    copyIntoStaging: true
                )
            )
            stagedPathOnDeinit = tempUploader.items.first(where: { $0.id == id })?.stagedURL
            XCTAssertTrue(FileManager.default.fileExists(atPath: try XCTUnwrap(stagedPathOnDeinit).path))
        }
        // `tempUploader` has now deallocated
        let removedURL = try XCTUnwrap(stagedPathOnDeinit)
        XCTAssertFalse(
            FileManager.default.fileExists(atPath: removedURL.path),
            "AttachmentUploader.deinit must remove unsent staged temp files from FairyUploadStaging"
        )
    }

    func testR2_P0_2_AttachmentImageCacheGenerationFenceBlocksStaleInFlightWrite() async throws {
        let dir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: dir) }

        let imgURL = dir.appendingPathComponent("secret.jpg")
        try createHighResJPEG(at: imgURL, width: 120, height: 120)
        let imgData = try Data(contentsOf: imgURL)

        actor DelayedImageTransport: HTTPTransport {
            let payload: Data
            init(payload: Data) { self.payload = payload }
            func send(_ request: HTTPRequest) async throws -> HTTPResponse {
                try await Task.sleep(nanoseconds: 100_000_000)
                return HTTPResponse(statusCode: 200, headers: ["Content-Type": "image/jpeg"], body: payload)
            }
            func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
                HTTPResponse(statusCode: 200)
            }
            func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
                throw FairyAPIError.transportError("unused")
            }
        }

        let store = InMemoryTokenStore(
            initial: AuthCredentials(
                accessToken: "tok",
                accessExpiresAt: Date().addingTimeInterval(3600),
                refreshToken: "ref",
                refreshExpiresAt: Date().addingTimeInterval(86400),
                deviceID: "dev",
                userID: "u-old"
            )
        )
        let client = try FairyAPIClient(
            baseURLString: "https://fairy.example.com",
            transport: DelayedImageTransport(payload: imgData),
            authActor: AuthTokenActor(store: store)
        )

        let cache = AttachmentImageCache()
        let thumbTask = Task { @MainActor in
            await cache.loadThumbnail(attachmentID: "att-secret", apiClient: client)
        }
        let fullTask = Task { @MainActor in
            await cache.loadFullImage(attachmentID: "att-secret", apiClient: client)
        }

        // Simulate logout calling `clearAll()` while both image fetches are in flight
        try? await Task.sleep(nanoseconds: 25_000_000)
        cache.clearAll()

        let thumbResult = await thumbTask.value
        let fullResult = await fullTask.value
        XCTAssertNil(thumbResult, "Cancelled / stale generation thumbnail download must return nil")
        XCTAssertNil(fullResult, "Cancelled / stale generation full download must return nil")
        XCTAssertNil(cache.cachedThumbnail(attachmentID: "att-secret"), "Stale download must NOT write back into thumbnailCache")
        XCTAssertNil(cache.cachedFullImage(attachmentID: "att-secret"), "Stale download must NOT write back into fullImageCache")
    }
}
