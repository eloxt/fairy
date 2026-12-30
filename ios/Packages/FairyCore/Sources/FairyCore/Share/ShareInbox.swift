import Foundation

public enum ShareInboxError: Error, Sendable, Equatable {
    case invalidBatchID(String)
    case emptyBatch
    case sourceFileNotFound(String)
    case manifestCorrupted(String)
}

public enum SharePayloadItemKind: String, Sendable, Codable, Equatable, Hashable {
    case text
    case url
    case file
}

public struct SharePayloadItem: Sendable, Codable, Equatable {
    public let kind: SharePayloadItemKind
    public let text: String?
    public let urlString: String?
    public let relativeFilePath: String?
    public let filename: String?
    public let mimeType: String?
    public let byteSize: Int64?

    public init(
        kind: SharePayloadItemKind,
        text: String? = nil,
        urlString: String? = nil,
        relativeFilePath: String? = nil,
        filename: String? = nil,
        mimeType: String? = nil,
        byteSize: Int64? = nil
    ) {
        self.kind = kind
        self.text = text
        self.urlString = urlString
        self.relativeFilePath = relativeFilePath
        self.filename = filename
        self.mimeType = mimeType
        self.byteSize = byteSize
    }
}

public struct ShareBatchManifest: Sendable, Codable, Equatable {
    public let batchID: String
    public let createdAt: Date
    public let items: [SharePayloadItem]

    public init(batchID: String, createdAt: Date, items: [SharePayloadItem]) {
        self.batchID = batchID
        self.createdAt = createdAt
        self.items = items
    }
}

public struct ShareFileInput: Sendable, Equatable {
    public let sourceURL: URL
    public let filename: String
    public let mimeType: String

    public init(sourceURL: URL, filename: String, mimeType: String) {
        self.sourceURL = sourceURL
        self.filename = filename
        self.mimeType = mimeType
    }
}

public struct ResolvedShareBatch: Sendable, Equatable, Identifiable {
    public let manifest: ShareBatchManifest
    public let batchDirectoryURL: URL
    public let fileURLsByRelativePath: [String: URL]

    public var id: String { manifest.batchID }

    public init(manifest: ShareBatchManifest, batchDirectoryURL: URL, fileURLsByRelativePath: [String: URL]) {
        self.manifest = manifest
        self.batchDirectoryURL = batchDirectoryURL
        self.fileURLsByRelativePath = fileURLsByRelativePath
    }
}

/// App Group Share Extension inbox manager (`group.com.fairy.app/ShareInbox`).
///
/// Guarantees:
/// 1. Strict `UUID` batch ID validation rejecting `../`, `/`, `\`, whitespace, or arbitrary strings.
/// 2. Safari URL + identical text deduplication.
/// 3. Streaming file copy (`FileManager.copyItem`) + `manifest.json` written `.atomic` LAST so
///    incomplete/crashed extension batches are invisible to the main app.
/// 4. Safe delete-on-consume and 24-hour orphan batch garbage collection.
public struct ShareInbox: Sendable {
    public static let defaultAppGroupID = "group.com.fairy.app"
    public static let manifestFilename = "manifest.json"
    public static let defaultGCMaxAge: TimeInterval = 24 * 60 * 60

    public let rootDirectory: URL
    private let nowProvider: @Sendable () -> Date

    public init(
        rootDirectory: URL,
        nowProvider: @escaping @Sendable () -> Date = { Date() }
    ) {
        self.rootDirectory = rootDirectory
        self.nowProvider = nowProvider
    }

    /// Resolves the production App Group ShareInbox root directory if available.
    public static func appGroupRootDirectory(groupID: String = defaultAppGroupID) -> URL? {
        FileManager.default
            .containerURL(forSecurityApplicationGroupIdentifier: groupID)?
            .appendingPathComponent("ShareInbox", isDirectory: true)
    }

    /// Strictly validates `batchID` as a canonical UUID string with zero path traversal characters.
    public static func validateBatchID(_ raw: String) throws -> String {
        guard !raw.isEmpty,
              !raw.contains("/"),
              !raw.contains("\\"),
              !raw.contains(".."),
              raw.trimmingCharacters(in: .whitespacesAndNewlines) == raw,
              let uuid = UUID(uuidString: raw) else {
            throw ShareInboxError.invalidBatchID(raw)
        }
        return uuid.uuidString.lowercased()
    }

