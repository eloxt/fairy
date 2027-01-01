import AppKit
import FairyCore
import Observation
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

/// Persistent observable state driving the single mounted SwiftUI root view inside `SettingsWindowController`
/// so bilingual hot-switches update labels in place without recreating tab views or discarding unsaved `@State`.
@MainActor
@Observable
final class SettingsWindowState {
    var selectedTab: SettingsTab = .general
}

/// Native non-modal `Cmd+,` macOS Preferences window (`NSToolbar` with `.preference` style,
/// 5 selectable SF Symbol tabs, fixed classic `560pt` width, top-left anchored dynamic per-tab height
/// clamped to `visibleFrame`, autosaved window position preservation, 0-restart bilingual hot-switch
/// preserving tab `@State`, and layered `Esc` dismiss).
@MainActor
public final class SettingsWindowController: NSWindowController, NSWindowDelegate, NSToolbarDelegate {
    public static let windowWidth: CGFloat = 560
    public static let minContentHeight: CGFloat = 340
    public static let maxContentHeight: CGFloat = 680
    public static let frameAutosaveName = "com.eloxt.fairy.settingsWindow.frame"

    public let session: AppSessionController
    public let shortcutCoordinator: ShortcutCoordinator
    public let permissionsStore: LocalPermissionsStore
    public let browserRuntimeManager: BrowserRuntimeManager
    public let mv3RelayController: MV3ExtensionRelayController
    public let updateCoordinator: UpdateCoordinator?
    public let workspaceStore: WorkspaceStore?

    public var onCheckForUpdates: (() -> Void)?
    public var onDidSignOut: (() -> Void)?

    /// Deterministic screen visibleFrame override for unit testing top-left resize clamping.
    public var screenVisibleFrameOverrideForTesting: CGRect?
    /// Tracks how many times the SwiftUI root container was mounted (strictly `1` across hot-switches).
    public private(set) var rootViewMountCountForTesting: Int = 0
    /// Internal test hook exposing whether the window has already established a user/autosaved position.
    var hasPositionedOnceForTesting: Bool { hasPositionedOnce }

    public var selectedTab: SettingsTab {
        windowState.selectedTab
    }

    private let windowState = SettingsWindowState()
    private let settingsToolbar: NSToolbar
    private var toolbarItemsByTab: [SettingsTab: NSToolbarItem] = [:]
    private let hostingController: NSHostingController<SettingsWindowRootView>
    private let resolvedAutosaveName: String?
    private var hasPositionedOnce: Bool = false
    private var heightFitGeneration: UInt64 = 0
    private var pendingHeightFitWorkItem: DispatchWorkItem?
    private nonisolated let languageCoordinator: LanguageCoordinator
    private nonisolated(unsafe) var languageObserverID: UUID?

    public init(
        session: AppSessionController,
        shortcutCoordinator: ShortcutCoordinator = .shared,
        permissionsStore: LocalPermissionsStore? = nil,
        browserRuntimeManager: BrowserRuntimeManager? = nil,
        mv3RelayController: MV3ExtensionRelayController? = nil,
        updateCoordinator: UpdateCoordinator? = nil,
        workspaceStore: WorkspaceStore? = nil,
        autosaveNameOverrideForTesting: String? = nil
    ) {
        self.session = session
        self.shortcutCoordinator = shortcutCoordinator
        self.languageCoordinator = session.languageCoordinator
        self.permissionsStore = permissionsStore ?? LocalPermissionsStore(
            userID: session.effectiveUserID ?? "default"
        )
        self.browserRuntimeManager = browserRuntimeManager ?? BrowserRuntimeManager()
        self.mv3RelayController = mv3RelayController ?? MV3ExtensionRelayController()
        self.updateCoordinator = updateCoordinator
        self.workspaceStore = workspaceStore

        let isRunningTests = ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] != nil
        self.resolvedAutosaveName = autosaveNameOverrideForTesting
            ?? (isRunningTests ? nil : Self.frameAutosaveName)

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
        window.backgroundColor = FairyTheme.surfaceSettingsNS
        window.isReleasedWhenClosed = false

        let toolbar = NSToolbar(identifier: NSToolbar.Identifier("com.eloxt.fairy.settings.toolbar"))
        toolbar.displayMode = .iconAndLabel
        toolbar.allowsUserCustomization = false
        toolbar.autosavesConfiguration = false
        self.settingsToolbar = toolbar

