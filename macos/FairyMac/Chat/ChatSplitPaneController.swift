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
    private let emptyWelcomeView = EmptyChatWelcomeContainerView()
    private let titlebarDragView = FloatingTitlebarDragView()
    private let botCapsuleView = FloatingBotCapsuleView()
    private let scrollToBottomButton = ScrollToBottomFloatingButton()
    private let dropCoordinator = AttachmentDropCoordinatorView()

    // Internal test hooks.
    var botCapsuleViewForTesting: NSView { botCapsuleView }
    var botCapsuleSolidSurfaceForTesting: NSView { botCapsuleView.solidSurfaceViewForTesting }
    var botCapsuleContentHostForTesting: NSView { botCapsuleView.contentHostForTesting }
    var botCapsuleHasEmptySafeAreaRegionsForTesting: Bool { botCapsuleView.hasEmptySafeAreaRegionsForTesting }
    var isEmptyWelcomeVisibleForTesting: Bool { !emptyWelcomeView.isHidden }

    private var observedBotID: String?
    private var lastAppliedRevision: UInt64 = UInt64.max
    private var lastAppliedLanguageRevision: UInt64 = UInt64.max
    private var isObservationActive: Bool = false
    private nonisolated(unsafe) var accessibilityObserver: NSObjectProtocol?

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
        let root = FlippedCanvasView(frame: NSRect(x: 0, y: 0, width: 640, height: 760))
        root.autoresizingMask = [.width, .height]
        self.view = root

        // 1. High-performance AppKit streaming scroll view (full bleed behind floating top capsule & bottom composer).
        addChild(messageScrollController)
        messageScrollController.view.frame = root.bounds
        messageScrollController.view.autoresizingMask = [.width, .height]
        root.addSubview(messageScrollController.view)

        // 1.25 Restrained centered welcome anchor for empty conversations (pass-through hitTest; hidden once messages exist).
        emptyWelcomeView.isHidden = true
        root.addSubview(emptyWelcomeView)

        // 1.5 Soft top gradient fade mask fallback (ONLY on macOS 14/15 or Reduce Transparency;
        // macOS 26+ uses native Liquid Glass scroll edge effect).
        root.addSubview(topScrollFadeView)
        updateTopScrollFadeVisibility()

        accessibilityObserver = NSWorkspace.shared.notificationCenter.addObserver(
            forName: NSWorkspace.accessibilityDisplayOptionsDidChangeNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor [weak self] in
                self?.updateTopScrollFadeVisibility()
            }
        }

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
            onResumeBrowserHandoff: { [weak self] handoffID in
                guard let self, let botID = self.activeBot?.id else { return }
                let epoch = self.workspaceStore.threadStore.state(for: botID).ledger.browserHandoff(id: handoffID)?.sessionEpoch
                Task { @MainActor in
                    await self.workspaceStore.threadStore.resumeBrowserHandoff(
                        botID: botID,
                        handoffID: handoffID,
                        sessionEpoch: epoch
                    )
                }
            },
            onCancelBrowserHandoff: { [weak self] handoffID in
                guard let self, let botID = self.activeBot?.id else { return }
                Task { @MainActor in
                    await self.workspaceStore.threadStore.cancelBrowserHandoff(botID: botID, handoffID: handoffID)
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
                    hasLoadedInitial: thread.hasLoadedInitial,
                    resetScrollToBottom: botChanged
                )
            }
            let showEmptyWelcome = thread.hasLoadedInitial
                && thread.keyedMessages.isEmpty
                && !thread.isStreaming
            emptyWelcomeView.configure(
                bot: bot,
                subtitle: session.languageCoordinator.localized("chat.empty.subtitle"),
                visible: showEmptyWelcome
            )
            composerView.updateState(
                draft: thread.draftText,
                quotedMessage: thread.quotedMessage,
                attachments: thread.pendingAttachments,
                isStreaming: thread.isStreaming,
                isSwitchingBot: botChanged,
                botName: bot.name
            )
        } else {
            emptyWelcomeView.configure(bot: nil, subtitle: "", visible: false)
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

    private func updateTopScrollFadeVisibility() {
        if #available(macOS 26.0, *) {
            // Native macOS 26+ Liquid Glass scroll edge replaces the handmade 56pt CAGradientLayer;
            // retain a gentle fade only when Reduce Transparency disables native glass edge effects.
            topScrollFadeView.isHidden = !FairyAccessibility.shouldReduceTransparency
        } else {
            topScrollFadeView.isHidden = false
        }
    }

    private func updateScrollToBottomBadge(for mode: ScrollAnchorMode) {
        switch mode {
        case .userDetached(let unread):
            scrollToBottomButton.setUnreadCount(unread)
            scrollToBottomButton.setFloatingVisible(true)
        default:
            scrollToBottomButton.setUnreadCount(0)
            scrollToBottomButton.setFloatingVisible(false)
        }
    }

    private func layoutOverlays() {
        let w = view.bounds.width
        let h = view.bounds.height
        guard w > 0, h > 0 else { return }

        // Top 56pt soft fade mask fallback (hidden on macOS 26+ when Liquid Glass is active).
        topScrollFadeView.frame = NSRect(x: 0, y: 0, width: w, height: 56)

        // Top 52pt native drag strip matching `.unified` toolbar titlebar band.
        titlebarDragView.frame = NSRect(x: 0, y: 0, width: w, height: 52)

        // Centered 34pt floating Bot capsule at y = 9pt -> centerY = 26.0pt (aligns 1:1 with `.unified` traffic lights).
        // In Popout mode (`fixedBotID != nil`, no sidebar), enforce `>= 88pt` leading clearance so the capsule
        // never overlaps the green zoom traffic light even when a 520pt Popout window opens its inline Inspector.
        let pillSize = botCapsuleView.intrinsicContentSize
        let pillW: CGFloat
        let pillX: CGFloat
        if fixedBotID != nil {
            let leadingClearance: CGFloat = 88
            let trailingMargin: CGFloat = 16
            let maxPillW = max(118, w - leadingClearance - trailingMargin)
            pillW = min(max(118, pillSize.width), maxPillW)
            let centeredX = floor((w - pillW) * 0.5)
            let maxPillX = max(leadingClearance, w - trailingMargin - pillW)
            pillX = min(max(leadingClearance, centeredX), maxPillX)
        } else {
            let maxPillW = max(118, w - 48)
            pillW = min(max(118, pillSize.width), maxPillW)
            pillX = floor((w - pillW) * 0.5)
        }
        botCapsuleView.frame = NSRect(x: pillX, y: 9, width: pillW, height: 34)

        // In-Chat Find capsule directly below top Bot capsule (10pt vertical clearance).
        let findW = min(320, max(200, w - 32))
        findBarController.view.frame = NSRect(x: floor((w - findW) * 0.5), y: 53, width: findW, height: 34)

        // Bottom Composer Dock.
        let compH = composerView.currentTotalHeight
        composerView.frame = NSRect(x: 0, y: max(56, h - compH), width: w, height: compH)

        // Centered empty-conversation welcome anchor between top 56pt chrome and bottom Composer.
        let welcomeTop: CGFloat = 56
        let welcomeBottom = composerView.frame.minY
        let welcomeH = max(0, welcomeBottom - welcomeTop)
        emptyWelcomeView.frame = NSRect(x: 0, y: welcomeTop, width: w, height: welcomeH)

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

/// Pass-through centered welcome anchor rendered over an empty conversation canvas:
/// `54pt` 3D avatar + assistant name (`heading17`) + one localized subtitle line (`caption12`).
@MainActor
private final class EmptyChatWelcomeContainerView: NSView {
    private var hosting: NSHostingView<EmptyChatWelcomeContentView>?
    private var lastBotID: String?
    private var lastBotName: String?
    private var lastShape: BotAvatarShape?
    private var lastColor: BotAvatarColorID?
    private var lastSubtitle: String?

    override func hitTest(_ point: NSPoint) -> NSView? {
        nil
    }

    func configure(bot: BotDTO?, subtitle: String, visible: Bool) {
        guard visible, let bot else {
            isHidden = true
            return
        }
        isHidden = false
        let shape = bot.normalizedShape
        let color = bot.normalizedColor
        if lastBotID == bot.id,
           lastBotName == bot.name,
           lastShape == shape,
           lastColor == color,
           lastSubtitle == subtitle,
           hosting != nil {
            return
        }
        lastBotID = bot.id
        lastBotName = bot.name
        lastShape = shape
        lastColor = color
        lastSubtitle = subtitle

        let root = EmptyChatWelcomeContentView(
            botName: bot.name,
            shape: shape,
            color: color,
            subtitle: subtitle
        )
        if let hosting {
            hosting.rootView = root
        } else {
            let host = NSHostingView(rootView: root)
            host.safeAreaRegions = []
            host.autoresizingMask = [.width, .height]
            host.frame = bounds
            addSubview(host)
            self.hosting = host
        }
    }
}

private struct EmptyChatWelcomeContentView: View {
    let botName: String
    let shape: BotAvatarShape
    let color: BotAvatarColorID
    let subtitle: String

    var body: some View {
        VStack(spacing: 10) {
            BotAvatarMacView(
                shape: shape,
                color: color,
                slot: .custom(size: 54, restPose: .center, hoverRadius: 0, interactiveHover: false)
            )
            .frame(width: 54, height: 54)

            Text(botName)
                .font(FairyTheme.Typography.heading17)
                .foregroundStyle(FairyTheme.inkPrimary)
                .lineLimit(1)
                .truncationMode(.tail)

            Text(subtitle)
                .font(FairyTheme.Typography.caption12)
                .foregroundStyle(FairyTheme.inkMuted)
                .multilineTextAlignment(.center)
                .lineLimit(2)
                .frame(maxWidth: 320)
        }
        .padding(.horizontal, 24)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .center)
        .allowsHitTesting(false)
        .fairyNativeAccentGuard()
    }
}

