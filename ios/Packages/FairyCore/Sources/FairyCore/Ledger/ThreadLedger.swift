import Foundation

/// Monotonic ticket issued before an async REST message fetch so stale out-of-order
/// responses can be deterministically discarded by `ThreadLedger`.
public struct FetchTicket: Sendable, Equatable, Hashable {
    public let seq: UInt64
    public let requestedAt: Date

    public init(seq: UInt64, requestedAt: Date = Date()) {
        self.seq = seq
        self.requestedAt = requestedAt
    }
}

/// Outcome of applying a REST snapshot to `ThreadLedger`.
public enum SnapshotApplyResult: Sendable, Equatable {
    case applied
    case ignoredStaleTicket
}

/// Deterministic, value-type message ledger for a single Bot conversation.
///
/// Invariants:
/// 1. Stale `FetchTicket` snapshots (older than `lastAppliedSnapshotSeq`) are dropped.
/// 2. While `activeRunID` is live, REST snapshots MUST NEVER overwrite or regress active run
///    streaming text, status, or `<fairy_status>` banners.
/// 3. Optimistic user messages (`clientMsgID`) swap seamlessly in-place with server confirmations
///    under the exact same `RowKeys` key.
/// 4. V2.11 multi-bubble assistant messages under the same `runID` are preserved in order.
/// 5. Approvals and questions follow terminal monotonicity (terminal states never revert to `.pending`).
/// 6. Older-page `before_seq` prepends deduplicate by server ID and `RowKey` and honor tombstones.
public struct ThreadLedger: Sendable, Equatable {
    public let botID: String
    public private(set) var messagesByKey: [String: MessageDTO]
    public private(set) var liveWriteKeys: Set<String>
    public private(set) var tombstones: Set<String>
    public private(set) var activeRunID: String?
    public private(set) var activeStatusText: String?
    public private(set) var hasMoreBefore: Bool
    public private(set) var lastIssuedTicketSeq: UInt64
    public private(set) var lastAppliedSnapshotSeq: UInt64

    public init(
        botID: String,
        initialMessages: [MessageDTO] = [],
        hasMoreBefore: Bool = false
    ) {
        self.botID = botID
        self.messagesByKey = [:]
        self.liveWriteKeys = []
        self.tombstones = []
        self.activeRunID = nil
        self.activeStatusText = nil
        self.hasMoreBefore = hasMoreBefore
        self.lastIssuedTicketSeq = 0
        self.lastAppliedSnapshotSeq = 0

        for msg in initialMessages {
            let key = RowKeys.key(for: msg)
            self.messagesByKey[key] = msg
        }
    }

    /// Issues a monotonically increasing `FetchTicket` for a REST snapshot request.
    public mutating func issueFetchTicket(now: Date = Date()) -> FetchTicket {
        lastIssuedTicketSeq &+= 1
        return FetchTicket(seq: lastIssuedTicketSeq, requestedAt: now)
    }

    /// Ordered, deduplicated render-ready messages with stable `RowKeys` IDs.
    public var keyedMessages: [KeyedMessage] {
        RowKeys.keyed(orderedMessages)
    }

    /// Ordered raw `MessageDTO` array sorted deterministically by conversation timeline order.
    public var orderedMessages: [MessageDTO] {
        messagesByKey.values.sorted(by: Self.compareTimelineOrder)
    }

    /// Minimum persisted server `seq` (> 0) for `before_seq` pagination.
    public var oldestPersistedSeq: Int64? {
        messagesByKey.values.filter { $0.seq > 0 }.map(\.seq).min()
    }

    /// Maximum persisted server `seq` (> 0) for mark-read and `after_seq` catch-up.
    public var newestPersistedSeq: Int64 {
        messagesByKey.values.map(\.seq).max() ?? 0
    }

    // MARK: - Snapshot & Pagination

