import AppKit
import CoreText
import FairyCore
import Litext
import LitextAnimation
import MarkdownParser
import MarkdownView
import ObjectiveC.runtime

/// Production pure-AppKit `MarkdownStreamView` subclass for FairyMac assistant messages.
/// - Enforces Fairy's monochrome palette on `selectionBackground` and `textLabelView.linkHighlightColor`.
/// - Overrides `decorate(inlineText:theme:)` (with stable `inlineDecorationCacheKey`) and
///   `applyDocument(_:newContextViews:animated:)` to style `.link` with a single `inkMuted` underline,
///   convert `*emphasis*` thick underline into true italic typography (preserving monospace & heading
///   font families via affine oblique transform when needed), trim trailing newlines, and apply
///   matching typography + monochrome interaction colors to embedded `TableView` cells, `CodeView`,
///   and expanded `TableSheetWindow` sheets.
/// - Deduplicates `viewDidChangeEffectiveAppearance()` transitions so each Light/Dark change executes
///   a single SwiftMath-safe `MarkdownContent` rebuild without zombie colors or redundant rebuilds.
/// - Disables `LTXFadeInAnimator` and `contextViewFadeDuration` when Reduce Motion is enabled,
///   routes historical messages through `setContentImmediately`, preserves end-of-stream fade-in for
///   final streamed chunks, and cancels pending work on view reuse without flushing stale messages.
/// - Enforces `FairyMacMarkdownLinkPolicy` on every link click.
@MainActor
public final class FairyMacMarkdownStreamView: MarkdownStreamView {
    private enum InlineDecorationCacheKey: Hashable { case fairyMac }

    private static let obliqueSkewMatrix = CGAffineTransform(a: 1, b: 0, c: 0.2, d: 1, tx: 0, ty: 0)
    private static let blockquoteGroupKey = NSAttributedString.Key("blockquoteGroup")
    private static let inlineCodeBackgroundKey = NSAttributedString.Key("MarkdownView.inlineCodeBackground")
    private static let missingL10nSentinel = "__FAIRY_MAC_MD_L10N_MISSING__"

    public static let revealDuration: TimeInterval = 0.35
    public static let revealConfiguration = LTXFadeInAnimator.Configuration(
        duration: revealDuration,
        stagger: LTXStaggerSchedule(interval: 0.018, maxTotalDelay: 0.20),
        curve: .linear,
        maxBatches: 32
    )

    override public var inlineDecorationCacheKey: AnyHashable? {
        AnyHashable(InlineDecorationCacheKey.fairyMac)
    }

    /// Optional hook used by tests or callers to intercept safe link openings.
    public var onOpenSafeURL: ((URL) -> Void)?

    /// Invoked after every `applyDocument(_:newContextViews:animated:)` pass, including
    /// asynchronous coalesced streaming updates and final tail flushes.
    public var onDocumentApplied: (() -> Void)?

    /// Injectable Reduce Motion provider (defaults to `FairyAccessibility.shouldReduceMotion`).
    public var reduceMotionProvider: () -> Bool = { FairyAccessibility.shouldReduceMotion } {
        didSet {
            applyReduceMotionPreference()
        }
    }

    /// Exposed for regression testing of the end-of-stream animation guard.
    public private(set) var finishesStreamWhenStill: Bool = false

    /// Indicates whether the current rendered document contains full-width embedded blocks
    /// (code blocks, tables, or thematic breaks) that should expand to the available width.
    public private(set) var hasFullWidthBlock: Bool = false

    /// Indicates whether the current rendered document consists solely of a single Markdown table
    /// block (Layer 2 AST confirmation complementing `MarkdownBlockParser.isPureSingleMarkdownTable`).
    public private(set) var isSingleTableDocument: Bool = false

    /// Count of SwiftMath / appearance-driven `MarkdownContent` rebuilds (exposed for tests).
    public private(set) var appearanceRebuildCount: Int = 0

    /// Total number of `applyDocument(_:newContextViews:animated:)` invocations (exposed for tests).
    public private(set) var documentApplyCount: Int = 0

    /// Last `animated` flag passed to `applyDocument(_:newContextViews:animated:)` (exposed for tests).
    public private(set) var lastAppliedAnimated: Bool = false

    private var representedIdentity: AnyHashable?
    private var representedMarkdown: String?
    private var representedTheme: MarkdownTheme?
    private var representedLocaleIdentifier: String?
    private var representedParseResult: MarkdownParser.ParseResult?
    private var representedIsDark: Bool?
    private var hasPendingFinalStreamDelivery: Bool = false
    private var trackedTableViews: [WeakNSViewBox] = []
    private var trackedCodeViews: [WeakNSViewBox] = []
    private var revealObservation: NSKeyValueObservation?
    private nonisolated(unsafe) var reduceMotionObserver: NSObjectProtocol?
    private weak var observedSheetWindow: NSWindow?
    private var spokenTextIsCurrent = false

    public convenience init() {
        self.init(viewProvider: ReusableViewProvider())
    }

    override public init(viewProvider: ReusableViewProvider) {
        super.init(viewProvider: viewProvider)
        wantsLayer = true
        theme = FairyMacMarkdownTheme.default
        throttleInterval = 1.0 / 60.0
        defersLayoutDuringContentUpdate = true
        configureMonochromeInteractionColors()
        applyReduceMotionPreference()

        linkHandler = { [weak self] payload, _, _ in
            guard let self else { return }
            FairyMacMarkdownLinkPolicy.open(payload, opener: self.onOpenSafeURL)
        }

        let weakSelf = WeakMacStreamViewBox(self)
        revealObservation = streamLabel.observe(\.isAnimating, options: [.new]) { _, _ in
            Task { @MainActor in
                weakSelf.value?.handleStreamAnimationStateChange()
            }
        }

        reduceMotionObserver = NSWorkspace.shared.notificationCenter.addObserver(
            forName: NSWorkspace.accessibilityDisplayOptionsDidChangeNotification,
            object: nil,
            queue: .main
        ) { _ in
            Task { @MainActor in
                weakSelf.value?.applyReduceMotionPreference()
            }
        }
    }

    deinit {
        if let reduceMotionObserver {
            NSWorkspace.shared.notificationCenter.removeObserver(reduceMotionObserver)
        }
    }

