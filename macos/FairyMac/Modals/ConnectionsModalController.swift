import AppKit
import AuthenticationServices
import FairyCore
import Observation
import SwiftUI

/// `@MainActor @Observable` view model for the Connections Modal (`760pt x min(680pt, 80vh)`).
/// Strictly lazy-loaded ONLY when the Connections Modal is opened (`GET /v1/connections`).
@MainActor
@Observable
public final class ConnectionsModalViewModel {
    public let session: AppSessionController

    public private(set) var oauthConnectors: [ConnectorAppDTO] = []
    public private(set) var sharedMCPServers: [UserMCPServerDTO] = []
    public private(set) var personalMCPServers: [UserMCPServerDTO] = []
    public private(set) var personalPolicy: PersonalMCPPolicyDTO?
    public private(set) var totalPersonalMCPCount: Int = 0
    public private(set) var isLoading: Bool = false
    public private(set) var hasLoadedOnce: Bool = false
    public private(set) var busyItemIDs: Set<String> = []
    public var statusBannerMessage: String?
    public var errorMessage: String?
    public private(set) var iconImagesByAppID: [String: NSImage] = [:]

    public init(session: AppSessionController) {
        self.session = session
    }

    public var effectivePersonalCount: Int {
        max(totalPersonalMCPCount, personalMCPServers.count)
    }

    public var canAddPersonalMCP: Bool {
        guard let policy = personalPolicy else { return true }
        guard policy.allowPersonalMCP else { return false }
        if policy.maxPerUser > 0 {
            return effectivePersonalCount < policy.maxPerUser
        }
        return true
    }

    public func loadOverview() async {
        guard let client = try? session.activeAPIClient() else { return }
        isLoading = true
        defer { isLoading = false }
        do {
            let resp = try await client.getConnectionsOverview()
            oauthConnectors = resp.oauthConnectors
            sharedMCPServers = resp.sharedMCPServers
            personalMCPServers = resp.personalMCPServers
            personalPolicy = resp.personalPolicy
            totalPersonalMCPCount = resp.totalPersonalMCPCount ?? resp.personalMCPServers.count
            hasLoadedOnce = true
            errorMessage = nil
            await loadConnectorIcons(client: client)
        } catch {
            errorMessage = session.localizedError(error)
        }
    }

    private func loadConnectorIcons(client: FairyAPIClient) async {
        for app in oauthConnectors {
            guard let iconURL = app.iconURL, !iconURL.isEmpty else { continue }
            if let cached = session.connectorIconCache.cachedImage(for: iconURL) {
                iconImagesByAppID[app.appID] = cached
            }
            if let loaded = await session.connectorIconCache.loadIcon(urlPath: iconURL, client: client) {
                iconImagesByAppID[app.appID] = loaded
            }
        }
    }

    /// Requests an authorize URL for `desktop` with `fairy://oauth/callback` return scheme.
    public func requestOAuthStartURL(appID: String) async throws -> URL {
        let client = try session.activeAPIClient()
        let resp = try await client.startOAuth(
            appID: appID,
            request: StartOAuthRequest(
                clientPlatform: "desktop",
                returnScheme: OAuthCallbackParser.canonicalReturnScheme
            )
        )
        guard let url = URL(string: resp.authorizeURL) else {
            throw FairyAPIError.invalidServerURL(resp.authorizeURL)
        }
        return url
    }

    /// Processes an OAuth callback URL via `FairyCore.OAuthCallbackParser.parse(url:)` and refreshes overview on success.
    @discardableResult
    public func processOAuthCallback(url: URL) async -> OAuthCallbackResult? {
        guard let parsed = OAuthCallbackParser.parse(url: url) else {
            errorMessage = session.languageCoordinator.localized("connections.oauth.invalid_callback")
            return nil
        }
        switch parsed.status {
        case .success:
            errorMessage = nil
            statusBannerMessage = session.languageCoordinator.localized("connections.oauth.connected_notice")
            await loadOverview()
        case .error:
            statusBannerMessage = nil
            let code = parsed.errorCode ?? "internal_error"
            errorMessage = session.languageCoordinator.localized(
                "connections.oauth.failed_notice",
                args: ["code": code]
            )
        }
        return parsed
    }

