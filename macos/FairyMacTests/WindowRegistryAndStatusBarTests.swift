import AppKit
import FairyCore
import Foundation
import XCTest
@testable import Fairy

final class WindowRegistryAndStatusBarTests: XCTestCase {
    @MainActor
    private func makeTestEnvironment() -> (AppSessionController, WorkspaceStore, ShortcutCoordinator, String) {
        let suite = "com.eloxt.fairy.tests.windows.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        let l10n = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: l10n,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        let workspace = WorkspaceStore(session: session)
        let now = Date()
        let botA = BotDTO(
            id: "bot-a",
            userID: "u-1",
            name: "Alpha",
            avatarIcon: "clover",
            avatarColor: "graphite",
            isDefault: true,
            unreadCount: 2,
            createdAt: now,
            updatedAt: now
        )
        let botB = BotDTO(
            id: "bot-b",
            userID: "u-1",
            name: "Beta",
            avatarIcon: "flame",
            avatarColor: "amber",
            unreadCount: 3,
            createdAt: now,
            updatedAt: now
        )
        workspace.seedForPreviewOrTest(bots: [botA, botB], selectedBotID: botA.id)
        let shortcuts = ShortcutCoordinator(defaults: defaults)
        return (session, workspace, shortcuts, suite)
    }

    // MARK: - 1. Single-Bot Popout Focus Deduplication, Cascade (+28, -28) & Shared BotThreadState

    @MainActor
    func testWindowRegistryFocusDeduplicationCascadeAndSharedThreadState() {
        let (session, _, shortcuts, suite) = makeTestEnvironment()
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        let defaults = UserDefaults(suiteName: suite)!
        let mainVC = MainWindowController(session: session, defaults: defaults)
        let now = Date()
        let botA = BotDTO(id: "bot-a", userID: "u-1", name: "Alpha", isDefault: true, createdAt: now, updatedAt: now)
        let botB = BotDTO(id: "bot-b", userID: "u-1", name: "Beta", createdAt: now, updatedAt: now)
        mainVC.workspaceStore.seedForPreviewOrTest(bots: [botA, botB], selectedBotID: botA.id)

        let registry = WindowRegistry(
            session: session,
            mainWindowController: mainVC,
            shortcutCoordinator: shortcuts,
            defaults: defaults,
            installSystemStatusItem: false
        )
        defer { registry.tearDownForLogout() }

        let screen = CGRect(x: 0, y: 0, width: 1600, height: 1000)
        let popA1 = registry.openPopoutWindow(forBotID: "bot-a", screenVisibleFrameOverride: screen)
        let popA2 = registry.openPopoutWindow(forBotID: "bot-a", screenVisibleFrameOverride: screen)

        // Focus deduplication: exact same controller instance, count remains 1.
        XCTAssertTrue(popA1 === popA2, "Re-opening same bot popout must reuse existing window controller")
        XCTAssertEqual(registry.popoutWindowsByBotID.count, 1)

        // Second bot popout cascades by (+28pt X, -28pt Y).
        let popB = registry.openPopoutWindow(forBotID: "bot-b", screenVisibleFrameOverride: screen)
        XCTAssertEqual(registry.popoutWindowsByBotID.count, 2)
        if let fA = popA1.window?.frame, let fB = popB.window?.frame {
            XCTAssertEqual(fB.origin.x - fA.origin.x, 28, accuracy: 1.0)
            XCTAssertEqual(fB.origin.y - fA.origin.y, -28, accuracy: 1.0)
        } else {
            XCTFail("Popout windows must have valid frames")
        }

        // Shared BotThreadState identity between MainWindow and PopoutBotWindow.
        let mainState = mainVC.workspaceStore.threadStore.state(for: "bot-a")
        let popState = popA1.workspaceStore.threadStore.state(for: "bot-a")
        XCTAssertTrue(mainState === popState, "Popout window must share identical BotThreadState instance")
        mainState.draftText = "Shared live draft"
        XCTAssertEqual(popState.draftText, "Shared live draft")
    }

