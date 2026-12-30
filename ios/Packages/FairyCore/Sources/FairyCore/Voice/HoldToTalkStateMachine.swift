import Foundation

// MARK: - Pure Geometry Primitives (Zero UIKit / CoreGraphics)

public struct VoicePoint: Sendable, Equatable, Hashable {
    public let x: Double
    public let y: Double

    public init(x: Double, y: Double) {
        self.x = x
        self.y = y
    }
}

public struct VoiceRect: Sendable, Equatable, Hashable {
    public let minX: Double
    public let minY: Double
    public let width: Double
    public let height: Double

    public var maxX: Double { minX + width }
    public var maxY: Double { minY + height }

    public init(x: Double, y: Double, width: Double, height: Double) {
        self.minX = x
        self.minY = y
        self.width = max(0, width)
        self.height = max(0, height)
    }

    public func insetBy(dx: Double, dy: Double) -> VoiceRect {
        VoiceRect(
            x: minX + dx,
            y: minY + dy,
            width: max(0, width - 2 * dx),
            height: max(0, height - 2 * dy)
        )
    }

    public func contains(_ point: VoicePoint) -> Bool {
        point.x >= minX && point.x <= maxX && point.y >= minY && point.y <= maxY
    }
}

// MARK: - AimCoyote (120ms Debounce + 8pt Hit-Area Slop)

public enum VoiceHitZone: String, Sendable, Equatable, Hashable {
    case send
    case cancel
    case editText
}

/// Prevents accidental misses when a thumb slightly slips off Cancel / Edit-Text just before lift-off.
/// Expands target hit rects by `targetSlop` (8pt) and keeps the last hovered secondary zone locked
/// for `coyoteDuration` (120ms) after leaving it.
public struct AimCoyote: Sendable, Equatable {
    public static let defaultCoyoteDuration: TimeInterval = 0.120
    public static let defaultTargetSlop: Double = 8.0

    public let coyoteDuration: TimeInterval
    public let targetSlop: Double

    private var lastSecondaryZone: VoiceHitZone?
    private var lastSecondaryInsideAt: TimeInterval?

    public init(
        coyoteDuration: TimeInterval = AimCoyote.defaultCoyoteDuration,
        targetSlop: Double = AimCoyote.defaultTargetSlop
    ) {
        self.coyoteDuration = max(0, coyoteDuration)
        self.targetSlop = max(0, targetSlop)
    }

    public mutating func reset() {
        lastSecondaryZone = nil
        lastSecondaryInsideAt = nil
    }

    /// Evaluates the current hit zone with `targetSlop` expansion and `coyoteDuration` memory.
    public mutating func evaluate(
        point: VoicePoint,
        cancelRect: VoiceRect,
        editTextRect: VoiceRect,
        at timestamp: TimeInterval
    ) -> VoiceHitZone {
        let expandedCancel = cancelRect.insetBy(dx: -targetSlop, dy: -targetSlop)
        let expandedEdit = editTextRect.insetBy(dx: -targetSlop, dy: -targetSlop)

        if expandedCancel.contains(point) {
            lastSecondaryZone = .cancel
            lastSecondaryInsideAt = timestamp
            return .cancel
        }
        if expandedEdit.contains(point) {
            lastSecondaryZone = .editText
            lastSecondaryInsideAt = timestamp
            return .editText
        }

        if let zone = lastSecondaryZone,
           let lastInside = lastSecondaryInsideAt,
           (timestamp - lastInside) <= coyoteDuration + 1e-9 {
            return zone
        }

        return .send
    }
}

// MARK: - Hold-to-Talk State Machine

public enum HoldToTalkPhase: Sendable, Equatable {
    case idle
    case arming(startedAt: TimeInterval)
    case recording(startedAt: TimeInterval, zone: VoiceHitZone, partialTranscript: String)
    case voiceOverRecording(startedAt: TimeInterval, partialTranscript: String)

    public var isRecording: Bool {
        switch self {
        case .recording, .voiceOverRecording: return true
        case .idle, .arming: return false
        }
    }
}

