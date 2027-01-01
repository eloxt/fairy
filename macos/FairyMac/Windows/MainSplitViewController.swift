import AppKit
import FairyCore
import Foundation
import QuartzCore

/// Two-state pure-inline Inspector presentation mode for `MainWindowController` / `MainSplitViewController`.
/// Fairy V4.2.1 strictly eliminates window auto-expand/shrink and overlay drawers.
public enum MainInspectorPresentationMode: Sendable, Equatable {
    case closed
    case splitInline
}

/// Deterministic decision returned by `MainSplitLayoutModel` when opening or closing the Inspector.
public struct MainInspectorLayoutDecision: Sendable, Equatable {
    public let mode: MainInspectorPresentationMode
    public let targetWindowFrame: CGRect
    public let isSplitItemCollapsed: Bool
    public let inspectorWidth: CGFloat
    public let didAutoNarrowSidebar: Bool

    public init(
        mode: MainInspectorPresentationMode,
        targetWindowFrame: CGRect,
        isSplitItemCollapsed: Bool,
        inspectorWidth: CGFloat,
        didAutoNarrowSidebar: Bool = false
    ) {
        self.mode = mode
        self.targetWindowFrame = targetWindowFrame
        self.isSplitItemCollapsed = isSplitItemCollapsed
        self.inspectorWidth = inspectorWidth
        self.didAutoNarrowSidebar = didAutoNarrowSidebar
    }
}

/// Deterministic layout & threshold model for Fairy's three-column `MainSplitViewController`.
/// Extracted as a pure value type so unit tests can assert every UI&UX Q1/Q3/split invariant directly.
public struct MainSplitLayoutModel: Sendable, Equatable {
    public static let sidebarDefaultWidth: CGFloat = 264
    public static let sidebarMinExpandedWidth: CGFloat = 240
    public static let sidebarMaxExpandedWidth: CGFloat = 400
    public static let sidebarNarrowWidth: CGFloat = 92
    /// Asymmetric drag hysteresis thresholds preventing divider bounce/oscillation around snap boundary.
    public static let sidebarCollapseThreshold: CGFloat = 156
    public static let sidebarExpandThreshold: CGFloat = 172
    public static let sidebarTopSafeArea: CGFloat = 52
    public static let dividerHitTopInset: CGFloat = 52

    public static let centerMinWidth: CGFloat = 340
    public static let minimumWindowWidth: CGFloat = 760

    public static let inspectorDefaultWidth: CGFloat = 300
    public static let inspectorMinWidth: CGFloat = 260
    public static let inspectorMaxWidth: CGFloat = 400

    /// UI&UX Q3 signed exact breakpoint for pinned avatar grid:
    /// `>= 248pt` -> 3 columns (`54pt` avatar); `< 248pt` -> 2 columns (`58pt` avatar).
    public static let pinnedGridThreeColumnThreshold: CGFloat = 248

    public private(set) var sidebarWidth: CGFloat
    public private(set) var lastExpandedSidebarWidth: CGFloat
    public private(set) var isSidebarNarrow: Bool
    public private(set) var inspectorWidth: CGFloat
    public private(set) var isInspectorCollapsed: Bool
    public private(set) var userPrefersInspectorOpen: Bool
    public private(set) var inspectorPresentationMode: MainInspectorPresentationMode

    public var isInspectorOpen: Bool {
        inspectorPresentationMode != .closed
    }

    public init(
        sidebarWidth: CGFloat = MainSplitLayoutModel.sidebarDefaultWidth,
        isSidebarNarrow: Bool = false,
        inspectorWidth: CGFloat = MainSplitLayoutModel.inspectorDefaultWidth,
        isInspectorCollapsed: Bool = true
    ) {
        let clampedExpanded = Self.clampExpandedSidebarWidth(sidebarWidth)
        self.lastExpandedSidebarWidth = clampedExpanded
        self.isSidebarNarrow = isSidebarNarrow
        self.sidebarWidth = isSidebarNarrow ? Self.sidebarNarrowWidth : clampedExpanded
        self.inspectorWidth = Self.clampInspectorWidth(inspectorWidth)
        self.isInspectorCollapsed = isInspectorCollapsed
        self.userPrefersInspectorOpen = !isInspectorCollapsed
        self.inspectorPresentationMode = isInspectorCollapsed ? .closed : .splitInline
    }

    public static func clampExpandedSidebarWidth(_ width: CGFloat) -> CGFloat {
        min(sidebarMaxExpandedWidth, max(sidebarMinExpandedWidth, width))
    }

    public static func clampInspectorWidth(_ width: CGFloat) -> CGFloat {
        min(inspectorMaxWidth, max(inspectorMinWidth, width))
    }

    /// Resolves a continuous drag position for the sidebar divider using asymmetric hysteresis:
    /// - When expanded: proposed `< 156pt` collapses to the `92pt` narrow rail; otherwise clamps `[240, 400]`.
    /// - When narrow: proposed `> 172pt` expands to `[240, 400]`; otherwise stays locked at `92pt`.
    public mutating func applyProposedSidebarWidth(_ proposed: CGFloat) -> CGFloat {
        if isSidebarNarrow {
            if proposed > Self.sidebarExpandThreshold {
                let clamped = Self.clampExpandedSidebarWidth(proposed)
                isSidebarNarrow = false
                sidebarWidth = clamped
                lastExpandedSidebarWidth = clamped
                return clamped
            }
            isSidebarNarrow = true
            sidebarWidth = Self.sidebarNarrowWidth
            return Self.sidebarNarrowWidth
        } else {
            if proposed < Self.sidebarCollapseThreshold {
                lastExpandedSidebarWidth = Self.clampExpandedSidebarWidth(sidebarWidth)
                isSidebarNarrow = true
                sidebarWidth = Self.sidebarNarrowWidth
                return Self.sidebarNarrowWidth
            }
            let clamped = Self.clampExpandedSidebarWidth(proposed)
            isSidebarNarrow = false
            sidebarWidth = clamped
            lastExpandedSidebarWidth = clamped
            return clamped
        }
    }

