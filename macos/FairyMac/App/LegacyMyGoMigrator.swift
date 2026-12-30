import Darwin
import FairyCore
import Foundation
import SQLite3

/// Swift representation of `desktop/model/local_tools.go` (`LocalToolsConfig`) preserved during
/// one-shot migration from legacy MyGo `fairy_cache.db` into `FairyMac` 4.0.
public struct LegacyLocalToolsConfig: Sendable, Codable, Equatable {
    public var permissionMode: ClientPermissionMode
    public var confirmHighRiskShell: Bool
    public var allowScreenCapture: Bool
    public var allowClipboardRead: Bool
    public var allowClipboardWrite: Bool
    public var authorizedDirs: [String]
    public var allowFileWrite: Bool
    public var allowOpenResource: Bool
    public var allowShellExec: Bool
    public var quickChatContextEnabled: Bool
    public var actionsUnifiedV220: Bool

    /// Alias for `permissionMode` aligning with architecture docs (`approval_mode`).
    public var approvalMode: ClientPermissionMode {
        get { permissionMode }
        set { permissionMode = newValue }
    }

    public init(
        permissionMode: ClientPermissionMode = .tiered,
        confirmHighRiskShell: Bool = true,
        allowScreenCapture: Bool = false,
        allowClipboardRead: Bool = false,
        allowClipboardWrite: Bool = false,
        authorizedDirs: [String] = [],
        allowFileWrite: Bool = false,
        allowOpenResource: Bool = false,
        allowShellExec: Bool = false,
        quickChatContextEnabled: Bool = true,
        actionsUnifiedV220: Bool = false
    ) {
        self.permissionMode = permissionMode
        self.confirmHighRiskShell = confirmHighRiskShell
        self.allowScreenCapture = allowScreenCapture
        self.allowClipboardRead = allowClipboardRead
        self.allowClipboardWrite = allowClipboardWrite
        self.authorizedDirs = authorizedDirs
        self.allowFileWrite = allowFileWrite
        self.allowOpenResource = allowOpenResource
        self.allowShellExec = allowShellExec
        self.quickChatContextEnabled = quickChatContextEnabled
        self.actionsUnifiedV220 = actionsUnifiedV220
    }

    /// Exact mirror of `desktop/model/local_tools.go:38-43` (`ActionsUnifiedEnabled`):
    /// returns the UI switch state for the V2.20 unified local-actions toggle
    /// without silently escalating legacy configs where `allowOpenResource` or `allowFileWrite`
    /// was `true` while `allowShellExec` was `false`.
    public var actionsUnifiedEnabled: Bool {
        if actionsUnifiedV220 {
            return allowFileWrite && allowOpenResource && allowShellExec
        }
        return allowShellExec
    }

    /// Exact mirror of `desktop/model/local_tools.go:48-50` (`HasLegacyPartialActions`):
    /// reports whether a pre-V2.20 config has partial local action permissions enabled
    /// (`allowOpenResource` or `allowFileWrite`) while `allowShellExec` remains disabled.
    public var hasLegacyPartialActions: Bool {
        !actionsUnifiedV220 && !allowShellExec && (allowOpenResource || allowFileWrite)
    }

    /// Applies V4.0 migration normalization & strict `actions_unified_v220` anti-escalation guard:
    /// - When `actionsUnifiedV220 == false && allowShellExec == false`:
    ///   NEVER escalates `allowShellExec` to `true`, even if `allowOpenResource` and/or
    ///   `allowFileWrite` are `true`; preserves all three booleans and keeps `actionsUnifiedV220 = false`
    ///   so the unified toggle stays `OFF` (partial legacy state) until explicit user opt-in.
    /// - When `allowOpenResource && allowFileWrite && allowShellExec` are all `true`:
    ///   automatically upgrades `actionsUnifiedV220 = true`.
    public func normalizedForV4Migration() -> LegacyLocalToolsConfig {
        var out = self
        if out.permissionMode != .allowAll {
            out.permissionMode = .tiered
        }

        // Clean and deduplicate authorized directories preserving order.
        var seen: Set<String> = []
        var cleanDirs: [String] = []
        for raw in out.authorizedDirs {
            let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
            if trimmed.isEmpty { continue }
            let cleaned = FileSecurity.posixPathClean(trimmed)
            if seen.insert(cleaned).inserted {
                cleanDirs.append(cleaned)
            }
        }
        out.authorizedDirs = cleanDirs

        // Strict V2.20 anti-privilege-escalation rule:
        if !out.actionsUnifiedV220 && !out.allowShellExec {
            // Preserve all three booleans verbatim; NEVER silently turn on allowShellExec.
            out.actionsUnifiedV220 = false
        } else if out.allowOpenResource && out.allowFileWrite && out.allowShellExec {
            // All three already explicitly enabled -> safely upgrade unified flag.
            out.actionsUnifiedV220 = true
        }
        return out
    }

