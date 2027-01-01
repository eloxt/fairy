import AppKit
import FairyCore
import SwiftUI

/// Frameless native `NSTextView` bridge inside QuickChat:
/// - Zero inner border, zero macOS blue focus ring (`focusRingType = .none`)
/// - Strictly protects CJK IME composition (`guard !hasMarkedText()`)
/// - `Enter` submits; `Shift+Enter` / `Option+Enter` inserts newline.
public struct QuickChatComposerTextBridge: NSViewRepresentable {
    @Binding public var text: String
    public let placeholder: String
    public let focusNonce: UInt64
    public let onSubmit: () -> Void
    public let onMarkedTextChanged: (Bool) -> Void

    public init(
        text: Binding<String>,
        placeholder: String,
        focusNonce: UInt64,
        onSubmit: @escaping () -> Void,
        onMarkedTextChanged: @escaping (Bool) -> Void
    ) {
        self._text = text
        self.placeholder = placeholder
        self.focusNonce = focusNonce
        self.onSubmit = onSubmit
        self.onMarkedTextChanged = onMarkedTextChanged
    }

    public func makeCoordinator() -> Coordinator {
        Coordinator(parent: self)
    }

    public func makeNSView(context: Context) -> NSScrollView {
        let scrollView = NSScrollView()
        scrollView.drawsBackground = false
        scrollView.borderType = .noBorder
        scrollView.hasVerticalScroller = false
        scrollView.hasHorizontalScroller = false
        scrollView.autohidesScrollers = true
        scrollView.focusRingType = .none

        let textView = FairyComposerTextView()
        textView.drawsBackground = false
        textView.focusRingType = .none
        textView.textContainerInset = NSSize(width: 2, height: 6)
        textView.font = NSFont.systemFont(ofSize: 13.5, weight: .regular)
        textView.placeholderText = placeholder
        textView.string = text
        textView.delegate = context.coordinator

        textView.onSubmitRequested = { [weak coordinator = context.coordinator] in
            coordinator?.parent.onSubmit()
        }
        textView.onTextChanged = { [weak coordinator = context.coordinator] updated in
            coordinator?.syncTextFromAppKit(updated)
        }

        scrollView.documentView = textView
        context.coordinator.textView = textView
        return scrollView
    }

    public func updateNSView(_ scrollView: NSScrollView, context: Context) {
        context.coordinator.parent = self
        guard let textView = context.coordinator.textView else { return }

        if textView.placeholderText != placeholder {
            textView.placeholderText = placeholder
        }

        // Preserve active IME marked text — never overwrite mid-composition.
        if !textView.hasMarkedText() && textView.string != text {
            context.coordinator.isProgrammaticUpdate = true
            textView.string = text
            textView.needsDisplay = true
            context.coordinator.isProgrammaticUpdate = false
        }

        if context.coordinator.lastFocusNonce != focusNonce {
            context.coordinator.lastFocusNonce = focusNonce
            DispatchQueue.main.async {
                if let window = textView.window {
                    window.makeFirstResponder(textView)
                }
            }
        }
    }

    @MainActor
    public final class Coordinator: NSObject, NSTextViewDelegate {
        public var parent: QuickChatComposerTextBridge
        public weak var textView: FairyComposerTextView?
        public var isProgrammaticUpdate = false
        public var lastFocusNonce: UInt64 = 0

        public init(parent: QuickChatComposerTextBridge) {
            self.parent = parent
        }

        public func syncTextFromAppKit(_ updated: String) {
            guard !isProgrammaticUpdate else { return }
            if parent.text != updated {
                parent.text = updated
            }
            parent.onMarkedTextChanged(textView?.hasMarkedText() ?? false)
        }

        public func textDidChange(_ notification: Notification) {
            guard let tv = textView else { return }
            syncTextFromAppKit(tv.string)
        }

        public func textViewDidChangeSelection(_ notification: Notification) {
            parent.onMarkedTextChanged(textView?.hasMarkedText() ?? false)
        }
    }
}

/// Complete SwiftUI content view hosted inside `QuickChatPanel`:
/// - Top bar: left Bot selector capsule + right "Attach Screen" button
/// - Single-row `28pt` horizontally scrollable context chip strip with right-edge fade mask
/// - Frameless IME-safe input area
/// - Expanded compact multi-bubble reply list (with `<fairy_status>` shimmer & rich cards)
///   + fixed `40pt` bottom action bar (`Copy Answer` / `Follow Up` / `Open in Main Window`).
public struct QuickChatContentView: View {
    public let controller: QuickChatSessionController
    public let onOpenInMainWindow: (String?) -> Void

