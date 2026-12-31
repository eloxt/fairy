import AppKit
import FairyCore
import Observation
import QuartzCore
import SwiftUI

/// Pure AppKit center chat pane (`Column 1` of `MainSplitViewController`) coordinating:
/// - UI&UX Q2 top centered `34pt` floating Bot capsule (`NSVisualEffectView(.hudWindow)` + light ambient shadow
///   + ReduceTransparency fallback; click toggles Inspector)
/// - Native drag & double-click zoom titlebar strips flanking the floating capsule (honoring `AppleActionOnDoubleClick`)
/// - `InChatFindBarController` (`Cmd+F`) floating directly beneath the Bot capsule
/// - `MessageScrollController` (pure AppKit retained-row streaming engine)
/// - Floating `36x36pt` scroll-to-bottom `⌄` button + unread pill (`12pt` above Composer)
/// - `ComposerContainerView` (IME-safe `NSTextView` + subtle 0.5pt neutral focus lift)
/// - `AttachmentDropCoordinatorView` (transparent pass-through Finder drop overlay).
@MainActor
public final class ChatSplitPaneController: NSViewController {
    public let session: AppSessionController
    public let workspaceStore: WorkspaceStore
    public let fixedBotID: String?
    public let messageScrollController: MessageScrollController
    public let findBarController: InChatFindBarController
    public let composerView: ComposerContainerView

    public var onToggleInspector: (() -> Void)?

    private let topScrollFadeView = TopScrollFadeView()
    private let titlebarDragView = FloatingTitlebarDragView()
    private let botCapsuleView = FloatingBotCapsuleView()
    private let scrollToBottomButton = ScrollToBottomFloatingButton()
    private let dropCoordinator = AttachmentDropCoordinatorView()

    // Internal test hooks.
    var botCapsuleViewForTesting: NSView { botCapsuleView }
    var botCapsuleSolidSurfaceForTesting: NSView { botCapsuleView.solidSurfaceViewForTesting }
    var botCapsuleContentHostForTesting: NSView { botCapsuleView.contentHostForTesting }
    var botCapsuleHasEmptySafeAreaRegionsForTesting: Bool { botCapsuleView.hasEmptySafeAreaRegionsForTesting }

    private var observedBotID: String?
    private var lastAppliedRevision: UInt64 = UInt64.max
    private var lastAppliedLanguageRevision: UInt64 = UInt64.max
    private var isObservationActive: Bool = false

    private var activeBot: BotDTO? {
        if let fixedBotID {
            return workspaceStore.bot(for: fixedBotID)
        }
        return workspaceStore.selectedBot
    }

