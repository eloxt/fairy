import AppKit
import FairyCore
import Foundation

/// Central `@MainActor` coordinator managing FairyMac's complete authenticated window graph:
/// - Main 3-column workspace window (`MainWindowController`)
/// - Single-bot popout windows (`PopoutBotWindowController`) with strict focus deduplication & `(+28, -28)` cascade
/// - Native 5-Tab Settings window (`SettingsWindowController`)
/// - Independent Connections Modal (`ConnectionsModalController`) with lazy `/v1/connections` loading
/// - Floating Spotlight Search panel (`SpotlightSearchPanel`)
/// - Menu bar `NSStatusItem` (`StatusBarController`)
@MainActor
public final class WindowRegistry {
    public let session: AppSessionController
    public let mainWindowController: MainWindowController
    public let shortcutCoordinator: ShortcutCoordinator
    public let permissionsStore: LocalPermissionsStore

    public private(set) var popoutWindowsByBotID: [String: PopoutBotWindowController] = [:]
    public private(set) var settingsWindowController: SettingsWindowController?
    public private(set) var connectionsModalController: ConnectionsModalController?
    public private(set) var spotlightSearchPanel: SpotlightSearchPanel?
    public private(set) var statusBarController: StatusBarController?

    private var popoutCascadeCounter: Int = 0
    private let installSystemStatusItem: Bool

    public var workspaceStore: WorkspaceStore {
        mainWindowController.workspaceStore
    }

    public init(
        session: AppSessionController,
        mainWindowController: MainWindowController? = nil,
        shortcutCoordinator: ShortcutCoordinator = .shared,
        permissionsStore: LocalPermissionsStore? = nil,
        defaults: UserDefaults = .standard,
        installSystemStatusItem: Bool = true
    ) {
        self.session = session
        self.mainWindowController = mainWindowController ?? MainWindowController(session: session, defaults: defaults)
        self.shortcutCoordinator = shortcutCoordinator
        self.permissionsStore = permissionsStore ?? LocalPermissionsStore(
            userID: session.effectiveUserID ?? "default",
            defaults: defaults
        )
        self.installSystemStatusItem = installSystemStatusItem

        wireMainWindowCallbacks()
        installStatusBar()
    }

    private func wireMainWindowCallbacks() {
        mainWindowController.onRequestOpenSettings = { [weak self] in
            self?.openSettings(initialTab: .general)
        }
        mainWindowController.onRequestOpenConnections = { [weak self] in
            self?.openConnections()
        }
        mainWindowController.onRequestOpenBotInNewWindow = { [weak self] botID in
            self?.openPopoutWindow(forBotID: botID)
        }
        mainWindowController.onRequestSpotlightSearch = { [weak self] in
            self?.openSpotlightSearch()
        }
    }

    private func installStatusBar() {
        let controller = StatusBarController(
            session: session,
            workspaceStore: workspaceStore,
            shortcutCoordinator: shortcutCoordinator,
            installSystemStatusItem: installSystemStatusItem
        )
        controller.onShowMainWindow = { [weak self] in
            self?.presentMainWindow()
        }
        controller.onOpenQuickChat = { [weak self] in
            self?.presentQuickChatFallback()
        }
        controller.onCheckForUpdates = { [weak self] in
            self?.presentCheckForUpdatesAlert()
        }
        controller.onQuit = {
            NSApp.terminate(nil)
        }
        statusBarController = controller
    }

    // MARK: - Main Workspace Window

    public func presentMainWindow() {
        mainWindowController.presentWorkspace()
    }

    // MARK: - Single-Bot Popout Windows (Focus Deduplication + Cascade)

    /// Opens a standalone popout window for `botID`, or brings the existing popout window to front
    /// (focus deduplication). New windows cascade by `(+28pt, -28pt)`.
    @discardableResult
    public func openPopoutWindow(
        forBotID botID: String,
        screenVisibleFrameOverride: CGRect? = nil
    ) -> PopoutBotWindowController {
        if let existing = popoutWindowsByBotID[botID] {
            existing.focusWindow()
            return existing
        }

        let visibleFrame = screenVisibleFrameOverride
            ?? mainWindowController.window?.screen?.visibleFrame
            ?? NSScreen.main?.visibleFrame
            ?? CGRect(x: 0, y: 0, width: 1440, height: 900)
        let cascadeFrame = PopoutWindowCascadeCalculator.frame(
            cascadeIndex: popoutCascadeCounter,
            anchorFrame: mainWindowController.window?.frame,
            screenVisibleFrame: visibleFrame
        )
        popoutCascadeCounter += 1

        let controller = PopoutBotWindowController(
            botID: botID,
            session: session,
            workspaceStore: workspaceStore,
            initialFrame: cascadeFrame
        )
        controller.onWindowClosed = { [weak self] closedBotID in
            self?.popoutWindowsByBotID.removeValue(forKey: closedBotID)
            if self?.popoutWindowsByBotID.isEmpty == true {
                self?.popoutCascadeCounter = 0
            }
        }
        popoutWindowsByBotID[botID] = controller
        controller.focusWindow()
        return controller
    }

    /// Returns the popout controller currently owning the key window, if any.
    public var activeKeyPopoutController: PopoutBotWindowController? {
        guard let keyWindow = NSApp?.keyWindow else { return nil }
        return popoutWindowsByBotID.values.first(where: { $0.window === keyWindow })
    }

