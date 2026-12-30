import Darwin
import FairyCore
import Foundation
import SQLite3
import XCTest
@testable import Fairy

final class LegacyMigrationTests: XCTestCase {
    private final class InMemoryKeychainBackend: KeychainStorageBackend, @unchecked Sendable {
        private let lock = NSLock()
        private var storage: [String: Data] = [:]
        private var forcedError: (any Error)?

        private func key(service: String, account: String) -> String {
            "\(service)::\(account)"
        }

        func setForcedError(_ error: (any Error)?) {
            lock.lock()
            defer { lock.unlock() }
            forcedError = error
        }

        func readData(service: String, account: String) throws -> Data? {
            lock.lock()
            defer { lock.unlock() }
            if let err = forcedError {
                throw err
            }
            return storage[key(service: service, account: account)]
        }

        func writeData(_ data: Data, service: String, account: String) throws {
            lock.lock()
            defer { lock.unlock() }
            if let err = forcedError {
                throw err
            }
            storage[key(service: service, account: account)] = data
        }

        func deleteData(service: String, account: String) throws {
            lock.lock()
            defer { lock.unlock() }
            if let err = forcedError {
                throw err
            }
            storage.removeValue(forKey: key(service: service, account: account))
        }
    }

    private func makeIsolatedDefaults() -> (UserDefaults, String) {
        let suite = "com.eloxt.fairy.tests.legacy-migration.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        return (defaults, suite)
    }

    private func createLegacySQLiteDB(
        at url: URL,
        meta: [String: String],
        localToolSettings: [String: String]
    ) throws {
        try FileManager.default.createDirectory(at: url.deletingLastPathComponent(), withIntermediateDirectories: true)
        var db: OpaquePointer?
        let rc = sqlite3_open_v2(url.path, &db, SQLITE_OPEN_READWRITE | SQLITE_OPEN_CREATE, nil)
        guard rc == SQLITE_OK, let db else {
            throw NSError(domain: "LegacyMigrationTests", code: Int(rc))
        }
        defer { sqlite3_close(db) }

        let schema = """
        CREATE TABLE meta (
            key TEXT PRIMARY KEY,
            value TEXT NOT NULL
        );
        CREATE TABLE local_tool_settings (
            user_id TEXT PRIMARY KEY,
            payload TEXT NOT NULL,
            updated_at INTEGER NOT NULL
        );
        """
        XCTAssertEqual(sqlite3_exec(db, schema, nil, nil, nil), SQLITE_OK)

        let transient = unsafeBitCast(-1, to: sqlite3_destructor_type.self)

        for (k, v) in meta {
            var stmt: OpaquePointer?
            XCTAssertEqual(sqlite3_prepare_v2(db, "INSERT INTO meta(key, value) VALUES(?, ?);", -1, &stmt, nil), SQLITE_OK)
            _ = k.withCString { sqlite3_bind_text(stmt, 1, $0, -1, transient) }
            _ = v.withCString { sqlite3_bind_text(stmt, 2, $0, -1, transient) }
            XCTAssertEqual(sqlite3_step(stmt), SQLITE_DONE)
            sqlite3_finalize(stmt)
        }

        for (uid, payload) in localToolSettings {
            var stmt: OpaquePointer?
            XCTAssertEqual(
                sqlite3_prepare_v2(
                    db,
                    "INSERT INTO local_tool_settings(user_id, payload, updated_at) VALUES(?, ?, 1735500000);",
                    -1,
                    &stmt,
                    nil
                ),
                SQLITE_OK
            )
            _ = uid.withCString { sqlite3_bind_text(stmt, 1, $0, -1, transient) }
            _ = payload.withCString { sqlite3_bind_text(stmt, 2, $0, -1, transient) }
            XCTAssertEqual(sqlite3_step(stmt), SQLITE_DONE)
            sqlite3_finalize(stmt)
        }
    }

