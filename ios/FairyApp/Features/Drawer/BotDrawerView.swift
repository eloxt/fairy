import FairyCore
import SwiftUI

/// Minimalist large-avatar left slide-over bot drawer replacing the legacy standalone `HomeView` list.
/// Aligned 1:1 with `fairy-ios-ui-spec-v2-0.md`:
/// - Top bar: 3 floating `40×40pt` buttons (`🔍` global search, filter `Menu`, `+` new bot).
/// - Middle list: single-line `54pt` rows (`40×40pt` frameless 3D `BotAvatarView` `.lookUpRight`,
///   `15.5pt Medium` single-line name, subtle unread indicator; NO 2-line preview, NO timestamps).
/// - Bottom dock: left `SettingsSheet` entry (`36×36pt` real user avatar + nickname),
///   right `ConnectionsSheet` floating `40pt` capsule (up to 3 overlapped `22×22pt r6` OAuth icons + `+`).
public struct BotDrawerView: View {
    @ObservedObject public var session: AppSessionController
    public let safeAreaTop: CGFloat
    public let safeAreaBottom: CGFloat
    public let onSelectBot: (String) -> Void
    public let onOpenSearch: () -> Void
    public let onOpenNewBot: () -> Void
    public let onOpenSettings: () -> Void
    public let onOpenConnections: () -> Void

    @ObservedObject private var userAvatarCache = UserAvatarCache.shared
    @Environment(\.colorScheme) private var colorScheme

    @StateObject private var listHold = ListHold<BotDTO>()
    @State private var isUnreadFilterActive = false
    @State private var collapsedSectionIDs: Set<String> = []
    @State private var pendingDeleteBot: BotDTO?
    @State private var showNewSectionAlert = false
    @State private var newSectionName = ""

    public init(
        session: AppSessionController,
        safeAreaTop: CGFloat,
        safeAreaBottom: CGFloat,
        onSelectBot: @escaping (String) -> Void,
        onOpenSearch: @escaping () -> Void,
        onOpenNewBot: @escaping () -> Void,
        onOpenSettings: @escaping () -> Void,
        onOpenConnections: @escaping () -> Void
    ) {
        self.session = session
        self.safeAreaTop = safeAreaTop
        self.safeAreaBottom = safeAreaBottom
        self.onSelectBot = onSelectBot
        self.onOpenSearch = onOpenSearch
        self.onOpenNewBot = onOpenNewBot
        self.onOpenSettings = onOpenSettings
        self.onOpenConnections = onOpenConnections
    }

    private var localeCode: String {
        session.resolvedBundleCode
    }

    private var displayedBots: [BotDTO] {
        let base = listHold.displayed.isEmpty && !session.bots.isEmpty ? session.bots : listHold.displayed
        guard isUnreadFilterActive else { return base }
        return base.filter {
            $0.unreadCount > 0 || (session.moodSignalsByBotID[$0.id]?.hasPendingApprovalOrQuestion == true)
        }
    }

    private var pinnedBots: [BotDTO] {
        displayedBots
            .filter(\.isPinned)
            .sorted { $0.pinnedOrder < $1.pinnedOrder }
    }

    private var sortedSections: [BotSectionDTO] {
        session.sections.sorted { $0.sortOrder < $1.sortOrder }
    }

    private func unpinnedBots(inSectionID sectionID: String?) -> [BotDTO] {
        displayedBots
            .filter { !$0.isPinned && $0.sectionID == sectionID }
            .sorted { lhs, rhs in
                let lDate = lhs.lastMessageAt ?? lhs.updatedAt
                let rDate = rhs.lastMessageAt ?? rhs.updatedAt
                return lDate > rDate
            }
    }

    private var selectedRowFill: Color {
        colorScheme == .dark
            ? Color(red: 0x2C / 255.0, green: 0x2C / 255.0, blue: 0x2E / 255.0)
            : Color(red: 0xE1 / 255.0, green: 0xE1 / 255.0, blue: 0xE2 / 255.0)
    }

    private var floatingButtonFill: Color {
        colorScheme == .dark
            ? Color(red: 0x1C / 255.0, green: 0x1C / 255.0, blue: 0x1E / 255.0)
            : Color.white
    }

