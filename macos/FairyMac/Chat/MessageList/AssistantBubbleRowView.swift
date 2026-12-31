import AppKit
import FairyCore
import Foundation
import QuartzCore
import SwiftUI

/// Renders assistant Markdown blocks into independent AppKit subviews so extremely long
/// replies never exceed the `4096pt` Metal/CoreAnimation texture limit, with syntax highlighting
/// via `FairyCore.NativeHighlighter`, code copy 2s feedback, and wide table horizontal scroll + full-width Sheet.
@MainActor
public final class AssistantBubbleRowView: NSView {
    public static let maxBubbleWidth: CGFloat = 560
    public static let bubbleCornerRadius: CGFloat = 16
    public static let bubblePaddingH: CGFloat = 14
    public static let bubblePaddingV: CGFloat = 11
    public static let blockSpacing: CGFloat = 8

    private struct BlockRenderSignature: Equatable {
        let id: String
        let contentHash: UInt64
        let tokenCount: Int
        let widthBucket: Int
        let isDark: Bool
        let languageRevision: UInt64
    }

    public let session: AppSessionController
    public private(set) var measuredSize: NSSize = NSSize(width: 240, height: 40)
    /// Telemetry counter tracking how many individual block subviews were instantiated (used by P0-2 tests).
    public private(set) var blockViewCreationCount: Int = 0

    private let bubbleLayerView = FlippedNSView()
    private var blockViews: [NSView] = []

    /// Exposed internally for regression tests verifying flipped coordinate ordering.
    var bubbleContainerForTesting: NSView { bubbleLayerView }
    var blockViewsForTesting: [NSView] { blockViews }
    private var renderedSignatures: [BlockRenderSignature] = []
    private var renderedSizes: [NSSize] = []
    private var currentMessageID: String = ""
    private var currentMarkdown: String = ""
    private var currentIsStreaming: Bool = false
    private var currentLanguageRevision: UInt64 = UInt64.max
    private var currentBlocks: [PrecomputedMarkdownBlock] = []
    private var lastLayoutMaxWidth: CGFloat = 0
    private var precomputeTask: Task<Void, Never>?

    public override var isFlipped: Bool { true }

    public init(session: AppSessionController) {
        self.session = session
        super.init(frame: .zero)
        wantsLayer = true
        bubbleLayerView.wantsLayer = true
        bubbleLayerView.layer?.cornerRadius = Self.bubbleCornerRadius
        bubbleLayerView.layer?.cornerCurve = .continuous
        bubbleLayerView.layer?.borderWidth = FairyTheme.hairlineWidth
        addSubview(bubbleLayerView)
        applyAppearanceColors()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    public override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        applyAppearanceColors()
        syncBlockSubviews(maxWidth: max(200, lastLayoutMaxWidth))
    }

    public func configure(
        messageID: String,
        markdown: String,
        isStreaming: Bool,
        maxWidth: CGFloat,
        onAsyncRelayout: @escaping @MainActor () -> Void
    ) {
        let clampedMax = min(Self.maxBubbleWidth, max(180, maxWidth))
        let langRev = session.languageCoordinator.revision
        let contentChanged = (currentMessageID != messageID || currentMarkdown != markdown || currentIsStreaming != isStreaming)
        let widthChanged = abs(clampedMax - lastLayoutMaxWidth) > 0.5
        let languageChanged = currentLanguageRevision != langRev

        if !contentChanged && !widthChanged && !languageChanged && !blockViews.isEmpty {
            return
        }

        currentMessageID = messageID
        currentMarkdown = markdown
        currentIsStreaming = isStreaming
        currentLanguageRevision = langRev
        lastLayoutMaxWidth = clampedMax

        let isDark = FairyTheme.isDarkAppearance(effectiveAppearance)
        let innerWidth = clampedMax - Self.bubblePaddingH * 2

        if currentBlocks.isEmpty || contentChanged {
            let parsed = MarkdownBlockParser.parse(markdown)
            let previousBlocks = currentBlocks
            currentBlocks = parsed.enumerated().map { idx, blk in
                // Reuse existing highlighted tokens for unchanged historical code blocks.
                if idx < previousBlocks.count,
                   previousBlocks[idx].block.contentHash == blk.contentHash,
                   previousBlocks[idx].block.kind == blk.kind {
                    return PrecomputedMarkdownBlock(
                        id: blk.id,
                        blockIndex: idx,
                        block: blk,
                        estimatedHeight: previousBlocks[idx].estimatedHeight,
                        highlightedCodeTokens: previousBlocks[idx].highlightedCodeTokens
                    )
                }
                let tokens: [HighlightToken]?
                if case .codeBlock(let lang, let code, _) = blk.kind {
                    tokens = NativeHighlighter.highlight(code, language: lang)
                } else {
                    tokens = nil
                }
                return PrecomputedMarkdownBlock(
                    id: blk.id,
                    blockIndex: idx,
                    block: blk,
                    estimatedHeight: 24,
                    highlightedCodeTokens: tokens
                )
            }
        }

        syncBlockSubviews(maxWidth: clampedMax)

        guard contentChanged else { return }

        // Warm the background precompute actor cache; ignore estimatedHeight differences when comparing.
        precomputeTask?.cancel()
        precomputeTask = Task { [weak self] in
            let computed = await MarkdownPrecomputeActor.shared.precompute(
                messageID: messageID,
                markdown: markdown,
                isStreaming: isStreaming,
                width: innerWidth,
                isDark: isDark
            )
            guard !Task.isCancelled else { return }
            await MainActor.run { [weak self] in
                guard let self,
                      self.currentMessageID == messageID,
                      self.currentMarkdown == markdown else { return }
                if !Self.blocksContentEqual(self.currentBlocks, computed) {
                    let oldSize = self.measuredSize
                    self.currentBlocks = computed
                    self.syncBlockSubviews(maxWidth: self.lastLayoutMaxWidth)
                    if abs(self.measuredSize.height - oldSize.height) > 0.5 || abs(self.measuredSize.width - oldSize.width) > 0.5 {
                        onAsyncRelayout()
                    }
                }
            }
        }
    }