    /// Deduplicates Safari share payloads where both a URL and an identical plain-text copy are provided.
    public static func deduplicateItems(_ items: [SharePayloadItem]) -> [SharePayloadItem] {
        var canonicalURLs = Set<String>()
        var rawURLs = Set<String>()

        for item in items where item.kind == .url {
            if let raw = item.urlString?.trimmingCharacters(in: .whitespacesAndNewlines), !raw.isEmpty {
                rawURLs.insert(raw)
                canonicalURLs.insert(canonicalizeURLString(raw))
            }
        }

        var seenTexts = Set<String>()
        var seenURLs = Set<String>()
        var result: [SharePayloadItem] = []

        for item in items {
            switch item.kind {
            case .url:
                let raw = item.urlString?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
                guard !raw.isEmpty else { continue }
                let canon = canonicalizeURLString(raw)
                if seenURLs.insert(canon).inserted {
                    result.append(SharePayloadItem(kind: .url, urlString: raw))
                }
            case .text:
                let text = item.text?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
                guard !text.isEmpty else { continue }
                if rawURLs.contains(text) || canonicalURLs.contains(canonicalizeURLString(text)) {
                    continue
                }
                if seenTexts.insert(text).inserted {
                    result.append(SharePayloadItem(kind: .text, text: text))
                }
            case .file:
                result.append(item)
            }
        }
        return result
    }

    /// Stages shared texts, URLs, and files into `rootDirectory/<batchID>/` using streaming copy,
    /// and writes `manifest.json` `.atomic` LAST so partial batches are invisible until complete.
    @discardableResult
    public func stageBatch(
        batchID rawBatchID: String = UUID().uuidString.lowercased(),
        texts: [String] = [],
        urls: [String] = [],
        files: [ShareFileInput] = []
    ) throws -> ShareBatchManifest {
        let batchID = try Self.validateBatchID(rawBatchID)

        var rawItems: [SharePayloadItem] = []
        for url in urls {
            rawItems.append(SharePayloadItem(kind: .url, urlString: url))
        }
        for text in texts {
            rawItems.append(SharePayloadItem(kind: .text, text: text))
        }

        let dedupedNonFile = Self.deduplicateItems(rawItems)
        if dedupedNonFile.isEmpty && files.isEmpty {
            throw ShareInboxError.emptyBatch
        }

        let batchDir = try batchDirectoryURL(for: batchID)
        try FileManager.default.createDirectory(at: batchDir, withIntermediateDirectories: true)
        FairyFileProtection.applyProtection(to: batchDir)

        var finalItems = dedupedNonFile
        do {
            for (index, file) in files.enumerated() {
                guard FileManager.default.fileExists(atPath: file.sourceURL.path) else {
                    throw ShareInboxError.sourceFileNotFound(file.sourceURL.path)
                }
                let sanitizedBase = Self.sanitizeFilename(file.filename)
                let relativePath = "\(index)-\(UUID().uuidString.prefix(8))-\(sanitizedBase)"
                let destURL = batchDir.appendingPathComponent(relativePath, isDirectory: false)
                try FileManager.default.copyItem(at: file.sourceURL, to: destURL)
                FairyFileProtection.applyProtection(to: destURL)
                let attrs = try? FileManager.default.attributesOfItem(atPath: destURL.path)
                let byteSize = (attrs?[.size] as? NSNumber)?.int64Value
                finalItems.append(
                    SharePayloadItem(
                        kind: .file,
                        relativeFilePath: relativePath,
                        filename: sanitizedBase,
                        mimeType: file.mimeType,
                        byteSize: byteSize
                    )
                )
            }

            let manifest = ShareBatchManifest(batchID: batchID, createdAt: nowProvider(), items: finalItems)
            let data = try FairyJSON.encoder.encode(manifest)
            let manifestURL = batchDir.appendingPathComponent(Self.manifestFilename, isDirectory: false)
            // Write manifest LAST and atomically so readers never see incomplete directories.
            try data.write(to: manifestURL, options: FairyFileProtection.atomicWriteOptions)
            return manifest
        } catch {
            try? FileManager.default.removeItem(at: batchDir)
            throw error
        }
    }

