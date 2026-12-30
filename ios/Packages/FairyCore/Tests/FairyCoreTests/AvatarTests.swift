import Foundation
import Testing
@testable import FairyCore

private struct SeededRNG: RandomNumberGenerator {
    private var state: UInt64
    init(seed: UInt64) { self.state = seed }
    mutating func next() -> UInt64 {
        state = state &* 6364136223846793005 &+ 1442695040888963407
        return state
    }
}

@Suite("Avatar Module Tests")
struct AvatarTests {
    @Test("All 14 BotAvatarShape cases match Desktop 2x7 exact order, restRoll, eyeOffsets, and legacy aliases")
    func fourteenShapesExactContract() {
        let expectedOrder: [BotAvatarShape] = [
            .blob, .cloud, .square, .sparkle, .clover, .heart, .flower,
            .teardrop, .tablet, .wedge, .house, .star, .hex, .gem,
        ]
        #expect(BotAvatarShape.allCases == expectedOrder)
        #expect(BotAvatarShape.allCases.count == 14)
        #expect(BotAvatarShape.default == .clover)
        #expect(BotAvatarShape.allCases[4] == .clover)

        // Verify exact V2.17.2 unified CCW negative restRollDegrees & local eye offsets from desktop/bot_avatar_3d.go
        let expectedRolls: [BotAvatarShape: Double] = [
            .blob: -22, .cloud: -15, .square: -16, .sparkle: -15, .clover: -15,
            .heart: -15, .flower: -15, .teardrop: -15, .tablet: -15, .wedge: -15,
            .house: -15, .star: -16, .hex: -15, .gem: -20,
        ]
        for (shape, roll) in expectedRolls {
            #expect(shape.restRollDegrees == roll)
            #expect(shape.restRollDegrees < 0, "All 14 V2.17.2 shapes must have CCW negative restRoll")
        }
        #expect(BotAvatarShape.cloud.eyeOffsetY == 0.05)
        #expect(BotAvatarShape.heart.eyeOffsetY == -0.02)
        #expect(BotAvatarShape.teardrop.eyeOffsetY == 0.06)
        #expect(BotAvatarShape.wedge.eyeOffsetX == -0.02)
        #expect(BotAvatarShape.wedge.eyeOffsetY == 0.05)
        #expect(BotAvatarShape.house.eyeOffsetY == 0.05)
        #expect(BotAvatarShape.gem.eyeOffsetY == 0.01)

        // Wedge steep facet shear multiplier vs standard 1.0
        for shape in BotAvatarShape.allCases {
            if shape == .wedge {
                #expect(shape.eyeShearFactor == 1.55)
            } else {
                #expect(shape.eyeShearFactor == 1.0)
            }
        }

        // Legacy alias normalization
        #expect(BotAvatarShape.normalize("sparkles") == .clover)
        #expect(BotAvatarShape.normalize("terminal") == .square)
        #expect(BotAvatarShape.normalize("feather") == .flower)
        #expect(BotAvatarShape.normalize("book") == .teardrop)
        #expect(BotAvatarShape.normalize("compass") == .sparkle)
        #expect(BotAvatarShape.normalize("bolt") == .star)
        #expect(BotAvatarShape.normalize("coffee") == .blob)
        #expect(BotAvatarShape.normalize("bulb") == .cloud)
        #expect(BotAvatarShape.normalize("globe") == .tablet)
        #expect(BotAvatarShape.normalize("calendar") == .house)
        #expect(BotAvatarShape.normalize("chart") == .hex)
        #expect(BotAvatarShape.normalize("wallet") == .wedge)
        #expect(BotAvatarShape.normalize("briefcase") == .gem)
        #expect(BotAvatarShape.normalize("unknown_shape") == .clover)
    }

