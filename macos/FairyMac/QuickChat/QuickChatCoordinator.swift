import AppKit
import CoreGraphics
import FairyCore
import Foundation
import Observation

// MARK: - QuickChat V2.0 Four-Stage Finite State Machine

public enum QuickChatPickingSubstate: Equatable, Sendable {
    case hovering
    case dragging
}

/// Complete 6-state FSM for QuickChat V2.0:
/// `hidden → picking(.hovering / .dragging) → composingCapsule → miniChatExpanded → flyingBackToStatusBar → hidden`.
public enum QuickChatV2Stage: Equatable, Sendable {
    case hidden
    case picking(QuickChatPickingSubstate)
    case composingCapsule
    case miniChatExpanded
    case flyingBackToStatusBar

    public var isPicking: Bool {
        if case .picking = self { return true }
        return false
    }

    public var isVisible: Bool {
        switch self {
        case .hidden, .flyingBackToStatusBar:
            return false
        case .picking, .composingCapsule, .miniChatExpanded:
            return true
        }
    }
}

/// Frozen memory-only Stage 1 selection payload handed into Stage 2 (or Stage 3 re-pick).
/// Intentionally non-`Codable` so zero desktop context ever touches disk.
public struct QuickChatPickedSelection: Equatable {
    public let appKitRect: CGRect
    public let cgRect: CGRect
    public let displayID: CGDirectDisplayID
    public let isCustomRegion: Bool
    public let isProtected: Bool
    public let snapshot: EphemeralContextSnapshot
    public let appIcon: NSImage?
    public let snippet: String

    public init(
        appKitRect: CGRect,
        cgRect: CGRect,
        displayID: CGDirectDisplayID,
        isCustomRegion: Bool,
        isProtected: Bool,
        snapshot: EphemeralContextSnapshot,
        appIcon: NSImage?,
        snippet: String
    ) {
        self.appKitRect = appKitRect
        self.cgRect = cgRect
        self.displayID = displayID
        self.isCustomRegion = isCustomRegion
        self.isProtected = isProtected
        self.snapshot = snapshot
        self.appIcon = appIcon
        self.snippet = snippet
    }

    public static func == (lhs: QuickChatPickedSelection, rhs: QuickChatPickedSelection) -> Bool {
        lhs.appKitRect == rhs.appKitRect
            && lhs.cgRect == rhs.cgRect
            && lhs.displayID == rhs.displayID
            && lhs.isCustomRegion == rhs.isCustomRegion
            && lhs.isProtected == rhs.isProtected
            && lhs.snapshot == rhs.snapshot
            && lhs.snippet == rhs.snippet
    }
}

// MARK: - QuickChatCoordinator (Four-Stage Orchestrator)

/// Orchestrates QuickChat V2.0's four-stage interactive flow:
/// - **Stage 1 (`QuickChatPickerOverlayController` + `QuickChatElementProbeEngine`)**:
///   Multi-screen cursor picker with `28×28pt` static 3D Bot sprite, pure-neutral highlight + Liquid Glass chip,
///   click element pick, `>= 5pt` drag marquee with `ForbiddenTargets` overlap circuit breaker,
///   and pure keyboard direct-type escape hatch.
/// - **Stage 2 (`QuickChatFloatingPanelController.capsule`)**:
///   Smart screen-clamped native Liquid Glass single-line input capsule with background async cropped
///   `ScreenCaptureService.CaptureMode.rect(...)` (0ms typing latency, excluding all Fairy overlays,
///   governed strictly by macOS TCC + `ForbiddenTargets` — never blocked by AI-tool `allowScreenCapture`
///   or legacy `quickChatAutoContext`), `150ms` blur grace + `holdOpen`, outside-click dismiss → Stage 4.
/// - **Stage 3 (`QuickChatFloatingPanelController.miniChat`)**:
///   Smooth morph to persistent resizable `420×540pt` floating AppKit mini chat (`MessageScrollController` +
///   `MessageRowView` with `24×24pt` in-memory `EphemeralMessageSourceBadge` + `ComposerContainerView`),
///   stays open on outside click, supports Bot switching, Re-pick Screen Context, and Open in Main Window.
/// - **Stage 4 (`QuickChatFlyBackAnimator` + `StatusBarController`)**:
///   Quadratic Bézier arc flight of static 3D Bot avatar into `StatusBarController.statusItemScreenAnchorRect()`
///   with `0.18s` status-bar arrival pulse, `ReduceMotion` `0.12s` fade fallback, and instant mid-flight hotkey interruption.
@MainActor
@Observable
public final class QuickChatCoordinator {
    public static let blurGracePeriodSeconds: TimeInterval = 0.150

    public let session: AppSessionController
    public let workspaceStore: WorkspaceStore
    public let permissionsStore: LocalPermissionsStore
    public let screenCaptureService: ScreenCaptureService
    public let probeEngine: QuickChatElementProbeEngine
    public let pickerController: QuickChatPickerOverlayController
    public let floatingPanelController: QuickChatFloatingPanelController
    public let flyBackAnimator: QuickChatFlyBackAnimator

    public private(set) var stage: QuickChatV2Stage = .hidden
    public private(set) var selectedBotID: String?
    public private(set) var activeSelection: QuickChatPickedSelection?
    public private(set) var capturedScreenshot: QuickChatEphemeralScreenshot?
    public private(set) var isCapturingRegion: Bool = false
    public private(set) var isReturningToMiniChatAfterRepick: Bool = false
    public var holdOpen: Bool = false

    public var onOpenInMainWindow: ((String?) -> Void)?
    public var statusBarAnchorRectProvider: (@MainActor () -> CGRect?)?
    public var onStatusBarArrivalPulse: (@MainActor () -> Void)?

