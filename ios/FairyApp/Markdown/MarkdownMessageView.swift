import FairyCore
import Litext
import LitextAnimation
import MarkdownParser
import MarkdownView
import SwiftUI
import UIKit

/// Production UIKit `MarkdownStreamView` subclass for Fairy iOS assistant messages.
/// - Sets explicit monochrome `selectionBackground` and `textLabelView.linkHighlightColor`.
/// - Overrides `decorate(inlineText:theme:)` (with stable `inlineDecorationCacheKey`) and
///   `applyDocument(_:newContextViews:animated:)` to style `.link` with a single `inkMuted` underline,
///   replace `*emphasis*` thick underline with true `theme.fonts.italic`, and trim trailing newlines.
/// - Enables `textLabelView.tiledDrawing` (`4096pt` threshold) for memory-safe long replies.
/// - Rebuilds `MarkdownContent` and invalidates render cache on `UITraitUserInterfaceStyle` and
///   `WindowAppearanceAnchor` updates so `SwiftMath` `MTMathImage` bitmaps re-bake for Light/Dark.
/// - Disables `LTXFadeInAnimator` and `contextViewFadeDuration` when Reduce Motion is enabled,
///   and routes all historical messages directly through `setContentImmediately`.
/// - Enforces `FairyMarkdownLinkPolicy` on every link tap.
@MainActor
public final class FairyMarkdownStreamView: MarkdownStreamView {
    private enum InlineDecorationCacheKey: Hashable { case fairyIOS }

    public static let revealDuration: TimeInterval = 0.35
    public static let revealConfiguration = LTXFadeInAnimator.Configuration(
        duration: revealDuration,
        stagger: LTXStaggerSchedule(interval: 0.018, maxTotalDelay: 0.20),
        curve: .linear,
        maxBatches: 32
    )

    override public var inlineDecorationCacheKey: AnyHashable? {
        AnyHashable(InlineDecorationCacheKey.fairyIOS)
    }

    /// Optional hook used by tests or callers to intercept safe link openings.
    public var onOpenSafeURL: ((URL) -> Void)?

    /// Injectable Reduce Motion provider (defaults to `UIAccessibility.isReduceMotionEnabled`).
    public var reduceMotionProvider: () -> Bool = { UIAccessibility.isReduceMotionEnabled } {
        didSet {
            applyReduceMotionPreference()
        }
    }

    /// Exposed for regression testing of the end-of-stream animation guard.
    public private(set) var finishesStreamWhenStill: Bool = false

    /// Indicates whether the current rendered document contains full-width embedded blocks
    /// (code blocks, tables, or thematic breaks) that should expand to the available width.
    public private(set) var hasFullWidthBlock: Bool = false

    /// Count of SwiftMath / appearance-driven `MarkdownContent` rebuilds (exposed for tests).
    public private(set) var appearanceRebuildCount: Int = 0

    private var representedIdentity: AnyHashable?
    private var representedMarkdown: String?
    private var representedTheme: MarkdownTheme?
    private var representedLocaleIdentifier: String?
    private var representedParseResult: MarkdownParser.ParseResult?
    private var representedUserInterfaceStyle: UIUserInterfaceStyle = .unspecified
    private var revealObservation: NSKeyValueObservation?
    private nonisolated(unsafe) var appearanceObserver: NSObjectProtocol?
    private nonisolated(unsafe) var reduceMotionObserver: NSObjectProtocol?
    private var spokenTextIsCurrent = false

    public convenience init() {
        self.init(viewProvider: ReusableViewProvider())
    }