    // MARK: - 2. V4.2.1 Pure Inline Popout Inspector Squeeze (Zero Window Resize, Zero Overlay Drawer)

    func testPopoutInspectorQ7ExpansionRestoreAndOverlayDrawerFallback() {
        let bigScreen = CGRect(x: 0, y: 0, width: 1600, height: 1000)

        // Case A: Wide window (900pt) -> pure inline 300pt inspector, 600pt chat, ZERO window resize.
        var wideModel = PopoutInspectorLayoutModel()
        let wideFrame = CGRect(x: 100, y: 100, width: 900, height: 680)
        let wideDecision = wideModel.openInspector(currentFrame: wideFrame, screenVisibleFrame: bigScreen)
        XCTAssertEqual(wideDecision.mode, .splitInline)
        XCTAssertEqual(wideDecision.targetWindowFrame, wideFrame)
        XCTAssertEqual(wideDecision.inspectorWidth, 300)
        XCTAssertEqual(wideDecision.resultingChatWidth, 600)

        // Case B: Default 760pt popout -> pure inline 300pt inspector, 460pt chat, ZERO window resize.
        var standardModel = PopoutInspectorLayoutModel()
        let standardFrame = CGRect(x: 100, y: 100, width: 760, height: 680)
        let standardDecision = standardModel.openInspector(currentFrame: standardFrame, screenVisibleFrame: bigScreen)
        XCTAssertEqual(standardDecision.mode, .splitInline)
        XCTAssertEqual(standardDecision.targetWindowFrame, standardFrame)
        XCTAssertEqual(standardDecision.inspectorWidth, 300)
        XCTAssertEqual(standardDecision.resultingChatWidth, 460)

        let closeDecision = standardModel.closeInspector(
            currentFrame: standardFrame,
            screenVisibleFrame: bigScreen
        )
        XCTAssertEqual(closeDecision.mode, .closed)
        XCTAssertEqual(closeDecision.targetWindowFrame, standardFrame)

        // Case C: Compact 540pt popout (520..599pt) -> proportionally tightened inline inspector (220..240pt), ZERO window resize.
        var compactModel = PopoutInspectorLayoutModel()
        let compactFrame = CGRect(x: 120, y: 100, width: 540, height: 680)
        let compactDecision = compactModel.openInspector(currentFrame: compactFrame, screenVisibleFrame: bigScreen)
        XCTAssertEqual(compactDecision.mode, .splitInline)
        XCTAssertEqual(compactDecision.targetWindowFrame, compactFrame)
        XCTAssertGreaterThanOrEqual(compactDecision.inspectorWidth, 220)
        XCTAssertLessThanOrEqual(compactDecision.inspectorWidth, 240)
        XCTAssertEqual(compactDecision.resultingChatWidth, compactFrame.width - compactDecision.inspectorWidth, accuracy: 0.5)

        // Case D: Dynamic resize always remains pure .splitInline (never flips to overlay drawer).
        var dynamicModel = PopoutInspectorLayoutModel()
        _ = dynamicModel.openInspector(currentFrame: wideFrame, screenVisibleFrame: bigScreen)
        XCTAssertEqual(dynamicModel.mode, .splitInline)
        let narrowed = dynamicModel.handleWindowResize(newFrame: CGRect(x: 100, y: 100, width: 560, height: 680), isProgrammatic: false)
        XCTAssertEqual(narrowed, .splitInline)
        let widened = dynamicModel.handleWindowResize(newFrame: CGRect(x: 100, y: 100, width: 860, height: 680), isProgrammatic: false)
        XCTAssertEqual(widened, .splitInline)
    }

    // MARK: - 2b. R2 P1-2: Deleted Bot Auto-Closes Popout Window & Unregisters WindowRegistry

