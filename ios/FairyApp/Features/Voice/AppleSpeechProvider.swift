import AVFoundation
import FairyCore
import Foundation
import Speech

public enum AppleSpeechProviderError: Error, LocalizedError, Sendable {
    case recognizerUnavailable
    case audioInputUnavailable

    public var errorDescription: String? {
        switch self {
        case .recognizerUnavailable:
            return "语音识别服务暂不可用"
        case .audioInputUnavailable:
            return "未检测到可用麦克风输入"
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
    private var audioEngine: AVAudioEngine?
    private var recognitionRequest: SFSpeechAudioBufferRecognitionRequest?
    private var recognitionTask: SFSpeechRecognitionTask?
    private var continuation: AsyncThrowingStream<SpeechRecognitionEvent, Error>.Continuation?
    private var sessionActive = false
    private var hasRetriedCloudFallback = false
    private var activeLocaleIdentifier: String?

    public init() {}

    public func startRecognition(
        localeIdentifier: String? = nil
    ) async throws -> AsyncThrowingStream<SpeechRecognitionEvent, Error> {
        teardown(cancelTask: true, finishStream: true)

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

        return AsyncThrowingStream { streamContinuation in
            self.lock.lock()
            self.continuation = streamContinuation
            self.hasRetriedCloudFallback = false
            self.activeLocaleIdentifier = recognizer.locale.identifier
            self.lock.unlock()

            streamContinuation.onTermination = { [weak self] _ in
                self?.teardown(cancelTask: true, finishStream: false)
            }

            do {
                try self.startEngineAndTask(
                    recognizer: recognizer,
                    preferOnDevice: recognizer.supportsOnDeviceRecognition
                )
            } catch {
                self.teardown(cancelTask: true, finishStream: false)
                streamContinuation.finish(throwing: error)
            }
        }
    }

    public func stopRecognition() async {
        endAudioInputSynchronously()

        // Allow SFSpeechRecognizer a brief window to flush final transcription before tearing down.
        try? await Task.sleep(nanoseconds: 140_000_000)
        teardown(cancelTask: false, finishStream: true)
    }

    private func endAudioInputSynchronously() {
        let (engine, request) = lock.withLock {
            (audioEngine, recognitionRequest)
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
        teardown(cancelTask: true, finishStream: true)
    }

    // MARK: - Internal Audio Pipeline

    private func startEngineAndTask(
        recognizer: SFSpeechRecognizer,
        preferOnDevice: Bool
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

        lock.lock()
        self.audioEngine = engine
        self.recognitionRequest = request
        self.sessionActive = true
        let streamCont = self.continuation
        lock.unlock()

        inputNode.removeTap(onBus: 0)
        inputNode.installTap(onBus: 0, bufferSize: 1024, format: format) { [weak request] buffer, _ in
            request?.append(buffer)
            let level = Self.normalizedAudioLevel(from: buffer)
            streamCont?.yield(.audioLevel(level))
        }

        engine.prepare()
        try engine.start()

        let task = recognizer.recognitionTask(with: request) { [weak self] result, error in
            guard let self else { return }
            if let result {
                let text = result.bestTranscription.formattedString
                self.lock.lock()
                let cont = self.continuation
                self.lock.unlock()
                if result.isFinal {
                    cont?.yield(.finalTranscript(text))
                    self.teardown(cancelTask: false, finishStream: true)
                } else {
                    cont?.yield(.partialTranscript(text))
                }
                return
            }

            if let error {
                self.handleRecognitionError(error, wasOnDevice: preferOnDevice)
            }
        }

        lock.lock()
        self.recognitionTask = task
        lock.unlock()
    }

    private func handleRecognitionError(_ error: Error, wasOnDevice: Bool) {
        lock.lock()
        let shouldFallback = wasOnDevice && !hasRetriedCloudFallback && continuation != nil
        let localeID = activeLocaleIdentifier
        if shouldFallback {
            hasRetriedCloudFallback = true
        }
        lock.unlock()

        if shouldFallback,
           let localeID,
           let recognizer = SFSpeechRecognizer(locale: Locale(identifier: localeID)),
           recognizer.isAvailable {
            teardown(cancelTask: true, finishStream: false)
            do {
                try startEngineAndTask(recognizer: recognizer, preferOnDevice: false)
                return
            } catch {
                // Fall through to normal termination.
            }
        }

        teardown(cancelTask: false, finishStream: true)
    }

    private func teardown(cancelTask: Bool, finishStream: Bool) {
        lock.lock()
        let engine = audioEngine
        let request = recognitionRequest
        let task = recognitionTask
        let cont = continuation
        let wasActive = sessionActive

        audioEngine = nil
        recognitionRequest = nil
        recognitionTask = nil
        sessionActive = false
        if finishStream {
            continuation = nil
        }
        lock.unlock()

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

        if wasActive {
            try? AVAudioSession.sharedInstance().setActive(false, options: .notifyOthersOnDeactivation)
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
