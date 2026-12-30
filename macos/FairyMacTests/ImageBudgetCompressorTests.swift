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
        includeAlpha: Bool = false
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

        let colorSpace = CGColorSpace(name: CGColorSpace.sRGB) ?? CGColorSpaceCreateDeviceRGB()
        let alphaInfo: CGImageAlphaInfo = includeAlpha ? .premultipliedLast : .noneSkipLast
        let bitmapInfo = CGBitmapInfo(rawValue: alphaInfo.rawValue | CGBitmapInfo.byteOrder32Big.rawValue)

        let data = Data(pixels)
        guard let provider = CGDataProvider(data: data as CFData),
              let image = CGImage(
                  width: width,
                  height: height,
                  bitsPerComponent: 8,
                  bitsPerPixel: 32,
                  bytesPerRow: width * bytesPerPixel,
                  space: colorSpace,
                  bitmapInfo: bitmapInfo,
                  provider: provider,
                  decode: nil,
                  shouldInterpolate: true,
                  intent: .defaultIntent
              )
        else {
            throw XCTSkip("Failed to synthesize CGImage")
        }
        return image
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