    @Test("All 11 Bot3DPalette Light/Dark hex values match desktop/bot_avatar_3d.go 1:1 and remain strictly isolated from V5.5 user bubble channel")
    func elevenColorDualChannelExactMatchAndIsolation() {
        #expect(BotAvatarColorID.allCases.count == 11)
        #expect(BotAvatarColorID.default == .graphite)

        let expected3DLight: [BotAvatarColorID: (String, String)] = [
            .graphite: ("#000000", "#FFFFFF"),
            .caramel: ("#A06B39", "#FFFFFF"),
            .coral: ("#FB2B3E", "#FFFFFF"),
            .orange: ("#FD690F", "#FFFFFF"),
            .amber: ("#F59312", "#FFFFFF"),
            .emerald: ("#14C16F", "#FFFFFF"),
            .teal: ("#13B7A2", "#FFFFFF"),
            .sky: ("#1E86FC", "#FFFFFF"),
            .violet: ("#8F59F9", "#FFFFFF"),
            .rose: ("#F93498", "#FFFFFF"),
            .slate: ("#959595", "#FFFFFF"),
        ]
        let expected3DDark: [BotAvatarColorID: (String, String)] = [
            .graphite: ("#FFFFFF", "#181818"),
            .caramel: ("#A16B39", "#FFFFFF"),
            .coral: ("#FC2C3E", "#FFFFFF"),
            .orange: ("#F9670E", "#FFFFFF"),
            .amber: ("#F69412", "#FFFFFF"),
            .emerald: ("#14C370", "#FFFFFF"),
            .teal: ("#13B8A3", "#FFFFFF"),
            .sky: ("#1884FC", "#FFFFFF"),
            .violet: ("#905AFB", "#FFFFFF"),
            .rose: ("#FB3499", "#FFFFFF"),
            .slate: ("#959595", "#FFFFFF"),
        ]
        let expectedV55Light: [BotAvatarColorID: (String, String)] = [
            .graphite: ("#171717", "#FFFFFF"),
            .caramel: ("#9A6537", "#FFFFFF"),
            .coral: ("#D9303C", "#FFFFFF"),
            .orange: ("#C94F08", "#FFFFFF"),
            .amber: ("#A96300", "#FFFFFF"),
            .emerald: ("#12854A", "#FFFFFF"),
            .teal: ("#0B8277", "#FFFFFF"),
            .sky: ("#1472E6", "#FFFFFF"),
            .violet: ("#7B5CE8", "#FFFFFF"),
            .rose: ("#D4267E", "#FFFFFF"),
            .slate: ("#737373", "#FFFFFF"),
        ]
        let expectedV55Dark: [BotAvatarColorID: (String, String)] = [
            .graphite: ("#303030", "#F2F2F2"),
            .caramel: ("#8F5D32", "#FFFFFF"),
            .coral: ("#C62834", "#FFFFFF"),
            .orange: ("#B84706", "#FFFFFF"),
            .amber: ("#9C5B00", "#FFFFFF"),
            .emerald: ("#0F7641", "#FFFFFF"),
            .teal: ("#097268", "#FFFFFF"),
            .sky: ("#1266D0", "#FFFFFF"),
            .violet: ("#6D4ED9", "#FFFFFF"),
            .rose: ("#BE1F6E", "#FFFFFF"),
            .slate: ("#525252", "#FFFFFF"),
        ]

        for color in BotAvatarColorID.allCases {
            let l3d = Bot3DPalette.token(for: color, mode: .light)
            let d3d = Bot3DPalette.token(for: color, mode: .dark)
            let lv55 = UserBubblePaletteV55.token(for: color, mode: .light)
            let dv55 = UserBubblePaletteV55.token(for: color, mode: .dark)

            #expect(l3d.frontHex == expected3DLight[color]?.0)
            #expect(l3d.eyeHex == expected3DLight[color]?.1)
            #expect(d3d.frontHex == expected3DDark[color]?.0)
            #expect(d3d.eyeHex == expected3DDark[color]?.1)

            #expect(lv55.backgroundHex == expectedV55Light[color]?.0)
            #expect(lv55.foregroundHex == expectedV55Light[color]?.1)
            #expect(dv55.backgroundHex == expectedV55Dark[color]?.0)
            #expect(dv55.foregroundHex == expectedV55Dark[color]?.1)

            // Dual channels MUST NEVER share the exact same background/front hex!
            #expect(l3d.frontHex != lv55.backgroundHex)
            #expect(d3d.frontHex != dv55.backgroundHex)
        }
    }

    @Test("randomNewBotAppearance never picks graphite and avoids immediate repetition")
    func randomNewBotAppearanceExcludesGraphite() {
        var rng = SeededRNG(seed: 12345)
        var prev: BotAvatarAppearance?
        for _ in 0..<200 {
            let next = BotAvatarCatalog.randomNewBotAppearance(avoiding: prev, using: &rng)
            #expect(next.color != .graphite)
            if let prev {
                #expect(next.shape != prev.shape)
                #expect(next.color != prev.color)
            }
            prev = next
        }
    }

