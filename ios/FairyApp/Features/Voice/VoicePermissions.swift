import AVFoundation
import Foundation
import Speech
import UIKit

public enum VoiceAuthorizationState: String, Sendable, Equatable {
    case undetermined
    case granted
    case denied
}

public struct VoicePermissionSnapshot: Sendable, Equatable {
    public let microphone: VoiceAuthorizationState
    public let speech: VoiceAuthorizationState

    public init(microphone: VoiceAuthorizationState, speech: VoiceAuthorizationState) {
        self.microphone = microphone
        self.speech = speech
    }

    public var allGranted: Bool {
        microphone == .granted && speech == .granted
    }

    public var anyUndetermined: Bool {
        microphone == .undetermined || speech == .undetermined
    }
}

/// Injectable authorization interface for Hold-to-Talk microphone + speech recognition permissions.
public protocol VoicePermissionAuthorizing: Sendable {
    func currentSnapshot() -> VoicePermissionSnapshot
    func requestMicrophonePermission() async -> Bool
    func requestSpeechPermission() async -> Bool
}

/// Strictly `nonisolated` TCC permission bridge (INV-8 / PM-280).
///
/// Under Swift 6 strict concurrency, closures created inside `@MainActor` functions inherit
/// main-actor isolation and insert runtime queue assertions (`dispatch_assert_queue(main)`).
/// Because `AVAudioApplication.requestRecordPermission` and `SFSpeechRecognizer.requestAuthorization`
/// invoke their completion handlers on arbitrary TCC background queues, these wrappers MUST remain
/// `nonisolated` with `@Sendable` callbacks so they never SIGTRAP on permission callback delivery.
public enum VoicePermissionBridge {
    public nonisolated static func currentMicrophoneState() -> VoiceAuthorizationState {
        switch AVAudioApplication.shared.recordPermission {
        case .granted:
            return .granted
        case .denied:
            return .denied
        case .undetermined:
            return .undetermined
        @unknown default:
            return .denied
        }
    }

    public nonisolated static func currentSpeechState() -> VoiceAuthorizationState {
        switch SFSpeechRecognizer.authorizationStatus() {
        case .authorized:
            return .granted
        case .denied, .restricted:
            return .denied
        case .notDetermined:
            return .undetermined
        @unknown default:
            return .denied
        }
    }

    public nonisolated static func requestMicrophonePermission(_ completion: @escaping @Sendable (Bool) -> Void) {
        AVAudioApplication.requestRecordPermission { granted in
            completion(granted)
        }
    }

    public nonisolated static func requestSpeechPermission(
        _ completion: @escaping @Sendable (SFSpeechRecognizerAuthorizationStatus) -> Void
    ) {
        SFSpeechRecognizer.requestAuthorization { status in
            completion(status)
        }
    }

    public nonisolated static func requestMicrophonePermissionAsync() async -> Bool {
        await withCheckedContinuation { continuation in
            requestMicrophonePermission { granted in
                continuation.resume(returning: granted)
            }
        }
    }

    public nonisolated static func requestSpeechPermissionAsync() async -> Bool {
        await withCheckedContinuation { continuation in
            requestSpeechPermission { status in
                continuation.resume(returning: status == .authorized)
            }
        }
    }

    @MainActor
    public static func openAppSettings() {
        guard let url = URL(string: UIApplication.openSettingsURLString) else { return }
        UIApplication.shared.open(url)
    }
}

public struct SystemVoicePermissionAuthorizer: VoicePermissionAuthorizing {
    public init() {}

    public func currentSnapshot() -> VoicePermissionSnapshot {
        VoicePermissionSnapshot(
            microphone: VoicePermissionBridge.currentMicrophoneState(),
            speech: VoicePermissionBridge.currentSpeechState()
        )
    }

    public func requestMicrophonePermission() async -> Bool {
        await VoicePermissionBridge.requestMicrophonePermissionAsync()
    }

    public func requestSpeechPermission() async -> Bool {
        await VoicePermissionBridge.requestSpeechPermissionAsync()
    }
}
