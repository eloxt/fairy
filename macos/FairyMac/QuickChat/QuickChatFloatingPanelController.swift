import AppKit
import FairyCore
import Foundation
import Observation
import QuartzCore
import SwiftUI

// MARK: - Stage 2 & 3 Pure Placement & Morph Geometry

/// Deterministic screen-clamped geometry for QuickChat V2.0 Stage 2 (Liquid Glass input capsule)
/// and Stage 3 (resizable floating mini chat window).
public enum QuickChatFloatingLayout: Sendable {
    public static let capsuleDefaultWidth: CGFloat = 400
    public static let capsuleMinWidth: CGFloat = 380
    public static let capsuleMaxWidth: CGFloat = 420
    public static let capsuleSingleLineHeight: CGFloat = 52
    public static let capsuleMaxHeight: CGFloat = 110
    public static let capsuleSingleLineRadius: CGFloat = 26
    public static let capsuleMultiLineRadius: CGFloat = 20
    public static let capsuleAnchorGap: CGFloat = 10
    /// Minimum vertical gap when anchoring below a locked rect carrying the `28×28pt` bottom-edge docked sprite
    /// (`14pt` half-sprite overhang + `8pt` visual clearance = `22pt`, zero overlap: UI-P0-1).
    public static let capsuleBelowDockedAvatarGap: CGFloat = 22
    public static let screenSafeMargin: CGFloat = 16

    public static let miniChatDefaultSize = CGSize(width: 420, height: 540)
    public static let miniChatMinSize = CGSize(width: 360, height: 400)
    public static let miniChatMaxSize = CGSize(width: 640, height: 820)
    public static let miniChatCornerRadius: CGFloat = 22
    public static let miniChatTopChromeHeight: CGFloat = 56
    public static let miniChatMorphDuration: TimeInterval = 0.26

    /// Computes Stage 2 capsule frame:
    /// - When `pickedAppKitRect` is present: anchors `10pt` below picked rect (horizontally centered/aligned);
    ///   flips `10pt` above if space below is insufficient; if picked rect covers nearly the entire screen,
    ///   anchors inside bottom-center (`visibleFrame.minY + 72`).
    /// - When `pickedAppKitRect == nil` (keyboard direct-type escape hatch): horizontally centered, `22%` below top.
    /// - Always strictly clamped within `visibleFrame.insetBy(dx: 16, dy: 16)`.
    public static func capsuleFrame(
        anchoredTo pickedAppKitRect: CGRect?,
        size: CGSize = CGSize(width: capsuleDefaultWidth, height: capsuleSingleLineHeight),
        in visibleFrame: CGRect
    ) -> CGRect {
        let safe = visibleFrame.insetBy(dx: screenSafeMargin, dy: screenSafeMargin)
        let effectiveSafe = (safe.width >= 200 && safe.height >= 80) ? safe : visibleFrame
        let w = min(size.width, effectiveSafe.width)
        let h = min(size.height, effectiveSafe.height)

        guard let picked = pickedAppKitRect else {
            let rawX = effectiveSafe.minX + floor((effectiveSafe.width - w) * 0.5)
            let desiredTopY = visibleFrame.maxY - floor(visibleFrame.height * 0.22)
            let rawY = desiredTopY - h
            return clamp(CGRect(x: rawX, y: rawY, width: w, height: h), within: effectiveSafe)
        }

        let coversNearlyFullScreen = picked.height >= visibleFrame.height * 0.82
        let rawX = picked.midX - w * 0.5
        let rawY: CGFloat

        if coversNearlyFullScreen {
            rawY = visibleFrame.minY + 72
        } else if picked.minY - capsuleBelowDockedAvatarGap - h >= effectiveSafe.minY {
            // Prefer 22pt below the locked selection (14pt docked sprite half-overhang + 8pt clear gap: UI-P0-1)
            rawY = picked.minY - capsuleBelowDockedAvatarGap - h
        } else if picked.maxY + capsuleAnchorGap + h <= effectiveSafe.maxY {
            // Flip 10pt above the selection
            rawY = picked.maxY + capsuleAnchorGap
        } else {
            rawY = visibleFrame.minY + 72
        }

        return clamp(CGRect(x: rawX, y: rawY, width: w, height: h), within: effectiveSafe)
    }

    /// Computes Stage 3 mini chat target frame morphing smoothly from `capsuleFrame`,
    /// preserving bottom-center alignment where possible and clamping strictly within `visibleFrame.insetBy(dx: 16, dy: 16)`.
    public static func miniChatFrame(
        morphingFrom capsuleFrame: CGRect,
        targetSize: CGSize = miniChatDefaultSize,
        in visibleFrame: CGRect
    ) -> CGRect {
        let safe = visibleFrame.insetBy(dx: screenSafeMargin, dy: screenSafeMargin)
        let effectiveSafe = (safe.width >= miniChatMinSize.width && safe.height >= miniChatMinSize.height)
            ? safe
            : visibleFrame
        let w = min(max(miniChatMinSize.width, targetSize.width), min(miniChatMaxSize.width, effectiveSafe.width))
        let h = min(max(miniChatMinSize.height, targetSize.height), min(miniChatMaxSize.height, effectiveSafe.height))

        let rawX = capsuleFrame.midX - w * 0.5
        let rawY = capsuleFrame.minY
        return clamp(CGRect(x: rawX, y: rawY, width: w, height: h), within: effectiveSafe)
    }

    public static func clamp(_ rect: CGRect, within bounds: CGRect) -> CGRect {
        let maxX = max(bounds.minX, bounds.maxX - rect.width)
        let maxY = max(bounds.minY, bounds.maxY - rect.height)
        let x = min(max(bounds.minX, rect.minX), maxX)
        let y = min(max(bounds.minY, rect.minY), maxY)
        return CGRect(x: floor(x), y: floor(y), width: rect.width, height: rect.height)
    }
}

// MARK: - Stage 2 Context Display Model

public struct QuickChatCapsuleContextDisplay: Equatable {
    public let appIcon: NSImage?
    public let thumbnailImage: NSImage?
    public let appName: String
    public let snippet: String
    public let isCustomRegion: Bool
    public let isProtected: Bool
    public let isCapturingScreenshot: Bool
    public let captureNoticeText: String?

    public init(
        appIcon: NSImage? = nil,
        thumbnailImage: NSImage? = nil,
        appName: String = "",
        snippet: String = "",
        isCustomRegion: Bool = false,
        isProtected: Bool = false,
        isCapturingScreenshot: Bool = false,
        captureNoticeText: String? = nil
    ) {
        self.appIcon = appIcon
        self.thumbnailImage = thumbnailImage
        self.appName = appName
        self.snippet = snippet
        self.isCustomRegion = isCustomRegion
        self.isProtected = isProtected
        self.isCapturingScreenshot = isCapturingScreenshot
        self.captureNoticeText = captureNoticeText
    }

    public var tooltipText: String {
        if let notice = captureNoticeText, !notice.isEmpty {
            return notice
        }
        if !appName.isEmpty && !snippet.isEmpty {
            return "\(appName) · \(snippet)"
        }
        return !appName.isEmpty ? appName : snippet
    }
}

// MARK: - Stage 2 Native Liquid Glass Single-Line Input Capsule

/// Pure AppKit Stage 2 floating Liquid Glass capsule (`400 × 52pt`, `r26`, growing to `110pt r20` on `Shift+Return`):
/// - Left (`30×30pt r8`, shown ONLY when screen context is bound): real App icon or cropped region thumbnail
///   with `0.5pt hairlineSubtle` border, tooltip, and hover `14×14` `×` clear button.
/// - Center: transparent borderless IME-safe `FairyComposerTextView` (`14.5pt Regular`).
/// - Right (`32×32pt` circular monochrome send button): solid `#171717 / #F2F2F2` + inverted `arrow.up` when ready,
///   muted disabled state when empty & no screenshot; zero voice/waveform buttons!
@MainActor
public final class QuickChatCapsuleView: NSView {
    public var onSubmit: ((String) -> Void)?
    public var onTextChanged: ((String) -> Void)?
    public var onPreferredHeightChanged: ((CGFloat) -> Void)?
    public var onClearContext: (() -> Void)?
    public var onEscapePressed: (() -> Void)?

    public let textView = FairyComposerTextView()
    public private(set) var currentCornerRadius: CGFloat = QuickChatFloatingLayout.capsuleSingleLineRadius
    public private(set) var isUsingLiquidGlass: Bool = false
    public private(set) var isUsingSolidFallback: Bool = false

    private let surfaceContainer = NSView()
    private let visualEffectView = NSVisualEffectView()
    private var glassEffectView: NSView?
    private let contentHost = NSView()

    private let contextSlotView = NSView()
    private let contextImageView = NSImageView()
    private let clearContextButton = NSButton(frame: .zero)
    private var contextTrackingArea: NSTrackingArea?
    private var isContextHovered: Bool = false

    private let textScrollView = NSScrollView()
    private let sendButton = QuickChatCircularSendButton(frame: .zero)

    private var contextDisplay: QuickChatCapsuleContextDisplay?
    private var hasReadyScreenshot: Bool = false
    private var isSubmitting: Bool = false
    private var isSendHovered: Bool = false
    private var isSendPressed: Bool = false
    private var botDisplayName: String = "Fairy"
    private let l10n: LanguageCoordinator
    private nonisolated(unsafe) var accessibilityObserver: NSObjectProtocol?

    // Internal test hooks
    var contextSlotViewForTesting: NSView { contextSlotView }
    var sendButtonForTesting: NSButton { sendButton }
    var clearContextButtonForTesting: NSButton { clearContextButton }
    var hasContextDisplayForTesting: Bool { contextDisplay != nil }

