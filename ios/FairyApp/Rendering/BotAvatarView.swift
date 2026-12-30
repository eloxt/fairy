import Combine
import FairyCore
import MetalKit
import SwiftUI
import UIKit

/// Interaction tier governing GPU/sensor power budgets (`fairy-ios-ui-spec-v1-0.md` §二.2).
public enum BotAvatarSlotTier: Sendable, Equatable {
    /// Top bar capsule (`22pt`), `2x7` picker tiles (`36pt`), static list thumbnails: 100% static cached image, 0% GPU/CPU.
    case staticOnly
    /// List / pinned grid items: static at rest, mounts Metal only while touched or non-idle, never uses gyroscope.
    case interactiveList(radius: CGFloat)
    /// Hero slots (BotDetail `64pt`, Chat Empty `64pt`, NewBot Preview `96pt`): touch + gyroscope micro-parallax (`±12°`).
    case hero(radius: CGFloat)
    /// Chat tail Shimmer (`28pt`): live 5-state FSM mood expression, no touch or gyroscope.
    case shimmerTail
}

/// Zero-idle-cost 3D pure-flat dual-eye Bot Avatar view.
/// - Idle/resting states render a plain cached `Image(uiImage:)` from `BotAvatarStaticCache` (0 `MTKView`, 0 `CADisplayLink`).
/// - On-demand `MTKView` mounts ONLY while actively dragged, Hero gyro-active, or displaying an animated non-idle mood,
///   and immediately tears down once settled (`< 0.002`) or back to `.idle`.
/// - Strictly attaches ZERO gestures on `.staticOnly` and `.shimmerTail`, and uses non-blocking
///   `.simultaneousGesture(DragGesture(minimumDistance: 4))` on interactive slots so taps on parent `Button`s
///   always succeed without interception (P0-5).
public struct BotAvatarView: View {
    public let shape: BotAvatarShape
    public let color: BotAvatarColorID
    public let size: CGFloat
    public let canvasSize: CGFloat
    public let slot: BotAvatarSlotTier
    public let signals: BotAvatarMoodSignals
    public let ringState: BotAvatarRingState
    public let popTrigger: Int

    @Environment(\.colorScheme) private var colorScheme
    @Environment(\.displayScale) private var displayScale
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    @StateObject private var driver = BotAvatarLiveDriver()
    @State private var popScale: CGFloat = 1.0
    @State private var metalReadyVersion: Int = 0

    public init(
        shape: BotAvatarShape,
        color: BotAvatarColorID,
        size: CGFloat,
        canvasSize: CGFloat? = nil,
        slot: BotAvatarSlotTier = .staticOnly,
        signals: BotAvatarMoodSignals = BotAvatarMoodSignals(),
        ringState: BotAvatarRingState = .none,
        popTrigger: Int = 0
    ) {
        self.shape = shape
        self.color = color
        self.size = size
        self.canvasSize = max(size, canvasSize ?? size)
        self.slot = slot
        self.signals = signals
        self.ringState = ringState
        self.popTrigger = popTrigger
    }

    public init(
        bot: BotDTO,
        size: CGFloat,
        canvasSize: CGFloat? = nil,
        slot: BotAvatarSlotTier = .staticOnly,
        signals: BotAvatarMoodSignals = BotAvatarMoodSignals(),
        ringState: BotAvatarRingState = .none
    ) {
        self.init(
            shape: bot.normalizedShape,
            color: bot.normalizedColor,
            size: size,
            canvasSize: canvasSize,
            slot: slot,
            signals: signals,
            ringState: ringState
        )
    }

    private var colorMode: BotAvatarColorMode {
        colorScheme == .dark ? .dark : .light
    }

    private var interactiveRadius: CGFloat? {
        switch slot {
        case .interactiveList(let r), .hero(let r):
            return max(24, r)
        case .staticOnly, .shimmerTail:
            return nil
        }
    }

