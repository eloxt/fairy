import AppKit
import FairyCore
import MetalKit
import QuartzCore
import SwiftUI

/// Standard macOS avatar slot presets matching `fairy-macos-ui-spec-v1-0.md` Section 2.
public enum BotAvatarMacSlot: Sendable, Equatable {
    case sidebarRow
    case pinnedGrid2Col
    case pinnedGrid3Col
    case narrowRail
    case pickerTile
    case hero
    case newBotPreview
    case topCapsule
    case quickChatHeader
    case shimmerTail
    case custom(size: CGFloat, restPose: BotAvatarRestPose, hoverRadius: CGFloat, interactiveHover: Bool)

    public var dipSize: CGFloat {
        switch self {
        case .sidebarRow: return 44
        case .pinnedGrid2Col: return 58
        case .pinnedGrid3Col: return 54
        case .narrowRail: return 46
        case .pickerTile: return 36
        case .hero: return 64
        case .newBotPreview: return 96
        case .topCapsule: return 22
        case .quickChatHeader: return 20
        case .shimmerTail: return 28
        case .custom(let size, _, _, _): return size
        }
    }

    public var defaultRestPose: BotAvatarRestPose {
        switch self {
        case .sidebarRow, .pinnedGrid2Col, .pinnedGrid3Col, .narrowRail, .pickerTile:
            return .lookUpRight
        case .hero, .newBotPreview, .topCapsule, .quickChatHeader, .shimmerTail:
            return .center
        case .custom(_, let restPose, _, _):
            return restPose
        }
    }

    public var hoverRadius: CGFloat {
        switch self {
        case .sidebarRow: return 84
        case .pinnedGrid2Col, .pinnedGrid3Col: return 54
        case .narrowRail: return 52
        case .hero: return 100
        case .newBotPreview: return 124
        case .pickerTile, .topCapsule, .quickChatHeader, .shimmerTail: return 0
        case .custom(_, _, let radius, _): return radius
        }
    }

    public var interactiveHover: Bool {
        switch self {
        case .sidebarRow, .pinnedGrid2Col, .pinnedGrid3Col, .narrowRail, .hero, .newBotPreview:
            return true
        case .pickerTile, .topCapsule, .quickChatHeader, .shimmerTail:
            return false
        case .custom(_, _, _, let interactive):
            return interactive
        }
    }
}

/// Deterministic, UI-free state machine enforcing the 0% idle CPU/GPU guarantee:
/// - Resting `.idle` without hover keeps `shouldMountMTKView == false` (renders static cached `NSImage`).
/// - Mouse hover or non-`.idle` mood mounts `MTKView` (`shouldMountMTKView == true`).
/// - After `mouseExited` (`endTouch()`), steps until `motionController.isSettled` (`< 0.002`) && `currentMood == .idle`,
///   then immediately unmounts `MTKView` (`shouldMountMTKView == false`) back to static cache with zero visual jump.
public struct BotAvatarPlaybackStateMachine: Sendable, Equatable {
    public enum PlaybackMode: Sendable, Equatable {
        case staticIdle
        case liveActive
    }

    public private(set) var restPose: BotAvatarRestPose
    public private(set) var interactiveHover: Bool
    public private(set) var reduceMotion: Bool
    public private(set) var isHovering: Bool = false
    public private(set) var currentMood: BotAvatarMood = .idle
    public private(set) var playbackMode: PlaybackMode = .staticIdle
    public private(set) var motionController: BotAvatarMotionController

    private var animPhaseStart: TimeInterval = 0
    private var currentTime: TimeInterval = 0
    private var hasSteppedLiveFrame: Bool = false

    public var shouldMountMTKView: Bool {
        playbackMode == .liveActive
    }

    public init(
        restPose: BotAvatarRestPose = .center,
        interactiveHover: Bool = true,
        mood: BotAvatarMood = .idle,
        reduceMotion: Bool = false,
        now: TimeInterval = 0
    ) {
        self.restPose = restPose
        self.interactiveHover = interactiveHover
        self.reduceMotion = reduceMotion
        self.currentMood = mood
        self.currentTime = now
        self.animPhaseStart = now
        var controller = BotAvatarMotionController(restPose: restPose)
        if mood != .idle {
            controller.snapToStaticMood(mood)
        }
        self.motionController = controller
        recomputePlaybackMode()
    }

