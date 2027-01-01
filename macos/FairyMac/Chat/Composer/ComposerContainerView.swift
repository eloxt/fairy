import AppKit
import FairyCore
import QuartzCore
import SwiftUI

/// Pure AppKit floating single-line pill Composer Dock strictly adhering to UI&UX Q5 & V4.0.2:
/// - Default compact single-line capsule: `48pt` height (`totalH = 62pt`), full-pill `r = 24pt` (`.continuous`),
///   left `32x32` circular `+` attachment button, vertically centered auto-growing `FairyComposerTextView` (`[32pt, 160pt]`),
///   optional `>= 350`-char counter, and right `32x32` circular Send/Stop button (`POST /v1/runs/{run_id}/stop`).
/// - Expanding upward for multi-line drafts or quote/attachment strips transitions corner radius smoothly from `24pt` to `20pt`,
///   keeping both `32x32` circular buttons anchored to the bottom edge.
/// - Restrained focus state: keeps `0.5pt` hairline border with a subtle neutral contrast lift on focus,
///   zero outer glow/halo, zero thick border, zero system blue accent, `0pt` displacement.
@MainActor
public final class ComposerContainerView: NSView {
    public static let compactPillCornerRadius: CGFloat = 24
    public static let expandedCornerRadius: CGFloat = 20
    public static let cornerRadius: CGFloat = compactPillCornerRadius
    public static let compactDockHeight: CGFloat = 48
    public static let actionButtonSize: CGFloat = 32
    public static let miniCompactPillCornerRadius: CGFloat = 23
    public static let miniCompactDockHeight: CGFloat = 46
    public static let miniCompactActionButtonSize: CGFloat = 30
    public static let counterVisibilityThreshold: Int = 350
    public static let maxDockWidth: CGFloat = 720

    public let session: AppSessionController
    public let isCompact: Bool
    public let textView = FairyComposerTextView()
    public var hasExternalPendingContext: Bool = false {
        didSet {
            if hasExternalPendingContext != oldValue {
                updateCounterAndButtons()
            }
        }
    }

    public var onSend: (() -> Void)?
    public var onStop: (() -> Void)?
    public var onDraftChanged: ((String) -> Void)?
    public var onClearQuote: (() -> Void)?
    public var onPickAttachments: (([URL]) -> Void)?
    public var onPasteImage: ((NSImage) -> Void)?
    public var onRemoveAttachment: ((UUID) -> Void)?
    public var onTotalHeightChanged: ((CGFloat) -> Void)?

    public private(set) var currentTotalHeight: CGFloat = 62

    private let dockSurface = FlippedNSView()
    private let dockContentHost = FlippedNSView()
    private var glassEffectView: NSView?
    private let textScrollView = NSScrollView()
    private let attachButton = ComposerCircularActionButton()
    private let sendOrStopButton = ComposerCircularActionButton()
    private let counterLabel = NSTextField(labelWithString: "")
    private var accessoryHost: NSHostingView<ComposerAccessoryHeaderView>?

    private var isEditorFocused: Bool = false
    private var isStreaming: Bool = false
    private var lastStreamingIconState: Bool = false
    private var isAttachHovered: Bool = false
    private var isAttachPressed: Bool = false
    private var isSendHovered: Bool = false
    private var isSendPressed: Bool = false
    private var currentBotName: String?
    private var quotedMessage: MessageDTO?
    private var attachments: [PendingAttachmentItem] = []
    private var textAreaHeight: CGFloat = FairyComposerTextView.minimumHeight
    private var accessoryHeight: CGFloat = 0
    private var lastTextLayoutWidth: CGFloat = 0
    private var currentCornerRadius: CGFloat = ComposerContainerView.compactPillCornerRadius
    private nonisolated(unsafe) var accessibilityObserver: NSObjectProtocol?

    // Internal test hooks for verifying pill geometry, alignment, counter & Dark Mode color updates.
    var dockSurfaceForTesting: NSView { dockSurface }
    var glassEffectViewForTesting: NSView? { glassEffectView }
    var textScrollViewForTesting: NSScrollView { textScrollView }
    var attachButtonForTesting: NSButton { attachButton }
    var sendOrStopButtonForTesting: NSButton { sendOrStopButton }
    var counterLabelForTesting: NSTextField { counterLabel }
    var accessoryHostForTesting: NSView? { accessoryHost }
    var currentCornerRadiusForTesting: CGFloat { currentCornerRadius }

