import AppKit
import CoreGraphics
import FairyCore
import Foundation
import QuartzCore

// MARK: - Pure Stage 1 Geometry & Key Handling Helpers

/// Deterministic geometry & keyboard rules for QuickChat V2.0 Stage 1 picker overlay.
public enum QuickChatPickerGeometry: Sendable {
    public static let dragThresholdPoints: CGFloat = 5.0
    public static let minimumMarqueeDimension: CGFloat = 12.0
    public static let highlightOutsetPoints: CGFloat = 4.0
    public static let cursorAvatarSize: CGFloat = 28.0
    public static let cursorAvatarOffsetX: CGFloat = 14.0
    public static let cursorAvatarOffsetY: CGFloat = -14.0 // Below pointer in AppKit Y-up
    public static let chipHeight: CGFloat = 30.0
    public static let chipMaxWidth: CGFloat = 320.0
    public static let chipVerticalGap: CGFloat = 8.0
    public static let topHeadroomThreshold: CGFloat = 42.0

    /// Returns continuous corner radius (`r8` for compact controls, `r10` for larger blocks).
    public static func highlightCornerRadius(for rect: CGRect) -> CGFloat {
        min(rect.width, rect.height) < 120 ? 8.0 : 10.0
    }

    /// Expands an AX/window rect outward by `4pt` while clamping cleanly within `screenFrame`.
    public static func expandedHighlightRect(
        for targetRect: CGRect,
        inScreenFrame screenFrame: CGRect
    ) -> CGRect {
        let outset = targetRect.standardized.insetBy(dx: -highlightOutsetPoints, dy: -highlightOutsetPoints)
        let clamped = outset.intersection(screenFrame.insetBy(dx: 1, dy: 1))
        return clamped.isNull ? targetRect.standardized : clamped
    }

    /// Anchors the `28×28pt` static 3D Bot sprite at `(+14pt, -14pt)` bottom-right of `pointer`
    /// in AppKit coordinates, flipping left/up near screen right/bottom edges so it is never clipped.
    public static func cursorAvatarFrame(
        forPointer pointer: CGPoint,
        inScreenFrame screenFrame: CGRect
    ) -> CGRect {
        let size = cursorAvatarSize
        let margin: CGFloat = 4.0

        var x = pointer.x + cursorAvatarOffsetX
        if x + size > screenFrame.maxX - margin {
            x = pointer.x - cursorAvatarOffsetX - size
        }

        // In AppKit Y-up, bottom-right means y below pointer: pointer.y + (-14) - size
        var y = pointer.y + cursorAvatarOffsetY - size
        if y < screenFrame.minY + margin {
            y = pointer.y - cursorAvatarOffsetY
        }

        x = min(max(screenFrame.minX + margin, x), max(screenFrame.minX + margin, screenFrame.maxX - margin - size))
        y = min(max(screenFrame.minY + margin, y), max(screenFrame.minY + margin, screenFrame.maxY - margin - size))
        return CGRect(x: x, y: y, width: size, height: size)
    }

    /// Docks the `28×28pt` 3D Bot sprite centered across the bottom edge of a locked selection rect (Stage 2).
    public static func dockedAvatarFrame(
        forLockedRect lockedRect: CGRect,
        inScreenFrame screenFrame: CGRect
    ) -> CGRect {
        let size = cursorAvatarSize
        let margin: CGFloat = 6.0
        let rawX = lockedRect.midX - size * 0.5
        let rawY = lockedRect.minY - size * 0.5
        let x = min(max(screenFrame.minX + margin, rawX), max(screenFrame.minX + margin, screenFrame.maxX - margin - size))
        let y = min(max(screenFrame.minY + margin, rawY), max(screenFrame.minY + margin, screenFrame.maxY - margin - size))
        return CGRect(x: x, y: y, width: size, height: size)
    }

    /// Positions the `30pt` Liquid Glass chip `8pt` above the selection rect's top-left corner.
    /// Automatically flips inside top-left or below the selection when `< 42pt` headroom remains near screen top.
    public static func chipFrame(
        forSelectionRect selectionRect: CGRect,
        chipSize: CGSize,
        inScreenFrame screenFrame: CGRect
    ) -> CGRect {
        let margin: CGFloat = 8.0
        let headroomAbove = screenFrame.maxY - selectionRect.maxY
        let rawY: CGFloat
        var isFlippedInside = false
        if headroomAbove >= topHeadroomThreshold && (selectionRect.maxY + chipVerticalGap + chipSize.height <= screenFrame.maxY - margin) {
            rawY = selectionRect.maxY + chipVerticalGap
        } else if selectionRect.height >= chipSize.height + 16 {
            // Flip inside top-left of selection (inset +8pt on X too so chip clears 1.5pt left stroke: UI-P2-3)
            rawY = selectionRect.maxY - chipSize.height - chipVerticalGap
            isFlippedInside = true
        } else if selectionRect.minY - chipVerticalGap - chipSize.height >= screenFrame.minY + margin {
            // Flip below selection
            rawY = selectionRect.minY - chipVerticalGap - chipSize.height
        } else {
            rawY = max(screenFrame.minY + margin, screenFrame.maxY - chipSize.height - margin)
        }

        let maxX = max(screenFrame.minX + margin, screenFrame.maxX - margin - chipSize.width)
        let rawX = isFlippedInside ? (selectionRect.minX + margin) : selectionRect.minX
        let x = min(max(screenFrame.minX + margin, rawX), maxX)
        let maxY = max(screenFrame.minY + margin, screenFrame.maxY - margin - chipSize.height)
        let y = min(max(screenFrame.minY + margin, rawY), maxY)
        return CGRect(x: x, y: y, width: chipSize.width, height: chipSize.height)
    }

    /// Evaluates whether a drag gesture should become a manual marquee (`>= 5pt`) vs single click.
    public static func isMarqueeDrag(from start: CGPoint, to current: CGPoint) -> Bool {
        hypot(current.x - start.x, current.y - start.y) >= dragThresholdPoints
    }

    /// Evaluates whether a finalized marquee rectangle meets the `>= 12×12pt` minimum area threshold.
    public static func isValidMarqueeRect(_ rect: CGRect) -> Bool {
        let std = rect.standardized
        return std.width >= minimumMarqueeDimension && std.height >= minimumMarqueeDimension
    }

    /// Pure classifier for Stage 1 direct-type escape hatch (Owner decision):
    /// - Pressing `Return` (`36`/`76`) or `Space` (`49`) returns `""` (open centered Stage 2 capsule with empty text).
    /// - Pressing any printable character without `Cmd`/`Ctrl` returns that character string to seed the Stage 2 input.
    /// - Pressing `Esc`, modifiers, navigation, or function keys returns `nil`.
    public static func directTypeEscapeSeed(
        characters: String?,
        keyCode: UInt16,
        modifierFlags: NSEvent.ModifierFlags
    ) -> String? {
        let blockedModifiers: NSEvent.ModifierFlags = [.command, .control, .option]
        if !modifierFlags.intersection(blockedModifiers).isEmpty {
            return nil
        }

        // Escape (53), Tab (48), Backspace (51), Forward Delete (117), Arrows (123-126)
        let nonTriggerKeyCodes: Set<UInt16> = [53, 48, 51, 117, 123, 124, 125, 126, 115, 119, 116, 121]
        if nonTriggerKeyCodes.contains(keyCode) {
            return nil
        }

        // Return (36) / Numpad Enter (76) / Space (49) -> open plain Stage 2 capsule immediately
        if keyCode == 36 || keyCode == 76 || keyCode == 49 {
            return ""
        }

        guard let chars = characters, !chars.isEmpty else { return nil }
        let scalars = chars.unicodeScalars
        // Reject function keys (Private Use Area F700-F8FF) and ASCII control characters
        for scalar in scalars {
            if scalar.value < 0x20 || scalar.value == 0x7F {
                return nil
            }
            if scalar.value >= 0xF700 && scalar.value <= 0xF8FF {
                return nil
            }
        }
        return chars
    }
}

