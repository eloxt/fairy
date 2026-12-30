import Foundation

// MARK: - Attachments (`shared/protocol/attachment.go`)

public enum AttachmentPolicy {
    public static let maxImageBytes: Int64 = 10 * 1024 * 1024
    public static let maxDocumentBytes: Int64 = 20 * 1024 * 1024
    public static let maxAttachmentsPerMessage = 5
    public static let maxImageDimension = 8192
    public static let maxImagePixels: Int64 = 32 * 1024 * 1024
    public static let maxThumbnailEdge = 360

    public static func isWithinImageDimensions(width: Int, height: Int) -> Bool {
        width > 0 && height > 0
            && width <= maxImageDimension
            && height <= maxImageDimension
            && Int64(width) * Int64(height) <= maxImagePixels
    }
}

public enum AttachmentKind: String, Sendable, Codable, Equatable, Hashable {
    case image
    case document
}

public enum AttachmentStatus: String, Sendable, Codable, Equatable, Hashable {
    case pending
    case attached
    case deleting
}

public struct AttachmentDTO: Sendable, Codable, Equatable, Identifiable {
    public let id: String
    public let botID: String
    public let messageID: String?
    public let kind: AttachmentKind
    public let filename: String
    public let mimeType: String
    public let sizeBytes: Int64
    public let width: Int?
    public let height: Int?
    public let pageCount: Int?
    public let thumbnailURL: String?
    public let contentURL: String
    public let etag: String?
    public let summaryPlaceholder: String?
    public let extractedTruncated: Bool
    public let isScannedPDF: Bool
    public let parseWarning: String?
    public let status: AttachmentStatus
    public let createdAt: Date

    enum CodingKeys: String, CodingKey {
        case id
        case botID = "bot_id"
        case messageID = "message_id"
        case kind
        case filename
        case mimeType = "mime_type"
        case sizeBytes = "size_bytes"
        case width
        case height
        case pageCount = "page_count"
        case thumbnailURL = "thumbnail_url"
        case contentURL = "content_url"
        case etag
        case summaryPlaceholder = "summary_placeholder"
        case extractedTruncated = "extracted_truncated"
        case isScannedPDF = "is_scanned_pdf"
        case parseWarning = "parse_warning"
        case status
        case createdAt = "created_at"
    }

    public init(
        id: String,
        botID: String,
        messageID: String? = nil,
        kind: AttachmentKind,
        filename: String,
        mimeType: String,
        sizeBytes: Int64,
        width: Int? = nil,
        height: Int? = nil,
        pageCount: Int? = nil,
        thumbnailURL: String? = nil,
        contentURL: String,
        etag: String? = nil,
        summaryPlaceholder: String? = nil,
        extractedTruncated: Bool = false,
        isScannedPDF: Bool = false,
        parseWarning: String? = nil,
        status: AttachmentStatus = .attached,
        createdAt: Date = Date()
    ) {
        self.id = id
        self.botID = botID
        self.messageID = messageID
        self.kind = kind
        self.filename = filename
        self.mimeType = mimeType
        self.sizeBytes = sizeBytes
        self.width = width
        self.height = height
        self.pageCount = pageCount
        self.thumbnailURL = thumbnailURL
        self.contentURL = contentURL
        self.etag = etag
        self.summaryPlaceholder = summaryPlaceholder
        self.extractedTruncated = extractedTruncated
        self.isScannedPDF = isScannedPDF
        self.parseWarning = parseWarning
        self.status = status
        self.createdAt = createdAt
    }
}

// MARK: - Tool Approvals (`shared/protocol/connector.go`)

public enum ToolApprovalStatus: String, Sendable, Codable, Equatable, Hashable {
    case pending
    case executing
    case succeeded
    case failed
    case canceled
    case expired
    case stopped

    public var isTerminal: Bool {
        switch self {
        case .succeeded, .failed, .canceled, .expired, .stopped:
            return true
        case .pending, .executing:
            return false
        }
    }
}

public enum ToolApprovalRiskLevel: String, Sendable, Codable, Equatable, Hashable {
    case write
    case destructive
}

public enum ToolApprovalSource: String, Sendable, Codable, Equatable, Hashable {
    case chat
    case scheduled
}