    public init(
        session: AppSessionController,
        workspaceStore: WorkspaceStore,
        fixedBotID: String? = nil
    ) {
        self.session = session
        self.workspaceStore = workspaceStore
        self.fixedBotID = fixedBotID
        self.messageScrollController = MessageScrollController(
            session: session,
            threadStore: workspaceStore.threadStore
        )
        self.findBarController = InChatFindBarController(session: session)
        self.composerView = ComposerContainerView(session: session)
        super.init(nibName: nil, bundle: nil)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    public override func loadView() {
        let root = FlippedCanvasView(frame: NSRect(x: 0, y: 0, width: 640, height: 760))
        root.autoresizingMask = [.width, .height]
        self.view = root

        // 1. High-performance AppKit streaming scroll view (full bleed behind floating top capsule & bottom composer).
        addChild(messageScrollController)
        messageScrollController.view.frame = root.bounds
        messageScrollController.view.autoresizingMask = [.width, .height]
        root.addSubview(messageScrollController.view)

        // 1.5 Soft top gradient fade mask so scrolled text never bleeds harshly through the floating capsule.
        root.addSubview(topScrollFadeView)

        // 2. Titlebar drag & double-click zoom layer at top 44pt (left & right of centered capsule).
        root.addSubview(titlebarDragView)

        // 3. UI&UX Q2 centered 34pt floating Bot capsule.
        botCapsuleView.onTapped = { [weak self] in
            self?.onToggleInspector?()
        }
        root.addSubview(botCapsuleView)

        // 4. Floating In-Chat Find Bar directly below top Bot capsule.
        addChild(findBarController)
        root.addSubview(findBarController.view)

        // 5. Floating 36x36pt scroll-to-bottom button + unread pill.
        scrollToBottomButton.isHidden = true
        scrollToBottomButton.onTapped = { [weak self] in
            self?.messageScrollController.scrollToBottomAction(animated: true)
        }
        root.addSubview(scrollToBottomButton)

        // 6. Floating Composer Dock.
        root.addSubview(composerView)

        // 7. Pass-through Finder drag-drop overlay.
        dropCoordinator.autoresizingMask = [.width, .height]
        dropCoordinator.frame = root.bounds
        dropCoordinator.onFilesDropped = { [weak self] urls in
            self?.handleUploadFiles(urls)
        }
        dropCoordinator.onImageDropped = { [weak self] image in
            guard let self, let botID = self.activeBot?.id else { return }
            Task { @MainActor in
                await self.workspaceStore.threadStore.uploadPastedImage(botID: botID, image: image)
                self.syncComposerState()
            }
        }
        root.addSubview(dropCoordinator)

        wireCallbacks()
        startObservingWorkspaceAndThread()
        syncFromStores(force: true)
    }

    public override func viewDidLayout() {
        super.viewDidLayout()
        layoutOverlays()
    }

    public func presentFindBar() {
        findBarController.present()
        layoutOverlays()
    }

    /// Jumps to a specific message in the active bot's thread (loading `around_seq` if needed)
    /// and triggers the highlight pulse animation.
    public func jumpToMessage(messageID: String, seq: Int64) {
        guard let botID = activeBot?.id else { return }
        let thread = workspaceStore.threadStore.state(for: botID)
        if let existing = thread.keyedMessages.first(where: { $0.message.id == messageID || (seq > 0 && $0.message.seq == seq) }) {
            messageScrollController.jumpToMessage(rowKey: existing.id)
            return
        }
        Task { @MainActor [weak self] in
            guard let self else { return }
            _ = await self.workspaceStore.threadStore.loadMessagesAround(botID: botID, seq: seq)
            self.syncFromStores(force: true)
            let updatedThread = self.workspaceStore.threadStore.state(for: botID)
            if let hit = updatedThread.keyedMessages.first(where: { $0.message.id == messageID || (seq > 0 && $0.message.seq == seq) }) {
                self.messageScrollController.jumpToMessage(rowKey: hit.id)
            }
        }
    }

    // MARK: - Store Observation & Sync

    private func wireCallbacks() {
        messageScrollController.callbacks = MessageRowCallbacks(
            onQuoteMessage: { [weak self] message in
                guard let self, let botID = self.activeBot?.id else { return }
                let state = self.workspaceStore.threadStore.state(for: botID)
                state.quotedMessage = message
                state.bumpVersion()
                self.syncComposerState()
            },
            onRetryTurnGroup: { [weak self] messageID in
                guard let self, let botID = self.activeBot?.id else { return }
                Task { @MainActor in
                    await self.workspaceStore.threadStore.retryTurnGroup(botID: botID, messageID: messageID)
                }
            },
            onSubmitQuestion: { [weak self] questionID, answers in
                guard let self, let botID = self.activeBot?.id else { return }
                Task { @MainActor in
                    await self.workspaceStore.threadStore.submitQuestionAnswer(
                        botID: botID,
                        questionID: questionID,
                        answers: answers
                    )
                }
            },
            onSkipQuestion: { [weak self] questionID in
                guard let self, let botID = self.activeBot?.id else { return }
                Task { @MainActor in
                    await self.workspaceStore.threadStore.skipQuestion(botID: botID, questionID: questionID)
                }
            },
            onApproveTool: { [weak self] approvalID, remember in
                guard let self, let botID = self.activeBot?.id else { return }
                Task { @MainActor in
                    await self.workspaceStore.threadStore.approveToolApproval(
                        botID: botID,
                        approvalID: approvalID,
                        rememberForTurn: remember
                    )
                }
            },
            onCancelTool: { [weak self] approvalID in
                guard let self, let botID = self.activeBot?.id else { return }
                Task { @MainActor in
                    await self.workspaceStore.threadStore.cancelToolApproval(botID: botID, approvalID: approvalID)
                }
            },
            onStopTool: { [weak self] approvalID in
                guard let self, let botID = self.activeBot?.id else { return }
                Task { @MainActor in
                    await self.workspaceStore.threadStore.stopToolApproval(botID: botID, approvalID: approvalID)
                }
            },
            onRequestLoadOlder: { [weak self] in
                guard let self, let botID = self.activeBot?.id else {
                    self?.messageScrollController.cancelPendingPrependIfNeeded()
                    return
                }
                Task { @MainActor in
                    let loadedCount = await self.workspaceStore.threadStore.loadOlderMessages(botID: botID)
                    if loadedCount == 0 {
                        self.messageScrollController.cancelPendingPrependIfNeeded()
                    }
                }
            },
            onAnchorStateChanged: { [weak self] mode in
                self?.updateScrollToBottomBadge(for: mode)
            }
        )

        findBarController.onQueryChanged = { [weak self] query in
            self?.messageScrollController.matchingRowKeys(for: query) ?? []
        }
        findBarController.onJumpToRowKey = { [weak self] key in
            self?.messageScrollController.jumpToMessage(rowKey: key)
        }
        findBarController.onDismiss = { [weak self] in
            self?.messageScrollController.clearFindHighlight()
        }

        composerView.onSend = { [weak self] in
            guard let self, let botID = self.activeBot?.id else { return }
            self.messageScrollController.scrollToBottomAction(animated: false)
            Task { @MainActor in
                await self.workspaceStore.threadStore.sendMessage(botID: botID)
            }
        }
        composerView.onStop = { [weak self] in
            guard let self, let botID = self.activeBot?.id else { return }
            Task { @MainActor in
                await self.workspaceStore.threadStore.stopActiveRun(botID: botID)
            }
        }
        composerView.onDraftChanged = { [weak self] text in
            guard let self, let botID = self.activeBot?.id else { return }
            self.workspaceStore.threadStore.state(for: botID).draftText = text
        }
        composerView.onClearQuote = { [weak self] in
            guard let self, let botID = self.activeBot?.id else { return }
            let state = self.workspaceStore.threadStore.state(for: botID)
            state.quotedMessage = nil
            state.bumpVersion()
            self.syncComposerState()
        }
        composerView.onPickAttachments = { [weak self] urls in
            self?.handleUploadFiles(urls)
        }
        composerView.onPasteImage = { [weak self] image in
            guard let self, let botID = self.activeBot?.id else { return }
            Task { @MainActor in
                await self.workspaceStore.threadStore.uploadPastedImage(botID: botID, image: image)
                self.syncComposerState()
            }
        }
        composerView.onRemoveAttachment = { [weak self] localID in
            guard let self, let botID = self.activeBot?.id else { return }
            Task { @MainActor in
                await self.workspaceStore.threadStore.removePendingAttachment(botID: botID, localID: localID)
                self.syncComposerState()
            }
        }
        composerView.onTotalHeightChanged = { [weak self] height in
            guard let self else { return }
            self.layoutOverlays()
            self.messageScrollController.updateContentInsets(bottom: height + 20)
        }
    }

    private func handleUploadFiles(_ urls: [URL]) {
        guard let botID = activeBot?.id else { return }
        Task { @MainActor in
            for url in urls {
                await workspaceStore.threadStore.uploadAttachment(botID: botID, fileURL: url)
            }
            syncComposerState()
        }
    }

    private func startObservingWorkspaceAndThread() {
        guard !isObservationActive else { return }
        isObservationActive = true
        observeLoop()
    }

    private func observeLoop() {
        withObservationTracking {
            let bot = activeBot
            _ = session.languageCoordinator.revision
            if let botID = bot?.id {
                let thread = workspaceStore.threadStore.state(for: botID)
                _ = thread.revision
                _ = thread.pendingAttachments
                _ = thread.quotedMessage
                _ = thread.isStreaming
            }
        } onChange: { [weak self] in
            Task { @MainActor [weak self] in
                guard let self else { return }
                self.syncFromStores(force: false)
                self.observeLoop()
            }
        }
    }

    private func syncFromStores(force: Bool) {
        let bot = activeBot
        botCapsuleView.configure(bot: bot, fallbackTitle: session.languageCoordinator.localized("app.name"))

        let botChanged = observedBotID != bot?.id
        observedBotID = bot?.id

        let languageChanged = lastAppliedLanguageRevision != session.languageCoordinator.revision
        lastAppliedLanguageRevision = session.languageCoordinator.revision

        if let bot {
            let thread = workspaceStore.threadStore.state(for: bot.id)
            if force || botChanged || languageChanged || lastAppliedRevision != thread.revision {
                lastAppliedRevision = thread.revision
                messageScrollController.applySnapshot(
                    bot: bot,
                    messages: thread.keyedMessages,
                    isStreaming: thread.isStreaming,
                    statusText: thread.activeStatusText,
                    hasMoreBefore: thread.hasMoreBefore,
                    resetScrollToBottom: botChanged
                )
            }
            composerView.updateState(
                draft: thread.draftText,
                quotedMessage: thread.quotedMessage,
                attachments: thread.pendingAttachments,
                isStreaming: thread.isStreaming,
                isSwitchingBot: botChanged,
                botName: bot.name
            )
        } else {
            messageScrollController.applySnapshot(
                bot: nil,
                messages: [],
                isStreaming: false,
                statusText: nil,
                hasMoreBefore: false,
                resetScrollToBottom: true
            )
            composerView.updateState(
                draft: "",
                quotedMessage: nil,
                attachments: [],
                isStreaming: false,
                isSwitchingBot: botChanged,
                botName: nil
            )
        }

        layoutOverlays()
    }

    private func syncComposerState() {
        guard let bot = activeBot else { return }
        let thread = workspaceStore.threadStore.state(for: bot.id)
        composerView.updateState(
            draft: thread.draftText,
            quotedMessage: thread.quotedMessage,
            attachments: thread.pendingAttachments,
            isStreaming: thread.isStreaming,
            botName: bot.name
        )
        layoutOverlays()
    }

    private func updateScrollToBottomBadge(for mode: ScrollAnchorMode) {
        switch mode {
        case .userDetached(let unread):
            scrollToBottomButton.isHidden = false
            scrollToBottomButton.setUnreadCount(unread)
        default:
            scrollToBottomButton.isHidden = true
            scrollToBottomButton.setUnreadCount(0)
        }
    }

    private func layoutOverlays() {
        let w = view.bounds.width
        let h = view.bounds.height
        guard w > 0, h > 0 else { return }

        // Top 56pt soft fade mask above the scroll view so scrolling text dissolves cleanly behind the top capsule.
        topScrollFadeView.frame = NSRect(x: 0, y: 0, width: w, height: 56)

        // Top 44pt native drag strip.
        titlebarDragView.frame = NSRect(x: 0, y: 0, width: w, height: 44)

        // Centered 34pt floating Bot capsule (top 10pt clearance).
        let pillSize = botCapsuleView.intrinsicContentSize
        let pillW = min(max(120, pillSize.width), max(120, w - 96))
        let pillX = floor((w - pillW) * 0.5)
        botCapsuleView.frame = NSRect(x: pillX, y: 10, width: pillW, height: 34)

        // In-Chat Find capsule directly below top Bot capsule (10pt vertical clearance).
        let findW: CGFloat = 320
        findBarController.view.frame = NSRect(x: floor((w - findW) * 0.5), y: 54, width: findW, height: 34)

        // Bottom Composer Dock.
        let compH = composerView.currentTotalHeight
        composerView.frame = NSRect(x: 0, y: max(56, h - compH), width: w, height: compH)

        // Floating 36x36pt scroll-to-bottom button centered 12pt above Composer.
        let btnSize: CGFloat = 36
        let btnY = max(60, composerView.frame.minY - 12 - btnSize)
        scrollToBottomButton.frame = NSRect(x: floor((w - btnSize) * 0.5), y: btnY, width: btnSize, height: btnSize)

        messageScrollController.updateContentInsets(top: 56, bottom: compH + 20)
    }
}

// MARK: - Supporting Native AppKit Controls (Q2 Floating Capsule, Drag Strip & Scroll-to-Bottom Button)

@MainActor
private final class FlippedCanvasView: NSView {
    override var isFlipped: Bool { true }
}

/// Pass-through top gradient scrim fading scrolled messages softly behind the floating Bot capsule.
@MainActor
private final class TopScrollFadeView: NSView {
    private let gradientLayer = CAGradientLayer()

