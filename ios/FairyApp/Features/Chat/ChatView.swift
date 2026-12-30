import FairyCore
import PhotosUI
import SwiftUI

/// Primary single-Bot conversation screen (`fairy-ios-ui-spec-v1-0.md` §三.2 & §三.3).
public struct ChatView: View {
    @ObservedObject public var session: AppSessionController
    public let botID: String

    @Environment(\.dismiss) private var dismiss
    @Environment(\.scenePhase) private var scenePhase
    @StateObject private var draftStore = QuestionDraftStore()
    @StateObject private var scrollController = ChatScrollController()
    @StateObject private var holdToTalk = HoldToTalkController()
    @StateObject private var attachmentUploader: AttachmentUploader

    @State private var draftText = ""
    @State private var isVoiceMode = false
    @State private var quotePreview: QuoteReplyPreviewDTO?
    @State private var showBotDetail = false
    @State private var showPhotosPicker = false
    @State private var selectedPhotoItems: [PhotosPickerItem] = []
    @State private var showCameraPicker = false
    @State private var showDocumentPicker = false
    @State private var isAwayFromBottom = false
    @State private var unseenWhileAway = 0
    @State private var toastNotice: String?

    public init(session: AppSessionController, botID: String) {
        self.session = session
        self.botID = botID
        _attachmentUploader = StateObject(wrappedValue: AttachmentUploader(botID: botID, session: session))
    }