    override public init(viewProvider: ReusableViewProvider) {
        super.init(viewProvider: viewProvider)
        theme = FairyIOSMarkdownTheme.default
        throttleInterval = 1.0 / 60.0
        defersLayoutDuringContentUpdate = true
        textLabelView.tiledDrawing = .init()
        textLabelView.linkHighlightColor = FairyIOSMarkdownTheme.linkHighlightBackgroundUI
        textLabelView.selectionBackgroundColor = FairyIOSMarkdownTheme.selectionBackgroundUI
        applyReduceMotionPreference()

        setContentHuggingPriority(.required, for: .vertical)
        setContentCompressionResistancePriority(.required, for: .vertical)
        setContentHuggingPriority(.defaultLow, for: .horizontal)
        setContentCompressionResistancePriority(.defaultLow, for: .horizontal)

        linkHandler = { [weak self] payload, _, _ in
            guard let self else { return }
            FairyMarkdownLinkPolicy.open(payload, opener: self.onOpenSafeURL)
        }

        let weakSelf = WeakStreamViewBox(self)
        revealObservation = streamLabel.observe(\.isAnimating, options: [.new]) { _, _ in
            Task { @MainActor in
                weakSelf.value?.handleStreamAnimationStateChange()
            }
        }

        registerForTraitChanges([UITraitUserInterfaceStyle.self]) { (view: FairyMarkdownStreamView, _) in
            view.handleAppearanceChange(targetStyle: view.traitCollection.userInterfaceStyle)
        }

        appearanceObserver = NotificationCenter.default.addObserver(
            forName: .fairyWindowAppearanceDidChange,
            object: nil,
            queue: .main
        ) { notification in
            let rawStyle = notification.userInfo?["style"] as? Int
            Task { @MainActor in
                guard let view = weakSelf.value else { return }
                let requested = rawStyle.flatMap(UIUserInterfaceStyle.init(rawValue:)) ?? view.traitCollection.userInterfaceStyle
                let effective = requested == .unspecified ? view.traitCollection.userInterfaceStyle : requested
                view.handleAppearanceChange(targetStyle: effective)
            }
        }

        reduceMotionObserver = NotificationCenter.default.addObserver(
            forName: UIAccessibility.reduceMotionStatusDidChangeNotification,
            object: nil,
            queue: .main
        ) { _ in
            Task { @MainActor in
                weakSelf.value?.applyReduceMotionPreference()
            }
        }
    }

    deinit {
        if let appearanceObserver {
            NotificationCenter.default.removeObserver(appearanceObserver)
        }
        if let reduceMotionObserver {
            NotificationCenter.default.removeObserver(reduceMotionObserver)
        }
    }

