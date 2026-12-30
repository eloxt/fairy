import Foundation

/// Cache key for pre-rendered static 3D bot avatar snapshots (e.g. session list thumbnails).
public struct BotAvatarStaticCacheKey: Sendable, Hashable, Equatable {
    public let shape: BotAvatarShape
    public let color: BotAvatarColorID
    public let colorMode: BotAvatarColorMode
    public let pixelSize: Int
    public let mood: BotAvatarMood
    public let restPose: BotAvatarRestPose

    public init(
        shape: BotAvatarShape,
        color: BotAvatarColorID,
        colorMode: BotAvatarColorMode,
        pixelSize: Int,
        mood: BotAvatarMood = .idle,
        restPose: BotAvatarRestPose = .center
    ) {
        self.shape = shape
        self.color = color
        self.colorMode = colorMode
        self.pixelSize = max(1, pixelSize)
        self.mood = mood
        self.restPose = restPose
    }
}

/// Pure Swift exponential & critically-damped spring + gyroscope dynamics controller for 3D bot avatars.
///
/// Exact constants aligned with `desktop/bot_avatar_3d.go` & `desktop/bot_avatar_fsm.go` V2.17.2 R2:
/// - `tauHover = 0.020` (touch follow 1st-order exponential time constant)
/// - `tauReturn = 0.032` (release / mood return critically damped spring time constant)
/// - `tauTilt = 0.045` (waiting-user +9° head tilt critically damped spring time constant)
/// - Touch clamp: `±25°` (matches desktop `bot3DMaxYawDeg`/`bot3DMaxPitchDeg`)
/// - Gyroscope low-pass filter: `alpha = 0.12`, clamp: `±12°`
/// - Settle threshold: `|pos - target| < 0.002` and `|vel| < 0.02` -> snaps cleanly with `< 1e-6` static parity
public struct BotAvatarMotionController: Sendable, Equatable {
    public static let tauHover: Double = 0.020
    public static let tauReturn: Double = 0.032
    public static let tauTilt: Double = 0.045
    public static let touchClampDegrees: Double = 25.0
    public static let gyroLowPassAlpha: Double = 0.12
    public static let gyroClampDegrees: Double = 12.0
    public static let settleThreshold: Double = 0.002
    public static let velocitySettleThreshold: Double = 0.02

    public let restPose: BotAvatarRestPose

    public private(set) var yawDeg: Double
    public private(set) var pitchDeg: Double
    public private(set) var gazeX: Double
    public private(set) var gazeY: Double
    public private(set) var tiltDeg: Double = 0
    public private(set) var hoverRollDeg: Double = 0

    public private(set) var targetYawDeg: Double
    public private(set) var targetPitchDeg: Double
    public private(set) var targetGazeX: Double
    public private(set) var targetGazeY: Double

    public private(set) var isTouching: Bool = false
    public private(set) var isSettled: Bool = true
    public private(set) var isOrientationSettled: Bool = true
    public private(set) var isTiltSettled: Bool = true

    private var gazeVelX: Double = 0
    private var gazeVelY: Double = 0
    private var yawNormVel: Double = 0
    private var pitchNormVel: Double = 0
    private var tiltVel: Double = 0
    private var hoverRollVel: Double = 0
    private var touchNormX: Double = 0
    private var touchNormY: Double = 0

    private var filteredGyroYawDeg: Double = 0
    private var filteredGyroPitchDeg: Double = 0
    private var hasGyroInput: Bool = false

    public init(restPose: BotAvatarRestPose = .center) {
        self.restPose = restPose
        self.yawDeg = restPose.yawDeg
        self.pitchDeg = restPose.pitchDeg
        self.gazeX = restPose.gazeX
        self.gazeY = restPose.gazeY
        self.targetYawDeg = restPose.yawDeg
        self.targetPitchDeg = restPose.pitchDeg
        self.targetGazeX = restPose.gazeX
        self.targetGazeY = restPose.gazeY
    }