    public init(
        controller: QuickChatSessionController,
        onOpenInMainWindow: @escaping (String?) -> Void
    ) {
        self.controller = controller
        self.onOpenInMainWindow = onOpenInMainWindow
    }

    @Environment(\.accessibilityReduceTransparency) private var reduceTransparency

    private var l10n: LanguageCoordinator {
        controller.session.languageCoordinator
    }

    public var body: some View {
        // Observe languageRefreshNonce so switching language refreshes all strings in-place.
        let _ = controller.languageRefreshNonce

        VStack(spacing: 0) {
            topBar
            if let notice = controller.inlineCaptureNotice {
                inlineNoticeStrip(notice)
            }
            if !controller.activeChips.isEmpty {
                contextChipStrip
            }
            composerRow
            if let err = controller.sendError, !err.isEmpty {
                Text(err)
                    .font(FairyTheme.Typography.micro11)
                    .foregroundStyle(FairyTheme.semanticDanger)
                    .lineLimit(2)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.horizontal, 16)
                    .padding(.bottom, 6)
            }
            if controller.hasExpandedForCurrentSession {
                Rectangle()
                    .fill(FairyTheme.hairlineSubtle)
                    .frame(height: FairyTheme.hairlineWidth)
                expandedReplyStream
                Rectangle()
                    .fill(FairyTheme.hairlineSubtle)
                    .frame(height: FairyTheme.hairlineWidth)
                bottomActionBar
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
        .fairyNativeAccentGuard()
        .environment(\.locale, l10n.locale)
        .onChange(of: controller.activeThread?.revision ?? 0) { _, _ in
            controller.evaluateExpansionLatch()
        }
    }

    // MARK: - Top Bar

    private var topBar: some View {
        HStack(spacing: 8) {
            botSelectorMenu
            Spacer(minLength: 8)
            attachScreenButton
        }
        .padding(.horizontal, 14)
        .padding(.top, 10)
        .padding(.bottom, 4)
        .frame(height: 40)
    }

    private var botSelectorMenu: some View {
        Menu {
            ForEach(controller.workspaceStore.bots) { bot in
                Button {
                    controller.selectBot(id: bot.id)
                } label: {
                    HStack {
                        Text(bot.name)
                        if bot.id == controller.resolvedBotID {
                            Image(systemName: "checkmark")
                        }
                    }
                }
            }
        } label: {
            HStack(spacing: 6) {
                if let bot = controller.resolvedBot {
                    BotAvatarMacView(
                        shape: bot.normalizedShape,
                        color: bot.normalizedColor,
                        slot: .quickChatHeader
                    )
                    .frame(width: 20, height: 20)
                    Text(bot.name)
                        .font(FairyTheme.Typography.body13Medium)
                        .foregroundStyle(FairyTheme.inkPrimary)
                        .lineLimit(1)
                } else {
                    Text(l10n.localized("app.name"))
                        .font(FairyTheme.Typography.body13Medium)
                        .foregroundStyle(FairyTheme.inkPrimary)
                }
                Image(systemName: "chevron.up.chevron.down")
                    .font(.system(size: 9.5, weight: .semibold))
                    .foregroundStyle(FairyTheme.inkMuted)
            }
            .padding(.horizontal, 8)
            .padding(.vertical, 4)
            .background(
                usesGlassBotSelector ? Color.clear : FairyTheme.inkFillHover,
                in: Capsule()
            )
        }
        .fairyAdaptiveGlassChromeMenuStyle()
        .fixedSize()
    }

    private var usesGlassBotSelector: Bool {
        if #available(macOS 26.0, *), !reduceTransparency && !FairyAccessibility.shouldReduceTransparency {
            return true
        }
        return false
    }

    private var attachScreenButton: some View {
        Button {
            Task { await controller.attachCurrentScreen() }
        } label: {
            HStack(spacing: 5) {
                if controller.isCapturingScreen {
                    ProgressView()
                        .controlSize(.mini)
                        .frame(width: 12, height: 12)
                } else {
                    Image(systemName: "camera.viewfinder")
                        .font(.system(size: 11.5, weight: .medium))
                }
                Text(l10n.localized("quickchat.attach_screen"))
                    .lineLimit(1)
            }
        }
        .buttonStyle(.bordered)
        .controlSize(.small)
        .disabled(controller.isCapturingScreen)
        .help(l10n.localized("quickchat.attach_screen"))
    }

    // MARK: - Inline Capture Notice