// MARK: - Stage 1 Picker Events

public enum QuickChatPickerAction: Equatable {
    case clickedElement(QuickChatProbeResult, pointerAppKitPoint: CGPoint)
    case completedMarquee(appKitRect: CGRect, validation: QuickChatMarqueeValidation, releaseAppKitPoint: CGPoint)
    case directTypeEscape(initialText: String)
    case cancelled(fromAppKitPoint: CGPoint)
    case openPrivacyPane(SystemPrivacyPane)
}

// MARK: - Stage 1 Floating Liquid Glass Chip (`30pt`, `r15`)

/// Top-left `30pt` Liquid Glass (`NSGlassEffectView(.regular)` on macOS 26+, `.hudWindow` on 14–15,
/// solid `surfaceElevatedNS` under Reduce Transparency) chip displaying:
/// `[18×18pt r4 app icon] AppName · First line snippet…` (or marquee dimensions / protected warning).
@MainActor
public final class QuickChatPickerChipView: NSView {
    private let solidBackdrop = NSView()
    private let visualEffect = NSVisualEffectView()
    private var glassEffectView: NSView?
    private let contentContainer = NSView()
    private let iconImageView = NSImageView()
    private let labelField = NSTextField(labelWithString: "")

    private var cachedAppName: String = ""
    private var cachedSnippet: String = ""
    private var cachedIsProtected: Bool = false
    private var cachedIsDimensions: Bool = false
    private nonisolated(unsafe) var accessibilityObserver: NSObjectProtocol?

    public override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        wantsLayer = true
        layer?.masksToBounds = false

        solidBackdrop.wantsLayer = true
        solidBackdrop.layer?.cornerRadius = QuickChatPickerGeometry.chipHeight * 0.5
        solidBackdrop.layer?.cornerCurve = .continuous
        solidBackdrop.layer?.masksToBounds = true
        solidBackdrop.autoresizingMask = [.width, .height]
        addSubview(solidBackdrop)

        visualEffect.material = .hudWindow
        visualEffect.blendingMode = .behindWindow
        visualEffect.state = .active
        visualEffect.wantsLayer = true
        visualEffect.layer?.cornerRadius = QuickChatPickerGeometry.chipHeight * 0.5
        visualEffect.layer?.cornerCurve = .continuous
        visualEffect.layer?.masksToBounds = true
        visualEffect.autoresizingMask = [.width, .height]
        solidBackdrop.addSubview(visualEffect)

        if #available(macOS 26.0, *) {
            let glass = NSGlassEffectView()
            glass.cornerRadius = QuickChatPickerGeometry.chipHeight * 0.5
            glass.style = .regular
            glass.autoresizingMask = [.width, .height]
            solidBackdrop.addSubview(glass)
            self.glassEffectView = glass
        }

        contentContainer.wantsLayer = true
        contentContainer.layer?.backgroundColor = NSColor.clear.cgColor
        contentContainer.autoresizingMask = [.width, .height]
        solidBackdrop.addSubview(contentContainer)

        iconImageView.imageScaling = .scaleProportionallyUpOrDown
        iconImageView.wantsLayer = true
        iconImageView.layer?.cornerRadius = 4
        iconImageView.layer?.cornerCurve = .continuous
        iconImageView.layer?.masksToBounds = true
        contentContainer.addSubview(iconImageView)

        labelField.isEditable = false
        labelField.isSelectable = false
        labelField.isBordered = false
        labelField.drawsBackground = false
        labelField.lineBreakMode = .byTruncatingTail
        labelField.maximumNumberOfLines = 1
        labelField.usesSingleLineMode = true
        contentContainer.addSubview(labelField)

        accessibilityObserver = NSWorkspace.shared.notificationCenter.addObserver(
            forName: NSWorkspace.accessibilityDisplayOptionsDidChangeNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor [weak self] in
                self?.refreshChrome()
            }
        }

        refreshChrome()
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
        rebuildAttributedTitle()
    }

    public override func layout() {
        super.layout()
        solidBackdrop.frame = bounds
        visualEffect.frame = solidBackdrop.bounds
        glassEffectView?.frame = solidBackdrop.bounds
        if let glass = glassEffectView, !glass.isHidden {
            contentContainer.frame = glass.bounds
        } else {
            contentContainer.frame = solidBackdrop.bounds
        }

        let leading: CGFloat = 7
        let trailing: CGFloat = 12
        let spacing: CGFloat = 6
        let iconSize: CGFloat = 18
        let hasIcon = iconImageView.image != nil

        var textX = leading
        if hasIcon {
            iconImageView.isHidden = false
            iconImageView.frame = NSRect(
                x: leading,
                y: floor((bounds.height - iconSize) * 0.5),
                width: iconSize,
                height: iconSize
            )
            textX = leading + iconSize + spacing
        } else {
            iconImageView.isHidden = true
            textX = 12
        }

        let labelH: CGFloat = 18
        let labelW = max(12, bounds.width - textX - trailing)
        labelField.frame = NSRect(
            x: textX,
            y: floor((bounds.height - labelH) * 0.5),
            width: labelW,
            height: labelH
        )
    }

    public func configure(
        appIcon: NSImage?,
        appName: String,
        snippet: String,
        isProtected: Bool = false,
        isMonospaceDimensions: Bool = false
    ) -> CGSize {
        cachedAppName = appName
        cachedSnippet = snippet
        cachedIsProtected = isProtected
        cachedIsDimensions = isMonospaceDimensions

        if isProtected {
            let symbol = NSImage(systemSymbolName: "lock.shield.fill", accessibilityDescription: nil)
            symbol?.isTemplate = true
            iconImageView.image = symbol
            iconImageView.contentTintColor = FairyTheme.semanticDangerNS
        } else {
            iconImageView.contentTintColor = nil
            iconImageView.image = appIcon
        }

        rebuildAttributedTitle()
        refreshChrome()

        let measuredText = ceil(labelField.attributedStringValue.size().width)
        let leading: CGFloat = iconImageView.image != nil ? (7 + 18 + 6) : 12
        let trailing: CGFloat = 12
        let width = min(QuickChatPickerGeometry.chipMaxWidth, max(72, leading + measuredText + trailing))
        let size = CGSize(width: ceil(width), height: QuickChatPickerGeometry.chipHeight)
        frame.size = size
        needsLayout = true
        return size
    }

    private func rebuildAttributedTitle() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            let result = NSMutableAttributedString()
            if cachedIsDimensions {
                let font = NSFont.monospacedDigitSystemFont(ofSize: 12.5, weight: .medium)
                result.append(NSAttributedString(
                    string: cachedAppName,
                    attributes: [.font: font, .foregroundColor: FairyTheme.inkPrimaryNS]
                ))
            } else {
                let nameColor = cachedIsProtected ? FairyTheme.semanticDangerNS : FairyTheme.inkPrimaryNS
                if !cachedAppName.isEmpty {
                    result.append(NSAttributedString(
                        string: cachedAppName,
                        attributes: [
                            .font: NSFont.systemFont(ofSize: 13, weight: .semibold),
                            .foregroundColor: nameColor,
                        ]
                    ))
                }
                if !cachedSnippet.isEmpty {
                    if !cachedAppName.isEmpty {
                        result.append(NSAttributedString(
                            string: " · ",
                            attributes: [
                                .font: NSFont.systemFont(ofSize: 13, weight: .regular),
                                .foregroundColor: FairyTheme.inkMutedNS,
                            ]
                        ))
                    }
                    result.append(NSAttributedString(
                        string: cachedSnippet,
                        attributes: [
                            .font: NSFont.systemFont(ofSize: 13, weight: .regular),
                            .foregroundColor: cachedIsProtected ? FairyTheme.semanticDangerNS : FairyTheme.inkSecondaryNS,
                        ]
                    ))
                }
            }
            labelField.attributedStringValue = result
        }
    }

    private func refreshChrome() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            let reduceTrans = FairyAccessibility.shouldReduceTransparency
            let shadow = NSShadow()
            shadow.shadowColor = NSColor(calibratedWhite: 0, alpha: 0.16)
            shadow.shadowBlurRadius = 10
            shadow.shadowOffset = NSSize(width: 0, height: -2)
            self.shadow = shadow

            if #available(macOS 26.0, *), !reduceTrans, let glass = glassEffectView as? NSGlassEffectView {
                visualEffect.isHidden = true
                visualEffect.state = .inactive
                glass.isHidden = false
                glass.cornerRadius = QuickChatPickerGeometry.chipHeight * 0.5
                glass.tintColor = nil
                if glass.contentView !== contentContainer {
                    contentContainer.removeFromSuperview()
                    glass.contentView = contentContainer
                }
                solidBackdrop.layer?.backgroundColor = NSColor.clear.cgColor
                solidBackdrop.layer?.borderWidth = 0
                solidBackdrop.layer?.borderColor = nil
            } else {
                if #available(macOS 26.0, *), let glass = glassEffectView as? NSGlassEffectView {
                    if glass.contentView === contentContainer {
                        glass.contentView = nil
                    }
                    glass.isHidden = true
                }
                if contentContainer.superview !== solidBackdrop {
                    solidBackdrop.addSubview(contentContainer)
                }
                visualEffect.isHidden = reduceTrans
                visualEffect.state = reduceTrans ? .inactive : .active
                solidBackdrop.layer?.backgroundColor = reduceTrans
                    ? FairyTheme.surfaceElevatedNS.cgColor
                    : NSColor.clear.cgColor
                solidBackdrop.layer?.borderWidth = FairyTheme.hairlineWidth
                solidBackdrop.layer?.borderColor = FairyTheme.hairlineDefaultNS.cgColor
            }
        }
    }
}

