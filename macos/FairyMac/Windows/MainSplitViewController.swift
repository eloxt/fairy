import AppKit
import FairyCore
import Foundation
import QuartzCore

/// Deterministic layout & threshold model for Fairy's three-column `MainSplitViewController`.
/// Extracted as a pure value type so unit tests can assert every UI&UX Q1/Q3/split invariant directly.
public struct MainSplitLayoutModel: Sendable, Equatable {
    public static let sidebarDefaultWidth: CGFloat = 268
    public static let sidebarMinExpandedWidth: CGFloat = 240
    public static let sidebarMaxExpandedWidth: CGFloat = 400
    public static let sidebarNarrowWidth: CGFloat = 92
    public static let sidebarSnapThreshold: CGFloat = 148
    public static let sidebarTopSafeArea: CGFloat = 44
    public static let dividerHitTopInset: CGFloat = 32

    public static let centerMinWidth: CGFloat = 424

    public static let inspectorDefaultWidth: CGFloat = 320
    public static let inspectorMinWidth: CGFloat = 280
    public static let inspectorMaxWidth: CGFloat = 420
    public static let inspectorAutoCollapseWindowWidth: CGFloat = 1080

    /// UI&UX Q3 signed exact breakpoint for pinned avatar grid:
    /// `>= 248pt` -> 3 columns (`54pt` avatar); `< 248pt` -> 2 columns (`58pt` avatar).
    public static let pinnedGridThreeColumnThreshold: CGFloat = 248

