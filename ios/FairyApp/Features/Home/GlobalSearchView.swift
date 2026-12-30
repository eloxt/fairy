import FairyCore
import SwiftUI

/// Global message search sheet powered by `GET /v1/search/messages`.
/// Tapping a hit jumps directly into that Bot's conversation anchored at `around_seq`.
public struct GlobalSearchView: View {
    @ObservedObject public var session: AppSessionController
    public let onSelectHit: (_ botID: String, _ seq: Int64) -> Void

    @Environment(\.dismiss) private var dismiss
    @State private var query = ""
    @State private var hits: [MessageSearchHitDTO] = []
    @State private var isSearching = false
    @State private var errorMessage: String?
    @State private var searchTask: Task<Void, Never>?

    public init(
        session: AppSessionController,
        onSelectHit: @escaping (_ botID: String, _ seq: Int64) -> Void
    ) {
        self.session = session
        self.onSelectHit = onSelectHit
    }

    private var localeCode: String { session.resolvedBundleCode }

    public var body: some View {
        NavigationStack {
            Group {
                if query.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                    ContentUnavailableView(
                        FairyL10n.string("search.empty.title", locale: localeCode),
                        systemImage: "magnifyingglass",
                        description: Text(FairyL10n.string("search.empty.description", locale: localeCode))
                    )
                } else if isSearching && hits.isEmpty {
                    ProgressView(FairyL10n.string("search.loading", locale: localeCode))
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                } else if let errorMessage {
                    ContentUnavailableView(
                        FairyL10n.string("search.failed", locale: localeCode),
                        systemImage: "exclamationmark.triangle",
                        description: Text(errorMessage)
                    )
                } else if hits.isEmpty {
                    ContentUnavailableView.search(text: query)
                } else {
                    List(hits, id: \.message.id) { hit in
                        Button {
                            FairyHaptics.selection()
                            dismiss()
                            onSelectHit(hit.message.botID, hit.message.seq)
                        } label: {
                            hitRow(hit)
                        }
                        .buttonStyle(.plain)
                    }
                    .listStyle(.insetGrouped)
                }
            }
            .background(MonochromeTokens.surfaceGrouped.ignoresSafeArea())
            .navigationTitle(FairyL10n.string("search.title", locale: localeCode))
            .navigationBarTitleDisplayMode(.inline)
            .searchable(
                text: $query,
                placement: .navigationBarDrawer(displayMode: .always),
                prompt: FairyL10n.string("search.prompt", locale: localeCode)
            )
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) {
                    Button(FairyL10n.string("common.close", locale: localeCode)) { dismiss() }
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                }
            }
            .onChange(of: query) { _, newValue in
                scheduleSearch(newValue)
            }
            .onDisappear {
                searchTask?.cancel()
            }
        }
    }

    private func hitRow(_ hit: MessageSearchHitDTO) -> some View {
        let matchedBot = session.bots.first(where: { $0.id == hit.message.botID })
        return HStack(alignment: .top, spacing: 11) {
            BotAvatarView(
                shape: matchedBot?.normalizedShape ?? .clover,
                color: matchedBot?.normalizedColor ?? .graphite,
                size: 34,
                canvasSize: 38,
                slot: .staticOnly,
                restPose: .lookUpRight
            )

            VStack(alignment: .leading, spacing: 4) {
                HStack {
                    Text(hit.botName)
                        .font(.system(size: 14.5, weight: .semibold))
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                    Spacer()
                    Text(ChatTimelineHelper.formattedTimestamp(hit.message.createdAt))
                        .font(.system(size: 11.5))
                        .monospacedDigit()
                        .foregroundStyle(MonochromeTokens.inkMuted)
                }
                Text(hit.snippet.isEmpty ? hit.message.content : hit.snippet)
                    .font(.system(size: 13.5))
                    .foregroundStyle(MonochromeTokens.inkSecondary)
                    .lineLimit(2)
            }
        }
        .padding(.vertical, 3)
    }

    private func scheduleSearch(_ raw: String) {
        searchTask?.cancel()
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else {
            hits = []
            errorMessage = nil
            isSearching = false
            return
        }

        searchTask = Task {
            try? await Task.sleep(nanoseconds: 250_000_000)
            guard !Task.isCancelled else { return }
            isSearching = true
            errorMessage = nil
            do {
                guard let client = session.apiClient else { return }
                let resp = try await client.searchMessages(query: trimmed, limit: 40)
                if !Task.isCancelled {
                    hits = resp.hits
                }
            } catch {
                if !Task.isCancelled {
                    errorMessage = FairyErrorLocalizer.localize(error, locale: localeCode)
                }
            }
            isSearching = false
        }
    }
}