    override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        wantsLayer = true
        gradientLayer.startPoint = CGPoint(x: 0.5, y: 1.0)
        gradientLayer.endPoint = CGPoint(x: 0.5, y: 0.0)
        gradientLayer.locations = [0.0, 0.45, 1.0]
        layer?.addSublayer(gradientLayer)
        applyColors()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func hitTest(_ point: NSPoint) -> NSView? {
        nil
    }

    override func layout() {
        super.layout()
        CATransaction.begin()
        CATransaction.setDisableActions(true)
        gradientLayer.frame = bounds
        CATransaction.commit()
    }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        applyColors()
    }

    private func applyColors() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            let canvas = FairyTheme.surfaceCanvasNS
            CATransaction.begin()
            CATransaction.setDisableActions(true)
            gradientLayer.colors = [
                canvas.withAlphaComponent(0.96).cgColor,
                canvas.withAlphaComponent(0.72).cgColor,
                canvas.withAlphaComponent(0.0).cgColor,
            ]
            CATransaction.commit()
        }
    }
}

/// Handles native macOS window dragging and system-compliant titlebar double-click zoom/miniaturize
/// in the empty regions flanking the top floating Bot capsule.
@MainActor
private final class FloatingTitlebarDragView: NSView {
    override func mouseDown(with event: NSEvent) {
        guard let window else {
            super.mouseDown(with: event)
            return
        }
        if event.clickCount == 2 {
            let action = UserDefaults.standard.string(forKey: "AppleActionOnDoubleClick") ?? "Maximize"
            switch action {
            case "Minimize":
                window.miniaturize(nil)
            case "None":
                break
            default:
                window.zoom(nil)
            }
            return
        }
        window.performDrag(with: event)
    }
}

