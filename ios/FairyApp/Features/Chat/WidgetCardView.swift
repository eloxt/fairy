import FairyCore
import SwiftUI

/// Native monochrome rich widget renderer supporting `metrics`, `comparison`, `summary_card`, and `checklist`.
public struct WidgetCardView: View {
    public let spec: WidgetSpecDTO
    public let onSummaryAction: ((UISummaryActionDTO) -> Void)?

    @State private var localCheckedIDs: Set<String> = []
    @State private var didSeedChecklist = false

    public init(spec: WidgetSpecDTO, onSummaryAction: ((UISummaryActionDTO) -> Void)? = nil) {
        self.spec = spec
        self.onSummaryAction = onSummaryAction
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            if let title = spec.title, !title.isEmpty, spec.widgetType != .summaryCard, spec.widgetType != .checklist {
                Text(title)
                    .font(.system(size: 14.5, weight: .semibold))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
            }

            switch spec.widgetType {
            case .metrics:
                metricsBody(spec.metrics ?? [])
            case .comparison:
                if let comparison = spec.comparison {
                    comparisonBody(comparison)
                }
            case .summaryCard:
                if let card = spec.summaryCard {
                    summaryCardBody(card)
                }
            case .checklist:
                if let checklist = spec.checklist {
                    checklistBody(checklist)
                }
            case .unknown:
                Text(spec.title ?? FairyL10n.string("chat.widget.default_title", locale: FairyLanguageStore.shared.resolvedBundleCode))
                    .font(.system(size: 13.5))
                    .foregroundStyle(MonochromeTokens.inkSecondary)
            }
        }
        .padding(14)
        .fairyCardSurface(cornerRadius: 16)
    }

    private func metricsBody(_ items: [UIMetricItemDTO]) -> some View {
        LazyVGrid(
            columns: [GridItem(.adaptive(minimum: 120), spacing: 10)],
            alignment: .leading,
            spacing: 10
        ) {
            ForEach(Array(items.enumerated()), id: \.offset) { _, metric in
                VStack(alignment: .leading, spacing: 4) {
                    Text(metric.label)
                        .font(.system(size: 12))
                        .foregroundStyle(MonochromeTokens.inkMuted)
                        .lineLimit(1)

                    Text(metric.value)
                        .font(.system(size: 18, weight: .semibold))
                        .monospacedDigit()
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                        .lineLimit(1)
                        .minimumScaleFactor(0.8)

                    if let delta = metric.delta, !delta.isEmpty {
                        Text(delta)
                            .font(.system(size: 11.5, weight: .medium))
                            .monospacedDigit()
                            .foregroundStyle(trendColor(metric.trend))
                    }
                    if let hint = metric.hint, !hint.isEmpty {
                        Text(hint)
                            .font(.system(size: 11))
                            .foregroundStyle(MonochromeTokens.inkMuted)
                            .lineLimit(2)
                    }
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(10)
                .background(MonochromeTokens.surfaceSecondary.opacity(0.6), in: RoundedRectangle(cornerRadius: 10, style: .continuous))
            }
        }
    }

    private func comparisonBody(_ data: UIComparisonDataDTO) -> some View {
        ScrollView(.horizontal, showsIndicators: true) {
            HStack(alignment: .top, spacing: 10) {
                ForEach(Array(data.options.enumerated()), id: \.offset) { _, option in
                    VStack(alignment: .leading, spacing: 8) {
                        HStack(spacing: 6) {
                            Text(option.name)
                                .font(.system(size: 14, weight: .semibold))
                                .foregroundStyle(MonochromeTokens.inkPrimary)
                            if let badge = option.badge, !badge.isEmpty {
                                Text(badge)
                                    .font(.system(size: 10.5, weight: .medium))
                                    .foregroundStyle(option.recommended == true ? MonochromeTokens.accentText : MonochromeTokens.inkSecondary)
                                    .padding(.horizontal, 6)
                                    .padding(.vertical, 2)
                                    .background(
                                        option.recommended == true ? MonochromeTokens.accentPrimary : MonochromeTokens.surfaceSecondary,
                                        in: Capsule()
                                    )
                            }
                        }

                        ForEach(Array(data.dimensions.enumerated()), id: \.offset) { dIdx, dim in
                            VStack(alignment: .leading, spacing: 2) {
                                Text(dim)
                                    .font(.system(size: 11))
                                    .foregroundStyle(MonochromeTokens.inkMuted)
                                Text(dIdx < option.values.count ? option.values[dIdx] : "—")
                                    .font(.system(size: 13))
                                    .foregroundStyle(MonochromeTokens.inkPrimary)
                            }
                        }
                    }
                    .frame(width: 170, alignment: .topLeading)
                    .padding(11)
                    .background(MonochromeTokens.surfaceCanvas, in: RoundedRectangle(cornerRadius: 12, style: .continuous))
                    .overlay(
                        RoundedRectangle(cornerRadius: 12, style: .continuous)
                            .strokeBorder(
                                option.recommended == true ? MonochromeTokens.accentPrimary : MonochromeTokens.hairlineSubtle,
                                lineWidth: option.recommended == true ? 1.0 : MonochromeTokens.hairlineWidth
                            )
                    )
                }
            }
        }
    }

    private func summaryCardBody(_ card: UISummaryCardDataDTO) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            VStack(alignment: .leading, spacing: 2) {
                Text(card.title)
                    .font(.system(size: 15, weight: .semibold))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                if let subtitle = card.subtitle, !subtitle.isEmpty {
                    Text(subtitle)
                        .font(.system(size: 12.5))
                        .foregroundStyle(MonochromeTokens.inkMuted)
                }
            }

            if let tags = card.tags, !tags.isEmpty {
                FairyFlowLayout(horizontalSpacing: 6, verticalSpacing: 6) {
                    ForEach(tags, id: \.self) { tag in
                        Text(tag)
                            .font(.system(size: 11.5, weight: .medium))
                            .foregroundStyle(MonochromeTokens.inkSecondary)
                            .padding(.horizontal, 8)
                            .padding(.vertical, 3)
                            .background(MonochromeTokens.surfaceSecondary, in: Capsule())
                    }
                }
            }

            if !card.bullets.isEmpty {
                VStack(alignment: .leading, spacing: 5) {
                    ForEach(Array(card.bullets.enumerated()), id: \.offset) { _, bullet in
                        HStack(alignment: .top, spacing: 6) {
                            Text("•")
                                .foregroundStyle(MonochromeTokens.inkMuted)
                            Text(bullet)
                                .font(.system(size: 13.5))
                                .foregroundStyle(MonochromeTokens.inkPrimary)
                        }
                    }
                }
            }

            if let actions = card.actions, !actions.isEmpty {
                HStack(spacing: 8) {
                    ForEach(Array(actions.enumerated()), id: \.offset) { _, action in
                        Button {
                            FairyHaptics.selection()
                            onSummaryAction?(action)
                        } label: {
                            Text(action.label)
                                .font(.system(size: 13, weight: .medium))
                                .foregroundStyle(MonochromeTokens.inkPrimary)
                                .padding(.horizontal, 12)
                                .padding(.vertical, 7)
                                .background(MonochromeTokens.surfaceSecondary, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
                        }
                        .buttonStyle(FairyPressableButtonStyle())
                    }
                }
            }
        }
    }

    private func checklistBody(_ checklist: UIChecklistDataDTO) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            Text(checklist.title)
                .font(.system(size: 14.5, weight: .semibold))
                .foregroundStyle(MonochromeTokens.inkPrimary)

            ForEach(checklist.items) { item in
                let isChecked = localCheckedIDs.contains(item.id)
                Button {
                    FairyHaptics.selection()
                    if isChecked {
                        localCheckedIDs.remove(item.id)
                    } else {
                        localCheckedIDs.insert(item.id)
                    }
                } label: {
                    HStack(alignment: .top, spacing: 9) {
                        Image(systemName: isChecked ? "checkmark.square.fill" : "square")
                            .font(.system(size: 15, weight: .medium))
                            .foregroundStyle(isChecked ? MonochromeTokens.accentPrimary : MonochromeTokens.inkMuted)
                            .padding(.top, 1)

                        VStack(alignment: .leading, spacing: 2) {
                            Text(item.text)
                                .font(.system(size: 14))
                                .foregroundStyle(isChecked ? MonochromeTokens.inkMuted : MonochromeTokens.inkPrimary)
                                .strikethrough(isChecked)
                            if let note = item.note, !note.isEmpty {
                                Text(note)
                                    .font(.system(size: 12))
                                    .foregroundStyle(MonochromeTokens.inkMuted)
                            }
                        }
                        Spacer(minLength: 0)
                    }
                }
                .buttonStyle(.plain)
            }
        }
        .onAppear {
            guard !didSeedChecklist else { return }
            didSeedChecklist = true
            localCheckedIDs = Set(checklist.items.filter { $0.checked == true }.map(\.id))
        }
    }

    private func trendColor(_ trend: String?) -> Color {
        switch trend?.lowercased() {
        case "up", "positive": return MonochromeTokens.semanticSuccess
        case "down", "negative": return MonochromeTokens.semanticDanger
        default: return MonochromeTokens.inkSecondary
        }
    }
}
