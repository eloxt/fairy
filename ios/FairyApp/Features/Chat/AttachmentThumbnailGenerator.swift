import FairyCore
import Foundation
import ImageIO
import UIKit

/// Off-main `CGImageSource` thumbnail downsampler enforcing INV-10 / PM-460:
/// decodes directly to target pixel bounds without ever allocating full-resolution
/// camera bitmaps (e.g., 4000×3000 = 48MB RGBA) in memory.
public enum AttachmentThumbnailGenerator {
    public static let defaultComposerMaxPixelSize: Int = 256
    public static let defaultBubbleMaxPixelSize: Int = 640
    public static let defaultLightboxMaxPixelSize: Int = 2048

    public nonisolated static func generateThumbnail(
        from fileURL: URL,
        maxPixelSize: Int = defaultComposerMaxPixelSize
    ) -> UIImage? {
        guard let source = CGImageSourceCreateWithURL(fileURL as CFURL, nil) else {
            return nil
        }
        return makeThumbnail(from: source, maxPixelSize: maxPixelSize)
    }

    public nonisolated static func generateThumbnail(
        from data: Data,
        maxPixelSize: Int = defaultComposerMaxPixelSize
    ) -> UIImage? {
        guard let source = CGImageSourceCreateWithData(data as CFData, nil) else {
            return nil
        }
        return makeThumbnail(from: source, maxPixelSize: maxPixelSize)
    }

    public static func generateThumbnailAsync(
        from fileURL: URL,
        maxPixelSize: Int = defaultComposerMaxPixelSize
    ) async -> UIImage? {
        await Task.detached(priority: .userInitiated) {
            generateThumbnail(from: fileURL, maxPixelSize: maxPixelSize)
        }.value
    }

    public static func generateThumbnailAsync(
        from data: Data,
        maxPixelSize: Int = defaultComposerMaxPixelSize
    ) async -> UIImage? {
        await Task.detached(priority: .userInitiated) {
            generateThumbnail(from: data, maxPixelSize: maxPixelSize)
        }.value
    }

    private nonisolated static func makeThumbnail(
        from source: CGImageSource,
        maxPixelSize: Int
    ) -> UIImage? {
        let clampedPixels = max(16, maxPixelSize)
        let options: [CFString: Any] = [
            kCGImageSourceCreateThumbnailFromImageAlways: true,
            kCGImageSourceCreateThumbnailWithTransform: true,
            kCGImageSourceThumbnailMaxPixelSize: clampedPixels,
            kCGImageSourceShouldCacheImmediately: true,
        ]
        guard let cgImage = CGImageSourceCreateThumbnailAtIndex(source, 0, options as CFDictionary) else {
            return nil
        }
        return UIImage(cgImage: cgImage)
    }
}

/// Bounded in-memory thumbnail & lightbox image cache backed by `NSCache`, fetching authenticated
/// attachment payloads via `FairyAPIClient` and downsampling off-main via `CGImageSource`.
@MainActor
public final class AttachmentImageCache {
    public static let shared = AttachmentImageCache()

    private let thumbnailCache: NSCache<NSString, UIImage> = {
        let cache = NSCache<NSString, UIImage>()
        cache.countLimit = 120
        cache.totalCostLimit = 24 * 1024 * 1024
        return cache
    }()

    private let fullImageCache: NSCache<NSString, UIImage> = {
        let cache = NSCache<NSString, UIImage>()
        cache.countLimit = 16
        cache.totalCostLimit = 48 * 1024 * 1024
        return cache
    }()

    private var inFlightTasks: [String: Task<UIImage?, Never>] = [:]

    public init() {}

    public func cachedThumbnail(attachmentID: String) -> UIImage? {
        thumbnailCache.object(forKey: attachmentID as NSString)
    }

    public func cachedFullImage(attachmentID: String) -> UIImage? {
        fullImageCache.object(forKey: attachmentID as NSString)
    }

    public func clearAll() {
        thumbnailCache.removeAllObjects()
        fullImageCache.removeAllObjects()
    }

    public func loadThumbnail(
        attachmentID: String,
        apiClient: FairyAPIClient?,
        maxPixelSize: Int = AttachmentThumbnailGenerator.defaultBubbleMaxPixelSize
    ) async -> UIImage? {
        let key = "thumb:\(attachmentID)"
        if let cached = thumbnailCache.object(forKey: attachmentID as NSString) {
            return cached
        }
        if let existing = inFlightTasks[key] {
            return await existing.value
        }
        guard let apiClient else { return nil }

        let task = Task<UIImage?, Never> {
            do {
                let payload: BinaryHTTPPayload
                do {
                    payload = try await apiClient.downloadAttachmentThumbnail(id: attachmentID)
                } catch {
                    payload = try await apiClient.downloadAttachmentContent(id: attachmentID)
                }
                guard !payload.data.isEmpty else { return nil }
                return await AttachmentThumbnailGenerator.generateThumbnailAsync(
                    from: payload.data,
                    maxPixelSize: maxPixelSize
                )
            } catch {
                return nil
            }
        }
        inFlightTasks[key] = task
        let image = await task.value
        inFlightTasks.removeValue(forKey: key)
        if let image {
            let cost = Int(image.size.width * image.size.height * 4)
            thumbnailCache.setObject(image, forKey: attachmentID as NSString, cost: max(1, cost))
        }
        return image
    }

    public func loadFullImage(
        attachmentID: String,
        apiClient: FairyAPIClient?,
        maxPixelSize: Int = AttachmentThumbnailGenerator.defaultLightboxMaxPixelSize
    ) async -> UIImage? {
        let key = "full:\(attachmentID)"
        if let cached = fullImageCache.object(forKey: attachmentID as NSString) {
            return cached
        }
        if let existing = inFlightTasks[key] {
            return await existing.value
        }
        guard let apiClient else { return nil }

        let task = Task<UIImage?, Never> {
            do {
                let payload = try await apiClient.downloadAttachmentContent(id: attachmentID)
                guard !payload.data.isEmpty else { return nil }
                return await AttachmentThumbnailGenerator.generateThumbnailAsync(
                    from: payload.data,
                    maxPixelSize: maxPixelSize
                )
            } catch {
                return nil
            }
        }
        inFlightTasks[key] = task
        let image = await task.value
        inFlightTasks.removeValue(forKey: key)
        if let image {
            let cost = Int(image.size.width * image.size.height * 4)
            fullImageCache.setObject(image, forKey: attachmentID as NSString, cost: max(1, cost))
        }
        return image
    }
}
