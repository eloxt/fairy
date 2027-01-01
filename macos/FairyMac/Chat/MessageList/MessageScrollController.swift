import AppKit
import FairyCore
import Foundation
import QuartzCore

/// Deterministic 5-state scroll anchor mode for Fairy's high-frequency streaming chat engine.
public enum ScrollAnchorMode: Sendable, Equatable {
    case pinnedToBottom
    case userDetached(unreadSinceDetach: Int)
    case prependingHistory(anchorKey: String, anchorOffsetFromTop: CGFloat)
    case jumpingToMessage(rowKey: String)
    case settlingAfterResize(wasPinnedToBottom: Bool)
}

/// Pure, UI-free state machine enforcing every scroll anchoring invariant:
/// - `4pt` bottom tolerance
/// - Immediate detach on upward scroll wheel or live scroll away from bottom (`> 4pt`)
/// - Zero scrollbar hijacking during streaming while `.userDetached`
/// - Re-pin ONLY on `didEndLiveScroll` within `<= 4pt` of bottom, sending a new message, or tapping scroll-to-bottom
/// - Pixel-exact zero-jump offset compensation when prepending older `before_seq` pages
/// - Preserving bottom pin across window resizes and Composer height / inset growth
public struct ScrollAnchorStateMachine: Sendable, Equatable {
    public static let bottomTolerance: CGFloat = 4.0

    public private(set) var mode: ScrollAnchorMode = .pinnedToBottom

    public init(initialMode: ScrollAnchorMode = .pinnedToBottom) {
        self.mode = initialMode
    }

    public var isPinnedToBottom: Bool {
        if case .pinnedToBottom = mode { return true }
        if case .settlingAfterResize(let wasPinned) = mode { return wasPinned }
        return false
    }

    public var isUserDetached: Bool {
        if case .userDetached = mode { return true }
        return false
    }

    public var unreadSinceDetach: Int {
        if case .userDetached(let count) = mode { return count }
        return 0
    }

    public var shouldShowScrollToBottomButton: Bool {
        isUserDetached
    }

    /// Distance from the current bottom of the visible viewport to the bottom of the document
    /// (in flipped coordinates where `y = 0` is top).
    public static func distanceFromBottom(
        documentHeight: CGFloat,
        visibleMaxY: CGFloat,
        bottomInset: CGFloat = 0
    ) -> CGFloat {
        let effectiveBottom = documentHeight + bottomInset
        return max(0, effectiveBottom - visibleMaxY)
    }

    /// Target `clipView.bounds.origin.y` that aligns the document bottom with the viewport bottom.
    public static func pinnedBottomOriginY(
        documentHeight: CGFloat,
        viewportHeight: CGFloat,
        topInset: CGFloat,
        bottomInset: CGFloat
    ) -> CGFloat {
        let minOrigin = -topInset
        let maxOrigin = documentHeight + bottomInset - viewportHeight
        return max(minOrigin, maxOrigin)
    }

    /// Immediate upward wheel input detaches from bottom so streaming NEVER fights the user.
    public mutating func handleScrollWheelUp(distanceFromBottom: CGFloat) {
        if isPinnedToBottom || distanceFromBottom > Self.bottomTolerance {
            if case .userDetached(let count) = mode {
                mode = .userDetached(unreadSinceDetach: count)
            } else {
                mode = .userDetached(unreadSinceDetach: 0)
            }
        }
    }

    /// Live scroll gesture started by user.
    public mutating func handleWillStartLiveScroll(distanceFromBottom: CGFloat) {
        if distanceFromBottom > Self.bottomTolerance {
            if case .userDetached(let count) = mode {
                mode = .userDetached(unreadSinceDetach: count)
            } else {
                mode = .userDetached(unreadSinceDetach: 0)
            }
        }
    }

    /// Continuous scroll offset update while user is scrolling (live gesture, scrollbar thumb drag, or PageUp/PageDown).
    public mutating func handleScrollOffsetChanged(
        distanceFromBottom: CGFloat,
        isLiveScrolling: Bool,
        isProgrammatic: Bool = false
    ) {
        guard !isProgrammatic else { return }
        if distanceFromBottom > Self.bottomTolerance {
            if isLiveScrolling {
                if case .userDetached = mode {
                    return
                }
                mode = .userDetached(unreadSinceDetach: 0)
            } else if case .pinnedToBottom = mode {
                // Non-programmatic scroll away from bottom (e.g. scrollbar thumb drag or PageUp/PageDown).
                mode = .userDetached(unreadSinceDetach: 0)
            }
        }
    }

    /// Only re-pins to bottom when live scrolling settles within `<= 4pt` of the bottom edge.
    public mutating func handleDidEndLiveScroll(distanceFromBottom: CGFloat) {
        if distanceFromBottom <= Self.bottomTolerance {
            mode = .pinnedToBottom
        } else {
            if case .userDetached(let count) = mode {
                mode = .userDetached(unreadSinceDetach: count)
            } else {
                mode = .userDetached(unreadSinceDetach: 0)
            }
        }
    }

    /// User sent a message or tapped the floating scroll-to-bottom button.
    public mutating func pinToBottom() {
        mode = .pinnedToBottom
    }

    /// Records incoming assistant messages or streaming chunks while detached.
    public mutating func recordIncomingMessage(count: Int = 1) {
        guard count > 0 else { return }
        if case .userDetached(let existing) = mode {
            mode = .userDetached(unreadSinceDetach: existing + count)
        }
    }

    /// Captures the topmost visible row anchor before prepending older `before_seq` messages.
    public mutating func beginPrependingHistory(anchorKey: String, anchorRowMinY: CGFloat, currentScrollOriginY: CGFloat) {
        let offsetFromTop = anchorRowMinY - currentScrollOriginY
        mode = .prependingHistory(anchorKey: anchorKey, anchorOffsetFromTop: offsetFromTop)
    }

