import AppKit
import FairyCore
import Foundation
import MarkdownParser
import MarkdownView

/// Pure AppKit assistant bubble hosting a single `FairyMacMarkdownStreamView`
/// (`Lakr233/MarkdownView` + `Litext` CoreText + `SwiftMath` LaTeX), unlocking cross-paragraph
/// continuous text selection, LaTeX math rendering, rich GFM tables with native `TableSheetWindow`,
/// syntax-highlighted code blocks, and smooth streaming reveal animations.
@MainActor
public final class AssistantBubbleRowView: NSView {
    public static let maxBubbleWidth: CGFloat = 560
    public static let bubbleCornerRadius: CGFloat = 16
    public static let bubblePaddingH: CGFloat = 14
    public static let bubblePaddingV: CGFloat = 11

    public let session: AppSessionController
    public private(set) var measuredSize: NSSize = NSSize(width: 240, height: 40)

    private let bubbleLayerView = FlippedNSView()
    private let markdownStreamView = FairyMacMarkdownStreamView()

    /// Exposed internally for regression tests verifying flipped coordinate ordering and MarkdownView integration.
    var bubbleContainerForTesting: NSView { bubbleLayerView }
    var markdownStreamViewForTesting: FairyMacMarkdownStreamView { markdownStreamView }

    private var currentMessageID: String = ""
    private var currentMarkdown: String = ""
    private var currentIsStreaming: Bool = false
    private var currentLanguageRevision: UInt64 = UInt64.max
    private var lastLayoutMaxWidth: CGFloat = 0
    private var isInSynchronousConfigure: Bool = false
    private var latestOnAsyncRelayout: (@MainActor () -> Void)?

    public override var isFlipped: Bool { true }

    public init(session: AppSessionController) {
        self.session = session
        super.init(frame: .zero)
        wantsLayer = true
        bubbleLayerView.wantsLayer = true
        bubbleLayerView.layer?.cornerRadius = Self.bubbleCornerRadius
        bubbleLayerView.layer?.cornerCurve = .continuous
        bubbleLayerView.layer?.borderWidth = 0
        bubbleLayerView.layer?.borderColor = nil
        addSubview(bubbleLayerView)

        markdownStreamView.onDocumentApplied = { [weak self] in
            self?.handleStreamDocumentApplied()
        }
        bubbleLayerView.addSubview(markdownStreamView)
        applyAppearanceColors()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    public override func layout() {
        super.layout()
        refreshEmbeddedMarkdownContextViewsAppearance()
    }

    public override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        syncMarkdownAppearanceUnderCurrentDrawingAppearance(relayout: lastLayoutMaxWidth > 0)
    }

