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

public enum AttachmentKind: FairyWireEnum {
    case image
    case document
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "image": self = .image
        case "document": self = .document
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .image: return "image"
        case .document: return "document"
        case .unknown(let value): return value
        }
    }
}

public enum AttachmentStatus: FairyWireEnum {
    case pending
    case attached
    case deleting
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "pending": self = .pending
        case "attached": self = .attached
        case "deleting": self = .deleting
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .pending: return "pending"
        case .attached: return "attached"
        case .deleting: return "deleting"
        case .unknown(let value): return value
        }
    }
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

public enum ToolApprovalStatus: FairyWireEnum {
    case pending
    case executing
    case succeeded
    case failed
    case canceled
    case expired
    case stopped
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "pending": self = .pending
        case "executing": self = .executing
        case "succeeded": self = .succeeded
        case "failed": self = .failed
        case "canceled": self = .canceled
        case "expired": self = .expired
        case "stopped": self = .stopped
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .pending: return "pending"
        case .executing: return "executing"
        case .succeeded: return "succeeded"
        case .failed: return "failed"
        case .canceled: return "canceled"
        case .expired: return "expired"
        case .stopped: return "stopped"
        case .unknown(let value): return value
        }
    }

    public var isTerminal: Bool {
        switch self {
        case .succeeded, .failed, .canceled, .expired, .stopped, .unknown:
            return true
        case .pending, .executing:
            return false
        }
    }
}

public enum ToolApprovalRiskLevel: FairyWireEnum {
    case write
    case destructive
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "write": self = .write
        case "destructive": self = .destructive
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .write: return "write"
        case .destructive: return "destructive"
        case .unknown(let value): return value
        }
    }
}

public enum ToolApprovalSource: FairyWireEnum {
    case chat
    case scheduled
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "chat": self = .chat
        case "scheduled": self = .scheduled
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .chat: return "chat"
        case .scheduled: return "scheduled"
        case .unknown(let value): return value
        }
    }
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
    public let connectorIconURL: String?
    public let toolCallID: String
    public let toolName: String
    public let humanTitle: String
    @NullSafeArray public var humanFields: [ToolApprovalFieldDTO]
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
        case connectorIconURL = "connector_icon_url"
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
        connectorIconURL: String? = nil,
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
        self.connectorIconURL = connectorIconURL
        self.toolCallID = toolCallID
        self.toolName = toolName
        self.humanTitle = humanTitle
        self._humanFields = NullSafeArray(wrappedValue: humanFields)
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

    /// Resolves connector icon URL from top-level `connector_icon_url` first, then `ui_meta["connector_icon_url"]`.
    public var resolvedConnectorIconURL: String? {
        if let direct = connectorIconURL?.trimmingCharacters(in: .whitespacesAndNewlines), !direct.isEmpty {
            return direct
        }
        if let meta = uiMeta?["connector_icon_url"]?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines),
           !meta.isEmpty {
            return meta
        }
        return nil
    }

    /// Whether this approval was triggered after ingesting untrusted web/browser content (`ui_meta.tainted_by_web`).
    public var isTaintedByWeb: Bool {
        guard let value = uiMeta?["tainted_by_web"] else { return false }
        switch value {
        case .bool(let flag):
            return flag
        case .string(let raw):
            let normalized = raw.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            return normalized == "true" || normalized == "1" || normalized == "yes"
        case .int(let num):
            return num != 0
        case .double(let num):
            return num != 0
        default:
            return false
        }
    }

    /// Deduplicated untrusted web origins associated with a web-tainted approval (`ui_meta.tainted_origins`).
    public var taintedOrigins: [String] {
        guard let value = uiMeta?["tainted_origins"] else { return [] }
        var seen: Set<String> = []
        var out: [String] = []
        func appendIfValid(_ raw: String?) {
            guard let trimmed = raw?.trimmingCharacters(in: .whitespacesAndNewlines),
                  !trimmed.isEmpty,
                  seen.insert(trimmed).inserted else {
                return
            }
            out.append(trimmed)
        }
        switch value {
        case .array(let items):
            for item in items {
                appendIfValid(item.stringValue)
            }
        case .string(let single):
            appendIfValid(single)
        default:
            break
        }
        return out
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
    @NullSafeArray public var approvals: [ToolApprovalDTO]

    public init(approvals: [ToolApprovalDTO] = []) {
        self._approvals = NullSafeArray(wrappedValue: approvals)
    }
}

// MARK: - Questions (`shared/protocol/client_tools.go`)

