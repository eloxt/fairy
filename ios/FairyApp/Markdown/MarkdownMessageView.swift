import CoreText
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
///   replace `*emphasis*` thick underline with true italic typography (preserving monospace & heading
///   font families via an affine oblique transform when needed), trim trailing newlines, and apply
///   the exact same typography + monochrome highlight styling to embedded `TableView` cells and
///   expanded `TableSheetViewController` sheets.
/// - Provides native `Litext` selection edit menu actions (`Copy` and `Quote Reply`) so outer
///   SwiftUI `.contextMenu` interactions do not hijack text selection or handle drags.
/// - Enables `textLabelView.tiledDrawing` (`4096pt` threshold) for memory-safe long replies.
/// - Deduplicates `UITraitUserInterfaceStyle`, SwiftUI `colorScheme`, and `WindowAppearanceAnchor`
///   updates so each Light/Dark transition performs a single SwiftMath-safe `MarkdownContent` rebuild.
/// - Disables `LTXFadeInAnimator` and `contextViewFadeDuration` when Reduce Motion is enabled,
///   routes historical messages through `setContentImmediately`, preserves end-of-stream fade-in for
///   final streamed chunks, and cancels pending work on cell reuse without flushing stale messages.
/// - Enforces `FairyMarkdownLinkPolicy` on every link tap.
@MainActor
public final class FairyMarkdownStreamView: MarkdownStreamView {
    private enum InlineDecorationCacheKey: Hashable { case fairyIOS }

    private static let obliqueSkewMatrix = CGAffineTransform(a: 1, b: 0, c: 0.2, d: 1, tx: 0, ty: 0)
    private static let tableExpandActionIdentifier = UIAction.Identifier("com.fairy.markdown.tableExpandStyleSync")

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

