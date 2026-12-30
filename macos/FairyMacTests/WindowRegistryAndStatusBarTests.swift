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

    // MARK: - 2. UI&UX Q7 <820pt Popout Inspector Expansion, Restore & Overlay Drawer Fallback

    func testPopoutInspectorQ7ExpansionRestoreAndOverlayDrawerFallback() {
        // Case A: Window >= 820pt -> inline split without resizing window.
        var wideModel = PopoutInspectorLayoutModel()
        let wideFrame = CGRect(x: 100, y: 100, width: 900, height: 680)
        let bigScreen = CGRect(x: 0, y: 0, width: 1600, height: 1000)
        let wideDecision = wideModel.openInspector(currentFrame: wideFrame, screenVisibleFrame: bigScreen)
        XCTAssertEqual(wideDecision.mode, .splitInline)
        XCTAssertEqual(wideDecision.targetWindowFrame.width, 900)
        XCTAssertEqual(wideDecision.resultingChatWidth, 600)

        // Case B: Default 760pt (<820pt) on wide screen -> auto-expands to 1060pt and restores 760pt on close.
        var expandModel = PopoutInspectorLayoutModel()
        let narrowFrame = CGRect(x: 100, y: 100, width: 760, height: 680)
        let expandDecision = expandModel.openInspector(currentFrame: narrowFrame, screenVisibleFrame: bigScreen)
        XCTAssertEqual(expandDecision.mode, .splitExpanded(savedFrame: narrowFrame, userResized: false))
        XCTAssertEqual(expandDecision.targetWindowFrame.width, 1060)
        XCTAssertGreaterThanOrEqual(expandDecision.resultingChatWidth, 424)

        let closeDecision = expandModel.closeInspector(
            currentFrame: expandDecision.targetWindowFrame,
            screenVisibleFrame: bigScreen
        )
        XCTAssertEqual(closeDecision.mode, .closed)
        XCTAssertEqual(closeDecision.targetWindowFrame.width, 760)
        XCTAssertEqual(closeDecision.targetWindowFrame.origin.x, 100)

        // Case C: Window < 820pt on constrained screen (e.g. 960pt wide) -> 300pt right Overlay Drawer; chat stays >= 424pt.
        var drawerModel = PopoutInspectorLayoutModel()
        let tightScreen = CGRect(x: 0, y: 0, width: 960, height: 700)
        let drawerDecision = drawerModel.openInspector(currentFrame: narrowFrame, screenVisibleFrame: tightScreen)
        XCTAssertEqual(drawerDecision.mode, .overlayDrawer)
        XCTAssertEqual(drawerDecision.targetWindowFrame.width, 760)
        XCTAssertEqual(drawerDecision.resultingChatWidth, 760)
        XCTAssertEqual(drawerDecision.inspectorWidth, 300)

        // R2 P1-3 Case D: Right-edge expansion restores BOTH origin.x and width on close (no left-drift).
        var rightEdgeModel = PopoutInspectorLayoutModel()
        let screen1440 = CGRect(x: 0, y: 0, width: 1440, height: 900)
        let rightEdgeFrame = CGRect(x: 680, y: 100, width: 760, height: 680)
        let rightExpanded = rightEdgeModel.openInspector(currentFrame: rightEdgeFrame, screenVisibleFrame: screen1440)
        XCTAssertEqual(rightExpanded.targetWindowFrame.origin.x, 380)
        XCTAssertEqual(rightExpanded.targetWindowFrame.width, 1060)
        let rightRestored = rightEdgeModel.closeInspector(
            currentFrame: rightExpanded.targetWindowFrame,
            screenVisibleFrame: screen1440
        )
        XCTAssertEqual(rightRestored.targetWindowFrame.origin.x, 680)
        XCTAssertEqual(rightRestored.targetWindowFrame.width, 760)

        // R2 P1-3 Case E: Manual user drag-resize while expanded preserves user's new width on close,
        // and dragging below 820pt transitions cleanly to .overlayDrawer (and back to .splitInline >= 820pt).
        var resizeModel = PopoutInspectorLayoutModel()
        let expanded = resizeModel.openInspector(currentFrame: rightEdgeFrame, screenVisibleFrame: screen1440)
        let programmaticResult = resizeModel.handleWindowResize(newFrame: expanded.targetWindowFrame, isProgrammatic: true)
        XCTAssertEqual(programmaticResult, .splitExpanded(savedFrame: rightEdgeFrame, userResized: false))

        let userWiderFrame = CGRect(x: 380, y: 100, width: 980, height: 680)
        let userResizedMode = resizeModel.handleWindowResize(newFrame: userWiderFrame, isProgrammatic: false)
        XCTAssertEqual(userResizedMode, .splitExpanded(savedFrame: rightEdgeFrame, userResized: true))
        let closeAfterUserResize = resizeModel.closeInspector(currentFrame: userWiderFrame, screenVisibleFrame: screen1440)
        XCTAssertEqual(closeAfterUserResize.targetWindowFrame.width, 980)
        XCTAssertEqual(closeAfterUserResize.targetWindowFrame.origin.x, 380)

        var dynamicModel = PopoutInspectorLayoutModel()
        _ = dynamicModel.openInspector(currentFrame: wideFrame, screenVisibleFrame: bigScreen)
        XCTAssertEqual(dynamicModel.mode, .splitInline)
        let narrowed = dynamicModel.handleWindowResize(newFrame: CGRect(x: 100, y: 100, width: 700, height: 680), isProgrammatic: false)
        XCTAssertEqual(narrowed, .overlayDrawer)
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