    enum CodingKeys: String, CodingKey {
        case permissionMode = "permission_mode"
        case approvalMode = "approval_mode"
        case confirmHighRiskShell = "confirm_high_risk_shell"
        case allowScreenCapture = "allow_screen_capture"
        case allowClipboard = "allow_clipboard"
        case allowClipboardRead = "allow_clipboard_read"
        case allowClipboardWrite = "allow_clipboard_write"
        case authorizedDirs = "authorized_dirs"
        case allowFileWrite = "allow_file_write"
        case allowOpenResource = "allow_open_resource"
        case allowShellExec = "allow_shell_exec"
        case quickChatAutoContext = "quickchat_auto_context"
        case quickChatContextEnabled = "quickchat_context_enabled"
        case actionsUnifiedV220 = "actions_unified_v220"
    }

    public init(from decoder: any Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)

        let rawMode = try container.decodeIfPresent(String.self, forKey: .permissionMode)
            ?? container.decodeIfPresent(String.self, forKey: .approvalMode)
            ?? "tiered"
        let parsedMode = ClientPermissionMode(wireValue: rawMode.trimmingCharacters(in: .whitespacesAndNewlines).lowercased())
        self.permissionMode = parsedMode == .allowAll ? .allowAll : .tiered

        self.confirmHighRiskShell = try container.decodeIfPresent(Bool.self, forKey: .confirmHighRiskShell) ?? true
        self.allowScreenCapture = try container.decodeIfPresent(Bool.self, forKey: .allowScreenCapture) ?? false

        let legacyUnifiedClipboard = try container.decodeIfPresent(Bool.self, forKey: .allowClipboard)
        self.allowClipboardRead = try container.decodeIfPresent(Bool.self, forKey: .allowClipboardRead)
            ?? legacyUnifiedClipboard
            ?? false
        self.allowClipboardWrite = try container.decodeIfPresent(Bool.self, forKey: .allowClipboardWrite)
            ?? legacyUnifiedClipboard
            ?? false

        self.authorizedDirs = try container.decodeIfPresent([String].self, forKey: .authorizedDirs) ?? []
        self.allowFileWrite = try container.decodeIfPresent(Bool.self, forKey: .allowFileWrite) ?? false
        self.allowOpenResource = try container.decodeIfPresent(Bool.self, forKey: .allowOpenResource) ?? false
        self.allowShellExec = try container.decodeIfPresent(Bool.self, forKey: .allowShellExec) ?? false
        self.quickChatContextEnabled = try container.decodeIfPresent(Bool.self, forKey: .quickChatContextEnabled)
            ?? container.decodeIfPresent(Bool.self, forKey: .quickChatAutoContext)
            ?? true
        self.actionsUnifiedV220 = try container.decodeIfPresent(Bool.self, forKey: .actionsUnifiedV220) ?? false
    }

    public func encode(to encoder: any Encoder) throws {
        var container = encoder.container(keyedBy: CodingKeys.self)
        try container.encode(permissionMode.rawValue, forKey: .permissionMode)
        try container.encode(confirmHighRiskShell, forKey: .confirmHighRiskShell)
        try container.encode(allowScreenCapture, forKey: .allowScreenCapture)
        try container.encode(allowClipboardRead, forKey: .allowClipboardRead)
        try container.encode(allowClipboardWrite, forKey: .allowClipboardWrite)
        try container.encode(allowClipboardRead || allowClipboardWrite, forKey: .allowClipboard)
        try container.encode(authorizedDirs, forKey: .authorizedDirs)
        try container.encode(allowFileWrite, forKey: .allowFileWrite)
        try container.encode(allowOpenResource, forKey: .allowOpenResource)
        try container.encode(allowShellExec, forKey: .allowShellExec)
        try container.encode(quickChatContextEnabled, forKey: .quickChatContextEnabled)
        try container.encode(quickChatContextEnabled, forKey: .quickChatAutoContext)
        try container.encode(actionsUnifiedV220, forKey: .actionsUnifiedV220)
    }
}

/// Summary report returned by `LegacyMyGoMigrator.migrateIfNeeded()`.
public struct LegacyMigrationReport: Sendable, Equatable {
    public enum Status: String, Sendable, Equatable {
        case migrated
        case alreadyMigrated
        case noLegacyDatabaseFound
        case degradedOnCorruptDatabase
    }