    private var shouldUseLiveMetal: Bool {
        _ = metalReadyVersion
        guard !reduceMotion, BotAvatarMetalRenderer.shared.isMetalAvailable else {
            return false
        }
        switch slot {
        case .staticOnly:
            return false
        case .shimmerTail:
            return driver.currentMood != .idle
        case .interactiveList, .hero:
            return driver.isLiveActive
        }
    }

    public var body: some View {
        ZStack {
            if shouldUseLiveMetal {
                BotAvatarMTKViewRepresentable(
                    shape: shape,
                    color: color,
                    mode: colorMode,
                    dipSize: size,
                    canvasDip: canvasSize,
                    ringState: ringState,
                    driver: driver
                )
            } else {
                let uiImage = BotAvatarStaticCache.shared.image(
                    shape: shape,
                    color: color,
                    mode: colorMode,
                    dipSize: size,
                    canvasDip: canvasSize,
                    displayScale: displayScale,
                    mood: driver.currentMood,
                    ringState: ringState
                )
                Image(uiImage: uiImage)
                    .resizable()
                    .interpolation(.high)
                    .frame(width: canvasSize, height: canvasSize)
                    .id(metalReadyVersion)
            }
        }
        .frame(width: canvasSize, height: canvasSize)
        .scaleEffect(reduceMotion ? 1.0 : popScale)
        .modifier(
            BotAvatarInteractiveTouchModifier(
                radius: interactiveRadius,
                canvasSize: canvasSize,
                reduceMotion: reduceMotion,
                driver: driver
            )
        )
        .onAppear {
            driver.configure(slot: slot, signals: signals, reduceMotion: reduceMotion)
        }
        .onDisappear {
            driver.teardown()
        }
        .onChange(of: signals) { _, newSignals in
            driver.updateSignals(newSignals, reduceMotion: reduceMotion)
        }
        .onChange(of: reduceMotion) { _, newReduce in
            driver.configure(slot: slot, signals: signals, reduceMotion: newReduce)
        }
        .onChange(of: popTrigger) { _, _ in
            guard !reduceMotion else { return }
            withAnimation(.spring(response: 0.14, dampingFraction: 0.62)) {
                popScale = 1.08
            }
            Task { @MainActor in
                try? await Task.sleep(nanoseconds: 120_000_000)
                withAnimation(.spring(response: 0.18, dampingFraction: 0.72)) {
                    popScale = 1.0
                }
            }
        }
        .onReceive(NotificationCenter.default.publisher(for: BotAvatarMetalRenderer.didBecomeReadyNotification)) { _ in
            metalReadyVersion &+= 1
        }
        .accessibilityLabel(shape.displayName)
    }
}

/// Attaches a non-blocking simultaneous drag gesture ONLY on `.interactiveList` and `.hero` slots.
/// `.staticOnly` and `.shimmerTail` attach zero gestures, and `minimumDistance: 4` guarantees short taps
/// pass straight through to enclosing `Button`s or `List` rows without interception (P0-5).
/// Uses `@GestureState` + `.onChange` + `.onDisappear` so cancellation by `UIScrollView` or `swipeActions`
/// always calls `driver.endTouch()` and never leaks a 120Hz `MTKView` (R2-P1-2).
private struct BotAvatarInteractiveTouchModifier: ViewModifier {
    let radius: CGFloat?
    let canvasSize: CGFloat
    let reduceMotion: Bool
    let driver: BotAvatarLiveDriver

    @GestureState private var isTouching = false

    func body(content: Content) -> some View {
        if let radius, !reduceMotion {
            content
                .simultaneousGesture(
                    DragGesture(minimumDistance: 4)
                        .updating($isTouching) { _, state, _ in
                            state = true
                        }
                        .onChanged { value in
                            let nx = Double((value.location.x - canvasSize * 0.5) / radius)
                            let ny = Double((value.location.y - canvasSize * 0.5) / radius)
                            driver.updateTouch(x: nx, y: ny)
                        }
                        .onEnded { _ in
                            driver.endTouch()
                        }
                )
                .onChange(of: isTouching) { _, active in
                    if !active {
                        driver.endTouch()
                    }
                }
                .onDisappear {
                    driver.endTouch()
                }
        } else {
            content
        }
    }
}

