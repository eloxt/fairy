import FairyCore
import Foundation
import XCTest
@testable import Fairy

private final class MockSpeechProvider: SpeechRecognitionProvider, @unchecked Sendable {
    private let lock = NSLock()
    private var sessionToken: UInt64 = 0
    private var continuation: AsyncThrowingStream<SpeechRecognitionEvent, Error>.Continuation?
    private(set) var startCount = 0
    private(set) var stopCount = 0
    private(set) var cancelCount = 0
    var delayedFinalOnStop: (delayNanoseconds: UInt64, text: String)?

    func startRecognition(localeIdentifier: String?) async throws -> AsyncThrowingStream<SpeechRecognitionEvent, Error> {
        let token = lock.withLock { () -> UInt64 in
            startCount += 1
            sessionToken &+= 1
            let prev = continuation
            continuation = nil
            prev?.finish()
            return sessionToken
        }
        return AsyncThrowingStream { cont in
            self.lock.withLock {
                if self.sessionToken == token {
                    self.continuation = cont
                } else {
                    cont.finish()
                }
            }
        }
    }

    var hasActiveStream: Bool {
        lock.withLock { continuation != nil }
    }

    func emit(_ event: SpeechRecognitionEvent) {
        let cont = lock.withLock { continuation }
        cont?.yield(event)
    }

    func stopRecognition() async {
        let (token, delayed) = lock.withLock { () -> (UInt64, (UInt64, String)?) in
            stopCount += 1
            return (sessionToken, delayedFinalOnStop)
        }
        if let (delayNs, finalText) = delayed {
            try? await Task.sleep(nanoseconds: delayNs)
            let cont = lock.withLock { () -> AsyncThrowingStream<SpeechRecognitionEvent, Error>.Continuation? in
                guard sessionToken == token else { return nil }
                let c = continuation
                continuation = nil
                return c
            }
            cont?.yield(.finalTranscript(finalText))
            cont?.finish()
            return
        }
        let cont = lock.withLock { () -> AsyncThrowingStream<SpeechRecognitionEvent, Error>.Continuation? in
            guard sessionToken == token else { return nil }
            let c = continuation
            continuation = nil
            return c
        }
        cont?.finish()
    }

    func cancelRecognition() async {
        let cont = lock.withLock {
            cancelCount += 1
            let c = continuation
            continuation = nil
            return c
        }
        cont?.finish()
    }
}

private final class MockVoicePermissionAuthorizer: VoicePermissionAuthorizing, @unchecked Sendable {
    private let lock = NSLock()
    private var snapshot: VoicePermissionSnapshot
    private let micResult: Bool
    private let speechResult: Bool
    private(set) var requestOrder: [String] = []

    init(
        snapshot: VoicePermissionSnapshot,
        micResult: Bool = true,
        speechResult: Bool = true
    ) {
        self.snapshot = snapshot
        self.micResult = micResult
        self.speechResult = speechResult
    }

    func currentSnapshot() -> VoicePermissionSnapshot {
        lock.lock()
        defer { lock.unlock() }
        return snapshot
    }

    func requestMicrophonePermission() async -> Bool {
        // Simulate TCC background queue delivery (INV-8 / PM-280).
        await withCheckedContinuation { continuation in
            DispatchQueue.global(qos: .userInitiated).async {
                self.lock.lock()
                self.requestOrder.append("mic")
                self.snapshot = VoicePermissionSnapshot(
                    microphone: self.micResult ? .granted : .denied,
                    speech: self.snapshot.speech
                )
                let result = self.micResult
                self.lock.unlock()
                continuation.resume(returning: result)
            }
        }
    }

    func requestSpeechPermission() async -> Bool {
        await withCheckedContinuation { continuation in
            DispatchQueue.global(qos: .userInitiated).async {
                self.lock.lock()
                self.requestOrder.append("speech")
                self.snapshot = VoicePermissionSnapshot(
                    microphone: self.snapshot.microphone,
                    speech: self.speechResult ? .granted : .denied
                )
                let result = self.speechResult
                self.lock.unlock()
                continuation.resume(returning: result)
            }
        }
    }
}

private final class MutableClock: @unchecked Sendable {
    private let lock = NSLock()
    private var current: TimeInterval

    init(_ start: TimeInterval = 100.0) {
        self.current = start
    }

    func now() -> TimeInterval {
        lock.lock()
        defer { lock.unlock() }
        return current
    }

