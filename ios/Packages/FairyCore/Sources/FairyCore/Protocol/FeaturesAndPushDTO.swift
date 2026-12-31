import Foundation

// MARK: - Memory (`shared/protocol/memory.go`)

public enum MemoryScope: FairyWireEnum {
    case global
    case bot
    case all
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "global": self = .global
        case "bot": self = .bot
        case "all": self = .all
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .global: return "global"
        case .bot: return "bot"
        case .all: return "all"
        case .unknown(let value): return value
        }
    }
}

public enum MemoryTier: FairyWireEnum {
    case hot
    case cold
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "hot": self = .hot
        case "cold": self = .cold
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .hot: return "hot"
        case .cold: return "cold"
        case .unknown(let value): return value
        }
    }
}

public enum MemoryStatus: FairyWireEnum {
    case active
    case expired
    case superseded
    case deleted
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "active": self = .active
        case "expired": self = .expired
        case "superseded": self = .superseded
        case "deleted": self = .deleted
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .active: return "active"
        case .expired: return "expired"
        case .superseded: return "superseded"
        case .deleted: return "deleted"
        case .unknown(let value): return value
        }
    }
}

public enum MemorySource: FairyWireEnum {
    case explicit
    case auto
    case manual
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "explicit": self = .explicit
        case "auto": self = .auto
        case "manual": self = .manual
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .explicit: return "explicit"
        case .auto: return "auto"
        case .manual: return "manual"
        case .unknown(let value): return value
        }
    }
}

public enum MemoryRevisionAction: FairyWireEnum {
    case create
    case update
    case delete
    case archive
    case restore
    case forget
    case revert
    case sleepArchive
    case sleepMerge
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "create": self = .create
        case "update": self = .update
        case "delete": self = .delete
        case "archive": self = .archive
        case "restore": self = .restore
        case "forget": self = .forget
        case "revert": self = .revert
        case "sleep_archive": self = .sleepArchive
        case "sleep_merge": self = .sleepMerge
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .create: return "create"
        case .update: return "update"
        case .delete: return "delete"
        case .archive: return "archive"
        case .restore: return "restore"
        case .forget: return "forget"
        case .revert: return "revert"
        case .sleepArchive: return "sleep_archive"
        case .sleepMerge: return "sleep_merge"
        case .unknown(let value): return value
        }
    }
}

public enum MemoryRevisionActor: FairyWireEnum {
    case user
    case assistantTool
    case asyncWorker
    case sleepConsolidator
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "user": self = .user
        case "assistant_tool": self = .assistantTool
        case "async_worker": self = .asyncWorker
        case "sleep_consolidator": self = .sleepConsolidator
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .user: return "user"
        case .assistantTool: return "assistant_tool"
        case .asyncWorker: return "async_worker"
        case .sleepConsolidator: return "sleep_consolidator"
        case .unknown(let value): return value
        }
    }
}

public struct MemoryDTO: Sendable, Codable, Equatable, Identifiable {
    public let id: String
    public let userID: String
    public let botID: String?
    public let scope: MemoryScope
    public let tier: MemoryTier
    public let status: MemoryStatus
    public let content: String
    public let source: MemorySource
    public let sourceMessageID: String?
    public let sourceQuote: String?
    public let isPinned: Bool
    public let expiresAt: Date?
    public let version: Int
    public let contentHash: String
    public let tokenEstimate: Int
    public let createdAt: Date
    public let updatedAt: Date

    enum CodingKeys: String, CodingKey {
        case id
        case userID = "user_id"
        case botID = "bot_id"
        case scope
        case tier
        case status
        case content
        case source
        case sourceMessageID = "source_message_id"
        case sourceQuote = "source_quote"
        case isPinned = "is_pinned"
        case expiresAt = "expires_at"
        case version
        case contentHash = "content_hash"
        case tokenEstimate = "token_estimate"
        case createdAt = "created_at"
        case updatedAt = "updated_at"
    }
}

public struct MemoryBudgetDTO: Sendable, Codable, Equatable {
    public let usedTokens: Int
    public let maxTokens: Int
    public let softMaxTokens: Int
    public let usedCount: Int
    public let maxCount: Int
    public let softMaxCount: Int
    public let usageRatio: Double
    public let warning: Bool
    public let inSoftBuffer: Bool
    public let autoExtractPaused: Bool

    enum CodingKeys: String, CodingKey {
        case usedTokens = "used_tokens"
        case maxTokens = "max_tokens"
        case softMaxTokens = "soft_max_tokens"
        case usedCount = "used_count"
        case maxCount = "max_count"
        case softMaxCount = "soft_max_count"
        case usageRatio = "usage_ratio"
        case warning
        case inSoftBuffer = "in_soft_buffer"
        case autoExtractPaused = "auto_extract_paused"
    }
}

public struct ListMemoriesResponse: Sendable, Codable, Equatable {
    public let scope: MemoryScope
    public let botID: String?
    @NullSafeArray public var memories: [MemoryDTO]
    public let budget: MemoryBudgetDTO

    enum CodingKeys: String, CodingKey {
        case scope
        case botID = "bot_id"
        case memories
        case budget
    }

    public init(scope: MemoryScope, botID: String? = nil, memories: [MemoryDTO] = [], budget: MemoryBudgetDTO) {
        self.scope = scope
        self.botID = botID
        self._memories = NullSafeArray(wrappedValue: memories)
        self.budget = budget
    }
}

public struct CreateMemoryRequest: Sendable, Codable, Equatable {
    public let scope: MemoryScope
    public let botID: String?
    public let content: String
    public let isPinned: Bool?
    public let expiresAt: Date?

