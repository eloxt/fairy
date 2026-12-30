import Charts
import FairyCore
import SwiftUI

/// Native iOS 17 Swift Charts card (`fairy-ios-ui-spec-v1-0.md` §三.2):
/// - `180pt` bar/line chart, `168pt` donut (`innerRadius: .ratio(0.58)`)
/// - `<420pt`: X-axis capped at 4–5 `tnum` ticks + bottom `FairyFlowLayout` legend
/// - `>=520pt`: side-by-side donut + legend.
public struct ChartCardView: View {
    public let spec: ChartSpecDTO
    public let availableWidth: CGFloat

    @State private var selectedLabel: String?

    public init(spec: ChartSpecDTO, availableWidth: CGFloat = 340) {
        self.spec = spec
        self.availableWidth = availableWidth
    }

    private var isWideSideBySide: Bool {
        availableWidth >= 520
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            VStack(alignment: .leading, spacing: 2) {
                HStack(alignment: .firstTextBaseline) {
                    Text(spec.title)
                        .font(.system(size: 14.5, weight: .semibold))
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                    Spacer(minLength: 6)
                    if let unit = spec.unit, !unit.isEmpty {
                        Text(unit)
                            .font(.system(size: 11.5, weight: .medium))
                            .foregroundStyle(MonochromeTokens.inkMuted)
                    }
                }
                if let subtitle = spec.subtitle, !subtitle.isEmpty {
                    Text(subtitle)
                        .font(.system(size: 12.5))
                        .foregroundStyle(MonochromeTokens.inkMuted)
                }
            }

            switch spec.chartType {
            case .bar:
                if let selectedLabel {
                    selectionTooltipBar(for: selectedLabel)
                }
                barChartBody
                seriesLegend
            case .line:
                if let selectedLabel {
                    selectionTooltipBar(for: selectedLabel)
                }
                lineChartBody
                seriesLegend
            case .pie:
                pieChartBody
            case .unknown:
                Text("暂不支持的图表类型：\(spec.chartType.rawValue)")
                    .font(.system(size: 13))
                    .foregroundStyle(MonochromeTokens.inkMuted)
            }
        }
        .padding(14)
        .fairyCardSurface(cornerRadius: 16)
    }

    // MARK: - Bar Chart (`180pt`)

    private struct SeriesPoint: Identifiable {
        let id: String
        let seriesName: String
        let seriesIndex: Int
        let tone: ChartSemanticTone?
        let label: String
        let value: Double
    }

    private var flattenedPoints: [SeriesPoint] {
        var pts: [SeriesPoint] = []
        for (sIdx, series) in spec.series.enumerated() {
            for (i, val) in series.values.enumerated() {
                let label = i < spec.labels.count ? spec.labels[i] : "#\(i + 1)"
                pts.append(
                    SeriesPoint(
                        id: "\(sIdx)-\(i)",
                        seriesName: series.name,
                        seriesIndex: sIdx,
                        tone: series.resolvedTone,
                        label: label,
                        value: val
                    )
                )
            }
        }
        return pts
    }

    private var xAxisTickLabels: [String] {
        let count = spec.labels.count
        guard count > 0 else { return [] }
        let maxTicks = availableWidth < 420 ? 4 : 6
        if count <= maxTicks {
            return spec.labels
        }
        let step = max(1, (count - 1) / max(1, maxTicks - 1))
        var ticks: [String] = []
        var idx = 0
        while idx < count {
            ticks.append(spec.labels[idx])
            idx += step
        }
        if ticks.last != spec.labels.last, let last = spec.labels.last {
            ticks.append(last)
        }
        return ticks
    }

    private var barChartBody: some View {
        Chart {
            ForEach(flattenedPoints) { pt in
                BarMark(
                    x: .value("分类", pt.label),
                    y: .value("数值", pt.value)
                )
                .foregroundStyle(MonochromeTokens.chartToneColor(pt.tone, index: pt.seriesIndex))
                .cornerRadius(4)
                .position(by: .value("系列", spec.stacked == true ? "stacked" : pt.seriesName))
            }
            if let selectedLabel {
                RuleMark(x: .value("选中", selectedLabel))
                    .foregroundStyle(MonochromeTokens.inkMuted.opacity(0.45))
                    .lineStyle(StrokeStyle(lineWidth: 1, dash: [3, 3]))
            }
        }
        .chartLegend(.hidden)
        .chartXAxis {
            AxisMarks(values: xAxisTickLabels) { val in
                AxisValueLabel {
                    if let text = val.as(String.self) {
                        Text(text)
                            .font(.system(size: 11))
                            .monospacedDigit()
                            .foregroundStyle(MonochromeTokens.inkMuted)
                            .lineLimit(1)
                    }
                }
            }
        }
        .chartYAxis {
            AxisMarks(position: .leading) {
                AxisGridLine().foregroundStyle(MonochromeTokens.hairlineSubtle)
                AxisValueLabel()
                    .font(.system(size: 11).monospacedDigit())
                    .foregroundStyle(MonochromeTokens.inkMuted)
            }
        }
        .chartOverlay { proxy in
            GeometryReader { geo in
                Rectangle()
                    .fill(Color.clear)
                    .contentShape(Rectangle())
                    .gesture(
                        DragGesture(minimumDistance: 0)
                            .onChanged { value in
                                guard let plotFrame = proxy.plotFrame else { return }
                                let origin = geo[plotFrame].origin
                                let localX = value.location.x - origin.x
                                if let label = proxy.value(atX: localX, as: String.self),
                                   spec.labels.contains(label) {
                                    if selectedLabel != label {
                                        selectedLabel = label
                                        FairyHaptics.selection()
                                    }
                                }
                            }
                            .onEnded { _ in
                                selectedLabel = nil
                            }
                    )
            }
        }
        .frame(height: 180)
    }

    // MARK: - Line Chart (`180pt`)

    private var lineChartBody: some View {
        Chart {
            ForEach(flattenedPoints) { pt in
                LineMark(
                    x: .value("分类", pt.label),
                    y: .value("数值", pt.value),
                    series: .value("系列", pt.seriesName)
                )
                .foregroundStyle(MonochromeTokens.chartToneColor(pt.tone, index: pt.seriesIndex))
                .interpolationMethod(.catmullRom)
                .lineStyle(StrokeStyle(lineWidth: 2.0, lineCap: .round, lineJoin: .round))

                if spec.showArea == true {
                    AreaMark(
                        x: .value("分类", pt.label),
                        y: .value("数值", pt.value),
                        series: .value("系列", pt.seriesName)
                    )
                    .foregroundStyle(
                        MonochromeTokens.chartToneColor(pt.tone, index: pt.seriesIndex).opacity(0.14)
                    )
                    .interpolationMethod(.catmullRom)
                }
            }
            if let selectedLabel {
                RuleMark(x: .value("选中", selectedLabel))
                    .foregroundStyle(MonochromeTokens.inkMuted.opacity(0.45))
                    .lineStyle(StrokeStyle(lineWidth: 1, dash: [3, 3]))
            }
        }
        .chartLegend(.hidden)
        .chartXAxis {
            AxisMarks(values: xAxisTickLabels) { val in
                AxisValueLabel {
                    if let text = val.as(String.self) {
                        Text(text)
                            .font(.system(size: 11))
                            .monospacedDigit()
                            .foregroundStyle(MonochromeTokens.inkMuted)
                            .lineLimit(1)
                    }
                }
            }
        }
        .chartYAxis {
            AxisMarks(position: .leading) {
                AxisGridLine().foregroundStyle(MonochromeTokens.hairlineSubtle)
                AxisValueLabel()
                    .font(.system(size: 11).monospacedDigit())
                    .foregroundStyle(MonochromeTokens.inkMuted)
            }
        }
        .chartOverlay { proxy in
            GeometryReader { geo in
                Rectangle()
                    .fill(Color.clear)
                    .contentShape(Rectangle())
                    .gesture(
                        DragGesture(minimumDistance: 0)
                            .onChanged { value in
                                guard let plotFrame = proxy.plotFrame else { return }
                                let origin = geo[plotFrame].origin
                                let localX = value.location.x - origin.x
                                if let label = proxy.value(atX: localX, as: String.self),
                                   spec.labels.contains(label) {
                                    if selectedLabel != label {
                                        selectedLabel = label
                                        FairyHaptics.selection()
                                    }
                                }
                            }
                            .onEnded { _ in
                                selectedLabel = nil
                            }
                    )
            }
        }
        .frame(height: 180)
    }

    private func selectionTooltipBar(for label: String) -> some View {
        let matching = flattenedPoints.filter { $0.label == label }
        return FairyFlowLayout(horizontalSpacing: 10, verticalSpacing: 4, alignment: .leading) {
            Text(label)
                .font(.system(size: 11.5, weight: .semibold))
                .foregroundStyle(MonochromeTokens.inkPrimary)
            ForEach(matching) { pt in
                HStack(spacing: 4) {
                    Circle()
                        .fill(MonochromeTokens.chartToneColor(pt.tone, index: pt.seriesIndex))
                        .frame(width: 6, height: 6)
                    Text("\(pt.seriesName): \(formatCompactNumber(pt.value))")
                        .font(.system(size: 11.5, weight: .medium))
                        .monospacedDigit()
                        .foregroundStyle(MonochromeTokens.inkSecondary)
                }
            }
        }
        .padding(.horizontal, 9)
        .padding(.vertical, 5)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(MonochromeTokens.surfaceSecondary, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
    }

    // MARK: - Donut / Pie Chart (`168pt`, `innerRadius: .ratio(0.58)`)

    private struct PieSlice: Identifiable {
        let id: Int
        let label: String
        let value: Double
        let color: Color
    }

    private var pieSlices: [PieSlice] {
        guard let primary = spec.series.first else { return [] }
        return primary.values.enumerated().map { idx, val in
            let label = idx < spec.labels.count ? spec.labels[idx] : "项 \(idx + 1)"
            return PieSlice(
                id: idx,
                label: label,
                value: max(0, val),
                color: MonochromeTokens.chartToneColor(nil, index: idx)
            )
        }
    }

    @ViewBuilder
    private var pieChartBody: some View {
        let isDonut = spec.donut ?? true
        let chart = ZStack {
            Chart(pieSlices) { slice in
                SectorMark(
                    angle: .value("数值", slice.value),
                    innerRadius: isDonut ? .ratio(0.58) : .ratio(0),
                    angularInset: 1.5
                )
                .cornerRadius(4)
                .foregroundStyle(slice.color)
            }
            .chartLegend(.hidden)
            .frame(width: 168, height: 168)

            if isDonut, (spec.centerValue != nil || spec.centerLabel != nil) {
                VStack(spacing: 2) {
                    if let val = spec.centerValue {
                        Text(val)
                            .font(.system(size: 16, weight: .semibold))
                            .monospacedDigit()
                            .foregroundStyle(MonochromeTokens.inkPrimary)
                    }
                    if let lbl = spec.centerLabel {
                        Text(lbl)
                            .font(.system(size: 11))
                            .foregroundStyle(MonochromeTokens.inkMuted)
                    }
                }
            }
        }

        if isWideSideBySide {
            HStack(alignment: .center, spacing: 16) {
                chart
                VStack(alignment: .leading, spacing: 8) {
                    ForEach(pieSlices) { slice in
                        legendItem(color: slice.color, label: slice.label, value: formatCompactNumber(slice.value))
                    }
                }
                Spacer(minLength: 0)
            }
        } else {
            VStack(alignment: .center, spacing: 10) {
                chart
                FairyFlowLayout(horizontalSpacing: 12, verticalSpacing: 6, alignment: .leading) {
                    ForEach(pieSlices) { slice in
                        legendItem(color: slice.color, label: slice.label, value: formatCompactNumber(slice.value))
                    }
                }
                .frame(maxWidth: .infinity, alignment: .leading)
            }
        }
    }

    private var seriesLegend: some View {
        FairyFlowLayout(horizontalSpacing: 12, verticalSpacing: 6, alignment: .leading) {
            ForEach(Array(spec.series.enumerated()), id: \.offset) { idx, series in
                legendItem(
                    color: MonochromeTokens.chartToneColor(series.resolvedTone, index: idx),
                    label: series.name,
                    value: nil
                )
            }
        }
    }

    private func legendItem(color: Color, label: String, value: String?) -> some View {
        HStack(spacing: 5) {
            Circle()
                .fill(color)
                .frame(width: 7, height: 7)
            Text(label)
                .font(.system(size: 12))
                .foregroundStyle(MonochromeTokens.inkSecondary)
                .lineLimit(1)
            if let value {
                Text(value)
                    .font(.system(size: 12, weight: .medium))
                    .monospacedDigit()
                    .foregroundStyle(MonochromeTokens.inkPrimary)
            }
        }
    }

    private func formatCompactNumber(_ value: Double) -> String {
        if abs(value.rounded() - value) < 0.001 {
            return String(Int64(value.rounded()))
        }
        return String(format: "%.1f", value)
    }
}