    /// Pure hysteresis preview for `NSSplitViewDelegate.splitView(_:constrainSplitPosition:ofSubviewAt:)`
    /// without mutating model state until AppKit settles the drag tick.
    public func constrainedSidebarPosition(for proposed: CGFloat, maxAllowedByCenter: CGFloat) -> CGFloat {
        let bounded = min(proposed, maxAllowedByCenter)
        if isSidebarNarrow {
            if bounded > Self.sidebarExpandThreshold && maxAllowedByCenter >= Self.sidebarMinExpandedWidth {
                return Self.clampExpandedSidebarWidth(bounded)
            }
            return Self.sidebarNarrowWidth
        } else {
            if bounded < Self.sidebarCollapseThreshold || maxAllowedByCenter < Self.sidebarMinExpandedWidth {
                return Self.sidebarNarrowWidth
            }
            return Self.clampExpandedSidebarWidth(bounded)
        }
    }

    /// `Cmd+\` toggle between `92pt` narrow rail and `lastExpandedSidebarWidth`.
    @discardableResult
    public mutating func toggleSidebar() -> CGFloat {
        if isSidebarNarrow {
            isSidebarNarrow = false
            sidebarWidth = lastExpandedSidebarWidth
        } else {
            lastExpandedSidebarWidth = Self.clampExpandedSidebarWidth(sidebarWidth)
            isSidebarNarrow = true
            sidebarWidth = Self.sidebarNarrowWidth
        }
        return sidebarWidth
    }

    /// Double-click sidebar divider resets to default `264pt` expanded width.
    @discardableResult
    public mutating func resetSidebarToDefault() -> CGFloat {
        isSidebarNarrow = false
        lastExpandedSidebarWidth = Self.sidebarDefaultWidth
        sidebarWidth = Self.sidebarDefaultWidth
        return sidebarWidth
    }

    /// Double-click inspector divider resets to default `300pt`.
    @discardableResult
    public mutating func resetInspectorToDefault() -> CGFloat {
        inspectorWidth = Self.inspectorDefaultWidth
        return inspectorWidth
    }

    @discardableResult
    public mutating func applyProposedInspectorWidth(_ proposed: CGFloat) -> CGFloat {
        inspectorWidth = Self.clampInspectorWidth(proposed)
        return inspectorWidth
    }

    /// Opens the Inspector purely inline without EVER changing `window.frame`.
    /// If the current window width cannot simultaneously fit the expanded sidebar + `340pt` chat + `260pt`
    /// inspector, the sidebar automatically collapses to the `92pt` narrow rail (`lastExpandedSidebarWidth`
    /// is preserved) so all three columns fit cleanly inline (even at the `760pt` minimum width:
    /// `92 + 340 + 260 = 692pt <= 760pt`).
    public mutating func openInspector(
        currentFrame: CGRect,
        screenVisibleFrame: CGRect = .zero,
        isFullScreen: Bool = false
    ) -> MainInspectorLayoutDecision {
        _ = screenVisibleFrame
        _ = isFullScreen

        let dividerAllowance: CGFloat = 1.0
        var didAutoNarrow = false
        if !isSidebarNarrow
            && currentFrame.width < sidebarWidth + Self.centerMinWidth + Self.inspectorMinWidth + dividerAllowance
        {
            lastExpandedSidebarWidth = Self.clampExpandedSidebarWidth(sidebarWidth)
            isSidebarNarrow = true
            sidebarWidth = Self.sidebarNarrowWidth
            didAutoNarrow = true
        }

        let maxFittingInspector = max(
            Self.inspectorMinWidth,
            currentFrame.width - sidebarWidth - Self.centerMinWidth - dividerAllowance
        )
        let effectiveInspectorWidth = Self.clampInspectorWidth(min(inspectorWidth, maxFittingInspector))
        inspectorWidth = effectiveInspectorWidth
        inspectorPresentationMode = .splitInline
        userPrefersInspectorOpen = true
        isInspectorCollapsed = false

        return MainInspectorLayoutDecision(
            mode: .splitInline,
            targetWindowFrame: currentFrame,
            isSplitItemCollapsed: false,
            inspectorWidth: effectiveInspectorWidth,
            didAutoNarrowSidebar: didAutoNarrow
        )
    }

    /// Closes the Inspector inline without EVER mutating `window.frame`.
    public mutating func closeInspector(
        currentFrame: CGRect,
        screenVisibleFrame: CGRect = .zero
    ) -> MainInspectorLayoutDecision {
        _ = screenVisibleFrame
        inspectorPresentationMode = .closed
        userPrefersInspectorOpen = false
        isInspectorCollapsed = true
        return MainInspectorLayoutDecision(
            mode: .closed,
            targetWindowFrame: currentFrame,
            isSplitItemCollapsed: true,
            inspectorWidth: 0,
            didAutoNarrowSidebar: false
        )
    }

    /// Reacts to window resize events while the Inspector is open inline:
    /// - If shrinking below `sidebar + 340 + 260 + 1` while expanded, automatically collapses sidebar to `92pt`.
    /// - Tightens `inspectorWidth` down to `inspectorMinWidth` (`260pt`) as needed so center stays `>= 340pt`.
    /// - Always remains `.splitInline` (never switches to overlay drawer or resizes window).
    @discardableResult
    public mutating func handleWindowResize(
        newFrame: CGRect,
        isProgrammatic: Bool
    ) -> MainInspectorPresentationMode {
        guard !isProgrammatic else { return inspectorPresentationMode }
        guard inspectorPresentationMode == .splitInline else {
            return .closed
        }

        let dividerAllowance: CGFloat = 1.0
        if !isSidebarNarrow
            && newFrame.width < sidebarWidth + Self.centerMinWidth + Self.inspectorMinWidth + dividerAllowance
        {
            lastExpandedSidebarWidth = Self.clampExpandedSidebarWidth(sidebarWidth)
            isSidebarNarrow = true
            sidebarWidth = Self.sidebarNarrowWidth
        }

        let maxFittingInspector = max(
            Self.inspectorMinWidth,
            newFrame.width - sidebarWidth - Self.centerMinWidth - dividerAllowance
        )
        if inspectorWidth > maxFittingInspector {
            inspectorWidth = Self.clampInspectorWidth(maxFittingInspector)
        }
        isInspectorCollapsed = false
        return .splitInline
    }

