import Foundation

/// Deterministic row identity for chat messages so optimistic local messages and their
/// server-confirmed replacements share the exact same stable identity without UI flicker.
public enum RowKeys {
    /// Returns the canonical stable key for a message:
    /// non-empty trimmed `clientMsgID` if present, otherwise `id`.
    public static func key(for message: MessageDTO) -> String {
        if let clientMsgID = message.clientMsgID?.trimmingCharacters(in: .whitespacesAndNewlines),
           !clientMsgID.isEmpty {
            return "c:\(clientMsgID)"
        }
        return "s:\(message.id)"
    }

    /// Returns the canonical stable key for a raw `clientMsgID`.
    public static func clientKey(_ clientMsgID: String) -> String {
        "c:\(clientMsgID.trimmingCharacters(in: .whitespacesAndNewlines))"
    }

    /// Returns the canonical stable key for a raw server message `id`.
    public static func serverKey(_ messageID: String) -> String {
        "s:\(messageID)"
    }

    /// Wraps messages with guaranteed-unique stable `rowKey` values and stripped `<fairy_status>` display content.
    public static func keyed(_ messages: [MessageDTO]) -> [KeyedMessage] {
        var seen: [String: Int] = [:]
        var result: [KeyedMessage] = []
        result.reserveCapacity(messages.count)

        for message in messages {
            let baseKey = key(for: message)
            let count = seen[baseKey, default: 0]
            seen[baseKey] = count + 1
            let uniqueKey = count == 0 ? baseKey : "\(baseKey)#\(count)"
            let parsed = FairyStatusParser.parse(message.content)
            result.append(
                KeyedMessage(
                    id: uniqueKey,
                    message: message,
                    displayContent: parsed.displayContent,
                    statusText: parsed.statusText
                )
            )
        }
        return result
    }
}

/// Render-ready message wrapper with stable `Identifiable.id` and parsed status text.
public struct KeyedMessage: Sendable, Equatable, Identifiable {
    public let id: String
    public let message: MessageDTO
    public let displayContent: String
    public let statusText: String?

    public init(
        id: String,
        message: MessageDTO,
        displayContent: String,
        statusText: String? = nil
    ) {
        self.id = id
        self.message = message
        self.displayContent = displayContent
        self.statusText = statusText
    }
}

/// Extracts and strips `<fairy_status>...</fairy_status>` tags from assistant messages,
/// including partial/unclosed tags during SSE streaming so raw XML markers never leak to the UI.
public enum FairyStatusParser {
    public struct Result: Sendable, Equatable {
        public let displayContent: String
        public let statusText: String?

        public init(displayContent: String, statusText: String?) {
            self.displayContent = displayContent
            self.statusText = statusText
        }
    }

    private static let openTag = "<fairy_status>"
    private static let closeTag = "</fairy_status>"

    public static func parse(_ raw: String) -> Result {
        guard raw.contains("<") else {
            return Result(displayContent: raw, statusText: nil)
        }

        var output = ""
        var latestStatus: String?
        var cursor = raw.startIndex

        while cursor < raw.endIndex {
            if let openRange = raw.range(of: openTag, range: cursor..<raw.endIndex) {
                output.append(contentsOf: raw[cursor..<openRange.lowerBound])
                if let closeRange = raw.range(of: closeTag, range: openRange.upperBound..<raw.endIndex) {
                    let inner = raw[openRange.upperBound..<closeRange.lowerBound]
                        .trimmingCharacters(in: .whitespacesAndNewlines)
                    if !inner.isEmpty {
                        latestStatus = inner
                    }
                    cursor = closeRange.upperBound
                    // Collapse a single trailing newline left behind right after the status tag.
                    if cursor < raw.endIndex, raw[cursor] == "\n", output.isEmpty {
                        cursor = raw.index(after: cursor)
                    }
                } else {
                    // Unclosed streaming `<fairy_status>...` tag: treat remainder as live status and hide tag.
                    let partial = raw[openRange.upperBound..<raw.endIndex]
                        .trimmingCharacters(in: .whitespacesAndNewlines)
                    if !partial.isEmpty {
                        latestStatus = partial
                    }
                    cursor = raw.endIndex
                }
            } else {
                // Check for partial trailing `<fairy_status` prefix cut mid-tag during streaming.
                let tail = raw[cursor..<raw.endIndex]
                if let ltIndex = tail.lastIndex(of: "<") {
                    let candidate = String(tail[ltIndex..<tail.endIndex])
                    if openTag.hasPrefix(candidate) {
                        output.append(contentsOf: tail[tail.startIndex..<ltIndex])
                        cursor = raw.endIndex
                        break
                    }
                }
                output.append(contentsOf: tail)
                cursor = raw.endIndex
            }
        }

        let cleaned = output.trimmingCharacters(in: CharacterSet(charactersIn: "\n"))
        return Result(displayContent: cleaned, statusText: latestStatus)
    }
}