    func advance(by delta: TimeInterval) {
        lock.lock()
        current += delta
        lock.unlock()
    }
}

@MainActor
final class HoldToTalkTests: XCTestCase {
    func testAimCoyote120msDriftProtectionAnd8ptTargetSlop() {
        var coyote = AimCoyote(coyoteDuration: 0.120, targetSlop: 8.0)
        let cancelRect = VoiceRect(x: 40, y: 500, width: 64, height: 64)
        let editRect = VoiceRect(x: 280, y: 500, width: 64, height: 64)

        // Within 8pt slop of cancel target
        let slopZone = coyote.evaluate(
            point: VoicePoint(x: 34, y: 530),
            cancelRect: cancelRect,
            editTextRect: editRect,
            at: 10.00
        )
        XCTAssertEqual(slopZone, .cancel)

        // Drift outside cancel rect within 100ms (< 120ms): stays locked to .cancel
        let driftedWithinCoyote = coyote.evaluate(
            point: VoicePoint(x: 180, y: 650),
            cancelRect: cancelRect,
            editTextRect: editRect,
            at: 10.10
        )
        XCTAssertEqual(driftedWithinCoyote, .cancel)

        // Beyond 120ms (130ms): releases back to .send
        let afterCoyote = coyote.evaluate(
            point: VoicePoint(x: 180, y: 650),
            cancelRect: cancelRect,
            editTextRect: editRect,
            at: 10.13
        )
        XCTAssertEqual(afterCoyote, .send)
    }

    func testThreeWayReleaseSendCancelAndEditTextWithCoyoteProtection() async {
        let clock = MutableClock(100.0)
        let speech = MockSpeechProvider()
        let perms = MockVoicePermissionAuthorizer(
            snapshot: VoicePermissionSnapshot(microphone: .granted, speech: .granted)
        )
        let controller = HoldToTalkController(
            speechProvider: speech,
            permissionAuthorizer: perms,
            nowProvider: { clock.now() }
        )
        controller.targetRegistry.cancelRect = CGRect(x: 40, y: 500, width: 64, height: 64)
        controller.targetRegistry.editTextRect = CGRect(x: 280, y: 500, width: 64, height: 64)

        var sentTexts: [String] = []
        var editedTexts: [String] = []
        controller.onCommitSend = { sentTexts.append($0) }
        controller.onCommitEditText = { editedTexts.append($0) }

        // 1) Normal release -> direct send
        controller.handleLongPressBegan()
        try? await Task.sleep(nanoseconds: 30_000_000)
        speech.emit(.partialTranscript("帮我查一下明天北京天气"))
        try? await Task.sleep(nanoseconds: 30_000_000)
        clock.advance(by: 0.70)
        controller.handleLongPressEnded(windowPoint: CGPoint(x: 195, y: 720))
        XCTAssertFalse(controller.isOverlayPresented)
        for _ in 0..<30 where sentTexts.isEmpty {
            try? await Task.sleep(nanoseconds: 10_000_000)
        }

        XCTAssertEqual(sentTexts, ["帮我查一下明天北京天气"])

        // 2) Hover edit-text target then drift off by 80ms before lift-off -> still resolves to editText
        controller.handleLongPressBegan()
        try? await Task.sleep(nanoseconds: 30_000_000)
        speech.emit(.partialTranscript("先转成文字让我修改"))
        try? await Task.sleep(nanoseconds: 30_000_000)
        clock.advance(by: 0.50)
        controller.handleLongPressChanged(windowPoint: CGPoint(x: 310, y: 530))
        XCTAssertEqual(controller.activeZone, .editText)
        clock.advance(by: 0.08)
        controller.handleLongPressEnded(windowPoint: CGPoint(x: 195, y: 720))
        for _ in 0..<30 where editedTexts.isEmpty {
            try? await Task.sleep(nanoseconds: 10_000_000)
        }

        XCTAssertEqual(editedTexts, ["先转成文字让我修改"])
        XCTAssertEqual(sentTexts.count, 1)

        // 3) Hover cancel target then release -> cancelled (not sent, not edited)
        controller.handleLongPressBegan()
        try? await Task.sleep(nanoseconds: 30_000_000)
        speech.emit(.partialTranscript("取消这段语音"))
        try? await Task.sleep(nanoseconds: 30_000_000)
        clock.advance(by: 0.60)
        controller.handleLongPressChanged(windowPoint: CGPoint(x: 70, y: 530))
        XCTAssertEqual(controller.activeZone, .cancel)
        controller.handleLongPressEnded(windowPoint: CGPoint(x: 70, y: 530))
        try? await Task.sleep(nanoseconds: 30_000_000)

        XCTAssertEqual(sentTexts.count, 1)
        XCTAssertEqual(editedTexts.count, 1)
    }