    /// Computes the exact post-prepend `clipView.bounds.origin.y` that keeps the anchor row
    /// at the exact same screen pixel (`0pt` jump) and returns to `.userDetached`.
    public mutating func completePrependingHistory(newAnchorRowMinY: CGFloat, topInset: CGFloat) -> CGFloat? {
        guard case .prependingHistory(_, let anchorOffsetFromTop) = mode else {
            return nil
        }
        let compensatedOriginY = max(-topInset, newAnchorRowMinY - anchorOffsetFromTop)
        mode = .userDetached(unreadSinceDetach: 0)
        return compensatedOriginY
    }

    /// Cancels an in-flight `.prependingHistory` state when pagination fails, exits early, or returns 0 rows.
    public mutating func cancelPrependingHistory(distanceFromBottom: CGFloat) {
        guard case .prependingHistory = mode else { return }
        if distanceFromBottom <= Self.bottomTolerance {
            mode = .pinnedToBottom
        } else {
            mode = .userDetached(unreadSinceDetach: 0)
        }
    }

    /// Begins a jump to a specific message (e.g., from Cmd+F find bar or quote click).
    public mutating func beginJumpToMessage(rowKey: String) {
        mode = .jumpingToMessage(rowKey: rowKey)
    }

    /// Completes a jump to a specific message, detaching unless already within `4pt` of bottom.
    public mutating func completeJumpToMessage(distanceFromBottom: CGFloat) {
        if distanceFromBottom <= Self.bottomTolerance {
            mode = .pinnedToBottom
        } else {
            mode = .userDetached(unreadSinceDetach: 0)
        }
    }

    /// Begins a width resize or composer inset height transition, remembering bottom-pin state.
    public mutating func beginResizeOrInsetTransition() {
        let wasPinned = isPinnedToBottom
        mode = .settlingAfterResize(wasPinnedToBottom: wasPinned)
    }

    /// Completes a width resize or composer inset height transition.
    /// Returns `true` if the scroll view must re-pin synchronously to the new bottom in the same transaction.
    public mutating func completeResizeOrInsetTransition() -> Bool {
        guard case .settlingAfterResize(let wasPinned) = mode else {
            return isPinnedToBottom
        }
        if wasPinned {
            mode = .pinnedToBottom
            return true
        }
        mode = .userDetached(unreadSinceDetach: 0)
        return false
    }
}

/// Pure geometry calculator for UI&UX Q4 cross-viewport tall bubble hover action bar clamping.
/// Ensures the external action bar (`Quote / Copy`, zero timestamp):
/// - Always sits OUTSIDE the bubble (never overlaps bubble text)
/// - Normally aligns with the bubble's bottom edge (`Gap 8pt` outside)
/// - When a tall assistant bubble extends past the visible viewport bottom, clamps vertically
///   to the bottom of `bubbleFrame ∩ visibleRect` outside the bubble so actions remain immediately reachable.
public struct HoverActionBarLayout: Sendable, Equatable {
    public static let horizontalGap: CGFloat = 8
    public static let viewportEdgePadding: CGFloat = 8

    public let origin: CGPoint
    public let isClampedToViewport: Bool

    public init(origin: CGPoint, isClampedToViewport: Bool) {
        self.origin = origin
        self.isClampedToViewport = isClampedToViewport
    }

    public static func calculate(
        bubbleFrame: CGRect,
        visibleRect: CGRect,
        barSize: CGSize,
        isUserMessage: Bool,
        containerWidth: CGFloat,
        safeTopInset: CGFloat = 0,
        safeBottomInset: CGFloat = 0
    ) -> HoverActionBarLayout? {
        let effectiveVisible = CGRect(
            x: visibleRect.minX,
            y: visibleRect.minY + safeTopInset,
            width: visibleRect.width,
            height: max(0, visibleRect.height - safeTopInset - safeBottomInset)
        )
        let intersection = bubbleFrame.intersection(effectiveVisible)
        guard !intersection.isNull, intersection.height >= barSize.height else {
            return nil
        }

        let naturalY = bubbleFrame.maxY - barSize.height
        let viewportMinY = effectiveVisible.minY + viewportEdgePadding
        let viewportMaxY = effectiveVisible.maxY - barSize.height - viewportEdgePadding
        let clampedY: CGFloat
        let isClamped: Bool

        if bubbleFrame.maxY > effectiveVisible.maxY - viewportEdgePadding {
            let minY = max(bubbleFrame.minY, min(viewportMinY, viewportMaxY))
            clampedY = max(minY, min(naturalY, viewportMaxY))
            isClamped = true
        } else if naturalY < effectiveVisible.minY {
            clampedY = max(effectiveVisible.minY, min(naturalY, viewportMaxY))
            isClamped = true
        } else {
            clampedY = max(bubbleFrame.minY, naturalY)
            isClamped = false
        }

        // Place strictly OUTSIDE the bubble: to the right for assistant bubbles, to the left for user bubbles.
        let x: CGFloat
        if isUserMessage {
            x = max(8, bubbleFrame.minX - horizontalGap - barSize.width)
        } else {
            x = min(containerWidth - barSize.width - 8, bubbleFrame.maxX + horizontalGap)
        }

        return HoverActionBarLayout(origin: CGPoint(x: x, y: clampedY), isClampedToViewport: isClamped)
    }
}

/// Flipped clip view ensuring top-down (`y = 0` at top) layout in AppKit `NSScrollView`.
@MainActor
private final class FlippedClipView: NSClipView {
    override var isFlipped: Bool { true }
}

/// Custom `NSScrollView` subclass intercepting upward wheel events to detach bottom anchoring immediately
/// and notifying when pointer scrolls or exits the viewport so hover action bars never get stuck.
@MainActor
private final class StreamingNSScrollView: NSScrollView {
    var onScrollWheelUp: (() -> Void)?
    var onAnyScrollWheel: (() -> Void)?
    var onPointerExited: (() -> Void)?
    private var viewportTrackingArea: NSTrackingArea?

