import CoreGraphics
import CoreMedia
import Foundation
import ScreenCaptureKit

/// Pure multi-display coordinate conversion utilities for `ScreenCaptureKit` region cropping
/// and AppKit ↔ CoreGraphics / Accessibility coordinate translation.
///
/// Always pass `primaryScreenHeight` from `NSScreen.screens.first?.frame.height` (never `NSScreen.main`)
/// so secondary displays above, below, or left of the primary display (negative X/Y origins) convert accurately.
public enum ScreenCaptureCoordinateMath: Sendable {
    public static let defaultMaxLongEdgePixels: Double = 1920.0

    /// Converts an AppKit global point (bottom-left primary origin, Y up) into
    /// CoreGraphics / Accessibility global coordinates (top-left primary origin, Y down).
    public static func appKitPointToCG(_ point: CGPoint, primaryScreenHeight: CGFloat) -> CGPoint {
        CGPoint(x: point.x, y: primaryScreenHeight - point.y)
    }

    /// Converts an AppKit global rect into CoreGraphics / Accessibility global coordinates.
    public static func appKitRectToCG(_ rect: CGRect, primaryScreenHeight: CGFloat) -> CGRect {
        let std = rect.standardized
        return CGRect(
            x: std.origin.x,
            y: primaryScreenHeight - std.origin.y - std.height,
            width: std.width,
            height: std.height
        )
    }

    /// Converts a CoreGraphics / Accessibility global rect into AppKit global coordinates.
    public static func cgRectToAppKit(_ rect: CGRect, primaryScreenHeight: CGFloat) -> CGRect {
        let std = rect.standardized
        return CGRect(
            x: std.origin.x,
            y: primaryScreenHeight - std.origin.y - std.height,
            width: std.width,
            height: std.height
        )
    }

    /// Converts a global CoreGraphics rect into display-local top-left coordinates suitable for
    /// `SCStreamConfiguration.sourceRect`, subtracting `displayBounds.origin` and clamping strictly
    /// inside `[0, displayBounds.width] × [0, displayBounds.height]`.
    public static func displayLocalSourceRect(
        forCGRect globalCGRect: CGRect,
        displayBounds: CGRect
    ) -> CGRect {
        let std = globalCGRect.standardized
        let local = CGRect(
            x: std.minX - displayBounds.minX,
            y: std.minY - displayBounds.minY,
            width: std.width,
            height: std.height
        )
        let displayLocalFrame = CGRect(origin: .zero, size: displayBounds.size)
        let clamped = local.intersection(displayLocalFrame)
        guard !clamped.isNull, clamped.width > 0, clamped.height > 0 else {
            return .zero
        }
        return clamped
    }

    /// Converts an AppKit global rect directly into a display-local `SCStreamConfiguration.sourceRect`.
    public static func displayLocalSourceRect(
        forAppKitRect appKitRect: CGRect,
        primaryScreenHeight: CGFloat,
        displayBounds: CGRect
    ) -> CGRect {
        let cgRect = appKitRectToCG(appKitRect, primaryScreenHeight: primaryScreenHeight)
        return displayLocalSourceRect(forCGRect: cgRect, displayBounds: displayBounds)
    }

    /// Computes output pixel dimensions for `SCStreamConfiguration` given a display-local point rect
    /// and Retina backing scale, capping the longest edge to `maxLongEdgePixels` while preserving aspect ratio.
    public static func pixelDimensions(
        forLocalRect localRect: CGRect,
        backingScale: Double,
        maxLongEdgePixels: Double = ScreenCaptureCoordinateMath.defaultMaxLongEdgePixels
    ) -> (width: Int, height: Int) {
        let scale = backingScale > 0 ? backingScale : 1.0
        let rawW = max(1.0, Double(localRect.width) * scale)
        let rawH = max(1.0, Double(localRect.height) * scale)
        let longEdge = max(rawW, rawH)
        let cap = max(1.0, maxLongEdgePixels)
        let factor = longEdge > cap ? (cap / longEdge) : 1.0
        let width = max(1, Int((rawW * factor).rounded()))
        let height = max(1, Int((rawH * factor).rounded()))
        return (width, height)
    }
}