/// Drives 5-state FSM expressions and exponential touch/gyro motion for an active `BotAvatarView`.
@MainActor
final class BotAvatarLiveDriver: ObservableObject {
    @Published private(set) var currentMood: BotAvatarMood = .idle
    @Published private(set) var isLiveActive: Bool = false

    private var fsm = BotAvatarMoodFSM()
    private var motion = BotAvatarMotionController()
    private var gyroToken: UUID?
    private var motionCancellable: AnyCancellable?
    private var slot: BotAvatarSlotTier = .staticOnly
    private var reduceMotion: Bool = false
    private var lastFrameTime: CFTimeInterval = CACurrentMediaTime()
    private var animPhaseStart: CFTimeInterval = CACurrentMediaTime()
    private let isGyroRunningProvider: @MainActor () -> Bool

    init(isGyroRunningProvider: @escaping @MainActor () -> Bool = { MotionParallaxManager.shared.isRunning }) {
        self.isGyroRunningProvider = isGyroRunningProvider
        // React immediately when MotionParallaxManager stops (background, Low Power Mode, Reduce Motion) (P1-8).
        motionCancellable = MotionParallaxManager.shared.$isRunning
            .receive(on: DispatchQueue.main)
            .sink { [weak self] _ in
                self?.recomputeLiveState()
            }
    }

    private var isHeroSlot: Bool {
        if case .hero = slot { return true }
        return false
    }

    private var isGyroBlockingTeardown: Bool {
        isHeroSlot && isGyroRunningProvider()
    }

    /// Evaluates whether the live `MTKView` should tear down back to static cached `Image` (R2-P1-2).
    internal func shouldTeardownLiveMetal(nextMood: BotAvatarMood) -> Bool {
        motion.isSettled && nextMood == .idle && !isGyroBlockingTeardown
    }

    func configure(slot: BotAvatarSlotTier, signals: BotAvatarMoodSignals, reduceMotion: Bool) {
        self.slot = slot
        self.reduceMotion = reduceMotion
        let now = CACurrentMediaTime()
        let nextMood = fsm.updateSignals(signals, at: now)
        if nextMood != currentMood {
            animPhaseStart = now
            currentMood = nextMood
        }

        if case .hero = slot, !reduceMotion {
            if gyroToken == nil {
                let token = UUID()
                gyroToken = token
                MotionParallaxManager.shared.subscribe(token: token)
            }
        } else {
            unsubscribeGyro()
        }
        recomputeLiveState()
    }

    func updateSignals(_ signals: BotAvatarMoodSignals, reduceMotion: Bool) {
        self.reduceMotion = reduceMotion
        let now = CACurrentMediaTime()
        let nextMood = fsm.updateSignals(signals, at: now)
        if nextMood != currentMood {
            animPhaseStart = now
            currentMood = nextMood
        }
        recomputeLiveState()
    }

    func updateTouch(x: Double, y: Double) {
        guard !reduceMotion else { return }
        motion.setTouchNormalized(x: x, y: y)
        if !isLiveActive {
            isLiveActive = true
        }
    }

    func endTouch() {
        // R3-P2-3: Avoid marking untouched `.interactiveList` rows unsettled during `onDisappear`.
        guard motion.isTouching else { return }
        motion.endTouch()
        recomputeLiveState()
    }

    func teardown() {
        unsubscribeGyro()
        motion.clearGyroscope()
        if isLiveActive {
            isLiveActive = false
        }
    }

    private func unsubscribeGyro() {
        if let token = gyroToken {
            MotionParallaxManager.shared.unsubscribe(token: token)
            gyroToken = nil
        }
    }

    private func recomputeLiveState() {
        let nextLive: Bool
        if reduceMotion {
            nextLive = false
        } else {
            switch slot {
            case .staticOnly:
                nextLive = false
            case .shimmerTail:
                nextLive = (currentMood != .idle)
            case .interactiveList:
                nextLive = (currentMood != .idle) || !motion.isSettled || motion.isTouching
            case .hero:
                nextLive = (currentMood != .idle) || !motion.isSettled || motion.isTouching || isGyroRunningProvider()
            }
        }
        if nextLive != isLiveActive {
            isLiveActive = nextLive
        }
    }

