import AVFoundation
import FairyCore
import Foundation
import PhotosUI
import SwiftUI
import UIKit
import UniformTypeIdentifiers

/// Strictly `nonisolated` camera TCC permission helper (INV-8 / PM-280).
public enum CameraPermissionBridge {
    public nonisolated static func authorizationStatus() -> AVAuthorizationStatus {
        AVCaptureDevice.authorizationStatus(for: .video)
    }

    public nonisolated static func requestAccess(_ completion: @escaping @Sendable (Bool) -> Void) {
        AVCaptureDevice.requestAccess(for: .video) { granted in
            completion(granted)
        }
    }

    public nonisolated static func requestAccessAsync() async -> Bool {
        await withCheckedContinuation { continuation in
            requestAccess { granted in
                continuation.resume(returning: granted)
            }
        }
    }
}

/// File-backed staging directory under `temporaryDirectory/FairyUploadStaging` ensuring
/// selected photos and documents are streamed via disk rather than decoded into RAM (INV-10 / PM-460).
public enum AttachmentStagingStore {
    public static var stagingDirectory: URL {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("FairyUploadStaging", isDirectory: true)
        try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        return dir
    }

    public nonisolated static func stageCopy(from sourceURL: URL, preferredFilename: String? = nil) throws -> URL {
        let rawName = preferredFilename ?? sourceURL.lastPathComponent
        let sanitized = sanitizeFilename(rawName)
        let dest = stagingDirectory.appendingPathComponent("\(UUID().uuidString)-\(sanitized)", isDirectory: false)
        try FileManager.default.copyItem(at: sourceURL, to: dest)
        return dest
    }

    public nonisolated static func stageData(_ data: Data, filename: String) throws -> URL {
        let sanitized = sanitizeFilename(filename)
        let dest = stagingDirectory.appendingPathComponent("\(UUID().uuidString)-\(sanitized)", isDirectory: false)
        try data.write(to: dest, options: .atomic)
        return dest
    }

    public nonisolated static func removeStagedFile(at url: URL) {
        let stagingPath = stagingDirectory.standardizedFileURL.path
        let candidatePath = url.standardizedFileURL.path
        guard candidatePath.hasPrefix(stagingPath + "/") else { return }
        try? FileManager.default.removeItem(at: url)
    }

    public nonisolated static func purgeAllStagedFiles() {
        let dir = stagingDirectory
        guard let entries = try? FileManager.default.contentsOfDirectory(
            at: dir,
            includingPropertiesForKeys: nil
        ) else {
            return
        }
        for entry in entries {
            try? FileManager.default.removeItem(at: entry)
        }
    }

    public nonisolated static func sanitizeFilename(_ raw: String) -> String {
        let last = (raw as NSString).lastPathComponent
        let cleaned = last
            .replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "\\", with: "_")
            .replacingOccurrences(of: "..", with: "_")
            .trimmingCharacters(in: .whitespacesAndNewlines)
        return cleaned.isEmpty ? "attachment.bin" : cleaned
    }
}

/// Zero-copy `Transferable` for `PhotosPickerItem` that streams picked media straight to a staged
/// temporary file on disk without loading full-resolution `Data` or `UIImage` into memory,
/// automatically transcoding HEIC/HEIF/non-whitelisted images to JPEG off-main via `ImageIO`.
public struct StagedPhotoTransferable: Transferable, Sendable {
    public let stagedURL: URL
    public let filename: String
    public let mimeType: String

    public static var transferRepresentation: some TransferRepresentation {
        FileRepresentation(importedContentType: .image) { received in
            let ext = received.file.pathExtension.isEmpty ? "jpg" : received.file.pathExtension.lowercased()
            let filename = received.file.lastPathComponent.isEmpty
                ? "photo.\(ext)"
                : received.file.lastPathComponent
            let dest = try AttachmentStagingStore.stageCopy(from: received.file, preferredFilename: filename)
            let mime = UTType(filenameExtension: ext)?.preferredMIMEType ?? "image/jpeg"
            let normalized = ImageUploadNormalizer.normalizeIfNeeded(
                fileURL: dest,
                filename: filename,
                mimeType: mime,
                outputDirectory: AttachmentStagingStore.stagingDirectory,
                maxImageBytes: AttachmentPolicy.maxImageBytes,
                deleteSourceOnTranscode: true
            )
            return StagedPhotoTransferable(
                stagedURL: normalized.fileURL,
                filename: normalized.filename,
                mimeType: normalized.mimeType
            )
        }
    }
}

