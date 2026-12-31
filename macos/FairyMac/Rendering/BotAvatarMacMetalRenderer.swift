import AppKit
import CoreGraphics
import FairyCore
import Metal
import MetalKit
import simd

/// Selection ring visual state for `2x7` appearance picker tiles.
public enum BotAvatarRingState: UInt8, Sendable, Hashable {
    case none = 0
    case hover = 1
    case selected = 2
}

/// Complete per-frame render descriptor passed to `BotAvatar3D.metal`.
public struct BotAvatarRenderParams: Sendable, Equatable {
    public var shape: BotAvatarShape
    public var color: BotAvatarColorID
    public var mode: BotAvatarColorMode
    public var dipSize: CGFloat
    public var canvasDip: CGFloat
    public var yawDeg: Double
    public var pitchDeg: Double
    public var dynRollDeg: Double
    public var scaleX: Double
    public var scaleY: Double
    public var floatYDip: Double
    public var gazeX: Double
    public var gazeY: Double
    public var eyeOpen: Double
    public var eyeScaleW: Double
    public var eyeScaleH: Double
    public var eyeMode: BotAvatarEyeMode
    public var ringState: BotAvatarRingState

    public init(
        shape: BotAvatarShape,
        color: BotAvatarColorID,
        mode: BotAvatarColorMode,
        dipSize: CGFloat,
        canvasDip: CGFloat? = nil,
        pose: BotAvatarPose = BotAvatarPose(),
        scaleX: Double = 1.0,
        scaleY: Double = 1.0,
        floatYDip: Double = 0.0,
        ringState: BotAvatarRingState = .none
    ) {
        self.shape = shape
        self.color = color
        self.mode = mode
        self.dipSize = max(1, dipSize)
        self.canvasDip = max(self.dipSize, canvasDip ?? dipSize)
        self.yawDeg = pose.yawDeg
        self.pitchDeg = pose.pitchDeg
        self.dynRollDeg = pose.dynRollDeg
        self.scaleX = scaleX
        self.scaleY = scaleY
        self.floatYDip = floatYDip
        self.gazeX = pose.gazeX
        self.gazeY = pose.gazeY
        self.eyeOpen = pose.eyeOpen
        self.eyeScaleW = pose.eyeScaleW
        self.eyeScaleH = pose.eyeScaleH
        self.eyeMode = pose.eyeMode
        self.ringState = ringState
    }
}

/// GPU uniform buffer matching `BotAvatarUniforms` in `BotAvatar3D.metal`
/// and `ios/FairyApp/Rendering/BotAvatarMetalRenderer.swift` byte-for-byte (160 bytes, 16-byte aligned).
public struct BotAvatarGPUUniforms: Sendable, Equatable {
    public var shape: Float
    public var restRoll: Float
    public var rectSize: SIMD2<Float>
    public var pixelScale: Float
    public var eyeShear: Float
    public var pad1: Float = 0
    public var pad2: Float = 0
    public var bodyPose: SIMD4<Float>
    public var bodyXform: SIMD4<Float>
    public var eyeAnchor: SIMD4<Float>
    public var eyeParams: SIMD4<Float>
    public var ringParams: SIMD4<Float>
    public var frontCol: SIMD4<Float>
    public var eyeCol: SIMD4<Float>
    public var ringCol: SIMD4<Float>

