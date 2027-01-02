import AppKit
import FairyCore
import Observation
import SwiftUI
import UniformTypeIdentifiers

/// Outcome of importing a skill file or folder via `BotSettingsInspectorViewModel`.
public enum SkillImportOutcome: Sendable, Equatable {
    case imported(SkillDetailDTO)
    case slugConflict(upload: PackagedSkillUpload, details: SkillSlugConflictDetails)
    case busy
    case failed(String)
}

@MainActor
@Observable
public final class BotSettingsInspectorViewModel {
    public let session: AppSessionController
    public let botID: String

    public private(set) var skills: [SkillSummaryDTO] = []
    public private(set) var isImportingSkill: Bool = false
    public private(set) var togglingSkillIDs: Set<String> = []
    public var skillErrorMessage: String?
    public var skillAdaptationHints: [SkillAdaptationHint] = []

    public private(set) var connectors: [BotConnectorItemDTO] = []
    public private(set) var mcpServers: [UserMCPServerDTO] = []
    public private(set) var personalPolicy: PersonalMCPPolicyDTO?
    public private(set) var totalPersonalCount: Int = 0
    public private(set) var isLoading: Bool = false
    public var errorMessage: String?

    public init(session: AppSessionController, botID: String) {
        self.session = session
        self.botID = botID
    }

    public var canAddBotMCP: Bool {
        guard let policy = personalPolicy else { return true }
        guard policy.allowPersonalMCP else { return false }
        if policy.maxPerUser > 0 {
            return totalPersonalCount < policy.maxPerUser
        }
        return true
    }

    public func localizedSkillError(_ error: Error) -> String {
        SkillErrorLocalizer.localize(error, locale: session.languageCoordinator.resolvedBundleCode)
    }

    public func loadAll() async {
        guard let client = try? session.activeAPIClient() else { return }
        isLoading = true
        defer { isLoading = false }
        do {
            async let skillsResp = client.listBotSkills(botID: botID)
            async let connectorsResp = client.listBotConnectors(botID: botID)
            async let mcpResp = client.listBotMCPServers(botID: botID)
            let (s, c, m) = try await (skillsResp, connectorsResp, mcpResp)
            // Defense-in-depth: single-bot settings strictly manages private (`scope == .bot`) skills only.
            skills = s.skills.filter { $0.scope == .bot }
            connectors = c.connectors
            mcpServers = m.servers
            personalPolicy = m.personalPolicy
            totalPersonalCount = m.totalPersonalCount
            errorMessage = nil
            skillErrorMessage = nil
        } catch {
            errorMessage = session.localizedError(error)
        }
    }

    /// Silent refresh triggered by SSE `bot_skills_updated` or version conflict recovery.
    public func reloadSkillsSilently() async {
        guard let client = try? session.activeAPIClient() else { return }
        do {
            let resp = try await client.listBotSkills(botID: botID)
            skills = resp.skills.filter { $0.scope == .bot }
        } catch {
            // Silent background refresh should not disrupt unrelated settings state.
        }
    }

    public func upsertSkillSummary(_ summary: SkillSummaryDTO) {
        guard summary.scope == .bot else { return }
        if let idx = skills.firstIndex(where: { $0.id == summary.id }) {
            skills[idx] = summary
        } else {
            skills.append(summary)
        }
    }

    /// Optimistically toggles a bot skill's enabled state with per-skill locking, `expected_version`,
    /// failure rollback, and automatic silent refresh on `409` version conflict.
    public func setSkillEnabled(_ skill: SkillSummaryDTO, enabled: Bool) async {
        guard !togglingSkillIDs.contains(skill.id) else { return }
        guard let client = try? session.activeAPIClient() else { return }

        togglingSkillIDs.insert(skill.id)
        defer { togglingSkillIDs.remove(skill.id) }

        if let idx = skills.firstIndex(where: { $0.id == skill.id }) {
            skills[idx] = skill.withEnabled(enabled)
        }

        do {
            let updated = try await client.updateBotSkill(
                botID: botID,
                skillID: skill.id,
                request: UpdateBotSkillRequest(expectedVersion: skill.version, isEnabled: enabled)
            )
            upsertSkillSummary(updated.summary)
            skillErrorMessage = nil
        } catch {
            if let idx = skills.firstIndex(where: { $0.id == skill.id }) {
                skills[idx] = skill
            }
            skillErrorMessage = localizedSkillError(error)
            if let apiError = error as? FairyAPIError, apiError.isSkillVersionConflict {
                await reloadSkillsSilently()
            }
        }
    }