    // MARK: - Modals & Settings

    @discardableResult
    public func openSettings(initialTab: SettingsTab? = nil) -> SettingsWindowController {
        if settingsWindowController == nil {
            let controller = SettingsWindowController(
                session: session,
                shortcutCoordinator: shortcutCoordinator,
                permissionsStore: permissionsStore
            )
            controller.onCheckForUpdates = { [weak self] in
                self?.presentCheckForUpdatesAlert()
            }
            settingsWindowController = controller
        }
        settingsWindowController?.present(initialTab: initialTab, relativeTo: mainWindowController.window)
        return settingsWindowController!
    }

    @discardableResult
    public func openConnections() -> ConnectionsModalController {
        if connectionsModalController == nil {
            connectionsModalController = ConnectionsModalController(session: session)
        }
        connectionsModalController?.present(relativeTo: mainWindowController.window)
        return connectionsModalController!
    }

    @discardableResult
    public func openSpotlightSearch() -> SpotlightSearchPanel {
        if spotlightSearchPanel == nil {
            let panel = SpotlightSearchPanel(session: session, workspace: workspaceStore)
            panel.onSelectBot = { [weak self] botID in
                self?.focusBotConversation(botID: botID)
            }
            panel.onSelectMessage = { [weak self] botID, messageID, seq in
                self?.jumpToMessage(botID: botID, messageID: messageID, seq: seq)
            }
            panel.onTriggerQuickAction = { [weak self] action in
                self?.executeSpotlightQuickAction(action)
            }
            spotlightSearchPanel = panel
        }
        let host = NSApp?.keyWindow ?? mainWindowController.window
        spotlightSearchPanel?.present(relativeTo: host)
        return spotlightSearchPanel!
    }

    public func openInChatFind() {
        if let popout = activeKeyPopoutController {
            popout.openInChatFind()
        } else {
            mainWindowController.openInChatFind()
        }
    }

    public func toggleInspector() {
        if let popout = activeKeyPopoutController {
            popout.toggleInspector()
        } else {
            mainWindowController.toggleInspector()
        }
    }

    public func toggleSidebar() {
        mainWindowController.toggleSidebar()
    }

    public func openNewAssistantSheet() {
        presentMainWindow()
        mainWindowController.openNewAssistantSheet()
    }

    // MARK: - Navigation & Deep Links

    public func focusBotConversation(botID: String) {
        if let existingPopout = popoutWindowsByBotID[botID] {
            existingPopout.focusWindow()
            return
        }
        workspaceStore.selectBot(botID)
        presentMainWindow()
    }

    public func jumpToMessage(botID: String, messageID: String, seq: Int64) {
        if let existingPopout = popoutWindowsByBotID[botID] {
            existingPopout.focusWindow()
            existingPopout.chatPaneController.jumpToMessage(messageID: messageID, seq: seq)
            return
        }
        workspaceStore.selectBot(botID)
        presentMainWindow()
        mainWindowController.splitViewController.chatPaneController.jumpToMessage(
            messageID: messageID,
            seq: seq
        )
    }

    @discardableResult
    public func handleOAuthCallback(url: URL) async -> OAuthCallbackResult? {
        guard OAuthCallbackParser.parse(url: url) != nil else {
            return nil
        }
        let modal = openConnections()
        return await modal.handleExternalOAuthCallback(url: url)
    }

    private func executeSpotlightQuickAction(_ action: SpotlightQuickActionKind) {
        switch action {
        case .newAssistant:
            openNewAssistantSheet()
        case .openConnections:
            openConnections()
        case .openSettings:
            openSettings(initialTab: .general)
        case .openAdminConsole:
            Task { @MainActor [weak self] in
                _ = try? await self?.workspaceStore.openAdminConsole()
            }
        }
    }

    private func presentQuickChatFallback() {
        // M1-W4 mounts the dedicated QuickChat floating panel; until then, focus main workspace cleanly.
        presentMainWindow()
    }

    public func presentCheckForUpdatesAlert() {
        let l10n = session.languageCoordinator
        let alert = NSAlert()
        alert.alertStyle = .informational
        alert.messageText = l10n.localized("updates.check.title")
        let version = Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String ?? "4.0.0"
        alert.informativeText = l10n.localized("updates.check.up_to_date", args: ["version": version])
        alert.addButton(withTitle: l10n.localized("common.ok"))
        if let host = NSApp?.keyWindow ?? mainWindowController.window {
            alert.beginSheetModal(for: host) { _ in }
        } else {
            alert.runModal()
        }
    }

    // MARK: - Teardown (Sign Out / Account Revocation)

    public func tearDownForLogout() {
        shortcutCoordinator.endRecording()

        spotlightSearchPanel?.dismiss()
        spotlightSearchPanel = nil

        connectionsModalController?.closeModal()
        connectionsModalController = nil

        settingsWindowController?.closeWindow()
        settingsWindowController = nil

        let popouts = Array(popoutWindowsByBotID.values)
        popoutWindowsByBotID.removeAll()
        popoutCascadeCounter = 0
        for popout in popouts {
            popout.onWindowClosed = nil
            popout.window?.delegate = nil
            popout.window?.orderOut(nil)
            popout.window?.close()
        }

        statusBarController?.uninstall()
        statusBarController = nil

        mainWindowController.tearDownWorkspace()
    }
}
