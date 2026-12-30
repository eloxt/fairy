import AppKit
import FairyCore
import Foundation
import XCTest
@testable import Fairy

final class SettingsAndBilingualHotSwitchTests: XCTestCase {
    @MainActor
    private final class MockPermissionProbe: SystemPermissionProbing {
        var accessibilityGranted: Bool = false
        var screenRecordingGranted: Bool = false
        var openedPanes: [SystemPrivacyPane] = []

        func isAccessibilityTrusted() -> Bool { accessibilityGranted }
        func isScreenRecordingGranted() -> Bool { screenRecordingGranted }
        func openSystemSettingsPrivacyPane(_ pane: SystemPrivacyPane) {
            openedPanes.append(pane)
        }
    }

    // MARK: - 1. Strictly 5 Settings Tabs, Fixed 760x620pt & Layered Esc with Shortcut Recording Mutual Exclusion

    @MainActor
    func testSettingsWindowStrictlyFiveTabsFixedSizeAndRecordingMutualExclusion() {
        XCTAssertEqual(SettingsTab.allCases, [.general, .account, .memory, .usage, .permissions])
        XCTAssertEqual(SettingsTab.allCases.count, 5, "Settings must have strictly 5 tabs (zero Connections/Admin tabs)")
        XCTAssertEqual(SettingsWindowController.windowSize, NSSize(width: 760, height: 620))
        XCTAssertEqual(SettingsWindowController.sidebarWidth, 208)

        let suite = "com.eloxt.fairy.tests.settings.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        let l10n = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: l10n,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        let shortcuts = ShortcutCoordinator(defaults: defaults)
        let probe = MockPermissionProbe()
        let permStore = LocalPermissionsStore(userID: "u-set", defaults: defaults, probe: probe)

        let settingsVC = SettingsWindowController(
            session: session,
            shortcutCoordinator: shortcuts,
            permissionsStore: permStore
        )

        // Start recording shortcut -> Escape cancels recording ONLY without closing Settings window.
        shortcuts.beginRecording(slot: .quickChat)
        XCTAssertTrue(shortcuts.isRecordingShortcut)
        XCTAssertTrue(settingsVC.handleEscapeKey())
        XCTAssertFalse(shortcuts.isRecordingShortcut)

        // Recording-mode mutual exclusion in AppDelegate.buildMainMenu():
        let delegate = AppDelegate(session: session, shortcutCoordinator: shortcuts)
        l10n.setPreference(.en)

        let normalMenu = delegate.buildMainMenu()
        let normalKeys = collectKeyEquivalents(from: normalMenu)
        XCTAssertTrue(normalKeys.contains(","), "Settings Cmd+, must be active when not recording")
        XCTAssertTrue(normalKeys.contains("n"), "New Assistant Cmd+N must be active when not recording")
        XCTAssertTrue(normalKeys.contains("k"), "Spotlight Cmd+K must be active when not recording")

        shortcuts.beginRecording(slot: .toggleMainWindow)
        let recordingMenu = delegate.buildMainMenu()
        let recordingPairs = collectKeyEquivalentPairs(from: recordingMenu)
        XCTAssertEqual(recordingPairs, [], "Menu bar key equivalents must be suspended during shortcut recording")

        shortcuts.endRecording()
        let restoredKeys = collectKeyEquivalents(from: delegate.buildMainMenu())
        XCTAssertTrue(restoredKeys.contains(","))
        XCTAssertTrue(restoredKeys.contains("k"))

        // Clearing shortcut persists as nil across coordinator reload.
        shortcuts.setShortcut(nil, for: .quickChat)
        XCTAssertNil(shortcuts.quickChatShortcut)
        let reloaded = ShortcutCoordinator(defaults: defaults)
        XCTAssertNil(reloaded.quickChatShortcut)
    }

    // MARK: - 2. Usage Display Projection Pure $ USD Contract (Zero Tokens / Models / Cache Hit Rate)