    func testActionsUnifiedV220PreventsSilentPrivilegeEscalation() throws {
        let fm = FileManager.default
        let tempDir = fm.temporaryDirectory.appendingPathComponent("fairy-mig-noesc-\(UUID().uuidString)", isDirectory: true)
        defer { try? fm.removeItem(at: tempDir) }
        let dbURL = tempDir.appendingPathComponent("fairy_cache.db")

        let legacyPayload = """
        {
          "permission_mode": "allow_all",
          "confirm_high_risk_shell": true,
          "allow_screen_capture": true,
          "allow_clipboard": true,
          "authorized_dirs": ["/Users/alice/Projects", "/Users/alice/Projects/", "/Users/alice/Notes"],
          "allow_file_write": true,
          "allow_open_resource": true,
          "allow_shell_exec": false,
          "quickchat_auto_context": false,
          "actions_unified_v220": false
        }
        """

        try createLegacySQLiteDB(
            at: dbURL,
            meta: [
                "client_instance_id": "inst_legacy_001",
                "ui_language": "zh-CN",
                "appearance": "dark",
                "quickchat_shortcut": "Option+Space",
                "toggle_main_shortcut": "Command+Shift+F",
            ],
            localToolSettings: [
                "user_partial": legacyPayload,
            ]
        )

        let beforeBytes = try Data(contentsOf: dbURL)
        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let migrator = LegacyMyGoMigrator(
            defaults: defaults,
            candidateDatabasePaths: [dbURL],
            keychainBackend: InMemoryKeychainBackend()
        )
        let report = migrator.migrateIfNeeded()
        XCTAssertEqual(report.status, .migrated)

        // Legacy SQLite file MUST remain byte-identical (strictly SQLITE_OPEN_READONLY).
        let afterBytes = try Data(contentsOf: dbURL)
        XCTAssertEqual(beforeBytes, afterBytes, "Legacy SQLite DB must never be modified")

        // Verify meta keys migrated cleanly.
        XCTAssertEqual(defaults.string(forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey), "inst_legacy_001")
        XCTAssertEqual(defaults.string(forKey: LegacyMyGoMigrator.languageDefaultsKey), FairyLanguagePreference.zhCN.rawValue)
        XCTAssertEqual(defaults.string(forKey: LegacyMyGoMigrator.appearanceDefaultsKey), FairyAppearancePreference.dark.rawValue)
        XCTAssertEqual(defaults.string(forKey: LegacyMyGoMigrator.quickChatShortcutDefaultsKey), "Option+Space")
        XCTAssertEqual(defaults.string(forKey: LegacyMyGoMigrator.toggleMainShortcutDefaultsKey), "Command+Shift+F")
        XCTAssertTrue(defaults.bool(forKey: LegacyMyGoMigrator.migrationMarkerKey))

        // CRITICAL: Verify ZERO silent privilege escalation for actions_unified_v220.
        let migrated = try XCTUnwrap(
            LegacyMyGoMigrator.loadMigratedLocalToolsConfig(forUserID: "user_partial", defaults: defaults)
        )
        XCTAssertFalse(migrated.actionsUnifiedV220, "actions_unified_v220 MUST stay false when allow_shell_exec was false")
        XCTAssertFalse(migrated.allowShellExec, "allow_shell_exec MUST NEVER be silently escalated to true")
        XCTAssertTrue(migrated.allowFileWrite, "allow_file_write must be preserved verbatim")
        XCTAssertTrue(migrated.allowOpenResource, "allow_open_resource must be preserved verbatim")
        XCTAssertFalse(migrated.actionsUnifiedEnabled, "Unified toggle UI state MUST stay OFF")
        XCTAssertTrue(migrated.hasLegacyPartialActions, "Partial legacy state MUST be flagged for UI hint")

        // Verify all other config fields preserved & deduplicated.
        XCTAssertEqual(migrated.permissionMode, .allowAll)
        XCTAssertTrue(migrated.confirmHighRiskShell)
        XCTAssertTrue(migrated.allowScreenCapture)
        XCTAssertTrue(migrated.allowClipboardRead)
        XCTAssertTrue(migrated.allowClipboardWrite)
        XCTAssertFalse(migrated.quickChatContextEnabled)
        XCTAssertEqual(migrated.authorizedDirs, ["/Users/alice/Projects", "/Users/alice/Notes"])
    }

