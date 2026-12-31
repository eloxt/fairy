import FairyCore
import SwiftUI

/// Standalone Connections Sheet (`fairy-ios-ui-spec-v2-0.md` §三.6) launched from the
/// `BotDrawerView` bottom-right floating capsule:
/// 1. `Apps` (OAuth connectors with `36×36 r9` real `icon_url` badge, Sync Tools, Disconnect confirmation)
/// 2. `Shared Tools` (platform-shared MCP toggles with `Read-only` & `Local` pills)
/// 3. `Custom Connections` (personal MCP CRUD, quota `X / max`, inline enable toggle, Test, delete confirmation)
/// 4. `Online Desktop Devices` (strictly conditional: rendered ONLY when `!session.onlineDesktopDevices.isEmpty`).
public struct ConnectionsSheet: View {
    @ObservedObject public var session: AppSessionController
    @Environment(\.dismiss) private var dismiss

    @State private var oauthConnectors: [ConnectorAppDTO] = []
    @State private var emailAccounts: [EmailAccountDTO] = []
    @State private var sharedMCP: [UserMCPServerDTO] = []
    @State private var personalMCP: [UserMCPServerDTO] = []
    @State private var allowPersonalMCP = true
    @State private var maxPerUser = 0
    @State private var totalPersonalCount = 0

    @State private var showAddEmail = false
    @State private var editingEmail: EmailAccountDTO?
    @State private var pendingDeleteEmail: EmailAccountDTO?
    @State private var togglingEmailIDs: Set<String> = []
    @State private var showAddMCP = false
    @State private var editingMCP: UserMCPServerDTO?
    @State private var pendingDisconnectApp: ConnectorAppDTO?
    @State private var pendingDeleteMCP: UserMCPServerDTO?
    @State private var oauthPresenter = OAuthSessionPresenter()
    @State private var statusMessage: String?
    @State private var statusIsError = false

    public init(session: AppSessionController) {
        self.session = session
    }

    private var localeCode: String {
        session.resolvedBundleCode
    }

