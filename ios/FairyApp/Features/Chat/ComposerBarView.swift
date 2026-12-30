import FairyCore
import SwiftUI
import UIKit

/// Attachment picker source triggered lazily by the composer's `+` button.
public enum ComposerAttachmentSource: Sendable {
    case photos
    case camera
    case files
}

/// Floating monochrome composer capsule (`fairy-ios-ui-spec-v2-0.md`):
/// - Floats `8pt` above safe area with `12pt` side margins, single-line `minHeight: 50pt` `r25` (`r22` multi-line)
/// - Dynamic placeholder localized to the active bot's name (`Ask <BotName>…` / `发消息给 <BotName>…`)
/// - Integrated top quote-reply preview strip & pending attachments strip (`56×56pt r10`)
/// - Text mode: left `34×34pt` `+` `UIDeferredMenuElement.uncached` button, auto-growing `1–5` line input,
///   right dynamic `34×34pt` Mic or `32×32pt` Send / Stop button
/// - Voice mode: left `keyboard` toggle button + full-width `40pt r20` `HoldToTalkBarView`.
public struct ComposerBarView: View {
    @Binding public var text: String
    @Binding public var isVoiceMode: Bool
    @ObservedObject public var holdToTalk: HoldToTalkController
    @ObservedObject public var attachmentUploader: AttachmentUploader
    public let botName: String
    public let localeCode: String
    public let replyPreview: QuoteReplyPreviewDTO?
    public let isRunning: Bool
    public let onClearReply: () -> Void
    public let onSend: () -> Void
    public let onStop: () -> Void
    public let onSelectAttachmentSource: (ComposerAttachmentSource) -> Void

    @FocusState private var isInputFocused: Bool

    public init(
        text: Binding<String>,
        isVoiceMode: Binding<Bool>,
        holdToTalk: HoldToTalkController,
        attachmentUploader: AttachmentUploader,
        botName: String = "Fairy",
        localeCode: String? = nil,
        replyPreview: QuoteReplyPreviewDTO?,
        isRunning: Bool,
        onClearReply: @escaping () -> Void,
        onSend: @escaping () -> Void,
        onStop: @escaping () -> Void,
        onSelectAttachmentSource: @escaping (ComposerAttachmentSource) -> Void
    ) {
        self._text = text
        self._isVoiceMode = isVoiceMode
        self.holdToTalk = holdToTalk
        self.attachmentUploader = attachmentUploader
        self.botName = botName
        self.localeCode = localeCode ?? FairyLanguageStore.shared.resolvedBundleCode
        self.replyPreview = replyPreview
        self.isRunning = isRunning
        self.onClearReply = onClearReply
        self.onSend = onSend
        self.onStop = onStop
        self.onSelectAttachmentSource = onSelectAttachmentSource
    }

    private var hasSendableContent: Bool {
        !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || !attachmentUploader.items.isEmpty
    }

    private var canSubmitNow: Bool {
        hasSendableContent && attachmentUploader.canSendAttachments
    }

    private var isMultiLineOrExpanded: Bool {
        replyPreview != nil
            || !attachmentUploader.items.isEmpty
            || text.contains("\n")
            || text.count > 34
    }

    private var capsuleCornerRadius: CGFloat {
        isMultiLineOrExpanded ? 22 : 25
    }

    private var placeholderText: String {
        FairyL10n.string("chat.composer.placeholder", locale: localeCode, args: ["name": botName])
    }

    public var body: some View {
        VStack(spacing: 0) {
            if let replyPreview {
                quoteStrip(replyPreview)
                Rectangle()
                    .fill(MonochromeTokens.hairlineSubtle)
                    .frame(height: MonochromeTokens.hairlineWidth)
            }

            if !attachmentUploader.items.isEmpty {
                pendingAttachmentsStrip
                Rectangle()
                    .fill(MonochromeTokens.hairlineSubtle)
                    .frame(height: MonochromeTokens.hairlineWidth)
            }

            if isVoiceMode {
                voiceModeRow
            } else {
                textModeRow
            }
        }
        .frame(minHeight: 50)
        .background(
            RoundedRectangle(cornerRadius: capsuleCornerRadius, style: .continuous)
                .fill(MonochromeTokens.surfaceElevated)
        )
        .overlay(
            RoundedRectangle(cornerRadius: capsuleCornerRadius, style: .continuous)
                .strokeBorder(MonochromeTokens.hairlineDefault, lineWidth: MonochromeTokens.hairlineWidth)
        )
        .shadow(color: Color.black.opacity(0.06), radius: 8, x: 0, y: 2)
        .padding(.horizontal, 12)
        .padding(.bottom, 8)
    }

