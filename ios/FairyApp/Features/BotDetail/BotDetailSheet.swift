import FairyCore
import SwiftUI
import UniformTypeIdentifiers

/// Pure sequential transition state machine for presenting `ConnectionsSheet`
/// only after `EmailAutomationDetailSheet` finishes dismissing, preventing UIKit
/// from silently dropping a same-tick modal presentation on the shared `NavigationStack` host.
public struct EmailAutomationSheetTransitionState: Equatable, Sendable {
    public var editingEmailAutomation: EmailAutomationDTO?
    public var pendingOpenConnections: Bool
    public var showConnectionsSheet: Bool

    public init(
        editingEmailAutomation: EmailAutomationDTO? = nil,
        pendingOpenConnections: Bool = false,
        showConnectionsSheet: Bool = false
    ) {
        self.editingEmailAutomation = editingEmailAutomation
        self.pendingOpenConnections = pendingOpenConnections
        self.showConnectionsSheet = showConnectionsSheet
    }

    public mutating func presentEditor(_ automation: EmailAutomationDTO) {
        pendingOpenConnections = false
        editingEmailAutomation = automation
    }

    public mutating func requestOpenConnections() {
        pendingOpenConnections = true
        editingEmailAutomation = nil
    }

    public mutating func handleEditorDismissed() {
        if pendingOpenConnections {
            pendingOpenConnections = false
            showConnectionsSheet = true
        }
    }
}

/// Per-Bot detail sheet (`fairy-ios-ui-spec-v2-0.md` §三.7):
/// - `64pt` Hero 3D avatar + `20×20` pencil badge -> `2×7` + 11-color picker (FIFO `enqueueBotUpdate`)
/// - Inline-editable `17pt Semibold` name (FIFO `enqueueBotUpdate`)
/// - Language-neutral `DetailTab` (`I-4`) segmented picker: `Memory | Reminders | Settings`
///   - `Memory`: zero capacity bar; NO manual `+` add button; hot memories + collapsible cold memories with one-tap `Restore`; Revisions & Don't Remember blocklist
///   - `Reminders`: locked to current bot (NO "all bots" toggle, NO "+ new schedule" button); Toggle pause/resume; minimal detail editor; completed collapsed
///   - `Settings`: bot-specific Streamable HTTP MCP list (CRUD + test with `custom_headers` & `allow_private_ip`) + Delete Bot (hidden for `bot.isDefault`).
public struct BotDetailSheet: View {
    public enum DetailTab: String, CaseIterable, Identifiable, Sendable {
        case memory
        case reminder
        case settings

        public var id: String { rawValue }

        public func localizedTitle(locale: String? = nil) -> String {
            switch self {
            case .memory: return FairyL10n.string("bot_detail.tab.memory", locale: locale)
            case .reminder: return FairyL10n.string("bot_detail.tab.reminders", locale: locale)
            case .settings: return FairyL10n.string("bot_detail.tab.settings", locale: locale)
            }
        }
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

    // Memory state (strictly zero capacity bar, zero manual add)
    @State private var memories: [MemoryDTO] = []
    @State private var isColdExpanded = false
    @State private var showRevisionsSheet = false
    @State private var showBlocklistSheet = false
    @State private var editingMemory: MemoryDTO?

    // Schedule state (strictly locked to current bot, no "+ new" button)
    @State private var activeSchedules: [ScheduleDTO] = []
    @State private var pausedSchedules: [ScheduleDTO] = []
    @State private var completedSchedules: [ScheduleDTO] = []
    @State private var isCompletedSchedulesExpanded = false
    @State private var editingSchedule: ScheduleDTO?

    // Email trigger automation state (V4.3 Phase 2, strictly locked to current bot, no "+ new" button)
    @State private var emailAutomations: [EmailAutomationDTO] = []
    @State private var togglingEmailAutomationIDs: Set<String> = []
    @State private var emailSheetTransition = EmailAutomationSheetTransitionState()

    // Bot skills state (V4.5 Phase 2, strictly private `scope == .bot` only, zero badges, zero capacity bar)
    @State private var botSkills: [SkillSummaryDTO] = []
    @State private var togglingSkillIDs: Set<String> = []
    @State private var activeSkillEditorMode: SkillEditorSheet.Mode?
    @State private var showSkillFileImporter = false
    @State private var isImportingSkill = false
    @State private var skillErrorMessage: String?
    @State private var skillAdaptationHints: [SkillAdaptationHint] = []
    @State private var pendingDeleteSkill: SkillSummaryDTO?
    @State private var pendingOverwriteUpload: PackagedSkillUpload?
    @State private var pendingOverwriteDetails: SkillSlugConflictDetails?
    @State private var showOverwriteConfirm = false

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

    public static func skillDeleteDialogTitle(skillName: String, locale: String) -> String {
        FairyL10n.string("skill.delete.title", locale: locale, args: ["name": skillName])
    }

    public static func skillDeleteDialogMessage(locale: String) -> String {
        FairyL10n.string("skill.delete.message", locale: locale)
    }

    public static var skillImportContentTypes: [UTType] {
        var types: [UTType] = [.plainText, .zip]
        var seen = Set(types)
        for ext in ["md", "markdown", "skill"] {
            if let ut = UTType(filenameExtension: ext), seen.insert(ut).inserted {
                types.append(ut)
            }
        }
        if seen.insert(.data).inserted {
            types.append(.data)
        }
        return types
    }

    /// Defense-in-depth filter ensuring single-bot settings never renders global skills.
    public static func filterBotScopedSkills(_ skills: [SkillSummaryDTO]) -> [SkillSummaryDTO] {
        skills.filter { $0.scope == .bot }
    }

    /// Zero-badge single-line subtitle for a bot skill row.
    public static func skillSubtitle(for skill: SkillSummaryDTO, locale: String) -> String {
        let count = skill.fileCount + skill.assetCount
        guard count > 0 else { return skill.description }
        let suffix = FairyL10n.string(
            "skill.companion_count_inline",
            locale: locale,
            args: ["count": "\(count)"]
        )
        return "\(skill.description) · \(suffix)"
    }