    private let defaults: UserDefaults
    private let installSystemEventMonitors: Bool
    private let isAXTrustedProvider: @Sendable () -> Bool
    private let isScreenRecordingGrantedProvider: @Sendable () -> Bool
    private let activeScreenVisibleFrameProvider: @MainActor (CGPoint?) -> CGRect
    private let screenFramesProvider: @MainActor () -> [CGRect]
    private let screenVisibleFramesProvider: @MainActor () -> [CGRect]
    private let nowProvider: @Sendable () -> TimeInterval
    private nonisolated let languageCoordinator: LanguageCoordinator

    @ObservationIgnored private var previousFrontmostApp: NSRunningApplication?
    @ObservationIgnored private var stage2PresentedAt: TimeInterval = 0
    @ObservationIgnored private var stageSessionGeneration: UInt64 = 0
    @ObservationIgnored private var captureGeneration: UInt64 = 0
    @ObservationIgnored private var captureTask: Task<Void, Never>?
    @ObservationIgnored private var isSubmittingDraft: Bool = false
    @ObservationIgnored private nonisolated(unsafe) var globalMouseMonitor: Any?
    @ObservationIgnored private nonisolated(unsafe) var localMouseMonitor: Any?
    @ObservationIgnored private nonisolated(unsafe) var resignActiveObserver: NSObjectProtocol?
    @ObservationIgnored private nonisolated(unsafe) var languageObserverID: UUID?

    public init(
        session: AppSessionController,
        workspaceStore: WorkspaceStore,
        permissionsStore: LocalPermissionsStore,
        screenCaptureService: ScreenCaptureService = .shared,
        probeEngine: QuickChatElementProbeEngine = QuickChatElementProbeEngine(),
        defaults: UserDefaults = .standard,
        installSystemEventMonitors: Bool = true,
        isAXTrustedProvider: @escaping @Sendable () -> Bool = { AXIsProcessTrusted() },
        isScreenRecordingGrantedProvider: @escaping @Sendable () -> Bool = { CGPreflightScreenCaptureAccess() },
        activeScreenVisibleFrameProvider: (@MainActor (CGPoint?) -> CGRect)? = nil,
        screenFramesProvider: (@MainActor () -> [CGRect])? = nil,
        nowProvider: @escaping @Sendable () -> TimeInterval = SCKWatch.monotonicNow
    ) {
        self.session = session
        self.workspaceStore = workspaceStore
        self.permissionsStore = permissionsStore
        self.screenCaptureService = screenCaptureService
        self.probeEngine = probeEngine
        self.defaults = defaults
        self.installSystemEventMonitors = installSystemEventMonitors
        self.isAXTrustedProvider = isAXTrustedProvider
        self.isScreenRecordingGrantedProvider = isScreenRecordingGrantedProvider
        self.nowProvider = nowProvider
        self.languageCoordinator = session.languageCoordinator

        let resolvedScreenFramesProvider = screenFramesProvider ?? {
            let frames = NSScreen.screens.map(\.frame)
            return frames.isEmpty ? [CGRect(x: 0, y: 0, width: 1440, height: 900)] : frames
        }
        self.screenFramesProvider = resolvedScreenFramesProvider
        if screenFramesProvider != nil {
            self.screenVisibleFramesProvider = resolvedScreenFramesProvider
        } else {
            self.screenVisibleFramesProvider = {
                let frames = NSScreen.screens.map(\.visibleFrame)
                return frames.isEmpty ? [CGRect(x: 0, y: 0, width: 1440, height: 900)] : frames
            }
        }
        self.activeScreenVisibleFrameProvider = activeScreenVisibleFrameProvider ?? Self.defaultVisibleFrame(for:)

        self.pickerController = QuickChatPickerOverlayController(
            probeEngine: probeEngine,
            l10n: session.languageCoordinator,
            installSystemMonitors: installSystemEventMonitors,
            screenFramesProvider: resolvedScreenFramesProvider
        )
        self.floatingPanelController = QuickChatFloatingPanelController(
            session: session,
            workspaceStore: workspaceStore
        )
        self.flyBackAnimator = QuickChatFlyBackAnimator()
        self.selectedBotID = workspaceStore.selectedBot?.id ?? workspaceStore.bots.first?.id

        wireCallbacks()

        languageObserverID = session.languageCoordinator.registerSurfaceObserver(.quickChat) { [weak self] _ in
            self?.handleLanguageChanged()
        }
    }

    deinit {
        captureTask?.cancel()
        if let m = globalMouseMonitor {
            Task { @MainActor in NSEvent.removeMonitor(m) }
        }
        if let m = localMouseMonitor {
            Task { @MainActor in NSEvent.removeMonitor(m) }
        }
        if let o = resignActiveObserver {
            NotificationCenter.default.removeObserver(o)
        }
        if let observerID = languageObserverID {
            let coord = languageCoordinator
            Task { @MainActor in coord.removeSurfaceObserver(id: observerID) }
        }
    }

    // MARK: - Public Bot Resolution

    public var resolvedBot: BotDTO? {
        if let selectedBotID, let found = workspaceStore.bot(for: selectedBotID) {
            return found
        }
        return workspaceStore.selectedBot ?? workspaceStore.bots.first
    }

    public var resolvedBotID: String? {
        resolvedBot?.id ?? selectedBotID
    }

    // MARK: - Global Hotkey / Menu Bar Toggle

    /// Primary entry point wired to global hotkey (`⌥Space`) and menu bar "Quick Chat":
    /// - `.hidden` → starts Stage 1 picker
    /// - `.flyingBackToStatusBar` → cancels mid-flight animation immediately and enters Stage 1 with zero delay
    /// - `.picking`, `.composingCapsule`, `.miniChatExpanded` → closes via Stage 4 fly-back
    public func toggle(initialPointerLocation: CGPoint? = nil) {
        switch stage {
        case .hidden:
            startStage1Picking(returningToMiniChat: false, initialPointerLocation: initialPointerLocation)

        case .flyingBackToStatusBar:
            // Instant mid-flight interruption -> cancel fly-back & any active panel fades, enter Stage 1 with zero delay!
            flyBackAnimator.cancelInFlight()
            pickerController.hideImmediately()
            floatingPanelController.hideImmediately()
            stage = .hidden
            startStage1Picking(returningToMiniChat: false, initialPointerLocation: initialPointerLocation)

        case .picking:
            cancelAndFlyBack(from: pickerController.currentAvatarScreenCenter())

        case .composingCapsule, .miniChatExpanded:
            cancelAndFlyBack(from: floatingPanelController.currentFlyBackOrigin())
        }
    }

