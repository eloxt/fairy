import FairyCore
import SwiftUI

/// Collapsible agent task progress checklist bar (`TodoWrite`).
public struct TodoBarView: View {
    public let items: [TodoItemDTO]
    @State private var isExpanded = false

    public init(items: [TodoItemDTO]) {
        self.items = items
    }

    private var completedCount: Int {
        items.filter { $0.status == .completed }.count
    }

    private var activeItem: TodoItemDTO? {
        items.first(where: { $0.status == .inProgress })
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            Button {
                FairyHaptics.selection()
                withAnimation(MonochromeTokens.interactiveSpring) {
                    isExpanded.toggle()
                }
            } label: {
                HStack(spacing: 8) {
                    Image(systemName: completedCount == items.count ? "checkmark.circle.fill" : "checklist")
                        .font(.system(size: 13, weight: .semibold))
                        .foregroundStyle(
                            completedCount == items.count ? MonochromeTokens.semanticSuccess : MonochromeTokens.inkPrimary
                        )

                    Text(headerTitle)
                        .font(.system(size: 13, weight: .medium))
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                        .lineLimit(1)

                    Spacer(minLength: 6)

                    Text("\(completedCount)/\(items.count)")
                        .font(.system(size: 12, weight: .medium))
                        .monospacedDigit()
                        .foregroundStyle(MonochromeTokens.inkMuted)

                    Image(systemName: isExpanded ? "chevron.up" : "chevron.down")
                        .font(.system(size: 11, weight: .semibold))
                        .foregroundStyle(MonochromeTokens.inkMuted)
                }
                .padding(.horizontal, 12)
                .padding(.vertical, 9)
            }
            .buttonStyle(.plain)

            if isExpanded {
                Rectangle()
                    .fill(MonochromeTokens.hairlineSubtle)
                    .frame(height: MonochromeTokens.hairlineWidth)

                VStack(alignment: .leading, spacing: 7) {
                    ForEach(items) { item in
                        HStack(alignment: .top, spacing: 8) {
                            statusIcon(for: item.status)
                                .padding(.top, 2)
                            Text(item.status == .inProgress ? (item.activeForm ?? item.title) : item.title)
                                .font(.system(size: 13, weight: item.status == .inProgress ? .medium : .regular))
                                .foregroundStyle(item.status == .completed ? MonochromeTokens.inkMuted : MonochromeTokens.inkPrimary)
                                .strikethrough(item.status == .completed)
                        }
                    }
                }
                .padding(12)
            }
        }
        .fairyCardSurface(cornerRadius: 12)
    }

    private var headerTitle: String {
        if let activeItem {
            return activeItem.activeForm ?? activeItem.title
        }
        let locale = FairyLanguageStore.shared.resolvedBundleCode
        if completedCount == items.count {
            return FairyL10n.string("chat.todo.all_done", locale: locale)
        }
        return FairyL10n.string("chat.todo.progress", locale: locale)
    }

    @ViewBuilder
    private func statusIcon(for status: TodoItemStatus) -> some View {
        switch status {
        case .completed:
            Image(systemName: "checkmark.circle.fill")
                .font(.system(size: 12))
                .foregroundStyle(MonochromeTokens.semanticSuccess)
        case .inProgress:
            Image(systemName: "circle.dotted")
                .font(.system(size: 12))
                .foregroundStyle(MonochromeTokens.inkPrimary)
        case .pending, .unknown:
            Image(systemName: "circle")
                .font(.system(size: 12))
                .foregroundStyle(MonochromeTokens.inkMuted)
        }
    }
}
