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
/// - Pure monochrome V6.3 `1.5pt` zero-jitter focus ring (Light `#171717` / Dark `#F2F2F2` + halo `0.10/0.14`
///   + `elevation2Shadow` + `0.14s easeOut`, ZERO system blue accent, `0pt` displacement).
@MainActor
public final class ComposerContainerView: NSView {
    public static let compactPillCornerRadius: CGFloat = 24
    public static let expandedCornerRadius: CGFloat = 20
    public static let cornerRadius: CGFloat = compactPillCornerRadius
    public static let compactDockHeight: CGFloat = 48
    public static let actionButtonSize: CGFloat = 32
    public static let counterVisibilityThreshold: Int = 350
    public static let maxDockWidth: CGFloat = 700

    public let session: AppSessionController
    public let textView = FairyComposerTextView()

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
    private let focusHaloLayer = CAShapeLayer()
    private let focusBorderLayer = CAShapeLayer()
    private let textScrollView = NSScrollView()
    private let attachButton = ComposerCircularActionButton()
    private let sendOrStopButton = ComposerCircularActionButton()
    private let counterLabel = NSTextField(labelWithString: "")
    private var accessoryHost: NSHostingView<ComposerAccessoryHeaderView>?

    private var isEditorFocused: Bool = false
    private var isStreaming: Bool = false
    private var isAttachHovered: Bool = false
    private var isSendHovered: Bool = false
    private var currentBotName: String?
    private var quotedMessage: MessageDTO?
    private var attachments: [PendingAttachmentItem] = []
    private var textAreaHeight: CGFloat = FairyComposerTextView.minimumHeight
    private var accessoryHeight: CGFloat = 0
    private var lastTextLayoutWidth: CGFloat = 0
    private var currentCornerRadius: CGFloat = ComposerContainerView.compactPillCornerRadius

    // Internal test hooks for verifying pill geometry, alignment, counter & Dark Mode color updates.
    var dockSurfaceForTesting: NSView { dockSurface }
    var textScrollViewForTesting: NSScrollView { textScrollView }
    var attachButtonForTesting: NSButton { attachButton }
    var sendOrStopButtonForTesting: NSButton { sendOrStopButton }
    var counterLabelForTesting: NSTextField { counterLabel }
    var accessoryHostForTesting: NSView? { accessoryHost }
    var currentCornerRadiusForTesting: CGFloat { currentCornerRadius }

    public override var isFlipped: Bool { true }

