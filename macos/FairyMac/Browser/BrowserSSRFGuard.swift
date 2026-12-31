import Darwin
import Foundation

/// Errors thrown when a browser navigation URL violates SSRF or scheme policies.
public enum BrowserSSRFError: Error, Sendable, Equatable, LocalizedError {
    case invalidURL(String)
    case forbiddenScheme(String)
    case embeddedCredentials(String)
    case forbiddenHost(String)
    case blockedPrivateIP(host: String, ip: String)
    case dnsResolutionFailed(String)

    public var errorCode: String {
        switch self {
        case .invalidURL:
            return "invalid_url"
        case .forbiddenScheme:
            return "forbidden_scheme"
        case .embeddedCredentials:
            return "forbidden_credentials"
        case .forbiddenHost, .blockedPrivateIP:
            return "ssrf_blocked"
        case .dnsResolutionFailed:
            return "dns_failed"
        }
    }

    public var errorDescription: String? {
        switch self {
        case .invalidURL(let raw):
            return "Invalid browser URL: \(raw)"
        case .forbiddenScheme(let scheme):
            return "Blocked browser URL scheme '\(scheme)': only http and https are allowed."
        case .embeddedCredentials:
            return "Blocked browser URL containing embedded username or password credentials."
        case .forbiddenHost(let host):
            return "Blocked browser target host '\(host)'."
        case .blockedPrivateIP(let host, let ip):
            return "Blocked navigation to private or reserved network address \(ip) for host '\(host)'."
        case .dnsResolutionFailed(let host):
            return "Unable to resolve host '\(host)'."
        }
    }
}

/// Strict client-side SSRF & scheme guard for both `NativeCDPDriver` and `ReadOnlyWebViewFallback`.
///
/// Enforces:
/// - Scheme allowlist: `http` and `https` ONLY (blocks `file://`, `chrome://`, `javascript:`, `data:`, `about:`, etc.).
/// - Blocks loopback, private, link-local, CGNAT, cloud metadata, multicast, and reserved IPv4/IPv6 ranges:
///   - IPv4: `0.0.0.0/8`, `10.0.0.0/8`, `100.64.0.0/10`, `127.0.0.0/8`, `169.254.0.0/16`,
///     `172.16.0.0/12`, `192.168.0.0/16`, `224.0.0.0/4`, `240.0.0.0/4`
///   - IPv6: `::`, `::1`, `fc00::/7`, `fe80::/10`, `ff00::/8`, `::ffff:0:0/96`
/// - Performs synchronous `getaddrinfo` DNS resolution (with optional test resolver injection)
///   and fails closed if ANY resolved address falls within a blocked range.
public enum BrowserSSRFGuard {
    public typealias DNSResolver = @Sendable (_ host: String) throws -> [String]

    private static let blockedExactHosts: Set<String> = [
        "localhost",
        "ip6-localhost",
        "ip6-loopback",
        "metadata.google.internal",
        "metadata.goog",
        "instance-data",
        "metadata",
    ]

    private static let blockedHostSuffixes: [String] = [
        ".localhost",
        ".local",
        ".internal",
        ".localdomain",
    ]

    /// Validates a URL string and returns a normalized `URL` if safe for browser navigation.
    public static func validateURLString(
        _ raw: String,
        resolveDNS: Bool = true,
        dnsResolver: DNSResolver? = nil
    ) throws -> URL {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty,
              let components = URLComponents(string: trimmed),
              let url = components.url
        else {
            throw BrowserSSRFError.invalidURL(raw)
        }
        try validateURL(url, resolveDNS: resolveDNS, dnsResolver: dnsResolver)
        return url
    }

    /// Async wrapper performing URL + DNS validation off the caller's actor (never blocking `@MainActor`).
    public static func validateURLStringAsync(
        _ raw: String,
        resolveDNS: Bool = true,
        dnsResolver: DNSResolver? = nil
    ) async throws -> URL {
        try await Task.detached(priority: .userInitiated) {
            try validateURLString(raw, resolveDNS: resolveDNS, dnsResolver: dnsResolver)
        }.value
    }

