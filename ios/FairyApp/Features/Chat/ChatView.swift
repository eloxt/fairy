import FairyCore
import PhotosUI
import SwiftUI

/// Full-screen direct-chat conversation screen (`fairy-ios-ui-spec-v2-0.md`).
/// - Top fade mask (`safeAreaTop + 84pt`, `allowsHitTesting(false)`) with floating 3-column controls:
///   left `=` drawer trigger (with unread dot for other bots), center `50×50pt` 3D Hero + `-8pt` overlapped
///   `BotName` capsule, right conditional `I-3` online desktop switcher + fixed `42×42pt` in-chat find `🔍`.
/// - Centered back-to-bottom `⌄` button (`36×36pt`, `12pt` above floating composer capsule).
/// - All external sheets (`BotDetailSheet`, etc.) are delegated to `DrawerRootView` (`PM-726`).
public struct ChatView: View {
    @ObservedObject public var session: AppSessionController
    public let botID: String
    public let safeAreaTop: CGFloat
    public let safeAreaBottom: CGFloat
    public let onOpenDrawer: () -> Void
    public let onOpenBotDetail: (String) -> Void

    @Environment(\.scenePhase) private var scenePhase
    @Environment(\.colorScheme) private var colorScheme
    @StateObject private var draftStore = QuestionDraftStore()
    @StateObject private var scrollController = ChatScrollController()
    @StateObject private var holdToTalk = HoldToTalkController()
    @StateObject private var attachmentUploader: AttachmentUploader

    private enum ActiveChatSheet: Identifiable, Equatable {
        case cameraPicker
        case documentPicker
        case browserHandoffQR(BrowserHandoffDTO)

        var id: String {
            switch self {
            case .cameraPicker: return "cameraPicker"
            case .documentPicker: return "documentPicker"
            case .browserHandoffQR(let handoff): return "browserHandoffQR:\(handoff.id)"
            }
        }
    }

    @State private var isVoiceMode = false
    @State private var quotePreview: QuoteReplyPreviewDTO?
    @State private var showPhotosPicker = false
    @State private var selectedPhotoItems: [PhotosPickerItem] = []
    @State private var activeSheet: ActiveChatSheet?
    @State private var isAwayFromBottom = false
    @State private var unseenWhileAway = 0
    @State private var toastNotice: String?

    // In-chat find bar state
    @State private var isFindBarOpen = false
    @State private var findQuery = ""
    @State private var findMatchMessageIDs: [String] = []
    @State private var findCurrentIndex = 0
    @FocusState private var isFindFieldFocused: Bool

    public init(
        session: AppSessionController,
        botID: String,
        safeAreaTop: CGFloat = 0,
        safeAreaBottom: CGFloat = 0,
        onOpenDrawer: @escaping () -> Void = {},
        onOpenBotDetail: @escaping (String) -> Void = { _ in }
    ) {
        self.session = session
        self.botID = botID
        self.safeAreaTop = safeAreaTop
        self.safeAreaBottom = safeAreaBottom
        self.onOpenDrawer = onOpenDrawer
        self.onOpenBotDetail = onOpenBotDetail
        _attachmentUploader = StateObject(wrappedValue: AttachmentUploader(botID: botID, session: session))
    }

    private var localeCode: String {
        session.resolvedBundleCode
    }

    private var bot: BotDTO {
        session.bots.first(where: { $0.id == botID })
            ?? BotDTO(id: botID, userID: session.currentUser?.id ?? "", name: "Fairy")
    }

    private var draftTextBinding: Binding<String> {
        Binding(
            get: { session.draftsByBotID[botID] ?? "" },
            set: { session.draftsByBotID[botID] = $0 }
        )
    }

    private var draftText: String {
        get { session.draftsByBotID[botID] ?? "" }
    }

    private func setDraftText(_ newValue: String) {
        session.draftsByBotID[botID] = newValue
    }

    private var ledger: ThreadLedger {
        session.ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
    }

    private var keyedMessages: [KeyedMessage] {
        ledger.keyedMessages
    }

    private var moodSignals: BotAvatarMoodSignals {
        session.moodSignalsByBotID[botID] ?? BotAvatarMoodSignals()
    }

    private var isRunning: Bool {
        ledger.activeRunID != nil
    }

    private var otherUnreadCount: Int64 {
        session.otherBotsUnreadCount(excluding: botID)
    }

    private var desktopBadgeState: DesktopHeaderBadgeState {
        session.desktopRouting.headerBadgeState(onlineDevices: session.onlineDesktopDevices)
    }

    private var floatingChromeFill: Color {
        colorScheme == .dark
            ? Color(red: 38.0 / 255.0, green: 38.0 / 255.0, blue: 42.0 / 255.0).opacity(0.86)
            : Color.white.opacity(0.86)
    }

    private var heroPillFill: Color {
        colorScheme == .dark
            ? Color(red: 38.0 / 255.0, green: 38.0 / 255.0, blue: 42.0 / 255.0).opacity(0.84)
            : Color.white.opacity(0.80)
    }

    private var backToBottomFill: Color {
        colorScheme == .dark
            ? Color(red: 0x2C / 255.0, green: 0x2C / 255.0, blue: 0x2E / 255.0).opacity(0.95)
            : Color.white.opacity(0.95)
    }