    func testUsageDisplayProjectionPureUSDAndPerBotShare() throws {
        let periodJSON = """
        {
          "total": {"request_count": 10, "input_tokens": 5000, "cache_write_tokens": 0, "cache_read_tokens": 2000, "output_tokens": 1200, "cache_hit_rate": 0.4, "cost_usd_micros": 2500000},
          "chat_main": {"request_count": 8, "input_tokens": 4000, "cache_write_tokens": 0, "cache_read_tokens": 1600, "output_tokens": 1000, "cache_hit_rate": 0.4, "cost_usd_micros": 2000000},
          "background": {"request_count": 2, "input_tokens": 1000, "cache_write_tokens": 0, "cache_read_tokens": 400, "output_tokens": 200, "cache_hit_rate": 0.4, "cost_usd_micros": 500000},
          "by_bot": [
            {"bot_id": "bot-a", "bot_name": "Research", "summary": {"request_count": 2, "input_tokens": 1000, "cache_write_tokens": 0, "cache_read_tokens": 0, "output_tokens": 200, "cache_hit_rate": 0, "cost_usd_micros": 500000}},
            {"bot_id": "bot-b", "bot_name": "Coder", "summary": {"request_count": 8, "input_tokens": 4000, "cache_write_tokens": 0, "cache_read_tokens": 2000, "output_tokens": 1000, "cache_hit_rate": 0.5, "cost_usd_micros": 2000000}}
          ]
        }
        """
        let period = try FairyJSON.decoder.decode(UsagePeriodSummaryDTO.self, from: Data(periodJSON.utf8))

        let projection = UsageDisplayProjection.build(from: period)
        XCTAssertEqual(projection.totalFormattedUSD, "$2.50")
        XCTAssertEqual(projection.chatFormattedUSD, "$2.00")
        XCTAssertEqual(projection.backgroundFormattedUSD, "$0.50")
        XCTAssertEqual(projection.botRows.count, 2)
        XCTAssertEqual(projection.botRows[0].botName, "Coder")
        XCTAssertEqual(projection.botRows[0].formattedUSD, "$2.00")
        XCTAssertEqual(projection.botRows[0].formattedPercent, "80%")
        XCTAssertEqual(projection.botRows[1].botName, "Research")
        XCTAssertEqual(projection.botRows[1].formattedPercent, "20%")
    }

    // MARK: - 3. V2.20 Permissions Anti-Escalation, Zero-Prompt Probes & Warning NSAlert Default Cancel Focus

    @MainActor
    func testPermissionsV220AntiEscalationZeroPromptProbesAndDefaultCancelAlert() {
        let suite = "com.eloxt.fairy.tests.perms.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        // Legacy partial config: allowOpenResource = true, allowShellExec = false, actionsUnifiedV220 = false
        // MUST NOT silently escalate allowShellExec!
        var legacy = LocalToolsPermissionsConfig(
            allowFileWrite: false,
            allowOpenResource: true,
            allowShellExec: false,
            actionsUnifiedV220: false
        )
        legacy.normalizeLegacyWithoutEscalation()
        XCTAssertFalse(legacy.actionsUnifiedV220)
        XCTAssertFalse(legacy.allowShellExec)
        XCTAssertFalse(legacy.actionsUnifiedEnabled)
        XCTAssertTrue(legacy.hasLegacyPartialActions)

        // Confirmed unified enable sets actionsUnifiedV220 = true and enables all 3 capabilities.
        legacy.applyUnifiedActionsToggle(true)
        XCTAssertTrue(legacy.actionsUnifiedV220)
        XCTAssertTrue(legacy.allowFileWrite)
        XCTAssertTrue(legacy.allowOpenResource)
        XCTAssertTrue(legacy.allowShellExec)
        XCTAssertTrue(legacy.actionsUnifiedEnabled)
        XCTAssertFalse(legacy.hasLegacyPartialActions)

        // Home path redaction formatting (`~/`).
        XCTAssertEqual(
            LocalToolsPermissionsConfig.formatDisplayPath("/Users/alice/Projects/fairy", homePath: "/Users/alice"),
            "~/Projects/fairy"
        )
        XCTAssertEqual(
            LocalToolsPermissionsConfig.formatDisplayPath("/Users/alice", homePath: "/Users/alice"),
            "~"
        )
        XCTAssertEqual(
            LocalToolsPermissionsConfig.formatDisplayPath("/tmp/shared", homePath: "/Users/alice"),
            "/tmp/shared"
        )

        // Store zero-prompt probe refresh & directory management.
        let probe = MockPermissionProbe()
        probe.accessibilityGranted = true
        probe.screenRecordingGranted = false
        let store = LocalPermissionsStore(userID: "u-perm", defaults: defaults, probe: probe)
        XCTAssertTrue(store.isAccessibilityTrusted)
        XCTAssertFalse(store.isScreenRecordingGranted)

        probe.screenRecordingGranted = true
        store.refreshSystemPermissionStatus()
        XCTAssertTrue(store.isScreenRecordingGranted)

        store.addAuthorizedDirectory("/tmp/fairy-work")
        store.addAuthorizedDirectory("/tmp/fairy-work") // deduplicated
        XCTAssertEqual(store.config.authorizedDirs.count, 1)
        store.openPrivacyPane(.accessibility)
        store.openPrivacyPane(.screenCapture)
        XCTAssertEqual(probe.openedPanes, [.accessibility, .screenCapture])

        // Warning NSAlert locks default focus ("\r") strictly to Cancel (button 0).
        let l10n = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        l10n.setPreference(.en)
        let alert = UnifiedActionsWarningAlertFactory.makeAlert(l10n: l10n)
        XCTAssertEqual(alert.alertStyle, .warning)
        XCTAssertEqual(alert.buttons.count, 2)
        XCTAssertEqual(alert.buttons[0].title, "Cancel")
        XCTAssertEqual(alert.buttons[0].keyEquivalent, "\r")
        XCTAssertEqual(alert.buttons[1].keyEquivalent, "")
        XCTAssertTrue(alert.buttons[1].hasDestructiveAction)
    }

