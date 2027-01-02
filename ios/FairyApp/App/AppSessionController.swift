import FairyCore
import Foundation
import MarkdownView
import Network
import SwiftUI
import UIKit
import UserNotifications

/// Connection banner state shown lightly below the chat top bar when disconnected >2s or syncing.
public enum SyncConnectionBannerState: Equatable, Sendable {
    case hidden
    case reconnecting
    case syncing
}

/// Single-shot guard ensuring `UNUserNotificationCenterDelegate` completionHandler and
/// `UIApplication.endBackgroundTask(_:)` are mutually exclusive and each invoked strictly once,
/// even when the OS expiration handler races with normal async completion.
public final class SingleShotBackgroundCompletion: @unchecked Sendable {
    private let lock = NSLock()
    private var finished = false
    private var backgroundTaskID: UIBackgroundTaskIdentifier = .invalid
    private let endBackgroundTask: @Sendable (UIBackgroundTaskIdentifier) -> Void
    private let completion: @Sendable () -> Void

    public init(
        beginBackgroundTask: ((@escaping @Sendable () -> Void) -> UIBackgroundTaskIdentifier)? = nil,
        endBackgroundTask: @escaping @Sendable (UIBackgroundTaskIdentifier) -> Void = { id in
            if Thread.isMainThread {
                MainActor.assumeIsolated { UIApplication.shared.endBackgroundTask(id) }
            } else {
                DispatchQueue.main.async { UIApplication.shared.endBackgroundTask(id) }
            }
        },
        completion: @escaping @Sendable () -> Void
    ) {
        self.endBackgroundTask = endBackgroundTask
        self.completion = completion
        let taskID: UIBackgroundTaskIdentifier
        if let begin = beginBackgroundTask {
            taskID = begin { [weak self] in
                self?.finishOnce()
            }
        } else if Thread.isMainThread {
            taskID = MainActor.assumeIsolated {
                UIApplication.shared.beginBackgroundTask(withName: "FairyQuickApproval") { [weak self] in
                    self?.finishOnce()
                }
            }
        } else {
            taskID = .invalid
        }
        lock.lock()
        if finished {
            lock.unlock()
            if taskID != .invalid {
                endBackgroundTask(taskID)
            }
        } else {
            self.backgroundTaskID = taskID
            lock.unlock()
        }
    }

    public var isFinished: Bool {
        lock.lock()
        defer { lock.unlock() }
        return finished
    }

    public func finishOnce() {
        lock.lock()
        guard !finished else {
            lock.unlock()
            return
        }
        finished = true
        let taskID = backgroundTaskID
        backgroundTaskID = .invalid
        lock.unlock()

        completion()
        if taskID != .invalid {
            endBackgroundTask(taskID)
        }
    }
}

/// Pre-filled composer draft created when the user picks a target Bot in `ShareTargetSheet`.
/// Strictly pre-fills the composer instead of auto-sending (`fairy-ios-ui-spec-v1-0.md` §三.4).
public struct PendingShareFile: Sendable, Equatable, Identifiable {
    public let id: UUID
    public let stagedURL: URL
    public let filename: String
    public let mimeType: String

    public init(id: UUID = UUID(), stagedURL: URL, filename: String, mimeType: String) {
        self.id = id
        self.stagedURL = stagedURL
        self.filename = filename
        self.mimeType = mimeType
    }
}

public struct PendingSharePrefill: Sendable, Equatable, Identifiable {
    public let id: String
    public let botID: String
    public let text: String
    public let files: [PendingShareFile]

    public init(id: String = UUID().uuidString, botID: String, text: String, files: [PendingShareFile]) {
        self.id = id
        self.botID = botID
        self.text = text
        self.files = files
    }
}

public extension Notification.Name {
    /// Posted on the main actor whenever the user changes Fairy's in-app UI language preference.
    static let fairyUILanguageDidChange = Notification.Name("com.fairy.app.uiLanguageDidChange")
}

/// Three-state top-level navigation route replacing the legacy `Auth -> Home -> Chat` stack.
public enum FairyRootRoute: Equatable, Sendable {
    case auth
    case accountGate(UserStatus)
    case main
}

/// Central `@MainActor` session controller driving `AuthTokenActor`, `FairyAPIClient`,
/// `ThreadCache`, `SendOutbox`, `DesktopRoutingSelector`, `DeepLinkRouter`, and live SSE sync.
@MainActor
public final class AppSessionController: ObservableObject {
    public static let defaultServerURLString = "https://fairy.eloxt.cn"
    private static let serverURLDefaultsKey = "com.fairy.app.serverURL"
    private static let deviceIDDefaultsKey = "com.fairy.app.deviceID"
    private static let pushEnabledDefaultsKey = "com.fairy.app.pushEnabled"
    private static let quietEnabledDefaultsKey = "com.fairy.app.quietHoursEnabled"
    private static let quietStartDefaultsKey = "com.fairy.app.quietStartHour"
    private static let quietEndDefaultsKey = "com.fairy.app.quietEndHour"
    private static let notificationPromptedDefaultsKey = "com.fairy.app.notificationPrompted"
    private static let appearanceDefaultsKey = "com.fairy.app.appearance"
    private static let hapticsEnabledDefaultsKey = "com.fairy.app.hapticsEnabled"
    private static let lastSelectedBotKeyPrefix = "fairy.lastSelectedBotID."
    private static let cachedUserEmailKeyPrefix = "fairy.cachedUserEmail."

    @Published public private(set) var isAuthenticated: Bool = false
    @Published public private(set) var isBootstrapping: Bool = false
    @Published public private(set) var currentUser: UserDTO?
    /// Set when the backend returns HTTP 403 `ERR_ACCOUNT_DISABLED` / `ERR_ACCOUNT_REJECTED`
    /// (or when registration creates a `.pending` account without issuing tokens), ensuring
    /// `rootRoute` lands cleanly on `AuthGateView` instead of trapping the user on a spinner.
    @Published public private(set) var blockedAccountGateStatus: UserStatus?
    @Published public private(set) var blockedAccountEmail: String?
    /// Persisted authenticated user ID populated from Keychain even on offline cold launch
    /// so `ThreadCache` and `SendOutbox` stay functional before `/v1/sync/bootstrap` completes.
    @Published public private(set) var authenticatedUserID: String?
    @Published public private(set) var activeModelSupportsVision: Bool = false
    @Published public private(set) var bots: [BotDTO] = []
    @Published public private(set) var sections: [BotSectionDTO] = []
    @Published public private(set) var onlineDesktopDevices: [ClientDeviceDTO] = []
    @Published public private(set) var connectedOAuthApps: [ConnectorAppDTO] = []
    @Published public var desktopRouting = DesktopRoutingSelector()
    @Published public private(set) var connectionBanner: SyncConnectionBannerState = .hidden
    /// Currently displayed direct-chat bot ID (converged via `resolveActiveBotID()`).
    @Published public var activeBotID: String?
    /// Slide-over drawer presentation state managed by `DrawerRootView`.
    @Published public var isDrawerOpen: Bool = false
    /// Unsent composer drafts isolated per bot ID (`PM-645`).
    @Published public var draftsByBotID: [String: String] = [:]
    @Published public var pendingTargetAroundSeq: [String: Int64] = [:]
    @Published public var pendingTargetMessageIDByBotID: [String: String] = [:]
    /// Monotonic token bumped whenever `selectBot` requests a target message/seq scroll (`P1-2`),
    /// guaranteeing repeated jumps to the same seq inside the already-active bot always fire.
    @Published public private(set) var targetScrollRequestToken: UInt64 = 0
    @Published public var activeShareBatch: ResolvedShareBatch?
    @Published public var pendingSharePrefillByBotID: [String: PendingSharePrefill] = [:]
    @Published public private(set) var pendingDeepLinkRoute: DeepLinkRoute?
    @Published public var serverURLString: String
    @Published public private(set) var latestChangeSeq: Int64 = 0

    /// Three-state root route: `.auth` → `.accountGate` (`pending`/`rejected`/`disabled`) → `.main` (`DrawerRootView`).
    /// Never routes to `.main` when `currentUser == nil` (`P0-2`).
    public var rootRoute: FairyRootRoute {
        if let blocked = blockedAccountGateStatus, blocked != .active {
            return .accountGate(blocked)
        }
        guard isAuthenticated, let user = currentUser else { return .auth }
        if user.status != .active {
            return .accountGate(user.status)
        }
        return .main
    }

    public var requiresAccountGate: Bool {
        if case .accountGate = rootRoute { return true }
        return false
    }

    /// Global haptic feedback toggle persisted per device.
    @Published public var hapticsEnabled: Bool {
        didSet {
            guard oldValue != hapticsEnabled else { return }
            defaults.set(hapticsEnabled, forKey: Self.hapticsEnabledDefaultsKey)
            FairyHaptics.isEnabled = hapticsEnabled
        }
    }

    // UI Language & Appearance preferences (local per device, zero-restart hot switch)
    @Published public var uiLanguage: FairyLanguagePreference {
        didSet {
            guard oldValue != uiLanguage else { return }
            applyUILanguageChange(uiLanguage)
        }
    }

    @Published public var appearancePreference: FairyAppearancePreference {
        didSet {
            guard oldValue != appearancePreference else { return }
            defaults.set(appearancePreference.rawValue, forKey: Self.appearanceDefaultsKey)
            WindowAppearanceController.apply(appearancePreference)
        }
    }

    public var effectiveLocale: Locale {
        languageStore.effectiveLocale
    }

    public var resolvedAPILocale: String {
        languageStore.resolvedAPILocale
    }

    public var resolvedBundleCode: String {
        languageStore.resolvedBundleCode
    }

    // Notification preferences synced with `POST /v1/devices/push-token`
    @Published public var pushNotificationsEnabled: Bool
    @Published public var quietHoursEnabled: Bool
    @Published public var quietStartHour: Int
    @Published public var quietEndHour: Int
    @Published public private(set) var registeredPushToken: String?
    @Published public var pushSyncError: String?

    /// Per-bot in-memory active `ThreadLedger` store so chats update seamlessly from sync SSE.
    @Published public var ledgersByBotID: [String: ThreadLedger] = [:]
    /// Per-bot active run mood signals driving 3D avatars.
    @Published public var moodSignalsByBotID: [String: BotAvatarMoodSignals] = [:]
    /// Persisted SSE `Last-Event-ID` per `(botID, runID)` for lossless reconnect / background resume.
    public private(set) var runLastEventIDByKey: [String: String] = [:]
    /// Persisted active streaming message ID per `(botID, runID)` so background resume continues
    /// writing `.delta` chunks into the existing bubble even if no `.status` arrives first (R2-P2-5).
    public private(set) var runActiveMessageIDByKey: [String: String] = [:]

    /// Monotonically incremented on session bootstrap and teardown to fence all in-flight async
    /// disk/network tasks against resurrecting old-account state after logout or account switch (R2-P1-1).
    private var sessionGeneration: UInt64 = 0
    /// Bots whose full recent window has been loaded into `ledgersByBotID`.
    private var loadedBotIDs: Set<String> = []
    /// Per-bot active stream tasks + identity guards (cancelled on logout, background, or bot deletion).
    private var runStreamTasks: [String: Task<Void, Never>] = [:]
    private var runStreamTaskIDs: [String: UUID] = [:]
    /// Per-bot FIFO update serialization queues (`PATCH /v1/bots/{id}`).
    private var botUpdateTails: [String: Task<Void, Never>] = [:]
    /// Per-bot FIFO cache-merge serialization queues preventing concurrent `.messageCreated` overwrites (R2-P1-1).
    private var botCacheMergeTails: [String: Task<Void, Never>] = [:]
    private var botCacheMergeTailIDs: [String: UUID] = [:]
    /// Per-memory-ID in-flight deduplication for cold memory restore operations.
    private var restoringMemoryIDs: Set<String> = []

    public let languageStore: FairyLanguageStore
    public private(set) var tokenStore: any SecureTokenStore
    public private(set) var authActor: AuthTokenActor
    public let threadCache: ThreadCache
    public let shareInbox: ShareInbox
    public private(set) var apiClient: FairyAPIClient?
    public private(set) var sendOutbox: SendOutbox?

    /// Injectable hooks for deterministic unit tests (badge updates, delivered notification removal & category registration).
    public var badgeCountUpdater: (@Sendable (Int) async -> Void)?
    public var deliveredNotificationRemover: (@Sendable ([String]) -> Void)?
    public var notificationCategoryRegistrar: (@Sendable (String) -> Void)?

    private let usesCustomTokenStore: Bool
    private let transport: any HTTPTransport
    private var syncStreamTask: Task<Void, Never>?
    private var disconnectBannerTask: Task<Void, Never>?
    private var prewarmTask: Task<Void, Never>?
    private var lastSyncEventID: String?
    private let defaults: UserDefaults
    private var cachedDeviceID: String?