/// Tracks one staged attachment in the composer strip.
public struct PendingAttachmentItem: Identifiable, Equatable {
    public enum UploadState: Equatable {
        case uploading(Double)
        case uploaded(AttachmentDTO)
        case failed(String)
    }

    public let id: UUID
    public var stagedURL: URL
    public var filename: String
    public var mimeType: String
    public var byteSize: Int64
    public let isImage: Bool
    public var thumbnail: UIImage?
    public var state: UploadState

    public init(
        id: UUID = UUID(),
        stagedURL: URL,
        filename: String,
        mimeType: String,
        byteSize: Int64,
        isImage: Bool,
        thumbnail: UIImage? = nil,
        state: UploadState = .uploading(0)
    ) {
        self.id = id
        self.stagedURL = stagedURL
        self.filename = filename
        self.mimeType = mimeType
        self.byteSize = byteSize
        self.isImage = isImage
        self.thumbnail = thumbnail
        self.state = state
    }

    public static func == (lhs: PendingAttachmentItem, rhs: PendingAttachmentItem) -> Bool {
        lhs.id == rhs.id
            && lhs.stagedURL == rhs.stagedURL
            && lhs.filename == rhs.filename
            && lhs.mimeType == rhs.mimeType
            && lhs.byteSize == rhs.byteSize
            && lhs.isImage == rhs.isImage
            && lhs.state == rhs.state
            && (lhs.thumbnail != nil) == (rhs.thumbnail != nil)
    }

    public var uploadedDTO: AttachmentDTO? {
        if case .uploaded(let dto) = state { return dto }
        return nil
    }

    public var isUploading: Bool {
        if case .uploading = state { return true }
        return false
    }
}

/// Streaming multipart uploader using `URLSession.uploadTask(with:fromFile:)` + `URLSessionTaskDelegate`
/// progress callbacks, reusing `FairyAPIClient.buildMultipartFile`, safe path-segment escaping,
/// standard platform/timezone headers, and `AuthTokenActor` 401 single-retry refresh.
public enum StreamingMultipartUploader {
    public static func upload(
        apiClient: FairyAPIClient,
        botID: String,
        fileURL: URL,
        filename: String,
        mimeType: String,
        sessionConfiguration: URLSessionConfiguration? = nil,
        onProgress: @escaping @Sendable (Double) -> Void
    ) async throws -> AttachmentDTO {
        let escapedBotID = try FairyAPIClient.escapePathSegment(botID)
        let boundary = "FairyBoundary-\(UUID().uuidString.replacingOccurrences(of: "-", with: ""))"
        let multipartURL = try FairyAPIClient.buildMultipartFile(
            sourceFileURL: fileURL,
            fieldName: "file",
            filename: filename,
            mimeType: mimeType,
            boundary: boundary
        )
        defer { try? FileManager.default.removeItem(at: multipartURL) }

        guard var components = URLComponents(url: apiClient.baseURL, resolvingAgainstBaseURL: false) else {
            throw FairyAPIError.invalidServerURL(apiClient.baseURL.absoluteString)
        }
        let basePercentPath = components.percentEncodedPath.hasSuffix("/")
            ? String(components.percentEncodedPath.dropLast())
            : components.percentEncodedPath
        components.percentEncodedPath = basePercentPath + "/v1/bots/\(escapedBotID)/attachments"
        guard let endpointURL = components.url else {
            throw FairyAPIError.invalidServerURL(apiClient.baseURL.absoluteString)
        }

        let token = try await apiClient.authActor.validAccessToken()
        let first = try await performUploadOnce(
            endpointURL: endpointURL,
            multipartURL: multipartURL,
            boundary: boundary,
            accessToken: token,
            timezoneIdentifier: apiClient.timezoneIdentifier,
            sessionConfiguration: sessionConfiguration,
            onProgress: onProgress
        )

        let finalResult: (Data, HTTPURLResponse)
        if first.1.statusCode == 401 {
            let refreshed = try await apiClient.authActor.refreshAfterUnauthorized(failedAccessToken: token)
            finalResult = try await performUploadOnce(
                endpointURL: endpointURL,
                multipartURL: multipartURL,
                boundary: boundary,
                accessToken: refreshed,
                timezoneIdentifier: apiClient.timezoneIdentifier,
                sessionConfiguration: sessionConfiguration,
                onProgress: onProgress
            )
        } else {
            finalResult = first
        }

        let (data, httpResp) = finalResult
        if httpResp.statusCode == 401 {
            throw FairyAPIError.unauthorized
        }
        guard (200..<300).contains(httpResp.statusCode) else {
            let apiErr = try? FairyJSON.decoder.decode(APIResponse<JSONValue>.self, from: data).error
            throw FairyAPIError.httpError(statusCode: httpResp.statusCode, apiError: apiErr)
        }
        let envelope = try FairyJSON.decoder.decode(APIResponse<AttachmentDTO>.self, from: data)
        guard let dto = envelope.data else {
            throw FairyAPIError.httpError(statusCode: httpResp.statusCode, apiError: envelope.error)
        }
        onProgress(1.0)
        return dto
    }

