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
/// - `NSWindow`: full-size content view, transparent hidden titlebar with `.unified` `NSToolbar`
///   (placing macOS 26/27 traffic lights at native `(19, 19) / centerY 26.0pt` and hosting sidebar
///   `🔍` / `+` buttons inside native Liquid Glass toolbar chrome), `minSize = 760x600`,
///   initial default `1180x760` centered once on first presentation, `tabbingMode = .disallowed`.
/// - Resident close protection: `windowShouldClose(_:)` calls `window.orderOut(nil)` and returns `false`
///   so only `Cmd+Q` exits the app.
@MainActor
public final class MainWindowController: NSWindowController, NSWindowDelegate, NSToolbarDelegate, MainWorkspaceWindowPresenting {
    public static let defaultWindowSize = NSSize(width: 1180, height: 760)
    public static let minimumWindowSize = NSSize(width: 760, height: 600)
    public static let windowFrameAutosaveName = "com.eloxt.fairy.mainWindow.frame"

    public static let toolbarIdentifier = NSToolbar.Identifier("com.eloxt.fairy.main.toolbar")
    public static let searchToolbarItemIdentifier = NSToolbarItem.Identifier("com.eloxt.fairy.main.toolbar.search")
    public static let newAssistantToolbarItemIdentifier = NSToolbarItem.Identifier("com.eloxt.fairy.main.toolbar.newAssistant")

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
    private var isShowingSidebarToolbarActions: Bool = true
    private var searchToolbarItem: NSToolbarItem?
    private var newAssistantToolbarItem: NSToolbarItem?

    var toolbarItemIdentifiersForTesting: [NSToolbarItem.Identifier] {
        window?.toolbar?.items.map(\.itemIdentifier) ?? []
    }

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

        let window = NSWindow(
            contentRect: NSRect(origin: .zero, size: Self.defaultWindowSize),
            styleMask: [.titled, .closable, .miniaturizable, .resizable, .fullSizeContentView],
            backing: .buffered,
            defer: false
        )
        window.title = session.languageCoordinator.localized("window.main.title")
        window.titleVisibility = .hidden
        window.titlebarAppearsTransparent = true
        window.toolbarStyle = .unified
        window.titlebarSeparatorStyle = .none
        window.isMovableByWindowBackground = false
        window.tabbingMode = .disallowed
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

        self.isShowingSidebarToolbarActions = !splitViewController.layoutModel.isSidebarNarrow
        window.toolbar = makeToolbar()
        applyCalibratedMinSize(to: window)

        splitViewController.onSidebarNarrowStateChanged = { [weak self] isNarrow in
            self?.syncSidebarToolbarActions(isNarrow: isNarrow)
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
            guard let self else { return }
            self.window?.title = l10n.localized("window.main.title")
            self.refreshToolbarLocalization(l10n: l10n)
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

    // MARK: - NSToolbarDelegate (Unified Sidebar Liquid Glass Chrome)

    public func toolbarDefaultItemIdentifiers(_ toolbar: NSToolbar) -> [NSToolbarItem.Identifier] {
        if isShowingSidebarToolbarActions {
            return [
                .flexibleSpace,
                Self.searchToolbarItemIdentifier,
                Self.newAssistantToolbarItemIdentifier,
                .sidebarTrackingSeparator,
            ]
        }
        return [
            .sidebarTrackingSeparator,
        ]
    }

    public func toolbarAllowedItemIdentifiers(_ toolbar: NSToolbar) -> [NSToolbarItem.Identifier] {
        [
            .flexibleSpace,
            Self.searchToolbarItemIdentifier,
            Self.newAssistantToolbarItemIdentifier,
            .sidebarTrackingSeparator,
        ]
    }

    public func toolbar(
        _ toolbar: NSToolbar,
        itemForItemIdentifier itemIdentifier: NSToolbarItem.Identifier,
        willBeInsertedIntoToolbar flag: Bool
    ) -> NSToolbarItem? {
        let l10n = session.languageCoordinator
        switch itemIdentifier {
        case Self.searchToolbarItemIdentifier:
            let item = NSToolbarItem(itemIdentifier: itemIdentifier)
            let label = l10n.localized("sidebar.search_tooltip")
            item.label = label
            item.paletteLabel = label
            item.toolTip = label
            item.image = NSImage(systemSymbolName: "magnifyingglass", accessibilityDescription: label)
            item.isBordered = true
            item.target = self
            item.action = #selector(handleToolbarSearch)
            searchToolbarItem = item
            return item

        case Self.newAssistantToolbarItemIdentifier:
            let item = NSToolbarItem(itemIdentifier: itemIdentifier)
            let label = l10n.localized("sidebar.new_assistant_tooltip")
            item.label = label
            item.paletteLabel = label
            item.toolTip = label
            item.image = NSImage(systemSymbolName: "plus", accessibilityDescription: label)
            item.isBordered = true
            item.target = self
            item.action = #selector(handleToolbarNewAssistant)
            newAssistantToolbarItem = item
            return item

        default:
            return nil
        }
    }

    private func makeToolbar() -> NSToolbar {
        let toolbar = NSToolbar(identifier: Self.toolbarIdentifier)
        toolbar.delegate = self
        toolbar.displayMode = .iconOnly
        toolbar.allowsUserCustomization = false
        toolbar.autosavesConfiguration = false
        toolbar.showsBaselineSeparator = false
        return toolbar
    }

    private func applyCalibratedMinSize(to window: NSWindow) {
        window.minSize = Self.minimumWindowSize
        let delta = window.minSize.height - Self.minimumWindowSize.height
        if delta != 0 {
            window.minSize = NSSize(
                width: Self.minimumWindowSize.width,
                height: max(0, Self.minimumWindowSize.height - delta)
            )
        }
    }

    private func syncSidebarToolbarActions(isNarrow: Bool) {
        let shouldShow = !isNarrow
        guard shouldShow != isShowingSidebarToolbarActions else { return }
        isShowingSidebarToolbarActions = shouldShow
        if !shouldShow {
            searchToolbarItem = nil
            newAssistantToolbarItem = nil
        }
        guard let window else { return }
        // Rebuilding a fresh NSToolbar avoids AppKit macOS 26/27 `_currentItems` index
        // desynchronization when dynamically removing items around `.sidebarTrackingSeparator`.
        window.toolbar = makeToolbar()
        applyCalibratedMinSize(to: window)
    }

    private func refreshToolbarLocalization(l10n: LanguageCoordinator) {
        let searchLabel = l10n.localized("sidebar.search_tooltip")
        searchToolbarItem?.label = searchLabel
        searchToolbarItem?.paletteLabel = searchLabel
        searchToolbarItem?.toolTip = searchLabel
        searchToolbarItem?.image = NSImage(systemSymbolName: "magnifyingglass", accessibilityDescription: searchLabel)

        let newLabel = l10n.localized("sidebar.new_assistant_tooltip")
        newAssistantToolbarItem?.label = newLabel
        newAssistantToolbarItem?.paletteLabel = newLabel
        newAssistantToolbarItem?.toolTip = newLabel
        newAssistantToolbarItem?.image = NSImage(systemSymbolName: "plus", accessibilityDescription: newLabel)
    }

    @objc private func handleToolbarSearch() {
        openSpotlightSearch()
    }

    @objc private func handleToolbarNewAssistant() {
        openNewAssistantSheet()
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
