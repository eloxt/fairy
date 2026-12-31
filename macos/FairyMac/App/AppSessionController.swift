import FairyCore
import Foundation
import Network
import Observation

/// Abstraction over `Network.NWPathMonitor` so offline->online session recovery
/// can be verified deterministically in unit tests without flaky OS network hooks.
@MainActor
public protocol NetworkPathMonitoring: AnyObject {
    func start(onPathUpdate: @escaping @MainActor (Bool) -> Void)
    func stop()
}

/// Production `Network.NWPathMonitor` adapter forwarding reachability updates to `@MainActor`.
@MainActor
public final class SystemNetworkPathMonitor: NetworkPathMonitoring {
    private let queue = DispatchQueue(label: "com.eloxt.fairy.network.path-monitor", qos: .utility)
    private nonisolated(unsafe) var monitor: NWPathMonitor?

    public init() {}

    deinit {
        monitor?.pathUpdateHandler = nil
        monitor?.cancel()
    }

    public func start(onPathUpdate: @escaping @MainActor (Bool) -> Void) {
        stop()
        let nwMonitor = NWPathMonitor()
        nwMonitor.pathUpdateHandler = { path in
            let satisfied = path.status == .satisfied
            Task { @MainActor in
                onPathUpdate(satisfied)
            }
        }
        nwMonitor.start(queue: queue)
        monitor = nwMonitor
    }

    public func stop() {
        monitor?.pathUpdateHandler = nil
        monitor?.cancel()
        monitor = nil
    }
}

/// Three-state top-level navigation route for FairyMac (`auth` -> `accountGate` -> `main`).
public enum FairyMacRootRoute: Equatable, Sendable {
    case auth
    case accountGate(UserStatus)
    case main
}

/// Central `@MainActor @Observable` authentication & session lifecycle controller for FairyMac.
/// Mirrors `ios/FairyApp/App/AppSessionController.swift` (including R3 fixes) for macOS:
/// - Silent cold-start credential restore with `GET /v1/auth/me` verification and offline cold-launch continuity.
/// - `register(.pending)` automatically invokes `login(email:password:)` to obtain a pending token so
///   `AccountStatusGateView` "Refresh Status" calls `GET /v1/auth/me` and auto-enters the main window.
/// - Routes HTTP 403 `ERR_ACCOUNT_DISABLED` / `ERR_ACCOUNT_REJECTED` cleanly to the corresponding gate state.
/// - Clears credentials, memory caches, and `~/Library/Caches/com.eloxt.fairy/connector_icons/` on logout.
/// - Strictly locks server URL to `https://fairy.eloxt.cn` in Release builds (`#if DEBUG` / `FAIRY_SERVER_URL` only in Debug).
@MainActor
@Observable
public final class AppSessionController {
    public static let defaultServerURLString = "https://fairy.eloxt.cn"

    private static let serverURLDefaultsKey = "com.eloxt.fairy.serverURL"
    private static let deviceIDDefaultsKey = "com.eloxt.fairy.deviceID"
    private static let cachedUserDefaultsKeyPrefix = "com.eloxt.fairy.cachedUser.v1."
    private static let cachedUserEmailKeyPrefix = "com.eloxt.fairy.cachedUserEmail."

    public typealias StartupMigrationRunner = @MainActor () -> LegacyMigrationReport

    public private(set) var isAuthenticated: Bool = false
    public private(set) var isBootstrapping: Bool = false
    public private(set) var isOfflineSession: Bool = false
    public private(set) var currentUser: UserDTO?
    public private(set) var authenticatedUserID: String?
    public private(set) var blockedAccountGateStatus: UserStatus?
    public private(set) var blockedAccountEmail: String?
    public private(set) var activeModelSupportsVision: Bool = false
    public private(set) var serverURLString: String
    public private(set) var hasCompletedStartupMigration: Bool = false
    public private(set) var lastMigrationReport: LegacyMigrationReport?

    public var appearancePreference: FairyAppearancePreference {
        didSet {
            guard oldValue != appearancePreference else { return }
            AppAppearanceController.apply(appearancePreference, persist: true, defaults: defaults)
        }
    }