    /// Returns the instantaneous idle `BotAvatarPose` matching `BotAvatarPose.staticPose(for: .idle, restPose:)`
    /// with zero discontinuity when settled.
    public var currentIdlePose: BotAvatarPose {
        BotAvatarPose(
            gazeX: gazeX,
            gazeY: gazeY,
            pitchDeg: pitchDeg,
            yawDeg: yawDeg,
            dynRollDeg: tiltDeg + hoverRollDeg
        )
    }

    /// Snaps all orientation, tilt, and hover-roll springs directly to the mood's static baseline
    /// (matches Desktop V2.17.2 R2 `snapToStaticMood` so cold mounts in active moods never whip on frame 1).
    public mutating func snapToStaticMood(_ mood: BotAvatarMood) {
        gazeVelX = 0
        gazeVelY = 0
        yawNormVel = 0
        pitchNormVel = 0
        tiltVel = 0
        hoverRollDeg = 0
        hoverRollVel = 0
        isTouching = false
        touchNormX = 0
        touchNormY = 0

        switch mood {
        case .idle:
            gazeX = restPose.gazeX
            gazeY = restPose.gazeY
            yawDeg = restPose.yawDeg
            pitchDeg = restPose.pitchDeg
            tiltDeg = 0
        case .waitingUser:
            gazeX = 0
            gazeY = 0
            yawDeg = 0
            pitchDeg = 4.0
            tiltDeg = 9.0
        case .thinking, .working, .feedback:
            gazeX = 0
            gazeY = 0
            yawDeg = 0
            pitchDeg = 0
            tiltDeg = 0
        }

        targetGazeX = gazeX
        targetGazeY = gazeY
        targetYawDeg = yawDeg
        targetPitchDeg = pitchDeg
        isOrientationSettled = true
        isTiltSettled = true
        isSettled = true
    }

    /// Marks the controller unsettled when transitioning to `mood` whose baseline differs from current spring state
    /// (prevents premature static-cache teardown / single-frame hard snap on active-mood -> `.idle` transitions).
    public mutating func invalidateSettledIfNeeded(for mood: BotAvatarMood) {
        switch mood {
        case .idle:
            let needsReturn =
                abs(yawDeg - restPose.yawDeg) >= Self.settleThreshold * Self.touchClampDegrees
                || abs(pitchDeg - restPose.pitchDeg) >= Self.settleThreshold * Self.touchClampDegrees
                || abs(gazeX - restPose.gazeX) >= Self.settleThreshold
                || abs(gazeY - restPose.gazeY) >= Self.settleThreshold
                || abs(tiltDeg) >= Self.settleThreshold
                || abs(hoverRollDeg) >= Self.settleThreshold
            if needsReturn {
                isOrientationSettled = false
                isTiltSettled = abs(tiltDeg) < Self.settleThreshold && abs(tiltVel) < Self.velocitySettleThreshold
                isSettled = false
            }
        case .waitingUser:
            let needsReturn =
                abs(yawDeg) >= Self.settleThreshold * Self.touchClampDegrees
                || abs(pitchDeg - 4.0) >= Self.settleThreshold * Self.touchClampDegrees
                || abs(gazeX) >= Self.settleThreshold
                || abs(gazeY) >= Self.settleThreshold
                || abs(tiltDeg - 9.0) >= Self.settleThreshold
                || abs(hoverRollDeg) >= Self.settleThreshold
            if needsReturn {
                isOrientationSettled = false
                isTiltSettled = abs(tiltDeg - 9.0) < Self.settleThreshold && abs(tiltVel) < Self.velocitySettleThreshold
                isSettled = false
            }
        case .thinking, .working, .feedback:
            isOrientationSettled = false
            isSettled = false
        }
    }

    /// Updates touch target using normalized coordinates in `[-1.0, 1.0]`.
    public mutating func setTouchNormalized(x: Double, y: Double) {
        let cx = Self.clamp(x, min: -1.0, max: 1.0)
        let cy = Self.clamp(y, min: -1.0, max: 1.0)
        isTouching = true
        touchNormX = cx
        touchNormY = cy
        targetYawDeg = Self.clamp(cx * Self.touchClampDegrees, min: -Self.touchClampDegrees, max: Self.touchClampDegrees)
        targetPitchDeg = Self.clamp(-cy * Self.touchClampDegrees, min: -Self.touchClampDegrees, max: Self.touchClampDegrees)
        targetGazeX = cx
        targetGazeY = cy
        isOrientationSettled = false
        isSettled = false
    }