    func testAllThreeActionBooleansTrueAutoUpgradesActionsUnifiedV220() throws {
        let fm = FileManager.default
        let tempDir = fm.temporaryDirectory.appendingPathComponent("fairy-mig-alltrue-\(UUID().uuidString)", isDirectory: true)
        defer { try? fm.removeItem(at: tempDir) }
        let dbURL = tempDir.appendingPathComponent("fairy_cache.db")

        let allTruePayload = """
        {
          "permission_mode": "tiered",
          "allow_screen_capture": false,
          "allow_clipboard_read": true,
          "allow_clipboard_write": false,
          "authorized_dirs": ["/Users/bob/Work"],
          "allow_file_write": true,
          "allow_open_resource": true,
          "allow_shell_exec": true,
          "quickchat_context_enabled": true,
          "actions_unified_v220": false
        }
        """

        try createLegacySQLiteDB(
            at: dbURL,
            meta: ["global_shortcut": "CommandOrControl+Shift+F"],
            localToolSettings: ["user_all_true": allTruePayload]
        )

        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let migrator = LegacyMyGoMigrator(
            defaults: defaults,
            candidateDatabasePaths: [dbURL],
            keychainBackend: InMemoryKeychainBackend()
        )
        let report = migrator.migrateIfNeeded()
        XCTAssertEqual(report.status, .migrated)
        XCTAssertEqual(defaults.string(forKey: LegacyMyGoMigrator.toggleMainShortcutDefaultsKey), "CommandOrControl+Shift+F")

        let migrated = try XCTUnwrap(
            LegacyMyGoMigrator.loadMigratedLocalToolsConfig(forUserID: "user_all_true", defaults: defaults)
        )
        XCTAssertTrue(migrated.actionsUnifiedV220, "All three action booleans true MUST auto-upgrade actions_unified_v220 = true")
        XCTAssertTrue(migrated.allowFileWrite)
        XCTAssertTrue(migrated.allowOpenResource)
        XCTAssertTrue(migrated.allowShellExec)
        XCTAssertTrue(migrated.actionsUnifiedEnabled)
        XCTAssertFalse(migrated.hasLegacyPartialActions)
        XCTAssertTrue(migrated.allowClipboardRead)
        XCTAssertFalse(migrated.allowClipboardWrite)
    }

    func testIdempotentSecondRunAndNeverOverwritesNewAppSettings() throws {
        let fm = FileManager.default
        let tempDir = fm.temporaryDirectory.appendingPathComponent("fairy-mig-idem-\(UUID().uuidString)", isDirectory: true)
        defer { try? fm.removeItem(at: tempDir) }
        let dbURL = tempDir.appendingPathComponent("fairy_cache.db")

        try createLegacySQLiteDB(
            at: dbURL,
            meta: [
                "client_instance_id": "inst_old",
                "ui_language": "zh-Hans",
                "appearance": "light",
                "quickchat_shortcut": "Option+Space",
            ],
            localToolSettings: [
                "u1": #"{"allow_file_write":true,"allow_open_resource":true,"allow_shell_exec":true}"#,
            ]
        )

        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        // Simulate user having already configured appearance & language in FairyMac 4.0 before migration.
        defaults.set(FairyLanguagePreference.en.rawValue, forKey: LegacyMyGoMigrator.languageDefaultsKey)
        defaults.set(FairyAppearancePreference.dark.rawValue, forKey: LegacyMyGoMigrator.appearanceDefaultsKey)

        let migrator = LegacyMyGoMigrator(
            defaults: defaults,
            candidateDatabasePaths: [dbURL],
            keychainBackend: InMemoryKeychainBackend()
        )
        let first = migrator.migrateIfNeeded()
        XCTAssertEqual(first.status, .migrated)

        // Existing V4 values must NOT be overwritten; unset values MUST be migrated.
        XCTAssertEqual(defaults.string(forKey: LegacyMyGoMigrator.languageDefaultsKey), FairyLanguagePreference.en.rawValue)
        XCTAssertEqual(defaults.string(forKey: LegacyMyGoMigrator.appearanceDefaultsKey), FairyAppearancePreference.dark.rawValue)
        XCTAssertEqual(defaults.string(forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey), "inst_old")
        XCTAssertEqual(defaults.string(forKey: LegacyMyGoMigrator.quickChatShortcutDefaultsKey), "Option+Space")

        // User modifies settings after migration; second run must be an idempotent no-op.
        defaults.set("inst_new_user_override", forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey)
        let second = migrator.migrateIfNeeded()
        XCTAssertEqual(second.status, .alreadyMigrated)
        XCTAssertEqual(defaults.string(forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey), "inst_new_user_override")
    }

    func testMissingAndCorruptDatabaseDegradeSafely() throws {
        let fm = FileManager.default
        let tempDir = fm.temporaryDirectory.appendingPathComponent("fairy-mig-corrupt-\(UUID().uuidString)", isDirectory: true)
        try fm.createDirectory(at: tempDir, withIntermediateDirectories: true)
        defer { try? fm.removeItem(at: tempDir) }

        // 1. Missing database
        let (defaults1, suite1) = makeIsolatedDefaults()
        defer { defaults1.removePersistentDomain(forName: suite1) }
        let missingURL = tempDir.appendingPathComponent("does_not_exist.db")
        let migrator1 = LegacyMyGoMigrator(
            defaults: defaults1,
            candidateDatabasePaths: [missingURL],
            keychainBackend: InMemoryKeychainBackend()
        )
        let report1 = migrator1.migrateIfNeeded()
        XCTAssertEqual(report1.status, .noLegacyDatabaseFound)
        XCTAssertTrue(defaults1.bool(forKey: LegacyMyGoMigrator.migrationMarkerKey))

        // 2. Corrupt (non-SQLite garbage) database file
        let (defaults2, suite2) = makeIsolatedDefaults()
        defer { defaults2.removePersistentDomain(forName: suite2) }
        let corruptURL = tempDir.appendingPathComponent("corrupt_fairy_cache.db")
        try Data("not a valid sqlite database payload @@@###".utf8).write(to: corruptURL)

        let migrator2 = LegacyMyGoMigrator(
            defaults: defaults2,
            candidateDatabasePaths: [corruptURL],
            keychainBackend: InMemoryKeychainBackend()
        )
        let report2 = migrator2.migrateIfNeeded()
        XCTAssertEqual(report2.status, .degradedOnCorruptDatabase)
        XCTAssertTrue(defaults2.bool(forKey: LegacyMyGoMigrator.migrationMarkerKey))
    }