    /// Effective user ID available both online (`currentUser?.id`) and during offline cold launch (`authenticatedUserID`).
    public var effectiveUserID: String? {
        currentUser?.id ?? authenticatedUserID
    }

    private func isSessionActive(generation expectedGen: UInt64, userID: String) -> Bool {
        sessionGeneration == expectedGen && effectiveUserID == userID
    }

    /// Test-only helper exposing whether a bot is currently marked loaded in memory.
    internal func isBotLoadedInMemory(_ botID: String) -> Bool {
        loadedBotIDs.contains(botID)
    }

    /// Awaits any queued per-bot cache merge operations (used by `loadInitialMessages` and deterministic tests).
    internal func drainBotCacheMergeQueue(for botID: String) async {
        while let tail = botCacheMergeTails[botID] {
            await tail.value
        }
    }

    public var deviceID: String {
        if let cachedDeviceID, !cachedDeviceID.isEmpty {
            return cachedDeviceID
        }
        let resolved = KeychainTokenStore.loadOrCreateDeviceID(
            defaults: defaults,
            defaultsKey: Self.deviceIDDefaultsKey
        )
        cachedDeviceID = resolved
        return resolved
    }

    public static func runStreamKey(botID: String, runID: String) -> String {
        "\(botID):\(runID)"
    }

    public init(
        tokenStore: (any SecureTokenStore)? = nil,
        defaults: UserDefaults = .standard,
        languageStore: FairyLanguageStore = .shared,
        cacheDirectory: URL? = nil,
        shareInboxDirectory: URL? = nil,
        transport: any HTTPTransport = URLSessionHTTPTransport(),
        serverURL: String? = nil,
        bindAppDelegateHooks: Bool = true
    ) {
        #if DEBUG
        let initialURL = Self.resolveInitialServerURL(
            explicit: serverURL,
            isDebugBuild: true,
            environmentURL: Self.resolveEnvironmentServerURL(),
            storedDefaultsURL: defaults.string(forKey: Self.serverURLDefaultsKey)
        )
        #else
        let initialURL = Self.resolveInitialServerURL(
            explicit: serverURL,
            isDebugBuild: false,
            environmentURL: nil,
            storedDefaultsURL: nil
        )
        #endif
        self.serverURLString = initialURL
        self.defaults = defaults
        self.languageStore = languageStore
        self.uiLanguage = languageStore.preference
        let initialHaptics = defaults.object(forKey: Self.hapticsEnabledDefaultsKey) as? Bool ?? true
        self.hapticsEnabled = initialHaptics
        FairyHaptics.isEnabled = initialHaptics
        if let rawAppearance = defaults.string(forKey: Self.appearanceDefaultsKey),
           let parsedAppearance = FairyAppearancePreference(rawValue: rawAppearance) {
            self.appearancePreference = parsedAppearance
        } else {
            self.appearancePreference = .system
        }
        self.transport = transport

        if let customStore = tokenStore {
            self.tokenStore = customStore
            self.usesCustomTokenStore = true
        } else {
            self.tokenStore = KeychainTokenStore(account: KeychainTokenStore.accountKey(forServerURL: initialURL))
            self.usesCustomTokenStore = false
        }
        self.authActor = AuthTokenActor(store: self.tokenStore)

        let baseCacheDir = cacheDirectory
            ?? FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask).first!
                .appendingPathComponent("FairyThreadCache", isDirectory: true)
        self.threadCache = ThreadCache(baseDirectory: baseCacheDir)

