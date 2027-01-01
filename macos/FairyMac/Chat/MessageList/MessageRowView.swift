import AppKit
import FairyCore
import Foundation
import QuartzCore
import SwiftUI

/// Single retained row inside `MessageScrollController`'s flipped document view.
/// Supports:
/// - Assistant light bubbles (`AssistantBubbleRowView`, `maxWidth 560pt`, Light `#F3F3F5` / Dark `#202023`)
/// - 11-color WCAG AA User bubbles (`UserBubblePaletteV55`) with quote preview chip
/// - V2.16 `system_event` centered frameless clock line
/// - V2.11 single-turn multi-bubble failure retry button
/// - Native Rich Cards (`ui_chart`, `ui_widget`, `ask_user_question`, `approval_required`)
/// - UI&UX Q4 external Hover action bar (`Quote / Copy`, ZERO hover timestamp, `1.2s` green check,
///   clamped to `bubbleFrame ∩ visibleRect` visible bottom edge outside tall bubbles).
@MainActor
public final class MessageRowView: NSView {
    private struct RowRenderSignature: Equatable {
        let message: MessageDTO
        let displayContent: String
        let botColor: BotAvatarColorID
        let showGroupRetry: Bool
        let languageRevision: UInt64
        let sourceBadgeKey: String?
    }

    public let rowKey: String
    public let session: AppSessionController
    public let threadStore: ThreadStore?
    public let callbacks: MessageRowCallbacks
    public var onRowHeightChanged: ((String) -> Void)?
    public var onHoverChanged: ((String, Bool) -> Void)?

    public private(set) var measuredHeight: CGFloat = 44
    /// Counter tracking how many times content subviews were actually reconfigured (used by P0-2 regression tests).
    public private(set) var contentConfigureCount: Int = 0

    // Internal test hooks.
    var isHoverBarVisibleForTesting: Bool { isHovered && !(hoverActionBar?.isHidden ?? true) }
    var hoverActionBarFrameForTesting: CGRect { hoverActionBar?.frame ?? .zero }
    var bubbleFrameInRowForTesting: CGRect { bubbleFrameInRow }
    var assistantBubbleViewForTesting: AssistantBubbleRowView? { assistantBubbleView }
    var userBubbleContainerForTesting: NSView? { userBubbleView?.containerForTesting }
    var userBubbleQuoteLabelForTesting: NSTextField? { userBubbleView?.quoteLabelForTesting }
    var userBubbleTextViewForTesting: NSTextView? { userBubbleView?.textViewForTesting }
    var userSourceBadgeViewForTesting: NSView? { userSourceBadgeView }
    var userSourceBadgeFrameForTesting: CGRect { userSourceBadgeView?.frame ?? .zero }
    var userBubbleFrameForTesting: CGRect { userBubbleView?.frame ?? .zero }
    var hoverQuoteToolTipForTesting: String? { hoverActionBar?.quoteToolTipForTesting }
    var hoverCopyToolTipForTesting: String? { hoverActionBar?.copyToolTipForTesting }
    var hoverCopyImageAccessibilityDescriptionForTesting: String? { hoverActionBar?.copyImageAccessibilityDescriptionForTesting }

    private var keyedMessage: KeyedMessage?
    private var lastRenderedSignature: RowRenderSignature?
    private var botColor: BotAvatarColorID = .graphite
    private var showGroupRetry: Bool = false
    private var sourceBadge: EphemeralMessageSourceBadge?
    public private(set) var isHighlighted: Bool = false
    private var highlightPulseGeneration: UInt64 = 0
    private var highlightPulseTask: Task<Void, Never>?
    private var containerWidth: CGFloat = 0
    private var isHovered: Bool = false
    private var lastVisibleRectInDocument: CGRect = .zero

    private var assistantBubbleView: AssistantBubbleRowView?
    private var userBubbleView: UserBubbleMacView?
    private var userSourceBadgeView: UserSourceBadgeView?
    private var systemEventHost: NSHostingView<SystemEventRowSwiftUIView>?
    private var cardsStackHost: NSHostingView<MessageRichCardsStackView>?
    private var retryButton: NSButton?
    private var hoverActionBar: HoverActionBarView?
    private var hoverBarFadeGeneration: UInt64 = 0
    private var trackingArea: NSTrackingArea?
    private var bubbleFrameInRow: CGRect = .zero

    public override var isFlipped: Bool { true }

    public init(
        rowKey: String,
        session: AppSessionController,
        threadStore: ThreadStore? = nil,
        callbacks: MessageRowCallbacks
    ) {
        self.rowKey = rowKey
        self.session = session
        self.threadStore = threadStore
        self.callbacks = callbacks
        super.init(frame: .zero)
        wantsLayer = true
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    public override func updateTrackingAreas() {
        super.updateTrackingAreas()
        if let existing = trackingArea {
            removeTrackingArea(existing)
        }
        let area = NSTrackingArea(
            rect: .zero,
            options: [.mouseEnteredAndExited, .activeInKeyWindow, .inVisibleRect],
            owner: self,
            userInfo: nil
        )
        addTrackingArea(area)
        trackingArea = area
    }

    public override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        effectiveAppearance.performAsCurrentDrawingAppearance {
            layer?.backgroundColor = isHighlighted ? FairyTheme.semanticWarningSoftNS.cgColor : NSColor.clear.cgColor
        }
    }

    public override func mouseEntered(with event: NSEvent) {
        if let onHoverChanged {
            onHoverChanged(rowKey, true)
        } else {
            setHoverActive(true)
        }
    }

    public override func mouseExited(with event: NSEvent) {
        if let onHoverChanged {
            onHoverChanged(rowKey, false)
        } else {
            setHoverActive(false)
        }
    }

    public func setHoverActive(_ hovered: Bool) {
        guard isHovered != hovered || (hoverActionBar?.isHidden == hovered) else { return }
        isHovered = hovered
        updateHoverBarVisibilityAndPosition()
    }

    /// Subtle `0.20s` live entrance (`translateY(6pt -> 0) + alpha(0 -> 1)`) for newly sent/received
    /// messages. Never invoked on bot switch, initial history hydration, or `before_seq` pagination.
    public func animateLiveEntrance() {
        guard !FairyAccessibility.shouldReduceMotion, let layer else { return }
        let fade = CABasicAnimation(keyPath: "opacity")
        fade.fromValue = 0.0
        fade.toValue = 1.0
        fade.duration = 0.20
        fade.timingFunction = CAMediaTimingFunction(name: .easeOut)

        let slide = CABasicAnimation(keyPath: "transform.translation.y")
        slide.fromValue = 6.0
        slide.toValue = 0.0
        slide.duration = 0.20
        slide.timingFunction = CAMediaTimingFunction(name: .easeOut)

        layer.add(fade, forKey: "fairyLiveEntranceOpacity")
        layer.add(slide, forKey: "fairyLiveEntranceSlide")
    }

