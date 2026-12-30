import AppKit
import FairyCore
import Foundation
import Observation

public extension UserRole {
    /// True when the account has administrator privileges (`owner` or `admin`).
    var isAdmin: Bool {
        self == .owner || self == .admin
    }
}

/// Wire DTOs for macOS admin shield badge and one-click `/admin` SSO handoff.
private struct AdminHandoffResponse: Sendable, Codable {
    let code: String
    let expiresIn: Int?

    enum CodingKeys: String, CodingKey {
        case code
        case expiresIn = "expires_in"
    }
}

private struct AdminPendingUsersListResponse: Sendable, Codable {
    @NullSafeArray var users: [UserDTO]
}

private struct RawAPIEnvelope<T: Decodable>: Decodable {
    let data: T?
}

/// `@MainActor @Observable` workspace store managing bots, sections, unread counts,
/// real-time `/v1/sync/events` SSE synchronization, and admin `/admin` SSO handoff.
@MainActor
@Observable
public final class WorkspaceStore {
    private static let collapsedSectionsDefaultsKey = "com.eloxt.fairy.sidebar.collapsedSections"

    public let session: AppSessionController
    public let threadStore: ThreadStore

    public private(set) var bots: [BotDTO] = []
    public private(set) var sections: [BotSectionDTO] = []
    public var selectedBotID: String?
    public private(set) var pendingAdminUserCount: Int = 0
    public private(set) var isLoading: Bool = false
    public private(set) var isSyncConnected: Bool = false
    public private(set) var lastError: String?
    public private(set) var collapsedSectionIDs: Set<String> = []
    public private(set) var hasAppUpdateAvailable: Bool = false

    private let defaults: UserDefaults
    private let externalURLOpener: @MainActor (URL) -> Bool
    private var syncTask: Task<Void, Never>?
    private var lastChangeSeq: Int64 = 0
    private var lastSyncEventID: String?

    public init(
        session: AppSessionController,
        threadStore: ThreadStore? = nil,
        defaults: UserDefaults = .standard,
        externalURLOpener: @escaping @MainActor (URL) -> Bool = { NSWorkspace.shared.open($0) }
    ) {
        self.session = session
        self.threadStore = threadStore ?? ThreadStore(session: session)
        self.defaults = defaults
        self.externalURLOpener = externalURLOpener
        if let saved = defaults.stringArray(forKey: Self.collapsedSectionsDefaultsKey) {
            self.collapsedSectionIDs = Set(saved)
        }
    }

    // MARK: - Derived Collections & Metrics

    public var isCurrentUserAdmin: Bool {
        session.currentUser?.role.isAdmin == true
    }

    public var selectedBot: BotDTO? {
        guard let selectedBotID else { return bots.first }
        return bots.first(where: { $0.id == selectedBotID }) ?? bots.first
    }

    public var pinnedBots: [BotDTO] {
        bots
            .filter(\.isPinned)
            .sorted { lhs, rhs in
                if lhs.pinnedOrder != rhs.pinnedOrder {
                    return lhs.pinnedOrder < rhs.pinnedOrder
                }
                if lhs.sortOrder != rhs.sortOrder {
                    return lhs.sortOrder < rhs.sortOrder
                }
                return lhs.name.localizedCaseInsensitiveCompare(rhs.name) == .orderedAscending
            }
    }

    public var orderedSections: [BotSectionDTO] {
        sections.sorted { lhs, rhs in
            if lhs.sortOrder != rhs.sortOrder {
                return lhs.sortOrder < rhs.sortOrder
            }
            return lhs.createdAt < rhs.createdAt
        }
    }

    public func unpinnedBots(inSectionID sectionID: String?) -> [BotDTO] {
        bots
            .filter { !$0.isPinned && normalizedSectionID($0.sectionID) == normalizedSectionID(sectionID) }
            .sorted { lhs, rhs in
                if lhs.sortOrder != rhs.sortOrder {
                    return lhs.sortOrder < rhs.sortOrder
                }
                let lhsDate = lhs.lastMessageAt ?? lhs.createdAt
                let rhsDate = rhs.lastMessageAt ?? rhs.createdAt
                if lhsDate != rhsDate {
                    return lhsDate > rhsDate
                }
                return lhs.name.localizedCaseInsensitiveCompare(rhs.name) == .orderedAscending
            }
    }

