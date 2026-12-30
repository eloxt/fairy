import FairyCore
import SwiftUI

/// Primary Home Bot list (`fairy-ios-ui-spec-v1-0.md` §三.1):
/// - Nav bar: left `32×32` user avatar (opens `SettingsSheet`), center `Fairy`, right Search + `+` (`NewBotSheet`)
/// - 3 sections: collapsible pinned grid (`CenteredPinnedGridLayout`), collapsible custom sections, ungrouped list
/// - `68pt` rows with `42pt` static 3D avatar, adaptive single-line summary, `tnum` timestamp, `accentPrimary` unread capsule
/// - Swipe & context actions (strictly NEVER allow deleting `bot.isDefault`)
/// - `ListHold` touch-freeze reordering protection.
public struct HomeView: View {
    @ObservedObject public var session: AppSessionController
    @StateObject private var botListHold = ListHold<BotDTO>()

    @State private var showSettings = false
    @State private var showSearch = false
    @State private var showNewBot = false
    @State private var isPinnedCollapsed = false
    @State private var collapsedSectionIDs: Set<String> = []
    @State private var pendingDeleteBot: BotDTO?
    @State private var userAvatarImage: UIImage?

    public init(session: AppSessionController) {
        self.session = session
    }

    private var displayedBots: [BotDTO] {
        botListHold.displayed
    }

    private var pinnedBots: [BotDTO] {
        displayedBots
            .filter(\.isPinned)
            .sorted { a, b in
                if a.pinnedOrder != b.pinnedOrder { return a.pinnedOrder < b.pinnedOrder }
                return (a.lastMessageAt ?? a.updatedAt) > (b.lastMessageAt ?? b.updatedAt)
            }
    }

    private var sortedSections: [BotSectionDTO] {
        session.sections.sorted { $0.sortOrder < $1.sortOrder }
    }

    private func bots(inSection sectionID: String) -> [BotDTO] {
        displayedBots
            .filter { !$0.isPinned && $0.sectionID == sectionID }
            .sorted(by: sortByRecent)
    }

    private var ungroupedBots: [BotDTO] {
        let validSectionIDs = Set(session.sections.map(\.id))
        return displayedBots
            .filter { bot in
                guard !bot.isPinned else { return false }
                guard let sid = bot.sectionID, !sid.isEmpty else { return true }
                return !validSectionIDs.contains(sid)
            }
            .sorted(by: sortByRecent)
    }

    private func sortByRecent(_ a: BotDTO, _ b: BotDTO) -> Bool {
        let dateA = a.lastMessageAt ?? a.updatedAt
        let dateB = b.lastMessageAt ?? b.updatedAt
        if dateA != dateB { return dateA > dateB }
        return a.sortOrder < b.sortOrder
    }