    private static func resolvedColumnAndBubbleWidths(for containerWidth: CGFloat) -> (columnWidth: CGFloat, maxBubbleWidth: CGFloat) {
        let horizontalMargin: CGFloat
        let bubbleInset: CGFloat
        if containerWidth < 320 {
            horizontalMargin = 24
            bubbleInset = 20
        } else if containerWidth <= 440 {
            horizontalMargin = 28
            bubbleInset = 32
        } else {
            horizontalMargin = 40
            bubbleInset = 48
        }
        let columnWidth = min(
            MessageScrollController.readingColumnMaxWidth,
            max(200, containerWidth - horizontalMargin)
        )
        let maxBubbleWidth = min(
            AssistantBubbleRowView.maxBubbleWidth,
            max(180, columnWidth - bubbleInset)
        )
        return (columnWidth, maxBubbleWidth)
    }

    internal static func canRenderAsStandaloneTableCard(
        message: MessageDTO,
        displayContent: String
    ) -> Bool {
        message.role == .assistant
            && message.replyToPreview == nil
            && (message.attachments?.isEmpty ?? true)
            && !displayContent.isEmpty
            && MarkdownBlockParser.isPureSingleMarkdownTable(displayContent)
    }

    internal static func resolvedStandaloneTableMaxWidth(
        for containerWidth: CGFloat,
        columnOriginX: CGFloat
    ) -> CGFloat {
        let hoverReserve = HoverActionBarLayout.horizontalGap
            + HoverActionBarView.fixedSize.width
            + HoverActionBarLayout.viewportEdgePadding // 8 + 56 + 8 = 72pt
        let hoverSafeMax = max(180, containerWidth - columnOriginX - hoverReserve)
        return min(AssistantBubbleRowView.maxStandaloneTableWidth, hoverSafeMax)
    }

    /// Configures the row only when message content/state or container width actually changed.
    /// Returns `true` if content or layout changed, `false` on a zero-work equality short-circuit.
    @discardableResult
    public func configure(
        keyedMessage: KeyedMessage,
        botColor: BotAvatarColorID,
        showGroupRetry: Bool,
        isHighlighted: Bool,
        containerWidth: CGFloat,
        sourceBadge: EphemeralMessageSourceBadge? = nil
    ) -> Bool {
        let clampedWidth = max(240, containerWidth)
        let resolvedSourceBadge = keyedMessage.message.role == .user ? sourceBadge : nil
        let signature = RowRenderSignature(
            message: keyedMessage.message,
            displayContent: keyedMessage.displayContent,
            botColor: botColor,
            showGroupRetry: showGroupRetry,
            languageRevision: session.languageCoordinator.revision,
            sourceBadgeKey: resolvedSourceBadge?.renderKey
        )
        let contentUnchanged = (lastRenderedSignature == signature)
        let widthUnchanged = abs(clampedWidth - self.containerWidth) <= 0.5

        if contentUnchanged && widthUnchanged {
            if self.isHighlighted != isHighlighted {
                setHighlighted(isHighlighted)
            }
            return false
        }

        self.keyedMessage = keyedMessage
        self.botColor = botColor
        self.showGroupRetry = showGroupRetry
        self.sourceBadge = resolvedSourceBadge
        self.containerWidth = clampedWidth

        if !contentUnchanged {
            self.lastRenderedSignature = signature
            self.contentConfigureCount += 1
            rebuildContentViews()
        }

        relayoutForWidth(clampedWidth)
        if self.isHighlighted != isHighlighted {
            setHighlighted(isHighlighted)
        }
        return true
    }

    public func relayoutForWidth(_ width: CGFloat) {
        containerWidth = max(240, width)
        guard let km = keyedMessage else { return }
        let msg = km.message

        let (columnWidth, maxBubbleW) = Self.resolvedColumnAndBubbleWidths(for: containerWidth)
        let columnOriginX = floor((containerWidth - columnWidth) * 0.5)
        var cursorY: CGFloat = 0

        if msg.role == .systemEvent {
            if let host = systemEventHost {
                let fit = host.fittingSize
                let h = max(24, ceil(fit.height))
                host.frame = NSRect(x: columnOriginX, y: 0, width: columnWidth, height: h)
                measuredHeight = h
                bubbleFrameInRow = .zero
            }
            return
        }

        if msg.role == .user {
            if let ub = userBubbleView {
                let badgeSize: CGFloat = 24
                let badgeGap: CGFloat = 8
                let hasBadge = userSourceBadgeView != nil
                let effectiveUserMaxW = hasBadge ? max(120, maxBubbleW - (badgeSize + badgeGap)) : maxBubbleW
                ub.relayout(maxWidth: effectiveUserMaxW)
                let size = ub.measuredSize
                let bx = columnOriginX + columnWidth - size.width
                ub.frame = NSRect(x: bx, y: cursorY, width: size.width, height: size.height)
                if let badgeView = userSourceBadgeView {
                    let badgeX = max(columnOriginX, bx - badgeGap - badgeSize)
                    let badgeY = ub.frame.minY + floor((ub.frame.height - badgeSize) * 0.5)
                    badgeView.frame = NSRect(x: badgeX, y: max(cursorY, badgeY), width: badgeSize, height: badgeSize)
                    bubbleFrameInRow = ub.frame.union(badgeView.frame)
                } else {
                    bubbleFrameInRow = ub.frame
                }
                cursorY += max(size.height, hasBadge ? badgeSize : 0)
            }
        } else {
            if let ab = assistantBubbleView {
                let isStandaloneCandidate = ab.isStandaloneTableCard
                    || Self.canRenderAsStandaloneTableCard(message: msg, displayContent: km.displayContent)
                let assistantMaxW = isStandaloneCandidate
                    ? Self.resolvedStandaloneTableMaxWidth(for: containerWidth, columnOriginX: columnOriginX)
                    : maxBubbleW
                ab.relayout(maxWidth: assistantMaxW)
                let size = ab.measuredSize
                ab.frame = NSRect(x: columnOriginX, y: cursorY, width: size.width, height: size.height)
                bubbleFrameInRow = ab.frame
                cursorY += size.height
            } else {
                bubbleFrameInRow = .zero
            }

            if let cardsHost = cardsStackHost {
                if cursorY > 0 { cursorY += 8 }
                let cardsWidth = min(AssistantBubbleRowView.maxBubbleWidth, columnWidth)
                cardsHost.frame = NSRect(x: columnOriginX, y: cursorY, width: cardsWidth, height: 10)
                let fit = cardsHost.fittingSize
                let h = max(36, ceil(fit.height))
                cardsHost.frame = NSRect(x: columnOriginX, y: cursorY, width: cardsWidth, height: h)
                if bubbleFrameInRow == .zero {
                    bubbleFrameInRow = cardsHost.frame
                }
                cursorY += h
            }

            if let retryBtn = retryButton {
                cursorY += 6
                retryBtn.sizeToFit()
                let btnW = max(92, retryBtn.frame.width + 16)
                retryBtn.frame = NSRect(x: columnOriginX, y: cursorY, width: btnW, height: 26)
                cursorY += 26
            }
        }

        measuredHeight = max(28, ceil(cursorY))
        updateHoverBarVisibilityAndPosition()
    }

