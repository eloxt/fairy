import FairyCore
import Foundation
import Observation
import os

// MARK: - Daemon Timing Configuration

/// Timing parameters forwarded to `ClientToolsDaemonConfig`.
/// Defaults match production Go server presence & heartbeat expectations; tests can override
/// to exercise reconnect/timeout behavior deterministically without wall-clock sleeps.
public struct ClientToolsCoordinatorDaemonTiming: Sendable, Equatable {
    public let heartbeatInterval: TimeInterval
    public let pingTimeout: TimeInterval
    public let initialBackoff: TimeInterval
    public let maxBackoff: TimeInterval
    public let maxConsecutiveUnauthorizedRefreshes: Int

    public init(
        heartbeatInterval: TimeInterval = ClientToolsProtocolConstants.defaultHeartbeatIntervalSeconds,
        pingTimeout: TimeInterval = ClientToolsProtocolConstants.defaultPingTimeoutSeconds,
        initialBackoff: TimeInterval = 1.0,
        maxBackoff: TimeInterval = 30.0,
        maxConsecutiveUnauthorizedRefreshes: Int = 5
    ) {
        self.heartbeatInterval = heartbeatInterval
        self.pingTimeout = pingTimeout
        self.initialBackoff = initialBackoff
        self.maxBackoff = maxBackoff
        self.maxConsecutiveUnauthorizedRefreshes = maxConsecutiveUnauthorizedRefreshes
    }
}

// MARK: - Session Token Provider (Single-Flight 401 Refresh Bridge)

/// Bridges `ClientToolsDaemon` WebSocket authentication directly to `FairyCore.AuthTokenActor`,
/// tracking the last issued access token so HTTP 401 triggers single-flight rotation via
/// `refreshAfterUnauthorized(failedAccessToken:)`, and reporting terminal auth revocation
/// (401 / missing credentials / 403 account gate) once to stop endless reconnect loops.
public final class SessionClientToolsTokenProvider: ClientToolsTokenProvider, @unchecked Sendable {
    private let authActor: AuthTokenActor
    private let onTerminalAuthFailure: (@Sendable (FairyAPIError) -> Void)?
    private let lastIssuedToken = OSAllocatedUnfairLock<String?>(initialState: nil)
    private let didReportTerminalFailure = OSAllocatedUnfairLock<Bool>(initialState: false)

    public init(
        authActor: AuthTokenActor,
        onTerminalAuthFailure: (@Sendable (FairyAPIError) -> Void)? = nil
    ) {
        self.authActor = authActor
        self.onTerminalAuthFailure = onTerminalAuthFailure
    }

    public func currentAccessToken() async throws -> String {
        do {
            let token = try await authActor.validAccessToken()
            lastIssuedToken.withLock { $0 = token }
            return token
        } catch {
            reportIfTerminalAuthFailure(error)
            throw error
        }
    }

    public func refreshAccessToken() async throws -> String {
        let failedToken = lastIssuedToken.withLock { $0 } ?? ""
        do {
            let refreshed = try await authActor.refreshAfterUnauthorized(failedAccessToken: failedToken)
            lastIssuedToken.withLock { $0 = refreshed }
            return refreshed
        } catch {
            reportIfTerminalAuthFailure(error)
            throw error
        }
    }

    public static func terminalAuthFailure(for error: Error) -> FairyAPIError? {
        guard let apiError = error as? FairyAPIError else {
            return nil
        }
        switch apiError {
        case .unauthorized, .missingCredentials:
            return apiError
        case .httpError(let statusCode, let apiErr):
            if statusCode == 401 {
                return apiError
            }
            if statusCode == 403,
               let code = apiErr?.code,
               code == .accountDisabled || code == .accountRejected || code == .accountPending
            {
                return apiError
            }
            return nil
        case .transportError, .decodingError, .invalidServerURL, .invalidPathParameter, .invalidMultipartFile:
            return nil
        }
    }

    private func reportIfTerminalAuthFailure(_ error: Error) {
        guard let terminalError = Self.terminalAuthFailure(for: error),
              let callback = onTerminalAuthFailure
        else {
            return
        }
        let shouldFire = didReportTerminalFailure.withLock { reported -> Bool in
            if reported { return false }
            reported = true
            return true
        }
        if shouldFire {
            callback(terminalError)
        }
    }
}

// MARK: - No-Op Test WebSocket Factory

/// Inert `ClientToolsWebSocketFactory` used by `AppDelegate` when instantiated inside the XCTest
/// host without an explicit test coordinator, ensuring unit tests never open external sockets.
public final class NoOpTestClientToolsWebSocketFactory: ClientToolsWebSocketFactory, @unchecked Sendable {
    public init() {}

    public func connect(
        request: URLRequest,
        maximumMessageSize: Int
    ) async throws -> any ClientToolsWebSocketConnection {
        throw CancellationError()
    }
}

// MARK: - ClientToolsCoordinator

