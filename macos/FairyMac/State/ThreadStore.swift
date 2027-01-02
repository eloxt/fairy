import AppKit
import FairyCore
import Foundation
import Observation
import UniformTypeIdentifiers

/// Memory-only source context badge displayed to the left of a QuickChat user bubble
/// (`24×24pt r6` app icon card or cropped region thumbnail).
/// Intentionally non-`Codable`: never persisted to disk, SQLite, or server DB; cleared on quit/logout.
public struct EphemeralMessageSourceBadge: Sendable, Equatable {
    public static let maxPreviewImageBytes: Int = 256 * 1024

    public let botID: String?
    public let bundleID: String?
    public let appName: String?
    public let snippet: String?
    public let fullExcerpt: String?
    public let isCustomRegion: Bool
    public let thumbnailPNGData: Data?
    public let previewImageData: Data?

    public init(
        botID: String? = nil,
        bundleID: String? = nil,
        appName: String? = nil,
        snippet: String? = nil,
        fullExcerpt: String? = nil,
        isCustomRegion: Bool = false,
        thumbnailPNGData: Data? = nil,
        previewImageData: Data? = nil
    ) {
        self.botID = botID
        self.bundleID = bundleID
        self.appName = appName
        self.snippet = snippet
        self.fullExcerpt = fullExcerpt
        self.isCustomRegion = isCustomRegion
        self.thumbnailPNGData = thumbnailPNGData
        if let rawPreview = previewImageData, rawPreview.count <= Self.maxPreviewImageBytes {
            self.previewImageData = rawPreview
        } else {
            self.previewImageData = nil
        }
    }

    public var renderKey: String {
        let thumbHash = Self.fnv1a64(thumbnailPNGData)
        let previewLen = previewImageData?.count ?? 0
        return "\(bundleID ?? "")|\(appName ?? "")|\(snippet ?? "")|\(isCustomRegion ? "1" : "0")|\(thumbHash)|\(previewLen)"
    }

    private static func fnv1a64(_ data: Data?) -> UInt64 {
        guard let data, !data.isEmpty else { return 0 }
        var hash: UInt64 = 0xcbf2_9ce4_8422_2325
        for byte in data {
            hash ^= UInt64(byte)
            hash &*= 0x0000_0100_0000_01b3
        }
        return hash
    }

    public var tooltipText: String? {
        let name = appName?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let snip = snippet?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if !name.isEmpty && !snip.isEmpty {
            return "\(name) · \(snip)"
        }
        if !name.isEmpty { return name }
        if !snip.isEmpty { return snip }
        return nil
    }
}

/// Pending attachment chip shown in the composer prior to sending.
public struct PendingAttachmentItem: Identifiable, Sendable, Equatable {
    public let id: UUID
    public let filename: String
    public let mimeType: String
    public let isImage: Bool
    public let localThumbnailData: Data?
    public var uploadedDTO: AttachmentDTO?
    public var isUploading: Bool
    public var uploadError: String?

    public init(
        id: UUID = UUID(),
        filename: String,
        mimeType: String,
        isImage: Bool,
        localThumbnailData: Data? = nil,
        uploadedDTO: AttachmentDTO? = nil,
        isUploading: Bool = true,
        uploadError: String? = nil
    ) {
        self.id = id
        self.filename = filename
        self.mimeType = mimeType
        self.isImage = isImage
        self.localThumbnailData = localThumbnailData
        self.uploadedDTO = uploadedDTO
        self.isUploading = isUploading
        self.uploadError = uploadError
    }
}

/// Shared per-bot conversation state container.
/// Designed so both `MainWindowController` and future M1-W3 `PopoutBotWindowController`
/// observe the exact same `BotThreadState` instance with zero duplication.
@MainActor
@Observable
public final class BotThreadState {
    public let botID: String
    public var ledger: ThreadLedger
    public var hasLoadedInitial: Bool = false
    public var needsRefresh: Bool = false
    public var isLoadingInitial: Bool = false
    public var isLoadingOlder: Bool = false
    public var isSending: Bool = false
    public var isStoppingRun: Bool = false
    public var draftText: String = ""
    public var quotedMessage: MessageDTO?
    public var pendingAttachments: [PendingAttachmentItem] = []
    public var lastError: String?
    public var activeStreamingMessageID: String?
    /// Monotonic revision bumped on every ledger/stream mutation for AppKit `MessageScrollController` diffing.
    public private(set) var revision: UInt64 = 0

    public init(botID: String) {
        self.botID = botID
        self.ledger = ThreadLedger(botID: botID)
    }

    public var activeRunID: String? {
        ledger.activeRunID
    }

    public var activeStatusText: String? {
        ledger.activeStatusText
    }

    public var isStreaming: Bool {
        ledger.activeRunID != nil
    }

    public var keyedMessages: [KeyedMessage] {
        ledger.keyedMessages
    }

    public var hasMoreBefore: Bool {
        ledger.hasMoreBefore
    }

    public func bumpVersion() {
        revision &+= 1
    }
}

/// `@MainActor @Observable` multi-window shared thread engine keyed by `botID`.
@MainActor
@Observable
public final class ThreadStore {
    public let session: AppSessionController
    public private(set) var threadsByBotID: [String: BotThreadState] = [:]
    public private(set) var inFlightQuestionIDs: Set<String> = []
    public private(set) var inFlightApprovalIDs: Set<String> = []
    public private(set) var inFlightHandoffIDs: Set<String> = []
    public private(set) var handoffErrorsByID: [String: String] = [:]

    public var browserRuntimeManager: BrowserRuntimeManager?
    public var onOpenBrowserWindow: (@MainActor () -> Void)?
    public var onOpenBrowserSettings: (@MainActor () -> Void)?
    public var onBrowserHandoffStateChanged: (@MainActor (BrowserHandoffDTO) -> Void)?

