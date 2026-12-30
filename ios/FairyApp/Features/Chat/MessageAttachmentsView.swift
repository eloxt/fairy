import FairyCore
import SwiftUI
import UIKit

/// Renders image thumbnail grids and document capsules inside user or assistant chat bubbles.
/// All image thumbnails are fetched asynchronously and downsampled off-main via `CGImageSource`.
public struct MessageAttachmentsView: View {
    public let attachments: [AttachmentDTO]
    public let isUserBubble: Bool
    public let foregroundColor: Color
    public let apiClient: FairyAPIClient?
    public let onOpenImageLightbox: ([AttachmentDTO], Int) -> Void

    public init(
        attachments: [AttachmentDTO],
        isUserBubble: Bool,
        foregroundColor: Color,
        apiClient: FairyAPIClient?,
        onOpenImageLightbox: @escaping ([AttachmentDTO], Int) -> Void
    ) {
        self.attachments = attachments
        self.isUserBubble = isUserBubble
        self.foregroundColor = foregroundColor
        self.apiClient = apiClient
        self.onOpenImageLightbox = onOpenImageLightbox
    }

    private var imageAttachments: [AttachmentDTO] {
        attachments.filter { $0.kind == .image || $0.mimeType.lowercased().hasPrefix("image/") }
    }

    private var documentAttachments: [AttachmentDTO] {
        attachments.filter { !($0.kind == .image || $0.mimeType.lowercased().hasPrefix("image/")) }
    }

    public var body: some View {
        VStack(alignment: isUserBubble ? .trailing : .leading, spacing: 6) {
            if !imageAttachments.isEmpty {
                imageGrid
            }
            ForEach(documentAttachments) { doc in
                documentCapsule(doc)
            }
        }
    }

    @ViewBuilder
    private var imageGrid: some View {
        let images = imageAttachments
        if images.count == 1, let single = images.first {
            AttachmentBubbleThumbnailView(
                attachment: single,
                apiClient: apiClient,
                width: singleImageSize(for: single).width,
                height: singleImageSize(for: single).height
            )
            .onTapGesture {
                onOpenImageLightbox(images, 0)
            }
        } else {
            let columnsCount = images.count == 2 || images.count == 4 ? 2 : 3
            let cellSize: CGFloat = columnsCount == 2 ? 112 : 76
            let columns = Array(repeating: GridItem(.fixed(cellSize), spacing: 4), count: columnsCount)
            LazyVGrid(columns: columns, alignment: isUserBubble ? .trailing : .leading, spacing: 4) {
                ForEach(Array(images.enumerated()), id: \.element.id) { index, img in
                    AttachmentBubbleThumbnailView(
                        attachment: img,
                        apiClient: apiClient,
                        width: cellSize,
                        height: cellSize
                    )
                    .onTapGesture {
                        onOpenImageLightbox(images, index)
                    }
                }
            }
        }
    }

    private func singleImageSize(for attachment: AttachmentDTO) -> CGSize {
        guard let w = attachment.width, let h = attachment.height, w > 0, h > 0 else {
            return CGSize(width: 210, height: 158)
        }
        let aspect = CGFloat(w) / CGFloat(h)
        let maxW: CGFloat = 224
        let maxH: CGFloat = 224
        if aspect >= 1 {
            let width = min(maxW, max(120, maxW))
            return CGSize(width: width, height: max(96, min(maxH, width / aspect)))
        } else {
            let height = min(maxH, max(120, maxH))
            return CGSize(width: max(96, min(maxW, height * aspect)), height: height)
        }
    }

    private func documentCapsule(_ doc: AttachmentDTO) -> some View {
        HStack(spacing: 8) {
            Image(systemName: Self.iconName(for: doc))
                .font(.system(size: 16, weight: .medium))
                .foregroundStyle(isUserBubble ? foregroundColor.opacity(0.9) : MonochromeTokens.inkPrimary)
                .frame(width: 28, height: 28)
                .background(
                    RoundedRectangle(cornerRadius: 7, style: .continuous)
                        .fill(isUserBubble ? foregroundColor.opacity(0.14) : MonochromeTokens.surfaceSecondary)
                )

            VStack(alignment: .leading, spacing: 2) {
                Text(doc.filename)
                    .font(.system(size: 13, weight: .medium))
                    .foregroundStyle(isUserBubble ? foregroundColor : MonochromeTokens.inkPrimary)
                    .lineLimit(1)
                    .truncationMode(.middle)

                Text(Self.formattedSize(doc.sizeBytes))
                    .font(.system(size: 11))
                    .foregroundStyle(isUserBubble ? foregroundColor.opacity(0.75) : MonochromeTokens.inkMuted)
            }
            Spacer(minLength: 0)
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 8)
        .frame(maxWidth: 236, alignment: .leading)
        .background(
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .fill(isUserBubble ? foregroundColor.opacity(0.12) : MonochromeTokens.surfaceElevated)
        )
        .overlay(
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .strokeBorder(
                    isUserBubble ? foregroundColor.opacity(0.18) : MonochromeTokens.hairlineSubtle,
                    lineWidth: MonochromeTokens.hairlineWidth
                )
        )
    }

    public static func iconName(for doc: AttachmentDTO) -> String {
        let lower = doc.filename.lowercased()
        if lower.hasSuffix(".pdf") { return "doc.richtext" }
        if lower.hasSuffix(".csv") || lower.hasSuffix(".xlsx") || lower.hasSuffix(".xls") { return "tablecells" }
        if lower.hasSuffix(".json") || lower.hasSuffix(".swift") || lower.hasSuffix(".go") || lower.hasSuffix(".py") || lower.hasSuffix(".ts") {
            return "chevron.left.forwardslash.chevron.right"
        }
        if lower.hasSuffix(".md") || lower.hasSuffix(".txt") { return "doc.text" }
        return "doc.fill"
    }

    public static func formattedSize(_ bytes: Int64) -> String {
        let formatter = ByteCountFormatter()
        formatter.allowedUnits = [.useKB, .useMB]
        formatter.countStyle = .file
        return formatter.string(fromByteCount: max(0, bytes))
    }
}

private struct AttachmentBubbleThumbnailView: View {
    let attachment: AttachmentDTO
    let apiClient: FairyAPIClient?
    let width: CGFloat
    let height: CGFloat

    @State private var image: UIImage?

    var body: some View {
        ZStack {
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .fill(MonochromeTokens.surfaceSecondary)

            if let image {
                Image(uiImage: image)
                    .resizable()
                    .scaledToFill()
                    .frame(width: width, height: height)
                    .clipped()
            } else {
                Image(systemName: "photo")
                    .font(.system(size: 18, weight: .regular))
                    .foregroundStyle(MonochromeTokens.inkMuted)
            }
        }
        .frame(width: width, height: height)
        .clipShape(RoundedRectangle(cornerRadius: 12, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .strokeBorder(MonochromeTokens.hairlineSubtle, lineWidth: MonochromeTokens.hairlineWidth)
        )
        .task(id: attachment.id) {
            if let cached = AttachmentImageCache.shared.cachedThumbnail(attachmentID: attachment.id) {
                image = cached
                return
            }
            image = await AttachmentImageCache.shared.loadThumbnail(
                attachmentID: attachment.id,
                apiClient: apiClient
            )
        }
    }
}
