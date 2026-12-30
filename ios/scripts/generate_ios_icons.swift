#!/usr/bin/env swift
import CoreGraphics
import Foundation
import ImageIO
import UniformTypeIdentifiers

// Deterministic iOS 18+ Obsidian Clover AppIcon Generator
// Aligns 1:1 with `desktop/bot_avatar_3d.go` clover SDF and `fairy-ios-ui-spec-v1-0.md` §一.1:
// - Standard: 1024x1024 8-bit sRGB PNG, NO alpha (noneSkipLast), #28282C -> #111113 bg,
//             +12° porcelain white clover #FFFFFF -> #E7E7EB (width 68%-72%), contact shadow dy:18 blur:20 #000 45%,
//             upright centered pill eyes #161618 (60x134, rx:30, center spacing 116px).
// - Dark:     1024x1024 8-bit sRGB PNG, NO alpha (noneSkipLast), #18181B -> #0A0A0C bg,
//             +12° bright white clover #FFFFFF -> #E2E2E7 (contact shadow #000 55%), eyes #111113.
// - Tinted:   1024x1024 8-bit sRGB PNG, WITH alpha (premultipliedLast), 100% transparent bg,
//             +12° monochrome clover #FFFFFF -> #DCDCE0, eyes 100% transparent alpha cutout.

struct RGB {
    let r: Double
    let g: Double
    let b: Double

    init(hex: UInt32) {
        self.r = Double((hex >> 16) & 0xFF) / 255.0
        self.g = Double((hex >> 8) & 0xFF) / 255.0
        self.b = Double(hex & 0xFF) / 255.0
    }

    func mixed(with other: RGB, t: Double) -> RGB {
        let clamped = max(0.0, min(1.0, t))
        return RGB(
            r: r + (other.r - r) * clamped,
            g: g + (other.g - g) * clamped,
            b: b + (other.b - b) * clamped
        )
    }

    private init(r: Double, g: Double, b: Double) {
        self.r = r
        self.g = g
        self.b = b
    }
}

enum IconVariant {
    case standard
    case dark
    case tinted

    var filename: String {
        switch self {
        case .standard: return "AppIcon-Standard.png"
        case .dark: return "AppIcon-Dark.png"
        case .tinted: return "AppIcon-Tinted.png"
        }
    }

    var hasAlphaChannel: Bool {
        self == .tinted
    }
}

let size = 1024
let sizeD = Double(size)
let halfSize = sizeD * 0.5

// Clover SDF exact 1:1 from desktop/bot_avatar_3d.go:
//   q = abs(p)
//   dLobe = length(q - (0.32, 0.32)) - 0.46
//   dCenter = length(p) - 0.46
//   d = smin(dLobe, dCenter, 0.14)
@inline(__always)
func smin(_ a: Double, _ b: Double, _ k: Double) -> Double {
    let h = max(0.0, min(1.0, 0.5 + 0.5 * (b - a) / k))
    return b * (1.0 - h) + a * h - k * h * (1.0 - h)
}

@inline(__always)
func cloverSDF(x: Double, y: Double) -> Double {
    let qx = abs(x) - 0.32
    let qy = abs(y) - 0.32
    let dLobe = hypot(qx, qy) - 0.46
    let dCenter = hypot(x, y) - 0.46
    return smin(dLobe, dCenter, 0.14)
}

@inline(__always)
func smoothstep(_ edge0: Double, _ edge1: Double, _ x: Double) -> Double {
    let t = max(0.0, min(1.0, (x - edge0) / (edge1 - edge0)))
    return t * t * (3.0 - 2.0 * t)
}

// Signed distance to upright vertical capsule eye centered at (cx, cy) in pixel coordinates.
// Width = 60, Height = 134, rx = 30 -> halfW = 30, halfH = 67, straight vertical half-segment = 67 - 30 = 37.
@inline(__always)
func pillEyeSDF(px: Double, py: Double, cx: Double, cy: Double) -> Double {
    let dx = abs(px - cx)
    let dy = max(0.0, abs(py - cy) - 37.0)
    return hypot(dx, dy) - 30.0
}

// Compute exact +12° rotated clover outer bounding width in SDF units so visual width is exactly 70.0% of 1024px.
let rollRad = 12.0 * Double.pi / 180.0
let cosR = cos(-rollRad)
let sinR = sin(-rollRad)

