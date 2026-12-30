import CryptoKit
import Foundation

/// Identifies the five Ed25519 signature domains used by Fairy Plan A+ release artifacts.
/// Byte layouts mirror `scripts/release-tool/signing.go` verbatim.
public enum Ed25519VerificationDomain: String, Sendable, Equatable, CaseIterable {
    case latestManifest = "fairy-latest-v1"
    case sha256Sums = "fairy-sha256sums-v1"
    case installer = "fairy-installer-v1"
    case legacyArchiveV1 = "mygo-update-file-1"
    case archiveV2 = "mygo-update-file-2"
}

/// Structured errors thrown when parsing keys/signatures or verifying Ed25519 payloads.
public enum UpdaterVerificationError: Error, LocalizedError, Sendable, Equatable {
    case emptyPublicKey
    case invalidPublicKeyFormat
    case invalidPublicKeyLength(actual: Int)
    case emptySignature
    case invalidSignatureFormat
    case invalidSignatureLength(actual: Int)
    case invalidSHA256Hex
    case invalidSHA256DigestLength(actual: Int)
    case signatureVerificationFailed(domain: Ed25519VerificationDomain)

    public var errorDescription: String? {
        switch self {
        case .emptyPublicKey:
            return "Ed25519 public key is empty."
        case .invalidPublicKeyFormat:
            return "Ed25519 public key is neither valid 64-character hex nor valid Base64."
        case .invalidPublicKeyLength(let actual):
            return "Ed25519 public key must be 32 bytes, got \(actual)."
        case .emptySignature:
            return "Ed25519 signature is empty."
        case .invalidSignatureFormat:
            return "Ed25519 signature is neither valid 128-character hex nor valid Base64."
        case .invalidSignatureLength(let actual):
            return "Ed25519 signature must be 64 bytes, got \(actual)."
        case .invalidSHA256Hex:
            return "SHA-256 value must be a valid 64-character hexadecimal string."
        case .invalidSHA256DigestLength(let actual):
            return "SHA-256 digest must be 32 bytes, got \(actual)."
        case .signatureVerificationFailed(let domain):
            return "Ed25519 signature verification failed for domain \(domain.rawValue)."
        }
    }
}

/// Canonical domain-separated payload builders aligned byte-for-byte with
/// `scripts/release-tool/signing.go`.
public enum Ed25519Domain {
    public static let appIdentifier = "com.eloxt.fairy"
    public static let latestPrefix = "fairy-latest-v1\n"
    public static let sha256SumsPrefix = "fairy-sha256sums-v1\n"
    public static let installerPrefix = "fairy-installer-v1\n"
    public static let archiveV2Prefix = "mygo-update-file-2\n"

    /// Domain 1 (`latest.json.sig`): `"fairy-latest-v1\n" + rawJSON`.
    public static func latestManifestPayload(_ rawJSON: Data) -> Data {
        var payload = Data(latestPrefix.utf8)
        payload.append(rawJSON)
        return payload
    }

    /// Domain 2 (`SHA256SUMS.txt.sig`): `"fairy-sha256sums-v1\n" + rawSums`.
    public static func sha256SumsPayload(_ rawSums: Data) -> Data {
        var payload = Data(sha256SumsPrefix.utf8)
        payload.append(rawSums)
        return payload
    }

    /// Domain 3 (`platforms.<target>.installer_sig`, `.dmg`):
    /// Matches `InstallerStatement` in `scripts/release-tool/signing.go`:
    /// trims whitespace, strips at most one leading `"v"` from version, lowercases sha256Hex.
    public static func installerPayload(target: String, version: String, sha256Hex: String) -> Data {
        let cleanTarget = target.trimmingCharacters(in: .whitespacesAndNewlines)
        let trimmedVersion = version.trimmingCharacters(in: .whitespacesAndNewlines)
        let cleanVersion = trimmedVersion.hasPrefix("v")
            ? String(trimmedVersion.dropFirst())
            : trimmedVersion
        let cleanSHA = sha256Hex.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let statement =
            "\(installerPrefix)app \(appIdentifier)\ntarget \(cleanTarget)\nversion \(cleanVersion)\nsha256 \(cleanSHA)\n"
        return Data(statement.utf8)
    }

    /// Domain 4 (`update-<target>.json` -> `signature`, legacy MyGo V1):
    /// Raw 32-byte binary SHA-256 digest.
    public static func legacyArchivePayload(sha256Digest32: Data) throws -> Data {
        guard sha256Digest32.count == 32 else {
            throw UpdaterVerificationError.invalidSHA256DigestLength(actual: sha256Digest32.count)
        }
        return sha256Digest32
    }