public struct ToolApprovalFieldDTO: Sendable, Codable, Equatable {
    public let label: String
    public let value: String
    public let expandable: Bool?

    public init(label: String, value: String, expandable: Bool? = nil) {
        self.label = label
        self.value = value
        self.expandable = expandable
    }
}

public struct ToolApprovalDTO: Sendable, Codable, Equatable, Identifiable {
    public let id: String
    public let operationID: String
    public let botID: String
    public let messageID: String
    public let runID: String?
    public let source: ToolApprovalSource
    public let sourceKey: String
    public let serviceLabel: String
    public let icon: String?
    public let color: String?
    public let toolCallID: String
    public let toolName: String
    public let humanTitle: String
    public let humanFields: [ToolApprovalFieldDTO]
    public let riskLevel: ToolApprovalRiskLevel
    public let allowRememberForTurn: Bool?
    public let status: ToolApprovalStatus
    public let resultSummary: String?
    public let errorMessage: String?
    public let decidedVia: String?
    public let decidedByMessageID: String?
    public let cancelReason: String?
    public let executionTarget: String?
    public let clientInstanceID: String?
    public let targetDeviceName: String?
    public let diffPreview: String?
    public let revealPath: String?
    public let uiMeta: [String: JSONValue]?
    public let decidedAt: Date?
    public let expiresAt: Date
    public let createdAt: Date
    public let updatedAt: Date

    enum CodingKeys: String, CodingKey {
        case id
        case operationID = "operation_id"
        case botID = "bot_id"
        case messageID = "message_id"
        case runID = "run_id"
        case source
        case sourceKey = "source_key"
        case serviceLabel = "service_label"
        case icon
        case color
        case toolCallID = "tool_call_id"
        case toolName = "tool_name"
        case humanTitle = "human_title"
        case humanFields = "human_fields"
        case riskLevel = "risk_level"
        case allowRememberForTurn = "allow_remember_for_turn"
        case status
        case resultSummary = "result_summary"
        case errorMessage = "error_message"
        case decidedVia = "decided_via"
        case decidedByMessageID = "decided_by_message_id"
        case cancelReason = "cancel_reason"
        case executionTarget = "execution_target"
        case clientInstanceID = "client_instance_id"
        case targetDeviceName = "target_device_name"
        case diffPreview = "diff_preview"
        case revealPath = "reveal_path"
        case uiMeta = "ui_meta"
        case decidedAt = "decided_at"
        case expiresAt = "expires_at"
        case createdAt = "created_at"
        case updatedAt = "updated_at"
    }

    public init(
        id: String,
        operationID: String = "",
        botID: String,
        messageID: String,
        runID: String? = nil,
        source: ToolApprovalSource = .chat,
        sourceKey: String = "client_tools",
        serviceLabel: String = "Desktop",
        icon: String? = nil,
        color: String? = nil,
        toolCallID: String = "",
        toolName: String,
        humanTitle: String,
        humanFields: [ToolApprovalFieldDTO] = [],
        riskLevel: ToolApprovalRiskLevel = .write,
        allowRememberForTurn: Bool? = nil,
        status: ToolApprovalStatus,
        resultSummary: String? = nil,
        errorMessage: String? = nil,
        decidedVia: String? = nil,
        decidedByMessageID: String? = nil,
        cancelReason: String? = nil,
        executionTarget: String? = nil,
        clientInstanceID: String? = nil,
        targetDeviceName: String? = nil,
        diffPreview: String? = nil,
        revealPath: String? = nil,
        uiMeta: [String: JSONValue]? = nil,
        decidedAt: Date? = nil,
        expiresAt: Date = Date().addingTimeInterval(300),
        createdAt: Date = Date(),
        updatedAt: Date = Date()
    ) {
        self.id = id
        self.operationID = operationID
        self.botID = botID
        self.messageID = messageID
        self.runID = runID
        self.source = source
        self.sourceKey = sourceKey
        self.serviceLabel = serviceLabel
        self.icon = icon
        self.color = color
        self.toolCallID = toolCallID
        self.toolName = toolName
        self.humanTitle = humanTitle
        self.humanFields = humanFields
        self.riskLevel = riskLevel
        self.allowRememberForTurn = allowRememberForTurn
        self.status = status
        self.resultSummary = resultSummary
        self.errorMessage = errorMessage
        self.decidedVia = decidedVia
        self.decidedByMessageID = decidedByMessageID
        self.cancelReason = cancelReason
        self.executionTarget = executionTarget
        self.clientInstanceID = clientInstanceID
        self.targetDeviceName = targetDeviceName
        self.diffPreview = diffPreview
        self.revealPath = revealPath
        self.uiMeta = uiMeta
        self.decidedAt = decidedAt
        self.expiresAt = expiresAt
        self.createdAt = createdAt
        self.updatedAt = updatedAt
    }
}