/// Requested capture region for `ScreenCaptureService`.
public enum ScreenCaptureRegion: Sendable, Equatable {
    case window(targetWindowID: CGWindowID)
    case full(displayID: CGDirectDisplayID? = nil)
    /// Crops a global CoreGraphics rect (`CGRect` in top-left global points) on `displayID`,
    /// explicitly excluding `excludingWindowIDs` (e.g., Fairy's Stage 1/2 picker & highlight overlays).
    case rect(_ rect: CGRect, displayID: CGDirectDisplayID, excludingWindowIDs: [CGWindowID] = [])
}

/// Actual region captured after any automatic window-to-full fallback.
public enum ScreenCaptureActualRegion: String, Sendable, Equatable {
    case window
    case full
    case rect
}

/// Result of a screen capture compressed within the `<= 500 KiB` image budget.
public struct ScreenCaptureResult: Sendable, Equatable {
    public let image: CompressedImage
    public let regionActual: ScreenCaptureActualRegion
    public let fallbackNote: String?

    public var data: Data { image.data }
    public var mediaType: String { image.mediaType }
    public var width: Int { image.width }
    public var height: Int { image.height }

    public init(
        image: CompressedImage,
        regionActual: ScreenCaptureActualRegion,
        fallbackNote: String? = nil
    ) {
        self.image = image
        self.regionActual = regionActual
        self.fallbackNote = fallbackNote
    }
}

/// Non-blocking macOS 14+ ScreenCaptureKit capture service protected by `SCKWatch`
/// circuit breaking, `ShareableContentCache` Single-Flight caching, silent TCC preflight,
/// and `ImageBudgetCompressor` (`<= 500 KiB`).
public final class ScreenCaptureService: Sendable {
    public typealias CaptureMode = ScreenCaptureRegion
    public typealias WindowCapturer = @Sendable (ShareableWindowInfo, ShareableContentSnapshot) async throws -> CGImage
    public typealias DisplayCapturer = @Sendable (ShareableDisplayInfo, ShareableContentSnapshot) async throws -> CGImage
    public typealias RectCapturer = @Sendable (CGRect, ShareableDisplayInfo, [CGWindowID], ShareableContentSnapshot) async throws -> CGImage

    public static let shared = ScreenCaptureService()

    private let watch: SCKWatch
    private let cache: ShareableContentCache
    private let preflightPermission: @Sendable () -> Bool
    private let maxBytes: Int
    private let windowCapturer: WindowCapturer
    private let displayCapturer: DisplayCapturer
    private let rectCapturer: RectCapturer