    public mutating func configure(
        restPose: BotAvatarRestPose,
        interactiveHover: Bool,
        mood: BotAvatarMood,
        reduceMotion: Bool,
        now: TimeInterval
    ) {
        let restChanged = self.restPose != restPose
        let moodChanged = self.currentMood != mood
        self.restPose = restPose
        self.interactiveHover = interactiveHover
        self.reduceMotion = reduceMotion
        self.currentTime = now

        if restChanged {
            var next = BotAvatarMotionController(restPose: restPose)
            if mood != .idle {
                next.snapToStaticMood(mood)
            }
            self.motionController = next
            self.currentMood = mood
            self.animPhaseStart = now
            self.hasSteppedLiveFrame = false
        } else if moodChanged {
            self.currentMood = mood
            self.animPhaseStart = now
            if reduceMotion {
                motionController.snapToStaticMood(mood)
            } else {
                motionController.invalidateSettledIfNeeded(for: mood)
            }
        }

        if reduceMotion {
            isHovering = false
            motionController.snapToStaticMood(mood)
            hasSteppedLiveFrame = false
        }

        recomputePlaybackMode()
    }

    public mutating func handleMouseEntered(normalizedX: Double = 0, normalizedY: Double = 0) {
        guard interactiveHover, !reduceMotion else { return }
        isHovering = true
        motionController.setTouchNormalized(x: normalizedX, y: normalizedY)
        recomputePlaybackMode()
    }

    public mutating func handleMouseMoved(normalizedX: Double, normalizedY: Double) {
        guard interactiveHover, !reduceMotion else { return }
        isHovering = true
        motionController.setTouchNormalized(x: normalizedX, y: normalizedY)
        recomputePlaybackMode()
    }

    public mutating func handleMouseExited() {
        guard isHovering || motionController.isTouching else { return }
        isHovering = false
        motionController.endTouch()
        recomputePlaybackMode()
    }

    public mutating func teardown() {
        isHovering = false
        motionController.snapToStaticMood(currentMood)
        hasSteppedLiveFrame = false
        playbackMode = .staticIdle
    }

    public mutating func step(
        dt: Double,
        now: TimeInterval,
        shape: BotAvatarShape,
        color: BotAvatarColorID,
        mode: BotAvatarColorMode,
        dipSize: CGFloat,
        canvasDip: CGFloat,
        ringState: BotAvatarRingState
    ) -> BotAvatarRenderParams {
        let safeDt = max(0.001, min(0.05, dt))
        currentTime = now
        hasSteppedLiveFrame = true

        if reduceMotion {
            motionController.snapToStaticMood(currentMood)
            recomputePlaybackMode()
            return BotAvatarRenderParams(
                shape: shape,
                color: color,
                mode: mode,
                dipSize: dipSize,
                canvasDip: canvasDip,
                pose: BotAvatarPose.staticPose(for: currentMood, restPose: restPose),
                ringState: ringState
            )
        }

        let t = max(0.0, now - animPhaseStart)
        let motionAmp = motionController.isTouching ? 0.5 : 1.0
        let moodFrame = animatedMoodFrame(mood: currentMood, t: t, motionAmp: motionAmp)

        motionController.stepWithMood(
            mood: currentMood,
            moodGazeX: moodFrame.gazeX,
            moodGazeY: moodFrame.gazeY,
            moodYawDeg: moodFrame.yawDeg,
            moodPitchDeg: moodFrame.pitchDeg,
            targetTiltDeg: moodFrame.targetTiltDeg,
            dt: safeDt,
            reduceMotion: false
        )

        let pose = motionController.composeLivePose(
            eyeOpen: moodFrame.eyeOpen,
            eyeScaleW: moodFrame.eyeScaleW,
            eyeScaleH: moodFrame.eyeScaleH,
            eyeMode: moodFrame.eyeMode,
            moodRollDeg: moodFrame.moodRollDeg
        )

        recomputePlaybackMode()

        return BotAvatarRenderParams(
            shape: shape,
            color: color,
            mode: mode,
            dipSize: dipSize,
            canvasDip: canvasDip,
            pose: pose,
            scaleX: moodFrame.scaleX,
            scaleY: moodFrame.scaleY,
            floatYDip: moodFrame.floatYDip,
            ringState: ringState
        )
    }

