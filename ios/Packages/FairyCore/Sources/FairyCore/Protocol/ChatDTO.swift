import Foundation

public enum MessageRole: FairyWireEnum {
    case user
    case assistant
    case systemEvent
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "user": self = .user
        case "assistant": self = .assistant
        case "system_event": self = .systemEvent
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .user: return "user"
        case .assistant: return "assistant"
        case .systemEvent: return "system_event"
        case .unknown(let value): return value
        }
    }
}

public enum SystemEventType: FairyWireEnum {
    case scheduleChanged
    case emailAutomationChanged
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "schedule_changed": self = .scheduleChanged
        case "email_automation_changed", "email_automation_created": self = .emailAutomationChanged
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .scheduleChanged: return "schedule_changed"
        case .emailAutomationChanged: return "email_automation_changed"
        case .unknown(let value): return value
        }
    }
}

public enum ScheduleEventAction: FairyWireEnum {
    case created
    case updated
    case deleted
    case paused
    case resumed
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "created": self = .created
        case "updated": self = .updated
        case "deleted": self = .deleted
        case "paused": self = .paused
        case "resumed": self = .resumed
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .created: return "created"
        case .updated: return "updated"
        case .deleted: return "deleted"
        case .paused: return "paused"
        case .resumed: return "resumed"
        case .unknown(let value): return value
        }
    }
}

public struct SystemEventDTO: Sendable, Codable, Equatable {
    public let type: SystemEventType
    public let action: ScheduleEventAction?
    public let scheduleID: String?
    public let automationID: String?
    public let title: String?
    public let reason: String?

    enum CodingKeys: String, CodingKey {
        case type
        case action
        case scheduleID = "schedule_id"
        case automationID = "automation_id"
        case title
        case reason
    }

    public init(
        type: SystemEventType,
        action: ScheduleEventAction? = nil,
        scheduleID: String? = nil,
        automationID: String? = nil,
        title: String? = nil,
        reason: String? = nil
    ) {
        self.type = type
        self.action = action
        self.scheduleID = scheduleID
        self.automationID = automationID
        self.title = title
        self.reason = reason
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let rawType = try c.decode(String.self, forKey: .type)
        self.type = SystemEventType(wireValue: rawType)
        let decodedAction = try c.decodeIfPresent(ScheduleEventAction.self, forKey: .action)
        if rawType == "email_automation_created" && decodedAction == nil {
            self.action = .created
        } else {
            self.action = decodedAction
        }
        self.scheduleID = try c.decodeIfPresent(String.self, forKey: .scheduleID)
        self.automationID = try c.decodeIfPresent(String.self, forKey: .automationID)
        self.title = try c.decodeIfPresent(String.self, forKey: .title)
        self.reason = try c.decodeIfPresent(String.self, forKey: .reason)
    }
}

public enum MessageStatus: FairyWireEnum {
    case streaming
    case awaitingApproval
    case awaitingQuestion
    case awaitingBrowserHuman
    case completed
    case stopped
    case failed
    case superseded
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "streaming": self = .streaming
        case "awaiting_approval": self = .awaitingApproval
        case "awaiting_question": self = .awaitingQuestion
        case "awaiting_browser_human": self = .awaitingBrowserHuman
        case "completed": self = .completed
        case "stopped": self = .stopped
        case "failed": self = .failed
        case "superseded": self = .superseded
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .streaming: return "streaming"
        case .awaitingApproval: return "awaiting_approval"
        case .awaitingQuestion: return "awaiting_question"
        case .awaitingBrowserHuman: return "awaiting_browser_human"
        case .completed: return "completed"
        case .stopped: return "stopped"
        case .failed: return "failed"
        case .superseded: return "superseded"
        case .unknown(let value): return value
        }
    }
}

public enum RecallSourceType: FairyWireEnum {
    case coldMemory
    case topicSegment
    case historyMessage
    case quotePair
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "cold_memory": self = .coldMemory
        case "topic_segment": self = .topicSegment
        case "history_message": self = .historyMessage
        case "quote_pair": self = .quotePair
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .coldMemory: return "cold_memory"
        case .topicSegment: return "topic_segment"
        case .historyMessage: return "history_message"
        case .quotePair: return "quote_pair"
        case .unknown(let value): return value
        }
    }
}

public struct RecallItemDTO: Sendable, Codable, Equatable {
    public let sourceType: RecallSourceType
    public let sourceID: String
    public let scope: MemoryScope?
    public let snippet: String
    public let score: Double?
    public let createdAt: Date?

    enum CodingKeys: String, CodingKey {
        case sourceType = "source_type"
        case sourceID = "source_id"
        case scope
        case snippet
        case score
        case createdAt = "created_at"
    }
}

public struct RecallMetaDTO: Sendable, Codable, Equatable {
    public let summary: String
    public let coldMemoryCount: Int
    public let historySegmentCount: Int
    public let quotePairAdded: Bool
    public let items: [RecallItemDTO]?

