import Foundation

// MARK: - V4.5 Skills Domain Error Codes (`shared/protocol/skills.go`)

public extension FairyErrorCode {
    static let skillMissingEntrypoint = FairyErrorCode(rawValue: "skill_missing_entrypoint")
    static let skillInvalidFrontmatter = FairyErrorCode(rawValue: "skill_invalid_frontmatter")
    static let skillPackageTooLarge = FairyErrorCode(rawValue: "skill_package_too_large")
    static let skillUncompressedTooLarge = FairyErrorCode(rawValue: "skill_uncompressed_too_large")
    static let skillTooManyEntries = FairyErrorCode(rawValue: "skill_too_many_entries")
    static let skillContentInvalid = FairyErrorCode(rawValue: "skill_content_invalid")
    static let skillCompanionFileInvalid = FairyErrorCode(rawValue: "skill_companion_file_invalid")
    static let skillAssetInvalid = FairyErrorCode(rawValue: "skill_asset_invalid")
    static let skillExecutableForbidden = FairyErrorCode(rawValue: "skill_executable_forbidden")
    static let skillUnsafeArchiveEntry = FairyErrorCode(rawValue: "skill_unsafe_archive_entry")
    static let skillMissingReferencedFile = FairyErrorCode(rawValue: "skill_missing_referenced_file")
    static let skillContainsCredentials = FairyErrorCode(rawValue: "skill_contains_credentials")
    static let skillSlugConflict = FairyErrorCode(rawValue: "skill_slug_conflict")
    static let globalSkillReadOnly = FairyErrorCode(rawValue: "global_skill_readonly")
}

// MARK: - Validation & Packaging Bounds (`shared/protocol/skills.go`)

public enum SkillValidationBounds {
    public static let maxPackageBytes = 20 * 1024 * 1024 // 20 MiB
    public static let maxUncompressedBytes = 35 * 1024 * 1024 // 35 MiB
    public static let maxZipEntries = 200
    public static let maxNameLength = 128
    public static let minDescriptionLength = 10
    public static let maxDescriptionLength = 1024
    public static let maxContentLength = 60_000
    public static let maxCompanionFiles = 20
    public static let maxCompanionFileLength = 60_000
    public static let maxCompanionFileBytes = 256 * 1024 // 256 KiB
    public static let maxBinaryAssets = 5
    public static let maxBinaryAssetBytes = 5 * 1024 * 1024 // 5 MiB
    public static let maxPathBytes = 180
    public static let maxPathDepth = 5
}

// MARK: - Enums

public enum SkillScope: FairyWireEnum {
    case global
    case bot
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "global": self = .global
        case "bot": self = .bot
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .global: return "global"
        case .bot: return "bot"
        case .unknown(let value): return value
        }
    }
}

public enum SkillCreatedBy: FairyWireEnum {
    case admin
    case ui
    case chat
    case `import`
    case unknown(String)

    public init(wireValue: String) {
        switch wireValue {
        case "admin": self = .admin
        case "ui": self = .ui
        case "chat": self = .chat
        case "import": self = .import
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .admin: return "admin"
        case .ui: return "ui"
        case .chat: return "chat"
        case .import: return "import"
        case .unknown(let value): return value
        }
    }
}

/// Structured non-blocking adaptation hints detected by the server during import or editing.
public enum SkillAdaptationHint: FairyWireEnum, Identifiable {
    case containsLocalScripts
    case containsHostPaths
    case containsPackageInstallCommands
    case unknown(String)

    public var id: String { rawValue }

