import CoreGraphics
import ImageIO
import XCTest

final class AppIconAssetTests: XCTestCase {
    /// Resolves AppIcon PNGs from the test bundle resources first (sandbox-safe on CI & devices — P1-12),
    /// falling back to the repository source path when running directly from source tree.
    private func iconURL(named filename: String) -> URL {
        let stem = (filename as NSString).deletingPathExtension
        let ext = (filename as NSString).pathExtension
        if let bundled = Bundle(for: AppIconAssetTests.self).url(forResource: stem, withExtension: ext) {
            return bundled
        }
        let sourceURL = URL(fileURLWithPath: #filePath)
        let iosRoot = sourceURL
            .deletingLastPathComponent() // FairyTests
            .deletingLastPathComponent() // ios
        return iosRoot
            .appendingPathComponent("FairyApp/Resources/Assets.xcassets/AppIcon.appiconset")
            .appendingPathComponent(filename)
    }

    private func loadCGImage(named filename: String) throws -> CGImage {
        let url = iconURL(named: filename)
        XCTAssertTrue(FileManager.default.fileExists(atPath: url.path), "Missing icon asset at \(url.path)")
        guard let source = CGImageSourceCreateWithURL(url as CFURL, nil),
              let image = CGImageSourceCreateImageAtIndex(source, 0, nil) else {
            throw NSError(domain: "AppIconAssetTests", code: 1, userInfo: [NSLocalizedDescriptionKey: "Failed to decode \(filename)"])
        }
        return image
    }

    private func hasAlphaChannel(_ image: CGImage) -> Bool {
        switch image.alphaInfo {
        case .first, .last, .premultipliedFirst, .premultipliedLast, .alphaOnly:
            return true
        case .none, .noneSkipFirst, .noneSkipLast:
            return false
        @unknown default:
            return false
        }
    }

    private func pixelAlpha(in image: CGImage, x: Int, y: Int) -> UInt8 {
        var pixel: [UInt8] = [0, 0, 0, 0]
        let colorSpace = CGColorSpaceCreateDeviceRGB()
        guard let ctx = CGContext(
            data: &pixel,
            width: 1,
            height: 1,
            bitsPerComponent: 8,
            bytesPerRow: 4,
            space: colorSpace,
            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
        ) else {
            return 255
        }
        ctx.draw(image, in: CGRect(x: -CGFloat(x), y: -CGFloat(image.height - 1 - y), width: CGFloat(image.width), height: CGFloat(image.height)))
        return pixel[3]
    }

    func testStandardAndDarkIconsAre1024OpaqueAndTintedHasTransparentCutouts() throws {
        let standard = try loadCGImage(named: "AppIcon-Standard.png")
        XCTAssertEqual(standard.width, 1024)
        XCTAssertEqual(standard.height, 1024)
        XCTAssertFalse(hasAlphaChannel(standard), "Standard iOS AppIcon must not contain an alpha channel")

        let dark = try loadCGImage(named: "AppIcon-Dark.png")
        XCTAssertEqual(dark.width, 1024)
        XCTAssertEqual(dark.height, 1024)
        XCTAssertFalse(hasAlphaChannel(dark), "Dark iOS AppIcon must not contain an alpha channel")

        let tinted = try loadCGImage(named: "AppIcon-Tinted.png")
        XCTAssertEqual(tinted.width, 1024)
        XCTAssertEqual(tinted.height, 1024)
        XCTAssertTrue(hasAlphaChannel(tinted), "Tinted iOS 18 AppIcon must contain an alpha channel")

        // Corner background must be fully transparent.
        XCTAssertEqual(pixelAlpha(in: tinted, x: 4, y: 4), 0, "Tinted background corner should be transparent")

        // Center of the clover (between eyes) should be opaque.
        XCTAssertGreaterThan(pixelAlpha(in: tinted, x: 512, y: 512), 200, "Tinted clover body should be opaque")

        // Eye centers (±58px from 512, y ≈ 512) must be carved out (transparent).
        XCTAssertEqual(pixelAlpha(in: tinted, x: 512 - 58, y: 512), 0, "Tinted left eye should be carved transparent")
        XCTAssertEqual(pixelAlpha(in: tinted, x: 512 + 58, y: 512), 0, "Tinted right eye should be carved transparent")
    }
}
