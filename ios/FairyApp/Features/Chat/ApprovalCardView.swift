import FairyCore
import SwiftUI

/// Tool approval card (`fairy-ios-ui-spec-v1-0.md` §三.2):
/// - `r16`, `14pt` padding, single `0.5pt` hairline border, `surfaceElevated`
/// - Target device banner: `将在「<target_device_name>」上执行`
/// - Expandable 6-line monospace diff/fields preview
/// - Bottom buttons strictly: left `取消` / optional middle `本轮同类不再询问` / right `允许`
///   (`semanticDanger` for `.destructive`, `accentPrimary`/`accentText` for `.write`)
/// - Terminal states collapse cleanly into a compact monochrome receipt row.
public struct ApprovalCardView: View {
    public let approval: ToolApprovalDTO
    public let onDecide: (_ approve: Bool, _ rememberForTurn: Bool) async -> String?

    @State private var isExpanded = false
    @State private var isSubmitting = false
    @State private var errorMessage: String?

    public init(
        approval: ToolApprovalDTO,
        onDecide: @escaping (_ approve: Bool, _ rememberForTurn: Bool) async -> String?
    ) {
        self.approval = approval
        self.onDecide = onDecide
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
                Image(systemName: approval.riskLevel == .destructive ? "exclamationmark.triangle.fill" : "checkmark.shield")
                    .font(.system(size: 14, weight: .semibold))
                    .foregroundStyle(approval.riskLevel == .destructive ? MonochromeTokens.semanticDanger : MonochromeTokens.inkPrimary)

                VStack(alignment: .leading, spacing: 2) {
                    Text(approval.humanTitle)
                        .font(.system(size: 14.5, weight: .semibold))
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                    Text(approval.serviceLabel)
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
                    Text("将在「\(targetDevice)」上执行")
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
                            Text(field.label)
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
                        Button(isExpanded ? "收起详情" : "展开完整内容") {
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

    private var actionButtonsBar: some View {
        let isDestructive = approval.riskLevel == .destructive
        return HStack(spacing: 8) {
            Button {
                submit(approve: false, remember: false)
            } label: {
                Text("取消")
                    .font(.system(size: 14, weight: .medium))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                    .frame(maxWidth: approval.allowRememberForTurn == true ? nil : .infinity)
                    .padding(.horizontal, 14)
                    .frame(height: 38)
                    .background(MonochromeTokens.surfaceSecondary, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
            }
            .buttonStyle(FairyPressableButtonStyle())
            .disabled(isSubmitting)

            if approval.allowRememberForTurn == true {
                Button {
                    submit(approve: true, remember: true)
                } label: {
                    Text("本轮同类不再询问")
                        .font(.system(size: 12.5, weight: .medium))
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                        .lineLimit(1)
                        .minimumScaleFactor(0.85)
                        .frame(maxWidth: .infinity)
                        .padding(.horizontal, 8)
                        .frame(height: 38)
                        .background(MonochromeTokens.surfaceSecondary, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                }
                .buttonStyle(FairyPressableButtonStyle())
                .disabled(isSubmitting)
            }

            Button {
                submit(approve: true, remember: false)
            } label: {
                Text("允许")
                    .font(.system(size: 14, weight: .semibold))
                    .foregroundStyle(isDestructive ? Color.white : MonochromeTokens.accentText)
                    .frame(maxWidth: approval.allowRememberForTurn == true ? nil : .infinity)
                    .padding(.horizontal, 18)
                    .frame(height: 38)
                    .background(
                        isDestructive ? MonochromeTokens.semanticDanger : MonochromeTokens.accentPrimary,
                        in: RoundedRectangle(cornerRadius: 10, style: .continuous)
                    )
            }
            .buttonStyle(FairyPressableButtonStyle())
            .disabled(isSubmitting)
        }
        .padding(.top, 2)
    }

    private var terminalReceiptRow: some View {
        HStack(spacing: 8) {
            Image(systemName: receiptIconName)
                .font(.system(size: 13, weight: .semibold))
                .foregroundStyle(receiptIconColor)

            Text(approval.humanTitle)
                .font(.system(size: 13, weight: .medium))
                .foregroundStyle(MonochromeTokens.inkSecondary)
                .lineLimit(1)

            Spacer(minLength: 6)

            Text(receiptStatusText)
                .font(.system(size: 12, weight: .medium))
                .foregroundStyle(MonochromeTokens.inkMuted)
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
        case .succeeded: return "已执行"
        case .failed: return "执行失败"
        case .canceled: return "已取消"
        case .stopped: return "已停止"
        case .expired: return "已过期"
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