    public func unreadCount(forBotID botID: String) -> Int64 {
        bots.first(where: { $0.id == botID })?.unreadCount ?? 0
    }

    public var totalUnreadCount: Int64 {
        bots.reduce(0) { $0 + max(0, $1.unreadCount) }
    }

    public func bot(for id: String) -> BotDTO? {
        bots.first(where: { $0.id == id })
    }

    // MARK: - Lifecycle & Bootstrap

    public func start() {
        guard syncTask == nil else { return }
        syncTask = Task { @MainActor [weak self] in
            guard let self else { return }
            await self.refreshWorkspace()
            await self.runSyncEventLoop()
        }
    }

    public func stop() {
        syncTask?.cancel()
        syncTask = nil
        isSyncConnected = false
        threadStore.cancelAllStreams()
    }

    /// Loads bots, sections, and (if admin) pending user badge count.
    public func refreshWorkspace() async {
        guard let client = try? session.activeAPIClient() else { return }
        isLoading = true
        defer { isLoading = false }

        do {
            let bootstrap = try await client.syncBootstrap()
            bots = bootstrap.bots
            sections = bootstrap.botSections
            lastChangeSeq = max(lastChangeSeq, bootstrap.changeSeq)
            ensureValidSelection()
            lastError = nil
        } catch {
            // Fallback to individual list endpoints if bootstrap fails on older/partial mocks.
            do {
                async let botsResp = client.listBots()
                async let secsResp = client.listBotSections()
                let (b, s) = try await (botsResp, secsResp)
                bots = b.bots
                sections = s.sections
                ensureValidSelection()
                lastError = nil
            } catch {
                lastError = session.localizedError(error)
            }
        }

        if let currentBotID = selectedBotID {
            await threadStore.loadInitialMessagesIfNeeded(botID: currentBotID)
        }

        await refreshPendingAdminUserCount()
    }

    public func seedForPreviewOrTest(bots: [BotDTO], sections: [BotSectionDTO] = [], selectedBotID: String? = nil) {
        self.bots = bots
        self.sections = sections
        self.selectedBotID = selectedBotID ?? bots.first?.id
    }

    // MARK: - Selection & Section Collapse

    public func selectBot(_ botID: String) {
        guard bots.contains(where: { $0.id == botID }) else { return }
        selectedBotID = botID
        Task { @MainActor [weak self] in
            guard let self else { return }
            await self.threadStore.loadInitialMessagesIfNeeded(botID: botID)
            if self.unreadCount(forBotID: botID) > 0 {
                await self.markRead(botID: botID)
            }
        }
    }

    public func toggleSectionCollapsed(_ sectionID: String) {
        if collapsedSectionIDs.contains(sectionID) {
            collapsedSectionIDs.remove(sectionID)
        } else {
            collapsedSectionIDs.insert(sectionID)
        }
        defaults.set(Array(collapsedSectionIDs), forKey: Self.collapsedSectionsDefaultsKey)
    }

    public func isSectionCollapsed(_ sectionID: String) -> Bool {
        collapsedSectionIDs.contains(sectionID)
    }

    // MARK: - Bot Actions

    public func togglePin(botID: String) async {
        guard let target = bot(for: botID),
              let client = try? session.activeAPIClient() else { return }
        let nextPinned = !target.isPinned
        do {
            let resp = try await client.organizeBot(
                id: botID,
                OrganizeBotRequest(isPinned: nextPinned)
            )
            applyOrganizedBots(resp)
        } catch {
            lastError = session.localizedError(error)
        }
    }