    func testKeychainMigrationTransfersLegacyAndNeverOverwritesPrimary() throws {
        let account = KeychainTokenStore.accountKey(forServerURL: "https://fairy.eloxt.cn")

        // Case A: Legacy MyGo raw refresh token in service "fairy" migrates cleanly to "com.eloxt.fairy".
        let backendA = InMemoryKeychainBackend()
        try backendA.writeData(
            Data("legacy_refresh_tok_xyz".utf8),
            service: KeychainTokenStore.legacyService,
            account: KeychainTokenStore.legacyMyGoRefreshAccount
        )
        let (defaultsA, suiteA) = makeIsolatedDefaults()
        defer { defaultsA.removePersistentDomain(forName: suiteA) }

        let migratorA = LegacyMyGoMigrator(
            defaults: defaultsA,
            candidateDatabasePaths: [],
            keychainBackend: backendA,
            keychainAccount: account,
            fallbackDeviceID: "dev-mac-1"
        )
        let reportA = migratorA.migrateIfNeeded(preferredUserID: "user_42")
        XCTAssertEqual(reportA.status, .migrated)
        XCTAssertTrue(reportA.migratedKeychainCredentials)
        XCTAssertFalse(reportA.skippedExistingKeychainCredentials)

        let primaryDataA = try XCTUnwrap(try backendA.readData(service: KeychainTokenStore.primaryService, account: account))
        let decodedA = try FairyJSON.decoder.decode(AuthCredentials.self, from: primaryDataA)
        XCTAssertEqual(decodedA.refreshToken, "legacy_refresh_tok_xyz")
        XCTAssertEqual(decodedA.deviceID, "dev-mac-1")
        XCTAssertEqual(decodedA.userID, "user_42")

        // Case B: Existing credentials in "com.eloxt.fairy" MUST NOT be overwritten by legacy "fairy".
        let backendB = InMemoryKeychainBackend()
        let existingNewCreds = AuthCredentials(
            accessToken: "new_access",
            accessExpiresAt: Date().addingTimeInterval(3600),
            refreshToken: "new_refresh_keep_me",
            refreshExpiresAt: Date().addingTimeInterval(86400),
            deviceID: "dev-v4",
            userID: "user_v4"
        )
        try backendB.writeData(
            try FairyJSON.encoder.encode(existingNewCreds),
            service: KeychainTokenStore.primaryService,
            account: account
        )
        try backendB.writeData(
            Data("stale_legacy_refresh".utf8),
            service: KeychainTokenStore.legacyService,
            account: KeychainTokenStore.legacyMyGoRefreshAccount
        )

        let (defaultsB, suiteB) = makeIsolatedDefaults()
        defer { defaultsB.removePersistentDomain(forName: suiteB) }

        let migratorB = LegacyMyGoMigrator(
            defaults: defaultsB,
            candidateDatabasePaths: [],
            keychainBackend: backendB,
            keychainAccount: account
        )
        let reportB = migratorB.migrateIfNeeded()
        XCTAssertFalse(reportB.migratedKeychainCredentials)
        XCTAssertTrue(reportB.skippedExistingKeychainCredentials)

        let primaryDataB = try XCTUnwrap(try backendB.readData(service: KeychainTokenStore.primaryService, account: account))
        let decodedB = try FairyJSON.decoder.decode(AuthCredentials.self, from: primaryDataB)
        XCTAssertEqual(decodedB.refreshToken, "new_refresh_keep_me")
    }

