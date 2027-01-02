import CoreGraphics
import Foundation

/// Memory-only snapshot of foreground context captured for QuickChat.
///
/// Intentionally does NOT conform to `Codable` / `Encodable` / `Decodable` to prevent
/// accidental disk persistence. Call `cleared()` immediately after send or dismissal.
public struct EphemeralContextSnapshot: Sendable, Equatable {
    public let appName: String
    public let windowTitle: String
    public let browserURL: String
    public let selectedText: String
    public let selectedTextScalars: Int
    public let selectedTextTruncated: Bool

    /// True when Accessibility permission was unavailable and probing silently degraded to L0.
    public let axDegraded: Bool

    /// Local-only metadata retained for window targeting (never transmitted to cloud).
    public let bundleID: String
    public let pid: pid_t
    public let windowID: CGWindowID

    public init(
        appName: String = "",
        windowTitle: String = "",
        browserURL: String = "",
        selectedText: String = "",
        selectedTextScalars: Int = 0,
        selectedTextTruncated: Bool = false,
        axDegraded: Bool = false,
        bundleID: String = "",
        pid: pid_t = 0,
        windowID: CGWindowID = 0
    ) {
        self.appName = appName
        self.windowTitle = windowTitle
        self.browserURL = browserURL
        self.selectedText = selectedText
        self.selectedTextScalars = selectedTextScalars
        self.selectedTextTruncated = selectedTextTruncated
        self.axDegraded = axDegraded
        self.bundleID = bundleID
        self.pid = pid
        self.windowID = windowID
    }

    /// Empty zeroed snapshot.
    public static let empty = EphemeralContextSnapshot()

    /// Returns a completely cleared snapshot for immediate memory wipe after send/dismiss.
    public func cleared() -> EphemeralContextSnapshot {
        .empty
    }

    public var hasAppChip: Bool {
        !appName.isEmpty
    }

    public var hasSelectedTextChip: Bool {
        !selectedText.isEmpty
    }

    public var isEmpty: Bool {
        appName.isEmpty && windowTitle.isEmpty && browserURL.isEmpty && selectedText.isEmpty
    }
}

/// Deterministic protocol sanitizer enforcing wire-aligned scalar length caps,
/// control-character normalization, and `http`/`https` URL scheme validation on
/// user-initiated QuickChat `ephemeral_context` without mutating user-picked paths,
/// stack traces, URL parameters, or text content.
public enum ContextSanitizer {
    public static let truncatedMiddleMarker = "\n\u{2026}[truncated]\u{2026}\n"

    public static let maxAppNameScalars = 80
    public static let maxWindowTitleScalars = 200
    public static let maxBrowserURLScalars = 512
    public static let maxSelectedTextScalars = 4000
    public static let truncatedHeadScalars = 2000
    public static let truncatedTailScalars = 1800

    /// Sanitizes an application display name to a single line free of control characters
    /// and caps it to `maxAppNameScalars`.
    public static func sanitizeAppName(_ raw: String) -> String {
        let cleaned = normalizeSingleLine(raw)
        guard !cleaned.isEmpty else { return "" }
        return truncatePrefix(cleaned, maxScalars: maxAppNameScalars)
    }

    /// Sanitizes a window title to a single line free of control characters
    /// and caps it to `maxWindowTitleScalars`.
    public static func sanitizeWindowTitle(_ raw: String) -> String {
        let cleaned = normalizeSingleLine(raw)
        guard !cleaned.isEmpty else { return "" }
        return truncatePrefix(cleaned, maxScalars: maxWindowTitleScalars)
    }

    /// Sanitizes a browser URL: strips control characters, retains only valid `http`/`https`
    /// URLs with a non-empty host while preserving query parameters, fragments, and credentials
    /// verbatim, and caps to `maxBrowserURLScalars`.
    public static func sanitizeBrowserURL(_ raw: String) -> String {
        let stripped = stripControlCharacters(raw).trimmingCharacters(in: .whitespacesAndNewlines)
        guard !stripped.isEmpty, var components = URLComponents(string: stripped) else {
            return ""
        }
        guard let scheme = components.scheme?.lowercased(),
              scheme == "http" || scheme == "https",
              let host = components.host?.trimmingCharacters(in: .whitespacesAndNewlines),
              !host.isEmpty
        else {
            return ""
        }

        components.scheme = scheme
        guard let reconstructed = components.string else {
            return ""
        }
        return truncatePrefix(reconstructed, maxScalars: maxBrowserURLScalars)
    }