    private var runStreamTasks: [String: Task<Void, Never>] = [:]
    private var activeRunIDByBot: [String: String] = [:]
    private var runLastEventIDByKey: [String: String] = [:]
    private var sourceBadgesByClientMsgID: [String: EphemeralMessageSourceBadge] = [:]
    private var sourceBadgesByServerMsgID: [String: EphemeralMessageSourceBadge] = [:]
    private var sourceBadgeClientOrder: [String] = []
    private var sourceBadgeServerOrder: [String] = []
    private let deltaThrottleIntervalSeconds: TimeInterval
    private let statusThrottleIntervalSeconds: TimeInterval
    private let maxStreamReconnectAttempts: Int
    private let streamReconnectBaseBackoffNanoseconds: UInt64

    public init(
        session: AppSessionController,
        deltaThrottleIntervalSeconds: TimeInterval = 0.016,
        statusThrottleIntervalSeconds: TimeInterval = 0.150,
        maxStreamReconnectAttempts: Int = 5,
        streamReconnectBaseBackoffNanoseconds: UInt64 = 500_000_000
    ) {
        self.session = session
        self.deltaThrottleIntervalSeconds = deltaThrottleIntervalSeconds
        self.statusThrottleIntervalSeconds = statusThrottleIntervalSeconds
        self.maxStreamReconnectAttempts = max(1, maxStreamReconnectAttempts)
        self.streamReconnectBaseBackoffNanoseconds = streamReconnectBaseBackoffNanoseconds
    }

    /// Returns the shared `BotThreadState` for `botID`, creating one lazily if absent.
    public func state(for botID: String) -> BotThreadState {
        if let existing = threadsByBotID[botID] {
            return existing
        }
        let created = BotThreadState(botID: botID)
        threadsByBotID[botID] = created
        return created
    }

    public func removeBotState(botID: String) {
        runStreamTasks[botID]?.cancel()
        runStreamTasks.removeValue(forKey: botID)
        activeRunIDByBot.removeValue(forKey: botID)
        runLastEventIDByKey = runLastEventIDByKey.filter { !$0.key.hasPrefix("\(botID)|") }
        threadsByBotID.removeValue(forKey: botID)
        removeSourceBadges(forBotID: botID)
    }

    public func cancelAllStreams() {
        for task in runStreamTasks.values {
            task.cancel()
        }
        runStreamTasks.removeAll()
        activeRunIDByBot.removeAll()
        runLastEventIDByKey.removeAll()
        clearAllSourceBadges()
    }

    // MARK: - In-Memory Ephemeral Source Badges (Zero Disk / Server Persistence)

    public static let maxRetainedSourceBadges: Int = 64

    public func setSourceBadge(_ badge: EphemeralMessageSourceBadge, forClientMsgID clientMsgID: String) {
        guard !clientMsgID.isEmpty else { return }
        sourceBadgesByClientMsgID[clientMsgID] = badge
        sourceBadgeClientOrder.removeAll { $0 == clientMsgID }
        sourceBadgeClientOrder.append(clientMsgID)
        evictOverflowSourceBadgesIfNeeded()
    }

    public func associateSourceBadge(clientMsgID: String, serverMessageID: String) {
        guard !clientMsgID.isEmpty, !serverMessageID.isEmpty else { return }
        if let badge = sourceBadgesByClientMsgID.removeValue(forKey: clientMsgID) {
            sourceBadgeClientOrder.removeAll { $0 == clientMsgID }
            sourceBadgesByServerMsgID[serverMessageID] = badge
            sourceBadgeServerOrder.removeAll { $0 == serverMessageID }
            sourceBadgeServerOrder.append(serverMessageID)
            evictOverflowSourceBadgesIfNeeded()
        }
    }

    public func removeSourceBadge(clientMsgID: String, serverMessageID: String? = nil) {
        sourceBadgesByClientMsgID.removeValue(forKey: clientMsgID)
        sourceBadgeClientOrder.removeAll { $0 == clientMsgID }
        if let serverMessageID {
            sourceBadgesByServerMsgID.removeValue(forKey: serverMessageID)
            sourceBadgeServerOrder.removeAll { $0 == serverMessageID }
        }
    }

    public func removeSourceBadges(forBotID botID: String) {
        guard !botID.isEmpty else { return }
        let matchingClients = sourceBadgesByClientMsgID.compactMap { $0.value.botID == botID ? $0.key : nil }
        for key in matchingClients {
            sourceBadgesByClientMsgID.removeValue(forKey: key)
            sourceBadgeClientOrder.removeAll { $0 == key }
        }
        let matchingServers = sourceBadgesByServerMsgID.compactMap { $0.value.botID == botID ? $0.key : nil }
        for key in matchingServers {
            sourceBadgesByServerMsgID.removeValue(forKey: key)
            sourceBadgeServerOrder.removeAll { $0 == key }
        }
    }

    public func sourceBadge(for message: MessageDTO) -> EphemeralMessageSourceBadge? {
        if let byServerID = sourceBadgesByServerMsgID[message.id] {
            return byServerID
        }
        if let clientID = message.clientMsgID, !clientID.isEmpty,
           let byClientID = sourceBadgesByClientMsgID[clientID]
        {
            return byClientID
        }
        return nil
    }

    public func clearAllSourceBadges() {
        sourceBadgesByClientMsgID.removeAll()
        sourceBadgesByServerMsgID.removeAll()
        sourceBadgeClientOrder.removeAll()
        sourceBadgeServerOrder.removeAll()
    }

    public var retainedSourceBadgeCountForTesting: Int {
        sourceBadgesByClientMsgID.count + sourceBadgesByServerMsgID.count
    }

    private func evictOverflowSourceBadgesIfNeeded() {
        while sourceBadgesByClientMsgID.count + sourceBadgesByServerMsgID.count > Self.maxRetainedSourceBadges {
            if !sourceBadgeServerOrder.isEmpty {
                let oldest = sourceBadgeServerOrder.removeFirst()
                sourceBadgesByServerMsgID.removeValue(forKey: oldest)
            } else if !sourceBadgeClientOrder.isEmpty {
                let oldest = sourceBadgeClientOrder.removeFirst()
                sourceBadgesByClientMsgID.removeValue(forKey: oldest)
            } else {
                break
            }
        }
    }