    public init(params: BotAvatarRenderParams, pixelScale: CGFloat) {
        let shapeIdx = BotAvatarShape.allCases.firstIndex(of: params.shape) ?? 4
        let paletteToken = Bot3DPalette.token(for: params.color, mode: params.mode)
        let canvasDip = max(1.0, Float(params.canvasDip))
        let dipSize = max(1.0, Float(params.dipSize))
        let shapeScale = min(Float(0.90), Float(0.83) * (dipSize / canvasDip))
        let deg2rad = Float.pi / 180.0

        var ringAlpha: Float = 0
        var ringGapUV: Float = 0
        var ringStrokeUV: Float = 0
        var ringColor = SIMD4<Float>(0, 0, 0, 1)
        if params.ringState != .none {
            ringGapUV = (2.6 / canvasDip) * 2.0
            ringStrokeUV = (1.5 / canvasDip) * 2.0
            if params.mode == .dark {
                ringColor = SIMD4<Float>(1, 1, 1, 1)
                ringAlpha = params.ringState == .selected ? 0.36 : 0.16
            } else {
                ringColor = SIMD4<Float>(0, 0, 0, 1)
                ringAlpha = params.ringState == .selected ? 0.30 : 0.14
            }
        }

        self.shape = Float(shapeIdx)
        self.restRoll = Float(params.shape.restRollDegrees) * deg2rad
        self.rectSize = SIMD2<Float>(canvasDip, canvasDip)
        self.pixelScale = max(1.0, Float(pixelScale))
        self.eyeShear = max(0.01, Float(params.shape.eyeShearFactor))
        self.bodyPose = SIMD4<Float>(
            Float(params.yawDeg) * deg2rad,
            Float(params.pitchDeg) * deg2rad,
            Float(params.dynRollDeg) * deg2rad,
            shapeScale
        )
        self.bodyXform = SIMD4<Float>(
            max(0.5, Float(params.scaleX)),
            max(0.5, Float(params.scaleY)),
            Float(params.floatYDip / params.canvasDip) * 2.0,
            dipSize
        )
        self.eyeAnchor = SIMD4<Float>(
            Float(params.shape.eyeOffsetX),
            Float(params.shape.eyeOffsetY),
            Float(params.gazeX),
            Float(params.gazeY)
        )
        self.eyeParams = SIMD4<Float>(
            max(0.05, Float(params.eyeOpen)),
            max(0.1, Float(params.eyeScaleW)),
            max(0.1, Float(params.eyeScaleH)),
            Float(params.eyeMode.rawValue)
        )
        self.ringParams = SIMD4<Float>(ringAlpha, ringGapUV, ringStrokeUV, canvasDip)
        self.frontCol = SIMD4<Float>(
            Float(paletteToken.frontRGB.r),
            Float(paletteToken.frontRGB.g),
            Float(paletteToken.frontRGB.b),
            1.0
        )
        self.eyeCol = SIMD4<Float>(
            Float(paletteToken.eyeRGB.r),
            Float(paletteToken.eyeRGB.g),
            Float(paletteToken.eyeRGB.b),
            1.0
        )
        self.ringCol = ringColor
    }
}

/// Pure macOS Metal + CoreGraphics renderer for Fairy 3D dual-eye bot avatars (zero UIKit).
/// - Prefers AOT precompiled `default.metallib` (`device.makeDefaultLibrary()`).
/// - Falls back to runtime compilation of bundled `BotAvatar3D.metal` off the main thread.
/// - Automatically degrades to deterministic pure `CGContext` offscreen rendering when Metal is unavailable.
public final class BotAvatarMacMetalRenderer: @unchecked Sendable {
    public static let shared = BotAvatarMacMetalRenderer()
    public static let didBecomeReadyNotification = Notification.Name("com.eloxt.fairy.BotAvatarMacMetalRendererDidBecomeReady")

    public let device: MTLDevice?
    public let commandQueue: MTLCommandQueue?

    private let lock = NSLock()
    private var _pipelineState: MTLRenderPipelineState?
    private var asyncCompileTask: Task<Void, Never>?

    public var pipelineState: MTLRenderPipelineState? {
        lock.lock()
        defer { lock.unlock() }
        return _pipelineState
    }

    public var isMetalAvailable: Bool { pipelineState != nil }

    private init() {
        guard let device = MTLCreateSystemDefaultDevice(),
              let queue = device.makeCommandQueue() else {
            self.device = nil
            self.commandQueue = nil
            self._pipelineState = nil
            return
        }

        self.device = device
        self.commandQueue = queue

        if let precompiled = Self.loadPrecompiledLibrary(device: device),
           let state = Self.makePipelineState(device: device, library: precompiled) {
            self._pipelineState = state
            return
        }

        self._pipelineState = nil
        let bundle = Bundle(for: BotAvatarMacMetalRenderer.self)
        let sourceURL = Bundle.main.url(forResource: "BotAvatar3D", withExtension: "metal")
            ?? bundle.url(forResource: "BotAvatar3D", withExtension: "metal")

        if let sourceURL {
            self.asyncCompileTask = Task.detached(priority: .userInitiated) { [weak self] in
                guard let source = try? String(contentsOf: sourceURL, encoding: .utf8),
                      let library = try? await device.makeLibrary(source: source, options: nil),
                      let state = Self.makePipelineState(device: device, library: library) else {
                    return
                }
                guard let self else { return }
                self.setPipelineState(state)

                await MainActor.run {
                    BotAvatarMacStaticCache.shared.clearAll()
                    NotificationCenter.default.post(name: Self.didBecomeReadyNotification, object: nil)
                }
            }
        }
    }

