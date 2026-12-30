import Foundation

/// Validates and normalizes Fairy server base URLs.
/// Strictly permits `https://` for remote servers and `http://` only for localhost / private LAN hosts
/// (unless `allowInsecureRemoteHTTP` is explicitly enabled), rejecting userinfo, internal whitespace,
/// control characters, invalid host syntax, queries, and fragments.
public enum ServerURLValidator {
    public static func validateAndNormalize(
        _ raw: String,
        allowInsecureRemoteHTTP: Bool = false
    ) throws -> URL {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else {
            throw FairyAPIError.invalidServerURL("Server URL must not be empty")
        }
        for scalar in trimmed.unicodeScalars {
            if scalar.value < 0x20 || scalar.value == 0x7F {
                throw FairyAPIError.invalidServerURL("Server URL contains control characters")
            }
            if scalar.properties.isWhitespace {
                throw FairyAPIError.invalidServerURL("Server URL must not contain whitespace")
            }
        }
        guard var components = URLComponents(string: trimmed) else {
            throw FairyAPIError.invalidServerURL("Malformed server URL")
        }
        guard components.user == nil && components.password == nil else {
            throw FairyAPIError.invalidServerURL("Server URL must not contain embedded credentials")
        }
        guard let scheme = components.scheme?.lowercased(), scheme == "http" || scheme == "https" else {
            throw FairyAPIError.invalidServerURL("Only http:// and https:// schemes are permitted")
        }
        guard let host = components.host, !host.isEmpty else {
            throw FairyAPIError.invalidServerURL("Server URL must include a host")
        }
        guard isValidHost(host) else {
            throw FairyAPIError.invalidServerURL("Server URL contains an invalid host")
        }
        if scheme == "http" && !allowInsecureRemoteHTTP && !isLocalOrPrivateHost(host) {
            throw FairyAPIError.invalidServerURL(
                "Insecure http:// is only allowed for localhost or private LAN hosts"
            )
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

    public static func isLocalOrPrivateHost(_ rawHost: String) -> Bool {
        var host = rawHost.lowercased()
        if host.hasPrefix("[") && host.hasSuffix("]") {
            host = String(host.dropFirst().dropLast())
        }
        if host == "localhost" || host.hasSuffix(".localhost") || host.hasSuffix(".local") {
            return true
        }
        if host == "::1" || host == "0:0:0:0:0:0:0:1" {
            return true
        }
        // IPv6 Unique Local (fc00::/7) or Link-Local (fe80::/10)
        if host.contains(":") {
            let firstGroup = host.split(separator: ":", maxSplits: 1, omittingEmptySubsequences: false).first ?? ""
            if firstGroup.count == 4, let value = UInt16(firstGroup, radix: 16) {
                if (value & 0xFE00) == 0xFC00 || (value & 0xFFC0) == 0xFE80 {
                    return true
                }
            }
            return false
        }
        if let octets = parseIPv4(host) {
            if octets.0 == 127 { return true } // 127.0.0.0/8 loopback
            if octets.0 == 10 { return true } // 10.0.0.0/8 RFC1918
            if octets.0 == 172 && (16...31).contains(octets.1) { return true } // 172.16.0.0/12 RFC1918
            if octets.0 == 192 && octets.1 == 168 { return true } // 192.168.0.0/16 RFC1918
        }
        return false
    }

    private static func isValidHost(_ rawHost: String) -> Bool {
        var host = rawHost
        if host.hasPrefix("[") || host.hasSuffix("]") {
            guard host.hasPrefix("[") && host.hasSuffix("]") else { return false }
            host = String(host.dropFirst().dropLast())
        }
        guard !host.isEmpty && host.count <= 253 else { return false }

        // IPv6 literal
        if host.contains(":") {
            return host.unicodeScalars.allSatisfy { s in
                (s.value >= 0x30 && s.value <= 0x39) // 0-9
                    || (s.value >= 0x41 && s.value <= 0x46) // A-F
                    || (s.value >= 0x61 && s.value <= 0x66) // a-f
                    || s.value == 0x3A // :
                    || s.value == 0x2E // .
            }
        }

        // Reject leading/trailing dots and empty labels (e.g. "..", ".example.com", "example.com.")
        if host.hasPrefix(".") || host.hasSuffix(".") {
            return false
        }
        let labels = host.split(separator: ".", omittingEmptySubsequences: false)
        guard !labels.isEmpty else { return false }
        for label in labels {
            guard !label.isEmpty && label.count <= 63 else { return false }
            if label.hasPrefix("-") || label.hasSuffix("-") {
                return false
            }
            for scalar in label.unicodeScalars {
                let valid = (scalar.value >= 0x30 && scalar.value <= 0x39)
                    || (scalar.value >= 0x41 && scalar.value <= 0x5A)
                    || (scalar.value >= 0x61 && scalar.value <= 0x7A)
                    || scalar.value == 0x2D
                if !valid {
                    return false
                }
            }
        }
        return true
    }

    private static func parseIPv4(_ host: String) -> (UInt8, UInt8, UInt8, UInt8)? {
        let parts = host.split(separator: ".", omittingEmptySubsequences: false)
        guard parts.count == 4 else { return nil }
        var octets: [UInt8] = []
        octets.reserveCapacity(4)
        for part in parts {
            guard !part.isEmpty, part.count <= 3,
                  part.unicodeScalars.allSatisfy({ $0.value >= 0x30 && $0.value <= 0x39 }),
                  let value = UInt8(part) else {
                return nil
            }
            octets.append(value)
        }
        return (octets[0], octets[1], octets[2], octets[3])
    }
}