    enum CodingKeys: String, CodingKey {
        case summary
        case coldMemoryCount = "cold_memory_count"
        case historySegmentCount = "history_segment_count"
        case quotePairAdded = "quote_pair_added"
        case items
    }
}

public struct MemoryEventDTO: Sendable, Codable, Equatable {
    public let action: MemoryRevisionAction
    public let scope: MemoryScope
    public let memoryID: String?
    public let revisionID: String
    public let summary: String
    public let blocklistIDs: [String]?
    public let canRevert: Bool

    enum CodingKeys: String, CodingKey {
        case action
        case scope
        case memoryID = "memory_id"
        case revisionID = "revision_id"
        case summary
        case blocklistIDs = "blocklist_ids"
        case canRevert = "can_revert"
    }
}

public struct QuoteReplyPreviewDTO: Sendable, Codable, Equatable {
    public let messageID: String
    public let seq: Int64
    public let role: MessageRole
    public let snippet: String
    public let createdAt: Date

    enum CodingKeys: String, CodingKey {
        case messageID = "message_id"
        case seq
        case role
        case snippet
        case createdAt = "created_at"
    }

    public init(messageID: String, seq: Int64, role: MessageRole, snippet: String, createdAt: Date = Date()) {
        self.messageID = messageID
        self.seq = seq
        self.role = role
        self.snippet = snippet
        self.createdAt = createdAt
    }
}

public struct CitationDTO: Sendable, Codable, Equatable {
    public let index: Int
    public let title: String
    public let domain: String
    public let url: String
    public let publishedAt: String?

    enum CodingKeys: String, CodingKey {
        case index
        case title
        case domain
        case url
        case publishedAt = "published_at"
    }
}

public struct ToolTraceDTO: Sendable, Codable, Equatable {
    public let callID: String
    public let toolName: String?
    public let sourceKey: String?
    public let riskLevel: String?
    public let capsuleMode: String?
    public let runningLabel: String?
    public let actionLabel: String?
    public let stepIndex: Int?
    public let succeeded: Bool
    public let errorCode: String?
    public let summary: String?
    public let durationMs: Int64?
    public let exitCode: Int?
    public let linesAdded: Int?
    public let linesRemoved: Int?
    public let diffPreview: String?
    public let outputPreview: String?
    public let outputTruncated: Bool?
    public let revealPath: String?
    public let citations: [CitationDTO]?

    public init(
        callID: String,
        toolName: String? = nil,
        sourceKey: String? = nil,
        riskLevel: String? = nil,
        capsuleMode: String? = nil,
        runningLabel: String? = nil,
        actionLabel: String? = nil,
        stepIndex: Int? = nil,
        succeeded: Bool,
        errorCode: String? = nil,
        summary: String? = nil,
        durationMs: Int64? = nil,
        exitCode: Int? = nil,
        linesAdded: Int? = nil,
        linesRemoved: Int? = nil,
        diffPreview: String? = nil,
        outputPreview: String? = nil,
        outputTruncated: Bool? = nil,
        revealPath: String? = nil,
        citations: [CitationDTO]? = nil
    ) {
        self.callID = callID
        self.toolName = toolName
        self.sourceKey = sourceKey
        self.riskLevel = riskLevel
        self.capsuleMode = capsuleMode
        self.runningLabel = runningLabel
        self.actionLabel = actionLabel
        self.stepIndex = stepIndex
        self.succeeded = succeeded
        self.errorCode = errorCode
        self.summary = summary
        self.durationMs = durationMs
        self.exitCode = exitCode
        self.linesAdded = linesAdded
        self.linesRemoved = linesRemoved
        self.diffPreview = diffPreview
        self.outputPreview = outputPreview
        self.outputTruncated = outputTruncated
        self.revealPath = revealPath
        self.citations = citations
    }

    enum CodingKeys: String, CodingKey {
        case callID = "call_id"
        case toolName = "tool_name"
        case sourceKey = "source_key"
        case riskLevel = "risk_level"
        case capsuleMode = "capsule_mode"
        case runningLabel = "running_label"
        case actionLabel = "action_label"
        case stepIndex = "step_index"
        case succeeded
        case errorCode = "error_code"
        case summary
        case durationMs = "duration_ms"
        case exitCode = "exit_code"
        case linesAdded = "lines_added"
        case linesRemoved = "lines_removed"
        case diffPreview = "diff_preview"
        case outputPreview = "output_preview"
        case outputTruncated = "output_truncated"
        case revealPath = "reveal_path"
        case citations
    }
}

