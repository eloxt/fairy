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
        case .sidebarRow: return 180
        case .pinnedGrid2Col, .pinnedGrid3Col: return 72
        case .narrowRail: return 60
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

/// Pure coordinate-normalization calculator for 3D Bot avatar eye/head tracking.
/// Always normalizes relative to `avatarCenter` using full `radiusX / radiusY`
/// (NEVER clamped to `min(halfW, hoverRadius)`).
public enum BotAvatarHoverGeometry {
    public static func normalizedPointer(
        point: CGPoint,
        avatarCenter: CGPoint,
        radiusX: CGFloat,
        radiusY: CGFloat
    ) -> (x: Double, y: Double) {
        let safeRadiusX = max(12.0, radiusX)
        let safeRadiusY = max(12.0, radiusY)
        let nx = max(-1.0, min(1.0, Double((point.x - avatarCenter.x) / safeRadiusX)))
        let ny = max(-1.0, min(1.0, Double((point.y - avatarCenter.y) / safeRadiusY)))
        return (nx, ny)
    }
}

/// `@MainActor` live driver binding `BotAvatarPlaybackStateMachine` to `BotAvatarMacView`
/// with a zero-flicker `ZStack` handoff:
/// - Static `Image` remains visible (`isStaticImageVisible == true`) while `MTKView` mounts and initializes.
/// - Only after `markFirstFramePresented()` confirms the first Metal frame was encoded & scheduled does
///   `isStaticImageVisible` flip to `false`.
/// - On hover exit / settle, `isStaticImageVisible` flips back to `true` FIRST, then `isMTKViewMounted`
///   tears down on the next run-loop frame (zero transparent flash frames).
@MainActor
@Observable
public final class BotAvatarMacLiveDriver {
    public private(set) var shouldMountMTKView: Bool = false
    public private(set) var isMTKViewMounted: Bool = false
    public private(set) var didPresentFirstFrame: Bool = false
    public private(set) var currentMood: BotAvatarMood = .idle

    /// Static bottom layer stays opaque until live Metal has actually presented its first frame,
    /// and immediately becomes opaque again before `MTKView` unmounts on settle.
    public var isStaticImageVisible: Bool {
        !(shouldMountMTKView && isMTKViewMounted && didPresentFirstFrame)
    }

    var isHoveringForTesting: Bool { stateMachine.isHovering }
    var stateMachineShouldMountForTesting: Bool { stateMachine.shouldMountMTKView }

    private var stateMachine: BotAvatarPlaybackStateMachine
    private var lastFrameTimestamp: CFTimeInterval?
    private var unmountGeneration: UInt64 = 0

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
        self.isMTKViewMounted = stateMachine.shouldMountMTKView
        self.didPresentFirstFrame = false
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

    public func markFirstFramePresented() {
        guard shouldMountMTKView && isMTKViewMounted else { return }
        if !didPresentFirstFrame {
            didPresentFirstFrame = true
        }
    }

    public func completeDeferredUnmountIfPending() {
        guard !shouldMountMTKView && isMTKViewMounted else { return }
        isMTKViewMounted = false
        didPresentFirstFrame = false
    }

    /// Immediately restores the static underlay and unmounts any live `MTKView` without waiting
    /// for a settle animation. Used by `SidebarRowHoverCoordinator` to guarantee at most one active
    /// Metal driver during rapid cursor sweeps across rows.
    public func forceIdleImmediately() {
        unmountGeneration &+= 1
        stateMachine.teardown()
        lastFrameTimestamp = nil
        shouldMountMTKView = false
        didPresentFirstFrame = false
        isMTKViewMounted = false
        currentMood = stateMachine.currentMood
    }

    public func teardown() {
        unmountGeneration &+= 1
        stateMachine.teardown()
        lastFrameTimestamp = nil
        shouldMountMTKView = false
        didPresentFirstFrame = false
        isMTKViewMounted = false
        currentMood = stateMachine.currentMood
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
        let nextNeedsLive = stateMachine.shouldMountMTKView
        if nextNeedsLive {
            unmountGeneration &+= 1
            if !shouldMountMTKView {
                shouldMountMTKView = true
            }
            if !isMTKViewMounted {
                didPresentFirstFrame = false
                isMTKViewMounted = true
            }
        } else if shouldMountMTKView || isMTKViewMounted {
            // Step 1: immediately restore static image (`isStaticImageVisible == true`) while MTKView stays mounted.
            shouldMountMTKView = false
            didPresentFirstFrame = false
            lastFrameTimestamp = nil
            // Step 2: unmount MTKView on the next main-loop turn after static image has rendered.
            unmountGeneration &+= 1
            let gen = unmountGeneration
            DispatchQueue.main.async { [weak self] in
                guard let self, self.unmountGeneration == gen, !self.shouldMountMTKView else { return }
                self.isMTKViewMounted = false
            }
        }
        if currentMood != stateMachine.currentMood {
            currentMood = stateMachine.currentMood
        }
    }
}

