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
    public let hostWindowProvider: () -> NSWindow?
    public let onRequestUnifiedActionsWarning: (@escaping @MainActor (Bool) -> Void) -> Void

    public init(
        session: AppSessionController,
        store: LocalPermissionsStore,
        hostWindowProvider: @escaping () -> NSWindow? = { NSApp.keyWindow },
        onRequestUnifiedActionsWarning: @escaping (@escaping @MainActor (Bool) -> Void) -> Void
    ) {
        self.session = session
        self.store = store
        self.hostWindowProvider = hostWindowProvider
        self.onRequestUnifiedActionsWarning = onRequestUnifiedActionsWarning
    }

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    public var body: some View {
        Form {
            // Section 1: Authorization Mode
            Section(l10n.localized("settings.permissions.mode_section_title")) {
                Picker(
                    l10n.localized("settings.permissions.mode_label"),
                    selection: Binding(
                        get: { store.config.permissionMode },
                        set: { store.setPermissionMode($0) }
                    )
                ) {
                    Text(l10n.localized("settings.permissions.mode.tiered")).tag(ClientPermissionMode.tiered)
                    Text(l10n.localized("settings.permissions.mode.allow_all")).tag(ClientPermissionMode.allowAll)
                }
                .pickerStyle(.segmented)

                Toggle(
                    l10n.localized("settings.permissions.confirm_high_risk_title"),
                    isOn: Binding(
                        get: { store.config.confirmHighRiskShell },
                        set: { store.setConfirmHighRiskShell($0) }
                    )
                )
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
                            Spacer(minLength: 0)
                            Button {
                                store.removeAuthorizedDirectory(dir)
                            } label: {
                                Image(systemName: "xmark")
                                    .font(.system(size: 10.5, weight: .semibold))
                                    .foregroundStyle(FairyTheme.inkMuted)
                            }
                            .buttonStyle(.borderless)
                            .accessibilityLabel(l10n.localized("common.delete"))
                        }
                    }
                }
            }

            // Section 3: QuickChat Context Awareness (Accessibility zero-prompt probe)
            Section {
                Toggle(
                    l10n.localized("settings.permissions.quickchat_context_title"),
                    isOn: Binding(
                        get: { store.config.quickChatAutoContext },
                        set: { store.setQuickChatAutoContext($0) }
                    )
                )
                .toggleStyle(.switch)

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
            } header: {
                HStack {
                    Text(l10n.localized("settings.permissions.quickchat_section_title"))
                    Spacer(minLength: 0)
                    permissionStatusPill(granted: store.isAccessibilityTrusted)
                }
            }

            // Section 4: Screen & Clipboard (Screen Recording zero-prompt preflight)
            Section {
                Toggle(
                    l10n.localized("settings.permissions.screen_capture_title"),
                    isOn: Binding(
                        get: { store.config.allowScreenCapture },
                        set: { store.setAllowScreenCapture($0) }
                    )
                )
                .toggleStyle(.switch)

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
            } header: {
                HStack {
                    Text(l10n.localized("settings.permissions.screen_clipboard_section_title"))
                    Spacer(minLength: 0)
                    permissionStatusPill(granted: store.isScreenRecordingGranted)
                }
            }
        }
        .formStyle(.grouped)
        .fairySettingsGroupedSurface()
        .fairyNativeAccentGuard()
        .onAppear {
            store.refreshSystemPermissionStatus()
        }
        .onReceive(NotificationCenter.default.publisher(for: NSApplication.didBecomeActiveNotification)) { _ in
            store.refreshSystemPermissionStatus()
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