    public init(wireValue: String) {
        switch wireValue {
        case "contains_local_scripts": self = .containsLocalScripts
        case "contains_host_paths": self = .containsHostPaths
        case "contains_package_install_commands": self = .containsPackageInstallCommands
        default: self = .unknown(wireValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .containsLocalScripts: return "contains_local_scripts"
        case .containsHostPaths: return "contains_host_paths"
        case .containsPackageInstallCommands: return "contains_package_install_commands"
        case .unknown(let value): return value
        }
    }

    public static let allKnownCases: [SkillAdaptationHint] = [
        .containsLocalScripts,
        .containsHostPaths,
        .containsPackageInstallCommands,
    ]

    /// Returns the bilingual UI hint string for known adaptation hints, or `nil` for unknown future values
    /// so clients never leak raw wire identifiers.
    public func localizedMessage(locale: String? = nil) -> String? {
        let bundleCode = FairyLanguagePreference.normalizeBundleCode(locale)
        switch self {
        case .containsLocalScripts:
            return FairyL10n.string("skill.hint.contains_local_scripts", locale: bundleCode)
        case .containsHostPaths:
            return FairyL10n.string("skill.hint.contains_host_paths", locale: bundleCode)
        case .containsPackageInstallCommands:
            return FairyL10n.string("skill.hint.contains_package_install_commands", locale: bundleCode)
        case .unknown:
            return nil
        }
    }

    /// Resolves known adaptation hints in wire order, deduplicated and filtering out unknown tokens.
    public static func knownHints(from rawHints: [String]) -> [SkillAdaptationHint] {
        var seen: Set<String> = []
        var result: [SkillAdaptationHint] = []
        for raw in rawHints {
            let hint = SkillAdaptationHint(wireValue: raw)
            if case .unknown = hint { continue }
            if seen.insert(hint.rawValue).inserted {
                result.append(hint)
            }
        }
        return result
    }
}

// MARK: - Wire DTOs (`shared/protocol/skills.go`)

public struct SkillFrontmatterMeta: Sendable, Codable, Equatable {
    public let allowedTools: [String]?
    public let disableModelInvocation: Bool?
    public let license: String?
    public let metadata: [String: JSONValue]?
    public let adaptationHints: [String]?

    enum CodingKeys: String, CodingKey {
        case allowedTools = "allowed_tools"
        case disableModelInvocation = "disable_model_invocation"
        case license
        case metadata
        case adaptationHints = "adaptation_hints"
    }

    public init(
        allowedTools: [String]? = nil,
        disableModelInvocation: Bool? = nil,
        license: String? = nil,
        metadata: [String: JSONValue]? = nil,
        adaptationHints: [String]? = nil
    ) {
        self.allowedTools = allowedTools
        self.disableModelInvocation = disableModelInvocation
        self.license = license
        self.metadata = metadata
        self.adaptationHints = adaptationHints
    }

    public func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: CodingKeys.self)
        try container.encodeIfPresent(allowedTools, forKey: .allowedTools)
        try container.encodeIfPresent(disableModelInvocation, forKey: .disableModelInvocation)
        try container.encodeIfPresent(license, forKey: .license)
        try container.encodeIfPresent(metadata, forKey: .metadata)
        try container.encodeIfPresent(adaptationHints, forKey: .adaptationHints)
    }
}

public struct SkillFileDTO: Sendable, Codable, Equatable, Identifiable {
    public var id: String { filePath }
    public let filePath: String
    public let content: String
    public let sizeBytes: Int?

    enum CodingKeys: String, CodingKey {
        case filePath = "file_path"
        case content
        case sizeBytes = "size_bytes"
    }

    public init(filePath: String, content: String, sizeBytes: Int? = nil) {
        self.filePath = filePath
        self.content = content
        self.sizeBytes = sizeBytes
    }

    public var resolvedSizeBytes: Int {
        sizeBytes ?? content.utf8.count
    }
}

/// Binary template asset metadata stored in `skill_assets`.
/// Exact wire parity with Go `SkillAssetDTO` (intentionally omits `created_at`).
public struct SkillAssetDTO: Sendable, Codable, Equatable, Identifiable {
    public let id: String
    public let path: String
    public let filename: String
    public let mimeType: String
    public let sizeBytes: Int
    public let sha256: String

    enum CodingKeys: String, CodingKey {
        case id
        case path
        case filename
        case mimeType = "mime_type"
        case sizeBytes = "size_bytes"
        case sha256
    }

    public init(
        id: String,
        path: String,
        filename: String,
        mimeType: String,
        sizeBytes: Int,
        sha256: String
    ) {
        self.id = id
        self.path = path
        self.filename = filename
        self.mimeType = mimeType
        self.sizeBytes = sizeBytes
        self.sha256 = sha256
    }
}

