import FairyCore
import Foundation
import SQLite3
import XCTest
@testable import Fairy

final class LegacyMigrationTests: XCTestCase {
    private final class InMemoryKeychainBackend: KeychainStorageBackend, @unchecked Sendable {
        private let lock = NSLock()
        private var storage: [String: Data] = [:]

        private func key(service: String, account: String) -> String {
            "\(service)::\(account)"
        }

        func readData(service: String, account: String) throws -> Data? {
            lock.lock()
            defer { lock.unlock() }
            return storage[key(service: service, account: account)]
        }

        func writeData(_ data: Data, service: String, account: String) throws {
            lock.lock()
            defer { lock.unlock() }
            storage[key(service: service, account: account)] = data
        }

        func deleteData(service: String, account: String) throws {
            lock.lock()
            defer { lock.unlock() }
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
}