    /// Starts Stage 1 screen/element picker explicitly.
    public func startStage1Picking(
        returningToMiniChat: Bool = false,
        initialPointerLocation: CGPoint? = nil
    ) {
        stageSessionGeneration &+= 1
        flyBackAnimator.cancelInFlight()
        cancelInFlightCapture()

        if !returningToMiniChat {
            rememberPreviousFrontmostApp()
            activeSelection = nil
            capturedScreenshot = nil
            if selectedBotID == nil || workspaceStore.bot(for: selectedBotID ?? "") == nil {
                selectedBotID = workspaceStore.selectedBot?.id ?? workspaceStore.bots.first?.id
            }
        } else {
            floatingPanelController.temporarilyHideForRepick()
        }

        isReturningToMiniChatAfterRepick = returningToMiniChat
        removeStage2DismissMonitors()
        stage = .picking(.hovering)

        pickerController.beginPicking(
            bot: resolvedBot,
            axGranted: isAXTrustedProvider(),
            screenRecordingGranted: isScreenRecordingGrantedProvider(),
            initialPointerLocation: initialPointerLocation
        )
    }

    /// Dismisses everything immediately without animation (e.g., sign-out teardown or open-in-main handoff).
    public func dismissImmediately(restoreFocus: Bool = false) {
        stageSessionGeneration &+= 1
        flyBackAnimator.cancelInFlight()
        cancelInFlightCapture()
        removeStage2DismissMonitors()
        pickerController.hideImmediately()
        floatingPanelController.hideImmediately()
        wipeEphemeralMemory()
        isReturningToMiniChatAfterRepick = false
        holdOpen = false
        stage = .hidden
        if restoreFocus {
            restorePreviousFrontmostApp()
        } else {
            previousFrontmostApp = nil
        }
    }

    // MARK: - Stage 1 → Stage 2 (or Repick → Stage 3) Transitions

    public func handlePickerAction(_ action: QuickChatPickerAction) {
        guard case .picking = stage else { return }

        switch action {
        case let .clickedElement(result, _):
            let snapshot = result.toSanitizedSnapshot()
            let icon = QuickChatPickerOverlayController.appIcon(forPID: result.ownerPID, bundleID: result.bundleID)
            let selection = QuickChatPickedSelection(
                appKitRect: result.appKitFrame,
                cgRect: result.cgFrame,
                displayID: result.displayID,
                isCustomRegion: false,
                isProtected: result.isProtected,
                snapshot: snapshot,
                appIcon: icon,
                snippet: result.isProtected
                    ? session.languageCoordinator.localized("quickchat.v2.picker.protected_target")
                    : result.snippet
            )
            completeSelection(selection, initialText: "")

        case let .completedMarquee(appKitRect, validation, _):
            let primaryH = QuickChatCoordinateSpace.primaryScreenHeight()
            let cgRect = QuickChatCoordinateSpace.appKitToCG(rect: appKitRect, primaryHeight: primaryH)
            let displayID = QuickChatCoordinateSpace.displayID(containingCGRect: cgRect)
            let primaryWin = validation.primaryWindow
            let icon = primaryWin.flatMap {
                QuickChatPickerOverlayController.appIcon(forPID: $0.ownerPID, bundleID: $0.bundleID)
            }
            let rawSnapshot: EphemeralContextSnapshot
            if validation.isProtected {
                rawSnapshot = EphemeralContextSnapshot(skipSensitive: true, axDegraded: !isAXTrustedProvider())
            } else if let win = primaryWin {
                rawSnapshot = ContextSanitizer.sanitize(
                    snapshot: EphemeralContextSnapshot(
                        appName: win.appName,
                        windowTitle: win.windowTitle,
                        skipSensitive: false,
                        axDegraded: !isAXTrustedProvider(),
                        bundleID: win.bundleID,
                        pid: win.ownerPID,
                        windowID: win.windowID
                    )
                )
            } else {
                rawSnapshot = .empty
            }

            let dimsLabel = "\(Int(appKitRect.width.rounded())) × \(Int(appKitRect.height.rounded()))"
            let selection = QuickChatPickedSelection(
                appKitRect: appKitRect,
                cgRect: cgRect,
                displayID: displayID,
                isCustomRegion: true,
                isProtected: validation.isProtected,
                snapshot: rawSnapshot,
                appIcon: icon,
                snippet: validation.isProtected
                    ? session.languageCoordinator.localized("quickchat.v2.picker.protected_marquee")
                    : dimsLabel
            )
            completeSelection(selection, initialText: "")

        case let .directTypeEscape(initialText):
            pickerController.hideImmediately()
            if isReturningToMiniChatAfterRepick {
                isReturningToMiniChatAfterRepick = false
                stage = .miniChatExpanded
                floatingPanelController.restoreMiniChatAfterRepick(pendingContext: nil)
                return
            }
            enterStage2Capsule(selection: nil, initialText: initialText)

        case let .cancelled(fromPoint):
            if isReturningToMiniChatAfterRepick {
                pickerController.hideImmediately()
                isReturningToMiniChatAfterRepick = false
                stage = .miniChatExpanded
                floatingPanelController.restoreMiniChatAfterRepick(pendingContext: nil)
                return
            }
            cancelAndFlyBack(from: fromPoint)

        case let .openPrivacyPane(pane):
            // R1-P2-9: Cleanly reset all ephemeral state, repick flags, panel mode, and saved focus before opening Settings.
            stageSessionGeneration &+= 1
            cancelInFlightCapture()
            removeStage2DismissMonitors()
            pickerController.hideImmediately()
            floatingPanelController.hideImmediately()
            wipeEphemeralMemory()
            isReturningToMiniChatAfterRepick = false
            holdOpen = false
            previousFrontmostApp = nil
            stage = .hidden
            permissionsStore.openPrivacyPane(pane)
        }
    }

