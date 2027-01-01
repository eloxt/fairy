import AppKit
import FairyCore
import SwiftUI

/// Tab 5 of Settings: V2.20 4-section Local Permissions panel using native `Form(.grouped)`:
/// 1. Authorization Mode (`tiered` vs `allow_all` + confirm high-risk shell)
/// 2. Actions unified toggle ("Open files and run tasks" + first-enable Warning NSAlert with default focus
///    strictly locked to Cancel + `actions_unified_v220` anti-escalation + authorized directories list)
/// 3. QuickChat Context Awareness (`AXIsProcessTrusted()` zero-prompt pill + System Settings link)
/// 4. Screen & Clipboard (`CGPreflightScreenCaptureAccess()` pill + System Settings link).
public struct PermissionsSettingsView: View {
    public let session: AppSessionController
    public let store: LocalPermissionsStore
    public let browserRuntimeManager: BrowserRuntimeManager
    public let mv3RelayController: MV3ExtensionRelayController
    public let hostWindowProvider: () -> NSWindow?
    public let onExportExtension: (() -> Void)?
    public let onContentLayoutChanged: (() -> Void)?
    public let onRequestUnifiedActionsWarning: (@escaping @MainActor (Bool) -> Void) -> Void

    public init(
        session: AppSessionController,
        store: LocalPermissionsStore,
        browserRuntimeManager: BrowserRuntimeManager? = nil,
        mv3RelayController: MV3ExtensionRelayController? = nil,
        hostWindowProvider: @escaping () -> NSWindow? = { NSApp.keyWindow },
        onExportExtension: (() -> Void)? = nil,
        onContentLayoutChanged: (() -> Void)? = nil,
        onRequestUnifiedActionsWarning: @escaping (@escaping @MainActor (Bool) -> Void) -> Void
    ) {
        self.session = session
        self.store = store
        self.browserRuntimeManager = browserRuntimeManager ?? BrowserRuntimeManager()
        self.mv3RelayController = mv3RelayController ?? MV3ExtensionRelayController()
        self.hostWindowProvider = hostWindowProvider
        self.onExportExtension = onExportExtension
        self.onContentLayoutChanged = onContentLayoutChanged
        self.onRequestUnifiedActionsWarning = onRequestUnifiedActionsWarning
    }

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    public var body: some View {
        Form {
            // Section 1: Authorization Mode
            Section(l10n.localized("settings.permissions.mode_section_title")) {
                VStack(alignment: .leading, spacing: 5) {
                    LabeledContent(l10n.localized("settings.permissions.mode_label")) {
                        FairyAdaptiveGlassSegmentedControl(
                            segments: [
                                .init(value: ClientPermissionMode.tiered, title: l10n.localized("settings.permissions.mode.tiered")),
                                .init(value: ClientPermissionMode.allowAll, title: l10n.localized("settings.permissions.mode.allow_all")),
                            ],
                            selection: Binding(
                                get: { store.config.permissionMode },
                                set: { store.setPermissionMode($0) }
                            ),
                            equalWidth: false,
                            controlHeight: 26,
                            surface: .card
                        )
                    }

                    Text(l10n.localized("settings.permissions.mode_footnote"))
                        .font(FairyTheme.Typography.micro11)
                        .foregroundStyle(FairyTheme.inkMuted)
                        .fixedSize(horizontal: false, vertical: true)
                }

                Toggle(
                    isOn: Binding(
                        get: { store.config.confirmHighRiskShell },
                        set: { store.setConfirmHighRiskShell($0) }
                    )
                ) {
                    VStack(alignment: .leading, spacing: 2) {
                        Text(l10n.localized("settings.permissions.confirm_high_risk_title"))
                        Text(l10n.localized("settings.permissions.confirm_high_risk_footnote"))
                            .font(FairyTheme.Typography.micro11)
                            .foregroundStyle(FairyTheme.inkMuted)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
                .toggleStyle(.switch)
            }

            // Section 2: Actions Unified Toggle + Authorized Directories
            Section(l10n.localized("settings.permissions.actions_section_title")) {
                Toggle(
                    l10n.localized("settings.permissions.actions_unified_title"),
                    isOn: Binding(
                        get: { store.config.actionsUnifiedEnabled },
                        set: { next in
                            if next && !store.config.actionsUnifiedEnabled {
                                onRequestUnifiedActionsWarning { confirmed in
                                    if confirmed {
                                        store.setActionsUnified(true)
                                    }
                                }
                            } else {
                                store.setActionsUnified(false)
                            }
                        }
                    )
                )
                .toggleStyle(.switch)

                if store.config.hasLegacyPartialActions {
                    Text(l10n.localized("settings.permissions.legacy_partial_notice"))
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.semanticWarning)
                }

                LabeledContent(l10n.localized("settings.permissions.authorized_dirs_title")) {
                    Button(l10n.localized("settings.permissions.add_folder_action")) {
                        pickAuthorizedFolder()
                    }
                    .buttonStyle(.bordered)
                    .controlSize(.small)
                }

                if store.config.authorizedDirs.isEmpty {
                    Text(l10n.localized("settings.permissions.authorized_dirs_empty"))
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkMuted)
                } else {
                    ForEach(store.config.authorizedDirs, id: \.self) { dir in
                        HStack(spacing: 8) {
                            Image(systemName: "folder")
                                .font(.system(size: 12))
                                .foregroundStyle(FairyTheme.inkSecondary)
                            Text(LocalToolsPermissionsConfig.formatDisplayPath(dir))
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkPrimary)
                                .lineLimit(1)
                                .truncationMode(.middle)
                            Spacer(minLength: 4)
                            Button {
                                guard FileManager.default.fileExists(atPath: dir) else { return }
                                NSWorkspace.shared.activateFileViewerSelecting([URL(fileURLWithPath: dir)])
                            } label: {
                                Image(systemName: "arrow.up.forward.square")
                                    .font(.system(size: 11, weight: .medium))
                            }
                            .buttonStyle(FairyIconButtonStyle(size: 22, cornerRadius: 6, normalForeground: FairyTheme.inkMuted))
                            .help(l10n.localized("settings.permissions.reveal_in_finder"))
                            .accessibilityLabel(l10n.localized("settings.permissions.reveal_in_finder"))

                            Button {
                                store.removeAuthorizedDirectory(dir)
                            } label: {
                                Image(systemName: "xmark")
                                    .font(.system(size: 10.5, weight: .semibold))
                            }
                            .buttonStyle(
                                FairyIconButtonStyle(
                                    size: 22,
                                    cornerRadius: 6,
                                    isDestructive: true,
                                    normalForeground: FairyTheme.inkMuted
                                )
                            )
                            .help(l10n.localized("common.delete"))
                            .accessibilityLabel(l10n.localized("common.delete"))
                        }
                    }
                }
            }

            // Section 3: QuickChat Context Awareness (Accessibility zero-prompt probe)
            Section(l10n.localized("settings.permissions.quickchat_section_title")) {
                HStack(spacing: 8) {
                    Text(l10n.localized("settings.permissions.quickchat_context_title"))
                        .font(FairyTheme.Typography.body13)
                        .foregroundStyle(FairyTheme.inkPrimary)
                    Spacer(minLength: 4)
                    permissionStatusPill(granted: store.isAccessibilityTrusted)
                    Toggle(
                        l10n.localized("settings.permissions.quickchat_context_title"),
                        isOn: Binding(
                            get: { store.config.quickChatAutoContext },
                            set: { store.setQuickChatAutoContext($0) }
                        )
                    )
                    .labelsHidden()
                    .toggleStyle(.switch)
                }

                if !store.isAccessibilityTrusted {
                    HStack {
                        Text(l10n.localized("settings.permissions.accessibility_hint"))
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.inkMuted)
                        Spacer(minLength: 8)
                        Button(l10n.localized("settings.permissions.open_system_settings")) {
                            store.openPrivacyPane(.accessibility)
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.small)
                    }
                }
            }