func measureRotatedCloverWidth() -> Double {
    var maxX = 0.0
    let steps = 720
    for i in 0..<steps {
        let ang = Double(i) * (2.0 * Double.pi / Double(steps))
        let dx = cos(ang)
        let dy = sin(ang)
        // Binary search boundary along ray in unrotated SDF space, then rotate by +12°
        var lo = 0.0
        var hi = 1.2
        for _ in 0..<32 {
            let mid = 0.5 * (lo + hi)
            if cloverSDF(x: dx * mid, y: dy * mid) <= 0.0 {
                lo = mid
            } else {
                hi = mid
            }
        }
        let ux = dx * lo
        let uy = dy * lo
        // Rotate by +12° clockwise (screen y-down: x' = c*x - s*y)
        let rx = cos(rollRad) * ux - sin(rollRad) * uy
        if abs(rx) > maxX { maxX = abs(rx) }
    }
    return maxX * 2.0
}

let unscaledWidth = measureRotatedCloverWidth()
// Target visual outer width = 70.0% of 1024px (strictly within 68%-72%).
let targetWidthPx = sizeD * 0.70
let pixelsPerSDFUnit = targetWidthPx / unscaledWidth
let sdfUnitsPerPixel = 1.0 / pixelsPerSDFUnit

func createCloverAlphaMask(width: Int, height: Int) -> [Double] {
    var mask = [Double](repeating: 0.0, count: width * height)
    let aa = sdfUnitsPerPixel * 1.15
    for y in 0..<height {
        let py = (Double(y) + 0.5) - halfSize
        let rowOffset = y * width
        for x in 0..<width {
            let px = (Double(x) + 0.5) - halfSize
            let sx = px * sdfUnitsPerPixel
            let sy = py * sdfUnitsPerPixel
            // Inverse rotate by -12° to sample SDF
            let ux = cosR * sx - sinR * sy
            let uy = sinR * sx + cosR * sy
            let d = cloverSDF(x: ux, y: uy)
            mask[rowOffset + x] = smoothstep(aa, -aa, d)
        }
    }
    return mask
}

// Separable Gaussian blur for deterministic contact shadow (sigma = blurRadius / 2).
func gaussianBlur(_ input: [Double], width: Int, height: Int, radius: Double) -> [Double] {
    let sigma = max(1.0, radius * 0.5)
    let halfKernel = Int(ceil(sigma * 3.0))
    var kernel = [Double](repeating: 0.0, count: halfKernel * 2 + 1)
    var sum = 0.0
    for i in -halfKernel...halfKernel {
        let v = exp(-Double(i * i) / (2.0 * sigma * sigma))
        kernel[i + halfKernel] = v
        sum += v
    }
    for i in 0..<kernel.count { kernel[i] /= sum }

    var temp = [Double](repeating: 0.0, count: width * height)
    for y in 0..<height {
        let row = y * width
        for x in 0..<width {
            var acc = 0.0
            for k in -halfKernel...halfKernel {
                let sx = max(0, min(width - 1, x + k))
                acc += input[row + sx] * kernel[k + halfKernel]
            }
            temp[row + x] = acc
        }
    }

    var out = [Double](repeating: 0.0, count: width * height)
    for y in 0..<height {
        let row = y * width
        for x in 0..<width {
            var acc = 0.0
            for k in -halfKernel...halfKernel {
                let sy = max(0, min(height - 1, y + k))
                acc += temp[sy * width + x] * kernel[k + halfKernel]
            }
            out[row + x] = acc
        }
    }
    return out
}