    public var body: some View {
        VStack(spacing: 0) {
            topBar

            if isUnreadFilterActive {
                unreadFilterBanner
            }

            botListBody

            bottomDock
        }
        .background(MonochromeTokens.surfaceGrouped)
        .onAppear {
            listHold.sync(session.bots)
        }
        .onChange(of: session.bots) { _, newBots in
            listHold.sync(newBots)
        }
        .alert(
            FairyL10n.string("drawer.new_section", locale: localeCode),
            isPresented: $showNewSectionAlert
        ) {
            TextField(
                FairyL10n.string("drawer.new_section.placeholder", locale: localeCode),
                text: $newSectionName
            )
            Button(FairyL10n.string("common.cancel", locale: localeCode), role: .cancel) {
                newSectionName = ""
            }
            Button(FairyL10n.string("drawer.new_section.create", locale: localeCode)) {
                let trimmed = newSectionName.trimmingCharacters(in: .whitespacesAndNewlines)
                newSectionName = ""
                guard !trimmed.isEmpty else { return }
                Task {
                    _ = try? await session.createBotSection(name: trimmed)
                }
            }
        }
        .confirmationDialog(
            FairyL10n.string(
                "drawer.delete_bot.title",
                locale: localeCode,
                args: ["name": pendingDeleteBot?.name ?? ""]
            ),
            isPresented: Binding(
                get: { pendingDeleteBot != nil },
                set: { if !$0 { pendingDeleteBot = nil } }
            ),
            titleVisibility: .visible
        ) {
            Button(FairyL10n.string("drawer.delete_bot.confirm", locale: localeCode), role: .destructive) {
                guard let bot = pendingDeleteBot else { return }
                pendingDeleteBot = nil
                Task {
                    try? await session.deleteBot(id: bot.id)
                }
            }
            Button(FairyL10n.string("common.cancel", locale: localeCode), role: .cancel) {
                pendingDeleteBot = nil
            }
        } message: {
            Text(FairyL10n.string("drawer.delete_bot.message", locale: localeCode))
        }
    }

    // MARK: - Top Bar (3 Floating 40×40pt Buttons)

    private var topBar: some View {
        HStack(spacing: 10) {
            Button {
                onOpenSearch()
            } label: {
                Image(systemName: "magnifyingglass")
                    .font(.system(size: 15.5, weight: .medium))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                    .frame(width: 40, height: 40)
                    .background(floatingButtonFill, in: Circle())
                    .overlay(
                        Circle().stroke(MonochromeTokens.hairlineDefault, lineWidth: MonochromeTokens.hairlineWidth)
                    )
                    .shadow(color: Color.black.opacity(colorScheme == .dark ? 0.35 : 0.06), radius: 6, x: 0, y: 2)
            }
            .buttonStyle(FairyPressableButtonStyle())
            .accessibilityLabel(FairyL10n.string("drawer.search", locale: localeCode))

            Spacer(minLength: 0)

            HStack(spacing: 10) {
                Menu {
                    Button {
                        FairyHaptics.selection()
                        withAnimation(MonochromeTokens.interactiveSpring) {
                            isUnreadFilterActive.toggle()
                        }
                    } label: {
                        Label(
                            FairyL10n.string("drawer.unread_only", locale: localeCode),
                            systemImage: isUnreadFilterActive ? "checkmark.circle.fill" : "circle"
                        )
                    }

                    Button {
                        FairyHaptics.selection()
                        Task { await session.markAllBotsRead() }
                    } label: {
                        Label(
                            FairyL10n.string("drawer.mark_all_read", locale: localeCode),
                            systemImage: "envelope.open"
                        )
                    }
                    .disabled(session.totalUnreadCount == 0)

                    Divider()

                    Button {
                        FairyHaptics.selection()
                        newSectionName = ""
                        showNewSectionAlert = true
                    } label: {
                        Label(
                            FairyL10n.string("drawer.new_section", locale: localeCode),
                            systemImage: "folder.badge.plus"
                        )
                    }
                } label: {
                    Image(systemName: "line.3.horizontal.decrease")
                        .font(.system(size: 15, weight: .medium))
                        .foregroundStyle(
                            isUnreadFilterActive ? MonochromeTokens.accentText : MonochromeTokens.inkPrimary
                        )
                        .frame(width: 40, height: 40)
                        .background(
                            isUnreadFilterActive ? MonochromeTokens.accentPrimary : floatingButtonFill,
                            in: Circle()
                        )
                        .overlay(
                            Circle().stroke(
                                isUnreadFilterActive ? Color.clear : MonochromeTokens.hairlineDefault,
                                lineWidth: MonochromeTokens.hairlineWidth
                            )
                        )
                        .shadow(color: Color.black.opacity(colorScheme == .dark ? 0.35 : 0.06), radius: 6, x: 0, y: 2)
                }
                .accessibilityLabel(FairyL10n.string("drawer.filter", locale: localeCode))

                Button {
                    onOpenNewBot()
                } label: {
                    Image(systemName: "plus")
                        .font(.system(size: 16, weight: .semibold))
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                        .frame(width: 40, height: 40)
                        .background(floatingButtonFill, in: Circle())
                        .overlay(
                            Circle().stroke(MonochromeTokens.hairlineDefault, lineWidth: MonochromeTokens.hairlineWidth)
                        )
                        .shadow(color: Color.black.opacity(colorScheme == .dark ? 0.35 : 0.06), radius: 6, x: 0, y: 2)
                }
                .buttonStyle(FairyPressableButtonStyle())
                .accessibilityLabel(FairyL10n.string("bot.new_assistant", locale: localeCode))
            }
        }
        .padding(.horizontal, 14)
        .padding(.top, safeAreaTop + 8)
        .padding(.bottom, 10)
    }