    public let status: Status
    public let sourceDatabasePath: String?
    public let migratedMetaKeys: [String]
    public let migratedLocalToolsByUser: [String: LegacyLocalToolsConfig]
    public let migratedKeychainCredentials: Bool
    public let skippedExistingKeychainCredentials: Bool
    public let keychainMigrationDeferred: Bool

    public init(
        status: Status,
        sourceDatabasePath: String? = nil,
        migratedMetaKeys: [String] = [],
        migratedLocalToolsByUser: [String: LegacyLocalToolsConfig] = [:],
        migratedKeychainCredentials: Bool = false,
        skippedExistingKeychainCredentials: Bool = false,
        keychainMigrationDeferred: Bool = false
    ) {
        self.status = status
        self.sourceDatabasePath = sourceDatabasePath
        self.migratedMetaKeys = migratedMetaKeys
        self.migratedLocalToolsByUser = migratedLocalToolsByUser
        self.migratedKeychainCredentials = migratedKeychainCredentials
        self.skippedExistingKeychainCredentials = skippedExistingKeychainCredentials
        self.keychainMigrationDeferred = keychainMigrationDeferred
    }
}

/// One-shot, idempotent, strictly read-only migrator from legacy MyGo `fairy_cache.db`
/// and legacy MyGo Keychain services into `FairyMac` 4.0.
public final class LegacyMyGoMigrator: @unchecked Sendable {
    /// Persistent `UserDefaults` marker ensuring migration executes at most once once both
    /// SQLite and Keychain phases have completed without transient errors.
    public static let migrationMarkerKey = "legacy_mygo_migrated_v4"
    /// Phase marker for read-only SQLite migration.
    public static let sqliteMigrationMarkerKey = "legacy_mygo_sqlite_migrated_v4"
    /// Phase marker for Keychain migration (only set when Keychain access succeeds or returns not-found).
    public static let keychainMigrationMarkerKey = "legacy_mygo_keychain_migrated_v4"
    private static let cachedLegacyDeviceIDKey = "legacy_mygo_cached_device_id_v4"
    private static let cachedLegacyUserIDKey = "legacy_mygo_cached_user_id_v4"

    /// Default ordered legacy MyGo Keychain services scanned for `fairyrefresh_token` and
    /// `fairy.v1.refresh_token` (production app, unbundled dev app, dev bundle, lowercase fallback).
    public static let defaultLegacyKeychainServices: [String] = [
        KeychainTokenStore.primaryService,
        "Fairy",
        "com.eloxt.fairy.dev",
        KeychainTokenStore.legacyService,
    ]

    /// Target `UserDefaults` keys aligned with `FairyMac` and `FairyCore`.
    public static let clientInstanceIDDefaultsKey = "com.eloxt.fairy.clientInstanceID"
    public static let languageDefaultsKey = FairyLanguageStore.storageKey
    public static let appearanceDefaultsKey = "com.eloxt.fairy.appearance"
    public static let quickChatShortcutDefaultsKey = "com.eloxt.fairy.quickchatShortcut"
    public static let toggleMainShortcutDefaultsKey = "com.eloxt.fairy.toggleMainShortcut"
    public static let localToolsDefaultsKeyPrefix = "com.eloxt.fairy.localToolsConfig.v1."

    private let defaults: UserDefaults
    private let candidateDatabasePaths: [URL]
    private let keychainBackend: (any KeychainStorageBackend)?
    private let primaryKeychainService: String
    private let legacyKeychainServices: [String]
    private let keychainAccount: String
    private let fallbackDeviceID: String

    /// Tombstone account matching `KeychainTokenStore.legacyTombstoneAccount` (`"\(account).legacy_migrated"`).
    public var legacyTombstoneAccount: String {
        "\(keychainAccount).legacy_migrated"
    }

    public static func defaultCandidateDatabasePaths(homeDirectory: URL = FileManager.default.homeDirectoryForCurrentUser) -> [URL] {
        [
            homeDirectory
                .appendingPathComponent("Library", isDirectory: true)
                .appendingPathComponent("Application Support", isDirectory: true)
                .appendingPathComponent("Fairy", isDirectory: true)
                .appendingPathComponent("fairy_cache.db", isDirectory: false),
            homeDirectory
                .appendingPathComponent(".fairy-desktop", isDirectory: true)
                .appendingPathComponent("fairy_cache.db", isDirectory: false),
        ]
    }

    public static func localToolsDefaultsKey(forUserID userID: String) -> String {
        "\(localToolsDefaultsKeyPrefix)\(userID)"
    }