        let actionBox = SettingsWindowActionBox()
        let rootView = SettingsWindowRootView(
            session: session,
            shortcutCoordinator: shortcutCoordinator,
            permissionsStore: self.permissionsStore,
            browserRuntimeManager: self.browserRuntimeManager,
            mv3RelayController: self.mv3RelayController,
            updateCoordinator: updateCoordinator,
            workspaceStore: workspaceStore,
            windowState: windowState,
            actionBox: actionBox
        )
        let hosting = NSHostingController(rootView: rootView)
        hosting.sizingOptions = []
        self.hostingController = hosting
        self.rootViewMountCountForTesting = 1

        super.init(window: window)

        actionBox.onCheckForUpdates = { [weak self] in
            self?.onCheckForUpdates?()
        }
        actionBox.onConfirmSignOut = { [weak self] allDevices in
            self?.presentSignOutAlert(allDevices: allDevices)
        }
        actionBox.onRequestUnifiedActionsWarning = { [weak self] completion in
            self?.presentUnifiedActionsWarningAlert(completion: completion)
        }
        actionBox.hostWindowProvider = { [weak self] in
            self?.window
        }
        actionBox.onContentMetricsChanged = { [weak self] in
            guard let self else { return }
            self.scheduleDynamicHeightFit(for: self.selectedTab, animated: true, delay: 0.03)
        }

        toolbar.delegate = self
        window.toolbar = toolbar
        toolbar.selectedItemIdentifier = selectedTab.toolbarItemIdentifier

        window.delegate = self
        window.contentViewController = hostingController
        window.setContentSize(initialContentSize)

        if let autosaveName = resolvedAutosaveName {
            if window.setFrameUsingName(autosaveName) {
                hasPositionedOnce = true
            }
            window.setFrameAutosaveName(autosaveName)
        }

        window.onEscapeKey = { [weak self] in
            self?.handleEscapeKey() ?? false
        }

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

    /// Computes a top-left anchored frame (`minX`, `maxY` preserved when room permits) clamped
    /// strictly inside `visibleFrame` so expanding into tall tabs never clips off-screen.
    public static func clampedTopLeftAnchoredFrame(
        oldFrame: NSRect,
        targetFrameSize: NSSize,
        visibleFrame: NSRect?
    ) -> NSRect {
        var clampedSize = targetFrameSize
        if let visible = visibleFrame, visible.width > 0, visible.height > 0 {
            clampedSize.width = min(clampedSize.width, visible.width)
            clampedSize.height = min(clampedSize.height, visible.height)
        }

        var originX = oldFrame.origin.x
        var originY = oldFrame.maxY - clampedSize.height

        if let visible = visibleFrame, visible.width > 0, visible.height > 0 {
            if originY < visible.minY {
                originY = visible.minY
            }
            if originY + clampedSize.height > visible.maxY {
                originY = visible.maxY - clampedSize.height
            }

            if originX + clampedSize.width > visible.maxX {
                originX = visible.maxX - clampedSize.width
            }
            if originX < visible.minX {
                originX = visible.minX
            }
        }

        return NSRect(
            origin: NSPoint(x: floor(originX), y: floor(originY)),
            size: clampedSize
        )
    }