    /// Ends active touch interaction; avatar springs back to `restPose` (or current mood / gyro baseline).
    public mutating func endTouch() {
        isTouching = false
        touchNormX = 0
        touchNormY = 0
        if hasGyroInput {
            applyGyroTarget()
        } else {
            applyRestTarget()
        }
        isOrientationSettled = false
        isSettled = false
    }

    /// Feeds raw gyroscope attitude deltas (in degrees) through low-pass filter (`alpha = 0.12`)
    /// and clamps to `±12°`. Ignored while user is actively touching the avatar.
    public mutating func updateGyroscope(rawYawDeg: Double, rawPitchDeg: Double) {
        hasGyroInput = true
        let clampedRawYaw = Self.clamp(rawYawDeg, min: -Self.gyroClampDegrees, max: Self.gyroClampDegrees)
        let clampedRawPitch = Self.clamp(rawPitchDeg, min: -Self.gyroClampDegrees, max: Self.gyroClampDegrees)

        filteredGyroYawDeg += (clampedRawYaw - filteredGyroYawDeg) * Self.gyroLowPassAlpha
        filteredGyroPitchDeg += (clampedRawPitch - filteredGyroPitchDeg) * Self.gyroLowPassAlpha
        filteredGyroYawDeg = Self.clamp(filteredGyroYawDeg, min: -Self.gyroClampDegrees, max: Self.gyroClampDegrees)
        filteredGyroPitchDeg = Self.clamp(filteredGyroPitchDeg, min: -Self.gyroClampDegrees, max: Self.gyroClampDegrees)

        if !isTouching {
            applyGyroTarget()
            isOrientationSettled = false
            isSettled = false
        }
    }

    /// Disables gyroscope influence and returns smoothly to `restPose`.
    public mutating func clearGyroscope() {
        let hadGyro = hasGyroInput || filteredGyroYawDeg != 0 || filteredGyroPitchDeg != 0
        hasGyroInput = false
        filteredGyroYawDeg = 0
        filteredGyroPitchDeg = 0
        if hadGyro && !isTouching {
            applyRestTarget()
            isOrientationSettled = false
            isSettled = false
        }
    }

    /// Advances idle exponential damping by `dt` seconds. Under `reduceMotion = true`, resets cleanly to `restPose`.
    public mutating func step(dt: Double, reduceMotion: Bool = false) {
        if reduceMotion {
            snapToStaticMood(.idle)
            return
        }

        let safeDt = max(0, min(dt, 0.25))
        guard safeDt > 0 else { return }

        let tau = isTouching ? Self.tauHover : Self.tauReturn
        let factor = 1.0 - exp(-safeDt / tau)

        yawDeg += (targetYawDeg - yawDeg) * factor
        pitchDeg += (targetPitchDeg - pitchDeg) * factor
        gazeX += (targetGazeX - gazeX) * factor
        gazeY += (targetGazeY - gazeY) * factor
        gazeVelX = 0
        gazeVelY = 0
        yawNormVel = 0
        pitchNormVel = 0
        hoverRollDeg += (0 - hoverRollDeg) * factor
        hoverRollVel = 0

        let maxResidual = max(
            abs(targetYawDeg - yawDeg),
            max(abs(targetPitchDeg - pitchDeg), max(abs(targetGazeX - gazeX), abs(targetGazeY - gazeY)))
        )

        if !isTouching && maxResidual < Self.settleThreshold {
            yawDeg = targetYawDeg
            pitchDeg = targetPitchDeg
            gazeX = targetGazeX
            gazeY = targetGazeY
            hoverRollDeg = 0
            isOrientationSettled = true
            isTiltSettled = abs(tiltDeg) < Self.settleThreshold
            isSettled = true
        } else {
            isOrientationSettled = false
            isSettled = false
        }
    }