    @Test("BotAvatarMoodFSM enforces strict priority, 0.85s/1.0s feedback expiry, stopped->idle, and ReduceMotion poses")
    func moodFSMPriorityAndFeedbackTimers() {
        var fsm = BotAvatarMoodFSM()
        #expect(fsm.mood(at: 0) == .idle)

        // Priority: waitingUser > working > thinking > feedback > idle
        _ = fsm.triggerCompleted(at: 10.0)
        #expect(fsm.mood(at: 10.2) == .feedback(.completed))

        _ = fsm.updateSignals(
            BotAvatarMoodSignals(hasPendingApprovalOrQuestion: false, hasActiveTool: false, isStreamingOrThinking: true),
            at: 10.3
        )
        #expect(fsm.mood(at: 10.3) == .thinking)

        _ = fsm.updateSignals(
            BotAvatarMoodSignals(hasPendingApprovalOrQuestion: false, hasActiveTool: true, isStreamingOrThinking: true),
            at: 10.4
        )
        #expect(fsm.mood(at: 10.4) == .working)

        _ = fsm.updateSignals(
            BotAvatarMoodSignals(hasPendingApprovalOrQuestion: true, hasActiveTool: true, isStreamingOrThinking: true),
            at: 10.5
        )
        #expect(fsm.mood(at: 10.5) == .waitingUser)
        #expect(fsm.reduceMotionPose(at: 10.5).dynRollDeg == 9.0)

        // Clear signals; completed feedback expires at 10.0 + 0.85 = 10.85
        // P2-2: Under ReduceMotion, feedback decays to .idle after 0.60s (while animated mood stays active until 0.85s)
        _ = fsm.updateSignals(BotAvatarMoodSignals(), at: 10.55)
        #expect(fsm.mood(at: 10.55) == .feedback(.completed))
        #expect(fsm.reduceMotionPose(at: 10.55).eyeMode == .happyArc)

        #expect(fsm.mood(at: 10.80) == .feedback(.completed))
        #expect(fsm.reduceMotionPose(at: 10.60) == BotAvatarPose.staticPose(for: .idle))
        #expect(fsm.reduceMotionPose(at: 10.80) == BotAvatarPose.staticPose(for: .idle))
        #expect(fsm.tick(at: 10.86) == .idle)

        // Error feedback lasts 1.00s (P2-3: .errorHalfLid; P2-2: ReduceMotion decays at 0.60s)
        _ = fsm.triggerError(at: 20.0)
        #expect(fsm.mood(at: 20.55) == .feedback(.error))
        #expect(fsm.reduceMotionPose(at: 20.55).eyeMode == .errorHalfLid)
        #expect(BotAvatarEyeMode.errorHalfLid.rawValue == 2)
        #expect(fsm.mood(at: 20.95) == .feedback(.error))
        #expect(fsm.reduceMotionPose(at: 20.60) == BotAvatarPose.staticPose(for: .idle))
        #expect(fsm.tick(at: 21.01) == .idle)

        // Stopped goes straight to idle, never error
        _ = fsm.updateSignals(BotAvatarMoodSignals(isStreamingOrThinking: true), at: 30.0)
        #expect(fsm.triggerStopped(at: 30.5) == .idle)
    }

