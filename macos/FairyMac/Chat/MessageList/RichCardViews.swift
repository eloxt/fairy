import AppKit
import Charts
import FairyCore
import SwiftUI

/// Strips redundant leading/inline clock emojis (`🕒`, `⏰`, `🕐`–`🕧`) from `system_event` copy
/// because `SystemEventRowSwiftUIView` already renders a single crisp SF Symbol `clock` icon.
public enum SystemEventTextSanitizer {
    public static func stripClockEmojis(_ text: String) -> String {
        var scalars = String.UnicodeScalarView()
        var previousWasClock = false
        for scalar in text.unicodeScalars {
            let v = scalar.value
            let isClock = (v == 0x23F0 || v == 0x23F1 || v == 0x23F2 || (0x1F550...0x1F567).contains(v))
            if isClock {
                previousWasClock = true
                continue
            }
            if previousWasClock && (v == 0xFE0F || v == 0xFE0E) {
                previousWasClock = false
                continue
            }
            previousWasClock = false
            scalars.append(scalar)
        }
        let cleaned = String(scalars)
            .split(whereSeparator: { $0.isWhitespace })
            .joined(separator: " ")
            .trimmingCharacters(in: .whitespacesAndNewlines)
        return cleaned
    }
}

/// Human-friendly formatter for `ToolApprovalDTO.humanFields` labels and values so raw JSON
/// blobs and internal UUIDs (`fileId`, `id`, etc.) are never exposed directly in approval cards.
public enum ToolApprovalFieldFormatter {
    private static let preferredDisplayKeys = [
        "fileName", "filename", "file_name",
        "displayName", "display_name",
        "name", "title", "label", "subject",
        "path", "url", "route", "summary"
    ]
    private static let hiddenIdentifierKeys: Set<String> = [
        "id", "uuid", "fileid", "file_id", "botid", "bot_id", "userid", "user_id",
        "attachmentid", "attachment_id", "objectid", "object_id", "resourceid", "resource_id"
    ]

    private static let redactedPlaceholder = "—"
    private static let uuidPattern = #"[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}"#
    private static let hiddenKeyPairPattern = #""(?:id|uuid|file_?id|bot_?id|user_?id|attachment_?id|object_?id|resource_?id)"\s*:\s*"[^"]*"\s*,?"#
    private static let preferredDisplayPairPattern = #""(?:fileName|filename|file_name|displayName|display_name|name|title|label|subject|path|url|route|summary)"\s*:\s*"([^"]+)""#

    public static func formatLabel(_ raw: String, locale: String) -> String {
        FairyToolLocalizer.fieldLabel(for: raw, locale: locale)
    }

    public static func formatValue(_ raw: String, locale: String = "en") -> String {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return "" }

        if looksLikeUUID(trimmed) {
            return redactedPlaceholder
        }

        let looksLikeJSON = trimmed.hasPrefix("{") || trimmed.hasPrefix("[")
        guard looksLikeJSON else {
            return trimmed
        }

        if let data = trimmed.data(using: .utf8),
           let json = try? JSONSerialization.jsonObject(with: data) {
            let formatted = summarizeJSON(json, locale: locale)
            return formatted.isEmpty ? redactedPlaceholder : formatted
        }

        return formatTruncatedOrMalformedJSON(trimmed)
    }

    private static func summarizeJSON(_ value: Any, locale: String) -> String {
        if let dict = value as? [String: Any] {
            for key in preferredDisplayKeys {
                if let str = dict[key] as? String {
                    let clean = str.trimmingCharacters(in: .whitespacesAndNewlines)
                    if !clean.isEmpty && !looksLikeUUID(clean) {
                        return clean
                    }
                }
            }
            let pairs: [String] = dict.keys.sorted().compactMap { key in
                guard !hiddenIdentifierKeys.contains(key.lowercased()) else { return nil }
                guard let val = dict[key] else { return nil }
                let str = summarizeScalarOrNested(val, locale: locale)
                guard !str.isEmpty && !looksLikeUUID(str) else { return nil }
                let label = FairyToolLocalizer.fieldLabel(for: key, locale: locale)
                return "\(label): \(str)"
            }
            return pairs.joined(separator: " · ")
        }
        if let array = value as? [Any] {
            let items = array.map { summarizeScalarOrNested($0, locale: locale) }.filter { !$0.isEmpty && !looksLikeUUID($0) }
            return items.joined(separator: ", ")
        }
        return summarizeScalarOrNested(value, locale: locale)
    }

    private static func summarizeScalarOrNested(_ value: Any, locale: String) -> String {
        if let str = value as? String {
            return str.trimmingCharacters(in: .whitespacesAndNewlines)
        }
        if let num = value as? NSNumber {
            if CFGetTypeID(num) == CFBooleanGetTypeID() {
                return num.boolValue ? "true" : "false"
            }
            return num.stringValue
        }
        if value is [String: Any] || value is [Any] {
            return summarizeJSON(value, locale: locale)
        }
        return ""
    }

    private static func formatTruncatedOrMalformedJSON(_ raw: String) -> String {
        if let preferred = firstRegexCapture(pattern: preferredDisplayPairPattern, in: raw) {
            let clean = preferred.trimmingCharacters(in: .whitespacesAndNewlines)
            if !clean.isEmpty && !looksLikeUUID(clean) {
                return clean
            }
        }

        // Strip hidden ID key-value pairs and bare UUID literals so truncated JSON never leaks UUIDs.
        var scrubbed = replacingRegexMatches(pattern: hiddenKeyPairPattern, in: raw, with: "", caseInsensitive: true)
        scrubbed = replacingRegexMatches(pattern: uuidPattern, in: scrubbed, with: "", caseInsensitive: false)

        // Extract any remaining complete non-hidden string pairs `"key":"value"`.
        let genericPairPattern = #""([A-Za-z0-9_\-]+)"\s*:\s*"([^"]+)""#
        if let regex = try? NSRegularExpression(pattern: genericPairPattern) {
            let ns = scrubbed as NSString
            let matches = regex.matches(in: scrubbed, range: NSRange(location: 0, length: ns.length))
            var parts: [String] = []
            for m in matches where m.numberOfRanges >= 3 {
                let key = ns.substring(with: m.range(at: 1))
                let val = ns.substring(with: m.range(at: 2)).trimmingCharacters(in: .whitespacesAndNewlines)
                if !hiddenIdentifierKeys.contains(key.lowercased()), !val.isEmpty, !looksLikeUUID(val) {
                    parts.append(val)
                }
            }
            if !parts.isEmpty {
                return parts.joined(separator: " · ")
            }
        }

        return redactedPlaceholder
    }

    private static func firstRegexCapture(pattern: String, in text: String) -> String? {
        guard let regex = try? NSRegularExpression(pattern: pattern) else { return nil }
        let ns = text as NSString
        guard let match = regex.firstMatch(in: text, range: NSRange(location: 0, length: ns.length)),
              match.numberOfRanges >= 2 else {
            return nil
        }
        return ns.substring(with: match.range(at: 1))
    }

    private static func replacingRegexMatches(
        pattern: String,
        in text: String,
        with replacement: String,
        caseInsensitive: Bool
    ) -> String {
        let options: NSRegularExpression.Options = caseInsensitive ? [.caseInsensitive] : []
        guard let regex = try? NSRegularExpression(pattern: pattern, options: options) else { return text }
        let range = NSRange(location: 0, length: (text as NSString).length)
        return regex.stringByReplacingMatches(in: text, range: range, withTemplate: replacement)
    }

    private static func looksLikeUUID(_ value: String) -> Bool {
        UUID(uuidString: value) != nil
    }
}

