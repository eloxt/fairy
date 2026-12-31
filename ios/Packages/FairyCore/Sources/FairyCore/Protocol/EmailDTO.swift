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
    public let nameZh: String
    public let nameEn: String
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

    /// Convenience localized display name respecting the current Fairy locale.
    public var displayName: String {
        localizedName(locale: nil)
    }

    enum CodingKeys: String, CodingKey {
        case presetID = "preset_id"
        case nameZh = "name_zh"
        case nameEn = "name_en"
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
        nameZh: String,
        nameEn: String,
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
        self.nameZh = nameZh
        self.nameEn = nameEn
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

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.presetID = try c.decode(String.self, forKey: .presetID)
        let legacyDisplay = try c.decodeIfPresent(String.self, forKey: .displayName) ?? ""
        let zh = try c.decodeIfPresent(String.self, forKey: .nameZh)
        let en = try c.decodeIfPresent(String.self, forKey: .nameEn)
        self.nameZh = (zh?.isEmpty == false) ? zh! : (legacyDisplay.isEmpty ? (en ?? self.presetID) : legacyDisplay)
        self.nameEn = (en?.isEmpty == false) ? en! : (legacyDisplay.isEmpty ? (zh ?? self.presetID) : legacyDisplay)
        self._domains = try c.decodeIfPresent(NullSafeArray<String>.self, forKey: .domains) ?? NullSafeArray(wrappedValue: [])
        self.imapHost = try c.decodeIfPresent(String.self, forKey: .imapHost) ?? ""
        self.imapPort = try c.decodeIfPresent(Int.self, forKey: .imapPort) ?? 993
        self.imapTLSMode = try c.decodeIfPresent(EmailTLSMode.self, forKey: .imapTLSMode) ?? .tls
        self.smtpHost = try c.decodeIfPresent(String.self, forKey: .smtpHost) ?? ""
        self.smtpPort = try c.decodeIfPresent(Int.self, forKey: .smtpPort) ?? 465
        self.smtpTLSMode = try c.decodeIfPresent(EmailTLSMode.self, forKey: .smtpTLSMode) ?? .tls
        self.authHintZH = try c.decodeIfPresent(String.self, forKey: .authHintZH) ?? ""
        self.authHintEN = try c.decodeIfPresent(String.self, forKey: .authHintEN) ?? ""
        self.requiresIMAPID = try c.decodeIfPresent(Bool.self, forKey: .requiresIMAPID) ?? false
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(presetID, forKey: .presetID)
        try c.encode(nameZh, forKey: .nameZh)
        try c.encode(nameEn, forKey: .nameEn)
        try c.encode(domains, forKey: .domains)
        try c.encode(imapHost, forKey: .imapHost)
        try c.encode(imapPort, forKey: .imapPort)
        try c.encode(imapTLSMode, forKey: .imapTLSMode)
        try c.encode(smtpHost, forKey: .smtpHost)
        try c.encode(smtpPort, forKey: .smtpPort)
        try c.encode(smtpTLSMode, forKey: .smtpTLSMode)
        try c.encode(authHintZH, forKey: .authHintZH)
        try c.encode(authHintEN, forKey: .authHintEN)
        if requiresIMAPID {
            try c.encode(requiresIMAPID, forKey: .requiresIMAPID)
        }
    }

    public func localizedName(locale: String? = nil) -> String {
        let code = FairyLanguagePreference.normalizeBundleCode(locale)
        if code == "en" {
            return nameEn.isEmpty ? nameZh : nameEn
        }
        return nameZh.isEmpty ? nameEn : nameZh
    }

    public func authHint(locale: String? = nil) -> String {
        let code = FairyLanguagePreference.normalizeBundleCode(locale)
        if code == "en" {
            return authHintEN.isEmpty ? authHintZH : authHintEN
        }
        return authHintZH.isEmpty ? authHintEN : authHintZH
    }

    /// 13 provider presets + `custom` (14 total), strictly aligned with `server/internal/email/presets.go`.
    public static let builtInFallbackPresets: [EmailProviderPresetDTO] = [
        EmailProviderPresetDTO(
            presetID: "gmail", nameZh: "Gmail", nameEn: "Gmail", domains: ["gmail.com", "googlemail.com"],
            imapHost: "imap.gmail.com", imapPort: 993, imapTLSMode: .tls,
            smtpHost: "smtp.gmail.com", smtpPort: 465, smtpTLSMode: .tls,
            authHintZH: "请前往 Google 账号 → 安全性 → 两步验证 → 应用专用密码生成 16 位密码。",
            authHintEN: "Generate a 16-character App Password in Google Account → Security → 2-Step Verification."
        ),
        EmailProviderPresetDTO(
            presetID: "icloud", nameZh: "iCloud 邮件", nameEn: "iCloud Mail", domains: ["icloud.com", "me.com", "mac.com"],
            imapHost: "imap.mail.me.com", imapPort: 993, imapTLSMode: .tls,
            smtpHost: "smtp.mail.me.com", smtpPort: 587, smtpTLSMode: .starttls,
            authHintZH: "请前往 account.apple.com → 登录与安全 → App 专用密码生成专用密码。",
            authHintEN: "Generate an App-Specific Password at account.apple.com → Sign-In and Security."
        ),
        EmailProviderPresetDTO(
            presetID: "outlook", nameZh: "Outlook / Microsoft 365", nameEn: "Outlook / Microsoft 365", domains: ["outlook.com", "hotmail.com", "live.com", "msn.com"],
            imapHost: "outlook.office365.com", imapPort: 993, imapTLSMode: .tls,
            smtpHost: "smtp.office365.com", smtpPort: 587, smtpTLSMode: .starttls,
            authHintZH: "请使用开启 IMAP 后的应用密码或 Microsoft 账户安全凭证。",
            authHintEN: "Use an app password or enabled IMAP credentials from your Microsoft account security settings."
        ),
        EmailProviderPresetDTO(
            presetID: "qq", nameZh: "QQ 邮箱", nameEn: "QQ Mail", domains: ["qq.com", "foxmail.com"],
            imapHost: "imap.qq.com", imapPort: 993, imapTLSMode: .tls,
            smtpHost: "smtp.qq.com", smtpPort: 465, smtpTLSMode: .tls,
            authHintZH: "请前往 QQ 邮箱网页版 → 设置 → 账号 → 开启 IMAP/SMTP 服务，并填写生成的 16 位授权码（非登录密码）。",
            authHintEN: "Enable IMAP/SMTP in QQ Mail Web → Settings → Account and enter the 16-character authorization code."
        ),
        EmailProviderPresetDTO(
            presetID: "qq_exmail", nameZh: "腾讯企业邮", nameEn: "Tencent Exmail", domains: [],
            imapHost: "imap.exmail.qq.com", imapPort: 993, imapTLSMode: .tls,
            smtpHost: "smtp.exmail.qq.com", smtpPort: 465, smtpTLSMode: .tls,
            authHintZH: "请前往腾讯企业邮网页版 → 设置 → 客户端设置 → 生成客户端专用密码（若开启安全登录）。",
            authHintEN: "Generate a client-specific password in Tencent Exmail Web → Settings → Client Settings."
        ),
        EmailProviderPresetDTO(
            presetID: "netease_163", nameZh: "网易 163 邮箱", nameEn: "NetEase 163 Mail", domains: ["163.com"],
            imapHost: "imap.163.com", imapPort: 993, imapTLSMode: .tls,
            smtpHost: "smtp.163.com", smtpPort: 465, smtpTLSMode: .tls,
            authHintZH: "请前往网易 163 邮箱网页版 → 设置 → POP3/SMTP/IMAP → 开启 IMAP/SMTP 服务并填写客户端授权密码。",
            authHintEN: "Enable IMAP/SMTP in NetEase 163 Webmail → Settings → POP3/SMTP/IMAP and use the client authorization password.",
            requiresIMAPID: true
        ),
        EmailProviderPresetDTO(
            presetID: "netease_126", nameZh: "网易 126 邮箱", nameEn: "NetEase 126 Mail", domains: ["126.com"],
            imapHost: "imap.126.com", imapPort: 993, imapTLSMode: .tls,
            smtpHost: "smtp.126.com", smtpPort: 465, smtpTLSMode: .tls,
            authHintZH: "请前往网易 126 邮箱网页版 → 设置 → POP3/SMTP/IMAP → 开启 IMAP/SMTP 服务并填写客户端授权密码。",
            authHintEN: "Enable IMAP/SMTP in NetEase 126 Webmail → Settings → POP3/SMTP/IMAP and use the client authorization password.",
            requiresIMAPID: true
        ),
        EmailProviderPresetDTO(
            presetID: "netease_yeah", nameZh: "网易 Yeah 邮箱", nameEn: "NetEase Yeah Mail", domains: ["yeah.net"],
            imapHost: "imap.yeah.net", imapPort: 993, imapTLSMode: .tls,
            smtpHost: "smtp.yeah.net", smtpPort: 465, smtpTLSMode: .tls,
            authHintZH: "请前往网易 yeah.net 邮箱网页版 → 设置 → POP3/SMTP/IMAP → 开启 IMAP/SMTP 服务并填写客户端授权密码。",
            authHintEN: "Enable IMAP/SMTP in NetEase yeah.net Webmail → Settings → POP3/SMTP/IMAP and use the client authorization password.",
            requiresIMAPID: true
        ),
        EmailProviderPresetDTO(
            presetID: "netease_qiye", nameZh: "网易企业邮箱", nameEn: "NetEase Enterprise Mail", domains: [],
            imapHost: "imaphz.qiye.163.com", imapPort: 993, imapTLSMode: .tls,
            smtpHost: "smtphz.qiye.163.com", smtpPort: 994, smtpTLSMode: .tls,
            authHintZH: "请前往网易企业邮网页版 → 设置 → 客户端设置 → 生成客户端授权码。",
            authHintEN: "Generate a client authorization password in NetEase Enterprise Mail → Settings → Client Settings.",
            requiresIMAPID: true
        ),
        EmailProviderPresetDTO(
            presetID: "aliyun", nameZh: "阿里企业邮 / 阿里云邮箱", nameEn: "Alibaba Mail", domains: ["aliyun.com"],
            imapHost: "imap.qiye.aliyun.com", imapPort: 993, imapTLSMode: .tls,
            smtpHost: "smtp.qiye.aliyun.com", smtpPort: 465, smtpTLSMode: .tls,
            authHintZH: "请前往阿里邮箱网页版 → 设置 → 账户与安全 → 开启三方客户端安全密码并填入该专用密码。",
            authHintEN: "Enable third-party client password in Alibaba Mail Web → Settings → Account & Security."
        ),
        EmailProviderPresetDTO(
            presetID: "feishu", nameZh: "飞书邮箱", nameEn: "Feishu Mail", domains: [],
            imapHost: "imap.feishu.cn", imapPort: 993, imapTLSMode: .tls,
            smtpHost: "smtp.feishu.cn", smtpPort: 465, smtpTLSMode: .tls,
            authHintZH: "请前往飞书邮箱 → 设置 → 第三方邮箱客户端登录 → 生成专用密码。",
            authHintEN: "Generate a dedicated password in Feishu Mail → Settings → Third-Party Email Clients."
        ),
        EmailProviderPresetDTO(
            presetID: "sina", nameZh: "新浪邮箱", nameEn: "Sina Mail", domains: ["sina.com", "sina.cn", "vip.sina.com"],
            imapHost: "imap.sina.com", imapPort: 993, imapTLSMode: .tls,
            smtpHost: "smtp.sina.com", smtpPort: 465, smtpTLSMode: .tls,
            authHintZH: "请前往新浪邮箱网页版 → 设置 → 客户端 POP/IMAP/SMTP → 开启服务并使用客户端授权码。",
            authHintEN: "Enable IMAP/SMTP in Sina Mail Web → Settings → Client POP/IMAP/SMTP and use the authorization code."
        ),
        EmailProviderPresetDTO(
            presetID: "fastmail", nameZh: "Fastmail", nameEn: "Fastmail", domains: ["fastmail.com", "fastmail.fm"],
            imapHost: "imap.fastmail.com", imapPort: 993, imapTLSMode: .tls,
            smtpHost: "smtp.fastmail.com", smtpPort: 465, smtpTLSMode: .tls,
            authHintZH: "请前往 Fastmail Settings → Privacy & Security → Third-party apps 生成 IMAP/SMTP App Password。",
            authHintEN: "Create an App Password with Mail (IMAP & SMTP) access in Fastmail Settings → Privacy & Security."
        ),
        EmailProviderPresetDTO(
            presetID: "custom", nameZh: "自定义邮箱 (IMAP/SMTP)", nameEn: "Custom IMAP / SMTP", domains: [],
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

/// Pure state machine governing automatic preset inference on email address typing.
/// Uses explicit snapshot comparison instead of transient synchronous booleans so
/// asynchronous SwiftUI `.onChange` callbacks from programmatic preset application
/// never falsely lock subsequent auto-inference while genuine user edits remain protected.
public struct EmailFormPresetGuard: Sendable, Equatable {
    public struct ServerSnapshot: Sendable, Equatable {
        public var imapHost: String
        public var imapPort: String
        public var imapTLSMode: EmailTLSMode
        public var smtpHost: String
        public var smtpPort: String
        public var smtpTLSMode: EmailTLSMode

        public init(
            imapHost: String,
            imapPort: String,
            imapTLSMode: EmailTLSMode,
            smtpHost: String,
            smtpPort: String,
            smtpTLSMode: EmailTLSMode
        ) {
            self.imapHost = imapHost
            self.imapPort = imapPort
            self.imapTLSMode = imapTLSMode
            self.smtpHost = smtpHost
            self.smtpPort = smtpPort
            self.smtpTLSMode = smtpTLSMode
        }

        public init(preset: EmailProviderPresetDTO) {
            self.imapHost = preset.imapHost
            self.imapPort = String(preset.imapPort)
            self.imapTLSMode = preset.imapTLSMode
            self.smtpHost = preset.smtpHost
            self.smtpPort = String(preset.smtpPort)
            self.smtpTLSMode = preset.smtpTLSMode
        }
    }

    public var hasManualPresetSelection: Bool
    public var hasManuallyEditedAdvancedServer: Bool
    public var lastAppliedPresetID: String?
    public var lastAppliedServerSnapshot: ServerSnapshot?

    public init(
        isEditingExisting: Bool,
        initialPresetID: String? = nil,
        initialSnapshot: ServerSnapshot? = nil
    ) {
        self.hasManualPresetSelection = isEditingExisting
        self.hasManuallyEditedAdvancedServer = isEditingExisting
        self.lastAppliedPresetID = initialPresetID
        self.lastAppliedServerSnapshot = initialSnapshot
    }

    public mutating func recordProgrammaticPresetApply(presetID: String, snapshot: ServerSnapshot) {
        self.lastAppliedPresetID = presetID
        self.lastAppliedServerSnapshot = snapshot
    }

    /// Returns `true` if `newPresetID` is a genuine user picker selection (not an async echo of programmatic apply).
    @discardableResult
    public mutating func handlePresetSelectionChange(newPresetID: String) -> Bool {
        if newPresetID == lastAppliedPresetID {
            return false
        }
        recordUserPresetSelection(presetID: newPresetID)
        lastAppliedPresetID = newPresetID
        return true
    }

    /// Marks manual advanced server edit only when `current` differs from the last programmatically applied snapshot.
    @discardableResult
    public mutating func handleServerFieldChange(current: ServerSnapshot) -> Bool {
        if current == lastAppliedServerSnapshot {
            return false
        }
        recordManualAdvancedServerEdit()
        return true
    }

    public mutating func recordManualAdvancedServerEdit() {
        hasManuallyEditedAdvancedServer = true
    }

    public mutating func recordUserPresetSelection(presetID: String) {
        hasManualPresetSelection = true
        hasManuallyEditedAdvancedServer = (presetID == "custom")
    }

    public func inferredPresetOnEmailChange(
        email: String,
        currentPresetID: String,
        from presets: [EmailProviderPresetDTO] = EmailProviderPresetDTO.builtInFallbackPresets
    ) -> EmailProviderPresetDTO? {
        guard !hasManualPresetSelection, !hasManuallyEditedAdvancedServer else {
            return nil
        }
        guard let inferred = EmailProviderPresetDTO.inferPreset(forEmail: email, from: presets),
              inferred.presetID != currentPresetID else {
            return nil
        }
        return inferred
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
    public let hasPassword: Bool
    public let imapHost: String
    public let imapPort: Int
    public let imapTLSMode: EmailTLSMode
    public let sendEnabled: Bool
    public let smtpHost: String
    public let smtpPort: Int
    public let smtpTLSMode: EmailTLSMode
    public let smtpUsername: String?
    public let hasSMTPPassword: Bool
    public let allowPrivateIP: Bool
    public let isDefault: Bool
    public let status: EmailAccountStatus
    public let lastError: String?
    public let consecutiveFailures: Int
    public let automationCount: Int
    public let lastTestedAt: Date?
    public let createdAt: Date
    public let updatedAt: Date

    enum CodingKeys: String, CodingKey {
        case id
        case providerPreset = "provider_preset"
        case displayName = "display_name"
        case emailAddress = "email_address"
        case username
        case hasPassword = "has_password"
        case imapHost = "imap_host"
        case imapPort = "imap_port"
        case imapTLSMode = "imap_tls_mode"
        case sendEnabled = "send_enabled"
        case smtpHost = "smtp_host"
        case smtpPort = "smtp_port"
        case smtpTLSMode = "smtp_tls_mode"
        case smtpUsername = "smtp_username"
        case hasSMTPPassword = "has_smtp_password"
        case allowPrivateIP = "allow_private_ip"
        case isDefault = "is_default"
        case status
        case lastError = "last_error"
        case consecutiveFailures = "consecutive_failures"
        case automationCount = "automation_count"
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
        hasPassword: Bool = true,
        imapHost: String = "",
        imapPort: Int = 993,
        imapTLSMode: EmailTLSMode = .tls,
        sendEnabled: Bool = true,
        smtpHost: String = "",
        smtpPort: Int = 465,
        smtpTLSMode: EmailTLSMode = .tls,
        smtpUsername: String? = nil,
        hasSMTPPassword: Bool = false,
        allowPrivateIP: Bool = false,
        isDefault: Bool = false,
        status: EmailAccountStatus = .connected,
        lastError: String? = nil,
        consecutiveFailures: Int = 0,
        automationCount: Int = 0,
        lastTestedAt: Date? = nil,
        createdAt: Date = Date(),
        updatedAt: Date = Date()
    ) {
        self.id = id
        self.providerPreset = providerPreset
        self.displayName = displayName
        self.emailAddress = emailAddress
        self.username = username.isEmpty ? emailAddress : username
        self.hasPassword = hasPassword
        self.imapHost = imapHost
        self.imapPort = imapPort
        self.imapTLSMode = imapTLSMode
        self.sendEnabled = sendEnabled
        self.smtpHost = smtpHost
        self.smtpPort = smtpPort
        self.smtpTLSMode = smtpTLSMode
        self.smtpUsername = smtpUsername
        self.hasSMTPPassword = hasSMTPPassword
        self.allowPrivateIP = allowPrivateIP
        self.isDefault = isDefault
        self.status = status
        self.lastError = lastError
        self.consecutiveFailures = consecutiveFailures
        self.automationCount = automationCount
        self.lastTestedAt = lastTestedAt
        self.createdAt = createdAt
        self.updatedAt = updatedAt
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.id = try c.decode(String.self, forKey: .id)
        self.providerPreset = try c.decodeIfPresent(String.self, forKey: .providerPreset) ?? "custom"
        self.displayName = try c.decodeIfPresent(String.self, forKey: .displayName) ?? ""
        self.emailAddress = try c.decode(String.self, forKey: .emailAddress)
        let decodedUser = try c.decodeIfPresent(String.self, forKey: .username) ?? ""
        self.username = decodedUser.isEmpty ? self.emailAddress : decodedUser
        self.hasPassword = try c.decodeIfPresent(Bool.self, forKey: .hasPassword) ?? true
        self.imapHost = try c.decodeIfPresent(String.self, forKey: .imapHost) ?? ""
        self.imapPort = try c.decodeIfPresent(Int.self, forKey: .imapPort) ?? 993
        self.imapTLSMode = try c.decodeIfPresent(EmailTLSMode.self, forKey: .imapTLSMode) ?? .tls
        self.sendEnabled = try c.decodeIfPresent(Bool.self, forKey: .sendEnabled) ?? true
        self.smtpHost = try c.decodeIfPresent(String.self, forKey: .smtpHost) ?? ""
        self.smtpPort = try c.decodeIfPresent(Int.self, forKey: .smtpPort) ?? 0
        self.smtpTLSMode = try c.decodeIfPresent(EmailTLSMode.self, forKey: .smtpTLSMode) ?? .tls
        let rawSMTPUser = try c.decodeIfPresent(String.self, forKey: .smtpUsername)?.trimmingCharacters(in: .whitespacesAndNewlines)
        self.smtpUsername = (rawSMTPUser?.isEmpty == false) ? rawSMTPUser : nil
        self.hasSMTPPassword = try c.decodeIfPresent(Bool.self, forKey: .hasSMTPPassword) ?? false
        self.allowPrivateIP = try c.decodeIfPresent(Bool.self, forKey: .allowPrivateIP) ?? false
        self.isDefault = try c.decodeIfPresent(Bool.self, forKey: .isDefault) ?? false
        self.status = try c.decodeIfPresent(EmailAccountStatus.self, forKey: .status) ?? .connected
        self.lastError = try c.decodeIfPresent(String.self, forKey: .lastError)
        self.consecutiveFailures = try c.decodeIfPresent(Int.self, forKey: .consecutiveFailures) ?? 0
        self.automationCount = try c.decodeIfPresent(Int.self, forKey: .automationCount) ?? 0
        self.lastTestedAt = try c.decodeIfPresent(Date.self, forKey: .lastTestedAt)
        self.createdAt = try c.decodeIfPresent(Date.self, forKey: .createdAt) ?? Date()
        self.updatedAt = try c.decodeIfPresent(Date.self, forKey: .updatedAt) ?? self.createdAt
    }

    public var sourceKey: String {
        "email:\(id)"
    }

    /// Non-duplicating list primary title (`displayName` only when distinct from `emailAddress`).
    public var primaryTitle: String {
        let trimmed = displayName.trimmingCharacters(in: .whitespacesAndNewlines)
        if !trimmed.isEmpty && trimmed.caseInsensitiveCompare(emailAddress) != .orderedSame {
            return trimmed
        }
        return emailAddress
    }

    /// Secondary email subtitle shown only when `displayName` is meaningfully different from `emailAddress`.
    public var secondarySubtitle: String? {
        let trimmed = displayName.trimmingCharacters(in: .whitespacesAndNewlines)
        if !trimmed.isEmpty && trimmed.caseInsensitiveCompare(emailAddress) != .orderedSame {
            return emailAddress
        }
        return nil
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
    public let sendEnabled: Bool?
    public let smtpHost: String?
    public let smtpPort: Int?
    public let smtpTLSMode: EmailTLSMode?
    public let smtpUsername: String?
    public let smtpPassword: String?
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
        case sendEnabled = "send_enabled"
        case smtpHost = "smtp_host"
        case smtpPort = "smtp_port"
        case smtpTLSMode = "smtp_tls_mode"
        case smtpUsername = "smtp_username"
        case smtpPassword = "smtp_password"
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
        sendEnabled: Bool? = nil,
        smtpHost: String? = nil,
        smtpPort: Int? = nil,
        smtpTLSMode: EmailTLSMode? = nil,
        smtpUsername: String? = nil,
        smtpPassword: String? = nil,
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
        self.sendEnabled = sendEnabled
        self.smtpHost = smtpHost
        self.smtpPort = smtpPort
        self.smtpTLSMode = smtpTLSMode
        self.smtpUsername = smtpUsername
        self.smtpPassword = smtpPassword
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
    public let sendEnabled: Bool?
    public let smtpHost: String?
    public let smtpPort: Int?
    public let smtpTLSMode: EmailTLSMode?
    public let smtpUsername: String?
    public let smtpPassword: String?
    public let clearSMTPPassword: Bool?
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
        case sendEnabled = "send_enabled"
        case smtpHost = "smtp_host"
        case smtpPort = "smtp_port"
        case smtpTLSMode = "smtp_tls_mode"
        case smtpUsername = "smtp_username"
        case smtpPassword = "smtp_password"
        case clearSMTPPassword = "clear_smtp_password"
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
        sendEnabled: Bool? = nil,
        smtpHost: String? = nil,
        smtpPort: Int? = nil,
        smtpTLSMode: EmailTLSMode? = nil,
        smtpUsername: String? = nil,
        smtpPassword: String? = nil,
        clearSMTPPassword: Bool? = nil,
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
        self.sendEnabled = sendEnabled
        self.smtpHost = smtpHost
        self.smtpPort = smtpPort
        self.smtpTLSMode = smtpTLSMode
        self.smtpUsername = smtpUsername
        self.smtpPassword = smtpPassword
        self.clearSMTPPassword = clearSMTPPassword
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
    public let sendEnabled: Bool?
    public let smtpHost: String?
    public let smtpPort: Int?
    public let smtpTLSMode: EmailTLSMode?
    public let smtpUsername: String?
    public let smtpPassword: String?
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
        case sendEnabled = "send_enabled"
        case smtpHost = "smtp_host"
        case smtpPort = "smtp_port"
        case smtpTLSMode = "smtp_tls_mode"
        case smtpUsername = "smtp_username"
        case smtpPassword = "smtp_password"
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
        sendEnabled: Bool? = nil,
        smtpHost: String? = nil,
        smtpPort: Int? = nil,
        smtpTLSMode: EmailTLSMode? = nil,
        smtpUsername: String? = nil,
        smtpPassword: String? = nil,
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
        self.sendEnabled = sendEnabled
        self.smtpHost = smtpHost
        self.smtpPort = smtpPort
        self.smtpTLSMode = smtpTLSMode
        self.smtpUsername = smtpUsername
        self.smtpPassword = smtpPassword
        self.allowPrivateIP = allowPrivateIP
    }
}

public struct TestEmailAccountResponse: Sendable, Codable, Equatable {
    public let ok: Bool
    public let imapOK: Bool
    public let smtpOK: Bool
    public let smtpSkipped: Bool
    public let imapLatencyMs: Int64?
    public let smtpLatencyMs: Int64?
    public let folderCount: Int?
    public let errorCode: String?
    public let message: String?

    enum CodingKeys: String, CodingKey {
        case ok
        case imapOK = "imap_ok"
        case smtpOK = "smtp_ok"
        case smtpSkipped = "smtp_skipped"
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
        smtpSkipped: Bool = false,
        imapLatencyMs: Int64? = nil,
        smtpLatencyMs: Int64? = nil,
        folderCount: Int? = nil,
        errorCode: String? = nil,
        message: String? = nil
    ) {
        self.ok = ok
        self.imapOK = imapOK
        self.smtpOK = smtpOK
        self.smtpSkipped = smtpSkipped
        self.imapLatencyMs = imapLatencyMs
        self.smtpLatencyMs = smtpLatencyMs
        self.folderCount = folderCount
        self.errorCode = errorCode
        self.message = message
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.ok = try c.decode(Bool.self, forKey: .ok)
        self.imapOK = try c.decodeIfPresent(Bool.self, forKey: .imapOK) ?? false
        self.smtpOK = try c.decodeIfPresent(Bool.self, forKey: .smtpOK) ?? false
        self.smtpSkipped = try c.decodeIfPresent(Bool.self, forKey: .smtpSkipped) ?? false
        self.imapLatencyMs = try c.decodeIfPresent(Int64.self, forKey: .imapLatencyMs)
        self.smtpLatencyMs = try c.decodeIfPresent(Int64.self, forKey: .smtpLatencyMs)
        self.folderCount = try c.decodeIfPresent(Int.self, forKey: .folderCount)
        self.errorCode = try c.decodeIfPresent(String.self, forKey: .errorCode)
        self.message = try c.decodeIfPresent(String.self, forKey: .message)
    }
}