    /// Evaluates initial or container-width-driven inspector layout.
    @discardableResult
    public mutating func evaluateWindowWidth(_ windowWidth: CGFloat) -> Bool {
        let frame = CGRect(x: 0, y: 0, width: windowWidth, height: 760)
        if inspectorPresentationMode == .closed {
            if userPrefersInspectorOpen && windowWidth >= Self.minimumWindowWidth {
                _ = openInspector(currentFrame: frame)
            } else {
                isInspectorCollapsed = true
            }
            return isInspectorCollapsed
        }
        _ = handleWindowResize(newFrame: frame, isProgrammatic: false)
        return isInspectorCollapsed
    }

    /// Synchronizes `isInspectorCollapsed` with the real AppKit `NSSplitViewItem.isCollapsed` state.
    public mutating func syncInspectorCollapsed(_ collapsed: Bool) {
        isInspectorCollapsed = collapsed
        inspectorPresentationMode = collapsed ? .closed : .splitInline
    }

    /// Convenience toggle for pure value-type callers & unit tests without an active window frame.
    @discardableResult
    public mutating func toggleInspector(
        forWindowWidth windowWidth: CGFloat,
        screenVisibleFrame: CGRect = CGRect(x: 0, y: 0, width: 1440, height: 900),
        isFullScreen: Bool = false
    ) -> Bool {
        let frame = CGRect(x: 100, y: 100, width: windowWidth, height: 760)
        if isInspectorOpen {
            _ = closeInspector(currentFrame: frame, screenVisibleFrame: screenVisibleFrame)
        } else {
            _ = openInspector(currentFrame: frame, screenVisibleFrame: screenVisibleFrame, isFullScreen: isFullScreen)
        }
        return isInspectorCollapsed
    }

    /// UI&UX Q3 exact pinned grid column & avatar size resolver.
    public static func pinnedGridLayout(forSidebarWidth width: CGFloat) -> (columns: Int, avatarSize: CGFloat) {
        if width >= pinnedGridThreeColumnThreshold {
            return (3, 54)
        }
        return (2, 58)
    }

    /// Returns true if transitioning from `previousWidth` to `newWidth` crossed the `248pt` Q3 breakpoint.
    public static func didCrossPinnedGridBreakpoint(from previousWidth: CGFloat, to newWidth: CGFloat) -> Bool {
        (previousWidth >= pinnedGridThreeColumnThreshold) != (newWidth >= pinnedGridThreeColumnThreshold)
    }
}

/// Custom `NSSplitView` rendering a crisp `0.5pt` hairline divider and enforcing a
/// `top = 52pt` drag hit-zone inset so `.unified` toolbar controls & traffic lights are never occluded.
/// Uses a non-delaying double-click `NSClickGestureRecognizer` instead of overriding `mouseDown(with:)`
/// so AppKit preserves full native split-view gesture recognizer support.
@MainActor
public final class FairySplitView: NSSplitView {
    public var onDoubleClickDivider: ((Int) -> Void)?
    public var onLayout: (() -> Void)?

    public override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        installDoubleClickRecognizer()
    }

    public required init?(coder: NSCoder) {
        super.init(coder: coder)
        installDoubleClickRecognizer()
    }

    private func installDoubleClickRecognizer() {
        let doubleClick = NSClickGestureRecognizer(target: self, action: #selector(handleDoubleClick(_:)))
        doubleClick.numberOfClicksRequired = 2
        doubleClick.delaysPrimaryMouseButtonEvents = false
        addGestureRecognizer(doubleClick)
    }

    public override func layout() {
        super.layout()
        onLayout?()
    }

    public override var dividerThickness: CGFloat {
        FairyTheme.hairlineWidth
    }

    public override var dividerColor: NSColor {
        FairyTheme.hairlineDefaultNS
    }

    public override func drawDivider(in rect: NSRect) {
        FairyTheme.hairlineDefaultNS.setFill()
        rect.fill()
    }

    @objc private func handleDoubleClick(_ recognizer: NSClickGestureRecognizer) {
        let local = recognizer.location(in: self)
        guard local.y >= MainSplitLayoutModel.dividerHitTopInset,
              let dividerIdx = hitDividerIndex(at: local)
        else { return }
        onDoubleClickDivider?(dividerIdx)
    }

    public override func hitTest(_ point: NSPoint) -> NSView? {
        let local = convert(point, from: superview)
        if local.y < MainSplitLayoutModel.dividerHitTopInset {
            // Pass through to child subviews inside the top 52pt toolbar strip so dividers never
            // block traffic lights or toolbar buttons.
            for subview in subviews.reversed() where !subview.isHidden {
                if subview.frame.contains(local), let hit = subview.hitTest(local) {
                    return hit
                }
            }
        }
        return super.hitTest(point)
    }

    private func hitDividerIndex(at localPoint: NSPoint) -> Int? {
        let hitHalfWidth: CGFloat = 6.0
        for idx in 0..<max(0, arrangedSubviews.count - 1) {
            let leading = arrangedSubviews[idx]
            guard !isSubviewCollapsed(leading) else { continue }
            let dividerX = leading.frame.maxX
            if abs(localPoint.x - dividerX) <= hitHalfWidth {
                return idx
            }
        }
        return nil
    }
}