    public func syncOAuthTools(appID: String) async {
        guard let client = try? session.activeAPIClient() else { return }
        busyItemIDs.insert(appID)
        defer { busyItemIDs.remove(appID) }
        do {
            let resp = try await client.syncOAuthTools(appID: appID)
            if let idx = oauthConnectors.firstIndex(where: { $0.appID == appID }) {
                oauthConnectors[idx] = resp.connector
            }
            statusBannerMessage = session.languageCoordinator.localized(
                "connections.oauth.synced_notice",
                args: ["count": "\(resp.toolCount)"]
            )
            errorMessage = nil
        } catch {
            errorMessage = session.localizedError(error)
        }
    }

    public func disconnectOAuth(appID: String) async {
        guard let client = try? session.activeAPIClient() else { return }
        busyItemIDs.insert(appID)
        defer { busyItemIDs.remove(appID) }
        do {
            _ = try await client.disconnectOAuth(appID: appID)
            await loadOverview()
            errorMessage = nil
        } catch {
            errorMessage = session.localizedError(error)
        }
    }

    public func toggleSharedMCP(_ server: UserMCPServerDTO, enabled: Bool) async {
        guard let client = try? session.activeAPIClient() else { return }
        busyItemIDs.insert(server.id)
        defer { busyItemIDs.remove(server.id) }
        do {
            let updated = try await client.updateSharedMCPPreference(id: server.id, isEnabled: enabled)
            if let idx = sharedMCPServers.firstIndex(where: { $0.id == server.id }) {
                sharedMCPServers[idx] = updated
            }
            errorMessage = nil
        } catch {
            errorMessage = session.localizedError(error)
        }
    }

    public func togglePersonalMCP(_ server: UserMCPServerDTO, enabled: Bool) async {
        guard let client = try? session.activeAPIClient() else { return }
        busyItemIDs.insert(server.id)
        defer { busyItemIDs.remove(server.id) }
        do {
            let updated = try await client.updatePersonalMCPServer(
                id: server.id,
                UpdateMCPServerRequest(isEnabled: enabled)
            )
            upsertPersonalServer(updated)
            errorMessage = nil
        } catch {
            errorMessage = session.localizedError(error)
        }
    }

    public func testPersonalMCP(_ server: UserMCPServerDTO) async {
        guard let client = try? session.activeAPIClient() else { return }
        busyItemIDs.insert(server.id)
        defer { busyItemIDs.remove(server.id) }
        do {
            let resp = try await client.testPersonalMCPServer(id: server.id)
            upsertPersonalServer(resp.server)
            statusBannerMessage = session.languageCoordinator.localized(
                "mcp.test.success",
                args: ["count": "\(resp.toolCount)"]
            )
            errorMessage = nil
        } catch {
            errorMessage = session.localizedError(error)
        }
    }

    public func testPersonalMCPConfig(_ submission: MCPServerFormSubmission, existingID: String?) async -> Result<String, Error> {
        guard let client = try? session.activeAPIClient() else {
            return .failure(FairyAPIError.unauthorized)
        }
        do {
            let resp = try await client.testPersonalMCPServerConfig(submission.toTestRequest(serverID: existingID))
            let msg = session.languageCoordinator.localized("mcp.test.success", args: ["count": "\(resp.toolCount)"])
            return .success(msg)
        } catch {
            return .failure(error)
        }
    }

