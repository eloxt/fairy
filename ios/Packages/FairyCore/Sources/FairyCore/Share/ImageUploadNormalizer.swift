import Foundation
#if canImport(ImageIO)
import ImageIO
#endif
#if canImport(UniformTypeIdentifiers)
import UniformTypeIdentifiers
#endif

/// Result of inspecting and optionally transcoding an uploadable file into a Go-server-compatible format.
public struct NormalizedUploadFile: Sendable, Equatable {
    public let fileURL: URL
    public let filename: String
    public let mimeType: String
    public let didTranscode: Bool

    public init(fileURL: URL, filename: String, mimeType: String, didTranscode: Bool) {
        self.fileURL = fileURL
        self.filename = filename
        self.mimeType = mimeType
        self.didTranscode = didTranscode
    }
}

/// Off-main, memory-safe image normalizer shared by `FairyApp` and `FairyShare`.
///
/// The Go backend (`server/internal/attachment/parse.go`) strictly accepts PNG, JPEG, WebP, and GIF magic bytes.
/// iPhone Photos and Files commonly supply HEIC/HEIF (or TIFF/BMP). This normalizer detects real magic bytes
/// from the first 12 bytes without loading the full image into RAM and transcodes unsupported image containers
/// to JPEG via `ImageIO` (`CGImageSource` + `CGImageDestination`), preserving EXIF orientation and enforcing
/// `AttachmentPolicy.maxImageBytes` (10 MB) and dimension limits without `UIImage(data:)` full bitmap decoding.
public enum ImageUploadNormalizer {
    private static let pngMagic: [UInt8] = [0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A]
    private static let gif87aMagic: [UInt8] = Array("GIF87a".utf8)
    private static let gif89aMagic: [UInt8] = Array("GIF89a".utf8)
    private static let riffMagic: [UInt8] = Array("RIFF".utf8)
    private static let webpMagic: [UInt8] = Array("WEBP".utf8)

    private static let nonWhitelistedImageExtensions: Set<String> = [
        "heic", "heif", "hif", "tif", "tiff", "bmp", "dng", "avif", "jp2", "jxl", "icns",
    ]

    private static let allImageExtensions: Set<String> = nonWhitelistedImageExtensions.union([
        "png", "jpg", "jpeg", "webp", "gif",
    ])

    /// Sniffs the first 12 bytes of `prefix` for Go-server-whitelisted image formats (PNG, JPEG, WebP, GIF).
    public static func detectSupportedImageMagic(prefix: Data) -> String? {
        let bytes = [UInt8](prefix.prefix(12))
        if bytes.count >= pngMagic.count && Array(bytes[0..<pngMagic.count]) == pngMagic {
            return "image/png"
        }
        if bytes.count >= 3 && bytes[0] == 0xFF && bytes[1] == 0xD8 && bytes[2] == 0xFF {
            return "image/jpeg"
        }
        if bytes.count >= 12
            && Array(bytes[0..<4]) == riffMagic
            && Array(bytes[8..<12]) == webpMagic {
            return "image/webp"
        }
        if bytes.count >= 6
            && (Array(bytes[0..<6]) == gif87aMagic || Array(bytes[0..<6]) == gif89aMagic) {
            return "image/gif"
        }
        return nil
    }

    /// Reads only the first 12 bytes of `fileURL` to sniff PNG / JPEG / WebP / GIF magic bytes.
    public static func detectSupportedImageMagic(at fileURL: URL) -> String? {
        guard let handle = try? FileHandle(forReadingFrom: fileURL) else { return nil }
        defer { try? handle.close() }
        guard let prefix = try? handle.read(upToCount: 12), !prefix.isEmpty else { return nil }
        return detectSupportedImageMagic(prefix: prefix)
    }

