import FairyCore
import Foundation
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

/// Central `@MainActor` session controller driving `AuthTokenActor`, `FairyAPIClient`,
/// `ThreadCache`, `SendOutbox`, `DesktopRoutingSelector`, `DeepLinkRouter`, and live SSE sync.
@MainActor
public final class AppSessionController: ObservableObject {
    public static let defaultServerURLString = "https://fairy.example.com"
    private static let serverURLDefaultsKey = "com.fairy.app.serverURL"
    private static let deviceIDDefaultsKey = "com.fairy.app.deviceID"
    private static let pushEnabledDefaultsKey = "com.fairy.app.pushEnabled"
    private static let quietEnabledDefaultsKey = "com.fairy.app.quietHoursEnabled"
    private static let quietStartDefaultsKey = "com.fairy.app.quietStartHour"
    private static let quietEndDefaultsKey = "com.fairy.app.quietEndHour"
    private static let notificationPromptedDefaultsKey = "com.fairy.app.notificationPrompted"

    @Published public private(set) var isAuthenticated: Bool = false
    @Published public private(set) var isBootstrapping: Bool = false
    @Published public private(set) var currentUser: UserDTO?
    @Published public private(set) var activeModelSupportsVision: Bool = false
    @Published public private(set) var bots: [BotDTO] = []
    @Published public private(set) var sections: [BotSectionDTO] = []
    @Published public private(set) var onlineDesktopDevices: [ClientDeviceDTO] = []
    @Published public var desktopRouting = DesktopRoutingSelector()
    @Published public private(set) var connectionBanner: SyncConnectionBannerState = .hidden
    @Published public var navigationPath: [String] = []
    @Published public var pendingTargetAroundSeq: [String: Int64] = [:]
    @Published public var serverURLString: String
    @Published public private(set) var latestChangeSeq: Int64 = 0

    // Notification preferences synced with `POST /v1/devices/push-token`
    @Published public var pushNotificationsEnabled: Bool
    @Published public var quietHoursEnabled: Bool
    @Published public var quietStartHour: Int
    @Published public var quietEndHour: Int
    @Published public private(set) var registeredPushToken: String?

    /// Per-bot in-memory active `ThreadLedger` store so chats update seamlessly from sync SSE.
    @Published public var ledgersByBotID: [String: ThreadLedger] = [:]
    /// Per-bot active run mood signals driving 3D avatars.
    @Published public var moodSignalsByBotID: [String: BotAvatarMoodSignals] = [:]
    /// Per-bot active stream tasks (cancelled on logout or bot deletion).
    private var runStreamTasks: [String: Task<Void, Never>] = [:]
    /// Per-bot FIFO update serialization queues (`PATCH /v1/bots/{id}`).
    private var botUpdateTails: [String: Task<Void, Never>] = [:]

    public let tokenStore: any SecureTokenStore
    public let authActor: AuthTokenActor
    public let threadCache: ThreadCache
    public private(set) var apiClient: FairyAPIClient?
    public private(set) var sendOutbox: SendOutbox?

    private var syncStreamTask: Task<Void, Never>?
    private var disconnectBannerTask: Task<Void, Never>?
    private var prewarmTask: Task<Void, Never>?
    private var lastSyncEventID: String?
    private let defaults: UserDefaults

    public var deviceID: String {
        if let existing = defaults.string(forKey: Self.deviceIDDefaultsKey), !existing.isEmpty {
            return existing
        }
        let created = UUID().uuidString
        defaults.set(created, forKey: Self.deviceIDDefaultsKey)
        return created
    }

    public init(
        tokenStore: any SecureTokenStore = KeychainTokenStore(),
        defaults: UserDefaults = .standard,
        cacheDirectory: URL? = nil
    ) {
        self.tokenStore = tokenStore
        self.authActor = AuthTokenActor(store: tokenStore)
        self.defaults = defaults

        let baseCacheDir = cacheDirectory
            ?? FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask).first!
                .appendingPathComponent("FairyThreadCache", isDirectory: true)
        self.threadCache = ThreadCache(baseDirectory: baseCacheDir)