// MARK: - Stage 1 Per-Screen Overlay Canvas View

/// Draws the Stage 1 pure-neutral highlight / drag marquee box, top-left Liquid Glass chip,
/// static `28×28pt` 3D Bot avatar follower (or Stage 2 docked avatar), and subtle non-blocking TCC hint pill.
@MainActor
public final class QuickChatPickerCanvasView: NSView {
    public var onOpenPrivacyPane: ((SystemPrivacyPane) -> Void)?

    public let highlightBoxLayer = CAShapeLayer()
    public let chipView = QuickChatPickerChipView(frame: .zero)
    public let avatarImageView = NSImageView(frame: NSRect(x: 0, y: 0, width: 28, height: 28))

    private let hintPillButton = NSButton(frame: .zero)
    private var hintPrivacyPane: SystemPrivacyPane?
    private var lastHintTitle: String?
    private var lastHintLayoutWidth: CGFloat = 0

    private var currentHighlightLocalRect: CGRect?
    private var isProtectedHighlight: Bool = false

    public override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        wantsLayer = true
        layer?.backgroundColor = NSColor.clear.cgColor

        highlightBoxLayer.isHidden = true
        highlightBoxLayer.lineWidth = 1.5
        layer?.addSublayer(highlightBoxLayer)

        chipView.isHidden = true
        addSubview(chipView)

        avatarImageView.imageScaling = .scaleProportionallyUpOrDown
        avatarImageView.wantsLayer = true
        avatarImageView.isHidden = true
        let avatarShadow = NSShadow()
        avatarShadow.shadowColor = NSColor(calibratedWhite: 0, alpha: 0.20)
        avatarShadow.shadowBlurRadius = 4
        avatarShadow.shadowOffset = NSSize(width: 0, height: -2)
        avatarImageView.shadow = avatarShadow
        addSubview(avatarImageView)

        hintPillButton.isBordered = false
        hintPillButton.wantsLayer = true
        hintPillButton.layer?.cornerRadius = 13
        hintPillButton.layer?.cornerCurve = .continuous
        hintPillButton.layer?.borderWidth = FairyTheme.hairlineWidth
        hintPillButton.font = NSFont.systemFont(ofSize: 12, weight: .medium)
        hintPillButton.target = self
        hintPillButton.action = #selector(handleHintPillClicked)
        hintPillButton.isHidden = true
        addSubview(hintPillButton)