    public func markRead(botID: String) async {
        guard let target = bot(for: botID),
              let client = try? session.activeAPIClient() else { return }
        let seq = max(target.lastMessageSeq, threadStore.state(for: botID).ledger.newestPersistedSeq)
        guard seq > 0 else { return }
        do {
            let updated = try await client.markBotRead(id: botID, lastReadSeq: seq)
            upsertBot(updated)
        } catch {
            lastError = session.localizedError(error)
        }
    }

    public func moveBot(_ botID: String, toSectionID sectionID: String?) async {
        guard let client = try? session.activeAPIClient() else { return }
        let req = OrganizeBotRequest(
            isPinned: false,
            sectionID: sectionID,
            clearSection: sectionID == nil ? true : nil
        )
        do {
            let resp = try await client.organizeBot(id: botID, req)
            applyOrganizedBots(resp)
        } catch {
            lastError = session.localizedError(error)
        }
    }

    public func reorderBot(
        _ botID: String,
        isPinned: Bool? = nil,
        sectionID: String? = nil,
        clearSection: Bool? = nil,
        targetIndex: Int? = nil,
        orderedBotIDs: [String]? = nil
    ) async {
        guard let client = try? session.activeAPIClient() else { return }
        let req = OrganizeBotRequest(
            isPinned: isPinned,
            sectionID: sectionID,
            clearSection: clearSection,
            targetIndex: targetIndex,
            orderedBotIDs: orderedBotIDs
        )
        do {
            let resp = try await client.organizeBot(id: botID, req)
            applyOrganizedBots(resp)
        } catch {
            lastError = session.localizedError(error)
        }
    }

    @discardableResult
    public func createBot(
        name: String,
        avatarIcon: BotAvatarShape,
        avatarColor: BotAvatarColorID
    ) async throws -> BotDTO {
        let client = try session.activeAPIClient()
        let trimmed = name.trimmingCharacters(in: .whitespacesAndNewlines)
        let created = try await client.createBot(
            CreateBotRequest(
                name: trimmed,
                avatarIcon: avatarIcon.rawValue,
                avatarColor: avatarColor.rawValue
            )
        )
        upsertBot(created)
        selectedBotID = created.id
        return created
    }

    public func renameBot(id: String, name: String) async throws -> BotDTO {
        let trimmed = name.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else {
            throw FairyAPIError.httpError(
                statusCode: 400,
                apiError: APIErrorDTO(code: .validation, message: "Bot name cannot be empty")
            )
        }
        let client = try session.activeAPIClient()
        let updated = try await client.updateBot(id: id, UpdateBotRequest(name: trimmed))
        upsertBot(updated)
        return updated
    }

    public func updateBotAvatar(
        id: String,
        shape: BotAvatarShape,
        color: BotAvatarColorID
    ) async throws -> BotDTO {
        let client = try session.activeAPIClient()
        let updated = try await client.updateBot(
            id: id,
            UpdateBotRequest(avatarIcon: shape.rawValue, avatarColor: color.rawValue)
        )
        upsertBot(updated)
        return updated
    }

    public func deleteBot(id: String) async throws {
        guard let target = bot(for: id) else { return }
        guard !target.isDefault else {
            throw FairyAPIError.httpError(
                statusCode: 403,
                apiError: APIErrorDTO(code: .defaultBotProtected, message: "Default assistant cannot be deleted")
            )
        }
        let client = try session.activeAPIClient()
        _ = try await client.deleteBot(id: id)
        bots.removeAll { $0.id == id }
        threadStore.removeBotState(botID: id)
        ensureValidSelection()
    }

    // MARK: - Admin Badge & One-Click `/admin` SSO Handoff