func renderIcon(variant: IconVariant, cloverMask: [Double], shadowMask: [Double], outputURL: URL) throws {
    let colorSpace = CGColorSpace(name: CGColorSpace.sRGB)!
    let bytesPerPixel = 4
    let bytesPerRow = size * bytesPerPixel
    var pixels = [UInt8](repeating: 0, count: size * bytesPerRow)

    let bgTop: RGB
    let bgBot: RGB
    let cloverTop: RGB
    let cloverBot: RGB
    let eyeColor: RGB
    let shadowOpacity: Double

    switch variant {
    case .standard:
        bgTop = RGB(hex: 0x28282C)
        bgBot = RGB(hex: 0x111113)
        cloverTop = RGB(hex: 0xFFFFFF)
        cloverBot = RGB(hex: 0xE7E7EB)
        eyeColor = RGB(hex: 0x161618)
        shadowOpacity = 0.45
    case .dark:
        bgTop = RGB(hex: 0x18181B)
        bgBot = RGB(hex: 0x0A0A0C)
        cloverTop = RGB(hex: 0xFFFFFF)
        cloverBot = RGB(hex: 0xE2E2E7)
        eyeColor = RGB(hex: 0x111113)
        shadowOpacity = 0.55
    case .tinted:
        bgTop = RGB(hex: 0x000000)
        bgBot = RGB(hex: 0x000000)
        cloverTop = RGB(hex: 0xFFFFFF)
        cloverBot = RGB(hex: 0xDCDCE0)
        eyeColor = RGB(hex: 0x000000)
        shadowOpacity = 0.0
    }

    let leftEyeX = halfSize - 58.0
    let rightEyeX = halfSize + 58.0
    let eyeY = halfSize
    let cloverTopY = halfSize - targetWidthPx * 0.5
    let cloverBotY = halfSize + targetWidthPx * 0.5

    for y in 0..<size {
        let fy = Double(y) + 0.5
        let bgT = Double(y) / Double(size - 1)
        let bg = bgTop.mixed(with: bgBot, t: bgT)
        let cloverT = max(0.0, min(1.0, (fy - cloverTopY) / max(1.0, cloverBotY - cloverTopY)))
        let bodyCol = cloverTop.mixed(with: cloverBot, t: cloverT)
        let rowOffset = y * size
        let shadowY = y - 18

        for x in 0..<size {
            let fx = Double(x) + 0.5
            let cAlpha = cloverMask[rowOffset + x]

            // Dual upright pill eyes (60x134, rx:30, center spacing 116px)
            let dEyeL = pillEyeSDF(px: fx, py: fy, cx: leftEyeX, cy: eyeY)
            let dEyeR = pillEyeSDF(px: fx, py: fy, cx: rightEyeX, cy: eyeY)
            let dEye = min(dEyeL, dEyeR)
            let eyeAlpha = smoothstep(0.85, -0.85, dEye)

            let outR: Double
            let outG: Double
            let outB: Double
            let outA: Double

            if variant == .tinted {
                // Transparent background, monochrome clover silhouette, 100% transparent eye cutout.
                let finalAlpha = cAlpha * (1.0 - eyeAlpha)
                outR = bodyCol.r * finalAlpha
                outG = bodyCol.g * finalAlpha
                outB = bodyCol.b * finalAlpha
                outA = finalAlpha
            } else {
                // Opaque background + contact shadow (dy: 18, blur: 20) + clover + dark eyes.
                let shVal = (shadowY >= 0 && shadowY < size) ? shadowMask[shadowY * size + x] : 0.0
                let shA = shVal * shadowOpacity
                let underR = bg.r * (1.0 - shA)
                let underG = bg.g * (1.0 - shA)
                let underB = bg.b * (1.0 - shA)

                let cloverWithEyesR = bodyCol.r * (1.0 - eyeAlpha) + eyeColor.r * eyeAlpha
                let cloverWithEyesG = bodyCol.g * (1.0 - eyeAlpha) + eyeColor.g * eyeAlpha
                let cloverWithEyesB = bodyCol.b * (1.0 - eyeAlpha) + eyeColor.b * eyeAlpha

                outR = underR * (1.0 - cAlpha) + cloverWithEyesR * cAlpha
                outG = underG * (1.0 - cAlpha) + cloverWithEyesG * cAlpha
                outB = underB * (1.0 - cAlpha) + cloverWithEyesB * cAlpha
                outA = 1.0
            }

            let idx = (rowOffset + x) * 4
            pixels[idx] = UInt8(max(0, min(255, Int((outR * 255.0).rounded()))))
            pixels[idx + 1] = UInt8(max(0, min(255, Int((outG * 255.0).rounded()))))
            pixels[idx + 2] = UInt8(max(0, min(255, Int((outB * 255.0).rounded()))))
            pixels[idx + 3] = variant.hasAlphaChannel ? UInt8(max(0, min(255, Int((outA * 255.0).rounded())))) : 255
        }
    }

    let bitmapInfo: CGBitmapInfo = variant.hasAlphaChannel
        ? CGBitmapInfo(rawValue: CGImageAlphaInfo.premultipliedLast.rawValue)
        : CGBitmapInfo(rawValue: CGImageAlphaInfo.noneSkipLast.rawValue)

    guard let provider = CGDataProvider(data: Data(pixels) as CFData),
          let cgImage = CGImage(
            width: size,
            height: size,
            bitsPerComponent: 8,
            bitsPerPixel: 32,
            bytesPerRow: bytesPerRow,
            space: colorSpace,
            bitmapInfo: bitmapInfo,
            provider: provider,
            decode: nil,
            shouldInterpolate: false,
            intent: .defaultIntent
          ) else {
        throw NSError(domain: "FairyIconGen", code: 1, userInfo: [NSLocalizedDescriptionKey: "Failed to build CGImage"])
    }

    guard let dest = CGImageDestinationCreateWithURL(outputURL as CFURL, UTType.png.identifier as CFString, 1, nil) else {
        throw NSError(domain: "FairyIconGen", code: 2, userInfo: [NSLocalizedDescriptionKey: "Failed to create PNG destination"])
    }
    CGImageDestinationAddImage(dest, cgImage, nil)
    guard CGImageDestinationFinalize(dest) else {
        throw NSError(domain: "FairyIconGen", code: 3, userInfo: [NSLocalizedDescriptionKey: "Failed to finalize PNG"])
    }
}