    private var localeCode: String {
        session.resolvedBundleCode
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
                Picker(FairyL10n.string("bot_detail.picker_label", locale: localeCode), selection: $selectedTab) {
                    ForEach(DetailTab.allCases) { tab in
                        Text(tab.localizedTitle(locale: localeCode)).tag(tab)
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
                    Button(FairyL10n.string("common.done", locale: localeCode)) {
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
                        .accessibilityLabel(FairyL10n.string("memory.revision_history", locale: localeCode))

                        Button {
                            showBlocklistSheet = true
                        } label: {
                            Image(systemName: "hand.raised")
                        }
                        .accessibilityLabel(FairyL10n.string("memory.dont_remember", locale: localeCode))
                    }
                }
            }
            .sheet(isPresented: $showAppearanceEditor) {
                appearanceEditorSheet
            }
            .sheet(item: $editingMemory) { mem in
                MemoryEditorSheet(
                    title: FairyL10n.string("memory.edit.title", locale: localeCode),
                    initialContent: mem.content,
                    initialPinned: mem.isPinned,
                    localeCode: localeCode
                ) { content, isPinned in
                    await updateBotMemory(mem, content: content, isPinned: isPinned)
                }
            }
            .sheet(isPresented: $showRevisionsSheet) {
                MemoryRevisionsSheet(session: session, scope: .bot, botID: botID) {
                    Task { await loadMemories() }
                }
            }
            .sheet(isPresented: $showBlocklistSheet) {
                MemoryBlocklistSheet(session: session, botID: botID, scope: .bot)
            }
            .sheet(item: $editingSchedule) { schedule in
                ScheduleMinimalDetailSheet(
                    schedule: schedule,
                    localeCode: localeCode,
                    onSaveInstruction: { newInstruction in
                        await updateScheduleInstruction(schedule, instruction: newInstruction)
                    },
                    onDelete: {
                        await deleteSchedule(schedule)
                    }
                )
            }
            .sheet(
                item: $emailSheetTransition.editingEmailAutomation,
                onDismiss: {
                    emailSheetTransition.handleEditorDismissed()
                }
            ) { automation in
                EmailAutomationDetailSheet(
                    automation: automation,
                    localeCode: localeCode,
                    onSave: { req in
                        await updateEmailAutomation(automation, request: req)
                    },
                    onResume: {
                        await setEmailAutomationActiveError(automation, active: true)
                    },
                    onDelete: {
                        await deleteEmailAutomation(automation)
                    },
                    onOpenConnections: {
                        emailSheetTransition.requestOpenConnections()
                    }
                )
            }
            .sheet(isPresented: $emailSheetTransition.showConnectionsSheet, onDismiss: {
                Task { await loadEmailAutomations() }
            }) {
                ConnectionsSheet(session: session)
            }
            .sheet(isPresented: $showAddMCP) {
                MCPServerFormSheet(
                    title: FairyL10n.string("bot_detail.mcp.add_title", locale: localeCode),
                    existing: nil,
                    localeCode: localeCode
                ) { req in
                    await createBotMCP(req)
                }
            }
            .sheet(item: $editingMCPServer) { server in
                MCPServerFormSheet(
                    title: FairyL10n.string("connections.custom.edit_title", locale: localeCode),
                    existing: server,
                    localeCode: localeCode
                ) { req in
                    await updateBotMCP(serverID: server.id, request: req)
                }
            }
            .sheet(item: $activeSkillEditorMode) { mode in
                SkillEditorSheet(
                    session: session,
                    botID: botID,
                    mode: mode,
                    localeCode: localeCode
                ) { saved in
                    upsertBotSkillSummary(saved.summary)
                    skillAdaptationHints = saved.effectiveAdaptationHints
                    skillErrorMessage = nil
                }
            }
            .fileImporter(
                isPresented: $showSkillFileImporter,
                allowedContentTypes: Self.skillImportContentTypes,
                allowsMultipleSelection: false
            ) { result in
                handleSkillFileImportResult(result)
            }
            .confirmationDialog(
                Self.skillDeleteDialogTitle(skillName: pendingDeleteSkill?.name ?? "", locale: localeCode),
                isPresented: Binding(
                    get: { pendingDeleteSkill != nil },
                    set: { if !$0 { pendingDeleteSkill = nil } }
                ),
                titleVisibility: .visible
            ) {
                if let skill = pendingDeleteSkill {
                    Button(FairyL10n.string("common.delete", locale: localeCode), role: .destructive) {
                        pendingDeleteSkill = nil
                        Task { await deleteBotSkill(skill) }
                    }
                }
                Button(FairyL10n.string("common.cancel", locale: localeCode), role: .cancel) {
                    pendingDeleteSkill = nil
                }
            } message: {
                if pendingDeleteSkill != nil {
                    Text(Self.skillDeleteDialogMessage(locale: localeCode))
                }
            }
            .alert(
                FairyL10n.string("skill.overwrite.title", locale: localeCode),
                isPresented: $showOverwriteConfirm
            ) {
                Button(
                    FairyL10n.string("skill.overwrite.confirm", locale: localeCode),
                    role: .destructive
                ) {
                    confirmOverwriteImport()
                }
                Button(FairyL10n.string("common.cancel", locale: localeCode), role: .cancel) {
                    pendingOverwriteUpload = nil
                    pendingOverwriteDetails = nil
                }
            } message: {
                let existingName = pendingOverwriteDetails?.existingName
                    ?? pendingOverwriteDetails?.slug
                    ?? ""
                Text(
                    FairyL10n.string(
                        "skill.overwrite.message",
                        locale: localeCode,
                        args: ["name": existingName]
                    )
                )
            }
            .confirmationDialog(
                FairyL10n.string(
                    "drawer.delete_bot.title",
                    locale: localeCode,
                    args: ["name": bot?.name ?? ""]
                ),
                isPresented: $showDeleteBotConfirm,
                titleVisibility: .visible
            ) {
                Button(FairyL10n.string("drawer.delete_bot.confirm", locale: localeCode), role: .destructive) {
                    Task {
                        do {
                            try await session.deleteBot(id: botID)
                            FairyHaptics.warning()
                            dismiss()
                        } catch {
                            FairyHaptics.error()
                            setStatusBanner(
                                FairyL10n.string(
                                    "bot_detail.delete_failed",
                                    locale: localeCode,
                                    args: ["error": FairyErrorLocalizer.localize(error, locale: localeCode)]
                                ),
                                isError: true
                            )
                        }
                    }
                }
                Button(FairyL10n.string("common.cancel", locale: localeCode), role: .cancel) {}
            } message: {
                Text(FairyL10n.string("drawer.delete_bot.message", locale: localeCode))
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
                await loadEmailAutomations()
                await loadBotSkills()
                await loadBotMCPServers()
            }
            .onReceive(NotificationCenter.default.publisher(for: Notification.Name("FairyBotSkillsDidUpdate"))) { note in
                if let noteBotID = note.userInfo?["bot_id"] as? String, !noteBotID.isEmpty, noteBotID != botID {
                    return
                }
                Task { await loadBotSkills() }
            }
            .onReceive(NotificationCenter.default.publisher(for: Notification.Name("FairyEmailAutomationsDidUpdate"))) { note in
                if let noteBotID = note.userInfo?["bot_id"] as? String, !noteBotID.isEmpty, noteBotID != botID {
                    return
                }
                Task { await loadEmailAutomations() }
            }
            .onReceive(NotificationCenter.default.publisher(for: Notification.Name("FairyConnectionsDidUpdate"))) { _ in
                Task { await loadEmailAutomations() }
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
            .accessibilityLabel(FairyL10n.string("bot_detail.edit_appearance", locale: localeCode))

            TextField(FairyL10n.string("bot_detail.name_placeholder", locale: localeCode), text: $editableName)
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

                Section(FairyL10n.string("bot_detail.appearance.section", locale: localeCode)) {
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
            .navigationTitle(FairyL10n.string("bot_detail.appearance.title", locale: localeCode))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .confirmationAction) {
                    Button(FairyL10n.string("common.done", locale: localeCode)) {
                        showAppearanceEditor = false
                    }
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                }
            }
        }
        .presentationDetents([.medium, .large])
    }