    private func inlineNoticeStrip(_ notice: QuickChatInlineNotice) -> some View {
        HStack(spacing: 8) {
            Image(systemName: "info.circle")
                .font(.system(size: 11.5, weight: .medium))
                .foregroundStyle(FairyTheme.semanticWarning)
            Text(l10n.localized(notice.messageKey))
                .font(FairyTheme.Typography.micro11)
                .foregroundStyle(FairyTheme.inkSecondary)
                .lineLimit(2)
            Spacer(minLength: 4)
            if notice.showScreenRecordingSettingsAction {
                Button(l10n.localized("settings.permissions.open_system_settings")) {
                    controller.permissionsStore.openPrivacyPane(.screenCapture)
                }
                .buttonStyle(.bordered)
                .controlSize(.mini)
            }
            Button {
                controller.dismissInlineNotice()
            } label: {
                Image(systemName: "xmark")
                    .font(.system(size: 9.5, weight: .semibold))
                    .foregroundStyle(FairyTheme.inkMuted)
            }
            .buttonStyle(.borderless)
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 5)
        .background(FairyTheme.semanticWarningSoft)
    }

    // MARK: - Q6 Single-Row 28pt Horizontal Context Chip Strip

    private var contextChipStrip: some View {
        ScrollView(.horizontal, showsIndicators: false) {
            HStack(spacing: 6) {
                ForEach(controller.activeChips) { chip in
                    HStack(spacing: 5) {
                        if let thumb = chip.thumbnail {
                            Image(nsImage: thumb)
                                .resizable()
                                .scaledToFill()
                                .frame(width: 14, height: 14)
                                .clipShape(RoundedRectangle(cornerRadius: 3, style: .continuous))
                        } else {
                            Image(systemName: chip.iconName)
                                .font(.system(size: 10.5, weight: .medium))
                                .foregroundStyle(FairyTheme.inkSecondary)
                        }
                        Text(chip.label)
                            .font(FairyTheme.Typography.micro11)
                            .foregroundStyle(FairyTheme.inkPrimary)
                            .lineLimit(1)
                            .fixedSize(horizontal: true, vertical: false)
                        Button {
                            controller.removeChip(chip.kind)
                        } label: {
                            Image(systemName: "xmark")
                                .font(.system(size: 8.5, weight: .bold))
                                .foregroundStyle(FairyTheme.inkMuted)
                                .frame(width: 14, height: 14)
                        }
                        .buttonStyle(.borderless)
                        .accessibilityLabel(l10n.localized("quickchat.chip.remove"))
                    }
                    .padding(.leading, 8)
                    .padding(.trailing, 5)
                    .frame(height: 22)
                    .background(FairyTheme.inkFillHover, in: Capsule())
                    .help(chip.tooltip)
                }
            }
            .padding(.horizontal, 14)
            .padding(.vertical, 3)
        }
        .frame(height: 28)
        .mask(
            HStack(spacing: 0) {
                Color.black
                LinearGradient(
                    colors: [.black, .clear],
                    startPoint: .leading,
                    endPoint: .trailing
                )
                .frame(width: 18)
            }
        )
    }

    // MARK: - Frameless Input Row

    private var composerRow: some View {
        HStack(alignment: .center, spacing: 8) {
            QuickChatComposerTextBridge(
                text: Binding(
                    get: { controller.draftText },
                    set: { controller.draftText = $0 }
                ),
                placeholder: l10n.localized("quickchat.input.placeholder"),
                focusNonce: controller.focusComposerNonce,
                onSubmit: {
                    Task { await controller.sendCurrentDraft() }
                },
                onMarkedTextChanged: { isComposing in
                    controller.isComposerComposingMarkedText = isComposing
                }
            )
            .frame(height: 52)

            sendOrStopButton
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 10)
    }

    private var sendOrStopButton: some View {
        let isStreaming = controller.activeThread?.isStreaming == true
        let canSend = !controller.draftText.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            || controller.attachedScreenshot != nil
        let isActive = isStreaming || (canSend && !controller.isSending)
        return Button {
            if isStreaming, let botID = controller.resolvedBotID {
                Task { await controller.workspaceStore.threadStore.stopActiveRun(botID: botID) }
            } else {
                Task { await controller.sendCurrentDraft() }
            }
        } label: {
            Image(systemName: isStreaming ? "stop.fill" : "arrow.up")
                .font(.system(size: isStreaming ? 11 : 14, weight: .semibold))
        }
        .buttonStyle(QuickChatSendActionButtonStyle(isActive: isActive))
        .disabled(!isActive)
        .accessibilityLabel(
            l10n.localized(isStreaming ? "quickchat.action.stop" : "quickchat.action.send")
        )
    }

    // MARK: - Expanded Compact Multi-Bubble Stream

