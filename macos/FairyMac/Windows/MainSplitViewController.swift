import AppKit
import FairyCore
import Foundation
import QuartzCore

/// Four-state adaptive Inspector presentation mode for `MainWindowController` / `MainSplitViewController`.
public enum MainInspectorPresentationMode: Sendable, Equatable {
    case closed
    case splitInline
    case splitExpanded(savedFrame: CGRect, userResized: Bool)
    case overlayDrawer
}

/// Deterministic decision returned by `MainSplitLayoutModel` when opening or closing the Inspector.
public struct MainInspectorLayoutDecision: Sendable, Equatable {
    public let mode: MainInspectorPresentationMode
    public let targetWindowFrame: CGRect
    public let isSplitItemCollapsed: Bool
    public let inspectorWidth: CGFloat
}

/// Deterministic layout & threshold model for Fairy's three-column `MainSplitViewController`.
/// Extracted as a pure value type so unit tests can assert every UI&UX Q1/Q3/split invariant directly.
public struct MainSplitLayoutModel: Sendable, Equatable {
    public static let sidebarDefaultWidth: CGFloat = 264
    public static let sidebarMinExpandedWidth: CGFloat = 240
    public static let sidebarMaxExpandedWidth: CGFloat = 400
    public static let sidebarNarrowWidth: CGFloat = 92
    public static let sidebarSnapThreshold: CGFloat = 148
    public static let sidebarTopSafeArea: CGFloat = 44
    public static let dividerHitTopInset: CGFloat = 32

    public static let centerMinWidth: CGFloat = 424
    public static let minimumWindowWidth: CGFloat = 760

    public static let inspectorDefaultWidth: CGFloat = 320
    public static let inspectorMinWidth: CGFloat = 280
    public static let inspectorMaxWidth: CGFloat = 400
    public static let inspectorAutoCollapseWindowWidth: CGFloat = 1080
    public static let inspectorOverlayDrawerWidth: CGFloat = 300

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
    private var expandedTargetWidth: CGFloat = 0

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

    /// Double-click sidebar divider resets to default `264pt` expanded width.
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

    /// Opens the Inspector adaptively based on window width, screen visible area, and full-screen status:
    /// 1. `>= 1080pt` -> `.splitInline` in place without resizing the window.
    /// 2. `< 1080pt`, non-fullscreen, and `screenVisibleFrame` fits `requiredWidth` -> `.splitExpanded`
    ///    expanding rightward (clamping inside `screenVisibleFrame`) and recording `savedFrame`.
    /// 3. Constrained screen or full-screen -> `.overlayDrawer` (`300pt` right drawer keeping center `>= 424pt`).
    public mutating func openInspector(
        currentFrame: CGRect,
        screenVisibleFrame: CGRect,
        isFullScreen: Bool = false
    ) -> MainInspectorLayoutDecision {
        let inlineThreshold = Self.inspectorAutoCollapseWindowWidth
        if currentFrame.width >= inlineThreshold {
            inspectorPresentationMode = .splitInline
            expandedTargetWidth = 0
            userPrefersInspectorOpen = true
            isInspectorCollapsed = false
            return MainInspectorLayoutDecision(
                mode: .splitInline,
                targetWindowFrame: currentFrame,
                isSplitItemCollapsed: false,
                inspectorWidth: inspectorWidth
            )
        }

        // Account for two 0.5pt vertical split dividers (1.0pt total) alongside all three columns.
        let dividerAllowance: CGFloat = 1.0
        let requiredWidth = max(
            inlineThreshold,
            max(
                currentFrame.width + inspectorWidth,
                sidebarWidth + Self.centerMinWidth + inspectorWidth + dividerAllowance
            )
        )
        if !isFullScreen && screenVisibleFrame.width >= requiredWidth {
            var expandedFrame = currentFrame
            expandedFrame.size.width = requiredWidth
            if expandedFrame.maxX > screenVisibleFrame.maxX {
                expandedFrame.origin.x = max(
                    screenVisibleFrame.minX,
                    screenVisibleFrame.maxX - requiredWidth
                )
            }
            inspectorPresentationMode = .splitExpanded(savedFrame: currentFrame, userResized: false)
            expandedTargetWidth = expandedFrame.width
            userPrefersInspectorOpen = true
            isInspectorCollapsed = false
            return MainInspectorLayoutDecision(
                mode: inspectorPresentationMode,
                targetWindowFrame: expandedFrame,
                isSplitItemCollapsed: false,
                inspectorWidth: inspectorWidth
            )
        }

        inspectorPresentationMode = .overlayDrawer
        expandedTargetWidth = 0
        userPrefersInspectorOpen = true
        isInspectorCollapsed = true
        return MainInspectorLayoutDecision(
            mode: .overlayDrawer,
            targetWindowFrame: currentFrame,
            isSplitItemCollapsed: true,
            inspectorWidth: Self.inspectorOverlayDrawerWidth
        )
    }