    /// Domain 4 convenience overload accepting a 64-character hex string.
    public static func legacyArchivePayload(sha256Hex: String) throws -> Data {
        let digest = try decodeSHA256Hex(sha256Hex)
        return try legacyArchivePayload(sha256Digest32: digest)
    }

    /// Domain 5 (`update-<target>.json` -> `signature2`, MyGo V2 & FairyMac):
    /// Matches `MyGoFileStatement` in `scripts/release-tool/signing.go`:
    /// `"mygo-update-file-2\napp com.eloxt.fairy\nkind \(kind)\ntarget \(target)\nversion \(version)\nfrom \(from)\nsha256 \(sha256Hex.lowercased())\n"`.
    public static func archiveV2Payload(
        kind: String,
        target: String,
        version: String,
        from: String = "",
        sha256Hex: String
    ) throws -> Data {
        let digest = try decodeSHA256Hex(sha256Hex)
        return try archiveV2Payload(
            kind: kind,
            target: target,
            version: version,
            from: from,
            sha256Digest32: digest
        )
    }

    /// Domain 5 overload accepting a raw 32-byte SHA-256 digest.
    public static func archiveV2Payload(
        kind: String,
        target: String,
        version: String,
        from: String = "",
        sha256Digest32: Data
    ) throws -> Data {
        guard sha256Digest32.count == 32 else {
            throw UpdaterVerificationError.invalidSHA256DigestLength(actual: sha256Digest32.count)
        }
        let hexLower = encodeLowercaseHex(sha256Digest32)
        let statement =
            "\(archiveV2Prefix)app \(appIdentifier)\nkind \(kind)\ntarget \(target)\nversion \(version)\nfrom \(from)\nsha256 \(hexLower)\n"
        return Data(statement.utf8)
    }

    /// Decodes a strict 64-character hexadecimal SHA-256 digest into 32 raw bytes.
    public static func decodeSHA256Hex(_ hexString: String) throws -> Data {
        let trimmed = hexString.trimmingCharacters(in: .whitespacesAndNewlines)
        guard trimmed.count == 64, let data = decodeHex(trimmed), data.count == 32 else {
            throw UpdaterVerificationError.invalidSHA256Hex
        }
        return data
    }

    /// Encodes bytes as lowercase hexadecimal.
    public static func encodeLowercaseHex(_ data: Data) -> String {
        let digits: [UInt8] = Array("0123456789abcdef".utf8)
        var output = [UInt8]()
        output.reserveCapacity(data.count * 2)
        for byte in data {
            output.append(digits[Int(byte >> 4)])
            output.append(digits[Int(byte & 0x0F)])
        }
        return String(decoding: output, as: UTF8.self)
    }

    /// Decodes an even-length ASCII hexadecimal string into raw bytes.
    internal static func decodeHex(_ string: String) -> Data? {
        let utf8 = Array(string.utf8)
        guard !utf8.isEmpty, utf8.count % 2 == 0 else {
            return nil
        }
        var bytes = [UInt8]()
        bytes.reserveCapacity(utf8.count / 2)
        var index = 0
        while index < utf8.count {
            guard let hi = hexNibble(utf8[index]), let lo = hexNibble(utf8[index + 1]) else {
                return nil
            }
            bytes.append((hi << 4) | lo)
            index += 2
        }
        return Data(bytes)
    }

    private static func hexNibble(_ byte: UInt8) -> UInt8? {
        switch byte {
        case 48...57: return byte - 48       // '0'...'9'
        case 65...70: return byte - 65 + 10  // 'A'...'F'
        case 97...102: return byte - 97 + 10 // 'a'...'f'
        default: return nil
        }
    }
}

/// Pure `CryptoKit` Ed25519 verifier supporting all 5 Fairy Plan A+ signature domains.
public struct Ed25519Verifier: Sendable {
    public static let publicKeyByteCount = 32
    public static let signatureByteCount = 64

    public let rawPublicKey: Data
    private let publicKey: Curve25519.Signing.PublicKey

    /// Initializes a verifier from a 32-byte Ed25519 public key encoded as 64-char hex,
    /// Standard Base64, or RawURL Base64 (trailing whitespace/newlines tolerated).
    public init(publicKeyString: String) throws {
        let raw = try Self.decodeKeyMaterial(
            publicKeyString,
            expectedByteCount: Self.publicKeyByteCount,
            isPublicKey: true
        )
        try self.init(publicKeyData: raw)
    }

    /// Initializes a verifier from raw 32-byte Ed25519 public key data.
    public init(publicKeyData: Data) throws {
        guard !publicKeyData.isEmpty else {
            throw UpdaterVerificationError.emptyPublicKey
        }
        guard publicKeyData.count == Self.publicKeyByteCount else {
            throw UpdaterVerificationError.invalidPublicKeyLength(actual: publicKeyData.count)
        }
        do {
            self.publicKey = try Curve25519.Signing.PublicKey(rawRepresentation: publicKeyData)
            self.rawPublicKey = publicKeyData
        } catch {
            throw UpdaterVerificationError.invalidPublicKeyFormat
        }
    }