/// Aligns 1:1 with `shared/protocol/chat.go` `MessageDTO`.
public struct MessageDTO: Sendable, Codable, Equatable, Identifiable {
    public let id: String
    public let botID: String
    public let userID: String
    public let seq: Int64
    public let clientMsgID: String?
    public let role: MessageRole
    public var content: String
    public var status: MessageStatus
    public let replyToMessageID: String?
    public let replyToPreview: QuoteReplyPreviewDTO?
    public let parentUserMessageID: String?
    public let topicSegmentID: String?
    public let runID: String?
    public let bubbleIndex: Int?
    public let isCarrier: Bool?
    public let recallMeta: RecallMetaDTO?
    public let memoryEvents: [MemoryEventDTO]?
    public let toolTraces: [ToolTraceDTO]?
    public let citations: [CitationDTO]?
    public var uiBlocks: [UIBlockDTO]?
    public var todoItems: [TodoItemDTO]?
    public let attachments: [AttachmentDTO]?
    public var approvals: [ToolApprovalDTO]?
    public var questions: [QuestionDTO]?
    public var browserHandoffs: [BrowserHandoffDTO]?
    public let systemEvent: SystemEventDTO?
    public let tokenCount: Int
    public let createdAt: Date
    public var updatedAt: Date

    enum CodingKeys: String, CodingKey {
        case id
        case botID = "bot_id"
        case userID = "user_id"
        case seq
        case clientMsgID = "client_msg_id"
        case role
        case content
        case status
        case replyToMessageID = "reply_to_message_id"
        case replyToPreview = "reply_to_preview"
        case parentUserMessageID = "parent_user_message_id"
        case topicSegmentID = "topic_segment_id"
        case runID = "run_id"
        case bubbleIndex = "bubble_index"
        case isCarrier = "is_carrier"
        case recallMeta = "recall_meta"
        case memoryEvents = "memory_events"
        case toolTraces = "tool_traces"
        case citations
        case uiBlocks = "ui_blocks"
        case todoItems = "todo_items"
        case attachments
        case approvals
        case questions
        case browserHandoffs = "browser_handoffs"
        case systemEvent = "system_event"
        case tokenCount = "token_count"
        case createdAt = "created_at"
        case updatedAt = "updated_at"
    }

    public init(
        id: String,
        botID: String,
        userID: String,
        seq: Int64 = 0,
        clientMsgID: String? = nil,
        role: MessageRole,
        content: String,
        status: MessageStatus = .completed,
        replyToMessageID: String? = nil,
        replyToPreview: QuoteReplyPreviewDTO? = nil,
        parentUserMessageID: String? = nil,
        topicSegmentID: String? = nil,
        runID: String? = nil,
        bubbleIndex: Int? = nil,
        isCarrier: Bool? = nil,
        recallMeta: RecallMetaDTO? = nil,
        memoryEvents: [MemoryEventDTO]? = nil,
        toolTraces: [ToolTraceDTO]? = nil,
        citations: [CitationDTO]? = nil,
        uiBlocks: [UIBlockDTO]? = nil,
        todoItems: [TodoItemDTO]? = nil,
        attachments: [AttachmentDTO]? = nil,
        approvals: [ToolApprovalDTO]? = nil,
        questions: [QuestionDTO]? = nil,
        browserHandoffs: [BrowserHandoffDTO]? = nil,
        systemEvent: SystemEventDTO? = nil,
        tokenCount: Int = 0,
        createdAt: Date = Date(),
        updatedAt: Date = Date()
    ) {
        self.id = id
        self.botID = botID
        self.userID = userID
        self.seq = seq
        self.clientMsgID = clientMsgID
        self.role = role
        self.content = content
        self.status = status
        self.replyToMessageID = replyToMessageID
        self.replyToPreview = replyToPreview
        self.parentUserMessageID = parentUserMessageID
        self.topicSegmentID = topicSegmentID
        self.runID = runID
        self.bubbleIndex = bubbleIndex
        self.isCarrier = isCarrier
        self.recallMeta = recallMeta
        self.memoryEvents = memoryEvents
        self.toolTraces = toolTraces
        self.citations = citations
        self.uiBlocks = uiBlocks
        self.todoItems = todoItems
        self.attachments = attachments
        self.approvals = approvals
        self.questions = questions
        self.browserHandoffs = browserHandoffs
        self.systemEvent = systemEvent
        self.tokenCount = tokenCount
        self.createdAt = createdAt
        self.updatedAt = updatedAt
    }
}

public struct SendMessageRequest: Sendable, Codable, Equatable {
    public let clientMsgID: String
    public let content: String
    public let replyToMessageID: String?
    public let attachmentIDs: [String]?
    public let clientInstanceID: String?
    public let targetClientInstanceID: String?

    enum CodingKeys: String, CodingKey {
        case clientMsgID = "client_msg_id"
        case content
        case replyToMessageID = "reply_to_message_id"
        case attachmentIDs = "attachment_ids"
        case clientInstanceID = "client_instance_id"
        case targetClientInstanceID = "target_client_instance_id"
    }