        let resolvedShareRoot = shareInboxDirectory
            ?? ShareInbox.appGroupRootDirectory()
            ?? FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask).first!
                .appendingPathComponent("FairyShareInbox", isDirectory: true)
        self.shareInbox = ShareInbox(rootDirectory: resolvedShareRoot)

        self.pushNotificationsEnabled = defaults.object(forKey: Self.pushEnabledDefaultsKey) as? Bool ?? true
        self.quietHoursEnabled = defaults.object(forKey: Self.quietEnabledDefaultsKey) as? Bool ?? false
        self.quietStartHour = defaults.object(forKey: Self.quietStartDefaultsKey) as? Int ?? 23
        self.quietEndHour = defaults.object(forKey: Self.quietEndDefaultsKey) as? Int ?? 8

        if bindAppDelegateHooks {
            configureAppDelegateHooks()
        }
    }

    private func configureAppDelegateHooks() {
        AppDelegate.onDeepLinkRoute = { [weak self] route in
            Task { @MainActor in
                self?.handleDeepLinkRoute(route)
            }
        }
        AppDelegate.onPushTokenRegistered = { [weak self] hexToken in
            Task { @MainActor in
                await self?.handleRegisteredPushToken(hexToken)
            }
        }
        AppDelegate.onQuickApprovalAction = { [weak self] approvalID, approve, botID, notificationID, completion in
            guard let self else {
                completion()
                return
            }
            self.handleQuickApprovalAction(
                approvalID: approvalID,
                approve: approve,
                botID: botID,
                notificationIdentifier: notificationID,
                completion: completion
            )
        }

        // Drain any events buffered during cold launch before AppSessionController finished initializing.
        if let bufferedRoute = AppDelegate.pendingDeepLinkRoute {
            AppDelegate.pendingDeepLinkRoute = nil
            handleDeepLinkRoute(bufferedRoute)
        }
        if let bufferedToken = AppDelegate.pendingPushToken {
            AppDelegate.pendingPushToken = nil
            Task { @MainActor [weak self] in
                await self?.handleRegisteredPushToken(bufferedToken)
            }
        }
        if !AppDelegate.pendingQuickApprovals.isEmpty {
            let queued = AppDelegate.pendingQuickApprovals
            AppDelegate.pendingQuickApprovals.removeAll()
            for item in queued {
                handleQuickApprovalAction(
                    approvalID: item.approvalID,
                    approve: item.approve,
                    botID: item.botID,
                    notificationIdentifier: item.notificationIdentifier,
                    completion: item.completion
                )
            }
        }
    }

    /// Pure server URL resolver (`P1-3`):
    /// - Release builds (`isDebugBuild == false`) ignore environment overrides and legacy `UserDefaults`
    ///   values, strictly locking to `defaultServerURLString` (`https://fairy.eloxt.cn`) unless explicitly injected.
    /// - DEBUG builds (`isDebugBuild == true`) honor explicit > `FAIRY_SERVER_URL` > stored `UserDefaults` > default.
    public static func resolveInitialServerURL(
        explicit: String? = nil,
        isDebugBuild: Bool,
        environmentURL: String? = nil,
        storedDefaultsURL: String? = nil
    ) -> String {
        if let explicit = explicit?.trimmingCharacters(in: .whitespacesAndNewlines),
           !explicit.isEmpty,
           let normalized = try? ServerURLValidator.validateAndNormalize(explicit) {
            return normalized.absoluteString
        }
        if isDebugBuild {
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
        }
        return Self.defaultServerURLString
    }

    #if DEBUG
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
    #endif

    private static func cachedUserEmailKey(forUserID userID: String) -> String {
        "\(cachedUserEmailKeyPrefix)\(userID)"
    }

    private func persistCachedUserEmail(_ email: String?, for userID: String?) {
        guard let userID, !userID.isEmpty,
              let email = email?.trimmingCharacters(in: .whitespacesAndNewlines),
              !email.isEmpty else { return }
        defaults.set(email, forKey: Self.cachedUserEmailKey(forUserID: userID))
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

    /// Updates `currentUser` in place after profile mutations (e.g., avatar upload/delete) so
    /// `UserAvatarCache`, `SettingsSheet`, and `BotDrawerView` immediately see the latest user state (`P1-1`).
    public func applyUpdatedUser(_ user: UserDTO) {
        currentUser = user
        authenticatedUserID = user.id
        persistCachedUserEmail(user.email, for: user.id)
    }

    /// Atomically reads and clears any pending `targetSeq` jump for `botID` (`P1-2`).
    @discardableResult
    public func consumePendingTargetSeq(for botID: String) -> Int64? {
        pendingTargetAroundSeq.removeValue(forKey: botID)
    }

    // MARK: - Unread Computation & Active Bot Resolution

    public static func lastSelectedBotDefaultsKey(forUserID userID: String) -> String {
        "\(lastSelectedBotKeyPrefix)\(userID)"
    }

    /// Zero-blank-screen convergence chain:
    /// `valid activeBotID → persisted fairy.lastSelectedBotID.<userID> → default Fairy (isDefault) → bots.first`.
    @discardableResult
    public func resolveActiveBotID() -> String? {
        guard !bots.isEmpty else {
            activeBotID = nil
            return nil
        }
        let validIDs = Set(bots.map(\.id))
        if let current = activeBotID, validIDs.contains(current) {
            persistLastSelectedBotID(current)
            return current
        }
        if let uid = effectiveUserID,
           let persisted = defaults.string(forKey: Self.lastSelectedBotDefaultsKey(forUserID: uid)),
           validIDs.contains(persisted) {
            activeBotID = persisted
            return persisted
        }
        if let defaultBot = bots.first(where: { $0.isDefault }) {
            activeBotID = defaultBot.id
            persistLastSelectedBotID(defaultBot.id)
            return defaultBot.id
        }
        if let first = bots.first {
            activeBotID = first.id
            persistLastSelectedBotID(first.id)
            return first.id
        }
        return nil
    }

    /// Single unified entry point for selecting a bot from the drawer, APNs deep link,
    /// Share Extension target sheet, or global search.
    public func selectBot(
        id: String,
        targetSeq: Int64? = nil,
        targetMessageID: String? = nil,
        closeDrawer: Bool = true
    ) {
        let alreadyViewing = (activeBotID == id)
        activeBotID = id
        persistLastSelectedBotID(id)
        if let targetSeq {
            pendingTargetAroundSeq[id] = targetSeq
            targetScrollRequestToken &+= 1
        }
        if let targetMessageID, !targetMessageID.isEmpty {
            pendingTargetMessageIDByBotID[id] = targetMessageID
            targetScrollRequestToken &+= 1
        }
        if closeDrawer {
            isDrawerOpen = false
        }
        if let bot = bots.first(where: { $0.id == id }),
           let activeRunID = bot.activeRunID, !activeRunID.isEmpty {
            attachRunStream(botID: id, runID: activeRunID)
        }
        if alreadyViewing && (targetSeq != nil || targetMessageID != nil) {
            Task { [weak self] in
                guard let self else { return }
                await self.refreshBotsAndSections()
            }
        }
    }

    private func persistLastSelectedBotID(_ botID: String) {
        guard let uid = effectiveUserID, !uid.isEmpty else { return }
        defaults.set(botID, forKey: Self.lastSelectedBotDefaultsKey(forUserID: uid))
    }

    /// Total unread count across all bots EXCEPT `excludingBotID` (for drawer toggle unread dot).
    public func otherBotsUnreadCount(excluding excludingBotID: String) -> Int64 {
        bots.reduce(0) { acc, bot in
            bot.id == excludingBotID ? acc : acc + max(0, bot.unreadCount)
        }
    }

    public var totalUnreadCount: Int64 {
        bots.reduce(0) { $0 + max(0, $1.unreadCount) }
    }

    // MARK: - Server URL & Startup Session Restore

    public func updateServerURL(_ raw: String) throws -> URL {
        let normalized = try ServerURLValidator.validateAndNormalize(raw)
        let previousURL = serverURLString
        serverURLString = normalized.absoluteString
        defaults.set(serverURLString, forKey: Self.serverURLDefaultsKey)

        if !usesCustomTokenStore && previousURL.lowercased() != serverURLString.lowercased() {
            let scopedStore = KeychainTokenStore(account: KeychainTokenStore.accountKey(forServerURL: serverURLString))
            self.tokenStore = scopedStore
            self.authActor = AuthTokenActor(store: scopedStore)
        }
        apiClient = try FairyAPIClient(
            baseURLString: serverURLString,
            transport: transport,
            authActor: authActor,
            languageProvider: { [languageStore] in languageStore.resolvedAPILocale }
        )
        return normalized
    }

    // MARK: - UI Language & Appearance (Zero-Restart Hot Switch)

    /// Persists the selected UI language, hot-reregisters lock-screen approval notification categories,
    /// notifies UIKit observers (e.g., `BottomAnchoredChatList`), and silently refreshes the device push token `locale`.
    public func setUILanguage(_ preference: FairyLanguagePreference) {
        if uiLanguage != preference {
            uiLanguage = preference
        } else {
            applyUILanguageChange(preference)
        }
    }

    public func setAppearancePreference(_ preference: FairyAppearancePreference) {
        if appearancePreference != preference {
            appearancePreference = preference
        } else {
            defaults.set(preference.rawValue, forKey: Self.appearanceDefaultsKey)
            WindowAppearanceController.apply(preference)
        }
    }

    private func applyUILanguageChange(_ preference: FairyLanguagePreference) {
        languageStore.preference = preference
        let bundleCode = languageStore.resolvedBundleCode
        let apiLocale = languageStore.resolvedAPILocale

        if let registrar = notificationCategoryRegistrar {
            registrar(bundleCode)
        } else {
            AppDelegate.registerNotificationCategories(locale: bundleCode)
        }

        NotificationCenter.default.post(
            name: .fairyUILanguageDidChange,
            object: self,
            userInfo: [
                "locale": bundleCode,
                "apiLocale": apiLocale,
            ]
        )

        if isAuthenticated,
           pushNotificationsEnabled,
           let token = registeredPushToken,
           !token.isEmpty {
            Task { @MainActor [weak self] in
                _ = await self?.syncPushPreferences()
            }
        }
    }

    public func restoreSessionIfPossible() async {
        do {
            let client = try ensureAPIClient()
            await client.installDefaultRefreshHandler()
            guard let creds = try await authActor.currentCredentials(), !creds.accessToken.isEmpty else {
                isAuthenticated = false
                authenticatedUserID = nil
                pendingDeepLinkRoute = nil
                return
            }
            authenticatedUserID = creds.userID
            isBootstrapping = true
            defer { isBootstrapping = false }
            try await bootstrapAuthenticatedSession(userID: creds.userID, client: client)
        } catch FairyAPIError.unauthorized {
            await performLocalCleanupOnAuthFailure()
        } catch {
            // Keep credentials and local user ID on transient offline launch so ThreadCache/SendOutbox
            // stay intact for retry, without blindly routing `currentUser == nil` into `.main` (P0-2).
            if let creds = try? await authActor.currentCredentials(), !creds.accessToken.isEmpty {
                authenticatedUserID = creds.userID
                setupOutbox(for: creds.userID)
                if currentUser != nil {
                    isAuthenticated = true
                }
            }
        }
    }

    // MARK: - Authentication Actions

    public func login(email: String, password: String) async throws {
        let client = try ensureAPIClient()
        await client.installDefaultRefreshHandler()
        blockedAccountGateStatus = nil
        blockedAccountEmail = nil

        let resp: AuthResponse
        do {
            resp = try await client.login(
                LoginRequest(email: email, password: password, deviceID: deviceID, platform: .ios)
            )
        } catch {
            if let gateStatus = Self.accountGateStatus(for: error) {
                let uid = effectiveUserID
                await authActor.clearCredentials()
                await performFullLocalTeardown(userID: uid)
                blockedAccountEmail = email.trimmingCharacters(in: .whitespacesAndNewlines)
                blockedAccountGateStatus = gateStatus
                return
            }
            throw error
        }

        currentUser = resp.user
        authenticatedUserID = resp.user.id
        persistCachedUserEmail(resp.user.email, for: resp.user.id)
        if resp.user.status != .active {
            isAuthenticated = true
            return
        }
        try await bootstrapAuthenticatedSession(userID: resp.user.id, client: client)
        promptNotificationPermissionIfNeededAfterLogin()
    }

    /// Refreshes the signed-in user's account status via `GET /v1/auth/me` (used by `AuthGateView`).
    /// - When the account transitions from `.pending` to `.active`, transparently runs full session bootstrap.
    /// - When the backend responds with HTTP 403 `ERR_ACCOUNT_DISABLED` / `ERR_ACCOUNT_REJECTED`, clears
    ///   invalid credentials and switches cleanly into the `.disabled` / `.rejected` gate state (`P0-2`).
    @discardableResult
    public func refreshAccountStatus() async throws -> UserStatus {
        let client = try ensureAPIClient()
        await client.installDefaultRefreshHandler()
        let expectedGen = sessionGeneration

        // Pending accounts created via registration without an issued token have no stored credentials yet.
        if !isAuthenticated,
           let blocked = blockedAccountGateStatus,
           blocked == .pending,
           (try? await authActor.currentCredentials()) == nil {
            return .pending
        }

        let me: MeResponse
        do {
            me = try await client.getMe()
        } catch {
            if let gateStatus = Self.accountGateStatus(for: error),
               gateStatus == .disabled || gateStatus == .rejected {
                let preservedEmail = currentUser?.email ?? blockedAccountEmail ?? cachedUserEmail(for: effectiveUserID)
                let uid = effectiveUserID
                await authActor.clearCredentials()
                await performFullLocalTeardown(userID: uid)
                blockedAccountEmail = preservedEmail
                blockedAccountGateStatus = gateStatus
                return gateStatus
            }
            throw error
        }

        guard sessionGeneration == expectedGen else { return me.user.status }
        blockedAccountGateStatus = nil
        blockedAccountEmail = nil
        currentUser = me.user
        authenticatedUserID = me.user.id
        persistCachedUserEmail(me.user.email, for: me.user.id)
        activeModelSupportsVision = me.activeModelSupportsVision
        isAuthenticated = true
        if me.user.status == .active && bots.isEmpty {
            try await bootstrapAuthenticatedSession(userID: me.user.id, client: client)
            promptNotificationPermissionIfNeededAfterLogin()
        }
        return me.user.status
    }

    public func register(email: String, password: String, nickname: String, signupNote: String?) async throws -> RegisterResponse {
        let client = try ensureAPIClient()
        let resp = try await client.register(
            RegisterRequest(email: email, password: password, nickname: nickname, signupNote: signupNote)
        )
        if resp.user.status == .pending {
            // Automatically login with submitted credentials to obtain & persist the pending token
            // (matching desktop/model/state.go), so tapping "Refresh Status" calls GET /v1/auth/me.
            do {
                try await login(email: email, password: password)
            } catch {
                // Only fall back to tokenless pending gate if automatic login unexpectedly fails.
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

    public func logout(allDevices: Bool = false) async {
        let userIDToClear: String?
        if let id = effectiveUserID {
            userIDToClear = id
        } else {
            userIDToClear = (try? await authActor.currentCredentials())?.userID
        }
        let token = registeredPushToken
        if let client = apiClient {
            if allDevices {
                _ = try? await client.logoutAll(pushToken: token)
            } else {
                _ = try? await client.logout(pushToken: token)
            }
        } else {
            await authActor.clearCredentials()
        }
        await performFullLocalTeardown(userID: userIDToClear)
    }

    private func performLocalCleanupOnAuthFailure() async {
        let userIDToClear: String?
        if let id = effectiveUserID {
            userIDToClear = id
        } else {
            userIDToClear = (try? await authActor.currentCredentials())?.userID
        }
        await authActor.clearCredentials()
        await performFullLocalTeardown(userID: userIDToClear)
    }

    /// Atomically tears down caches, outbox, SSE streams, layout caches, and motion sensors on logout or fatal 401.
    private func performFullLocalTeardown(userID: String?) async {
        sessionGeneration &+= 1
        syncStreamTask?.cancel()
        syncStreamTask = nil
        disconnectBannerTask?.cancel()
        disconnectBannerTask = nil
        prewarmTask?.cancel()
        prewarmTask = nil
        for (_, task) in runStreamTasks { task.cancel() }
        runStreamTasks.removeAll()
        runStreamTaskIDs.removeAll()
        runLastEventIDByKey.removeAll()
        runActiveMessageIDByKey.removeAll()
        for (_, task) in botUpdateTails { task.cancel() }
        botUpdateTails.removeAll()
        for (_, task) in botCacheMergeTails { task.cancel() }
        botCacheMergeTails.removeAll()
        botCacheMergeTailIDs.removeAll()
        loadedBotIDs.removeAll()

        MotionParallaxManager.shared.stopAllImmediately()

        isAuthenticated = false
        currentUser = nil
        blockedAccountGateStatus = nil
        blockedAccountEmail = nil
        authenticatedUserID = nil
        activeModelSupportsVision = false
        bots = []
        sections = []
        onlineDesktopDevices = []
        connectedOAuthApps = []
        desktopRouting = DesktopRoutingSelector()
        ledgersByBotID = [:]
        moodSignalsByBotID = [:]
        activeBotID = nil
        isDrawerOpen = false
        draftsByBotID = [:]
        pendingTargetAroundSeq = [:]
        pendingTargetMessageIDByBotID = [:]
        activeShareBatch = nil
        pendingSharePrefillByBotID = [:]
        pendingDeepLinkRoute = nil
        latestChangeSeq = 0
        lastSyncEventID = nil
        connectionBanner = .hidden
        pushSyncError = nil
        restoringMemoryIDs.removeAll()

        if let userID, !userID.isEmpty {
            defaults.removeObject(forKey: Self.cachedUserEmailKey(forUserID: userID))
            await threadCache.clearUser(userID: userID)
        }
        if let outbox = sendOutbox {
            await outbox.clearAll()
        }
        sendOutbox = nil
        BotAvatarStaticCache.shared.clearAll()
        FairyMarkdownCache.shared.clearAll()
        CodeHighlighter.current.renderCache.removeAll()
        AttachmentImageCache.shared.clearAll()
        UserAvatarCache.shared.clearAll()
        ConnectorIconCache.shared.clearAll()
        AttachmentStagingStore.purgeAllStagedFiles()
        try? shareInbox.deleteAllBatches()
        URLCache.shared.removeAllCachedResponses()
        try? await UNUserNotificationCenter.current().setBadgeCount(0)
    }

    // MARK: - Bootstrap & Foreground Recovery

    private func bootstrapAuthenticatedSession(userID: String, client: FairyAPIClient) async throws {
        sessionGeneration &+= 1
        let expectedGen = sessionGeneration
        authenticatedUserID = userID
        setupOutbox(for: userID)

        let bootstrap: SyncBootstrapResponse
        do {
            bootstrap = try await client.syncBootstrap()
        } catch let apiError as FairyAPIError {
            if let gateStatus = Self.accountGateStatus(for: apiError) {
                let preservedEmail = currentUser?.email ?? blockedAccountEmail ?? cachedUserEmail(for: userID)
                do {
                    let me = try await client.getMe()
                    guard sessionGeneration == expectedGen else { return }
                    blockedAccountGateStatus = nil
                    blockedAccountEmail = nil
                    currentUser = me.user
                    authenticatedUserID = me.user.id
                    persistCachedUserEmail(me.user.email, for: me.user.id)
                    activeModelSupportsVision = me.activeModelSupportsVision
                    isAuthenticated = true
                    return
                } catch {
                    guard sessionGeneration == expectedGen else { return }
                    let resolvedGate = Self.accountGateStatus(for: error) ?? gateStatus
                    if resolvedGate == .disabled || resolvedGate == .rejected {
                        await authActor.clearCredentials()
                        await performFullLocalTeardown(userID: userID)
                    }
                    blockedAccountEmail = preservedEmail
                    blockedAccountGateStatus = resolvedGate
                    return
                }
            }
            throw apiError
        }
        guard sessionGeneration == expectedGen else { return }
        blockedAccountGateStatus = nil
        blockedAccountEmail = nil
        currentUser = bootstrap.user
        authenticatedUserID = bootstrap.user.id
        persistCachedUserEmail(bootstrap.user.email, for: bootstrap.user.id)
        bots = bootstrap.bots
        sections = bootstrap.botSections
        latestChangeSeq = bootstrap.changeSeq
        isAuthenticated = true

        if bootstrap.user.status != .active {
            return
        }

        _ = resolveActiveBotID()

        if let me = try? await client.getMe() {
            guard sessionGeneration == expectedGen else { return }
            currentUser = me.user
            authenticatedUserID = me.user.id
            persistCachedUserEmail(me.user.email, for: me.user.id)
            activeModelSupportsVision = me.activeModelSupportsVision
        }

        await refreshOnlineDesktopDevices()
        guard sessionGeneration == expectedGen else { return }
        startSyncEventStream()
        prewarmRecentBotCaches(userID: bootstrap.user.id, bots: bootstrap.bots)
        syncAppBadgeCount()
        ensurePushRegistrationIfAlreadyAuthorized()

        // Hydrate user avatar & connected OAuth apps asynchronously for the drawer bottom dock.
        Task { @MainActor [weak self] in
            guard let self, self.sessionGeneration == expectedGen else { return }
            await UserAvatarCache.shared.loadIfNeeded(user: self.currentUser, client: client)
            await self.refreshConnectedOAuthApps()
        }

        if let pending = pendingDeepLinkRoute {
            pendingDeepLinkRoute = nil
            handleDeepLinkRoute(pending)
        }

        // Scan App Group ShareInbox for pending batches and clean up >24h orphans.
        scanPendingShareBatches()

        if let currentBotID = activeBotID,
           let bot = bots.first(where: { $0.id == currentBotID }),
           let activeRunID = bot.activeRunID, !activeRunID.isEmpty {
            attachRunStream(botID: currentBotID, runID: activeRunID)
        }
    }

    /// Invoked by `ScenePhaseCoordinator` when entering `.active` or on `NWPathMonitor` network change.
    public func handleForegroundOrNetworkRecovery() async {
        if !isAuthenticated && !requiresAccountGate {
            if !isBootstrapping,
               let creds = try? await authActor.currentCredentials(),
               !creds.accessToken.isEmpty {
                await restoreSessionIfPossible()
            }
            return
        }
        guard isAuthenticated, !requiresAccountGate, let client = apiClient else { return }
        let expectedGen = sessionGeneration
        connectionBanner = .syncing

        // Close any potentially half-open SSE stream and restart cleanly.
        syncStreamTask?.cancel()
        syncStreamTask = nil

        do {
            let changes = try await client.syncChanges(sinceSeq: latestChangeSeq, limit: 200)
            guard sessionGeneration == expectedGen else { return }
            if changes.resetNeeded == true {
                let bootstrap = try await client.syncBootstrap()
                guard sessionGeneration == expectedGen else { return }
                currentUser = bootstrap.user
                authenticatedUserID = bootstrap.user.id
                bots = bootstrap.bots
                sections = bootstrap.botSections
                latestChangeSeq = bootstrap.changeSeq
                _ = resolveActiveBotID()
                if let openBotID = activeBotID {
                    await loadInitialMessages(for: openBotID)
                    guard sessionGeneration == expectedGen else { return }
                }
            } else {
                var needsBotRefresh = false
                for event in changes.events {
                    guard sessionGeneration == expectedGen else { return }
                    if await applySyncChangeEvent(event) {
                        needsBotRefresh = true
                    }
                }
                guard sessionGeneration == expectedGen else { return }
                latestChangeSeq = max(latestChangeSeq, changes.latestSeq)
                if needsBotRefresh {
                    await refreshBotsAndSections()
                    guard sessionGeneration == expectedGen else { return }
                }
            }
            await refreshOnlineDesktopDevices()
            guard sessionGeneration == expectedGen else { return }
            ConnectorIconCache.shared.clearFailureCooldowns()
            startSyncEventStream()
            connectionBanner = .hidden

            // Reconnect active run stream for currently open bot if running (using saved Last-Event-ID).
            if let openBotID = activeBotID,
               let bot = bots.first(where: { $0.id == openBotID }),
               let activeRunID = bot.activeRunID, !activeRunID.isEmpty {
                attachRunStream(botID: openBotID, runID: activeRunID)
            }
            syncAppBadgeCount()
            scanPendingShareBatches()
        } catch FairyAPIError.unauthorized {
            guard sessionGeneration == expectedGen else { return }
            await performLocalCleanupOnAuthFailure()
        } catch {
            guard sessionGeneration == expectedGen else { return }
            if let gateStatus = Self.accountGateStatus(for: error),
               gateStatus == .disabled || gateStatus == .rejected {
                let preservedEmail = currentUser?.email ?? blockedAccountEmail ?? cachedUserEmail(for: effectiveUserID)
                let uid = effectiveUserID
                await authActor.clearCredentials()
                await performFullLocalTeardown(userID: uid)
                blockedAccountEmail = preservedEmail
                blockedAccountGateStatus = gateStatus
                return
            }
            scheduleDisconnectBannerIfStillDisconnected()
            startSyncEventStream()
        }
    }

    /// Cancels foreground SSE streams on background entry while preserving `runLastEventIDByKey`
    /// so returning to foreground resumes from the exact last SSE event ID.
    public func handleBackgroundTransition() {
        MotionParallaxManager.shared.stopAllImmediately()
        syncStreamTask?.cancel()
        syncStreamTask = nil
        disconnectBannerTask?.cancel()
        disconnectBannerTask = nil
        for (_, task) in runStreamTasks { task.cancel() }
        runStreamTasks.removeAll()
        runStreamTaskIDs.removeAll()
    }

    // MARK: - Sync Event Stream (`GET /v1/sync/events`)

    private func startSyncEventStream() {
        syncStreamTask?.cancel()
        guard let client = apiClient else { return }
        let expectedGen = sessionGeneration

        syncStreamTask = Task { [weak self] in
            var backoffSeconds: UInt64 = 1
            while !Task.isCancelled {
                // Re-read the latest sync event ID on every reconnect attempt (P1-1).
                let currentState = await MainActor.run { () -> (isValid: Bool, lastID: String?) in
                    guard let self, self.sessionGeneration == expectedGen else { return (false, nil) }
                    return (true, self.lastSyncEventID)
                }
                guard currentState.isValid else { return }
                do {
                    let stream = try await client.streamSyncEvents(lastEventID: currentState.lastID)
                    let stillValid = await MainActor.run { () -> Bool in
                        guard let self, self.sessionGeneration == expectedGen else { return false }
                        self.disconnectBannerTask?.cancel()
                        if self.connectionBanner == .reconnecting {
                            self.connectionBanner = .hidden
                        }
                        return true
                    }
                    guard stillValid else { return }
                    backoffSeconds = 1

                    for try await event in stream {
                        if Task.isCancelled { break }
                        let handled = await MainActor.run { () -> Bool in
                            guard let self, self.sessionGeneration == expectedGen else { return false }
                            if let id = event.id, !id.isEmpty {
                                self.lastSyncEventID = id
                            }
                            self.handleRawSyncSSEEvent(event)
                            return true
                        }
                        if !handled { return }
                    }
                } catch FairyAPIError.unauthorized {
                    await MainActor.run { [weak self] in
                        guard let self, self.sessionGeneration == expectedGen else { return }
                        Task { await self.performLocalCleanupOnAuthFailure() }
                    }
                    return
                } catch {
                    if Task.isCancelled { return }
                    await MainActor.run {
                        guard let self, self.sessionGeneration == expectedGen else { return }
                        self.scheduleDisconnectBannerIfStillDisconnected()
                    }
                }

                try? await Task.sleep(nanoseconds: backoffSeconds * 1_000_000_000)
                backoffSeconds = min(backoffSeconds * 2, 16)
            }
        }
    }

    private func scheduleDisconnectBannerIfStillDisconnected() {
        disconnectBannerTask?.cancel()
        disconnectBannerTask = Task { [weak self] in
            try? await Task.sleep(nanoseconds: 2_000_000_000)
            guard !Task.isCancelled else { return }
            await MainActor.run {
                self?.connectionBanner = .reconnecting
            }
        }
    }

    /// Publicly testable entry point for handling an incoming `/v1/sync/events` SSE payload.
    public func handleRawSyncSSEEvent(_ sse: SSEEvent) {
        guard let data = sse.data.data(using: .utf8),
              let envelope = try? FairyJSON.decoder.decode(SyncEventEnvelope.self, from: data) else {
            return
        }
        if let seq = envelope.changeSeq {
            latestChangeSeq = max(latestChangeSeq, seq)
        }

        switch envelope.event {
        case .desktopDevicesChanged:
            if let decoded = try? envelope.data?.decode(DesktopDevicesChangedEventData.self) {
                onlineDesktopDevices = decoded.devices
            } else {
                Task { await refreshOnlineDesktopDevices() }
            }

        case .messageCreated:
            if let decoded = try? envelope.data?.decode(MessageCreatedEventData.self) {
                applyIncomingSyncedMessageSafely(decoded.message, botID: decoded.botID)
            }
            Task { await refreshBotsAndSections() }

        case .approvalUpdated:
            if let decoded = try? envelope.data?.decode(ApprovalUpdatedEventData.self) {
                applyIncomingApprovalUpdate(decoded.approval, botID: decoded.botID)
            }

        case .questionUpdated:
            if let decoded = try? envelope.data?.decode(QuestionUpdatedEventData.self) {
                applyIncomingQuestionUpdate(decoded.question, botID: decoded.botID)
            }

        case .browserHandoffUpdated, .browserHandoffRequired, .browserHandoffResolved:
            if let decoded = try? envelope.data?.decode(BrowserHandoffUpdatedEventData.self) {
                applyIncomingBrowserHandoffUpdate(decoded.handoff, botID: decoded.botID)
            } else if let direct = try? envelope.data?.decode(BrowserHandoffDTO.self) {
                applyIncomingBrowserHandoffUpdate(direct, botID: direct.botID)
            }

        case .runFinished:
            if let decoded = try? envelope.data?.decode(RunFinishedEventData.self) {
                runStreamTasks[decoded.botID]?.cancel()
                runStreamTasks.removeValue(forKey: decoded.botID)
                runStreamTaskIDs.removeValue(forKey: decoded.botID)
                let key = Self.runStreamKey(botID: decoded.botID, runID: decoded.runID)
                runLastEventIDByKey.removeValue(forKey: key)
                runActiveMessageIDByKey.removeValue(forKey: key)
                updateMoodSignals(for: decoded.botID)
            }
            Task { await refreshBotsAndSections() }

        case .botUpdated, .botSectionUpdated, .runStarted, .scheduleUpdated, .scheduleTriggered:
            Task { await refreshBotsAndSections() }

        case .connectionUpdated:
            NotificationCenter.default.post(name: Notification.Name("FairyConnectionsDidUpdate"), object: nil)

        case .emailAutomationUpdated:
            var userInfo: [AnyHashable: Any] = [:]
            if let decoded = try? envelope.data?.decode(EmailAutomationUpdatedEventData.self) {
                if !decoded.botID.isEmpty {
                    userInfo["bot_id"] = decoded.botID
                }
                if !decoded.automationID.isEmpty {
                    userInfo["automation_id"] = decoded.automationID
                }
            }
            NotificationCenter.default.post(
                name: Notification.Name("FairyEmailAutomationsDidUpdate"),
                object: nil,
                userInfo: userInfo.isEmpty ? nil : userInfo
            )

        case .botSkillsUpdated:
            var userInfo: [AnyHashable: Any] = [:]
            if let decoded = try? envelope.data?.decode(BotSkillsUpdatedEventData.self) {
                if !decoded.botID.isEmpty {
                    userInfo["bot_id"] = decoded.botID
                }
                if !decoded.skillID.isEmpty {
                    userInfo["skill_id"] = decoded.skillID
                }
                if !decoded.op.rawValue.isEmpty {
                    userInfo["op"] = decoded.op.rawValue
                }
            }
            NotificationCenter.default.post(
                name: Notification.Name("FairyBotSkillsDidUpdate"),
                object: nil,
                userInfo: userInfo.isEmpty ? nil : userInfo
            )

        case .accountRevoked:
            Task { await performLocalCleanupOnAuthFailure() }

        case .userUpdated:
            let expectedGen = sessionGeneration
            Task { [weak self] in
                guard let self, let me = try? await self.apiClient?.getMe() else { return }
                guard self.sessionGeneration == expectedGen else { return }
                self.currentUser = me.user
                self.authenticatedUserID = me.user.id
                self.activeModelSupportsVision = me.activeModelSupportsVision
            }

        default:
            break
        }
    }

    /// Serializes per-bot disk cache read-merge-write operations in strict FIFO order and fences every
    /// suspension point with `sessionGeneration` + `effectiveUserID` (R2-P1-1).
    private func enqueueBotCacheMerge(
        botID: String,
        userID: String,
        expectedGen: UInt64,
        operation: @escaping @MainActor () async -> Void
    ) {
        let previous = botCacheMergeTails[botID]
        let opID = UUID()
        botCacheMergeTailIDs[botID] = opID
        let next = Task { @MainActor [weak self] in
            await previous?.value
            defer {
                if let self, self.botCacheMergeTailIDs[botID] == opID {
                    self.botCacheMergeTails.removeValue(forKey: botID)
                    self.botCacheMergeTailIDs.removeValue(forKey: botID)
                }
            }
            guard !Task.isCancelled,
                  let self,
                  self.isSessionActive(generation: expectedGen, userID: userID) else {
                return
            }
            await operation()
        }
        botCacheMergeTails[botID] = next
    }

    /// Merges an incoming synced message without ever overwriting a full disk cache with a 1-message ledger (P0-2)
    /// and serializes concurrent merges per `botID` with `sessionGeneration` fencing (R2-P1-1).
    private func applyIncomingSyncedMessageSafely(_ message: MessageDTO, botID: String) {
        guard let userID = effectiveUserID else { return }
        let expectedGen = sessionGeneration

        if loadedBotIDs.contains(botID) {
            var ledger = ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
            ledger.applySyncedMessage(message)
            ledgersByBotID[botID] = ledger
            updateMoodSignals(for: botID)
            let fallbackSnapshot = ledger.orderedMessages

            enqueueBotCacheMerge(botID: botID, userID: userID, expectedGen: expectedGen) { [weak self] in
                guard let self else { return }
                _ = try? await self.sendOutbox?.reconcileWithServerMessages([message])
                guard !Task.isCancelled, self.isSessionActive(generation: expectedGen, userID: userID) else { return }
                let snapshot = self.ledgersByBotID[botID]?.orderedMessages ?? fallbackSnapshot
                try? await self.threadCache.save(userID: userID, botID: botID, messages: snapshot)
            }
        } else {
            enqueueBotCacheMerge(botID: botID, userID: userID, expectedGen: expectedGen) { [weak self] in
                guard let self else { return }
                _ = try? await self.sendOutbox?.reconcileWithServerMessages([message])
                guard !Task.isCancelled, self.isSessionActive(generation: expectedGen, userID: userID) else { return }

                let existingDisk = await self.threadCache.load(userID: userID, botID: botID) ?? []
                guard !Task.isCancelled, self.isSessionActive(generation: expectedGen, userID: userID) else { return }

                if self.loadedBotIDs.contains(botID) {
                    var live = self.ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
                    live.applySyncedMessage(message)
                    self.ledgersByBotID[botID] = live
                    self.updateMoodSignals(for: botID)
                    try? await self.threadCache.save(userID: userID, botID: botID, messages: live.orderedMessages)
                } else {
                    var merged = ThreadLedger(botID: botID, initialMessages: existingDisk, hasMoreBefore: true)
                    merged.applySyncedMessage(message)
                    try? await self.threadCache.save(userID: userID, botID: botID, messages: merged.orderedMessages)
                }
            }
        }
    }

    private func applyIncomingApprovalUpdate(_ approval: ToolApprovalDTO, botID: String?) {
        let resolvedBotID = botID ?? findLoadedBotID(containingMessageID: approval.messageID)
        guard let targetBotID = resolvedBotID, loadedBotIDs.contains(targetBotID) || ledgersByBotID[targetBotID] != nil else {
            return
        }
        var ledger = ledgersByBotID[targetBotID] ?? ThreadLedger(botID: targetBotID)
        ledger.applyApprovalUpdate(approval)
        ledgersByBotID[targetBotID] = ledger
        updateMoodSignals(for: targetBotID)
    }

    private func applyIncomingQuestionUpdate(_ question: QuestionDTO, botID: String?) {
        let resolvedBotID = botID ?? findLoadedBotID(containingMessageID: question.messageID)
        guard let targetBotID = resolvedBotID, loadedBotIDs.contains(targetBotID) || ledgersByBotID[targetBotID] != nil else {
            return
        }
        var ledger = ledgersByBotID[targetBotID] ?? ThreadLedger(botID: targetBotID)
        ledger.applyQuestionUpdate(question)
        ledgersByBotID[targetBotID] = ledger
        updateMoodSignals(for: targetBotID)
    }

    private func applyIncomingBrowserHandoffUpdate(_ handoff: BrowserHandoffDTO, botID: String?) {
        let resolvedBotID = (botID?.isEmpty == false ? botID : nil)
            ?? (!handoff.botID.isEmpty ? handoff.botID : nil)
            ?? findLoadedBotID(containingMessageID: handoff.messageID)
        guard let targetBotID = resolvedBotID, loadedBotIDs.contains(targetBotID) || ledgersByBotID[targetBotID] != nil else {
            return
        }
        var ledger = ledgersByBotID[targetBotID] ?? ThreadLedger(botID: targetBotID)
        ledger.applyBrowserHandoffUpdate(handoff)
        ledgersByBotID[targetBotID] = ledger
        updateMoodSignals(for: targetBotID)
    }

    private func findLoadedBotID(containingMessageID messageID: String) -> String? {
        for (botID, ledger) in ledgersByBotID {
            if ledger.messagesByKey.values.contains(where: { $0.id == messageID }) {
                return botID
            }
        }
        return nil
    }

    /// Applies one `SyncEventDTO` from `/v1/sync/changes`. Returns `true` when bot/section metadata must be refreshed.
    private func applySyncChangeEvent(_ event: SyncEventDTO) async -> Bool {
        switch event.entityType {
        case .bot, .botSection:
            return true
        case .userState:
            let expectedGen = sessionGeneration
            if let me = try? await apiClient?.getMe() {
                guard sessionGeneration == expectedGen else { return false }
                currentUser = me.user
                authenticatedUserID = me.user.id
                activeModelSupportsVision = me.activeModelSupportsVision
            }
            return false
        case .message:
            if let msg = try? event.payload?.decode(MessageDTO.self) {
                applyIncomingSyncedMessageSafely(msg, botID: msg.botID)
            }
            return false
        case .approval:
            if let approval = try? event.payload?.decode(ToolApprovalDTO.self) {
                applyIncomingApprovalUpdate(approval, botID: nil)
            }
            return false
        case .question:
            if let question = try? event.payload?.decode(QuestionDTO.self) {
                applyIncomingQuestionUpdate(question, botID: nil)
            }
            return false
        case .browserHandoff:
            if let handoff = try? event.payload?.decode(BrowserHandoffDTO.self) {
                applyIncomingBrowserHandoffUpdate(handoff, botID: handoff.botID)
            }
            return false
        case .skill:
            var userInfo: [AnyHashable: Any] = [:]
            if let decoded = try? event.payload?.decode(BotSkillsUpdatedEventData.self), !decoded.botID.isEmpty {
                userInfo["bot_id"] = decoded.botID
            }
            NotificationCenter.default.post(
                name: Notification.Name("FairyBotSkillsDidUpdate"),
                object: nil,
                userInfo: userInfo.isEmpty ? nil : userInfo
            )
            return false
        case .unknown(let raw) where raw.lowercased().contains("run"):
            return true
        default:
            return false
        }
    }

    // MARK: - Bots, Sections & Desktop Devices

    public func refreshBotsAndSections() async {
        guard let client = apiClient else { return }
        let expectedGen = sessionGeneration
        do {
            async let botsResp = client.listBots()
            async let sectionsResp = client.listBotSections()
            let (b, s) = try await (botsResp, sectionsResp)
            guard sessionGeneration == expectedGen else { return }
            bots = b.bots
            sections = s.sections
            _ = resolveActiveBotID()
            syncAppBadgeCount()
        } catch FairyAPIError.unauthorized {
            guard sessionGeneration == expectedGen else { return }
            await performLocalCleanupOnAuthFailure()
        } catch {
            // Retain last known list when offline.
        }
    }

    public func refreshConnectedOAuthApps() async {
        guard let client = apiClient else { return }
        let expectedGen = sessionGeneration
        if let overview = try? await client.getConnectionsOverview() {
            guard sessionGeneration == expectedGen else { return }
            let connected = overview.oauthConnectors.filter { $0.status == .connected }
            connectedOAuthApps = connected
            for app in connected.prefix(3) {
                if let iconURL = app.iconURL, !iconURL.isEmpty {
                    _ = await ConnectorIconCache.shared.loadIcon(urlPath: iconURL, client: client)
                }
            }
        }
    }

    public func createBotSection(name: String) async throws -> BotSectionDTO {
        let client = try ensureAPIClient()
        let expectedGen = sessionGeneration
        let created = try await client.createBotSection(name: name)
        guard sessionGeneration == expectedGen else { return created }
        await refreshBotsAndSections()
        return created
    }

    public func markAllBotsRead() async {
        let unreadBots = bots.filter { $0.unreadCount > 0 || $0.lastMessageSeq > $0.lastReadSeq }
        for bot in unreadBots {
            await markBotRead(bot)
        }
    }

    /// Restores a cold/archived memory with per-ID in-flight deduplication.
    @discardableResult
    public func restoreMemory(id: String, version: Int) async throws -> MemoryDTO? {
        guard !restoringMemoryIDs.contains(id) else { return nil }
        let client = try ensureAPIClient()
        restoringMemoryIDs.insert(id)
        defer { restoringMemoryIDs.remove(id) }
        return try await client.restoreMemory(id: id, version: version)
    }

    public func isRestoringMemory(id: String) -> Bool {
        restoringMemoryIDs.contains(id)
    }

    public func refreshOnlineDesktopDevices() async {
        guard let client = apiClient else { return }
        let expectedGen = sessionGeneration
        if let resp = try? await client.listOnlineDesktopDevices() {
            guard sessionGeneration == expectedGen else { return }
            onlineDesktopDevices = resp.devices
        }
    }

    public func createBot(name: String, shape: BotAvatarShape, color: BotAvatarColorID) async throws -> BotDTO {
        let client = try ensureAPIClient()
        let expectedGen = sessionGeneration
        let created = try await client.createBot(
            CreateBotRequest(name: name, avatarIcon: shape.rawValue, avatarColor: color.rawValue)
        )
        guard sessionGeneration == expectedGen else { return created }
        await refreshBotsAndSections()
        return created
    }

    /// Serializes per-bot `PATCH /v1/bots/{id}` mutations in strict FIFO order.
    /// Checks `Task.isCancelled` and `sessionGeneration` after awaiting predecessor so logout cancellation never sends stale PATCHes (P0-3, R2-P1-1).
    public func enqueueBotUpdate(botID: String, request: UpdateBotRequest, onComplete: (@MainActor (BotDTO?) -> Void)? = nil) {
        let previous = botUpdateTails[botID]
        let expectedGen = sessionGeneration
        let next = Task { @MainActor [weak self] in
            await previous?.value
            guard !Task.isCancelled,
                  let self,
                  self.sessionGeneration == expectedGen,
                  let client = self.apiClient else {
                onComplete?(nil)
                return
            }
            let updated = try? await client.updateBot(id: botID, request)
            guard !Task.isCancelled, self.sessionGeneration == expectedGen else {
                onComplete?(nil)
                return
            }
            if let updated {
                if let idx = self.bots.firstIndex(where: { $0.id == updated.id }) {
                    self.bots[idx] = updated
                }
            }
            onComplete?(updated)
        }
        botUpdateTails[botID] = next
    }

    public func deleteBot(id: String) async throws {
        let client = try ensureAPIClient()
        let expectedGen = sessionGeneration
        _ = try await client.deleteBot(id: id)
        guard sessionGeneration == expectedGen else { return }
        runStreamTasks[id]?.cancel()
        runStreamTasks.removeValue(forKey: id)
        runStreamTaskIDs.removeValue(forKey: id)
        let prefix = "\(id):"
        runLastEventIDByKey = runLastEventIDByKey.filter { !$0.key.hasPrefix(prefix) }
        runActiveMessageIDByKey = runActiveMessageIDByKey.filter { !$0.key.hasPrefix(prefix) }
        botCacheMergeTails[id]?.cancel()
        botCacheMergeTails.removeValue(forKey: id)
        botCacheMergeTailIDs.removeValue(forKey: id)
        loadedBotIDs.remove(id)
        bots.removeAll { $0.id == id }
        ledgersByBotID.removeValue(forKey: id)
        draftsByBotID.removeValue(forKey: id)
        if activeBotID == id {
            activeBotID = nil
            _ = resolveActiveBotID()
        }
        if let uid = effectiveUserID {
            await threadCache.remove(userID: uid, botID: id)
        }
        syncAppBadgeCount()
    }

    public func togglePinBot(_ bot: BotDTO) async {
        guard let client = apiClient else { return }
        let expectedGen = sessionGeneration
        if let resp = try? await client.organizeBot(id: bot.id, OrganizeBotRequest(isPinned: !bot.isPinned)) {
            guard sessionGeneration == expectedGen else { return }
            bots = resp.bots
        }
    }

    public func moveBot(_ bot: BotDTO, toSectionID sectionID: String?) async {
        guard let client = apiClient else { return }
        let expectedGen = sessionGeneration
        let req = OrganizeBotRequest(
            sectionID: sectionID,
            clearSection: sectionID == nil ? true : nil
        )
        if let resp = try? await client.organizeBot(id: bot.id, req) {
            guard sessionGeneration == expectedGen else { return }
            bots = resp.bots
        }
    }

    public func markBotRead(_ bot: BotDTO) async {
        guard let client = apiClient, bot.lastMessageSeq > bot.lastReadSeq else { return }
        let expectedGen = sessionGeneration
        if let updated = try? await client.markBotRead(id: bot.id, lastReadSeq: bot.lastMessageSeq) {
            guard sessionGeneration == expectedGen else { return }
            if let idx = bots.firstIndex(where: { $0.id == updated.id }) {
                bots[idx] = updated
            }
            syncAppBadgeCount()
        }
    }

    // MARK: - Chat Messaging & Run Streaming

    public func loadInitialMessages(for botID: String, aroundSeq: Int64? = nil) async {
        guard let userID = effectiveUserID else { return }
        let expectedGen = sessionGeneration

        // Wait for any in-flight per-bot disk cache merges before hydrating from disk (R2-P1-1).
        await botCacheMergeTails[botID]?.value
        guard isSessionActive(generation: expectedGen, userID: userID) else { return }

        // Tier 1: zero-I/O RAM hot cache hit for instant first frame (INV-1),
        // merging safely with any concurrent optimistic/SSE writes (P0-2).
        if aroundSeq == nil, !loadedBotIDs.contains(botID) {
            if let hot = threadCache.hotMessages(userID: userID, botID: botID) {
                mergeCachedHistory(hot, into: botID)
                loadedBotIDs.insert(botID)
            } else if let disk = await threadCache.load(userID: userID, botID: botID) {
                guard isSessionActive(generation: expectedGen, userID: userID) else { return }
                mergeCachedHistory(disk, into: botID)
                loadedBotIDs.insert(botID)
            }
        }

        guard isSessionActive(generation: expectedGen, userID: userID),
              let client = apiClient else { return }
        var ledger = ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
        let ticket = ledger.issueFetchTicket()
        ledgersByBotID[botID] = ledger

        do {
            let resp = try await client.listMessages(botID: botID, aroundSeq: aroundSeq, limit: 60)
            guard isSessionActive(generation: expectedGen, userID: userID) else { return }
            var current = ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
            current.applySnapshot(resp.messages, ticket: ticket, hasMoreBefore: resp.hasMoreBefore)
            ledgersByBotID[botID] = current
            if aroundSeq == nil {
                loadedBotIDs.insert(botID)
            }
            updateMoodSignals(for: botID)
            if aroundSeq == nil {
                let snapshot = current.orderedMessages
                try? await threadCache.save(userID: userID, botID: botID, messages: snapshot)
                guard isSessionActive(generation: expectedGen, userID: userID) else { return }
            }
            if let bot = bots.first(where: { $0.id == botID }),
               let runID = bot.activeRunID, !runID.isEmpty {
                attachRunStream(botID: botID, runID: runID)
            }
            if let maxSeq = resp.messages.map(\.seq).max(), maxSeq > 0 {
                _ = try? await client.markBotRead(id: botID, lastReadSeq: maxSeq)
                guard isSessionActive(generation: expectedGen, userID: userID) else { return }
                await refreshBotsAndSections()
            }
        } catch {
            // Retain cached messages when offline.
        }
    }

    /// Merges disk/hot cache messages into `ledgersByBotID[botID]` without clobbering concurrent live writes.
    private func mergeCachedHistory(_ cached: [MessageDTO], into botID: String) {
        if var existing = ledgersByBotID[botID] {
            existing.prependOlderPage(cached, hasMoreBefore: true)
            ledgersByBotID[botID] = existing
        } else {
            ledgersByBotID[botID] = ThreadLedger(botID: botID, initialMessages: cached, hasMoreBefore: true)
        }
    }

    public func loadOlderMessages(for botID: String) async -> Int {
        guard let userID = effectiveUserID,
              let client = apiClient,
              let ledger = ledgersByBotID[botID],
              ledger.hasMoreBefore,
              let oldestSeq = ledger.oldestPersistedSeq else {
            return 0
        }
        let expectedGen = sessionGeneration
        do {
            let resp = try await client.listMessages(botID: botID, beforeSeq: oldestSeq, limit: 50)
            guard isSessionActive(generation: expectedGen, userID: userID) else { return 0 }
            var current = ledgersByBotID[botID] ?? ledger
            let beforeCount = current.orderedMessages.count
            current.prependOlderPage(resp.messages, hasMoreBefore: resp.hasMoreBefore)
            ledgersByBotID[botID] = current
            return max(0, current.orderedMessages.count - beforeCount)
        } catch {
            return 0
        }
    }

    public func sendMessage(
        botID: String,
        text: String,
        attachments: [AttachmentDTO] = [],
        replyTo: QuoteReplyPreviewDTO? = nil,
        existingClientMsgID: String? = nil
    ) async -> Bool {
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard (!trimmed.isEmpty || !attachments.isEmpty), let userID = effectiveUserID else { return false }
        let expectedGen = sessionGeneration

        let clientMsgID = existingClientMsgID ?? UUID().uuidString
        let targetDevice = desktopRouting.targetClientInstanceID(onlineDevices: onlineDesktopDevices)
        let attachmentIDs = attachments.map(\.id)

        // Immediately record optimistic message in ThreadLedger and persistent SendOutbox (INV-2 & INV-3).
        let optimistic = MessageDTO(
            id: "local-\(clientMsgID)",
            botID: botID,
            userID: userID,
            seq: 0,
            clientMsgID: clientMsgID,
            role: .user,
            content: trimmed,
            status: .completed,
            replyToMessageID: replyTo?.messageID,
            replyToPreview: replyTo,
            attachments: attachments.isEmpty ? nil : attachments
        )
        var ledger = ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
        ledger.recordOptimisticUserMessage(optimistic)
        ledgersByBotID[botID] = ledger

        if let outbox = sendOutbox {
            if existingClientMsgID != nil {
                _ = try? await outbox.prepareRetry(clientMsgID: clientMsgID)
            } else {
                _ = try? await outbox.enqueue(
                    botID: botID,
                    text: trimmed,
                    attachmentIDs: attachmentIDs,
                    replyToMessageID: replyTo?.messageID,
                    targetClientInstanceID: targetDevice,
                    clientMsgID: clientMsgID
                )
                _ = try? await outbox.markSending(clientMsgID: clientMsgID)
            }
            guard isSessionActive(generation: expectedGen, userID: userID) else { return false }
        }

        guard let client = apiClient else {
            markLocalMessageFailed(
                botID: botID,
                clientMsgID: clientMsgID,
                error: FairyL10n.string("session.error.not_connected", locale: resolvedBundleCode)
            )
            return false
        }

        do {
            let req = SendMessageRequest(
                clientMsgID: clientMsgID,
                content: trimmed,
                replyToMessageID: replyTo?.messageID,
                attachmentIDs: attachmentIDs.isEmpty ? nil : attachmentIDs,
                targetClientInstanceID: targetDevice
            )
            let resp = try await client.sendMessage(botID: botID, req)
            guard isSessionActive(generation: expectedGen, userID: userID) else { return false }
            _ = try? await sendOutbox?.confirmSent(clientMsgID: clientMsgID)
            guard isSessionActive(generation: expectedGen, userID: userID) else { return false }

            var updatedLedger = ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
            updatedLedger.applySendResponse(resp)
            ledgersByBotID[botID] = updatedLedger
            if loadedBotIDs.contains(botID) {
                let snapshot = updatedLedger.orderedMessages
                try? await threadCache.save(userID: userID, botID: botID, messages: snapshot)
                guard isSessionActive(generation: expectedGen, userID: userID) else { return false }
            }

            if !resp.runID.isEmpty {
                attachRunStream(botID: botID, runID: resp.runID)
            }
            updateMoodSignals(for: botID)
            return true
        } catch {
            guard isSessionActive(generation: expectedGen, userID: userID) else { return false }
            markLocalMessageFailed(botID: botID, clientMsgID: clientMsgID, error: error.localizedDescription)
            return false
        }
    }

    private func markLocalMessageFailed(botID: String, clientMsgID: String, error: String) {
        Task {
            _ = try? await sendOutbox?.markFailed(clientMsgID: clientMsgID, error: error)
        }
        guard var ledger = ledgersByBotID[botID] else { return }
        let key = RowKeys.clientKey(clientMsgID)
        if var msg = ledger.messagesByKey[key] {
            msg.status = .failed
            ledger.recordOptimisticUserMessage(msg)
            ledgersByBotID[botID] = ledger
        }
    }

    public func stopActiveRun(for botID: String) async {
        guard let client = apiClient, let runID = ledgersByBotID[botID]?.activeRunID else { return }
        let expectedGen = sessionGeneration
        let streamKey = Self.runStreamKey(botID: botID, runID: runID)
        runStreamTasks[botID]?.cancel()
        runStreamTasks.removeValue(forKey: botID)
        runStreamTaskIDs.removeValue(forKey: botID)
        runLastEventIDByKey.removeValue(forKey: streamKey)
        runActiveMessageIDByKey.removeValue(forKey: streamKey)
        if let resp = try? await client.stopRun(runID: runID) {
            guard sessionGeneration == expectedGen else { return }
            var ledger = ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
            ledger.applyRunStopped(runID: runID, payload: SSEStoppedPayload(emptyCanceled: resp.emptyCanceled))
            ledgersByBotID[botID] = ledger
            updateMoodSignals(for: botID)
        }
    }

    /// Attaches a live SSE run stream with `Last-Event-ID` persistence, pre-switch `StreamPacer.flush()`
    /// isolation across V2.11 multi-bubbles, bounded reconnect backoff, active-message reuse on resume,
    /// `sessionGeneration` fencing, and task-identity cleanup (P0-1, R2-P1-1, R2-P2-5).
    public func attachRunStream(
        botID: String,
        runID: String,
        maxAttempts: Int = 4,
        baseBackoffNanoseconds: UInt64 = 500_000_000
    ) {
        guard let client = apiClient else { return }
        let streamKey = Self.runStreamKey(botID: botID, runID: runID)
        let taskID = UUID()
        let expectedGen = sessionGeneration

        let existingStreamingMessageID: String? = runActiveMessageIDByKey[streamKey]
            ?? ledgersByBotID[botID]?.orderedMessages.last(where: {
                $0.role == .assistant && $0.runID == runID && $0.status == .streaming
            })?.id
        let initialMessageID = existingStreamingMessageID ?? "run-\(runID)"
        runActiveMessageIDByKey[streamKey] = initialMessageID

        runStreamTasks[botID]?.cancel()
        runStreamTaskIDs[botID] = taskID

        runStreamTasks[botID] = Task { @MainActor [weak self] in
            guard let self else { return }
            defer {
                if self.runStreamTaskIDs[botID] == taskID {
                    self.runStreamTasks.removeValue(forKey: botID)
                    self.runStreamTaskIDs.removeValue(forKey: botID)
                }
            }

            @MainActor
            final class ActiveMessageHolder {
                var id: String
                init(_ id: String) { self.id = id }
            }
            let activeMessage = ActiveMessageHolder(initialMessageID)

            let pacer = StreamPacer(intervalSeconds: 0.033) { [weak self] coalesced in
                await MainActor.run {
                    guard let self, self.sessionGeneration == expectedGen else { return }
                    var ledger = self.ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
                    ledger.applyStreamDelta(
                        runID: runID,
                        messageID: activeMessage.id,
                        deltaText: coalesced,
                        userID: self.effectiveUserID ?? ""
                    )
                    self.ledgersByBotID[botID] = ledger
                    self.updateMoodSignals(for: botID)
                }
            }

            var attempt = 0
            var terminatedCleanly = false

            while !Task.isCancelled && self.sessionGeneration == expectedGen && attempt < max(1, maxAttempts) {
                attempt += 1
                let resumeEventID = self.runLastEventIDByKey[streamKey]
                do {
                    let stream = try await client.streamRun(runID: runID, lastEventID: resumeEventID)
                    guard !Task.isCancelled, self.sessionGeneration == expectedGen else { return }
                    for try await event in stream {
                        if Task.isCancelled || self.sessionGeneration != expectedGen { break }
                        if let id = event.id, !id.isEmpty {
                            self.runLastEventIDByKey[streamKey] = id
                        }
                        guard let data = event.data.data(using: .utf8),
                              let env = try? FairyJSON.decoder.decode(RunSSEEnvelope.self, from: data) else {
                            continue
                        }

                        switch env.event {
                        case .delta:
                            if let payload = try? env.decodeData(SSEDeltaPayload.self) {
                                await pacer.push(payload.text)
                            }
                        case .status:
                            if let payload = try? env.decodeData(SSEStatusPayload.self) {
                                // Flush previous bubble's buffered deltas BEFORE switching activeMessage.id!
                                if payload.messageID != activeMessage.id {
                                    await pacer.flush()
                                    guard !Task.isCancelled, self.sessionGeneration == expectedGen else { return }
                                    activeMessage.id = payload.messageID
                                    self.runActiveMessageIDByKey[streamKey] = payload.messageID
                                }
                                var ledger = self.ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
                                ledger.applyStreamStatus(runID: runID, messageID: payload.messageID, text: payload.text)
                                self.ledgersByBotID[botID] = ledger
                                self.updateMoodSignals(for: botID)
                            }
                        case .messageBubble:
                            await pacer.flush()
                            guard !Task.isCancelled, self.sessionGeneration == expectedGen else { return }
                            if let payload = try? env.decodeData(SSEMessageBubblePayload.self) {
                                activeMessage.id = payload.message.id
                                self.runActiveMessageIDByKey[streamKey] = payload.message.id
                                var ledger = self.ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
                                ledger.applyMessageBubble(payload)
                                self.ledgersByBotID[botID] = ledger
                                self.updateMoodSignals(for: botID)
                            }
                        case .approvalRequired:
                            await pacer.flush()
                            guard !Task.isCancelled, self.sessionGeneration == expectedGen else { return }
                            if let payload = try? env.decodeData(SSEApprovalRequiredPayload.self),
                               let approval = payload.approval {
                                var ledger = self.ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
                                ledger.applyApprovalUpdate(approval)
                                self.ledgersByBotID[botID] = ledger
                                self.updateMoodSignals(for: botID)
                            }
                        case .questionRequired:
                            await pacer.flush()
                            guard !Task.isCancelled, self.sessionGeneration == expectedGen else { return }
                            if let payload = try? env.decodeData(SSEQuestionRequiredPayload.self),
                               let question = payload.question {
                                var ledger = self.ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
                                ledger.applyQuestionUpdate(question)
                                self.ledgersByBotID[botID] = ledger
                                self.updateMoodSignals(for: botID)
                            }
                        case .browserHandoffRequired, .browserHandoffUpdated, .browserHandoffResolved:
                            await pacer.flush()
                            guard !Task.isCancelled, self.sessionGeneration == expectedGen else { return }
                            if let payload = try? env.decodeData(SSEBrowserHandoffRequiredPayload.self),
                               let handoff = payload.handoff {
                                var ledger = self.ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
                                ledger.applyBrowserHandoffUpdate(handoff)
                                self.ledgersByBotID[botID] = ledger
                                self.updateMoodSignals(for: botID)
                            } else if let updated = try? env.decodeData(BrowserHandoffUpdatedEventData.self) {
                                let targetBotID = updated.botID.isEmpty ? botID : updated.botID
                                var ledger = self.ledgersByBotID[targetBotID] ?? ThreadLedger(botID: targetBotID)
                                ledger.applyBrowserHandoffUpdate(updated.handoff)
                                self.ledgersByBotID[targetBotID] = ledger
                                self.updateMoodSignals(for: targetBotID)
                            } else if let direct = try? env.decodeData(BrowserHandoffDTO.self) {
                                var ledger = self.ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
                                ledger.applyBrowserHandoffUpdate(direct)
                                self.ledgersByBotID[botID] = ledger
                                self.updateMoodSignals(for: botID)
                            }
                        case .uiBlockAdded:
                            if let payload = try? env.decodeData(SSEUIBlockAddedPayload.self) {
                                let msgID = payload.messageID ?? activeMessage.id
                                var ledger = self.ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
                                ledger.applyUIBlock(payload.block, messageID: msgID)
                                self.ledgersByBotID[botID] = ledger
                            }
                        case .todoUpdated:
                            // Todo checklist UI removed; safely ignore legacy SSE frames.
                            break
                        case .done:
                            await pacer.flush()
                            guard !Task.isCancelled, self.sessionGeneration == expectedGen else { return }
                            if let payload = try? env.decodeData(SSEDonePayload.self) {
                                var ledger = self.ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
                                ledger.applyRunDone(runID: runID, payload: payload)
                                self.ledgersByBotID[botID] = ledger
                                self.updateMoodSignals(for: botID)
                                if let uid = self.effectiveUserID, self.loadedBotIDs.contains(botID) {
                                    let msgs = ledger.orderedMessages
                                    self.enqueueBotCacheMerge(botID: botID, userID: uid, expectedGen: expectedGen) { [weak self] in
                                        guard let self else { return }
                                        try? await self.threadCache.save(userID: uid, botID: botID, messages: msgs)
                                    }
                                }
                            }
                            self.runLastEventIDByKey.removeValue(forKey: streamKey)
                            self.runActiveMessageIDByKey.removeValue(forKey: streamKey)
                            terminatedCleanly = true
                            return
                        case .stopped:
                            await pacer.flush()
                            guard !Task.isCancelled, self.sessionGeneration == expectedGen else { return }
                            if let payload = try? env.decodeData(SSEStoppedPayload.self) {
                                var ledger = self.ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
                                ledger.applyRunStopped(runID: runID, payload: payload)
                                self.ledgersByBotID[botID] = ledger
                                self.updateMoodSignals(for: botID)
                            }
                            self.runLastEventIDByKey.removeValue(forKey: streamKey)
                            self.runActiveMessageIDByKey.removeValue(forKey: streamKey)
                            terminatedCleanly = true
                            return
                        case .error:
                            await pacer.flush()
                            guard !Task.isCancelled, self.sessionGeneration == expectedGen else { return }
                            var ledger = self.ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
                            ledger.applyRunError(runID: runID)
                            self.ledgersByBotID[botID] = ledger
                            self.updateMoodSignals(for: botID)
                            self.runLastEventIDByKey.removeValue(forKey: streamKey)
                            self.runActiveMessageIDByKey.removeValue(forKey: streamKey)
                            terminatedCleanly = true
                            return
                        default:
                            break
                        }
                    }

                    if Task.isCancelled || self.sessionGeneration != expectedGen { return }
                } catch FairyAPIError.unauthorized {
                    guard self.sessionGeneration == expectedGen else { return }
                    await self.performLocalCleanupOnAuthFailure()
                    return
                } catch {
                    if Task.isCancelled || self.sessionGeneration != expectedGen { return }
                    if let apiErr = error as? FairyAPIError,
                       let code = apiErr.statusCode,
                       (400..<500).contains(code) {
                        break
                    }
                }

                if attempt < maxAttempts && !Task.isCancelled && self.sessionGeneration == expectedGen {
                    let shift = min(attempt - 1, 4)
                    let delayNs = baseBackoffNanoseconds * UInt64(1 << shift)
                    if delayNs > 0 {
                        try? await Task.sleep(nanoseconds: delayNs)
                    }
                }
            }

            if !terminatedCleanly && !Task.isCancelled && self.sessionGeneration == expectedGen {
                await pacer.flush()
                guard !Task.isCancelled, self.sessionGeneration == expectedGen else { return }
                var ledger = self.ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
                ledger.applyRunError(runID: runID)
                self.ledgersByBotID[botID] = ledger
                self.updateMoodSignals(for: botID)
                self.runLastEventIDByKey.removeValue(forKey: streamKey)
                self.runActiveMessageIDByKey.removeValue(forKey: streamKey)
                await self.loadInitialMessages(for: botID)
            }
        }
    }

    public func updateMoodSignals(for botID: String) {
        guard let ledger = ledgersByBotID[botID] else {
            moodSignalsByBotID[botID] = BotAvatarMoodSignals()
            return
        }
        let msgs = ledger.orderedMessages
        let hasPendingCard = msgs.contains { msg in
            (msg.approvals?.contains { $0.status == .pending } ?? false)
                || (msg.questions?.contains { $0.status == .pending } ?? false)
        }
        let hasActiveTool = msgs.contains { msg in
            msg.approvals?.contains { $0.status == .executing } ?? false
        }
        let isStreaming = ledger.activeRunID != nil
        moodSignalsByBotID[botID] = BotAvatarMoodSignals(
            hasPendingApprovalOrQuestion: hasPendingCard,
            hasActiveTool: hasActiveTool,
            isStreamingOrThinking: isStreaming
        )
    }

    // MARK: - Approvals & Questions (Inline & Notification Quick Actions)

    /// Returns `nil` on success, or an error description string on failure.
    /// On 404/409/410 terminal conflict, automatically refreshes the conversation ledger to converge state (P1-3).
    @discardableResult
    public func decideApproval(
        botID: String,
        approvalID: String,
        approve: Bool,
        rememberForTurn: Bool = false
    ) async -> String? {
        guard let client = apiClient else {
            return FairyL10n.string("session.error.not_connected", locale: resolvedBundleCode)
        }
        let expectedGen = sessionGeneration
        do {
            let resp: ApprovalDecisionResponse
            if approve {
                resp = try await client.approveToolApproval(
                    id: approvalID,
                    request: ApproveToolApprovalRequest(rememberForTurn: rememberForTurn ? true : nil)
                )
            } else {
                resp = try await client.cancelToolApproval(id: approvalID)
            }
            guard sessionGeneration == expectedGen else { return nil }
            var ledger = ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
            ledger.applyApprovalUpdate(resp.approval)
            ledgersByBotID[botID] = ledger
            updateMoodSignals(for: botID)
            if let runID = resp.runID, !runID.isEmpty {
                attachRunStream(botID: botID, runID: runID)
            }
            return nil
        } catch let apiErr as FairyAPIError {
            guard sessionGeneration == expectedGen else { return nil }
            if let code = apiErr.statusCode, [404, 409, 410].contains(code) {
                await loadInitialMessages(for: botID)
                return FairyL10n.string("session.approval.synced", locale: resolvedBundleCode)
            }
            return Self.friendlyErrorMessage(apiErr, locale: resolvedBundleCode)
        } catch {
            guard sessionGeneration == expectedGen else { return nil }
            return FairyErrorLocalizer.localize(error, locale: resolvedBundleCode)
        }
    }

    /// Resumes or cancels a pending `browser_request_human` handoff.
    /// Returns `nil` on success, or a localized inline error message on failure.
    @discardableResult
    public func decideBrowserHandoff(
        botID: String,
        handoffID: String,
        resume: Bool,
        sessionEpoch: Int? = nil
    ) async -> String? {
        guard let client = apiClient else {
            return FairyL10n.string("session.error.not_connected", locale: resolvedBundleCode)
        }
        let expectedGen = sessionGeneration
        let effectiveEpoch = sessionEpoch ?? ledgersByBotID[botID]?.browserHandoff(id: handoffID)?.sessionEpoch
        do {
            let resp: BrowserHandoffDecisionResponse
            if resume {
                resp = try await client.resumeBrowserHandoff(id: handoffID, sessionEpoch: effectiveEpoch)
            } else {
                resp = try await client.cancelBrowserHandoff(id: handoffID)
            }
            guard sessionGeneration == expectedGen else { return nil }
            var ledger = ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
            ledger.applyBrowserHandoffUpdate(resp.handoff)
            ledgersByBotID[botID] = ledger
            updateMoodSignals(for: botID)
            if let runID = resp.runID, !runID.isEmpty {
                attachRunStream(botID: botID, runID: runID)
            }
            return nil
        } catch let apiErr as FairyAPIError {
            guard sessionGeneration == expectedGen else { return nil }
            if let latest = apiErr.conflictBrowserHandoff {
                var ledger = ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
                ledger.applyBrowserHandoffUpdate(latest)
                ledgersByBotID[botID] = ledger
                updateMoodSignals(for: botID)
                if latest.status.isTerminal {
                    return nil
                }
            }
            if apiErr.isBrowserEpochStale {
                return FairyL10n.string("browser.handoff.epoch_stale", locale: resolvedBundleCode)
            }
            if let code = apiErr.statusCode, [404, 409, 410].contains(code) {
                await loadInitialMessages(for: botID)
                return FairyL10n.string("session.approval.synced", locale: resolvedBundleCode)
            }
            return Self.friendlyErrorMessage(apiErr, locale: resolvedBundleCode)
        } catch {
            guard sessionGeneration == expectedGen else { return nil }
            return FairyErrorLocalizer.localize(error, locale: resolvedBundleCode)
        }
    }

    /// Returns `nil` on success, or an error description string on failure.
    /// On 404/409/410 terminal conflict, automatically refreshes the conversation ledger to converge state (P1-3).
    @discardableResult
    public func submitQuestionAnswers(
        botID: String,
        questionID: String,
        answers: [ToolQuestionAnswerDTO]
    ) async -> String? {
        guard let client = apiClient else {
            return FairyL10n.string("session.error.not_connected", locale: resolvedBundleCode)
        }
        let expectedGen = sessionGeneration
        do {
            let resp = try await client.answerToolQuestion(
                id: questionID,
                request: AnswerToolQuestionRequest(answers: answers)
            )
            guard sessionGeneration == expectedGen else { return nil }
            var ledger = ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
            ledger.applyQuestionUpdate(resp.question)
            ledgersByBotID[botID] = ledger
            updateMoodSignals(for: botID)
            if let runID = resp.runID, !runID.isEmpty {
                attachRunStream(botID: botID, runID: runID)
            }
            return nil
        } catch let apiErr as FairyAPIError {
            guard sessionGeneration == expectedGen else { return nil }
            if let code = apiErr.statusCode, [404, 409, 410].contains(code) {
                await loadInitialMessages(for: botID)
                return FairyL10n.string("session.question.synced", locale: resolvedBundleCode)
            }
            return Self.friendlyErrorMessage(apiErr, locale: resolvedBundleCode)
        } catch {
            guard sessionGeneration == expectedGen else { return nil }
            return FairyErrorLocalizer.localize(error, locale: resolvedBundleCode)
        }
    }

    /// Handles APNs quick-approval actions via `FairyCore.ApprovalActionCoordinator` with strict
    /// single-shot background task & completion semantics, delivered-banner cleanup, and local-reminder fallback (P0-4, AC-18).
    public func handleQuickApprovalAction(
        approvalID: String,
        approve: Bool,
        botID: String?,
        notificationIdentifier: String? = nil,
        completion: @escaping @Sendable () -> Void
    ) {
        let guardCompletion = SingleShotBackgroundCompletion(completion: completion)
        Task { @MainActor [weak self] in
            defer { guardCompletion.finishOnce() }
            guard let self else { return }
            guard let client = try? self.ensureAPIClient() else {
                await self.scheduleApprovalReminderNotification(
                    title: FairyL10n.string("session.approval.reminder_title", locale: self.resolvedBundleCode),
                    body: FairyL10n.string("session.approval.reminder_body", locale: self.resolvedBundleCode),
                    botID: botID,
                    approvalID: approvalID
                )
                return
            }
            await client.installDefaultRefreshHandler()
            let coordinator = ApprovalActionCoordinator(apiClient: client, languageStore: self.languageStore)
            let action: ApprovalNotificationAction = approve ? .approve : .cancel
            let outcome = await coordinator.handleAction(action, approvalID: approvalID, botID: botID ?? "")
            await self.applyApprovalCoordinatorOutcome(
                outcome,
                botID: botID,
                notificationIdentifier: notificationIdentifier
            )
        }
    }

    /// Applies an `ApprovalActionOutcome` from `ApprovalActionCoordinator` (public for deterministic tests).
    public func applyApprovalCoordinatorOutcome(
        _ outcome: ApprovalActionOutcome,
        botID: String?,
        notificationIdentifier: String? = nil,
        reminderScheduler: ((_ title: String, _ body: String, _ botID: String?, _ approvalID: String) async -> Void)? = nil
    ) async {
        switch outcome {
        case .decided(let resp):
            removeDeliveredNotificationIfNeeded(notificationIdentifier)
            let resolvedBotID = botID ?? findLoadedBotID(containingMessageID: resp.approval.messageID)
            if let targetBotID = resolvedBotID {
                applyIncomingApprovalUpdate(resp.approval, botID: targetBotID)
                if let runID = resp.runID, !runID.isEmpty, activeBotID == targetBotID {
                    attachRunStream(botID: targetBotID, runID: runID)
                }
            }
        case .alreadyResolvedIdempotent:
            removeDeliveredNotificationIfNeeded(notificationIdentifier)
            if let botID, loadedBotIDs.contains(botID) {
                await loadInitialMessages(for: botID)
            }
        case .needsLocalReminder(let title, let body, let reminderBotID, let approvalID, _):
            let targetBotID = reminderBotID.isEmpty ? botID : reminderBotID
            if let reminderScheduler {
                await reminderScheduler(title, body, targetBotID, approvalID)
            } else {
                await scheduleApprovalReminderNotification(
                    title: title,
                    body: body,
                    botID: targetBotID,
                    approvalID: approvalID
                )
            }
        }
    }

    private func removeDeliveredNotificationIfNeeded(_ identifier: String?) {
        guard let identifier, !identifier.isEmpty else { return }
        if let remover = deliveredNotificationRemover {
            remover([identifier])
        } else {
            UNUserNotificationCenter.current().removeDeliveredNotifications(withIdentifiers: [identifier])
        }
    }

    private func scheduleApprovalReminderNotification(
        title: String,
        body: String,
        botID: String?,
        approvalID: String
    ) async {
        let content = UNMutableNotificationContent()
        content.title = title
        content.body = body
        content.sound = .default
        var fairyPayload: [String: Any] = [
            "event_type": "approval_required",
            "approval_id": approvalID,
        ]
        if let botID, !botID.isEmpty {
            fairyPayload["bot_id"] = botID
        }
        content.userInfo = ["fairy": fairyPayload]
        let trigger = UNTimeIntervalNotificationTrigger(timeInterval: 1, repeats: false)
        let request = UNNotificationRequest(
            identifier: "fairy-approval-reminder-\(approvalID)",
            content: content,
            trigger: trigger
        )
        try? await UNUserNotificationCenter.current().add(request)
    }

    // MARK: - Push Notification Preferences

    /// Cold-launch helper: re-registers APNs device token silently when the user has already granted
    /// notification permission, without prompting on the login screen (AC-17).
    private func ensurePushRegistrationIfAlreadyAuthorized() {
        FairyPermissionHelper.checkNotificationAuthorizationStatus { [weak self] status in
            switch status {
            case .authorized, .provisional, .ephemeral:
                DispatchQueue.main.async {
                    UIApplication.shared.registerForRemoteNotifications()
                    Task { @MainActor [weak self] in
                        guard let self, let token = self.registeredPushToken, !token.isEmpty else { return }
                        await self.syncPushPreferences()
                    }
                }
            default:
                break
            }
        }
    }

    private func promptNotificationPermissionIfNeededAfterLogin() {
        if !defaults.bool(forKey: Self.notificationPromptedDefaultsKey) {
            defaults.set(true, forKey: Self.notificationPromptedDefaultsKey)
            FairyPermissionHelper.requestNotificationAuthorization { granted in
                if granted {
                    DispatchQueue.main.async {
                        UIApplication.shared.registerForRemoteNotifications()
                    }
                }
            }
            return
        }

        // Already prompted previously (re-login / account switch): re-register if authorized (P0-3).
        ensurePushRegistrationIfAlreadyAuthorized()
    }

    public func handleRegisteredPushToken(_ hexToken: String) async {
        registeredPushToken = hexToken
        await syncPushPreferences()
    }

    @discardableResult
    public func syncPushPreferences() async -> Bool {
        if quietHoursEnabled && quietStartHour == quietEndHour {
            pushSyncError = FairyL10n.string("session.push.quiet_hours_equal", locale: resolvedBundleCode)
            return false
        }
        pushSyncError = nil

        defaults.set(pushNotificationsEnabled, forKey: Self.pushEnabledDefaultsKey)
        defaults.set(quietHoursEnabled, forKey: Self.quietEnabledDefaultsKey)
        defaults.set(quietStartHour, forKey: Self.quietStartDefaultsKey)
        defaults.set(quietEndHour, forKey: Self.quietEndDefaultsKey)

        guard let client = apiClient, let token = registeredPushToken, !token.isEmpty else { return true }
        let expectedGen = sessionGeneration
        do {
            if !pushNotificationsEnabled {
                _ = try await client.deletePushToken(DeletePushTokenRequest(platform: .ios, pushToken: token))
                return true
            }
            let env = PushEnvironmentDetector.currentEnvironment()
            let req = RegisterPushTokenRequest(
                platform: .ios,
                environment: env,
                pushToken: token,
                bundleID: Bundle.main.bundleIdentifier,
                quietHoursEnabled: quietHoursEnabled,
                quietStartHour: quietStartHour,
                quietEndHour: quietEndHour,
                timezone: TimeZone.current.identifier,
                locale: languageStore.resolvedAPILocale
            )
            _ = try await client.registerPushToken(req)
            return true
        } catch {
            guard sessionGeneration == expectedGen else { return false }
            pushSyncError = FairyL10n.string(
                "session.push.sync_failed",
                locale: resolvedBundleCode,
                args: ["error": FairyErrorLocalizer.localize(error, locale: resolvedBundleCode)]
            )
            return false
        }
    }

    // MARK: - Deep Links, Share Extension Inbox & Local Cache Management

    public func handleIncomingURL(_ url: URL) {
        if let route = DeepLinkRouter.route(url: url) {
            handleDeepLinkRoute(route)
        }
    }

    public func handleDeepLinkRoute(_ route: DeepLinkRoute) {
        switch route {
        case .botChat(let botID, let messageID),
             .botApproval(let botID, _, let messageID),
             .botQuestion(let botID, _, let messageID),
             .botBrowserHandoff(let botID, _, let messageID):
            guard isAuthenticated, !requiresAccountGate else {
                // Buffer cold-launch deep links until authentication bootstrap completes (P0-4).
                pendingDeepLinkRoute = route
                return
            }
            selectBot(id: botID, targetMessageID: messageID, closeDrawer: true)
        case .oauthCallback:
            // OAuth ASWebAuthenticationSession handles callback directly; refresh connections if needed.
            break
        case .shareBatch(let batchID):
            guard isAuthenticated, !requiresAccountGate else {
                pendingDeepLinkRoute = route
                return
            }
            loadShareBatch(batchID: batchID)
        }
    }

    /// Scans the App Group `ShareInbox` on launch and foreground recovery, garbage-collecting
    /// stale orphan batches (>24h) while preserving any active sheet batch, and surfacing any pending completed batch in `ShareTargetSheet`.
    public func scanPendingShareBatches() {
        let activeExcluded: Set<String> = activeShareBatch.map { [$0.manifest.batchID] } ?? []
        _ = shareInbox.garbageCollect(excludingBatchIDs: activeExcluded)
        guard isAuthenticated, activeShareBatch == nil else { return }
        if let newest = shareInbox.listReadyBatches().last {
            loadShareBatch(batchID: newest.batchID)
        }
    }

    public func loadShareBatch(batchID: String) {
        if let resolved = try? shareInbox.readBatch(batchID: batchID) {
            activeShareBatch = resolved
        }
    }

    /// Consumes the active `ShareInbox` batch into a composer pre-fill for `botID` (NEVER auto-sends),
    /// copies staged files into `FairyUploadStaging`, deletes the App Group batch, and navigates to `botID`.
    public func selectShareTargetBot(botID: String) {
        guard let batch = activeShareBatch else { return }

        var textParts: [String] = []
        var stagedFiles: [PendingShareFile] = []
        let stagingDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("FairyUploadStaging", isDirectory: true)
        try? FileManager.default.createDirectory(at: stagingDir, withIntermediateDirectories: true)

        for item in batch.manifest.items {
            switch item.kind {
            case .text:
                if let text = item.text?.trimmingCharacters(in: .whitespacesAndNewlines), !text.isEmpty {
                    textParts.append(text)
                }
            case .url:
                if let urlStr = item.urlString?.trimmingCharacters(in: .whitespacesAndNewlines), !urlStr.isEmpty {
                    textParts.append(urlStr)
                }
            case .file:
                if let rel = item.relativeFilePath,
                   let sourceURL = batch.fileURLsByRelativePath[rel],
                   FileManager.default.fileExists(atPath: sourceURL.path) {
                    let filename = item.filename ?? sourceURL.lastPathComponent
                    let mimeType = item.mimeType ?? "application/octet-stream"
                    let destURL = stagingDir.appendingPathComponent("\(UUID().uuidString)-\(filename)", isDirectory: false)
                    do {
                        try FileManager.default.copyItem(at: sourceURL, to: destURL)
                        stagedFiles.append(
                            PendingShareFile(stagedURL: destURL, filename: filename, mimeType: mimeType)
                        )
                    } catch {
                        // Skip unreadable file cleanly rather than crashing.
                    }
                }
            }
        }

        let prefillText = textParts.joined(separator: "\n")
        if !prefillText.isEmpty || !stagedFiles.isEmpty {
            pendingSharePrefillByBotID[botID] = PendingSharePrefill(
                botID: botID,
                text: prefillText,
                files: stagedFiles
            )
        }

        try? shareInbox.deleteBatch(batchID: batch.manifest.batchID)
        activeShareBatch = nil
        selectBot(id: botID, closeDrawer: true)
    }

    public func dismissActiveShareBatch(deleteBatch: Bool = true) {
        if deleteBatch, let batchID = activeShareBatch?.manifest.batchID {
            try? shareInbox.deleteBatch(batchID: batchID)
        }
        activeShareBatch = nil
    }

    public func clearLocalCaches() async {
        if let uid = effectiveUserID {
            await threadCache.clearUser(userID: uid)
        }
        threadCache.purgeMemory()
        BotAvatarStaticCache.shared.clearAll()
        FairyMarkdownCache.shared.clearAll()
        CodeHighlighter.current.renderCache.removeAll()
        AttachmentImageCache.shared.clearAll()
        UserAvatarCache.shared.clearAll()
        ConnectorIconCache.shared.clearAll()
        AttachmentStagingStore.purgeAllStagedFiles()
        URLCache.shared.removeAllCachedResponses()
    }

    // MARK: - Helpers

    public func ensureAPIClient() throws -> FairyAPIClient {
        if let apiClient {
            return apiClient
        }
        let created = try FairyAPIClient(
            baseURLString: serverURLString,
            transport: transport,
            authActor: authActor,
            languageProvider: { [languageStore] in languageStore.resolvedAPILocale }
        )
        self.apiClient = created
        return created
    }

    private func setupOutbox(for userID: String) {
        let dir = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first!
            .appendingPathComponent("FairyOutbox", isDirectory: true)
        sendOutbox = SendOutbox(baseDirectory: dir, userID: userID)
    }

    /// Background prewarm of the 8 most recently active bots (INV-1: zero main-thread disk I/O).
    private func prewarmRecentBotCaches(userID: String, bots: [BotDTO]) {
        prewarmTask?.cancel()
        let recentIDs = Array(
            bots.sorted { ($0.lastMessageAt ?? $0.updatedAt) > ($1.lastMessageAt ?? $1.updatedAt) }
                .prefix(8)
                .map(\.id)
        )
        let cache = threadCache
        prewarmTask = Task.detached(priority: .utility) {
            for botID in recentIDs {
                if Task.isCancelled { return }
                _ = await cache.load(userID: userID, botID: botID)
            }
        }
    }

    private func syncAppBadgeCount() {
        let count = Int(min(Int64(Int.max), max(0, totalUnreadCount)))
        if let updater = badgeCountUpdater {
            Task { await updater(count) }
        } else {
            Task {
                try? await UNUserNotificationCenter.current().setBadgeCount(count)
            }
        }
    }

    private static func friendlyErrorMessage(_ error: FairyAPIError, locale: String? = nil) -> String {
        FairyErrorLocalizer.localize(error, locale: locale)
    }
}