    enum CodingKeys: String, CodingKey {
        case scope
        case botID = "bot_id"
        case content
        case isPinned = "is_pinned"
        case expiresAt = "expires_at"
    }

    public init(scope: MemoryScope, botID: String? = nil, content: String, isPinned: Bool? = nil, expiresAt: Date? = nil) {
        self.scope = scope
        self.botID = botID
        self.content = content
        self.isPinned = isPinned
        self.expiresAt = expiresAt
    }
}

public struct MemoryRevisionDTO: Sendable, Codable, Equatable, Identifiable {
    public let id: String
    public let memoryID: String?
    public let userID: String
    public let botID: String?
    public let action: MemoryRevisionAction
    public let beforeSnapshot: JSONValue?
    public let afterSnapshot: JSONValue?
    public let blocklistIDs: [String]?
    public let actor: MemoryRevisionActor
    public let triggerMessageID: String?
    public let revertedByRevisionID: String?
    public let createdAt: Date

    enum CodingKeys: String, CodingKey {
        case id
        case memoryID = "memory_id"
        case userID = "user_id"
        case botID = "bot_id"
        case action
        case beforeSnapshot = "before_snapshot"
        case afterSnapshot = "after_snapshot"
        case blocklistIDs = "blocklist_ids"
        case actor
        case triggerMessageID = "trigger_message_id"
        case revertedByRevisionID = "reverted_by_revision_id"
        case createdAt = "created_at"
    }
}

public struct CreateMemoryResponse: Sendable, Codable, Equatable {
    public let memory: MemoryDTO
    public let revision: MemoryRevisionDTO
    public let redactedSecrets: Bool
    public let softLengthWarn: Bool

    enum CodingKeys: String, CodingKey {
        case memory
        case revision
        case redactedSecrets = "redacted_secrets"
        case softLengthWarn = "soft_length_warn"
    }
}

public struct UpdateMemoryRequest: Sendable, Codable, Equatable {
    public let content: String?
    public let isPinned: Bool?
    public let expiresAt: Date?
    public let clearExpiry: Bool?
    public let tier: MemoryTier?
    public let version: Int

    enum CodingKeys: String, CodingKey {
        case content
        case isPinned = "is_pinned"
        case expiresAt = "expires_at"
        case clearExpiry = "clear_expiry"
        case tier
        case version
    }

    public init(
        content: String? = nil,
        isPinned: Bool? = nil,
        expiresAt: Date? = nil,
        clearExpiry: Bool? = nil,
        tier: MemoryTier? = nil,
        version: Int
    ) {
        self.content = content
        self.isPinned = isPinned
        self.expiresAt = expiresAt
        self.clearExpiry = clearExpiry
        self.tier = tier
        self.version = version
    }
}

public struct DeleteMemoryResponse: Sendable, Codable, Equatable {
    public let deleted: Bool
    public let revision: MemoryRevisionDTO

    public init(deleted: Bool = true, revision: MemoryRevisionDTO) {
        self.deleted = deleted
        self.revision = revision
    }
}

public struct ListMemoryRevisionsResponse: Sendable, Codable, Equatable {
    @NullSafeArray public var revisions: [MemoryRevisionDTO]

    public init(revisions: [MemoryRevisionDTO] = []) {
        self._revisions = NullSafeArray(wrappedValue: revisions)
    }
}

public struct RevertMemoryRevisionResponse: Sendable, Codable, Equatable {
    public let revertRevision: MemoryRevisionDTO
    public let restoredMemoryIDs: [String]?
    public let deactivatedBlocklistIDs: [String]?

    enum CodingKeys: String, CodingKey {
        case revertRevision = "revert_revision"
        case restoredMemoryIDs = "restored_memory_ids"
        case deactivatedBlocklistIDs = "deactivated_blocklist_ids"
    }
}

public struct MemoryBlocklistDTO: Sendable, Codable, Equatable, Identifiable {
    public let id: String
    public let userID: String
    public let botID: String?
    public let scope: MemoryScope
    public let intentText: String
    @NullSafeArray public var normalizedKeywords: [String]
    public let sourceMessageID: String?
    public let isActive: Bool
    public let createdAt: Date
    public let updatedAt: Date

    enum CodingKeys: String, CodingKey {
        case id
        case userID = "user_id"
        case botID = "bot_id"
        case scope
        case intentText = "intent_text"
        case normalizedKeywords = "normalized_keywords"
        case sourceMessageID = "source_message_id"
        case isActive = "is_active"
        case createdAt = "created_at"
        case updatedAt = "updated_at"
    }

    public init(
        id: String,
        userID: String,
        botID: String? = nil,
        scope: MemoryScope,
        intentText: String,
        normalizedKeywords: [String] = [],
        sourceMessageID: String? = nil,
        isActive: Bool = true,
        createdAt: Date = Date(),
        updatedAt: Date = Date()
    ) {
        self.id = id
        self.userID = userID
        self.botID = botID
        self.scope = scope
        self.intentText = intentText
        self._normalizedKeywords = NullSafeArray(wrappedValue: normalizedKeywords)
        self.sourceMessageID = sourceMessageID
        self.isActive = isActive
        self.createdAt = createdAt
        self.updatedAt = updatedAt
    }
}

public struct ListMemoryBlocklistResponse: Sendable, Codable, Equatable {
    @NullSafeArray public var items: [MemoryBlocklistDTO]

    public init(items: [MemoryBlocklistDTO] = []) {
        self._items = NullSafeArray(wrappedValue: items)
    }
}

// MARK: - Schedules (`shared/protocol/schedule.go`)

