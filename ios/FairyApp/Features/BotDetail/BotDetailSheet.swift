import FairyCore
import SwiftUI

/// Per-Bot detail sheet (`fairy-ios-ui-spec-v1-0.md` §三.4):
/// - `64pt` Hero 3D avatar + `20×20` pencil badge -> `2×7` + 11-color picker (FIFO `enqueueBotUpdate`)
/// - Inline-editable `17pt Semibold` name (FIFO `enqueueBotUpdate`)
/// - Segmented picker: `记忆 | 提醒 | 设置`
///   - `记忆`: zero capacity bar; hot memories + collapsible older/cold memories; Revisions/Blocklist/+ add
///   - `提醒`: locked to current bot (NO "all bots" toggle, NO "+ new schedule" button); Toggle pause/resume; minimal detail editor; completed collapsed
///   - `设置`: bot-specific Streamable HTTP MCP list (CRUD + test) + Delete Bot (hidden for `bot.isDefault`).
public struct BotDetailSheet: View {
    public enum DetailTab: String, CaseIterable, Identifiable {
        case memory = "记忆"
        case reminder = "提醒"
        case settings = "设置"
        public var id: String { rawValue }
    }

    @ObservedObject public var session: AppSessionController
    public let botID: String

    @Environment(\.dismiss) private var dismiss

    @State private var selectedTab: DetailTab = .memory
    @State private var editableName = ""
    @State private var selectedShape: BotAvatarShape = .clover
    @State private var selectedColor: BotAvatarColorID = .graphite
    @State private var popTrigger = 0
    @State private var showAppearanceEditor = false

    // Memory state (strictly zero capacity progress bar)
    @State private var memories: [MemoryDTO] = []
    @State private var isColdExpanded = false
    @State private var showRevisionsSheet = false
    @State private var showBlocklistSheet = false
    @State private var editingMemory: MemoryDTO?
    @State private var showAddMemory = false

    // Schedule state (strictly locked to current bot, no "+ new" button)
    @State private var activeSchedules: [ScheduleDTO] = []
    @State private var pausedSchedules: [ScheduleDTO] = []
    @State private var completedSchedules: [ScheduleDTO] = []
    @State private var isCompletedSchedulesExpanded = false
    @State private var editingSchedule: ScheduleDTO?

    // Bot MCP state
    @State private var botMCPServers: [UserMCPServerDTO] = []
    @State private var allowPersonalMCP = true
    @State private var editingMCPServer: UserMCPServerDTO?
    @State private var showAddMCP = false
    @State private var mcpTestFeedback: String?

    @State private var showDeleteBotConfirm = false
    @State private var statusBanner: String?
    @State private var statusBannerIsError = false
    @FocusState private var isNameFocused: Bool

    public init(session: AppSessionController, botID: String) {
        self.session = session
        self.botID = botID
    }

    private var bot: BotDTO? {
        session.bots.first(where: { $0.id == botID })
    }

    private var hotMemories: [MemoryDTO] {
        memories.filter { $0.tier != .cold }
    }

    private var coldMemories: [MemoryDTO] {
        memories.filter { $0.tier == .cold }
    }