    @Test("BotAvatarMotionController enforces ±25° touch, ±12° gyro low-pass (alpha=0.12), settle < 0.002, and StaticCacheKey hashing")
    func motionControllerDynamicsAndCacheKey() {
        var motion = BotAvatarMotionController()
        #expect(motion.isSettled == true)

        // Touch clamping to ±25° (aligned with desktop V2.17.2 bot3DMaxYawDeg/bot3DMaxPitchDeg)
        motion.setTouchNormalized(x: 5.0, y: -5.0)
        #expect(motion.targetYawDeg == 25.0)
        #expect(motion.targetPitchDeg == 25.0)
        motion.step(dt: 0.020)
        #expect(motion.yawDeg > 12.0 && motion.yawDeg < 25.0)
        #expect(motion.isSettled == false)

        // Release returns smoothly with tauReturn = 0.032 and settles to 0
        motion.endTouch()
        for _ in 0..<40 {
            motion.step(dt: 0.016)
        }
        #expect(motion.isSettled == true)
        #expect(motion.yawDeg == 0)
        #expect(motion.pitchDeg == 0)

        // Gyro low-pass alpha=0.12 and ±12° clamp
        motion.updateGyroscope(rawYawDeg: 45.0, rawPitchDeg: -45.0)
        #expect(abs(motion.targetYawDeg - 1.44) < 0.001)   // 12 * 0.12 = 1.44
        #expect(abs(motion.targetPitchDeg - (-1.44)) < 0.001)

        // ReduceMotion snaps cleanly to neutral rest
        motion.step(dt: 0.016, reduceMotion: true)
        #expect(motion.yawDeg == 0 && motion.pitchDeg == 0 && motion.isSettled == true)

        let key1 = BotAvatarStaticCacheKey(shape: .clover, color: .violet, colorMode: .dark, pixelSize: 96)
        let key2 = BotAvatarStaticCacheKey(shape: .clover, color: .violet, colorMode: .light, pixelSize: 96)
        #expect(key1 != key2)

        // V2.17.2: restPose dimension must isolate .center vs .lookUpRight cache keys
        let keyCenter = BotAvatarStaticCacheKey(shape: .tablet, color: .rose, colorMode: .light, pixelSize: 72, restPose: .center)
        let keyUpRight = BotAvatarStaticCacheKey(shape: .tablet, color: .rose, colorMode: .light, pixelSize: 72, restPose: .lookUpRight)
        #expect(keyCenter.restPose == .center)
        #expect(keyUpRight.restPose == .lookUpRight)
        #expect(keyCenter != keyUpRight)
    }