public enum ScheduleKind: FairyWireEnum {
    case once
    case daily
    case weekdays
    case weekly
    case monthly
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "once": self = .once
        case "daily": self = .daily
        case "weekdays": self = .weekdays
        case "weekly": self = .weekly
        case "monthly": self = .monthly
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .once: return "once"
        case .daily: return "daily"
        case .weekdays: return "weekdays"
        case .weekly: return "weekly"
        case .monthly: return "monthly"
        case .unknown(let value): return value
        }
    }
}

public enum ScheduleStatus: FairyWireEnum {
    case active
    case paused
    case completed
    case deleted
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "active": self = .active
        case "paused": self = .paused
        case "completed": self = .completed
        case "deleted": self = .deleted
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .active: return "active"
        case .paused: return "paused"
        case .completed: return "completed"
        case .deleted: return "deleted"
        case .unknown(let value): return value
        }
    }
}

public enum ScheduleRunStatus: FairyWireEnum {
    case pending
    case queued
    case running
    case succeeded
    case silentNoOutput
    case awaitingApproval
    case failed
    case skipped
    case skippedMissed
    case lateNoticed
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "pending": self = .pending
        case "queued": self = .queued
        case "running": self = .running
        case "succeeded": self = .succeeded
        case "silent_no_output": self = .silentNoOutput
        case "awaiting_approval": self = .awaitingApproval
        case "failed": self = .failed
        case "skipped": self = .skipped
        case "skipped_missed": self = .skippedMissed
        case "late_noticed": self = .lateNoticed
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .pending: return "pending"
        case .queued: return "queued"
        case .running: return "running"
        case .succeeded: return "succeeded"
        case .silentNoOutput: return "silent_no_output"
        case .awaitingApproval: return "awaiting_approval"
        case .failed: return "failed"
        case .skipped: return "skipped"
        case .skippedMissed: return "skipped_missed"
        case .lateNoticed: return "late_noticed"
        case .unknown(let value): return value
        }
    }
}

public struct ScheduleDTO: Sendable, Codable, Equatable, Identifiable {
    public let id: String
    public let userID: String
    public let botID: String
    public let botName: String?
    public let botAvatarIcon: String?
    public let botAvatarColor: String?
    public let title: String
    public let instruction: String
    public let kind: ScheduleKind
    public let runAt: Date?
    public let timeOfDay: String?
    public let weekdays: [Int]?
    public let dayOfMonth: Int?
    public let lastDayOfMonth: Bool?
    public let timezone: String
    public let status: ScheduleStatus
    public let pauseReason: String?
    public let nextRunAt: Date?
    public let lastRunAt: Date?
    public let consecutiveFailures: Int
    public let lastError: String?
    public let createdBy: String
    public let createdAt: Date
    public let updatedAt: Date

    enum CodingKeys: String, CodingKey {
        case id
        case userID = "user_id"
        case botID = "bot_id"
        case botName = "bot_name"
        case botAvatarIcon = "bot_avatar_icon"
        case botAvatarColor = "bot_avatar_color"
        case title
        case instruction
        case kind
        case runAt = "run_at"
        case timeOfDay = "time_of_day"
        case weekdays
        case dayOfMonth = "day_of_month"
        case lastDayOfMonth = "last_day_of_month"
        case timezone
        case status
        case pauseReason = "pause_reason"
        case nextRunAt = "next_run_at"
        case lastRunAt = "last_run_at"
        case consecutiveFailures = "consecutive_failures"
        case lastError = "last_error"
        case createdBy = "created_by"
        case createdAt = "created_at"
        case updatedAt = "updated_at"
    }
}

public struct CreateScheduleRequest: Sendable, Codable, Equatable {
    public let botID: String
    public let title: String
    public let instruction: String
    public let kind: ScheduleKind
    public let runAt: Date?
    public let timeOfDay: String?
    public let weekdays: [Int]?
    public let dayOfMonth: Int?
    public let lastDayOfMonth: Bool?
    public let timezone: String?

    enum CodingKeys: String, CodingKey {
        case botID = "bot_id"
        case title
        case instruction
        case kind
        case runAt = "run_at"
        case timeOfDay = "time_of_day"
        case weekdays
        case dayOfMonth = "day_of_month"
        case lastDayOfMonth = "last_day_of_month"
        case timezone
    }
}

public struct UpdateScheduleRequest: Sendable, Codable, Equatable {
    public let title: String?
    public let instruction: String?
    public let kind: ScheduleKind?
    public let runAt: Date?
    public let timeOfDay: String?
    public let weekdays: [Int]?
    public let dayOfMonth: Int?
    public let lastDayOfMonth: Bool?
    public let timezone: String?
    public let status: ScheduleStatus?

    enum CodingKeys: String, CodingKey {
        case title
        case instruction
        case kind
        case runAt = "run_at"
        case timeOfDay = "time_of_day"
        case weekdays
        case dayOfMonth = "day_of_month"
        case lastDayOfMonth = "last_day_of_month"
        case timezone
        case status
    }

    public init(
        title: String? = nil,
        instruction: String? = nil,
        kind: ScheduleKind? = nil,
        runAt: Date? = nil,
        timeOfDay: String? = nil,
        weekdays: [Int]? = nil,
        dayOfMonth: Int? = nil,
        lastDayOfMonth: Bool? = nil,
        timezone: String? = nil,
        status: ScheduleStatus? = nil
    ) {
        self.title = title
        self.instruction = instruction
        self.kind = kind
        self.runAt = runAt
        self.timeOfDay = timeOfDay
        self.weekdays = weekdays
        self.dayOfMonth = dayOfMonth
        self.lastDayOfMonth = lastDayOfMonth
        self.timezone = timezone
        self.status = status
    }
}