    @available(*, unavailable)
    public required init?(coder _: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    // MARK: - Reduce Motion

    /// Synchronizes `LTXFadeInAnimator` and `contextViewFadeDuration` with Reduce Motion.
    public func applyReduceMotionPreference() {
        if reduceMotionProvider() {
            animator = nil
            contextViewFadeDuration = 0
            finishesStreamWhenStill = false
            hasPendingFinalStreamDelivery = false
            isStreaming = false
        } else {
            if animator == nil {
                animator = LTXFadeInAnimator(configuration: Self.revealConfiguration)
            }
            contextViewFadeDuration = Self.revealDuration
        }
    }

    // MARK: - Configuration & Streaming Lifecycle

    /// Configures content, streaming identity, Reduce Motion behavior, reuse cancellation,
    /// and end-of-stream fade-in guard.
    public func configure(
        markdown: String,
        messageID: AnyHashable,
        isStreaming: Bool,
        theme: MarkdownTheme = FairyMacMarkdownTheme.default,
        locale: Locale = .autoupdatingCurrent,
        precomputedResult: MarkdownParser.ParseResult? = nil,
        isDarkOverride: Bool? = nil
    ) {
        applyReduceMotionPreference()
        configureMonochromeInteractionColors()

        let isFirstFill = representedIdentity != messageID
        let animates = !reduceMotionProvider()
        let effectiveIsDark = isDarkOverride ?? FairyTheme.isDarkAppearance(effectiveAppearance)

        // Reuse / messageID switch: cancel any pending coalesced chunk of the previous message
        // via `setContentImmediately` BEFORE toggling `self.isStreaming`, so `MarkdownStreamView.isStreaming.didSet`
        // never flushes a stale message into a recycled view.
        if isFirstFill {
            finishesStreamWhenStill = false
            hasPendingFinalStreamDelivery = false
            streamIdentity = messageID

            let result = precomputedResult ?? FairyMacMarkdownCache.shared.parseResult(for: markdown, isStreaming: isStreaming)
            let repairedContent = buildContent(
                from: result,
                theme: theme,
                locale: locale,
                isDark: effectiveIsDark
            )

            representedIdentity = messageID
            representedMarkdown = markdown
            representedTheme = theme
            representedLocaleIdentifier = locale.identifier
            representedParseResult = result
            representedIsDark = effectiveIsDark
            hasFullWidthBlock = Self.containsFullWidthBlock(in: repairedContent.blocks)
            isSingleTableDocument = Self.isSingleTableOnly(in: repairedContent.blocks)

            setContentImmediately(repairedContent, theme: theme)
            self.isStreaming = isStreaming && animates
            return
        }

        // Same messageID update: preserve end-of-stream fade-in when transitioning streaming -> settled.
        streamIdentity = messageID
        if !isStreaming, animates, self.isStreaming {
            finishesStreamWhenStill = true
        } else if isStreaming || !animates {
            finishesStreamWhenStill = false
            hasPendingFinalStreamDelivery = false
            self.isStreaming = isStreaming && animates
        }

        let themeChanged = representedTheme != theme
        let localeChanged = representedLocaleIdentifier != locale.identifier
        let markdownChanged = representedMarkdown != markdown
        let appearanceChanged = representedIsDark != nil && representedIsDark != effectiveIsDark

        if markdownChanged || themeChanged || localeChanged || appearanceChanged {
            let result = precomputedResult ?? FairyMacMarkdownCache.shared.parseResult(for: markdown, isStreaming: isStreaming)
            let repairedContent = buildContent(
                from: result,
                theme: theme,
                locale: locale,
                isDark: effectiveIsDark
            )

            representedMarkdown = markdown
            representedTheme = theme
            representedLocaleIdentifier = locale.identifier
            representedParseResult = result
            representedIsDark = effectiveIsDark
            hasFullWidthBlock = Self.containsFullWidthBlock(in: repairedContent.blocks)
            isSingleTableDocument = Self.isSingleTableOnly(in: repairedContent.blocks)

            if appearanceChanged {
                appearanceRebuildCount += 1
            }

            let mustReplaceImmediately = themeChanged || localeChanged || appearanceChanged || !self.isStreaming
            if mustReplaceImmediately {
                hasPendingFinalStreamDelivery = false
                setContentImmediately(repairedContent, theme: theme)
            } else {
                if finishesStreamWhenStill {
                    hasPendingFinalStreamDelivery = true
                }
                setContent(repairedContent)
            }
        }

        if finishesStreamWhenStill, !hasPendingFinalStreamDelivery, !streamLabel.isAnimating {
            finishStream()
        }
    }

    // MARK: - Appearance Deduplication & SwiftMath Refresh

    override public func viewDidChangeEffectiveAppearance() {
        // Deduplicate appearance refreshes here rather than forwarding to `MarkdownTextView`,
        // whose default implementation unconditionally calls `use(content, resizes: false)` even
        // when the effective Light/Dark polarity has not changed.
        handleAppearanceChange()
    }

    /// Forces a deduplicated, SwiftMath-safe single `MarkdownContent` rebuild when
    /// Light/Dark effective appearance changes.
    public func handleAppearanceChange(isDarkOverride: Bool? = nil) {
        let effectiveIsDark = isDarkOverride ?? FairyTheme.isDarkAppearance(effectiveAppearance)
        guard effectiveIsDark != representedIsDark else { return }
        guard let result = representedParseResult else {
            representedIsDark = effectiveIsDark
            return
        }

        let activeTheme = representedTheme ?? theme
        let locale = representedLocaleIdentifier.map(Locale.init(identifier:)) ?? .autoupdatingCurrent
        let rebuilt = buildContent(
            from: result,
            theme: activeTheme,
            locale: locale,
            isDark: effectiveIsDark
        )
        representedIsDark = effectiveIsDark
        appearanceRebuildCount += 1
        setContentImmediately(rebuilt, theme: activeTheme)
        configureMonochromeInteractionColors()
        styleEmbeddedTableViews(in: [])
        styleEmbeddedCodeViews(in: [])
        refreshContextSubviewsAppearance()
        textLabelView.setNeedsTextDisplay()
        needsDisplay = true
    }

    // MARK: - Layout, Long Content & Sheet Observation

    override public func layout() {
        super.layout()
        trackedScrollView = nearestEnclosingScrollView()
        for tableView in embeddedTableViewsForTesting {
            tableView.layoutSubtreeIfNeeded()
        }
        styleEmbeddedTableViews(in: [])
        styleEmbeddedCodeViews(in: [])
    }

    override public func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        trackedScrollView = nearestEnclosingScrollView()
        updateSheetObserverForCurrentWindow()
        updateSpokenText()
        handleAppearanceChange()
    }

    /// Keeps scroll tracking and prepared content fresh for very tall (`> 4096pt`) documents.
    public func updateVisibleRegionForLongContent(visibleRectInSelf: CGRect? = nil) {
        trackedScrollView = nearestEnclosingScrollView()
        if bounds.height > 4096, let visibleRectInSelf, !visibleRectInSelf.isNull, !visibleRectInSelf.isEmpty {
            let expanded = visibleRectInSelf.insetBy(dx: 0, dy: -512).intersection(bounds)
            if !expanded.isNull, !expanded.isEmpty {
                prepareContent(in: expanded)
                textLabelView.prepareContent(in: expanded)
            }
        }
    }

