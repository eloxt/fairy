import AppKit
import FairyCore
import Observation
import QuartzCore

/// Deterministic UI&UX Q7 layout calculator for single-bot popout window Inspector presentation.
/// Rules:
/// - Default popout window: `760x680pt`, minimum `520x520pt`, cascade `(+28, -28)`.
/// - When opening Inspector on a popout window narrower than `820pt`:
///   1. If `screenVisibleFrame` can accommodate expanding the window by `300pt` while keeping chat `>= 424pt`,
///      auto-expand the window and record `savedPreExpansionFrame` so closing restores original width.
///   2. Otherwise, fall back to a `300pt` right-edge Overlay Drawer (`0.5pt` left hairline + shadow + click-outside/`Esc`)
///      so the chat column is NEVER compressed below `424pt`.
/// - When window width `>= 820pt`, open side-by-side inline (`300pt`) without resizing the window.
public struct PopoutInspectorLayoutModel: Sendable, Equatable {
    public static let defaultWindowSize = NSSize(width: 760, height: 680)
    public static let minimumWindowSize = NSSize(width: 520, height: 520)
    public static let cascadeOffset = CGSize(width: 28, height: -28)
    public static let inlineThresholdWidth: CGFloat = 820
    public static let inspectorWidth: CGFloat = 300
    public static let minimumChatWidth: CGFloat = MainSplitLayoutModel.centerMinWidth // 424pt

    public enum PresentationMode: Sendable, Equatable {
        case closed
        case splitInline
        case splitExpanded(savedFrame: CGRect, userResized: Bool)
        case overlayDrawer
    }

    public struct LayoutDecision: Sendable, Equatable {
        public let mode: PresentationMode
        public let targetWindowFrame: CGRect
        public let resultingChatWidth: CGFloat
        public let inspectorWidth: CGFloat
    }

    public private(set) var mode: PresentationMode = .closed

    public init(mode: PresentationMode = .closed) {
        self.mode = mode
    }

    public var isInspectorOpen: Bool {
        mode != .closed
    }

    /// Computes and transitions to the appropriate open presentation mode for `currentFrame` within `screenVisibleFrame`.
    public mutating func openInspector(
        currentFrame: CGRect,
        screenVisibleFrame: CGRect
    ) -> LayoutDecision {
        // Case 1: Wide enough (>= 820pt) -> inline side-by-side without resizing window.
        if currentFrame.width >= Self.inlineThresholdWidth {
            mode = .splitInline
            return LayoutDecision(
                mode: .splitInline,
                targetWindowFrame: currentFrame,
                resultingChatWidth: currentFrame.width - Self.inspectorWidth,
                inspectorWidth: Self.inspectorWidth
            )
        }

        // Case 2: Narrower than 820pt -> attempt to auto-expand window if screen visibleFrame allows.
        let requiredExpandedWidth = max(
            currentFrame.width + Self.inspectorWidth,
            Self.minimumChatWidth + Self.inspectorWidth
        )
        if screenVisibleFrame.width >= requiredExpandedWidth {
            var expandedFrame = currentFrame
            expandedFrame.size.width = requiredExpandedWidth
            // Keep expanded window fully inside visibleFrame horizontally.
            if expandedFrame.maxX > screenVisibleFrame.maxX {
                expandedFrame.origin.x = max(
                    screenVisibleFrame.minX,
                    screenVisibleFrame.maxX - requiredExpandedWidth
                )
            }
            mode = .splitExpanded(savedFrame: currentFrame, userResized: false)
            return LayoutDecision(
                mode: mode,
                targetWindowFrame: expandedFrame,
                resultingChatWidth: expandedFrame.width - Self.inspectorWidth,
                inspectorWidth: Self.inspectorWidth
            )
        }

        // Case 3: Screen cannot fit expanded width -> 300pt right Overlay Drawer (chat stays >= 424pt).
        mode = .overlayDrawer
        return LayoutDecision(
            mode: .overlayDrawer,
            targetWindowFrame: currentFrame,
            resultingChatWidth: currentFrame.width,
            inspectorWidth: Self.inspectorWidth
        )
    }