    public init(
        clientMsgID: String,
        content: String,
        replyToMessageID: String? = nil,
        attachmentIDs: [String]? = nil,
        clientInstanceID: String? = nil,
        targetClientInstanceID: String? = nil
    ) {
        self.clientMsgID = clientMsgID
        self.content = content
        self.replyToMessageID = replyToMessageID
        self.attachmentIDs = attachmentIDs
        self.clientInstanceID = clientInstanceID
        self.targetClientInstanceID = targetClientInstanceID
    }
}

public struct SendMessageResponse: Sendable, Codable, Equatable {
    public let userMessage: MessageDTO
    public let assistantMessage: MessageDTO?
    public let runID: String
    public let supersededMessageIDs: [String]?
    public let desktopSelectionRequired: Bool?
    public let onlineDesktopCount: Int?

    enum CodingKeys: String, CodingKey {
        case userMessage = "user_message"
        case assistantMessage = "assistant_message"
        case runID = "run_id"
        case supersededMessageIDs = "superseded_message_ids"
        case desktopSelectionRequired = "desktop_selection_required"
        case onlineDesktopCount = "online_desktop_count"
    }

    public init(
        userMessage: MessageDTO,
        assistantMessage: MessageDTO? = nil,
        runID: String,
        supersededMessageIDs: [String]? = nil,
        desktopSelectionRequired: Bool? = nil,
        onlineDesktopCount: Int? = nil
    ) {
        self.userMessage = userMessage
        self.assistantMessage = assistantMessage
        self.runID = runID
        self.supersededMessageIDs = supersededMessageIDs
        self.desktopSelectionRequired = desktopSelectionRequired
        self.onlineDesktopCount = onlineDesktopCount
    }

    public var hasAssistantMessage: Bool {
        guard let id = assistantMessage?.id else { return false }
        return !id.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }
}

public struct ListMessagesResponse: Sendable, Codable, Equatable {
    @NullSafeArray public var messages: [MessageDTO]
    public let hasMoreBefore: Bool
    public let hasMoreAfter: Bool

    enum CodingKeys: String, CodingKey {
        case messages
        case hasMoreBefore = "has_more_before"
        case hasMoreAfter = "has_more_after"
    }

    public init(messages: [MessageDTO] = [], hasMoreBefore: Bool = false, hasMoreAfter: Bool = false) {
        self._messages = NullSafeArray(wrappedValue: messages)
        self.hasMoreBefore = hasMoreBefore
        self.hasMoreAfter = hasMoreAfter
    }
}

public struct StopRunResponse: Sendable, Codable, Equatable {
    public let runID: String
    public let status: MessageStatus
    public let emptyCanceled: Bool

    enum CodingKeys: String, CodingKey {
        case runID = "run_id"
        case status
        case emptyCanceled = "empty_canceled"
    }

    public init(runID: String, status: MessageStatus, emptyCanceled: Bool) {
        self.runID = runID
        self.status = status
        self.emptyCanceled = emptyCanceled
    }
}

public struct MessageSearchHitDTO: Sendable, Codable, Equatable {
    public let message: MessageDTO
    public let botName: String
    public let snippet: String

    enum CodingKeys: String, CodingKey {
        case message
        case botName = "bot_name"
        case snippet
    }

    public init(message: MessageDTO, botName: String, snippet: String) {
        self.message = message
        self.botName = botName
        self.snippet = snippet
    }
}

public typealias SearchMessageHitDTO = MessageSearchHitDTO

public struct SearchMessagesResponse: Sendable, Codable, Equatable {
    public let query: String
    @NullSafeArray public var hits: [MessageSearchHitDTO]

    public init(query: String, hits: [MessageSearchHitDTO] = []) {
        self.query = query
        self._hits = NullSafeArray(wrappedValue: hits)
    }
}

// MARK: - Run SSE Payloads (`shared/protocol/sse.go`)