        applyHighlightColors()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    public override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        applyHighlightColors()
        applyHintPillColors()
    }

    public func setAvatarImage(_ image: NSImage?) {
        avatarImageView.image = image
    }

    public func updateCursorAvatar(localFrame: CGRect?, visible: Bool) {
        guard visible, let localFrame, avatarImageView.image != nil else {
            avatarImageView.isHidden = true
            return
        }
        avatarImageView.frame = localFrame
        avatarImageView.isHidden = false
    }

    public func updateHighlight(
        localRect: CGRect?,
        isProtected: Bool,
        animated: Bool
    ) {
        isProtectedHighlight = isProtected
        guard let rect = localRect, rect.width >= 2, rect.height >= 2 else {
            currentHighlightLocalRect = nil
            highlightBoxLayer.isHidden = true
            return
        }

        let radius = QuickChatPickerGeometry.highlightCornerRadius(for: rect)
        let newPath = CGPath(roundedRect: rect, cornerWidth: radius, cornerHeight: radius, transform: nil)
        let shouldAnimate = animated
            && !FairyAccessibility.shouldReduceMotion
            && !highlightBoxLayer.isHidden
            && currentHighlightLocalRect != nil

        currentHighlightLocalRect = rect
        applyHighlightColors()

        if shouldAnimate, let oldPath = highlightBoxLayer.presentation()?.path ?? highlightBoxLayer.path {
            let anim = CABasicAnimation(keyPath: "path")
            anim.fromValue = oldPath
            anim.toValue = newPath
            anim.duration = 0.10
            anim.timingFunction = CAMediaTimingFunction(name: .easeOut)
            highlightBoxLayer.path = newPath
            highlightBoxLayer.add(anim, forKey: "highlightPath")
        } else {
            CATransaction.begin()
            CATransaction.setDisableActions(true)
            highlightBoxLayer.path = newPath
            highlightBoxLayer.isHidden = false
            CATransaction.commit()
        }
    }

    public func updateChip(
        appIcon: NSImage?,
        appName: String,
        snippet: String,
        isProtected: Bool,
        isMonospaceDimensions: Bool,
        selectionLocalRect: CGRect
    ) {
        let chipSize = chipView.configure(
            appIcon: appIcon,
            appName: appName,
            snippet: snippet,
            isProtected: isProtected,
            isMonospaceDimensions: isMonospaceDimensions
        )
        let frame = QuickChatPickerGeometry.chipFrame(
            forSelectionRect: selectionLocalRect,
            chipSize: chipSize,
            inScreenFrame: bounds
        )
        chipView.frame = frame
        chipView.isHidden = false
    }

    public func hideChip() {
        chipView.isHidden = true
    }

    public func configureTCCHint(title: String?, pane: SystemPrivacyPane?) {
        hintPrivacyPane = pane
        guard let title, !title.isEmpty else {
            lastHintTitle = nil
            hintPillButton.isHidden = true
            return
        }
        // R1-P2-4: Avoid redundant 60-120Hz sizeToFit() calls on every pointer move.
        if lastHintTitle == title, abs(lastHintLayoutWidth - bounds.width) <= 0.5, !hintPillButton.isHidden {
            return
        }
        lastHintTitle = title
        lastHintLayoutWidth = bounds.width
        hintPillButton.title = "  \(title)  "
        hintPillButton.sizeToFit()
        let w = min(bounds.width - 32, max(160, hintPillButton.frame.width + 12))
        let h: CGFloat = 26
        hintPillButton.frame = NSRect(
            x: floor((bounds.width - w) * 0.5),
            y: 28,
            width: w,
            height: h
        )
        applyHintPillColors()
        hintPillButton.isHidden = false
    }

    @objc private func handleHintPillClicked() {
        if let pane = hintPrivacyPane {
            onOpenPrivacyPane?(pane)
        }
    }

    private func applyHighlightColors() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            let isDark = FairyTheme.isDarkAppearance(effectiveAppearance)
            if isProtectedHighlight {
                highlightBoxLayer.strokeColor = FairyTheme.semanticDangerNS.withAlphaComponent(0.72).cgColor
                highlightBoxLayer.fillColor = FairyTheme.semanticDangerNS.withAlphaComponent(0.08).cgColor
            } else {
                // Strictly 100% pure neutral gray (R == G == B) — zero system blue!
                // Light: stroke rgba(23,23,23,0.48) / fill rgba(0,0,0,0.06)
                // Dark:  stroke rgba(255,255,255,0.56) / fill rgba(255,255,255,0.08)
                let stroke = isDark
                    ? NSColor(srgbRed: 1.0, green: 1.0, blue: 1.0, alpha: 0.56)
                    : NSColor(srgbRed: 23.0 / 255.0, green: 23.0 / 255.0, blue: 23.0 / 255.0, alpha: 0.48)
                let fill = isDark
                    ? NSColor(srgbRed: 1.0, green: 1.0, blue: 1.0, alpha: 0.08)
                    : NSColor(srgbRed: 0.0, green: 0.0, blue: 0.0, alpha: 0.06)
                highlightBoxLayer.strokeColor = stroke.cgColor
                highlightBoxLayer.fillColor = fill.cgColor
            }
            highlightBoxLayer.lineWidth = 1.5
        }
    }

    private func applyHintPillColors() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            hintPillButton.layer?.backgroundColor = FairyTheme.surfaceElevatedNS.withAlphaComponent(0.92).cgColor
            hintPillButton.layer?.borderColor = FairyTheme.hairlineDefaultNS.cgColor
            hintPillButton.contentTintColor = FairyTheme.inkSecondaryNS
            let title = hintPillButton.title
            hintPillButton.attributedTitle = NSAttributedString(
                string: title,
                attributes: [
                    .font: NSFont.systemFont(ofSize: 12, weight: .medium),
                    .foregroundColor: FairyTheme.inkSecondaryNS,
                ]
            )
        }
    }
}

// MARK: - Per-Screen Borderless Transparent Overlay Panel

@MainActor
internal final class QuickChatPickerOverlayPanel: NSPanel {
    let canvasView: QuickChatPickerCanvasView
    let screenFrame: CGRect

    var onMouseMoved: ((CGPoint) -> Void)?
    var onMouseDown: ((CGPoint) -> Void)?
    var onMouseDragged: ((CGPoint) -> Void)?
    var onMouseUp: ((CGPoint) -> Void)?
    var onRightClick: ((CGPoint) -> Void)?
    var onKeyDown: ((NSEvent) -> Bool)?

    init(screenFrame: CGRect) {
        self.screenFrame = screenFrame
        self.canvasView = QuickChatPickerCanvasView(frame: NSRect(origin: .zero, size: screenFrame.size))
        super.init(
            contentRect: screenFrame,
            styleMask: [.borderless, .nonactivatingPanel],
            backing: .buffered,
            defer: false
        )

        isOpaque = false
        backgroundColor = .clear
        hasShadow = false
        isFloatingPanel = true
        hidesOnDeactivate = false
        isReleasedWhenClosed = false
        acceptsMouseMovedEvents = true
        ignoresMouseEvents = false
        level = NSWindow.Level(rawValue: Int(CGWindowLevelForKey(.popUpMenuWindow)) + 2)
        collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary, .stationary, .ignoresCycle]
        contentView = canvasView
    }

    override var canBecomeKey: Bool { true }
    override var canBecomeMain: Bool { false }

    override func mouseMoved(with event: NSEvent) {
        onMouseMoved?(NSEvent.mouseLocation)
    }

    override func mouseDown(with event: NSEvent) {
        onMouseDown?(NSEvent.mouseLocation)
    }

    override func mouseDragged(with event: NSEvent) {
        onMouseDragged?(NSEvent.mouseLocation)
    }

    override func mouseUp(with event: NSEvent) {
        onMouseUp?(NSEvent.mouseLocation)
    }

    override func rightMouseDown(with event: NSEvent) {
        onRightClick?(NSEvent.mouseLocation)
    }

    override func keyDown(with event: NSEvent) {
        // R1-P1-5: Always consume key events in active Stage 1 picking overlay so unhandled
        // navigation/modifier keys never propagate to super.keyDown and emit NSBeep().
        _ = onKeyDown?(event)
    }

    override func cancelOperation(_ sender: Any?) {
        onRightClick?(NSEvent.mouseLocation)
    }
}

// MARK: - Stage 1 Multi-Screen Picker Overlay Controller

/// Manages one borderless transparent `NSPanel` per active `NSScreen` for QuickChat V2.0 Stage 1:
/// - Tracks pointer across displays at 60–120Hz with a `28×28pt` static 3D Bot avatar (`BotAvatarMacStaticCache`, 0 `MTKView`)
/// - Coordinates with `QuickChatElementProbeEngine` for live AX/window highlighting + Liquid Glass chip
/// - Handles single-click element pick, `>= 5pt` manual drag marquee with `ForbiddenTargets` overlap guard,
///   pure keyboard direct-type escape hatch, and `Esc` / right-click cancel.
/// - Preserves locked selection outline (`ignoresMouseEvents = true`) with docked 3D Bot sprite during Stage 2.
@MainActor
public final class QuickChatPickerOverlayController {
    private struct LockedStage2VisualState {
        let appKitRect: CGRect
        let bot: BotDTO?
        let isProtected: Bool
        let isCustomRegion: Bool
    }

    public var onAction: ((QuickChatPickerAction) -> Void)?
    public var onDirectTypeKeyEvent: ((NSEvent) -> Void)?
    public var onDraggingStateChanged: ((Bool) -> Void)?

    public private(set) var isActive: Bool = false
    public private(set) var isLockedForStage2: Bool = false
    public private(set) var isDraggingMarquee: Bool = false
    public private(set) var lastProbeResult: QuickChatProbeResult?
    public private(set) var lastPointerLocation: CGPoint = .zero

    private let probeEngine: QuickChatElementProbeEngine
    private let l10n: LanguageCoordinator
    private let installSystemMonitors: Bool
    private let asyncProbeOnMouseUp: Bool
    private let screenFramesProvider: @MainActor () -> [CGRect]