    /// Queries pending registration users ONLY when the signed-in account is an admin/owner.
    public func refreshPendingAdminUserCount() async {
        guard isCurrentUserAdmin else {
            pendingAdminUserCount = 0
            return
        }
        guard let client = try? session.activeAPIClient() else { return }
        do {
            let token = try await client.authActor.validAccessToken()
            var components = URLComponents(url: client.baseURL.appendingPathComponent("v1/admin/users"), resolvingAgainstBaseURL: false)
            components?.queryItems = [URLQueryItem(name: "status", value: "pending")]
            guard let url = components?.url else { return }
            let request = HTTPRequest(
                method: "GET",
                url: url,
                headers: [
                    "Accept": "application/json",
                    "Authorization": "Bearer \(token)",
                    FairyAPIClient.acceptLanguageHeader: session.languageCoordinator.acceptLanguageHeader,
                    FairyAPIClient.clientPlatformHeader: DevicePlatform.macos.rawValue,
                    FairyAPIClient.timezoneHeader: TimeZone.current.identifier,
                ]
            )
            let response = try await client.transport.send(request)
            guard (200..<300).contains(response.statusCode) else { return }
            let envelope = try FairyJSON.decoder.decode(RawAPIEnvelope<AdminPendingUsersListResponse>.self, from: response.body)
            pendingAdminUserCount = envelope.data?.users.count ?? 0
        } catch {
            // Non-fatal badge poll error; keep previous count.
        }
    }

    /// Requests a 30-second one-time SSO code from `POST /v1/auth/admin-handoff` and opens
    /// `<serverBaseURL>/admin/sso#code=<code>` in the default system browser.
    /// The `#code=` fragment is never written to logs.
    @discardableResult
    public func openAdminConsole() async throws -> URL {
        guard isCurrentUserAdmin else {
            throw FairyAPIError.httpError(
                statusCode: 403,
                apiError: APIErrorDTO(code: .forbidden, message: "Administrator role required")
            )
        }
        let client = try session.activeAPIClient()
        let token = try await client.authActor.validAccessToken()
        let url = client.baseURL.appendingPathComponent("v1/auth/admin-handoff")
        let req = HTTPRequest(
            method: "POST",
            url: url,
            headers: [
                "Accept": "application/json",
                "Content-Type": "application/json",
                "Authorization": "Bearer \(token)",
                FairyAPIClient.acceptLanguageHeader: session.languageCoordinator.acceptLanguageHeader,
                FairyAPIClient.clientPlatformHeader: DevicePlatform.macos.rawValue,
                FairyAPIClient.timezoneHeader: TimeZone.current.identifier,
            ],
            body: Data("{}".utf8)
        )
        let response = try await client.transport.send(req)
        guard (200..<300).contains(response.statusCode) else {
            throw FairyAPIError.httpError(
                statusCode: response.statusCode,
                apiError: APIErrorDTO(code: .internal, message: "Admin handoff failed")
            )
        }
        let envelope = try FairyJSON.decoder.decode(RawAPIEnvelope<AdminHandoffResponse>.self, from: response.body)
        guard let code = envelope.data?.code.trimmingCharacters(in: .whitespacesAndNewlines), !code.isEmpty else {
            throw FairyAPIError.decodingError("Missing handoff code")
        }

        let baseString = client.baseURL.absoluteString.trimmingCharacters(in: CharacterSet(charactersIn: "/"))
        guard let handoffURL = URL(string: "\(baseString)/admin/sso#code=\(code)") else {
            throw FairyAPIError.invalidServerURL(baseString)
        }
        _ = externalURLOpener(handoffURL)
        return handoffURL
    }

    // MARK: - Realtime Sync SSE Loop

    private func runSyncEventLoop() async {
        var backoffSeconds: Double = 1.0
        while !Task.isCancelled {
            guard let client = try? session.activeAPIClient() else {
                try? await Task.sleep(nanoseconds: 1_000_000_000)
                continue
            }
            do {
                let stream = try await client.streamSyncEvents(lastEventID: lastSyncEventID)
                isSyncConnected = true
                backoffSeconds = 1.0
                for try await event in stream {
                    if let id = event.id, !id.isEmpty {
                        lastSyncEventID = id
                    }
                    await handleRawSyncSSEEvent(event)
                }
            } catch {
                if Task.isCancelled { break }
                isSyncConnected = false
            }

            if Task.isCancelled { break }
            isSyncConnected = false
            let delayNs = UInt64(backoffSeconds * 1_000_000_000)
            try? await Task.sleep(nanoseconds: delayNs)
            backoffSeconds = min(15.0, backoffSeconds * 2.0)

            // Catch up missed changes after reconnect.
            await catchUpSyncChanges()
        }
    }