/// UI&UX Q2 signed top centered `34pt` floating Bot capsule:
/// - `NSVisualEffectView(.hudWindow)` + light ambient shadow (zero outer border, zero top highlight stroke)
/// - Automatically falls back to solid surface when `ReduceTransparency` is enabled
/// - Houses `22pt` static 3D avatar (`.topCapsule`) + `13.5pt Semibold` name; click toggles Inspector.
@MainActor
private final class FloatingBotCapsuleView: NSView {
    var onTapped: (() -> Void)?

    private let solidSurfaceView = NSView()
    private let effectView = NSVisualEffectView()
    private let tintBackingView = NSView()
    private let contentHost = NSHostingView(rootView: CapsulePillContent(bot: nil, fallbackTitle: "Fairy"))
    private var cachedWidth: CGFloat = 144
    private nonisolated(unsafe) var accessibilityObserver: NSObjectProtocol?

    var contentHostForTesting: NSView { contentHost }
    var solidSurfaceViewForTesting: NSView { solidSurfaceView }
    var hasEmptySafeAreaRegionsForTesting: Bool { contentHost.safeAreaRegions.isEmpty }

    override var intrinsicContentSize: NSSize {
        NSSize(width: cachedWidth, height: 34)
    }

    override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        wantsLayer = true
        layer?.cornerRadius = 17
        layer?.cornerCurve = .continuous
        layer?.masksToBounds = false