/// Pass-through view used by the macOS 26+ top-aligned `NSSplitViewItemAccessoryViewController`
/// so native Liquid Glass `.soft` scroll edge blur applies to scrolling messages without blocking clicks
/// on `FloatingBotCapsuleView` or `FloatingTitlebarDragView`.
@MainActor
private final class PassThroughScrollEdgeAccessoryView: NSView {
    override func hitTest(_ point: NSPoint) -> NSView? {
        nil
    }
}

@available(macOS 26.0, *)
@MainActor
private final class ChatTopScrollEdgeAccessoryViewController: NSSplitViewItemAccessoryViewController {
    override func loadView() {
        let v = PassThroughScrollEdgeAccessoryView(frame: NSRect(x: 0, y: 0, width: 340, height: 52))
        v.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([
            v.heightAnchor.constraint(equalToConstant: 52),
        ])
        self.view = v
    }
}

/// Pure AppKit three-column `NSSplitViewController` coordinating:
/// - Column 0: `NSSplitViewItem(sidebarWithViewController: sidebarViewController)`
///   (`264pt` default, `[240, 400pt]`, asymmetric `<156 / >172pt` hysteresis snap to `92pt`)
/// - Column 1: `ChatSplitPaneController` (`>= 340pt`, `.defaultLow` holding priority)
/// - Column 2: `NSSplitViewItem(inspectorWithViewController: inspectorViewController)`
///   (`300pt` default, `[260, 400pt]`, 100% pure inline squeeze — zero window resize, zero overlay drawer).
@MainActor
public final class MainSplitViewController: NSSplitViewController {
    private static let sidebarWidthDefaultsKey = "com.eloxt.fairy.split.sidebarWidth"
    private static let sidebarNarrowDefaultsKey = "com.eloxt.fairy.split.sidebarNarrow"
    private static let inspectorWidthDefaultsKey = "com.eloxt.fairy.split.inspectorWidth"
    private static let inspectorCollapsedDefaultsKey = "com.eloxt.fairy.split.inspectorCollapsed"

    public let session: AppSessionController
    public let workspaceStore: WorkspaceStore
    public let sidebarViewController: SidebarViewController
    public let chatPaneController: ChatSplitPaneController
    public let inspectorViewController: InspectorShellViewController

    public private(set) var layoutModel: MainSplitLayoutModel

    public var inspectorPresentationMode: MainInspectorPresentationMode {
        layoutModel.inspectorPresentationMode
    }

    public var onSidebarNarrowStateChanged: ((Bool) -> Void)?

    public var onRequestNewAssistant: (() -> Void)? {
        didSet { sidebarViewController.onRequestNewAssistant = onRequestNewAssistant }
    }
    public var onRequestSpotlightSearch: (() -> Void)? {
        didSet { sidebarViewController.onRequestSpotlightSearch = onRequestSpotlightSearch }
    }
    public var onRequestOpenSettings: (() -> Void)? {
        didSet { sidebarViewController.onRequestOpenSettings = onRequestOpenSettings }
    }
    public var onRequestOpenConnections: (() -> Void)? {
        didSet { sidebarViewController.onRequestOpenConnections = onRequestOpenConnections }
    }
    public var onRequestOpenBotInNewWindow: ((String) -> Void)? {
        didSet { sidebarViewController.onRequestOpenBotInNewWindow = onRequestOpenBotInNewWindow }
    }

    private let defaults: UserDefaults

    private var sidebarItem: NSSplitViewItem!
    private var chatItem: NSSplitViewItem!
    private var inspectorItem: NSSplitViewItem!
    private var isDraggingDivider: Bool = false
    private var programmaticSplitUpdateDepth: Int = 0
    private var sidebarAnimationGeneration: UInt64 = 0
    private var inspectorAnimationGeneration: UInt64 = 0
    private var dragSettleTask: Task<Void, Never>?
    private var hasAppliedInitialPositions: Bool = false

    private var isProgrammaticSplitUpdate: Bool {
        programmaticSplitUpdateDepth > 0
    }

    var isInspectorItemCollapsedForTesting: Bool { inspectorItem.isCollapsed }
    var isSidebarItemCollapsedForTesting: Bool { sidebarItem.isCollapsed }
    var sidebarItemBehaviorForTesting: NSSplitViewItem.Behavior { sidebarItem.behavior }
    var inspectorItemBehaviorForTesting: NSSplitViewItem.Behavior { inspectorItem.behavior }
    var programmaticSplitUpdateDepthForTesting: Int { programmaticSplitUpdateDepth }