    /// Deterministic size calculation for AppKit `AssistantBubbleRowView` container layout.
    public func resolvedSize(for maxWidth: CGFloat) -> CGSize {
        let clampedWidth = max(1, maxWidth)
        let measured = boundingSize(for: clampedWidth)
        let resolvedWidth: CGFloat
        if hasFullWidthBlock {
            resolvedWidth = clampedWidth
        } else {
            resolvedWidth = min(clampedWidth, ceil(max(1, measured.width)))
        }
        return CGSize(
            width: resolvedWidth,
            height: ceil(max(18, measured.height))
        )
    }

    // MARK: - Inline Typography Decoration

    override public func decorate(
        inlineText text: NSAttributedString,
        theme: MarkdownTheme
    ) -> NSAttributedString {
        Self.applyInlineTypographyStyling(to: text, theme: theme)
    }

    override public func applyDocument(
        _ document: NSAttributedString,
        newContextViews: [NSView],
        animated: Bool
    ) {
        hasPendingFinalStreamDelivery = false
        documentApplyCount += 1
        lastAppliedAnimated = animated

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

        styleEmbeddedTableViews(in: newContextViews)
        styleEmbeddedCodeViews(in: newContextViews)
        spokenTextIsCurrent = false
        updateSpokenText()
        onDocumentApplied?()

        if finishesStreamWhenStill, !streamLabel.isAnimating {
            Task { @MainActor [weak self] in
                self?.handleStreamAnimationStateChange()
            }
        }
    }

    /// Shared idempotent inline typography, link-sanitization, and blockquote-ink pass used by
    /// `decorate(inlineText:theme:)`, `applyDocument(_:newContextViews:animated:)`, embedded
    /// `TableView` cells, `TableView.contents`, and `TableSheetWindow`.
    public static func applyInlineTypographyStyling(
        to input: NSAttributedString,
        theme: MarkdownTheme
    ) -> NSAttributedString {
        let fullRange = NSRange(location: 0, length: input.length)
        guard fullRange.length > 0 else { return input }

        var needsMutation = false
        input.enumerateAttributes(in: fullRange, options: []) { attrs, _, stop in
            if let linkVal = attrs[.link] {
                if !Self.isValidLinkAttributeValue(linkVal) {
                    needsMutation = true
                    stop.pointee = true
                    return
                }
                let currentStyle = attrs[.underlineStyle] as? Int
                let currentColor = attrs[.underlineColor] as? NSColor
                if currentStyle != NSUnderlineStyle.single.rawValue || currentColor != FairyMacMarkdownTheme.linkUnderlineNS {
                    needsMutation = true
                    stop.pointee = true
                    return
                }
            }
            if let underline = attrs[.underlineStyle] as? Int,
               underline == NSUnderlineStyle.thick.rawValue {
                needsMutation = true
                stop.pointee = true
                return
            }
            if attrs[blockquoteGroupKey] != nil,
               attrs[inlineCodeBackgroundKey] == nil,
               attrs[.link] == nil,
               attrs[.litextAttachment] == nil {
                if (attrs[.foregroundColor] as? NSColor) != FairyTheme.inkSecondaryNS {
                    needsMutation = true
                    stop.pointee = true
                }
            }
        }
        guard needsMutation else { return input }

        let mutable = NSMutableAttributedString(attributedString: input)

        // 1. Convert MarkdownView's default thick-underline emphasis into true italic typography
        // while strictly preserving monospace, heading, and bold/semibold font weights.
        mutable.enumerateAttribute(.underlineStyle, in: fullRange, options: []) { value, range, _ in
            guard let style = value as? Int, style == NSUnderlineStyle.thick.rawValue else { return }
            mutable.removeAttribute(.underlineStyle, range: range)
            mutable.removeAttribute(.underlineColor, range: range)

            mutable.enumerateAttribute(.font, in: range, options: []) { fontVal, fontRange, _ in
                let italicFont = Self.italicVariant(of: fontVal as? NSFont, theme: theme)
                mutable.addAttribute(.font, value: italicFont, range: fontRange)
            }
        }

        // 2. Enforce FairyMacMarkdownLinkPolicy as defense-in-depth on every `.link` attribute run:
        // strip disallowed destinations completely so AppKit Litext context menus can never bypass
        // link policy, and style allowed links with a restrained single `inkMuted` underline.
        mutable.enumerateAttribute(.link, in: fullRange, options: []) { value, range, _ in
            guard let value else { return }
            if Self.isValidLinkAttributeValue(value) {
                mutable.addAttributes(
                    [
                        .underlineStyle: NSUnderlineStyle.single.rawValue,
                        .underlineColor: FairyMacMarkdownTheme.linkUnderlineNS,
                    ],
                    range: range
                )
            } else {
                mutable.removeAttribute(.link, range: range)
                mutable.removeAttribute(.underlineStyle, range: range)
                mutable.removeAttribute(.underlineColor, range: range)
                mutable.addAttribute(.foregroundColor, value: theme.colors.body, range: range)
            }
        }

        // 3. Subtly tint non-code, non-link blockquote prose runs with secondary monochrome ink
        // (`#525257` light / `#AEAEB2` dark) per the Fairy macOS UI spec.
        mutable.enumerateAttribute(blockquoteGroupKey, in: fullRange, options: []) { value, quoteRange, _ in
            guard value != nil else { return }
            mutable.enumerateAttributes(in: quoteRange, options: []) { attrs, subRange, _ in
                guard attrs[inlineCodeBackgroundKey] == nil,
                      attrs[.link] == nil,
                      attrs[.litextAttachment] == nil else { return }
                mutable.addAttribute(.foregroundColor, value: FairyTheme.inkSecondaryNS, range: subRange)
            }
        }

        return mutable
    }

    private static func isValidLinkAttributeValue(_ value: Any?) -> Bool {
        if let url = value as? URL {
            return FairyMacMarkdownLinkPolicy.validatedURL(from: url.absoluteString) != nil
        }
        if let string = value as? String {
            return FairyMacMarkdownLinkPolicy.validatedURL(from: string) != nil
        }
        return false
    }