public struct ListSchedulesResponse: Sendable, Codable, Equatable {
    @NullSafeArray public var active: [ScheduleDTO]
    @NullSafeArray public var paused: [ScheduleDTO]
    @NullSafeArray public var completed: [ScheduleDTO]

    public init(active: [ScheduleDTO] = [], paused: [ScheduleDTO] = [], completed: [ScheduleDTO] = []) {
        self._active = NullSafeArray(wrappedValue: active)
        self._paused = NullSafeArray(wrappedValue: paused)
        self._completed = NullSafeArray(wrappedValue: completed)
    }
}

// MARK: - User Connectors & MCP (`shared/protocol/connector.go`, strictly NO Admin DTOs)

public enum OAuthConnectionStatus: FairyWireEnum {
    case notConnected
    case connected
    case needsReauth
    case error
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "not_connected": self = .notConnected
        case "connected": self = .connected
        case "needs_reauth": self = .needsReauth
        case "error": self = .error
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .notConnected: return "not_connected"
        case .connected: return "connected"
        case .needsReauth: return "needs_reauth"
        case .error: return "error"
        case .unknown(let value): return value
        }
    }
}

public enum MCPScope: FairyWireEnum {
    case global
    case user
    case bot
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "global": self = .global
        case "user": self = .user
        case "bot": self = .bot
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .global: return "global"
        case .user: return "user"
        case .bot: return "bot"
        case .unknown(let value): return value
        }
    }
}

public enum MCPTransport: FairyWireEnum {
    case streamableHTTP
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "streamable_http": self = .streamableHTTP
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .streamableHTTP: return "streamable_http"
        case .unknown(let value): return value
        }
    }
}

public enum MCPAuthType: FairyWireEnum {
    case none
    case bearer
    case apiKey
    case customHeaders
    case oauth
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "none": self = .none
        case "bearer": self = .bearer
        case "api_key": self = .apiKey
        case "custom_headers": self = .customHeaders
        case "oauth": self = .oauth
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .none: return "none"
        case .bearer: return "bearer"
        case .apiKey: return "api_key"
        case .customHeaders: return "custom_headers"
        case .oauth: return "oauth"
        case .unknown(let value): return value
        }
    }
}

public struct PersonalMCPPolicyDTO: Sendable, Codable, Equatable {
    public let allowPersonalMCP: Bool
    public let maxPerUser: Int

    enum CodingKeys: String, CodingKey {
        case allowPersonalMCP = "allow_personal_mcp"
        case maxPerUser = "max_per_user"
    }
}

public struct UserMCPServerDTO: Sendable, Codable, Equatable, Identifiable {
    public let id: String
    public let scope: MCPScope
    public let botID: String?
    public let name: String
    public let description: String
    public let endpointURL: String
    public let transport: MCPTransport
    public let allowPrivateIP: Bool
    public let authType: MCPAuthType
    public let authHeaderName: String?
    public let hasAuthSecret: Bool
    public let authSecretMasked: String?
    public let forceReadOnly: Bool
    public let isEnabled: Bool
    public let userEnabled: Bool?
    public let toolCount: Int
    public let lastSyncedAt: Date?
    public let lastError: String?
    public let createdAt: Date
    public let updatedAt: Date

    enum CodingKeys: String, CodingKey {
        case id
        case scope
        case botID = "bot_id"
        case name
        case description
        case endpointURL = "endpoint_url"
        case transport
        case allowPrivateIP = "allow_private_ip"
        case authType = "auth_type"
        case authHeaderName = "auth_header_name"
        case hasAuthSecret = "has_auth_secret"
        case authSecretMasked = "auth_secret_masked"
        case forceReadOnly = "force_read_only"
        case isEnabled = "is_enabled"
        case userEnabled = "user_enabled"
        case toolCount = "tool_count"
        case lastSyncedAt = "last_synced_at"
        case lastError = "last_error"
        case createdAt = "created_at"
        case updatedAt = "updated_at"
    }
}

public typealias MCPServerDTO = UserMCPServerDTO
public typealias SharedMCPServerDTO = UserMCPServerDTO

public struct BotMCPServersResponse: Sendable, Codable, Equatable {
    public let botID: String
    public let personalPolicy: PersonalMCPPolicyDTO
    public let totalPersonalCount: Int
    @NullSafeArray public var servers: [UserMCPServerDTO]

    enum CodingKeys: String, CodingKey {
        case botID = "bot_id"
        case personalPolicy = "personal_policy"
        case totalPersonalCount = "total_personal_count"
        case servers
    }

    public init(
        botID: String,
        personalPolicy: PersonalMCPPolicyDTO,
        totalPersonalCount: Int,
        servers: [UserMCPServerDTO] = []
    ) {
        self.botID = botID
        self.personalPolicy = personalPolicy
        self.totalPersonalCount = totalPersonalCount
        self._servers = NullSafeArray(wrappedValue: servers)
    }
}

public struct CreateMCPServerRequest: Sendable, Codable, Equatable {
    public let name: String
    public let description: String?
    public let endpointURL: String
    public let transport: MCPTransport?
    public let allowPrivateIP: Bool?
    public let authType: MCPAuthType?
    public let authHeaderName: String?
    public let authSecret: String?
    public let customHeaders: [String: String]?
    public let forceReadOnly: Bool?
    public let isEnabled: Bool?

    enum CodingKeys: String, CodingKey {
        case name
        case description
        case endpointURL = "endpoint_url"
        case transport
        case allowPrivateIP = "allow_private_ip"
        case authType = "auth_type"
        case authHeaderName = "auth_header_name"
        case authSecret = "auth_secret"
        case customHeaders = "custom_headers"
        case forceReadOnly = "force_read_only"
        case isEnabled = "is_enabled"
    }

