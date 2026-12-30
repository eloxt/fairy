import CoreGraphics
import FairyCore
import UIKit
import XCTest
@testable import Fairy

final class DesignTokenAndLayoutTests: XCTestCase {
    func testMonochromeTokensExactHexValues() {
        XCTAssertEqual(MonochromeTokens.hexString(of: MonochromeTokens.surfaceGroupedUI, style: .light), "#F5F5F7")
        XCTAssertEqual(MonochromeTokens.hexString(of: MonochromeTokens.surfaceGroupedUI, style: .dark), "#000000")

        XCTAssertEqual(MonochromeTokens.hexString(of: MonochromeTokens.surfaceCanvasUI, style: .light), "#FFFFFF")
        XCTAssertEqual(MonochromeTokens.hexString(of: MonochromeTokens.surfaceCanvasUI, style: .dark), "#141414")

        XCTAssertEqual(MonochromeTokens.hexString(of: MonochromeTokens.inkPrimaryUI, style: .light), "#171717")
        XCTAssertEqual(MonochromeTokens.hexString(of: MonochromeTokens.inkPrimaryUI, style: .dark), "#F2F2F2")

        XCTAssertEqual(MonochromeTokens.hexString(of: MonochromeTokens.accentPrimaryUI, style: .light), "#171717")
        XCTAssertEqual(MonochromeTokens.hexString(of: MonochromeTokens.accentPrimaryUI, style: .dark), "#F2F2F2")

        // Dark mode inverted foreground MUST be #141414 (never hardcoded white).
        XCTAssertEqual(MonochromeTokens.hexString(of: MonochromeTokens.accentTextUI, style: .light), "#FFFFFF")
        XCTAssertEqual(MonochromeTokens.hexString(of: MonochromeTokens.accentTextUI, style: .dark), "#141414")

        XCTAssertEqual(MonochromeTokens.hexString(of: MonochromeTokens.semanticDangerUI, style: .light), "#DC2626")
        XCTAssertEqual(MonochromeTokens.hexString(of: MonochromeTokens.semanticDangerUI, style: .dark), "#FF6961")
        XCTAssertEqual(MonochromeTokens.hexString(of: MonochromeTokens.semanticSuccessUI, style: .light), "#169A56")
        XCTAssertEqual(MonochromeTokens.hexString(of: MonochromeTokens.semanticSuccessUI, style: .dark), "#34D399")
    }

    func testChatTopBarLayoutBudget390And430() {
        XCTAssertTrue(ChatTopBarLayoutBudget.isCompactWidth(390))
        XCTAssertFalse(ChatTopBarLayoutBudget.isCompactWidth(430))

        let width390 = ChatTopBarLayoutBudget.centerBotCapsuleMaxWidth(
            paneWidth: 390,
            leftSlotWidth: 74,
            rightSlotWidth: 44
        )
        XCTAssertEqual(width390, 184, accuracy: 0.01)

        let width430 = ChatTopBarLayoutBudget.centerBotCapsuleMaxWidth(
            paneWidth: 430,
            leftSlotWidth: 74,
            rightSlotWidth: 96
        )
        XCTAssertGreaterThanOrEqual(width430, ChatTopBarLayoutBudget.minCenterCapsuleWidth)
        XCTAssertLessThanOrEqual(width430, ChatTopBarLayoutBudget.maxCenterCapsuleWidth)
    }

    func testFlowLayoutComputeRowsHandlesZeroOneAndWrapping() {
        let empty = FairyFlowLayout.computeRows(itemSizes: [], maxWidth: 300, horizontalSpacing: 12, verticalSpacing: 6)
        XCTAssertTrue(empty.rows.isEmpty)
        XCTAssertEqual(empty.totalSize, .zero)

        let single = FairyFlowLayout.computeRows(
            itemSizes: [CGSize(width: 80, height: 20)],
            maxWidth: 300,
            horizontalSpacing: 12,
            verticalSpacing: 6
        )
        XCTAssertEqual(single.rows.count, 1)
        XCTAssertEqual(single.totalSize.height, 20, accuracy: 0.01)

        let multi = FairyFlowLayout.computeRows(
            itemSizes: [
                CGSize(width: 110, height: 20),
                CGSize(width: 110, height: 20),
                CGSize(width: 110, height: 24),
            ],
            maxWidth: 250,
            horizontalSpacing: 12,
            verticalSpacing: 6
        )
        XCTAssertEqual(multi.rows.count, 2)
        XCTAssertEqual(multi.rows[0].indices, [0, 1])
        XCTAssertEqual(multi.rows[1].indices, [2])
        XCTAssertEqual(multi.totalSize.height, 50, accuracy: 0.01)
    }

    func testSwipeReplyRubberBandTranslationBounds() {
        XCTAssertEqual(SwipeReplyMetrics.clampedLeftTranslation(20), 0)
        XCTAssertEqual(SwipeReplyMetrics.clampedLeftTranslation(-30), -30, accuracy: 0.01)
        let extreme = SwipeReplyMetrics.clampedLeftTranslation(-400)
        XCTAssertLessThanOrEqual(abs(extreme), SwipeReplyMetrics.maxTranslation)
        XCTAssertGreaterThan(abs(extreme), SwipeReplyMetrics.triggerThreshold)
    }
}
