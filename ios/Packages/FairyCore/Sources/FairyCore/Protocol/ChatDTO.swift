import Foundation

public enum MessageRole: String, Sendable, Codable, Equatable, Hashable {
    case user
    case assistant
    case systemEvent = "system_event"
}

public enum SystemEventType: String, Sendable, Codable, Equatable, Hashable {
    case scheduleChanged = "schedule_changed"
}

public enum ScheduleEventAction: String, Sendable, Codable, Equatable, Hashable {
    case created
    case updated
    case deleted
}

public struct SystemEventDTO: Sendable, Codable, Equatable {
    public let type: SystemEventType
    public let action: ScheduleEventAction?
    public let scheduleID: String?
    public let title: String?

    enum CodingKeys: String, CodingKey {
        case type
        case action
        case scheduleID = "schedule_id"
        case title
    }

    public init(
        type: SystemEventType,
        action: ScheduleEventAction? = nil,
        scheduleID: String? = nil,
        title: String? = nil
    ) {
        self.type = type
        self.action = action
        self.scheduleID = scheduleID
        self.title = title
    }
}

public enum MessageStatus: String, Sendable, Codable, Equatable, Hashable {
    case streaming
    case awaitingApproval = "awaiting_approval"
    case awaitingQuestion = "awaiting_question"
    case completed
    case stopped
    case failed
    case superseded
}

public enum RecallSourceType: String, Sendable, Codable, Equatable, Hashable {
    case coldMemory = "cold_memory"
    case topicSegment = "topic_segment"
    case historyMessage = "history_message"
    case quotePair = "quote_pair"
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
    public let messages: [MessageDTO]
    public let hasMoreBefore: Bool
    public let hasMoreAfter: Bool

    enum CodingKeys: String, CodingKey {
        case messages
        case hasMoreBefore = "has_more_before"
        case hasMoreAfter = "has_more_after"
    }

    public init(messages: [MessageDTO], hasMoreBefore: Bool = false, hasMoreAfter: Bool = false) {
        self.messages = messages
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
    public let hits: [MessageSearchHitDTO]

    public init(query: String, hits: [MessageSearchHitDTO]) {
        self.query = query
        self.hits = hits
    }
}

// MARK: - Run SSE Payloads (`shared/protocol/sse.go`)

public enum SSEEventType: String, Sendable, Codable, Equatable, Hashable {
    case recallMeta = "recall_meta"
    case status
    case delta
    case messageBubble = "message_bubble"
    case memoryEvent = "memory_event"
    case usage
    case done
    case stopped
    case error
    case toolStart = "tool_start"
    case toolProgress = "tool_progress"
    case toolEnd = "tool_end"
    case approvalRequired = "approval_required"
    case uiBlockAdded = "ui_block_added"
    case todoUpdated = "todo_updated"
    case questionRequired = "question_required"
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
    public let items: [TodoItemDTO]

    enum CodingKeys: String, CodingKey {
        case messageID = "message_id"
        case items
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

public enum SyncEntityType: String, Sendable, Codable, Equatable, Hashable {
    case bot
    case botSection = "bot_section"
    case message
    case memory
    case blocklist
    case userState = "user_state"
    case connection
    case approval
    case question
    case schedule
}

public enum SyncOp: String, Sendable, Codable, Equatable, Hashable {
    case upsert
    case delete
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
    public let bots: [BotDTO]
    public let botSections: [BotSectionDTO]
    public let models: [ClientModelSummaryDTO]
    public let globalMemories: [MemoryDTO]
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
}

public struct SyncChangesResponse: Sendable, Codable, Equatable {
    public let events: [SyncEventDTO]
    public let latestSeq: Int64
    public let hasMore: Bool
    public let resetNeeded: Bool?

    enum CodingKeys: String, CodingKey {
        case events
        case latestSeq = "latest_seq"
        case hasMore = "has_more"
        case resetNeeded = "reset_needed"
    }

    public init(events: [SyncEventDTO], latestSeq: Int64, hasMore: Bool, resetNeeded: Bool? = nil) {
        self.events = events
        self.latestSeq = latestSeq
        self.hasMore = hasMore
        self.resetNeeded = resetNeeded
    }
}

public enum UserEventType: String, Sendable, Codable, Equatable, Hashable {
    case botUpdated = "bot_updated"
    case botSectionUpdated = "bot_section_updated"
    case runStarted = "run_started"
    case runFinished = "run_finished"
    case messageCreated = "message_created"
    case memoryChanged = "memory_changed"
    case userUpdated = "user_updated"
    case accountRevoked = "account_revoked"
    case connectionUpdated = "connection_updated"
    case approvalUpdated = "approval_updated"
    case approvalProgress = "approval_progress"
    case questionUpdated = "question_updated"
    case scheduleUpdated = "schedule_updated"
    case scheduleTriggered = "schedule_triggered"
    case desktopDevicesChanged = "desktop_devices_changed"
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

public enum RunFinishedReason: String, Sendable, Codable, Equatable, Hashable {
    case completed
    case stopped
    case failed
    case reset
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
    public let devices: [ClientDeviceDTO]

    public init(devices: [ClientDeviceDTO]) {
        self.devices = devices
    }
}