    public var rootRoute: FairyMacRootRoute {
        if let blocked = blockedAccountGateStatus, blocked != .active {
            return .accountGate(blocked)
        }
        guard isAuthenticated, let user = currentUser else {
            return .auth
        }
        if user.status != .active {
            return .accountGate(user.status)
        }
        return .main
    }

    public var requiresAccountGate: Bool {
        if case .accountGate = rootRoute { return true }
        return false
    }

    public var effectiveUserID: String? {
        currentUser?.id ?? authenticatedUserID
    }

    /// Read-only accessor for the persisted stable `client_instance_id` without mutating `defaults`.
    public var clientInstanceID: String? {
        ClientToolsCoordinator.existingValidClientInstanceID(defaults: defaults)
    }

    internal var defaultsStore: UserDefaults {
        defaults
    }

    public let languageCoordinator: LanguageCoordinator
    public let userAvatarStore = UserAvatarStore()
    public let connectorIconCache: ConnectorIconDiskCache
    public private(set) var tokenStore: any SecureTokenStore
    public private(set) var authActor: AuthTokenActor
    public private(set) var apiClient: FairyAPIClient?

    private let defaults: UserDefaults
    private let transport: any HTTPTransport
    private let usesCustomTokenStore: Bool
    private let connectorIconsCacheDirectory: URL
    private let isDebugBuild: Bool
    private let enableNetworkMonitor: Bool
    private let networkMonitor: (any NetworkPathMonitoring)?
    private let startupMigrationRunner: StartupMigrationRunner?
    private var lastKnownNetworkSatisfied: Bool?
    private var isMonitoringNetwork: Bool = false
    private var isRecoveringForeground: Bool = false
    private var sessionGeneration: UInt64 = 0
    private var cachedDeviceID: String?
    private var sessionStateObservers: [UUID: @MainActor () -> Void] = [:]
    private var willTeardownObservers: [UUID: @MainActor () async -> Void] = [:]

    @discardableResult
    public func addSessionStateObserver(_ observer: @escaping @MainActor () -> Void) -> UUID {
        let id = UUID()
        sessionStateObservers[id] = observer
        return id
    }

    public func removeSessionStateObserver(id: UUID) {
        sessionStateObservers.removeValue(forKey: id)
    }

    @discardableResult
    public func addWillTeardownObserver(_ observer: @escaping @MainActor () async -> Void) -> UUID {
        let id = UUID()
        willTeardownObservers[id] = observer
        return id
    }

    public func removeWillTeardownObserver(id: UUID) {
        willTeardownObservers.removeValue(forKey: id)
    }

    private func notifySessionStateChanged() {
        for observer in sessionStateObservers.values {
            observer()
        }
    }

    private func notifyWillTeardownObservers() async {
        let observers = Array(willTeardownObservers.values)
        for observer in observers {
            await observer()
        }
    }

    public var deviceID: String {
        if let cachedDeviceID, !cachedDeviceID.isEmpty {
            return cachedDeviceID
        }
        let resolved = KeychainTokenStore.loadOrCreateDeviceID(
            defaults: defaults,
            defaultsKey: Self.deviceIDDefaultsKey,
            backend: usesCustomTokenStore ? nil : SystemKeychainBackend()
        )
        cachedDeviceID = resolved
        return resolved
    }