    private func setPipelineState(_ state: MTLRenderPipelineState) {
        lock.lock()
        _pipelineState = state
        lock.unlock()
    }

    public func waitForShaderReady() async {
        await asyncCompileTask?.value
    }

    private static func loadPrecompiledLibrary(device: MTLDevice) -> MTLLibrary? {
        if let defaultLib = device.makeDefaultLibrary(),
           defaultLib.makeFunction(name: "botAvatarFragment") != nil {
            return defaultLib
        }
        let bundle = Bundle(for: BotAvatarMacMetalRenderer.self)
        if let bundleLib = try? device.makeDefaultLibrary(bundle: bundle),
           bundleLib.makeFunction(name: "botAvatarFragment") != nil {
            return bundleLib
        }
        return nil
    }

    private static func makePipelineState(device: MTLDevice, library: MTLLibrary) -> MTLRenderPipelineState? {
        guard let vertexFn = library.makeFunction(name: "botAvatarVertex"),
              let fragmentFn = library.makeFunction(name: "botAvatarFragment") else {
            return nil
        }
        let desc = MTLRenderPipelineDescriptor()
        desc.vertexFunction = vertexFn
        desc.fragmentFunction = fragmentFn
        desc.colorAttachments[0].pixelFormat = .bgra8Unorm
        desc.colorAttachments[0].isBlendingEnabled = true
        desc.colorAttachments[0].rgbBlendOperation = .add
        desc.colorAttachments[0].alphaBlendOperation = .add
        desc.colorAttachments[0].sourceRGBBlendFactor = .one
        desc.colorAttachments[0].destinationRGBBlendFactor = .oneMinusSourceAlpha
        desc.colorAttachments[0].sourceAlphaBlendFactor = .one
        desc.colorAttachments[0].destinationAlphaBlendFactor = .oneMinusSourceAlpha
        return try? device.makeRenderPipelineState(descriptor: desc)
    }

    public func encode(
        into encoder: MTLRenderCommandEncoder,
        params: BotAvatarRenderParams,
        pixelScale: CGFloat
    ) {
        guard let pipelineState else { return }
        var uniforms = BotAvatarGPUUniforms(params: params, pixelScale: pixelScale)
        encoder.setRenderPipelineState(pipelineState)
        encoder.setFragmentBytes(&uniforms, length: MemoryLayout<BotAvatarGPUUniforms>.stride, index: 0)
        encoder.drawPrimitives(type: .triangle, vertexStart: 0, vertexCount: 3)
    }

    @MainActor
    @discardableResult
    public func encodeLiveFrame(
        into view: MTKView,
        params: BotAvatarRenderParams,
        displayScale: CGFloat,
        onScheduled: (@Sendable () -> Void)? = nil
    ) -> Bool {
        guard view.drawableSize.width > 0,
              view.drawableSize.height > 0,
              let drawable = view.currentDrawable,
              let passDesc = view.currentRenderPassDescriptor,
              let queue = commandQueue,
              let buffer = queue.makeCommandBuffer(),
              let encoder = buffer.makeRenderCommandEncoder(descriptor: passDesc) else {
            return false
        }
        encode(into: encoder, params: params, pixelScale: max(1.0, displayScale))
        encoder.endEncoding()
        if let onScheduled {
            buffer.addScheduledHandler { _ in
                onScheduled()
            }
        }
        buffer.present(drawable)
        buffer.commit()
        return true
    }