    private static func italicVariant(of existingFont: NSFont?, theme: MarkdownTheme) -> NSFont {
        guard let existingFont else {
            return theme.fonts.italic
        }
        if existingFont == theme.fonts.body {
            return theme.fonts.italic
        }
        let traits = existingFont.fontDescriptor.symbolicTraits
        let isMonospace = existingFont == theme.fonts.codeInline
            || existingFont == theme.fonts.code
            || traits.contains(.monoSpace)
        if isMonospace {
            return obliqueVariant(of: existingFont)
        }

        let originalWeight = NSFontManager.shared.weight(of: existingFont)
        let converted = NSFontManager.shared.convert(existingFont, toHaveTrait: .italicFontMask)
        let convertedWeight = NSFontManager.shared.weight(of: converted)
        if converted.fontDescriptor.symbolicTraits.contains(.italic),
           abs(converted.pointSize - existingFont.pointSize) < 0.01,
           convertedWeight >= originalWeight {
            return converted
        }

        // Preserve original font family, weight, and exact point size using an affine oblique
        // transform instead of dropping bold/semibold weight or downgrading to `theme.fonts.italic`.
        return obliqueVariant(of: existingFont)
    }

    private static func obliqueVariant(of font: NSFont) -> NSFont {
        var matrix = obliqueSkewMatrix
        return CTFontCreateWithFontDescriptor(font.fontDescriptor as CTFontDescriptor, font.pointSize, &matrix) as NSFont
    }

    // MARK: - Localization (Zero-Restart, Zero Bare Han)

    /// Resolves a bilingual key from compiled `Localizable.xcstrings` for the supplied locale identifier.
    public static func localizedString(
        _ key: String,
        localeIdentifier: String?,
        args: [String: String] = [:]
    ) -> String {
        let bundleCode = FairyLanguagePreference.normalizeBundleCode(localeIdentifier)
        let searchBundles = [Bundle(for: FairyMacMarkdownStreamView.self), Bundle.main]
        for candidate in searchBundles {
            if let sub = FairyL10n.localizedSubBundle(in: candidate, bundleCode: bundleCode) {
                let value = sub.localizedString(forKey: key, value: missingL10nSentinel, table: nil)
                if value != missingL10nSentinel {
                    return args.isEmpty ? value : FairyL10n.interpolate(value, args: args)
                }
            }
        }
        return FairyL10n.string(key, locale: bundleCode, args: args, bundles: searchBundles)
    }

    private static func upstreamMarkdownViewLocalizedCodeTitle() -> String? {
        let candidateBundles = [Bundle(for: FairyMacMarkdownStreamView.self), Bundle.main]
        for parent in candidateBundles {
            if let url = parent.url(forResource: "MarkdownView_MarkdownView", withExtension: "bundle"),
               let mvBundle = Bundle(url: url) {
                let value = mvBundle.localizedString(forKey: "Code", value: missingL10nSentinel, table: nil)
                if value != missingL10nSentinel {
                    return value
                }
            }
        }
        return nil
    }

    private static func isDefaultUnlabeledCodeSheetTitle(_ title: String) -> Bool {
        let trimmed = title.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmed.isEmpty { return true }
        let enTitle = localizedString("markdown.code.title", localeIdentifier: "en")
        let zhTitle = localizedString("markdown.code.title", localeIdentifier: "zh-Hans")
        if trimmed == enTitle || trimmed == zhTitle { return true }
        if let upstream = upstreamMarkdownViewLocalizedCodeTitle(), trimmed == upstream { return true }
        return false
    }

    // MARK: - Embedded TableView, CodeView & Sheet Styling

    private func configureMonochromeInteractionColors() {
        textLabelView.linkHighlightColor = FairyMacMarkdownTheme.linkHighlightBackgroundNS
        textLabelView.selectionBackgroundColor = FairyMacMarkdownTheme.selectionBackgroundNS
    }

    private static func isTableView(_ view: NSView) -> Bool {
        String(describing: type(of: view)) == "TableView"
    }

    private static func isCodeView(_ view: NSView) -> Bool {
        String(describing: type(of: view)) == "CodeView"
    }

    private static func isTableTapControl(_ view: NSView) -> Bool {
        String(describing: type(of: view)) == "TableTapControl"
    }

    private static func isTableTitleLabel(_ view: NSView) -> Bool {
        String(describing: type(of: view)) == "TableTitleLabel"
    }

    private func styleEmbeddedCodeViews(in newContextViews: [NSView]) {
        for view in newContextViews where Self.isCodeView(view) {
            if !trackedCodeViews.contains(where: { $0.value === view }) {
                trackedCodeViews.append(WeakNSViewBox(view))
            }
        }
        trackedCodeViews.removeAll { $0.value == nil }

        let copyTitle = Self.localizedString("markdown.action.copy", localeIdentifier: representedLocaleIdentifier)
        let expandTitle = Self.localizedString("markdown.action.expand", localeIdentifier: representedLocaleIdentifier)
        let expandEnabled = (window?.attachedSheet == nil)

        for codeView in embeddedCodeViewsForTesting {
            for label in Self.allTextLabels(in: codeView) {
                label.linkHighlightColor = FairyMacMarkdownTheme.linkHighlightBackgroundNS
                label.selectionBackgroundColor = FairyMacMarkdownTheme.selectionBackgroundNS
            }
            if let copyButton = Self.findCodeButton(named: "copyButton", in: codeView) {
                copyButton.toolTip = copyTitle
                copyButton.setAccessibilityLabel(copyTitle)
            }
            if let expandButton = Self.findCodeButton(named: "expandButton", in: codeView) {
                expandButton.toolTip = expandTitle
                expandButton.setAccessibilityLabel(expandTitle)
                expandButton.isEnabled = expandEnabled
                expandButton.alphaValue = expandEnabled ? 1.0 : 0.45
            }
        }
    }

    private func styleEmbeddedTableViews(in newContextViews: [NSView]) {
        for view in newContextViews where Self.isTableView(view) {
            if !trackedTableViews.contains(where: { $0.value === view }) {
                trackedTableViews.append(WeakNSViewBox(view))
            }
        }
        trackedTableViews.removeAll { $0.value == nil }

        for tableView in embeddedTableViewsForTesting {
            styleTableView(tableView)
        }
    }