    public var body: some View {
        NavigationStack {
            VStack(spacing: 0) {
                headerIdentity
                Picker("详情标签", selection: $selectedTab) {
                    ForEach(DetailTab.allCases) { tab in
                        Text(tab.rawValue).tag(tab)
                    }
                }
                .pickerStyle(.segmented)
                .padding(.horizontal, 16)
                .padding(.bottom, 10)

                if let statusBanner {
                    Text(statusBanner)
                        .font(.system(size: 12.5, weight: .medium))
                        .foregroundStyle(statusBannerIsError ? MonochromeTokens.semanticDanger : MonochromeTokens.inkSecondary)
                        .padding(.horizontal, 16)
                        .padding(.bottom, 6)
                }

                Group {
                    switch selectedTab {
                    case .memory:
                        memoryTabContent
                    case .reminder:
                        reminderTabContent
                    case .settings:
                        settingsTabContent
                    }
                }
            }
            .background(MonochromeTokens.surfaceGrouped.ignoresSafeArea())
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarLeading) {
                    Button("完成") {
                        commitNameChange()
                        dismiss()
                    }
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                }

                if selectedTab == .memory {
                    ToolbarItemGroup(placement: .topBarTrailing) {
                        Button {
                            showRevisionsSheet = true
                        } label: {
                            Image(systemName: "clock.arrow.circlepath")
                        }
                        .accessibilityLabel("记忆变更记录")

                        Button {
                            showBlocklistSheet = true
                        } label: {
                            Image(systemName: "hand.raised")
                        }
                        .accessibilityLabel("遗忘屏蔽列表")

                        Button {
                            showAddMemory = true
                        } label: {
                            Image(systemName: "plus")
                        }
                        .accessibilityLabel("新增记忆")
                    }
                }
            }
            .sheet(isPresented: $showAppearanceEditor) {
                appearanceEditorSheet
            }
            .sheet(isPresented: $showAddMemory) {
                MemoryEditorSheet(
                    title: "新增助手记忆",
                    initialContent: "",
                    initialPinned: false
                ) { content, isPinned in
                    await createBotMemory(content: content, isPinned: isPinned)
                }
            }
            .sheet(item: $editingMemory) { mem in
                MemoryEditorSheet(
                    title: "编辑记忆",
                    initialContent: mem.content,
                    initialPinned: mem.isPinned
                ) { content, isPinned in
                    await updateBotMemory(mem, content: content, isPinned: isPinned)
                }
            }
            .sheet(isPresented: $showRevisionsSheet) {
                MemoryRevisionsSheet(session: session, botID: botID) {
                    Task { await loadMemories() }
                }
            }
            .sheet(isPresented: $showBlocklistSheet) {
                MemoryBlocklistSheet(session: session, botID: botID, scope: .bot)
            }
            .sheet(item: $editingSchedule) { schedule in
                ScheduleMinimalDetailSheet(
                    schedule: schedule,
                    onSaveInstruction: { newInstruction in
                        await updateScheduleInstruction(schedule, instruction: newInstruction)
                    },
                    onDelete: {
                        await deleteSchedule(schedule)
                    }
                )
            }
            .sheet(isPresented: $showAddMCP) {
                MCPServerFormSheet(title: "添加助手 MCP", existing: nil) { req in
                    await createBotMCP(req)
                }
            }
            .sheet(item: $editingMCPServer) { server in
                MCPServerFormSheet(title: "编辑 MCP", existing: server) { req in
                    await updateBotMCP(serverID: server.id, request: req)
                }
            }
            .confirmationDialog(
                "删除助手「\(bot?.name ?? "")」？",
                isPresented: $showDeleteBotConfirm,
                titleVisibility: .visible
            ) {
                Button("删除助手及全部消息", role: .destructive) {
                    Task {
                        do {
                            try await session.deleteBot(id: botID)
                            FairyHaptics.warning()
                            dismiss()
                        } catch {
                            FairyHaptics.error()
                            setStatusBanner("删除失败：\(error.localizedDescription)", isError: true)
                        }
                    }
                }
                Button("取消", role: .cancel) {}
            } message: {
                Text("删除后无法恢复该助手的对话记录与配置。")
            }
            .onAppear {
                if let bot {
                    editableName = bot.name
                    selectedShape = bot.normalizedShape
                    selectedColor = bot.normalizedColor
                }
            }
            .task(id: botID) {
                await loadMemories()
                await loadSchedules()
                await loadBotMCPServers()
            }
        }
    }

    // MARK: - Header Identity (64pt Hero + 20×20 Pencil + Inline Name)

    private var headerIdentity: some View {
        VStack(spacing: 10) {
            Button {
                FairyHaptics.selection()
                showAppearanceEditor = true
            } label: {
                ZStack(alignment: .bottomTrailing) {
                    BotAvatarView(
                        shape: selectedShape,
                        color: selectedColor,
                        size: 64,
                        canvasSize: 76,
                        slot: .hero(radius: 110),
                        restPose: .center,
                        popTrigger: popTrigger
                    )

                    Image(systemName: "pencil")
                        .font(.system(size: 10, weight: .bold))
                        .foregroundStyle(MonochromeTokens.accentText)
                        .frame(width: 20, height: 20)
                        .background(MonochromeTokens.accentPrimary, in: Circle())
                        .overlay(Circle().strokeBorder(MonochromeTokens.surfaceGrouped, lineWidth: 1.5))
                        .offset(x: -2, y: -2)
                }
            }
            .buttonStyle(.plain)
            .accessibilityLabel("修改助手外观")

            TextField("助手名称", text: $editableName)
                .font(.system(size: 17, weight: .semibold))
                .foregroundStyle(MonochromeTokens.inkPrimary)
                .multilineTextAlignment(.center)
                .submitLabel(.done)
                .focused($isNameFocused)
                .onSubmit { commitNameChange() }
                .onChange(of: isNameFocused) { _, focused in
                    if !focused {
                        commitNameChange()
                    }
                }
                .padding(.horizontal, 28)
        }
        .padding(.top, 8)
        .padding(.bottom, 12)
    }

    private var appearanceEditorSheet: some View {
        NavigationStack {
            List {
                Section {
                    HStack {
                        Spacer()
                        BotAvatarView(
                            shape: selectedShape,
                            color: selectedColor,
                            size: 84,
                            canvasSize: 98,
                            slot: .hero(radius: 120),
                            restPose: .center,
                            popTrigger: popTrigger
                        )
                        Spacer()
                    }
                    .listRowBackground(Color.clear)
                }

                Section("造型与配色") {
                    BotAppearancePickerCard(
                        selectedShape: $selectedShape,
                        selectedColor: $selectedColor,
                        onSelectionChanged: {
                            popTrigger += 1
                            commitAppearanceChange()
                        }
                    )
                    .listRowInsets(EdgeInsets(top: 0, leading: 6, bottom: 0, trailing: 6))
                }
            }
            .listStyle(.insetGrouped)
            .navigationTitle("助手外观")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .confirmationAction) {
                    Button("完成") { showAppearanceEditor = false }
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                }
            }
        }
        .presentationDetents([.medium, .large])
    }

    // MARK: - Tab 1: 记忆 (Zero Capacity Bar)

    private var memoryTabContent: some View {
        List {
            if hotMemories.isEmpty && coldMemories.isEmpty {
                Section {
                    ContentUnavailableView(
                        "暂无专属记忆",
                        systemImage: "brain",
                        description: Text("对话中助手会自动记住重要偏好，或点击右上角 + 手动添加")
                    )
                    .listRowBackground(Color.clear)
                }
            } else {
                Section("活跃记忆") {
                    ForEach(hotMemories) { mem in
                        memoryRow(mem)
                    }
                }

                if !coldMemories.isEmpty {
                    Section {
                        DisclosureGroup("更早的归档记忆（\(coldMemories.count)）", isExpanded: $isColdExpanded) {
                            ForEach(coldMemories) { mem in
                                memoryRow(mem)
                            }
                        }
                        .font(.system(size: 13.5, weight: .medium))
                        .foregroundStyle(MonochromeTokens.inkSecondary)
                    }
                }
            }
        }
        .listStyle(.insetGrouped)
        .refreshable { await loadMemories() }
    }

    private func memoryRow(_ mem: MemoryDTO) -> some View {
        Button {
            editingMemory = mem
        } label: {
            HStack(alignment: .top, spacing: 8) {
                if mem.isPinned {
                    Image(systemName: "pin.fill")
                        .font(.system(size: 11))
                        .foregroundStyle(MonochromeTokens.inkSecondary)
                        .padding(.top, 4)
                }
                VStack(alignment: .leading, spacing: 4) {
                    Text(mem.content)
                        .font(.system(size: 14.5))
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                    Text(ChatTimelineHelper.formattedTimestamp(mem.updatedAt))
                        .font(.system(size: 11.5))
                        .monospacedDigit()
                        .foregroundStyle(MonochromeTokens.inkMuted)
                }
                Spacer(minLength: 0)
            }
            .padding(.vertical, 2)
        }
        .buttonStyle(.plain)
        .swipeActions(edge: .leading) {
            Button {
                Task { await togglePinMemory(mem) }
            } label: {
                Label(mem.isPinned ? "取消置顶" : "置顶", systemImage: mem.isPinned ? "pin.slash" : "pin")
            }
            .tint(MonochromeTokens.accentPrimary)
        }
        .swipeActions(edge: .trailing, allowsFullSwipe: true) {
            Button(role: .destructive) {
                Task { await deleteMemory(mem) }
            } label: {
                Label("删除", systemImage: "trash")
            }
        }
    }

    // MARK: - Tab 2: 提醒 (Strictly Locked to Current Bot, NO "+ New" Button)

    private var reminderTabContent: some View {
        let openSchedules = activeSchedules + pausedSchedules
        return List {
            if openSchedules.isEmpty && completedSchedules.isEmpty {
                Section {
                    ContentUnavailableView(
                        "暂无定时提醒",
                        systemImage: "clock",
                        description: Text("在对话中直接告诉助手需要提醒的时间与事项即可创建")
                    )
                    .listRowBackground(Color.clear)
                }
            } else {
                if !openSchedules.isEmpty {
                    Section("当前助手的提醒") {
                        ForEach(openSchedules) { schedule in
                            scheduleRow(schedule)
                        }
                    }
                }

                if !completedSchedules.isEmpty {
                    Section {
                        DisclosureGroup("已完成的一次性提醒（\(completedSchedules.count)）", isExpanded: $isCompletedSchedulesExpanded) {
                            ForEach(completedSchedules) { schedule in
                                VStack(alignment: .leading, spacing: 3) {
                                    Text(schedule.title)
                                        .font(.system(size: 14, weight: .medium))
                                        .foregroundStyle(MonochromeTokens.inkMuted)
                                    Text(schedule.instruction)
                                        .font(.system(size: 12.5))
                                        .foregroundStyle(MonochromeTokens.inkMuted)
                                        .lineLimit(2)
                                }
                                .padding(.vertical, 2)
                            }
                        }
                        .font(.system(size: 13.5, weight: .medium))
                        .foregroundStyle(MonochromeTokens.inkSecondary)
                    }
                }
            }
        }
        .listStyle(.insetGrouped)
        .refreshable { await loadSchedules() }
    }

    private func scheduleRow(_ schedule: ScheduleDTO) -> some View {
        HStack(spacing: 10) {
            Button {
                editingSchedule = schedule
            } label: {
                VStack(alignment: .leading, spacing: 4) {
                    Text(schedule.title)
                        .font(.system(size: 15, weight: .medium))
                        .foregroundStyle(schedule.status == .active ? MonochromeTokens.inkPrimary : MonochromeTokens.inkMuted)
                    Text(scheduleTimeDescription(schedule))
                        .font(.system(size: 12.5))
                        .monospacedDigit()
                        .foregroundStyle(MonochromeTokens.inkMuted)
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)

            Toggle(
                "",
                isOn: Binding(
                    get: { schedule.status == .active },
                    set: { active in
                        FairyHaptics.selection()
                        Task { await setScheduleActive(schedule, active: active) }
                    }
                )
            )
            .labelsHidden()
        }
        .padding(.vertical, 2)
    }

    // MARK: - Tab 3: 设置 (Bot Streamable HTTP MCP + Danger Delete Non-Default)

    private var settingsTabContent: some View {
        List {
            Section {
                if botMCPServers.isEmpty {
                    Text("尚未为该助手配置专属 MCP 服务")
                        .font(.system(size: 13.5))
                        .foregroundStyle(MonochromeTokens.inkMuted)
                } else {
                    ForEach(botMCPServers) { server in
                        HStack(spacing: 10) {
                            Button {
                                editingMCPServer = server
                            } label: {
                                VStack(alignment: .leading, spacing: 3) {
                                    Text(server.name)
                                        .font(.system(size: 15, weight: .medium))
                                        .foregroundStyle(MonochromeTokens.inkPrimary)
                                    Text("\(server.endpointURL) · \(server.toolCount) 工具")
                                        .font(.system(size: 12))
                                        .monospacedDigit()
                                        .foregroundStyle(MonochromeTokens.inkMuted)
                                        .lineLimit(1)
                                }
                            }
                            .buttonStyle(.plain)

                            Spacer()

                            Button("测试") {
                                Task { await testBotMCP(server) }
                            }
                            .font(.system(size: 12.5, weight: .medium))
                            .foregroundStyle(MonochromeTokens.inkPrimary)
                            .buttonStyle(.bordered)
                        }
                        .swipeActions(edge: .trailing) {
                            Button(role: .destructive) {
                                Task { await deleteBotMCP(server) }
                            } label: {
                                Label("删除", systemImage: "trash")
                            }
                        }
                    }
                }

                if allowPersonalMCP {
                    Button {
                        showAddMCP = true
                    } label: {
                        Label("添加 Streamable HTTP MCP", systemImage: "plus.circle")
                            .foregroundStyle(MonochromeTokens.inkPrimary)
                    }
                }
            } header: {
                Text("助手专属 MCP")
            } footer: {
                if let mcpTestFeedback {
                    Text(mcpTestFeedback)
                }
            }

            if let bot, !bot.isDefault {
                Section {
                    Button(role: .destructive) {
                        showDeleteBotConfirm = true
                    } label: {
                        Text("删除助手")
                            .font(.system(size: 15.5, weight: .medium))
                            .foregroundStyle(MonochromeTokens.semanticDanger)
                            .frame(maxWidth: .infinity, alignment: .center)
                    }
                }
            }
        }
        .listStyle(.insetGrouped)
        .refreshable { await loadBotMCPServers() }
    }

    // MARK: - Data Actions

    private func setStatusBanner(_ text: String, isError: Bool = false) {
        statusBanner = text
        statusBannerIsError = isError
    }

    private func commitNameChange() {
        let trimmed = String(editableName.trimmingCharacters(in: .whitespacesAndNewlines).prefix(50))
        guard !trimmed.isEmpty, trimmed != bot?.name else { return }
        editableName = trimmed
        session.enqueueBotUpdate(botID: botID, request: UpdateBotRequest(name: trimmed)) { updated in
            if updated != nil {
                FairyHaptics.success()
                setStatusBanner("名称已保存", isError: false)
            } else {
                FairyHaptics.error()
                setStatusBanner("名称保存失败，请重试", isError: true)
            }
        }
    }

    private func commitAppearanceChange() {
        session.enqueueBotUpdate(
            botID: botID,
            request: UpdateBotRequest(
                avatarIcon: selectedShape.rawValue,
                avatarColor: selectedColor.rawValue
            )
        ) { updated in
            if updated == nil {
                FairyHaptics.error()
                setStatusBanner("外观保存失败，请重试", isError: true)
            }
        }
    }

    private func loadMemories() async {
        guard let client = session.apiClient else { return }
        if let resp = try? await client.listMemories(scope: .bot, botID: botID) {
            memories = resp.memories
        }
    }

    private func createBotMemory(content: String, isPinned: Bool) async -> Bool {
        guard let client = session.apiClient else {
            setStatusBanner("未连接服务器，无法新增记忆", isError: true)
            return false
        }
        do {
            _ = try await client.createMemory(
                CreateMemoryRequest(scope: .bot, botID: botID, content: content, isPinned: isPinned)
            )
            await loadMemories()
            return true
        } catch {
            setStatusBanner("新增记忆失败：\(error.localizedDescription)", isError: true)
            return false
        }
    }

    private func updateBotMemory(_ mem: MemoryDTO, content: String, isPinned: Bool) async -> Bool {
        guard let client = session.apiClient else {
            setStatusBanner("未连接服务器，无法更新记忆", isError: true)
            return false
        }
        do {
            _ = try await client.updateMemory(
                id: mem.id,
                UpdateMemoryRequest(content: content, isPinned: isPinned, version: mem.version)
            )
            await loadMemories()
            return true
        } catch {
            setStatusBanner("更新记忆失败：\(error.localizedDescription)", isError: true)
            return false
        }
    }

    private func togglePinMemory(_ mem: MemoryDTO) async {
        guard let client = session.apiClient else { return }
        do {
            _ = try await client.updateMemory(
                id: mem.id,
                UpdateMemoryRequest(isPinned: !mem.isPinned, version: mem.version)
            )
            await loadMemories()
        } catch {
            FairyHaptics.error()
            setStatusBanner("置顶状态更新失败：\(error.localizedDescription)", isError: true)
        }
    }

    private func deleteMemory(_ mem: MemoryDTO) async {
        guard let client = session.apiClient else { return }
        do {
            _ = try await client.deleteMemory(id: mem.id)
            await loadMemories()
        } catch {
            FairyHaptics.error()
            setStatusBanner("删除记忆失败：\(error.localizedDescription)", isError: true)
        }
    }

    private func loadSchedules() async {
        guard let client = session.apiClient else { return }
        if let resp = try? await client.listSchedules(botID: botID, includeCompleted: true) {
            activeSchedules = resp.active
            pausedSchedules = resp.paused
            completedSchedules = resp.completed
        }
    }

    private func setScheduleActive(_ schedule: ScheduleDTO, active: Bool) async {
        guard let client = session.apiClient else { return }
        do {
            _ = try await client.updateSchedule(
                id: schedule.id,
                UpdateScheduleRequest(status: active ? .active : .paused)
            )
            await loadSchedules()
        } catch {
            FairyHaptics.error()
            setStatusBanner("提醒状态更新失败：\(error.localizedDescription)", isError: true)
        }
    }

    private func updateScheduleInstruction(_ schedule: ScheduleDTO, instruction: String) async -> Bool {
        guard let client = session.apiClient else {
            setStatusBanner("未连接服务器，无法保存提醒", isError: true)
            return false
        }
        do {
            _ = try await client.updateSchedule(
                id: schedule.id,
                UpdateScheduleRequest(instruction: instruction)
            )
            await loadSchedules()
            return true
        } catch {
            setStatusBanner("提醒保存失败：\(error.localizedDescription)", isError: true)
            return false
        }
    }

    private func deleteSchedule(_ schedule: ScheduleDTO) async -> Bool {
        guard let client = session.apiClient else {
            setStatusBanner("未连接服务器，无法删除提醒", isError: true)
            return false
        }
        do {
            _ = try await client.deleteSchedule(id: schedule.id)
            await loadSchedules()
            return true
        } catch {
            setStatusBanner("删除提醒失败：\(error.localizedDescription)", isError: true)
            return false
        }
    }

    private func loadBotMCPServers() async {
        guard let client = session.apiClient else { return }
        if let resp = try? await client.listBotMCPServers(botID: botID) {
            botMCPServers = resp.servers
            allowPersonalMCP = resp.personalPolicy.allowPersonalMCP
        }
    }

    private func createBotMCP(_ req: CreateMCPServerRequest) async -> Bool {
        guard let client = session.apiClient else {
            setStatusBanner("未连接服务器，无法添加 MCP", isError: true)
            return false
        }
        do {
            _ = try await client.createBotMCPServer(botID: botID, req)
            await loadBotMCPServers()
            return true
        } catch {
            setStatusBanner("添加 MCP 失败：\(error.localizedDescription)", isError: true)
            return false
        }
    }

    private func updateBotMCP(serverID: String, request: CreateMCPServerRequest) async -> Bool {
        guard let client = session.apiClient else {
            setStatusBanner("未连接服务器，无法更新 MCP", isError: true)
            return false
        }
        do {
            _ = try await client.updateBotMCPServer(
                botID: botID,
                serverID: serverID,
                UpdateMCPServerRequest(
                    name: request.name,
                    description: request.description,
                    endpointURL: request.endpointURL,
                    transport: .streamableHTTP,
                    authType: request.authType,
                    authHeaderName: request.authHeaderName,
                    authSecret: request.authSecret,
                    forceReadOnly: request.forceReadOnly
                )
            )
            await loadBotMCPServers()
            return true
        } catch {
            setStatusBanner("更新 MCP 失败：\(error.localizedDescription)", isError: true)
            return false
        }
    }

    private func deleteBotMCP(_ server: UserMCPServerDTO) async {
        guard let client = session.apiClient else { return }
        do {
            _ = try await client.deleteBotMCPServer(botID: botID, serverID: server.id)
            await loadBotMCPServers()
        } catch {
            FairyHaptics.error()
            setStatusBanner("删除 MCP 失败：\(error.localizedDescription)", isError: true)
        }
    }

    private func testBotMCP(_ server: UserMCPServerDTO) async {
        guard let client = session.apiClient else { return }
        do {
            let res = try await client.testBotMCPServer(botID: botID, serverID: server.id)
            mcpTestFeedback = res.ok ? "连接成功（发现 \(res.toolCount) 个工具）" : (res.message ?? "测试失败")
            FairyHaptics.success()
            await loadBotMCPServers()
        } catch {
            mcpTestFeedback = "测试失败：\(error.localizedDescription)"
            FairyHaptics.error()
        }
    }

    private func scheduleTimeDescription(_ s: ScheduleDTO) -> String {
        let kindText: String = switch s.kind {
        case .once: "单次"
        case .daily: "每天 \(s.timeOfDay ?? "")"
        case .weekdays: "工作日 \(s.timeOfDay ?? "")"
        case .weekly: "每周 \(s.timeOfDay ?? "")"
        case .monthly: "每月 \(s.timeOfDay ?? "")"
        case .unknown(let raw): raw
        }
        if let next = s.nextRunAt {
            return "\(kindText) · 下次 \(ChatTimelineHelper.formattedTimestamp(next))"
        }
        return kindText
    }
}