    @discardableResult
    public mutating func applySnapshot(
        _ messages: [MessageDTO],
        ticket: FetchTicket,
        hasMoreBefore: Bool
    ) -> SnapshotApplyResult {
        guard ticket.seq >= lastAppliedSnapshotSeq else {
            return .ignoredStaleTicket
        }
        lastAppliedSnapshotSeq = ticket.seq
        self.hasMoreBefore = hasMoreBefore

        var incomingKeys = Set<String>()
        for incoming in messages {
            guard !isTombstoned(incoming) else { continue }
            let key = resolveCanonicalKey(for: incoming)
            incomingKeys.insert(key)

            if let existing = messagesByKey[key] {
                if isProtectedActiveRunMessage(existing, incoming: incoming) {
                    // Preserve live streaming content/status; only merge safe metadata (seq, terminal cards).
                    messagesByKey[key] = mergeSnapshotIntoProtectedLiveMessage(existing: existing, incoming: incoming)
                } else {
                    messagesByKey[key] = mergePreservingTerminalCards(existing: existing, incoming: incoming)
                }
            } else {
                messagesByKey[key] = incoming
            }
        }

        // Keep liveWrites and activeRun messages even if the REST snapshot raced ahead of persistence.
        // Drop only stale non-live, non-active messages that are no longer in the authoritative snapshot
        // and fall within the snapshot's seq range.
        let snapshotMinSeq = messages.filter { $0.seq > 0 }.map(\.seq).min()
        if let minSeq = snapshotMinSeq {
            for (key, existing) in messagesByKey {
                if incomingKeys.contains(key) || liveWriteKeys.contains(key) {
                    continue
                }
                if let activeRunID, existing.runID == activeRunID {
                    continue
                }
                if existing.seq >= minSeq {
                    messagesByKey.removeValue(forKey: key)
                }
            }
        }

        return .applied
    }

    /// Prepends an older page loaded via `before_seq`, deduplicating by server ID and `RowKey`.
    public mutating func prependOlderPage(_ messages: [MessageDTO], hasMoreBefore: Bool) {
        self.hasMoreBefore = hasMoreBefore
        for incoming in messages {
            guard !isTombstoned(incoming) else { continue }
            let key = resolveCanonicalKey(for: incoming)
            if let existing = messagesByKey[key] {
                if isProtectedActiveRunMessage(existing, incoming: incoming) {
                    messagesByKey[key] = mergeSnapshotIntoProtectedLiveMessage(existing: existing, incoming: incoming)
                } else {
                    messagesByKey[key] = mergePreservingTerminalCards(existing: existing, incoming: incoming)
                }
            } else {
                messagesByKey[key] = incoming
            }
        }
    }

    // MARK: - Optimistic Send & Server Confirmation

    public mutating func recordOptimisticUserMessage(_ message: MessageDTO) {
        let key = RowKeys.key(for: message)
        tombstones.remove(key)
        tombstones.remove(message.id)
        messagesByKey[key] = message
        liveWriteKeys.insert(key)
    }

    /// Applies HTTP 201 `SendMessageResponse`, swapping the optimistic user message in-place under
    /// the same `RowKey`, tombstoning superseded messages, and activating `runID`.
    public mutating func applySendResponse(_ response: SendMessageResponse) {
        let userKey = resolveCanonicalKey(for: response.userMessage)
        messagesByKey[userKey] = response.userMessage
        liveWriteKeys.remove(userKey)

        if let superseded = response.supersededMessageIDs {
            for id in superseded {
                tombstoneMessage(id: id)
            }
        }

        if !response.runID.isEmpty {
            activeRunID = response.runID
        }

        if response.hasAssistantMessage, let assistant = response.assistantMessage {
            let assistantKey = resolveCanonicalKey(for: assistant)
            tombstones.remove(assistantKey)
            tombstones.remove(assistant.id)
            messagesByKey[assistantKey] = assistant
            liveWriteKeys.insert(assistantKey)
        }
    }

    // MARK: - Live Run SSE Events

    public mutating func beginRun(runID: String, initialAssistantMessage: MessageDTO? = nil) {
        activeRunID = runID
        if let msg = initialAssistantMessage {
            let key = resolveCanonicalKey(for: msg)
            tombstones.remove(key)
            tombstones.remove(msg.id)
            messagesByKey[key] = msg
            liveWriteKeys.insert(key)
        }
    }

    public mutating func applyStreamStatus(runID: String, messageID: String, text: String) {
        if activeRunID == nil {
            activeRunID = runID
        }
        guard activeRunID == runID else { return }
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        activeStatusText = trimmed.isEmpty ? nil : trimmed
        if let key = findKey(messageID: messageID) {
            liveWriteKeys.insert(key)
        }
    }