    func stepRenderParams(
        shape: BotAvatarShape,
        color: BotAvatarColorID,
        mode: BotAvatarColorMode,
        dipSize: CGFloat,
        canvasDip: CGFloat,
        ringState: BotAvatarRingState
    ) -> BotAvatarRenderParams {
        let now = CACurrentMediaTime()
        let dt = min(0.05, max(0.001, now - lastFrameTime))
        lastFrameTime = now

        if isHeroSlot && isGyroRunningProvider() {
            motion.updateGyroscope(
                rawYawDeg: MotionParallaxManager.shared.rawYawDeg,
                rawPitchDeg: MotionParallaxManager.shared.rawPitchDeg
            )
        } else {
            motion.clearGyroscope()
        }

        motion.step(dt: dt, reduceMotion: reduceMotion)

        // Only mutate @Published `currentMood` on real state transition to avoid 120Hz SwiftUI invalidation (P1-8).
        let nextMood = fsm.tick(at: now)
        if nextMood != currentMood {
            animPhaseStart = now
            currentMood = nextMood
        }

        let basePose = reduceMotion ? fsm.reduceMotionPose(at: now) : animatedMoodPose(mood: nextMood, t: now - animPhaseStart)
        let combinedYaw = max(-20.0, min(20.0, basePose.yawDeg + motion.yawDeg))
        let combinedPitch = max(-20.0, min(20.0, basePose.pitchDeg + motion.pitchDeg))
        let combinedGazeX = max(-1.0, min(1.0, basePose.gazeX + motion.gazeX))
        let combinedGazeY = max(-1.0, min(1.0, basePose.gazeY + motion.gazeY))
        let dynRoll = basePose.dynRollDeg + motion.gazeX * 4.0

        var scaleX = 1.0
        var scaleY = 1.0
        if nextMood == .thinking && !reduceMotion {
            let breath = sin((now - animPhaseStart) * (2.0 * .pi / 1.1))
            scaleX = 1.0 + 0.03 * breath
            scaleY = 1.0 - 0.03 * breath
        }

        let finalPose = BotAvatarPose(
            eyeOpen: basePose.eyeOpen,
            eyeScaleW: basePose.eyeScaleW,
            eyeScaleH: basePose.eyeScaleH,
            eyeMode: basePose.eyeMode,
            gazeX: combinedGazeX,
            gazeY: combinedGazeY,
            pitchDeg: combinedPitch,
            yawDeg: combinedYaw,
            dynRollDeg: dynRoll
        )

        if shouldTeardownLiveMetal(nextMood: nextMood) {
            DispatchQueue.main.async { [weak self] in
                self?.recomputeLiveState()
            }
        }

        return BotAvatarRenderParams(
            shape: shape,
            color: color,
            mode: mode,
            dipSize: dipSize,
            canvasDip: canvasDip,
            pose: finalPose,
            scaleX: scaleX,
            scaleY: scaleY,
            ringState: ringState
        )
    }

