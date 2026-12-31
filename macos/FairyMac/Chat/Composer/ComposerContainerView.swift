import AppKit
import FairyCore
import QuartzCore
import SwiftUI

/// Pure AppKit floating Composer Dock strictly adhering to UI&UX Q5:
/// - Pure monochrome V6.3 `1.5pt` zero-jitter focus ring (Light `#171717` / Dark `#F2F2F2` + halo `0.10/0.14`
///   + `elevation2Shadow` + `0.14s easeOut`, ZERO system blue accent, `0pt` displacement).
/// - Hosts `FairyComposerTextView` auto-growing in `[36pt, 180pt]` with internal vertical scroll beyond `180pt`.
/// - Displays quote preview bar, `56x56pt r10` attachment thumbnail chips + remove `×`,
///   and Send / Stop-Generation button (`POST /v1/runs/{run_id}/stop`) with no artificial 1,000-char block.
@MainActor
public final class ComposerContainerView: NSView {
    public static let cornerRadius: CGFloat = 16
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

    public private(set) var currentTotalHeight: CGFloat = 86

    private let dockSurface = FlippedNSView()
    private let focusHaloLayer = CAShapeLayer()
    private let focusBorderLayer = CAShapeLayer()
    private let textScrollView = NSScrollView()
    private let attachButton = NSButton()
    private let sendOrStopButton = NSButton()
    private let counterLabel = NSTextField(labelWithString: "")
    private var accessoryHost: NSHostingView<ComposerAccessoryHeaderView>?

    private var isEditorFocused: Bool = false
    private var isStreaming: Bool = false
    private var currentBotName: String?
    private var quotedMessage: MessageDTO?
    private var attachments: [PendingAttachmentItem] = []
    private var textAreaHeight: CGFloat = FairyComposerTextView.minimumHeight
    private var accessoryHeight: CGFloat = 0
    private var lastTextLayoutWidth: CGFloat = 0

    // Internal test hooks for verifying flipped layout & Dark Mode color updates.
    var dockSurfaceForTesting: NSView { dockSurface }
    var textScrollViewForTesting: NSScrollView { textScrollView }
    var attachButtonForTesting: NSButton { attachButton }
    var sendOrStopButtonForTesting: NSButton { sendOrStopButton }
    var accessoryHostForTesting: NSView? { accessoryHost }

    public override var isFlipped: Bool { true }