    /// Appends an SSE delta chunk to the active streaming assistant message.
    public mutating func applyStreamDelta(
        runID: String,
        messageID: String,
        deltaText: String,
        userID: String = "",
        now: Date = Date()
    ) {
        if activeRunID == nil {
            activeRunID = runID
        }
        guard activeRunID == runID else { return }

        if let existingKey = findKey(messageID: messageID), var existing = messagesByKey[existingKey] {
            existing.content += deltaText
            if existing.status != .streaming {
                existing.status = .streaming
            }
            existing.updatedAt = now
            if let parsedStatus = FairyStatusParser.parse(existing.content).statusText {
                activeStatusText = parsedStatus
            }
            messagesByKey[existingKey] = existing
            liveWriteKeys.insert(existingKey)
        } else {
            let placeholder = MessageDTO(
                id: messageID,
                botID: botID,
                userID: userID,
                seq: newestPersistedSeq + 1,
                role: .assistant,
                content: deltaText,
                status: .streaming,
                runID: runID,
                createdAt: now,
                updatedAt: now
            )
            let key = RowKeys.key(for: placeholder)
            if let parsedStatus = FairyStatusParser.parse(placeholder.content).statusText {
                activeStatusText = parsedStatus
            }
            messagesByKey[key] = placeholder
            liveWriteKeys.insert(key)
        }
    }

    /// Applies a V2.11 `message_bubble` SSE event, preserving earlier bubbles in the same run.
    /// Ignores stale bubbles from non-active runs while another run is active.
    public mutating func applyMessageBubble(_ payload: SSEMessageBubblePayload) {
        if activeRunID == nil {
            activeRunID = payload.runID
        }
        guard activeRunID == payload.runID else { return }
        let key = resolveCanonicalKey(for: payload.message)
        tombstones.remove(key)
        tombstones.remove(payload.message.id)
        if let existing = messagesByKey[key] {
            messagesByKey[key] = mergePreservingTerminalCards(existing: existing, incoming: payload.message)
        } else {
            messagesByKey[key] = payload.message
        }
        liveWriteKeys.insert(key)
    }

    public mutating func applyRunDone(runID: String, payload: SSEDonePayload) {
        if let messages = payload.messages, !messages.isEmpty {
            for msg in messages {
                upsertAuthoritativeMessage(msg)
            }
        } else if let msg = payload.message {
            upsertAuthoritativeMessage(msg)
        }
        if activeRunID == runID {
            activeRunID = nil
            activeStatusText = nil
        }
    }