    func testShortPressUnder400msAndEmptyTranscriptShowToastAndDiscard() async {
        let clock = MutableClock(200.0)
        let speech = MockSpeechProvider()
        let perms = MockVoicePermissionAuthorizer(
            snapshot: VoicePermissionSnapshot(microphone: .granted, speech: .granted)
        )
        let controller = HoldToTalkController(
            speechProvider: speech,
            permissionAuthorizer: perms,
            nowProvider: { clock.now() }
        )

        var sentCount = 0
        controller.onCommitSend = { _ in sentCount += 1 }

        // Press held only 0.25s total (0.12s arming + 0.13s recording < 0.40s)
        controller.handleLongPressBegan()
        try? await Task.sleep(nanoseconds: 20_000_000)
        speech.emit(.partialTranscript("太短了"))
        try? await Task.sleep(nanoseconds: 20_000_000)
        clock.advance(by: 0.13)
        controller.handleLongPressEnded(windowPoint: CGPoint(x: 200, y: 700))

        let expectedTooShort = FairyL10n.string("voice.too_short", locale: FairyLanguageStore.shared.resolvedBundleCode)
        XCTAssertEqual(sentCount, 0)
        XCTAssertEqual(controller.toastMessage, expectedTooShort)

        // Held 0.80s but empty transcript
        controller.toastMessage = nil
        controller.handleLongPressBegan()
        try? await Task.sleep(nanoseconds: 20_000_000)
        clock.advance(by: 0.80)
        controller.handleLongPressEnded(windowPoint: CGPoint(x: 200, y: 700))
        for _ in 0..<30 where controller.toastMessage == nil {
            try? await Task.sleep(nanoseconds: 10_000_000)
        }

        XCTAssertEqual(sentCount, 0)
        XCTAssertEqual(controller.toastMessage, expectedTooShort)
    }

    func testVoiceOverSingleTapToggleStartAndSend() async {
        let clock = MutableClock(300.0)
        let speech = MockSpeechProvider()
        let perms = MockVoicePermissionAuthorizer(
            snapshot: VoicePermissionSnapshot(microphone: .granted, speech: .granted)
        )
        let controller = HoldToTalkController(
            speechProvider: speech,
            permissionAuthorizer: perms,
            nowProvider: { clock.now() }
        )
        var sent: [String] = []
        controller.onCommitSend = { sent.append($0) }

        controller.toggleVoiceOverDictation()
        XCTAssertTrue(controller.isVoiceOverRecording)
        XCTAssertFalse(controller.isOverlayPresented)

        try? await Task.sleep(nanoseconds: 30_000_000)
        speech.emit(.partialTranscript("无障碍单点听写测试"))
        try? await Task.sleep(nanoseconds: 30_000_000)

        controller.toggleVoiceOverDictation()
        XCTAssertFalse(controller.isVoiceOverRecording)
        for _ in 0..<30 where sent.isEmpty {
            try? await Task.sleep(nanoseconds: 10_000_000)
        }
        XCTAssertEqual(sent, ["无障碍单点听写测试"])
    }

    func testDualPermissionSerialRequestOnBackgroundQueueResetsCleanly() async {
        let speech = MockSpeechProvider()
        let perms = MockVoicePermissionAuthorizer(
            snapshot: VoicePermissionSnapshot(microphone: .undetermined, speech: .undetermined),
            micResult: true,
            speechResult: true
        )
        let controller = HoldToTalkController(
            speechProvider: speech,
            permissionAuthorizer: perms
        )

        // First press triggers serial mic -> speech TCC request and cleanly resets without getting stuck.
        controller.handleLongPressBegan()
        for _ in 0..<40 {
            if perms.requestOrder.count == 2 { break }
            try? await Task.sleep(nanoseconds: 15_000_000)
        }

        XCTAssertEqual(perms.requestOrder, ["mic", "speech"])
        XCTAssertFalse(controller.isOverlayPresented)
        XCTAssertEqual(controller.stateMachine.phase, .idle)
        XCTAssertNil(controller.permissionDeniedMessage)
    }

