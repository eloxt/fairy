import AVFoundation
import FairyCore
import Foundation
import Speech

public enum AppleSpeechProviderError: Error, LocalizedError, Sendable {
    case recognizerUnavailable
    case audioInputUnavailable

    public var errorDescription: String? {
        let locale = FairyLanguageStore.shared.resolvedBundleCode
        switch self {
        case .recognizerUnavailable:
            return FairyL10n.string("voice.speech_unavailable", locale: locale)
        case .audioInputUnavailable:
            return FairyL10n.string("voice.no_mic_input", locale: locale)
        }
    }
}

/// Native `SFSpeechRecognizer` + `AVAudioEngine` implementation of `FairyCore.SpeechRecognitionProvider`.
///
/// Prefers on-device recognition (`requiresOnDeviceRecognition = true`) when supported by the
/// active locale and automatically falls back to cloud recognition if on-device assets are missing.
/// Always deactivates `AVAudioSession` with `.notifyOthersOnDeactivation` on stop or cancel so
/// background audio/podcasts resume cleanly.
public final class AppleSpeechProvider: SpeechRecognitionProvider, @unchecked Sendable {
    private let lock = NSLock()
    private var sessionToken: UInt64 = 0
    private var audioEngine: AVAudioEngine?
    private var recognitionRequest: SFSpeechAudioBufferRecognitionRequest?
    private var recognitionTask: SFSpeechRecognitionTask?
    private var continuation: AsyncThrowingStream<SpeechRecognitionEvent, Error>.Continuation?
    private var sessionActive = false
    private var hardwareAudioSessionActivated = false
    private var hasRetriedCloudFallback = false
    private var activeLocaleIdentifier: String?

    public init() {}

    deinit {
        teardown(expectedToken: nil, cancelTask: true, finishStream: true)
    }

    internal var currentSessionToken: UInt64 {
        lock.withLock { sessionToken }
    }

    internal func isSessionActiveForTesting() -> Bool {
        lock.withLock { sessionActive }
    }

    /// Test hook advancing `sessionToken` and marking active without activating simulator audio hardware.
    internal func activateSessionForTesting() -> UInt64 {
        lock.withLock {
            sessionToken &+= 1
            sessionActive = true
            hardwareAudioSessionActivated = false
            return sessionToken
        }
    }

    public func startRecognition(
        localeIdentifier: String? = nil
    ) async throws -> AsyncThrowingStream<SpeechRecognitionEvent, Error> {
        // Tear down any previous session first before allocating a fresh monotonic token.
        teardown(expectedToken: nil, cancelTask: true, finishStream: true)

        let resolvedLocale: Locale
        if let localeIdentifier, !localeIdentifier.isEmpty {
            resolvedLocale = Locale(identifier: localeIdentifier)
        } else {
            resolvedLocale = Locale.current
        }

        guard let recognizer = SFSpeechRecognizer(locale: resolvedLocale)
            ?? SFSpeechRecognizer(locale: Locale(identifier: "zh-CN"))
            ?? SFSpeechRecognizer(locale: Locale(identifier: "en-US")),
              recognizer.isAvailable else {
            throw AppleSpeechProviderError.recognizerUnavailable
        }

        let token = lock.withLock { () -> UInt64 in
            sessionToken &+= 1
            hasRetriedCloudFallback = false
            activeLocaleIdentifier = recognizer.locale.identifier
            return sessionToken
        }

        return AsyncThrowingStream { streamContinuation in
            let installed = self.lock.withLock { () -> Bool in
                guard self.sessionToken == token else { return false }
                self.continuation = streamContinuation
                return true
            }
            guard installed else {
                streamContinuation.finish()
                return
            }

            streamContinuation.onTermination = { [weak self] _ in
                self?.teardown(expectedToken: token, cancelTask: true, finishStream: false)
            }

            do {
                try self.startEngineAndTask(
                    recognizer: recognizer,
                    preferOnDevice: recognizer.supportsOnDeviceRecognition,
                    token: token
                )
            } catch {
                self.teardown(expectedToken: token, cancelTask: true, finishStream: false)
                streamContinuation.finish(throwing: error)
            }
        }
    }

