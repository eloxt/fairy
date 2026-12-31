import AppKit
import FairyCore
import Observation
import QuartzCore

/// Deterministic V4.2.1 pure inline layout calculator for single-bot popout window Inspector presentation.
/// Rules:
/// - Default popout window: `760x680pt`, minimum `520x520pt`, cascade `(+28, -28)`.
/// - NEVER calls `window.setFrame` to auto-expand or shrink the window when opening/closing Inspector.
/// - At window width `>= 600pt`: pure inline squeeze (`inspectorWidth` clamped to `[260, 300]`, chat `>= 340pt`).
/// - At narrow window width `520–599pt`: proportionally tightens inline Inspector to `220–240pt`, keeping
///   pure inline layout with zero window resizing and zero overlay drawer.
public struct PopoutInspectorLayoutModel: Sendable, Equatable {
    public static let defaultWindowSize = NSSize(width: 760, height: 680)
    public static let minimumWindowSize = NSSize(width: 520, height: 520)
    public static let cascadeOffset = CGSize(width: 28, height: -28)
    public static let inlineThresholdWidth: CGFloat = 600
    public static let inspectorWidth: CGFloat = 300
    public static let inspectorMinWidth: CGFloat = 260
    public static let compactInspectorMinWidth: CGFloat = 220
    public static let compactInspectorMaxWidth: CGFloat = 240
    public static let minimumChatWidth: CGFloat = MainSplitLayoutModel.centerMinWidth // 340pt

    public enum PresentationMode: Sendable, Equatable {
        case closed
        case splitInline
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

    /// Computes the inline Inspector width for a given popout window width without ever resizing the window.
    public static func resolvedInlineInspectorWidth(forWindowWidth windowWidth: CGFloat) -> CGFloat {
        if windowWidth >= inlineThresholdWidth {
            return min(inspectorWidth, max(inspectorMinWidth, windowWidth - minimumChatWidth))
        }
        let span = max(1, inlineThresholdWidth - minimumWindowSize.width)
        let progress = max(0, min(1, (windowWidth - minimumWindowSize.width) / span))
        let interpolated = compactInspectorMinWidth + progress * (compactInspectorMaxWidth - compactInspectorMinWidth)
        return min(compactInspectorMaxWidth, max(compactInspectorMinWidth, interpolated.rounded()))
    }

    /// Opens the Inspector purely inline by squeezing the chat pane, never resizing `currentFrame`.
    public mutating func openInspector(
        currentFrame: CGRect,
        screenVisibleFrame: CGRect
    ) -> LayoutDecision {
        _ = screenVisibleFrame
        mode = .splitInline
        let resolvedInspectorW = Self.resolvedInlineInspectorWidth(forWindowWidth: currentFrame.width)
        let chatW = max(0, currentFrame.width - resolvedInspectorW)
        return LayoutDecision(
            mode: .splitInline,
            targetWindowFrame: currentFrame,
            resultingChatWidth: chatW,
            inspectorWidth: resolvedInspectorW
        )
    }

    /// Reacts to window resizes while the Inspector is open (stays purely inline at every valid width).
    @discardableResult
    public mutating func handleWindowResize(
        newFrame: CGRect,
        isProgrammatic: Bool
    ) -> PresentationMode {
        _ = newFrame
        _ = isProgrammatic
        return mode
    }