    public init(
        tokenStore: (any SecureTokenStore)? = nil,
        defaults: UserDefaults = .standard,
        languageCoordinator: LanguageCoordinator? = nil,
        transport: any HTTPTransport = URLSessionHTTPTransport(),
        serverURL: String? = nil,
        connectorIconsCacheDirectory: URL? = nil,
        isDebugBuild: Bool? = nil,
        enableNetworkMonitor: Bool = true,
        networkMonitor: (any NetworkPathMonitoring)? = nil,
        startupMigrationRunner: StartupMigrationRunner? = nil
    ) {
        let resolvedDebug: Bool
        if let isDebugBuild {
            resolvedDebug = isDebugBuild
        } else {
            #if DEBUG
            resolvedDebug = true
            #else
            resolvedDebug = false
            #endif
        }
        self.isDebugBuild = resolvedDebug
        self.defaults = defaults
        self.transport = transport
        self.languageCoordinator = languageCoordinator ?? LanguageCoordinator(defaults: defaults)
        self.appearancePreference = AppAppearanceController.loadSaved(defaults: defaults)
        self.enableNetworkMonitor = enableNetworkMonitor
        if let networkMonitor {
            self.networkMonitor = networkMonitor
        } else if enableNetworkMonitor {
            self.networkMonitor = SystemNetworkPathMonitor()
        } else {
            self.networkMonitor = nil
        }

        let envURL = resolvedDebug ? Self.resolveEnvironmentServerURL() : nil
        let storedURL = resolvedDebug ? defaults.string(forKey: Self.serverURLDefaultsKey) : nil
        let initialURL = Self.resolveInitialServerURL(
            explicit: serverURL,
            isDebugBuild: resolvedDebug,
            environmentURL: envURL,
            storedDefaultsURL: storedURL
        )
        self.serverURLString = initialURL

        let resolvedStore: any SecureTokenStore
        let initialDeviceID: String
        if let customStore = tokenStore {
            resolvedStore = customStore
            initialDeviceID = ""
            self.usesCustomTokenStore = true
        } else {
            let resolvedDeviceID = KeychainTokenStore.loadOrCreateDeviceID(
                defaults: defaults,
                defaultsKey: Self.deviceIDDefaultsKey,
                backend: SystemKeychainBackend()
            )
            initialDeviceID = resolvedDeviceID
            self.cachedDeviceID = resolvedDeviceID
            resolvedStore = KeychainTokenStore(
                service: KeychainTokenStore.primaryService,
                legacyFallbackService: KeychainTokenStore.legacyService,
                account: KeychainTokenStore.accountKey(forServerURL: initialURL),
                fallbackDeviceID: resolvedDeviceID
            )
            self.usesCustomTokenStore = false
        }
        self.tokenStore = resolvedStore
        self.authActor = AuthTokenActor(store: resolvedStore)
        let resolvedIconsDir = connectorIconsCacheDirectory
            ?? Self.defaultConnectorIconsCacheDirectory()
        self.connectorIconsCacheDirectory = resolvedIconsDir
        self.connectorIconCache = ConnectorIconDiskCache(directoryURL: resolvedIconsDir)

        if let startupMigrationRunner {
            self.startupMigrationRunner = startupMigrationRunner
        } else if tokenStore == nil {
            let capturedDefaults = defaults
            let capturedURL = initialURL
            let capturedDeviceID = initialDeviceID
            self.startupMigrationRunner = {
                let migrator = LegacyMyGoMigrator(
                    defaults: capturedDefaults,
                    keychainAccount: KeychainTokenStore.accountKey(forServerURL: capturedURL),
                    fallbackDeviceID: capturedDeviceID
                )
                return migrator.migrateIfNeeded()
            }
        } else {
            self.startupMigrationRunner = nil
        }
    }

    /// Executes the one-shot legacy MyGo migrator strictly BEFORE `KeychainTokenStore.load()`,
    /// then refreshes in-memory language and appearance preferences from migrated defaults.
    @discardableResult
    public func runStartupMigrationIfNeeded() -> LegacyMigrationReport? {
        guard !hasCompletedStartupMigration else {
            return lastMigrationReport
        }
        hasCompletedStartupMigration = true
        guard let runner = startupMigrationRunner else {
            return nil
        }
        let report = runner()
        lastMigrationReport = report
        languageCoordinator.reloadFromDefaults(defaults)
        let savedAppearance = AppAppearanceController.loadSaved(defaults: defaults)
        if appearancePreference != savedAppearance {
            appearancePreference = savedAppearance
        }
        return report
    }