    public func updateVisibleViewport(visibleRectInDocument: CGRect) {
        lastVisibleRectInDocument = visibleRectInDocument
        if let assistantBubbleView, visibleRectInDocument.height > 0 {
            let visibleInRow = CGRect(
                x: visibleRectInDocument.minX - frame.minX,
                y: visibleRectInDocument.minY - frame.minY,
                width: visibleRectInDocument.width,
                height: visibleRectInDocument.height
            )
            assistantBubbleView.updateVisibleRegionForLongContent(visibleRectInRow: visibleInRow)
        }
        updateHoverBarVisibilityAndPosition()
    }

    public func setHighlighted(_ highlighted: Bool) {
        if !highlighted {
            highlightPulseGeneration &+= 1
            highlightPulseTask?.cancel()
            highlightPulseTask = nil
        }
        isHighlighted = highlighted
        effectiveAppearance.performAsCurrentDrawingAppearance {
            layer?.backgroundColor = highlighted ? FairyTheme.semanticWarningSoftNS.cgColor : NSColor.clear.cgColor
            layer?.cornerRadius = highlighted ? 10 : 0
        }
    }

    public func pulseHighlight(
        durationNanoseconds: UInt64 = 1_200_000_000,
        onCompleted: (@MainActor () -> Void)? = nil
    ) {
        highlightPulseTask?.cancel()
        highlightPulseTask = nil
        highlightPulseGeneration &+= 1
        let gen = highlightPulseGeneration
        setHighlighted(true)
        highlightPulseTask = Task { @MainActor [weak self] in
            defer {
                if let self, self.highlightPulseGeneration == gen {
                    self.highlightPulseTask = nil
                }
            }
            try? await Task.sleep(nanoseconds: durationNanoseconds)
            guard !Task.isCancelled,
                  let self,
                  self.highlightPulseGeneration == gen,
                  self.isHighlighted else { return }
            self.setHighlighted(false)
            onCompleted?()
        }
    }

    // MARK: - Private View Assembly

    private func rebuildContentViews() {
        guard let km = keyedMessage else { return }
        let msg = km.message

        if msg.role == .systemEvent {
            removeBubbleAndCardViews()
            let rawText = SystemEventFormatter.displayText(
                for: msg,
                locale: session.languageCoordinator.resolvedBundleCode
            )
            let text = SystemEventTextSanitizer.stripClockEmojis(rawText)
            let iconName = SystemEventFormatter.systemImageName(for: msg)
            let root = SystemEventRowSwiftUIView(text: text, iconName: iconName)
            if let existing = systemEventHost {
                existing.rootView = root
            } else {
                let host = NSHostingView(rootView: root)
                addSubview(host)
                systemEventHost = host
            }
            return
        }

        systemEventHost?.removeFromSuperview()
        systemEventHost = nil

        if msg.role == .user {
            assistantBubbleView?.removeFromSuperview()
            assistantBubbleView = nil
            cardsStackHost?.removeFromSuperview()
            cardsStackHost = nil
            retryButton?.removeFromSuperview()
            retryButton = nil

            let ub: UserBubbleMacView
            if let existing = userBubbleView {
                ub = existing
            } else {
                ub = UserBubbleMacView(l10n: session.languageCoordinator)
                addSubview(ub)
                userBubbleView = ub
            }
            ub.configure(message: msg, colorID: botColor, hasSourceBadge: sourceBadge != nil)

            if let badge = sourceBadge {
                let badgeView: UserSourceBadgeView
                if let existing = userSourceBadgeView {
                    badgeView = existing
                } else {
                    badgeView = UserSourceBadgeView(l10n: session.languageCoordinator, frame: NSRect(x: 0, y: 0, width: 24, height: 24))
                    addSubview(badgeView)
                    userSourceBadgeView = badgeView
                }
                badgeView.configure(badge: badge)
            } else {
                userSourceBadgeView?.dismissPreviewIfNeeded()
                userSourceBadgeView?.removeFromSuperview()
                userSourceBadgeView = nil
            }
        } else {
            userBubbleView?.removeFromSuperview()
            userBubbleView = nil
            userSourceBadgeView?.removeFromSuperview()
            userSourceBadgeView = nil

            let hasText = !km.displayContent.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            if hasText {
                let ab: AssistantBubbleRowView
                if let existing = assistantBubbleView {
                    ab = existing
                } else {
                    ab = AssistantBubbleRowView(session: session)
                    addSubview(ab)
                    assistantBubbleView = ab
                }
                let (columnWidth, maxBubbleW) = Self.resolvedColumnAndBubbleWidths(for: containerWidth)
                let columnOriginX = floor((containerWidth - columnWidth) * 0.5)
                let allowsStandalone = msg.replyToPreview == nil && (msg.attachments?.isEmpty ?? true)
                let isStandaloneCandidate = allowsStandalone
                    && MarkdownBlockParser.isPureSingleMarkdownTable(km.displayContent)
                let assistantMaxW = isStandaloneCandidate
                    ? Self.resolvedStandaloneTableMaxWidth(for: containerWidth, columnOriginX: columnOriginX)
                    : maxBubbleW
                ab.configure(
                    messageID: msg.id,
                    markdown: km.displayContent,
                    isStreaming: msg.status == .streaming,
                    maxWidth: assistantMaxW,
                    allowsStandaloneTableCard: allowsStandalone,
                    replyToPreview: msg.replyToPreview
                ) { [weak self] in
                    guard let self else { return }
                    let oldHeight = self.measuredHeight
                    self.relayoutForWidth(self.containerWidth)
                    if abs(self.measuredHeight - oldHeight) > 0.5 {
                        self.onRowHeightChanged?(self.rowKey)
                    }
                }
            } else {
                assistantBubbleView?.removeFromSuperview()
                assistantBubbleView = nil
            }

            let hasRichCards = MessageRichCardsStackView.hasRenderableUIBlocks(msg.uiBlocks)
                || !(msg.questions?.isEmpty ?? true)
                || !(msg.approvals?.isEmpty ?? true)
                || !(msg.browserHandoffs?.isEmpty ?? true)
                || (BrowserRuntimeInstallGuideCardView.shouldDisplay(for: msg) && threadStore?.browserRuntimeManager != nil)

            if hasRichCards {
                let root = MessageRichCardsStackView(
                    session: session,
                    threadStore: threadStore,
                    message: msg,
                    onSubmitQuestion: callbacks.onSubmitQuestion,
                    onSkipQuestion: callbacks.onSkipQuestion,
                    onApproveTool: callbacks.onApproveTool,
                    onCancelTool: callbacks.onCancelTool,
                    onStopTool: callbacks.onStopTool,
                    onResumeBrowserHandoff: callbacks.onResumeBrowserHandoff,
                    onCancelBrowserHandoff: callbacks.onCancelBrowserHandoff,
                    onOpenBrowserWindow: callbacks.onOpenBrowserWindow
                )
                if let existing = cardsStackHost {
                    existing.rootView = root
                } else {
                    let host = NSHostingView(rootView: root)
                    addSubview(host)
                    cardsStackHost = host
                }
            } else {
                cardsStackHost?.removeFromSuperview()
                cardsStackHost = nil
            }

            if showGroupRetry {
                if retryButton == nil {
                    let btn = NSButton(
                        title: session.languageCoordinator.localized("chat.action.retry_turn"),
                        target: self,
                        action: #selector(handleRetryTapped)
                    )
                    btn.bezelStyle = .rounded
                    btn.font = NSFont.systemFont(ofSize: 12, weight: .medium)
                    addSubview(btn)
                    retryButton = btn
                }
                retryButton?.title = session.languageCoordinator.localized("chat.action.retry_turn")
            } else {
                retryButton?.removeFromSuperview()
                retryButton = nil
            }
        }

        ensureHoverActionBar()
    }

