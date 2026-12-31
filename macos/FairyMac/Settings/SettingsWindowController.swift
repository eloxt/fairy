import AppKit
import FairyCore
import SwiftUI

/// Strictly 5 native Settings tabs in signed UI&UX order:
/// `General` (default) -> `Account` -> `Memory` -> `Usage` -> `Permissions`.
/// ZERO Connections tab and ZERO Admin tab.
public enum SettingsTab: String, CaseIterable, Identifiable, Sendable {
    case general
    case account
    case memory
    case usage
    case permissions

    public var id: String { rawValue }

    public var iconName: String {
        switch self {
        case .general: return "gearshape"
        case .account: return "person.crop.circle"
        case .memory: return "brain"
        case .usage: return "chart.bar"
        case .permissions: return "lock.shield"
        }
    }

    public var titleKey: String {
        switch self {
        case .general: return "settings.tab.general"
        case .account: return "settings.tab.account"
        case .memory: return "settings.tab.memory"
        case .usage: return "settings.tab.usage"
        case .permissions: return "settings.tab.permissions"
        }
    }

    public var toolbarItemIdentifier: NSToolbarItem.Identifier {
        NSToolbarItem.Identifier("com.eloxt.fairy.settings.tab.\(rawValue)")
    }

    public static func from(toolbarItemIdentifier: NSToolbarItem.Identifier) -> SettingsTab? {
        allCases.first { $0.toolbarItemIdentifier == toolbarItemIdentifier }
    }

    /// Preferred baseline content height per tab for classic macOS `.preference` Settings resizing.
    public var preferredContentHeight: CGFloat {
        switch self {
        case .general: return 460
        case .account: return 510
        case .memory: return 440
        case .usage: return 430
        case .permissions: return 640
        }
    }
}

/// Pure factory for the V2.20 unified Actions first-enable Warning alert,
/// strictly locking default focus (`"\r"`) to the Cancel button (index 0).
@MainActor
public enum UnifiedActionsWarningAlertFactory {
    public static func makeAlert(l10n: LanguageCoordinator) -> NSAlert {
        let alert = NSAlert()
        alert.alertStyle = .warning
        alert.messageText = l10n.localized("settings.permissions.actions_warning.title")
        alert.informativeText = l10n.localized("settings.permissions.actions_warning.message")

        let cancelBtn = alert.addButton(withTitle: l10n.localized("common.cancel"))
        cancelBtn.keyEquivalent = "\r"

        let confirmBtn = alert.addButton(withTitle: l10n.localized("settings.permissions.actions_warning.enable"))
        confirmBtn.keyEquivalent = ""
        confirmBtn.hasDestructiveAction = true

        return alert
    }
}

/// Native non-modal `Cmd+,` macOS Preferences window (`NSToolbar` with `.preference` style,
/// 5 selectable SF Symbol tabs, fixed classic `560pt` width, top-left anchored dynamic per-tab height,
/// 0-restart bilingual hot-switch, and layered `Esc` dismiss).
@MainActor
public final class SettingsWindowController: NSWindowController, NSWindowDelegate, NSToolbarDelegate {
    public static let windowWidth: CGFloat = 560
    public static let minContentHeight: CGFloat = 320
    public static let maxContentHeight: CGFloat = 680
    public static let frameAutosaveName = "com.eloxt.fairy.settingsWindow.frame"

    public let session: AppSessionController
    public let shortcutCoordinator: ShortcutCoordinator
    public let permissionsStore: LocalPermissionsStore
    public let updateCoordinator: UpdateCoordinator?

    public var onCheckForUpdates: (() -> Void)?
    public var onDidSignOut: (() -> Void)?

    public private(set) var selectedTab: SettingsTab = .general

    private let settingsToolbar: NSToolbar
    private var toolbarItemsByTab: [SettingsTab: NSToolbarItem] = [:]
    private let hostingController: NSHostingController<AnyView>
    private nonisolated let languageCoordinator: LanguageCoordinator
    private nonisolated(unsafe) var languageObserverID: UUID?