/// UI&UX V2.2 top centered `34pt` floating Bot capsule (`y = 9pt`, `centerY = 26.0pt`):
/// - macOS 26+: native `NSGlassEffectView(cornerRadius: 17)` (macOS 27 `effectIsInteractive = true`),
///   zero opaque `0.84-0.86` backing plate, zero hard border, spring press micro-scale `0.97`
/// - macOS 14/15: `NSVisualEffectView(.hudWindow)` + soft ambient shadow
/// - Reduce Transparency: high-contrast pure neutral solid `surfaceElevatedNS`
/// - Houses `22pt` static 3D avatar (`.topCapsule`) + `13.5pt Semibold` name (zero subtitle); click toggles Inspector.
@MainActor
internal final class FloatingBotCapsuleView: NSView {
    var onTapped: (() -> Void)?

    private let solidSurfaceView = NSView()
    private let effectView = NSVisualEffectView()
    private var glassEffectView: NSView?
    private let contentHost = NSHostingView(rootView: CapsulePillContent(bot: nil, fallbackTitle: "Fairy", isHovered: false))
    private var cachedWidth: CGFloat = 144
    private var currentBot: BotDTO?
    private var currentFallbackTitle: String = "Fairy"
    private var isHovered: Bool = false
    private var hoverTrackingArea: NSTrackingArea?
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

