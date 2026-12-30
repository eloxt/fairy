import AppKit
import Charts
import FairyCore
import SwiftUI

/// V2.16 centered frameless system event line (`12pt` clock icon + localized event description).
public struct SystemEventRowSwiftUIView: View {
    public let text: String

    public init(text: String) {
        self.text = text
    }

    public var body: some View {
        HStack(spacing: 6) {
            Spacer(minLength: 0)
            Image(systemName: "clock")
                .font(.system(size: 11, weight: .medium))
                .foregroundStyle(FairyTheme.inkMuted)
                .frame(width: 12, height: 12)
            Text(text)
                .font(FairyTheme.Typography.caption12)
                .foregroundStyle(FairyTheme.inkMuted)
                .lineLimit(2)
                .multilineTextAlignment(.center)
            Spacer(minLength: 0)
        }
        .padding(.vertical, 4)
    }
}

/// Composite SwiftUI leaf view hosted inside `NSHostingView` for rich message attachments/cards.
public struct MessageRichCardsStackView: View {
    public let session: AppSessionController
    public let message: MessageDTO
    public let onSubmitQuestion: (String, [ToolQuestionAnswerDTO]) -> Void
    public let onSkipQuestion: (String) -> Void
    public let onApproveTool: (String, Bool) -> Void
    public let onCancelTool: (String) -> Void
    public let onStopTool: (String) -> Void