    public private(set) var sidebarWidth: CGFloat
    public private(set) var lastExpandedSidebarWidth: CGFloat
    public private(set) var isSidebarNarrow: Bool
    public private(set) var inspectorWidth: CGFloat
    public private(set) var isInspectorCollapsed: Bool
    public private(set) var userPrefersInspectorOpen: Bool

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
    }

    public static func clampExpandedSidebarWidth(_ width: CGFloat) -> CGFloat {
        min(sidebarMaxExpandedWidth, max(sidebarMinExpandedWidth, width))
    }

    public static func clampInspectorWidth(_ width: CGFloat) -> CGFloat {
        min(inspectorMaxWidth, max(inspectorMinWidth, width))
    }

    /// Resolves a continuous drag position for the sidebar divider.
    /// Any proposed width `< 148pt` snaps immediately to the `92pt` icon-only narrow rail
    /// (preventing native `0pt` collapse); otherwise clamps into `[240, 400pt]`.
    public mutating func applyProposedSidebarWidth(_ proposed: CGFloat) -> CGFloat {
        if proposed < Self.sidebarSnapThreshold {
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

    /// Double-click sidebar divider resets to default `268pt` expanded width.
    @discardableResult
    public mutating func resetSidebarToDefault() -> CGFloat {
        isSidebarNarrow = false
        lastExpandedSidebarWidth = Self.sidebarDefaultWidth
        sidebarWidth = Self.sidebarDefaultWidth
        return sidebarWidth
    }

    /// Double-click inspector divider resets to default `320pt`.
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

    /// Evaluates automatic inspector collapse whenever the window container width changes.
    /// Strictly collapses the right inspector when `windowWidth < 1080pt` to guarantee
    /// the center chat column stays `>= 424pt`.
    @discardableResult
    public mutating func evaluateWindowWidth(_ windowWidth: CGFloat) -> Bool {
        if windowWidth < Self.inspectorAutoCollapseWindowWidth {
            isInspectorCollapsed = true
        } else if userPrefersInspectorOpen {
            isInspectorCollapsed = false
        }
        return isInspectorCollapsed
    }

    /// Synchronizes `isInspectorCollapsed` with the real AppKit `NSSplitViewItem.isCollapsed`
    /// state before handling a user toggle so the very first `Cmd+I` always flips visible state.
    public mutating func syncInspectorCollapsed(_ collapsed: Bool) {
        isInspectorCollapsed = collapsed
    }

    /// User explicitly toggles the right inspector (`Cmd+I` or top floating pill click).
    @discardableResult
    public mutating func toggleInspector(forWindowWidth windowWidth: CGFloat) -> Bool {
        if isInspectorCollapsed {
            guard windowWidth >= Self.inspectorAutoCollapseWindowWidth else {
                userPrefersInspectorOpen = true
                isInspectorCollapsed = true
                return isInspectorCollapsed
            }
            userPrefersInspectorOpen = true
            isInspectorCollapsed = false
        } else {
            userPrefersInspectorOpen = false
            isInspectorCollapsed = true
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
/// `top = 32pt` drag hit-zone inset so top-left traffic lights are never occluded.
/// Uses an `NSClickGestureRecognizer` (instead of overriding `mouseDown:`) to handle
/// divider double-click reset without disabling AppKit's native SplitView gesture recognizers.
@MainActor
public final class FairySplitView: NSSplitView {
    public var onDoubleClickDivider: ((Int) -> Void)?

    public override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        installDoubleClickRecognizer()
    }

    public required init?(coder: NSCoder) {
        super.init(coder: coder)
        installDoubleClickRecognizer()
    }

    private func installDoubleClickRecognizer() {
        let doubleClick = NSClickGestureRecognizer(target: self, action: #selector(handleDividerDoubleClickGesture(_:)))
        doubleClick.numberOfClicksRequired = 2
        doubleClick.delaysPrimaryMouseButtonEvents = false
        addGestureRecognizer(doubleClick)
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

    @objc private func handleDividerDoubleClickGesture(_ gesture: NSClickGestureRecognizer) {
        let local = gesture.location(in: self)
        guard local.y >= MainSplitLayoutModel.dividerHitTopInset else { return }
        if let dividerIdx = hitDividerIndex(at: local) {
            onDoubleClickDivider?(dividerIdx)
        }
    }

    public override func hitTest(_ point: NSPoint) -> NSView? {
        let local = convert(point, from: superview)
        if local.y < MainSplitLayoutModel.dividerHitTopInset {
            // Pass through to child subviews inside the top 32pt strip so dividers never block traffic lights.
            // AppKit's subview.hitTest(_:) takes coordinates in the subview's superview (FairySplitView's `local`).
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

/// Pure AppKit three-column `NSSplitViewController` coordinating:
/// - Column 0: `SidebarViewController` (`268pt` default, `[240, 400pt]`, `<148pt` snap to `92pt`)
/// - Column 1: `ChatSplitPaneController` (`>= 424pt`, `.defaultLow` holding priority)
/// - Column 2: `InspectorShellViewController` (`320pt` default, `[280, 420pt]`, auto-collapse `< 1080pt`)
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
    private var dragPersistTask: Task<Void, Never>?
    private var hasAppliedInitialPositions: Bool = false

    private var isProgrammaticSplitUpdate: Bool {
        programmaticSplitUpdateDepth > 0
    }

    var isInspectorItemCollapsedForTesting: Bool { inspectorItem.isCollapsed }
    var isSidebarItemCollapsedForTesting: Bool { sidebarItem.isCollapsed }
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
        // Use priority 260 (> chatItem's 250 so center column absorbs window resize,
        // yet < AppKit's 500 divider-positioning priority so programmatic setPosition & drags always win).
        let sideColumnHoldingPriority = NSLayoutConstraint.Priority(260)

        sidebarItem = NSSplitViewItem(viewController: sidebarViewController)
        sidebarItem.canCollapse = false
        sidebarItem.holdingPriority = sideColumnHoldingPriority
        sidebarItem.minimumThickness = MainSplitLayoutModel.sidebarNarrowWidth
        sidebarItem.maximumThickness = MainSplitLayoutModel.sidebarMaxExpandedWidth
        addSplitViewItem(sidebarItem)

        chatItem = NSSplitViewItem(viewController: chatPaneController)
        chatItem.canCollapse = false
        chatItem.holdingPriority = .defaultLow
        chatItem.minimumThickness = MainSplitLayoutModel.centerMinWidth
        addSplitViewItem(chatItem)

        inspectorItem = NSSplitViewItem(viewController: inspectorViewController)
        inspectorItem.canCollapse = true
        inspectorItem.holdingPriority = sideColumnHoldingPriority
        inspectorItem.minimumThickness = MainSplitLayoutModel.inspectorMinWidth
        inspectorItem.maximumThickness = MainSplitLayoutModel.inspectorMaxWidth
        inspectorItem.isCollapsed = layoutModel.isInspectorCollapsed
        addSplitViewItem(inspectorItem)
    }

    private func wireCallbacks() {
        chatPaneController.onToggleInspector = { [weak self] in
            self?.toggleInspector()
        }
        inspectorViewController.onCloseRequested = { [weak self] in
            self?.setInspectorCollapsed(true, userInitiated: true)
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
        let targetWidth = layoutModel.toggleSidebar()
        applySidebarPosition(targetWidth, animated: !FairyAccessibility.shouldReduceMotion)
        persistLayoutToDefaults()
    }

    public func toggleInspector() {
        // Reconcile layoutModel with real AppKit split item state so the very first Cmd+I always flips visibly.
        if inspectorItem.isCollapsed != layoutModel.isInspectorCollapsed {
            layoutModel.syncInspectorCollapsed(inspectorItem.isCollapsed)
        }
        let windowWidth = max(
            splitView.bounds.width,
            max(view.bounds.width, view.window?.contentLayoutRect.width ?? 0)
        )
        let shouldCollapse = layoutModel.toggleInspector(forWindowWidth: windowWidth)
        setInspectorCollapsed(shouldCollapse, userInitiated: false)
        persistLayoutToDefaults()
    }

    public func setInspectorCollapsed(_ collapsed: Bool, userInitiated: Bool) {
        if userInitiated {
            let windowWidth = max(
                splitView.bounds.width,
                max(view.bounds.width, view.window?.contentLayoutRect.width ?? 0)
            )
            if inspectorItem.isCollapsed != layoutModel.isInspectorCollapsed {
                layoutModel.syncInspectorCollapsed(inspectorItem.isCollapsed)
            }
            if collapsed != layoutModel.isInspectorCollapsed {
                _ = layoutModel.toggleInspector(forWindowWidth: windowWidth)
            }
            persistLayoutToDefaults()
        }
        inspectorAnimationGeneration &+= 1
        let gen = inspectorAnimationGeneration
        if FairyAccessibility.shouldReduceMotion || splitView.window == nil {
            withProgrammaticSplitUpdate {
                inspectorItem.isCollapsed = collapsed
                if !collapsed && splitView.bounds.width > 0 {
                    applyInspectorWidthSynchronously(layoutModel.inspectorWidth)
                }
                splitView.layoutSubtreeIfNeeded()
            }
        } else {
            beginProgrammaticSplitUpdate()
            NSAnimationContext.runAnimationGroup { ctx in
                ctx.duration = 0.18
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
                }
            }
        }
    }

    public func handleContainerWidthChanged(_ containerWidth: CGFloat) {
        guard containerWidth > 0 else { return }
        let collapsed = layoutModel.evaluateWindowWidth(containerWidth)
        if inspectorItem.isCollapsed != collapsed {
            inspectorAnimationGeneration &+= 1
            withProgrammaticSplitUpdate {
                inspectorItem.isCollapsed = collapsed
                if !collapsed && splitView.bounds.width > 0 {
                    applyInspectorWidthSynchronously(layoutModel.inspectorWidth)
                }
            }
        }
    }

    // MARK: - NSSplitViewDelegate Overrides

    public override func splitView(_ splitView: NSSplitView, canCollapseSubview subview: NSView) -> Bool {
        // Strictly block native 0pt collapse for Sidebar and Center; only Inspector collapses.
        // Note: NSSplitViewController may wrap item views in an internal container view on macOS 26,
        // so check both direct identity, descendant relationship, and arrangedSubviews index.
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
                splitView.bounds.width - MainSplitLayoutModel.centerMinWidth - currentInspectorOccupiedWidth()
            )
            let bounded = min(proposedPosition, maxAllowedByCenter)
            if bounded < MainSplitLayoutModel.sidebarSnapThreshold {
                return MainSplitLayoutModel.sidebarNarrowWidth
            }
            return MainSplitLayoutModel.clampExpandedSidebarWidth(bounded)
        }
        if dividerIndex == 1 {
            let totalWidth = splitView.bounds.width
            let inspectorProposed = totalWidth - proposedPosition - splitView.dividerThickness
            let clampedInspector = MainSplitLayoutModel.clampInspectorWidth(inspectorProposed)
            let minDividerX = layoutModel.sidebarWidth + splitView.dividerThickness + MainSplitLayoutModel.centerMinWidth
            let candidateX = totalWidth - clampedInspector - splitView.dividerThickness
            return max(minDividerX, candidateX)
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

        let actualSidebarWidth = sidebarViewController.view.frame.width
        let previousWidth = layoutModel.sidebarWidth
        if actualSidebarWidth < MainSplitLayoutModel.sidebarNarrowWidth - 0.5 || sidebarItem.isCollapsed {
            let snapped = layoutModel.applyProposedSidebarWidth(MainSplitLayoutModel.sidebarNarrowWidth)
            withProgrammaticSplitUpdate {
                sidebarItem.isCollapsed = false
                splitView.setPosition(snapped, ofDividerAt: 0)
            }
            sidebarViewController.updateSidebarGeometry(
                width: snapped,
                isNarrow: true,
                disableAnimation: true
            )
        } else {
            let snapped = layoutModel.applyProposedSidebarWidth(actualSidebarWidth)
            if abs(snapped - actualSidebarWidth) > 0.5 {
                withProgrammaticSplitUpdate {
                    splitView.setPosition(snapped, ofDividerAt: 0)
                }
            }
            let crossedQ3 = MainSplitLayoutModel.didCrossPinnedGridBreakpoint(from: previousWidth, to: snapped)
            if crossedQ3 {
                CATransaction.begin()
                CATransaction.setDisableActions(true)
                sidebarViewController.updateSidebarGeometry(
                    width: snapped,
                    isNarrow: layoutModel.isSidebarNarrow,
                    disableAnimation: true
                )
                CATransaction.commit()
            } else {
                sidebarViewController.updateSidebarGeometry(
                    width: snapped,
                    isNarrow: layoutModel.isSidebarNarrow,
                    disableAnimation: false
                )
            }
        }

        if !inspectorItem.isCollapsed {
            let actualInspectorWidth = inspectorViewController.view.frame.width
            if actualInspectorWidth > 0 {
                let clampedInspector = layoutModel.applyProposedInspectorWidth(actualInspectorWidth)
                if abs(clampedInspector - actualInspectorWidth) > 0.5 {
                    applyInspectorWidth(clampedInspector, animated: false)
                }
            }
        }

        if isDraggingDivider {
            isDraggingDivider = false
            scheduleDebouncedPersist()
        }
    }

    private func scheduleDebouncedPersist() {
        dragPersistTask?.cancel()
        dragPersistTask = Task { @MainActor [weak self] in
            try? await Task.sleep(nanoseconds: 180_000_000)
            guard let self, !Task.isCancelled else { return }
            self.persistLayoutToDefaults()
        }
    }

    // MARK: - Private Helpers

    private func handleDividerDoubleClick(_ dividerIndex: Int) {
        if dividerIndex == 0 {
            let resetWidth = layoutModel.resetSidebarToDefault()
            applySidebarPosition(resetWidth, animated: !FairyAccessibility.shouldReduceMotion)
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
    }

    private func applySidebarPosition(_ width: CGFloat, animated: Bool) {
        let targetWidth = max(MainSplitLayoutModel.sidebarNarrowWidth, width)
        let isNarrow = layoutModel.isSidebarNarrow

        sidebarAnimationGeneration &+= 1
        let gen = sidebarAnimationGeneration
        beginProgrammaticSplitUpdate()
        sidebarItem.canCollapse = false
        sidebarItem.isCollapsed = false

        // Update SwiftUI sidebar geometry BEFORE moving the divider so SwiftUI content
        // never resists shrinking to 92pt or lags when restoring to expanded width.
        sidebarViewController.updateSidebarGeometry(
            width: targetWidth,
            isNarrow: isNarrow,
            disableAnimation: true
        )

        if animated && splitView.window != nil {
            NSAnimationContext.runAnimationGroup { ctx in
                ctx.duration = 0.18
                ctx.timingFunction = CAMediaTimingFunction(name: .easeOut)
                ctx.allowsImplicitAnimation = true
                splitView.setPosition(targetWidth, ofDividerAt: 0)
                splitView.layoutSubtreeIfNeeded()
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
        let targetDividerX = max(
            layoutModel.sidebarWidth + splitView.dividerThickness + MainSplitLayoutModel.centerMinWidth,
            splitView.bounds.width - width - splitView.dividerThickness
        )
        splitView.setPosition(targetDividerX, ofDividerAt: 1)
    }

    private func applyInspectorWidth(_ width: CGFloat, animated: Bool) {
        guard splitView.bounds.width > 0 else { return }
        let targetDividerX = max(
            layoutModel.sidebarWidth + splitView.dividerThickness + MainSplitLayoutModel.centerMinWidth,
            splitView.bounds.width - width - splitView.dividerThickness
        )
        inspectorAnimationGeneration &+= 1
        let gen = inspectorAnimationGeneration
        if animated && splitView.window != nil {
            beginProgrammaticSplitUpdate()
            NSAnimationContext.runAnimationGroup { ctx in
                ctx.duration = 0.18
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

    /// Persists divider widths strictly on mouse-up / command completion (never per drag frame).
    public func persistLayoutToDefaults() {
        defaults.set(Double(layoutModel.lastExpandedSidebarWidth), forKey: Self.sidebarWidthDefaultsKey)
        defaults.set(layoutModel.isSidebarNarrow, forKey: Self.sidebarNarrowDefaultsKey)
        defaults.set(Double(layoutModel.inspectorWidth), forKey: Self.inspectorWidthDefaultsKey)
        defaults.set(layoutModel.isInspectorCollapsed, forKey: Self.inspectorCollapsedDefaultsKey)
    }
}
