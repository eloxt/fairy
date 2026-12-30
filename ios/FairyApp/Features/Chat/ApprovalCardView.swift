import FairyCore
import SwiftUI

/// Tool approval card (`fairy-ios-ui-spec-v2-0.md` §三.2 & `I-1`):
/// - `r16`, `14pt` padding, single `0.5pt` hairline border, `surfaceElevated`
/// - `18×18pt r5` `ConnectorIconBadge` for OAuth/external connectors with `connector_icon_url`
/// - Target device banner: localized `chat.approval.target_device`
/// - Expandable 6-line monospace diff/fields preview via `FairyToolLocalizer`
/// - Bottom buttons: Cancel / optional `Allow for Turn` (`tool.approval.allow_for_turn`) / Allow (or destructive confirm)
///   with `12pt` side padding and stacked full-width middle button at `dynamicTypeSize >= .accessibility1` (`I-1`)
/// - Terminal states collapse cleanly into a compact monochrome receipt row with `.lineLimit(1).fixedSize()` status badge.
public struct ApprovalCardView: View {
    public let approval: ToolApprovalDTO
    public let apiClient: FairyAPIClient?
    public let onDecide: (_ approve: Bool, _ rememberForTurn: Bool) async -> String?

    @Environment(\.locale) private var environmentLocale
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @State private var isExpanded = false
    @State private var isSubmitting = false
    @State private var errorMessage: String?

    public init(
        approval: ToolApprovalDTO,
        apiClient: FairyAPIClient? = nil,
        onDecide: @escaping (_ approve: Bool, _ rememberForTurn: Bool) async -> String?
    ) {
        self.approval = approval
        self.apiClient = apiClient
        self.onDecide = onDecide
    }

    private var localeCode: String {
        let _ = environmentLocale
        return FairyLanguageStore.shared.resolvedBundleCode
    }

    private var localizedTitle: String {
        FairyToolLocalizer.title(for: approval, locale: localeCode)
    }

    private var localizedSourceBadge: String {
        FairyToolLocalizer.sourceBadge(for: approval, locale: localeCode)
    }

    /// Resolves the connector icon URL using `resolvedConnectorIconURL` (`connector_icon_url`
    /// with fallback to `ui_meta["connector_icon_url"]`, `P1-4`).
    public static func connectorIconURL(for approval: ToolApprovalDTO) -> String? {
        approval.resolvedConnectorIconURL
    }

    public static func shouldShowConnectorIcon(for approval: ToolApprovalDTO) -> Bool {
        if let url = connectorIconURL(for: approval), !url.isEmpty {
            return true
        }
        return approval.sourceKey.trimmingCharacters(in: .whitespacesAndNewlines).lowercased().hasPrefix("oauth")
    }

    private var showsConnectorIcon: Bool {
        Self.shouldShowConnectorIcon(for: approval)
    }

    /// Pure layout helper for `I-1`: returns true when the 3-button approval bar must stack
    /// `"Allow for Turn"` full-width above the Cancel/Allow row under Accessibility Dynamic Type.
    public static func shouldStackThreeButtonLayout(for size: DynamicTypeSize) -> Bool {
        size >= .accessibility1
    }

    public var body: some View {
        Group {
            if approval.status.isTerminal {
                terminalReceiptRow
            } else {
                activeApprovalCard
            }
        }
        .animation(.easeInOut(duration: 0.26), value: approval.status)
        .onChange(of: approval.status) { _, _ in
            isSubmitting = false
            errorMessage = nil
        }
    }

    private var activeApprovalCard: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack(alignment: .center, spacing: 8) {
                if showsConnectorIcon {
                    ConnectorIconBadge(
                        iconURL: Self.connectorIconURL(for: approval),
                        displayName: localizedSourceBadge,
                        size: 18,
                        cornerRadius: 5,
                        client: apiClient
                    )
                } else {
                    Image(systemName: approval.riskLevel == .destructive ? "exclamationmark.triangle.fill" : "checkmark.shield")
                        .font(.system(size: 14, weight: .semibold))
                        .foregroundStyle(approval.riskLevel == .destructive ? MonochromeTokens.semanticDanger : MonochromeTokens.inkPrimary)
                }

                VStack(alignment: .leading, spacing: 2) {
                    Text(localizedTitle)
                        .font(.system(size: 14.5, weight: .semibold))
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                    Text(localizedSourceBadge)
                        .font(.system(size: 12, weight: .regular))
                        .foregroundStyle(MonochromeTokens.inkMuted)
                }

                Spacer(minLength: 6)

                if approval.status == .executing {
                    ProgressView()
                        .controlSize(.small)
                }
            }

