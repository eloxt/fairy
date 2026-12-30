import AppKit
import CryptoKit
import FairyCore
import Foundation

/// Strict raster whitelist validator for connector icons.
/// Allows ONLY `image/png`, `image/jpeg`, and `image/webp` with matching file-header magic bytes,
/// rejecting SVG, PDF, HTML, XML, or spoofed payloads before decoding or caching.
public enum ConnectorIconValidator: Sendable {
    public static let maxIconBytes: Int = 5 * 1024 * 1024

    public enum AllowedFormat: String, Sendable, Equatable {
        case png = "image/png"
        case jpeg = "image/jpeg"
        case webp = "image/webp"
    }

    public static func normalizedMIME(_ rawContentType: String) -> String {
        rawContentType
            .split(separator: ";", maxSplits: 1, omittingEmptySubsequences: false)
            .first?
            .trimmingCharacters(in: .whitespacesAndNewlines)
            .lowercased() ?? ""
    }

    /// Inspects leading magic bytes for PNG (`89 50 4E 47`), JPEG (`FF D8 FF`), or WebP (`RIFF....WEBP`).
    public static func detectMagicFormat(in data: Data) -> AllowedFormat? {
        guard !data.isEmpty, data.count <= maxIconBytes else { return nil }
        let bytes = [UInt8](data.prefix(12))
        if bytes.count >= 4,
           bytes[0] == 0x89, bytes[1] == 0x50, bytes[2] == 0x4E, bytes[3] == 0x47 {
            return .png
        }
        if bytes.count >= 3,
           bytes[0] == 0xFF, bytes[1] == 0xD8, bytes[2] == 0xFF {
            return .jpeg
        }
        if bytes.count >= 12,
           bytes[0] == 0x52, bytes[1] == 0x49, bytes[2] == 0x46, bytes[3] == 0x46,
           bytes[8] == 0x57, bytes[9] == 0x45, bytes[10] == 0x42, bytes[11] == 0x50 {
            return .webp
        }
        return nil
    }

    /// Returns `true` ONLY when `contentType` is in the strict raster whitelist AND matches `data`'s magic bytes.
    public static func isValidRaster(data: Data, contentType: String) -> Bool {
        let mime = normalizedMIME(contentType)
        guard let expected = AllowedFormat(rawValue: mime) else {
            return false
        }
        guard let detected = detectMagicFormat(in: data) else {
            return false
        }
        return detected == expected
    }
}

private actor ConnectorIconDiskIOActor {
    private let fileManager = FileManager()
    private var minAllowedGeneration: UInt64 = 0

    func read(imageURL: URL, etagURL: URL, generation: UInt64) -> (Data?, String?) {
        guard generation >= minAllowedGeneration else { return (nil, nil) }
        let data = try? Data(contentsOf: imageURL)
        let rawETag = try? String(contentsOf: etagURL, encoding: .utf8)
        let trimmedETag = rawETag?.trimmingCharacters(in: .whitespacesAndNewlines)
        let etag = (trimmedETag?.isEmpty == false) ? trimmedETag : nil
        return (data, etag)
    }

    func write(
        data: Data,
        etag: String?,
        imageURL: URL,
        etagURL: URL,
        directoryURL: URL,
        generation: UInt64
    ) {
        guard generation >= minAllowedGeneration else { return }
        do {
            try fileManager.createDirectory(at: directoryURL, withIntermediateDirectories: true)
            try data.write(to: imageURL, options: .atomic)
            if let etag = etag?.trimmingCharacters(in: .whitespacesAndNewlines), !etag.isEmpty {
                try etag.write(to: etagURL, atomically: true, encoding: .utf8)
            } else {
                try? fileManager.removeItem(at: etagURL)
            }
        } catch {
            // Disk cache failure is non-fatal; memory cache still serves the session.
        }
    }

    func clearAll(directoryURL: URL, newGeneration: UInt64) {
        if newGeneration > minAllowedGeneration {
            minAllowedGeneration = newGeneration
        }
        guard fileManager.fileExists(atPath: directoryURL.path) else { return }
        if let items = try? fileManager.contentsOfDirectory(at: directoryURL, includingPropertiesForKeys: nil) {
            for item in items {
                try? fileManager.removeItem(at: item)
            }
        }
        try? fileManager.removeItem(at: directoryURL)
    }

    func barrier() {}
}

/// V2.20 (`0028`) ETag-validated disk & memory icon cache for OAuth connector icons.
/// - Stores `<sha256(urlPath)>.img` and `<sha256(urlPath)>.etag` under
///   `~/Library/Caches/com.eloxt.fairy/connector_icons/`.
/// - Performs ALL disk I/O off `@MainActor` via an internal serial actor (`ConnectorIconDiskIOActor`).
/// - Guards in-flight fetches & writes with a monotonic `cacheGeneration` token incremented on `clearAll()`
///   so sign-out / account-switch can never be polluted by stale writes.
/// - Strictly enforces `ConnectorIconValidator` (`image/png`, `image/jpeg`, `image/webp` + magic bytes).
@MainActor
public final class ConnectorIconDiskCache {
    public static let shared = ConnectorIconDiskCache()

    public let directoryURL: URL
    private let memoryCache = NSCache<NSString, NSImage>()
    private let diskIO = ConnectorIconDiskIOActor()
    private var cacheGeneration: UInt64 = 0
    private var pendingClearTask: Task<Void, Never>?

