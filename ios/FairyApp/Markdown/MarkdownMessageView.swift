import FairyCore
import SwiftUI
import UIKit

/// Reference-backed incremental Markdown parser cache avoiding `@State` mutations during `body`
/// evaluation while preserving O(1) finalized prefix blocks across streaming SSE deltas (P1-6).
@MainActor
private final class IncrementalMarkdownController: ObservableObject {
    private var state = IncrementalMarkdownState()
    private var isFinalized = false

    func blocks(for markdown: String, isStreaming: Bool) -> [MarkdownBlock] {
        if state.sourceText != markdown {
            state.update(fullText: markdown)
            isFinalized = false
        }
        if !isStreaming && !isFinalized {
            state.finalize()
            isFinalized = true
        }
        return state.allBlocks
    }
}

/// Pure-Swift GFM Markdown message renderer backed by `FairyCore.IncrementalMarkdownState`,
/// TextKit 2 leaf caching (`ProseLayoutCache`), and zero-JSC 14-language `NativeHighlighter`.
public struct MarkdownMessageView: View {
    public let markdown: String
    public let isStreaming: Bool
    public let maxWidth: CGFloat
    public let textColor: UIColor

    @StateObject private var controller = IncrementalMarkdownController()

    public init(
        markdown: String,
        isStreaming: Bool = false,
        maxWidth: CGFloat,
        textColor: UIColor = MonochromeTokens.inkPrimaryUI
    ) {
        self.markdown = markdown
        self.isStreaming = isStreaming
        self.maxWidth = max(120, maxWidth)
        self.textColor = textColor
    }

    public var body: some View {
        let blocks = controller.blocks(for: markdown, isStreaming: isStreaming)
        VStack(alignment: .leading, spacing: 8) {
            ForEach(blocks) { block in
                MarkdownBlockNodeView(
                    block: block,
                    maxWidth: maxWidth,
                    textColor: textColor
                )
            }
        }
    }
}

private struct MarkdownBlockNodeView: View {
    let block: MarkdownBlock
    let maxWidth: CGFloat
    let textColor: UIColor

    var body: some View {
        switch block.kind {
        case .heading(let level, let inlines):
            let size: CGFloat = switch level {
            case 1: 20
            case 2: 18
            case 3: 16.5
            default: 15.5
            }
            TextKit2ProseLeafView(
                blockID: block.id,
                contentHash: block.contentHash,
                inlines: inlines,
                baseFont: UIFont.systemFont(ofSize: size, weight: .semibold),
                textColor: textColor,
                lineSpacing: 3,
                roleTag: "h\(level)",
                maxWidth: maxWidth
            )
            .padding(.top, level <= 2 ? 4 : 2)

        case .paragraph(let inlines):
            TextKit2ProseLeafView(
                blockID: block.id,
                contentHash: block.contentHash,
                inlines: inlines,
                baseFont: UIFont.systemFont(ofSize: 15.5, weight: .regular),
                textColor: textColor,
                lineSpacing: 4,
                roleTag: "p",
                maxWidth: maxWidth
            )

        case .list(let ordered, let startNumber, let items):
            VStack(alignment: .leading, spacing: 5) {
                ForEach(Array(items.enumerated()), id: \.offset) { idx, item in
                    let indent = CGFloat(min(item.indentLevel, 4)) * 14
                    let markerWidth: CGFloat = ordered ? 22 : 16
                    HStack(alignment: .top, spacing: 6) {
                        listMarker(ordered: ordered, index: startNumber + idx, checked: item.checked)
                            .frame(width: markerWidth, alignment: .trailing)
                            .padding(.top, 2)

                        VStack(alignment: .leading, spacing: 4) {
                            TextKit2ProseLeafView(
                                blockID: "\(block.id)-i\(idx)",
                                contentHash: block.contentHash ^ UInt64(idx &* 31),
                                inlines: item.inlines,
                                baseFont: UIFont.systemFont(ofSize: 15.5, weight: .regular),
                                textColor: textColor,
                                lineSpacing: 3.5,
                                roleTag: "li",
                                maxWidth: max(80, maxWidth - indent - markerWidth - 6)
                            )
                            ForEach(item.children) { child in
                                MarkdownBlockNodeView(
                                    block: child,
                                    maxWidth: max(80, maxWidth - indent - markerWidth - 6),
                                    textColor: textColor
                                )
                            }
                        }
                    }
                    .padding(.leading, indent)
                }
            }

        case .blockquote(let innerBlocks):
            HStack(alignment: .top, spacing: 10) {
                RoundedRectangle(cornerRadius: 1.5)
                    .fill(MonochromeTokens.hairlineDefault)
                    .frame(width: 2.5)
                VStack(alignment: .leading, spacing: 6) {
                    ForEach(innerBlocks) { inner in
                        MarkdownBlockNodeView(
                            block: inner,
                            maxWidth: max(80, maxWidth - 14),
                            textColor: MonochromeTokens.inkSecondaryUI
                        )
                    }
                }
            }
            .padding(.vertical, 2)

        case .codeBlock(let language, let code, _):
            MarkdownCodeBlockView(language: language, code: code)
                .frame(maxWidth: maxWidth, alignment: .leading)

        case .table(let headers, let alignments, let rows):
            MarkdownInlineTableView(
                payload: MarkdownTablePayload(
                    id: block.id,
                    headers: headers,
                    alignments: alignments,
                    rows: rows
                ),
                maxWidth: maxWidth
            )

        case .thematicBreak:
            Rectangle()
                .fill(MonochromeTokens.hairlineDefault)
                .frame(height: MonochromeTokens.hairlineWidth)
                .padding(.vertical, 4)
        }
    }

