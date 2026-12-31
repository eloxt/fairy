import Foundation

// MARK: - Hosted Email Integration (`shared/protocol/email.go`)

public enum EmailTLSMode: FairyWireEnum {
    case tls
    case starttls
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue.lowercased() {
        case "tls": self = .tls
        case "starttls": self = .starttls
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .tls: return "tls"
        case .starttls: return "starttls"
        case .unknown(let value): return value
        }
    }
}

public enum EmailAccountStatus: FairyWireEnum {
    case connected
    case needsReauth
    case error
    case disabled
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue.lowercased() {
        case "connected": self = .connected
        case "needs_reauth": self = .needsReauth
        case "error": self = .error
        case "disabled": self = .disabled
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .connected: return "connected"
        case .needsReauth: return "needs_reauth"
        case .error: return "error"
        case .disabled: return "disabled"
        case .unknown(let value): return value
        }
    }
}

public struct EmailProviderPresetDTO: Sendable, Codable, Equatable, Identifiable {
    public let presetID: String
    public let displayName: String
    @NullSafeArray public var domains: [String]
    public let imapHost: String
    public let imapPort: Int
    public let imapTLSMode: EmailTLSMode
    public let smtpHost: String
    public let smtpPort: Int
    public let smtpTLSMode: EmailTLSMode
    public let authHintZH: String
    public let authHintEN: String
    public let requiresIMAPID: Bool

    public var id: String { presetID }

    enum CodingKeys: String, CodingKey {
        case presetID = "preset_id"
        case displayName = "display_name"
        case domains
        case imapHost = "imap_host"
        case imapPort = "imap_port"
        case imapTLSMode = "imap_tls_mode"
        case smtpHost = "smtp_host"
        case smtpPort = "smtp_port"
        case smtpTLSMode = "smtp_tls_mode"
        case authHintZH = "auth_hint_zh"
        case authHintEN = "auth_hint_en"
        case requiresIMAPID = "requires_imap_id"
    }

    public init(
        presetID: String,
        displayName: String,
        domains: [String] = [],
        imapHost: String,
        imapPort: Int,
        imapTLSMode: EmailTLSMode = .tls,
        smtpHost: String,
        smtpPort: Int,
        smtpTLSMode: EmailTLSMode = .tls,
        authHintZH: String = "",
        authHintEN: String = "",
        requiresIMAPID: Bool = false
    ) {
        self.presetID = presetID
        self.displayName = displayName
        self._domains = NullSafeArray(wrappedValue: domains)
        self.imapHost = imapHost
        self.imapPort = imapPort
        self.imapTLSMode = imapTLSMode
        self.smtpHost = smtpHost
        self.smtpPort = smtpPort
        self.smtpTLSMode = smtpTLSMode
        self.authHintZH = authHintZH
        self.authHintEN = authHintEN
        self.requiresIMAPID = requiresIMAPID
    }

    public func authHint(locale: String? = nil) -> String {
        let code = FairyLanguagePreference.normalizeBundleCode(locale)
        if code == "en" {
            return authHintEN.isEmpty ? authHintZH : authHintEN
        }
        return authHintZH.isEmpty ? authHintEN : authHintZH
    }