    public func relayout(maxWidth: CGFloat) {
        let clampedMax = min(Self.maxBubbleWidth, max(180, maxWidth))
        if abs(clampedMax - lastLayoutMaxWidth) <= 0.5 && !blockViews.isEmpty {
            return
        }
        lastLayoutMaxWidth = clampedMax
        syncBlockSubviews(maxWidth: clampedMax)
    }

    private static func blocksContentEqual(
        _ lhs: [PrecomputedMarkdownBlock],
        _ rhs: [PrecomputedMarkdownBlock]
    ) -> Bool {
        guard lhs.count == rhs.count else { return false }
        for (a, b) in zip(lhs, rhs) {
            if a.id != b.id
                || a.blockIndex != b.blockIndex
                || a.block != b.block
                || a.highlightedCodeTokens != b.highlightedCodeTokens {
                return false
            }
        }
        return true
    }

    private func applyAppearanceColors() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            bubbleLayerView.layer?.backgroundColor = FairyTheme.assistantBubbleNS.cgColor
            bubbleLayerView.layer?.borderColor = FairyTheme.hairlineSubtleNS.cgColor
        }
    }

    private func syncBlockSubviews(maxWidth: CGFloat) {
        applyAppearanceColors()

        let innerMaxWidth = max(120, maxWidth - Self.bubblePaddingH * 2)
        let widthBucket = Int((innerMaxWidth * 2.0).rounded())
        let isDark = FairyTheme.isDarkAppearance(effectiveAppearance)
        let langRev = session.languageCoordinator.revision
        var cursorY: CGFloat = Self.bubblePaddingV
        var maxUsedWidth: CGFloat = 0

        if currentBlocks.isEmpty {
            let emptySig = BlockRenderSignature(
                id: "__empty__",
                contentHash: UInt64(bitPattern: Int64(currentMarkdown.hashValue)),
                tokenCount: 0,
                widthBucket: widthBucket,
                isDark: isDark,
                languageRevision: langRev
            )
            if renderedSignatures.count == 1, renderedSignatures[0] == emptySig, let existing = blockViews.first, let size = renderedSizes.first {
                existing.frame = NSRect(x: Self.bubblePaddingH, y: cursorY, width: size.width, height: size.height)
                maxUsedWidth = max(maxUsedWidth, size.width)
                cursorY += size.height
            } else {
                for view in blockViews { view.removeFromSuperview() }
                blockViews.removeAll(keepingCapacity: true)
                renderedSignatures.removeAll(keepingCapacity: true)
                renderedSizes.removeAll(keepingCapacity: true)

                let emptyLabel = makeReadOnlyTextView(
                    attributed: NSAttributedString(
                        string: currentMarkdown,
                        attributes: MarkdownAttributedBuilder.baseAttributes(isDark: isDark)
                    ),
                    maxWidth: innerMaxWidth
                )
                let size = emptyLabel.intrinsicSize
                emptyLabel.frame = NSRect(x: Self.bubblePaddingH, y: cursorY, width: size.width, height: size.height)
                bubbleLayerView.addSubview(emptyLabel)
                blockViews.append(emptyLabel)
                renderedSignatures.append(emptySig)
                renderedSizes.append(size)
                blockViewCreationCount += 1
                maxUsedWidth = max(maxUsedWidth, size.width)
                cursorY += size.height
            }
        } else {
            // Trim extra trailing views if block count shrank.
            while blockViews.count > currentBlocks.count {
                blockViews.removeLast().removeFromSuperview()
                if renderedSignatures.count > currentBlocks.count { renderedSignatures.removeLast() }
                if renderedSizes.count > currentBlocks.count { renderedSizes.removeLast() }
            }

            for (idx, item) in currentBlocks.enumerated() {
                if idx > 0 {
                    cursorY += Self.blockSpacing
                }
                let sig = BlockRenderSignature(
                    id: item.id,
                    contentHash: item.block.contentHash,
                    tokenCount: item.highlightedCodeTokens?.count ?? 0,
                    widthBucket: widthBucket,
                    isDark: isDark,
                    languageRevision: langRev
                )
                if idx < blockViews.count, idx < renderedSignatures.count, renderedSignatures[idx] == sig {
                    let size = renderedSizes[idx]
                    blockViews[idx].frame = NSRect(x: Self.bubblePaddingH, y: cursorY, width: size.width, height: size.height)
                    maxUsedWidth = max(maxUsedWidth, size.width)
                    cursorY += size.height
                } else {
                    let (view, size) = makeBlockView(item, maxWidth: innerMaxWidth, isDark: isDark)
                    blockViewCreationCount += 1
                    view.frame = NSRect(x: Self.bubblePaddingH, y: cursorY, width: size.width, height: size.height)
                    if idx < blockViews.count {
                        blockViews[idx].removeFromSuperview()
                        blockViews[idx] = view
                        renderedSignatures[idx] = sig
                        renderedSizes[idx] = size
                    } else {
                        blockViews.append(view)
                        renderedSignatures.append(sig)
                        renderedSizes.append(size)
                    }
                    bubbleLayerView.addSubview(view)
                    maxUsedWidth = max(maxUsedWidth, size.width)
                    cursorY += size.height
                }
            }
        }

        cursorY += Self.bubblePaddingV
        let finalWidth = min(maxWidth, max(64, ceil(maxUsedWidth) + Self.bubblePaddingH * 2))
        let finalHeight = max(36, ceil(cursorY))
        bubbleLayerView.frame = NSRect(x: 0, y: 0, width: finalWidth, height: finalHeight)
        measuredSize = NSSize(width: finalWidth, height: finalHeight)
    }

    private func makeBlockView(
        _ item: PrecomputedMarkdownBlock,
        maxWidth: CGFloat,
        isDark: Bool
    ) -> (NSView, NSSize) {
        switch item.block.kind {
        case .codeBlock(let language, let code, _):
            let codeView = CodeBlockMacView(
                language: language,
                code: code,
                tokens: item.highlightedCodeTokens ?? NativeHighlighter.highlight(code, language: language),
                l10n: session.languageCoordinator,
                width: maxWidth
            )
            return (codeView, NSSize(width: maxWidth, height: codeView.measuredHeight))

        case .table(let headers, let alignments, let rows):
            let tableView = MarkdownTableMacView(
                headers: headers,
                alignments: alignments,
                rows: rows,
                l10n: session.languageCoordinator,
                maxWidth: maxWidth
            )
            return (tableView, NSSize(width: maxWidth, height: tableView.measuredHeight))

        case .thematicBreak:
            let sep = HairlineSeparatorNSView()
            return (sep, NSSize(width: maxWidth, height: 1))

        default:
            let attr = MarkdownAttributedBuilder.attributedString(for: item.block, isDark: isDark)
            let tv = makeReadOnlyTextView(attributed: attr, maxWidth: maxWidth)
            return (tv, tv.intrinsicSize)
        }
    }

    private func makeReadOnlyTextView(attributed: NSAttributedString, maxWidth: CGFloat) -> StaticSelectableTextView {
        let tv = StaticSelectableTextView(attributedString: attributed, maxWidth: maxWidth)
        return tv
    }

    /// Presents the full-width table preview sheet for the first table block (used by tests & visual capture).
    @discardableResult
    func presentFirstTableExpandSheet() -> NSWindow? {
        for view in blockViews {
            if let table = view as? MarkdownTableMacView {
                return table.presentExpandSheet()
            }
        }
        return nil
    }
}

