import FairyCore
import SwiftUI
import UIKit

/// Attachment picker source triggered lazily by the composer's `+` button.
public enum ComposerAttachmentSource: Sendable {
    case photos
    case camera
    case files
}

/// Floating monochrome composer bar (`fairy-ios-ui-spec-v1-0.md` §三.2 & §三.3):
/// - Floats `8pt` above safe area with `12pt` side margins, `r22` `surfaceElevated` + `0.5pt` hairline
/// - Integrated top quote-reply preview strip with `0.5pt` divider
/// - Integrated top pending attachments strip (`56×56pt r10` thumbnails, circular upload progress ring,
///   retry overlay, and `18pt` delete `xmark`) with `0.5pt` divider
/// - Text mode: left `+` `UIDeferredMenuElement.uncached` button, auto-growing `1–5` line input,
///   right dynamic Mic / Send (`30×30`) / Stop button
/// - Voice mode: left `keyboard` toggle button + full-width `40pt r20` `HoldToTalkBarView` (`"按住 说话"`).
public struct ComposerBarView: View {
    @Binding public var text: String
    @Binding public var isVoiceMode: Bool
    @ObservedObject public var holdToTalk: HoldToTalkController
    @ObservedObject public var attachmentUploader: AttachmentUploader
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
        .background(
            RoundedRectangle(cornerRadius: 22, style: .continuous)
                .fill(MonochromeTokens.surfaceElevated)
        )
        .overlay(
            RoundedRectangle(cornerRadius: 22, style: .continuous)
                .strokeBorder(MonochromeTokens.hairlineDefault, lineWidth: MonochromeTokens.hairlineWidth)
        )
        .shadow(color: Color.black.opacity(0.06), radius: 8, x: 0, y: 2)
        .padding(.horizontal, 12)
        .padding(.bottom, 8)
    }

    // MARK: - Text Mode & Voice Mode Rows

    private var textModeRow: some View {
        HStack(alignment: .bottom, spacing: 8) {
            DeferredPlusMenuButton(onSelectSource: onSelectAttachmentSource)
                .frame(width: 30, height: 30)
                .padding(.bottom, 2)

            TextField("给 Fairy 发消息...", text: $text, axis: .vertical)
                .font(.system(size: 15.5))
                .foregroundStyle(MonochromeTokens.inkPrimary)
                .lineLimit(1...5)
                .focused($isInputFocused)
                .padding(.vertical, 6)
                .submitLabel(.return)

            rightActionButton
                .padding(.bottom, 2)
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 7)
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
                    .frame(width: 32, height: 32)
                    .background(MonochromeTokens.surfaceSecondary, in: Circle())
            }
            .buttonStyle(FairyPressableButtonStyle())
            .accessibilityLabel("切换为文字输入")

            HoldToTalkBarView(controller: holdToTalk)
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 6)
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
                    .accessibilityLabel("重试上传 \(item.filename)")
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
            .accessibilityLabel("移除附件 \(item.filename)")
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
                Text(quote.role == .user ? "引用我的消息" : "引用助手回复")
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
            .accessibilityLabel("取消引用")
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
                        .frame(width: 30, height: 30)
                    RoundedRectangle(cornerRadius: 3, style: .continuous)
                        .fill(MonochromeTokens.accentText)
                        .frame(width: 10, height: 10)
                }
            }
            .buttonStyle(FairyPressableButtonStyle())
            .accessibilityLabel("停止生成")
        } else if hasSendableContent {
            Button {
                FairyHaptics.light()
                onSend()
            } label: {
                Image(systemName: "arrow.up")
                    .font(.system(size: 14, weight: .bold))
                    .foregroundStyle(MonochromeTokens.accentText)
                    .frame(width: 30, height: 30)
                    .background(MonochromeTokens.accentPrimary, in: Circle())
                    .opacity(canSubmitNow ? 1.0 : 0.45)
            }
            .buttonStyle(FairyPressableButtonStyle())
            .accessibilityLabel("发送消息")
        } else {
            Button {
                FairyHaptics.light()
                isInputFocused = false
                withAnimation(MonochromeTokens.interactiveSpring) {
                    isVoiceMode = true
                }
            } label: {
                Image(systemName: "mic")
                    .font(.system(size: 15, weight: .medium))
                    .foregroundStyle(MonochromeTokens.inkSecondary)
                    .frame(width: 30, height: 30)
                    .background(MonochromeTokens.surfaceSecondary, in: Circle())
            }
            .buttonStyle(FairyPressableButtonStyle())
            .accessibilityLabel("切换为按住说话语音输入")
        }
    }
}

/// Native UIKit `+` menu button using `UIDeferredMenuElement.uncached` so menu items evaluate lazily
/// without allocating heavy picker controllers during chat layout (`v3-0-arch-design.md` §7).
private struct DeferredPlusMenuButton: UIViewRepresentable {
    let onSelectSource: (ComposerAttachmentSource) -> Void

    func makeCoordinator() -> Coordinator {
        Coordinator(onSelectSource: onSelectSource)
    }

    func makeUIView(context: Context) -> UIButton {
        let button = UIButton(type: .system)
        let config = UIImage.SymbolConfiguration(pointSize: 14, weight: .semibold)
        button.setImage(UIImage(systemName: "plus", withConfiguration: config), for: .normal)
        button.tintColor = MonochromeTokens.inkPrimaryUI
        button.backgroundColor = MonochromeTokens.surfaceSecondaryUI
        button.layer.cornerRadius = 15
        button.clipsToBounds = true
        button.showsMenuAsPrimaryAction = true
        button.accessibilityLabel = "添加附件"
        button.menu = UIMenu(children: [
            UIDeferredMenuElement.uncached { [weak coordinator = context.coordinator] completion in
                let photo = UIAction(title: "相册图片", image: UIImage(systemName: "photo.on.rectangle")) { _ in
                    coordinator?.onSelectSource(.photos)
                }
                let camera = UIAction(title: "拍摄照片", image: UIImage(systemName: "camera")) { _ in
                    coordinator?.onSelectSource(.camera)
                }
                let file = UIAction(title: "选取文件", image: UIImage(systemName: "doc")) { _ in
                    coordinator?.onSelectSource(.files)
                }
                completion([photo, camera, file])
            },
        ])
        return button
    }

    func updateUIView(_ uiView: UIButton, context: Context) {
        context.coordinator.onSelectSource = onSelectSource
        uiView.tintColor = MonochromeTokens.inkPrimaryUI
        uiView.backgroundColor = MonochromeTokens.surfaceSecondaryUI
    }

    @MainActor
    final class Coordinator {
        var onSelectSource: (ComposerAttachmentSource) -> Void

        init(onSelectSource: @escaping (ComposerAttachmentSource) -> Void) {
            self.onSelectSource = onSelectSource
        }
    }
}