        solidSurfaceView.wantsLayer = true
        solidSurfaceView.layer?.cornerRadius = 17
        solidSurfaceView.layer?.cornerCurve = .continuous
        solidSurfaceView.layer?.masksToBounds = true
        solidSurfaceView.layer?.borderWidth = 0
        solidSurfaceView.layer?.borderColor = nil
        solidSurfaceView.autoresizingMask = [.width, .height]
        addSubview(solidSurfaceView)

        effectView.material = .hudWindow
        effectView.blendingMode = .withinWindow
        effectView.state = .active
        effectView.wantsLayer = true
        effectView.layer?.cornerRadius = 17
        effectView.layer?.cornerCurve = .continuous
        effectView.layer?.masksToBounds = true
        effectView.autoresizingMask = [.width, .height]
        solidSurfaceView.addSubview(effectView)

        tintBackingView.wantsLayer = true
        tintBackingView.autoresizingMask = [.width, .height]
        solidSurfaceView.addSubview(tintBackingView)

        contentHost.safeAreaRegions = []
        contentHost.autoresizingMask = [.width, .height]
        solidSurfaceView.addSubview(contentHost)

        accessibilityObserver = NSWorkspace.shared.notificationCenter.addObserver(
            forName: NSWorkspace.accessibilityDisplayOptionsDidChangeNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor [weak self] in
                self?.applyChrome()
            }
        }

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
        solidSurfaceView.frame = bounds
        effectView.frame = solidSurfaceView.bounds
        tintBackingView.frame = solidSurfaceView.bounds
        contentHost.frame = solidSurfaceView.bounds
    }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        applyChrome()
    }

    override func mouseDown(with event: NSEvent) {
        onTapped?()
    }

    func configure(bot: BotDTO?, fallbackTitle: String) {
        contentHost.rootView = CapsulePillContent(bot: bot, fallbackTitle: fallbackTitle)
        let title = bot?.name ?? fallbackTitle
        let attrs: [NSAttributedString.Key: Any] = [.font: NSFont.systemFont(ofSize: 13.5, weight: .semibold)]
        let textW = ceil((title as NSString).size(withAttributes: attrs).width)
        cachedWidth = min(320, max(118, textW + 58))
        applyChrome()
    }

    private func applyChrome() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            let reduceTrans = FairyAccessibility.shouldReduceTransparency
            let isDark = FairyTheme.isDarkAppearance(effectiveAppearance)

            effectView.isHidden = reduceTrans
            effectView.state = reduceTrans ? .inactive : .active
            solidSurfaceView.layer?.backgroundColor = reduceTrans
                ? FairyTheme.surfaceElevatedNS.cgColor
                : NSColor.clear.cgColor
            tintBackingView.isHidden = reduceTrans
            tintBackingView.layer?.backgroundColor = FairyTheme.surfaceElevatedNS
                .withAlphaComponent(isDark ? 0.84 : 0.86)
                .cgColor
            solidSurfaceView.layer?.borderWidth = 0
            solidSurfaceView.layer?.borderColor = nil

            let shadow = NSShadow()
            shadow.shadowColor = NSColor.black.withAlphaComponent(isDark ? 0.24 : 0.08)
            shadow.shadowBlurRadius = isDark ? 12 : 10
            shadow.shadowOffset = NSSize(width: 0, height: -2)
            self.shadow = shadow
        }
    }
}