    public func markNeedsRefresh(botID: String) {
        state(for: botID).needsRefresh = true
    }

    // MARK: - Message Fetching & Upward `before_seq` Pagination

    public func loadInitialMessagesIfNeeded(botID: String, limit: Int = 50) async {
        let thread = state(for: botID)
        guard (!thread.hasLoadedInitial || thread.needsRefresh), !thread.isLoadingInitial else { return }
        await refreshMessages(botID: botID, limit: limit)
    }

    public func refreshMessages(botID: String, limit: Int = 50) async {
        guard let client = try? session.activeAPIClient() else { return }
        let thread = state(for: botID)
        thread.isLoadingInitial = true
        let ticket = thread.ledger.issueFetchTicket()
        defer { thread.isLoadingInitial = false }

        do {
            let resp = try await client.listMessages(botID: botID, limit: limit)
            _ = thread.ledger.applySnapshot(
                resp.messages,
                ticket: ticket,
                hasMoreBefore: resp.hasMoreBefore
            )
            thread.hasLoadedInitial = true
            thread.needsRefresh = false
            thread.lastError = nil
            thread.bumpVersion()
        } catch {
            thread.lastError = session.localizedError(error)
        }
    }

    /// Loads an older page via `before_seq`. Returns the number of newly prepended messages.
    @discardableResult
    public func loadOlderMessages(botID: String, limit: Int = 50) async -> Int {
        let thread = state(for: botID)
        guard !thread.isLoadingOlder,
              thread.hasMoreBefore,
              let oldestSeq = thread.ledger.oldestPersistedSeq,
              let client = try? session.activeAPIClient() else {
            return 0
        }

        thread.isLoadingOlder = true
        defer { thread.isLoadingOlder = false }
        let beforeCount = thread.ledger.messagesByKey.count

        do {
            let resp = try await client.listMessages(
                botID: botID,
                beforeSeq: oldestSeq,
                limit: limit
            )
            thread.ledger.prependOlderPage(resp.messages, hasMoreBefore: resp.hasMoreBefore)
            thread.lastError = nil
            thread.bumpVersion()
            return max(0, thread.ledger.messagesByKey.count - beforeCount)
        } catch {
            thread.lastError = session.localizedError(error)
            return 0
        }
    }

    /// Loads messages centered around `aroundSeq` (used by Spotlight message jump) and merges them into the ledger.
    @discardableResult
    public func loadMessagesAround(botID: String, seq: Int64, limit: Int = 50) async -> Bool {
        guard seq > 0, let client = try? session.activeAPIClient() else { return false }
        let thread = state(for: botID)
        do {
            let resp = try await client.listMessages(botID: botID, aroundSeq: seq, limit: limit)
            for msg in resp.messages {
                thread.ledger.applySyncedMessage(msg)
            }
            thread.hasLoadedInitial = true
            thread.lastError = nil
            thread.bumpVersion()
            return true
        } catch {
            thread.lastError = session.localizedError(error)
            return false
        }
    }

    // MARK: - Sending, Stopping & V2.11 Single-Group Retry

    public func sendMessage(botID: String, contentOverride: String? = nil) async {
        let thread = state(for: botID)
        let rawText = contentOverride ?? thread.draftText
        let trimmed = rawText.trimmingCharacters(in: .whitespacesAndNewlines)
        let uploadedAttachmentIDs = thread.pendingAttachments.compactMap { $0.uploadedDTO?.id }
        let hasUploading = thread.pendingAttachments.contains(where: \.isUploading)

        guard !hasUploading else { return }
        guard !trimmed.isEmpty || !uploadedAttachmentIDs.isEmpty else { return }
        guard let client = try? session.activeAPIClient() else { return }

        let clientMsgID = UUID().uuidString.lowercased()
        let quoted = thread.quotedMessage
        let savedPendingAttachments = thread.pendingAttachments
        let optimisticAttachments = savedPendingAttachments.compactMap(\.uploadedDTO)

        let optimisticMessage = MessageDTO(
            id: "local-\(clientMsgID)",
            botID: botID,
            userID: session.effectiveUserID ?? "",
            seq: 0,
            clientMsgID: clientMsgID,
            role: .user,
            content: trimmed,
            status: .completed,
            replyToMessageID: quoted?.id,
            replyToPreview: quoted.map {
                QuoteReplyPreviewDTO(
                    messageID: $0.id,
                    seq: $0.seq,
                    role: $0.role,
                    snippet: PreviewMarkdownStripper.strip($0.content),
                    createdAt: $0.createdAt
                )
            },
            attachments: optimisticAttachments.isEmpty ? nil : optimisticAttachments,
            createdAt: Date(),
            updatedAt: Date()
        )

        thread.isSending = true
        thread.lastError = nil
        if contentOverride == nil {
            thread.draftText = ""
        }
        thread.quotedMessage = nil
        thread.pendingAttachments = []
        thread.ledger.recordOptimisticUserMessage(optimisticMessage)
        thread.bumpVersion()

        do {
            let req = SendMessageRequest(
                clientMsgID: clientMsgID,
                content: trimmed,
                replyToMessageID: quoted?.id,
                attachmentIDs: uploadedAttachmentIDs.isEmpty ? nil : uploadedAttachmentIDs,
                clientInstanceID: session.clientInstanceID
            )
            let resp = try await client.sendMessage(botID: botID, req)
            thread.ledger.applySendResponse(resp)
            if let assistantID = resp.assistantMessage?.id, !assistantID.isEmpty {
                thread.activeStreamingMessageID = assistantID
            }
            thread.isSending = false
            thread.bumpVersion()
            if !resp.runID.isEmpty {
                attachToActiveRunIfNeeded(botID: botID, runID: resp.runID)
            }
        } catch {
            // Roll back failed optimistic bubble and restore user draft, quote, and attachments.
            thread.ledger.tombstoneMessage(id: optimisticMessage.id)
            if contentOverride == nil && thread.draftText.isEmpty {
                thread.draftText = rawText
            }
            if thread.quotedMessage == nil {
                thread.quotedMessage = quoted
            }
            if thread.pendingAttachments.isEmpty && !savedPendingAttachments.isEmpty {
                thread.pendingAttachments = savedPendingAttachments
            }
            thread.isSending = false
            thread.lastError = session.localizedError(error)
            thread.bumpVersion()
        }
    }