public struct ApproveToolApprovalRequest: Sendable, Codable, Equatable {
    public let rememberForTurnScope: String?
    public let rememberForTurn: Bool?

    enum CodingKeys: String, CodingKey {
        case rememberForTurnScope = "remember_for_turn_scope"
        case rememberForTurn = "remember_for_turn"
    }

    public init(rememberForTurnScope: String? = nil, rememberForTurn: Bool? = nil) {
        self.rememberForTurnScope = rememberForTurnScope
        self.rememberForTurn = rememberForTurn
    }
}

public struct ApprovalDecisionResponse: Sendable, Codable, Equatable {
    public let approval: ToolApprovalDTO
    public let runID: String?

    enum CodingKeys: String, CodingKey {
        case approval
        case runID = "run_id"
    }

    public init(approval: ToolApprovalDTO, runID: String? = nil) {
        self.approval = approval
        self.runID = runID
    }
}

public struct ListBotApprovalsResponse: Sendable, Codable, Equatable {
    public let approvals: [ToolApprovalDTO]

    public init(approvals: [ToolApprovalDTO]) {
        self.approvals = approvals
    }
}

// MARK: - Questions (`shared/protocol/client_tools.go`)

public enum ToolQuestionStatus: String, Sendable, Codable, Equatable, Hashable {
    case pending
    case answered
    case answeredByMessage = "answered_by_message"
    case canceled
    case expired

    public var isTerminal: Bool {
        self != .pending
    }
}

public struct ToolQuestionOptionDTO: Sendable, Codable, Equatable, Identifiable {
    public let id: String
    public let label: String
    public let description: String?
    public let recommended: Bool?

    public init(id: String, label: String, description: String? = nil, recommended: Bool? = nil) {
        self.id = id
        self.label = label
        self.description = description
        self.recommended = recommended
    }
}

public struct ToolQuestionItemDTO: Sendable, Codable, Equatable, Identifiable {
    public let id: String
    public let prompt: String
    public let multiSelect: Bool?
    public let options: [ToolQuestionOptionDTO]

    enum CodingKeys: String, CodingKey {
        case id
        case prompt
        case multiSelect = "multi_select"
        case options
    }

    public init(id: String, prompt: String, multiSelect: Bool? = nil, options: [ToolQuestionOptionDTO]) {
        self.id = id
        self.prompt = prompt
        self.multiSelect = multiSelect
        self.options = options
    }
}

public struct ToolQuestionAnswerDTO: Sendable, Codable, Equatable {
    public let questionID: String
    public let selectedOptionIDs: [String]?
    public let otherText: String?

    enum CodingKeys: String, CodingKey {
        case questionID = "question_id"
        case selectedOptionIDs = "selected_option_ids"
        case otherText = "other_text"
    }

    public init(questionID: String, selectedOptionIDs: [String]? = nil, otherText: String? = nil) {
        self.questionID = questionID
        self.selectedOptionIDs = selectedOptionIDs
        self.otherText = otherText
    }
}

public struct QuestionDTO: Sendable, Codable, Equatable, Identifiable {
    public let id: String
    public let botID: String
    public let messageID: String
    public let runID: String?
    public let toolCallID: String
    public let questions: [ToolQuestionItemDTO]
    public let answers: [ToolQuestionAnswerDTO]?
    public let status: ToolQuestionStatus
    public let answeredByMessageID: String?
    public let answeredAt: Date?
    public let expiresAt: Date
    public let createdAt: Date
    public let updatedAt: Date

