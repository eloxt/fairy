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

    // MARK: - V2.17.2 Metal ABI, Offscreen Pixel PCA, 14x9 Anti-Clipping, Cache Isolation & Continuity

    private struct RGBAImage {
        let width: Int
        let height: Int
        let bytes: [UInt8] // RGBA premultiplied/composited 8-bit

        func pixel(x: Int, y: Int) -> (r: UInt8, g: UInt8, b: UInt8, a: UInt8) {
            let idx = (y * width + x) * 4
            return (bytes[idx], bytes[idx + 1], bytes[idx + 2], bytes[idx + 3])
        }
    }

    private func compositeOverDarkBackground(
        _ image: UIImage,
        bgR: UInt8 = 0x14,
        bgG: UInt8 = 0x14,
        bgB: UInt8 = 0x14
    ) -> RGBAImage {
        guard let cg = image.cgImage else {
            return RGBAImage(width: 0, height: 0, bytes: [])
        }
        let width = cg.width
        let height = cg.height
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
            return RGBAImage(width: 0, height: 0, bytes: [])
        }
        ctx.setFillColor(
            red: CGFloat(bgR) / 255.0,
            green: CGFloat(bgG) / 255.0,
            blue: CGFloat(bgB) / 255.0,
            alpha: 1.0
        )
        ctx.fill(CGRect(x: 0, y: 0, width: width, height: height))
        ctx.draw(cg, in: CGRect(x: 0, y: 0, width: width, height: height))
        return RGBAImage(width: width, height: height, bytes: buffer)
    }

    private func colorClose(
        _ px: (r: UInt8, g: UInt8, b: UInt8, a: UInt8),
        bg: (r: UInt8, g: UInt8, b: UInt8),
        tol: Int
    ) -> Bool {
        abs(Int(px.r) - Int(bg.r)) <= tol
            && abs(Int(px.g) - Int(bg.g)) <= tol
            && abs(Int(px.b) - Int(bg.b)) <= tol
    }

    private func diffPixelCount(_ a: RGBAImage, _ b: RGBAImage) -> Int {
        guard a.width == b.width, a.height == b.height else { return -1 }
        var diff = 0
        for y in 0..<a.height {
            for x in 0..<a.width {
                let pa = a.pixel(x: x, y: y)
                let pb = b.pixel(x: x, y: y)
                let delta = abs(Int(pa.r) - Int(pb.r))
                    + abs(Int(pa.g) - Int(pb.g))
                    + abs(Int(pa.b) - Int(pb.b))
                    + abs(Int(pa.a) - Int(pb.a))
                if delta > 12 {
                    diff += 1
                }
            }
        }
        return diff
    }

    private func computeMajorAxis(_ pts: [(Double, Double)]) -> (cx: Double, cy: Double, vx: Double, vy: Double) {
        guard !pts.isEmpty else { return (0, 0, 1, 0) }
        var cx = 0.0
        var cy = 0.0
        for p in pts {
            cx += p.0
            cy += p.1
        }
        let n = Double(pts.count)
        cx /= n
        cy /= n
        var cxx = 0.0
        var cyy = 0.0
        var cxy = 0.0
        for p in pts {
            let dx = p.0 - cx
            let dy = p.1 - cy
            cxx += dx * dx
            cyy += dy * dy
            cxy += dx * dy
        }
        let diff = cxx - cyy
        let disc = sqrt(diff * diff + 4.0 * cxy * cxy)
        let lambda1 = 0.5 * (cxx + cyy + disc)
        var vx: Double
        var vy: Double
        if abs(cxy) > 1e-9 {
            vx = cxy
            vy = lambda1 - cxx
        } else if cxx >= cyy {
            vx = 1
            vy = 0
        } else {
            vx = 0
            vy = 1
        }
        let norm = hypot(vx, vy)
        if norm > 1e-9 {
            vx /= norm
            vy /= norm
        }
        return (cx, cy, vx, vy)
    }

    private struct EyePCAStats {
        let bodyPCADeg: Double
        let pairLineDeg: Double
        let eyeLDeg: Double
        let eyeRDeg: Double
        let eyeAvgDeg: Double
        let dxNormD: Double
        let dyNormD: Double
        let bodyW: Int
        let bodyH: Int
        let eyeCount: Int
    }

    private func analyzeAvatarPCA(_ img: RGBAImage, bg: (r: UInt8, g: UInt8, b: UInt8) = (0x14, 0x14, 0x14)) -> EyePCAStats {
        let w = img.width
        let h = img.height
        var bodyPts: [(Double, Double)] = []
        bodyPts.reserveCapacity(w * h / 2)
        var isEye = [Bool](repeating: false, count: w * h)

        var minX = w
        var maxX = -1
        var minY = h
        var maxY = -1

        for y in 0..<h {
            for x in 0..<w {
                let px = img.pixel(x: x, y: y)
                if !colorClose(px, bg: bg, tol: 15) {
                    bodyPts.append((Double(x) + 0.5, Double(y) + 0.5))
                    if x < minX { minX = x }
                    if x > maxX { maxX = x }
                    if y < minY { minY = y }
                    if y > maxY { maxY = y }
                    if px.r > 220 && px.g > 220 && px.b > 220 {
                        isEye[y * w + x] = true
                    }
                }
            }
        }
        XCTAssertGreaterThanOrEqual(bodyPts.count, 200, "Too few body pixels (\(bodyPts.count))")

        var visited = [Bool](repeating: false, count: w * h)
        struct Comp {
            let pts: [(Double, Double)]
            let cx: Double
            let cy: Double
            let vx: Double
            let vy: Double
        }
        var comps: [Comp] = []
        var queue: [Int] = []
        queue.reserveCapacity(256)

        for sy in 0..<h {
            for sx in 0..<w {
                let idx = sy * w + sx
                if !isEye[idx] || visited[idx] { continue }
                visited[idx] = true
                queue.removeAll(keepingCapacity: true)
                queue.append(idx)
                var head = 0
                var pts: [(Double, Double)] = []
                while head < queue.count {
                    let cur = queue[head]
                    head += 1
                    let cyi = cur / w
                    let cxi = cur % w
                    pts.append((Double(cxi) + 0.5, Double(cyi) + 0.5))
                    for d in [(-1, 0), (1, 0), (0, -1), (0, 1)] {
                        let nx = cxi + d.0
                        let ny = cyi + d.1
                        if nx >= 0 && nx < w && ny >= 0 && ny < h {
                            let nIdx = ny * w + nx
                            if isEye[nIdx] && !visited[nIdx] {
                                visited[nIdx] = true
                                queue.append(nIdx)
                            }
                        }
                    }
                }
                if pts.count >= 12 {
                    let axis = computeMajorAxis(pts)
                    comps.append(Comp(pts: pts, cx: axis.cx, cy: axis.cy, vx: axis.vx, vy: axis.vy))
                }
            }
        }
        XCTAssertGreaterThanOrEqual(comps.count, 2, "Expected 2 eye components, got \(comps.count)")
        comps.sort { $0.pts.count > $1.pts.count }
        var eL = comps[0]
        var eR = comps[1]
        if eL.cx > eR.cx {
            swap(&eL, &eR)
        }

        let bodyAxis = computeMajorAxis(bodyPts)
        var bvx = bodyAxis.vx
        var bvy = bodyAxis.vy
        if bvx < 0 {
            bvx = -bvx
            bvy = -bvy
        }
        let bodyPCADeg = atan2(bvy, bvx) * 180.0 / .pi
        let pairLineDeg = atan2(eR.cy - eL.cy, eR.cx - eL.cx) * 180.0 / .pi

        func eyeAngle(vx: Double, vy: Double) -> Double {
            var ux = vx
            var uy = vy
            if uy < 0 {
                ux = -ux
                uy = -uy
            }
            return -atan2(ux, uy) * 180.0 / .pi
        }
        let eyeLDeg = eyeAngle(vx: eL.vx, vy: eL.vy)
        let eyeRDeg = eyeAngle(vx: eR.vx, vy: eR.vy)

        let bodyW = maxX - minX + 1
        let bodyH = maxY - minY + 1
        let D = Double(max(bodyW, bodyH))
        let bodyCX = (Double(minX) + Double(maxX) + 1.0) * 0.5
        let bodyCY = (Double(minY) + Double(maxY) + 1.0) * 0.5
        let eyeMidX = 0.5 * (eL.cx + eR.cx)
        let eyeMidY = 0.5 * (eL.cy + eR.cy)

        return EyePCAStats(
            bodyPCADeg: bodyPCADeg,
            pairLineDeg: pairLineDeg,
            eyeLDeg: eyeLDeg,
            eyeRDeg: eyeRDeg,
            eyeAvgDeg: 0.5 * (eyeLDeg + eyeRDeg),
            dxNormD: (eyeMidX - bodyCX) / D,
            dyNormD: (eyeMidY - bodyCY) / D,
            bodyW: bodyW,
            bodyH: bodyH,
            eyeCount: comps.count
        )
    }

    func testV2172_BotAvatarGPUUniformsMetalABILayout() {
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

        let wedgeUniforms = BotAvatarGPUUniforms(
            params: BotAvatarRenderParams(shape: .wedge, color: .rose, mode: .light, dipSize: 64),
            pixelScale: 2.0
        )
        XCTAssertEqual(wedgeUniforms.eyeShear, 1.55, accuracy: 0.0001)

        let tabletUniforms = BotAvatarGPUUniforms(
            params: BotAvatarRenderParams(shape: .tablet, color: .rose, mode: .light, dipSize: 64),
            pixelScale: 2.0
        )
        XCTAssertEqual(tabletUniforms.eyeShear, 1.0, accuracy: 0.0001)
    }

    func testV2172_MetalOffscreenTabletPCAGeometryAndPerspectiveShearSign() async {
        let renderer = BotAvatarMetalRenderer.shared
        await renderer.waitForShaderReady()
        XCTAssertTrue(renderer.isMetalAvailable, "Metal pipeline must compile and run for pixel-level PCA verification")

        func renderTablet(_ pose: BotAvatarPose) -> RGBAImage {
            let params = BotAvatarRenderParams(
                shape: .tablet,
                color: .rose,
                mode: .light,
                dipSize: 128,
                canvasDip: 128,
                pose: pose
            )
            let img = renderer.renderOffscreenImage(params: params, displayScale: 2.0)
            return compositeOverDarkBackground(img)
        }

        // 1. Center pose: pairLine & single-eye axis both follow RestRoll (-15°), zero perspective shear
        let centerPose = BotAvatarPose.staticPose(for: .idle, restPose: .center)
        let stCenter = analyzeAvatarPCA(renderTablet(centerPose))
        let shearCenter = stCenter.eyeAvgDeg - stCenter.pairLineDeg
        print(String(
            format: "[V2.17.2 iOS Metal PCA] tablet Center:      bodyPCA=%+.2f° pairLine=%+.2f° eyeL=%+.2f° eyeR=%+.2f° eyeAvg=%+.2f° shear=%+.2f° dx/D=%+.4f dy/D=%+.4f",
            stCenter.bodyPCADeg, stCenter.pairLineDeg, stCenter.eyeLDeg, stCenter.eyeRDeg, stCenter.eyeAvgDeg, shearCenter, stCenter.dxNormD, stCenter.dyNormD
        ))
        XCTAssertLessThanOrEqual(abs(stCenter.pairLineDeg - stCenter.bodyPCADeg), 1.0)
        XCTAssertGreaterThanOrEqual(stCenter.eyeAvgDeg, -17.0)
        XCTAssertLessThanOrEqual(stCenter.eyeAvgDeg, -13.0)
        XCTAssertLessThan(abs(shearCenter), 1.5)

        // 2. LookUpRight pose: pairLine parallel to bodyPCA (<1.0°), eyeAvg in [-29°, -24°], shear in [-13°, -9.5°],
        //    midpoint offset dx/D in [+0.12, +0.17], dy/D in [-0.17, -0.12]
        let urPose = BotAvatarPose.staticPose(for: .idle, restPose: .lookUpRight)
        let stUR = analyzeAvatarPCA(renderTablet(urPose))
        let shearUR = stUR.eyeAvgDeg - stUR.pairLineDeg
        print(String(
            format: "[V2.17.2 iOS Metal PCA] tablet LookUpRight: bodyPCA=%+.2f° pairLine=%+.2f° eyeL=%+.2f° eyeR=%+.2f° eyeAvg=%+.2f° shear=%+.2f° dx/D=%+.4f dy/D=%+.4f",
            stUR.bodyPCADeg, stUR.pairLineDeg, stUR.eyeLDeg, stUR.eyeRDeg, stUR.eyeAvgDeg, shearUR, stUR.dxNormD, stUR.dyNormD
        ))
        XCTAssertLessThanOrEqual(abs(stUR.pairLineDeg - stUR.bodyPCADeg), 1.0)
        XCTAssertGreaterThanOrEqual(stUR.eyeAvgDeg, -29.0)
        XCTAssertLessThanOrEqual(stUR.eyeAvgDeg, -24.0)
        XCTAssertGreaterThanOrEqual(shearUR, -13.0)
        XCTAssertLessThanOrEqual(shearUR, -9.5)
        XCTAssertGreaterThanOrEqual(stUR.dxNormD, 0.12)
        XCTAssertLessThanOrEqual(stUR.dxNormD, 0.17)
        XCTAssertGreaterThanOrEqual(stUR.dyNormD, -0.17)
        XCTAssertLessThanOrEqual(stUR.dyNormD, -0.12)

        // 3. LookUpLeft pose: shear MUST mirror-flip sign to positive [+9.5°, +13.0°]
        let ulPose = BotAvatarPose(
            gazeX: -BotAvatarRestPose.lookUpRight.gazeX,
            gazeY: BotAvatarRestPose.lookUpRight.gazeY,
            pitchDeg: BotAvatarRestPose.lookUpRight.pitchDeg,
            yawDeg: -BotAvatarRestPose.lookUpRight.yawDeg
        )
        let stUL = analyzeAvatarPCA(renderTablet(ulPose))
        let shearUL = stUL.eyeAvgDeg - stUL.pairLineDeg
        print(String(
            format: "[V2.17.2 iOS Metal PCA] tablet LookUpLeft:  bodyPCA=%+.2f° pairLine=%+.2f° eyeL=%+.2f° eyeR=%+.2f° eyeAvg=%+.2f° shear=%+.2f° dx/D=%+.4f dy/D=%+.4f",
            stUL.bodyPCADeg, stUL.pairLineDeg, stUL.eyeLDeg, stUL.eyeRDeg, stUL.eyeAvgDeg, shearUL, stUL.dxNormD, stUL.dyNormD
        ))
        XCTAssertGreaterThanOrEqual(shearUL, 9.5)
        XCTAssertLessThanOrEqual(shearUL, 13.0)
        XCTAssertLessThanOrEqual(abs(shearUL + shearUR), 1.5, "LookUpLeft and LookUpRight shear should be mirror symmetric")
    }

    func testV2172_All14ShapesZeroEyeClippingAcrossAll9Directions() async {
        let renderer = BotAvatarMetalRenderer.shared
        await renderer.waitForShaderReady()
        XCTAssertTrue(renderer.isMetalAvailable, "Metal pipeline must run for 14x9 anti-clipping verification")

        let bg: (r: UInt8, g: UInt8, b: UInt8) = (0x14, 0x14, 0x14)
        let dirs: [(name: String, gx: Double, gy: Double, yaw: Double, pitch: Double)] = [
            ("LookUpRight", BotAvatarRestPose.lookUpRight.gazeX, BotAvatarRestPose.lookUpRight.gazeY, BotAvatarRestPose.lookUpRight.yawDeg, BotAvatarRestPose.lookUpRight.pitchDeg),
            ("Right", 1.0, 0.0, 25.0, 0.0),
            ("Left", -1.0, 0.0, -25.0, 0.0),
            ("Up", 0.0, -1.0, 0.0, 25.0),
            ("Down", 0.0, 1.0, 0.0, -25.0),
            ("FullUpRight", 1.0, -1.0, 25.0, 25.0),
            ("FullUpLeft", -1.0, -1.0, -25.0, 25.0),
            ("FullDownRight", 1.0, 1.0, 25.0, -25.0),
            ("FullDownLeft", -1.0, 1.0, -25.0, -25.0),
        ]

        var totalChecks = 0
        for shape in BotAvatarShape.allCases {
            for dir in dirs {
                totalChecks += 1
                let pose = BotAvatarPose(gazeX: dir.gx, gazeY: dir.gy, pitchDeg: dir.pitch, yawDeg: dir.yaw)
                let params = BotAvatarRenderParams(
                    shape: shape,
                    color: .sky,
                    mode: .light,
                    dipSize: 56,
                    canvasDip: 56,
                    pose: pose
                )
                let img = compositeOverDarkBackground(
                    renderer.renderOffscreenImage(params: params, displayScale: 1.0),
                    bgR: bg.r, bgG: bg.g, bgB: bg.b
                )

                var eyePxCount = 0
                var clippedPxCount = 0
                for y in 0..<img.height {
                    for x in 0..<img.width {
                        let px = img.pixel(x: x, y: y)
                        if px.r > 220 && px.g > 220 && px.b > 220 {
                            eyePxCount += 1
                            if x <= 0 || x >= img.width - 1 || y <= 0 || y >= img.height - 1 {
                                clippedPxCount += 1
                                continue
                            }
                            var touchedBg = false
                            for dy in -1...1 where !touchedBg {
                                for dx in -1...1 {
                                    let nb = img.pixel(x: x + dx, y: y + dy)
                                    if colorClose(nb, bg: bg, tol: 15) {
                                        touchedBg = true
                                        break
                                    }
                                }
                            }
                            if touchedBg {
                                clippedPxCount += 1
                            }
                        }
                    }
                }
                XCTAssertGreaterThanOrEqual(eyePxCount, 40, "shape \(shape.rawValue) dir \(dir.name): too few eye pixels (\(eyePxCount))")
                XCTAssertEqual(clippedPxCount, 0, "shape \(shape.rawValue) dir \(dir.name): \(clippedPxCount) eye pixels touched background")
            }
        }
        XCTAssertEqual(totalChecks, 126)
    }

    func testV2172_StaticCacheRestPoseIsolationAndCapacity256() async {
        await BotAvatarMetalRenderer.shared.waitForShaderReady()
        XCTAssertEqual(BotAvatarStaticCache.maxEntries, 256)

        let cache = BotAvatarStaticCache(capacity: BotAvatarStaticCache.maxEntries)
        let imgCenter = cache.image(
            shape: .tablet,
            color: .rose,
            mode: .light,
            dipSize: 48,
            canvasDip: 48,
            displayScale: 2.0,
            mood: .idle,
            ringState: .none,
            restPose: .center
        )
        let imgUR = cache.image(
            shape: .tablet,
            color: .rose,
            mode: .light,
            dipSize: 48,
            canvasDip: 48,
            displayScale: 2.0,
            mood: .idle,
            ringState: .none,
            restPose: .lookUpRight
        )
        let imgCenter2 = cache.image(
            shape: .tablet,
            color: .rose,
            mode: .light,
            dipSize: 48,
            canvasDip: 48,
            displayScale: 2.0,
            mood: .idle,
            ringState: .none,
            restPose: .center
        )

        XCTAssertEqual(cache.count, 2, "Center and LookUpRight must occupy distinct cache entries")
        XCTAssertTrue(imgCenter === imgCenter2, "Second Center lookup must hit cache without pollution")
        XCTAssertFalse(imgCenter === imgUR, "Center and LookUpRight must never alias the same cached UIImage")
        XCTAssertEqual(cache.hitCount, 1)
        XCTAssertEqual(cache.missCount, 2)

        let diff = diffPixelCount(
            compositeOverDarkBackground(imgCenter),
            compositeOverDarkBackground(imgUR)
        )
        XCTAssertGreaterThanOrEqual(diff, 120, "Center vs LookUpRight rendered avatars must have clear visual delta (got \(diff))")
    }

    func testV2172_LiveDriverZeroJumpAndActiveMoodReturnContinuity() {
        let dt = 1.0 / 60.0
        let staticIdleUR = BotAvatarPose.staticPose(for: .idle, restPose: .lookUpRight)
        let staticWaiting = BotAvatarPose.staticPose(for: .waitingUser, restPose: .lookUpRight)

        // 1. Cold-mounted WaitingUser on LookUpRight list row starts settled at WaitingUser baseline (no frame-1 whip)
        let driver = BotAvatarLiveDriver(isGyroRunningProvider: { false })
        driver.configure(
            slot: .interactiveList(radius: 64),
            restPose: .lookUpRight,
            signals: BotAvatarMoodSignals(hasPendingApprovalOrQuestion: true),
            reduceMotion: false
        )
        XCTAssertTrue(driver.isLiveActive)
        let frame0 = driver.stepRenderParams(
            shape: .tablet, color: .rose, mode: .light, dipSize: 42, canvasDip: 46, ringState: .none, fixedDt: dt
        )
        XCTAssertEqual(frame0.yawDeg, staticWaiting.yawDeg, accuracy: 0.01)
        XCTAssertEqual(frame0.pitchDeg, staticWaiting.pitchDeg, accuracy: 0.01)
        XCTAssertEqual(frame0.dynRollDeg, staticWaiting.dynRollDeg, accuracy: 0.01)

        // Touch enter at center (0,0) -> zero whip toward +25°
        driver.updateTouch(x: 0.0, y: 0.0)
        let touchEnter = driver.stepRenderParams(
            shape: .tablet, color: .rose, mode: .light, dipSize: 42, canvasDip: 46, ringState: .none, fixedDt: dt
        )
        XCTAssertLessThanOrEqual(abs(touchEnter.yawDeg - frame0.yawDeg), 0.5)
        XCTAssertLessThanOrEqual(abs(touchEnter.pitchDeg - frame0.pitchDeg), 3.0)

        // Release touch -> smooth return back to WaitingUser baseline
        driver.updateTouch(x: 0.85, y: -0.75)
        var prev = touchEnter
        for _ in 0..<15 {
            prev = driver.stepRenderParams(
                shape: .tablet, color: .rose, mode: .light, dipSize: 42, canvasDip: 46, ringState: .none, fixedDt: dt
            )
        }
        driver.endTouch()
        for _ in 0..<45 {
            let p = driver.stepRenderParams(
                shape: .tablet, color: .rose, mode: .light, dipSize: 42, canvasDip: 46, ringState: .none, fixedDt: dt
            )
            XCTAssertLessThanOrEqual(abs(p.yawDeg - prev.yawDeg), 5.0)
            XCTAssertLessThanOrEqual(abs(p.pitchDeg - prev.pitchDeg), 5.0)
            prev = p
        }
        XCTAssertEqual(prev.yawDeg, staticWaiting.yawDeg, accuracy: 1e-3)
        XCTAssertEqual(prev.pitchDeg, staticWaiting.pitchDeg, accuracy: 1e-3)
        XCTAssertEqual(prev.dynRollDeg, staticWaiting.dynRollDeg, accuracy: 1e-3)

        // Transition WaitingUser -> Idle on LookUpRight: MUST remain live & spring smoothly over >=6 frames to LookUpRight
        driver.updateSignals(BotAvatarMoodSignals(), reduceMotion: false)
        XCTAssertTrue(driver.isLiveActive, "WaitingUser -> Idle on LookUpRight must stay live until spring settles")
        var frames = 0
        var settled = false
        for i in 0..<60 {
            let p = driver.stepRenderParams(
                shape: .tablet, color: .rose, mode: .light, dipSize: 42, canvasDip: 46, ringState: .none, fixedDt: dt
            )
            frames += 1
            if i == 0 {
                XCTAssertLessThanOrEqual(p.yawDeg, 6.0, "WaitingUser -> Idle must not hard-snap on frame 1")
            }
            XCTAssertLessThanOrEqual(abs(p.yawDeg - prev.yawDeg), 5.0)
            XCTAssertLessThanOrEqual(abs(p.pitchDeg - prev.pitchDeg), 5.0)
            prev = p
            if driver.shouldTeardownLiveMetal(nextMood: .idle) {
                settled = true
                break
            }
        }
        XCTAssertTrue(settled && frames >= 6, "Expected smooth return over >=6 frames (settled=\(settled), frames=\(frames))")
        XCTAssertEqual(prev.gazeX, staticIdleUR.gazeX, accuracy: 1e-6)
        XCTAssertEqual(prev.gazeY, staticIdleUR.gazeY, accuracy: 1e-6)
        XCTAssertEqual(prev.yawDeg, staticIdleUR.yawDeg, accuracy: 1e-6)
        XCTAssertEqual(prev.pitchDeg, staticIdleUR.pitchDeg, accuracy: 1e-6)
        XCTAssertEqual(prev.dynRollDeg, staticIdleUR.dynRollDeg, accuracy: 1e-6)
    }

    func testV2172_OptionalExportVisualVerificationGrid() async throws {
        guard let outputPath = ProcessInfo.processInfo.environment["FAIRY_EXPORT_AVATAR_VERIFY_PNG"],
              !outputPath.isEmpty else {
            return
        }
        let renderer = BotAvatarMetalRenderer.shared
        await renderer.waitForShaderReady()
        XCTAssertTrue(renderer.isMetalAvailable, "Visual verification PNG must be rendered via Metal")

        let canvasW: CGFloat = 1120
        let canvasH: CGFloat = 760
        let format = UIGraphicsImageRendererFormat()
        format.scale = 2.0
        format.opaque = true
        let uiRenderer = UIGraphicsImageRenderer(size: CGSize(width: canvasW, height: canvasH), format: format)

        let pngData = uiRenderer.pngData { ctx in
            let cg = ctx.cgContext
            // Clean dark neutral backdrop so every light & vivid silhouette stands out crisply
            UIColor(red: 0x14 / 255.0, green: 0x14 / 255.0, blue: 0x14 / 255.0, alpha: 1.0).setFill()
            cg.fill(CGRect(x: 0, y: 0, width: canvasW, height: canvasH))

            let titleAttrs: [NSAttributedString.Key: Any] = [
                .font: UIFont.systemFont(ofSize: 20, weight: .bold),
                .foregroundColor: UIColor.white,
            ]
            let subAttrs: [NSAttributedString.Key: Any] = [
                .font: UIFont.systemFont(ofSize: 13, weight: .medium),
                .foregroundColor: UIColor(white: 0.78, alpha: 1.0),
            ]
            let labelAttrs: [NSAttributedString.Key: Any] = [
                .font: UIFont.monospacedSystemFont(ofSize: 12, weight: .medium),
                .foregroundColor: UIColor(white: 0.85, alpha: 1.0),
            ]

            NSString(string: "Fairy V2.17.2 iOS Metal 3D Avatar Verification Grid")
                .draw(at: CGPoint(x: 32, y: 22), withAttributes: titleAttrs)
            NSString(string: "Top: Tablet Center / LookUpRight / LookUpLeft (160pt @2x)  ·  Bottom: All 14 Shapes Default LookUpRight (2x7)")
                .draw(at: CGPoint(x: 32, y: 50), withAttributes: subAttrs)

            // Section 1: Tablet Center / LookUpRight / LookUpLeft enlarged comparison
            let tabletCases: [(title: String, pose: BotAvatarPose)] = [
                ("tablet · Center", BotAvatarPose.staticPose(for: .idle, restPose: .center)),
                ("tablet · LookUpRight", BotAvatarPose.staticPose(for: .idle, restPose: .lookUpRight)),
                (
                    "tablet · LookUpLeft (mirror)",
                    BotAvatarPose(
                        gazeX: -BotAvatarRestPose.lookUpRight.gazeX,
                        gazeY: BotAvatarRestPose.lookUpRight.gazeY,
                        pitchDeg: BotAvatarRestPose.lookUpRight.pitchDeg,
                        yawDeg: -BotAvatarRestPose.lookUpRight.yawDeg
                    )
                ),
            ]

            let cardW: CGFloat = 328
            let cardH: CGFloat = 224
            let startX: CGFloat = 32
            let topY: CGFloat = 86
            for (idx, item) in tabletCases.enumerated() {
                let cardRect = CGRect(
                    x: startX + CGFloat(idx) * (cardW + 36),
                    y: topY,
                    width: cardW,
                    height: cardH
                )
                UIColor(red: 0x1F / 255.0, green: 0x1F / 255.0, blue: 0x22 / 255.0, alpha: 1.0).setFill()
                UIBezierPath(roundedRect: cardRect, cornerRadius: 16).fill()

                let avatarImg = renderer.renderOffscreenImage(
                    params: BotAvatarRenderParams(
                        shape: .tablet,
                        color: .rose,
                        mode: .light,
                        dipSize: 156,
                        canvasDip: 168,
                        pose: item.pose
                    ),
                    displayScale: 2.0
                )
                let drawRect = CGRect(
                    x: cardRect.midX - 84,
                    y: cardRect.minY + 14,
                    width: 168,
                    height: 168
                )
                avatarImg.draw(in: drawRect)

                let textSize = NSString(string: item.title).size(withAttributes: labelAttrs)
                NSString(string: item.title).draw(
                    at: CGPoint(x: cardRect.midX - textSize.width * 0.5, y: cardRect.maxY - 28),
                    withAttributes: labelAttrs
                )
            }

            // Section 2: All 14 Shapes in 2x7 Grid (Default LookUpRight)
            let gridColors: [BotAvatarColorID] = [
                .coral, .sky, .emerald, .amber, .graphite, .rose, .violet,
                .teal, .rose, .orange, .caramel, .amber, .sky, .violet,
            ]
            let tileW: CGFloat = 140
            let tileH: CGFloat = 178
            let gapX: CGFloat = 12
            let gapY: CGFloat = 16
            let gridStartY: CGFloat = 348
            let urPose = BotAvatarPose.staticPose(for: .idle, restPose: .lookUpRight)

            for (idx, shape) in BotAvatarShape.allCases.enumerated() {
                let row = idx / 7
                let col = idx % 7
                let tileRect = CGRect(
                    x: startX + CGFloat(col) * (tileW + gapX),
                    y: gridStartY + CGFloat(row) * (tileH + gapY),
                    width: tileW,
                    height: tileH
                )
                // Light-gray card backdrop for high contrast on both dark graphite and vivid shapes
                UIColor(red: 0xF2 / 255.0, green: 0xF2 / 255.0, blue: 0xF4 / 255.0, alpha: 1.0).setFill()
                UIBezierPath(roundedRect: tileRect, cornerRadius: 14).fill()

                let color = gridColors[idx % gridColors.count]
                let img = renderer.renderOffscreenImage(
                    params: BotAvatarRenderParams(
                        shape: shape,
                        color: color,
                        mode: .light,
                        dipSize: 102,
                        canvasDip: 112,
                        pose: urPose
                    ),
                    displayScale: 2.0
                )
                img.draw(in: CGRect(x: tileRect.midX - 56, y: tileRect.minY + 14, width: 112, height: 112))

                let darkLabelAttrs: [NSAttributedString.Key: Any] = [
                    .font: UIFont.monospacedSystemFont(ofSize: 11, weight: .semibold),
                    .foregroundColor: UIColor(white: 0.14, alpha: 1.0),
                ]
                let subDarkAttrs: [NSAttributedString.Key: Any] = [
                    .font: UIFont.systemFont(ofSize: 11, weight: .regular),
                    .foregroundColor: UIColor(white: 0.42, alpha: 1.0),
                ]
                let l1 = NSString(string: "\(idx): \(shape.rawValue)")
                let s1 = l1.size(withAttributes: darkLabelAttrs)
                l1.draw(at: CGPoint(x: tileRect.midX - s1.width * 0.5, y: tileRect.maxY - 42), withAttributes: darkLabelAttrs)

                let l2 = NSString(string: "\(shape.displayName) (\(Int(shape.restRollDegrees))°)")
                let s2 = l2.size(withAttributes: subDarkAttrs)
                l2.draw(at: CGPoint(x: tileRect.midX - s2.width * 0.5, y: tileRect.maxY - 24), withAttributes: subDarkAttrs)
            }
        }

        let url = URL(fileURLWithPath: outputPath)
        try FileManager.default.createDirectory(at: url.deletingLastPathComponent(), withIntermediateDirectories: true)
        try pngData.write(to: url, options: .atomic)
    }
}