/// `@MainActor @Observable` coordinator wiring `ClientToolsDaemon`, `ToolDispatcher`,
/// `CapabilitiesBuilder`, and `ShellToolManager` into FairyMac's full application lifecycle:
/// - Persists a validated, stable `client_instance_id` (adopting `LegacyMyGoMigrator` first).
/// - Starts asynchronously when `AppSessionController` enters `.main` (`.active` user), isolating
///   `LocalPermissionsStore` strictly by `user_id`.
/// - Pushes live zero-privacy `capabilities_update` frames whenever `LocalPermissionsStore` changes.
/// - Stops idempotently and kills all active shell process groups (`0` orphan processes) on
///   logout, account switch, auth revocation, or `AppDelegate.applicationWillTerminate`.
@MainActor
@Observable
public final class ClientToolsCoordinator {
    /// Canonical `UserDefaults` key for the stable client instance identifier.
    /// Synchronized bidirectionally with `LegacyMyGoMigrator.clientInstanceIDDefaultsKey`
    /// so migrated MyGo IDs are preserved verbatim and shared across QuickChat and main chat.
    public static let clientInstanceIDDefaultsKey = "client_instance_id"

    public let session: AppSessionController
    public let permissionsStore: LocalPermissionsStore
    public let browserRuntimeManager: BrowserRuntimeManager
    public let mv3RelayController: MV3ExtensionRelayController
    public let mv3RelayBackend: MV3RelayBackend
    public let handoffBarController: BrowserHandoffBarController

    public private(set) var clientInstanceID: String
    public private(set) var isRunning: Bool = false
    public private(set) var isConnected: Bool = false
    public private(set) var activeUserID: String?
    public private(set) var activeServerURL: String?
    public private(set) var latestCapabilities: ClientCapabilitiesDTO
    public private(set) var lastHelloAck: WSHelloAckPayload?
    public private(set) var activeToolDispatcher: ToolDispatcher?
    public private(set) var activeDaemon: ClientToolsDaemon?

    private let defaults: UserDefaults
    private let wsFactory: any ClientToolsWebSocketFactory
    private let screenCapturer: any ClientToolsScreenCapturer
    private let clipboard: any ClientToolsClipboardProvider
    private let workspaceOpener: any ClientToolsWorkspaceOpener
    private let shellConfig: ShellToolManagerConfig
    private let installSystemWakeHooks: Bool
    private let daemonTiming: ClientToolsCoordinatorDaemonTiming
    private let deviceNameOverride: String?
    private let appVersionOverride: String?
    private let autoManageSessionLifecycle: Bool

    private let policyLock: OSAllocatedUnfairLock<LocalToolsRuntimePolicy>
    private let instanceIDLock: OSAllocatedUnfairLock<String>
    private let browserStatusLock: OSAllocatedUnfairLock<BrowserRuntimeStatusSnapshot>

    private var permissionsObserverID: UUID?
    private var browserStatusObserverID: UUID?
    private var mv3RelayStateObserverID: UUID?
    private var sessionStateObserverID: UUID?
    private var sessionTeardownObserverID: UUID?
    private var lifecycleGeneration: UInt64 = 0
    private var inFlightLifecycleTask: Task<Void, Never>?
    private var retiringDispatchers: [ObjectIdentifier: ToolDispatcher] = [:]
    private var lastAppliedAllowShellExec: Bool
    private var lastAppliedAllowBrowserAutomation: Bool
    private var lastAppliedBrowserControlMode: BrowserControlMode
    private var lastAppliedAuthorizedDirs: Set<String>
    private var capabilitiesPushRevision: UInt64 = 0
    private var capabilitiesPushTask: Task<Void, Never>?
    private var activeHandoffBarID: String?
    private var isHumanTakeoverPaused: Bool = false
    private var isBrowserToolActive: Bool = false
    private var pendingEpochBump: WSBrowserSessionEventPayload?