    enum CodingKeys: String, CodingKey {
        case id
        case botID = "bot_id"
        case messageID = "message_id"
        case runID = "run_id"
        case toolCallID = "tool_call_id"
        case questions
        case answers
        case status
        case answeredByMessageID = "answered_by_message_id"
        case answeredAt = "answered_at"
        case expiresAt = "expires_at"
        case createdAt = "created_at"
        case updatedAt = "updated_at"
    }

    public init(
        id: String,
        botID: String,
        messageID: String,
        runID: String? = nil,
        toolCallID: String = "",
        questions: [ToolQuestionItemDTO] = [],
        answers: [ToolQuestionAnswerDTO]? = nil,
        status: ToolQuestionStatus,
        answeredByMessageID: String? = nil,
        answeredAt: Date? = nil,
        expiresAt: Date = Date().addingTimeInterval(300),
        createdAt: Date = Date(),
        updatedAt: Date = Date()
    ) {
        self.id = id
        self.botID = botID
        self.messageID = messageID
        self.runID = runID
        self.toolCallID = toolCallID
        self.questions = questions
        self.answers = answers
        self.status = status
        self.answeredByMessageID = answeredByMessageID
        self.answeredAt = answeredAt
        self.expiresAt = expiresAt
        self.createdAt = createdAt
        self.updatedAt = updatedAt
    }
}

public typealias ToolQuestionDTO = QuestionDTO

public struct AnswerToolQuestionRequest: Sendable, Codable, Equatable {
    public let answers: [ToolQuestionAnswerDTO]
    public let clientInstanceID: String?

    enum CodingKeys: String, CodingKey {
        case answers
        case clientInstanceID = "client_instance_id"
    }

    public init(answers: [ToolQuestionAnswerDTO], clientInstanceID: String? = nil) {
        self.answers = answers
        self.clientInstanceID = clientInstanceID
    }
}

public struct QuestionDecisionResponse: Sendable, Codable, Equatable {
    public let question: QuestionDTO
    public let runID: String?

    enum CodingKeys: String, CodingKey {
        case question
        case runID = "run_id"
    }
}

// MARK: - Todos (`shared/protocol/client_tools.go`)

public enum TodoItemStatus: String, Sendable, Codable, Equatable, Hashable {
    case pending
    case inProgress = "in_progress"
    case completed
}

public struct TodoItemDTO: Sendable, Codable, Equatable, Identifiable {
    public let id: String
    public let title: String
    public let status: TodoItemStatus
    public let activeForm: String?

    enum CodingKeys: String, CodingKey {
        case id
        case title
        case status
        case activeForm = "active_form"
    }

    public init(id: String, title: String, status: TodoItemStatus, activeForm: String? = nil) {
        self.id = id
        self.title = title
        self.status = status
        self.activeForm = activeForm
    }
}

public struct TodoListDTO: Sendable, Codable, Equatable {
    public let items: [TodoItemDTO]

    public init(items: [TodoItemDTO]) {
        self.items = items
    }

    public var completedCount: Int {
        items.filter { $0.status == .completed }.count
    }
}

// MARK: - Charts & Widgets (`shared/protocol/client_tools.go`)

public enum UIBlockType: String, Sendable, Codable, Equatable, Hashable {
    case chart
    case widget
}

public enum UIChartType: String, Sendable, Codable, Equatable, Hashable {
    case bar
    case line
    case pie
}

/// Aligns 1:1 with `ValidChartSemanticTones` in `shared/protocol/client_tools.go`.
public enum ChartSemanticTone: String, CaseIterable, Sendable, Codable, Equatable, Hashable {
    case emerald
    case cobalt
    case amber
    case violet
    case cyan
    case rose

    public static func normalize(_ raw: String?) -> ChartSemanticTone? {
        guard let raw else { return nil }
        return ChartSemanticTone(rawValue: raw.lowercased().trimmingCharacters(in: .whitespacesAndNewlines))
    }
}

public struct UIChartSeriesDTO: Sendable, Codable, Equatable {
    public let name: String
    public let values: [Double]
    public let semanticTone: String?

    enum CodingKeys: String, CodingKey {
        case name
        case values
        case semanticTone = "semantic_tone"
    }

    public init(name: String, values: [Double], semanticTone: String? = nil) {
        self.name = name
        self.values = values
        self.semanticTone = semanticTone
    }

    public var resolvedTone: ChartSemanticTone? {
        ChartSemanticTone.normalize(semanticTone)
    }
}