    func testKeychainMigrationSupportsSameServiceAndUnbundledFairyServiceWithTombstone() throws {
        let account = KeychainTokenStore.accountKey(forServerURL: "https://fairy.eloxt.cn")

        // Case 1: Production MyGo writes "fairyrefresh_token" under the SAME service "com.eloxt.fairy".
        let backendProd = InMemoryKeychainBackend()
        try backendProd.writeData(
            Data("prod_same_service_refresh".utf8),
            service: KeychainTokenStore.primaryService,
            account: KeychainTokenStore.legacyMyGoRefreshAccount
        )
        // Also seed a lower-priority service "Fairy" to verify production "com.eloxt.fairy" wins.
        try backendProd.writeData(
            Data("unbundled_lower_priority_refresh".utf8),
            service: "Fairy",
            account: KeychainTokenStore.legacyMyGoRefreshAccount
        )

        let (defaultsProd, suiteProd) = makeIsolatedDefaults()
        defer { defaultsProd.removePersistentDomain(forName: suiteProd) }

        let migratorProd = LegacyMyGoMigrator(
            defaults: defaultsProd,
            candidateDatabasePaths: [],
            keychainBackend: backendProd,
            keychainAccount: account,
            fallbackDeviceID: "dev-prod"
        )
        let reportProd = migratorProd.migrateIfNeeded(preferredUserID: "user_prod")
        XCTAssertEqual(reportProd.status, .migrated)
        XCTAssertTrue(reportProd.migratedKeychainCredentials)

        let migratedProdData = try XCTUnwrap(
            try backendProd.readData(service: KeychainTokenStore.primaryService, account: account)
        )
        let decodedProd = try FairyJSON.decoder.decode(AuthCredentials.self, from: migratedProdData)
        XCTAssertEqual(decodedProd.refreshToken, "prod_same_service_refresh")
        XCTAssertEqual(decodedProd.userID, "user_prod")

        // Verify tombstone written matching KeychainTokenStore.legacyTombstoneAccount.
        let tombstoneProd = try XCTUnwrap(
            try backendProd.readData(
                service: KeychainTokenStore.primaryService,
                account: migratorProd.legacyTombstoneAccount
            )
        )
        XCTAssertEqual(String(data: tombstoneProd, encoding: .utf8), "1")

        // Case 2: Unbundled MyGo writes "fairyrefresh_token" under service "Fairy".
        let backendUnbundled = InMemoryKeychainBackend()
        try backendUnbundled.writeData(
            Data("unbundled_fairy_refresh".utf8),
            service: "Fairy",
            account: KeychainTokenStore.legacyMyGoRefreshAccount
        )
        let (defaultsUnbundled, suiteUnbundled) = makeIsolatedDefaults()
        defer { defaultsUnbundled.removePersistentDomain(forName: suiteUnbundled) }

        let migratorUnbundled = LegacyMyGoMigrator(
            defaults: defaultsUnbundled,
            candidateDatabasePaths: [],
            keychainBackend: backendUnbundled,
            keychainAccount: account
        )
        let reportUnbundled = migratorUnbundled.migrateIfNeeded()
        XCTAssertEqual(reportUnbundled.status, .migrated)
        XCTAssertTrue(reportUnbundled.migratedKeychainCredentials)

        let migratedUnbundledData = try XCTUnwrap(
            try backendUnbundled.readData(service: KeychainTokenStore.primaryService, account: account)
        )
        let decodedUnbundled = try FairyJSON.decoder.decode(AuthCredentials.self, from: migratedUnbundledData)
        XCTAssertEqual(decodedUnbundled.refreshToken, "unbundled_fairy_refresh")

        let tombstoneUnbundled = try XCTUnwrap(
            try backendUnbundled.readData(
                service: KeychainTokenStore.primaryService,
                account: migratorUnbundled.legacyTombstoneAccount
            )
        )
        XCTAssertEqual(String(data: tombstoneUnbundled, encoding: .utf8), "1")
    }

