import FairyCore
import SwiftUI
import UIKit

/// Fullscreen landscape-capable wide table viewer with frozen header row, `1.0x–2.5x` pinch zoom,
/// and Markdown/TSV copy actions (`fairy-ios-ui-spec-v1-0.md` §三.2).
public struct TableFullscreenViewer: View {
    public let table: MarkdownTablePayload
    public let onClose: () -> Void

    @Environment(\.locale) private var environmentLocale
    @State private var zoomScale: CGFloat = 1.0
    @State private var gestureScale: CGFloat = 1.0
    @State private var copiedLabel: String?

    private var localeCode: String {
        let _ = environmentLocale
        return FairyLanguageStore.shared.resolvedBundleCode
    }

    private var effectiveScale: CGFloat {
        min(2.5, max(1.0, zoomScale * gestureScale))
    }

    public init(table: MarkdownTablePayload, onClose: @escaping () -> Void) {
        self.table = table
        self.onClose = onClose
    }

    public var body: some View {
        VStack(spacing: 0) {
            topToolbar
            Divider().overlay(MonochromeTokens.hairlineDefault)
            tableScrollBody
        }
        .background(MonochromeTokens.surfaceCanvas.ignoresSafeArea())
        .onDisappear {
            OrientationLock.restoreDefaultPortrait()
        }
    }

    private var topToolbar: some View {
        HStack(spacing: 10) {
            Text(
                FairyL10n.string(
                    "chat.markdown.table_dimensions",
                    locale: localeCode,
                    args: ["rows": "\(table.rows.count)", "cols": "\(table.columnCount)"]
                )
            )
                .font(.system(size: 14, weight: .semibold))
                .monospacedDigit()
                .foregroundStyle(MonochromeTokens.inkPrimary)

            Spacer(minLength: 8)

            if let copiedLabel {
                Label(copiedLabel, systemImage: "checkmark")
                    .font(.system(size: 12, weight: .medium))
                    .foregroundStyle(MonochromeTokens.semanticSuccess)
                    .transition(.opacity)
            }

            Menu {
                Button {
                    UIPasteboard.general.string = table.markdownString
                    flashCopied(FairyL10n.string("chat.markdown.copied_markdown", locale: localeCode))
                } label: {
                    Label(FairyL10n.string("chat.markdown.copy_markdown", locale: localeCode), systemImage: "doc.on.doc")
                }
                Button {
                    UIPasteboard.general.string = table.tsvString
                    flashCopied(FairyL10n.string("chat.markdown.copied_tsv", locale: localeCode))
                } label: {
                    Label(FairyL10n.string("chat.markdown.copy_tsv", locale: localeCode), systemImage: "tablecells")
                }
            } label: {
                Image(systemName: "doc.on.doc")
                    .font(.system(size: 14, weight: .medium))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                    .frame(width: 34, height: 30)
                    .background(MonochromeTokens.surfaceSecondary, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
            }

            Button {
                FairyHaptics.selection()
                onClose()
            } label: {
                Image(systemName: "xmark")
                    .font(.system(size: 14, weight: .semibold))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                    .frame(width: 34, height: 30)
                    .background(MonochromeTokens.surfaceSecondary, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
            }
            .accessibilityLabel(FairyL10n.string("chat.markdown.close_table", locale: localeCode))
        }
        .padding(.horizontal, 16)
        .padding(.vertical, 10)
        .background(MonochromeTokens.surfaceElevated)
    }

    private var tableScrollBody: some View {
        let baseColWidth: CGFloat = 124
        let colWidth = baseColWidth * effectiveScale
        let fontSize = 13.5 * effectiveScale

        return ScrollView([.horizontal, .vertical], showsIndicators: true) {
            LazyVStack(alignment: .leading, spacing: 0, pinnedViews: [.sectionHeaders]) {
                Section {
                    ForEach(Array(table.rows.enumerated()), id: \.offset) { rowIdx, row in
                        HStack(spacing: 0) {
                            ForEach(0..<table.columnCount, id: \.self) { colIdx in
                                let text = colIdx < row.count
                                    ? MarkdownInlineRenderer.plainText(from: row[colIdx])
                                    : ""
                                Text(text)
                                    .font(.system(size: fontSize, weight: .regular))
                                    .monospacedDigit()
                                    .foregroundStyle(MonochromeTokens.inkPrimary)
                                    .multilineTextAlignment(textAlignment(for: colIdx))
                                    .frame(width: colWidth, alignment: frameAlignment(for: colIdx))
                                    .padding(.horizontal, 10)
                                    .padding(.vertical, 9)
                            }
                        }
                        .background(rowIdx.isMultiple(of: 2) ? MonochromeTokens.surfaceCanvas : MonochromeTokens.surfaceGrouped.opacity(0.6))
                        .overlay(alignment: .bottom) {
                            Rectangle()
                                .fill(MonochromeTokens.hairlineSubtle)
                                .frame(height: MonochromeTokens.hairlineWidth)
                        }
                    }
                } header: {
                    HStack(spacing: 0) {
                        ForEach(0..<table.columnCount, id: \.self) { colIdx in
                            let text = colIdx < table.headers.count
                                ? MarkdownInlineRenderer.plainText(from: table.headers[colIdx])
                                : ""
                            Text(text)
                                .font(.system(size: fontSize, weight: .semibold))
                                .foregroundStyle(MonochromeTokens.inkPrimary)
                                .multilineTextAlignment(textAlignment(for: colIdx))
                                .frame(width: colWidth, alignment: frameAlignment(for: colIdx))
                                .padding(.horizontal, 10)
                                .padding(.vertical, 10)
                        }
                    }
                    .background(MonochromeTokens.surfaceSecondary)
                    .overlay(alignment: .bottom) {
                        Rectangle()
                            .fill(MonochromeTokens.hairlineDefault)
                            .frame(height: MonochromeTokens.hairlineWidth)
                    }
                }
            }
            .padding(12)
        }
        .gesture(
            MagnificationGesture()
                .onChanged { value in
                    gestureScale = value
                }
                .onEnded { value in
                    zoomScale = min(2.5, max(1.0, zoomScale * value))
                    gestureScale = 1.0
                }
        )
    }

    private func flashCopied(_ message: String) {
        FairyHaptics.success()
        withAnimation(.easeInOut(duration: 0.16)) {
            copiedLabel = message
        }
        Task { @MainActor in
            try? await Task.sleep(nanoseconds: 1_200_000_000)
            withAnimation(.easeInOut(duration: 0.2)) {
                copiedLabel = nil
            }
        }
    }

    private func alignment(at column: Int) -> MarkdownTableAlignment {
        column < table.alignments.count ? table.alignments[column] : .none
    }

    private func textAlignment(for column: Int) -> TextAlignment {
        switch alignment(at: column) {
        case .center: return .center
        case .right: return .trailing
        case .left, .none: return .leading
        }
    }

    private func frameAlignment(for column: Int) -> Alignment {
        switch alignment(at: column) {
        case .center: return .center
        case .right: return .trailing
        case .left, .none: return .leading
        }
    }
}