    private func removeBubbleAndCardViews() {
        assistantBubbleView?.removeFromSuperview()
        assistantBubbleView = nil
        userBubbleView?.removeFromSuperview()
        userBubbleView = nil
        userSourceBadgeView?.removeFromSuperview()
        userSourceBadgeView = nil
        cardsStackHost?.removeFromSuperview()
        cardsStackHost = nil
        retryButton?.removeFromSuperview()
        retryButton = nil
        hoverActionBar?.removeFromSuperview()
        hoverActionBar = nil
    }

    private func ensureHoverActionBar() {
        if let existing = hoverActionBar {
            existing.refreshLocalizationIfNeeded()
            return
        }
        let bar = HoverActionBarView(
            l10n: session.languageCoordinator,
            onQuote: { [weak self] in
                guard let msg = self?.keyedMessage?.message else { return }
                self?.callbacks.onQuoteMessage(msg)
            },
            onCopy: { [weak self] in
                guard let text = self?.keyedMessage?.displayContent else { return }
                NSPasteboard.general.clearContents()
                NSPasteboard.general.setString(text, forType: .string)
            }
        )
        bar.isHidden = true
        addSubview(bar)
        hoverActionBar = bar
    }

    private func updateHoverBarVisibilityAndPosition() {
        guard let bar = hoverActionBar,
              let km = keyedMessage,
              km.message.role != .systemEvent,
              bubbleFrameInRow.width > 0 else {
            hoverBarFadeGeneration &+= 1
            hoverActionBar?.alphaValue = 0
            hoverActionBar?.isHidden = true
            return
        }

        let shouldAnimate = !FairyAccessibility.shouldReduceMotion && window != nil
        guard isHovered else {
            hoverBarFadeGeneration &+= 1
            let gen = hoverBarFadeGeneration
            if shouldAnimate && !bar.isHidden {
                NSAnimationContext.runAnimationGroup { ctx in
                    ctx.duration = 0.14
                    ctx.timingFunction = CAMediaTimingFunction(name: .easeOut)
                    bar.animator().alphaValue = 0
                } completionHandler: { [weak self] in
                    Task { @MainActor [weak self] in
                        guard let self, self.hoverBarFadeGeneration == gen, !self.isHovered else { return }
                        self.hoverActionBar?.isHidden = true
                    }
                }
            } else {
                bar.alphaValue = 0
                bar.isHidden = true
            }
            return
        }

        let visibleInRow: CGRect
        if lastVisibleRectInDocument.height > 0 {
            visibleInRow = CGRect(
                x: lastVisibleRectInDocument.minX - frame.minX,
                y: lastVisibleRectInDocument.minY - frame.minY,
                width: lastVisibleRectInDocument.width,
                height: lastVisibleRectInDocument.height
            )
        } else {
            visibleInRow = bounds
        }

        let barSize = HoverActionBarView.fixedSize
        if let layout = HoverActionBarLayout.calculate(
            bubbleFrame: bubbleFrameInRow,
            visibleRect: visibleInRow,
            barSize: barSize,
            isUserMessage: km.message.role == .user,
            containerWidth: containerWidth
        ) {
            hoverBarFadeGeneration &+= 1
            let wasHidden = bar.isHidden || bar.alphaValue < 0.05
            var resolvedOrigin = layout.origin
            // UI-P2-4: In narrow 360-420pt widths with a 24×24 source badge, avoid overlapping the badge.
            if km.message.role == .user,
               let badgeView = userSourceBadgeView,
               let ub = userBubbleView,
               resolvedOrigin.x + barSize.width > badgeView.frame.minX - 6
            {
                let alignedX = max(8, min(containerWidth - barSize.width - 8, ub.frame.maxX - barSize.width))
                let belowY = ub.frame.maxY + 4
                let aboveY = ub.frame.minY - barSize.height - 4
                let fitsAbove = aboveY >= visibleInRow.minY + 4
                let fitsBelow = belowY + barSize.height <= max(bounds.height, visibleInRow.maxY) - 4
                let resolvedY = fitsAbove ? aboveY : (fitsBelow ? belowY : max(0, ub.frame.minY - barSize.height - 2))
                resolvedOrigin = CGPoint(x: alignedX, y: resolvedY)
            }
            bar.frame = NSRect(origin: resolvedOrigin, size: barSize)
            bar.isHidden = false
            if wasHidden && shouldAnimate {
                bar.alphaValue = 0
                NSAnimationContext.runAnimationGroup { ctx in
                    ctx.duration = 0.14
                    ctx.timingFunction = CAMediaTimingFunction(name: .easeOut)
                    bar.animator().alphaValue = 1
                }
            } else {
                bar.alphaValue = 1
            }
        } else {
            hoverBarFadeGeneration &+= 1
            bar.alphaValue = 0
            bar.isHidden = true
        }
    }

