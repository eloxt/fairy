import CoreGraphics
import Foundation
import ImageIO
import UniformTypeIdentifiers
import XCTest
@testable import Fairy

final class ImageBudgetCompressorTests: XCTestCase {
    /// Generates a deterministic high-frequency random-noise `CGImage` (worst-case JPEG entropy).
    private static func makeRandomNoiseImage(
        width: Int,
        height: Int,
        includeAlpha: Bool = false,
        colorSpace: CGColorSpace? = nil
    ) throws -> CGImage {
        let bytesPerPixel = 4
        let byteCount = width * height * bytesPerPixel
        var pixels = [UInt8](repeating: 0, count: byteCount)

        // Deterministic xorshift64* PRNG for fast, reproducible worst-case pixel entropy.
        var state: UInt64 = 0x9E37_79B9_7F4A_7C15
        pixels.withUnsafeMutableBytes { rawBuffer in
            let uint64Count = byteCount / 8
            let ptr = rawBuffer.bindMemory(to: UInt64.self)
            for i in 0..<uint64Count {
                state ^= state >> 12
                state ^= state << 25
                state ^= state >> 27
                let value = state &* 0x2545_F491_4F6C_DD1D
                ptr[i] = includeAlpha ? value : (value | 0xFF00_0000_FF00_0000)
            }
        }

        let resolvedSpace = colorSpace ?? CGColorSpace(name: CGColorSpace.sRGB) ?? CGColorSpaceCreateDeviceRGB()
        let alphaInfo: CGImageAlphaInfo = includeAlpha ? .premultipliedLast : .noneSkipLast
        let bitmapInfo = CGBitmapInfo(rawValue: alphaInfo.rawValue | CGBitmapInfo.byteOrder32Big.rawValue)

        let data = Data(pixels)
        let provider = try XCTUnwrap(CGDataProvider(data: data as CFData))
        let image = try XCTUnwrap(
            CGImage(
                width: width,
                height: height,
                bitsPerComponent: 8,
                bitsPerPixel: 32,
                bytesPerRow: width * bytesPerPixel,
                space: resolvedSpace,
                bitmapInfo: bitmapInfo,
                provider: provider,
                decode: nil,
                shouldInterpolate: true,
                intent: .defaultIntent
            )
        )
        return image
    }

    private static func makeCMYKImage(width: Int, height: Int) throws -> CGImage {
        let bytesPerPixel = 4
        var pixels = [UInt8](repeating: 0, count: width * height * bytesPerPixel)
        for y in 0..<height {
            for x in 0..<width {
                let offset = (y * width + x) * bytesPerPixel
                pixels[offset] = UInt8((x * 255) / max(width, 1))
                pixels[offset + 1] = UInt8((y * 255) / max(height, 1))
                pixels[offset + 2] = 40
                pixels[offset + 3] = 20
            }
        }
        let colorSpace = try XCTUnwrap(CGColorSpace(name: CGColorSpace.genericCMYK))
        let provider = try XCTUnwrap(CGDataProvider(data: Data(pixels) as CFData))
        return try XCTUnwrap(
            CGImage(
                width: width,
                height: height,
                bitsPerComponent: 8,
                bitsPerPixel: 32,
                bytesPerRow: width * bytesPerPixel,
                space: colorSpace,
                bitmapInfo: CGBitmapInfo(rawValue: CGImageAlphaInfo.none.rawValue),
                provider: provider,
                decode: nil,
                shouldInterpolate: true,
                intent: .defaultIntent
            )
        )
    }

    private static func encodePNG(_ image: CGImage) throws -> Data {
        let buffer = NSMutableData()
        guard let dest = CGImageDestinationCreateWithData(
            buffer as CFMutableData,
            UTType.png.identifier as CFString,
            1,
            nil
        ) else {
            throw ScreenCaptureError.compressionFailed(reason: "failed to create PNG destination")
        }
        CGImageDestinationAddImage(dest, image, nil)
        guard CGImageDestinationFinalize(dest) else {
            throw ScreenCaptureError.compressionFailed(reason: "failed to finalize PNG")
        }
        return buffer as Data
    }