/// Appearance-aware 1pt horizontal rule inside assistant Markdown bubbles.
@MainActor
private final class HairlineSeparatorNSView: NSView {
    override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        wantsLayer = true
        applyColors()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        applyColors()
    }

    private func applyColors() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            layer?.backgroundColor = FairyTheme.hairlineDefaultNS.cgColor
        }
    }
}

/// Non-scrolling, selectable, clickable-link AppKit text view for a single Markdown block.
@MainActor
final class StaticSelectableTextView: NSTextView {
    private(set) var intrinsicSize: NSSize = .zero

    init(attributedString: NSAttributedString, maxWidth: CGFloat) {
        let textStorage = NSTextStorage(attributedString: attributedString)
        let layoutManager = NSLayoutManager()
        let container = NSTextContainer(size: NSSize(width: maxWidth, height: .greatestFiniteMagnitude))
        container.lineFragmentPadding = 0
        layoutManager.addTextContainer(container)
        textStorage.addLayoutManager(layoutManager)

        super.init(frame: .zero, textContainer: container)
        isEditable = false
        isSelectable = true
        drawsBackground = false
        isRichText = true
        importsGraphics = false
        isHorizontallyResizable = false
        isVerticallyResizable = false
        textContainerInset = .zero
        focusRingType = .none
        linkTextAttributes = [
            .foregroundColor: FairyTheme.inkPrimaryNS,
            .underlineStyle: NSUnderlineStyle.single.rawValue,
            .cursor: NSCursor.pointingHand,
        ]

        layoutManager.ensureLayout(for: container)
        let used = layoutManager.usedRect(for: container)
        intrinsicSize = NSSize(width: min(maxWidth, ceil(used.width) + 2), height: max(18, ceil(used.height) + 2))
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }
}