    public init(
        defaults: UserDefaults = .standard,
        candidateDatabasePaths: [URL]? = nil,
        keychainBackend: (any KeychainStorageBackend)? = SystemKeychainBackend(),
        primaryKeychainService: String = KeychainTokenStore.primaryService,
        legacyKeychainService: String = KeychainTokenStore.legacyService,
        legacyKeychainServices: [String]? = nil,
        keychainAccount: String = KeychainTokenStore.accountKey(forServerURL: "https://fairy.eloxt.cn"),
        fallbackDeviceID: String = ""
    ) {
        self.defaults = defaults
        self.candidateDatabasePaths = candidateDatabasePaths ?? Self.defaultCandidateDatabasePaths()
        self.keychainBackend = keychainBackend
        self.primaryKeychainService = primaryKeychainService
        self.keychainAccount = keychainAccount
        self.fallbackDeviceID = fallbackDeviceID

        // Deduplicate candidate legacy services while preserving strict priority order:
        // [primaryKeychainService ("com.eloxt.fairy"), "Fairy", "com.eloxt.fairy.dev", "fairy"]
        let rawList: [String]
        if let explicit = legacyKeychainServices {
            rawList = explicit
        } else if legacyKeychainService != KeychainTokenStore.legacyService
            && legacyKeychainService != primaryKeychainService
        {
            rawList = [primaryKeychainService, legacyKeychainService] + Self.defaultLegacyKeychainServices
        } else {
            rawList = [primaryKeychainService] + Self.defaultLegacyKeychainServices
        }
        var seen: Set<String> = []
        var ordered: [String] = []
        for svc in rawList {
            let trimmed = svc.trimmingCharacters(in: .whitespacesAndNewlines)
            if !trimmed.isEmpty && seen.insert(trimmed).inserted {
                ordered.append(trimmed)
            }
        }
        self.legacyKeychainServices = ordered
    }

    /// Loads a previously migrated (or saved) `LegacyLocalToolsConfig` for `userID` from `defaults`.
    public static func loadMigratedLocalToolsConfig(
        forUserID userID: String,
        defaults: UserDefaults = .standard
    ) -> LegacyLocalToolsConfig? {
        let trimmed = userID.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty,
              let data = defaults.data(forKey: localToolsDefaultsKey(forUserID: trimmed))
        else {
            return nil
        }
        return try? JSONDecoder().decode(LegacyLocalToolsConfig.self, from: data)
    }