    private static func encodeJPEG(_ image: CGImage, orientation: Int) throws -> Data {
        let buffer = NSMutableData()
        guard let dest = CGImageDestinationCreateWithData(
            buffer as CFMutableData,
            UTType.jpeg.identifier as CFString,
            1,
            nil
        ) else {
            throw ScreenCaptureError.compressionFailed(reason: "failed to create JPEG destination")
        }
        let properties: [CFString: Any] = [
            kCGImageDestinationLossyCompressionQuality: 0.9,
            kCGImagePropertyOrientation: orientation,
        ]
        CGImageDestinationAddImage(dest, image, properties as CFDictionary)
        guard CGImageDestinationFinalize(dest) else {
            throw ScreenCaptureError.compressionFailed(reason: "failed to finalize JPEG")
        }
        return buffer as Data
    }

    func test5KHighFrequencyNoiseCompressesWithin500KiBValidJPEG() throws {
        let noise5K = try Self.makeRandomNoiseImage(width: 5120, height: 2880)

        let compressed = try ImageBudgetCompressor.compressToBudget(cgImage: noise5K)

        XCTAssertEqual(compressed.mediaType, "image/jpeg")
        XCTAssertGreaterThan(compressed.data.count, 0)
        XCTAssertLessThanOrEqual(
            compressed.data.count,
            ImageBudgetCompressor.defaultMaxBytes,
            "5K noise image must compress strictly within 500 KiB budget"
        )
        XCTAssertLessThanOrEqual(max(compressed.width, compressed.height), 1024)

        // Verify JPEG magic header (FF D8) and full ImageIO decodability.
        XCTAssertEqual(compressed.data[0], 0xFF)
        XCTAssertEqual(compressed.data[1], 0xD8)
        let source = try XCTUnwrap(CGImageSourceCreateWithData(compressed.data as CFData, nil))
        XCTAssertEqual(CGImageSourceGetType(source) as String?, UTType.jpeg.identifier)
        let decoded = try XCTUnwrap(CGImageSourceCreateImageAtIndex(source, 0, nil))
        XCTAssertEqual(decoded.width, compressed.width)
        XCTAssertEqual(decoded.height, compressed.height)

        // Aspect ratio preserved (16:9 within rounding tolerance).
        let ratio = Double(decoded.width) / Double(decoded.height)
        XCTAssertEqual(ratio, 5120.0 / 2880.0, accuracy: 0.05)
    }

    func testSmallImageIsNeverUpscaled() throws {
        let small = try Self.makeRandomNoiseImage(width: 320, height: 200)

        let compressed = try ImageBudgetCompressor.compressToBudget(cgImage: small)

        XCTAssertEqual(compressed.width, 320)
        XCTAssertEqual(compressed.height, 200)
        XCTAssertEqual(compressed.mediaType, "image/jpeg")
        XCTAssertLessThanOrEqual(compressed.data.count, ImageBudgetCompressor.defaultMaxBytes)
    }

    func testCustomTightBudgetTriggersFallbackLoopAndSucceeds() throws {
        let noisy = try Self.makeRandomNoiseImage(width: 1920, height: 1080)
        let customBudget = 24 * 1024 // 24 KiB forces fallback scaling past the 7-step ladder

        let compressed = try ImageBudgetCompressor.compressToBudget(
            cgImage: noisy,
            maxBytes: customBudget
        )

        XCTAssertLessThanOrEqual(compressed.data.count, customBudget)
        XCTAssertEqual(compressed.mediaType, "image/jpeg")
        let source = try XCTUnwrap(CGImageSourceCreateWithData(compressed.data as CFData, nil))
        let decoded = try XCTUnwrap(CGImageSourceCreateImageAtIndex(source, 0, nil))
        XCTAssertEqual(decoded.width, compressed.width)
        XCTAssertEqual(decoded.height, compressed.height)
    }