    private static func performUploadOnce(
        endpointURL: URL,
        multipartURL: URL,
        boundary: String,
        accessToken: String?,
        timezoneIdentifier: String,
        sessionConfiguration: URLSessionConfiguration?,
        onProgress: @escaping @Sendable (Double) -> Void
    ) async throws -> (Data, HTTPURLResponse) {
        var request = URLRequest(
            url: endpointURL,
            cachePolicy: .reloadIgnoringLocalCacheData,
            timeoutInterval: 120
        )
        request.httpMethod = "POST"
        request.setValue("application/json", forHTTPHeaderField: "Accept")
        request.setValue("multipart/form-data; boundary=\(boundary)", forHTTPHeaderField: "Content-Type")
        request.setValue(FairyAPIClient.clientPlatformValue, forHTTPHeaderField: FairyAPIClient.clientPlatformHeader)
        request.setValue(timezoneIdentifier, forHTTPHeaderField: FairyAPIClient.timezoneHeader)
        if let accessToken, !accessToken.isEmpty {
            request.setValue("Bearer \(accessToken)", forHTTPHeaderField: "Authorization")
        }

        let config: URLSessionConfiguration
        if let custom = sessionConfiguration {
            config = custom
        } else {
            let defaultConfig = URLSessionConfiguration.default
            defaultConfig.urlCache = nil
            defaultConfig.requestCachePolicy = .reloadIgnoringLocalCacheData
            config = defaultConfig
        }

        let delegate = UploadProgressDelegate(onProgress: onProgress)
        let session = URLSession(configuration: config, delegate: delegate, delegateQueue: nil)
        defer { session.finishTasksAndInvalidate() }

        let (data, response) = try await session.upload(for: request, fromFile: multipartURL)
        guard let httpResp = response as? HTTPURLResponse else {
            throw FairyAPIError.transportError("Invalid HTTP response")
        }
        return (data, httpResp)
    }

    private final class UploadProgressDelegate: NSObject, URLSessionTaskDelegate, @unchecked Sendable {
        private let onProgress: @Sendable (Double) -> Void

        init(onProgress: @escaping @Sendable (Double) -> Void) {
            self.onProgress = onProgress
        }

        func urlSession(
            _ session: URLSession,
            task: URLSessionTask,
            didSendBodyData bytesSent: Int64,
            totalBytesSent: Int64,
            totalBytesExpectedToSend: Int64
        ) {
            guard totalBytesExpectedToSend > 0 else { return }
            let fraction = min(0.99, max(0.0, Double(totalBytesSent) / Double(totalBytesExpectedToSend)))
            onProgress(fraction)
        }
    }
}