    private var panels: [QuickChatPickerOverlayPanel] = []
    private var activeBot: BotDTO?
    private var cachedAvatarImage: NSImage?
    private var dragOriginAppKit: CGPoint?
    private var currentMarqueeAppKitRect: CGRect?
    private var axGranted: Bool = true
    private var screenRecordingGranted: Bool = true
    private var lockedStage2State: LockedStage2VisualState?
    private var lastAppliedCancelEpoch: UInt64 = 0
    private var lastAppliedProbeGeneration: UInt64 = 0
    private var cachedDragWindows: [QuickChatWindowCandidate]?
    private var dragSnapshotGeneration: UInt64 = 0
    private var clickGeneration: UInt64 = 0
    private var isResolvingClick: Bool = false
    private var fadeGeneration: UInt64 = 0

    private nonisolated(unsafe) var screenParamsObserver: NSObjectProtocol?
    private nonisolated(unsafe) var globalMouseMoveMonitor: Any?
    private nonisolated(unsafe) var globalKeyDownMonitor: Any?
    private nonisolated(unsafe) var localKeyDownMonitor: Any?

    var panelLevelsForTesting: [NSWindow.Level] {
        panels.map(\.level)
    }

    public var overlayWindowNumbers: Set<CGWindowID> {
        Set(panels.compactMap { panel in
            let num = panel.windowNumber
            return num > 0 ? CGWindowID(num) : nil
        })
    }

