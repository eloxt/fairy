import Foundation

public enum BotAvatarFeedbackKind: String, Sendable, Equatable, Hashable {
    case completed
    case error

    /// Duration before feedback automatically returns to `.idle`.
    public var durationSeconds: TimeInterval {
        switch self {
        case .completed: return 0.85
        case .error: return 1.00
        }
    }
}

/// 5-state semantic mood matching `desktop/bot_avatar_3d.go` and Fairy iOS V1.0 UI spec.
public enum BotAvatarMood: Sendable, Equatable, Hashable {
    case idle
    case thinking
    case working
    case waitingUser
    case feedback(BotAvatarFeedbackKind)
}

/// Live run/interaction signals fed into `BotAvatarMoodFSM`.
public struct BotAvatarMoodSignals: Sendable, Equatable {
    public let hasPendingApprovalOrQuestion: Bool
    public let hasActiveTool: Bool
    public let isStreamingOrThinking: Bool

    public init(
        hasPendingApprovalOrQuestion: Bool = false,
        hasActiveTool: Bool = false,
        isStreamingOrThinking: Bool = false
    ) {
        self.hasPendingApprovalOrQuestion = hasPendingApprovalOrQuestion
        self.hasActiveTool = hasActiveTool
        self.isStreamingOrThinking = isStreamingOrThinking
    }
}

/// Resting gaze baseline per UI surface matching `desktop/bot_avatar_3d.go` V2.17.2 `BotAvatarRestProfile`.
public enum BotAvatarRestPose: String, Sendable, Equatable, Hashable, CaseIterable, Codable {
    case center
    case lookUpRight

    /// Normalized horizontal resting gaze in `[-1, 1]`.
    public var gazeX: Double {
        switch self {
        case .center: return 0.0
        case .lookUpRight: return 0.60
        }
    }

    /// Normalized vertical resting gaze in `[-1, 1]` (negative = looking upward).
    public var gazeY: Double {
        switch self {
        case .center: return 0.0
        case .lookUpRight: return -0.56
        }
    }

    /// Resting head yaw in degrees (positive = looking right).
    public var yawDeg: Double {
        switch self {
        case .center: return 0.0
        case .lookUpRight: return 25.0
        }
    }

    /// Resting head upward pitch in degrees (positive = looking upward).
    public var pitchDeg: Double {
        switch self {
        case .center: return 0.0
        case .lookUpRight: return 25.0
        }
    }
}

/// Computes the 3D spherical gaze perspective shear angle in degrees:
/// `Δθ_persp = -atan(sin(yaw) * tan(pitchUp))` (in degrees), optionally scaled by `shearFactor`.
public func perspectiveShearDegrees(
    yawDeg: Double,
    pitchDeg: Double,
    shearFactor: Double = 1.0
) -> Double {
    let deg2rad = Double.pi / 180.0
    let yawRad = yawDeg * deg2rad
    let pitchRad = pitchDeg * deg2rad
    let sinYaw = sin(yawRad)
    let cosPitch = max(cos(pitchRad), 0.25)
    let tanPitch = sin(pitchRad) / cosPitch
    let shearRad = -atan2(sinYaw * tanPitch, 1.0)
    return (shearRad / deg2rad) * shearFactor
}

/// Eye rendering mode matching `desktop/bot_avatar_3d.go` and Fairy iOS V1.0 spec
/// (`0 = normal`, `1 = happy arc`, `2 = error half-lid ~50%`).
public enum BotAvatarEyeMode: Int, Sendable, Equatable, Hashable {
    case normal = 0
    case happyArc = 1
    case errorHalfLid = 2
}

/// Rendering pose parameters produced for either animated frames or `ReduceMotion` static poses.
public struct BotAvatarPose: Sendable, Equatable {
    public let eyeOpen: Double
    public let eyeScaleW: Double
    public let eyeScaleH: Double
    public let eyeMode: BotAvatarEyeMode
    public let gazeX: Double
    public let gazeY: Double
    public let pitchDeg: Double
    public let yawDeg: Double
    public let dynRollDeg: Double

    public init(
        eyeOpen: Double = 1.0,
        eyeScaleW: Double = 1.0,
        eyeScaleH: Double = 1.0,
        eyeMode: BotAvatarEyeMode = .normal,
        gazeX: Double = 0.0,
        gazeY: Double = 0.0,
        pitchDeg: Double = 0.0,
        yawDeg: Double = 0.0,
        dynRollDeg: Double = 0.0
    ) {
        self.eyeOpen = eyeOpen
        self.eyeScaleW = eyeScaleW
        self.eyeScaleH = eyeScaleH
        self.eyeMode = eyeMode
        self.gazeX = gazeX
        self.gazeY = gazeY
        self.pitchDeg = pitchDeg
        self.yawDeg = yawDeg
        self.dynRollDeg = dynRollDeg
    }

