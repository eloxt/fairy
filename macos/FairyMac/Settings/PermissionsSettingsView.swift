import AppKit
import FairyCore
import SwiftUI

/// Tab 5 of Settings: V2.20 4-section Local Permissions panel:
/// 1. Authorization Mode (`tiered` vs `allow_all` + confirm high-risk shell)
/// 2. QuickChat Context Awareness (`AXIsProcessTrusted()` zero-prompt pill + System Settings link)
/// 3. Screen & Clipboard (`CGPreflightScreenCaptureAccess()` pill + System Settings link)
/// 4. Actions unified card ("Open files and run tasks" + first-enable Warning NSAlert with default focus
///    strictly locked to Cancel + `actions_unified_v220` anti-escalation + authorized directories list).
public struct PermissionsSettingsView: View {
    public let session: AppSessionController
    public let store: LocalPermissionsStore
    public let onRequestUnifiedActionsWarning: (@escaping @MainActor (Bool) -> Void) -> Void

    public init(
        session: AppSessionController,
        store: LocalPermissionsStore,
        onRequestUnifiedActionsWarning: @escaping (@escaping @MainActor (Bool) -> Void) -> Void
    ) {
        self.session = session
        self.store = store
        self.onRequestUnifiedActionsWarning = onRequestUnifiedActionsWarning
    }

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            // Section 1: Authorization Mode
            settingsCard {
                VStack(alignment: .leading, spacing: 12) {
                    Text(l10n.localized("settings.permissions.mode_section_title"))
                        .font(FairyTheme.Typography.body14)
                        .foregroundStyle(FairyTheme.inkPrimary)

                    HStack {
                        VStack(alignment: .leading, spacing: 2) {
                            Text(l10n.localized("settings.permissions.mode_label"))
                                .font(FairyTheme.Typography.body13Medium)
                                .foregroundStyle(FairyTheme.inkPrimary)
                            Text(l10n.localized("settings.permissions.mode_desc"))
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkMuted)
                        }

                        Spacer(minLength: 12)

                        Picker(
                            "",
                            selection: Binding(
                                get: { store.config.permissionMode },
                                set: { store.setPermissionMode($0) }
                            )
                        ) {
                            Text(l10n.localized("settings.permissions.mode.tiered")).tag(ClientPermissionMode.tiered)
                            Text(l10n.localized("settings.permissions.mode.allow_all")).tag(ClientPermissionMode.allowAll)
                        }
                        .labelsHidden()
                        .pickerStyle(.segmented)
                        .frame(width: 210)
                    }

                    Rectangle()
                        .fill(FairyTheme.hairlineSubtle)
                        .frame(height: FairyTheme.hairlineWidth)

                    HStack {
                        VStack(alignment: .leading, spacing: 2) {
                            Text(l10n.localized("settings.permissions.confirm_high_risk_title"))
                                .font(FairyTheme.Typography.body13Medium)
                                .foregroundStyle(FairyTheme.inkPrimary)
                            Text(l10n.localized("settings.permissions.confirm_high_risk_desc"))
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkMuted)
                        }
                        Spacer(minLength: 12)
                        Toggle(
                            l10n.localized("settings.permissions.confirm_high_risk_title"),
                            isOn: Binding(
                                get: { store.config.confirmHighRiskShell },
                                set: { store.setConfirmHighRiskShell($0) }
                            )
                        )
                        .labelsHidden()
                        .toggleStyle(FairySwitchToggleStyle())
                        .accessibilityLabel(l10n.localized("settings.permissions.confirm_high_risk_title"))
                    }
                }
            }

            // Section 2: QuickChat Context Awareness (Accessibility zero-prompt probe)
            settingsCard {
                VStack(alignment: .leading, spacing: 12) {
                    HStack {
                        Text(l10n.localized("settings.permissions.quickchat_section_title"))
                            .font(FairyTheme.Typography.body14)
                            .foregroundStyle(FairyTheme.inkPrimary)
                        Spacer(minLength: 0)
                        permissionStatusPill(granted: store.isAccessibilityTrusted)
                    }

                    HStack {
                        VStack(alignment: .leading, spacing: 2) {
                            Text(l10n.localized("settings.permissions.quickchat_context_title"))
                                .font(FairyTheme.Typography.body13Medium)
                                .foregroundStyle(FairyTheme.inkPrimary)
                            Text(l10n.localized("settings.permissions.quickchat_context_desc"))
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkMuted)
                        }
                        Spacer(minLength: 12)
                        Toggle(
                            l10n.localized("settings.permissions.quickchat_context_title"),
                            isOn: Binding(
                                get: { store.config.quickChatAutoContext },
                                set: { store.setQuickChatAutoContext($0) }
                            )
                        )
                        .labelsHidden()
                        .toggleStyle(FairySwitchToggleStyle())
                        .accessibilityLabel(l10n.localized("settings.permissions.quickchat_context_title"))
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
            }

            // Section 3: Screen & Clipboard (Screen Recording zero-prompt preflight)
            settingsCard {
                VStack(alignment: .leading, spacing: 12) {
                    HStack {
                        Text(l10n.localized("settings.permissions.screen_clipboard_section_title"))
                            .font(FairyTheme.Typography.body14)
                            .foregroundStyle(FairyTheme.inkPrimary)
                        Spacer(minLength: 0)
                        permissionStatusPill(granted: store.isScreenRecordingGranted)
                    }

                    HStack {
                        VStack(alignment: .leading, spacing: 2) {
                            Text(l10n.localized("settings.permissions.screen_capture_title"))
                                .font(FairyTheme.Typography.body13Medium)
                                .foregroundStyle(FairyTheme.inkPrimary)
                            Text(l10n.localized("settings.permissions.screen_capture_desc"))
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkMuted)
                        }
                        Spacer(minLength: 12)
                        Toggle(
                            l10n.localized("settings.permissions.screen_capture_title"),
                            isOn: Binding(
                                get: { store.config.allowScreenCapture },
                                set: { store.setAllowScreenCapture($0) }
                            )
                        )
                        .labelsHidden()
                        .toggleStyle(FairySwitchToggleStyle())
                        .accessibilityLabel(l10n.localized("settings.permissions.screen_capture_title"))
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

                    Rectangle()
                        .fill(FairyTheme.hairlineSubtle)
                        .frame(height: FairyTheme.hairlineWidth)

                    HStack {
                        VStack(alignment: .leading, spacing: 2) {
                            Text(l10n.localized("settings.permissions.clipboard_title"))
                                .font(FairyTheme.Typography.body13Medium)
                                .foregroundStyle(FairyTheme.inkPrimary)
                            Text(l10n.localized("settings.permissions.clipboard_desc"))
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkMuted)
                        }
                        Spacer(minLength: 12)
                        Toggle(
                            l10n.localized("settings.permissions.clipboard_title"),
                            isOn: Binding(
                                get: { store.config.allowClipboard },
                                set: { store.setAllowClipboard($0) }
                            )
                        )
                        .labelsHidden()
                        .toggleStyle(FairySwitchToggleStyle())
                        .accessibilityLabel(l10n.localized("settings.permissions.clipboard_title"))
                    }
                }
            }

            // Section 4: Actions Unified Card + Authorized Directories
            settingsCard {
                VStack(alignment: .leading, spacing: 12) {
                    Text(l10n.localized("settings.permissions.actions_section_title"))
                        .font(FairyTheme.Typography.body14)
                        .foregroundStyle(FairyTheme.inkPrimary)

                    HStack {
                        VStack(alignment: .leading, spacing: 2) {
                            Text(l10n.localized("settings.permissions.actions_unified_title"))
                                .font(FairyTheme.Typography.body13Medium)
                                .foregroundStyle(FairyTheme.inkPrimary)
                            Text(l10n.localized("settings.permissions.actions_unified_desc"))
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkMuted)
                        }
                        Spacer(minLength: 12)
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
                        .labelsHidden()
                        .toggleStyle(FairySwitchToggleStyle())
                        .accessibilityLabel(l10n.localized("settings.permissions.actions_unified_title"))
                    }

                    if store.config.hasLegacyPartialActions {
                        Text(l10n.localized("settings.permissions.legacy_partial_notice"))
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.semanticWarning)
                            .padding(8)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .background(FairyTheme.semanticWarningSoft, in: RoundedRectangle(cornerRadius: 7, style: .continuous))
                    }

                    Rectangle()
                        .fill(FairyTheme.hairlineSubtle)
                        .frame(height: FairyTheme.hairlineWidth)

                    HStack {
                        Text(l10n.localized("settings.permissions.authorized_dirs_title"))
                            .font(FairyTheme.Typography.body13Medium)
                            .foregroundStyle(FairyTheme.inkPrimary)
                        Spacer(minLength: 0)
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
                        VStack(spacing: 6) {
                            ForEach(store.config.authorizedDirs, id: \.self) { dir in
                                HStack {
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
                                    .buttonStyle(.plain)
                                }
                                .padding(.horizontal, 10)
                                .padding(.vertical, 6)
                                .background(FairyTheme.modalWell, in: RoundedRectangle(cornerRadius: 7, style: .continuous))
                            }
                        }
                    }
                }
            }
        }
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
        .padding(.vertical, 3)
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
        guard panel.runModal() == .OK, let url = panel.url else { return }
        store.addAuthorizedDirectory(url.path)
    }

    private func settingsCard<Content: View>(@ViewBuilder content: () -> Content) -> some View {
        content()
            .padding(16)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(FairyTheme.surfaceElevated, in: RoundedRectangle(cornerRadius: 12, style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: 12, style: .continuous)
                    .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
            )
    }
}