    public init(
        session: AppSessionController,
        shortcutCoordinator: ShortcutCoordinator = .shared,
        permissionsStore: LocalPermissionsStore? = nil,
        updateCoordinator: UpdateCoordinator? = nil
    ) {
        self.session = session
        self.shortcutCoordinator = shortcutCoordinator
        self.languageCoordinator = session.languageCoordinator
        self.permissionsStore = permissionsStore ?? LocalPermissionsStore(
            userID: session.effectiveUserID ?? "default"
        )
        self.updateCoordinator = updateCoordinator

        let initialContentSize = NSSize(
            width: Self.windowWidth,
            height: Self.clampedContentHeight(SettingsTab.general.preferredContentHeight)
        )
        let window = SettingsEscapeAwareWindow(
            contentRect: NSRect(origin: .zero, size: initialContentSize),
            styleMask: [.titled, .closable, .miniaturizable],
            backing: .buffered,
            defer: false
        )
        window.title = session.languageCoordinator.localized(SettingsTab.general.titleKey)
        window.titleVisibility = .visible
        window.titlebarAppearsTransparent = false
        window.toolbarStyle = .preference
        window.isMovableByWindowBackground = false
        window.tabbingMode = .disallowed
        window.backgroundColor = .windowBackgroundColor
        window.isReleasedWhenClosed = false
        if ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] == nil {
            window.setFrameAutosaveName(Self.frameAutosaveName)
        }

        let toolbar = NSToolbar(identifier: NSToolbar.Identifier("com.eloxt.fairy.settings.toolbar"))
        toolbar.displayMode = .iconAndLabel
        toolbar.allowsUserCustomization = false
        toolbar.autosavesConfiguration = false
        self.settingsToolbar = toolbar

        let hosting = NSHostingController(rootView: AnyView(EmptyView()))
        hosting.sizingOptions = []
        self.hostingController = hosting

        super.init(window: window)

        toolbar.delegate = self
        window.toolbar = toolbar
        toolbar.selectedItemIdentifier = selectedTab.toolbarItemIdentifier

        window.delegate = self
        window.contentViewController = hostingController
        window.setContentSize(initialContentSize)
        window.onEscapeKey = { [weak self] in
            self?.handleEscapeKey() ?? false
        }

        rebuildActiveTabContent(resizeWindow: true, animated: false)