/// Formatter for V2.16+ `role == .systemEvent` messages (`schedule_changed` & `email_automation_changed`).
public enum SystemEventFormatter {
    public static func systemImageName(for message: MessageDTO) -> String {
        if message.role == .systemEvent, message.systemEvent?.type == .emailAutomationChanged {
            return "envelope"
        }
        return "clock"
    }

    public static func displayText(for message: MessageDTO, locale: String? = nil) -> String {
        guard message.role == .systemEvent, let event = message.systemEvent else {
            return message.content
        }
        let title = (event.title?.trimmingCharacters(in: .whitespacesAndNewlines)).flatMap { $0.isEmpty ? nil : $0 }
        switch event.type {
        case .scheduleChanged:
            switch event.action {
            case .created:
                if let title {
                    return FairyL10n.string("system_event.schedule.created", locale: locale, args: ["title": title])
                }
                return FairyL10n.string("system_event.schedule.created_untitled", locale: locale)
            case .updated:
                if let title {
                    return FairyL10n.string("system_event.schedule.updated", locale: locale, args: ["title": title])
                }
                return FairyL10n.string("system_event.schedule.updated_untitled", locale: locale)
            case .deleted:
                if let title {
                    return FairyL10n.string("system_event.schedule.deleted", locale: locale, args: ["title": title])
                }
                return FairyL10n.string("system_event.schedule.deleted_untitled", locale: locale)
            case .paused, .resumed, .unknown, nil:
                return message.content.isEmpty
                    ? FairyL10n.string("system_event.schedule.changed_fallback", locale: locale)
                    : message.content
            }
        case .emailAutomationChanged:
            let reason = (event.reason ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            switch event.action {
            case .created:
                if let title {
                    return FairyL10n.string("system_event.email_automation.created", locale: locale, args: ["title": title])
                }
                return FairyL10n.string("system_event.email_automation.created_untitled", locale: locale)
            case .updated:
                if let title {
                    return FairyL10n.string("system_event.email_automation.updated", locale: locale, args: ["title": title])
                }
                return FairyL10n.string("system_event.email_automation.updated_untitled", locale: locale)
            case .deleted:
                if let title {
                    return FairyL10n.string("system_event.email_automation.deleted", locale: locale, args: ["title": title])
                }
                return FairyL10n.string("system_event.email_automation.deleted_untitled", locale: locale)
            case .resumed:
                if let title {
                    return FairyL10n.string("system_event.email_automation.resumed", locale: locale, args: ["title": title])
                }
                return FairyL10n.string("system_event.email_automation.resumed_untitled", locale: locale)
            case .paused:
                switch reason {
                case "unread_spend_guard":
                    if let title {
                        return FairyL10n.string("system_event.email_automation.paused_unread", locale: locale, args: ["title": title])
                    }
                    return FairyL10n.string("system_event.email_automation.paused_unread_untitled", locale: locale)
                case "consecutive_failures":
                    if let title {
                        return FairyL10n.string("system_event.email_automation.paused_failures", locale: locale, args: ["title": title])
                    }
                    return FairyL10n.string("system_event.email_automation.paused_failures_untitled", locale: locale)
                case "account_error":
                    if let title {
                        return FairyL10n.string("system_event.email_automation.paused_account", locale: locale, args: ["title": title])
                    }
                    return FairyL10n.string("system_event.email_automation.paused_account_untitled", locale: locale)
                default:
                    if let title {
                        return FairyL10n.string("system_event.email_automation.paused_manual", locale: locale, args: ["title": title])
                    }
                    return FairyL10n.string("system_event.email_automation.paused_manual_untitled", locale: locale)
                }
            case .unknown, nil:
                return message.content.isEmpty
                    ? FairyL10n.string("system_event.email_automation.changed_fallback", locale: locale)
                    : message.content
            }
        case .unknown:
            return message.content
        }
    }
}