    @MainActor
    func testDeletingBotAutoClosesPopoutWindowAndUnregistersRegistry() async throws {
        let (session, _, shortcuts, suite) = makeTestEnvironment()
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        let defaults = UserDefaults(suiteName: suite)!
        let mainVC = MainWindowController(session: session, defaults: defaults)
        let now = Date()
        let botA = BotDTO(id: "bot-a", userID: "u-1", name: "Alpha", isDefault: true, createdAt: now, updatedAt: now)
        let botB = BotDTO(id: "bot-b", userID: "u-1", name: "Beta", createdAt: now, updatedAt: now)
        mainVC.workspaceStore.seedForPreviewOrTest(bots: [botA, botB], selectedBotID: botA.id)

        let registry = WindowRegistry(
            session: session,
            mainWindowController: mainVC,
            shortcutCoordinator: shortcuts,
            defaults: defaults,
            installSystemStatusItem: false
        )
        defer { registry.tearDownForLogout() }

        let screen = CGRect(x: 0, y: 0, width: 1440, height: 900)
        let popB = registry.openPopoutWindow(forBotID: "bot-b", screenVisibleFrameOverride: screen)
        XCTAssertNotNil(registry.popoutWindowsByBotID["bot-b"])

        // Simulate bot-b deletion from WorkspaceStore (e.g., deleted in MainWindow Inspector).
        mainVC.workspaceStore.seedForPreviewOrTest(bots: [botA], selectedBotID: botA.id)

        for _ in 0..<40 where registry.popoutWindowsByBotID["bot-b"] != nil {
            try await Task.sleep(nanoseconds: 10_000_000)
        }

        XCTAssertNil(registry.popoutWindowsByBotID["bot-b"], "Deleting a bot must automatically unregister its popout window")
        XCTAssertFalse(popB.window?.isVisible ?? true, "Deleted bot popout window must close automatically")
    }

    // MARK: - 3. StatusBar Template Icon (Zero Text) & Dynamic Bilingual Menu Snapshot

    @MainActor
    func testStatusBarMenuSnapshotDynamicUnreadShortcutAndBilingualSwitch() {
        let (session, workspace, shortcuts, suite) = makeTestEnvironment()
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        session.languageCoordinator.setPreference(.en)

        let controller = StatusBarController(
            session: session,
            workspaceStore: workspace,
            shortcutCoordinator: shortcuts,
            installSystemStatusItem: false
        )

        // Unread count = 2 + 3 = 5 -> "(5)" suffix; default QuickChat shortcut -> "⌥Space".
        let enSnap = controller.lastSnapshot
        XCTAssertEqual(enSnap?.showMainWindowTitle, "Show Main Window (5)")
        XCTAssertEqual(enSnap?.quickChatTitle, "Quick Chat  ⌥Space")
        XCTAssertEqual(enSnap?.checkUpdatesTitle, "Check for Updates...")
        XCTAssertEqual(enSnap?.quitTitle, "Quit Fairy")

        // Clearing QuickChat shortcut removes suffix cleanly.
        shortcuts.setShortcut(nil, for: .quickChat)
        controller.rebuildMenu()
        XCTAssertEqual(controller.lastSnapshot?.quickChatTitle, "Quick Chat")

        // Zero-restart switch to Chinese preserves exact unread count (5).
        session.languageCoordinator.setPreference(.zhCN)
        let zhSnap = controller.lastSnapshot
        XCTAssertNotNil(zhSnap)
        XCTAssertTrue(zhSnap!.showMainWindowTitle.hasSuffix("(5)"))
        XCTAssertTrue(FairyL10n.containsHan(zhSnap!.showMainWindowTitle))
        XCTAssertTrue(FairyL10n.containsHan(zhSnap!.quitTitle))

        // Zero unread removes "(N)" badge suffix.
        let zeroA = BotDTO(id: "bot-a", userID: "u-1", name: "Alpha", isDefault: true, unreadCount: 0, createdAt: Date(), updatedAt: Date())
        let zeroB = BotDTO(id: "bot-b", userID: "u-1", name: "Beta", unreadCount: 0, createdAt: Date(), updatedAt: Date())
        workspace.seedForPreviewOrTest(bots: [zeroA, zeroB], selectedBotID: zeroA.id)
        controller.rebuildMenu()
        XCTAssertFalse(controller.lastSnapshot?.showMainWindowTitle.contains("(") ?? true)
    }
}