    /// Closes the Inspector inline without mutating the window frame.
    public mutating func closeInspector(
        currentFrame: CGRect,
        screenVisibleFrame: CGRect
    ) -> LayoutDecision {
        _ = screenVisibleFrame
        mode = .closed
        return LayoutDecision(
            mode: .closed,
            targetWindowFrame: currentFrame,
            resultingChatWidth: currentFrame.width,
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
/// Shares the exact same `BotThreadState` in `workspaceStore.threadStore` as `MainWindowController`,
/// mounts a transparent `.unified` `NSToolbar` for native traffic-light placement (`(19, 19) / centerY 26.0pt`),
/// and squeezes the chat pane purely inline when toggling Inspector (zero window resizing).
@MainActor
public final class PopoutBotWindowController: NSWindowController, NSWindowDelegate {
    public static let toolbarIdentifier = NSToolbar.Identifier("com.eloxt.fairy.popout.toolbar")

    public let botID: String
    public let session: AppSessionController
    public let workspaceStore: WorkspaceStore
    public let chatPaneController: ChatSplitPaneController
    public let inspectorViewController: InspectorShellViewController

    public private(set) var inspectorLayoutModel = PopoutInspectorLayoutModel()
    public var onWindowClosed: ((String) -> Void)?

    private let contentRootView = PopoutContentContainerView()
    private let splitDividerLine = NSView()

    var contentRootViewForTesting: NSView { contentRootView }
    var hasSoftScrollEdgeAccessoryForTesting: Bool {
        if #available(macOS 26.1, *) {
            return window?.titlebarAccessoryViewControllers.contains(where: {
                $0.preferredScrollEdgeEffectStyle == .soft
            }) ?? false
        }
        return false
    }

    private nonisolated let languageCoordinator: LanguageCoordinator
    private nonisolated(unsafe) var languageObserverID: UUID?
    private var isObservationActive: Bool = false
    private var didNotifyWindowClosed: Bool = false
    private var inspectorAnimationGeneration: UInt64 = 0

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
        let window = NSWindow(
            contentRect: rect,
            styleMask: [.titled, .closable, .miniaturizable, .resizable, .fullSizeContentView],
            backing: .buffered,
            defer: false
        )
        window.title = workspaceStore.bot(for: botID)?.name ?? session.languageCoordinator.localized("app.name")
        window.titleVisibility = .hidden
        window.titlebarAppearsTransparent = true
        window.toolbarStyle = .unified
        window.titlebarSeparatorStyle = .none
        window.isMovableByWindowBackground = false
        window.tabbingMode = .disallowed
        window.backgroundColor = FairyTheme.surfaceCanvasNS
        window.isReleasedWhenClosed = false

        super.init(window: window)
        window.delegate = self

        let toolbar = NSToolbar(identifier: Self.toolbarIdentifier)
        toolbar.displayMode = .iconOnly
        toolbar.allowsUserCustomization = false
        toolbar.autosavesConfiguration = false
        toolbar.showsBaselineSeparator = false
        window.toolbar = toolbar

        if #available(macOS 26.1, *) {
            let edgeAccessory = PopoutTopScrollEdgeAccessoryViewController()
            edgeAccessory.layoutAttribute = .bottom
            edgeAccessory.preferredScrollEdgeEffectStyle = .soft
            window.addTitlebarAccessoryViewController(edgeAccessory)
        }

        window.minSize = PopoutInspectorLayoutModel.minimumWindowSize
        let minDelta = window.minSize.height - PopoutInspectorLayoutModel.minimumWindowSize.height
        if minDelta != 0 {
            window.minSize = NSSize(
                width: PopoutInspectorLayoutModel.minimumWindowSize.width,
                height: max(0, PopoutInspectorLayoutModel.minimumWindowSize.height - minDelta)
            )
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

        contentRootView.onLayout = { [weak self] in
            self?.layoutSubviews(animated: false)
        }
        contentRootView.onEffectiveAppearanceChanged = { [weak self] in
            self?.applySplitDividerColor()
        }
        applySplitDividerColor()
        layoutSubviews(animated: false)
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

        if open {
            guard !inspectorLayoutModel.isInspectorOpen else { return }
            _ = inspectorLayoutModel.openInspector(
                currentFrame: window.frame,
                screenVisibleFrame: visibleFrame
            )
        } else {
            guard inspectorLayoutModel.isInspectorOpen else { return }
            _ = inspectorLayoutModel.closeInspector(
                currentFrame: window.frame,
                screenVisibleFrame: visibleFrame
            )
        }

        let isRunningUnitTests = ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] != nil
        let shouldAnimate = !FairyAccessibility.shouldReduceMotion && !isRunningUnitTests && window.isVisible

        if open {
            attachInspectorForCurrentMode()
            if shouldAnimate {
                let bounds = contentRootView.bounds
                let inspW = PopoutInspectorLayoutModel.resolvedInlineInspectorWidth(forWindowWidth: bounds.width)
                let dividerW = FairyTheme.hairlineWidth
                splitDividerLine.frame = NSRect(x: bounds.width, y: 0, width: dividerW, height: bounds.height)
                inspectorViewController.view.frame = NSRect(x: bounds.width, y: 0, width: inspW, height: bounds.height)
            }
            layoutSubviews(animated: shouldAnimate)
        } else if shouldAnimate {
            inspectorAnimationGeneration &+= 1
            let gen = inspectorAnimationGeneration
            let bounds = contentRootView.bounds
            let inspW = inspectorViewController.view.frame.width
            NSAnimationContext.runAnimationGroup { ctx in
                ctx.duration = 0.20
                ctx.timingFunction = CAMediaTimingFunction(name: .easeOut)
                chatPaneController.view.animator().frame = bounds
                splitDividerLine.animator().frame = NSRect(x: bounds.width, y: 0, width: FairyTheme.hairlineWidth, height: bounds.height)
                inspectorViewController.view.animator().frame = NSRect(x: bounds.width, y: 0, width: inspW, height: bounds.height)
            } completionHandler: { [weak self] in
                Task { @MainActor [weak self] in
                    guard let self,
                          self.inspectorAnimationGeneration == gen,
                          self.inspectorLayoutModel.mode == .closed else { return }
                    self.attachInspectorForCurrentMode()
                    self.layoutSubviews(animated: false)
                }
            }
        } else {
            attachInspectorForCurrentMode()
            layoutSubviews(animated: false)
        }
    }

