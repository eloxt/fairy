import AVFoundation
import CoreGraphics
import FairyCore
import Foundation
import SwiftUI

/// Shared window-coordinate hit targets reported by `HoldToTalkOverlayView`.
@MainActor
public final class HoldToTalkTargetRegistry: ObservableObject {
    public var cancelRect: CGRect = .zero
    public var editTextRect: CGRect = .zero

    public init() {}

    public var cancelVoiceRect: VoiceRect {
        VoiceRect(
            x: Double(cancelRect.minX),
            y: Double(cancelRect.minY),
            width: Double(cancelRect.width),
            height: Double(cancelRect.height)
        )
    }

    public var editTextVoiceRect: VoiceRect {
        VoiceRect(
            x: Double(editTextRect.minX),
            y: Double(editTextRect.minY),
            width: Double(editTextRect.width),
            height: Double(editTextRect.height)
        )
    }
}

/// `@MainActor` orchestrator driving `FairyCore.HoldToTalkStateMachine`, `VoiceLevelMeter`,
/// `SpeechRecognitionProvider`, serial dual-permission requests (INV-8), audio interruption recovery,
/// and VoiceOver single-tap dictation fallback (AC-14).
@MainActor
public final class HoldToTalkController: ObservableObject {
    @Published public private(set) var isOverlayPresented: Bool = false
    @Published public private(set) var activeZone: VoiceHitZone = .send
    @Published public private(set) var partialTranscript: String = ""
    @Published public private(set) var barRatios: [Double] = [0.15, 0.15, 0.15, 0.15]
    @Published public private(set) var isVoiceOverRecording: Bool = false
    @Published public var toastMessage: String?
    @Published public var permissionDeniedMessage: String?

    public let targetRegistry = HoldToTalkTargetRegistry()
    public private(set) var stateMachine: HoldToTalkStateMachine
    private var levelMeter: VoiceLevelMeter
    private let speechProvider: any SpeechRecognitionProvider
    private let permissionAuthorizer: any VoicePermissionAuthorizing
    private let nowProvider: () -> TimeInterval

    private var recognitionTask: Task<Void, Never>?
    private var toastDismissTask: Task<Void, Never>?
    private var isRequestingPermissions = false
    private nonisolated(unsafe) var interruptionObserver: NSObjectProtocol?

    public var onCommitSend: ((String) -> Void)?
    public var onCommitEditText: ((String) -> Void)?