    func testPNGDataDecodeAndCompressToBudget() throws {
        let sourceImage = try Self.makeRandomNoiseImage(width: 1600, height: 1200, includeAlpha: true)
        let pngData = try Self.encodePNG(sourceImage)
        XCTAssertGreaterThan(pngData.count, ImageBudgetCompressor.defaultMaxBytes)

        let compressed = try ImageBudgetCompressor.compressToBudget(imageData: pngData)

        XCTAssertEqual(compressed.mediaType, "image/jpeg")
        XCTAssertLessThanOrEqual(compressed.data.count, ImageBudgetCompressor.defaultMaxBytes)
        let decodedSource = try XCTUnwrap(CGImageSourceCreateWithData(compressed.data as CFData, nil))
        let decoded = try XCTUnwrap(CGImageSourceCreateImageAtIndex(decodedSource, 0, nil))
        XCTAssertEqual(decoded.width, compressed.width)
        XCTAssertEqual(decoded.height, compressed.height)
    }

    func testEXIFOrientationIsBakedIntoUprightPixels() throws {
        // Create a landscape 400x200 raw pixel buffer tagged with EXIF Orientation 6 (90 deg CW).
        let landscapeRaw = try Self.makeRandomNoiseImage(width: 400, height: 200)
        let orientedJPEG = try Self.encodeJPEG(landscapeRaw, orientation: 6)

        let compressed = try ImageBudgetCompressor.compressToBudget(imageData: orientedJPEG)

        // Baking EXIF Orientation 6 swaps width and height to portrait 200x400.
        XCTAssertEqual(compressed.width, 200)
        XCTAssertEqual(compressed.height, 400)
        let decodedSource = try XCTUnwrap(CGImageSourceCreateWithData(compressed.data as CFData, nil))
        let decoded = try XCTUnwrap(CGImageSourceCreateImageAtIndex(decodedSource, 0, nil))
        XCTAssertEqual(decoded.width, 200)
        XCTAssertEqual(decoded.height, 400)
    }

    func testDisplayP3AndCMYKSmallImagesAreNormalizedTo8BitSRGB() throws {
        let displayP3Space = try XCTUnwrap(CGColorSpace(name: CGColorSpace.displayP3))
        let smallP3 = try Self.makeRandomNoiseImage(width: 320, height: 240, colorSpace: displayP3Space)
        let p3Result = try ImageBudgetCompressor.compressToBudget(cgImage: smallP3)

        let p3Source = try XCTUnwrap(CGImageSourceCreateWithData(p3Result.data as CFData, nil))
        let p3Decoded = try XCTUnwrap(CGImageSourceCreateImageAtIndex(p3Source, 0, nil))
        XCTAssertEqual(p3Decoded.bitsPerComponent, 8)
        XCTAssertEqual(p3Decoded.colorSpace?.name, CGColorSpace.sRGB)

        let smallCMYK = try Self.makeCMYKImage(width: 300, height: 200)
        let cmykResult = try ImageBudgetCompressor.compressToBudget(cgImage: smallCMYK)

        let cmykSource = try XCTUnwrap(CGImageSourceCreateWithData(cmykResult.data as CFData, nil))
        let cmykDecoded = try XCTUnwrap(CGImageSourceCreateImageAtIndex(cmykSource, 0, nil))
        XCTAssertEqual(cmykDecoded.bitsPerComponent, 8)
        XCTAssertEqual(cmykDecoded.colorSpace?.name, CGColorSpace.sRGB)
        XCTAssertEqual(cmykDecoded.width, 300)
        XCTAssertEqual(cmykDecoded.height, 200)
    }

    func testInvalidInputsThrowCompressionFailed() throws {
        XCTAssertThrowsError(try ImageBudgetCompressor.compressToBudget(imageData: Data())) { error in
            guard case ScreenCaptureError.compressionFailed = error else {
                return XCTFail("Expected compressionFailed, got \(error)")
            }
        }

        XCTAssertThrowsError(try ImageBudgetCompressor.compressToBudget(imageData: Data("not-an-image".utf8))) { error in
            guard case ScreenCaptureError.compressionFailed = error else {
                return XCTFail("Expected compressionFailed, got \(error)")
            }
        }

        let small = try Self.makeRandomNoiseImage(width: 64, height: 64)
        XCTAssertThrowsError(try ImageBudgetCompressor.compressToBudget(cgImage: small, maxBytes: 0)) { error in
            guard case ScreenCaptureError.compressionFailed = error else {
                return XCTFail("Expected compressionFailed, got \(error)")
            }
        }
    }
}