    public override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        syncMarkdownAppearanceUnderCurrentDrawingAppearance(relayout: lastLayoutMaxWidth > 0)
    }

    public func configure(
        messageID: String,
        markdown: String,
        isStreaming: Bool,
        maxWidth: CGFloat,
        precomputedResult: MarkdownParser.ParseResult? = nil,
        onAsyncRelayout: @escaping @MainActor () -> Void
    ) {
        latestOnAsyncRelayout = onAsyncRelayout

        let clampedMax = min(Self.maxBubbleWidth, max(180, maxWidth))
        let langRev = session.languageCoordinator.revision
        let contentChanged = (currentMessageID != messageID || currentMarkdown != markdown || currentIsStreaming != isStreaming)
        let widthChanged = abs(clampedMax - lastLayoutMaxWidth) > 0.5
        let languageChanged = currentLanguageRevision != langRev

        if !contentChanged && !widthChanged && !languageChanged {
            return
        }

        currentMessageID = messageID
        currentMarkdown = markdown
        currentIsStreaming = isStreaming
        currentLanguageRevision = langRev
        lastLayoutMaxWidth = clampedMax

        let locale = Locale(identifier: session.languageCoordinator.resolvedBundleCode)
        let resolvedPrecomputed: MarkdownParser.ParseResult?
        if let precomputedResult {
            resolvedPrecomputed = precomputedResult
            if !isStreaming {
                FairyMacMarkdownCache.shared.storeSettled(precomputedResult, for: markdown)
            }
        } else if !isStreaming {
            resolvedPrecomputed = FairyMacMarkdownCache.shared.cachedSettledResult(for: markdown)
        } else {
            resolvedPrecomputed = nil
        }

        isInSynchronousConfigure = true
        defer { isInSynchronousConfigure = false }

        effectiveAppearance.performAsCurrentDrawingAppearance {
            markdownStreamView.configure(
                markdown: markdown,
                messageID: messageID,
                isStreaming: isStreaming,
                theme: FairyMacMarkdownTheme.default,
                locale: locale,
                precomputedResult: resolvedPrecomputed
            )
            layoutBubble(maxWidth: clampedMax)
            refreshEmbeddedMarkdownContextViewsAppearance()
        }
    }

    private func handleStreamDocumentApplied() {
        refreshEmbeddedMarkdownContextViewsAppearance()
        guard !isInSynchronousConfigure, lastLayoutMaxWidth > 0 else { return }
        let oldSize = measuredSize
        layoutBubble(maxWidth: lastLayoutMaxWidth)
        if abs(measuredSize.height - oldSize.height) > 0.5
            || abs(measuredSize.width - oldSize.width) > 0.5 {
            latestOnAsyncRelayout?()
        }
    }

    public func relayout(maxWidth: CGFloat) {
        let clampedMax = min(Self.maxBubbleWidth, max(180, maxWidth))
        if abs(clampedMax - lastLayoutMaxWidth) <= 0.5, measuredSize.height > 0 {
            return
        }
        lastLayoutMaxWidth = clampedMax
        layoutBubble(maxWidth: clampedMax)
    }

    /// Updates prepared content rect for very tall (`> 4096pt`) replies during scroll/layout updates.
    public func updateVisibleRegionForLongContent(visibleRectInRow: CGRect) {
        let rectInStream = CGRect(
            x: visibleRectInRow.minX - frame.minX - markdownStreamView.frame.minX,
            y: visibleRectInRow.minY - frame.minY - markdownStreamView.frame.minY,
            width: visibleRectInRow.width,
            height: visibleRectInRow.height
        )
        markdownStreamView.updateVisibleRegionForLongContent(visibleRectInSelf: rectInStream)
    }

    /// Presents the native `TableSheetWindow` for the first embedded table (used by tests & visual capture).
    @discardableResult
    func presentFirstTableExpandSheet() -> NSWindow? {
        markdownStreamView.presentFirstTableExpandSheet()
    }

    private func syncMarkdownAppearanceUnderCurrentDrawingAppearance(relayout: Bool) {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            applyAppearanceColors()
            markdownStreamView.handleAppearanceChange()
            refreshEmbeddedMarkdownContextViewsAppearance()
            if relayout && lastLayoutMaxWidth > 0 {
                layoutBubble(maxWidth: lastLayoutMaxWidth)
            }
        }
        // Mark needsLayout so layout() re-syncs CodeView.barView AFTER AppKit finishes its
        // top-down viewDidChangeEffectiveAppearance() walk into child CodeView instances.
        needsLayout = true
        needsDisplay = true
        DispatchQueue.main.async { [weak self] in
            self?.refreshEmbeddedMarkdownContextViewsAppearance()
        }
    }

    private func refreshEmbeddedMarkdownContextViewsAppearance() {
        let codeViews = markdownStreamView.embeddedCodeViewsForTesting
        let tableViews = markdownStreamView.embeddedTableViewsForTesting
        guard !codeViews.isEmpty || !tableViews.isEmpty else { return }

        let appearance = effectiveAppearance
        appearance.performAsCurrentDrawingAppearance {
            let codeBg = FairyMacMarkdownTheme.codeBlockBackgroundNS.cgColor
            let codeBarBg = FairyMacMarkdownTheme.codeBlockBarBackgroundNS.cgColor
            CATransaction.begin()
            CATransaction.setDisableActions(true)
            for codeView in codeViews {
                codeView.wantsLayer = true
                codeView.layer?.backgroundColor = codeBg
                if let barView = Self.findEmbeddedCodeBarView(in: codeView) {
                    barView.wantsLayer = true
                    barView.layer?.backgroundColor = codeBarBg
                    barView.needsDisplay = true
                }
                codeView.needsDisplay = true
            }
            CATransaction.commit()

            for tableView in tableViews {
                Self.notifyAppearanceRecursive(tableView)
            }
        }
    }

    private static func findEmbeddedCodeBarView(in codeView: NSView) -> NSView? {
        for child in Mirror(reflecting: codeView).children {
            if let label = child.label,
               label == "barView" || label == "$__lazy_storage_$_barView",
               let view = child.value as? NSView {
                return view
            }
        }
        return codeView.subviews.first(where: { type(of: $0) == NSView.self && $0.wantsLayer })
    }

    private static func notifyAppearanceRecursive(_ view: NSView) {
        view.viewDidChangeEffectiveAppearance()
        view.needsDisplay = true
        for subview in view.subviews {
            notifyAppearanceRecursive(subview)
        }
    }

    private func applyAppearanceColors() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            bubbleLayerView.layer?.backgroundColor = FairyTheme.assistantBubbleNS.cgColor
            bubbleLayerView.layer?.borderWidth = 0
            bubbleLayerView.layer?.borderColor = nil
        }
    }

    private func layoutBubble(maxWidth: CGFloat) {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            applyAppearanceColors()

            let innerMaxWidth = max(120, maxWidth - Self.bubblePaddingH * 2)
            let contentSize = markdownStreamView.resolvedSize(for: innerMaxWidth)
            markdownStreamView.frame = NSRect(
                x: Self.bubblePaddingH,
                y: Self.bubblePaddingV,
                width: contentSize.width,
                height: contentSize.height
            )
            markdownStreamView.layoutSubtreeIfNeeded()
            refreshEmbeddedMarkdownContextViewsAppearance()

            let finalWidth = min(maxWidth, max(64, ceil(contentSize.width) + Self.bubblePaddingH * 2))
            let finalHeight = max(36, ceil(contentSize.height) + Self.bubblePaddingV * 2)
            bubbleLayerView.frame = NSRect(x: 0, y: 0, width: finalWidth, height: finalHeight)
            measuredSize = NSSize(width: finalWidth, height: finalHeight)
        }
    }
}

/// Non-scrolling, selectable, clickable-link AppKit text view retained for `UserBubbleMacView`.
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