    public init(
        session: AppSessionController,
        permissionsStore: LocalPermissionsStore? = nil,
        browserRuntimeManager: BrowserRuntimeManager? = nil,
        mv3RelayController: MV3ExtensionRelayController? = nil,
        defaults: UserDefaults = .standard,
        permissionProbe: any SystemPermissionProbing = MacSystemPermissionProbe(),
        wsFactory: any ClientToolsWebSocketFactory = URLSessionClientToolsWebSocketFactory(),
        screenCapturer: any ClientToolsScreenCapturer = NativeClientToolsScreenCapturer(),
        clipboard: any ClientToolsClipboardProvider = NativePasteboardClipboardProvider(),
        workspaceOpener: any ClientToolsWorkspaceOpener = NativeWorkspaceResourceOpener(),
        shellConfig: ShellToolManagerConfig = ShellToolManagerConfig(),
        installSystemWakeHooks: Bool = true,
        daemonTiming: ClientToolsCoordinatorDaemonTiming = ClientToolsCoordinatorDaemonTiming(),
        deviceNameOverride: String? = nil,
        appVersionOverride: String? = nil,
        autoManageSessionLifecycle: Bool = true
    ) {
        self.session = session
        self.defaults = defaults
        self.wsFactory = wsFactory
        self.screenCapturer = screenCapturer
        self.clipboard = clipboard
        self.workspaceOpener = workspaceOpener
        self.shellConfig = shellConfig
        self.installSystemWakeHooks = installSystemWakeHooks
        self.daemonTiming = daemonTiming
        self.deviceNameOverride = deviceNameOverride
        self.appVersionOverride = appVersionOverride
        self.autoManageSessionLifecycle = autoManageSessionLifecycle

        let resolvedBrowserRuntime = browserRuntimeManager ?? BrowserRuntimeManager()
        self.browserRuntimeManager = resolvedBrowserRuntime
        let resolvedMV3Relay = mv3RelayController ?? MV3ExtensionRelayController()
        self.mv3RelayController = resolvedMV3Relay
        self.mv3RelayBackend = MV3RelayBackend(transport: resolvedMV3Relay.relayServer)
        self.handoffBarController = BrowserHandoffBarController(l10n: session.languageCoordinator)

        let resolvedPermissions = permissionsStore ?? LocalPermissionsStore(
            userID: session.effectiveUserID ?? "default",
            defaults: defaults,
            probe: permissionProbe
        )
        let initialBrowserStatus = resolvedBrowserRuntime.status
        resolvedPermissions.applyInitialBrowserDefaultIfUnset(
            systemBrowserDetected: initialBrowserStatus.mode == BrowserModeID.systemChromium
        )
        self.permissionsStore = resolvedPermissions

        resolvedBrowserRuntime.setConfigFetcher { [weak session] in
            guard let session else {
                throw FairyAPIError.missingCredentials
            }
            let client = try await MainActor.run { try session.activeAPIClient() }
            return try await client.fetchBrowserRuntimeConfig()
        }

        // Read-only lookup during init so LegacyMyGoMigrator can populate defaults first on cold start.
        let resolvedID = Self.existingValidClientInstanceID(defaults: defaults) ?? ""
        self.clientInstanceID = resolvedID
        self.instanceIDLock = OSAllocatedUnfairLock(initialState: resolvedID)
        self.browserStatusLock = OSAllocatedUnfairLock(initialState: initialBrowserStatus)

        let initialPolicy = LocalToolsRuntimePolicy(
            permissionsConfig: resolvedPermissions.config,
            browserStatus: initialBrowserStatus,
            isExtensionConnected: resolvedMV3Relay.isConnected
        ).normalizedWithoutEscalation()
        self.lastAppliedAllowShellExec = initialPolicy.allowShellExec
        self.lastAppliedAllowBrowserAutomation = initialPolicy.allowBrowserAutomation
        self.lastAppliedBrowserControlMode = resolvedPermissions.config.browserControlMode
        self.lastAppliedAuthorizedDirs = Self.authorizedDirKeySet(for: initialPolicy)
        self.policyLock = OSAllocatedUnfairLock(initialState: initialPolicy)
        self.latestCapabilities = CapabilitiesBuilder.build(
            instanceID: resolvedID,
            deviceName: deviceNameOverride,
            appVersion: appVersionOverride,
            policy: initialPolicy
        )

        self.permissionsObserverID = resolvedPermissions.addConfigObserver { [weak self] nextConfig in
            self?.handlePermissionsConfigChanged(nextConfig)
        }
        self.browserStatusObserverID = resolvedBrowserRuntime.addStatusObserver { [weak self] nextStatus in
            self?.handleBrowserRuntimeStatusChanged(nextStatus)
        }
        self.mv3RelayStateObserverID = resolvedMV3Relay.addStateObserver { [weak self] _ in
            self?.handleMV3RelayStateChanged()
        }
        let relayBackend = self.mv3RelayBackend
        resolvedMV3Relay.onHumanTakeover = { [weak self] reason, tabID in
            Task { @MainActor [weak self] in
                if reason == "tab_group_removed" {
                    await relayBackend.handleTabGroupRemoved()
                } else if (reason == "tab_moved_out_of_group" || reason == "tab_detached"), !tabID.isEmpty {
                    await relayBackend.handleTabClosed(tabID: tabID)
                }
                await self?.triggerHumanBrowserTakeOver()
            }
        }
        resolvedMV3Relay.onTabClosed = { tabID in
            Task {
                await relayBackend.handleTabClosed(tabID: tabID)
            }
        }
        resolvedBrowserRuntime.onBeforeStopBrowser = { [weak self] in
            await self?.stopRunningBrowserSession()
        }
        wireHandoffBarCallbacks()

        if autoManageSessionLifecycle {
            self.sessionStateObserverID = session.addSessionStateObserver { [weak self] in
                self?.reconcileWithSession()
            }
            self.sessionTeardownObserverID = session.addWillTeardownObserver { [weak self] in
                await self?.stop()
            }
        }
    }

    // MARK: - Stable client_instance_id Resolution

    /// Read-only lookup for an already-persisted valid `client_instance_id` without mutating `defaults`.
    public static func existingValidClientInstanceID(defaults: UserDefaults = .standard) -> String? {
        if let legacy = defaults.string(forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey)?
            .trimmingCharacters(in: .whitespacesAndNewlines),
           CapabilitiesBuilder.validateInstanceID(legacy)
        {
            return legacy
        }
        if let direct = defaults.string(forKey: Self.clientInstanceIDDefaultsKey)?
            .trimmingCharacters(in: .whitespacesAndNewlines),
           CapabilitiesBuilder.validateInstanceID(direct)
        {
            return direct
        }
        return nil
    }