    /// Fast pre-check (reads only 12 magic bytes + header metadata) determining whether `fileURL`
    /// is an image container that requires off-main `ImageIO` JPEG transcoding.
    public static func needsTranscode(
        fileURL: URL,
        filename: String,
        mimeType: String
    ) -> Bool {
        let ext = (filename as NSString).pathExtension.lowercased()
        let urlExt = fileURL.pathExtension.lowercased()
        let loweredMIME = mimeType.lowercased().trimmingCharacters(in: .whitespacesAndNewlines)

        // Never treat PDF documents as raster images even though ImageIO can open PDFs.
        if ext == "pdf" || urlExt == "pdf" || loweredMIME == AttachmentPolicy.pdfMIMEPlaceholder {
            return false
        }

        // Already a valid server-whitelisted image format -> no transcode required.
        if detectSupportedImageMagic(at: fileURL) != nil {
            return false
        }

        let isImageHint = loweredMIME.hasPrefix("image/")
            || allImageExtensions.contains(ext)
            || allImageExtensions.contains(urlExt)

        #if canImport(ImageIO)
        if let source = CGImageSourceCreateWithURL(fileURL as CFURL, nil),
           CGImageSourceGetCount(source) > 0,
           let rawType = CGImageSourceGetType(source) as String? {
            if rawType == "com.adobe.pdf" {
                return false
            }
            if isImageHint {
                return true
            }
            #if canImport(UniformTypeIdentifiers)
            if let ut = UTType(rawType), ut.conforms(to: .image) && !ut.conforms(to: .pdf) {
                return true
            }
            #endif
        }
        #endif
        return false
    }

    /// Off-main async wrapper around `normalizeIfNeeded`.
    public static func normalizeIfNeededAsync(
        fileURL: URL,
        filename: String,
        mimeType: String,
        outputDirectory: URL? = nil,
        maxImageBytes: Int64 = AttachmentPolicy.maxImageBytes,
        deleteSourceOnTranscode: Bool = true
    ) async -> NormalizedUploadFile {
        await Task.detached(priority: .userInitiated) {
            normalizeIfNeeded(
                fileURL: fileURL,
                filename: filename,
                mimeType: mimeType,
                outputDirectory: outputDirectory,
                maxImageBytes: maxImageBytes,
                deleteSourceOnTranscode: deleteSourceOnTranscode
            )
        }.value
    }

    /// Synchronously inspects `fileURL` (intended to run off `@MainActor`) and transcodes non-PNG/JPEG/WebP/GIF
    /// images (such as HEIC/HEIF/TIFF/BMP) into a valid `.jpg` (`image/jpeg`) <= `maxImageBytes` via `ImageIO`.
    public static func normalizeIfNeeded(
        fileURL: URL,
        filename: String,
        mimeType: String,
        outputDirectory: URL? = nil,
        maxImageBytes: Int64 = AttachmentPolicy.maxImageBytes,
        deleteSourceOnTranscode: Bool = true
    ) -> NormalizedUploadFile {
        // 1. If already a server-supported image format by real magic bytes, preserve file as-is.
        if let detectedMIME = detectSupportedImageMagic(at: fileURL) {
            return NormalizedUploadFile(
                fileURL: fileURL,
                filename: filename,
                mimeType: detectedMIME,
                didTranscode: false
            )
        }

        guard needsTranscode(fileURL: fileURL, filename: filename, mimeType: mimeType) else {
            return NormalizedUploadFile(
                fileURL: fileURL,
                filename: filename,
                mimeType: mimeType,
                didTranscode: false
            )
        }

        #if canImport(ImageIO)
        guard let source = CGImageSourceCreateWithURL(fileURL as CFURL, nil),
              CGImageSourceGetCount(source) > 0 else {
            return NormalizedUploadFile(
                fileURL: fileURL,
                filename: filename,
                mimeType: mimeType,
                didTranscode: false
            )
        }

        let targetDir = outputDirectory ?? fileURL.deletingLastPathComponent()
        try? FileManager.default.createDirectory(at: targetDir, withIntermediateDirectories: true)

        let normalizedFilename = Self.replacingExtensionWithJPG(filename)
        let destURL = targetDir.appendingPathComponent(
            "\(UUID().uuidString)-\(Self.safeFileComponent(normalizedFilename))",
            isDirectory: false
        )

        let (pixelWidth, pixelHeight) = Self.readPixelDimensions(from: source)
        let withinServerDims = (pixelWidth == 0 || pixelHeight == 0)
            || AttachmentPolicy.isWithinImageDimensions(width: pixelWidth, height: pixelHeight)

        // Step A: Direct ImageIO stream transcode preserving EXIF orientation, stepping down quality if > maxImageBytes.
        if withinServerDims {
            let qualityLadder: [Double] = [0.88, 0.78, 0.68, 0.55]
            for quality in qualityLadder {
                if Self.writeJPEGFromSource(source: source, to: destURL, quality: quality),
                   Self.fileByteSize(at: destURL) > 0,
                   Self.fileByteSize(at: destURL) <= maxImageBytes {
                    if deleteSourceOnTranscode && destURL.standardizedFileURL != fileURL.standardizedFileURL {
                        try? FileManager.default.removeItem(at: fileURL)
                    }
                    return NormalizedUploadFile(
                        fileURL: destURL,
                        filename: normalizedFilename,
                        mimeType: "image/jpeg",
                        didTranscode: true
                    )
                }
            }
        }

        // Step B: Downsample via `CGImageSourceCreateThumbnailAtIndex` with EXIF transform baked in
        // (avoids full bitmap decode in RAM) for ultra-high-res or still-oversized images.
        let resizeLadder: [(maxEdge: Int, quality: Double)] = [
            (4096, 0.84),
            (4096, 0.72),
            (2560, 0.80),
            (2560, 0.65),
            (1600, 0.70),
        ]
        for step in resizeLadder {
            if Self.writeDownsampledJPEG(source: source, to: destURL, maxPixelSize: step.maxEdge, quality: step.quality),
               Self.fileByteSize(at: destURL) > 0,
               Self.fileByteSize(at: destURL) <= maxImageBytes {
                if deleteSourceOnTranscode && destURL.standardizedFileURL != fileURL.standardizedFileURL {
                    try? FileManager.default.removeItem(at: fileURL)
                }
                return NormalizedUploadFile(
                    fileURL: destURL,
                    filename: normalizedFilename,
                    mimeType: "image/jpeg",
                    didTranscode: true
                )
            }
        }

        try? FileManager.default.removeItem(at: destURL)
        #endif

        return NormalizedUploadFile(
            fileURL: fileURL,
            filename: filename,
            mimeType: mimeType,
            didTranscode: false
        )
    }