    private mutating func recomputePlaybackMode() {
        if reduceMotion {
            playbackMode = .staticIdle
            hasSteppedLiveFrame = false
            return
        }
        let needsLive = (currentMood != .idle) || isHovering || motionController.isTouching || !motionController.isSettled
        playbackMode = needsLive ? .liveActive : .staticIdle
        if !needsLive {
            hasSteppedLiveFrame = false
        }
    }

    private struct MoodAnimFrame {
        var eyeOpen: Double = 1.0
        var eyeScaleW: Double = 1.0
        var eyeScaleH: Double = 1.0
        var eyeMode: BotAvatarEyeMode = .normal
        var gazeX: Double = 0.0
        var gazeY: Double = 0.0
        var yawDeg: Double = 0.0
        var pitchDeg: Double = 0.0
        var targetTiltDeg: Double = 0.0
        var moodRollDeg: Double = 0.0
        var scaleX: Double = 1.0
        var scaleY: Double = 1.0
        var floatYDip: Double = 0.0
    }

    private func animatedMoodFrame(mood: BotAvatarMood, t: TimeInterval, motionAmp: Double) -> MoodAnimFrame {
        switch mood {
        case .idle:
            return MoodAnimFrame()
        case .thinking:
            let phase = t * (2.0 * .pi / 1.1)
            let sinP = sin(phase)
            return MoodAnimFrame(
                eyeOpen: 0.68,
                gazeX: 0.28 * sin(t * 0.9),
                gazeY: -0.32,
                pitchDeg: 3.0 * sinP * motionAmp,
                scaleX: 1.0 + 0.028 * sinP * motionAmp,
                scaleY: 1.0 - 0.032 * sinP * motionAmp,
                floatYDip: -1.0 * cos(phase) * motionAmp
            )
        case .working:
            let scanPhase = t * (2.0 * .pi / 1.4)
            let nodPhase = t * (2.0 * .pi / 0.75)
            let sinScan = sin(scanPhase)
            let sinNod = sin(nodPhase)
            return MoodAnimFrame(
                eyeScaleH: 1.05,
                gazeX: 0.45 * sinScan,
                gazeY: 0.05 * sinNod,
                yawDeg: 7.0 * sinScan * motionAmp,
                pitchDeg: (1.0 + 3.0 * sinNod) * motionAmp,
                floatYDip: 0.6 * (1.0 + sinNod) * motionAmp
            )
        case .waitingUser:
            let blinkCycle = t.truncatingRemainder(dividingBy: 4.5)
            let eyeOpen = (blinkCycle > 4.39) ? 0.12 : 1.0
            return MoodAnimFrame(
                eyeOpen: eyeOpen,
                eyeScaleW: 1.12,
                eyeScaleH: 1.02,
                pitchDeg: 4.0 * motionAmp,
                targetTiltDeg: 9.0
            )
        case .feedback(.completed):
            if t < 0.85 {
                let u = t / 0.85
                let env = exp(-3.2 * u)
                let osc = sin(u * 2.0 * .pi)
                let b = 1.0 + 0.075 * env * osc * motionAmp
                return MoodAnimFrame(
                    eyeMode: .happyArc,
                    pitchDeg: 10.0 * env * osc * motionAmp,
                    scaleX: b,
                    scaleY: b
                )
            }
            return MoodAnimFrame(eyeMode: .happyArc)
        case .feedback(.error):
            if t < 1.0 {
                let u = t / 1.0
                let env = exp(-2.8 * u)
                return MoodAnimFrame(
                    eyeMode: .errorHalfLid,
                    yawDeg: 7.2 * env * sin(u * 4.0 * .pi) * motionAmp
                )
            }
            return MoodAnimFrame(eyeMode: .errorHalfLid)
        }
    }
}

/// `@MainActor` live driver binding `BotAvatarPlaybackStateMachine` to `BotAvatarMacView`.
@MainActor
@Observable
public final class BotAvatarMacLiveDriver {
    public private(set) var shouldMountMTKView: Bool = false
    public private(set) var currentMood: BotAvatarMood = .idle