/// Zero-idle-power, zero-flicker 3D pure-flat dual-eye Bot Avatar view for macOS.
/// - Uses a `ZStack` overlay: static `Image(nsImage:)` stays mounted underneath while `MTKView` warms up
///   its first Metal frame (`didPresentFirstFrame`), then hides cleanly; on exit, static `Image` reappears
///   first and `MTKView` unmounts on the next frame (0 transparent flash frames).
/// - Supports optional `externalDriver` (used by full-row sidebar hover tracking) which disables the
///   internal `HoverTrackingOverlay` to avoid duplicate `NSTrackingArea`s.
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
    public let externalDriver: BotAvatarMacLiveDriver?

    @Environment(\.colorScheme) private var colorScheme
    @Environment(\.displayScale) private var displayScale
    @Environment(\.accessibilityReduceMotion) private var envReduceMotion
    @Environment(\.locale) private var envLocale

    @State private var ownedDriver: BotAvatarMacLiveDriver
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
        accessibilityLocale: String? = nil,
        externalDriver: BotAvatarMacLiveDriver? = nil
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
        self.externalDriver = externalDriver
        _ownedDriver = State(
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
        accessibilityLocale: String? = nil,
        externalDriver: BotAvatarMacLiveDriver? = nil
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
            accessibilityLocale: accessibilityLocale,
            externalDriver: externalDriver
        )
    }

    private var activeDriver: BotAvatarMacLiveDriver {
        externalDriver ?? ownedDriver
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

    private var shouldMountMetalOverlay: Bool {
        _ = metalReadyVersion
        return !effectiveReduceMotion
            && BotAvatarMacMetalRenderer.shared.isMetalAvailable
            && activeDriver.isMTKViewMounted
    }

    public var body: some View {
        let driver = activeDriver
        let staticImage = BotAvatarMacStaticCache.shared.image(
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
        let showStatic = !shouldMountMetalOverlay || driver.isStaticImageVisible

        ZStack {
            // Persistent zero-flicker static underlay: remains opaque until MTKView commits its first frame,
            // and restores opacity before MTKView unmounts.
            Image(nsImage: staticImage)
                .resizable()
                .interpolation(.high)
                .frame(width: canvasSize, height: canvasSize)
                .opacity(showStatic ? 1 : 0)
                .id(metalReadyVersion)

            if shouldMountMetalOverlay {
                BotAvatarMacMTKViewRepresentable(
                    shape: shape,
                    color: color,
                    mode: colorMode,
                    dipSize: size,
                    canvasDip: canvasSize,
                    ringState: ringState,
                    driver: driver
                )
            }

            if externalDriver == nil && interactiveHover && !effectiveReduceMotion {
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
            let radius = hoverRadius > 0 ? hoverRadius : max(bounds.width, bounds.height) * 0.5
            return BotAvatarHoverGeometry.normalizedPointer(
                point: local,
                avatarCenter: CGPoint(x: bounds.midX, y: bounds.midY),
                radiusX: radius,
                radiusY: radius
            )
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
            let driver = parent.driver
            let params = driver.stepFrame(
                shape: parent.shape,
                color: parent.color,
                mode: parent.mode,
                dipSize: parent.dipSize,
                canvasDip: parent.canvasDip,
                ringState: parent.ringState
            )
            let needsFirstFrameSignal = !driver.didPresentFirstFrame
            let scheduledHandler: (@Sendable () -> Void)?
            if needsFirstFrameSignal {
                scheduledHandler = { [weak driver] in
                    Task { @MainActor in
                        driver?.markFirstFramePresented()
                    }
                }
            } else {
                scheduledHandler = nil
            }
            let encoded = BotAvatarMacMetalRenderer.shared.encodeLiveFrame(
                into: view,
                params: params,
                displayScale: scale,
                onScheduled: scheduledHandler
            )
            if encoded && needsFirstFrameSignal && ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] != nil {
                driver.markFirstFramePresented()
            }
        }
    }
}
