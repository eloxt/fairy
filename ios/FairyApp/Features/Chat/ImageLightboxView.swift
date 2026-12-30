import FairyCore
import SwiftUI
import UIKit

/// Top-level UIKit modal presenter for the full-screen image Lightbox (AC-15).
/// Strictly avoids cell-level `.fullScreenCover` inside recycled chat lists.
@MainActor
public enum ImageLightboxPresenter {
    public static func present(
        attachments: [AttachmentDTO],
        initialIndex: Int,
        apiClient: FairyAPIClient?
    ) {
        guard !attachments.isEmpty, let rootVC = topMostViewController() else { return }
        let clampedIndex = max(0, min(attachments.count - 1, initialIndex))
        let content = ImageLightboxView(
            attachments: attachments,
            initialIndex: clampedIndex,
            apiClient: apiClient,
            onDismiss: { [weak rootVC] in
                rootVC?.dismiss(animated: true)
            }
        )
        let host = UIHostingController(rootView: content)
        host.modalPresentationStyle = .overFullScreen
        host.modalTransitionStyle = .crossDissolve
        host.view.backgroundColor = .clear
        rootVC.present(host, animated: true)
    }

    private static func topMostViewController() -> UIViewController? {
        let scenes = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }
        let keyWindow = scenes
            .flatMap(\.windows)
            .first(where: \.isKeyWindow) ?? scenes.flatMap(\.windows).first
        var current = keyWindow?.rootViewController
        while let presented = current?.presentedViewController {
            current = presented
        }
        return current
    }
}

/// Pure-black full-screen image viewer supporting multi-image paging, double-tap & pinch zoom,
/// vertical `dy/260` proportional scale+fade dismiss, and top `index / count` indicator that
/// hides while zoomed (`fairy-ios-ui-spec-v1-0.md` §三.3).
public struct ImageLightboxView: View {
    public let attachments: [AttachmentDTO]
    public let apiClient: FairyAPIClient?
    public let onDismiss: () -> Void

    @State private var currentIndex: Int
    @State private var isCurrentPageZoomed: Bool = false
    @State private var verticalDragOffset: CGFloat = 0

    public init(
        attachments: [AttachmentDTO],
        initialIndex: Int,
        apiClient: FairyAPIClient?,
        onDismiss: @escaping () -> Void
    ) {
        self.attachments = attachments
        self.apiClient = apiClient
        self.onDismiss = onDismiss
        _currentIndex = State(initialValue: initialIndex)
    }

    private var dismissProgress: CGFloat {
        min(1.0, abs(verticalDragOffset) / 260.0)
    }

    private var backdropOpacity: Double {
        Double(max(0.0, 1.0 - dismissProgress * 0.85))
    }

    private var contentScale: CGFloat {
        max(0.76, 1.0 - dismissProgress * 0.22)
    }

    public var body: some View {
        ZStack {
            Color.black
                .opacity(backdropOpacity)
                .ignoresSafeArea()

            TabView(selection: $currentIndex) {
                ForEach(Array(attachments.enumerated()), id: \.element.id) { index, attachment in
                    ZoomableLightboxPage(
                        attachment: attachment,
                        apiClient: apiClient,
                        onZoomChanged: { zoomed in
                            if index == currentIndex {
                                isCurrentPageZoomed = zoomed
                            }
                        },
                        onVerticalDragChanged: { dy in
                            verticalDragOffset = dy
                        },
                        onVerticalDragEnded: { dy in
                            if abs(dy) > 96 {
                                onDismiss()
                            } else {
                                withAnimation(MonochromeTokens.dismissSpring) {
                                    verticalDragOffset = 0
                                }
                            }
                        }
                    )
                    .tag(index)
                }
            }
            .tabViewStyle(.page(indexDisplayMode: .never))
            .scaleEffect(contentScale)
            .offset(y: verticalDragOffset)

            // Top chrome (`index / count` + close button) — fades out while zoomed or dragging to dismiss
            VStack {
                HStack {
                    Color.clear.frame(width: 36, height: 36)
                    Spacer()
                    if attachments.count > 1 {
                        Text("\(currentIndex + 1) / \(attachments.count)")
                            .font(.system(size: 13, weight: .semibold).monospacedDigit())
                            .foregroundStyle(Color.white)
                            .padding(.horizontal, 12)
                            .padding(.vertical, 6)
                            .background(Capsule().fill(Color.black.opacity(0.55)))
                    }
                    Spacer()
                    Button(action: onDismiss) {
                        Image(systemName: "xmark")
                            .font(.system(size: 15, weight: .semibold))
                            .foregroundStyle(Color.white)
                            .frame(width: 36, height: 36)
                            .background(Circle().fill(Color.white.opacity(0.16)))
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel(FairyL10n.string("chat.lightbox.close", locale: FairyLanguageStore.shared.resolvedBundleCode))
                }
                .padding(.horizontal, 16)
                .padding(.top, 12)
                .opacity((isCurrentPageZoomed || abs(verticalDragOffset) > 12) ? 0 : 1)
                .animation(.easeInOut(duration: 0.18), value: isCurrentPageZoomed)

                Spacer()
            }
        }
        .statusBarHidden(true)
        .onChange(of: currentIndex) { _, _ in
            isCurrentPageZoomed = false
        }
    }
}

private struct ZoomableLightboxPage: View {
    let attachment: AttachmentDTO
    let apiClient: FairyAPIClient?
    let onZoomChanged: (Bool) -> Void
    let onVerticalDragChanged: (CGFloat) -> Void
    let onVerticalDragEnded: (CGFloat) -> Void