    /// Computes the bottom `contentInset` applied to `BottomAnchoredChatList`.
    /// When `usesBottomSafeAreaInset` is `true`, SwiftUI's `.safeAreaInset(edge: .bottom, spacing: 0)`
    /// already shrinks `UICollectionView.frame` above the floating `ComposerBarView` (including
    /// quote/attachment strips and `safeAreaBottom`), so only a lightweight `12pt` breathing margin
    /// is applied — never duplicating composer height or `safeAreaBottom` (`R3-P1-2`).
    public nonisolated static func listBottomContentInset(
        usesBottomSafeAreaInset: Bool = true,
        hasQuotePreview: Bool = false,
        hasAttachments: Bool = false,
        safeAreaBottom: CGFloat = 0
    ) -> CGFloat {
        if usesBottomSafeAreaInset {
            return 12
        }
        return (hasQuotePreview ? 42 : 0) + (hasAttachments ? 72 : 0) + 92 + safeAreaBottom
    }

    /// Computes bottom padding for `emptyConversationHero`.
    /// Inside `.safeAreaInset(edge: .bottom, spacing: 0)`, the hero container is already inset above
    /// the composer and bottom safe area, so only a lightweight `12pt` breathing margin is applied.
    public nonisolated static func emptyHeroBottomPadding(
        usesBottomSafeAreaInset: Bool = true,
        safeAreaBottom: CGFloat = 0
    ) -> CGFloat {
        usesBottomSafeAreaInset ? 12 : (84 + safeAreaBottom)
    }

