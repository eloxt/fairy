import FairyCore
import Foundation

// MARK: - Wire Protocol Constants & Headers

/// HTTP headers and frame limits for `/v1/client-tools/ws`, aligned 1:1 with
/// `shared/protocol/client_tools.go` and `server/internal/clienttools/hub.go`.
public enum ClientToolsProtocolConstants {
    public static let wsEndpointPath = "/v1/client-tools/ws"
    public static let headerAuthorization = "Authorization"
    public static let headerClientInstanceID = "X-Fairy-Client-Instance-ID"
    public static let headerAcceptLanguage = "Accept-Language"
    public static let headerOrigin = "Origin"

    public static let maxMessageSizeBytes = 4 * 1024 * 1024
    public static let maxOutboundPayloadBytes = maxMessageSizeBytes - 4 * 1024
    public static let defaultHeartbeatIntervalSeconds: TimeInterval = 45
    public static let defaultPingTimeoutSeconds: TimeInterval = 10
    public static let defaultPresenceTTLSeconds: TimeInterval = 90
    public static let defaultOutboundQueueCapacity = 64
    public static let defaultCallDedupeTTLSeconds: TimeInterval = 300
    public static let defaultPreCancelTTLSeconds: TimeInterval = 60
    public static let maxAuthorizedDirAliases = 32
    public static let maxAliasRunes = 64
    public static let maxDeviceNameRunes = 64
}

// MARK: - 9 WebSocket Frame Types

/// Application-level message types exchanged over `GET /v1/client-tools/ws`.
public enum ClientToolsWSMessageType: FairyWireEnum {
    case hello
    case helloAck
    case capabilitiesUpdate
    case heartbeat
    case heartbeatAck
    case toolInvoke
    case toolProgress
    case toolResult
    case toolCancel
    case browserSessionEvent
    case browserQRRequest
    case browserQRResponse
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "hello": self = .hello
        case "hello_ack": self = .helloAck
        case "capabilities_update": self = .capabilitiesUpdate
        case "heartbeat": self = .heartbeat
        case "heartbeat_ack": self = .heartbeatAck
        case "tool_invoke": self = .toolInvoke
        case "tool_progress": self = .toolProgress
        case "tool_result": self = .toolResult
        case "tool_cancel": self = .toolCancel
        case "browser_session_event": self = .browserSessionEvent
        case "browser_qr_request": self = .browserQRRequest
        case "browser_qr_response": self = .browserQRResponse
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .hello: return "hello"
        case .helloAck: return "hello_ack"
        case .capabilitiesUpdate: return "capabilities_update"
        case .heartbeat: return "heartbeat"
        case .heartbeatAck: return "heartbeat_ack"
        case .toolInvoke: return "tool_invoke"
        case .toolProgress: return "tool_progress"
        case .toolResult: return "tool_result"
        case .toolCancel: return "tool_cancel"
        case .browserSessionEvent: return "browser_session_event"
        case .browserQRRequest: return "browser_qr_request"
        case .browserQRResponse: return "browser_qr_response"
        case .unknown(let value): return value
        }
    }

    /// Critical frames are never dropped in favor of non-critical `tool_progress` frames
    /// when the bounded 64-frame outbound queue reaches capacity.
    public var isProgressFrame: Bool {
        self == .toolProgress
    }
}

// MARK: - Envelope

/// JSON frame envelope exchanged over `/v1/client-tools/ws` (`WSClientEnvelope`).
public struct ClientToolsWSEnvelope: Sendable, Codable, Equatable {
    public let type: ClientToolsWSMessageType
    public let callID: String?
    public let timestamp: Date?
    public let payload: JSONValue?

    enum CodingKeys: String, CodingKey {
        case type
        case callID = "call_id"
        case timestamp
        case payload
    }

    public init(
        type: ClientToolsWSMessageType,
        callID: String? = nil,
        timestamp: Date? = Date(),
        payload: JSONValue? = nil
    ) {
        self.type = type
        self.callID = callID?.isEmpty == true ? nil : callID
        self.timestamp = timestamp
        self.payload = payload
    }