    @State private var image: UIImage?
    @State private var isLoading: Bool = true
    @State private var scale: CGFloat = 1.0
    @State private var lastScale: CGFloat = 1.0
    @State private var panOffset: CGSize = .zero
    @State private var lastPanOffset: CGSize = .zero
    @State private var isVerticalDismissDragging: Bool = false

    var body: some View {
        ZStack {
            if let image {
                Image(uiImage: image)
                    .resizable()
                    .scaledToFit()
                    .scaleEffect(scale)
                    .offset(panOffset)
                    .gesture(magnificationGesture)
                    .simultaneousGesture(dragGesture)
                    .onTapGesture(count: 2) {
                        withAnimation(MonochromeTokens.interactiveSpring) {
                            if scale > 1.05 {
                                resetZoom()
                            } else {
                                scale = 2.5
                                lastScale = 2.5
                                onZoomChanged(true)
                            }
                        }
                    }
            } else if isLoading {
                ProgressView()
                    .tint(.white)
            } else {
                VStack(spacing: 8) {
                    Image(systemName: "photo.badge.exclamationmark")
                        .font(.system(size: 28))
                        .foregroundStyle(Color.white.opacity(0.6))
                    Text(FairyL10n.string("chat.lightbox.load_failed", locale: FairyLanguageStore.shared.resolvedBundleCode))
                        .font(.system(size: 13))
                        .foregroundStyle(Color.white.opacity(0.6))
                }
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .contentShape(Rectangle())
        .task(id: attachment.id) {
            isLoading = true
            if let cachedFull = AttachmentImageCache.shared.cachedFullImage(attachmentID: attachment.id) {
                image = cachedFull
                isLoading = false
                return
            }
            if let cachedThumb = AttachmentImageCache.shared.cachedThumbnail(attachmentID: attachment.id) {
                image = cachedThumb
            }
            if let loaded = await AttachmentImageCache.shared.loadFullImage(
                attachmentID: attachment.id,
                apiClient: apiClient
            ) {
                image = loaded
            }
            isLoading = false
        }
    }

    private var magnificationGesture: some Gesture {
        MagnifyGesture()
            .onChanged { value in
                let next = max(1.0, min(4.0, lastScale * value.magnification))
                scale = next
                onZoomChanged(next > 1.05)
            }
            .onEnded { _ in
                if scale <= 1.05 {
                    withAnimation(MonochromeTokens.interactiveSpring) {
                        resetZoom()
                    }
                } else {
                    lastScale = scale
                }
            }
    }

    private var dragGesture: some Gesture {
        DragGesture(minimumDistance: 12)
            .onChanged { value in
                if scale > 1.05 {
                    panOffset = CGSize(
                        width: lastPanOffset.width + value.translation.width,
                        height: lastPanOffset.height + value.translation.height
                    )
                    return
                }
                if !isVerticalDismissDragging {
                    if abs(value.translation.height) > abs(value.translation.width) * 1.25 {
                        isVerticalDismissDragging = true
                    } else {
                        return
                    }
                }
                onVerticalDragChanged(value.translation.height)
            }
            .onEnded { value in
                if scale > 1.05 {
                    lastPanOffset = panOffset
                } else if isVerticalDismissDragging {
                    isVerticalDismissDragging = false
                    onVerticalDragEnded(value.translation.height)
                }
            }
    }

    private func resetZoom() {
        scale = 1.0
        lastScale = 1.0
        panOffset = .zero
        lastPanOffset = .zero
        onZoomChanged(false)
    }
}
