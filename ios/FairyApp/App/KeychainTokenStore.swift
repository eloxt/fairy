import FairyCore
import Foundation
import Security

/// Keychain-backed `SecureTokenStore` using `kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly`.
/// Supports server-URL account scoping, atomic `SecItemUpdate`-first writes (no delete+add loss window),
/// distinct error reporting for locked-device `errSecInteractionNotAllowed`, and Keychain-backed `deviceID`.
public actor KeychainTokenStore: SecureTokenStore {
    public let service: String
    public let account: String

    public init(service: String = "com.fairy.app.auth", account: String = "primary-session") {
        self.service = service
        self.account = account
    }

    /// Produces a deterministic, server-scoped Keychain account identifier so credentials
    /// from one Fairy server can never be sent to or clobbered by another server.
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
            throw KeychainError.interactionNotAllowed
        }
        guard status == errSecSuccess else {
            throw KeychainError.osStatus(status)
        }
        guard let data = item as? Data else {
            throw KeychainError.decodingFailed
        }
        do {
            return try FairyJSON.decoder.decode(AuthCredentials.self, from: data)
        } catch {
            throw KeychainError.decodingFailed
        }
    }

    public func save(_ credentials: AuthCredentials) async throws {
        let data = try FairyJSON.encoder.encode(credentials)
        let baseQuery: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
        ]
        let updateAttributes: [String: Any] = [
            kSecValueData as String: data,
            kSecAttrAccessible as String: kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly,
        ]

        // Atomic in-place update first so an interruption never leaves the user with deleted credentials.
        let updateStatus = SecItemUpdate(baseQuery as CFDictionary, updateAttributes as CFDictionary)
        if updateStatus == errSecSuccess {
            return
        }
        if updateStatus != errSecItemNotFound {
            if updateStatus == errSecInteractionNotAllowed {
                throw KeychainError.interactionNotAllowed
            }
            throw KeychainError.osStatus(updateStatus)
        }

        var addQuery = baseQuery
        addQuery[kSecValueData as String] = data
        addQuery[kSecAttrAccessible as String] = kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly

        let addStatus = SecItemAdd(addQuery as CFDictionary, nil)
        if addStatus == errSecInteractionNotAllowed {
            throw KeychainError.interactionNotAllowed
        }
        guard addStatus == errSecSuccess else {
            throw KeychainError.osStatus(addStatus)
        }
    }

    public func clear() async throws {
        let query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
        ]
        let status = SecItemDelete(query as CFDictionary)
        guard status == errSecSuccess || status == errSecItemNotFound else {
            if status == errSecInteractionNotAllowed {
                throw KeychainError.interactionNotAllowed
            }
            throw KeychainError.osStatus(status)
        }
    }

    /// Loads or creates a persistent `deviceID` stored in Keychain (`AfterFirstUnlockThisDeviceOnly`),
    /// migrating any legacy `UserDefaults` value and falling back gracefully if Keychain is unavailable.
    public static func loadOrCreateDeviceID(
        service: String = "com.fairy.app.device",
        account: String = "device-id",
        defaults: UserDefaults = .standard,
        defaultsKey: String = "com.fairy.app.deviceID"
    ) -> String {
        let query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
            kSecReturnData as String: true,
            kSecMatchLimit as String: kSecMatchLimitOne,
        ]
        var item: CFTypeRef?
        let status = SecItemCopyMatching(query as CFDictionary, &item)
        if status == errSecSuccess,
           let data = item as? Data,
           let stored = String(data: data, encoding: .utf8),
           !stored.isEmpty {
            if defaults.string(forKey: defaultsKey) != stored {
                defaults.set(stored, forKey: defaultsKey)
            }
            return stored
        }

        let resolved: String
        if let legacy = defaults.string(forKey: defaultsKey), !legacy.isEmpty {
            resolved = legacy
        } else {
            resolved = UUID().uuidString
            defaults.set(resolved, forKey: defaultsKey)
        }

        if let data = resolved.data(using: .utf8) {
            let baseQuery: [String: Any] = [
                kSecClass as String: kSecClassGenericPassword,
                kSecAttrService as String: service,
                kSecAttrAccount as String: account,
            ]
            let updateStatus = SecItemUpdate(
                baseQuery as CFDictionary,
                [
                    kSecValueData as String: data,
                    kSecAttrAccessible as String: kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly,
                ] as CFDictionary
            )
            if updateStatus == errSecItemNotFound {
                var addQuery = baseQuery
                addQuery[kSecValueData as String] = data
                addQuery[kSecAttrAccessible as String] = kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly
                _ = SecItemAdd(addQuery as CFDictionary, nil)
            }
        }
        return resolved
    }

    public enum KeychainError: Error, Equatable, Sendable {
        case interactionNotAllowed
        case decodingFailed
        case osStatus(OSStatus)
    }
}