    public func savePersonalMCP(_ submission: MCPServerFormSubmission, existing: UserMCPServerDTO?) async -> Error? {
        guard let client = try? session.activeAPIClient() else {
            return FairyAPIError.unauthorized
        }
        do {
            if let existing {
                let updated = try await client.updatePersonalMCPServer(id: existing.id, submission.toUpdateRequest())
                upsertPersonalServer(updated)
            } else {
                let created = try await client.createPersonalMCPServer(submission.toCreateRequest())
                upsertPersonalServer(created)
                totalPersonalMCPCount = max(totalPersonalMCPCount + 1, personalMCPServers.count)
            }
            errorMessage = nil
            return nil
        } catch {
            return error
        }
    }

    public func deletePersonalMCP(_ server: UserMCPServerDTO) async {
        guard let client = try? session.activeAPIClient() else { return }
        busyItemIDs.insert(server.id)
        defer { busyItemIDs.remove(server.id) }
        do {
            _ = try await client.deletePersonalMCPServer(id: server.id)
            personalMCPServers.removeAll { $0.id == server.id }
            totalPersonalMCPCount = max(0, totalPersonalMCPCount - 1)
            errorMessage = nil
        } catch {
            errorMessage = session.localizedError(error)
        }
    }

    private func upsertPersonalServer(_ server: UserMCPServerDTO) {
        if let idx = personalMCPServers.firstIndex(where: { $0.id == server.id }) {
            personalMCPServers[idx] = server
        } else {
            personalMCPServers.append(server)
        }
    }
}

/// Pure geometry helper for Connections modal (`760pt x min(680pt, 80vh)`).
public enum ConnectionsModalLayout {
    public static let width: CGFloat = 760
    public static let maxHeight: CGFloat = 680

    public static func modalSize(screenHeight: CGFloat) -> CGSize {
        let clampedH = min(maxHeight, max(440, floor(screenHeight * 0.80)))
        return CGSize(width: width, height: clampedH)
    }
}

/// Independent Connections Modal window (`760pt x min(680pt, 80vh)`) hosting OAuth Connectors,
/// Shared MCP, and Personal MCP management. All sub-forms and confirmation Alerts attach as sheets
/// directly onto this window (`sheetParent == connectionsWindow`) to enforce strict Z-order.
@MainActor
public final class ConnectionsModalController: NSWindowController, NSWindowDelegate, ASWebAuthenticationPresentationContextProviding {
    public let session: AppSessionController
    public let viewModel: ConnectionsModalViewModel

    private var activeWebAuthSession: ASWebAuthenticationSession?
    private weak var hostingControllerForTesting: NSHostingController<ConnectionsModalRootView>?
    private nonisolated let languageCoordinator: LanguageCoordinator
    private nonisolated(unsafe) var languageObserverID: UUID?

    var hasEmptySafeAreaRegionsForTesting: Bool {
        hostingControllerForTesting?.safeAreaRegions.isEmpty ?? false
    }

    public init(session: AppSessionController) {
        self.session = session
        self.languageCoordinator = session.languageCoordinator
        self.viewModel = ConnectionsModalViewModel(session: session)

        let screenH = NSScreen.main?.visibleFrame.height ?? 900
        let size = ConnectionsModalLayout.modalSize(screenHeight: screenH)
        let window = NSWindow(
            contentRect: NSRect(origin: .zero, size: size),
            styleMask: [.titled, .closable, .fullSizeContentView],
            backing: .buffered,
            defer: false
        )
        window.title = session.languageCoordinator.localized("connections.title")
        window.titleVisibility = .hidden
        window.titlebarAppearsTransparent = true
        window.isMovableByWindowBackground = false
        window.tabbingMode = .disallowed
        window.backgroundColor = FairyTheme.surfaceInspectorNS
        window.isReleasedWhenClosed = false

        super.init(window: window)
        window.delegate = self

        let rootView = ConnectionsModalRootView(
            session: session,
            viewModel: viewModel,
            onStartOAuth: { [weak self] appID in
                self?.beginOAuthFlow(appID: appID)
            },
            onConfirmDisconnectOAuth: { [weak self] connector in
                self?.presentDisconnectAlert(for: connector)
            },
            onPresentPersonalMCPEditor: { [weak self] existing in
                self?.presentPersonalMCPEditorSheet(existing: existing)
            },
            onConfirmDeletePersonalMCP: { [weak self] server in
                self?.presentDeletePersonalMCPAlert(for: server)
            },
            onClose: { [weak self] in
                self?.window?.orderOut(nil)
            }
        )
        let hosting = NSHostingController(rootView: rootView)
        hosting.sizingOptions = []
        hosting.safeAreaRegions = []
        self.hostingControllerForTesting = hosting
        window.contentViewController = hosting

        languageObserverID = session.languageCoordinator.registerSurfaceObserver(.mainWindow) { [weak self] l10n in
            self?.window?.title = l10n.localized("connections.title")
        }
    }