    /// Resolves a stable, server-valid `client_instance_id` matching `^[A-Za-z0-9._:-]{1,128}$`.
    /// Priority:
    /// 1. Migrated ID stored under `LegacyMyGoMigrator.clientInstanceIDDefaultsKey` (if valid).
    /// 2. Persisted ID stored under `client_instance_id` (if valid).
    /// 3. Freshly generated `"macos-<uuid-lower>"`, persisted to both keys.
    @discardableResult
    public static func resolveOrCreateClientInstanceID(defaults: UserDefaults = .standard) -> String {
        if let migrated = defaults.string(forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey)?
            .trimmingCharacters(in: .whitespacesAndNewlines),
           CapabilitiesBuilder.validateInstanceID(migrated)
        {
            if defaults.string(forKey: Self.clientInstanceIDDefaultsKey) != migrated {
                defaults.set(migrated, forKey: Self.clientInstanceIDDefaultsKey)
            }
            return migrated
        }

        if let stored = defaults.string(forKey: Self.clientInstanceIDDefaultsKey)?
            .trimmingCharacters(in: .whitespacesAndNewlines),
           CapabilitiesBuilder.validateInstanceID(stored)
        {
            if defaults.string(forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey) != stored {
                defaults.set(stored, forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey)
            }
            return stored
        }

        let generated = "macos-\(UUID().uuidString.lowercased())"
        defaults.set(generated, forKey: Self.clientInstanceIDDefaultsKey)
        defaults.set(generated, forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey)
        return generated
    }

    /// Re-reads `client_instance_id` after `LegacyMyGoMigrator` runs on cold start.
    /// If the resolved ID changed while running, restarts the daemon with the migrated ID.
    @discardableResult
    public func reloadClientInstanceID() -> String {
        let resolved = Self.resolveOrCreateClientInstanceID(defaults: defaults)
        guard resolved != clientInstanceID else { return resolved }
        clientInstanceID = resolved
        instanceIDLock.withLock { $0 = resolved }
        let policy = policyLock.withLock { $0 }
        latestCapabilities = buildCapabilities(instanceID: resolved, policy: policy)
        if isRunning {
            Task { @MainActor [weak self] in
                await self?.restartForCurrentSession()
            }
        }
        return resolved
    }

    // MARK: - Session Lifecycle Integration

    /// Synchronizes coordinator state with `session.rootRoute`, `session.effectiveUserID`,
    /// and `session.serverURLString` asynchronously without blocking `@MainActor` UI startup.
    public func reconcileWithSession() {
        guard session.rootRoute == .main,
              let userID = normalizedUserID(session.effectiveUserID)
        else {
            if isRunning || activeDaemon != nil || activeToolDispatcher != nil {
                scheduleStop()
            }
            return
        }

        let targetURL = session.serverURLString
        if isRunning,
           activeUserID == userID,
           activeServerURL == targetURL
        {
            permissionsStore.switchUser(userID: userID)
            return
        }

        _ = scheduleStart(userID: userID, serverURL: targetURL)
    }

    /// Starts (or switches user/server for) the local tools daemon when `session.rootRoute == .main`.
    /// Awaits creation and `daemon.start()` (the WebSocket connection loop itself runs in background).
    public func startIfAuthenticated() async {
        guard session.rootRoute == .main,
              let userID = normalizedUserID(session.effectiveUserID)
        else {
            await stop()
            return
        }

        let targetURL = session.serverURLString
        if isRunning,
           activeUserID == userID,
           activeServerURL == targetURL,
           activeDaemon != nil
        {
            permissionsStore.switchUser(userID: userID)
            await inFlightLifecycleTask?.value
            return
        }

        let task = scheduleStart(userID: userID, serverURL: targetURL)
        await task.value
    }

    /// Idempotently and reentrantly stops the active `ClientToolsDaemon`, closes its WebSocket,
    /// cancels foreground tool calls, and kills all background/foreground shell process groups.
    public func stop() async {
        let task = scheduleStop()
        await task.value
    }

    /// Synchronous teardown strictly for `NSApplicationDelegate.applicationWillTerminate(_:)`.
    /// Immediately kills all active shell process groups (`SIGTERM` -> grace -> `SIGKILL`) before
    /// returning so zero orphan processes can survive app exit, and closes the WebSocket daemon.
    public func stopForTermination() {
        lifecycleGeneration &+= 1
        capabilitiesPushTask?.cancel()
        capabilitiesPushTask = nil
        let previousTask = inFlightLifecycleTask
        let daemon = activeDaemon
        let currentDispatcher = activeToolDispatcher

        var dispatchersByID = retiringDispatchers
        if let currentDispatcher {
            dispatchersByID[ObjectIdentifier(currentDispatcher)] = currentDispatcher
        }
        let allDispatchers = Array(dispatchersByID.values)

        activeDaemon = nil
        activeToolDispatcher = nil
        retiringDispatchers.removeAll()
        activeUserID = nil
        activeServerURL = nil
        isRunning = false
        isConnected = false
        lastHelloAck = nil
        activeHandoffBarID = nil
        isHumanTakeoverPaused = false
        isBrowserToolActive = false
        pendingEpochBump = nil
        handoffBarController.hide()
        mv3RelayController.stopRelaySynchronously()

        for dispatcher in allDispatchers {
            dispatcher.terminateAllProcessGroupsSynchronously(gracePeriod: 0.2)
        }

        let task = Task { @MainActor in
            await previousTask?.value
            await daemon?.stop()
            for dispatcher in allDispatchers {
                await dispatcher.shutdown()
            }
        }
        inFlightLifecycleTask = task
    }

