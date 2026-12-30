import FairyCore
import UIKit
import XCTest
@testable import Fairy

@MainActor
final class ProseLayoutAndChatTests: XCTestCase {
    func testTextKit2ProseLayoutCacheReusesFinalizedPrefixLeavesDuringStreaming() {
        let cache = ProseLayoutCache(capacity: 64)
        cache.resetStats()

        var state = IncrementalMarkdownState()
        let font = UIFont.systemFont(ofSize: 15.5)
        let style = MarkdownInlineRenderer.Style(baseFont: font, textColor: MonochromeTokens.inkPrimaryUI)

        state.update(fullText: "# 标题\n\n第一段完整内容。\n\n第二段正在流")
        for block in state.allBlocks {
            if case .paragraph(let inlines) = block.kind {
                let key = ProseLeafCacheKey(
                    blockID: block.id,
                    contentHash: block.contentHash,
                    width: 280,
                    isDark: false,
                    baseFontSize: font.pointSize,
                    roleTag: "p"
                )
                _ = cache.entry(for: key, constrainedWidth: 280) {
                    MarkdownInlineRenderer.attributedString(from: inlines, style: style)
                }
            }
        }
        let initialMisses = cache.misses
        XCTAssertEqual(initialMisses, 2)
        XCTAssertEqual(cache.hits, 0)

        // Append streaming delta to the trailing paragraph only.
        state.update(fullText: "# 标题\n\n第一段完整内容。\n\n第二段正在流式输出更多文字")
        for block in state.allBlocks {
            if case .paragraph(let inlines) = block.kind {
                let key = ProseLeafCacheKey(
                    blockID: block.id,
                    contentHash: block.contentHash,
                    width: 280,
                    isDark: false,
                    baseFontSize: font.pointSize,
                    roleTag: "p"
                )
                _ = cache.entry(for: key, constrainedWidth: 280) {
                    MarkdownInlineRenderer.attributedString(from: inlines, style: style)
                }
            }
        }

        // First finalized paragraph must be a cache HIT, only trailing paragraph misses.
        XCTAssertEqual(cache.hits, 1)
        XCTAssertEqual(cache.misses, initialMisses + 1)
    }

    func testListHoldFreezesReorderingUntilReleased() {
        let botA = BotDTO(id: "a", userID: "u1", name: "Alpha", unreadCount: 0)
        let botB = BotDTO(id: "b", userID: "u1", name: "Beta", unreadCount: 0)
        let hold = ListHold<BotDTO>([botA, botB])

        hold.setHeld(true)
        let botBUpdated = BotDTO(id: "b", userID: "u1", name: "Beta", unreadCount: 3)
        hold.sync([botBUpdated, botA])

        // Order stays frozen [a, b], while in-place unread count updates for b.
        XCTAssertEqual(hold.displayed.map(\.id), ["a", "b"])
        XCTAssertEqual(hold.displayed[1].unreadCount, 3)

        // Releasing hold applies the deferred order [b, a].
        hold.setHeld(false)
        XCTAssertEqual(hold.displayed.map(\.id), ["b", "a"])
    }

    func testChatTimelineGroupingAndTimestampThresholds() {
        // Use a deterministic local calendar midday baseline so t0..t8m stay on the same calendar day (P1-14).
        let cal = Calendar.current
        let baseComps = DateComponents(year: 2026, month: 6, day: 15, hour: 12, minute: 0, second: 0)
        let t0 = cal.date(from: baseComps)!
        let t2m = t0.addingTimeInterval(120)     // +2 min (< 5 min gap from t0)
        let t8m = t0.addingTimeInterval(480)     // +6 min from t2m (>= 5 min gap!)

        let m1 = MessageDTO(id: "m1", botID: "b1", userID: "u1", seq: 1, role: .assistant, content: "one", runID: "r1", createdAt: t0)
        let m2 = MessageDTO(id: "m2", botID: "b1", userID: "u1", seq: 2, role: .assistant, content: "two", runID: "r1", createdAt: t2m)
        let m3 = MessageDTO(id: "m3", botID: "b1", userID: "u1", seq: 3, role: .assistant, content: "three", runID: "r1", createdAt: t8m)

        XCTAssertFalse(ChatTimelineHelper.shouldShowTimestamp(previous: m1, current: m2))
        XCTAssertTrue(ChatTimelineHelper.shouldShowTimestamp(previous: m2, current: m3))

        // Cross-day boundary: 23:59 -> next day 00:01 (2 min gap) MUST show timestamp (P1-14).
        let lateNight = cal.date(from: DateComponents(year: 2026, month: 6, day: 15, hour: 23, minute: 59, second: 0))!
        let nextDay = lateNight.addingTimeInterval(120)
        let mNight = MessageDTO(id: "mn1", botID: "b1", userID: "u1", seq: 4, role: .user, content: "night", createdAt: lateNight)
        let mMorning = MessageDTO(id: "mn2", botID: "b1", userID: "u1", seq: 5, role: .user, content: "morning", createdAt: nextDay)
        XCTAssertTrue(ChatTimelineHelper.shouldShowTimestamp(previous: mNight, current: mMorning))

        let keyed = RowKeys.keyed([m1, m2, m3])
        XCTAssertEqual(ChatTimelineHelper.assistantGroupPosition(messages: keyed, at: 0), .first)
        XCTAssertEqual(ChatTimelineHelper.assistantGroupPosition(messages: keyed, at: 1), .middle)
        XCTAssertEqual(ChatTimelineHelper.assistantGroupPosition(messages: keyed, at: 2), .last)
    }

    func testQuestionDraftStorePersistsSelections() {
        let store = QuestionDraftStore()
        let q = QuestionDTO(
            id: "q-card-1",
            botID: "b1",
            messageID: "m1",
            questions: [
                ToolQuestionItemDTO(
                    id: "item-1",
                    prompt: "选择环境",
                    multiSelect: true,
                    options: [
                        ToolQuestionOptionDTO(id: "opt-a", label: "Staging"),
                        ToolQuestionOptionDTO(id: "opt-b", label: "Prod"),
                    ]
                ),
            ],
            status: .pending
        )

        XCTAssertFalse(store.canSubmit(question: q))
        store.toggleOption(cardID: q.id, itemID: "item-1", optionID: "opt-a", multiSelect: true)
        store.toggleOption(cardID: q.id, itemID: "item-1", optionID: "opt-b", multiSelect: true)
        store.setOtherText(cardID: q.id, itemID: "item-1", text: "优先灰度")

        XCTAssertTrue(store.canSubmit(question: q))
        let answers = store.buildAnswers(for: q)
        XCTAssertEqual(answers.count, 1)
        XCTAssertEqual(answers[0].selectedOptionIDs, ["opt-a", "opt-b"])
        XCTAssertEqual(answers[0].otherText, "优先灰度")
    }
}