/// Syntax-highlighted code block card with language header and 2-second copy feedback.
@MainActor
final class CodeBlockMacView: NSView {
    let measuredHeight: CGFloat
    private let code: String
    private let l10n: LanguageCoordinator
    private let copyButton = NSButton(title: "", target: nil, action: nil)
    private let hairline = NSView()
    private var resetCopyTask: Task<Void, Never>?

    var hairlineLayerForTesting: CALayer? { hairline.layer }

    override var isFlipped: Bool { true }

    init(
        language: String?,
        code: String,
        tokens: [HighlightToken],
        l10n: LanguageCoordinator,
        width: CGFloat
    ) {
        self.code = code
        self.l10n = l10n

        let headerHeight: CGFloat = 30
        let codeFont = NSFont.monospacedSystemFont(ofSize: 12.5, weight: .regular)
        let highlighted = MarkdownAttributedBuilder.highlightedCode(code: code, tokens: tokens, font: codeFont)

        // Unconstrained text container width (`greatestFiniteMagnitude` + `widthTracksTextView = false`)
        // so long code lines never soft-wrap and horizontal scrolling works natively.
        let visibleScrollWidth = max(100, width - 24)
        let textStorage = NSTextStorage(attributedString: highlighted)
        let layoutManager = NSLayoutManager()
        let textContainer = NSTextContainer(
            size: NSSize(width: CGFloat.greatestFiniteMagnitude, height: CGFloat.greatestFiniteMagnitude)
        )
        textContainer.widthTracksTextView = false
        textContainer.lineFragmentPadding = 0
        layoutManager.addTextContainer(textContainer)
        textStorage.addLayoutManager(layoutManager)

        layoutManager.ensureLayout(for: textContainer)
        let usedRect = layoutManager.usedRect(for: textContainer)
        let contentWidth = max(visibleScrollWidth, ceil(usedRect.width) + 6)
        let contentHeight = max(24, ceil(usedRect.height) + 4)

        let codeTextView = NSTextView(
            frame: NSRect(x: 0, y: 0, width: contentWidth, height: contentHeight),
            textContainer: textContainer
        )
        codeTextView.isEditable = false
        codeTextView.isSelectable = true
        codeTextView.drawsBackground = false
        codeTextView.isRichText = true
        codeTextView.importsGraphics = false
        codeTextView.isHorizontallyResizable = true
        codeTextView.isVerticallyResizable = false
        codeTextView.maxSize = NSSize(width: CGFloat.greatestFiniteMagnitude, height: contentHeight)
        codeTextView.textContainerInset = .zero
        codeTextView.focusRingType = .none

        self.measuredHeight = headerHeight + contentHeight + 18

        super.init(frame: NSRect(x: 0, y: 0, width: width, height: measuredHeight))
        wantsLayer = true
        layer?.cornerRadius = 10
        layer?.cornerCurve = .continuous
        layer?.borderWidth = FairyTheme.hairlineWidth
        applyColors()

        let langLabel = NSTextField(labelWithString: (language?.isEmpty == false ? language! : "text").lowercased())
        langLabel.font = NSFont.monospacedSystemFont(ofSize: 11, weight: .medium)
        langLabel.textColor = FairyTheme.inkMutedNS
        langLabel.frame = NSRect(x: 12, y: 7, width: max(80, width - 110), height: 16)
        addSubview(langLabel)

        copyButton.isBordered = false
        copyButton.font = NSFont.systemFont(ofSize: 11.5, weight: .medium)
        copyButton.contentTintColor = FairyTheme.inkSecondaryNS
        copyButton.title = l10n.localized("chat.code.copy")
        copyButton.target = self
        copyButton.action = #selector(handleCopy)
        copyButton.frame = NSRect(x: width - 92, y: 4, width: 82, height: 22)
        copyButton.alignment = .right
        addSubview(copyButton)

        hairline.frame = NSRect(x: 0, y: headerHeight, width: width, height: FairyTheme.hairlineWidth)
        hairline.wantsLayer = true
        addSubview(hairline)
        applyColors()

        let scroll = NSScrollView(frame: NSRect(x: 12, y: headerHeight + 8, width: visibleScrollWidth, height: contentHeight + 4))
        scroll.drawsBackground = false
        scroll.hasHorizontalScroller = true
        scroll.hasVerticalScroller = false
        scroll.autohidesScrollers = true
        scroll.documentView = codeTextView
        addSubview(scroll)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        applyColors()
    }

    private func applyColors() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            layer?.backgroundColor = FairyTheme.codeBlockBgNS.cgColor
            layer?.borderColor = FairyTheme.hairlineSubtleNS.cgColor
            hairline.layer?.backgroundColor = FairyTheme.hairlineSubtleNS.cgColor
        }
    }

    @objc private func handleCopy() {
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(code, forType: .string)
        copyButton.title = l10n.localized("chat.code.copied")
        copyButton.contentTintColor = FairyTheme.semanticSuccessNS

        resetCopyTask?.cancel()
        resetCopyTask = Task { @MainActor [weak self] in
            try? await Task.sleep(nanoseconds: 2_000_000_000)
            guard let self, !Task.isCancelled else { return }
            self.copyButton.title = self.l10n.localized("chat.code.copy")
            self.copyButton.contentTintColor = FairyTheme.inkSecondaryNS
        }
    }
}