    func testDeniedPermissionPresentsSettingsGuidanceMessage() async {
        let speech = MockSpeechProvider()
        let perms = MockVoicePermissionAuthorizer(
            snapshot: VoicePermissionSnapshot(microphone: .denied, speech: .granted)
        )
        let controller = HoldToTalkController(
            speechProvider: speech,
            permissionAuthorizer: perms
        )

        controller.handleLongPressBegan()
        XCTAssertFalse(controller.isOverlayPresented)
        XCTAssertEqual(
            controller.permissionDeniedMessage,
            FairyL10n.string("voice.permission.mic", locale: FairyLanguageStore.shared.resolvedBundleCode)
        )
    }

    func testVoiceLevelMeterBarWeightsMatchSpec() {
        XCTAssertEqual(VoiceLevelMeter.barWeights, [0.55, 1.0, 0.8, 0.4])
        let ratios = VoiceLevelMeter.barRatios(forLevel: 1.0, minHeightRatio: 0.15)
        XCTAssertEqual(ratios.count, 4)
        XCTAssertGreaterThan(ratios[1], ratios[2])
        XCTAssertGreaterThan(ratios[2], ratios[0])
        XCTAssertGreaterThan(ratios[0], ratios[3])
    }

    // MARK: - R2 Regression Tests (P1-1 & P1-5)

    func testR2_P1_1_LateFinalTranscriptWithin140msPreservedOnSendAndEditText() async {
        let clock = MutableClock(400.0)
        let speech = MockSpeechProvider()
        let perms = MockVoicePermissionAuthorizer(
            snapshot: VoicePermissionSnapshot(microphone: .granted, speech: .granted)
        )
        let controller = HoldToTalkController(
            speechProvider: speech,
            permissionAuthorizer: perms,
            finalTranscriptFlushWindowNanoseconds: 140_000_000,
            nowProvider: { clock.now() }
        )
        controller.targetRegistry.editTextRect = CGRect(x: 280, y: 500, width: 64, height: 64)

        var sentTexts: [String] = []
        var editedTexts: [String] = []
        controller.onCommitSend = { sentTexts.append($0) }
        controller.onCommitEditText = { editedTexts.append($0) }

        // 1) Late `.finalTranscript` arriving 75ms after lift-off on `.send`
        speech.delayedFinalOnStop = (75_000_000, "明天北京天气怎么样")
        controller.handleLongPressBegan()
        try? await Task.sleep(nanoseconds: 25_000_000)
        speech.emit(.partialTranscript("明天北京"))
        try? await Task.sleep(nanoseconds: 25_000_000)
        clock.advance(by: 0.60)
        controller.handleLongPressEnded(windowPoint: CGPoint(x: 195, y: 720))

        XCTAssertFalse(controller.isOverlayPresented, "Overlay must hide immediately on release")
        for _ in 0..<30 where sentTexts.isEmpty {
            try? await Task.sleep(nanoseconds: 10_000_000)
        }
        XCTAssertEqual(sentTexts, ["明天北京天气怎么样"], "Trailing syllables arriving 75ms after release must be preserved")

        // 2) Late `.finalTranscript` arriving 70ms after lift-off on `.editText`
        speech.delayedFinalOnStop = (70_000_000, "把这条转文字再编辑")
        controller.handleLongPressBegan()
        try? await Task.sleep(nanoseconds: 25_000_000)
        speech.emit(.partialTranscript("把这条"))
        try? await Task.sleep(nanoseconds: 25_000_000)
        clock.advance(by: 0.55)
        controller.handleLongPressChanged(windowPoint: CGPoint(x: 310, y: 530))
        controller.handleLongPressEnded(windowPoint: CGPoint(x: 310, y: 530))

        for _ in 0..<30 where editedTexts.isEmpty {
            try? await Task.sleep(nanoseconds: 10_000_000)
        }
        XCTAssertEqual(editedTexts, ["把这条转文字再编辑"])
    }

