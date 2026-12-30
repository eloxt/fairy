import FairyCore
import Foundation
import Security

/// Abstraction over macOS Security Keychain calls so primary + legacy fallback logic
/// can be verified deterministically in unit tests without triggering macOS Keychain UI prompts.
public protocol KeychainStorageBackend: Sendable {
    func readData(service: String, account: String) throws -> Data?
    func writeData(_ data: Data, service: String, account: String) throws
    func deleteData(service: String, account: String) throws
}

/// Production macOS Keychain backend backed by `SecItemCopyMatching` / `SecItemUpdate` / `SecItemAdd` / `SecItemDelete`.
public struct SystemKeychainBackend: KeychainStorageBackend {
    public init() {}

    public func readData(service: String, account: String) throws -> Data? {
        let query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
            kSecReturnData as String: true,
            kSecMatchLimit as String: kSecMatchLimitOne,
        ]

        var item: CFTypeRef?
        let status = SecItemCopyMatching(query as CFDictionary, &item)
        if status == errSecItemNotFound {
            return nil
        }
        if status == errSecInteractionNotAllowed {
            throw KeychainTokenStore.KeychainError.interactionNotAllowed
        }
        guard status == errSecSuccess else {
            throw KeychainTokenStore.KeychainError.osStatus(status)
        }
        guard let data = item as? Data else {
            throw KeychainTokenStore.KeychainError.decodingFailed
        }
        return data
    }

    public func writeData(_ data: Data, service: String, account: String) throws {
        let baseQuery: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
        ]
        let updateAttributes: [String: Any] = [
            kSecValueData as String: data,
            kSecAttrAccessible as String: kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly,
        ]

        let updateStatus = SecItemUpdate(baseQuery as CFDictionary, updateAttributes as CFDictionary)
        if updateStatus == errSecSuccess {
            return
        }
        if updateStatus != errSecItemNotFound {
            if updateStatus == errSecInteractionNotAllowed {
                throw KeychainTokenStore.KeychainError.interactionNotAllowed
            }
            throw KeychainTokenStore.KeychainError.osStatus(updateStatus)
        }

        var addQuery = baseQuery
        addQuery[kSecValueData as String] = data
        addQuery[kSecAttrAccessible as String] = kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly

        let addStatus = SecItemAdd(addQuery as CFDictionary, nil)
        if addStatus == errSecInteractionNotAllowed {
            throw KeychainTokenStore.KeychainError.interactionNotAllowed
        }
        guard addStatus == errSecSuccess else {
            throw KeychainTokenStore.KeychainError.osStatus(addStatus)
        }
    }

    public func deleteData(service: String, account: String) throws {
        let query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
        ]
        let status = SecItemDelete(query as CFDictionary)
        guard status == errSecSuccess || status == errSecItemNotFound else {
            if status == errSecInteractionNotAllowed {
                throw KeychainTokenStore.KeychainError.interactionNotAllowed
            }
            throw KeychainTokenStore.KeychainError.osStatus(status)
        }
    }
}

