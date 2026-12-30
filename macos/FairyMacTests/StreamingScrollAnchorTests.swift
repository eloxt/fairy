import AppKit
import FairyCore
import Foundation
import XCTest
@testable import Fairy

final class StreamingScrollAnchorTests: XCTestCase {
    // MARK: - 1. 5-State Scroll Anchor Machine

    func testScrollWheelUpDetachesImmediatelyAndStreamingNeverStealsScrollbar() {
        var machine = ScrollAnchorStateMachine()
        XCTAssertEqual(machine.mode, .pinnedToBottom)
        XCTAssertTrue(machine.isPinnedToBottom)
        XCTAssertFalse(machine.shouldShowScrollToBottomButton)

        // User scrolls upward slightly -> immediate detach.
        machine.handleScrollWheelUp(distanceFromBottom: 2.0)
        XCTAssertEqual(machine.mode, .userDetached(unreadSinceDetach: 0))
        XCTAssertTrue(machine.isUserDetached)
        XCTAssertTrue(machine.shouldShowScrollToBottomButton)

        // Incoming SSE deltas / messages arrive while detached -> unread count increments, NEVER re-pins.
        machine.recordIncomingMessage(count: 1)
        machine.recordIncomingMessage(count: 2)
        XCTAssertEqual(machine.mode, .userDetached(unreadSinceDetach: 3))
        XCTAssertFalse(machine.isPinnedToBottom)

        // Live scroll ends far from bottom (> 4pt tolerance) -> stays detached.
        machine.handleDidEndLiveScroll(distanceFromBottom: 4.5)
        XCTAssertEqual(machine.mode, .userDetached(unreadSinceDetach: 3))

        // Live scroll settles within <= 4pt tolerance -> re-pins to bottom and hides button.
        machine.handleDidEndLiveScroll(distanceFromBottom: 4.0)
        XCTAssertEqual(machine.mode, .pinnedToBottom)
        XCTAssertTrue(machine.isPinnedToBottom)
        XCTAssertEqual(machine.unreadSinceDetach, 0)
        XCTAssertFalse(machine.shouldShowScrollToBottomButton)
    }

    func testBeforeSeqPrependCompensatesScrollOriginWithZeroPixelJump() {
        var machine = ScrollAnchorStateMachine(initialMode: .userDetached(unreadSinceDetach: 0))

        // Before prepending older history: anchor row "s:msg-51" is at document Y = 120,
        // current scroll origin is Y = 40 -> anchor sits 80pt below viewport top.
        machine.beginPrependingHistory(
            anchorKey: "s:msg-51",
            anchorRowMinY: 120,
            currentScrollOriginY: 40
        )
        XCTAssertEqual(machine.mode, .prependingHistory(anchorKey: "s:msg-51", anchorOffsetFromTop: 80))

        // After prepending 50 older messages totaling 2400pt above it, "s:msg-51" moves to document Y = 2520.
        let compensatedOriginY = machine.completePrependingHistory(newAnchorRowMinY: 2520, topInset: 56)
        XCTAssertEqual(compensatedOriginY, 2440, "Anchor row must remain at exact same 80pt screen offset (2520 - 80 = 2440)")
        XCTAssertEqual(machine.mode, .userDetached(unreadSinceDetach: 0))
    }

    func testWindowResizeAndComposerGrowthPreservePinnedBottomState() {
        var pinnedMachine = ScrollAnchorStateMachine(initialMode: .pinnedToBottom)
        pinnedMachine.beginResizeOrInsetTransition()
        XCTAssertEqual(pinnedMachine.mode, .settlingAfterResize(wasPinnedToBottom: true))
        XCTAssertTrue(pinnedMachine.completeResizeOrInsetTransition())
        XCTAssertEqual(pinnedMachine.mode, .pinnedToBottom)

        // Verify pinned bottom origin moves upward smoothly when bottomInset grows (Composer 36pt -> 180pt).
        let beforeOrigin = ScrollAnchorStateMachine.pinnedBottomOriginY(
            documentHeight: 2000,
            viewportHeight: 600,
            topInset: 56,
            bottomInset: 100
        )
        let afterComposerGrowOrigin = ScrollAnchorStateMachine.pinnedBottomOriginY(
            documentHeight: 2000,
            viewportHeight: 600,
            topInset: 56,
            bottomInset: 244
        )
        XCTAssertEqual(afterComposerGrowOrigin - beforeOrigin, 144)

        // Detached state must remain detached across resize/composer growth.
        var detachedMachine = ScrollAnchorStateMachine(initialMode: .userDetached(unreadSinceDetach: 2))
        detachedMachine.beginResizeOrInsetTransition()
        XCTAssertFalse(detachedMachine.completeResizeOrInsetTransition())
        XCTAssertTrue(detachedMachine.isUserDetached)
    }