    /// Closes the Inspector and restores `savedFrame` (`origin.x` and `width`) when auto-expanded
    /// and not manually resized by the user.
    public mutating func closeInspector(
        currentFrame: CGRect,
        screenVisibleFrame: CGRect
    ) -> MainInspectorLayoutDecision {
        var restoredFrame = currentFrame
        if case .splitExpanded(let savedFrame, let userResized) = inspectorPresentationMode, !userResized {
            let clampedWidth = max(
                Self.minimumWindowWidth,
                min(savedFrame.width, screenVisibleFrame.width)
            )
            let minX = screenVisibleFrame.minX
            let maxX = max(minX, screenVisibleFrame.maxX - clampedWidth)
            let clampedX = min(maxX, max(minX, savedFrame.origin.x))
            restoredFrame.size.width = clampedWidth
            restoredFrame.origin.x = clampedX
        }
        inspectorPresentationMode = .closed
        expandedTargetWidth = 0
        userPrefersInspectorOpen = false
        isInspectorCollapsed = true
        return MainInspectorLayoutDecision(
            mode: .closed,
            targetWindowFrame: restoredFrame,
            isSplitItemCollapsed: true,
            inspectorWidth: 0
        )
    }

    /// Falls back cleanly to `.overlayDrawer` when OS tiling / Stage Manager / window maxSize
    /// truncates a programmatic expansion below the inline threshold (`< 1079pt`).
    public mutating func fallbackToOverlayDrawer() {
        inspectorPresentationMode = .overlayDrawer
        expandedTargetWidth = 0
        userPrefersInspectorOpen = true
        isInspectorCollapsed = true
    }

    /// Reacts to window resize events while the Inspector is open:
    /// - Non-programmatic width resize (> 1pt delta) while `.splitExpanded` and still `>= 1080pt` marks `userResized = true`.
    /// - Height-only resize (width delta `<= 1pt`) preserves existing `userResized` state.
    /// - Narrowing below `1080pt` while open seamlessly transitions to `.overlayDrawer`.
    /// - Widening back to `>= 1080pt` while in `.overlayDrawer` seamlessly transitions to `.splitInline`.
    @discardableResult
    public mutating func handleWindowResize(
        newFrame: CGRect,
        isProgrammatic: Bool
    ) -> MainInspectorPresentationMode {
        guard !isProgrammatic else { return inspectorPresentationMode }
        switch inspectorPresentationMode {
        case .closed:
            return .closed
        case .splitExpanded(let savedFrame, let userResized):
            if newFrame.width < Self.inspectorAutoCollapseWindowWidth {
                inspectorPresentationMode = .overlayDrawer
                expandedTargetWidth = 0
            } else if expandedTargetWidth > 0 && abs(newFrame.width - expandedTargetWidth) <= 1.0 {
                // Height-only drag: preserve existing userResized flag so closing still restores saved width.
                inspectorPresentationMode = .splitExpanded(savedFrame: savedFrame, userResized: userResized)
            } else {
                inspectorPresentationMode = .splitExpanded(savedFrame: savedFrame, userResized: true)
                expandedTargetWidth = newFrame.width
            }
        case .splitInline:
            if newFrame.width < Self.inspectorAutoCollapseWindowWidth {
                inspectorPresentationMode = .overlayDrawer
            }
        case .overlayDrawer:
            if newFrame.width >= Self.inspectorAutoCollapseWindowWidth {
                inspectorPresentationMode = .splitInline
            }
        }
        isInspectorCollapsed = (inspectorPresentationMode == .closed || inspectorPresentationMode == .overlayDrawer)
        return inspectorPresentationMode
    }

