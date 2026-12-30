import FairyCore
import Foundation
import Security

/// Keychain-backed `SecureTokenStore` using `kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly`.
/// Supports service/account injection for deterministic tests and never logs secret tokens.
public actor KeychainTokenStore: SecureTokenStore {
    public let service: String
    public let account: String

    public init(service: String = "com.fairy.app.auth", account: String = "primary-session") {
        self.service = service
        self.account = account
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
        guard status == errSecSuccess, let data = item as? Data else {
            return nil
        }
        return try? FairyJSON.decoder.decode(AuthCredentials.self, from: data)
    }

    public func save(_ credentials: AuthCredentials) async throws {
        let data = try FairyJSON.encoder.encode(credentials)
        let baseQuery: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
        ]
        SecItemDelete(baseQuery as CFDictionary)

        var addQuery = baseQuery
        addQuery[kSecValueData as String] = data
        addQuery[kSecAttrAccessible as String] = kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly

        let status = SecItemAdd(addQuery as CFDictionary, nil)
        guard status == errSecSuccess else {
            throw KeychainError.osStatus(status)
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
            throw KeychainError.osStatus(status)
        }
    }

    public enum KeychainError: Error, Sendable {
        case osStatus(OSStatus)
    }
}