    public init(l10n: LanguageCoordinator, frame: NSRect = NSRect(x: 0, y: 0, width: 400, height: 52)) {
        self.l10n = l10n
        super.init(frame: frame)
        wantsLayer = true
        layer?.masksToBounds = false
        setupHierarchy()

        accessibilityObserver = NSWorkspace.shared.notificationCenter.addObserver(
            forName: NSWorkspace.accessibilityDisplayOptionsDidChangeNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor [weak self] in
                self?.refreshChrome()
            }
        }
    }

    deinit {
        if let observer = accessibilityObserver {
            NSWorkspace.shared.notificationCenter.removeObserver(observer)
        }
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    public override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        refreshChrome()
        updateSendButtonAppearance()
    }

    public override func layout() {
        super.layout()
        surfaceContainer.frame = bounds
        visualEffectView.frame = surfaceContainer.bounds
        glassEffectView?.frame = surfaceContainer.bounds
        if let glass = glassEffectView, !glass.isHidden {
            contentHost.frame = glass.bounds
        } else {
            contentHost.frame = surfaceContainer.bounds
        }

        let leading: CGFloat = 10
        let trailing: CGFloat = 9
        let spacing: CGFloat = 10
        let sendSize: CGFloat = 32
        let contextSize: CGFloat = 30
        let h = contentHost.bounds.height
        let w = contentHost.bounds.width

        var textMinX: CGFloat = 16
        if contextDisplay != nil {
            contextSlotView.isHidden = false
            contextSlotView.frame = NSRect(
                x: leading,
                y: floor((h - contextSize) * 0.5),
                width: contextSize,
                height: contextSize
            )
            contextImageView.frame = contextSlotView.bounds
            clearContextButton.frame = NSRect(x: contextSize - 13, y: contextSize - 13, width: 14, height: 14)
            textMinX = leading + contextSize + spacing
        } else {
            contextSlotView.isHidden = true
        }

        let sendX = w - trailing - sendSize
        let sendY = floor((h - sendSize) * 0.5)
        sendButton.frame = NSRect(x: sendX, y: sendY, width: sendSize, height: sendSize)

        let textMaxX = sendX - spacing
        let textW = max(80, textMaxX - textMinX)
        let scrollH = max(24, min(h - 14, QuickChatFloatingLayout.capsuleMaxHeight - 14))
        let scrollY = floor((h - scrollH) * 0.5)
        textScrollView.frame = NSRect(x: textMinX, y: scrollY, width: textW, height: scrollH)
        if abs(textView.frame.width - textW) > 0.5 {
            textView.frame = NSRect(x: 0, y: 0, width: textW, height: max(scrollH, textView.frame.height))
            textView.textContainer?.containerSize = NSSize(width: textW, height: .greatestFiniteMagnitude)
        }
    }

    public func configure(
        botName: String,
        context: QuickChatCapsuleContextDisplay?,
        hasReadyScreenshot: Bool,
        initialText: String? = nil
    ) {
        self.botDisplayName = botName.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? "Fairy" : botName
        self.contextDisplay = context
        self.hasReadyScreenshot = hasReadyScreenshot

        textView.placeholderText = l10n.localized(
            "quickchat.v2.capsule.placeholder_named",
            args: ["name": self.botDisplayName]
        )

        if let initialText {
            if textView.hasMarkedText() {
                textView.unmarkText()
            }
            textView.setTextProgrammatically(initialText)
            let endPos = (initialText as NSString).length
            textView.setSelectedRange(NSRange(location: endPos, length: 0))
        }

        if let ctx = context {
            contextSlotView.toolTip = ctx.tooltipText
            if ctx.isCustomRegion, let thumb = ctx.thumbnailImage {
                contextImageView.imageScaling = .scaleProportionallyUpOrDown
                contextImageView.image = Self.aspectFillCenterCrop(thumb, targetSize: NSSize(width: 60, height: 60))
            } else if let icon = ctx.appIcon {
                contextImageView.imageScaling = .scaleProportionallyUpOrDown
                contextImageView.image = icon
            } else if let thumb = ctx.thumbnailImage {
                contextImageView.imageScaling = .scaleProportionallyUpOrDown
                contextImageView.image = Self.aspectFillCenterCrop(thumb, targetSize: NSSize(width: 60, height: 60))
            } else {
                let sym = NSImage(
                    systemSymbolName: ctx.isProtected ? "lock.shield.fill" : "macwindow",
                    accessibilityDescription: ctx.appName
                )
                sym?.isTemplate = true
                contextImageView.image = sym
            }
        } else {
            contextImageView.image = nil
            contextSlotView.toolTip = nil
        }

        updateSendButtonAppearance()
        refreshChrome()
        needsLayout = true
    }

    public func updateScreenshotReady(_ ready: Bool, thumbnail: NSImage?) {
        hasReadyScreenshot = ready
        if let ctx = contextDisplay, let thumbnail {
            contextDisplay = QuickChatCapsuleContextDisplay(
                appIcon: ctx.appIcon,
                thumbnailImage: thumbnail,
                appName: ctx.appName,
                snippet: ctx.snippet,
                isCustomRegion: ctx.isCustomRegion,
                isProtected: ctx.isProtected,
                isCapturingScreenshot: false,
                captureNoticeText: ctx.captureNoticeText
            )
            if ctx.isCustomRegion || ctx.appIcon == nil {
                contextImageView.imageScaling = .scaleProportionallyUpOrDown
                contextImageView.image = Self.aspectFillCenterCrop(thumbnail, targetSize: NSSize(width: 60, height: 60))
            }
        }
        updateSendButtonAppearance()
    }

    /// Forwards a Stage 1 direct-type `NSEvent` into `FairyComposerTextView`'s native macOS IMK input pipeline
    /// so Latin and CJK IME composition (e.g. Pinyin) compose cleanly without hard-committing the first letter (UI-P1-1).
    public func forwardKeyEventToInput(_ event: NSEvent) {
        focusInput()
        textView.interpretKeyEvents([event])
        updateSendButtonAppearance()
    }

    private static func aspectFillCenterCrop(_ image: NSImage, targetSize: NSSize) -> NSImage {
        let src = image.size
        guard src.width > 0, src.height > 0, targetSize.width > 0, targetSize.height > 0 else {
            return image
        }
        let targetAspect = targetSize.width / targetSize.height
        let srcAspect = src.width / src.height
        let cropRect: NSRect
        if srcAspect > targetAspect {
            let cropW = src.height * targetAspect
            cropRect = NSRect(x: (src.width - cropW) * 0.5, y: 0, width: cropW, height: src.height)
        } else {
            let cropH = src.width / targetAspect
            cropRect = NSRect(x: 0, y: (src.height - cropH) * 0.5, width: src.width, height: cropH)
        }

        let output = NSImage(size: targetSize)
        output.lockFocus()
        NSGraphicsContext.current?.imageInterpolation = .high
        image.draw(in: NSRect(origin: .zero, size: targetSize), from: cropRect, operation: .copy, fraction: 1.0)
        output.unlockFocus()
        return output
    }

    public func setSubmitting(_ submitting: Bool) {
        isSubmitting = submitting
        updateSendButtonAppearance()
    }

    public func focusInput() {
        window?.makeFirstResponder(textView)
    }

    public var currentDraftText: String {
        textView.string
    }

    public var hasActiveIMEMarkedText: Bool {
        textView.hasMarkedText()
    }

    public func refreshChrome(reduceTransparencyOverride: Bool? = nil) {
        let reduceTrans = reduceTransparencyOverride ?? FairyAccessibility.shouldReduceTransparency
        isUsingSolidFallback = reduceTrans
        let isMultiLine = bounds.height > QuickChatFloatingLayout.capsuleSingleLineHeight + 4
        let radius = isMultiLine
            ? QuickChatFloatingLayout.capsuleMultiLineRadius
            : QuickChatFloatingLayout.capsuleSingleLineRadius
        currentCornerRadius = radius

        effectiveAppearance.performAsCurrentDrawingAppearance {
            surfaceContainer.layer?.cornerRadius = radius
            visualEffectView.layer?.cornerRadius = radius
            contextSlotView.layer?.borderColor = FairyTheme.hairlineSubtleNS.cgColor
            contextSlotView.layer?.backgroundColor = FairyTheme.surfaceElevatedNS.withAlphaComponent(0.6).cgColor

            if #available(macOS 26.0, *), !reduceTrans, let glass = glassEffectView as? NSGlassEffectView {
                isUsingLiquidGlass = true
                visualEffectView.isHidden = true
                visualEffectView.state = .inactive
                glass.isHidden = false
                glass.cornerRadius = radius
                glass.tintColor = nil
                if glass.contentView !== contentHost {
                    contentHost.removeFromSuperview()
                    glass.contentView = contentHost
                }
                surfaceContainer.layer?.backgroundColor = NSColor.clear.cgColor
                surfaceContainer.layer?.borderWidth = 0
                surfaceContainer.layer?.borderColor = nil
            } else {
                isUsingLiquidGlass = false
                if #available(macOS 26.0, *), let glass = glassEffectView as? NSGlassEffectView {
                    if glass.contentView === contentHost {
                        glass.contentView = nil
                    }
                    glass.isHidden = true
                }
                if contentHost.superview !== surfaceContainer {
                    surfaceContainer.addSubview(contentHost)
                }
                visualEffectView.isHidden = reduceTrans
                visualEffectView.state = reduceTrans ? .inactive : .active
                surfaceContainer.layer?.backgroundColor = reduceTrans
                    ? FairyTheme.surfaceElevatedNS.cgColor
                    : NSColor.clear.cgColor
                surfaceContainer.layer?.borderWidth = FairyTheme.hairlineWidth
                surfaceContainer.layer?.borderColor = FairyTheme.hairlineDefaultNS.cgColor
            }
        }
    }

    // MARK: - Private Setup

    private func setupHierarchy() {
        surfaceContainer.wantsLayer = true
        surfaceContainer.layer?.cornerRadius = QuickChatFloatingLayout.capsuleSingleLineRadius
        surfaceContainer.layer?.cornerCurve = .continuous
        surfaceContainer.layer?.masksToBounds = true
        surfaceContainer.autoresizingMask = [.width, .height]
        addSubview(surfaceContainer)

        visualEffectView.material = .hudWindow
        visualEffectView.blendingMode = .behindWindow
        visualEffectView.state = .active
        visualEffectView.wantsLayer = true
        visualEffectView.layer?.cornerRadius = QuickChatFloatingLayout.capsuleSingleLineRadius
        visualEffectView.layer?.cornerCurve = .continuous
        visualEffectView.layer?.masksToBounds = true
        visualEffectView.autoresizingMask = [.width, .height]
        surfaceContainer.addSubview(visualEffectView)

        if #available(macOS 26.0, *) {
            let glass = NSGlassEffectView()
            glass.cornerRadius = QuickChatFloatingLayout.capsuleSingleLineRadius
            glass.style = .regular
            if #available(macOS 27.0, *) {
                glass.effectIsInteractive = true
            }
            glass.autoresizingMask = [.width, .height]
            surfaceContainer.addSubview(glass)
            self.glassEffectView = glass
        }

        contentHost.wantsLayer = true
        contentHost.layer?.backgroundColor = NSColor.clear.cgColor
        contentHost.autoresizingMask = [.width, .height]
        surfaceContainer.addSubview(contentHost)

        // Left 30×30 r8 source context slot
        contextSlotView.wantsLayer = true
        contextSlotView.layer?.cornerRadius = 8
        contextSlotView.layer?.cornerCurve = .continuous
        contextSlotView.layer?.borderWidth = FairyTheme.hairlineWidth
        contextSlotView.layer?.masksToBounds = false
        contextSlotView.isHidden = true
        contentHost.addSubview(contextSlotView)

        contextImageView.wantsLayer = true
        contextImageView.layer?.cornerRadius = 8
        contextImageView.layer?.cornerCurve = .continuous
        contextImageView.layer?.masksToBounds = true
        contextSlotView.addSubview(contextImageView)

        clearContextButton.isBordered = false
        clearContextButton.wantsLayer = true
        clearContextButton.layer?.cornerRadius = 7
        clearContextButton.layer?.backgroundColor = NSColor(calibratedWhite: 0.12, alpha: 0.85).cgColor
        let xConfig = NSImage.SymbolConfiguration(pointSize: 7.5, weight: .bold)
        let xImg = NSImage(systemSymbolName: "xmark", accessibilityDescription: l10n.localized("quickchat.chip.remove"))?
            .withSymbolConfiguration(xConfig)
        xImg?.isTemplate = true
        clearContextButton.image = xImg
        clearContextButton.contentTintColor = .white
        clearContextButton.target = self
        clearContextButton.action = #selector(handleClearContextTapped)
        clearContextButton.isHidden = true
        contextSlotView.addSubview(clearContextButton)

        // Center IME-safe text view (14.5pt Regular)
        textView.font = NSFont.systemFont(ofSize: 14.5, weight: .regular)
        textView.typingAttributes = [
            .font: NSFont.systemFont(ofSize: 14.5, weight: .regular),
            .foregroundColor: FairyTheme.inkPrimaryNS,
        ]
        textView.onSubmitRequested = { [weak self] in
            self?.triggerSubmitIfPossible()
        }
        textView.onTextChanged = { [weak self] text in
            guard let self else { return }
            self.onTextChanged?(text)
            self.updateSendButtonAppearance()
        }
        textView.onPreferredHeightChanged = { [weak self] textHeight in
            guard let self else { return }
            let desired = min(
                QuickChatFloatingLayout.capsuleMaxHeight,
                max(QuickChatFloatingLayout.capsuleSingleLineHeight, ceil(textHeight + 20))
            )
            self.textScrollView.hasVerticalScroller = desired >= QuickChatFloatingLayout.capsuleMaxHeight
            self.onPreferredHeightChanged?(desired)
        }

        textScrollView.drawsBackground = false
        textScrollView.hasVerticalScroller = false
        textScrollView.hasHorizontalScroller = false
        textScrollView.autohidesScrollers = true
        textScrollView.scrollerStyle = .overlay
        textScrollView.focusRingType = .none
        textScrollView.documentView = textView
        contentHost.addSubview(textScrollView)

        // Right 32×32 circular monochrome send button (strictly zero voice/waveform buttons)
        sendButton.isBordered = false
        (sendButton.cell as? NSButtonCell)?.imageDimsWhenDisabled = false
        sendButton.wantsLayer = true
        sendButton.layer?.cornerRadius = 16
        sendButton.layer?.cornerCurve = .continuous
        sendButton.target = self
        sendButton.action = #selector(handleSendTapped)
        sendButton.onHoverChanged = { [weak self] hovered in
            guard let self else { return }
            self.isSendHovered = hovered
            self.updateSendButtonAppearance()
        }
        sendButton.onPressedChanged = { [weak self] pressed in
            guard let self else { return }
            self.isSendPressed = pressed
            self.updateSendButtonAppearance()
        }
        let arrowConfig = NSImage.SymbolConfiguration(pointSize: 13.5, weight: .semibold)
        let arrowImg = NSImage(systemSymbolName: "arrow.up", accessibilityDescription: l10n.localized("quickchat.action.send"))?
            .withSymbolConfiguration(arrowConfig)
        arrowImg?.isTemplate = true
        sendButton.image = arrowImg
        sendButton.imagePosition = .imageOnly
        contentHost.addSubview(sendButton)

        refreshChrome()
        updateSendButtonAppearance()
    }

    public override func updateTrackingAreas() {
        super.updateTrackingAreas()
        if let existing = contextTrackingArea {
            contextSlotView.removeTrackingArea(existing)
        }
        let area = NSTrackingArea(
            rect: contextSlotView.bounds,
            options: [.mouseEnteredAndExited, .activeAlways, .inVisibleRect],
            owner: self,
            userInfo: nil
        )
        contextSlotView.addTrackingArea(area)
        contextTrackingArea = area
    }

    public override func mouseEntered(with event: NSEvent) {
        isContextHovered = true
        clearContextButton.isHidden = (contextDisplay == nil)
    }

    public override func mouseExited(with event: NSEvent) {
        isContextHovered = false
        clearContextButton.isHidden = true
    }

    private var canSubmit: Bool {
        guard !isSubmitting else { return false }
        return !textView.string.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    private func updateSendButtonAppearance() {
        let enabled = canSubmit
        sendButton.isEnabled = enabled
        effectiveAppearance.performAsCurrentDrawingAppearance {
            if enabled {
                sendButton.contentTintColor = FairyTheme.accentTextNS
                sendButton.layer?.backgroundColor = (
                    isSendPressed
                        ? FairyTheme.accentPrimaryNS.withAlphaComponent(0.76)
                        : (isSendHovered
                            ? FairyTheme.accentPrimaryNS.withAlphaComponent(0.86)
                            : FairyTheme.accentPrimaryNS)
                ).cgColor
            } else {
                // UI-P1-2: Strict WCAG AA disabled monochrome tokens (identical to ComposerContainerView).
                sendButton.layer?.backgroundColor = FairyTheme.disabledButtonBackgroundNS.cgColor
                sendButton.contentTintColor = FairyTheme.disabledButtonForegroundNS
            }
        }
    }

    @objc private func handleSendTapped() {
        triggerSubmitIfPossible()
    }

    @objc private func handleClearContextTapped() {
        contextDisplay = nil
        hasReadyScreenshot = false
        clearContextButton.isHidden = true
        needsLayout = true
        updateSendButtonAppearance()
        onClearContext?()
    }

    private func triggerSubmitIfPossible() {
        guard canSubmit else { return }
        onSubmit?(textView.string)
    }
}