/// Pure layout calculator for GFM Markdown tables supporting natural column sizing
/// and wrapped multi-line row height measurement so cells never clip or truncate.
struct MarkdownTableLayout: Equatable {
    static let headerBarHeight: CGFloat = 28
    static let cellHorizontalPadding: CGFloat = 10
    static let cellVerticalPadding: CGFloat = 7
    static let minColumnWidth: CGFloat = 88
    static let maxColumnWidth: CGFloat = 240
    static let minRowHeight: CGFloat = 34
    static let maxInlineCardHeight: CGFloat = 380

    let columnWidths: [CGFloat]
    let headerHeight: CGFloat
    let rowHeights: [CGFloat]
    let totalWidth: CGFloat
    let totalHeight: CGFloat
    let measuredCardHeight: CGFloat

    static func calculate(
        headers: [[MarkdownInline]],
        rows: [[[MarkdownInline]]],
        maxWidth: CGFloat,
        maxColumnWidth: CGFloat = maxColumnWidth
    ) -> MarkdownTableLayout {
        let colCount = max(1, max(headers.count, rows.map(\.count).max() ?? 1))
        let headerFont = NSFont.systemFont(ofSize: 12.5, weight: .semibold)
        let bodyFont = NSFont.systemFont(ofSize: 12.5, weight: .regular)
        let horizontalInset = cellHorizontalPadding * 2

        var naturalWidths = Array(repeating: minColumnWidth, count: colCount)
        for col in 0..<colCount {
            if col < headers.count {
                let text = MarkdownAttributedBuilder.plainText(for: headers[col])
                let w = ceil((text as NSString).size(withAttributes: [.font: headerFont]).width) + horizontalInset + 4
                naturalWidths[col] = max(naturalWidths[col], min(maxColumnWidth, w))
            }
            for row in rows where col < row.count {
                let text = MarkdownAttributedBuilder.plainText(for: row[col])
                let w = ceil((text as NSString).size(withAttributes: [.font: bodyFont]).width) + horizontalInset + 4
                naturalWidths[col] = max(naturalWidths[col], min(maxColumnWidth, w))
            }
        }

        let naturalSum = naturalWidths.reduce(0, +)
        let targetWidth = max(maxWidth, 160)
        let columnWidths: [CGFloat]
        if naturalSum < targetWidth {
            let extra = targetWidth - naturalSum
            let share = extra / CGFloat(colCount)
            columnWidths = naturalWidths.map { floor($0 + share) }
        } else {
            columnWidths = naturalWidths.map { ceil($0) }
        }

        let totalWidth = max(targetWidth, columnWidths.reduce(0, +))

        func measureRowHeight(cells: [[MarkdownInline]], font: NSFont) -> CGFloat {
            var tallest = minRowHeight
            let para = NSMutableParagraphStyle()
            para.lineBreakMode = .byWordWrapping
            para.lineSpacing = 2.5
            let attrs: [NSAttributedString.Key: Any] = [.font: font, .paragraphStyle: para]
            for col in 0..<colCount {
                let text = col < cells.count ? MarkdownAttributedBuilder.plainText(for: cells[col]) : ""
                guard !text.isEmpty else { continue }
                let textW = max(36, columnWidths[col] - horizontalInset)
                let rect = (text as NSString).boundingRect(
                    with: NSSize(width: textW, height: .greatestFiniteMagnitude),
                    options: [.usesLineFragmentOrigin, .usesFontLeading],
                    attributes: attrs
                )
                let h = ceil(rect.height) + cellVerticalPadding * 2 + 2
                tallest = max(tallest, h)
            }
            return tallest
        }

        let headerHeight = measureRowHeight(cells: headers, font: headerFont)
        let rowHeights = rows.map { measureRowHeight(cells: $0, font: bodyFont) }
        let dividerTotal = CGFloat(1 + max(0, rows.count - 1))
        let totalHeight = headerHeight + rowHeights.reduce(0, +) + dividerTotal + 2
        let measuredCardHeight = min(maxInlineCardHeight, headerBarHeight + totalHeight + 4)

        return MarkdownTableLayout(
            columnWidths: columnWidths,
            headerHeight: headerHeight,
            rowHeights: rowHeights,
            totalWidth: totalWidth,
            totalHeight: totalHeight,
            measuredCardHeight: measuredCardHeight
        )
    }
}

/// Horizontally scrollable GFM table card with top-right "Expand Full Width" modal Sheet button.
@MainActor
final class MarkdownTableMacView: NSView {
    static let sheetDefaultSize = NSSize(width: 820, height: 480)
    static let sheetMinSize = NSSize(width: 680, height: 380)

    let measuredHeight: CGFloat
    let tableLayout: MarkdownTableLayout
    private let headers: [[MarkdownInline]]
    private let alignments: [MarkdownTableAlignment]
    private let rows: [[[MarkdownInline]]]
    private let l10n: LanguageCoordinator

    override var isFlipped: Bool { true }