public enum SSEEventType: FairyWireEnum {
    case recallMeta
    case status
    case delta
    case messageBubble
    case memoryEvent
    case usage
    case done
    case stopped
    case error
    case toolStart
    case toolProgress
    case toolEnd
    case approvalRequired
    case uiBlockAdded
    case todoUpdated
    case questionRequired
    case browserHandoffRequired
    case browserHandoffUpdated
    case browserHandoffResolved
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "recall_meta": self = .recallMeta
        case "status": self = .status
        case "delta": self = .delta
        case "message_bubble": self = .messageBubble
        case "memory_event": self = .memoryEvent
        case "usage": self = .usage
        case "done": self = .done
        case "stopped": self = .stopped
        case "error": self = .error
        case "tool_start": self = .toolStart
        case "tool_progress": self = .toolProgress
        case "tool_end": self = .toolEnd
        case "approval_required": self = .approvalRequired
        case "ui_block_added": self = .uiBlockAdded
        case "todo_updated": self = .todoUpdated
        case "question_required": self = .questionRequired
        case "browser_handoff_required": self = .browserHandoffRequired
        case "browser_handoff_updated": self = .browserHandoffUpdated
        case "browser_handoff_resolved": self = .browserHandoffResolved
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .recallMeta: return "recall_meta"
        case .status: return "status"
        case .delta: return "delta"
        case .messageBubble: return "message_bubble"
        case .memoryEvent: return "memory_event"
        case .usage: return "usage"
        case .done: return "done"
        case .stopped: return "stopped"
        case .error: return "error"
        case .toolStart: return "tool_start"
        case .toolProgress: return "tool_progress"
        case .toolEnd: return "tool_end"
        case .approvalRequired: return "approval_required"
        case .uiBlockAdded: return "ui_block_added"
        case .todoUpdated: return "todo_updated"
        case .questionRequired: return "question_required"
        case .browserHandoffRequired: return "browser_handoff_required"
        case .browserHandoffUpdated: return "browser_handoff_updated"
        case .browserHandoffResolved: return "browser_handoff_resolved"
        case .unknown(let value): return value
        }
    }
}

/// Aligns 1:1 with `shared/protocol/sse.go` `SSEEnvelope`.
public struct RunSSEEnvelope: Sendable, Codable, Equatable {
    public let id: String?
    public let event: SSEEventType
    public let runID: String
    public let timestamp: Date
    public let data: JSONValue?

    enum CodingKeys: String, CodingKey {
        case id
        case event
        case runID = "run_id"
        case timestamp
        case data
    }

    public init(
        id: String? = nil,
        event: SSEEventType,
        runID: String,
        timestamp: Date = Date(),
        data: JSONValue? = nil
    ) {
        self.id = id
        self.event = event
        self.runID = runID
        self.timestamp = timestamp
        self.data = data
    }

    public func decodeData<T: Decodable>(_ type: T.Type) throws -> T {
        guard let data else {
            throw DecodingError.valueNotFound(
                T.self,
                DecodingError.Context(
                    codingPath: [CodingKeys.data],
                    debugDescription: "Missing SSE envelope data"
                )
            )
        }
        return try data.decode(type)
    }
}

public struct SSEDeltaPayload: Sendable, Codable, Equatable {
    public let text: String
    public let seq: Int64?

    public init(text: String, seq: Int64? = nil) {
        self.text = text
        self.seq = seq
    }
}

public struct SSEMessageBubblePayload: Sendable, Codable, Equatable {
    public let message: MessageDTO
    public let runID: String
    public let parentUserMessageID: String?
    public let bubbleIndex: Int
    public let hasMoreToolWork: Bool?

    enum CodingKeys: String, CodingKey {
        case message
        case runID = "run_id"
        case parentUserMessageID = "parent_user_message_id"
        case bubbleIndex = "bubble_index"
        case hasMoreToolWork = "has_more_tool_work"
    }

    public init(
        message: MessageDTO,
        runID: String,
        parentUserMessageID: String? = nil,
        bubbleIndex: Int,
        hasMoreToolWork: Bool? = nil
    ) {
        self.message = message
        self.runID = runID
        self.parentUserMessageID = parentUserMessageID
        self.bubbleIndex = bubbleIndex
        self.hasMoreToolWork = hasMoreToolWork
    }
}

public struct SSEStatusPayload: Sendable, Codable, Equatable {
    public let botID: String
    public let messageID: String
    public let text: String

    enum CodingKeys: String, CodingKey {
        case botID = "bot_id"
        case messageID = "message_id"
        case text
    }

    public init(botID: String, messageID: String, text: String) {
        self.botID = botID
        self.messageID = messageID
        self.text = text
    }
}

public struct SSEDonePayload: Sendable, Codable, Equatable {
    public let message: MessageDTO?
    public let messages: [MessageDTO]?
    public let bubbleCount: Int?
    public let suppressedNoOutput: Bool?

    enum CodingKeys: String, CodingKey {
        case message
        case messages
        case bubbleCount = "bubble_count"
        case suppressedNoOutput = "suppressed_no_output"
    }

    public init(
        message: MessageDTO? = nil,
        messages: [MessageDTO]? = nil,
        bubbleCount: Int? = nil,
        suppressedNoOutput: Bool? = nil
    ) {
        self.message = message
        self.messages = messages
        self.bubbleCount = bubbleCount
        self.suppressedNoOutput = suppressedNoOutput
    }