    private var unreadFilterBanner: some View {
        HStack(spacing: 8) {
            Text(FairyL10n.string("drawer.unread_filter.active", locale: localeCode))
                .font(.system(size: 12.5, weight: .medium))
                .foregroundStyle(MonochromeTokens.inkSecondary)
                .lineLimit(1)

            Spacer(minLength: 4)

            Button {
                FairyHaptics.selection()
                withAnimation(MonochromeTokens.interactiveSpring) {
                    isUnreadFilterActive = false
                }
            } label: {
                Text(FairyL10n.string("drawer.unread_filter.clear", locale: localeCode))
                    .font(.system(size: 12.5, weight: .semibold))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
            }
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 7)
        .background(
            MonochromeTokens.surfaceSecondary,
            in: RoundedRectangle(cornerRadius: 10, style: .continuous)
        )
        .padding(.horizontal, 12)
        .padding(.bottom, 8)
        .transition(.opacity.combined(with: .move(edge: .top)))
    }

    // MARK: - Single-Line Large-Avatar Bot List

    private var botListBody: some View {
        ScrollView(showsIndicators: false) {
            LazyVStack(alignment: .leading, spacing: 2) {
                if displayedBots.isEmpty {
                    emptyListState
                } else {
                    if !pinnedBots.isEmpty {
                        sectionHeaderLabel(FairyL10n.string("drawer.pinned", locale: localeCode))
                        ForEach(pinnedBots) { bot in
                            drawerBotRow(bot)
                        }

                        if hasUnpinnedBots {
                            Rectangle()
                                .fill(MonochromeTokens.hairlineSubtle)
                                .frame(height: MonochromeTokens.hairlineWidth)
                                .padding(.horizontal, 16)
                                .padding(.vertical, 8)
                        }
                    }

                    ForEach(sortedSections) { section in
                        let items = unpinnedBots(inSectionID: section.id)
                        if !items.isEmpty {
                            let isCollapsed = collapsedSectionIDs.contains(section.id)
                            collapsibleSectionHeader(title: section.name, isCollapsed: isCollapsed) {
                                withAnimation(MonochromeTokens.interactiveSpring) {
                                    if isCollapsed {
                                        collapsedSectionIDs.remove(section.id)
                                    } else {
                                        collapsedSectionIDs.insert(section.id)
                                    }
                                }
                            }
                            if !isCollapsed {
                                ForEach(items) { bot in
                                    drawerBotRow(bot)
                                }
                            }
                        }
                    }

                    let ungrouped = unpinnedBots(inSectionID: nil)
                    if !ungrouped.isEmpty {
                        ForEach(ungrouped) { bot in
                            drawerBotRow(bot)
                        }
                    }
                }
            }
            .padding(.top, 2)
            .padding(.bottom, 16)
        }
        .background(
            HandWatchOverlay { held in
                listHold.setHeld(held)
            }
        )
    }

    private var hasUnpinnedBots: Bool {
        displayedBots.contains { !$0.isPinned }
    }

    private var emptyListState: some View {
        VStack(spacing: 8) {
            Image(systemName: isUnreadFilterActive ? "checkmark.circle" : "bubble.left.and.bubble.right")
                .font(.system(size: 28))
                .foregroundStyle(MonochromeTokens.inkMuted)
            Text(
                FairyL10n.string(
                    isUnreadFilterActive ? "drawer.empty.unread_title" : "drawer.empty.title",
                    locale: localeCode
                )
            )
            .font(.system(size: 15, weight: .semibold))
            .foregroundStyle(MonochromeTokens.inkSecondary)
            Text(
                FairyL10n.string(
                    isUnreadFilterActive ? "drawer.empty.unread_description" : "drawer.empty.description",
                    locale: localeCode
                )
            )
            .font(.system(size: 13))
            .foregroundStyle(MonochromeTokens.inkMuted)
            .multilineTextAlignment(.center)
        }
        .frame(maxWidth: .infinity)
        .padding(.horizontal, 20)
        .padding(.top, 64)
    }