    /// Awaits any in-flight start/stop lifecycle transition (useful for deterministic test syncing).
    public func waitForPendingLifecycleTransitions() async {
        await inFlightLifecycleTask?.value
    }

    /// Wakes a sleeping reconnect backoff immediately (e.g., on foreground or network recovery).
    public func kickReconnect() {
        guard let daemon = activeDaemon else { return }
        Task {
            await daemon.kickReconnect()
        }
    }

    /// Detaches registered observers from `LocalPermissionsStore` and `AppSessionController`.
    public func detachObservers() {
        if let id = permissionsObserverID {
            permissionsStore.removeConfigObserver(id: id)
            permissionsObserverID = nil
        }
        if let id = browserStatusObserverID {
            browserRuntimeManager.removeStatusObserver(id: id)
            browserStatusObserverID = nil
        }
        if let id = mv3RelayStateObserverID {
            mv3RelayController.removeStateObserver(id: id)
            mv3RelayStateObserverID = nil
        }
        mv3RelayController.onHumanTakeover = nil
        mv3RelayController.onTabClosed = nil
        if let id = sessionStateObserverID {
            session.removeSessionStateObserver(id: id)
            sessionStateObserverID = nil
        }
        if let id = sessionTeardownObserverID {
            session.removeWillTeardownObserver(id: id)
            sessionTeardownObserverID = nil
        }
    }

    // MARK: - Browser Takeover Bar & Session Events

    private func wireHandoffBarCallbacks() {
        handoffBarController.onTakeOver = { [weak self] in
            Task { @MainActor [weak self] in
                await self?.triggerHumanBrowserTakeOver()
            }
        }
        handoffBarController.onResume = { [weak self] handoffID in
            Task { @MainActor [weak self] in
                guard let self else { return }
                self.activeHandoffBarID = nil
                self.isHumanTakeoverPaused = false
                await self.emitBrowserSessionEvent(handoffID: handoffID, action: .humanResumed)
                self.handoffBarController.hide()
            }
        }
        handoffBarController.onCancel = { [weak self] handoffID in
            Task { @MainActor [weak self] in
                guard let self else { return }
                self.activeHandoffBarID = nil
                self.isHumanTakeoverPaused = false
                await self.emitBrowserSessionEvent(handoffID: handoffID, action: .humanCancelled)
                self.handoffBarController.hide()
            }
        }
    }

    public func triggerHumanBrowserTakeOver() async {
        guard let dispatcher = activeToolDispatcher else { return }
        isHumanTakeoverPaused = true
        await dispatcher.cancelBrowserCalls()
        guard let state = await dispatcher.bumpBrowserSessionEpoch() else { return }

        let event = WSBrowserSessionEventPayload(
            handoffID: activeHandoffBarID,
            sessionEpoch: state.sessionEpoch,
            action: .epochBumped,
            currentURL: state.url,
            tabID: state.tabID
        )
        if activeHandoffBarID == nil {
            handoffBarController.hide()
        }
        if let daemon = activeDaemon {
            let sent = await daemon.sendBrowserSessionEvent(event)
            if !sent {
                pendingEpochBump = event
            } else {
                pendingEpochBump = nil
            }
        } else {
            pendingEpochBump = event
        }
    }

    public func emitBrowserSessionEvent(handoffID: String?, action: BrowserSessionEventAction) async {
        let state = await activeToolDispatcher?.currentBrowserSessionState()
        guard let daemon = activeDaemon else { return }
        _ = await daemon.sendBrowserSessionEvent(WSBrowserSessionEventPayload(
            handoffID: handoffID,
            sessionEpoch: state?.sessionEpoch ?? 1,
            action: action,
            currentURL: state?.url,
            tabID: state?.tabID
        ))
    }

    public func presentBrowserHandoffBar(handoff: BrowserHandoffDTO) {
        if handoff.status == .waitingHuman {
            activeHandoffBarID = handoff.id
            let host = handoff.urlAtPause.flatMap { URL(string: $0)?.host }
            handoffBarController.show(mode: .waitingHuman(
                handoffID: handoff.id,
                kind: handoff.kind,
                siteHost: host
            ))
        } else {
            dismissBrowserHandoffBarIfNeeded(handoffID: handoff.id)
        }
    }