        self.serverURLString = defaults.string(forKey: Self.serverURLDefaultsKey) ?? Self.defaultServerURLString
        self.pushNotificationsEnabled = defaults.object(forKey: Self.pushEnabledDefaultsKey) as? Bool ?? true
        self.quietHoursEnabled = defaults.object(forKey: Self.quietEnabledDefaultsKey) as? Bool ?? false
        self.quietStartHour = defaults.object(forKey: Self.quietStartDefaultsKey) as? Int ?? 23
        self.quietEndHour = defaults.object(forKey: Self.quietEndDefaultsKey) as? Int ?? 8

        configureAppDelegateHooks()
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
        AppDelegate.onQuickApprovalAction = { [weak self] approvalID, approve, completion in
            Task { @MainActor in
                defer { completion() }
                guard let client = self?.apiClient else { return }
                let bgTask = UIApplication.shared.beginBackgroundTask(withName: "FairyQuickApproval") {
                    completion()
                }
                defer {
                    if bgTask != .invalid {
                        UIApplication.shared.endBackgroundTask(bgTask)
                    }
                }
                do {
                    if approve {
                        _ = try await client.approveToolApproval(id: approvalID)
                    } else {
                        _ = try await client.cancelToolApproval(id: approvalID)
                    }
                } catch {
                    // Best-effort; user can inspect latest state in app.
                }
            }
        }
    }

    // MARK: - Unread Computation

    /// Total unread count across all bots EXCEPT `excludingBotID` (for chat back badge `< N`).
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
        serverURLString = normalized.absoluteString
        defaults.set(serverURLString, forKey: Self.serverURLDefaultsKey)
        apiClient = try FairyAPIClient(baseURLString: serverURLString, authActor: authActor)
        return normalized
    }

    public func restoreSessionIfPossible() async {
        do {
            let client = try ensureAPIClient()
            await client.installDefaultRefreshHandler()
            guard let creds = try await authActor.currentCredentials(), !creds.accessToken.isEmpty else {
                isAuthenticated = false
                return
            }
            isBootstrapping = true
            defer { isBootstrapping = false }
            try await bootstrapAuthenticatedSession(userID: creds.userID, client: client)
        } catch FairyAPIError.unauthorized {
            await performLocalCleanupOnAuthFailure()
        } catch {
            // Keep credentials on transient offline launch so user can view cached threads or retry.
            if let creds = try? await authActor.currentCredentials(), !creds.accessToken.isEmpty {
                isAuthenticated = true
                setupOutbox(for: creds.userID)
            }
        }
    }

    // MARK: - Authentication Actions

    public func login(email: String, password: String) async throws {
        let client = try ensureAPIClient()
        await client.installDefaultRefreshHandler()
        let resp = try await client.login(
            LoginRequest(email: email, password: password, deviceID: deviceID, platform: .ios)
        )
        currentUser = resp.user
        try await bootstrapAuthenticatedSession(userID: resp.user.id, client: client)
        promptNotificationPermissionIfNeededAfterLogin()
    }

    public func register(email: String, password: String, nickname: String, signupNote: String?) async throws -> RegisterResponse {
        let client = try ensureAPIClient()
        return try await client.register(
            RegisterRequest(email: email, password: password, nickname: nickname, signupNote: signupNote)
        )
    }

    public func resetPassword(email: String, code: String, newPassword: String) async throws {
        let client = try ensureAPIClient()
        _ = try await client.resetPassword(
            ResetPasswordRequest(email: email, code: code, newPassword: newPassword)
        )
    }

    public func logout(allDevices: Bool = false) async {
        let userIDToClear: String?
        if let id = currentUser?.id {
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
        if let id = currentUser?.id {
            userIDToClear = id
        } else {
            userIDToClear = (try? await authActor.currentCredentials())?.userID
        }
        await authActor.clearCredentials()
        await performFullLocalTeardown(userID: userIDToClear)
    }

    /// Atomically tears down caches, outbox, SSE streams, and motion sensors on logout or fatal 401.
    private func performFullLocalTeardown(userID: String?) async {
        syncStreamTask?.cancel()
        syncStreamTask = nil
        disconnectBannerTask?.cancel()
        disconnectBannerTask = nil
        prewarmTask?.cancel()
        prewarmTask = nil
        for (_, task) in runStreamTasks { task.cancel() }
        runStreamTasks.removeAll()
        for (_, task) in botUpdateTails { task.cancel() }
        botUpdateTails.removeAll()

        MotionParallaxManager.shared.stopAllImmediately()

        if let userID, !userID.isEmpty {
            await threadCache.clearUser(userID: userID)
        }
        if let outbox = sendOutbox {
            await outbox.clearAll()
        }
        sendOutbox = nil
        BotAvatarStaticCache.shared.clearAll()

        isAuthenticated = false
        currentUser = nil
        bots = []
        sections = []
        onlineDesktopDevices = []
        desktopRouting = DesktopRoutingSelector()
        ledgersByBotID = [:]
        moodSignalsByBotID = [:]
        navigationPath = []
        latestChangeSeq = 0
        lastSyncEventID = nil
        connectionBanner = .hidden
        try? await UNUserNotificationCenter.current().setBadgeCount(0)
    }

    // MARK: - Bootstrap & Foreground Recovery

    private func bootstrapAuthenticatedSession(userID: String, client: FairyAPIClient) async throws {
        setupOutbox(for: userID)
        let bootstrap = try await client.syncBootstrap()
        currentUser = bootstrap.user
        bots = bootstrap.bots
        sections = bootstrap.botSections
        latestChangeSeq = bootstrap.changeSeq
        isAuthenticated = true

        if let me = try? await client.getMe() {
            currentUser = me.user
            activeModelSupportsVision = me.activeModelSupportsVision
        }

        await refreshOnlineDesktopDevices()
        startSyncEventStream()
        prewarmRecentBotCaches(userID: userID, bots: bootstrap.bots)
        syncAppBadgeCount()

        if let activeBotID = navigationPath.last,
           let bot = bots.first(where: { $0.id == activeBotID }),
           let activeRunID = bot.activeRunID, !activeRunID.isEmpty {
            attachRunStream(botID: activeBotID, runID: activeRunID)
        }
    }

    /// Invoked by `ScenePhaseCoordinator` when entering `.active` or on `NWPathMonitor` network change.
    public func handleForegroundOrNetworkRecovery() async {
        guard isAuthenticated, let client = apiClient else { return }
        connectionBanner = .syncing

        // Close any potentially half-open SSE stream and restart cleanly.
        syncStreamTask?.cancel()
        syncStreamTask = nil

        do {
            let changes = try await client.syncChanges(sinceSeq: latestChangeSeq, limit: 200)
            if changes.resetNeeded == true {
                let bootstrap = try await client.syncBootstrap()
                currentUser = bootstrap.user
                bots = bootstrap.bots
                sections = bootstrap.botSections
                latestChangeSeq = bootstrap.changeSeq
            } else {
                for event in changes.events {
                    applySyncChangeEvent(event)
                }
                latestChangeSeq = max(latestChangeSeq, changes.latestSeq)
            }
            await refreshOnlineDesktopDevices()
            startSyncEventStream()
            connectionBanner = .hidden

            // Reconnect active run stream for currently open bot if running.
            if let openBotID = navigationPath.last,
               let bot = bots.first(where: { $0.id == openBotID }),
               let activeRunID = bot.activeRunID, !activeRunID.isEmpty {
                attachRunStream(botID: openBotID, runID: activeRunID)
            }
            syncAppBadgeCount()
        } catch FairyAPIError.unauthorized {
            await performLocalCleanupOnAuthFailure()
        } catch {
            scheduleDisconnectBannerIfStillDisconnected()
            startSyncEventStream()
        }
    }

    public func handleBackgroundTransition() {
        MotionParallaxManager.shared.stopAllImmediately()
        syncStreamTask?.cancel()
        syncStreamTask = nil
        disconnectBannerTask?.cancel()
        disconnectBannerTask = nil
    }

    // MARK: - Sync Event Stream (`GET /v1/sync/events`)

    private func startSyncEventStream() {
        syncStreamTask?.cancel()
        guard let client = apiClient else { return }
        let lastID = lastSyncEventID

        syncStreamTask = Task { [weak self] in
            var backoffSeconds: UInt64 = 1
            while !Task.isCancelled {
                do {
                    let stream = try await client.streamSyncEvents(lastEventID: lastID)
                    await MainActor.run {
                        self?.disconnectBannerTask?.cancel()
                        if self?.connectionBanner == .reconnecting {
                            self?.connectionBanner = .hidden
                        }
                    }
                    backoffSeconds = 1

                    for try await event in stream {
                        if Task.isCancelled { break }
                        await MainActor.run {
                            if let id = event.id, !id.isEmpty {
                                self?.lastSyncEventID = id
                            }
                            self?.handleRawSyncSSEEvent(event)
                        }
                    }
                } catch FairyAPIError.unauthorized {
                    await self?.performLocalCleanupOnAuthFailure()
                    return
                } catch {
                    if Task.isCancelled { return }
                    await MainActor.run {
                        self?.scheduleDisconnectBannerIfStillDisconnected()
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

    private func handleRawSyncSSEEvent(_ sse: SSEEvent) {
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
                var ledger = ledgersByBotID[decoded.botID] ?? ThreadLedger(botID: decoded.botID)
                ledger.applySyncedMessage(decoded.message)
                ledgersByBotID[decoded.botID] = ledger
                Task { [weak self] in
                    guard let self else { return }
                    _ = try? await self.sendOutbox?.reconcileWithServerMessages([decoded.message])
                    if let userID = self.currentUser?.id {
                        try? await self.threadCache.save(userID: userID, botID: decoded.botID, messages: ledger.orderedMessages)
                    }
                }
            }
            Task { await refreshBotsAndSections() }

        case .approvalUpdated:
            if let decoded = try? envelope.data?.decode(ApprovalUpdatedEventData.self) {
                var ledger = ledgersByBotID[decoded.botID] ?? ThreadLedger(botID: decoded.botID)
                ledger.applyApprovalUpdate(decoded.approval)
                ledgersByBotID[decoded.botID] = ledger
                updateMoodSignals(for: decoded.botID)
            }

        case .questionUpdated:
            if let decoded = try? envelope.data?.decode(QuestionUpdatedEventData.self) {
                var ledger = ledgersByBotID[decoded.botID] ?? ThreadLedger(botID: decoded.botID)
                ledger.applyQuestionUpdate(decoded.question)
                ledgersByBotID[decoded.botID] = ledger
                updateMoodSignals(for: decoded.botID)
            }

        case .runFinished:
            if let decoded = try? envelope.data?.decode(RunFinishedEventData.self) {
                runStreamTasks[decoded.botID]?.cancel()
                runStreamTasks.removeValue(forKey: decoded.botID)
                updateMoodSignals(for: decoded.botID)
            }
            Task { await refreshBotsAndSections() }

        case .botUpdated, .botSectionUpdated, .runStarted, .scheduleUpdated, .scheduleTriggered:
            Task { await refreshBotsAndSections() }

        case .accountRevoked:
            Task { await performLocalCleanupOnAuthFailure() }

        case .userUpdated:
            Task {
                if let me = try? await apiClient?.getMe() {
                    currentUser = me.user
                    activeModelSupportsVision = me.activeModelSupportsVision
                }
            }

        default:
            break
        }
    }

    private func applySyncChangeEvent(_ event: SyncEventDTO) {
        switch event.entityType {
        case .bot, .botSection:
            Task { await refreshBotsAndSections() }
        case .message:
            if let msg = try? event.payload?.decode(MessageDTO.self) {
                var ledger = ledgersByBotID[msg.botID] ?? ThreadLedger(botID: msg.botID)
                ledger.applySyncedMessage(msg)
                ledgersByBotID[msg.botID] = ledger
            }
        default:
            break
        }
    }

    // MARK: - Bots, Sections & Desktop Devices

    public func refreshBotsAndSections() async {
        guard let client = apiClient else { return }
        do {
            async let botsResp = client.listBots()
            async let sectionsResp = client.listBotSections()
            let (b, s) = try await (botsResp, sectionsResp)
            bots = b.bots
            sections = s.sections
            syncAppBadgeCount()
        } catch FairyAPIError.unauthorized {
            await performLocalCleanupOnAuthFailure()
        } catch {
            // Retain last known list when offline.
        }
    }

    public func refreshOnlineDesktopDevices() async {
        guard let client = apiClient else { return }
        if let resp = try? await client.listOnlineDesktopDevices() {
            onlineDesktopDevices = resp.devices
        }
    }

    public func createBot(name: String, shape: BotAvatarShape, color: BotAvatarColorID) async throws -> BotDTO {
        let client = try ensureAPIClient()
        let created = try await client.createBot(
            CreateBotRequest(name: name, avatarIcon: shape.rawValue, avatarColor: color.rawValue)
        )
        await refreshBotsAndSections()
        return created
    }

    /// Serializes per-bot `PATCH /v1/bots/{id}` mutations in strict FIFO order.
    public func enqueueBotUpdate(botID: String, request: UpdateBotRequest, onComplete: (@MainActor (BotDTO?) -> Void)? = nil) {
        let previous = botUpdateTails[botID]
        let next = Task { @MainActor [weak self] in
            await previous?.value
            guard let self, let client = self.apiClient else {
                onComplete?(nil)
                return
            }
            let updated = try? await client.updateBot(id: botID, request)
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
        _ = try await client.deleteBot(id: id)
        bots.removeAll { $0.id == id }
        ledgersByBotID.removeValue(forKey: id)
        navigationPath.removeAll { $0 == id }
        if let uid = currentUser?.id {
            await threadCache.remove(userID: uid, botID: id)
        }
        syncAppBadgeCount()
    }

    public func togglePinBot(_ bot: BotDTO) async {
        guard let client = apiClient else { return }
        if let resp = try? await client.organizeBot(id: bot.id, OrganizeBotRequest(isPinned: !bot.isPinned)) {
            bots = resp.bots
        }
    }

    public func moveBot(_ bot: BotDTO, toSectionID sectionID: String?) async {
        guard let client = apiClient else { return }
        let req = OrganizeBotRequest(
            sectionID: sectionID,
            clearSection: sectionID == nil ? true : nil
        )
        if let resp = try? await client.organizeBot(id: bot.id, req) {
            bots = resp.bots
        }
    }

    public func markBotRead(_ bot: BotDTO) async {
        guard let client = apiClient, bot.lastMessageSeq > bot.lastReadSeq else { return }
        if let updated = try? await client.markBotRead(id: bot.id, lastReadSeq: bot.lastMessageSeq) {
            if let idx = bots.firstIndex(where: { $0.id == updated.id }) {
                bots[idx] = updated
            }
            syncAppBadgeCount()
        }
    }

    // MARK: - Chat Messaging & Run Streaming

    public func loadInitialMessages(for botID: String, aroundSeq: Int64? = nil) async {
        guard let userID = currentUser?.id else { return }

        // Tier 1: zero-I/O RAM hot cache hit for instant first frame (INV-1).
        if aroundSeq == nil, ledgersByBotID[botID] == nil {
            if let hot = threadCache.hotMessages(userID: userID, botID: botID) {
                ledgersByBotID[botID] = ThreadLedger(botID: botID, initialMessages: hot, hasMoreBefore: true)
            } else if let disk = await threadCache.load(userID: userID, botID: botID) {
                ledgersByBotID[botID] = ThreadLedger(botID: botID, initialMessages: disk, hasMoreBefore: true)
            }
        }

        guard let client = apiClient else { return }
        var ledger = ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
        let ticket = ledger.issueFetchTicket()
        ledgersByBotID[botID] = ledger

        do {
            let resp = try await client.listMessages(botID: botID, aroundSeq: aroundSeq, limit: 60)
            var current = ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
            current.applySnapshot(resp.messages, ticket: ticket, hasMoreBefore: resp.hasMoreBefore)
            ledgersByBotID[botID] = current
            updateMoodSignals(for: botID)
            if aroundSeq == nil {
                try? await threadCache.save(userID: userID, botID: botID, messages: current.orderedMessages)
            }
            if let bot = bots.first(where: { $0.id == botID }),
               let runID = bot.activeRunID, !runID.isEmpty {
                attachRunStream(botID: botID, runID: runID)
            }
            if let maxSeq = resp.messages.map(\.seq).max(), maxSeq > 0 {
                _ = try? await client.markBotRead(id: botID, lastReadSeq: maxSeq)
                await refreshBotsAndSections()
            }
        } catch {
            // Retain cached messages when offline.
        }
    }

    public func loadOlderMessages(for botID: String) async -> Int {
        guard let client = apiClient,
              let ledger = ledgersByBotID[botID],
              ledger.hasMoreBefore,
              let oldestSeq = ledger.oldestPersistedSeq else {
            return 0
        }
        do {
            let resp = try await client.listMessages(botID: botID, beforeSeq: oldestSeq, limit: 50)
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
        replyTo: QuoteReplyPreviewDTO? = nil,
        existingClientMsgID: String? = nil
    ) async -> Bool {
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty, let userID = currentUser?.id else { return false }

        let clientMsgID = existingClientMsgID ?? UUID().uuidString
        let targetDevice = desktopRouting.targetClientInstanceID(onlineDevices: onlineDesktopDevices)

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
            replyToPreview: replyTo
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
                    replyToMessageID: replyTo?.messageID,
                    targetClientInstanceID: targetDevice,
                    clientMsgID: clientMsgID
                )
                _ = try? await outbox.markSending(clientMsgID: clientMsgID)
            }
        }

        guard let client = apiClient else {
            markLocalMessageFailed(botID: botID, clientMsgID: clientMsgID, error: "未连接服务器")
            return false
        }

        do {
            let req = SendMessageRequest(
                clientMsgID: clientMsgID,
                content: trimmed,
                replyToMessageID: replyTo?.messageID,
                targetClientInstanceID: targetDevice
            )
            let resp = try await client.sendMessage(botID: botID, req)
            _ = try? await sendOutbox?.confirmSent(clientMsgID: clientMsgID)

            var updatedLedger = ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
            updatedLedger.applySendResponse(resp)
            ledgersByBotID[botID] = updatedLedger
            try? await threadCache.save(userID: userID, botID: botID, messages: updatedLedger.orderedMessages)

            if !resp.runID.isEmpty {
                attachRunStream(botID: botID, runID: resp.runID)
            }
            updateMoodSignals(for: botID)
            return true
        } catch {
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
        runStreamTasks[botID]?.cancel()
        runStreamTasks.removeValue(forKey: botID)
        if let resp = try? await client.stopRun(runID: runID) {
            var ledger = ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
            ledger.applyRunStopped(runID: runID, payload: SSEStoppedPayload(emptyCanceled: resp.emptyCanceled))
            ledgersByBotID[botID] = ledger
            updateMoodSignals(for: botID)
        }
    }

    public func attachRunStream(botID: String, runID: String) {
        guard let client = apiClient else { return }
        runStreamTasks[botID]?.cancel()

        runStreamTasks[botID] = Task { [weak self] in
            var lastEventID: String?
            var activeMessageID = "run-\(runID)"
            let pacer = StreamPacer(intervalSeconds: 0.033) { [weak self] coalesced in
                await MainActor.run {
                    guard let self else { return }
                    var ledger = self.ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
                    ledger.applyStreamDelta(
                        runID: runID,
                        messageID: activeMessageID,
                        deltaText: coalesced,
                        userID: self.currentUser?.id ?? ""
                    )
                    self.ledgersByBotID[botID] = ledger
                    self.updateMoodSignals(for: botID)
                }
            }

            do {
                let stream = try await client.streamRun(runID: runID, lastEventID: lastEventID)
                for try await event in stream {
                    if Task.isCancelled { break }
                    if let id = event.id, !id.isEmpty { lastEventID = id }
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
                            activeMessageID = payload.messageID
                            await MainActor.run { [weak self] in
                                guard let self else { return }
                                var ledger = self.ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
                                ledger.applyStreamStatus(runID: runID, messageID: payload.messageID, text: payload.text)
                                self.ledgersByBotID[botID] = ledger
                                self.updateMoodSignals(for: botID)
                            }
                        }
                    case .messageBubble:
                        await pacer.flush()
                        if let payload = try? env.decodeData(SSEMessageBubblePayload.self) {
                            activeMessageID = payload.message.id
                            await MainActor.run { [weak self] in
                                guard let self else { return }
                                var ledger = self.ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
                                ledger.applyMessageBubble(payload)
                                self.ledgersByBotID[botID] = ledger
                                self.updateMoodSignals(for: botID)
                            }
                        }
                    case .approvalRequired:
                        await pacer.flush()
                        if let payload = try? env.decodeData(SSEApprovalRequiredPayload.self),
                           let approval = payload.approval {
                            await MainActor.run { [weak self] in
                                guard let self else { return }
                                var ledger = self.ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
                                ledger.applyApprovalUpdate(approval)
                                self.ledgersByBotID[botID] = ledger
                                self.updateMoodSignals(for: botID)
                            }
                        }
                    case .questionRequired:
                        await pacer.flush()
                        if let payload = try? env.decodeData(SSEQuestionRequiredPayload.self),
                           let question = payload.question {
                            await MainActor.run { [weak self] in
                                guard let self else { return }
                                var ledger = self.ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
                                ledger.applyQuestionUpdate(question)
                                self.ledgersByBotID[botID] = ledger
                                self.updateMoodSignals(for: botID)
                            }
                        }
                    case .uiBlockAdded:
                        if let payload = try? env.decodeData(SSEUIBlockAddedPayload.self) {
                            let msgID = payload.messageID ?? activeMessageID
                            await MainActor.run { [weak self] in
                                guard let self else { return }
                                var ledger = self.ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
                                ledger.applyUIBlock(payload.block, messageID: msgID)
                                self.ledgersByBotID[botID] = ledger
                            }
                        }
                    case .todoUpdated:
                        if let payload = try? env.decodeData(SSETodoUpdatedPayload.self) {
                            let msgID = payload.messageID ?? activeMessageID
                            await MainActor.run { [weak self] in
                                guard let self else { return }
                                var ledger = self.ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
                                ledger.applyTodoUpdate(payload.items, messageID: msgID)
                                self.ledgersByBotID[botID] = ledger
                            }
                        }
                    case .done:
                        await pacer.flush()
                        if let payload = try? env.decodeData(SSEDonePayload.self) {
                            await MainActor.run { [weak self] in
                                guard let self else { return }
                                var ledger = self.ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
                                ledger.applyRunDone(runID: runID, payload: payload)
                                self.ledgersByBotID[botID] = ledger
                                self.updateMoodSignals(for: botID)
                                if let uid = self.currentUser?.id {
                                    let msgs = ledger.orderedMessages
                                    Task { try? await self.threadCache.save(userID: uid, botID: botID, messages: msgs) }
                                }
                            }
                        }
                        return
                    case .stopped:
                        await pacer.flush()
                        if let payload = try? env.decodeData(SSEStoppedPayload.self) {
                            await MainActor.run { [weak self] in
                                guard let self else { return }
                                var ledger = self.ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
                                ledger.applyRunStopped(runID: runID, payload: payload)
                                self.ledgersByBotID[botID] = ledger
                                self.updateMoodSignals(for: botID)
                            }
                        }
                        return
                    case .error:
                        await pacer.flush()
                        await MainActor.run { [weak self] in
                            guard let self else { return }
                            var ledger = self.ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
                            ledger.applyRunError(runID: runID)
                            self.ledgersByBotID[botID] = ledger
                            self.updateMoodSignals(for: botID)
                        }
                        return
                    default:
                        break
                    }
                }
            } catch {
                // Reconnects on next foreground or sync update.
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

    // MARK: - Approvals & Questions

    public func decideApproval(
        botID: String,
        approvalID: String,
        approve: Bool,
        rememberForTurn: Bool = false
    ) async {
        guard let client = apiClient else { return }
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
            var ledger = ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
            ledger.applyApprovalUpdate(resp.approval)
            ledgersByBotID[botID] = ledger
            updateMoodSignals(for: botID)
            if let runID = resp.runID, !runID.isEmpty {
                attachRunStream(botID: botID, runID: runID)
            }
        } catch {
            // Surface via next refresh
        }
    }

    public func submitQuestionAnswers(
        botID: String,
        questionID: String,
        answers: [ToolQuestionAnswerDTO]
    ) async {
        guard let client = apiClient else { return }
        do {
            let resp = try await client.answerToolQuestion(
                id: questionID,
                request: AnswerToolQuestionRequest(answers: answers)
            )
            var ledger = ledgersByBotID[botID] ?? ThreadLedger(botID: botID)
            ledger.applyQuestionUpdate(resp.question)
            ledgersByBotID[botID] = ledger
            updateMoodSignals(for: botID)
            if let runID = resp.runID, !runID.isEmpty {
                attachRunStream(botID: botID, runID: runID)
            }
        } catch {
            // Retained in draft store for retry
        }
    }

    // MARK: - Push Notification Preferences

    private func promptNotificationPermissionIfNeededAfterLogin() {
        guard !defaults.bool(forKey: Self.notificationPromptedDefaultsKey) else { return }
        defaults.set(true, forKey: Self.notificationPromptedDefaultsKey)
        FairyPermissionHelper.requestNotificationAuthorization { granted in
            if granted {
                DispatchQueue.main.async {
                    UIApplication.shared.registerForRemoteNotifications()
                }
            }
        }
    }

    public func handleRegisteredPushToken(_ hexToken: String) async {
        registeredPushToken = hexToken
        await syncPushPreferences()
    }

    public func syncPushPreferences() async {
        defaults.set(pushNotificationsEnabled, forKey: Self.pushEnabledDefaultsKey)
        defaults.set(quietHoursEnabled, forKey: Self.quietEnabledDefaultsKey)
        defaults.set(quietStartHour, forKey: Self.quietStartDefaultsKey)
        defaults.set(quietEndHour, forKey: Self.quietEndDefaultsKey)

        guard let client = apiClient, let token = registeredPushToken, !token.isEmpty else { return }
        if !pushNotificationsEnabled {
            _ = try? await client.deletePushToken(DeletePushTokenRequest(platform: .ios, pushToken: token))
            return
        }
        #if DEBUG
        let env: PushEnvironment = .sandbox
        #else
        let env: PushEnvironment = .production
        #endif
        let req = RegisterPushTokenRequest(
            platform: .ios,
            environment: env,
            pushToken: token,
            bundleID: Bundle.main.bundleIdentifier,
            quietHoursEnabled: quietHoursEnabled,
            quietStartHour: quietStartHour,
            quietEndHour: quietEndHour,
            timezone: TimeZone.current.identifier
        )
        _ = try? await client.registerPushToken(req)
    }

    // MARK: - Deep Links & Local Cache Management

    public func handleIncomingURL(_ url: URL) {
        if let route = DeepLinkRouter.route(url: url) {
            handleDeepLinkRoute(route)
        }
    }

    public func handleDeepLinkRoute(_ route: DeepLinkRoute) {
        switch route {
        case .botChat(let botID, _),
             .botApproval(let botID, _, _),
             .botQuestion(let botID, _, _):
            guard isAuthenticated else { return }
            navigationPath = [botID]
        case .oauthCallback:
            // OAuth ASWebAuthenticationSession handles callback directly; refresh connections if needed.
            break
        case .shareBatch:
            // Reserved hook for M3 Share Extension inbox handoff.
            break
        }
    }

    public func clearLocalCaches() async {
        if let uid = currentUser?.id {
            await threadCache.clearUser(userID: uid)
        }
        threadCache.purgeMemory()
        BotAvatarStaticCache.shared.clearAll()
    }

    // MARK: - Helpers

    public func ensureAPIClient() throws -> FairyAPIClient {
        if let apiClient {
            return apiClient
        }
        let created = try FairyAPIClient(baseURLString: serverURLString, authActor: authActor)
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
        Task {
            try? await UNUserNotificationCenter.current().setBadgeCount(count)
        }
    }
}