/// Circular monochrome send button for Stage 2 capsule with live hover and `Pressed 0.95` micro-scale (UI-P1-2).
@MainActor
private final class QuickChatCircularSendButton: NSButton {
    var onHoverChanged: ((Bool) -> Void)?
    var onPressedChanged: ((Bool) -> Void)?
    private var hoverTrackingArea: NSTrackingArea?

    override func updateTrackingAreas() {
        super.updateTrackingAreas()
        if let existing = hoverTrackingArea {
            removeTrackingArea(existing)
        }
        let area = NSTrackingArea(
            rect: bounds,
            options: [.mouseEnteredAndExited, .activeAlways, .inVisibleRect],
            owner: self,
            userInfo: nil
        )
        addTrackingArea(area)
        hoverTrackingArea = area
    }

    override func mouseEntered(with event: NSEvent) {
        super.mouseEntered(with: event)
        onHoverChanged?(true)
    }

    override func mouseExited(with event: NSEvent) {
        super.mouseExited(with: event)
        onHoverChanged?(false)
    }

    override func mouseDown(with event: NSEvent) {
        guard isEnabled else { return }
        onPressedChanged?(true)
        applyPressScale(pressed: true)
        super.mouseDown(with: event)
        onPressedChanged?(false)
        applyPressScale(pressed: false)
    }

    private func applyPressScale(pressed: Bool) {
        guard !FairyAccessibility.shouldReduceMotion, let layer else { return }
        if pressed {
            var t = CATransform3DIdentity
            t = CATransform3DTranslate(t, bounds.midX, bounds.midY, 0)
            t = CATransform3DScale(t, 0.95, 0.95, 1.0)
            t = CATransform3DTranslate(t, -bounds.midX, -bounds.midY, 0)
            layer.transform = t
        } else {
            layer.transform = CATransform3DIdentity
        }
    }
}

// MARK: - Stage 3 Reusable Circular Liquid Glass Button (`32×32pt`)

@MainActor
internal final class QuickChatGlassCircleButton: NSView {
    var onTapped: (() -> Void)?

    private let solidBackdrop = NSView()
    private let effectView = NSVisualEffectView()
    private var glassEffectView: NSView?
    private let stateOverlay = NSView()
    private let iconView = NSImageView()
    private var isHovered: Bool = false
    private var isPressed: Bool = false
    private var hoverTrackingArea: NSTrackingArea?
    private let diameter: CGFloat
    private let symbolName: String
    private let pointSize: CGFloat
    private let weight: NSFont.Weight
    private nonisolated(unsafe) var accessibilityObserver: NSObjectProtocol?