    @objc private func handleRetryTapped() {
        guard let id = keyedMessage?.message.id else { return }
        callbacks.onRetryTurnGroup(id)
    }
}

/// 11-color WCAG AA User message bubble with optional quote preview strip and attachment badges.
@MainActor
private final class UserBubbleMacView: NSView {
    private let l10n: LanguageCoordinator
    private let container = FlippedNSView()
    private var textView: StaticSelectableTextView?
    private var quoteBarView: NSView?
    private var quoteLabel: NSTextField?
    private var currentMessage: MessageDTO?
    private var colorID: BotAvatarColorID = .graphite
    private var hasSourceBadge: Bool = false
    private var lastLayoutMessage: MessageDTO?
    private var lastLayoutColorID: BotAvatarColorID?
    private var lastLayoutHasSourceBadge: Bool = false
    private var lastLayoutMaxWidth: CGFloat = 0
    private var lastLayoutLanguageRevision: UInt64 = UInt64.max
    private(set) var measuredSize: NSSize = NSSize(width: 80, height: 36)

    var containerForTesting: NSView { container }
    var quoteLabelForTesting: NSTextField? { quoteLabel }
    var textViewForTesting: NSTextView? { textView }

    override var isFlipped: Bool { true }

    init(l10n: LanguageCoordinator) {
        self.l10n = l10n
        super.init(frame: .zero)
        wantsLayer = true
        container.wantsLayer = true
        container.layer?.cornerRadius = AssistantBubbleRowView.bubbleCornerRadius
        container.layer?.cornerCurve = .continuous
        addSubview(container)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        applyColors()
    }

    func configure(message: MessageDTO, colorID: BotAvatarColorID, hasSourceBadge: Bool = false) {
        self.currentMessage = message
        self.colorID = colorID
        self.hasSourceBadge = hasSourceBadge
        applyColors()
    }

    func relayout(maxWidth: CGFloat) {
        guard let message = currentMessage else { return }
        applyColors()

        if lastLayoutMessage == message,
           lastLayoutColorID == colorID,
           lastLayoutHasSourceBadge == hasSourceBadge,
           lastLayoutLanguageRevision == l10n.revision,
           abs(lastLayoutMaxWidth - maxWidth) <= 0.5,
           textView != nil {
            return
        }
        lastLayoutMessage = message
        lastLayoutColorID = colorID
        lastLayoutHasSourceBadge = hasSourceBadge
        lastLayoutLanguageRevision = l10n.revision
        lastLayoutMaxWidth = maxWidth

        textView?.removeFromSuperview()
        quoteBarView?.removeFromSuperview()
        quoteBarView = nil
        quoteLabel?.removeFromSuperview()
        quoteLabel = nil

        let padH: CGFloat = 14
        let padV: CGFloat = 10
        let innerMax = max(80, maxWidth - padH * 2)
        var cursorY = padV
        var usedW: CGFloat = 40

        let fg = FairyTheme.userBubbleForegroundNS(for: colorID)

        if let quote = message.replyToPreview, !quote.snippet.isEmpty {
            let bar = NSView()
            bar.wantsLayer = true
            bar.layer?.cornerRadius = 1
            bar.layer?.backgroundColor = fg.withAlphaComponent(0.38).cgColor
            container.addSubview(bar)
            quoteBarView = bar

            let ql = NSTextField(labelWithString: quote.snippet)
            ql.font = NSFont.systemFont(ofSize: 12, weight: .regular)
            ql.textColor = fg.withAlphaComponent(0.78)
            ql.lineBreakMode = .byTruncatingTail
            ql.maximumNumberOfLines = 1
            ql.sizeToFit()

            let barW: CGFloat = 2
            let barGap: CGFloat = 7
            let maxLabelW = max(40, innerMax - barW - barGap)
            let qw = min(maxLabelW, ceil(ql.frame.width))
            let quoteH: CGFloat = 16
            bar.frame = NSRect(x: padH, y: cursorY + 1, width: barW, height: quoteH - 2)
            ql.frame = NSRect(x: padH + barW + barGap, y: cursorY, width: qw, height: quoteH)
            container.addSubview(ql)
            quoteLabel = ql
            usedW = max(usedW, barW + barGap + qw)
            cursorY += quoteH + 8
        }

        let paragraph = NSMutableParagraphStyle()
        paragraph.lineSpacing = 3
        let bodyText: String
        if message.content.isEmpty && !(message.attachments?.isEmpty ?? true) {
            bodyText = l10n.localized("chat.attachment.placeholder")
        } else if message.content.isEmpty && hasSourceBadge {
            bodyText = l10n.localized("quickchat.v2.source.empty_caption")
        } else {
            bodyText = message.content
        }
        let attr = NSAttributedString(
            string: bodyText,
            attributes: [
                .font: NSFont.systemFont(ofSize: 13.5, weight: .regular),
                .foregroundColor: fg,
                .paragraphStyle: paragraph,
            ]
        )
        let tv = StaticSelectableTextView(attributedString: attr, maxWidth: innerMax)
        tv.frame = NSRect(x: padH, y: cursorY, width: tv.intrinsicSize.width, height: tv.intrinsicSize.height)
        container.addSubview(tv)
        textView = tv
        usedW = max(usedW, tv.intrinsicSize.width)
        cursorY += tv.intrinsicSize.height + padV

        let finalW = min(maxWidth, ceil(usedW) + padH * 2)
        let finalH = max(36, ceil(cursorY))
        container.frame = NSRect(x: 0, y: 0, width: finalW, height: finalH)
        measuredSize = NSSize(width: finalW, height: finalH)
    }

    private func applyColors() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            container.layer?.backgroundColor = FairyTheme.userBubbleBackgroundNS(for: colorID).cgColor
            let fg = FairyTheme.userBubbleForegroundNS(for: colorID)
            quoteBarView?.layer?.backgroundColor = fg.withAlphaComponent(0.38).cgColor
            quoteLabel?.textColor = fg.withAlphaComponent(0.78)
        }
    }
}

/// Interactive AppKit icon button for `HoverActionBarView` with `inkFillHoverNS` / `inkFillPressedNS`
/// pill background and subtle pressed micro-scale honoring Reduce Motion.
@MainActor
private final class HoverActionIconButton: NSButton {
    var usesSemanticSuccessTint: Bool = false {
        didSet { applyVisualState() }
    }

    private var isHovered: Bool = false
    private var isPressedState: Bool = false
    private var trackingArea: NSTrackingArea?