    private var bot: BotDTO {
        session.bots.first(where: { $0.id == botID })
            ?? BotDTO(id: botID, userID: session.currentUser?.id ?? "", name: "Fairy")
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

    public var body: some View {
        GeometryReader { geo in
            ZStack(alignment: .top) {
                MonochromeTokens.surfaceCanvas.ignoresSafeArea()

                if keyedMessages.isEmpty && !isRunning {
                    emptyConversationHero
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                        .padding(.bottom, 84)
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
                        bottomInset: (quotePreview == nil ? 0 : 42) + (attachmentUploader.items.isEmpty ? 0 : 72) + 86,
                        topInset: session.connectionBanner == .hidden ? 56 : 86,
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
                                showTemporaryNotice("已复制到剪贴板")
                            } else if action.type == "prompt" {
                                draftText = action.payload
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
                            isAwayFromBottom = away
                            unseenWhileAway = unseen
                        }
                    )
                }

                VStack(spacing: 0) {
                    chatTopBar(paneWidth: geo.size.width)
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
                            .padding(.top, 6)
                            .transition(.opacity.combined(with: .move(edge: .top)))
                    }
                }
            }
            .background(
                HoldToTalkOverlayWindowHost(controller: holdToTalk)
                    .frame(width: 0, height: 0)
                    .allowsHitTesting(false)
            )
            .safeAreaInset(edge: .bottom, spacing: 0) {
                VStack(alignment: .trailing, spacing: 8) {
                    if isAwayFromBottom {
                        backToBottomButton
                            .padding(.trailing, 14)
                            .transition(.scale.combined(with: .opacity))
                    }

                    ComposerBarView(
                        text: $draftText,
                        isVoiceMode: $isVoiceMode,
                        holdToTalk: holdToTalk,
                        attachmentUploader: attachmentUploader,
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
            }
        }
        .navigationBarBackButtonHidden(true)
        .toolbar(.hidden, for: .navigationBar)
        .sheet(isPresented: $showBotDetail) {
            BotDetailSheet(session: session, botID: botID)
        }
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
        .sheet(isPresented: $showCameraPicker) {
            CameraPickerSheet(
                onCaptureFile: { stagedURL in
                    showCameraPicker = false
                    attachmentUploader.stageCameraFile(url: stagedURL)
                },
                onCancel: {
                    showCameraPicker = false
                }
            )
            .ignoresSafeArea()
        }
        .sheet(isPresented: $showDocumentPicker) {
            DocumentPickerSheet(
                allowsMultipleSelection: attachmentUploader.remainingSlots > 1,
                onPickDocuments: { urls in
                    showDocumentPicker = false
                    attachmentUploader.stageDocumentURLs(urls)
                },
                onCancel: {
                    showDocumentPicker = false
                }
            )
            .ignoresSafeArea()
        }
        .alert(
            "需要访问权限",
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
            Button("前往设置") {
                holdToTalk.permissionDeniedMessage = nil
                attachmentUploader.cameraPermissionDenied = false
                VoicePermissionBridge.openAppSettings()
            }
            Button("取消", role: .cancel) {
                holdToTalk.permissionDeniedMessage = nil
                attachmentUploader.cameraPermissionDenied = false
            }
        } message: {
            Text(
                holdToTalk.permissionDeniedMessage
                    ?? "请在「系统设置 → Fairy」中开启相机权限，以拍摄照片作为附件发送。"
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
            if !showPhotosPicker && !showCameraPicker && !showDocumentPicker && !showBotDetail {
                attachmentUploader.cleanupPendingStagedFiles()
            }
        }
        .onChange(of: scenePhase) { _, newPhase in
            if newPhase == .inactive || newPhase == .background {
                Task {
                    await holdToTalk.handleSystemInterruption()
                }
            }
        }
        .onChange(of: session.pendingSharePrefillByBotID[botID]?.id) { _, _ in
            consumePendingSharePrefillIfAny()
        }
        .onChange(of: session.pendingTargetMessageIDByBotID[botID]) { _, newMessageID in
            if let messageID = newMessageID {
                session.pendingTargetMessageIDByBotID.removeValue(forKey: botID)
                scrollController.scrollToMessage(id: messageID)
            }
        }
        .task(id: botID) {
            wireHoldToTalkCallbacks()
            consumePendingSharePrefillIfAny()
            let targetSeq = session.pendingTargetAroundSeq.removeValue(forKey: botID)
            let targetMessageID = session.pendingTargetMessageIDByBotID.removeValue(forKey: botID)
            await session.loadInitialMessages(for: botID, aroundSeq: targetSeq)
            if let targetSeq {
                scrollController.scrollToMessage(seq: targetSeq)
            } else if let targetMessageID {
                scrollController.scrollToMessage(id: targetMessageID)
            }
        }
    }

    // MARK: - Top Navigation Bar (Centered Glass Capsule + Responsive Desktop Menu)

    private func chatTopBar(paneWidth: CGFloat) -> some View {
        let isCompact = ChatTopBarLayoutBudget.isCompactWidth(paneWidth)
        let leftWidth: CGFloat = otherUnreadCount > 0 ? 74 : 44
        let rightWidth: CGFloat = desktopSlotWidth(isCompact: isCompact)
        let centerMax = ChatTopBarLayoutBudget.centerBotCapsuleMaxWidth(
            paneWidth: paneWidth,
            leftSlotWidth: leftWidth,
            rightSlotWidth: rightWidth
        )

        return ZStack {
            HStack(spacing: 8) {
                backButton
                Spacer(minLength: 0)
                desktopRoutingMenu(isCompact: isCompact)
            }

            Button {
                FairyHaptics.selection()
                showBotDetail = true
            } label: {
                HStack(spacing: 7) {
                    BotAvatarView(
                        bot: bot,
                        size: 22,
                        canvasSize: 24,
                        slot: .staticOnly
                    )
                    Text(bot.name)
                        .font(.system(size: 15, weight: .semibold))
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                        .lineLimit(1)
                        .truncationMode(.tail)
                }
                .padding(.horizontal, 12)
                .frame(height: 34)
                .frame(maxWidth: centerMax)
                .fairyGlassSurface(Capsule(), weight: .ultraThin, shadow: true)
            }
            .buttonStyle(FairyPressableButtonStyle())
            .accessibilityLabel("查看 \(bot.name) 详情")
        }
        .padding(.horizontal, 12)
        .frame(height: 46)
    }

    private var backButton: some View {
        Button {
            FairyHaptics.selection()
            dismiss()
        } label: {
            HStack(spacing: 3) {
                Image(systemName: "chevron.left")
                    .font(.system(size: 16, weight: .semibold))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                if otherUnreadCount > 0 {
                    Text(otherUnreadCount > 99 ? "99+" : "\(otherUnreadCount)")
                        .font(.system(size: 12, weight: .semibold))
                        .monospacedDigit()
                        .foregroundStyle(MonochromeTokens.accentText)
                        .padding(.horizontal, 6)
                        .frame(height: 18)
                        .background(MonochromeTokens.accentPrimary, in: Capsule())
                }
            }
            .padding(.horizontal, 8)
            .frame(height: 34)
            .fairyGlassSurface(Capsule(), weight: .ultraThin)
        }
        .buttonStyle(FairyPressableButtonStyle())
        .accessibilityLabel("返回")
    }

    private func desktopSlotWidth(isCompact: Bool) -> CGFloat {
        switch desktopBadgeState {
        case .hidden:
            return 34
        case .connected, .cloudOnly, .selectedOffline:
            return isCompact ? ChatTopBarLayoutBudget.compactDesktopCapsuleWidth : ChatTopBarLayoutBudget.expandedDesktopDeviceMaxWidth
        case .needsSelection:
            return isCompact ? ChatTopBarLayoutBudget.compactDesktopCapsuleWidth : ChatTopBarLayoutBudget.expandedDesktopSelectMaxWidth
        }
    }

    /// Online desktop indicator + native SwiftUI `Menu` strictly using `Toggle` + flat 2-line `Text` (NO `Label`).
    @ViewBuilder
    private func desktopRoutingMenu(isCompact: Bool) -> some View {
        switch desktopBadgeState {
        case .hidden:
            Color.clear.frame(width: 34, height: 34)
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
                    Text("仅云端\n不调用电脑本地工具")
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
                        Text("自动桥接\n单台电脑在线时自动连接")
                    }
                }
            } label: {
                desktopIndicatorPill(isCompact: isCompact)
            }
            .accessibilityLabel("选择目标电脑")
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