/// V2.16 / V4.3 centered frameless system event line (`12pt` SF Symbol icon + localized event description).
public struct SystemEventRowSwiftUIView: View {
    public let text: String
    public let iconName: String

    public init(text: String, iconName: String = "clock") {
        self.text = text
        self.iconName = iconName
    }

    public var body: some View {
        let sanitizedText = SystemEventTextSanitizer.stripClockEmojis(text)
        HStack(spacing: 6) {
            Spacer(minLength: 0)
            Image(systemName: iconName)
                .font(.system(size: 11, weight: .medium))
                .foregroundStyle(FairyTheme.inkMuted)
                .frame(width: 12, height: 12)
            Text(sanitizedText)
                .font(FairyTheme.Typography.caption12)
                .foregroundStyle(FairyTheme.inkMuted)
                .lineLimit(2)
                .multilineTextAlignment(.center)
                .fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: 0)
        }
        .padding(.vertical, 4)
        .fairyNativeAccentGuard()
    }
}

/// Composite SwiftUI leaf view hosted inside `NSHostingView` for rich message attachments/cards.
public struct MessageRichCardsStackView: View {
    public let session: AppSessionController
    public let threadStore: ThreadStore?
    public let message: MessageDTO
    public let onSubmitQuestion: (String, [ToolQuestionAnswerDTO]) -> Void
    public let onSkipQuestion: (String) -> Void
    public let onApproveTool: (String, Bool) -> Void
    public let onCancelTool: (String) -> Void
    public let onStopTool: (String) -> Void
    public let onResumeBrowserHandoff: (String) -> Void
    public let onCancelBrowserHandoff: (String) -> Void
    public let onOpenBrowserWindow: (() -> Void)?

    public init(
        session: AppSessionController,
        threadStore: ThreadStore? = nil,
        message: MessageDTO,
        onSubmitQuestion: @escaping (String, [ToolQuestionAnswerDTO]) -> Void,
        onSkipQuestion: @escaping (String) -> Void,
        onApproveTool: @escaping (String, Bool) -> Void,
        onCancelTool: @escaping (String) -> Void,
        onStopTool: @escaping (String) -> Void,
        onResumeBrowserHandoff: @escaping (String) -> Void = { _ in },
        onCancelBrowserHandoff: @escaping (String) -> Void = { _ in },
        onOpenBrowserWindow: (() -> Void)? = nil
    ) {
        self.session = session
        self.threadStore = threadStore
        self.message = message
        self.onSubmitQuestion = onSubmitQuestion
        self.onSkipQuestion = onSkipQuestion
        self.onApproveTool = onApproveTool
        self.onCancelTool = onCancelTool
        self.onStopTool = onStopTool
        self.onResumeBrowserHandoff = onResumeBrowserHandoff
        self.onCancelBrowserHandoff = onCancelBrowserHandoff
        self.onOpenBrowserWindow = onOpenBrowserWindow
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            if let blocks = message.uiBlocks, !blocks.isEmpty {
                ForEach(blocks) { block in
                    switch block.type {
                    case .chart:
                        if let chart = block.chart {
                            UIChartCardView(chart: chart)
                        }
                    case .widget:
                        if let widget = block.widget {
                            UIWidgetCardView(widget: widget, l10n: session.languageCoordinator)
                        }
                    case .unknown:
                        EmptyView()
                    }
                }
            }

            if let todos = message.todoItems, !todos.isEmpty {
                TodoWriteCardView(items: todos, l10n: session.languageCoordinator)
            }

            if let questions = message.questions, !questions.isEmpty {
                ForEach(questions) { question in
                    AskUserQuestionCardView(
                        question: question,
                        messageSeq: message.seq,
                        threadStore: threadStore,
                        l10n: session.languageCoordinator,
                        onSubmit: { answers in onSubmitQuestion(question.id, answers) },
                        onSkip: { onSkipQuestion(question.id) }
                    )
                }
            }

            if let approvals = message.approvals, !approvals.isEmpty {
                ForEach(approvals) { approval in
                    ToolApprovalCardView(
                        approval: approval,
                        session: session,
                        threadStore: threadStore,
                        l10n: session.languageCoordinator,
                        onApprove: { remember in onApproveTool(approval.id, remember) },
                        onCancel: { onCancelTool(approval.id) },
                        onStop: { onStopTool(approval.id) }
                    )
                }
            }

            if let handoffs = message.browserHandoffs, !handoffs.isEmpty {
                let openWindowHandler = onOpenBrowserWindow ?? threadStore?.onOpenBrowserWindow
                ForEach(handoffs) { handoff in
                    BrowserHandoffCardView(
                        handoff: handoff,
                        l10n: session.languageCoordinator,
                        isSubmitting: threadStore?.inFlightHandoffIDs.contains(handoff.id) ?? false,
                        inlineError: threadStore?.handoffErrorsByID[handoff.id],
                        onOpenBrowserWindow: openWindowHandler,
                        onResume: { onResumeBrowserHandoff(handoff.id) },
                        onCancel: { onCancelBrowserHandoff(handoff.id) }
                    )
                }
            }

            if BrowserRuntimeInstallGuideCardView.shouldDisplay(for: message),
               let runtimeManager = threadStore?.browserRuntimeManager
            {
                BrowserRuntimeInstallGuideCardView(
                    runtimeManager: runtimeManager,
                    l10n: session.languageCoordinator,
                    onOpenSettings: threadStore?.onOpenBrowserSettings
                )
            }
        }
        .fairyNativeAccentGuard()
        .environment(\.locale, session.languageCoordinator.locale)
    }
}

// MARK: - 1. Native Swift Charts (`ui_chart`)

private struct ChartPoint: Identifiable {
    let id: String
    let label: String
    let seriesName: String
    let value: Double
    let color: Color
}

public struct UIChartCardView: View {
    public let chart: ChartSpecDTO
    @State private var hoveredLabel: String?

    public init(chart: ChartSpecDTO) {
        self.chart = chart
    }

    private var points: [ChartPoint] {
        var out: [ChartPoint] = []
        for (sIdx, series) in chart.series.enumerated() {
            let color = Self.color(for: series.resolvedTone, fallbackIndex: sIdx)
            for (i, val) in series.values.enumerated() {
                let label = i < chart.labels.count ? chart.labels[i] : "#\(i + 1)"
                out.append(ChartPoint(
                    id: "\(sIdx)-\(i)-\(label)",
                    label: label,
                    seriesName: series.name,
                    value: val,
                    color: color
                ))
            }
        }
        return out
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack(alignment: .firstTextBaseline) {
                VStack(alignment: .leading, spacing: 2) {
                    Text(chart.title)
                        .font(FairyTheme.Typography.body14)
                        .foregroundStyle(FairyTheme.inkPrimary)
                    if let subtitle = chart.subtitle, !subtitle.isEmpty {
                        Text(subtitle)
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.inkMuted)
                    }
                }
                Spacer(minLength: 8)
                if let hovered = hoveredLabel, let summary = tooltipSummary(for: hovered) {
                    Text(summary)
                        .font(FairyTheme.Typography.micro11)
                        .foregroundStyle(FairyTheme.inkPrimary)
                        .fairyMonospacedDigits()
                        .padding(.horizontal, 8)
                        .padding(.vertical, 3)
                        .background(FairyTheme.modalWell, in: Capsule())
                }
            }

