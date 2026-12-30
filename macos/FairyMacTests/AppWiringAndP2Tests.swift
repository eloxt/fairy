import AppKit
import Carbon.HIToolbox
import CryptoKit
import Darwin
import FairyCore
import Foundation
import XCTest
@testable import Fairy

final class AppWiringAndP2Tests: XCTestCase {
    // MARK: - Helpers & Test Doubles

    private final class LockedBox<Value>: @unchecked Sendable {
        private let lock = NSLock()
        private var value: Value

        init(_ initial: Value) {
            self.value = initial
        }

        func withLock<R>(_ body: (inout Value) -> R) -> R {
            lock.withLock { body(&value) }
        }

        var current: Value {
            lock.withLock { value }
        }
    }

    private final class InMemoryKeychainBackend: KeychainStorageBackend, @unchecked Sendable {
        private let lock = NSLock()
        private var storage: [String: Data] = [:]

        private func key(_ service: String, _ account: String) -> String {
            "\(service)|\(account)"
        }

        func readData(service: String, account: String) throws -> Data? {
            lock.withLock { storage[key(service, account)] }
        }

        func writeData(_ data: Data, service: String, account: String) throws {
            lock.withLock { storage[key(service, account)] = data }
        }

        func deleteData(service: String, account: String) throws {
            lock.withLock { _ = storage.removeValue(forKey: key(service, account)) }
        }

        func count() -> Int {
            lock.withLock { storage.count }
        }
    }

    private actor TracingTokenStore: SecureTokenStore {
        private var stored: AuthCredentials?
        private let onLoad: @Sendable () -> Void

        init(initial: AuthCredentials? = nil, onLoad: @escaping @Sendable () -> Void) {
            self.stored = initial
            self.onLoad = onLoad
        }

        func load() async throws -> AuthCredentials? {
            onLoad()
            return stored
        }

        func save(_ credentials: AuthCredentials) async throws {
            stored = credentials
        }

        func clear() async throws {
            stored = nil
        }
    }

    @MainActor
    private final class MockHotKeyBackend: HotKeyBackend {
        var installHandlerCalls = 0
        var shouldFailInstallHandler = false
        var failRegisterSlots: Set<GlobalHotKeySlot> = []
        var failNextRegisterCount = 0
        var registered: [GlobalHotKeySlot: GlobalHotKeyDescriptor] = [:]
        var unregisterAllCalls = 0
        var triggerCallback: (@MainActor (GlobalHotKeySlot) -> Void)?

        func installHandler(_ onTrigger: @escaping @MainActor (GlobalHotKeySlot) -> Void) throws {
            installHandlerCalls += 1
            if shouldFailInstallHandler {
                throw GlobalHotKeyError.eventHandlerInstallFailed(status: OSStatus(paramErr))
            }
            triggerCallback = onTrigger
        }

        func register(slot: GlobalHotKeySlot, descriptor: GlobalHotKeyDescriptor) throws {
            if failNextRegisterCount > 0 {
                failNextRegisterCount -= 1
                throw GlobalHotKeyError.carbonRegistrationFailed(status: OSStatus(eventHotKeyExistsErr))
            }
            if failRegisterSlots.contains(slot) {
                throw GlobalHotKeyError.carbonRegistrationFailed(status: OSStatus(eventHotKeyExistsErr))
            }
            registered[slot] = descriptor
        }

        func unregister(slot: GlobalHotKeySlot) {
            registered.removeValue(forKey: slot)
        }

        func unregisterAll() {
            unregisterAllCalls += 1
            registered.removeAll()
        }

        func teardown() {
            registered.removeAll()
            triggerCallback = nil
        }
    }