    public init(session: AppSessionController) {
        self.session = session
        super.init(frame: NSRect(x: 0, y: 0, width: 640, height: 62))
        wantsLayer = true
        setupSubviews()
        applyAppearanceAndFocusRing(animated: false)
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
        dockSurface.wantsLayer = true
        dockSurface.layer?.cornerRadius = Self.compactPillCornerRadius
        dockSurface.layer?.cornerCurve = .continuous
        dockSurface.layer?.borderWidth = FairyTheme.hairlineWidth
        dockSurface.layer?.masksToBounds = false
        addSubview(dockSurface)

        focusHaloLayer.fillColor = NSColor.clear.cgColor
        focusHaloLayer.lineWidth = 4.0
        focusHaloLayer.opacity = 0
        dockSurface.layer?.addSublayer(focusHaloLayer)

        focusBorderLayer.fillColor = NSColor.clear.cgColor
        focusBorderLayer.lineWidth = FairyTheme.Metrics.focusRingLineWidth
        focusBorderLayer.opacity = 0
        dockSurface.layer?.addSublayer(focusBorderLayer)

        textScrollView.drawsBackground = false
        textScrollView.hasVerticalScroller = false
        textScrollView.hasHorizontalScroller = false
        textScrollView.autohidesScrollers = true
        textScrollView.scrollerStyle = .overlay
        textScrollView.documentView = textView
        textScrollView.focusRingType = .none
        dockSurface.addSubview(textScrollView)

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
            self.performInternalLayout()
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

        let buttonRadius = Self.actionButtonSize * 0.5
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
        dockSurface.addSubview(attachButton)

        counterLabel.font = NSFont.monospacedDigitSystemFont(ofSize: 11.5, weight: .regular)
        counterLabel.textColor = FairyTheme.inkMutedNS
        counterLabel.alignment = .right
        counterLabel.isHidden = true
        dockSurface.addSubview(counterLabel)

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
        dockSurface.addSubview(sendOrStopButton)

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
            dockSurface.addSubview(host)
            accessoryHost = host
        }
        accessoryHeight = (hasQuote ? 34 : 0) + (hasAttachments ? 68 : 0) + (hasQuote && hasAttachments ? 6 : 0)
    }

    private func performInternalLayout() {
        let dockW = min(Self.maxDockWidth, max(280, bounds.width - 36))
        let dockX = floor((bounds.width - dockW) * 0.5)
        let pad: CGFloat = 8
        let btnSize = Self.actionButtonSize
        let leftInset: CGFloat = pad + btnSize + pad // 48pt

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
            textView.frame.size.width = textWidth
            textView.textContainer?.containerSize = NSSize(width: textWidth, height: .greatestFiniteMagnitude)
            let recomputed = textView.recomputePreferredHeight()
            textAreaHeight = recomputed
            textScrollView.hasVerticalScroller = recomputed >= FairyComposerTextView.maximumHeight
        } else {
            textView.frame.size.width = textWidth
        }

        let effectiveTextH = max(FairyComposerTextView.minimumHeight, textAreaHeight)
        textScrollView.frame = NSRect(x: leftInset, y: cursorY, width: textWidth, height: effectiveTextH)

        let dockH = ceil(cursorY + effectiveTextH + pad)
        let buttonY = dockH - pad - btnSize // 8pt in compact 48pt mode; bottom-anchored when expanded.
        attachButton.frame = NSRect(x: pad, y: buttonY, width: btnSize, height: btnSize)
        sendOrStopButton.frame = NSRect(x: dockW - pad - btnSize, y: buttonY, width: btnSize, height: btnSize)
        if counterVisible {
            let counterH: CGFloat = 16
            let counterY = floor(sendOrStopButton.frame.midY - counterH * 0.5)
            counterLabel.frame = NSRect(
                x: sendOrStopButton.frame.minX - 6 - counterWidth,
                y: counterY,
                width: counterWidth,
                height: counterH
            )
        }

        dockSurface.frame = NSRect(x: dockX, y: 0, width: dockW, height: dockH)

        let isCompactSingleLine = accessoryHeight == 0 && effectiveTextH <= FairyComposerTextView.minimumHeight + 0.5
        let targetCornerRadius: CGFloat = isCompactSingleLine
            ? Self.compactPillCornerRadius
            : Self.expandedCornerRadius
        let cornerRadiusChanged = abs(targetCornerRadius - currentCornerRadius) > 0.5
        currentCornerRadius = targetCornerRadius

        let inset = FairyTheme.Metrics.focusRingLineWidth * 0.5
        let ringRect = dockSurface.bounds.insetBy(dx: inset, dy: inset)
        let ringPath = CGPath(
            roundedRect: ringRect,
            cornerWidth: max(0, targetCornerRadius - inset),
            cornerHeight: max(0, targetCornerRadius - inset),
            transform: nil
        )
        let haloRect = dockSurface.bounds.insetBy(dx: -1.0, dy: -1.0)
        let haloPath = CGPath(
            roundedRect: haloRect,
            cornerWidth: targetCornerRadius + 1.0,
            cornerHeight: targetCornerRadius + 1.0,
            transform: nil
        )

        CATransaction.begin()
        if cornerRadiusChanged && window != nil && !FairyAccessibility.shouldReduceMotion {
            CATransaction.setAnimationDuration(FairyTheme.Metrics.focusRingAnimationDuration)
            CATransaction.setAnimationTimingFunction(CAMediaTimingFunction(name: .easeOut))
        } else {
            CATransaction.setDisableActions(true)
        }
        dockSurface.layer?.cornerRadius = targetCornerRadius
        focusBorderLayer.path = ringPath
        focusHaloLayer.path = haloPath
        CATransaction.commit()

        let totalH = dockH + 14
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
        let canSend = (hasText || hasReadyAttachment) && !isUploading

        effectiveAppearance.performAsCurrentDrawingAppearance {
            counterLabel.textColor = FairyTheme.inkMutedNS

            let attachTitle = session.languageCoordinator.localized("chat.composer.attach")
            let plusConfig = NSImage.SymbolConfiguration(pointSize: 14, weight: .medium)
            attachButton.image = NSImage(systemSymbolName: "plus", accessibilityDescription: attachTitle)?
                .withSymbolConfiguration(plusConfig)
            attachButton.toolTip = attachTitle
            attachButton.setAccessibilityLabel(attachTitle)
            attachButton.contentTintColor = isAttachHovered ? FairyTheme.inkPrimaryNS : FairyTheme.inkSecondaryNS
            attachButton.layer?.backgroundColor = (isAttachHovered ? FairyTheme.inkFillSelectedNS : FairyTheme.inkFillHoverNS).cgColor

            if isStreaming {
                let stopTitle = session.languageCoordinator.localized("chat.composer.stop")
                let stopConfig = NSImage.SymbolConfiguration(pointSize: 11, weight: .semibold)
                sendOrStopButton.isEnabled = true
                sendOrStopButton.image = NSImage(systemSymbolName: "stop.fill", accessibilityDescription: stopTitle)?
                    .withSymbolConfiguration(stopConfig)
                sendOrStopButton.contentTintColor = FairyTheme.accentTextNS
                sendOrStopButton.layer?.backgroundColor = (
                    isSendHovered
                        ? FairyTheme.accentPrimaryNS.withAlphaComponent(0.86)
                        : FairyTheme.accentPrimaryNS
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
                        isSendHovered
                            ? FairyTheme.accentPrimaryNS.withAlphaComponent(0.86)
                            : FairyTheme.accentPrimaryNS
                    ).cgColor
                } else {
                    sendOrStopButton.contentTintColor = FairyTheme.disabledButtonForegroundNS
                    sendOrStopButton.layer?.backgroundColor = FairyTheme.disabledButtonBackgroundNS.cgColor
                }
                sendOrStopButton.toolTip = sendTitle
                sendOrStopButton.setAccessibilityLabel(sendTitle)
            }
        }
        return counterLayoutChanged
    }

    private func applyAppearanceAndFocusRing(animated: Bool) {
        let showRing = isEditorFocused

        effectiveAppearance.performAsCurrentDrawingAppearance {
            dockSurface.layer?.backgroundColor = FairyTheme.surfaceElevatedNS.cgColor
            dockSurface.layer?.borderColor = FairyTheme.hairlineDefaultNS.cgColor

            // Always preserve elevation2Shadow; render V6.3 focus halo on dedicated `focusHaloLayer`.
            let shadow = NSShadow()
            shadow.shadowColor = NSColor.black.withAlphaComponent(FairyTheme.isDarkAppearance(effectiveAppearance) ? 0.28 : 0.08)
            shadow.shadowBlurRadius = 10
            shadow.shadowOffset = NSSize(width: 0, height: -3)
            dockSurface.shadow = shadow

            let strokeColor = FairyTheme.focusRingStrokeNS.cgColor
            let haloColor = FairyTheme.focusRingHaloNS.cgColor
            CATransaction.begin()
            if animated {
                CATransaction.setAnimationDuration(FairyTheme.Metrics.focusRingAnimationDuration)
                CATransaction.setAnimationTimingFunction(CAMediaTimingFunction(name: .easeOut))
            } else {
                CATransaction.setDisableActions(true)
            }
            focusHaloLayer.strokeColor = haloColor
            focusHaloLayer.opacity = showRing ? 1.0 : 0.0
            focusBorderLayer.strokeColor = strokeColor
            focusBorderLayer.opacity = showRing ? 1.0 : 0.0
            CATransaction.commit()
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

/// Circular AppKit action button with live `NSTrackingArea` hover state for the pill composer's
/// left `+` and right Send/Stop controls.
@MainActor
private final class ComposerCircularActionButton: NSButton {
    var onHoverChanged: ((Bool) -> Void)?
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
                HStack(spacing: 8) {
                    RoundedRectangle(cornerRadius: 1.5)
                        .fill(FairyTheme.accentPrimary)
                        .frame(width: 3, height: 18)

                    Text(PreviewMarkdownStripper.strip(quote.content))
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkSecondary)
                        .lineLimit(1)
                        .truncationMode(.tail)

                    Spacer(minLength: 4)

                    Button(action: onClearQuote) {
                        Image(systemName: "xmark")
                            .font(.system(size: 10, weight: .semibold))
                            .foregroundStyle(FairyTheme.inkMuted)
                            .frame(width: 20, height: 20)
                    }
                    .buttonStyle(.plain)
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
                                                .font(.system(size: 18, weight: .medium))
                                                .foregroundStyle(FairyTheme.inkSecondary)
                                            Text(item.filename)
                                                .font(.system(size: 9))
                                                .foregroundStyle(FairyTheme.inkMuted)
                                                .lineLimit(1)
                                                .padding(.horizontal, 4)
                                        }
                                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                                        .background(FairyTheme.modalWell)
                                    }
                                }
                                .frame(width: 56, height: 56)
                                .clipShape(RoundedRectangle(cornerRadius: 10, style: .continuous))
                                .overlay(
                                    RoundedRectangle(cornerRadius: 10, style: .continuous)
                                        .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
                                )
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
                                .buttonStyle(.plain)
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
    }
}
