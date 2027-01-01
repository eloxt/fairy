import CoreGraphics
import Foundation
import ImageIO
import UniformTypeIdentifiers

/// Compressed JPEG payload guaranteed to fit within a strict byte budget.
public struct CompressedImage: Sendable, Equatable {
    public let data: Data
    public let mediaType: String
    public let width: Int
    public let height: Int

    public init(data: Data, mediaType: String = "image/jpeg", width: Int, height: Int) {
        self.data = data
        self.mediaType = mediaType
        self.width = width
        self.height = height
    }
}

/// Pure `ImageIO` / `CoreGraphics` stepped JPEG compressor enforcing a hard `<= 500 KiB`
/// budget (leaving 12 KiB headroom under the server's 512 KiB `MaxClientImageBytes` cap).
public enum ImageBudgetCompressor {
    public struct Step: Sendable, Equatable {
        public let maxEdge: Int
        public let quality: Double

        public init(maxEdge: Int, quality: Double) {
            self.maxEdge = maxEdge
            self.quality = quality
        }
    }

    /// 500 KiB = 512,000 bytes (12 KiB headroom below 512 KiB server limit).
    public static let defaultMaxBytes = 500 * 1024

    public static let defaultLadder: [Step] = [
        Step(maxEdge: 1024, quality: 0.78),
        Step(maxEdge: 1024, quality: 0.65),
        Step(maxEdge: 1024, quality: 0.50),
        Step(maxEdge: 800, quality: 0.60),
        Step(maxEdge: 800, quality: 0.45),
        Step(maxEdge: 640, quality: 0.45),
        Step(maxEdge: 512, quality: 0.38),
    ]

    /// High-resolution ladder for cropped QuickChat screen regions: preserves crisp text up to
    /// `1920px` / `1440px` before stepping down through `defaultLadder` to stay `<= 500 KiB`.
    public static let highResolutionRegionLadder: [Step] = [
        Step(maxEdge: 1920, quality: 0.84),
        Step(maxEdge: 1440, quality: 0.80),
    ] + defaultLadder

    /// Compresses a `CGImage` into JPEG bytes strictly `<= maxBytes`.
    /// Never upscales images smaller than `step.maxEdge`.
    public static func compressToBudget(
        cgImage: CGImage,
        maxBytes: Int = defaultMaxBytes,
        ladder: [Step] = defaultLadder
    ) throws -> CompressedImage {
        guard maxBytes > 0 else {
            throw ScreenCaptureError.compressionFailed(reason: "maxBytes must be positive")
        }
        guard cgImage.width > 0, cgImage.height > 0 else {
            throw ScreenCaptureError.compressionFailed(reason: "source image has zero dimensions")
        }

        let steps = ladder.isEmpty ? defaultLadder : ladder
        var cachedSize: (width: Int, height: Int)?
        var cachedImage: CGImage?

        var lastImage = cgImage
        var lastWidth = cgImage.width
        var lastHeight = cgImage.height
        var lastData = Data()
        var lastQuality = 0.38

        for step in steps {
            let target = targetDimensions(
                sourceWidth: cgImage.width,
                sourceHeight: cgImage.height,
                maxEdge: step.maxEdge
            )
            let working: CGImage
            if let cachedSize, let cachedImage, cachedSize.width == target.width, cachedSize.height == target.height {
                working = cachedImage
            } else {
                working = try prepareOpaqueImage(cgImage, targetWidth: target.width, targetHeight: target.height)
                cachedSize = target
                cachedImage = working
            }

            let data = try encodeJPEG(working, quality: step.quality)
            if data.count <= maxBytes {
                return CompressedImage(
                    data: data,
                    mediaType: "image/jpeg",
                    width: target.width,
                    height: target.height
                )
            }

            lastImage = working
            lastWidth = target.width
            lastHeight = target.height
            lastData = data
            lastQuality = step.quality
        }

        // Fallback sqrt(budget / actual) downscale + quality reduction loop for extreme
        // high-entropy images (e.g. 5K random noise) or tight custom budgets.
        var currentWidth = lastWidth
        var currentHeight = lastHeight
        var currentData = lastData
        var currentQuality = lastQuality
        var currentImage = lastImage

        let minimumPrimaryEdge = 64
        let minimumPrimaryQuality = 0.20

        for _ in 0..<24 {
            let ratio = sqrt(Double(maxBytes) / Double(max(currentData.count, 1))) * 0.90
            let clampedScale = min(0.85, max(0.25, ratio))

            let currentLongEdge = max(currentWidth, currentHeight)
            let atPrimaryFloor = currentLongEdge <= minimumPrimaryEdge && currentQuality <= minimumPrimaryQuality

            let minAllowedEdge = atPrimaryFloor ? 8 : minimumPrimaryEdge
            let minAllowedQuality = atPrimaryFloor ? 0.10 : minimumPrimaryQuality

            let nextLongEdge = max(minAllowedEdge, Int((Double(currentLongEdge) * clampedScale).rounded(.down)))
            let nextTarget = targetDimensions(
                sourceWidth: cgImage.width,
                sourceHeight: cgImage.height,
                maxEdge: min(nextLongEdge, currentLongEdge)
            )
            let nextQuality = max(minAllowedQuality, currentQuality - 0.05)

            if nextTarget.width != currentWidth || nextTarget.height != currentHeight {
                currentImage = try prepareOpaqueImage(
                    cgImage,
                    targetWidth: nextTarget.width,
                    targetHeight: nextTarget.height
                )
                currentWidth = nextTarget.width
                currentHeight = nextTarget.height
            }

            currentQuality = nextQuality
            currentData = try encodeJPEG(currentImage, quality: currentQuality)
            if currentData.count <= maxBytes {
                return CompressedImage(
                    data: currentData,
                    mediaType: "image/jpeg",
                    width: currentWidth,
                    height: currentHeight
                )
            }

            if currentLongEdge <= 8 && currentQuality <= 0.10 {
                break
            }
        }

        throw ScreenCaptureError.compressionFailed(
            reason: "unable to compress image within \(maxBytes) bytes (final size \(currentData.count) bytes)"
        )
    }

