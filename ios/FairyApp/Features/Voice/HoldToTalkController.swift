import AVFoundation
import CoreGraphics
import FairyCore
import Foundation
import SwiftUI
import UIKit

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

    private final class CaptureTranscriptBox {
        var latestTranscript: String = ""
        var isFlushing: Bool = false
    }

    private enum ReleaseCommitIntent {
        case send
        case editText
    }

    private var recognitionTask: Task<Void, Never>?
    private var activeTranscriptBox: CaptureTranscriptBox?
    private var captureSessionID: UInt64 = 0
    private var toastDismissTask: Task<Void, Never>?
    private var isRequestingPermissions = false
    private let finalTranscriptFlushWindowNanoseconds: UInt64
    private nonisolated(unsafe) var interruptionObserver: NSObjectProtocol?
    private nonisolated(unsafe) var resignActiveObserver: NSObjectProtocol?

    public var onCommitSend: ((String) -> Void)?
    public var onCommitEditText: ((String) -> Void)?

    public init(
        speechProvider: any SpeechRecognitionProvider = AppleSpeechProvider(),
        permissionAuthorizer: any VoicePermissionAuthorizing = SystemVoicePermissionAuthorizer(),
        stateMachine: HoldToTalkStateMachine = HoldToTalkStateMachine(),
        levelMeter: VoiceLevelMeter = VoiceLevelMeter(),
        finalTranscriptFlushWindowNanoseconds: UInt64 = 140_000_000,
        nowProvider: @escaping () -> TimeInterval = { ProcessInfo.processInfo.systemUptime }
    ) {
        self.speechProvider = speechProvider
        self.permissionAuthorizer = permissionAuthorizer
        self.stateMachine = stateMachine
        self.levelMeter = levelMeter
        self.finalTranscriptFlushWindowNanoseconds = finalTranscriptFlushWindowNanoseconds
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

        resignActiveObserver = NotificationCenter.default.addObserver(
            forName: UIApplication.willResignActiveNotification,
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
        if let resignActiveObserver {
            NotificationCenter.default.removeObserver(resignActiveObserver)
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

        let now = nowProvider()
        let point = VoicePoint(x: Double(windowPoint.x), y: Double(windowPoint.y))
        var previewCoyote = stateMachine.coyote
        let evaluatedZone = previewCoyote.evaluate(
            point: point,
            cancelRect: targetRegistry.cancelVoiceRect,
            editTextRect: targetRegistry.editTextVoiceRect,
            at: now
        )
        let outcome = stateMachine.touchUp(
            at: point,
            cancelRect: targetRegistry.cancelVoiceRect,
            editTextRect: targetRegistry.editTextVoiceRect,
            timestamp: now
        )
        finishCaptureAndApply(outcome: outcome, releaseZone: evaluatedZone)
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
        let wasActive = stateMachine.phase != .idle || isOverlayPresented || isVoiceOverRecording || recognitionTask != nil
        let outcome = stateMachine.onInterrupted()
        captureSessionID &+= 1
        recognitionTask?.cancel()
        recognitionTask = nil
        activeTranscriptBox = nil
        resetPresentationState()
        if wasActive {
            await speechProvider.cancelRecognition()
        }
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
        let locale = FairyLanguageStore.shared.resolvedBundleCode
        if snapshot.microphone == .denied && snapshot.speech == .denied {
            permissionDeniedMessage = FairyL10n.string("voice.permission.mic_and_speech", locale: locale)
        } else if snapshot.microphone == .denied {
            permissionDeniedMessage = FairyL10n.string("voice.permission.mic", locale: locale)
        } else {
            permissionDeniedMessage = FairyL10n.string("voice.permission.speech", locale: locale)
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

        captureSessionID &+= 1
        let sessionID = captureSessionID
        let transcriptBox = CaptureTranscriptBox()
        activeTranscriptBox = transcriptBox

        recognitionTask?.cancel()
        let provider = speechProvider
        recognitionTask = Task { @MainActor [weak self] in
            guard let self else { return }
            do {
                let stream = try await provider.startRecognition(localeIdentifier: Locale.current.identifier)
                for try await event in stream {
                    if Task.isCancelled { break }
                    switch event {
                    case .partialTranscript(let text):
                        transcriptBox.latestTranscript = text
                        if self.captureSessionID == sessionID && self.stateMachine.phase.isRecording {
                            self.partialTranscript = text
                            self.stateMachine.updateTranscript(text)
                        }
                    case .finalTranscript(let text):
                        transcriptBox.latestTranscript = text
                        if self.captureSessionID == sessionID && self.stateMachine.phase.isRecording {
                            self.partialTranscript = text
                            self.stateMachine.updateTranscript(text)
                        }
                        if transcriptBox.isFlushing {
                            return
                        }
                    case .audioLevel(let rawLevel):
                        if self.captureSessionID == sessionID && self.stateMachine.phase.isRecording {
                            self.barRatios = self.levelMeter.update(rawLevel: rawLevel)
                        }
                    }
                }
            } catch {
                if !Task.isCancelled && self.captureSessionID == sessionID && !transcriptBox.isFlushing {
                    self.showToast(FairyL10n.string("voice.start_failed", locale: FairyLanguageStore.shared.resolvedBundleCode))
                    await self.handleSystemInterruption()
                }
            }
        }
    }

    private func finishCaptureAndApply(outcome: HoldToTalkOutcome, releaseZone: VoiceHitZone = .send) {
        switch outcome {
        case .cancel, .discardTooShort, .interrupted:
            recognitionTask?.cancel()
            recognitionTask = nil
            activeTranscriptBox = nil
            resetPresentationState()

            let provider = speechProvider
            Task {
                await provider.cancelRecognition()
            }

            if outcome == .cancel {
                FairyHaptics.warning()
            } else if outcome == .discardTooShort {
                showToast(FairyL10n.string("voice.too_short", locale: FairyLanguageStore.shared.resolvedBundleCode))
            }
            return

        case .none, .recordingStarted:
            return

        case .send(let initialText):
            scheduleFlushAndCommit(intent: .send, initialTranscript: initialText)

        case .editText(let initialText):
            scheduleFlushAndCommit(intent: .editText, initialTranscript: initialText)

        case .discardEmpty:
            let intent: ReleaseCommitIntent = (releaseZone == .editText) ? .editText : .send
            scheduleFlushAndCommit(intent: intent, initialTranscript: "")
        }
    }

    /// Keeps the detached `recognitionTask` alive for up to 140ms (or until `.finalTranscript`/stream end)
    /// while hiding the overlay immediately and calling `speechProvider.stopRecognition()` so trailing
    /// syllables are preserved without blocking or interfering with a rapid second long-press (P1-1).
    private func scheduleFlushAndCommit(intent: ReleaseCommitIntent, initialTranscript: String) {
        let sessionID = captureSessionID
        let pendingTask = recognitionTask
        let transcriptBox = activeTranscriptBox
        let capturedPartial = partialTranscript
        let flushWindowNs = finalTranscriptFlushWindowNanoseconds
        let provider = speechProvider

        transcriptBox?.isFlushing = true
        recognitionTask = nil
        activeTranscriptBox = nil
        resetPresentationState()

        Task { @MainActor [weak self] in
            // Signal provider to stop audio capture and flush final transcription (runs concurrently),
            // strictly fenced by `sessionID` so a rapid second press is never stopped by a delayed Task hop.
            let stopTask: Task<Void, Never>?
            if let self, self.captureSessionID == sessionID {
                stopTask = Task {
                    await provider.stopRecognition()
                }
            } else {
                stopTask = nil
            }

            if let pendingTask {
                let timeoutTask = Task {
                    try? await Task.sleep(nanoseconds: flushWindowNs)
                    pendingTask.cancel()
                }
                await pendingTask.value
                timeoutTask.cancel()
            }
            _ = stopTask

            guard let self else { return }
            let boxText = transcriptBox?.latestTranscript.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            let fallbackText = initialTranscript.isEmpty
                ? capturedPartial.trimmingCharacters(in: .whitespacesAndNewlines)
                : initialTranscript.trimmingCharacters(in: .whitespacesAndNewlines)
            let finalText = !boxText.isEmpty ? boxText : fallbackText

            if !finalText.isEmpty {
                switch intent {
                case .send:
                    self.onCommitSend?(finalText)
                case .editText:
                    self.onCommitEditText?(finalText)
                }
            } else if self.captureSessionID == sessionID {
                self.showToast(FairyL10n.string("voice.too_short", locale: FairyLanguageStore.shared.resolvedBundleCode))
            }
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