            // Section 4: Screen & Clipboard (Screen Recording zero-prompt preflight)
            Section(l10n.localized("settings.permissions.screen_clipboard_section_title")) {
                HStack(spacing: 8) {
                    Text(l10n.localized("settings.permissions.screen_capture_title"))
                        .font(FairyTheme.Typography.body13)
                        .foregroundStyle(FairyTheme.inkPrimary)
                    Spacer(minLength: 4)
                    permissionStatusPill(granted: store.isScreenRecordingGranted)
                    Toggle(
                        l10n.localized("settings.permissions.screen_capture_title"),
                        isOn: Binding(
                            get: { store.config.allowScreenCapture },
                            set: { store.setAllowScreenCapture($0) }
                        )
                    )
                    .labelsHidden()
                    .toggleStyle(.switch)
                }

                if !store.isScreenRecordingGranted {
                    HStack {
                        Text(l10n.localized("settings.permissions.screen_recording_hint"))
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.inkMuted)
                        Spacer(minLength: 8)
                        Button(l10n.localized("settings.permissions.open_system_settings")) {
                            store.openPrivacyPane(.screenCapture)
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.small)
                    }
                }

                Toggle(
                    l10n.localized("settings.permissions.clipboard_title"),
                    isOn: Binding(
                        get: { store.config.allowClipboard },
                        set: { store.setAllowClipboard($0) }
                    )
                )
                .toggleStyle(.switch)
            }

            // Section 5: Browser Control (V4.4 Phase 1 + Phase 2)
            BrowserPermissionsSectionView(
                l10n: l10n,
                store: store,
                browserRuntimeManager: browserRuntimeManager,
                mv3RelayController: mv3RelayController,
                hostWindowProvider: hostWindowProvider,
                onExportExtension: onExportExtension,
                onContentLayoutChanged: onContentLayoutChanged
            )
        }
        .formStyle(.grouped)
        .fairySettingsGroupedSurface()
        .fairyNativeAccentGuard()
        .onChange(of: store.config.authorizedDirs.count) { _, _ in
            onContentLayoutChanged?()
        }
        .onAppear {
            store.refreshSystemPermissionStatus()
            browserRuntimeManager.refreshDetection()
        }
        .onReceive(NotificationCenter.default.publisher(for: NSApplication.didBecomeActiveNotification)) { _ in
            store.refreshSystemPermissionStatus()
            browserRuntimeManager.refreshDetection()
        }
    }

    private func permissionStatusPill(granted: Bool) -> some View {
        HStack(spacing: 5) {
            Circle()
                .fill(granted ? FairyTheme.semanticSuccess : FairyTheme.semanticWarning)
                .frame(width: 6, height: 6)
            Text(
                l10n.localized(
                    granted
                        ? "settings.permissions.status.granted"
                        : "settings.permissions.status.not_granted"
                )
            )
            .font(FairyTheme.Typography.micro11)
            .foregroundStyle(granted ? FairyTheme.semanticSuccess : FairyTheme.semanticWarning)
        }
        .padding(.horizontal, 8)
        .padding(.vertical, 2)
        .background(
            granted ? FairyTheme.semanticSuccessSoft : FairyTheme.semanticWarningSoft,
            in: Capsule()
        )
    }

    private func pickAuthorizedFolder() {
        let panel = NSOpenPanel()
        panel.canChooseFiles = false
        panel.canChooseDirectories = true
        panel.allowsMultipleSelection = false
        panel.canCreateDirectories = true

        let handlePanelResult: @MainActor (NSApplication.ModalResponse) -> Void = { response in
            guard response == .OK, let url = panel.url else { return }
            store.addAuthorizedDirectory(url.path)
        }

        if let hostWindow = hostWindowProvider() {
            guard hostWindow.attachedSheet == nil else { return }
            panel.beginSheetModal(for: hostWindow) { response in
                Task { @MainActor in
                    handlePanelResult(response)
                }
            }
        } else {
            panel.begin { response in
                Task { @MainActor in
                    handlePanelResult(response)
                }
            }
        }
    }
}