// MARK: - Supporting Modals Shared with Settings

struct MemoryEditorSheet: View {
    let title: String
    let initialContent: String
    let initialPinned: Bool
    let onSave: (String, Bool) async -> Bool

    @Environment(\.dismiss) private var dismiss
    @State private var content: String
    @State private var isPinned: Bool
    @State private var isSaving = false
    @State private var saveErrorMessage: String?

    init(
        title: String,
        initialContent: String,
        initialPinned: Bool,
        onSave: @escaping (String, Bool) async -> Bool
    ) {
        self.title = title
        self.initialContent = initialContent
        self.initialPinned = initialPinned
        self.onSave = onSave
        self._content = State(initialValue: initialContent)
        self._isPinned = State(initialValue: initialPinned)
    }

    var body: some View {
        NavigationStack {
            Form {
                if let saveErrorMessage {
                    Section {
                        Text(saveErrorMessage)
                            .font(.system(size: 13))
                            .foregroundStyle(MonochromeTokens.semanticDanger)
                    }
                }
                Section("记忆内容") {
                    TextEditor(text: $content)
                        .frame(minHeight: 110)
                        .font(.system(size: 15))
                }
                Section {
                    Toggle("置顶此记忆", isOn: $isPinned)
                }
            }
            .navigationTitle(title)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("取消") { dismiss() }
                }
                ToolbarItem(placement: .confirmationAction) {
                    Button("保存") {
                        let trimmed = content.trimmingCharacters(in: .whitespacesAndNewlines)
                        guard !trimmed.isEmpty, !isSaving else { return }
                        isSaving = true
                        saveErrorMessage = nil
                        Task {
                            let ok = await onSave(trimmed, isPinned)
                            isSaving = false
                            if ok {
                                FairyHaptics.success()
                                dismiss()
                            } else {
                                FairyHaptics.error()
                                saveErrorMessage = "保存失败，请检查网络后重试"
                            }
                        }
                    }
                    .disabled(content.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || isSaving)
                }
            }
        }
        .presentationDetents([.medium])
    }
}