public enum HoldToTalkOutcome: Sendable, Equatable {
    case none
    case recordingStarted
    case send(transcript: String)
    case editText(transcript: String)
    case cancel
    case discardTooShort
    case discardEmpty
    case interrupted
}

/// Pure Swift hold-to-talk state machine covering:
/// - `minimumPressDuration` (120ms) before starting capture
/// - `minimumHoldDuration` (400ms) minimum valid utterance duration
/// - 3-way release (`.send` / `.cancel` / `.editText`) with `AimCoyote` (120ms + 8pt slop)
/// - System interruption clean reset (`onInterrupted`)
/// - VoiceOver single-tap toggle mode (`toggleVoiceOverRecording`)
public struct HoldToTalkStateMachine: Sendable, Equatable {
    public static let defaultMinimumPressDuration: TimeInterval = 0.12
    public static let defaultMinimumHoldDuration: TimeInterval = 0.40
    private static let timingEpsilon: TimeInterval = 1e-9

    public let minimumPressDuration: TimeInterval
    public let minimumHoldDuration: TimeInterval

    public private(set) var phase: HoldToTalkPhase = .idle
    public private(set) var coyote: AimCoyote

    public init(
        minimumPressDuration: TimeInterval = HoldToTalkStateMachine.defaultMinimumPressDuration,
        minimumHoldDuration: TimeInterval = HoldToTalkStateMachine.defaultMinimumHoldDuration,
        coyote: AimCoyote = AimCoyote()
    ) {
        self.minimumPressDuration = minimumPressDuration
        self.minimumHoldDuration = minimumHoldDuration
        self.coyote = coyote
    }

    public mutating func touchDown(at timestamp: TimeInterval) {
        coyote.reset()
        phase = .arming(startedAt: timestamp)
    }

    /// Promotes `.arming` to `.recording` once `minimumPressDuration` (0.12s) has elapsed.
    @discardableResult
    public mutating func evaluatePressThreshold(at timestamp: TimeInterval) -> HoldToTalkOutcome {
        guard case .arming(let startedAt) = phase else {
            return .none
        }
        if (timestamp - startedAt) + Self.timingEpsilon >= minimumPressDuration {
            phase = .recording(startedAt: startedAt, zone: .send, partialTranscript: "")
            return .recordingStarted
        }
        return .none
    }

    @discardableResult
    public mutating func touchMoved(
        to point: VoicePoint,
        cancelRect: VoiceRect,
        editTextRect: VoiceRect,
        at timestamp: TimeInterval
    ) -> VoiceHitZone {
        if case .arming(let startedAt) = phase,
           (timestamp - startedAt) + Self.timingEpsilon >= minimumPressDuration {
            phase = .recording(startedAt: startedAt, zone: .send, partialTranscript: "")
        }
        guard case .recording(let startedAt, _, let transcript) = phase else {
            return .send
        }
        let zone = coyote.evaluate(point: point, cancelRect: cancelRect, editTextRect: editTextRect, at: timestamp)
        phase = .recording(startedAt: startedAt, zone: zone, partialTranscript: transcript)
        return zone
    }

    public mutating func updateTranscript(_ transcript: String) {
        switch phase {
        case .recording(let startedAt, let zone, _):
            phase = .recording(startedAt: startedAt, zone: zone, partialTranscript: transcript)
        case .voiceOverRecording(let startedAt, _):
            phase = .voiceOverRecording(startedAt: startedAt, partialTranscript: transcript)
        case .idle, .arming:
            break
        }
    }

    public mutating func touchUp(
        at point: VoicePoint,
        cancelRect: VoiceRect,
        editTextRect: VoiceRect,
        timestamp: TimeInterval
    ) -> HoldToTalkOutcome {
        switch phase {
        case .idle, .voiceOverRecording:
            return .none

        case .arming:
            phase = .idle
            coyote.reset()
            return .discardTooShort

        case .recording(let startedAt, _, let transcript):
            let finalZone = coyote.evaluate(point: point, cancelRect: cancelRect, editTextRect: editTextRect, at: timestamp)
            let holdDuration = timestamp - startedAt
            phase = .idle
            coyote.reset()

            if finalZone == .cancel {
                return .cancel
            }
            if holdDuration + Self.timingEpsilon < minimumHoldDuration {
                return .discardTooShort
            }
            let cleaned = transcript.trimmingCharacters(in: .whitespacesAndNewlines)
            if cleaned.isEmpty {
                return .discardEmpty
            }
            switch finalZone {
            case .send:
                return .send(transcript: cleaned)
            case .editText:
                return .editText(transcript: cleaned)
            case .cancel:
                return .cancel
            }
        }
    }