    public init(
        session: AppSessionController,
        workspaceStore: WorkspaceStore,
        defaults: UserDefaults = .standard
    ) {
        self.session = session
        self.workspaceStore = workspaceStore
        self.defaults = defaults

        let savedSidebarW = defaults.object(forKey: Self.sidebarWidthDefaultsKey) as? Double
            ?? Double(MainSplitLayoutModel.sidebarDefaultWidth)
        let savedNarrow = defaults.bool(forKey: Self.sidebarNarrowDefaultsKey)
        let savedInspectorW = defaults.object(forKey: Self.inspectorWidthDefaultsKey) as? Double
            ?? Double(MainSplitLayoutModel.inspectorDefaultWidth)
        let savedInspectorCollapsed: Bool
        if defaults.object(forKey: Self.inspectorCollapsedDefaultsKey) != nil {
            savedInspectorCollapsed = defaults.bool(forKey: Self.inspectorCollapsedDefaultsKey)
        } else {
            savedInspectorCollapsed = true
        }

        self.layoutModel = MainSplitLayoutModel(
            sidebarWidth: CGFloat(savedSidebarW),
            isSidebarNarrow: savedNarrow,
            inspectorWidth: CGFloat(savedInspectorW),
            isInspectorCollapsed: savedInspectorCollapsed
        )

        self.sidebarViewController = SidebarViewController(
            session: session,
            workspaceStore: workspaceStore,
            initialWidth: layoutModel.sidebarWidth,
            isNarrow: layoutModel.isSidebarNarrow
        )
        self.chatPaneController = ChatSplitPaneController(
            session: session,
            workspaceStore: workspaceStore
        )
        self.inspectorViewController = InspectorShellViewController(
            session: session,
            workspaceStore: workspaceStore
        )

        super.init(nibName: nil, bundle: nil)

        let customSplit = FairySplitView()
        customSplit.isVertical = true
        customSplit.dividerStyle = .thin
        customSplit.onDoubleClickDivider = { [weak self] dividerIdx in
            self?.handleDividerDoubleClick(dividerIdx)
        }
        self.splitView = customSplit

        configureSplitItems()
        wireCallbacks()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    private func configureSplitItems() {
        // Priority 260 (> chatItem's 250 so center column absorbs window resize,
        // yet < AppKit's 500 divider-positioning priority so programmatic setPosition & drags always win).
        let sideColumnHoldingPriority = NSLayoutConstraint.Priority(260)

        sidebarItem = NSSplitViewItem(sidebarWithViewController: sidebarViewController)
        sidebarItem.canCollapse = false
        sidebarItem.holdingPriority = sideColumnHoldingPriority
        sidebarItem.minimumThickness = MainSplitLayoutModel.sidebarNarrowWidth
        sidebarItem.maximumThickness = MainSplitLayoutModel.sidebarMaxExpandedWidth
        sidebarItem.allowsFullHeightLayout = true
        addSplitViewItem(sidebarItem)

        chatItem = NSSplitViewItem(viewController: chatPaneController)
        chatItem.canCollapse = false
        chatItem.holdingPriority = .defaultLow
        chatItem.minimumThickness = MainSplitLayoutModel.centerMinWidth
        if #available(macOS 26.0, *) {
            let topEdgeAccessory = ChatTopScrollEdgeAccessoryViewController()
            topEdgeAccessory.automaticallyAppliesContentInsets = false
            if #available(macOS 26.1, *) {
                topEdgeAccessory.preferredScrollEdgeEffectStyle = .soft
            }
            chatItem.addTopAlignedAccessoryViewController(topEdgeAccessory)
        }
        addSplitViewItem(chatItem)