struct MemoryRevisionsSheet: View {
    @ObservedObject var session: AppSessionController
    let botID: String
    let onReverted: () -> Void

    @Environment(\.dismiss) private var dismiss
    @State private var revisions: [MemoryRevisionDTO] = []

    var body: some View {
        NavigationStack {
            List(revisions) { rev in
                HStack {
                    VStack(alignment: .leading, spacing: 3) {
                        Text(rev.action.rawValue)
                            .font(.system(size: 14.5, weight: .semibold))
                            .foregroundStyle(MonochromeTokens.inkPrimary)
                        Text(ChatTimelineHelper.formattedTimestamp(rev.createdAt))
                            .font(.system(size: 12))
                            .monospacedDigit()
                            .foregroundStyle(MonochromeTokens.inkMuted)
                    }
                    Spacer()
                    if rev.revertedByRevisionID == nil {
                        Button("撤销") {
                            Task {
                                _ = try? await session.apiClient?.revertMemoryRevision(id: rev.id)
                                FairyHaptics.success()
                                onReverted()
                                await loadRevisions()
                            }
                        }
                        .font(.system(size: 13, weight: .medium))
                        .buttonStyle(.bordered)
                    } else {
                        Text("已撤销")
                            .font(.system(size: 12))
                            .foregroundStyle(MonochromeTokens.inkMuted)
                    }
                }
            }
            .listStyle(.insetGrouped)
            .navigationTitle("变更记录")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) {
                    Button("关闭") { dismiss() }
                }
            }
            .task { await loadRevisions() }
        }
    }

    private func loadRevisions() async {
        if let resp = try? await session.apiClient?.listMemoryRevisions(botID: botID, scope: .bot, limit: 50) {
            revisions = resp.revisions
        }
    }
}