    private func animatedMoodPose(mood: BotAvatarMood, t: CFTimeInterval) -> BotAvatarPose {
        switch mood {
        case .idle:
            // Restrained idle blink only on live Hero slots (every ~4.6s, disabled under Reduce Motion).
            if case .hero = slot {
                let cycle = t.truncatingRemainder(dividingBy: 4.6)
                let eyeOpen = (cycle > 4.44) ? 0.14 : 1.0
                return BotAvatarPose(eyeOpen: eyeOpen)
            }
            return BotAvatarPose()
        case .thinking:
            let p = sin(t * (2.0 * .pi / 1.1)) * 3.0
            return BotAvatarPose(eyeOpen: 0.68, gazeX: 0.28, gazeY: -0.32, pitchDeg: p)
        case .working:
            let scanYaw = sin(t * (2.0 * .pi / 1.4)) * 7.0
            let nodPitch = sin(t * (2.0 * .pi / 0.75)) * 2.5
            return BotAvatarPose(eyeScaleH: 1.05, gazeX: scanYaw / 14.0, pitchDeg: nodPitch, yawDeg: scanYaw)
        case .waitingUser:
            let blinkCycle = t.truncatingRemainder(dividingBy: 4.5)
            let eyeOpen = (blinkCycle > 4.32) ? 0.14 : 1.0
            return BotAvatarPose(eyeOpen: eyeOpen, eyeScaleW: 1.12, eyeScaleH: 1.02, pitchDeg: 4.0, dynRollDeg: 9.0)
        case .feedback(.completed):
            let bounce = sin(t * 10.0) * exp(-t * 3.5) * 6.0
            return BotAvatarPose(eyeMode: .happyArc, pitchDeg: bounce)
        case .feedback(.error):
            let shake = sin(t * 14.0) * exp(-t * 3.0) * 10.0
            return BotAvatarPose(eyeMode: .errorHalfLid, yawDeg: shake)
        }
    }
}

/// On-demand `MTKView` host that adapts to screen native refresh rate (60Hz / 120Hz ProMotion) while live
/// and tears down cleanly at rest.
private struct BotAvatarMTKViewRepresentable: UIViewRepresentable {
    let shape: BotAvatarShape
    let color: BotAvatarColorID
    let mode: BotAvatarColorMode
    let dipSize: CGFloat
    let canvasDip: CGFloat
    let ringState: BotAvatarRingState
    let driver: BotAvatarLiveDriver

    func makeCoordinator() -> Coordinator {
        Coordinator(self)
    }

    func makeUIView(context: Context) -> MTKView {
        let view = MTKView(frame: .zero, device: BotAvatarMetalRenderer.shared.device)
        view.backgroundColor = .clear
        view.isOpaque = false
        view.framebufferOnly = true
        view.colorPixelFormat = .bgra8Unorm
        view.clearColor = MTLClearColorMake(0, 0, 0, 0)
        view.enableSetNeedsDisplay = false
        view.isPaused = false
        view.preferredFramesPerSecond = max(60, min(120, UIScreen.main.maximumFramesPerSecond))
        view.isUserInteractionEnabled = false
        view.delegate = context.coordinator
        return view
    }

    func updateUIView(_ uiView: MTKView, context: Context) {
        context.coordinator.parent = self
        if let maxFPS = uiView.window?.windowScene?.screen.maximumFramesPerSecond {
            let target = max(60, min(120, maxFPS))
            if uiView.preferredFramesPerSecond != target {
                uiView.preferredFramesPerSecond = target
            }
        }
        uiView.isPaused = false
    }

    static func dismantleUIView(_ uiView: MTKView, coordinator: Coordinator) {
        uiView.isPaused = true
        uiView.delegate = nil
    }

    @MainActor
    final class Coordinator: NSObject, MTKViewDelegate {
        var parent: BotAvatarMTKViewRepresentable

        init(_ parent: BotAvatarMTKViewRepresentable) {
            self.parent = parent
        }

        func mtkView(_ view: MTKView, drawableSizeWillChange size: CGSize) {}

        func draw(in view: MTKView) {
            guard let drawable = view.currentDrawable,
                  let passDesc = view.currentRenderPassDescriptor,
                  let queue = BotAvatarMetalRenderer.shared.commandQueue,
                  let buffer = queue.makeCommandBuffer(),
                  let encoder = buffer.makeRenderCommandEncoder(descriptor: passDesc) else {
                return
            }

            let scale = max(1.0, view.window?.windowScene?.screen.scale ?? view.contentScaleFactor)
            let params = parent.driver.stepRenderParams(
                shape: parent.shape,
                color: parent.color,
                mode: parent.mode,
                dipSize: parent.dipSize,
                canvasDip: parent.canvasDip,
                ringState: parent.ringState
            )
            BotAvatarMetalRenderer.shared.encode(into: encoder, params: params, pixelScale: scale)
            encoder.endEncoding()
            buffer.present(drawable)
            buffer.commit()
        }
    }
}
