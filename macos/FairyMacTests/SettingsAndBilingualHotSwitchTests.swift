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

    // MARK: - 1. Strictly 5 Settings Tabs, NSToolbar (.preference), 560pt Width & Layered Esc with Shortcut Recording Mutual Exclusion

    @MainActor
    func testSettingsWindowStrictlyFiveTabsFixedSizeAndRecordingMutualExclusion() {
        XCTAssertEqual(SettingsTab.allCases, [.general, .account, .memory, .usage, .permissions])
        XCTAssertEqual(SettingsTab.allCases.count, 5, "Settings must have strictly 5 tabs (zero Connections/Admin tabs)")
        XCTAssertEqual(SettingsWindowController.windowWidth, 560)
        XCTAssertEqual(SettingsWindowController.minContentHeight, 340)
        XCTAssertEqual(SettingsWindowController.maxContentHeight, 680)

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

        XCTAssertEqual(settingsVC.window?.toolbarStyle, .preference)
        XCTAssertEqual(settingsVC.window?.toolbar?.items.count, 5)
        XCTAssertEqual(settingsVC.window?.titleVisibility, .visible)
        XCTAssertEqual(settingsVC.window?.titlebarAppearsTransparent, false)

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

        // R2 P1-1: Tab switch and windowDidResignKey cancel active shortcut recording cleanly.
        shortcuts.beginRecording(slot: .quickChat)
        XCTAssertTrue(shortcuts.isRecordingShortcut)
        settingsVC.selectTab(.account)
        XCTAssertFalse(shortcuts.isRecordingShortcut, "Switching Settings tabs must cancel shortcut recording")

        shortcuts.beginRecording(slot: .toggleMainWindow)
        XCTAssertTrue(shortcuts.isRecordingShortcut)
        settingsVC.windowDidResignKey(Notification(name: NSWindow.didResignKeyNotification, object: settingsVC.window))
        XCTAssertFalse(shortcuts.isRecordingShortcut, "Resigning key window must cancel shortcut recording")

        // R2 P1-1: Key capture guard rejects non-key or foreign-window events.
        let winA = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 200, height: 200), styleMask: [.titled], backing: .buffered, defer: false)
        let winB = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 200, height: 200), styleMask: [.titled], backing: .buffered, defer: false)
        XCTAssertTrue(ShortcutKeyCaptureGuard.shouldIntercept(isRecordingActive: true, hostWindow: winA, isHostWindowKey: true, eventWindow: winA))
        XCTAssertFalse(ShortcutKeyCaptureGuard.shouldIntercept(isRecordingActive: true, hostWindow: winA, isHostWindowKey: false, eventWindow: winA))
        XCTAssertFalse(ShortcutKeyCaptureGuard.shouldIntercept(isRecordingActive: true, hostWindow: winA, isHostWindowKey: true, eventWindow: winB))
        XCTAssertFalse(ShortcutKeyCaptureGuard.shouldIntercept(isRecordingActive: false, hostWindow: winA, isHostWindowKey: true, eventWindow: winA))

        // R2 P2-4: Edit menu keeps Cmd+K and does NOT bind conflicting Cmd+Shift+F.
        let editMenu = normalMenu.items.compactMap(\.submenu).first(where: { $0.title == "Edit" })
        XCTAssertNotNil(editMenu)
        let hasCmdShiftF = editMenu?.items.contains(where: {
            $0.keyEquivalent.lowercased() == "f" && $0.keyEquivalentModifierMask.contains(.shift)
        }) ?? false
        XCTAssertFalse(hasCmdShiftF, "Edit menu must not bind Cmd+Shift+F which conflicts with global Toggle Main Window")

        // R2 P2-6: LanguageCoordinator.displayTitle(for:) binds to xcstrings with Endonyms.
        l10n.setPreference(.en)
        XCTAssertEqual(l10n.displayTitle(for: .system), "System")
        XCTAssertEqual(l10n.displayTitle(for: .zhCN), "简体中文")
        XCTAssertEqual(l10n.displayTitle(for: .en), "English")
        l10n.setPreference(.zhCN)
        XCTAssertEqual(l10n.displayTitle(for: .system), "跟随系统")
        XCTAssertEqual(l10n.displayTitle(for: .zhCN), "简体中文")
        XCTAssertEqual(l10n.displayTitle(for: .en), "English")
    }

    // MARK: - 1b. R2 P2-2: Account Avatar 2 MiB Off-Main-Actor Limit

    func testAccountAvatarFileLoaderEnforcesTwoMiBLimit() async throws {
        let tempDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-avatar-limit-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: tempDir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let oversizedURL = tempDir.appendingPathComponent("huge.png")
        let oversizedData = Data(repeating: 0xAA, count: AccountAvatarFileLoader.maxAvatarBytes + 1)
        try oversizedData.write(to: oversizedURL)

        do {
            _ = try await AccountAvatarFileLoader.load(from: oversizedURL)
            XCTFail("Oversized avatar (> 2 MiB) must be rejected before upload")
        } catch let AccountAvatarLoadError.exceedsMaxSize(byteCount, maxBytes) {
            XCTAssertEqual(byteCount, AccountAvatarFileLoader.maxAvatarBytes + 1)
            XCTAssertEqual(maxBytes, 2 * 1024 * 1024)
        }

        let smallURL = tempDir.appendingPathComponent("ok.webp")
        let smallData = Data([0x52, 0x49, 0x46, 0x46, 0x04, 0x00, 0x00, 0x00, 0x57, 0x45, 0x42, 0x50])
        try smallData.write(to: smallURL)
        let loaded = try await AccountAvatarFileLoader.load(from: smallURL)
        XCTAssertEqual(loaded.data, smallData)
        XCTAssertEqual(loaded.contentType, "image/webp")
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

        // Confirmed unified enable sets actionsUnifiedV220 = true and enables all unified local action capabilities.
        legacy.applyUnifiedActionsToggle(true)
        XCTAssertTrue(legacy.actionsUnifiedV220)
        XCTAssertTrue(legacy.allowFileWrite)
        XCTAssertTrue(legacy.allowOpenResource)
        XCTAssertTrue(legacy.allowShellExec)
        XCTAssertTrue(legacy.allowBrowserAutomation)
        XCTAssertTrue(legacy.actionsUnifiedEnabled)
        XCTAssertFalse(legacy.hasLegacyPartialActions)

        // Legacy JSON containing `authorized_dirs` and `browser_control_mode` decodes cleanly without throwing.
        let legacyJSON = Data(#"{"permission_mode":"tiered","authorized_dirs":["/tmp/old"],"browser_control_mode":"user_extension","allow_browser_automation":true}"#.utf8)
        var decodedLegacy = try! JSONDecoder().decode(LocalToolsPermissionsConfig.self, from: legacyJSON)
        decodedLegacy.normalizeLegacyWithoutEscalation()
        XCTAssertFalse(decodedLegacy.actionsUnifiedEnabled)
        XCTAssertFalse(decodedLegacy.allowBrowserAutomation)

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

        store.setActionsUnified(true)
        XCTAssertTrue(store.config.actionsUnifiedEnabled)
        XCTAssertTrue(store.config.allowBrowserAutomation)
        store.setActionsUnified(false)
        XCTAssertFalse(store.config.actionsUnifiedEnabled)
        XCTAssertFalse(store.config.allowBrowserAutomation)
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

        // Verify English across all surfaces initially (Settings window title tracks active NSToolbar tab).
        XCTAssertEqual(settings.window?.title, "General")
        XCTAssertEqual(settings.window?.toolbar?.items.map(\.label), ["General", "Account", "Memory", "Usage", "Permissions"])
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

        // Surface 3: Settings title + all 5 NSToolbar items & Connections window title switched immediately to Chinese.
        XCTAssertTrue(FairyL10n.containsHan(settings.window?.title ?? ""))
        for item in settings.window?.toolbar?.items ?? [] {
            XCTAssertTrue(FairyL10n.containsHan(item.label), "Toolbar item \(item.itemIdentifier.rawValue) must hot-switch to Chinese")
        }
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
        XCTAssertEqual(settings.window?.title, "General")
        XCTAssertEqual(settings.window?.toolbar?.items.map(\.label), ["General", "Account", "Memory", "Usage", "Permissions"])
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