            chartBody
                .frame(height: 196)
        }
        .padding(14)
        .background(FairyTheme.assistantBubble, in: RoundedRectangle(cornerRadius: 12, style: .continuous))
    }

    private var pieColorDomain: [String] {
        var seen = Set<String>()
        var out: [String] = []
        for pt in points where seen.insert(pt.label).inserted {
            out.append(pt.label)
        }
        return out
    }

    private var pieColorRange: [Color] {
        let domain = pieColorDomain
        let firstSeriesTone = chart.series.first?.resolvedTone
        return domain.enumerated().map { idx, _ in
            if idx == 0, let tone = firstSeriesTone {
                return Self.color(for: tone, fallbackIndex: 0)
            }
            return Self.color(for: nil, fallbackIndex: idx)
        }
    }

    private var seriesColorDomain: [String] {
        var seen = Set<String>()
        var out: [String] = []
        for s in chart.series where seen.insert(s.name).inserted {
            out.append(s.name)
        }
        return out
    }

    private var seriesColorRange: [Color] {
        var seen = Set<String>()
        var out: [Color] = []
        for (idx, s) in chart.series.enumerated() where seen.insert(s.name).inserted {
            out.append(Self.color(for: s.resolvedTone, fallbackIndex: idx))
        }
        return out
    }

    @ViewBuilder
    private var chartBody: some View {
        switch chart.chartType {
        case .pie:
            Chart(points) { pt in
                SectorMark(
                    angle: .value("Value", max(0, pt.value)),
                    innerRadius: (chart.donut == true) ? .ratio(0.56) : .ratio(0.0),
                    angularInset: 1.5
                )
                .foregroundStyle(by: .value("Label", pt.label))
            }
            .chartForegroundStyleScale(domain: pieColorDomain, range: pieColorRange)
            .chartOverlay { _ in
                if chart.donut == true, let centerVal = chart.centerValue {
                    VStack(spacing: 2) {
                        Text(centerVal)
                            .font(FairyTheme.Typography.subhead15)
                            .foregroundStyle(FairyTheme.inkPrimary)
                            .fairyMonospacedDigits()
                        if let centerLabel = chart.centerLabel {
                            Text(centerLabel)
                                .font(FairyTheme.Typography.micro11)
                                .foregroundStyle(FairyTheme.inkMuted)
                        }
                    }
                }
            }

        case .line:
            Chart(points) { pt in
                if chart.showArea == true {
                    AreaMark(
                        x: .value("Label", pt.label),
                        y: .value("Value", pt.value)
                    )
                    .foregroundStyle(pt.color.opacity(0.16))
                    .interpolationMethod(.catmullRom)
                }
                LineMark(
                    x: .value("Label", pt.label),
                    y: .value("Value", pt.value)
                )
                .foregroundStyle(by: .value("Series", pt.seriesName))
                .interpolationMethod(.catmullRom)
                .symbol(Circle())
            }
            .chartForegroundStyleScale(domain: seriesColorDomain, range: seriesColorRange)
            .chartOverlay { proxy in
                hoverOverlay(proxy: proxy)
            }

        case .bar, .unknown:
            Chart(points) { pt in
                BarMark(
                    x: .value("Label", pt.label),
                    y: .value("Value", pt.value)
                )
                .foregroundStyle(by: .value("Series", pt.seriesName))
                .cornerRadius(4)
            }
            .chartForegroundStyleScale(domain: seriesColorDomain, range: seriesColorRange)
            .chartOverlay { proxy in
                hoverOverlay(proxy: proxy)
            }
        }
    }

    private func hoverOverlay(proxy: ChartProxy) -> some View {
        GeometryReader { geo in
            Rectangle()
                .fill(.clear)
                .contentShape(Rectangle())
                .onContinuousHover { phase in
                    switch phase {
                    case .active(let location):
                        if let plotFrame = proxy.plotFrame {
                            let origin = geo[plotFrame].origin
                            let relX = location.x - origin.x
                            if let label: String = proxy.value(atX: relX) {
                                hoveredLabel = label
                            }
                        }
                    case .ended:
                        hoveredLabel = nil
                    }
                }
        }
    }

    private func tooltipSummary(for label: String) -> String? {
        let matching = points.filter { $0.label == label }
        guard !matching.isEmpty else { return nil }
        let unit = chart.unit ?? ""
        let values = matching.map { pt in
            let formatted = pt.value.rounded() == pt.value ? String(Int(pt.value)) : String(format: "%.1f", pt.value)
            return "\(pt.seriesName): \(formatted)\(unit)"
        }.joined(separator: " · ")
        return "\(label) — \(values)"
    }

    private static func color(for tone: ChartSemanticTone?, fallbackIndex: Int) -> Color {
        let palette: [Color] = [
            FairyTheme.semanticSuccess,
            FairyTheme.inkPrimary,
            FairyTheme.semanticWarning,
            Color.purple,
            Color.teal,
            FairyTheme.semanticDanger,
        ]
        guard let tone else {
            return palette[fallbackIndex % palette.count]
        }
        switch tone {
        case .emerald: return FairyTheme.semanticSuccess
        case .cobalt: return Color.indigo
        case .amber: return FairyTheme.semanticWarning
        case .violet: return Color.purple
        case .cyan: return Color.teal
        case .rose: return FairyTheme.semanticDanger
        }
    }
}

// MARK: - 2. Native Widget Card (`ui_widget`)

public struct UIWidgetCardView: View {
    public let widget: WidgetSpecDTO
    public let l10n: LanguageCoordinator

    public init(widget: WidgetSpecDTO, l10n: LanguageCoordinator) {
        self.widget = widget
        self.l10n = l10n
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            if let title = widget.title, !title.isEmpty {
                Text(title)
                    .font(FairyTheme.Typography.body14)
                    .foregroundStyle(FairyTheme.inkPrimary)
            }

            switch widget.widgetType {
            case .metrics:
                if let metrics = widget.metrics {
                    LazyVGrid(columns: [GridItem(.adaptive(minimum: 120), spacing: 8)], spacing: 8) {
                        ForEach(Array(metrics.enumerated()), id: \.offset) { _, m in
                            VStack(alignment: .leading, spacing: 4) {
                                Text(m.label)
                                    .font(FairyTheme.Typography.micro11)
                                    .foregroundStyle(FairyTheme.inkMuted)
                                Text(m.value)
                                    .font(FairyTheme.Typography.heading17)
                                    .foregroundStyle(FairyTheme.inkPrimary)
                                    .fairyMonospacedDigits()
                                if let delta = m.delta, !delta.isEmpty {
                                    Text(delta)
                                        .font(FairyTheme.Typography.micro11)
                                        .foregroundStyle(trendColor(m.trend))
                                        .fairyMonospacedDigits()
                                }
                            }
                            .padding(10)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .background(FairyTheme.modalWell, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
                        }
                    }
                }

            case .comparison:
                if let comp = widget.comparison {
                    VStack(alignment: .leading, spacing: 8) {
                        ForEach(Array(comp.options.enumerated()), id: \.offset) { _, opt in
                            VStack(alignment: .leading, spacing: 4) {
                                HStack(spacing: 6) {
                                    Text(opt.name)
                                        .font(FairyTheme.Typography.body13Medium)
                                        .foregroundStyle(FairyTheme.inkPrimary)
                                    if let badge = opt.badge, !badge.isEmpty {
                                        Text(badge)
                                            .font(FairyTheme.Typography.micro11)
                                            .foregroundStyle(FairyTheme.inkSecondary)
                                            .padding(.horizontal, 6)
                                            .padding(.vertical, 2)
                                            .background(FairyTheme.inkFillSelected, in: Capsule())
                                    }
                                    Spacer(minLength: 0)
                                }
                                ForEach(Array(comp.dimensions.enumerated()), id: \.offset) { idx, dim in
                                    let val = idx < opt.values.count ? opt.values[idx] : "-"
                                    HStack {
                                        Text(dim)
                                            .font(FairyTheme.Typography.caption12)
                                            .foregroundStyle(FairyTheme.inkMuted)
                                        Spacer(minLength: 8)
                                        Text(val)
                                            .font(FairyTheme.Typography.caption12Medium)
                                            .foregroundStyle(FairyTheme.inkPrimary)
                                    }
                                }
                            }
                            .padding(10)
                            .background(FairyTheme.modalWell, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
                        }
                    }
                }

            case .summaryCard:
                if let card = widget.summaryCard {
                    VStack(alignment: .leading, spacing: 6) {
                        Text(card.title)
                            .font(FairyTheme.Typography.body14)
                            .foregroundStyle(FairyTheme.inkPrimary)
                        if let sub = card.subtitle, !sub.isEmpty {
                            Text(sub)
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkSecondary)
                        }
                        ForEach(Array(card.bullets.enumerated()), id: \.offset) { _, bullet in
                            HStack(alignment: .top, spacing: 6) {
                                Text("•")
                                    .foregroundStyle(FairyTheme.inkMuted)
                                Text(bullet)
                                    .font(FairyTheme.Typography.body13)
                                    .foregroundStyle(FairyTheme.inkPrimary)
                            }
                        }
                    }
                }

            case .checklist:
                if let list = widget.checklist {
                    VStack(alignment: .leading, spacing: 6) {
                        ForEach(list.items) { item in
                            HStack(alignment: .top, spacing: 8) {
                                Image(systemName: item.checked == true ? "checkmark.circle.fill" : "circle")
                                    .font(.system(size: 13))
                                    .foregroundStyle(item.checked == true ? FairyTheme.semanticSuccess : FairyTheme.inkMuted)
                                Text(item.text)
                                    .font(FairyTheme.Typography.body13)
                                    .foregroundStyle(FairyTheme.inkPrimary)
                            }
                        }
                    }
                }

            case .unknown:
                EmptyView()
            }
        }
        .padding(14)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(FairyTheme.assistantBubble, in: RoundedRectangle(cornerRadius: 12, style: .continuous))
    }