    @Test("V2.17.2: 3D perspective shear formula, LookUpRight restPose initialization/return/ReduceMotion, and Live-Static parity")
    func v2172PerspectiveShearAndLookUpRightRestPose() {
        // 1. Perspective shear angle: Δθ_persp = -atan(sin(yaw) * tan(pitchUp))
        let shearUpRight = perspectiveShearDegrees(yawDeg: BotAvatarRestPose.lookUpRight.yawDeg, pitchDeg: BotAvatarRestPose.lookUpRight.pitchDeg)
        #expect(shearUpRight > -12.0 && shearUpRight < -11.0, "LookUpRight shear should be in (-12°, -11°), got \(shearUpRight)")

        // Tablet total eye angle = RestRoll (-15°) + shear (~-11.15°) ≈ -26.15° (within <1° of Grok Bot -26.47°)
        let tabletEyeAngle = BotAvatarShape.tablet.restRollDegrees + shearUpRight
        #expect(abs(tabletEyeAngle - (-26.47)) < 1.0, "Tablet LookUpRight eye angle should match Grok Bot (-26.47° ± 1°), got \(tabletEyeAngle)")

        // Up-Left automatically flips sign to positive (+11°..+12°)
        let shearUpLeft = perspectiveShearDegrees(yawDeg: -25.0, pitchDeg: 25.0)
        #expect(shearUpLeft > 11.0 && shearUpLeft < 12.0, "LookUpLeft shear should be in (+11°, +12°), got \(shearUpLeft)")
        #expect(abs(shearUpLeft + shearUpRight) < 1e-9)

        // Pure horizontal or pure vertical gaze has 0° perspective shear
        #expect(abs(perspectiveShearDegrees(yawDeg: 25.0, pitchDeg: 0.0)) < 1e-9)
        #expect(abs(perspectiveShearDegrees(yawDeg: 0.0, pitchDeg: 25.0)) < 1e-9)

        // Wedge steep-facet shear amplification
        let wedgeShear = BotAvatarPose.perspectiveShearDegrees(
            yawDeg: 25.0,
            pitchDeg: 25.0,
            shearFactor: BotAvatarShape.wedge.eyeShearFactor
        )
        #expect(wedgeShear < shearUpRight - 4.0)

        // 2. LookUpRight BotAvatarMotionController starts directly at restPose (zero first-frame whip)
        var motion = BotAvatarMotionController(restPose: .lookUpRight)
        #expect(motion.isSettled == true)
        #expect(motion.gazeX == BotAvatarRestPose.lookUpRight.gazeX)
        #expect(motion.gazeY == BotAvatarRestPose.lookUpRight.gazeY)
        #expect(motion.yawDeg == BotAvatarRestPose.lookUpRight.yawDeg)
        #expect(motion.pitchDeg == BotAvatarRestPose.lookUpRight.pitchDeg)

        // Live settled pose matches BotAvatarPose.staticPose(for: .idle, restPose: .lookUpRight) field-by-field
        let staticUpRight = BotAvatarPose.staticPose(for: .idle, restPose: .lookUpRight)
        #expect(motion.currentIdlePose == staticUpRight)

        // Touch moves toward lower-left, then release smoothly returns to .lookUpRight (NOT 0,0!)
        motion.setTouchNormalized(x: -0.9, y: 0.8)
        for _ in 0..<8 {
            motion.step(dt: 0.016)
        }
        #expect(motion.gazeX < 0)
        #expect(motion.gazeY > 0)
        #expect(motion.isSettled == false)

        motion.endTouch()
        for _ in 0..<40 {
            motion.step(dt: 0.016)
        }
        #expect(motion.isSettled == true)
        #expect(motion.currentIdlePose == staticUpRight)

        // ReduceMotion snaps cleanly to .lookUpRight (never jumps to center 0,0!)
        motion.setTouchNormalized(x: -1.0, y: 1.0)
        motion.step(dt: 0.016)
        motion.step(dt: 0.016, reduceMotion: true)
        #expect(motion.isSettled == true)
        #expect(motion.currentIdlePose == staticUpRight)

        // P2-3: Gyroscope additive offset on .lookUpRight must be defensively clamped to ±touchClampDegrees (±25°)
        var gyroMotion = BotAvatarMotionController(restPose: .lookUpRight)
        for _ in 0..<40 {
            gyroMotion.updateGyroscope(rawYawDeg: 45.0, rawPitchDeg: 45.0)
            gyroMotion.step(dt: 0.016)
            #expect(gyroMotion.targetYawDeg >= -BotAvatarMotionController.touchClampDegrees && gyroMotion.targetYawDeg <= BotAvatarMotionController.touchClampDegrees)
            #expect(gyroMotion.targetPitchDeg >= -BotAvatarMotionController.touchClampDegrees && gyroMotion.targetPitchDeg <= BotAvatarMotionController.touchClampDegrees)
            #expect(gyroMotion.yawDeg >= -BotAvatarMotionController.touchClampDegrees - 1e-9 && gyroMotion.yawDeg <= BotAvatarMotionController.touchClampDegrees + 1e-9)
            #expect(gyroMotion.pitchDeg >= -BotAvatarMotionController.touchClampDegrees - 1e-9 && gyroMotion.pitchDeg <= BotAvatarMotionController.touchClampDegrees + 1e-9)
        }
        // Negative gyro input deflects inward smoothly from +25° without exceeding clamp bounds
        for _ in 0..<20 {
            gyroMotion.updateGyroscope(rawYawDeg: -45.0, rawPitchDeg: -45.0)
            gyroMotion.step(dt: 0.016)
            #expect(gyroMotion.targetYawDeg >= -BotAvatarMotionController.touchClampDegrees && gyroMotion.targetYawDeg <= BotAvatarMotionController.touchClampDegrees)
            #expect(gyroMotion.targetPitchDeg >= -BotAvatarMotionController.touchClampDegrees && gyroMotion.targetPitchDeg <= BotAvatarMotionController.touchClampDegrees)
        }
        #expect(gyroMotion.targetYawDeg < BotAvatarRestPose.lookUpRight.yawDeg)
        #expect(gyroMotion.targetPitchDeg < BotAvatarRestPose.lookUpRight.pitchDeg)

        // BotAvatarMoodFSM reduceMotionPose respects restPose
        var fsm = BotAvatarMoodFSM()
        _ = fsm.triggerCompleted(at: 10.0)
        #expect(fsm.reduceMotionPose(at: 10.65, restPose: .lookUpRight) == staticUpRight)
        #expect(fsm.reduceMotionPose(at: 10.65, restPose: .center) == BotAvatarPose.staticPose(for: .idle, restPose: .center))
    }