/// macOS Keychain-backed `FairyCore.SecureTokenStore`.
/// - Primary service is strictly `"com.eloxt.fairy"`.
/// - On first read miss (before any `save()` or `clear()` tombstone), falls back read-only to legacy MyGo
///   service `"fairy"` — checking `"fairyrefresh_token"` first (matching `desktop/main.go` + `desktop/model/secrets.go`)
///   and `"fairy.v1.refresh_token"` as secondary compatibility fallback.
/// - `save(_:)` and `clear()` write a persistent tombstone under the primary service (`"\(account).legacy_migrated"`)
///   and `clear()` also best-effort removes legacy `"fairy"` keys so logged-out / 403-blocked credentials
///   can never resurrect on subsequent cold launches.
public actor KeychainTokenStore: SecureTokenStore {
    public static let primaryService = "com.eloxt.fairy"
    public static let legacyService = "fairy"
    /// Exact MyGo desktop Keychain account key (`NewKeychainSecretStore("fairy")` + `"refresh_token"`).
    public static let legacyMyGoRefreshAccount = "fairyrefresh_token"
    /// Secondary legacy compatibility account key.
    public static let legacyRefreshAccount = "fairy.v1.refresh_token"
    public static let legacyFallbackRefreshAccounts: [String] = [
        legacyMyGoRefreshAccount,
        legacyRefreshAccount,
    ]

    public nonisolated let service: String
    public nonisolated let legacyFallbackService: String?
    public nonisolated let account: String
    public nonisolated let fallbackDeviceID: String
    private let backend: any KeychainStorageBackend

    public nonisolated var legacyTombstoneAccount: String {
        "\(account).legacy_migrated"
    }

    public init(
        service: String = KeychainTokenStore.primaryService,
        legacyFallbackService: String? = KeychainTokenStore.legacyService,
        account: String = "primary-session",
        fallbackDeviceID: String = "",
        backend: any KeychainStorageBackend = SystemKeychainBackend()
    ) {
        self.service = service
        self.legacyFallbackService = legacyFallbackService
        self.account = account
        self.fallbackDeviceID = fallbackDeviceID
        self.backend = backend
    }

    public static func accountKey(forServerURL rawURL: String) -> String {
        let normalized: String
        if let valid = try? ServerURLValidator.validateAndNormalize(rawURL) {
            normalized = valid.absoluteString.lowercased()
        } else {
            normalized = rawURL.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        }
        return "session:\(normalized)"
    }

    public func load() async throws -> AuthCredentials? {
        if let primaryData = try backend.readData(service: service, account: account) {
            return try decodeCredentials(from: primaryData)
        }

        // Never fall back to legacy `"fairy"` once migration or explicit logout/clear has been recorded.
        if hasLegacyTombstone() {
            return nil
        }

        // One-shot compatibility fallback to legacy MyGo Keychain service `"fairy"`.
        if let legacyService = legacyFallbackService, legacyService != service {
            if let legacyData = try? backend.readData(service: legacyService, account: account),
               let creds = try? decodeCredentials(from: legacyData) {
                return creds
            }
            for legacyAccount in Self.legacyFallbackRefreshAccounts {
                if let legacyRefreshData = try? backend.readData(service: legacyService, account: legacyAccount),
                   let rawRefresh = String(data: legacyRefreshData, encoding: .utf8)?
                       .trimmingCharacters(in: .whitespacesAndNewlines),
                   !rawRefresh.isEmpty {
                    return AuthCredentials(
                        accessToken: "",
                        accessExpiresAt: Date.distantPast,
                        refreshToken: rawRefresh,
                        refreshExpiresAt: Date.distantFuture,
                        deviceID: fallbackDeviceID,
                        userID: ""
                    )
                }
            }
        }

        return nil
    }

    public func save(_ credentials: AuthCredentials) async throws {
        let data = try FairyJSON.encoder.encode(credentials)
        try backend.writeData(data, service: service, account: account)
        writeLegacyTombstone()
    }

    public func clear() async throws {
        try backend.deleteData(service: service, account: account)
        writeLegacyTombstone()
        // Best-effort clear any legacy MyGo refresh credentials across both the primary
        // service and all known legacy MyGo Keychain services so old tokens cannot linger.
        var servicesToScrub = Set<String>(LegacyMyGoMigrator.defaultLegacyKeychainServices)
        servicesToScrub.insert(service)
        if let legacyService = legacyFallbackService, !legacyService.isEmpty {
            servicesToScrub.insert(legacyService)
        }
        for targetService in servicesToScrub {
            if targetService != service {
                try? backend.deleteData(service: targetService, account: account)
            }
            for legacyAccount in Self.legacyFallbackRefreshAccounts {
                try? backend.deleteData(service: targetService, account: legacyAccount)
            }
        }
    }

    private func hasLegacyTombstone() -> Bool {
        guard let marker = try? backend.readData(service: service, account: legacyTombstoneAccount) else {
            return false
        }
        return !marker.isEmpty
    }

    private func writeLegacyTombstone() {
        try? backend.writeData(Data("1".utf8), service: service, account: legacyTombstoneAccount)
    }

    private func decodeCredentials(from data: Data) throws -> AuthCredentials {
        do {
            return try FairyJSON.decoder.decode(AuthCredentials.self, from: data)
        } catch {
            throw KeychainError.decodingFailed
        }
    }

    /// Loads or creates a persistent `deviceID` stored in Keychain (`com.eloxt.fairy.device`)
    /// with graceful fallback to `UserDefaults`.
    public static func loadOrCreateDeviceID(
        service: String = "com.eloxt.fairy.device",
        account: String = "device-id",
        defaults: UserDefaults = .standard,
        defaultsKey: String = "com.eloxt.fairy.deviceID",
        backend: (any KeychainStorageBackend)? = nil
    ) -> String {
        if let backend {
            if let data = try? backend.readData(service: service, account: account),
               let stored = String(data: data, encoding: .utf8),
               !stored.isEmpty {
                if defaults.string(forKey: defaultsKey) != stored {
                    defaults.set(stored, forKey: defaultsKey)
                }
                return stored
            }
        }

        let resolved: String
        if let existing = defaults.string(forKey: defaultsKey), !existing.isEmpty {
            resolved = existing
        } else {
            resolved = UUID().uuidString
            defaults.set(resolved, forKey: defaultsKey)
        }

        if let backend, let data = resolved.data(using: .utf8) {
            try? backend.writeData(data, service: service, account: account)
        }
        return resolved
    }

    public enum KeychainError: Error, Equatable, Sendable {
        case interactionNotAllowed
        case decodingFailed
        case osStatus(OSStatus)
    }
}

/// Alias to `FairyCore.InMemoryTokenStore` for test suites avoiding macOS Keychain prompts.
public typealias MacInMemoryTokenStore = InMemoryTokenStore
