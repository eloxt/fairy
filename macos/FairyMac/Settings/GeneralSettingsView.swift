import FairyCore
import ServiceManagement
import SwiftUI

/// Tab 1 of Settings: General (Appearance, Endonym Language dropdown directly beneath 0.5pt divider,
/// Global Shortcuts with mutual-exclusion recorder, Launch at Login via `SMAppService.mainApp`,
/// Check for Updates & About).
public struct GeneralSettingsView: View {
    public let session: AppSessionController
    public let shortcutCoordinator: ShortcutCoordinator
    public let onCheckForUpdates: () -> Void

    @State private var launchAtLogin: Bool = false
    @State private var launchAtLoginError: String?

    public init(
        session: AppSessionController,
        shortcutCoordinator: ShortcutCoordinator,
        onCheckForUpdates: @escaping () -> Void
    ) {
        self.session = session
        self.shortcutCoordinator = shortcutCoordinator
        self.onCheckForUpdates = onCheckForUpdates
    }

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            // Card 1: Appearance + Endonym Language Dropdown (directly below 0.5pt line).
            settingsCard {
                VStack(alignment: .leading, spacing: 12) {
                    HStack {
                        VStack(alignment: .leading, spacing: 2) {
                            Text(l10n.localized("settings.general.appearance_title"))
                                .font(FairyTheme.Typography.body13Medium)
                                .foregroundStyle(FairyTheme.inkPrimary)
                            Text(l10n.localized("settings.general.appearance_desc"))
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkMuted)
                        }
                        Spacer(minLength: 12)
                        Picker(
                            "",
                            selection: Binding(
                                get: { session.appearancePreference },
                                set: { session.appearancePreference = $0 }
                            )
                        ) {
                            ForEach(FairyAppearancePreference.allCases) { pref in
                                Text(l10n.localized(pref.localizationKey)).tag(pref)
                            }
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
                            Text(l10n.localized("settings.general.language_title"))
                                .font(FairyTheme.Typography.body13Medium)
                                .foregroundStyle(FairyTheme.inkPrimary)
                            Text(l10n.localized("settings.general.language_desc"))
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkMuted)
                        }
                        Spacer(minLength: 12)
                        Picker(
                            "",
                            selection: Binding(
                                get: { l10n.preference },
                                set: { l10n.setPreference($0) }
                            )
                        ) {
                            ForEach(FairyLanguagePreference.allCases, id: \.self) { option in
                                Text(l10n.displayTitle(for: option)).tag(option)
                            }
                        }
                        .labelsHidden()
                        .pickerStyle(.menu)
                        .frame(minWidth: 160)
                    }
                }
            }

            // Card 2: Global Shortcuts
            settingsCard {
                VStack(alignment: .leading, spacing: 12) {
                    Text(l10n.localized("settings.shortcuts.section_title"))
                        .font(FairyTheme.Typography.body14)
                        .foregroundStyle(FairyTheme.inkPrimary)

                    HStack {
                        VStack(alignment: .leading, spacing: 2) {
                            Text(l10n.localized("settings.shortcuts.quick_chat_title"))
                                .font(FairyTheme.Typography.body13Medium)
                                .foregroundStyle(FairyTheme.inkPrimary)
                            Text(l10n.localized("settings.shortcuts.quick_chat_desc"))
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkMuted)
                        }
                        Spacer(minLength: 12)
                        ShortcutRecorderControl(
                            slot: .quickChat,
                            coordinator: shortcutCoordinator,
                            l10n: l10n
                        )
                    }

                    Rectangle()
                        .fill(FairyTheme.hairlineSubtle)
                        .frame(height: FairyTheme.hairlineWidth)

                    HStack {
                        VStack(alignment: .leading, spacing: 2) {
                            Text(l10n.localized("settings.shortcuts.toggle_main_title"))
                                .font(FairyTheme.Typography.body13Medium)
                                .foregroundStyle(FairyTheme.inkPrimary)
                            Text(l10n.localized("settings.shortcuts.toggle_main_desc"))
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkMuted)
                        }
                        Spacer(minLength: 12)
                        ShortcutRecorderControl(
                            slot: .toggleMainWindow,
                            coordinator: shortcutCoordinator,
                            l10n: l10n
                        )
                    }
                }
            }

            // Card 3: Startup, Updates & About
            settingsCard {
                VStack(alignment: .leading, spacing: 12) {
                    HStack {
                        VStack(alignment: .leading, spacing: 2) {
                            Text(l10n.localized("settings.general.launch_at_login_title"))
                                .font(FairyTheme.Typography.body13Medium)
                                .foregroundStyle(FairyTheme.inkPrimary)
                            Text(l10n.localized("settings.general.launch_at_login_desc"))
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkMuted)
                        }
                        Spacer(minLength: 12)
                        Toggle(
                            "",
                            isOn: Binding(
                                get: { launchAtLogin },
                                set: { setLaunchAtLogin($0) }
                            )
                        )
                        .labelsHidden()
                        .toggleStyle(.switch)
                        .controlSize(.small)
                    }

                    if let launchAtLoginError {
                        Text(launchAtLoginError)
                            .font(FairyTheme.Typography.micro11)
                            .foregroundStyle(FairyTheme.semanticWarning)
                    }

                    Rectangle()
                        .fill(FairyTheme.hairlineSubtle)
                        .frame(height: FairyTheme.hairlineWidth)

                    HStack {
                        VStack(alignment: .leading, spacing: 2) {
                            Text(l10n.localized("settings.general.about_title"))
                                .font(FairyTheme.Typography.body13Medium)
                                .foregroundStyle(FairyTheme.inkPrimary)
                            Text(appVersionDescription)
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkMuted)
                                .fairyMonospacedDigits()
                        }
                        Spacer(minLength: 12)
                        Button(action: onCheckForUpdates) {
                            Text(l10n.localized("statusbar.check_updates"))
                                .font(FairyTheme.Typography.caption12Medium)
                                .foregroundStyle(FairyTheme.inkPrimary)
                                .padding(.horizontal, 12)
                                .frame(height: 28)
                                .background(
                                    FairyTheme.surfaceCanvas,
                                    in: RoundedRectangle(cornerRadius: 7, style: .continuous)
                                )
                                .overlay(
                                    RoundedRectangle(cornerRadius: 7, style: .continuous)
                                        .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
                                )
                        }
                        .buttonStyle(.plain)
                    }
                }
            }
        }
        .onAppear {
            launchAtLogin = (SMAppService.mainApp.status == .enabled)
        }
    }

    private var appVersionDescription: String {
        let short = Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String ?? "4.0.0"
        let build = Bundle.main.object(forInfoDictionaryKey: "CFBundleVersion") as? String ?? "1"
        return l10n.localized("settings.general.version_format", args: ["version": short, "build": build])
    }

    private func setLaunchAtLogin(_ enabled: Bool) {
        launchAtLoginError = nil
        do {
            if enabled {
                try SMAppService.mainApp.register()
            } else {
                try SMAppService.mainApp.unregister()
            }
            launchAtLogin = (SMAppService.mainApp.status == .enabled)
        } catch {
            launchAtLogin = (SMAppService.mainApp.status == .enabled)
            launchAtLoginError = error.localizedDescription
        }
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