    private func completeSelection(_ selection: QuickChatPickedSelection, initialText: String) {
        activeSelection = selection
        capturedScreenshot = nil

        if isReturningToMiniChatAfterRepick {
            isReturningToMiniChatAfterRepick = false
            pickerController.hideImmediately()
            let display = makeContextDisplay(for: selection, screenshot: nil, isCapturing: !selection.isProtected)
            stage = .miniChatExpanded
            floatingPanelController.restoreMiniChatAfterRepick(pendingContext: display, hasReadyScreenshot: false)
            var excludedSet: Set<CGWindowID> = []
            // Only exclude genuinely visible window IDs so ShareableContentCache never spuriously invalidates.
            if floatingPanelController.panel.isVisible, floatingPanelController.panel.windowNumber > 0 {
                excludedSet.insert(CGWindowID(floatingPanelController.panel.windowNumber))
            }
            if !selection.isProtected && !selection.snapshot.privateBrowsingRedacted {
                startBackgroundRegionCapture(for: selection, excludingWindowIDs: Array(excludedSet))
            }
            return
        }

        enterStage2Capsule(selection: selection, initialText: initialText)
    }

    /// Presents Stage 2 native Liquid Glass capsule (`0ms` input latency) and kicks off async region capture.
    public func enterStage2Capsule(
        selection: QuickChatPickedSelection?,
        initialText: String,
        triggeringKeyEvent: NSEvent? = nil
    ) {
        stageSessionGeneration &+= 1
        activeSelection = selection
        capturedScreenshot = nil
        stage = .composingCapsule
        stage2PresentedAt = nowProvider()

        let excludedWindowIDs: [CGWindowID]
        if let selection {
            pickerController.lockSelectionForStage2(
                appKitRect: selection.appKitRect,
                bot: resolvedBot,
                isProtected: selection.isProtected,
                isCustomRegion: selection.isCustomRegion
            )
            var ids = pickerController.overlayWindowNumbers
            if floatingPanelController.panel.isVisible, floatingPanelController.panel.windowNumber > 0 {
                ids.insert(CGWindowID(floatingPanelController.panel.windowNumber))
            }
            excludedWindowIDs = Array(ids)
        } else {
            pickerController.hideImmediately()
            excludedWindowIDs = []
        }

        let anchorPoint = selection.map { CGPoint(x: $0.appKitRect.midX, y: $0.appKitRect.midY) }
        let visibleFrame = activeScreenVisibleFrameProvider(anchorPoint)
        let shouldCapture = (selection != nil)
            && !(selection?.isProtected ?? true)
            && !(selection?.snapshot.privateBrowsingRedacted ?? false)
        let contextDisplay = selection.map {
            makeContextDisplay(for: $0, screenshot: nil, isCapturing: shouldCapture)
        }

        floatingPanelController.presentCapsule(
            anchoredTo: selection?.appKitRect,
            in: visibleFrame,
            botName: resolvedBot?.name ?? "Fairy",
            context: contextDisplay,
            hasReadyScreenshot: false,
            initialText: initialText,
            triggeringKeyEvent: triggeringKeyEvent
        )

        installStage2DismissMonitorsIfNeeded()

        if let selection, !selection.isProtected, !selection.snapshot.privateBrowsingRedacted {
            var allExcluded = Set(excludedWindowIDs)
            if floatingPanelController.panel.isVisible, floatingPanelController.panel.windowNumber > 0 {
                allExcluded.insert(CGWindowID(floatingPanelController.panel.windowNumber))
            }
            startBackgroundRegionCapture(for: selection, excludingWindowIDs: Array(allExcluded))
        }
    }

    // MARK: - Stage 2 → Stage 3 Submission & Morph

    /// Submits Stage 2 capsule draft (plus any attached ephemeral context & region JPEG),
    /// awaits any in-flight region capture up to `1.5s` (R1-P1-7), morphs smoothly into Stage 3,
    /// and wipes ephemeral context from memory.
    public func submitStage2Draft(_ draft: String, animated: Bool = true) async {
        guard stage == .composingCapsule, !isSubmittingDraft else { return }
        guard let botID = resolvedBotID else { return }

        let trimmed = draft.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty || activeSelection != nil else { return }

        isSubmittingDraft = true
        floatingPanelController.capsuleView.setSubmitting(true)
        defer {
            isSubmittingDraft = false
            floatingPanelController.capsuleView.setSubmitting(false)
        }

        // R1-P1-7: Wait up to 1.5s for an in-flight region capture instead of cancelling it and dropping the screenshot.
        let submitSessionGen = stageSessionGeneration
        await awaitInFlightCaptureIfNeeded(timeoutNanoseconds: 1_500_000_000)
        guard stage == .composingCapsule,
              stageSessionGeneration == submitSessionGen,
              resolvedBotID == botID
        else { return }

        let outboundDTO = buildOutboundEphemeralContext()
        guard !trimmed.isEmpty || outboundDTO?.screenshotBase64 != nil else { return }

        let badge = buildSourceBadgeForCurrentSelection(botID: botID)

        // Immediately fade out Stage 1/2 screen outline (`0.15s`), remove Stage 2 outside-click monitors,
        // and morph smoothly into Stage 3 persistent mini chat!
        removeStage2DismissMonitors()
        pickerController.fadeOutLockedSelection(duration: 0.15)
        stage = .miniChatExpanded

        let visibleFrame = activeScreenVisibleFrameProvider(
            CGPoint(x: floatingPanelController.panel.frame.midX, y: floatingPanelController.panel.frame.midY)
        )
        floatingPanelController.morphToMiniChat(
            botID: botID,
            in: visibleFrame,
            animated: animated
        )

        // Clear memory-only selection & screenshot immediately after extracting outbound payload.
        cancelInFlightCapture()
        wipeEphemeralMemory()

        let clientInstanceID = ClientToolsCoordinator.existingValidClientInstanceID(defaults: defaults)
        _ = await workspaceStore.threadStore.sendQuickChatMessage(
            botID: botID,
            content: trimmed,
            ephemeralContext: outboundDTO,
            clientInstanceID: clientInstanceID,
            sourceBadge: badge
        )
        floatingPanelController.miniChatController.syncFromThread(resetScrollToBottom: true)
    }