    public init(session: AppSessionController) {
        self.session = session
        super.init(frame: NSRect(x: 0, y: 0, width: 640, height: 86))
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
        dockSurface.layer?.cornerRadius = Self.cornerRadius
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
            self.updateCounterAndButtons()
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

        attachButton.isBordered = false
        attachButton.image = NSImage(systemSymbolName: "paperclip", accessibilityDescription: session.languageCoordinator.localized("chat.composer.attach"))
        attachButton.contentTintColor = FairyTheme.inkSecondaryNS
        attachButton.toolTip = session.languageCoordinator.localized("chat.composer.attach")
        attachButton.target = self
        attachButton.action = #selector(handleAttachClicked)
        dockSurface.addSubview(attachButton)

        counterLabel.font = NSFont.monospacedDigitSystemFont(ofSize: 11.5, weight: .regular)
        counterLabel.textColor = FairyTheme.inkMutedNS
        counterLabel.alignment = .right
        counterLabel.isHidden = true
        dockSurface.addSubview(counterLabel)

        sendOrStopButton.isBordered = false
        sendOrStopButton.wantsLayer = true
        sendOrStopButton.layer?.cornerRadius = 14
        sendOrStopButton.target = self
        sendOrStopButton.action = #selector(handlePrimaryAction)
        dockSurface.addSubview(sendOrStopButton)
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
        let topPad: CGFloat = 8
        let toolbarH: CGFloat = 34
        let bottomPad: CGFloat = 8

        var cursorY = topPad
        if let acc = accessoryHost, accessoryHeight > 0 {
            acc.frame = NSRect(x: 12, y: cursorY, width: dockW - 24, height: accessoryHeight)
            cursorY += accessoryHeight + 4
        }

        let textWidth = max(100, dockW - 24)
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

        textScrollView.frame = NSRect(x: 12, y: cursorY, width: textWidth, height: textAreaHeight)
        cursorY += textAreaHeight + 4

        let barY = cursorY
        attachButton.frame = NSRect(x: 10, y: barY + 3, width: 28, height: 28)
        sendOrStopButton.frame = NSRect(x: dockW - 38, y: barY + 3, width: 28, height: 28)
        counterLabel.frame = NSRect(x: dockW - 126, y: barY + 9, width: 82, height: 16)

        let dockH = ceil(barY + toolbarH + bottomPad)
        dockSurface.frame = NSRect(x: dockX, y: 0, width: dockW, height: dockH)

        let inset = FairyTheme.Metrics.focusRingLineWidth * 0.5
        let ringRect = dockSurface.bounds.insetBy(dx: inset, dy: inset)
        let ringPath = CGPath(
            roundedRect: ringRect,
            cornerWidth: Self.cornerRadius - inset,
            cornerHeight: Self.cornerRadius - inset,
            transform: nil
        )
        focusBorderLayer.path = ringPath
        let haloRect = dockSurface.bounds.insetBy(dx: -1.0, dy: -1.0)
        focusHaloLayer.path = CGPath(
            roundedRect: haloRect,
            cornerWidth: Self.cornerRadius + 1.0,
            cornerHeight: Self.cornerRadius + 1.0,
            transform: nil
        )

        let totalH = dockH + 14
        if abs(totalH - currentTotalHeight) > 0.5 {
            currentTotalHeight = totalH
            onTotalHeightChanged?(totalH)
        }
    }

    private func updateCounterAndButtons() {
        counterLabel.isHidden = true
        counterLabel.stringValue = ""

        let hasText = !textView.string.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        let hasReadyAttachment = attachments.contains(where: { $0.uploadedDTO != nil })
        let isUploading = attachments.contains(where: \.isUploading)
        let canSend = (hasText || hasReadyAttachment) && !isUploading

        effectiveAppearance.performAsCurrentDrawingAppearance {
            let attachTitle = session.languageCoordinator.localized("chat.composer.attach")
            attachButton.image = NSImage(systemSymbolName: "paperclip", accessibilityDescription: attachTitle)
            attachButton.toolTip = attachTitle
            attachButton.setAccessibilityLabel(attachTitle)
            attachButton.contentTintColor = FairyTheme.inkSecondaryNS
            if isStreaming {
                let stopTitle = session.languageCoordinator.localized("chat.composer.stop")
                sendOrStopButton.isEnabled = true
                sendOrStopButton.image = NSImage(systemSymbolName: "stop.fill", accessibilityDescription: stopTitle)
                sendOrStopButton.contentTintColor = FairyTheme.accentTextNS
                sendOrStopButton.layer?.backgroundColor = FairyTheme.accentPrimaryNS.cgColor
                sendOrStopButton.toolTip = stopTitle
                sendOrStopButton.setAccessibilityLabel(stopTitle)
            } else {
                let sendTitle = session.languageCoordinator.localized("chat.composer.send")
                sendOrStopButton.isEnabled = canSend
                sendOrStopButton.image = NSImage(systemSymbolName: "arrow.up", accessibilityDescription: sendTitle)
                if canSend {
                    sendOrStopButton.contentTintColor = FairyTheme.accentTextNS
                    sendOrStopButton.layer?.backgroundColor = FairyTheme.accentPrimaryNS.cgColor
                } else {
                    sendOrStopButton.contentTintColor = FairyTheme.inkMutedNS
                    sendOrStopButton.layer?.backgroundColor = FairyTheme.inkFillSelectedNS.cgColor
                }
                sendOrStopButton.toolTip = sendTitle
                sendOrStopButton.setAccessibilityLabel(sendTitle)
            }
        }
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