    private var stateMachine: BotAvatarPlaybackStateMachine
    private var lastFrameTimestamp: CFTimeInterval?

    public init(
        restPose: BotAvatarRestPose = .center,
        interactiveHover: Bool = true,
        mood: BotAvatarMood = .idle,
        reduceMotion: Bool = false
    ) {
        let now = CACurrentMediaTime()
        self.stateMachine = BotAvatarPlaybackStateMachine(
            restPose: restPose,
            interactiveHover: interactiveHover,
            mood: mood,
            reduceMotion: reduceMotion,
            now: now
        )
        self.shouldMountMTKView = stateMachine.shouldMountMTKView
        self.currentMood = stateMachine.currentMood
    }

    public func configure(
        restPose: BotAvatarRestPose,
        interactiveHover: Bool,
        mood: BotAvatarMood,
        reduceMotion: Bool
    ) {
        stateMachine.configure(
            restPose: restPose,
            interactiveHover: interactiveHover,
            mood: mood,
            reduceMotion: reduceMotion,
            now: CACurrentMediaTime()
        )
        syncPublishedState()
    }

    public func handleMouseEntered(normalizedX: Double, normalizedY: Double) {
        stateMachine.handleMouseEntered(normalizedX: normalizedX, normalizedY: normalizedY)
        syncPublishedState()
    }

    public func handleMouseMoved(normalizedX: Double, normalizedY: Double) {
        stateMachine.handleMouseMoved(normalizedX: normalizedX, normalizedY: normalizedY)
        syncPublishedState()
    }

    public func handleMouseExited() {
        stateMachine.handleMouseExited()
        syncPublishedState()
    }

    public func teardown() {
        stateMachine.teardown()
        lastFrameTimestamp = nil
        syncPublishedState()
    }

    public func stepFrame(
        shape: BotAvatarShape,
        color: BotAvatarColorID,
        mode: BotAvatarColorMode,
        dipSize: CGFloat,
        canvasDip: CGFloat,
        ringState: BotAvatarRingState
    ) -> BotAvatarRenderParams {
        let now = CACurrentMediaTime()
        let dt: Double
        if let previous = lastFrameTimestamp {
            dt = max(0.001, min(0.05, now - previous))
        } else {
            dt = 1.0 / 60.0
        }
        lastFrameTimestamp = now

        let params = stateMachine.step(
            dt: dt,
            now: now,
            shape: shape,
            color: color,
            mode: mode,
            dipSize: dipSize,
            canvasDip: canvasDip,
            ringState: ringState
        )

        if !stateMachine.shouldMountMTKView && shouldMountMTKView {
            lastFrameTimestamp = nil
            DispatchQueue.main.async { [weak self] in
                self?.syncPublishedState()
            }
        }
        return params
    }

    private func syncPublishedState() {
        if shouldMountMTKView != stateMachine.shouldMountMTKView {
            shouldMountMTKView = stateMachine.shouldMountMTKView
            if !shouldMountMTKView {
                lastFrameTimestamp = nil
            }
        }
        if currentMood != stateMachine.currentMood {
            currentMood = stateMachine.currentMood
        }
    }
}

/// Zero-idle-power 3D pure-flat dual-eye Bot Avatar view for macOS.
/// - At rest (`mood == .idle`, no hover): renders cached `Image(nsImage:)` + lightweight `HoverTrackingOverlay`,
///   creating ZERO `MTKView` / ZERO `CVDisplayLink` (0% CPU/GPU).
/// - On hover or non-idle mood: mounts `MTKView` at native screen refresh rate (60Hz / 120Hz ProMotion),
///   feeds normalized pointer coordinates into `BotAvatarMotionController`, and destroys `MTKView` as soon as
///   it settles (`< 0.002`) back at `.idle`.
public struct BotAvatarMacView: View {
    public let shape: BotAvatarShape
    public let color: BotAvatarColorID
    public let mood: BotAvatarMood
    public let size: CGFloat
    public let canvasSize: CGFloat
    public let restPose: BotAvatarRestPose
    public let ringState: BotAvatarRingState
    public let interactiveHover: Bool
    public let hoverRadius: CGFloat
    public let exposeAccessibilityLabel: Bool
    public let accessibilityLocale: String?