    private func trendColor(_ trend: String?) -> Color {
        switch trend?.lowercased() {
        case "up", "positive": return FairyTheme.semanticSuccess
        case "down", "negative": return FairyTheme.semanticDanger
        default: return FairyTheme.inkSecondary
        }
    }
}

// MARK: - 3. Streaming Todo Progress Card (`todo_write`)

public struct TodoWriteCardView: View {
    public let items: [TodoItemDTO]
    public let l10n: LanguageCoordinator
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    public init(items: [TodoItemDTO], l10n: LanguageCoordinator) {
        self.items = items
        self.l10n = l10n
    }

    private var completedCount: Int {
        items.filter { $0.status == .completed }.count
    }

    private var progress: Double {
        guard !items.isEmpty else { return 0 }
        return Double(completedCount) / Double(items.count)
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack {
                Text(l10n.localized("chat.todo.title"))
                    .font(FairyTheme.Typography.caption12Medium)
                    .foregroundStyle(FairyTheme.inkSecondary)
                Spacer(minLength: 8)
                Text("\(completedCount)/\(items.count)")
                    .font(FairyTheme.Typography.micro11)
                    .foregroundStyle(FairyTheme.inkMuted)
                    .fairyMonospacedDigits()
            }

            GeometryReader { geo in
                ZStack(alignment: .leading) {
                    Capsule().fill(FairyTheme.hairlineSubtle)
                    Capsule()
                        .fill(FairyTheme.accentPrimary)
                        .frame(width: max(0, geo.size.width * progress))
                }
            }
            .frame(height: 4)

            VStack(alignment: .leading, spacing: 5) {
                ForEach(items) { item in
                    HStack(alignment: .center, spacing: 8) {
                        statusIcon(for: item.status)
                        Text(item.status == .inProgress ? (item.activeForm ?? item.title) : item.title)
                            .font(FairyTheme.Typography.body13)
                            .foregroundStyle(item.status == .completed ? FairyTheme.inkMuted : FairyTheme.inkPrimary)
                            .strikethrough(item.status == .completed)
                    }
                }
            }
        }
        .padding(12)
        .background(FairyTheme.assistantBubble, in: RoundedRectangle(cornerRadius: 12, style: .continuous))
        .animation(reduceMotion ? nil : .easeOut(duration: 0.20), value: progress)
        .animation(reduceMotion ? nil : .easeOut(duration: 0.20), value: items.map(\.status))
    }

    @ViewBuilder
    private func statusIcon(for status: TodoItemStatus) -> some View {
        switch status {
        case .completed:
            Image(systemName: "checkmark.circle.fill")
                .font(.system(size: 13))
                .foregroundStyle(FairyTheme.semanticSuccess)
        case .inProgress:
            Image(systemName: "circle.dashed")
                .font(.system(size: 13))
                .foregroundStyle(FairyTheme.inkPrimary)
        case .pending, .unknown:
            Image(systemName: "circle")
                .font(.system(size: 13))
                .foregroundStyle(FairyTheme.inkMuted)
        }
    }
}

// MARK: - 4. Interactive Question Card (`ask_user_question`) with 1..9 Safe Hotkeys

public struct AskUserQuestionCardView: View {
    public let question: QuestionDTO
    public let messageSeq: Int64
    public let threadStore: ThreadStore?
    public let l10n: LanguageCoordinator
    public let onSubmit: @MainActor ([ToolQuestionAnswerDTO]) -> Void
    public let onSkip: @MainActor () -> Void

    @State private var currentIndex: Int = 0
    @State private var selectedByQuestionID: [String: Set<String>] = [:]
    @State private var customTextByQuestionID: [String: String] = [:]
    @FocusState private var isCustomInputFocused: Bool
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    public init(
        question: QuestionDTO,
        messageSeq: Int64 = 0,
        threadStore: ThreadStore? = nil,
        l10n: LanguageCoordinator,
        onSubmit: @escaping @MainActor ([ToolQuestionAnswerDTO]) -> Void,
        onSkip: @escaping @MainActor () -> Void
    ) {
        self.question = question
        self.messageSeq = messageSeq
        self.threadStore = threadStore
        self.l10n = l10n
        self.onSubmit = onSubmit
        self.onSkip = onSkip
    }

    private var isSubmitting: Bool {
        threadStore?.inFlightQuestionIDs.contains(question.id) ?? false
    }

    private var activeItem: ToolQuestionItemDTO? {
        guard currentIndex < question.questions.count else { return nil }
        return question.questions[currentIndex]
    }