    /// Reacts to user or programmatic window resizes while the Inspector is open:
    /// - Dragging below `820pt` switches inline/expanded modes into `.overlayDrawer` so chat stays `>= 424pt`.
    /// - Widening back to `>= 820pt` transitions `.overlayDrawer` back into `.splitInline`.
    /// - Manually resizing while `.splitExpanded` marks `userResized = true` so closing respects the user's new size.
    @discardableResult
    public mutating func handleWindowResize(
        newFrame: CGRect,
        isProgrammatic: Bool
    ) -> PresentationMode {
        guard mode != .closed else { return .closed }
        guard !isProgrammatic else { return mode }

        switch mode {
        case .closed:
            return .closed
        case .splitExpanded(let savedFrame, _):
            if newFrame.width < Self.inlineThresholdWidth {
                mode = .overlayDrawer
            } else {
                mode = .splitExpanded(savedFrame: savedFrame, userResized: true)
            }
        case .splitInline:
            if newFrame.width < Self.inlineThresholdWidth {
                mode = .overlayDrawer
            }
        case .overlayDrawer:
            if newFrame.width >= Self.inlineThresholdWidth {
                mode = .splitInline
            }
        }
        return mode
    }

    /// Closes the Inspector and restores the full pre-expansion frame (`origin.x` + `width`) if auto-expanded
    /// and not manually resized by the user.
    public mutating func closeInspector(
        currentFrame: CGRect,
        screenVisibleFrame: CGRect
    ) -> LayoutDecision {
        var restoredFrame = currentFrame
        if case .splitExpanded(let savedFrame, let userResized) = mode, !userResized {
            let clampedWidth = max(Self.minimumWindowSize.width, min(savedFrame.width, screenVisibleFrame.width))
            let minX = screenVisibleFrame.minX
            let maxX = max(minX, screenVisibleFrame.maxX - clampedWidth)
            let clampedX = min(maxX, max(minX, savedFrame.origin.x))
            restoredFrame.size.width = clampedWidth
            restoredFrame.origin.x = clampedX
        }
        mode = .closed
        return LayoutDecision(
            mode: .closed,
            targetWindowFrame: restoredFrame,
            resultingChatWidth: restoredFrame.width,
            inspectorWidth: 0
        )
    }
}

/// Pure cascade origin calculator for opening multiple popout bot windows (`+28pt X, -28pt Y`).
public enum PopoutWindowCascadeCalculator {
    public static func frame(
        cascadeIndex: Int,
        anchorFrame: CGRect?,
        screenVisibleFrame: CGRect,
        windowSize: CGSize = PopoutInspectorLayoutModel.defaultWindowSize
    ) -> CGRect {
        let clampedW = min(windowSize.width, screenVisibleFrame.width)
        let clampedH = min(windowSize.height, screenVisibleFrame.height)
        let baseX: CGFloat
        let baseY: CGFloat
        if let anchor = anchorFrame {
            baseX = anchor.minX + 36
            baseY = anchor.maxY - clampedH - 36
        } else {
            baseX = screenVisibleFrame.midX - clampedW * 0.5
            baseY = screenVisibleFrame.midY - clampedH * 0.5
        }

        let step = max(0, cascadeIndex)
        let rawX = baseX + CGFloat(step) * PopoutInspectorLayoutModel.cascadeOffset.width
        let rawY = baseY + CGFloat(step) * PopoutInspectorLayoutModel.cascadeOffset.height

        let minX = screenVisibleFrame.minX + 12
        let maxX = max(minX, screenVisibleFrame.maxX - clampedW - 12)
        let minY = screenVisibleFrame.minY + 12
        let maxY = max(minY, screenVisibleFrame.maxY - clampedH - 12)

        let finalX = min(maxX, max(minX, rawX))
        let finalY = min(maxY, max(minY, rawY))
        return CGRect(x: finalX, y: finalY, width: clampedW, height: clampedH)
    }
}