    override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        isBordered = false
        wantsLayer = true
        layer?.cornerRadius = 5
        layer?.cornerCurve = .continuous
        imagePosition = .imageOnly
        (cell as? NSButtonCell)?.highlightsBy = []
        applyVisualState()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func updateTrackingAreas() {
        super.updateTrackingAreas()
        if let existing = trackingArea {
            removeTrackingArea(existing)
        }
        let area = NSTrackingArea(
            rect: bounds,
            options: [.mouseEnteredAndExited, .activeInKeyWindow, .inVisibleRect],
            owner: self,
            userInfo: nil
        )
        addTrackingArea(area)
        trackingArea = area
    }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        applyVisualState()
    }

    override func mouseEntered(with event: NSEvent) {
        super.mouseEntered(with: event)
        isHovered = true
        applyVisualState()
    }

    override func mouseExited(with event: NSEvent) {
        super.mouseExited(with: event)
        isHovered = false
        applyVisualState()
    }

    override func mouseDown(with event: NSEvent) {
        guard isEnabled else { return }
        isPressedState = true
        applyVisualState()
        applyPressScale(pressed: true)
        super.mouseDown(with: event)
        isPressedState = false
        applyVisualState()
        applyPressScale(pressed: false)
    }

    func applyVisualState() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            if usesSemanticSuccessTint {
                contentTintColor = FairyTheme.semanticSuccessNS
            } else {
                contentTintColor = (isHovered || isPressedState) ? FairyTheme.inkPrimaryNS : FairyTheme.inkSecondaryNS
            }
            if isPressedState {
                layer?.backgroundColor = FairyTheme.inkFillPressedNS.cgColor
            } else if isHovered {
                layer?.backgroundColor = FairyTheme.inkFillHoverNS.cgColor
            } else {
                layer?.backgroundColor = NSColor.clear.cgColor
            }
        }
    }

    private func applyPressScale(pressed: Bool) {
        guard !FairyAccessibility.shouldReduceMotion, let layer else { return }
        if pressed {
            var t = CATransform3DIdentity
            t = CATransform3DTranslate(t, bounds.midX, bounds.midY, 0)
            t = CATransform3DScale(t, 0.95, 0.95, 1.0)
            t = CATransform3DTranslate(t, -bounds.midX, -bounds.midY, 0)
            layer.transform = t
        } else {
            layer.transform = CATransform3DIdentity
        }
    }
}

/// UI&UX Q4 external hover action bar (`Quote / Copy`, ZERO hover timestamp, `1.2s` semantic green check on copy).
@MainActor
private final class HoverActionBarView: NSView {
    static let fixedSize = CGSize(width: 56, height: 28)
    private static let symbolConfig = NSImage.SymbolConfiguration(pointSize: 11.5, weight: .medium)

    private let l10n: LanguageCoordinator
    private let quoteButton = HoverActionIconButton(frame: NSRect(x: 3, y: 2, width: 24, height: 24))
    private let copyButton = HoverActionIconButton(frame: NSRect(x: 29, y: 2, width: 24, height: 24))
    private let onQuote: () -> Void
    private let onCopy: () -> Void
    private var copyFeedbackTask: Task<Void, Never>?
    private var lastLanguageRevision: UInt64 = UInt64.max
    private var isShowingCopyFeedback: Bool = false

    var quoteToolTipForTesting: String? { quoteButton.toolTip }
    var copyToolTipForTesting: String? { copyButton.toolTip }
    var copyImageAccessibilityDescriptionForTesting: String? { copyButton.image?.accessibilityDescription }

    init(
        l10n: LanguageCoordinator,
        onQuote: @escaping () -> Void,
        onCopy: @escaping () -> Void
    ) {
        self.l10n = l10n
        self.onQuote = onQuote
        self.onCopy = onCopy
        super.init(frame: NSRect(origin: .zero, size: Self.fixedSize))
        wantsLayer = true
        layer?.cornerRadius = 8
        layer?.cornerCurve = .continuous
        layer?.borderWidth = FairyTheme.hairlineWidth
        layer?.masksToBounds = false

        quoteButton.target = self
        quoteButton.action = #selector(handleQuote)
        addSubview(quoteButton)

        copyButton.target = self
        copyButton.action = #selector(handleCopy)
        addSubview(copyButton)

        applyPlateAppearance()
        refreshLocalizationIfNeeded(force: true)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        applyPlateAppearance()
    }

    private func applyPlateAppearance() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            let isDark = FairyTheme.isDarkAppearance(effectiveAppearance)
            layer?.backgroundColor = FairyTheme.surfaceElevatedNS.cgColor
            layer?.borderColor = FairyTheme.hairlineSubtleNS.cgColor
            let dropShadow = NSShadow()
            dropShadow.shadowColor = NSColor.black.withAlphaComponent(isDark ? 0.28 : 0.08)
            dropShadow.shadowBlurRadius = isDark ? 8 : 6
            dropShadow.shadowOffset = NSSize(width: 0, height: -1)
            self.shadow = dropShadow
            quoteButton.applyVisualState()
            copyButton.applyVisualState()
        }
    }

    func refreshLocalizationIfNeeded(force: Bool = false) {
        guard force || lastLanguageRevision != l10n.revision else { return }
        lastLanguageRevision = l10n.revision

        let quoteTitle = l10n.localized("chat.action.quote")
        quoteButton.image = NSImage(systemSymbolName: "arrowshape.turn.up.left", accessibilityDescription: quoteTitle)?
            .withSymbolConfiguration(Self.symbolConfig)
        quoteButton.toolTip = quoteTitle
        quoteButton.setAccessibilityLabel(quoteTitle)

        let copyTitle = l10n.localized("chat.action.copy")
        let copySymbol = isShowingCopyFeedback ? "checkmark" : "doc.on.doc"
        copyButton.image = NSImage(systemSymbolName: copySymbol, accessibilityDescription: copyTitle)?
            .withSymbolConfiguration(Self.symbolConfig)
        copyButton.toolTip = copyTitle
        copyButton.setAccessibilityLabel(copyTitle)
    }

    @objc private func handleQuote() {
        onQuote()
    }

    @objc private func handleCopy() {
        onCopy()
        isShowingCopyFeedback = true
        let copyTitle = l10n.localized("chat.action.copy")
        copyButton.image = NSImage(systemSymbolName: "checkmark", accessibilityDescription: copyTitle)?
            .withSymbolConfiguration(Self.symbolConfig)
        copyButton.usesSemanticSuccessTint = true

        if !FairyAccessibility.shouldReduceMotion, window != nil {
            copyButton.wantsLayer = true
            if let btnLayer = copyButton.layer {
                let bounce = CABasicAnimation(keyPath: "transform.scale")
                bounce.fromValue = 0.85
                bounce.toValue = 1.0
                bounce.duration = 0.16
                bounce.timingFunction = CAMediaTimingFunction(name: .easeOut)
                btnLayer.add(bounce, forKey: "fairyCopyCheckBounce")
            }
        }

        copyFeedbackTask?.cancel()
        copyFeedbackTask = Task { @MainActor [weak self] in
            try? await Task.sleep(nanoseconds: 1_200_000_000)
            guard let self, !Task.isCancelled else { return }
            self.isShowingCopyFeedback = false
            let restoredCopyTitle = self.l10n.localized("chat.action.copy")
            self.copyButton.image = NSImage(systemSymbolName: "doc.on.doc", accessibilityDescription: restoredCopyTitle)?
                .withSymbolConfiguration(Self.symbolConfig)
            self.copyButton.toolTip = restoredCopyTitle
            self.copyButton.setAccessibilityLabel(restoredCopyTitle)
            self.copyButton.usesSemanticSuccessTint = false
        }
    }
}