    public var body: some View {
        GeometryReader { geo in
            let resolvedTop = safeAreaTop > 0 ? safeAreaTop : geo.safeAreaInsets.top
            let headerTopInset = resolvedTop + 88
                + (isFindBarOpen ? 48 : 0)
                + (session.connectionBanner != .hidden ? 28 : 0)

            ZStack(alignment: .top) {
                MonochromeTokens.surfaceCanvas

                if keyedMessages.isEmpty && !isRunning {
                    emptyConversationHero
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                        .padding(.top, resolvedTop + 84)
                        .padding(
                            .bottom,
                            Self.emptyHeroBottomPadding(
                                usesBottomSafeAreaInset: true,
                                safeAreaBottom: safeAreaBottom
                            )
                        )
                } else {
                    BottomAnchoredChatList(
                        bot: bot,
                        messages: keyedMessages,
                        activeStatusText: ledger.activeStatusText,
                        isRunning: isRunning,
                        moodSignals: moodSignals,
                        hasMoreBefore: ledger.hasMoreBefore,
                        draftStore: draftStore,
                        scrollController: scrollController,
                        apiClient: session.apiClient,
                        bottomInset: Self.listBottomContentInset(
                            usesBottomSafeAreaInset: true,
                            hasQuotePreview: quotePreview != nil,
                            hasAttachments: !attachmentUploader.items.isEmpty,
                            safeAreaBottom: safeAreaBottom
                        ),
                        topInset: headerTopInset,
                        onLoadOlder: {
                            await session.loadOlderMessages(for: botID)
                        },
                        onQuoteReply: { msg in
                            let clean = FairyStatusParser.parse(msg.content).displayContent
                            let snippet = String(clean.prefix(120))
                            quotePreview = QuoteReplyPreviewDTO(
                                messageID: msg.id,
                                seq: msg.seq,
                                role: msg.role,
                                snippet: snippet,
                                createdAt: msg.createdAt
                            )
                        },
                        onRetryFailed: { failedMsg in
                            guard let cid = failedMsg.clientMsgID else { return }
                            Task {
                                _ = await session.sendMessage(
                                    botID: botID,
                                    text: failedMsg.content,
                                    attachments: failedMsg.attachments ?? [],
                                    replyTo: failedMsg.replyToPreview,
                                    existingClientMsgID: cid
                                )
                            }
                        },
                        onDecideApproval: { approvalID, approve, remember in
                            await session.decideApproval(
                                botID: botID,
                                approvalID: approvalID,
                                approve: approve,
                                rememberForTurn: remember
                            )
                        },
                        onDecideBrowserHandoff: { handoffID, resume in
                            await session.decideBrowserHandoff(
                                botID: botID,
                                handoffID: handoffID,
                                resume: resume
                            )
                        },
                        onOpenBrowserHandoffQR: { handoff in
                            guard handoff.status == .waitingHuman, activeSheet == nil else { return }
                            activeSheet = .browserHandoffQR(handoff)
                        },
                        onSubmitQuestion: { questionID, answers in
                            await session.submitQuestionAnswers(
                                botID: botID,
                                questionID: questionID,
                                answers: answers
                            )
                        },
                        onSummaryAction: { action in
                            if action.type == "copy" {
                                UIPasteboard.general.string = action.payload
                                showTemporaryNotice(FairyL10n.string("chat.toast.copied_clipboard", locale: localeCode))
                            } else if action.type == "prompt" {
                                setDraftText(action.payload)
                            }
                        },
                        onOpenImageLightbox: { images, index in
                            ImageLightboxPresenter.present(
                                attachments: images,
                                initialIndex: index,
                                apiClient: session.apiClient
                            )
                        },
                        onAwayFromBottomChanged: { away, unseen in
                            withAnimation(.spring(response: 0.24, dampingFraction: 0.86)) {
                                isAwayFromBottom = away
                                unseenWhileAway = unseen
                            }
                        }
                    )
                    .ignoresSafeArea(edges: .top)
                }

                // Top fade mask (`safeAreaTop + 84pt`, strictly `allowsHitTesting(false)`)
                LinearGradient(
                    stops: [
                        .init(color: MonochromeTokens.surfaceCanvas.opacity(0.96), location: 0.0),
                        .init(color: MonochromeTokens.surfaceCanvas.opacity(0.88), location: 0.54),
                        .init(color: MonochromeTokens.surfaceCanvas.opacity(0.48), location: 0.78),
                        .init(color: MonochromeTokens.surfaceCanvas.opacity(0.0), location: 1.0),
                    ],
                    startPoint: .top,
                    endPoint: .bottom
                )
                .frame(height: resolvedTop + 84)
                .frame(maxWidth: .infinity)
                .allowsHitTesting(false)

                // Floating 3-column header + optional find bar + sync banner + toast
                VStack(spacing: 6) {
                    floatingTopHeader(paneWidth: geo.size.width)
                        .padding(.top, resolvedTop + 6)

                    if isFindBarOpen {
                        inChatFindBar
                            .padding(.horizontal, 14)
                            .transition(.opacity.combined(with: .move(edge: .top)))
                    }

                    if session.connectionBanner != .hidden {
                        connectionBannerView
                    }

                    if let activeToast = toastNotice ?? holdToTalk.toastMessage ?? attachmentUploader.validationError {
                        Text(activeToast)
                            .font(.system(size: 12.5, weight: .medium))
                            .foregroundStyle(MonochromeTokens.accentText)
                            .padding(.horizontal, 12)
                            .padding(.vertical, 6)
                            .background(MonochromeTokens.accentPrimary, in: Capsule())
                            .transition(.opacity.combined(with: .move(edge: .top)))
                    }
                }
            }
            .ignoresSafeArea(edges: .top)
            .background(
                HoldToTalkOverlayWindowHost(controller: holdToTalk)
                    .frame(width: 0, height: 0)
                    .allowsHitTesting(false)
            )
            .safeAreaInset(edge: .bottom, spacing: 0) {
                VStack(spacing: 12) {
                    if isAwayFromBottom {
                        backToBottomButton
                            .transition(.scale(scale: 0.85).combined(with: .opacity))
                    }

                    ComposerBarView(
                        text: draftTextBinding,
                        isVoiceMode: $isVoiceMode,
                        holdToTalk: holdToTalk,
                        attachmentUploader: attachmentUploader,
                        botName: bot.name,
                        localeCode: localeCode,
                        replyPreview: quotePreview,
                        isRunning: isRunning,
                        onClearReply: { quotePreview = nil },
                        onSend: handleSend,
                        onStop: {
                            Task { await session.stopActiveRun(for: botID) }
                        },
                        onSelectAttachmentSource: handleAttachmentSource
                    )
                }
                .padding(.bottom, safeAreaBottom)
                .animation(.spring(response: 0.24, dampingFraction: 0.86), value: isAwayFromBottom)
            }
        }
        .background(MonochromeTokens.surfaceCanvas)
        .photosPicker(
            isPresented: $showPhotosPicker,
            selection: $selectedPhotoItems,
            maxSelectionCount: max(1, attachmentUploader.remainingSlots),
            matching: .images
        )
        .onChange(of: selectedPhotoItems) { _, newItems in
            guard !newItems.isEmpty else { return }
            let picked = newItems
            selectedPhotoItems = []
            Task {
                await attachmentUploader.stagePhotoPickerItems(picked)
            }
        }
        .sheet(item: $activeSheet) { sheet in
            switch sheet {
            case .cameraPicker:
                CameraPickerSheet(
                    onCaptureFile: { stagedURL in
                        activeSheet = nil
                        attachmentUploader.stageCameraFile(url: stagedURL)
                    },
                    onCancel: {
                        activeSheet = nil
                    }
                )
                .ignoresSafeArea()
            case .documentPicker:
                DocumentPickerSheet(
                    allowsMultipleSelection: attachmentUploader.remainingSlots > 1,
                    onPickDocuments: { urls in
                        activeSheet = nil
                        attachmentUploader.stageDocumentURLs(urls)
                    },
                    onCancel: {
                        activeSheet = nil
                    }
                )
                .ignoresSafeArea()
            case .browserHandoffQR(let handoff):
                let liveStatus = liveHandoffStatus(for: handoff.id) ?? handoff.status
                BrowserHandoffQRPreviewSheet(
                    handoff: handoff,
                    currentStatus: liveStatus,
                    apiClient: session.apiClient,
                    onDismiss: {
                        if case .browserHandoffQR = activeSheet {
                            activeSheet = nil
                        }
                    }
                )
            }
        }
        .alert(
            FairyL10n.string("chat.permission.alert_title", locale: localeCode),
            isPresented: Binding(
                get: { holdToTalk.permissionDeniedMessage != nil || attachmentUploader.cameraPermissionDenied },
                set: { shown in
                    if !shown {
                        holdToTalk.permissionDeniedMessage = nil
                        attachmentUploader.cameraPermissionDenied = false
                    }
                }
            )
        ) {
            Button(FairyL10n.string("chat.permission.open_settings", locale: localeCode)) {
                holdToTalk.permissionDeniedMessage = nil
                attachmentUploader.cameraPermissionDenied = false
                VoicePermissionBridge.openAppSettings()
            }
            Button(FairyL10n.string("common.cancel", locale: localeCode), role: .cancel) {
                holdToTalk.permissionDeniedMessage = nil
                attachmentUploader.cameraPermissionDenied = false
            }
        } message: {
            Text(
                holdToTalk.permissionDeniedMessage
                    ?? FairyL10n.string("chat.permission.camera_body", locale: localeCode)
            )
        }
        .onAppear {
            wireHoldToTalkCallbacks()
            consumePendingSharePrefillIfAny()
        }
        .onDisappear {
            Task {
                await holdToTalk.handleSystemInterruption()
            }
            if !showPhotosPicker && activeSheet == nil {
                attachmentUploader.cleanupPendingStagedFiles()
            }
        }
        .onChange(of: scenePhase) { _, newPhase in
            if newPhase != .active, case .browserHandoffQR = activeSheet {
                activeSheet = nil
            }
            if newPhase == .inactive || newPhase == .background {
                Task {
                    await holdToTalk.handleSystemInterruption()
                }
            }
        }
        .onChange(of: session.pendingSharePrefillByBotID[botID]?.id) { _, _ in
            consumePendingSharePrefillIfAny()
        }
        .onChange(of: session.pendingTargetAroundSeq[botID]) { _, newSeq in
            guard let seq = newSeq else { return }
            _ = session.consumePendingTargetSeq(for: botID)
            Task {
                await session.loadInitialMessages(for: botID, aroundSeq: seq)
                scrollController.scrollToMessage(seq: seq)
            }
        }
        .onChange(of: session.targetScrollRequestToken) { _, _ in
            if let seq = session.consumePendingTargetSeq(for: botID) {
                Task {
                    await session.loadInitialMessages(for: botID, aroundSeq: seq)
                    scrollController.scrollToMessage(seq: seq)
                }
            } else if let messageID = session.pendingTargetMessageIDByBotID.removeValue(forKey: botID) {
                scrollController.scrollToMessage(id: messageID)
            }
        }
        .onChange(of: session.pendingTargetMessageIDByBotID[botID]) { _, newMessageID in
            if let messageID = newMessageID {
                session.pendingTargetMessageIDByBotID.removeValue(forKey: botID)
                scrollController.scrollToMessage(id: messageID)
            }
        }
        .onChange(of: findQuery) { _, newValue in
            recomputeFindMatches(query: newValue)
        }
        .task(id: botID) {
            wireHoldToTalkCallbacks()
            consumePendingSharePrefillIfAny()
            let targetSeq = session.consumePendingTargetSeq(for: botID)
            let targetMessageID = session.pendingTargetMessageIDByBotID.removeValue(forKey: botID)
            await session.loadInitialMessages(for: botID, aroundSeq: targetSeq)
            if let targetSeq {
                scrollController.scrollToMessage(seq: targetSeq)
            } else if let targetMessageID {
                scrollController.scrollToMessage(id: targetMessageID)
            }
        }
    }

