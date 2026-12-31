import FairyCore
import ServiceManagement
import SwiftUI

/// Tab 1 of Settings: General (Appearance, Endonym Language dropdown directly beneath 0.5pt divider,
/// Global Shortcuts with mutual-exclusion recorder, Launch at Login via `SMAppService.mainApp`,
/// Check for Updates & About).
public struct GeneralSettingsView: View {
    public let session: AppSessionController
    public let shortcutCoordinator: ShortcutCoordinator
    public let updateCoordinator: UpdateCoordinator?
    public let onCheckForUpdates: () -> Void

    @State private var launchAtLogin: Bool = false
    @State private var launchAtLoginError: String?

    public init(
        session: AppSessionController,
        shortcutCoordinator: ShortcutCoordinator,
        updateCoordinator: UpdateCoordinator? = nil,
        onCheckForUpdates: @escaping () -> Void
    ) {
        self.session = session
        self.shortcutCoordinator = shortcutCoordinator
        self.updateCoordinator = updateCoordinator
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

                    if let quickChatErrorKey = shortcutCoordinator.slotErrorKeys[.quickChat] {
                        Text(l10n.localized(quickChatErrorKey))
                            .font(FairyTheme.Typography.micro11)
                            .foregroundStyle(FairyTheme.semanticDanger)
                            .fixedSize(horizontal: false, vertical: true)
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

                    if let toggleMainErrorKey = shortcutCoordinator.slotErrorKeys[.toggleMainWindow] {
                        Text(l10n.localized(toggleMainErrorKey))
                            .font(FairyTheme.Typography.micro11)
                            .foregroundStyle(FairyTheme.semanticDanger)
                            .fixedSize(horizontal: false, vertical: true)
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
                            l10n.localized("settings.general.launch_at_login_title"),
                            isOn: Binding(
                                get: { launchAtLogin },
                                set: { setLaunchAtLogin($0) }
                            )
                        )
                        .labelsHidden()
                        .toggleStyle(FairySwitchToggleStyle())
                        .accessibilityLabel(l10n.localized("settings.general.launch_at_login_title"))
                    }

                    if let launchAtLoginError {
                        Text(launchAtLoginError)
                            .font(FairyTheme.Typography.micro11)
                            .foregroundStyle(FairyTheme.semanticWarning)
                    }

                    Rectangle()
                        .fill(FairyTheme.hairlineSubtle)
                        .frame(height: FairyTheme.hairlineWidth)

                    HStack(spacing: 12) {
                        FairyBrandMarkView(size: 36, cornerRadius: 9)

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
                        Button {
                            if let coordinator = updateCoordinator {
                                Task { await coordinator.checkForUpdates() }
                            } else {
                                onCheckForUpdates()
                            }
                        } label: {
                            HStack(spacing: 6) {
                                if updateCoordinator?.state == .checking {
                                    ProgressView()
                                        .controlSize(.mini)
                                        .frame(width: 12, height: 12)
                                }
                                Text(l10n.localized("statusbar.check_updates"))
                                    .font(FairyTheme.Typography.caption12Medium)
                                    .foregroundStyle(FairyTheme.inkPrimary)
                            }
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
                        .disabled(updateCoordinator?.isBusy == true)
                    }

                    if let coordinator = updateCoordinator {
                        updaterStatusSection(coordinator)
                    }
                }
            }
        }
        .onAppear {
            launchAtLogin = (SMAppService.mainApp.status == .enabled)
            updateCoordinator?.refreshEnvironmentStatus()
        }
    }

    @ViewBuilder
    private func updaterStatusSection(_ coordinator: UpdateCoordinator) -> some View {
        switch coordinator.state {
        case .idle:
            EmptyView()

        case .checking:
            HStack(spacing: 8) {
                ProgressView()
                    .controlSize(.small)
                Text(l10n.localized("updates.status.checking"))
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.inkMuted)
            }

        case .upToDate(let current):
            HStack(spacing: 6) {
                Image(systemName: "checkmark.circle.fill")
                    .font(.system(size: 12))
                    .foregroundStyle(FairyTheme.semanticSuccess)
                Text(l10n.localized("updates.check.up_to_date", args: ["version": current]))
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.inkSecondary)
            }

        case .available(let release):
            VStack(alignment: .leading, spacing: 8) {
                HStack(spacing: 6) {
                    Circle()
                        .fill(FairyTheme.semanticDanger)
                        .frame(width: 6, height: 6)
                    Text(l10n.localized("updates.available.title", args: ["version": release.version]))
                        .font(FairyTheme.Typography.body13Medium)
                        .foregroundStyle(FairyTheme.inkPrimary)
                    Spacer(minLength: 0)
                }

                if !release.releaseNotes.isEmpty {
                    VStack(alignment: .leading, spacing: 4) {
                        ForEach(Array(release.releaseNotes.prefix(6).enumerated()), id: \.offset) { _, note in
                            HStack(alignment: .top, spacing: 6) {
                                Text("•")
                                    .font(FairyTheme.Typography.caption12)
                                    .foregroundStyle(FairyTheme.inkMuted)
                                Text(note)
                                    .font(FairyTheme.Typography.caption12)
                                    .foregroundStyle(FairyTheme.inkSecondary)
                                    .fixedSize(horizontal: false, vertical: true)
                            }
                        }
                    }
                }

                if let reason = coordinator.readOnlyReason {
                    Text(coordinator.localizedReadOnlyMessage(for: reason, l10n: l10n))
                        .font(FairyTheme.Typography.micro11)
                        .foregroundStyle(FairyTheme.semanticWarning)
                        .fixedSize(horizontal: false, vertical: true)
                }

                HStack(spacing: 8) {
                    Button {
                        Task { await coordinator.downloadAvailableUpdate() }
                    } label: {
                        Text(
                            l10n.localized(
                                coordinator.isReadOnlyEnvironment
                                    ? "updates.action.download_dmg"
                                    : "updates.action.download_and_install"
                            )
                        )
                        .font(FairyTheme.Typography.caption12Medium)
                        .foregroundStyle(FairyTheme.accentText)
                        .padding(.horizontal, 12)
                        .frame(height: 28)
                        .background(
                            FairyTheme.accentPrimary,
                            in: RoundedRectangle(cornerRadius: 7, style: .continuous)
                        )
                    }
                    .buttonStyle(.plain)
                }
            }
            .padding(10)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(FairyTheme.modalWell, in: RoundedRectangle(cornerRadius: 8, style: .continuous))

        case .downloading(let progress):
            VStack(alignment: .leading, spacing: 6) {
                HStack {
                    Text(l10n.localized("updates.status.downloading"))
                        .font(FairyTheme.Typography.caption12Medium)
                        .foregroundStyle(FairyTheme.inkPrimary)
                    Spacer(minLength: 8)
                    Text("\(Int((min(max(progress, 0), 1) * 100).rounded()))%")
                        .font(FairyTheme.Typography.micro11)
                        .foregroundStyle(FairyTheme.inkMuted)
                        .fairyMonospacedDigits()
                    Button(l10n.localized("common.cancel")) {
                        coordinator.cancelCurrentOperation()
                    }
                    .buttonStyle(.bordered)
                    .controlSize(.mini)
                }
                ProgressView(value: min(max(progress, 0), 1))
                    .progressViewStyle(.linear)
            }
            .padding(10)
            .background(FairyTheme.modalWell, in: RoundedRectangle(cornerRadius: 8, style: .continuous))

        case .verifying:
            HStack(spacing: 8) {
                ProgressView()
                    .controlSize(.small)
                Text(l10n.localized("updates.status.verifying"))
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.inkSecondary)
            }

        case .readyToInstall(let prepared):
            VStack(alignment: .leading, spacing: 8) {
                Text(l10n.localized("updates.status.ready_to_install", args: ["version": prepared.version]))
                    .font(FairyTheme.Typography.caption12Medium)
                    .foregroundStyle(FairyTheme.inkPrimary)
                Button {
                    _ = coordinator.installPreparedUpdateAndRestart()
                } label: {
                    Text(l10n.localized("updates.action.restart_to_install"))
                        .font(FairyTheme.Typography.caption12Medium)
                        .foregroundStyle(FairyTheme.accentText)
                        .padding(.horizontal, 12)
                        .frame(height: 28)
                        .background(
                            FairyTheme.accentPrimary,
                            in: RoundedRectangle(cornerRadius: 7, style: .continuous)
                        )
                }
                .buttonStyle(.plain)
            }
            .padding(10)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(FairyTheme.semanticSuccessSoft, in: RoundedRectangle(cornerRadius: 8, style: .continuous))

        case .requiresManualInstaller(let dmgInfo):
            VStack(alignment: .leading, spacing: 8) {
                Text(coordinator.localizedReadOnlyMessage(for: dmgInfo.reason, l10n: l10n))
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.semanticWarning)
                    .fixedSize(horizontal: false, vertical: true)
                Button {
                    _ = coordinator.openManualDMG(dmgInfo)
                } label: {
                    Text(l10n.localized("updates.action.open_dmg"))
                        .font(FairyTheme.Typography.caption12Medium)
                        .foregroundStyle(FairyTheme.accentText)
                        .padding(.horizontal, 12)
                        .frame(height: 28)
                        .background(
                            FairyTheme.accentPrimary,
                            in: RoundedRectangle(cornerRadius: 7, style: .continuous)
                        )
                }
                .buttonStyle(.plain)
            }
            .padding(10)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(FairyTheme.semanticWarningSoft, in: RoundedRectangle(cornerRadius: 8, style: .continuous))

        case .installing:
            HStack(spacing: 8) {
                ProgressView()
                    .controlSize(.small)
                Text(l10n.localized("updates.status.installing"))
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.inkSecondary)
            }

        case .failed(let error):
            HStack(alignment: .top, spacing: 8) {
                Image(systemName: "exclamationmark.triangle.fill")
                    .font(.system(size: 12))
                    .foregroundStyle(FairyTheme.semanticDanger)
                Text(coordinator.localizedErrorMessage(for: error, l10n: l10n))
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.semanticDanger)
                    .fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: 0)
            }
            .padding(10)
            .background(FairyTheme.semanticDangerSoft, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
        }
    }

    private var appVersionDescription: String {
        let short = updateCoordinator?.currentVersion
            ?? (Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String)
            ?? "4.0.0"
        let build = updateCoordinator?.currentBuild
            ?? (Bundle.main.object(forInfoDictionaryKey: "CFBundleVersion") as? String)
            ?? "1"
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
