import AppKit
import FairyCore
import SwiftUI

/// Monochrome HIG V2.0 inline chat card for `browser_request_human` handoff events.
/// Renders active takeover actions when `waiting_human` and collapses to a compact frameless
/// receipt row once terminal (`resumed`, `cancelled`, `expired`).
public struct BrowserHandoffCardView: View {
    public let handoff: BrowserHandoffDTO
    public let l10n: LanguageCoordinator
    public let isSubmitting: Bool
    public let inlineError: String?
    public let onOpenBrowserWindow: (() -> Void)?
    public let onResume: () -> Void
    public let onCancel: () -> Void

    public init(
        handoff: BrowserHandoffDTO,
        l10n: LanguageCoordinator,
        isSubmitting: Bool = false,
        inlineError: String? = nil,
        onOpenBrowserWindow: (() -> Void)? = nil,
        onResume: @escaping () -> Void = {},
        onCancel: @escaping () -> Void = {}
    ) {
        self.handoff = handoff
        self.l10n = l10n
        self.isSubmitting = isSubmitting
        self.inlineError = inlineError
        self.onOpenBrowserWindow = onOpenBrowserWindow
        self.onResume = onResume
        self.onCancel = onCancel
    }

    private var localeCode: String {
        l10n.resolvedBundleCode
    }

    public var body: some View {
        Group {
            if handoff.status.isTerminal {
                terminalReceiptRow
            } else {
                activeHandoffCard
            }
        }
        .fairyNativeAccentGuard()
    }

    // MARK: - Active Waiting-Human Card

    private var activeHandoffCard: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack(alignment: .center, spacing: 8) {
                ZStack {
                    RoundedRectangle(cornerRadius: 8, style: .continuous)
                        .fill(FairyTheme.modalWell)
                        .frame(width: 28, height: 28)
                    Image(systemName: FairyToolLocalizer.browserHandoffIconName(for: handoff.kind))
                        .font(.system(size: 13, weight: .semibold))
                        .foregroundStyle(FairyTheme.inkPrimary)
                }

                VStack(alignment: .leading, spacing: 2) {
                    Text(FairyToolLocalizer.browserHandoffKindLabel(for: handoff.kind, locale: localeCode))
                        .font(FairyTheme.Typography.body14)
                        .foregroundStyle(FairyTheme.inkPrimary)
                    Text(subtitleLine)
                        .font(FairyTheme.Typography.micro11)
                        .foregroundStyle(FairyTheme.inkMuted)
                        .lineLimit(1)
                        .truncationMode(.tail)
                }

                Spacer(minLength: 8)

                statusPill
            }