    public func decodePayload<T: Decodable>(_ targetType: T.Type) throws -> T {
        guard let payload else {
            throw DecodingError.valueNotFound(
                targetType,
                DecodingError.Context(
                    codingPath: [CodingKeys.payload],
                    debugDescription: "Missing payload in WS envelope of type \(type.rawValue)"
                )
            )
        }
        return try payload.decode(targetType)
    }

    public static func encode<P: Encodable>(
        type: ClientToolsWSMessageType,
        callID: String? = nil,
        timestamp: Date? = Date(),
        payload: P?
    ) throws -> Data {
        let jsonPayload: JSONValue?
        if let payload {
            let encoded = try FairyJSON.encoder.encode(payload)
            jsonPayload = try FairyJSON.decoder.decode(JSONValue.self, from: encoded)
        } else {
            jsonPayload = nil
        }
        let envelope = ClientToolsWSEnvelope(
            type: type,
            callID: callID,
            timestamp: timestamp,
            payload: jsonPayload
        )
        return try FairyJSON.encoder.encode(envelope)
    }

    public static func decode(from data: Data) throws -> ClientToolsWSEnvelope {
        try FairyJSON.decoder.decode(ClientToolsWSEnvelope.self, from: data)
    }
}

// MARK: - Zero-Privacy Capability Manifest

/// Zero-privacy capability manifest aligned byte-for-byte with Go `protocol.ClientCapabilitiesDTO`.
/// Never contains home directories, drive letters, or absolute filesystem paths.
public struct ClientCapabilitiesDTO: Sendable, Codable, Equatable {
    public var instanceID: String
    public var deviceName: String
    public var platform: String
    public var appVersion: String
    public var permissionMode: ClientPermissionMode
    public var confirmHighRiskShell: Bool

    public var uiRich: Bool
    public var askUserQuestion: Bool
    public var todoWrite: Bool
    public var screenCapture: Bool
    public var clipboardRead: Bool
    public var clipboardWrite: Bool
    public var openResource: Bool
    public var fileRead: Bool
    public var fileWrite: Bool
    public var shellExec: Bool
    public var browserAutomation: Bool
    public var browserEngine: String?
    public var browserMode: String?
    public var browserRuntimeInstalled: Bool
    public var browserRuntimeVersion: String?

    public var authorizedDirCount: Int
    public var authorizedDirAliases: [String]

    enum CodingKeys: String, CodingKey {
        case instanceID = "instance_id"
        case deviceName = "device_name"
        case platform
        case appVersion = "app_version"
        case permissionMode = "permission_mode"
        case confirmHighRiskShell = "confirm_high_risk_shell"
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
        case authorizedDirCount = "authorized_dir_count"
        case authorizedDirAliases = "authorized_dir_aliases"
    }

    public init(
        instanceID: String = "",
        deviceName: String = "Mac",
        platform: String = "macos",
        appVersion: String = "4.0.0",
        permissionMode: ClientPermissionMode = .tiered,
        confirmHighRiskShell: Bool = true,
        uiRich: Bool = true,
        askUserQuestion: Bool = true,
        todoWrite: Bool = false,
        screenCapture: Bool = false,
        clipboardRead: Bool = false,
        clipboardWrite: Bool = false,
        openResource: Bool = false,
        fileRead: Bool = false,
        fileWrite: Bool = false,
        shellExec: Bool = false,
        browserAutomation: Bool = false,
        browserEngine: String? = nil,
        browserMode: String? = nil,
        browserRuntimeInstalled: Bool = false,
        browserRuntimeVersion: String? = nil,
        authorizedDirCount: Int = 0,
        authorizedDirAliases: [String] = []
    ) {
        self.instanceID = instanceID
        self.deviceName = deviceName
        self.platform = platform
        self.appVersion = appVersion
        self.permissionMode = permissionMode
        self.confirmHighRiskShell = confirmHighRiskShell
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
        self.authorizedDirCount = authorizedDirCount
        self.authorizedDirAliases = authorizedDirAliases
    }