    /// Decodes arbitrary image bytes (PNG, HEIC, TIFF, JPEG, WebP, etc.) via `ImageIO`
    /// while baking any EXIF orientation transform into upright pixels, then compresses
    /// to a JPEG strictly `<= maxBytes`.
    public static func compressToBudget(
        imageData: Data,
        maxBytes: Int = defaultMaxBytes,
        ladder: [Step] = defaultLadder
    ) throws -> CompressedImage {
        guard !imageData.isEmpty else {
            throw ScreenCaptureError.compressionFailed(reason: "empty image data")
        }
        guard let source = CGImageSourceCreateWithData(imageData as CFData, nil) else {
            throw ScreenCaptureError.compressionFailed(reason: "unable to decode source image data")
        }

        let cgImage = try decodeOrientedCGImage(from: source)
        return try compressToBudget(cgImage: cgImage, maxBytes: maxBytes, ladder: ladder)
    }

    private static func decodeOrientedCGImage(from source: CGImageSource) throws -> CGImage {
        let properties = CGImageSourceCopyPropertiesAtIndex(source, 0, nil) as? [CFString: Any]
        let pixelWidth = (properties?[kCGImagePropertyPixelWidth] as? NSNumber)?.intValue ?? 0
        let pixelHeight = (properties?[kCGImagePropertyPixelHeight] as? NSNumber)?.intValue ?? 0
        let orientation = (properties?[kCGImagePropertyOrientation] as? NSNumber)?.intValue ?? 1
        let maxDimension = max(pixelWidth, pixelHeight)

        if maxDimension > 0, orientation != 1 {
            let options: [CFString: Any] = [
                kCGImageSourceCreateThumbnailFromImageAlways: true,
                kCGImageSourceCreateThumbnailWithTransform: true,
                kCGImageSourceShouldCacheImmediately: true,
                kCGImageSourceThumbnailMaxPixelSize: maxDimension,
            ]
            if let oriented = CGImageSourceCreateThumbnailAtIndex(source, 0, options as CFDictionary) {
                return oriented
            }
        }

        guard let base = CGImageSourceCreateImageAtIndex(source, 0, nil) else {
            throw ScreenCaptureError.compressionFailed(reason: "unable to decode source image data")
        }

        if orientation != 1 {
            let fallbackMax = max(base.width, base.height)
            if fallbackMax > 0 {
                let options: [CFString: Any] = [
                    kCGImageSourceCreateThumbnailFromImageAlways: true,
                    kCGImageSourceCreateThumbnailWithTransform: true,
                    kCGImageSourceShouldCacheImmediately: true,
                    kCGImageSourceThumbnailMaxPixelSize: fallbackMax,
                ]
                if let oriented = CGImageSourceCreateThumbnailAtIndex(source, 0, options as CFDictionary) {
                    return oriented
                }
            }
        }
        return base
    }