    public mutating func applyRunStopped(runID: String, payload: SSEStoppedPayload) {
        if payload.emptyCanceled {
            if let msg = payload.message {
                tombstoneMessage(id: msg.id)
            } else {
                // Remove empty streaming placeholder(s) for this run.
                for (key, msg) in messagesByKey where msg.runID == runID && msg.content.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                    tombstones.insert(key)
                    tombstones.insert(msg.id)
                    messagesByKey.removeValue(forKey: key)
                    liveWriteKeys.remove(key)
                }
            }
        } else if let msg = payload.message {
            upsertAuthoritativeMessage(msg)
        }
        if activeRunID == runID {
            activeRunID = nil
            activeStatusText = nil
        }
    }

    public mutating func applyRunError(runID: String) {
        for (key, var msg) in messagesByKey where msg.runID == runID && msg.status == .streaming {
            msg.status = .failed
            messagesByKey[key] = msg
            liveWriteKeys.remove(key)
        }
        if activeRunID == runID {
            activeRunID = nil
            activeStatusText = nil
        }
    }

    // MARK: - Sync Upserts & Interactive Cards

    /// Applies an authoritative message from `/v1/sync/events` or `/v1/sync/changes`.
    public mutating func applySyncedMessage(_ message: MessageDTO) {
        guard !isTombstoned(message) else { return }
        let key = resolveCanonicalKey(for: message)
        if let existing = messagesByKey[key] {
            if isProtectedActiveRunMessage(existing, incoming: message) {
                messagesByKey[key] = mergeSnapshotIntoProtectedLiveMessage(existing: existing, incoming: message)
                return
            }
            messagesByKey[key] = mergePreservingTerminalCards(existing: existing, incoming: message)
        } else {
            messagesByKey[key] = message
        }
        if message.status != .streaming {
            liveWriteKeys.remove(key)
        }
    }

    public mutating func tombstoneMessage(id: String) {
        tombstones.insert(id)
        tombstones.insert(RowKeys.serverKey(id))
        if let key = findKey(messageID: id) {
            tombstones.insert(key)
            messagesByKey.removeValue(forKey: key)
            liveWriteKeys.remove(key)
        }
    }

    /// Updates or inserts a `ToolApprovalDTO` on its owning message, enforcing terminal monotonicity.
    public mutating func applyApprovalUpdate(_ approval: ToolApprovalDTO) {
        guard let key = findKey(messageID: approval.messageID), var msg = messagesByKey[key] else {
            return
        }
        var approvals = msg.approvals ?? []
        if let idx = approvals.firstIndex(where: { $0.id == approval.id }) {
            let current = approvals[idx]
            if current.status.isTerminal && !approval.status.isTerminal {
                return
            }
            approvals[idx] = approval
        } else {
            approvals.append(approval)
        }
        msg.approvals = approvals
        messagesByKey[key] = msg
    }

    /// Updates or inserts a `QuestionDTO` on its owning message, enforcing terminal monotonicity.
    public mutating func applyQuestionUpdate(_ question: QuestionDTO) {
        guard let key = findKey(messageID: question.messageID), var msg = messagesByKey[key] else {
            return
        }
        var questions = msg.questions ?? []
        if let idx = questions.firstIndex(where: { $0.id == question.id }) {
            let current = questions[idx]
            if current.status.isTerminal && !question.status.isTerminal {
                return
            }
            questions[idx] = question
        } else {
            questions.append(question)
        }
        msg.questions = questions
        messagesByKey[key] = msg
    }

    /// Looks up a `BrowserHandoffDTO` by ID across messages currently stored in the ledger.
    public func browserHandoff(id: String) -> BrowserHandoffDTO? {
        for msg in messagesByKey.values {
            if let found = msg.browserHandoffs?.first(where: { $0.id == id }) {
                return found
            }
        }
        return nil
    }

    /// Updates or inserts a `BrowserHandoffDTO` on its owning message, enforcing terminal monotonicity.
    public mutating func applyBrowserHandoffUpdate(_ handoff: BrowserHandoffDTO) {
        guard let key = findKey(messageID: handoff.messageID), var msg = messagesByKey[key] else {
            return
        }
        var handoffs = msg.browserHandoffs ?? []
        if let idx = handoffs.firstIndex(where: { $0.id == handoff.id }) {
            let current = handoffs[idx]
            if current.status.isTerminal && !handoff.status.isTerminal {
                return
            }
            handoffs[idx] = handoff
        } else {
            handoffs.append(handoff)
        }
        msg.browserHandoffs = handoffs
        messagesByKey[key] = msg
    }

    public mutating func applyUIBlock(_ block: UIBlockDTO, messageID: String) {
        guard let key = findKey(messageID: messageID), var msg = messagesByKey[key] else { return }
        var blocks = msg.uiBlocks ?? []
        if let idx = blocks.firstIndex(where: { $0.blockID == block.blockID }) {
            blocks[idx] = block
        } else {
            blocks.append(block)
        }
        msg.uiBlocks = blocks
        messagesByKey[key] = msg
    }

    public mutating func applyTodoUpdate(_ items: [TodoItemDTO], messageID: String) {
        guard let key = findKey(messageID: messageID), var msg = messagesByKey[key] else { return }
        msg.todoItems = items
        messagesByKey[key] = msg
    }

    // MARK: - Private Helpers

    private mutating func upsertAuthoritativeMessage(_ msg: MessageDTO) {
        let key = resolveCanonicalKey(for: msg)
        tombstones.remove(key)
        tombstones.remove(msg.id)
        if let existing = messagesByKey[key] {
            messagesByKey[key] = mergePreservingTerminalCards(existing: existing, incoming: msg)
        } else {
            messagesByKey[key] = msg
        }
        liveWriteKeys.remove(key)
    }

    private func isTombstoned(_ message: MessageDTO) -> Bool {
        if tombstones.contains(message.id) || tombstones.contains(RowKeys.serverKey(message.id)) {
            return true
        }
        let key = RowKeys.key(for: message)
        return tombstones.contains(key)
    }

    private func findKey(messageID: String) -> String? {
        let serverKey = RowKeys.serverKey(messageID)
        if messagesByKey[serverKey] != nil {
            return serverKey
        }
        return messagesByKey.first(where: { $0.value.id == messageID })?.key
    }

    private mutating func resolveCanonicalKey(for message: MessageDTO) -> String {
        let primaryKey = RowKeys.key(for: message)
        if messagesByKey[primaryKey] != nil {
            return primaryKey
        }
        // If an existing entry was stored under serverKey before clientMsgID was known, migrate it.
        let serverKey = RowKeys.serverKey(message.id)
        if primaryKey != serverKey, let existing = messagesByKey.removeValue(forKey: serverKey) {
            messagesByKey[primaryKey] = existing
            if liveWriteKeys.remove(serverKey) != nil {
                liveWriteKeys.insert(primaryKey)
            }
            return primaryKey
        }
        // Or if an existing entry has the same server id under another key, reuse that key.
        if let existingKey = messagesByKey.first(where: { $0.value.id == message.id })?.key {
            return existingKey
        }
        return primaryKey
    }

    private func isProtectedActiveRunMessage(_ existing: MessageDTO, incoming: MessageDTO) -> Bool {
        guard let activeRunID else { return false }
        let belongsToActiveRun = (existing.runID == activeRunID) || (incoming.runID == activeRunID)
        guard belongsToActiveRun else { return false }
        return existing.status == .streaming || liveWriteKeys.contains(RowKeys.key(for: existing))
    }

    private func mergeSnapshotIntoProtectedLiveMessage(existing: MessageDTO, incoming: MessageDTO) -> MessageDTO {
        var merged = existing
        merged.approvals = Self.mergeApprovals(existing: existing.approvals, incoming: incoming.approvals)
        merged.questions = Self.mergeQuestions(existing: existing.questions, incoming: incoming.questions)
        merged.browserHandoffs = Self.mergeBrowserHandoffs(existing: existing.browserHandoffs, incoming: incoming.browserHandoffs)
        if merged.uiBlocks == nil { merged.uiBlocks = incoming.uiBlocks }
        if merged.todoItems == nil { merged.todoItems = incoming.todoItems }
        return merged
    }

    private func mergePreservingTerminalCards(existing: MessageDTO, incoming: MessageDTO) -> MessageDTO {
        var merged = incoming
        merged.approvals = Self.mergeApprovals(existing: existing.approvals, incoming: incoming.approvals)
        merged.questions = Self.mergeQuestions(existing: existing.questions, incoming: incoming.questions)
        merged.browserHandoffs = Self.mergeBrowserHandoffs(existing: existing.browserHandoffs, incoming: incoming.browserHandoffs)
        return merged
    }

    private static func mergeApprovals(existing: [ToolApprovalDTO]?, incoming: [ToolApprovalDTO]?) -> [ToolApprovalDTO]? {
        guard let existing, !existing.isEmpty else { return incoming }
        guard let incoming, !incoming.isEmpty else { return existing }
        var map = Dictionary(uniqueKeysWithValues: incoming.map { ($0.id, $0) })
        var orderedIDs = incoming.map(\.id)
        for old in existing {
            if let next = map[old.id] {
                if old.status.isTerminal && !next.status.isTerminal {
                    map[old.id] = old
                }
            } else {
                map[old.id] = old
                orderedIDs.append(old.id)
            }
        }
        return orderedIDs.compactMap { map[$0] }
    }

    private static func mergeQuestions(existing: [QuestionDTO]?, incoming: [QuestionDTO]?) -> [QuestionDTO]? {
        guard let existing, !existing.isEmpty else { return incoming }
        guard let incoming, !incoming.isEmpty else { return existing }
        var map = Dictionary(uniqueKeysWithValues: incoming.map { ($0.id, $0) })
        var orderedIDs = incoming.map(\.id)
        for old in existing {
            if let next = map[old.id] {
                if old.status.isTerminal && !next.status.isTerminal {
                    map[old.id] = old
                }
            } else {
                map[old.id] = old
                orderedIDs.append(old.id)
            }
        }
        return orderedIDs.compactMap { map[$0] }
    }

    private static func mergeBrowserHandoffs(existing: [BrowserHandoffDTO]?, incoming: [BrowserHandoffDTO]?) -> [BrowserHandoffDTO]? {
        guard let existing, !existing.isEmpty else { return incoming }
        guard let incoming, !incoming.isEmpty else { return existing }
        var map = Dictionary(uniqueKeysWithValues: incoming.map { ($0.id, $0) })
        var orderedIDs = incoming.map(\.id)
        for old in existing {
            if let next = map[old.id] {
                if old.status.isTerminal && !next.status.isTerminal {
                    map[old.id] = old
                }
            } else {
                map[old.id] = old
                orderedIDs.append(old.id)
            }
        }
        return orderedIDs.compactMap { map[$0] }
    }

    private static func compareTimelineOrder(_ lhs: MessageDTO, _ rhs: MessageDTO) -> Bool {
        let lhsHasSeq = lhs.seq > 0
        let rhsHasSeq = rhs.seq > 0
        if lhsHasSeq && rhsHasSeq && lhs.seq != rhs.seq {
            return lhs.seq < rhs.seq
        }
        if lhsHasSeq != rhsHasSeq {
            // Unconfirmed optimistic messages (seq == 0) appear after persisted messages.
            return lhsHasSeq
        }
        if lhs.createdAt != rhs.createdAt {
            return lhs.createdAt < rhs.createdAt
        }
        let lb = lhs.bubbleIndex ?? 0
        let rb = rhs.bubbleIndex ?? 0
        if lb != rb {
            return lb < rb
        }
        return lhs.id < rhs.id
    }
}