/// `@MainActor` attachment staging & streaming upload coordinator for one chat conversation (AC-15).
@MainActor
public final class AttachmentUploader: ObservableObject {
    public typealias UploadRunner = @Sendable (
        _ botID: String,
        _ fileURL: URL,
        _ filename: String,
        _ mimeType: String,
        _ onProgress: @escaping @Sendable (Double) -> Void
    ) async throws -> AttachmentDTO

    public typealias DeleteRunner = @Sendable (_ attachmentID: String) async -> Void

    @Published public private(set) var items: [PendingAttachmentItem] = []
    @Published public var validationError: String?
    @Published public var cameraPermissionDenied: Bool = false

    private let botID: String
    private weak var session: AppSessionController?
    private let uploadRunner: UploadRunner?
    private let deleteRunner: DeleteRunner?
    private var uploadTasks: [UUID: Task<Void, Never>] = [:]
    private let stagedURLsLock = NSLock()
    private nonisolated(unsafe) var trackedStagedURLs: [UUID: URL] = [:]

    public init(
        botID: String,
        session: AppSessionController? = nil,
        uploadRunner: UploadRunner? = nil,
        deleteRunner: DeleteRunner? = nil
    ) {
        self.botID = botID
        self.session = session
        self.uploadRunner = uploadRunner
        self.deleteRunner = deleteRunner
    }

    deinit {
        for task in uploadTasks.values {
            task.cancel()
        }
        let urlsToRemove = stagedURLsLock.withLock {
            let urls = Array(trackedStagedURLs.values)
            trackedStagedURLs.removeAll()
            return urls
        }
        for url in urlsToRemove {
            AttachmentStagingStore.removeStagedFile(at: url)
        }
    }

    public var hasUploadingItems: Bool {
        items.contains(where: \.isUploading)
    }

    public var hasFailedItems: Bool {
        items.contains {
            if case .failed = $0.state { return true }
            return false
        }
    }

    public var uploadedAttachments: [AttachmentDTO] {
        items.compactMap(\.uploadedDTO)
    }

    public var remainingSlots: Int {
        max(0, AttachmentPolicy.maxAttachmentsPerMessage - items.count)
    }

    public var canSendAttachments: Bool {
        !hasUploadingItems && !hasFailedItems
    }

    // MARK: - Staging Entry Points

    public func stagePhotoPickerItems(_ pickerItems: [PhotosPickerItem]) async {
        for pickerItem in pickerItems {
            guard items.count < AttachmentPolicy.maxAttachmentsPerMessage else {
                validationError = FairyL10n.string(
                    "chat.composer.max_attachments",
                    locale: FairyLanguageStore.shared.resolvedBundleCode,
                    args: ["count": "\(AttachmentPolicy.maxAttachmentsPerMessage)"]
                )
                break
            }
            do {
                if let staged = try await pickerItem.loadTransferable(type: StagedPhotoTransferable.self) {
                    stageAndUpload(
                        sourceURL: staged.stagedURL,
                        filename: staged.filename,
                        mimeType: staged.mimeType,
                        copyIntoStaging: false
                    )
                }
            } catch {
                let locale = FairyLanguageStore.shared.resolvedBundleCode
                validationError = FairyL10n.string(
                    "chat.attachment.image_read_failed",
                    locale: locale,
                    args: ["error": FairyErrorLocalizer.localize(error, locale: locale)]
                )
            }
        }
    }

    public func stageCameraFile(url: URL, filename: String = "camera.jpg", mimeType: String = "image/jpeg") {
        stageAndUpload(sourceURL: url, filename: filename, mimeType: mimeType, copyIntoStaging: false)
    }