    @Environment(\.colorScheme) private var colorScheme
    @Environment(\.displayScale) private var displayScale
    @Environment(\.accessibilityReduceMotion) private var envReduceMotion
    @Environment(\.locale) private var envLocale

    @State private var driver: BotAvatarMacLiveDriver
    @State private var metalReadyVersion: Int = 0

    public init(
        shape: BotAvatarShape,
        color: BotAvatarColorID,
        mood: BotAvatarMood = .idle,
        size: CGFloat,
        canvasSize: CGFloat? = nil,
        restPose: BotAvatarRestPose = .lookUpRight,
        ringState: BotAvatarRingState = .none,
        interactiveHover: Bool = true,
        hoverRadius: CGFloat? = nil,
        exposeAccessibilityLabel: Bool = false,
        accessibilityLocale: String? = nil
    ) {
        self.shape = shape
        self.color = color
        self.mood = mood
        self.size = size
        let resolvedCanvas = max(size, canvasSize ?? size)
        self.canvasSize = resolvedCanvas
        self.restPose = restPose
        self.ringState = ringState
        self.interactiveHover = interactiveHover
        self.hoverRadius = max(24, hoverRadius ?? max(size * 0.9, 52))
        self.exposeAccessibilityLabel = exposeAccessibilityLabel
        self.accessibilityLocale = accessibilityLocale
        _driver = State(
            initialValue: BotAvatarMacLiveDriver(
                restPose: restPose,
                interactiveHover: interactiveHover,
                mood: mood,
                reduceMotion: false
            )
        )
    }

    public init(
        shape: BotAvatarShape,
        color: BotAvatarColorID,
        slot: BotAvatarMacSlot,
        mood: BotAvatarMood = .idle,
        ringState: BotAvatarRingState = .none,
        canvasSize: CGFloat? = nil,
        accessibilityLocale: String? = nil
    ) {
        self.init(
            shape: shape,
            color: color,
            mood: mood,
            size: slot.dipSize,
            canvasSize: canvasSize,
            restPose: slot.defaultRestPose,
            ringState: ringState,
            interactiveHover: slot.interactiveHover,
            hoverRadius: slot.hoverRadius,
            exposeAccessibilityLabel: slot == .pickerTile,
            accessibilityLocale: accessibilityLocale
        )
    }

    public func resolvedAccessibilityLabel(fallbackLocale: String? = nil) -> String {
        guard exposeAccessibilityLabel else { return "" }
        let localeCode = accessibilityLocale ?? fallbackLocale ?? envLocale.identifier
        return shape.displayName(locale: localeCode)
    }

    private var colorMode: BotAvatarColorMode {
        colorScheme == .dark ? .dark : .light
    }

    private var effectiveReduceMotion: Bool {
        envReduceMotion || FairyAccessibility.shouldReduceMotion
    }

    private var shouldRenderLiveMetal: Bool {
        _ = metalReadyVersion
        return !effectiveReduceMotion
            && BotAvatarMacMetalRenderer.shared.isMetalAvailable
            && driver.shouldMountMTKView
    }