/// Stack-less blocklist content view safe for direct `NavigationLink` pushing inside `SettingsSheet` (P1-9).
struct MemoryBlocklistContentView: View {
    @ObservedObject var session: AppSessionController
    let botID: String?
    let scope: MemoryScope

    @State private var items: [MemoryBlocklistDTO] = []
    @State private var errorMessage: String?

    var body: some View {
        List {
            if let errorMessage {
                Section {
                    Text(errorMessage)
                        .font(.system(size: 13))
                        .foregroundStyle(MonochromeTokens.semanticDanger)
                }
            }
            if items.isEmpty {
                ContentUnavailableView("暂无遗忘屏蔽项", systemImage: "hand.raised")
                    .listRowBackground(Color.clear)
            } else {
                ForEach(items) { item in
                    VStack(alignment: .leading, spacing: 3) {
                        Text(item.intentText)
                            .font(.system(size: 14.5))
                            .foregroundStyle(MonochromeTokens.inkPrimary)
                        Text(item.normalizedKeywords.joined(separator: " · "))
                            .font(.system(size: 12))
                            .foregroundStyle(MonochromeTokens.inkMuted)
                    }
                    .swipeActions(edge: .trailing) {
                        Button(role: .destructive) {
                            Task {
                                do {
                                    _ = try await session.apiClient?.deleteMemoryBlocklistItem(id: item.id)
                                    errorMessage = nil
                                    await loadItems()
                                } catch {
                                    FairyHaptics.error()
                                    errorMessage = "移除失败：\(error.localizedDescription)"
                                }
                            }
                        } label: {
                            Label("移除", systemImage: "trash")
                        }
                    }
                }
            }
        }
        .listStyle(.insetGrouped)
        .navigationTitle("遗忘屏蔽列表")
        .navigationBarTitleDisplayMode(.inline)
        .task { await loadItems() }
    }