    private func styleTableView(_ tableView: NSView) {
        let activeTheme = representedTheme ?? theme
        let localeID = representedLocaleIdentifier
        let copyTitle = Self.localizedString("markdown.action.copy", localeIdentifier: localeID)
        let expandTitle = Self.localizedString("markdown.action.expand", localeIdentifier: localeID)
        let expandEnabled = (window?.attachedSheet == nil)

        // 1. Style stored `TableView.contents` mutable attributed strings in place so
        // `TableSheetContent(tableView)` -> `TableSheetWindow` inherits styled links,
        // stripped unsafe links, and true italic emphasis across all rows.
        for child in Mirror(reflecting: tableView).children where child.label == "contents" {
            if let rows = child.value as? [[NSAttributedString]] {
                for row in rows {
                    for cellText in row {
                        guard let mutableCell = cellText as? NSMutableAttributedString else { continue }
                        let styled = Self.applyInlineTypographyStyling(to: mutableCell, theme: activeTheme)
                        if styled !== mutableCell && !styled.isEqual(to: mutableCell) {
                            mutableCell.setAttributedString(styled)
                        }
                    }
                }
            }
        }

        // 2. Style all inline `TextLabelView` cells inside `tableView` (strictly skipping
        // `self.textLabelView`, `TableTitleLabel`, and any `CodeView` descendants).
        var mutatedCellText = false
        for label in Self.tableCellLabels(in: tableView, excluding: textLabelView) {
            let styled = Self.applyInlineTypographyStyling(to: label.attributedText, theme: activeTheme)
            if styled !== label.attributedText && !styled.isEqual(to: label.attributedText) {
                label.attributedText = styled
                mutatedCellText = true
            }
            label.linkHighlightColor = FairyMacMarkdownTheme.linkHighlightBackgroundNS
            label.selectionBackgroundColor = FairyMacMarkdownTheme.selectionBackgroundNS
        }
        if mutatedCellText {
            tableView.needsLayout = true
            tableView.layoutSubtreeIfNeeded()
        }

        // 3. Localize TableView title bar buttons and install real-UI double-sheet guard.
        let copyControl = Self.findTableControl(named: "copyControl", in: tableView)
        if let copyControl {
            copyControl.toolTip = copyTitle
            copyControl.setAccessibilityLabel(copyTitle)
        }
        if let expandControl = Self.findExpandControl(in: tableView) {
            expandControl.toolTip = expandTitle
            expandControl.setAccessibilityLabel(expandTitle)
            TableTapControlSheetGuard.installAndMark(expandControl)
            expandControl.alphaValue = expandEnabled ? 1.0 : 0.45
        }

        // 4. Localize `TableTitleLabel` for the active in-app locale without being overwritten
        // by upstream `BarTextLabel.fitTextIfNeeded()`.
        if let titleLabel = Self.findTableTitleLabel(in: tableView) {
            let hiddenRowCount = Self.tableHiddenRowCount(in: tableView, titleLabel: titleLabel)
            let localizedTitle: String
            if hiddenRowCount > 0 {
                localizedTitle = Self.localizedString(
                    "markdown.table.title_truncated",
                    localeIdentifier: localeID,
                    args: ["count": "\(hiddenRowCount)"]
                )
            } else {
                localizedTitle = Self.localizedString("markdown.table.title", localeIdentifier: localeID)
            }
            let attrs: [NSAttributedString.Key: Any] = [
                .font: activeTheme.fonts.footnote,
                .foregroundColor: NSColor.secondaryLabelColor,
            ]
            let localizedAttr = NSAttributedString(string: localizedTitle, attributes: attrs)
            let measuredWidth = ceil(CTLineGetTypographicBounds(CTLineCreateWithAttributedString(localizedAttr), nil, nil, nil))
            if tableView.bounds.width > 0 {
                let trailingLimit: CGFloat
                if let copyControl, !copyControl.isHidden, copyControl.frame.minX > titleLabel.frame.minX + 4 {
                    trailingLimit = copyControl.frame.minX - 4
                } else {
                    trailingLimit = max(titleLabel.frame.maxX, tableView.bounds.width - 12)
                }
                let availableWidth = max(0, trailingLimit - titleLabel.frame.minX)
                let targetWidth = min(max(measuredWidth + 2, 0), availableWidth)
                if targetWidth > 0, abs(titleLabel.frame.width - targetWidth) > 0.5 {
                    var frame = titleLabel.frame
                    frame.size.width = targetWidth
                    titleLabel.frame = frame
                }
            }
            // Let `BarTextLabel.layout()` sync its internal `fittedWidth` to the current bounds
            // BEFORE writing `attributedText`, so future redraws never reset it to OS English.
            titleLabel.layoutSubtreeIfNeeded()
            if !titleLabel.attributedText.isEqual(to: localizedAttr) {
                titleLabel.attributedText = localizedAttr
            }
        }
    }

    /// Enables or disables all embedded `TableView` and `CodeView` expand controls in this stream view.
    internal func setExpandControlsEnabled(_ enabled: Bool) {
        for codeView in embeddedCodeViewsForTesting {
            if let expandButton = Self.findCodeButton(named: "expandButton", in: codeView) {
                expandButton.isEnabled = enabled
                expandButton.alphaValue = enabled ? 1.0 : 0.45
            }
        }
        for tableView in embeddedTableViewsForTesting {
            if let expandControl = Self.findExpandControl(in: tableView) {
                TableTapControlSheetGuard.installAndMark(expandControl)
                expandControl.alphaValue = enabled ? 1.0 : 0.45
            }
        }
    }

    /// Presents the native `TableSheetWindow` for the first embedded Markdown table,
    /// guarding strictly against duplicate sheet attachment and synchronizing appearance,
    /// localization, and monochrome interaction tokens onto the sheet window.
    @discardableResult
    public func presentFirstTableExpandSheet() -> NSWindow? {
        guard let parentWindow = window, parentWindow.attachedSheet == nil else { return nil }
        layoutSubtreeIfNeeded()
        styleEmbeddedTableViews(in: [])
        guard let tableView = embeddedTableViewsForTesting.first else { return nil }
        guard let expandControl = Self.findExpandControl(in: tableView) else { return nil }

        _ = expandControl.accessibilityPerformPress()

        guard let sheet = parentWindow.attachedSheet else { return nil }
        stylePresentedSheetWindow(sheet, parentAppearance: parentWindow.effectiveAppearance)
        return sheet
    }

    /// Presents the native `CodeSheetWindow` for the first embedded Markdown code block,
    /// guarding strictly against duplicate sheet attachment and synchronizing appearance,
    /// localization, and monochrome `NSTextView` selection onto the sheet window.
    @discardableResult
    public func presentFirstCodeExpandSheet() -> NSWindow? {
        guard let parentWindow = window, parentWindow.attachedSheet == nil else { return nil }
        layoutSubtreeIfNeeded()
        styleEmbeddedCodeViews(in: [])
        guard let codeView = embeddedCodeViewsForTesting.first else { return nil }
        guard let expandButton = Self.findCodeButton(named: "expandButton", in: codeView) else { return nil }

        expandButton.performClick(nil)

        guard let sheet = parentWindow.attachedSheet else { return nil }
        stylePresentedSheetWindow(sheet, parentAppearance: parentWindow.effectiveAppearance)
        return sheet
    }