    @Test("V2.17.2 R2: Active-mood (WaitingUser/Working) spring continuity on LookUpRight with zero whip and < 1e-6 static handoff")
    func v2172R2ActiveMoodSpringContinuity() {
        let dt = 1.0 / 60.0
        let staticWaiting = BotAvatarPose.staticPose(for: .waitingUser, restPose: .lookUpRight)
        let staticIdleUR = BotAvatarPose.staticPose(for: .idle, restPose: .lookUpRight)

        // 1. WaitingUser cold mount -> hover enter -> hover leave -> WaitingUser -> Idle
        var motion = BotAvatarMotionController(restPose: .lookUpRight)
        motion.snapToStaticMood(.waitingUser)
        #expect(motion.isSettled == true)

        motion.stepWithMood(mood: .waitingUser, moodPitchDeg: 4.0, targetTiltDeg: 9.0, dt: dt)
        let initialWaiting = motion.composeLivePose(eyeScaleW: 1.12, eyeScaleH: 1.02)
        #expect(abs(initialWaiting.yawDeg - staticWaiting.yawDeg) < 1e-6)
        #expect(abs(initialWaiting.pitchDeg - staticWaiting.pitchDeg) < 1e-6)
        #expect(abs(initialWaiting.dynRollDeg - staticWaiting.dynRollDeg) < 1e-6)

        // Touch enter at avatar center (0, 0): must NOT whip toward LookUpRight (+25°, +25°)
        motion.setTouchNormalized(x: 0.0, y: 0.0)
        motion.stepWithMood(mood: .waitingUser, moodPitchDeg: 2.0, targetTiltDeg: 9.0, dt: dt)
        let enterPose = motion.composeLivePose(eyeScaleW: 1.12, eyeScaleH: 1.02)
        #expect(abs(enterPose.yawDeg - initialWaiting.yawDeg) <= 0.5)
        #expect(abs(enterPose.pitchDeg - initialWaiting.pitchDeg) <= 3.0)
        #expect(abs(enterPose.dynRollDeg - initialWaiting.dynRollDeg) <= 0.5)

        // Touch toward top-right then release -> smooth return <= 5°/frame to WaitingUser static baseline
        var prevPose = enterPose
        motion.setTouchNormalized(x: 0.85, y: -0.75)
        for _ in 0..<15 {
            motion.stepWithMood(mood: .waitingUser, moodPitchDeg: 2.0, targetTiltDeg: 9.0, dt: dt)
            prevPose = motion.composeLivePose(eyeScaleW: 1.12, eyeScaleH: 1.02)
        }
        #expect(prevPose.yawDeg > 18.0)

        motion.endTouch()
        var settledWaiting = false
        for _ in 0..<45 {
            motion.stepWithMood(mood: .waitingUser, moodPitchDeg: 4.0, targetTiltDeg: 9.0, dt: dt)
            let p = motion.composeLivePose(eyeScaleW: 1.12, eyeScaleH: 1.02)
            #expect(abs(p.yawDeg - prevPose.yawDeg) <= 5.0)
            #expect(abs(p.pitchDeg - prevPose.pitchDeg) <= 5.0)
            prevPose = p
            if motion.isSettled {
                settledWaiting = true
                break
            }
        }
        #expect(settledWaiting == true)
        #expect(abs(prevPose.yawDeg - staticWaiting.yawDeg) < 1e-3)
        #expect(abs(prevPose.pitchDeg - staticWaiting.pitchDeg) < 1e-3)
        #expect(abs(prevPose.dynRollDeg - staticWaiting.dynRollDeg) < 1e-3)

        // Transition WaitingUser -> Idle: must smoothly spring over >= 6 frames to LookUpRight with < 1e-6 parity
        motion.invalidateSettledIfNeeded(for: .idle)
        #expect(motion.isSettled == false)
        var framesToIdle = 0
        var settledIdle = false
        for i in 0..<60 {
            motion.stepWithMood(mood: .idle, dt: dt)
            let p = motion.composeLivePose()
            framesToIdle += 1
            if i == 0 {
                #expect(p.yawDeg <= 6.0 && p.pitchDeg <= 10.0)
            }
            #expect(abs(p.yawDeg - prevPose.yawDeg) <= 5.0)
            #expect(abs(p.pitchDeg - prevPose.pitchDeg) <= 5.0)
            prevPose = p
            if motion.isSettled {
                settledIdle = true
                break
            }
        }
        #expect(settledIdle == true && framesToIdle >= 6)
        #expect(abs(prevPose.gazeX - staticIdleUR.gazeX) < 1e-6)
        #expect(abs(prevPose.gazeY - staticIdleUR.gazeY) < 1e-6)
        #expect(abs(prevPose.yawDeg - staticIdleUR.yawDeg) < 1e-6)
        #expect(abs(prevPose.pitchDeg - staticIdleUR.pitchDeg) < 1e-6)
        #expect(abs(prevPose.dynRollDeg - staticIdleUR.dynRollDeg) < 1e-6)

        // 2. Working on LookUpRight: wave -> touch enter -> release -> Working -> Idle smooth return
        var workMotion = BotAvatarMotionController(restPose: .lookUpRight)
        workMotion.snapToStaticMood(.working)
        var prevWork = workMotion.composeLivePose(eyeScaleH: 1.05)
        for i in 0..<24 {
            let t = Double(i) * dt
            let sinScan = sin(t * (2.0 * .pi / 1.4))
            let sinNod = sin(t * (2.0 * .pi / 0.75))
            workMotion.stepWithMood(
                mood: .working,
                moodGazeX: 0.45 * sinScan,
                moodGazeY: 0.05 * sinNod,
                moodYawDeg: 7.0 * sinScan,
                moodPitchDeg: 1.0 + 3.0 * sinNod,
                dt: dt
            )
            prevWork = workMotion.composeLivePose(eyeScaleH: 1.05)
        }
        workMotion.setTouchNormalized(x: 0.0, y: 0.0)
        workMotion.stepWithMood(mood: .working, dt: dt)
        let workEnter = workMotion.composeLivePose(eyeScaleH: 1.05)
        #expect(abs(workEnter.yawDeg - prevWork.yawDeg) <= 5.0 && workEnter.yawDeg <= 10.0)
        #expect(abs(workEnter.pitchDeg - prevWork.pitchDeg) <= 5.0 && workEnter.pitchDeg <= 8.0)

        workMotion.endTouch()
        prevWork = workEnter
        workMotion.invalidateSettledIfNeeded(for: .idle)
        var workFrames = 0
        var workSettled = false
        for _ in 0..<60 {
            workMotion.stepWithMood(mood: .idle, dt: dt)
            let p = workMotion.composeLivePose()
            workFrames += 1
            #expect(abs(p.yawDeg - prevWork.yawDeg) <= 7.0)
            #expect(abs(p.pitchDeg - prevWork.pitchDeg) <= 7.0)
            prevWork = p
            if workMotion.isSettled {
                workSettled = true
                break
            }
        }
        #expect(workSettled == true && workFrames >= 6)
        #expect(abs(prevWork.yawDeg - staticIdleUR.yawDeg) < 1e-6)
        #expect(abs(prevWork.pitchDeg - staticIdleUR.pitchDeg) < 1e-6)
    }

