import Foundation

// MARK: - Browser Use Protocol (`shared/protocol/browser.go`)

/// Canonical wire constants for local desktop browser engines (`shared/protocol/browser.go`).
public enum BrowserEngineID {
    public static let systemChromiumPipe = "system_chromium_pipe"
    public static let cftPipe = "cft_pipe"
    public static let wkWebViewReadOnly = "wkwebview_readonly"
    public static let webView2COMCDP = "webview2_com_cdp"
    public static let chromiumWSCDP = "chromium_ws_cdp"
    public static let mv3Extension = "mv3_extension"
}

/// Canonical wire constants for effective desktop browser modes (`shared/protocol/browser.go`).
public enum BrowserModeID {
    public static let systemChromium = "system_chromium"
    public static let managedCfT = "managed_cft"
    public static let readOnlyFallback = "readonly_fallback"
    public static let userExtension = "user_extension"
}

/// 5 structured human-intervention categories for `browser_request_human`.
public enum BrowserHandoffKind: FairyWireEnum {
    case login
    case captcha
    case payment
    case confirm
    case other
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() {
        case "login": self = .login
        case "captcha": self = .captcha
        case "payment": self = .payment
        case "confirm": self = .confirm
        case "other": self = .other
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .login: return "login"
        case .captcha: return "captcha"
        case .payment: return "payment"
        case .confirm: return "confirm"
        case .other: return "other"
        case .unknown(let value): return value
        }
    }
}

/// 4 lifecycle states of a `browser_handoffs` card.
public enum BrowserHandoffStatus: FairyWireEnum {
    case waitingHuman
    case resumed
    case cancelled
    case expired
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() {
        case "waiting_human": self = .waitingHuman
        case "resumed": self = .resumed
        case "cancelled", "canceled": self = .cancelled
        case "expired": self = .expired
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .waitingHuman: return "waiting_human"
        case .resumed: return "resumed"
        case .cancelled: return "cancelled"
        case .expired: return "expired"
        case .unknown(let value): return value
        }
    }

    public var isTerminal: Bool {
        switch self {
        case .resumed, .cancelled, .expired, .unknown:
            return true
        case .waitingHuman:
            return false
        }
    }
}

/// Client-facing wire representation of a `browser_handoffs` card (`shared/protocol/browser.go`).
public struct BrowserHandoffDTO: Sendable, Codable, Equatable, Identifiable {
    public let id: String
    public let botID: String
    public let messageID: String
    public let runID: String?
    public let resumeRunID: String?
    public let toolCallID: String
    public let clientInstanceID: String?
    public let deviceName: String?
    public let kind: BrowserHandoffKind
    public let reason: String
    public let urlAtPause: String?
    public let tabID: String?
    public let sessionEpoch: Int
    public let status: BrowserHandoffStatus
    public let expiresAt: Date
    public let resumedAt: Date?
    public let createdAt: Date
    public let updatedAt: Date

    enum CodingKeys: String, CodingKey {
        case id
        case botID = "bot_id"
        case messageID = "message_id"
        case runID = "run_id"
        case resumeRunID = "resume_run_id"
        case toolCallID = "tool_call_id"
        case clientInstanceID = "client_instance_id"
        case deviceName = "device_name"
        case kind
        case reason
        case urlAtPause = "url_at_pause"
        case tabID = "tab_id"
        case sessionEpoch = "session_epoch"
        case status
        case expiresAt = "expires_at"
        case resumedAt = "resumed_at"
        case createdAt = "created_at"
        case updatedAt = "updated_at"
    }