    /// Presents the non-modal Settings window (never runs modal or attaches as a blocking sheet).
    public func present(initialTab: SettingsTab? = nil, relativeTo hostWindow: NSWindow? = nil) {
        prepareForPresentation(initialTab: initialTab, relativeTo: hostWindow)
        guard let window else { return }
        if ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] != nil {
            window.orderBack(nil)
        } else {
            window.makeKeyAndOrderFront(nil)
            NSApp.activate(ignoringOtherApps: true)
        }
    }

    /// Performs tab sync, localized chrome refresh, first-open positioning (preserving autosaved
    /// or user-dragged position on subsequent opens), and clamped top-left resize.
    func prepareForPresentation(initialTab: SettingsTab? = nil, relativeTo hostWindow: NSWindow? = nil) {
        permissionsStore.switchUser(userID: session.effectiveUserID)
        permissionsStore.refreshSystemPermissionStatus()
        if let initialTab {
            windowState.selectedTab = initialTab
        }
        settingsToolbar.selectedItemIdentifier = selectedTab.toolbarItemIdentifier
        refreshLocalizedChrome()

        guard let window else { return }

        let targetContentSize = NSSize(
            width: Self.windowWidth,
            height: Self.clampedContentHeight(selectedTab.preferredContentHeight)
        )

        if !hasPositionedOnce {
            if let autosaveName = resolvedAutosaveName, window.setFrameUsingName(autosaveName) {
                hasPositionedOnce = true
                applyTopLeftAnchoredContentSize(targetContentSize, animated: false)
            } else {
                let targetFrameSize = window.frameRect(forContentRect: NSRect(origin: .zero, size: targetContentSize)).size
                let visible = resolvedVisibleFrame(for: window, hostWindow: hostWindow)
                let initialOrigin: NSPoint
                if let host = hostWindow {
                    let x = floor(host.frame.midX - targetFrameSize.width * 0.5)
                    let y = floor(host.frame.midY - targetFrameSize.height * 0.5)
                    initialOrigin = NSPoint(x: x, y: y)
                } else if let visible {
                    let x = floor(visible.midX - targetFrameSize.width * 0.5)
                    let y = floor(visible.midY - targetFrameSize.height * 0.5)
                    initialOrigin = NSPoint(x: x, y: y)
                } else {
                    window.setContentSize(targetContentSize)
                    window.center()
                    hasPositionedOnce = true
                    scheduleDynamicHeightFit(for: selectedTab, animated: false, delay: 0.01)
                    return
                }
                let rawFrame = NSRect(origin: initialOrigin, size: targetFrameSize)
                let clamped = Self.clampedTopLeftAnchoredFrame(
                    oldFrame: rawFrame,
                    targetFrameSize: targetFrameSize,
                    visibleFrame: visible
                )
                window.setFrame(clamped, display: true, animate: false)
                hasPositionedOnce = true
            }
        } else {
            applyTopLeftAnchoredContentSize(targetContentSize, animated: false)
        }

        scheduleDynamicHeightFit(for: selectedTab, animated: false, delay: 0.01)
    }

    public func selectTab(_ tab: SettingsTab, animated: Bool = true) {
        shortcutCoordinator.endRecording()
        windowState.selectedTab = tab
        settingsToolbar.selectedItemIdentifier = tab.toolbarItemIdentifier
        window?.title = session.languageCoordinator.localized(tab.titleKey)
        applyTopLeftAnchoredContentSize(
            NSSize(width: Self.windowWidth, height: Self.clampedContentHeight(tab.preferredContentHeight)),
            animated: animated
        )
        scheduleDynamicHeightFit(for: tab, animated: animated, delay: 0.01)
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

    /// Updates `window.title` and all 5 `NSToolbarItem` labels/tooltips in place WITHOUT replacing
    /// `hostingController.rootView`, so active tab `@State` is strictly preserved across hot-switches.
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
    }

    /// Measures the natural ideal content height of the currently mounted Settings tab without
    /// ever clamping upward to `docView.frame.height` (which stretches to the scroll viewport)
    /// and without any fixed upward bias, so switching from a tall tab back to a short tab always
    /// shrinks cleanly and repeated tab switches never creep upward.
    private func measuredActiveTabContentHeight() -> CGFloat? {
        guard let rootView = window?.contentView, rootView.bounds.width > 0 else { return nil }
        rootView.layoutSubtreeIfNeeded()
        guard let scrollView = findPrimaryScrollView(in: rootView),
              let docView = scrollView.documentView else {
            return nil
        }
        docView.layoutSubtreeIfNeeded()
        guard let naturalDocHeight = Self.measureNaturalDocumentHeight(docView: docView, scrollView: scrollView),
              naturalDocHeight > 120,
              naturalDocHeight < 4000 else {
            return nil
        }
        let nonScrollChrome = max(0, rootView.bounds.height - scrollView.frame.height)
        return Self.clampedContentHeight(naturalDocHeight + nonScrollChrome)
    }

    private static func measureNaturalDocumentHeight(docView: NSView, scrollView: NSScrollView) -> CGFloat? {
        if let tableView = docView as? NSTableView {
            let rowCount = tableView.numberOfRows
            guard rowCount > 0 else { return nil }
            let lastRowMaxY = tableView.rect(ofRow: rowCount - 1).maxY
            let insets = scrollView.contentInsets
            return lastRowMaxY + insets.top + insets.bottom
        }

        let fittingH = docView.fittingSize.height
        if fittingH.isFinite, fittingH > 120, fittingH < 4000 {
            return fittingH
        }

        let visibleSubviews = docView.subviews.filter { !$0.isHidden && $0.frame.height > 0.5 }
        guard !visibleSubviews.isEmpty else { return nil }
        let insets = scrollView.contentInsets
        if docView.isFlipped {
            let maxY = visibleSubviews.map(\.frame.maxY).max() ?? 0
            return maxY + insets.top + insets.bottom
        } else {
            let minY = visibleSubviews.map(\.frame.minY).min() ?? 0
            let maxY = visibleSubviews.map(\.frame.maxY).max() ?? 0
            return (maxY - minY) + insets.top + insets.bottom
        }
    }

    private func scheduleDynamicHeightFit(for tab: SettingsTab, animated: Bool, delay: TimeInterval = 0.01) {
        pendingHeightFitWorkItem?.cancel()
        heightFitGeneration &+= 1
        let generation = heightFitGeneration

        let workItem = DispatchWorkItem { [weak self] in
            MainActor.assumeIsolated {
                guard let self,
                      self.heightFitGeneration == generation,
                      self.selectedTab == tab,
                      let window = self.window else {
                    return
                }
                guard let measured = self.measuredActiveTabContentHeight() else { return }
                let currentH = window.contentRect(forFrameRect: window.frame).height
                if abs(measured - currentH) > 2 {
                    self.applyTopLeftAnchoredContentSize(
                        NSSize(width: Self.windowWidth, height: measured),
                        animated: animated
                    )
                }
            }
        }
        pendingHeightFitWorkItem = workItem
        if delay <= 0 {
            DispatchQueue.main.async(execute: workItem)
        } else {
            DispatchQueue.main.asyncAfter(deadline: .now() + delay, execute: workItem)
        }
    }

    private func findPrimaryScrollView(in view: NSView) -> NSScrollView? {
        if let scroll = view as? NSScrollView {
            return scroll
        }
        for subview in view.subviews {
            if let found = findPrimaryScrollView(in: subview) {
                return found
            }
        }
        return nil
    }

    private func resolvedVisibleFrame(for window: NSWindow, hostWindow: NSWindow? = nil) -> NSRect? {
        if let override = screenVisibleFrameOverrideForTesting {
            return override
        }
        return (hostWindow?.screen ?? window.screen ?? NSScreen.main)?.visibleFrame
    }

    /// Resizes the window while keeping its top-left corner (`frame.minX`, `frame.maxY`) pinned
    /// and clamping cleanly inside `visibleFrame` so tall tabs never clip past screen edges.
    private func applyTopLeftAnchoredContentSize(_ contentSize: NSSize, animated: Bool) {
        guard let window else { return }
        let oldFrame = window.frame
        let targetFrameSize = window.frameRect(forContentRect: NSRect(origin: .zero, size: contentSize)).size
        let targetFrame = Self.clampedTopLeftAnchoredFrame(
            oldFrame: oldFrame,
            targetFrameSize: targetFrameSize,
            visibleFrame: resolvedVisibleFrame(for: window)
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

    public func windowDidMove(_ notification: Notification) {
        hasPositionedOnce = true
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
private final class SettingsWindowActionBox {
    var onCheckForUpdates: (() -> Void)?
    var onConfirmSignOut: ((Bool) -> Void)?
    var onRequestUnifiedActionsWarning: ((@escaping @MainActor (Bool) -> Void) -> Void)?
    var hostWindowProvider: (() -> NSWindow?)?
    var onContentMetricsChanged: (() -> Void)?
}

/// Single persistent root SwiftUI container mounted once inside `SettingsWindowController`.
private struct SettingsWindowRootView: View {
    let session: AppSessionController
    let shortcutCoordinator: ShortcutCoordinator
    let permissionsStore: LocalPermissionsStore
    let browserRuntimeManager: BrowserRuntimeManager
    let mv3RelayController: MV3ExtensionRelayController
    let updateCoordinator: UpdateCoordinator?
    let workspaceStore: WorkspaceStore?
    @Bindable var windowState: SettingsWindowState
    let actionBox: SettingsWindowActionBox

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    var body: some View {
        Group {
            switch windowState.selectedTab {
            case .general:
                GeneralSettingsView(
                    session: session,
                    shortcutCoordinator: shortcutCoordinator,
                    updateCoordinator: updateCoordinator,
                    onCheckForUpdates: { actionBox.onCheckForUpdates?() }
                )
            case .account:
                AccountSettingsView(
                    session: session,
                    hostWindowProvider: { actionBox.hostWindowProvider?() },
                    onConfirmSignOut: { allDevices in
                        actionBox.onConfirmSignOut?(allDevices)
                    }
                )
            case .memory:
                GlobalMemorySettingsView(session: session)
            case .usage:
                UsageSettingsView(
                    session: session,
                    workspaceStore: workspaceStore,
                    onContentLayoutChanged: { actionBox.onContentMetricsChanged?() }
                )
            case .permissions:
                PermissionsSettingsView(
                    session: session,
                    store: permissionsStore,
                    browserRuntimeManager: browserRuntimeManager,
                    mv3RelayController: mv3RelayController,
                    hostWindowProvider: { actionBox.hostWindowProvider?() },
                    onContentLayoutChanged: { actionBox.onContentMetricsChanged?() },
                    onRequestUnifiedActionsWarning: { completion in
                        actionBox.onRequestUnifiedActionsWarning?(completion)
                    }
                )
            }
        }
        .frame(width: SettingsWindowController.windowWidth)
        .background(FairyTheme.surfaceSettings)
        .fairyNativeAccentGuard()
        .environment(\.locale, l10n.locale)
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