    /// Cleanly aborts any active arming or recording session on phone call / audio route interruption / app background.
    @discardableResult
    public mutating func onInterrupted() -> HoldToTalkOutcome {
        guard phase != .idle else { return .none }
        phase = .idle
        coyote.reset()
        return .interrupted
    }

    // MARK: - VoiceOver Single-Tap Toggle Mode

    /// Single-tap toggle for VoiceOver accessibility: first tap starts recording, second tap finishes and sends.
    public mutating func toggleVoiceOverRecording(at timestamp: TimeInterval) -> HoldToTalkOutcome {
        switch phase {
        case .idle:
            coyote.reset()
            phase = .voiceOverRecording(startedAt: timestamp, partialTranscript: "")
            return .recordingStarted

        case .voiceOverRecording(_, let transcript):
            phase = .idle
            coyote.reset()
            let cleaned = transcript.trimmingCharacters(in: .whitespacesAndNewlines)
            return cleaned.isEmpty ? .discardEmpty : .send(transcript: cleaned)

        case .arming, .recording:
            phase = .idle
            coyote.reset()
            return .cancel
        }
    }

    public mutating func cancelVoiceOverRecording() -> HoldToTalkOutcome {
        guard case .voiceOverRecording = phase else { return .none }
        phase = .idle
        coyote.reset()
        return .cancel
    }
}

// MARK: - SpeechRecognitionProvider Protocol

public enum SpeechRecognitionEvent: Sendable, Equatable {
    case partialTranscript(String)
    case finalTranscript(String)
    case audioLevel(Double)
}

/// Platform-agnostic `Sendable` speech recognition protocol implemented by `FairyApp` using `SFSpeechRecognizer`.
public protocol SpeechRecognitionProvider: Sendable {
    func startRecognition(localeIdentifier: String?) async throws -> AsyncThrowingStream<SpeechRecognitionEvent, Error>
    func stopRecognition() async
    func cancelRecognition() async
}

// MARK: - 4-Bar Voice Level Meter

/// Computes normalized 4-bar equalizer heights using Fairy iOS V1.0 weights `[0.55, 1.0, 0.8, 0.4]`.
public struct VoiceLevelMeter: Sendable, Equatable {
    public static let barWeights: [Double] = [0.55, 1.0, 0.8, 0.4]

    public let minHeightRatio: Double
    public let smoothingAlpha: Double
    public private(set) var smoothedLevel: Double = 0

    public init(minHeightRatio: Double = 0.15, smoothingAlpha: Double = 0.35) {
        self.minHeightRatio = max(0, min(1, minHeightRatio))
        self.smoothingAlpha = max(0.01, min(1, smoothingAlpha))
    }

    /// Updates meter with normalized microphone input level in `[0, 1]` and returns 4 bar height ratios in `[minHeightRatio, 1]`.
    public mutating func update(rawLevel: Double) -> [Double] {
        let clamped = max(0, min(1, rawLevel))
        smoothedLevel += (clamped - smoothedLevel) * smoothingAlpha
        return Self.barRatios(forLevel: smoothedLevel, minHeightRatio: minHeightRatio)
    }

    public mutating func reset() {
        smoothedLevel = 0
    }

    public static func barRatios(forLevel level: Double, minHeightRatio: Double = 0.15) -> [Double] {
        let clamped = max(0, min(1, level))
        let floorVal = max(0, min(1, minHeightRatio))
        return barWeights.map { weight in
            let scaled = floorVal + (1.0 - floorVal) * clamped * weight
            return max(floorVal, min(1.0, scaled))
        }
    }
}