    public init(
        probeEngine: QuickChatElementProbeEngine,
        l10n: LanguageCoordinator,
        installSystemMonitors: Bool = true,
        asyncProbeOnMouseUp: Bool? = nil,
        screenFramesProvider: (@MainActor () -> [CGRect])? = nil
    ) {
        self.probeEngine = probeEngine
        self.l10n = l10n
        self.installSystemMonitors = installSystemMonitors
        self.asyncProbeOnMouseUp = asyncProbeOnMouseUp ?? installSystemMonitors
        self.screenFramesProvider = screenFramesProvider ?? {
            let frames = NSScreen.screens.map(\.frame)
            return frames.isEmpty ? [CGRect(x: 0, y: 0, width: 1440, height: 900)] : frames
        }

        screenParamsObserver = NotificationCenter.default.addObserver(
            forName: NSApplication.didChangeScreenParametersNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor [weak self] in
                self?.handleScreenParametersChanged()
            }
        }
    }

    deinit {
        if let observer = screenParamsObserver {
            NotificationCenter.default.removeObserver(observer)
        }
        if let m = globalMouseMoveMonitor {
            Task { @MainActor in NSEvent.removeMonitor(m) }
        }
        if let m = globalKeyDownMonitor {
            Task { @MainActor in NSEvent.removeMonitor(m) }
        }
        if let m = localKeyDownMonitor {
            Task { @MainActor in NSEvent.removeMonitor(m) }
        }
    }

    // MARK: - Stage 1 Lifecycle

    public func beginPicking(
        bot: BotDTO?,
        axGranted: Bool,
        screenRecordingGranted: Bool,
        initialPointerLocation: CGPoint? = nil
    ) {
        fadeGeneration &+= 1
        dragSnapshotGeneration &+= 1
        clickGeneration &+= 1
        isResolvingClick = false
        self.activeBot = bot
        self.axGranted = axGranted
        self.screenRecordingGranted = screenRecordingGranted
        self.isActive = true
        self.isLockedForStage2 = false
        self.lockedStage2State = nil
        self.isDraggingMarquee = false
        self.dragOriginAppKit = nil
        self.currentMarqueeAppKitRect = nil
        self.cachedDragWindows = nil
        self.lastProbeResult = nil
        self.lastAppliedCancelEpoch = probeEngine.currentCancelEpoch
        self.lastAppliedProbeGeneration = 0

        rebuildOverlayPanels()
        probeEngine.setExcludedWindowIDs(overlayWindowNumbers)
        installMonitorsIfNeeded()

        let pointer = initialPointerLocation ?? NSEvent.mouseLocation
        lastPointerLocation = pointer
        updatePointerPosition(pointer, forceProbe: true)

        let pickingLevel = NSWindow.Level(rawValue: Int(CGWindowLevelForKey(.popUpMenuWindow)) + 2)
        // Make the panel under the pointer key so keyboard direct-type & Esc work immediately
        // without activating the main Fairy window.
        if let targetPanel = panel(containing: pointer) ?? panels.first {
            targetPanel.level = pickingLevel
            targetPanel.orderFrontRegardless()
            targetPanel.makeKey()
        }
        for panel in panels {
            panel.level = pickingLevel
            panel.ignoresMouseEvents = false
            panel.alphaValue = 1.0
            panel.orderFrontRegardless()
        }
    }

    /// Transitions Stage 1 overlays into Stage 2 locked outline mode (`ignoresMouseEvents = true`)
    /// with the `28×28pt` 3D Bot sprite docked centered along the locked rect's bottom edge.
    /// Lowers overlay panel level below `.floating` so Stage 2's Liquid Glass capsule ALWAYS sits on top (UI-P0-1),
    /// and preserves `+4pt` expansion on non-custom element picks to avoid inward jump (UI-P1-6).
    public func lockSelectionForStage2(
        appKitRect: CGRect,
        bot: BotDTO?,
        isProtected: Bool,
        isCustomRegion: Bool = false
    ) {
        fadeGeneration &+= 1
        dragSnapshotGeneration &+= 1
        clickGeneration &+= 1
        isResolvingClick = false
        isActive = false
        isLockedForStage2 = true
        isDraggingMarquee = false
        dragOriginAppKit = nil
        currentMarqueeAppKitRect = nil
        cachedDragWindows = nil
        lockedStage2State = LockedStage2VisualState(
            appKitRect: appKitRect,
            bot: bot ?? activeBot,
            isProtected: isProtected,
            isCustomRegion: isCustomRegion
        )
        probeEngine.cancelAll()
        removeMonitors()

        if panels.isEmpty {
            rebuildOverlayPanels()
        }
        let avatar = staticAvatarImage(for: bot ?? activeBot)
        let stage2OverlayLevel = NSWindow.Level(rawValue: NSWindow.Level.floating.rawValue - 1)

        for panel in panels {
            panel.level = stage2OverlayLevel
            panel.alphaValue = 1.0
            panel.ignoresMouseEvents = true
            panel.canvasView.hideChip()
            panel.canvasView.configureTCCHint(title: nil, pane: nil)
            panel.canvasView.setAvatarImage(avatar)

            if panel.screenFrame.intersects(appKitRect) {
                let visualScreenRect = isCustomRegion
                    ? appKitRect
                    : QuickChatPickerGeometry.expandedHighlightRect(
                        for: appKitRect,
                        inScreenFrame: panel.screenFrame
                    )
                let localRect = CGRect(
                    x: visualScreenRect.minX - panel.screenFrame.minX,
                    y: visualScreenRect.minY - panel.screenFrame.minY,
                    width: visualScreenRect.width,
                    height: visualScreenRect.height
                )
                panel.canvasView.updateHighlight(localRect: localRect, isProtected: isProtected, animated: false)
                let dockedScreen = QuickChatPickerGeometry.dockedAvatarFrame(
                    forLockedRect: visualScreenRect,
                    inScreenFrame: panel.screenFrame
                )
                let dockedLocal = CGRect(
                    x: dockedScreen.minX - panel.screenFrame.minX,
                    y: dockedScreen.minY - panel.screenFrame.minY,
                    width: dockedScreen.width,
                    height: dockedScreen.height
                )
                panel.canvasView.updateCursorAvatar(localFrame: dockedLocal, visible: true)
            } else {
                panel.canvasView.updateHighlight(localRect: nil, isProtected: false, animated: false)
                panel.canvasView.updateCursorAvatar(localFrame: nil, visible: false)
            }
            panel.orderFrontRegardless()
        }
    }

    /// Gently fades out Stage 2's locked selection outline when morphing into Stage 3 (`0.15s`).
    public func fadeOutLockedSelection(duration: TimeInterval = 0.15) {
        if FairyAccessibility.shouldReduceMotion || duration <= 0 {
            hideImmediately()
            return
        }
        fadeOutAndHide(duration: duration, onComplete: nil)
    }

    /// Performs a genuine `alphaValue: 1 -> 0` fade-out of all visible overlay panels (used for Stage 4 / ReduceMotion `0.12s`, UI-P1-4).
    /// Immediately interruptible by `beginPicking` / `lockSelectionForStage2` / `hideImmediately`.
    public func fadeOutAndHide(
        duration: TimeInterval = 0.12,
        onComplete: (@MainActor () -> Void)? = nil
    ) {
        fadeGeneration &+= 1
        dragSnapshotGeneration &+= 1
        clickGeneration &+= 1
        isResolvingClick = false
        let gen = fadeGeneration
        isActive = false
        isLockedForStage2 = false
        lockedStage2State = nil
        isDraggingMarquee = false
        dragOriginAppKit = nil
        currentMarqueeAppKitRect = nil
        cachedDragWindows = nil
        probeEngine.cancelAll()
        removeMonitors()

        let currentPanels = panels
        guard !currentPanels.isEmpty, duration > 0 else {
            hideImmediately()
            onComplete?()
            return
        }

        NSAnimationContext.runAnimationGroup { ctx in
            ctx.duration = duration
            ctx.timingFunction = CAMediaTimingFunction(name: .easeOut)
            for panel in currentPanels {
                panel.animator().alphaValue = 0.0
            }
        } completionHandler: { [weak self] in
            Task { @MainActor [weak self] in
                guard let self, self.fadeGeneration == gen else { return }
                self.hideImmediately()
                onComplete?()
            }
        }
    }

    public func hideImmediately() {
        fadeGeneration &+= 1
        dragSnapshotGeneration &+= 1
        clickGeneration &+= 1
        isResolvingClick = false
        isActive = false
        isLockedForStage2 = false
        lockedStage2State = nil
        isDraggingMarquee = false
        dragOriginAppKit = nil
        currentMarqueeAppKitRect = nil
        cachedDragWindows = nil
        lastProbeResult = nil
        probeEngine.cancelAll()
        removeMonitors()

        for panel in panels {
            panel.orderOut(nil)
            panel.close()
        }
        panels.removeAll()
        probeEngine.setExcludedWindowIDs([])
    }

    /// Screen center of the currently visible 3D Bot avatar (for Stage 4 fly-back origin).
    public func currentAvatarScreenCenter() -> CGPoint {
        for panel in panels where !panel.canvasView.avatarImageView.isHidden {
            let localFrame = panel.canvasView.avatarImageView.frame
            return CGPoint(
                x: panel.screenFrame.minX + localFrame.midX,
                y: panel.screenFrame.minY + localFrame.midY
            )
        }
        return lastPointerLocation
    }

    // MARK: - Pointer & Keyboard Event Handling (Testable Entry Points)

    public func handlePointerMoved(to appKitPoint: CGPoint, forceProbe: Bool = false) {
        guard isActive else { return }
        updatePointerPosition(appKitPoint, forceProbe: forceProbe)
    }

    public func handleMouseDown(at appKitPoint: CGPoint) {
        guard isActive else { return }
        lastPointerLocation = appKitPoint
        dragOriginAppKit = appKitPoint
        isDraggingMarquee = false
        currentMarqueeAppKitRect = nil
        cachedDragWindows = nil
        dragSnapshotGeneration &+= 1
        clickGeneration &+= 1
        isResolvingClick = false
        let gen = dragSnapshotGeneration
        // R1-P1-6: Snapshot windows off-main so 120Hz marquee drag validation runs in-memory with zero jank.
        probeEngine.snapshotOnScreenWindowsAsync { [weak self] windows in
            Task { @MainActor [weak self] in
                guard let self, self.isActive, self.dragSnapshotGeneration == gen else { return }
                self.cachedDragWindows = windows
                if self.isDraggingMarquee, let rect = self.currentMarqueeAppKitRect {
                    self.renderMarquee(appKitRect: rect)
                }
            }
        }
    }

    public func handleMouseDragged(to appKitPoint: CGPoint) {
        guard isActive, let origin = dragOriginAppKit else { return }
        lastPointerLocation = appKitPoint
        updateCursorAvatarOnly(at: appKitPoint)

        if !isDraggingMarquee && QuickChatPickerGeometry.isMarqueeDrag(from: origin, to: appKitPoint) {
            isDraggingMarquee = true
            probeEngine.cancelAll()
            lastAppliedCancelEpoch = probeEngine.currentCancelEpoch
            lastAppliedProbeGeneration = 0
            onDraggingStateChanged?(true)
        }

        guard isDraggingMarquee else { return }
        let marqueeRect = CGRect(
            x: min(origin.x, appKitPoint.x),
            y: min(origin.y, appKitPoint.y),
            width: abs(appKitPoint.x - origin.x),
            height: abs(appKitPoint.y - origin.y)
        )
        currentMarqueeAppKitRect = marqueeRect
        renderMarquee(appKitRect: marqueeRect)
    }

    public func handleMouseUp(at appKitPoint: CGPoint) {
        guard isActive else { return }
        lastPointerLocation = appKitPoint
        let wasDragging = isDraggingMarquee
        let marqueeRect = currentMarqueeAppKitRect
        let dragGen = dragSnapshotGeneration
        dragOriginAppKit = nil
        isDraggingMarquee = false
        currentMarqueeAppKitRect = nil
        cachedDragWindows = nil

        if wasDragging {
            onDraggingStateChanged?(false)
        }

        let primaryH = QuickChatCoordinateSpace.primaryScreenHeight()
        if wasDragging, let rect = marqueeRect, QuickChatPickerGeometry.isValidMarqueeRect(rect) {
            if asyncProbeOnMouseUp {
                probeEngine.validateMarqueeAsync(appKitRect: rect, primaryScreenHeight: primaryH) { [weak self] validation in
                    Task { @MainActor [weak self] in
                        guard let self, self.isActive, self.dragSnapshotGeneration == dragGen else { return }
                        self.onAction?(.completedMarquee(appKitRect: rect, validation: validation, releaseAppKitPoint: appKitPoint))
                    }
                }
            } else {
                let validation = probeEngine.validateMarquee(appKitRect: rect, primaryScreenHeight: primaryH)
                onAction?(.completedMarquee(appKitRect: rect, validation: validation, releaseAppKitPoint: appKitPoint))
            }
            return
        }

        // Single click (or tiny < 12×12pt drag): guard against re-entrant clicks while async click probe is in flight (R2-P1-2).
        guard !isResolvingClick else { return }

        // Reuse lastProbeResult ONLY if epoch matches, its frame contains click point, AND a lightweight
        // top-window security re-check confirms no protected/private or new window appeared (TOCTOU guard: R2-P1-2).
        let currentEpoch = probeEngine.currentCancelEpoch
        if let last = lastProbeResult,
           last.cancelEpoch == currentEpoch,
           last.appKitFrame.insetBy(dx: -4, dy: -4).contains(appKitPoint)
        {
            switch probeEngine.verifyTopWindowForCachedClick(
                last,
                atAppKitPoint: appKitPoint,
                primaryScreenHeight: primaryH
            ) {
            case .valid:
                onAction?(.clickedElement(last, pointerAppKitPoint: appKitPoint))
                return
            case let .protectedWindow(protectedResult):
                lastProbeResult = protectedResult
                onAction?(.clickedElement(protectedResult, pointerAppKitPoint: appKitPoint))
                return
            case .staleWindowChanged:
                break
            }
        }

        if asyncProbeOnMouseUp {
            clickGeneration &+= 1
            let myClickGen = clickGeneration
            isResolvingClick = true
            // R2-P1-2: Dedicated click probe isolated from hover pendingRequest coalescing.
            probeEngine.probeClickAsync(
                atAppKitPoint: appKitPoint,
                primaryScreenHeight: primaryH
            ) { [weak self] result in
                Task { @MainActor [weak self] in
                    guard let self, self.isActive, self.clickGeneration == myClickGen else { return }
                    self.isResolvingClick = false
                    if let target = result {
                        self.onAction?(.clickedElement(target, pointerAppKitPoint: appKitPoint))
                    } else {
                        self.onAction?(.directTypeEscape(initialText: ""))
                    }
                }
            }
        } else {
            let resolved = probeEngine.probeSync(
                atAppKitPoint: appKitPoint,
                primaryScreenHeight: primaryH
            )
            if let target = resolved {
                onAction?(.clickedElement(target, pointerAppKitPoint: appKitPoint))
            } else {
                onAction?(.directTypeEscape(initialText: ""))
            }
        }
    }

    public func handleRightClickOrEscape() {
        guard isActive else { return }
        let origin = currentAvatarScreenCenter()
        onAction?(.cancelled(fromAppKitPoint: origin))
    }

    /// Processes a live keyboard `NSEvent` during Stage 1, preserving the original event
    /// for native CJK IME composition (`interpretKeyEvents`) when entering Stage 2 (UI-P1-1).
    @discardableResult
    public func handleKeyDown(event: NSEvent) -> Bool {
        guard isActive else { return false }
        if event.keyCode == 53 { // Escape
            handleRightClickOrEscape()
            return true
        }
        guard !isDraggingMarquee else { return true }
        if let seed = QuickChatPickerGeometry.directTypeEscapeSeed(
            characters: event.characters,
            keyCode: event.keyCode,
            modifierFlags: event.modifierFlags
        ) {
            if seed.isEmpty {
                onAction?(.directTypeEscape(initialText: ""))
            } else if let directHandler = onDirectTypeKeyEvent {
                directHandler(event)
            } else {
                onAction?(.directTypeEscape(initialText: seed))
            }
            return true
        }
        return false
    }

    /// Processes a keyboard event during Stage 1. Returns `true` if handled.
    @discardableResult
    public func handleKeyDown(
        characters: String?,
        keyCode: UInt16,
        modifierFlags: NSEvent.ModifierFlags
    ) -> Bool {
        guard isActive else { return false }
        if keyCode == 53 { // Escape
            handleRightClickOrEscape()
            return true
        }
        guard !isDraggingMarquee else { return true }
        if let seed = QuickChatPickerGeometry.directTypeEscapeSeed(
            characters: characters,
            keyCode: keyCode,
            modifierFlags: modifierFlags
        ) {
            onAction?(.directTypeEscape(initialText: seed))
            return true
        }
        return false
    }

    /// Applies an external/probed hover target directly onto the overlay panels.
    public func applyProbeResult(_ result: QuickChatProbeResult?) {
        guard isActive, !isDraggingMarquee else { return }
        if let result {
            // R1-P1-4: Enforce cancelEpoch & monotonic sequence ordering against out-of-order deliveries.
            if result.cancelEpoch != probeEngine.currentCancelEpoch {
                return
            }
            if result.cancelEpoch == lastAppliedCancelEpoch && result.generation < lastAppliedProbeGeneration {
                return
            }
            lastAppliedCancelEpoch = result.cancelEpoch
            lastAppliedProbeGeneration = result.generation
        }
        lastProbeResult = result

        guard let result else {
            for panel in panels {
                panel.canvasView.updateHighlight(localRect: nil, isProtected: false, animated: false)
                panel.canvasView.hideChip()
            }
            return
        }

        let appIcon = Self.appIcon(forPID: result.ownerPID, bundleID: result.bundleID)
        let chipName = result.appName.isEmpty ? l10n.localized("quickchat.v2.picker.screen_region") : result.appName
        let chipSnippet: String
        if result.isProtected {
            chipSnippet = l10n.localized("quickchat.v2.picker.protected_target")
        } else {
            chipSnippet = result.snippet
        }

        for panel in panels {
            if panel.screenFrame.intersects(result.appKitFrame) {
                let expandedScreen = QuickChatPickerGeometry.expandedHighlightRect(
                    for: result.appKitFrame,
                    inScreenFrame: panel.screenFrame
                )
                let localRect = CGRect(
                    x: expandedScreen.minX - panel.screenFrame.minX,
                    y: expandedScreen.minY - panel.screenFrame.minY,
                    width: expandedScreen.width,
                    height: expandedScreen.height
                )
                panel.canvasView.updateHighlight(
                    localRect: localRect,
                    isProtected: result.isProtected,
                    animated: true
                )
                panel.canvasView.updateChip(
                    appIcon: appIcon,
                    appName: chipName,
                    snippet: chipSnippet,
                    isProtected: result.isProtected,
                    isMonospaceDimensions: false,
                    selectionLocalRect: localRect
                )
            } else {
                panel.canvasView.updateHighlight(localRect: nil, isProtected: false, animated: false)
                panel.canvasView.hideChip()
            }
        }
    }

    // MARK: - Private Overlay Management

    private func rebuildOverlayPanels() {
        for panel in panels {
            panel.orderOut(nil)
            panel.close()
        }
        panels.removeAll()

        let avatar = staticAvatarImage(for: activeBot)
        cachedAvatarImage = avatar

        let frames = screenFramesProvider()
        for screenFrame in frames {
            let panel = QuickChatPickerOverlayPanel(screenFrame: screenFrame)
            panel.canvasView.setAvatarImage(avatar)
            panel.canvasView.onOpenPrivacyPane = { [weak self] pane in
                self?.onAction?(.openPrivacyPane(pane))
            }
            panel.onMouseMoved = { [weak self] pt in
                self?.handlePointerMoved(to: pt)
            }
            panel.onMouseDown = { [weak self] pt in
                self?.handleMouseDown(at: pt)
            }
            panel.onMouseDragged = { [weak self] pt in
                self?.handleMouseDragged(to: pt)
            }
            panel.onMouseUp = { [weak self] pt in
                self?.handleMouseUp(at: pt)
            }
            panel.onRightClick = { [weak self] _ in
                self?.handleRightClickOrEscape()
            }
            panel.onKeyDown = { [weak self] event in
                self?.handleKeyDown(event: event) ?? false
            }
            panels.append(panel)
        }
        updateTCCHintOnActivePanel(pointer: lastPointerLocation)
    }

    private func handleScreenParametersChanged() {
        if isActive {
            rebuildOverlayPanels()
            probeEngine.setExcludedWindowIDs(overlayWindowNumbers)
            for panel in panels {
                panel.orderFrontRegardless()
            }
            updatePointerPosition(NSEvent.mouseLocation, forceProbe: true)
        } else if isLockedForStage2, let locked = lockedStage2State {
            // R1-P2-4: Re-anchor Stage 2 locked highlight across display topology changes.
            rebuildOverlayPanels()
            lockSelectionForStage2(
                appKitRect: locked.appKitRect,
                bot: locked.bot,
                isProtected: locked.isProtected,
                isCustomRegion: locked.isCustomRegion
            )
        }
    }

    private func updatePointerPosition(_ appKitPoint: CGPoint, forceProbe: Bool) {
        lastPointerLocation = appKitPoint
        updateCursorAvatarOnly(at: appKitPoint)
        updateTCCHintOnActivePanel(pointer: appKitPoint)

        guard !isDraggingMarquee else { return }
        let primaryH = QuickChatCoordinateSpace.primaryScreenHeight()
        probeEngine.scheduleProbe(
            atAppKitPoint: appKitPoint,
            primaryScreenHeight: primaryH,
            force: forceProbe
        ) { [weak self] result in
            Task { @MainActor [weak self] in
                self?.applyProbeResult(result)
            }
        }
    }

    private func updateCursorAvatarOnly(at appKitPoint: CGPoint) {
        for panel in panels {
            if panel.screenFrame.contains(appKitPoint) {
                let avatarScreen = QuickChatPickerGeometry.cursorAvatarFrame(
                    forPointer: appKitPoint,
                    inScreenFrame: panel.screenFrame
                )
                let avatarLocal = CGRect(
                    x: avatarScreen.minX - panel.screenFrame.minX,
                    y: avatarScreen.minY - panel.screenFrame.minY,
                    width: avatarScreen.width,
                    height: avatarScreen.height
                )
                panel.canvasView.updateCursorAvatar(localFrame: avatarLocal, visible: true)
            } else {
                panel.canvasView.updateCursorAvatar(localFrame: nil, visible: false)
            }
        }
    }

    private func renderMarquee(appKitRect: CGRect) {
        let primaryH = QuickChatCoordinateSpace.primaryScreenHeight()
        let validation: QuickChatMarqueeValidation
        if let cached = cachedDragWindows {
            validation = probeEngine.validateMarquee(
                appKitRect: appKitRect,
                primaryScreenHeight: primaryH,
                cachedWindows: cached
            )
        } else {
            validation = probeEngine.validateMarquee(appKitRect: appKitRect, primaryScreenHeight: primaryH)
        }
        let dimsLabel = "\(Int(appKitRect.width.rounded())) × \(Int(appKitRect.height.rounded()))"

        for panel in panels {
            if panel.screenFrame.intersects(appKitRect) {
                let clipped = appKitRect.intersection(panel.screenFrame)
                let localRect = CGRect(
                    x: clipped.minX - panel.screenFrame.minX,
                    y: clipped.minY - panel.screenFrame.minY,
                    width: clipped.width,
                    height: clipped.height
                )
                panel.canvasView.updateHighlight(
                    localRect: localRect,
                    isProtected: validation.isProtected,
                    animated: false
                )
                if validation.isProtected {
                    panel.canvasView.updateChip(
                        appIcon: nil,
                        appName: validation.protectedAppName ?? l10n.localized("quickchat.v2.picker.protected_window"),
                        snippet: l10n.localized("quickchat.v2.picker.protected_marquee"),
                        isProtected: true,
                        isMonospaceDimensions: false,
                        selectionLocalRect: localRect
                    )
                } else {
                    panel.canvasView.updateChip(
                        appIcon: nil,
                        appName: dimsLabel,
                        snippet: "",
                        isProtected: false,
                        isMonospaceDimensions: true,
                        selectionLocalRect: localRect
                    )
                }
            } else {
                panel.canvasView.updateHighlight(localRect: nil, isProtected: false, animated: false)
                panel.canvasView.hideChip()
            }
        }
    }

    private func updateTCCHintOnActivePanel(pointer: CGPoint) {
        let activePanel = panel(containing: pointer) ?? panels.first
        let hint: (String, SystemPrivacyPane)?
        if !axGranted && !screenRecordingGranted {
            hint = (l10n.localized("quickchat.v2.picker.hint_permissions"), .accessibility)
        } else if !axGranted {
            hint = (l10n.localized("quickchat.v2.picker.hint_accessibility"), .accessibility)
        } else if !screenRecordingGranted {
            hint = (l10n.localized("quickchat.v2.picker.hint_screen_recording"), .screenCapture)
        } else {
            hint = nil
        }

        for panel in panels {
            if panel === activePanel, let hint {
                panel.canvasView.configureTCCHint(title: hint.0, pane: hint.1)
            } else {
                panel.canvasView.configureTCCHint(title: nil, pane: nil)
            }
        }
    }

    private func panel(containing point: CGPoint) -> QuickChatPickerOverlayPanel? {
        panels.first(where: { $0.screenFrame.contains(point) })
    }

    private func installMonitorsIfNeeded() {
        guard installSystemMonitors else { return }
        removeMonitors()

        globalMouseMoveMonitor = NSEvent.addGlobalMonitorForEvents(matching: [.mouseMoved]) { [weak self] _ in
            let loc = NSEvent.mouseLocation
            Task { @MainActor [weak self] in
                self?.handlePointerMoved(to: loc)
            }
        }

        localKeyDownMonitor = NSEvent.addLocalMonitorForEvents(matching: [.keyDown]) { [weak self] event in
            guard let self, self.isActive else { return event }
            let handled = self.handleKeyDown(event: event)
            // Pass through unhandled Command shortcuts (e.g. Cmd+Q / Cmd+W / Cmd+H) instead of swallowing them.
            if !handled && event.modifierFlags.contains(.command) {
                return event
            }
            // Swallow other Stage 1 keyDown events so zero NSBeep or stray input fires (R1-P1-5).
            return nil
        }

        globalKeyDownMonitor = NSEvent.addGlobalMonitorForEvents(matching: [.keyDown]) { [weak self] event in
            let chars = event.characters
            let code = event.keyCode
            let flags = event.modifierFlags
            Task { @MainActor [weak self] in
                guard let self, self.isActive else { return }
                // Avoid double-firing when our overlay panel is already key and localKeyDownMonitor handles the event.
                if self.panels.contains(where: \.isKeyWindow) { return }
                _ = self.handleKeyDown(characters: chars, keyCode: code, modifierFlags: flags)
            }
        }
    }

    private func removeMonitors() {
        if let m = globalMouseMoveMonitor {
            NSEvent.removeMonitor(m)
            globalMouseMoveMonitor = nil
        }
        if let m = localKeyDownMonitor {
            NSEvent.removeMonitor(m)
            localKeyDownMonitor = nil
        }
        if let m = globalKeyDownMonitor {
            NSEvent.removeMonitor(m)
            globalKeyDownMonitor = nil
        }
    }

    public func staticAvatarImage(for bot: BotDTO?) -> NSImage {
        let shape = bot?.normalizedShape ?? .clover
        let color = bot?.normalizedColor ?? .graphite
        let appearance = NSApp?.effectiveAppearance ?? NSAppearance(named: .aqua) ?? NSAppearance.currentDrawing()
        let mode: BotAvatarColorMode = FairyTheme.isDarkAppearance(appearance) ? .dark : .light
        let scale = NSScreen.screens.map(\.backingScaleFactor).max() ?? 2.0
        return BotAvatarMacStaticCache.shared.image(
            shape: shape,
            color: color,
            mode: mode,
            dipSize: QuickChatPickerGeometry.cursorAvatarSize,
            displayScale: scale
        )
    }

    public static func appIcon(forPID pid: pid_t, bundleID: String) -> NSImage? {
        if pid > 0, let running = NSRunningApplication(processIdentifier: pid), let icon = running.icon {
            return icon
        }
        if !bundleID.isEmpty,
           let url = NSWorkspace.shared.urlForApplication(withBundleIdentifier: bundleID)
        {
            return NSWorkspace.shared.icon(forFile: url.path)
        }
        return nil
    }
}