    /// Sends a follow-up turn from Stage 3's embedded `ComposerContainerView`, attaching any re-picked
    /// screen context if present (rolling back draft & pending context on failure: R1-P2-7).
    public func submitStage3FollowUp(_ draft: String) async {
        guard stage == .miniChatExpanded, !isSubmittingDraft else { return }
        guard let botID = resolvedBotID else { return }

        isSubmittingDraft = true
        defer { isSubmittingDraft = false }

        let submitSessionGen = stageSessionGeneration
        await awaitInFlightCaptureIfNeeded(timeoutNanoseconds: 1_500_000_000)
        guard stage == .miniChatExpanded,
              stageSessionGeneration == submitSessionGen,
              resolvedBotID == botID
        else { return }

        let trimmed = draft.trimmingCharacters(in: .whitespacesAndNewlines)
        let outboundDTO = buildOutboundEphemeralContext()
        let badge = buildSourceBadgeForCurrentSelection(botID: botID)
        let thread = workspaceStore.threadStore.state(for: botID)

        if outboundDTO != nil {
            let hasUploadedAttachments = thread.pendingAttachments.contains { $0.uploadedDTO != nil }
            guard !trimmed.isEmpty || outboundDTO?.screenshotBase64 != nil || hasUploadedAttachments else { return }
            let savedDraft = thread.draftText
            let savedSelection = activeSelection
            let savedScreenshot = capturedScreenshot
            let savedBannerContext = savedSelection.map {
                makeContextDisplay(for: $0, screenshot: savedScreenshot, isCapturing: false)
            }

            thread.draftText = ""
            floatingPanelController.miniChatController.setPendingRepickContext(nil)
            cancelInFlightCapture()
            wipeEphemeralMemory()

            let clientInstanceID = ClientToolsCoordinator.existingValidClientInstanceID(defaults: defaults)
            let sent = await workspaceStore.threadStore.sendQuickChatMessage(
                botID: botID,
                content: trimmed,
                ephemeralContext: outboundDTO,
                clientInstanceID: clientInstanceID,
                sourceBadge: badge,
                includeThreadQuoteAndAttachments: true
            )
            if sent == nil {
                // R1-P2-7 / R4-P2: Restore draft only if user has not already started typing a new one.
                if thread.draftText.isEmpty {
                    thread.draftText = savedDraft
                }
                activeSelection = savedSelection
                capturedScreenshot = savedScreenshot
                if let savedBannerContext {
                    floatingPanelController.miniChatController.setPendingRepickContext(
                        savedBannerContext,
                        hasReadyScreenshot: savedScreenshot != nil
                    )
                }
            }
            floatingPanelController.miniChatController.syncFromThread(resetScrollToBottom: sent != nil)
        } else {
            await workspaceStore.threadStore.sendMessage(botID: botID, contentOverride: nil)
            floatingPanelController.miniChatController.syncFromThread(resetScrollToBottom: true)
        }
    }

    private func awaitInFlightCaptureIfNeeded(timeoutNanoseconds: UInt64) async {
        guard let task = captureTask, isCapturingRegion else { return }
        await withTaskGroup(of: Void.self) { group in
            group.addTask {
                await task.value
            }
            group.addTask {
                try? await Task.sleep(nanoseconds: timeoutNanoseconds)
            }
            _ = await group.next()
            group.cancelAll()
        }
    }

    // MARK: - Stage 4 Status-Bar Fly-Back & Dismiss Guards

    public func cancelAndFlyBack(
        from startPoint: CGPoint? = nil,
        restoreFocus: Bool = true,
        reduceMotionOverride: Bool? = nil
    ) {
        guard stage != .hidden && stage != .flyingBackToStatusBar else { return }
        stageSessionGeneration &+= 1
        let origin = startPoint ?? (stage.isPicking
            ? pickerController.currentAvatarScreenCenter()
            : floatingPanelController.currentFlyBackOrigin())

        cancelInFlightCapture()
        removeStage2DismissMonitors()
        // UI-P1-4: Execute genuine 0.12s alpha fade-out on visible panels instead of instant 0.00s hard cut.
        pickerController.fadeOutAndHide(duration: 0.12)
        floatingPanelController.fadeOutAndHide(duration: 0.12)
        wipeEphemeralMemory()
        isReturningToMiniChatAfterRepick = false
        holdOpen = false

        let targetPoint = StatusBarController.resolvedFlyBackTargetPoint(
            anchorRect: statusBarAnchorRectProvider?(),
            from: origin,
            screenFrames: screenFramesProvider(),
            visibleFrames: screenVisibleFramesProvider()
        )
        let avatarImage = pickerController.staticAvatarImage(for: resolvedBot)

        stage = .flyingBackToStatusBar
        if restoreFocus {
            restorePreviousFrontmostApp()
        } else {
            previousFrontmostApp = nil
        }

        flyBackAnimator.flyBack(
            from: origin,
            to: targetPoint,
            avatarImage: avatarImage,
            reduceMotionOverride: reduceMotionOverride,
            onArrival: { [weak self] in
                self?.onStatusBarArrivalPulse?()
            },
            onComplete: { [weak self] in
                guard let self, self.stage == .flyingBackToStatusBar else { return }
                self.stage = .hidden
            }
        )
    }