    /// Executes one-shot read-only migration if `legacy_mygo_migrated_v4` is not yet set.
    /// - Strictly copies legacy SQLite DB (+ optional `-wal`/`-shm`) to a private temp snapshot
    ///   before opening with `SQLITE_OPEN_READONLY` (zero bytes written to legacy directory, works
    ///   even on `0555` read-only directories with uncheckpointed WAL data).
    /// - Migrates ALL `user_id` rows from `local_tool_settings` into isolated per-user keys.
    /// - Never overwrites values the user already modified in `FairyMac` 4.0.
    /// - Enforces `actions_unified_v220` anti-privilege-escalation rules.
    /// - Retries Keychain migration on a later launch if a transient error (e.g., locked Keychain) occurs.
    @discardableResult
    public func migrateIfNeeded(preferredUserID: String? = nil) -> LegacyMigrationReport {
        if defaults.bool(forKey: Self.migrationMarkerKey) {
            return LegacyMigrationReport(status: .alreadyMigrated)
        }

        var migratedMetaKeys: [String] = []
        var migratedLocalTools: [String: LegacyLocalToolsConfig] = [:]
        var resolvedLastUserID = preferredUserID?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if resolvedLastUserID.isEmpty {
            resolvedLastUserID = defaults.string(forKey: Self.cachedLegacyUserIDKey) ?? ""
        }
        var resolvedDeviceID = fallbackDeviceID.trimmingCharacters(in: .whitespacesAndNewlines)
        if resolvedDeviceID.isEmpty {
            resolvedDeviceID = defaults.string(forKey: Self.cachedLegacyDeviceIDKey) ?? ""
        }
        let sqliteAlreadyDone = defaults.bool(forKey: Self.sqliteMigrationMarkerKey)
        var sourceDBPath: String?
        var status: LegacyMigrationReport.Status = sqliteAlreadyDone ? .alreadyMigrated : .noLegacyDatabaseFound
        if !sqliteAlreadyDone {
            if let dbURL = firstExistingDatabaseURL() {
                sourceDBPath = dbURL.path
                if let snapshot = createReadOnlySQLiteSnapshot(from: dbURL) {
                    defer { snapshot.cleanup() }
                    var db: OpaquePointer?
                    let openRC = sqlite3_open_v2(snapshot.databaseURL.path, &db, SQLITE_OPEN_READONLY, nil)
                    if openRC == SQLITE_OK, let db {
                        defer { sqlite3_close(db) }

                        // Verify the file is a valid readable SQLite schema before extracting tables.
                        if isReadableSQLiteDatabase(db) {
                            let meta = readMetaTable(db)
                            migratedMetaKeys = applyMetaToDefaults(meta)

                            if resolvedLastUserID.isEmpty,
                               let metaUser = meta["last_user_id"]?.trimmingCharacters(in: .whitespacesAndNewlines),
                               !metaUser.isEmpty
                            {
                                resolvedLastUserID = metaUser
                            }
                            if resolvedDeviceID.isEmpty,
                               let metaDevice = meta["device_id"]?.trimmingCharacters(in: .whitespacesAndNewlines),
                               !metaDevice.isEmpty
                            {
                                resolvedDeviceID = metaDevice
                            }

                            // Migrate ALL user accounts in local_tool_settings (never drop sibling accounts).
                            let rawConfigs = readLocalToolSettings(db)
                            for (uid, rawJSON) in rawConfigs {
                                guard let data = rawJSON.data(using: .utf8),
                                      let decoded = try? JSONDecoder().decode(LegacyLocalToolsConfig.self, from: data)
                                else {
                                    continue
                                }
                                let normalized = decoded.normalizedForV4Migration()
                                let storageKey = Self.localToolsDefaultsKey(forUserID: uid)
                                // Never overwrite settings already customized in FairyMac 4.0.
                                if defaults.object(forKey: storageKey) == nil,
                                   let encoded = try? JSONEncoder().encode(normalized)
                                {
                                    defaults.set(encoded, forKey: storageKey)
                                    migratedLocalTools[uid] = normalized
                                }
                            }
                            status = .migrated
                        } else {
                            status = .degradedOnCorruptDatabase
                        }
                    } else {
                        if let db { sqlite3_close(db) }
                        status = .degradedOnCorruptDatabase
                    }
                } else {
                    status = .degradedOnCorruptDatabase
                }
            }
            defaults.set(true, forKey: Self.sqliteMigrationMarkerKey)
        }

        if !resolvedLastUserID.isEmpty {
            defaults.set(resolvedLastUserID, forKey: Self.cachedLegacyUserIDKey)
        }
        if !resolvedDeviceID.isEmpty {
            defaults.set(resolvedDeviceID, forKey: Self.cachedLegacyDeviceIDKey)
        }

        var migratedKeychain = false
        var skippedKeychain = false
        var keychainDeferred = false

        if !defaults.bool(forKey: Self.keychainMigrationMarkerKey) {
            let outcome = migrateKeychainCredentialsIfNeeded(
                deviceID: resolvedDeviceID,
                userID: resolvedLastUserID
            )
            switch outcome {
            case .migrated:
                migratedKeychain = true
                defaults.set(true, forKey: Self.keychainMigrationMarkerKey)
            case .skippedExistingPrimary:
                skippedKeychain = true
                defaults.set(true, forKey: Self.keychainMigrationMarkerKey)
            case .noLegacyCredentials:
                defaults.set(true, forKey: Self.keychainMigrationMarkerKey)
            case .transientFailure:
                // Never burn the completion marker on transient Keychain failures (e.g. locked keychain);
                // allow automatic retry on a subsequent foreground launch.
                keychainDeferred = true
            }
        }

        if (status == .noLegacyDatabaseFound || status == .alreadyMigrated) && migratedKeychain {
            status = .migrated
        }

        if defaults.bool(forKey: Self.sqliteMigrationMarkerKey)
            && defaults.bool(forKey: Self.keychainMigrationMarkerKey)
        {
            defaults.set(true, forKey: Self.migrationMarkerKey)
            defaults.removeObject(forKey: Self.cachedLegacyDeviceIDKey)
            defaults.removeObject(forKey: Self.cachedLegacyUserIDKey)
        }

        return LegacyMigrationReport(
            status: status,
            sourceDatabasePath: sourceDBPath,
            migratedMetaKeys: migratedMetaKeys,
            migratedLocalToolsByUser: migratedLocalTools,
            migratedKeychainCredentials: migratedKeychain,
            skippedExistingKeychainCredentials: skippedKeychain,
            keychainMigrationDeferred: keychainDeferred
        )
    }

    // MARK: - SQLite WAL-Safe Read-Only Extraction

    private struct SQLiteSnapshot {
        let directoryURL: URL
        let databaseURL: URL

        func cleanup() {
            try? FileManager.default.removeItem(at: directoryURL)
        }
    }

    private static let maxSnapshotFileBytes: Int64 = 512 * 1024 * 1024
    private static let snapshotCopyChunkBytes = 64 * 1024

