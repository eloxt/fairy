import AppKit
import CoreText
import FairyCore
import Litext
import LitextAnimation
import MarkdownParser
import MarkdownView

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

    /// Optional quote-reply callback surfaced in the native selection context menu.
    public var onQuoteReply: (() -> Void)?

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
    private nonisolated(unsafe) var willBeginSheetObserver: NSObjectProtocol?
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
        if let willBeginSheetObserver {
            NotificationCenter.default.removeObserver(willBeginSheetObserver)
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

        if finishesStreamWhenStill, !streamLabel.isAnimating {
            Task { @MainActor [weak self] in
                self?.handleStreamAnimationStateChange()
            }
        }
    }

    /// Shared idempotent inline typography pass used by `decorate(inlineText:theme:)`,
    /// `applyDocument(_:newContextViews:animated:)`, embedded `TableView` cells, and `TableSheetWindow`.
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
            }
        }
        guard needsMutation else { return input }

        let mutable = NSMutableAttributedString(attributedString: input)

        // 1. Convert MarkdownView's default thick-underline emphasis into true italic typography
        // while strictly preserving monospace and heading font families and exact point sizes.
        mutable.enumerateAttribute(.underlineStyle, in: fullRange, options: []) { value, range, _ in
            guard let style = value as? Int, style == NSUnderlineStyle.thick.rawValue else { return }
            mutable.removeAttribute(.underlineStyle, range: range)
            mutable.removeAttribute(.underlineColor, range: range)

            mutable.enumerateAttribute(.font, in: range, options: []) { fontVal, fontRange, _ in
                let italicFont = Self.italicVariant(of: fontVal as? NSFont, theme: theme)
                mutable.addAttribute(.font, value: italicFont, range: fontRange)
            }
        }

        // 2. Style all `.link` runs with a restrained single `inkMuted` underline.
        mutable.enumerateAttribute(.link, in: fullRange, options: []) { value, range, _ in
            guard value != nil else { return }
            mutable.addAttributes(
                [
                    .underlineStyle: NSUnderlineStyle.single.rawValue,
                    .underlineColor: FairyMacMarkdownTheme.linkUnderlineNS,
                ],
                range: range
            )
        }

        return mutable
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

        let converted = NSFontManager.shared.convert(existingFont, toHaveTrait: .italicFontMask)
        if converted.fontDescriptor.symbolicTraits.contains(.italic),
           abs(converted.pointSize - existingFont.pointSize) < 0.01 {
            return converted
        }

        // Preserve original font family and exact point size using an affine oblique transform
        // instead of ever downgrading to `theme.fonts.italic`.
        return obliqueVariant(of: existingFont)
    }

    private static func obliqueVariant(of font: NSFont) -> NSFont {
        var matrix = obliqueSkewMatrix
        return CTFontCreateWithFontDescriptor(font.fontDescriptor as CTFontDescriptor, font.pointSize, &matrix) as NSFont
    }

    // MARK: - Embedded TableView, CodeView & TableSheetWindow Styling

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

    private func styleEmbeddedCodeViews(in newContextViews: [NSView]) {
        for view in newContextViews where Self.isCodeView(view) {
            if !trackedCodeViews.contains(where: { $0.value === view }) {
                trackedCodeViews.append(WeakNSViewBox(view))
            }
        }
        trackedCodeViews.removeAll { $0.value == nil }

        for codeView in embeddedCodeViewsForTesting {
            for label in Self.allTextLabels(in: codeView) {
                label.linkHighlightColor = FairyMacMarkdownTheme.linkHighlightBackgroundNS
                label.selectionBackgroundColor = FairyMacMarkdownTheme.selectionBackgroundNS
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

        // 1. Style stored `TableView.contents` mutable attributed strings in place so
        // `TableSheetContent(tableView)` -> `TableSheetWindow` inherits styled links
        // and true italic emphasis across all rows (including sorted and large sheets).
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
        // `self.textLabelView` and any `CodeView` descendants).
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
        }
    }

    /// Presents the native `TableSheetWindow` for the first embedded Markdown table,
    /// guarding strictly against duplicate sheet attachment and synchronizing appearance
    /// and monochrome interaction tokens onto the sheet window.
    @discardableResult
    public func presentFirstTableExpandSheet() -> NSWindow? {
        guard let parentWindow = window, parentWindow.attachedSheet == nil else { return nil }
        layoutSubtreeIfNeeded()
        styleEmbeddedTableViews(in: [])
        guard let tableView = embeddedTableViewsForTesting.first else { return nil }
        guard let expandControl = Self.findExpandControl(in: tableView) else { return nil }

        _ = expandControl.accessibilityPerformPress()

        guard let sheet = parentWindow.attachedSheet else { return nil }
        stylePresentedTableSheetWindow(sheet, parentAppearance: parentWindow.effectiveAppearance)
        return sheet
    }

    /// Applies FairyMac appearance and monochrome typography/highlight styling to a `TableSheetWindow`.
    public func stylePresentedTableSheetWindow(_ sheet: NSWindow, parentAppearance: NSAppearance? = nil) {
        if let parentAppearance {
            sheet.appearance = parentAppearance
        } else if let hostAppearance = window?.effectiveAppearance {
            sheet.appearance = hostAppearance
        }
        let activeTheme = representedTheme ?? theme
        if let rootView = sheet.contentView {
            for label in Self.tableCellLabels(in: rootView, excluding: nil) {
                let styled = Self.applyInlineTypographyStyling(to: label.attributedText, theme: activeTheme)
                if styled !== label.attributedText && !styled.isEqual(to: label.attributedText) {
                    label.attributedText = styled
                }
                label.linkHighlightColor = FairyMacMarkdownTheme.linkHighlightBackgroundNS
                label.selectionBackgroundColor = FairyMacMarkdownTheme.selectionBackgroundNS
            }
            rootView.layoutSubtreeIfNeeded()
        }
    }

    private func updateSheetObserverForCurrentWindow() {
        if observedSheetWindow === window { return }
        if let willBeginSheetObserver {
            NotificationCenter.default.removeObserver(willBeginSheetObserver)
            self.willBeginSheetObserver = nil
        }
        observedSheetWindow = window
        guard let hostWindow = window else { return }

        let weakSelf = WeakMacStreamViewBox(self)
        willBeginSheetObserver = NotificationCenter.default.addObserver(
            forName: NSWindow.willBeginSheetNotification,
            object: hostWindow,
            queue: .main
        ) { [weak hostWindow] _ in
            Task { @MainActor [weak hostWindow] in
                guard let self = weakSelf.value,
                      let hostWindow,
                      let sheet = hostWindow.attachedSheet else { return }
                let typeName = String(describing: type(of: sheet))
                if typeName.contains("TableSheetWindow") || typeName.contains("CodeSheetWindow") {
                    self.stylePresentedTableSheetWindow(sheet, parentAppearance: hostWindow.effectiveAppearance)
                }
            }
        }
    }

    private static func findExpandControl(in tableView: NSView) -> NSView? {
        // Prefer exact property lookup via Mirror for `expandControl`, falling back to last TableTapControl.
        for child in Mirror(reflecting: tableView).children {
            if let label = child.label,
               label.contains("expandControl"),
               let view = child.value as? NSView {
                return view
            }
        }
        return tableView.subviews.last(where: { isTableTapControl($0) })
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
            if isCodeView(view) { return }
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
