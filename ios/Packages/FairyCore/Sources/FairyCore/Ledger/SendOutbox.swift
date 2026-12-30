import Foundation

public enum OutboxEntryStatus: String, Sendable, Codable, Equatable, Hashable {
    case pending
    case sending
    case failed
}

/// Persistent outbound message record keyed by `clientMsgID`.
public struct OutboxEntry: Sendable, Codable, Equatable, Identifiable {
    public var id: String { clientMsgID }

    public let clientMsgID: String
    public let botID: String
    public let text: String
    public let attachmentIDs: [String]
    public let replyToMessageID: String?
    public let targetClientInstanceID: String?
    public let createdAt: Date
    public var updatedAt: Date
    public var status: OutboxEntryStatus
    public var lastError: String?
    public var retryCount: Int

    public init(
        clientMsgID: String,
        botID: String,
        text: String,
        attachmentIDs: [String] = [],
        replyToMessageID: String? = nil,
        targetClientInstanceID: String? = nil,
        createdAt: Date = Date(),
        updatedAt: Date? = nil,
        status: OutboxEntryStatus = .pending,
        lastError: String? = nil,
        retryCount: Int = 0
    ) {
        self.clientMsgID = clientMsgID
        self.botID = botID
        self.text = text
        self.attachmentIDs = attachmentIDs
        self.replyToMessageID = replyToMessageID
        self.targetClientInstanceID = targetClientInstanceID
        self.createdAt = createdAt
        self.updatedAt = updatedAt ?? createdAt
        self.status = status
        self.lastError = lastError
        self.retryCount = retryCount
    }

    /// Converts this outbox entry into an idempotent `SendMessageRequest` preserving `clientMsgID`.
    public func toSendMessageRequest(clientInstanceID: String? = nil) -> SendMessageRequest {
        SendMessageRequest(
            clientMsgID: clientMsgID,
            content: text,
            replyToMessageID: replyToMessageID,
            attachmentIDs: attachmentIDs.isEmpty ? nil : attachmentIDs,
            clientInstanceID: clientInstanceID,
            targetClientInstanceID: targetClientInstanceID
        )
    }
}

