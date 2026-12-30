import AppKit
import Foundation
import Observation

/// Pure testable model describing the 4 native `NSStatusItem` menu rows + separator.
public struct StatusBarMenuSnapshot: Sendable, Equatable {
    public let showMainWindowTitle: String
    public let quickChatTitle: String
    public let checkUpdatesTitle: String
    public let quitTitle: String

    @MainActor
    public static func make(
        l10n: LanguageCoordinator,
        unreadCount: Int64,
        quickChatShortcut: ShortcutCombo?,
        hasUpdateAvailable: Bool = false
    ) -> StatusBarMenuSnapshot {
        let baseMain = l10n.localized("statusbar.show_main_window")
        let showMain = unreadCount > 0 ? "\(baseMain) (\(unreadCount))" : baseMain

        let baseQuick = l10n.localized("statusbar.quick_chat")
        let quickTitle: String
        if let combo = quickChatShortcut {
            quickTitle = "\(baseQuick)  \(combo.displayString)"
        } else {
            quickTitle = baseQuick
        }

        let updateKey = hasUpdateAvailable ? "statusbar.update_available" : "statusbar.check_updates"
        return StatusBarMenuSnapshot(
            showMainWindowTitle: showMain,
            quickChatTitle: quickTitle,
            checkUpdatesTitle: l10n.localized(updateKey),
            quitTitle: l10n.localized("statusbar.quit")
        )
    }
}

/// Manages Fairy's macOS menu bar `NSStatusItem` with template monochrome icon ONLY (zero text beside icon)
/// and a native `NSMenu` dynamically synced to unread counts, QuickChat shortcut, and `.statusBar` bilingual hot-switch.
@MainActor
public final class StatusBarController: NSObject {
    public let session: AppSessionController
    public let workspaceStore: WorkspaceStore
    public let shortcutCoordinator: ShortcutCoordinator

    public var onShowMainWindow: (() -> Void)?
    public var onOpenQuickChat: (() -> Void)?
    public var onCheckForUpdates: (() -> Void)?
    public var onQuit: (() -> Void)?

    public private(set) var statusItem: NSStatusItem?
    public private(set) var currentMenu: NSMenu = NSMenu()
    public private(set) var lastSnapshot: StatusBarMenuSnapshot?

    private nonisolated let languageCoordinator: LanguageCoordinator
    private nonisolated(unsafe) var languageObserverID: UUID?
    private var isObservingState: Bool = false

    public init(
        session: AppSessionController,
        workspaceStore: WorkspaceStore,
        shortcutCoordinator: ShortcutCoordinator = .shared,
        installSystemStatusItem: Bool = true
    ) {
        self.session = session
        self.workspaceStore = workspaceStore
        self.shortcutCoordinator = shortcutCoordinator
        self.languageCoordinator = session.languageCoordinator
        super.init()

        if installSystemStatusItem {
            installStatusItem()
        }

        rebuildMenu()

        languageObserverID = session.languageCoordinator.registerSurfaceObserver(.statusBar) { [weak self] _ in
            self?.rebuildMenu()
        }

        startObservingDynamicState()
    }

    deinit {
        if let observerID = languageObserverID {
            let coordinator = languageCoordinator
            Task { @MainActor in
                coordinator.removeSurfaceObserver(id: observerID)
            }
        }
    }

    private func installStatusItem() {
        let item = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
        if let button = item.button {
            // Strictly monochrome template icon ONLY — ZERO text beside icon!
            button.title = ""
            button.imagePosition = .imageOnly
            if let img = NSImage(named: "MenubarTemplateIcon") {
                img.isTemplate = true
                img.size = NSSize(width: 18, height: 18)
                button.image = img
            } else if let fallback = NSImage(systemSymbolName: "sparkles", accessibilityDescription: "Fairy") {
                fallback.isTemplate = true
                button.image = fallback
            }
        }
        statusItem = item
    }

    public func uninstall() {
        if let item = statusItem {
            NSStatusBar.system.removeStatusItem(item)
            statusItem = nil
        }
    }

    /// Rebuilds the native `NSMenu` synchronously on the main actor, preserving unread badge count
    /// and reflecting current language and QuickChat shortcut state.
    @discardableResult
    public func rebuildMenu() -> NSMenu {
        let snapshot = StatusBarMenuSnapshot.make(
            l10n: session.languageCoordinator,
            unreadCount: workspaceStore.totalUnreadCount,
            quickChatShortcut: shortcutCoordinator.quickChatShortcut,
            hasUpdateAvailable: workspaceStore.hasAppUpdateAvailable
        )
        lastSnapshot = snapshot

        let menu = NSMenu()
        menu.autoenablesItems = false

        let showItem = NSMenuItem(
            title: snapshot.showMainWindowTitle,
            action: #selector(handleShowMainWindow(_:)),
            keyEquivalent: ""
        )
        showItem.target = self
        menu.addItem(showItem)

        let quickItem = NSMenuItem(
            title: snapshot.quickChatTitle,
            action: #selector(handleOpenQuickChat(_:)),
            keyEquivalent: ""
        )
        quickItem.target = self
        menu.addItem(quickItem)

        menu.addItem(.separator())

        let updateItem = NSMenuItem(
            title: snapshot.checkUpdatesTitle,
            action: #selector(handleCheckForUpdates(_:)),
            keyEquivalent: ""
        )
        updateItem.target = self
        menu.addItem(updateItem)

        let quitItem = NSMenuItem(
            title: snapshot.quitTitle,
            action: #selector(handleQuit(_:)),
            keyEquivalent: "q"
        )
        quitItem.target = self
        menu.addItem(quitItem)

        currentMenu = menu
        statusItem?.menu = menu
        return menu
    }

    private func startObservingDynamicState() {
        guard !isObservingState else { return }
        isObservingState = true
        observeLoop()
    }

    private func observeLoop() {
        withObservationTracking {
            _ = workspaceStore.totalUnreadCount
            _ = workspaceStore.hasAppUpdateAvailable
            _ = shortcutCoordinator.quickChatShortcut
        } onChange: { [weak self] in
            Task { @MainActor [weak self] in
                guard let self else { return }
                self.rebuildMenu()
                self.observeLoop()
            }
        }
    }

    @objc private func handleShowMainWindow(_ sender: Any?) {
        onShowMainWindow?()
    }

    @objc private func handleOpenQuickChat(_ sender: Any?) {
        onOpenQuickChat?()
    }

    @objc private func handleCheckForUpdates(_ sender: Any?) {
        onCheckForUpdates?()
    }

    @objc private func handleQuit(_ sender: Any?) {
        if let onQuit {
            onQuit()
        } else {
            NSApp.terminate(nil)
        }
    }
}
