import AppKit
import CoreGraphics
import Foundation
import QuartzCore

// MARK: - Pure Stage 4 Quadratic Bézier Trajectory Math

/// Deterministic Stage 4 fly-back trajectory & timing calculator.
public enum QuickChatFlyBackTrajectory: Sendable {
    public static let minDuration: TimeInterval = 0.28
    public static let maxDuration: TimeInterval = 0.34
    public static let reduceMotionFadeDuration: TimeInterval = 0.12
    public static let spriteSize: CGFloat = 36.0
    public static let windowPadding: CGFloat = 64.0

    /// Scales flight duration gently with travel distance, clamped strictly within `[0.28s, 0.34s]`.
    public static func duration(from start: CGPoint, to end: CGPoint) -> TimeInterval {
        let distance = hypot(end.x - start.x, end.y - start.y)
        let scaled = 0.28 + Double(min(1.0, distance / 1800.0)) * 0.06
        return min(maxDuration, max(minDuration, scaled))
    }

    /// Computes the safe ceiling Y across screens containing either `start` or `end`,
    /// falling back to the highest screen top so cross-screen arcs never clip against a lower display.
    public static func resolvedScreenTopLimit(
        from start: CGPoint,
        to end: CGPoint,
        screenFrames: [CGRect]
    ) -> CGFloat? {
        let relevantTops = screenFrames
            .filter { $0.contains(end) || $0.contains(start) }
            .map(\.maxY)
        return relevantTops.max() ?? screenFrames.map(\.maxY).max()
    }

    /// Computes an upward-arching quadratic Bézier control point `P1` between `P0` and `P2`,
    /// clamped beneath `screenTopLimit` so the sprite never clips above the menu bar.
    public static func controlPoint(
        from start: CGPoint,
        to end: CGPoint,
        screenTopLimit: CGFloat? = nil
    ) -> CGPoint {
        let distance = hypot(end.x - start.x, end.y - start.y)
        let lift = min(72.0, max(40.0, distance * 0.16))
        let x = start.x + (end.x - start.x) * 0.38
        var y = max(start.y, end.y) + lift
        if let top = screenTopLimit {
            y = min(y, top - 8.0)
        }
        return CGPoint(x: x, y: y)
    }

    /// Evaluates quadratic Bézier curve `B(t)` for `t ∈ [0, 1]`.
    public static func point(at t: CGFloat, p0: CGPoint, p1: CGPoint, p2: CGPoint) -> CGPoint {
        let clamped = min(1, max(0, t))
        let inv = 1 - clamped
        let x = inv * inv * p0.x + 2 * inv * clamped * p1.x + clamped * clamped * p2.x
        let y = inv * inv * p0.y + 2 * inv * clamped * p1.y + clamped * clamped * p2.y
        return CGPoint(x: x, y: y)
    }

    /// Computes the bounding window frame encompassing `P0`, `P1`, `P2` plus `windowPadding`.
    public static func boundingWindowFrame(
        p0: CGPoint,
        p1: CGPoint,
        p2: CGPoint,
        padding: CGFloat = QuickChatFlyBackTrajectory.windowPadding
    ) -> CGRect {
        let minX = min(p0.x, min(p1.x, p2.x)) - padding
        let maxX = max(p0.x, max(p1.x, p2.x)) + padding
        let minY = min(p0.y, min(p1.y, p2.y)) - padding
        let maxY = max(p0.y, max(p1.y, p2.y)) + padding
        return CGRect(
            x: floor(minX),
            y: floor(minY),
            width: max(120, ceil(maxX - minX)),
            height: max(120, ceil(maxY - minY))
        )
    }
}

// MARK: - Stage 4 Click-Through Fly-Back Animator

/// Animates the static cached `28×28pt` 3D Bot avatar along a smooth upward-arching quadratic Bézier
/// curve from QuickChat's dismiss origin into Fairy's macOS menu bar `NSStatusItem` anchor.
///
/// Guarantees:
/// - Click-through (`ignoresMouseEvents = true`) temporary `NSPanel` at `level = .statusBar + 1`
///   so the user's cursor is unblocked immediately upon dismiss.
/// - Monotonic `flyBackGeneration`: invoking `cancelInFlight()` (e.g., when re-pressing the global
///   hotkey mid-flight) tears down the flight panel instantaneously with zero blocking.
/// - Respects `FairyAccessibility.shouldReduceMotion` (skips arc flight, executes clean `0.12s` fade).
@MainActor
public final class QuickChatFlyBackAnimator {
    public private(set) var flyBackGeneration: UInt64 = 0
    public private(set) var isAnimating: Bool = false
    public private(set) var lastFlightUsedReduceMotion: Bool = false
    public private(set) var lastFlightOrigin: CGPoint?
    public private(set) var lastFlightTarget: CGPoint?

    private var flightPanel: NSPanel?
    private var completionTimerTask: Task<Void, Never>?

    public var activeFlightWindowID: CGWindowID? {
        guard let panel = flightPanel, panel.isVisible, panel.windowNumber > 0 else { return nil }
        return CGWindowID(panel.windowNumber)
    }

    public init() {}

    deinit {
        completionTimerTask?.cancel()
    }

    /// Cancels any active flight animation and destroys the temporary flight panel immediately.
    public func cancelInFlight() {
        flyBackGeneration &+= 1
        completionTimerTask?.cancel()
        completionTimerTask = nil
        isAnimating = false
        tearDownFlightPanel()
    }

