import Foundation

/// Validated navigation target derived from custom URL schemes (`fairy://`) or APNs push taps.
public enum DeepLinkRoute: Sendable, Equatable {
    case oauthCallback(OAuthCallbackResult)
    case shareBatch(batchID: String)
    case botChat(botID: String, messageID: String?)
    case botApproval(botID: String, approvalID: String, messageID: String?)
    case botQuestion(botID: String, questionID: String, messageID: String?)
    case botBrowserHandoff(botID: String, handoffID: String, messageID: String?)
}

/// Strict router for `fairy://` deep links and APNs push notifications.
public enum DeepLinkRouter {
    /// Routes a deep-link URL. Strictly requires `fairy://` scheme with no userinfo, port, or fragment,
    /// and validates parameters against path traversal and injection attacks.
    public static func route(url: URL) -> DeepLinkRoute? {
        guard let components = URLComponents(url: url, resolvingAgainstBaseURL: false) else {
            return nil
        }
        guard components.user == nil,
              components.password == nil,
              components.port == nil,
              components.fragment == nil else {
            return nil
        }
        guard let scheme = components.scheme?.lowercased(), scheme == "fairy" else {
            return nil
        }

        let host = (components.host ?? "").lowercased()
        let pathComponents = url.pathComponents.filter { $0 != "/" }
        let queryItems = components.queryItems ?? []

        switch host {
        case "oauth":
            if let callback = OAuthCallbackParser.parse(url: url) {
                return .oauthCallback(callback)
            }
            return nil

        case "share":
            guard components.path.isEmpty,
                  let rawBatch = queryItems.first(where: { $0.name == "batch" })?.value,
                  let validBatchID = try? ShareInbox.validateBatchID(rawBatch) else {
                return nil
            }
            return .shareBatch(batchID: validBatchID)

        case "bot":
            guard pathComponents.count == 1,
                  !components.path.hasSuffix("/"),
                  let botID = sanitizeIdentifier(pathComponents[0]) else {
                return nil
            }
            let messageID = queryItems.first(where: { $0.name == "message_id" })?.value.flatMap(sanitizeIdentifier)
            if let approvalID = queryItems.first(where: { $0.name == "approval_id" })?.value.flatMap(sanitizeIdentifier) {
                return .botApproval(botID: botID, approvalID: approvalID, messageID: messageID)
            }
            if let questionID = queryItems.first(where: { $0.name == "question_id" })?.value.flatMap(sanitizeIdentifier) {
                return .botQuestion(botID: botID, questionID: questionID, messageID: messageID)
            }
            if let handoffID = queryItems.first(where: { $0.name == "handoff_id" })?.value.flatMap(sanitizeIdentifier) {
                return .botBrowserHandoff(botID: botID, handoffID: handoffID, messageID: messageID)
            }
            return .botChat(botID: botID, messageID: messageID)

        default:
            return nil
        }
    }

    /// Routes an APNs `FairyPushPayload` tap to the exact conversation / approval / question target.
    public static func route(pushPayload: FairyPushPayload) -> DeepLinkRoute {
        switch pushPayload.eventType {
        case .approvalRequired:
            if let approvalID = pushPayload.approvalID, !approvalID.isEmpty {
                return .botApproval(botID: pushPayload.botID, approvalID: approvalID, messageID: pushPayload.messageID)
            }
            return .botChat(botID: pushPayload.botID, messageID: pushPayload.messageID)

        case .questionRequired:
            if let questionID = pushPayload.questionID, !questionID.isEmpty {
                return .botQuestion(botID: pushPayload.botID, questionID: questionID, messageID: pushPayload.messageID)
            }
            return .botChat(botID: pushPayload.botID, messageID: pushPayload.messageID)

        case .browserHandoffRequired:
            if let handoffID = pushPayload.handoffID, !handoffID.isEmpty {
                return .botBrowserHandoff(botID: pushPayload.botID, handoffID: handoffID, messageID: pushPayload.messageID)
            }
            return .botChat(botID: pushPayload.botID, messageID: pushPayload.messageID)

        case .runFinished, .scheduleTriggered:
            return .botChat(botID: pushPayload.botID, messageID: pushPayload.messageID)
        }
    }

    private static func sanitizeIdentifier(_ raw: String) -> String? {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty,
              trimmed.count <= 128,
              !trimmed.contains(".."),
              !trimmed.contains("/"),
              !trimmed.contains("\\"),
              trimmed.unicodeScalars.allSatisfy({ $0.value >= 0x21 && $0.value < 0x7F }) else {
            return nil
        }
        return trimmed
    }
}