    @available(*, unavailable)
    public required init?(coder _: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    /// Synchronizes `LTXFadeInAnimator` and `contextViewFadeDuration` with the current Reduce Motion setting.
    public func applyReduceMotionPreference() {
        if reduceMotionProvider() {
            animator = nil
            contextViewFadeDuration = 0
            finishesStreamWhenStill = false
            isStreaming = false
        } else {
            if animator == nil {
                animator = LTXFadeInAnimator(configuration: Self.revealConfiguration)
            }
            contextViewFadeDuration = Self.revealDuration
        }
    }

    /// Configures content, streaming identity, Reduce Motion behavior, and end-of-stream fade-in guard.
    public func configure(
        markdown: String,
        messageID: AnyHashable,
        isStreaming: Bool,
        theme: MarkdownTheme = FairyIOSMarkdownTheme.default,
        locale: Locale = .autoupdatingCurrent,
        interfaceStyleOverride: UIUserInterfaceStyle? = nil
    ) {
        applyReduceMotionPreference()
        textLabelView.linkHighlightColor = FairyIOSMarkdownTheme.linkHighlightBackgroundUI

        let isFirstFill = representedIdentity != messageID
        let animates = !reduceMotionProvider()
        streamIdentity = messageID

        if !isStreaming, animates, !isFirstFill, self.isStreaming {
            finishesStreamWhenStill = true
        } else {
            finishesStreamWhenStill = false
            self.isStreaming = isStreaming && animates
        }

        let effectiveStyle = resolvedInterfaceStyle(override: interfaceStyleOverride)
        let themeChanged = representedTheme != theme
        let localeChanged = representedLocaleIdentifier != locale.identifier
        let markdownChanged = representedMarkdown != markdown
        let styleChanged = representedUserInterfaceStyle != .unspecified && representedUserInterfaceStyle != effectiveStyle

        if isFirstFill || markdownChanged || themeChanged || localeChanged || styleChanged {
            let result = FairyMarkdownCache.shared.parseResult(for: markdown, isStreaming: isStreaming)
            let repairedContent = buildContent(
                from: result,
                theme: theme,
                locale: locale,
                interfaceStyle: effectiveStyle
            )

            representedIdentity = messageID
            representedMarkdown = markdown
            representedTheme = theme
            representedLocaleIdentifier = locale.identifier
            representedParseResult = result
            representedUserInterfaceStyle = effectiveStyle
            hasFullWidthBlock = Self.containsFullWidthBlock(in: repairedContent.blocks)

            if styleChanged {
                invalidateInlineDecoration()
                appearanceRebuildCount += 1
            }

            if !isStreaming || isFirstFill || !self.isStreaming || themeChanged || localeChanged || styleChanged {
                setContentImmediately(repairedContent, theme: theme)
            } else {
                setContent(repairedContent)
            }
        }

        if finishesStreamWhenStill, !streamLabel.isAnimating {
            finishStream()
        }
    }

    /// Forces a SwiftMath-safe render-cache invalidation and full `MarkdownContent` rebuild
    /// for the given `UIUserInterfaceStyle` (or current view `traitCollection.userInterfaceStyle`).
    public func handleAppearanceChange(targetStyle: UIUserInterfaceStyle? = nil) {
        let effectiveStyle = resolvedInterfaceStyle(override: targetStyle)
        guard let result = representedParseResult else {
            representedUserInterfaceStyle = effectiveStyle
            return
        }
        let activeTheme = representedTheme ?? theme
        let locale = representedLocaleIdentifier.map(Locale.init(identifier:)) ?? .autoupdatingCurrent
        invalidateInlineDecoration()
        let rebuilt = buildContent(
            from: result,
            theme: activeTheme,
            locale: locale,
            interfaceStyle: effectiveStyle
        )
        representedUserInterfaceStyle = effectiveStyle
        appearanceRebuildCount += 1
        setContentImmediately(rebuilt, theme: activeTheme)
        textLabelView.linkHighlightColor = FairyIOSMarkdownTheme.linkHighlightBackgroundUI
        updateTilesAfterListLayout()
    }

    /// Triggers tile repositioning for `>4096pt` documents after collection-view layout changes.
    public func updateTilesAfterListLayout() {
        let label = textLabelView
        if let tiles = label.tiledDrawing, label.bounds.height > tiles.threshold {
            label.setNeedsLayout()
        }
    }

    override public func layoutSubviews() {
        super.layoutSubviews()
        trackedScrollView = nearestEnclosingScrollView()
        updateTilesAfterListLayout()
    }

    override public func didMoveToWindow() {
        super.didMoveToWindow()
        trackedScrollView = nearestEnclosingScrollView()
        updateSpokenText()
    }

    /// Applies Fairy inline typography rules to inline attributed text:
    /// - Replaces MarkdownView's default thick-underline `*emphasis*` with true `theme.fonts.italic`.
    /// - Adds a subtle single underline tinted with `MonochromeTokens.inkMutedUI` to `.link` runs.
    override public func decorate(
        inlineText text: NSAttributedString,
        theme: MarkdownTheme
    ) -> NSAttributedString {
        Self.applyInlineTypographyStyling(to: text, theme: theme)
    }

    override public func applyDocument(
        _ document: NSAttributedString,
        newContextViews: [UIView],
        animated: Bool
    ) {
        let styled = Self.applyInlineTypographyStyling(to: document, theme: theme)
        let text = NSMutableAttributedString(attributedString: styled)
        while text.length > 0, [10, 13].contains((text.string as NSString).character(at: text.length - 1)) {
            text.deleteCharacters(in: NSRange(location: text.length - 1, length: 1))
        }

        if text.length > 0 {
            let nsString = text.string as NSString
            let lastRange = nsString.paragraphRange(for: NSRange(location: text.length - 1, length: 1))
            if let existingStyle = text.attribute(.paragraphStyle, at: lastRange.location, effectiveRange: nil) as? NSParagraphStyle,
               let mutableStyle = existingStyle.mutableCopy() as? NSMutableParagraphStyle {
                mutableStyle.paragraphSpacing = 0
                text.addAttribute(.paragraphStyle, value: mutableStyle, range: lastRange)
            }
        }

        super.applyDocument(text, newContextViews: newContextViews, animated: animated)
        spokenTextIsCurrent = false
        updateSpokenText()
    }

    /// Shared idempotent inline typography pass used by both `decorate(inlineText:theme:)` and
    /// `applyDocument(_:newContextViews:animated:)`.
    public static func applyInlineTypographyStyling(
        to input: NSAttributedString,
        theme: MarkdownTheme
    ) -> NSAttributedString {
        let fullRange = NSRange(location: 0, length: input.length)
        guard fullRange.length > 0 else { return input }

        var needsMutation = false
        input.enumerateAttributes(in: fullRange, options: []) { attrs, _, stop in
            if attrs[.link] != nil {
                let currentStyle = attrs[.underlineStyle] as? Int
                let currentColor = attrs[.underlineColor] as? UIColor
                if currentStyle != NSUnderlineStyle.single.rawValue || currentColor != FairyIOSMarkdownTheme.linkUnderlineUI {
                    needsMutation = true
                    stop.pointee = true
                    return
                }
            }
            if let underline = attrs[.underlineStyle] as? Int,
               underline == NSUnderlineStyle.thick.rawValue {
                needsMutation = true
                stop.pointee = true
            }
        }
        guard needsMutation else { return input }

        let mutable = NSMutableAttributedString(attributedString: input)

        // 1. Convert MarkdownView's default thick-underline emphasis into true italic typography.
        mutable.enumerateAttribute(.underlineStyle, in: fullRange, options: []) { value, range, _ in
            guard let style = value as? Int, style == NSUnderlineStyle.thick.rawValue else { return }
            mutable.removeAttribute(.underlineStyle, range: range)
            mutable.removeAttribute(.underlineColor, range: range)

            mutable.enumerateAttribute(.font, in: range, options: []) { fontVal, fontRange, _ in
                let italicFont: UIFont
                if let existingFont = fontVal as? UIFont {
                    if existingFont == theme.fonts.body {
                        italicFont = theme.fonts.italic
                    } else {
                        let combinedTraits = existingFont.fontDescriptor.symbolicTraits.union(.traitItalic)
                        if let descriptor = existingFont.fontDescriptor.withSymbolicTraits(combinedTraits) {
                            italicFont = UIFont(descriptor: descriptor, size: existingFont.pointSize)
                        } else {
                            italicFont = theme.fonts.italic
                        }
                    }
                } else {
                    italicFont = theme.fonts.italic
                }
                mutable.addAttribute(.font, value: italicFont, range: fontRange)
            }
        }

        // 2. Style all `.link` runs with a restrained single `inkMuted` underline.
        mutable.enumerateAttribute(.link, in: fullRange, options: []) { value, range, _ in
            guard value != nil else { return }
            mutable.addAttributes(
                [
                    .underlineStyle: NSUnderlineStyle.single.rawValue,
                    .underlineColor: FairyIOSMarkdownTheme.linkUnderlineUI,
                ],
                range: range
            )
        }

        return mutable
    }

    private func buildContent(
        from result: MarkdownParser.ParseResult,
        theme: MarkdownTheme,
        locale: Locale,
        interfaceStyle: UIUserInterfaceStyle
    ) -> MarkdownContent {
        let effectiveTraits: UITraitCollection
        if interfaceStyle != .unspecified {
            effectiveTraits = traitCollection.modifyingTraits { mutable in
                mutable.userInterfaceStyle = interfaceStyle
            }
        } else {
            effectiveTraits = traitCollection
        }
        // Perform within the resolved trait collection and bake a concrete body ink color
        // for SwiftMath's `MTMathImage.asImage()` so Light/Dark switches always invert formula pixels.
        var mathTheme = theme
        mathTheme.colors.body = theme.colors.body.resolvedColor(with: effectiveTraits)
        var builtContent: MarkdownContent?
        effectiveTraits.performAsCurrent {
            builtContent = MarkdownContent(repairing: result, theme: mathTheme, locale: locale)
        }
        return builtContent ?? MarkdownContent(repairing: result, theme: mathTheme, locale: locale)
    }

    private func resolvedInterfaceStyle(override: UIUserInterfaceStyle?) -> UIUserInterfaceStyle {
        if let override, override != .unspecified {
            return override
        }
        if traitCollection.userInterfaceStyle != .unspecified {
            return traitCollection.userInterfaceStyle
        }
        if WindowAppearanceController.currentStyle != .unspecified {
            return WindowAppearanceController.currentStyle
        }
        return .light
    }

    private func handleStreamAnimationStateChange() {
        if finishesStreamWhenStill, !streamLabel.isAnimating {
            finishStream()
        }
    }

    private func finishStream() {
        finishesStreamWhenStill = false
        isStreaming = false
    }

    private func updateSpokenText() {
        guard window != nil, !spokenTextIsCurrent else { return }
        spokenTextIsCurrent = true
        let spoken = Self.spokenText(textLabelView.attributedText)
        textLabelView.isAccessibilityElement = !spoken.isEmpty
        textLabelView.accessibilityLabel = spoken.isEmpty ? nil : spoken
        textLabelView.accessibilityTraits = .staticText
    }

    private func nearestEnclosingScrollView() -> UIScrollView? {
        var current = superview
        while let view = current {
            if let scrollView = view as? UIScrollView {
                return scrollView
            }
            current = view.superview
        }
        return nil
    }

    public static func spokenText(_ document: NSAttributedString) -> String {
        let text = NSMutableAttributedString(attributedString: document)
        text.enumerateAttribute(
            .litextAttachment,
            in: NSRange(location: 0, length: text.length),
            options: .reverse
        ) { value, range, _ in
            if let attachment = value as? TextLabel.Attachment {
                text.replaceCharacters(in: range, with: attachment.attributedStringRepresentation())
            }
        }
        return text.string.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    private static func containsFullWidthBlock(in blocks: [MarkdownBlockNode]) -> Bool {
        for block in blocks {
            switch block {
            case .codeBlock, .table, .thematicBreak:
                return true
            case let .blockquote(children):
                if containsFullWidthBlock(in: children) { return true }
            case let .bulletedList(_, items), let .numberedList(_, _, items):
                if items.contains(where: { containsFullWidthBlock(in: $0.children) }) { return true }
            case let .taskList(_, items):
                if items.contains(where: { containsFullWidthBlock(in: $0.children) }) { return true }
            case .paragraph, .heading:
                break
            }
        }
        return false
    }
}

private struct WeakStreamViewBox: @unchecked Sendable {
    weak var value: FairyMarkdownStreamView?
    init(_ value: FairyMarkdownStreamView) {
        self.value = value
    }
}

/// SwiftUI bridge hosting `FairyMarkdownStreamView` inside `BottomAnchoredChatList` cells,
/// powered by `Lakr233/MarkdownView` (`cmark-gfm` + `Litext` CoreText + `SwiftMath` LaTeX).
public struct MarkdownMessageView: View {
    public let messageID: String
    public let markdown: String
    public let isStreaming: Bool
    public let maxWidth: CGFloat
    public let textColor: UIColor

    @Environment(\.colorScheme) private var colorScheme
    @Environment(\.locale) private var locale

    public init(
        messageID: String = "",
        markdown: String,
        isStreaming: Bool = false,
        maxWidth: CGFloat,
        textColor: UIColor = MonochromeTokens.inkPrimaryUI
    ) {
        self.messageID = messageID
        self.markdown = markdown
        self.isStreaming = isStreaming
        self.maxWidth = max(120, maxWidth)
        self.textColor = textColor
    }

    private var effectiveIdentity: String {
        messageID.isEmpty ? markdown : messageID
    }

    private var effectiveTheme: MarkdownTheme {
        textColor == FairyIOSMarkdownTheme.bodyTextUI
            ? FairyIOSMarkdownTheme.default
            : FairyIOSMarkdownTheme.makeTheme(bodyTextColor: textColor)
    }

    public var body: some View {
        MarkdownMessageRepresentable(
            messageID: effectiveIdentity,
            markdown: markdown,
            isStreaming: isStreaming,
            maxWidth: maxWidth,
            theme: effectiveTheme,
            colorScheme: colorScheme,
            locale: locale
        )
    }
}

private struct MarkdownMessageRepresentable: UIViewRepresentable {
    let messageID: String
    let markdown: String
    let isStreaming: Bool
    let maxWidth: CGFloat
    let theme: MarkdownTheme
    let colorScheme: ColorScheme
    let locale: Locale

    private var interfaceStyle: UIUserInterfaceStyle {
        colorScheme == .dark ? .dark : .light
    }

    func makeUIView(context: Context) -> FairyMarkdownStreamView {
        let view = FairyMarkdownStreamView()
        view.configure(
            markdown: markdown,
            messageID: messageID,
            isStreaming: isStreaming,
            theme: theme,
            locale: locale,
            interfaceStyleOverride: interfaceStyle
        )
        return view
    }

    func updateUIView(_ uiView: FairyMarkdownStreamView, context: Context) {
        uiView.configure(
            markdown: markdown,
            messageID: messageID,
            isStreaming: isStreaming,
            theme: theme,
            locale: locale,
            interfaceStyleOverride: interfaceStyle
        )
        uiView.updateTilesAfterListLayout()
    }

    func sizeThatFits(
        _ proposal: ProposedViewSize,
        uiView: FairyMarkdownStreamView,
        context: Context
    ) -> CGSize? {
        if proposal.width == 0 {
            return .zero
        }
        let proposedWidth: CGFloat
        if let width = proposal.width, width.isFinite, width > 0 {
            proposedWidth = min(maxWidth, width)
        } else {
            proposedWidth = maxWidth
        }
        let measured = uiView.boundingSize(for: proposedWidth)
        let resolvedWidth: CGFloat
        if uiView.hasFullWidthBlock {
            resolvedWidth = proposedWidth
        } else {
            resolvedWidth = min(proposedWidth, ceil(max(1, measured.width)))
        }
        return CGSize(
            width: resolvedWidth,
            height: ceil(max(1, measured.height))
        )
    }
}