    // MARK: - Floating 3-Column Header (`=`, Hero Avatar + Pill, Desktop + Find `🔍`)

    private func floatingTopHeader(paneWidth: CGFloat) -> some View {
        let isCompact = ChatTopBarLayoutBudget.isCompactWidth(paneWidth)
        let maxPillWidth = min(184.0, max(56.0, paneWidth - 156.0))

        return ZStack(alignment: .top) {
            HStack(alignment: .center, spacing: 8) {
                drawerToggleButton
                Spacer(minLength: 0)
                HStack(spacing: 8) {
                    if !session.onlineDesktopDevices.isEmpty {
                        desktopRoutingMenu(isCompact: isCompact)
                    }
                    inChatFindButton
                }
            }
            .padding(.horizontal, 14)

            // Center Hero: 50×50pt frameless 3D BotAvatarView + -8pt overlapped BotName capsule
            Button {
                FairyHaptics.selection()
                onOpenBotDetail(botID)
            } label: {
                VStack(spacing: -8) {
                    BotAvatarView(
                        bot: bot,
                        size: 50,
                        canvasSize: 58,
                        slot: .shimmerTail,
                        restPose: .center,
                        signals: moodSignals
                    )

                    Text(bot.name)
                        .font(.system(size: 13, weight: .semibold))
                        .tracking(-0.1)
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                        .lineLimit(1)
                        .truncationMode(.tail)
                        .padding(.horizontal, 11)
                        .frame(minWidth: 56, maxWidth: maxPillWidth)
                        .frame(height: 24)
                        .background(.ultraThinMaterial, in: Capsule())
                        .background(heroPillFill, in: Capsule())
                        .overlay(
                            Capsule().stroke(MonochromeTokens.hairlineDefault, lineWidth: MonochromeTokens.hairlineWidth)
                        )
                        .shadow(color: Color.black.opacity(colorScheme == .dark ? 0.30 : 0.07), radius: 6, x: 0, y: 2)
                }
                .frame(minWidth: 68, minHeight: 66)
                .contentShape(Rectangle())
            }
            .buttonStyle(FairyPressableButtonStyle())
            .accessibilityLabel(
                FairyL10n.string("chat.view_bot_detail", locale: localeCode, args: ["name": bot.name])
            )
        }
    }

