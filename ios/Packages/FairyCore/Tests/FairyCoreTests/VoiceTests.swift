import Foundation
import Testing
@testable import FairyCore

@Suite("Voice Module Tests")
struct VoiceTests {
    private let cancelRect = VoiceRect(x: 20, y: 100, width: 64, height: 64)
    private let editRect = VoiceRect(x: 280, y: 100, width: 64, height: 64)

    @Test("AimCoyote expands hit targets by 8pt slop and holds secondary zone within 120ms boundary")
    func aimCoyoteBoundaryAndSlop() {
        var coyote = AimCoyote()

        // Point 6pt outside cancelRect.minX (inside 8pt slop) -> hits .cancel
        let slopPoint = VoicePoint(x: 14, y: 130)
        #expect(coyote.evaluate(point: slopPoint, cancelRect: cancelRect, editTextRect: editRect, at: 1.000) == .cancel)

        // Finger slips far outside cancelRect; within <= 120ms -> still .cancel (coyote time!)
        let neutralPoint = VoicePoint(x: 180, y: 200)
        #expect(coyote.evaluate(point: neutralPoint, cancelRect: cancelRect, editTextRect: editRect, at: 1.119) == .cancel)
        #expect(coyote.evaluate(point: neutralPoint, cancelRect: cancelRect, editTextRect: editRect, at: 1.120) == .cancel)

        // At 121ms outside -> coyote window expired -> returns .send
        #expect(coyote.evaluate(point: neutralPoint, cancelRect: cancelRect, editTextRect: editRect, at: 1.121) == .send)
    }

    @Test("HoldToTalkStateMachine enforces 0.12s press, 0.40s minimum hold, empty discard, and 3-way release")
    func holdToTalkLifecycleAndThreeWayRelease() {
        var sm = HoldToTalkStateMachine()

        // 1. Release before 0.12s arming threshold -> discardTooShort
        sm.touchDown(at: 0.0)
        #expect(sm.evaluatePressThreshold(at: 0.08) == .none)
        #expect(sm.touchUp(at: VoicePoint(x: 180, y: 300), cancelRect: cancelRect, editTextRect: editRect, timestamp: 0.10) == .discardTooShort)
        #expect(sm.phase == .idle)

        // 2. Armed (>= 0.12s) but released at 0.35s (< 0.40s) -> discardTooShort
        sm.touchDown(at: 1.0)
        #expect(sm.evaluatePressThreshold(at: 1.12) == .recordingStarted)
        sm.updateTranscript("测试")
        #expect(sm.touchUp(at: VoicePoint(x: 180, y: 300), cancelRect: cancelRect, editTextRect: editRect, timestamp: 1.35) == .discardTooShort)

        // 3. Held >= 0.40s but blank transcript -> discardEmpty
        sm.touchDown(at: 2.0)
        #expect(sm.evaluatePressThreshold(at: 2.15) == .recordingStarted)
        sm.updateTranscript("   \n  ")
        #expect(sm.touchUp(at: VoicePoint(x: 180, y: 300), cancelRect: cancelRect, editTextRect: editRect, timestamp: 2.60) == .discardEmpty)

        // 4. Held >= 0.40s in send zone -> .send
        sm.touchDown(at: 3.0)
        _ = sm.evaluatePressThreshold(at: 3.12)
        sm.updateTranscript(" 帮我总结今天的工作 ")
        #expect(sm.touchUp(at: VoicePoint(x: 180, y: 300), cancelRect: cancelRect, editTextRect: editRect, timestamp: 3.80) == .send(transcript: "帮我总结今天的工作"))

        // 5. Slide into editText zone + release within 100ms coyote slip -> .editText
        sm.touchDown(at: 4.0)
        _ = sm.evaluatePressThreshold(at: 4.12)
        sm.updateTranscript("草稿内容")
        #expect(sm.touchMoved(to: VoicePoint(x: 300, y: 120), cancelRect: cancelRect, editTextRect: editRect, at: 4.50) == .editText)
        #expect(sm.touchUp(at: VoicePoint(x: 200, y: 200), cancelRect: cancelRect, editTextRect: editRect, timestamp: 4.59) == .editText(transcript: "草稿内容"))

        // 6. Slide into cancel zone -> .cancel even if duration < 0.40s
        sm.touchDown(at: 5.0)
        _ = sm.evaluatePressThreshold(at: 5.12)
        sm.updateTranscript("要取消的语音")
        #expect(sm.touchMoved(to: VoicePoint(x: 40, y: 120), cancelRect: cancelRect, editTextRect: editRect, at: 5.20) == .cancel)
        #expect(sm.touchUp(at: VoicePoint(x: 40, y: 120), cancelRect: cancelRect, editTextRect: editRect, timestamp: 5.25) == .cancel)
    }