    // MARK: - Tab 1: Memory (Zero Capacity Bar, Zero Manual Add, One-Tap Cold Restore)

    private var memoryTabContent: some View {
        List {
            if hotMemories.isEmpty && coldMemories.isEmpty {
                Section {
                    ContentUnavailableView(
                        FairyL10n.string("memory.empty.bot_title", locale: localeCode),
                        systemImage: "brain",
                        description: Text(FairyL10n.string("memory.empty.bot_desc", locale: localeCode))
                    )
                    .listRowBackground(Color.clear)
                }
            } else {
                if !hotMemories.isEmpty {
                    Section(FairyL10n.string("memory.active_section", locale: localeCode)) {
                        ForEach(hotMemories) { mem in
                            memoryRow(mem, isCold: false)
                        }
                    }
                }

                if !coldMemories.isEmpty {
                    Section {
                        DisclosureGroup(
                            FairyL10n.string("memory.older_count", locale: localeCode, args: ["count": "\(coldMemories.count)"]),
                            isExpanded: $isColdExpanded
                        ) {
                            ForEach(coldMemories) { mem in
                                memoryRow(mem, isCold: true)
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

    private func memoryRow(_ mem: MemoryDTO, isCold: Bool) -> some View {
        HStack(alignment: .top, spacing: 8) {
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
                            .foregroundStyle(isCold ? MonochromeTokens.inkSecondary : MonochromeTokens.inkPrimary)
                        Text(ChatTimelineHelper.formattedTimestamp(mem.updatedAt))
                            .font(.system(size: 11.5))
                            .monospacedDigit()
                            .foregroundStyle(MonochromeTokens.inkMuted)
                    }
                    Spacer(minLength: 0)
                }
            }
            .buttonStyle(.plain)

            if isCold {
                Button(FairyL10n.string("memory.restore", locale: localeCode)) {
                    Task { await restoreColdMemory(mem) }
                }
                .font(.system(size: 12.5, weight: .medium))
                .buttonStyle(.bordered)
                .controlSize(.small)
                .fixedSize()
                .disabled(session.isRestoringMemory(id: mem.id))
            }
        }
        .padding(.vertical, 2)
        .swipeActions(edge: .leading) {
            if !isCold {
                Button {
                    Task { await togglePinMemory(mem) }
                } label: {
                    Label(
                        FairyL10n.string(mem.isPinned ? "drawer.unpin" : "drawer.pin", locale: localeCode),
                        systemImage: mem.isPinned ? "pin.slash" : "pin"
                    )
                }
                .tint(MonochromeTokens.accentPrimary)
            }
        }
        .swipeActions(edge: .trailing, allowsFullSwipe: true) {
            Button(role: .destructive) {
                Task { await deleteMemory(mem) }
            } label: {
                Label(FairyL10n.string("common.delete", locale: localeCode), systemImage: "trash")
            }
        }
    }

    // MARK: - Tab 2: Reminders (4-State Progressive Disclosure: Scheduled + Email Triggers, Strictly NO "+ New" Button)

    private var reminderTabContent: some View {
        let openSchedules = activeSchedules + pausedSchedules
        let hasSchedules = !openSchedules.isEmpty || !completedSchedules.isEmpty
        let hasEmailAutomations = !emailAutomations.isEmpty
        return List {
            if !hasSchedules && !hasEmailAutomations {
                // State 1: both empty -> original single ContentUnavailableView (0px delta).
                Section {
                    ContentUnavailableView(
                        FairyL10n.string("bot_detail.reminders.empty_title", locale: localeCode),
                        systemImage: "bell.badge",
                        description: Text(FairyL10n.string("bot_detail.reminders.empty_desc", locale: localeCode))
                    )
                    .listRowBackground(Color.clear)
                }
            } else {
                // State 2 / 4: show Scheduled section strictly when schedules exist.
                if hasSchedules {
                    Section(
                        hasEmailAutomations
                            ? FairyL10n.string("inspector.reminders.section.scheduled", locale: localeCode)
                            : ""
                    ) {
                        ForEach(openSchedules) { schedule in
                            scheduleRow(schedule)
                        }
                        if !completedSchedules.isEmpty {
                            DisclosureGroup(
                                FairyL10n.string(
                                    "bot_detail.reminders.completed_section",
                                    locale: localeCode,
                                    args: ["count": "\(completedSchedules.count)"]
                                ),
                                isExpanded: $isCompletedSchedulesExpanded
                            ) {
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

                // State 3 / 4: show Email Triggers section strictly when automations exist.
                if hasEmailAutomations {
                    Section(FairyL10n.string("inspector.reminders.section.email_triggers", locale: localeCode)) {
                        ForEach(emailAutomations) { automation in
                            emailAutomationRow(automation)
                        }
                    }
                }
            }
        }
        .listStyle(.insetGrouped)
        .refreshable {
            await loadSchedules()
            await loadEmailAutomations()
        }
    }

    private func emailAutomationRow(_ automation: EmailAutomationDTO) -> some View {
        let isActive = automation.status == .active
        return HStack(spacing: 10) {
            Button {
                emailSheetTransition.presentEditor(automation)
            } label: {
                HStack(alignment: .center, spacing: 10) {
                    Image(systemName: "envelope")
                        .font(.system(size: 14, weight: .medium))
                        .foregroundStyle(isActive ? MonochromeTokens.inkSecondary : MonochromeTokens.inkMuted)
                        .frame(width: 18)

                    VStack(alignment: .leading, spacing: 4) {
                        Text(automation.title)
                            .font(.system(size: 15, weight: .medium))
                            .foregroundStyle(isActive ? MonochromeTokens.inkPrimary : MonochromeTokens.inkMuted)
                            .lineLimit(1)

                        Text(automation.matchSummary(locale: localeCode))
                            .font(.system(size: 12.5))
                            .foregroundStyle(MonochromeTokens.inkMuted)
                            .lineLimit(1)

                        if let badge = automation.pauseBadgeText(locale: localeCode) {
                            HStack(spacing: 4) {
                                Image(systemName: "pause.circle")
                                    .font(.system(size: 11, weight: .medium))
                                Text(badge)
                                    .font(.system(size: 11.5, weight: .medium))
                                    .lineLimit(1)
                            }
                            .foregroundStyle(MonochromeTokens.semanticWarning)
                        }
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                }
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)

            Toggle(
                "",
                isOn: Binding(
                    get: { automation.status == .active },
                    set: { active in
                        FairyHaptics.selection()
                        Task { _ = await setEmailAutomationActive(automation, active: active) }
                    }
                )
            )
            .labelsHidden()
            .disabled(togglingEmailAutomationIDs.contains(automation.id))
        }
        .padding(.vertical, 2)
        .swipeActions(edge: .trailing) {
            Button(role: .destructive) {
                Task { _ = await deleteEmailAutomation(automation) }
            } label: {
                Label(FairyL10n.string("common.delete", locale: localeCode), systemImage: "trash")
            }
        }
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

    // MARK: - Tab 3: Settings (Bot Private Skills + Streamable HTTP MCP + Danger Delete Non-Default)

    private var settingsTabContent: some View {
        List {
            skillsSettingsSection

            Section {
                if botMCPServers.isEmpty {
                    Text(FairyL10n.string("bot_detail.mcp.empty", locale: localeCode))
                        .font(.system(size: 13.5))
                        .foregroundStyle(MonochromeTokens.inkMuted)
                } else {
                    ForEach(botMCPServers) { server in
                        HStack(spacing: 10) {
                            Button {
                                editingMCPServer = server
                            } label: {
                                VStack(alignment: .leading, spacing: 3) {
                                    HStack(spacing: 6) {
                                        Text(server.name)
                                            .font(.system(size: 15, weight: .medium))
                                            .foregroundStyle(MonochromeTokens.inkPrimary)
                                            .lineLimit(1)
                                        if server.forceReadOnly {
                                            mcpPill(FairyL10n.string("connections.read_only", locale: localeCode))
                                        }
                                        if server.allowPrivateIP {
                                            mcpPill(FairyL10n.string("connections.local", locale: localeCode))
                                        }
                                    }
                                    let tools = FairyL10n.string(
                                        "connections.custom.tools_count",
                                        locale: localeCode,
                                        args: ["count": "\(server.toolCount)"]
                                    )
                                    Text("\(server.endpointURL) · \(tools)")
                                        .font(.system(size: 12))
                                        .monospacedDigit()
                                        .foregroundStyle(MonochromeTokens.inkMuted)
                                        .lineLimit(1)
                                }
                            }
                            .buttonStyle(.plain)

                            Spacer()

                            Button(FairyL10n.string("connections.custom.test", locale: localeCode)) {
                                Task { await testBotMCP(server) }
                            }
                            .font(.system(size: 12.5, weight: .medium))
                            .foregroundStyle(MonochromeTokens.inkPrimary)
                            .buttonStyle(.bordered)
                            .controlSize(.small)
                            .fixedSize()
                        }
                        .swipeActions(edge: .trailing) {
                            Button(role: .destructive) {
                                Task { await deleteBotMCP(server) }
                            } label: {
                                Label(FairyL10n.string("common.delete", locale: localeCode), systemImage: "trash")
                            }
                        }
                    }
                }

                if allowPersonalMCP {
                    Button {
                        showAddMCP = true
                    } label: {
                        Label(FairyL10n.string("bot_detail.mcp.add", locale: localeCode), systemImage: "plus.circle")
                            .foregroundStyle(MonochromeTokens.inkPrimary)
                    }
                }
            } header: {
                Text(FairyL10n.string("bot_detail.mcp.section", locale: localeCode))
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
                        Text(FairyL10n.string("drawer.delete_bot", locale: localeCode))
                            .font(.system(size: 15.5, weight: .medium))
                            .foregroundStyle(MonochromeTokens.semanticDanger)
                            .frame(maxWidth: .infinity, alignment: .center)
                    }
                }
            }
        }
        .listStyle(.insetGrouped)
        .refreshable {
            await loadBotSkills()
            await loadBotMCPServers()
        }
    }

    private var skillsSettingsSection: some View {
        Section {
            if !skillAdaptationHints.isEmpty {
                SkillAdaptationHintsRowIOS(hints: skillAdaptationHints, localeCode: localeCode)
                    .listRowInsets(EdgeInsets(top: 8, leading: 12, bottom: 8, trailing: 12))
            }

            if botSkills.isEmpty {
                Text(FairyL10n.string("skill.empty.ios", locale: localeCode))
                    .font(.system(size: 13.5))
                    .foregroundStyle(MonochromeTokens.inkMuted)
            } else {
                ForEach(botSkills) { skill in
                    skillRow(skill)
                }
            }

            Menu {
                Button {
                    showSkillFileImporter = true
                } label: {
                    Label(
                        FairyL10n.string("skill.action.import_file", locale: localeCode),
                        systemImage: "doc.badge.plus"
                    )
                }
                Button {
                    activeSkillEditorMode = .create
                } label: {
                    Label(
                        FairyL10n.string("skill.action.new", locale: localeCode),
                        systemImage: "plus"
                    )
                }
            } label: {
                HStack(spacing: 8) {
                    Label(
                        FairyL10n.string("skill.action.add", locale: localeCode),
                        systemImage: "plus.circle"
                    )
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                    Spacer()
                    if isImportingSkill {
                        ProgressView()
                            .controlSize(.small)
                    }
                }
            }
            .disabled(isImportingSkill)
        } header: {
            Text(FairyL10n.string("skill.section.title", locale: localeCode))
        } footer: {
            if let skillErrorMessage {
                Text(skillErrorMessage)
                    .foregroundStyle(MonochromeTokens.semanticDanger)
            }
        }
    }

    private func skillRow(_ skill: SkillSummaryDTO) -> some View {
        HStack(spacing: 10) {
            Button {
                activeSkillEditorMode = .edit(skillID: skill.id)
            } label: {
                VStack(alignment: .leading, spacing: 3) {
                    Text(skill.name)
                        .font(.system(size: 15, weight: .medium))
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                        .lineLimit(1)
                    Text(Self.skillSubtitle(for: skill, locale: localeCode))
                        .font(.system(size: 12))
                        .monospacedDigit()
                        .foregroundStyle(MonochromeTokens.inkMuted)
                        .lineLimit(1)
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)

            Toggle(
                "",
                isOn: Binding(
                    get: { skill.isEnabled },
                    set: { enabled in
                        FairyHaptics.selection()
                        Task { await setSkillEnabled(skill, enabled: enabled) }
                    }
                )
            )
            .labelsHidden()
            .disabled(togglingSkillIDs.contains(skill.id))
        }
        .padding(.vertical, 2)
        .swipeActions(edge: .trailing, allowsFullSwipe: false) {
            Button(role: .destructive) {
                pendingDeleteSkill = skill
            } label: {
                Label(FairyL10n.string("common.delete", locale: localeCode), systemImage: "trash")
            }
        }
    }

    private func mcpPill(_ text: String) -> some View {
        Text(text)
            .font(.system(size: 11, weight: .medium))
            .foregroundStyle(MonochromeTokens.inkSecondary)
            .padding(.vertical, 2)
            .padding(.horizontal, 6)
            .background(MonochromeTokens.surfaceSecondary, in: RoundedRectangle(cornerRadius: 5, style: .continuous))
            .fixedSize()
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
                setStatusBanner(FairyL10n.string("bot_detail.name_saved", locale: localeCode), isError: false)
            } else {
                FairyHaptics.error()
                setStatusBanner(FairyL10n.string("bot_detail.name_save_failed", locale: localeCode), isError: true)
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
                setStatusBanner(FairyL10n.string("bot_detail.appearance_save_failed", locale: localeCode), isError: true)
            }
        }
    }

    private func loadMemories() async {
        guard let client = session.apiClient else { return }
        if let resp = try? await client.listMemories(scope: .bot, botID: botID) {
            memories = resp.memories
        }
    }

    private func updateBotMemory(_ mem: MemoryDTO, content: String, isPinned: Bool) async -> Bool {
        guard let client = session.apiClient else {
            setStatusBanner(FairyL10n.string("session.error.not_connected", locale: localeCode), isError: true)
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
            setStatusBanner(FairyErrorLocalizer.localize(error, locale: localeCode), isError: true)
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
            setStatusBanner(FairyErrorLocalizer.localize(error, locale: localeCode), isError: true)
        }
    }

    private func restoreColdMemory(_ mem: MemoryDTO) async {
        do {
            if let _ = try await session.restoreMemory(id: mem.id, version: mem.version) {
                FairyHaptics.success()
                setStatusBanner(FairyL10n.string("memory.restored", locale: localeCode), isError: false)
                await loadMemories()
            }
        } catch {
            FairyHaptics.error()
            setStatusBanner(FairyErrorLocalizer.localize(error, locale: localeCode), isError: true)
        }
    }

    private func deleteMemory(_ mem: MemoryDTO) async {
        guard let client = session.apiClient else { return }
        do {
            _ = try await client.deleteMemory(id: mem.id)
            await loadMemories()
        } catch {
            FairyHaptics.error()
            setStatusBanner(FairyErrorLocalizer.localize(error, locale: localeCode), isError: true)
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
            setStatusBanner(FairyErrorLocalizer.localize(error, locale: localeCode), isError: true)
        }
    }

    private func updateScheduleInstruction(_ schedule: ScheduleDTO, instruction: String) async -> Bool {
        guard let client = session.apiClient else {
            setStatusBanner(FairyL10n.string("session.error.not_connected", locale: localeCode), isError: true)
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
            setStatusBanner(FairyErrorLocalizer.localize(error, locale: localeCode), isError: true)
            return false
        }
    }

    private func deleteSchedule(_ schedule: ScheduleDTO) async -> Bool {
        guard let client = session.apiClient else {
            setStatusBanner(FairyL10n.string("session.error.not_connected", locale: localeCode), isError: true)
            return false
        }
        do {
            _ = try await client.deleteSchedule(id: schedule.id)
            await loadSchedules()
            return true
        } catch {
            setStatusBanner(FairyErrorLocalizer.localize(error, locale: localeCode), isError: true)
            return false
        }
    }

    private func loadEmailAutomations() async {
        guard let client = session.apiClient else { return }
        if let resp = try? await client.listEmailAutomations(botID: botID, includePaused: true) {
            emailAutomations = resp.active + resp.paused
        }
    }

    @discardableResult
    private func setEmailAutomationActive(_ automation: EmailAutomationDTO, active: Bool) async -> Bool {
        if let err = await setEmailAutomationActiveError(automation, active: active) {
            setStatusBanner(err, isError: true)
            return false
        }
        return true
    }

    private func setEmailAutomationActiveError(_ automation: EmailAutomationDTO, active: Bool) async -> String? {
        guard !togglingEmailAutomationIDs.contains(automation.id) else { return nil }
        guard let client = session.apiClient else {
            return FairyL10n.string("session.error.not_connected", locale: localeCode)
        }
        togglingEmailAutomationIDs.insert(automation.id)
        defer { togglingEmailAutomationIDs.remove(automation.id) }
        do {
            _ = try await client.updateEmailAutomation(
                id: automation.id,
                UpdateEmailAutomationRequest(status: active ? .active : .paused)
            )
            await loadEmailAutomations()
            return nil
        } catch {
            FairyHaptics.error()
            return FairyErrorLocalizer.localize(error, locale: localeCode)
        }
    }

    private func updateEmailAutomation(_ automation: EmailAutomationDTO, request: UpdateEmailAutomationRequest) async -> String? {
        guard let client = session.apiClient else {
            return FairyL10n.string("session.error.not_connected", locale: localeCode)
        }
        do {
            _ = try await client.updateEmailAutomation(id: automation.id, request)
            await loadEmailAutomations()
            return nil
        } catch {
            FairyHaptics.error()
            return FairyErrorLocalizer.localize(error, locale: localeCode)
        }
    }

    private func deleteEmailAutomation(_ automation: EmailAutomationDTO) async -> String? {
        guard let client = session.apiClient else {
            return FairyL10n.string("session.error.not_connected", locale: localeCode)
        }
        do {
            _ = try await client.deleteEmailAutomation(id: automation.id)
            await loadEmailAutomations()
            return nil
        } catch {
            FairyHaptics.error()
            let err = FairyErrorLocalizer.localize(error, locale: localeCode)
            setStatusBanner(err, isError: true)
            return err
        }
    }

    private func loadBotSkills() async {
        guard let client = session.apiClient else { return }
        if let resp = try? await client.listBotSkills(botID: botID) {
            botSkills = Self.filterBotScopedSkills(resp.skills)
        }
    }

    private func upsertBotSkillSummary(_ summary: SkillSummaryDTO) {
        guard summary.scope == .bot else { return }
        if let idx = botSkills.firstIndex(where: { $0.id == summary.id }) {
            botSkills[idx] = summary
        } else {
            botSkills.append(summary)
        }
    }

    private func setSkillEnabled(_ skill: SkillSummaryDTO, enabled: Bool) async {
        guard !togglingSkillIDs.contains(skill.id) else { return }
        guard let client = session.apiClient else {
            skillErrorMessage = FairyL10n.string("session.error.not_connected", locale: localeCode)
            return
        }
        togglingSkillIDs.insert(skill.id)
        defer { togglingSkillIDs.remove(skill.id) }

        if let idx = botSkills.firstIndex(where: { $0.id == skill.id }) {
            botSkills[idx] = skill.withEnabled(enabled)
        }

        do {
            let updated = try await client.updateBotSkill(
                botID: botID,
                skillID: skill.id,
                request: UpdateBotSkillRequest(expectedVersion: skill.version, isEnabled: enabled)
            )
            upsertBotSkillSummary(updated.summary)
            skillErrorMessage = nil
        } catch {
            if let idx = botSkills.firstIndex(where: { $0.id == skill.id }) {
                botSkills[idx] = skill
            }
            FairyHaptics.error()
            skillErrorMessage = SkillErrorLocalizer.localize(error, locale: localeCode)
            if let apiError = error as? FairyAPIError, apiError.isSkillVersionConflict {
                await loadBotSkills()
            }
        }
    }

    private func deleteBotSkill(_ skill: SkillSummaryDTO) async {
        guard let client = session.apiClient else {
            skillErrorMessage = FairyL10n.string("session.error.not_connected", locale: localeCode)
            return
        }
        do {
            _ = try await client.deleteBotSkill(botID: botID, skillID: skill.id)
            botSkills.removeAll { $0.id == skill.id }
            skillErrorMessage = nil
            FairyHaptics.warning()
        } catch {
            FairyHaptics.error()
            skillErrorMessage = SkillErrorLocalizer.localize(error, locale: localeCode)
        }
    }

    private func handleSkillFileImportResult(_ result: Result<[URL], Error>) {
        switch result {
        case .success(let urls):
            guard let url = urls.first else { return }
            Task { await importSkillFromSecurityScopedURL(url) }
        case .failure(let error):
            FairyHaptics.error()
            skillErrorMessage = SkillErrorLocalizer.localize(error, locale: localeCode)
        }
    }

    private func importSkillFromSecurityScopedURL(_ url: URL) async {
        guard !isImportingSkill else { return }
        isImportingSkill = true
        skillErrorMessage = nil
        skillAdaptationHints = []
        defer { isImportingSkill = false }

        let accessed = url.startAccessingSecurityScopedResource()
        defer {
            if accessed {
                url.stopAccessingSecurityScopedResource()
            }
        }

        do {
            let upload = try await Self.prepareCoordinatedSkillUpload(from: url)
            await uploadPreparedSkill(upload, overwrite: false)
        } catch {
            FairyHaptics.error()
            skillErrorMessage = SkillErrorLocalizer.localize(error, locale: localeCode)
        }
    }

    private static func prepareCoordinatedSkillUpload(from url: URL) async throws -> PackagedSkillUpload {
        try await Task.detached(priority: .userInitiated) {
            var coordinatorError: NSError?
            var result: Result<PackagedSkillUpload, Error>?
            let coordinator = NSFileCoordinator(filePresenter: nil)
            coordinator.coordinate(readingItemAt: url, options: [], error: &coordinatorError) { coordinatedURL in
                do {
                    result = .success(try SkillZipPackager.prepareUpload(from: coordinatedURL))
                } catch {
                    result = .failure(error)
                }
            }
            if let coordinatorError {
                throw SkillPackageError.unreadableSource(coordinatorError.localizedDescription)
            }
            switch result {
            case .success(let upload):
                return upload
            case .failure(let error):
                throw error
            case nil:
                throw SkillPackageError.unreadableSource("File coordination returned no result")
            }
        }.value
    }

    private func confirmOverwriteImport() {
        guard !isImportingSkill, let upload = pendingOverwriteUpload else { return }
        pendingOverwriteUpload = nil
        pendingOverwriteDetails = nil
        Task {
            isImportingSkill = true
            skillErrorMessage = nil
            defer { isImportingSkill = false }
            await uploadPreparedSkill(upload, overwrite: true)
        }
    }

    private func uploadPreparedSkill(_ upload: PackagedSkillUpload, overwrite: Bool) async {
        guard let client = session.apiClient else {
            skillErrorMessage = FairyL10n.string("session.error.not_connected", locale: localeCode)
            return
        }
        do {
            let imported = try await client.importBotSkill(
                botID: botID,
                data: upload.data,
                filename: upload.filename,
                mimeType: upload.mimeType,
                isEnabled: true,
                overwrite: overwrite
            )
            upsertBotSkillSummary(imported.summary)
            skillAdaptationHints = imported.effectiveAdaptationHints
            skillErrorMessage = nil
            FairyHaptics.success()
        } catch let apiError as FairyAPIError where !overwrite && apiError.isSkillSlugConflict {
            pendingOverwriteUpload = upload
            pendingOverwriteDetails = apiError.skillSlugConflictDetails
                ?? SkillSlugConflictDetails(slug: "", existingID: nil, existingName: upload.filename)
            // Yield past `.fileImporter` dismissal transition so SwiftUI does not drop the alert.
            try? await Task.sleep(nanoseconds: 150_000_000)
            if pendingOverwriteUpload != nil {
                showOverwriteConfirm = true
            }
        } catch {
            FairyHaptics.error()
            skillErrorMessage = SkillErrorLocalizer.localize(error, locale: localeCode)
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
            setStatusBanner(FairyL10n.string("session.error.not_connected", locale: localeCode), isError: true)
            return false
        }
        do {
            _ = try await client.createBotMCPServer(botID: botID, req)
            await loadBotMCPServers()
            return true
        } catch {
            setStatusBanner(FairyErrorLocalizer.localize(error, locale: localeCode), isError: true)
            return false
        }
    }

    private func updateBotMCP(serverID: String, request: CreateMCPServerRequest) async -> Bool {
        guard let client = session.apiClient else {
            setStatusBanner(FairyL10n.string("session.error.not_connected", locale: localeCode), isError: true)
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
                    allowPrivateIP: request.allowPrivateIP,
                    authType: request.authType,
                    authHeaderName: request.authHeaderName,
                    authSecret: request.authSecret,
                    customHeaders: request.customHeaders,
                    forceReadOnly: request.forceReadOnly
                )
            )
            await loadBotMCPServers()
            return true
        } catch {
            setStatusBanner(FairyErrorLocalizer.localize(error, locale: localeCode), isError: true)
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
            setStatusBanner(FairyErrorLocalizer.localize(error, locale: localeCode), isError: true)
        }
    }

    private func testBotMCP(_ server: UserMCPServerDTO) async {
        guard let client = session.apiClient else { return }
        do {
            let res = try await client.testBotMCPServer(botID: botID, serverID: server.id)
            if res.ok {
                mcpTestFeedback = FairyL10n.string(
                    "connections.custom.test_ok",
                    locale: localeCode,
                    args: ["count": "\(res.toolCount)"]
                )
                FairyHaptics.success()
            } else {
                mcpTestFeedback = res.message ?? FairyL10n.string("connections.custom.test_failed", locale: localeCode)
                FairyHaptics.error()
            }
            await loadBotMCPServers()
        } catch {
            mcpTestFeedback = FairyErrorLocalizer.localize(error, locale: localeCode)
            FairyHaptics.error()
        }
    }

    private func scheduleTimeDescription(_ s: ScheduleDTO) -> String {
        let timeStr = s.timeOfDay ?? ""
        let kindText: String = switch s.kind {
        case .once:
            FairyL10n.string("bot_detail.reminders.one_time", locale: localeCode)
        case .daily:
            FairyL10n.string("bot_detail.reminders.daily", locale: localeCode, args: ["time": timeStr])
        case .weekdays:
            FairyL10n.string("bot_detail.reminders.weekdays", locale: localeCode, args: ["time": timeStr])
        case .weekly:
            FairyL10n.string(
                "bot_detail.reminders.weekly",
                locale: localeCode,
                args: ["days": localizedWeekdays(s.weekdays), "time": timeStr]
            )
        case .monthly:
            FairyL10n.string(
                "bot_detail.reminders.monthly",
                locale: localeCode,
                args: ["day": "\(s.dayOfMonth ?? 1)", "time": timeStr]
            )
        case .unknown(let raw):
            raw
        }
        if let next = s.nextRunAt {
            let nextText = FairyL10n.string(
                "bot_detail.reminders.next_run",
                locale: localeCode,
                args: ["time": ChatTimelineHelper.formattedTimestamp(next)]
            )
            return "\(kindText) · \(nextText)"
        }
        return kindText
    }

    private func localizedWeekdays(_ days: [Int]?) -> String {
        guard let days, !days.isEmpty else { return "" }
        return days.compactMap { day in
            guard (0...6).contains(day) else { return nil }
            return FairyL10n.string("bot_detail.reminders.weekday.\(day)", locale: localeCode)
        }.joined(separator: " ")
    }
}

// MARK: - Supporting Modals Shared with Settings

struct MemoryEditorSheet: View {
    let title: String
    let initialContent: String
    let initialPinned: Bool
    let localeCode: String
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
        localeCode: String = FairyLanguageStore.shared.resolvedBundleCode,
        onSave: @escaping (String, Bool) async -> Bool
    ) {
        self.title = title
        self.initialContent = initialContent
        self.initialPinned = initialPinned
        self.localeCode = localeCode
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
                Section(FairyL10n.string("memory.edit.content", locale: localeCode)) {
                    TextEditor(text: $content)
                        .frame(minHeight: 110)
                        .font(.system(size: 15))
                }
                Section {
                    Toggle(FairyL10n.string("memory.edit.pinned", locale: localeCode), isOn: $isPinned)
                }
            }
            .navigationTitle(title)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button(FairyL10n.string("common.cancel", locale: localeCode)) { dismiss() }
                }
                ToolbarItem(placement: .confirmationAction) {
                    Button(FairyL10n.string("common.save", locale: localeCode)) {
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
                                saveErrorMessage = FairyL10n.string("memory.save_failed", locale: localeCode)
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
    let scope: MemoryScope
    let botID: String?
    let onReverted: () -> Void

    @Environment(\.dismiss) private var dismiss
    @State private var revisions: [MemoryRevisionDTO] = []

    private var localeCode: String { session.resolvedBundleCode }

    var body: some View {
        NavigationStack {
            List {
                if revisions.isEmpty {
                    ContentUnavailableView(
                        FairyL10n.string("memory.revisions.empty_title", locale: localeCode),
                        systemImage: "clock.arrow.circlepath",
                        description: Text(FairyL10n.string("memory.revisions.empty_desc", locale: localeCode))
                    )
                    .listRowBackground(Color.clear)
                } else {
                    ForEach(revisions) { rev in
                        HStack {
                            VStack(alignment: .leading, spacing: 3) {
                                Text(localizedAction(rev.action))
                                    .font(.system(size: 14.5, weight: .semibold))
                                    .foregroundStyle(MonochromeTokens.inkPrimary)
                                Text(ChatTimelineHelper.formattedTimestamp(rev.createdAt))
                                    .font(.system(size: 12))
                                    .monospacedDigit()
                                    .foregroundStyle(MonochromeTokens.inkMuted)
                            }
                            Spacer()
                            if rev.revertedByRevisionID == nil {
                                Button(FairyL10n.string("memory.revisions.revert", locale: localeCode)) {
                                    Task {
                                        _ = try? await session.apiClient?.revertMemoryRevision(id: rev.id)
                                        FairyHaptics.success()
                                        onReverted()
                                        await loadRevisions()
                                    }
                                }
                                .font(.system(size: 13, weight: .medium))
                                .buttonStyle(.bordered)
                                .controlSize(.small)
                                .fixedSize()
                            } else {
                                Text(FairyL10n.string("memory.revisions.reverted_badge", locale: localeCode))
                                    .font(.system(size: 12))
                                    .foregroundStyle(MonochromeTokens.inkMuted)
                                    .fixedSize()
                            }
                        }
                    }
                }
            }
            .listStyle(.insetGrouped)
            .navigationTitle(FairyL10n.string("memory.revision_history", locale: localeCode))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) {
                    Button(FairyL10n.string("common.close", locale: localeCode)) { dismiss() }
                }
            }
            .task { await loadRevisions() }
        }
    }

    private func localizedAction(_ action: MemoryRevisionAction) -> String {
        switch action {
        case .create: return FairyL10n.string("memory.revisions.op.create", locale: localeCode)
        case .update, .sleepMerge: return FairyL10n.string("memory.revisions.op.update", locale: localeCode)
        case .delete: return FairyL10n.string("memory.revisions.op.delete", locale: localeCode)
        case .archive, .sleepArchive: return FairyL10n.string("memory.revisions.op.archive", locale: localeCode)
        case .restore: return FairyL10n.string("memory.revisions.op.restore", locale: localeCode)
        case .forget: return FairyL10n.string("memory.revisions.op.forget", locale: localeCode)
        case .revert: return FairyL10n.string("memory.revisions.op.revert", locale: localeCode)
        case .unknown(let raw): return raw
        }
    }

    private func loadRevisions() async {
        if let resp = try? await session.apiClient?.listMemoryRevisions(botID: botID, scope: scope, limit: 50) {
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

    private var localeCode: String { session.resolvedBundleCode }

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
                ContentUnavailableView(
                    FairyL10n.string("memory.blocklist.empty_title", locale: localeCode),
                    systemImage: "hand.raised",
                    description: Text(FairyL10n.string("memory.blocklist.empty_desc", locale: localeCode))
                )
                .listRowBackground(Color.clear)
            } else {
                ForEach(items) { item in
                    VStack(alignment: .leading, spacing: 3) {
                        Text(item.intentText)
                            .font(.system(size: 14.5))
                            .foregroundStyle(MonochromeTokens.inkPrimary)
                        if !item.normalizedKeywords.isEmpty {
                            Text(item.normalizedKeywords.joined(separator: " · "))
                                .font(.system(size: 12))
                                .foregroundStyle(MonochromeTokens.inkMuted)
                        }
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
                                    errorMessage = FairyErrorLocalizer.localize(error, locale: localeCode)
                                }
                            }
                        } label: {
                            Label(FairyL10n.string("common.remove", locale: localeCode), systemImage: "trash")
                        }
                    }
                }
            }
        }
        .listStyle(.insetGrouped)
        .navigationTitle(FairyL10n.string("memory.dont_remember", locale: localeCode))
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
                        Button(FairyL10n.string("common.close", locale: session.resolvedBundleCode)) {
                            dismiss()
                        }
                    }
                }
        }
    }
}