    public func stageDocumentURLs(_ urls: [URL]) {
        for url in urls {
            guard items.count < AttachmentPolicy.maxAttachmentsPerMessage else {
                validationError = FairyL10n.string(
                    "chat.composer.max_attachments",
                    locale: FairyLanguageStore.shared.resolvedBundleCode,
                    args: ["count": "\(AttachmentPolicy.maxAttachmentsPerMessage)"]
                )
                break
            }
            let accessed = url.startAccessingSecurityScopedResource()
            defer {
                if accessed { url.stopAccessingSecurityScopedResource() }
            }
            let ext = url.pathExtension.lowercased()
            let mime = Self.resolveDocumentMIMEType(forExtension: ext)
            stageAndUpload(
                sourceURL: url,
                filename: url.lastPathComponent,
                mimeType: mime,
                copyIntoStaging: true
            )
        }
    }

    public nonisolated static func resolveDocumentMIMEType(forExtension ext: String) -> String {
        switch ext.lowercased() {
        case "skill", "zip":
            return "application/zip"
        case "md", "markdown":
            return "text/markdown"
        default:
            return UTType(filenameExtension: ext)?.preferredMIMEType ?? "application/octet-stream"
        }
    }

    public func stagePendingShareFiles(_ files: [PendingShareFile]) {
        for file in files {
            guard items.count < AttachmentPolicy.maxAttachmentsPerMessage else {
                validationError = FairyL10n.string(
                    "chat.composer.max_attachments",
                    locale: FairyLanguageStore.shared.resolvedBundleCode,
                    args: ["count": "\(AttachmentPolicy.maxAttachmentsPerMessage)"]
                )
                break
            }
            stageAndUpload(
                sourceURL: file.stagedURL,
                filename: file.filename,
                mimeType: file.mimeType,
                copyIntoStaging: false
            )
        }
    }

    @discardableResult
    public func stageAndUpload(
        sourceURL: URL,
        filename: String,
        mimeType: String,
        copyIntoStaging: Bool = true
    ) -> UUID? {
        guard items.count < AttachmentPolicy.maxAttachmentsPerMessage else {
            validationError = FairyL10n.string(
                "chat.composer.max_attachments",
                locale: FairyLanguageStore.shared.resolvedBundleCode,
                args: ["count": "\(AttachmentPolicy.maxAttachmentsPerMessage)"]
            )
            return nil
        }

        let stagedURL: URL
        if copyIntoStaging {
            do {
                stagedURL = try AttachmentStagingStore.stageCopy(from: sourceURL, preferredFilename: filename)
            } catch {
                let locale = FairyLanguageStore.shared.resolvedBundleCode
                validationError = FairyL10n.string(
                    "chat.attachment.prepare_failed",
                    locale: locale,
                    args: ["error": FairyErrorLocalizer.localize(error, locale: locale)]
                )
                return nil
            }
        } else {
            stagedURL = sourceURL
        }

        let attrs = try? FileManager.default.attributesOfItem(atPath: stagedURL.path)
        let byteSize = (attrs?[.size] as? NSNumber)?.int64Value ?? 0
        let needsTranscode = ImageUploadNormalizer.needsTranscode(
            fileURL: stagedURL,
            filename: filename,
            mimeType: mimeType
        )
        let isImage = Self.isImageMIME(mimeType) || needsTranscode

        if !needsTranscode, let policyErr = Self.validateAttachment(mimeType: mimeType, byteSize: byteSize) {
            AttachmentStagingStore.removeStagedFile(at: stagedURL)
            validationError = policyErr
            return nil
        }

        let itemID = UUID()
        trackStagedURL(stagedURL, for: itemID)
        let item = PendingAttachmentItem(
            id: itemID,
            stagedURL: stagedURL,
            filename: filename,
            mimeType: mimeType,
            byteSize: byteSize,
            isImage: isImage,
            thumbnail: nil,
            state: .uploading(0.02)
        )
        items.append(item)
        validationError = nil

        if isImage && !needsTranscode {
            generateThumbnailAsync(for: itemID, fileURL: stagedURL)
        }

        startUploadTask(for: itemID, needsNormalization: needsTranscode)
        return itemID
    }