    init(
        symbolName: String,
        pointSize: CGFloat,
        weight: NSFont.Weight,
        accessibilityLabel: String,
        diameter: CGFloat = 32
    ) {
        self.diameter = diameter
        self.symbolName = symbolName
        self.pointSize = pointSize
        self.weight = weight
        super.init(frame: NSRect(x: 0, y: 0, width: diameter, height: diameter))
        wantsLayer = true
        layer?.cornerRadius = diameter * 0.5
        layer?.cornerCurve = .continuous
        layer?.masksToBounds = false
        toolTip = accessibilityLabel

        solidBackdrop.wantsLayer = true
        solidBackdrop.layer?.cornerRadius = diameter * 0.5
        solidBackdrop.layer?.cornerCurve = .continuous
        solidBackdrop.layer?.masksToBounds = true
        solidBackdrop.autoresizingMask = [.width, .height]
        addSubview(solidBackdrop)

        effectView.material = .hudWindow
        effectView.blendingMode = .withinWindow
        effectView.state = .active
        effectView.wantsLayer = true
        effectView.layer?.cornerRadius = diameter * 0.5
        effectView.layer?.cornerCurve = .continuous
        effectView.layer?.masksToBounds = true
        effectView.autoresizingMask = [.width, .height]
        solidBackdrop.addSubview(effectView)

        if #available(macOS 26.0, *) {
            let glass = NSGlassEffectView()
            glass.cornerRadius = diameter * 0.5
            glass.style = .regular
            if #available(macOS 27.0, *) {
                glass.effectIsInteractive = true
            }
            glass.autoresizingMask = [.width, .height]
            solidBackdrop.addSubview(glass)
            self.glassEffectView = glass
        }

        stateOverlay.wantsLayer = true
        stateOverlay.layer?.cornerRadius = diameter * 0.5
        stateOverlay.layer?.cornerCurve = .continuous
        stateOverlay.layer?.masksToBounds = true
        stateOverlay.autoresizingMask = [.width, .height]
        solidBackdrop.addSubview(stateOverlay)

        iconView.imageScaling = .scaleNone
        iconView.autoresizingMask = [.width, .height]
        stateOverlay.addSubview(iconView)
        updateAccessibilityLabel(accessibilityLabel)

        accessibilityObserver = NSWorkspace.shared.notificationCenter.addObserver(
            forName: NSWorkspace.accessibilityDisplayOptionsDidChangeNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor [weak self] in
                self?.applyAppearance()
            }
        }

        applyAppearance()
    }

    deinit {
        if let observer = accessibilityObserver {
            NSWorkspace.shared.notificationCenter.removeObserver(observer)
        }
    }

    func updateAccessibilityLabel(_ accessibilityLabel: String) {
        toolTip = accessibilityLabel
        setAccessibilityLabel(accessibilityLabel)
        let config = NSImage.SymbolConfiguration(pointSize: pointSize, weight: weight)
        let img = NSImage(systemSymbolName: symbolName, accessibilityDescription: accessibilityLabel)?
            .withSymbolConfiguration(config)
        img?.isTemplate = true
        iconView.image = img
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func layout() {
        super.layout()
        solidBackdrop.frame = bounds
        effectView.frame = solidBackdrop.bounds
        glassEffectView?.frame = solidBackdrop.bounds
        if let glass = glassEffectView, !glass.isHidden {
            stateOverlay.frame = glass.bounds
        } else {
            stateOverlay.frame = solidBackdrop.bounds
        }
        iconView.frame = stateOverlay.bounds
    }

    override func updateTrackingAreas() {
        super.updateTrackingAreas()
        if let existing = hoverTrackingArea {
            removeTrackingArea(existing)
        }
        let area = NSTrackingArea(
            rect: bounds,
            options: [.mouseEnteredAndExited, .activeAlways, .inVisibleRect],
            owner: self,
            userInfo: nil
        )
        addTrackingArea(area)
        hoverTrackingArea = area
    }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        applyAppearance()
    }

    override func mouseEntered(with event: NSEvent) {
        isHovered = true
        applyAppearance()
    }

    override func mouseExited(with event: NSEvent) {
        isHovered = false
        applyAppearance()
    }

    override func mouseDown(with event: NSEvent) {
        isPressed = true
        applyAppearance()
        applyPressScale(pressed: true)
        guard let window else {
            isPressed = false
            applyAppearance()
            applyPressScale(pressed: false)
            onTapped?()
            return
        }
        var inside = true
        while let next = window.nextEvent(matching: [.leftMouseDragged, .leftMouseUp]) {
            let local = convert(next.locationInWindow, from: nil)
            inside = bounds.contains(local)
            if next.type == .leftMouseUp { break }
        }
        isPressed = false
        applyAppearance()
        applyPressScale(pressed: false)
        if inside {
            onTapped?()
        }
    }

    private func applyPressScale(pressed: Bool) {
        guard !FairyAccessibility.shouldReduceMotion, let layer else { return }
        if pressed {
            var t = CATransform3DIdentity
            t = CATransform3DTranslate(t, bounds.midX, bounds.midY, 0)
            t = CATransform3DScale(t, 0.95, 0.95, 1.0)
            t = CATransform3DTranslate(t, -bounds.midX, -bounds.midY, 0)
            layer.transform = t
        } else {
            layer.transform = CATransform3DIdentity
        }
    }

    func applyAppearance() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            let reduceTrans = FairyAccessibility.shouldReduceTransparency
            iconView.contentTintColor = (isHovered || isPressed)
                ? FairyTheme.inkPrimaryNS
                : FairyTheme.inkSecondaryNS

            let overlayColor: NSColor
            if isPressed {
                overlayColor = FairyTheme.inkFillPressedNS
            } else if isHovered {
                overlayColor = FairyTheme.inkFillHoverNS
            } else {
                overlayColor = .clear
            }
            stateOverlay.layer?.backgroundColor = overlayColor.cgColor

            if #available(macOS 26.0, *), !reduceTrans, let glass = glassEffectView as? NSGlassEffectView {
                effectView.isHidden = true
                effectView.state = .inactive
                glass.isHidden = false
                glass.cornerRadius = diameter * 0.5
                glass.tintColor = nil
                if glass.contentView !== stateOverlay {
                    stateOverlay.removeFromSuperview()
                    glass.contentView = stateOverlay
                }
                solidBackdrop.layer?.backgroundColor = NSColor.clear.cgColor
                solidBackdrop.layer?.borderWidth = 0
                solidBackdrop.layer?.borderColor = nil
            } else {
                if #available(macOS 26.0, *), let glass = glassEffectView as? NSGlassEffectView {
                    if glass.contentView === stateOverlay {
                        glass.contentView = nil
                    }
                    glass.isHidden = true
                }
                if stateOverlay.superview !== solidBackdrop {
                    solidBackdrop.addSubview(stateOverlay)
                }
                effectView.isHidden = reduceTrans
                effectView.state = reduceTrans ? .inactive : .active
                // V4.2.2 R2: solid base layer stays intact; hover/pressed lives on `stateOverlay`.
                solidBackdrop.layer?.backgroundColor = reduceTrans
                    ? FairyTheme.surfaceElevatedNS.cgColor
                    : FairyTheme.surfaceElevatedNS.withAlphaComponent(0.92).cgColor
                solidBackdrop.layer?.borderWidth = FairyTheme.hairlineWidth
                solidBackdrop.layer?.borderColor = FairyTheme.hairlineDefaultNS.cgColor
            }
        }
    }
}

// MARK: - Stage 3 Pure AppKit Liquid Glass Bot Switcher Capsule (`34pt r17`, `chevron.down`)

/// Pure AppKit `34pt r17` Liquid Glass Bot Switcher capsule for Stage 3's top bar.
/// Uses native `NSImageView` (`22×22pt` `@2x` static 3D avatar) + `NSTextField` (`13.5pt Semibold`) + `chevron.down`
/// directly inside `NSGlassEffectView.contentView` — eliminating `NSHostingView` sub-rasterization softness
/// and vertical seam artifacts while supporting live Reduce Transparency and Light↔Dark updates (UI-P2-4).
@MainActor
internal final class QuickChatBotSwitcherCapsuleView: NSView {
    var onTapped: (() -> Void)?

    private let solidBackdrop = NSView()
    private let effectView = NSVisualEffectView()
    private var glassEffectView: NSView?
    private let stateOverlay = NSView()
    private let avatarView = NSImageView()
    private let titleLabel = NSTextField(labelWithString: "Fairy")
    private let chevronView = NSImageView()

    private var currentBot: BotDTO?
    private var currentFallbackTitle: String = "Fairy"
    private var accessibilityActionLabel: String = "Switch Bot"
    private var cachedWidth: CGFloat = 118
    private var isHovered: Bool = false
    private var isPressed: Bool = false
    private var hoverTrackingArea: NSTrackingArea?
    private nonisolated(unsafe) var accessibilityObserver: NSObjectProtocol?

    override var intrinsicContentSize: NSSize {
        NSSize(width: cachedWidth, height: 34)
    }

    override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        wantsLayer = true
        layer?.cornerRadius = 17
        layer?.cornerCurve = .continuous
        layer?.masksToBounds = false

        solidBackdrop.wantsLayer = true
        solidBackdrop.layer?.cornerRadius = 17
        solidBackdrop.layer?.cornerCurve = .continuous
        solidBackdrop.layer?.masksToBounds = true
        solidBackdrop.autoresizingMask = [.width, .height]
        addSubview(solidBackdrop)

        effectView.material = .hudWindow
        effectView.blendingMode = .withinWindow
        effectView.state = .active
        effectView.wantsLayer = true
        effectView.layer?.cornerRadius = 17
        effectView.layer?.cornerCurve = .continuous
        effectView.layer?.masksToBounds = true
        effectView.autoresizingMask = [.width, .height]
        solidBackdrop.addSubview(effectView)