    public init(
        name: String,
        description: String? = nil,
        endpointURL: String,
        transport: MCPTransport? = .streamableHTTP,
        allowPrivateIP: Bool? = nil,
        authType: MCPAuthType? = MCPAuthType.none,
        authHeaderName: String? = nil,
        authSecret: String? = nil,
        customHeaders: [String: String]? = nil,
        forceReadOnly: Bool? = nil,
        isEnabled: Bool? = nil
    ) {
        self.name = name
        self.description = description
        self.endpointURL = endpointURL
        self.transport = transport
        self.allowPrivateIP = allowPrivateIP
        self.authType = authType
        self.authHeaderName = authHeaderName
        self.authSecret = authSecret
        self.customHeaders = customHeaders
        self.forceReadOnly = forceReadOnly
        self.isEnabled = isEnabled
    }
}

public struct UpdateMCPServerRequest: Sendable, Codable, Equatable {
    public let name: String?
    public let description: String?
    public let endpointURL: String?
    public let transport: MCPTransport?
    public let allowPrivateIP: Bool?
    public let authType: MCPAuthType?
    public let authHeaderName: String?
    public let authSecret: String?
    public let customHeaders: [String: String]?
    public let forceReadOnly: Bool?
    public let isEnabled: Bool?

    enum CodingKeys: String, CodingKey {
        case name
        case description
        case endpointURL = "endpoint_url"
        case transport
        case allowPrivateIP = "allow_private_ip"
        case authType = "auth_type"
        case authHeaderName = "auth_header_name"
        case authSecret = "auth_secret"
        case customHeaders = "custom_headers"
        case forceReadOnly = "force_read_only"
        case isEnabled = "is_enabled"
    }
    public init(
        name: String? = nil,
        description: String? = nil,
        endpointURL: String? = nil,
        transport: MCPTransport? = nil,
        allowPrivateIP: Bool? = nil,
        authType: MCPAuthType? = nil,
        authHeaderName: String? = nil,
        authSecret: String? = nil,
        customHeaders: [String: String]? = nil,
        forceReadOnly: Bool? = nil,
        isEnabled: Bool? = nil
    ) {
        self.name = name
        self.description = description
        self.endpointURL = endpointURL
        self.transport = transport
        self.allowPrivateIP = allowPrivateIP
        self.authType = authType
        self.authHeaderName = authHeaderName
        self.authSecret = authSecret
        self.customHeaders = customHeaders
        self.forceReadOnly = forceReadOnly
        self.isEnabled = isEnabled
    }
}

public struct TestMCPServerRequest: Sendable, Codable, Equatable {
    public let serverID: String?
    public let name: String?
    public let endpointURL: String
    public let transport: MCPTransport?
    public let allowPrivateIP: Bool?
    public let authType: MCPAuthType?
    public let authHeaderName: String?
    public let authSecret: String?
    public let customHeaders: [String: String]?
    public let forceReadOnly: Bool?

    enum CodingKeys: String, CodingKey {
        case serverID = "server_id"
        case name
        case endpointURL = "endpoint_url"
        case transport
        case allowPrivateIP = "allow_private_ip"
        case authType = "auth_type"
        case authHeaderName = "auth_header_name"
        case authSecret = "auth_secret"
        case customHeaders = "custom_headers"
        case forceReadOnly = "force_read_only"
    }

    public init(
        serverID: String? = nil,
        name: String? = nil,
        endpointURL: String,
        transport: MCPTransport? = .streamableHTTP,
        allowPrivateIP: Bool? = nil,
        authType: MCPAuthType? = MCPAuthType.none,
        authHeaderName: String? = nil,
        authSecret: String? = nil,
        customHeaders: [String: String]? = nil,
        forceReadOnly: Bool? = nil
    ) {
        self.serverID = serverID
        self.name = name
        self.endpointURL = endpointURL
        self.transport = transport
        self.allowPrivateIP = allowPrivateIP
        self.authType = authType
        self.authHeaderName = authHeaderName
        self.authSecret = authSecret
        self.customHeaders = customHeaders
        self.forceReadOnly = forceReadOnly
    }
}

public struct TestMCPServerResponse: Sendable, Codable, Equatable {
    public let ok: Bool
    public let toolCount: Int
    public let readOnlyCount: Int
    public let writeCount: Int
    public let message: String?
    public let server: UserMCPServerDTO

    enum CodingKeys: String, CodingKey {
        case ok
        case toolCount = "tool_count"
        case readOnlyCount = "read_only_count"
        case writeCount = "write_count"
        case message
        case server
    }
}

public struct UpdateSharedMCPPreferenceRequest: Sendable, Codable, Equatable {
    public let isEnabled: Bool

    enum CodingKeys: String, CodingKey {
        case isEnabled = "is_enabled"
    }

    public init(isEnabled: Bool) {
        self.isEnabled = isEnabled
    }
}

public struct ConnectorAppDTO: Sendable, Codable, Equatable, Identifiable {
    public let appID: String
    public let sourceKey: String
    public let name: String
    public let description: String
    public let icon: String
    public let color: String
    public let iconURL: String?
    public let iconUpdatedAt: String?
    public let allowPrivateIP: Bool
    public let forceReadOnly: Bool
    public let status: OAuthConnectionStatus
    public let accountLabel: String?
    public let toolCount: Int
    public let toolsTruncated: Bool?
    public let lastSyncedAt: Date?
    public let lastError: String?
    public let updatedAt: Date?

    public var id: String { appID }

