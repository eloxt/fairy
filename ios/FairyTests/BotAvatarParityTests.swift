import CoreGraphics
import FairyCore
import UIKit
import XCTest
@testable import Fairy

@MainActor
final class BotAvatarParityTests: XCTestCase {
    private func nonTransparentPixelRatio(in image: UIImage) -> Double {
        guard let cg = image.cgImage else { return 0 }
        let width = cg.width
        let height = cg.height
        guard width > 0, height > 0 else { return 0 }
        let bytesPerRow = width * 4
        var buffer = [UInt8](repeating: 0, count: height * bytesPerRow)
        let colorSpace = CGColorSpaceCreateDeviceRGB()
        guard let ctx = CGContext(
            data: &buffer,
            width: width,
            height: height,
            bitsPerComponent: 8,
            bytesPerRow: bytesPerRow,
            space: colorSpace,
            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
        ) else {
            return 0
        }
        ctx.draw(cg, in: CGRect(x: 0, y: 0, width: width, height: height))
        var opaqueCount = 0
        let total = width * height
        for idx in 0..<total where buffer[idx * 4 + 3] > 16 {
            opaqueCount += 1
        }
        return Double(opaqueCount) / Double(total)
    }

    func testAll14ShapesAnd11ColorsRenderNonEmptyImagesWithVisibleGeometry() {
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
            let ratio = nonTransparentPixelRatio(in: image)
            XCTAssertGreaterThan(ratio, 0.15, "Shape \(shape.rawValue) rendered blank or unexpectedly small")
            XCTAssertLessThan(ratio, 0.95, "Shape \(shape.rawValue) should leave transparent margin around canvas")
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
            XCTAssertGreaterThan(nonTransparentPixelRatio(in: image), 0.15)
        }
    }

    func testStaticCacheHitAndMemoryWarningEviction() async {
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
        // Deterministically wait for the @MainActor observer task without DispatchQueue race (P1-13).
        for _ in 0..<20 where cache.count > 0 {
            try? await Task.sleep(nanoseconds: 10_000_000)
        }
        XCTAssertEqual(cache.count, 0)
    }

    func testReduceMotionStaticPosesMatchFairyCoreSpec() {
        var fsm = BotAvatarMoodFSM()
        let idlePose = fsm.reduceMotionPose(at: 1.0)
        XCTAssertEqual(idlePose.yawDeg, 0, accuracy: 0.001)
        XCTAssertEqual(idlePose.pitchDeg, 0, accuracy: 0.001)
        XCTAssertEqual(idlePose.dynRollDeg, 0, accuracy: 0.001)

        // Waiting-user static pose matches FairyCore spec (`pitchDeg: 4.0`, `dynRollDeg: 9.0`, `eyeScaleW: 1.12`) (P1-13).
        _ = fsm.updateSignals(
            BotAvatarMoodSignals(hasPendingApprovalOrQuestion: true),
            at: 10.0
        )
        let waitingPose = fsm.reduceMotionPose(at: 10.5)
        XCTAssertEqual(waitingPose.yawDeg, 0, accuracy: 0.001)
        XCTAssertEqual(waitingPose.pitchDeg, 4.0, accuracy: 0.001)
        XCTAssertEqual(waitingPose.dynRollDeg, 9.0, accuracy: 0.001)
        XCTAssertEqual(waitingPose.eyeScaleW, 1.12, accuracy: 0.001)
        XCTAssertEqual(waitingPose.eyeScaleH, 1.02, accuracy: 0.001)
    }

    func testR2_P1_2_NonHeroSlotUnmountsEvenWhenGlobalGyroIsRunning() async {
        // Simulate global gyroscope running (e.g. a Hero avatar elsewhere is subscribed).
        let listDriver = BotAvatarLiveDriver(isGyroRunningProvider: { true })
        listDriver.configure(
            slot: .interactiveList(radius: 40),
            signals: BotAvatarMoodSignals(),
            reduceMotion: false
        )
        XCTAssertFalse(listDriver.isLiveActive, "Resting interactiveList slot starts static even if global gyro runs")

        // Touch activates live Metal, ending touch lets motion decay back to settled.
        listDriver.updateTouch(x: 0.6, y: -0.3)
        XCTAssertTrue(listDriver.isLiveActive)
        listDriver.endTouch()

        // Step frames until motion settles (~0.6s of simulated dt steps) while global gyro remains active.
        for _ in 0..<80 {
            try? await Task.sleep(nanoseconds: 12_000_000)
            _ = listDriver.stepRenderParams(
                shape: .clover,
                color: .teal,
                mode: .light,
                dipSize: 42,
                canvasDip: 48,
                ringState: .none
            )
            if listDriver.shouldTeardownLiveMetal(nextMood: .idle) {
                break
            }
        }
        XCTAssertTrue(
            listDriver.shouldTeardownLiveMetal(nextMood: .idle),
            "Non-hero `.interactiveList` slot must enter teardown once settled & idle regardless of global gyro"
        )
        // Drain the queued main-queue `recomputeLiveState()` dispatch.
        try? await Task.sleep(nanoseconds: 20_000_000)
        XCTAssertFalse(listDriver.isLiveActive, "Non-hero slot must unmount MTKView once settled")

        // Contrast: `.hero` slot MUST stay live while gyroscope is running.
        let heroDriver = BotAvatarLiveDriver(isGyroRunningProvider: { true })
        heroDriver.configure(
            slot: .hero(radius: 64),
            signals: BotAvatarMoodSignals(),
            reduceMotion: false
        )
        XCTAssertTrue(heroDriver.isLiveActive)
        XCTAssertFalse(
            heroDriver.shouldTeardownLiveMetal(nextMood: .idle),
            "Hero slot must remain mounted while gyroscope is running"
        )
    }
}