    private var expandedReplyStream: some View {
        let messages = controller.sessionMessages
        let statusText = controller.activeThread?.activeStatusText
        let bottomAnchorID = "quickchat-bottom-anchor"

        return ScrollViewReader { proxy in
            ScrollView(.vertical, showsIndicators: true) {
                LazyVStack(alignment: .leading, spacing: 10) {
                    ForEach(messages) { item in
                        compactBubbleRow(for: item)
                    }

                    if let statusText, !statusText.isEmpty {
                        shimmerStatusRow(statusText)
                    }

                    Color.clear
                        .frame(height: 1)
                        .id(bottomAnchorID)
                }
                .padding(.horizontal, 14)
                .padding(.vertical, 10)
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .onChange(of: controller.activeThread?.revision ?? 0) { _, _ in
                if FairyAccessibility.shouldReduceMotion {
                    proxy.scrollTo(bottomAnchorID, anchor: .bottom)
                } else {
                    withAnimation(.easeOut(duration: 0.16)) {
                        proxy.scrollTo(bottomAnchorID, anchor: .bottom)
                    }
                }
            }
        }
    }

    public static func userBubblePalette(for colorID: BotAvatarColorID) -> (background: Color, foreground: Color) {
        (
            background: FairyTheme.userBubbleBackground(for: colorID),
            foreground: FairyTheme.userBubbleForeground(for: colorID)
        )
    }

    @ViewBuilder
    private func compactBubbleRow(for item: KeyedMessage) -> some View {
        let message = item.message
        if message.role == .user {
            let botColor = controller.resolvedBot?.normalizedColor ?? .graphite
            let palette = Self.userBubblePalette(for: botColor)
            HStack {
                Spacer(minLength: 48)
                Text(message.content)
                    .font(FairyTheme.Typography.body13)
                    .foregroundStyle(palette.foreground)
                    .textSelection(.enabled)
                    .padding(.horizontal, 12)
                    .padding(.vertical, 8)
                    .background(
                        palette.background,
                        in: RoundedRectangle(cornerRadius: AssistantBubbleRowView.bubbleCornerRadius, style: .continuous)
                    )
            }
        } else {
            let cleanedText = item.displayContent
                .trimmingCharacters(in: .whitespacesAndNewlines)
            let hasRichCards = MessageRichCardsStackView.hasRenderableUIBlocks(message.uiBlocks)
                || !(message.questions?.isEmpty ?? true)
                || !(message.approvals?.isEmpty ?? true)
                || !(message.browserHandoffs?.isEmpty ?? true)
                || (BrowserRuntimeInstallGuideCardView.shouldDisplay(for: message)
                    && controller.workspaceStore.threadStore.browserRuntimeManager != nil)

            if !cleanedText.isEmpty || hasRichCards {
                VStack(alignment: .leading, spacing: 8) {
                    if !cleanedText.isEmpty {
                        markdownBubbleText(cleanedText)
                            .font(FairyTheme.Typography.body13)
                            .foregroundStyle(FairyTheme.inkPrimary)
                            .textSelection(.enabled)
                            .padding(.horizontal, 12)
                            .padding(.vertical, 9)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .background(
                                FairyTheme.assistantBubble,
                                in: RoundedRectangle(cornerRadius: 12, style: .continuous)
                            )
                    }

                    if hasRichCards, let botID = controller.resolvedBotID {
                        MessageRichCardsStackView(
                            session: controller.session,
                            threadStore: controller.workspaceStore.threadStore,
                            message: message,
                            onSubmitQuestion: { qID, answers in
                                Task {
                                    await controller.workspaceStore.threadStore.submitQuestionAnswer(
                                        botID: botID,
                                        questionID: qID,
                                        answers: answers
                                    )
                                }
                            },
                            onSkipQuestion: { qID in
                                Task {
                                    await controller.workspaceStore.threadStore.skipQuestion(
                                        botID: botID,
                                        questionID: qID
                                    )
                                }
                            },
                            onApproveTool: { approvalID, remember in
                                Task {
                                    await controller.workspaceStore.threadStore.approveToolApproval(
                                        botID: botID,
                                        approvalID: approvalID,
                                        rememberForTurn: remember
                                    )
                                }
                            },
                            onCancelTool: { approvalID in
                                Task {
                                    await controller.workspaceStore.threadStore.cancelToolApproval(
                                        botID: botID,
                                        approvalID: approvalID
                                    )
                                }
                            },
                            onStopTool: { approvalID in
                                Task {
                                    await controller.workspaceStore.threadStore.stopToolApproval(
                                        botID: botID,
                                        approvalID: approvalID
                                    )
                                }
                            },
                            onResumeBrowserHandoff: { handoffID in
                                let epoch = controller.workspaceStore.threadStore.state(for: botID).ledger.browserHandoff(id: handoffID)?.sessionEpoch
                                Task {
                                    await controller.workspaceStore.threadStore.resumeBrowserHandoff(
                                        botID: botID,
                                        handoffID: handoffID,
                                        sessionEpoch: epoch
                                    )
                                }
                            },
                            onCancelBrowserHandoff: { handoffID in
                                Task {
                                    await controller.workspaceStore.threadStore.cancelBrowserHandoff(
                                        botID: botID,
                                        handoffID: handoffID
                                    )
                                }
                            }
                        )
                    }
                }
            }
        }
    }

    private func markdownBubbleText(_ markdown: String) -> Text {
        if let attributed = try? AttributedString(
            markdown: markdown,
            options: AttributedString.MarkdownParsingOptions(
                interpretedSyntax: .inlineOnlyPreservingWhitespace
            )
        ) {
            return Text(attributed)
        }
        return Text(markdown)
    }

    private func shimmerStatusRow(_ statusText: String) -> some View {
        HStack(spacing: 8) {
            if let bot = controller.resolvedBot {
                BotAvatarMacView(
                    shape: bot.normalizedShape,
                    color: bot.normalizedColor,
                    slot: .shimmerTail,
                    mood: .thinking
                )
                .frame(width: 24, height: 24)
            }
            Text(statusText)
                .font(FairyTheme.Typography.caption12)
                .foregroundStyle(FairyTheme.inkMuted)
                .lineLimit(2)
        }
        .padding(.vertical, 2)
    }

    // MARK: - Fixed 40pt Bottom Action Bar

    private var bottomActionBar: some View {
        HStack(spacing: 8) {
            Button {
                _ = controller.copyLastAssistantAnswer()
            } label: {
                Label(
                    l10n.localized(
                        controller.copyFeedbackActive
                            ? "quickchat.action.copied"
                            : "quickchat.action.copy_answer"
                    ),
                    systemImage: controller.copyFeedbackActive ? "checkmark" : "doc.on.doc"
                )
                .foregroundStyle(
                    controller.copyFeedbackActive ? FairyTheme.semanticSuccess : FairyTheme.inkPrimary
                )
                .lineLimit(1)
            }
            .buttonStyle(.bordered)
            .controlSize(.small)
            .disabled(controller.lastAssistantAnswerText == nil)

            Button {
                controller.triggerFollowUp()
            } label: {
                Label(
                    l10n.localized("quickchat.action.follow_up"),
                    systemImage: "arrow.turn.down.left"
                )
                .lineLimit(1)
            }
            .buttonStyle(.bordered)
            .controlSize(.small)

            Spacer(minLength: 8)

            Button {
                onOpenInMainWindow(controller.resolvedBotID)
            } label: {
                Label(
                    l10n.localized("quickchat.action.open_in_main"),
                    systemImage: "macwindow"
                )
                .lineLimit(1)
            }
            .buttonStyle(.bordered)
            .controlSize(.small)
        }
        .padding(.horizontal, 14)
        .frame(height: 40)
    }
}

private struct QuickChatSendActionButtonStyle: ButtonStyle {
    let isActive: Bool