    public func retry(itemID: UUID) {
        guard let idx = items.firstIndex(where: { $0.id == itemID }) else { return }
        let item = items[idx]
        let needsTranscode = ImageUploadNormalizer.needsTranscode(
            fileURL: item.stagedURL,
            filename: item.filename,
            mimeType: item.mimeType
        )
        items[idx].state = .uploading(0.02)
        startUploadTask(for: itemID, needsNormalization: needsTranscode)
    }

    public func remove(itemID: UUID) {
        uploadTasks[itemID]?.cancel()
        uploadTasks.removeValue(forKey: itemID)
        untrackStagedURL(for: itemID)
        guard let idx = items.firstIndex(where: { $0.id == itemID }) else { return }
        let removed = items.remove(at: idx)
        AttachmentStagingStore.removeStagedFile(at: removed.stagedURL)

        if let uploaded = removed.uploadedDTO {
            let deleteFn = deleteRunner
            let client = session?.apiClient
            Task {
                if let deleteFn {
                    await deleteFn(uploaded.id)
                } else if let client {
                    _ = try? await client.deleteAttachment(id: uploaded.id)
                }
            }
        }
    }

    /// Consumes all uploaded attachments for `sendMessage` and cleans up local staging temp files.
    public func consumeUploadedAttachmentsForSend() -> [AttachmentDTO] {
        let dtos = uploadedAttachments
        for task in uploadTasks.values {
            task.cancel()
        }
        uploadTasks.removeAll()
        for item in items {
            AttachmentStagingStore.removeStagedFile(at: item.stagedURL)
        }
        clearAllTrackedStagedURLs()
        items.removeAll()
        return dtos
    }

    /// Cleans up all unsent staged temporary files when leaving the chat page or resetting state.
    public func cleanupPendingStagedFiles() {
        cleanupAllLocalStaging()
    }

    public func cleanupAllLocalStaging() {
        for task in uploadTasks.values {
            task.cancel()
        }
        uploadTasks.removeAll()
        for item in items {
            AttachmentStagingStore.removeStagedFile(at: item.stagedURL)
        }
        let extraURLs = stagedURLsLock.withLock {
            let urls = Array(trackedStagedURLs.values)
            trackedStagedURLs.removeAll()
            return urls
        }
        for url in extraURLs {
            AttachmentStagingStore.removeStagedFile(at: url)
        }
        items.removeAll()
    }

    // MARK: - Private Upload Execution

    private func trackStagedURL(_ url: URL, for itemID: UUID) {
        stagedURLsLock.withLock {
            trackedStagedURLs[itemID] = url
        }
    }

    private func untrackStagedURL(for itemID: UUID) {
        stagedURLsLock.withLock {
            _ = trackedStagedURLs.removeValue(forKey: itemID)
        }
    }

    private func clearAllTrackedStagedURLs() {
        stagedURLsLock.withLock {
            trackedStagedURLs.removeAll()
        }
    }

    private func generateThumbnailAsync(for itemID: UUID, fileURL: URL) {
        Task { [weak self] in
            let thumb = await AttachmentThumbnailGenerator.generateThumbnailAsync(
                from: fileURL,
                maxPixelSize: AttachmentThumbnailGenerator.defaultComposerMaxPixelSize
            )
            guard let self, let idx = self.items.firstIndex(where: { $0.id == itemID }) else { return }
            self.items[idx].thumbnail = thumb
        }
    }