private struct CapsulePillContent: View {
    let bot: BotDTO?
    let fallbackTitle: String

    var body: some View {
        HStack(spacing: 8) {
            if let bot {
                BotAvatarMacView(
                    shape: bot.normalizedShape,
                    color: bot.normalizedColor,
                    slot: .topCapsule
                )
            }
            Text(bot?.name ?? fallbackTitle)
                .font(.system(size: 13.5, weight: .semibold))
                .foregroundStyle(FairyTheme.inkPrimary)
                .lineLimit(1)
                .truncationMode(.tail)
        }
        .padding(.horizontal, 12)
        .frame(height: 34, alignment: .center)
        .ignoresSafeArea()
        .fairyNativeAccentGuard()
    }
}

/// Floating `36x36pt` circular scroll-to-bottom button with optional unread badge.
@MainActor
private final class ScrollToBottomFloatingButton: NSView {
    var onTapped: (() -> Void)?

    private let effectView = NSVisualEffectView()
    private let button = NSButton()
    private let badgeLabel = NSTextField(labelWithString: "")

    override init(frame frameRect: NSRect) {
        super.init(frame: NSRect(x: 0, y: 0, width: 36, height: 36))
        wantsLayer = true
        layer?.masksToBounds = false

        effectView.material = .hudWindow
        effectView.blendingMode = .withinWindow
        effectView.state = .active
        effectView.wantsLayer = true
        effectView.layer?.cornerRadius = 18
        effectView.layer?.masksToBounds = true
        effectView.frame = NSRect(x: 0, y: 0, width: 36, height: 36)
        addSubview(effectView)

        button.isBordered = false
        button.wantsLayer = true
        button.layer?.cornerRadius = 18
        button.layer?.borderWidth = 0
        button.layer?.borderColor = nil
        button.image = NSImage(systemSymbolName: "chevron.down", accessibilityDescription: nil)
        button.contentTintColor = FairyTheme.inkPrimaryNS
        button.target = self
        button.action = #selector(handleClick)
        button.frame = NSRect(x: 0, y: 0, width: 36, height: 36)
        addSubview(button)

        badgeLabel.isHidden = true
        badgeLabel.wantsLayer = true
        badgeLabel.layer?.cornerRadius = 8
        badgeLabel.layer?.masksToBounds = true
        badgeLabel.alignment = .center
        badgeLabel.font = NSFont.monospacedDigitSystemFont(ofSize: 10, weight: .semibold)
        addSubview(badgeLabel)

        applyColors()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        applyColors()
    }

