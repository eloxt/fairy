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

/// Pure Swift exponential spring & gyroscope dynamics controller for 3D bot avatars.
///
/// Exact constants aligned with `desktop/bot_avatar_3d.go` V2.17.2 and iOS V3.0 spec:
/// - `tauHover = 0.020` (touch follow time constant)
/// - `tauReturn = 0.032` (release return time constant)
/// - Touch clamp: `±25°` (matches desktop `bot3DMaxYawDeg`/`bot3DMaxPitchDeg`)
/// - Gyroscope low-pass filter: `alpha = 0.12`, clamp: `±12°`
/// - Settle threshold: `max(|Δyaw|, |Δpitch|, |ΔgazeX|, |ΔgazeY|) < 0.002` -> snaps to `restPose` & `isSettled = true`
public struct BotAvatarMotionController: Sendable, Equatable {
    public static let tauHover: Double = 0.020
    public static let tauReturn: Double = 0.032
    public static let touchClampDegrees: Double = 25.0
    public static let gyroLowPassAlpha: Double = 0.12
    public static let gyroClampDegrees: Double = 12.0
    public static let settleThreshold: Double = 0.002

    public let restPose: BotAvatarRestPose

    public private(set) var yawDeg: Double
    public private(set) var pitchDeg: Double
    public private(set) var gazeX: Double
    public private(set) var gazeY: Double

    public private(set) var targetYawDeg: Double
    public private(set) var targetPitchDeg: Double
    public private(set) var targetGazeX: Double
    public private(set) var targetGazeY: Double

    public private(set) var isTouching: Bool = false
    public private(set) var isSettled: Bool = true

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
            yawDeg: yawDeg
        )
    }

    /// Updates touch target using normalized coordinates in `[-1.0, 1.0]`.
    public mutating func setTouchNormalized(x: Double, y: Double) {
        let cx = Self.clamp(x, min: -1.0, max: 1.0)
        let cy = Self.clamp(y, min: -1.0, max: 1.0)
        isTouching = true
        targetYawDeg = Self.clamp(cx * Self.touchClampDegrees, min: -Self.touchClampDegrees, max: Self.touchClampDegrees)
        targetPitchDeg = Self.clamp(-cy * Self.touchClampDegrees, min: -Self.touchClampDegrees, max: Self.touchClampDegrees)
        targetGazeX = cx
        targetGazeY = cy
        isSettled = false
    }

    /// Ends active touch interaction; avatar springs back to `restPose` (or gyro offset if active).
    public mutating func endTouch() {
        isTouching = false
        if hasGyroInput {
            applyGyroTarget()
        } else {
            applyRestTarget()
        }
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
            isSettled = false
        }
    }

    /// Disables gyroscope influence and returns smoothly to `restPose`.
    public mutating func clearGyroscope() {
        hasGyroInput = false
        filteredGyroYawDeg = 0
        filteredGyroPitchDeg = 0
        if !isTouching {
            applyRestTarget()
            isSettled = false
        }
    }

    /// Advances exponential damping by `dt` seconds. Under `reduceMotion = true`, resets cleanly to `restPose`.
    public mutating func step(dt: Double, reduceMotion: Bool = false) {
        if reduceMotion {
            yawDeg = restPose.yawDeg
            pitchDeg = restPose.pitchDeg
            gazeX = restPose.gazeX
            gazeY = restPose.gazeY
            applyRestTarget()
            isTouching = false
            isSettled = true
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

        let maxResidual = max(
            abs(targetYawDeg - yawDeg),
            max(abs(targetPitchDeg - pitchDeg), max(abs(targetGazeX - gazeX), abs(targetGazeY - gazeY)))
        )

        if !isTouching && maxResidual < Self.settleThreshold {
            yawDeg = targetYawDeg
            pitchDeg = targetPitchDeg
            gazeX = targetGazeX
            gazeY = targetGazeY
            isSettled = true
        } else {
            isSettled = false
        }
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

    private static func clamp(_ value: Double, min lo: Double, max hi: Double) -> Double {
        Swift.max(lo, Swift.min(hi, value))
    }
}