/// Standalone single-bot popout window (`760x680pt`, min `520x520pt`, no sidebar).
/// Shares the exact same `BotThreadState` in `workspaceStore.threadStore` as `MainWindowController`
/// and implements UI&UX Q7 `<820pt` Inspector expansion / `300pt` overlay drawer fallback.
@MainActor
public final class PopoutBotWindowController: NSWindowController, NSWindowDelegate {
    public let botID: String
    public let session: AppSessionController
    public let workspaceStore: WorkspaceStore
    public let chatPaneController: ChatSplitPaneController
    public let inspectorViewController: InspectorShellViewController

    public private(set) var inspectorLayoutModel = PopoutInspectorLayoutModel()
    public var onWindowClosed: ((String) -> Void)?

    private let contentRootView = PopoutContentContainerView()
    private let splitDividerLine = NSView()
    private let overlayScrimView = PopoutOverlayScrimView()
    private let overlayDrawerContainer = PopoutOverlayDrawerContainerView()

    private nonisolated let languageCoordinator: LanguageCoordinator
    private nonisolated(unsafe) var languageObserverID: UUID?
    private var isObservationActive: Bool = false
    private var isProgrammaticFrameUpdate: Bool = false
    private var didNotifyWindowClosed: Bool = false

    public init(
        botID: String,
        session: AppSessionController,
        workspaceStore: WorkspaceStore,
        initialFrame: CGRect? = nil
    ) {
        self.botID = botID
        self.session = session
        self.workspaceStore = workspaceStore
        self.languageCoordinator = session.languageCoordinator
        self.chatPaneController = ChatSplitPaneController(
            session: session,
            workspaceStore: workspaceStore,
            fixedBotID: botID
        )
        self.inspectorViewController = InspectorShellViewController(
            session: session,
            workspaceStore: workspaceStore,
            fixedBotID: botID
        )

        let rect = initialFrame ?? CGRect(origin: .zero, size: PopoutInspectorLayoutModel.defaultWindowSize)
        let window = PopoutEscapeAwareWindow(
            contentRect: rect,
            styleMask: [.titled, .closable, .miniaturizable, .resizable, .fullSizeContentView],
            backing: .buffered,
            defer: false
        )
        window.title = workspaceStore.bot(for: botID)?.name ?? session.languageCoordinator.localized("app.name")
        window.titleVisibility = .hidden
        window.titlebarAppearsTransparent = true
        window.isMovableByWindowBackground = false
        window.tabbingMode = .disallowed
        window.minSize = PopoutInspectorLayoutModel.minimumWindowSize
        window.backgroundColor = FairyTheme.surfaceCanvasNS
        window.isReleasedWhenClosed = false

        super.init(window: window)
        window.delegate = self
        window.onEscapeKey = { [weak self] in
            guard let self else { return false }
            if self.inspectorLayoutModel.mode == .overlayDrawer {
                self.setInspectorOpen(false)
                return true
            }
            return false
        }

        setupContentHierarchy(in: window)
        wireCallbacks()
        startObservingBotMetadata()

        languageObserverID = session.languageCoordinator.registerSurfaceObserver(.popoutWindows) { [weak self] l10n in
            guard let self else { return }
            self.window?.title = self.workspaceStore.bot(for: self.botID)?.name ?? l10n.localized("app.name")
        }

        Task { @MainActor [weak self] in
            guard let self else { return }
            await self.workspaceStore.threadStore.loadInitialMessagesIfNeeded(botID: botID)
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

    private func setupContentHierarchy(in window: NSWindow) {
        contentRootView.frame = NSRect(origin: .zero, size: window.contentLayoutRect.size)
        contentRootView.autoresizingMask = [.width, .height]
        window.contentView = contentRootView

        // Ensure view controllers load their views.
        _ = chatPaneController.view
        _ = inspectorViewController.view

        contentRootView.addSubview(chatPaneController.view)

        splitDividerLine.wantsLayer = true
        splitDividerLine.isHidden = true
        contentRootView.addSubview(splitDividerLine)

        overlayScrimView.isHidden = true
        overlayScrimView.onDismissTapped = { [weak self] in
            self?.setInspectorOpen(false)
        }
        contentRootView.addSubview(overlayScrimView)

        overlayDrawerContainer.isHidden = true
        contentRootView.addSubview(overlayDrawerContainer)

        contentRootView.onLayout = { [weak self] in
            self?.layoutSubviews()
        }
        contentRootView.onEffectiveAppearanceChanged = { [weak self] in
            self?.applySplitDividerColor()
        }
        applySplitDividerColor()
        layoutSubviews()
    }

    private func applySplitDividerColor() {
        contentRootView.effectiveAppearance.performAsCurrentDrawingAppearance {
            splitDividerLine.layer?.backgroundColor = FairyTheme.hairlineDefaultNS.cgColor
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

    private func startObservingBotMetadata() {
        guard !isObservationActive else { return }
        isObservationActive = true
        observeLoop()
    }

    private func observeLoop() {
        guard isObservationActive else { return }
        withObservationTracking {
            _ = workspaceStore.bots
            _ = workspaceStore.bot(for: botID)?.name
        } onChange: { [weak self] in
            Task { @MainActor [weak self] in
                guard let self, self.isObservationActive else { return }
                if let bot = self.workspaceStore.bot(for: self.botID) {
                    self.window?.title = bot.name
                    self.observeLoop()
                } else {
                    self.closeForDeletedBot()
                }
            }
        }
    }

    private func closeForDeletedBot() {
        isObservationActive = false
        window?.close()
        notifyWindowClosedIfNeeded()
    }

    private func notifyWindowClosedIfNeeded() {
        guard !didNotifyWindowClosed else { return }
        didNotifyWindowClosed = true
        isObservationActive = false
        onWindowClosed?(botID)
    }

    // MARK: - Public Actions

    public func focusWindow() {
        guard let window else { return }
        if window.isMiniaturized {
            window.deminiaturize(nil)
        }
        window.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
    }

    public func openInChatFind() {
        chatPaneController.presentFindBar()
    }

    public func toggleInspector() {
        setInspectorOpen(!inspectorLayoutModel.isInspectorOpen)
    }

    public func setInspectorOpen(_ open: Bool, screenVisibleFrameOverride: CGRect? = nil) {
        guard let window else { return }
        let visibleFrame = screenVisibleFrameOverride
            ?? window.screen?.visibleFrame
            ?? NSScreen.main?.visibleFrame
            ?? CGRect(x: 0, y: 0, width: 1440, height: 900)

        let decision: PopoutInspectorLayoutModel.LayoutDecision
        if open {
            guard !inspectorLayoutModel.isInspectorOpen else { return }
            decision = inspectorLayoutModel.openInspector(
                currentFrame: window.frame,
                screenVisibleFrame: visibleFrame
            )
        } else {
            guard inspectorLayoutModel.isInspectorOpen else { return }
            decision = inspectorLayoutModel.closeInspector(
                currentFrame: window.frame,
                screenVisibleFrame: visibleFrame
            )
        }

        if decision.targetWindowFrame != window.frame {
            isProgrammaticFrameUpdate = true
            defer { isProgrammaticFrameUpdate = false }
            window.setFrame(decision.targetWindowFrame, display: true, animate: !FairyAccessibility.shouldReduceMotion)
        }

        attachInspectorForCurrentMode()
        layoutSubviews()
    }

    private func attachInspectorForCurrentMode() {
        inspectorViewController.view.removeFromSuperview()

        switch inspectorLayoutModel.mode {
        case .closed:
            splitDividerLine.isHidden = true
            overlayScrimView.isHidden = true
            overlayDrawerContainer.isHidden = true

        case .splitInline, .splitExpanded:
            splitDividerLine.isHidden = false
            overlayScrimView.isHidden = true
            overlayDrawerContainer.isHidden = true
            contentRootView.addSubview(inspectorViewController.view)

        case .overlayDrawer:
            splitDividerLine.isHidden = true
            overlayScrimView.isHidden = false
            overlayDrawerContainer.isHidden = false
            overlayDrawerContainer.hostInspectorView(inspectorViewController.view)
        }
    }

    private func layoutSubviews() {
        let bounds = contentRootView.bounds
        guard bounds.width > 0, bounds.height > 0 else { return }

        applySplitDividerColor()

        switch inspectorLayoutModel.mode {
        case .closed:
            chatPaneController.view.frame = bounds

        case .splitInline, .splitExpanded:
            let inspW = min(PopoutInspectorLayoutModel.inspectorWidth, max(0, bounds.width - PopoutInspectorLayoutModel.minimumChatWidth))
            let dividerW = FairyTheme.hairlineWidth
            let chatW = max(PopoutInspectorLayoutModel.minimumChatWidth, bounds.width - inspW - dividerW)
            chatPaneController.view.frame = NSRect(x: 0, y: 0, width: chatW, height: bounds.height)
            splitDividerLine.frame = NSRect(x: chatW, y: 0, width: dividerW, height: bounds.height)
            inspectorViewController.view.frame = NSRect(
                x: chatW + dividerW,
                y: 0,
                width: max(0, bounds.width - chatW - dividerW),
                height: bounds.height
            )

        case .overlayDrawer:
            chatPaneController.view.frame = bounds
            overlayScrimView.frame = bounds
            let drawerW = min(PopoutInspectorLayoutModel.inspectorWidth, bounds.width - 40)
            overlayDrawerContainer.frame = NSRect(
                x: bounds.width - drawerW,
                y: 0,
                width: drawerW,
                height: bounds.height
            )
            overlayDrawerContainer.layoutHostedView()
        }
    }

    // MARK: - NSWindowDelegate

    public func windowDidResize(_ notification: Notification) {
        if let window {
            let previousMode = inspectorLayoutModel.mode
            let updatedMode = inspectorLayoutModel.handleWindowResize(
                newFrame: window.frame,
                isProgrammatic: isProgrammaticFrameUpdate
            )
            if updatedMode != previousMode {
                attachInspectorForCurrentMode()
            }
        }
        layoutSubviews()
    }

    public func windowWillClose(_ notification: Notification) {
        notifyWindowClosedIfNeeded()
    }
}

// MARK: - Supporting Views

@MainActor
private final class PopoutEscapeAwareWindow: NSWindow {
    var onEscapeKey: (() -> Bool)?

    override func cancelOperation(_ sender: Any?) {
        if onEscapeKey?() == true {
            return
        }
        super.cancelOperation(sender)
    }
}

@MainActor
private final class PopoutContentContainerView: NSView {
    var onLayout: (() -> Void)?
    var onEffectiveAppearanceChanged: (() -> Void)?

    override func layout() {
        super.layout()
        onLayout?()
    }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        onEffectiveAppearanceChanged?()
    }
}

@MainActor
private final class PopoutOverlayScrimView: NSView {
    var onDismissTapped: (() -> Void)?

    override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        wantsLayer = true
        layer?.backgroundColor = NSColor.black.withAlphaComponent(0.08).cgColor
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func mouseDown(with event: NSEvent) {
        onDismissTapped?()
    }
}

@MainActor
private final class PopoutOverlayDrawerContainerView: NSView {
    private let leftHairline = NSView()
    private weak var hostedView: NSView?

    override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        wantsLayer = true
        layer?.masksToBounds = false

        leftHairline.wantsLayer = true
        addSubview(leftHairline)
        applyChrome()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        applyChrome()
    }

    func hostInspectorView(_ view: NSView) {
        hostedView = view
        addSubview(view, positioned: .below, relativeTo: leftHairline)
        layoutHostedView()
    }

    func layoutHostedView() {
        let hairlineW = FairyTheme.hairlineWidth
        leftHairline.frame = NSRect(x: 0, y: 0, width: hairlineW, height: bounds.height)
        hostedView?.frame = NSRect(x: hairlineW, y: 0, width: max(0, bounds.width - hairlineW), height: bounds.height)
    }

    private func applyChrome() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            layer?.backgroundColor = FairyTheme.surfaceInspectorNS.cgColor
            leftHairline.layer?.backgroundColor = FairyTheme.hairlineDefaultNS.cgColor
            let shadow = NSShadow()
            shadow.shadowColor = NSColor.black.withAlphaComponent(0.18)
            shadow.shadowBlurRadius = 16
            shadow.shadowOffset = NSSize(width: -4, height: 0)
            self.shadow = shadow
        }
    }
}