            if !handoff.reason.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                Text(handoff.reason)
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.inkPrimary)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(10)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(FairyTheme.modalWell, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
            }

            if let origin = handoff.siteOriginDisplay, !origin.isEmpty {
                HStack(spacing: 6) {
                    Image(systemName: "globe")
                        .font(.system(size: 11, weight: .medium))
                        .foregroundStyle(FairyTheme.inkMuted)
                    Text(origin)
                        .font(FairyTheme.Typography.caption12Medium)
                        .foregroundStyle(FairyTheme.inkSecondary)
                        .lineLimit(1)
                        .truncationMode(.middle)
                }
            }

            if let inlineError, !inlineError.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                HStack(alignment: .top, spacing: 6) {
                    Image(systemName: "exclamationmark.triangle.fill")
                        .font(.system(size: 11, weight: .semibold))
                        .foregroundStyle(FairyTheme.semanticDanger)
                        .padding(.top, 1)
                    Text(inlineError)
                        .font(FairyTheme.Typography.micro11)
                        .foregroundStyle(FairyTheme.semanticDanger)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }

            HStack(spacing: 8) {
                if let onOpenBrowserWindow {
                    Button {
                        guard !isSubmitting else { return }
                        onOpenBrowserWindow()
                    } label: {
                        HStack(spacing: 4) {
                            Image(systemName: "macwindow")
                                .font(.system(size: 11, weight: .medium))
                            Text(l10n.localized("browser.handoff.action.open_window"))
                                .font(FairyTheme.Typography.caption12Medium)
                        }
                        .foregroundStyle(FairyTheme.inkSecondary)
                        .padding(.horizontal, 10)
                        .frame(height: 26)
                        .background(FairyTheme.modalWell, in: RoundedRectangle(cornerRadius: 7, style: .continuous))
                        .overlay(
                            RoundedRectangle(cornerRadius: 7, style: .continuous)
                                .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
                        )
                    }
                    .buttonStyle(.plain)
                    .disabled(isSubmitting)
                }

                if isSubmitting {
                    ProgressView()
                        .controlSize(.small)
                }

                Spacer(minLength: 4)

                Button {
                    guard !isSubmitting else { return }
                    onCancel()
                } label: {
                    Text(l10n.localized("browser.handoff.action.cancel"))
                        .font(FairyTheme.Typography.caption12Medium)
                        .foregroundStyle(FairyTheme.inkSecondary)
                        .padding(.horizontal, 10)
                        .frame(height: 26)
                        .background(Color.clear, in: RoundedRectangle(cornerRadius: 7, style: .continuous))
                        .overlay(
                            RoundedRectangle(cornerRadius: 7, style: .continuous)
                                .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
                        )
                }
                .buttonStyle(.plain)
                .disabled(isSubmitting)

                Button {
                    guard !isSubmitting else { return }
                    onResume()
                } label: {
                    Text(l10n.localized("browser.handoff.action.resume"))
                        .font(FairyTheme.Typography.caption12Medium)
                        .foregroundStyle(
                            isSubmitting ? FairyTheme.disabledButtonForeground : FairyTheme.accentText
                        )
                        .padding(.horizontal, 12)
                        .frame(height: 26)
                        .background(
                            isSubmitting ? FairyTheme.disabledButtonBackground : FairyTheme.accentPrimary,
                            in: RoundedRectangle(cornerRadius: 7, style: .continuous)
                        )
                }
                .buttonStyle(.plain)
                .disabled(isSubmitting)
            }
        }
        .padding(12)
        .background(FairyTheme.surfaceElevated, in: RoundedRectangle(cornerRadius: 16, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 16, style: .continuous)
                .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
        )
    }

    // MARK: - Compact Terminal Receipt

    private var terminalReceiptRow: some View {
        HStack(spacing: 6) {
            Image(systemName: terminalIconName)
                .font(.system(size: 12, weight: .medium))
                .foregroundStyle(terminalIconColor)

            Text(terminalSummaryText)
                .font(FairyTheme.Typography.caption12)
                .foregroundStyle(FairyTheme.inkMuted)
                .lineLimit(1)
                .truncationMode(.tail)

            Spacer(minLength: 4)

            statusPill
        }
        .padding(.vertical, 3)
        .padding(.horizontal, 2)
    }

    // MARK: - Helpers

    private var subtitleLine: String {
        let badge = l10n.localized("tool.source.browser")
        if let dev = handoff.deviceName?.trimmingCharacters(in: .whitespacesAndNewlines), !dev.isEmpty {
            return "\(badge) · \(dev)"
        }
        return badge
    }

    private var statusPill: some View {
        let text = FairyToolLocalizer.browserHandoffStatusLabel(for: handoff.status, locale: localeCode)
        let fg: Color
        let bg: Color
        switch handoff.status {
        case .waitingHuman:
            fg = FairyTheme.semanticWarning
            bg = FairyTheme.semanticWarningSoft
        case .resumed:
            fg = FairyTheme.semanticSuccess
            bg = FairyTheme.semanticSuccessSoft
        case .cancelled, .expired, .unknown:
            fg = FairyTheme.inkMuted
            bg = FairyTheme.modalWell
        }
        return Text(text)
            .font(FairyTheme.Typography.micro11)
            .foregroundStyle(fg)
            .padding(.horizontal, 8)
            .padding(.vertical, 2)
            .background(bg, in: Capsule())
    }

    private var terminalIconName: String {
        switch handoff.status {
        case .resumed: return "checkmark.circle.fill"
        case .expired: return "clock.badge.exclamationmark"
        case .cancelled, .unknown: return "slash.circle"
        case .waitingHuman: return "hand.raised"
        }
    }

    private var terminalIconColor: Color {
        switch handoff.status {
        case .resumed: return FairyTheme.semanticSuccess
        default: return FairyTheme.inkMuted
        }
    }

    private var terminalSummaryText: String {
        let kindTitle = FairyToolLocalizer.browserHandoffKindLabel(for: handoff.kind, locale: localeCode)
        if let origin = handoff.siteOriginDisplay, !origin.isEmpty {
            return "\(kindTitle) · \(origin)"
        }
        return kindTitle
    }
}