    public init(
        watch: SCKWatch = .shared,
        cache: ShareableContentCache = .shared,
        preflightPermission: @escaping @Sendable () -> Bool = { CGPreflightScreenCaptureAccess() },
        maxBytes: Int = ImageBudgetCompressor.defaultMaxBytes,
        windowCapturer: WindowCapturer? = nil,
        displayCapturer: DisplayCapturer? = nil,
        rectCapturer: RectCapturer? = nil
    ) {
        self.watch = watch
        self.cache = cache
        self.preflightPermission = preflightPermission
        self.maxBytes = maxBytes

        if let windowCapturer {
            self.windowCapturer = windowCapturer
        } else {
            self.windowCapturer = { windowInfo, snapshot in
                try await watch.withTimeoutCircuitBreaker(label: "capture_window") {
                    guard let scWindow = snapshot.scWindow(for: windowInfo.windowID) else {
                        throw ScreenCaptureError.captureFailed(
                            reason: "window \(windowInfo.windowID) is missing from SCShareableContent"
                        )
                    }
                    let filter = SCContentFilter(desktopIndependentWindow: scWindow)
                    let config = SCStreamConfiguration()
                    let scale = Self.backingScale(forDisplayContaining: windowInfo.frame)
                    config.width = max(1, Int((max(1, windowInfo.frame.width) * scale).rounded()))
                    config.height = max(1, Int((max(1, windowInfo.frame.height) * scale).rounded()))
                    config.showsCursor = false
                    config.capturesAudio = false
                    config.ignoreShadowsSingleWindow = true
                    config.minimumFrameInterval = CMTime(value: 1, timescale: 60)

                    return try await SCScreenshotManager.captureImage(
                        contentFilter: filter,
                        configuration: config
                    )
                }
            }
        }

        if let displayCapturer {
            self.displayCapturer = displayCapturer
        } else {
            self.displayCapturer = { displayInfo, snapshot in
                try await watch.withTimeoutCircuitBreaker(label: "capture_display") {
                    guard let scDisplay = snapshot.scDisplay(for: displayInfo.displayID) else {
                        throw ScreenCaptureError.noShareableDisplay
                    }
                    let filter = SCContentFilter(display: scDisplay, excludingWindows: [])
                    let config = SCStreamConfiguration()
                    let scale = Self.backingScale(for: displayInfo.displayID)
                    config.width = max(1, Int((Double(max(1, displayInfo.width)) * scale).rounded()))
                    config.height = max(1, Int((Double(max(1, displayInfo.height)) * scale).rounded()))
                    config.showsCursor = false
                    config.capturesAudio = false
                    config.minimumFrameInterval = CMTime(value: 1, timescale: 60)

                    return try await SCScreenshotManager.captureImage(
                        contentFilter: filter,
                        configuration: config
                    )
                }
            }
        }

        if let rectCapturer {
            self.rectCapturer = rectCapturer
        } else {
            self.rectCapturer = { localRect, displayInfo, excludingWindowIDs, snapshot in
                try await watch.withTimeoutCircuitBreaker(label: "capture_rect") {
                    guard let scDisplay = snapshot.scDisplay(for: displayInfo.displayID) else {
                        throw ScreenCaptureError.noShareableDisplay
                    }
                    let excludedSet = Set(excludingWindowIDs)
                    let excludedSCWindows: [SCWindow]
                    if excludedSet.isEmpty {
                        excludedSCWindows = []
                    } else {
                        excludedSCWindows = snapshot.rawContent?.windows.filter {
                            excludedSet.contains($0.windowID)
                        } ?? []
                    }
                    let filter = SCContentFilter(display: scDisplay, excludingWindows: excludedSCWindows)
                    let config = SCStreamConfiguration()
                    let scale = Self.backingScale(for: displayInfo.displayID)
                    let dims = ScreenCaptureCoordinateMath.pixelDimensions(
                        forLocalRect: localRect,
                        backingScale: scale
                    )
                    config.sourceRect = localRect
                    config.width = dims.width
                    config.height = dims.height
                    config.showsCursor = false
                    config.capturesAudio = false
                    config.minimumFrameInterval = CMTime(value: 1, timescale: 60)

                    return try await SCScreenshotManager.captureImage(
                        contentFilter: filter,
                        configuration: config
                    )
                }
            }
        }
    }