    private func catchUpSyncChanges() async {
        guard lastChangeSeq > 0, let client = try? session.activeAPIClient() else {
            await refreshWorkspace()
            return
        }
        do {
            let changes = try await client.syncChanges(sinceSeq: lastChangeSeq, limit: 200)
            if changes.resetNeeded == true {
                await refreshWorkspace()
                return
            }
            for item in changes.events {
                applySyncChangeEvent(item)
            }
            lastChangeSeq = max(lastChangeSeq, changes.latestSeq)
        } catch {
            // Reconnect retry loop will recover.
        }
    }

    public func handleRawSyncSSEEvent(_ sseEvent: SSEEvent) async {
        guard let data = sseEvent.data.data(using: .utf8),
              let envelope = try? FairyJSON.decoder.decode(SyncEventEnvelope.self, from: data) else {
            return
        }
        if let seq = envelope.changeSeq {
            lastChangeSeq = max(lastChangeSeq, seq)
        }
        await applySyncEnvelope(envelope)
    }

    public func applySyncEnvelope(_ envelope: SyncEventEnvelope) async {
        switch envelope.event {
        case .botUpdated:
            if let bot = try? envelope.data?.decode(BotDTO.self) {
                upsertBot(bot)
            } else {
                await reloadBotsAndSections()
            }

        case .botSectionUpdated:
            await reloadBotsAndSections()

        case .messageCreated:
            if let created = try? envelope.data?.decode(MessageCreatedEventData.self) {
                threadStore.applySyncedMessage(created.message)
                updateBotPreviewFromMessage(created.message)
            }

        case .runStarted:
            if let dict = envelope.data?.objectValue,
               let botID = dict["bot_id"]?.stringValue,
               let runID = dict["run_id"]?.stringValue {
                threadStore.attachToActiveRunIfNeeded(botID: botID, runID: runID)
            }

        case .runFinished:
            if let finished = try? envelope.data?.decode(RunFinishedEventData.self) {
                if let preview = finished.preview, !preview.isEmpty {
                    updateBotPreviewText(botID: finished.botID, preview: preview)
                }
                if selectedBotID == finished.botID {
                    await threadStore.refreshMessages(botID: finished.botID)
                }
            }

        case .approvalUpdated, .approvalProgress:
            if let updated = try? envelope.data?.decode(ApprovalUpdatedEventData.self) {
                threadStore.applyApprovalUpdate(botID: updated.botID, approval: updated.approval)
            }

        case .questionUpdated:
            if let updated = try? envelope.data?.decode(QuestionUpdatedEventData.self) {
                threadStore.applyQuestionUpdate(botID: updated.botID, question: updated.question)
            }

        case .userUpdated, .accountRevoked:
            await session.handleForegroundRecovery()
            await refreshPendingAdminUserCount()

        default:
            break
        }
    }

    private func applySyncChangeEvent(_ event: SyncEventDTO) {
        switch event.entityType {
        case .bot:
            if event.op == .delete {
                bots.removeAll { $0.id == event.entityID }
                ensureValidSelection()
            } else if let bot = try? event.payload?.decode(BotDTO.self) {
                upsertBot(bot)
            }
        case .botSection:
            if event.op == .delete {
                sections.removeAll { $0.id == event.entityID }
            } else if let sec = try? event.payload?.decode(BotSectionDTO.self) {
                if let idx = sections.firstIndex(where: { $0.id == sec.id }) {
                    sections[idx] = sec
                } else {
                    sections.append(sec)
                }
            }
        case .message:
            if event.op == .delete {
                for state in threadStore.threadsByBotID.values {
                    state.ledger.tombstoneMessage(id: event.entityID)
                    state.bumpVersion()
                }
            } else if let msg = try? event.payload?.decode(MessageDTO.self) {
                threadStore.applySyncedMessage(msg)
                updateBotPreviewFromMessage(msg)
            }
        default:
            break
        }
    }