    public func deleteSkill(_ skill: SkillSummaryDTO) async {
        guard let client = try? session.activeAPIClient() else { return }
        do {
            _ = try await client.deleteBotSkill(botID: botID, skillID: skill.id)
            skills.removeAll { $0.id == skill.id }
            skillErrorMessage = nil
        } catch {
            skillErrorMessage = localizedSkillError(error)
        }
    }

    /// Packages (when `url` is a folder) or validates (when `url` is a file) off the main thread
    /// and uploads to `POST /v1/bots/{id}/skills/import`.
    public func importSkill(from url: URL) async -> SkillImportOutcome {
        guard !isImportingSkill else { return .busy }
        guard let client = try? session.activeAPIClient() else {
            let msg = localizedSkillError(FairyAPIError.unauthorized)
            skillErrorMessage = msg
            return .failed(msg)
        }
        isImportingSkill = true
        skillErrorMessage = nil
        skillAdaptationHints = []
        defer { isImportingSkill = false }

        do {
            let upload = try await SkillZipPackager.prepareUploadInBackground(from: url)
            return await uploadPreparedSkill(upload, overwrite: false, client: client)
        } catch {
            let msg = localizedSkillError(error)
            skillErrorMessage = msg
            return .failed(msg)
        }
    }

    public func confirmOverwriteImport(upload: PackagedSkillUpload) async -> SkillImportOutcome {
        guard !isImportingSkill else { return .busy }
        guard let client = try? session.activeAPIClient() else {
            let msg = localizedSkillError(FairyAPIError.unauthorized)
            skillErrorMessage = msg
            return .failed(msg)
        }
        isImportingSkill = true
        skillErrorMessage = nil
        defer { isImportingSkill = false }
        return await uploadPreparedSkill(upload, overwrite: true, client: client)
    }

    private func uploadPreparedSkill(
        _ upload: PackagedSkillUpload,
        overwrite: Bool,
        client: FairyAPIClient
    ) async -> SkillImportOutcome {
        do {
            let detail = try await client.importBotSkill(
                botID: botID,
                data: upload.data,
                filename: upload.filename,
                mimeType: upload.mimeType,
                isEnabled: true,
                overwrite: overwrite
            )
            upsertSkillSummary(detail.summary)
            skillErrorMessage = nil
            skillAdaptationHints = detail.effectiveAdaptationHints
            return .imported(detail)
        } catch let apiError as FairyAPIError where !overwrite && apiError.isSkillSlugConflict {
            let fallbackName = (upload.filename as NSString).deletingPathExtension
            let details = apiError.skillSlugConflictDetails
                ?? SkillSlugConflictDetails(slug: fallbackName, existingName: fallbackName)
            return .slugConflict(upload: upload, details: details)
        } catch {
            let msg = localizedSkillError(error)
            skillErrorMessage = msg
            return .failed(msg)
        }
    }

    public func exportSkillZip(_ skill: SkillSummaryDTO) async -> Result<SkillExportPayload, Error> {
        guard let client = try? session.activeAPIClient() else {
            return .failure(FairyAPIError.unauthorized)
        }
        do {
            let payload = try await client.exportBotSkillZip(
                botID: botID,
                skillID: skill.id,
                fallbackSlug: skill.slug
            )
            return .success(payload)
        } catch {
            skillErrorMessage = localizedSkillError(error)
            return .failure(error)
        }
    }

