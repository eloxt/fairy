import FairyCore
import Observation
import SwiftUI

public enum UsagePeriodTab: String, CaseIterable, Identifiable, Sendable {
    case today
    case thisMonth
    case allTime

    public var id: String { rawValue }

    public var localizationKey: String {
        switch self {
        case .today: return "settings.usage.period.today"
        case .thisMonth: return "settings.usage.period.this_month"
        case .allTime: return "settings.usage.period.all_time"
        }
    }
}

/// Pure view-data projection enforcing the strict non-admin Usage display contract:
/// ONLY `$ USD` totals (`total`, `chatMain`, `background`) and per-bot `$ USD` share.
/// Strictly NEVER exposes raw token counts, model names, or cache hit rate.
public struct UsageDisplayProjection: Sendable, Equatable {
    public struct BotShareRow: Sendable, Equatable, Identifiable {
        public let id: String
        public let botName: String
        public let formattedUSD: String
        public let shareRatio: Double
        public let formattedPercent: String
    }

    public let totalFormattedUSD: String
    public let chatFormattedUSD: String
    public let backgroundFormattedUSD: String
    public let botRows: [BotShareRow]

    public static func build(from period: UsagePeriodSummaryDTO) -> UsageDisplayProjection {
        let totalMicros = max(Int64(0), period.total.costUSDMicros)
        let sortedBots = period.byBot.sorted { lhs, rhs in
            if lhs.summary.costUSDMicros != rhs.summary.costUSDMicros {
                return lhs.summary.costUSDMicros > rhs.summary.costUSDMicros
            }
            return lhs.botName.localizedCaseInsensitiveCompare(rhs.botName) == .orderedAscending
        }

        let rows: [BotShareRow] = sortedBots.enumerated().map { idx, item in
            let ratio: Double
            if totalMicros > 0 {
                ratio = max(0.0, min(1.0, Double(max(0, item.summary.costUSDMicros)) / Double(totalMicros)))
            } else {
                ratio = 0.0
            }
            let pct = Int((ratio * 100.0).rounded())
            return BotShareRow(
                id: item.botID ?? "bot-\(idx)-\(item.botName)",
                botName: item.botName,
                formattedUSD: item.summary.formattedUSD,
                shareRatio: ratio,
                formattedPercent: "\(pct)%"
            )
        }

        return UsageDisplayProjection(
            totalFormattedUSD: period.total.formattedUSD,
            chatFormattedUSD: period.chatMain.formattedUSD,
            backgroundFormattedUSD: period.background.formattedUSD,
            botRows: rows
        )
    }
}

/// Tab 4 of Settings: Usage (`/v1/usage/me`, strictly `$ USD` + per-bot share with `.monospacedDigit()`).
public struct UsageSettingsView: View {
    public let session: AppSessionController

    @State private var selectedPeriod: UsagePeriodTab = .thisMonth
    @State private var usageSummary: UsageSummaryDTO?
    @State private var isLoading: Bool = false
    @State private var errorMessage: String?

    public init(session: AppSessionController) {
        self.session = session
    }

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    private var activePeriodSummary: UsagePeriodSummaryDTO? {
        guard let usageSummary else { return nil }
        switch selectedPeriod {
        case .today: return usageSummary.today
        case .thisMonth: return usageSummary.thisMonth
        case .allTime: return usageSummary.allTime
        }
    }

    public var body: some View {
        Form {
            Section {
                HStack {
                    Picker(l10n.localized("settings.tab.usage"), selection: $selectedPeriod) {
                        ForEach(UsagePeriodTab.allCases) { tab in
                            Text(l10n.localized(tab.localizationKey)).tag(tab)
                        }
                    }
                    .labelsHidden()
                    .pickerStyle(.segmented)
                    .frame(width: 280)

                    Spacer(minLength: 0)

                    Button {
                        Task { await loadUsage() }
                    } label: {
                        Image(systemName: "arrow.clockwise")
                    }
                    .buttonStyle(.bordered)
                    .controlSize(.small)
                    .disabled(isLoading)
                    .accessibilityLabel(l10n.localized("settings.tab.usage"))
                }
            }

            if let errorMessage, !errorMessage.isEmpty {
                Section {
                    Text(errorMessage)
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.semanticDanger)
                }
            }

            if isLoading && usageSummary == nil {
                Section {
                    HStack(spacing: 8) {
                        ProgressView().controlSize(.small)
                        Text(l10n.localized("common.loading"))
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.inkMuted)
                    }
                }
            } else if let period = activePeriodSummary {
                let projection = UsageDisplayProjection.build(from: period)

                Section(l10n.localized("settings.usage.total_spend_title")) {
                    Text(projection.totalFormattedUSD)
                        .font(.system(size: 28, weight: .semibold))
                        .foregroundStyle(FairyTheme.inkPrimary)
                        .fairyMonospacedDigits()

                    LabeledContent(l10n.localized("settings.usage.chat_spend_label")) {
                        Text(projection.chatFormattedUSD)
                            .font(FairyTheme.Typography.body13Medium)
                            .foregroundStyle(FairyTheme.inkPrimary)
                            .fairyMonospacedDigits()
                    }

                    LabeledContent(l10n.localized("settings.usage.background_spend_label")) {
                        Text(projection.backgroundFormattedUSD)
                            .font(FairyTheme.Typography.body13Medium)
                            .foregroundStyle(FairyTheme.inkPrimary)
                            .fairyMonospacedDigits()
                    }
                }

                Section(l10n.localized("settings.usage.by_bot_title")) {
                    if projection.botRows.isEmpty {
                        Text(l10n.localized("settings.usage.empty_period"))
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.inkMuted)
                    } else {
                        ForEach(projection.botRows) { row in
                            VStack(alignment: .leading, spacing: 5) {
                                HStack {
                                    Text(row.botName)
                                        .font(FairyTheme.Typography.body13Medium)
                                        .foregroundStyle(FairyTheme.inkPrimary)
                                        .lineLimit(1)

                                    Spacer(minLength: 0)

                                    Text(row.formattedPercent)
                                        .font(FairyTheme.Typography.caption12)
                                        .foregroundStyle(FairyTheme.inkMuted)
                                        .fairyMonospacedDigits()

                                    Text(row.formattedUSD)
                                        .font(FairyTheme.Typography.body13Medium)
                                        .foregroundStyle(FairyTheme.inkPrimary)
                                        .fairyMonospacedDigits()
                                        .frame(minWidth: 64, alignment: .trailing)
                                }

                                GeometryReader { geo in
                                    ZStack(alignment: .leading) {
                                        Capsule()
                                            .fill(FairyTheme.modalWell)
                                            .frame(height: 5)
                                        Capsule()
                                            .fill(FairyTheme.accentPrimary)
                                            .frame(width: max(4, geo.size.width * row.shareRatio), height: 5)
                                    }
                                }
                                .frame(height: 5)
                            }
                            .padding(.vertical, 2)
                        }
                    }
                }
            }
        }
        .formStyle(.grouped)
        .fairySettingsGroupedSurface()
        .fairyNativeAccentGuard()
        .task {
            await loadUsage()
        }
    }

    private func loadUsage() async {
        guard let client = try? session.activeAPIClient() else { return }
        isLoading = true
        defer { isLoading = false }
        do {
            usageSummary = try await client.getMyUsage()
            errorMessage = nil
        } catch {
            errorMessage = session.localizedError(error)
        }
    }
}