    /// Captures the requested window, display, or cropped display rect off the main thread
    /// and compresses the resulting image to `<= maxBytes`.
    ///
    /// - Never prompts for Screen Recording permission; throws `.permissionRequired` when
    ///   `CGPreflightScreenCaptureAccess()` returns `false`.
    /// - Automatically falls back from `.window` to `.full` when the target window is
    ///   unavailable, minimized, or non-capturable, recording `regionActual = .full` and
    ///   a structured `fallbackNote`.
    public func capture(region: ScreenCaptureRegion) async throws -> ScreenCaptureResult {
        guard preflightPermission() else {
            throw ScreenCaptureError.permissionRequired
        }

        switch region {
        case let .full(displayID):
            let rawImage = try await captureFullDisplay(displayID: displayID)
            let compressed = try ImageBudgetCompressor.compressToBudget(
                cgImage: rawImage,
                maxBytes: maxBytes
            )
            return ScreenCaptureResult(image: compressed, regionActual: .full, fallbackNote: nil)

        case let .rect(globalCGRect, displayID, excludingWindowIDs):
            var resolved = try await cache.display(id: displayID)
            if !excludingWindowIDs.isEmpty {
                let knownIDs: Set<CGWindowID>
                if let rawWindows = resolved.snapshot.rawContent?.windows {
                    knownIDs = Set(rawWindows.map(\.windowID))
                } else {
                    knownIDs = Set(resolved.snapshot.windows.map(\.windowID))
                }
                let missingExcluded = excludingWindowIDs.contains { !knownIDs.contains($0) }
                if missingExcluded {
                    await cache.invalidate()
                    resolved = try await cache.display(id: displayID)
                }
            }
            let liveDisplayBounds = resolved.snapshot.rawContent != nil
                ? CGDisplayBounds(resolved.display.displayID)
                : .zero
            let displayBounds = !liveDisplayBounds.isEmpty ? liveDisplayBounds : resolved.display.frame
            let localRect = ScreenCaptureCoordinateMath.displayLocalSourceRect(
                forCGRect: globalCGRect,
                displayBounds: displayBounds
            )
            guard localRect.width >= 1, localRect.height >= 1 else {
                throw ScreenCaptureError.captureFailed(
                    reason: "Requested capture rect does not intersect display \(resolved.display.displayID)."
                )
            }
            let rawImage: CGImage
            do {
                rawImage = try await rectCapturer(
                    localRect,
                    resolved.display,
                    excludingWindowIDs,
                    resolved.snapshot
                )
            } catch is CancellationError {
                throw CancellationError()
            } catch let error as ScreenCaptureError {
                if case .captureBusy = error {
                    throw error
                }
                await cache.invalidate()
                throw error
            } catch {
                await cache.invalidate()
                throw ScreenCaptureError.captureFailed(reason: error.localizedDescription)
            }
            let compressed = try ImageBudgetCompressor.compressToBudget(
                cgImage: rawImage,
                maxBytes: maxBytes,
                ladder: ImageBudgetCompressor.highResolutionRegionLadder
            )
            return ScreenCaptureResult(image: compressed, regionActual: .rect, fallbackNote: nil)

        case let .window(targetWindowID):
            do {
                if let resolved = try await cache.window(id: targetWindowID),
                   resolved.window.isOnScreen,
                   resolved.window.frame.width > 1,
                   resolved.window.frame.height > 1
                {
                    let rawImage = try await windowCapturer(resolved.window, resolved.snapshot)
                    let compressed = try ImageBudgetCompressor.compressToBudget(
                        cgImage: rawImage,
                        maxBytes: maxBytes
                    )
                    return ScreenCaptureResult(
                        image: compressed,
                        regionActual: .window,
                        fallbackNote: nil
                    )
                }
            } catch is CancellationError {
                throw CancellationError()
            } catch let error as ScreenCaptureError {
                switch error {
                case .permissionRequired, .captureBusy, .compressionFailed:
                    throw error
                case .noShareableDisplay, .captureFailed:
                    await cache.invalidate()
                }
            } catch {
                await cache.invalidate()
            }

            let fallbackImage = try await captureFullDisplay(displayID: nil)
            let compressed = try ImageBudgetCompressor.compressToBudget(
                cgImage: fallbackImage,
                maxBytes: maxBytes
            )
            return ScreenCaptureResult(
                image: compressed,
                regionActual: .full,
                fallbackNote: "Target window \(targetWindowID) was unavailable or not capturable; fell back to full display capture."
            )
        }
    }

    private func captureFullDisplay(displayID: CGDirectDisplayID?) async throws -> CGImage {
        let resolved = try await cache.display(id: displayID)
        do {
            return try await displayCapturer(resolved.display, resolved.snapshot)
        } catch is CancellationError {
            throw CancellationError()
        } catch let error as ScreenCaptureError {
            if case .captureBusy = error {
                throw error
            }
            await cache.invalidate()
            throw error
        } catch {
            await cache.invalidate()
            throw ScreenCaptureError.captureFailed(reason: error.localizedDescription)
        }
    }

    /// Thread-safe display backing scale lookup via CoreGraphics (avoids `@MainActor` `NSScreen`).
    private static func backingScale(for displayID: CGDirectDisplayID) -> Double {
        guard let mode = CGDisplayCopyDisplayMode(displayID), mode.width > 0 else {
            return 1.0
        }
        let scale = Double(mode.pixelWidth) / Double(mode.width)
        return scale > 0 ? scale : 1.0
    }

    private static func backingScale(forDisplayContaining frame: CGRect) -> Double {
        let center = CGPoint(x: frame.midX, y: frame.midY)
        var displayID: CGDirectDisplayID = CGMainDisplayID()
        var count: UInt32 = 0
        if CGGetDisplaysWithPoint(center, 1, &displayID, &count) == .success, count > 0 {
            return backingScale(for: displayID)
        }
        return backingScale(for: CGMainDisplayID())
    }
}