    private func deviceSubtitle(_ device: ClientDeviceDTO) -> String {
        let os = (device.platform ?? "desktop").uppercased()
        let mode = device.permissionMode == .allowAll ? "全部允许" : "分级审批"
        return "\(os) · \(mode)"
    }

    private func desktopIndicatorPill(isCompact: Bool) -> some View {
        let dotColor: Color?
        let iconName: String
        let title: String
        let showChevron: Bool

        switch desktopBadgeState {
        case .connected(let device, _):
            dotColor = MonochromeTokens.semanticSuccess
            iconName = "desktopcomputer"
            title = device.deviceName
            showChevron = false
        case .cloudOnly:
            dotColor = MonochromeTokens.inkMuted
            iconName = "cloud"
            title = "仅云端"
            showChevron = false
        case .needsSelection:
            // Narrow screen shows `desktopcomputer` + `chevron.down` without orange dot (P2-2).
            dotColor = isCompact ? nil : MonochromeTokens.semanticWarning
            iconName = "desktopcomputer"
            title = "选择电脑"
            showChevron = true
        case .selectedOffline(_, let name, _):
            // Offline desktop uses muted gray dot rather than red danger dot (P2-2).
            dotColor = MonochromeTokens.inkMuted
            iconName = "desktopcomputer.trianglebadge.exclamationmark"
            title = "\(name)离线"
            showChevron = false
        case .hidden:
            dotColor = nil
            iconName = "desktopcomputer"
            title = ""
            showChevron = false
        }

        return HStack(spacing: 4) {
            if let dotColor {
                Circle()
                    .fill(dotColor)
                    .frame(width: 6, height: 6)
            }
            Image(systemName: iconName)
                .font(.system(size: 12.5, weight: .medium))
                .foregroundStyle(MonochromeTokens.inkPrimary)
            if !isCompact {
                Text(title)
                    .font(.system(size: 12, weight: .medium))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                    .lineLimit(1)
                    .frame(maxWidth: 68, alignment: .leading)
            }
            if showChevron {
                Image(systemName: "chevron.down")
                    .font(.system(size: 9.5, weight: .semibold))
                    .foregroundStyle(MonochromeTokens.inkSecondary)
            }
        }
        .padding(.horizontal, isCompact ? 9 : 10)
        .frame(height: 28)
        .fairyGlassSurface(Capsule(), weight: .ultraThin)
    }

    // MARK: - Reconnect / Sync Banner & Empty Hero