    private func startUploadTask(for itemID: UUID, needsNormalization: Bool = false) {
        guard let item = items.first(where: { $0.id == itemID }) else { return }
        uploadTasks[itemID]?.cancel()

        let botID = self.botID
        let runner = self.uploadRunner
        let client = self.session?.apiClient
        let initialURL = item.stagedURL
        let initialFilename = item.filename
        let initialMIME = item.mimeType

        uploadTasks[itemID] = Task { @MainActor [weak self] in
            guard let self else { return }
            defer { self.uploadTasks.removeValue(forKey: itemID) }

            var uploadURL = initialURL
            var uploadFilename = initialFilename
            var uploadMIME = initialMIME

            if needsNormalization {
                let normalized = await ImageUploadNormalizer.normalizeIfNeededAsync(
                    fileURL: initialURL,
                    filename: initialFilename,
                    mimeType: initialMIME,
                    outputDirectory: AttachmentStagingStore.stagingDirectory,
                    maxImageBytes: AttachmentPolicy.maxImageBytes,
                    deleteSourceOnTranscode: true
                )
                guard !Task.isCancelled else {
                    if normalized.fileURL.standardizedFileURL != initialURL.standardizedFileURL {
                        AttachmentStagingStore.removeStagedFile(at: normalized.fileURL)
                    }
                    return
                }
                uploadURL = normalized.fileURL
                uploadFilename = normalized.filename
                uploadMIME = normalized.mimeType

                let updatedAttrs = try? FileManager.default.attributesOfItem(atPath: uploadURL.path)
                let updatedSize = (updatedAttrs?[.size] as? NSNumber)?.int64Value ?? 0

                if let idx = self.items.firstIndex(where: { $0.id == itemID }) {
                    self.items[idx].stagedURL = uploadURL
                    self.items[idx].filename = uploadFilename
                    self.items[idx].mimeType = uploadMIME
                    self.items[idx].byteSize = updatedSize
                    self.trackStagedURL(uploadURL, for: itemID)
                }

                if let policyErr = Self.validateAttachment(mimeType: uploadMIME, byteSize: updatedSize) {
                    if let idx = self.items.firstIndex(where: { $0.id == itemID }) {
                        self.items[idx].state = .failed(policyErr)
                    }
                    self.validationError = policyErr
                    return
                }

                if Self.isImageMIME(uploadMIME) {
                    self.generateThumbnailAsync(for: itemID, fileURL: uploadURL)
                }
            }

            let progressHandler: @Sendable (Double) -> Void = { [weak self] fraction in
                Task { @MainActor [weak self] in
                    guard let self,
                          let idx = self.items.firstIndex(where: { $0.id == itemID }),
                          self.items[idx].isUploading else { return }
                    self.items[idx].state = .uploading(fraction)
                }
            }

            do {
                let dto: AttachmentDTO
                if let runner {
                    dto = try await runner(botID, uploadURL, uploadFilename, uploadMIME, progressHandler)
                } else if let client {
                    dto = try await StreamingMultipartUploader.upload(
                        apiClient: client,
                        botID: botID,
                        fileURL: uploadURL,
                        filename: uploadFilename,
                        mimeType: uploadMIME,
                        onProgress: progressHandler
                    )
                } else {
                    throw FairyAPIError.transportError(
                        FairyL10n.string("session.error.not_connected", locale: FairyLanguageStore.shared.resolvedBundleCode)
                    )
                }

                guard !Task.isCancelled,
                      let idx = self.items.firstIndex(where: { $0.id == itemID }) else { return }
                self.items[idx].state = .uploaded(dto)
            } catch {
                guard !Task.isCancelled,
                      let idx = self.items.firstIndex(where: { $0.id == itemID }) else { return }
                self.items[idx].state = .failed(
                    FairyErrorLocalizer.localize(error, locale: FairyLanguageStore.shared.resolvedBundleCode)
                )
            }
        }
    }

    public nonisolated static func isImageMIME(_ mimeType: String) -> Bool {
        mimeType.lowercased().hasPrefix("image/")
    }

    private static func validateAttachment(mimeType: String, byteSize: Int64) -> String? {
        let locale = FairyLanguageStore.shared.resolvedBundleCode
        guard byteSize > 0 else {
            return FairyL10n.string("chat.attachment.empty_file", locale: locale)
        }
        let isImg = isImageMIME(mimeType)
        let maxBytes = isImg
            ? AttachmentPolicy.maxImageBytes
            : AttachmentPolicy.maxDocumentBytes
        if byteSize > maxBytes {
            let mb = maxBytes / (1024 * 1024)
            return FairyL10n.string(
                isImg ? "chat.attachment.image_too_large" : "chat.attachment.file_too_large",
                locale: locale,
                args: ["mb": "\(mb)"]
            )
        }
        return nil
    }
}