    enum CodingKeys: String, CodingKey {
        case appID = "app_id"
        case sourceKey = "source_key"
        case name
        case description
        case icon
        case color
        case iconURL = "icon_url"
        case iconUpdatedAt = "icon_updated_at"
        case allowPrivateIP = "allow_private_ip"
        case forceReadOnly = "force_read_only"
        case status
        case accountLabel = "account_label"
        case toolCount = "tool_count"
        case toolsTruncated = "tools_truncated"
        case lastSyncedAt = "last_synced_at"
        case lastError = "last_error"
        case updatedAt = "updated_at"
    }
}

public typealias UserOAuthConnectorItemDTO = ConnectorAppDTO

public struct SyncOAuthConnectorToolsResponse: Sendable, Codable, Equatable {
    public let ok: Bool
    public let toolCount: Int
    public let toolsTruncated: Bool?
    public let message: String?
    public let connector: ConnectorAppDTO

    enum CodingKeys: String, CodingKey {
        case ok
        case toolCount = "tool_count"
        case toolsTruncated = "tools_truncated"
        case message
        case connector
    }
}

public struct ConnectionsOverviewResponse: Sendable, Codable, Equatable {
    @NullSafeArray public var oauthConnectors: [ConnectorAppDTO]
    @NullSafeArray public var sharedMCPServers: [UserMCPServerDTO]
    @NullSafeArray public var personalMCPServers: [UserMCPServerDTO]
    public let personalPolicy: PersonalMCPPolicyDTO
    public let totalPersonalMCPCount: Int?
    @NullSafeArray public var emailAccounts: [EmailAccountDTO]

    enum CodingKeys: String, CodingKey {
        case oauthConnectors = "oauth_connectors"
        case sharedMCPServers = "shared_mcp_servers"
        case personalMCPServers = "personal_mcp_servers"
        case personalPolicy = "personal_policy"
        case totalPersonalMCPCount = "total_personal_mcp_count"
        case emailAccounts = "email_accounts"
    }

    public init(
        oauthConnectors: [ConnectorAppDTO] = [],
        sharedMCPServers: [UserMCPServerDTO] = [],
        personalMCPServers: [UserMCPServerDTO] = [],
        personalPolicy: PersonalMCPPolicyDTO,
        totalPersonalMCPCount: Int? = nil,
        emailAccounts: [EmailAccountDTO] = []
    ) {
        self._oauthConnectors = NullSafeArray(wrappedValue: oauthConnectors)
        self._sharedMCPServers = NullSafeArray(wrappedValue: sharedMCPServers)
        self._personalMCPServers = NullSafeArray(wrappedValue: personalMCPServers)
        self.personalPolicy = personalPolicy
        self.totalPersonalMCPCount = totalPersonalMCPCount
        self._emailAccounts = NullSafeArray(wrappedValue: emailAccounts)
    }
}

public struct StartOAuthRequest: Sendable, Codable, Equatable {
    public let clientPlatform: String
    public let returnScheme: String

    enum CodingKeys: String, CodingKey {
        case clientPlatform = "client_platform"
        case returnScheme = "return_scheme"
    }

    public init(
        clientPlatform: String = "ios",
        returnScheme: String = "fairy://oauth/callback"
    ) {
        self.clientPlatform = clientPlatform
        self.returnScheme = returnScheme
    }
}

public struct StartOAuthResponse: Sendable, Codable, Equatable {
    public let appID: String
    public let authorizeURL: String
    public let expiresAt: Date
    public let allowPrivateIP: Bool

    enum CodingKeys: String, CodingKey {
        case appID = "app_id"
        case authorizeURL = "authorize_url"
        case expiresAt = "expires_at"
        case allowPrivateIP = "allow_private_ip"
    }
}

public enum BotConnectorKind: FairyWireEnum {
    case oauth
    case mcpGlobal
    case mcpUser
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "oauth": self = .oauth
        case "mcp_global": self = .mcpGlobal
        case "mcp_user": self = .mcpUser
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .oauth: return "oauth"
        case .mcpGlobal: return "mcp_global"
        case .mcpUser: return "mcp_user"
        case .unknown(let value): return value
        }
    }
}

public struct BotConnectorItemDTO: Sendable, Codable, Equatable {
    public let sourceKey: String
    public let kind: BotConnectorKind
    public let displayName: String
    public let description: String?
    public let icon: String?
    public let color: String?
    public let iconURL: String?
    public let iconUpdatedAt: String?
    public let accountLabel: String?
    public let allowPrivateIP: Bool?
    public let isEnabled: Bool

    enum CodingKeys: String, CodingKey {
        case sourceKey = "source_key"
        case kind
        case displayName = "display_name"
        case description
        case icon
        case color
        case iconURL = "icon_url"
        case iconUpdatedAt = "icon_updated_at"
        case accountLabel = "account_label"
        case allowPrivateIP = "allow_private_ip"
        case isEnabled = "is_enabled"
    }
}

public struct BotConnectorsResponse: Sendable, Codable, Equatable {
    public let botID: String
    @NullSafeArray public var connectors: [BotConnectorItemDTO]

    enum CodingKeys: String, CodingKey {
        case botID = "bot_id"
        case connectors
    }

    public init(botID: String, connectors: [BotConnectorItemDTO] = []) {
        self.botID = botID
        self._connectors = NullSafeArray(wrappedValue: connectors)
    }
}

public struct UpdateBotConnectorRequest: Sendable, Codable, Equatable {
    public let isEnabled: Bool

    enum CodingKeys: String, CodingKey {
        case isEnabled = "is_enabled"
    }

    public init(isEnabled: Bool) {
        self.isEnabled = isEnabled
    }
}

// MARK: - User Usage (`shared/protocol/usage.go`, strictly NO Admin usage DTOs)