    public func setConnectorEnabled(_ item: BotConnectorItemDTO, enabled: Bool) async {
        guard let client = try? session.activeAPIClient() else { return }
        do {
            let resp = try await client.updateBotConnector(
                botID: botID,
                sourceKey: item.sourceKey,
                isEnabled: enabled
            )
            connectors = resp.connectors
            errorMessage = nil
        } catch {
            errorMessage = session.localizedError(error)
        }
    }

    public func setMCPServerEnabled(_ server: UserMCPServerDTO, enabled: Bool) async {
        guard let client = try? session.activeAPIClient() else { return }
        do {
            let updated = try await client.updateBotMCPServer(
                botID: botID,
                serverID: server.id,
                UpdateMCPServerRequest(isEnabled: enabled)
            )
            upsertServer(updated)
            errorMessage = nil
        } catch {
            errorMessage = session.localizedError(error)
        }
    }

    public func saveServer(_ submission: MCPServerFormSubmission, existing: UserMCPServerDTO?) async -> Error? {
        guard let client = try? session.activeAPIClient() else {
            return FairyAPIError.unauthorized
        }
        do {
            if let existing {
                let updated = try await client.updateBotMCPServer(
                    botID: botID,
                    serverID: existing.id,
                    submission.toUpdateRequest()
                )
                upsertServer(updated)
            } else {
                let created = try await client.createBotMCPServer(botID: botID, submission.toCreateRequest())
                upsertServer(created)
                totalPersonalCount += 1
            }
            errorMessage = nil
            return nil
        } catch {
            return error
        }
    }

    public func testServerConfig(_ submission: MCPServerFormSubmission, existingID: String?) async -> Result<String, Error> {
        guard let client = try? session.activeAPIClient() else {
            return .failure(FairyAPIError.unauthorized)
        }
        do {
            let resp = try await client.testBotMCPServerConfig(
                botID: botID,
                submission.toTestRequest(serverID: existingID)
            )
            let msg = session.languageCoordinator.localized(
                "mcp.test.success",
                args: ["count": "\(resp.toolCount)"]
            )
            return .success(msg)
        } catch {
            return .failure(error)
        }
    }

    public func deleteMCPServer(_ server: UserMCPServerDTO) async {
        guard let client = try? session.activeAPIClient() else { return }
        do {
            _ = try await client.deleteBotMCPServer(botID: botID, serverID: server.id)
            mcpServers.removeAll { $0.id == server.id }
            totalPersonalCount = max(0, totalPersonalCount - 1)
            errorMessage = nil
        } catch {
            errorMessage = session.localizedError(error)
        }
    }

    private func upsertServer(_ server: UserMCPServerDTO) {
        if let idx = mcpServers.firstIndex(where: { $0.id == server.id }) {
            mcpServers[idx] = server
        } else {
            mcpServers.append(server)
        }
    }
}

/// Tab 3 of Right Inspector: Bot private Skills (Section 1), Bot-level Connectors, per-bot MCP servers,
/// and Delete Assistant (strictly protecting the default Fairy assistant when `bot.isDefault == true`).
public struct BotSettingsInspectorView: View {
    private static let skillDropBorderWidth: CGFloat = 1.5

    public let session: AppSessionController
    public let workspace: WorkspaceStore
    public let bot: BotDTO

    @State private var viewModel: BotSettingsInspectorViewModel
    @State private var activeSkillEditorMode: SkillEditorMode?
    @State private var isSkillDropTargeted: Bool = false
    @State private var hostWindow: NSWindow?
    @State private var isPresentingMCPEditor: Bool = false
    @State private var editingMCPServer: UserMCPServerDTO?
    @State private var pendingDeleteMCPServer: UserMCPServerDTO?
    @State private var showDeleteBotAlert: Bool = false
    @State private var deleteErrorMessage: String?

    public init(session: AppSessionController, workspace: WorkspaceStore, bot: BotDTO) {
        self.session = session
        self.workspace = workspace
        self.bot = bot
        _viewModel = State(initialValue: BotSettingsInspectorViewModel(session: session, botID: bot.id))
    }

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    /// Displays the current assistant's attached MCP server count (never misleading global quota).
    public static func mcpCountBadgeText(attachedCount: Int) -> String {
        "\(max(0, attachedCount))"
    }