    /// Evaluates initial or container-width-driven inspector layout.
    /// When closed on startup with persisted `userPrefersInspectorOpen`, opens inline at `>= 1080pt`;
    /// when already open, delegates to `handleWindowResize` to transition seamlessly between inline and drawer.
    @discardableResult
    public mutating func evaluateWindowWidth(_ windowWidth: CGFloat) -> Bool {
        if inspectorPresentationMode == .closed {
            if windowWidth >= Self.inspectorAutoCollapseWindowWidth && userPrefersInspectorOpen {
                inspectorPresentationMode = .splitInline
                isInspectorCollapsed = false
            } else {
                isInspectorCollapsed = true
            }
            return isInspectorCollapsed
        }
        _ = handleWindowResize(
            newFrame: CGRect(x: 0, y: 0, width: windowWidth, height: 760),
            isProgrammatic: false
        )
        return isInspectorCollapsed
    }

    /// Synchronizes `isInspectorCollapsed` with the real AppKit `NSSplitViewItem.isCollapsed`
    /// state when not presenting in `.overlayDrawer`.
    public mutating func syncInspectorCollapsed(_ collapsed: Bool) {
        guard inspectorPresentationMode != .overlayDrawer else { return }
        isInspectorCollapsed = collapsed
        if collapsed {
            inspectorPresentationMode = .closed
        } else if inspectorPresentationMode == .closed {
            inspectorPresentationMode = .splitInline
        }
    }

    /// Convenience toggle for pure value-type callers & unit tests without an active screen frame.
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
/// `top = 32pt` drag hit-zone inset so top-left traffic lights are never occluded.
/// Uses an `NSClickGestureRecognizer` (instead of overriding `mouseDown:`) to handle
/// divider double-click reset without disabling AppKit's native SplitView gesture recognizers.
@MainActor
public final class FairySplitView: NSSplitView {
    public var onDoubleClickDivider: ((Int) -> Void)?
    public var onLayout: (() -> Void)?
    public weak var overlayScrimView: NSView?
    public weak var overlayDrawerView: NSView?
    public var isOverlayActive: Bool = false {
        didSet {
            if oldValue != isOverlayActive {
                window?.invalidateCursorRects(for: self)
            }
        }
    }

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

    public override func layout() {
        super.layout()
        onLayout?()
    }

    public override func resetCursorRects() {
        if isOverlayActive {
            discardCursorRects()
            return
        }
        super.resetCursorRects()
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
        guard !isOverlayActive else { return }
        let local = gesture.location(in: self)
        guard local.y >= MainSplitLayoutModel.dividerHitTopInset else { return }
        if let dividerIdx = hitDividerIndex(at: local) {
            onDoubleClickDivider?(dividerIdx)
        }
    }