        if #available(macOS 26.0, *) {
            let glass = NSGlassEffectView()
            glass.cornerRadius = 17
            glass.style = .regular
            if #available(macOS 27.0, *) {
                glass.effectIsInteractive = true
            }
            glass.autoresizingMask = [.width, .height]
            solidBackdrop.addSubview(glass)
            self.glassEffectView = glass
        }

        stateOverlay.wantsLayer = true
        stateOverlay.layer?.cornerRadius = 17
        stateOverlay.layer?.cornerCurve = .continuous
        stateOverlay.layer?.masksToBounds = true
        stateOverlay.autoresizingMask = [.width, .height]
        solidBackdrop.addSubview(stateOverlay)

        avatarView.imageScaling = .scaleProportionallyUpOrDown
        avatarView.wantsLayer = true
        stateOverlay.addSubview(avatarView)

        titleLabel.isEditable = false
        titleLabel.isSelectable = false
        titleLabel.isBordered = false
        titleLabel.drawsBackground = false
        titleLabel.font = NSFont.systemFont(ofSize: 13.5, weight: .semibold)
        titleLabel.lineBreakMode = .byTruncatingTail
        titleLabel.maximumNumberOfLines = 1
        titleLabel.usesSingleLineMode = true
        stateOverlay.addSubview(titleLabel)

        let chevConfig = NSImage.SymbolConfiguration(pointSize: 9.5, weight: .semibold)
        let chevImg = NSImage(systemSymbolName: "chevron.down", accessibilityDescription: nil)?
            .withSymbolConfiguration(chevConfig)
        chevImg?.isTemplate = true
        chevronView.image = chevImg
        chevronView.imageScaling = .scaleNone
        stateOverlay.addSubview(chevronView)

        accessibilityObserver = NSWorkspace.shared.notificationCenter.addObserver(
            forName: NSWorkspace.accessibilityDisplayOptionsDidChangeNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor [weak self] in
                self?.applyChrome()
            }
        }

        setAccessibilityElement(true)
        setAccessibilityRole(.popUpButton)
        setAccessibilityLabel("\(accessibilityActionLabel): \(currentFallbackTitle)")
        toolTip = accessibilityActionLabel

        applyChrome()
    }

    deinit {
        if let observer = accessibilityObserver {
            NSWorkspace.shared.notificationCenter.removeObserver(observer)
        }
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func layout() {
        super.layout()
        solidBackdrop.frame = bounds
        effectView.frame = solidBackdrop.bounds
        glassEffectView?.frame = solidBackdrop.bounds
        if let glass = glassEffectView, !glass.isHidden {
            stateOverlay.frame = glass.bounds
        } else {
            stateOverlay.frame = solidBackdrop.bounds
        }

        let w = stateOverlay.bounds.width
        let h = stateOverlay.bounds.height
        let padLeading: CGFloat = currentBot != nil ? 8 : 12
        let padTrailing: CGFloat = 11
        let avatarSize: CGFloat = 22
        let chevronW: CGFloat = 12
        let spacing: CGFloat = 7

        var textX = padLeading
        if currentBot != nil {
            avatarView.isHidden = false
            avatarView.frame = NSRect(
                x: padLeading,
                y: floor((h - avatarSize) * 0.5),
                width: avatarSize,
                height: avatarSize
            )
            textX = padLeading + avatarSize + spacing
        } else {
            avatarView.isHidden = true
        }

        let chevX = max(textX + 16, w - padTrailing - chevronW)
        chevronView.frame = NSRect(x: chevX, y: floor((h - 14) * 0.5), width: chevronW, height: 14)

        let textW = max(12, chevX - 5 - textX)
        let textH: CGFloat = 18
        titleLabel.frame = NSRect(
            x: textX,
            y: floor((h - textH) * 0.5),
            width: textW,
            height: textH
        )
    }

    override func updateTrackingAreas() {
        super.updateTrackingAreas()
        if let existing = hoverTrackingArea {
            removeTrackingArea(existing)
        }
        let area = NSTrackingArea(
            rect: bounds,
            options: [.mouseEnteredAndExited, .activeAlways, .inVisibleRect],
            owner: self,
            userInfo: nil
        )
        addTrackingArea(area)
        hoverTrackingArea = area
    }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        refreshAvatarImage()
        applyChrome()
    }

    override func mouseEntered(with event: NSEvent) {
        isHovered = true
        applyChrome()
    }

    override func mouseExited(with event: NSEvent) {
        isHovered = false
        applyChrome()
    }

    func resetHoverState() {
        if isHovered || isPressed {
            isHovered = false
            isPressed = false
            applyChrome()
        }
    }

    override func mouseDown(with event: NSEvent) {
        isPressed = true
        applyChrome()
        applyPressScale(pressed: true)
        guard let window else {
            isPressed = false
            applyChrome()
            applyPressScale(pressed: false)
            onTapped?()
            return
        }
        var inside = true
        while let next = window.nextEvent(matching: [.leftMouseDragged, .leftMouseUp]) {
            let local = convert(next.locationInWindow, from: nil)
            inside = bounds.contains(local)
            if next.type == .leftMouseUp { break }
        }
        isPressed = false
        applyPressScale(pressed: false)
        if !inside {
            isHovered = false
        }
        applyChrome()
        if inside {
            onTapped?()
        }
    }

    override func accessibilityPerformPress() -> Bool {
        onTapped?()
        return true
    }

    func configure(bot: BotDTO?, fallbackTitle: String, accessibilityActionLabel: String? = nil) {
        currentBot = bot
        currentFallbackTitle = fallbackTitle
        if let accessibilityActionLabel, !accessibilityActionLabel.isEmpty {
            self.accessibilityActionLabel = accessibilityActionLabel
        }
        let title = bot?.name ?? fallbackTitle
        titleLabel.stringValue = title
        toolTip = self.accessibilityActionLabel
        setAccessibilityLabel("\(self.accessibilityActionLabel): \(title)")

        let attrs: [NSAttributedString.Key: Any] = [.font: NSFont.systemFont(ofSize: 13.5, weight: .semibold)]
        let measuredTextW = ceil((title as NSString).boundingRect(
            with: NSSize(width: 400, height: 34),
            options: [.usesLineFragmentOrigin, .usesFontLeading],
            attributes: attrs
        ).width)
        let leadingAndAvatar: CGFloat = bot != nil ? (8 + 22 + 7) : 12
        let trailingAndChevron: CGFloat = 5 + 12 + 11 + 4
        cachedWidth = min(320, max(108, ceil(leadingAndAvatar + measuredTextW + trailingAndChevron)))

        refreshAvatarImage()
        applyChrome()
        needsLayout = true
    }

    private func refreshAvatarImage() {
        guard let bot = currentBot else {
            avatarView.image = nil
            return
        }
        let isDark = FairyTheme.isDarkAppearance(effectiveAppearance)
        let scale = max(2.0, window?.backingScaleFactor ?? 2.0)
        avatarView.image = BotAvatarMacStaticCache.shared.image(
            shape: bot.normalizedShape,
            color: bot.normalizedColor,
            mode: isDark ? .dark : .light,
            dipSize: 22,
            displayScale: scale
        )
    }

    private func applyPressScale(pressed: Bool) {
        guard !FairyAccessibility.shouldReduceMotion, let layer else { return }
        if pressed {
            var t = CATransform3DIdentity
            t = CATransform3DTranslate(t, bounds.midX, bounds.midY, 0)
            t = CATransform3DScale(t, 0.97, 0.97, 1.0)
            t = CATransform3DTranslate(t, -bounds.midX, -bounds.midY, 0)
            layer.transform = t
        } else {
            layer.transform = CATransform3DIdentity
        }
    }

    func applyChrome() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            let reduceTrans = FairyAccessibility.shouldReduceTransparency
            let isDark = FairyTheme.isDarkAppearance(effectiveAppearance)

            titleLabel.textColor = FairyTheme.inkPrimaryNS
            chevronView.contentTintColor = (isHovered || isPressed)
                ? FairyTheme.inkSecondaryNS
                : FairyTheme.inkMutedNS.withAlphaComponent(0.75)

            let overlayColor: NSColor
            if isPressed {
                overlayColor = FairyTheme.inkFillPressedNS
            } else if isHovered {
                overlayColor = FairyTheme.inkFillHoverNS
            } else {
                overlayColor = .clear
            }
            stateOverlay.layer?.backgroundColor = overlayColor.cgColor

            if #available(macOS 26.0, *), !reduceTrans, let glass = glassEffectView as? NSGlassEffectView {
                effectView.isHidden = true
                effectView.state = .inactive
                glass.isHidden = false
                glass.cornerRadius = 17
                glass.tintColor = nil
                if glass.contentView !== stateOverlay {
                    stateOverlay.removeFromSuperview()
                    glass.contentView = stateOverlay
                }
                solidBackdrop.layer?.backgroundColor = NSColor.clear.cgColor
                solidBackdrop.layer?.borderWidth = 0
                solidBackdrop.layer?.borderColor = nil
                self.shadow = nil
            } else {
                if #available(macOS 26.0, *), let glass = glassEffectView as? NSGlassEffectView {
                    if glass.contentView === stateOverlay {
                        glass.contentView = nil
                    }
                    glass.isHidden = true
                }
                if stateOverlay.superview !== solidBackdrop {
                    solidBackdrop.addSubview(stateOverlay)
                }
                effectView.isHidden = reduceTrans
                effectView.state = reduceTrans ? .inactive : .active
                solidBackdrop.layer?.backgroundColor = reduceTrans
                    ? FairyTheme.surfaceElevatedNS.cgColor
                    : FairyTheme.surfaceElevatedNS.withAlphaComponent(0.92).cgColor
                solidBackdrop.layer?.borderWidth = FairyTheme.hairlineWidth
                solidBackdrop.layer?.borderColor = FairyTheme.hairlineDefaultNS.cgColor

                let shadow = NSShadow()
                shadow.shadowColor = NSColor.black.withAlphaComponent(isDark ? 0.24 : 0.08)
                shadow.shadowBlurRadius = isDark ? 12 : 10
                shadow.shadowOffset = NSSize(width: 0, height: -2)
                self.shadow = shadow
            }
        }
    }
}

// MARK: - Stage 3 Floating Top Drag Region, Native Soft Scroll Edge & Fallback Fade

@MainActor
private final class QuickChatPassThroughEdgeAccessoryView: NSView {
    override func hitTest(_ point: NSPoint) -> NSView? { nil }
}

@available(macOS 26.0, *)
@MainActor
private final class QuickChatTopScrollEdgeAccessoryViewController: NSSplitViewItemAccessoryViewController {
    override func loadView() {
        let v = QuickChatPassThroughEdgeAccessoryView(
            frame: NSRect(x: 0, y: 0, width: 420, height: QuickChatFloatingLayout.miniChatTopChromeHeight)
        )
        v.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([
            v.heightAnchor.constraint(equalToConstant: QuickChatFloatingLayout.miniChatTopChromeHeight),
        ])
        self.view = v
    }
}

@MainActor
private final class QuickChatMiniTopDragView: NSView {
    var onScrollWheel: ((NSEvent) -> Void)?

    override func mouseDown(with event: NSEvent) {
        window?.performDrag(with: event)
    }

    override func scrollWheel(with event: NSEvent) {
        // R1-P2-6: Forward trackpad/wheel scrolling across the transparent top drag strip to MessageScrollController.
        if let onScrollWheel {
            onScrollWheel(event)
        } else {
            super.scrollWheel(with: event)
        }
    }
}

@MainActor
private final class QuickChatMiniTopFadeView: NSView {
    private let gradientLayer = CAGradientLayer()

    override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        wantsLayer = true
        gradientLayer.startPoint = CGPoint(x: 0.5, y: 0.0)
        gradientLayer.endPoint = CGPoint(x: 0.5, y: 1.0)
        gradientLayer.locations = [0.0, 0.55, 1.0]
        layer?.addSublayer(gradientLayer)
        updateColors()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override var isFlipped: Bool { true }
    override func hitTest(_ point: NSPoint) -> NSView? { nil }

    override func layout() {
        super.layout()
        CATransaction.begin()
        CATransaction.setDisableActions(true)
        gradientLayer.frame = bounds
        CATransaction.commit()
    }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        updateColors()
    }

    func updateColors() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            let canvas = FairyTheme.surfaceCanvasNS
            gradientLayer.colors = [
                canvas.withAlphaComponent(0.94).cgColor,
                canvas.withAlphaComponent(0.55).cgColor,
                canvas.withAlphaComponent(0.0).cgColor,
            ]
        }
    }
}

// MARK: - Stage 3 Re-Picked Context Banner Above Mini Chat Composer

@MainActor
private final class QuickChatRepickContextBannerView: NSView {
    var onClear: (() -> Void)?

    private let l10n: LanguageCoordinator
    private let barLayerView = NSView()
    private let iconView = NSImageView()
    private let labelField = NSTextField(labelWithString: "")
    private let clearButton = NSButton(frame: .zero)

    init(l10n: LanguageCoordinator, frame frameRect: NSRect = .zero) {
        self.l10n = l10n
        super.init(frame: frameRect)
        wantsLayer = true
        layer?.cornerRadius = 10
        layer?.cornerCurve = .continuous
        layer?.borderWidth = FairyTheme.hairlineWidth

        barLayerView.wantsLayer = true
        barLayerView.layer?.cornerRadius = 1
        addSubview(barLayerView)

        iconView.imageScaling = .scaleProportionallyUpOrDown
        iconView.wantsLayer = true
        iconView.layer?.cornerRadius = 4
        iconView.layer?.masksToBounds = true
        addSubview(iconView)

        labelField.isEditable = false
        labelField.isSelectable = false
        labelField.isBordered = false
        labelField.drawsBackground = false
        labelField.lineBreakMode = .byTruncatingTail
        labelField.maximumNumberOfLines = 1
        labelField.font = NSFont.systemFont(ofSize: 12, weight: .medium)
        addSubview(labelField)

        clearButton.isBordered = false
        clearButton.target = self
        clearButton.action = #selector(handleClear)
        addSubview(clearButton)

        refreshLocalization()
        applyAppearance()
    }

    func refreshLocalization() {
        let clearTitle = l10n.localized("quickchat.v2.action.clear")
        let xCfg = NSImage.SymbolConfiguration(pointSize: 10, weight: .semibold)
        let xImg = NSImage(systemSymbolName: "xmark", accessibilityDescription: clearTitle)?
            .withSymbolConfiguration(xCfg)
        xImg?.isTemplate = true
        clearButton.image = xImg
        clearButton.toolTip = clearTitle
        clearButton.setAccessibilityLabel(clearTitle)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        applyAppearance()
    }

    override func layout() {
        super.layout()
        let h = bounds.height
        barLayerView.frame = NSRect(x: 8, y: 6, width: 2, height: max(12, h - 12))
        iconView.frame = NSRect(x: 16, y: floor((h - 18) * 0.5), width: 18, height: 18)
        clearButton.frame = NSRect(x: bounds.width - 26, y: floor((h - 18) * 0.5), width: 18, height: 18)
        labelField.frame = NSRect(x: 40, y: floor((h - 16) * 0.5), width: max(40, bounds.width - 70), height: 16)
    }

    func configure(context: QuickChatCapsuleContextDisplay) {
        iconView.image = context.isCustomRegion ? (context.thumbnailImage ?? context.appIcon) : (context.appIcon ?? context.thumbnailImage)
        labelField.stringValue = context.tooltipText
        refreshLocalization()
        applyAppearance()
    }