    public func stopRecognition() async {
        let token = lock.withLock { sessionToken }
        endAudioInputSynchronously(expectedToken: token)

        // Allow SFSpeechRecognizer a brief 140ms window to flush final transcription before tearing down,
        // fenced by `token` so a rapid second press can never be killed by this delayed teardown (P1-1).
        try? await Task.sleep(nanoseconds: 140_000_000)
        teardown(expectedToken: token, cancelTask: false, finishStream: true)
    }

    private func endAudioInputSynchronously(expectedToken: UInt64) {
        let (engine, request) = lock.withLock { () -> (AVAudioEngine?, SFSpeechAudioBufferRecognitionRequest?) in
            guard sessionToken == expectedToken else { return (nil, nil) }
            return (audioEngine, recognitionRequest)
        }
        if let engine {
            engine.inputNode.removeTap(onBus: 0)
            if engine.isRunning {
                engine.stop()
            }
        }
        request?.endAudio()
    }

    public func cancelRecognition() async {
        let token = lock.withLock { sessionToken }
        teardown(expectedToken: token, cancelTask: true, finishStream: true)
    }

    // MARK: - Internal Audio Pipeline

    private func startEngineAndTask(
        recognizer: SFSpeechRecognizer,
        preferOnDevice: Bool,
        token: UInt64
    ) throws {
        let audioSession = AVAudioSession.sharedInstance()
        try audioSession.setCategory(
            .playAndRecord,
            mode: .measurement,
            options: [.duckOthers, .defaultToSpeaker]
        )
        try audioSession.setActive(true, options: .notifyOthersOnDeactivation)

        let engine = AVAudioEngine()
        let inputNode = engine.inputNode
        let format = inputNode.outputFormat(forBus: 0)
        guard format.channelCount > 0, format.sampleRate > 0 else {
            try? audioSession.setActive(false, options: .notifyOthersOnDeactivation)
            throw AppleSpeechProviderError.audioInputUnavailable
        }

        let request = SFSpeechAudioBufferRecognitionRequest()
        request.shouldReportPartialResults = true
        if preferOnDevice && recognizer.supportsOnDeviceRecognition {
            request.requiresOnDeviceRecognition = true
        }
        request.addsPunctuation = true

        let boundContinuation: AsyncThrowingStream<SpeechRecognitionEvent, Error>.Continuation? = lock.withLock {
            guard self.sessionToken == token else { return nil }
            self.audioEngine = engine
            self.recognitionRequest = request
            self.sessionActive = true
            self.hardwareAudioSessionActivated = true
            return self.continuation
        }
        guard boundContinuation != nil else {
            try? audioSession.setActive(false, options: .notifyOthersOnDeactivation)
            return
        }

        inputNode.removeTap(onBus: 0)
        inputNode.installTap(onBus: 0, bufferSize: 1024, format: format) { [weak self, weak request] buffer, _ in
            guard let self else { return }
            let cont = self.lock.withLock { () -> AsyncThrowingStream<SpeechRecognitionEvent, Error>.Continuation? in
                guard self.sessionToken == token else { return nil }
                return self.continuation
            }
            guard let cont else { return }
            request?.append(buffer)
            let level = Self.normalizedAudioLevel(from: buffer)
            cont.yield(.audioLevel(level))
        }

        engine.prepare()
        try engine.start()

        let task = recognizer.recognitionTask(with: request) { [weak self] result, error in
            guard let self else { return }
            if let result {
                let text = result.bestTranscription.formattedString
                let cont = self.lock.withLock { () -> AsyncThrowingStream<SpeechRecognitionEvent, Error>.Continuation? in
                    guard self.sessionToken == token else { return nil }
                    return self.continuation
                }
                guard let cont else { return }
                if result.isFinal {
                    cont.yield(.finalTranscript(text))
                    self.teardown(expectedToken: token, cancelTask: false, finishStream: true)
                } else {
                    cont.yield(.partialTranscript(text))
                }
                return
            }

            if let error {
                self.handleRecognitionError(error, wasOnDevice: preferOnDevice, token: token)
            }
        }

        let keptTask = lock.withLock { () -> Bool in
            guard self.sessionToken == token else { return false }
            self.recognitionTask = task
            return true
        }
        if !keptTask {
            task.cancel()
        }
    }