    public init(from decoder: any Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.instanceID = try c.decodeIfPresent(String.self, forKey: .instanceID) ?? ""
        self.deviceName = try c.decodeIfPresent(String.self, forKey: .deviceName) ?? ""
        self.platform = try c.decodeIfPresent(String.self, forKey: .platform) ?? "macos"
        self.appVersion = try c.decodeIfPresent(String.self, forKey: .appVersion) ?? ""
        self.permissionMode = try c.decodeIfPresent(ClientPermissionMode.self, forKey: .permissionMode) ?? .tiered
        self.confirmHighRiskShell = try c.decodeIfPresent(Bool.self, forKey: .confirmHighRiskShell) ?? false
        self.uiRich = try c.decodeIfPresent(Bool.self, forKey: .uiRich) ?? false
        self.askUserQuestion = try c.decodeIfPresent(Bool.self, forKey: .askUserQuestion) ?? false
        self.todoWrite = try c.decodeIfPresent(Bool.self, forKey: .todoWrite) ?? false
        self.screenCapture = try c.decodeIfPresent(Bool.self, forKey: .screenCapture) ?? false
        self.clipboardRead = try c.decodeIfPresent(Bool.self, forKey: .clipboardRead) ?? false
        self.clipboardWrite = try c.decodeIfPresent(Bool.self, forKey: .clipboardWrite) ?? false
        self.openResource = try c.decodeIfPresent(Bool.self, forKey: .openResource) ?? false
        self.fileRead = try c.decodeIfPresent(Bool.self, forKey: .fileRead) ?? false
        self.fileWrite = try c.decodeIfPresent(Bool.self, forKey: .fileWrite) ?? false
        self.shellExec = try c.decodeIfPresent(Bool.self, forKey: .shellExec) ?? false
        self.browserAutomation = try c.decodeIfPresent(Bool.self, forKey: .browserAutomation) ?? false
        self.browserEngine = try c.decodeIfPresent(String.self, forKey: .browserEngine)
        self.browserMode = try c.decodeIfPresent(String.self, forKey: .browserMode)
        self.browserRuntimeInstalled = try c.decodeIfPresent(Bool.self, forKey: .browserRuntimeInstalled) ?? false
        self.browserRuntimeVersion = try c.decodeIfPresent(String.self, forKey: .browserRuntimeVersion)
        self.authorizedDirCount = try c.decodeIfPresent(Int.self, forKey: .authorizedDirCount) ?? 0
        self.authorizedDirAliases = try c.decodeIfPresent([String].self, forKey: .authorizedDirAliases) ?? []
    }

    public func encode(to encoder: any Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        if !instanceID.isEmpty { try c.encode(instanceID, forKey: .instanceID) }
        if !deviceName.isEmpty { try c.encode(deviceName, forKey: .deviceName) }
        if !platform.isEmpty { try c.encode(platform, forKey: .platform) }
        if !appVersion.isEmpty { try c.encode(appVersion, forKey: .appVersion) }
        try c.encode(permissionMode, forKey: .permissionMode)
        if confirmHighRiskShell { try c.encode(confirmHighRiskShell, forKey: .confirmHighRiskShell) }
        if uiRich { try c.encode(uiRich, forKey: .uiRich) }
        if askUserQuestion { try c.encode(askUserQuestion, forKey: .askUserQuestion) }
        if todoWrite { try c.encode(todoWrite, forKey: .todoWrite) }
        if screenCapture { try c.encode(screenCapture, forKey: .screenCapture) }
        if clipboardRead { try c.encode(clipboardRead, forKey: .clipboardRead) }
        if clipboardWrite { try c.encode(clipboardWrite, forKey: .clipboardWrite) }
        if openResource { try c.encode(openResource, forKey: .openResource) }
        if fileRead { try c.encode(fileRead, forKey: .fileRead) }
        if fileWrite { try c.encode(fileWrite, forKey: .fileWrite) }
        if shellExec { try c.encode(shellExec, forKey: .shellExec) }
        if browserAutomation { try c.encode(browserAutomation, forKey: .browserAutomation) }
        if let browserEngine, !browserEngine.isEmpty { try c.encode(browserEngine, forKey: .browserEngine) }
        if let browserMode, !browserMode.isEmpty { try c.encode(browserMode, forKey: .browserMode) }
        if browserRuntimeInstalled { try c.encode(browserRuntimeInstalled, forKey: .browserRuntimeInstalled) }
        if let browserRuntimeVersion, !browserRuntimeVersion.isEmpty {
            try c.encode(browserRuntimeVersion, forKey: .browserRuntimeVersion)
        }
        if authorizedDirCount > 0 { try c.encode(authorizedDirCount, forKey: .authorizedDirCount) }
        if !authorizedDirAliases.isEmpty { try c.encode(authorizedDirAliases, forKey: .authorizedDirAliases) }
    }
}