public struct TokenUsageSummaryDTO: Sendable, Codable, Equatable {
    public let requestCount: Int64
    public let inputTokens: Int64
    public let cacheWriteTokens: Int64
    public let cacheReadTokens: Int64
    public let outputTokens: Int64
    public let cacheHitRate: Double
    public let costUSDMicros: Int64

    enum CodingKeys: String, CodingKey {
        case requestCount = "request_count"
        case inputTokens = "input_tokens"
        case cacheWriteTokens = "cache_write_tokens"
        case cacheReadTokens = "cache_read_tokens"
        case outputTokens = "output_tokens"
        case cacheHitRate = "cache_hit_rate"
        case costUSDMicros = "cost_usd_micros"
    }

    public init(
        requestCount: Int64 = 0,
        inputTokens: Int64 = 0,
        cacheWriteTokens: Int64 = 0,
        cacheReadTokens: Int64 = 0,
        outputTokens: Int64 = 0,
        cacheHitRate: Double = 0,
        costUSDMicros: Int64 = 0
    ) {
        self.requestCount = requestCount
        self.inputTokens = inputTokens
        self.cacheWriteTokens = cacheWriteTokens
        self.cacheReadTokens = cacheReadTokens
        self.outputTokens = outputTokens
        self.cacheHitRate = cacheHitRate
        self.costUSDMicros = costUSDMicros
    }

    /// Formats `cost_usd_micros` as `$USD` (e.g. `$0.00`, `$1.23`, `$0.0045` for sub-cent amounts).
    public var formattedUSD: String {
        Self.formatMicrosUSD(costUSDMicros)
    }

    public static func formatMicrosUSD(_ micros: Int64) -> String {
        let negative = micros < 0
        let absMicros = micros == Int64.min ? UInt64(Int64.max) + 1 : UInt64(abs(micros))
        let sign = negative ? "-" : ""
        if absMicros > 0 && absMicros < 10_000 {
            let tenThousandths = (absMicros + 50) / 100
            let whole = tenThousandths / 10_000
            let frac = tenThousandths % 10_000
            return String(format: "%@$%llu.%04llu", sign, whole, frac)
        }
        let cents = (absMicros + 5_000) / 10_000
        let whole = cents / 100
        let frac = cents % 100
        return String(format: "%@$%llu.%02llu", sign, whole, frac)
    }
}

public struct BotUsageSummaryDTO: Sendable, Codable, Equatable {
    public let botID: String?
    public let botName: String
    public let summary: TokenUsageSummaryDTO

    enum CodingKeys: String, CodingKey {
        case botID = "bot_id"
        case botName = "bot_name"
        case summary
    }
}

public struct UsagePeriodSummaryDTO: Sendable, Codable, Equatable {
    public let total: TokenUsageSummaryDTO
    public let chatMain: TokenUsageSummaryDTO
    public let background: TokenUsageSummaryDTO
    @NullSafeArray public var byBot: [BotUsageSummaryDTO]

    enum CodingKeys: String, CodingKey {
        case total
        case chatMain = "chat_main"
        case background
        case byBot = "by_bot"
    }

    public init(
        total: TokenUsageSummaryDTO,
        chatMain: TokenUsageSummaryDTO,
        background: TokenUsageSummaryDTO,
        byBot: [BotUsageSummaryDTO] = []
    ) {
        self.total = total
        self.chatMain = chatMain
        self.background = background
        self._byBot = NullSafeArray(wrappedValue: byBot)
    }
}

public struct UsageSummaryDTO: Sendable, Codable, Equatable {
    public let today: UsagePeriodSummaryDTO
    public let thisMonth: UsagePeriodSummaryDTO
    public let allTime: UsagePeriodSummaryDTO

    enum CodingKeys: String, CodingKey {
        case today
        case thisMonth = "this_month"
        case allTime = "all_time"
    }
}

public typealias UserUsageResponse = UsageSummaryDTO

// MARK: - Push & Online Desktop Devices (`shared/protocol/push.go`, `shared/protocol/client_tools.go`)

public enum PushPlatform: String, Sendable, Codable, Equatable, Hashable {
    case ios
    case android
}

public enum PushEnvironment: String, Sendable, Codable, Equatable, Hashable {
    case sandbox
    case production
}

public struct RegisterPushTokenRequest: Sendable, Codable, Equatable {
    public let platform: PushPlatform
    public let environment: PushEnvironment
    public let pushToken: String
    public let bundleID: String?
    public let quietHoursEnabled: Bool
    public let quietStartHour: Int
    public let quietEndHour: Int
    public let timezone: String
    public let locale: String?

    enum CodingKeys: String, CodingKey {
        case platform
        case environment
        case pushToken = "push_token"
        case bundleID = "bundle_id"
        case quietHoursEnabled = "quiet_hours_enabled"
        case quietStartHour = "quiet_start_hour"
        case quietEndHour = "quiet_end_hour"
        case timezone
        case locale
    }

    public init(
        platform: PushPlatform = .ios,
        environment: PushEnvironment = .production,
        pushToken: String,
        bundleID: String? = nil,
        quietHoursEnabled: Bool = false,
        quietStartHour: Int = 23,
        quietEndHour: Int = 8,
        timezone: String = "UTC",
        locale: String? = nil
    ) {
        self.platform = platform
        self.environment = environment
        self.pushToken = pushToken
        self.bundleID = bundleID
        self.quietHoursEnabled = quietHoursEnabled
        self.quietStartHour = quietStartHour
        self.quietEndHour = quietEndHour
        self.timezone = timezone
        self.locale = locale
    }
}

public struct DeletePushTokenRequest: Sendable, Codable, Equatable {
    public let platform: PushPlatform?
    public let pushToken: String?