    public init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        self.messages = try container.decodeIfPresent([MessageDTO].self, forKey: .messages)
        self.bubbleCount = try container.decodeIfPresent(Int.self, forKey: .bubbleCount)
        self.suppressedNoOutput = try container.decodeIfPresent(Bool.self, forKey: .suppressedNoOutput)
        self.message = try Self.decodeMessageIgnoringGoZeroValue(
            from: container,
            forKey: .message,
            suppressedNoOutput: self.suppressedNoOutput == true
        )
    }

    static func decodeMessageIgnoringGoZeroValue<K: CodingKey>(
        from container: KeyedDecodingContainer<K>,
        forKey key: K,
        suppressedNoOutput: Bool = false
    ) throws -> MessageDTO? {
        guard let raw = try container.decodeIfPresent(JSONValue.self, forKey: key), raw != .null else {
            return nil
        }
        if case .object(let dict) = raw {
            let id = dict["id"]?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            let role = dict["role"]?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            if id.isEmpty || (suppressedNoOutput && role.isEmpty) {
                return nil
            }
        }
        return try raw.decode(MessageDTO.self)
    }
}

public struct SSEStoppedPayload: Sendable, Codable, Equatable {
    public let message: MessageDTO?
    public let emptyCanceled: Bool
    public let bubbleCount: Int?

    enum CodingKeys: String, CodingKey {
        case message
        case emptyCanceled = "empty_canceled"
        case bubbleCount = "bubble_count"
    }

    public init(message: MessageDTO? = nil, emptyCanceled: Bool, bubbleCount: Int? = nil) {
        self.message = message
        self.emptyCanceled = emptyCanceled
        self.bubbleCount = bubbleCount
    }

    public init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        self.emptyCanceled = try container.decode(Bool.self, forKey: .emptyCanceled)
        self.bubbleCount = try container.decodeIfPresent(Int.self, forKey: .bubbleCount)
        self.message = try SSEDonePayload.decodeMessageIgnoringGoZeroValue(from: container, forKey: .message)
    }
}

public struct SSEErrorPayload: Sendable, Codable, Equatable {
    public let code: FairyErrorCode
    public let message: String
    public let retryable: Bool
    public let preservedBubbleCount: Int?

    enum CodingKeys: String, CodingKey {
        case code
        case message
        case retryable
        case preservedBubbleCount = "preserved_bubble_count"
    }
}

public struct SSEApprovalRequiredPayload: Sendable, Codable, Equatable {
    public let approvalID: String
    public let callID: String
    public let toolName: String
    public let action: String
    public let riskLevel: String?
    public let details: [String: JSONValue]?
    public let expiresAt: Date?
    public let messageID: String?
    public let approval: ToolApprovalDTO?

    enum CodingKeys: String, CodingKey {
        case approvalID = "approval_id"
        case callID = "call_id"
        case toolName = "tool_name"
        case action
        case riskLevel = "risk_level"
        case details
        case expiresAt = "expires_at"
        case messageID = "message_id"
        case approval
    }
}

public struct SSEUIBlockAddedPayload: Sendable, Codable, Equatable {
    public let messageID: String?
    public let block: UIBlockDTO

    enum CodingKeys: String, CodingKey {
        case messageID = "message_id"
        case block
    }
}

public struct SSETodoUpdatedPayload: Sendable, Codable, Equatable {
    public let messageID: String?
    @NullSafeArray public var items: [TodoItemDTO]

    enum CodingKeys: String, CodingKey {
        case messageID = "message_id"
        case items
    }

    public init(messageID: String? = nil, items: [TodoItemDTO] = []) {
        self.messageID = messageID
        self._items = NullSafeArray(wrappedValue: items)
    }
}

public struct SSEQuestionRequiredPayload: Sendable, Codable, Equatable {
    public let questionID: String
    public let callID: String
    public let messageID: String?
    public let expiresAt: Date?
    public let question: QuestionDTO?

    enum CodingKeys: String, CodingKey {
        case questionID = "question_id"
        case callID = "call_id"
        case messageID = "message_id"
        case expiresAt = "expires_at"
        case question
    }
}

// MARK: - Sync & Realtime User Events (`shared/protocol/sync.go`)

public enum SyncEntityType: FairyWireEnum {
    case bot
    case botSection
    case message
    case memory
    case blocklist
    case userState
    case connection
    case approval
    case question
    case schedule
    case scheduledSend
    case emailAutomation
    case browserHandoff
    case skill
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "bot": self = .bot
        case "bot_section": self = .botSection
        case "message": self = .message
        case "memory": self = .memory
        case "blocklist": self = .blocklist
        case "user_state": self = .userState
        case "connection": self = .connection
        case "approval": self = .approval
        case "question": self = .question
        case "schedule": self = .schedule
        case "scheduled_send": self = .scheduledSend
        case "email_automation": self = .emailAutomation
        case "browser_handoff": self = .browserHandoff
        case "skill": self = .skill
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .bot: return "bot"
        case .botSection: return "bot_section"
        case .message: return "message"
        case .memory: return "memory"
        case .blocklist: return "blocklist"
        case .userState: return "user_state"
        case .connection: return "connection"
        case .approval: return "approval"
        case .question: return "question"
        case .schedule: return "schedule"
        case .scheduledSend: return "scheduled_send"
        case .emailAutomation: return "email_automation"
        case .browserHandoff: return "browser_handoff"
        case .skill: return "skill"
        case .unknown(let value): return value
        }
    }
}