/// Lightweight list item returned by `GET /v1/bots/{id}/skills` and SSE `bot_skills_updated`.
/// Strictly matches Go `SkillSummaryDTO` (does not include `frontmatter_meta` or `content`).
public struct SkillSummaryDTO: Sendable, Codable, Equatable, Identifiable {
    public let id: String
    public let scope: SkillScope
    public let botID: String?
    public let slug: String
    public let name: String
    public let description: String
    public let fileCount: Int
    public let assetCount: Int
    public let isEnabled: Bool
    public let sortOrder: Int
    public let version: Int
    @NullSafeArray public var adaptationHints: [String]
    public let createdBy: SkillCreatedBy
    public let createdAt: Date
    public let updatedAt: Date

    enum CodingKeys: String, CodingKey {
        case id
        case scope
        case botID = "bot_id"
        case slug
        case name
        case description
        case fileCount = "file_count"
        case assetCount = "asset_count"
        case isEnabled = "is_enabled"
        case sortOrder = "sort_order"
        case version
        case adaptationHints = "adaptation_hints"
        case createdBy = "created_by"
        case createdAt = "created_at"
        case updatedAt = "updated_at"
    }

    public init(
        id: String,
        scope: SkillScope,
        botID: String? = nil,
        slug: String,
        name: String,
        description: String,
        fileCount: Int = 0,
        assetCount: Int = 0,
        isEnabled: Bool = true,
        sortOrder: Int = 0,
        version: Int = 1,
        adaptationHints: [String] = [],
        createdBy: SkillCreatedBy = .ui,
        createdAt: Date = Date(),
        updatedAt: Date = Date()
    ) {
        self.id = id
        self.scope = scope
        self.botID = botID
        self.slug = slug
        self.name = name
        self.description = description
        self.fileCount = fileCount
        self.assetCount = assetCount
        self.isEnabled = isEnabled
        self.sortOrder = sortOrder
        self.version = version
        self._adaptationHints = NullSafeArray(wrappedValue: adaptationHints)
        self.createdBy = createdBy
        self.createdAt = createdAt
        self.updatedAt = updatedAt
    }

    public var companionCount: Int {
        fileCount + assetCount
    }

    public var knownAdaptationHints: [SkillAdaptationHint] {
        SkillAdaptationHint.knownHints(from: adaptationHints)
    }

    public func withEnabled(_ enabled: Bool) -> SkillSummaryDTO {
        SkillSummaryDTO(
            id: id,
            scope: scope,
            botID: botID,
            slug: slug,
            name: name,
            description: description,
            fileCount: fileCount,
            assetCount: assetCount,
            isEnabled: enabled,
            sortOrder: sortOrder,
            version: version,
            adaptationHints: adaptationHints,
            createdBy: createdBy,
            createdAt: createdAt,
            updatedAt: updatedAt
        )
    }
}

/// Full skill payload returned by detail, create, import, and update endpoints.
public struct SkillDetailDTO: Sendable, Codable, Equatable, Identifiable {
    public let id: String
    public let scope: SkillScope
    public let botID: String?
    public let slug: String
    public let name: String
    public let description: String
    public let fileCount: Int
    public let assetCount: Int
    public let isEnabled: Bool
    public let sortOrder: Int
    public let version: Int
    @NullSafeArray public var adaptationHints: [String]
    public let createdBy: SkillCreatedBy
    public let createdAt: Date
    public let updatedAt: Date
    public let content: String
    public let frontmatterMeta: SkillFrontmatterMeta
    @NullSafeArray public var files: [SkillFileDTO]
    @NullSafeArray public var assets: [SkillAssetDTO]

    enum CodingKeys: String, CodingKey {
        case id
        case scope
        case botID = "bot_id"
        case slug
        case name
        case description
        case fileCount = "file_count"
        case assetCount = "asset_count"
        case isEnabled = "is_enabled"
        case sortOrder = "sort_order"
        case version
        case adaptationHints = "adaptation_hints"
        case createdBy = "created_by"
        case createdAt = "created_at"
        case updatedAt = "updated_at"
        case content
        case frontmatterMeta = "frontmatter_meta"
        case files
        case assets
    }