    enum CodingKeys: String, CodingKey {
        case platform
        case pushToken = "push_token"
    }

    public init(platform: PushPlatform? = nil, pushToken: String? = nil) {
        self.platform = platform
        self.pushToken = pushToken
    }
}

public struct PushTokenStatusResponse: Sendable, Codable, Equatable {
    public let ok: Bool
    public let platform: PushPlatform?
    public let environment: PushEnvironment?
    public let quietHoursEnabled: Bool
    public let quietStartHour: Int
    public let quietEndHour: Int
    public let timezone: String?
    public let locale: String?

    enum CodingKeys: String, CodingKey {
        case ok
        case platform
        case environment
        case quietHoursEnabled = "quiet_hours_enabled"
        case quietStartHour = "quiet_start_hour"
        case quietEndHour = "quiet_end_hour"
        case timezone
        case locale
    }
}

public enum ClientPermissionMode: FairyWireEnum {
    case tiered
    case allowAll
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "tiered": self = .tiered
        case "allow_all": self = .allowAll
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .tiered: return "tiered"
        case .allowAll: return "allow_all"
        case .unknown(let value): return value
        }
    }
}

public struct ClientDeviceCapabilitiesDTO: Sendable, Codable, Equatable {
    public let uiRich: Bool?
    public let askUserQuestion: Bool?
    public let todoWrite: Bool?
    public let screenCapture: Bool?
    public let clipboardRead: Bool?
    public let clipboardWrite: Bool?
    public let openResource: Bool?
    public let fileRead: Bool?
    public let fileWrite: Bool?
    public let shellExec: Bool?
    public let browserAutomation: Bool?
    public let browserEngine: String?
    public let browserMode: String?
    public let browserRuntimeInstalled: Bool?
    public let browserRuntimeVersion: String?

    enum CodingKeys: String, CodingKey {
        case uiRich = "ui_rich"
        case askUserQuestion = "ask_user_question"
        case todoWrite = "todo_write"
        case screenCapture = "screen_capture"
        case clipboardRead = "clipboard_read"
        case clipboardWrite = "clipboard_write"
        case openResource = "open_resource"
        case fileRead = "file_read"
        case fileWrite = "file_write"
        case shellExec = "shell_exec"
        case browserAutomation = "browser_automation"
        case browserEngine = "browser_engine"
        case browserMode = "browser_mode"
        case browserRuntimeInstalled = "browser_runtime_installed"
        case browserRuntimeVersion = "browser_runtime_version"
    }

    public init(
        uiRich: Bool? = nil,
        askUserQuestion: Bool? = nil,
        todoWrite: Bool? = nil,
        screenCapture: Bool? = nil,
        clipboardRead: Bool? = nil,
        clipboardWrite: Bool? = nil,
        openResource: Bool? = nil,
        fileRead: Bool? = nil,
        fileWrite: Bool? = nil,
        shellExec: Bool? = nil,
        browserAutomation: Bool? = nil,
        browserEngine: String? = nil,
        browserMode: String? = nil,
        browserRuntimeInstalled: Bool? = nil,
        browserRuntimeVersion: String? = nil
    ) {
        self.uiRich = uiRich
        self.askUserQuestion = askUserQuestion
        self.todoWrite = todoWrite
        self.screenCapture = screenCapture
        self.clipboardRead = clipboardRead
        self.clipboardWrite = clipboardWrite
        self.openResource = openResource
        self.fileRead = fileRead
        self.fileWrite = fileWrite
        self.shellExec = shellExec
        self.browserAutomation = browserAutomation
        self.browserEngine = browserEngine
        self.browserMode = browserMode
        self.browserRuntimeInstalled = browserRuntimeInstalled
        self.browserRuntimeVersion = browserRuntimeVersion
    }
}

public struct ClientDeviceDTO: Sendable, Codable, Equatable, Identifiable {
    public let instanceID: String
    public let deviceName: String
    public let platform: String?
    public let appVersion: String?
    public let permissionMode: ClientPermissionMode?
    public let connectedAt: Date
    public let lastSeenAt: Date
    public let authorizedDirCount: Int?
    public let capabilities: ClientDeviceCapabilitiesDTO

    public var id: String { instanceID }

    enum CodingKeys: String, CodingKey {
        case instanceID = "instance_id"
        case deviceName = "device_name"
        case platform
        case appVersion = "app_version"
        case permissionMode = "permission_mode"
        case connectedAt = "connected_at"
        case lastSeenAt = "last_seen_at"
        case authorizedDirCount = "authorized_dir_count"
        case capabilities
    }

    public init(
        instanceID: String,
        deviceName: String,
        platform: String? = "macos",
        appVersion: String? = nil,
        permissionMode: ClientPermissionMode? = .tiered,
        connectedAt: Date = Date(),
        lastSeenAt: Date = Date(),
        authorizedDirCount: Int? = nil,
        capabilities: ClientDeviceCapabilitiesDTO = ClientDeviceCapabilitiesDTO()
    ) {
        self.instanceID = instanceID
        self.deviceName = deviceName
        self.platform = platform
        self.appVersion = appVersion
        self.permissionMode = permissionMode
        self.connectedAt = connectedAt
        self.lastSeenAt = lastSeenAt
        self.authorizedDirCount = authorizedDirCount
        self.capabilities = capabilities
    }
}

public struct ListClientDevicesResponse: Sendable, Codable, Equatable {
    @NullSafeArray public var devices: [ClientDeviceDTO]

    public init(devices: [ClientDeviceDTO] = []) {
        self._devices = NullSafeArray(wrappedValue: devices)
    }
}