    /// Advances unified state-aware orientation, WaitingUser tilt, and hover micro-roll springs
    /// 1:1 with `desktop/bot_avatar_fsm.go` V2.17.2 R2 `stepOrientationSprings`.
    /// - Active touch (`isTouching == true`): snappy 1st-order exponential follow (`tau = 20ms`, zero overshoot).
    /// - Non-touch: exact analytical critically damped spring (`tau = 32ms`, tilt `tau = 45ms`) toward the
    ///   current mood's real baseline (`restPose` for `.idle`, active mood's pose for non-`.idle`).
    public mutating func stepWithMood(
        mood: BotAvatarMood,
        moodGazeX: Double = 0,
        moodGazeY: Double = 0,
        moodYawDeg: Double = 0,
        moodPitchDeg: Double = 0,
        targetTiltDeg: Double? = nil,
        dt: Double,
        reduceMotion: Bool = false
    ) {
        if reduceMotion {
            snapToStaticMood(mood)
            return
        }

        let safeDt = max(0, min(dt, 0.05))
        guard safeDt > 0 else { return }

        let resolvedTilt = targetTiltDeg ?? (mood == .waitingUser ? 9.0 : 0.0)

        let targetGX: Double
        let targetGY: Double
        let targetYawNorm: Double
        let targetPitchNorm: Double
        let targetHoverRoll: Double

        if isTouching {
            targetGX = Self.clamp(touchNormX + moodGazeX * 0.35, min: -1.0, max: 1.0)
            targetGY = Self.clamp(touchNormY + moodGazeY * 0.35, min: -1.0, max: 1.0)
            targetYawNorm = Self.clamp(
                touchNormX + (moodYawDeg * 0.5) / Self.touchClampDegrees,
                min: -1.0,
                max: 1.0
            )
            targetPitchNorm = Self.clamp(
                -touchNormY + (moodPitchDeg * 0.5) / Self.touchClampDegrees,
                min: -1.0,
                max: 1.0
            )
            let refGX = (mood == .idle) ? restPose.gazeX : 0.0
            targetHoverRoll = (touchNormX - refGX) * 4.0
        } else if hasGyroInput {
            let gyroGazeX = (filteredGyroYawDeg / Self.gyroClampDegrees) * 0.6
            let gyroGazeY = -(filteredGyroPitchDeg / Self.gyroClampDegrees) * 0.6
            if mood == .idle {
                targetGX = Self.clamp(restPose.gazeX + gyroGazeX, min: -1.0, max: 1.0)
                targetGY = Self.clamp(restPose.gazeY + gyroGazeY, min: -1.0, max: 1.0)
                let gyroYaw = Self.clamp(
                    restPose.yawDeg + filteredGyroYawDeg,
                    min: -Self.touchClampDegrees,
                    max: Self.touchClampDegrees
                )
                let gyroPitch = Self.clamp(
                    restPose.pitchDeg + filteredGyroPitchDeg,
                    min: -Self.touchClampDegrees,
                    max: Self.touchClampDegrees
                )
                targetYawNorm = gyroYaw / Self.touchClampDegrees
                targetPitchNorm = gyroPitch / Self.touchClampDegrees
                targetHoverRoll = gyroGazeX * 4.0
            } else {
                targetGX = Self.clamp(moodGazeX + gyroGazeX * 0.35, min: -1.0, max: 1.0)
                targetGY = Self.clamp(moodGazeY + gyroGazeY * 0.35, min: -1.0, max: 1.0)
                let gyroYaw = Self.clamp(
                    moodYawDeg + filteredGyroYawDeg * 0.5,
                    min: -Self.touchClampDegrees,
                    max: Self.touchClampDegrees
                )
                let gyroPitch = Self.clamp(
                    moodPitchDeg + filteredGyroPitchDeg * 0.5,
                    min: -Self.touchClampDegrees,
                    max: Self.touchClampDegrees
                )
                targetYawNorm = gyroYaw / Self.touchClampDegrees
                targetPitchNorm = gyroPitch / Self.touchClampDegrees
                targetHoverRoll = 0
            }
        } else {
            if mood == .idle {
                targetGX = restPose.gazeX
                targetGY = restPose.gazeY
                targetYawNorm = restPose.yawDeg / Self.touchClampDegrees
                targetPitchNorm = restPose.pitchDeg / Self.touchClampDegrees
            } else {
                targetGX = Self.clamp(moodGazeX, min: -1.0, max: 1.0)
                targetGY = Self.clamp(moodGazeY, min: -1.0, max: 1.0)
                targetYawNorm = Self.clamp(moodYawDeg / Self.touchClampDegrees, min: -1.0, max: 1.0)
                targetPitchNorm = Self.clamp(moodPitchDeg / Self.touchClampDegrees, min: -1.0, max: 1.0)
            }
            targetHoverRoll = 0
        }

        targetGazeX = targetGX
        targetGazeY = targetGY
        targetYawDeg = targetYawNorm * Self.touchClampDegrees
        targetPitchDeg = targetPitchNorm * Self.touchClampDegrees

        let (nextTilt, nextTiltVel) = Self.stepCritSpring(
            pos: tiltDeg,
            vel: tiltVel,
            target: resolvedTilt,
            tau: Self.tauTilt,
            dt: safeDt
        )
        tiltDeg = nextTilt
        tiltVel = nextTiltVel
        isTiltSettled = Self.springSettled(pos: tiltDeg, vel: tiltVel, target: resolvedTilt)

        var yawNorm = yawDeg / Self.touchClampDegrees
        var pitchNorm = pitchDeg / Self.touchClampDegrees

        if isTouching {
            gazeX = Self.stepExpFollow(pos: gazeX, target: targetGX, tau: Self.tauHover, dt: safeDt)
            gazeY = Self.stepExpFollow(pos: gazeY, target: targetGY, tau: Self.tauHover, dt: safeDt)
            yawNorm = Self.stepExpFollow(pos: yawNorm, target: targetYawNorm, tau: Self.tauHover, dt: safeDt)
            pitchNorm = Self.stepExpFollow(pos: pitchNorm, target: targetPitchNorm, tau: Self.tauHover, dt: safeDt)
            hoverRollDeg = Self.stepExpFollow(pos: hoverRollDeg, target: targetHoverRoll, tau: Self.tauHover, dt: safeDt)
            gazeVelX = 0
            gazeVelY = 0
            yawNormVel = 0
            pitchNormVel = 0
            hoverRollVel = 0
            isOrientationSettled =
                abs(gazeX - targetGX) < Self.settleThreshold
                && abs(gazeY - targetGY) < Self.settleThreshold
                && abs(yawNorm - targetYawNorm) < Self.settleThreshold
                && abs(pitchNorm - targetPitchNorm) < Self.settleThreshold
                && abs(hoverRollDeg - targetHoverRoll) < Self.settleThreshold
        } else {
            (gazeX, gazeVelX) = Self.stepCritSpring(pos: gazeX, vel: gazeVelX, target: targetGX, tau: Self.tauReturn, dt: safeDt)
            (gazeY, gazeVelY) = Self.stepCritSpring(pos: gazeY, vel: gazeVelY, target: targetGY, tau: Self.tauReturn, dt: safeDt)
            (yawNorm, yawNormVel) = Self.stepCritSpring(pos: yawNorm, vel: yawNormVel, target: targetYawNorm, tau: Self.tauReturn, dt: safeDt)
            (pitchNorm, pitchNormVel) = Self.stepCritSpring(pos: pitchNorm, vel: pitchNormVel, target: targetPitchNorm, tau: Self.tauReturn, dt: safeDt)
            (hoverRollDeg, hoverRollVel) = Self.stepCritSpring(pos: hoverRollDeg, vel: hoverRollVel, target: targetHoverRoll, tau: Self.tauReturn, dt: safeDt)
            isOrientationSettled =
                Self.springSettled(pos: gazeX, vel: gazeVelX, target: targetGX)
                && Self.springSettled(pos: gazeY, vel: gazeVelY, target: targetGY)
                && Self.springSettled(pos: yawNorm, vel: yawNormVel, target: targetYawNorm)
                && Self.springSettled(pos: pitchNorm, vel: pitchNormVel, target: targetPitchNorm)
                && Self.springSettled(pos: hoverRollDeg, vel: hoverRollVel, target: targetHoverRoll)
        }

        yawDeg = yawNorm * Self.touchClampDegrees
        pitchDeg = pitchNorm * Self.touchClampDegrees
        isSettled = isOrientationSettled && isTiltSettled && !isTouching
    }