            if let targetDevice = approval.targetDeviceName?.trimmingCharacters(in: .whitespacesAndNewlines),
               !targetDevice.isEmpty {
                HStack(spacing: 6) {
                    Image(systemName: "desktopcomputer")
                        .font(.system(size: 11.5, weight: .medium))
                        .foregroundStyle(MonochromeTokens.inkSecondary)
                    Text(FairyL10n.string("chat.approval.target_device", locale: localeCode, args: ["device": targetDevice]))
                        .font(.system(size: 12.5, weight: .medium))
                        .foregroundStyle(MonochromeTokens.inkSecondary)
                }
                .padding(.horizontal, 9)
                .padding(.vertical, 5)
                .background(MonochromeTokens.surfaceSecondary, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
            }

            if !approval.humanFields.isEmpty {
                VStack(alignment: .leading, spacing: 6) {
                    ForEach(Array(approval.humanFields.enumerated()), id: \.offset) { _, field in
                        VStack(alignment: .leading, spacing: 2) {
                            Text(FairyToolLocalizer.fieldLabel(for: field.label, locale: localeCode))
                                .font(.system(size: 11.5, weight: .medium))
                                .foregroundStyle(MonochromeTokens.inkMuted)
                            Text(field.value)
                                .font(.system(size: 12.5, design: .monospaced))
                                .foregroundStyle(MonochromeTokens.inkPrimary)
                                .lineLimit(isExpanded ? nil : 6)
                                .frame(maxWidth: .infinity, alignment: .leading)
                        }
                    }
                }
                .padding(10)
                .background(MonochromeTokens.codeBlockBg, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                .overlay(
                    RoundedRectangle(cornerRadius: 10, style: .continuous)
                        .strokeBorder(MonochromeTokens.hairlineSubtle, lineWidth: MonochromeTokens.hairlineWidth)
                )
            }

            if let diff = approval.diffPreview?.trimmingCharacters(in: .whitespacesAndNewlines), !diff.isEmpty {
                VStack(alignment: .leading, spacing: 4) {
                    Text(diff)
                        .font(.system(size: 12, design: .monospaced))
                        .foregroundStyle(MonochromeTokens.inkSecondary)
                        .lineLimit(isExpanded ? nil : 6)
                        .frame(maxWidth: .infinity, alignment: .leading)

                    if diff.components(separatedBy: "\n").count > 6 || diff.count > 260 {
                        Button(
                            FairyL10n.string(
                                isExpanded ? "chat.approval.collapse" : "chat.approval.expand",
                                locale: localeCode
                            )
                        ) {
                            withAnimation(MonochromeTokens.interactiveSpring) {
                                isExpanded.toggle()
                            }
                        }
                        .font(.system(size: 12, weight: .medium))
                        .foregroundStyle(MonochromeTokens.inkSecondary)
                    }
                }
                .padding(10)
                .background(MonochromeTokens.codeBlockBg, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                .overlay(
                    RoundedRectangle(cornerRadius: 10, style: .continuous)
                        .strokeBorder(MonochromeTokens.hairlineSubtle, lineWidth: MonochromeTokens.hairlineWidth)
                )
            }

            if approval.status == .pending {
                actionButtonsBar
                if let errorMessage {
                    Text(errorMessage)
                        .font(.system(size: 12, weight: .medium))
                        .foregroundStyle(MonochromeTokens.semanticDanger)
                }
            }
        }
        .padding(14)
        .fairyCardSurface(cornerRadius: 16)
    }

    @ViewBuilder
    private var actionButtonsBar: some View {
        let showMiddle = approval.allowRememberForTurn == true
        let stacked = showMiddle && Self.shouldStackThreeButtonLayout(for: dynamicTypeSize)

        if stacked {
            VStack(spacing: 8) {
                allowForTurnButton(fullWidth: true)
                HStack(spacing: 8) {
                    cancelButton(expand: true)
                    confirmButton(expand: true)
                }
            }
            .padding(.top, 2)
        } else {
            HStack(spacing: 8) {
                cancelButton(expand: !showMiddle)
                if showMiddle {
                    allowForTurnButton(fullWidth: true)
                }
                confirmButton(expand: !showMiddle)
            }
            .padding(.top, 2)
        }
    }

    private func cancelButton(expand: Bool) -> some View {
        Button {
            submit(approve: false, remember: false)
        } label: {
            Text(FairyL10n.string("tool.approval.cancel", locale: localeCode))
                .font(.system(size: 14, weight: .medium))
                .foregroundStyle(MonochromeTokens.inkPrimary)
                .lineLimit(1)
                .minimumScaleFactor(0.85)
                .frame(maxWidth: expand ? .infinity : nil)
                .padding(.horizontal, 12)
                .frame(height: 38)
                .background(MonochromeTokens.surfaceSecondary, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
        }
        .buttonStyle(FairyPressableButtonStyle())
        .disabled(isSubmitting)
    }

    private func allowForTurnButton(fullWidth: Bool) -> some View {
        Button {
            submit(approve: true, remember: true)
        } label: {
            Text(FairyL10n.string("tool.approval.allow_for_turn", locale: localeCode))
                .font(.system(size: 12.5, weight: .medium))
                .foregroundStyle(MonochromeTokens.inkPrimary)
                .lineLimit(1)
                .minimumScaleFactor(0.85)
                .frame(maxWidth: fullWidth ? .infinity : nil)
                .padding(.horizontal, 8)
                .frame(height: 38)
                .background(MonochromeTokens.surfaceSecondary, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
        }
        .buttonStyle(FairyPressableButtonStyle())
        .disabled(isSubmitting)
    }

    private func confirmButton(expand: Bool) -> some View {
        let isDestructive = approval.riskLevel == .destructive
        let title = FairyToolLocalizer.confirmButtonTitle(for: approval, locale: localeCode)
        return Button {
            submit(approve: true, remember: false)
        } label: {
            Text(title)
                .font(.system(size: 14, weight: .semibold))
                .foregroundStyle(isDestructive ? Color.white : MonochromeTokens.accentText)
                .lineLimit(1)
                .minimumScaleFactor(0.85)
                .frame(maxWidth: expand ? .infinity : nil)
                .padding(.horizontal, 12)
                .frame(height: 38)
                .background(
                    isDestructive ? MonochromeTokens.semanticDanger : MonochromeTokens.accentPrimary,
                    in: RoundedRectangle(cornerRadius: 10, style: .continuous)
                )
        }
        .buttonStyle(FairyPressableButtonStyle())
        .disabled(isSubmitting)
    }

    private var terminalReceiptRow: some View {
        HStack(spacing: 8) {
            Image(systemName: receiptIconName)
                .font(.system(size: 13, weight: .semibold))
                .foregroundStyle(receiptIconColor)

            Text(localizedTitle)
                .font(.system(size: 13, weight: .medium))
                .foregroundStyle(MonochromeTokens.inkSecondary)
                .lineLimit(1)

            Spacer(minLength: 6)

            Text(receiptStatusText)
                .font(.system(size: 12, weight: .medium))
                .foregroundStyle(MonochromeTokens.inkMuted)
                .lineLimit(1)
                .fixedSize()
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 9)
        .background(
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .fill(MonochromeTokens.surfaceElevated)
        )
        .overlay(
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .strokeBorder(MonochromeTokens.hairlineSubtle, lineWidth: MonochromeTokens.hairlineWidth)
        )
    }

    private var receiptIconName: String {
        switch approval.status {
        case .succeeded: return "checkmark.circle.fill"
        case .failed: return "xmark.circle.fill"
        case .canceled, .stopped: return "slash.circle"
        case .expired: return "clock.badge.exclamationmark"
        default: return "circle"
        }
    }

    private var receiptIconColor: Color {
        switch approval.status {
        case .succeeded: return MonochromeTokens.semanticSuccess
        case .failed: return MonochromeTokens.semanticDanger
        default: return MonochromeTokens.inkMuted
        }
    }

    private var receiptStatusText: String {
        switch approval.status {
        case .succeeded: return FairyL10n.string("chat.approval.status.succeeded", locale: localeCode)
        case .failed: return FairyL10n.string("chat.approval.status.failed", locale: localeCode)
        case .canceled: return FairyL10n.string("chat.approval.status.canceled", locale: localeCode)
        case .stopped: return FairyL10n.string("chat.approval.status.stopped", locale: localeCode)
        case .expired: return FairyL10n.string("chat.approval.status.expired", locale: localeCode)
        default: return approval.status.rawValue
        }
    }

    private func submit(approve: Bool, remember: Bool) {
        guard !isSubmitting else { return }
        isSubmitting = true
        errorMessage = nil
        if approve {
            FairyHaptics.medium()
        } else {
            FairyHaptics.light()
        }
        Task { @MainActor in
            let err = await onDecide(approve, remember)
            isSubmitting = false
            errorMessage = err
        }
    }
}