    private var hasValidAnswerForActiveItem: Bool {
        guard let item = activeItem else { return false }
        let hasSelected = !(selectedByQuestionID[item.id]?.isEmpty ?? true)
        let hasCustom = !(customTextByQuestionID[item.id]?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ?? true)
        return hasSelected || hasCustom
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            if question.status != .pending {
                resolvedStateView
            } else if let item = activeItem {
                Text(item.prompt)
                    .font(FairyTheme.Typography.body14)
                    .foregroundStyle(FairyTheme.inkPrimary)

                VStack(alignment: .leading, spacing: 6) {
                    ForEach(Array(item.options.enumerated()), id: \.element.id) { idx, option in
                        let isSelected = selectedByQuestionID[item.id]?.contains(option.id) ?? false
                        Button {
                            toggleOption(option.id, in: item)
                        } label: {
                            HStack(spacing: 8) {
                                Text("\(idx + 1)")
                                    .font(FairyTheme.Typography.micro11)
                                    .foregroundStyle(FairyTheme.inkMuted)
                                    .fairyMonospacedDigits()
                                    .frame(width: 18, height: 18)
                                    .background(FairyTheme.modalWell, in: RoundedRectangle(cornerRadius: 4, style: .continuous))

                                VStack(alignment: .leading, spacing: 2) {
                                    Text(option.label)
                                        .font(FairyTheme.Typography.body13Medium)
                                        .foregroundStyle(FairyTheme.inkPrimary)
                                    if let desc = option.description, !desc.isEmpty {
                                        Text(desc)
                                            .font(FairyTheme.Typography.caption12)
                                            .foregroundStyle(FairyTheme.inkMuted)
                                    }
                                }
                                Spacer(minLength: 4)
                                Image(systemName: isSelected ? "checkmark.circle.fill" : "circle")
                                    .font(.system(size: 14))
                                    .foregroundStyle(isSelected ? FairyTheme.accentPrimary : FairyTheme.inkMuted)
                            }
                            .padding(.horizontal, 10)
                            .padding(.vertical, 8)
                            .background(
                                isSelected ? FairyTheme.inkFillSelected : FairyTheme.surfaceElevated,
                                in: RoundedRectangle(cornerRadius: 8, style: .continuous)
                            )
                        }
                        .buttonStyle(.plain)
                        .disabled(isSubmitting)
                        .opacity(isSubmitting ? 0.65 : 1.0)
                    }
                }

                TextField(
                    l10n.localized("chat.question.other_placeholder"),
                    text: Binding(
                        get: { customTextByQuestionID[item.id] ?? "" },
                        set: { customTextByQuestionID[item.id] = $0 }
                    )
                )
                .textFieldStyle(.roundedBorder)
                .font(FairyTheme.Typography.body13)
                .focused($isCustomInputFocused)
                .disabled(isSubmitting)

                HStack(spacing: 8) {
                    Text(l10n.localized("chat.question.or_reply_in_chat"))
                        .font(FairyTheme.Typography.micro11)
                        .foregroundStyle(FairyTheme.inkMuted)
                        .lineLimit(1)
                        .frame(minWidth: 0, alignment: .leading)

                    Spacer(minLength: 4)

                    Button(l10n.localized("chat.question.skip"), action: handleSkip)
                        .buttonStyle(.bordered)
                        .controlSize(.small)
                        .disabled(isSubmitting)

                    Button(action: handleAdvanceOrSubmit) {
                        Text(primaryActionLabel)
                            .fairyProminentButtonLabel()
                    }
                    .buttonStyle(.borderedProminent)
                    .controlSize(.small)
                    .tint((hasValidAnswerForActiveItem && !isSubmitting) ? FairyTheme.accentPrimary : FairyTheme.disabledButtonBackground)
                    .disabled(!hasValidAnswerForActiveItem || isSubmitting)
                }
            }
        }
        .padding(14)
        .background(FairyTheme.assistantBubble, in: RoundedRectangle(cornerRadius: 12, style: .continuous))
        .animation(reduceMotion ? nil : .easeOut(duration: 0.20), value: question.status)
        .animation(reduceMotion ? nil : .easeOut(duration: 0.20), value: currentIndex)
        .animation(reduceMotion ? nil : .easeOut(duration: 0.16), value: selectedByQuestionID)
        .background(
            QuestionSafeHotkeyMonitor(
                isEnabled: question.status == .pending && !isSubmitting,
                messageSeq: messageSeq,
                timestamp: question.createdAt,
                onDigit: handleDigitHotkey,
                onEscape: handleSkip
            )
        )
    }

    private var primaryActionLabel: String {
        if currentIndex + 1 < question.questions.count {
            return l10n.localized(
                "chat.question.next_step",
                args: [
                    "current": String(currentIndex + 1),
                    "total": String(question.questions.count),
                ]
            )
        }
        return l10n.localized("chat.question.submit")
    }

    private var resolvedStateView: some View {
        HStack(spacing: 6) {
            Image(systemName: question.status == .canceled ? "xmark.circle" : "checkmark.circle.fill")
                .foregroundStyle(question.status == .canceled ? FairyTheme.inkMuted : FairyTheme.semanticSuccess)
            Text(
                question.status == .canceled
                    ? l10n.localized("chat.question.status_skipped")
                    : l10n.localized("chat.question.status_answered")
            )
            .font(FairyTheme.Typography.caption12Medium)
            .foregroundStyle(FairyTheme.inkSecondary)
        }
    }

    private func toggleOption(_ optionID: String, in item: ToolQuestionItemDTO) {
        var current = selectedByQuestionID[item.id] ?? []
        if item.multiSelect == true {
            if current.contains(optionID) {
                current.remove(optionID)
            } else {
                current.insert(optionID)
            }
        } else {
            current = [optionID]
        }
        selectedByQuestionID[item.id] = current
    }

    private func handleDigitHotkey(_ digit: Int) {
        guard !isSubmitting, let item = activeItem else { return }
        let idx = digit - 1
        guard idx >= 0 && idx < item.options.count else { return }
        toggleOption(item.options[idx].id, in: item)
    }

    private func handleSkip() {
        guard !isSubmitting else { return }
        onSkip()
    }

    private func handleAdvanceOrSubmit() {
        guard !isSubmitting, hasValidAnswerForActiveItem else { return }
        if currentIndex + 1 < question.questions.count {
            currentIndex += 1
            return
        }
        let answers: [ToolQuestionAnswerDTO] = question.questions.map { item in
            let ids = Array(selectedByQuestionID[item.id] ?? [])
            let other = customTextByQuestionID[item.id]?.trimmingCharacters(in: .whitespacesAndNewlines)
            return ToolQuestionAnswerDTO(
                questionID: item.id,
                selectedOptionIDs: ids.isEmpty ? nil : ids,
                otherText: (other?.isEmpty == false) ? other : nil
            )
        }
        onSubmit(answers)
    }
}

/// Ensures only the latest active pending `AskUserQuestionCardView` in a window handles quick keys,
/// ordered by message `seq` / `timestamp` (with later registration as tiebreaker) so historical
/// `before_seq` mounts never steal hotkeys from the bottom latest pending card.
@MainActor
public final class ActiveQuestionHotkeyRegistry {
    public static let shared = ActiveQuestionHotkeyRegistry()

    private struct Entry {
        let token: UUID
        weak var window: NSWindow?
        let messageSeq: Int64
        let timestamp: Date
        let registrationOrder: UInt64
    }

    private var entries: [Entry] = []
    private var nextRegistrationOrder: UInt64 = 0

    public func register(
        token: UUID,
        window: NSWindow?,
        messageSeq: Int64 = 0,
        timestamp: Date = .distantPast
    ) {
        entries.removeAll { $0.token == token || $0.window == nil }
        nextRegistrationOrder &+= 1
        entries.append(
            Entry(
                token: token,
                window: window,
                messageSeq: messageSeq,
                timestamp: timestamp,
                registrationOrder: nextRegistrationOrder
            )
        )
    }

    public func unregister(token: UUID) {
        entries.removeAll { $0.token == token }
    }

    public func isActiveOwner(token: UUID, in window: NSWindow) -> Bool {
        entries.removeAll { $0.window == nil }
        let owner = entries
            .filter { $0.window === window }
            .max { lhs, rhs in
                let lhsKey = (
                    lhs.messageSeq == 0 ? Int64.max : lhs.messageSeq,
                    lhs.timestamp,
                    lhs.registrationOrder
                )
                let rhsKey = (
                    rhs.messageSeq == 0 ? Int64.max : rhs.messageSeq,
                    rhs.timestamp,
                    rhs.registrationOrder
                )
                return lhsKey < rhsKey
            }
        return owner?.token == token
    }

    public func resetForTesting() {
        entries.removeAll()
        nextRegistrationOrder = 0
    }
}