    /// Applies FairyMac appearance, localization, and monochrome typography/selection styling
    /// to a presented `TableSheetWindow` or `CodeSheetWindow`.
    public func stylePresentedSheetWindow(_ sheet: NSWindow, parentAppearance: NSAppearance? = nil) {
        if let parentAppearance {
            sheet.appearance = parentAppearance
        } else if let hostAppearance = window?.effectiveAppearance {
            sheet.appearance = hostAppearance
        }
        let activeTheme = representedTheme ?? theme
        let localeID = representedLocaleIdentifier
        let typeName = String(describing: type(of: sheet))

        if let rootView = sheet.contentView {
            for label in Self.tableCellLabels(in: rootView, excluding: nil) {
                let styled = Self.applyInlineTypographyStyling(to: label.attributedText, theme: activeTheme)
                if styled !== label.attributedText && !styled.isEqual(to: label.attributedText) {
                    label.attributedText = styled
                }
                label.linkHighlightColor = FairyMacMarkdownTheme.linkHighlightBackgroundNS
                label.selectionBackgroundColor = FairyMacMarkdownTheme.selectionBackgroundNS
            }

            // Override native AppKit `NSTextView` selection color inside `CodeSheetWindow`
            // (and any other sheet text view) so zero system cobalt blue leaks.
            for textView in Self.allNSTextViews(in: rootView) {
                textView.selectedTextAttributes = [
                    .backgroundColor: FairyMacMarkdownTheme.selectionBackgroundNS,
                ]
                textView.insertionPointColor = FairyMacMarkdownTheme.bodyTextNS
            }

            // Localize `TableSheetWindow` and unlabeled `CodeSheetWindow` headers/titles.
            if typeName.contains("TableSheetWindow") {
                let tableTitle = Self.localizedString("markdown.table.title", localeIdentifier: localeID)
                sheet.title = tableTitle
                if let headerLabel = Self.findSheetTitleLabel(in: rootView) {
                    headerLabel.stringValue = tableTitle
                    headerLabel.sizeToFit()
                }
            } else if typeName.contains("CodeSheetWindow"), Self.isDefaultUnlabeledCodeSheetTitle(sheet.title) {
                let codeTitle = Self.localizedString("markdown.code.title", localeIdentifier: localeID)
                sheet.title = codeTitle
                if let headerLabel = Self.findSheetTitleLabel(in: rootView) {
                    headerLabel.stringValue = codeTitle
                    headerLabel.sizeToFit()
                }
            }

            rootView.needsLayout = true
            rootView.layoutSubtreeIfNeeded()
        }
    }

    /// Backwards-compatible alias for `stylePresentedSheetWindow(_:parentAppearance:)`.
    public func stylePresentedTableSheetWindow(_ sheet: NSWindow, parentAppearance: NSAppearance? = nil) {
        stylePresentedSheetWindow(sheet, parentAppearance: parentAppearance)
    }

    private func updateSheetObserverForCurrentWindow() {
        if observedSheetWindow === window { return }
        if let previousWindow = observedSheetWindow {
            FairyMacMarkdownSheetCoordinator.shared.unregister(self, from: previousWindow)
        }
        observedSheetWindow = window
        if let hostWindow = window {
            FairyMacMarkdownSheetCoordinator.shared.register(self, in: hostWindow)
        }
    }

    private static func findExpandControl(in tableView: NSView) -> NSView? {
        if let control = findTableControl(named: "expandControl", in: tableView) {
            return control
        }
        return tableView.subviews.last(where: { isTableTapControl($0) })
    }

    private static func findTableControl(named name: String, in tableView: NSView) -> NSView? {
        for child in Mirror(reflecting: tableView).children {
            if let label = child.label,
               label.contains(name),
               let view = child.value as? NSView {
                return view
            }
        }
        return nil
    }

    private static func findTableTitleLabel(in tableView: NSView) -> TextLabelView? {
        for child in Mirror(reflecting: tableView).children {
            if let label = child.label,
               label.contains("titleLabel"),
               let view = child.value as? TextLabelView {
                return view
            }
        }
        return tableView.subviews.first(where: { isTableTitleLabel($0) }) as? TextLabelView
    }