    init(
        headers: [[MarkdownInline]],
        alignments: [MarkdownTableAlignment],
        rows: [[[MarkdownInline]]],
        l10n: LanguageCoordinator,
        maxWidth: CGFloat
    ) {
        self.headers = headers
        self.alignments = alignments
        self.rows = rows
        self.l10n = l10n

        let layout = MarkdownTableLayout.calculate(headers: headers, rows: rows, maxWidth: maxWidth)
        self.tableLayout = layout
        self.measuredHeight = layout.measuredCardHeight

        super.init(frame: NSRect(x: 0, y: 0, width: maxWidth, height: measuredHeight))
        wantsLayer = true
        layer?.cornerRadius = 10
        layer?.cornerCurve = .continuous
        layer?.borderWidth = FairyTheme.hairlineWidth
        applyColors()

        let expandButton = NSButton(
            title: l10n.localized("chat.table.expand_full_width"),
            target: self,
            action: #selector(handleExpandSheet)
        )
        expandButton.isBordered = false
        expandButton.font = NSFont.systemFont(ofSize: 11.5, weight: .medium)
        expandButton.contentTintColor = FairyTheme.inkSecondaryNS
        expandButton.alignment = .right
        expandButton.frame = NSRect(x: maxWidth - 156, y: 3, width: 146, height: 22)
        addSubview(expandButton)

        let hosting = NSHostingView(
            rootView: MarkdownTableGridSwiftUIView(
                headers: headers,
                alignments: alignments,
                rows: rows,
                layout: layout
            )
        )
        let headerBarHeight = MarkdownTableLayout.headerBarHeight
        let scrollHeight = measuredHeight - headerBarHeight
        let scroll = NSScrollView(frame: NSRect(x: 0, y: headerBarHeight, width: maxWidth, height: scrollHeight))
        scroll.drawsBackground = false
        scroll.hasHorizontalScroller = layout.totalWidth > maxWidth + 1
        scroll.hasVerticalScroller = layout.totalHeight > scrollHeight + 1
        scroll.autohidesScrollers = true
        hosting.frame = NSRect(x: 0, y: 0, width: layout.totalWidth, height: layout.totalHeight)
        scroll.documentView = hosting
        addSubview(scroll)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        applyColors()
    }

    private func applyColors() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            layer?.backgroundColor = FairyTheme.surfaceElevatedNS.cgColor
            layer?.borderColor = FairyTheme.hairlineSubtleNS.cgColor
        }
    }

    @objc private func handleExpandSheet() {
        _ = presentExpandSheet()
    }

    @discardableResult
    func presentExpandSheet() -> NSWindow? {
        guard let parentWindow = window, parentWindow.attachedSheet == nil else { return nil }
        let sheetSize = Self.sheetDefaultSize
        let sheetLayout = MarkdownTableLayout.calculate(
            headers: headers,
            rows: rows,
            maxWidth: sheetSize.width - 32,
            maxColumnWidth: 320
        )

        let sheet = NSWindow(
            contentRect: NSRect(origin: .zero, size: sheetSize),
            styleMask: [.titled, .closable, .resizable],
            backing: .buffered,
            defer: false
        )
        sheet.title = l10n.localized("chat.table.sheet_title")
        sheet.minSize = Self.sheetMinSize
        sheet.isReleasedWhenClosed = false
        sheet.appearance = parentWindow.effectiveAppearance

        let closeTitle = l10n.localized("common.close")
        let sheetRoot = VStack(spacing: 0) {
            ScrollView([.horizontal, .vertical]) {
                MarkdownTableGridSwiftUIView(
                    headers: headers,
                    alignments: alignments,
                    rows: rows,
                    layout: sheetLayout
                )
                .frame(minWidth: sheetLayout.totalWidth, alignment: .topLeading)
                .padding(16)
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)

            Divider().overlay(FairyTheme.hairlineSubtle)

            HStack {
                Spacer()
                Button(closeTitle) { [weak parentWindow, weak sheet] in
                    guard let sheet else { return }
                    if let parentWindow {
                        parentWindow.endSheet(sheet)
                    } else {
                        sheet.orderOut(nil)
                    }
                }
                .keyboardShortcut(.cancelAction)
                .controlSize(.regular)
            }
            .padding(.horizontal, 16)
            .padding(.vertical, 10)
        }
        .frame(
            minWidth: Self.sheetMinSize.width,
            idealWidth: sheetSize.width,
            minHeight: Self.sheetMinSize.height,
            idealHeight: sheetSize.height
        )
        .background(FairyTheme.surfaceCanvas)

        let hosting = NSHostingController(rootView: sheetRoot)
        hosting.sizingOptions = []
        sheet.contentViewController = hosting
        sheet.setContentSize(sheetSize)

        parentWindow.beginSheet(sheet) { [weak sheet] _ in
            sheet?.orderOut(nil)
            sheet?.contentViewController = nil
            sheet?.close()
        }
        return sheet
    }
}

private struct MarkdownTableGridSwiftUIView: View {
    let headers: [[MarkdownInline]]
    let alignments: [MarkdownTableAlignment]
    let rows: [[[MarkdownInline]]]
    let layout: MarkdownTableLayout