/// Dedicated Section 5 view owning its `@State` cleanly for both `PermissionsSettingsView`
/// and isolated visual verification renders.
internal struct BrowserPermissionsSectionView: View {
    let l10n: LanguageCoordinator
    let store: LocalPermissionsStore
    let browserRuntimeManager: BrowserRuntimeManager
    let mv3RelayController: MV3ExtensionRelayController
    let hostWindowProvider: () -> NSWindow?
    let onExportExtension: (() -> Void)?
    let onContentLayoutChanged: (() -> Void)?

    @State private var browserDataClearedNotice: Bool = false
    @State private var browserActionError: String?
    @State private var showClearDataConfirmAlert: Bool = false
    @State private var showRemoveEngineConfirmAlert: Bool = false
    @State private var isExtensionGuideExpanded: Bool = true
    @State private var copiedPairingCodeNotice: Bool = false
    @State private var exportedExtensionNotice: Bool = false
    @State private var copyNoticeTask: Task<Void, Never>?
    @State private var exportNoticeTask: Task<Void, Never>?
    @State private var clearDataNoticeTask: Task<Void, Never>?

    init(
        l10n: LanguageCoordinator,
        store: LocalPermissionsStore,
        browserRuntimeManager: BrowserRuntimeManager,
        mv3RelayController: MV3ExtensionRelayController = MV3ExtensionRelayController(),
        hostWindowProvider: @escaping () -> NSWindow? = { NSApp.keyWindow },
        onExportExtension: (() -> Void)? = nil,
        onContentLayoutChanged: (() -> Void)? = nil
    ) {
        self.l10n = l10n
        self.store = store
        self.browserRuntimeManager = browserRuntimeManager
        self.mv3RelayController = mv3RelayController
        self.hostWindowProvider = hostWindowProvider
        self.onExportExtension = onExportExtension
        self.onContentLayoutChanged = onContentLayoutChanged
    }