/// Pure, testable guard evaluating whether `1..9` / `Esc` quick hotkeys may be intercepted
/// by an `AskUserQuestionCardView` without hijacking modal sheets, background windows,
/// hidden views, text editors, or active CJK IME compositions.
@MainActor
public enum QuestionHotkeyGuard {
    public static func shouldIntercept(
        modifierFlags: NSEvent.ModifierFlags,
        hostWindow: NSWindow?,
        keyWindow: NSWindow?,
        modalWindow: NSWindow?,
        isActiveCardOwner: Bool,
        isHostHidden: Bool = false
    ) -> Bool {
        guard !isHostHidden else {
            return false
        }
        guard modifierFlags.intersection([.command, .control, .option]).isEmpty else {
            return false
        }
        guard modalWindow == nil else {
            return false
        }
        guard let hostWindow, let keyWindow, hostWindow === keyWindow else {
            return false
        }
        guard hostWindow.attachedSheet == nil else {
            return false
        }
        guard isActiveCardOwner else {
            return false
        }
        if let responder = keyWindow.firstResponder {
            if responder is NSTextView || responder is NSTextField || responder is NSText {
                return false
            }
            if let textInput = responder as? NSTextInputClient, textInput.hasMarkedText() {
                return false
            }
        }
        return true
    }
}

/// Safe local keyDown monitor for `ask_user_question` (`1..9` & `Esc`).
/// Strictly fires ONLY when:
/// - Host view is visible (`!isHiddenOrHasHiddenAncestor`)
/// - Host view's window is the active `NSApp.keyWindow`
/// - `NSApp.modalWindow == nil` and no modal sheet is attached
/// - First responder is NOT an `NSTextView` / `NSTextField` / `NSText`
/// - First responder has NO active IME marked text (`!hasMarkedText()`)
/// - This card is the sole active/latest pending question card in the key window.
private final class QuestionHotkeyHostView: NSView {
    var onWindowChanged: ((NSWindow?) -> Void)?

    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        onWindowChanged?(window)
    }
}

private struct QuestionSafeHotkeyMonitor: NSViewRepresentable {
    let isEnabled: Bool
    let messageSeq: Int64
    let timestamp: Date
    let onDigit: @MainActor (Int) -> Void
    let onEscape: @MainActor () -> Void

    func makeCoordinator() -> Coordinator {
        Coordinator()
    }

    func makeNSView(context: Context) -> NSView {
        let view = QuestionHotkeyHostView()
        context.coordinator.hostView = view
        view.onWindowChanged = { [weak coordinator = context.coordinator] window in
            coordinator?.handleWindowChanged(window)
        }
        context.coordinator.update(
            isEnabled: isEnabled,
            messageSeq: messageSeq,
            timestamp: timestamp,
            onDigit: onDigit,
            onEscape: onEscape
        )
        return view
    }

    func updateNSView(_ nsView: NSView, context: Context) {
        context.coordinator.hostView = nsView
        context.coordinator.update(
            isEnabled: isEnabled,
            messageSeq: messageSeq,
            timestamp: timestamp,
            onDigit: onDigit,
            onEscape: onEscape
        )
    }

    static func dismantleNSView(_ nsView: NSView, coordinator: Coordinator) {
        coordinator.teardown()
    }

    @MainActor
    final class Coordinator {
        weak var hostView: NSView?
        private let ownershipToken = UUID()
        private var isEnabled: Bool = false
        private var messageSeq: Int64 = 0
        private var timestamp: Date = .distantPast
        private var monitor: Any?
        private var onDigit: (@MainActor (Int) -> Void)?
        private var onEscape: (@MainActor () -> Void)?

        func handleWindowChanged(_ window: NSWindow?) {
            guard isEnabled else { return }
            if let window {
                ActiveQuestionHotkeyRegistry.shared.register(
                    token: ownershipToken,
                    window: window,
                    messageSeq: messageSeq,
                    timestamp: timestamp
                )
            } else {
                ActiveQuestionHotkeyRegistry.shared.unregister(token: ownershipToken)
            }
        }

        func update(
            isEnabled: Bool,
            messageSeq: Int64,
            timestamp: Date,
            onDigit: @escaping @MainActor (Int) -> Void,
            onEscape: @escaping @MainActor () -> Void
        ) {
            self.isEnabled = isEnabled
            self.messageSeq = messageSeq
            self.timestamp = timestamp
            self.onDigit = onDigit
            self.onEscape = onEscape
            if isEnabled {
                if let window = hostView?.window {
                    ActiveQuestionHotkeyRegistry.shared.register(
                        token: ownershipToken,
                        window: window,
                        messageSeq: messageSeq,
                        timestamp: timestamp
                    )
                }
                installIfNeeded()
            } else {
                teardown()
            }
        }

        private func installIfNeeded() {
            guard monitor == nil else { return }
            monitor = NSEvent.addLocalMonitorForEvents(matching: .keyDown) { [weak self] event in
                guard let self, let hostView = self.hostView else { return event }
                let hostWindow = hostView.window
                let isOwner = hostWindow.map {
                    ActiveQuestionHotkeyRegistry.shared.isActiveOwner(token: self.ownershipToken, in: $0)
                } ?? false
                guard QuestionHotkeyGuard.shouldIntercept(
                    modifierFlags: event.modifierFlags,
                    hostWindow: hostWindow,
                    keyWindow: NSApp.keyWindow,
                    modalWindow: NSApp.modalWindow,
                    isActiveCardOwner: isOwner,
                    isHostHidden: hostView.isHiddenOrHasHiddenAncestor
                ) else {
                    return event
                }
                if event.keyCode == 53 { // Escape
                    self.onEscape?()
                    return nil
                }
                if let chars = event.charactersIgnoringModifiers,
                   chars.count == 1,
                   let digit = Int(chars),
                   (1...9).contains(digit) {
                    self.onDigit?(digit)
                    return nil
                }
                return event
            }
        }

        func teardown() {
            ActiveQuestionHotkeyRegistry.shared.unregister(token: ownershipToken)
            if let monitor {
                NSEvent.removeMonitor(monitor)
                self.monitor = nil
            }
        }
    }
}

// MARK: - 5. Tool Approval Card (`approval_required`)

public struct ToolApprovalCardView: View {
    public let approval: ToolApprovalDTO
    public let session: AppSessionController?
    public let threadStore: ThreadStore?
    public let l10n: LanguageCoordinator
    public let onApprove: (Bool) -> Void
    public let onCancel: () -> Void
    public let onStop: () -> Void

    @State private var rememberForTurn: Bool = false
    @State private var expandedFieldIndices: Set<Int> = []
    @State private var connectorIconImage: NSImage?
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    public init(
        approval: ToolApprovalDTO,
        session: AppSessionController? = nil,
        threadStore: ThreadStore? = nil,
        l10n: LanguageCoordinator,
        onApprove: @escaping (Bool) -> Void,
        onCancel: @escaping () -> Void,
        onStop: @escaping () -> Void
    ) {
        self.approval = approval
        self.session = session
        self.threadStore = threadStore
        self.l10n = l10n
        self.onApprove = onApprove
        self.onCancel = onCancel
        self.onStop = onStop
    }

    private var isSubmittingDecision: Bool {
        threadStore?.inFlightApprovalIDs.contains(approval.id) ?? false
    }

    private var localeCode: String {
        l10n.resolvedBundleCode
    }

    private var isDestructive: Bool {
        approval.riskLevel == .destructive
    }

    private var isEmailApproval: Bool {
        approval.sourceKey.trimmingCharacters(in: .whitespacesAndNewlines).lowercased().hasPrefix("email:")
            || approval.toolName.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() == "email_send"
    }