    @ViewBuilder
    private func listMarker(ordered: Bool, index: Int, checked: Bool?) -> some View {
        if let checked {
            Image(systemName: checked ? "checkmark.square.fill" : "square")
                .font(.system(size: 13, weight: .medium))
                .foregroundStyle(checked ? MonochromeTokens.accentPrimary : MonochromeTokens.inkMuted)
        } else if ordered {
            Text("\(index).")
                .font(.system(size: 14, weight: .medium))
                .monospacedDigit()
                .foregroundStyle(MonochromeTokens.inkSecondary)
        } else {
            Text("•")
                .font(.system(size: 15, weight: .semibold))
                .foregroundStyle(MonochromeTokens.inkSecondary)
        }
    }
}

/// Syntax-highlighted code block using pure-Swift `FairyCore.NativeHighlighter` (14 languages, zero JSC).
/// Copy button flashes `1.2s` semantic green checkmark per UI&UX V1.0.
private struct MarkdownCodeBlockView: View {
    let language: String?
    let code: String

    @Environment(\.colorScheme) private var colorScheme
    @Environment(\.locale) private var environmentLocale
    @State private var copied = false

    private var localeCode: String {
        let _ = environmentLocale
        return FairyLanguageStore.shared.resolvedBundleCode
    }

    private var normalizedLanguage: HighlightLanguage {
        HighlightLanguage.normalize(language)
    }

    private var languageLabel: String {
        let raw = language?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        return raw.isEmpty ? "text" : raw.lowercased()
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 8) {
                Text(languageLabel)
                    .font(.system(size: 12, weight: .medium, design: .monospaced))
                    .foregroundStyle(MonochromeTokens.inkMuted)
                Spacer()
                Button {
                    UIPasteboard.general.string = code
                    FairyHaptics.success()
                    withAnimation(.easeInOut(duration: 0.15)) {
                        copied = true
                    }
                    Task { @MainActor in
                        try? await Task.sleep(nanoseconds: 1_200_000_000)
                        withAnimation(.easeInOut(duration: 0.2)) {
                            copied = false
                        }
                    }
                } label: {
                    HStack(spacing: 4) {
                        Image(systemName: copied ? "checkmark" : "doc.on.doc")
                            .font(.system(size: 11.5, weight: .semibold))
                        Text(FairyL10n.string(copied ? "common.copied" : "common.copy", locale: localeCode))
                            .font(.system(size: 11.5, weight: .medium))
                    }
                    .foregroundStyle(copied ? MonochromeTokens.semanticSuccess : MonochromeTokens.inkSecondary)
                    .padding(.horizontal, 8)
                    .padding(.vertical, 4)
                    .background(MonochromeTokens.surfaceSecondary.opacity(0.7), in: Capsule())
                }
                .buttonStyle(.plain)
            }
            .padding(.horizontal, 12)
            .padding(.vertical, 7)

            Rectangle()
                .fill(MonochromeTokens.hairlineSubtle)
                .frame(height: MonochromeTokens.hairlineWidth)

            ScrollView(.horizontal, showsIndicators: true) {
                Text(highlightedAttributedString())
                    .font(.system(size: 13, design: .monospaced))
                    .textSelection(.enabled)
                    .padding(.horizontal, 12)
                    .padding(.vertical, 10)
            }
        }
        .background(
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .fill(MonochromeTokens.codeBlockBg)
        )
        .overlay(
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .strokeBorder(MonochromeTokens.hairlineSubtle, lineWidth: MonochromeTokens.hairlineWidth)
        )
    }

    private func highlightedAttributedString() -> AttributedString {
        let tokens = NativeHighlighter.highlight(code, language: normalizedLanguage)
        var result = AttributedString()
        let isDark = colorScheme == .dark
        for token in tokens {
            let slice = String(code[token.range])
            var part = AttributedString(slice)
            part.foregroundColor = color(for: token.kind, isDark: isDark)
            if token.kind == .keyword {
                part.font = .system(size: 13, weight: .semibold, design: .monospaced)
            }
            result.append(part)
        }
        return result
    }

    private func color(for kind: HighlightTokenKind, isDark: Bool) -> Color {
        switch kind {
        case .plain, .punctuation, .operator:
            return MonochromeTokens.inkPrimary
        case .keyword:
            return isDark ? Color(red: 0.96, green: 0.96, blue: 0.98) : Color(red: 0.08, green: 0.08, blue: 0.10)
        case .type, .function:
            return isDark ? Color(red: 0.78, green: 0.84, blue: 0.96) : Color(red: 0.22, green: 0.30, blue: 0.48)
        case .string:
            return isDark ? Color(red: 0.56, green: 0.86, blue: 0.68) : Color(red: 0.11, green: 0.46, blue: 0.28)
        case .number:
            return isDark ? Color(red: 0.96, green: 0.78, blue: 0.42) : Color(red: 0.66, green: 0.38, blue: 0.05)
        case .property:
            return isDark ? Color(red: 0.78, green: 0.72, blue: 0.96) : Color(red: 0.38, green: 0.26, blue: 0.62)
        case .comment:
            return MonochromeTokens.inkMuted
        case .diffAdded:
            return MonochromeTokens.semanticSuccess
        case .diffRemoved:
            return MonochromeTokens.semanticDanger
        case .diffHeader:
            return MonochromeTokens.inkSecondary
        }
    }
}