        contentHost.safeAreaRegions = []
        contentHost.autoresizingMask = [.width, .height]
        solidSurfaceView.addSubview(contentHost)

        if #available(macOS 26.0, *) {
            let glass = NSGlassEffectView()
            glass.cornerRadius = 17
            glass.style = .regular
            if #available(macOS 27.0, *) {
                glass.effectIsInteractive = true
            }
            glass.autoresizingMask = [.width, .height]
            solidSurfaceView.addSubview(glass)
            self.glassEffectView = glass
        }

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
        glassEffectView?.frame = solidSurfaceView.bounds
        if let glass = glassEffectView, !glass.isHidden {
            contentHost.frame = glass.bounds
        } else {
            contentHost.frame = solidSurfaceView.bounds
        }
    }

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
        isHovered = true
        contentHost.rootView = CapsulePillContent(bot: currentBot, fallbackTitle: currentFallbackTitle, isHovered: true)
        applyChrome()
    }

    override func mouseExited(with event: NSEvent) {
        super.mouseExited(with: event)
        isHovered = false
        contentHost.rootView = CapsulePillContent(bot: currentBot, fallbackTitle: currentFallbackTitle, isHovered: false)
        applyChrome()
    }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        applyChrome()
    }

    override func viewDidHide() {
        super.viewDidHide()
        if isHovered {
            isHovered = false
            contentHost.rootView = CapsulePillContent(bot: currentBot, fallbackTitle: currentFallbackTitle, isHovered: false)
            applyChrome()
        }
    }

    override func mouseDown(with event: NSEvent) {
        animatePressScale(pressed: true)
        guard let window else {
            animatePressScale(pressed: false)
            onTapped?()
            return
        }
        // Track until mouseUp so press micro-scale springs back naturally.
        var inside = true
        while let next = window.nextEvent(matching: [.leftMouseDragged, .leftMouseUp]) {
            let local = convert(next.locationInWindow, from: nil)
            inside = bounds.contains(local)
            if next.type == .leftMouseUp {
                break
            }
        }
        animatePressScale(pressed: false)
        if !inside, isHovered {
            isHovered = false
            contentHost.rootView = CapsulePillContent(bot: currentBot, fallbackTitle: currentFallbackTitle, isHovered: false)
            applyChrome()
        }
        if inside {
            onTapped?()
        }
    }

    private func animatePressScale(pressed: Bool) {
        guard !FairyAccessibility.shouldReduceMotion, let layer else { return }
        let anchorBounds = bounds
        let target: CATransform3D
        if pressed {
            var t = CATransform3DIdentity
            t = CATransform3DTranslate(t, anchorBounds.midX, anchorBounds.midY, 0)
            t = CATransform3DScale(t, 0.97, 0.97, 1.0)
            t = CATransform3DTranslate(t, -anchorBounds.midX, -anchorBounds.midY, 0)
            target = t
        } else {
            target = CATransform3DIdentity
        }
        let anim = CASpringAnimation(keyPath: "transform")
        anim.fromValue = layer.presentation()?.transform ?? layer.transform
        anim.toValue = target
        anim.damping = 18
        anim.stiffness = 380
        anim.duration = pressed ? 0.12 : 0.22
        layer.transform = target
        layer.add(anim, forKey: "pressScale")
    }

    static func resolvedCapsuleWidth(
        title: String,
        hasBotAvatar: Bool,
        fittingWidth: CGFloat = 0
    ) -> CGFloat {
        let attrs: [NSAttributedString.Key: Any] = [.font: NSFont.systemFont(ofSize: 13.5, weight: .semibold)]
        let measuredTextW = ceil((title as NSString).boundingRect(
            with: NSSize(width: 400, height: 34),
            options: [.usesLineFragmentOrigin, .usesFontLeading],
            attributes: attrs
        ).width)
        let avatarAllowance: CGFloat = hasBotAvatar ? (BotAvatarMacSlot.topCapsule.dipSize + 8) : 0
        let horizontalPadding: CGFloat = 24
        // Covers 8pt HStack spacing + chevron.right (~8pt) + subpixel/glyph overhang safety margin.
        let chevronAllowance: CGFloat = 24
        let analyticWidth = ceil(avatarAllowance + measuredTextW + horizontalPadding + chevronAllowance)
        let safeFitting = fittingWidth.isFinite ? ceil(fittingWidth) : 0
        return min(320, max(118, max(analyticWidth, safeFitting)))
    }

    func configure(bot: BotDTO?, fallbackTitle: String) {
        currentBot = bot
        currentFallbackTitle = fallbackTitle
        contentHost.rootView = CapsulePillContent(bot: bot, fallbackTitle: fallbackTitle, isHovered: isHovered)
        contentHost.layoutSubtreeIfNeeded()
        let title = bot?.name ?? fallbackTitle
        cachedWidth = Self.resolvedCapsuleWidth(
            title: title,
            hasBotAvatar: bot != nil,
            fittingWidth: contentHost.fittingSize.width
        )
        applyChrome()
    }

    private func applyChrome() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            let reduceTrans = FairyAccessibility.shouldReduceTransparency
            let isDark = FairyTheme.isDarkAppearance(effectiveAppearance)

            if #available(macOS 26.0, *), !reduceTrans, let glass = glassEffectView as? NSGlassEffectView {
                effectView.isHidden = true
                effectView.state = .inactive
                glass.isHidden = false
                glass.cornerRadius = 17
                glass.tintColor = nil
                if glass.contentView !== contentHost {
                    contentHost.removeFromSuperview()
                    glass.contentView = contentHost
                }
                solidSurfaceView.layer?.backgroundColor = NSColor.clear.cgColor
                solidSurfaceView.layer?.borderWidth = 0
                solidSurfaceView.layer?.borderColor = nil
                self.shadow = nil
            } else {
                if #available(macOS 26.0, *), let glass = glassEffectView as? NSGlassEffectView {
                    if glass.contentView === contentHost {
                        glass.contentView = nil
                    }
                    glass.isHidden = true
                }
                if contentHost.superview !== solidSurfaceView {
                    solidSurfaceView.addSubview(contentHost)
                }
                effectView.isHidden = reduceTrans
                effectView.state = reduceTrans ? .inactive : .active
                solidSurfaceView.layer?.backgroundColor = (
                    reduceTrans
                        ? (isHovered ? FairyTheme.modalWellNS : FairyTheme.surfaceElevatedNS)
                        : (isHovered ? FairyTheme.inkFillHoverNS : NSColor.clear)
                ).cgColor
                solidSurfaceView.layer?.borderWidth = 0
                solidSurfaceView.layer?.borderColor = nil

                let shadow = NSShadow()
                shadow.shadowColor = NSColor.black.withAlphaComponent(isDark ? 0.24 : 0.08)
                shadow.shadowBlurRadius = isDark ? 12 : 10
                shadow.shadowOffset = NSSize(width: 0, height: -2)
                self.shadow = shadow
            }
            needsLayout = true
        }
    }
}

