import AppKit
import CryptoKit
import FairyCore
import Foundation

/// V2.20 (`0028`) ETag-validated disk & memory icon cache for OAuth connector icons.
/// - Stores `<sha256(urlPath)>.img` and `<sha256(urlPath)>.etag` under
///   `~/Library/Caches/com.eloxt.fairy/connector_icons/`.
/// - Sends `If-None-Match` via `FairyAPIClient.fetchConnectorIcon(urlPath:etag:)` and reuses
///   the cached bytes seamlessly on HTTP `304 Not Modified`.
/// - `clearAll()` wipes both in-memory entries and the entire on-disk directory to prevent
///   cross-account cache leakage on sign-out or account switch.
@MainActor
public final class ConnectorIconDiskCache {
    public static let shared = ConnectorIconDiskCache()

    public let directoryURL: URL
    private let memoryCache = NSCache<NSString, NSImage>()
    private let fileManager: FileManager

    public init(
        directoryURL: URL = AppSessionController.defaultConnectorIconsCacheDirectory(),
        fileManager: FileManager = .default
    ) {
        self.directoryURL = directoryURL
        self.fileManager = fileManager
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

    public func cachedETag(for urlPath: String) -> String? {
        let url = etagFileURL(for: urlPath)
        guard let raw = try? String(contentsOf: url, encoding: .utf8) else { return nil }
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.isEmpty ? nil : trimmed
    }

    public func cachedDiskData(for urlPath: String) -> Data? {
        try? Data(contentsOf: imageFileURL(for: urlPath))
    }

    public func cachedImage(for urlPath: String) -> NSImage? {
        let key = Self.cacheKey(for: urlPath) as NSString
        if let mem = memoryCache.object(forKey: key) {
            return mem
        }
        guard let data = cachedDiskData(for: urlPath),
              let image = NSImage(data: data) else {
            return nil
        }
        memoryCache.setObject(image, forKey: key)
        return image
    }

    /// Fetches the connector icon with ETag revalidation (`If-None-Match`), reusing disk data on `304`.
    public func loadIcon(urlPath: String, client: FairyAPIClient) async -> NSImage? {
        let trimmed = urlPath.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return nil }

        let key = Self.cacheKey(for: trimmed) as NSString
        let existingDiskData = cachedDiskData(for: trimmed)
        let existingETag = existingDiskData != nil ? cachedETag(for: trimmed) : nil

        do {
            let payload = try await client.fetchConnectorIcon(urlPath: trimmed, etag: existingETag)
            if payload.statusCode == 304 {
                if let mem = memoryCache.object(forKey: key) {
                    return mem
                }
                if let existingDiskData, let img = NSImage(data: existingDiskData) {
                    memoryCache.setObject(img, forKey: key)
                    return img
                }
                return nil
            }

            guard !payload.data.isEmpty, let image = NSImage(data: payload.data) else {
                return cachedImage(for: trimmed)
            }
            store(data: payload.data, etag: payload.etag, for: trimmed)
            memoryCache.setObject(image, forKey: key)
            return image
        } catch {
            return cachedImage(for: trimmed)
        }
    }

    public func store(data: Data, etag: String?, for urlPath: String) {
        do {
            try fileManager.createDirectory(at: directoryURL, withIntermediateDirectories: true)
            try data.write(to: imageFileURL(for: urlPath), options: .atomic)
            if let etag = etag?.trimmingCharacters(in: .whitespacesAndNewlines), !etag.isEmpty {
                try etag.write(to: etagFileURL(for: urlPath), atomically: true, encoding: .utf8)
            } else {
                try? fileManager.removeItem(at: etagFileURL(for: urlPath))
            }
        } catch {
            // Disk cache failure is non-fatal; memory cache still serves the session.
        }
    }

    public func clearMemoryCache() {
        memoryCache.removeAllObjects()
    }

    public func clearAll() {
        memoryCache.removeAllObjects()
        guard fileManager.fileExists(atPath: directoryURL.path) else { return }
        if let items = try? fileManager.contentsOfDirectory(at: directoryURL, includingPropertiesForKeys: nil) {
            for item in items {
                try? fileManager.removeItem(at: item)
            }
        }
        try? fileManager.removeItem(at: directoryURL)
    }
}
