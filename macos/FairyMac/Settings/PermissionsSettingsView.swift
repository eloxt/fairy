import AppKit
import FairyCore
import SwiftUI

/// Tab 5 of Settings: Minimalist 3-section, zero-Badge Local Permissions panel using native `Form(.grouped)`:
/// 1. Permission Mode (`tiered` vs `allow_all` via unified card-surface glass segmented control + confirm high-risk commands)
/// 2. Local Actions (single unified toggle for full-directory local files, shell commands, and isolated browser + OFF->ON `NSAlert` + conditional inline browser runtime/maintenance controls when ON)
/// 3. Screen & Clipboard (zero-prompt `CGPreflightScreenCaptureAccess()` conditional hint + System Settings button, plus Clipboard Access).
public struct PermissionsSettingsView: View {
    public let session: AppSessionController
    public let store: LocalPermissionsStore
    public let browserRuntimeManager: BrowserRuntimeManager
    public let hostWindowProvider: () -> NSWindow?
    public let onContentLayoutChanged: (() -> Void)?
    public let onRequestUnifiedActionsWarning: (@escaping @MainActor (Bool) -> Void) -> Void

    public init(
        session: AppSessionController,
        store: LocalPermissionsStore,
        browserRuntimeManager: BrowserRuntimeManager? = nil,
        hostWindowProvider: @escaping () -> NSWindow? = { NSApp.keyWindow },
        onContentLayoutChanged: (() -> Void)? = nil,
        onRequestUnifiedActionsWarning: @escaping (@escaping @MainActor (Bool) -> Void) -> Void
    ) {
        self.session = session
        self.store = store
        self.browserRuntimeManager = browserRuntimeManager ?? BrowserRuntimeManager()
        self.hostWindowProvider = hostWindowProvider
        self.onContentLayoutChanged = onContentLayoutChanged
        self.onRequestUnifiedActionsWarning = onRequestUnifiedActionsWarning
    }

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    public var body: some View {
        Form {
            // Section 1: Permission Mode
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

            // Section 2: Local Actions (Files, Shell & Isolated Browser)
            LocalActionsPermissionsSectionView(
                l10n: l10n,
                store: store,
                browserRuntimeManager: browserRuntimeManager,
                hostWindowProvider: hostWindowProvider,
                onContentLayoutChanged: onContentLayoutChanged,
                onRequestUnifiedActionsWarning: onRequestUnifiedActionsWarning
            )

            // Section 3: Screen & Clipboard (zero status pills; conditional System Settings hint when ungranted)
            Section(l10n.localized("settings.permissions.screen_clipboard_section_title")) {
                Toggle(
                    l10n.localized("settings.permissions.screen_capture_title"),
                    isOn: Binding(
                        get: { store.config.allowScreenCapture },
                        set: { store.setAllowScreenCapture($0) }
                    )
                )
                .toggleStyle(.switch)

                if !store.isScreenRecordingGranted {
                    HStack(spacing: 8) {
                        Text(l10n.localized("settings.permissions.screen_recording_hint"))
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.inkMuted)
                            .fixedSize(horizontal: false, vertical: true)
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
        }
        .formStyle(.grouped)
        .fairySettingsGroupedSurface()
        .fairyNativeAccentGuard()
        .onChange(of: store.config.actionsUnifiedEnabled) { _, _ in
            onContentLayoutChanged?()
        }
        .onChange(of: store.isScreenRecordingGranted) { _, _ in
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
}

/// Dedicated Section 2 ("Local Actions") view owning browser maintenance alert state cleanly
/// for both `PermissionsSettingsView` and isolated visual verification renders.
internal struct LocalActionsPermissionsSectionView: View {
    let l10n: LanguageCoordinator
    let store: LocalPermissionsStore
    let browserRuntimeManager: BrowserRuntimeManager
    let hostWindowProvider: () -> NSWindow?
    let onContentLayoutChanged: (() -> Void)?
    let onRequestUnifiedActionsWarning: (@escaping @MainActor (Bool) -> Void) -> Void

    @State private var browserDataClearedNotice: Bool = false
    @State private var browserActionError: String?
    @State private var managedDiskUsageBytes: Int64?
    @State private var isBrowserMaintenanceBusy: Bool = false
    @State private var clearDataNoticeTask: Task<Void, Never>?

    init(
        l10n: LanguageCoordinator,
        store: LocalPermissionsStore,
        browserRuntimeManager: BrowserRuntimeManager,
        hostWindowProvider: @escaping () -> NSWindow? = { NSApp.keyWindow },
        onContentLayoutChanged: (() -> Void)? = nil,
        onRequestUnifiedActionsWarning: @escaping (@escaping @MainActor (Bool) -> Void) -> Void = { confirm in confirm(true) }
    ) {
        self.l10n = l10n
        self.store = store
        self.browserRuntimeManager = browserRuntimeManager
        self.hostWindowProvider = hostWindowProvider
        self.onContentLayoutChanged = onContentLayoutChanged
        self.onRequestUnifiedActionsWarning = onRequestUnifiedActionsWarning
    }

    var body: some View {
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

            if !store.config.actionsUnifiedEnabled {
                if store.config.hasLegacyPartialActions {
                    Text(l10n.localized("settings.permissions.legacy_partial_notice"))
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkMuted)
                        .fixedSize(horizontal: false, vertical: true)
                }
            } else {
                conditionalBrowserRuntimeRow

                compactBrowserMaintenanceRow

                if let browserActionError, !browserActionError.isEmpty {
                    Text(browserActionError)
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.semanticDanger)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
        }
        .task(id: browserRuntimeManager.installState) {
            await refreshManagedDiskUsage()
        }
        .onChange(of: browserRuntimeManager.installState) { _, _ in
            onContentLayoutChanged?()
        }
        .onChange(of: browserActionError) { _, _ in
            onContentLayoutChanged?()
        }
        .onChange(of: browserDataClearedNotice) { _, _ in
            onContentLayoutChanged?()
        }
        .onChange(of: managedDiskUsageBytes) { _, _ in
            onContentLayoutChanged?()
        }
        .onDisappear {
            clearDataNoticeTask?.cancel()
            clearDataNoticeTask = nil
        }
    }

    /// Shown ONLY when the browser engine requires user action or is mid-setup
    /// (`.notInstalled` / `.downloading` / `.verifying` / `.failed`). Zero noisy ready pills.
    @ViewBuilder
    private var conditionalBrowserRuntimeRow: some View {
        switch browserRuntimeManager.installState {
        case .systemReady, .managedReady:
            EmptyView()

        case .notInstalled:
            HStack(alignment: .center, spacing: 10) {
                Text(l10n.localized("browser.settings.guide.not_installed_hint"))
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.inkMuted)
                    .fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: 8)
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
                HStack(spacing: 8) {
                    Text(l10n.localized("browser.settings.status.downloading"))
                        .font(FairyTheme.Typography.caption12Medium)
                        .foregroundStyle(FairyTheme.inkPrimary)
                    Spacer(minLength: 8)
                    Text(formatDownloadProgress(progress: progress, downloaded: downloadedBytes, total: totalBytes))
                        .font(FairyTheme.Typography.micro11)
                        .foregroundStyle(FairyTheme.inkMuted)
                        .fairyMonospacedDigits()
                    Button(l10n.localized("browser.settings.cancel_download")) {
                        browserRuntimeManager.cancelManagedInstall()
                    }
                    .buttonStyle(.bordered)
                    .controlSize(.small)
                }
                ProgressView(value: max(0.0, min(1.0, progress)))
                    .progressViewStyle(.linear)
                    .tint(FairyTheme.accentPrimary)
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
            HStack(alignment: .center, spacing: 10) {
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
                Spacer(minLength: 8)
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

    private var compactBrowserMaintenanceRow: some View {
        HStack(alignment: .center, spacing: 8) {
            VStack(alignment: .leading, spacing: 2) {
                Text(l10n.localized("browser.settings.data_label"))
                    .font(FairyTheme.Typography.body13)
                    .foregroundStyle(FairyTheme.inkPrimary)

                if browserDataClearedNotice {
                    Text(l10n.localized("browser.settings.clear_data.done"))
                        .font(FairyTheme.Typography.micro11)
                        .foregroundStyle(FairyTheme.semanticSuccess)
                } else if case .managedReady = browserRuntimeManager.installState,
                          let bytes = managedDiskUsageBytes
                {
                    let diskSizeText = formatDiskUsage(bytes)
                    Text(l10n.localized("browser.settings.disk_usage", args: ["size": diskSizeText]))
                        .font(FairyTheme.Typography.micro11)
                        .foregroundStyle(FairyTheme.inkMuted)
                        .fairyMonospacedDigits()
                }
            }

            Spacer(minLength: 8)

            Button(l10n.localized("browser.settings.clear_data")) {
                presentClearDataConfirmAlert()
            }
            .buttonStyle(.bordered)
            .controlSize(.small)
            .disabled(isBrowserMaintenanceBusy)

            if case .managedReady = browserRuntimeManager.installState {
                Button(role: .destructive) {
                    presentRemoveEngineConfirmAlert()
                } label: {
                    Text(l10n.localized("browser.settings.remove_engine"))
                }
                .buttonStyle(.bordered)
                .controlSize(.small)
                .disabled(isBrowserMaintenanceBusy)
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

    private func refreshManagedDiskUsage() async {
        guard case .managedReady = browserRuntimeManager.installState else {
            managedDiskUsageBytes = nil
            return
        }
        let root = browserRuntimeManager.appSupportRoot
        let bytes = await Task.detached(priority: .utility) {
            BrowserRuntimeManager.computeManagedRuntimeDiskUsageBytes(under: root)
        }.value
        guard !Task.isCancelled else { return }
        managedDiskUsageBytes = bytes
    }

    private func presentClearDataConfirmAlert() {
        guard !isBrowserMaintenanceBusy else { return }
        let alert = NSAlert()
        alert.alertStyle = .warning
        alert.messageText = l10n.localized("browser.settings.clear_data.title")
        alert.informativeText = l10n.localized("browser.settings.clear_data.message")
        let cancelBtn = alert.addButton(withTitle: l10n.localized("common.cancel"))
        cancelBtn.keyEquivalent = "\r"
        let confirmBtn = alert.addButton(withTitle: l10n.localized("browser.settings.clear_data"))
        confirmBtn.keyEquivalent = ""
        confirmBtn.hasDestructiveAction = true
        presentConfirmationAlert(alert) { confirmed in
            if confirmed {
                clearBrowserSiteData()
            }
        }
    }

    private func presentRemoveEngineConfirmAlert() {
        guard !isBrowserMaintenanceBusy else { return }
        let alert = NSAlert()
        alert.alertStyle = .warning
        alert.messageText = l10n.localized("browser.settings.remove_engine.title")
        alert.informativeText = l10n.localized("browser.settings.remove_engine.message")
        let cancelBtn = alert.addButton(withTitle: l10n.localized("common.cancel"))
        cancelBtn.keyEquivalent = "\r"
        let confirmBtn = alert.addButton(withTitle: l10n.localized("browser.settings.remove_engine"))
        confirmBtn.keyEquivalent = ""
        confirmBtn.hasDestructiveAction = true
        presentConfirmationAlert(alert) { confirmed in
            if confirmed {
                removeManagedBrowserComponent()
            }
        }
    }

    private func presentConfirmationAlert(_ alert: NSAlert, onResult: @escaping @MainActor (Bool) -> Void) {
        guard let hostWindow = hostWindowProvider() ?? NSApp.keyWindow ?? NSApp.mainWindow else {
            return
        }
        alert.beginSheetModal(for: hostWindow) { response in
            Task { @MainActor in
                onResult(response == .alertSecondButtonReturn)
            }
        }
    }

    private func clearBrowserSiteData() {
        guard !isBrowserMaintenanceBusy else { return }
        isBrowserMaintenanceBusy = true
        browserActionError = nil
        clearDataNoticeTask?.cancel()
        clearDataNoticeTask = Task { @MainActor in
            do {
                try await browserRuntimeManager.stopBrowserAndClearSiteData()
                isBrowserMaintenanceBusy = false
                guard !Task.isCancelled else { return }
                await refreshManagedDiskUsage()
                browserDataClearedNotice = true
                try? await Task.sleep(nanoseconds: 2_500_000_000)
                guard !Task.isCancelled else { return }
                browserDataClearedNotice = false
                clearDataNoticeTask = nil
            } catch {
                isBrowserMaintenanceBusy = false
                guard !Task.isCancelled else { return }
                browserActionError = error.localizedDescription
                clearDataNoticeTask = nil
            }
        }
    }

    private func removeManagedBrowserComponent() {
        guard !isBrowserMaintenanceBusy else { return }
        isBrowserMaintenanceBusy = true
        browserActionError = nil
        Task { @MainActor in
            defer { isBrowserMaintenanceBusy = false }
            do {
                try await browserRuntimeManager.stopBrowserAndRemoveManagedRuntime()
                await refreshManagedDiskUsage()
            } catch {
                browserActionError = error.localizedDescription
            }
        }
    }
}

/// Focused Local Actions section wrapper for deterministic visual verification across all 6 browser runtime states.
internal struct PermissionsBrowserSectionPreviewView: View {
    let session: AppSessionController
    let store: LocalPermissionsStore
    let browserRuntimeManager: BrowserRuntimeManager

    init(
        session: AppSessionController,
        store: LocalPermissionsStore,
        browserRuntimeManager: BrowserRuntimeManager
    ) {
        self.session = session
        self.store = store
        self.browserRuntimeManager = browserRuntimeManager
    }

    var body: some View {
        Form {
            LocalActionsPermissionsSectionView(
                l10n: session.languageCoordinator,
                store: store,
                browserRuntimeManager: browserRuntimeManager
            )
        }
        .formStyle(.grouped)
        .fairySettingsGroupedSurface()
        .fairyNativeAccentGuard()
    }
}
