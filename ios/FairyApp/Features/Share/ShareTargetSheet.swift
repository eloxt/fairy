import FairyCore
import SwiftUI
import UIKit

/// Native Bot selection sheet presented when a `FairyShare` App Group batch arrives (`fairy-ios-ui-spec-v1-0.md` §三.4, AC-16).
///
/// - Compact top preview card (`Radius 14`, `Padding(12, 14)`, max height `112pt`)
/// - Pinned & Recent Bots list with `38pt` static cached 3D avatars + `.searchable`
/// - Selecting a Bot strictly pre-fills its composer (NEVER auto-sends).
public struct ShareTargetSheet: View {
    @ObservedObject public var session: AppSessionController
    public let batch: ResolvedShareBatch

    @State private var searchText: String = ""
    @State private var imageThumbnails: [String: UIImage] = [:]

    public init(session: AppSessionController, batch: ResolvedShareBatch) {
        self.session = session
        self.batch = batch
    }

    private var filteredBots: [BotDTO] {
        let query = searchText.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard !query.isEmpty else { return session.bots }
        return session.bots.filter { bot in
            bot.name.lowercased().contains(query)
                || bot.lastMessagePreview.lowercased().contains(query)
        }
    }

    private var pinnedBots: [BotDTO] {
        filteredBots
            .filter(\.isPinned)
            .sorted { a, b in
                if a.pinnedOrder != b.pinnedOrder { return a.pinnedOrder < b.pinnedOrder }
                return (a.lastMessageAt ?? a.updatedAt) > (b.lastMessageAt ?? b.updatedAt)
            }
    }

    private var recentBots: [BotDTO] {
        filteredBots
            .filter { !$0.isPinned }
            .sorted { a, b in
                let dA = a.lastMessageAt ?? a.updatedAt
                let dB = b.lastMessageAt ?? b.updatedAt
                if dA != dB { return dA > dB }
                return a.sortOrder < b.sortOrder
            }
    }

    private var textAndURLItems: [SharePayloadItem] {
        batch.manifest.items.filter { $0.kind == .text || $0.kind == .url }
    }

    private var imageFileItems: [SharePayloadItem] {
        batch.manifest.items.filter {
            $0.kind == .file && ($0.mimeType?.lowercased().hasPrefix("image/") ?? false)
        }
    }

    private var documentFileItems: [SharePayloadItem] {
        batch.manifest.items.filter {
            $0.kind == .file && !($0.mimeType?.lowercased().hasPrefix("image/") ?? false)
        }
    }

    private var previewDisplayText: String {
        textAndURLItems.compactMap { item in
            switch item.kind {
            case .text: return item.text
            case .url: return item.urlString
            case .file: return nil
            }
        }
        .joined(separator: "\n")
    }

    private var previewDomainSubtitle: String? {
        guard let urlStr = batch.manifest.items.first(where: { $0.kind == .url })?.urlString,
              let host = URL(string: urlStr)?.host,
              !host.isEmpty else {
            return nil
        }
        return host
    }

    private var localeCode: String { session.resolvedBundleCode }

