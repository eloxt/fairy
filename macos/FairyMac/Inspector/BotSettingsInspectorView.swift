import FairyCore
import Observation
import SwiftUI

@MainActor
@Observable
public final class BotSettingsInspectorViewModel {
    public let session: AppSessionController
    public let botID: String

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

    public func loadAll() async {
        guard let client = try? session.activeAPIClient() else { return }
        isLoading = true
        defer { isLoading = false }
        do {
            async let connectorsResp = client.listBotConnectors(botID: botID)
            async let mcpResp = client.listBotMCPServers(botID: botID)
            let (c, m) = try await (connectorsResp, mcpResp)
            connectors = c.connectors
            mcpServers = m.servers
            personalPolicy = m.personalPolicy
            totalPersonalCount = m.totalPersonalCount
            errorMessage = nil
        } catch {
            errorMessage = session.localizedError(error)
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

/// Tab 3 of Right Inspector: Bot-level connectors, per-bot MCP servers, and Delete Assistant
/// (strictly protecting the default Fairy assistant when `bot.isDefault == true`).
public struct BotSettingsInspectorView: View {
    public let session: AppSessionController
    public let workspace: WorkspaceStore
    public let bot: BotDTO

    @State private var viewModel: BotSettingsInspectorViewModel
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

    public var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            if let err = viewModel.errorMessage ?? deleteErrorMessage, !err.isEmpty {
                Text(err)
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.semanticDanger)
                    .padding(10)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(FairyTheme.semanticDangerSoft, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
            }

            // Card 1: Per-bot Connectors
            VStack(alignment: .leading, spacing: 8) {
                Text(l10n.localized("inspector.settings.connectors_title"))
                    .font(FairyTheme.Typography.body13Medium)
                    .foregroundStyle(FairyTheme.inkPrimary)

                if viewModel.isLoading && viewModel.connectors.isEmpty {
                    ProgressView().controlSize(.small)
                } else if viewModel.connectors.isEmpty {
                    Text(l10n.localized("inspector.settings.connectors_empty"))
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkMuted)
                } else {
                    ForEach(viewModel.connectors, id: \.sourceKey) { item in
                        HStack(spacing: 8) {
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
                            Spacer(minLength: 0)
                            Toggle(
                                item.displayName,
                                isOn: Binding(
                                    get: { item.isEnabled },
                                    set: { next in Task { await viewModel.setConnectorEnabled(item, enabled: next) } }
                                )
                            )
                            .labelsHidden()
                            .toggleStyle(FairySwitchToggleStyle())
                            .accessibilityLabel(item.displayName)
                        }
                        .padding(.vertical, 2)
                    }
                }
            }
            .padding(12)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(FairyTheme.surfaceElevated, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: 10, style: .continuous)
                    .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
            )

            // Card 2: Per-bot MCP Servers
            VStack(alignment: .leading, spacing: 8) {
                HStack {
                    Text(l10n.localized("inspector.settings.mcp_title"))
                        .font(FairyTheme.Typography.body13Medium)
                        .foregroundStyle(FairyTheme.inkPrimary)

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
                            .foregroundStyle(FairyTheme.inkPrimary)
                            .frame(width: 22, height: 22)
                            .background(FairyTheme.inkFillHover, in: RoundedRectangle(cornerRadius: 6, style: .continuous))
                    }
                    .buttonStyle(.plain)
                    .disabled(!viewModel.canAddBotMCP)
                    .help(l10n.localized("mcp.editor.add_title"))
                }

                if viewModel.mcpServers.isEmpty {
                    Text(l10n.localized("inspector.settings.mcp_empty"))
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkMuted)
                } else {
                    ForEach(viewModel.mcpServers) { server in
                        HStack(spacing: 8) {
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
                            .contentShape(Rectangle())
                            .onTapGesture {
                                editingMCPServer = server
                                isPresentingMCPEditor = true
                            }

                            Spacer(minLength: 0)

                            Toggle(
                                server.name,
                                isOn: Binding(
                                    get: { server.isEnabled },
                                    set: { next in Task { await viewModel.setMCPServerEnabled(server, enabled: next) } }
                                )
                            )
                            .labelsHidden()
                            .toggleStyle(FairySwitchToggleStyle())
                            .accessibilityLabel(server.name)

                            Button {
                                pendingDeleteMCPServer = server
                            } label: {
                                Image(systemName: "trash")
                                    .font(.system(size: 11))
                                    .foregroundStyle(FairyTheme.semanticDanger)
                            }
                            .buttonStyle(.plain)
                        }
                        .padding(.vertical, 2)
                    }
                }
            }
            .padding(12)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(FairyTheme.surfaceElevated, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: 10, style: .continuous)
                    .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
            )

            // Card 3: Danger Zone (Default Fairy strictly protected)
            VStack(alignment: .leading, spacing: 8) {
                if bot.isDefault {
                    Text(l10n.localized("inspector.settings.default_bot_protected"))
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkMuted)
                        .fixedSize(horizontal: false, vertical: true)
                } else {
                    Button {
                        showDeleteBotAlert = true
                    } label: {
                        HStack {
                            Image(systemName: "trash")
                                .font(.system(size: 12, weight: .medium))
                            Text(l10n.localized("inspector.settings.delete_bot_action"))
                                .font(FairyTheme.Typography.body13Medium)
                        }
                        .foregroundStyle(FairyTheme.semanticDanger)
                        .frame(maxWidth: .infinity)
                        .frame(height: 32)
                        .background(
                            FairyTheme.semanticDangerSoft,
                            in: RoundedRectangle(cornerRadius: 8, style: .continuous)
                        )
                    }
                    .buttonStyle(.plain)
                }
            }
            .padding(12)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(FairyTheme.surfaceElevated, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: 10, style: .continuous)
                    .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
            )
        }
        .task(id: bot.id) {
            await viewModel.loadAll()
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
}