    private func applyAppearance() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            layer?.backgroundColor = FairyTheme.surfaceElevatedNS.withAlphaComponent(0.92).cgColor
            layer?.borderColor = FairyTheme.hairlineSubtleNS.cgColor
            barLayerView.layer?.backgroundColor = FairyTheme.inkSecondaryNS.cgColor
            labelField.textColor = FairyTheme.inkPrimaryNS
            clearButton.contentTintColor = FairyTheme.inkSecondaryNS
        }
    }

    @objc private func handleClear() {
        onClear?()
    }
}

@MainActor
private final class QuickChatFlippedCanvasView: NSView {
    var onEffectiveAppearanceChanged: (() -> Void)?

    override var isFlipped: Bool { true }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        onEffectiveAppearanceChanged?()
    }
}

// MARK: - Stage 3 Pure AppKit Floating Mini Chat View Controller

/// Stage 3 persistent floating mini chat window (`420 × 540pt`, `r22`, `#FCFCFC / #141414`):
/// - 100% reuses `MessageScrollController` + `MessageRowView` + `FairyMacMarkdownStreamView` + `ComposerContainerView`
/// - Top floating Liquid Glass chrome (`centerY = 28pt`, `0` solid header bar):
///   - Top-left: `32×32pt` circular glass `✕` close button → Stage 4 fly-back
///   - Top-center: `34pt r17` glass Bot switcher capsule (`FloatingBotCapsuleView`) → native `NSMenu` (0-animation switch)
///   - Top-right: two `32×32pt` circular glass buttons (`viewfinder` re-pick screen + `arrow.up.left.and.arrow.down.right` open in main)
@MainActor
public final class QuickChatMiniChatViewController: NSViewController {
    public let session: AppSessionController
    public let workspaceStore: WorkspaceStore
    public let messageScrollController: MessageScrollController
    public let composerView: ComposerContainerView

    public var onCloseRequested: (() -> Void)?
    public var onOpenInMainWindowRequested: ((String?) -> Void)?
    public var onRepickScreenContextRequested: (() -> Void)?
    public var onBotSelected: ((String) -> Void)?
    public var onSendMessage: ((String) -> Void)?
    public var onStopRun: (() -> Void)?
    public var onMenuTrackingChanged: ((Bool) -> Void)?
    public var onClearPendingRepickContext: (() -> Void)?

    public private(set) var activeBotID: String?

    private let canvasRoot = QuickChatFlippedCanvasView(frame: NSRect(x: 0, y: 0, width: 420, height: 540))
    private var splitEdgeHost: NSSplitViewController?
    private let topDragStrip = QuickChatMiniTopDragView()
    private let topFadeView = QuickChatMiniTopFadeView()
    private let closeButton: QuickChatGlassCircleButton
    private let botCapsuleView = QuickChatBotSwitcherCapsuleView()
    private let repickButton: QuickChatGlassCircleButton
    private let openInMainButton: QuickChatGlassCircleButton
    private let repickBanner: QuickChatRepickContextBannerView

    private var hasPendingRepickContext: Bool = false
    private var lastAppliedRevision: UInt64 = UInt64.max
    private var lastAppliedBotID: String?
    private var lastAppliedLanguageRevision: UInt64 = UInt64.max
    private var observationGeneration: UInt64 = 0
    private nonisolated(unsafe) var accessibilityObserver: NSObjectProtocol?

