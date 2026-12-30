import CoreGraphics
import Foundation

/// Memory-only snapshot of foreground context captured right before presenting QuickChat.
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

    /// True when the foreground application hit `ForbiddenTargets` and all fields were dropped.
    public let skipSensitive: Bool
    /// True when Accessibility permission was unavailable and probing silently degraded to L0.
    public let axDegraded: Bool
    /// True when a private/incognito window title caused title, URL, and selection to be stripped.
    public let privateBrowsingRedacted: Bool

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
        skipSensitive: Bool = false,
        axDegraded: Bool = false,
        privateBrowsingRedacted: Bool = false,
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
        self.skipSensitive = skipSensitive
        self.axDegraded = axDegraded
        self.privateBrowsingRedacted = privateBrowsingRedacted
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
        !skipSensitive && !appName.isEmpty
    }

    public var hasSelectedTextChip: Bool {
        !skipSensitive && !selectedText.isEmpty
    }

    public var isEmpty: Bool {
        appName.isEmpty && windowTitle.isEmpty && browserURL.isEmpty && selectedText.isEmpty
    }
}

/// Deterministic outbound sanitizer scrubbing local paths, credentials, sensitive URL
/// query parameters, and truncating oversized selections before any QuickChat context
/// can leave the device.
public enum ContextSanitizer {
    public static let redactedPathToken = "<redacted-path>"
    public static let redactedSecretToken = "<redacted-secret>"
    public static let truncatedMiddleMarker = "\n\u{2026}[truncated]\u{2026}\n"

    public static let maxAppNameScalars = 80
    public static let maxWindowTitleScalars = 200
    public static let maxBrowserURLScalars = 512
    public static let maxSelectedTextScalars = 4000
    public static let truncatedHeadScalars = 2000
    public static let truncatedTailScalars = 1800

    private static let sensitiveQueryKeys: Set<String> = [
        "token",
        "key",
        "api_key",
        "apikey",
        "secret",
        "auth",
        "authorization",
        "password",
        "passwd",
        "pwd",
        "code",
        "session",
        "session_id",
        "sid",
        "sig",
        "signature",
        "access_token",
        "refresh_token",
        "id_token",
        "cookie",
        "jwt",
        "credential",
        "x-amz-signature",
        "x-amz-credential",
        "x-amz-security-token",
    ]

    private static let sensitiveQuerySubstrings: [String] = [
        "token",
        "secret",
        "password",
        "passwd",
        "apikey",
        "api_key",
    ]

    // Precompiled thread-safe regular expressions.
    private struct CompiledRegex: @unchecked Sendable {
        let regex: NSRegularExpression

        init(_ pattern: String, options: NSRegularExpression.Options = []) {
            do {
                self.regex = try NSRegularExpression(pattern: pattern, options: options)
            } catch {
                preconditionFailure("Invalid ContextSanitizer regex pattern: \(pattern) (\(error))")
            }
        }

        func replacingMatches(in input: String, with template: String) -> String {
            let range = NSRange(input.startIndex..<input.endIndex, in: input)
            return regex.stringByReplacingMatches(in: input, options: [], range: range, withTemplate: template)
        }
    }