    public func renderOffscreenCGImage(params: BotAvatarRenderParams, displayScale: CGFloat) -> CGImage {
        let scale = max(1.0, displayScale)
        let pixelSize = max(1, Int((params.canvasDip * scale).rounded()))

        if let device, let commandQueue, pipelineState != nil {
            let usesManagedStorage = !device.hasUnifiedMemory
            let texDesc = MTLTextureDescriptor.texture2DDescriptor(
                pixelFormat: .bgra8Unorm,
                width: pixelSize,
                height: pixelSize,
                mipmapped: false
            )
            texDesc.usage = [.renderTarget, .shaderRead]
            texDesc.storageMode = usesManagedStorage ? .managed : .shared

            if let texture = device.makeTexture(descriptor: texDesc),
               let commandBuffer = commandQueue.makeCommandBuffer() {
                let passDesc = MTLRenderPassDescriptor()
                passDesc.colorAttachments[0].texture = texture
                passDesc.colorAttachments[0].loadAction = .clear
                passDesc.colorAttachments[0].storeAction = .store
                passDesc.colorAttachments[0].clearColor = MTLClearColorMake(0, 0, 0, 0)

                if let encoder = commandBuffer.makeRenderCommandEncoder(descriptor: passDesc) {
                    encoder.setViewport(MTLViewport(
                        originX: 0, originY: 0,
                        width: Double(pixelSize), height: Double(pixelSize),
                        znear: 0, zfar: 1
                    ))
                    encode(into: encoder, params: params, pixelScale: scale)
                    encoder.endEncoding()
                }
                if usesManagedStorage, let blit = commandBuffer.makeBlitCommandEncoder() {
                    blit.synchronize(resource: texture)
                    blit.endEncoding()
                }
                commandBuffer.commit()
                commandBuffer.waitUntilCompleted()

                if let cgImage = makeCGImage(from: texture) {
                    return cgImage
                }
            }
        }

        return renderCoreGraphicsFallbackCGImage(params: params, pixelSize: pixelSize, scale: scale)
    }

    public func renderOffscreenNSImage(params: BotAvatarRenderParams, displayScale: CGFloat) -> NSImage {
        let cgImage = renderOffscreenCGImage(params: params, displayScale: displayScale)
        return NSImage(cgImage: cgImage, size: NSSize(width: params.canvasDip, height: params.canvasDip))
    }

    private func makeCGImage(from texture: MTLTexture) -> CGImage? {
        let width = texture.width
        let height = texture.height
        let bytesPerRow = width * 4
        var bytes = [UInt8](repeating: 0, count: height * bytesPerRow)
        texture.getBytes(&bytes, bytesPerRow: bytesPerRow, from: MTLRegionMake2D(0, 0, width, height), mipmapLevel: 0)

        let colorSpace = CGColorSpaceCreateDeviceRGB()
        let bitmapInfo = CGBitmapInfo.byteOrder32Little.rawValue | CGImageAlphaInfo.premultipliedFirst.rawValue
        guard let provider = CGDataProvider(data: Data(bytes) as CFData) else {
            return nil
        }
        return CGImage(
            width: width,
            height: height,
            bitsPerComponent: 8,
            bitsPerPixel: 32,
            bytesPerRow: bytesPerRow,
            space: colorSpace,
            bitmapInfo: CGBitmapInfo(rawValue: bitmapInfo),
            provider: provider,
            decode: nil,
            shouldInterpolate: true,
            intent: .defaultIntent
        )
    }