    public var body: some View {
        NavigationStack(path: $session.navigationPath) {
            List {
                if !pinnedBots.isEmpty {
                    Section {
                        if !isPinnedCollapsed {
                            CenteredPinnedGridLayout(minItemWidth: 76, horizontalSpacing: 8, verticalSpacing: 12) {
                                ForEach(pinnedBots) { bot in
                                    pinnedTile(bot)
                                }
                            }
                            .padding(.vertical, 6)
                            .listRowInsets(EdgeInsets(top: 6, leading: 12, bottom: 6, trailing: 12))
                        }
                    } header: {
                        collapsibleSectionHeader(title: "置顶", isCollapsed: isPinnedCollapsed) {
                            withAnimation(MonochromeTokens.interactiveSpring) {
                                isPinnedCollapsed.toggle()
                            }
                        }
                    }
                }

                ForEach(sortedSections) { section in
                    let sectionBots = bots(inSection: section.id)
                    if !sectionBots.isEmpty {
                        let collapsed = collapsedSectionIDs.contains(section.id)
                        Section {
                            if !collapsed {
                                ForEach(sectionBots) { bot in
                                    botListRow(bot)
                                }
                            }
                        } header: {
                            collapsibleSectionHeader(title: section.name, isCollapsed: collapsed) {
                                withAnimation(MonochromeTokens.interactiveSpring) {
                                    if collapsed {
                                        collapsedSectionIDs.remove(section.id)
                                    } else {
                                        collapsedSectionIDs.insert(section.id)
                                    }
                                }
                            }
                        }
                    }
                }

                if !ungroupedBots.isEmpty {
                    Section {
                        ForEach(ungroupedBots) { bot in
                            botListRow(bot)
                        }
                    } header: {
                        if !pinnedBots.isEmpty || !sortedSections.isEmpty {
                            Text("全部对话")
                                .font(.system(size: 12.5, weight: .semibold))
                                .foregroundStyle(MonochromeTokens.inkMuted)
                                .textCase(nil)
                        }
                    }
                }

                if displayedBots.isEmpty && !session.isBootstrapping {
                    Section {
                        ContentUnavailableView(
                            "暂无助手",
                            systemImage: "bubble.left.and.bubble.right",
                            description: Text("点击右上角 + 创建你的第一个 AI 助手")
                        )
                        .listRowBackground(Color.clear)
                    }
                }
            }
            .listStyle(.insetGrouped)
            .scrollContentBackground(.hidden)
            .background(MonochromeTokens.surfaceGrouped.ignoresSafeArea())
            .overlay {
                HandWatchOverlay { held in
                    botListHold.setHeld(held)
                }
            }
            .refreshable {
                await session.refreshBotsAndSections()
                await session.refreshOnlineDesktopDevices()
            }
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarLeading) {
                    Button {
                        FairyHaptics.selection()
                        showSettings = true
                    } label: {
                        userAvatarView
                    }
                    .buttonStyle(FairyPressableButtonStyle())
                    .accessibilityLabel("个人与设置")
                }

                ToolbarItem(placement: .principal) {
                    Text("Fairy")
                        .font(.system(size: 17, weight: .semibold))
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                }

                ToolbarItemGroup(placement: .topBarTrailing) {
                    Button {
                        FairyHaptics.selection()
                        showSearch = true
                    } label: {
                        Image(systemName: "magnifyingglass")
                            .font(.system(size: 15.5, weight: .medium))
                            .foregroundStyle(MonochromeTokens.inkPrimary)
                    }
                    .accessibilityLabel("搜索消息")

                    Button {
                        FairyHaptics.selection()
                        showNewBot = true
                    } label: {
                        Image(systemName: "plus")
                            .font(.system(size: 16, weight: .semibold))
                            .foregroundStyle(MonochromeTokens.inkPrimary)
                    }
                    .accessibilityLabel("新建助手")
                }
            }
            .navigationDestination(for: String.self) { botID in
                ChatView(session: session, botID: botID)
            }
        }
        .sheet(isPresented: $showSettings) {
            SettingsSheet(session: session) { updatedImage in
                userAvatarImage = updatedImage
            }
        }
        .sheet(isPresented: $showSearch) {
            GlobalSearchView(session: session) { botID, seq in
                session.pendingTargetAroundSeq[botID] = seq
                session.navigationPath = [botID]
            }
        }
        .sheet(isPresented: $showNewBot) {
            NewBotSheet(session: session) { created in
                session.navigationPath = [created.id]
            }
        }
        .sheet(
            isPresented: Binding(
                get: { session.activeShareBatch != nil },
                set: { presented in
                    if !presented, session.activeShareBatch != nil {
                        session.dismissActiveShareBatch(deleteBatch: true)
                    }
                }
            )
        ) {
            if let batch = session.activeShareBatch {
                ShareTargetSheet(session: session, batch: batch)
            }
        }
        .confirmationDialog(
            "删除助手「\(pendingDeleteBot?.name ?? "")」？",
            isPresented: Binding(
                get: { pendingDeleteBot != nil },
                set: { if !$0 { pendingDeleteBot = nil } }
            ),
            titleVisibility: .visible
        ) {
            Button("删除助手及全部消息", role: .destructive) {
                if let target = pendingDeleteBot {
                    Task {
                        try? await session.deleteBot(id: target.id)
                        FairyHaptics.warning()
                    }
                }
                pendingDeleteBot = nil
            }
            Button("取消", role: .cancel) {
                pendingDeleteBot = nil
            }
        } message: {
            Text("该助手的对话记录与专属配置将被永久删除，此操作不可恢复。")
        }
        .onAppear {
            botListHold.sync(session.bots)
            loadUserAvatarIfNeeded()
        }
        .onChange(of: session.bots) { _, newBots in
            botListHold.sync(newBots)
        }
        .onChange(of: session.currentUser?.avatarUpdatedAt) { _, _ in
            loadUserAvatarIfNeeded()
        }
    }

    // MARK: - Subviews

    private var userAvatarView: some View {
        Group {
            if let userAvatarImage {
                Image(uiImage: userAvatarImage)
                    .resizable()
                    .scaledToFill()
            } else {
                let initial = String((session.currentUser?.nickname.isEmpty == false
                    ? session.currentUser!.nickname
                    : (session.currentUser?.email ?? "F")).prefix(1)).uppercased()
                Text(initial)
                    .font(.system(size: 13.5, weight: .semibold))
                    .foregroundStyle(MonochromeTokens.accentText)
                    .frame(width: 32, height: 32)
                    .background(MonochromeTokens.accentPrimary)
            }
        }
        .frame(width: 32, height: 32)
        .clipShape(Circle())
        .overlay(Circle().strokeBorder(MonochromeTokens.hairlineDefault, lineWidth: MonochromeTokens.hairlineWidth))
    }

    private func collapsibleSectionHeader(title: String, isCollapsed: Bool, onToggle: @escaping () -> Void) -> some View {
        Button(action: onToggle) {
            HStack(spacing: 5) {
                Text(title)
                    .font(.system(size: 12.5, weight: .semibold))
                    .foregroundStyle(MonochromeTokens.inkMuted)
                Image(systemName: isCollapsed ? "chevron.right" : "chevron.down")
                    .font(.system(size: 10, weight: .semibold))
                    .foregroundStyle(MonochromeTokens.inkMuted)
                Spacer()
            }
            .textCase(nil)
        }
        .buttonStyle(.plain)
    }

    private func pinnedTile(_ bot: BotDTO) -> some View {
        Button {
            FairyHaptics.selection()
            session.navigationPath = [bot.id]
        } label: {
            VStack(spacing: 5) {
                ZStack(alignment: .topTrailing) {
                    BotAvatarView(
                        bot: bot,
                        size: 54,
                        canvasSize: 60,
                        slot: .interactiveList(radius: 64),
                        restPose: .lookUpRight,
                        signals: session.moodSignalsByBotID[bot.id] ?? BotAvatarMoodSignals()
                    )
                    if bot.unreadCount > 0 {
                        unreadCapsule(bot.unreadCount)
                            .offset(x: 4, y: -2)
                    }
                }
                Text(bot.name)
                    .font(.system(size: 12.5, weight: .medium))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                    .lineLimit(1)
                    .truncationMode(.tail)
            }
            .frame(maxWidth: .infinity)
        }
        .buttonStyle(FairyPressableButtonStyle())
        .contextMenu {
            botContextMenuItems(bot)
        }
    }

    private func botListRow(_ bot: BotDTO) -> some View {
        Button {
            FairyHaptics.selection()
            session.navigationPath = [bot.id]
        } label: {
            HStack(spacing: 12) {
                BotAvatarView(
                    bot: bot,
                    size: 42,
                    canvasSize: 46,
                    slot: .interactiveList(radius: 64),
                    restPose: .lookUpRight,
                    signals: session.moodSignalsByBotID[bot.id] ?? BotAvatarMoodSignals()
                )

                VStack(alignment: .leading, spacing: 4) {
                    HStack(alignment: .firstTextBaseline, spacing: 6) {
                        Text(bot.name)
                            .font(.system(size: 15.5, weight: .semibold))
                            .foregroundStyle(MonochromeTokens.inkPrimary)
                            .lineLimit(1)
                        Spacer(minLength: 4)
                        if let time = bot.lastMessageAt {
                            Text(ChatTimelineHelper.formattedTimestamp(time))
                                .font(.system(size: 12))
                                .monospacedDigit()
                                .foregroundStyle(MonochromeTokens.inkMuted)
                        }
                    }

                    HStack(alignment: .center, spacing: 6) {
                        Text(rowPreviewText(for: bot))
                            .font(.system(size: 13.5))
                            .foregroundStyle(MonochromeTokens.inkSecondary)
                            .lineLimit(1)
                        Spacer(minLength: 4)
                        if bot.unreadCount > 0 {
                            unreadCapsule(bot.unreadCount)
                        }
                    }
                }
            }
            .frame(minHeight: 54)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .swipeActions(edge: .leading, allowsFullSwipe: true) {
            Button {
                FairyHaptics.selection()
                Task { await session.togglePinBot(bot) }
            } label: {
                Label(bot.isPinned ? "取消置顶" : "置顶", systemImage: bot.isPinned ? "pin.slash" : "pin")
            }
            .tint(MonochromeTokens.accentPrimary)

            if bot.unreadCount > 0 {
                Button {
                    FairyHaptics.selection()
                    Task { await session.markBotRead(bot) }
                } label: {
                    Label("标为已读", systemImage: "envelope.open")
                }
                .tint(MonochromeTokens.inkSecondary)
            }
        }
        .swipeActions(edge: .trailing, allowsFullSwipe: false) {
            if !bot.isDefault {
                Button(role: .destructive) {
                    pendingDeleteBot = bot
                } label: {
                    Label("删除", systemImage: "trash")
                }
            }
        }
        .contextMenu {
            botContextMenuItems(bot)
        }
    }

    @ViewBuilder
    private func botContextMenuItems(_ bot: BotDTO) -> some View {
        Button {
            Task { await session.togglePinBot(bot) }
        } label: {
            Label(bot.isPinned ? "取消置顶" : "置顶", systemImage: bot.isPinned ? "pin.slash" : "pin")
        }

        if bot.unreadCount > 0 {
            Button {
                Task { await session.markBotRead(bot) }
            } label: {
                Label("标为已读", systemImage: "checkmark.circle")
            }
        }

        if !sortedSections.isEmpty {
            Menu("移动到分组") {
                Button("未分组") {
                    Task { await session.moveBot(bot, toSectionID: nil) }
                }
                ForEach(sortedSections) { section in
                    Button(section.name) {
                        Task { await session.moveBot(bot, toSectionID: section.id) }
                    }
                }
            }
        }

        // Default bot is strictly non-deletable.
        if !bot.isDefault {
            Divider()
            Button(role: .destructive) {
                pendingDeleteBot = bot
            } label: {
                Label("删除助手", systemImage: "trash")
            }
        }
    }

    private func unreadCapsule(_ count: Int64) -> some View {
        Text(count > 99 ? "99+" : "\(count)")
            .font(.system(size: 11.5, weight: .semibold))
            .monospacedDigit()
            .foregroundStyle(MonochromeTokens.accentText)
            .padding(.horizontal, 6)
            .frame(minWidth: 18)
            .frame(height: 18)
            .background(MonochromeTokens.accentPrimary, in: Capsule())
    }

    private func rowPreviewText(for bot: BotDTO) -> String {
        if let runID = bot.activeRunID, !runID.isEmpty {
            return "正在回复..."
        }
        let cleaned = FairyStatusParser.parse(bot.lastMessagePreview).displayContent
            .trimmingCharacters(in: .whitespacesAndNewlines)
        return cleaned.isEmpty ? "开始对话" : cleaned
    }

    private func loadUserAvatarIfNeeded() {
        guard session.currentUser?.avatarURL != nil, let client = session.apiClient else {
            userAvatarImage = nil
            return
        }
        Task {
            if let payload = try? await client.getMyAvatar(),
               let img = UIImage(data: payload.data) {
                userAvatarImage = img
            }
        }
    }
}
