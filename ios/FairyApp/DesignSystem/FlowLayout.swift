import SwiftUI

/// Pure wrapping flow layout for chart legends, tags, and compact chip rows.
/// Enforces INV-9: strictly checks `subviews.isEmpty` and bounds before indexing any subview.
public struct FairyFlowLayout: Layout {
    public let horizontalSpacing: CGFloat
    public let verticalSpacing: CGFloat
    public let alignment: HorizontalAlignment

    public init(
        horizontalSpacing: CGFloat = 12,
        verticalSpacing: CGFloat = 6,
        alignment: HorizontalAlignment = .leading
    ) {
        self.horizontalSpacing = max(0, horizontalSpacing)
        self.verticalSpacing = max(0, verticalSpacing)
        self.alignment = alignment
    }

    public struct Row: Equatable, Sendable {
        public let indices: [Int]
        public let width: CGFloat
        public let height: CGFloat
    }

    /// Pure geometry solver shared between SwiftUI `Layout` and unit tests.
    public static func computeRows(
        itemSizes: [CGSize],
        maxWidth: CGFloat,
        horizontalSpacing: CGFloat,
        verticalSpacing: CGFloat
    ) -> (rows: [Row], totalSize: CGSize) {
        guard !itemSizes.isEmpty else {
            return ([], .zero)
        }
        let effectiveMaxWidth = maxWidth.isFinite && maxWidth > 0 ? maxWidth : .greatestFiniteMagnitude
        var rows: [Row] = []
        var currentIndices: [Int] = []
        var currentX: CGFloat = 0
        var currentRowHeight: CGFloat = 0

        for (index, size) in itemSizes.enumerated() {
            let clampedW = max(0, min(size.width, effectiveMaxWidth))
            let clampedH = max(0, size.height)
            let needed = currentIndices.isEmpty ? clampedW : (currentX + horizontalSpacing + clampedW)
            if !currentIndices.isEmpty && needed > effectiveMaxWidth {
                rows.append(Row(indices: currentIndices, width: currentX, height: currentRowHeight))
                currentIndices = [index]
                currentX = clampedW
                currentRowHeight = clampedH
            } else {
                if !currentIndices.isEmpty {
                    currentX += horizontalSpacing
                }
                currentIndices.append(index)
                currentX += clampedW
                currentRowHeight = max(currentRowHeight, clampedH)
            }
        }
        if !currentIndices.isEmpty {
            rows.append(Row(indices: currentIndices, width: currentX, height: currentRowHeight))
        }

        let maxRowWidth = rows.map(\.width).max() ?? 0
        let totalHeight = rows.enumerated().reduce(CGFloat(0)) { acc, pair in
            acc + pair.element.height + (pair.offset > 0 ? verticalSpacing : 0)
        }
        let finalWidth = effectiveMaxWidth.isFinite ? min(effectiveMaxWidth, maxRowWidth) : maxRowWidth
        return (rows, CGSize(width: finalWidth, height: totalHeight))
    }

    public func sizeThatFits(
        proposal: ProposedViewSize,
        subviews: Subviews,
        cache: inout ()
    ) -> CGSize {
        guard !subviews.isEmpty else { return .zero }
        let maxW = proposal.width ?? .greatestFiniteMagnitude
        let itemProposal = ProposedViewSize(width: maxW.isFinite ? maxW : nil, height: nil)
        let sizes = subviews.map { $0.sizeThatFits(itemProposal) }
        return Self.computeRows(
            itemSizes: sizes,
            maxWidth: maxW,
            horizontalSpacing: horizontalSpacing,
            verticalSpacing: verticalSpacing
        ).totalSize
    }