public enum ToolQuestionStatus: FairyWireEnum {
    case pending
    case answered
    case answeredByMessage
    case canceled
    case expired
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "pending": self = .pending
        case "answered": self = .answered
        case "answered_by_message": self = .answeredByMessage
        case "canceled": self = .canceled
        case "expired": self = .expired
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .pending: return "pending"
        case .answered: return "answered"
        case .answeredByMessage: return "answered_by_message"
        case .canceled: return "canceled"
        case .expired: return "expired"
        case .unknown(let value): return value
        }
    }

    public var isTerminal: Bool {
        switch self {
        case .answered, .answeredByMessage, .canceled, .expired:
            return true
        case .pending, .unknown:
            return false
        }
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
    @NullSafeArray public var options: [ToolQuestionOptionDTO]

    enum CodingKeys: String, CodingKey {
        case id
        case prompt
        case multiSelect = "multi_select"
        case options
    }

    public init(id: String, prompt: String, multiSelect: Bool? = nil, options: [ToolQuestionOptionDTO] = []) {
        self.id = id
        self.prompt = prompt
        self.multiSelect = multiSelect
        self._options = NullSafeArray(wrappedValue: options)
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
    @NullSafeArray public var questions: [ToolQuestionItemDTO]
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
        self._questions = NullSafeArray(wrappedValue: questions)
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
    @NullSafeArray public var answers: [ToolQuestionAnswerDTO]
    public let clientInstanceID: String?

    enum CodingKeys: String, CodingKey {
        case answers
        case clientInstanceID = "client_instance_id"
    }

    public init(answers: [ToolQuestionAnswerDTO] = [], clientInstanceID: String? = nil) {
        self._answers = NullSafeArray(wrappedValue: answers)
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

public enum TodoItemStatus: FairyWireEnum {
    case pending
    case inProgress
    case completed
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "pending": self = .pending
        case "in_progress": self = .inProgress
        case "completed": self = .completed
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .pending: return "pending"
        case .inProgress: return "in_progress"
        case .completed: return "completed"
        case .unknown(let value): return value
        }
    }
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
    @NullSafeArray public var items: [TodoItemDTO]

    public init(items: [TodoItemDTO] = []) {
        self._items = NullSafeArray(wrappedValue: items)
    }

    public var completedCount: Int {
        items.filter { $0.status == .completed }.count
    }
}

// MARK: - Charts & Widgets (`shared/protocol/client_tools.go`)

public enum UIBlockType: FairyWireEnum {
    case chart
    case widget
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "chart": self = .chart
        case "widget": self = .widget
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .chart: return "chart"
        case .widget: return "widget"
        case .unknown(let value): return value
        }
    }
}

public enum UIChartType: FairyWireEnum {
    case bar
    case line
    case pie
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "bar": self = .bar
        case "line": self = .line
        case "pie": self = .pie
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .bar: return "bar"
        case .line: return "line"
        case .pie: return "pie"
        case .unknown(let value): return value
        }
    }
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
    @NullSafeArray public var values: [Double]
    public let semanticTone: String?

    enum CodingKeys: String, CodingKey {
        case name
        case values
        case semanticTone = "semantic_tone"
    }

    public init(name: String, values: [Double] = [], semanticTone: String? = nil) {
        self.name = name
        self._values = NullSafeArray(wrappedValue: values)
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
    @NullSafeArray public var labels: [String]
    @NullSafeArray public var series: [UIChartSeriesDTO]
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
        labels: [String] = [],
        series: [UIChartSeriesDTO] = [],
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
        self._labels = NullSafeArray(wrappedValue: labels)
        self._series = NullSafeArray(wrappedValue: series)
        self.donut = donut
        self.centerLabel = centerLabel
        self.centerValue = centerValue
        self.showArea = showArea
        self.stacked = stacked
    }
}

public typealias UIChartSpecDTO = ChartSpecDTO

public enum UIWidgetType: FairyWireEnum {
    case metrics
    case comparison
    case summaryCard
    case checklist
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "metrics": self = .metrics
        case "comparison": self = .comparison
        case "summary_card": self = .summaryCard
        case "checklist": self = .checklist
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .metrics: return "metrics"
        case .comparison: return "comparison"
        case .summaryCard: return "summary_card"
        case .checklist: return "checklist"
        case .unknown(let value): return value
        }
    }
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
    @NullSafeArray public var values: [String]
    public let recommended: Bool?
    public let badge: String?

    public init(name: String, values: [String] = [], recommended: Bool? = nil, badge: String? = nil) {
        self.name = name
        self._values = NullSafeArray(wrappedValue: values)
        self.recommended = recommended
        self.badge = badge
    }
}

public struct UIComparisonDataDTO: Sendable, Codable, Equatable {
    @NullSafeArray public var dimensions: [String]
    @NullSafeArray public var options: [UIComparisonOptionDTO]

    public init(dimensions: [String] = [], options: [UIComparisonOptionDTO] = []) {
        self._dimensions = NullSafeArray(wrappedValue: dimensions)
        self._options = NullSafeArray(wrappedValue: options)
    }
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
    @NullSafeArray public var bullets: [String]
    public let actions: [UISummaryActionDTO]?

    enum CodingKeys: String, CodingKey {
        case iconID = "icon_id"
        case title
        case subtitle
        case tags
        case bullets
        case actions
    }

    public init(
        iconID: String,
        title: String,
        subtitle: String? = nil,
        tags: [String]? = nil,
        bullets: [String] = [],
        actions: [UISummaryActionDTO]? = nil
    ) {
        self.iconID = iconID
        self.title = title
        self.subtitle = subtitle
        self.tags = tags
        self._bullets = NullSafeArray(wrappedValue: bullets)
        self.actions = actions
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
    @NullSafeArray public var items: [UIChecklistItemDTO]
    public let allowSyncBack: Bool?

    enum CodingKeys: String, CodingKey {
        case title
        case items
        case allowSyncBack = "allow_sync_back"
    }

    public init(title: String, items: [UIChecklistItemDTO] = [], allowSyncBack: Bool? = nil) {
        self.title = title
        self._items = NullSafeArray(wrappedValue: items)
        self.allowSyncBack = allowSyncBack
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