    private var drawerToggleButton: some View {
        Button {
            onOpenDrawer()
        } label: {
            ZStack(alignment: .topTrailing) {
                VStack(spacing: 5.5) {
                    Capsule()
                        .fill(MonochromeTokens.inkPrimary)
                        .frame(width: 16, height: 1.8)
                    Capsule()
                        .fill(MonochromeTokens.inkPrimary)
                        .frame(width: 16, height: 1.8)
                }
                .frame(width: 42, height: 42)
                .background(.ultraThinMaterial, in: Circle())
                .background(floatingChromeFill, in: Circle())
                .overlay(
                    Circle().stroke(MonochromeTokens.hairlineDefault, lineWidth: MonochromeTokens.hairlineWidth)
                )
                .shadow(color: Color.black.opacity(colorScheme == .dark ? 0.32 : 0.08), radius: 8, x: 0, y: 2)

                if otherUnreadCount > 0 {
                    Circle()
                        .fill(MonochromeTokens.accentPrimary)
                        .frame(width: 7, height: 7)
                        .overlay(
                            Circle()
                                .stroke(MonochromeTokens.surfaceCanvas, lineWidth: 1.5)
                        )
                        .offset(x: -1, y: 1)
                }
            }
            .frame(width: 44, height: 44)
            .contentShape(Rectangle())
        }
        .buttonStyle(FairyPressableButtonStyle())
        .accessibilityLabel(FairyL10n.string("drawer.open", locale: localeCode))
    }

    private var inChatFindButton: some View {
        Button {
            FairyHaptics.selection()
            withAnimation(MonochromeTokens.interactiveSpring) {
                isFindBarOpen.toggle()
                if isFindBarOpen {
                    DispatchQueue.main.asyncAfter(deadline: .now() + 0.05) {
                        isFindFieldFocused = true
                    }
                } else {
                    clearFindBar()
                }
            }
        } label: {
            Image(systemName: isFindBarOpen ? "xmark" : "magnifyingglass")
                .font(.system(size: 15.5, weight: .medium))
                .foregroundStyle(MonochromeTokens.inkPrimary)
                .frame(width: 42, height: 42)
                .background(.ultraThinMaterial, in: Circle())
                .background(floatingChromeFill, in: Circle())
                .overlay(
                    Circle().stroke(MonochromeTokens.hairlineDefault, lineWidth: MonochromeTokens.hairlineWidth)
                )
                .shadow(color: Color.black.opacity(colorScheme == .dark ? 0.32 : 0.08), radius: 8, x: 0, y: 2)
                .frame(width: 44, height: 44)
                .contentShape(Rectangle())
        }
        .buttonStyle(FairyPressableButtonStyle())
        .accessibilityLabel(
            FairyL10n.string(isFindBarOpen ? "common.close" : "chat.find.open", locale: localeCode)
        )
    }

    // MARK: - In-Chat Find Bar (`38pt r19`)