// MARK: - Handshake, Heartbeat, and Tool Frame Payloads

public struct WSHelloPayload: Sendable, Codable, Equatable {
    public let capabilities: ClientCapabilitiesDTO

    public init(capabilities: ClientCapabilitiesDTO) {
        self.capabilities = capabilities
    }
}

public struct WSHelloAckPayload: Sendable, Codable, Equatable {
    public let instanceID: String
    public let serverTime: Date?
    public let heartbeatIntervalSeconds: Int
    public let presenceTTLSeconds: Int

    enum CodingKeys: String, CodingKey {
        case instanceID = "instance_id"
        case serverTime = "server_time"
        case heartbeatIntervalSeconds = "heartbeat_interval_seconds"
        case presenceTTLSeconds = "presence_ttl_seconds"
    }

    public init(
        instanceID: String,
        serverTime: Date? = nil,
        heartbeatIntervalSeconds: Int = 45,
        presenceTTLSeconds: Int = 90
    ) {
        self.instanceID = instanceID
        self.serverTime = serverTime
        self.heartbeatIntervalSeconds = heartbeatIntervalSeconds
        self.presenceTTLSeconds = presenceTTLSeconds
    }

    public init(from decoder: any Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.instanceID = try c.decodeIfPresent(String.self, forKey: .instanceID) ?? ""
        self.serverTime = try c.decodeIfPresent(Date.self, forKey: .serverTime)
        self.heartbeatIntervalSeconds = try c.decodeIfPresent(Int.self, forKey: .heartbeatIntervalSeconds) ?? 45
        self.presenceTTLSeconds = try c.decodeIfPresent(Int.self, forKey: .presenceTTLSeconds) ?? 90
    }
}

public struct WSHeartbeatPayload: Sendable, Codable, Equatable {
    public let capabilities: ClientCapabilitiesDTO?

    public init(capabilities: ClientCapabilitiesDTO? = nil) {
        self.capabilities = capabilities
    }
}

public struct WSHeartbeatAckPayload: Sendable, Codable, Equatable {
    public let serverTime: Date?

    enum CodingKeys: String, CodingKey {
        case serverTime = "server_time"
    }

    public init(serverTime: Date? = nil) {
        self.serverTime = serverTime
    }
}

public enum WSToolInvokeMode: String, Sendable, Codable, Equatable {
    case standard = ""
    case dryRunDiff = "dry_run_diff"
    case commit = "commit"
}

public struct WSToolInvokePayload: Sendable, Codable, Equatable {
    public let callID: String
    public let approvalID: String?
    public let approvalToken: String?
    public let botID: String?
    public let runID: String?
    public let toolName: String
    public let mode: String?
    public let expectedHash: String?
    public let arguments: JSONValue?
    public let timeoutMs: Int?
    public let permissionMode: ClientPermissionMode?
    public let sessionEpoch: Int?

    enum CodingKeys: String, CodingKey {
        case callID = "call_id"
        case approvalID = "approval_id"
        case approvalToken = "approval_token"
        case botID = "bot_id"
        case runID = "run_id"
        case toolName = "tool_name"
        case mode
        case expectedHash = "expected_hash"
        case arguments
        case timeoutMs = "timeout_ms"
        case permissionMode = "permission_mode"
        case sessionEpoch = "session_epoch"
    }