public enum SyncOp: FairyWireEnum {
    case upsert
    case delete
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "upsert": self = .upsert
        case "delete": self = .delete
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .upsert: return "upsert"
        case .delete: return "delete"
        case .unknown(let value): return value
        }
    }
}

public struct SyncEventDTO: Sendable, Codable, Equatable {
    public let changeSeq: Int64
    public let userID: String
    public let entityType: SyncEntityType
    public let entityID: String
    public let op: SyncOp
    public let payload: JSONValue?
    public let createdAt: Date

    enum CodingKeys: String, CodingKey {
        case changeSeq = "change_seq"
        case userID = "user_id"
        case entityType = "entity_type"
        case entityID = "entity_id"
        case op
        case payload
        case createdAt = "created_at"
    }
}

/// Client-safe read-only model descriptor included in `/v1/sync/bootstrap`. Never contains admin secrets/URLs.
public struct ClientModelSummaryDTO: Sendable, Codable, Equatable, Identifiable {
    public let id: String
    public let provider: String
    public let providerModelID: String
    public let displayName: String
    public let supportsTools: Bool
    public let supportsCaching: Bool
    public let supportsVision: Bool
    public let isDefault: Bool
    public let isEnabled: Bool

    enum CodingKeys: String, CodingKey {
        case id
        case provider
        case providerModelID = "provider_model_id"
        case displayName = "display_name"
        case supportsTools = "supports_tools"
        case supportsCaching = "supports_caching"
        case supportsVision = "supports_vision"
        case isDefault = "is_default"
        case isEnabled = "is_enabled"
    }
}

public struct SyncBootstrapResponse: Sendable, Codable, Equatable {
    public let user: UserDTO
    @NullSafeArray public var bots: [BotDTO]
    @NullSafeArray public var botSections: [BotSectionDTO]
    @NullSafeArray public var models: [ClientModelSummaryDTO]
    @NullSafeArray public var globalMemories: [MemoryDTO]
    public let changeSeq: Int64
    public let serverTime: Date

    enum CodingKeys: String, CodingKey {
        case user
        case bots
        case botSections = "bot_sections"
        case models
        case globalMemories = "global_memories"
        case changeSeq = "change_seq"
        case serverTime = "server_time"
    }

    public init(
        user: UserDTO,
        bots: [BotDTO] = [],
        botSections: [BotSectionDTO] = [],
        models: [ClientModelSummaryDTO] = [],
        globalMemories: [MemoryDTO] = [],
        changeSeq: Int64,
        serverTime: Date
    ) {
        self.user = user
        self._bots = NullSafeArray(wrappedValue: bots)
        self._botSections = NullSafeArray(wrappedValue: botSections)
        self._models = NullSafeArray(wrappedValue: models)
        self._globalMemories = NullSafeArray(wrappedValue: globalMemories)
        self.changeSeq = changeSeq
        self.serverTime = serverTime
    }
}

public struct SyncChangesResponse: Sendable, Codable, Equatable {
    @NullSafeArray public var events: [SyncEventDTO]
    public let latestSeq: Int64
    public let hasMore: Bool
    public let resetNeeded: Bool?

    enum CodingKeys: String, CodingKey {
        case events
        case latestSeq = "latest_seq"
        case hasMore = "has_more"
        case resetNeeded = "reset_needed"
    }

    public init(events: [SyncEventDTO] = [], latestSeq: Int64, hasMore: Bool, resetNeeded: Bool? = nil) {
        self._events = NullSafeArray(wrappedValue: events)
        self.latestSeq = latestSeq
        self.hasMore = hasMore
        self.resetNeeded = resetNeeded
    }
}