    public static func defaultConnectorIconsCacheDirectory() -> URL {
        let caches = FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask).first
            ?? FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent("Library/Caches", isDirectory: true)
        return caches
            .appendingPathComponent("com.eloxt.fairy", isDirectory: true)
            .appendingPathComponent("connector_icons", isDirectory: true)
    }

    /// Pure server URL resolver:
    /// - Release builds (`isDebugBuild == false`) strictly lock to `https://fairy.eloxt.cn`,
    ///   ignoring `environmentURL`, `storedDefaultsURL`, and any runtime override.
    /// - Debug builds (`isDebugBuild == true`) honor explicit > `FAIRY_SERVER_URL` > stored `UserDefaults` > default.
    public static func resolveInitialServerURL(
        explicit: String? = nil,
        isDebugBuild: Bool,
        environmentURL: String? = nil,
        storedDefaultsURL: String? = nil
    ) -> String {
        guard isDebugBuild else {
            return Self.defaultServerURLString
        }
        if let explicit = explicit?.trimmingCharacters(in: .whitespacesAndNewlines),
           !explicit.isEmpty,
           let normalized = try? ServerURLValidator.validateAndNormalize(explicit) {
            return normalized.absoluteString
        }
        if let envValue = environmentURL?.trimmingCharacters(in: .whitespacesAndNewlines),
           !envValue.isEmpty,
           let normalized = try? ServerURLValidator.validateAndNormalize(envValue) {
            return normalized.absoluteString
        }
        if let stored = storedDefaultsURL?.trimmingCharacters(in: .whitespacesAndNewlines),
           !stored.isEmpty,
           let normalized = try? ServerURLValidator.validateAndNormalize(stored) {
            return normalized.absoluteString
        }
        return Self.defaultServerURLString
    }

    private static func resolveEnvironmentServerURL() -> String? {
        if let envValue = ProcessInfo.processInfo.environment["FAIRY_SERVER_URL"]?
            .trimmingCharacters(in: .whitespacesAndNewlines),
           !envValue.isEmpty,
           let normalized = try? ServerURLValidator.validateAndNormalize(envValue) {
            return normalized.absoluteString
        }
        let args = ProcessInfo.processInfo.arguments
        if let idx = args.firstIndex(of: "-FAIRY_SERVER_URL"), idx + 1 < args.count {
            let candidate = args[idx + 1].trimmingCharacters(in: .whitespacesAndNewlines)
            if !candidate.isEmpty,
               let normalized = try? ServerURLValidator.validateAndNormalize(candidate) {
                return normalized.absoluteString
            }
        }
        return nil
    }

    /// Updates server URL in Debug builds only. In Release builds, strictly remains locked to `https://fairy.eloxt.cn`.
    @discardableResult
    public func updateServerURL(_ raw: String) throws -> URL {
        guard isDebugBuild else {
            return URL(string: Self.defaultServerURLString)!
        }
        let normalized = try ServerURLValidator.validateAndNormalize(raw)
        let previousURL = serverURLString
        let didChangeServer = previousURL.lowercased() != normalized.absoluteString.lowercased()
        let wasActiveOrGated = isAuthenticated || currentUser != nil || blockedAccountGateStatus != nil
        let previousUserID = effectiveUserID

        serverURLString = normalized.absoluteString
        defaults.set(serverURLString, forKey: Self.serverURLDefaultsKey)

        if didChangeServer {
            if wasActiveOrGated {
                sessionGeneration &+= 1
                isAuthenticated = false
                isOfflineSession = false
                currentUser = nil
                authenticatedUserID = nil
                blockedAccountGateStatus = nil
                blockedAccountEmail = nil
                activeModelSupportsVision = false

                BotAvatarMacStaticCache.shared.clearAll()
                FairyMacMarkdownCache.shared.clearAll()
                userAvatarStore.clear()
                URLCache.shared.removeAllCachedResponses()
                if let previousUserID, !previousUserID.isEmpty {
                    defaults.removeObject(forKey: Self.cachedUserEmailKey(forUserID: previousUserID))
                }
            }
            if !usesCustomTokenStore {
                let scopedStore = KeychainTokenStore(
                    service: KeychainTokenStore.primaryService,
                    legacyFallbackService: KeychainTokenStore.legacyService,
                    account: KeychainTokenStore.accountKey(forServerURL: serverURLString),
                    fallbackDeviceID: deviceID
                )
                self.tokenStore = scopedStore
                self.authActor = AuthTokenActor(store: scopedStore)
            }
        }
        apiClient = try buildAPIClient()
        notifySessionStateChanged()
        if didChangeServer && wasActiveOrGated {
            Task { @MainActor [weak self] in
                guard let self else { return }
                await self.notifyWillTeardownObservers()
                await MarkdownPrecomputeActor.shared.clearCache()
                await self.purgeConnectorIconsCache()
            }
        }
        return normalized
    }

    public func localizedError(_ error: Error) -> String {
        FairyErrorLocalizer.localize(error, locale: languageCoordinator.resolvedBundleCode)
    }

    /// Updates the cached `currentUser` profile after avatar upload/removal or profile mutation.
    public func updateCurrentUser(_ user: UserDTO) {
        currentUser = user
        authenticatedUserID = user.id
        persistCachedUser(user)
    }

    /// Returns the active `FairyAPIClient`, constructing one lazily if not yet initialized.
    public func activeAPIClient() throws -> FairyAPIClient {
        try ensureAPIClient()
    }

    // MARK: - Network Reachability Recovery (`NWPathMonitor`)

    public func startNetworkMonitoring() {
        guard enableNetworkMonitor, !isMonitoringNetwork, let networkMonitor else { return }
        isMonitoringNetwork = true
        networkMonitor.start { [weak self] isSatisfied in
            self?.handleNetworkReachabilityUpdate(isSatisfied: isSatisfied)
        }
    }

    public func stopNetworkMonitoring() {
        guard isMonitoringNetwork else { return }
        isMonitoringNetwork = false
        networkMonitor?.stop()
    }

    private func handleNetworkReachabilityUpdate(isSatisfied: Bool) {
        let previous = lastKnownNetworkSatisfied
        lastKnownNetworkSatisfied = isSatisfied

        guard isSatisfied else { return }
        // Trigger automatic re-verification when recovering from offline (either path transition or offline session).
        if previous == false || isOfflineSession {
            Task { @MainActor [weak self] in
                await self?.handleForegroundRecovery()
            }
        }
    }

    // MARK: - Cold Start Restore & Foreground Recovery

    /// Silently loads saved credentials and verifies them via `GET /v1/auth/me`.
    /// On transient offline launch, preserves the signed-in session using the cached user profile
    /// so the user enters `.main` immediately and refreshes automatically on foreground recovery.
    public func restoreSessionIfPossible() async {
        // Strictly execute legacy MyGo migration BEFORE touching KeychainTokenStore.load().
        _ = runStartupMigrationIfNeeded()

        let expectedGen = sessionGeneration
        isBootstrapping = true
        defer { isBootstrapping = false }

        do {
            let client = try ensureAPIClient()
            await client.installDefaultRefreshHandler()
            guard let creds = try await authActor.currentCredentials(),
                  (!creds.accessToken.isEmpty || !creds.refreshToken.isEmpty) else {
                isAuthenticated = false
                authenticatedUserID = nil
                currentUser = nil
                isOfflineSession = false
                return
            }

            if !creds.userID.isEmpty {
                authenticatedUserID = creds.userID
            }

            let me = try await client.getMe()
            guard sessionGeneration == expectedGen else { return }
            applyVerifiedUser(me.user, supportsVision: me.activeModelSupportsVision)
            isOfflineSession = false
        } catch FairyAPIError.unauthorized {
            guard sessionGeneration == expectedGen else { return }
            await performLocalCleanupOnAuthFailure()
        } catch {
            guard sessionGeneration == expectedGen else { return }
            if let gateStatus = Self.accountGateStatus(for: error) {
                await routeToBlockedAccountGate(
                    gateStatus,
                    preservedEmail: currentUser?.email ?? blockedAccountEmail ?? cachedUserEmail(for: effectiveUserID)
                )
                return
            }

            // Transient offline cold launch: preserve credentials and enter main shell if we have a cached active user.
            if let creds = try? await authActor.currentCredentials(),
               (!creds.accessToken.isEmpty || !creds.refreshToken.isEmpty) {
                if !creds.userID.isEmpty {
                    authenticatedUserID = creds.userID
                }
                if let cached = loadCachedUser(matchingUserID: creds.userID) {
                    currentUser = cached
                    authenticatedUserID = cached.id
                    isAuthenticated = true
                    isOfflineSession = true
                    notifySessionStateChanged()
                }
            }
        }
    }

    /// Invoked when the app returns to foreground or network connectivity recovers.
    public func handleForegroundRecovery() async {
        guard !isRecoveringForeground else { return }
        isRecoveringForeground = true
        defer { isRecoveringForeground = false }

        guard isAuthenticated || requiresAccountGate else {
            if !isBootstrapping,
               let creds = try? await authActor.currentCredentials(),
               (!creds.accessToken.isEmpty || !creds.refreshToken.isEmpty) {
                await restoreSessionIfPossible()
            }
            return
        }
        guard blockedAccountGateStatus == nil else { return }

        let expectedGen = sessionGeneration
        do {
            _ = try await refreshAccountStatus()
        } catch FairyAPIError.unauthorized {
            // `refreshAccountStatus()` already invoked `performLocalCleanupOnAuthFailure()`
            // and incremented `sessionGeneration` when matching `expectedGen`.
            // Guard against redundant teardown or tearing down a freshly authenticated session.
            if sessionGeneration == expectedGen {
                await performLocalCleanupOnAuthFailure()
            }
        } catch {
            // Keep existing session state on transient network failure.
            if sessionGeneration == expectedGen, isAuthenticated {
                isOfflineSession = true
            }
        }
    }

    // MARK: - Auth Actions

    public func login(email: String, password: String) async throws {
        let client = try ensureAPIClient()
        await client.installDefaultRefreshHandler()
        let expectedGen = sessionGeneration
        blockedAccountGateStatus = nil
        blockedAccountEmail = nil
        isOfflineSession = false

        let resp: AuthResponse
        do {
            resp = try await client.login(
                LoginRequest(email: email, password: password, deviceID: deviceID, platform: .macos)
            )
        } catch {
            guard sessionGeneration == expectedGen else { return }
            if let gateStatus = Self.accountGateStatus(for: error) {
                await routeToBlockedAccountGate(
                    gateStatus,
                    preservedEmail: email.trimmingCharacters(in: .whitespacesAndNewlines)
                )
                return
            }
            throw error
        }

        guard sessionGeneration == expectedGen else { return }
        applyVerifiedUser(resp.user, supportsVision: activeModelSupportsVision)
        if resp.user.status == .active, let me = try? await client.getMe() {
            guard sessionGeneration == expectedGen else { return }
            applyVerifiedUser(me.user, supportsVision: me.activeModelSupportsVision)
        }
    }

    /// Registers a new account. When the server returns `.pending`, automatically calls `login(email:password:)`
    /// to obtain and persist the pending session token so `AccountStatusGateView` "Refresh Status" can call
    /// `GET /v1/auth/me` and automatically enter the main window once approved.
    @discardableResult
    public func register(
        email: String,
        password: String,
        nickname: String,
        signupNote: String? = nil
    ) async throws -> RegisterResponse {
        let client = try ensureAPIClient()
        let resp = try await client.register(
            RegisterRequest(email: email, password: password, nickname: nickname, signupNote: signupNote)
        )
        if resp.user.status == .pending {
            do {
                try await login(email: email, password: password)
            } catch {
                let fallbackEmail = resp.user.email.isEmpty
                    ? email.trimmingCharacters(in: .whitespacesAndNewlines)
                    : resp.user.email
                blockedAccountEmail = fallbackEmail
                blockedAccountGateStatus = .pending
            }
        }
        return resp
    }

    public func resetPassword(email: String, code: String, newPassword: String) async throws {
        let client = try ensureAPIClient()
        _ = try await client.resetPassword(
            ResetPasswordRequest(email: email, code: code, newPassword: newPassword)
        )
    }

    /// Refreshes the current user's account status via `GET /v1/auth/me`.
    /// - Transitions `.pending` -> `.active` automatically into `.main`.
    /// - Routes HTTP 403 `ERR_ACCOUNT_DISABLED` / `ERR_ACCOUNT_REJECTED` cleanly into `.accountGate(...)`.
    @discardableResult
    public func refreshAccountStatus() async throws -> UserStatus {
        let client = try ensureAPIClient()
        await client.installDefaultRefreshHandler()
        let expectedGen = sessionGeneration

        if !isAuthenticated,
           let blocked = blockedAccountGateStatus,
           blocked == .pending,
           (try? await authActor.currentCredentials()) == nil {
            return .pending
        }

        let me: MeResponse
        do {
            me = try await client.getMe()
        } catch FairyAPIError.unauthorized {
            guard sessionGeneration == expectedGen else { return .pending }
            await performLocalCleanupOnAuthFailure()
            throw FairyAPIError.unauthorized
        } catch {
            guard sessionGeneration == expectedGen else { return .pending }
            if let gateStatus = Self.accountGateStatus(for: error),
               gateStatus == .disabled || gateStatus == .rejected {
                let preservedEmail = currentUser?.email ?? blockedAccountEmail ?? cachedUserEmail(for: effectiveUserID)
                await routeToBlockedAccountGate(gateStatus, preservedEmail: preservedEmail)
                return gateStatus
            }
            throw error
        }

        guard sessionGeneration == expectedGen else { return me.user.status }
        applyVerifiedUser(me.user, supportsVision: me.activeModelSupportsVision)
        isOfflineSession = false
        return me.user.status
    }

    /// Handles a terminal authentication failure reported asynchronously by background services
    /// (such as `ClientToolsCoordinator` when refresh returns HTTP 401 or HTTP 403 account gate).
    public func handleTerminalAuthFailure(error: FairyAPIError) async {
        if let gateStatus = Self.accountGateStatus(for: error) {
            let preservedEmail = currentUser?.email ?? blockedAccountEmail ?? cachedUserEmail(for: effectiveUserID)
            await routeToBlockedAccountGate(gateStatus, preservedEmail: preservedEmail)
            notifySessionStateChanged()
            return
        }

        switch error {
        case .unauthorized, .missingCredentials:
            guard isAuthenticated || currentUser != nil || blockedAccountGateStatus != nil else { return }
            await performLocalCleanupOnAuthFailure()
            notifySessionStateChanged()
        case .httpError(let statusCode, _) where statusCode == 401:
            guard isAuthenticated || currentUser != nil || blockedAccountGateStatus != nil else { return }
            await performLocalCleanupOnAuthFailure()
            notifySessionStateChanged()
        default:
            break
        }
    }

    /// Signs out of the current device (or all devices), clearing credentials, in-memory session state,
    /// static avatar cache, URL cache, and `~/Library/Caches/com.eloxt.fairy/connector_icons/`.
    public func logout(allDevices: Bool = false) async {
        let userIDToClear: String?
        if let id = effectiveUserID {
            userIDToClear = id
        } else {
            userIDToClear = (try? await authActor.currentCredentials())?.userID
        }
        if let client = apiClient {
            if allDevices {
                _ = try? await client.logoutAll(pushToken: nil)
            } else {
                _ = try? await client.logout(pushToken: nil)
            }
        } else {
            await authActor.clearCredentials()
        }
        await performFullLocalTeardown(userID: userIDToClear)
    }

    // MARK: - Internal Helpers

    private func ensureAPIClient() throws -> FairyAPIClient {
        if let existing = apiClient {
            return existing
        }
        let created = try buildAPIClient()
        apiClient = created
        return created
    }

    private func buildAPIClient() throws -> FairyAPIClient {
        let languageStore = languageCoordinator.store
        return try FairyAPIClient(
            baseURLString: serverURLString,
            transport: transport,
            authActor: authActor,
            languageProvider: { languageStore.resolvedAPILocale },
            clientPlatform: .macos
        )
    }

    private func applyVerifiedUser(_ user: UserDTO, supportsVision: Bool) {
        blockedAccountGateStatus = nil
        blockedAccountEmail = nil
        currentUser = user
        authenticatedUserID = user.id
        activeModelSupportsVision = supportsVision
        isAuthenticated = true
        persistCachedUser(user)
        notifySessionStateChanged()
    }

    private func routeToBlockedAccountGate(_ gateStatus: UserStatus, preservedEmail: String?) async {
        let uid = effectiveUserID
        await authActor.clearCredentials()
        await performFullLocalTeardown(userID: uid)
        blockedAccountEmail = preservedEmail
        blockedAccountGateStatus = gateStatus
    }

    private func performLocalCleanupOnAuthFailure() async {
        let existingCreds = try? await authActor.currentCredentials()
        let uid = effectiveUserID ?? existingCreds?.userID
        if existingCreds != nil {
            await authActor.clearCredentials()
        }
        await performFullLocalTeardown(userID: uid)
    }

    private func performFullLocalTeardown(userID: String?) async {
        sessionGeneration &+= 1
        isAuthenticated = false
        isOfflineSession = false
        currentUser = nil
        authenticatedUserID = nil
        blockedAccountGateStatus = nil
        blockedAccountEmail = nil
        activeModelSupportsVision = false

        await notifyWillTeardownObservers()

        defaults.removeObject(forKey: cachedUserDefaultsKey)
        if let userID, !userID.isEmpty {
            defaults.removeObject(forKey: Self.cachedUserEmailKey(forUserID: userID))
        }

        BotAvatarMacStaticCache.shared.clearAll()
        FairyMacMarkdownCache.shared.clearAll()
        await MarkdownPrecomputeActor.shared.clearCache()
        userAvatarStore.clear()
        URLCache.shared.removeAllCachedResponses()
        await purgeConnectorIconsCache()
    }

    private func purgeConnectorIconsCache() async {
        connectorIconCache.clearAll()
        await connectorIconCache.waitForPendingDiskOperations()
        if connectorIconsCacheDirectory == Self.defaultConnectorIconsCacheDirectory() {
            ConnectorIconDiskCache.shared.clearAll()
            await ConnectorIconDiskCache.shared.waitForPendingDiskOperations()
        }
    }

    private var cachedUserDefaultsKey: String {
        "\(Self.cachedUserDefaultsKeyPrefix)\(KeychainTokenStore.accountKey(forServerURL: serverURLString))"
    }

    private func persistCachedUser(_ user: UserDTO) {
        if let data = try? FairyJSON.encoder.encode(user) {
            defaults.set(data, forKey: cachedUserDefaultsKey)
        }
        let trimmedEmail = user.email.trimmingCharacters(in: .whitespacesAndNewlines)
        if !user.id.isEmpty && !trimmedEmail.isEmpty {
            defaults.set(trimmedEmail, forKey: Self.cachedUserEmailKey(forUserID: user.id))
        }
    }

    private func loadCachedUser(matchingUserID expectedUserID: String) -> UserDTO? {
        guard let data = defaults.data(forKey: cachedUserDefaultsKey),
              let decoded = try? FairyJSON.decoder.decode(UserDTO.self, from: data) else {
            return nil
        }
        if !expectedUserID.isEmpty && decoded.id != expectedUserID {
            return nil
        }
        return decoded
    }

    private static func cachedUserEmailKey(forUserID userID: String) -> String {
        "\(cachedUserEmailKeyPrefix)\(userID)"
    }

    private func cachedUserEmail(for userID: String?) -> String? {
        guard let userID, !userID.isEmpty else { return nil }
        return defaults.string(forKey: Self.cachedUserEmailKey(forUserID: userID))
    }

    private static func accountGateStatus(for error: Error) -> UserStatus? {
        guard let apiError = error as? FairyAPIError,
              let code = apiError.apiErrorCode else {
            return nil
        }
        switch code {
        case .accountPending: return .pending
        case .accountDisabled: return .disabled
        case .accountRejected: return .rejected
        default: return nil
        }
    }
}