    private static func tableHiddenRowCount(in tableView: NSView, titleLabel: TextLabelView?) -> Int {
        for child in Mirror(reflecting: tableView).children where child.label == "display" {
            for displayChild in Mirror(reflecting: child.value).children where displayChild.label == "rowLimit" {
                for limitChild in Mirror(reflecting: displayChild.value).children where limitChild.label == "hiddenRowCount" {
                    if let count = limitChild.value as? Int {
                        return max(0, count)
                    }
                }
            }
        }
        if let raw = titleLabel?.attributedText.string,
           let range = raw.range(of: #"\d+"#, options: .regularExpression),
           let parsed = Int(raw[range]) {
            return max(0, parsed)
        }
        return 0
    }

    private static func findCodeButton(named name: String, in codeView: NSView) -> NSButton? {
        for child in Mirror(reflecting: codeView).children {
            if let label = child.label,
               label.contains(name),
               let button = child.value as? NSButton {
                return button
            }
        }
        return nil
    }

    private static func findSheetTitleLabel(in rootView: NSView) -> NSTextField? {
        func walk(_ view: NSView) -> NSTextField? {
            if let field = view as? NSTextField,
               String(describing: type(of: field)).contains("SheetTitleLabel") {
                return field
            }
            for subview in view.subviews {
                if let hit = walk(subview) { return hit }
            }
            return nil
        }
        return walk(rootView)
    }

    private static func allNSTextViews(in rootView: NSView) -> [NSTextView] {
        var result: [NSTextView] = []
        func walk(_ view: NSView) {
            if let tv = view as? NSTextView {
                result.append(tv)
                return
            }
            for subview in view.subviews {
                walk(subview)
            }
        }
        walk(rootView)
        return result
    }

    private func refreshContextSubviewsAppearance() {
        func walk(_ view: NSView) {
            if view !== self {
                view.viewDidChangeEffectiveAppearance()
            }
            for subview in view.subviews {
                walk(subview)
            }
        }
        for subview in subviews {
            walk(subview)
        }
    }

    private static func allTextLabels(in rootView: NSView) -> [TextLabelView] {
        var result: [TextLabelView] = []
        func walk(_ view: NSView) {
            if let label = view as? TextLabelView {
                result.append(label)
                return
            }
            for subview in view.subviews {
                walk(subview)
            }
        }
        walk(rootView)
        return result
    }

    private static func tableCellLabels(in rootView: NSView, excluding mainLabel: TextLabelView?) -> [TextLabelView] {
        var result: [TextLabelView] = []
        func walk(_ view: NSView) {
            if isCodeView(view) || isTableTitleLabel(view) { return }
            if let label = view as? TextLabelView {
                if mainLabel == nil || label !== mainLabel {
                    result.append(label)
                }
                return
            }
            for subview in view.subviews {
                walk(subview)
            }
        }
        walk(rootView)
        return result
    }

    /// Exposed for tests inspecting inline embedded `TableView` subviews.
    internal var embeddedTableViewsForTesting: [NSView] {
        var tables: [NSView] = []
        var seen = Set<ObjectIdentifier>()
        for box in trackedTableViews {
            if let view = box.value, Self.isTableView(view), seen.insert(ObjectIdentifier(view)).inserted {
                tables.append(view)
            }
        }
        for view in subviews where Self.isTableView(view) {
            if seen.insert(ObjectIdentifier(view)).inserted {
                tables.append(view)
            }
        }
        return tables
    }

    /// Exposed for tests inspecting inline embedded `CodeView` subviews.
    internal var embeddedCodeViewsForTesting: [NSView] {
        var codes: [NSView] = []
        var seen = Set<ObjectIdentifier>()
        for box in trackedCodeViews {
            if let view = box.value, Self.isCodeView(view), seen.insert(ObjectIdentifier(view)).inserted {
                codes.append(view)
            }
        }
        for view in subviews where Self.isCodeView(view) {
            if seen.insert(ObjectIdentifier(view)).inserted {
                codes.append(view)
            }
        }
        return codes
    }

    /// Exposed for tests inspecting inline embedded `TextLabelView` table cells.
    internal var embeddedTableCellLabelsForTesting: [TextLabelView] {
        embeddedTableViewsForTesting.flatMap { Self.tableCellLabels(in: $0, excluding: textLabelView) }
    }

    /// Exposed for tests verifying `TableTitleLabel`, controls, `TableView.contents`, and `CodeView` controls.
    internal var firstTableTitleLabelForTesting: TextLabelView? {
        embeddedTableViewsForTesting.first.flatMap { Self.findTableTitleLabel(in: $0) }
    }

    internal var firstTableExpandControlForTesting: NSView? {
        embeddedTableViewsForTesting.first.flatMap { Self.findExpandControl(in: $0) }
    }

    internal var firstTableCopyControlForTesting: NSView? {
        embeddedTableViewsForTesting.first.flatMap { Self.findTableControl(named: "copyControl", in: $0) }
    }

    internal var firstTableContentsForTesting: [[NSAttributedString]]? {
        guard let tableView = embeddedTableViewsForTesting.first else { return nil }
        for child in Mirror(reflecting: tableView).children where child.label == "contents" {
            return child.value as? [[NSAttributedString]]
        }
        return nil
    }

    internal var firstCodeExpandButtonForTesting: NSButton? {
        embeddedCodeViewsForTesting.first.flatMap { Self.findCodeButton(named: "expandButton", in: $0) }
    }

    internal var firstCodeCopyButtonForTesting: NSButton? {
        embeddedCodeViewsForTesting.first.flatMap { Self.findCodeButton(named: "copyButton", in: $0) }
    }

    // MARK: - Content Building & Streaming Helpers

    private func buildContent(
        from result: MarkdownParser.ParseResult,
        theme: MarkdownTheme,
        locale: Locale,
        isDark: Bool
    ) -> MarkdownContent {
        let appearance = NSAppearance(named: isDark ? .darkAqua : .aqua) ?? effectiveAppearance
        // Resolve a concrete body ink color inside the target appearance so SwiftMath renders
        // formula alpha masks consistently and Light/Dark switches always invert cleanly.
        var mathTheme = theme
        var builtContent: MarkdownContent?
        appearance.performAsCurrentDrawingAppearance {
            mathTheme.colors.body = theme.colors.body.usingColorSpace(.sRGB) ?? theme.colors.body
            builtContent = MarkdownContent(repairing: result, theme: mathTheme, locale: locale)
        }
        return builtContent ?? MarkdownContent(repairing: result, theme: mathTheme, locale: locale)
    }

    private func handleStreamAnimationStateChange() {
        if finishesStreamWhenStill, !hasPendingFinalStreamDelivery, !streamLabel.isAnimating {
            finishStream()
        }
    }

    private func finishStream() {
        finishesStreamWhenStill = false
        hasPendingFinalStreamDelivery = false
        isStreaming = false
    }

    private func updateSpokenText() {
        guard window != nil, !spokenTextIsCurrent else { return }
        spokenTextIsCurrent = true
        let spoken = Self.spokenText(textLabelView.attributedText)
        textLabelView.setAccessibilityLabel(spoken.isEmpty ? nil : spoken)
    }

    private func nearestEnclosingScrollView() -> NSScrollView? {
        var current = superview
        while let view = current {
            if let scrollView = view as? NSScrollView {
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

    private static func isSingleTableOnly(in blocks: [MarkdownBlockNode]) -> Bool {
        guard blocks.count == 1, case .table = blocks[0] else { return false }
        return true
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

private struct WeakMacStreamViewBox: @unchecked Sendable {
    weak var value: FairyMacMarkdownStreamView?
    init(_ value: FairyMacMarkdownStreamView) {
        self.value = value
    }
}

private struct WeakNSViewBox: @unchecked Sendable {
    weak var value: NSView?
    init(_ value: NSView) {
        self.value = value
    }
}

/// Window-level `@MainActor` coordinator managing sheet lifecycle notifications (`O(1)` observer
/// pair per hosted `NSWindow`), monochrome/localized sheet styling, and real-UI double-sheet
/// re-entry prevention across all `FairyMacMarkdownStreamView` instances in the same window.
@MainActor
internal final class FairyMacMarkdownSheetCoordinator {
    static let shared = FairyMacMarkdownSheetCoordinator()

    private final class WindowRegistration {
        let views = NSHashTable<FairyMacMarkdownStreamView>.weakObjects()
        nonisolated(unsafe) var willBeginObserver: NSObjectProtocol?
        nonisolated(unsafe) var didEndObserver: NSObjectProtocol?
        var isSheetActive: Bool = false

        deinit {
            if let willBeginObserver {
                NotificationCenter.default.removeObserver(willBeginObserver)
            }
            if let didEndObserver {
                NotificationCenter.default.removeObserver(didEndObserver)
            }
        }
    }

    private let registrations = NSMapTable<NSWindow, WindowRegistration>.weakToStrongObjects()

    private init() {}

    func register(_ view: FairyMacMarkdownStreamView, in window: NSWindow) {
        let registration: WindowRegistration
        if let existing = registrations.object(forKey: window) {
            registration = existing
        } else {
            let created = WindowRegistration()
            created.willBeginObserver = NotificationCenter.default.addObserver(
                forName: NSWindow.willBeginSheetNotification,
                object: window,
                queue: nil
            ) { [weak window] _ in
                Self.runOnMainSync {
                    guard let window else { return }
                    FairyMacMarkdownSheetCoordinator.shared.handleWillBeginSheet(for: window)
                }
            }
            created.didEndObserver = NotificationCenter.default.addObserver(
                forName: NSWindow.didEndSheetNotification,
                object: window,
                queue: nil
            ) { [weak window] _ in
                Self.runOnMainSync {
                    guard let window else { return }
                    FairyMacMarkdownSheetCoordinator.shared.handleDidEndSheet(for: window)
                }
            }
            registrations.setObject(created, forKey: window)
            registration = created
        }

        registration.views.add(view)
        view.setExpandControlsEnabled(window.attachedSheet == nil && !registration.isSheetActive)
    }

    func unregister(_ view: FairyMacMarkdownStreamView, from window: NSWindow) {
        guard let registration = registrations.object(forKey: window) else { return }
        registration.views.remove(view)
        if registration.views.allObjects.isEmpty {
            if let obs = registration.willBeginObserver {
                NotificationCenter.default.removeObserver(obs)
                registration.willBeginObserver = nil
            }
            if let obs = registration.didEndObserver {
                NotificationCenter.default.removeObserver(obs)
                registration.didEndObserver = nil
            }
            registrations.removeObject(forKey: window)
        }
    }

    func observerPairCount(for window: NSWindow) -> Int {
        guard let registration = registrations.object(forKey: window) else { return 0 }
        return (registration.willBeginObserver != nil && registration.didEndObserver != nil) ? 1 : 0
    }

    private func handleWillBeginSheet(for window: NSWindow) {
        guard let registration = registrations.object(forKey: window) else { return }
        registration.isSheetActive = true

        let liveViews = registration.views.allObjects
        for view in liveViews {
            view.setExpandControlsEnabled(false)
        }

        if let sheet = window.attachedSheet ?? window.sheets.last {
            styleSheetIfSupported(sheet, in: window, liveViews: liveViews)
        } else {
            // AppKit posts `willBeginSheetNotification` before assigning `window.attachedSheet`;
            // style the attached sheet on the immediate next main-queue turn before presentation completes.
            DispatchQueue.main.async { [weak window] in
                guard let window else { return }
                FairyMacMarkdownSheetCoordinator.shared.styleActiveSheetIfPresent(in: window)
            }
        }
    }

    private func styleActiveSheetIfPresent(in window: NSWindow) {
        guard let registration = registrations.object(forKey: window),
              let sheet = window.attachedSheet ?? window.sheets.last else { return }
        styleSheetIfSupported(sheet, in: window, liveViews: registration.views.allObjects)
    }

    private func styleSheetIfSupported(
        _ sheet: NSWindow,
        in window: NSWindow,
        liveViews: [FairyMacMarkdownStreamView]
    ) {
        let typeName = String(describing: type(of: sheet))
        if typeName.contains("TableSheetWindow") || typeName.contains("CodeSheetWindow") {
            liveViews.first?.stylePresentedSheetWindow(sheet, parentAppearance: window.effectiveAppearance)
        }
    }

    private func handleDidEndSheet(for window: NSWindow) {
        guard let registration = registrations.object(forKey: window) else { return }
        registration.isSheetActive = false

        let liveViews = registration.views.allObjects
        for view in liveViews {
            view.setExpandControlsEnabled(true)
        }
    }

    private nonisolated static func runOnMainSync(_ work: @MainActor @escaping () -> Void) {
        if Thread.isMainThread {
            MainActor.assumeIsolated {
                work()
            }
        } else {
            Task { @MainActor in
                work()
            }
        }
    }
}

/// Strictly-scoped runtime guard applied ONLY to marked `TableView.expandControl` instances
/// (`TableTapControl`) so rapid double-clicks or repeated accessibility presses while
/// `window.attachedSheet != nil` can never queue a duplicate `TableSheetWindow`.
@MainActor
private enum TableTapControlSheetGuard {
    private nonisolated(unsafe) static var expandMarkerKey: UInt8 = 0
    private static var guardedClasses = Set<ObjectIdentifier>()

    static func installAndMark(_ expandControl: NSView) {
        objc_setAssociatedObject(
            expandControl,
            &expandMarkerKey,
            NSNumber(value: true),
            .OBJC_ASSOCIATION_RETAIN_NONATOMIC
        )
        guard let cls: AnyClass = object_getClass(expandControl) else { return }
        let id = ObjectIdentifier(cls)
        guard guardedClasses.insert(id).inserted else { return }

        guardAccessibilityPerformPress(on: cls)
        guardMouseUp(on: cls)
    }

    private static func guardAccessibilityPerformPress(on cls: AnyClass) {
        let selector = #selector(NSView.accessibilityPerformPress)
        guard let method = class_getInstanceMethod(cls, selector) else { return }
        typealias OriginalIMP = @convention(c) (AnyObject, Selector) -> ObjCBool
        let original = unsafeBitCast(method_getImplementation(method), to: OriginalIMP.self)
        let block: @convention(block) (AnyObject) -> ObjCBool = { target in
            if Self.shouldBlockExpand(target) {
                return ObjCBool(false)
            }
            return original(target, selector)
        }
        method_setImplementation(method, imp_implementationWithBlock(block))
    }

    private static func guardMouseUp(on cls: AnyClass) {
        let selector = #selector(NSResponder.mouseUp(with:))
        guard let method = class_getInstanceMethod(cls, selector) else { return }
        typealias OriginalIMP = @convention(c) (AnyObject, Selector, NSEvent) -> Void
        let original = unsafeBitCast(method_getImplementation(method), to: OriginalIMP.self)
        let block: @convention(block) (AnyObject, NSEvent) -> Void = { target, event in
            if Self.shouldBlockExpand(target) {
                return
            }
            original(target, selector, event)
        }
        method_setImplementation(method, imp_implementationWithBlock(block))
    }

    private nonisolated static func shouldBlockExpand(_ target: AnyObject) -> Bool {
        guard (objc_getAssociatedObject(target, &expandMarkerKey) as? NSNumber)?.boolValue == true else {
            return false
        }
        guard Thread.isMainThread else { return false }
        nonisolated(unsafe) let unsafeTarget = target
        return MainActor.assumeIsolated {
            (unsafeTarget as? NSView)?.window?.attachedSheet != nil
        }
    }
}