    /// Normalizes line endings and strips disallowed control characters from selected text,
    /// applying head+tail truncation (`2000 + "\n…[truncated]…\n" + 1800`) whenever the
    /// normalized text exceeds `4,000` Unicode scalars (runes).
    public static func sanitizeSelectedText(
        _ raw: String
    ) -> (text: String, truncated: Bool, totalScalars: Int) {
        let normalizedLineEndings = raw
            .replacingOccurrences(of: "\r\n", with: "\n")
            .replacingOccurrences(of: "\r", with: "\n")
        let cleaned = stripControlCharactersPreservingMultiline(normalizedLineEndings)
            .trimmingCharacters(in: .whitespacesAndNewlines)
        guard !cleaned.isEmpty else {
            return ("", false, 0)
        }

        let scalars = Array(cleaned.unicodeScalars)
        let total = scalars.count
        guard total > maxSelectedTextScalars else {
            return (cleaned, false, total)
        }

        let head = String(String.UnicodeScalarView(scalars.prefix(truncatedHeadScalars)))
        let tail = String(String.UnicodeScalarView(scalars.suffix(truncatedTailScalars)))
        return (head + truncatedMiddleMarker + tail, true, total)
    }

    /// Sanitizes a full snapshot using protocol length & control-character normalization only.
    public static func sanitize(snapshot: EphemeralContextSnapshot) -> EphemeralContextSnapshot {
        let cleanAppName = sanitizeAppName(snapshot.appName)
        let cleanTitle = sanitizeWindowTitle(snapshot.windowTitle)
        let cleanURL = sanitizeBrowserURL(snapshot.browserURL)
        let selection = sanitizeSelectedText(snapshot.selectedText)

        return EphemeralContextSnapshot(
            appName: cleanAppName,
            windowTitle: cleanTitle,
            browserURL: cleanURL,
            selectedText: selection.text,
            selectedTextScalars: selection.totalScalars,
            selectedTextTruncated: selection.truncated,
            axDegraded: snapshot.axDegraded,
            bundleID: snapshot.bundleID.trimmingCharacters(in: .whitespacesAndNewlines),
            pid: snapshot.pid,
            windowID: snapshot.windowID
        )
    }

    private static func normalizeSingleLine(_ raw: String) -> String {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return "" }
        var scalars = String.UnicodeScalarView()
        scalars.reserveCapacity(trimmed.unicodeScalars.count)
        for scalar in trimmed.unicodeScalars {
            if scalar == "\r" || scalar == "\n" || scalar == "\t" {
                scalars.append(" ")
            } else if scalar.properties.generalCategory == .control {
                continue
            } else {
                scalars.append(scalar)
            }
        }
        return String(scalars).trimmingCharacters(in: .whitespacesAndNewlines)
    }

    private static func stripControlCharacters(_ raw: String) -> String {
        var scalars = String.UnicodeScalarView()
        scalars.reserveCapacity(raw.unicodeScalars.count)
        for scalar in raw.unicodeScalars where scalar.properties.generalCategory != .control {
            scalars.append(scalar)
        }
        return String(scalars)
    }

    private static func stripControlCharactersPreservingMultiline(_ raw: String) -> String {
        var scalars = String.UnicodeScalarView()
        scalars.reserveCapacity(raw.unicodeScalars.count)
        for scalar in raw.unicodeScalars {
            if scalar == "\n" || scalar == "\t" {
                scalars.append(scalar)
            } else if scalar.properties.generalCategory == .control {
                continue
            } else {
                scalars.append(scalar)
            }
        }
        return String(scalars)
    }

    private static func truncatePrefix(_ text: String, maxScalars: Int) -> String {
        guard maxScalars > 0 else { return "" }
        let scalars = text.unicodeScalars
        guard scalars.count > maxScalars else { return text }
        return String(String.UnicodeScalarView(scalars.prefix(maxScalars)))
    }
}
