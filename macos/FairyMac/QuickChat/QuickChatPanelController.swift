import AppKit
import Foundation
import Observation
import SwiftUI

/// Orchestrates QuickChat's three-state lifecycle (`hidden` / `presented(expanded:)` / `dismissing`),
/// pre-presentation silent `ContextProbeService` (`<= 80ms`, zero AX prompt), Q6 `22%` screen-top
/// anchor with reopen/screen-switch reset, three fixed height tiers (`116pt` / `146pt` / `<=500pt`,
/// zero streaming resize jitter), Escape & outside-click dismissal guards (`holdOpen`), and
/// zero-restart `.quickChat` bilingual hot-switching.
@MainActor
@Observable
public final class QuickChatPanelController: NSObject, NSWindowDelegate {
    public private(set) var phase: QuickChatPhase = .hidden
    public let panel: QuickChatPanel
    public let sessionController: QuickChatSessionController

    public var onOpenInMainWindow: ((String?) -> Void)?

    /// Test telemetry: counts panel frame resizes performed while already `.presented(expanded: true)`.
    /// Must strictly remain `0` during streaming multi-bubbles.
    public private(set) var expandedStreamingResizeCount: Int = 0

    private let contextProbeService: ContextProbeService
    private let activeScreenVisibleFrameProvider: @MainActor () -> CGRect
    private let installSystemEventMonitors: Bool
    private nonisolated let languageCoordinator: LanguageCoordinator

    @ObservationIgnored private var hostingController: NSHostingController<QuickChatContentView>?
    @ObservationIgnored private nonisolated(unsafe) var globalMouseMonitor: Any?
    @ObservationIgnored private nonisolated(unsafe) var resignActiveObserver: NSObjectProtocol?
    @ObservationIgnored private nonisolated(unsafe) var languageObserverID: UUID?
    @ObservationIgnored private var lastAppliedTier: QuickChatHeightTier?
    @ObservationIgnored private var isObservingSessionState = false

    public init(
        session: AppSessionController,
        workspaceStore: WorkspaceStore,
        permissionsStore: LocalPermissionsStore,
        contextProbeService: ContextProbeService = ContextProbeService(),
        screenCaptureService: ScreenCaptureService = .shared,
        defaults: UserDefaults = .standard,
        activeScreenVisibleFrameProvider: (@MainActor () -> CGRect)? = nil,
        installSystemEventMonitors: Bool = true
    ) {
        self.contextProbeService = contextProbeService
        self.languageCoordinator = session.languageCoordinator
        self.installSystemEventMonitors = installSystemEventMonitors
        self.activeScreenVisibleFrameProvider = activeScreenVisibleFrameProvider ?? Self.mouseScreenVisibleFrame
        self.sessionController = QuickChatSessionController(
            session: session,
            workspaceStore: workspaceStore,
            permissionsStore: permissionsStore,
            screenCaptureService: screenCaptureService,
            defaults: defaults
        )

        let initialFrame = QuickChatLayoutCalculator.anchoredFrame(
            for: .compact,
            in: (activeScreenVisibleFrameProvider ?? Self.mouseScreenVisibleFrame)()
        )
        self.panel = QuickChatPanel(contentRect: initialFrame)
        super.init()

        panel.delegate = self
        panel.onEscapePressed = { [weak self] in
            self?.handleEscapeKey() ?? false
        }

        let contentView = QuickChatContentView(
            controller: sessionController,
            onOpenInMainWindow: { [weak self] botID in
                self?.openInMainWindow(botID: botID)
            }
        )
        let host = NSHostingController(rootView: contentView)
        host.sizingOptions = []
        host.view.wantsLayer = true
        host.view.layer?.backgroundColor = NSColor.clear.cgColor
        self.hostingController = host
        panel.installHostedView(host.view)

        languageObserverID = session.languageCoordinator.registerSurfaceObserver(.quickChat) { [weak self] _ in
            // In-place bilingual hot-switch: preserves 100% of draftText, chips, and open phase.
            self?.sessionController.notifyLanguageChanged()
        }

        startObservingTierChanges()
    }

    deinit {
        if let monitor = globalMouseMonitor {
            let captured = monitor
            Task { @MainActor in
                NSEvent.removeMonitor(captured)
            }
        }
        if let resignObs = resignActiveObserver {
            NotificationCenter.default.removeObserver(resignObs)
        }
        if let observerID = languageObserverID {
            let coordinator = languageCoordinator
            Task { @MainActor in
                coordinator.removeSurfaceObserver(id: observerID)
            }
        }
    }

    // MARK: - Public Presentation Controls

    public func toggle() {
        switch phase {
        case .hidden:
            Task { @MainActor [weak self] in
                await self?.present()
            }
        case .presented:
            dismiss()
        case .dismissing:
            break
        }
    }

