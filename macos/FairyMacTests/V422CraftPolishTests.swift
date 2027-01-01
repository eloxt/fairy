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
            "browser.settings.data_label",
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
        settingsWC.prepareForPresentation(initialTab: .account)
        win.orderBack(nil)
        defer { settingsWC.closeWindow() }

        RunLoop.main.run(until: Date().addingTimeInterval(0.08))
        let accountHeight = win.contentRect(forFrameRect: win.frame).height
        XCTAssertGreaterThanOrEqual(accountHeight, 440, "Account tab should fit its multi-section form")
        XCTAssertLessThanOrEqual(accountHeight, SettingsWindowController.maxContentHeight)

        // Switching from taller Account tab back to shorter Usage tab must shrink cleanly (no upward ratchet).
        settingsWC.selectTab(.usage, animated: false)
        RunLoop.main.run(until: Date().addingTimeInterval(0.08))
        let usageHeightAfterAccount = win.contentRect(forFrameRect: win.frame).height
        XCTAssertLessThan(
            usageHeightAfterAccount,
            accountHeight,
            "Usage tab height (\(usageHeightAfterAccount)) failed to shrink after Account (\(accountHeight))"
        )
        XCTAssertGreaterThanOrEqual(usageHeightAfterAccount, SettingsWindowController.minContentHeight)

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

    // MARK: - 15. Item 308 Regression: macOS 26+ Liquid Glass CALayer Hierarchy & Zero Active Text Occlusion

    @MainActor
    private final class SegmentedSelectionBox: ObservableObject {
        @Published var selected: Int

        init(selected: Int) {
            self.selected = selected
        }
    }

    private struct GlassSegmentedTestHarness: View {
        @ObservedObject var box: SegmentedSelectionBox
        let segments: [FairyAdaptiveGlassSegmentedControl<Int>.Segment]
        let surface: FairySegmentedControlSurface
        let equalWidth: Bool
        let controlHeight: CGFloat

        var body: some View {
            FairyAdaptiveGlassSegmentedControl(
                segments: segments,
                selection: $box.selected,
                equalWidth: equalWidth,
                controlHeight: controlHeight,
                surface: surface
            )
            .frame(width: equalWidth ? 280 : nil)
            .padding(16)
            .background(surface == .navigation ? FairyTheme.surfaceSettings : FairyTheme.surfaceSettingsCard)
            .fairyNativeAccentGuard()
        }
    }

    private static func layerClassName(_ layer: CALayer) -> String {
        String(describing: type(of: layer))
    }

    private static func collectLayers(in root: CALayer, matching predicate: (CALayer) -> Bool) -> [CALayer] {
        var result: [CALayer] = []
        if predicate(root) {
            result.append(root)
        }
        for sub in root.sublayers ?? [] {
            result.append(contentsOf: collectLayers(in: sub, matching: predicate))
        }
        return result
    }

    private static func collectDrawingLayersBeforeTarget(
        in current: CALayer,
        target: CALayer,
        foundTarget: inout Bool,
        collected: inout [CALayer]
    ) {
        if current === target {
            foundTarget = true
            return
        }
        let name = layerClassName(current)
        if name.contains("CGDrawingLayer") {
            collected.append(current)
        }
        for sub in current.sublayers ?? [] {
            collectDrawingLayersBeforeTarget(
                in: sub,
                target: target,
                foundTarget: &foundTarget,
                collected: &collected
            )
            if foundTarget { return }
        }
    }

    private static func layerHasVibrantColorMatrixFilter(_ layer: CALayer) -> Bool {
        guard let filters = layer.filters else { return false }
        return filters.contains { String(describing: $0).contains("vibrantColorMatrix") }
    }

    @MainActor
    func test15_LiquidGlassSegmentedControlCALayerHierarchyAndZeroTextOcclusion() throws {
        guard #available(macOS 26.0, *) else {
            throw XCTSkip("Liquid Glass SDFLayer hierarchy check requires macOS 26.0 or later.")
        }
        guard !FairyAccessibility.shouldReduceTransparency else {
            throw XCTSkip("Liquid Glass SDFLayer hierarchy check skipped while Reduce Transparency is enabled.")
        }

        let appearances: [(String, NSAppearance.Name)] = [
            ("Light", .aqua),
            ("Dark", .darkAqua),
        ]

        struct SurfaceScenario {
            let label: String
            let surface: FairySegmentedControlSurface
            let equalWidth: Bool
            let controlHeight: CGFloat
            let segments: [FairyAdaptiveGlassSegmentedControl<Int>.Segment]
            let initialSelection: Int
            let switchedSelection: Int
        }

        let scenarios: [SurfaceScenario] = [
            SurfaceScenario(
                label: "navigation",
                surface: .navigation,
                equalWidth: true,
                controlHeight: 28,
                segments: [
                    .init(value: 0, title: "今天"),
                    .init(value: 1, title: "本月"),
                    .init(value: 2, title: "全部"),
                ],
                initialSelection: 1,
                switchedSelection: 2
            ),
            SurfaceScenario(
                label: "card",
                surface: .card,
                equalWidth: false,
                controlHeight: 26,
                segments: [
                    .init(value: 0, title: "跟随系统"),
                    .init(value: 1, title: "浅色"),
                    .init(value: 2, title: "深色"),
                ],
                initialSelection: 0,
                switchedSelection: 2
            ),
        ]

        for scenario in scenarios {
            for (modeName, appName) in appearances {
                let appearance = try XCTUnwrap(NSAppearance(named: appName))
                let box = SegmentedSelectionBox(selected: scenario.initialSelection)
                let host = NSHostingView(
                    rootView: GlassSegmentedTestHarness(
                        box: box,
                        segments: scenario.segments,
                        surface: scenario.surface,
                        equalWidth: scenario.equalWidth,
                        controlHeight: scenario.controlHeight
                    )
                )
                host.appearance = appearance

                let window = ActiveKeyTestWindow(
                    contentRect: NSRect(x: -2400, y: 200, width: 340, height: 68),
                    styleMask: [.titled],
                    backing: .buffered,
                    defer: false
                )
                window.isReleasedWhenClosed = false
                window.appearance = appearance
                window.contentView = host
                window.orderBack(nil)
                defer { window.close() }

                var backdropRectsByPhase: [CGRect] = []
                let phases: [(String, Int)] = [
                    ("initial(\(scenario.initialSelection))", scenario.initialSelection),
                    ("switched(\(scenario.switchedSelection))", scenario.switchedSelection),
                ]

                for (phaseName, targetSel) in phases {
                    if box.selected != targetSel {
                        box.selected = targetSel
                    }
                    RunLoop.main.run(until: Date().addingTimeInterval(0.10))
                    host.layoutSubtreeIfNeeded()
                    CATransaction.flush()
                    RunLoop.main.run(until: Date().addingTimeInterval(0.06))

                    let rootLayer = try XCTUnwrap(
                        host.layer,
                        "\(scenario.label)/\(modeName)/\(phaseName): host.layer missing"
                    )

                    // 1. Locate exactly one SDFLayer created by GlassEffectContainer.
                    let sdfLayers = Self.collectLayers(in: rootLayer) { layer in
                        let name = Self.layerClassName(layer)
                        return name == "SDFLayer"
                    }
                    XCTAssertEqual(
                        sdfLayers.count,
                        1,
                        "\(scenario.label)/\(modeName)/\(phaseName): expected exactly 1 SDFLayer inside GlassEffectContainer, found \(sdfLayers.count)"
                    )
                    let sdfLayer = try XCTUnwrap(
                        sdfLayers.first,
                        "\(scenario.label)/\(modeName)/\(phaseName): expected SDFLayer inside GlassEffectContainer"
                    )

                    // 2. SDFLayer.sublayers[0] (portal source container) must be non-empty and contain
                    //    the active segment's CGDrawingLayer with filters free of vibrantColorMatrix.
                    let sdfSublayers = try XCTUnwrap(
                        sdfLayer.sublayers,
                        "\(scenario.label)/\(modeName)/\(phaseName): SDFLayer has no sublayers"
                    )
                    XCTAssertGreaterThanOrEqual(sdfSublayers.count, 2)
                    let portalSourceContainer = sdfSublayers[0]
                    let activeDrawingLayers = Self.collectLayers(in: portalSourceContainer) { layer in
                        Self.layerClassName(layer).contains("CGDrawingLayer")
                            && layer.bounds.width > 1
                            && layer.bounds.height > 1
                    }
                    XCTAssertFalse(
                        activeDrawingLayers.isEmpty,
                        "\(scenario.label)/\(modeName)/\(phaseName): SDFLayer.sublayers[0] contains no active CGDrawingLayer (active label would be occluded by glass!)"
                    )
                    for activeTextLayer in activeDrawingLayers {
                        XCTAssertFalse(
                            Self.layerHasVibrantColorMatrixFilter(activeTextLayer),
                            "\(scenario.label)/\(modeName)/\(phaseName): active CGDrawingLayer must not apply vibrantColorMatrix"
                        )
                    }

                    // 3. Locate CABackdropLayer inside SDFLayer and assert NO CGDrawingLayer drawn before
                    //    SDFLayer overlaps the CABackdropLayer rect.
                    let backdropLayers = Self.collectLayers(in: sdfLayer) { layer in
                        Self.layerClassName(layer).contains("CABackdropLayer")
                            && layer.bounds.width > 1
                            && layer.bounds.height > 1
                    }
                    let primaryBackdrop = try XCTUnwrap(
                        backdropLayers.first,
                        "\(scenario.label)/\(modeName)/\(phaseName): expected CABackdropLayer inside SDFLayer"
                    )
                    let backdropRectInRoot = primaryBackdrop.convert(primaryBackdrop.bounds, to: rootLayer)
                    backdropRectsByPhase.append(backdropRectInRoot)

                    var foundTarget = false
                    var precedingDrawingLayers: [CALayer] = []
                    Self.collectDrawingLayersBeforeTarget(
                        in: rootLayer,
                        target: sdfLayer,
                        foundTarget: &foundTarget,
                        collected: &precedingDrawingLayers
                    )
                    XCTAssertTrue(foundTarget, "\(scenario.label)/\(modeName)/\(phaseName): SDFLayer not found in root traversal")

                    for drawingLayer in precedingDrawingLayers {
                        guard drawingLayer.bounds.width > 1, drawingLayer.bounds.height > 1 else { continue }
                        let rectInRoot = drawingLayer.convert(drawingLayer.bounds, to: rootLayer)
                        let overlap = rectInRoot.intersection(backdropRectInRoot)
                        let hasMeaningfulOverlap = !overlap.isNull && overlap.width > 0.5 && overlap.height > 0.5
                        XCTAssertFalse(
                            hasMeaningfulOverlap,
                            "\(scenario.label)/\(modeName)/\(phaseName): CGDrawingLayer \(rectInRoot) preceding SDFLayer overlaps CABackdropLayer \(backdropRectInRoot)"
                        )
                    }
                }

                // 4. Switching selection must visibly relocate the active glass backdrop capsule rightward.
                XCTAssertEqual(backdropRectsByPhase.count, 2)
                XCTAssertGreaterThan(
                    backdropRectsByPhase[1].minX,
                    backdropRectsByPhase[0].minX + 10,
                    "\(scenario.label)/\(modeName): CABackdropLayer did not move on selection switch (\(backdropRectsByPhase[0]) -> \(backdropRectsByPhase[1]))"
                )
            }
        }
    }

    // MARK: - 16. Item 308 Regression: Sitewide Segmented Control Unification, 440pt Bilingual Zero-Truncation, Neutral Pixels & Card Surface Isolation

    @MainActor
    func test16_SitewideSegmentedControlUnificationZeroTruncationNeutralPixelsAndCardSurfaceIsolation() throws {
        // 16a. Zero `.pickerStyle(.segmented)` occurrences across ALL of macos/FairyMac.
        let files = try enumerateSwiftSourceFiles(excludingMarkdown: true)
        var legacySegmentedHits: [String] = []
        var unifiedSurfaceCallSites: [String: [String]] = [:]

        for url in files {
            let content = try String(contentsOf: url, encoding: .utf8)
            for (idx, line) in content.components(separatedBy: .newlines).enumerated() {
                if line.contains(".pickerStyle(.segmented)") {
                    legacySegmentedHits.append("\(url.lastPathComponent):\(idx + 1)")
                }
            }
            if url.lastPathComponent != "FairyTheme.swift",
               content.contains("FairyAdaptiveGlassSegmentedControl(")
            {
                let matches = content.components(separatedBy: "FairyAdaptiveGlassSegmentedControl(").dropFirst()
                unifiedSurfaceCallSites[url.lastPathComponent] = matches.map { segment in
                    var depth = 1
                    var endIdx = segment.startIndex
                    while endIdx < segment.endIndex && depth > 0 {
                        let ch = segment[endIdx]
                        if ch == "(" { depth += 1 }
                        else if ch == ")" { depth -= 1 }
                        endIdx = segment.index(after: endIdx)
                    }
                    return String(segment[..<endIdx])
                }
            }
        }

        XCTAssertTrue(
            legacySegmentedHits.isEmpty,
            "Found residual .pickerStyle(.segmented) usages in FairyMac: \(legacySegmentedHits.joined(separator: ", "))"
        )

        // Verify all 7 segmented call sites across 6 files (2 navigation + 5 card) are unified.
        XCTAssertEqual(unifiedSurfaceCallSites["InspectorShellViewController.swift"]?.count, 1)
        XCTAssertEqual(unifiedSurfaceCallSites["UsageSettingsView.swift"]?.count, 1)
        XCTAssertEqual(unifiedSurfaceCallSites["GeneralSettingsView.swift"]?.count, 1)
        XCTAssertEqual(unifiedSurfaceCallSites["PermissionsSettingsView.swift"]?.count, 1)
        XCTAssertEqual(unifiedSurfaceCallSites["EmailAccountEditorSheet.swift"]?.count, 2)
        XCTAssertEqual(unifiedSurfaceCallSites["MCPServerEditorSheet.swift"]?.count, 1)
        XCTAssertTrue(unifiedSurfaceCallSites["InspectorShellViewController.swift"]?.first?.contains("surface: .navigation") == true)
        XCTAssertTrue(unifiedSurfaceCallSites["UsageSettingsView.swift"]?.first?.contains("surface: .navigation") == true)
        for cardFile in ["GeneralSettingsView.swift", "PermissionsSettingsView.swift", "EmailAccountEditorSheet.swift", "MCPServerEditorSheet.swift"] {
            let snippets = unifiedSurfaceCallSites[cardFile] ?? []
            XCTAssertFalse(snippets.isEmpty, "Missing FairyAdaptiveGlassSegmentedControl in \(cardFile)")
            for snippet in snippets {
                XCTAssertTrue(snippet.contains("surface: .card"), "Expected surface: .card in \(cardFile)")
            }
        }

        // 16b. All 5 `.card` segmented controls fit without truncation at 440pt narrow sheet width in both EN & ZH.
        let cardPaddingPerSide = FairyAdaptiveGlassSegmentedControl<Int>.segmentHorizontalPadding(equalWidth: false)
        let segmentFont = NSFont.systemFont(ofSize: 12, weight: .medium)
        let rowLabelFont = NSFont.systemFont(ofSize: 13, weight: .regular)
        let narrowSheetWidth: CGFloat = 440
        // Inside Form(.grouped) + optional DisclosureGroup in 440pt sheet: 20pt outer margins + 20pt card/disclosure insets.
        let availableRowWidth: CGFloat = narrowSheetWidth - 72

        for language in [FairyLanguagePreference.en, FairyLanguagePreference.zhCN] {
            let (session, defaults, suite) = makeSession(language: language)
            defer { defaults.removePersistentDomain(forName: suite) }
            let l10n = session.languageCoordinator

            let cardControls: [(name: String, label: String, titles: [String])] = [
                (
                    "General.Appearance",
                    l10n.localized("settings.general.appearance_title"),
                    FairyAppearancePreference.allCases.map { l10n.localized($0.localizationKey) }
                ),
                (
                    "Permissions.Mode",
                    l10n.localized("settings.permissions.mode_label"),
                    [
                        l10n.localized("settings.permissions.mode.tiered"),
                        l10n.localized("settings.permissions.mode.allow_all"),
                    ]
                ),
                (
                    "Email.IMAP_TLS",
                    l10n.localized("connections.email.imap_tls"),
                    ["TLS", "STARTTLS"]
                ),
                (
                    "Email.SMTP_TLS",
                    l10n.localized("connections.email.smtp_tls"),
                    ["TLS", "STARTTLS"]
                ),
                (
                    "MCP.AuthType",
                    l10n.localized("mcp.editor.auth_type_label"),
                    [
                        l10n.localized("mcp.auth.none"),
                        l10n.localized("mcp.auth.bearer"),
                        l10n.localized("mcp.auth.api_key"),
                    ]
                ),
            ]

            for control in cardControls {
                let labelWidth = ceil((control.label as NSString).size(withAttributes: [.font: rowLabelFont]).width)
                let segmentsTotalWidth = control.titles.reduce(CGFloat(0)) { partial, title in
                    let textW = ceil((title as NSString).size(withAttributes: [.font: segmentFont]).width)
                    return partial + textW + cardPaddingPerSide * 2
                }
                let trackOverhead: CGFloat = 4 + CGFloat(max(0, control.titles.count - 1)) * 2
                let requiredControlWidth = segmentsTotalWidth + trackOverhead
                let requiredRowWidth = labelWidth + 12 + requiredControlWidth

                XCTAssertLessThanOrEqual(
                    requiredRowWidth,
                    availableRowWidth,
                    "[\(language.rawValue)] \(control.name) exceeds 440pt narrow row budget: label(\(labelWidth)) + gap(12) + control(\(requiredControlWidth)) = \(requiredRowWidth) > \(availableRowWidth)"
                )

                // Live SwiftUI layout measurement inside a 440pt grouped Form card.
                let host = NSHostingView(
                    rootView: Form {
                        Section {
                            LabeledContent(control.label) {
                                FairyAdaptiveGlassSegmentedControl(
                                    segments: control.titles.enumerated().map { .init(value: $0.offset, title: $0.element) },
                                    selection: .constant(0),
                                    equalWidth: false,
                                    controlHeight: 26,
                                    surface: .card
                                )
                            }
                        }
                    }
                    .formStyle(.grouped)
                    .fairyInspectorGroupedSurface()
                    .frame(width: narrowSheetWidth, height: 110)
                    .fairyNativeAccentGuard()
                )
                let window = ActiveKeyTestWindow(
                    contentRect: NSRect(x: -2400, y: 200, width: narrowSheetWidth, height: 110),
                    styleMask: [.titled],
                    backing: .buffered,
                    defer: false
                )
                window.isReleasedWhenClosed = false
                window.contentView = host
                window.orderBack(nil)
                defer { window.close() }
                RunLoop.main.run(until: Date().addingTimeInterval(0.06))
                host.layoutSubtreeIfNeeded()
                CATransaction.flush()

                // Verify rendered capsule track layer fits cleanly inside the 440pt window without clipping.
                let rootLayer = try XCTUnwrap(host.layer)
                let trackLayers = Self.collectLayers(in: rootLayer) { layer in
                    type(of: layer) == CALayer.self
                        && abs(layer.frame.height - 26) <= 1.0
                        && abs(layer.cornerRadius - 13) <= 1.0
                        && layer.frame.width >= requiredControlWidth - 8
                }
                let trackLayer = try XCTUnwrap(
                    trackLayers.first,
                    "[\(language.rawValue)] \(control.name): failed to locate 26pt capsule track layer at 440pt"
                )
                let trackRectInRoot = trackLayer.convert(trackLayer.bounds, to: rootLayer)
                XCTAssertGreaterThanOrEqual(
                    trackRectInRoot.width,
                    requiredControlWidth - 4,
                    "[\(language.rawValue)] \(control.name): rendered track width \(trackRectInRoot.width) compressed below required \(requiredControlWidth)"
                )
                XCTAssertLessThanOrEqual(
                    trackRectInRoot.maxX,
                    narrowSheetWidth - 12,
                    "[\(language.rawValue)] \(control.name): rendered track maxX \(trackRectInRoot.maxX) overflowed 440pt sheet"
                )
            }
        }

        // 16c. Render `.navigation`, `.card`, and solid fallback in Light & Dark and assert 0 blue & 0 non-neutral pixels.
        let appearances: [(String, NSAppearance.Name)] = [
            ("Light", .aqua),
            ("Dark", .darkAqua),
        ]
        let renderConfigs: [(String, FairySegmentedControlSurface, Bool, CGFloat, Bool)] = [
            ("navigation-glass", .navigation, true, 28, false),
            ("card-glass", .card, false, 26, false),
            ("card-solid-fallback", .card, false, 26, true),
        ]

        for (configName, surface, equalWidth, height, forceSolid) in renderConfigs {
            for (modeName, appName) in appearances {
                let appearance = try XCTUnwrap(NSAppearance(named: appName))
                let host = NSHostingView(
                    rootView: FairyAdaptiveGlassSegmentedControl(
                        segments: [
                            .init(value: 0, title: "System"),
                            .init(value: 1, title: "Light"),
                            .init(value: 2, title: "Dark"),
                        ],
                        selection: .constant(1),
                        equalWidth: equalWidth,
                        controlHeight: height,
                        surface: surface,
                        forceSolidFallbackForTesting: forceSolid
                    )
                    .padding(14)
                    .frame(width: 280, height: 60)
                    .background(surface == .navigation ? FairyTheme.surfaceSettings : FairyTheme.surfaceSettingsCard)
                    .fairyNativeAccentGuard()
                )
                host.appearance = appearance

                let window = ActiveKeyTestWindow(
                    contentRect: NSRect(x: -2400, y: 200, width: 280, height: 60),
                    styleMask: [.titled],
                    backing: .buffered,
                    defer: false
                )
                window.isReleasedWhenClosed = false
                window.appearance = appearance
                window.contentView = host
                window.orderBack(nil)
                defer { window.close() }
                RunLoop.main.run(until: Date().addingTimeInterval(0.06))
                host.layoutSubtreeIfNeeded()

                let bitmap = try XCTUnwrap(host.bitmapImageRepForCachingDisplay(in: host.bounds))
                host.cacheDisplay(in: host.bounds, to: bitmap)
                var bluePixelCount = 0
                var nonNeutralPixelCount = 0
                for y in stride(from: 0, to: bitmap.pixelsHigh, by: 2) {
                    for x in stride(from: 0, to: bitmap.pixelsWide, by: 2) {
                        guard let c = bitmap.colorAt(x: x, y: y)?.usingColorSpace(.sRGB) else { continue }
                        let maxChroma = max(
                            abs(c.redComponent - c.greenComponent),
                            abs(c.greenComponent - c.blueComponent),
                            abs(c.redComponent - c.blueComponent)
                        )
                        if maxChroma > 0.035 {
                            nonNeutralPixelCount += 1
                        }
                        if c.blueComponent > 0.65
                            && (c.blueComponent - c.redComponent) > 0.25
                            && (c.blueComponent - c.greenComponent) > 0.12
                        {
                            bluePixelCount += 1
                        }
                    }
                }
                XCTAssertEqual(bluePixelCount, 0, "\(configName)/\(modeName) leaked \(bluePixelCount) system-blue pixels")
                XCTAssertEqual(nonNeutralPixelCount, 0, "\(configName)/\(modeName) leaked \(nonNeutralPixelCount) non-neutral pixels")
            }
        }

        // 16d. Verify FairySettingsCardSurfaceNSView paints the Form card box but NEVER overwrites the
        //      `.card` segmented control capsule track inside a 440pt grouped Form — including a full-width
        //      (`equalWidth: true`) `.card` control whose track width >= minCardWidth (locking `!isCapsulePill`).
        let cardSurfaceModes: [(label: String, equalWidth: Bool)] = [
            ("compact-card", false),
            ("full-width-card", true),
        ]
        for (cardModeLabel, isFullWidth) in cardSurfaceModes {
            for (modeName, appName) in appearances {
                let appearance = try XCTUnwrap(NSAppearance(named: appName))
                let host = NSHostingView(
                    rootView: Form {
                        Section {
                            if isFullWidth {
                                FairyAdaptiveGlassSegmentedControl(
                                    segments: [
                                        .init(value: 0, title: "TLS"),
                                        .init(value: 1, title: "STARTTLS"),
                                    ],
                                    selection: .constant(0),
                                    equalWidth: true,
                                    controlHeight: 26,
                                    surface: .card
                                )
                            } else {
                                LabeledContent("IMAP Security") {
                                    FairyAdaptiveGlassSegmentedControl(
                                        segments: [
                                            .init(value: 0, title: "TLS"),
                                            .init(value: 1, title: "STARTTLS"),
                                        ],
                                        selection: .constant(0),
                                        equalWidth: false,
                                        controlHeight: 26,
                                        surface: .card
                                    )
                                }
                            }
                        }
                    }
                    .formStyle(.grouped)
                    .fairyInspectorGroupedSurface()
                    .frame(width: narrowSheetWidth, height: 120)
                    .fairyNativeAccentGuard()
                )
                host.appearance = appearance

                let window = ActiveKeyTestWindow(
                    contentRect: NSRect(x: -2400, y: 200, width: narrowSheetWidth, height: 120),
                    styleMask: [.titled],
                    backing: .buffered,
                    defer: false
                )
                window.isReleasedWhenClosed = false
                window.appearance = appearance
                window.contentView = host
                window.orderBack(nil)
                defer { window.close() }
                RunLoop.main.run(until: Date().addingTimeInterval(0.10))
                host.layoutSubtreeIfNeeded()
                CATransaction.flush()

                var expectedCardRGB: (CGFloat, CGFloat, CGFloat, CGFloat) = (0, 0, 0, 1)
                var expectedTrackRGBA: (CGFloat, CGFloat, CGFloat, CGFloat) = (0, 0, 0, 0)
                appearance.performAsCurrentDrawingAppearance {
                    if let cardSRGB = FairyTheme.surfaceSettingsCardNS.usingColorSpace(.sRGB) {
                        expectedCardRGB = (cardSRGB.redComponent, cardSRGB.greenComponent, cardSRGB.blueComponent, cardSRGB.alphaComponent)
                    }
                    if let trackSRGB = FairyTheme.segmentedTrackCardFillNS.usingColorSpace(.sRGB) {
                        expectedTrackRGBA = (trackSRGB.redComponent, trackSRGB.greenComponent, trackSRGB.blueComponent, trackSRGB.alphaComponent)
                    }
                }

                let rootLayer = try XCTUnwrap(host.layer)
                let cardBoxLayers = Self.collectLayers(in: rootLayer) { layer in
                    type(of: layer) == CALayer.self
                        && layer.cornerRadius >= 8
                        && layer.cornerRadius < layer.frame.height * 0.45
                        && layer.frame.width >= narrowSheetWidth - 88
                        && layer.frame.height > 30
                        && layer.backgroundColor != nil
                }
                let paintedCardLayer = try XCTUnwrap(
                    cardBoxLayers.first,
                    "\(cardModeLabel)/\(modeName): expected FairySettingsCardSurfaceNSView to paint the grouped Form card CALayer"
                )
                let paintedCardSRGB = try XCTUnwrap(
                    NSColor(cgColor: try XCTUnwrap(paintedCardLayer.backgroundColor))?.usingColorSpace(.sRGB)
                )
                XCTAssertEqual(
                    paintedCardSRGB.redComponent,
                    expectedCardRGB.0,
                    accuracy: 0.03,
                    "\(cardModeLabel)/\(modeName): grouped Form card was not painted with surfaceSettingsCardNS"
                )
                XCTAssertEqual(
                    paintedCardSRGB.alphaComponent,
                    1.0,
                    accuracy: 0.02,
                    "\(cardModeLabel)/\(modeName): grouped Form card should remain opaque surfaceSettingsCardNS"
                )

                let capsuleTracks = Self.collectLayers(in: rootLayer) { layer in
                    type(of: layer) == CALayer.self
                        && abs(layer.frame.height - 26) <= 1.0
                        && abs(layer.cornerRadius - 13) <= 1.0
                        && layer.backgroundColor != nil
                }
                let trackLayer = try XCTUnwrap(
                    capsuleTracks.first,
                    "\(cardModeLabel)/\(modeName): expected .card segmented control capsule track CALayer inside 440pt grouped Form"
                )
                if isFullWidth {
                    // Verify the full-width capsule actually exceeds minCardWidth so `!isCapsulePill` is genuinely exercised.
                    XCTAssertGreaterThanOrEqual(
                        trackLayer.frame.width,
                        narrowSheetWidth - 96,
                        "\(cardModeLabel)/\(modeName): full-width .card track (\(trackLayer.frame.width)) did not reach card width threshold"
                    )
                }
                let trackBG = try XCTUnwrap(trackLayer.backgroundColor)
                let trackColorSRGB = try XCTUnwrap(NSColor(cgColor: trackBG)?.usingColorSpace(.sRGB))

                // Track background must remain translucent recessed track fill — NEVER opaque surfaceSettingsCard.
                XCTAssertEqual(
                    trackColorSRGB.alphaComponent,
                    expectedTrackRGBA.3,
                    accuracy: 0.03,
                    "\(cardModeLabel)/\(modeName): FairySettingsCardSurfaceNSView mis-painted segmented track alpha to \(trackColorSRGB.alphaComponent) (expected \(expectedTrackRGBA.3))"
                )
                XCTAssertLessThan(
                    trackColorSRGB.alphaComponent,
                    0.5,
                    "\(cardModeLabel)/\(modeName): segmented track was erroneously painted opaque like a Form card"
                )
                XCTAssertEqual(
                    trackColorSRGB.redComponent,
                    expectedTrackRGBA.0,
                    accuracy: 0.03,
                    "\(cardModeLabel)/\(modeName): segmented track red mismatch (card surface was \(expectedCardRGB.0))"
                )
            }
        }

        // 16e. R2-P1-1: Dark mode solid fallback active capsule (`segmentedSolidActiveFillNS` = #363636)
        //      is strictly pure neutral gray and brighter than Dark card surface (#242424) and inactive hover
        //      composited over both `.card` and `.navigation` recessed tracks, while maintaining >10:1 AAA vs inkPrimary.
        let darkAppearance = try XCTUnwrap(NSAppearance(named: .darkAqua))
        darkAppearance.performAsCurrentDrawingAppearance {
            func srgbChannel(_ color: NSColor) -> (r: CGFloat, g: CGFloat, b: CGFloat, a: CGFloat) {
                let c = color.usingColorSpace(.sRGB)!
                return (c.redComponent, c.greenComponent, c.blueComponent, c.alphaComponent)
            }
            func composite(_ fg: (r: CGFloat, g: CGFloat, b: CGFloat, a: CGFloat), over bg: CGFloat) -> CGFloat {
                fg.r * fg.a + bg * (1.0 - fg.a)
            }
            func relativeLuminance(_ srgb: CGFloat) -> CGFloat {
                srgb <= 0.04045 ? (srgb / 12.92) : pow((srgb + 0.055) / 1.055, 2.4)
            }

            let solidActive = srgbChannel(FairyTheme.segmentedSolidActiveFillNS)
            XCTAssertEqual(solidActive.r, solidActive.g, accuracy: 0.002)
            XCTAssertEqual(solidActive.g, solidActive.b, accuracy: 0.002)
            XCTAssertEqual(solidActive.r, 0x36 / 255.0, accuracy: 0.003)

            let cardSurface = srgbChannel(FairyTheme.surfaceSettingsCardNS)
            let navSurface = srgbChannel(FairyTheme.surfaceSettingsNS)
            let cardTrack = srgbChannel(FairyTheme.segmentedTrackCardFillNS)
            let navTrack = srgbChannel(FairyTheme.segmentedTrackNavigationFillNS)
            let inactiveHover = srgbChannel(FairyTheme.segmentedInactiveHoverNS)
            let inkPrimary = srgbChannel(FairyTheme.inkPrimaryNS)

            let cardTrackComposited = composite(cardTrack, over: cardSurface.r)
            let cardHoverComposited = composite(inactiveHover, over: cardTrackComposited)
            let navTrackComposited = composite(navTrack, over: navSurface.r)
            let navHoverComposited = composite(inactiveHover, over: navTrackComposited)

            XCTAssertGreaterThan(solidActive.r, cardSurface.r, "Dark solid active fill must lift above #242424 card surface")
            XCTAssertGreaterThan(solidActive.r, cardHoverComposited, "Dark solid active fill must lift above .card inactive hover")
            XCTAssertGreaterThan(solidActive.r, navHoverComposited, "Dark solid active fill must lift above .navigation inactive hover")

            let contrastRatio = (relativeLuminance(inkPrimary.r) + 0.05) / (relativeLuminance(solidActive.r) + 0.05)
            XCTAssertGreaterThan(contrastRatio, 10.0, "Dark solid active fill must maintain >10:1 WCAG AAA contrast with inkPrimary")
        }

        // 16f. R2-P2-3 & R2-P2-4: Zero horizontal width jitter on `!equalWidth` selection toggle,
        //      and keyboard Left/Right arrow navigation with boundary clamping & RTL support.
        let jitterSegments: [FairyAdaptiveGlassSegmentedControl<Int>.Segment] = [
            .init(value: 0, title: "Tiered (Recommended)"),
            .init(value: 1, title: "Allow All"),
        ]
        let jitterBox = SegmentedSelectionBox(selected: 0)
        let jitterHost = NSHostingView(
            rootView: GlassSegmentedTestHarness(
                box: jitterBox,
                segments: jitterSegments,
                surface: .card,
                equalWidth: false,
                controlHeight: 26
            )
        )
        let jitterWindow = ActiveKeyTestWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 360, height: 68),
            styleMask: [.titled],
            backing: .buffered,
            defer: false
        )
        jitterWindow.isReleasedWhenClosed = false
        jitterWindow.contentView = jitterHost
        jitterWindow.orderBack(nil)
        defer { jitterWindow.close() }

        RunLoop.main.run(until: Date().addingTimeInterval(0.08))
        jitterHost.layoutSubtreeIfNeeded()
        CATransaction.flush()
        let initialWidth = jitterHost.fittingSize.width

        jitterBox.selected = 1
        RunLoop.main.run(until: Date().addingTimeInterval(0.08))
        jitterHost.layoutSubtreeIfNeeded()
        CATransaction.flush()
        let switchedWidth = jitterHost.fittingSize.width

        XCTAssertEqual(
            switchedWidth,
            initialWidth,
            accuracy: 0.1,
            "!equalWidth segmented control jittered horizontally on selection switch: \(initialWidth) -> \(switchedWidth)"
        )

        let navSegments: [FairyAdaptiveGlassSegmentedControl<Int>.Segment] = [
            .init(value: 0, title: "A"),
            .init(value: 1, title: "B"),
            .init(value: 2, title: "C"),
        ]
        XCTAssertEqual(FairyAdaptiveGlassSegmentedControl.adjacentSelection(in: navSegments, current: 0, direction: .right), 1)
        XCTAssertEqual(FairyAdaptiveGlassSegmentedControl.adjacentSelection(in: navSegments, current: 1, direction: .right), 2)
        XCTAssertNil(FairyAdaptiveGlassSegmentedControl.adjacentSelection(in: navSegments, current: 2, direction: .right))
        XCTAssertEqual(FairyAdaptiveGlassSegmentedControl.adjacentSelection(in: navSegments, current: 2, direction: .left), 1)
        XCTAssertNil(FairyAdaptiveGlassSegmentedControl.adjacentSelection(in: navSegments, current: 0, direction: .left))
        XCTAssertEqual(FairyAdaptiveGlassSegmentedControl.adjacentSelection(in: navSegments, current: 0, direction: .left, layoutDirection: .rightToLeft), 1)
        XCTAssertEqual(FairyAdaptiveGlassSegmentedControl.adjacentSelection(in: navSegments, current: 1, direction: .right, layoutDirection: .rightToLeft), 0)
        XCTAssertNil(FairyAdaptiveGlassSegmentedControl.adjacentSelection(in: navSegments, current: 1, direction: .up))
        XCTAssertNil(FairyAdaptiveGlassSegmentedControl.adjacentSelection(in: navSegments, current: 1, direction: .down))
    }

    // MARK: - 17. Item 313 Regression: 3-Section Badge-Free Permissions, Sitewide Pill Purge & Zero Residual MV3 Symbols

    @MainActor
    func test17_Permissions3SectionBadgeFreeSitewidePillPurgeAndZeroResidualMV3Symbols() throws {
        // 17a. PermissionsSettingsView.swift strictly has 3 zero-Badge sections (Permission Mode, Local Actions, Screen & Clipboard).
        let permURL = fairyMacSourceRoot.appendingPathComponent("Settings/PermissionsSettingsView.swift")
        let permSrc = try String(contentsOf: permURL, encoding: .utf8)
        let sectionRegex = try NSRegularExpression(pattern: #"\bSection\s*(\(|\{)"#)
        let sectionCount = sectionRegex.numberOfMatches(
            in: permSrc,
            range: NSRange(permSrc.startIndex..<permSrc.endIndex, in: permSrc)
        )
        XCTAssertEqual(sectionCount, 3, "PermissionsSettingsView must contain strictly 3 Form sections (Permission Mode, Local Actions, Screen & Clipboard)")

        let forbiddenInPermissions = [
            "Capsule(",
            "permissionStatusPill",
            "browserRuntimeStatusPill",
            "quickchat_section_title",
            "quickchat_context_title",
            "accessibility_hint",
            "isAccessibilityTrusted",
            "NSOpenPanel",
            "authorizedDirs",
            "browserControlMode",
            "pairingCode",
        ]
        for token in forbiddenInPermissions {
            XCTAssertFalse(
                permSrc.contains(token),
                "PermissionsSettingsView.swift must not contain forbidden token '\(token)'"
            )
        }
        XCTAssertTrue(permSrc.contains("FairyAdaptiveGlassSegmentedControl("))
        XCTAssertTrue(permSrc.contains("surface: .card"))

        // QuickChat v1 compatibility preserved silently in LocalPermissionsStore config.
        XCTAssertTrue(LocalToolsPermissionsConfig().quickChatAutoContext)

        // 17b. Settings 5 tabs + MemoryInspectorView + ConnectionsModalController have zero redundant status/attribute pills.
        let zeroCapsuleFiles = [
            "Settings/GeneralSettingsView.swift",
            "Settings/AccountSettingsView.swift",
            "Settings/GlobalMemorySettingsView.swift",
            "Settings/PermissionsSettingsView.swift",
            "Inspector/MemoryInspectorView.swift",
            "Modals/ConnectionsModalController.swift",
        ]
        for relPath in zeroCapsuleFiles {
            let src = try String(contentsOf: fairyMacSourceRoot.appendingPathComponent(relPath), encoding: .utf8)
            XCTAssertFalse(src.contains("Capsule("), "\(relPath) must have 0 Capsule() pills")
        }
        let memorySrc = try String(contentsOf: fairyMacSourceRoot.appendingPathComponent("Inspector/MemoryInspectorView.swift"), encoding: .utf8)
        XCTAssertFalse(memorySrc.contains("memory.cold_badge"))
        let connSrc = try String(contentsOf: fairyMacSourceRoot.appendingPathComponent("Modals/ConnectionsModalController.swift"), encoding: .utf8)
        XCTAssertFalse(connSrc.contains("badgePill("))
        XCTAssertFalse(connSrc.contains("oauthStatusBadge("))

        let repoRootForIOS = fairyMacSourceRoot.deletingLastPathComponent().deletingLastPathComponent()
        let iosConnSheetSrc = try String(
            contentsOf: repoRootForIOS.appendingPathComponent("ios/FairyApp/Features/Connections/ConnectionsSheet.swift"),
            encoding: .utf8
        )
        XCTAssertFalse(
            iosConnSheetSrc.lowercased().contains("capabilitypill"),
            "ios/FairyApp/Features/Connections/ConnectionsSheet.swift must have 0 capabilityPill references"
        )

        // 17c. Full production source scan across macos/FairyMac, ios/, shared/, server/ confirms 0 residual Phase 2 MV3 symbols.
        let repoRoot = fairyMacSourceRoot.deletingLastPathComponent().deletingLastPathComponent()
        let productionRoots = [
            repoRoot.appendingPathComponent("macos/FairyMac"),
            repoRoot.appendingPathComponent("ios/FairyApp"),
            repoRoot.appendingPathComponent("ios/Packages/FairyCore/Sources"),
            repoRoot.appendingPathComponent("shared"),
            repoRoot.appendingPathComponent("server"),
        ]
        let forbiddenGlobalSymbols = [
            "MV3RelayServer",
            "MV3RelayBackend",
            "fairy-browser-bridge",
            "dailyBrowserExtension",
            "applyInitialBrowserDefaultIfUnset",
        ]
        let fm = FileManager.default
        var residualHits: [String] = []
        for root in productionRoots {
            guard let enumerator = fm.enumerator(at: root, includingPropertiesForKeys: nil) else { continue }
            for case let fileURL as URL in enumerator {
                let ext = fileURL.pathExtension.lowercased()
                guard ["swift", "go", "yml", "yaml", "xcstrings"].contains(ext) else { continue }
                if fileURL.lastPathComponent.hasSuffix("_test.go") { continue }
                guard let content = try? String(contentsOf: fileURL, encoding: .utf8) else { continue }
                for sym in forbiddenGlobalSymbols where content.contains(sym) {
                    residualHits.append("\(fileURL.lastPathComponent):\(sym)")
                }
            }
        }
        XCTAssertTrue(
            residualHits.isEmpty,
            "Found residual V4.4 Phase 2 / auto-escalation symbols in production code: \(residualHits.joined(separator: ", "))"
        )
    }

    // MARK: - 18. Item 313 Non-Focus-Stealing @2x Dual-Mode Visual Proof Suite (10 PNGs)

    @MainActor
    func test18_GeneratePermissionsSimplificationDualModeVisualProofs() throws {
        let envDir = ProcessInfo.processInfo.environment["FAIRY_PERM_SIMPLIFY_SHOTS_DIR"]
        let outDir: URL
        let shouldCleanup: Bool
        if let envDir, !envDir.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            outDir = URL(fileURLWithPath: envDir, isDirectory: true)
            shouldCleanup = false
        } else {
            outDir = FileManager.default.temporaryDirectory
                .appendingPathComponent("fairy-perm-simplify-shots-\(UUID().uuidString)", isDirectory: true)
            shouldCleanup = true
        }
        try FileManager.default.createDirectory(at: outDir, withIntermediateDirectories: true)
        defer {
            if shouldCleanup {
                try? FileManager.default.removeItem(at: outDir)
            }
        }

        func verifyLiveGlassPermissionsCardLayers(
            _ rootView: PermissionsSettingsView,
            size: NSSize,
            dark: Bool,
            label: String
        ) throws {
            let appearance = try XCTUnwrap(NSAppearance(named: dark ? .darkAqua : .aqua))
            let win = ActiveKeyTestWindow(
                contentRect: NSRect(x: -2600, y: 200, width: size.width, height: size.height),
                styleMask: [.titled],
                backing: .buffered,
                defer: false
            )
            win.isReleasedWhenClosed = false
            win.appearance = appearance
            let host = NSHostingView(
                rootView: rootView
                    .environment(\.colorScheme, dark ? .dark : .light)
                    .frame(width: size.width, height: size.height, alignment: .topLeading)
                    .clipped()
                    .fairyNativeAccentGuard()
            )
            host.appearance = appearance
            host.frame = NSRect(origin: .zero, size: size)
            win.contentView = host
            win.setContentSize(size)
            win.orderBack(nil)
            defer {
                win.orderOut(nil)
                win.close()
            }
            host.layoutSubtreeIfNeeded()
            CATransaction.flush()
            win.displayIfNeeded()
            RunLoop.main.run(until: Date().addingTimeInterval(0.14))
            CATransaction.flush()

            let rootLayer = try XCTUnwrap(host.layer)
            var expectedCardRed: CGFloat = 0
            appearance.performAsCurrentDrawingAppearance {
                expectedCardRed = FairyTheme.surfaceSettingsCardNS.usingColorSpace(.sRGB)?.redComponent ?? 0
            }
            let cardLayers = Self.collectLayers(in: rootLayer) { layer in
                type(of: layer) == CALayer.self
                    && layer.cornerRadius >= 8
                    && layer.cornerRadius < layer.frame.height * 0.45
                    && layer.frame.width >= size.width - 96
                    && layer.frame.height > 30
                    && layer.backgroundColor != nil
            }
            XCTAssertEqual(cardLayers.count, 3, "\(label): expected exactly 3 grouped Form section cards")
            for (idx, card) in cardLayers.enumerated() {
                let srgb = try XCTUnwrap(NSColor(cgColor: try XCTUnwrap(card.backgroundColor))?.usingColorSpace(.sRGB))
                XCTAssertEqual(
                    srgb.redComponent,
                    expectedCardRed,
                    accuracy: 0.03,
                    "\(label) section[\(idx)]: card background mismatch (got \(srgb.redComponent), expected \(expectedCardRed))"
                )
                XCTAssertEqual(
                    srgb.redComponent,
                    srgb.greenComponent,
                    accuracy: 0.01,
                    "\(label) section[\(idx)]: card background R != G (\(srgb.redComponent) vs \(srgb.greenComponent))"
                )
                XCTAssertEqual(
                    srgb.greenComponent,
                    srgb.blueComponent,
                    accuracy: 0.01,
                    "\(label) section[\(idx)]: card background G != B (\(srgb.greenComponent) vs \(srgb.blueComponent))"
                )
                XCTAssertEqual(
                    card.borderWidth,
                    FairyTheme.hairlineWidth,
                    accuracy: 0.05,
                    "\(label) section[\(idx)]: expected 0.5pt card borderWidth"
                )
            }
            if #available(macOS 26.0, *), !FairyAccessibility.shouldReduceTransparency {
                let sdfLayers = Self.collectLayers(in: rootLayer) { Self.layerClassName($0) == "SDFLayer" }
                XCTAssertEqual(sdfLayers.count, 1, "\(label): expected live Liquid Glass SDFLayer in Section 1")
            }
        }

        func captureRetinaPNG(of view: NSView, to url: URL) throws {
            let bounds = view.bounds
            let scale: CGFloat = 2.0
            let rep = try XCTUnwrap(
                NSBitmapImageRep(
                    bitmapDataPlanes: nil,
                    pixelsWide: max(1, Int((bounds.width * scale).rounded())),
                    pixelsHigh: max(1, Int((bounds.height * scale).rounded())),
                    bitsPerSample: 8,
                    samplesPerPixel: 4,
                    hasAlpha: true,
                    isPlanar: false,
                    colorSpaceName: .deviceRGB,
                    bytesPerRow: 0,
                    bitsPerPixel: 0
                )
            )
            rep.size = bounds.size
            view.cacheDisplay(in: bounds, to: rep)
            let png = try XCTUnwrap(rep.representation(using: .png, properties: [:]))
            XCTAssertGreaterThan(png.count, 4_000, "Snapshot \(url.lastPathComponent) unexpectedly small")
            try png.write(to: url, options: .atomic)
        }

        func renderSwiftUI<V: View>(
            _ rootView: V,
            size: NSSize,
            dark: Bool,
            filename: String,
            useSolidGlassForSoftwareRasterizer: Bool = false
        ) throws {
            let appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
            let win = ActiveKeyTestWindow(
                contentRect: NSRect(x: -2600, y: 200, width: size.width, height: size.height),
                styleMask: [.titled],
                backing: .buffered,
                defer: false
            )
            win.isReleasedWhenClosed = false
            win.appearance = appearance
            let host = NSHostingView(
                rootView: rootView
                    .environment(\.colorScheme, dark ? .dark : .light)
                    .environment(\.fairyPreferSolidGlassForSoftwareSnapshot, useSolidGlassForSoftwareRasterizer)
                    .frame(width: size.width, height: size.height, alignment: .topLeading)
                    .clipped()
                    .fairyNativeAccentGuard()
            )
            host.appearance = appearance
            host.frame = NSRect(origin: .zero, size: size)
            win.contentView = host
            win.setContentSize(size)
            win.orderBack(nil)
            defer {
                win.orderOut(nil)
                win.close()
            }
            host.layoutSubtreeIfNeeded()
            CATransaction.flush()
            win.displayIfNeeded()
            RunLoop.main.run(until: Date().addingTimeInterval(0.20))
            host.layoutSubtreeIfNeeded()
            CATransaction.flush()
            win.displayIfNeeded()
            RunLoop.main.run(until: Date().addingTimeInterval(0.06))
            CATransaction.flush()
            try captureRetinaPNG(of: host, to: outDir.appendingPathComponent(filename))
        }

        let (session, defaults, suite) = makeSession(language: .zhCN)
        defer { defaults.removePersistentDomain(forName: suite) }

        let decoder = FairyJSON.decoder
        let adminUser = try decoder.decode(
            UserDTO.self,
            from: Data(#"""
            {
              "id": "u-owner-1",
              "email": "zane@eloxt.cn",
              "nickname": "Zane",
              "role": "admin",
              "status": "active",
              "token_version": 1,
              "created_at": "2026-01-01T00:00:00Z",
              "updated_at": "2026-01-01T00:00:00Z"
            }
            """#.utf8)
        )
        session.updateCurrentUser(adminUser)

        let fakeAppSupport = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-shot-mgr-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: fakeAppSupport) }
        let managedDir = fakeAppSupport.appendingPathComponent("browser-runtime/chrome-for-testing/131.0.6778.204", isDirectory: true)
        try FileManager.default.createDirectory(at: managedDir, withIntermediateDirectories: true)
        let dummyBin = managedDir.appendingPathComponent("chrome-bin")
        try Data(repeating: 0x42, count: 16 * 1024 * 1024).write(to: dummyBin)

        let oauthFixtures = try decoder.decode(
            [ConnectorAppDTO].self,
            from: Data(#"""
            [
              {
                "app_id": "github",
                "source_key": "github",
                "name": "GitHub",
                "description": "Code repositories & pull requests",
                "icon": "link",
                "color": "#24292F",
                "allow_private_ip": false,
                "force_read_only": true,
                "status": "connected",
                "account_label": "zane@github.com",
                "tool_count": 12
              },
              {
                "app_id": "feishu",
                "source_key": "feishu",
                "name": "Feishu Docs",
                "description": "Workspace documents & calendar",
                "icon": "link",
                "color": "#3370FF",
                "allow_private_ip": true,
                "force_read_only": false,
                "status": "needs_reauth",
                "account_label": "zane@eloxt.cn",
                "tool_count": 8
              },
              {
                "app_id": "linear",
                "source_key": "linear",
                "name": "Linear",
                "description": "Issue tracking & sprints",
                "icon": "link",
                "color": "#5E6AD2",
                "allow_private_ip": false,
                "force_read_only": false,
                "status": "error",
                "account_label": "team-eng",
                "tool_count": 5
              }
            ]
            """#.utf8)
        )
        let emailFixtures = [
            EmailAccountDTO(
                id: "email-1",
                providerPreset: "qq",
                displayName: "工作邮箱",
                emailAddress: "zane@eloxt.cn",
                username: "zane@eloxt.cn",
                imapHost: "imap.exmail.qq.com",
                imapPort: 993,
                imapTLSMode: .tls,
                sendEnabled: true,
                smtpHost: "smtp.exmail.qq.com",
                smtpPort: 465,
                smtpTLSMode: .tls,
                allowPrivateIP: false,
                isDefault: true,
                status: .connected
            ),
            EmailAccountDTO(
                id: "email-2",
                providerPreset: "custom",
                displayName: "内网告警邮箱",
                emailAddress: "alerts@internal.lan",
                username: "alerts",
                imapHost: "10.0.0.8",
                imapPort: 993,
                imapTLSMode: .tls,
                sendEnabled: false,
                smtpHost: "",
                smtpPort: 465,
                smtpTLSMode: .tls,
                allowPrivateIP: true,
                isDefault: false,
                status: .needsReauth
            ),
        ]
        let sharedMCPFixtures = try decoder.decode(
            [UserMCPServerDTO].self,
            from: Data(#"""
            [
              {
                "id": "smcp-1",
                "scope": "global",
                "name": "Company Docs MCP",
                "description": "Internal knowledge base search",
                "endpoint_url": "https://mcp.eloxt.cn/docs",
                "transport": "streamable_http",
                "allow_private_ip": false,
                "auth_type": "bearer",
                "has_auth_secret": true,
                "is_enabled": true,
                "user_enabled": true,
                "force_read_only": true,
                "tool_count": 6,
                "created_at": "2026-01-01T00:00:00Z",
                "updated_at": "2026-01-01T00:00:00Z"
              }
            ]
            """#.utf8)
        )
        let personalMCPFixtures = try decoder.decode(
            [UserMCPServerDTO].self,
            from: Data(#"""
            [
              {
                "id": "pmcp-1",
                "scope": "user",
                "name": "Local NAS Indexer",
                "description": "",
                "endpoint_url": "http://192.168.1.20:8787/mcp",
                "transport": "streamable_http",
                "allow_private_ip": true,
                "auth_type": "none",
                "has_auth_secret": false,
                "is_enabled": true,
                "force_read_only": false,
                "tool_count": 4,
                "created_at": "2026-01-01T00:00:00Z",
                "updated_at": "2026-01-01T00:00:00Z"
              }
            ]
            """#.utf8)
        )
        let memoryFixtures = try decoder.decode(
            [MemoryDTO].self,
            from: Data(#"""
            [
              {
                "id": "mem-hot-1",
                "user_id": "u-owner-1",
                "scope": "global",
                "tier": "hot",
                "status": "active",
                "content": "回复技术问题时优先给出简洁结论和可直接运行的命令，代码修改前先确认边界。",
                "source": "user_explicit",
                "is_pinned": true,
                "version": 2,
                "content_hash": "hash-hot-1",
                "token_estimate": 32,
                "created_at": "2026-12-20T09:00:00Z",
                "updated_at": "2026-12-28T10:00:00Z"
              },
              {
                "id": "mem-hot-2",
                "user_id": "u-owner-1",
                "scope": "global",
                "tier": "hot",
                "status": "active",
                "content": "日常主力开发机为 Apple Silicon Mac，默认偏好 macOS 原生 HIG 极简设计语言。",
                "source": "auto_extracted",
                "is_pinned": false,
                "version": 1,
                "content_hash": "hash-hot-2",
                "token_estimate": 28,
                "created_at": "2026-12-21T09:00:00Z",
                "updated_at": "2026-12-27T10:00:00Z"
              },
              {
                "id": "mem-cold-1",
                "user_id": "u-owner-1",
                "scope": "global",
                "tier": "cold",
                "status": "active",
                "content": "2026 年 Q3 项目周报模板已归档至团队文档库，不再每周主动提醒。",
                "source": "auto_extracted",
                "is_pinned": false,
                "version": 3,
                "content_hash": "hash-cold-1",
                "token_estimate": 26,
                "created_at": "2026-09-01T09:00:00Z",
                "updated_at": "2026-10-15T10:00:00Z"
              },
              {
                "id": "mem-cold-2",
                "user_id": "u-owner-1",
                "scope": "global",
                "tier": "cold",
                "status": "active",
                "content": "旧版测试环境域名 staging-v3.example.com 已下线停用。",
                "source": "auto_extracted",
                "is_pinned": false,
                "version": 1,
                "content_hash": "hash-cold-2",
                "token_estimate": 20,
                "created_at": "2026-08-12T09:00:00Z",
                "updated_at": "2026-09-20T10:00:00Z"
              }
            ]
            """#.utf8)
        )

        final class FixedPermissionProbe: SystemPermissionProbing {
            let accessibility: Bool
            let screenRecording: Bool
            init(accessibility: Bool, screenRecording: Bool) {
                self.accessibility = accessibility
                self.screenRecording = screenRecording
            }
            func isAccessibilityTrusted() -> Bool { accessibility }
            func isScreenRecordingGranted() -> Bool { screenRecording }
            func openSystemSettingsPrivacyPane(_ pane: SystemPrivacyPane) {}
        }

        let personalPolicyFixture = try decoder.decode(
            PersonalMCPPolicyDTO.self,
            from: Data(#"{"allow_personal_mcp":true,"max_per_user":5,"allow_private_ip":true}"#.utf8)
        )

        for (dark, suffix) in [(false, "light"), (true, "dark")] {
            // 1 & 2. Permissions OFF (3 sections, clean default state)
            let offStore = LocalPermissionsStore(
                userID: "u-shot-off-\(suffix)",
                defaults: defaults,
                probe: FixedPermissionProbe(accessibility: true, screenRecording: true)
            )
            let offMgr = BrowserRuntimeManager(appSupportRoot: fakeAppSupport)
            offMgr.pinInstallStateForTesting(.systemReady(browserName: "Google Chrome", executablePath: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"))
            let offView = PermissionsSettingsView(
                session: session,
                store: offStore,
                browserRuntimeManager: offMgr,
                onRequestUnifiedActionsWarning: { $0(true) }
            )
            try verifyLiveGlassPermissionsCardLayers(offView, size: NSSize(width: 560, height: 470), dark: dark, label: "permissions-off-\(suffix)")
            try renderSwiftUI(
                offView,
                size: NSSize(width: 560, height: 470),
                dark: dark,
                filename: "permissions-off-\(suffix).png",
                useSolidGlassForSoftwareRasterizer: true
            )

            // 3 & 4. Permissions ON (3 sections, managedReady showing compact Browser Data + disk usage + Remove Component, Screen Recording not granted showing conditional hint)
            let onStore = LocalPermissionsStore(
                userID: "u-shot-on-\(suffix)",
                defaults: defaults,
                probe: FixedPermissionProbe(accessibility: true, screenRecording: false)
            )
            onStore.setActionsUnified(true)
            let onMgr = BrowserRuntimeManager(appSupportRoot: fakeAppSupport)
            onMgr.pinInstallStateForTesting(.managedReady(version: "131.0.6778.204", executablePath: dummyBin.path))
            let onView = PermissionsSettingsView(
                session: session,
                store: onStore,
                browserRuntimeManager: onMgr,
                onRequestUnifiedActionsWarning: { $0(true) }
            )
            try verifyLiveGlassPermissionsCardLayers(onView, size: NSSize(width: 560, height: 530), dark: dark, label: "permissions-on-\(suffix)")
            try renderSwiftUI(
                onView,
                size: NSSize(width: 560, height: 530),
                dark: dark,
                filename: "permissions-on-\(suffix).png",
                useSolidGlassForSoftwareRasterizer: true
            )

            // 5 & 6. Account Settings (zero role pill)
            try renderSwiftUI(
                AccountSettingsView(session: session, onConfirmSignOut: { _ in }),
                size: NSSize(width: 560, height: 510),
                dark: dark,
                filename: "account-\(suffix).png"
            )

            // 7 & 8. Connections Modal (zero status/attribute pills; flattened `·` subtitles; 4 painted grouped cards)
            let connController = ConnectionsModalController(session: session)
            connController.viewModel.setOverviewForTesting(
                oauthConnectors: oauthFixtures,
                emailAccounts: emailFixtures,
                sharedMCPServers: sharedMCPFixtures,
                personalMCPServers: personalMCPFixtures,
                personalPolicy: personalPolicyFixture
            )
            let connAppearance = try XCTUnwrap(NSAppearance(named: dark ? .darkAqua : .aqua))
            let connWin = try XCTUnwrap(connController.window)
            connWin.appearance = connAppearance
            connWin.setFrame(NSRect(x: -2600, y: 120, width: 760, height: 740), display: true)
            connWin.orderBack(nil)
            defer {
                connWin.orderOut(nil)
                connWin.close()
            }
            connWin.contentView?.layoutSubtreeIfNeeded()
            CATransaction.flush()
            connWin.displayIfNeeded()
            RunLoop.main.run(until: Date().addingTimeInterval(0.16))
            CATransaction.flush()
            if let contentView = connWin.contentView {
                let connRootLayer = try XCTUnwrap(contentView.layer, "connections-\(suffix): missing root layer")
                var expectedCardRed: CGFloat = 0
                connAppearance.performAsCurrentDrawingAppearance {
                    expectedCardRed = FairyTheme.surfaceSettingsCardNS.usingColorSpace(.sRGB)?.redComponent ?? 0
                }
                let connCards = Self.collectLayers(in: connRootLayer) { layer in
                    type(of: layer) == CALayer.self
                        && layer.cornerRadius >= 8
                        && layer.cornerRadius < layer.frame.height * 0.45
                        && layer.frame.width >= 640
                        && layer.frame.height > 30
                        && layer.backgroundColor != nil
                }
                XCTAssertEqual(
                    connCards.count,
                    4,
                    "connections-\(suffix): expected all 4 grouped Form section cards painted at 760pt width"
                )
                for (idx, card) in connCards.enumerated() {
                    let srgb = try XCTUnwrap(NSColor(cgColor: try XCTUnwrap(card.backgroundColor))?.usingColorSpace(.sRGB))
                    XCTAssertEqual(
                        srgb.redComponent,
                        expectedCardRed,
                        accuracy: 0.03,
                        "connections-\(suffix) section[\(idx)]: card background mismatch (got \(srgb.redComponent), expected \(expectedCardRed))"
                    )
                    XCTAssertEqual(srgb.redComponent, srgb.greenComponent, accuracy: 0.01)
                    XCTAssertEqual(srgb.greenComponent, srgb.blueComponent, accuracy: 0.01)
                    XCTAssertEqual(srgb.alphaComponent, 1.0, accuracy: 0.02)
                    XCTAssertEqual(
                        card.borderWidth,
                        FairyTheme.hairlineWidth,
                        accuracy: 0.05,
                        "connections-\(suffix) section[\(idx)]: expected 0.5pt hairline borderWidth"
                    )
                }
                try captureRetinaPNG(of: contentView, to: outDir.appendingPathComponent("connections-\(suffix).png"))
            }

            // 9 & 10. Memory Inspector (hot + expanded cold memories, zero redundant cold_badge capsule)
            try renderSwiftUI(
                MemoryInspectorView(
                    session: session,
                    scope: .global,
                    botID: nil,
                    initialMemories: memoryFixtures,
                    initialShowColdSection: true
                ),
                size: NSSize(width: 560, height: 480),
                dark: dark,
                filename: "memory-\(suffix).png"
            )
        }
    }
}