    private func loadItems() async {
        if let resp = try? await session.apiClient?.listMemoryBlocklist(botID: botID, scope: scope) {
            items = resp.items
        }
    }
}

/// Modal wrapper around `MemoryBlocklistContentView` for `.sheet` presentation in `BotDetailSheet` (P1-9).
struct MemoryBlocklistSheet: View {
    @ObservedObject var session: AppSessionController
    let botID: String?
    let scope: MemoryScope

    @Environment(\.dismiss) private var dismiss

    var body: some View {
        NavigationStack {
            MemoryBlocklistContentView(session: session, botID: botID, scope: scope)
                .toolbar {
                    ToolbarItem(placement: .topBarTrailing) {
                        Button("关闭") { dismiss() }
                    }
                }
        }
    }
}

private struct ScheduleMinimalDetailSheet: View {
    let schedule: ScheduleDTO
    let onSaveInstruction: (String) async -> Bool
    let onDelete: () async -> Bool

    @Environment(\.dismiss) private var dismiss
    @State private var instruction: String
    @State private var isBusy = false
    @State private var errorMessage: String?

    init(
        schedule: ScheduleDTO,
        onSaveInstruction: @escaping (String) async -> Bool,
        onDelete: @escaping () async -> Bool
    ) {
        self.schedule = schedule
        self.onSaveInstruction = onSaveInstruction
        self.onDelete = onDelete
        self._instruction = State(initialValue: schedule.instruction)
    }