    public init(
        speechProvider: any SpeechRecognitionProvider = AppleSpeechProvider(),
        permissionAuthorizer: any VoicePermissionAuthorizing = SystemVoicePermissionAuthorizer(),
        stateMachine: HoldToTalkStateMachine = HoldToTalkStateMachine(),
        levelMeter: VoiceLevelMeter = VoiceLevelMeter(),
        nowProvider: @escaping () -> TimeInterval = { ProcessInfo.processInfo.systemUptime }
    ) {
        self.speechProvider = speechProvider
        self.permissionAuthorizer = permissionAuthorizer
        self.stateMachine = stateMachine
        self.levelMeter = levelMeter
        self.nowProvider = nowProvider

        interruptionObserver = NotificationCenter.default.addObserver(
            forName: AVAudioSession.interruptionNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor [weak self] in
                await self?.handleSystemInterruption()
            }
        }
    }

    deinit {
        if let interruptionObserver {
            NotificationCenter.default.removeObserver(interruptionObserver)
        }
    }

    // MARK: - Hold-to-Talk Gesture Entry Points

    /// Called when `UILongPressGestureRecognizer` transitions to `.began` (after `minimumPressDuration = 0.12s`).
    public func handleLongPressBegan() {
        guard !isRequestingPermissions else { return }

        let snapshot = permissionAuthorizer.currentSnapshot()
        if snapshot.anyUndetermined {
            // First-time TCC prompt will interrupt the active gesture; request serially and cleanly reset.
            isRequestingPermissions = true
            Task { [weak self] in
                await self?.requestPermissionsSerially(resetForNextPress: true)
            }
            return
        }

        if !snapshot.allGranted {
            presentPermissionDeniedGuidance(for: snapshot)
            return
        }

        let now = nowProvider()
        stateMachine.touchDown(at: now - stateMachine.minimumPressDuration)
        let outcome = stateMachine.evaluatePressThreshold(at: now)
        guard outcome == .recordingStarted else { return }

        beginLiveCapture(isVoiceOver: false)
    }

    /// Called on `.changed` with the touch location in screen/window coordinates.
    public func handleLongPressChanged(windowPoint: CGPoint) {
        guard stateMachine.phase.isRecording, !isVoiceOverRecording else { return }
        let prevZone = activeZone
        let zone = stateMachine.touchMoved(
            to: VoicePoint(x: Double(windowPoint.x), y: Double(windowPoint.y)),
            cancelRect: targetRegistry.cancelVoiceRect,
            editTextRect: targetRegistry.editTextVoiceRect,
            at: nowProvider()
        )
        if zone != prevZone {
            activeZone = zone
            switch zone {
            case .cancel:
                FairyHaptics.impact(.medium)
            case .editText:
                FairyHaptics.impact(.light)
            case .send:
                break
            }
        }
    }

    /// Called on `.ended` with the lift-off touch location in window coordinates.
    public func handleLongPressEnded(windowPoint: CGPoint) {
        guard stateMachine.phase.isRecording || isOverlayPresented else { return }

        let outcome = stateMachine.touchUp(
            at: VoicePoint(x: Double(windowPoint.x), y: Double(windowPoint.y)),
            cancelRect: targetRegistry.cancelVoiceRect,
            editTextRect: targetRegistry.editTextVoiceRect,
            timestamp: nowProvider()
        )
        finishCaptureAndApply(outcome: outcome)
    }

    /// Called when the gesture recognizer is `.cancelled` or `.failed` by the system.
    public func handleLongPressCancelled() {
        Task { [weak self] in
            await self?.handleSystemInterruption()
        }
    }

    // MARK: - VoiceOver Single-Tap Dictation Fallback

    public func toggleVoiceOverDictation() {
        guard !isRequestingPermissions else { return }

        if !isVoiceOverRecording {
            let snapshot = permissionAuthorizer.currentSnapshot()
            if snapshot.anyUndetermined {
                isRequestingPermissions = true
                Task { [weak self] in
                    guard let self else { return }
                    let granted = await self.requestPermissionsSerially(resetForNextPress: false)
                    if granted {
                        self.startVoiceOverDictationNow()
                    }
                }
                return
            }
            if !snapshot.allGranted {
                presentPermissionDeniedGuidance(for: snapshot)
                return
            }
            startVoiceOverDictationNow()
        } else {
            let outcome = stateMachine.toggleVoiceOverRecording(at: nowProvider())
            finishCaptureAndApply(outcome: outcome)
        }
    }

    public func cancelVoiceOverDictation() {
        guard isVoiceOverRecording else { return }
        let outcome = stateMachine.cancelVoiceOverRecording()
        finishCaptureAndApply(outcome: outcome)
    }

    // MARK: - System Interruption & Lifecycle Reset

    public func handleSystemInterruption() async {
        let outcome = stateMachine.onInterrupted()
        recognitionTask?.cancel()
        recognitionTask = nil
        await speechProvider.cancelRecognition()
        resetPresentationState()
        if outcome == .interrupted {
            FairyHaptics.warning()
        }
    }

    // MARK: - Internal Helpers

    private func startVoiceOverDictationNow() {
        let outcome = stateMachine.toggleVoiceOverRecording(at: nowProvider())
        if outcome == .recordingStarted {
            beginLiveCapture(isVoiceOver: true)
        }
    }

    @discardableResult
    private func requestPermissionsSerially(resetForNextPress: Bool) async -> Bool {
        defer { isRequestingPermissions = false }

        let initial = permissionAuthorizer.currentSnapshot()
        var micGranted = initial.microphone == .granted
        if initial.microphone == .undetermined {
            micGranted = await permissionAuthorizer.requestMicrophonePermission()
        }

        var speechGranted = initial.speech == .granted
        if micGranted && initial.speech == .undetermined {
            speechGranted = await permissionAuthorizer.requestSpeechPermission()
        }

        if resetForNextPress {
            _ = stateMachine.onInterrupted()
            resetPresentationState()
        }

        if !micGranted || !speechGranted {
            presentPermissionDeniedGuidance(
                for: VoicePermissionSnapshot(
                    microphone: micGranted ? .granted : .denied,
                    speech: speechGranted ? .granted : .denied
                )
            )
            return false
        }
        return true
    }

    private func presentPermissionDeniedGuidance(for snapshot: VoicePermissionSnapshot) {
        if snapshot.microphone == .denied && snapshot.speech == .denied {
            permissionDeniedMessage = "请在「系统设置 → Fairy」中开启麦克风和语音识别权限，以使用按住说话功能。"
        } else if snapshot.microphone == .denied {
            permissionDeniedMessage = "请在「系统设置 → Fairy」中开启麦克风权限，以使用按住说话功能。"
        } else {
            permissionDeniedMessage = "请在「系统设置 → Fairy」中开启语音识别权限，以使用按住说话功能。"
        }
    }

    private func beginLiveCapture(isVoiceOver: Bool) {
        levelMeter.reset()
        barRatios = VoiceLevelMeter.barRatios(forLevel: 0)
        partialTranscript = ""
        activeZone = .send
        isVoiceOverRecording = isVoiceOver
        isOverlayPresented = !isVoiceOver
        FairyHaptics.impact(.light)

        recognitionTask?.cancel()
        let provider = speechProvider
        recognitionTask = Task { @MainActor [weak self] in
            guard let self else { return }
            do {
                let stream = try await provider.startRecognition(localeIdentifier: Locale.current.identifier)
                for try await event in stream {
                    if Task.isCancelled { break }
                    switch event {
                    case .partialTranscript(let text), .finalTranscript(let text):
                        self.partialTranscript = text
                        self.stateMachine.updateTranscript(text)
                    case .audioLevel(let rawLevel):
                        self.barRatios = self.levelMeter.update(rawLevel: rawLevel)
                    }
                }
            } catch {
                if !Task.isCancelled {
                    self.showToast("语音识别启动失败")
                    await self.handleSystemInterruption()
                }
            }
        }
    }

    private func finishCaptureAndApply(outcome: HoldToTalkOutcome) {
        let shouldCancelProvider: Bool
        switch outcome {
        case .cancel, .discardTooShort, .interrupted:
            shouldCancelProvider = true
        default:
            shouldCancelProvider = false
        }

        let capturedTranscript = partialTranscript
        recognitionTask?.cancel()
        recognitionTask = nil
        resetPresentationState()

        let provider = speechProvider
        Task {
            if shouldCancelProvider {
                await provider.cancelRecognition()
            } else {
                await provider.stopRecognition()
            }
        }

        switch outcome {
        case .send(let transcript):
            let finalText = transcript.isEmpty ? capturedTranscript.trimmingCharacters(in: .whitespacesAndNewlines) : transcript
            if !finalText.isEmpty {
                onCommitSend?(finalText)
            } else {
                showToast("说话时间太短")
            }
        case .editText(let transcript):
            let finalText = transcript.isEmpty ? capturedTranscript.trimmingCharacters(in: .whitespacesAndNewlines) : transcript
            if !finalText.isEmpty {
                onCommitEditText?(finalText)
            } else {
                showToast("说话时间太短")
            }
        case .cancel:
            FairyHaptics.warning()
        case .discardTooShort, .discardEmpty:
            showToast("说话时间太短")
        case .interrupted, .none, .recordingStarted:
            break
        }
    }

    private func resetPresentationState() {
        isOverlayPresented = false
        isVoiceOverRecording = false
        activeZone = .send
        partialTranscript = ""
        levelMeter.reset()
        barRatios = VoiceLevelMeter.barRatios(forLevel: 0)
    }

    private func showToast(_ message: String) {
        toastDismissTask?.cancel()
        toastMessage = message
        toastDismissTask = Task { @MainActor [weak self] in
            try? await Task.sleep(nanoseconds: 1_500_000_000)
            guard !Task.isCancelled else { return }
            if self?.toastMessage == message {
                self?.toastMessage = nil
            }
        }
    }
}