    // MARK: - 4. 5-Surface Zero-Restart Bilingual Hot-Switch (Preserving Draft & Unread State)

    @MainActor
    func testFiveSurfaceZeroRestartBilingualHotSwitchPreservesState() {
        let suite = "com.eloxt.fairy.tests.hotswitch.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        let l10n = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        l10n.setPreference(.en)

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: l10n,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        let shortcuts = ShortcutCoordinator(defaults: defaults)
        let mainVC = MainWindowController(session: session, defaults: defaults)
        let now = Date()
        let bot = BotDTO(
            id: "bot-hot",
            userID: "u-1",
            name: "Fairy",
            isDefault: true,
            unreadCount: 4,
            createdAt: now,
            updatedAt: now
        )
        mainVC.workspaceStore.seedForPreviewOrTest(bots: [bot], selectedBotID: bot.id)
        mainVC.workspaceStore.threadStore.state(for: bot.id).draftText = "Unsent bilingual draft"

        let registry = WindowRegistry(
            session: session,
            mainWindowController: mainVC,
            shortcutCoordinator: shortcuts,
            defaults: defaults,
            installSystemStatusItem: false
        )
        defer { registry.tearDownForLogout() }

        let popout = registry.openPopoutWindow(
            forBotID: bot.id,
            screenVisibleFrameOverride: CGRect(x: 0, y: 0, width: 1440, height: 900)
        )
        let settings = registry.openSettings(initialTab: .general)
        let connections = ConnectionsModalController(session: session)
        let delegate = AppDelegate(session: session, shortcutCoordinator: shortcuts)

        // Verify English across all surfaces initially.
        XCTAssertEqual(settings.window?.title, "Settings")
        XCTAssertEqual(connections.window?.title, "Connections")
        XCTAssertEqual(registry.statusBarController?.lastSnapshot?.showMainWindowTitle, "Show Main Window (4)")
        let enMenuTitles = delegate.buildMainMenu().items.compactMap { $0.submenu?.title }
        XCTAssertTrue(enMenuTitles.contains("File"))
        XCTAssertTrue(enMenuTitles.contains("Edit"))

        // Switch to Simplified Chinese in a single synchronous cycle -> ZERO restart!
        l10n.setPreference(.zhCN)

        // Surface 1 & 2: Main window & Popout window preserve draft text & scroll state.
        XCTAssertEqual(mainVC.workspaceStore.threadStore.state(for: bot.id).draftText, "Unsent bilingual draft")
        XCTAssertEqual(popout.workspaceStore.threadStore.state(for: bot.id).draftText, "Unsent bilingual draft")

        // Surface 3: Settings & Connections window titles switched immediately to Chinese.
        XCTAssertTrue(FairyL10n.containsHan(settings.window?.title ?? ""))
        XCTAssertTrue(FairyL10n.containsHan(connections.window?.title ?? ""))

        // Surface 4: Native Main Menu switched immediately to Chinese.
        let zhMenuTitles = delegate.buildMainMenu().items.compactMap { $0.submenu?.title }
        XCTAssertTrue(zhMenuTitles.contains(where: { FairyL10n.containsHan($0) }))

        // Surface 5: StatusBar menu switched immediately to Chinese while preserving exact unread count (4).
        let zhStatusMain = registry.statusBarController?.lastSnapshot?.showMainWindowTitle ?? ""
        XCTAssertTrue(FairyL10n.containsHan(zhStatusMain))
        XCTAssertTrue(zhStatusMain.hasSuffix("(4)"))

        // Switch back to English cleanly.
        l10n.setPreference(.en)
        XCTAssertEqual(settings.window?.title, "Settings")
        XCTAssertEqual(connections.window?.title, "Connections")
        XCTAssertEqual(registry.statusBarController?.lastSnapshot?.showMainWindowTitle, "Show Main Window (4)")
        XCTAssertEqual(mainVC.workspaceStore.threadStore.state(for: bot.id).draftText, "Unsent bilingual draft")
    }

    private func collectKeyEquivalents(from menu: NSMenu) -> [String] {
        collectKeyEquivalentPairs(from: menu).map { $0.split(separator: ":").last.map(String.init) ?? "" }
    }

    private func collectKeyEquivalentPairs(from menu: NSMenu) -> [String] {
        var keys: [String] = []
        for item in menu.items {
            if !item.keyEquivalent.isEmpty {
                keys.append("\(item.title):\(item.keyEquivalent)")
            }
            if let sub = item.submenu {
                keys.append(contentsOf: collectKeyEquivalentPairs(from: sub))
            }
        }
        return keys
    }
}