    // Internal test hooks
    var closeButtonForTesting: NSView { closeButton }
    var botCapsuleViewForTesting: NSView { botCapsuleView }
    var repickButtonForTesting: NSView { repickButton }
    var openInMainButtonForTesting: NSView { openInMainButton }
    var topFadeViewForTesting: NSView { topFadeView }
    var usesNativeSoftScrollEdgeForTesting: Bool {
        if #available(macOS 26.0, *), splitEdgeHost != nil {
            return true
        }
        return false
    }

    public init(session: AppSessionController, workspaceStore: WorkspaceStore) {
        self.session = session
        self.workspaceStore = workspaceStore
        self.messageScrollController = MessageScrollController(
            session: session,
            threadStore: workspaceStore.threadStore
        )
        self.composerView = ComposerContainerView(session: session, isCompact: true)
        let l10n = session.languageCoordinator
        self.repickBanner = QuickChatRepickContextBannerView(l10n: l10n)
        self.closeButton = QuickChatGlassCircleButton(
            symbolName: "xmark",
            pointSize: 13,
            weight: .semibold,
            accessibilityLabel: l10n.localized("quickchat.v2.action.close"),
            diameter: 32
        )
        self.repickButton = QuickChatGlassCircleButton(
            symbolName: "viewfinder",
            pointSize: 13.5,
            weight: .medium,
            accessibilityLabel: l10n.localized("quickchat.v2.action.repick_screen"),
            diameter: 32
        )
        self.openInMainButton = QuickChatGlassCircleButton(
            symbolName: "arrow.up.left.and.arrow.down.right",
            pointSize: 13.5,
            weight: .medium,
            accessibilityLabel: l10n.localized("quickchat.action.open_in_main"),
            diameter: 32
        )
        super.init(nibName: nil, bundle: nil)
    }

    deinit {
        if let observer = accessibilityObserver {
            NSWorkspace.shared.notificationCenter.removeObserver(observer)
        }
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    public override func loadView() {
        canvasRoot.wantsLayer = true
        canvasRoot.layer?.cornerRadius = QuickChatFloatingLayout.miniChatCornerRadius
        canvasRoot.layer?.cornerCurve = .continuous
        canvasRoot.layer?.masksToBounds = true
        canvasRoot.layer?.borderWidth = FairyTheme.hairlineWidth
        canvasRoot.autoresizingMask = [.width, .height]
        canvasRoot.onEffectiveAppearanceChanged = { [weak self] in
            self?.applyCanvasAppearance()
        }
        self.view = canvasRoot

        // UI-P1-3: On macOS 26+, wrap MessageScrollController in a single-item NSSplitViewController
        // with native top-aligned soft scroll edge effect accessory (matching MainSplitViewController).
        if #available(macOS 26.0, *) {
            let splitHost = NSSplitViewController()
            let item = NSSplitViewItem(viewController: messageScrollController)
            item.canCollapse = false
            let topEdgeAccessory = QuickChatTopScrollEdgeAccessoryViewController()
            topEdgeAccessory.automaticallyAppliesContentInsets = false
            if #available(macOS 26.1, *) {
                topEdgeAccessory.preferredScrollEdgeEffectStyle = .soft
            }
            item.addTopAlignedAccessoryViewController(topEdgeAccessory)
            splitHost.addSplitViewItem(item)
            addChild(splitHost)
            splitHost.view.frame = canvasRoot.bounds
            splitHost.view.autoresizingMask = [.width, .height]
            canvasRoot.addSubview(splitHost.view)
            self.splitEdgeHost = splitHost
        } else {
            addChild(messageScrollController)
            messageScrollController.view.frame = canvasRoot.bounds
            messageScrollController.view.autoresizingMask = [.width, .height]
            canvasRoot.addSubview(messageScrollController.view)
        }

        canvasRoot.addSubview(topFadeView)
        topDragStrip.onScrollWheel = { [weak self] event in
            self?.messageScrollController.view.scrollWheel(with: event)
        }
        canvasRoot.addSubview(topDragStrip)

        closeButton.onTapped = { [weak self] in
            self?.onCloseRequested?()
        }
        canvasRoot.addSubview(closeButton)

        botCapsuleView.onTapped = { [weak self] in
            self?.presentBotSwitcherMenu()
        }
        canvasRoot.addSubview(botCapsuleView)

        repickButton.onTapped = { [weak self] in
            self?.onRepickScreenContextRequested?()
        }
        canvasRoot.addSubview(repickButton)

        openInMainButton.onTapped = { [weak self] in
            self?.onOpenInMainWindowRequested?(self?.activeBotID)
        }
        canvasRoot.addSubview(openInMainButton)

        repickBanner.isHidden = true
        repickBanner.onClear = { [weak self] in
            self?.setPendingRepickContext(nil)
            self?.onClearPendingRepickContext?()
        }
        canvasRoot.addSubview(repickBanner)

        wireMessageCallbacks()
        wireComposerCallbacks()
        canvasRoot.addSubview(composerView)

        accessibilityObserver = NSWorkspace.shared.notificationCenter.addObserver(
            forName: NSWorkspace.accessibilityDisplayOptionsDidChangeNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor [weak self] in
                self?.applyCanvasAppearance()
            }
        }

        applyCanvasAppearance()
        restartObservingActiveThread()
    }

    public override func viewDidLayout() {
        super.viewDidLayout()
        layoutSubviews()
    }

    public func setActiveBot(id: String?) {
        let resolvedID = id ?? workspaceStore.selectedBot?.id ?? workspaceStore.bots.first?.id
        let botChanged = activeBotID != resolvedID
        activeBotID = resolvedID
        if botChanged {
            lastAppliedRevision = UInt64.max
            lastAppliedBotID = nil
            // R1-P0-4: Always rebind @Observable thread tracking when activeBotID is first set or switched!
            restartObservingActiveThread()
        } else if observationGeneration == 0 {
            restartObservingActiveThread()
        }
        syncFromThread(resetScrollToBottom: botChanged, isSwitchingBot: botChanged)
        if let resolvedID {
            Task { @MainActor [weak self] in
                await self?.workspaceStore.threadStore.loadInitialMessagesIfNeeded(botID: resolvedID)
                self?.syncFromThread(resetScrollToBottom: false, isSwitchingBot: false)
            }
        }
    }

    public func setPendingRepickContext(_ context: QuickChatCapsuleContextDisplay?, hasReadyScreenshot: Bool = false) {
        if let context {
            hasPendingRepickContext = true
            repickBanner.configure(context: context)
            repickBanner.isHidden = false
            composerView.hasExternalPendingContext = hasReadyScreenshot && !context.isProtected
        } else {
            hasPendingRepickContext = false
            repickBanner.isHidden = true
            composerView.hasExternalPendingContext = false
        }
        layoutSubviews()
    }

    public func focusComposer() {
        view.window?.makeFirstResponder(composerView.textView)
    }

    public var hasActiveIMEMarkedText: Bool {
        composerView.textView.hasMarkedText()
    }

    /// Global screen center of the top-center Bot capsule's 3D avatar (origin for Stage 4 fly-back).
    public func topBotAvatarScreenCenter() -> CGPoint? {
        guard let window = view.window else { return nil }
        let avatarRectInCapsule = NSRect(x: 8, y: floor((botCapsuleView.bounds.height - 22) * 0.5), width: 22, height: 22)
        let inWindow = botCapsuleView.convert(avatarRectInCapsule, to: nil)
        let onScreen = window.convertToScreen(inWindow)
        return CGPoint(x: onScreen.midX, y: onScreen.midY)
    }

    public func applyCanvasAppearance() {
        view.effectiveAppearance.performAsCurrentDrawingAppearance {
            canvasRoot.layer?.backgroundColor = FairyTheme.surfaceCanvasNS.cgColor
            canvasRoot.layer?.borderColor = FairyTheme.hairlineSubtleNS.cgColor
            if #available(macOS 26.0, *), splitEdgeHost != nil, !FairyAccessibility.shouldReduceTransparency {
                topFadeView.isHidden = true
            } else {
                topFadeView.isHidden = false
                topFadeView.updateColors()
            }
        }
    }

    public func syncFromThread(resetScrollToBottom: Bool = false, isSwitchingBot: Bool = false) {
        let l10n = session.languageCoordinator
        if lastAppliedLanguageRevision != l10n.revision {
            lastAppliedLanguageRevision = l10n.revision
            closeButton.updateAccessibilityLabel(l10n.localized("quickchat.v2.action.close"))
            repickButton.updateAccessibilityLabel(l10n.localized("quickchat.v2.action.repick_screen"))
            openInMainButton.updateAccessibilityLabel(l10n.localized("quickchat.action.open_in_main"))
            repickBanner.refreshLocalization()
        }

        let bot = activeBotID.flatMap { workspaceStore.bot(for: $0) }
            ?? workspaceStore.selectedBot
            ?? workspaceStore.bots.first
        let botID = bot?.id ?? activeBotID

        botCapsuleView.configure(
            bot: bot,
            fallbackTitle: "Fairy",
            accessibilityActionLabel: l10n.localized("quickchat.v2.action.switch_bot")
        )

        guard let botID else {
            messageScrollController.applySnapshot(
                bot: nil,
                messages: [],
                isStreaming: false,
                statusText: nil,
                hasMoreBefore: false,
                hasLoadedInitial: true,
                resetScrollToBottom: true
            )
            layoutSubviews()
            return
        }

        let thread = workspaceStore.threadStore.state(for: botID)
        let revision = thread.revision
        let shouldUpdateList = isSwitchingBot || lastAppliedBotID != botID || lastAppliedRevision != revision
        lastAppliedBotID = botID
        lastAppliedRevision = revision

        if shouldUpdateList {
            messageScrollController.applySnapshot(
                bot: bot,
                messages: thread.keyedMessages,
                isStreaming: thread.isStreaming,
                statusText: thread.activeStatusText,
                hasMoreBefore: thread.hasMoreBefore,
                hasLoadedInitial: thread.hasLoadedInitial,
                resetScrollToBottom: resetScrollToBottom
            )
        }

        composerView.updateState(
            draft: thread.draftText,
            quotedMessage: thread.quotedMessage,
            attachments: thread.pendingAttachments,
            isStreaming: thread.isStreaming,
            isSwitchingBot: isSwitchingBot,
            botName: bot?.name
        )
        layoutSubviews()
    }

    // MARK: - Private Layout & Wiring

    private func layoutSubviews() {
        let bounds = canvasRoot.bounds
        let w = bounds.width
        let h = bounds.height

        if let splitHost = splitEdgeHost {
            splitHost.view.frame = bounds
        } else {
            messageScrollController.view.frame = bounds
        }
        topFadeView.frame = NSRect(x: 0, y: 0, width: w, height: QuickChatFloatingLayout.miniChatTopChromeHeight + 8)
        topDragStrip.frame = NSRect(x: 0, y: 0, width: w, height: QuickChatFloatingLayout.miniChatTopChromeHeight)

        // All 3 floating top Liquid Glass controls aligned to centerY = 28pt (12pt top/left/right margins).
        let centerY: CGFloat = 28
        let sideMargin: CGFloat = 12
        let circleSize: CGFloat = 32
        let circleY = floor(centerY - circleSize * 0.5)

        closeButton.frame = NSRect(x: sideMargin, y: circleY, width: circleSize, height: circleSize)

        let rightSpacing: CGFloat = 8
        let openX = w - sideMargin - circleSize
        let repickX = openX - rightSpacing - circleSize
        openInMainButton.frame = NSRect(x: openX, y: circleY, width: circleSize, height: circleSize)
        repickButton.frame = NSRect(x: repickX, y: circleY, width: circleSize, height: circleSize)

        // UI-P0-2: Respect asymmetric left (44pt) vs right (84pt) top-bar geometry and clamp strictly inside
        // [closeButton.maxX + 8, repickButton.minX - 8] across 360-640pt widths (zero collision!).
        let minCapsuleX = closeButton.frame.maxX + 8
        let maxCapsuleRight = repickX - 8
        let availableCenterW = max(100, maxCapsuleRight - minCapsuleX)
        let capsuleSize = botCapsuleView.intrinsicContentSize
        let capsuleW = min(capsuleSize.width, availableCenterW)
        let capsuleH: CGFloat = 34
        let centeredX = floor((w - capsuleW) * 0.5)
        let clampedX = min(max(minCapsuleX, centeredX), max(minCapsuleX, maxCapsuleRight - capsuleW))
        botCapsuleView.frame = NSRect(
            x: clampedX,
            y: floor(centerY - capsuleH * 0.5),
            width: capsuleW,
            height: capsuleH
        )

        let composerH = composerView.currentTotalHeight
        composerView.frame = NSRect(x: 0, y: h - composerH, width: w, height: composerH)

        var bottomInset = composerH + 10
        if hasPendingRepickContext && !repickBanner.isHidden {
            let bannerH: CGFloat = 32
            let bannerW = max(160, w - 24)
            repickBanner.frame = NSRect(x: 12, y: composerView.frame.minY - bannerH - 4, width: bannerW, height: bannerH)
            bottomInset += bannerH + 6
        }

        messageScrollController.updateContentInsets(
            top: QuickChatFloatingLayout.miniChatTopChromeHeight,
            bottom: bottomInset
        )
    }

    private func wireMessageCallbacks() {
        // R1-P0-5 / UI-P1-7: Wire 100% of MessageRowCallbacks 1:1 with ChatSplitPaneController.
        messageScrollController.callbacks = MessageRowCallbacks(
            onQuoteMessage: { [weak self] msg in
                guard let self, let botID = self.activeBotID else { return }
                let thread = self.workspaceStore.threadStore.state(for: botID)
                thread.quotedMessage = msg
                thread.bumpVersion()
                self.syncFromThread()
                self.focusComposer()
            },
            onRetryTurnGroup: { [weak self] msgID in
                guard let self, let botID = self.activeBotID else { return }
                Task { @MainActor [weak self] in
                    await self?.workspaceStore.threadStore.retryTurnGroup(botID: botID, messageID: msgID)
                }
            },
            onSubmitQuestion: { [weak self] questionID, answers in
                guard let self, let botID = self.activeBotID else { return }
                Task { @MainActor [weak self] in
                    await self?.workspaceStore.threadStore.submitQuestionAnswer(
                        botID: botID,
                        questionID: questionID,
                        answers: answers
                    )
                }
            },
            onSkipQuestion: { [weak self] questionID in
                guard let self, let botID = self.activeBotID else { return }
                Task { @MainActor [weak self] in
                    await self?.workspaceStore.threadStore.skipQuestion(botID: botID, questionID: questionID)
                }
            },
            onApproveTool: { [weak self] approvalID, remember in
                guard let self, let botID = self.activeBotID else { return }
                Task { @MainActor [weak self] in
                    await self?.workspaceStore.threadStore.approveToolApproval(
                        botID: botID,
                        approvalID: approvalID,
                        rememberForTurn: remember
                    )
                }
            },
            onCancelTool: { [weak self] approvalID in
                guard let self, let botID = self.activeBotID else { return }
                Task { @MainActor [weak self] in
                    await self?.workspaceStore.threadStore.cancelToolApproval(botID: botID, approvalID: approvalID)
                }
            },
            onStopTool: { [weak self] approvalID in
                guard let self, let botID = self.activeBotID else { return }
                Task { @MainActor [weak self] in
                    await self?.workspaceStore.threadStore.stopToolApproval(botID: botID, approvalID: approvalID)
                }
            },
            onResumeBrowserHandoff: { [weak self] handoffID in
                guard let self, let botID = self.activeBotID else { return }
                let epoch = self.workspaceStore.threadStore.state(for: botID).ledger.browserHandoff(id: handoffID)?.sessionEpoch
                Task { @MainActor [weak self] in
                    await self?.workspaceStore.threadStore.resumeBrowserHandoff(
                        botID: botID,
                        handoffID: handoffID,
                        sessionEpoch: epoch
                    )
                }
            },
            onCancelBrowserHandoff: { [weak self] handoffID in
                guard let self, let botID = self.activeBotID else { return }
                Task { @MainActor [weak self] in
                    await self?.workspaceStore.threadStore.cancelBrowserHandoff(botID: botID, handoffID: handoffID)
                }
            },
            onOpenBrowserWindow: { [weak self] in
                self?.workspaceStore.threadStore.onOpenBrowserWindow?()
            },
            onRequestLoadOlder: { [weak self] in
                guard let self, let botID = self.activeBotID else { return }
                self.messageScrollController.capturePrependAnchor()
                Task { @MainActor [weak self] in
                    guard let self else { return }
                    let loaded = await self.workspaceStore.threadStore.loadOlderMessages(botID: botID)
                    if loaded == 0 {
                        self.messageScrollController.cancelPendingPrependIfNeeded()
                    }
                }
            }
        )
    }

    private func wireComposerCallbacks() {
        composerView.onSend = { [weak self] in
            guard let self else { return }
            let text = self.composerView.textView.string
            self.onSendMessage?(text)
        }
        composerView.onStop = { [weak self] in
            self?.onStopRun?()
        }
        composerView.onDraftChanged = { [weak self] draft in
            guard let self, let botID = self.activeBotID else { return }
            self.workspaceStore.threadStore.state(for: botID).draftText = draft
        }
        composerView.onClearQuote = { [weak self] in
            guard let self, let botID = self.activeBotID else { return }
            let thread = self.workspaceStore.threadStore.state(for: botID)
            thread.quotedMessage = nil
            thread.bumpVersion()
            self.syncFromThread()
        }
        composerView.onPickAttachments = { [weak self] urls in
            guard let self, let botID = self.activeBotID else { return }
            Task { @MainActor [weak self] in
                for url in urls {
                    await self?.workspaceStore.threadStore.uploadAttachment(botID: botID, fileURL: url)
                }
                self?.syncFromThread()
            }
        }
        composerView.onPasteImage = { [weak self] image in
            guard let self, let botID = self.activeBotID else { return }
            Task { @MainActor [weak self] in
                await self?.workspaceStore.threadStore.uploadPastedImage(botID: botID, image: image)
                self?.syncFromThread()
            }
        }
        composerView.onRemoveAttachment = { [weak self] id in
            guard let self, let botID = self.activeBotID else { return }
            Task { @MainActor [weak self] in
                await self?.workspaceStore.threadStore.removePendingAttachment(botID: botID, localID: id)
                self?.syncFromThread()
            }
        }
        composerView.onTotalHeightChanged = { [weak self] _ in
            self?.layoutSubviews()
        }
    }

    private func presentBotSwitcherMenu() {
        let bots = workspaceStore.bots
        guard !bots.isEmpty else { return }

        let menu = NSMenu(title: session.languageCoordinator.localized("quickchat.v2.action.switch_bot"))
        for bot in bots {
            let item = NSMenuItem(title: bot.name, action: #selector(handleBotMenuSelected(_:)), keyEquivalent: "")
            item.target = self
            item.representedObject = bot.id
            item.state = (bot.id == activeBotID) ? .on : .off
            menu.addItem(item)
        }

        onMenuTrackingChanged?(true)
        // R1-P1-9: botCapsuleView is non-flipped (y = 0 at bottom), so y = -4 opens the menu cleanly BELOW the pill.
        let origin = NSPoint(x: 0, y: -4)
        menu.popUp(positioning: nil, at: origin, in: botCapsuleView)
        botCapsuleView.resetHoverState()
        onMenuTrackingChanged?(false)
    }

    @objc private func handleBotMenuSelected(_ sender: NSMenuItem) {
        guard let botID = sender.representedObject as? String else { return }
        setActiveBot(id: botID)
        onBotSelected?(botID)
    }

    private func restartObservingActiveThread() {
        observationGeneration &+= 1
        observeLoop(generation: observationGeneration)
    }

    private func observeLoop(generation: UInt64) {
        guard observationGeneration == generation else { return }
        withObservationTracking {
            if let botID = activeBotID {
                let thread = workspaceStore.threadStore.state(for: botID)
                _ = thread.revision
                _ = thread.isStreaming
                _ = thread.quotedMessage?.id
                _ = thread.pendingAttachments.count
            }
            _ = workspaceStore.bots.count
            _ = session.languageCoordinator.revision
        } onChange: { [weak self] in
            Task { @MainActor [weak self] in
                guard let self, self.observationGeneration == generation else { return }
                self.syncFromThread(resetScrollToBottom: false, isSwitchingBot: false)
                self.observeLoop(generation: generation)
            }
        }
    }
}