    private enum SnapshotCopyError: Error {
        case openFailed(Int32)
        case statFailed(Int32)
        case notRegularFile
        case fileTooLarge
        case readFailed(Int32)
        case writeFailed(Int32)
    }

    /// Copies the legacy SQLite database plus any sibling `-wal` and `-shm` files into a private
    /// disposable temporary directory (`0o700`) using `O_RDONLY | O_NOFOLLOW | O_NONBLOCK` + `fstat(S_IFREG)`
    /// + 64 KiB streaming copy into `O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW` (`0o600`), so
    /// symlinks/FIFOs/devices are rejected without blocking and zero bytes are written to the legacy directory
    /// (even when the legacy directory is `chmod 0555` read-only).
    private func createReadOnlySQLiteSnapshot(from sourceURL: URL) -> SQLiteSnapshot? {
        let fm = FileManager.default
        let tempRoot = fm.temporaryDirectory.appendingPathComponent(
            "fairy-legacy-mig-\(UUID().uuidString)",
            isDirectory: true
        )
        do {
            try fm.createDirectory(
                at: tempRoot,
                withIntermediateDirectories: true,
                attributes: [.posixPermissions: 0o700]
            )
            let dbName = sourceURL.lastPathComponent
            let destDB = tempRoot.appendingPathComponent(dbName, isDirectory: false)
            try copyRegularFileStreamingNoFollow(from: sourceURL, to: destDB)

            for suffix in ["-wal", "-shm"] {
                let siblingPath = sourceURL.path + suffix
                var lst = stat()
                // Use lstat so even a symlink (live or dangling) at -wal/-shm is detected and rejected.
                if Darwin.lstat(siblingPath, &lst) == 0 {
                    let siblingSrc = URL(fileURLWithPath: siblingPath)
                    let siblingDest = URL(fileURLWithPath: destDB.path + suffix)
                    try copyRegularFileStreamingNoFollow(from: siblingSrc, to: siblingDest)
                }
            }
            return SQLiteSnapshot(directoryURL: tempRoot, databaseURL: destDB)
        } catch {
            try? fm.removeItem(at: tempRoot)
            return nil
        }
    }

    private func copyRegularFileStreamingNoFollow(from src: URL, to dst: URL) throws {
        let srcFD = Darwin.open(src.path, O_RDONLY | O_NOFOLLOW | O_NONBLOCK)
        guard srcFD >= 0 else {
            throw SnapshotCopyError.openFailed(errno)
        }
        defer { _ = Darwin.close(srcFD) }

        var st = stat()
        guard Darwin.fstat(srcFD, &st) == 0 else {
            throw SnapshotCopyError.statFailed(errno)
        }
        guard (st.st_mode & S_IFMT) == S_IFREG else {
            throw SnapshotCopyError.notRegularFile
        }
        guard st.st_size >= 0 && Int64(st.st_size) <= Self.maxSnapshotFileBytes else {
            throw SnapshotCopyError.fileTooLarge
        }

        let dstFD = Darwin.open(dst.path, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW, mode_t(0o600))
        guard dstFD >= 0 else {
            throw SnapshotCopyError.openFailed(errno)
        }
        defer { _ = Darwin.close(dstFD) }

        var buffer = [UInt8](repeating: 0, count: Self.snapshotCopyChunkBytes)
        var totalCopied: Int64 = 0

        while true {
            let bytesRead: Int = buffer.withUnsafeMutableBytes { rawBuf in
                guard let base = rawBuf.baseAddress else { return 0 }
                while true {
                    let n = Darwin.read(srcFD, base, rawBuf.count)
                    if n < 0 && errno == EINTR {
                        continue
                    }
                    return n
                }
            }
            if bytesRead < 0 {
                throw SnapshotCopyError.readFailed(errno)
            }
            if bytesRead == 0 {
                break
            }
            totalCopied += Int64(bytesRead)
            if totalCopied > Self.maxSnapshotFileBytes {
                throw SnapshotCopyError.fileTooLarge
            }

            try buffer.withUnsafeBytes { rawBuf in
                guard let base = rawBuf.baseAddress else { return }
                var offset = 0
                while offset < bytesRead {
                    let written = Darwin.write(dstFD, base.advanced(by: offset), bytesRead - offset)
                    if written < 0 {
                        if errno == EINTR {
                            continue
                        }
                        throw SnapshotCopyError.writeFailed(errno)
                    }
                    if written == 0 {
                        throw SnapshotCopyError.writeFailed(EIO)
                    }
                    offset += written
                }
            }
        }
    }