    private var connectionBannerView: some View {
        HStack(spacing: 6) {
            ProgressView()
                .controlSize(.mini)
            Text(session.connectionBanner == .reconnecting ? "连接已断开，正在重连..." : "正在同步最新消息...")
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
                signals: moodSignals
            )
            Text(bot.name)
                .font(.system(size: 18, weight: .semibold))
                .foregroundStyle(MonochromeTokens.inkPrimary)
            Text("发送消息开始与 \(bot.name) 对话")
                .font(.system(size: 14))
                .foregroundStyle(MonochromeTokens.inkMuted)
        }
        .padding(.horizontal, 28)
    }

    private var backToBottomButton: some View {
        Button {
            FairyHaptics.light()
            scrollController.scrollToBottom(animated: true)
        } label: {
            ZStack(alignment: .topTrailing) {
                Image(systemName: "arrow.down")
                    .font(.system(size: 14, weight: .semibold))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                    .frame(width: 36, height: 36)
                    .fairyGlassSurface(Circle(), weight: .regular, shadow: true)

                if unseenWhileAway > 0 {
                    Text(unseenWhileAway > 99 ? "99+" : "\(unseenWhileAway)")
                        .font(.system(size: 10, weight: .bold))
                        .monospacedDigit()
                        .foregroundStyle(MonochromeTokens.accentText)
                        .padding(.horizontal, 5)
                        .frame(minWidth: 16)
                        .frame(height: 16)
                        .background(MonochromeTokens.accentPrimary, in: Capsule())
                        .offset(x: 4, y: -5)
                }
            }
        }
        .buttonStyle(FairyPressableButtonStyle())
        .accessibilityLabel("回到底部")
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
            if draftText.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                draftText = transcript
            } else {
                draftText += (draftText.hasSuffix(" ") || draftText.hasSuffix("\n") ? "" : " ") + transcript
            }
        }
    }

    private func consumePendingSharePrefillIfAny() {
        guard let prefill = session.pendingSharePrefillByBotID.removeValue(forKey: botID) else { return }
        isVoiceMode = false
        if !prefill.text.isEmpty {
            if draftText.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                draftText = prefill.text
            } else {
                draftText += "\n" + prefill.text
            }
        }
        if !prefill.files.isEmpty {
            attachmentUploader.stagePendingShareFiles(prefill.files)
        }
    }

    private func handleAttachmentSource(_ source: ComposerAttachmentSource) {
        guard attachmentUploader.remainingSlots > 0 else {
            showTemporaryNotice("单条消息最多附加 \(AttachmentPolicy.maxAttachmentsPerMessage) 个文件")
            return
        }
        switch source {
        case .photos:
            showPhotosPicker = true
        case .files:
            showDocumentPicker = true
        case .camera:
            guard CameraPickerSheet.isCameraAvailable else {
                showTemporaryNotice("当前设备不支持相机拍摄")
                return
            }
            let status = CameraPermissionBridge.authorizationStatus()
            switch status {
            case .authorized:
                showCameraPicker = true
            case .notDetermined:
                Task {
                    let granted = await CameraPermissionBridge.requestAccessAsync()
                    if granted {
                        showCameraPicker = true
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
            showTemporaryNotice("多台电脑在线，已默认云端回复 · 可在右上角指定电脑")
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
            showTemporaryNotice("附件仍在上传中，请稍候")
            return
        }
        if attachmentUploader.hasFailedItems {
            showTemporaryNotice("存在上传失败的附件，请点按重试或移除")
            return
        }

        let content = draftText.trimmingCharacters(in: .whitespacesAndNewlines)
        let uploadedAttachments = attachmentUploader.uploadedAttachments
        guard !content.isEmpty || !uploadedAttachments.isEmpty else { return }

        // S5 non-blocking fallback: when >=2 desktops are online and none is selected,
        // send immediately (nil target -> server cloud fallback) and show a gentle guidance toast (P1-4).
        if session.desktopRouting.requiresExplicitSelection(onlineDevices: session.onlineDesktopDevices) {
            showTemporaryNotice("多台电脑在线，已默认云端回复 · 可在右上角指定电脑")
        }

        let capturedReply = quotePreview
        let consumedAttachments = attachmentUploader.consumeUploadedAttachmentsForSend()
        draftText = ""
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