    deinit {
        if let observerID = languageObserverID {
            let coordinator = languageCoordinator
            Task { @MainActor in
                coordinator.removeSurfaceObserver(id: observerID)
            }
        }
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    public func present(relativeTo hostWindow: NSWindow? = nil) {
        guard let window else { return }
        let screenH = (hostWindow?.screen ?? NSScreen.main)?.visibleFrame.height ?? 900
        let targetSize = ConnectionsModalLayout.modalSize(screenHeight: screenH)
        var frame = window.frame
        frame.size = targetSize
        if let host = hostWindow {
            frame.origin.x = floor(host.frame.midX - targetSize.width * 0.5)
            frame.origin.y = floor(host.frame.midY - targetSize.height * 0.5)
            window.setFrame(frame, display: true)
        } else {
            window.setFrame(frame, display: true)
            window.center()
        }

        window.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)

        // Lazy-load `/v1/connections` strictly on open.
        Task { @MainActor [weak self] in
            await self?.viewModel.loadOverview()
        }
    }

    public func closeModal() {
        activeWebAuthSession?.cancel()
        activeWebAuthSession = nil
        window?.orderOut(nil)
    }

    @discardableResult
    public func handleExternalOAuthCallback(url: URL) async -> OAuthCallbackResult? {
        await viewModel.processOAuthCallback(url: url)
    }

    // MARK: - ASWebAuthenticationSession & Strict Sheet Z-Order

    public func presentationAnchor(for session: ASWebAuthenticationSession) -> ASPresentationAnchor {
        window ?? NSApp.keyWindow ?? NSWindow()
    }

    private func beginOAuthFlow(appID: String) {
        Task { @MainActor [weak self] in
            guard let self else { return }
            do {
                let authURL = try await self.viewModel.requestOAuthStartURL(appID: appID)
                let authSession = ASWebAuthenticationSession(
                    url: authURL,
                    callbackURLScheme: "fairy"
                ) { [weak self] callbackURL, error in
                    Task { @MainActor [weak self] in
                        guard let self else { return }
                        self.activeWebAuthSession = nil
                        if let callbackURL {
                            _ = await self.viewModel.processOAuthCallback(url: callbackURL)
                        } else if let err = error as? ASWebAuthenticationSessionError, err.code == .canceledLogin {
                            // User cancelled; leave clean state.
                        } else if let error {
                            self.viewModel.errorMessage = error.localizedDescription
                        }
                    }
                }
                authSession.presentationContextProvider = self
                authSession.prefersEphemeralWebBrowserSession = false
                self.activeWebAuthSession = authSession
                authSession.start()
            } catch {
                self.viewModel.errorMessage = self.session.localizedError(error)
            }
        }
    }

