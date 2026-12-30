import FairyCore
import UIKit
import XCTest
@testable import Fairy

@MainActor
final class BotAvatarParityTests: XCTestCase {
    func testAll14ShapesAnd11ColorsRenderNonEmptyImages() {
        XCTAssertEqual(BotAvatarShape.allCases.count, 14)
        XCTAssertEqual(BotAvatarColorID.allCases.count, 11)

        let renderer = BotAvatarMetalRenderer.shared
        for shape in BotAvatarShape.allCases {
            let params = BotAvatarRenderParams(
                shape: shape,
                color: .coral,
                mode: .light,
                dipSize: 42,
                canvasDip: 48
            )
            let image = renderer.renderOffscreenImage(params: params, displayScale: 2.0)
            XCTAssertEqual(image.size.width, 48, accuracy: 1.0)
            XCTAssertEqual(image.size.height, 48, accuracy: 1.0)
        }

        for color in BotAvatarColorID.allCases {
            let params = BotAvatarRenderParams(
                shape: .clover,
                color: color,
                mode: .dark,
                dipSize: 36,
                canvasDip: 44,
                ringState: .selected
            )
            let image = renderer.renderOffscreenImage(params: params, displayScale: 2.0)
            XCTAssertEqual(image.size.width, 44, accuracy: 1.0)
        }
    }

    func testStaticCacheHitAndMemoryWarningEviction() {
        let cache = BotAvatarStaticCache(capacity: 16)
        let first = cache.image(
            shape: .clover,
            color: .teal,
            mode: .light,
            dipSize: 42,
            canvasDip: 46,
            displayScale: 2.0
        )
        let second = cache.image(
            shape: .clover,
            color: .teal,
            mode: .light,
            dipSize: 42,
            canvasDip: 46,
            displayScale: 2.0
        )
        XCTAssertEqual(cache.count, 1)
        XCTAssertTrue(first === second, "Expected identical UIImage instance on cache hit")

        NotificationCenter.default.post(name: UIApplication.didReceiveMemoryWarningNotification, object: nil)
        let exp = expectation(description: "Cache clears on memory warning")
        DispatchQueue.main.async {
            XCTAssertEqual(cache.count, 0)
            exp.fulfill()
        }
        wait(for: [exp], timeout: 2.0)
    }

    func testReduceMotionStaticPoseRemainsZeroRotation() {
        var fsm = BotAvatarMoodFSM()
        _ = fsm.updateSignals(
            BotAvatarMoodSignals(hasPendingApprovalOrQuestion: true),
            at: 10.0
        )
        let pose = fsm.reduceMotionPose(at: 10.5)
        XCTAssertEqual(pose.yawDeg, 0, accuracy: 0.001)
        XCTAssertEqual(pose.pitchDeg, 0, accuracy: 0.001)
        XCTAssertEqual(pose.dynRollDeg, 0, accuracy: 0.001)
    }
}