    public init(
        id: String,
        scope: SkillScope,
        botID: String? = nil,
        slug: String,
        name: String,
        description: String,
        fileCount: Int = 0,
        assetCount: Int = 0,
        isEnabled: Bool = true,
        sortOrder: Int = 0,
        version: Int = 1,
        adaptationHints: [String] = [],
        createdBy: SkillCreatedBy = .ui,
        createdAt: Date = Date(),
        updatedAt: Date = Date(),
        content: String,
        frontmatterMeta: SkillFrontmatterMeta = SkillFrontmatterMeta(),
        files: [SkillFileDTO] = [],
        assets: [SkillAssetDTO] = []
    ) {
        self.id = id
        self.scope = scope
        self.botID = botID
        self.slug = slug
        self.name = name
        self.description = description
        self.fileCount = fileCount
        self.assetCount = assetCount
        self.isEnabled = isEnabled
        self.sortOrder = sortOrder
        self.version = version
        self._adaptationHints = NullSafeArray(wrappedValue: adaptationHints)
        self.createdBy = createdBy
        self.createdAt = createdAt
        self.updatedAt = updatedAt
        self.content = content
        self.frontmatterMeta = frontmatterMeta
        self._files = NullSafeArray(wrappedValue: files)
        self._assets = NullSafeArray(wrappedValue: assets)
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        scope = try c.decode(SkillScope.self, forKey: .scope)
        botID = try c.decodeIfPresent(String.self, forKey: .botID)
        slug = try c.decode(String.self, forKey: .slug)
        name = try c.decode(String.self, forKey: .name)
        description = try c.decode(String.self, forKey: .description)
        fileCount = try c.decodeIfPresent(Int.self, forKey: .fileCount) ?? 0
        assetCount = try c.decodeIfPresent(Int.self, forKey: .assetCount) ?? 0
        isEnabled = try c.decode(Bool.self, forKey: .isEnabled)
        sortOrder = try c.decodeIfPresent(Int.self, forKey: .sortOrder) ?? 0
        version = try c.decode(Int.self, forKey: .version)
        _adaptationHints = try c.decode(NullSafeArray<String>.self, forKey: .adaptationHints)
        createdBy = try c.decode(SkillCreatedBy.self, forKey: .createdBy)
        createdAt = try c.decode(Date.self, forKey: .createdAt)
        updatedAt = try c.decode(Date.self, forKey: .updatedAt)
        content = try c.decode(String.self, forKey: .content)
        frontmatterMeta = try c.decodeIfPresent(SkillFrontmatterMeta.self, forKey: .frontmatterMeta) ?? SkillFrontmatterMeta()
        _files = try c.decode(NullSafeArray<SkillFileDTO>.self, forKey: .files)
        _assets = try c.decode(NullSafeArray<SkillAssetDTO>.self, forKey: .assets)
    }

    public var summary: SkillSummaryDTO {
        SkillSummaryDTO(
            id: id,
            scope: scope,
            botID: botID,
            slug: slug,
            name: name,
            description: description,
            fileCount: fileCount,
            assetCount: assetCount,
            isEnabled: isEnabled,
            sortOrder: sortOrder,
            version: version,
            adaptationHints: adaptationHints,
            createdBy: createdBy,
            createdAt: createdAt,
            updatedAt: updatedAt
        )
    }

    public var companionCount: Int {
        files.count + assets.count
    }

    public var effectiveAdaptationHints: [SkillAdaptationHint] {
        var combined = adaptationHints
        if let metaHints = frontmatterMeta.adaptationHints {
            combined.append(contentsOf: metaHints)
        }
        return SkillAdaptationHint.knownHints(from: combined)
    }
}

public struct SkillListResponse: Sendable, Codable, Equatable {
    @NullSafeArray public var skills: [SkillSummaryDTO]

    public init(skills: [SkillSummaryDTO] = []) {
        self._skills = NullSafeArray(wrappedValue: skills)
    }
}

// MARK: - Requests (Strict `DisallowUnknownFields()` Whitelist Encoding)