    public static let builtInFallbackPresets: [EmailProviderPresetDTO] = [
        EmailProviderPresetDTO(
            presetID: "gmail", displayName: "Gmail", domains: ["gmail.com", "googlemail.com"],
            imapHost: "imap.gmail.com", imapPort: 993, imapTLSMode: .tls,
            smtpHost: "smtp.gmail.com", smtpPort: 465, smtpTLSMode: .tls,
            authHintZH: "请前往 Google 账号 → 安全性 → 两步验证 → 应用专用密码生成 16 位密码。",
            authHintEN: "Generate a 16-character App Password in Google Account → Security → 2-Step Verification."
        ),
        EmailProviderPresetDTO(
            presetID: "icloud", displayName: "iCloud Mail", domains: ["icloud.com", "me.com", "mac.com"],
            imapHost: "imap.mail.me.com", imapPort: 993, imapTLSMode: .tls,
            smtpHost: "smtp.mail.me.com", smtpPort: 587, smtpTLSMode: .starttls,
            authHintZH: "请前往 account.apple.com → 登录与安全 → App 专用密码生成专用密码。",
            authHintEN: "Generate an App-Specific Password at account.apple.com → Sign-In and Security."
        ),
        EmailProviderPresetDTO(
            presetID: "outlook", displayName: "Outlook / Hotmail", domains: ["outlook.com", "hotmail.com", "live.com", "msn.com"],
            imapHost: "outlook.office365.com", imapPort: 993, imapTLSMode: .tls,
            smtpHost: "smtp.office365.com", smtpPort: 587, smtpTLSMode: .starttls,
            authHintZH: "请使用开启 IMAP 后的应用密码或 Microsoft 账户安全凭证。",
            authHintEN: "Use an app password or enabled IMAP credentials from your Microsoft account security settings."
        ),
        EmailProviderPresetDTO(
            presetID: "qq", displayName: "QQ 邮箱 / QQ Mail", domains: ["qq.com", "foxmail.com"],
            imapHost: "imap.qq.com", imapPort: 993, imapTLSMode: .tls,
            smtpHost: "smtp.qq.com", smtpPort: 465, smtpTLSMode: .tls,
            authHintZH: "请前往 QQ 邮箱网页版 → 设置 → 账号 → 开启 IMAP/SMTP 服务，并填写生成的 16 位授权码（非登录密码）。",
            authHintEN: "Enable IMAP/SMTP in QQ Mail Web → Settings → Account and enter the 16-character authorization code."
        ),
        EmailProviderPresetDTO(
            presetID: "netease_163", displayName: "网易 163 邮箱", domains: ["163.com"],
            imapHost: "imap.163.com", imapPort: 993, imapTLSMode: .tls,
            smtpHost: "smtp.163.com", smtpPort: 465, smtpTLSMode: .tls,
            authHintZH: "请前往网易 163 邮箱网页版 → 设置 → POP3/SMTP/IMAP → 开启 IMAP/SMTP 服务并填写客户端授权密码。",
            authHintEN: "Enable IMAP/SMTP in NetEase 163 Webmail → Settings → POP3/SMTP/IMAP and use the client authorization password.",
            requiresIMAPID: true
        ),
        EmailProviderPresetDTO(
            presetID: "netease_126", displayName: "网易 126 邮箱", domains: ["126.com"],
            imapHost: "imap.126.com", imapPort: 993, imapTLSMode: .tls,
            smtpHost: "smtp.126.com", smtpPort: 465, smtpTLSMode: .tls,
            authHintZH: "请前往网易 126 邮箱网页版 → 设置 → POP3/SMTP/IMAP → 开启 IMAP/SMTP 服务并填写客户端授权密码。",
            authHintEN: "Enable IMAP/SMTP in NetEase 126 Webmail → Settings → POP3/SMTP/IMAP and use the client authorization password.",
            requiresIMAPID: true
        ),
        EmailProviderPresetDTO(
            presetID: "fastmail", displayName: "Fastmail", domains: ["fastmail.com", "fastmail.fm"],
            imapHost: "imap.fastmail.com", imapPort: 993, imapTLSMode: .tls,
            smtpHost: "smtp.fastmail.com", smtpPort: 465, smtpTLSMode: .tls,
            authHintZH: "请前往 Fastmail Settings → Privacy & Security → Third-party apps 生成 IMAP/SMTP App Password。",
            authHintEN: "Create an App Password with Mail (IMAP & SMTP) access in Fastmail Settings → Privacy & Security."
        ),
        EmailProviderPresetDTO(
            presetID: "custom", displayName: "Custom IMAP / SMTP", domains: [],
            imapHost: "", imapPort: 993, imapTLSMode: .tls,
            smtpHost: "", smtpPort: 465, smtpTLSMode: .tls,
            authHintZH: "手动填写邮件服务商提供的 IMAP 与 SMTP 主机、端口及加密模式。",
            authHintEN: "Manually configure your mail provider's IMAP and SMTP hosts, ports, and TLS security mode."
        ),
    ]

