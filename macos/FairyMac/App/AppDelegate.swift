import AppKit
import FairyCore
import Observation

/// AppKit `NSApplicationDelegate` orchestrating FairyMac's lifecycle, window routing,
/// native bilingual `NSMenu` rebuilding, and foreground session recovery.
@MainActor
public final class AppDelegate: NSObject, NSApplicationDelegate {
    public let session: AppSessionController
    public private(set) var authWindowController: AuthGateWindowController?
    public private(set) var workspaceWindowController: (any MainWorkspaceWindowPresenting)?

    private var menuLanguageObserverID: UUID?
    private var lastAppliedRoute: FairyMacRootRoute?
    private let workspaceFactory: @MainActor (AppSessionController) -> any MainWorkspaceWindowPresenting

    private static var isRunningUnitTests: Bool {
        ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] != nil
    }

    public override convenience init() {
        if Self.isRunningUnitTests {
            let suiteName = "com.eloxt.fairy.tests.host.\(UUID().uuidString)"
            let isolatedDefaults = UserDefaults(suiteName: suiteName) ?? .standard
            let isolatedLanguage = LanguageCoordinator(defaults: isolatedDefaults)
            let isolatedSession = AppSessionController(
                tokenStore: InMemoryTokenStore(),
                defaults: isolatedDefaults,
                languageCoordinator: isolatedLanguage,
                enableNetworkMonitor: false
            )
            self.init(
                session: isolatedSession,
                workspaceFactory: { MainWindowController(session: $0, defaults: isolatedDefaults) }
            )
            return
        }

        self.init(
            session: AppSessionController(),
            workspaceFactory: { MainWindowController(session: $0) }
        )
    }

    public init(
        session: AppSessionController,
        workspaceFactory: @escaping @MainActor (AppSessionController) -> any MainWorkspaceWindowPresenting
    ) {
        self.session = session
        self.workspaceFactory = workspaceFactory
        super.init()
    }

    public func applicationDidFinishLaunching(_ notification: Notification) {
        guard !Self.isRunningUnitTests else { return }

        AppAppearanceController.apply(session.appearancePreference, persist: false)
        rebuildMainMenu()

        menuLanguageObserverID = session.languageCoordinator.registerSurfaceObserver(.mainMenu) { [weak self] _ in
            self?.rebuildMainMenu()
        }

        startObservingRootRoute()
        applyRootRoute(session.rootRoute)
        session.startNetworkMonitoring()

        Task { @MainActor [weak self] in
            await self?.session.restoreSessionIfPossible()
        }
    }

    public func applicationDidBecomeActive(_ notification: Notification) {
        guard !Self.isRunningUnitTests else { return }
        Task { @MainActor [weak self] in
            await self?.session.handleForegroundRecovery()
        }
    }

    public func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        guard !Self.isRunningUnitTests else { return false }
        if !flag {
            applyRootRoute(session.rootRoute, forcePresent: true)
        }
        return true
    }

    public func applicationWillTerminate(_ notification: Notification) {
        session.stopNetworkMonitoring()
        if let observerID = menuLanguageObserverID {
            session.languageCoordinator.removeSurfaceObserver(id: observerID)
            menuLanguageObserverID = nil
        }
    }

    // MARK: - Window Routing

    private func startObservingRootRoute() {
        withObservationTracking {
            _ = session.rootRoute
        } onChange: { [weak self] in
            Task { @MainActor [weak self] in
                guard let self else { return }
                self.applyRootRoute(self.session.rootRoute)
                self.startObservingRootRoute()
            }
        }
    }

    private func applyRootRoute(_ route: FairyMacRootRoute, forcePresent: Bool = false) {
        if !forcePresent, lastAppliedRoute == route {
            return
        }
        lastAppliedRoute = route

        switch route {
        case .auth, .accountGate:
            workspaceWindowController?.tearDownWorkspace()
            workspaceWindowController = nil
            if authWindowController == nil {
                authWindowController = AuthGateWindowController(session: session)
            }
            authWindowController?.presentWindow()

        case .main:
            authWindowController?.window?.orderOut(nil)
            if workspaceWindowController == nil {
                workspaceWindowController = workspaceFactory(session)
            }
            workspaceWindowController?.presentWorkspace()
        }
    }

    // MARK: - Native Bilingual Main Menu

    public func rebuildMainMenu() {
        let l10n = session.languageCoordinator
        let mainMenu = NSMenu(title: "MainMenu")

        // App Menu
        let appMenuItem = NSMenuItem()
        let appMenu = NSMenu(title: l10n.localized("app.name"))
        appMenu.addItem(
            withTitle: l10n.localized("menu.app.about"),
            action: #selector(NSApplication.orderFrontStandardAboutPanel(_:)),
            keyEquivalent: ""
        )
        appMenu.addItem(.separator())
        appMenu.addItem(
            withTitle: l10n.localized("menu.app.hide"),
            action: #selector(NSApplication.hide(_:)),
            keyEquivalent: "h"
        )
        let hideOthersItem = appMenu.addItem(
            withTitle: l10n.localized("menu.app.hide_others"),
            action: #selector(NSApplication.hideOtherApplications(_:)),
            keyEquivalent: "h"
        )
        hideOthersItem.keyEquivalentModifierMask = [.command, .option]
        appMenu.addItem(
            withTitle: l10n.localized("menu.app.show_all"),
            action: #selector(NSApplication.unhideAllApplications(_:)),
            keyEquivalent: ""
        )
        appMenu.addItem(.separator())
        appMenu.addItem(
            withTitle: l10n.localized("menu.app.quit"),
            action: #selector(NSApplication.terminate(_:)),
            keyEquivalent: "q"
        )
        appMenuItem.submenu = appMenu
        mainMenu.addItem(appMenuItem)

        // File Menu (New Assistant Cmd+N)
        let fileMenuItem = NSMenuItem()
        let fileMenu = NSMenu(title: l10n.localized("menu.file.title"))
        let newBotItem = fileMenu.addItem(
            withTitle: l10n.localized("menu.file.new_assistant"),
            action: #selector(handleNewAssistantCommand(_:)),
            keyEquivalent: "n"
        )
        newBotItem.target = self
        fileMenuItem.submenu = fileMenu
        mainMenu.addItem(fileMenuItem)

        // Edit Menu (essential for copy/paste/select-all and Cmd+F / Cmd+K)
        let editMenuItem = NSMenuItem()
        let editMenu = NSMenu(title: l10n.localized("menu.edit.title"))
        editMenu.addItem(
            withTitle: l10n.localized("menu.edit.cut"),
            action: #selector(NSText.cut(_:)),
            keyEquivalent: "x"
        )
        editMenu.addItem(
            withTitle: l10n.localized("menu.edit.copy"),
            action: #selector(NSText.copy(_:)),
            keyEquivalent: "c"
        )
        editMenu.addItem(
            withTitle: l10n.localized("menu.edit.paste"),
            action: #selector(NSText.paste(_:)),
            keyEquivalent: "v"
        )
        editMenu.addItem(
            withTitle: l10n.localized("menu.edit.select_all"),
            action: #selector(NSText.selectAll(_:)),
            keyEquivalent: "a"
        )
        editMenu.addItem(.separator())
        let findItem = editMenu.addItem(
            withTitle: l10n.localized("menu.edit.find"),
            action: #selector(handleFindInChatCommand(_:)),
            keyEquivalent: "f"
        )
        findItem.target = self
        let searchItem = editMenu.addItem(
            withTitle: l10n.localized("menu.edit.search"),
            action: #selector(handleSpotlightSearchCommand(_:)),
            keyEquivalent: "k"
        )
        searchItem.target = self
        editMenuItem.submenu = editMenu
        mainMenu.addItem(editMenuItem)

        // View Menu (Toggle Sidebar Cmd+\, Toggle Inspector Cmd+I)
        let viewMenuItem = NSMenuItem()
        let viewMenu = NSMenu(title: l10n.localized("menu.view.title"))
        let toggleSidebarItem = viewMenu.addItem(
            withTitle: l10n.localized("menu.view.toggle_sidebar"),
            action: #selector(handleToggleSidebarCommand(_:)),
            keyEquivalent: "\\"
        )
        toggleSidebarItem.target = self
        let toggleInspectorItem = viewMenu.addItem(
            withTitle: l10n.localized("menu.view.toggle_inspector"),
            action: #selector(handleToggleInspectorCommand(_:)),
            keyEquivalent: "i"
        )
        toggleInspectorItem.target = self
        viewMenuItem.submenu = viewMenu
        mainMenu.addItem(viewMenuItem)

        // Window Menu
        let windowMenuItem = NSMenuItem()
        let windowMenu = NSMenu(title: l10n.localized("menu.window.title"))
        windowMenu.addItem(
            withTitle: l10n.localized("menu.window.minimize"),
            action: #selector(NSWindow.performMiniaturize(_:)),
            keyEquivalent: "m"
        )
        windowMenu.addItem(
            withTitle: l10n.localized("menu.window.zoom"),
            action: #selector(NSWindow.performZoom(_:)),
            keyEquivalent: ""
        )
        windowMenu.addItem(
            withTitle: l10n.localized("menu.window.close"),
            action: #selector(NSWindow.performClose(_:)),
            keyEquivalent: "w"
        )
        windowMenuItem.submenu = windowMenu
        mainMenu.addItem(windowMenuItem)

        NSApp?.mainMenu = mainMenu
        NSApp?.windowsMenu = windowMenu
    }

    // MARK: - Main Workspace Menu Commands

    @objc private func handleNewAssistantCommand(_ sender: Any?) {
        workspaceWindowController?.openNewAssistantSheet()
    }

    @objc private func handleFindInChatCommand(_ sender: Any?) {
        workspaceWindowController?.openInChatFind()
    }

    @objc private func handleSpotlightSearchCommand(_ sender: Any?) {
        workspaceWindowController?.openSpotlightSearch()
    }

    @objc private func handleToggleSidebarCommand(_ sender: Any?) {
        workspaceWindowController?.toggleSidebar()
    }

    @objc private func handleToggleInspectorCommand(_ sender: Any?) {
        workspaceWindowController?.toggleInspector()
    }
}