    /// Re-encodes an existing oversized JPEG/PNG/etc. down to `<= maxImageBytes` via `ImageIO` without `UIImage(data:)`.
    public static func compressOversizedImageToJPEGIfNeeded(
        fileURL: URL,
        filename: String,
        outputDirectory: URL? = nil,
        maxImageBytes: Int64 = AttachmentPolicy.maxImageBytes,
        deleteSourceOnTranscode: Bool = true
    ) -> NormalizedUploadFile {
        if fileByteSize(at: fileURL) > 0 && fileByteSize(at: fileURL) <= maxImageBytes,
           let magic = detectSupportedImageMagic(at: fileURL) {
            return NormalizedUploadFile(
                fileURL: fileURL,
                filename: filename,
                mimeType: magic,
                didTranscode: false
            )
        }
        #if canImport(ImageIO)
        guard let source = CGImageSourceCreateWithURL(fileURL as CFURL, nil),
              CGImageSourceGetCount(source) > 0 else {
            return NormalizedUploadFile(
                fileURL: fileURL,
                filename: filename,
                mimeType: "image/jpeg",
                didTranscode: false
            )
        }
        let targetDir = outputDirectory ?? fileURL.deletingLastPathComponent()
        try? FileManager.default.createDirectory(at: targetDir, withIntermediateDirectories: true)
        let normalizedFilename = Self.replacingExtensionWithJPG(filename)
        let destURL = targetDir.appendingPathComponent(
            "\(UUID().uuidString)-\(Self.safeFileComponent(normalizedFilename))",
            isDirectory: false
        )
        let steps: [(maxEdge: Int?, quality: Double)] = [
            (nil, 0.88),
            (nil, 0.78),
            (nil, 0.68),
            (nil, 0.55),
            (4096, 0.80),
            (2560, 0.75),
            (1600, 0.70),
        ]
        for step in steps {
            let ok: Bool
            if let maxEdge = step.maxEdge {
                ok = Self.writeDownsampledJPEG(source: source, to: destURL, maxPixelSize: maxEdge, quality: step.quality)
            } else {
                ok = Self.writeJPEGFromSource(source: source, to: destURL, quality: step.quality)
            }
            if ok, Self.fileByteSize(at: destURL) > 0, Self.fileByteSize(at: destURL) <= maxImageBytes {
                if deleteSourceOnTranscode && destURL.standardizedFileURL != fileURL.standardizedFileURL {
                    try? FileManager.default.removeItem(at: fileURL)
                }
                return NormalizedUploadFile(
                    fileURL: destURL,
                    filename: normalizedFilename,
                    mimeType: "image/jpeg",
                    didTranscode: true
                )
            }
        }
        try? FileManager.default.removeItem(at: destURL)
        #endif
        return NormalizedUploadFile(
            fileURL: fileURL,
            filename: filename,
            mimeType: "image/jpeg",
            didTranscode: false
        )
    }