private struct ScheduleMinimalDetailSheet: View {
    let schedule: ScheduleDTO
    let localeCode: String
    let onSaveInstruction: (String) async -> Bool
    let onDelete: () async -> Bool

    @Environment(\.dismiss) private var dismiss
    @State private var instruction: String
    @State private var isBusy = false
    @State private var errorMessage: String?

    init(
        schedule: ScheduleDTO,
        localeCode: String,
        onSaveInstruction: @escaping (String) async -> Bool,
        onDelete: @escaping () async -> Bool
    ) {
        self.schedule = schedule
        self.localeCode = localeCode
        self.onSaveInstruction = onSaveInstruction
        self.onDelete = onDelete
        self._instruction = State(initialValue: schedule.instruction)
    }

    private var frequencyLabel: String {
        let timeStr = schedule.timeOfDay ?? ""
        switch schedule.kind {
        case .once: return FairyL10n.string("bot_detail.reminders.one_time", locale: localeCode)
        case .daily: return FairyL10n.string("bot_detail.reminders.daily", locale: localeCode, args: ["time": timeStr])
        case .weekdays: return FairyL10n.string("bot_detail.reminders.weekdays", locale: localeCode, args: ["time": timeStr])
        case .weekly: return FairyL10n.string("bot_detail.reminders.weekly", locale: localeCode, args: ["days": "", "time": timeStr]).trimmingCharacters(in: .whitespaces)
        case .monthly: return FairyL10n.string("bot_detail.reminders.monthly", locale: localeCode, args: ["day": "\(schedule.dayOfMonth ?? 1)", "time": timeStr])
        case .unknown(let raw): return raw
        }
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
                Section(FairyL10n.string("bot_detail.reminders.time_section", locale: localeCode)) {
                    LabeledContent(FairyL10n.string("bot_detail.reminders.title_label", locale: localeCode), value: schedule.title)
                    LabeledContent(FairyL10n.string("bot_detail.reminders.frequency_label", locale: localeCode), value: frequencyLabel)
                    if let next = schedule.nextRunAt {
                        LabeledContent(
                            FairyL10n.string("bot_detail.reminders.next_trigger", locale: localeCode),
                            value: ChatTimelineHelper.formattedTimestamp(next)
                        )
                        .monospacedDigit()
                    }
                    LabeledContent(FairyL10n.string("bot_detail.reminders.timezone", locale: localeCode), value: schedule.timezone)
                }

                Section(FairyL10n.string("bot_detail.reminders.content_section", locale: localeCode)) {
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
                                errorMessage = FairyL10n.string("memory.save_failed", locale: localeCode)
                            }
                        }
                    } label: {
                        Text(FairyL10n.string("bot_detail.reminders.delete_button", locale: localeCode))
                            .foregroundStyle(MonochromeTokens.semanticDanger)
                            .frame(maxWidth: .infinity, alignment: .center)
                    }
                    .disabled(isBusy)
                }
            }
            .navigationTitle(FairyL10n.string("bot_detail.reminders.detail_title", locale: localeCode))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button(FairyL10n.string("common.cancel", locale: localeCode)) { dismiss() }
                }
                ToolbarItem(placement: .confirmationAction) {
                    Button(FairyL10n.string("common.save", locale: localeCode)) {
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
                                errorMessage = FairyL10n.string("memory.save_failed", locale: localeCode)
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
