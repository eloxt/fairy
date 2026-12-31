import AppKit
import FairyCore
import Foundation
import Observation

/// Abstraction for presenting the authenticated main workspace window from `AppDelegate`.
@MainActor
public protocol MainWorkspaceWindowPresenting: AnyObject {
    var window: NSWindow? { get }
    func presentWorkspace()
    func hideWorkspace()
    func tearDownWorkspace()
    func toggleSidebar()
    func toggleInspector()
    func openNewAssistantSheet()
    func openInChatFind()
    func openSpotlightSearch()
}

/// Pure AppKit three-column main window controller replacing `PlaceholderMainWindowController`.
/// - `NSWindow`: full-size content view, transparent hidden titlebar, `minSize = 760x600`,
///   initial default `1180x760` centered once on first presentation, `tabbingMode = .disallowed`.
/// - Resident close protection: `windowShouldClose(_:)` calls `window.orderOut(nil)` and returns `false`
///   so only `Cmd+Q` exits the app.
@MainActor
public final class MainWindowController: NSWindowController, NSWindowDelegate, MainWorkspaceWindowPresenting {
    public static let defaultWindowSize = NSSize(width: 1180, height: 760)
    public static let minimumWindowSize = NSSize(width: 760, height: 600)
    public static let windowFrameAutosaveName = "com.eloxt.fairy.mainWindow.frame"

    public let session: AppSessionController
    public let workspaceStore: WorkspaceStore
    public let splitViewController: MainSplitViewController

    public var onRequestOpenSettings: (() -> Void)?
    public var onRequestOpenConnections: (() -> Void)?
    public var onRequestOpenBotInNewWindow: ((String) -> Void)?
    public var onRequestSpotlightSearch: (() -> Void)?

    private nonisolated let languageCoordinator: LanguageCoordinator
    private var hasPresentedOnce: Bool = false
    private let restoredSavedFrame: Bool
    private nonisolated(unsafe) var languageObserverID: UUID?

    public init(
        session: AppSessionController,
        workspaceStore: WorkspaceStore? = nil,
        defaults: UserDefaults = .standard
    ) {
        self.session = session
        self.languageCoordinator = session.languageCoordinator
        let resolvedWorkspace = workspaceStore ?? WorkspaceStore(session: session, defaults: defaults)
        self.workspaceStore = resolvedWorkspace
        self.splitViewController = MainSplitViewController(
            session: session,
            workspaceStore: resolvedWorkspace,
            defaults: defaults
        )

        let window = MainEscapeAwareWindow(
            contentRect: NSRect(origin: .zero, size: Self.defaultWindowSize),
            styleMask: [.titled, .closable, .miniaturizable, .resizable, .fullSizeContentView],
            backing: .buffered,
            defer: false
        )
        window.title = session.languageCoordinator.localized("window.main.title")
        window.titleVisibility = .hidden
        window.titlebarAppearsTransparent = true
        window.isMovableByWindowBackground = false
        window.tabbingMode = .disallowed
        window.minSize = Self.minimumWindowSize
        window.backgroundColor = FairyTheme.surfaceCanvasNS
        window.isReleasedWhenClosed = false
        window.contentViewController = splitViewController

        let isRunningUnitTests = ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] != nil
        if defaults === UserDefaults.standard && !isRunningUnitTests {
            self.restoredSavedFrame = window.setFrameUsingName(Self.windowFrameAutosaveName)
            window.setFrameAutosaveName(Self.windowFrameAutosaveName)
        } else {
            self.restoredSavedFrame = false
        }

        super.init(window: window)
        window.delegate = self
        window.onEscapeKey = { [weak self] in
            guard let self, let window = self.window, window.attachedSheet == nil else { return false }
            if self.splitViewController.inspectorPresentationMode == .overlayDrawer {
                self.splitViewController.setInspectorOpen(false)
                return true
            }
            return false
        }

        splitViewController.onRequestNewAssistant = { [weak self] in
            self?.openNewAssistantSheet()
        }
        splitViewController.onRequestSpotlightSearch = { [weak self] in
            self?.openSpotlightSearch()
        }
        splitViewController.onRequestOpenSettings = { [weak self] in
            self?.onRequestOpenSettings?()
        }
        splitViewController.onRequestOpenConnections = { [weak self] in
            self?.onRequestOpenConnections?()
        }
        splitViewController.onRequestOpenBotInNewWindow = { [weak self] botID in
            self?.onRequestOpenBotInNewWindow?(botID)
        }

        languageObserverID = session.languageCoordinator.registerSurfaceObserver(.mainWindow) { [weak self] l10n in
            self?.window?.title = l10n.localized("window.main.title")
        }
    }

    deinit {
        if let observerID = languageObserverID {
            let coordinator = languageCoordinator
            Task { @MainActor in
                coordinator.removeSurfaceObserver(id: observerID)
            }
        }
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    // MARK: - MainWorkspaceWindowPresenting

    public func presentWorkspace() {
        guard let window else { return }
        workspaceStore.start()
        if !hasPresentedOnce {
            hasPresentedOnce = true
            if !restoredSavedFrame {
                window.center()
            }
        }
        window.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
    }

    public func hideWorkspace() {
        window?.orderOut(nil)
    }

    public func tearDownWorkspace() {
        workspaceStore.stop()
        window?.delegate = nil
        window?.orderOut(nil)
        window?.close()
    }

    public func toggleSidebar() {
        splitViewController.toggleSidebar()
    }

    public func toggleInspector() {
        splitViewController.toggleInspector()
    }

    public func openNewAssistantSheet() {
        guard let window else { return }
        let sheetController = NewBotSheetController(
            session: session,
            workspaceStore: workspaceStore
        )
        let sheetWindow = sheetController.makeSheetWindow()
        sheetWindow.appearance = window.effectiveAppearance
        window.beginSheet(sheetWindow) { _ in
            _ = sheetController
        }
    }

    public func openInChatFind() {
        splitViewController.chatPaneController.presentFindBar()
    }

    public func openSpotlightSearch() {
        if let onRequestSpotlightSearch {
            onRequestSpotlightSearch()
        } else {
            splitViewController.chatPaneController.presentFindBar()
        }
    }

    // MARK: - NSWindowDelegate (Resident Close Protection)

    public func windowShouldClose(_ sender: NSWindow) -> Bool {
        sender.orderOut(nil)
        return false
    }

    public func windowDidResize(_ notification: Notification) {
        guard let window else { return }
        splitViewController.handleWindowDidResize(window.frame)
    }
}

/// Main window subclass that consumes `Esc` solely to dismiss the Inspector overlay drawer
/// without interfering with In-Chat Find or other existing responder-chain `Esc` handlers.
@MainActor
private final class MainEscapeAwareWindow: NSWindow {
    var onEscapeKey: (() -> Bool)?

    override func cancelOperation(_ sender: Any?) {
        if onEscapeKey?() == true {
            return
        }
        super.cancelOperation(sender)
    }
}