public enum UserEventType: FairyWireEnum {
    case botUpdated
    case botSectionUpdated
    case runStarted
    case runFinished
    case messageCreated
    case memoryChanged
    case userUpdated
    case accountRevoked
    case connectionUpdated
    case approvalUpdated
    case approvalProgress
    case questionUpdated
    case scheduleUpdated
    case scheduleTriggered
    case scheduledSendUpdated
    case emailAutomationUpdated
    case desktopDevicesChanged
    case browserHandoffUpdated
    case browserHandoffRequired
    case browserHandoffResolved
    case botSkillsUpdated
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "bot_updated": self = .botUpdated
        case "bot_section_updated": self = .botSectionUpdated
        case "run_started": self = .runStarted
        case "run_finished": self = .runFinished
        case "message_created": self = .messageCreated
        case "memory_changed": self = .memoryChanged
        case "user_updated": self = .userUpdated
        case "account_revoked": self = .accountRevoked
        case "connection_updated": self = .connectionUpdated
        case "approval_updated": self = .approvalUpdated
        case "approval_progress": self = .approvalProgress
        case "question_updated": self = .questionUpdated
        case "schedule_updated": self = .scheduleUpdated
        case "schedule_triggered": self = .scheduleTriggered
        case "scheduled_send_updated": self = .scheduledSendUpdated
        case "email_automation_updated": self = .emailAutomationUpdated
        case "desktop_devices_changed": self = .desktopDevicesChanged
        case "browser_handoff_updated": self = .browserHandoffUpdated
        case "browser_handoff_required", "browser_handoff.required": self = .browserHandoffRequired
        case "browser_handoff_resolved", "browser_handoff.resolved": self = .browserHandoffResolved
        case "bot_skills_updated": self = .botSkillsUpdated
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .botUpdated: return "bot_updated"
        case .botSectionUpdated: return "bot_section_updated"
        case .runStarted: return "run_started"
        case .runFinished: return "run_finished"
        case .messageCreated: return "message_created"
        case .memoryChanged: return "memory_changed"
        case .userUpdated: return "user_updated"
        case .accountRevoked: return "account_revoked"
        case .connectionUpdated: return "connection_updated"
        case .approvalUpdated: return "approval_updated"
        case .approvalProgress: return "approval_progress"
        case .questionUpdated: return "question_updated"
        case .scheduleUpdated: return "schedule_updated"
        case .scheduleTriggered: return "schedule_triggered"
        case .scheduledSendUpdated: return "scheduled_send_updated"
        case .emailAutomationUpdated: return "email_automation_updated"
        case .desktopDevicesChanged: return "desktop_devices_changed"
        case .browserHandoffUpdated: return "browser_handoff_updated"
        case .browserHandoffRequired: return "browser_handoff_required"
        case .browserHandoffResolved: return "browser_handoff_resolved"
        case .botSkillsUpdated: return "bot_skills_updated"
        case .unknown(let value): return value
        }
    }
}

public struct SyncEventEnvelope: Sendable, Codable, Equatable {
    public let event: UserEventType
    public let userID: String
    public let changeSeq: Int64?
    public let timestamp: Date
    public let data: JSONValue?

    enum CodingKeys: String, CodingKey {
        case event
        case userID = "user_id"
        case changeSeq = "change_seq"
        case timestamp
        case data
    }

    public init(
        event: UserEventType,
        userID: String,
        changeSeq: Int64? = nil,
        timestamp: Date = Date(),
        data: JSONValue? = nil
    ) {
        self.event = event
        self.userID = userID
        self.changeSeq = changeSeq
        self.timestamp = timestamp
        self.data = data
    }
}

public typealias UserEventEnvelope = SyncEventEnvelope

public enum RunFinishedReason: FairyWireEnum {
    case completed
    case stopped
    case failed
    case reset
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "completed": self = .completed
        case "stopped": self = .stopped
        case "failed": self = .failed
        case "reset": self = .reset
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .completed: return "completed"
        case .stopped: return "stopped"
        case .failed: return "failed"
        case .reset: return "reset"
        case .unknown(let value): return value
        }
    }
}

public struct RunFinishedEventData: Sendable, Codable, Equatable {
    public let botID: String
    public let runID: String
    public let assistantMessageID: String?
    public let status: MessageStatus
    public let reason: RunFinishedReason?
    public let preview: String?
    public let bubbleCount: Int?
    public let notificationSummary: String?
    public let suppressedNoOutput: Bool?

    enum CodingKeys: String, CodingKey {
        case botID = "bot_id"
        case runID = "run_id"
        case assistantMessageID = "assistant_message_id"
        case status
        case reason
        case preview
        case bubbleCount = "bubble_count"
        case notificationSummary = "notification_summary"
        case suppressedNoOutput = "suppressed_no_output"
    }
}

public struct MessageCreatedEventData: Sendable, Codable, Equatable {
    public let botID: String
    public let message: MessageDTO

    enum CodingKeys: String, CodingKey {
        case botID = "bot_id"
        case message
    }
}

public struct ApprovalUpdatedEventData: Sendable, Codable, Equatable {
    public let botID: String
    public let messageID: String
    public let approval: ToolApprovalDTO

    enum CodingKeys: String, CodingKey {
        case botID = "bot_id"
        case messageID = "message_id"
        case approval
    }
}

public struct QuestionUpdatedEventData: Sendable, Codable, Equatable {
    public let botID: String
    public let messageID: String
    public let question: QuestionDTO

    enum CodingKeys: String, CodingKey {
        case botID = "bot_id"
        case messageID = "message_id"
        case question
    }
}

public struct DesktopDevicesChangedEventData: Sendable, Codable, Equatable {
    @NullSafeArray public var devices: [ClientDeviceDTO]

    public init(devices: [ClientDeviceDTO] = []) {
        self._devices = NullSafeArray(wrappedValue: devices)
    }
}