    private var inChatFindBar: some View {
        HStack(spacing: 8) {
            Image(systemName: "magnifyingglass")
                .font(.system(size: 13.5, weight: .medium))
                .foregroundStyle(MonochromeTokens.inkMuted)

            TextField(
                FairyL10n.string("chat.find.placeholder", locale: localeCode),
                text: $findQuery
            )
            .font(.system(size: 14.5))
            .foregroundStyle(MonochromeTokens.inkPrimary)
            .focused($isFindFieldFocused)
            .submitLabel(.search)
            .onSubmit {
                navigateFindMatch(step: 1)
            }

            if !findQuery.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                let total = findMatchMessageIDs.count
                let current = total == 0 ? 0 : (findCurrentIndex + 1)
                Text("\(current)/\(total)")
                    .font(.system(size: 12, weight: .medium))
                    .monospacedDigit()
                    .foregroundStyle(MonochromeTokens.inkMuted)
                    .fixedSize()

                Button {
                    navigateFindMatch(step: -1)
                } label: {
                    Image(systemName: "chevron.up")
                        .font(.system(size: 12.5, weight: .semibold))
                        .foregroundStyle(total > 0 ? MonochromeTokens.inkPrimary : MonochromeTokens.inkMuted)
                        .frame(width: 26, height: 26)
                }
                .disabled(total == 0)
                .accessibilityLabel(FairyL10n.string("chat.find.prev", locale: localeCode))

                Button {
                    navigateFindMatch(step: 1)
                } label: {
                    Image(systemName: "chevron.down")
                        .font(.system(size: 12.5, weight: .semibold))
                        .foregroundStyle(total > 0 ? MonochromeTokens.inkPrimary : MonochromeTokens.inkMuted)
                        .frame(width: 26, height: 26)
                }
                .disabled(total == 0)
                .accessibilityLabel(FairyL10n.string("chat.find.next", locale: localeCode))
            }

            Button {
                FairyHaptics.selection()
                withAnimation(MonochromeTokens.interactiveSpring) {
                    isFindBarOpen = false
                    clearFindBar()
                }
            } label: {
                Image(systemName: "xmark.circle.fill")
                    .font(.system(size: 15))
                    .foregroundStyle(MonochromeTokens.inkMuted)
                    .frame(width: 26, height: 26)
            }
            .accessibilityLabel(FairyL10n.string("common.close", locale: localeCode))
        }
        .padding(.horizontal, 12)
        .frame(height: 38)
        .background(.ultraThinMaterial, in: RoundedRectangle(cornerRadius: 19, style: .continuous))
        .background(floatingChromeFill, in: RoundedRectangle(cornerRadius: 19, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 19, style: .continuous)
                .stroke(MonochromeTokens.hairlineDefault, lineWidth: MonochromeTokens.hairlineWidth)
        )
        .shadow(color: Color.black.opacity(colorScheme == .dark ? 0.30 : 0.06), radius: 8, x: 0, y: 2)
    }

    private func clearFindBar() {
        findQuery = ""
        findMatchMessageIDs = []
        findCurrentIndex = 0
        isFindFieldFocused = false
    }

    private func recomputeFindMatches(query: String) {
        let trimmed = query.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else {
            findMatchMessageIDs = []
            findCurrentIndex = 0
            return
        }
        let matches = keyedMessages.compactMap { item -> String? in
            let text = FairyStatusParser.parse(item.message.content).displayContent
            return text.localizedCaseInsensitiveContains(trimmed) ? item.message.id : nil
        }
        findMatchMessageIDs = matches
        if !matches.isEmpty {
            findCurrentIndex = matches.count - 1
            scrollController.scrollToMessage(id: matches[findCurrentIndex])
        } else {
            findCurrentIndex = 0
            Task {
                guard let client = session.apiClient,
                      let resp = try? await client.searchMessages(query: trimmed, botID: botID, limit: 20),
                      let first = resp.hits.first else {
                    return
                }
                if findQuery.trimmingCharacters(in: .whitespacesAndNewlines) == trimmed,
                   findMatchMessageIDs.isEmpty {
                    await session.loadInitialMessages(for: botID, aroundSeq: first.message.seq)
                    scrollController.scrollToMessage(seq: first.message.seq)
                }
            }
        }
    }

    private func navigateFindMatch(step: Int) {
        guard !findMatchMessageIDs.isEmpty else { return }
        FairyHaptics.selection()
        let count = findMatchMessageIDs.count
        findCurrentIndex = (findCurrentIndex + step + count) % count
        scrollController.scrollToMessage(id: findMatchMessageIDs[findCurrentIndex])
    }

    // MARK: - Conditional Online Desktop Switcher (`I-3`)

    @ViewBuilder
    private func desktopRoutingMenu(isCompact: Bool) -> some View {
        switch desktopBadgeState {
        case .hidden:
            EmptyView()
        default:
            Menu {
                ForEach(session.onlineDesktopDevices) { device in
                    let isSelected = isDeviceSelected(device)
                    Toggle(
                        isOn: Binding(
                            get: { isSelected },
                            set: { on in
                                if on {
                                    FairyHaptics.selection()
                                    session.desktopRouting.selectDevice(device)
                                }
                            }
                        )
                    ) {
                        Text("\(device.deviceName)\n\(deviceSubtitle(device))")
                    }
                }

                Divider()

                Toggle(
                    isOn: Binding(
                        get: { session.desktopRouting.selection == .cloudOnly },
                        set: { on in
                            if on {
                                FairyHaptics.selection()
                                session.desktopRouting.selectCloudOnly()
                            }
                        }
                    )
                ) {
                    Text(FairyL10n.string("chat.desktop.cloud_only_desc", locale: localeCode))
                }

                if session.onlineDesktopDevices.count == 1 {
                    Toggle(
                        isOn: Binding(
                            get: { session.desktopRouting.selection == .automatic },
                            set: { on in
                                if on {
                                    FairyHaptics.selection()
                                    session.desktopRouting.selectAutomatic()
                                }
                            }
                        )
                    ) {
                        Text(FairyL10n.string("chat.desktop.auto_bridge_desc", locale: localeCode))
                    }
                }
            } label: {
                desktopIndicatorControl(isCompact: isCompact)
            }
            .accessibilityLabel(FairyL10n.string("chat.desktop.select", locale: localeCode))
        }
    }

    private func isDeviceSelected(_ device: ClientDeviceDTO) -> Bool {
        switch desktopBadgeState {
        case .connected(let active, _):
            return active.instanceID == device.instanceID
        default:
            return false
        }
    }

    public static func formattedDeviceSubtitle(for device: ClientDeviceDTO, locale: String) -> String {
        let os = (device.platform ?? "desktop").uppercased()
        let mode = FairyL10n.string(
            device.permissionMode == .allowAll
                ? "chat.desktop.permission.allow_all"
                : "chat.desktop.permission.tiered",
            locale: locale
        )
        if device.capabilities.browserAutomation == true {
            let bMode = device.capabilities.browserMode?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            if bMode != "disabled" {
                let key = (bMode == BrowserModeID.readOnlyFallback)
                    ? "chat.desktop.subtitle.browser_readonly"
                    : "chat.desktop.subtitle.browser"
                let browserLabel = FairyL10n.string(key, locale: locale)
                return "\(os) · \(mode) · \(browserLabel)"
            }
        }
        return "\(os) · \(mode)"
    }

    private func deviceSubtitle(_ device: ClientDeviceDTO) -> String {
        Self.formattedDeviceSubtitle(for: device, locale: localeCode)
    }

    private func liveHandoffStatus(for handoffID: String) -> BrowserHandoffStatus? {
        for km in keyedMessages {
            if let match = km.message.browserHandoffs?.first(where: { $0.id == handoffID }) {
                return match.status
            }
        }
        return nil
    }

    private var desktopIndicatorStyle: (dotColor: Color, iconName: String, title: String) {
        switch desktopBadgeState {
        case .connected(let device, _):
            return (MonochromeTokens.semanticSuccess, "desktopcomputer", device.deviceName)
        case .cloudOnly:
            return (MonochromeTokens.inkMuted, "cloud", FairyL10n.string("chat.desktop.cloud", locale: localeCode))
        case .needsSelection:
            return (MonochromeTokens.semanticWarning, "desktopcomputer", FairyL10n.string("chat.desktop.desktop", locale: localeCode))
        case .selectedOffline:
            return (MonochromeTokens.inkMuted, "desktopcomputer.trianglebadge.exclamationmark", FairyL10n.string("chat.desktop.offline", locale: localeCode))
        case .hidden:
            return (.clear, "desktopcomputer", "")
        }
    }

    /// `I-3` guardrail: `screenW <= 402pt` renders a `34×34pt` icon + `6pt` status dot circle;
    /// `screenW > 402pt` renders a `28pt` capsule with `maxWidth: 84pt` concise text.
    @ViewBuilder
    private func desktopIndicatorControl(isCompact: Bool) -> some View {
        let style = desktopIndicatorStyle

        if isCompact {
            ZStack(alignment: .topTrailing) {
                Image(systemName: style.iconName)
                    .font(.system(size: 13.5, weight: .medium))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                    .frame(width: 34, height: 34)
                    .background(.ultraThinMaterial, in: Circle())
                    .background(floatingChromeFill, in: Circle())
                    .overlay(
                        Circle().stroke(MonochromeTokens.hairlineDefault, lineWidth: MonochromeTokens.hairlineWidth)
                    )

                Circle()
                    .fill(style.dotColor)
                    .frame(width: 6, height: 6)
                    .overlay(
                        Circle().stroke(MonochromeTokens.surfaceCanvas, lineWidth: 1)
                    )
                    .offset(x: -1, y: 1)
            }
        } else {
            HStack(spacing: 5) {
                Circle()
                    .fill(style.dotColor)
                    .frame(width: 6, height: 6)
                Image(systemName: style.iconName)
                    .font(.system(size: 12, weight: .medium))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                Text(style.title)
                    .font(.system(size: 12, weight: .medium))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                    .lineLimit(1)
                    .frame(maxWidth: 84, alignment: .leading)
            }
            .padding(.horizontal, 10)
            .frame(height: 28)
            .background(.ultraThinMaterial, in: Capsule())
            .background(floatingChromeFill, in: Capsule())
            .overlay(
                Capsule().stroke(MonochromeTokens.hairlineDefault, lineWidth: MonochromeTokens.hairlineWidth)
            )
        }
    }

    // MARK: - Reconnect / Sync Banner, Empty Hero & Centered Back-to-Bottom `⌄`

    private var connectionBannerView: some View {
        HStack(spacing: 6) {
            ProgressView()
                .controlSize(.mini)
            Text(
                FairyL10n.string(
                    session.connectionBanner == .reconnecting ? "chat.banner.reconnecting" : "chat.banner.syncing",
                    locale: localeCode
                )
            )
            .font(.system(size: 12, weight: .medium))
            .foregroundStyle(MonochromeTokens.inkSecondary)
        }
        .frame(maxWidth: .infinity)
        .frame(height: 26)
        .background(MonochromeTokens.surfaceGrouped.opacity(0.92))
        .overlay(alignment: .bottom) {
            Rectangle()
                .fill(MonochromeTokens.hairlineSubtle)
                .frame(height: MonochromeTokens.hairlineWidth)
        }
    }

    private var emptyConversationHero: some View {
        VStack(spacing: 14) {
            BotAvatarView(
                bot: bot,
                size: 64,
                canvasSize: 78,
                slot: .hero(radius: 120),
                restPose: .center,
                signals: moodSignals
            )
            Text(bot.name)
                .font(.system(size: 18, weight: .semibold))
                .foregroundStyle(MonochromeTokens.inkPrimary)
            Text(FairyL10n.string("chat.empty.prompt", locale: localeCode, args: ["name": bot.name]))
                .font(.system(size: 14))
                .foregroundStyle(MonochromeTokens.inkMuted)
                .multilineTextAlignment(.center)
        }
        .padding(.horizontal, 28)
    }

    private var backToBottomButton: some View {
        Button {
            FairyHaptics.light()
            scrollController.scrollToBottom(animated: true)
        } label: {
            ZStack(alignment: .topTrailing) {
                Image(systemName: "chevron.down")
                    .font(.system(size: 14, weight: .semibold))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                    .frame(width: 36, height: 36)
                    .background(backToBottomFill, in: Circle())
                    .overlay(
                        Circle().stroke(MonochromeTokens.hairlineDefault, lineWidth: MonochromeTokens.hairlineWidth)
                    )
                    .shadow(color: Color.black.opacity(colorScheme == .dark ? 0.35 : 0.08), radius: 8, x: 0, y: 2)

                if unseenWhileAway > 0 {
                    Text(unseenWhileAway > 99 ? "99+" : "\(unseenWhileAway)")
                        .font(.system(size: 10.5, weight: .semibold))
                        .monospacedDigit()
                        .foregroundStyle(MonochromeTokens.accentText)
                        .padding(.horizontal, 5)
                        .frame(minWidth: 16)
                        .frame(height: 16)
                        .background(MonochromeTokens.accentPrimary, in: Capsule())
                        .offset(x: 4, y: -4)
                }
            }
            .frame(width: 44, height: 44)
            .contentShape(Rectangle())
        }
        .buttonStyle(FairyPressableButtonStyle())
        .accessibilityLabel(FairyL10n.string("chat.scroll_to_bottom", locale: localeCode))
    }

    // MARK: - Actions

    private func wireHoldToTalkCallbacks() {
        holdToTalk.onCommitSend = { transcript in
            sendDirectText(transcript)
        }
        holdToTalk.onCommitEditText = { transcript in
            withAnimation(MonochromeTokens.interactiveSpring) {
                isVoiceMode = false
            }
            let current = draftText
            if current.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                setDraftText(transcript)
            } else {
                let sep = (current.hasSuffix(" ") || current.hasSuffix("\n")) ? "" : " "
                setDraftText(current + sep + transcript)
            }
        }
    }

    private func consumePendingSharePrefillIfAny() {
        guard let prefill = session.pendingSharePrefillByBotID.removeValue(forKey: botID) else { return }
        isVoiceMode = false
        if !prefill.text.isEmpty {
            let current = draftText
            if current.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                setDraftText(prefill.text)
            } else {
                setDraftText(current + "\n" + prefill.text)
            }
        }
        if !prefill.files.isEmpty {
            attachmentUploader.stagePendingShareFiles(prefill.files)
        }
    }

    private func handleAttachmentSource(_ source: ComposerAttachmentSource) {
        guard attachmentUploader.remainingSlots > 0 else {
            showTemporaryNotice(
                FairyL10n.string(
                    "chat.composer.max_attachments",
                    locale: localeCode,
                    args: ["count": "\(AttachmentPolicy.maxAttachmentsPerMessage)"]
                )
            )
            return
        }
        switch source {
        case .photos:
            showPhotosPicker = true
        case .files:
            activeSheet = .documentPicker
        case .camera:
            guard CameraPickerSheet.isCameraAvailable else {
                showTemporaryNotice(FairyL10n.string("chat.composer.camera_unavailable", locale: localeCode))
                return
            }
            let status = CameraPermissionBridge.authorizationStatus()
            switch status {
            case .authorized:
                activeSheet = .cameraPicker
            case .notDetermined:
                Task {
                    let granted = await CameraPermissionBridge.requestAccessAsync()
                    if granted {
                        activeSheet = .cameraPicker
                    } else {
                        attachmentUploader.cameraPermissionDenied = true
                    }
                }
            case .denied, .restricted:
                attachmentUploader.cameraPermissionDenied = true
            @unknown default:
                attachmentUploader.cameraPermissionDenied = true
            }
        }
    }

    private func sendDirectText(_ rawText: String) {
        let content = rawText.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !content.isEmpty else { return }

        if session.desktopRouting.requiresExplicitSelection(onlineDevices: session.onlineDesktopDevices) {
            showTemporaryNotice(FairyL10n.string("chat.desktop.multi_online_notice", locale: localeCode))
        }

        let capturedReply = quotePreview
        quotePreview = nil
        scrollController.scrollToBottom(animated: true)

        Task {
            _ = await session.sendMessage(
                botID: botID,
                text: content,
                attachments: [],
                replyTo: capturedReply
            )
        }
    }

    private func handleSend() {
        if attachmentUploader.hasUploadingItems {
            showTemporaryNotice(FairyL10n.string("chat.composer.uploading_notice", locale: localeCode))
            return
        }
        if attachmentUploader.hasFailedItems {
            showTemporaryNotice(FairyL10n.string("chat.composer.upload_failed_notice", locale: localeCode))
            return
        }

        let content = draftText.trimmingCharacters(in: .whitespacesAndNewlines)
        let uploadedAttachments = attachmentUploader.uploadedAttachments
        guard !content.isEmpty || !uploadedAttachments.isEmpty else { return }

        if session.desktopRouting.requiresExplicitSelection(onlineDevices: session.onlineDesktopDevices) {
            showTemporaryNotice(FairyL10n.string("chat.desktop.multi_online_notice", locale: localeCode))
        }

        let capturedReply = quotePreview
        let consumedAttachments = attachmentUploader.consumeUploadedAttachmentsForSend()
        setDraftText("")
        quotePreview = nil
        scrollController.scrollToBottom(animated: true)

        Task {
            _ = await session.sendMessage(
                botID: botID,
                text: content,
                attachments: consumedAttachments,
                replyTo: capturedReply
            )
        }
    }

    private func showTemporaryNotice(_ message: String) {
        withAnimation(.easeInOut(duration: 0.18)) {
            toastNotice = message
        }
        Task { @MainActor in
            try? await Task.sleep(nanoseconds: 2_000_000_000)
            withAnimation(.easeInOut(duration: 0.22)) {
                if toastNotice == message {
                    toastNotice = nil
                }
            }
        }
    }
}