    // MARK: - Text Mode & Voice Mode Rows

    private var textModeRow: some View {
        HStack(alignment: .bottom, spacing: 8) {
            DeferredPlusMenuButton(
                localeCode: localeCode,
                onSelectSource: onSelectAttachmentSource
            )
            .frame(width: 34, height: 34)

            TextField(placeholderText, text: $text, axis: .vertical)
                .font(.system(size: 15.5))
                .foregroundStyle(MonochromeTokens.inkPrimary)
                .lineLimit(1...5)
                .focused($isInputFocused)
                .padding(.vertical, 7)
                .submitLabel(.return)

            rightActionButton
        }
        .padding(.horizontal, 9)
        .padding(.vertical, 8)
    }

    private var voiceModeRow: some View {
        HStack(alignment: .center, spacing: 8) {
            Button {
                FairyHaptics.selection()
                withAnimation(MonochromeTokens.interactiveSpring) {
                    isVoiceMode = false
                }
                DispatchQueue.main.asyncAfter(deadline: .now() + 0.05) {
                    isInputFocused = true
                }
            } label: {
                Image(systemName: "keyboard")
                    .font(.system(size: 14.5, weight: .medium))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                    .frame(width: 34, height: 34)
                    .background(MonochromeTokens.surfaceSecondary, in: Circle())
            }
            .buttonStyle(FairyPressableButtonStyle())
            .accessibilityLabel(FairyL10n.string("chat.composer.switch_to_text", locale: localeCode))

            HoldToTalkBarView(controller: holdToTalk)
        }
        .padding(.horizontal, 9)
        .padding(.vertical, 5)
    }

    // MARK: - Embedded Pending Attachments Strip (`56×56pt r10`)

    private var pendingAttachmentsStrip: some View {
        ScrollView(.horizontal, showsIndicators: false) {
            HStack(spacing: 10) {
                ForEach(attachmentUploader.items) { item in
                    pendingAttachmentTile(item)
                }
            }
            .padding(.horizontal, 12)
            .padding(.vertical, 8)
        }
    }