private struct CapsulePillContent: View {
    let bot: BotDTO?
    let fallbackTitle: String
    let isHovered: Bool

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

            Image(systemName: "chevron.right")
                .font(.system(size: 9.5, weight: .semibold))
                .foregroundStyle(isHovered ? FairyTheme.inkSecondary : FairyTheme.inkMuted.opacity(0.65))
        }
        .padding(.horizontal, 12)
        .frame(height: 34, alignment: .center)
        .ignoresSafeArea()
        .fairyNativeAccentGuard()
    }
}

/// Interactive AppKit circular button with hover & press callbacks for `ScrollToBottomFloatingButton`.
@MainActor
private final class FloatingScrollIconButton: NSButton {
    var onHoverChanged: ((Bool) -> Void)?
    var onPressedChanged: ((Bool) -> Void)?
    private var trackingArea: NSTrackingArea?

    override func updateTrackingAreas() {
        super.updateTrackingAreas()
        if let existing = trackingArea {
            removeTrackingArea(existing)
        }
        let area = NSTrackingArea(
            rect: bounds,
            options: [.mouseEnteredAndExited, .activeInKeyWindow, .inVisibleRect],
            owner: self,
            userInfo: nil
        )
        addTrackingArea(area)
        trackingArea = area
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
        super.mouseDown(with: event)
        onPressedChanged?(false)
        if let window {
            let local = convert(window.mouseLocationOutsideOfEventStream, from: nil)
            if !bounds.contains(local) {
                onHoverChanged?(false)
            }
        }
    }
}