    @Test("HoldToTalkStateMachine resets cleanly on interruption and supports VoiceOver single-tap toggle")
    func interruptionAndVoiceOverToggle() {
        var sm = HoldToTalkStateMachine()

        // Interruption while recording
        sm.touchDown(at: 0.0)
        _ = sm.evaluatePressThreshold(at: 0.15)
        #expect(sm.onInterrupted() == .interrupted)
        #expect(sm.phase == .idle)
        #expect(sm.onInterrupted() == .none)

        // VoiceOver toggle: tap 1 starts, tap 2 sends
        #expect(sm.toggleVoiceOverRecording(at: 10.0) == .recordingStarted)
        #expect(sm.phase.isRecording == true)
        sm.updateTranscript("无障碍语音输入")
        #expect(sm.toggleVoiceOverRecording(at: 12.0) == .send(transcript: "无障碍语音输入"))
        #expect(sm.phase == .idle)
    }

    @Test("VoiceLevelMeter applies exact 4-bar weights [0.55, 1.0, 0.8, 0.4]")
    func voiceLevelMeterWeights() {
        #expect(VoiceLevelMeter.barWeights == [0.55, 1.0, 0.8, 0.4])

        let full = VoiceLevelMeter.barRatios(forLevel: 1.0, minHeightRatio: 0.0)
        #expect(full == [0.55, 1.0, 0.8, 0.4])

        let silent = VoiceLevelMeter.barRatios(forLevel: 0.0, minHeightRatio: 0.15)
        #expect(silent == [0.15, 0.15, 0.15, 0.15])

        var meter = VoiceLevelMeter(minHeightRatio: 0.15, smoothingAlpha: 0.5)
        let bars = meter.update(rawLevel: 1.0)
        #expect(bars.count == 4)
        #expect(bars[1] > bars[2] && bars[2] > bars[0] && bars[0] > bars[3])
    }

    @Test("P2-1: HoldToTalkStateMachine exact 0.12s / 0.40s boundaries tolerate IEEE-754 rounding (e.g. 1.4 - 1.0)")
    func p21FloatingPointBoundaryEpsilon() {
        var sm = HoldToTalkStateMachine()

        // 1.4 - 1.0 == 0.3999999999999999 in binary64, must NOT be discarded as too short!
        sm.touchDown(at: 1.0)
        #expect(sm.evaluatePressThreshold(at: 1.12) == .recordingStarted)
        sm.updateTranscript("精准边界")
        #expect(
            sm.touchUp(
                at: VoicePoint(x: 180, y: 300),
                cancelRect: cancelRect,
                editTextRect: editRect,
                timestamp: 1.4
            ) == .send(transcript: "精准边界")
        )

        // 1.7 - 1.3 == 0.3999999999999999 in binary64
        sm.touchDown(at: 1.3)
        #expect(sm.evaluatePressThreshold(at: 1.42) == .recordingStarted)
        sm.updateTranscript("边界二")
        #expect(
            sm.touchUp(
                at: VoicePoint(x: 180, y: 300),
                cancelRect: cancelRect,
                editTextRect: editRect,
                timestamp: 1.7
            ) == .send(transcript: "边界二")
        )
    }
}