    /// Composes the unified live render pose 1:1 with `desktop/bot_avatar_fsm.go` `composeBot3DLivePose`.
    /// When settled on `.idle` or `.waitingUser`, matches `BotAvatarPose.staticPose(for:restPose:)` with `< 1e-6` error.
    public func composeLivePose(
        eyeOpen: Double = 1.0,
        eyeScaleW: Double = 1.0,
        eyeScaleH: Double = 1.0,
        eyeMode: BotAvatarEyeMode = .normal,
        moodRollDeg: Double = 0.0
    ) -> BotAvatarPose {
        BotAvatarPose(
            eyeOpen: eyeOpen,
            eyeScaleW: eyeScaleW,
            eyeScaleH: eyeScaleH,
            eyeMode: eyeMode,
            gazeX: Self.clamp(gazeX, min: -1.0, max: 1.0),
            gazeY: Self.clamp(gazeY, min: -1.0, max: 1.0),
            pitchDeg: pitchDeg,
            yawDeg: yawDeg,
            dynRollDeg: tiltDeg + hoverRollDeg + moodRollDeg
        )
    }

    private mutating func applyRestTarget() {
        targetYawDeg = restPose.yawDeg
        targetPitchDeg = restPose.pitchDeg
        targetGazeX = restPose.gazeX
        targetGazeY = restPose.gazeY
    }