    /// Evaluates outside-click events:
    /// - Stage 2 (`composingCapsule`): dismisses to Stage 4 (respecting IME composition, `holdOpen`, and `150ms` blur grace).
    /// - Stage 3 (`miniChatExpanded`): **STRICTLY NO-OP** (Owner decision: Stage 3 stays persistently open on outside click!).
    public func handleOutsideClick(at screenPoint: CGPoint) {
        guard stage == .composingCapsule else { return }
        guard !floatingPanelController.capsuleView.hasActiveIMEMarkedText else { return }
        guard !holdOpen else { return }
        guard (nowProvider() - stage2PresentedAt) >= Self.blurGracePeriodSeconds else { return }
        guard !floatingPanelController.panel.frame.contains(screenPoint) else { return }
        cancelAndFlyBack(from: floatingPanelController.currentFlyBackOrigin(), restoreFocus: false)
    }

    public func handleApplicationDidResignActive() {
        // Stage 3 stays persistently open when the user switches back to the source app!
        guard stage == .composingCapsule else { return }
        guard !floatingPanelController.capsuleView.hasActiveIMEMarkedText else { return }
        guard !holdOpen else { return }
        guard (nowProvider() - stage2PresentedAt) >= Self.blurGracePeriodSeconds else { return }
        cancelAndFlyBack(from: floatingPanelController.currentFlyBackOrigin(), restoreFocus: false)
    }

    @discardableResult
    public func handleEscapeKey() -> Bool {
        switch stage {
        case .picking:
            pickerController.handleRightClickOrEscape()
            return true
        case .composingCapsule:
            if floatingPanelController.capsuleView.hasActiveIMEMarkedText {
                return false
            }
            if holdOpen { return false }
            cancelAndFlyBack(from: floatingPanelController.currentFlyBackOrigin())
            return true
        case .miniChatExpanded:
            if floatingPanelController.miniChatController.hasActiveIMEMarkedText {
                return false
            }
            if holdOpen { return false }
            cancelAndFlyBack(from: floatingPanelController.currentFlyBackOrigin())
            return true
        case .hidden, .flyingBackToStatusBar:
            return false
        }
    }

    // MARK: - Background Region Capture (User-Initiated TCC Only)

    /// Captures the picked element or drag marquee asynchronously in the background.
    /// Critical permission rule (PRD / Spec §2.2):
    /// User-initiated Stage 1 picks are governed ONLY by macOS TCC (`CGPreflightScreenCaptureAccess`)
    /// and `ForbiddenTargets` / `AXSecureTextField` — NEVER blocked by `allowScreenCapture` or `quickChatAutoContext`!
    private func startBackgroundRegionCapture(
        for selection: QuickChatPickedSelection,
        excludingWindowIDs: [CGWindowID]
    ) {
        // R1-P0-1 secondary defense: never capture protected or private-browsing windows.
        guard !selection.isProtected, !selection.snapshot.privateBrowsingRedacted else { return }
        guard isScreenRecordingGrantedProvider() else {
            return
        }

        captureGeneration &+= 1
        let gen = captureGeneration
        captureTask?.cancel()
        isCapturingRegion = true

        captureTask = Task { @MainActor [weak self] in
            guard let self else { return }
            defer {
                if self.captureGeneration == gen {
                    self.isCapturingRegion = false
                }
            }

            do {
                let result = try await self.screenCaptureService.capture(
                    region: .rect(
                        selection.cgRect,
                        displayID: selection.displayID,
                        excludingWindowIDs: excludingWindowIDs
                    )
                )
                guard !Task.isCancelled, self.captureGeneration == gen else { return }
                guard self.stage == .composingCapsule || self.stage == .miniChatExpanded else { return }
                let thumb = NSImage(data: result.data)
                let shot = QuickChatEphemeralScreenshot(
                    data: result.data,
                    mediaType: result.mediaType,
                    width: result.width,
                    height: result.height,
                    regionActual: result.regionActual,
                    thumbnailImage: thumb
                )
                self.capturedScreenshot = shot
                if self.stage == .composingCapsule {
                    self.floatingPanelController.capsuleView.updateScreenshotReady(true, thumbnail: thumb)
                } else if self.stage == .miniChatExpanded, let sel = self.activeSelection {
                    let updated = self.makeContextDisplay(for: sel, screenshot: shot, isCapturing: false)
                    self.floatingPanelController.miniChatController.setPendingRepickContext(updated, hasReadyScreenshot: true)
                }
            } catch {
                // Silent graceful degradation (2×2 TCC matrix): keep AX text/app metadata intact, zero modal alerts.
            }
        }
    }

    private func cancelInFlightCapture() {
        captureGeneration &+= 1
        captureTask?.cancel()
        captureTask = nil
        isCapturingRegion = false
    }

    // MARK: - Ephemeral Payload & Source Badge Construction

    public func buildOutboundEphemeralContext() -> QuickChatEphemeralContextDTO? {
        guard let selection = activeSelection,
              !selection.isProtected,
              !selection.snapshot.privateBrowsingRedacted
        else { return nil }
        let snap = selection.snapshot
        let screenshotB64 = capturedScreenshot.flatMap { $0.data.isEmpty ? nil : $0.data.base64EncodedString() }
        let screenshotMime = screenshotB64 != nil ? capturedScreenshot?.mediaType : nil

        let dto = QuickChatEphemeralContextDTO(
            appName: snap.appName.isEmpty ? nil : snap.appName,
            windowTitle: snap.windowTitle.isEmpty ? nil : snap.windowTitle,
            browserURL: snap.browserURL.isEmpty ? nil : snap.browserURL,
            selectedText: snap.selectedText.isEmpty ? nil : snap.selectedText,
            screenshotBase64: screenshotB64,
            screenshotMimeType: screenshotMime
        )
        return dto.isEmpty ? nil : dto
    }