    public init(
        callID: String,
        approvalID: String? = nil,
        approvalToken: String? = nil,
        botID: String? = nil,
        runID: String? = nil,
        toolName: String,
        mode: String? = nil,
        expectedHash: String? = nil,
        arguments: JSONValue? = nil,
        timeoutMs: Int? = nil,
        permissionMode: ClientPermissionMode? = nil,
        sessionEpoch: Int? = nil
    ) {
        self.callID = callID
        self.approvalID = approvalID
        self.approvalToken = approvalToken
        self.botID = botID
        self.runID = runID
        self.toolName = toolName
        self.mode = mode
        self.expectedHash = expectedHash
        self.arguments = arguments
        self.timeoutMs = timeoutMs
        self.permissionMode = permissionMode
        self.sessionEpoch = sessionEpoch
    }

    public init(from decoder: any Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.callID = try c.decodeIfPresent(String.self, forKey: .callID) ?? ""
        self.approvalID = try c.decodeIfPresent(String.self, forKey: .approvalID)
        self.approvalToken = try c.decodeIfPresent(String.self, forKey: .approvalToken)
        self.botID = try c.decodeIfPresent(String.self, forKey: .botID)
        self.runID = try c.decodeIfPresent(String.self, forKey: .runID)
        self.toolName = try c.decodeIfPresent(String.self, forKey: .toolName) ?? ""
        self.mode = try c.decodeIfPresent(String.self, forKey: .mode)
        self.expectedHash = try c.decodeIfPresent(String.self, forKey: .expectedHash)
        self.arguments = try c.decodeIfPresent(JSONValue.self, forKey: .arguments)
        self.timeoutMs = try c.decodeIfPresent(Int.self, forKey: .timeoutMs)
        self.permissionMode = try c.decodeIfPresent(ClientPermissionMode.self, forKey: .permissionMode)
        self.sessionEpoch = try c.decodeIfPresent(Int.self, forKey: .sessionEpoch)
    }

    /// Resolves the authoritative browser `session_epoch` from the top-level WS invoke field
    /// first, falling back to `arguments["session_epoch"]` when present.
    public var effectiveSessionEpoch: Int? {
        if let sessionEpoch {
            return sessionEpoch
        }
        if let argEpoch = arguments?["session_epoch"]?.intValue {
            return Int(argEpoch)
        }
        return nil
    }

    public var isDryRunDiff: Bool {
        mode?.trimmingCharacters(in: .whitespacesAndNewlines) == WSToolInvokeMode.dryRunDiff.rawValue
    }

    public func decodeArguments<T: Decodable>(_ type: T.Type) throws -> T {
        guard let arguments else {
            return try FairyJSON.decoder.decode(type, from: Data("{}".utf8))
        }
        return try arguments.decode(type)
    }
}

public struct WSToolProgressPayload: Sendable, Codable, Equatable {
    public let callID: String
    public let approvalID: String?
    public let toolName: String?
    public let status: String?
    public let message: String?
    public let outputTail: String?
    public let elapsedMs: Int64?
    public let percent: Int?

    enum CodingKeys: String, CodingKey {
        case callID = "call_id"
        case approvalID = "approval_id"
        case toolName = "tool_name"
        case status
        case message
        case outputTail = "output_tail"
        case elapsedMs = "elapsed_ms"
        case percent
    }

    public init(
        callID: String,
        approvalID: String? = nil,
        toolName: String? = nil,
        status: String? = nil,
        message: String? = nil,
        outputTail: String? = nil,
        elapsedMs: Int64? = nil,
        percent: Int? = nil
    ) {
        self.callID = callID
        self.approvalID = approvalID?.isEmpty == true ? nil : approvalID
        self.toolName = toolName?.isEmpty == true ? nil : toolName
        self.status = status?.isEmpty == true ? nil : status
        self.message = message?.isEmpty == true ? nil : message
        self.outputTail = outputTail?.isEmpty == true ? nil : outputTail
        self.elapsedMs = elapsedMs
        self.percent = percent
    }
}

public struct WSToolResultPayload: Sendable, Codable, Equatable {
    public var callID: String
    public var approvalID: String?
    public var toolName: String?
    public var ok: Bool
    public var errorCode: String?
    public var errorMessage: String?
    public var summary: String?
    public var content: String?
    public var mediaType: String?
    public var imageBase64: String?
    public var regionActual: String?
    public var fallbackNote: String?
    public var operationKind: String?
    public var targetRelPath: String?
    public var linesAdded: Int?
    public var linesRemoved: Int?
    public var diffTotalLines: Int?
    public var diffPreview: String?
    public var expectedHash: String?
    public var exitCode: Int?
    public var sessionID: String?
    public var shellRiskTier: String?
    public var outputPreview: String?
    public var outputTruncated: Bool?
    public var revealPath: String?
    public var uiMeta: [String: JSONValue]?
    public var durationMs: Int64?