    public override func hitTest(_ point: NSPoint) -> NSView? {
        let local = convert(point, from: superview)
        if isOverlayActive {
            if let drawer = overlayDrawerView, !drawer.isHidden, drawer.frame.contains(local) {
                return drawer.hitTest(local)
            }
            if let scrim = overlayScrimView, !scrim.isHidden, scrim.frame.contains(local) {
                return scrim.hitTest(local) ?? scrim
            }
            return nil
        }
        if local.y < MainSplitLayoutModel.dividerHitTopInset {
            // Pass through to child subviews inside the top 32pt strip so dividers never block traffic lights
            // or frontmost overlay drawer/scrim controls.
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
/// - Column 0: `SidebarViewController` (`264pt` default, `[240, 400pt]`, `<148pt` snap to `92pt`)
/// - Column 1: `ChatSplitPaneController` (`>= 424pt`, `.defaultLow` holding priority)
/// - Column 2: `InspectorInlineSlotViewController` hosting `InspectorShellViewController` (`320pt` default,
///   `[280, 400pt]` inline at `>= 1080pt`; on `< 1080pt`, auto-expands window rightward or opens a `300pt`
///   right-edge overlay drawer with translucent scrim and click-outside/`Esc` dismissal).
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

    /// Optional testing overrides to deterministically exercise screen-constrained, full-screen,
    /// and OS-clamped window-expansion drawer fallback paths.
    public var screenVisibleFrameOverrideForTesting: CGRect?
    public var isFullScreenOverrideForTesting: Bool?
    public var windowFrameApplierOverrideForTesting: ((NSWindow, CGRect) -> Void)?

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
    private nonisolated let languageCoordinator: LanguageCoordinator
    private nonisolated(unsafe) var languageObserverID: UUID?
    private let inlineSlotViewController = InspectorInlineSlotViewController()
    private let overlayScrimView = InspectorOverlayScrimView()
    private let overlayDrawerContainer = InspectorOverlayDrawerContainerView()

    private var sidebarItem: NSSplitViewItem!
    private var chatItem: NSSplitViewItem!
    private var inspectorItem: NSSplitViewItem!
    private var isDraggingDivider: Bool = false
    private var programmaticSplitUpdateDepth: Int = 0
    private var programmaticWindowResizeDepth: Int = 0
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
    var isOverlayDrawerVisibleForTesting: Bool { !overlayDrawerContainer.isHidden }
    var isOverlayScrimVisibleForTesting: Bool { !overlayScrimView.isHidden }
    var overlayDrawerFrameForTesting: NSRect { overlayDrawerContainer.frame }
    var overlayScrimViewForTesting: NSView { overlayScrimView }
    var overlayDrawerContainerForTesting: NSView { overlayDrawerContainer }
    var inlineSlotViewControllerForTesting: NSViewController { inlineSlotViewController }
    var isSplitViewOverlayActiveForTesting: Bool { (splitView as? FairySplitView)?.isOverlayActive ?? false }

    public init(
        session: AppSessionController,
        workspaceStore: WorkspaceStore,
        defaults: UserDefaults = .standard
    ) {
        self.session = session
        self.workspaceStore = workspaceStore
        self.defaults = defaults
        self.languageCoordinator = session.languageCoordinator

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
        customSplit.arrangesAllSubviews = false
        customSplit.onDoubleClickDivider = { [weak self] dividerIdx in
            self?.handleDividerDoubleClick(dividerIdx)
        }
        customSplit.onLayout = { [weak self] in
            self?.layoutOverlayViewsIfNeeded()
        }
        self.splitView = customSplit

        configureSplitItems()
        configureOverlayViews()
        wireCallbacks()

        languageObserverID = session.languageCoordinator.registerSurfaceObserver(.mainWindow) { [weak self] l10n in
            self?.overlayScrimView.setDismissAccessibilityLabel(l10n.localized("inspector.close_tooltip"))
        }
    }

    deinit {
        if let observerID = languageObserverID {
            let coordinator = languageCoordinator
            Task { @MainActor in
                coordinator.removeSurfaceObserver(id: observerID)
            }
        }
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

        // Inspector item permanently owns the lightweight slot controller so its root view is
        // never detached from NSSplitView when reparenting the Inspector into the overlay drawer.
        inspectorItem = NSSplitViewItem(viewController: inlineSlotViewController)
        inspectorItem.canCollapse = true
        inspectorItem.holdingPriority = sideColumnHoldingPriority
        inspectorItem.minimumThickness = MainSplitLayoutModel.inspectorMinWidth
        inspectorItem.maximumThickness = MainSplitLayoutModel.inspectorMaxWidth
        inspectorItem.isCollapsed = layoutModel.isInspectorCollapsed
        addSplitViewItem(inspectorItem)

        if !layoutModel.isInspectorCollapsed {
            inlineSlotViewController.attach(inspectorViewController)
        }
    }

    private func configureOverlayViews() {
        overlayScrimView.isHidden = true
        overlayScrimView.setDismissAccessibilityLabel(session.languageCoordinator.localized("inspector.close_tooltip"))
        overlayScrimView.onDismissTapped = { [weak self] in
            self?.setInspectorOpen(false)
        }
        splitView.addSubview(overlayScrimView)

        overlayDrawerContainer.isHidden = true
        splitView.addSubview(overlayDrawerContainer)

        if let customSplit = splitView as? FairySplitView {
            customSplit.overlayScrimView = overlayScrimView
            customSplit.overlayDrawerView = overlayDrawerContainer
            customSplit.isOverlayActive = (layoutModel.inspectorPresentationMode == .overlayDrawer)
        }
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
        layoutOverlayViewsIfNeeded()
    }

    // MARK: - Public Split Commands

    public func toggleSidebar() {
        let targetWidth = layoutModel.toggleSidebar()
        applySidebarPosition(targetWidth, animated: !FairyAccessibility.shouldReduceMotion)
        persistLayoutToDefaults()
    }

    public func toggleInspector() {
        // Reconcile layoutModel with real AppKit split item state when not in overlayDrawer mode
        // so the very first Cmd+I or pill click always flips visible state.
        if layoutModel.inspectorPresentationMode != .overlayDrawer
            && inspectorItem.isCollapsed != layoutModel.isInspectorCollapsed
        {
            layoutModel.syncInspectorCollapsed(inspectorItem.isCollapsed)
        }
        setInspectorOpen(!layoutModel.isInspectorOpen)
    }

    public func setInspectorOpen(
        _ open: Bool,
        screenVisibleFrameOverride: CGRect? = nil,
        isFullScreenOverride: Bool? = nil
    ) {
        if layoutModel.inspectorPresentationMode != .overlayDrawer
            && inspectorItem.isCollapsed != layoutModel.isInspectorCollapsed
        {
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

        let visibleFrame = screenVisibleFrameOverride
            ?? screenVisibleFrameOverrideForTesting
            ?? view.window?.screen?.visibleFrame
            ?? NSScreen.main?.visibleFrame
            ?? CGRect(x: 0, y: 0, width: 1440, height: 900)
        let isFullScreen = isFullScreenOverride
            ?? isFullScreenOverrideForTesting
            ?? (view.window?.styleMask.contains(.fullScreen) ?? false)

        let previousMode = layoutModel.inspectorPresentationMode
        let savedSidebarWidth = layoutModel.sidebarWidth
        let savedSidebarNarrow = layoutModel.isSidebarNarrow

        let decision: MainInspectorLayoutDecision
        if open {
            guard !layoutModel.isInspectorOpen else { return }
            decision = layoutModel.openInspector(
                currentFrame: currentFrame,
                screenVisibleFrame: visibleFrame,
                isFullScreen: isFullScreen
            )

            var didResizeWindow = false
            withProgrammaticSplitUpdate {
                didResizeWindow = applyWindowFrameIfNeeded(decision.targetWindowFrame)
            }

            // [P2-4] If OS tiling / Stage Manager / maxSize clamped the expanded frame below 1079pt,
            // fall back cleanly to the 300pt right overlay drawer instead of squeezing columns.
            if case .splitExpanded = layoutModel.inspectorPresentationMode,
               let window = view.window,
               window.frame.width < MainSplitLayoutModel.inspectorAutoCollapseWindowWidth - 1.0
            {
                layoutModel.fallbackToOverlayDrawer()
            }

            let effectiveMode = layoutModel.inspectorPresentationMode
            let effectiveCollapsed = layoutModel.isInspectorCollapsed
            attachInspectorForCurrentMode()
            applySplitInspectorCollapsed(
                effectiveCollapsed,
                animated: !didResizeWindow && effectiveMode != .overlayDrawer
            )
            if didResizeWindow && effectiveMode != .overlayDrawer {
                withProgrammaticSplitUpdate {
                    splitView.setPosition(savedSidebarWidth, ofDividerAt: 0)
                    applyInspectorWidthSynchronously(layoutModel.inspectorWidth)
                    splitView.layoutSubtreeIfNeeded()
                }
                sidebarViewController.updateSidebarGeometry(
                    width: savedSidebarWidth,
                    isNarrow: savedSidebarNarrow,
                    disableAnimation: true
                )
            }
        } else {
            guard layoutModel.isInspectorOpen else { return }
            decision = layoutModel.closeInspector(
                currentFrame: currentFrame,
                screenVisibleFrame: visibleFrame
            )

            let willResizeWindow = needsWindowFrameChange(decision.targetWindowFrame)
            if willResizeWindow {
                // [P1-1] Collapse the inline split item FIRST inside programmatic guard to release
                // the 3-column min-width constraint BEFORE shrinking the window back to its saved width,
                // then restore divider 0 to exact savedSidebarWidth so the sidebar is never squished.
                withProgrammaticSplitUpdate {
                    attachInspectorForCurrentMode()
                    applySplitInspectorCollapsed(true, animated: false)
                    _ = applyWindowFrameIfNeeded(decision.targetWindowFrame)
                    splitView.setPosition(savedSidebarWidth, ofDividerAt: 0)
                    splitView.layoutSubtreeIfNeeded()
                }
                sidebarViewController.updateSidebarGeometry(
                    width: savedSidebarWidth,
                    isNarrow: savedSidebarNarrow,
                    disableAnimation: true
                )
            } else if previousMode == .splitInline
                && !FairyAccessibility.shouldReduceMotion
                && splitView.window != nil
            {
                // [P2-5] Defer detaching the inline Inspector view until the 0.18s collapse animation finishes
                // so the collapsing slot never flashes blank.
                overlayDrawerContainer.clearHostedView(inspectorViewController.view)
                overlayScrimView.isHidden = true
                overlayDrawerContainer.isHidden = true
                applySplitInspectorCollapsed(true, animated: true) { [weak self] in
                    guard let self, self.layoutModel.inspectorPresentationMode == .closed else { return }
                    self.detachClosedInspectorViews()
                }
            } else {
                attachInspectorForCurrentMode()
                applySplitInspectorCollapsed(true, animated: false)
            }
        }

        updateSplitViewOverlayInteractionState()
        layoutOverlayViewsIfNeeded()
        persistLayoutToDefaults()
    }

    public func setInspectorCollapsed(_ collapsed: Bool, userInitiated: Bool) {
        _ = userInitiated
        setInspectorOpen(!collapsed)
    }

    public func handleWindowDidResize(_ newFrame: CGRect) {
        guard newFrame.width > 0 else { return }
        guard programmaticWindowResizeDepth == 0 else {
            layoutOverlayViewsIfNeeded()
            return
        }

        let previousMode = layoutModel.inspectorPresentationMode
        let updatedMode = layoutModel.handleWindowResize(newFrame: newFrame, isProgrammatic: false)
        if updatedMode != previousMode {
            attachInspectorForCurrentMode()
            let shouldCollapseSplitItem = (updatedMode == .closed || updatedMode == .overlayDrawer)
            if inspectorItem.isCollapsed != shouldCollapseSplitItem {
                inspectorAnimationGeneration &+= 1
                withProgrammaticSplitUpdate {
                    inspectorItem.isCollapsed = shouldCollapseSplitItem
                    if !shouldCollapseSplitItem && splitView.bounds.width > 0 {
                        applyInspectorWidthSynchronously(layoutModel.inspectorWidth)
                    }
                    splitView.layoutSubtreeIfNeeded()
                }
            }
            updateSplitViewOverlayInteractionState()
            persistLayoutToDefaults()
        }
        layoutOverlayViewsIfNeeded()
    }

    public func handleContainerWidthChanged(_ containerWidth: CGFloat) {
        guard containerWidth > 0 else { return }
        let frame = view.window?.frame ?? CGRect(x: 0, y: 0, width: containerWidth, height: 760)
        handleWindowDidResize(CGRect(x: frame.origin.x, y: frame.origin.y, width: containerWidth, height: frame.height))
    }

    private func needsWindowFrameChange(_ targetFrame: CGRect) -> Bool {
        guard let window = view.window else { return false }
        let deltaX = abs(targetFrame.origin.x - window.frame.origin.x)
        let deltaW = abs(targetFrame.size.width - window.frame.size.width)
        return deltaX > 0.5 || deltaW > 0.5
    }

    private func applyWindowFrameIfNeeded(_ targetFrame: CGRect) -> Bool {
        guard let window = view.window, needsWindowFrameChange(targetFrame) else { return false }

        programmaticWindowResizeDepth += 1
        defer { programmaticWindowResizeDepth = max(0, programmaticWindowResizeDepth - 1) }

        if let override = windowFrameApplierOverrideForTesting {
            override(window, targetFrame)
        } else {
            let isRunningUnitTests = ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] != nil
            let shouldAnimate = !FairyAccessibility.shouldReduceMotion && !isRunningUnitTests
            window.setFrame(targetFrame, display: true, animate: shouldAnimate)
        }
        return true
    }

    private func detachClosedInspectorViews() {
        overlayDrawerContainer.clearHostedView(inspectorViewController.view)
        inlineSlotViewController.detach(inspectorViewController)
        if inspectorViewController.parent === self {
            inspectorViewController.removeFromParent()
        }
        overlayScrimView.isHidden = true
        overlayDrawerContainer.isHidden = true
    }

    private func updateSplitViewOverlayInteractionState() {
        (splitView as? FairySplitView)?.isOverlayActive = (layoutModel.inspectorPresentationMode == .overlayDrawer)
    }

    private func attachInspectorForCurrentMode() {
        switch layoutModel.inspectorPresentationMode {
        case .closed:
            detachClosedInspectorViews()

        case .splitInline, .splitExpanded:
            overlayDrawerContainer.clearHostedView(inspectorViewController.view)
            overlayScrimView.isHidden = true
            overlayDrawerContainer.isHidden = true
            inlineSlotViewController.attach(inspectorViewController)

        case .overlayDrawer:
            inlineSlotViewController.detach(inspectorViewController)
            if inspectorViewController.parent !== self {
                inspectorViewController.removeFromParent()
                addChild(inspectorViewController)
            }
            _ = inspectorViewController.view
            overlayDrawerContainer.hostInspectorView(inspectorViewController.view)
            overlayScrimView.isHidden = false
            overlayDrawerContainer.isHidden = false
            ensureOverlayViewsFrontmost()
            // [P2-5] Move first responder out of obscured chat/composer behind the scrim.
            if let window = view.window,
               let responderView = window.firstResponder as? NSView,
               !responderView.isDescendant(of: overlayDrawerContainer)
            {
                window.makeFirstResponder(overlayDrawerContainer)
            }
        }
    }

    private func ensureOverlayViewsFrontmost() {
        // [P2-2] Avoid unconditional subview re-insertion during layout() passes when already frontmost.
        let subs = splitView.subviews
        if subs.count >= 2
            && subs[subs.count - 2] === overlayScrimView
            && subs[subs.count - 1] === overlayDrawerContainer
        {
            return
        }
        if overlayScrimView.superview !== splitView {
            splitView.addSubview(overlayScrimView)
        } else {
            splitView.addSubview(overlayScrimView, positioned: .above, relativeTo: nil)
        }
        if overlayDrawerContainer.superview !== splitView {
            splitView.addSubview(overlayDrawerContainer)
        } else {
            splitView.addSubview(overlayDrawerContainer, positioned: .above, relativeTo: overlayScrimView)
        }
    }

    private func layoutOverlayViewsIfNeeded() {
        guard layoutModel.inspectorPresentationMode == .overlayDrawer else { return }
        let bounds = splitView.bounds
        guard bounds.width > 0, bounds.height > 0 else { return }

        ensureOverlayViewsFrontmost()
        overlayScrimView.frame = bounds
        let drawerW = min(MainSplitLayoutModel.inspectorOverlayDrawerWidth, max(240, bounds.width - 40))
        overlayDrawerContainer.frame = NSRect(
            x: bounds.width - drawerW,
            y: 0,
            width: drawerW,
            height: bounds.height
        )
        overlayDrawerContainer.layoutHostedView()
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
                    onCompleted?()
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
        layoutOverlayViewsIfNeeded()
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

        if !inspectorItem.isCollapsed && layoutModel.inspectorPresentationMode != .overlayDrawer {
            let actualInspectorWidth = inlineSlotViewController.view.frame.width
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
        attachInspectorForCurrentMode()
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
        updateSplitViewOverlayInteractionState()
        layoutOverlayViewsIfNeeded()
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
