import AppKit
import FairyCore
import Foundation
import SwiftUI
import XCTest
@testable import Fairy

/// FairyMac V4.2.2 (Apple HIG V2.2 · Craft Polish) regression test suite.
/// Guards all architectural, visual, accessibility, layout, and bilingual L10n invariants
/// introduced across Batch 1, Batch 2, and Batch 3.
final class V422CraftPolishTests: XCTestCase {
    @MainActor
    private final class ActiveKeyTestWindow: NSWindow {
        override var isKeyWindow: Bool { true }
        override var canBecomeKey: Bool { true }
    }

    private final class StubHTTPTransport: HTTPTransport, @unchecked Sendable {
        func send(_ request: HTTPRequest) async throws -> HTTPResponse {
            HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }

        func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
            HTTPResponse(statusCode: 200, body: Data())
        }

        func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
            HTTPStreamResponse(statusCode: 200, headers: [:], chunks: AsyncThrowingStream { $0.finish() })
        }
    }

    private var fairyMacSourceRoot: URL {
        URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // FairyMacTests
            .deletingLastPathComponent() // macos
            .appendingPathComponent("FairyMac", isDirectory: true)
    }

    @MainActor
    private func makeSession(language: FairyLanguagePreference = .en) -> (AppSessionController, UserDefaults, String) {
        let suite = "com.eloxt.fairy.tests.v422.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        let l10n = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        l10n.setPreference(language)
        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: l10n,
            transport: StubHTTPTransport(),
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        return (session, defaults, suite)
    }

    private func enumerateSwiftSourceFiles(excludingMarkdown: Bool = true) throws -> [URL] {
        let fm = FileManager.default
        guard let enumerator = fm.enumerator(
            at: fairyMacSourceRoot,
            includingPropertiesForKeys: [.isRegularFileKey],
            options: [.skipsHiddenFiles]
        ) else {
            return []
        }
        var results: [URL] = []
        for case let url as URL in enumerator {
            guard url.pathExtension == "swift" else { continue }
            if excludingMarkdown && url.path.contains("/Chat/Markdown/") {
                continue
            }
            results.append(url)
        }
        return results
    }

    private static func containsHanCharacter(_ text: String) -> Bool {
        text.unicodeScalars.contains { scalar in
            (0x4E00...0x9FFF).contains(scalar.value)
                || (0x3400...0x4DBF).contains(scalar.value)
                || (0xF900...0xFAFF).contains(scalar.value)
        }
    }

    // MARK: - 1. 0.5pt Hairline Unification & Zero Hardcoded 1pt Borders

    func test01_HairlineTokenIsHalfPointAndZeroHardcoded1ptBorders() throws {
        XCTAssertEqual(FairyTheme.hairlineWidth, 0.5, accuracy: 0.0001)

        let files = try enumerateSwiftSourceFiles(excludingMarkdown: true)
        XCTAssertGreaterThan(files.count, 20)

        let regex = try NSRegularExpression(pattern: #"lineWidth:\s*1(\.0)?\b"#)
        var violations: [String] = []
        for url in files {
            let content = try String(contentsOf: url, encoding: .utf8)
            let range = NSRange(content.startIndex..<content.endIndex, in: content)
            if regex.firstMatch(in: content, options: [], range: range) != nil {
                violations.append(url.lastPathComponent)
            }
        }
        XCTAssertTrue(
            violations.isEmpty,
            "Found hardcoded 1pt borders instead of FairyTheme.hairlineWidth: \(violations.joined(separator: ", "))"
        )
    }

    // MARK: - 2. 100% Grouped Form Surface Adoption & Active inkFillPressed Usage

    func test02_AllGroupedFormsUseUnifiedSurfaceAndInkFillPressedIsActive() throws {
        let files = try enumerateSwiftSourceFiles(excludingMarkdown: true)
        var groupedFormCount = 0
        var missingSurfaceFiles: [String] = []
        var inkFillPressedUsageFiles = Set<String>()

        for url in files {
            let content = try String(contentsOf: url, encoding: .utf8)
            let lines = content.components(separatedBy: .newlines)

            if content.contains("inkFillPressed") && url.lastPathComponent != "FairyTheme.swift" {
                inkFillPressedUsageFiles.insert(url.lastPathComponent)
            }

            for (idx, line) in lines.enumerated() where line.contains(".formStyle(.grouped)") {
                groupedFormCount += 1
                let lookaheadEnd = min(lines.count - 1, idx + 4)
                let windowText = lines[idx...lookaheadEnd].joined(separator: "\n")
                let hasUnifiedSurface = windowText.contains("fairySettingsGroupedSurface")
                    || windowText.contains("fairyInspectorGroupedSurface")
                    || windowText.contains("fairyGroupedFormSurface")
                if !hasUnifiedSurface {
                    missingSurfaceFiles.append("\(url.lastPathComponent):\(idx + 1)")
                }
            }
        }

        XCTAssertGreaterThanOrEqual(groupedFormCount, 12, "Expected at least 12 grouped Form surfaces across FairyMac")
        XCTAssertTrue(
            missingSurfaceFiles.isEmpty,
            "Grouped forms missing unified FairyTheme card surface: \(missingSurfaceFiles.joined(separator: ", "))"
        )
        XCTAssertGreaterThanOrEqual(
            inkFillPressedUsageFiles.count,
            4,
            "Expected inkFillPressed / inkFillPressedNS to be actively used across UI modules, found: \(inkFillPressedUsageFiles)"
        )
    }

    // MARK: - 3. Pure Neutral Gray R=G=B Invariant & Zero System Blue Pixels (Segmented Control + Chart Palette)

    @MainActor
    func test03_PureNeutralGraysAndZeroSystemBlueInSegmentedControlAndChartPalette() throws {
        let appearances: [(String, NSAppearance.Name)] = [
            ("Light", .aqua),
            ("Dark", .darkAqua),
        ]

        // 3a. Verify every non-semantic gray token satisfies R == G == B in both Light & Dark.
        for (modeName, appName) in appearances {
            let appearance = try XCTUnwrap(NSAppearance(named: appName))
            appearance.performAsCurrentDrawingAppearance {
                for (tokenName, nsColor) in FairyTheme.allPureNeutralGrayTokensForTesting {
                    guard let srgb = nsColor.usingColorSpace(.sRGB) else {
                        XCTFail("\(modeName) token \(tokenName) failed sRGB conversion")
                        continue
                    }
                    XCTAssertEqual(srgb.redComponent, srgb.greenComponent, accuracy: 0.002, "\(modeName) \(tokenName) R!=G")
                    XCTAssertEqual(srgb.greenComponent, srgb.blueComponent, accuracy: 0.002, "\(modeName) \(tokenName) G!=B")
                }

                // 3b. Verify UIChartCardView palette emits 0 system-blue tones across all tones & fallbacks.
                let allTones: [ChartSemanticTone?] = [nil, .emerald, .cobalt, .amber, .violet, .cyan, .rose]
                for (idx, tone) in allTones.enumerated() {
                    let color = UIChartCardView.color(for: tone, fallbackIndex: idx)
                    let nsColor = NSColor(color)
                    guard let srgb = nsColor.usingColorSpace(.sRGB) else {
                        XCTFail("\(modeName) chart color \(String(describing: tone)) failed sRGB conversion")
                        continue
                    }
                    let isSystemBlue = srgb.blueComponent > 0.65
                        && (srgb.blueComponent - srgb.redComponent) > 0.28
                        && (srgb.blueComponent - srgb.greenComponent) > 0.12
                    XCTAssertFalse(
                        isSystemBlue,
                        "\(modeName) chart color \(String(describing: tone)) leaked system blue: rgba=(\(srgb.redComponent), \(srgb.greenComponent), \(srgb.blueComponent))"
                    )
                }
            }
        }

        // 3c. Render FairyAdaptiveGlassSegmentedControl in Light & Dark and assert 0 system-blue pixels.
        for (modeName, appName) in appearances {
            let appearance = try XCTUnwrap(NSAppearance(named: appName))
            let host = NSHostingView(
                rootView: FairyAdaptiveGlassSegmentedControl(
                    segments: [
                        .init(value: 0, title: "Memory"),
                        .init(value: 1, title: "Reminders"),
                        .init(value: 2, title: "Settings"),
                    ],
                    selection: .constant(0)
                )
                .padding(12)
                .frame(width: 280, height: 56)
                .background(FairyTheme.surfaceInspector)
                .fairyNativeAccentGuard()
            )
            host.appearance = appearance

            let window = ActiveKeyTestWindow(
                contentRect: NSRect(x: -2400, y: 200, width: 280, height: 56),
                styleMask: [.titled],
                backing: .buffered,
                defer: false
            )
            window.isReleasedWhenClosed = false
            window.appearance = appearance
            window.contentView = host
            window.orderBack(nil)
            RunLoop.main.run(until: Date().addingTimeInterval(0.05))
            host.layoutSubtreeIfNeeded()

            let bitmap = try XCTUnwrap(host.bitmapImageRepForCachingDisplay(in: host.bounds))
            host.cacheDisplay(in: host.bounds, to: bitmap)
            var bluePixelCount = 0
            for y in stride(from: 0, to: bitmap.pixelsHigh, by: 2) {
                for x in stride(from: 0, to: bitmap.pixelsWide, by: 2) {
                    guard let c = bitmap.colorAt(x: x, y: y)?.usingColorSpace(.sRGB) else { continue }
                    if c.blueComponent > 0.65
                        && (c.blueComponent - c.redComponent) > 0.25
                        && (c.blueComponent - c.greenComponent) > 0.12
                    {
                        bluePixelCount += 1
                    }
                }
            }
            window.close()
            XCTAssertEqual(bluePixelCount, 0, "\(modeName) FairyAdaptiveGlassSegmentedControl leaked \(bluePixelCount) blue pixels")
        }
    }

    // MARK: - 4. Usage Bar 0% Width Strictly 0pt

    func test04_UsageBarFillWidthZeroAtZeroPercentAndClampedPositive() {
        XCTAssertEqual(UsageSettingsView.barFillWidth(forShareRatio: 0.0, trackWidth: 200), 0, accuracy: 0.0001)
        XCTAssertEqual(UsageSettingsView.barFillWidth(forShareRatio: -0.1, trackWidth: 200), 0, accuracy: 0.0001)
        XCTAssertEqual(UsageSettingsView.barFillWidth(forShareRatio: 0.5, trackWidth: 0), 0, accuracy: 0.0001)
        XCTAssertEqual(UsageSettingsView.barFillWidth(forShareRatio: 0.001, trackWidth: 200), 2.0, accuracy: 0.0001)
        XCTAssertEqual(UsageSettingsView.barFillWidth(forShareRatio: 0.5, trackWidth: 200), 100.0, accuracy: 0.0001)
        XCTAssertEqual(UsageSettingsView.barFillWidth(forShareRatio: 1.4, trackWidth: 200), 200.0, accuracy: 0.0001)
    }

    // MARK: - 5. Popout Inspector Minimum Width Floor >= 260pt

    func test05_PopoutInspectorMinimumWidthFloorAtLeast260pt() {
        for windowWidth in [CGFloat(520), 540, 580, 620, 760, 960] {
            let resolved = PopoutInspectorLayoutModel.resolvedInlineInspectorWidth(forWindowWidth: windowWidth)
            XCTAssertGreaterThanOrEqual(resolved, 260, "Popout inspector width must be >= 260pt at windowWidth=\(windowWidth)")
            XCTAssertLessThanOrEqual(resolved, 300, "Popout inspector width must be <= 300pt at windowWidth=\(windowWidth)")
        }
    }

    // MARK: - 6. Settings Dynamic Window Height Clamped Strictly Within [340, 680]

    @MainActor
    func test06_SettingsDynamicHeightClampedWithin340To680() throws {
        XCTAssertEqual(SettingsWindowController.minContentHeight, 340)
        XCTAssertEqual(SettingsWindowController.maxContentHeight, 680)

        let (session, defaults, suite) = makeSession(language: .en)
        defer { defaults.removePersistentDomain(forName: suite) }

        let shortcuts = ShortcutCoordinator(defaults: defaults)
        let perms = LocalPermissionsStore(userID: "u-v422-set", defaults: defaults)
        let settingsWC = SettingsWindowController(
            session: session,
            shortcutCoordinator: shortcuts,
            permissionsStore: perms
        )
        settingsWC.screenVisibleFrameOverrideForTesting = CGRect(x: 0, y: 0, width: 1440, height: 900)
        let win = try XCTUnwrap(settingsWC.window)
        win.orderBack(nil)
        defer { settingsWC.closeWindow() }

        for tab in SettingsTab.allCases {
            settingsWC.selectTab(tab, animated: false)
            RunLoop.main.run(until: Date().addingTimeInterval(0.06))
            let contentH = win.contentRect(forFrameRect: win.frame).height
            XCTAssertGreaterThanOrEqual(contentH, 340, "Tab \(tab.rawValue) height \(contentH) fell below 340pt floor")
            XCTAssertLessThanOrEqual(contentH, 680, "Tab \(tab.rawValue) height \(contentH) exceeded 680pt cap")
        }
    }

    // MARK: - 7. Empty Conversation Welcome Anchor Visibility

    @MainActor
    func test07_EmptyConversationWelcomeVisibilityTracksMessagesAndInitialLoad() {
        let (session, defaults, suite) = makeSession(language: .en)
        defer { defaults.removePersistentDomain(forName: suite) }

        let workspace = WorkspaceStore(session: session, defaults: defaults)
        let now = Date()
        let bot = BotDTO(id: "bot-welcome", userID: "u-1", name: "Fairy", isDefault: true, createdAt: now, updatedAt: now)
        workspace.seedForPreviewOrTest(bots: [bot], selectedBotID: bot.id)

        let thread = workspace.threadStore.state(for: bot.id)
        thread.hasLoadedInitial = false
        thread.bumpVersion()

        let pane = ChatSplitPaneController(session: session, workspaceStore: workspace, fixedBotID: bot.id)
        pane.loadView()
        pane.view.frame = NSRect(x: 0, y: 0, width: 640, height: 700)
        pane.view.layoutSubtreeIfNeeded()

        // Before initial load completes -> hidden.
        XCTAssertFalse(pane.isEmptyWelcomeVisibleForTesting)

        // Initial load completes with 0 messages -> visible.
        thread.hasLoadedInitial = true
        thread.bumpVersion()
        RunLoop.main.run(until: Date().addingTimeInterval(0.05))
        XCTAssertTrue(pane.isEmptyWelcomeVisibleForTesting)

        // First message arrives -> hidden automatically.
        let msg = MessageDTO(
            id: "msg-1",
            botID: bot.id,
            userID: "u-1",
            seq: 1,
            role: .user,
            content: "Hello",
            status: .completed,
            createdAt: now,
            updatedAt: now
        )
        thread.ledger.applySyncedMessage(msg)
        thread.bumpVersion()
        RunLoop.main.run(until: Date().addingTimeInterval(0.05))
        XCTAssertFalse(pane.isEmptyWelcomeVisibleForTesting)
    }

    // MARK: - 8. Spotlight Shortcut Hints, QuickChat 11-Color User Bubble Alignment & Reduce Transparency Fallback

    @MainActor
    func test08_SpotlightShortcutHintsQuickChatPaletteAndReduceTransparencyFallback() {
        XCTAssertEqual(SpotlightQuickActionKind.newAssistant.shortcutHint, "⌘N")
        XCTAssertEqual(SpotlightQuickActionKind.openSettings.shortcutHint, "⌘,")

        // QuickChat user bubble palette matches main chat's 11-color FairyTheme user bubble tokens.
        for colorID in BotAvatarColorID.allCases {
            let palette = QuickChatContentView.userBubblePalette(for: colorID)
            XCTAssertEqual(
                NSColor(palette.background).usingColorSpace(.sRGB),
                FairyTheme.userBubbleBackgroundNS(for: colorID).usingColorSpace(.sRGB),
                "QuickChat user bubble background mismatch for \(colorID.rawValue)"
            )
            XCTAssertEqual(
                NSColor(palette.foreground).usingColorSpace(.sRGB),
                FairyTheme.userBubbleForegroundNS(for: colorID).usingColorSpace(.sRGB),
                "QuickChat user bubble foreground mismatch for \(colorID.rawValue)"
            )
        }

        // QuickChatGlassContainerView applies 0.5pt fallback border under Reduce Transparency.
        let glassContainer = QuickChatGlassContainerView(frame: NSRect(x: 0, y: 0, width: 600, height: 116))
        glassContainer.refreshMaterialAndBorder(reduceTransparencyOverride: true)
        XCTAssertTrue(glassContainer.isUsingSolidFallback)
        XCTAssertEqual(glassContainer.layer?.borderWidth ?? -1, FairyTheme.hairlineWidth, accuracy: 0.001)
    }

    // MARK: - 9. Bilingual L10n Completeness & Zero CJK Leakage in English

    @MainActor
    func test09_V422BilingualL10nKeysPresentAndZeroEnglishCJKLeakage() throws {
        let newKeys = [
            "chat.empty.subtitle",
            "connections.mcp.more_actions",
            "settings.account.password_length_error",
            "settings.account.password_mismatch_error",
            "settings.account.sessions_note",
            "settings.permissions.confirm_high_risk_footnote",
            "settings.permissions.mode_footnote",
            "settings.permissions.reveal_in_finder",
        ]

        let xcstringsURL = fairyMacSourceRoot.appendingPathComponent("Resources/Localizable.xcstrings")
        let data = try Data(contentsOf: xcstringsURL)
        let root = try XCTUnwrap(try JSONSerialization.jsonObject(with: data) as? [String: Any])
        let strings = try XCTUnwrap(root["strings"] as? [String: Any])

        for key in newKeys {
            let entry = try XCTUnwrap(strings[key] as? [String: Any], "Missing L10n key: \(key)")
            let locs = try XCTUnwrap(entry["localizations"] as? [String: Any], "Missing localizations for \(key)")

            let enVal = ((locs["en"] as? [String: Any])?["stringUnit"] as? [String: Any])?["value"] as? String
            let zhVal = ((locs["zh-Hans"] as? [String: Any])?["stringUnit"] as? [String: Any])?["value"] as? String

            let enUnwrapped = try XCTUnwrap(enVal, "Missing en value for \(key)")
            let zhUnwrapped = try XCTUnwrap(zhVal, "Missing zh-Hans value for \(key)")
            XCTAssertFalse(enUnwrapped.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty, "Empty en value for \(key)")
            XCTAssertFalse(zhUnwrapped.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty, "Empty zh-Hans value for \(key)")
            XCTAssertFalse(Self.containsHanCharacter(enUnwrapped), "CJK leaked in en for \(key): \(enUnwrapped)")
            XCTAssertTrue(Self.containsHanCharacter(zhUnwrapped), "Expected Chinese characters in zh-Hans for \(key): \(zhUnwrapped)")
        }

        // Verify zero CJK leakage across ALL English strings in Localizable.xcstrings (excluding intentional native language name "中文").
        var enCJKLeaks: [String] = []
        for (key, value) in strings {
            guard let entry = value as? [String: Any],
                  let locs = entry["localizations"] as? [String: Any],
                  let enVal = ((locs["en"] as? [String: Any])?["stringUnit"] as? [String: Any])?["value"] as? String
            else { continue }
            if key == "language.option.zh_cn" { continue }
            if Self.containsHanCharacter(enVal) {
                enCJKLeaks.append("\(key)=\(enVal)")
            }
        }
        XCTAssertTrue(enCJKLeaks.isEmpty, "Found CJK characters in English strings: \(enCJKLeaks.joined(separator: "; "))")
    }

    // MARK: - 10. R2 Regression: Settings Dynamic Height Shrinks Cleanly & Never Creeps

    @MainActor
    func test10_SettingsDynamicHeightShrinksFromTallTabAndDoesNotRatchetOrCreep() throws {
        let (session, defaults, suite) = makeSession(language: .en)
        defer { defaults.removePersistentDomain(forName: suite) }

        let shortcuts = ShortcutCoordinator(defaults: defaults)
        let perms = LocalPermissionsStore(userID: "u-v422-r2-set", defaults: defaults)
        let settingsWC = SettingsWindowController(
            session: session,
            shortcutCoordinator: shortcuts,
            permissionsStore: perms
        )
        settingsWC.screenVisibleFrameOverrideForTesting = CGRect(x: 0, y: 0, width: 1440, height: 900)
        let win = try XCTUnwrap(settingsWC.window)
        settingsWC.prepareForPresentation(initialTab: .permissions)
        win.orderBack(nil)
        defer { settingsWC.closeWindow() }

        RunLoop.main.run(until: Date().addingTimeInterval(0.08))
        let permissionsHeight = win.contentRect(forFrameRect: win.frame).height
        XCTAssertGreaterThanOrEqual(permissionsHeight, 560, "Permissions tab should be tall")
        XCTAssertLessThanOrEqual(permissionsHeight, SettingsWindowController.maxContentHeight)

        // Switching from tall Permissions tab back to short Usage tab must shrink cleanly (no upward ratchet).
        settingsWC.selectTab(.usage, animated: false)
        RunLoop.main.run(until: Date().addingTimeInterval(0.08))
        let usageHeightAfterPermissions = win.contentRect(forFrameRect: win.frame).height
        XCTAssertLessThan(
            usageHeightAfterPermissions,
            permissionsHeight - 80,
            "Usage tab height (\(usageHeightAfterPermissions)) failed to shrink after Permissions (\(permissionsHeight))"
        )
        XCTAssertGreaterThanOrEqual(usageHeightAfterPermissions, SettingsWindowController.minContentHeight)

        // Repeatedly cycling between short tabs must stay stable with zero upward creep.
        var generalHeights: [CGFloat] = []
        var usageHeights: [CGFloat] = []
        for _ in 0..<5 {
            settingsWC.selectTab(.general, animated: false)
            RunLoop.main.run(until: Date().addingTimeInterval(0.08))
            generalHeights.append(win.contentRect(forFrameRect: win.frame).height)

            settingsWC.selectTab(.usage, animated: false)
            RunLoop.main.run(until: Date().addingTimeInterval(0.08))
            usageHeights.append(win.contentRect(forFrameRect: win.frame).height)
        }

        let generalSpread = (generalHeights.max() ?? 0) - (generalHeights.min() ?? 0)
        let usageSpread = (usageHeights.max() ?? 0) - (usageHeights.min() ?? 0)
        XCTAssertLessThanOrEqual(generalSpread, 2.0, "General tab height crept across switches: \(generalHeights)")
        XCTAssertLessThanOrEqual(usageSpread, 2.0, "Usage tab height crept across switches: \(usageHeights)")
    }

    // MARK: - 11. R2 Regression: 260pt Inspector Segmented Control Fits English "Reminders" Without Truncation

    @MainActor
    func test11_InspectorSegmentedControl260ptFitsEnglishRemindersWithoutTruncation() {
        let inspectorMinWidth: CGFloat = 260
        let outerHorizontalPadding: CGFloat = 12 * 2
        let trackPadding: CGFloat = 2 * 2
        let interSegmentSpacing: CGFloat = 2 * 2
        let segmentCount: CGFloat = 3
        let controlWidth = inspectorMinWidth - outerHorizontalPadding
        let perSegmentWidth = (controlWidth - trackPadding - interSegmentSpacing) / segmentCount
        let innerPadding = FairyAdaptiveGlassSegmentedControl<Int>.segmentHorizontalPadding(equalWidth: true) * 2
        let availableTextWidth = perSegmentWidth - innerPadding

        let font = NSFont.systemFont(ofSize: 12, weight: .medium)
        for label in ["Memory", "Reminders", "Settings"] {
            let textWidth = ceil((label as NSString).size(withAttributes: [.font: font]).width)
            XCTAssertGreaterThanOrEqual(
                availableTextWidth,
                textWidth + 2.0,
                "260pt Inspector segmented control truncated '\(label)': textWidth=\(textWidth) > available=\(availableTextWidth)"
            )
        }
    }

    // MARK: - 12. R2 Regression: FloatingBotCapsuleView Fits Standard Titles Without Premature Truncation

    @MainActor
    func test12_FloatingBotCapsuleFitsStandardTitlesWithoutPrematureTruncation() {
        let now = Date()
        let titles = ["助手测试名称", "Research Assistant", "🤖 Assistant"]
        let font = NSFont.systemFont(ofSize: 13.5, weight: .semibold)
        // Actual CapsulePillContent non-text overhead: 12+12 padding + 22 avatar + 8 spacing + 8 spacing + ~8 chevron = 70pt.
        let nonTextChromeWidth: CGFloat = 70

        for title in titles {
            let bot = BotDTO(id: "bot-\(title)", userID: "u-1", name: title, createdAt: now, updatedAt: now)
            let capsule = FloatingBotCapsuleView(frame: NSRect(x: 0, y: 0, width: 144, height: 34))
            capsule.configure(bot: bot, fallbackTitle: "Fairy")
            let resolvedWidth = capsule.intrinsicContentSize.width
            let measuredTextW = ceil((title as NSString).boundingRect(
                with: NSSize(width: 400, height: 34),
                options: [.usesLineFragmentOrigin, .usesFontLeading],
                attributes: [.font: font]
            ).width)

            XCTAssertGreaterThanOrEqual(
                resolvedWidth,
                measuredTextW + nonTextChromeWidth,
                "FloatingBotCapsuleView width (\(resolvedWidth)) too narrow for '\(title)' (text=\(measuredTextW) + chrome=\(nonTextChromeWidth))"
            )
            XCTAssertLessThanOrEqual(resolvedWidth, 320)
        }
    }

    // MARK: - 13. R2 Regression: Usage Non-Finite Guard & Stable Order-Independent Bot Color

    func test13_UsageBarFillWidthNonFiniteAndStableBotColorMapping() {
        // Non-finite inputs must cleanly return 0 instead of propagating NaN/Infinity into SwiftUI frames.
        XCTAssertEqual(UsageSettingsView.barFillWidth(forShareRatio: .nan, trackWidth: 200), 0)
        XCTAssertEqual(UsageSettingsView.barFillWidth(forShareRatio: .infinity, trackWidth: 200), 0)
        XCTAssertEqual(UsageSettingsView.barFillWidth(forShareRatio: -.infinity, trackWidth: 200), 0)
        XCTAssertEqual(UsageSettingsView.barFillWidth(forShareRatio: 0.5, trackWidth: .nan), 0)
        XCTAssertEqual(UsageSettingsView.barFillWidth(forShareRatio: 0.5, trackWidth: .infinity), 0)
        XCTAssertEqual(UsageSettingsView.barFillWidth(forShareRatio: 0.5, trackWidth: -.infinity), 0)

        // Known workspace color takes precedence over hash fallback.
        let expectedColor = BotAvatarColorID.allCases.last ?? .graphite
        XCTAssertEqual(
            UsageSettingsView.resolvedBotSwatchColorID(stableKey: "bot-alpha", knownColor: expectedColor),
            expectedColor
        )

        // Fallback hash is strictly deterministic for a given bot ID regardless of call count or list order.
        let first = UsageSettingsView.resolvedBotSwatchColorID(stableKey: "bot-stable-42", knownColor: nil)
        let second = UsageSettingsView.resolvedBotSwatchColorID(stableKey: "bot-stable-42", knownColor: nil)
        XCTAssertEqual(first, second)
    }

    // MARK: - 14. R2 Regression: BrowserHandoffBarController Exact 500x28 Panel, Native Shadow, Top Bounds

    @MainActor
    func test14_BrowserHandoffBarControllerExact500x28NativeShadowAndTopBounds() throws {
        let controller = BrowserHandoffBarController()
        let visible = NSRect(x: 0, y: 40, width: 1440, height: 860)
        controller.screenVisibleFrameOverrideForTesting = visible
        defer { controller.hide() }

        controller.show(mode: .controlling(siteHost: "example.com"))
        let panel = try XCTUnwrap(controller.panelForTesting)

        XCTAssertEqual(panel.frame.width, 500, accuracy: 0.5)
        XCTAssertEqual(panel.frame.height, 28, accuracy: 0.5)
        XCTAssertTrue(panel.hasShadow, "BrowserHandoffBar NSPanel must delegate exterior shadow to WindowServer (hasShadow == true)")
        XCTAssertLessThanOrEqual(
            panel.frame.maxY,
            visible.maxY,
            "BrowserHandoffBar top edge (\(panel.frame.maxY)) must never overlap the menu bar above visible.maxY (\(visible.maxY))"
        )
        XCTAssertEqual(panel.frame.maxY, visible.maxY - 10, accuracy: 1.0)
    }
}