    override func updateTrackingAreas() {
        super.updateTrackingAreas()
        if let existing = viewportTrackingArea {
            removeTrackingArea(existing)
        }
        let area = NSTrackingArea(
            rect: .zero,
            options: [.mouseEnteredAndExited, .activeInKeyWindow, .inVisibleRect],
            owner: self,
            userInfo: nil
        )
        addTrackingArea(area)
        viewportTrackingArea = area
    }

    override func mouseExited(with event: NSEvent) {
        super.mouseExited(with: event)
        onPointerExited?()
    }

    override func scrollWheel(with event: NSEvent) {
        if abs(event.scrollingDeltaY) > 0.5 || abs(event.scrollingDeltaX) > 0.5 {
            onAnyScrollWheel?()
        }
        // Positive scrollingDeltaY in natural/AppKit scroll coordinates moves content downward
        // (revealing earlier messages toward top).
        if event.scrollingDeltaY > 0.5 {
            onScrollWheelUp?()
        }
        super.scrollWheel(with: event)
    }
}

/// Flipped document view hosting retained row views with zero-flicker incremental layout.
@MainActor
private final class MessageListDocumentView: NSView {
    override var isFlipped: Bool { true }
}

/// Callbacks bridged from individual message rows to `ChatSplitPaneController` / `ThreadStore`.
@MainActor
public struct MessageRowCallbacks {
    public var onQuoteMessage: (MessageDTO) -> Void
    public var onRetryTurnGroup: (String) -> Void
    public var onSubmitQuestion: (String, [ToolQuestionAnswerDTO]) -> Void
    public var onSkipQuestion: (String) -> Void
    public var onApproveTool: (String, Bool) -> Void
    public var onCancelTool: (String) -> Void
    public var onStopTool: (String) -> Void
    public var onResumeBrowserHandoff: (String) -> Void
    public var onCancelBrowserHandoff: (String) -> Void
    public var onOpenBrowserWindow: (() -> Void)?
    public var onRequestLoadOlder: () -> Void
    public var onAnchorStateChanged: (ScrollAnchorMode) -> Void

    public init(
        onQuoteMessage: @escaping (MessageDTO) -> Void = { _ in },
        onRetryTurnGroup: @escaping (String) -> Void = { _ in },
        onSubmitQuestion: @escaping (String, [ToolQuestionAnswerDTO]) -> Void = { _, _ in },
        onSkipQuestion: @escaping (String) -> Void = { _ in },
        onApproveTool: @escaping (String, Bool) -> Void = { _, _ in },
        onCancelTool: @escaping (String) -> Void = { _ in },
        onStopTool: @escaping (String) -> Void = { _ in },
        onResumeBrowserHandoff: @escaping (String) -> Void = { _ in },
        onCancelBrowserHandoff: @escaping (String) -> Void = { _ in },
        onOpenBrowserWindow: (() -> Void)? = nil,
        onRequestLoadOlder: @escaping () -> Void = {},
        onAnchorStateChanged: @escaping (ScrollAnchorMode) -> Void = { _ in }
    ) {
        self.onQuoteMessage = onQuoteMessage
        self.onRetryTurnGroup = onRetryTurnGroup
        self.onSubmitQuestion = onSubmitQuestion
        self.onSkipQuestion = onSkipQuestion
        self.onApproveTool = onApproveTool
        self.onCancelTool = onCancelTool
        self.onStopTool = onStopTool
        self.onResumeBrowserHandoff = onResumeBrowserHandoff
        self.onCancelBrowserHandoff = onCancelBrowserHandoff
        self.onOpenBrowserWindow = onOpenBrowserWindow
        self.onRequestLoadOlder = onRequestLoadOlder
        self.onAnchorStateChanged = onAnchorStateChanged
    }
}

/// High-performance pure AppKit `NSScrollView` message stream engine.
/// Never places chat rows inside SwiftUI `ScrollView + LazyVStack`.
/// Maintains a `retainedRows` view pool so offscreen Markdown layouts stay warm,
/// reflows visible rows immediately on width change, and batches offscreen reflow
/// after `150ms` within a `4ms/frame` budget.
@MainActor
public final class MessageScrollController: NSViewController {
    public static let readingColumnMaxWidth: CGFloat = 700
    public static let sameTurnBubbleGap: CGFloat = 6
    public static let crossTurnBubbleGap: CGFloat = 14
    public static let offscreenReflowDelaySeconds: TimeInterval = 0.150
    public static let offscreenReflowFrameBudgetSeconds: TimeInterval = 0.004

    public let session: AppSessionController
    public let threadStore: ThreadStore?
    public var callbacks: MessageRowCallbacks

    public private(set) var anchorStateMachine = ScrollAnchorStateMachine()
    public private(set) var retainedRows: [String: MessageRowView] = [:]

    private let scrollView = StreamingNSScrollView()
    private let clipView = FlippedClipView()
    private let documentView = MessageListDocumentView()
    private var shimmerTailView: ShimmerStatusTailView?

    private var currentBot: BotDTO?
    private var currentMessages: [KeyedMessage] = []
    private var activeStatusText: String?
    private var isStreamingActive: Bool = false
    private var hasMoreBefore: Bool = false
    private var isLiveScrolling: Bool = false
    private var isProgrammaticScroll: Bool = false
    private var lastKnownWidth: CGFloat = 0
    private var topContentInset: CGFloat = 58
    private var bottomContentInset: CGFloat = 116
    private var offscreenReflowQueue: [String] = []
    private var offscreenReflowTask: Task<Void, Never>?
    private var pendingLoadOlderTriggered: Bool = false
    private var hasPopulatedCurrentBot: Bool = false
    private var shimmerFadeGeneration: UInt64 = 0
    public private(set) var liveEntranceAnimationCountForTesting: Int = 0
    public private(set) var highlightedRowKey: String?
    public private(set) var hoveredRowKey: String?
    private var highlightGeneration: UInt64 = 0