    /// Computes aspect-preserving target dimensions capped at `maxEdge`, never upscaling.
    public static func targetDimensions(
        sourceWidth: Int,
        sourceHeight: Int,
        maxEdge: Int
    ) -> (width: Int, height: Int) {
        let clampedMaxEdge = max(1, maxEdge)
        let longEdge = max(sourceWidth, sourceHeight)
        guard longEdge > clampedMaxEdge else {
            return (sourceWidth, sourceHeight)
        }
        let scale = Double(clampedMaxEdge) / Double(longEdge)
        let targetW = max(1, Int((Double(sourceWidth) * scale).rounded()))
        let targetH = max(1, Int((Double(sourceHeight) * scale).rounded()))
        return (targetW, targetH)
    }

    /// Resizes (when needed) and strips alpha into an opaque 8-bit sRGB `CGImage` so
    /// JPEG encoding never emits alpha-stripping warnings.
    private static func prepareOpaqueImage(
        _ image: CGImage,
        targetWidth: Int,
        targetHeight: Int
    ) throws -> CGImage {
        let alphaInfo = image.alphaInfo
        let isOpaque = alphaInfo == .none || alphaInfo == .noneSkipFirst || alphaInfo == .noneSkipLast
        let is8BitSRGB = image.bitsPerComponent == 8 && image.colorSpace?.name == CGColorSpace.sRGB
        if image.width == targetWidth, image.height == targetHeight, isOpaque, is8BitSRGB {
            return image
        }

        let colorSpace = CGColorSpace(name: CGColorSpace.sRGB) ?? CGColorSpaceCreateDeviceRGB()
        let bitmapInfo = CGImageAlphaInfo.noneSkipLast.rawValue | CGBitmapInfo.byteOrder32Big.rawValue
        guard let context = CGContext(
            data: nil,
            width: targetWidth,
            height: targetHeight,
            bitsPerComponent: 8,
            bytesPerRow: 0,
            space: colorSpace,
            bitmapInfo: bitmapInfo
        ) else {
            throw ScreenCaptureError.compressionFailed(reason: "failed to allocate CGContext")
        }

        // Fill white backdrop for transparent sources (e.g. PNG screenshots with alpha).
        context.setFillColor(red: 1, green: 1, blue: 1, alpha: 1)
        context.fill(CGRect(x: 0, y: 0, width: targetWidth, height: targetHeight))
        context.interpolationQuality = .high
        context.draw(image, in: CGRect(x: 0, y: 0, width: targetWidth, height: targetHeight))

        guard let rendered = context.makeImage() else {
            throw ScreenCaptureError.compressionFailed(reason: "failed to materialize resized CGImage")
        }
        return rendered
    }

    private static func encodeJPEG(_ image: CGImage, quality: Double) throws -> Data {
        let clampedQuality = max(0.05, min(1.0, quality))
        let buffer = NSMutableData()
        guard let destination = CGImageDestinationCreateWithData(
            buffer as CFMutableData,
            UTType.jpeg.identifier as CFString,
            1,
            nil
        ) else {
            throw ScreenCaptureError.compressionFailed(reason: "failed to create JPEG image destination")
        }

        let options: [CFString: Any] = [
            kCGImageDestinationLossyCompressionQuality: clampedQuality,
        ]
        CGImageDestinationAddImage(destination, image, options as CFDictionary)
        guard CGImageDestinationFinalize(destination) else {
            throw ScreenCaptureError.compressionFailed(reason: "failed to finalize JPEG image destination")
        }
        return buffer as Data
    }
}
