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
        public let botID: String?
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
                botID: item.botID,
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
    public let workspaceStore: WorkspaceStore?
    public let onContentLayoutChanged: (() -> Void)?

    @State private var selectedPeriod: UsagePeriodTab = .thisMonth
    @State private var usageSummary: UsageSummaryDTO?
    @State private var isLoading: Bool = false
    @State private var errorMessage: String?

    public init(
        session: AppSessionController,
        workspaceStore: WorkspaceStore? = nil,
        onContentLayoutChanged: (() -> Void)? = nil
    ) {
        self.session = session
        self.workspaceStore = workspaceStore
        self.onContentLayoutChanged = onContentLayoutChanged
    }

    /// Pure bar width calculation: strictly `0pt` when `shareRatio <= 0` or either input is non-finite
    /// (zero phantom dot at 0% and NaN/Inf-safe), clamping positive ratios smoothly within `[2, trackWidth]`.
    nonisolated public static func barFillWidth(forShareRatio shareRatio: Double, trackWidth: CGFloat) -> CGFloat {
        guard trackWidth.isFinite, shareRatio.isFinite, trackWidth > 0, shareRatio > 0 else { return 0 }
        let clampedRatio = min(1.0, shareRatio)
        return min(trackWidth, max(2.0, trackWidth * clampedRatio))
    }

    /// Deterministic bot indicator swatch resolution: prefers the bot's actual `normalizedColor`
    /// from the workspace, falling back to a stable FNV-1a 64-bit hash over `stableKey` (never array index)
    /// so a bot keeps the exact same color across period switches and ranking changes.
    nonisolated public static func resolvedBotSwatchColorID(
        stableKey: String,
        knownColor: BotAvatarColorID?
    ) -> BotAvatarColorID {
        if let knownColor {
            return knownColor
        }
        let palette = BotAvatarColorID.allCases
        var hash: UInt64 = 14_695_981_039_346_656_037
        for byte in stableKey.utf8 {
            hash ^= UInt64(byte)
            hash &*= 1_099_511_628_211
        }
        return palette[Int(hash % UInt64(palette.count))]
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
        VStack(spacing: 0) {
            // Navigation header placed directly on `#F3F3F3 / #1A1A1A` backdrop outside the grouped white cards:
            // macOS 26+ renders layered Liquid Glass capsule selector; macOS 14–15 / Reduce Transparency falls back cleanly.
            HStack(spacing: 10) {
                FairyAdaptiveGlassSegmentedControl(
                    segments: UsagePeriodTab.allCases.map { tab in
                        .init(value: tab, title: l10n.localized(tab.localizationKey))
                    },
                    selection: $selectedPeriod,
                    equalWidth: true,
                    controlHeight: 28,
                    surface: .navigation
                )
                .frame(width: 280)

                Spacer(minLength: 0)

                Button {
                    Task { await loadUsage() }
                } label: {
                    Image(systemName: "arrow.clockwise")
                        .font(.system(size: 12.5, weight: .medium))
                }
                .buttonStyle(FairyCircularGlassIconButtonStyle(size: 28))
                .disabled(isLoading)
                .help(l10n.localized("common.refresh"))
                .accessibilityLabel(l10n.localized("common.refresh"))
            }
            .padding(.horizontal, 20)
            .padding(.top, 12)
            .padding(.bottom, 10)

            Rectangle()
                .fill(FairyTheme.hairlineSubtle)
                .frame(height: FairyTheme.hairlineWidth)

            Form {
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
                        VStack(alignment: .leading, spacing: 4) {
                            Text(projection.totalFormattedUSD)
                                .font(.system(size: 30, weight: .semibold))
                                .foregroundStyle(FairyTheme.inkPrimary)
                                .fairyMonospacedDigits()

                            Text(l10n.localized(selectedPeriod.localizationKey))
                                .font(FairyTheme.Typography.micro11)
                                .foregroundStyle(FairyTheme.inkMuted)
                        }
                        .padding(.vertical, 4)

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
                                VStack(alignment: .leading, spacing: 6) {
                                    HStack(spacing: 8) {
                                        Circle()
                                            .fill(botIndicatorColor(for: row))
                                            .frame(width: 8, height: 8)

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
                                        let fillWidth = Self.barFillWidth(
                                            forShareRatio: row.shareRatio,
                                            trackWidth: geo.size.width
                                        )
                                        ZStack(alignment: .leading) {
                                            Capsule()
                                                .fill(FairyTheme.inkFillHover)
                                                .frame(height: 5)
                                            if fillWidth > 0 {
                                                Capsule()
                                                    .fill(FairyTheme.accentPrimary)
                                                    .frame(width: fillWidth, height: 5)
                                            }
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
        }
        .background(FairyTheme.surfaceSettings)
        .fairyNativeAccentGuard()
        .task {
            await loadUsage()
        }
        .onChange(of: selectedPeriod) { _, _ in
            onContentLayoutChanged?()
        }
    }

    private func botIndicatorColor(for row: UsageDisplayProjection.BotShareRow) -> Color {
        let knownColor: BotAvatarColorID? = {
            if let botID = row.botID, let bot = workspaceStore?.bot(for: botID) {
                return bot.normalizedColor
            }
            return workspaceStore?.bots.first(where: { $0.name == row.botName })?.normalizedColor
        }()
        let stableKey = row.botID ?? row.botName
        let swatch = Self.resolvedBotSwatchColorID(stableKey: stableKey, knownColor: knownColor)
        return FairyTheme.bot3DSwatchColor(for: swatch)
    }

    private func loadUsage() async {
        guard let client = try? session.activeAPIClient() else { return }
        isLoading = true
        defer {
            isLoading = false
            onContentLayoutChanged?()
        }
        do {
            usageSummary = try await client.getMyUsage()
            errorMessage = nil
        } catch {
            errorMessage = session.localizedError(error)
        }
    }
}