    enum CodingKeys: String, CodingKey {
        case callID = "call_id"
        case approvalID = "approval_id"
        case toolName = "tool_name"
        case ok
        case errorCode = "error_code"
        case errorMessage = "error_message"
        case summary
        case content
        case mediaType = "media_type"
        case imageBase64 = "image_base64"
        case regionActual = "region_actual"
        case fallbackNote = "fallback_note"
        case operationKind = "operation_kind"
        case targetRelPath = "target_rel_path"
        case linesAdded = "lines_added"
        case linesRemoved = "lines_removed"
        case diffTotalLines = "diff_total_lines"
        case diffPreview = "diff_preview"
        case expectedHash = "expected_hash"
        case exitCode = "exit_code"
        case sessionID = "session_id"
        case shellRiskTier = "shell_risk_tier"
        case outputPreview = "output_preview"
        case outputTruncated = "output_truncated"
        case revealPath = "reveal_path"
        case uiMeta = "ui_meta"
        case durationMs = "duration_ms"
    }

    public init(
        callID: String,
        approvalID: String? = nil,
        toolName: String? = nil,
        ok: Bool,
        errorCode: String? = nil,
        errorMessage: String? = nil,
        summary: String? = nil,
        content: String? = nil,
        mediaType: String? = nil,
        imageBase64: String? = nil,
        regionActual: String? = nil,
        fallbackNote: String? = nil,
        operationKind: String? = nil,
        targetRelPath: String? = nil,
        linesAdded: Int? = nil,
        linesRemoved: Int? = nil,
        diffTotalLines: Int? = nil,
        diffPreview: String? = nil,
        expectedHash: String? = nil,
        exitCode: Int? = nil,
        sessionID: String? = nil,
        shellRiskTier: String? = nil,
        outputPreview: String? = nil,
        outputTruncated: Bool? = nil,
        revealPath: String? = nil,
        uiMeta: [String: JSONValue]? = nil,
        durationMs: Int64? = nil
    ) {
        self.callID = callID
        self.approvalID = approvalID?.isEmpty == true ? nil : approvalID
        self.toolName = toolName?.isEmpty == true ? nil : toolName
        self.ok = ok
        self.errorCode = errorCode?.isEmpty == true ? nil : errorCode
        self.errorMessage = errorMessage?.isEmpty == true ? nil : errorMessage
        self.summary = summary?.isEmpty == true ? nil : summary
        self.content = content
        self.mediaType = mediaType?.isEmpty == true ? nil : mediaType
        self.imageBase64 = imageBase64?.isEmpty == true ? nil : imageBase64
        self.regionActual = regionActual?.isEmpty == true ? nil : regionActual
        self.fallbackNote = fallbackNote?.isEmpty == true ? nil : fallbackNote
        self.operationKind = operationKind?.isEmpty == true ? nil : operationKind
        self.targetRelPath = targetRelPath?.isEmpty == true ? nil : targetRelPath
        self.linesAdded = linesAdded
        self.linesRemoved = linesRemoved
        self.diffTotalLines = diffTotalLines
        self.diffPreview = diffPreview?.isEmpty == true ? nil : diffPreview
        self.expectedHash = expectedHash?.isEmpty == true ? nil : expectedHash
        self.exitCode = exitCode
        self.sessionID = sessionID?.isEmpty == true ? nil : sessionID
        self.shellRiskTier = shellRiskTier?.isEmpty == true ? nil : shellRiskTier
        self.outputPreview = outputPreview?.isEmpty == true ? nil : outputPreview
        self.outputTruncated = outputTruncated == true ? true : nil
        self.revealPath = revealPath?.isEmpty == true ? nil : revealPath
        self.uiMeta = uiMeta?.isEmpty == true ? nil : uiMeta
        self.durationMs = durationMs
    }