    /// Sends a QuickChat message carrying optional memory-only `ephemeral_context`
    /// directly onto the shared `BotThreadState` and attaches to its live SSE run stream.
    /// When `includeThreadQuoteAndAttachments` is `true` (Stage 3 follow-up with re-picked context),
    /// merges the thread's pending quote and uploaded attachments without dropping them.
    @discardableResult
    public func sendQuickChatMessage(
        botID: String,
        content: String,
        ephemeralContext: QuickChatEphemeralContextDTO? = nil,
        clientInstanceID: String? = nil,
        sourceBadge: EphemeralMessageSourceBadge? = nil,
        includeThreadQuoteAndAttachments: Bool = false
    ) async -> (clientMsgID: String, serverUserMessageID: String?, runID: String?)? {
        let thread = state(for: botID)
        let trimmed = content.trimmingCharacters(in: .whitespacesAndNewlines)
        let quoted = includeThreadQuoteAndAttachments ? thread.quotedMessage : nil
        let savedPendingAttachments = includeThreadQuoteAndAttachments ? thread.pendingAttachments : []
        let uploadedAttachmentIDs = savedPendingAttachments.compactMap { $0.uploadedDTO?.id }
        let optimisticAttachments = savedPendingAttachments.compactMap(\.uploadedDTO)
        if includeThreadQuoteAndAttachments && savedPendingAttachments.contains(where: \.isUploading) {
            return nil
        }

        guard !trimmed.isEmpty || ephemeralContext?.screenshotBase64 != nil || !uploadedAttachmentIDs.isEmpty else {
            return nil
        }
        guard let client = try? session.activeAPIClient() else { return nil }

        let clientMsgID = UUID().uuidString.lowercased()
        if let sourceBadge {
            setSourceBadge(sourceBadge, forClientMsgID: clientMsgID)
        }
        let optimisticMessage = MessageDTO(
            id: "local-\(clientMsgID)",
            botID: botID,
            userID: session.effectiveUserID ?? "",
            seq: 0,
            clientMsgID: clientMsgID,
            role: .user,
            content: trimmed,
            status: .completed,
            replyToMessageID: quoted?.id,
            replyToPreview: quoted.map {
                QuoteReplyPreviewDTO(
                    messageID: $0.id,
                    seq: $0.seq,
                    role: $0.role,
                    snippet: PreviewMarkdownStripper.strip($0.content),
                    createdAt: $0.createdAt
                )
            },
            attachments: optimisticAttachments.isEmpty ? nil : optimisticAttachments,
            createdAt: Date(),
            updatedAt: Date()
        )

        thread.isSending = true
        thread.lastError = nil
        if includeThreadQuoteAndAttachments {
            thread.quotedMessage = nil
            thread.pendingAttachments = []
        }
        thread.ledger.recordOptimisticUserMessage(optimisticMessage)
        thread.bumpVersion()

        do {
            let req = QuickChatSendMessageRequest(
                clientMsgID: clientMsgID,
                content: trimmed,
                replyToMessageID: quoted?.id,
                attachmentIDs: uploadedAttachmentIDs.isEmpty ? nil : uploadedAttachmentIDs,
                clientInstanceID: clientInstanceID,
                ephemeralContext: ephemeralContext
            )
            let rawBody = try FairyJSON.encoder.encode(req)
            let escapedBotID = (botID.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? botID)
                .replacingOccurrences(of: "/", with: "%2F")
            let resp: SendMessageResponse = try await client.requestAuthenticatedJSON(
                method: "POST",
                path: "/v1/bots/\(escapedBotID)/messages",
                rawBody: rawBody
            )
            if sourceBadge != nil {
                associateSourceBadge(clientMsgID: clientMsgID, serverMessageID: resp.userMessage.id)
            }
            thread.ledger.applySendResponse(resp)
            if let assistantID = resp.assistantMessage?.id, !assistantID.isEmpty {
                thread.activeStreamingMessageID = assistantID
            }
            thread.isSending = false
            thread.bumpVersion()
            if !resp.runID.isEmpty {
                attachToActiveRunIfNeeded(botID: botID, runID: resp.runID)
            }
            return (clientMsgID, resp.userMessage.id, resp.runID.isEmpty ? nil : resp.runID)
        } catch {
            removeSourceBadge(clientMsgID: clientMsgID)
            thread.ledger.tombstoneMessage(id: optimisticMessage.id)
            if includeThreadQuoteAndAttachments {
                if thread.quotedMessage == nil {
                    thread.quotedMessage = quoted
                }
                if thread.pendingAttachments.isEmpty && !savedPendingAttachments.isEmpty {
                    thread.pendingAttachments = savedPendingAttachments
                }
            }
            thread.isSending = false
            thread.lastError = session.localizedError(error)
            thread.bumpVersion()
            return nil
        }
    }

    public func stopActiveRun(botID: String) async {
        let thread = state(for: botID)
        guard let runID = thread.activeRunID,
              !thread.isStoppingRun,
              let client = try? session.activeAPIClient() else {
            return
        }
        thread.isStoppingRun = true
        defer { thread.isStoppingRun = false }
        do {
            let resp = try await client.stopRun(runID: runID)
            thread.ledger.applyRunStopped(
                runID: runID,
                payload: SSEStoppedPayload(message: nil, emptyCanceled: resp.emptyCanceled)
            )
            thread.activeStreamingMessageID = nil
            thread.bumpVersion()
        } catch {
            thread.lastError = session.localizedError(error)
        }
    }