/// Inline wide GFM table with `minColWidth: 72pt`, `32pt` header bar, and `28x24pt` fullscreen expand button.
private struct MarkdownInlineTableView: View {
    let payload: MarkdownTablePayload
    let maxWidth: CGFloat

    @Environment(\.locale) private var environmentLocale
    private let minColWidth: CGFloat = 72

    private var localeCode: String {
        let _ = environmentLocale
        return FairyLanguageStore.shared.resolvedBundleCode
    }

    var body: some View {
        let colCount = max(1, payload.columnCount)
        let colWidth = max(minColWidth, floor((maxWidth - 2) / CGFloat(colCount)))

        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 8) {
                Text(
                    FairyL10n.string(
                        "chat.markdown.table_rows",
                        locale: localeCode,
                        args: ["rows": "\(payload.rows.count)"]
                    )
                )
                    .font(.system(size: 12, weight: .medium))
                    .monospacedDigit()
                    .foregroundStyle(MonochromeTokens.inkMuted)
                Spacer()
                Button {
                    FairyHaptics.selection()
                    TableFullscreenPresenter.present(table: payload)
                } label: {
                    Image(systemName: "arrow.up.left.and.arrow.down.right")
                        .font(.system(size: 11.5, weight: .semibold))
                        .foregroundStyle(MonochromeTokens.inkSecondary)
                        .frame(width: 28, height: 24)
                        .background(MonochromeTokens.surfaceSecondary, in: RoundedRectangle(cornerRadius: 6, style: .continuous))
                }
                .buttonStyle(.plain)
                .accessibilityLabel(FairyL10n.string("chat.markdown.table_fullscreen", locale: localeCode))
            }
            .padding(.horizontal, 10)
            .frame(height: 32)
            .background(MonochromeTokens.surfaceSecondary.opacity(0.65))

            Rectangle()
                .fill(MonochromeTokens.hairlineSubtle)
                .frame(height: MonochromeTokens.hairlineWidth)

            ScrollView(.horizontal, showsIndicators: true) {
                VStack(alignment: .leading, spacing: 0) {
                    HStack(spacing: 0) {
                        ForEach(0..<colCount, id: \.self) { colIdx in
                            let label = colIdx < payload.headers.count
                                ? MarkdownInlineRenderer.plainText(from: payload.headers[colIdx])
                                : ""
                            Text(label)
                                .font(.system(size: 12.5, weight: .semibold))
                                .foregroundStyle(MonochromeTokens.inkPrimary)
                                .frame(width: colWidth, alignment: cellAlignment(for: colIdx))
                                .padding(.horizontal, 8)
                                .padding(.vertical, 7)
                        }
                    }
                    .background(MonochromeTokens.surfaceSecondary.opacity(0.35))

                    ForEach(Array(payload.rows.enumerated()), id: \.offset) { rowIdx, row in
                        Rectangle()
                            .fill(MonochromeTokens.hairlineSubtle)
                            .frame(height: MonochromeTokens.hairlineWidth)
                        HStack(spacing: 0) {
                            ForEach(0..<colCount, id: \.self) { colIdx in
                                let label = colIdx < row.count
                                    ? MarkdownInlineRenderer.plainText(from: row[colIdx])
                                    : ""
                                Text(label)
                                    .font(.system(size: 13, weight: .regular))
                                    .monospacedDigit()
                                    .foregroundStyle(MonochromeTokens.inkPrimary)
                                    .frame(width: colWidth, alignment: cellAlignment(for: colIdx))
                                    .padding(.horizontal, 8)
                                    .padding(.vertical, 7)
                            }
                        }
                        .background(rowIdx.isMultiple(of: 2) ? Color.clear : MonochromeTokens.surfaceGrouped.opacity(0.35))
                    }
                }
            }
        }
        .frame(maxWidth: maxWidth, alignment: .leading)
        .background(
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .fill(MonochromeTokens.surfaceElevated)
        )
        .clipShape(RoundedRectangle(cornerRadius: 12, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .strokeBorder(MonochromeTokens.hairlineDefault, lineWidth: MonochromeTokens.hairlineWidth)
        )
    }

    private func cellAlignment(for column: Int) -> Alignment {
        let align = column < payload.alignments.count ? payload.alignments[column] : .none
        switch align {
        case .center: return .center
        case .right: return .trailing
        case .left, .none: return .leading
        }
    }
}