    /// Presents the Personal MCP editor as a child sheet directly on the Connections window (`sheetParent`).
    public func presentPersonalMCPEditorSheet(existing: UserMCPServerDTO?) {
        guard let parentWindow = window else { return }
        let sheetWindow = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 460, height: 470),
            styleMask: [.titled, .closable],
            backing: .buffered,
            defer: false
        )
        sheetWindow.isReleasedWhenClosed = false
        sheetWindow.backgroundColor = FairyTheme.surfaceElevatedNS

        let editor = MCPServerEditorSheetView(
            existingServer: existing,
            l10n: session.languageCoordinator,
            onTest: { [weak self] sub in
                guard let self else { return .failure(FairyAPIError.unauthorized) }
                return await self.viewModel.testPersonalMCPConfig(sub, existingID: existing?.id)
            },
            onSave: { [weak self] sub in
                guard let self else { return FairyAPIError.unauthorized }
                return await self.viewModel.savePersonalMCP(sub, existing: existing)
            },
            onDismiss: { [weak sheetWindow] in
                guard let sheet = sheetWindow else { return }
                sheet.sheetParent?.endSheet(sheet)
                sheet.orderOut(nil)
            }
        )
        sheetWindow.contentViewController = NSHostingController(rootView: editor)
        parentWindow.beginSheet(sheetWindow) { _ in }
    }

    private func presentDisconnectAlert(for connector: ConnectorAppDTO) {
        guard let parentWindow = window else { return }
        let l10n = session.languageCoordinator
        let alert = NSAlert()
        alert.alertStyle = .warning
        alert.messageText = l10n.localized("connections.oauth.disconnect_confirm_title")
        alert.informativeText = l10n.localized(
            "connections.oauth.disconnect_confirm_message",
            args: ["name": connector.name]
        )
        alert.addButton(withTitle: l10n.localized("common.cancel"))
        let confirmBtn = alert.addButton(withTitle: l10n.localized("connections.oauth.disconnect_action"))
        confirmBtn.hasDestructiveAction = true
        alert.beginSheetModal(for: parentWindow) { [weak self] response in
            guard response == .alertSecondButtonReturn else { return }
            Task { @MainActor [weak self] in
                await self?.viewModel.disconnectOAuth(appID: connector.appID)
            }
        }
    }

    private func presentDeletePersonalMCPAlert(for server: UserMCPServerDTO) {
        guard let parentWindow = window else { return }
        let l10n = session.languageCoordinator
        let alert = NSAlert()
        alert.alertStyle = .warning
        alert.messageText = l10n.localized("connections.mcp.delete_confirm_title")
        alert.informativeText = l10n.localized(
            "connections.mcp.delete_confirm_message",
            args: ["name": server.name]
        )
        alert.addButton(withTitle: l10n.localized("common.cancel"))
        let deleteBtn = alert.addButton(withTitle: l10n.localized("common.delete"))
        deleteBtn.hasDestructiveAction = true
        alert.beginSheetModal(for: parentWindow) { [weak self] response in
            guard response == .alertSecondButtonReturn else { return }
            Task { @MainActor [weak self] in
                await self?.viewModel.deletePersonalMCP(server)
            }
        }
    }

    public func windowShouldClose(_ sender: NSWindow) -> Bool {
        sender.orderOut(nil)
        return false
    }
}

