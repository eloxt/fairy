import AppKit
import FairyCore
import Foundation
import XCTest
@testable import Fairy

final class LanguageAndThemeTests: XCTestCase {
    private static var resourcesRootURL: URL {
        URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // FairyMacTests
            .deletingLastPathComponent() // macos
            .appendingPathComponent("FairyMac/Resources")
    }

    @MainActor
    func testLanguageCoordinatorZeroRestartHotSwitchAndBroadcast() {
        let suiteName = "com.eloxt.fairy.tests.lang.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suiteName)!
        defer { defaults.removePersistentDomain(forName: suiteName) }

        let hostBundle = Bundle(for: AppDelegate.self)
        let coordinator = LanguageCoordinator(
            defaults: defaults,
            bundle: hostBundle,
            syncSharedStore: false,
            preferredLanguagesProvider: { ["en-US"] }
        )

        var notifiedSurfaces: [LanguageCoordinator.Surface] = []
        for surface in LanguageCoordinator.Surface.allCases {
            coordinator.registerSurfaceObserver(surface) { _ in
                notifiedSurfaces.append(surface)
            }
        }

        coordinator.setPreference(.en)
        XCTAssertEqual(coordinator.resolvedBundleCode, "en")
        XCTAssertEqual(coordinator.acceptLanguageHeader, "en")
        XCTAssertEqual(coordinator.locale.identifier, "en")
        XCTAssertEqual(coordinator.revision, 1)
        XCTAssertEqual(notifiedSurfaces.count, LanguageCoordinator.Surface.allCases.count)
        let enTitle = coordinator.localized("auth.sign_in.title")
        XCTAssertEqual(enTitle, "Sign in to Fairy")
        XCTAssertFalse(FairyL10n.containsHan(enTitle))

        notifiedSurfaces.removeAll()
        coordinator.setPreference(.zhCN)
        XCTAssertEqual(coordinator.resolvedBundleCode, "zh-Hans")
        XCTAssertEqual(coordinator.acceptLanguageHeader, "zh-CN")
        XCTAssertEqual(coordinator.locale.identifier, "zh-Hans")
        XCTAssertEqual(coordinator.revision, 2)
        XCTAssertEqual(Set(notifiedSurfaces), Set(LanguageCoordinator.Surface.allCases))
        let zhTitle = coordinator.localized("auth.sign_in.title")
        XCTAssertNotEqual(zhTitle, enTitle)
        XCTAssertTrue(FairyL10n.containsHan(zhTitle))

        // Switch back to English and verify instant update with zero restart.
        coordinator.setPreference(.en)
        XCTAssertEqual(coordinator.revision, 3)
        XCTAssertEqual(coordinator.acceptLanguageHeader, "en")
        XCTAssertEqual(coordinator.localized("auth.sign_in.title"), "Sign in to Fairy")
    }

    func testLocalizableAndInfoPlistStringCatalogsHave100PercentBilingualParity() throws {
        try assertStringCatalogParity(fileName: "Localizable.xcstrings", requireAtLeastKeys: 40)
        try assertStringCatalogParity(fileName: "InfoPlist.xcstrings", requireAtLeastKeys: 2)
    }

    func testFourLayerMonochromeThemeExactHexCalibration() {
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.surfaceSidebarFallbackNS, dark: false), "#F3F3F5")
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.surfaceSidebarFallbackNS, dark: true), "#0F0F10")

        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.surfaceCanvasNS, dark: false), "#FFFFFF")
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.surfaceCanvasNS, dark: true), "#141414")

        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.surfaceInspectorNS, dark: false), "#F5F5F7")
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.surfaceInspectorNS, dark: true), "#161617")

        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.surfaceElevatedNS, dark: false), "#FFFFFF")
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.surfaceElevatedNS, dark: true), "#1F1F21")

        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.accentPrimaryNS, dark: false), "#171717")
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.accentPrimaryNS, dark: true), "#F2F2F2")
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.accentTextNS, dark: false), "#FFFFFF")
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.accentTextNS, dark: true), "#141414")

        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.semanticDangerNS, dark: false), "#DC2626")
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.semanticDangerNS, dark: true), "#FF6961")
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.semanticWarningNS, dark: false), "#D97706")
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.semanticWarningNS, dark: true), "#FBBF24")
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.semanticSuccessNS, dark: false), "#169A56")
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.semanticSuccessNS, dark: true), "#34D399")

        // Verify all 11 WCAG AA user bubble colors resolve cleanly in Light and Dark.
        for colorID in BotAvatarColorID.allCases {
            let lightHex = FairyTheme.hexString(of: FairyTheme.userBubbleBackgroundNS(for: colorID), dark: false)
            let darkHex = FairyTheme.hexString(of: FairyTheme.userBubbleBackgroundNS(for: colorID), dark: true)
            XCTAssertEqual(lightHex, UserBubblePaletteV55.token(for: colorID, mode: .light).backgroundHex)
            XCTAssertEqual(darkHex, UserBubblePaletteV55.token(for: colorID, mode: .dark).backgroundHex)
        }
    }

    private func assertStringCatalogParity(fileName: String, requireAtLeastKeys minKeys: Int) throws {
        let url = Self.resourcesRootURL.appendingPathComponent(fileName)
        let data = try Data(contentsOf: url)
        let root = try XCTUnwrap(try JSONSerialization.jsonObject(with: data) as? [String: Any])
        let strings = try XCTUnwrap(root["strings"] as? [String: [String: Any]])
        XCTAssertGreaterThanOrEqual(strings.count, minKeys, "\(fileName) has too few keys")

        for (key, entry) in strings {
            let localizations = try XCTUnwrap(entry["localizations"] as? [String: [String: Any]], "Missing localizations for \(key)")
            let enUnit = try XCTUnwrap(localizations["en"]?["stringUnit"] as? [String: Any], "Missing en localization for \(key)")
            let zhUnit = try XCTUnwrap(localizations["zh-Hans"]?["stringUnit"] as? [String: Any], "Missing zh-Hans localization for \(key)")

            let enVal = try XCTUnwrap(enUnit["value"] as? String)
            let zhVal = try XCTUnwrap(zhUnit["value"] as? String)
            XCTAssertFalse(enVal.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty, "Empty en value for \(key)")
            XCTAssertFalse(zhVal.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty, "Empty zh-Hans value for \(key)")

            if key != "language.option.zh_cn" {
                XCTAssertFalse(FairyL10n.containsHan(enVal), "Unexpected Han characters in en value for \(key): \(enVal)")
            }

            let enPlaceholders = FairyL10n.placeholders(in: enVal)
            let zhPlaceholders = FairyL10n.placeholders(in: zhVal)
            XCTAssertEqual(enPlaceholders, zhPlaceholders, "Placeholder mismatch for \(key)")
        }
    }
}