    func testWALModeDatabaseInReadOnlyDirectoryMigratesUncheckpointedRowsWithZeroDirectoryWrites() throws {
        let fm = FileManager.default
        let roDir = fm.temporaryDirectory.appendingPathComponent("fairy-mig-wal-ro-\(UUID().uuidString)", isDirectory: true)
        try fm.createDirectory(at: roDir, withIntermediateDirectories: true)
        defer {
            _ = Darwin.chmod(roDir.path, 0o755)
            try? fm.removeItem(at: roDir)
        }
        let dbURL = roDir.appendingPathComponent("fairy_cache.db")

        // Create a real WAL-mode database and keep an active writer handle open with uncheckpointed WAL frames
        // (wal_autocheckpoint=0) while locking the parent directory to chmod 0555.
        var db: OpaquePointer?
        XCTAssertEqual(sqlite3_open_v2(dbURL.path, &db, SQLITE_OPEN_READWRITE | SQLITE_OPEN_CREATE, nil), SQLITE_OK)
        let writerDB = try XCTUnwrap(db)
        defer { sqlite3_close(writerDB) }

        let initSQL = """
        PRAGMA journal_mode=WAL;
        PRAGMA wal_autocheckpoint=0;
        CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
        CREATE TABLE local_tool_settings (user_id TEXT PRIMARY KEY, payload TEXT NOT NULL, updated_at INTEGER NOT NULL);
        INSERT INTO meta(key, value) VALUES('client_instance_id', 'inst_wal_uncheckpointed');
        INSERT INTO meta(key, value) VALUES('appearance', 'auto');
        INSERT INTO local_tool_settings(user_id, payload, updated_at) VALUES(
            'wal_user',
            '{"permission_mode":"tiered","allow_file_write":true,"allow_open_resource":true,"allow_shell_exec":false}',
            1735500000
        );
        """
        XCTAssertEqual(sqlite3_exec(writerDB, initSQL, nil, nil, nil), SQLITE_OK)

        // Verify -wal actually holds uncheckpointed data before making directory read-only.
        let walPath = dbURL.path + "-wal"
        let walAttrs = try fm.attributesOfItem(atPath: walPath)
        XCTAssertGreaterThan((walAttrs[.size] as? NSNumber)?.intValue ?? 0, 0, "Expected non-empty uncheckpointed WAL file")

        let beforeFiles = try fm.contentsOfDirectory(atPath: roDir.path).sorted()
        let beforeDBBytes = try Data(contentsOf: dbURL)
        let beforeWALBytes = try Data(contentsOf: URL(fileURLWithPath: walPath))

        // Lock legacy directory to 0555 (read + execute only, zero write permission).
        XCTAssertEqual(Darwin.chmod(roDir.path, 0o555), 0)

        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let migrator = LegacyMyGoMigrator(
            defaults: defaults,
            candidateDatabasePaths: [dbURL],
            keychainBackend: InMemoryKeychainBackend()
        )
        let report = migrator.migrateIfNeeded()
        XCTAssertEqual(report.status, .migrated)

        // Verify uncheckpointed WAL rows were completely read and migrated.
        XCTAssertEqual(defaults.string(forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey), "inst_wal_uncheckpointed")
        XCTAssertEqual(defaults.string(forKey: LegacyMyGoMigrator.appearanceDefaultsKey), FairyAppearancePreference.system.rawValue)
        let walCfg = try XCTUnwrap(LegacyMyGoMigrator.loadMigratedLocalToolsConfig(forUserID: "wal_user", defaults: defaults))
        XCTAssertFalse(walCfg.allowShellExec)
        XCTAssertTrue(walCfg.hasLegacyPartialActions)

        // Verify legacy read-only directory had ZERO new files and ZERO byte modifications.
        let afterFiles = try fm.contentsOfDirectory(atPath: roDir.path).sorted()
        XCTAssertEqual(beforeFiles, afterFiles)
        XCTAssertEqual(beforeDBBytes, try Data(contentsOf: dbURL))
        XCTAssertEqual(beforeWALBytes, try Data(contentsOf: URL(fileURLWithPath: walPath)))
    }

    func testMultiAccountLocalToolSettingsMigratesAllUsersEvenWithPreferredUserID() throws {
        let fm = FileManager.default
        let tempDir = fm.temporaryDirectory.appendingPathComponent("fairy-mig-multi-\(UUID().uuidString)", isDirectory: true)
        defer { try? fm.removeItem(at: tempDir) }
        let dbURL = tempDir.appendingPathComponent("fairy_cache.db")

        try createLegacySQLiteDB(
            at: dbURL,
            meta: ["last_user_id": "user_alpha"],
            localToolSettings: [
                "user_alpha": #"{"permission_mode":"tiered","allow_file_write":true,"allow_open_resource":false,"allow_shell_exec":false}"#,
                "user_beta": #"{"permission_mode":"allow_all","allow_file_write":true,"allow_open_resource":true,"allow_shell_exec":true}"#,
                "user_gamma": #"{"permission_mode":"tiered","authorized_dirs":["/Users/gamma/Docs"]}"#,
            ]
        )

        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let migrator = LegacyMyGoMigrator(
            defaults: defaults,
            candidateDatabasePaths: [dbURL],
            keychainBackend: InMemoryKeychainBackend()
        )
        let report = migrator.migrateIfNeeded(preferredUserID: "user_alpha")
        XCTAssertEqual(report.status, .migrated)
        XCTAssertEqual(Set(report.migratedLocalToolsByUser.keys), ["user_alpha", "user_beta", "user_gamma"])

        let alpha = try XCTUnwrap(LegacyMyGoMigrator.loadMigratedLocalToolsConfig(forUserID: "user_alpha", defaults: defaults))
        XCTAssertFalse(alpha.actionsUnifiedV220)
        XCTAssertFalse(alpha.allowShellExec)
        XCTAssertTrue(alpha.allowFileWrite)

        let beta = try XCTUnwrap(LegacyMyGoMigrator.loadMigratedLocalToolsConfig(forUserID: "user_beta", defaults: defaults))
        XCTAssertEqual(beta.permissionMode, .allowAll)
        XCTAssertTrue(beta.actionsUnifiedV220)

        let gamma = try XCTUnwrap(LegacyMyGoMigrator.loadMigratedLocalToolsConfig(forUserID: "user_gamma", defaults: defaults))
        XCTAssertEqual(gamma.authorizedDirs, ["/Users/gamma/Docs"])
    }

