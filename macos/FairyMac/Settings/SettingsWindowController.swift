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

/// Fixed `760x620pt` native 5-Tab Settings window with `208pt` `.sidebar` left navigation rail,
/// Layer 3 right scroll canvas (`maxWidth 720pt`), layered `Esc` dismiss, and zero click-outside dismiss.
@MainActor
public final class SettingsWindowController: NSWindowController, NSWindowDelegate {
    public static let windowSize = NSSize(width: 760, height: 620)
    public static let sidebarWidth: CGFloat = 208

    public let session: AppSessionController
    public let shortcutCoordinator: ShortcutCoordinator
    public let permissionsStore: LocalPermissionsStore
    public let updateCoordinator: UpdateCoordinator?

    public var onCheckForUpdates: (() -> Void)?
    public var onDidSignOut: (() -> Void)?

    public private(set) var selectedTab: SettingsTab = .general

    private let hostingController: NSHostingController<SettingsRootView>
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

        let window = SettingsEscapeAwareWindow(
            contentRect: NSRect(origin: .zero, size: Self.windowSize),
            styleMask: [.titled, .closable, .fullSizeContentView],
            backing: .buffered,
            defer: false
        )
        window.title = session.languageCoordinator.localized("settings.window.title")
        window.titleVisibility = .hidden
        window.titlebarAppearsTransparent = true
        window.isMovableByWindowBackground = false
        window.tabbingMode = .disallowed
        window.backgroundColor = FairyTheme.surfaceInspectorNS
        window.isReleasedWhenClosed = false

        let initialRoot = SettingsRootView(
            session: session,
            shortcutCoordinator: shortcutCoordinator,
            permissionsStore: self.permissionsStore,
            updateCoordinator: updateCoordinator,
            selectedTab: .general,
            onSelectTab: { _ in },
            onCheckForUpdates: {},
            onConfirmSignOut: { _ in },
            onRequestUnifiedActionsWarning: { $0(false) }
        )
        let hosting = NSHostingController(rootView: initialRoot)
        hosting.sizingOptions = []
        hosting.safeAreaRegions = []
        self.hostingController = hosting

        super.init(window: window)
        window.delegate = self
        window.contentViewController = hostingController
        window.setContentSize(Self.windowSize)
        window.onEscapeKey = { [weak self] in
            self?.handleEscapeKey() ?? false
        }

        rebuildRootView()