    public var body: some View {
        NavigationStack {
            List {
                if let statusMessage {
                    Section {
                        Text(statusMessage)
                            .font(.system(size: 13))
                            .foregroundStyle(statusIsError ? MonochromeTokens.semanticDanger : MonochromeTokens.inkSecondary)
                    }
                }

                // Section 1: Apps (OAuth)
                appsSection

                // Section 1.5: Hosted Email Accounts (V4.3 Phase 1)
                emailAccountsSection

                // Section 2: Shared Tools
                if !sharedMCP.isEmpty {
                    sharedToolsSection
                }

                // Section 3: Custom Connections (Personal MCP)
                customConnectionsSection

                // Section 4: Online Desktop Devices (conditional)
                if !session.onlineDesktopDevices.isEmpty {
                    onlineDesktopsSection
                }
            }
            .listStyle(.insetGrouped)
            .navigationTitle(FairyL10n.string("connections.title", locale: localeCode))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) {
                    Button(FairyL10n.string("common.done", locale: localeCode)) {
                        dismiss()
                    }
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                }
            }
            .sheet(isPresented: $showAddEmail) {
                EmailAccountFormSheet(
                    title: FairyL10n.string("connections.email.add_title", locale: localeCode),
                    existing: nil,
                    apiClient: session.apiClient,
                    localeCode: localeCode
                ) {
                    setStatus(FairyL10n.string("connections.email.saved_toast", locale: localeCode), isError: false)
                    await load()
                }
            }
            .sheet(item: $editingEmail) { account in
                EmailAccountFormSheet(
                    title: FairyL10n.string("connections.email.edit_title", locale: localeCode),
                    existing: account,
                    apiClient: session.apiClient,
                    localeCode: localeCode,
                    onSaved: {
                        setStatus(FairyL10n.string("connections.email.saved_toast", locale: localeCode), isError: false)
                        await load()
                    },
                    onDelete: { deleted in
                        await deleteEmailAccount(deleted)
                    }
                )
            }
            .confirmationDialog(
                FairyL10n.string(
                    "connections.email.delete_title",
                    locale: localeCode,
                    args: ["email": pendingDeleteEmail?.emailAddress ?? ""]
                ),
                isPresented: Binding(
                    get: { pendingDeleteEmail != nil },
                    set: { if !$0 { pendingDeleteEmail = nil } }
                ),
                titleVisibility: .visible
            ) {
                Button(FairyL10n.string("common.delete", locale: localeCode), role: .destructive) {
                    if let account = pendingDeleteEmail {
                        pendingDeleteEmail = nil
                        Task { await deleteEmailAccount(account) }
                    }
                }
                Button(FairyL10n.string("common.cancel", locale: localeCode), role: .cancel) {
                    pendingDeleteEmail = nil
                }
            } message: {
                if let account = pendingDeleteEmail {
                    Text(EmailAccountFormSheet.deleteConfirmationMessage(for: account, locale: localeCode))
                } else {
                    Text(FairyL10n.string("connections.email.delete_message", locale: localeCode))
                }
            }
            .sheet(isPresented: $showAddMCP) {
                MCPServerFormSheet(
                    title: FairyL10n.string("connections.custom.add_title", locale: localeCode),
                    existing: nil,
                    localeCode: localeCode
                ) { req in
                    guard let client = session.apiClient else {
                        setStatus(FairyL10n.string("session.error.not_connected", locale: localeCode), isError: true)
                        return false
                    }
                    do {
                        _ = try await client.createPersonalMCPServer(req)
                        await load()
                        return true
                    } catch {
                        setStatus(FairyErrorLocalizer.localize(error, locale: localeCode), isError: true)
                        return false
                    }
                }
            }
            .sheet(item: $editingMCP) { server in
                MCPServerFormSheet(
                    title: FairyL10n.string("connections.custom.edit_title", locale: localeCode),
                    existing: server,
                    localeCode: localeCode
                ) { req in
                    guard let client = session.apiClient else {
                        setStatus(FairyL10n.string("session.error.not_connected", locale: localeCode), isError: true)
                        return false
                    }
                    do {
                        _ = try await client.updatePersonalMCPServer(
                            id: server.id,
                            UpdateMCPServerRequest(
                                name: req.name,
                                description: req.description,
                                endpointURL: req.endpointURL,
                                transport: .streamableHTTP,
                                allowPrivateIP: req.allowPrivateIP,
                                authType: req.authType,
                                authHeaderName: req.authHeaderName,
                                authSecret: req.authSecret,
                                customHeaders: req.customHeaders,
                                forceReadOnly: req.forceReadOnly
                            )
                        )
                        await load()
                        return true
                    } catch {
                        setStatus(FairyErrorLocalizer.localize(error, locale: localeCode), isError: true)
                        return false
                    }
                }
            }
            .confirmationDialog(
                FairyL10n.string(
                    "connections.apps.disconnect_title",
                    locale: localeCode,
                    args: ["name": pendingDisconnectApp?.name ?? ""]
                ),
                isPresented: Binding(
                    get: { pendingDisconnectApp != nil },
                    set: { if !$0 { pendingDisconnectApp = nil } }
                ),
                titleVisibility: .visible
            ) {
                Button(FairyL10n.string("connections.apps.disconnect", locale: localeCode), role: .destructive) {
                    if let app = pendingDisconnectApp {
                        pendingDisconnectApp = nil
                        Task { await disconnectOAuth(app) }
                    }
                }
                Button(FairyL10n.string("common.cancel", locale: localeCode), role: .cancel) {
                    pendingDisconnectApp = nil
                }
            } message: {
                Text(FairyL10n.string("connections.apps.disconnect_message", locale: localeCode))
            }
            .confirmationDialog(
                FairyL10n.string(
                    "connections.custom.delete_title",
                    locale: localeCode,
                    args: ["name": pendingDeleteMCP?.name ?? ""]
                ),
                isPresented: Binding(
                    get: { pendingDeleteMCP != nil },
                    set: { if !$0 { pendingDeleteMCP = nil } }
                ),
                titleVisibility: .visible
            ) {
                Button(FairyL10n.string("common.delete", locale: localeCode), role: .destructive) {
                    if let server = pendingDeleteMCP {
                        pendingDeleteMCP = nil
                        Task { await deletePersonalMCP(server) }
                    }
                }
                Button(FairyL10n.string("common.cancel", locale: localeCode), role: .cancel) {
                    pendingDeleteMCP = nil
                }
            } message: {
                Text(FairyL10n.string("connections.custom.delete_message", locale: localeCode))
            }
            .refreshable {
                await load()
                await session.refreshOnlineDesktopDevices()
            }
            .task {
                await load()
                await session.refreshOnlineDesktopDevices()
            }
            .onReceive(NotificationCenter.default.publisher(for: Notification.Name("FairyConnectionsDidUpdate"))) { _ in
                Task { await load() }
            }
            .onDisappear {
                oauthPresenter.cancel()
            }
        }
    }

    // MARK: - Section 1: Apps (OAuth)

    private var appsSection: some View {
        Section(FairyL10n.string("connections.apps", locale: localeCode)) {
            if oauthConnectors.isEmpty {
                Text(FairyL10n.string("connections.apps.empty", locale: localeCode))
                    .font(.system(size: 13.5))
                    .foregroundStyle(MonochromeTokens.inkMuted)
            } else {
                ForEach(oauthConnectors) { app in
                    HStack(spacing: 12) {
                        ConnectorIconBadge(
                            iconURL: app.iconURL,
                            displayName: app.name,
                            size: 36,
                            cornerRadius: 9,
                            client: session.apiClient
                        )

                        VStack(alignment: .leading, spacing: 3) {
                            HStack(spacing: 6) {
                                Text(app.name)
                                    .font(.system(size: 15, weight: .medium))
                                    .foregroundStyle(MonochromeTokens.inkPrimary)
                                    .lineLimit(1)
                                if app.forceReadOnly {
                                    capabilityPill(FairyL10n.string("connections.read_only", locale: localeCode))
                                }
                                if app.allowPrivateIP {
                                    capabilityPill(FairyL10n.string("connections.local", locale: localeCode))
                                }
                            }
                            Text(oauthSubtitle(app))
                                .font(.system(size: 12))
                                .foregroundStyle(app.status == .error || app.status == .needsReauth ? MonochromeTokens.semanticDanger : MonochromeTokens.inkMuted)
                                .lineLimit(1)
                        }

                        Spacer(minLength: 6)

                        if app.status == .connected {
                            Menu(FairyL10n.string("connections.apps.connected", locale: localeCode)) {
                                Button(FairyL10n.string("connections.apps.sync_tools", locale: localeCode)) {
                                    Task { await syncOAuth(app) }
                                }
                                Button(FairyL10n.string("connections.apps.disconnect", locale: localeCode), role: .destructive) {
                                    pendingDisconnectApp = app
                                }
                            }
                            .font(.system(size: 13, weight: .medium))
                            .fixedSize()
                        } else {
                            Button(
                                FairyL10n.string(
                                    app.status == .needsReauth ? "connections.apps.reconnect" : "connections.apps.connect",
                                    locale: localeCode
                                )
                            ) {
                                Task { await connectOAuth(app) }
                            }
                            .font(.system(size: 13, weight: .semibold))
                            .buttonStyle(.bordered)
                            .controlSize(.small)
                            .fixedSize()
                        }
                    }
                    .padding(.vertical, 2)
                }
            }
        }
    }

    // MARK: - Section 1.5: Hosted Email Accounts (V4.3 Phase 1)

    private var emailAccountsSection: some View {
        Section(FairyL10n.string("connections.email.section_title", locale: localeCode)) {
            if emailAccounts.isEmpty {
                Text(FairyL10n.string("connections.email.empty", locale: localeCode))
                    .font(.system(size: 13.5))
                    .foregroundStyle(MonochromeTokens.inkMuted)
            } else {
                ForEach(emailAccounts) { account in
                    HStack(spacing: 12) {
                        Button {
                            editingEmail = account
                        } label: {
                            HStack(spacing: 12) {
                                RoundedRectangle(cornerRadius: 9, style: .continuous)
                                    .fill(MonochromeTokens.surfaceSecondary)
                                    .frame(width: 36, height: 36)
                                    .overlay(
                                        Image(systemName: "envelope")
                                            .font(.system(size: 15, weight: .medium))
                                            .foregroundStyle(MonochromeTokens.inkPrimary)
                                    )

                                VStack(alignment: .leading, spacing: 3) {
                                    HStack(spacing: 6) {
                                        Text(account.primaryTitle)
                                            .font(.system(size: 15, weight: .medium))
                                            .foregroundStyle(MonochromeTokens.inkPrimary)
                                            .lineLimit(1)
                                        if account.isDefault {
                                            capabilityPill(FairyL10n.string("connections.email.default_badge", locale: localeCode))
                                        }
                                        if account.allowPrivateIP {
                                            capabilityPill(FairyL10n.string("connections.local", locale: localeCode))
                                        }
                                    }
                                    HStack(spacing: 5) {
                                        if account.status == .needsReauth || account.status == .error {
                                            Circle()
                                                .fill(emailStatusColor(account.status))
                                                .frame(width: 6, height: 6)
                                        }
                                        Text(Self.emailAccountSubtitle(account, locale: localeCode))
                                            .font(.system(size: 12))
                                            .foregroundStyle(emailStatusForeground(account.status))
                                            .lineLimit(1)
                                    }
                                }
                            }
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .contentShape(Rectangle())
                        }
                        .buttonStyle(.plain)

                        Toggle(
                            account.emailAddress,
                            isOn: Binding(
                                get: { account.status != .disabled },
                                set: { enabled in
                                    Task { await toggleEmailAccount(account, enabled: enabled) }
                                }
                            )
                        )
                        .labelsHidden()
                        .disabled(togglingEmailIDs.contains(account.id))
                        .accessibilityLabel(account.emailAddress)

                        Image(systemName: "chevron.right")
                            .font(.system(size: 12, weight: .semibold))
                            .foregroundStyle(MonochromeTokens.inkMuted)
                    }
                    .padding(.vertical, 2)
                    .contextMenu {
                        Button(FairyL10n.string("connections.email.test", locale: localeCode)) {
                            Task { await testEmailAccount(account) }
                        }
                        Button(FairyL10n.string("connections.email.edit_title", locale: localeCode)) {
                            editingEmail = account
                        }
                        if !account.isDefault {
                            Button(FairyL10n.string("connections.email.set_default", locale: localeCode)) {
                                Task { await setDefaultEmailAccount(account) }
                            }
                        }
                        Divider()
                        Button(role: .destructive) {
                            pendingDeleteEmail = account
                        } label: {
                            Label(
                                FairyL10n.string("connections.email.delete_action", locale: localeCode),
                                systemImage: "trash"
                            )
                        }
                    }
                    .swipeActions(edge: .trailing) {
                        Button(role: .destructive) {
                            pendingDeleteEmail = account
                        } label: {
                            Label(FairyL10n.string("common.delete", locale: localeCode), systemImage: "trash")
                        }
                    }
                }
            }

            Button {
                showAddEmail = true
            } label: {
                Label(
                    FairyL10n.string("connections.email.add", locale: localeCode),
                    systemImage: "plus.circle"
                )
                .foregroundStyle(MonochromeTokens.inkPrimary)
            }
        }
    }

    private func emailStatusColor(_ status: EmailAccountStatus) -> Color {
        switch status {
        case .connected: return MonochromeTokens.semanticSuccess
        case .needsReauth: return MonochromeTokens.semanticWarning
        case .error: return MonochromeTokens.semanticDanger
        case .disabled, .unknown: return MonochromeTokens.inkMuted
        }
    }

    private func emailStatusForeground(_ status: EmailAccountStatus) -> Color {
        switch status {
        case .needsReauth: return MonochromeTokens.semanticWarning
        case .error: return MonochromeTokens.semanticDanger
        case .connected, .disabled, .unknown: return MonochromeTokens.inkMuted
        }
    }

    public static func emailToggleUpdateRequest(enabled: Bool) -> UpdateEmailAccountRequest {
        UpdateEmailAccountRequest(status: enabled ? .connected : .disabled)
    }

    public static func emailAccountSubtitle(_ account: EmailAccountDTO, locale: String) -> String {
        var parts: [String] = []
        if let secondary = account.secondarySubtitle {
            parts.append(secondary)
        }
        switch account.status {
        case .connected:
            if parts.isEmpty {
                parts.append(FairyL10n.string("connections.email.status.connected", locale: locale))
            }
        case .needsReauth:
            parts.append(FairyL10n.string("connections.email.status.needs_reauth", locale: locale))
        case .error:
            parts.append(FairyL10n.string("connections.email.status.error", locale: locale))
        case .disabled, .unknown:
            parts.append(FairyL10n.string("connections.email.status.disabled", locale: locale))
        }
        if account.status != .disabled && !account.sendEnabled {
            parts.append(FairyL10n.string("connections.email.receive_only_badge", locale: locale))
        }
        return parts.joined(separator: " · ")
    }

    // MARK: - Section 2: Shared Tools

    private var sharedToolsSection: some View {
        Section(FairyL10n.string("connections.shared_tools", locale: localeCode)) {
            ForEach(sharedMCP) { server in
                Toggle(
                    isOn: Binding(
                        get: { server.userEnabled ?? server.isEnabled },
                        set: { enabled in
                            Task {
                                do {
                                    _ = try await session.apiClient?.updateSharedMCPPreference(id: server.id, isEnabled: enabled)
                                    await load()
                                } catch {
                                    FairyHaptics.error()
                                    setStatus(FairyErrorLocalizer.localize(error, locale: localeCode), isError: true)
                                }
                            }
                        }
                    )
                ) {
                    VStack(alignment: .leading, spacing: 3) {
                        HStack(spacing: 6) {
                            Text(server.name)
                                .font(.system(size: 15, weight: .medium))
                                .foregroundStyle(MonochromeTokens.inkPrimary)
                                .lineLimit(1)
                            if server.forceReadOnly {
                                capabilityPill(FairyL10n.string("connections.read_only", locale: localeCode))
                            }
                            if server.allowPrivateIP {
                                capabilityPill(FairyL10n.string("connections.local", locale: localeCode))
                            }
                        }
                        if !server.description.isEmpty {
                            Text(server.description)
                                .font(.system(size: 12))
                                .foregroundStyle(MonochromeTokens.inkMuted)
                                .lineLimit(2)
                        } else {
                            Text(
                                FairyL10n.string(
                                    "connections.custom.tools_count",
                                    locale: localeCode,
                                    args: ["count": "\(server.toolCount)"]
                                )
                            )
                            .font(.system(size: 12))
                            .monospacedDigit()
                            .foregroundStyle(MonochromeTokens.inkMuted)
                        }
                    }
                }
            }
        }
    }

    // MARK: - Section 3: Custom Connections

    private var customConnectionsSection: some View {
        Section {
            if personalMCP.isEmpty {
                Text(FairyL10n.string("connections.custom.empty", locale: localeCode))
                    .font(.system(size: 13.5))
                    .foregroundStyle(MonochromeTokens.inkMuted)
            } else {
                ForEach(personalMCP) { server in
                    HStack(spacing: 10) {
                        Button {
                            editingMCP = server
                        } label: {
                            VStack(alignment: .leading, spacing: 3) {
                                HStack(spacing: 6) {
                                    Text(server.name)
                                        .font(.system(size: 15, weight: .medium))
                                        .foregroundStyle(MonochromeTokens.inkPrimary)
                                        .lineLimit(1)
                                    if server.forceReadOnly {
                                        capabilityPill(FairyL10n.string("connections.read_only", locale: localeCode))
                                    }
                                    if server.allowPrivateIP {
                                        capabilityPill(FairyL10n.string("connections.local", locale: localeCode))
                                    }
                                }
                                Text("\(server.endpointURL) · \(FairyL10n.string("connections.custom.tools_count", locale: localeCode, args: ["count": "\(server.toolCount)"]))")
                                    .font(.system(size: 12))
                                    .monospacedDigit()
                                    .foregroundStyle(MonochromeTokens.inkMuted)
                                    .lineLimit(1)
                            }
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .contentShape(Rectangle())
                        }
                        .buttonStyle(.plain)

                        Button(FairyL10n.string("connections.custom.test", locale: localeCode)) {
                            Task { await testPersonalMCP(server) }
                        }
                        .font(.system(size: 12.5, weight: .medium))
                        .buttonStyle(.bordered)
                        .controlSize(.small)
                        .fixedSize()

                        Toggle(
                            "",
                            isOn: Binding(
                                get: { server.isEnabled },
                                set: { enabled in
                                    Task { await setPersonalMCPEnabled(server, enabled: enabled) }
                                }
                            )
                        )
                        .labelsHidden()
                    }
                    .padding(.vertical, 2)
                    .swipeActions(edge: .trailing) {
                        Button(role: .destructive) {
                            pendingDeleteMCP = server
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
                    Label(
                        FairyL10n.string("connections.custom.add", locale: localeCode),
                        systemImage: "plus.circle"
                    )
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                }
            }
        } header: {
            HStack {
                Text(FairyL10n.string("connections.custom_connections", locale: localeCode))
                Spacer()
                if maxPerUser > 0 {
                    Text("\(totalPersonalCount) / \(maxPerUser)")
                        .font(.system(size: 12, weight: .medium))
                        .monospacedDigit()
                        .foregroundStyle(MonochromeTokens.inkMuted)
                }
            }
        }
    }

    // MARK: - Section 4: Online Desktop Devices (Conditional)

    public static func browserCapabilityPillText(for device: ClientDeviceDTO, locale: String) -> String? {
        guard device.capabilities.browserAutomation == true else {
            return nil
        }
        let mode = device.capabilities.browserMode?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if mode == "disabled" {
            return nil
        }
        if mode == BrowserModeID.readOnlyFallback {
            return FairyL10n.string("connections.desktop.cap.browser_readonly", locale: locale)
        }
        return FairyL10n.string("connections.desktop.cap.browser", locale: locale)
    }

    private var onlineDesktopsSection: some View {
        Section(FairyL10n.string("connections.desktop.title", locale: localeCode)) {
            ForEach(session.onlineDesktopDevices) { device in
                HStack(spacing: 10) {
                    Circle()
                        .fill(MonochromeTokens.semanticSuccess)
                        .frame(width: 8, height: 8)
                    VStack(alignment: .leading, spacing: 3) {
                        Text(device.deviceName)
                            .font(.system(size: 15, weight: .semibold))
                            .foregroundStyle(MonochromeTokens.inkPrimary)
                            .lineLimit(1)
                        let modeLabel = FairyL10n.string(
                            device.permissionMode == .allowAll
                                ? "chat.desktop.permission.allow_all"
                                : "chat.desktop.permission.tiered",
                            locale: localeCode
                        )
                        Text("\((device.platform ?? "desktop").uppercased()) · \(modeLabel)")
                            .font(.system(size: 12.5))
                            .foregroundStyle(MonochromeTokens.inkMuted)
                            .lineLimit(1)
                        if let browserPill = Self.browserCapabilityPillText(for: device, locale: localeCode) {
                            capabilityPill(browserPill)
                        }
                    }
                    Spacer(minLength: 6)
                    if let dirs = device.authorizedDirCount {
                        Text(
                            FairyL10n.string(
                                "connections.desktop.dirs_count",
                                locale: localeCode,
                                args: ["count": "\(dirs)"]
                            )
                        )
                        .font(.system(size: 12))
                        .monospacedDigit()
                        .foregroundStyle(MonochromeTokens.inkMuted)
                        .fixedSize()
                    }
                }
                .padding(.vertical, 2)
            }
        }
    }

    // MARK: - Pills & Helpers

    private func capabilityPill(_ text: String) -> some View {
        Text(text)
            .font(.system(size: 11, weight: .medium))
            .foregroundStyle(MonochromeTokens.inkSecondary)
            .padding(.vertical, 2)
            .padding(.horizontal, 6)
            .background(MonochromeTokens.surfaceSecondary, in: RoundedRectangle(cornerRadius: 5, style: .continuous))
            .fixedSize()
    }

    private func oauthSubtitle(_ app: ConnectorAppDTO) -> String {
        switch app.status {
        case .connected:
            let acct = (app.accountLabel?.isEmpty == false)
                ? app.accountLabel!
                : FairyL10n.string("connections.apps.authorized", locale: localeCode)
            let tools = FairyL10n.string("connections.custom.tools_count", locale: localeCode, args: ["count": "\(app.toolCount)"])
            return "\(acct) · \(tools)"
        case .needsReauth:
            return FairyL10n.string("connections.apps.needs_reauth", locale: localeCode)
        case .error:
            return app.lastError ?? FairyL10n.string("connections.apps.error", locale: localeCode)
        case .notConnected, .unknown:
            return app.description.isEmpty
                ? FairyL10n.string("connections.apps.not_connected", locale: localeCode)
                : app.description
        }
    }

    private func setStatus(_ message: String, isError: Bool) {
        statusMessage = message
        statusIsError = isError
    }

    // MARK: - Networking

    private func load() async {
        ConnectorIconCache.shared.clearFailureCooldowns()
        guard let client = session.apiClient else { return }
        if let overview = try? await client.getConnectionsOverview() {
            oauthConnectors = overview.oauthConnectors
            emailAccounts = overview.emailAccounts
            sharedMCP = overview.sharedMCPServers
            personalMCP = overview.personalMCPServers
            allowPersonalMCP = overview.personalPolicy.allowPersonalMCP
            maxPerUser = overview.personalPolicy.maxPerUser
            totalPersonalCount = overview.totalPersonalMCPCount ?? overview.personalMCPServers.count
        }
    }

    private func connectOAuth(_ app: ConnectorAppDTO) async {
        guard let client = session.apiClient else { return }
        do {
            let startResp = try await client.startOAuth(
                appID: app.appID,
                request: StartOAuthRequest(clientPlatform: "ios", returnScheme: OAuthCallbackParser.canonicalReturnScheme)
            )
            let result = try await oauthPresenter.authenticate(authorizeURLString: startResp.authorizeURL)
            if result.status == .success {
                FairyHaptics.success()
                setStatus(
                    FairyL10n.string("connections.apps.connected_toast", locale: localeCode, args: ["name": app.name]),
                    isError: false
                )
                await load()
                await session.refreshConnectedOAuthApps()
            } else {
                FairyHaptics.error()
                setStatus(result.errorCode ?? FairyL10n.string("connections.apps.error", locale: localeCode), isError: true)
            }
        } catch {
            setStatus(FairyErrorLocalizer.localize(error, locale: localeCode), isError: true)
        }
    }

    private func syncOAuth(_ app: ConnectorAppDTO) async {
        guard let client = session.apiClient else { return }
        do {
            let res = try await client.syncOAuthTools(appID: app.appID)
            if res.ok {
                FairyHaptics.success()
                setStatus(
                    FairyL10n.string("connections.apps.synced_tools", locale: localeCode, args: ["count": "\(res.toolCount)"]),
                    isError: false
                )
            } else {
                FairyHaptics.error()
                setStatus(res.message ?? FairyL10n.string("connections.custom.test_failed", locale: localeCode), isError: true)
            }
            await load()
            await session.refreshConnectedOAuthApps()
        } catch {
            FairyHaptics.error()
            setStatus(FairyErrorLocalizer.localize(error, locale: localeCode), isError: true)
        }
    }

    private func disconnectOAuth(_ app: ConnectorAppDTO) async {
        guard let client = session.apiClient else { return }
        do {
            _ = try await client.disconnectOAuth(appID: app.appID)
            FairyHaptics.success()
            setStatus(
                FairyL10n.string("connections.apps.disconnected_toast", locale: localeCode, args: ["name": app.name]),
                isError: false
            )
            await load()
            await session.refreshConnectedOAuthApps()
        } catch {
            FairyHaptics.error()
            setStatus(FairyErrorLocalizer.localize(error, locale: localeCode), isError: true)
        }
    }

    private func setPersonalMCPEnabled(_ server: UserMCPServerDTO, enabled: Bool) async {
        guard let client = session.apiClient else { return }
        do {
            _ = try await client.updatePersonalMCPServer(
                id: server.id,
                UpdateMCPServerRequest(isEnabled: enabled)
            )
            await load()
        } catch {
            FairyHaptics.error()
            setStatus(FairyErrorLocalizer.localize(error, locale: localeCode), isError: true)
        }
    }

    private func deletePersonalMCP(_ server: UserMCPServerDTO) async {
        guard let client = session.apiClient else { return }
        do {
            _ = try await client.deletePersonalMCPServer(id: server.id)
            FairyHaptics.warning()
            await load()
        } catch {
            FairyHaptics.error()
            setStatus(FairyErrorLocalizer.localize(error, locale: localeCode), isError: true)
        }
    }

    private func testPersonalMCP(_ server: UserMCPServerDTO) async {
        guard let client = session.apiClient else { return }
        do {
            let res = try await client.testPersonalMCPServer(id: server.id)
            if res.ok {
                FairyHaptics.success()
                setStatus(
                    FairyL10n.string("connections.custom.test_ok", locale: localeCode, args: ["count": "\(res.toolCount)"]),
                    isError: false
                )
            } else {
                FairyHaptics.error()
                setStatus(res.message ?? FairyL10n.string("connections.custom.test_failed", locale: localeCode), isError: true)
            }
            await load()
        } catch {
            FairyHaptics.error()
            setStatus(FairyErrorLocalizer.localize(error, locale: localeCode), isError: true)
        }
    }

    private func testEmailAccount(_ account: EmailAccountDTO) async {
        guard let client = session.apiClient else { return }
        do {
            let res = try await client.testEmailAccount(id: account.id)
            if res.ok {
                FairyHaptics.success()
                if res.smtpSkipped {
                    setStatus(
                        FairyL10n.string(
                            "connections.email.test_success_imap_only",
                            locale: localeCode,
                            args: ["imap_ms": "\(res.imapLatencyMs ?? 0)"]
                        ),
                        isError: false
                    )
                } else {
                    setStatus(
                        FairyL10n.string(
                            "connections.email.test_success",
                            locale: localeCode,
                            args: [
                                "imap_ms": "\(res.imapLatencyMs ?? 0)",
                                "smtp_ms": "\(res.smtpLatencyMs ?? 0)",
                            ]
                        ),
                        isError: false
                    )
                }
            } else {
                FairyHaptics.error()
                setStatus(res.message ?? FairyL10n.string("connections.email.test_failed", locale: localeCode), isError: true)
            }
            await load()
        } catch {
            FairyHaptics.error()
            setStatus(FairyErrorLocalizer.localize(error, locale: localeCode), isError: true)
        }
    }

    private func toggleEmailAccount(_ account: EmailAccountDTO, enabled: Bool) async {
        guard let client = session.apiClient else { return }
        guard !togglingEmailIDs.contains(account.id) else { return }
        togglingEmailIDs.insert(account.id)
        defer { togglingEmailIDs.remove(account.id) }
        do {
            _ = try await client.updateEmailAccount(
                id: account.id,
                Self.emailToggleUpdateRequest(enabled: enabled)
            )
            FairyHaptics.light()
            await load()
        } catch {
            FairyHaptics.error()
            setStatus(FairyErrorLocalizer.localize(error, locale: localeCode), isError: true)
            await load()
        }
    }

    private func setDefaultEmailAccount(_ account: EmailAccountDTO) async {
        guard let client = session.apiClient else { return }
        do {
            _ = try await client.updateEmailAccount(
                id: account.id,
                UpdateEmailAccountRequest(isDefault: true)
            )
            FairyHaptics.success()
            await load()
        } catch {
            FairyHaptics.error()
            setStatus(FairyErrorLocalizer.localize(error, locale: localeCode), isError: true)
        }
    }

    private func deleteEmailAccount(_ account: EmailAccountDTO) async {
        guard let client = session.apiClient else { return }
        do {
            _ = try await client.deleteEmailAccount(id: account.id)
            FairyHaptics.warning()
            setStatus(
                FairyL10n.string("connections.email.deleted_toast", locale: localeCode, args: ["email": account.emailAddress]),
                isError: false
            )
            await load()
        } catch {
            FairyHaptics.error()
            setStatus(FairyErrorLocalizer.localize(error, locale: localeCode), isError: true)
        }
    }
}

// MARK: - Shared MCP Server Form Sheet (`custom_headers` + `allow_private_ip` + full bilingualism)

public struct MCPHeaderEntry: Identifiable, Equatable, Sendable {
    public let id: UUID
    public var key: String
    public var value: String

    public init(id: UUID = UUID(), key: String = "", value: String = "") {
        self.id = id
        self.key = key
        self.value = value
    }
}

public struct MCPServerFormSheet: View {
    public let title: String
    public let existing: UserMCPServerDTO?
    public let localeCode: String
    public let onSave: (CreateMCPServerRequest) async -> Bool

    @Environment(\.dismiss) private var dismiss
    @State private var name: String
    @State private var endpointURL: String
    @State private var descriptionText: String
    @State private var authType: MCPAuthType
    @State private var authHeaderName: String
    @State private var authSecret: String
    @State private var customHeaderEntries: [MCPHeaderEntry]
    @State private var forceReadOnly: Bool
    @State private var allowPrivateIP: Bool
    @State private var isSaving = false
    @State private var saveErrorMessage: String?

    public init(
        title: String,
        existing: UserMCPServerDTO?,
        localeCode: String = FairyLanguageStore.shared.resolvedBundleCode,
        onSave: @escaping (CreateMCPServerRequest) async -> Bool
    ) {
        self.title = title
        self.existing = existing
        self.localeCode = localeCode
        self.onSave = onSave
        self._name = State(initialValue: existing?.name ?? "")
        self._endpointURL = State(initialValue: existing?.endpointURL ?? "")
        self._descriptionText = State(initialValue: existing?.description ?? "")
        self._authType = State(initialValue: existing?.authType ?? .none)
        self._authHeaderName = State(initialValue: existing?.authHeaderName ?? "")
        self._authSecret = State(initialValue: "")
        self._customHeaderEntries = State(initialValue: existing?.authType == .customHeaders ? [MCPHeaderEntry()] : [])
        self._forceReadOnly = State(initialValue: existing?.forceReadOnly ?? false)
        self._allowPrivateIP = State(initialValue: existing?.allowPrivateIP ?? false)
    }

    public static func buildCustomHeadersDictionary(from entries: [MCPHeaderEntry]) -> [String: String]? {
        var result: [String: String] = [:]
        for entry in entries {
            let key = entry.key.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !key.isEmpty else { continue }
            result[key] = entry.value.trimmingCharacters(in: .whitespacesAndNewlines)
        }
        return result.isEmpty ? nil : result
    }

    public static func buildRequest(
        name: String,
        description: String,
        endpointURL: String,
        authType: MCPAuthType,
        authHeaderName: String,
        authSecret: String,
        customHeaderEntries: [MCPHeaderEntry],
        forceReadOnly: Bool,
        allowPrivateIP: Bool
    ) -> CreateMCPServerRequest {
        let trimmedDesc = description.trimmingCharacters(in: .whitespacesAndNewlines)
        let trimmedHeader = authHeaderName.trimmingCharacters(in: .whitespacesAndNewlines)
        let headers = authType == .customHeaders ? buildCustomHeadersDictionary(from: customHeaderEntries) : nil
        return CreateMCPServerRequest(
            name: name.trimmingCharacters(in: .whitespacesAndNewlines),
            description: trimmedDesc.isEmpty ? nil : trimmedDesc,
            endpointURL: endpointURL.trimmingCharacters(in: .whitespacesAndNewlines),
            transport: .streamableHTTP,
            allowPrivateIP: allowPrivateIP,
            authType: authType,
            authHeaderName: authType == .apiKey && !trimmedHeader.isEmpty ? trimmedHeader : nil,
            authSecret: (authType == .bearer || authType == .apiKey) && !authSecret.isEmpty ? authSecret : nil,
            customHeaders: headers,
            forceReadOnly: forceReadOnly
        )
    }

    public var body: some View {
        NavigationStack {
            Form {
                if let saveErrorMessage {
                    Section {
                        Text(saveErrorMessage)
                            .font(.system(size: 13))
                            .foregroundStyle(MonochromeTokens.semanticDanger)
                    }
                }

                Section(FairyL10n.string("mcp.form.basic_section", locale: localeCode)) {
                    TextField(FairyL10n.string("mcp.form.name", locale: localeCode), text: $name)
                    TextField(FairyL10n.string("mcp.form.endpoint", locale: localeCode), text: $endpointURL)
                        .keyboardType(.URL)
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled(true)
                    TextField(FairyL10n.string("mcp.form.description", locale: localeCode), text: $descriptionText)
                }

                Section(FairyL10n.string("mcp.form.auth_section", locale: localeCode)) {
                    Picker(FairyL10n.string("mcp.form.auth_type", locale: localeCode), selection: $authType) {
                        Text(FairyL10n.string("mcp.form.auth.none", locale: localeCode)).tag(MCPAuthType.none)
                        Text(FairyL10n.string("mcp.form.auth.bearer", locale: localeCode)).tag(MCPAuthType.bearer)
                        Text(FairyL10n.string("mcp.form.auth.api_key", locale: localeCode)).tag(MCPAuthType.apiKey)
                        Text(FairyL10n.string("mcp.form.auth.custom_headers", locale: localeCode)).tag(MCPAuthType.customHeaders)
                    }
                    .onChange(of: authType) { _, next in
                        if next == .customHeaders && customHeaderEntries.isEmpty {
                            customHeaderEntries.append(MCPHeaderEntry())
                        }
                    }

                    if authType == .apiKey {
                        TextField(
                            FairyL10n.string("mcp.form.api_key_header_placeholder", locale: localeCode),
                            text: $authHeaderName
                        )
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled(true)
                    }

                    if authType == .bearer || authType == .apiKey {
                        SecureField(
                            FairyL10n.string(
                                existing?.hasAuthSecret == true
                                    ? "mcp.form.token_keep_hint"
                                    : "mcp.form.token_placeholder",
                                locale: localeCode
                            ),
                            text: $authSecret
                        )
                    }

                    if authType == .customHeaders {
                        if existing != nil {
                            Text(FairyL10n.string("mcp.form.custom_headers_keep_hint", locale: localeCode))
                                .font(.system(size: 12.5))
                                .foregroundStyle(MonochromeTokens.inkMuted)
                        }

                        ForEach($customHeaderEntries) { $entry in
                            HStack(spacing: 8) {
                                TextField(FairyL10n.string("mcp.form.header_name", locale: localeCode), text: $entry.key)
                                    .textInputAutocapitalization(.never)
                                    .autocorrectionDisabled(true)
                                TextField(FairyL10n.string("mcp.form.header_value", locale: localeCode), text: $entry.value)
                                    .textInputAutocapitalization(.never)
                                    .autocorrectionDisabled(true)
                                Button {
                                    customHeaderEntries.removeAll(where: { $0.id == entry.id })
                                } label: {
                                    Image(systemName: "minus.circle.fill")
                                        .foregroundStyle(MonochromeTokens.semanticDanger)
                                }
                                .buttonStyle(.plain)
                                .accessibilityLabel(FairyL10n.string("common.remove", locale: localeCode))
                            }
                        }

                        Button {
                            customHeaderEntries.append(MCPHeaderEntry())
                        } label: {
                            Label(
                                FairyL10n.string("mcp.form.add_header", locale: localeCode),
                                systemImage: "plus.circle"
                            )
                            .foregroundStyle(MonochromeTokens.inkPrimary)
                        }
                    }
                }

                Section {
                    Toggle(FairyL10n.string("mcp.form.read_only", locale: localeCode), isOn: $forceReadOnly)
                    Toggle(FairyL10n.string("mcp.form.allow_private_ip", locale: localeCode), isOn: $allowPrivateIP)
                } header: {
                    Text(FairyL10n.string("mcp.form.network_section", locale: localeCode))
                } footer: {
                    Text(FairyL10n.string("mcp.form.allow_private_ip_desc", locale: localeCode))
                }
            }
            .navigationTitle(title)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button(FairyL10n.string("common.cancel", locale: localeCode)) {
                        dismiss()
                    }
                }
                ToolbarItem(placement: .confirmationAction) {
                    Button(FairyL10n.string("common.save", locale: localeCode)) {
                        let req = Self.buildRequest(
                            name: name,
                            description: descriptionText,
                            endpointURL: endpointURL,
                            authType: authType,
                            authHeaderName: authHeaderName,
                            authSecret: authSecret,
                            customHeaderEntries: customHeaderEntries,
                            forceReadOnly: forceReadOnly,
                            allowPrivateIP: allowPrivateIP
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
                                saveErrorMessage = FairyL10n.string("memory.save_failed", locale: localeCode)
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