    func testTransientKeychainErrorDefersMarkerAndSucceedsOnRetry() throws {
        let fm = FileManager.default
        let tempDir = fm.temporaryDirectory.appendingPathComponent("fairy-mig-kcretry-\(UUID().uuidString)", isDirectory: true)
        defer { try? fm.removeItem(at: tempDir) }
        let dbURL = tempDir.appendingPathComponent("fairy_cache.db")

        try createLegacySQLiteDB(
            at: dbURL,
            meta: [
                "client_instance_id": "inst_retry_01",
                "last_user_id": "user_retry",
                "device_id": "dev_retry",
            ],
            localToolSettings: [:]
        )

        let account = KeychainTokenStore.accountKey(forServerURL: "https://fairy.eloxt.cn")
        let backend = InMemoryKeychainBackend()
        try backend.writeData(
            Data("retry_refresh_token_ok".utf8),
            service: KeychainTokenStore.primaryService,
            account: KeychainTokenStore.legacyMyGoRefreshAccount
        )
        // Simulate locked Keychain (errSecInteractionNotAllowed) during first launch.
        backend.setForcedError(KeychainTokenStore.KeychainError.interactionNotAllowed)

        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let migrator = LegacyMyGoMigrator(
            defaults: defaults,
            candidateDatabasePaths: [dbURL],
            keychainBackend: backend,
            keychainAccount: account
        )

        let first = migrator.migrateIfNeeded()
        XCTAssertEqual(first.status, .migrated)
        XCTAssertTrue(first.keychainMigrationDeferred)
        XCTAssertFalse(first.migratedKeychainCredentials)
        XCTAssertTrue(defaults.bool(forKey: LegacyMyGoMigrator.sqliteMigrationMarkerKey))
        XCTAssertFalse(defaults.bool(forKey: LegacyMyGoMigrator.keychainMigrationMarkerKey), "Transient Keychain error must NOT set keychain completion marker")
        XCTAssertFalse(defaults.bool(forKey: LegacyMyGoMigrator.migrationMarkerKey), "Transient Keychain error must NOT burn overall migration marker")
        XCTAssertEqual(defaults.string(forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey), "inst_retry_01")

        // User edits a V4 setting before next launch; retry must NOT re-run SQLite or clobber it.
        defaults.set("inst_v4_modified", forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey)

        // Keychain unlocks before second launch.
        backend.setForcedError(nil)
        let second = migrator.migrateIfNeeded()
        XCTAssertEqual(second.status, .migrated)
        XCTAssertFalse(second.keychainMigrationDeferred)
        XCTAssertTrue(second.migratedKeychainCredentials)
        XCTAssertTrue(defaults.bool(forKey: LegacyMyGoMigrator.keychainMigrationMarkerKey))
        XCTAssertTrue(defaults.bool(forKey: LegacyMyGoMigrator.migrationMarkerKey))
        XCTAssertEqual(defaults.string(forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey), "inst_v4_modified")

        let primaryData = try XCTUnwrap(try backend.readData(service: KeychainTokenStore.primaryService, account: account))
        let creds = try FairyJSON.decoder.decode(AuthCredentials.self, from: primaryData)
        XCTAssertEqual(creds.refreshToken, "retry_refresh_token_ok")
        XCTAssertEqual(creds.userID, "user_retry")
        XCTAssertEqual(creds.deviceID, "dev_retry")

        let tombstone = try XCTUnwrap(
            try backend.readData(service: KeychainTokenStore.primaryService, account: migrator.legacyTombstoneAccount)
        )
        XCTAssertEqual(String(data: tombstone, encoding: .utf8), "1")

        // Third launch is a pure idempotent no-op.
        let third = migrator.migrateIfNeeded()
        XCTAssertEqual(third.status, .alreadyMigrated)

        // Verify R2-P2-2: when SQLite already completed and Keychain retry finds no legacy credentials,
        // status reports .alreadyMigrated rather than .noLegacyDatabaseFound.
        let (defaultsNoCred, suiteNoCred) = makeIsolatedDefaults()
        defer { defaultsNoCred.removePersistentDomain(forName: suiteNoCred) }
        let emptyBackend = InMemoryKeychainBackend()
        emptyBackend.setForcedError(KeychainTokenStore.KeychainError.interactionNotAllowed)
        let migratorNoCred = LegacyMyGoMigrator(
            defaults: defaultsNoCred,
            candidateDatabasePaths: [dbURL],
            keychainBackend: emptyBackend,
            keychainAccount: account
        )
        let firstNoCred = migratorNoCred.migrateIfNeeded()
        XCTAssertEqual(firstNoCred.status, .migrated)
        XCTAssertTrue(firstNoCred.keychainMigrationDeferred)
        emptyBackend.setForcedError(nil)
        let retryNoCred = migratorNoCred.migrateIfNeeded()
        XCTAssertEqual(retryNoCred.status, .alreadyMigrated)
        XCTAssertFalse(retryNoCred.keychainMigrationDeferred)
        XCTAssertTrue(defaultsNoCred.bool(forKey: LegacyMyGoMigrator.migrationMarkerKey))
    }

