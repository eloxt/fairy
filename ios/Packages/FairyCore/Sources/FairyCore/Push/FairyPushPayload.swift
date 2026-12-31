import Foundation

/// Aligns 1:1 with `shared/protocol/push.go` APNs `fairy.event_type` values.
public enum FairyPushEventType: String, Sendable, Codable, Equatable, Hashable {
    case runFinished = "run_finished"
    case approvalRequired = "approval_required"
    case questionRequired = "question_required"
    case scheduleTriggered = "schedule_triggered"
    case browserHandoffRequired = "browser_handoff_required"
}

/// Parsed APNs remote notification payload for Fairy iOS.
public struct FairyPushPayload: Sendable, Codable, Equatable {
    public let eventType: FairyPushEventType
    public let botID: String
    public let messageID: String?
    public let approvalID: String?
    public let questionID: String?
    public let handoffID: String?
    public let handoffKind: BrowserHandoffKind?
    public let title: String?
    public let body: String?
    public let badge: Int?

    public init(
        eventType: FairyPushEventType,
        botID: String,
        messageID: String? = nil,
        approvalID: String? = nil,
        questionID: String? = nil,
        handoffID: String? = nil,
        handoffKind: BrowserHandoffKind? = nil,
        title: String? = nil,
        body: String? = nil,
        badge: Int? = nil
    ) {
        self.eventType = eventType
        self.botID = botID
        self.messageID = messageID
        self.approvalID = approvalID
        self.questionID = questionID
        self.handoffID = handoffID
        self.handoffKind = handoffKind
        self.title = title
        self.body = body
        self.badge = badge
    }

    /// Parses raw APNs JSON bytes (`{ "aps": ..., "fairy": { ... } }`).
    public static func parse(apnsJSONData: Data) -> FairyPushPayload? {
        guard let root = try? FairyJSON.decoder.decode(JSONValue.self, from: apnsJSONData),
              case .object(let dict) = root else {
            return nil
        }
        return parse(userInfo: dict)
    }

    /// Parses a `JSONValue`-typed APNs `userInfo` dictionary.
    public static func parse(userInfo: [String: JSONValue]) -> FairyPushPayload? {
        guard case .object(let fairy) = userInfo["fairy"],
              let eventTypeRaw = fairy["event_type"]?.stringValue,
              let eventType = FairyPushEventType(rawValue: eventTypeRaw),
              let botID = fairy["bot_id"]?.stringValue?.trimmingCharacters(in: .whitespacesAndNewlines),
              !botID.isEmpty else {
            return nil
        }

        let messageID = nonEmpty(fairy["message_id"]?.stringValue)
        let approvalID = nonEmpty(fairy["approval_id"]?.stringValue)
        let questionID = nonEmpty(fairy["question_id"]?.stringValue)
        let handoffID = nonEmpty(fairy["handoff_id"]?.stringValue)
        let handoffKind = nonEmpty(fairy["handoff_kind"]?.stringValue).map { BrowserHandoffKind(wireValue: $0) }

        var title: String?
        var body: String?
        var badge: Int?

        if case .object(let aps) = userInfo["aps"] {
            if let badgeInt = aps["badge"]?.intValue {
                badge = badgeInt
            }
            if case .string(let alertStr) = aps["alert"] {
                body = alertStr
            } else if case .object(let alertObj) = aps["alert"] {
                title = nonEmpty(alertObj["title"]?.stringValue)
                body = nonEmpty(alertObj["body"]?.stringValue)
            }
        }

        return FairyPushPayload(
            eventType: eventType,
            botID: botID,
            messageID: messageID,
            approvalID: approvalID,
            questionID: questionID,
            handoffID: handoffID,
            handoffKind: handoffKind,
            title: title,
            body: body,
            badge: badge
        )
    }

    private static func nonEmpty(_ raw: String?) -> String? {
        guard let trimmed = raw?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else {
            return nil
        }
        return trimmed
    }
}
