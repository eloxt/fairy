import AppKit
import FairyCore
import Observation

/// No-op hotkey backend used exclusively when `AppDelegate` instantiates inside the XCTest host
/// so unit tests never register live Carbon system hotkeys.
@MainActor
private final class NoOpTestHotKeyBackend: HotKeyBackend {
    func installHandler(_ onTrigger: @escaping @MainActor (GlobalHotKeySlot) -> Void) throws {}
    func register(slot: GlobalHotKeySlot, descriptor: GlobalHotKeyDescriptor) throws {}
    func unregister(slot: GlobalHotKeySlot) {}
    func unregisterAll() {}
    func teardown() {}
}

/// AppKit `NSApplicationDelegate` orchestrating FairyMac's lifecycle, window graph (`WindowRegistry`),
/// native bilingual `NSMenu` rebuilding (`AppDelegate+MainMenu.swift`), `fairy://oauth/callback` handling,
/// legacy migration sequencing, Carbon global hotkeys, Plan A+ updater startup cleanup, and foreground recovery.
@MainActor
public final class AppDelegate: NSObject, NSApplicationDelegate {
    public let session: AppSessionController
    public let shortcutCoordinator: ShortcutCoordinator
    public let hotKeyManager: GlobalHotKeyManager
    public let updateCoordinator: UpdateCoordinator
    public let clientToolsCoordinator: ClientToolsCoordinator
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
                hotKeyManager: GlobalHotKeyManager(backend: NoOpTestHotKeyBackend()),
                updateCoordinator: UpdateCoordinator(),
                clientToolsCoordinator: ClientToolsCoordinator(
                    session: isolatedSession,
                    defaults: isolatedDefaults,
                    wsFactory: NoOpTestClientToolsWebSocketFactory(),
                    installSystemWakeHooks: false,
                    autoManageSessionLifecycle: false
                ),
                defaults: isolatedDefaults,
                installSystemStatusItem: false
            )
            return
        }

        let liveSession = AppSessionController()
        self.init(
            session: liveSession,
            shortcutCoordinator: .shared,
            hotKeyManager: GlobalHotKeyManager(backend: CarbonHotKeyBackend()),
            updateCoordinator: UpdateCoordinator(),
            clientToolsCoordinator: ClientToolsCoordinator(
                session: liveSession,
                defaults: .standard,
                installSystemWakeHooks: true,
                autoManageSessionLifecycle: true
            ),
            defaults: .standard,
            installSystemStatusItem: true
        )
    }

    public init(
        session: AppSessionController,
        shortcutCoordinator: ShortcutCoordinator = .shared,
        hotKeyManager: GlobalHotKeyManager? = nil,
        updateCoordinator: UpdateCoordinator? = nil,
        clientToolsCoordinator: ClientToolsCoordinator? = nil,
        defaults: UserDefaults = .standard,
        installSystemStatusItem: Bool = true,
        workspaceFactory: (@MainActor (AppSessionController) -> any MainWorkspaceWindowPresenting)? = nil
    ) {
        self.session = session
        self.shortcutCoordinator = shortcutCoordinator
        if let hotKeyManager {
            self.hotKeyManager = hotKeyManager
        } else if Self.isRunningUnitTests {
            self.hotKeyManager = GlobalHotKeyManager(backend: NoOpTestHotKeyBackend())
        } else {
            self.hotKeyManager = GlobalHotKeyManager(backend: CarbonHotKeyBackend())
        }
        self.updateCoordinator = updateCoordinator ?? UpdateCoordinator()
        if let clientToolsCoordinator {
            self.clientToolsCoordinator = clientToolsCoordinator
        } else if Self.isRunningUnitTests {
            let safeTestDefaults: UserDefaults
            if defaults === UserDefaults.standard {
                safeTestDefaults = session.defaultsStore === UserDefaults.standard
                    ? (UserDefaults(suiteName: "com.eloxt.fairy.tests.ct.\(UUID().uuidString)") ?? defaults)
                    : session.defaultsStore
            } else {
                safeTestDefaults = defaults
            }
            self.clientToolsCoordinator = ClientToolsCoordinator(
                session: session,
                defaults: safeTestDefaults,
                wsFactory: NoOpTestClientToolsWebSocketFactory(),
                installSystemWakeHooks: false,
                autoManageSessionLifecycle: false
            )
        } else {
            self.clientToolsCoordinator = ClientToolsCoordinator(
                session: session,
                defaults: defaults,
                installSystemWakeHooks: true,
                autoManageSessionLifecycle: true
            )
        }
        self.defaults = defaults
        self.installSystemStatusItem = installSystemStatusItem
        self.workspaceFactory = workspaceFactory
        super.init()
    }

    public func applicationDidFinishLaunching(_ notification: Notification) {
        guard !Self.isRunningUnitTests else { return }

        // 1. Run legacy MyGo migration strictly BEFORE any KeychainTokenStore.load() or UI sync.
        _ = session.runStartupMigrationIfNeeded()
        _ = clientToolsCoordinator.reloadClientInstanceID()
        clientToolsCoordinator.permissionsStore.reloadForCurrentUser()
        shortcutCoordinator.reloadFromDefaults()

        // 2. Clean up stale >24h updater staging/backup directories off the main thread.
        updateCoordinator.scheduleNonBlockingStartupCleanup()

        AppAppearanceController.apply(session.appearancePreference, persist: false)
        rebuildMainMenu()

        menuLanguageObserverID = session.languageCoordinator.registerSurfaceObserver(.mainMenu) { [weak self] _ in
            self?.rebuildMainMenu()
        }

        // 3. Wire GlobalHotKeyManager <-> ShortcutCoordinator <-> MainMenu/StatusBar closed loop.
        wireGlobalHotKeys()

        startObservingRootRoute()
        applyRootRoute(session.rootRoute)
        session.startNetworkMonitoring()

        Task { @MainActor [weak self] in
            await self?.session.restoreSessionIfPossible()
        }
    }

    /// Connects `GlobalHotKeyManager` to `ShortcutCoordinator`, registers both initial shortcut slots,
    /// handles recording-mode `suspendAll()` / `resumeAll()`, and surfaces localized registration errors.
    public func wireGlobalHotKeys() {
        do {
            try hotKeyManager.setHandler { [weak self] slot in
                self?.handleGlobalHotKeyTriggered(slot)
            }
        } catch let error as GlobalHotKeyError {
            let key = Self.localizationKey(for: error)
            for slot in GlobalShortcutSlot.allCases where shortcutCoordinator.shortcut(for: slot) != nil {
                shortcutCoordinator.setSlotErrorKey(key, for: slot)
            }
        } catch {
            for slot in GlobalShortcutSlot.allCases where shortcutCoordinator.shortcut(for: slot) != nil {
                shortcutCoordinator.setSlotErrorKey("settings.shortcuts.error.registration_failed", for: slot)
            }
        }

        shortcutCoordinator.onRecordingStateChanged = { [weak self] isRecording in
            guard let self else { return }
            if isRecording {
                self.hotKeyManager.suspendAll()
            } else {
                self.resumeHotKeysAndSurfaceErrors()
            }
            self.rebuildMainMenu()
        }

        shortcutCoordinator.onShortcutUpdated = { [weak self] slot, combo in
            guard let self else { return }
            self.applyShortcutUpdate(slot: slot, combo: combo)
            self.windowRegistry?.statusBarController?.rebuildMenu()
        }

        // Register initial configured slots (empty/nil slots remain unregistered).
        // Cold-start failures preserve the user's saved UserDefaults shortcut and only record
        // an in-memory slot error for UI presentation (never writing cleared = true).
        shortcutCoordinator.clearAllSlotErrors()
        for slot in GlobalShortcutSlot.allCases {
            registerInitialShortcut(slot: slot, combo: shortcutCoordinator.shortcut(for: slot))
        }
    }

    public func handleGlobalHotKeyTriggered(_ slot: GlobalHotKeySlot) {
        switch slot {
        case .quickChat:
            windowRegistry?.toggleQuickChat()
        case .toggleMainWindow:
            windowRegistry?.toggleMainWindow()
        }
    }

    private func registerInitialShortcut(slot: GlobalShortcutSlot, combo: ShortcutCombo?) {
        let rawString = combo?.hotKeyDescriptor.canonicalString
        do {
            try hotKeyManager.updateShortcut(rawString, for: slot.hotKeySlot)
            shortcutCoordinator.setSlotErrorKey(nil, for: slot)
        } catch let error as GlobalHotKeyError {
            shortcutCoordinator.setSlotErrorKey(Self.localizationKey(for: error), for: slot)
            windowRegistry?.statusBarController?.rebuildMenu()
        } catch {
            shortcutCoordinator.setSlotErrorKey("settings.shortcuts.error.registration_failed", for: slot)
            windowRegistry?.statusBarController?.rebuildMenu()
        }
    }

    private func applyShortcutUpdate(slot: GlobalShortcutSlot, combo: ShortcutCombo?) {
        let rawString = combo?.hotKeyDescriptor.canonicalString
        do {
            try hotKeyManager.updateShortcut(rawString, for: slot.hotKeySlot)
            shortcutCoordinator.setSlotErrorKey(nil, for: slot)
        } catch let error as GlobalHotKeyError {
            let actualCombo = hotKeyManager.shortcut(for: slot.hotKeySlot).map(ShortcutCombo.init(descriptor:))
            shortcutCoordinator.setSlotErrorKey(Self.localizationKey(for: error), for: slot)
            shortcutCoordinator.revertShortcutPreservingError(actualCombo, for: slot)
            windowRegistry?.statusBarController?.rebuildMenu()
        } catch {
            let actualCombo = hotKeyManager.shortcut(for: slot.hotKeySlot).map(ShortcutCombo.init(descriptor:))
            shortcutCoordinator.setSlotErrorKey("settings.shortcuts.error.registration_failed", for: slot)
            shortcutCoordinator.revertShortcutPreservingError(actualCombo, for: slot)
            windowRegistry?.statusBarController?.rebuildMenu()
        }
    }

    private func resumeHotKeysAndSurfaceErrors() {
        do {
            try hotKeyManager.resumeAll()
            for slot in GlobalShortcutSlot.allCases {
                if hotKeyManager.shortcut(for: slot.hotKeySlot) != nil {
                    shortcutCoordinator.setSlotErrorKey(nil, for: slot)
                }
            }
        } catch let GlobalHotKeyError.partialResumeFailed(failures) {
            let failedSlots = Set(failures.keys.map { GlobalShortcutSlot.from($0) })
            for slot in GlobalShortcutSlot.allCases where !failedSlots.contains(slot) {
                if hotKeyManager.shortcut(for: slot.hotKeySlot) != nil {
                    shortcutCoordinator.setSlotErrorKey(nil, for: slot)
                }
            }
            for (hkSlot, err) in failures {
                shortcutCoordinator.setSlotErrorKey(
                    Self.localizationKey(for: err),
                    for: GlobalShortcutSlot.from(hkSlot)
                )
            }
        } catch let error as GlobalHotKeyError {
            let key = Self.localizationKey(for: error)
            for slot in GlobalShortcutSlot.allCases where hotKeyManager.shortcut(for: slot.hotKeySlot) != nil {
                shortcutCoordinator.setSlotErrorKey(key, for: slot)
            }
        } catch {
            for slot in GlobalShortcutSlot.allCases where hotKeyManager.shortcut(for: slot.hotKeySlot) != nil {
                shortcutCoordinator.setSlotErrorKey("settings.shortcuts.error.registration_failed", for: slot)
            }
        }
    }

    public static func localizationKey(for error: GlobalHotKeyError) -> String {
        switch error {
        case .conflictingShortcut:
            return "settings.shortcuts.error.conflict"
        case .invalidShortcut:
            return "settings.shortcuts.error.invalid"
        case .carbonRegistrationFailed, .eventHandlerInstallFailed, .partialResumeFailed:
            return "settings.shortcuts.error.registration_failed"
        }
    }

    public func applicationDidBecomeActive(_ notification: Notification) {
        guard !Self.isRunningUnitTests else { return }
        if session.rootRoute == .main {
            clientToolsCoordinator.kickReconnect()
        }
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
        clientToolsCoordinator.stopForTermination()
        session.stopNetworkMonitoring()
        hotKeyManager.teardown()
        shortcutCoordinator.onRecordingStateChanged = nil
        shortcutCoordinator.onShortcutUpdated = nil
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
            clientToolsCoordinator.reconcileWithSession()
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
            clientToolsCoordinator.reconcileWithSession()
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
                        permissionsStore: clientToolsCoordinator.permissionsStore,
                        browserRuntimeManager: clientToolsCoordinator.browserRuntimeManager,
                        mv3RelayController: clientToolsCoordinator.mv3RelayController,
                        updateCoordinator: updateCoordinator,
                        defaults: defaults,
                        installSystemStatusItem: installSystemStatusItem
                    )
                    registry.workspaceStore.threadStore.onOpenBrowserWindow = { [weak clientToolsCoordinator] in
                        clientToolsCoordinator?.activateControlledBrowserWindow()
                    }
                    registry.workspaceStore.threadStore.onBrowserHandoffStateChanged = { [weak clientToolsCoordinator] handoff in
                        clientToolsCoordinator?.presentBrowserHandoffBar(handoff: handoff)
                    }
                    windowRegistry = registry
                    workspaceWindowController = registry.mainWindowController
                }
                windowRegistry?.presentMainWindow()
            }
        }
    }
}
