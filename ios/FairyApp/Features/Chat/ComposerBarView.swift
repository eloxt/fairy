import FairyCore
import SwiftUI
import UIKit

/// Floating monochrome composer bar (`fairy-ios-ui-spec-v1-0.md` §三.2):
/// - Floats `8pt` above safe area with `12pt` side margins, `r22` `surfaceElevated` + `0.5pt` hairline
/// - Integrated top quote-reply preview strip with `0.5pt` divider
/// - Left `+` native UIKit `UIButton` powered by `UIDeferredMenuElement.uncached` (M3 attachment hook)
/// - Middle auto-growing `1–5` line input
/// - Right dynamic button: Mic (M3 Hold-to-Talk hook) -> `30x30` solid circle Send (`accentPrimary`/`accentText`) -> Stop square.
public struct ComposerBarView: View {
    @Binding public var text: String
    public let replyPreview: QuoteReplyPreviewDTO?
    public let isRunning: Bool
    public let onClearReply: () -> Void
    public let onSend: () -> Void
    public let onStop: () -> Void
    public let onAttachmentHookNotice: (String) -> Void
    public let onVoiceHookNotice: () -> Void

    @FocusState private var isInputFocused: Bool

    public init(
        text: Binding<String>,
        replyPreview: QuoteReplyPreviewDTO?,
        isRunning: Bool,
        onClearReply: @escaping () -> Void,
        onSend: @escaping () -> Void,
        onStop: @escaping () -> Void,
        onAttachmentHookNotice: @escaping (String) -> Void,
        onVoiceHookNotice: @escaping () -> Void
    ) {
        self._text = text
        self.replyPreview = replyPreview
        self.isRunning = isRunning
        self.onClearReply = onClearReply
        self.onSend = onSend
        self.onStop = onStop
        self.onAttachmentHookNotice = onAttachmentHookNotice
        self.onVoiceHookNotice = onVoiceHookNotice
    }

    private var hasSendableText: Bool {
        !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    public var body: some View {
        VStack(spacing: 0) {
            if let replyPreview {
                quoteStrip(replyPreview)
                Rectangle()
                    .fill(MonochromeTokens.hairlineSubtle)
                    .frame(height: MonochromeTokens.hairlineWidth)
            }

            HStack(alignment: .bottom, spacing: 8) {
                DeferredPlusMenuButton(onSelectAction: onAttachmentHookNotice)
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
        } else if hasSendableText {
            Button {
                FairyHaptics.light()
                onSend()
            } label: {
                Image(systemName: "arrow.up")
                    .font(.system(size: 14, weight: .bold))
                    .foregroundStyle(MonochromeTokens.accentText)
                    .frame(width: 30, height: 30)
                    .background(MonochromeTokens.accentPrimary, in: Circle())
            }
            .buttonStyle(FairyPressableButtonStyle())
            .accessibilityLabel("发送消息")
        } else {
            Button {
                FairyHaptics.light()
                onVoiceHookNotice()
            } label: {
                Image(systemName: "mic")
                    .font(.system(size: 15, weight: .medium))
                    .foregroundStyle(MonochromeTokens.inkSecondary)
                    .frame(width: 30, height: 30)
                    .background(MonochromeTokens.surfaceSecondary, in: Circle())
            }
            .buttonStyle(FairyPressableButtonStyle())
            .accessibilityLabel("语音输入")
        }
    }
}

/// Native UIKit `+` menu button using `UIDeferredMenuElement.uncached` so menu items evaluate lazily
/// without allocating heavy picker controllers during chat layout (`v3-0-arch-design.md` §7).
private struct DeferredPlusMenuButton: UIViewRepresentable {
    let onSelectAction: (String) -> Void

    func makeCoordinator() -> Coordinator {
        Coordinator(onSelectAction: onSelectAction)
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
                    coordinator?.onSelectAction("相册附件上传将在 M3 阶段启用")
                }
                let camera = UIAction(title: "拍摄照片", image: UIImage(systemName: "camera")) { _ in
                    coordinator?.onSelectAction("相机拍摄将在 M3 阶段启用")
                }
                let file = UIAction(title: "选取文件", image: UIImage(systemName: "doc")) { _ in
                    coordinator?.onSelectAction("文档附件上传将在 M3 阶段启用")
                }
                completion([photo, camera, file])
            },
        ])
        return button
    }

    func updateUIView(_ uiView: UIButton, context: Context) {
        context.coordinator.onSelectAction = onSelectAction
        uiView.tintColor = MonochromeTokens.inkPrimaryUI
        uiView.backgroundColor = MonochromeTokens.surfaceSecondaryUI
    }

    @MainActor
    final class Coordinator {
        var onSelectAction: (String) -> Void

        init(onSelectAction: @escaping (String) -> Void) {
            self.onSelectAction = onSelectAction
        }
    }
}