    private func sectionHeaderLabel(_ title: String) -> some View {
        Text(title)
            .font(.system(size: 12, weight: .semibold))
            .foregroundStyle(MonochromeTokens.inkMuted)
            .padding(.horizontal, 18)
            .padding(.top, 4)
            .padding(.bottom, 4)
    }

    private func collapsibleSectionHeader(title: String, isCollapsed: Bool, onToggle: @escaping () -> Void) -> some View {
        Button {
            FairyHaptics.selection()
            onToggle()
        } label: {
            HStack(spacing: 5) {
                Text(title)
                    .font(.system(size: 12, weight: .semibold))
                    .foregroundStyle(MonochromeTokens.inkMuted)
                    .lineLimit(1)
                Image(systemName: isCollapsed ? "chevron.right" : "chevron.down")
                    .font(.system(size: 10, weight: .semibold))
                    .foregroundStyle(MonochromeTokens.inkMuted)
                Spacer(minLength: 0)
            }
            .padding(.horizontal, 18)
            .padding(.top, 10)
            .padding(.bottom, 4)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
    }

    private func drawerBotRow(_ bot: BotDTO) -> some View {
        let isSelected = session.activeBotID == bot.id
        let unread = max(0, bot.unreadCount)
        let hasPending = session.moodSignalsByBotID[bot.id]?.hasPendingApprovalOrQuestion == true

        return Button {
            onSelectBot(bot.id)
        } label: {
            HStack(spacing: 12) {
                BotAvatarView(
                    bot: bot,
                    size: 40,
                    canvasSize: 44,
                    slot: .staticOnly,
                    restPose: .lookUpRight
                )

                Text(bot.name)
                    .font(.system(size: 15.5, weight: .medium))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                    .lineLimit(1)
                    .truncationMode(.tail)

                Spacer(minLength: 6)

                if unread > 0 {
                    if unread <= 99 {
                        Text("\(unread)")
                            .font(.system(size: 11, weight: .semibold))
                            .monospacedDigit()
                            .foregroundStyle(MonochromeTokens.accentText)
                            .padding(.horizontal, 6)
                            .frame(minWidth: 18)
                            .frame(height: 18)
                            .background(MonochromeTokens.accentPrimary, in: Capsule())
                    } else {
                        Text("99+")
                            .font(.system(size: 11, weight: .semibold))
                            .monospacedDigit()
                            .foregroundStyle(MonochromeTokens.accentText)
                            .padding(.horizontal, 6)
                            .frame(minWidth: 22)
                            .frame(height: 18)
                            .background(MonochromeTokens.accentPrimary, in: Capsule())
                    }
                } else if hasPending {
                    Circle()
                        .fill(MonochromeTokens.semanticWarning)
                        .frame(width: 8, height: 8)
                }
            }
            .padding(.horizontal, 10)
            .frame(height: 54)
            .background(
                RoundedRectangle(cornerRadius: 15, style: .continuous)
                    .fill(isSelected ? selectedRowFill : Color.clear)
            )
            .contentShape(RoundedRectangle(cornerRadius: 15, style: .continuous))
        }
        .buttonStyle(.plain)
        .padding(.horizontal, 10)
        .contextMenu {
            Button {
                Task { await session.togglePinBot(bot) }
            } label: {
                Label(
                    FairyL10n.string(bot.isPinned ? "drawer.unpin" : "drawer.pin", locale: localeCode),
                    systemImage: bot.isPinned ? "pin.slash" : "pin"
                )
            }

            if bot.unreadCount > 0 {
                Button {
                    Task { await session.markBotRead(bot) }
                } label: {
                    Label(
                        FairyL10n.string("drawer.mark_read", locale: localeCode),
                        systemImage: "checkmark.circle"
                    )
                }
            }

            if !sortedSections.isEmpty {
                Menu(FairyL10n.string("drawer.move_to_section", locale: localeCode)) {
                    Button(FairyL10n.string("drawer.ungrouped", locale: localeCode)) {
                        Task { await session.moveBot(bot, toSectionID: nil) }
                    }
                    ForEach(sortedSections) { section in
                        Button(section.name) {
                            Task { await session.moveBot(bot, toSectionID: section.id) }
                        }
                    }
                }
            }

            if !bot.isDefault {
                Divider()
                Button(role: .destructive) {
                    pendingDeleteBot = bot
                } label: {
                    Label(
                        FairyL10n.string("drawer.delete_bot", locale: localeCode),
                        systemImage: "trash"
                    )
                }
            }
        }
    }

    // MARK: - Bottom Dock (Profile Settings + Floating Connections Capsule)

    private var bottomDock: some View {
        VStack(spacing: 0) {
            LinearGradient(
                colors: [
                    MonochromeTokens.surfaceGrouped.opacity(0),
                    MonochromeTokens.surfaceGrouped,
                ],
                startPoint: .top,
                endPoint: .bottom
            )
            .frame(height: 16)
            .allowsHitTesting(false)

            HStack(spacing: 10) {
                Button {
                    onOpenSettings()
                } label: {
                    HStack(spacing: 10) {
                        userAvatarCircle

                        Text(userNickname)
                            .font(.system(size: 14.5, weight: .medium))
                            .foregroundStyle(MonochromeTokens.inkPrimary)
                            .lineLimit(1)
                            .truncationMode(.tail)
                    }
                    .frame(minHeight: 44, alignment: .leading)
                    .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .accessibilityLabel(FairyL10n.string("drawer.profile_entry", locale: localeCode))

                Spacer(minLength: 4)

                connectionsCapsuleButton
            }
            .padding(.horizontal, 14)
            .padding(.top, 2)
            .padding(.bottom, max(safeAreaBottom, 12))
            .background(MonochromeTokens.surfaceGrouped)
        }
    }

    private var userNickname: String {
        if let nick = session.currentUser?.nickname.trimmingCharacters(in: .whitespacesAndNewlines),
           !nick.isEmpty {
            return nick
        }
        return FairyL10n.string("drawer.default_user", locale: localeCode)
    }

    private var userAvatarCircle: some View {
        let _ = userAvatarCache.revision
        return Group {
            if let image = userAvatarCache.image {
                Image(uiImage: image)
                    .resizable()
                    .interpolation(.high)
                    .scaledToFill()
                    .frame(width: 36, height: 36)
                    .clipShape(Circle())
            } else {
                ZStack {
                    Circle()
                        .fill(MonochromeTokens.surfaceSecondary)
                    if let initial = ConnectorIconCache.fallbackInitial(for: session.currentUser?.nickname) {
                        Text(initial)
                            .font(.system(size: 14, weight: .semibold))
                            .foregroundStyle(MonochromeTokens.inkPrimary)
                    } else {
                        Image(systemName: "person.fill")
                            .font(.system(size: 14, weight: .medium))
                            .foregroundStyle(MonochromeTokens.inkSecondary)
                    }
                }
                .frame(width: 36, height: 36)
            }
        }
        .overlay(
            Circle().stroke(MonochromeTokens.hairlineSubtle, lineWidth: MonochromeTokens.hairlineWidth)
        )
    }

    private var connectionsCapsuleButton: some View {
        let connected = Array(session.connectedOAuthApps.prefix(3))
        return Button {
            onOpenConnections()
        } label: {
            HStack(spacing: connected.isEmpty ? 5 : 6) {
                if connected.isEmpty {
                    Image(systemName: "square.grid.2x2")
                        .font(.system(size: 15, weight: .medium))
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                    Image(systemName: "plus")
                        .font(.system(size: 13, weight: .medium))
                        .foregroundStyle(MonochromeTokens.inkSecondary)
                } else {
                    HStack(spacing: -6) {
                        ForEach(connected) { app in
                            ConnectorIconBadge(
                                iconURL: app.iconURL,
                                displayName: app.name,
                                size: 22,
                                cornerRadius: 6,
                                client: session.apiClient
                            )
                            .overlay(
                                RoundedRectangle(cornerRadius: 6, style: .continuous)
                                    .stroke(floatingButtonFill, lineWidth: 1.5)
                            )
                        }
                    }
                    Image(systemName: "plus")
                        .font(.system(size: 14, weight: .medium))
                        .foregroundStyle(MonochromeTokens.inkSecondary)
                }
            }
            .padding(.horizontal, 11)
            .frame(height: 40)
            .background(floatingButtonFill, in: Capsule())
            .overlay(
                Capsule().stroke(MonochromeTokens.hairlineDefault, lineWidth: MonochromeTokens.hairlineWidth)
            )
            .shadow(color: Color.black.opacity(colorScheme == .dark ? 0.35 : 0.06), radius: 6, x: 0, y: 2)
        }
        .buttonStyle(FairyPressableButtonStyle())
        .accessibilityLabel(FairyL10n.string("drawer.connections_entry", locale: localeCode))
    }
}
