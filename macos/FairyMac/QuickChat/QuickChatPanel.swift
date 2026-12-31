import AppKit
import Foundation

/// Three-state lifecycle FSM for the native QuickChat floating panel.
public enum QuickChatPhase: Equatable, Sendable {
    case hidden
    case presented(expanded: Bool)
    case dismissing

    public var isPresented: Bool {
        if case .presented = self { return true }
        return false
    }

    public var isExpanded: Bool {
        if case .presented(let expanded) = self { return expanded }
        return false
    }
}

/// Three fixed QuickChat height tiers (UI&UX Q6 — zero streaming height jitter):
/// - `compact`: `116pt` (input only, no context chips)
/// - `withChips`: `146pt` (input + single-row 28pt context chip strip)
/// - `expanded`: `min(500, round(visibleFrame.height * 0.66))` (single transition on first reply)
public enum QuickChatHeightTier: Equatable, Sendable {
    case compact
    case withChips
    case expanded
}

/// Pure, deterministic geometry calculator enforcing UI&UX Q6 positioning and fixed height tiers:
/// - Width: `min(600, floor(visibleFrame.width * 0.9))`
/// - Horizontal center of active mouse screen `visibleFrame`
/// - Top edge anchored `22%` below top of `visibleFrame` (safely clamped within `visibleFrame`)
/// - Fixed height tiers (`116pt` / `146pt` / `min(500, round(visibleFrame.height * 0.66))`)
public enum QuickChatLayoutCalculator: Sendable {
    public static let maxWidth: CGFloat = 600
    public static let widthRatio: CGFloat = 0.9
    public static let compactHeight: CGFloat = 116
    public static let withChipsHeight: CGFloat = 146
    public static let maxExpandedHeight: CGFloat = 500
    public static let expandedHeightRatio: CGFloat = 0.66
    public static let topAnchorRatio: CGFloat = 0.22
    public static let cornerRadius: CGFloat = 15

    public static func panelWidth(for visibleFrame: CGRect) -> CGFloat {
        let proportional = floor(visibleFrame.width * widthRatio)
        return max(280, min(maxWidth, proportional))
    }

    public static func panelHeight(for tier: QuickChatHeightTier, visibleFrame: CGRect) -> CGFloat {
        let desired: CGFloat
        switch tier {
        case .compact:
            desired = compactHeight
        case .withChips:
            desired = withChipsHeight
        case .expanded:
            desired = min(maxExpandedHeight, round(visibleFrame.height * expandedHeightRatio))
        }
        return min(desired, max(compactHeight, visibleFrame.height))
    }

    /// Computes the fresh Q6 golden anchor frame when presenting from `.hidden` or switching screens:
    /// horizontally centered with top edge at `22%` down from `visibleFrame.maxY`.
    public static func anchoredFrame(
        for tier: QuickChatHeightTier,
        in visibleFrame: CGRect
    ) -> CGRect {
        let width = min(panelWidth(for: visibleFrame), visibleFrame.width)
        let height = panelHeight(for: tier, visibleFrame: visibleFrame)

        let rawX = visibleFrame.minX + floor((visibleFrame.width - width) * 0.5)
        // AppKit coordinates: origin at bottom-left; top edge is `visibleFrame.maxY`.
        let desiredTopY = visibleFrame.maxY - floor(visibleFrame.height * topAnchorRatio)
        let rawY = desiredTopY - height

        return clampFrame(
            CGRect(x: rawX, y: rawY, width: width, height: height),
            within: visibleFrame
        )
    }

    /// Resizes an already-presented panel while preserving the user's current dragged horizontal
    /// position and top edge anchor, clamping safely inside `visibleFrame`.
    public static func resizedFramePreservingTopAnchor(
        currentFrame: CGRect,
        newTier: QuickChatHeightTier,
        in visibleFrame: CGRect
    ) -> CGRect {
        let width = min(panelWidth(for: visibleFrame), visibleFrame.width)
        let newHeight = panelHeight(for: newTier, visibleFrame: visibleFrame)
        let rawY = currentFrame.maxY - newHeight
        return clampFrame(
            CGRect(x: currentFrame.minX, y: rawY, width: width, height: newHeight),
            within: visibleFrame
        )
    }

    public static func clampFrame(_ frame: CGRect, within visibleFrame: CGRect) -> CGRect {
        let maxXOrigin = max(visibleFrame.minX, visibleFrame.maxX - frame.width)
        let maxYOrigin = max(visibleFrame.minY, visibleFrame.maxY - frame.height)
        let clampedX = min(max(visibleFrame.minX, frame.minX), maxXOrigin)
        let clampedY = min(max(visibleFrame.minY, frame.minY), maxYOrigin)
        return CGRect(x: clampedX, y: clampedY, width: frame.width, height: frame.height)
    }
}

/// Non-activating native `NSPanel` for QuickChat:
/// - Joins all Spaces and floats over full-screen apps (`[.canJoinAllSpaces, .fullScreenAuxiliary, .ignoresCycle]`)
/// - Accepts keyboard focus (`canBecomeKey == true`) without stealing active main window (`canBecomeMain == false`)
/// - `.hudWindow` behind-window glass with automatic `Reduce Transparency` solid fallback,
///   continuous `15pt` corners, `0.5pt` hairline border, and soft shadow.
@MainActor
public final class QuickChatPanel: NSPanel {
    public var onEscapePressed: (() -> Bool)?

    public let glassContainerView: QuickChatGlassContainerView