    private func firstExistingDatabaseURL() -> URL? {
        for url in candidateDatabasePaths {
            var lst = stat()
            if Darwin.lstat(url.path, &lst) == 0 && (lst.st_mode & S_IFMT) != S_IFDIR {
                return url
            }
        }
        return nil
    }

    private func isReadableSQLiteDatabase(_ db: OpaquePointer) -> Bool {
        var stmt: OpaquePointer?
        let rc = sqlite3_prepare_v2(db, "SELECT count(*) FROM sqlite_master;", -1, &stmt, nil)
        guard rc == SQLITE_OK, let stmt else {
            return false
        }
        defer { sqlite3_finalize(stmt) }
        return sqlite3_step(stmt) == SQLITE_ROW
    }

    private func readMetaTable(_ db: OpaquePointer) -> [String: String] {
        var result: [String: String] = [:]
        var stmt: OpaquePointer?
        let sql = "SELECT key, value FROM meta;"
        guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
            return result
        }
        defer { sqlite3_finalize(stmt) }

        while sqlite3_step(stmt) == SQLITE_ROW {
            guard let keyPtr = sqlite3_column_text(stmt, 0),
                  let valPtr = sqlite3_column_text(stmt, 1)
            else {
                continue
            }
            let key = String(cString: keyPtr)
            let value = String(cString: valPtr)
            result[key] = value
        }
        return result
    }

    private func readLocalToolSettings(_ db: OpaquePointer) -> [(userID: String, payload: String)] {
        var rows: [(String, String)] = []
        var stmt: OpaquePointer?
        let sql = "SELECT user_id, payload FROM local_tool_settings;"

        guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
            return rows
        }
        defer { sqlite3_finalize(stmt) }

        while sqlite3_step(stmt) == SQLITE_ROW {
            guard let uidPtr = sqlite3_column_text(stmt, 0),
                  let payloadPtr = sqlite3_column_text(stmt, 1)
            else {
                continue
            }
            let uid = String(cString: uidPtr).trimmingCharacters(in: .whitespacesAndNewlines)
            let payload = String(cString: payloadPtr)
            if !uid.isEmpty && !payload.isEmpty {
                rows.append((uid, payload))
            }
        }
        return rows
    }

    // MARK: - Meta Mapping (Never Overwrites Existing V4 User Modifications)

    private func applyMetaToDefaults(_ meta: [String: String]) -> [String] {
        var migrated: [String] = []

        // 1. client_instance_id
        if let rawID = meta["client_instance_id"]?.trimmingCharacters(in: .whitespacesAndNewlines),
           !rawID.isEmpty,
           isUnsetOrEmptyString(forKey: Self.clientInstanceIDDefaultsKey)
        {
            defaults.set(rawID, forKey: Self.clientInstanceIDDefaultsKey)
            migrated.append("client_instance_id")
        }

        // 2. ui_language
        if let rawLang = meta["ui_language"]?.trimmingCharacters(in: .whitespacesAndNewlines),
           !rawLang.isEmpty,
           let normalizedLang = normalizeLegacyLanguage(rawLang),
           isUnsetOrEmptyString(forKey: Self.languageDefaultsKey)
        {
            defaults.set(normalizedLang.rawValue, forKey: Self.languageDefaultsKey)
            migrated.append("ui_language")
        }

        // 3. appearance ("auto" -> "system", "light", "dark")
        if let rawAppearance = meta["appearance"]?.trimmingCharacters(in: .whitespacesAndNewlines),
           !rawAppearance.isEmpty,
           let normalizedAppearance = normalizeLegacyAppearance(rawAppearance),
           isUnsetOrEmptyString(forKey: Self.appearanceDefaultsKey)
        {
            defaults.set(normalizedAppearance.rawValue, forKey: Self.appearanceDefaultsKey)
            migrated.append("appearance")
        }

        // 4. quickchat_shortcut (preserve even empty string if explicitly set in legacy DB; never overwrite if key exists in V4)
        if let rawQuickChat = meta["quickchat_shortcut"],
           defaults.object(forKey: Self.quickChatShortcutDefaultsKey) == nil
        {
            defaults.set(rawQuickChat.trimmingCharacters(in: .whitespacesAndNewlines), forKey: Self.quickChatShortcutDefaultsKey)
            migrated.append("quickchat_shortcut")
        }

        // 5. toggle_main_shortcut (prefer explicit `toggle_main_shortcut`, fallback to desktop/model/store.go `global_shortcut`)
        let rawToggleMain = meta["toggle_main_shortcut"] ?? meta["global_shortcut"]
        if let rawToggleMain,
           defaults.object(forKey: Self.toggleMainShortcutDefaultsKey) == nil
        {
            defaults.set(rawToggleMain.trimmingCharacters(in: .whitespacesAndNewlines), forKey: Self.toggleMainShortcutDefaultsKey)
            migrated.append("toggle_main_shortcut")
        }

        return migrated
    }

    private func isUnsetOrEmptyString(forKey key: String) -> Bool {
        guard let existing = defaults.string(forKey: key) else {
            return defaults.object(forKey: key) == nil
        }
        return existing.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    private func normalizeLegacyLanguage(_ raw: String) -> FairyLanguagePreference? {
        switch raw.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() {
        case "system", "auto":
            return .system
        case "zh", "zh-cn", "zh-hans", "zh_cn", "zh_hans":
            return .zhCN
        case "en", "en-us", "en_us", "en-gb":
            return .en
        default:
            return nil
        }
    }

    private func normalizeLegacyAppearance(_ raw: String) -> FairyAppearancePreference? {
        switch raw.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() {
        case "auto", "system":
            return .system
        case "light":
            return .light
        case "dark":
            return .dark
        default:
            return nil
        }
    }

    // MARK: - Keychain Migration (MyGo Legacy Services -> "com.eloxt.fairy" + Tombstone)

    private enum KeychainMigrationOutcome {
        case migrated
        case skippedExistingPrimary
        case noLegacyCredentials
        case transientFailure
    }

    private func migrateKeychainCredentialsIfNeeded(
        deviceID: String,
        userID: String
    ) -> KeychainMigrationOutcome {
        guard let backend = keychainBackend else {
            return .noLegacyCredentials
        }

        // 1. Check primary V4 account first; never overwrite existing credentials.
        do {
            if let existingPrimary = try backend.readData(service: primaryKeychainService, account: keychainAccount),
               !existingPrimary.isEmpty
            {
                try? backend.writeData(
                    Data("1".utf8),
                    service: primaryKeychainService,
                    account: legacyTombstoneAccount
                )
                return .skippedExistingPrimary
            }
        } catch {
            return .transientFailure
        }

        // 2. Honor existing legacy migration / logout tombstone so cleared credentials never resurrect.
        do {
            if let tombstone = try backend.readData(service: primaryKeychainService, account: legacyTombstoneAccount),
               !tombstone.isEmpty
            {
                return .noLegacyCredentials
            }
        } catch {
            return .transientFailure
        }

        // 3. Scan candidate legacy services in strict priority order:
        //    [primaryKeychainService ("com.eloxt.fairy"), "Fairy", "com.eloxt.fairy.dev", "fairy"]
        //    Same-service coexistence is safe because V4 uses "session:<url>" while legacy MyGo uses
        //    "fairyrefresh_token" / "fairy.v1.refresh_token".
        for legacyService in legacyKeychainServices {
            // 3a. Structured AuthCredentials JSON under a distinct legacy service.
            if legacyService != primaryKeychainService {
                do {
                    if let legacyData = try backend.readData(service: legacyService, account: keychainAccount),
                       let creds = try? FairyJSON.decoder.decode(AuthCredentials.self, from: legacyData),
                       (!creds.refreshToken.isEmpty || !creds.accessToken.isEmpty)
                    {
                        try backend.writeData(legacyData, service: primaryKeychainService, account: keychainAccount)
                        try backend.writeData(
                            Data("1".utf8),
                            service: primaryKeychainService,
                            account: legacyTombstoneAccount
                        )
                        return .migrated
                    }
                } catch {
                    return .transientFailure
                }
            }

            // 3b. Legacy MyGo raw refresh token accounts ("fairyrefresh_token", "fairy.v1.refresh_token").
            for legacyAccount in KeychainTokenStore.legacyFallbackRefreshAccounts {
                do {
                    guard let rawData = try backend.readData(service: legacyService, account: legacyAccount),
                          let rawRefresh = String(data: rawData, encoding: .utf8)?
                              .trimmingCharacters(in: .whitespacesAndNewlines),
                          !rawRefresh.isEmpty
                    else {
                        continue
                    }

                    let wrapped = AuthCredentials(
                        accessToken: "",
                        accessExpiresAt: Date.distantPast,
                        refreshToken: rawRefresh,
                        refreshExpiresAt: Date.distantFuture,
                        deviceID: deviceID,
                        userID: userID
                    )
                    guard let encoded = try? FairyJSON.encoder.encode(wrapped) else {
                        continue
                    }
                    try backend.writeData(encoded, service: primaryKeychainService, account: keychainAccount)
                    try backend.writeData(
                        Data("1".utf8),
                        service: primaryKeychainService,
                        account: legacyTombstoneAccount
                    )
                    return .migrated
                } catch {
                    return .transientFailure
                }
            }
        }

        return .noLegacyCredentials
    }
}