    private nonisolated(unsafe) var willLiveScrollObserver: NSObjectProtocol?
    private nonisolated(unsafe) var didLiveScrollObserver: NSObjectProtocol?
    private nonisolated(unsafe) var frameObserver: NSObjectProtocol?
    private nonisolated(unsafe) var windowResignKeyObserver: NSObjectProtocol?

    var clipViewForTesting: NSClipView { clipView }
    var isShimmerTailHiddenForTesting: Bool { shimmerTailView?.isHidden ?? true }
    var shimmerTailAlphaForTesting: CGFloat { shimmerTailView?.alphaValue ?? 0 }
    var documentHeightForTesting: CGFloat { documentView.frame.height }

    public init(
        session: AppSessionController,
        threadStore: ThreadStore? = nil,
        callbacks: MessageRowCallbacks = MessageRowCallbacks()
    ) {
        self.session = session
        self.threadStore = threadStore
        self.callbacks = callbacks
        super.init(nibName: nil, bundle: nil)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    deinit {
        NotificationCenter.default.removeObserver(self, name: NSView.boundsDidChangeNotification, object: nil)
        if let o = willLiveScrollObserver { NotificationCenter.default.removeObserver(o) }
        if let o = didLiveScrollObserver { NotificationCenter.default.removeObserver(o) }
        if let o = frameObserver { NotificationCenter.default.removeObserver(o) }
        if let o = windowResignKeyObserver { NotificationCenter.default.removeObserver(o) }
    }

    public override func loadView() {
        scrollView.contentView = clipView
        scrollView.documentView = documentView
        scrollView.hasVerticalScroller = true
        scrollView.hasHorizontalScroller = false
        scrollView.autohidesScrollers = true
        scrollView.scrollerStyle = .overlay
        scrollView.drawsBackground = true
        scrollView.backgroundColor = FairyTheme.surfaceCanvasNS
        scrollView.automaticallyAdjustsContentInsets = false
        scrollView.contentInsets = NSEdgeInsets(top: topContentInset, left: 0, bottom: bottomContentInset, right: 0)
        scrollView.autoresizingMask = [.width, .height]

        clipView.drawsBackground = false
        clipView.postsBoundsChangedNotifications = true

        scrollView.onScrollWheelUp = { [weak self] in
            self?.handleWheelUp()
        }
        scrollView.onAnyScrollWheel = { [weak self] in
            self?.clearHoverState()
        }
        scrollView.onPointerExited = { [weak self] in
            self?.clearHoverState()
        }

        self.view = scrollView
        installObservers()
    }

    public override func viewDidLayout() {
        super.viewDidLayout()
        let currentWidth = scrollView.contentSize.width
        if currentWidth > 0, abs(currentWidth - lastKnownWidth) > 0.5 {
            handleViewportWidthChanged(newWidth: currentWidth)
        }
    }

    // MARK: - Public Updates

    /// Updates bottom/top content insets (for example as Composer grows between `36pt` and `180pt`)
    /// while preserving `.pinnedToBottom` synchronously in a single transaction.
    public func updateContentInsets(top: CGFloat? = nil, bottom: CGFloat? = nil) {
        let nextTop = top ?? topContentInset
        let nextBottom = bottom ?? bottomContentInset
        guard abs(nextTop - topContentInset) > 0.5 || abs(nextBottom - bottomContentInset) > 0.5 else {
            return
        }

        anchorStateMachine.beginResizeOrInsetTransition()
        topContentInset = nextTop
        bottomContentInset = nextBottom

        CATransaction.begin()
        CATransaction.setDisableActions(true)
        scrollView.contentInsets = NSEdgeInsets(top: topContentInset, left: 0, bottom: bottomContentInset, right: 0)
        relayoutFramesOnly(containerWidth: max(240, scrollView.contentSize.width))
        if anchorStateMachine.completeResizeOrInsetTransition() {
            scrollToBottomImmediately()
        }
        CATransaction.commit()
        updateHoverClampingForVisibleRows()
        callbacks.onAnchorStateChanged(anchorStateMachine.mode)
    }

    /// Captures the topmost visible row before loading an older `before_seq` page.
    public func capturePrependAnchor() {
        let visibleRect = clipView.documentVisibleRect
        let topVisibleKey = currentMessages.first { km in
            guard let row = retainedRows[km.id] else { return false }
            return row.frame.maxY >= visibleRect.minY
        }?.id

        if let key = topVisibleKey, let row = retainedRows[key] {
            anchorStateMachine.beginPrependingHistory(
                anchorKey: key,
                anchorRowMinY: row.frame.minY,
                currentScrollOriginY: clipView.bounds.origin.y
            )
        }
    }

    /// Resets any pending upward pagination lock when `loadOlderMessages` fails, exits early, or returns 0 messages.
    public func cancelPendingPrependIfNeeded() {
        pendingLoadOlderTriggered = false
        if case .prependingHistory = anchorStateMachine.mode {
            anchorStateMachine.cancelPrependingHistory(distanceFromBottom: currentDistanceFromBottom())
            callbacks.onAnchorStateChanged(anchorStateMachine.mode)
        }
    }

    /// Applies the latest bot + keyed messages + streaming status into the AppKit row pool.
    public func applySnapshot(
        bot: BotDTO?,
        messages: [KeyedMessage],
        isStreaming: Bool,
        statusText: String?,
        hasMoreBefore: Bool,
        hasLoadedInitial: Bool = true,
        resetScrollToBottom: Bool = false
    ) {
        let botChanged = currentBot?.id != bot?.id
        let previousCount = currentMessages.count
        let previousLastKey = currentMessages.last?.id
        let previousKeys = Set(currentMessages.map(\.id))
        let wasPrependingHistory: Bool
        if case .prependingHistory = anchorStateMachine.mode {
            wasPrependingHistory = true
        } else {
            wasPrependingHistory = false
        }

        currentBot = bot
        currentMessages = messages
        isStreamingActive = isStreaming
        activeStatusText = statusText
        self.hasMoreBefore = hasMoreBefore
        pendingLoadOlderTriggered = false

        if botChanged {
            hasPopulatedCurrentBot = false
            clearHoverState()
            for row in retainedRows.values {
                row.removeFromSuperview()
            }
            retainedRows.removeAll(keepingCapacity: true)
            offscreenReflowQueue.removeAll()
            offscreenReflowTask?.cancel()
            offscreenReflowTask = nil
            highlightedRowKey = nil
            anchorStateMachine.pinToBottom()
        }

        if resetScrollToBottom {
            anchorStateMachine.pinToBottom()
        }

        let liveKeys = Set(messages.map(\.id))
        for (key, row) in retainedRows where !liveKeys.contains(key) {
            if hoveredRowKey == key {
                hoveredRowKey = nil
            }
            row.setHoverActive(false)
            row.removeFromSuperview()
            retainedRows.removeValue(forKey: key)
        }

        let viewportWidth = max(240, scrollView.contentSize.width)
        let widthChanged = abs(viewportWidth - lastKnownWidth) > 0.5
        lastKnownWidth = viewportWidth
        let bubbleColor = bot?.normalizedColor ?? .graphite
        var newlyInsertedLiveRows: [MessageRowView] = []

        for (index, keyed) in messages.enumerated() {
            let showRetry = shouldShowGroupRetry(at: index, in: messages)
            let row: MessageRowView
            if let existing = retainedRows[keyed.id] {
                row = existing
            } else {
                row = MessageRowView(
                    rowKey: keyed.id,
                    session: session,
                    threadStore: threadStore,
                    callbacks: callbacks
                )
                row.onRowHeightChanged = { [weak self] _ in
                    self?.handleAsyncRowHeightChanged()
                }
                row.onHoverChanged = { [weak self] key, isHovering in
                    self?.handleRowHoverChanged(rowKey: key, isHovering: isHovering)
                }
                retainedRows[keyed.id] = row
                documentView.addSubview(row)
                if !botChanged && hasPopulatedCurrentBot && !wasPrependingHistory && !previousKeys.contains(keyed.id) {
                    newlyInsertedLiveRows.append(row)
                }
            }

            let sourceBadge = keyed.message.role == .user
                ? threadStore?.sourceBadge(for: keyed.message)
                : nil
            _ = row.configure(
                keyedMessage: keyed,
                botColor: bubbleColor,
                showGroupRetry: showRetry,
                isHighlighted: highlightedRowKey == keyed.id,
                containerWidth: viewportWidth,
                sourceBadge: sourceBadge
            )
        }

        updateShimmerTail(bot: bot, isStreaming: isStreaming, statusText: statusText, immediate: botChanged)
        if widthChanged {
            relayoutAllRows(containerWidth: viewportWidth)
        } else {
            relayoutFramesOnly(containerWidth: viewportWidth)
        }

        // Subtle live bubble entrance ONLY for newly appended live messages (<= 2 rows);
        // strictly ZERO animation on bot switch, initial history hydration, or before_seq pagination.
        if !botChanged
            && hasPopulatedCurrentBot
            && !wasPrependingHistory
            && !newlyInsertedLiveRows.isEmpty
            && newlyInsertedLiveRows.count <= 2
            && !FairyAccessibility.shouldReduceMotion
            && scrollView.window != nil
        {
            for row in newlyInsertedLiveRows {
                row.animateLiveEntrance()
            }
            liveEntranceAnimationCountForTesting += newlyInsertedLiveRows.count
        }
        if !messages.isEmpty || hasLoadedInitial {
            hasPopulatedCurrentBot = true
        }

        // Post-layout scroll anchoring.
        if case .prependingHistory(let anchorKey, _) = anchorStateMachine.mode {
            if let anchorRow = retainedRows[anchorKey],
               let compensatedY = anchorStateMachine.completePrependingHistory(
                   newAnchorRowMinY: anchorRow.frame.minY,
                   topInset: topContentInset
               ) {
                CATransaction.begin()
                CATransaction.setDisableActions(true)
                performProgrammaticScroll {
                    clipView.scroll(to: NSPoint(x: 0, y: compensatedY))
                    scrollView.reflectScrolledClipView(clipView)
                }
                CATransaction.commit()
            } else {
                anchorStateMachine.cancelPrependingHistory(distanceFromBottom: currentDistanceFromBottom())
            }
        } else if anchorStateMachine.isPinnedToBottom {
            scrollToBottomImmediately()
        } else if !botChanged, messages.count > previousCount || messages.last?.id != previousLastKey {
            let added = max(1, messages.count - previousCount)
            anchorStateMachine.recordIncomingMessage(count: added)
        }

        updateHoverClampingForVisibleRows()
        callbacks.onAnchorStateChanged(anchorStateMachine.mode)
    }

    public func scrollToBottomAction(animated: Bool = true) {
        anchorStateMachine.pinToBottom()
        let targetY = currentPinnedBottomOriginY()
        if animated && !FairyAccessibility.shouldReduceMotion {
            isProgrammaticScroll = true
            NSAnimationContext.runAnimationGroup { ctx in
                ctx.duration = 0.22
                ctx.timingFunction = CAMediaTimingFunction(name: .easeOut)
                clipView.animator().setBoundsOrigin(NSPoint(x: 0, y: targetY))
            } completionHandler: { [weak self] in
                Task { @MainActor [weak self] in
                    guard let self else { return }
                    self.scrollView.reflectScrolledClipView(self.clipView)
                    self.isProgrammaticScroll = false
                    self.updateHoverClampingForVisibleRows()
                }
            }
        } else {
            scrollToBottomImmediately()
        }
        callbacks.onAnchorStateChanged(anchorStateMachine.mode)
    }

    /// Jumps to a matching message row (used by `Cmd+F` In-Chat Find Bar) and triggers highlight pulse.
    public func jumpToMessage(rowKey: String, highlightDurationNanoseconds: UInt64 = 1_200_000_000) {
        guard let row = retainedRows[rowKey] else { return }
        highlightGeneration &+= 1
        let gen = highlightGeneration
        if let previousKey = highlightedRowKey, previousKey != rowKey {
            retainedRows[previousKey]?.setHighlighted(false)
        }
        highlightedRowKey = rowKey
        anchorStateMachine.beginJumpToMessage(rowKey: rowKey)

        let visibleHeight = clipView.bounds.height
        let centeredY = row.frame.midY - visibleHeight * 0.45
        let clampedY = max(-topContentInset, min(currentPinnedBottomOriginY(), centeredY))

        CATransaction.begin()
        CATransaction.setDisableActions(true)
        performProgrammaticScroll {
            clipView.scroll(to: NSPoint(x: 0, y: clampedY))
            scrollView.reflectScrolledClipView(clipView)
        }
        CATransaction.commit()

        row.pulseHighlight(durationNanoseconds: highlightDurationNanoseconds) { [weak self] in
            guard let self,
                  self.highlightGeneration == gen,
                  self.highlightedRowKey == rowKey else { return }
            self.highlightedRowKey = nil
        }
        let dist = currentDistanceFromBottom()
        anchorStateMachine.completeJumpToMessage(distanceFromBottom: dist)
        updateHoverClampingForVisibleRows()
        callbacks.onAnchorStateChanged(anchorStateMachine.mode)
    }

    public func clearFindHighlight() {
        highlightGeneration &+= 1
        guard let key = highlightedRowKey else { return }
        highlightedRowKey = nil
        retainedRows[key]?.setHighlighted(false)
    }

    /// Centrally enforces a single hovered row across the entire message list so hover action bars
    /// never duplicate or get stuck after scrolling, bot switches, or window focus loss.
    public func setHoveredRow(_ key: String?) {
        if let previous = hoveredRowKey, previous != key {
            retainedRows[previous]?.setHoverActive(false)
        }
        hoveredRowKey = key
        if let key, let row = retainedRows[key] {
            row.updateVisibleViewport(visibleRectInDocument: safeVisibleRectInDocument())
            row.setHoverActive(true)
        }
    }

    public func clearHoverState() {
        if let current = hoveredRowKey {
            hoveredRowKey = nil
            retainedRows[current]?.setHoverActive(false)
        }
        for row in retainedRows.values where row.isHoverBarVisibleForTesting {
            row.setHoverActive(false)
        }
    }

    private func handleRowHoverChanged(rowKey: String, isHovering: Bool) {
        if isHovering {
            setHoveredRow(rowKey)
        } else if hoveredRowKey == rowKey {
            setHoveredRow(nil)
        } else {
            retainedRows[rowKey]?.setHoverActive(false)
        }
    }

    /// Returns row keys matching a case-insensitive search query in timeline order.
    public func matchingRowKeys(for query: String) -> [String] {
        let needle = query.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !needle.isEmpty else { return [] }
        return currentMessages.compactMap { km in
            if km.displayContent.localizedCaseInsensitiveContains(needle) {
                return km.id
            }
            return nil
        }
    }

    // MARK: - Observers & Layout Engine

    private func installObservers() {
        // Synchronous main-thread selector observer ensures `handleClipBoundsChanged()` executes
        // inside `performProgrammaticScroll(_:)` while `isProgrammaticScroll == true`.
        NotificationCenter.default.addObserver(
            self,
            selector: #selector(handleClipViewBoundsDidChangeNotification(_:)),
            name: NSView.boundsDidChangeNotification,
            object: clipView
        )

        willLiveScrollObserver = NotificationCenter.default.addObserver(
            forName: NSScrollView.willStartLiveScrollNotification,
            object: scrollView,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor [weak self] in
                guard let self else { return }
                self.isLiveScrolling = true
                self.clearHoverState()
                self.anchorStateMachine.handleWillStartLiveScroll(
                    distanceFromBottom: self.currentDistanceFromBottom()
                )
                self.callbacks.onAnchorStateChanged(self.anchorStateMachine.mode)
            }
        }

        didLiveScrollObserver = NotificationCenter.default.addObserver(
            forName: NSScrollView.didEndLiveScrollNotification,
            object: scrollView,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor [weak self] in
                guard let self else { return }
                self.isLiveScrolling = false
                self.anchorStateMachine.handleDidEndLiveScroll(
                    distanceFromBottom: self.currentDistanceFromBottom()
                )
                self.callbacks.onAnchorStateChanged(self.anchorStateMachine.mode)
            }
        }

