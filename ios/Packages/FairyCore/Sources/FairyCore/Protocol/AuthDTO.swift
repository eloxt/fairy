import Foundation

public enum UserRole: FairyWireEnum {
    case owner
    case admin
    case user
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "owner": self = .owner
        case "admin": self = .admin
        case "user": self = .user
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .owner: return "owner"
        case .admin: return "admin"
        case .user: return "user"
        case .unknown(let value): return value
        }
    }
}

public enum UserStatus: FairyWireEnum {
    case pending
    case active
    case rejected
    case disabled
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "pending": self = .pending
        case "active": self = .active
        case "rejected": self = .rejected
        case "disabled": self = .disabled
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .pending: return "pending"
        case .active: return "active"
        case .rejected: return "rejected"
        case .disabled: return "disabled"
        case .unknown(let value): return value
        }
    }
}

public enum DevicePlatform: String, Sendable, Codable, Equatable, Hashable {
    case macos
    case windows
    case linux
    case ios
    case android
    case web
    case unknown

    public static func normalize(_ raw: String) -> DevicePlatform {
        DevicePlatform(rawValue: raw.lowercased().trimmingCharacters(in: .whitespacesAndNewlines)) ?? .unknown
    }
}

public struct UserDTO: Sendable, Codable, Equatable {
    public let id: String
    public let email: String
    public let nickname: String
    public let signupNote: String?
    public let role: UserRole
    public let status: UserStatus
    public let tokenVersion: Int
    public let avatarURL: String?
    public let avatarUpdatedAt: Date?
    public let reviewedBy: String?
    public let reviewedAt: Date?
    public let createdAt: Date
    public let updatedAt: Date

    enum CodingKeys: String, CodingKey {
        case id
        case email
        case nickname
        case signupNote = "signup_note"
        case role
        case status
        case tokenVersion = "token_version"
        case avatarURL = "avatar_url"
        case avatarUpdatedAt = "avatar_updated_at"
        case reviewedBy = "reviewed_by"
        case reviewedAt = "reviewed_at"
        case createdAt = "created_at"
        case updatedAt = "updated_at"
    }

    public init(
        id: String,
        email: String,
        nickname: String,
        signupNote: String? = nil,
        role: UserRole = .user,
        status: UserStatus = .active,
        tokenVersion: Int = 1,
        avatarURL: String? = nil,
        avatarUpdatedAt: Date? = nil,
        reviewedBy: String? = nil,
        reviewedAt: Date? = nil,
        createdAt: Date = Date(),
        updatedAt: Date = Date()
    ) {
        self.id = id
        self.email = email
        self.nickname = nickname
        self.signupNote = signupNote
        self.role = role
        self.status = status
        self.tokenVersion = tokenVersion
        self.avatarURL = avatarURL
        self.avatarUpdatedAt = avatarUpdatedAt
        self.reviewedBy = reviewedBy
        self.reviewedAt = reviewedAt
        self.createdAt = createdAt
        self.updatedAt = updatedAt
    }
}

public struct RegisterRequest: Sendable, Codable, Equatable {
    public let email: String
    public let password: String
    public let nickname: String
    public let signupNote: String?

    enum CodingKeys: String, CodingKey {
        case email
        case password
        case nickname
        case signupNote = "signup_note"
    }

    public init(email: String, password: String, nickname: String, signupNote: String? = nil) {
        self.email = email
        self.password = password
        self.nickname = nickname
        self.signupNote = signupNote
    }
}

public struct RegisterResponse: Sendable, Codable, Equatable {
    public let user: UserDTO

    public init(user: UserDTO) {
        self.user = user
    }
}

public struct LoginRequest: Sendable, Codable, Equatable {
    public let email: String
    public let password: String
    public let deviceID: String?
    public let platform: DevicePlatform?

    enum CodingKeys: String, CodingKey {
        case email
        case password
        case deviceID = "device_id"
        case platform
    }

    public init(
        email: String,
        password: String,
        deviceID: String? = nil,
        platform: DevicePlatform? = .ios
    ) {
        self.email = email
        self.password = password
        self.deviceID = deviceID
        self.platform = platform
    }
}

public struct AuthResponse: Sendable, Codable, Equatable {
    public let accessToken: String
    public let accessExpiresAt: Date
    public let refreshToken: String
    public let refreshExpiresAt: Date
    public let user: UserDTO

    enum CodingKeys: String, CodingKey {
        case accessToken = "access_token"
        case accessExpiresAt = "access_expires_at"
        case refreshToken = "refresh_token"
        case refreshExpiresAt = "refresh_expires_at"
        case user
    }

    public init(
        accessToken: String,
        accessExpiresAt: Date,
        refreshToken: String,
        refreshExpiresAt: Date,
        user: UserDTO
    ) {
        self.accessToken = accessToken
        self.accessExpiresAt = accessExpiresAt
        self.refreshToken = refreshToken
        self.refreshExpiresAt = refreshExpiresAt
        self.user = user
    }
}

public typealias AuthTokenResponse = AuthResponse

public struct RefreshRequest: Sendable, Codable, Equatable {
    public let refreshToken: String
    public let deviceID: String?
    public let platform: DevicePlatform?

    enum CodingKeys: String, CodingKey {
        case refreshToken = "refresh_token"
        case deviceID = "device_id"
        case platform
    }

    public init(
        refreshToken: String,
        deviceID: String? = nil,
        platform: DevicePlatform? = .ios
    ) {
        self.refreshToken = refreshToken
        self.deviceID = deviceID
        self.platform = platform
    }
}

public struct LogoutRequest: Sendable, Codable, Equatable {
    public let refreshToken: String?
    public let allDevices: Bool?

    enum CodingKeys: String, CodingKey {
        case refreshToken = "refresh_token"
        case allDevices = "all_devices"
    }

    public init(refreshToken: String? = nil, allDevices: Bool? = nil) {
        self.refreshToken = refreshToken
        self.allDevices = allDevices
    }
}

public struct ResetPasswordRequest: Sendable, Codable, Equatable {
    public let email: String
    public let code: String
    public let newPassword: String

    enum CodingKeys: String, CodingKey {
        case email
        case code
        case newPassword = "new_password"
    }

    public init(email: String, code: String, newPassword: String) {
        self.email = email
        self.code = code
        self.newPassword = newPassword
    }
}

public struct ChangePasswordRequest: Sendable, Codable, Equatable {
    public let currentPassword: String
    public let newPassword: String

    enum CodingKeys: String, CodingKey {
        case currentPassword = "current_password"
        case newPassword = "new_password"
    }

    public init(currentPassword: String, newPassword: String) {
        self.currentPassword = currentPassword
        self.newPassword = newPassword
    }
}

public struct ChangePasswordResponse: Sendable, Codable, Equatable {
    public let ok: Bool
    public let revokedOtherSessions: Int

    enum CodingKeys: String, CodingKey {
        case ok
        case revokedOtherSessions = "revoked_other_sessions"
    }

    public init(ok: Bool, revokedOtherSessions: Int) {
        self.ok = ok
        self.revokedOtherSessions = revokedOtherSessions
    }
}

public struct MeResponse: Sendable, Codable, Equatable {
    public let user: UserDTO
    public let activeModelSupportsVision: Bool

    enum CodingKeys: String, CodingKey {
        case user
        case activeModelSupportsVision = "active_model_supports_vision"
    }

    public init(user: UserDTO, activeModelSupportsVision: Bool) {
        self.user = user
        self.activeModelSupportsVision = activeModelSupportsVision
    }
}