        languageObserverID = session.languageCoordinator.registerSurfaceObserver(.mainWindow) { [weak self] _ in
            self?.refreshLocalizedChrome()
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

    public static func clampedContentHeight(_ height: CGFloat) -> CGFloat {
        min(maxContentHeight, max(minContentHeight, ceil(height)))
    }

    /// Presents the non-modal Settings window (never runs modal or attaches as a blocking sheet).
    public func present(initialTab: SettingsTab? = nil, relativeTo hostWindow: NSWindow? = nil) {
        permissionsStore.switchUser(userID: session.effectiveUserID)
        permissionsStore.refreshSystemPermissionStatus()
        if let initialTab {
            selectedTab = initialTab
        }
        settingsToolbar.selectedItemIdentifier = selectedTab.toolbarItemIdentifier
        refreshLocalizedChrome()
        rebuildActiveTabContent(resizeWindow: true, animated: false)

        guard let window else { return }
        if !window.isVisible {
            if let host = hostWindow {
                let frameSize = window.frame.size
                let x = floor(host.frame.midX - frameSize.width * 0.5)
                let y = floor(host.frame.midY - frameSize.height * 0.5)
                window.setFrame(NSRect(origin: NSPoint(x: x, y: y), size: frameSize), display: true)
            } else {
                window.center()
            }
        }
        window.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
    }

    public func selectTab(_ tab: SettingsTab, animated: Bool = true) {
        shortcutCoordinator.endRecording()
        selectedTab = tab
        settingsToolbar.selectedItemIdentifier = tab.toolbarItemIdentifier
        window?.title = session.languageCoordinator.localized(tab.titleKey)
        rebuildActiveTabContent(resizeWindow: true, animated: animated)
    }

    public func closeWindow() {
        shortcutCoordinator.endRecording()
        window?.orderOut(nil)
    }

    /// Layered `Esc` dismiss:
    /// 1. If a shortcut is currently being recorded, cancel recording ONLY (keep Settings open).
    /// 2. If a child sheet is attached, let AppKit cancel the sheet.
    /// 3. Otherwise close Settings cleanly.
    public func handleEscapeKey() -> Bool {
        if shortcutCoordinator.isRecordingShortcut {
            shortcutCoordinator.endRecording()
            return true
        }
        if let window, window.attachedSheet != nil {
            return false
        }
        closeWindow()
        return true
    }

    // MARK: - NSToolbarDelegate

    public func toolbarAllowedItemIdentifiers(_ toolbar: NSToolbar) -> [NSToolbarItem.Identifier] {
        SettingsTab.allCases.map(\.toolbarItemIdentifier)
    }

    public func toolbarDefaultItemIdentifiers(_ toolbar: NSToolbar) -> [NSToolbarItem.Identifier] {
        SettingsTab.allCases.map(\.toolbarItemIdentifier)
    }

    public func toolbarSelectableItemIdentifiers(_ toolbar: NSToolbar) -> [NSToolbarItem.Identifier] {
        SettingsTab.allCases.map(\.toolbarItemIdentifier)
    }

    public func toolbar(
        _ toolbar: NSToolbar,
        itemForItemIdentifier itemIdentifier: NSToolbarItem.Identifier,
        willBeInsertedIntoToolbar flag: Bool
    ) -> NSToolbarItem? {
        guard let tab = SettingsTab.from(toolbarItemIdentifier: itemIdentifier) else {
            return nil
        }
        let item = NSToolbarItem(itemIdentifier: itemIdentifier)
        applyLocalizedMetadata(to: item, tab: tab)
        item.target = self
        item.action = #selector(handleToolbarItemClicked(_:))
        toolbarItemsByTab[tab] = item
        return item
    }

    @objc private func handleToolbarItemClicked(_ sender: NSToolbarItem) {
        guard let tab = SettingsTab.from(toolbarItemIdentifier: sender.itemIdentifier) else {
            return
        }
        selectTab(tab, animated: true)
    }

    // MARK: - Localization & Dynamic Top-Left Anchored Resizing

    private func applyLocalizedMetadata(to item: NSToolbarItem, tab: SettingsTab) {
        let title = session.languageCoordinator.localized(tab.titleKey)
        item.label = title
        item.paletteLabel = title
        item.toolTip = title
        item.image = NSImage(systemSymbolName: tab.iconName, accessibilityDescription: title)
    }

    private func refreshLocalizedChrome() {
        window?.title = session.languageCoordinator.localized(selectedTab.titleKey)
        for tab in SettingsTab.allCases {
            if let item = toolbarItemsByTab[tab] {
                applyLocalizedMetadata(to: item, tab: tab)
            }
        }
        if let items = window?.toolbar?.items {
            for item in items {
                if let tab = SettingsTab.from(toolbarItemIdentifier: item.itemIdentifier) {
                    applyLocalizedMetadata(to: item, tab: tab)
                }
            }
        }
        rebuildActiveTabContent(resizeWindow: false, animated: false)
    }

    private func rebuildActiveTabContent(resizeWindow: Bool, animated: Bool) {
        let l10n = session.languageCoordinator
        let tabView: AnyView
        switch selectedTab {
        case .general:
            tabView = AnyView(
                GeneralSettingsView(
                    session: session,
                    shortcutCoordinator: shortcutCoordinator,
                    updateCoordinator: updateCoordinator,
                    onCheckForUpdates: { [weak self] in self?.onCheckForUpdates?() }
                )
            )
        case .account:
            tabView = AnyView(
                AccountSettingsView(
                    session: session,
                    onConfirmSignOut: { [weak self] allDevices in
                        self?.presentSignOutAlert(allDevices: allDevices)
                    }
                )
            )
        case .memory:
            tabView = AnyView(GlobalMemorySettingsView(session: session))
        case .usage:
            tabView = AnyView(UsageSettingsView(session: session))
        case .permissions:
            tabView = AnyView(
                PermissionsSettingsView(
                    session: session,
                    store: permissionsStore,
                    onRequestUnifiedActionsWarning: { [weak self] completion in
                        self?.presentUnifiedActionsWarningAlert(completion: completion)
                    }
                )
            )
        }

        let wrapped = tabView
            .frame(width: Self.windowWidth)
            .fairyNativeAccentGuard()
            .environment(\.locale, l10n.locale)
        hostingController.rootView = AnyView(wrapped)

        if resizeWindow {
            let measuredHeight = resolveTargetContentHeight(for: selectedTab)
            applyTopLeftAnchoredContentSize(
                NSSize(width: Self.windowWidth, height: measuredHeight),
                animated: animated
            )
        }
    }

    private func resolveTargetContentHeight(for tab: SettingsTab) -> CGFloat {
        // Grouped `Form` embeds an expanding `NSScrollView` whose `sizeThatFits` greedily fills
        // the proposed height; use curated per-tab baseline heights clamped to `[320, 680]`.
        Self.clampedContentHeight(tab.preferredContentHeight)
    }

    /// Resizes the window while keeping its top-left corner (`frame.minX`, `frame.maxY`) strictly pinned.
    private func applyTopLeftAnchoredContentSize(_ contentSize: NSSize, animated: Bool) {
        guard let window else { return }
        let oldFrame = window.frame
        let targetFrameSize = window.frameRect(forContentRect: NSRect(origin: .zero, size: contentSize)).size
        let newOriginY = oldFrame.maxY - targetFrameSize.height
        let targetFrame = NSRect(
            origin: NSPoint(x: oldFrame.origin.x, y: newOriginY),
            size: targetFrameSize
        )
        let shouldAnimate = animated && window.isVisible && !FairyAccessibility.shouldReduceMotion
        window.setFrame(targetFrame, display: true, animate: shouldAnimate)
    }

    private func presentSignOutAlert(allDevices: Bool) {
        guard let parentWindow = window else { return }
        let l10n = session.languageCoordinator
        let alert = NSAlert()
        alert.alertStyle = .warning
        alert.messageText = l10n.localized(
            allDevices ? "settings.account.sign_out_all_confirm_title" : "settings.account.sign_out_confirm_title"
        )
        alert.informativeText = l10n.localized(
            allDevices ? "settings.account.sign_out_all_confirm_message" : "settings.account.sign_out_confirm_message"
        )
        alert.addButton(withTitle: l10n.localized("common.cancel"))
        let confirm = alert.addButton(
            withTitle: l10n.localized(allDevices ? "settings.account.sign_out_all" : "settings.account.sign_out_device")
        )
        confirm.hasDestructiveAction = true
        alert.beginSheetModal(for: parentWindow) { [weak self] response in
            guard response == .alertSecondButtonReturn else { return }
            Task { @MainActor [weak self] in
                guard let self else { return }
                self.closeWindow()
                await self.session.logout(allDevices: allDevices)
                self.onDidSignOut?()
            }
        }
    }

    private func presentUnifiedActionsWarningAlert(completion: @escaping @MainActor (Bool) -> Void) {
        guard let parentWindow = window else {
            completion(false)
            return
        }
        let alert = UnifiedActionsWarningAlertFactory.makeAlert(l10n: session.languageCoordinator)
        alert.beginSheetModal(for: parentWindow) { response in
            Task { @MainActor in
                completion(response == .alertSecondButtonReturn)
            }
        }
    }

    public func windowDidResignKey(_ notification: Notification) {
        shortcutCoordinator.endRecording()
    }

    public func windowShouldClose(_ sender: NSWindow) -> Bool {
        shortcutCoordinator.endRecording()
        sender.orderOut(nil)
        return false
    }
}

@MainActor
private final class SettingsEscapeAwareWindow: NSWindow {
    var onEscapeKey: (() -> Bool)?

    override func cancelOperation(_ sender: Any?) {
        if onEscapeKey?() == true {
            return
        }
        super.cancelOperation(sender)
    }
}