    public static func failure(
        for request: WSToolInvokePayload,
        code: String,
        message: String,
        summary: String? = nil,
        uiMeta: [String: JSONValue]? = nil
    ) -> WSToolResultPayload {
        WSToolResultPayload(
            callID: request.callID,
            approvalID: request.approvalID,
            toolName: request.toolName,
            ok: false,
            errorCode: code,
            errorMessage: message,
            summary: summary,
            uiMeta: uiMeta
        )
    }
}

public struct WSToolCancelPayload: Sendable, Codable, Equatable {
    public let callID: String
    public let approvalID: String?
    public let reason: String?

    enum CodingKeys: String, CodingKey {
        case callID = "call_id"
        case approvalID = "approval_id"
        case reason
    }

    public init(callID: String, approvalID: String? = nil, reason: String? = nil) {
        self.callID = callID
        self.approvalID = approvalID?.isEmpty == true ? nil : approvalID
        self.reason = reason?.isEmpty == true ? nil : reason
    }

    public init(from decoder: any Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.callID = try c.decodeIfPresent(String.self, forKey: .callID) ?? ""
        self.approvalID = try c.decodeIfPresent(String.self, forKey: .approvalID)
        self.reason = try c.decodeIfPresent(String.self, forKey: .reason)
    }
}

// MARK: - V4.4 Browser Automation WebSocket Payloads

public enum BrowserSessionEventAction: String, Sendable, Codable, Equatable {
    case epochBumped = "epoch_bumped"
    case humanResumed = "human_resumed"
    case humanCancelled = "human_cancelled"
}

public struct WSBrowserSessionEventPayload: Sendable, Codable, Equatable {
    public let handoffID: String?
    public let sessionEpoch: Int
    public let action: String
    public let currentURL: String?
    public let tabID: String?

    enum CodingKeys: String, CodingKey {
        case handoffID = "handoff_id"
        case sessionEpoch = "session_epoch"
        case action
        case currentURL = "current_url"
        case tabID = "tab_id"
    }

    public init(
        handoffID: String? = nil,
        sessionEpoch: Int,
        action: BrowserSessionEventAction,
        currentURL: String? = nil,
        tabID: String? = nil
    ) {
        self.handoffID = handoffID?.isEmpty == true ? nil : handoffID
        self.sessionEpoch = sessionEpoch
        self.action = action.rawValue
        self.currentURL = currentURL?.isEmpty == true ? nil : currentURL
        self.tabID = tabID?.isEmpty == true ? nil : tabID
    }
}

public struct WSBrowserQRRequestPayload: Sendable, Codable, Equatable {
    public let requestID: String
    public let handoffID: String
    public let tabID: String?
    public let timeoutMs: Int?

    enum CodingKeys: String, CodingKey {
        case requestID = "request_id"
        case handoffID = "handoff_id"
        case tabID = "tab_id"
        case timeoutMs = "timeout_ms"
    }

    public init(requestID: String, handoffID: String, tabID: String? = nil, timeoutMs: Int? = nil) {
        self.requestID = requestID
        self.handoffID = handoffID
        self.tabID = tabID
        self.timeoutMs = timeoutMs
    }

    public init(from decoder: any Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.requestID = try c.decodeIfPresent(String.self, forKey: .requestID) ?? ""
        self.handoffID = try c.decodeIfPresent(String.self, forKey: .handoffID) ?? ""
        self.tabID = try c.decodeIfPresent(String.self, forKey: .tabID)
        self.timeoutMs = try c.decodeIfPresent(Int.self, forKey: .timeoutMs)
    }
}

public struct WSBrowserQRResponsePayload: Sendable, Codable, Equatable {
    public var requestID: String
    public var handoffID: String?
    public var ok: Bool
    public var errorCode: String?
    public var errorMessage: String?
    public var mediaType: String?
    public var imageBase64: String?

    enum CodingKeys: String, CodingKey {
        case requestID = "request_id"
        case handoffID = "handoff_id"
        case ok
        case errorCode = "error_code"
        case errorMessage = "error_message"
        case mediaType = "media_type"
        case imageBase64 = "image_base64"
    }