    public init(
        session: AppSessionController,
        message: MessageDTO,
        onSubmitQuestion: @escaping (String, [ToolQuestionAnswerDTO]) -> Void,
        onSkipQuestion: @escaping (String) -> Void,
        onApproveTool: @escaping (String, Bool) -> Void,
        onCancelTool: @escaping (String) -> Void,
        onStopTool: @escaping (String) -> Void
    ) {
        self.session = session
        self.message = message
        self.onSubmitQuestion = onSubmitQuestion
        self.onSkipQuestion = onSkipQuestion
        self.onApproveTool = onApproveTool
        self.onCancelTool = onCancelTool
        self.onStopTool = onStopTool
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
                        l10n: session.languageCoordinator,
                        onApprove: { remember in onApproveTool(approval.id, remember) },
                        onCancel: { onCancelTool(approval.id) },
                        onStop: { onStopTool(approval.id) }
                    )
                }
            }
        }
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
        .background(FairyTheme.surfaceElevated, in: RoundedRectangle(cornerRadius: 12, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
        )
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
        .background(FairyTheme.surfaceElevated, in: RoundedRectangle(cornerRadius: 12, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
        )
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
        .background(FairyTheme.surfaceElevated, in: RoundedRectangle(cornerRadius: 12, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
        )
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
    public let l10n: LanguageCoordinator
    public let onSubmit: @MainActor ([ToolQuestionAnswerDTO]) -> Void
    public let onSkip: @MainActor () -> Void

    @State private var currentIndex: Int = 0
    @State private var selectedByQuestionID: [String: Set<String>] = [:]
    @State private var customTextByQuestionID: [String: String] = [:]
    @FocusState private var isCustomInputFocused: Bool

    public init(
        question: QuestionDTO,
        l10n: LanguageCoordinator,
        onSubmit: @escaping @MainActor ([ToolQuestionAnswerDTO]) -> Void,
        onSkip: @escaping @MainActor () -> Void
    ) {
        self.question = question
        self.l10n = l10n
        self.onSubmit = onSubmit
        self.onSkip = onSkip
    }

    private var activeItem: ToolQuestionItemDTO? {
        guard currentIndex < question.questions.count else { return nil }
        return question.questions[currentIndex]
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
                                isSelected ? FairyTheme.inkFillSelected : FairyTheme.surfaceCanvas,
                                in: RoundedRectangle(cornerRadius: 8, style: .continuous)
                            )
                            .overlay(
                                RoundedRectangle(cornerRadius: 8, style: .continuous)
                                    .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
                            )
                        }
                        .buttonStyle(.plain)
                    }
                }

                TextField(
                    l10n.localized("chat.question.other_placeholder"),
                    text: Binding(
                        get: { customTextByQuestionID[item.id] ?? "" },
                        set: { customTextByQuestionID[item.id] = $0 }
                    )
                )
                .textFieldStyle(.plain)
                .font(FairyTheme.Typography.body13)
                .foregroundStyle(FairyTheme.inkPrimary)
                .padding(.horizontal, 10)
                .frame(height: 30)
                .background(FairyTheme.surfaceCanvas, in: RoundedRectangle(cornerRadius: 7, style: .continuous))
                .overlay(
                    RoundedRectangle(cornerRadius: 7, style: .continuous)
                        .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
                )
                .fairyFocusRing(isFocused: isCustomInputFocused, cornerRadius: 7)
                .focused($isCustomInputFocused)

                HStack(spacing: 8) {
                    Text(l10n.localized("chat.question.or_reply_in_chat"))
                        .font(FairyTheme.Typography.micro11)
                        .foregroundStyle(FairyTheme.inkMuted)
                        .lineLimit(1)
                        .frame(minWidth: 0, alignment: .leading)

                    Spacer(minLength: 4)

                    Button(action: onSkip) {
                        Text(l10n.localized("chat.question.skip"))
                            .font(FairyTheme.Typography.caption12Medium)
                            .foregroundStyle(FairyTheme.inkSecondary)
                            .padding(.horizontal, 10)
                            .frame(minWidth: 0)
                            .frame(height: 26)
                            .background(FairyTheme.modalWell, in: RoundedRectangle(cornerRadius: 6, style: .continuous))
                    }
                    .buttonStyle(.plain)

                    Button(action: handleAdvanceOrSubmit) {
                        Text(primaryActionLabel)
                            .font(FairyTheme.Typography.caption12Medium)
                            .foregroundStyle(FairyTheme.accentText)
                            .padding(.horizontal, 12)
                            .frame(minWidth: 0)
                            .frame(height: 26)
                            .background(FairyTheme.accentPrimary, in: RoundedRectangle(cornerRadius: 6, style: .continuous))
                    }
                    .buttonStyle(.plain)
                }
            }
        }
        .padding(14)
        .background(FairyTheme.surfaceElevated, in: RoundedRectangle(cornerRadius: 12, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
        )
        .background(
            QuestionSafeHotkeyMonitor(
                isEnabled: question.status == .pending,
                onDigit: handleDigitHotkey,
                onEscape: onSkip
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
        guard let item = activeItem else { return }
        let idx = digit - 1
        guard idx >= 0 && idx < item.options.count else { return }
        toggleOption(item.options[idx].id, in: item)
    }

    private func handleAdvanceOrSubmit() {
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

/// Safe local keyDown monitor for `ask_user_question` (`1..9` & `Esc`).
/// Strictly fires ONLY when:
/// - No modal sheet is attached to the key window
/// - First responder is NOT an `NSTextView` / `NSTextField`
/// - First responder has NO active IME marked text (`!hasMarkedText()`).
private struct QuestionSafeHotkeyMonitor: NSViewRepresentable {
    let isEnabled: Bool
    let onDigit: @MainActor (Int) -> Void
    let onEscape: @MainActor () -> Void

    func makeCoordinator() -> Coordinator {
        Coordinator()
    }

    func makeNSView(context: Context) -> NSView {
        let view = NSView()
        context.coordinator.update(isEnabled: isEnabled, onDigit: onDigit, onEscape: onEscape)
        return view
    }

    func updateNSView(_ nsView: NSView, context: Context) {
        context.coordinator.update(isEnabled: isEnabled, onDigit: onDigit, onEscape: onEscape)
    }

    static func dismantleNSView(_ nsView: NSView, coordinator: Coordinator) {
        coordinator.teardown()
    }

    @MainActor
    final class Coordinator {
        private var monitor: Any?
        private var onDigit: (@MainActor (Int) -> Void)?
        private var onEscape: (@MainActor () -> Void)?

        func update(
            isEnabled: Bool,
            onDigit: @escaping @MainActor (Int) -> Void,
            onEscape: @escaping @MainActor () -> Void
        ) {
            self.onDigit = onDigit
            self.onEscape = onEscape
            if isEnabled {
                installIfNeeded()
            } else {
                teardown()
            }
        }

        private func installIfNeeded() {
            guard monitor == nil else { return }
            monitor = NSEvent.addLocalMonitorForEvents(matching: .keyDown) { [weak self] event in
                guard let self else { return event }
                guard Self.isSafeToInterceptQuickKey(event: event) else { return event }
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
            if let monitor {
                NSEvent.removeMonitor(monitor)
                self.monitor = nil
            }
        }

        private static func isSafeToInterceptQuickKey(event: NSEvent) -> Bool {
            guard event.modifierFlags.intersection([.command, .control, .option]).isEmpty else {
                return false
            }
            guard let window = NSApp.keyWindow, window.attachedSheet == nil else {
                return false
            }
            if let responder = window.firstResponder {
                if responder is NSTextView || responder is NSTextField {
                    return false
                }
                if let textInput = responder as? NSTextInputClient, textInput.hasMarkedText() {
                    return false
                }
            }
            return true
        }
    }
}

// MARK: - 5. Tool Approval Card (`approval_required`)

public struct ToolApprovalCardView: View {
    public let approval: ToolApprovalDTO
    public let l10n: LanguageCoordinator
    public let onApprove: (Bool) -> Void
    public let onCancel: () -> Void
    public let onStop: () -> Void

    @State private var rememberForTurn: Bool = false

    public init(
        approval: ToolApprovalDTO,
        l10n: LanguageCoordinator,
        onApprove: @escaping (Bool) -> Void,
        onCancel: @escaping () -> Void,
        onStop: @escaping () -> Void
    ) {
        self.approval = approval
        self.l10n = l10n
        self.onApprove = onApprove
        self.onCancel = onCancel
        self.onStop = onStop
    }

    private var localeCode: String {
        l10n.resolvedBundleCode
    }

    private var isDestructive: Bool {
        approval.riskLevel == .destructive
    }

    public var body: some View {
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
                statusBadge
            }

            if !approval.humanFields.isEmpty {
                VStack(alignment: .leading, spacing: 5) {
                    ForEach(Array(approval.humanFields.enumerated()), id: \.offset) { _, field in
                        HStack(alignment: .top, spacing: 8) {
                            Text(FairyToolLocalizer.fieldLabel(for: field.label, locale: localeCode))
                                .font(FairyTheme.Typography.caption12Medium)
                                .foregroundStyle(FairyTheme.inkMuted)
                                .frame(maxWidth: 120, alignment: .leading)
                            Text(field.value)
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkPrimary)
                                .textSelection(.enabled)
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
                .overlay(
                    RoundedRectangle(cornerRadius: 8, style: .continuous)
                        .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
                )
            }

            if approval.status == .pending {
                // L3 destructive approvals strictly hide "Allow similar this turn".
                if !isDestructive && (approval.allowRememberForTurn ?? true) {
                    Toggle(isOn: $rememberForTurn) {
                        Text(l10n.localized("chat.approval.allow_similar_turn"))
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.inkSecondary)
                    }
                    .toggleStyle(.checkbox)
                }

                HStack(spacing: 8) {
                    Spacer(minLength: 0)

                    Button(action: onCancel) {
                        Text(l10n.localized("chat.approval.reject"))
                            .font(FairyTheme.Typography.caption12Medium)
                            .foregroundStyle(FairyTheme.inkPrimary)
                            .padding(.horizontal, 12)
                            .frame(height: 28)
                            .background(FairyTheme.surfaceCanvas, in: RoundedRectangle(cornerRadius: 7, style: .continuous))
                            .overlay(
                                RoundedRectangle(cornerRadius: 7, style: .continuous)
                                    .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
                            )
                    }
                    .buttonStyle(.plain)

                    Button {
                        onApprove(!isDestructive && rememberForTurn)
                    } label: {
                        Text(FairyToolLocalizer.confirmButtonTitle(for: approval, locale: localeCode))
                            .font(FairyTheme.Typography.caption12Medium)
                            .foregroundStyle(isDestructive ? Color.white : FairyTheme.accentText)
                            .padding(.horizontal, 14)
                            .frame(height: 28)
                            .background(
                                isDestructive ? FairyTheme.semanticDanger : FairyTheme.accentPrimary,
                                in: RoundedRectangle(cornerRadius: 7, style: .continuous)
                            )
                    }
                    .buttonStyle(.plain)
                }
            } else if approval.status == .executing {
                HStack {
                    ProgressView()
                        .controlSize(.small)
                    Text(l10n.localized("chat.approval.executing"))
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkSecondary)
                    Spacer()
                    Button(l10n.localized("chat.approval.stop"), action: onStop)
                        .buttonStyle(.plain)
                        .font(FairyTheme.Typography.caption12Medium)
                        .foregroundStyle(FairyTheme.semanticDanger)
                }
            }
        }
        .padding(14)
        .background(FairyTheme.surfaceElevated, in: RoundedRectangle(cornerRadius: 12, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .strokeBorder(
                    isDestructive ? FairyTheme.semanticDanger.opacity(0.45) : FairyTheme.hairlineDefault,
                    lineWidth: FairyTheme.hairlineWidth
                )
        )
    }

    @ViewBuilder
    private var connectorIconView: some View {
        if let rawURL = approval.resolvedConnectorIconURL, let url = URL(string: rawURL) {
            AsyncImage(url: url) { image in
                image.resizable().scaledToFill()
            } placeholder: {
                fallbackConnectorGlyph
            }
            .frame(width: 18, height: 18)
            .clipShape(RoundedRectangle(cornerRadius: 5, style: .continuous))
        } else {
            fallbackConnectorGlyph
        }
    }

    private var fallbackConnectorGlyph: some View {
        RoundedRectangle(cornerRadius: 5, style: .continuous)
            .fill(FairyTheme.modalWell)
            .frame(width: 18, height: 18)
            .overlay(
                Image(systemName: isDestructive ? "exclamationmark.triangle" : "terminal")
                    .font(.system(size: 10, weight: .semibold))
                    .foregroundStyle(isDestructive ? FairyTheme.semanticDanger : FairyTheme.inkSecondary)
            )
    }

    @ViewBuilder
    private var statusBadge: some View {
        switch approval.status {
        case .pending:
            EmptyView()
        case .executing:
            Text(l10n.localized("chat.approval.executing"))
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
        case .canceled, .stopped, .expired, .unknown:
            Text(l10n.localized("chat.approval.status_canceled"))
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