    @Test("P2-9: BotAvatarColorID.normalize matches complete Go shared/protocol/bot.go exactHexColorMap")
    func p29LegacyHexColorMapParity() {
        let cases: [(String, BotAvatarColorID)] = [
            ("#169a56", .emerald), ("#2ac774", .emerald), ("#158b4e", .emerald),
            ("#966748", .caramel), ("#c88b57", .caramel),
            ("#df7216", .orange), ("#e86412", .orange), ("#ff8438", .orange), ("#cc5710", .orange),
            ("#7356e8", .violet), ("#9e82ff", .violet),
            ("#12a164", .teal), ("#0f9b8e", .teal), ("#25c4b5", .teal), ("#0e8a7e", .teal),
            ("#dc3b4b", .coral), ("#e53945", .coral), ("#ff5c66", .coral), ("#d1323e", .coral),
            ("#1c1c1e", .graphite), ("#e5e5e5", .graphite), ("#e5e5ea", .graphite), ("#3a3a42", .graphite),
            ("#d9840b", .amber), ("#f5ad31", .amber), ("#b86e08", .amber),
            ("#1d84ff", .sky), ("#4da3ff", .sky), ("#1973e0", .sky),
            ("#df2e88", .rose), ("#ff5ca8", .rose), ("#c82678", .rose),
            ("#a3a3a3", .slate), ("#6b7280", .slate), ("#a1a6b3", .slate), ("#4b515c", .slate),
        ]
        for (hex, expected) in cases {
            #expect(BotAvatarColorID.normalize(hex) == expected, "Expected \(hex) -> \(expected)")
            #expect(BotAvatarColorID.normalize(hex.uppercased()) == expected)
        }
    }
}