    public override var isFlipped: Bool { true }

    public init(session: AppSessionController, isCompact: Bool = false) {
        self.session = session
        self.isCompact = isCompact
        let initialHeight: CGFloat = isCompact ? (Self.miniCompactDockHeight + 12) : 62
        self.currentTotalHeight = initialHeight
        self.currentCornerRadius = isCompact ? Self.miniCompactPillCornerRadius : Self.compactPillCornerRadius
        super.init(frame: NSRect(x: 0, y: 0, width: isCompact ? 420 : 640, height: initialHeight))
        wantsLayer = true
        setupSubviews()
        accessibilityObserver = NSWorkspace.shared.notificationCenter.addObserver(
            forName: NSWorkspace.accessibilityDisplayOptionsDidChangeNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor [weak self] in
                self?.applyAppearanceAndFocusRing(animated: false)
            }
        }
        applyAppearanceAndFocusRing(animated: false)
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
        applyAppearanceAndFocusRing(animated: false)
        updateCounterAndButtons()
    }

    public override func layout() {
        super.layout()
        performInternalLayout()
    }

    public func updateState(
        draft: String,
        quotedMessage: MessageDTO?,
        attachments: [PendingAttachmentItem],
        isStreaming: Bool,
        isSwitchingBot: Bool = false,
        botName: String? = nil
    ) {
        self.quotedMessage = quotedMessage
        self.attachments = attachments
        self.isStreaming = isStreaming
        if let botName {
            self.currentBotName = botName
        } else if isSwitchingBot {
            self.currentBotName = nil
        }

        textView.placeholderText = resolvedPlaceholder()
        if isSwitchingBot {
            if textView.hasMarkedText() {
                textView.unmarkText()
            }
            textView.setTextProgrammatically(draft)
        } else if textView.string != draft && !textView.hasMarkedText() {
            textView.setTextProgrammatically(draft)
        }

        rebuildAccessoryHeader()
        updateCounterAndButtons()
        performInternalLayout()
        applyAppearanceAndFocusRing(animated: false)
    }

    private func resolvedPlaceholder() -> String {
        let trimmed = currentBotName?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if !trimmed.isEmpty {
            return session.languageCoordinator.localized("chat.composer.placeholder_named", args: ["name": trimmed])
        }
        return session.languageCoordinator.localized("chat.composer.placeholder")
    }

    // MARK: - Private Setup & Layout

    private func setupSubviews() {
        let initialRadius = isCompact ? Self.miniCompactPillCornerRadius : Self.compactPillCornerRadius
        dockSurface.wantsLayer = true
        dockSurface.layer?.cornerRadius = initialRadius
        dockSurface.layer?.cornerCurve = .continuous
        dockSurface.layer?.borderWidth = FairyTheme.hairlineWidth
        dockSurface.layer?.masksToBounds = false
        addSubview(dockSurface)

        dockContentHost.wantsLayer = true
        dockContentHost.layer?.backgroundColor = NSColor.clear.cgColor
        dockContentHost.autoresizingMask = [.width, .height]
        dockSurface.addSubview(dockContentHost)

        if #available(macOS 26.0, *) {
            let glass = NSGlassEffectView()
            glass.cornerRadius = initialRadius
            glass.style = .regular
            glass.autoresizingMask = [.width, .height]
            dockSurface.addSubview(glass)
            self.glassEffectView = glass
        }

        textScrollView.frame = NSRect(x: 0, y: 0, width: 400, height: FairyComposerTextView.minimumHeight)
        textScrollView.drawsBackground = false
        textScrollView.hasVerticalScroller = false
        textScrollView.hasHorizontalScroller = false
        textScrollView.autohidesScrollers = true
        textScrollView.scrollerStyle = .overlay
        textScrollView.documentView = textView
        textScrollView.focusRingType = .none
        dockContentHost.addSubview(textScrollView)

        textView.onSubmitRequested = { [weak self] in
            self?.handlePrimaryAction()
        }
        textView.onTextChanged = { [weak self] text in
            guard let self else { return }
            self.onDraftChanged?(text)
            let counterChanged = self.updateCounterAndButtons()
            if counterChanged {
                self.performInternalLayout()
            }
            self.applyAppearanceAndFocusRing(animated: false)
        }
        textView.onPreferredHeightChanged = { [weak self] nextH in
            guard let self else { return }
            self.textAreaHeight = nextH
            self.textScrollView.hasVerticalScroller = nextH >= FairyComposerTextView.maximumHeight
            self.performInternalLayout(animated: !FairyAccessibility.shouldReduceMotion && self.window != nil)
        }
        textView.onFocusChanged = { [weak self] focused in
            guard let self else { return }
            self.isEditorFocused = focused
            self.applyAppearanceAndFocusRing(animated: !FairyAccessibility.shouldReduceMotion)
        }
        textView.onPasteFileURLs = { [weak self] urls in
            self?.onPickAttachments?(urls)
        }
        textView.onPasteImage = { [weak self] img in
            self?.onPasteImage?(img)
        }

        let buttonRadius = (isCompact ? Self.miniCompactActionButtonSize : Self.actionButtonSize) * 0.5
        attachButton.isBordered = false
        (attachButton.cell as? NSButtonCell)?.imageDimsWhenDisabled = false
        attachButton.wantsLayer = true
        attachButton.layer?.cornerRadius = buttonRadius
        attachButton.layer?.cornerCurve = .continuous
        attachButton.imagePosition = .imageOnly
        attachButton.target = self
        attachButton.action = #selector(handleAttachClicked)
        attachButton.onHoverChanged = { [weak self] hovered in
            guard let self else { return }
            self.isAttachHovered = hovered
            self.updateCounterAndButtons()
        }
        attachButton.onPressedChanged = { [weak self] pressed in
            guard let self else { return }
            self.isAttachPressed = pressed
            self.updateCounterAndButtons()
        }
        dockContentHost.addSubview(attachButton)

        counterLabel.font = NSFont.monospacedDigitSystemFont(ofSize: 11.5, weight: .regular)
        counterLabel.textColor = FairyTheme.inkMutedNS
        counterLabel.alignment = .right
        counterLabel.isHidden = true
        dockContentHost.addSubview(counterLabel)

        sendOrStopButton.isBordered = false
        (sendOrStopButton.cell as? NSButtonCell)?.imageDimsWhenDisabled = false
        sendOrStopButton.wantsLayer = true
        sendOrStopButton.layer?.cornerRadius = buttonRadius
        sendOrStopButton.layer?.cornerCurve = .continuous
        sendOrStopButton.imagePosition = .imageOnly
        sendOrStopButton.target = self
        sendOrStopButton.action = #selector(handlePrimaryAction)
        sendOrStopButton.onHoverChanged = { [weak self] hovered in
            guard let self else { return }
            self.isSendHovered = hovered
            self.updateCounterAndButtons()
        }
        sendOrStopButton.onPressedChanged = { [weak self] pressed in
            guard let self else { return }
            self.isSendPressed = pressed
            self.updateCounterAndButtons()
        }
        dockContentHost.addSubview(sendOrStopButton)

        updateCounterAndButtons()
    }

    private func rebuildAccessoryHeader() {
        let hasQuote = quotedMessage != nil
        let hasAttachments = !attachments.isEmpty
        if !hasQuote && !hasAttachments {
            accessoryHost?.removeFromSuperview()
            accessoryHost = nil
            accessoryHeight = 0
            return
        }

        let root = ComposerAccessoryHeaderView(
            l10n: session.languageCoordinator,
            quotedMessage: quotedMessage,
            attachments: attachments,
            onClearQuote: { [weak self] in self?.onClearQuote?() },
            onRemoveAttachment: { [weak self] id in self?.onRemoveAttachment?(id) }
        )
        if let existing = accessoryHost {
            existing.rootView = root
        } else {
            let host = NSHostingView(rootView: root)
            dockContentHost.addSubview(host)
            accessoryHost = host
            if !FairyAccessibility.shouldReduceMotion && window != nil {
                host.alphaValue = 0
                NSAnimationContext.runAnimationGroup { ctx in
                    ctx.duration = 0.18
                    ctx.timingFunction = CAMediaTimingFunction(name: .easeOut)
                    host.animator().alphaValue = 1
                }
            }
        }
        accessoryHeight = (hasQuote ? 34 : 0) + (hasAttachments ? 68 : 0) + (hasQuote && hasAttachments ? 6 : 0)
    }

    private func performInternalLayout(animated: Bool = false) {
        let sideInset: CGFloat = isCompact ? 12 : 14
        let bottomMargin: CGFloat = isCompact ? 12 : 14
        let dockW = min(Self.maxDockWidth, max(240, bounds.width - sideInset * 2))
        let dockX = floor((bounds.width - dockW) * 0.5)
        let pad: CGFloat = isCompact ? 7 : 8
        let btnSize: CGFloat = isCompact ? Self.miniCompactActionButtonSize : Self.actionButtonSize
        let leftInset: CGFloat = pad + btnSize + pad

        var cursorY = pad
        if let acc = accessoryHost, accessoryHeight > 0 {
            acc.frame = NSRect(x: 10, y: cursorY, width: dockW - 20, height: accessoryHeight)
            cursorY += accessoryHeight + 6
        }

        let counterVisible = !counterLabel.isHidden && !counterLabel.stringValue.isEmpty
        let counterWidth: CGFloat
        if counterVisible {
            counterLabel.sizeToFit()
            counterWidth = ceil(counterLabel.frame.width)
        } else {
            counterWidth = 0
        }
        let rightReserved: CGFloat = pad + btnSize + pad + (counterVisible ? counterWidth + 6 : 0)
        let textWidth = max(100, dockW - leftInset - rightReserved)

        if abs(textWidth - lastTextLayoutWidth) > 0.5 {
            lastTextLayoutWidth = textWidth
            textView.textContainer?.containerSize = NSSize(width: textWidth, height: .greatestFiniteMagnitude)
            let recomputed = textView.recomputePreferredHeight()
            textAreaHeight = recomputed
            textScrollView.hasVerticalScroller = recomputed >= FairyComposerTextView.maximumHeight
        }

        let effectiveTextH = max(FairyComposerTextView.minimumHeight, textAreaHeight)
        let nextTextFrame = NSRect(x: leftInset, y: cursorY, width: textWidth, height: effectiveTextH)

        let dockH = ceil(cursorY + effectiveTextH + pad)
        let buttonPadY: CGFloat = isCompact ? 8 : pad
        let buttonY = dockH - buttonPadY - btnSize
        let nextAttachFrame = NSRect(x: pad, y: buttonY, width: btnSize, height: btnSize)
        let nextSendFrame = NSRect(x: dockW - pad - btnSize, y: buttonY, width: btnSize, height: btnSize)
        let nextDockFrame = NSRect(x: dockX, y: 0, width: dockW, height: dockH)
        let nextInnerBounds = NSRect(origin: .zero, size: nextDockFrame.size)

        let shouldAnimateFrames = animated
            && !FairyAccessibility.shouldReduceMotion
            && window != nil
            && abs(dockSurface.frame.height - dockH) > 0.5

        if shouldAnimateFrames {
            NSAnimationContext.runAnimationGroup { ctx in
                ctx.duration = 0.18
                ctx.timingFunction = CAMediaTimingFunction(name: .easeOut)
                dockSurface.animator().frame = nextDockFrame
                glassEffectView?.animator().frame = nextInnerBounds
                dockContentHost.animator().frame = nextInnerBounds
                textScrollView.animator().frame = nextTextFrame
                attachButton.animator().frame = nextAttachFrame
                sendOrStopButton.animator().frame = nextSendFrame
            }
        } else {
            dockSurface.frame = nextDockFrame
            glassEffectView?.frame = nextInnerBounds
            dockContentHost.frame = nextInnerBounds
            textScrollView.frame = nextTextFrame
            attachButton.frame = nextAttachFrame
            sendOrStopButton.frame = nextSendFrame
        }
        textView.frame.size.width = textWidth

        if counterVisible {
            let counterH: CGFloat = 16
            let counterY = floor(nextSendFrame.midY - counterH * 0.5)
            counterLabel.frame = NSRect(
                x: nextSendFrame.minX - 6 - counterWidth,
                y: counterY,
                width: counterWidth,
                height: counterH
            )
        }

        let isCompactSingleLine = accessoryHeight == 0 && effectiveTextH <= FairyComposerTextView.minimumHeight + 0.5
        let singleLineRadius = isCompact ? Self.miniCompactPillCornerRadius : Self.compactPillCornerRadius
        let targetCornerRadius: CGFloat = isCompactSingleLine
            ? singleLineRadius
            : Self.expandedCornerRadius
        let cornerRadiusChanged = abs(targetCornerRadius - currentCornerRadius) > 0.5
        currentCornerRadius = targetCornerRadius

        CATransaction.begin()
        if cornerRadiusChanged && window != nil && !FairyAccessibility.shouldReduceMotion {
            CATransaction.setAnimationDuration(0.18)
            CATransaction.setAnimationTimingFunction(CAMediaTimingFunction(name: .easeOut))
        } else {
            CATransaction.setDisableActions(true)
        }
        dockSurface.layer?.cornerRadius = targetCornerRadius
        if #available(macOS 26.0, *), let glass = glassEffectView as? NSGlassEffectView {
            glass.cornerRadius = targetCornerRadius
        }
        CATransaction.commit()

        let totalH = dockH + bottomMargin
        if abs(totalH - currentTotalHeight) > 0.5 {
            currentTotalHeight = totalH
            onTotalHeightChanged?(totalH)
        }
    }

    @discardableResult
    private func updateCounterAndButtons() -> Bool {
        let charCount = textView.string.count
        let shouldShowCounter = charCount >= Self.counterVisibilityThreshold
        let nextCounterText = shouldShowCounter ? "\(charCount)" : ""
        let counterLayoutChanged = (counterLabel.isHidden == shouldShowCounter) || (counterLabel.stringValue != nextCounterText)
        counterLabel.isHidden = !shouldShowCounter
        counterLabel.stringValue = nextCounterText

        let hasText = !textView.string.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        let hasReadyAttachment = attachments.contains(where: { $0.uploadedDTO != nil })
        let isUploading = attachments.contains(where: \.isUploading)
        let canSend = (hasText || hasReadyAttachment || hasExternalPendingContext) && !isUploading

        effectiveAppearance.performAsCurrentDrawingAppearance {
            counterLabel.textColor = FairyTheme.inkMutedNS

            let attachTitle = session.languageCoordinator.localized("chat.composer.attach")
            let plusConfig = NSImage.SymbolConfiguration(pointSize: 14, weight: .medium)
            attachButton.image = NSImage(systemSymbolName: "plus", accessibilityDescription: attachTitle)?
                .withSymbolConfiguration(plusConfig)
            attachButton.toolTip = attachTitle
            attachButton.setAccessibilityLabel(attachTitle)
            attachButton.contentTintColor = (isAttachHovered || isAttachPressed) ? FairyTheme.inkPrimaryNS : FairyTheme.inkSecondaryNS
            attachButton.layer?.backgroundColor = (
                isAttachPressed
                    ? FairyTheme.inkFillPressedNS
                    : (isAttachHovered ? FairyTheme.inkFillSelectedNS : FairyTheme.inkFillHoverNS)
            ).cgColor

            if isStreaming {
                let stopTitle = session.languageCoordinator.localized("chat.composer.stop")
                let stopConfig = NSImage.SymbolConfiguration(pointSize: 11, weight: .semibold)
                sendOrStopButton.isEnabled = true
                sendOrStopButton.image = NSImage(systemSymbolName: "stop.fill", accessibilityDescription: stopTitle)?
                    .withSymbolConfiguration(stopConfig)
                sendOrStopButton.contentTintColor = FairyTheme.accentTextNS
                sendOrStopButton.layer?.backgroundColor = (
                    isSendPressed
                        ? FairyTheme.accentPrimaryNS.withAlphaComponent(0.76)
                        : (isSendHovered
                            ? FairyTheme.accentPrimaryNS.withAlphaComponent(0.86)
                            : FairyTheme.accentPrimaryNS)
                ).cgColor
                sendOrStopButton.toolTip = stopTitle
                sendOrStopButton.setAccessibilityLabel(stopTitle)
            } else {
                let sendTitle = session.languageCoordinator.localized("chat.composer.send")
                let sendConfig = NSImage.SymbolConfiguration(pointSize: 14, weight: .semibold)
                sendOrStopButton.isEnabled = canSend
                sendOrStopButton.image = NSImage(systemSymbolName: "arrow.up", accessibilityDescription: sendTitle)?
                    .withSymbolConfiguration(sendConfig)
                if canSend {
                    sendOrStopButton.contentTintColor = FairyTheme.accentTextNS
                    sendOrStopButton.layer?.backgroundColor = (
                        isSendPressed
                            ? FairyTheme.accentPrimaryNS.withAlphaComponent(0.76)
                            : (isSendHovered
                                ? FairyTheme.accentPrimaryNS.withAlphaComponent(0.86)
                                : FairyTheme.accentPrimaryNS)
                    ).cgColor
                } else {
                    sendOrStopButton.contentTintColor = FairyTheme.disabledButtonForegroundNS
                    sendOrStopButton.layer?.backgroundColor = FairyTheme.disabledButtonBackgroundNS.cgColor
                }
                sendOrStopButton.toolTip = sendTitle
                sendOrStopButton.setAccessibilityLabel(sendTitle)
            }
            if isStreaming != lastStreamingIconState {
                lastStreamingIconState = isStreaming
                if !FairyAccessibility.shouldReduceMotion && window != nil, let layer = sendOrStopButton.layer {
                    let scale = CABasicAnimation(keyPath: "transform.scale")
                    scale.fromValue = 0.86
                    scale.toValue = 1.0
                    scale.duration = 0.18
                    scale.timingFunction = CAMediaTimingFunction(name: .easeOut)
                    layer.add(scale, forKey: "sendStopIconSwap")
                }
            }
        }
        return counterLayoutChanged
    }

    private func applyAppearanceAndFocusRing(animated: Bool) {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            let reduceTrans = FairyAccessibility.shouldReduceTransparency
            let isDark = FairyTheme.isDarkAppearance(effectiveAppearance)

            dockSurface.layer?.borderWidth = FairyTheme.hairlineWidth

            if #available(macOS 26.0, *), !reduceTrans, let glass = glassEffectView as? NSGlassEffectView {
                glass.isHidden = false
                glass.cornerRadius = currentCornerRadius
                glass.tintColor = nil
                if glass.contentView !== dockContentHost {
                    dockContentHost.removeFromSuperview()
                    dockContentHost.frame = glass.bounds
                    glass.contentView = dockContentHost
                }
                dockSurface.layer?.backgroundColor = NSColor.clear.cgColor
                dockSurface.shadow = nil

                // Zero hard border unfocused on Liquid Glass; subtle contour lift only when focused.
                let targetBorderColor = isEditorFocused
                    ? FairyTheme.composerFocusedBorderNS.withAlphaComponent(isDark ? 0.55 : 0.45).cgColor
                    : NSColor.clear.cgColor
                CATransaction.begin()
                if animated {
                    CATransaction.setAnimationDuration(0.18)
                    CATransaction.setAnimationTimingFunction(CAMediaTimingFunction(name: .easeOut))
                } else {
                    CATransaction.setDisableActions(true)
                }
                dockSurface.layer?.borderColor = targetBorderColor
                CATransaction.commit()
            } else {
                if #available(macOS 26.0, *), let glass = glassEffectView as? NSGlassEffectView {
                    if glass.contentView === dockContentHost {
                        glass.contentView = nil
                    }
                    glass.isHidden = true
                }
                if dockContentHost.superview !== dockSurface {
                    dockContentHost.frame = dockSurface.bounds
                    dockSurface.addSubview(dockContentHost)
                }
                dockSurface.layer?.backgroundColor = FairyTheme.surfaceElevatedNS.cgColor

                // Preserve subtle floating ambient shadow; zero outer focus halo or thick border.
                let shadow = NSShadow()
                shadow.shadowColor = NSColor.black.withAlphaComponent(isDark ? 0.24 : 0.08)
                shadow.shadowBlurRadius = 10
                shadow.shadowOffset = NSSize(width: 0, height: -3)
                dockSurface.shadow = shadow

                let targetBorderColor = (isEditorFocused ? FairyTheme.composerFocusedBorderNS : FairyTheme.hairlineSubtleNS).cgColor
                CATransaction.begin()
                if animated {
                    CATransaction.setAnimationDuration(0.18)
                    CATransaction.setAnimationTimingFunction(CAMediaTimingFunction(name: .easeOut))
                } else {
                    CATransaction.setDisableActions(true)
                }
                dockSurface.layer?.borderColor = targetBorderColor
                CATransaction.commit()
            }
        }
    }

    @objc private func handlePrimaryAction() {
        if isStreaming {
            onStop?()
            return
        }
        onSend?()
    }

    @objc private func handleAttachClicked() {
        let panel = NSOpenPanel()
        panel.canChooseFiles = true
        panel.canChooseDirectories = false
        panel.allowsMultipleSelection = true
        if let win = window {
            panel.beginSheetModal(for: win) { [weak self] response in
                guard response == .OK, !panel.urls.isEmpty else { return }
                Task { @MainActor [weak self] in
                    self?.onPickAttachments?(panel.urls)
                }
            }
        }
    }
}