    private var isBrowserUploadApproval: Bool {
        approval.toolName.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() == "browser_upload_file"
    }

    private var isTaintedByWeb: Bool {
        approval.isTaintedByWeb == true
    }

    private var canRememberForTurn: Bool {
        !isDestructive && !isTaintedByWeb && !isBrowserUploadApproval && (approval.allowRememberForTurn == true)
    }

    public var body: some View {
        Group {
            if approval.status.isTerminal {
                terminalReceiptRow
            } else {
                activeApprovalCard
            }
        }
        .onChange(of: approval.id) { _, _ in
            rememberForTurn = false
            expandedFieldIndices.removeAll()
        }
    }

    /// Returns the display text for a `humanFields` item. Email approvals bypass `ToolApprovalFieldFormatter`
    /// so bracketed subjects like `[URGENT] Q3 Review` or `{template}` are rendered verbatim without JSON mangling.
    public static func displayFieldValue(
        for field: ToolApprovalFieldDTO,
        isEmailApproval: Bool,
        locale: String
    ) -> String {
        if isEmailApproval {
            return field.value
        }
        return ToolApprovalFieldFormatter.formatValue(field.value, locale: locale)
    }

    private static func isSubjectField(_ label: String) -> Bool {
        FairyToolLocalizer.fieldLabel(for: label, locale: "en").lowercased() == "subject"
    }

    private static func isAttachmentsField(_ label: String) -> Bool {
        let lower = FairyToolLocalizer.fieldLabel(for: label, locale: "en").lowercased()
        return lower == "attachments" || lower == "files"
    }

    /// Frameless compact terminal receipt (V4.3): no card background/border, zero retry button on failed.
    /// Failed receipts wrap their detailed reason onto a second line so SMTP/tool errors never truncate.
    private var terminalReceiptRow: some View {
        VStack(alignment: .leading, spacing: 3) {
            HStack(spacing: 6) {
                Image(systemName: terminalReceiptIconName)
                    .font(.system(size: 12, weight: .medium))
                    .foregroundStyle(terminalReceiptIconColor)

                Text(terminalReceiptText)
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(approval.status == .failed ? FairyTheme.semanticDanger : FairyTheme.inkMuted)
                    .lineLimit(1)
                    .truncationMode(.tail)

                Spacer(minLength: 4)

                if approval.status != .succeeded {
                    statusBadge
                }
            }

            if let detail = Self.terminalReceiptDetail(for: approval, locale: localeCode) {
                Text(detail)
                    .font(FairyTheme.Typography.micro11)
                    .foregroundStyle(approval.status == .failed ? FairyTheme.semanticDanger : FairyTheme.semanticWarning)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(.leading, 18)
            }
        }
        .padding(.vertical, 3)
        .padding(.horizontal, 2)
    }

    private var terminalReceiptIconName: String {
        if isEmailApproval {
            return "envelope"
        }
        switch approval.status {
        case .succeeded: return "checkmark.circle.fill"
        case .failed: return "xmark.circle.fill"
        case .expired: return "clock.badge.exclamationmark"
        case .canceled, .stopped: return "slash.circle"
        case .unknown: return "questionmark.circle"
        default: return "circle"
        }
    }

    private var terminalReceiptIconColor: Color {
        switch approval.status {
        case .succeeded: return FairyTheme.semanticSuccess
        case .failed: return FairyTheme.semanticDanger
        default: return FairyTheme.inkMuted
        }
    }