    // MARK: - 2. 16ms Delta & 150ms Status Streaming Throttle

    func testStreamingThrottleBatchesAt16msAndStatusAt150ms() {
        var throttle = StreamingThrottleState(deltaInterval: 0.016, statusInterval: 0.150)

        // First delta emits immediately at t = 1.000.
        XCTAssertEqual(throttle.receiveDelta("Hel", at: 1.000), "Hel")
        // Deltas within 16ms window coalesce without emitting.
        XCTAssertNil(throttle.receiveDelta("lo ", at: 1.005))
        XCTAssertNil(throttle.receiveDelta("wor", at: 1.012))
        // Delta at >= 16ms emits entire coalesced batch.
        XCTAssertEqual(throttle.receiveDelta("ld", at: 1.017), "lo world")

        // Status throttling at 150ms.
        XCTAssertEqual(throttle.receiveStatus("Searching...", at: 2.000), "Searching...")
        XCTAssertNil(throttle.receiveStatus("Reading files...", at: 2.080))
        XCTAssertEqual(throttle.receiveStatus("Summarizing...", at: 2.160), "Summarizing...")
    }

    // MARK: - 3. IME-Safe FairyComposerTextView

    @MainActor
    func testComposerTextViewDoesNotSubmitOnReturnWhileIMEMarkedTextActive() throws {
        let textView = FairyComposerTextView()
        var submitCount = 0
        textView.onSubmitRequested = {
            submitCount += 1
        }

        let returnEvent = try XCTUnwrap(
            NSEvent.keyEvent(
                with: .keyDown,
                location: .zero,
                modifierFlags: [],
                timestamp: 0,
                windowNumber: 0,
                context: nil,
                characters: "\r",
                charactersIgnoringModifiers: "\r",
                isARepeat: false,
                keyCode: 36
            )
        )

        // 1. Simulate active CJK IME composition -> Return MUST NOT submit.
        textView.simulatedMarkedTextForTesting = true
        XCTAssertTrue(textView.hasMarkedText())
        textView.keyDown(with: returnEvent)
        XCTAssertEqual(submitCount, 0, "Return while IME marked text is active must never submit")

        // 2. End IME composition -> Shift+Return inserts newline and does NOT submit.
        textView.simulatedMarkedTextForTesting = false
        XCTAssertFalse(textView.hasMarkedText())
        let shiftReturnEvent = try XCTUnwrap(
            NSEvent.keyEvent(
                with: .keyDown,
                location: .zero,
                modifierFlags: [.shift],
                timestamp: 0,
                windowNumber: 0,
                context: nil,
                characters: "\r",
                charactersIgnoringModifiers: "\r",
                isARepeat: false,
                keyCode: 36
            )
        )
        textView.keyDown(with: shiftReturnEvent)
        XCTAssertEqual(submitCount, 0, "Shift+Return must insert newline without submitting")
        XCTAssertTrue(textView.string.contains("\n"))

        // 3. Plain Return outside IME composition -> submits cleanly.
        textView.keyDown(with: returnEvent)
        XCTAssertEqual(submitCount, 1)

        // 4. Focus ring strictly disabled (V6.3 monochrome focus ring iron law).
        XCTAssertEqual(textView.focusRingType, .none)
    }

    // MARK: - 4. Character Count 350 / 1000 Guard

    func testComposerCharacterCountGuardThresholds() {
        let below = ComposerCharacterGuard(text: String(repeating: "a", count: 349))
        XCTAssertEqual(below.status, .normal)
        XCTAssertFalse(below.shouldDisplayCounter)
        XCTAssertFalse(below.isSendBlocked)

        let atSoft = ComposerCharacterGuard(text: String(repeating: "a", count: 350))
        XCTAssertEqual(atSoft.status, .warning)
        XCTAssertTrue(atSoft.shouldDisplayCounter)
        XCTAssertFalse(atSoft.isSendBlocked)
        XCTAssertEqual(atSoft.formattedCounter, "350/1000")

        let atHard = ComposerCharacterGuard(text: String(repeating: "a", count: 1000))
        XCTAssertEqual(atHard.status, .warning)
        XCTAssertTrue(atHard.shouldDisplayCounter)
        XCTAssertFalse(atHard.isSendBlocked)

        let overHard = ComposerCharacterGuard(text: String(repeating: "a", count: 1001))
        XCTAssertEqual(overHard.status, .overLimit)
        XCTAssertTrue(overHard.shouldDisplayCounter)
        XCTAssertTrue(overHard.isSendBlocked)
        XCTAssertEqual(overHard.formattedCounter, "1001/1000")
    }
}