    public init(
        requestID: String,
        handoffID: String? = nil,
        ok: Bool,
        errorCode: String? = nil,
        errorMessage: String? = nil,
        mediaType: String? = nil,
        imageBase64: String? = nil
    ) {
        self.requestID = requestID
        self.handoffID = handoffID?.isEmpty == true ? nil : handoffID
        self.ok = ok
        self.errorCode = errorCode?.isEmpty == true ? nil : errorCode
        self.errorMessage = errorMessage?.isEmpty == true ? nil : errorMessage
        self.mediaType = mediaType?.isEmpty == true ? nil : mediaType
        self.imageBase64 = imageBase64?.isEmpty == true ? nil : imageBase64
    }
}

// MARK: - Injectable Daemon & Tool Abstractions

public enum ClientToolsWebSocketError: Error, Sendable, Equatable {
    case invalidServerURL(String)
    case invalidInstanceID(String)
    case missingAccessToken
    case unauthorized(statusCode: Int)
    case disconnected(code: Int?, reason: String?)
    case queueFull
    case transportFailure(String)
}

/// Abstracts an active WebSocket connection (`URLSessionWebSocketTask` in production,
/// mock transport in deterministic unit & E2E tests).
public protocol ClientToolsWebSocketConnection: Sendable {
    func receive() async throws -> Data
    func send(_ data: Data) async throws
    func sendPing() async throws
    func close(code: URLSessionWebSocketTask.CloseCode, reason: String?) async
}

/// Establishes WebSocket connections with an explicit `URLRequest` and max frame size.
public protocol ClientToolsWebSocketFactory: Sendable {
    func connect(
        request: URLRequest,
        maximumMessageSize: Int
    ) async throws -> any ClientToolsWebSocketConnection
}

/// Provides and refreshes bearer access tokens (single-flight refresh on HTTP 401).
public protocol ClientToolsTokenProvider: Sendable {
    func currentAccessToken() async throws -> String
    func refreshAccessToken() async throws -> String
}

/// Supplies the current dynamic `Accept-Language` header value (e.g., `"zh-CN"`, `"en"`).
public protocol ClientToolsLanguageProvider: Sendable {
    func acceptLanguageHeader() -> String
}

/// Default dynamic `Accept-Language` provider reading current user preference or system locale.
public struct SystemClientToolsLanguageProvider: ClientToolsLanguageProvider {
    private let resolver: @Sendable () -> String

    public init(resolver: @escaping @Sendable () -> String = {
        let preferred = Locale.preferredLanguages.first ?? "en"
        if preferred.lowercased().hasPrefix("zh") {
            return "zh-CN"
        }
        return "en"
    }) {
        self.resolver = resolver
    }

    public func acceptLanguageHeader() -> String {
        let value = resolver().trimmingCharacters(in: .whitespacesAndNewlines)
        return value.isEmpty ? "en" : value
    }
}

/// Executes dispatched local tool invocations and supports cancellation and shutdown.
public protocol ClientToolsToolExecutor: Sendable {
    func execute(
        _ request: WSToolInvokePayload,
        onProgress: @escaping @Sendable (WSToolProgressPayload) -> Void
    ) async -> WSToolResultPayload

    func cancelCall(callID: String, approvalID: String?) async

    /// Cancels only foreground tool invocations (called on WS disconnect so background
    /// shell sessions survive transient network drops and remain queryable after reconnect).
    func cancelForegroundCalls() async

    /// Terminates all foreground and background tasks/processes (called on explicit shutdown/logout).
    func shutdown() async

    /// Handles an on-demand memory-only login QR capture request from the server.
    func handleBrowserQRRequest(_ request: WSBrowserQRRequestPayload) async -> WSBrowserQRResponsePayload
}

public extension ClientToolsToolExecutor {
    func handleBrowserQRRequest(_ request: WSBrowserQRRequestPayload) async -> WSBrowserQRResponsePayload {
        WSBrowserQRResponsePayload(
            requestID: request.requestID,
            handoffID: request.handoffID,
            ok: false,
            errorCode: "unsupported",
            errorMessage: "Browser QR preview is not available on this executor."
        )
    }
}
