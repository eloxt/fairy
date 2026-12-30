import Foundation

public enum OAuthCallbackStatus: String, Sendable, Equatable {
    case success
    case error
}

public struct OAuthCallbackResult: Sendable, Equatable {
    public let status: OAuthCallbackStatus
    public let appID: String
    public let errorCode: String?

    public init(status: OAuthCallbackStatus, appID: String, errorCode: String? = nil) {
        self.status = status
        self.appID = appID
        self.errorCode = errorCode
    }
}

/// Strictly validates OAuth return schemes and parses `fairy://oauth/callback?...` callbacks.
public enum OAuthCallbackParser {
    public static let canonicalReturnScheme = "fairy://oauth/callback"

    /// Validates a mobile OAuth return URI against the strict exact-match whitelist (preventing Open Redirect / CRLF).
    public static func validateReturnURI(_ raw: String, allowedUniversalLink: String? = nil) -> Bool {
        guard !raw.isEmpty else { return false }
        for scalar in raw.unicodeScalars {
            if scalar.value < 0x20 || scalar.value == 0x7F || scalar.properties.isWhitespace {
                return false
            }
        }
        if raw.contains("?") || raw.contains("#") || raw.contains("..") {
            return false
        }
        if raw == canonicalReturnScheme {
            return true
        }
        if let ul = allowedUniversalLink, !ul.isEmpty,
           let ulURL = URL(string: ul), ulURL.scheme?.lowercased() == "https",
           let host = ulURL.host, !host.isEmpty,
           raw == ul {
            return true
        }
        return false
    }

    /// Parses `fairy://oauth/callback?status=success|error&app_id=...&error_code=...`.
    /// Strictly rejects non-`fairy` schemes, unexpected hosts/paths, missing `app_id`, or unknown status values.
    public static func parse(url: URL) -> OAuthCallbackResult? {
        guard let components = URLComponents(url: url, resolvingAgainstBaseURL: false) else {
            return nil
        }
        guard components.scheme?.lowercased() == "fairy" else {
            return nil
        }
        guard components.host?.lowercased() == "oauth" else {
            return nil
        }
        let normalizedPath = components.path.hasSuffix("/") && components.path.count > 1
            ? String(components.path.dropLast())
            : components.path
        guard normalizedPath == "/callback" else {
            return nil
        }

        let queryItems = components.queryItems ?? []
        var params: [String: String] = [:]
        for item in queryItems {
            if let value = item.value {
                params[item.name] = value
            }
        }

        guard let statusRaw = params["status"],
              let status = OAuthCallbackStatus(rawValue: statusRaw) else {
            return nil
        }
        guard let appID = params["app_id"]?.trimmingCharacters(in: .whitespacesAndNewlines),
              !appID.isEmpty,
              !appID.contains("/"),
              !appID.contains("\\"),
              !appID.contains("..") else {
            return nil
        }

        let errorCode: String?
        if let rawCode = params["error_code"]?.trimmingCharacters(in: .whitespacesAndNewlines), !rawCode.isEmpty {
            // Only accept safe ASCII identifier error codes (prevents untrusted text injection).
            let safe = rawCode.unicodeScalars.allSatisfy { scalar in
                (scalar.value >= 0x30 && scalar.value <= 0x39)
                    || (scalar.value >= 0x41 && scalar.value <= 0x5A)
                    || (scalar.value >= 0x61 && scalar.value <= 0x7A)
                    || scalar.value == 0x5F || scalar.value == 0x2D
            }
            errorCode = safe ? rawCode : nil
        } else {
            errorCode = nil
        }

        return OAuthCallbackResult(status: status, appID: appID, errorCode: errorCode)
    }
}