    private final class MockHTTPTransport: HTTPTransport, @unchecked Sendable {
        private let handler: @Sendable (HTTPRequest) throws -> HTTPResponse
        init(handler: @escaping @Sendable (HTTPRequest) throws -> HTTPResponse) {
            self.handler = handler
        }
        func send(_ request: HTTPRequest) async throws -> HTTPResponse { try handler(request) }
        func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
            HTTPResponse(statusCode: 200, body: Data())
        }
        func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
            HTTPStreamResponse(statusCode: 200, headers: [:], chunks: AsyncThrowingStream { $0.finish() })
        }
    }

    private final class UpdaterMockURLProtocol: URLProtocol, @unchecked Sendable {
        nonisolated(unsafe) static var handler: ((URLRequest) throws -> (HTTPURLResponse, Data))?

        override class func canInit(with request: URLRequest) -> Bool { true }
        override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

        override func startLoading() {
            guard let handler = Self.handler else {
                client?.urlProtocol(self, didFailWithError: URLError(.badServerResponse))
                return
            }
            do {
                let (resp, data) = try handler(request)
                client?.urlProtocol(self, didReceive: resp, cacheStoragePolicy: .notAllowed)
                client?.urlProtocol(self, didLoad: data)
                client?.urlProtocolDidFinishLoading(self)
            } catch {
                client?.urlProtocol(self, didFailWithError: error)
            }
        }

        override func stopLoading() {}
    }

    private final class MockPermissionProbe: SystemPermissionProbing {
        func isAccessibilityTrusted() -> Bool { false }
        func isScreenRecordingGranted() -> Bool { false }
        func openSystemSettingsPrivacyPane(_ pane: SystemPrivacyPane) {}
    }

    // MARK: - 1. Wiring: Legacy Migration Strictly Before KeychainTokenStore.load() & Anti-Escalation

    @MainActor
    func testStartupMigrationRunsStrictlyBeforeKeychainLoadAndBridgesStores() async {
        let suite = "com.eloxt.fairy.tests.wiring.mig.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        let events = LockedBox<[String]>([])

        let tracingStore = TracingTokenStore {
            events.withLock { $0.append("keychain.load") }
        }

        let session = AppSessionController(
            tokenStore: tracingStore,
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self)),
            isDebugBuild: true,
            enableNetworkMonitor: false,
            startupMigrationRunner: {
                events.withLock { $0.append("legacy.migrate") }
                // Simulate migrated legacy values persisted by LegacyMyGoMigrator.
                defaults.set(FairyLanguagePreference.zhCN.rawValue, forKey: LegacyMyGoMigrator.languageDefaultsKey)
                defaults.set(FairyAppearancePreference.dark.rawValue, forKey: LegacyMyGoMigrator.appearanceDefaultsKey)
                defaults.set("", forKey: LegacyMyGoMigrator.quickChatShortcutDefaultsKey)
                defaults.set("Command+Shift+G", forKey: LegacyMyGoMigrator.toggleMainShortcutDefaultsKey)

                let partialLegacy = LegacyLocalToolsConfig(
                    permissionMode: .tiered,
                    confirmHighRiskShell: true,
                    allowScreenCapture: true,
                    allowClipboardRead: true,
                    allowClipboardWrite: false,
                    authorizedDirs: ["/tmp/demo"],
                    allowFileWrite: true,
                    allowOpenResource: true,
                    allowShellExec: false,
                    quickChatContextEnabled: true,
                    actionsUnifiedV220: false
                )
                let encoded = try! JSONEncoder().encode(partialLegacy)
                defaults.set(encoded, forKey: LegacyMyGoMigrator.localToolsDefaultsKey(forUserID: "u-legacy-1"))

                return LegacyMigrationReport(status: .migrated, migratedMetaKeys: ["ui_language", "appearance"])
            }
        )

        await session.restoreSessionIfPossible()

        let recorded = events.current
        XCTAssertEqual(recorded.prefix(2), ["legacy.migrate", "keychain.load"])
        XCTAssertTrue(session.hasCompletedStartupMigration)
        XCTAssertEqual(session.languageCoordinator.preference, .zhCN)
        XCTAssertEqual(session.appearancePreference, .dark)

        // Verify ShortcutCoordinator bridges migrated "" (cleared) and "Command+Shift+G"
        let shortcuts = ShortcutCoordinator(defaults: defaults)
        XCTAssertNil(shortcuts.quickChatShortcut, "Migrated empty quickchat_shortcut must stay explicitly cleared")
        XCTAssertEqual(shortcuts.toggleMainWindowShortcut?.displayString, "⇧⌘G")

        // Verify LocalPermissionsStore bridges migrated LegacyLocalToolsConfig without silent shell escalation
        let permissions = LocalPermissionsStore(
            userID: "u-legacy-1",
            defaults: defaults,
            probe: MockPermissionProbe()
        )
        XCTAssertFalse(permissions.config.allowShellExec)
        XCTAssertFalse(permissions.config.actionsUnifiedV220)
        XCTAssertFalse(permissions.config.actionsUnifiedEnabled)
        XCTAssertTrue(permissions.config.hasLegacyPartialActions)
        XCTAssertTrue(permissions.config.allowScreenCapture)
        XCTAssertTrue(permissions.config.allowClipboard)
    }

    // MARK: - 2. Wiring: KeychainTokenStore.clear() Scrubs Primary + All Legacy MyGo Services

    func testKeychainClearScrubsAllLegacyMyGoServices() async throws {
        let backend = InMemoryKeychainBackend()
        let account = KeychainTokenStore.accountKey(forServerURL: "https://fairy.eloxt.cn")

        // Seed legacy refresh tokens across all historical MyGo Keychain services
        for svc in LegacyMyGoMigrator.defaultLegacyKeychainServices {
            try backend.writeData(Data("old-refresh".utf8), service: svc, account: KeychainTokenStore.legacyMyGoRefreshAccount)
            try backend.writeData(Data("old-refresh-v1".utf8), service: svc, account: KeychainTokenStore.legacyRefreshAccount)
        }

        let store = KeychainTokenStore(
            service: KeychainTokenStore.primaryService,
            legacyFallbackService: KeychainTokenStore.legacyService,
            account: account,
            backend: backend
        )
        let creds = AuthCredentials(
            accessToken: "acc",
            accessExpiresAt: Date().addingTimeInterval(3600),
            refreshToken: "ref",
            refreshExpiresAt: Date().addingTimeInterval(86400),
            deviceID: "dev-1",
            userID: "u-1"
        )
        try await store.save(creds)
        try await store.clear()

        // Primary and all legacy refresh keys must be scrubbed; tombstone remains intact
        let reloaded = try await store.load()
        XCTAssertNil(reloaded)
        for svc in LegacyMyGoMigrator.defaultLegacyKeychainServices {
            XCTAssertNil(try backend.readData(service: svc, account: KeychainTokenStore.legacyMyGoRefreshAccount))
            XCTAssertNil(try backend.readData(service: svc, account: KeychainTokenStore.legacyRefreshAccount))
        }
        XCTAssertNotNil(try backend.readData(service: KeychainTokenStore.primaryService, account: store.legacyTombstoneAccount))
    }

    // MARK: - 3. Wiring: GlobalHotKeyManager <-> ShortcutCoordinator <-> AppDelegate <-> StatusBar

    @MainActor
    func testGlobalHotKeyWiringSuspendResumeConflictAndClearedStatusBarSuffix() {
        let suite = "com.eloxt.fairy.tests.wiring.hk.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        let l10n = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        l10n.setPreference(.en)
        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: l10n,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        let shortcuts = ShortcutCoordinator(defaults: defaults)
        let backend = MockHotKeyBackend()
        let hkManager = GlobalHotKeyManager(backend: backend)

        let delegate = AppDelegate(
            session: session,
            shortcutCoordinator: shortcuts,
            hotKeyManager: hkManager,
            defaults: defaults,
            installSystemStatusItem: false
        )
        delegate.wireGlobalHotKeys()

        XCTAssertEqual(backend.registered.count, 2)
        XCTAssertNotNil(backend.registered[.quickChat])
        XCTAssertNotNil(backend.registered[.toggleMainWindow])

        // Begin recording suspends all hotkeys; end recording resumes them
        shortcuts.beginRecording(slot: .quickChat)
        XCTAssertTrue(hkManager.isSuspended())
        XCTAssertEqual(backend.registered.count, 0)

        shortcuts.endRecording()
        XCTAssertFalse(hkManager.isSuspended())
        XCTAssertEqual(backend.registered.count, 2)

        // Setting slot 1 to conflict with slot 2 surfaces inline conflict error key
        shortcuts.setShortcut(.defaultToggleMainWindow, for: .quickChat)
        XCTAssertEqual(shortcuts.slotErrorKeys[.quickChat], "settings.shortcuts.error.conflict")

        // Clearing slot 1 unregisters it and omits shortcut suffix from StatusBar menu
        shortcuts.clearShortcut(for: .quickChat)
        XCTAssertNil(backend.registered[.quickChat])
        XCTAssertNil(shortcuts.slotErrorKeys[.quickChat])

        let snapshot = StatusBarMenuSnapshot.make(
            l10n: l10n,
            unreadCount: 0,
            quickChatShortcut: shortcuts.quickChatShortcut,
            hasUpdateAvailable: false
        )
        XCTAssertEqual(snapshot.quickChatTitle, l10n.localized("statusbar.quick_chat"))
    }

    // MARK: - 4. Wiring: UpdateCoordinator State Flow, Sidebar Red Dot, StatusBar & Read-Only DMG Fallback

    @MainActor
    func testUpdateCoordinatorAvailableReadOnlyDMGAndStartupCleanup() async throws {
        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-updater-wiring-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: tempRoot, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let fakeAppURL = tempRoot.appendingPathComponent("Fairy.app", isDirectory: true)
        try FileManager.default.createDirectory(at: fakeAppURL, withIntermediateDirectories: true)

        // Create stale >24h staging directory to verify cleanup
        let staleDir = tempRoot.appendingPathComponent(".Fairy.update-stale", isDirectory: true)
        try FileManager.default.createDirectory(at: staleDir, withIntermediateDirectories: true)
        let oldDate = Date().addingTimeInterval(-(26 * 3600))
        try FileManager.default.setAttributes([.modificationDate: oldDate], ofItemAtPath: staleDir.path)

        // Sign a valid Plan A+ latest.json + DMG payload with Ed25519
        let privateKey = Curve25519.Signing.PrivateKey()
        let pubKeyHex = privateKey.publicKey.rawRepresentation.map { String(format: "%02x", $0) }.joined()
        let dmgData = Data("FAKE-DMG-CONTENT-4.1.0".utf8)
        let dmgSHA = SHA256.hash(data: dmgData).map { String(format: "%02x", $0) }.joined()

        let target = UpdaterConfiguration.currentPlatformTarget
        let dmgMessage = Ed25519Domain.installerPayload(
            target: target,
            version: "4.1.0",
            sha256Hex: dmgSHA
        )
        let dmgSig = try privateKey.signature(for: dmgMessage).base64EncodedString()

        let base = "https://updates.fairy.test/releases"
        let targetManifestJSON = try JSONEncoder().encode(
            TargetUpdateManifest(
                version: "4.1.0",
                notes: "Release 4.1.0",
                url: "\(base)/stable/Fairy-4.1.0-\(target).tar.gz",
                size: 1024,
                signature: "legacy",
                signature2: "unused-in-readonly"
            )
        )
        let latestManifestJSON = try JSONEncoder().encode(
            LatestManifest(
                schemaVersion: 1,
                channel: "stable",
                version: "4.1.0",
                releaseNotes: ["Native QuickChat panel", "Updater improvements"],
                platforms: [
                    target: LatestPlatformEntry(
                        mygoManifestURL: "\(base)/stable/update-\(target).json",
                        installerURL: "\(base)/stable/Fairy-4.1.0.dmg",
                        installerSize: Int64(dmgData.count),
                        installerSHA256: dmgSHA,
                        installerSig: dmgSig
                    ),
                ]
            )
        )
        let latestSigMsg = Ed25519Domain.latestManifestPayload(latestManifestJSON)
        let latestSig = try privateKey.signature(for: latestSigMsg).base64EncodedString()

        UpdaterMockURLProtocol.handler = { req in
            let url = req.url!
            let resp = HTTPURLResponse(url: url, statusCode: 200, httpVersion: nil, headerFields: nil)!
            if url.path.hasSuffix("/latest.json") { return (resp, latestManifestJSON) }
            if url.path.hasSuffix("/latest.json.sig") { return (resp, Data(latestSig.utf8)) }
            if url.path.hasSuffix("/update-\(target).json") { return (resp, targetManifestJSON) }
            if url.path.hasSuffix(".dmg") { return (resp, dmgData) }
            return (HTTPURLResponse(url: url, statusCode: 404, httpVersion: nil, headerFields: nil)!, Data())
        }
        defer { UpdaterMockURLProtocol.handler = nil }

        let sessionCfg = URLSessionConfiguration.ephemeral
        sessionCfg.protocolClasses = [UpdaterMockURLProtocol.self]

        let openedDMGURL = LockedBox<URL?>(nil)
        let readOnlyProbe = InstallationEnvironmentProbe(
            volumeReadOnlyChecker: { _ in true },
            parentWritableChecker: { _ in false }
        )
        let installer = AppBundleInstaller(
            environmentProbe: readOnlyProbe,
            manualInstallerOpener: { url in
                openedDMGURL.withLock { $0 = url }
                return true
            }
        )
        let updater = PlanAUpdater(
            configuration: UpdaterConfiguration(
                feedBaseURL: base,
                channel: "stable",
                ed25519PublicKey: pubKeyHex,
                currentVersion: "4.0.0",
                platformTarget: target
            ),
            installer: installer,
            appBundleURL: fakeAppURL,
            manualDownloadDirectoryURL: tempRoot.appendingPathComponent("Downloads", isDirectory: true),
            urlSessionConfiguration: sessionCfg
        )
        let coordinator = UpdateCoordinator(updater: updater, currentVersion: "4.0.0", currentBuild: "1")

        // Wire to WorkspaceStore + StatusBar
        let suite = "com.eloxt.fairy.tests.wiring.upd.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        let l10n = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        l10n.setPreference(.en)
        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: l10n,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        let workspace = WorkspaceStore(session: session, defaults: defaults)
        coordinator.onUpdateAvailabilityChanged = { available in
            workspace.setHasAppUpdateAvailable(available)
        }

        // Check for updates -> discovers 4.1.0, turns on sidebar red dot & StatusBar indicator
        let stateAfterCheck = await coordinator.checkForUpdates()
        guard case .available(let release) = stateAfterCheck else {
            return XCTFail("Expected .available, got \(stateAfterCheck)")
        }
        XCTAssertEqual(release.version, "4.1.0")
        XCTAssertTrue(coordinator.hasUpdateAvailable)
        XCTAssertTrue(workspace.hasAppUpdateAvailable)

        let sbSnap = StatusBarMenuSnapshot.make(
            l10n: l10n,
            unreadCount: 0,
            quickChatShortcut: .defaultQuickChat,
            hasUpdateAvailable: workspace.hasAppUpdateAvailable
        )
        XCTAssertEqual(sbSnap.checkUpdatesTitle, l10n.localized("statusbar.update_available"))

        // Read-only volume download falls back to verified DMG installer
        let stateAfterDownload = await coordinator.downloadAvailableUpdate()
        guard case .requiresManualInstaller(let dmgInfo) = stateAfterDownload else {
            return XCTFail("Expected .requiresManualInstaller, got \(stateAfterDownload)")
        }
        XCTAssertTrue(coordinator.openManualDMG(dmgInfo))
        XCTAssertEqual(openedDMGURL.current, dmgInfo.dmgURL)

        // Non-blocking startup cleanup removes stale >24h staging dir
        coordinator.scheduleNonBlockingStartupCleanup()
        for _ in 0..<40 where FileManager.default.fileExists(atPath: staleDir.path) {
            try? await Task.sleep(nanoseconds: 25_000_000)
        }
        XCTAssertFalse(FileManager.default.fileExists(atPath: staleDir.path))
    }

    // MARK: - 5. [M1-W3 R2 P2-1] MemoryInspectorView: loadMemories() Bool Return Prevents Stale Conflict Resolution

    @MainActor
    func testP2_1_MemoryConflictReloadFailureDoesNotUseStaleCache() async throws {
        let suite = "com.eloxt.fairy.tests.p2.mem.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        let now = Date()
        let user = UserDTO(
            id: "u-mem-1",
            email: "mem@fairy.test",
            nickname: "Mem Tester",
            role: .user,
            status: .active,
            tokenVersion: 1,
            createdAt: now,
            updatedAt: now
        )
        let loginData = try FairyJSON.encoder.encode(
            APIResponse(
                data: AuthResponse(
                    accessToken: "acc-mem",
                    accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-mem",
                    refreshExpiresAt: now.addingTimeInterval(86400),
                    user: user
                ),
                error: nil
            )
        )
        let memJSON = """
        {"id":"mem-1","user_id":"u-mem-1","scope":"global","content":"Initial cached memory","tier":"hot","status":"active","source":"user_manual","content_hash":"h1","token_estimate":6,"version":1,"is_pinned":false,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}
        """
        let listSuccessBody = Data("""
        {"data":{"scope":"global","memories":[\(memJSON)],"budget":{"used_tokens":6,"max_tokens":4000,"soft_max_tokens":3600,"used_count":1,"max_count":200,"soft_max_count":180,"usage_ratio":0.005,"warning":false,"in_soft_buffer":false,"auto_extract_paused":false}}}
        """.utf8)
        let conflict409Body = Data("""
        {"error":{"code":"ERR_CONFLICT","message":"Version mismatch"}}
        """.utf8)

        let failListMemories = LockedBox(false)

        let transport = MockHTTPTransport { req in
            if req.url.path == "/v1/auth/login" {
                return HTTPResponse(statusCode: 200, body: loginData)
            }
            if req.url.path == "/v1/memories", req.method == "GET" {
                if failListMemories.current {
                    return HTTPResponse(statusCode: 500, body: Data("{\"error\":{\"code\":\"ERR_INTERNAL\",\"message\":\"boom\"}}".utf8))
                }
                return HTTPResponse(statusCode: 200, body: listSuccessBody)
            }
            if req.url.path == "/v1/memories/mem-1", req.method == "PATCH" {
                return HTTPResponse(statusCode: 409, body: conflict409Body)
            }
            return HTTPResponse(statusCode: 200, body: Data("{\"data\":{}}".utf8))
        }

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self)),
            transport: transport,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        try await session.login(email: "mem@fairy.test", password: "password123")

        let vm = MemoryListViewModel(session: session, scope: .global, botID: nil)
        let initialLoaded = await vm.loadMemories()
        XCTAssertTrue(initialLoaded)
        XCTAssertEqual(vm.memories.count, 1)

        vm.beginEditing(vm.memories[0])
        vm.draftContent = "My new edited text"
        let saved = await vm.saveEdit()
        XCTAssertFalse(saved)
        XCTAssertNotNil(vm.activeConflict)
        XCTAssertNil(vm.activeConflict?.latest)

        // Now force GET /v1/memories to fail -> conflict resolution must NOT clear conflict or touch draft using stale cache
        failListMemories.withLock { $0 = true }

        await vm.rebaseDraftOnConflictLatest()
        XCTAssertNotNil(vm.activeConflict, "Failed reload must keep conflict active instead of rebasing on stale cache")
        XCTAssertEqual(vm.draftContent, "My new edited text")

        await vm.adoptConflictServerVersion()
        XCTAssertNotNil(vm.activeConflict, "Failed reload must keep conflict active instead of adopting stale cache")
        XCTAssertEqual(vm.draftContent, "My new edited text")

        let overwritten = await vm.overwriteConflictWithDraft()
        XCTAssertFalse(overwritten)
        XCTAssertNotNil(vm.activeConflict)
    }

    // MARK: - 6. [M1-W3 R2 P2-2] AppSessionController Logout Purges Connector Icons Via Background Actor

    @MainActor
    func testP2_2_LogoutPurgesConnectorIconCacheViaActor() async throws {
        let suite = "com.eloxt.fairy.tests.p2.icons.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        let iconDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-p2-icons-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: iconDir) }

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self)),
            connectorIconsCacheDirectory: iconDir,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )

        let pngBytes = Data([0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00, 0x00, 0x0D])
        await session.connectorIconCache.store(data: pngBytes, etag: "\"v1\"", for: "/icons/demo.png")
        let imgURL = session.connectorIconCache.imageFileURL(for: "/icons/demo.png")
        XCTAssertTrue(FileManager.default.fileExists(atPath: imgURL.path))

        await session.logout(allDevices: false)
        XCTAssertFalse(FileManager.default.fileExists(atPath: imgURL.path))
    }

    // MARK: - 7. [M3-W3 R2 P2-1] AppBundleInstaller PAX Overflow, PAX 'g' headerSize & Trailing Zero Drain / Cap

    func testP2_3_TarAuditPAXOverflowGlobalSizeAndTrailingZeroDrainAndCap() throws {
        // (a) parsePAXRecords rejects Int.max length cleanly without integer overflow crash
        let hugePAX = Data("\(Int.max) path=Fairy.app/foo\n".utf8)
        XCTAssertThrowsError(try AppBundleInstaller.parsePAXRecords(hugePAX))

        // Helper to construct a valid 512-byte ustar tar header
        func makeTarHeader(name: String, typeflag: UInt8, size: UInt64) -> [UInt8] {
            var header = [UInt8](repeating: 0, count: 512)
            for (i, b) in Array(name.utf8.prefix(100)).enumerated() { header[i] = b }
            for (i, b) in Array("0000755\0".utf8).enumerated() { header[100 + i] = b }
            for (i, b) in Array("0000000\0".utf8).enumerated() { header[108 + i] = b }
            for (i, b) in Array("0000000\0".utf8).enumerated() { header[116 + i] = b }
            let sizeOctal = String(format: "%011llo\0", size)
            for (i, b) in Array(sizeOctal.utf8).enumerated() { header[124 + i] = b }
            for (i, b) in Array("00000000000\0".utf8).enumerated() { header[136 + i] = b }
            for i in 148..<156 { header[i] = 32 }
            header[156] = typeflag
            for (i, b) in Array("ustar\0".utf8).enumerated() { header[257 + i] = b }
            header[263] = 48; header[264] = 48
            let checksum = header.reduce(UInt64(0)) { $0 + UInt64($1) }
            let cksumStr = String(format: "%06llo\0 ", checksum)
            for (i, b) in Array(cksumStr.utf8).enumerated() { header[148 + i] = b }
            return header
        }

        func padTo512(_ data: Data) -> Data {
            var out = data
            let rem = out.count % 512
            if rem != 0 {
                out.append(Data(repeating: 0, count: 512 - rem))
            }
            return out
        }

        // (b) Global PAX 'g' with size=4 followed by per-file PAX 'x' with its own headerSize
        //     must read the 'x' payload using headerSize (NOT the global effectiveSize=4!)
        var tarBytes = Data()
        let gPayload = Data("10 size=4\n".utf8)
        tarBytes.append(contentsOf: makeTarHeader(name: "pax_global_header", typeflag: 103, size: UInt64(gPayload.count)))
        tarBytes.append(padTo512(gPayload))

        let xRecord = "path=Fairy.app/Contents/Info.plist\n"
        let xLen = "\(xRecord.utf8.count + 3) \(xRecord)" // e.g. "38 path=Fairy.app/Contents/Info.plist\n"
        let xPayload = Data(xLen.utf8)
        XCTAssertGreaterThan(xPayload.count, 4)
        tarBytes.append(contentsOf: makeTarHeader(name: "PaxHeader/Info.plist", typeflag: 120, size: UInt64(xPayload.count)))
        tarBytes.append(padTo512(xPayload))

        // Regular file entry inheriting global size=4
        tarBytes.append(contentsOf: makeTarHeader(name: "placeholder", typeflag: 48, size: 0))
        tarBytes.append(padTo512(Data("TEST".utf8)))

        // (c) Large blocking-factor trailing zero padding (16 zero blocks = 8192 bytes)
        tarBytes.append(Data(repeating: 0, count: 512 * 16))

        let tempTar = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-p2-pax-\(UUID().uuidString).tar")
        try tarBytes.write(to: tempTar)
        defer { try? FileManager.default.removeItem(at: tempTar) }

        let fh = try FileHandle(forReadingFrom: tempTar)
        defer { try? fh.close() }
        try AppBundleInstaller.auditBinaryTarStream(from: fh)

        // Verify stream was drained all the way to EOF (zero unread trailing zero blocks left)
        let remaining = try fh.readToEnd() ?? Data()
        XCTAssertTrue(remaining.isEmpty, "auditBinaryTarStream must drain trailing zero padding to EOF")

        // (d) Verify cumulative decompressed byte cap rejects oversized stream
        let fh2 = try FileHandle(forReadingFrom: tempTar)
        defer { try? fh2.close() }
        XCTAssertThrowsError(
            try AppBundleInstaller.auditBinaryTarStream(from: fh2, maxDecompressedBytes: 1024)
        )
    }

    // MARK: - 8. [M2-W2 R3 P2-1] LegacyMyGoMigrator Rejects Named Pipe (FIFO) Without Blocking

    func testP2_4_LegacyMigratorRejectsFIFOWithoutBlocking() throws {
        let tempDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-p2-fifo-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: tempDir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let fifoURL = tempDir.appendingPathComponent("fairy_cache.db")
        XCTAssertEqual(Darwin.mkfifo(fifoURL.path, 0o600), 0)

        let suite = "com.eloxt.fairy.tests.p2.fifo.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        let migrator = LegacyMyGoMigrator(
            defaults: defaults,
            candidateDatabasePaths: [fifoURL],
            keychainBackend: InMemoryKeychainBackend()
        )

        let start = Date()
        let report = migrator.migrateIfNeeded()
        let elapsed = Date().timeIntervalSince(start)

        XCTAssertEqual(report.status, .degradedOnCorruptDatabase)
        XCTAssertLessThan(elapsed, 1.0, "O_NONBLOCK must reject FIFO immediately without blocking")
    }

    // MARK: - 9. [M2-W2 R3 P2-2] SpawnedProcessGroup Guards Non-Positive PID

    func testP2_5_SpawnedProcessGroupGuardsNonPositivePID() {
        for invalidPID: pid_t in [0, -1, -42] {
            let group = SpawnedProcessGroup(pid: invalidPID)
            XCTAssertFalse(group.pollReapLeader())
            XCTAssertFalse(group.isLeaderReaped)
            // Must return immediately without blocking or reaping unrelated child processes.
            group.waitReapLeader()
            XCTAssertFalse(group.isLeaderReaped)
        }
    }

    // MARK: - 10. [M2-W1 R2 P2-1] GlobalHotKeyManager Double-Failure Rollback & resumeAll Handler Retry

    @MainActor
    func testP2_6_GlobalHotKeyDoubleFailureAndResumeHandlerRetry() throws {
        let backend = MockHotKeyBackend()
        let manager = GlobalHotKeyManager(backend: backend)

        try manager.updateShortcut("Option+Space", for: .quickChat)
        XCTAssertNotNil(manager.shortcut(for: .quickChat))

        // Double failure: both new shortcut registration AND rollback re-registration fail -> slot removed from memory map
        backend.failNextRegisterCount = 2
        XCTAssertThrowsError(try manager.updateShortcut("Command+Shift+K", for: .quickChat))
        XCTAssertNil(
            manager.shortcut(for: .quickChat),
            "Memory binding must be cleared when both new registration and rollback fail"
        )

        // resumeAll() handler install failure must keep suspended == true so subsequent resumeAll() retries
        let backend2 = MockHotKeyBackend()
        let manager2 = GlobalHotKeyManager(backend: backend2)
        manager2.suspendAll()
        try manager2.updateShortcut("Option+Space", for: .quickChat)
        XCTAssertTrue(manager2.isSuspended())

        backend2.shouldFailInstallHandler = true
        XCTAssertThrowsError(try manager2.resumeAll())
        XCTAssertTrue(manager2.isSuspended(), "Failed ensureHandlerInstalled must keep suspended == true")

        // Subsequent retry once handler install succeeds must restore the shortcut cleanly
        backend2.shouldFailInstallHandler = false
        try manager2.resumeAll()
        XCTAssertFalse(manager2.isSuspended())
        XCTAssertNotNil(backend2.registered[.quickChat])
    }

    // MARK: - 11. [R2 P1-4] HotKey Registration Failure Rolls Back ShortcutCoordinator, UserDefaults & StatusBar

    @MainActor
    func testR2_P1_4_HotKeyFailureRollsBackShortcutCoordinatorUserDefaultsAndStatusBarPreservingError() {
        let suite = "com.eloxt.fairy.tests.r2.hkrollback.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        let l10n = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        l10n.setPreference(.en)
        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: l10n,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        let shortcuts = ShortcutCoordinator(defaults: defaults)
        let backend = MockHotKeyBackend()
        let hkManager = GlobalHotKeyManager(backend: backend)
        let delegate = AppDelegate(
            session: session,
            shortcutCoordinator: shortcuts,
            hotKeyManager: hkManager,
            defaults: defaults,
            installSystemStatusItem: false
        )
        delegate.wireGlobalHotKeys()

        let originalQuickChat = ShortcutCombo.defaultQuickChat
        XCTAssertEqual(shortcuts.quickChatShortcut, originalQuickChat)

        // (a) Conflict with slot 2 -> rolls back memory, UserDefaults, and StatusBar suffix to original, keeps error
        shortcuts.setShortcut(.defaultToggleMainWindow, for: .quickChat)
        XCTAssertEqual(shortcuts.slotErrorKeys[.quickChat], "settings.shortcuts.error.conflict")
        XCTAssertEqual(shortcuts.quickChatShortcut, originalQuickChat)
        XCTAssertEqual(ShortcutCoordinator(defaults: defaults).quickChatShortcut, originalQuickChat)
        let snapAfterConflict = StatusBarMenuSnapshot.make(
            l10n: l10n,
            unreadCount: 0,
            quickChatShortcut: shortcuts.quickChatShortcut,
            hasUpdateAvailable: false
        )
        XCTAssertTrue(snapAfterConflict.quickChatTitle.contains(originalQuickChat.displayString))

        // (b) Carbon registration failure with successful rollback -> rolls back memory & UserDefaults to original, keeps error
        backend.failNextRegisterCount = 1
        let attempted = ShortcutCombo(keyCode: UInt16(kVK_ANSI_K), modifiers: [.command, .option])
        shortcuts.setShortcut(attempted, for: .quickChat)
        XCTAssertEqual(shortcuts.slotErrorKeys[.quickChat], "settings.shortcuts.error.registration_failed")
        XCTAssertEqual(shortcuts.quickChatShortcut, originalQuickChat)
        XCTAssertEqual(ShortcutCoordinator(defaults: defaults).quickChatShortcut, originalQuickChat)

        // (c) Double failure (new register fails AND rollback re-register fails) -> rolls back to nil cleanly, keeps error
        backend.failNextRegisterCount = 2
        shortcuts.setShortcut(attempted, for: .quickChat)
        XCTAssertEqual(shortcuts.slotErrorKeys[.quickChat], "settings.shortcuts.error.registration_failed")
        XCTAssertNil(shortcuts.quickChatShortcut)
        XCTAssertNil(ShortcutCoordinator(defaults: defaults).quickChatShortcut)
    }

    // MARK: - 12. [R2 P2-3] TarStreamReader Rejects Non-Zero Trailing Bytes After EOF Marker

    func testR2_P2_3_TarAuditRejectsNonZeroTrailingBytesAfterEOFMarker() throws {
        func makeSimpleHeader(name: String, size: UInt64) -> [UInt8] {
            var header = [UInt8](repeating: 0, count: 512)
            for (i, b) in Array(name.utf8.prefix(100)).enumerated() { header[i] = b }
            for (i, b) in Array("0000755\0".utf8).enumerated() { header[100 + i] = b }
            for (i, b) in Array("0000000\0".utf8).enumerated() { header[108 + i] = b }
            for (i, b) in Array("0000000\0".utf8).enumerated() { header[116 + i] = b }
            let sizeOctal = String(format: "%011llo\0", size)
            for (i, b) in Array(sizeOctal.utf8).enumerated() { header[124 + i] = b }
            for (i, b) in Array("00000000000\0".utf8).enumerated() { header[136 + i] = b }
            for i in 148..<156 { header[i] = 32 }
            header[156] = 48
            for (i, b) in Array("ustar\0".utf8).enumerated() { header[257 + i] = b }
            header[263] = 48; header[264] = 48
            let checksum = header.reduce(UInt64(0)) { $0 + UInt64($1) }
            let cksumStr = String(format: "%06llo\0 ", checksum)
            for (i, b) in Array(cksumStr.utf8).enumerated() { header[148 + i] = b }
            return header
        }

        var tarBytes = Data()
        tarBytes.append(contentsOf: makeSimpleHeader(name: "Fairy.app/Contents/Info.plist", size: 4))
        var payload = Data("OKAY".utf8)
        payload.append(Data(repeating: 0, count: 508))
        tarBytes.append(payload)
        // Standard two 512-byte zero EOF blocks
        tarBytes.append(Data(repeating: 0, count: 1024))
        // Smuggled non-zero byte hidden after EOF marker
        var smuggledBlock = Data(repeating: 0, count: 512)
        smuggledBlock[250] = 0x58
        tarBytes.append(smuggledBlock)

        let tempTar = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-r2-nonzero-eof-\(UUID().uuidString).tar")
        try tarBytes.write(to: tempTar)
        defer { try? FileManager.default.removeItem(at: tempTar) }

        let fh = try FileHandle(forReadingFrom: tempTar)
        defer { try? fh.close() }
        XCTAssertThrowsError(try AppBundleInstaller.auditBinaryTarStream(from: fh)) { error in
            XCTAssertTrue(String(describing: error).contains("non-zero"), "Expected non-zero trailing byte error, got \(error)")
        }
    }

    // MARK: - 13. [R2 P2-4] Check For Updates Menu Preserves Ready/Manual-DMG Updater State

    @MainActor
    func testR2_P2_4_PresentCheckForUpdatesAlertDoesNotResetPreparedManualInstallerState() async throws {
        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-r2-upd-preserve-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: tempRoot, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let fakeAppURL = tempRoot.appendingPathComponent("Fairy.app", isDirectory: true)
        try FileManager.default.createDirectory(at: fakeAppURL, withIntermediateDirectories: true)

        let privateKey = Curve25519.Signing.PrivateKey()
        let pubKeyHex = privateKey.publicKey.rawRepresentation.map { String(format: "%02x", $0) }.joined()
        let dmgData = Data("FAKE-DMG-R2-4.2.0".utf8)
        let dmgSHA = SHA256.hash(data: dmgData).map { String(format: "%02x", $0) }.joined()
        let target = UpdaterConfiguration.currentPlatformTarget
        let dmgSig = try privateKey.signature(
            for: Ed25519Domain.installerPayload(target: target, version: "4.2.0", sha256Hex: dmgSHA)
        ).base64EncodedString()

        let base = "https://updates.fairy.test/releases"
        let targetManifestJSON = try JSONEncoder().encode(
            TargetUpdateManifest(
                version: "4.2.0",
                notes: "Release 4.2.0",
                url: "\(base)/stable/Fairy-4.2.0-\(target).tar.gz",
                size: 1024,
                signature: "legacy",
                signature2: "unused"
            )
        )
        let latestManifestJSON = try JSONEncoder().encode(
            LatestManifest(
                schemaVersion: 1,
                channel: "stable",
                version: "4.2.0",
                releaseNotes: ["R2 polish"],
                platforms: [
                    target: LatestPlatformEntry(
                        mygoManifestURL: "\(base)/stable/update-\(target).json",
                        installerURL: "\(base)/stable/Fairy-4.2.0.dmg",
                        installerSize: Int64(dmgData.count),
                        installerSHA256: dmgSHA,
                        installerSig: dmgSig
                    ),
                ]
            )
        )
        let latestSig = try privateKey.signature(
            for: Ed25519Domain.latestManifestPayload(latestManifestJSON)
        ).base64EncodedString()

        let checkRequestCount = LockedBox(0)
        UpdaterMockURLProtocol.handler = { req in
            let url = req.url!
            let resp = HTTPURLResponse(url: url, statusCode: 200, httpVersion: nil, headerFields: nil)!
            if url.path.hasSuffix("/latest.json") {
                checkRequestCount.withLock { $0 += 1 }
                return (resp, latestManifestJSON)
            }
            if url.path.hasSuffix("/latest.json.sig") { return (resp, Data(latestSig.utf8)) }
            if url.path.hasSuffix("/update-\(target).json") { return (resp, targetManifestJSON) }
            if url.path.hasSuffix(".dmg") { return (resp, dmgData) }
            return (HTTPURLResponse(url: url, statusCode: 404, httpVersion: nil, headerFields: nil)!, Data())
        }
        defer { UpdaterMockURLProtocol.handler = nil }

        let sessionCfg = URLSessionConfiguration.ephemeral
        sessionCfg.protocolClasses = [UpdaterMockURLProtocol.self]

        let installer = AppBundleInstaller(
            environmentProbe: InstallationEnvironmentProbe(
                volumeReadOnlyChecker: { _ in true },
                parentWritableChecker: { _ in false }
            ),
            manualInstallerOpener: { _ in true }
        )
        let updater = PlanAUpdater(
            configuration: UpdaterConfiguration(
                feedBaseURL: base,
                channel: "stable",
                ed25519PublicKey: pubKeyHex,
                currentVersion: "4.0.0",
                platformTarget: target
            ),
            installer: installer,
            appBundleURL: fakeAppURL,
            manualDownloadDirectoryURL: tempRoot.appendingPathComponent("Downloads", isDirectory: true),
            urlSessionConfiguration: sessionCfg
        )
        let coordinator = UpdateCoordinator(updater: updater, currentVersion: "4.0.0", currentBuild: "1")

        _ = await coordinator.checkForUpdates()
        let downloadedState = await coordinator.downloadAvailableUpdate()
        guard case .requiresManualInstaller = downloadedState else {
            return XCTFail("Expected .requiresManualInstaller, got \(downloadedState)")
        }
        let countBeforeMenuClick = checkRequestCount.current

        let suite = "com.eloxt.fairy.tests.r2.winreg.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self)),
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        let registry = WindowRegistry(
            session: session,
            shortcutCoordinator: ShortcutCoordinator(defaults: defaults),
            updateCoordinator: coordinator,
            defaults: defaults
        )
        defer { registry.tearDownForLogout() }

        registry.presentCheckForUpdatesAlert()
        try await Task.sleep(nanoseconds: 50_000_000)

        XCTAssertEqual(checkRequestCount.current, countBeforeMenuClick, "Check for Updates menu must not re-check and reset prepared installer")
        guard case .requiresManualInstaller = coordinator.state else {
            return XCTFail("Updater state must remain .requiresManualInstaller, got \(coordinator.state)")
        }
    }
}