    public static func inferPreset(forEmail email: String, from presets: [EmailProviderPresetDTO] = builtInFallbackPresets) -> EmailProviderPresetDTO? {
        let trimmed = email.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard let atIdx = trimmed.lastIndex(of: "@") else { return nil }
        let domain = String(trimmed[trimmed.index(after: atIdx)...])
        guard !domain.isEmpty else { return nil }
        return presets.first { preset in
            preset.domains.contains { $0.lowercased() == domain }
        }
    }
}

public struct ListEmailPresetsResponse: Sendable, Codable, Equatable {
    @NullSafeArray public var presets: [EmailProviderPresetDTO]

    enum CodingKeys: String, CodingKey {
        case presets
    }

    public init(presets: [EmailProviderPresetDTO] = []) {
        self._presets = NullSafeArray(wrappedValue: presets)
    }
}

public struct EmailAccountDTO: Sendable, Codable, Equatable, Identifiable {
    public let id: String
    public let providerPreset: String
    public let displayName: String
    public let emailAddress: String
    public let username: String
    public let imapHost: String
    public let imapPort: Int
    public let imapTLSMode: EmailTLSMode
    public let smtpHost: String
    public let smtpPort: Int
    public let smtpTLSMode: EmailTLSMode
    public let allowPrivateIP: Bool
    public let isDefault: Bool
    public let status: EmailAccountStatus
    public let lastError: String?
    public let consecutiveFailures: Int
    public let lastTestedAt: Date?
    public let createdAt: Date
    public let updatedAt: Date

    enum CodingKeys: String, CodingKey {
        case id
        case providerPreset = "provider_preset"
        case displayName = "display_name"
        case emailAddress = "email_address"
        case username
        case imapHost = "imap_host"
        case imapPort = "imap_port"
        case imapTLSMode = "imap_tls_mode"
        case smtpHost = "smtp_host"
        case smtpPort = "smtp_port"
        case smtpTLSMode = "smtp_tls_mode"
        case allowPrivateIP = "allow_private_ip"
        case isDefault = "is_default"
        case status
        case lastError = "last_error"
        case consecutiveFailures = "consecutive_failures"
        case lastTestedAt = "last_tested_at"
        case createdAt = "created_at"
        case updatedAt = "updated_at"
    }

    public init(
        id: String,
        providerPreset: String = "custom",
        displayName: String = "",
        emailAddress: String,
        username: String = "",
        imapHost: String = "",
        imapPort: Int = 993,
        imapTLSMode: EmailTLSMode = .tls,
        smtpHost: String = "",
        smtpPort: Int = 465,
        smtpTLSMode: EmailTLSMode = .tls,
        allowPrivateIP: Bool = false,
        isDefault: Bool = false,
        status: EmailAccountStatus = .connected,
        lastError: String? = nil,
        consecutiveFailures: Int = 0,
        lastTestedAt: Date? = nil,
        createdAt: Date = Date(),
        updatedAt: Date = Date()
    ) {
        self.id = id
        self.providerPreset = providerPreset
        self.displayName = displayName
        self.emailAddress = emailAddress
        self.username = username.isEmpty ? emailAddress : username
        self.imapHost = imapHost
        self.imapPort = imapPort
        self.imapTLSMode = imapTLSMode
        self.smtpHost = smtpHost
        self.smtpPort = smtpPort
        self.smtpTLSMode = smtpTLSMode
        self.allowPrivateIP = allowPrivateIP
        self.isDefault = isDefault
        self.status = status
        self.lastError = lastError
        self.consecutiveFailures = consecutiveFailures
        self.lastTestedAt = lastTestedAt
        self.createdAt = createdAt
        self.updatedAt = updatedAt
    }

    public var sourceKey: String {
        "email:\(id)"
    }
}