/// Circular AppKit action button with live `NSTrackingArea` hover and pressed feedback
/// for the pill composer's left `+` and right Send/Stop controls.
@MainActor
private final class ComposerCircularActionButton: NSButton {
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
            options: [.mouseEnteredAndExited, .activeInKeyWindow, .inVisibleRect],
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

private struct ComposerAccessoryHeaderView: View {
    let l10n: LanguageCoordinator
    let quotedMessage: MessageDTO?
    let attachments: [PendingAttachmentItem]
    let onClearQuote: () -> Void
    let onRemoveAttachment: (UUID) -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            if let quote = quotedMessage {
                HStack(spacing: 7) {
                    RoundedRectangle(cornerRadius: 1, style: .continuous)
                        .fill(FairyTheme.hairlineDefault)
                        .frame(width: 2, height: 14)

                    Text(PreviewMarkdownStripper.strip(quote.content))
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkSecondary)
                        .lineLimit(1)
                        .truncationMode(.tail)

                    Spacer(minLength: 4)

                    Button(action: onClearQuote) {
                        Image(systemName: "xmark")
                            .font(.system(size: 10, weight: .semibold))
                    }
                    .buttonStyle(FairyIconButtonStyle(size: 20, cornerRadius: 5, normalForeground: FairyTheme.inkMuted))
                    .help(l10n.localized("chat.composer.clear_quote"))
                    .accessibilityLabel(l10n.localized("chat.composer.clear_quote"))
                }
                .padding(.horizontal, 8)
                .frame(height: 30)
                .background(FairyTheme.modalWell, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
            }

