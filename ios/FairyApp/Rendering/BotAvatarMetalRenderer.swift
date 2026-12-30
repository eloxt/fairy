import CoreGraphics
import FairyCore
import Metal
import MetalKit
import simd
import UIKit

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

/// GPU uniform buffer matching `BotAvatarUniforms` in `BotAvatar3D.metal` byte-for-byte.
struct BotAvatarGPUUniforms {
    var shape: Float
    var restRoll: Float
    var rectSize: SIMD2<Float>
    var pixelScale: Float
    var eyeShear: Float
    var pad1: Float = 0
    var pad2: Float = 0
    var bodyPose: SIMD4<Float>
    var bodyXform: SIMD4<Float>
    var eyeAnchor: SIMD4<Float>
    var eyeParams: SIMD4<Float>
    var ringParams: SIMD4<Float>
    var frontCol: SIMD4<Float>
    var eyeCol: SIMD4<Float>
    var ringCol: SIMD4<Float>

    init(params: BotAvatarRenderParams, pixelScale: CGFloat) {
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

/// Shared Metal renderer for offscreen static caching and live `MTKView` drawing.
/// - Synchronously loads precompiled AOT `.metallib` when present (microsecond startup).
/// - When only source `BotAvatar3D.metal` is bundled (e.g. hosts without MetalToolchain),
///   compiles the shader asynchronously off the main thread while serving instant CoreGraphics
///   fallbacks, then invalidates static cache and notifies mounted views once ready (P1-11).
public final class BotAvatarMetalRenderer: @unchecked Sendable {
    public static let shared = BotAvatarMetalRenderer()
    public static let didBecomeReadyNotification = Notification.Name("com.fairy.app.BotAvatarMetalRendererDidBecomeReady")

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

        // Fast path: precompiled AOT default metallib (no runtime compilation hitch on main thread).
        if let precompiled = Self.loadPrecompiledLibrary(device: device),
           let state = Self.makePipelineState(device: device, library: precompiled) {
            self._pipelineState = state
            return
        }

        // Source-fallback path: compile asynchronously off the main thread (P1-11).
        self._pipelineState = nil
        let bundle = Bundle(for: BotAvatarMetalRenderer.self)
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
                    BotAvatarStaticCache.shared.clearAll()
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

    /// Awaits completion of any background source shader compilation (useful for deterministic tests).
    public func waitForShaderReady() async {
        await asyncCompileTask?.value
    }

    private static func loadPrecompiledLibrary(device: MTLDevice) -> MTLLibrary? {
        if let defaultLib = device.makeDefaultLibrary(),
           defaultLib.makeFunction(name: "botAvatarFragment") != nil {
            return defaultLib
        }
        let bundle = Bundle(for: BotAvatarMetalRenderer.self)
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

    /// Encodes a single draw pass into a render command encoder (used by both offscreen textures and live `MTKView`).
    func encode(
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

    /// Renders an offscreen static `UIImage` via Metal (`MTLTexture -> CGImage -> UIImage`),
    /// or pure flat CoreGraphics fallback while shader compiles or when no GPU is present.
    public func renderOffscreenImage(params: BotAvatarRenderParams, displayScale: CGFloat) -> UIImage {
        let scale = max(1.0, displayScale)
        let pixelSize = max(1, Int((params.canvasDip * scale).rounded()))

        if let device, let commandQueue, pipelineState != nil {
            let texDesc = MTLTextureDescriptor.texture2DDescriptor(
                pixelFormat: .bgra8Unorm,
                width: pixelSize,
                height: pixelSize,
                mipmapped: false
            )
            texDesc.usage = [.renderTarget, .shaderRead]
            texDesc.storageMode = .shared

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
                commandBuffer.commit()
                commandBuffer.waitUntilCompleted()

                if let image = makeUIImage(from: texture, scale: scale) {
                    return image
                }
            }
        }

        return renderCoreGraphicsFallback(params: params, pixelSize: pixelSize, scale: scale)
    }

    private func makeUIImage(from texture: MTLTexture, scale: CGFloat) -> UIImage? {
        let width = texture.width
        let height = texture.height
        let bytesPerRow = width * 4
        var bytes = [UInt8](repeating: 0, count: height * bytesPerRow)
        texture.getBytes(&bytes, bytesPerRow: bytesPerRow, from: MTLRegionMake2D(0, 0, width, height), mipmapLevel: 0)

        let colorSpace = CGColorSpaceCreateDeviceRGB()
        let bitmapInfo = CGBitmapInfo.byteOrder32Little.rawValue | CGImageAlphaInfo.premultipliedFirst.rawValue
        guard let provider = CGDataProvider(data: Data(bytes) as CFData),
              let cgImage = CGImage(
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
              ) else {
            return nil
        }
        return UIImage(cgImage: cgImage, scale: scale, orientation: .up)
    }

    /// Deterministic flat-solid CoreGraphics fallback for headless simulator environments or before async Metal warmup completes.
    private func renderCoreGraphicsFallback(
        params: BotAvatarRenderParams,
        pixelSize: Int,
        scale: CGFloat
    ) -> UIImage {
        let palette = Bot3DPalette.token(for: params.color, mode: params.mode)
        let format = UIGraphicsImageRendererFormat()
        format.scale = scale
        format.opaque = false
        let canvasSize = CGSize(width: params.canvasDip, height: params.canvasDip)
        let renderer = UIGraphicsImageRenderer(size: canvasSize, format: format)

        return renderer.image { ctx in
            let cg = ctx.cgContext
            let d = params.dipSize * 0.83
            let center = CGPoint(x: canvasSize.width * 0.5, y: canvasSize.height * 0.5)
            let bodyRect = CGRect(x: center.x - d * 0.5, y: center.y - d * 0.5, width: d, height: d)
            let bodyColor = UIColor(
                red: palette.frontRGB.r,
                green: palette.frontRGB.g,
                blue: palette.frontRGB.b,
                alpha: 1.0
            )
            let eyeColor = UIColor(
                red: palette.eyeRGB.r,
                green: palette.eyeRGB.g,
                blue: palette.eyeRGB.b,
                alpha: 1.0
            )

            cg.saveGState()
            cg.translateBy(x: center.x, y: center.y)
            cg.rotate(by: CGFloat(params.shape.restRollDegrees * .pi / 180.0))
            cg.translateBy(x: -center.x, y: -center.y)
            let corner = d * 0.34
            let bodyPath = UIBezierPath(roundedRect: bodyRect, cornerRadius: corner)
            bodyColor.setFill()
            bodyPath.fill()
            cg.restoreGState()

            if params.ringState != .none {
                let ringAlpha: CGFloat = params.mode == .dark
                    ? (params.ringState == .selected ? 0.36 : 0.16)
                    : (params.ringState == .selected ? 0.30 : 0.14)
                let ringColor = (params.mode == .dark ? UIColor.white : UIColor.black).withAlphaComponent(ringAlpha)
                let ringRect = bodyRect.insetBy(dx: -3.35, dy: -3.35)
                let ringPath = UIBezierPath(roundedRect: ringRect, cornerRadius: corner + 3.35)
                ringPath.lineWidth = 1.5
                ringColor.setStroke()
                ringPath.stroke()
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

            eyeColor.setFill()
            for sign: CGFloat in [-0.5, 0.5] {
                let offset = sign * eyeGap
                let cx = pairCenterX + cosR * offset
                let cy = pairCenterY + sinR * offset
                cg.saveGState()
                cg.translateBy(x: cx, y: cy)
                cg.rotate(by: totalRollRad + shearRad)
                let eyePath = UIBezierPath(
                    roundedRect: CGRect(x: -eyeW * 0.5, y: -eyeH * 0.5, width: eyeW, height: eyeH),
                    cornerRadius: min(eyeW, eyeH) * 0.5
                )
                eyePath.fill()
                cg.restoreGState()
            }
        }
    }
}