    private mutating func applyGyroTarget() {
        targetYawDeg = Self.clamp(
            restPose.yawDeg + filteredGyroYawDeg,
            min: -Self.touchClampDegrees,
            max: Self.touchClampDegrees
        )
        targetPitchDeg = Self.clamp(
            restPose.pitchDeg + filteredGyroPitchDeg,
            min: -Self.touchClampDegrees,
            max: Self.touchClampDegrees
        )
        targetGazeX = Self.clamp(restPose.gazeX + filteredGyroYawDeg / Self.gyroClampDegrees * 0.6, min: -1.0, max: 1.0)
        targetGazeY = Self.clamp(restPose.gazeY - filteredGyroPitchDeg / Self.gyroClampDegrees * 0.6, min: -1.0, max: 1.0)
    }

    private static func stepExpFollow(pos: Double, target: Double, tau: Double, dt: Double) -> Double {
        guard dt > 0 else { return pos }
        let clampedDt = min(dt, 0.05)
        guard tau > 0.001 else { return target }
        let alpha = 1.0 - exp(-clampedDt / tau)
        let next = pos + (target - pos) * alpha
        if abs(next - target) < settleThreshold {
            return target
        }
        return next
    }

    private static func stepCritSpring(
        pos: Double,
        vel: Double,
        target: Double,
        tau: Double,
        dt: Double
    ) -> (Double, Double) {
        guard dt > 0 else { return (pos, vel) }
        let clampedDt = min(dt, 0.05)
        guard tau > 0.001 else { return (target, 0) }
        let w = 1.0 / tau
        let x = pos - target
        let e = exp(-w * clampedDt)
        let c1 = x
        let c2 = vel + w * x
        let newPos = target + (c1 + c2 * clampedDt) * e
        let newVel = (c2 - w * (c1 + c2 * clampedDt)) * e
        if abs(newPos - target) < settleThreshold && abs(newVel * tau) < settleThreshold {
            return (target, 0)
        }
        return (newPos, newVel)
    }

    private static func springSettled(pos: Double, vel: Double, target: Double) -> Bool {
        abs(pos - target) < settleThreshold && abs(vel) < velocitySettleThreshold
    }

    private static func clamp(_ value: Double, min lo: Double, max hi: Double) -> Double {
        Swift.max(lo, Swift.min(hi, value))
    }
}