public struct CreateSkillFileInput: Sendable, Codable, Equatable {
    public let filePath: String
    public let content: String

    enum CodingKeys: String, CodingKey {
        case filePath = "file_path"
        case content
    }

    public init(filePath: String, content: String) {
        self.filePath = filePath
        self.content = content
    }
}

public struct CreateBotSkillRequest: Sendable, Codable, Equatable {
    public let name: String
    public let slug: String?
    public let description: String
    public let content: String
    public let frontmatterMeta: SkillFrontmatterMeta?
    public let files: [CreateSkillFileInput]?
    public let isEnabled: Bool?
    public let sortOrder: Int?

    enum CodingKeys: String, CodingKey {
        case name
        case slug
        case description
        case content
        case frontmatterMeta = "frontmatter_meta"
        case files
        case isEnabled = "is_enabled"
        case sortOrder = "sort_order"
    }

    public init(
        name: String,
        slug: String? = nil,
        description: String,
        content: String,
        frontmatterMeta: SkillFrontmatterMeta? = nil,
        files: [CreateSkillFileInput]? = nil,
        isEnabled: Bool? = nil,
        sortOrder: Int? = nil
    ) {
        self.name = name
        self.slug = slug
        self.description = description
        self.content = content
        self.frontmatterMeta = frontmatterMeta
        self.files = files
        self.isEnabled = isEnabled
        self.sortOrder = sortOrder
    }

    public func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: CodingKeys.self)
        try container.encode(name, forKey: .name)
        try container.encodeIfPresent(slug, forKey: .slug)
        try container.encode(description, forKey: .description)
        try container.encode(content, forKey: .content)
        try container.encodeIfPresent(frontmatterMeta, forKey: .frontmatterMeta)
        try container.encodeIfPresent(files, forKey: .files)
        try container.encodeIfPresent(isEnabled, forKey: .isEnabled)
        try container.encodeIfPresent(sortOrder, forKey: .sortOrder)
    }
}

public typealias CreateSkillRequest = CreateBotSkillRequest

public struct UpdateBotSkillRequest: Sendable, Codable, Equatable {
    public let expectedVersion: Int?
    public let name: String?
    public let slug: String?
    public let description: String?
    public let content: String?
    public let frontmatterMeta: SkillFrontmatterMeta?
    public let files: [CreateSkillFileInput]?
    public let excludeFilePaths: [String]?
    public let deleteAssetPaths: [String]?
    public let isEnabled: Bool?
    public let sortOrder: Int?

    enum CodingKeys: String, CodingKey {
        case expectedVersion = "expected_version"
        case name
        case slug
        case description
        case content
        case frontmatterMeta = "frontmatter_meta"
        case files
        case excludeFilePaths = "exclude_file_paths"
        case deleteAssetPaths = "delete_asset_paths"
        case isEnabled = "is_enabled"
        case sortOrder = "sort_order"
    }

    public init(
        expectedVersion: Int? = nil,
        name: String? = nil,
        slug: String? = nil,
        description: String? = nil,
        content: String? = nil,
        frontmatterMeta: SkillFrontmatterMeta? = nil,
        files: [CreateSkillFileInput]? = nil,
        excludeFilePaths: [String]? = nil,
        deleteAssetPaths: [String]? = nil,
        isEnabled: Bool? = nil,
        sortOrder: Int? = nil
    ) {
        self.expectedVersion = expectedVersion
        self.name = name
        self.slug = slug
        self.description = description
        self.content = content
        self.frontmatterMeta = frontmatterMeta
        self.files = files
        self.excludeFilePaths = excludeFilePaths
        self.deleteAssetPaths = deleteAssetPaths
        self.isEnabled = isEnabled
        self.sortOrder = sortOrder
    }