    /// Formats the single-line skill subtitle (trigger description + optional companion file count, zero badges).
    public static func skillSubtitle(for skill: SkillSummaryDTO, l10n: LanguageCoordinator) -> String {
        if skill.companionCount > 0 {
            let countText = l10n.localized(
                "skill.companion_count_inline",
                args: ["count": "\(skill.companionCount)"]
            )
            return "\(skill.description) · \(countText)"
        }
        return skill.description
    }

    public var body: some View {
        Form {
            if let err = viewModel.errorMessage ?? deleteErrorMessage, !err.isEmpty {
                Section {
                    Text(err)
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.semanticDanger)
                }
            }

            // Section 1: Private Bot Skills (strictly `scope = 'bot'`, 0 badges, 0 capacity bar)
            Section {
                VStack(alignment: .leading, spacing: 8) {
                    if viewModel.isImportingSkill {
                        HStack(spacing: 8) {
                            ProgressView().controlSize(.small)
                            Text(l10n.localized("common.loading"))
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkSecondary)
                        }
                        .padding(.vertical, 2)
                    } else if viewModel.isLoading && viewModel.skills.isEmpty {
                        ProgressView().controlSize(.small)
                    } else if viewModel.skills.isEmpty {
                        Text(l10n.localized("skill.empty.macos"))
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.inkMuted)
                            .fixedSize(horizontal: false, vertical: true)
                    } else {
                        ForEach(Array(viewModel.skills.enumerated()), id: \.element.id) { index, skill in
                            if index > 0 {
                                Divider()
                            }
                            skillRow(for: skill)
                        }
                    }

                    if !viewModel.skillAdaptationHints.isEmpty {
                        SkillAdaptationHintsStripMac(hints: viewModel.skillAdaptationHints, l10n: l10n)
                    }

                    if let skillErr = viewModel.skillErrorMessage, !skillErr.isEmpty {
                        Text(skillErr)
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.semanticDanger)
                            .fixedSize(horizontal: false, vertical: true)
                    }

