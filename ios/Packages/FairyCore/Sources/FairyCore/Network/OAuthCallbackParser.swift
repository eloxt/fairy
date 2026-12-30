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

    /// Exact closed whitelist of OAuth callback error codes from `server/internal/connector/handler.go`.
    public static let allowedErrorCodes: Set<String> = [
        "oauth_denied",
        "state_invalid",
        "account_inactive",
        "app_disabled",
        "token_exchange_failed",
        "internal_error",
    ]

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
    /// Strictly rejects non-`fairy` schemes, userinfo, port, fragment, trailing slash, unexpected hosts/paths,
    /// missing `app_id`, or unknown status values, and restricts `error_code` to the closed 6-code whitelist.
    public static func parse(url: URL) -> OAuthCallbackResult? {
        guard let components = URLComponents(url: url, resolvingAgainstBaseURL: false) else {
            return nil
        }
        guard components.user == nil,
              components.password == nil,
              components.port == nil,
              components.fragment == nil else {
            return nil
        }
        guard components.scheme?.lowercased() == "fairy" else {
            return nil
        }
        guard components.host?.lowercased() == "oauth" else {
            return nil
        }
        guard components.path == "/callback" else {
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
            errorCode = allowedErrorCodes.contains(rawCode) ? rawCode : nil
        } else {
            errorCode = nil
        }

        return OAuthCallbackResult(status: status, appID: appID, errorCode: errorCode)
    }
}
