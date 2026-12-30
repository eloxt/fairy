import Foundation

/// Validates and normalizes Fairy server base URLs.
/// Strictly permits only `http://` and `https://` URLs with a non-empty host and no control characters or fragments.
public enum ServerURLValidator {
    public static func validateAndNormalize(_ raw: String) throws -> URL {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else {
            throw FairyAPIError.invalidServerURL("Server URL must not be empty")
        }
        for scalar in trimmed.unicodeScalars {
            if scalar.value < 0x20 || scalar.value == 0x7F {
                throw FairyAPIError.invalidServerURL("Server URL contains control characters")
            }
        }
        guard var components = URLComponents(string: trimmed) else {
            throw FairyAPIError.invalidServerURL("Malformed server URL")
        }
        guard let scheme = components.scheme?.lowercased(), scheme == "http" || scheme == "https" else {
            throw FairyAPIError.invalidServerURL("Only http:// and https:// schemes are permitted")
        }
        guard let host = components.host, !host.isEmpty else {
            throw FairyAPIError.invalidServerURL("Server URL must include a host")
        }
        guard components.fragment == nil, components.query == nil else {
            throw FairyAPIError.invalidServerURL("Server base URL must not contain query or fragment")
        }
        components.scheme = scheme
        while components.path.hasSuffix("/") && components.path.count > 1 {
            components.path.removeLast()
        }
        if components.path == "/" {
            components.path = ""
        }
        guard let normalized = components.url else {
            throw FairyAPIError.invalidServerURL("Failed to construct normalized server URL")
        }
        return normalized
    }
}