    /// Async wrapper performing parsed URL + DNS validation off the caller's actor (never blocking `@MainActor`).
    public static func validateURLAsync(
        _ url: URL,
        resolveDNS: Bool = true,
        dnsResolver: DNSResolver? = nil
    ) async throws {
        try await Task.detached(priority: .userInitiated) {
            try validateURL(url, resolveDNS: resolveDNS, dnsResolver: dnsResolver)
        }.value
    }

    /// Validates an already-parsed `URL` (used for redirect validation in `WKNavigationDelegate` and CDP).
    public static func validateURL(
        _ url: URL,
        resolveDNS: Bool = true,
        dnsResolver: DNSResolver? = nil
    ) throws {
        guard let scheme = url.scheme?.lowercased(), !scheme.isEmpty else {
            throw BrowserSSRFError.forbiddenScheme("")
        }
        guard scheme == "http" || scheme == "https" else {
            throw BrowserSSRFError.forbiddenScheme(scheme)
        }

        if url.user != nil || url.password != nil {
            throw BrowserSSRFError.embeddedCredentials(url.host ?? "")
        }
        if let comps = URLComponents(url: url, resolvingAgainstBaseURL: false),
           comps.user != nil || comps.password != nil
        {
            throw BrowserSSRFError.embeddedCredentials(url.host ?? "")
        }

        guard let rawHost = url.host, !rawHost.isEmpty else {
            throw BrowserSSRFError.invalidURL(url.absoluteString)
        }

        let normalizedHost = normalizeHost(rawHost)
        guard !normalizedHost.isEmpty else {
            throw BrowserSSRFError.invalidURL(url.absoluteString)
        }

        if blockedExactHosts.contains(normalizedHost) {
            throw BrowserSSRFError.forbiddenHost(normalizedHost)
        }
        for suffix in blockedHostSuffixes where normalizedHost.hasSuffix(suffix) {
            throw BrowserSSRFError.forbiddenHost(normalizedHost)
        }

        // Direct literal IP check (covers standard dotted IPv4, IPv6, IPv4-mapped IPv6, and legacy octal/hex/decimal IPv4).
        if let literalIP = parseLiteralIP(normalizedHost) {
            if isBlockedIPAddress(literalIP) {
                throw BrowserSSRFError.blockedPrivateIP(host: normalizedHost, ip: literalIP)
            }
            return
        }

        guard resolveDNS else {
            return
        }

        let resolvedAddresses: [String]
        if let dnsResolver {
            resolvedAddresses = try dnsResolver(normalizedHost)
        } else {
            resolvedAddresses = try systemResolveHost(normalizedHost)
        }

        if resolvedAddresses.isEmpty {
            throw BrowserSSRFError.dnsResolutionFailed(normalizedHost)
        }

        for ip in resolvedAddresses {
            if isBlockedIPAddress(ip) {
                throw BrowserSSRFError.blockedPrivateIP(host: normalizedHost, ip: ip)
            }
        }
    }

    /// Extracts the normalized `scheme://host[:port]` origin from a valid `http`/`https` URL.
    public static func originString(for url: URL) -> String {
        guard let scheme = url.scheme?.lowercased(),
              scheme == "http" || scheme == "https",
              let host = url.host?.lowercased(),
              !host.isEmpty
        else {
            return ""
        }
        if let port = url.port {
            let isDefault = (scheme == "http" && port == 80) || (scheme == "https" && port == 443)
            if !isDefault {
                return "\(scheme)://\(host):\(port)"
            }
        }
        return "\(scheme)://\(host)"
    }

    /// Evaluates whether an IPv4 or IPv6 address string belongs to any blocked range.
    public static func isBlockedIPAddress(_ rawIP: String) -> Bool {
        let stripped = stripZoneIdentifier(normalizeHost(rawIP))
        guard !stripped.isEmpty else { return true }

        var ipv4 = in_addr()
        if inet_pton(AF_INET, stripped, &ipv4) == 1 {
            return isBlockedIPv4(UInt32(bigEndian: ipv4.s_addr))
        }

        var ipv6 = in6_addr()
        if inet_pton(AF_INET6, stripped, &ipv6) == 1 {
            return isBlockedIPv6(ipv6)
        }

        // Fail closed for malformed IP strings.
        return true
    }