private struct ConnectionsModalRootView: View {
    let session: AppSessionController
    let viewModel: ConnectionsModalViewModel
    let onStartOAuth: (String) -> Void
    let onConfirmDisconnectOAuth: (ConnectorAppDTO) -> Void
    let onPresentPersonalMCPEditor: (UserMCPServerDTO?) -> Void
    let onConfirmDeletePersonalMCP: (UserMCPServerDTO) -> Void
    let onClose: () -> Void

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    var body: some View {
        VStack(spacing: 0) {
            // Fixed 52pt top header bar (respecting left traffic light clearance).
            HStack {
                Spacer().frame(width: 66)
                Text(l10n.localized("connections.title"))
                    .font(FairyTheme.Typography.subhead15)
                    .foregroundStyle(FairyTheme.inkPrimary)
                Spacer(minLength: 0)
                Button {
                    Task { await viewModel.loadOverview() }
                } label: {
                    Image(systemName: "arrow.clockwise")
                        .font(.system(size: 12, weight: .medium))
                        .foregroundStyle(FairyTheme.inkSecondary)
                        .frame(width: 26, height: 26)
                }
                .buttonStyle(.plain)
                .disabled(viewModel.isLoading)
                .help(l10n.localized("common.refresh"))
            }
            .padding(.horizontal, 16)
            .frame(height: 52)
            .background(FairyTheme.surfaceElevated)

            Rectangle()
                .fill(FairyTheme.hairlineSubtle)
                .frame(height: FairyTheme.hairlineWidth)

            // Layer 3 scroll canvas hosting 3 Layer 4 white cards.
            ScrollView(.vertical, showsIndicators: true) {
                VStack(alignment: .leading, spacing: 14) {
                    if let banner = viewModel.statusBannerMessage, !banner.isEmpty {
                        Text(banner)
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.semanticSuccess)
                            .padding(10)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .background(FairyTheme.semanticSuccessSoft, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
                    }

                    if let err = viewModel.errorMessage, !err.isEmpty {
                        Text(err)
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.semanticDanger)
                            .padding(10)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .background(FairyTheme.semanticDangerSoft, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
                    }

                    oauthConnectorsCard
                    sharedMCPCard
                    personalMCPCard
                }
                .padding(18)
            }
            .background(FairyTheme.surfaceInspector)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .environment(\.locale, l10n.locale)
    }

    // MARK: - Card 1: OAuth Connectors

    private var oauthConnectorsCard: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(l10n.localized("connections.oauth.section_title"))
                .font(FairyTheme.Typography.body14)
                .foregroundStyle(FairyTheme.inkPrimary)

            if viewModel.isLoading && !viewModel.hasLoadedOnce {
                ProgressView().controlSize(.small)
            } else if viewModel.oauthConnectors.isEmpty {
                Text(l10n.localized("connections.oauth.empty"))
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.inkMuted)
            } else {
                ForEach(viewModel.oauthConnectors) { app in
                    HStack(spacing: 12) {
                        connectorIconTile(for: app)

                        VStack(alignment: .leading, spacing: 3) {
                            HStack(spacing: 6) {
                                Text(app.name)
                                    .font(FairyTheme.Typography.body13Medium)
                                    .foregroundStyle(FairyTheme.inkPrimary)
                                oauthStatusBadge(app.status)
                                if app.forceReadOnly {
                                    badgePill(l10n.localized("connections.badge.read_only"))
                                }
                                if app.allowPrivateIP {
                                    badgePill(l10n.localized("connections.badge.private_network"))
                                }
                            }
                            Text(app.accountLabel ?? app.description)
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkMuted)
                                .lineLimit(1)
                        }

                        Spacer(minLength: 0)

                        if viewModel.busyItemIDs.contains(app.appID) {
                            ProgressView().controlSize(.small)
                        } else {
                            oauthActionButtons(for: app)
                        }
                    }
                    .padding(.vertical, 4)
                }
            }
        }
        .padding(16)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(FairyTheme.surfaceElevated, in: RoundedRectangle(cornerRadius: 12, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
        )
    }

    private func connectorIconTile(for app: ConnectorAppDTO) -> some View {
        Group {
            if let img = viewModel.iconImagesByAppID[app.appID] {
                Image(nsImage: img)
                    .resizable()
                    .scaledToFill()
            } else {
                ZStack {
                    FairyTheme.modalWell
                    Image(systemName: "link")
                        .font(.system(size: 15, weight: .medium))
                        .foregroundStyle(FairyTheme.inkSecondary)
                }
            }
        }
        .frame(width: 36, height: 36)
        .clipShape(RoundedRectangle(cornerRadius: 9, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 9, style: .continuous)
                .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
        )
    }

    @ViewBuilder
    private func oauthStatusBadge(_ status: OAuthConnectionStatus) -> some View {
        switch status {
        case .connected:
            Text(l10n.localized("connections.status.connected"))
                .font(FairyTheme.Typography.micro11)
                .foregroundStyle(FairyTheme.semanticSuccess)
                .padding(.horizontal, 6)
                .padding(.vertical, 2)
                .background(FairyTheme.semanticSuccessSoft, in: Capsule())
        case .needsReauth:
            Text(l10n.localized("connections.status.needs_reauth"))
                .font(FairyTheme.Typography.micro11)
                .foregroundStyle(FairyTheme.semanticWarning)
                .padding(.horizontal, 6)
                .padding(.vertical, 2)
                .background(FairyTheme.semanticWarningSoft, in: Capsule())
        case .error:
            Text(l10n.localized("connections.status.error"))
                .font(FairyTheme.Typography.micro11)
                .foregroundStyle(FairyTheme.semanticDanger)
                .padding(.horizontal, 6)
                .padding(.vertical, 2)
                .background(FairyTheme.semanticDangerSoft, in: Capsule())
        default:
            EmptyView()
        }
    }

    @ViewBuilder
    private func oauthActionButtons(for app: ConnectorAppDTO) -> some View {
        if app.status == .connected {
            HStack(spacing: 6) {
                Button(l10n.localized("connections.oauth.sync_action")) {
                    Task { await viewModel.syncOAuthTools(appID: app.appID) }
                }
                .buttonStyle(.bordered)
                .controlSize(.small)

                Button(l10n.localized("connections.oauth.disconnect_action")) {
                    onConfirmDisconnectOAuth(app)
                }
                .buttonStyle(.bordered)
                .controlSize(.small)
            }
        } else {
            Button {
                onStartOAuth(app.appID)
            } label: {
                Text(
                    l10n.localized(
                        app.status == .needsReauth
                            ? "connections.oauth.reconnect_action"
                            : "connections.oauth.connect_action"
                    )
                )
                .font(FairyTheme.Typography.caption12Medium)
                .foregroundStyle(FairyTheme.accentText)
                .padding(.horizontal, 12)
                .frame(height: 26)
                .background(FairyTheme.accentPrimary, in: RoundedRectangle(cornerRadius: 6, style: .continuous))
            }
            .buttonStyle(.plain)
        }
    }

    // MARK: - Card 2: Shared MCP

    private var sharedMCPCard: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(l10n.localized("connections.shared_mcp.section_title"))
                .font(FairyTheme.Typography.body14)
                .foregroundStyle(FairyTheme.inkPrimary)

            if viewModel.sharedMCPServers.isEmpty {
                Text(l10n.localized("connections.shared_mcp.empty"))
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.inkMuted)
            } else {
                ForEach(viewModel.sharedMCPServers) { server in
                    HStack(spacing: 12) {
                        VStack(alignment: .leading, spacing: 3) {
                            HStack(spacing: 6) {
                                Text(server.name)
                                    .font(FairyTheme.Typography.body13Medium)
                                    .foregroundStyle(FairyTheme.inkPrimary)
                                if server.forceReadOnly {
                                    badgePill(l10n.localized("connections.badge.read_only"))
                                }
                                if server.allowPrivateIP {
                                    badgePill(l10n.localized("connections.badge.private_network"))
                                }
                            }
                            Text(server.description.isEmpty ? server.endpointURL : server.description)
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkMuted)
                                .lineLimit(1)
                        }

                        Spacer(minLength: 0)

                        Toggle(
                            server.name,
                            isOn: Binding(
                                get: { server.userEnabled ?? server.isEnabled },
                                set: { enabled in Task { await viewModel.toggleSharedMCP(server, enabled: enabled) } }
                            )
                        )
                        .labelsHidden()
                        .toggleStyle(FairySwitchToggleStyle())
                        .accessibilityLabel(server.name)
                    }
                    .padding(.vertical, 3)
                }
            }
        }
        .padding(16)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(FairyTheme.surfaceElevated, in: RoundedRectangle(cornerRadius: 12, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
        )
    }

    // MARK: - Card 3: Personal MCP

    private var personalMCPCard: some View {
        VStack(alignment: .leading, spacing: 12) {
            HStack {
                Text(l10n.localized("connections.personal_mcp.section_title"))
                    .font(FairyTheme.Typography.body14)
                    .foregroundStyle(FairyTheme.inkPrimary)

                if let maxPerUser = viewModel.personalPolicy?.maxPerUser, maxPerUser > 0 {
                    Text("\(viewModel.effectivePersonalCount)/\(maxPerUser)")
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkMuted)
                        .fairyMonospacedDigits()
                }

                Spacer(minLength: 0)

                Button {
                    onPresentPersonalMCPEditor(nil)
                } label: {
                    HStack(spacing: 4) {
                        Image(systemName: "plus")
                            .font(.system(size: 11, weight: .semibold))
                        Text(l10n.localized("connections.personal_mcp.add_action"))
                            .font(FairyTheme.Typography.caption12Medium)
                    }
                    .foregroundStyle(FairyTheme.accentText)
                    .padding(.horizontal, 10)
                    .frame(height: 26)
                    .background(
                        FairyTheme.accentPrimary.opacity(viewModel.canAddPersonalMCP ? 1.0 : 0.4),
                        in: RoundedRectangle(cornerRadius: 6, style: .continuous)
                    )
                }
                .buttonStyle(.plain)
                .disabled(!viewModel.canAddPersonalMCP)
            }

            if viewModel.personalMCPServers.isEmpty {
                Text(l10n.localized("connections.personal_mcp.empty"))
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.inkMuted)
            } else {
                ForEach(viewModel.personalMCPServers) { server in
                    HStack(spacing: 10) {
                        VStack(alignment: .leading, spacing: 3) {
                            HStack(spacing: 6) {
                                Text(server.name)
                                    .font(FairyTheme.Typography.body13Medium)
                                    .foregroundStyle(FairyTheme.inkPrimary)
                                if server.forceReadOnly {
                                    badgePill(l10n.localized("connections.badge.read_only"))
                                }
                                if server.allowPrivateIP {
                                    badgePill(l10n.localized("connections.badge.private_network"))
                                }
                            }
                            Text(server.endpointURL)
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkMuted)
                                .lineLimit(1)
                                .truncationMode(.middle)
                        }

                        Spacer(minLength: 0)

                        Button(l10n.localized("mcp.editor.test_action")) {
                            Task { await viewModel.testPersonalMCP(server) }
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.small)

                        Button(l10n.localized("common.edit")) {
                            onPresentPersonalMCPEditor(server)
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.small)

                        Toggle(
                            server.name,
                            isOn: Binding(
                                get: { server.isEnabled },
                                set: { enabled in Task { await viewModel.togglePersonalMCP(server, enabled: enabled) } }
                            )
                        )
                        .labelsHidden()
                        .toggleStyle(FairySwitchToggleStyle())
                        .accessibilityLabel(server.name)

                        Button {
                            onConfirmDeletePersonalMCP(server)
                        } label: {
                            Image(systemName: "trash")
                                .font(.system(size: 12))
                                .foregroundStyle(FairyTheme.semanticDanger)
                        }
                        .buttonStyle(.plain)
                    }
                    .padding(.vertical, 3)
                }
            }
        }
        .padding(16)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(FairyTheme.surfaceElevated, in: RoundedRectangle(cornerRadius: 12, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
        )
    }

    private func badgePill(_ text: String) -> some View {
        Text(text)
            .font(FairyTheme.Typography.micro11)
            .foregroundStyle(FairyTheme.inkSecondary)
            .padding(.horizontal, 6)
            .padding(.vertical, 2)
            .background(FairyTheme.modalWell, in: Capsule())
    }
}