    @State private var isHovered: Bool = false
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    func makeBody(configuration: Configuration) -> some View {
        let effectiveHovered = isHovered && isActive
        let isPressed = configuration.isPressed && isActive
        let shouldReduceMotion = reduceMotion || FairyAccessibility.shouldReduceMotion
        let fg: Color = isActive ? FairyTheme.accentText : FairyTheme.disabledButtonForeground
        let bg: Color = {
            if !isActive { return FairyTheme.disabledButtonBackground }
            if isPressed { return FairyTheme.accentPrimary.opacity(0.76) }
            if effectiveHovered { return FairyTheme.accentPrimary.opacity(0.86) }
            return FairyTheme.accentPrimary
        }()

        return configuration.label
            .foregroundStyle(fg)
            .frame(width: ComposerContainerView.actionButtonSize, height: ComposerContainerView.actionButtonSize)
            .background(bg, in: Circle())
            .contentShape(Circle())
            .scaleEffect(isPressed && !shouldReduceMotion ? 0.95 : 1.0)
            .animation(shouldReduceMotion ? nil : .easeOut(duration: 0.10), value: effectiveHovered)
            .animation(shouldReduceMotion ? nil : .easeOut(duration: 0.08), value: isPressed)
            .onHover { isHovered = $0 }
    }
}
