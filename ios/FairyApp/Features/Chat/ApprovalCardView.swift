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
    @State private var expandedFieldIndices: Set<Int> = []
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

    public static func systemIconName(for approval: ToolApprovalDTO) -> String {
        let tool = approval.toolName.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let sourceKey = approval.sourceKey.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if tool == "browser_upload_file" {
            return "arrow.up.doc"
        }
        if tool.hasPrefix("browser_") || sourceKey == "client:browser" {
            return "globe"
        }
        if sourceKey.hasPrefix("email:") || tool == "email_send" {
            return "envelope"
        }
        return approval.riskLevel == .destructive ? "exclamationmark.triangle.fill" : "checkmark.shield"
    }

    private var isEmailApproval: Bool {
        approval.sourceKey.trimmingCharacters(in: .whitespacesAndNewlines).lowercased().hasPrefix("email:")
            || approval.toolName.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() == "email_send"
    }

    private var isTaintedByWeb: Bool {
        approval.isTaintedByWeb == true
    }

    public static func shouldShowAllowForTurn(for approval: ToolApprovalDTO) -> Bool {
        let isBrowserUpload = approval.toolName.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() == "browser_upload_file"
        return (approval.allowRememberForTurn == true)
            && approval.isTaintedByWeb != true
            && approval.riskLevel != .destructive
            && !isBrowserUpload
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
        .onChange(of: approval.id) { _, _ in
            expandedFieldIndices.removeAll()
            isExpanded = false
            isSubmitting = false
            errorMessage = nil
        }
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
                    Image(systemName: Self.systemIconName(for: approval))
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

            if isTaintedByWeb {
                taintGuardWarningBanner
            }

            if !approval.humanFields.isEmpty {
                VStack(alignment: .leading, spacing: 6) {
                    ForEach(Array(approval.humanFields.enumerated()), id: \.offset) { idx, field in
                        let isExpandableField = field.expandable == true
                        let fieldExpanded = expandedFieldIndices.contains(idx)
                        let needsExpansionToggle = isExpandableField && FairyToolLocalizer.shouldShowExpandToggle(for: field.value)
                        let isSubject = Self.isSubjectField(field.label)
                        let isAttachments = Self.isAttachmentsField(field.label)
                        VStack(alignment: .leading, spacing: 3) {
                            Text(FairyToolLocalizer.fieldLabel(for: field.label, locale: localeCode))
                                .font(.system(size: 11.5, weight: .medium))
                                .foregroundStyle(MonochromeTokens.inkMuted)
                            HStack(alignment: .firstTextBaseline, spacing: 5) {
                                if isAttachments {
                                    Image(systemName: "paperclip")
                                        .font(.system(size: 11.5, weight: .medium))
                                        .foregroundStyle(MonochromeTokens.inkMuted)
                                }
                                Text(field.value)
                                    .font(.system(size: 13, weight: isSubject ? .medium : .regular))
                                    .foregroundStyle(MonochromeTokens.inkPrimary)
                                    .lineLimit(isExpandableField ? (fieldExpanded ? nil : 5) : (isExpanded ? nil : 6))
                                    .frame(maxWidth: .infinity, alignment: .leading)
                            }
                            if needsExpansionToggle {
                                Button(
                                    FairyL10n.string(
                                        fieldExpanded ? "chat.approval.show_less" : "chat.approval.show_more",
                                        locale: localeCode
                                    )
                                ) {
                                    withAnimation(MonochromeTokens.interactiveSpring) {
                                        if fieldExpanded {
                                            expandedFieldIndices.remove(idx)
                                        } else {
                                            expandedFieldIndices.insert(idx)
                                        }
                                    }
                                }
                                .font(.system(size: 12, weight: .medium))
                                .foregroundStyle(MonochromeTokens.inkSecondary)
                            }
                        }
                    }
                }
                .padding(10)
                .background(MonochromeTokens.codeBlockBg, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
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
            } else if approval.status == .executing {
                HStack(spacing: 6) {
                    ProgressView()
                        .controlSize(.small)
                    Text(
                        FairyL10n.string(
                            isEmailApproval ? "chat.approval.sending" : "chat.approval.executing",
                            locale: localeCode
                        )
                    )
                    .font(.system(size: 12.5, weight: .medium))
                    .foregroundStyle(MonochromeTokens.inkSecondary)
                    Spacer(minLength: 0)
                }
                .padding(.top, 2)
            }
        }
        .padding(14)
        .fairyCardSurface(cornerRadius: 16)
    }

    private var taintGuardWarningBanner: some View {
        let originsText = approval.taintedOrigins
            .map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }
            .filter { !$0.isEmpty }
            .joined(separator: ", ")

        return HStack(alignment: .top, spacing: 8) {
            Image(systemName: "exclamationmark.triangle.fill")
                .font(.system(size: 12.5, weight: .semibold))
                .foregroundStyle(MonochromeTokens.semanticWarning)
                .padding(.top, 1)

            VStack(alignment: .leading, spacing: 2) {
                Text(FairyL10n.string("tool.approval.tainted_warning", locale: localeCode))
                    .font(.system(size: 12.5, weight: .semibold))
                    .foregroundStyle(MonochromeTokens.semanticWarning)
                    .fixedSize(horizontal: false, vertical: true)
                if !originsText.isEmpty {
                    Text(
                        FairyL10n.string(
                            "tool.approval.tainted_sources",
                            locale: localeCode,
                            args: ["origins": originsText]
                        )
                    )
                    .font(.system(size: 11.5))
                    .foregroundStyle(MonochromeTokens.inkSecondary)
                    .fixedSize(horizontal: false, vertical: true)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 8)
        .background(MonochromeTokens.semanticWarning.opacity(0.12), in: RoundedRectangle(cornerRadius: 10, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 10, style: .continuous)
                .strokeBorder(MonochromeTokens.semanticWarning.opacity(0.32), lineWidth: 1)
        )
    }

    @ViewBuilder
    private var actionButtonsBar: some View {
        let showMiddle = Self.shouldShowAllowForTurn(for: approval)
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

    /// Frameless compact terminal receipt (V4.3): zero card border, zero retry button on failed.
    /// Failed receipts render full SMTP/tool failure details on a wrapping second line so reasons never truncate.
    private var terminalReceiptRow: some View {
        VStack(alignment: .leading, spacing: 3) {
            HStack(spacing: 6) {
                Image(systemName: receiptIconName)
                    .font(.system(size: 12.5, weight: .medium))
                    .foregroundStyle(receiptIconColor)

                Text(terminalReceiptPrimaryText)
                    .font(.system(size: 12.5, weight: .regular))
                    .foregroundStyle(approval.status == .failed ? MonochromeTokens.semanticDanger : MonochromeTokens.inkMuted)
                    .lineLimit(1)
                    .truncationMode(.tail)

                Spacer(minLength: 4)

                if approval.status != .succeeded {
                    Text(receiptStatusText)
                        .font(.system(size: 11.5, weight: .medium))
                        .foregroundStyle(approval.status == .failed ? MonochromeTokens.semanticDanger : MonochromeTokens.inkMuted)
                        .lineLimit(1)
                        .fixedSize()
                }
            }

            if let detail = Self.terminalReceiptDetail(for: approval, locale: localeCode) {
                Text(detail)
                    .font(.system(size: 12, weight: .regular))
                    .foregroundStyle(approval.status == .failed ? MonochromeTokens.semanticDanger : MonochromeTokens.semanticWarning)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(.leading, 18.5)
            }
        }
        .padding(.vertical, 3)
        .padding(.horizontal, 2)
    }

    private var terminalReceiptPrimaryText: String {
        if approval.status == .succeeded,
           let summary = approval.resultSummary?.trimmingCharacters(in: .whitespacesAndNewlines),
           !summary.isEmpty,
           !(localeCode == "en" && FairyL10n.containsHan(summary)) {
            return summary
        }
        return localizedTitle
    }

    public static func terminalReceiptDetail(for approval: ToolApprovalDTO, locale: String) -> String? {
        let candidate: String?
        switch approval.status {
        case .failed:
            candidate = approval.errorMessage
        case .unknown:
            let err = approval.errorMessage?.trimmingCharacters(in: .whitespacesAndNewlines)
            if let err, !err.isEmpty {
                candidate = err
            } else {
                candidate = approval.resultSummary
            }
        default:
            return nil
        }
        guard let trimmed = candidate?.trimmingCharacters(in: .whitespacesAndNewlines),
              !trimmed.isEmpty,
              !(locale == "en" && FairyL10n.containsHan(trimmed)) else {
            return nil
        }
        return trimmed
    }

    private var receiptIconName: String {
        if isEmailApproval {
            return "envelope"
        }
        switch approval.status {
        case .succeeded: return "checkmark.circle.fill"
        case .failed: return "xmark.circle.fill"
        case .canceled, .stopped: return "slash.circle"
        case .expired: return "clock.badge.exclamationmark"
        case .unknown: return "questionmark.circle"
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
        case .unknown: return FairyL10n.string("chat.approval.status_unknown", locale: localeCode)
        default: return approval.status.rawValue
        }
    }

    private static func isSubjectField(_ label: String) -> Bool {
        let key = label.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        return key == "subject" || key == "主题"
    }

    private static func isAttachmentsField(_ label: String) -> Bool {
        let normalized = FairyToolLocalizer.fieldLabel(for: label, locale: "en").lowercased()
        return normalized == "attachments" || normalized == "files"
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