    public init(
        id: String,
        botID: String,
        messageID: String,
        runID: String? = nil,
        resumeRunID: String? = nil,
        toolCallID: String = "",
        clientInstanceID: String? = nil,
        deviceName: String? = nil,
        kind: BrowserHandoffKind,
        reason: String,
        urlAtPause: String? = nil,
        tabID: String? = nil,
        sessionEpoch: Int = 1,
        status: BrowserHandoffStatus = .waitingHuman,
        expiresAt: Date = Date().addingTimeInterval(900),
        resumedAt: Date? = nil,
        createdAt: Date = Date(),
        updatedAt: Date = Date()
    ) {
        self.id = id
        self.botID = botID
        self.messageID = messageID
        self.runID = runID
        self.resumeRunID = resumeRunID
        self.toolCallID = toolCallID
        self.clientInstanceID = clientInstanceID
        self.deviceName = deviceName
        self.kind = kind
        self.reason = reason
        self.urlAtPause = urlAtPause
        self.tabID = tabID
        self.sessionEpoch = sessionEpoch
        self.status = status
        self.expiresAt = expiresAt
        self.resumedAt = resumedAt
        self.createdAt = createdAt
        self.updatedAt = updatedAt
    }

    /// Clean site hostname/origin extracted from `urlAtPause` for safe user-facing display.
    public var siteOriginDisplay: String? {
        guard let raw = urlAtPause?.trimmingCharacters(in: .whitespacesAndNewlines), !raw.isEmpty else {
            return nil
        }
        if let components = URLComponents(string: raw), let host = components.host, !host.isEmpty {
            if let port = components.port {
                return "\(host):\(port)"
            }
            return host
        }
        return raw
    }
}

/// Request payload for `POST /v1/browser-handoffs/{id}/resume`.
public struct BrowserHandoffResumeRequest: Sendable, Codable, Equatable {
    public let sessionEpoch: Int?
    public let note: String?
    public let currentURL: String?
    public let clientInstanceID: String?

    enum CodingKeys: String, CodingKey {
        case sessionEpoch = "session_epoch"
        case note
        case currentURL = "current_url"
        case clientInstanceID = "client_instance_id"
    }

    public init(
        sessionEpoch: Int? = nil,
        note: String? = nil,
        currentURL: String? = nil,
        clientInstanceID: String? = nil
    ) {
        self.sessionEpoch = sessionEpoch
        self.note = note
        self.currentURL = currentURL
        self.clientInstanceID = clientInstanceID
    }
}

/// Response payload for `POST /v1/browser-handoffs/{id}/resume` and `/cancel`.
public struct BrowserHandoffDecisionResponse: Sendable, Codable, Equatable {
    public let handoff: BrowserHandoffDTO
    public let runID: String?

    enum CodingKeys: String, CodingKey {
        case handoff
        case runID = "run_id"
    }

    public init(handoff: BrowserHandoffDTO, runID: String? = nil) {
        self.handoff = handoff
        self.runID = runID
    }
}

/// Response payload for `GET /v1/client-tools/browser-runtime-config`.
public struct BrowserRuntimeConfigDTO: Sendable, Codable, Equatable {
    public let version: String
    public let mirrorBaseURL: String?
    public let officialBaseURL: String
    public let manifestURL: String
    public let sha256MacArm64: String?
    public let sha256MacX64: String?

    enum CodingKeys: String, CodingKey {
        case version
        case mirrorBaseURL = "mirror_base_url"
        case officialBaseURL = "official_base_url"
        case manifestURL = "manifest_url"
        case sha256MacArm64 = "sha256_mac_arm64"
        case sha256MacX64 = "sha256_mac_x64"
    }

    public init(
        version: String,
        mirrorBaseURL: String? = nil,
        officialBaseURL: String,
        manifestURL: String,
        sha256MacArm64: String? = nil,
        sha256MacX64: String? = nil
    ) {
        self.version = version
        self.mirrorBaseURL = mirrorBaseURL
        self.officialBaseURL = officialBaseURL
        self.manifestURL = manifestURL
        self.sha256MacArm64 = sha256MacArm64
        self.sha256MacX64 = sha256MacX64
    }
}

public extension FairyAPIError {
    /// Extracts the authoritative `BrowserHandoffDTO` returned inside `error.details.handoff`
    /// on HTTP 409 Conflict responses so desktop and iOS cards converge immediately.
    var conflictBrowserHandoff: BrowserHandoffDTO? {
        guard case .httpError(let statusCode, let apiError) = self,
              statusCode == 409,
              case .object(let details) = apiError?.details,
              let handoffValue = details["handoff"],
              let encoded = try? FairyJSON.encoder.encode(handoffValue) else {
            return nil
        }
        return try? FairyJSON.decoder.decode(BrowserHandoffDTO.self, from: encoded)
    }