    /// V2.11 single-turn multi-bubble group retry.
    public func retryTurnGroup(botID: String, messageID: String) async {
        guard let client = try? session.activeAPIClient() else { return }
        let thread = state(for: botID)
        thread.lastError = nil
        do {
            let resp = try await client.retryMessage(botID: botID, messageID: messageID)
            thread.ledger.applySendResponse(resp)
            if let assistantID = resp.assistantMessage?.id, !assistantID.isEmpty {
                thread.activeStreamingMessageID = assistantID
            }
            thread.bumpVersion()
            if !resp.runID.isEmpty {
                attachToActiveRunIfNeeded(botID: botID, runID: resp.runID)
            }
        } catch {
            thread.lastError = session.localizedError(error)
        }
    }

    // MARK: - Attachments

    public func uploadAttachment(botID: String, fileURL: URL) async {
        let thread = state(for: botID)
        guard thread.pendingAttachments.count < AttachmentPolicy.maxAttachmentsPerMessage,
              let client = try? session.activeAPIClient() else {
            return
        }

        let filename = fileURL.lastPathComponent
        let ext = fileURL.pathExtension.lowercased()
        let utType = UTType(filenameExtension: ext)
        let mimeType: String
        switch ext {
        case "skill", "zip":
            mimeType = "application/zip"
        case "md", "markdown":
            mimeType = "text/markdown"
        default:
            mimeType = utType?.preferredMIMEType ?? "application/octet-stream"
        }
        let isImage = utType?.conforms(to: .image) ?? false
        let thumbData: Data? = isImage ? makeThumbnailJPEGData(fromFileURL: fileURL) : nil

        let item = PendingAttachmentItem(
            filename: filename,
            mimeType: mimeType,
            isImage: isImage,
            localThumbnailData: thumbData,
            uploadedDTO: nil,
            isUploading: true,
            uploadError: nil
        )
        thread.pendingAttachments.append(item)

        do {
            let uploaded = try await client.uploadAttachment(
                botID: botID,
                fileURL: fileURL,
                filename: filename,
                mimeType: mimeType
            )
            if let idx = thread.pendingAttachments.firstIndex(where: { $0.id == item.id }) {
                thread.pendingAttachments[idx].uploadedDTO = uploaded
                thread.pendingAttachments[idx].isUploading = false
                thread.pendingAttachments[idx].uploadError = nil
            }
        } catch {
            if let idx = thread.pendingAttachments.firstIndex(where: { $0.id == item.id }) {
                thread.pendingAttachments[idx].isUploading = false
                thread.pendingAttachments[idx].uploadError = session.localizedError(error)
            }
        }
    }

    public func uploadPastedImage(botID: String, image: NSImage) async {
        guard let tiff = image.tiffRepresentation,
              let rep = NSBitmapImageRep(data: tiff),
              let pngData = rep.representation(using: .png, properties: [:]) else {
            return
        }
        let tempURL = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-paste-\(UUID().uuidString).png")
        do {
            try pngData.write(to: tempURL, options: .atomic)
            defer { try? FileManager.default.removeItem(at: tempURL) }
            await uploadAttachment(botID: botID, fileURL: tempURL)
        } catch {
            state(for: botID).lastError = session.localizedError(error)
        }
    }

    public func removePendingAttachment(botID: String, localID: UUID) async {
        let thread = state(for: botID)
        guard let idx = thread.pendingAttachments.firstIndex(where: { $0.id == localID }) else { return }
        let removed = thread.pendingAttachments.remove(at: idx)
        if let dto = removed.uploadedDTO, let client = try? session.activeAPIClient() {
            _ = try? await client.deleteAttachment(id: dto.id)
        }
    }

    // MARK: - Interactive Cards (`ask_user_question` & `approval_required`)

    public func submitQuestionAnswer(
        botID: String,
        questionID: String,
        answers: [ToolQuestionAnswerDTO]
    ) async {
        let thread = state(for: botID)
        guard !inFlightQuestionIDs.contains(questionID) else { return }
        inFlightQuestionIDs.insert(questionID)
        thread.bumpVersion()
        defer {
            inFlightQuestionIDs.remove(questionID)
            thread.bumpVersion()
        }
        guard let client = try? session.activeAPIClient() else { return }
        do {
            let resp = try await client.answerToolQuestion(
                id: questionID,
                request: AnswerToolQuestionRequest(
                    answers: answers,
                    clientInstanceID: session.clientInstanceID
                )
            )
            thread.ledger.applyQuestionUpdate(resp.question)
            thread.bumpVersion()
            if let runID = resp.runID, !runID.isEmpty {
                attachToActiveRunIfNeeded(botID: botID, runID: runID)
            }
        } catch {
            thread.lastError = session.localizedError(error)
        }
    }

    public func skipQuestion(botID: String, questionID: String) async {
        let thread = state(for: botID)
        guard !inFlightQuestionIDs.contains(questionID) else { return }
        inFlightQuestionIDs.insert(questionID)
        thread.bumpVersion()
        defer {
            inFlightQuestionIDs.remove(questionID)
            thread.bumpVersion()
        }
        guard let client = try? session.activeAPIClient() else { return }
        do {
            let resp = try await client.cancelToolQuestion(id: questionID)
            thread.ledger.applyQuestionUpdate(resp.question)
            thread.bumpVersion()
            if let runID = resp.runID, !runID.isEmpty {
                attachToActiveRunIfNeeded(botID: botID, runID: runID)
            }
        } catch {
            thread.lastError = session.localizedError(error)
        }
    }