/// Bottom independent `<fairy_status>` Shimmer tail row (`28pt` 3D avatar `.shimmerTail` + Core Animation shimmer).
@MainActor
final class ShimmerStatusTailView: NSView {
    private let session: AppSessionController
    private var hosting: NSHostingView<ShimmerTailSwiftUIView>?

    override var isFlipped: Bool { true }

    init(session: AppSessionController) {
        self.session = session
        super.init(frame: .zero)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    func configure(shape: BotAvatarShape, color: BotAvatarColorID, statusText: String?) {
        let display = (statusText?.trimmingCharacters(in: .whitespacesAndNewlines)).flatMap { $0.isEmpty ? nil : $0 }
            ?? session.languageCoordinator.localized("chat.status.thinking")
        let root = ShimmerTailSwiftUIView(shape: shape, color: color, text: display)
        if let hosting {
            hosting.rootView = root
        } else {
            let host = NSHostingView(rootView: root)
            host.autoresizingMask = [.width, .height]
            host.frame = bounds
            addSubview(host)
            self.hosting = host
        }
    }
}

private struct ShimmerTailSwiftUIView: View {
    let shape: BotAvatarShape
    let color: BotAvatarColorID
    let text: String

    @State private var shimmerPhase: CGFloat = -0.6
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    var body: some View {
        HStack {
            HStack(spacing: 8) {
                BotAvatarMacView(
                    shape: shape,
                    color: color,
                    slot: .shimmerTail,
                    mood: .thinking
                )

                Text(text)
                    .font(FairyTheme.Typography.body13Medium)
                    .foregroundStyle(FairyTheme.inkSecondary)
                    .overlay(shimmerOverlay)
                    .mask(
                        Text(text)
                            .font(FairyTheme.Typography.body13Medium)
                    )

                Spacer(minLength: 0)
            }
            .frame(maxWidth: MessageScrollController.readingColumnMaxWidth)
        }
        .frame(maxWidth: .infinity)
        .padding(.horizontal, 20)
        .fairyNativeAccentGuard()
        .onAppear {
            guard !reduceMotion && !FairyAccessibility.shouldReduceMotion else { return }
            withAnimation(.linear(duration: 1.4).repeatForever(autoreverses: false)) {
                shimmerPhase = 1.6
            }
        }
    }

    @ViewBuilder
    private var shimmerOverlay: some View {
        if reduceMotion || FairyAccessibility.shouldReduceMotion {
            Color.clear
        } else {
            GeometryReader { geo in
                LinearGradient(
                    colors: [.clear, FairyTheme.inkPrimary.opacity(0.65), .clear],
                    startPoint: .leading,
                    endPoint: .trailing
                )
                .frame(width: max(40, geo.size.width * 0.45))
                .offset(x: shimmerPhase * geo.size.width)
            }
        }
    }
}

/// Pure AppKit `24×24pt r6` source context badge anchored `8pt` to the left of QuickChat user bubbles:
/// - App element/window pick: Light `#FFFFFF` / Dark `#242424` card + `0.5pt hairlineSubtle` + soft shadow,
///   hosting an `18×18pt` real application icon centered inside.
/// - Custom drag marquee: full-bleed `24×24pt r6` aspect-fill center-cropped region thumbnail + `0.5pt hairlineSubtle` border.
/// - Clicking opens a lightweight `NSPopover` previewing the attached screenshot and excerpt (UI-P1-5).
@MainActor
private final class UserSourceBadgeView: NSView {
    private let l10n: LanguageCoordinator
    private let cardLayerView = NSView()
    private let imageView = NSImageView()
    private var currentBadge: EphemeralMessageSourceBadge?
    private var previewPopover: NSPopover?

    init(l10n: LanguageCoordinator, frame frameRect: NSRect) {
        self.l10n = l10n
        super.init(frame: frameRect)
        wantsLayer = true
        layer?.masksToBounds = false

        cardLayerView.wantsLayer = true
        cardLayerView.layer?.cornerRadius = 6
        cardLayerView.layer?.cornerCurve = .continuous
        cardLayerView.layer?.masksToBounds = true
        cardLayerView.layer?.borderWidth = FairyTheme.hairlineWidth
        cardLayerView.autoresizingMask = [.width, .height]
        addSubview(cardLayerView)

        imageView.imageScaling = .scaleProportionallyUpOrDown
        imageView.wantsLayer = true
        imageView.layer?.cornerCurve = .continuous
        imageView.layer?.masksToBounds = true
        cardLayerView.addSubview(imageView)

        applyAppearance()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        applyAppearance()
    }

    override func viewWillMove(toWindow newWindow: NSWindow?) {
        super.viewWillMove(toWindow: newWindow)
        if newWindow == nil {
            dismissPreviewIfNeeded()
        }
    }

    override func layout() {
        super.layout()
        cardLayerView.frame = bounds
        if currentBadge?.isCustomRegion == true, currentBadge?.thumbnailPNGData != nil {
            imageView.frame = cardLayerView.bounds
            imageView.layer?.cornerRadius = 6
        } else {
            let iconSize: CGFloat = 18
            imageView.frame = NSRect(
                x: floor((cardLayerView.bounds.width - iconSize) * 0.5),
                y: floor((cardLayerView.bounds.height - iconSize) * 0.5),
                width: iconSize,
                height: iconSize
            )
            imageView.layer?.cornerRadius = 4
        }
    }

    override func mouseDown(with event: NSEvent) {
        presentPreviewPopover()
    }

    func dismissPreviewIfNeeded() {
        previewPopover?.performClose(nil)
        previewPopover = nil
    }