    public func dismissBrowserHandoffBarIfNeeded(handoffID: String? = nil) {
        if let handoffID, let active = activeHandoffBarID, active != handoffID {
            return
        }
        activeHandoffBarID = nil
        isHumanTakeoverPaused = false
        if !isBrowserToolActive {
            handoffBarController.hide()
        }
    }

    public func activateControlledBrowserWindow() {
        guard let dispatcher = activeToolDispatcher else { return }
        Task {
            await dispatcher.activateBrowserWindow()
        }
    }

    public func stopRunningBrowserSession() async {
        activeHandoffBarID = nil
        isHumanTakeoverPaused = false
        isBrowserToolActive = false
        handoffBarController.hide()
        await activeToolDispatcher?.shutdownBrowserSession()
    }

    private func handleBrowserToolActivityChanged(_ active: Bool) {
        isBrowserToolActive = active
        if active {
            isHumanTakeoverPaused = false
            guard activeHandoffBarID == nil else { return }
            let dispatcher = activeToolDispatcher
            Task { @MainActor [weak self] in
                guard let self, self.isBrowserToolActive, self.activeHandoffBarID == nil, !self.isHumanTakeoverPaused else {
                    return
                }
                let state = await dispatcher?.currentBrowserSessionState()
                let host = state.flatMap { URL(string: $0.url)?.host }
                self.handoffBarController.show(mode: .controlling(siteHost: host))
            }
        } else {
            if activeHandoffBarID == nil {
                handoffBarController.hide()
            }
        }
    }

    private func flushPendingEpochBumpIfNeeded() async {
        guard let pending = pendingEpochBump, let daemon = activeDaemon else { return }
        let sent = await daemon.sendBrowserSessionEvent(pending)
        if sent {
            pendingEpochBump = nil
        }
    }

    internal var hasPendingEpochBumpForTesting: Bool {
        pendingEpochBump != nil
    }

    // MARK: - Live Capabilities Synchronization

    private func handleBrowserRuntimeStatusChanged(_ nextStatus: BrowserRuntimeStatusSnapshot) {
        browserStatusLock.withLock { $0 = nextStatus }
        handlePermissionsConfigChanged(permissionsStore.config)
    }

    private func handlePermissionsConfigChanged(_ nextConfig: LocalToolsPermissionsConfig) {
        reconcileMV3RelayLifecycle(for: nextConfig)

        let browserStatus = browserStatusLock.withLock { $0 }
        let policy = LocalToolsRuntimePolicy(
            permissionsConfig: nextConfig,
            browserStatus: browserStatus,
            isExtensionConnected: mv3RelayController.isConnected
        ).normalizedWithoutEscalation()
        policyLock.withLock { $0 = policy }

        let nextAuthorizedDirs = Self.authorizedDirKeySet(for: policy)
        let shellRevoked = lastAppliedAllowShellExec && !policy.allowShellExec
        let browserRevoked = lastAppliedAllowBrowserAutomation && !policy.allowBrowserAutomation
        let browserModeChanged = lastAppliedBrowserControlMode != nextConfig.browserControlMode
        let dirsBecameEmpty = !lastAppliedAuthorizedDirs.isEmpty && nextAuthorizedDirs.isEmpty
        let removedAnyAuthorizedDir = !lastAppliedAuthorizedDirs.subtracting(nextAuthorizedDirs).isEmpty

        lastAppliedAllowShellExec = policy.allowShellExec
        lastAppliedAllowBrowserAutomation = policy.allowBrowserAutomation
        lastAppliedBrowserControlMode = nextConfig.browserControlMode
        lastAppliedAuthorizedDirs = nextAuthorizedDirs

        if (shellRevoked || dirsBecameEmpty || removedAnyAuthorizedDir),
           let dispatcher = activeToolDispatcher
        {
            Task {
                await dispatcher.shutdownShellSessions()
            }
        }

        if browserRevoked || browserModeChanged {
            Task { @MainActor [weak self] in
                await self?.stopRunningBrowserSession()
            }
        }

        let instID = instanceIDLock.withLock { $0 }
        let manifest = buildCapabilities(instanceID: instID, policy: policy)
        latestCapabilities = manifest

        capabilitiesPushRevision &+= 1
        scheduleCoalescedCapabilitiesPush()
    }

    private func handleMV3RelayStateChanged() {
        let nextConfig = permissionsStore.config
        let browserStatus = browserStatusLock.withLock { $0 }
        let policy = LocalToolsRuntimePolicy(
            permissionsConfig: nextConfig,
            browserStatus: browserStatus,
            isExtensionConnected: mv3RelayController.isConnected
        ).normalizedWithoutEscalation()
        policyLock.withLock { $0 = policy }

        let browserRevoked = lastAppliedAllowBrowserAutomation && !policy.allowBrowserAutomation
        lastAppliedAllowBrowserAutomation = policy.allowBrowserAutomation

        if browserRevoked {
            Task { @MainActor [weak self] in
                await self?.stopRunningBrowserSession()
            }
        }

        let instID = instanceIDLock.withLock { $0 }
        let manifest = buildCapabilities(instanceID: instID, policy: policy)
        latestCapabilities = manifest

        capabilitiesPushRevision &+= 1
        scheduleCoalescedCapabilitiesPush()
    }