        languageObserverID = session.languageCoordinator.registerSurfaceObserver(.mainWindow) { [weak self] l10n in
            self?.window?.title = l10n.localized("settings.window.title")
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

    public func present(initialTab: SettingsTab? = nil, relativeTo hostWindow: NSWindow? = nil) {
        permissionsStore.switchUser(userID: session.effectiveUserID)
        permissionsStore.refreshSystemPermissionStatus()
        if let initialTab {
            selectedTab = initialTab
        }
        rebuildRootView()

        guard let window else { return }
        if let host = hostWindow, !window.isVisible {
            let x = floor(host.frame.midX - Self.windowSize.width * 0.5)
            let y = floor(host.frame.midY - Self.windowSize.height * 0.5)
            window.setFrame(NSRect(origin: NSPoint(x: x, y: y), size: Self.windowSize), display: true)
        } else if !window.isVisible {
            window.center()
        }
        window.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
    }

    public func selectTab(_ tab: SettingsTab) {
        shortcutCoordinator.endRecording()
        selectedTab = tab
        rebuildRootView()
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

    private func rebuildRootView() {
        hostingController.rootView = SettingsRootView(
            session: session,
            shortcutCoordinator: shortcutCoordinator,
            permissionsStore: permissionsStore,
            updateCoordinator: updateCoordinator,
            selectedTab: selectedTab,
            onSelectTab: { [weak self] next in
                self?.selectTab(next)
            },
            onCheckForUpdates: { [weak self] in
                self?.onCheckForUpdates?()
            },
            onConfirmSignOut: { [weak self] allDevices in
                self?.presentSignOutAlert(allDevices: allDevices)
            },
            onRequestUnifiedActionsWarning: { [weak self] completion in
                self?.presentUnifiedActionsWarningAlert(completion: completion)
            }
        )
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

private struct SettingsRootView: View {
    let session: AppSessionController
    let shortcutCoordinator: ShortcutCoordinator
    let permissionsStore: LocalPermissionsStore
    let updateCoordinator: UpdateCoordinator?
    let selectedTab: SettingsTab
    let onSelectTab: (SettingsTab) -> Void
    let onCheckForUpdates: () -> Void
    let onConfirmSignOut: (Bool) -> Void
    let onRequestUnifiedActionsWarning: (@escaping @MainActor (Bool) -> Void) -> Void

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    var body: some View {
        HStack(spacing: 0) {
            // Left 208pt native `.sidebar` navigation rail (strictly 5 SingleLine items).
            ZStack {
                FairySidebarVisualEffectBackground()

                VStack(alignment: .leading, spacing: 4) {
                    Spacer().frame(height: MainSplitLayoutModel.sidebarTopSafeArea)

                    ForEach(SettingsTab.allCases) { tab in
                        let isSelected = tab == selectedTab
                        Button {
                            onSelectTab(tab)
                        } label: {
                            HStack(spacing: 9) {
                                Image(systemName: tab.iconName)
                                    .font(.system(size: 13.5, weight: .medium))
                                    .foregroundStyle(isSelected ? FairyTheme.inkPrimary : FairyTheme.inkSecondary)
                                    .frame(width: 18)

                                Text(l10n.localized(tab.titleKey))
                                    .font(FairyTheme.Typography.body13Medium)
                                    .foregroundStyle(isSelected ? FairyTheme.inkPrimary : FairyTheme.inkSecondary)
                                    .lineLimit(1)
                                    .truncationMode(.tail)

                                Spacer(minLength: 0)
                            }
                            .padding(.horizontal, 10)
                            .frame(height: 32)
                            .background(
                                isSelected ? FairyTheme.inkFillSelected : Color.clear,
                                in: RoundedRectangle(cornerRadius: 8, style: .continuous)
                            )
                            .contentShape(RoundedRectangle(cornerRadius: 8, style: .continuous))
                        }
                        .buttonStyle(.plain)
                    }

                    Spacer(minLength: 0)
                }
                .padding(.horizontal, 10)
            }
            .frame(width: SettingsWindowController.sidebarWidth)

            Rectangle()
                .fill(FairyTheme.hairlineDefault)
                .frame(width: FairyTheme.hairlineWidth)

            // Right Layer 3 scrollable settings canvas.
            VStack(alignment: .leading, spacing: 0) {
                HStack {
                    Text(l10n.localized(selectedTab.titleKey))
                        .font(FairyTheme.Typography.heading17)
                        .foregroundStyle(FairyTheme.inkPrimary)
                    Spacer(minLength: 0)
                }
                .padding(.horizontal, 22)
                .padding(.top, 18)
                .padding(.bottom, 12)

                ScrollView(.vertical, showsIndicators: true) {
                    VStack(alignment: .leading, spacing: 14) {
                        switch selectedTab {
                        case .general:
                            GeneralSettingsView(
                                session: session,
                                shortcutCoordinator: shortcutCoordinator,
                                updateCoordinator: updateCoordinator,
                                onCheckForUpdates: onCheckForUpdates
                            )
                        case .account:
                            AccountSettingsView(
                                session: session,
                                onConfirmSignOut: onConfirmSignOut
                            )
                        case .memory:
                            GlobalMemorySettingsView(session: session)
                        case .usage:
                            UsageSettingsView(session: session)
                        case .permissions:
                            PermissionsSettingsView(
                                session: session,
                                store: permissionsStore,
                                onRequestUnifiedActionsWarning: onRequestUnifiedActionsWarning
                            )
                        }
                    }
                    .frame(maxWidth: 720, alignment: .leading)
                    .padding(.horizontal, 22)
                    .padding(.bottom, 22)
                }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .background(FairyTheme.surfaceInspector)
        }
        .frame(width: SettingsWindowController.windowSize.width, height: SettingsWindowController.windowSize.height)
        .environment(\.locale, l10n.locale)
    }
}