    func testSymlinkLegacyDatabaseAndWALSymlinkAreRejectedWithoutTempLeftovers() throws {
        let fm = FileManager.default
        let tempDir = fm.temporaryDirectory.appendingPathComponent("fairy-mig-symlink-\(UUID().uuidString)", isDirectory: true)
        try fm.createDirectory(at: tempDir, withIntermediateDirectories: true)
        defer { try? fm.removeItem(at: tempDir) }

        let targetDB = tempDir.appendingPathComponent("secret_target.db")
        try createLegacySQLiteDB(
            at: targetDB,
            meta: ["client_instance_id": "should_never_be_read"],
            localToolSettings: [:]
        )

        let beforeTempSnapshots = Set(
            (try? fm.contentsOfDirectory(atPath: fm.temporaryDirectory.path))?
                .filter { $0.hasPrefix("fairy-legacy-mig-") } ?? []
        )

        // Case A: fairy_cache.db itself is a symlink -> must be rejected via O_NOFOLLOW.
        let symlinkDB = tempDir.appendingPathComponent("fairy_cache.db")
        try fm.createSymbolicLink(atPath: symlinkDB.path, withDestinationPath: targetDB.path)

        let (defaultsA, suiteA) = makeIsolatedDefaults()
        defer { defaultsA.removePersistentDomain(forName: suiteA) }

        let migratorA = LegacyMyGoMigrator(
            defaults: defaultsA,
            candidateDatabasePaths: [symlinkDB],
            keychainBackend: InMemoryKeychainBackend()
        )
        let reportA = migratorA.migrateIfNeeded()
        XCTAssertEqual(reportA.status, .degradedOnCorruptDatabase)
        XCTAssertNil(defaultsA.string(forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey))

        // Case B: regular fairy_cache.db with a symlink sibling fairy_cache.db-wal -> must be rejected via O_NOFOLLOW.
        let regularDir = tempDir.appendingPathComponent("wal_symlink_case", isDirectory: true)
        try fm.createDirectory(at: regularDir, withIntermediateDirectories: true)
        let regularDB = regularDir.appendingPathComponent("fairy_cache.db")
        try createLegacySQLiteDB(
            at: regularDB,
            meta: ["client_instance_id": "should_not_migrate_when_wal_is_symlink"],
            localToolSettings: [:]
        )
        let walSymlink = regularDir.appendingPathComponent("fairy_cache.db-wal")
        try fm.createSymbolicLink(atPath: walSymlink.path, withDestinationPath: "/etc/hosts")

        let (defaultsB, suiteB) = makeIsolatedDefaults()
        defer { defaultsB.removePersistentDomain(forName: suiteB) }

        let migratorB = LegacyMyGoMigrator(
            defaults: defaultsB,
            candidateDatabasePaths: [regularDB],
            keychainBackend: InMemoryKeychainBackend()
        )
        let reportB = migratorB.migrateIfNeeded()
        XCTAssertEqual(reportB.status, .degradedOnCorruptDatabase)
        XCTAssertNil(defaultsB.string(forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey))

        // Verify zero leaked temporary snapshot directories.
        let afterTempSnapshots = Set(
            (try? fm.contentsOfDirectory(atPath: fm.temporaryDirectory.path))?
                .filter { $0.hasPrefix("fairy-legacy-mig-") } ?? []
        )
        XCTAssertEqual(afterTempSnapshots, beforeTempSnapshots, "No temporary snapshot dirs may leak after symlink rejection")
    }
}
