import AppKit
import FairyCore
import Observation

/// AppKit `NSApplicationDelegate` orchestrating FairyMac's lifecycle, window graph (`WindowRegistry`),
/// native bilingual `NSMenu` rebuilding (`AppDelegate+MainMenu.swift`), `fairy://oauth/callback` handling,
/// and foreground session recovery.
@MainActor
public final class AppDelegate: NSObject, NSApplicationDelegate {
    public let session: AppSessionController
    public let shortcutCoordinator: ShortcutCoordinator
    public private(set) var authWindowController: AuthGateWindowController?
    public private(set) var windowRegistry: WindowRegistry?
    public private(set) var workspaceWindowController: (any MainWorkspaceWindowPresenting)?

    private var menuLanguageObserverID: UUID?
    private var lastAppliedRoute: FairyMacRootRoute?
    private let workspaceFactory: (@MainActor (AppSessionController) -> any MainWorkspaceWindowPresenting)?
    private let defaults: UserDefaults
    private let installSystemStatusItem: Bool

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
                shortcutCoordinator: ShortcutCoordinator(defaults: isolatedDefaults),
                defaults: isolatedDefaults,
                installSystemStatusItem: false
            )
            return
        }

        self.init(
            session: AppSessionController(),
            shortcutCoordinator: .shared,
            defaults: .standard,
            installSystemStatusItem: true
        )
    }

    public init(
        session: AppSessionController,
        shortcutCoordinator: ShortcutCoordinator = .shared,
        defaults: UserDefaults = .standard,
        installSystemStatusItem: Bool = true,
        workspaceFactory: (@MainActor (AppSessionController) -> any MainWorkspaceWindowPresenting)? = nil
    ) {
        self.session = session
        self.shortcutCoordinator = shortcutCoordinator
        self.defaults = defaults
        self.installSystemStatusItem = installSystemStatusItem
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

        shortcutCoordinator.onRecordingStateChanged = { [weak self] _ in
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

    /// Handles external `fairy://` URLs (including `fairy://oauth/callback?...` verified via `FairyCore.OAuthCallbackParser`).
    public func application(_ application: NSApplication, open urls: [URL]) {
        for url in urls {
            handleIncomingURL(url)
        }
    }

    public func handleIncomingURL(_ url: URL) {
        guard OAuthCallbackParser.parse(url: url) != nil else { return }
        Task { @MainActor [weak self] in
            _ = await self?.windowRegistry?.handleOAuthCallback(url: url)
        }
    }

    public func applicationWillTerminate(_ notification: Notification) {
        session.stopNetworkMonitoring()
        shortcutCoordinator.onRecordingStateChanged = nil
        if let observerID = menuLanguageObserverID {
            session.languageCoordinator.removeSurfaceObserver(id: observerID)
            menuLanguageObserverID = nil
        }
        windowRegistry?.statusBarController?.uninstall()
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

    public func applyRootRoute(_ route: FairyMacRootRoute, forcePresent: Bool = false) {
        if !forcePresent, lastAppliedRoute == route {
            return
        }
        lastAppliedRoute = route

        switch route {
        case .auth, .accountGate:
            if let registry = windowRegistry {
                registry.tearDownForLogout()
                windowRegistry = nil
                workspaceWindowController = nil
            } else {
                workspaceWindowController?.tearDownWorkspace()
                workspaceWindowController = nil
            }
            if authWindowController == nil {
                authWindowController = AuthGateWindowController(session: session)
            }
            authWindowController?.presentWindow()

        case .main:
            authWindowController?.window?.orderOut(nil)
            if let factory = workspaceFactory {
                if workspaceWindowController == nil {
                    workspaceWindowController = factory(session)
                }
                workspaceWindowController?.presentWorkspace()
            } else {
                if windowRegistry == nil {
                    let registry = WindowRegistry(
                        session: session,
                        shortcutCoordinator: shortcutCoordinator,
                        defaults: defaults,
                        installSystemStatusItem: installSystemStatusItem
                    )
                    windowRegistry = registry
                    workspaceWindowController = registry.mainWindowController
                }
                windowRegistry?.presentMainWindow()
            }
        }
    }
}