    // MARK: - Private ImageIO Helpers

    #if canImport(ImageIO)
    private static var jpegTypeIdentifier: CFString {
        #if canImport(UniformTypeIdentifiers)
        return UTType.jpeg.identifier as CFString
        #else
        return "public.jpeg" as CFString
        #endif
    }

    private static func readPixelDimensions(from source: CGImageSource) -> (Int, Int) {
        guard let props = CGImageSourceCopyPropertiesAtIndex(source, 0, nil) as? [CFString: Any] else {
            return (0, 0)
        }
        let width = (props[kCGImagePropertyPixelWidth] as? NSNumber)?.intValue ?? 0
        let height = (props[kCGImagePropertyPixelHeight] as? NSNumber)?.intValue ?? 0
        return (width, height)
    }

    private static func writeJPEGFromSource(
        source: CGImageSource,
        to destURL: URL,
        quality: Double
    ) -> Bool {
        try? FileManager.default.removeItem(at: destURL)
        guard let dest = CGImageDestinationCreateWithURL(destURL as CFURL, jpegTypeIdentifier, 1, nil) else {
            return false
        }
        let options: [CFString: Any] = [
            kCGImageDestinationLossyCompressionQuality: quality,
        ]
        CGImageDestinationAddImageFromSource(dest, source, 0, options as CFDictionary)
        return CGImageDestinationFinalize(dest)
    }

    private static func writeDownsampledJPEG(
        source: CGImageSource,
        to destURL: URL,
        maxPixelSize: Int,
        quality: Double
    ) -> Bool {
        try? FileManager.default.removeItem(at: destURL)
        let thumbOptions: [CFString: Any] = [
            kCGImageSourceCreateThumbnailFromImageAlways: true,
            kCGImageSourceCreateThumbnailWithTransform: true,
            kCGImageSourceThumbnailMaxPixelSize: max(64, maxPixelSize),
            kCGImageSourceShouldCacheImmediately: false,
        ]
        guard let cgImage = CGImageSourceCreateThumbnailAtIndex(source, 0, thumbOptions as CFDictionary),
              let dest = CGImageDestinationCreateWithURL(destURL as CFURL, jpegTypeIdentifier, 1, nil) else {
            return false
        }
        let destOptions: [CFString: Any] = [
            kCGImageDestinationLossyCompressionQuality: quality,
        ]
        CGImageDestinationAddImage(dest, cgImage, destOptions as CFDictionary)
        return CGImageDestinationFinalize(dest)
    }
    #endif

    public static func replacingExtensionWithJPG(_ filename: String) -> String {
        let ns = filename as NSString
        let base = ns.deletingPathExtension
        let cleanBase = base.isEmpty ? "photo" : base
        return "\(cleanBase).jpg"
    }

    private static func safeFileComponent(_ filename: String) -> String {
        let last = (filename as NSString).lastPathComponent
        let cleaned = last
            .replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "\\", with: "_")
            .replacingOccurrences(of: "..", with: "_")
            .trimmingCharacters(in: .whitespacesAndNewlines)
        return cleaned.isEmpty ? "photo.jpg" : cleaned
    }

    private static func fileByteSize(at url: URL) -> Int64 {
        let attrs = try? FileManager.default.attributesOfItem(atPath: url.path)
        return (attrs?[.size] as? NSNumber)?.int64Value ?? 0
    }
}

private extension AttachmentPolicy {
    static let pdfMIMEPlaceholder = "application/pdf"
}