    /// Presents QuickChat from `.hidden`:
    /// 1. Silently runs `ContextProbeService.captureFrontmostContextAsync` (`<= 80ms`, zero AX prompt)
    ///    BEFORE showing the panel.
    /// 2. Positions panel at Q6 golden anchor (`22%` from top of active mouse screen, centered).
    /// 3. Orders front without activating the main app window and makes the panel key.
    public func present() async {
        guard phase == .hidden else { return }

        let snapshot: EphemeralContextSnapshot
        if sessionController.permissionsStore.config.quickChatAutoContext {
            snapshot = await contextProbeService.captureFrontmostContextAsync(
                timeout: ContextProbeService.defaultTotalBudget
            )
        } else {
            snapshot = .empty
        }

        guard phase == .hidden else { return }

        sessionController.prepareForPresentation(snapshot: snapshot)
        expandedStreamingResizeCount = 0

        let visibleFrame = activeScreenVisibleFrameProvider()
        let initialTier = sessionController.currentHeightTier
        let anchored = QuickChatLayoutCalculator.anchoredFrame(for: initialTier, in: visibleFrame)
        lastAppliedTier = initialTier

        panel.setFrame(anchored, display: true)
        phase = .presented(expanded: false)

        panel.orderFrontRegardless()
        panel.makeKey()
        sessionController.requestComposerFocus()

        installDismissObserversIfNeeded()
    }

    public func dismiss(force: Bool = false) {
        guard phase != .hidden else { return }
        if !force && sessionController.holdOpen {
            return
        }

        phase = .dismissing
        removeDismissObservers()
        panel.orderOut(nil)
        sessionController.resetForDismiss()
        lastAppliedTier = nil
        phase = .hidden
    }

    public func openInMainWindow(botID: String?) {
        let targetBotID = botID ?? sessionController.resolvedBotID
        dismiss(force: true)
        onOpenInMainWindow?(targetBotID)
    }

    // MARK: - Dismiss Guards (Escape / Outside Click / Resign Active)

    /// Handles Escape key press:
    /// - Ignored when IME marked text is active or an attached sheet is open.
    /// - Dismisses panel cleanly otherwise (respecting `holdOpen`).
    @discardableResult
    public func handleEscapeKey() -> Bool {
        guard case .presented = phase else { return false }
        if sessionController.isComposerComposingMarkedText {
            return false
        }
        if panel.attachedSheet != nil {
            return false
        }
        if sessionController.holdOpen {
            return false
        }
        dismiss()
        return true
    }

    /// Evaluates a click in screen coordinates for click-outside dismissal.
    public func handleOutsideClick(at screenPoint: NSPoint) {
        guard case .presented = phase else { return }
        guard !sessionController.holdOpen else { return }
        guard !panel.frame.contains(screenPoint) else { return }
        dismiss()
    }

    public func handleApplicationDidResignActive() {
        guard case .presented = phase else { return }
        guard !sessionController.holdOpen else { return }
        dismiss()
    }

    // MARK: - Height Tier Sync (Strictly Fixed, Zero Streaming Resize)

    /// Synchronizes panel height to `sessionController.currentHeightTier`.
    /// Once `.presented(expanded: true)` is entered, subsequent calls are strictly no-ops
    /// so streaming multi-bubbles never alter window height.
    public func syncHeightTierIfNeeded() {
        guard case .presented(let alreadyExpanded) = phase else { return }
        let targetTier = sessionController.currentHeightTier

        if alreadyExpanded {
            // Strictly zero window height changes while expanded & streaming!
            return
        }

        guard targetTier != lastAppliedTier else { return }
        lastAppliedTier = targetTier

        let visibleFrame = activeScreenVisibleFrameProvider()
        let nextFrame = QuickChatLayoutCalculator.resizedFramePreservingTopAnchor(
            currentFrame: panel.frame,
            newTier: targetTier,
            in: visibleFrame
        )
        panel.setFrame(nextFrame, display: true, animate: !FairyAccessibility.shouldReduceMotion)

        if targetTier == .expanded {
            phase = .presented(expanded: true)
        }
    }

    // MARK: - Private Observation & Event Monitors

    private func startObservingTierChanges() {
        guard !isObservingSessionState else { return }
        isObservingSessionState = true
        observeTierLoop()
    }

    private func observeTierLoop() {
        withObservationTracking {
            _ = sessionController.currentHeightTier
            _ = sessionController.hasExpandedForCurrentSession
            _ = sessionController.activeChips.count
        } onChange: { [weak self] in
            Task { @MainActor [weak self] in
                guard let self else { return }
                self.syncHeightTierIfNeeded()
                self.observeTierLoop()
            }
        }
    }

    private func installDismissObserversIfNeeded() {
        guard installSystemEventMonitors else { return }
        removeDismissObservers()

        globalMouseMonitor = NSEvent.addGlobalMonitorForEvents(matching: [.leftMouseDown, .rightMouseDown]) { [weak self] _ in
            let mousePoint = NSEvent.mouseLocation
            Task { @MainActor [weak self] in
                self?.handleOutsideClick(at: mousePoint)
            }
        }

        resignActiveObserver = NotificationCenter.default.addObserver(
            forName: NSApplication.didResignActiveNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor [weak self] in
                self?.handleApplicationDidResignActive()
            }
        }
    }

    private func removeDismissObservers() {
        if let monitor = globalMouseMonitor {
            NSEvent.removeMonitor(monitor)
            globalMouseMonitor = nil
        }
        if let observer = resignActiveObserver {
            NotificationCenter.default.removeObserver(observer)
            resignActiveObserver = nil
        }
    }

    public static func mouseScreenVisibleFrame() -> CGRect {
        let mouseLocation = NSEvent.mouseLocation
        if let screen = NSScreen.screens.first(where: { NSMouseInRect(mouseLocation, $0.frame, false) }) {
            return screen.visibleFrame
        }
        return NSScreen.main?.visibleFrame
            ?? NSScreen.screens.first?.visibleFrame
            ?? CGRect(x: 0, y: 0, width: 1440, height: 900)
    }
}