                    if isSkillDropTargeted {
                        HStack(spacing: 6) {
                            Image(systemName: "square.and.arrow.down")
                                .font(.system(size: 11, weight: .medium))
                                .foregroundStyle(FairyTheme.inkSecondary)
                            Text(l10n.localized("skill.action.drop_hint"))
                                .font(FairyTheme.Typography.caption12Medium)
                                .foregroundStyle(FairyTheme.inkPrimary)
                        }
                        .frame(maxWidth: .infinity)
                        .padding(.vertical, 6)
                    }
                }
                .padding(.vertical, isSkillDropTargeted ? 4 : 0)
                .padding(.horizontal, isSkillDropTargeted ? 4 : 0)
                .background(
                    isSkillDropTargeted ? FairyTheme.inkFillHover : Color.clear,
                    in: RoundedRectangle(cornerRadius: 10, style: .continuous)
                )
                .overlay(
                    RoundedRectangle(cornerRadius: 10, style: .continuous)
                        .stroke(
                            isSkillDropTargeted ? FairyTheme.accentPrimary.opacity(0.45) : Color.clear,
                            style: StrokeStyle(lineWidth: Self.skillDropBorderWidth, dash: [5, 4])
                        )
                )
                .contentShape(Rectangle())
                .onDrop(of: [.fileURL], isTargeted: $isSkillDropTargeted) { providers in
                    handleSkillDrop(providers: providers)
                }
            } header: {
                HStack(spacing: 6) {
                    Text(l10n.localized("skill.section.title"))
                    Spacer(minLength: 0)
                    if !viewModel.skills.isEmpty {
                        Text("\(viewModel.skills.count)")
                            .font(FairyTheme.Typography.micro11)
                            .foregroundStyle(FairyTheme.inkMuted)
                            .fairyMonospacedDigits()
                    }

                    Menu {
                        Button {
                            presentImportOpenPanel()
                        } label: {
                            Label(l10n.localized("skill.action.import"), systemImage: "square.and.arrow.down")
                        }

                        Button {
                            activeSkillEditorMode = .create
                        } label: {
                            Label(l10n.localized("skill.action.new_ellipsis"), systemImage: "plus")
                        }
                    } label: {
                        Image(systemName: "plus")
                            .font(.system(size: 11, weight: .semibold))
                            .foregroundStyle(FairyTheme.inkSecondary)
                            .frame(width: 22, height: 22)
                            .background(
                                FairyTheme.inkFillHover.opacity(0.6),
                                in: RoundedRectangle(cornerRadius: 6, style: .continuous)
                            )
                            .contentShape(RoundedRectangle(cornerRadius: 6, style: .continuous))
                    }
                    .menuStyle(.borderlessButton)
                    .menuIndicator(.hidden)
                    .frame(width: 22, height: 22)
                    .disabled(viewModel.isImportingSkill)
                    .help(l10n.localized("skill.action.add"))
                    .accessibilityLabel(l10n.localized("skill.action.add"))
                }
            }

            // Section 2: Per-bot Connectors
            Section(l10n.localized("inspector.settings.connectors_title")) {
                if viewModel.isLoading && viewModel.connectors.isEmpty {
                    ProgressView().controlSize(.small)
                } else if viewModel.connectors.isEmpty {
                    Text(l10n.localized("inspector.settings.connectors_empty"))
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkMuted)
                } else {
                    ForEach(viewModel.connectors, id: \.sourceKey) { item in
                        HStack(alignment: .center, spacing: 8) {
                            VStack(alignment: .leading, spacing: 2) {
                                Text(item.displayName)
                                    .font(FairyTheme.Typography.body13)
                                    .foregroundStyle(FairyTheme.inkPrimary)
                                    .lineLimit(1)
                                if let acct = item.accountLabel, !acct.isEmpty {
                                    Text(acct)
                                        .font(FairyTheme.Typography.micro11)
                                        .foregroundStyle(FairyTheme.inkMuted)
                                        .lineLimit(1)
                                }
                            }
                            .frame(maxWidth: .infinity, alignment: .leading)

                            Toggle(
                                item.displayName,
                                isOn: Binding(
                                    get: { item.isEnabled },
                                    set: { next in Task { await viewModel.setConnectorEnabled(item, enabled: next) } }
                                )
                            )
                            .labelsHidden()
                            .toggleStyle(.switch)
                            .controlSize(.small)
                            .accessibilityLabel(item.displayName)
                        }
                    }
                }
            }

            // Section 3: Per-bot MCP Servers
            Section {
                if viewModel.mcpServers.isEmpty {
                    Text(l10n.localized("inspector.settings.mcp_empty"))
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkMuted)
                } else {
                    ForEach(viewModel.mcpServers) { server in
                        HStack(alignment: .center, spacing: 10) {
                            VStack(alignment: .leading, spacing: 2) {
                                Text(server.name)
                                    .font(FairyTheme.Typography.body13)
                                    .foregroundStyle(FairyTheme.inkPrimary)
                                    .lineLimit(1)
                                Text(server.endpointURL)
                                    .font(FairyTheme.Typography.micro11)
                                    .foregroundStyle(FairyTheme.inkMuted)
                                    .lineLimit(1)
                                    .truncationMode(.middle)
                            }
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .contentShape(Rectangle())
                            .onTapGesture {
                                editingMCPServer = server
                                isPresentingMCPEditor = true
                            }

                            Toggle(
                                server.name,
                                isOn: Binding(
                                    get: { server.isEnabled },
                                    set: { next in Task { await viewModel.setMCPServerEnabled(server, enabled: next) } }
                                )
                            )
                            .labelsHidden()
                            .toggleStyle(.switch)
                            .controlSize(.small)
                            .accessibilityLabel(server.name)

                            Button(role: .destructive) {
                                pendingDeleteMCPServer = server
                            } label: {
                                Image(systemName: "trash")
                                    .font(.system(size: 11, weight: .medium))
                            }
                            .buttonStyle(
                                FairyIconButtonStyle(
                                    size: 24,
                                    cornerRadius: 6,
                                    isDestructive: true,
                                    normalForeground: FairyTheme.inkMuted
                                )
                            )
                            .help(l10n.localized("common.delete"))
                            .accessibilityLabel(l10n.localized("common.delete"))
                        }
                        .contextMenu {
                            Button(l10n.localized("common.edit")) {
                                editingMCPServer = server
                                isPresentingMCPEditor = true
                            }
                            Divider()
                            Button(l10n.localized("common.delete"), role: .destructive) {
                                pendingDeleteMCPServer = server
                            }
                        }
                    }
                }
            } header: {
                HStack(spacing: 6) {
                    Text(l10n.localized("inspector.settings.mcp_title"))
                    Spacer(minLength: 0)
                    Text(Self.mcpCountBadgeText(attachedCount: viewModel.mcpServers.count))
                        .font(FairyTheme.Typography.micro11)
                        .foregroundStyle(FairyTheme.inkMuted)
                        .fairyMonospacedDigits()

                    Button {
                        editingMCPServer = nil
                        isPresentingMCPEditor = true
                    } label: {
                        Image(systemName: "plus")
                            .font(.system(size: 11, weight: .semibold))
                    }
                    .buttonStyle(FairyIconButtonStyle(size: 22, cornerRadius: 6))
                    .disabled(!viewModel.canAddBotMCP)
                    .help(l10n.localized("mcp.editor.add_title"))
                    .accessibilityLabel(l10n.localized("mcp.editor.add_title"))
                }
            }

            // Section 4: Danger Zone (Default Fairy strictly protected)
            Section {
                if bot.isDefault {
                    Text(l10n.localized("inspector.settings.default_bot_protected"))
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkMuted)
                        .fixedSize(horizontal: false, vertical: true)
                } else {
                    Button(role: .destructive) {
                        showDeleteBotAlert = true
                    } label: {
                        Label(l10n.localized("inspector.settings.delete_bot_action"), systemImage: "trash")
                            .font(FairyTheme.Typography.body13Medium)
                            .foregroundStyle(FairyTheme.semanticDanger)
                            .frame(maxWidth: .infinity)
                    }
                    .buttonStyle(
                        FairyInteractiveRowButtonStyle(
                            cornerRadius: 8,
                            horizontalPadding: 10,
                            verticalPadding: 6,
                            isDestructive: true
                        )
                    )
                }
            }
        }
        .formStyle(.grouped)
        .fairyInspectorGroupedSurface()
        .fairyNativeAccentGuard()
        .background(SkillHostWindowAccessor { win in hostWindow = win })
        .task(id: bot.id) {
            await viewModel.loadAll()
        }
        .onReceive(NotificationCenter.default.publisher(for: .fairyBotSkillsDidUpdate)) { notification in
            if let notifiedBotID = notification.userInfo?["bot_id"] as? String,
               !notifiedBotID.isEmpty,
               notifiedBotID != bot.id {
                return
            }
            Task { await viewModel.reloadSkillsSilently() }
        }
        .sheet(item: $activeSkillEditorMode) { mode in
            SkillEditorSheetView(
                mode: mode,
                botID: bot.id,
                session: session,
                l10n: l10n,
                onSaved: { saved in
                    viewModel.upsertSkillSummary(saved.summary)
                    viewModel.skillAdaptationHints = saved.effectiveAdaptationHints
                    viewModel.skillErrorMessage = nil
                },
                onDismiss: {
                    activeSkillEditorMode = nil
                }
            )
        }
        .sheet(isPresented: $isPresentingMCPEditor) {
            MCPServerEditorSheetView(
                existingServer: editingMCPServer,
                l10n: l10n,
                onTest: { submission in
                    await viewModel.testServerConfig(submission, existingID: editingMCPServer?.id)
                },
                onSave: { submission in
                    await viewModel.saveServer(submission, existing: editingMCPServer)
                },
                onDismiss: {
                    isPresentingMCPEditor = false
                    editingMCPServer = nil
                }
            )
        }
        .alert(
            l10n.localized("connections.mcp.delete_confirm_title"),
            isPresented: Binding(
                get: { pendingDeleteMCPServer != nil },
                set: { if !$0 { pendingDeleteMCPServer = nil } }
            )
        ) {
            Button(l10n.localized("common.cancel"), role: .cancel) {
                pendingDeleteMCPServer = nil
            }
            Button(l10n.localized("common.delete"), role: .destructive) {
                if let server = pendingDeleteMCPServer {
                    pendingDeleteMCPServer = nil
                    Task { await viewModel.deleteMCPServer(server) }
                }
            }
        } message: {
            if let server = pendingDeleteMCPServer {
                Text(l10n.localized("inspector.settings.mcp_delete_confirm_message", args: ["name": server.name]))
            }
        }
        .alert(l10n.localized("inspector.settings.delete_confirm_title"), isPresented: $showDeleteBotAlert) {
            Button(l10n.localized("common.cancel"), role: .cancel) {}
            Button(l10n.localized("inspector.settings.delete_bot_action"), role: .destructive) {
                Task { @MainActor in
                    do {
                        try await workspace.deleteBot(id: bot.id)
                    } catch {
                        deleteErrorMessage = session.localizedError(error)
                    }
                }
            }
        } message: {
            Text(l10n.localized("inspector.settings.delete_confirm_message", args: ["name": bot.name]))
        }
    }

    // MARK: - Skill Row & Native Sheet-Modal Actions

    @ViewBuilder
    private func skillRow(for skill: SkillSummaryDTO) -> some View {
        HStack(alignment: .center, spacing: 10) {
            VStack(alignment: .leading, spacing: 2) {
                Text(skill.name)
                    .font(FairyTheme.Typography.body13)
                    .foregroundStyle(FairyTheme.inkPrimary)
                    .lineLimit(1)
                    .truncationMode(.tail)

                Text(Self.skillSubtitle(for: skill, l10n: l10n))
                    .font(FairyTheme.Typography.micro11)
                    .foregroundStyle(FairyTheme.inkMuted)
                    .lineLimit(1)
                    .truncationMode(.tail)
                    .fairyMonospacedDigits()
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .contentShape(Rectangle())
            .onTapGesture {
                activeSkillEditorMode = .edit(skillID: skill.id, initialSummary: skill)
            }

            Toggle(
                skill.name,
                isOn: Binding(
                    get: { skill.isEnabled },
                    set: { next in Task { await viewModel.setSkillEnabled(skill, enabled: next) } }
                )
            )
            .labelsHidden()
            .toggleStyle(.switch)
            .controlSize(.small)
            .disabled(viewModel.togglingSkillIDs.contains(skill.id))
            .accessibilityLabel(skill.name)

            Button(role: .destructive) {
                presentDeleteSkillAlert(for: skill)
            } label: {
                Image(systemName: "trash")
                    .font(.system(size: 11, weight: .medium))
            }
            .buttonStyle(
                FairyIconButtonStyle(
                    size: 24,
                    cornerRadius: 6,
                    isDestructive: true,
                    normalForeground: FairyTheme.inkMuted
                )
            )
            .help(l10n.localized("common.delete"))
            .accessibilityLabel(l10n.localized("common.delete"))
        }
        .contextMenu {
            Button(l10n.localized("common.edit")) {
                activeSkillEditorMode = .edit(skillID: skill.id, initialSummary: skill)
            }
            Button(l10n.localized("skill.action.export_zip_ellipsis")) {
                exportSkill(skill)
            }
            Divider()
            Button(l10n.localized("common.delete"), role: .destructive) {
                presentDeleteSkillAlert(for: skill)
            }
        }
    }

    private func resolvedHostWindow() -> NSWindow? {
        hostWindow ?? NSApp.keyWindow ?? NSApp.mainWindow
    }

    private func presentImportOpenPanel() {
        guard !viewModel.isImportingSkill else { return }
        guard let targetWindow = resolvedHostWindow() else {
            viewModel.skillErrorMessage = l10n.localized("error.unknown")
            return
        }
        guard targetWindow.attachedSheet == nil else {
            return
        }
        let panel = NSOpenPanel()
        panel.canChooseFiles = true
        panel.canChooseDirectories = true
        panel.allowsMultipleSelection = false
        panel.canCreateDirectories = false
        var types: [UTType] = [.folder, .zip, .plainText]
        if let md = UTType(filenameExtension: "md") { types.append(md) }
        if let markdown = UTType(filenameExtension: "markdown") { types.append(markdown) }
        if let skill = UTType(filenameExtension: "skill") { types.append(skill) }
        panel.allowedContentTypes = types

        panel.beginSheetModal(for: targetWindow) { response in
            guard response == .OK, let selectedURL = panel.url else { return }
            Task { @MainActor in
                await runImportFlow(from: selectedURL)
            }
        }
    }

    private func handleSkillDrop(providers: [NSItemProvider]) -> Bool {
        guard !viewModel.isImportingSkill else { return false }
        guard let provider = providers.first(where: { $0.hasItemConformingToTypeIdentifier(UTType.fileURL.identifier) }) else {
            return false
        }
        provider.loadItem(forTypeIdentifier: UTType.fileURL.identifier, options: nil) { item, _ in
            let url: URL?
            if let data = item as? Data {
                url = URL(dataRepresentation: data, relativeTo: nil)
            } else if let directURL = item as? URL {
                url = directURL
            } else if let nsURL = item as? NSURL {
                url = nsURL as URL
            } else {
                url = nil
            }
            guard let resolvedURL = url else { return }
            Task { @MainActor in
                await runImportFlow(from: resolvedURL)
            }
        }
        return true
    }

    private func runImportFlow(from url: URL) async {
        let outcome = await viewModel.importSkill(from: url)
        if case .slugConflict(let upload, let details) = outcome {
            presentOverwriteConflictAlert(upload: upload, details: details)
        }
    }

    private func presentOverwriteConflictAlert(upload: PackagedSkillUpload, details: SkillSlugConflictDetails) {
        guard let targetWindow = resolvedHostWindow() else {
            viewModel.skillErrorMessage = l10n.localized("error.unknown")
            return
        }
        let alert = SkillAlertFactory.makeOverwriteConflictAlert(existingName: details.existingName, l10n: l10n)
        alert.beginSheetModal(for: targetWindow) { response in
            guard response == .alertSecondButtonReturn else { return }
            Task { @MainActor in
                _ = await viewModel.confirmOverwriteImport(upload: upload)
            }
        }
    }

    private func presentDeleteSkillAlert(for skill: SkillSummaryDTO) {
        guard let targetWindow = resolvedHostWindow() else {
            viewModel.skillErrorMessage = l10n.localized("error.unknown")
            return
        }
        let alert = SkillAlertFactory.makeDeleteAlert(skillName: skill.name, l10n: l10n)
        alert.beginSheetModal(for: targetWindow) { response in
            guard response == .alertSecondButtonReturn else { return }
            Task { @MainActor in
                await viewModel.deleteSkill(skill)
            }
        }
    }

    private func exportSkill(_ skill: SkillSummaryDTO) {
        Task { @MainActor in
            let result = await viewModel.exportSkillZip(skill)
            guard case .success(let payload) = result else { return }
            guard let targetWindow = resolvedHostWindow() else {
                viewModel.skillErrorMessage = l10n.localized("error.unknown")
                return
            }
            let panel = NSSavePanel()
            panel.allowedContentTypes = [.zip]
            panel.nameFieldStringValue = payload.filename
            panel.canCreateDirectories = true
            panel.beginSheetModal(for: targetWindow) { response in
                guard response == .OK, let destURL = panel.url else { return }
                Task { @MainActor in
                    do {
                        try payload.data.write(to: destURL, options: .atomic)
                    } catch {
                        viewModel.skillErrorMessage = viewModel.localizedSkillError(error)
                    }
                }
            }
        }
    }
}