func verifyGeneratedIcon(url: URL, expectAlpha: Bool) throws {
    guard let src = CGImageSourceCreateWithURL(url as CFURL, nil),
          let img = CGImageSourceCreateImageAtIndex(src, 0, nil) else {
        throw NSError(domain: "FairyIconGen", code: 10, userInfo: [NSLocalizedDescriptionKey: "Failed to reload \(url.lastPathComponent)"])
    }
    guard img.width == 1024 && img.height == 1024 else {
        throw NSError(domain: "FairyIconGen", code: 11, userInfo: [NSLocalizedDescriptionKey: "Unexpected size \(img.width)x\(img.height)"])
    }
    let alpha = img.alphaInfo
    let hasAlpha = !(alpha == .none || alpha == .noneSkipFirst || alpha == .noneSkipLast)
    guard hasAlpha == expectAlpha else {
        throw NSError(domain: "FairyIconGen", code: 12, userInfo: [NSLocalizedDescriptionKey: "\(url.lastPathComponent) alpha mismatch: got \(alpha.rawValue), expectAlpha=\(expectAlpha)"])
    }
}

let scriptURL = URL(fileURLWithPath: CommandLine.arguments[0]).standardizedFileURL
let iosDir = scriptURL.deletingLastPathComponent().deletingLastPathComponent()
let appIconSetDir = iosDir
    .appendingPathComponent("FairyApp/Resources/Assets.xcassets/AppIcon.appiconset", isDirectory: true)

try FileManager.default.createDirectory(at: appIconSetDir, withIntermediateDirectories: true)

print("Generating Fairy iOS 18 Obsidian Clover AppIcon assets...")
print(String(format: "  Rotated clover visual width: %.1f%% (%.1f px)", (targetWidthPx / sizeD) * 100.0, targetWidthPx))

let cloverMask = createCloverAlphaMask(width: size, height: size)
let shadowMask = gaussianBlur(cloverMask, width: size, height: size, radius: 20.0)

for variant in [IconVariant.standard, .dark, .tinted] {
    let outURL = appIconSetDir.appendingPathComponent(variant.filename)
    try renderIcon(variant: variant, cloverMask: cloverMask, shadowMask: shadowMask, outputURL: outURL)
    try verifyGeneratedIcon(url: outURL, expectAlpha: variant.hasAlphaChannel)
    print("  ✓ \(variant.filename) (1024x1024, alpha=\(variant.hasAlphaChannel))")
}

let contentsJSON = """
{
  "images" : [
    {
      "filename" : "AppIcon-Standard.png",
      "idiom" : "universal",
      "platform" : "ios",
      "size" : "1024x1024"
    },
    {
      "appearances" : [
        {
          "appearance" : "luminosity",
          "value" : "dark"
        }
      ],
      "filename" : "AppIcon-Dark.png",
      "idiom" : "universal",
      "platform" : "ios",
      "size" : "1024x1024"
    },
    {
      "appearances" : [
        {
          "appearance" : "luminosity",
          "value" : "tinted"
        }
      ],
      "filename" : "AppIcon-Tinted.png",
      "idiom" : "universal",
      "platform" : "ios",
      "size" : "1024x1024"
    }
  ],
  "info" : {
    "author" : "xcode",
    "version" : 1
  }
}
"""
try Data(contentsJSON.utf8).write(to: appIconSetDir.appendingPathComponent("Contents.json"))
print("  ✓ AppIcon.appiconset/Contents.json written")