    /// Exact static resting pose per mood when idle or `ReduceMotion` is enabled (`desktop/bot_avatar_3d.go` V2.17.2).
    public static func staticPose(
        for mood: BotAvatarMood,
        restPose: BotAvatarRestPose = .center
    ) -> BotAvatarPose {
        switch mood {
        case .idle:
            return BotAvatarPose(
                gazeX: restPose.gazeX,
                gazeY: restPose.gazeY,
                pitchDeg: restPose.pitchDeg,
                yawDeg: restPose.yawDeg
            )
        case .thinking:
            return BotAvatarPose(eyeOpen: 0.68, gazeX: 0.28, gazeY: -0.32, pitchDeg: 3.0)
        case .working:
            return BotAvatarPose(eyeScaleH: 1.05, gazeX: 0.25, yawDeg: 5.0)
        case .waitingUser:
            return BotAvatarPose(eyeScaleW: 1.12, eyeScaleH: 1.02, pitchDeg: 4.0, dynRollDeg: 9.0)
        case .feedback(.completed):
            return BotAvatarPose(eyeMode: .happyArc)
        case .feedback(.error):
            return BotAvatarPose(eyeMode: .errorHalfLid)
        }
    }

    /// Convenience forwarding to `perspectiveShearDegrees(yawDeg:pitchDeg:shearFactor:)`.
    public static func perspectiveShearDegrees(
        yawDeg: Double,
        pitchDeg: Double,
        shearFactor: Double = 1.0
    ) -> Double {
        FairyCore.perspectiveShearDegrees(yawDeg: yawDeg, pitchDeg: pitchDeg, shearFactor: shearFactor)
    }
}

/// Deterministic 5-state mood finite state machine enforcing strict priority:
/// `waitingUser > working > thinking > feedback (completed 0.85s / error 1.0s) > idle`.
public struct BotAvatarMoodFSM: Sendable, Equatable {
    /// Maximum feedback pose hold duration under `ReduceMotion` accessibility mode (0.60s).
    public static let reduceMotionFeedbackMaxDuration: TimeInterval = 0.60

    public private(set) var signals: BotAvatarMoodSignals
    private var activeFeedback: BotAvatarFeedbackKind?
    private var feedbackStartedAt: TimeInterval?
    private var feedbackExpiresAt: TimeInterval?

    public init(signals: BotAvatarMoodSignals = BotAvatarMoodSignals()) {
        self.signals = signals
        self.activeFeedback = nil
        self.feedbackStartedAt = nil
        self.feedbackExpiresAt = nil
    }

    /// Evaluates current mood at timestamp `now` without mutating state.
    public func mood(at now: TimeInterval) -> BotAvatarMood {
        if signals.hasPendingApprovalOrQuestion {
            return .waitingUser
        }
        if signals.hasActiveTool {
            return .working
        }
        if signals.isStreamingOrThinking {
            return .thinking
        }
        if let feedback = activeFeedback, let expiresAt = feedbackExpiresAt, now < expiresAt {
            return .feedback(feedback)
        }
        return .idle
    }

    /// Updates active signals and returns the resolved mood at `now`.
    @discardableResult
    public mutating func updateSignals(_ newSignals: BotAvatarMoodSignals, at now: TimeInterval) -> BotAvatarMood {
        signals = newSignals
        pruneExpiredFeedback(at: now)
        return mood(at: now)
    }

    /// Triggers `.feedback(.completed)` (0.85s auto-return to `.idle`).
    @discardableResult
    public mutating func triggerCompleted(at now: TimeInterval) -> BotAvatarMood {
        activeFeedback = .completed
        feedbackStartedAt = now
        feedbackExpiresAt = now + BotAvatarFeedbackKind.completed.durationSeconds
        return mood(at: now)
    }

    /// Triggers `.feedback(.error)` (1.00s auto-return to `.idle`).
    @discardableResult
    public mutating func triggerError(at now: TimeInterval) -> BotAvatarMood {
        activeFeedback = .error
        feedbackStartedAt = now
        feedbackExpiresAt = now + BotAvatarFeedbackKind.error.durationSeconds
        return mood(at: now)
    }

    /// User-stopped run returns straight to `.idle` (never triggers `.error`).
    @discardableResult
    public mutating func triggerStopped(at now: TimeInterval) -> BotAvatarMood {
        signals = BotAvatarMoodSignals(
            hasPendingApprovalOrQuestion: signals.hasPendingApprovalOrQuestion,
            hasActiveTool: false,
            isStreamingOrThinking: false
        )
        activeFeedback = nil
        feedbackStartedAt = nil
        feedbackExpiresAt = nil
        return mood(at: now)
    }

    /// Advances time and clears expired feedback, returning the resulting mood.
    @discardableResult
    public mutating func tick(at now: TimeInterval) -> BotAvatarMood {
        pruneExpiredFeedback(at: now)
        return mood(at: now)
    }

    /// Returns static pose for `ReduceMotion` accessibility mode.
    /// Feedback poses automatically decay to `.idle` (at `restPose`) after `reduceMotionFeedbackMaxDuration` (0.60s).
    public func reduceMotionPose(
        at now: TimeInterval,
        restPose: BotAvatarRestPose = .center
    ) -> BotAvatarPose {
        let resolvedMood = mood(at: now)
        if case .feedback = resolvedMood,
           let startedAt = feedbackStartedAt,
           (now - startedAt) + 1e-9 >= Self.reduceMotionFeedbackMaxDuration {
            return BotAvatarPose.staticPose(for: .idle, restPose: restPose)
        }
        return BotAvatarPose.staticPose(for: resolvedMood, restPose: restPose)
    }

    private mutating func pruneExpiredFeedback(at now: TimeInterval) {
        if let expiresAt = feedbackExpiresAt, now >= expiresAt {
            activeFeedback = nil
            feedbackStartedAt = nil
            feedbackExpiresAt = nil
        }
    }
}