    /// Lists all ready batches (ignoring directories without a valid `manifest.json`).
    public func listReadyBatches() -> [ShareBatchManifest] {
        guard let entries = try? FileManager.default.contentsOfDirectory(
            at: rootDirectory,
            includingPropertiesForKeys: [.isDirectoryKey],
            options: [.skipsHiddenFiles]
        ) else {
            return []
        }

        var manifests: [ShareBatchManifest] = []
        for entry in entries {
            let name = entry.lastPathComponent
            guard (try? Self.validateBatchID(name)) != nil else { continue }
            let manifestURL = entry.appendingPathComponent(Self.manifestFilename, isDirectory: false)
            guard let data = try? Data(contentsOf: manifestURL),
                  let manifest = try? FairyJSON.decoder.decode(ShareBatchManifest.self, from: data) else {
                continue
            }
            manifests.append(manifest)
        }
        return manifests.sorted { $0.createdAt < $1.createdAt }
    }

    /// Reads and validates a specific batch by ID, rejecting path traversal or missing manifest.
    public func readBatch(batchID rawBatchID: String) throws -> ResolvedShareBatch? {
        let batchID = try Self.validateBatchID(rawBatchID)
        let batchDir = try batchDirectoryURL(for: batchID)
        let manifestURL = batchDir.appendingPathComponent(Self.manifestFilename, isDirectory: false)
        guard FileManager.default.fileExists(atPath: manifestURL.path) else {
            return nil
        }
        let data = try Data(contentsOf: manifestURL)
        guard let manifest = try? FairyJSON.decoder.decode(ShareBatchManifest.self, from: data) else {
            throw ShareInboxError.manifestCorrupted(batchID)
        }

        var fileMap: [String: URL] = [:]
        let canonicalBatchPath = batchDir.standardizedFileURL.path
        for item in manifest.items where item.kind == .file {
            guard let rel = item.relativeFilePath,
                  !rel.isEmpty,
                  !rel.contains("/"),
                  !rel.contains("\\"),
                  !rel.contains("..") else {
                throw ShareInboxError.manifestCorrupted("Unsafe relative file path in batch \(batchID)")
            }
            let fileURL = batchDir.appendingPathComponent(rel, isDirectory: false).standardizedFileURL
            guard fileURL.path.hasPrefix(canonicalBatchPath + "/") else {
                throw ShareInboxError.manifestCorrupted("Escaped batch path in \(batchID)")
            }
            fileMap[rel] = fileURL
        }
        return ResolvedShareBatch(
            manifest: manifest,
            batchDirectoryURL: batchDir,
            fileURLsByRelativePath: fileMap
        )
    }

    /// Deletes a consumed batch directory atomically.
    public func deleteBatch(batchID rawBatchID: String) throws {
        let batchID = try Self.validateBatchID(rawBatchID)
        let batchDir = try batchDirectoryURL(for: batchID)
        if FileManager.default.fileExists(atPath: batchDir.path) {
            try FileManager.default.removeItem(at: batchDir)
        }
    }

    /// Removes every staged batch directory under `rootDirectory` (used on logout / account teardown).
    /// Safely no-ops if `rootDirectory` does not exist yet.
    public func deleteAllBatches() throws {
        guard FileManager.default.fileExists(atPath: rootDirectory.path) else {
            return
        }
        let entries = try FileManager.default.contentsOfDirectory(
            at: rootDirectory,
            includingPropertiesForKeys: nil
        )
        for entry in entries {
            try FileManager.default.removeItem(at: entry)
        }
    }

    /// Removes orphan or expired batch directories older than `maxAge` (default 24 hours),
    /// skipping any batch IDs currently presented in `excludingBatchIDs`.
    /// Returns the number of directories removed.
    @discardableResult
    public func garbageCollect(
        maxAge: TimeInterval = ShareInbox.defaultGCMaxAge,
        excludingBatchIDs: Set<String> = []
    ) -> Int {
        guard let entries = try? FileManager.default.contentsOfDirectory(
            at: rootDirectory,
            includingPropertiesForKeys: [.creationDateKey, .contentModificationDateKey],
            options: [.skipsHiddenFiles]
        ) else {
            return 0
        }

        let excludedLowercased = Set(excludingBatchIDs.map { $0.lowercased() })
        let cutoff = nowProvider().addingTimeInterval(-maxAge)
        var removed = 0

        for entry in entries {
            if excludedLowercased.contains(entry.lastPathComponent.lowercased()) {
                continue
            }
            let manifestURL = entry.appendingPathComponent(Self.manifestFilename, isDirectory: false)
            let timestamp: Date
            if let data = try? Data(contentsOf: manifestURL),
               let manifest = try? FairyJSON.decoder.decode(ShareBatchManifest.self, from: data) {
                timestamp = manifest.createdAt
            } else {
                let values = try? entry.resourceValues(forKeys: [.contentModificationDateKey, .creationDateKey])
                timestamp = values?.contentModificationDate ?? values?.creationDate ?? .distantPast
            }

            if timestamp < cutoff {
                if (try? FileManager.default.removeItem(at: entry)) != nil {
                    removed += 1
                }
            }
        }
        return removed
    }