    /// Deterministic pure CoreGraphics offscreen fallback (zero UIKit) when no Metal GPU/shader is available.
    public func renderCoreGraphicsFallbackCGImage(
        params: BotAvatarRenderParams,
        pixelSize: Int,
        scale: CGFloat
    ) -> CGImage {
        let side = max(1, pixelSize)
        let colorSpace = CGColorSpaceCreateDeviceRGB()
        let bitmapInfo = CGImageAlphaInfo.premultipliedLast.rawValue | CGBitmapInfo.byteOrder32Big.rawValue

        guard let cg = CGContext(
            data: nil,
            width: side,
            height: side,
            bitsPerComponent: 8,
            bytesPerRow: side * 4,
            space: colorSpace,
            bitmapInfo: bitmapInfo
        ) else {
            preconditionFailure("Failed to allocate CoreGraphics fallback context")
        }

        cg.clear(CGRect(x: 0, y: 0, width: side, height: side))

        // Flip to top-down logical coordinates matching Metal UV space.
        cg.translateBy(x: 0, y: CGFloat(side))
        cg.scaleBy(x: scale, y: -scale)

        let palette = Bot3DPalette.token(for: params.color, mode: params.mode)
        let canvasSide = params.canvasDip
        let d = params.dipSize * 0.83
        let center = CGPoint(x: canvasSide * 0.5, y: canvasSide * 0.5)
        let bodyRect = CGRect(x: center.x - d * 0.5, y: center.y - d * 0.5, width: d, height: d)
        let bodyColor = CGColor(
            colorSpace: colorSpace,
            components: [CGFloat(palette.frontRGB.r), CGFloat(palette.frontRGB.g), CGFloat(palette.frontRGB.b), 1.0]
        )!
        let eyeColor = CGColor(
            colorSpace: colorSpace,
            components: [CGFloat(palette.eyeRGB.r), CGFloat(palette.eyeRGB.g), CGFloat(palette.eyeRGB.b), 1.0]
        )!

        cg.saveGState()
        cg.translateBy(x: center.x, y: center.y)
        cg.rotate(by: CGFloat(params.shape.restRollDegrees * .pi / 180.0))
        cg.translateBy(x: -center.x, y: -center.y)
        let corner = d * 0.34
        let bodyPath = CGPath(roundedRect: bodyRect, cornerWidth: corner, cornerHeight: corner, transform: nil)
        cg.setFillColor(bodyColor)
        cg.addPath(bodyPath)
        cg.fillPath()
        cg.restoreGState()

        if params.ringState != .none {
            let ringAlpha: CGFloat = params.mode == .dark
                ? (params.ringState == .selected ? 0.36 : 0.16)
                : (params.ringState == .selected ? 0.30 : 0.14)
            let channel: CGFloat = params.mode == .dark ? 1.0 : 0.0
            let ringColor = CGColor(
                colorSpace: colorSpace,
                components: [channel, channel, channel, ringAlpha]
            )!
            let ringRect = bodyRect.insetBy(dx: -3.35, dy: -3.35)
            let ringCorner = min(ringRect.width * 0.5, corner + 3.35)
            let ringPath = CGPath(roundedRect: ringRect, cornerWidth: ringCorner, cornerHeight: ringCorner, transform: nil)
            cg.setStrokeColor(ringColor)
            cg.setLineWidth(1.5)
            cg.addPath(ringPath)
            cg.strokePath()
        }

        let eyeW = max(params.dipSize <= 24.5 ? max(2.0, 0.12 * params.dipSize) : 0, 0.112 * d)
        let eyeH = 0.242 * d * max(0.05, CGFloat(params.eyeOpen))
        let eyeGap = 0.236 * d
        let totalRollRad = CGFloat((params.shape.restRollDegrees + params.dynRollDeg) * .pi / 180.0)
        let shearRad = CGFloat(
            perspectiveShearDegrees(
                yawDeg: params.yawDeg,
                pitchDeg: params.pitchDeg,
                shearFactor: params.shape.eyeShearFactor
            ) * .pi / 180.0
        )
        let cosR = cos(totalRollRad)
        let sinR = sin(totalRollRad)
        let localAX = CGFloat(params.shape.eyeOffsetX) * d
        let localAY = CGFloat(params.shape.eyeOffsetY) * d
        let pairCenterX = center.x + (cosR * localAX - sinR * localAY) + CGFloat(params.gazeX) * (0.14 * d)
        let pairCenterY = center.y + (sinR * localAX + cosR * localAY) + CGFloat(params.gazeY) * (0.14 * d)

        cg.setFillColor(eyeColor)
        for sign: CGFloat in [-0.5, 0.5] {
            let offset = sign * eyeGap
            let cx = pairCenterX + cosR * offset
            let cy = pairCenterY + sinR * offset
            cg.saveGState()
            cg.translateBy(x: cx, y: cy)
            cg.rotate(by: totalRollRad + shearRad)
            let eyeRect = CGRect(x: -eyeW * 0.5, y: -eyeH * 0.5, width: eyeW, height: eyeH)
            let eyeRadius = min(eyeW, eyeH) * 0.5
            let eyePath = CGPath(roundedRect: eyeRect, cornerWidth: eyeRadius, cornerHeight: eyeRadius, transform: nil)
            cg.addPath(eyePath)
            cg.fillPath()
            cg.restoreGState()
        }

        return cg.makeImage()!
    }
}