    /// Optional quote-reply callback surfaced in the native `Litext` selection edit menu
    /// and the standalone pure-table title-bar context menu.
    public var onQuoteReply: (() -> Void)? {
        didSet {
            if !isSingleTableDocument {
                hideTableTitleContextMenuStrip()
            }
        }
    }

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
    private var representedUserInterfaceStyle: UIUserInterfaceStyle = .unspecified
    private var hasPendingFinalStreamDelivery: Bool = false
    private var trackedTableViews: [WeakViewBox] = []
    private var tableSheetObserver: TableSheetStyleObserver?
    private var tableTitleContextMenuView: TableTitleContextMenuHitView?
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
        configureMonochromeInteractionColors()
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
            hasPendingFinalStreamDelivery = false
            isStreaming = false
        } else {
            if animator == nil {
                animator = LTXFadeInAnimator(configuration: Self.revealConfiguration)
            }
            contextViewFadeDuration = Self.revealDuration
        }
    }

    /// Configures content, streaming identity, Reduce Motion behavior, cell-reuse cancellation,
    /// and end-of-stream fade-in guard.
    public func configure(
        markdown: String,
        messageID: AnyHashable,
        isStreaming: Bool,
        theme: MarkdownTheme = FairyIOSMarkdownTheme.default,
        locale: Locale = .autoupdatingCurrent,
        interfaceStyleOverride: UIUserInterfaceStyle? = nil
    ) {
        applyReduceMotionPreference()
        configureMonochromeInteractionColors()

        let isFirstFill = representedIdentity != messageID
        let animates = !reduceMotionProvider()
        let effectiveStyle = resolvedInterfaceStyle(override: interfaceStyleOverride)

        // Cell reuse (messageID changed): cancel any pending coalesced chunk of the previous message
        // via `setContentImmediately` BEFORE toggling `self.isStreaming`, so `MarkdownStreamView.isStreaming.didSet`
        // never flushes a stale message into the recycled cell.
        if isFirstFill {
            finishesStreamWhenStill = false
            hasPendingFinalStreamDelivery = false
            streamIdentity = messageID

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
        let styleChanged = representedUserInterfaceStyle != .unspecified && representedUserInterfaceStyle != effectiveStyle

        if markdownChanged || themeChanged || localeChanged || styleChanged {
            let result = FairyMarkdownCache.shared.parseResult(for: markdown, isStreaming: isStreaming)
            let repairedContent = buildContent(
                from: result,
                theme: theme,
                locale: locale,
                interfaceStyle: effectiveStyle
            )

            representedMarkdown = markdown
            representedTheme = theme
            representedLocaleIdentifier = locale.identifier
            representedParseResult = result
            representedUserInterfaceStyle = effectiveStyle
            hasFullWidthBlock = Self.containsFullWidthBlock(in: repairedContent.blocks)
            isSingleTableDocument = Self.isSingleTableOnly(in: repairedContent.blocks)

            if styleChanged {
                appearanceRebuildCount += 1
            }

            let mustReplaceImmediately = themeChanged || localeChanged || styleChanged || !self.isStreaming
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

    /// Forces a deduplicated, SwiftMath-safe single `MarkdownContent` rebuild when
    /// `UIUserInterfaceStyle` changes across trait changes, SwiftUI `colorScheme`, or `WindowAppearanceAnchor`.
    public func handleAppearanceChange(targetStyle: UIUserInterfaceStyle? = nil) {
        let effectiveStyle = resolvedInterfaceStyle(override: targetStyle)
        guard effectiveStyle != representedUserInterfaceStyle else { return }
        guard let result = representedParseResult else {
            representedUserInterfaceStyle = effectiveStyle
            return
        }
        let activeTheme = representedTheme ?? theme
        let locale = representedLocaleIdentifier.map(Locale.init(identifier:)) ?? .autoupdatingCurrent
        let rebuilt = buildContent(
            from: result,
            theme: activeTheme,
            locale: locale,
            interfaceStyle: effectiveStyle
        )
        representedUserInterfaceStyle = effectiveStyle
        appearanceRebuildCount += 1
        setContentImmediately(rebuilt, theme: activeTheme)
        configureMonochromeInteractionColors()
        styleEmbeddedTableViews(in: [])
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
        styleEmbeddedTableViews(in: [])
        updateTableTitleContextMenuStrip()
        updateTilesAfterListLayout()
    }

    override public func didMoveToWindow() {
        super.didMoveToWindow()
        trackedScrollView = nearestEnclosingScrollView()
        updateSpokenText()
    }

    /// Native `Litext` selection edit menu providing Copy and Quote Reply alongside system actions.
    override public func textLabelView(
        _ label: TextLabelView,
        editMenuForSelection selection: NSRange,
        suggestedActions: [UIMenuElement]
    ) -> UIMenu? {
        let localeCode = FairyLanguageStore.shared.resolvedBundleCode
        var fairyActions: [UIMenuElement] = []

        let selectedText = Self.selectedPlainText(in: label, range: selection, fallback: representedMarkdown ?? "")
        let copyAction = UIAction(
            title: FairyL10n.string("common.copy", locale: localeCode),
            image: UIImage(systemName: "doc.on.doc")
        ) { _ in
            UIPasteboard.general.string = selectedText
            FairyHaptics.selection()
        }
        fairyActions.append(copyAction)

        if let quoteHandler = onQuoteReply {
            let quoteAction = UIAction(
                title: FairyL10n.string("chat.action.quote", locale: localeCode),
                image: UIImage(systemName: "arrowshape.turn.up.left")
            ) { _ in
                quoteHandler()
            }
            fairyActions.append(quoteAction)
        }

        let filteredSuggested = Self.removingDuplicateCopyCommands(from: suggestedActions)
        return UIMenu(children: fairyActions + filteredSuggested)
    }

    /// Applies Fairy inline typography rules to inline attributed text:
    /// - Replaces MarkdownView's default thick-underline `*emphasis*` with true italic typography
    ///   (preserving monospace and heading font families/sizes).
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
        updateTableTitleContextMenuStrip()
        spokenTextIsCurrent = false
        updateSpokenText()

        if finishesStreamWhenStill, !streamLabel.isAnimating {
            Task { @MainActor [weak self] in
                self?.handleStreamAnimationStateChange()
            }
        }
    }

    /// Shared idempotent inline typography pass used by `decorate(inlineText:theme:)`,
    /// `applyDocument(_:newContextViews:animated:)`, and embedded `TableView` / `TableSheetViewController` cells.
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

        // 1. Convert MarkdownView's default thick-underline emphasis into true italic typography
        // while preserving monospace and heading font families and exact point sizes.
        mutable.enumerateAttribute(.underlineStyle, in: fullRange, options: []) { value, range, _ in
            guard let style = value as? Int, style == NSUnderlineStyle.thick.rawValue else { return }
            mutable.removeAttribute(.underlineStyle, range: range)
            mutable.removeAttribute(.underlineColor, range: range)

            mutable.enumerateAttribute(.font, in: range, options: []) { fontVal, fontRange, _ in
                let italicFont = Self.italicVariant(of: fontVal as? UIFont, theme: theme)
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

    private static func italicVariant(of existingFont: UIFont?, theme: MarkdownTheme) -> UIFont {
        guard let existingFont else {
            return theme.fonts.italic
        }
        if existingFont == theme.fonts.body {
            return theme.fonts.italic
        }
        let traits = existingFont.fontDescriptor.symbolicTraits
        let isMonospace = existingFont == theme.fonts.codeInline
            || existingFont == theme.fonts.code
            || traits.contains(.traitMonoSpace)
        if isMonospace {
            return obliqueVariant(of: existingFont)
        }

        let combinedTraits = traits.union(.traitItalic)
        if let descriptor = existingFont.fontDescriptor.withSymbolicTraits(combinedTraits) {
            let candidate = UIFont(descriptor: descriptor, size: existingFont.pointSize)
            if candidate.fontDescriptor.symbolicTraits.contains(.traitItalic),
               abs(candidate.pointSize - existingFont.pointSize) < 0.01 {
                return candidate
            }
        }

        // Preserve original font family and point size using an affine oblique transform
        // instead of ever downgrading to `theme.fonts.italic`.
        return obliqueVariant(of: existingFont)
    }

    private static func obliqueVariant(of font: UIFont) -> UIFont {
        var matrix = obliqueSkewMatrix
        let descriptor = font.fontDescriptor.withMatrix(matrix)
        return CTFontCreateWithFontDescriptor(descriptor as CTFontDescriptor, font.pointSize, &matrix) as UIFont
    }

    // MARK: - Embedded TableView & TableSheet Styling

    private func configureMonochromeInteractionColors() {
        textLabelView.linkHighlightColor = FairyIOSMarkdownTheme.linkHighlightBackgroundUI
        textLabelView.selectionBackgroundColor = FairyIOSMarkdownTheme.selectionBackgroundUI
    }

    private static func isTableView(_ view: UIView) -> Bool {
        String(describing: type(of: view)) == "TableView"
    }

    private static func isCodeView(_ view: UIView) -> Bool {
        String(describing: type(of: view)) == "CodeView"
    }

    private func styleEmbeddedTableViews(in newContextViews: [UIView]) {
        for view in newContextViews where Self.isTableView(view) {
            if !trackedTableViews.contains(where: { $0.value === view }) {
                trackedTableViews.append(WeakViewBox(view))
            }
        }
        trackedTableViews.removeAll { box in
            guard let view = box.value else { return true }
            return view.superview !== self || view.isHidden
        }

        for tableView in embeddedTableViewsForTesting {
            styleTableView(tableView)
        }
    }

    private func styleTableView(_ tableView: UIView) {
        let activeTheme = representedTheme ?? theme

        // 1. Style stored `TableView.contents` mutable attributed strings in place so
        // `TableSheetContent(tableView)` -> `TableSheetViewController` inherits styled links
        // and true italic emphasis across all rows (including sorted and >100-row sheets).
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
            label.linkHighlightColor = FairyIOSMarkdownTheme.linkHighlightBackgroundUI
            label.selectionBackgroundColor = FairyIOSMarkdownTheme.selectionBackgroundUI
        }
        if mutatedCellText {
            tableView.setNeedsLayout()
        }

        // 3. Hook the inline table's expand control so the presented `TableSheetViewController`
        // also receives monochrome `linkHighlightColor` / `selectionBackgroundColor` and styled cells.
        installTableExpandHookIfNeeded(on: tableView)
    }

    private func installTableExpandHookIfNeeded(on tableView: UIView) {
        let controls = tableView.subviews.compactMap { $0 as? UIControl }
        guard let expandControl = controls.last else { return }
        expandControl.removeAction(identifiedBy: Self.tableExpandActionIdentifier, for: .touchUpInside)
        let action = UIAction(identifier: Self.tableExpandActionIdentifier) { [weak self, weak tableView] _ in
            Task { @MainActor [weak self, weak tableView] in
                guard let self, let tableView else { return }
                await Task.yield()
                self.syncPresentedTableSheet(from: tableView)
            }
        }
        expandControl.addAction(action, for: .touchUpInside)
    }

    private func syncPresentedTableSheet(from anchorView: UIView) {
        guard var presenter = sequence(first: anchorView as UIResponder, next: \.next)
            .first(where: { $0 is UIViewController }) as? UIViewController else {
            return
        }
        while let presented = presenter.presentedViewController, !presented.isBeingDismissed {
            presenter = presented
        }
        let targetController: UIViewController
        if let nav = presenter as? UINavigationController, let top = nav.topViewController {
            targetController = top
        } else {
            targetController = presenter
        }
        stylePresentedTableSheetViewController(targetController)
    }

    /// Styles `TableSheetViewController` cell labels (monochrome `linkHighlightColor`,
    /// `selectionBackgroundColor`, and inline link/emphasis typography) and keeps them styled on scroll.
    internal func stylePresentedTableSheetViewController(_ viewController: UIViewController) {
        let activeTheme = representedTheme ?? theme
        Self.applyTableSheetCellStyling(in: viewController.view, theme: activeTheme)
        if let collectionView = Self.findFirstCollectionView(in: viewController.view) {
            tableSheetObserver = TableSheetStyleObserver(collectionView: collectionView, theme: activeTheme)
        }
    }

    private static func applyTableSheetCellStyling(in rootView: UIView, theme: MarkdownTheme) {
        for label in tableCellLabels(in: rootView, excluding: nil) {
            let styled = applyInlineTypographyStyling(to: label.attributedText, theme: theme)
            if styled !== label.attributedText && !styled.isEqual(to: label.attributedText) {
                label.attributedText = styled
            }
            label.linkHighlightColor = FairyIOSMarkdownTheme.linkHighlightBackgroundUI
            label.selectionBackgroundColor = FairyIOSMarkdownTheme.selectionBackgroundUI
        }
    }

    private static func findFirstCollectionView(in rootView: UIView) -> UICollectionView? {
        if let cv = rootView as? UICollectionView { return cv }
        for subview in rootView.subviews {
            if let found = findFirstCollectionView(in: subview) { return found }
        }
        return nil
    }

    private static func tableCellLabels(in rootView: UIView, excluding mainLabel: TextLabelView?) -> [TextLabelView] {
        var result: [TextLabelView] = []
        func walk(_ view: UIView) {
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

    /// Exposed for tests inspecting inline embedded table views currently mounted and visible
    /// inside this stream view (strictly excluding offscreen stashed views in `ReusableViewProvider`).
    internal var embeddedTableViewsForTesting: [UIView] {
        subviews.filter { Self.isTableView($0) && !$0.isHidden }
    }

    /// Exposed for tests inspecting inline embedded `TextLabelView` table cells.
    internal var embeddedTableCellLabelsForTesting: [TextLabelView] {
        embeddedTableViewsForTesting.flatMap { Self.tableCellLabels(in: $0, excluding: textLabelView) }
    }

    /// Exposed for tests verifying the non-scrolling pure-table title-bar context menu strip.
    internal var tableTitleContextMenuViewForTesting: UIView? {
        guard let strip = tableTitleContextMenuView, !strip.isHidden else { return nil }
        return strip
    }

    /// Exposed for tests inspecting the underlying title-bar hit view even when hidden after reuse.
    internal var rawTableTitleContextMenuViewForTesting: UIView? {
        tableTitleContextMenuView
    }

    /// Exposed for tests verifying localized Copy / Quote Reply menu actions on the pure-table title bar.
    internal func tableTitleContextMenuForTesting() -> UIMenu? {
        guard let strip = tableTitleContextMenuView, !strip.isHidden else { return nil }
        return strip.makeContextMenu()
    }

    private func hideTableTitleContextMenuStrip() {
        tableTitleContextMenuView?.isHidden = true
        tableTitleContextMenuView?.isUserInteractionEnabled = false
        tableTitleContextMenuView?.frame = .zero
    }

    private func updateTableTitleContextMenuStrip() {
        let activeTables = subviews.filter { Self.isTableView($0) && !$0.isHidden }
        guard isSingleTableDocument,
              activeTables.count == 1,
              let tableView = activeTables.first,
              let scrollView = tableView.subviews.first(where: { $0 is UIScrollView }) else {
            hideTableTitleContextMenuStrip()
            return
        }

        tableView.layoutIfNeeded()

        let controls = tableView.subviews
            .compactMap { $0 as? UIControl }
            .filter { !$0.isHidden }
        let controlsMinX = controls.map(\.frame.minX).min() ?? tableView.bounds.width
        let barHeight = scrollView.frame.minY
        let stripWidth = max(0, controlsMinX - 4)

        guard stripWidth >= 24, barHeight >= 16 else {
            hideTableTitleContextMenuStrip()
            return
        }

        let strip: TableTitleContextMenuHitView
        if let existing = tableTitleContextMenuView {
            strip = existing
        } else {
            let created = TableTitleContextMenuHitView()
            created.onCopyTable = { [weak self] in
                guard let self, let markdown = self.representedMarkdown, !markdown.isEmpty else { return }
                UIPasteboard.general.string = markdown
                FairyHaptics.selection()
            }
            created.quoteReplyProvider = { [weak self] in
                guard let self, self.isSingleTableDocument else { return nil }
                return self.onQuoteReply
            }
            addSubview(created)
            tableTitleContextMenuView = created
            strip = created
        }

        let localRect = CGRect(x: 0, y: 0, width: stripWidth, height: barHeight)
        strip.frame = tableView.convert(localRect, to: self)
        strip.isHidden = false
        strip.isUserInteractionEnabled = true
        bringSubviewToFront(strip)
    }

    // MARK: - Edit Menu Helpers

    private static func selectedPlainText(in label: TextLabelView, range: NSRange, fallback: String) -> String {
        let text = label.attributedText
        guard range.location != NSNotFound,
              range.length > 0,
              range.location >= 0,
              range.location + range.length <= text.length else {
            return fallback
        }
        let substring = text.attributedSubstring(from: range)
        let plain = spokenText(substring)
        return plain.isEmpty ? fallback : plain
    }

    private static func removingDuplicateCopyCommands(from elements: [UIMenuElement]) -> [UIMenuElement] {
        elements.compactMap { element in
            if let command = element as? UICommand, command.action == #selector(UIResponderStandardEditActions.copy(_:)) {
                return nil
            }
            if let menu = element as? UIMenu {
                let filtered = removingDuplicateCopyCommands(from: menu.children)
                return filtered.isEmpty ? nil : menu.replacingChildren(filtered)
            }
            return element
        }
    }

    // MARK: - Content Building & Streaming Helpers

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

    /// Deterministic size calculation shared by `MarkdownMessageRepresentable.sizeThatFits` and tests.
    internal static func resolvedSize(
        proposal: ProposedViewSize,
        maxWidth: CGFloat,
        uiView: FairyMarkdownStreamView
    ) -> CGSize {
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

private struct WeakStreamViewBox: @unchecked Sendable {
    weak var value: FairyMarkdownStreamView?
    init(_ value: FairyMarkdownStreamView) {
        self.value = value
    }
}

private struct WeakViewBox {
    weak var value: UIView?
    init(_ value: UIView) {
        self.value = value
    }
}

/// Transparent hit target positioned strictly over the non-control, non-scrolling left region of
/// a standalone `TableView`'s title bar. Enables native long-press Copy / Quote Reply without
/// overlapping `Litext` cells or `copyControl` / `expandControl`, while remaining outside the
/// table's `HorizontalScrollView` so left-swipe-to-reply continues to work on wide tables.
@MainActor
private final class TableTitleContextMenuHitView: UIView, UIContextMenuInteractionDelegate {
    var onCopyTable: (() -> Void)?
    var quoteReplyProvider: (() -> (() -> Void)?)?

    override init(frame: CGRect) {
        super.init(frame: frame)
        backgroundColor = .clear
        isOpaque = false
        addInteraction(UIContextMenuInteraction(delegate: self))
    }

    @available(*, unavailable)
    required init?(coder _: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    func makeContextMenu() -> UIMenu {
        let localeCode = FairyLanguageStore.shared.resolvedBundleCode
        var actions: [UIAction] = [
            UIAction(
                title: FairyL10n.string("common.copy", locale: localeCode),
                image: UIImage(systemName: "doc.on.doc")
            ) { [weak self] _ in
                self?.onCopyTable?()
            },
        ]
        if quoteReplyProvider?() != nil {
            actions.append(
                UIAction(
                    title: FairyL10n.string("chat.action.quote", locale: localeCode),
                    image: UIImage(systemName: "arrowshape.turn.up.left")
                ) { [weak self] _ in
                    self?.quoteReplyProvider?()?()
                }
            )
        }
        return UIMenu(children: actions)
    }

    func contextMenuInteraction(
        _ interaction: UIContextMenuInteraction,
        configurationForMenuAtLocation location: CGPoint
    ) -> UIContextMenuConfiguration? {
        guard !isHidden, isUserInteractionEnabled else { return nil }
        return UIContextMenuConfiguration(identifier: nil, previewProvider: nil) { [weak self] _ in
            self?.makeContextMenu()
        }
    }
}

@MainActor
private final class TableSheetStyleObserver {
    private var contentOffsetObservation: NSKeyValueObservation?
    private weak var collectionView: UICollectionView?
    private let theme: MarkdownTheme

    init(collectionView: UICollectionView, theme: MarkdownTheme) {
        self.collectionView = collectionView
        self.theme = theme
        let box = WeakObserverBox(self)
        contentOffsetObservation = collectionView.observe(\.contentOffset, options: [.new]) { _, _ in
            Task { @MainActor in
                box.value?.restyleVisibleCells()
            }
        }
        restyleVisibleCells()
    }

    private func restyleVisibleCells() {
        guard let collectionView else { return }
        for cell in collectionView.visibleCells {
            for subview in cell.contentView.subviews {
                if let label = subview as? TextLabelView {
                    let styled = FairyMarkdownStreamView.applyInlineTypographyStyling(to: label.attributedText, theme: theme)
                    if styled !== label.attributedText && !styled.isEqual(to: label.attributedText) {
                        label.attributedText = styled
                    }
                    label.linkHighlightColor = FairyIOSMarkdownTheme.linkHighlightBackgroundUI
                    label.selectionBackgroundColor = FairyIOSMarkdownTheme.selectionBackgroundUI
                }
            }
        }
    }
}

private struct WeakObserverBox: @unchecked Sendable {
    weak var value: TableSheetStyleObserver?
    init(_ value: TableSheetStyleObserver) {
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
    public let onQuoteReply: (() -> Void)?

    @Environment(\.colorScheme) private var colorScheme
    @Environment(\.locale) private var locale

    public init(
        messageID: String = "",
        markdown: String,
        isStreaming: Bool = false,
        maxWidth: CGFloat,
        textColor: UIColor = MonochromeTokens.inkPrimaryUI,
        onQuoteReply: (() -> Void)? = nil
    ) {
        self.messageID = messageID
        self.markdown = markdown
        self.isStreaming = isStreaming
        self.maxWidth = max(120, maxWidth)
        self.textColor = textColor
        self.onQuoteReply = onQuoteReply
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
            locale: locale,
            onQuoteReply: onQuoteReply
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
    let onQuoteReply: (() -> Void)?

    private var interfaceStyle: UIUserInterfaceStyle {
        colorScheme == .dark ? .dark : .light
    }

    func makeUIView(context: Context) -> FairyMarkdownStreamView {
        let view = FairyMarkdownStreamView()
        view.onQuoteReply = onQuoteReply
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
        uiView.onQuoteReply = onQuoteReply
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
        FairyMarkdownStreamView.resolvedSize(proposal: proposal, maxWidth: maxWidth, uiView: uiView)
    }
}