public struct ListEmailAccountsResponse: Sendable, Codable, Equatable {
    @NullSafeArray public var emailAccounts: [EmailAccountDTO]
    public let maxPerUser: Int

    enum CodingKeys: String, CodingKey {
        case emailAccounts = "email_accounts"
        case maxPerUser = "max_per_user"
    }

    public init(emailAccounts: [EmailAccountDTO] = [], maxPerUser: Int = 10) {
        self._emailAccounts = NullSafeArray(wrappedValue: emailAccounts)
        self.maxPerUser = maxPerUser
    }
}

public struct CreateEmailAccountRequest: Sendable, Codable, Equatable {
    public let providerPreset: String
    public let displayName: String?
    public let emailAddress: String
    public let username: String?
    public let password: String
    public let imapHost: String?
    public let imapPort: Int?
    public let imapTLSMode: EmailTLSMode?
    public let smtpHost: String?
    public let smtpPort: Int?
    public let smtpTLSMode: EmailTLSMode?
    public let allowPrivateIP: Bool
    public let isDefault: Bool
    public let skipTest: Bool

    enum CodingKeys: String, CodingKey {
        case providerPreset = "provider_preset"
        case displayName = "display_name"
        case emailAddress = "email_address"
        case username
        case password
        case imapHost = "imap_host"
        case imapPort = "imap_port"
        case imapTLSMode = "imap_tls_mode"
        case smtpHost = "smtp_host"
        case smtpPort = "smtp_port"
        case smtpTLSMode = "smtp_tls_mode"
        case allowPrivateIP = "allow_private_ip"
        case isDefault = "is_default"
        case skipTest = "skip_test"
    }

    public init(
        providerPreset: String,
        displayName: String? = nil,
        emailAddress: String,
        username: String? = nil,
        password: String,
        imapHost: String? = nil,
        imapPort: Int? = nil,
        imapTLSMode: EmailTLSMode? = nil,
        smtpHost: String? = nil,
        smtpPort: Int? = nil,
        smtpTLSMode: EmailTLSMode? = nil,
        allowPrivateIP: Bool = false,
        isDefault: Bool = false,
        skipTest: Bool = false
    ) {
        self.providerPreset = providerPreset
        self.displayName = displayName
        self.emailAddress = emailAddress
        self.username = username
        self.password = password
        self.imapHost = imapHost
        self.imapPort = imapPort
        self.imapTLSMode = imapTLSMode
        self.smtpHost = smtpHost
        self.smtpPort = smtpPort
        self.smtpTLSMode = smtpTLSMode
        self.allowPrivateIP = allowPrivateIP
        self.isDefault = isDefault
        self.skipTest = skipTest
    }
}

public struct UpdateEmailAccountRequest: Sendable, Codable, Equatable {
    public let providerPreset: String?
    public let displayName: String?
    public let emailAddress: String?
    public let username: String?
    public let password: String?
    public let imapHost: String?
    public let imapPort: Int?
    public let imapTLSMode: EmailTLSMode?
    public let smtpHost: String?
    public let smtpPort: Int?
    public let smtpTLSMode: EmailTLSMode?
    public let allowPrivateIP: Bool?
    public let isDefault: Bool?
    public let status: EmailAccountStatus?

    enum CodingKeys: String, CodingKey {
        case providerPreset = "provider_preset"
        case displayName = "display_name"
        case emailAddress = "email_address"
        case username
        case password
        case imapHost = "imap_host"
        case imapPort = "imap_port"
        case imapTLSMode = "imap_tls_mode"
        case smtpHost = "smtp_host"
        case smtpPort = "smtp_port"
        case smtpTLSMode = "smtp_tls_mode"
        case allowPrivateIP = "allow_private_ip"
        case isDefault = "is_default"
        case status
    }