public struct ChartSpecDTO: Sendable, Codable, Equatable {
    public let chartType: UIChartType
    public let title: String
    public let subtitle: String?
    public let unit: String?
    public let labels: [String]
    public let series: [UIChartSeriesDTO]
    public let donut: Bool?
    public let centerLabel: String?
    public let centerValue: String?
    public let showArea: Bool?
    public let stacked: Bool?

    enum CodingKeys: String, CodingKey {
        case chartType = "chart_type"
        case title
        case subtitle
        case unit
        case labels
        case series
        case donut
        case centerLabel = "center_label"
        case centerValue = "center_value"
        case showArea = "show_area"
        case stacked
    }

    public init(
        chartType: UIChartType,
        title: String,
        subtitle: String? = nil,
        unit: String? = nil,
        labels: [String],
        series: [UIChartSeriesDTO],
        donut: Bool? = nil,
        centerLabel: String? = nil,
        centerValue: String? = nil,
        showArea: Bool? = nil,
        stacked: Bool? = nil
    ) {
        self.chartType = chartType
        self.title = title
        self.subtitle = subtitle
        self.unit = unit
        self.labels = labels
        self.series = series
        self.donut = donut
        self.centerLabel = centerLabel
        self.centerValue = centerValue
        self.showArea = showArea
        self.stacked = stacked
    }
}

public typealias UIChartSpecDTO = ChartSpecDTO

public enum UIWidgetType: String, Sendable, Codable, Equatable, Hashable {
    case metrics
    case comparison
    case summaryCard = "summary_card"
    case checklist
}

public struct UIMetricItemDTO: Sendable, Codable, Equatable {
    public let label: String
    public let value: String
    public let delta: String?
    public let trend: String?
    public let hint: String?
}

public struct UIComparisonOptionDTO: Sendable, Codable, Equatable {
    public let name: String
    public let values: [String]
    public let recommended: Bool?
    public let badge: String?
}

public struct UIComparisonDataDTO: Sendable, Codable, Equatable {
    public let dimensions: [String]
    public let options: [UIComparisonOptionDTO]
}

public struct UISummaryActionDTO: Sendable, Codable, Equatable {
    public let type: String
    public let label: String
    public let payload: String
}

public struct UISummaryCardDataDTO: Sendable, Codable, Equatable {
    public let iconID: String
    public let title: String
    public let subtitle: String?
    public let tags: [String]?
    public let bullets: [String]
    public let actions: [UISummaryActionDTO]?

    enum CodingKeys: String, CodingKey {
        case iconID = "icon_id"
        case title
        case subtitle
        case tags
        case bullets
        case actions
    }
}

public struct UIChecklistItemDTO: Sendable, Codable, Equatable, Identifiable {
    public let id: String
    public let text: String
    public let checked: Bool?
    public let note: String?
}

public struct UIChecklistDataDTO: Sendable, Codable, Equatable {
    public let title: String
    public let items: [UIChecklistItemDTO]
    public let allowSyncBack: Bool?

    enum CodingKeys: String, CodingKey {
        case title
        case items
        case allowSyncBack = "allow_sync_back"
    }
}

public struct WidgetSpecDTO: Sendable, Codable, Equatable {
    public let widgetType: UIWidgetType
    public let title: String?
    public let metrics: [UIMetricItemDTO]?
    public let comparison: UIComparisonDataDTO?
    public let summaryCard: UISummaryCardDataDTO?
    public let checklist: UIChecklistDataDTO?

    enum CodingKeys: String, CodingKey {
        case widgetType = "widget_type"
        case title
        case metrics
        case comparison
        case summaryCard = "summary_card"
        case checklist
    }
}

public typealias UIWidgetSpecDTO = WidgetSpecDTO

public struct UIBlockDTO: Sendable, Codable, Equatable, Identifiable {
    public let blockID: String
    public let type: UIBlockType
    public let title: String?
    public let chart: ChartSpecDTO?
    public let widget: WidgetSpecDTO?
    public let createdAt: Date?

    public var id: String { blockID }

    enum CodingKeys: String, CodingKey {
        case blockID = "block_id"
        case type
        case title
        case chart
        case widget
        case createdAt = "created_at"
    }
}