    private func reconcileMV3RelayLifecycle(for config: LocalToolsPermissionsConfig) {
        if config.allowBrowserAutomation && config.browserControlMode == .dailyBrowserExtension {
            mv3RelayController.ensureRelayRunning()
        } else {
            mv3RelayController.stopRelay()
        }
    }

    private func scheduleCoalescedCapabilitiesPush() {
        guard capabilitiesPushTask == nil, activeDaemon != nil else { return }
        let gen = lifecycleGeneration
        capabilitiesPushTask = Task { @MainActor [weak self] in
            var pushedRevision: UInt64 = 0
            while let self, !Task.isCancelled, self.lifecycleGeneration == gen {
                let targetRevision = self.capabilitiesPushRevision
                guard targetRevision != pushedRevision else { break }
                guard let daemon = self.activeDaemon else { break }
                let manifest = self.latestCapabilities
                pushedRevision = targetRevision
                _ = await daemon.updateCapabilities(manifest)
            }
            if let self, self.lifecycleGeneration == gen {
                self.capabilitiesPushTask = nil
            }
        }
    }

    private static func authorizedDirKeySet(for policy: LocalToolsRuntimePolicy) -> Set<String> {
        Set(policy.resolvedAuthorizedDirs.map { dir in
            let normalizedPath = URL(fileURLWithPath: dir.path).standardizedFileURL.path
            return "\(dir.alias)|\(normalizedPath)"
        })
    }

    private func trackRetiringDispatcher(_ dispatcher: ToolDispatcher?) {
        guard let dispatcher else { return }
        retiringDispatchers[ObjectIdentifier(dispatcher)] = dispatcher
    }

    private func finishRetiringDispatcher(_ dispatcher: ToolDispatcher?) {
        guard let dispatcher else { return }
        retiringDispatchers.removeValue(forKey: ObjectIdentifier(dispatcher))
    }

    private func buildCapabilities(
        instanceID: String,
        policy: LocalToolsRuntimePolicy
    ) -> ClientCapabilitiesDTO {
        CapabilitiesBuilder.build(
            instanceID: instanceID,
            deviceName: deviceNameOverride,
            appVersion: appVersionOverride,
            policy: policy
        )
    }

    // MARK: - Internal Serialized Lifecycle Transitions

    private func restartForCurrentSession() async {
        await stop()
        await startIfAuthenticated()
    }