    // Path redaction patterns
    private static let fileURLRegex = CompiledRegex(#"file://[^\s"'<>|]+"#, options: [.caseInsensitive])
    private static let unixUsersVolumesRegex = CompiledRegex(#"/(?:Users|home|Volumes)/[^\s"'<>|]+"#, options: [.caseInsensitive])
    private static let unixPrivateTmpRegex = CompiledRegex(#"/(?:private/[^\s"'<>|]+|(?:var/folders|tmp)/[^\s"'<>|]+)"#, options: [.caseInsensitive])
    private static let windowsDrivePathRegex = CompiledRegex(#"(?<![A-Za-z0-9_])[A-Z]:\\[^\s"'<>|]+"#, options: [.caseInsensitive])

    // Secret & credential patterns
    private static let pemPrivateKeyRegex = CompiledRegex(
        #"-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)"#,
        options: [.dotMatchesLineSeparators]
    )
    private static let skKeyRegex = CompiledRegex(#"\bsk-(?:ant-|proj-|live-|test-)?[A-Za-z0-9_-]{16,}"#)
    private static let bearerTokenRegex = CompiledRegex(#"\bBearer\s+[A-Za-z0-9._~+/=-]{16,}"#, options: [.caseInsensitive])
    private static let githubTokenRegex = CompiledRegex(#"\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})\b"#)
    private static let awsAccessKeyRegex = CompiledRegex(#"\b(?:AKIA|ASIA)[0-9A-Z]{16}\b"#)
    private static let slackTokenRegex = CompiledRegex(#"\bxox[baprs]-[A-Za-z0-9-]{16,}\b"#)
    private static let jwtTokenRegex = CompiledRegex(#"\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b"#)
    private static let inlineSecretKVRegex = CompiledRegex(
        #"\b([A-Za-z0-9_]*?(?:api[_-]?key|access[_-]?token|refresh[_-]?token|id[_-]?token|auth[_-]?token|secret(?:[_-]?key)?|client[_-]?secret|private[_-]?key|token|password|passwd|pwd)\s*[:=]\s*)(?:["'][^"'\r\n]{6,}["']|[^\s"'&;,]{6,})"#,
        options: [.caseInsensitive]
    )

    /// Replaces local filesystem paths (current user `$HOME` first so paths containing
    /// spaces such as `/Users/John Doe/...` are redacted completely, followed by macOS/Unix
    /// `/Users`, `/Volumes`, `/private`, `/tmp`, Windows drive paths, and `file://`) with
    /// `<redacted-path>`.
    public static func redactHostPaths(
        _ raw: String,
        homeDirectory: String? = NSHomeDirectory()
    ) -> String {
        guard !raw.isEmpty else { return "" }
        var out = raw

        if let normalizedHome = normalizeAbsoluteHomeDirectory(homeDirectory) {
            let escapedHome = NSRegularExpression.escapedPattern(for: normalizedHome)
            let homePatterns = [
                #"file://"# + escapedHome + #"[^\s"'<>|]*"#,
                escapedHome + #"[^\s"'<>|]*"#,
            ]
            for pattern in homePatterns {
                if let homeRegex = try? NSRegularExpression(pattern: pattern, options: [.caseInsensitive]) {
                    let range = NSRange(out.startIndex..<out.endIndex, in: out)
                    out = homeRegex.stringByReplacingMatches(
                        in: out,
                        options: [],
                        range: range,
                        withTemplate: redactedPathToken
                    )
                }
            }
        }

        out = fileURLRegex.replacingMatches(in: out, with: redactedPathToken)
        out = unixUsersVolumesRegex.replacingMatches(in: out, with: redactedPathToken)
        out = unixPrivateTmpRegex.replacingMatches(in: out, with: redactedPathToken)
        out = windowsDrivePathRegex.replacingMatches(in: out, with: redactedPathToken)
        return out
    }

    /// Trims outer whitespace and trailing path separators while preserving any leading `/`
    /// or Windows drive prefix so values like `/root` never collapse into the word `root`.
    private static func normalizeAbsoluteHomeDirectory(_ homeDirectory: String?) -> String? {
        guard let trimmed = homeDirectory?.trimmingCharacters(in: .whitespacesAndNewlines),
              !trimmed.isEmpty
        else {
            return nil
        }
        var normalized = trimmed
        while normalized.count > 1 && (normalized.hasSuffix("/") || normalized.hasSuffix("\\")) {
            normalized.removeLast()
        }
        guard normalized.count > 1 else { return nil }
        let hasLeadingSlash = normalized.hasPrefix("/")
        let hasWindowsDrive = normalized.count >= 3
            && normalized[normalized.startIndex].isLetter
            && normalized[normalized.index(after: normalized.startIndex)] == ":"
        guard hasLeadingSlash || hasWindowsDrive else { return nil }
        return normalized
    }

    /// Scrubs API keys, GitHub/AWS/Slack tokens, Bearer headers, JWTs, PEM private keys,
    /// and inline `key=value` secrets.
    public static func redactSecrets(_ raw: String) -> String {
        guard !raw.isEmpty else { return "" }
        var out = pemPrivateKeyRegex.replacingMatches(in: raw, with: redactedSecretToken)
        out = skKeyRegex.replacingMatches(in: out, with: redactedSecretToken)
        out = bearerTokenRegex.replacingMatches(in: out, with: redactedSecretToken)
        out = githubTokenRegex.replacingMatches(in: out, with: redactedSecretToken)
        out = awsAccessKeyRegex.replacingMatches(in: out, with: redactedSecretToken)
        out = slackTokenRegex.replacingMatches(in: out, with: redactedSecretToken)
        out = jwtTokenRegex.replacingMatches(in: out, with: redactedSecretToken)
        out = inlineSecretKVRegex.replacingMatches(in: out, with: "$1" + redactedSecretToken)
        return out
    }

    /// Sanitizes an application display name and caps it to `maxAppNameScalars`.
    public static func sanitizeAppName(_ raw: String) -> String {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return "" }
        let cleaned = redactSecrets(redactHostPaths(trimmed))
            .replacingOccurrences(of: "\r", with: " ")
            .replacingOccurrences(of: "\n", with: " ")
            .trimmingCharacters(in: .whitespacesAndNewlines)
        return truncatePrefix(cleaned, maxScalars: maxAppNameScalars)
    }

    /// Sanitizes a window title and caps it to `maxWindowTitleScalars`.
    public static func sanitizeWindowTitle(_ raw: String) -> String {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return "" }
        let cleaned = redactSecrets(redactHostPaths(trimmed))
            .replacingOccurrences(of: "\r", with: " ")
            .replacingOccurrences(of: "\n", with: " ")
            .trimmingCharacters(in: .whitespacesAndNewlines)
        return truncatePrefix(cleaned, maxScalars: maxWindowTitleScalars)
    }

    /// Sanitizes a browser URL: retains only `http`/`https` with non-empty host, strips
    /// credentials, fragments, and sensitive query parameters while preserving safe query
    /// parameters, scrubs embedded secrets/paths, and caps to `maxBrowserURLScalars`.
    public static func sanitizeBrowserURL(_ raw: String) -> String {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty, var components = URLComponents(string: trimmed) else {
            return ""
        }
        guard let scheme = components.scheme?.lowercased(),
              scheme == "http" || scheme == "https",
              let host = components.host?.trimmingCharacters(in: .whitespacesAndNewlines),
              !host.isEmpty
        else {
            return ""
        }

        components.user = nil
        components.password = nil
        components.fragment = nil

        if let queryItems = components.queryItems {
            let safeItems = queryItems.filter { item in
                let key = item.name.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
                if sensitiveQueryKeys.contains(key) {
                    return false
                }
                for sub in sensitiveQuerySubstrings where key.contains(sub) {
                    return false
                }
                return true
            }
            components.queryItems = safeItems.isEmpty ? nil : safeItems
        }

        guard let reconstructed = components.string else {
            return ""
        }
        let cleaned = redactSecrets(redactHostPaths(reconstructed))
        return truncatePrefix(cleaned, maxScalars: maxBrowserURLScalars)
    }

    /// Sanitizes selected text and applies head+tail truncation (`2000 + "\n…[truncated]…\n" + 1800`)
    /// whenever the sanitized text exceeds `4,000` Unicode scalars (runes).
    public static func sanitizeSelectedText(
        _ raw: String
    ) -> (text: String, truncated: Bool, totalScalars: Int) {
        let normalized = raw
            .replacingOccurrences(of: "\r\n", with: "\n")
            .replacingOccurrences(of: "\r", with: "\n")
            .trimmingCharacters(in: .whitespacesAndNewlines)
        guard !normalized.isEmpty else {
            return ("", false, 0)
        }

        let cleaned = redactSecrets(redactHostPaths(normalized))
        let scalars = Array(cleaned.unicodeScalars)
        let total = scalars.count
        guard total > maxSelectedTextScalars else {
            return (cleaned, false, total)
        }

        let head = String(String.UnicodeScalarView(scalars.prefix(truncatedHeadScalars)))
        let tail = String(String.UnicodeScalarView(scalars.suffix(truncatedTailScalars)))
        return (head + truncatedMiddleMarker + tail, true, total)
    }

    /// Sanitizes a full snapshot, applying `ForbiddenTargets`, vault-title, and private-browsing rules.
    public static func sanitize(snapshot: EphemeralContextSnapshot) -> EphemeralContextSnapshot {
        if snapshot.skipSensitive
            || ForbiddenTargets.isForbiddenApp(bundleID: snapshot.bundleID, appName: snapshot.appName)
            || ForbiddenTargets.isSensitiveVaultTitle(snapshot.windowTitle)
        {
            return EphemeralContextSnapshot(skipSensitive: true, axDegraded: snapshot.axDegraded)
        }

        let cleanAppName = sanitizeAppName(snapshot.appName)

        if snapshot.privateBrowsingRedacted
            || ForbiddenTargets.isPrivateBrowsingTitle(snapshot.windowTitle)
        {
            return EphemeralContextSnapshot(
                appName: cleanAppName,
                windowTitle: "",
                browserURL: "",
                selectedText: "",
                selectedTextScalars: 0,
                selectedTextTruncated: false,
                skipSensitive: false,
                axDegraded: snapshot.axDegraded,
                privateBrowsingRedacted: true,
                bundleID: snapshot.bundleID.trimmingCharacters(in: .whitespacesAndNewlines),
                pid: snapshot.pid,
                windowID: snapshot.windowID
            )
        }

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
            skipSensitive: false,
            axDegraded: snapshot.axDegraded,
            privateBrowsingRedacted: false,
            bundleID: snapshot.bundleID.trimmingCharacters(in: .whitespacesAndNewlines),
            pid: snapshot.pid,
            windowID: snapshot.windowID
        )
    }

    private static func truncatePrefix(_ text: String, maxScalars: Int) -> String {
        guard maxScalars > 0 else { return "" }
        let scalars = text.unicodeScalars
        guard scalars.count > maxScalars else { return text }
        return String(String.UnicodeScalarView(scalars.prefix(maxScalars)))
    }
}