    public func approveToolApproval(
        botID: String,
        approvalID: String,
        rememberForTurn: Bool
    ) async {
        let thread = state(for: botID)
        guard !inFlightApprovalIDs.contains(approvalID) else { return }
        inFlightApprovalIDs.insert(approvalID)
        thread.bumpVersion()
        defer {
            inFlightApprovalIDs.remove(approvalID)
            thread.bumpVersion()
        }
        guard let client = try? session.activeAPIClient() else { return }
        do {
            let resp = try await client.approveToolApproval(
                id: approvalID,
                request: ApproveToolApprovalRequest(
                    rememberForTurnScope: rememberForTurn ? "similar_tool" : nil,
                    rememberForTurn: rememberForTurn
                )
            )
            thread.ledger.applyApprovalUpdate(resp.approval)
            thread.bumpVersion()
            if let runID = resp.runID, !runID.isEmpty {
                attachToActiveRunIfNeeded(botID: botID, runID: runID)
            }
        } catch {
            thread.lastError = session.localizedError(error)
        }
    }

    public func cancelToolApproval(botID: String, approvalID: String) async {
        let thread = state(for: botID)
        guard !inFlightApprovalIDs.contains(approvalID) else { return }
        inFlightApprovalIDs.insert(approvalID)
        thread.bumpVersion()
        defer {
            inFlightApprovalIDs.remove(approvalID)
            thread.bumpVersion()
        }
        guard let client = try? session.activeAPIClient() else { return }
        do {
            let resp = try await client.cancelToolApproval(id: approvalID)
            thread.ledger.applyApprovalUpdate(resp.approval)
            thread.bumpVersion()
            if let runID = resp.runID, !runID.isEmpty {
                attachToActiveRunIfNeeded(botID: botID, runID: runID)
            }
        } catch {
            thread.lastError = session.localizedError(error)
        }
    }

    public func stopToolApproval(botID: String, approvalID: String) async {
        let thread = state(for: botID)
        guard !inFlightApprovalIDs.contains(approvalID) else { return }
        inFlightApprovalIDs.insert(approvalID)
        thread.bumpVersion()
        defer {
            inFlightApprovalIDs.remove(approvalID)
            thread.bumpVersion()
        }
        guard let client = try? session.activeAPIClient() else { return }
        do {
            let resp = try await client.stopToolApproval(id: approvalID)
            thread.ledger.applyApprovalUpdate(resp.approval)
            thread.bumpVersion()
        } catch {
            thread.lastError = session.localizedError(error)
        }
    }

    // MARK: - Browser Handoff Decisions

    public func resumeBrowserHandoff(
        botID: String,
        handoffID: String,
        sessionEpoch: Int? = nil,
        currentURL: String? = nil,
        clientInstanceID: String? = nil
    ) async {
        let thread = state(for: botID)
        guard !inFlightHandoffIDs.contains(handoffID) else { return }
        inFlightHandoffIDs.insert(handoffID)
        handoffErrorsByID.removeValue(forKey: handoffID)
        thread.bumpVersion()
        defer {
            inFlightHandoffIDs.remove(handoffID)
            thread.bumpVersion()
        }
        guard let client = try? session.activeAPIClient() else { return }
        let effectiveEpoch = sessionEpoch ?? thread.ledger.browserHandoff(id: handoffID)?.sessionEpoch
        do {
            let resp = try await client.resumeBrowserHandoff(
                id: handoffID,
                sessionEpoch: effectiveEpoch,
                currentURL: currentURL,
                clientInstanceID: clientInstanceID
            )
            applyBrowserHandoffUpdate(botID: botID, handoff: resp.handoff)
            if let runID = resp.runID, !runID.isEmpty {
                attachToActiveRunIfNeeded(botID: botID, runID: runID)
            }
        } catch {
            if let apiErr = error as? FairyAPIError {
                if let conflictHandoff = apiErr.conflictBrowserHandoff {
                    applyBrowserHandoffUpdate(botID: botID, handoff: conflictHandoff)
                    if conflictHandoff.status.isTerminal {
                        return
                    }
                }
                if apiErr.isBrowserEpochStale {
                    let msg = session.languageCoordinator.localized("browser.handoff.epoch_stale")
                    handoffErrorsByID[handoffID] = msg
                    thread.lastError = msg
                    return
                }
            }
            let localized = session.localizedError(error)
            handoffErrorsByID[handoffID] = localized
            thread.lastError = localized
        }
    }

    public func cancelBrowserHandoff(botID: String, handoffID: String) async {
        let thread = state(for: botID)
        guard !inFlightHandoffIDs.contains(handoffID) else { return }
        inFlightHandoffIDs.insert(handoffID)
        handoffErrorsByID.removeValue(forKey: handoffID)
        thread.bumpVersion()
        defer {
            inFlightHandoffIDs.remove(handoffID)
            thread.bumpVersion()
        }
        guard let client = try? session.activeAPIClient() else { return }
        do {
            let resp = try await client.cancelBrowserHandoff(id: handoffID)
            applyBrowserHandoffUpdate(botID: botID, handoff: resp.handoff)
            if let runID = resp.runID, !runID.isEmpty {
                attachToActiveRunIfNeeded(botID: botID, runID: runID)
            }
        } catch {
            if let apiErr = error as? FairyAPIError,
               let conflictHandoff = apiErr.conflictBrowserHandoff
            {
                applyBrowserHandoffUpdate(botID: botID, handoff: conflictHandoff)
                if conflictHandoff.status.isTerminal {
                    return
                }
            }
            let localized = session.localizedError(error)
            handoffErrorsByID[handoffID] = localized
            thread.lastError = localized
        }
    }

    public func applyBrowserHandoffUpdate(botID: String, handoff: BrowserHandoffDTO) {
        let thread = state(for: botID)
        if handoff.status.isTerminal {
            handoffErrorsByID.removeValue(forKey: handoff.id)
        }
        thread.ledger.applyBrowserHandoffUpdate(handoff)
        thread.bumpVersion()
        onBrowserHandoffStateChanged?(handoff)
    }

    // MARK: - Sync Helpers

    public func applySyncedMessage(_ message: MessageDTO) {
        let thread = state(for: message.botID)
        thread.ledger.applySyncedMessage(message)
        thread.bumpVersion()
    }