    @discardableResult
    private func scheduleStart(userID: String, serverURL: String) -> Task<Void, Never> {
        lifecycleGeneration &+= 1
        let gen = lifecycleGeneration

        capabilitiesPushTask?.cancel()
        capabilitiesPushTask = nil

        let previousTask = inFlightLifecycleTask
        let previousDaemon = activeDaemon
        let previousDispatcher = activeToolDispatcher
        trackRetiringDispatcher(previousDispatcher)

        activeDaemon = nil
        activeToolDispatcher = nil
        activeUserID = userID
        activeServerURL = serverURL
        isRunning = true
        isConnected = false
        lastHelloAck = nil

        let task = Task { @MainActor [weak self] in
            await previousTask?.value
            await previousDaemon?.stop()
            await previousDispatcher?.shutdown()
            self?.finishRetiringDispatcher(previousDispatcher)

            guard let self, self.lifecycleGeneration == gen, !Task.isCancelled else {
                return
            }
            guard self.session.rootRoute == .main,
                  self.normalizedUserID(self.session.effectiveUserID) == userID
            else {
                self.isRunning = false
                self.activeUserID = nil
                self.activeServerURL = nil
                return
            }

            if let apiClient = try? self.session.activeAPIClient() {
                await apiClient.installDefaultRefreshHandler()
            }

            guard self.lifecycleGeneration == gen, !Task.isCancelled else {
                return
            }

            // Load/isolate per-user local permissions strictly before publishing capabilities.
            self.permissionsStore.switchUser(userID: userID)
            let browserStatus = self.browserRuntimeManager.status
            self.permissionsStore.applyInitialBrowserDefaultIfUnset(
                systemBrowserDetected: browserStatus.mode == BrowserModeID.systemChromium
            )
            self.reconcileMV3RelayLifecycle(for: self.permissionsStore.config)
            self.browserStatusLock.withLock { $0 = browserStatus }
            let policy = LocalToolsRuntimePolicy(
                permissionsConfig: self.permissionsStore.config,
                browserStatus: browserStatus,
                isExtensionConnected: self.mv3RelayController.isConnected
            ).normalizedWithoutEscalation()
            self.lastAppliedAllowShellExec = policy.allowShellExec
            self.lastAppliedAllowBrowserAutomation = policy.allowBrowserAutomation
            self.lastAppliedBrowserControlMode = self.permissionsStore.config.browserControlMode
            self.lastAppliedAuthorizedDirs = Self.authorizedDirKeySet(for: policy)
            self.policyLock.withLock { $0 = policy }

            let resolvedID = Self.resolveOrCreateClientInstanceID(defaults: self.defaults)
            self.clientInstanceID = resolvedID
            self.instanceIDLock.withLock { $0 = resolvedID }

            let manifest = self.buildCapabilities(instanceID: resolvedID, policy: policy)
            self.latestCapabilities = manifest

            let policyLock = self.policyLock
            let instanceIDLock = self.instanceIDLock
            let browserStatusLock = self.browserStatusLock
            let deviceNameOverride = self.deviceNameOverride
            let appVersionOverride = self.appVersionOverride
            let languageStore = self.session.languageCoordinator.store

            let cdpDriver = NativeCDPDriver(
                executablePathProvider: { browserStatusLock.withLock { $0.executablePath } },
                profileDirProvider: { browserStatusLock.withLock { $0.profileDirectoryPath } }
            )
            let readOnlyFallback = ReadOnlyWebViewFallback()

            let dispatcher = ToolDispatcher(
                policyProvider: { policyLock.withLock { $0 } },
                screenCapturer: self.screenCapturer,
                clipboard: self.clipboard,
                workspaceOpener: self.workspaceOpener,
                shellConfig: self.shellConfig,
                browserBackend: cdpDriver,
                readOnlyBrowserFallback: readOnlyFallback,
                extensionBrowserBackend: self.mv3RelayBackend,
                onBrowserToolActivityChanged: { [weak self] active in
                    Task { @MainActor [weak self] in
                        guard let self, self.lifecycleGeneration == gen else { return }
                        self.handleBrowserToolActivityChanged(active)
                    }
                }
            )

            let daemonConfig = ClientToolsDaemonConfig(
                baseURL: serverURL,
                instanceID: resolvedID,
                heartbeatInterval: self.daemonTiming.heartbeatInterval,
                pingTimeout: self.daemonTiming.pingTimeout,
                initialBackoff: self.daemonTiming.initialBackoff,
                maxBackoff: self.daemonTiming.maxBackoff,
                maxConsecutiveUnauthorizedRefreshes: self.daemonTiming.maxConsecutiveUnauthorizedRefreshes,
                installSystemWakeHooks: self.installSystemWakeHooks
            )

            let tokenProvider = SessionClientToolsTokenProvider(
                authActor: self.session.authActor,
                onTerminalAuthFailure: { [weak self] terminalError in
                    Task { @MainActor [weak self] in
                        guard let self, self.lifecycleGeneration == gen else { return }
                        self.scheduleStop()
                        await self.session.handleTerminalAuthFailure(error: terminalError)
                    }
                }
            )
            let languageProvider = SystemClientToolsLanguageProvider {
                languageStore.resolvedAPILocale
            }

            let daemon = ClientToolsDaemon(
                config: daemonConfig,
                tokenProvider: tokenProvider,
                wsFactory: self.wsFactory,
                languageProvider: languageProvider,
                capabilitiesProvider: {
                    let currentPolicy = policyLock.withLock { $0 }
                    let currentInstanceID = instanceIDLock.withLock { $0 }
                    return CapabilitiesBuilder.build(
                        instanceID: currentInstanceID,
                        deviceName: deviceNameOverride,
                        appVersion: appVersionOverride,
                        policy: currentPolicy
                    )
                },
                executor: dispatcher,
                onConnectedChange: { [weak self] connected in
                    Task { @MainActor [weak self] in
                        guard let self, self.lifecycleGeneration == gen else { return }
                        self.isConnected = connected
                    }
                },
                onHelloAck: { [weak self] ack in
                    Task { @MainActor [weak self] in
                        guard let self, self.lifecycleGeneration == gen else { return }
                        self.lastHelloAck = ack
                        await self.flushPendingEpochBumpIfNeeded()
                    }
                }
            )

            self.activeToolDispatcher = dispatcher
            self.activeDaemon = daemon
            await daemon.start()
        }

        inFlightLifecycleTask = task
        return task
    }

    @discardableResult
    private func scheduleStop() -> Task<Void, Never> {
        lifecycleGeneration &+= 1
        capabilitiesPushTask?.cancel()
        capabilitiesPushTask = nil
        let previousTask = inFlightLifecycleTask
        let daemon = activeDaemon
        let dispatcher = activeToolDispatcher
        trackRetiringDispatcher(dispatcher)

        activeDaemon = nil
        activeToolDispatcher = nil
        activeUserID = nil
        activeServerURL = nil
        isRunning = false
        isConnected = false
        lastHelloAck = nil
        activeHandoffBarID = nil
        isHumanTakeoverPaused = false
        isBrowserToolActive = false
        pendingEpochBump = nil
        handoffBarController.hide()
        mv3RelayController.stopRelay()

        let task = Task { @MainActor [weak self] in
            await previousTask?.value
            await daemon?.stop()
            await dispatcher?.shutdown()
            await self?.mv3RelayController.stopRelayAndWait()
            self?.finishRetiringDispatcher(dispatcher)
        }
        inFlightLifecycleTask = task
        return task
    }

    private func normalizedUserID(_ raw: String?) -> String? {
        guard let trimmed = raw?.trimmingCharacters(in: .whitespacesAndNewlines),
              !trimmed.isEmpty
        else {
            return nil
        }
        return trimmed
    }
}