        frameObserver = NotificationCenter.default.addObserver(
            forName: NSView.frameDidChangeNotification,
            object: scrollView,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor [weak self] in
                guard let self else { return }
                let width = self.scrollView.contentSize.width
                if width > 0, abs(width - self.lastKnownWidth) > 0.5 {
                    self.handleViewportWidthChanged(newWidth: width)
                }
            }
        }

        windowResignKeyObserver = NotificationCenter.default.addObserver(
            forName: NSWindow.didResignKeyNotification,
            object: nil,
            queue: .main
        ) { [weak self] note in
            let resignedWindow = note.object as? NSWindow
            Task { @MainActor [weak self] in
                guard let self else { return }
                if resignedWindow == nil || resignedWindow === self.scrollView.window {
                    self.clearHoverState()
                }
            }
        }
    }

    private func handleWheelUp() {
        anchorStateMachine.handleScrollWheelUp(distanceFromBottom: currentDistanceFromBottom())
        callbacks.onAnchorStateChanged(anchorStateMachine.mode)
    }

    @objc private func handleClipViewBoundsDidChangeNotification(_ notification: Notification) {
        handleClipBoundsChanged()
    }

    private func handleClipBoundsChanged() {
        let dist = currentDistanceFromBottom()
        if !isProgrammaticScroll {
            clearHoverState()
        }
        anchorStateMachine.handleScrollOffsetChanged(
            distanceFromBottom: dist,
            isLiveScrolling: isLiveScrolling,
            isProgrammatic: isProgrammaticScroll
        )
        updateHoverClampingForVisibleRows()

        // Trigger upward before_seq pagination when approaching the top of the document.
        let visibleMinY = clipView.documentVisibleRect.minY
        if !isProgrammaticScroll && hasMoreBefore && !pendingLoadOlderTriggered && visibleMinY <= 120 {
            pendingLoadOlderTriggered = true
            capturePrependAnchor()
            callbacks.onRequestLoadOlder()
        }
        callbacks.onAnchorStateChanged(anchorStateMachine.mode)
    }

    private func handleAsyncRowHeightChanged() {
        let width = max(240, scrollView.contentSize.width)
        let wasPinned = anchorStateMachine.isPinnedToBottom
        CATransaction.begin()
        CATransaction.setDisableActions(true)
        relayoutFramesOnly(containerWidth: width)
        if wasPinned {
            scrollToBottomImmediately()
        }
        CATransaction.commit()
        updateHoverClampingForVisibleRows()
    }

    /// FlowDown-inspired progressive width reflow:
    /// 1. Reflow currently visible rows immediately in the current frame.
    /// 2. Queue offscreen rows for a `150ms` delayed incremental pass capped at `4ms/frame`.
    private func handleViewportWidthChanged(newWidth: CGFloat) {
        anchorStateMachine.beginResizeOrInsetTransition()
        lastKnownWidth = newWidth

        let visibleRect = clipView.documentVisibleRect
        var offscreenKeys: [String] = []

        for km in currentMessages {
            guard let row = retainedRows[km.id] else { continue }
            if row.frame.intersects(visibleRect) || row.frame.height == 0 {
                row.relayoutForWidth(newWidth)
            } else {
                offscreenKeys.append(km.id)
            }
        }

        CATransaction.begin()
        CATransaction.setDisableActions(true)
        relayoutFramesOnly(containerWidth: newWidth)
        if anchorStateMachine.completeResizeOrInsetTransition() {
            scrollToBottomImmediately()
        }
        CATransaction.commit()
        updateHoverClampingForVisibleRows()

        scheduleOffscreenReflow(keys: offscreenKeys, targetWidth: newWidth)
    }

    private func scheduleOffscreenReflow(keys: [String], targetWidth: CGFloat) {
        offscreenReflowTask?.cancel()
        offscreenReflowQueue = keys
        guard !keys.isEmpty else { return }

        let delayNs = UInt64(Self.offscreenReflowDelaySeconds * 1_000_000_000)
        offscreenReflowTask = Task { @MainActor [weak self] in
            try? await Task.sleep(nanoseconds: delayNs)
            guard let self, !Task.isCancelled else { return }

            while !self.offscreenReflowQueue.isEmpty && !Task.isCancelled {
                let batchStart = CACurrentMediaTime()
                var changed = false

                while !self.offscreenReflowQueue.isEmpty {
                    let key = self.offscreenReflowQueue.removeFirst()
                    if let row = self.retainedRows[key] {
                        row.relayoutForWidth(targetWidth)
                        changed = true
                    }
                    if (CACurrentMediaTime() - batchStart) >= Self.offscreenReflowFrameBudgetSeconds {
                        break
                    }
                }

                if changed {
                    let wasPinned = self.anchorStateMachine.isPinnedToBottom
                    let safeVisible = self.safeVisibleRectInDocument()
                    let anchorKey: String? = wasPinned ? nil : self.currentMessages.first(where: { km in
                        guard let row = self.retainedRows[km.id] else { return false }
                        return row.frame.maxY >= safeVisible.minY
                    })?.id
                    let beforeAnchorMinY = anchorKey.flatMap { self.retainedRows[$0]?.frame.minY }
                    let beforeOriginY = self.clipView.bounds.origin.y

                    CATransaction.begin()
                    CATransaction.setDisableActions(true)
                    self.relayoutFramesOnly(containerWidth: targetWidth)
                    if wasPinned {
                        self.scrollToBottomImmediately()
                    } else if let anchorKey,
                              let beforeAnchorMinY,
                              let afterRow = self.retainedRows[anchorKey] {
                        let deltaY = afterRow.frame.minY - beforeAnchorMinY
                        if abs(deltaY) > 0.5 {
                            let compensatedY = max(-self.topContentInset, beforeOriginY + deltaY)
                            self.performProgrammaticScroll {
                                self.clipView.scroll(to: NSPoint(x: 0, y: compensatedY))
                                self.scrollView.reflectScrolledClipView(self.clipView)
                            }
                        }
                    }
                    CATransaction.commit()
                    self.updateHoverClampingForVisibleRows()
                }

                if !self.offscreenReflowQueue.isEmpty {
                    try? await Task.sleep(nanoseconds: 16_000_000)
                }
            }
        }
    }

    private func relayoutAllRows(containerWidth: CGFloat) {
        for km in currentMessages {
            retainedRows[km.id]?.relayoutForWidth(containerWidth)
        }
        relayoutFramesOnly(containerWidth: containerWidth)
    }

    private func relayoutFramesOnly(containerWidth: CGFloat) {
        var cursorY: CGFloat = 12

        for (idx, km) in currentMessages.enumerated() {
            guard let row = retainedRows[km.id] else { continue }
            if idx > 0 {
                let prev = currentMessages[idx - 1].message
                let gap = isSameAssistantTurn(prev, km.message)
                    ? Self.sameTurnBubbleGap
                    : Self.crossTurnBubbleGap
                cursorY += gap
            }
            let h = max(24, row.measuredHeight)
            row.frame = NSRect(x: 0, y: cursorY, width: containerWidth, height: h)
            cursorY += h
        }

        if let tail = shimmerTailView, !tail.isHidden {
            cursorY += Self.sameTurnBubbleGap
            let tailHeight: CGFloat = 38
            tail.frame = NSRect(x: 0, y: cursorY, width: containerWidth, height: tailHeight)
            cursorY += tailHeight
        }

        cursorY += 16
        documentView.frame = NSRect(x: 0, y: 0, width: containerWidth, height: max(cursorY, clipView.bounds.height - topContentInset - bottomContentInset))
    }

    private func updateShimmerTail(bot: BotDTO?, isStreaming: Bool, statusText: String?, immediate: Bool = false) {
        let shouldShow = isStreaming || (statusText != nil && !(statusText?.isEmpty ?? true))
        let shouldAnimate = !immediate && !FairyAccessibility.shouldReduceMotion && scrollView.window != nil
        if shouldShow {
            shimmerFadeGeneration &+= 1
            let wasHidden: Bool
            if shimmerTailView == nil {
                let tail = ShimmerStatusTailView(session: session)
                tail.wantsLayer = true
                tail.isHidden = true
                tail.alphaValue = 0
                documentView.addSubview(tail)
                shimmerTailView = tail
                wasHidden = true
            } else {
                wasHidden = shimmerTailView?.isHidden ?? true
            }
            shimmerTailView?.configure(
                shape: bot?.normalizedShape ?? .clover,
                color: bot?.normalizedColor ?? .graphite,
                statusText: statusText
            )
            shimmerTailView?.isHidden = false
            if wasHidden && shouldAnimate {
                shimmerTailView?.alphaValue = 0
                NSAnimationContext.runAnimationGroup { ctx in
                    ctx.duration = 0.16
                    ctx.timingFunction = CAMediaTimingFunction(name: .easeOut)
                    shimmerTailView?.animator().alphaValue = 1
                }
            } else {
                shimmerTailView?.alphaValue = 1
            }
        } else if let tail = shimmerTailView, !tail.isHidden {
            shimmerFadeGeneration &+= 1
            let gen = shimmerFadeGeneration
            if shouldAnimate {
                NSAnimationContext.runAnimationGroup { ctx in
                    ctx.duration = 0.16
                    ctx.timingFunction = CAMediaTimingFunction(name: .easeOut)
                    tail.animator().alphaValue = 0
                } completionHandler: { [weak self] in
                    Task { @MainActor [weak self] in
                        guard let self, self.shimmerFadeGeneration == gen else { return }
                        self.shimmerTailView?.isHidden = true
                        let width = max(240, self.scrollView.contentSize.width)
                        let wasPinned = self.anchorStateMachine.isPinnedToBottom
                        CATransaction.begin()
                        CATransaction.setDisableActions(true)
                        self.relayoutFramesOnly(containerWidth: width)
                        if wasPinned {
                            self.scrollToBottomImmediately()
                        }
                        CATransaction.commit()
                        self.updateHoverClampingForVisibleRows()
                    }
                }
            } else {
                tail.alphaValue = 0
                tail.isHidden = true
            }
        }
    }

    private func safeVisibleRectInDocument() -> CGRect {
        let raw = clipView.documentVisibleRect
        let safeY = raw.minY + topContentInset
        let safeH = max(0, raw.height - topContentInset - bottomContentInset)
        return CGRect(x: raw.minX, y: safeY, width: raw.width, height: safeH)
    }

    private func updateHoverClampingForVisibleRows() {
        let safeVisible = safeVisibleRectInDocument()
        for km in currentMessages {
            guard let row = retainedRows[km.id] else { continue }
            if row.frame.intersects(safeVisible) {
                row.updateVisibleViewport(visibleRectInDocument: safeVisible)
            }
        }
    }

    private func performProgrammaticScroll(_ work: () -> Void) {
        let previous = isProgrammaticScroll
        isProgrammaticScroll = true
        defer { isProgrammaticScroll = previous }
        work()
    }

    private func currentDistanceFromBottom() -> CGFloat {
        let visibleRect = clipView.documentVisibleRect
        return ScrollAnchorStateMachine.distanceFromBottom(
            documentHeight: documentView.frame.height,
            visibleMaxY: visibleRect.maxY,
            bottomInset: bottomContentInset
        )
    }

    private func currentPinnedBottomOriginY() -> CGFloat {
        ScrollAnchorStateMachine.pinnedBottomOriginY(
            documentHeight: documentView.frame.height,
            viewportHeight: clipView.bounds.height,
            topInset: topContentInset,
            bottomInset: bottomContentInset
        )
    }

    private func scrollToBottomImmediately() {
        let targetY = currentPinnedBottomOriginY()
        performProgrammaticScroll {
            clipView.scroll(to: NSPoint(x: 0, y: targetY))
            scrollView.reflectScrolledClipView(clipView)
        }
    }

    private func isSameAssistantTurn(_ prev: MessageDTO, _ curr: MessageDTO) -> Bool {
        guard prev.role == .assistant && curr.role == .assistant else { return false }
        if let pRun = prev.runID, let cRun = curr.runID, !pRun.isEmpty, pRun == cRun {
            return true
        }
        if let pParent = prev.parentUserMessageID, let cParent = curr.parentUserMessageID, !pParent.isEmpty, pParent == cParent {
            return true
        }
        return false
    }

    /// V2.11 single-turn multi-bubble failure retry: show retry button ONLY on the last bubble of a failed turn group.
    private func shouldShowGroupRetry(at index: Int, in messages: [KeyedMessage]) -> Bool {
        let msg = messages[index].message
        guard msg.role == .assistant, msg.status == .failed else { return false }
        if index + 1 < messages.count {
            let next = messages[index + 1].message
            if isSameAssistantTurn(msg, next) {
                return false
            }
        }
        return true
    }
}