            if !attachments.isEmpty {
                ScrollView(.horizontal, showsIndicators: false) {
                    HStack(spacing: 8) {
                        ForEach(attachments) { item in
                            ZStack(alignment: .topTrailing) {
                                Group {
                                    if let data = item.localThumbnailData, let nsImage = NSImage(data: data) {
                                        Image(nsImage: nsImage)
                                            .resizable()
                                            .scaledToFill()
                                    } else {
                                        VStack(spacing: 3) {
                                            Image(systemName: "doc")
                                                .font(.system(size: 17, weight: .medium))
                                                .foregroundStyle(FairyTheme.inkSecondary)
                                            Text(item.filename)
                                                .font(FairyTheme.Typography.micro11)
                                                .foregroundStyle(FairyTheme.inkMuted)
                                                .lineLimit(1)
                                                .padding(.horizontal, 4)
                                        }
                                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                                        .background(FairyTheme.modalWell)
                                    }
                                }
                                .frame(width: 56, height: 56)
                                .background(FairyTheme.modalWell)
                                .clipShape(RoundedRectangle(cornerRadius: 10, style: .continuous))
                                .overlay {
                                    if item.isUploading {
                                        ZStack {
                                            Color.black.opacity(0.35)
                                            ProgressView().controlSize(.small)
                                        }
                                        .clipShape(RoundedRectangle(cornerRadius: 10, style: .continuous))
                                    }
                                }

                                Button {
                                    onRemoveAttachment(item.id)
                                } label: {
                                    Image(systemName: "xmark.circle.fill")
                                        .font(.system(size: 14))
                                        .foregroundStyle(FairyTheme.inkPrimary)
                                        .background(Circle().fill(FairyTheme.surfaceElevated))
                                }
                                .buttonStyle(.borderless)
                                .help(l10n.localized("chat.composer.remove_attachment"))
                                .accessibilityLabel(l10n.localized("chat.composer.remove_attachment"))
                                .offset(x: 4, y: -4)
                            }
                            .padding(.top, 4)
                            .padding(.trailing, 4)
                        }
                    }
                }
                .frame(height: 64)
            }
        }
        .fairyNativeAccentGuard()
    }
}