    /// Checks IPv4 address in host byte order against all private/loopback/link-local/CGNAT/reserved CIDRs.
    public static func isBlockedIPv4(_ addr: UInt32) -> Bool {
        let b0 = (addr >> 24) & 0xFF
        let b1 = (addr >> 16) & 0xFF

        if b0 == 0 { return true }                          // 0.0.0.0/8
        if b0 == 10 { return true }                         // 10.0.0.0/8
        if b0 == 100 && (b1 >= 64 && b1 <= 127) { return true } // 100.64.0.0/10 (CGNAT)
        if b0 == 127 { return true }                        // 127.0.0.0/8 (loopback)
        if b0 == 169 && b1 == 254 { return true }           // 169.254.0.0/16 (link-local / cloud metadata)
        if b0 == 172 && (b1 >= 16 && b1 <= 31) { return true }  // 172.16.0.0/12
        if b0 == 192 && b1 == 168 { return true }           // 192.168.0.0/16
        if b0 >= 224 { return true }                        // 224.0.0.0/4 multicast + 240.0.0.0/4 reserved
        return false
    }

    /// Checks IPv6 address against `::`, `::1`, `::/96` (IPv4-compatible), `::ffff:0:0/96` (IPv4-mapped),
    /// `64:ff9b::/96` & `64:ff9b:1::/48` (NAT64), `2002::/16` (6to4), `2001::/32` (Teredo),
    /// `fc00::/7` (ULA), `fe80::/10` (link-local), `fec0::/10` (site-local), and `ff00::/8` (multicast).
    public static func isBlockedIPv6(_ addr: in6_addr) -> Bool {
        let bytes: [UInt8] = withUnsafeBytes(of: addr) { Array($0) }
        guard bytes.count == 16 else { return true }

        // ::/96 (unspecified ::, loopback ::1, and IPv4-compatible IPv6 ::a.b.c.d)
        if bytes[0..<12].allSatisfy({ $0 == 0 }) { return true }

        if (bytes[0] & 0xFE) == 0xFC { return true } // fc00::/7 (ULA)
        if bytes[0] == 0xFE && (bytes[1] & 0xC0) == 0x80 { return true } // fe80::/10 (link-local)
        if bytes[0] == 0xFE && (bytes[1] & 0xC0) == 0xC0 { return true } // fec0::/10 (deprecated site-local)
        if bytes[0] == 0xFF { return true } // ff00::/8 (multicast)

        // ::ffff:0:0/96 (IPv4-mapped IPv6 — unconditionally blocked per SSRF defense-in-depth policy)
        let isIPv4Mapped = bytes[0..<10].allSatisfy { $0 == 0 }
            && bytes[10] == 0xFF
            && bytes[11] == 0xFF
        if isIPv4Mapped { return true }

        // 64:ff9b::/96 (RFC 6052 well-known NAT64 prefix)
        let isNAT64WellKnown = bytes[0] == 0x00
            && bytes[1] == 0x64
            && bytes[2] == 0xFF
            && bytes[3] == 0x9B
            && bytes[4..<12].allSatisfy { $0 == 0 }
        if isNAT64WellKnown { return true }

        // 64:ff9b:1::/48 (RFC 8215 local-use NAT64 prefix)
        let isNAT64Local = bytes[0] == 0x00
            && bytes[1] == 0x64
            && bytes[2] == 0xFF
            && bytes[3] == 0x9B
            && bytes[4] == 0x00
            && bytes[5] == 0x01
        if isNAT64Local { return true }

        // 2002::/16 (6to4 tunneling)
        if bytes[0] == 0x20 && bytes[1] == 0x02 { return true }

        // 2001::/32 (Teredo tunneling)
        if bytes[0] == 0x20 && bytes[1] == 0x01 && bytes[2] == 0x00 && bytes[3] == 0x00 { return true }

        return false
    }