    private func attachInspectorForCurrentMode() {
        switch inspectorLayoutModel.mode {
        case .closed:
            inspectorViewController.view.removeFromSuperview()
            splitDividerLine.isHidden = true

        case .splitInline:
            splitDividerLine.isHidden = false
            if inspectorViewController.view.superview !== contentRootView {
                contentRootView.addSubview(inspectorViewController.view)
            }
        }
    }

    private func layoutSubviews(animated: Bool) {
        let bounds = contentRootView.bounds
        guard bounds.width > 0, bounds.height > 0 else { return }

        applySplitDividerColor()

        switch inspectorLayoutModel.mode {
        case .closed:
            if animated {
                NSAnimationContext.runAnimationGroup { ctx in
                    ctx.duration = 0.20
                    ctx.timingFunction = CAMediaTimingFunction(name: .easeOut)
                    chatPaneController.view.animator().frame = bounds
                }
            } else {
                chatPaneController.view.frame = bounds
            }

        case .splitInline:
            let inspW = PopoutInspectorLayoutModel.resolvedInlineInspectorWidth(forWindowWidth: bounds.width)
            let dividerW = FairyTheme.hairlineWidth
            let chatW = max(240, bounds.width - inspW - dividerW)
            let chatFrame = NSRect(x: 0, y: 0, width: chatW, height: bounds.height)
            let dividerFrame = NSRect(x: chatW, y: 0, width: dividerW, height: bounds.height)
            let inspectorFrame = NSRect(
                x: chatW + dividerW,
                y: 0,
                width: max(0, bounds.width - chatW - dividerW),
                height: bounds.height
            )
            if animated {
                NSAnimationContext.runAnimationGroup { ctx in
                    ctx.duration = 0.20
                    ctx.timingFunction = CAMediaTimingFunction(name: .easeOut)
                    chatPaneController.view.animator().frame = chatFrame
                    splitDividerLine.animator().frame = dividerFrame
                    inspectorViewController.view.animator().frame = inspectorFrame
                }
            } else {
                chatPaneController.view.frame = chatFrame
                splitDividerLine.frame = dividerFrame
                inspectorViewController.view.frame = inspectorFrame
            }
        }
    }

    // MARK: - NSWindowDelegate

    public func windowDidResize(_ notification: Notification) {
        if let window {
            _ = inspectorLayoutModel.handleWindowResize(
                newFrame: window.frame,
                isProgrammatic: false
            )
        }
        layoutSubviews(animated: false)
    }

    public func windowWillClose(_ notification: Notification) {
        notifyWindowClosedIfNeeded()
    }
}

// MARK: - Supporting Views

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
private final class PopoutPassThroughAccessoryView: NSView {
    override func hitTest(_ point: NSPoint) -> NSView? {
        nil
    }
}

@available(macOS 26.1, *)
@MainActor
private final class PopoutTopScrollEdgeAccessoryViewController: NSTitlebarAccessoryViewController {
    override func loadView() {
        self.view = PopoutPassThroughAccessoryView(frame: NSRect(x: 0, y: 0, width: 100, height: 1))
    }
}