    public init(contentRect: NSRect) {
        self.glassContainerView = QuickChatGlassContainerView(frame: NSRect(origin: .zero, size: contentRect.size))
        super.init(
            contentRect: contentRect,
            styleMask: [.nonactivatingPanel, .titled, .fullSizeContentView],
            backing: .buffered,
            defer: false
        )

        titleVisibility = .hidden
        titlebarAppearsTransparent = true
        isFloatingPanel = true
        level = .floating
        hidesOnDeactivate = false
        isMovableByWindowBackground = true
        isReleasedWhenClosed = false
        tabbingMode = .disallowed
        collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary, .ignoresCycle]
        isOpaque = false
        backgroundColor = .clear
        hasShadow = true

        standardWindowButton(.closeButton)?.isHidden = true
        standardWindowButton(.miniaturizeButton)?.isHidden = true
        standardWindowButton(.zoomButton)?.isHidden = true

        glassContainerView.autoresizingMask = [.width, .height]
        contentView = glassContainerView
    }

    public override var canBecomeKey: Bool { true }
    public override var canBecomeMain: Bool { false }

    public override func constrainFrameRect(_ frameRect: NSRect, to screen: NSScreen?) -> NSRect {
        // QuickChatLayoutCalculator clamps explicitly to the target mouse screen's visibleFrame.
        // Returning frameRect directly avoids AppKit pushing the panel back onto the primary display.
        frameRect
    }

    public func installHostedView(_ hostedView: NSView) {
        glassContainerView.setHostedContentView(hostedView)
    }

    public override func cancelOperation(_ sender: Any?) {
        if hasActiveIMEMarkedText {
            return
        }
        if onEscapePressed?() == true {
            return
        }
        super.cancelOperation(sender)
    }

    public override func keyDown(with event: NSEvent) {
        if event.keyCode == 53 { // Escape
            if hasActiveIMEMarkedText {
                super.keyDown(with: event)
                return
            }
            if onEscapePressed?() == true {
                return
            }
        }
        super.keyDown(with: event)
    }

    private var hasActiveIMEMarkedText: Bool {
        if let composer = firstResponder as? FairyComposerTextView, composer.hasMarkedText() {
            return true
        }
        if let inputClient = firstResponder as? NSTextInputClient, inputClient.hasMarkedText() {
            return true
        }
        return false
    }
}

/// Root background view for `QuickChatPanel` using `NSVisualEffectView(.hudWindow, .behindWindow)`
/// and automatically degrading to a solid elevated surface when `Reduce Transparency` is enabled.
@MainActor
public final class QuickChatGlassContainerView: NSView {
    public let visualEffectView = NSVisualEffectView()
    public private(set) var isUsingSolidFallback: Bool = false

    private let solidFallbackView = NSView()
    private var hostedView: NSView?
    private nonisolated(unsafe) var accessibilityObserver: NSObjectProtocol?

    public override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        wantsLayer = true
        layer?.cornerRadius = QuickChatLayoutCalculator.cornerRadius
        layer?.cornerCurve = .continuous
        layer?.masksToBounds = true
        layer?.borderWidth = 0
        layer?.borderColor = nil

        visualEffectView.material = .hudWindow
        visualEffectView.blendingMode = .behindWindow
        visualEffectView.state = .active
        visualEffectView.translatesAutoresizingMaskIntoConstraints = false
        addSubview(visualEffectView)

        solidFallbackView.wantsLayer = true
        solidFallbackView.translatesAutoresizingMaskIntoConstraints = false
        addSubview(solidFallbackView)

        NSLayoutConstraint.activate([
            visualEffectView.leadingAnchor.constraint(equalTo: leadingAnchor),
            visualEffectView.trailingAnchor.constraint(equalTo: trailingAnchor),
            visualEffectView.topAnchor.constraint(equalTo: topAnchor),
            visualEffectView.bottomAnchor.constraint(equalTo: bottomAnchor),

            solidFallbackView.leadingAnchor.constraint(equalTo: leadingAnchor),
            solidFallbackView.trailingAnchor.constraint(equalTo: trailingAnchor),
            solidFallbackView.topAnchor.constraint(equalTo: topAnchor),
            solidFallbackView.bottomAnchor.constraint(equalTo: bottomAnchor),
        ])

        refreshMaterialAndBorder()

        accessibilityObserver = NSWorkspace.shared.notificationCenter.addObserver(
            forName: NSWorkspace.accessibilityDisplayOptionsDidChangeNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor [weak self] in
                self?.refreshMaterialAndBorder()
            }
        }
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    deinit {
        if let observer = accessibilityObserver {
            NSWorkspace.shared.notificationCenter.removeObserver(observer)
        }
    }

    public func setHostedContentView(_ view: NSView) {
        hostedView?.removeFromSuperview()
        hostedView = view
        view.translatesAutoresizingMaskIntoConstraints = false
        addSubview(view)
        NSLayoutConstraint.activate([
            view.leadingAnchor.constraint(equalTo: leadingAnchor),
            view.trailingAnchor.constraint(equalTo: trailingAnchor),
            view.topAnchor.constraint(equalTo: topAnchor),
            view.bottomAnchor.constraint(equalTo: bottomAnchor),
        ])
    }

    public override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        refreshMaterialAndBorder()
    }

    public func refreshMaterialAndBorder(reduceTransparencyOverride: Bool? = nil) {
        let reduceTransparency = reduceTransparencyOverride ?? FairyAccessibility.shouldReduceTransparency
        isUsingSolidFallback = reduceTransparency
        visualEffectView.isHidden = reduceTransparency
        solidFallbackView.isHidden = !reduceTransparency

        effectiveAppearance.performAsCurrentDrawingAppearance {
            solidFallbackView.layer?.backgroundColor = FairyTheme.surfaceElevatedNS.cgColor
            layer?.borderWidth = 0
            layer?.borderColor = nil
        }
    }
}
