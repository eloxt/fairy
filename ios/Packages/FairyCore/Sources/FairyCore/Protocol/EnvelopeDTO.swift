import Foundation

/// Stable machine-readable API error codes shared with `shared/protocol/envelope.go`.
public struct FairyErrorCode: RawRepresentable, Sendable, Codable, Equatable, Hashable {
    public let rawValue: String

    public init(rawValue: String) {
        self.rawValue = rawValue
    }

    public static let badRequest = FairyErrorCode(rawValue: "ERR_BAD_REQUEST")
    public static let validation = FairyErrorCode(rawValue: "ERR_VALIDATION")
    public static let unauthorized = FairyErrorCode(rawValue: "ERR_UNAUTHORIZED")
    public static let forbidden = FairyErrorCode(rawValue: "ERR_FORBIDDEN")
    public static let notFound = FairyErrorCode(rawValue: "ERR_NOT_FOUND")
    public static let conflict = FairyErrorCode(rawValue: "ERR_CONFLICT")
    public static let rateLimited = FairyErrorCode(rawValue: "ERR_RATE_LIMITED")
    public static let `internal` = FairyErrorCode(rawValue: "ERR_INTERNAL")
    public static let accountPending = FairyErrorCode(rawValue: "ERR_ACCOUNT_PENDING")
    public static let accountDisabled = FairyErrorCode(rawValue: "ERR_ACCOUNT_DISABLED")
    public static let accountRejected = FairyErrorCode(rawValue: "ERR_ACCOUNT_REJECTED")
    public static let invalidCredentials = FairyErrorCode(rawValue: "ERR_INVALID_CREDENTIALS")
    public static let emailExists = FairyErrorCode(rawValue: "ERR_EMAIL_EXISTS")
    public static let invalidResetCode = FairyErrorCode(rawValue: "ERR_INVALID_RESET_CODE")
    public static let modelDisabled = FairyErrorCode(rawValue: "ERR_MODEL_DISABLED")
    public static let visionNotSupported = FairyErrorCode(rawValue: "ERR_VISION_NOT_SUPPORTED")
    public static let botBusy = FairyErrorCode(rawValue: "ERR_BOT_BUSY")
    public static let defaultBotProtected = FairyErrorCode(rawValue: "ERR_DEFAULT_BOT_PROTECTED")
    public static let memoryBudgetExceeded = FairyErrorCode(rawValue: "ERR_MEMORY_BUDGET_EXCEEDED")
    public static let oauthConfigRequired = FairyErrorCode(rawValue: "ERR_OAUTH_CONFIG_REQUIRED")
}

public struct APIErrorDTO: Sendable, Codable, Equatable {
    public let code: FairyErrorCode
    public let message: String
    public let details: JSONValue?

    public init(code: FairyErrorCode, message: String, details: JSONValue? = nil) {
        self.code = code
        self.message = message
        self.details = details
    }
}

public struct PageMetaDTO: Sendable, Codable, Equatable {
    public let total: Int64?
    public let limit: Int?
    public let offset: Int?
    public let hasMore: Bool?
    public let nextCursor: String?

    enum CodingKeys: String, CodingKey {
        case total
        case limit
        case offset
        case hasMore = "has_more"
        case nextCursor = "next_cursor"
    }

    public init(
        total: Int64? = nil,
        limit: Int? = nil,
        offset: Int? = nil,
        hasMore: Bool? = nil,
        nextCursor: String? = nil
    ) {
        self.total = total
        self.limit = limit
        self.offset = offset
        self.hasMore = hasMore
        self.nextCursor = nextCursor
    }
}

public struct APIResponse<T: Sendable & Codable>: Sendable, Codable {
    public let data: T?
    public let meta: PageMetaDTO?
    public let error: APIErrorDTO?

    public init(data: T? = nil, meta: PageMetaDTO? = nil, error: APIErrorDTO? = nil) {
        self.data = data
        self.meta = meta
        self.error = error
    }
}

public struct OKResponse: Sendable, Codable, Equatable {
    public let ok: Bool

    public init(ok: Bool = true) {
        self.ok = ok
    }
}

public struct DeletedResponse: Sendable, Codable, Equatable {
    public let deleted: Bool

    public init(deleted: Bool = true) {
        self.deleted = deleted
    }
}

public struct DisconnectedResponse: Sendable, Codable, Equatable {
    public let disconnected: Bool

    public init(disconnected: Bool = true) {
        self.disconnected = disconnected
    }
}

public struct BinaryHTTPPayload: Sendable, Equatable {
    public let data: Data
    public let contentType: String
    public let etag: String?
    public let statusCode: Int

    public init(data: Data, contentType: String, etag: String? = nil, statusCode: Int = 200) {
        self.data = data
        self.contentType = contentType
        self.etag = etag
        self.statusCode = statusCode
    }
}

public struct EmptyResponseData: Sendable, Codable, Equatable {
    public init() {}
}
