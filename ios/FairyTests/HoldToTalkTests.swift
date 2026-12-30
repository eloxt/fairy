import FairyCore
import Foundation
import XCTest
@testable import Fairy

private final class MockSpeechProvider: SpeechRecognitionProvider, @unchecked Sendable {
    private let lock = NSLock()
    private var continuation: AsyncThrowingStream<SpeechRecognitionEvent, Error>.Continuation?
    private(set) var startCount = 0
    private(set) var stopCount = 0
    private(set) var cancelCount = 0

    func startRecognition(localeIdentifier: String?) async throws -> AsyncThrowingStream<SpeechRecognitionEvent, Error> {
        lock.withLock { startCount += 1 }
        return AsyncThrowingStream { cont in
            self.lock.withLock {
                self.continuation = cont
            }
        }
    }

    func emit(_ event: SpeechRecognitionEvent) {
        let cont = lock.withLock { continuation }
        cont?.yield(event)
    }

    func stopRecognition() async {
        let cont = lock.withLock {
            stopCount += 1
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

        XCTAssertEqual(sentTexts, ["帮我查一下明天北京天气"])
        XCTAssertFalse(controller.isOverlayPresented)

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

        XCTAssertEqual(sentCount, 0)
        XCTAssertEqual(controller.toastMessage, "说话时间太短")

        // Held 0.80s but empty transcript
        controller.toastMessage = nil
        controller.handleLongPressBegan()
        try? await Task.sleep(nanoseconds: 20_000_000)
        clock.advance(by: 0.80)
        controller.handleLongPressEnded(windowPoint: CGPoint(x: 200, y: 700))

        XCTAssertEqual(sentCount, 0)
        XCTAssertEqual(controller.toastMessage, "说话时间太短")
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
        XCTAssertNotNil(controller.permissionDeniedMessage)
        XCTAssertTrue(controller.permissionDeniedMessage?.contains("系统设置") == true)
    }

    func testVoiceLevelMeterBarWeightsMatchSpec() {
        XCTAssertEqual(VoiceLevelMeter.barWeights, [0.55, 1.0, 0.8, 0.4])
        let ratios = VoiceLevelMeter.barRatios(forLevel: 1.0, minHeightRatio: 0.15)
        XCTAssertEqual(ratios.count, 4)
        XCTAssertGreaterThan(ratios[1], ratios[2])
        XCTAssertGreaterThan(ratios[2], ratios[0])
        XCTAssertGreaterThan(ratios[0], ratios[3])
    }
}