    /// Runs the Stage 4 status-bar fly-back animation.
    public func flyBack(
        from startPoint: CGPoint,
        to targetPoint: CGPoint,
        avatarImage: NSImage,
        reduceMotionOverride: Bool? = nil,
        onArrival: (@MainActor () -> Void)? = nil,
        onComplete: (@MainActor () -> Void)? = nil
    ) {
        cancelInFlight()
        flyBackGeneration &+= 1
        let gen = flyBackGeneration

        let reduceMotion = reduceMotionOverride ?? FairyAccessibility.shouldReduceMotion
        lastFlightUsedReduceMotion = reduceMotion
        lastFlightOrigin = startPoint
        lastFlightTarget = targetPoint
        isAnimating = true

        if reduceMotion {
            let fadeDuration = QuickChatFlyBackTrajectory.reduceMotionFadeDuration
            completionTimerTask = Task { @MainActor [weak self] in
                try? await Task.sleep(nanoseconds: UInt64(fadeDuration * 1_000_000_000))
                guard let self, self.flyBackGeneration == gen else { return }
                self.isAnimating = false
                self.completionTimerTask = nil
                onArrival?()
                onComplete?()
            }
            return
        }

        let topLimit = QuickChatFlyBackTrajectory.resolvedScreenTopLimit(
            from: startPoint,
            to: targetPoint,
            screenFrames: NSScreen.screens.map(\.frame)
        )
        let control = QuickChatFlyBackTrajectory.controlPoint(
            from: startPoint,
            to: targetPoint,
            screenTopLimit: topLimit
        )
        let panelFrame = QuickChatFlyBackTrajectory.boundingWindowFrame(
            p0: startPoint,
            p1: control,
            p2: targetPoint
        )

        let panel = NSPanel(
            contentRect: panelFrame,
            styleMask: [.borderless, .nonactivatingPanel],
            backing: .buffered,
            defer: false
        )
        panel.isOpaque = false
        panel.backgroundColor = .clear
        panel.hasShadow = false
        panel.ignoresMouseEvents = true
        panel.hidesOnDeactivate = false
        panel.isReleasedWhenClosed = false
        panel.level = NSWindow.Level(rawValue: NSWindow.Level.statusBar.rawValue + 1)
        panel.collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary, .ignoresCycle]

        let hostView = NSView(frame: NSRect(origin: .zero, size: panelFrame.size))
        hostView.wantsLayer = true
        hostView.layer?.backgroundColor = NSColor.clear.cgColor
        panel.contentView = hostView

        let localStart = CGPoint(x: startPoint.x - panelFrame.minX, y: startPoint.y - panelFrame.minY)
        let localControl = CGPoint(x: control.x - panelFrame.minX, y: control.y - panelFrame.minY)
        let localEnd = CGPoint(x: targetPoint.x - panelFrame.minX, y: targetPoint.y - panelFrame.minY)

        let spriteSize = QuickChatFlyBackTrajectory.spriteSize
        let spriteLayer = CALayer()
        spriteLayer.bounds = CGRect(x: 0, y: 0, width: spriteSize, height: spriteSize)
        spriteLayer.position = localStart
        spriteLayer.contentsGravity = .resizeAspect
        spriteLayer.contentsScale = NSScreen.screens.map(\.backingScaleFactor).max() ?? 2.0
        spriteLayer.contents = avatarImage.cgImage(forProposedRect: nil, context: nil, hints: nil)
        spriteLayer.shadowColor = NSColor(calibratedWhite: 0, alpha: 0.22).cgColor
        spriteLayer.shadowOpacity = 1.0
        spriteLayer.shadowRadius = 4.0
        spriteLayer.shadowOffset = CGSize(width: 0, height: -2.0)
        hostView.layer?.addSublayer(spriteLayer)

        self.flightPanel = panel
        panel.orderFrontRegardless()

        let duration = QuickChatFlyBackTrajectory.duration(from: startPoint, to: targetPoint)
        let timing = CAMediaTimingFunction(controlPoints: 0.22, 1.0, 0.36, 1.0)

        let path = CGMutablePath()
        path.move(to: localStart)
        path.addQuadCurve(to: localEnd, control: localControl)

        let positionAnim = CAKeyframeAnimation(keyPath: "position")
        positionAnim.path = path
        positionAnim.duration = duration
        positionAnim.timingFunction = timing
        positionAnim.calculationMode = .paced

        let scaleAnim = CAKeyframeAnimation(keyPath: "transform.scale")
        scaleAnim.values = [1.0, 1.08, 0.42]
        scaleAnim.keyTimes = [0.0, 0.18, 1.0]
        scaleAnim.duration = duration
        scaleAnim.timingFunction = timing

        let opacityAnim = CAKeyframeAnimation(keyPath: "opacity")
        opacityAnim.values = [1.0, 1.0, 0.0]
        opacityAnim.keyTimes = [0.0, 0.76, 1.0]
        opacityAnim.duration = duration
        opacityAnim.timingFunction = CAMediaTimingFunction(name: .easeIn)

        let group = CAAnimationGroup()
        group.animations = [positionAnim, scaleAnim, opacityAnim]
        group.duration = duration
        group.fillMode = .forwards
        group.isRemovedOnCompletion = false

        spriteLayer.position = localEnd
        spriteLayer.opacity = 0.0
        spriteLayer.add(group, forKey: "quickchatFlyBack")

        // Deterministic completion timer guarantees cleanup even in headless/offscreen environments.
        let finishNanos = UInt64((duration + 0.02) * 1_000_000_000)
        completionTimerTask = Task { @MainActor [weak self] in
            try? await Task.sleep(nanoseconds: finishNanos)
            guard let self, self.flyBackGeneration == gen else { return }
            self.isAnimating = false
            self.completionTimerTask = nil
            self.tearDownFlightPanel()
            onArrival?()
            onComplete?()
        }
    }

    private func tearDownFlightPanel() {
        if let panel = flightPanel {
            panel.orderOut(nil)
            panel.close()
            flightPanel = nil
        }
    }
}