    private var columnCount: Int {
        layout.columnWidths.count
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(alignment: .center, spacing: 0) {
                ForEach(0..<columnCount, id: \.self) { col in
                    let cellText = col < headers.count ? MarkdownAttributedBuilder.plainText(for: headers[col]) : ""
                    Text(cellText)
                        .font(.system(size: 12.5, weight: .semibold))
                        .foregroundStyle(FairyTheme.inkPrimary)
                        .multilineTextAlignment(textAlignment(for: col))
                        .fixedSize(horizontal: false, vertical: true)
                        .padding(.horizontal, MarkdownTableLayout.cellHorizontalPadding)
                        .padding(.vertical, MarkdownTableLayout.cellVerticalPadding)
                        .frame(
                            width: layout.columnWidths[col],
                            alignment: swiftUIAlignment(for: col)
                        )
                }
            }
            .frame(minHeight: layout.headerHeight)
            .background(FairyTheme.modalWell)

            Divider().overlay(FairyTheme.hairlineSubtle)

            ForEach(Array(rows.enumerated()), id: \.offset) { rowIdx, row in
                HStack(alignment: .center, spacing: 0) {
                    ForEach(0..<columnCount, id: \.self) { col in
                        let cellText = col < row.count ? MarkdownAttributedBuilder.plainText(for: row[col]) : ""
                        Text(cellText)
                            .font(.system(size: 12.5, weight: .regular))
                            .foregroundStyle(FairyTheme.inkPrimary)
                            .multilineTextAlignment(textAlignment(for: col))
                            .fixedSize(horizontal: false, vertical: true)
                            .padding(.horizontal, MarkdownTableLayout.cellHorizontalPadding)
                            .padding(.vertical, MarkdownTableLayout.cellVerticalPadding)
                            .frame(
                                width: layout.columnWidths[col],
                                alignment: swiftUIAlignment(for: col)
                            )
                    }
                }
                .frame(minHeight: rowIdx < layout.rowHeights.count ? layout.rowHeights[rowIdx] : MarkdownTableLayout.minRowHeight)
                .background(rowIdx.isMultiple(of: 2) ? Color.clear : FairyTheme.inkFillHover.opacity(0.45))

                if rowIdx + 1 < rows.count {
                    Divider().overlay(FairyTheme.hairlineSubtle)
                }
            }
        }
    }

    private func swiftUIAlignment(for col: Int) -> Alignment {
        guard col < alignments.count else { return .leading }
        switch alignments[col] {
        case .center: return .center
        case .right: return .trailing
        default: return .leading
        }
    }

    private func textAlignment(for col: Int) -> TextAlignment {
        guard col < alignments.count else { return .leading }
        switch alignments[col] {
        case .center: return .center
        case .right: return .trailing
        default: return .leading
        }
    }
}

/// Pure AppKit `NSAttributedString` renderer for `FairyCore.MarkdownBlock` and `NativeHighlighter` tokens.
public enum MarkdownAttributedBuilder {
    public static func baseAttributes(isDark: Bool) -> [NSAttributedString.Key: Any] {
        let paragraph = NSMutableParagraphStyle()
        paragraph.lineSpacing = 3.5
        return [
            .font: NSFont.systemFont(ofSize: 13.5, weight: .regular),
            .foregroundColor: FairyTheme.inkPrimaryNS,
            .paragraphStyle: paragraph,
        ]
    }

    public static func attributedString(for block: MarkdownBlock, isDark: Bool) -> NSAttributedString {
        switch block.kind {
        case .heading(let level, let inlines):
            let size: CGFloat = level == 1 ? 18 : (level == 2 ? 16 : 14.5)
            let font = NSFont.systemFont(ofSize: size, weight: .semibold)
            return renderInlines(inlines, baseFont: font, color: FairyTheme.inkPrimaryNS)

        case .paragraph(let inlines):
            return renderInlines(
                inlines,
                baseFont: NSFont.systemFont(ofSize: 13.5, weight: .regular),
                color: FairyTheme.inkPrimaryNS
            )

        case .list(let ordered, let startNumber, let items):
            let out = NSMutableAttributedString()
            let font = NSFont.systemFont(ofSize: 13.5, weight: .regular)
            for (idx, item) in items.enumerated() {
                if idx > 0 { out.append(NSAttributedString(string: "\n")) }
                let indent = String(repeating: "  ", count: item.indentLevel)
                let marker: String
                if let checked = item.checked {
                    marker = checked ? "[x] " : "[ ] "
                } else if ordered {
                    marker = "\(startNumber + idx). "
                } else {
                    marker = "• "
                }
                let prefix = NSAttributedString(
                    string: indent + marker,
                    attributes: [.font: font, .foregroundColor: FairyTheme.inkSecondaryNS]
                )
                out.append(prefix)
                out.append(renderInlines(item.inlines, baseFont: font, color: FairyTheme.inkPrimaryNS))
            }
            return out

        case .blockquote(let inner):
            let out = NSMutableAttributedString()
            for (idx, child) in inner.enumerated() {
                if idx > 0 { out.append(NSAttributedString(string: "\n")) }
                let chunk = NSMutableAttributedString(attributedString: attributedString(for: child, isDark: isDark))
                let fullRange = NSRange(location: 0, length: chunk.length)
                let style = NSMutableParagraphStyle()
                style.headIndent = 12
                style.firstLineHeadIndent = 12
                style.lineSpacing = 3
                chunk.addAttributes([
                    .foregroundColor: FairyTheme.inkSecondaryNS,
                    .paragraphStyle: style,
                ], range: fullRange)
                out.append(chunk)
            }
            return out

        case .codeBlock(_, let code, _):
            return NSAttributedString(
                string: code,
                attributes: [
                    .font: NSFont.monospacedSystemFont(ofSize: 12.5, weight: .regular),
                    .foregroundColor: FairyTheme.inkPrimaryNS,
                ]
            )

        case .table(let headers, _, let rows):
            let text = ([headers] + rows)
                .map { row in row.map { plainText(for: $0) }.joined(separator: " | ") }
                .joined(separator: "\n")
            return NSAttributedString(string: text, attributes: baseAttributes(isDark: isDark))

        case .thematicBreak:
            return NSAttributedString(string: "")
        }
    }