    private func pendingAttachmentTile(_ item: PendingAttachmentItem) -> some View {
        ZStack(alignment: .topTrailing) {
            ZStack {
                RoundedRectangle(cornerRadius: 10, style: .continuous)
                    .fill(MonochromeTokens.surfaceSecondary)

                if item.isImage, let thumb = item.thumbnail {
                    Image(uiImage: thumb)
                        .resizable()
                        .scaledToFill()
                        .frame(width: 56, height: 56)
                        .clipped()
                } else if item.isImage {
                    Image(systemName: "photo")
                        .font(.system(size: 18))
                        .foregroundStyle(MonochromeTokens.inkMuted)
                } else {
                    VStack(spacing: 3) {
                        Image(systemName: "doc.fill")
                            .font(.system(size: 17))
                            .foregroundStyle(MonochromeTokens.inkSecondary)
                        Text(item.filename)
                            .font(.system(size: 9.5, weight: .medium))
                            .foregroundStyle(MonochromeTokens.inkSecondary)
                            .lineLimit(1)
                            .truncationMode(.middle)
                            .padding(.horizontal, 4)
                    }
                }

                // Upload progress ring or retry overlay
                switch item.state {
                case .uploading(let progress):
                    ZStack {
                        Color.black.opacity(0.38)
                        Circle()
                            .stroke(Color.white.opacity(0.28), lineWidth: 2.5)
                            .frame(width: 24, height: 24)
                        Circle()
                            .trim(from: 0, to: max(0.08, CGFloat(progress)))
                            .stroke(Color.white, style: StrokeStyle(lineWidth: 2.5, lineCap: .round))
                            .rotationEffect(.degrees(-90))
                            .frame(width: 24, height: 24)
                            .animation(.linear(duration: 0.12), value: progress)
                    }
                case .failed:
                    Button {
                        FairyHaptics.light()
                        attachmentUploader.retry(itemID: item.id)
                    } label: {
                        ZStack {
                            MonochromeTokens.semanticDanger.opacity(0.76)
                            Image(systemName: "arrow.clockwise")
                                .font(.system(size: 14, weight: .bold))
                                .foregroundStyle(Color.white)
                        }
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel(
                        FairyL10n.string("chat.composer.retry_upload", locale: localeCode, args: ["name": item.filename])
                    )
                case .uploaded:
                    EmptyView()
                }
            }
            .frame(width: 56, height: 56)
            .clipShape(RoundedRectangle(cornerRadius: 10, style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: 10, style: .continuous)
                    .strokeBorder(MonochromeTokens.hairlineSubtle, lineWidth: MonochromeTokens.hairlineWidth)
            )

            // 18pt circular remove button
            Button {
                FairyHaptics.selection()
                attachmentUploader.remove(itemID: item.id)
            } label: {
                Image(systemName: "xmark")
                    .font(.system(size: 9, weight: .bold))
                    .foregroundStyle(MonochromeTokens.accentText)
                    .frame(width: 18, height: 18)
                    .background(MonochromeTokens.accentPrimary, in: Circle())
                    .overlay(Circle().strokeBorder(MonochromeTokens.surfaceElevated, lineWidth: 1.5))
            }
            .buttonStyle(.plain)
            .offset(x: 5, y: -5)
            .accessibilityLabel(
                FairyL10n.string("chat.composer.remove_attachment", locale: localeCode, args: ["name": item.filename])
            )
        }
        .padding(.top, 3)
        .padding(.trailing, 3)
    }

    // MARK: - Quote Preview Strip

    private func quoteStrip(_ quote: QuoteReplyPreviewDTO) -> some View {
        HStack(spacing: 8) {
            RoundedRectangle(cornerRadius: 1.5)
                .fill(MonochromeTokens.accentPrimary)
                .frame(width: 2.5, height: 22)

            VStack(alignment: .leading, spacing: 1) {
                Text(
                    FairyL10n.string(
                        quote.role == .user ? "chat.composer.quote_self" : "chat.composer.quote_bot",
                        locale: localeCode
                    )
                )
                .font(.system(size: 11, weight: .semibold))
                .foregroundStyle(MonochromeTokens.inkMuted)
                Text(quote.snippet)
                    .font(.system(size: 12.5))
                    .foregroundStyle(MonochromeTokens.inkSecondary)
                    .lineLimit(1)
            }

            Spacer(minLength: 4)

            Button {
                FairyHaptics.selection()
                onClearReply()
            } label: {
                Image(systemName: "xmark.circle.fill")
                    .font(.system(size: 16))
                    .foregroundStyle(MonochromeTokens.inkMuted)
                    .frame(width: 28, height: 28)
            }
            .buttonStyle(.plain)
            .accessibilityLabel(FairyL10n.string("chat.composer.cancel_quote", locale: localeCode))
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 7)
    }

    // MARK: - Right Action Button

    @ViewBuilder
    private var rightActionButton: some View {
        if isRunning {
            Button {
                FairyHaptics.medium()
                onStop()
            } label: {
                ZStack {
                    Circle()
                        .fill(MonochromeTokens.accentPrimary)
                        .frame(width: 32, height: 32)
                    RoundedRectangle(cornerRadius: 3, style: .continuous)
                        .fill(MonochromeTokens.accentText)
                        .frame(width: 10, height: 10)
                }
                .frame(width: 34, height: 34)
            }
            .buttonStyle(FairyPressableButtonStyle())
            .accessibilityLabel(FairyL10n.string("chat.action.stop", locale: localeCode))
        } else if hasSendableContent {
            Button {
                FairyHaptics.light()
                onSend()
            } label: {
                Image(systemName: "arrow.up")
                    .font(.system(size: 14.5, weight: .bold))
                    .foregroundStyle(MonochromeTokens.accentText)
                    .frame(width: 32, height: 32)
                    .background(MonochromeTokens.accentPrimary, in: Circle())
                    .opacity(canSubmitNow ? 1.0 : 0.45)
                    .frame(width: 34, height: 34)
            }
            .buttonStyle(FairyPressableButtonStyle())
            .accessibilityLabel(FairyL10n.string("chat.action.send", locale: localeCode))
        } else {
            Button {
                FairyHaptics.light()
                isInputFocused = false
                withAnimation(MonochromeTokens.interactiveSpring) {
                    isVoiceMode = true
                }
            } label: {
                Image(systemName: "mic")
                    .font(.system(size: 15.5, weight: .medium))
                    .foregroundStyle(MonochromeTokens.inkSecondary)
                    .frame(width: 34, height: 34)
                    .background(MonochromeTokens.surfaceSecondary, in: Circle())
            }
            .buttonStyle(FairyPressableButtonStyle())
            .accessibilityLabel(FairyL10n.string("chat.composer.switch_to_voice", locale: localeCode))
        }
    }
}

/// Native UIKit `+` menu button using `UIDeferredMenuElement.uncached` so menu items evaluate lazily
/// without allocating heavy picker controllers during chat layout (`v3-0-arch-design.md` §7).
private struct DeferredPlusMenuButton: UIViewRepresentable {
    let localeCode: String
    let onSelectSource: (ComposerAttachmentSource) -> Void