    // MARK: - Domain Verifiers

    /// Verifies Domain 1 (`latest.json.sig`) over `"fairy-latest-v1\n" + rawJSON`.
    public func verifyLatestManifest(rawJSON: Data, signature: String) throws {
        let payload = Ed25519Domain.latestManifestPayload(rawJSON)
        try verify(payload: payload, signatureString: signature, domain: .latestManifest)
    }

    /// Verifies Domain 2 (`SHA256SUMS.txt.sig`) over `"fairy-sha256sums-v1\n" + rawSums`.
    public func verifySHA256Sums(rawSums: Data, signature: String) throws {
        let payload = Ed25519Domain.sha256SumsPayload(rawSums)
        try verify(payload: payload, signatureString: signature, domain: .sha256Sums)
    }

    /// Verifies Domain 3 (`platforms.<target>.installer_sig`) for `.dmg` fallback installers.
    public func verifyInstaller(
        target: String,
        version: String,
        sha256Hex: String,
        signature: String
    ) throws {
        // Validate SHA-256 hex format strictly before checking the signature.
        _ = try Ed25519Domain.decodeSHA256Hex(sha256Hex)
        let payload = Ed25519Domain.installerPayload(
            target: target,
            version: version,
            sha256Hex: sha256Hex
        )
        try verify(payload: payload, signatureString: signature, domain: .installer)
    }

    /// Verifies Domain 4 (`update-<target>.json` -> `signature`) over raw 32-byte SHA-256 digest.
    public func verifyLegacyArchiveV1(sha256Digest32: Data, signature: String) throws {
        let payload = try Ed25519Domain.legacyArchivePayload(sha256Digest32: sha256Digest32)
        try verify(payload: payload, signatureString: signature, domain: .legacyArchiveV1)
    }

    /// Verifies Domain 4 (`update-<target>.json` -> `signature`) using a 64-char SHA-256 hex string.
    public func verifyLegacyArchiveV1(sha256Hex: String, signature: String) throws {
        let payload = try Ed25519Domain.legacyArchivePayload(sha256Hex: sha256Hex)
        try verify(payload: payload, signatureString: signature, domain: .legacyArchiveV1)
    }

    /// Verifies Domain 5 (`update-<target>.json` -> `signature2`) using a 64-char SHA-256 hex string.
    public func verifyArchiveV2(
        kind: String,
        target: String,
        version: String,
        from: String = "",
        sha256Hex: String,
        signature: String
    ) throws {
        let payload = try Ed25519Domain.archiveV2Payload(
            kind: kind,
            target: target,
            version: version,
            from: from,
            sha256Hex: sha256Hex
        )
        try verify(payload: payload, signatureString: signature, domain: .archiveV2)
    }

    /// Verifies Domain 5 (`update-<target>.json` -> `signature2`) using a raw 32-byte SHA-256 digest.
    public func verifyArchiveV2(
        kind: String,
        target: String,
        version: String,
        from: String = "",
        sha256Digest32: Data,
        signature: String
    ) throws {
        let payload = try Ed25519Domain.archiveV2Payload(
            kind: kind,
            target: target,
            version: version,
            from: from,
            sha256Digest32: sha256Digest32
        )
        try verify(payload: payload, signatureString: signature, domain: .archiveV2)
    }

    // MARK: - Decoding & Low-Level Verification

    /// Decodes a 64-byte Ed25519 signature from 128-char hex, Standard Base64, or RawURL Base64.
    public static func decodeSignature(_ signatureString: String) throws -> Data {
        try decodeKeyMaterial(
            signatureString,
            expectedByteCount: signatureByteCount,
            isPublicKey: false
        )
    }

    /// Decodes a 32-byte Ed25519 public key from 64-char hex, Standard Base64, or RawURL Base64.
    public static func decodePublicKey(_ publicKeyString: String) throws -> Data {
        try decodeKeyMaterial(
            publicKeyString,
            expectedByteCount: publicKeyByteCount,
            isPublicKey: true
        )
    }

    private func verify(
        payload: Data,
        signatureString: String,
        domain: Ed25519VerificationDomain
    ) throws {
        let signatureBytes = try Self.decodeSignature(signatureString)
        guard publicKey.isValidSignature(signatureBytes, for: payload) else {
            throw UpdaterVerificationError.signatureVerificationFailed(domain: domain)
        }
    }