    // MARK: - Private Helpers

    private static func normalizeHost(_ raw: String) -> String {
        var host = raw.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if host.hasPrefix("[") && host.hasSuffix("]") && host.count >= 2 {
            host = String(host.dropFirst().dropLast())
        }
        while host.hasSuffix(".") {
            host.removeLast()
        }
        return host
    }

    private static func stripZoneIdentifier(_ ip: String) -> String {
        if let pct = ip.firstIndex(of: "%") {
            return String(ip[..<pct])
        }
        return ip
    }

    private static func parseLiteralIP(_ host: String) -> String? {
        let candidate = stripZoneIdentifier(host)
        var ipv4 = in_addr()
        if inet_pton(AF_INET, candidate, &ipv4) == 1 {
            return candidate
        }
        var ipv6 = in6_addr()
        if inet_pton(AF_INET6, candidate, &ipv6) == 1 {
            return candidate
        }
        // Catch alternate IPv4 encodings (e.g. 0x7f000001, 2130706433, 0177.0.0.1) via inet_aton.
        if looksLikeNumericIPv4(candidate), inet_aton(candidate, &ipv4) == 1 {
            var buf = [CChar](repeating: 0, count: Int(INET_ADDRSTRLEN))
            if inet_ntop(AF_INET, &ipv4, &buf, socklen_t(INET_ADDRSTRLEN)) != nil {
                return decodeCString(buf)
            }
        }
        return nil
    }

    private static func decodeCString(_ buffer: [CChar]) -> String {
        let end = buffer.firstIndex(of: 0) ?? buffer.endIndex
        let bytes = buffer[..<end].map { UInt8(bitPattern: $0) }
        return String(decoding: bytes, as: UTF8.self)
    }

    private static func looksLikeNumericIPv4(_ host: String) -> Bool {
        let parts = host.split(separator: ".", omittingEmptySubsequences: false)
        guard !parts.isEmpty, parts.count <= 4 else { return false }
        for part in parts {
            guard !part.isEmpty else { return false }
            if part.hasPrefix("0x") {
                let hex = part.dropFirst(2)
                guard !hex.isEmpty, hex.allSatisfy({ $0.isHexDigit }) else { return false }
            } else {
                guard part.allSatisfy({ $0.isNumber }) else { return false }
            }
        }
        return true
    }

    private static func systemResolveHost(_ host: String) throws -> [String] {
        var hints = addrinfo()
        hints.ai_family = AF_UNSPEC
        hints.ai_socktype = SOCK_STREAM

        var res: UnsafeMutablePointer<addrinfo>?
        let status = getaddrinfo(host, nil, &hints, &res)
        guard status == 0, let head = res else {
            throw BrowserSSRFError.dnsResolutionFailed(host)
        }
        defer { freeaddrinfo(head) }

        var ips: [String] = []
        var cursor: UnsafeMutablePointer<addrinfo>? = head
        while let current = cursor {
            let info = current.pointee
            if let sa = info.ai_addr {
                if info.ai_family == AF_INET {
                    var sin = sa.withMemoryRebound(to: sockaddr_in.self, capacity: 1) { $0.pointee }
                    var buf = [CChar](repeating: 0, count: Int(INET_ADDRSTRLEN))
                    if inet_ntop(AF_INET, &sin.sin_addr, &buf, socklen_t(INET_ADDRSTRLEN)) != nil {
                        ips.append(decodeCString(buf))
                    }
                } else if info.ai_family == AF_INET6 {
                    var sin6 = sa.withMemoryRebound(to: sockaddr_in6.self, capacity: 1) { $0.pointee }
                    var buf = [CChar](repeating: 0, count: Int(INET6_ADDRSTRLEN))
                    if inet_ntop(AF_INET6, &sin6.sin6_addr, &buf, socklen_t(INET6_ADDRSTRLEN)) != nil {
                        ips.append(decodeCString(buf))
                    }
                }
            }
            cursor = info.ai_next
        }
        return ips
    }
}