    private func handleRecognitionError(_ error: Error, wasOnDevice: Bool, token: UInt64) {
        let (isCurrent, shouldFallback, localeID) = lock.withLock { () -> (Bool, Bool, String?) in
            guard sessionToken == token else { return (false, false, nil) }
            let retry = wasOnDevice && !hasRetriedCloudFallback && continuation != nil
            if retry {
                hasRetriedCloudFallback = true
            }
            return (true, retry, activeLocaleIdentifier)
        }
        guard isCurrent else { return }

        if shouldFallback,
           let localeID,
           let recognizer = SFSpeechRecognizer(locale: Locale(identifier: localeID)),
           recognizer.isAvailable {
            teardown(expectedToken: token, cancelTask: true, finishStream: false)
            do {
                try startEngineAndTask(recognizer: recognizer, preferOnDevice: false, token: token)
                return
            } catch {
                // Fall through to normal termination.
            }
        }

        teardown(expectedToken: token, cancelTask: false, finishStream: true)
    }

    internal func teardown(expectedToken: UInt64?, cancelTask: Bool, finishStream: Bool) {
        let snapshot = lock.withLock { () -> (AVAudioEngine?, SFSpeechAudioBufferRecognitionRequest?, SFSpeechRecognitionTask?, AsyncThrowingStream<SpeechRecognitionEvent, Error>.Continuation?, Bool, UInt64)? in
            if let expectedToken, sessionToken != expectedToken {
                return nil
            }
            let result = (audioEngine, recognitionRequest, recognitionTask, continuation, hardwareAudioSessionActivated, sessionToken)
            audioEngine = nil
            recognitionRequest = nil
            recognitionTask = nil
            sessionActive = false
            hardwareAudioSessionActivated = false
            if finishStream {
                continuation = nil
            }
            return result
        }
        guard let (engine, request, task, cont, wasHardwareActive, snapshotToken) = snapshot else { return }

        if let engine {
            engine.inputNode.removeTap(onBus: 0)
            if engine.isRunning {
                engine.stop()
            }
        }
        request?.endAudio()
        if cancelTask {
            task?.cancel()
        } else {
            task?.finish()
        }

        if wasHardwareActive {
            if Thread.isMainThread {
                DispatchQueue.global(qos: .userInitiated).async { [weak self] in
                    if let self, self.lock.withLock({ self.sessionToken != snapshotToken }) {
                        return
                    }
                    try? AVAudioSession.sharedInstance().setActive(false, options: .notifyOthersOnDeactivation)
                }
            } else {
                try? AVAudioSession.sharedInstance().setActive(false, options: .notifyOthersOnDeactivation)
            }
        }

        if finishStream {
            cont?.finish()
        }
    }

    /// Computes normalized `[0, 1]` microphone power level from an `AVAudioPCMBuffer`.
    private static func normalizedAudioLevel(from buffer: AVAudioPCMBuffer) -> Double {
        guard let channelData = buffer.floatChannelData else { return 0 }
        let frameCount = Int(buffer.frameLength)
        guard frameCount > 0 else { return 0 }
        let samples = channelData[0]
        var sumSquares: Float = 0
        for i in 0..<frameCount {
            let sample = samples[i]
            sumSquares += sample * sample
        }
        let rms = sqrt(sumSquares / Float(frameCount))
        let db = 20.0 * log10(Double(max(rms, 1e-6)))
        // Map [-52 dB, -10 dB] -> [0.0, 1.0]
        let normalized = (db + 52.0) / 42.0
        return max(0.0, min(1.0, normalized))
    }
}
