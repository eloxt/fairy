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
    public private(set) var emailAccounts: [EmailAccountDTO] = []
    public private(set) var emailPresets: [EmailProviderPresetDTO] = EmailProviderPresetDTO.builtInFallbackPresets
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
            emailAccounts = resp.emailAccounts
            sharedMCPServers = resp.sharedMCPServers
            personalMCPServers = resp.personalMCPServers
            personalPolicy = resp.personalPolicy
            totalPersonalMCPCount = resp.totalPersonalMCPCount ?? resp.personalMCPServers.count
            hasLoadedOnce = true
            errorMessage = nil
            if let presetResp = try? await client.listEmailPresets(), !presetResp.presets.isEmpty {
                emailPresets = presetResp.presets
            }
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

    // MARK: - Hosted Email Accounts (V4.3 Phase 1)

    public func testEmailAccount(_ account: EmailAccountDTO) async {
        guard let client = try? session.activeAPIClient() else { return }
        busyItemIDs.insert(account.id)
        defer { busyItemIDs.remove(account.id) }
        do {
            let res = try await client.testEmailAccount(id: account.id)
            if res.ok {
                if res.smtpSkipped {
                    statusBannerMessage = session.languageCoordinator.localized(
                        "connections.email.test_success_imap_only",
                        args: ["imap_ms": "\(res.imapLatencyMs ?? 0)"]
                    )
                } else {
                    statusBannerMessage = session.languageCoordinator.localized(
                        "connections.email.test_success",
                        args: [
                            "imap_ms": "\(res.imapLatencyMs ?? 0)",
                            "smtp_ms": "\(res.smtpLatencyMs ?? 0)",
                        ]
                    )
                }
                errorMessage = nil
            } else {
                statusBannerMessage = nil
                errorMessage = res.message ?? session.languageCoordinator.localized("connections.email.test_failed")
            }
            await loadOverview()
        } catch {
            errorMessage = session.localizedError(error)
        }
    }

    public func testEmailAccountConfig(_ submission: EmailAccountFormSubmission, existingID: String?) async -> Result<TestEmailAccountResponse, Error> {
        guard let client = try? session.activeAPIClient() else {
            return .failure(FairyAPIError.unauthorized)
        }
        do {
            let res = try await client.testEmailAccountConfig(submission.toTestRequest(accountID: existingID))
            return .success(res)
        } catch {
            return .failure(error)
        }
    }

    public func saveEmailAccount(_ submission: EmailAccountFormSubmission, existing: EmailAccountDTO?) async -> Error? {
        guard let client = try? session.activeAPIClient() else {
            return FairyAPIError.unauthorized
        }
        do {
            if let existing {
                _ = try await client.updateEmailAccount(id: existing.id, submission.toUpdateRequest())
            } else {
                _ = try await client.createEmailAccount(submission.toCreateRequest())
            }
            statusBannerMessage = session.languageCoordinator.localized("connections.email.saved_toast")
            errorMessage = nil
            await loadOverview()
            return nil
        } catch {
            return error
        }
    }

    public func toggleEmailAccount(_ account: EmailAccountDTO, enabled: Bool) async {
        guard let client = try? session.activeAPIClient() else { return }
        busyItemIDs.insert(account.id)
        defer { busyItemIDs.remove(account.id) }
        do {
            _ = try await client.updateEmailAccount(
                id: account.id,
                UpdateEmailAccountRequest(status: enabled ? .connected : .disabled)
            )
            errorMessage = nil
            await loadOverview()
        } catch {
            errorMessage = session.localizedError(error)
        }
    }

    public func setEmailAccountsForTesting(_ accounts: [EmailAccountDTO]) {
        emailAccounts = accounts
        hasLoadedOnce = true
    }

    public func setOverviewForTesting(
        oauthConnectors: [ConnectorAppDTO],
        emailAccounts: [EmailAccountDTO],
        sharedMCPServers: [UserMCPServerDTO],
        personalMCPServers: [UserMCPServerDTO],
        personalPolicy: PersonalMCPPolicyDTO? = nil
    ) {
        self.oauthConnectors = oauthConnectors
        self.emailAccounts = emailAccounts
        self.sharedMCPServers = sharedMCPServers
        self.personalMCPServers = personalMCPServers
        self.personalPolicy = personalPolicy
        self.totalPersonalMCPCount = personalMCPServers.count
        self.hasLoadedOnce = true
    }

    public func deleteEmailAccount(_ account: EmailAccountDTO) async {
        guard let client = try? session.activeAPIClient() else { return }
        busyItemIDs.insert(account.id)
        defer { busyItemIDs.remove(account.id) }
        do {
            _ = try await client.deleteEmailAccount(id: account.id)
            emailAccounts.removeAll { $0.id == account.id }
            statusBannerMessage = session.languageCoordinator.localized(
                "connections.email.deleted_toast",
                args: ["email": account.emailAddress]
            )
            errorMessage = nil
        } catch {
            errorMessage = session.localizedError(error)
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
    private nonisolated(unsafe) var connectionsUpdateObserver: NSObjectProtocol?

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
        window.titlebarSeparatorStyle = .none
        window.toolbarStyle = .unified
        window.isMovableByWindowBackground = false
        window.tabbingMode = .disallowed
        window.backgroundColor = FairyTheme.surfaceInspectorNS
        window.isReleasedWhenClosed = false

        let chromeToolbar = NSToolbar(identifier: NSToolbar.Identifier("com.eloxt.fairy.connections.toolbar"))
        chromeToolbar.displayMode = .iconOnly
        chromeToolbar.showsBaselineSeparator = false
        chromeToolbar.allowsUserCustomization = false
        chromeToolbar.autosavesConfiguration = false
        window.toolbar = chromeToolbar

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
            onPresentEmailEditor: { [weak self] existing in
                self?.presentEmailAccountEditorSheet(existing: existing)
            },
            onConfirmDeleteEmail: { [weak self] account in
                self?.presentDeleteEmailAccountAlert(for: account)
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
        window.setContentSize(size)

        languageObserverID = session.languageCoordinator.registerSurfaceObserver(.mainWindow) { [weak self] l10n in
            self?.window?.title = l10n.localized("connections.title")
        }
        connectionsUpdateObserver = NotificationCenter.default.addObserver(
            forName: .fairyConnectionsDidUpdate,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor [weak self] in
                guard let self, self.window?.isVisible == true else { return }
                await self.viewModel.loadOverview()
            }
        }
    }

    deinit {
        if let obs = connectionsUpdateObserver {
            NotificationCenter.default.removeObserver(obs)
        }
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

    /// Presents the Hosted Email editor as a child sheet directly on the Connections window (`sheetParent`).
    public func presentEmailAccountEditorSheet(existing: EmailAccountDTO?) {
        guard let parentWindow = window else { return }
        let sheetWindow = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 440, height: 420),
            styleMask: [.titled, .closable],
            backing: .buffered,
            defer: false
        )
        sheetWindow.isReleasedWhenClosed = false
        sheetWindow.backgroundColor = FairyTheme.surfaceInspectorNS
        sheetWindow.appearance = parentWindow.effectiveAppearance

        let editor = EmailAccountEditorSheetView(
            existingAccount: existing,
            presets: viewModel.emailPresets,
            l10n: session.languageCoordinator,
            onTest: { [weak self] sub in
                guard let self else { return .failure(FairyAPIError.unauthorized) }
                return await self.viewModel.testEmailAccountConfig(sub, existingID: existing?.id)
            },
            onSave: { [weak self] sub in
                guard let self else { return FairyAPIError.unauthorized }
                return await self.viewModel.saveEmailAccount(sub, existing: existing)
            },
            onDelete: existing == nil ? nil : { [weak self, weak sheetWindow] account in
                if let sheet = sheetWindow {
                    sheet.sheetParent?.endSheet(sheet)
                    sheet.orderOut(nil)
                }
                Task { @MainActor [weak self] in
                    self?.presentDeleteEmailAccountAlert(for: account)
                }
            },
            onDismiss: { [weak sheetWindow] in
                guard let sheet = sheetWindow else { return }
                sheet.sheetParent?.endSheet(sheet)
                sheet.orderOut(nil)
            }
        )
        let hosting = NSHostingController(rootView: editor)
        hosting.sizingOptions = .preferredContentSize
        sheetWindow.contentViewController = hosting
        parentWindow.beginSheet(sheetWindow) { _ in }
    }

    public static func deleteEmailAccountMessage(for account: EmailAccountDTO, l10n: LanguageCoordinator) -> String {
        if account.automationCount > 0 {
            return l10n.localized(
                "connections.email.delete_message_with_automations",
                args: ["count": "\(account.automationCount)"]
            )
        }
        return l10n.localized("connections.email.delete_message")
    }

    private func presentDeleteEmailAccountAlert(for account: EmailAccountDTO) {
        guard let parentWindow = window else { return }
        let l10n = session.languageCoordinator
        let alert = NSAlert()
        alert.alertStyle = .warning
        alert.messageText = l10n.localized(
            "connections.email.delete_title",
            args: ["email": account.emailAddress]
        )
        alert.informativeText = Self.deleteEmailAccountMessage(for: account, l10n: l10n)
        alert.addButton(withTitle: l10n.localized("common.cancel"))
        let deleteBtn = alert.addButton(withTitle: l10n.localized("common.delete"))
        deleteBtn.hasDestructiveAction = true
        alert.beginSheetModal(for: parentWindow) { [weak self] response in
            guard response == .alertSecondButtonReturn else { return }
            Task { @MainActor [weak self] in
                await self?.viewModel.deleteEmailAccount(account)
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
        sheetWindow.backgroundColor = FairyTheme.surfaceInspectorNS
        sheetWindow.appearance = parentWindow.effectiveAppearance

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
        let hosting = NSHostingController(rootView: editor)
        hosting.sizingOptions = .preferredContentSize
        sheetWindow.contentViewController = hosting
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
    static let barHeight: CGFloat = AuthChromeControlsBar.barHeight
    static let leadingTrafficLightClearance: CGFloat = AuthChromeControlsBar.leadingTrafficLightClearance
    static let controlRowTopOffset: CGFloat = AuthChromeControlsBar.controlRowTopOffset
    static let controlHeight: CGFloat = AuthChromeControlsBar.controlHeight

    let session: AppSessionController
    let viewModel: ConnectionsModalViewModel
    let onStartOAuth: (String) -> Void
    let onConfirmDisconnectOAuth: (ConnectorAppDTO) -> Void
    let onPresentEmailEditor: (EmailAccountDTO?) -> Void
    let onConfirmDeleteEmail: (EmailAccountDTO) -> Void
    let onPresentPersonalMCPEditor: (UserMCPServerDTO?) -> Void
    let onConfirmDeletePersonalMCP: (UserMCPServerDTO) -> Void
    let onClose: () -> Void

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    var body: some View {
        VStack(spacing: 0) {
            // Fixed 52pt `.unified` top header bar centering title & refresh button on macOS traffic-light centerY (26pt).
            ZStack(alignment: .center) {
                WindowTitlebarDragOverlay()

                HStack(alignment: .center, spacing: 8) {
                    Text(l10n.localized("connections.title"))
                        .font(FairyTheme.Typography.subhead15)
                        .foregroundStyle(FairyTheme.inkPrimary)
                        .frame(height: Self.controlHeight, alignment: .center)
                        .background(TopBarLayoutAnchorView(id: "connections.title"))

                    Spacer(minLength: 0)

                    Button {
                        Task { await viewModel.loadOverview() }
                    } label: {
                        Image(systemName: "arrow.clockwise")
                            .font(.system(size: 12, weight: .medium))
                    }
                    .buttonStyle(FairyCircularGlassIconButtonStyle(size: Self.controlHeight))
                    .background(TopBarLayoutAnchorView(id: "connections.refresh"))
                    .disabled(viewModel.isLoading)
                    .help(l10n.localized("common.refresh"))
                    .accessibilityLabel(l10n.localized("common.refresh"))
                }
                .padding(.leading, Self.leadingTrafficLightClearance)
                .padding(.trailing, 16)
            }
            .frame(height: Self.barHeight)
            .background(FairyTheme.surfaceElevated)

            Rectangle()
                .fill(FairyTheme.hairlineSubtle)
                .frame(height: FairyTheme.hairlineWidth)

            Form {
                if let banner = viewModel.statusBannerMessage, !banner.isEmpty {
                    Section {
                        Text(banner)
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.semanticSuccess)
                            .frame(maxWidth: .infinity, alignment: .leading)
                    }
                }

                if let err = viewModel.errorMessage, !err.isEmpty {
                    Section {
                        Text(err)
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.semanticDanger)
                            .frame(maxWidth: .infinity, alignment: .leading)
                    }
                }

                oauthConnectorsSection
                emailAccountsSection
                sharedMCPSection
                personalMCPSection
            }
            .formStyle(.grouped)
            .fairyInspectorGroupedSurface()
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .fairyNativeAccentGuard()
        .environment(\.locale, l10n.locale)
    }

    // MARK: - Section 1: OAuth Connectors

    private var oauthConnectorsSection: some View {
        Section(l10n.localized("connections.oauth.section_title")) {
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
                            Text(app.name)
                                .font(FairyTheme.Typography.body13Medium)
                                .foregroundStyle(FairyTheme.inkPrimary)
                                .lineLimit(1)

                            rowSubtitleView(for: oauthRowSubtitleParts(for: app))
                        }

                        Spacer(minLength: 0)

                        if viewModel.busyItemIDs.contains(app.appID) {
                            ProgressView().controlSize(.small)
                        } else {
                            oauthActionButtons(for: app)
                        }
                    }
                    .padding(.vertical, 2)
                }
            }
        }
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
    }

    private struct RowSubtitleParts {
        let statusPrefix: String?
        let statusColor: Color?
        let secondaryParts: [String]

        var isEmpty: Bool {
            statusPrefix == nil && secondaryParts.isEmpty
        }
    }

    @ViewBuilder
    private func rowSubtitleView(for parts: RowSubtitleParts) -> some View {
        if !parts.isEmpty {
            HStack(spacing: 5) {
                if let statusColor = parts.statusColor {
                    Circle()
                        .fill(statusColor)
                        .frame(width: 6, height: 6)
                        .accessibilityHidden(true)
                }
                subtitleText(for: parts)
                    .font(FairyTheme.Typography.caption12)
                    .lineLimit(1)
                    .truncationMode(.tail)
            }
        }
    }

    private func subtitleText(for parts: RowSubtitleParts) -> Text {
        let secondaryJoined = parts.secondaryParts.joined(separator: " · ")
        if let prefix = parts.statusPrefix {
            let prefixText = Text(prefix).foregroundStyle(parts.statusColor ?? FairyTheme.inkSecondary)
            if secondaryJoined.isEmpty {
                return prefixText
            }
            let tailColor = parts.statusColor != nil ? FairyTheme.inkSecondary : FairyTheme.inkMuted
            let tailText = Text(" · \(secondaryJoined)").foregroundStyle(tailColor)
            return Text("\(prefixText)\(tailText)")
        }
        return Text(secondaryJoined).foregroundStyle(FairyTheme.inkMuted)
    }

    private func oauthRowSubtitleParts(for app: ConnectorAppDTO) -> RowSubtitleParts {
        let statusPrefix: String?
        let statusColor: Color?
        switch app.status {
        case .needsReauth:
            statusPrefix = l10n.localized("connections.status.needs_reauth")
            statusColor = FairyTheme.semanticWarning
        case .error:
            statusPrefix = l10n.localized("connections.status.error")
            statusColor = FairyTheme.semanticDanger
        default:
            statusPrefix = nil
            statusColor = nil
        }

        var secondaryParts: [String] = []
        let detail = (app.accountLabel ?? app.description).trimmingCharacters(in: .whitespacesAndNewlines)
        if !detail.isEmpty {
            secondaryParts.append(detail)
        }
        if app.forceReadOnly {
            secondaryParts.append(l10n.localized("connections.badge.read_only"))
        }
        if app.allowPrivateIP {
            secondaryParts.append(l10n.localized("connections.badge.private_network"))
        }
        return RowSubtitleParts(
            statusPrefix: statusPrefix,
            statusColor: statusColor,
            secondaryParts: secondaryParts
        )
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
                .fairyProminentButtonLabel()
            }
            .buttonStyle(.borderedProminent)
            .tint(FairyTheme.accentPrimary)
            .controlSize(.small)
        }
    }

    // MARK: - Section 1.5: Hosted Email Accounts (V4.3 Phase 1)

    private var emailAccountsSection: some View {
        Section {
            if viewModel.emailAccounts.isEmpty {
                Text(l10n.localized("connections.email.empty"))
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.inkMuted)
            } else {
                ForEach(viewModel.emailAccounts) { account in
                    HStack(spacing: 10) {
                        Button {
                            onPresentEmailEditor(account)
                        } label: {
                            HStack(spacing: 12) {
                                ZStack {
                                    FairyTheme.modalWell
                                    Image(systemName: "envelope")
                                        .font(.system(size: 15, weight: .medium))
                                        .foregroundStyle(FairyTheme.inkPrimary)
                                }
                                .frame(width: 36, height: 36)
                                .clipShape(RoundedRectangle(cornerRadius: 9, style: .continuous))

                                VStack(alignment: .leading, spacing: 3) {
                                    Text(account.primaryTitle)
                                        .font(FairyTheme.Typography.body13Medium)
                                        .foregroundStyle(FairyTheme.inkPrimary)
                                        .lineLimit(1)

                                    rowSubtitleView(for: emailRowSubtitleParts(for: account))
                                }

                                Spacer(minLength: 0)
                            }
                            .contentShape(Rectangle())
                        }
                        .buttonStyle(FairyInteractiveRowButtonStyle(cornerRadius: 8, horizontalPadding: 4, verticalPadding: 2))
                        .padding(.horizontal, -4)

                        if viewModel.busyItemIDs.contains(account.id) {
                            ProgressView().controlSize(.small)
                        } else {
                            Toggle(
                                account.emailAddress,
                                isOn: Binding(
                                    get: { account.status != .disabled },
                                    set: { enabled in Task { await viewModel.toggleEmailAccount(account, enabled: enabled) } }
                                )
                            )
                            .labelsHidden()
                            .toggleStyle(.switch)
                            .controlSize(.small)
                            .accessibilityLabel(account.emailAddress)

                            Image(systemName: "chevron.right")
                                .font(.system(size: 11, weight: .semibold))
                                .foregroundStyle(FairyTheme.inkMuted)
                        }
                    }
                    .padding(.vertical, 2)
                    .contextMenu {
                        Button(l10n.localized("common.edit")) {
                            onPresentEmailEditor(account)
                        }
                        Button(l10n.localized("connections.email.test")) {
                            Task { await viewModel.testEmailAccount(account) }
                        }
                        Button(
                            account.status == .disabled
                                ? l10n.localized("connections.email.status.connected")
                                : l10n.localized("connections.email.status.disabled")
                        ) {
                            Task { await viewModel.toggleEmailAccount(account, enabled: account.status == .disabled) }
                        }
                        Divider()
                        Button(role: .destructive) {
                            onConfirmDeleteEmail(account)
                        } label: {
                            Text(l10n.localized("connections.email.delete_action"))
                        }
                    }
                }
            }
        } header: {
            HStack {
                Text(l10n.localized("connections.email.section_title"))
                Spacer(minLength: 0)
                Button {
                    onPresentEmailEditor(nil)
                } label: {
                    Image(systemName: "plus")
                        .font(.system(size: 12, weight: .semibold))
                }
                .buttonStyle(FairyIconButtonStyle(size: 22, cornerRadius: 6))
                .help(l10n.localized("connections.email.add"))
                .accessibilityLabel(l10n.localized("connections.email.add"))
            }
        }
    }

    private func emailRowSubtitleParts(for account: EmailAccountDTO) -> RowSubtitleParts {
        let statusPrefix: String?
        let statusColor: Color?
        switch account.status {
        case .needsReauth:
            statusPrefix = l10n.localized("connections.status.needs_reauth")
            statusColor = FairyTheme.semanticWarning
        case .error:
            statusPrefix = l10n.localized("connections.status.error")
            statusColor = FairyTheme.semanticDanger
        case .connected, .disabled, .unknown:
            statusPrefix = nil
            statusColor = nil
        }

        var secondaryParts: [String] = []
        if let secondary = account.secondarySubtitle?.trimmingCharacters(in: .whitespacesAndNewlines), !secondary.isEmpty {
            secondaryParts.append(secondary)
        }
        switch account.status {
        case .connected:
            if secondaryParts.isEmpty {
                secondaryParts.append(l10n.localized("connections.email.status.connected"))
            }
        case .disabled, .unknown:
            secondaryParts.append(l10n.localized("connections.email.status.disabled"))
        case .needsReauth, .error:
            break
        }
        if account.isDefault {
            secondaryParts.append(l10n.localized("connections.email.default_badge"))
        }
        if account.status != .disabled && !account.sendEnabled {
            secondaryParts.append(l10n.localized("connections.badge.read_only"))
        }
        if account.allowPrivateIP {
            secondaryParts.append(l10n.localized("connections.badge.private_network"))
        }
        return RowSubtitleParts(
            statusPrefix: statusPrefix,
            statusColor: statusColor,
            secondaryParts: secondaryParts
        )
    }

    // MARK: - Section 2: Shared MCP

    private var sharedMCPSection: some View {
        Section(l10n.localized("connections.shared_mcp.section_title")) {
            if viewModel.sharedMCPServers.isEmpty {
                Text(l10n.localized("connections.shared_mcp.empty"))
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.inkMuted)
            } else {
                ForEach(viewModel.sharedMCPServers) { server in
                    HStack(spacing: 12) {
                        ZStack {
                            FairyTheme.modalWell
                            Image(systemName: "server.rack")
                                .font(.system(size: 15, weight: .medium))
                                .foregroundStyle(FairyTheme.inkSecondary)
                        }
                        .frame(width: 36, height: 36)
                        .clipShape(RoundedRectangle(cornerRadius: 9, style: .continuous))

                        VStack(alignment: .leading, spacing: 3) {
                            Text(server.name)
                                .font(FairyTheme.Typography.body13Medium)
                                .foregroundStyle(FairyTheme.inkPrimary)
                                .lineLimit(1)
                            Text(mcpRowSubtitle(primary: server.description.isEmpty ? server.endpointURL : server.description, forceReadOnly: server.forceReadOnly, allowPrivateIP: server.allowPrivateIP))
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
                        .toggleStyle(.switch)
                        .controlSize(.small)
                        .accessibilityLabel(server.name)
                    }
                    .padding(.vertical, 2)
                }
            }
        }
    }

    // MARK: - Section 3: Personal MCP

    private var personalMCPSection: some View {
        Section {
            if viewModel.personalMCPServers.isEmpty {
                Text(l10n.localized("connections.personal_mcp.empty"))
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.inkMuted)
            } else {
                ForEach(viewModel.personalMCPServers) { server in
                    HStack(spacing: 12) {
                        ZStack {
                            FairyTheme.modalWell
                            Image(systemName: "puzzlepiece.extension")
                                .font(.system(size: 15, weight: .medium))
                                .foregroundStyle(FairyTheme.inkSecondary)
                        }
                        .frame(width: 36, height: 36)
                        .clipShape(RoundedRectangle(cornerRadius: 9, style: .continuous))

                        VStack(alignment: .leading, spacing: 3) {
                            Text(server.name)
                                .font(FairyTheme.Typography.body13Medium)
                                .foregroundStyle(FairyTheme.inkPrimary)
                                .lineLimit(1)
                            Text(mcpRowSubtitle(primary: server.endpointURL, forceReadOnly: server.forceReadOnly, allowPrivateIP: server.allowPrivateIP))
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkMuted)
                                .lineLimit(1)
                                .truncationMode(.middle)
                        }

                        Spacer(minLength: 0)

                        if viewModel.busyItemIDs.contains(server.id) {
                            ProgressView().controlSize(.small)
                        } else {
                            Toggle(
                                server.name,
                                isOn: Binding(
                                    get: { server.isEnabled },
                                    set: { enabled in Task { await viewModel.togglePersonalMCP(server, enabled: enabled) } }
                                )
                            )
                            .labelsHidden()
                            .toggleStyle(.switch)
                            .controlSize(.small)
                            .accessibilityLabel(server.name)

                            ConnectionsMCPMoreMenuButton(
                                l10n: l10n,
                                onTest: { Task { await viewModel.testPersonalMCP(server) } },
                                onEdit: { onPresentPersonalMCPEditor(server) },
                                onDelete: { onConfirmDeletePersonalMCP(server) }
                            )
                        }
                    }
                    .padding(.vertical, 2)
                    .contextMenu {
                        Button(l10n.localized("mcp.editor.test_action")) {
                            Task { await viewModel.testPersonalMCP(server) }
                        }
                        Button(l10n.localized("common.edit")) {
                            onPresentPersonalMCPEditor(server)
                        }
                        Divider()
                        Button(role: .destructive) {
                            onConfirmDeletePersonalMCP(server)
                        } label: {
                            Text(l10n.localized("common.delete"))
                        }
                    }
                }
            }
        } header: {
            HStack {
                Text(l10n.localized("connections.personal_mcp.section_title"))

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
                    Image(systemName: "plus")
                        .font(.system(size: 12, weight: .semibold))
                }
                .buttonStyle(FairyIconButtonStyle(size: 22, cornerRadius: 6))
                .disabled(!viewModel.canAddPersonalMCP)
                .help(l10n.localized("connections.personal_mcp.add_action"))
                .accessibilityLabel(l10n.localized("connections.personal_mcp.add_action"))
            }
        }
    }

    private func mcpRowSubtitle(primary: String, forceReadOnly: Bool, allowPrivateIP: Bool) -> String {
        var parts: [String] = []
        let trimmed = primary.trimmingCharacters(in: .whitespacesAndNewlines)
        if !trimmed.isEmpty {
            parts.append(trimmed)
        }
        if forceReadOnly {
            parts.append(l10n.localized("connections.badge.read_only"))
        }
        if allowPrivateIP {
            parts.append(l10n.localized("connections.badge.private_network"))
        }
        return parts.joined(separator: " · ")
    }
}

