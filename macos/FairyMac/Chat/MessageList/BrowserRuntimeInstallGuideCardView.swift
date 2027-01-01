import FairyCore
import SwiftUI

/// Compact inline Monochrome HIG V2.0 card surfaced in chat when a browser task hits
/// `BROWSER_READONLY_FALLBACK`, guiding the user to enable the built-in browser component
/// in one click without exposing internal technical jargon.
public struct BrowserRuntimeInstallGuideCardView: View {
    public let runtimeManager: BrowserRuntimeManager
    public let l10n: LanguageCoordinator
    public let onOpenSettings: (() -> Void)?

    public init(
        runtimeManager: BrowserRuntimeManager,
        l10n: LanguageCoordinator,
        onOpenSettings: (() -> Void)? = nil
    ) {
        self.runtimeManager = runtimeManager
        self.l10n = l10n
        self.onOpenSettings = onOpenSettings
    }

    public static func shouldDisplay(for message: MessageDTO) -> Bool {
        guard let traces = message.toolTraces else {
            return false
        }
        return traces.contains { $0.errorCode == ReadOnlyWebViewFallback.readOnlyErrorCode }
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack(spacing: 8) {
                ZStack {
                    RoundedRectangle(cornerRadius: 8, style: .continuous)
                        .fill(FairyTheme.modalWell)
                        .frame(width: 28, height: 28)
                    Image(systemName: "globe")
                        .font(.system(size: 13, weight: .semibold))
                        .foregroundStyle(FairyTheme.inkPrimary)
                }

                VStack(alignment: .leading, spacing: 2) {
                    Text(l10n.localized("browser.guide.title"))
                        .font(FairyTheme.Typography.body14)
                        .foregroundStyle(FairyTheme.inkPrimary)
                    Text(l10n.localized("browser.settings.section"))
                        .font(FairyTheme.Typography.micro11)
                        .foregroundStyle(FairyTheme.inkMuted)
                }

                Spacer(minLength: 8)
                statusPill
            }

            stateContent
        }
        .padding(12)
        .background(FairyTheme.surfaceElevated, in: RoundedRectangle(cornerRadius: 16, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 16, style: .continuous)
                .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
        )
        .fairyNativeAccentGuard()
    }

    @ViewBuilder
    private var stateContent: some View {
        switch runtimeManager.installState {
        case .notInstalled:
            Text(l10n.localized("browser.settings.guide.not_installed_hint"))
                .font(FairyTheme.Typography.caption12)
                .foregroundStyle(FairyTheme.inkSecondary)
                .fixedSize(horizontal: false, vertical: true)

            HStack(spacing: 8) {
                if let onOpenSettings {
                    Button {
                        onOpenSettings()
                    } label: {
                        Text(l10n.localized("browser.guide.open_settings"))
                            .font(FairyTheme.Typography.caption12Medium)
                            .foregroundStyle(FairyTheme.inkSecondary)
                            .padding(.horizontal, 10)
                            .frame(height: 26)
                            .overlay(
                                RoundedRectangle(cornerRadius: 7, style: .continuous)
                                    .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
                            )
                    }
                    .buttonStyle(.plain)
                }

                Spacer(minLength: 4)

                Button {
                    runtimeManager.startManagedInstall()
                } label: {
                    Text(l10n.localized("browser.settings.enable_managed"))
                        .font(FairyTheme.Typography.caption12Medium)
                        .foregroundStyle(FairyTheme.accentText)
                        .padding(.horizontal, 12)
                        .frame(height: 26)
                        .background(FairyTheme.accentPrimary, in: RoundedRectangle(cornerRadius: 7, style: .continuous))
                }
                .buttonStyle(.plain)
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
                    Button {
                        runtimeManager.cancelManagedInstall()
                    } label: {
                        Text(l10n.localized("browser.settings.cancel_download"))
                            .font(FairyTheme.Typography.caption12Medium)
                            .foregroundStyle(FairyTheme.inkSecondary)
                            .padding(.horizontal, 10)
                            .frame(height: 26)
                            .overlay(
                                RoundedRectangle(cornerRadius: 7, style: .continuous)
                                    .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
                            )
                    }
                    .buttonStyle(.plain)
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
            VStack(alignment: .leading, spacing: 8) {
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
                HStack {
                    Spacer(minLength: 0)
                    Button {
                        runtimeManager.startManagedInstall()
                    } label: {
                        Text(l10n.localized("browser.settings.retry_download"))
                            .font(FairyTheme.Typography.caption12Medium)
                            .foregroundStyle(FairyTheme.accentText)
                            .padding(.horizontal, 12)
                            .frame(height: 26)
                            .background(FairyTheme.accentPrimary, in: RoundedRectangle(cornerRadius: 7, style: .continuous))
                    }
                    .buttonStyle(.plain)
                }
            }

        case .systemReady, .managedReady:
            HStack(spacing: 6) {
                Image(systemName: "checkmark.circle.fill")
                    .font(.system(size: 12, weight: .semibold))
                    .foregroundStyle(FairyTheme.semanticSuccess)
                Text(l10n.localized("browser.guide.ready_hint"))
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.inkSecondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    private var statusPill: some View {
        let isReady = runtimeManager.installState.isReady
        let isBusy = runtimeManager.installState.isBusy
        let fg: Color = isReady ? FairyTheme.semanticSuccess : FairyTheme.semanticWarning
        let bg: Color = isReady ? FairyTheme.semanticSuccessSoft : FairyTheme.semanticWarningSoft
        let key: String
        if isReady {
            key = "browser.settings.pill.ready"
        } else if isBusy {
            key = "browser.settings.pill.installing"
        } else {
            key = "browser.settings.pill.readonly"
        }
        return Text(l10n.localized(key))
            .font(FairyTheme.Typography.micro11)
            .foregroundStyle(fg)
            .padding(.horizontal, 8)
            .padding(.vertical, 2)
            .background(bg, in: Capsule())
    }

    private func localizedRuntimeError(_ message: String) -> String {
        Self.localizedRuntimeError(message, l10n: l10n)
    }

    internal static func localizedRuntimeError(_ message: String, l10n: LanguageCoordinator) -> String {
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
}