    public var body: some View {
        ZStack {
            if shouldRenderLiveMetal {
                BotAvatarMacMTKViewRepresentable(
                    shape: shape,
                    color: color,
                    mode: colorMode,
                    dipSize: size,
                    canvasDip: canvasSize,
                    ringState: ringState,
                    driver: driver
                )
            } else {
                let nsImage = BotAvatarMacStaticCache.shared.image(
                    shape: shape,
                    color: color,
                    mode: colorMode,
                    dipSize: size,
                    canvasDip: canvasSize,
                    displayScale: max(1.0, displayScale),
                    mood: driver.currentMood,
                    ringState: ringState,
                    restPose: restPose
                )
                Image(nsImage: nsImage)
                    .resizable()
                    .interpolation(.high)
                    .frame(width: canvasSize, height: canvasSize)
                    .id(metalReadyVersion)
            }

            if interactiveHover && !effectiveReduceMotion {
                HoverTrackingOverlay(
                    hoverRadius: hoverRadius,
                    onEntered: { nx, ny in
                        driver.handleMouseEntered(normalizedX: nx, normalizedY: ny)
                    },
                    onMoved: { nx, ny in
                        driver.handleMouseMoved(normalizedX: nx, normalizedY: ny)
                    },
                    onExited: {
                        driver.handleMouseExited()
                    }
                )
            }
        }
        .frame(width: canvasSize, height: canvasSize)
        .onAppear {
            driver.configure(
                restPose: restPose,
                interactiveHover: interactiveHover,
                mood: mood,
                reduceMotion: effectiveReduceMotion
            )
        }
        .onDisappear {
            driver.teardown()
        }
        .onChange(of: mood) { _, newMood in
            driver.configure(
                restPose: restPose,
                interactiveHover: interactiveHover,
                mood: newMood,
                reduceMotion: effectiveReduceMotion
            )
        }
        .onChange(of: restPose) { _, newRestPose in
            driver.configure(
                restPose: newRestPose,
                interactiveHover: interactiveHover,
                mood: mood,
                reduceMotion: effectiveReduceMotion
            )
        }
        .onChange(of: effectiveReduceMotion) { _, newReduce in
            driver.configure(
                restPose: restPose,
                interactiveHover: interactiveHover,
                mood: mood,
                reduceMotion: newReduce
            )
        }
        .onReceive(NotificationCenter.default.publisher(for: BotAvatarMacMetalRenderer.didBecomeReadyNotification)) { _ in
            metalReadyVersion &+= 1
        }
        .accessibilityHidden(!exposeAccessibilityLabel)
        .accessibilityLabel(resolvedAccessibilityLabel())
    }
}

/// Lightweight transparent AppKit hover tracker using `NSTrackingArea` (zero `MTKView`, zero display link).
private struct HoverTrackingOverlay: NSViewRepresentable {
    let hoverRadius: CGFloat
    let onEntered: @MainActor (Double, Double) -> Void
    let onMoved: @MainActor (Double, Double) -> Void
    let onExited: @MainActor () -> Void

    func makeNSView(context: Context) -> HoverTrackingNSView {
        let view = HoverTrackingNSView()
        view.hoverRadius = hoverRadius
        view.onEntered = onEntered
        view.onMoved = onMoved
        view.onExited = onExited
        return view
    }

    func updateNSView(_ nsView: HoverTrackingNSView, context: Context) {
        nsView.hoverRadius = hoverRadius
        nsView.onEntered = onEntered
        nsView.onMoved = onMoved
        nsView.onExited = onExited
    }

    final class HoverTrackingNSView: NSView {
        var hoverRadius: CGFloat = 52
        var onEntered: (@MainActor (Double, Double) -> Void)?
        var onMoved: (@MainActor (Double, Double) -> Void)?
        var onExited: (@MainActor () -> Void)?

        private var activeTrackingArea: NSTrackingArea?
        private var isPointerInside: Bool = false

        override var isFlipped: Bool { true }

        override func hitTest(_ point: NSPoint) -> NSView? {
            // Do not intercept clicks destined for enclosing SwiftUI Buttons or list rows.
            nil
        }

        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            if window == nil && isPointerInside {
                isPointerInside = false
                onExited?()
            }
        }

        override func updateTrackingAreas() {
            super.updateTrackingAreas()
            if let existing = activeTrackingArea {
                removeTrackingArea(existing)
            }
            let options: NSTrackingArea.Options = [
                .mouseEnteredAndExited,
                .mouseMoved,
                .activeInKeyWindow,
                .inVisibleRect,
            ]
            let area = NSTrackingArea(rect: .zero, options: options, owner: self, userInfo: nil)
            addTrackingArea(area)
            activeTrackingArea = area
        }

        override func mouseEntered(with event: NSEvent) {
            isPointerInside = true
            let norm = normalizedPointer(for: event)
            onEntered?(norm.x, norm.y)
        }

        override func mouseMoved(with event: NSEvent) {
            let norm = normalizedPointer(for: event)
            onMoved?(norm.x, norm.y)
        }

        override func mouseExited(with event: NSEvent) {
            isPointerInside = false
            onExited?()
        }

        private func normalizedPointer(for event: NSEvent) -> (x: Double, y: Double) {
            let local = convert(event.locationInWindow, from: nil)
            let halfW = max(12.0, bounds.width * 0.5)
            let halfH = max(12.0, bounds.height * 0.5)
            let radiusX = hoverRadius > 0 ? min(halfW, hoverRadius) : halfW
            let radiusY = hoverRadius > 0 ? min(halfH, hoverRadius) : halfH
            let nx = max(-1.0, min(1.0, Double((local.x - bounds.midX) / radiusX)))
            let ny = max(-1.0, min(1.0, Double((local.y - bounds.midY) / radiusY)))
            return (nx, ny)
        }
    }
}

