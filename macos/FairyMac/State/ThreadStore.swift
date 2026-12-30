import AppKit
import FairyCore
import Foundation
import Observation
import UniformTypeIdentifiers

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
    public static let softCharacterWarningLimit = 350
    public static let hardCharacterLimit = 1000

    public let session: AppSessionController
    public private(set) var threadsByBotID: [String: BotThreadState] = [:]

    private var runStreamTasks: [String: Task<Void, Never>] = [:]
    private var activeRunIDByBot: [String: String] = [:]
    private let deltaThrottleIntervalSeconds: TimeInterval
    private let statusThrottleIntervalSeconds: TimeInterval

    public init(
        session: AppSessionController,
        deltaThrottleIntervalSeconds: TimeInterval = 0.016,
        statusThrottleIntervalSeconds: TimeInterval = 0.150
    ) {
        self.session = session
        self.deltaThrottleIntervalSeconds = deltaThrottleIntervalSeconds
        self.statusThrottleIntervalSeconds = statusThrottleIntervalSeconds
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
        threadsByBotID.removeValue(forKey: botID)
    }

    public func cancelAllStreams() {
        for task in runStreamTasks.values {
            task.cancel()
        }
        runStreamTasks.removeAll()
        activeRunIDByBot.removeAll()
    }

    // MARK: - Message Fetching & Upward `before_seq` Pagination

    public func loadInitialMessagesIfNeeded(botID: String, limit: Int = 50) async {
        let thread = state(for: botID)
        guard !thread.hasLoadedInitial, !thread.isLoadingInitial else { return }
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

    // MARK: - Sending, Stopping & V2.11 Single-Group Retry

    public func sendMessage(botID: String, contentOverride: String? = nil) async {
        let thread = state(for: botID)
        let rawText = contentOverride ?? thread.draftText
        let trimmed = rawText.trimmingCharacters(in: .whitespacesAndNewlines)
        let uploadedAttachmentIDs = thread.pendingAttachments.compactMap { $0.uploadedDTO?.id }
        let hasUploading = thread.pendingAttachments.contains(where: \.isUploading)

        guard !hasUploading else { return }
        guard !trimmed.isEmpty || !uploadedAttachmentIDs.isEmpty else { return }
        guard rawText.count <= Self.hardCharacterLimit else { return }
        guard let client = try? session.activeAPIClient() else { return }

        let clientMsgID = UUID().uuidString.lowercased()
        let quoted = thread.quotedMessage
        let optimisticAttachments = thread.pendingAttachments.compactMap(\.uploadedDTO)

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
                attachmentIDs: uploadedAttachmentIDs.isEmpty ? nil : uploadedAttachmentIDs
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
            thread.isSending = false
            thread.lastError = session.localizedError(error)
            thread.bumpVersion()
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
        let utType = UTType(filenameExtension: fileURL.pathExtension)
        let mimeType = utType?.preferredMIMEType ?? "application/octet-stream"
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
        guard let client = try? session.activeAPIClient() else { return }
        let thread = state(for: botID)
        do {
            let resp = try await client.answerToolQuestion(
                id: questionID,
                request: AnswerToolQuestionRequest(answers: answers)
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
        guard let client = try? session.activeAPIClient() else { return }
        let thread = state(for: botID)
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
        guard let client = try? session.activeAPIClient() else { return }
        let thread = state(for: botID)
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
        guard let client = try? session.activeAPIClient() else { return }
        let thread = state(for: botID)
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
        guard let client = try? session.activeAPIClient() else { return }
        let thread = state(for: botID)
        do {
            let resp = try await client.stopToolApproval(id: approvalID)
            thread.ledger.applyApprovalUpdate(resp.approval)
            thread.bumpVersion()
        } catch {
            thread.lastError = session.localizedError(error)
        }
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

        var throttle = StreamingThrottleState(
            deltaInterval: deltaThrottleIntervalSeconds,
            statusInterval: statusThrottleIntervalSeconds
        )
        var pendingFlushTask: Task<Void, Never>?

        func flushPending() {
            pendingFlushTask?.cancel()
            pendingFlushTask = nil
            let now = Date().timeIntervalSinceReferenceDate
            if let delta = throttle.flushDelta(at: now) {
                let targetMsgID = thread.activeStreamingMessageID ?? "run-\(runID)"
                thread.ledger.applyStreamDelta(
                    runID: runID,
                    messageID: targetMsgID,
                    deltaText: delta,
                    userID: userID
                )
            }
            if let status = throttle.flushStatus(at: now) {
                let targetMsgID = thread.activeStreamingMessageID ?? "run-\(runID)"
                thread.ledger.applyStreamStatus(runID: runID, messageID: targetMsgID, text: status)
            }
            thread.bumpVersion()
        }

        func scheduleFlush(after seconds: TimeInterval) {
            guard pendingFlushTask == nil else { return }
            let delayNs = UInt64(max(0.002, seconds) * 1_000_000_000)
            pendingFlushTask = Task { @MainActor in
                try? await Task.sleep(nanoseconds: delayNs)
                guard !Task.isCancelled else { return }
                flushPending()
            }
        }

        defer {
            pendingFlushTask?.cancel()
        }

        do {
            let stream = try await client.streamRun(runID: runID)
            for try await sseEvent in stream {
                guard !Task.isCancelled else { break }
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
                            scheduleFlush(after: deltaThrottleIntervalSeconds)
                        }
                    }

                case .status:
                    if let payload = try? envelope.decodeData(SSEStatusPayload.self) {
                        if !payload.messageID.isEmpty {
                            thread.activeStreamingMessageID = payload.messageID
                        }
                        if let ready = throttle.receiveStatus(payload.text, at: now) {
                            let targetMsgID = payload.messageID.isEmpty ? (thread.activeStreamingMessageID ?? "run-\(runID)") : payload.messageID
                            thread.ledger.applyStreamStatus(runID: runID, messageID: targetMsgID, text: ready)
                            thread.bumpVersion()
                        } else {
                            scheduleFlush(after: statusThrottleIntervalSeconds)
                        }
                    }

                case .messageBubble:
                    flushPending()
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
                    if let payload = try? envelope.decodeData(SSETodoUpdatedPayload.self),
                       let msgID = payload.messageID ?? thread.activeStreamingMessageID {
                        thread.ledger.applyTodoUpdate(payload.items, messageID: msgID)
                        thread.bumpVersion()
                    }

                case .approvalRequired:
                    flushPending()
                    if let payload = try? envelope.decodeData(SSEApprovalRequiredPayload.self),
                       let approval = payload.approval {
                        thread.ledger.applyApprovalUpdate(approval)
                        thread.bumpVersion()
                    }

                case .questionRequired:
                    flushPending()
                    if let payload = try? envelope.decodeData(SSEQuestionRequiredPayload.self),
                       let question = payload.question {
                        thread.ledger.applyQuestionUpdate(question)
                        thread.bumpVersion()
                    }

                case .done:
                    flushPending()
                    let payload = (try? envelope.decodeData(SSEDonePayload.self)) ?? SSEDonePayload()
                    thread.ledger.applyRunDone(runID: runID, payload: payload)
                    thread.activeStreamingMessageID = nil
                    thread.bumpVersion()
                    return

                case .stopped:
                    flushPending()
                    let payload = (try? envelope.decodeData(SSEStoppedPayload.self)) ?? SSEStoppedPayload(emptyCanceled: false)
                    thread.ledger.applyRunStopped(runID: runID, payload: payload)
                    thread.activeStreamingMessageID = nil
                    thread.bumpVersion()
                    return

                case .error:
                    flushPending()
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
                    thread.bumpVersion()
                    return

                default:
                    break
                }
            }
            flushPending()
        } catch {
            if !Task.isCancelled {
                flushPending()
                thread.ledger.applyRunError(runID: runID)
                thread.activeStreamingMessageID = nil
                thread.lastError = session.localizedError(error)
                thread.bumpVersion()
            }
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