    public init(
        providerPreset: String? = nil,
        displayName: String? = nil,
        emailAddress: String? = nil,
        username: String? = nil,
        password: String? = nil,
        imapHost: String? = nil,
        imapPort: Int? = nil,
        imapTLSMode: EmailTLSMode? = nil,
        smtpHost: String? = nil,
        smtpPort: Int? = nil,
        smtpTLSMode: EmailTLSMode? = nil,
        allowPrivateIP: Bool? = nil,
        isDefault: Bool? = nil,
        status: EmailAccountStatus? = nil
    ) {
        self.providerPreset = providerPreset
        self.displayName = displayName
        self.emailAddress = emailAddress
        self.username = username
        self.password = password
        self.imapHost = imapHost
        self.imapPort = imapPort
        self.imapTLSMode = imapTLSMode
        self.smtpHost = smtpHost
        self.smtpPort = smtpPort
        self.smtpTLSMode = smtpTLSMode
        self.allowPrivateIP = allowPrivateIP
        self.isDefault = isDefault
        self.status = status
    }
}

public struct TestEmailAccountRequest: Sendable, Codable, Equatable {
    public let accountID: String?
    public let providerPreset: String
    public let emailAddress: String
    public let username: String?
    public let password: String
    public let imapHost: String?
    public let imapPort: Int?
    public let imapTLSMode: EmailTLSMode?
    public let smtpHost: String?
    public let smtpPort: Int?
    public let smtpTLSMode: EmailTLSMode?
    public let allowPrivateIP: Bool

    enum CodingKeys: String, CodingKey {
        case accountID = "account_id"
        case providerPreset = "provider_preset"
        case emailAddress = "email_address"
        case username
        case password
        case imapHost = "imap_host"
        case imapPort = "imap_port"
        case imapTLSMode = "imap_tls_mode"
        case smtpHost = "smtp_host"
        case smtpPort = "smtp_port"
        case smtpTLSMode = "smtp_tls_mode"
        case allowPrivateIP = "allow_private_ip"
    }

    public init(
        accountID: String? = nil,
        providerPreset: String,
        emailAddress: String,
        username: String? = nil,
        password: String,
        imapHost: String? = nil,
        imapPort: Int? = nil,
        imapTLSMode: EmailTLSMode? = nil,
        smtpHost: String? = nil,
        smtpPort: Int? = nil,
        smtpTLSMode: EmailTLSMode? = nil,
        allowPrivateIP: Bool = false
    ) {
        self.accountID = accountID
        self.providerPreset = providerPreset
        self.emailAddress = emailAddress
        self.username = username
        self.password = password
        self.imapHost = imapHost
        self.imapPort = imapPort
        self.imapTLSMode = imapTLSMode
        self.smtpHost = smtpHost
        self.smtpPort = smtpPort
        self.smtpTLSMode = smtpTLSMode
        self.allowPrivateIP = allowPrivateIP
    }
}

public struct TestEmailAccountResponse: Sendable, Codable, Equatable {
    public let ok: Bool
    public let imapOK: Bool
    public let smtpOK: Bool
    public let imapLatencyMs: Int64?
    public let smtpLatencyMs: Int64?
    public let folderCount: Int?
    public let errorCode: String?
    public let message: String?

    enum CodingKeys: String, CodingKey {
        case ok
        case imapOK = "imap_ok"
        case smtpOK = "smtp_ok"
        case imapLatencyMs = "imap_latency_ms"
        case smtpLatencyMs = "smtp_latency_ms"
        case folderCount = "folder_count"
        case errorCode = "error_code"
        case message
    }

    public init(
        ok: Bool,
        imapOK: Bool,
        smtpOK: Bool,
        imapLatencyMs: Int64? = nil,
        smtpLatencyMs: Int64? = nil,
        folderCount: Int? = nil,
        errorCode: String? = nil,
        message: String? = nil
    ) {
        self.ok = ok
        self.imapOK = imapOK
        self.smtpOK = smtpOK
        self.imapLatencyMs = imapLatencyMs
        self.smtpLatencyMs = smtpLatencyMs
        self.folderCount = folderCount
        self.errorCode = errorCode
        self.message = message
    }
}