    var body: some View {
        NavigationStack {
            Form {
                if let errorMessage {
                    Section {
                        Text(errorMessage)
                            .font(.system(size: 13))
                            .foregroundStyle(MonochromeTokens.semanticDanger)
                    }
                }
                Section("执行时间（只读）") {
                    LabeledContent("标题", value: schedule.title)
                    LabeledContent("频率", value: schedule.kind.rawValue)
                    if let next = schedule.nextRunAt {
                        LabeledContent("下次触发", value: ChatTimelineHelper.formattedTimestamp(next))
                            .monospacedDigit()
                    }
                    LabeledContent("时区", value: schedule.timezone)
                }

                Section("提醒内容") {
                    TextEditor(text: $instruction)
                        .frame(minHeight: 96)
                        .font(.system(size: 14.5))
                }

                Section {
                    Button(role: .destructive) {
                        isBusy = true
                        errorMessage = nil
                        Task {
                            let ok = await onDelete()
                            isBusy = false
                            if ok {
                                FairyHaptics.warning()
                                dismiss()
                            } else {
                                FairyHaptics.error()
                                errorMessage = "删除失败，请检查网络后重试"
                            }
                        }
                    } label: {
                        Text("删除此提醒")
                            .foregroundStyle(MonochromeTokens.semanticDanger)
                            .frame(maxWidth: .infinity, alignment: .center)
                    }
                    .disabled(isBusy)
                }
            }
            .navigationTitle("提醒详情")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("取消") { dismiss() }
                }
                ToolbarItem(placement: .confirmationAction) {
                    Button("保存") {
                        let trimmed = instruction.trimmingCharacters(in: .whitespacesAndNewlines)
                        guard !trimmed.isEmpty, !isBusy else { return }
                        isBusy = true
                        errorMessage = nil
                        Task {
                            let ok = await onSaveInstruction(trimmed)
                            isBusy = false
                            if ok {
                                FairyHaptics.success()
                                dismiss()
                            } else {
                                FairyHaptics.error()
                                errorMessage = "保存失败，请检查网络后重试"
                            }
                        }
                    }
                    .disabled(instruction.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || isBusy)
                }
            }
        }
        .presentationDetents([.medium, .large])
    }
}