    public var body: some View {
        NavigationStack {
            List {
                Section {
                    previewCard
                        .listRowInsets(EdgeInsets(top: 8, leading: 16, bottom: 8, trailing: 16))
                        .listRowBackground(Color.clear)
                }

                if !pinnedBots.isEmpty {
                    Section(FairyL10n.string("share.section.pinned", locale: localeCode)) {
                        ForEach(pinnedBots) { bot in
                            botRow(bot)
                        }
                    }
                }

                if !recentBots.isEmpty {
                    Section(FairyL10n.string("share.section.recent", locale: localeCode)) {
                        ForEach(recentBots) { bot in
                            botRow(bot)
                        }
                    }
                }

                if pinnedBots.isEmpty && recentBots.isEmpty {
                    Section {
                        ContentUnavailableView(
                            FairyL10n.string("share.empty.title", locale: localeCode),
                            systemImage: "magnifyingglass",
                            description: Text(FairyL10n.string("share.empty.description", locale: localeCode))
                        )
                        .listRowBackground(Color.clear)
                    }
                }
            }
            .listStyle(.insetGrouped)
            .navigationTitle(FairyL10n.string("share.title", locale: localeCode))
            .navigationBarTitleDisplayMode(.inline)
            .searchable(text: $searchText, prompt: FairyL10n.string("share.search_prompt", locale: localeCode))
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button(FairyL10n.string("common.cancel", locale: localeCode)) {
                        session.dismissActiveShareBatch(deleteBatch: true)
                    }
                }
            }
            .task(id: batch.manifest.batchID) {
                await loadPreviewThumbnails()
            }
        }
    }

    private var previewCard: some View {
        VStack(alignment: .leading, spacing: 8) {
            if !imageFileItems.isEmpty {
                HStack(spacing: 8) {
                    ForEach(Array(imageFileItems.prefix(4).enumerated()), id: \.offset) { _, item in
                        let rel = item.relativeFilePath ?? ""
                        ZStack {
                            RoundedRectangle(cornerRadius: 10, style: .continuous)
                                .fill(MonochromeTokens.surfaceSecondary)
                            if let thumb = imageThumbnails[rel] {
                                Image(uiImage: thumb)
                                    .resizable()
                                    .scaledToFill()
                                    .frame(width: 52, height: 52)
                                    .clipped()
                            } else {
                                Image(systemName: "photo")
                                    .font(.system(size: 16))
                                    .foregroundStyle(MonochromeTokens.inkMuted)
                            }
                        }
                        .frame(width: 52, height: 52)
                        .clipShape(RoundedRectangle(cornerRadius: 10, style: .continuous))
                    }

                    if imageFileItems.count > 4 {
                        Text("+\(imageFileItems.count - 4)")
                            .font(.system(size: 13, weight: .semibold).monospacedDigit())
                            .foregroundStyle(MonochromeTokens.inkSecondary)
                            .frame(width: 44, height: 52)
                            .background(
                                RoundedRectangle(cornerRadius: 10, style: .continuous)
                                    .fill(MonochromeTokens.surfaceSecondary)
                            )
                    }
                    Spacer(minLength: 0)
                }
            }

            if !previewDisplayText.isEmpty {
                Text(previewDisplayText)
                    .font(.system(size: 14, weight: .regular))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                    .lineLimit(imageFileItems.isEmpty ? 3 : 1)
                    .multilineTextAlignment(.leading)

                if let domain = previewDomainSubtitle {
                    HStack(spacing: 4) {
                        Image(systemName: "link")
                            .font(.system(size: 11))
                        Text(domain)
                            .font(.system(size: 12))
                            .lineLimit(1)
                    }
                    .foregroundStyle(MonochromeTokens.inkMuted)
                }
            }

            if !documentFileItems.isEmpty {
                HStack(spacing: 8) {
                    Image(systemName: "doc.fill")
                        .font(.system(size: 14))
                        .foregroundStyle(MonochromeTokens.inkSecondary)

                    Text(documentFileItems.compactMap(\.filename).prefix(2).joined(separator: localeCode == "zh-Hans" ? "、" : ", "))
                        .font(.system(size: 13, weight: .medium))
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                        .lineLimit(2)

                    Spacer(minLength: 4)

                    if documentFileItems.count > 2 {
                        Text(
                            FairyL10n.string(
                                "share.more_files",
                                locale: localeCode,
                                args: ["count": "\(documentFileItems.count - 2)"]
                            )
                        )
                            .font(.system(size: 11, weight: .medium).monospacedDigit())
                            .foregroundStyle(MonochromeTokens.inkSecondary)
                            .padding(.horizontal, 8)
                            .padding(.vertical, 3)
                            .background(Capsule().fill(MonochromeTokens.surfaceSecondary))
                    } else if documentFileItems.count == 2 {
                        Text(
                            FairyL10n.string(
                                "share.total_files",
                                locale: localeCode,
                                args: ["count": "2"]
                            )
                        )
                            .font(.system(size: 11, weight: .medium).monospacedDigit())
                            .foregroundStyle(MonochromeTokens.inkSecondary)
                            .padding(.horizontal, 8)
                            .padding(.vertical, 3)
                            .background(Capsule().fill(MonochromeTokens.surfaceSecondary))
                    }
                }
            }
        }
        .padding(.vertical, 12)
        .padding(.horizontal, 14)
        .frame(maxWidth: .infinity, maxHeight: 112, alignment: .leading)
        .background(
            RoundedRectangle(cornerRadius: 14, style: .continuous)
                .fill(MonochromeTokens.surfaceElevated)
        )
        .overlay(
            RoundedRectangle(cornerRadius: 14, style: .continuous)
                .strokeBorder(MonochromeTokens.hairlineSubtle, lineWidth: MonochromeTokens.hairlineWidth)
        )
    }

    private func botRow(_ bot: BotDTO) -> some View {
        Button {
            FairyHaptics.selection()
            session.selectShareTargetBot(botID: bot.id)
        } label: {
            HStack(spacing: 12) {
                BotAvatarView(bot: bot, size: 38, slot: .staticOnly, restPose: .lookUpRight)

                VStack(alignment: .leading, spacing: 2) {
                    Text(bot.name)
                        .font(.system(size: 16, weight: .medium))
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                        .lineLimit(1)

                    if !bot.lastMessagePreview.isEmpty {
                        Text(bot.lastMessagePreview)
                            .font(.system(size: 13))
                            .foregroundStyle(MonochromeTokens.inkMuted)
                            .lineLimit(1)
                    }
                }

                Spacer()

                Image(systemName: "chevron.right")
                    .font(.system(size: 12, weight: .semibold))
                    .foregroundStyle(MonochromeTokens.inkMuted)
            }
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
    }

    private func loadPreviewThumbnails() async {
        for item in imageFileItems.prefix(4) {
            guard let rel = item.relativeFilePath,
                  let fileURL = batch.fileURLsByRelativePath[rel] else { continue }
            if let thumb = await AttachmentThumbnailGenerator.generateThumbnailAsync(
                from: fileURL,
                maxPixelSize: 160
            ) {
                imageThumbnails[rel] = thumb
            }
        }
    }
}