        inspectorItem = NSSplitViewItem(inspectorWithViewController: inspectorViewController)
        inspectorItem.canCollapse = true
        inspectorItem.holdingPriority = sideColumnHoldingPriority
        inspectorItem.minimumThickness = MainSplitLayoutModel.inspectorMinWidth
        inspectorItem.maximumThickness = MainSplitLayoutModel.inspectorMaxWidth
        inspectorItem.allowsFullHeightLayout = true
        inspectorItem.isCollapsed = layoutModel.isInspectorCollapsed
        addSplitViewItem(inspectorItem)
    }

    private func wireCallbacks() {
        chatPaneController.onToggleInspector = { [weak self] in
            self?.toggleInspector()
        }
        inspectorViewController.onCloseRequested = { [weak self] in
            self?.setInspectorOpen(false)
        }
    }

    public override func viewDidLayout() {
        super.viewDidLayout()
        if !hasAppliedInitialPositions, splitView.bounds.width >= MainWindowController.minimumWindowSize.width {
            hasAppliedInitialPositions = true
            applyCurrentLayout(animated: false)
        }
    }

    // MARK: - Public Split Commands

    public func toggleSidebar() {
        let wasNarrow = layoutModel.isSidebarNarrow
        let targetWidth = layoutModel.toggleSidebar()
        applySidebarPosition(targetWidth, animated: !FairyAccessibility.shouldReduceMotion)
        if wasNarrow != layoutModel.isSidebarNarrow {
            onSidebarNarrowStateChanged?(layoutModel.isSidebarNarrow)
        }
        persistLayoutToDefaults()
    }

    public func toggleInspector() {
        if inspectorItem.isCollapsed != layoutModel.isInspectorCollapsed {
            layoutModel.syncInspectorCollapsed(inspectorItem.isCollapsed)
        }
        setInspectorOpen(!layoutModel.isInspectorOpen)
    }

    public func setInspectorOpen(_ open: Bool) {
        if inspectorItem.isCollapsed != layoutModel.isInspectorCollapsed {
            layoutModel.syncInspectorCollapsed(inspectorItem.isCollapsed)
        }

        let currentFrame: CGRect
        if let window = view.window {
            currentFrame = window.frame
        } else {
            let fallbackW = max(splitView.bounds.width, view.bounds.width)
            let fallbackH = max(splitView.bounds.height, view.bounds.height)
            currentFrame = CGRect(x: 0, y: 0, width: fallbackW, height: max(600, fallbackH))
        }

        let wasNarrow = layoutModel.isSidebarNarrow
        if open {
            guard !layoutModel.isInspectorOpen else { return }
            let decision = layoutModel.openInspector(currentFrame: currentFrame)
            let shouldAnimate = !FairyAccessibility.shouldReduceMotion
            if decision.didAutoNarrowSidebar {
                applyCoordinatedSidebarNarrowAndInspectorOpen(animated: shouldAnimate)
                if wasNarrow != layoutModel.isSidebarNarrow {
                    onSidebarNarrowStateChanged?(layoutModel.isSidebarNarrow)
                }
            } else {
                applySplitInspectorCollapsed(false, animated: shouldAnimate)
            }
        } else {
            guard layoutModel.isInspectorOpen else { return }
            _ = layoutModel.closeInspector(currentFrame: currentFrame)
            applySplitInspectorCollapsed(true, animated: !FairyAccessibility.shouldReduceMotion)
        }

        persistLayoutToDefaults()
    }

    public func setInspectorCollapsed(_ collapsed: Bool, userInitiated: Bool) {
        _ = userInitiated
        setInspectorOpen(!collapsed)
    }

    public func handleWindowDidResize(_ newFrame: CGRect) {
        guard newFrame.width > 0 else { return }
        let wasNarrow = layoutModel.isSidebarNarrow
        let previousInspectorWidth = layoutModel.inspectorWidth
        _ = layoutModel.handleWindowResize(newFrame: newFrame, isProgrammatic: false)

        if wasNarrow != layoutModel.isSidebarNarrow {
            withProgrammaticSplitUpdate {
                sidebarViewController.updateSidebarGeometry(
                    width: layoutModel.sidebarWidth,
                    isNarrow: layoutModel.isSidebarNarrow,
                    disableAnimation: true
                )
                splitView.setPosition(layoutModel.sidebarWidth, ofDividerAt: 0)
                if !inspectorItem.isCollapsed {
                    applyInspectorWidthSynchronously(layoutModel.inspectorWidth)
                }
                splitView.layoutSubtreeIfNeeded()
            }
            onSidebarNarrowStateChanged?(layoutModel.isSidebarNarrow)
            persistLayoutToDefaults()
        } else if !inspectorItem.isCollapsed && abs(previousInspectorWidth - layoutModel.inspectorWidth) > 0.5 {
            withProgrammaticSplitUpdate {
                applyInspectorWidthSynchronously(layoutModel.inspectorWidth)
                splitView.layoutSubtreeIfNeeded()
            }
        }
    }

    public func handleContainerWidthChanged(_ containerWidth: CGFloat) {
        guard containerWidth > 0 else { return }
        let frame = view.window?.frame ?? CGRect(x: 0, y: 0, width: containerWidth, height: 760)
        handleWindowDidResize(CGRect(x: frame.origin.x, y: frame.origin.y, width: containerWidth, height: frame.height))
    }

    private func applySplitInspectorCollapsed(
        _ collapsed: Bool,
        animated: Bool,
        onCompleted: (@MainActor () -> Void)? = nil
    ) {
        inspectorAnimationGeneration &+= 1
        let gen = inspectorAnimationGeneration
        if !animated || FairyAccessibility.shouldReduceMotion || splitView.window == nil {
            withProgrammaticSplitUpdate {
                inspectorItem.isCollapsed = collapsed
                if !collapsed && splitView.bounds.width > 0 {
                    applyInspectorWidthSynchronously(layoutModel.inspectorWidth)
                }
                splitView.layoutSubtreeIfNeeded()
            }
            onCompleted?()
        } else {
            beginProgrammaticSplitUpdate()
            NSAnimationContext.runAnimationGroup { ctx in
                ctx.duration = 0.20
                ctx.timingFunction = CAMediaTimingFunction(name: .easeOut)
                inspectorItem.animator().isCollapsed = collapsed
            } completionHandler: { [weak self] in
                Task { @MainActor [weak self] in
                    guard let self else { return }
                    defer { self.endProgrammaticSplitUpdate() }
                    guard self.inspectorAnimationGeneration == gen else { return }
                    if !collapsed && self.splitView.bounds.width > 0 {
                        self.applyInspectorWidthSynchronously(self.layoutModel.inspectorWidth)
                    }
                    onCompleted?()
                }
            }
        }
    }

    // MARK: - NSSplitViewDelegate Overrides

    public override func splitView(_ splitView: NSSplitView, canCollapseSubview subview: NSView) -> Bool {
        if subview === sidebarViewController.view
            || sidebarViewController.view.isDescendant(of: subview)
            || subview === chatPaneController.view
            || chatPaneController.view.isDescendant(of: subview)
        {
            return false
        }
        if let idx = splitView.arrangedSubviews.firstIndex(of: subview), idx < splitViewItems.count {
            return splitViewItems[idx] === inspectorItem
        }
        return false
    }

    public override func splitView(
        _ splitView: NSSplitView,
        constrainSplitPosition proposedPosition: CGFloat,
        ofSubviewAt dividerIndex: Int
    ) -> CGFloat {
        if dividerIndex == 0 {
            let maxAllowedByCenter = max(
                MainSplitLayoutModel.sidebarNarrowWidth,
                splitView.bounds.width
                    - MainSplitLayoutModel.centerMinWidth
                    - currentInspectorOccupiedWidth()
                    - splitView.dividerThickness
            )
            return layoutModel.constrainedSidebarPosition(
                for: proposedPosition,
                maxAllowedByCenter: maxAllowedByCenter
            )
        }
        if dividerIndex == 1 {
            let totalWidth = splitView.bounds.width
            let divider = splitView.dividerThickness
            let maxDividerX = max(0, totalWidth - MainSplitLayoutModel.inspectorMinWidth - divider)
            let minByCenter = layoutModel.sidebarWidth + divider + MainSplitLayoutModel.centerMinWidth
            let minByMaxInspector = totalWidth - MainSplitLayoutModel.inspectorMaxWidth - divider
            let lowerBound = min(maxDividerX, max(minByCenter, minByMaxInspector))
            return min(maxDividerX, max(lowerBound, proposedPosition))
        }
        return proposedPosition
    }

    public override func splitViewWillResizeSubviews(_ notification: Notification) {
        if NSSplitViewController.instancesRespond(to: #selector(NSSplitViewDelegate.splitViewWillResizeSubviews(_:))) {
            super.splitViewWillResizeSubviews(notification)
        }
        if !isProgrammaticSplitUpdate {
            isDraggingDivider = true
        }
    }

    public override func splitViewDidResizeSubviews(_ notification: Notification) {
        if NSSplitViewController.instancesRespond(to: #selector(NSSplitViewDelegate.splitViewDidResizeSubviews(_:))) {
            super.splitViewDidResizeSubviews(notification)
        }
        // Ignore intermediate animation frames triggered by programmatic Cmd+\ / Cmd+I updates.
        guard !isProgrammaticSplitUpdate else { return }

        // NEVER call splitView.setPosition(_:ofDividerAt:) inside splitViewDidResizeSubviews during live drag;
        // constrainSplitPosition already enforces exact hysteresis and bounds without re-entrancy jitter.
        let actualSidebarWidth = sidebarViewController.view.frame.width
        let previousWidth = layoutModel.sidebarWidth
        let wasNarrow = layoutModel.isSidebarNarrow

        if actualSidebarWidth > 0 {
            let resolvedWidth = layoutModel.applyProposedSidebarWidth(actualSidebarWidth)
            let narrowFlipped = (wasNarrow != layoutModel.isSidebarNarrow)
            let crossedQ3 = MainSplitLayoutModel.didCrossPinnedGridBreakpoint(from: previousWidth, to: resolvedWidth)

            if narrowFlipped || crossedQ3 {
                CATransaction.begin()
                CATransaction.setDisableActions(true)
                sidebarViewController.updateSidebarGeometry(
                    width: resolvedWidth,
                    isNarrow: layoutModel.isSidebarNarrow,
                    disableAnimation: true
                )
                CATransaction.commit()
            } else {
                sidebarViewController.updateSidebarGeometry(
                    width: resolvedWidth,
                    isNarrow: layoutModel.isSidebarNarrow,
                    disableAnimation: false
                )
            }

            if narrowFlipped {
                let targetNarrow = layoutModel.isSidebarNarrow
                DispatchQueue.main.async { [weak self] in
                    guard let self, self.layoutModel.isSidebarNarrow == targetNarrow else { return }
                    self.onSidebarNarrowStateChanged?(targetNarrow)
                }
            }
        }

        if !inspectorItem.isCollapsed {
            let actualInspectorWidth = inspectorViewController.view.frame.width
            if actualInspectorWidth > 0 {
                _ = layoutModel.applyProposedInspectorWidth(actualInspectorWidth)
            }
        }

        if isDraggingDivider {
            scheduleDebouncedDragSettle()
        }
    }

    private func scheduleDebouncedDragSettle() {
        dragSettleTask?.cancel()
        dragSettleTask = Task { @MainActor [weak self] in
            try? await Task.sleep(nanoseconds: 180_000_000)
            guard let self, !Task.isCancelled else { return }
            self.isDraggingDivider = false
            self.persistLayoutToDefaults()
        }
    }

    // MARK: - Private Helpers

    private func handleDividerDoubleClick(_ dividerIndex: Int) {
        if dividerIndex == 0 {
            let wasNarrow = layoutModel.isSidebarNarrow
            let resetWidth = layoutModel.resetSidebarToDefault()
            applySidebarPosition(resetWidth, animated: !FairyAccessibility.shouldReduceMotion)
            if wasNarrow != layoutModel.isSidebarNarrow {
                onSidebarNarrowStateChanged?(layoutModel.isSidebarNarrow)
            }
            persistLayoutToDefaults()
        } else if dividerIndex == 1, !inspectorItem.isCollapsed {
            let resetWidth = layoutModel.resetInspectorToDefault()
            applyInspectorWidth(resetWidth, animated: !FairyAccessibility.shouldReduceMotion)
            persistLayoutToDefaults()
        }
    }

    private func beginProgrammaticSplitUpdate() {
        programmaticSplitUpdateDepth += 1
    }

    private func endProgrammaticSplitUpdate() {
        programmaticSplitUpdateDepth = max(0, programmaticSplitUpdateDepth - 1)
    }

    private func withProgrammaticSplitUpdate(_ body: () -> Void) {
        beginProgrammaticSplitUpdate()
        defer { endProgrammaticSplitUpdate() }
        body()
    }

    private func applyCurrentLayout(animated: Bool) {
        let containerWidth = splitView.bounds.width > 0
            ? splitView.bounds.width
            : (view.window?.contentLayoutRect.width ?? MainWindowController.defaultWindowSize.width)
        _ = layoutModel.evaluateWindowWidth(containerWidth)
        withProgrammaticSplitUpdate {
            inspectorItem.isCollapsed = layoutModel.isInspectorCollapsed
        }

        applySidebarPosition(layoutModel.sidebarWidth, animated: animated)
        if !layoutModel.isInspectorCollapsed {
            applyInspectorWidth(layoutModel.inspectorWidth, animated: animated)
        }
        sidebarViewController.updateSidebarGeometry(
            width: layoutModel.sidebarWidth,
            isNarrow: layoutModel.isSidebarNarrow,
            disableAnimation: true
        )
        onSidebarNarrowStateChanged?(layoutModel.isSidebarNarrow)
    }

    private func applyCoordinatedSidebarNarrowAndInspectorOpen(animated: Bool) {
        let targetSidebarWidth = MainSplitLayoutModel.sidebarNarrowWidth
        sidebarAnimationGeneration &+= 1
        inspectorAnimationGeneration &+= 1
        let sGen = sidebarAnimationGeneration
        let iGen = inspectorAnimationGeneration

        sidebarItem.canCollapse = false
        sidebarItem.isCollapsed = false
        sidebarViewController.updateSidebarGeometry(
            width: targetSidebarWidth,
            isNarrow: true,
            disableAnimation: true
        )

        if !animated || FairyAccessibility.shouldReduceMotion || splitView.window == nil {
            withProgrammaticSplitUpdate {
                splitView.setPosition(targetSidebarWidth, ofDividerAt: 0)
                inspectorItem.isCollapsed = false
                if splitView.bounds.width > 0 {
                    applyInspectorWidthSynchronously(layoutModel.inspectorWidth)
                }
                splitView.layoutSubtreeIfNeeded()
            }
            return
        }

        beginProgrammaticSplitUpdate()
        NSAnimationContext.runAnimationGroup { ctx in
            ctx.duration = 0.20
            ctx.timingFunction = CAMediaTimingFunction(name: .easeOut)
            splitView.animator().setPosition(targetSidebarWidth, ofDividerAt: 0)
            inspectorItem.animator().isCollapsed = false
        } completionHandler: { [weak self] in
            Task { @MainActor [weak self] in
                guard let self else { return }
                defer { self.endProgrammaticSplitUpdate() }
                if self.sidebarAnimationGeneration == sGen {
                    self.sidebarItem.isCollapsed = false
                    if abs(self.sidebarViewController.view.frame.width - targetSidebarWidth) > 0.5 {
                        self.splitView.setPosition(targetSidebarWidth, ofDividerAt: 0)
                    }
                    self.sidebarViewController.updateSidebarGeometry(
                        width: targetSidebarWidth,
                        isNarrow: true,
                        disableAnimation: true
                    )
                }
                if self.inspectorAnimationGeneration == iGen,
                   !self.inspectorItem.isCollapsed,
                   self.splitView.bounds.width > 0
                {
                    self.applyInspectorWidthSynchronously(self.layoutModel.inspectorWidth)
                }
                self.splitView.layoutSubtreeIfNeeded()
            }
        }
    }

    private func applySidebarPosition(_ width: CGFloat, animated: Bool) {
        let targetWidth = max(MainSplitLayoutModel.sidebarNarrowWidth, width)
        let isNarrow = layoutModel.isSidebarNarrow

        sidebarAnimationGeneration &+= 1
        let gen = sidebarAnimationGeneration
        beginProgrammaticSplitUpdate()
        sidebarItem.canCollapse = false
        sidebarItem.isCollapsed = false

        sidebarViewController.updateSidebarGeometry(
            width: targetWidth,
            isNarrow: isNarrow,
            disableAnimation: true
        )

        if animated && splitView.window != nil {
            NSAnimationContext.runAnimationGroup { ctx in
                ctx.duration = 0.20
                ctx.timingFunction = CAMediaTimingFunction(name: .easeOut)
                splitView.animator().setPosition(targetWidth, ofDividerAt: 0)
            } completionHandler: { [weak self] in
                Task { @MainActor [weak self] in
                    guard let self else { return }
                    defer { self.endProgrammaticSplitUpdate() }
                    guard self.sidebarAnimationGeneration == gen else { return }
                    self.sidebarItem.isCollapsed = false
                    if abs(self.sidebarViewController.view.frame.width - targetWidth) > 0.5 {
                        self.splitView.setPosition(targetWidth, ofDividerAt: 0)
                        self.splitView.layoutSubtreeIfNeeded()
                    }
                    self.sidebarViewController.updateSidebarGeometry(
                        width: targetWidth,
                        isNarrow: isNarrow,
                        disableAnimation: true
                    )
                }
            }
        } else {
            splitView.setPosition(targetWidth, ofDividerAt: 0)
            splitView.layoutSubtreeIfNeeded()
            endProgrammaticSplitUpdate()
        }
    }

    private func applyInspectorWidthSynchronously(_ width: CGFloat) {
        guard splitView.bounds.width > 0 else { return }
        let divider = splitView.dividerThickness
        let maxDividerX = max(0, splitView.bounds.width - MainSplitLayoutModel.inspectorMinWidth - divider)
        let minDividerX = min(maxDividerX, layoutModel.sidebarWidth + divider + MainSplitLayoutModel.centerMinWidth)
        let desiredDividerX = splitView.bounds.width - width - divider
        let targetDividerX = min(maxDividerX, max(minDividerX, desiredDividerX))
        splitView.setPosition(targetDividerX, ofDividerAt: 1)
    }

    private func applyInspectorWidth(_ width: CGFloat, animated: Bool) {
        guard splitView.bounds.width > 0 else { return }
        let divider = splitView.dividerThickness
        let maxDividerX = max(0, splitView.bounds.width - MainSplitLayoutModel.inspectorMinWidth - divider)
        let minDividerX = min(maxDividerX, layoutModel.sidebarWidth + divider + MainSplitLayoutModel.centerMinWidth)
        let desiredDividerX = splitView.bounds.width - width - divider
        let targetDividerX = min(maxDividerX, max(minDividerX, desiredDividerX))

        inspectorAnimationGeneration &+= 1
        let gen = inspectorAnimationGeneration
        if animated && splitView.window != nil {
            beginProgrammaticSplitUpdate()
            NSAnimationContext.runAnimationGroup { ctx in
                ctx.duration = 0.20
                ctx.timingFunction = CAMediaTimingFunction(name: .easeOut)
                splitView.animator().setPosition(targetDividerX, ofDividerAt: 1)
            } completionHandler: { [weak self] in
                Task { @MainActor [weak self] in
                    guard let self else { return }
                    defer { self.endProgrammaticSplitUpdate() }
                    _ = (self.inspectorAnimationGeneration == gen)
                }
            }
        } else {
            withProgrammaticSplitUpdate {
                splitView.setPosition(targetDividerX, ofDividerAt: 1)
            }
        }
    }

    private func currentInspectorOccupiedWidth() -> CGFloat {
        inspectorItem.isCollapsed ? 0 : (layoutModel.inspectorWidth + splitView.dividerThickness)
    }

    /// Persists divider widths strictly on drag settle / command completion (never per drag frame).
    public func persistLayoutToDefaults() {
        defaults.set(Double(layoutModel.lastExpandedSidebarWidth), forKey: Self.sidebarWidthDefaultsKey)
        defaults.set(layoutModel.isSidebarNarrow, forKey: Self.sidebarNarrowDefaultsKey)
        defaults.set(Double(layoutModel.inspectorWidth), forKey: Self.inspectorWidthDefaultsKey)
        defaults.set(layoutModel.isInspectorCollapsed, forKey: Self.inspectorCollapsedDefaultsKey)
    }
}