    /// Reports whether the given code/message pair represents a stale browser session epoch (`EPOCH_STALE`).
    static func isBrowserEpochStale(code: FairyErrorCode?, message: String?) -> Bool {
        if let code, code.rawValue.uppercased() == "EPOCH_STALE" {
            return true
        }
        guard let message, !message.isEmpty else {
            return false
        }
        let lower = message.lowercased()
        if lower.contains("epoch_stale")
            || (lower.contains("epoch") && (lower.contains("stale") || lower.contains("changed")))
            || message.contains("会话状态已更新")
        {
            return true
        }
        return false
    }

    /// Reports whether this API error represents a stale browser session epoch (`EPOCH_STALE`).
    var isBrowserEpochStale: Bool {
        guard case .httpError(_, let apiError) = self, let apiError else {
            return false
        }
        return Self.isBrowserEpochStale(code: apiError.code, message: apiError.message)
    }

    /// Reports whether the given code/message pair represents a disconnected daily browser extension (`extension_not_connected`).
    static func isBrowserExtensionNotConnected(code: FairyErrorCode?, message: String?) -> Bool {
        if let code, code.rawValue.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() == "extension_not_connected" {
            return true
        }
        guard let message, !message.isEmpty else {
            return false
        }
        return message.lowercased().contains("extension_not_connected")
    }

    /// Reports whether this API error represents a disconnected daily browser extension (`extension_not_connected`).
    var isBrowserExtensionNotConnected: Bool {
        guard case .httpError(_, let apiError) = self, let apiError else {
            return false
        }
        return Self.isBrowserExtensionNotConnected(code: apiError.code, message: apiError.message)
    }
}

/// Run-level SSE payload for `browser_handoff_required` (`shared/protocol/sse.go`).
public struct SSEBrowserHandoffRequiredPayload: Sendable, Codable, Equatable {
    public let handoffID: String
    public let callID: String
    public let messageID: String?
    public let kind: BrowserHandoffKind
    public let reason: String?
    public let urlAtPause: String?
    public let sessionEpoch: Int
    public let expiresAt: Date?
    public let handoff: BrowserHandoffDTO?

    enum CodingKeys: String, CodingKey {
        case handoffID = "handoff_id"
        case callID = "call_id"
        case messageID = "message_id"
        case kind
        case reason
        case urlAtPause = "url_at_pause"
        case sessionEpoch = "session_epoch"
        case expiresAt = "expires_at"
        case handoff
    }

    public init(
        handoffID: String,
        callID: String,
        messageID: String? = nil,
        kind: BrowserHandoffKind,
        reason: String? = nil,
        urlAtPause: String? = nil,
        sessionEpoch: Int = 1,
        expiresAt: Date? = nil,
        handoff: BrowserHandoffDTO? = nil
    ) {
        self.handoffID = handoffID
        self.callID = callID
        self.messageID = messageID
        self.kind = kind
        self.reason = reason
        self.urlAtPause = urlAtPause
        self.sessionEpoch = sessionEpoch
        self.expiresAt = expiresAt
        self.handoff = handoff
    }
}

/// User-level SSE / Sync event payload for `browser_handoff_updated` (`shared/protocol/sync.go`).
public struct BrowserHandoffUpdatedEventData: Sendable, Codable, Equatable {
    public let botID: String
    public let handoffID: String?
    public let messageID: String
    public let handoff: BrowserHandoffDTO

    enum CodingKeys: String, CodingKey {
        case botID = "bot_id"
        case handoffID = "handoff_id"
        case messageID = "message_id"
        case handoff
    }

    public init(botID: String, handoffID: String? = nil, messageID: String, handoff: BrowserHandoffDTO) {
        self.botID = botID
        self.handoffID = handoffID
        self.messageID = messageID
        self.handoff = handoff
    }
}
