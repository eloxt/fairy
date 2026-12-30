import AppKit
import CoreGraphics
import FairyCore
import Foundation
import XCTest
@testable import Fairy

final class AvatarRendererTests: XCTestCase {
    func testBotAvatarGPUUniformsMemoryLayoutMatchesMetalShaderByteForByte() {
        XCTAssertEqual(MemoryLayout<BotAvatarGPUUniforms>.size, 160)
        XCTAssertEqual(MemoryLayout<BotAvatarGPUUniforms>.stride, 160)
        XCTAssertEqual(MemoryLayout<BotAvatarGPUUniforms>.alignment, 16)

        XCTAssertEqual(MemoryLayout<BotAvatarGPUUniforms>.offset(of: \.shape), 0)
        XCTAssertEqual(MemoryLayout<BotAvatarGPUUniforms>.offset(of: \.restRoll), 4)
        XCTAssertEqual(MemoryLayout<BotAvatarGPUUniforms>.offset(of: \.rectSize), 8)
        XCTAssertEqual(MemoryLayout<BotAvatarGPUUniforms>.offset(of: \.pixelScale), 16)
        XCTAssertEqual(MemoryLayout<BotAvatarGPUUniforms>.offset(of: \.eyeShear), 20)
        XCTAssertEqual(MemoryLayout<BotAvatarGPUUniforms>.offset(of: \.pad1), 24)
        XCTAssertEqual(MemoryLayout<BotAvatarGPUUniforms>.offset(of: \.pad2), 28)
        XCTAssertEqual(MemoryLayout<BotAvatarGPUUniforms>.offset(of: \.bodyPose), 32)
        XCTAssertEqual(MemoryLayout<BotAvatarGPUUniforms>.offset(of: \.bodyXform), 48)
        XCTAssertEqual(MemoryLayout<BotAvatarGPUUniforms>.offset(of: \.eyeAnchor), 64)
        XCTAssertEqual(MemoryLayout<BotAvatarGPUUniforms>.offset(of: \.eyeParams), 80)
        XCTAssertEqual(MemoryLayout<BotAvatarGPUUniforms>.offset(of: \.ringParams), 96)
        XCTAssertEqual(MemoryLayout<BotAvatarGPUUniforms>.offset(of: \.frontCol), 112)
        XCTAssertEqual(MemoryLayout<BotAvatarGPUUniforms>.offset(of: \.eyeCol), 128)
        XCTAssertEqual(MemoryLayout<BotAvatarGPUUniforms>.offset(of: \.ringCol), 144)
    }

    func testOffscreenRenderingProducesValidNonEmptyImagesForAll14ShapesBy11Colors() async {
        let renderer = BotAvatarMacMetalRenderer.shared
        await renderer.waitForShaderReady()

        if renderer.device != nil {
            XCTAssertTrue(renderer.isMetalAvailable, "Expected Metal pipeline to be available when MTLDevice exists")
        }

        XCTAssertEqual(BotAvatarShape.allCases.count, 14)
        XCTAssertEqual(BotAvatarColorID.allCases.count, 11)

        for shape in BotAvatarShape.allCases {
            for color in BotAvatarColorID.allCases {
                let params = BotAvatarRenderParams(
                    shape: shape,
                    color: color,
                    mode: .light,
                    dipSize: 44,
                    canvasDip: 44,
                    pose: BotAvatarPose.staticPose(for: .idle, restPose: .lookUpRight),
                    ringState: .none
                )
                let cgImage = renderer.renderOffscreenCGImage(params: params, displayScale: 2.0)
                XCTAssertEqual(cgImage.width, 88, "Unexpected width for \(shape.rawValue)/\(color.rawValue)")
                XCTAssertEqual(cgImage.height, 88, "Unexpected height for \(shape.rawValue)/\(color.rawValue)")
                XCTAssertTrue(
                    Self.hasVisiblePixels(cgImage),
                    "Rendered CGImage was completely transparent for \(shape.rawValue)/\(color.rawValue)"
                )

                let nsImage = renderer.renderOffscreenNSImage(params: params, displayScale: 2.0)
                XCTAssertEqual(nsImage.size.width, 44, accuracy: 0.01)
                XCTAssertEqual(nsImage.size.height, 44, accuracy: 0.01)
            }
        }
    }

    func testCoreGraphicsFallbackRendersValidImage() {
        let params = BotAvatarRenderParams(
            shape: .clover,
            color: .sky,
            mode: .dark,
            dipSize: 64,
            canvasDip: 64,
            pose: BotAvatarPose.staticPose(for: .idle, restPose: .center),
            ringState: .selected
        )
        let fallback = BotAvatarMacMetalRenderer.shared.renderCoreGraphicsFallbackCGImage(
            params: params,
            pixelSize: 128,
            scale: 2.0
        )
        XCTAssertEqual(fallback.width, 128)
        XCTAssertEqual(fallback.height, 128)
        XCTAssertTrue(Self.hasVisiblePixels(fallback))
    }