    private static func decodeKeyMaterial(
        _ input: String,
        expectedByteCount: Int,
        isPublicKey: Bool
    ) throws -> Data {
        let trimmed = input.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else {
            throw isPublicKey
                ? UpdaterVerificationError.emptyPublicKey
                : UpdaterVerificationError.emptySignature
        }

        // Reject embedded whitespace or newlines inside the encoded value.
        if trimmed.rangeOfCharacter(from: .whitespacesAndNewlines) != nil {
            throw isPublicKey
                ? UpdaterVerificationError.invalidPublicKeyFormat
                : UpdaterVerificationError.invalidSignatureFormat
        }

        // Hex fast path: 64 hex chars for 32-byte key, 128 hex chars for 64-byte signature.
        // Base64 lengths for 32/64 bytes are 43-44 and 86-88, so hex lengths never collide.
        if trimmed.count == expectedByteCount * 2, let hexData = Ed25519Domain.decodeHex(trimmed) {
            guard hexData.count == expectedByteCount else {
                throw isPublicKey
                    ? UpdaterVerificationError.invalidPublicKeyLength(actual: hexData.count)
                    : UpdaterVerificationError.invalidSignatureLength(actual: hexData.count)
            }
            return hexData
        }

        // Try Standard Base64, then URL-safe / RawURL Base64.
        guard let decoded = decodeStrictBase64OrRawURL(trimmed) else {
            throw isPublicKey
                ? UpdaterVerificationError.invalidPublicKeyFormat
                : UpdaterVerificationError.invalidSignatureFormat
        }

        guard decoded.count == expectedByteCount else {
            throw isPublicKey
                ? UpdaterVerificationError.invalidPublicKeyLength(actual: decoded.count)
                : UpdaterVerificationError.invalidSignatureLength(actual: decoded.count)
        }

        return decoded
    }

    private static func decodeStrictBase64OrRawURL(_ text: String) -> Data? {
        let utf8 = Array(text.utf8)
        guard !utf8.isEmpty else { return nil }

        let hasStandardSpecials = utf8.contains(43) || utf8.contains(47) // '+' or '/'
        let hasURLSpecials = utf8.contains(45) || utf8.contains(95)      // '-' or '_'
        if hasStandardSpecials && hasURLSpecials {
            return nil
        }

        // Validate every byte belongs strictly to the Base64 / URL-safe Base64 alphabet + '='.
        var firstPadIndex: Int?
        for (idx, byte) in utf8.enumerated() {
            let isAlphaNum =
                (byte >= 65 && byte <= 90) ||  // 'A'...'Z'
                (byte >= 97 && byte <= 122) || // 'a'...'z'
                (byte >= 48 && byte <= 57)     // '0'...'9'
            let isSpecial = byte == 43 || byte == 47 || byte == 45 || byte == 95
            if byte == 61 { // '='
                if firstPadIndex == nil {
                    firstPadIndex = idx
                }
                continue
            }
            // No non-'=' character may appear after padding begins.
            if firstPadIndex != nil {
                return nil
            }
            if !isAlphaNum && !isSpecial {
                return nil
            }
        }

        let hasPadding = firstPadIndex != nil
        if let padStart = firstPadIndex {
            let padCount = utf8.count - padStart
            guard padCount == 1 || padCount == 2 else { return nil }
            guard utf8.count % 4 == 0 else { return nil }
        } else {
            // Unpadded inputs are strictly RawURL Base64 (no '+' or '/').
            guard !hasStandardSpecials else { return nil }
            guard utf8.count % 4 != 1 else { return nil }
        }

        var normalized = text
        if hasURLSpecials {
            normalized = normalized
                .replacingOccurrences(of: "-", with: "+")
                .replacingOccurrences(of: "_", with: "/")
        }
        if !hasPadding {
            let remainder = normalized.count % 4
            if remainder > 0 {
                normalized.append(String(repeating: "=", count: 4 - remainder))
            }
        }

        guard let decoded = Data(base64Encoded: normalized) else {
            return nil
        }

        // Enforce strict canonical re-encoding equality (rejects non-zero trailing bits & excess '=').
        let canonicalStandard = decoded.base64EncodedString()
        if hasPadding {
            if hasURLSpecials {
                let canonicalPaddedURL = canonicalStandard
                    .replacingOccurrences(of: "+", with: "-")
                    .replacingOccurrences(of: "/", with: "_")
                guard canonicalPaddedURL == text else { return nil }
            } else {
                guard canonicalStandard == text else { return nil }
            }
        } else {
            let canonicalRawURL = canonicalStandard
                .replacingOccurrences(of: "+", with: "-")
                .replacingOccurrences(of: "/", with: "_")
                .trimmingCharacters(in: CharacterSet(charactersIn: "="))
            guard canonicalRawURL == text else { return nil }
        }

        return decoded
    }
}