    private func reloadBotsAndSections() async {
        guard let client = try? session.activeAPIClient() else { return }
        if let b = try? await client.listBots() {
            bots = b.bots
            ensureValidSelection()
        }
        if let s = try? await client.listBotSections() {
            sections = s.sections
        }
    }

    private func applyOrganizedBots(_ response: OrganizeBotResponse) {
        if !response.bots.isEmpty {
            bots = response.bots
        } else {
            upsertBot(response.bot)
        }
        ensureValidSelection()
    }

    private func upsertBot(_ bot: BotDTO) {
        if let idx = bots.firstIndex(where: { $0.id == bot.id }) {
            bots[idx] = bot
        } else {
            bots.append(bot)
        }
        ensureValidSelection()
    }

    private func updateBotPreviewFromMessage(_ message: MessageDTO) {
        guard let idx = bots.firstIndex(where: { $0.id == message.botID }) else { return }
        let existing = bots[idx]
        let preview = PreviewMarkdownStripper.strip(message.content)
        let isCurrentlySelected = selectedBotID == message.botID
        let nextUnread: Int64
        if isCurrentlySelected || message.role == .user {
            nextUnread = existing.unreadCount
        } else {
            nextUnread = existing.unreadCount + 1
        }
        bots[idx] = BotDTO(
            id: existing.id,
            userID: existing.userID,
            name: existing.name,
            avatarIcon: existing.avatarIcon,
            avatarColor: existing.avatarColor,
            sectionID: existing.sectionID,
            sortOrder: existing.sortOrder,
            pinnedOrder: existing.pinnedOrder,
            isPinned: existing.isPinned,
            isDefault: existing.isDefault,
            allowClientTools: existing.allowClientTools,
            lastMessageSeq: max(existing.lastMessageSeq, message.seq),
            lastMessageAt: message.createdAt,
            lastMessagePreview: preview.isEmpty ? existing.lastMessagePreview : preview,
            lastReadSeq: isCurrentlySelected ? max(existing.lastReadSeq, message.seq) : existing.lastReadSeq,
            unreadCount: nextUnread,
            activeRunID: existing.activeRunID,
            createdAt: existing.createdAt,
            updatedAt: message.updatedAt
        )
    }

    private func updateBotPreviewText(botID: String, preview: String) {
        guard let idx = bots.firstIndex(where: { $0.id == botID }) else { return }
        let existing = bots[idx]
        let stripped = PreviewMarkdownStripper.strip(preview)
        guard !stripped.isEmpty else { return }
        bots[idx] = BotDTO(
            id: existing.id,
            userID: existing.userID,
            name: existing.name,
            avatarIcon: existing.avatarIcon,
            avatarColor: existing.avatarColor,
            sectionID: existing.sectionID,
            sortOrder: existing.sortOrder,
            pinnedOrder: existing.pinnedOrder,
            isPinned: existing.isPinned,
            isDefault: existing.isDefault,
            allowClientTools: existing.allowClientTools,
            lastMessageSeq: existing.lastMessageSeq,
            lastMessageAt: existing.lastMessageAt,
            lastMessagePreview: stripped,
            lastReadSeq: existing.lastReadSeq,
            unreadCount: existing.unreadCount,
            activeRunID: nil,
            createdAt: existing.createdAt,
            updatedAt: Date()
        )
    }

    private func ensureValidSelection() {
        if let selectedBotID, bots.contains(where: { $0.id == selectedBotID }) {
            return
        }
        selectedBotID = bots.first(where: \.isDefault)?.id ?? bots.first?.id
    }

    private func normalizedSectionID(_ id: String?) -> String? {
        guard let trimmed = id?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else {
            return nil
        }
        return trimmed
    }
}