struct MCPServerFormSheet: View {
    let title: String
    let existing: UserMCPServerDTO?
    let onSave: (CreateMCPServerRequest) async -> Bool

    @Environment(\.dismiss) private var dismiss
    @State private var name: String
    @State private var endpointURL: String
    @State private var descriptionText: String
    @State private var authType: MCPAuthType
    @State private var authHeaderName: String
    @State private var authSecret: String
    @State private var forceReadOnly: Bool
    @State private var isSaving = false
    @State private var saveErrorMessage: String?

    init(title: String, existing: UserMCPServerDTO?, onSave: @escaping (CreateMCPServerRequest) async -> Bool) {
        self.title = title
        self.existing = existing
        self.onSave = onSave
        self._name = State(initialValue: existing?.name ?? "")
        self._endpointURL = State(initialValue: existing?.endpointURL ?? "")
        self._descriptionText = State(initialValue: existing?.description ?? "")
        self._authType = State(initialValue: existing?.authType ?? .none)
        self._authHeaderName = State(initialValue: existing?.authHeaderName ?? "")
        self._authSecret = State(initialValue: "")
        self._forceReadOnly = State(initialValue: existing?.forceReadOnly ?? false)
    }

    var body: some View {
        NavigationStack {
            Form {
                if let saveErrorMessage {
                    Section {
                        Text(saveErrorMessage)
                            .font(.system(size: 13))
                            .foregroundStyle(MonochromeTokens.semanticDanger)
                    }
                }
                Section("基本信息") {
                    TextField("名称", text: $name)
                    TextField("Streamable HTTP URL (https://...)", text: $endpointURL)
                        .keyboardType(.URL)
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled(true)
                    TextField("简介（可选）", text: $descriptionText)
                }

                Section("鉴权") {
                    Picker("方式", selection: $authType) {
                        Text("无").tag(MCPAuthType.none)
                        Text("Bearer Token").tag(MCPAuthType.bearer)
                        Text("API Key Header").tag(MCPAuthType.apiKey)
                    }
                    if authType == .apiKey {
                        TextField("Header 名称（如 X-API-Key）", text: $authHeaderName)
                            .textInputAutocapitalization(.never)
                            .autocorrectionDisabled(true)
                    }
                    if authType == .bearer || authType == .apiKey {
                        SecureField(existing?.hasAuthSecret == true ? "留空保持原密钥" : "密钥 / Token", text: $authSecret)
                    }
                    Toggle("强制只读模式", isOn: $forceReadOnly)
                }
            }
            .navigationTitle(title)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("取消") { dismiss() }
                }
                ToolbarItem(placement: .confirmationAction) {
                    Button("保存") {
                        let req = CreateMCPServerRequest(
                            name: name.trimmingCharacters(in: .whitespacesAndNewlines),
                            description: descriptionText.isEmpty ? nil : descriptionText,
                            endpointURL: endpointURL.trimmingCharacters(in: .whitespacesAndNewlines),
                            transport: .streamableHTTP,
                            authType: authType,
                            authHeaderName: authHeaderName.isEmpty ? nil : authHeaderName,
                            authSecret: authSecret.isEmpty ? nil : authSecret,
                            forceReadOnly: forceReadOnly
                        )
                        isSaving = true
                        saveErrorMessage = nil
                        Task {
                            let ok = await onSave(req)
                            isSaving = false
                            if ok {
                                FairyHaptics.success()
                                dismiss()
                            } else {
                                FairyHaptics.error()
                                saveErrorMessage = "保存失败，请检查配置与网络后重试"
                            }
                        }
                    }
                    .disabled(
                        name.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
                            || endpointURL.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
                            || isSaving
                    )
                }
            }
        }
    }
}