    private var terminalReceiptText: String {
        let baseTitle = FairyToolLocalizer.title(for: approval, locale: localeCode)
        if approval.status == .succeeded,
           let summary = approval.resultSummary?.trimmingCharacters(in: .whitespacesAndNewlines),
           !summary.isEmpty,
           !(localeCode == "en" && FairyL10n.containsHan(summary)) {
            return summary
        }
        return baseTitle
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

    private var activeApprovalCard: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack(spacing: 8) {
                connectorIconView
                VStack(alignment: .leading, spacing: 2) {
                    Text(FairyToolLocalizer.title(for: approval, locale: localeCode))
                        .font(FairyTheme.Typography.body14)
                        .foregroundStyle(FairyTheme.inkPrimary)
                    Text(FairyToolLocalizer.sourceBadge(for: approval, locale: localeCode))
                        .font(FairyTheme.Typography.micro11)
                        .foregroundStyle(FairyTheme.inkMuted)
                }
                Spacer(minLength: 8)
                if approval.status != .executing {
                    statusBadge
                }
            }

            if isTaintedByWeb {
                taintGuardWarningBanner
            }

            if !approval.humanFields.isEmpty {
                VStack(alignment: .leading, spacing: 6) {
                    ForEach(Array(approval.humanFields.enumerated()), id: \.offset) { idx, field in
                        let isExpandableField = field.expandable == true
                        let isFieldExpanded = expandedFieldIndices.contains(idx)
                        let formattedValue = Self.displayFieldValue(
                            for: field,
                            isEmailApproval: isEmailApproval,
                            locale: localeCode
                        )
                        let needsToggle = isExpandableField && FairyToolLocalizer.shouldShowExpandToggle(for: formattedValue)
                        let isSubject = Self.isSubjectField(field.label)
                        let isAttachments = Self.isAttachmentsField(field.label)
                        HStack(alignment: .top, spacing: 8) {
                            Text(ToolApprovalFieldFormatter.formatLabel(field.label, locale: localeCode))
                                .font(FairyTheme.Typography.caption12Medium)
                                .foregroundStyle(FairyTheme.inkMuted)
                                .frame(maxWidth: 120, alignment: .leading)
                            VStack(alignment: .leading, spacing: 4) {
                                HStack(alignment: .firstTextBaseline, spacing: 5) {
                                    if isAttachments {
                                        Image(systemName: "paperclip")
                                            .font(.system(size: 11, weight: .medium))
                                            .foregroundStyle(FairyTheme.inkMuted)
                                    }
                                    Text(formattedValue)
                                        .font(isSubject ? FairyTheme.Typography.caption12Medium : FairyTheme.Typography.caption12)
                                        .foregroundStyle(FairyTheme.inkPrimary)
                                        .lineLimit(isExpandableField ? (isFieldExpanded ? nil : 5) : nil)
                                        .textSelection(.enabled)
                                        .frame(maxWidth: .infinity, alignment: .leading)
                                }
                                if needsToggle {
                                    Button(
                                        l10n.localized(isFieldExpanded ? "chat.approval.show_less" : "chat.approval.show_more")
                                    ) {
                                        if isFieldExpanded {
                                            expandedFieldIndices.remove(idx)
                                        } else {
                                            expandedFieldIndices.insert(idx)
                                        }
                                    }
                                    .buttonStyle(.plain)
                                    .font(FairyTheme.Typography.caption12Medium)
                                    .foregroundStyle(FairyTheme.inkSecondary)
                                }
                            }
                            .frame(maxWidth: .infinity, alignment: .leading)
                        }
                    }
                }
                .padding(10)
                .background(FairyTheme.modalWell, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
            }

            if let diff = approval.diffPreview, !diff.isEmpty {
                ScrollView(.horizontal, showsIndicators: true) {
                    VStack(alignment: .leading, spacing: 1) {
                        ForEach(Array(diff.split(separator: "\n", omittingEmptySubsequences: false).enumerated()), id: \.offset) { _, line in
                            let str = String(line)
                            Text(str)
                                .font(FairyTheme.Typography.codeMono)
                                .foregroundStyle(diffLineForeground(str))
                                .frame(maxWidth: .infinity, alignment: .leading)
                                .padding(.horizontal, 6)
                                .padding(.vertical, 1)
                                .background(diffLineBackground(str))
                        }
                    }
                    .padding(.vertical, 6)
                }
                .frame(maxHeight: 160)
                .background(FairyTheme.codeBlockBg, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
            }

            if approval.status == .pending {
                // L3 destructive approvals, web-tainted approvals, and non-rememberable tools strictly hide "Allow similar this turn".
                if canRememberForTurn {
                    Toggle(isOn: $rememberForTurn) {
                        Text(l10n.localized("chat.approval.allow_similar_turn"))
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.inkSecondary)
                    }
                    .toggleStyle(.checkbox)
                }

                HStack(spacing: 8) {
                    Spacer(minLength: 0)

                    Button(l10n.localized("chat.approval.reject")) {
                        guard !isSubmittingDecision else { return }
                        onCancel()
                    }
                    .buttonStyle(.bordered)
                    .controlSize(.small)
                    .disabled(isSubmittingDecision)

                    Button {
                        guard !isSubmittingDecision else { return }
                        onApprove(canRememberForTurn && rememberForTurn)
                    } label: {
                        Text(FairyToolLocalizer.confirmButtonTitle(for: approval, locale: localeCode))
                            .fairyProminentButtonLabel(isDestructive: isDestructive)
                    }
                    .buttonStyle(.borderedProminent)
                    .controlSize(.small)
                    .tint(
                        isSubmittingDecision
                            ? FairyTheme.disabledButtonBackground
                            : (isDestructive ? FairyTheme.destructiveButtonFill : FairyTheme.accentPrimary)
                    )
                    .disabled(isSubmittingDecision)
                }
            } else if approval.status == .executing {
                HStack {
                    ProgressView()
                        .controlSize(.small)
                    Text(l10n.localized(isEmailApproval ? "chat.approval.sending" : "chat.approval.executing"))
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkSecondary)
                    Spacer()
                    if approval.executionTarget == "client" {
                        Button(role: .destructive) {
                            guard !isSubmittingDecision else { return }
                            onStop()
                        } label: {
                            Text(l10n.localized("chat.approval.stop"))
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.small)
                        .disabled(isSubmittingDecision)
                    }
                }
            }
        }
        .padding(14)
        .background(FairyTheme.assistantBubble, in: RoundedRectangle(cornerRadius: 12, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: 1)
        )
        .animation(reduceMotion ? nil : .easeOut(duration: 0.20), value: approval.status)
        .task(id: approval.resolvedConnectorIconURL) {
            await loadAuthenticatedConnectorIcon()
        }
    }

    @ViewBuilder
    private var connectorIconView: some View {
        if let image = connectorIconImage {
            Image(nsImage: image)
                .resizable()
                .scaledToFill()
                .frame(width: 18, height: 18)
                .clipShape(RoundedRectangle(cornerRadius: 5, style: .continuous))
        } else {
            fallbackConnectorGlyph
        }
    }

    private func loadAuthenticatedConnectorIcon() async {
        guard let iconPath = approval.resolvedConnectorIconURL,
              !iconPath.isEmpty,
              let client = try? session?.activeAPIClient() else {
            connectorIconImage = nil
            return
        }
        do {
            let payload = try await client.fetchConnectorIcon(urlPath: iconPath)
            guard !payload.data.isEmpty, let image = NSImage(data: payload.data) else {
                connectorIconImage = nil
                return
            }
            connectorIconImage = image
        } catch {
            connectorIconImage = nil
        }
    }

    public static func fallbackIconSymbolName(for approval: ToolApprovalDTO) -> String {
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
        if approval.riskLevel == .destructive {
            return "exclamationmark.triangle"
        }
        return "terminal"
    }

    private var fallbackConnectorGlyph: some View {
        let symbolName = Self.fallbackIconSymbolName(for: approval)
        return RoundedRectangle(cornerRadius: 5, style: .continuous)
            .fill(FairyTheme.modalWell)
            .frame(width: 18, height: 18)
            .overlay(
                Image(systemName: symbolName)
                    .font(.system(size: 10, weight: .semibold))
                    .foregroundStyle(isDestructive ? FairyTheme.semanticDanger : FairyTheme.inkSecondary)
            )
    }

    private var taintGuardWarningBanner: some View {
        let originsText = approval.taintedOrigins
            .map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }
            .filter { !$0.isEmpty }
            .joined(separator: ", ")

        return HStack(alignment: .top, spacing: 8) {
            Image(systemName: "exclamationmark.triangle.fill")
                .font(.system(size: 12, weight: .semibold))
                .foregroundStyle(FairyTheme.semanticWarning)
                .padding(.top, 1)

            VStack(alignment: .leading, spacing: 2) {
                Text(l10n.localized("tool.approval.tainted_warning"))
                    .font(FairyTheme.Typography.caption12Medium)
                    .foregroundStyle(FairyTheme.semanticWarning)
                    .fixedSize(horizontal: false, vertical: true)
                if !originsText.isEmpty {
                    Text(l10n.localized("tool.approval.tainted_sources", args: ["origins": originsText]))
                        .font(FairyTheme.Typography.micro11)
                        .foregroundStyle(FairyTheme.inkSecondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 8)
        .background(FairyTheme.semanticWarningSoft, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 8, style: .continuous)
                .strokeBorder(FairyTheme.semanticWarning.opacity(0.32), lineWidth: 1)
        )
    }

    @ViewBuilder
    private var statusBadge: some View {
        switch approval.status {
        case .pending:
            EmptyView()
        case .executing:
            Text(l10n.localized(isEmailApproval ? "chat.approval.sending" : "chat.approval.executing"))
                .font(FairyTheme.Typography.micro11)
                .foregroundStyle(FairyTheme.semanticWarning)
        case .succeeded:
            Text(l10n.localized("chat.approval.status_succeeded"))
                .font(FairyTheme.Typography.micro11)
                .foregroundStyle(FairyTheme.semanticSuccess)
        case .failed:
            Text(l10n.localized("chat.approval.status_failed"))
                .font(FairyTheme.Typography.micro11)
                .foregroundStyle(FairyTheme.semanticDanger)
        case .expired:
            Text(l10n.localized("chat.approval.status_expired"))
                .font(FairyTheme.Typography.micro11)
                .foregroundStyle(FairyTheme.inkMuted)
        case .stopped:
            Text(l10n.localized("chat.approval.status_stopped"))
                .font(FairyTheme.Typography.micro11)
                .foregroundStyle(FairyTheme.inkMuted)
        case .canceled:
            Text(l10n.localized("chat.approval.status_canceled"))
                .font(FairyTheme.Typography.micro11)
                .foregroundStyle(FairyTheme.inkMuted)
        case .unknown:
            Text(l10n.localized("chat.approval.status_unknown"))
                .font(FairyTheme.Typography.micro11)
                .foregroundStyle(FairyTheme.inkMuted)
        }
    }

    private func diffLineForeground(_ line: String) -> Color {
        if line.hasPrefix("+") && !line.hasPrefix("+++") {
            return FairyTheme.semanticSuccess
        }
        if line.hasPrefix("-") && !line.hasPrefix("---") {
            return FairyTheme.semanticDanger
        }
        if line.hasPrefix("@@") {
            return FairyTheme.inkSecondary
        }
        return FairyTheme.inkPrimary
    }

    private func diffLineBackground(_ line: String) -> Color {
        if line.hasPrefix("+") && !line.hasPrefix("+++") {
            return FairyTheme.semanticSuccessSoft
        }
        if line.hasPrefix("-") && !line.hasPrefix("---") {
            return FairyTheme.semanticDangerSoft
        }
        return Color.clear
    }
}