/// `MTKView` subclass that dynamically synchronizes `preferredFramesPerSecond`
/// across 60Hz / 120Hz ProMotion displays on window attachment and screen changes.
@MainActor
private final class ScreenAwareMTKView: MTKView {
    private nonisolated(unsafe) var screenChangeObserver: NSObjectProtocol?

    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        detachScreenObserver()
        if let window {
            screenChangeObserver = NotificationCenter.default.addObserver(
                forName: NSWindow.didChangeScreenNotification,
                object: window,
                queue: .main
            ) { [weak self] _ in
                Task { @MainActor [weak self] in
                    self?.syncPreferredFramesPerSecond()
                }
            }
        }
        syncPreferredFramesPerSecond()
    }

    func detachScreenObserver() {
        if let observer = screenChangeObserver {
            NotificationCenter.default.removeObserver(observer)
            screenChangeObserver = nil
        }
    }

    func syncPreferredFramesPerSecond() {
        let raw = window?.screen?.maximumFramesPerSecond
            ?? NSScreen.main?.maximumFramesPerSecond
            ?? 60
        let targetFPS = max(60, min(120, raw))
        if preferredFramesPerSecond != targetFPS {
            preferredFramesPerSecond = targetFPS
        }
    }

    deinit {
        if let observer = screenChangeObserver {
            NotificationCenter.default.removeObserver(observer)
        }
    }
}

/// On-demand macOS `MTKView` host matching screen refresh rate (60Hz / 120Hz ProMotion) while live
/// and pausing/dismantling cleanly when returning to static cache.
private struct BotAvatarMacMTKViewRepresentable: NSViewRepresentable {
    let shape: BotAvatarShape
    let color: BotAvatarColorID
    let mode: BotAvatarColorMode
    let dipSize: CGFloat
    let canvasDip: CGFloat
    let ringState: BotAvatarRingState
    let driver: BotAvatarMacLiveDriver

    func makeCoordinator() -> Coordinator {
        Coordinator(self)
    }

    func makeNSView(context: Context) -> ScreenAwareMTKView {
        let view = ScreenAwareMTKView(frame: .zero, device: BotAvatarMacMetalRenderer.shared.device)
        view.wantsLayer = true
        view.layer?.isOpaque = false
        view.framebufferOnly = true
        view.colorPixelFormat = .bgra8Unorm
        view.clearColor = MTLClearColorMake(0, 0, 0, 0)
        view.enableSetNeedsDisplay = false
        view.isPaused = false
        view.syncPreferredFramesPerSecond()
        view.delegate = context.coordinator
        return view
    }

    func updateNSView(_ nsView: ScreenAwareMTKView, context: Context) {
        context.coordinator.parent = self
        nsView.syncPreferredFramesPerSecond()
        nsView.isPaused = false
    }

    static func dismantleNSView(_ nsView: ScreenAwareMTKView, coordinator: Coordinator) {
        nsView.detachScreenObserver()
        nsView.isPaused = true
        nsView.delegate = nil
    }

    @MainActor
    final class Coordinator: NSObject, MTKViewDelegate {
        var parent: BotAvatarMacMTKViewRepresentable

        init(_ parent: BotAvatarMacMTKViewRepresentable) {
            self.parent = parent
        }

        func mtkView(_ view: MTKView, drawableSizeWillChange size: CGSize) {}

        func draw(in view: MTKView) {
            let scale = max(1.0, view.window?.backingScaleFactor ?? NSScreen.main?.backingScaleFactor ?? 2.0)
            let params = parent.driver.stepFrame(
                shape: parent.shape,
                color: parent.color,
                mode: parent.mode,
                dipSize: parent.dipSize,
                canvasDip: parent.canvasDip,
                ringState: parent.ringState
            )
            BotAvatarMacMetalRenderer.shared.encodeLiveFrame(
                into: view,
                params: params,
                displayScale: scale
            )
        }
    }
}