    public func applyApprovalUpdate(botID: String, approval: ToolApprovalDTO) {
        let thread = state(for: botID)
        thread.ledger.applyApprovalUpdate(approval)
        thread.bumpVersion()
    }

    public func applyQuestionUpdate(botID: String, question: QuestionDTO) {
        let thread = state(for: botID)
        thread.ledger.applyQuestionUpdate(question)
        thread.bumpVersion()
    }

    // MARK: - Run SSE Streaming with 16ms Delta / 150ms Status Throttling

    public func attachToActiveRunIfNeeded(botID: String, runID: String) {
        if activeRunIDByBot[botID] == runID, runStreamTasks[botID] != nil {
            return
        }
        runStreamTasks[botID]?.cancel()
        activeRunIDByBot[botID] = runID

        let thread = state(for: botID)
        thread.ledger.beginRun(runID: runID)
        thread.bumpVersion()

        runStreamTasks[botID] = Task { @MainActor [weak self] in
            guard let self else { return }
            await self.consumeRunStream(botID: botID, runID: runID)
            if self.activeRunIDByBot[botID] == runID {
                self.runStreamTasks.removeValue(forKey: botID)
                self.activeRunIDByBot.removeValue(forKey: botID)
            }
        }
    }

    private func consumeRunStream(botID: String, runID: String) async {
        guard let client = try? session.activeAPIClient() else { return }
        let thread = state(for: botID)
        let userID = session.effectiveUserID ?? ""
        let streamKey = "\(botID)|\(runID)"

        var throttle = StreamingThrottleState(
            deltaInterval: deltaThrottleIntervalSeconds,
            statusInterval: statusThrottleIntervalSeconds
        )
        // Decoupled timers so 150ms status throttling NEVER starves or delays 16ms delta flushes.
        var deltaFlushTask: Task<Void, Never>?
        var statusFlushTask: Task<Void, Never>?

        func flushPendingDelta() {
            deltaFlushTask?.cancel()
            deltaFlushTask = nil
            let now = Date().timeIntervalSinceReferenceDate
            if let delta = throttle.flushDelta(at: now) {
                let targetMsgID = thread.activeStreamingMessageID ?? "run-\(runID)"
                thread.ledger.applyStreamDelta(
                    runID: runID,
                    messageID: targetMsgID,
                    deltaText: delta,
                    userID: userID
                )
                thread.bumpVersion()
            }
        }

        func flushPendingStatus() {
            statusFlushTask?.cancel()
            statusFlushTask = nil
            let now = Date().timeIntervalSinceReferenceDate
            if let status = throttle.flushStatus(at: now) {
                let targetMsgID = thread.activeStreamingMessageID ?? "run-\(runID)"
                thread.ledger.applyStreamStatus(runID: runID, messageID: targetMsgID, text: status)
                thread.bumpVersion()
            }
        }

        func flushAllPending() {
            flushPendingDelta()
            flushPendingStatus()
        }

        func scheduleDeltaFlush() {
            guard deltaFlushTask == nil else { return }
            let delayNs = UInt64(max(0.002, deltaThrottleIntervalSeconds) * 1_000_000_000)
            deltaFlushTask = Task { @MainActor in
                try? await Task.sleep(nanoseconds: delayNs)
                guard !Task.isCancelled else { return }
                flushPendingDelta()
            }
        }

        func scheduleStatusFlush() {
            guard statusFlushTask == nil else { return }
            let delayNs = UInt64(max(0.005, statusThrottleIntervalSeconds) * 1_000_000_000)
            statusFlushTask = Task { @MainActor in
                try? await Task.sleep(nanoseconds: delayNs)
                guard !Task.isCancelled else { return }
                flushPendingStatus()
            }
        }

        defer {
            deltaFlushTask?.cancel()
            statusFlushTask?.cancel()
        }

        var attempt = 0
        var terminatedCleanly = false

        while !Task.isCancelled && attempt < maxStreamReconnectAttempts {
            attempt += 1
            let resumeEventID = runLastEventIDByKey[streamKey]
            do {
                let stream = try await client.streamRun(runID: runID, lastEventID: resumeEventID)
                guard !Task.isCancelled else { return }

                for try await sseEvent in stream {
                    guard !Task.isCancelled else { break }
                    if let eventID = sseEvent.id, !eventID.isEmpty {
                        runLastEventIDByKey[streamKey] = eventID
                    }
                    guard let rawData = sseEvent.data.data(using: .utf8),
                          let envelope = try? FairyJSON.decoder.decode(RunSSEEnvelope.self, from: rawData) else {
                        continue
                    }
                    let now = Date().timeIntervalSinceReferenceDate

                    switch envelope.event {
                    case .delta:
                        if let payload = try? envelope.decodeData(SSEDeltaPayload.self) {
                            if let ready = throttle.receiveDelta(payload.text, at: now) {
                                let targetMsgID = thread.activeStreamingMessageID ?? "run-\(runID)"
                                thread.ledger.applyStreamDelta(
                                    runID: runID,
                                    messageID: targetMsgID,
                                    deltaText: ready,
                                    userID: userID
                                )
                                thread.bumpVersion()
                            } else {
                                scheduleDeltaFlush()
                            }
                        }

                    case .status:
                        if let payload = try? envelope.decodeData(SSEStatusPayload.self) {
                            // Flush buffered deltas for the PREVIOUS bubble BEFORE switching activeStreamingMessageID!
                            if !payload.messageID.isEmpty,
                               payload.messageID != thread.activeStreamingMessageID {
                                flushAllPending()
                                thread.activeStreamingMessageID = payload.messageID
                            }
                            if let ready = throttle.receiveStatus(payload.text, at: now) {
                                let targetMsgID = payload.messageID.isEmpty
                                    ? (thread.activeStreamingMessageID ?? "run-\(runID)")
                                    : payload.messageID
                                thread.ledger.applyStreamStatus(runID: runID, messageID: targetMsgID, text: ready)
                                thread.bumpVersion()
                            } else {
                                scheduleStatusFlush()
                            }
                        }

                    case .messageBubble:
                        flushAllPending()
                        if let payload = try? envelope.decodeData(SSEMessageBubblePayload.self) {
                            thread.ledger.applyMessageBubble(payload)
                            thread.activeStreamingMessageID = payload.message.id
                            thread.bumpVersion()
                        }

                    case .uiBlockAdded:
                        if let payload = try? envelope.decodeData(SSEUIBlockAddedPayload.self),
                           let msgID = payload.messageID ?? thread.activeStreamingMessageID {
                            thread.ledger.applyUIBlock(payload.block, messageID: msgID)
                            thread.bumpVersion()
                        }

                    case .todoUpdated:
                        // Todo checklist UI removed; safely ignore legacy SSE frames.
                        break

                    case .approvalRequired:
                        flushAllPending()
                        if let payload = try? envelope.decodeData(SSEApprovalRequiredPayload.self),
                           let approval = payload.approval {
                            thread.ledger.applyApprovalUpdate(approval)
                            thread.bumpVersion()
                        }

                    case .questionRequired:
                        flushAllPending()
                        if let payload = try? envelope.decodeData(SSEQuestionRequiredPayload.self),
                           let question = payload.question {
                            thread.ledger.applyQuestionUpdate(question)
                            thread.bumpVersion()
                        }

                    case .browserHandoffRequired, .browserHandoffUpdated, .browserHandoffResolved:
                        flushAllPending()
                        if let payload = try? envelope.decodeData(SSEBrowserHandoffRequiredPayload.self),
                           let handoff = payload.handoff {
                            applyBrowserHandoffUpdate(botID: botID, handoff: handoff)
                        } else if let updated = try? envelope.decodeData(BrowserHandoffUpdatedEventData.self) {
                            applyBrowserHandoffUpdate(botID: updated.botID.isEmpty ? botID : updated.botID, handoff: updated.handoff)
                        } else if let direct = try? envelope.decodeData(BrowserHandoffDTO.self) {
                            applyBrowserHandoffUpdate(botID: botID, handoff: direct)
                        }

                    case .done:
                        flushAllPending()
                        let payload = (try? envelope.decodeData(SSEDonePayload.self)) ?? SSEDonePayload()
                        thread.ledger.applyRunDone(runID: runID, payload: payload)
                        thread.activeStreamingMessageID = nil
                        runLastEventIDByKey.removeValue(forKey: streamKey)
                        thread.bumpVersion()
                        terminatedCleanly = true
                        return

                    case .stopped:
                        flushAllPending()
                        let payload = (try? envelope.decodeData(SSEStoppedPayload.self)) ?? SSEStoppedPayload(emptyCanceled: false)
                        thread.ledger.applyRunStopped(runID: runID, payload: payload)
                        thread.activeStreamingMessageID = nil
                        runLastEventIDByKey.removeValue(forKey: streamKey)
                        thread.bumpVersion()
                        terminatedCleanly = true
                        return

                    case .error:
                        flushAllPending()
                        if let payload = try? envelope.decodeData(SSEErrorPayload.self) {
                            thread.lastError = FairyErrorLocalizer.localize(
                                FairyAPIError.httpError(
                                    statusCode: 500,
                                    apiError: APIErrorDTO(code: payload.code, message: payload.message)
                                ),
                                locale: session.languageCoordinator.resolvedBundleCode
                            )
                        }
                        thread.ledger.applyRunError(runID: runID)
                        thread.activeStreamingMessageID = nil
                        runLastEventIDByKey.removeValue(forKey: streamKey)
                        thread.bumpVersion()
                        terminatedCleanly = true
                        return

                    default:
                        break
                    }
                }

                // Normal EOF without a terminal event: flush buffered deltas and loop to resume with Last-Event-ID.
                flushAllPending()
                guard !Task.isCancelled else { return }
            } catch FairyAPIError.unauthorized {
                flushAllPending()
                await session.handleForegroundRecovery()
                guard !Task.isCancelled else { return }
                if !session.isAuthenticated {
                    thread.ledger.applyRunError(runID: runID)
                    thread.activeStreamingMessageID = nil
                    runLastEventIDByKey.removeValue(forKey: streamKey)
                    thread.bumpVersion()
                    terminatedCleanly = true
                    return
                }
            } catch {
                if Task.isCancelled { return }
                flushAllPending()
                if let apiErr = error as? FairyAPIError,
                   let code = apiErr.statusCode,
                   (400..<500).contains(code) {
                    break
                }
            }

            if attempt < maxStreamReconnectAttempts && !Task.isCancelled {
                let shift = min(attempt - 1, 4)
                let delayNs = streamReconnectBaseBackoffNanoseconds * UInt64(1 << shift)
                if delayNs > 0 {
                    try? await Task.sleep(nanoseconds: delayNs)
                }
            }
        }

        // Terminal event missing or reconnect attempts exhausted: clear local active run lock
        // and reconcile authoritative thread state from the server so messages never stick in `.streaming`.
        if !terminatedCleanly && !Task.isCancelled {
            flushAllPending()
            thread.ledger.applyRunError(runID: runID)
            thread.activeStreamingMessageID = nil
            runLastEventIDByKey.removeValue(forKey: streamKey)
            thread.bumpVersion()
            await refreshMessages(botID: botID)
        }
    }

    private func makeThumbnailJPEGData(fromFileURL url: URL) -> Data? {
        guard let image = NSImage(contentsOf: url) else { return nil }
        let targetSize = NSSize(width: 112, height: 112)
        let resized = NSImage(size: targetSize)
        resized.lockFocus()
        image.draw(in: NSRect(origin: .zero, size: targetSize), from: .zero, operation: .copy, fraction: 1.0)
        resized.unlockFocus()
        guard let tiff = resized.tiffRepresentation,
              let rep = NSBitmapImageRep(data: tiff) else { return nil }
        return rep.representation(using: .jpeg, properties: [.compressionFactor: 0.78])
    }
}