    public func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: CodingKeys.self)
        try container.encodeIfPresent(expectedVersion, forKey: .expectedVersion)
        try container.encodeIfPresent(name, forKey: .name)
        try container.encodeIfPresent(slug, forKey: .slug)
        try container.encodeIfPresent(description, forKey: .description)
        try container.encodeIfPresent(content, forKey: .content)
        try container.encodeIfPresent(frontmatterMeta, forKey: .frontmatterMeta)
        try container.encodeIfPresent(files, forKey: .files)
        try container.encodeIfPresent(excludeFilePaths, forKey: .excludeFilePaths)
        try container.encodeIfPresent(deleteAssetPaths, forKey: .deleteAssetPaths)
        try container.encodeIfPresent(isEnabled, forKey: .isEnabled)
        try container.encodeIfPresent(sortOrder, forKey: .sortOrder)
    }
}

public typealias UpdateSkillRequest = UpdateBotSkillRequest

// MARK: - Conflict Details, Export & SSE Payloads

/// Returned in `APIErrorDTO.details` on HTTP `409 ERR_CONFLICT` (`expected_version` mismatch).
public struct SkillConflictDetails: Sendable, Codable, Equatable {
    public let currentVersion: Int
    public let current: SkillDetailDTO?

    enum CodingKeys: String, CodingKey {
        case currentVersion = "current_version"
        case current
    }

    public init(currentVersion: Int, current: SkillDetailDTO? = nil) {
        self.currentVersion = currentVersion
        self.current = current
    }
}

/// Returned in `APIErrorDTO.details` on HTTP `409 skill_slug_conflict`.
public struct SkillSlugConflictDetails: Sendable, Codable, Equatable {
    public let slug: String
    public let existingID: String?
    public let existingName: String

    enum CodingKeys: String, CodingKey {
        case slug
        case existingID = "existing_id"
        case existingName = "existing_name"
    }

    public init(slug: String, existingID: String? = nil, existingName: String) {
        self.slug = slug
        self.existingID = existingID
        self.existingName = existingName
    }
}

/// Payload for SSE `bot_skills_updated` and `sync_events` (`entity_type = "skill"`).
public struct BotSkillsUpdatedEventData: Sendable, Codable, Equatable {
    public let botID: String
    public let skillID: String
    public let op: SyncOp
    public let skill: SkillSummaryDTO?

    enum CodingKeys: String, CodingKey {
        case botID = "bot_id"
        case skillID = "skill_id"
        case op
        case skill
    }

    public init(botID: String, skillID: String, op: SyncOp, skill: SkillSummaryDTO? = nil) {
        self.botID = botID
        self.skillID = skillID
        self.op = op
        self.skill = skill
    }
}

/// Authenticated `.zip` skill archive download payload.
public struct SkillExportPayload: Sendable, Equatable {
    public let data: Data
    public let filename: String
    public let contentType: String

    public init(data: Data, filename: String, contentType: String = "application/zip") {
        self.data = data
        self.filename = filename
        self.contentType = contentType
    }
}

public extension FairyAPIError {
    var isSkillSlugConflict: Bool {
        if case .httpError(let status, let apiError) = self {
            return status == 409 && apiError?.code == .skillSlugConflict
        }
        return false
    }

    var isSkillVersionConflict: Bool {
        if case .httpError(let status, let apiError) = self {
            return status == 409 && apiError?.code == .conflict
        }
        return false
    }

    var skillSlugConflictDetails: SkillSlugConflictDetails? {
        guard case .httpError(_, let apiError) = self,
              apiError?.code == .skillSlugConflict,
              let details = apiError?.details else {
            return nil
        }
        if let decoded = try? details.decode(SkillSlugConflictDetails.self) {
            return decoded
        }
        guard let slug = details["slug"]?.stringValue else { return nil }
        let existingName = details["existing_name"]?.stringValue ?? slug
        let existingID = details["existing_id"]?.stringValue
        return SkillSlugConflictDetails(slug: slug, existingID: existingID, existingName: existingName)
    }

    var skillVersionConflictDetails: SkillConflictDetails? {
        guard case .httpError(409, let apiError) = self,
              apiError?.code == .conflict,
              let details = apiError?.details else {
            return nil
        }
        if let decoded = try? details.decode(SkillConflictDetails.self) {
            return decoded
        }
        guard let version = details["current_version"]?.intValue else { return nil }
        let current = try? details["current"]?.decode(SkillDetailDTO.self)
        return SkillConflictDetails(currentVersion: version, current: current)
    }
}