/// Interactive hover/pressed `ellipsis` action button for Personal MCP rows that opens a native
/// macOS `NSMenu` dropdown (`Test`, `Edit`, destructive `Delete`) with unified `FairyIconButtonStyle` feedback.
private struct ConnectionsMCPMoreMenuButton: View {
    let l10n: LanguageCoordinator
    let onTest: @MainActor () -> Void
    let onEdit: @MainActor () -> Void
    let onDelete: @MainActor () -> Void

    @State private var anchorView: NSView?

    var body: some View {
        Button {
            presentMenu()
        } label: {
            Image(systemName: "ellipsis")
                .font(.system(size: 12, weight: .semibold))
        }
        .buttonStyle(FairyIconButtonStyle(size: 24, cornerRadius: 6))
        .background(
            ConnectionsMenuAnchorBridge { view in
                anchorView = view
            }
            .allowsHitTesting(false)
        )
        .help(l10n.localized("connections.mcp.more_actions"))
        .accessibilityLabel(l10n.localized("connections.mcp.more_actions"))
    }

    private func presentMenu() {
        guard let anchor = anchorView else { return }
        let menu = NSMenu()
        menu.autoenablesItems = false
        menu.addItem(ConnectionsClosureMenuItem(title: l10n.localized("mcp.editor.test_action"), action: onTest))
        menu.addItem(ConnectionsClosureMenuItem(title: l10n.localized("common.edit"), action: onEdit))
        menu.addItem(.separator())
        menu.addItem(ConnectionsClosureMenuItem(title: l10n.localized("common.delete"), action: onDelete))
        let popupOrigin = NSPoint(x: 0, y: anchor.bounds.height + 4)
        menu.popUp(positioning: nil, at: popupOrigin, in: anchor)
    }
}

private struct ConnectionsMenuAnchorBridge: NSViewRepresentable {
    let onResolve: (NSView) -> Void

    func makeNSView(context: Context) -> NSView {
        let view = NSView(frame: .zero)
        DispatchQueue.main.async {
            onResolve(view)
        }
        return view
    }

    func updateNSView(_ nsView: NSView, context: Context) {
        DispatchQueue.main.async {
            onResolve(nsView)
        }
    }
}

@MainActor
private final class ConnectionsClosureMenuItem: NSMenuItem {
    private let handler: @MainActor () -> Void

    init(title: String, action: @escaping @MainActor () -> Void) {
        self.handler = action
        super.init(title: title, action: #selector(handleClick), keyEquivalent: "")
        self.target = self
    }

    @available(*, unavailable)
    required init(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    @objc private func handleClick() {
        handler()
    }
}