    public static func renderInlines(
        _ inlines: [MarkdownInline],
        baseFont: NSFont,
        color: NSColor
    ) -> NSAttributedString {
        let out = NSMutableAttributedString()
        let paragraph = NSMutableParagraphStyle()
        paragraph.lineSpacing = 3.5

        for inline in inlines {
            switch inline {
            case .text(let s):
                out.append(NSAttributedString(
                    string: s,
                    attributes: [.font: baseFont, .foregroundColor: color, .paragraphStyle: paragraph]
                ))
            case .strong(let children):
                let boldFont = NSFontManager.shared.convert(baseFont, toHaveTrait: .boldFontMask)
                out.append(renderInlines(children, baseFont: boldFont, color: color))
            case .emphasis(let children):
                let italicFont = NSFontManager.shared.convert(baseFont, toHaveTrait: .italicFontMask)
                out.append(renderInlines(children, baseFont: italicFont, color: color))
            case .strikethrough(let children):
                let sub = NSMutableAttributedString(attributedString: renderInlines(children, baseFont: baseFont, color: FairyTheme.inkMutedNS))
                sub.addAttribute(.strikethroughStyle, value: NSUnderlineStyle.single.rawValue, range: NSRange(location: 0, length: sub.length))
                out.append(sub)
            case .code(let code):
                out.append(NSAttributedString(
                    string: " \(code) ",
                    attributes: [
                        .font: NSFont.monospacedSystemFont(ofSize: max(11.5, baseFont.pointSize - 1), weight: .regular),
                        .foregroundColor: color,
                        .backgroundColor: FairyTheme.inlineCodeNS,
                    ]
                ))
            case .link(let label, let destination):
                let sub = NSMutableAttributedString(attributedString: renderInlines(label, baseFont: baseFont, color: color))
                if MarkdownBlockParser.isSafeLinkDestination(destination), let url = URL(string: destination) {
                    sub.addAttributes([
                        .link: url,
                        .underlineStyle: NSUnderlineStyle.single.rawValue,
                    ], range: NSRange(location: 0, length: sub.length))
                }
                out.append(sub)
            case .softBreak, .hardBreak:
                out.append(NSAttributedString(string: "\n", attributes: [.font: baseFont]))
            }
        }
        return out
    }

    public static func plainText(for inlines: [MarkdownInline]) -> String {
        inlines.map { inline in
            switch inline {
            case .text(let s), .code(let s): return s
            case .strong(let c), .emphasis(let c), .strikethrough(let c), .link(let c, _):
                return plainText(for: c)
            case .softBreak, .hardBreak:
                return " "
            }
        }.joined()
    }

    public static func highlightedCode(code: String, tokens: [HighlightToken], font: NSFont) -> NSAttributedString {
        let out = NSMutableAttributedString()
        let style = NSMutableParagraphStyle()
        style.lineSpacing = 3
        for token in tokens {
            let slice = String(code[token.range])
            out.append(NSAttributedString(
                string: slice,
                attributes: [
                    .font: font,
                    .foregroundColor: color(for: token.kind),
                    .paragraphStyle: style,
                ]
            ))
        }
        return out
    }

    private static func color(for kind: HighlightTokenKind) -> NSColor {
        switch kind {
        case .plain, .punctuation, .operator:
            return FairyTheme.inkPrimaryNS
        case .keyword:
            return NSColor(name: nil) { app in
                FairyTheme.isDarkAppearance(app)
                    ? NSColor(srgbRed: 0.84, green: 0.54, blue: 0.96, alpha: 1)
                    : NSColor(srgbRed: 0.56, green: 0.16, blue: 0.68, alpha: 1)
            }
        case .type, .function:
            return NSColor(name: nil) { app in
                FairyTheme.isDarkAppearance(app)
                    ? NSColor(srgbRed: 0.55, green: 0.78, blue: 0.98, alpha: 1)
                    : NSColor(srgbRed: 0.11, green: 0.42, blue: 0.72, alpha: 1)
            }
        case .string:
            return FairyTheme.semanticSuccessNS
        case .number, .property:
            return FairyTheme.semanticWarningNS
        case .comment:
            return FairyTheme.inkMutedNS
        case .diffAdded:
            return FairyTheme.semanticSuccessNS
        case .diffRemoved:
            return FairyTheme.semanticDangerNS
        case .diffHeader:
            return FairyTheme.inkSecondaryNS
        }
    }
}