    func setUnreadCount(_ count: Int) {
        if count <= 0 {
            badgeLabel.isHidden = true
            return
        }
        badgeLabel.isHidden = false
        badgeLabel.stringValue = count > 99 ? "99+" : "\(count)"
        badgeLabel.sizeToFit()
        let w = max(16, ceil(badgeLabel.frame.width) + 8)
        badgeLabel.frame = NSRect(x: 36 - w + 4, y: 24, width: w, height: 16)
    }

    private func applyColors() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            let reduceTrans = FairyAccessibility.shouldReduceTransparency
            let isDark = FairyTheme.isDarkAppearance(effectiveAppearance)
            effectView.isHidden = reduceTrans
            effectView.state = reduceTrans ? .inactive : .active
            button.layer?.backgroundColor = (
                reduceTrans
                    ? FairyTheme.surfaceElevatedNS
                    : FairyTheme.surfaceElevatedNS.withAlphaComponent(isDark ? 0.80 : 0.84)
            ).cgColor
            button.layer?.borderWidth = 0
            button.layer?.borderColor = nil
            badgeLabel.layer?.backgroundColor = FairyTheme.accentPrimaryNS.cgColor
            badgeLabel.textColor = FairyTheme.accentTextNS

            let shadow = NSShadow()
            shadow.shadowColor = NSColor.black.withAlphaComponent(isDark ? 0.24 : 0.10)
            shadow.shadowBlurRadius = 10
            shadow.shadowOffset = NSSize(width: 0, height: -2)
            self.shadow = shadow
        }
    }

    @objc private func handleClick() {
        onTapped?()
    }
}