    public func buildSourceBadgeForCurrentSelection(botID: String? = nil) -> EphemeralMessageSourceBadge? {
        guard let selection = activeSelection,
              !selection.isProtected,
              !selection.snapshot.privateBrowsingRedacted
        else { return nil }
        let snap = selection.snapshot
        let thumbPNG = selection.isCustomRegion ? makeSmallBadgeThumbnailPNG(from: capturedScreenshot?.thumbnailImage) : nil
        let previewData = makeBoundedPreviewData(from: capturedScreenshot)
        let bundleID = snap.bundleID.isEmpty ? nil : snap.bundleID
        let appName = snap.appName.isEmpty ? nil : snap.appName
        let snippet = selection.snippet.isEmpty ? nil : selection.snippet
        let fullExcerpt = !snap.selectedText.isEmpty ? snap.selectedText : snippet
        guard bundleID != nil || appName != nil || thumbPNG != nil || previewData != nil else { return nil }
        return EphemeralMessageSourceBadge(
            botID: botID ?? resolvedBotID,
            bundleID: bundleID,
            appName: appName,
            snippet: snippet,
            fullExcerpt: fullExcerpt,
            isCustomRegion: selection.isCustomRegion,
            thumbnailPNGData: thumbPNG,
            previewImageData: previewData
        )
    }

    /// Aspect-fill center-cropped `48×48` PNG thumbnail (UI-P1-5: zero aspect distortion on wide/tall selections).
    public func makeSmallBadgeThumbnailPNG(from image: NSImage?) -> Data? {
        guard let image, image.size.width > 0, image.size.height > 0 else { return nil }
        let targetSize = NSSize(width: 48, height: 48)
        let src = image.size
        let cropRect: NSRect
        if src.width > src.height {
            let side = src.height
            cropRect = NSRect(x: (src.width - side) * 0.5, y: 0, width: side, height: side)
        } else {
            let side = src.width
            cropRect = NSRect(x: 0, y: (src.height - side) * 0.5, width: side, height: side)
        }

        let rep = NSBitmapImageRep(
            bitmapDataPlanes: nil,
            pixelsWide: Int(targetSize.width),
            pixelsHigh: Int(targetSize.height),
            bitsPerSample: 8,
            samplesPerPixel: 4,
            hasAlpha: true,
            isPlanar: false,
            colorSpaceName: .deviceRGB,
            bytesPerRow: 0,
            bitsPerPixel: 0
        )
        guard let rep else { return nil }
        NSGraphicsContext.saveGraphicsState()
        let ctx = NSGraphicsContext(bitmapImageRep: rep)
        ctx?.imageInterpolation = .high
        NSGraphicsContext.current = ctx
        image.draw(in: NSRect(origin: .zero, size: targetSize), from: cropRect, operation: .copy, fraction: 1.0)
        NSGraphicsContext.restoreGraphicsState()
        return rep.representation(using: .png, properties: [:])
    }

    private func makeBoundedPreviewData(from screenshot: QuickChatEphemeralScreenshot?) -> Data? {
        guard let screenshot, !screenshot.data.isEmpty else { return nil }
        if screenshot.data.count <= EphemeralMessageSourceBadge.maxPreviewImageBytes {
            return screenshot.data
        }
        // Downscale into a lightweight <= 256 KiB JPEG preview for click-to-preview popover (UI-P1-5).
        guard let image = screenshot.thumbnailImage, image.size.width > 0, image.size.height > 0 else {
            return nil
        }
        let maxEdge: CGFloat = 560
        let scale = min(1.0, maxEdge / max(image.size.width, image.size.height))
        let w = max(1, Int((image.size.width * scale).rounded()))
        let h = max(1, Int((image.size.height * scale).rounded()))
        guard let rep = NSBitmapImageRep(
            bitmapDataPlanes: nil,
            pixelsWide: w,
            pixelsHigh: h,
            bitsPerSample: 8,
            samplesPerPixel: 4,
            hasAlpha: false,
            isPlanar: false,
            colorSpaceName: .deviceRGB,
            bytesPerRow: 0,
            bitsPerPixel: 0
        ) else {
            return nil
        }
        NSGraphicsContext.saveGraphicsState()
        let ctx = NSGraphicsContext(bitmapImageRep: rep)
        ctx?.imageInterpolation = .high
        NSGraphicsContext.current = ctx
        image.draw(in: NSRect(x: 0, y: 0, width: w, height: h), from: .zero, operation: .copy, fraction: 1.0)
        NSGraphicsContext.restoreGraphicsState()
        guard let jpeg = rep.representation(using: .jpeg, properties: [.compressionFactor: 0.72]),
              jpeg.count <= EphemeralMessageSourceBadge.maxPreviewImageBytes
        else {
            return nil
        }
        return jpeg
    }

    private func makeContextDisplay(
        for selection: QuickChatPickedSelection,
        screenshot: QuickChatEphemeralScreenshot?,
        isCapturing: Bool
    ) -> QuickChatCapsuleContextDisplay {
        let appName = selection.snapshot.appName.isEmpty
            ? session.languageCoordinator.localized("quickchat.v2.picker.screen_region")
            : selection.snapshot.appName
        return QuickChatCapsuleContextDisplay(
            appIcon: selection.appIcon,
            thumbnailImage: screenshot?.thumbnailImage,
            appName: appName,
            snippet: selection.snippet,
            isCustomRegion: selection.isCustomRegion,
            isProtected: selection.isProtected,
            isCapturingScreenshot: isCapturing,
            captureNoticeText: selection.isProtected ? selection.snippet : nil
        )
    }

    private func wipeEphemeralMemory() {
        activeSelection = nil
        capturedScreenshot = nil
    }

    // MARK: - Wiring & Focus Helpers

