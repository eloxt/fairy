import AppKit
import FairyCore
import Foundation
import XCTest
@testable import Fairy

final class BundleConfigTests: XCTestCase {
    private static var macosRootURL: URL {
        URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // FairyMacTests
            .deletingLastPathComponent() // macos
    }

    func testHostAppBundleMetadataAndProductIdentity() throws {
        let hostBundle = Bundle(for: AppDelegate.self)
        XCTAssertEqual(hostBundle.bundleIdentifier, "com.eloxt.fairy")
        XCTAssertEqual(hostBundle.object(forInfoDictionaryKey: "CFBundleName") as? String, "Fairy")
        XCTAssertEqual(hostBundle.object(forInfoDictionaryKey: "CFBundleDisplayName") as? String, "Fairy")
        XCTAssertEqual(hostBundle.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String, "4.0.0")
        XCTAssertEqual(hostBundle.object(forInfoDictionaryKey: "LSMinimumSystemVersion") as? String, "14.0")

        // Verify fairy:// URL scheme registration.
        let urlTypes = try XCTUnwrap(hostBundle.object(forInfoDictionaryKey: "CFBundleURLTypes") as? [[String: Any]])
        let schemes = urlTypes.flatMap { $0["CFBundleURLSchemes"] as? [String] ?? [] }
        XCTAssertTrue(schemes.contains("fairy"), "Expected fairy:// URL scheme to be registered")

        // Verify TCC usage description keys are non-empty.
        let screenCaptureDesc = try XCTUnwrap(hostBundle.object(forInfoDictionaryKey: "NSScreenCaptureUsageDescription") as? String)
        let accessibilityDesc = try XCTUnwrap(hostBundle.object(forInfoDictionaryKey: "NSAccessibilityUsageDescription") as? String)
        XCTAssertFalse(screenCaptureDesc.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
        XCTAssertFalse(accessibilityDesc.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)

        // Verify update feed Info.plist keys exist.
        XCTAssertNotNil(hostBundle.object(forInfoDictionaryKey: "UPDATE_FEED_BASE_URL"))
        XCTAssertNotNil(hostBundle.object(forInfoDictionaryKey: "UPDATE_CHANNEL"))
        XCTAssertNotNil(hostBundle.object(forInfoDictionaryKey: "UPDATE_ED25519_PUBKEY"))
    }

    func testEntitlementsAreMinimalAndNonSandboxed() throws {
        let entitlementsURL = Self.macosRootURL
            .appendingPathComponent("FairyMac/Resources/FairyMac.entitlements")
        let data = try Data(contentsOf: entitlementsURL)
        let plist = try XCTUnwrap(
            try PropertyListSerialization.propertyList(from: data, format: nil) as? [String: Any]
        )

        XCTAssertEqual(plist["com.apple.security.app-sandbox"] as? Bool, false)
        XCTAssertEqual(plist["com.apple.security.network.client"] as? Bool, true)
        XCTAssertEqual(
            Set(plist.keys),
            ["com.apple.security.app-sandbox", "com.apple.security.network.client"],
            "Entitlements must contain strictly app-sandbox=false and network.client=true with zero extra relaxations"
        )
    }

    func testAppIconAndMenubarTemplateAssetsExist() throws {
        let assetsURL = Self.macosRootURL.appendingPathComponent("FairyMac/Resources/Assets.xcassets")
        let expectedIconSizes = [16, 32, 64, 128, 256, 512, 1024]
        for size in expectedIconSizes {
            let pngURL = assetsURL.appendingPathComponent("AppIcon.appiconset/icon_\(size).png")
            XCTAssertTrue(FileManager.default.fileExists(atPath: pngURL.path), "Missing AppIcon size \(size)")
            let image = try XCTUnwrap(NSImage(contentsOf: pngURL))
            let rep = try XCTUnwrap(image.representations.first)
            XCTAssertEqual(rep.pixelsWide, size)
            XCTAssertEqual(rep.pixelsHigh, size)
        }

        let menubar1xURL = assetsURL.appendingPathComponent("MenubarTemplateIcon.imageset/menubar-template.png")
        let menubar1xImage = try XCTUnwrap(NSImage(contentsOf: menubar1xURL))
        let menubar1xRep = try XCTUnwrap(menubar1xImage.representations.first)
        XCTAssertEqual(menubar1xRep.pixelsWide, 16)
        XCTAssertEqual(menubar1xRep.pixelsHigh, 16)

        let menubar2xURL = assetsURL.appendingPathComponent("MenubarTemplateIcon.imageset/menubar-template@2x.png")
        let menubarImage = try XCTUnwrap(NSImage(contentsOf: menubar2xURL))
        let menubarRep = try XCTUnwrap(menubarImage.representations.first)
        XCTAssertEqual(menubarRep.pixelsWide, 32)
        XCTAssertEqual(menubarRep.pixelsHigh, 32)

        let menubarContentsURL = assetsURL.appendingPathComponent("MenubarTemplateIcon.imageset/Contents.json")
        let contentsData = try Data(contentsOf: menubarContentsURL)
        let contentsJSON = try XCTUnwrap(try JSONSerialization.jsonObject(with: contentsData) as? [String: Any])
        let props = try XCTUnwrap(contentsJSON["properties"] as? [String: Any])
        XCTAssertEqual(props["template-rendering-intent"] as? String, "template")
    }

    func testSwiftSourcesHaveZeroUIKitImportsAndZeroHardcodedHanText() throws {
        let sourcesRoot = Self.macosRootURL.appendingPathComponent("FairyMac")
        let enumerator = try XCTUnwrap(FileManager.default.enumerator(at: sourcesRoot, includingPropertiesForKeys: nil))

        var swiftFileCount = 0
        for case let fileURL as URL in enumerator where fileURL.pathExtension == "swift" {
            swiftFileCount += 1
            let content = try String(contentsOf: fileURL, encoding: .utf8)

            // Assert zero UIKit imports anywhere under macos/FairyMac.
            for line in content.split(separator: "\n", omittingEmptySubsequences: false) {
                let trimmed = line.trimmingCharacters(in: .whitespaces)
                XCTAssertFalse(
                    trimmed == "import UIKit" || trimmed.hasPrefix("import UIKit "),
                    "Forbidden UIKit import found in \(fileURL.lastPathComponent)"
                )
            }

            // Assert zero hardcoded Han (Chinese) characters in Swift source code.
            XCTAssertFalse(
                FairyL10n.containsHan(content),
                "Hardcoded Chinese UI text found in \(fileURL.lastPathComponent); all UI copy must use Localizable.xcstrings"
            )
        }

        XCTAssertGreaterThanOrEqual(swiftFileCount, 10, "Expected FairyMac Swift source files to be scanned")
    }
}