    func configure(badge: EphemeralMessageSourceBadge) {
        currentBadge = badge
        toolTip = badge.tooltipText
        setAccessibilityRole(.button)
        setAccessibilityLabel(badge.tooltipText ?? l10n.localized("quickchat.v2.source.preview_title"))

        if badge.isCustomRegion, let data = badge.thumbnailPNGData, let thumb = NSImage(data: data) {
            imageView.imageScaling = .scaleProportionallyUpOrDown
            imageView.image = Self.aspectFillCenterCrop(thumb, targetSize: NSSize(width: 48, height: 48))
        } else {
            imageView.imageScaling = .scaleProportionallyUpOrDown
            if let bundleID = badge.bundleID, !bundleID.isEmpty,
               let url = NSWorkspace.shared.urlForApplication(withBundleIdentifier: bundleID)
            {
                imageView.image = NSWorkspace.shared.icon(forFile: url.path)
            } else if let data = badge.thumbnailPNGData, let thumb = NSImage(data: data) {
                imageView.image = Self.aspectFillCenterCrop(thumb, targetSize: NSSize(width: 48, height: 48))
            } else {
                let fallback = NSImage(systemSymbolName: "macwindow", accessibilityDescription: badge.appName)
                fallback?.isTemplate = true
                imageView.image = fallback
            }
        }
        applyAppearance()
        needsLayout = true
    }

    func presentPreviewPopover() {
        guard let badge = currentBadge, window != nil else { return }
        if let existing = previewPopover, existing.isShown {
            existing.performClose(nil)
            previewPopover = nil
            return
        }

        let popover = NSPopover()
        popover.behavior = .transient
        popover.animates = !FairyAccessibility.shouldReduceMotion
        popover.contentViewController = SourceBadgePreviewPopoverViewController(badge: badge, l10n: l10n)
        popover.show(relativeTo: bounds, of: self, preferredEdge: .minY)
        previewPopover = popover
    }

    private func applyAppearance() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            let isDark = FairyTheme.isDarkAppearance(effectiveAppearance)
            cardLayerView.layer?.backgroundColor = (isDark
                ? NSColor(srgbRed: 0x24 / 255.0, green: 0x24 / 255.0, blue: 0x24 / 255.0, alpha: 1.0)
                : NSColor(srgbRed: 1.0, green: 1.0, blue: 1.0, alpha: 1.0)).cgColor
            cardLayerView.layer?.borderColor = FairyTheme.hairlineSubtleNS.cgColor

            let badgeShadow = NSShadow()
            badgeShadow.shadowColor = NSColor(calibratedWhite: 0, alpha: 0.08)
            badgeShadow.shadowBlurRadius = 3
            badgeShadow.shadowOffset = NSSize(width: 0, height: -1)
            self.shadow = badgeShadow
        }
    }

    static func aspectFillCenterCrop(_ image: NSImage, targetSize: NSSize) -> NSImage {
        let src = image.size
        guard src.width > 0, src.height > 0, targetSize.width > 0, targetSize.height > 0 else {
            return image
        }
        let targetAspect = targetSize.width / targetSize.height
        let srcAspect = src.width / src.height
        let cropRect: NSRect
        if srcAspect > targetAspect {
            let cropW = src.height * targetAspect
            cropRect = NSRect(x: (src.width - cropW) * 0.5, y: 0, width: cropW, height: src.height)
        } else {
            let cropH = src.width / targetAspect
            cropRect = NSRect(x: 0, y: (src.height - cropH) * 0.5, width: src.width, height: cropH)
        }

        let output = NSImage(size: targetSize)
        output.lockFocus()
        NSGraphicsContext.current?.imageInterpolation = .high
        image.draw(in: NSRect(origin: .zero, size: targetSize), from: cropRect, operation: .copy, fraction: 1.0)
        output.unlockFocus()
        return output
    }
}

@MainActor
private final class SourceBadgePreviewPopoverViewController: NSViewController {
    private let badge: EphemeralMessageSourceBadge
    private let l10n: LanguageCoordinator

    init(badge: EphemeralMessageSourceBadge, l10n: LanguageCoordinator) {
        self.badge = badge
        self.l10n = l10n
        super.init(nibName: nil, bundle: nil)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func loadView() {
        let width: CGFloat = 280
        let pad: CGFloat = 12
        let innerW = width - pad * 2
        let container = FlippedNSView(frame: NSRect(x: 0, y: 0, width: width, height: 120))
        container.wantsLayer = true

        var cursorY: CGFloat = pad

        let titleText = badge.appName?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty == false
            ? (badge.appName ?? "")
            : l10n.localized("quickchat.v2.source.preview_title")
        let titleLabel = NSTextField(labelWithString: titleText)
        titleLabel.font = NSFont.systemFont(ofSize: 13, weight: .semibold)
        titleLabel.textColor = FairyTheme.inkPrimaryNS
        titleLabel.lineBreakMode = .byTruncatingTail
        titleLabel.frame = NSRect(x: pad, y: cursorY, width: innerW, height: 18)
        container.addSubview(titleLabel)
        cursorY += 22

        if let previewData = badge.previewImageData ?? badge.thumbnailPNGData,
           let previewImage = NSImage(data: previewData),
           previewImage.size.width > 0, previewImage.size.height > 0
        {
            let aspect = previewImage.size.height / previewImage.size.width
            let imgH = min(168, max(64, ceil(innerW * aspect)))
            let imgView = NSImageView(frame: NSRect(x: pad, y: cursorY, width: innerW, height: imgH))
            imgView.image = previewImage
            imgView.imageScaling = .scaleProportionallyUpOrDown
            imgView.wantsLayer = true
            imgView.layer?.cornerRadius = 8
            imgView.layer?.cornerCurve = .continuous
            imgView.layer?.masksToBounds = true
            imgView.layer?.borderWidth = FairyTheme.hairlineWidth
            imgView.layer?.borderColor = FairyTheme.hairlineSubtleNS.cgColor
            container.addSubview(imgView)
            cursorY += imgH + 8
        }

        let excerptText = (badge.fullExcerpt ?? badge.snippet)?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if !excerptText.isEmpty {
            let excerptLabel = NSTextField(wrappingLabelWithString: excerptText)
            excerptLabel.font = NSFont.systemFont(ofSize: 12, weight: .regular)
            excerptLabel.textColor = FairyTheme.inkSecondaryNS
            excerptLabel.maximumNumberOfLines = 6
            excerptLabel.lineBreakMode = .byTruncatingTail
            let fit = excerptLabel.sizeThatFits(NSSize(width: innerW, height: 120))
            let h = min(110, max(16, ceil(fit.height)))
            excerptLabel.frame = NSRect(x: pad, y: cursorY, width: innerW, height: h)
            container.addSubview(excerptLabel)
            cursorY += h + 6
        }

        let totalH = max(56, cursorY + pad - 4)
        container.frame = NSRect(x: 0, y: 0, width: width, height: totalH)
        self.preferredContentSize = NSSize(width: width, height: totalH)
        self.view = container
    }
}