/// Floating `36x36pt` circular scroll-to-bottom button with optional unread badge.
/// Upgrades to `NSGlassEffectView(cornerRadius: 18)` on macOS 26+ (removing opaque backing)
/// and animates visibility with `0.18s` spring (`scale 0.86 -> 1.0 + alpha 0 -> 1`).
@MainActor
private final class ScrollToBottomFloatingButton: NSView {
    var onTapped: (() -> Void)?

    private let effectView = NSVisualEffectView()
    private let solidBackdropView = NSView()
    private var glassEffectView: NSView?
    private let button = FloatingScrollIconButton()
    private let badgeLabel = NSTextField(labelWithString: "")
    private var targetVisible: Bool = false
    private var isHovered: Bool = false
    private var isPressedState: Bool = false
    private var visibilityGeneration: UInt64 = 0
    private nonisolated(unsafe) var accessibilityObserver: NSObjectProtocol?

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

        solidBackdropView.wantsLayer = true
        solidBackdropView.layer?.cornerRadius = 18
        solidBackdropView.layer?.masksToBounds = true
        solidBackdropView.frame = NSRect(x: 0, y: 0, width: 36, height: 36)
        addSubview(solidBackdropView)

        if #available(macOS 26.0, *) {
            let glass = NSGlassEffectView(frame: NSRect(x: 0, y: 0, width: 36, height: 36))
            glass.cornerRadius = 18
            glass.style = .regular
            if #available(macOS 27.0, *) {
                glass.effectIsInteractive = true
            }
            addSubview(glass)
            self.glassEffectView = glass
        }

        let symbolConfig = NSImage.SymbolConfiguration(pointSize: 13.5, weight: .semibold)
        button.isBordered = false
        button.wantsLayer = true
        button.layer?.cornerRadius = 18
        button.layer?.borderWidth = 0
        button.layer?.borderColor = nil
        button.imagePosition = .imageOnly
        (button.cell as? NSButtonCell)?.highlightsBy = []
        button.image = NSImage(systemSymbolName: "chevron.down", accessibilityDescription: nil)?
            .withSymbolConfiguration(symbolConfig)
        button.contentTintColor = FairyTheme.inkSecondaryNS
        button.target = self
        button.action = #selector(handleClick)
        button.frame = NSRect(x: 0, y: 0, width: 36, height: 36)
        button.onHoverChanged = { [weak self] hovered in
            self?.isHovered = hovered
            self?.applyColors()
        }
        button.onPressedChanged = { [weak self] pressed in
            guard let self else { return }
            self.isPressedState = pressed
            self.applyColors()
            if !FairyAccessibility.shouldReduceMotion, let layer = self.layer {
                layer.transform = pressed ? self.centeredScaleTransform(0.95) : CATransform3DIdentity
            }
        }
        addSubview(button)

        badgeLabel.isHidden = true
        badgeLabel.wantsLayer = true
        badgeLabel.layer?.cornerRadius = 9
        badgeLabel.layer?.masksToBounds = true
        badgeLabel.layer?.borderWidth = 1.5
        badgeLabel.alignment = .center
        badgeLabel.font = NSFont.monospacedDigitSystemFont(ofSize: 10, weight: .semibold)
        addSubview(badgeLabel)

        accessibilityObserver = NSWorkspace.shared.notificationCenter.addObserver(
            forName: NSWorkspace.accessibilityDisplayOptionsDidChangeNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor [weak self] in
                self?.applyColors()
            }
        }

        applyColors()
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

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        applyColors()
    }

    func setFloatingVisible(_ visible: Bool) {
        guard visible != targetVisible || (visible && isHidden) || (!visible && !isHidden) else {
            return
        }
        targetVisible = visible
        visibilityGeneration &+= 1
        let gen = visibilityGeneration
        let shouldAnimate = !FairyAccessibility.shouldReduceMotion && window != nil

        if visible {
            isHidden = false
            if shouldAnimate, let layer {
                let scaleDown = centeredScaleTransform(0.86)
                layer.removeAllAnimations()
                alphaValue = 0
                layer.transform = scaleDown
                let spring = CASpringAnimation(keyPath: "transform")
                spring.fromValue = scaleDown
                spring.toValue = CATransform3DIdentity
                spring.damping = 18
                spring.stiffness = 340
                spring.duration = 0.18
                layer.transform = CATransform3DIdentity
                layer.add(spring, forKey: "floatingEntranceScale")
                NSAnimationContext.runAnimationGroup { ctx in
                    ctx.duration = 0.18
                    ctx.timingFunction = CAMediaTimingFunction(name: .easeOut)
                    animator().alphaValue = 1
                }
            } else {
                layer?.transform = CATransform3DIdentity
                alphaValue = 1
            }
        } else {
            if isHovered || isPressedState {
                isHovered = false
                isPressedState = false
                applyColors()
            }
            if shouldAnimate, let layer {
                let scaleDown = centeredScaleTransform(0.86)
                let spring = CABasicAnimation(keyPath: "transform")
                spring.fromValue = layer.presentation()?.transform ?? layer.transform
                spring.toValue = scaleDown
                spring.duration = 0.16
                spring.timingFunction = CAMediaTimingFunction(name: .easeIn)
                layer.transform = scaleDown
                layer.add(spring, forKey: "floatingExitScale")
                NSAnimationContext.runAnimationGroup { ctx in
                    ctx.duration = 0.16
                    ctx.timingFunction = CAMediaTimingFunction(name: .easeIn)
                    animator().alphaValue = 0
                } completionHandler: { [weak self] in
                    Task { @MainActor [weak self] in
                        guard let self, self.visibilityGeneration == gen, !self.targetVisible else { return }
                        self.isHidden = true
                        self.layer?.transform = CATransform3DIdentity
                        self.alphaValue = 1
                    }
                }
            } else {
                layer?.transform = CATransform3DIdentity
                alphaValue = 1
                isHidden = true
            }
        }
    }

    private func centeredScaleTransform(_ scale: CGFloat) -> CATransform3D {
        let midX = bounds.width > 0 ? bounds.midX : 18
        let midY = bounds.height > 0 ? bounds.midY : 18
        var t = CATransform3DIdentity
        t = CATransform3DTranslate(t, midX, midY, 0)
        t = CATransform3DScale(t, scale, scale, 1.0)
        t = CATransform3DTranslate(t, -midX, -midY, 0)
        return t
    }

    func setUnreadCount(_ count: Int) {
        if count <= 0 {
            badgeLabel.isHidden = true
            return
        }
        badgeLabel.isHidden = false
        badgeLabel.stringValue = count > 99 ? "99+" : "\(count)"
        badgeLabel.sizeToFit()
        let w = max(18, ceil(badgeLabel.frame.width) + 10)
        badgeLabel.frame = NSRect(x: 36 - w + 4, y: 22, width: w, height: 18)
    }

    private func applyColors() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            let reduceTrans = FairyAccessibility.shouldReduceTransparency
            let isDark = FairyTheme.isDarkAppearance(effectiveAppearance)

            button.contentTintColor = (isHovered || isPressedState) ? FairyTheme.inkPrimaryNS : FairyTheme.inkSecondaryNS
            badgeLabel.layer?.backgroundColor = FairyTheme.accentPrimaryNS.cgColor
            badgeLabel.layer?.borderColor = FairyTheme.surfaceCanvasNS.cgColor
            badgeLabel.textColor = FairyTheme.accentTextNS

            if #available(macOS 26.0, *), !reduceTrans, let glass = glassEffectView as? NSGlassEffectView {
                effectView.isHidden = true
                effectView.state = .inactive
                solidBackdropView.isHidden = true
                glass.isHidden = false
                glass.cornerRadius = 18
                glass.tintColor = nil
                if glass.contentView !== button {
                    button.removeFromSuperview()
                    button.frame = glass.bounds
                    glass.contentView = button
                }
                button.layer?.backgroundColor = (
                    isPressedState
                        ? FairyTheme.inkFillPressedNS
                        : (isHovered ? FairyTheme.inkFillHoverNS : NSColor.clear)
                ).cgColor
                button.layer?.borderWidth = 0
                button.layer?.borderColor = nil
                self.shadow = nil
            } else {
                if #available(macOS 26.0, *), let glass = glassEffectView as? NSGlassEffectView {
                    if glass.contentView === button {
                        glass.contentView = nil
                    }
                    glass.isHidden = true
                }
                if button.superview !== self {
                    button.frame = NSRect(x: 0, y: 0, width: 36, height: 36)
                    addSubview(button, positioned: .below, relativeTo: badgeLabel)
                }
                effectView.isHidden = reduceTrans
                effectView.state = reduceTrans ? .inactive : .active
                // Keep an opaque solid backing circle underneath so hover/press state overlays never turn transparent.
                solidBackdropView.isHidden = !reduceTrans
                solidBackdropView.layer?.backgroundColor = FairyTheme.surfaceElevatedNS.cgColor
                solidBackdropView.layer?.borderWidth = FairyTheme.hairlineWidth
                solidBackdropView.layer?.borderColor = FairyTheme.hairlineDefaultNS.cgColor
                button.layer?.backgroundColor = (
                    isPressedState
                        ? FairyTheme.inkFillPressedNS
                        : (isHovered ? FairyTheme.inkFillHoverNS : NSColor.clear)
                ).cgColor
                button.layer?.borderWidth = 0
                button.layer?.borderColor = nil

                let shadow = NSShadow()
                shadow.shadowColor = NSColor.black.withAlphaComponent(isDark ? 0.24 : 0.10)
                shadow.shadowBlurRadius = 10
                shadow.shadowOffset = NSSize(width: 0, height: -2)
                self.shadow = shadow
            }
        }
    }

    @objc private func handleClick() {
        onTapped?()
    }
}