    private var hasInstalledBrowserEngine: Bool {
        browserRuntimeManager.installState.isReady
    }

    var body: some View {
        Section(l10n.localized("browser.settings.section")) {
            HStack(alignment: .center, spacing: 8) {
                VStack(alignment: .leading, spacing: 2) {
                    Text(l10n.localized("browser.settings.toggle"))
                        .font(FairyTheme.Typography.body13)
                        .foregroundStyle(FairyTheme.inkPrimary)
                    Text(
                        l10n.localized(
                            store.config.browserControlMode == .dailyBrowserExtension
                                ? "browser.settings.footer.extension"
                                : "browser.settings.footer"
                        )
                    )
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.inkMuted)
                    .fixedSize(horizontal: false, vertical: true)
                }
                .frame(maxWidth: .infinity, alignment: .leading)

                if store.config.allowBrowserAutomation {
                    browserRuntimeStatusPill
                }

                Toggle(
                    l10n.localized("browser.settings.toggle"),
                    isOn: Binding(
                        get: { store.config.allowBrowserAutomation },
                        set: { store.setAllowBrowserAutomation($0) }
                    )
                )
                .labelsHidden()
                .toggleStyle(.switch)
            }

            if store.config.allowBrowserAutomation {
                Picker(
                    l10n.localized("browser.settings.mode_label"),
                    selection: Binding(
                        get: { store.config.browserControlMode },
                        set: { nextMode in
                            browserActionError = nil
                            store.setBrowserControlMode(nextMode)
                        }
                    )
                ) {
                    Text(l10n.localized("browser.settings.mode.isolated"))
                        .tag(BrowserControlMode.isolatedBrowser)
                    Text(l10n.localized("browser.settings.mode.extension"))
                        .tag(BrowserControlMode.dailyBrowserExtension)
                }
                .pickerStyle(.menu)

                if store.config.browserControlMode == .dailyBrowserExtension {
                    dailyBrowserExtensionGuideView
                } else {
                    browserRuntimeStatusRow

                    if hasInstalledBrowserEngine {
                        HStack(spacing: 8) {
                            Button(l10n.localized("browser.settings.clear_data")) {
                                showClearDataConfirmAlert = true
                            }
                            .buttonStyle(.bordered)
                            .controlSize(.small)

                            if case .managedReady = browserRuntimeManager.installState {
                                Button(role: .destructive) {
                                    showRemoveEngineConfirmAlert = true
                                } label: {
                                    Text(l10n.localized("browser.settings.remove_engine"))
                                }
                                .buttonStyle(.bordered)
                                .controlSize(.small)
                            }

                            Spacer(minLength: 0)

                            if browserDataClearedNotice {
                                Text(l10n.localized("browser.settings.clear_data.done"))
                                    .font(FairyTheme.Typography.caption12)
                                    .foregroundStyle(FairyTheme.semanticSuccess)
                            }
                        }
                    }
                }

                if let browserActionError, !browserActionError.isEmpty {
                    Text(browserActionError)
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.semanticDanger)
                }
            }
        }
        .alert(
            l10n.localized("browser.settings.clear_data.title"),
            isPresented: $showClearDataConfirmAlert
        ) {
            Button(l10n.localized("browser.settings.clear_data"), role: .destructive) {
                clearBrowserSiteData()
            }
            Button(l10n.localized("common.cancel"), role: .cancel) {}
        } message: {
            Text(l10n.localized("browser.settings.clear_data.message"))
        }
        .alert(
            l10n.localized("browser.settings.remove_engine.title"),
            isPresented: $showRemoveEngineConfirmAlert
        ) {
            Button(l10n.localized("browser.settings.remove_engine"), role: .destructive) {
                removeManagedBrowserComponent()
            }
            Button(l10n.localized("common.cancel"), role: .cancel) {}
        } message: {
            Text(l10n.localized("browser.settings.remove_engine.message"))
        }
        .onChange(of: store.config.allowBrowserAutomation) { _, _ in
            onContentLayoutChanged?()
        }
        .onChange(of: store.config.browserControlMode) { _, _ in
            onContentLayoutChanged?()
        }
        .onChange(of: isExtensionGuideExpanded) { _, _ in
            onContentLayoutChanged?()
        }
        .onDisappear {
            copyNoticeTask?.cancel()
            copyNoticeTask = nil
            exportNoticeTask?.cancel()
            exportNoticeTask = nil
            clearDataNoticeTask?.cancel()
            clearDataNoticeTask = nil
        }
    }

    @ViewBuilder
    private var dailyBrowserExtensionGuideView: some View {
        DisclosureGroup(isExpanded: $isExtensionGuideExpanded) {
            VStack(alignment: .leading, spacing: 12) {
                // Step 1: Install extension
                VStack(alignment: .leading, spacing: 5) {
                    Text(l10n.localized("browser.settings.extension.step1_title"))
                        .font(FairyTheme.Typography.caption12Medium)
                        .foregroundStyle(FairyTheme.inkPrimary)
                    Text(l10n.localized("browser.settings.extension.step1_hint"))
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkMuted)
                        .fixedSize(horizontal: false, vertical: true)
                    HStack(spacing: 8) {
                        Button(l10n.localized("browser.settings.extension.export_action")) {
                            triggerExportExtension()
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.small)

                        if exportedExtensionNotice {
                            Text(l10n.localized("browser.settings.extension.exported_notice"))
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.semanticSuccess)
                        }
                        Spacer(minLength: 0)
                    }
                }

                Rectangle()
                    .fill(FairyTheme.hairlineSubtle)
                    .frame(height: FairyTheme.hairlineWidth)

                // Step 2: One-time pairing code
                VStack(alignment: .leading, spacing: 5) {
                    Text(l10n.localized("browser.settings.extension.step2_title"))
                        .font(FairyTheme.Typography.caption12Medium)
                        .foregroundStyle(FairyTheme.inkPrimary)
                    Text(l10n.localized("browser.settings.extension.step2_hint"))
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkMuted)
                        .fixedSize(horizontal: false, vertical: true)
                    HStack(spacing: 6) {
                        Text(mv3RelayController.pairingCode.isEmpty ? "—" : mv3RelayController.pairingCode)
                            .font(.system(size: 11.5, weight: .medium, design: .monospaced))
                            .foregroundStyle(FairyTheme.inkPrimary)
                            .lineLimit(1)
                            .truncationMode(.middle)
                            .textSelection(.enabled)
                            .padding(.horizontal, 8)
                            .padding(.vertical, 5)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .background(FairyTheme.modalWell, in: RoundedRectangle(cornerRadius: 6, style: .continuous))
                            .overlay(
                                RoundedRectangle(cornerRadius: 6, style: .continuous)
                                    .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
                            )

                        Button(
                            l10n.localized(copiedPairingCodeNotice ? "common.copied" : "common.copy")
                        ) {
                            copyPairingCode()
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.small)
                        .disabled(mv3RelayController.pairingCode.isEmpty)

                        Button(l10n.localized("common.refresh")) {
                            mv3RelayController.refreshPairingCode()
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.small)
                    }
                }

                Rectangle()
                    .fill(FairyTheme.hairlineSubtle)
                    .frame(height: FairyTheme.hairlineWidth)

                // Step 3: Live connection status
                VStack(alignment: .leading, spacing: 5) {
                    Text(l10n.localized("browser.settings.extension.step3_title"))
                        .font(FairyTheme.Typography.caption12Medium)
                        .foregroundStyle(FairyTheme.inkPrimary)
                    HStack(spacing: 8) {
                        if mv3RelayController.isConnected {
                            let browserName = mv3RelayController.connectedBrowserName ?? "Chrome"
                            Circle()
                                .fill(FairyTheme.semanticSuccess)
                                .frame(width: 7, height: 7)
                            Text(
                                l10n.localized(
                                    "browser.settings.extension.status_connected",
                                    args: ["browser": browserName]
                                )
                            )
                            .font(FairyTheme.Typography.caption12Medium)
                            .foregroundStyle(FairyTheme.inkPrimary)
                            Spacer(minLength: 8)
                            Button(l10n.localized("browser.settings.extension.disconnect")) {
                                mv3RelayController.disconnectExtension()
                            }
                            .buttonStyle(.bordered)
                            .controlSize(.small)
                        } else {
                            Circle()
                                .fill(FairyTheme.inkMuted)
                                .frame(width: 7, height: 7)
                            Text(l10n.localized("browser.settings.extension.status_waiting"))
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkSecondary)
                            Spacer(minLength: 0)
                        }
                    }
                }
            }
            .padding(.top, 6)
        } label: {
            Text(l10n.localized("browser.settings.extension.guide_title"))
                .font(FairyTheme.Typography.caption12Medium)
                .foregroundStyle(FairyTheme.inkPrimary)
        }

        if let relayError = mv3RelayController.lastErrorMessage, !relayError.isEmpty {
            HStack(alignment: .center, spacing: 8) {
                Image(systemName: "exclamationmark.triangle.fill")
                    .font(.system(size: 11, weight: .semibold))
                    .foregroundStyle(FairyTheme.semanticWarning)
                Text(localizedRuntimeError(relayError))
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.inkPrimary)
                    .fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: 8)
                Button(l10n.localized("browser.settings.extension.retry_action")) {
                    mv3RelayController.ensureRelayRunning()
                }
                .buttonStyle(.bordered)
                .controlSize(.small)
            }
        }
    }

    @ViewBuilder
    private var browserRuntimeStatusRow: some View {
        switch browserRuntimeManager.installState {
        case .systemReady(let browserName, _):
            VStack(alignment: .leading, spacing: 3) {
                HStack(spacing: 6) {
                    Circle()
                        .fill(FairyTheme.semanticSuccess)
                        .frame(width: 6, height: 6)
                    Text(l10n.localized("browser.settings.status.system_ready", args: ["browser": browserName]))
                        .font(FairyTheme.Typography.caption12Medium)
                        .foregroundStyle(FairyTheme.inkPrimary)
                }
                Text(l10n.localized("browser.settings.guide.system_ready_hint", args: ["browser": browserName]))
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.inkMuted)
                    .fixedSize(horizontal: false, vertical: true)
            }

        case .managedReady(let version, _):
            let diskSizeText = formatDiskUsage(browserRuntimeManager.managedRuntimeDiskUsageBytes())
            VStack(alignment: .leading, spacing: 3) {
                HStack(spacing: 6) {
                    Circle()
                        .fill(FairyTheme.semanticSuccess)
                        .frame(width: 6, height: 6)
                    Text(l10n.localized("browser.settings.status.managed_ready"))
                        .font(FairyTheme.Typography.caption12Medium)
                        .foregroundStyle(FairyTheme.inkPrimary)
                    if !version.isEmpty {
                        Text("v\(version)")
                            .font(FairyTheme.Typography.micro11)
                            .foregroundStyle(FairyTheme.inkMuted)
                            .fairyMonospacedDigits()
                    }
                }
                Text(l10n.localized("browser.settings.disk_usage", args: ["size": diskSizeText]))
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.inkMuted)
                    .fairyMonospacedDigits()
                    .fixedSize(horizontal: false, vertical: true)
            }

        case .notInstalled:
            VStack(alignment: .leading, spacing: 6) {
                Text(l10n.localized("browser.settings.guide.not_installed_hint"))
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.inkMuted)
                    .fixedSize(horizontal: false, vertical: true)
                Button {
                    browserRuntimeManager.startManagedInstall()
                } label: {
                    Text(l10n.localized("browser.settings.enable_managed"))
                        .fairyProminentButtonLabel(isDestructive: false)
                }
                .buttonStyle(.borderedProminent)
                .controlSize(.small)
                .tint(FairyTheme.accentPrimary)
            }

        case .downloading(let progress, let downloadedBytes, let totalBytes):
            VStack(alignment: .leading, spacing: 6) {
                HStack {
                    Text(l10n.localized("browser.settings.status.downloading"))
                        .font(FairyTheme.Typography.caption12Medium)
                        .foregroundStyle(FairyTheme.inkPrimary)
                    Spacer(minLength: 8)
                    Text(formatDownloadProgress(progress: progress, downloaded: downloadedBytes, total: totalBytes))
                        .font(FairyTheme.Typography.micro11)
                        .foregroundStyle(FairyTheme.inkMuted)
                        .fairyMonospacedDigits()
                }
                ProgressView(value: max(0.0, min(1.0, progress)))
                    .progressViewStyle(.linear)
                    .tint(FairyTheme.accentPrimary)
                HStack {
                    Spacer(minLength: 0)
                    Button(l10n.localized("browser.settings.cancel_download")) {
                        browserRuntimeManager.cancelManagedInstall()
                    }
                    .buttonStyle(.bordered)
                    .controlSize(.small)
                }
            }

        case .verifying:
            HStack(spacing: 8) {
                ProgressView()
                    .controlSize(.small)
                Text(l10n.localized("browser.settings.status.verifying"))
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.inkSecondary)
            }

        case .failed(let message):
            VStack(alignment: .leading, spacing: 6) {
                HStack(alignment: .top, spacing: 6) {
                    Image(systemName: "exclamationmark.triangle.fill")
                        .font(.system(size: 11, weight: .semibold))
                        .foregroundStyle(FairyTheme.semanticWarning)
                        .padding(.top, 1)
                    Text(localizedRuntimeError(message))
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkPrimary)
                        .fixedSize(horizontal: false, vertical: true)
                }
                Button {
                    browserRuntimeManager.startManagedInstall()
                } label: {
                    Text(l10n.localized("browser.settings.retry_download"))
                        .fairyProminentButtonLabel(isDestructive: false)
                }
                .buttonStyle(.borderedProminent)
                .controlSize(.small)
                .tint(FairyTheme.accentPrimary)
            }
        }
    }

    private func localizedRuntimeError(_ message: String) -> String {
        if message.isEmpty {
            return l10n.localized("browser.settings.status.failed")
        }
        if FairyL10nCatalog.lookup(message, bundleCode: l10n.resolvedBundleCode) != nil {
            return l10n.localized(message)
        }
        return message
    }

    private var browserRuntimeStatusPill: some View {
        let fg: Color
        let bg: Color
        let key: String
        if store.config.browserControlMode == .dailyBrowserExtension {
            if mv3RelayController.isConnected {
                fg = FairyTheme.semanticSuccess
                bg = FairyTheme.semanticSuccessSoft
                key = "browser.settings.pill.connected"
            } else {
                fg = FairyTheme.inkSecondary
                bg = FairyTheme.inkFillHover
                key = "browser.settings.pill.waiting"
            }
        } else {
            let isReady = browserRuntimeManager.installState.isReady
            let isBusy = browserRuntimeManager.installState.isBusy
            fg = isReady ? FairyTheme.semanticSuccess : FairyTheme.semanticWarning
            bg = isReady ? FairyTheme.semanticSuccessSoft : FairyTheme.semanticWarningSoft
            if isReady {
                key = "browser.settings.pill.ready"
            } else if isBusy {
                key = "browser.settings.pill.installing"
            } else {
                key = "browser.settings.pill.readonly"
            }
        }
        return HStack(spacing: 5) {
            Circle()
                .fill(fg)
                .frame(width: 6, height: 6)
            Text(l10n.localized(key))
                .font(FairyTheme.Typography.micro11)
                .foregroundStyle(fg)
        }
        .padding(.horizontal, 8)
        .padding(.vertical, 2)
        .background(bg, in: Capsule())
    }

    private func copyPairingCode() {
        let code = mv3RelayController.pairingCode
        guard !code.isEmpty else { return }
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(code, forType: .string)
        copiedPairingCodeNotice = true
        copyNoticeTask?.cancel()
        copyNoticeTask = Task { @MainActor in
            try? await Task.sleep(nanoseconds: 2_000_000_000)
            guard !Task.isCancelled else { return }
            copiedPairingCodeNotice = false
            copyNoticeTask = nil
        }
    }

    private func triggerExportExtension() {
        browserActionError = nil
        if let customExport = onExportExtension {
            customExport()
            return
        }
        let panel = NSOpenPanel()
        panel.canChooseFiles = false
        panel.canChooseDirectories = true
        panel.allowsMultipleSelection = false
        panel.canCreateDirectories = true

        let handleSelection: @MainActor (NSApplication.ModalResponse) -> Void = { response in
            guard response == .OK, let url = panel.url else { return }
            exportNoticeTask?.cancel()
            exportNoticeTask = Task { @MainActor in
                do {
                    let exportedURL = try await mv3RelayController.exportExtensionBundleAsync(to: url)
                    guard !Task.isCancelled else { return }
                    NSWorkspace.shared.activateFileViewerSelecting([exportedURL])
                    exportedExtensionNotice = true
                    try? await Task.sleep(nanoseconds: 2_500_000_000)
                    guard !Task.isCancelled else { return }
                    exportedExtensionNotice = false
                    exportNoticeTask = nil
                } catch {
                    guard !Task.isCancelled else { return }
                    let nsError = error as NSError
                    if let key = nsError.userInfo["l10nKey"] as? String {
                        browserActionError = localizedRuntimeError(key)
                    } else {
                        browserActionError = error.localizedDescription
                    }
                    exportNoticeTask = nil
                }
            }
        }

        if let hostWindow = hostWindowProvider() {
            guard hostWindow.attachedSheet == nil else { return }
            panel.beginSheetModal(for: hostWindow) { response in
                Task { @MainActor in
                    handleSelection(response)
                }
            }
        } else {
            panel.begin { response in
                Task { @MainActor in
                    handleSelection(response)
                }
            }
        }
    }

    private func formatDownloadProgress(progress: Double, downloaded: Int64, total: Int64) -> String {
        let pct = Int((max(0, min(1, progress)) * 100).rounded())
        if total > 0 {
            let downMB = Double(downloaded) / (1024.0 * 1024.0)
            let totalMB = Double(total) / (1024.0 * 1024.0)
            return String(format: "%.1f / %.1f MB (%d%%)", downMB, totalMB, pct)
        }
        return "\(pct)%"
    }

    private func formatDiskUsage(_ bytes: Int64) -> String {
        if bytes <= 0 {
            return "< 1 MB"
        }
        let mb = Double(bytes) / (1024.0 * 1024.0)
        if mb < 1.0 {
            return "< 1 MB"
        }
        if mb >= 100.0 {
            return String(format: "%.0f MB", mb)
        }
        return String(format: "%.1f MB", mb)
    }

    private func clearBrowserSiteData() {
        browserActionError = nil
        clearDataNoticeTask?.cancel()
        clearDataNoticeTask = Task { @MainActor in
            do {
                try await browserRuntimeManager.stopBrowserAndClearSiteData()
                guard !Task.isCancelled else { return }
                browserDataClearedNotice = true
                try? await Task.sleep(nanoseconds: 2_500_000_000)
                guard !Task.isCancelled else { return }
                browserDataClearedNotice = false
                clearDataNoticeTask = nil
            } catch {
                guard !Task.isCancelled else { return }
                browserActionError = error.localizedDescription
                clearDataNoticeTask = nil
            }
        }
    }

    private func removeManagedBrowserComponent() {
        browserActionError = nil
        Task { @MainActor in
            do {
                try await browserRuntimeManager.stopBrowserAndRemoveManagedRuntime()
            } catch {
                browserActionError = error.localizedDescription
            }
        }
    }
}

/// Focused Section 5 wrapper for deterministic visual verification.
internal struct PermissionsBrowserSectionPreviewView: View {
    let session: AppSessionController
    let store: LocalPermissionsStore
    let browserRuntimeManager: BrowserRuntimeManager
    let mv3RelayController: MV3ExtensionRelayController
    let onExportExtension: (() -> Void)?

    init(
        session: AppSessionController,
        store: LocalPermissionsStore,
        browserRuntimeManager: BrowserRuntimeManager,
        mv3RelayController: MV3ExtensionRelayController = MV3ExtensionRelayController(),
        onExportExtension: (() -> Void)? = nil
    ) {
        self.session = session
        self.store = store
        self.browserRuntimeManager = browserRuntimeManager
        self.mv3RelayController = mv3RelayController
        self.onExportExtension = onExportExtension
    }

    var body: some View {
        Form {
            BrowserPermissionsSectionView(
                l10n: session.languageCoordinator,
                store: store,
                browserRuntimeManager: browserRuntimeManager,
                mv3RelayController: mv3RelayController,
                onExportExtension: onExportExtension
            )
        }
        .formStyle(.grouped)
        .fairySettingsGroupedSurface()
        .fairyNativeAccentGuard()
    }
}