    // MARK: - Helpers

    private func batchDirectoryURL(for validatedBatchID: String) throws -> URL {
        let candidate = rootDirectory.appendingPathComponent(validatedBatchID, isDirectory: true).standardizedFileURL
        let rootStd = rootDirectory.standardizedFileURL.path
        let prefix = rootStd.hasSuffix("/") ? rootStd : rootStd + "/"
        guard candidate.path.hasPrefix(prefix) else {
            throw ShareInboxError.invalidBatchID(validatedBatchID)
        }
        return candidate
    }

    private static func canonicalizeURLString(_ raw: String) -> String {
        var trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        while trimmed.hasSuffix("/") && trimmed.count > 8 {
            trimmed.removeLast()
        }
        return trimmed.lowercased()
    }

    private static func sanitizeFilename(_ raw: String) -> String {
        let last = (raw as NSString).lastPathComponent
        let replaced = last
            .replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "\\", with: "_")
            .replacingOccurrences(of: "..", with: "_")
            .trimmingCharacters(in: .whitespacesAndNewlines)
        return replaced.isEmpty ? "file.bin" : replaced
    }
}

/// Ordered extraction branch for `NSItemProvider` in `FairyShare` (P1-3).
/// Ensures explicit `com.adobe.pdf` and Office OOXML types take priority over generic `public.file-url`.
public enum ShareAttachmentBranch: Sendable, Equatable {
    case image
    case pdf
    case officeDocument(typeIdentifier: String, defaultFilename: String, defaultMIME: String)
    case fileURL
    case url
    case plainText
    case data
}

public enum ShareAttachmentTypeSelector {
    public static let imageTypeIdentifier = "public.image"
    public static let pdfTypeIdentifier = "com.adobe.pdf"
    public static let docxTypeIdentifier = "org.openxmlformats.wordprocessingml.document"
    public static let xlsxTypeIdentifier = "org.openxmlformats.spreadsheetml.sheet"
    public static let pptxTypeIdentifier = "org.openxmlformats.presentationml.presentation"
    public static let fileURLTypeIdentifier = "public.file-url"
    public static let urlTypeIdentifier = "public.url"
    public static let plainTextTypeIdentifier = "public.plain-text"
    public static let dataTypeIdentifier = "public.data"

    /// Evaluates candidate UTType identifiers in deterministic priority order:
    /// image -> PDF -> OOXML documents -> fileURL -> web URL -> plainText -> data.
    public static func orderedBranches(conformsTo predicate: (String) -> Bool) -> [ShareAttachmentBranch] {
        var branches: [ShareAttachmentBranch] = []
        if predicate(imageTypeIdentifier) {
            branches.append(.image)
        }
        if predicate(pdfTypeIdentifier) {
            branches.append(.pdf)
        }
        if predicate(docxTypeIdentifier) {
            branches.append(.officeDocument(
                typeIdentifier: docxTypeIdentifier,
                defaultFilename: "document.docx",
                defaultMIME: "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
            ))
        }
        if predicate(xlsxTypeIdentifier) {
            branches.append(.officeDocument(
                typeIdentifier: xlsxTypeIdentifier,
                defaultFilename: "spreadsheet.xlsx",
                defaultMIME: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
            ))
        }
        if predicate(pptxTypeIdentifier) {
            branches.append(.officeDocument(
                typeIdentifier: pptxTypeIdentifier,
                defaultFilename: "presentation.pptx",
                defaultMIME: "application/vnd.openxmlformats-officedocument.presentationml.presentation"
            ))
        }
        if predicate(fileURLTypeIdentifier) {
            branches.append(.fileURL)
        }
        if predicate(urlTypeIdentifier) {
            branches.append(.url)
        }
        if predicate(plainTextTypeIdentifier) {
            branches.append(.plainText)
        }
        if predicate(dataTypeIdentifier) {
            branches.append(.data)
        }
        return branches
    }
}