    public init(
        directoryURL: URL = AppSessionController.defaultConnectorIconsCacheDirectory()
    ) {
        self.directoryURL = directoryURL
        self.memoryCache.countLimit = 128
    }

    /// Computes a deterministic SHA-256 hex digest for a relative connector icon URL path.
    public static func cacheKey(for urlPath: String) -> String {
        let normalized = urlPath.trimmingCharacters(in: .whitespacesAndNewlines)
        let digest = SHA256.hash(data: Data(normalized.utf8))
        return digest.map { String(format: "%02x", $0) }.joined()
    }

    public func imageFileURL(for urlPath: String) -> URL {
        directoryURL.appendingPathComponent("\(Self.cacheKey(for: urlPath)).img", isDirectory: false)
    }

    public func etagFileURL(for urlPath: String) -> URL {
        directoryURL.appendingPathComponent("\(Self.cacheKey(for: urlPath)).etag", isDirectory: false)
    }

    /// Memory-only synchronous lookup (strictly zero disk I/O on `@MainActor`).
    public func cachedImage(for urlPath: String) -> NSImage? {
        let key = Self.cacheKey(for: urlPath) as NSString
        return memoryCache.object(forKey: key)
    }

    public func cachedETag(for urlPath: String) async -> String? {
        let generation = cacheGeneration
        await pendingClearTask?.value
        guard generation == cacheGeneration else { return nil }
        let (_, etag) = await diskIO.read(
            imageURL: imageFileURL(for: urlPath),
            etagURL: etagFileURL(for: urlPath),
            generation: generation
        )
        return etag
    }

    public func cachedDiskData(for urlPath: String) async -> Data? {
        let generation = cacheGeneration
        await pendingClearTask?.value
        guard generation == cacheGeneration else { return nil }
        let (data, _) = await diskIO.read(
            imageURL: imageFileURL(for: urlPath),
            etagURL: etagFileURL(for: urlPath),
            generation: generation
        )
        return data
    }

    /// Fetches the connector icon with ETag revalidation (`If-None-Match`), reusing disk data on `304`.
    public func loadIcon(urlPath: String, client: FairyAPIClient) async -> NSImage? {
        let trimmed = urlPath.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return nil }

        let generation = cacheGeneration
        await pendingClearTask?.value
        guard generation == cacheGeneration else { return nil }

        let key = Self.cacheKey(for: trimmed) as NSString
        let imgURL = imageFileURL(for: trimmed)
        let tagURL = etagFileURL(for: trimmed)

        let (rawDiskData, rawETag) = await diskIO.read(
            imageURL: imgURL,
            etagURL: tagURL,
            generation: generation
        )
        guard generation == cacheGeneration else { return nil }

        let validDiskData: Data? = {
            guard let rawDiskData, ConnectorIconValidator.detectMagicFormat(in: rawDiskData) != nil else {
                return nil
            }
            return rawDiskData
        }()
        let existingETag = validDiskData != nil ? rawETag : nil

        do {
            let payload = try await client.fetchConnectorIcon(urlPath: trimmed, etag: existingETag)
            guard generation == cacheGeneration else { return nil }

            if payload.statusCode == 304 {
                if let mem = memoryCache.object(forKey: key) {
                    return mem
                }
                if let validDiskData, let img = NSImage(data: validDiskData) {
                    guard generation == cacheGeneration else { return nil }
                    memoryCache.setObject(img, forKey: key)
                    return img
                }
                return nil
            }

            guard ConnectorIconValidator.isValidRaster(data: payload.data, contentType: payload.contentType),
                  let image = NSImage(data: payload.data) else {
                return nil
            }
            guard generation == cacheGeneration else { return nil }
            memoryCache.setObject(image, forKey: key)
            await diskIO.write(
                data: payload.data,
                etag: payload.etag,
                imageURL: imgURL,
                etagURL: tagURL,
                directoryURL: directoryURL,
                generation: generation
            )
            guard generation == cacheGeneration else { return nil }
            return image
        } catch {
            guard generation == cacheGeneration else { return nil }
            if let mem = memoryCache.object(forKey: key) {
                return mem
            }
            if let validDiskData, let img = NSImage(data: validDiskData) {
                memoryCache.setObject(img, forKey: key)
                return img
            }
            return nil
        }
    }

    public func store(data: Data, etag: String?, for urlPath: String) async {
        let generation = cacheGeneration
        await pendingClearTask?.value
        guard generation == cacheGeneration else { return }
        guard ConnectorIconValidator.detectMagicFormat(in: data) != nil else { return }
        await diskIO.write(
            data: data,
            etag: etag,
            imageURL: imageFileURL(for: urlPath),
            etagURL: etagFileURL(for: urlPath),
            directoryURL: directoryURL,
            generation: generation
        )
    }

    public func clearMemoryCache() {
        memoryCache.removeAllObjects()
    }

    /// Invalidates all in-flight fetches immediately via `cacheGeneration`, clears memory synchronously,
    /// and schedules an off-main-actor serialized directory wipe.
    public func clearAll() {
        cacheGeneration &+= 1
        let newGeneration = cacheGeneration
        let dir = directoryURL
        let io = diskIO
        let previous = pendingClearTask
        memoryCache.removeAllObjects()
        pendingClearTask = Task(priority: .utility) {
            await previous?.value
            await io.clearAll(directoryURL: dir, newGeneration: newGeneration)
        }
    }

    /// Awaits completion of any scheduled background disk clear/write operations (for deterministic testing).
    public func waitForPendingDiskOperations() async {
        await pendingClearTask?.value
        await diskIO.barrier()
    }
}