    func testR2_P1_1_RapidSecondPressWithin140msNotKilledByStaleSessionTeardown() async {
        // Part A: Direct `AppleSpeechProvider` sessionToken generation fence verification
        let appleProvider = AppleSpeechProvider()
        let token1 = appleProvider.activateSessionForTesting()
        let token2 = appleProvider.activateSessionForTesting()
        XCTAssertEqual(appleProvider.currentSessionToken, token2)
        XCTAssertTrue(appleProvider.isSessionActiveForTesting())

        // Delayed teardown from stale token1 MUST be a complete no-op for token2
        appleProvider.teardown(expectedToken: token1, cancelTask: false, finishStream: true)
        XCTAssertTrue(appleProvider.isSessionActiveForTesting(), "Stale token1 teardown must NEVER kill active token2")
        XCTAssertEqual(appleProvider.currentSessionToken, token2)

        // Current token2 teardown cleans up normally
        appleProvider.teardown(expectedToken: token2, cancelTask: false, finishStream: true)
        XCTAssertFalse(appleProvider.isSessionActiveForTesting())

        // Part B: Rapid second long-press within 140ms flush window of first press
        let clock = MutableClock(500.0)
        let speech = MockSpeechProvider()
        let perms = MockVoicePermissionAuthorizer(
            snapshot: VoicePermissionSnapshot(microphone: .granted, speech: .granted)
        )
        let controller = HoldToTalkController(
            speechProvider: speech,
            permissionAuthorizer: perms,
            finalTranscriptFlushWindowNanoseconds: 140_000_000,
            nowProvider: { clock.now() }
        )

        var sentTexts: [String] = []
        controller.onCommitSend = { sentTexts.append($0) }

        // First press with 100ms delayed stop flush
        speech.delayedFinalOnStop = (100_000_000, "第一句完整")
        controller.handleLongPressBegan()
        for _ in 0..<40 where !speech.hasActiveStream {
            try? await Task.sleep(nanoseconds: 5_000_000)
        }
        speech.emit(.partialTranscript("第一句"))
        for _ in 0..<40 where controller.partialTranscript != "第一句" {
            try? await Task.sleep(nanoseconds: 5_000_000)
        }
        clock.advance(by: 0.60)
        controller.handleLongPressEnded(windowPoint: CGPoint(x: 195, y: 720))

        // Immediately start a second press 30ms later (well inside first press's 140ms flush window)
        try? await Task.sleep(nanoseconds: 30_000_000)
        speech.delayedFinalOnStop = nil
        controller.handleLongPressBegan()
        XCTAssertTrue(controller.isOverlayPresented, "Second press must stay active")
        for _ in 0..<40 where !speech.hasActiveStream {
            try? await Task.sleep(nanoseconds: 5_000_000)
        }

        // Wait past first session's 140ms window — second session MUST NOT be torn down!
        try? await Task.sleep(nanoseconds: 150_000_000)
        XCTAssertTrue(controller.isOverlayPresented, "Delayed teardown of first session must not kill second session")
        speech.emit(.partialTranscript("第二句稳定保留"))
        for _ in 0..<40 where controller.partialTranscript != "第二句稳定保留" {
            try? await Task.sleep(nanoseconds: 5_000_000)
        }
        clock.advance(by: 0.70)
        controller.handleLongPressEnded(windowPoint: CGPoint(x: 195, y: 720))

        for _ in 0..<40 where sentTexts.count < 2 {
            try? await Task.sleep(nanoseconds: 10_000_000)
        }
        XCTAssertEqual(sentTexts.count, 2)
        XCTAssertEqual(sentTexts.last, "第二句稳定保留")
    }

    func testR2_P1_5_WillResignActiveNotificationForcesOverlayTeardownAndCancelsSpeech() async {
        let clock = MutableClock(600.0)
        let speech = MockSpeechProvider()
        let perms = MockVoicePermissionAuthorizer(
            snapshot: VoicePermissionSnapshot(microphone: .granted, speech: .granted)
        )
        let controller = HoldToTalkController(
            speechProvider: speech,
            permissionAuthorizer: perms,
            nowProvider: { clock.now() }
        )

        controller.handleLongPressBegan()
        try? await Task.sleep(nanoseconds: 25_000_000)
        XCTAssertTrue(controller.isOverlayPresented)
        XCTAssertTrue(controller.stateMachine.phase.isRecording)

        NotificationCenter.default.post(name: UIApplication.willResignActiveNotification, object: nil)
        for _ in 0..<30 where controller.isOverlayPresented || speech.cancelCount == 0 {
            try? await Task.sleep(nanoseconds: 10_000_000)
        }

        XCTAssertFalse(controller.isOverlayPresented, "willResignActive must hide overlay immediately")
        XCTAssertEqual(controller.stateMachine.phase, .idle)
        XCTAssertGreaterThanOrEqual(speech.cancelCount, 1, "willResignActive must cancel speech & deactivate audio session")
    }
}