/// Per-user persistent send outbox actor with atomic JSON storage, 7-day automatic expiry,
/// retry preserving original `client_msg_id`, and atomic removal upon HTTP 201 or sync echo.
public actor SendOutbox {
    public static let defaultRetentionInterval: TimeInterval = 7 * 24 * 60 * 60

    private let baseDirectory: URL
    private let userID: String
    private let retentionInterval: TimeInterval
    private let nowProvider: @Sendable () -> Date

    private var entries: [OutboxEntry] = []
    private var loaded = false

    public init(
        baseDirectory: URL,
        userID: String,
        retentionInterval: TimeInterval = SendOutbox.defaultRetentionInterval,
        nowProvider: @escaping @Sendable () -> Date = { Date() }
    ) {
        self.baseDirectory = baseDirectory
        self.userID = userID
        self.retentionInterval = retentionInterval
        self.nowProvider = nowProvider
    }

    public var storageFileURL: URL {
        baseDirectory
            .appendingPathComponent(FairySHA256.hexDigest(of: userID), isDirectory: true)
            .appendingPathComponent("outbox.json", isDirectory: false)
    }

    /// Loads entries from disk (if not yet loaded) and prunes entries older than `retentionInterval`.
    @discardableResult
    public func loadAndPrune() throws -> [OutboxEntry] {
        if !loaded {
            if let data = try? Data(contentsOf: storageFileURL),
               let decoded = try? FairyJSON.decoder.decode([OutboxEntry].self, from: data) {
                entries = decoded
            } else {
                entries = []
            }
            loaded = true
        }
        let pruned = pruneExpiredInternal()
        if pruned {
            try persistLocked()
        }
        return entries
    }

    /// Enqueues a new outbound message and persists atomically to disk.
    @discardableResult
    public func enqueue(
        botID: String,
        text: String,
        attachmentIDs: [String] = [],
        replyToMessageID: String? = nil,
        targetClientInstanceID: String? = nil,
        clientMsgID: String = UUID().uuidString
    ) throws -> OutboxEntry {
        try ensureLoaded()
        let now = nowProvider()
        if let existing = entries.first(where: { $0.clientMsgID == clientMsgID }) {
            return existing
        }
        let entry = OutboxEntry(
            clientMsgID: clientMsgID,
            botID: botID,
            text: text,
            attachmentIDs: attachmentIDs,
            replyToMessageID: replyToMessageID,
            targetClientInstanceID: targetClientInstanceID,
            createdAt: now,
            updatedAt: now,
            status: .pending
        )
        entries.append(entry)
        _ = pruneExpiredInternal()
        try persistLocked()
        return entry
    }

    public func markSending(clientMsgID: String) throws -> OutboxEntry? {
        try ensureLoaded()
        guard let idx = entries.firstIndex(where: { $0.clientMsgID == clientMsgID }) else {
            return nil
        }
        entries[idx].status = .sending
        entries[idx].updatedAt = nowProvider()
        try persistLocked()
        return entries[idx]
    }

    public func markFailed(clientMsgID: String, error: String) throws -> OutboxEntry? {
        try ensureLoaded()
        guard let idx = entries.firstIndex(where: { $0.clientMsgID == clientMsgID }) else {
            return nil
        }
        entries[idx].status = .failed
        entries[idx].lastError = error
        entries[idx].updatedAt = nowProvider()
        try persistLocked()
        return entries[idx]
    }

    /// Transitions a failed (or pending) entry back to `.sending` while preserving the exact `clientMsgID`.
    public func prepareRetry(clientMsgID: String) throws -> OutboxEntry? {
        try ensureLoaded()
        guard let idx = entries.firstIndex(where: { $0.clientMsgID == clientMsgID }) else {
            return nil
        }
        entries[idx].status = .sending
        entries[idx].lastError = nil
        entries[idx].retryCount += 1
        entries[idx].updatedAt = nowProvider()
        try persistLocked()
        return entries[idx]
    }

    /// Atomically removes an entry after HTTP 201 confirmation or sync echo matching `clientMsgID`.
    @discardableResult
    public func confirmSent(clientMsgID: String) throws -> Bool {
        try ensureLoaded()
        let before = entries.count
        entries.removeAll { $0.clientMsgID == clientMsgID }
        guard entries.count != before else { return false }
        try persistLocked()
        return true
    }

    /// Reconciles outbox against server-synced messages, atomically removing any entry whose
    /// `clientMsgID` has already been persisted by the server.
    @discardableResult
    public func reconcileWithServerMessages(_ messages: [MessageDTO]) throws -> [String] {
        try ensureLoaded()
        let confirmedIDs = Set(messages.compactMap(\.clientMsgID).filter { !$0.isEmpty })
        guard !confirmedIDs.isEmpty else { return [] }
        let removed = entries.filter { confirmedIDs.contains($0.clientMsgID) }.map(\.clientMsgID)
        guard !removed.isEmpty else { return [] }
        entries.removeAll { confirmedIDs.contains($0.clientMsgID) }
        try persistLocked()
        return removed
    }

    public func entries(forBotID botID: String? = nil) throws -> [OutboxEntry] {
        try ensureLoaded()
        let pruned = pruneExpiredInternal()
        if pruned {
            try persistLocked()
        }
        guard let botID else { return entries }
        return entries.filter { $0.botID == botID }
    }

    /// Deletes all entries and removes the on-disk outbox file (e.g. on logout).
    public func clearAll() {
        entries.removeAll()
        loaded = true
        try? FileManager.default.removeItem(at: storageFileURL)
    }

    // MARK: - Private

    private func ensureLoaded() throws {
        if !loaded {
            _ = try loadAndPrune()
        }
    }

    private func pruneExpiredInternal() -> Bool {
        let cutoff = nowProvider().addingTimeInterval(-retentionInterval)
        let before = entries.count
        entries.removeAll { $0.createdAt < cutoff }
        return entries.count != before
    }

    private func persistLocked() throws {
        let dir = storageFileURL.deletingLastPathComponent()
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        FairyFileProtection.applyProtection(to: dir)
        let data = try FairyJSON.encoder.encode(entries)
        try data.write(to: storageFileURL, options: FairyFileProtection.atomicWriteOptions)
    }
}