    @MainActor
    func testStaticCacheLRUAndClearAll() {
        let cache = BotAvatarMacStaticCache(capacity: 2, observeMemoryPressure: false)
        _ = cache.image(shape: .clover, color: .graphite, mode: .light, dipSize: 44, displayScale: 2.0, restPose: .lookUpRight)
        _ = cache.image(shape: .clover, color: .graphite, mode: .light, dipSize: 44, displayScale: 2.0, restPose: .lookUpRight)
        XCTAssertEqual(cache.missCount, 1)
        XCTAssertEqual(cache.hitCount, 1)
        XCTAssertEqual(cache.count, 1)

        _ = cache.image(shape: .heart, color: .coral, mode: .light, dipSize: 44, displayScale: 2.0, restPose: .lookUpRight)
        _ = cache.image(shape: .star, color: .amber, mode: .dark, dipSize: 44, displayScale: 2.0, restPose: .center)
        XCTAssertEqual(cache.count, 2, "LRU capacity must be strictly bounded")

        cache.clearAll()
        XCTAssertEqual(cache.count, 0)
    }

    func testPlaybackStateMachineZeroIdleHoverActivateAndSettleTeardown() {
        var sm = BotAvatarPlaybackStateMachine(
            restPose: .lookUpRight,
            interactiveHover: true,
            mood: .idle,
            reduceMotion: false,
            now: 0
        )

        // 1. Resting idle: zero MTKView mounted (0% idle CPU/GPU).
        XCTAssertEqual(sm.playbackMode, .staticIdle)
        XCTAssertFalse(sm.shouldMountMTKView)
        XCTAssertTrue(sm.motionController.isSettled)

        // 2. Mouse enter + move: mounts live MTKView and drives motion toward pointer.
        sm.handleMouseEntered(normalizedX: -0.8, normalizedY: 0.7)
        XCTAssertEqual(sm.playbackMode, .liveActive)
        XCTAssertTrue(sm.shouldMountMTKView)

        var now: TimeInterval = 0
        for _ in 0..<10 {
            now += 1.0 / 60.0
            _ = sm.step(
                dt: 1.0 / 60.0,
                now: now,
                shape: .clover,
                color: .graphite,
                mode: .light,
                dipSize: 44,
                canvasDip: 44,
                ringState: .none
            )
        }
        XCTAssertTrue(sm.shouldMountMTKView, "Must remain live while cursor is hovering")
        XCTAssertLessThan(sm.motionController.gazeX, 0, "Gaze should follow negative X pointer")

        // 3. Mouse exit: triggers return spring and tears down MTKView once residual < 0.002.
        sm.handleMouseExited()
        XCTAssertTrue(sm.shouldMountMTKView, "Should animate smooth return before unmounting")

        var settledFrameCount = 0
        for _ in 0..<240 {
            now += 1.0 / 60.0
            _ = sm.step(
                dt: 1.0 / 60.0,
                now: now,
                shape: .clover,
                color: .graphite,
                mode: .light,
                dipSize: 44,
                canvasDip: 44,
                ringState: .none
            )
            settledFrameCount += 1
            if !sm.shouldMountMTKView {
                break
            }
        }

        XCTAssertFalse(sm.shouldMountMTKView, "MTKView must unmount after settling back to restPose")
        XCTAssertEqual(sm.playbackMode, .staticIdle)
        XCTAssertTrue(sm.motionController.isSettled)
        XCTAssertLessThan(settledFrameCount, 240)
        XCTAssertEqual(sm.motionController.gazeX, BotAvatarRestPose.lookUpRight.gazeX, accuracy: 0.002)
        XCTAssertEqual(sm.motionController.gazeY, BotAvatarRestPose.lookUpRight.gazeY, accuracy: 0.002)
    }

    func testPlaybackStateMachineNonIdleMoodAndReduceMotionGuard() {
        var sm = BotAvatarPlaybackStateMachine(
            restPose: .center,
            interactiveHover: false,
            mood: .idle,
            reduceMotion: false,
            now: 0
        )
        XCTAssertFalse(sm.shouldMountMTKView)

        sm.configure(restPose: .center, interactiveHover: false, mood: .thinking, reduceMotion: false, now: 1.0)
        XCTAssertTrue(sm.shouldMountMTKView, "Non-idle mood must mount MTKView")

        sm.configure(restPose: .center, interactiveHover: false, mood: .thinking, reduceMotion: true, now: 1.1)
        XCTAssertFalse(sm.shouldMountMTKView, "ReduceMotion must keep static rendering without MTKView")
    }

    private static func hasVisiblePixels(_ image: CGImage) -> Bool {
        let width = image.width
        let height = image.height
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
            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue | CGBitmapInfo.byteOrder32Big.rawValue
        ) else {
            return false
        }
        ctx.draw(image, in: CGRect(x: 0, y: 0, width: width, height: height))
        for idx in stride(from: 3, to: buffer.count, by: 4) where buffer[idx] > 10 {
            return true
        }
        return false
    }
}