    func makeCoordinator() -> Coordinator {
        Coordinator(localeCode: localeCode, onSelectSource: onSelectSource)
    }

    func makeUIView(context: Context) -> UIButton {
        let button = UIButton(type: .system)
        let config = UIImage.SymbolConfiguration(pointSize: 15, weight: .semibold)
        button.setImage(UIImage(systemName: "plus", withConfiguration: config), for: .normal)
        button.tintColor = MonochromeTokens.inkPrimaryUI
        button.backgroundColor = MonochromeTokens.surfaceSecondaryUI
        button.layer.cornerRadius = 17
        button.clipsToBounds = true
        button.showsMenuAsPrimaryAction = true
        button.accessibilityLabel = FairyL10n.string("chat.composer.add_attachment", locale: localeCode)
        button.menu = UIMenu(children: [
            UIDeferredMenuElement.uncached { [weak coordinator = context.coordinator] completion in
                let code = coordinator?.localeCode ?? FairyLanguageStore.shared.resolvedBundleCode
                let photo = UIAction(
                    title: FairyL10n.string("chat.composer.photo_library", locale: code),
                    image: UIImage(systemName: "photo.on.rectangle")
                ) { _ in
                    coordinator?.onSelectSource(.photos)
                }
                let camera = UIAction(
                    title: FairyL10n.string("chat.composer.camera", locale: code),
                    image: UIImage(systemName: "camera")
                ) { _ in
                    coordinator?.onSelectSource(.camera)
                }
                let file = UIAction(
                    title: FairyL10n.string("chat.composer.choose_file", locale: code),
                    image: UIImage(systemName: "doc")
                ) { _ in
                    coordinator?.onSelectSource(.files)
                }
                completion([photo, camera, file])
            },
        ])
        return button
    }

    func updateUIView(_ uiView: UIButton, context: Context) {
        context.coordinator.localeCode = localeCode
        context.coordinator.onSelectSource = onSelectSource
        uiView.tintColor = MonochromeTokens.inkPrimaryUI
        uiView.backgroundColor = MonochromeTokens.surfaceSecondaryUI
        uiView.accessibilityLabel = FairyL10n.string("chat.composer.add_attachment", locale: localeCode)
    }

    @MainActor
    final class Coordinator {
        var localeCode: String
        var onSelectSource: (ComposerAttachmentSource) -> Void

        init(localeCode: String, onSelectSource: @escaping (ComposerAttachmentSource) -> Void) {
            self.localeCode = localeCode
            self.onSelectSource = onSelectSource
        }
    }
}