    private func wireCallbacks() {
        pickerController.onAction = { [weak self] action in
            self?.handlePickerAction(action)
        }
        pickerController.onDirectTypeKeyEvent = { [weak self] event in
            guard let self, case .picking = self.stage else { return }
            self.pickerController.hideImmediately()
            if self.isReturningToMiniChatAfterRepick {
                self.isReturningToMiniChatAfterRepick = false
                self.stage = .miniChatExpanded
                self.floatingPanelController.restoreMiniChatAfterRepick(pendingContext: nil)
                return
            }
            self.enterStage2Capsule(selection: nil, initialText: "", triggeringKeyEvent: event)
        }
        pickerController.onDraggingStateChanged = { [weak self] dragging in
            guard let self, case .picking = self.stage else { return }
            self.stage = .picking(dragging ? .dragging : .hovering)
        }

        floatingPanelController.onEscapePressed = { [weak self] in
            self?.handleEscapeKey() ?? false
        }

        floatingPanelController.capsuleView.onSubmit = { [weak self] draft in
            Task { @MainActor [weak self] in
                await self?.submitStage2Draft(draft)
            }
        }
        floatingPanelController.capsuleView.onClearContext = { [weak self] in
            guard let self else { return }
            self.cancelInFlightCapture()
            self.wipeEphemeralMemory()
            self.pickerController.hideImmediately()
        }
        floatingPanelController.capsuleView.onEscapePressed = { [weak self] in
            _ = self?.handleEscapeKey()
        }

        let mini = floatingPanelController.miniChatController
        mini.onCloseRequested = { [weak self] in
            self?.cancelAndFlyBack(from: self?.floatingPanelController.currentFlyBackOrigin())
        }
        mini.onOpenInMainWindowRequested = { [weak self] botID in
            let target = botID ?? self?.resolvedBotID
            self?.dismissImmediately(restoreFocus: false)
            self?.onOpenInMainWindow?(target)
        }
        mini.onRepickScreenContextRequested = { [weak self] in
            self?.startStage1Picking(returningToMiniChat: true)
        }
        mini.onBotSelected = { [weak self] botID in
            self?.stageSessionGeneration &+= 1
            self?.selectedBotID = botID
        }
        mini.onSendMessage = { [weak self] text in
            Task { @MainActor [weak self] in
                await self?.submitStage3FollowUp(text)
            }
        }
        mini.onStopRun = { [weak self] in
            guard let self, let botID = self.resolvedBotID else { return }
            Task { @MainActor [weak self] in
                await self?.workspaceStore.threadStore.stopActiveRun(botID: botID)
            }
        }
        mini.onMenuTrackingChanged = { [weak self] tracking in
            self?.holdOpen = tracking
        }
        mini.onClearPendingRepickContext = { [weak self] in
            self?.cancelInFlightCapture()
            self?.wipeEphemeralMemory()
        }
    }

    private func handleLanguageChanged() {
        if stage == .composingCapsule {
            floatingPanelController.capsuleView.configure(
                botName: resolvedBot?.name ?? "Fairy",
                context: activeSelection.map { makeContextDisplay(for: $0, screenshot: capturedScreenshot, isCapturing: isCapturingRegion) },
                hasReadyScreenshot: capturedScreenshot != nil,
                initialText: nil
            )
        } else if stage == .miniChatExpanded {
            floatingPanelController.miniChatController.syncFromThread()
        }
    }

    private func installStage2DismissMonitorsIfNeeded() {
        guard installSystemEventMonitors else { return }
        removeStage2DismissMonitors()

        globalMouseMonitor = NSEvent.addGlobalMonitorForEvents(matching: [.leftMouseDown, .rightMouseDown]) { [weak self] _ in
            let loc = NSEvent.mouseLocation
            Task { @MainActor [weak self] in
                self?.handleOutsideClick(at: loc)
            }
        }

        localMouseMonitor = NSEvent.addLocalMonitorForEvents(matching: [.leftMouseDown, .rightMouseDown]) { [weak self] event in
            guard let self else { return event }
            if event.window === self.floatingPanelController.panel { return event }
            if event.window?.parent === self.floatingPanelController.panel { return event }
            let loc = NSEvent.mouseLocation
            self.handleOutsideClick(at: loc)
            return event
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

    private func removeStage2DismissMonitors() {
        if let m = globalMouseMonitor {
            NSEvent.removeMonitor(m)
            globalMouseMonitor = nil
        }
        if let m = localMouseMonitor {
            NSEvent.removeMonitor(m)
            localMouseMonitor = nil
        }
        if let o = resignActiveObserver {
            NotificationCenter.default.removeObserver(o)
            resignActiveObserver = nil
        }
    }

    private func rememberPreviousFrontmostApp() {
        let front = NSWorkspace.shared.frontmostApplication
        if let front, front.processIdentifier != ProcessInfo.processInfo.processIdentifier {
            previousFrontmostApp = front
        } else {
            previousFrontmostApp = nil
        }
    }

    private func restorePreviousFrontmostApp() {
        guard let prev = previousFrontmostApp, !prev.isTerminated else {
            previousFrontmostApp = nil
            return
        }
        previousFrontmostApp = nil
        // R1-P1-10: Only restore previous app if Fairy itself is still the frontmost app;
        // never steal focus back if the user already clicked/switched to another app!
        guard NSWorkspace.shared.frontmostApplication?.processIdentifier == ProcessInfo.processInfo.processIdentifier else {
            return
        }
        prev.activate(options: [])
    }

    private static func defaultVisibleFrame(for point: CGPoint?) -> CGRect {
        let target = point ?? NSEvent.mouseLocation
        if let screen = NSScreen.screens.first(where: { $0.frame.contains(target) }) {
            return screen.visibleFrame
        }
        return NSScreen.main?.visibleFrame
            ?? NSScreen.screens.first?.visibleFrame
            ?? CGRect(x: 0, y: 0, width: 1440, height: 900)
    }
}