    public func placeSubviews(
        in bounds: CGRect,
        proposal: ProposedViewSize,
        subviews: Subviews,
        cache: inout ()
    ) {
        guard !subviews.isEmpty else { return }
        let maxW = max(1, bounds.width)
        let itemProposal = ProposedViewSize(width: maxW, height: nil)
        let sizes = subviews.map { $0.sizeThatFits(itemProposal) }
        let result = Self.computeRows(
            itemSizes: sizes,
            maxWidth: maxW,
            horizontalSpacing: horizontalSpacing,
            verticalSpacing: verticalSpacing
        )

        var y = bounds.minY
        for row in result.rows {
            var x: CGFloat
            switch alignment {
            case .center:
                x = bounds.minX + max(0, (bounds.width - row.width) * 0.5)
            case .trailing:
                x = bounds.maxX - row.width
            default:
                x = bounds.minX
            }

            for idx in row.indices {
                guard idx >= 0 && idx < subviews.count && idx < sizes.count else { continue }
                let itemSize = CGSize(width: min(sizes[idx].width, maxW), height: sizes[idx].height)
                let itemY = y + (row.height - itemSize.height) * 0.5
                subviews[idx].place(
                    at: CGPoint(x: x, y: itemY),
                    anchor: .topLeading,
                    proposal: ProposedViewSize(itemSize)
                )
                x += itemSize.width + horizontalSpacing
            }
            y += row.height + verticalSpacing
        }
    }
}

/// Adaptive 2–4 column pinned bot grid where the final row is horizontally centered (`fairy-ios-ui-spec-v1-0.md` §三.1).
/// Strictly obeys INV-9 subview count guards.
public struct CenteredPinnedGridLayout: Layout {
    public let minItemWidth: CGFloat
    public let horizontalSpacing: CGFloat
    public let verticalSpacing: CGFloat

    public init(minItemWidth: CGFloat = 76, horizontalSpacing: CGFloat = 10, verticalSpacing: CGFloat = 14) {
        self.minItemWidth = minItemWidth
        self.horizontalSpacing = horizontalSpacing
        self.verticalSpacing = verticalSpacing
    }

    private func columnCount(for width: CGFloat, itemCount: Int) -> Int {
        guard width > 0, itemCount > 0 else { return 1 }
        let raw = Int(floor((width + horizontalSpacing) / (minItemWidth + horizontalSpacing)))
        let clamped = max(2, min(4, raw))
        return min(clamped, itemCount)
    }

    public func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        guard !subviews.isEmpty else { return .zero }
        let width = max(1, proposal.width ?? 360)
        let cols = columnCount(for: width, itemCount: subviews.count)
        let cellW = max(1, (width - CGFloat(cols - 1) * horizontalSpacing) / CGFloat(cols))
        let cellProposal = ProposedViewSize(width: cellW, height: nil)
        let heights = subviews.map { $0.sizeThatFits(cellProposal).height }

        var totalH: CGFloat = 0
        var idx = 0
        var rowIndex = 0
        while idx < heights.count {
            let end = min(heights.count, idx + cols)
            let rowH = heights[idx..<end].max() ?? 0
            totalH += rowH + (rowIndex > 0 ? verticalSpacing : 0)
            idx = end
            rowIndex += 1
        }
        return CGSize(width: width, height: totalH)
    }

    public func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        guard !subviews.isEmpty else { return }
        let width = max(1, bounds.width)
        let cols = columnCount(for: width, itemCount: subviews.count)
        let cellW = max(1, (width - CGFloat(cols - 1) * horizontalSpacing) / CGFloat(cols))
        let cellProposal = ProposedViewSize(width: cellW, height: nil)
        let sizes = subviews.map { $0.sizeThatFits(cellProposal) }

        var y = bounds.minY
        var idx = 0
        while idx < subviews.count {
            let end = min(subviews.count, idx + cols)
            let countInRow = end - idx
            let rowWidth = CGFloat(countInRow) * cellW + CGFloat(max(0, countInRow - 1)) * horizontalSpacing
            let startX = bounds.minX + max(0, (width - rowWidth) * 0.5)
            let rowH = sizes[idx..<end].map(\.height).max() ?? 0

            for offset in 0..<countInRow {
                let subIdx = idx + offset
                guard subIdx < subviews.count else { continue }
                let x = startX + CGFloat(offset) * (cellW + horizontalSpacing)
                subviews[subIdx].place(
                    at: CGPoint(x: x, y: y),
                    anchor: .topLeading,
                    proposal: ProposedViewSize(width: cellW, height: rowH)
                )
            }
            y += rowH + verticalSpacing
            idx = end
        }
    }
}