// MARK: - Morphable Stage 2 / Stage 3 Floating Panel

public enum QuickChatFloatingPanelMode: Equatable, Sendable {
    case hidden
    case capsule
    case miniChat
}

@MainActor
public final class QuickChatFloatingPanel: NSPanel {
    public var onEscapePressed: (() -> Bool)?

    public init(contentRect: NSRect) {
        super.init(
            contentRect: contentRect,
            styleMask: [.borderless, .nonactivatingPanel, .resizable],
            backing: .buffered,
            defer: false
        )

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
    }

    public override var canBecomeKey: Bool { true }
    public override var canBecomeMain: Bool { false }

    public override func constrainFrameRect(_ frameRect: NSRect, to screen: NSScreen?) -> NSRect {
        frameRect
    }

    public override func cancelOperation(_ sender: Any?) {
        if hasActiveIMEMarkedText { return }
        if onEscapePressed?() == true { return }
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
        if let client = firstResponder as? NSTextInputClient, client.hasMarkedText() {
            return true
        }
        return false
    }
}

/// Manages the single morphable `QuickChatFloatingPanel` transitioning seamlessly
/// between Stage 2 (`QuickChatCapsuleView`) and Stage 3 (`QuickChatMiniChatViewController`).
@MainActor
public final class QuickChatFloatingPanelController: NSObject, NSWindowDelegate {
    public let panel: QuickChatFloatingPanel
    public let capsuleView: QuickChatCapsuleView
    public let miniChatController: QuickChatMiniChatViewController

    public private(set) var mode: QuickChatFloatingPanelMode = .hidden
    public var onEscapePressed: (() -> Bool)?

    private var anchoredVisibleFrame: CGRect = CGRect(x: 0, y: 0, width: 1440, height: 900)
    private var lastMiniChatSize: CGSize = QuickChatFloatingLayout.miniChatDefaultSize
    private var fadeGeneration: UInt64 = 0

    public init(session: AppSessionController, workspaceStore: WorkspaceStore) {
        let initialRect = NSRect(x: 0, y: 0, width: QuickChatFloatingLayout.capsuleDefaultWidth, height: QuickChatFloatingLayout.capsuleSingleLineHeight)
        self.panel = QuickChatFloatingPanel(contentRect: initialRect)
        self.capsuleView = QuickChatCapsuleView(l10n: session.languageCoordinator, frame: NSRect(origin: .zero, size: initialRect.size))
        self.miniChatController = QuickChatMiniChatViewController(session: session, workspaceStore: workspaceStore)
        super.init()

        panel.delegate = self
        panel.onEscapePressed = { [weak self] in
            self?.onEscapePressed?() ?? false
        }

        capsuleView.onPreferredHeightChanged = { [weak self] desiredHeight in
            self?.resizeCapsuleHeight(desiredHeight)
        }
    }

    public func presentCapsule(
        anchoredTo pickedAppKitRect: CGRect?,
        in visibleFrame: CGRect,
        botName: String,
        context: QuickChatCapsuleContextDisplay?,
        hasReadyScreenshot: Bool,
        initialText: String,
        triggeringKeyEvent: NSEvent? = nil
    ) {
        fadeGeneration &+= 1
        anchoredVisibleFrame = visibleFrame
        mode = .capsule

        panel.minSize = NSSize(width: QuickChatFloatingLayout.capsuleMinWidth, height: QuickChatFloatingLayout.capsuleSingleLineHeight)
        panel.maxSize = NSSize(width: QuickChatFloatingLayout.capsuleMaxWidth, height: QuickChatFloatingLayout.capsuleMaxHeight)

        let targetFrame = QuickChatFloatingLayout.capsuleFrame(
            anchoredTo: pickedAppKitRect,
            size: CGSize(
                width: QuickChatFloatingLayout.capsuleDefaultWidth,
                height: QuickChatFloatingLayout.capsuleSingleLineHeight
            ),
            in: visibleFrame
        )

        capsuleView.frame = NSRect(origin: .zero, size: targetFrame.size)
        capsuleView.configure(
            botName: botName,
            context: context,
            hasReadyScreenshot: hasReadyScreenshot,
            initialText: triggeringKeyEvent == nil ? initialText : ""
        )
        panel.contentView = capsuleView
        panel.setFrame(targetFrame, display: true)
        panel.alphaValue = 1.0
        panel.orderFrontRegardless()
        panel.makeKey()
        if let keyEvent = triggeringKeyEvent {
            capsuleView.forwardKeyEventToInput(keyEvent)
        } else {
            capsuleView.focusInput()
        }
    }

    public func morphToMiniChat(
        botID: String?,
        in visibleFrame: CGRect? = nil,
        animated: Bool = true
    ) {
        fadeGeneration &+= 1
        let effectiveVisible = visibleFrame ?? anchoredVisibleFrame
        anchoredVisibleFrame = effectiveVisible
        mode = .miniChat

        panel.minSize = QuickChatFloatingLayout.miniChatMinSize
        panel.maxSize = QuickChatFloatingLayout.miniChatMaxSize

        let targetFrame = QuickChatFloatingLayout.miniChatFrame(
            morphingFrom: panel.frame,
            targetSize: lastMiniChatSize,
            in: effectiveVisible
        )

        miniChatController.loadViewIfNeeded()
        miniChatController.setActiveBot(id: botID)
        miniChatController.view.frame = NSRect(origin: .zero, size: targetFrame.size)
        panel.contentView = miniChatController.view

        let shouldAnimate = animated && !FairyAccessibility.shouldReduceMotion
        if shouldAnimate {
            NSAnimationContext.runAnimationGroup { ctx in
                ctx.duration = QuickChatFloatingLayout.miniChatMorphDuration
                ctx.timingFunction = CAMediaTimingFunction(controlPoints: 0.22, 1.0, 0.36, 1.0)
                panel.animator().setFrame(targetFrame, display: true)
            }
        } else {
            panel.setFrame(targetFrame, display: true)
        }

        panel.alphaValue = 1.0
        panel.orderFrontRegardless()
        panel.makeKey()
        miniChatController.focusComposer()
    }

    public func temporarilyHideForRepick() {
        fadeGeneration &+= 1
        panel.orderOut(nil)
    }

    public func restoreMiniChatAfterRepick(pendingContext: QuickChatCapsuleContextDisplay?, hasReadyScreenshot: Bool = false) {
        fadeGeneration &+= 1
        mode = .miniChat
        miniChatController.setPendingRepickContext(pendingContext, hasReadyScreenshot: hasReadyScreenshot)
        panel.alphaValue = 1.0
        panel.orderFrontRegardless()
        panel.makeKey()
        miniChatController.focusComposer()
    }

    /// Performs a genuine `0.12s` `alphaValue: 1 -> 0` fade-out before ordering out the floating panel (UI-P1-4).
    /// Immediately cancelled if `presentCapsule` / `morphToMiniChat` / `hideImmediately` is called mid-fade.
    public func fadeOutAndHide(
        duration: TimeInterval = 0.12,
        onComplete: (@MainActor () -> Void)? = nil
    ) {
        fadeGeneration &+= 1
        let gen = fadeGeneration
        mode = .hidden

        guard panel.isVisible, duration > 0 else {
            panel.orderOut(nil)
            panel.alphaValue = 1.0
            onComplete?()
            return
        }

        NSAnimationContext.runAnimationGroup { ctx in
            ctx.duration = duration
            ctx.timingFunction = CAMediaTimingFunction(name: .easeOut)
            panel.animator().alphaValue = 0.0
        } completionHandler: { [weak self] in
            Task { @MainActor [weak self] in
                guard let self, self.fadeGeneration == gen else { return }
                self.panel.orderOut(nil)
                self.panel.alphaValue = 1.0
                onComplete?()
            }
        }
    }

    public func hideImmediately() {
        fadeGeneration &+= 1
        mode = .hidden
        panel.orderOut(nil)
        panel.alphaValue = 1.0
    }

    /// Screen center of the best Bot avatar anchor for Stage 4 fly-back.
    public func currentFlyBackOrigin() -> CGPoint {
        if mode == .miniChat, let topAvatar = miniChatController.topBotAvatarScreenCenter() {
            return topAvatar
        }
        return CGPoint(x: panel.frame.midX, y: panel.frame.midY)
    }

    public func windowDidResize(_ notification: Notification) {
        if mode == .miniChat {
            lastMiniChatSize = panel.frame.size
        }
    }

    private func resizeCapsuleHeight(_ desiredHeight: CGFloat) {
        guard mode == .capsule else { return }
        let clampedH = min(
            QuickChatFloatingLayout.capsuleMaxHeight,
            max(QuickChatFloatingLayout.capsuleSingleLineHeight, desiredHeight)
        )
        guard abs(panel.frame.height - clampedH) > 0.5 else { return }
        var next = panel.frame
        next.size.height = clampedH
        next = QuickChatFloatingLayout.clamp(
            next,
            within: anchoredVisibleFrame.insetBy(
                dx: QuickChatFloatingLayout.screenSafeMargin,
                dy: QuickChatFloatingLayout.screenSafeMargin
            )
        )
        panel.setFrame(next, display: true, animate: !FairyAccessibility.shouldReduceMotion)
        capsuleView.refreshChrome()
    }
}
