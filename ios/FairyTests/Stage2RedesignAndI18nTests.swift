import FairyCore
import Foundation
import SwiftUI
import UIKit
import XCTest
@testable import Fairy

private struct Stage2JSONEnvelopeBox<Inner: Encodable>: Encodable {
    let ok = true
    let data: Inner
}

@MainActor
final class Stage2RedesignAndI18nTests: XCTestCase {
    // MARK: - Helpers

    private final class MockHTTPTransport: HTTPTransport, @unchecked Sendable {
        let handler: @Sendable (HTTPRequest) async throws -> HTTPResponse

        init(handler: @escaping @Sendable (HTTPRequest) async throws -> HTTPResponse) {
            self.handler = handler
        }

        func send(_ request: HTTPRequest) async throws -> HTTPResponse {
            try await handler(request)
        }

        func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
            try await handler(request)
        }

        func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
            throw FairyAPIError.transportError("stream not used in mock")
        }
    }

    private final class Stage2TokenStore: SecureTokenStore, @unchecked Sendable {
        private let lock = NSLock()
        private var stored: AuthCredentials?

        init(initial: AuthCredentials? = nil) {
            self.stored = initial
        }

        func load() throws -> AuthCredentials? {
            lock.withLock { stored }
        }

        func save(_ credentials: AuthCredentials) throws {
            lock.withLock { stored = credentials }
        }

        func clear() throws {
            lock.withLock { stored = nil }
        }
    }

    private func makeIsolatedDefaults() -> UserDefaults {
        let suite = "com.fairy.tests.stage2.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defaults.removePersistentDomain(forName: suite)
        return defaults
    }

    private func makeTempDir() throws -> URL {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("FairyStage2Tests-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        return dir
    }

    private func jsonEnvelope<T: Encodable>(_ payload: T) throws -> Data {
        try FairyJSON.encoder.encode(Stage2JSONEnvelopeBox(data: payload))
    }

    private func makeValidCredentials(userID: String) -> AuthCredentials {
        AuthCredentials(
            accessToken: "tok-\(userID)",
            accessExpiresAt: Date().addingTimeInterval(3600),
            refreshToken: "ref-\(userID)",
            refreshExpiresAt: Date().addingTimeInterval(86400),
            deviceID: "dev-stage2",
            userID: userID
        )
    }

    private func makeBot(
        id: String,
        userID: String = "u-bots",
        name: String,
        isDefault: Bool = false,
        updatedAt: Date = Date()
    ) -> BotDTO {
        BotDTO(
            id: id,
            userID: userID,
            name: name,
            avatarIcon: "clover",
            avatarColor: "graphite",
            sectionID: nil,
            sortOrder: 0,
            pinnedOrder: 0,
            isPinned: false,
            isDefault: isDefault,
            lastMessageAt: updatedAt,
            lastMessagePreview: "",
            unreadCount: 0,
            createdAt: updatedAt,
            updatedAt: updatedAt
        )
    }

    private func makeTinyPNGData() -> Data {
        let renderer = UIGraphicsImageRenderer(size: CGSize(width: 8, height: 8))
        let img = renderer.image { ctx in
            UIColor.systemBlue.setFill()
            ctx.fill(CGRect(x: 0, y: 0, width: 8, height: 8))
        }
        return img.pngData()!
    }

    private var emptyConnectionsData: Data {
        Data(
            """
            {
              "ok": true,
              "data": {
                "oauth_connectors": [],
                "shared_mcp_servers": [],
                "personal_mcp_servers": [],
                "personal_policy": {
                  "allow_personal_mcp": true,
                  "max_per_user": 5
                }
              }
            }
            """.utf8
        )
    }

    // MARK: - 1. 3-State Root Routing & AuthGateView Pending -> Active Transition

    func testThreeStateRootRoutingAndPendingToActiveRefresh() async throws {
        let tempDir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let defaults = makeIsolatedDefaults()
        let pendingUser = UserDTO(id: "u-gate", email: "gate@fairy.test", nickname: "Gate", role: .user, status: .pending)
        let activeUser = UserDTO(id: "u-gate", email: "gate@fairy.test", nickname: "Gate", role: .user, status: .active)
        let defaultBot = makeBot(id: "bot-default", userID: "u-gate", name: "Fairy", isDefault: true)

        final class ApprovalState: @unchecked Sendable {
            private let lock = NSLock()
            private var meCalls = 0
            func nextMeCall() -> Int { lock.withLock { meCalls += 1; return meCalls } }
            var isApproved: Bool { lock.withLock { meCalls >= 2 } }
        }
        let state = ApprovalState()

        let pendingMeData = try jsonEnvelope(
            MeResponse(user: pendingUser, activeModelSupportsVision: true)
        )
        let activeMeData = try jsonEnvelope(
            MeResponse(user: activeUser, activeModelSupportsVision: true)
        )
        let pendingErrorData = Data(
            """
            {
              "ok": false,
              "error": {
                "code": "ERR_ACCOUNT_PENDING",
                "message": "Account is pending approval"
              }
            }
            """.utf8
        )
        let bootstrapData = try jsonEnvelope(
            SyncBootstrapResponse(
                user: activeUser,
                bots: [defaultBot],
                botSections: [],
                changeSeq: 1,
                serverTime: Date()
            )
        )
        let connectionsData = emptyConnectionsData
        let emptyDevices = try jsonEnvelope(ListClientDevicesResponse(devices: []))

        let transport = MockHTTPTransport { req in
            if req.url.path.hasSuffix("/v1/auth/me") {
                let n = state.nextMeCall()
                return HTTPResponse(statusCode: 200, body: n == 1 ? pendingMeData : activeMeData)
            }
            if req.url.path.hasSuffix("/v1/sync/bootstrap") {
                if !state.isApproved {
                    return HTTPResponse(statusCode: 403, body: pendingErrorData)
                }
                return HTTPResponse(statusCode: 200, body: bootstrapData)
            }
            if req.url.path.hasSuffix("/v1/connections") {
                return HTTPResponse(statusCode: 200, body: connectionsData)
            }
            if req.url.path.hasSuffix("/v1/client-tools/devices") {
                return HTTPResponse(statusCode: 200, body: emptyDevices)
            }
            return HTTPResponse(statusCode: 200, body: Data("{\"ok\":true,\"data\":{}}".utf8))
        }

        // Unauthenticated starts at `.auth`
        let session = AppSessionController(
            tokenStore: Stage2TokenStore(initial: makeValidCredentials(userID: "u-gate")),
            defaults: defaults,
            cacheDirectory: tempDir,
            transport: transport,
            bindAppDelegateHooks: false
        )
        XCTAssertEqual(session.rootRoute, FairyRootRoute.auth)

        // Cold restore sees pending user -> `.accountGate(.pending)`
        await session.restoreSessionIfPossible()
        XCTAssertTrue(session.isAuthenticated)
        XCTAssertEqual(session.rootRoute, FairyRootRoute.accountGate(.pending))
        XCTAssertTrue(session.requiresAccountGate)

        // Tap Refresh Status -> server returns `.active` -> transitions cleanly into `.main`
        let newStatus = try await session.refreshAccountStatus()
        XCTAssertEqual(newStatus, UserStatus.active)
        XCTAssertEqual(session.rootRoute, FairyRootRoute.main)
        XCTAssertFalse(session.requiresAccountGate)
        XCTAssertEqual(session.activeBotID, "bot-default")
    }

    // MARK: - 2. resolveActiveBotID Chain, Deletion Fallback & Drawer Geometry

    func testResolveActiveBotIDPersistenceFallbackDeletionAndLogout() async throws {
        let tempDir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let defaults = makeIsolatedDefaults()
        let user = UserDTO(id: "u-bots", email: "bots@fairy.test", nickname: "Bots", role: .user, status: .active)
        let botDefault = makeBot(id: "bot-fairy", userID: "u-bots", name: "Fairy", isDefault: true, updatedAt: Date(timeIntervalSince1970: 100))
        let botWork = makeBot(id: "bot-work", userID: "u-bots", name: "Work", isDefault: false, updatedAt: Date(timeIntervalSince1970: 200))

        let bootstrapData = try jsonEnvelope(
            SyncBootstrapResponse(
                user: user,
                bots: [botDefault, botWork],
                botSections: [],
                changeSeq: 2,
                serverTime: Date()
            )
        )
        let meData = try jsonEnvelope(MeResponse(user: user, activeModelSupportsVision: true))
        let deletedData = Data("{\"ok\":true,\"data\":{\"deleted\":true}}".utf8)
        let connectionsData = emptyConnectionsData
        let emptyDevices = try jsonEnvelope(ListClientDevicesResponse(devices: []))

        let transport = MockHTTPTransport { req in
            if req.url.path.hasSuffix("/v1/auth/me") { return HTTPResponse(statusCode: 200, body: meData) }
            if req.url.path.hasSuffix("/v1/sync/bootstrap") { return HTTPResponse(statusCode: 200, body: bootstrapData) }
            if req.url.path.hasSuffix("/v1/connections") { return HTTPResponse(statusCode: 200, body: connectionsData) }
            if req.url.path.hasSuffix("/v1/client-tools/devices") { return HTTPResponse(statusCode: 200, body: emptyDevices) }
            if req.method == "DELETE" && req.url.path.contains("/v1/bots/") { return HTTPResponse(statusCode: 200, body: deletedData) }
            return HTTPResponse(statusCode: 200, body: Data("{\"ok\":true,\"data\":{}}".utf8))
        }

        let session = AppSessionController(
            tokenStore: Stage2TokenStore(initial: makeValidCredentials(userID: "u-bots")),
            defaults: defaults,
            cacheDirectory: tempDir,
            transport: transport,
            bindAppDelegateHooks: false
        )

        // First launch with no saved selection -> falls back to default Fairy bot
        await session.restoreSessionIfPossible()
        XCTAssertEqual(session.activeBotID, "bot-fairy")

        // Select non-default bot -> persisted per user ID and closes drawer
        session.isDrawerOpen = true
        session.draftsByBotID["bot-work"] = "Unsent draft"
        session.selectBot(id: "bot-work", closeDrawer: true)
        XCTAssertEqual(session.activeBotID, "bot-work")
        XCTAssertFalse(session.isDrawerOpen)
        XCTAssertEqual(defaults.string(forKey: "fairy.lastSelectedBotID.u-bots"), "bot-work")

        // Deleting currently active non-default bot falls back to default Fairy bot & clears its draft
        try await session.deleteBot(id: "bot-work")
        XCTAssertEqual(session.activeBotID, "bot-fairy")
        XCTAssertNil(session.draftsByBotID["bot-work"])

        // Logout clears activeBotID, isDrawerOpen, draftsByBotID
        session.draftsByBotID["bot-fairy"] = "Another draft"
        session.isDrawerOpen = true
        await session.logout()
        XCTAssertNil(session.activeBotID)
        XCTAssertFalse(session.isDrawerOpen)
        XCTAssertTrue(session.draftsByBotID.isEmpty)
        XCTAssertEqual(session.rootRoute, FairyRootRoute.auth)
    }

    func testDrawerWidthFormulaAcrossCompactAndWideViewports() {
        XCTAssertEqual(DrawerRootView.drawerWidth(for: 375), 277)
        XCTAssertEqual(DrawerRootView.drawerWidth(for: 390), 288)
        XCTAssertEqual(DrawerRootView.drawerWidth(for: 430), 312)
        XCTAssertEqual(DrawerRootView.drawerWidth(for: 768), 312)
    }

    // MARK: - 3. SettingsSheet Regressions: Roles, Usage, Cold Memory Restore Dedup, Haptics

    func testUnifiedRoleLabelsAndUsagePeriodExtraction() throws {
        XCTAssertEqual(SettingsSheet.roleDisplayLabel(.user, locale: "en"), "User")
        XCTAssertEqual(SettingsSheet.roleDisplayLabel(.admin, locale: "en"), "Admin")
        XCTAssertEqual(SettingsSheet.roleDisplayLabel(.owner, locale: "en"), "Owner")
        XCTAssertEqual(SettingsSheet.roleDisplayLabel(.user, locale: "zh-CN"), "普通用户")
        XCTAssertEqual(SettingsSheet.roleDisplayLabel(.admin, locale: "zh-CN"), "管理员")
        XCTAssertEqual(SettingsSheet.roleDisplayLabel(.owner, locale: "zh-CN"), "所有者")

        let zeroUsage = """
        {
          "request_count": 0,
          "input_tokens": 0,
          "cache_write_tokens": 0,
          "cache_read_tokens": 0,
          "output_tokens": 0,
          "cache_hit_rate": 0.0,
          "cost_usd_micros": 0
        }
        """
        let summaryJSON = Data(
            """
            {
              "today": {
                "total": {
                  "request_count": 1,
                  "input_tokens": 100,
                  "cache_write_tokens": 0,
                  "cache_read_tokens": 0,
                  "output_tokens": 50,
                  "cache_hit_rate": 0.0,
                  "cost_usd_micros": 500000
                },
                "chat_main": \(zeroUsage),
                "background": \(zeroUsage),
                "by_bot": []
              },
              "this_month": {
                "total": {
                  "request_count": 5,
                  "input_tokens": 500,
                  "cache_write_tokens": 0,
                  "cache_read_tokens": 0,
                  "output_tokens": 250,
                  "cache_hit_rate": 0.0,
                  "cost_usd_micros": 2500000
                },
                "chat_main": \(zeroUsage),
                "background": \(zeroUsage),
                "by_bot": []
              },
              "all_time": {
                "total": {
                  "request_count": 20,
                  "input_tokens": 2000,
                  "cache_write_tokens": 0,
                  "cache_read_tokens": 0,
                  "output_tokens": 1000,
                  "cache_hit_rate": 0.0,
                  "cost_usd_micros": 10000000
                },
                "chat_main": \(zeroUsage),
                "background": \(zeroUsage),
                "by_bot": []
              }
            }
            """.utf8
        )
        let summary = try FairyJSON.decoder.decode(UsageSummaryDTO.self, from: summaryJSON)
        XCTAssertEqual(UsagePeriod.today.extract(from: summary).total.formattedUSD, "$0.50")
        XCTAssertEqual(UsagePeriod.thisMonth.extract(from: summary).total.formattedUSD, "$2.50")
        XCTAssertEqual(UsagePeriod.allTime.extract(from: summary).total.formattedUSD, "$10.00")

        XCTAssertEqual(UsageSummaryView.costShareRatio(botMicros: 250, totalMicros: 1000), 0.25, accuracy: 0.0001)
        XCTAssertEqual(UsageSummaryView.costShareRatio(botMicros: 0, totalMicros: 1000), 0, accuracy: 0.0001)
        XCTAssertEqual(UsageSummaryView.costShareRatio(botMicros: 100, totalMicros: 0), 0, accuracy: 0.0001)
    }

    func testColdMemoryRestoreDeduplicatesConcurrentCalls() async throws {
        let tempDir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempDir) }

        final class Counter: @unchecked Sendable {
            private let lock = NSLock()
            private var value = 0
            func inc() -> Int { lock.withLock { value += 1; return value } }
            var current: Int { lock.withLock { value } }
        }
        let patchCalls = Counter()

        let restoredData = Data(
            """
            {
              "ok": true,
              "data": {
                "id": "mem-cold-1",
                "user_id": "u-mem",
                "scope": "global",
                "tier": "hot",
                "status": "active",
                "content": "Prefers concise responses",
                "source": "auto",
                "is_pinned": false,
                "version": 2,
                "content_hash": "hash",
                "token_estimate": 8,
                "created_at": "2026-04-01T10:00:00Z",
                "updated_at": "2026-04-01T10:01:00Z"
              }
            }
            """.utf8
        )

        let transport = MockHTTPTransport { req in
            if req.method == "PATCH" && req.url.path.hasSuffix("/v1/memories/mem-cold-1") {
                _ = patchCalls.inc()
                try? await Task.sleep(nanoseconds: 80_000_000)
                return HTTPResponse(statusCode: 200, body: restoredData)
            }
            return HTTPResponse(statusCode: 200, body: Data("{\"ok\":true,\"data\":{}}".utf8))
        }

        let session = AppSessionController(
            tokenStore: Stage2TokenStore(initial: makeValidCredentials(userID: "u-mem")),
            defaults: makeIsolatedDefaults(),
            cacheDirectory: tempDir,
            transport: transport,
            bindAppDelegateHooks: false
        )

        async let first = session.restoreMemory(id: "mem-cold-1", version: 1)
        try? await Task.sleep(nanoseconds: 15_000_000)
        XCTAssertTrue(session.isRestoringMemory(id: "mem-cold-1"))
        let duplicate = try await session.restoreMemory(id: "mem-cold-1", version: 1)
        XCTAssertNil(duplicate, "Duplicate restore call for same memory ID must be suppressed while in-flight")

        let completed = try await first
        XCTAssertEqual(completed?.tier, MemoryTier.hot)
        XCTAssertEqual(patchCalls.current, 1)
        XCTAssertFalse(session.isRestoringMemory(id: "mem-cold-1"))
    }

    func testHapticsPreferenceSyncsGlobalFairyHapticsFlag() throws {
        let tempDir = try makeTempDir()
        defer {
            FairyHaptics.isEnabled = true
            try? FileManager.default.removeItem(at: tempDir)
        }
        let defaults = makeIsolatedDefaults()
        let session = AppSessionController(
            tokenStore: Stage2TokenStore(),
            defaults: defaults,
            cacheDirectory: tempDir,
            bindAppDelegateHooks: false
        )
        XCTAssertTrue(session.hapticsEnabled)
        XCTAssertTrue(FairyHaptics.isEnabled)

        session.hapticsEnabled = false
        XCTAssertFalse(FairyHaptics.isEnabled)

        session.hapticsEnabled = true
        XCTAssertTrue(FairyHaptics.isEnabled)
    }

    // MARK: - 4. ConnectionsSheet: ConnectorIconCache ETag/304 & MCP Form Serialization

    func testConnectorIconCacheETag304AndFallbackInitial() async throws {
        let tempDir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let pngData = makeTinyPNGData()
        final class HeaderRecorder: @unchecked Sendable {
            private let lock = NSLock()
            private var seenIfNoneMatch: [String?] = []
            func record(_ val: String?) { lock.withLock { seenIfNoneMatch.append(val) } }
            var values: [String?] { lock.withLock { seenIfNoneMatch } }
        }
        let recorder = HeaderRecorder()

        let transport = MockHTTPTransport { req in
            let inm = req.headers["If-None-Match"]
            recorder.record(inm)
            if inm == "\"v1-etag\"" {
                return HTTPResponse(statusCode: 304, headers: ["ETag": "\"v1-etag\""], body: Data())
            }
            return HTTPResponse(
                statusCode: 200,
                headers: ["Content-Type": "image/png", "ETag": "\"v1-etag\""],
                body: pngData
            )
        }

        let auth = AuthTokenActor(
            store: Stage2TokenStore(initial: makeValidCredentials(userID: "u-icon"))
        )
        let client = try FairyAPIClient(
            baseURLString: "https://fairy.example.test",
            transport: transport,
            authActor: auth
        )

        let cache = ConnectorIconCache(baseDirectory: tempDir)
        let iconPath = "/v1/connectors/oauth-apps/github/icon?v=1"

        let img1 = await cache.loadIcon(urlPath: iconPath, client: client)
        XCTAssertNotNil(img1)
        XCTAssertEqual(cache.cachedETag(for: iconPath), "\"v1-etag\"")

        // Force refresh should send If-None-Match and reuse cached image on 304
        let img2 = await cache.loadIcon(urlPath: iconPath, client: client, forceRefresh: true)
        XCTAssertNotNil(img2)
        XCTAssertEqual(recorder.values, [nil, "\"v1-etag\""])

        // Fallback initial
        XCTAssertEqual(ConnectorIconCache.fallbackInitial(for: "notion"), "N")
        XCTAssertNil(ConnectorIconCache.fallbackInitial(for: "  "))
        XCTAssertNil(ConnectorIconCache.fallbackInitial(for: nil))
    }

    func testMCPServerFormSerializesCustomHeadersAndAllowPrivateIP() throws {
        let entries = [
            MCPHeaderEntry(key: " X-Tenant-ID ", value: " acme "),
            MCPHeaderEntry(key: "   ", value: "ignored"),
            MCPHeaderEntry(key: "X-Region", value: "us-west"),
        ]
        let req = MCPServerFormSheet.buildRequest(
            name: "Local MCP",
            description: "LAN tool server",
            endpointURL: "http://192.168.1.50:8080/mcp",
            authType: .customHeaders,
            authHeaderName: "",
            authSecret: "",
            customHeaderEntries: entries,
            forceReadOnly: true,
            allowPrivateIP: true
        )

        XCTAssertEqual(req.allowPrivateIP, true)
        XCTAssertEqual(req.forceReadOnly, true)
        XCTAssertEqual(req.authType, .customHeaders)
        XCTAssertEqual(req.customHeaders, ["X-Tenant-ID": "acme", "X-Region": "us-west"])

        let encoded = try FairyJSON.encoder.encode(req)
        let jsonObject = try XCTUnwrap(JSONSerialization.jsonObject(with: encoded) as? [String: Any])
        XCTAssertEqual(jsonObject["allow_private_ip"] as? Bool, true)
        XCTAssertEqual(jsonObject["force_read_only"] as? Bool, true)
        XCTAssertEqual(jsonObject["auth_type"] as? String, "custom_headers")
        let wireHeaders = try XCTUnwrap(jsonObject["custom_headers"] as? [String: String])
        XCTAssertEqual(wireHeaders["X-Tenant-ID"], "acme")
        XCTAssertEqual(wireHeaders["X-Region"], "us-west")
    }

    func testUserAvatarCacheUploadHydrationAndRemoval() throws {
        let tempDir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let cache = UserAvatarCache(baseDirectory: tempDir)
        let png = makeTinyPNGData()
        cache.storeUploadedAvatar(png, for: "user-42")
        XCTAssertNotNil(cache.image)

        cache.removeAvatar(for: "user-42")
        XCTAssertNil(cache.image)
    }

    // MARK: - 5. Guardrails I-1 & I-4 + Bilingual Zero-Chinese-Leakage Gate

    func testBotDetailTabIsLanguageNeutralAcrossLocaleSwitches() {
        XCTAssertEqual(BotDetailSheet.DetailTab.memory.id, "memory")
        XCTAssertEqual(BotDetailSheet.DetailTab.reminder.id, "reminder")
        XCTAssertEqual(BotDetailSheet.DetailTab.settings.id, "settings")

        for tab in BotDetailSheet.DetailTab.allCases {
            let enTitle = tab.localizedTitle(locale: "en")
            let zhTitle = tab.localizedTitle(locale: "zh-CN")
            XCTAssertFalse(enTitle.isEmpty)
            XCTAssertFalse(zhTitle.isEmpty)
            XCTAssertFalse(FairyL10n.containsHan(enTitle), "English BotDetail tab leaked Han: \(enTitle)")
        }
    }

    func testApprovalCardAccessibilityDynamicTypeStacksThreeButtonLayout() {
        XCTAssertFalse(ApprovalCardView.shouldStackThreeButtonLayout(for: .medium))
        XCTAssertFalse(ApprovalCardView.shouldStackThreeButtonLayout(for: .large))
        XCTAssertFalse(ApprovalCardView.shouldStackThreeButtonLayout(for: .xxxLarge))
        XCTAssertTrue(ApprovalCardView.shouldStackThreeButtonLayout(for: .accessibility1))
        XCTAssertTrue(ApprovalCardView.shouldStackThreeButtonLayout(for: .accessibility3))
    }

    func testZeroChineseLeakageInEnglishCatalogAndLocalizableXcstringsParity() throws {
        // 1. Verify FairyL10nCatalog has 100% key parity and zero Han in English (except endonymKeys)
        let zhKeys = Set(FairyL10nCatalog.zhHans.keys)
        let enKeys = Set(FairyL10nCatalog.en.keys)
        XCTAssertEqual(zhKeys, enKeys)

        for key in enKeys where !FairyL10nCatalog.endonymKeys.contains(key) {
            let enVal = FairyL10nCatalog.en[key] ?? ""
            XCTAssertFalse(enVal.isEmpty, "Empty English value for \(key)")
            XCTAssertFalse(FairyL10n.containsHan(enVal), "Han character leaked in en[\(key)]: \(enVal)")
        }

        // 2. Verify all 14 shapes & 11 colors have zero Han in English
        for shape in BotAvatarShape.allCases {
            XCTAssertFalse(FairyL10n.containsHan(shape.displayName(locale: "en")))
        }
        for color in BotAvatarColorID.allCases {
            XCTAssertFalse(FairyL10n.containsHan(color.displayName(locale: "en")))
        }

        // 3. Verify all 20 FairyErrorCode values have zero Han in English
        let allErrorCodes: [FairyErrorCode] = [
            .badRequest, .validation, .unauthorized, .forbidden, .notFound,
            .conflict, .rateLimited, .`internal`, .accountPending, .accountDisabled,
            .accountRejected, .invalidCredentials, .emailExists, .invalidResetCode,
            .modelDisabled, .visionNotSupported, .botBusy, .defaultBotProtected,
            .memoryBudgetExceeded, .oauthConfigRequired,
        ]
        for code in allErrorCodes {
            let msg = FairyErrorLocalizer.localize(code: code, locale: "en")
            XCTAssertFalse(FairyL10n.containsHan(msg), "Han leaked in error \(code.rawValue): \(msg)")
        }

        // 4. Verify Localizable.xcstrings on disk matches FairyL10nCatalog 1:1
        let xcstringsURL = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("FairyApp/Resources/Localizable.xcstrings")
        let data = try Data(contentsOf: xcstringsURL)
        let root = try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
        let strings = try XCTUnwrap(root["strings"] as? [String: Any])
        XCTAssertEqual(Set(strings.keys), zhKeys, "Localizable.xcstrings must match FairyL10nCatalog keys 1:1")
    }

    // MARK: - 6. R2 Regression Tests (2 P0 + 4 P1 + P2 Closure)

    func testP0_1_DrawerRootLayoutMetricsClosedAndKeyboardOpenGeometry() {
        // Face ID iPhone (393x852, safeTop = 59, safeBottom = 34)
        let closed = DrawerRootLayoutMetrics.compute(
            containerSize: CGSize(width: 393, height: 852),
            fullScreenHeight: 852,
            windowSafeAreaTop: 59,
            windowSafeAreaBottom: 34
        )
        XCTAssertFalse(closed.isKeyboardVisible)
        XCTAssertEqual(closed.screenWidth, 393)
        XCTAssertEqual(closed.screenHeight, 852)
        XCTAssertEqual(closed.drawerWidth, 290)
        XCTAssertEqual(closed.chatSurfaceHeight, 852)
        XCTAssertEqual(closed.chatBottomSafeInset, 34)
        XCTAssertEqual(closed.chatHeaderTopOffset, 65) // single safeAreaTop + 6pt (no >105pt double offset)

        // Same iPhone with keyboard open (336pt keyboard -> container height shrinks to 516pt, pinned at y=0)
        let kbOpen = DrawerRootLayoutMetrics.compute(
            containerSize: CGSize(width: 393, height: 516),
            fullScreenHeight: 852,
            windowSafeAreaTop: 59,
            windowSafeAreaBottom: 34
        )
        XCTAssertTrue(kbOpen.isKeyboardVisible)
        XCTAssertEqual(kbOpen.keyboardInset, 336)
        XCTAssertEqual(kbOpen.chatSurfaceHeight, 516) // ends flush with keyboard top edge
        XCTAssertEqual(kbOpen.chatBottomSafeInset, 0) // zero extra home-indicator gap above keyboard
        XCTAssertEqual(kbOpen.chatHeaderTopOffset, 65) // header stays anchored at safeAreaTop + 6pt

        // Compact iPhone SE (375x667, safeTop = 20, safeBottom = 0)
        let seClosed = DrawerRootLayoutMetrics.compute(
            containerSize: CGSize(width: 375, height: 667),
            fullScreenHeight: 667,
            windowSafeAreaTop: 20,
            windowSafeAreaBottom: 0
        )
        XCTAssertFalse(seClosed.isKeyboardVisible)
        XCTAssertEqual(seClosed.chatSurfaceHeight, 667)
        XCTAssertEqual(seClosed.chatBottomSafeInset, 0)
        XCTAssertEqual(seClosed.chatHeaderTopOffset, 26)

        let seKB = DrawerRootLayoutMetrics.compute(
            containerSize: CGSize(width: 375, height: 407),
            fullScreenHeight: 667,
            windowSafeAreaTop: 20,
            windowSafeAreaBottom: 0
        )
        XCTAssertTrue(seKB.isKeyboardVisible)
        XCTAssertEqual(seKB.chatSurfaceHeight, 407)
        XCTAssertEqual(seKB.chatBottomSafeInset, 0)
        XCTAssertEqual(seKB.chatHeaderTopOffset, 26)
    }

    func testP0_2_RealBackend403DisabledAndRejectedGateAcrossAllThreePaths() async throws {
        let error403Body: @Sendable (String, String) -> Data = { code, message in
            Data("{\"ok\":false,\"error\":{\"code\":\"\(code)\",\"message\":\"\(message)\"}}".utf8)
        }

        // Path 1: login() receiving real backend 403 ERR_ACCOUNT_DISABLED & ERR_ACCOUNT_REJECTED
        for (code, expectedStatus) in [("ERR_ACCOUNT_DISABLED", UserStatus.disabled), ("ERR_ACCOUNT_REJECTED", UserStatus.rejected)] {
            let tempDir = try makeTempDir()
            defer { try? FileManager.default.removeItem(at: tempDir) }

            let store = Stage2TokenStore()
            let transport = MockHTTPTransport { req in
                if req.url.path.hasSuffix("/v1/auth/login") {
                    return HTTPResponse(statusCode: 403, body: error403Body(code, "blocked"))
                }
                return HTTPResponse(statusCode: 200, body: Data("{\"ok\":true,\"data\":{}}".utf8))
            }
            let session = AppSessionController(
                tokenStore: store,
                defaults: makeIsolatedDefaults(),
                cacheDirectory: tempDir,
                transport: transport,
                bindAppDelegateHooks: false
            )
            try await session.login(email: "blocked@fairy.test", password: "secret")
            XCTAssertEqual(session.rootRoute, FairyRootRoute.accountGate(expectedStatus))
            XCTAssertEqual(session.blockedAccountEmail, "blocked@fairy.test")
            XCTAssertNil(try store.load())

            await session.logout()
            XCTAssertEqual(session.rootRoute, FairyRootRoute.auth)
            XCTAssertNil(session.blockedAccountGateStatus)
            XCTAssertNil(session.blockedAccountEmail)
        }

        // Path 2: Cold restoreSessionIfPossible() where BOTH /v1/sync/bootstrap and /v1/auth/me return 403
        for (code, expectedStatus) in [("ERR_ACCOUNT_DISABLED", UserStatus.disabled), ("ERR_ACCOUNT_REJECTED", UserStatus.rejected)] {
            let tempDir = try makeTempDir()
            defer { try? FileManager.default.removeItem(at: tempDir) }

            let defaults = makeIsolatedDefaults()
            defaults.set("cold@fairy.test", forKey: "fairy.cachedUserEmail.u-403")
            let store = Stage2TokenStore(initial: makeValidCredentials(userID: "u-403"))
            let transport = MockHTTPTransport { req in
                if req.url.path.hasSuffix("/v1/sync/bootstrap") || req.url.path.hasSuffix("/v1/auth/me") {
                    return HTTPResponse(statusCode: 403, body: error403Body(code, "blocked"))
                }
                return HTTPResponse(statusCode: 200, body: Data("{\"ok\":true,\"data\":{}}".utf8))
            }
            let session = AppSessionController(
                tokenStore: store,
                defaults: defaults,
                cacheDirectory: tempDir,
                transport: transport,
                bindAppDelegateHooks: false
            )
            await session.restoreSessionIfPossible()
            XCTAssertEqual(session.rootRoute, FairyRootRoute.accountGate(expectedStatus))
            XCTAssertEqual(session.blockedAccountEmail, "cold@fairy.test")
            XCTAssertNil(try store.load())

            await session.logout()
            XCTAssertEqual(session.rootRoute, FairyRootRoute.auth)
        }

        // Path 2b: Offline cold launch with currentUser == nil must NEVER enter `.main` infinite spinner
        do {
            let tempDir = try makeTempDir()
            defer { try? FileManager.default.removeItem(at: tempDir) }
            let store = Stage2TokenStore(initial: makeValidCredentials(userID: "u-offline"))
            let transport = MockHTTPTransport { _ in
                throw FairyAPIError.transportError("offline")
            }
            let session = AppSessionController(
                tokenStore: store,
                defaults: makeIsolatedDefaults(),
                cacheDirectory: tempDir,
                transport: transport,
                bindAppDelegateHooks: false
            )
            await session.restoreSessionIfPossible()
            XCTAssertNil(session.currentUser)
            XCTAssertEqual(session.rootRoute, FairyRootRoute.auth)
        }

        // Path 3: refreshAccountStatus() from `.pending` when admin rejects/disables -> 403 ERR_ACCOUNT_REJECTED
        do {
            let tempDir = try makeTempDir()
            defer { try? FileManager.default.removeItem(at: tempDir) }

            let pendingUser = UserDTO(id: "u-pend-rej", email: "pend@fairy.test", nickname: "Pend", role: .user, status: .pending)
            let pendingMeData = try jsonEnvelope(MeResponse(user: pendingUser, activeModelSupportsVision: true))

            final class StepCounter: @unchecked Sendable {
                private let lock = NSLock()
                private var meCount = 0
                func nextMe() -> Int { lock.withLock { meCount += 1; return meCount } }
            }
            let counter = StepCounter()
            let store = Stage2TokenStore(initial: makeValidCredentials(userID: "u-pend-rej"))
            let transport = MockHTTPTransport { req in
                if req.url.path.hasSuffix("/v1/sync/bootstrap") {
                    return HTTPResponse(statusCode: 403, body: error403Body("ERR_ACCOUNT_PENDING", "pending"))
                }
                if req.url.path.hasSuffix("/v1/auth/me") {
                    if counter.nextMe() == 1 {
                        return HTTPResponse(statusCode: 200, body: pendingMeData)
                    }
                    return HTTPResponse(statusCode: 403, body: error403Body("ERR_ACCOUNT_REJECTED", "rejected"))
                }
                return HTTPResponse(statusCode: 200, body: Data("{\"ok\":true,\"data\":{}}".utf8))
            }
            let session = AppSessionController(
                tokenStore: store,
                defaults: makeIsolatedDefaults(),
                cacheDirectory: tempDir,
                transport: transport,
                bindAppDelegateHooks: false
            )
            await session.restoreSessionIfPossible()
            XCTAssertEqual(session.rootRoute, FairyRootRoute.accountGate(.pending))

            let statusAfterRefresh = try await session.refreshAccountStatus()
            XCTAssertEqual(statusAfterRefresh, UserStatus.rejected)
            XCTAssertEqual(session.rootRoute, FairyRootRoute.accountGate(.rejected))
            XCTAssertEqual(session.blockedAccountEmail, "pend@fairy.test")
            XCTAssertNil(try store.load())

            await session.logout()
            XCTAssertEqual(session.rootRoute, FairyRootRoute.auth)
        }
    }

    func testP1_1_AvatarUploadSyncsCurrentUserAndSurvivesSettingsReopen() async throws {
        let tempDir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let initialUser = UserDTO(id: "u-avatar", email: "av@fairy.test", nickname: "Av", role: .user, status: .active)
        let uploadedAt = Date(timeIntervalSince1970: 1_782_000_000)
        let updatedUser = UserDTO(
            id: "u-avatar",
            email: "av@fairy.test",
            nickname: "Av",
            role: .user,
            status: .active,
            avatarURL: "/v1/me/avatar?v=1",
            avatarUpdatedAt: uploadedAt
        )
        let clearedUser = UserDTO(
            id: "u-avatar",
            email: "av@fairy.test",
            nickname: "Av",
            role: .user,
            status: .active,
            avatarURL: nil,
            avatarUpdatedAt: nil
        )

        let session = AppSessionController(
            tokenStore: Stage2TokenStore(initial: makeValidCredentials(userID: "u-avatar")),
            defaults: makeIsolatedDefaults(),
            cacheDirectory: tempDir,
            bindAppDelegateHooks: false
        )
        session.applyUpdatedUser(initialUser)

        let cache = UserAvatarCache(baseDirectory: tempDir.appendingPathComponent("avatar-cache", isDirectory: true))
        let png = makeTinyPNGData()

        // Simulate SettingsSheet.uploadSelectedAvatar
        session.applyUpdatedUser(updatedUser)
        cache.storeUploadedAvatar(png, for: updatedUser.id, updatedAt: uploadedAt)
        XCTAssertNotNil(cache.image)
        XCTAssertEqual(session.currentUser?.avatarURL, "/v1/me/avatar?v=1")

        // Simulate closing and reopening SettingsSheet -> .task calls loadIfNeeded(user: session.currentUser, client: nil)
        await cache.loadIfNeeded(user: session.currentUser, client: nil)
        XCTAssertNotNil(cache.image, "Reopening SettingsSheet must preserve newly uploaded avatar")

        // Simulate SettingsSheet.deleteAvatar
        session.applyUpdatedUser(clearedUser)
        cache.removeAvatar(for: clearedUser.id)
        await cache.loadIfNeeded(user: session.currentUser, client: nil)
        XCTAssertNil(cache.image)
        XCTAssertNil(session.currentUser?.avatarURL)
    }

    func testP1_2_SelectBotSameActiveBotTargetSeqTriggersAndConsumesScrollTarget() throws {
        let tempDir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let session = AppSessionController(
            tokenStore: Stage2TokenStore(),
            defaults: makeIsolatedDefaults(),
            cacheDirectory: tempDir,
            bindAppDelegateHooks: false
        )
        session.activeBotID = "bot-active"
        session.isDrawerOpen = true

        let token0 = session.targetScrollRequestToken
        session.selectBot(id: "bot-active", targetSeq: 42, closeDrawer: true)
        XCTAssertEqual(session.activeBotID, "bot-active")
        XCTAssertFalse(session.isDrawerOpen)
        XCTAssertEqual(session.pendingTargetAroundSeq["bot-active"], 42)
        XCTAssertGreaterThan(session.targetScrollRequestToken, token0)

        let consumed1 = session.consumePendingTargetSeq(for: "bot-active")
        XCTAssertEqual(consumed1, 42)
        XCTAssertNil(session.pendingTargetAroundSeq["bot-active"])

        // Selecting the exact same seq again in the same active bot must bump token and re-arm targetSeq
        let token1 = session.targetScrollRequestToken
        session.selectBot(id: "bot-active", targetSeq: 42, closeDrawer: true)
        XCTAssertGreaterThan(session.targetScrollRequestToken, token1)
        XCTAssertEqual(session.consumePendingTargetSeq(for: "bot-active"), 42)
    }

    func testP1_3_ReleaseServerURLResolverIgnoresEnvAndUserDefaults() {
        let releaseURL = AppSessionController.resolveInitialServerURL(
            explicit: nil,
            isDebugBuild: false,
            environmentURL: "https://debug-override.example.test",
            storedDefaultsURL: "https://legacy-v30.example.test"
        )
        XCTAssertEqual(releaseURL, AppSessionController.defaultServerURLString)
        XCTAssertEqual(releaseURL, "https://fairy.eloxt.cn")

        let debugEnvURL = AppSessionController.resolveInitialServerURL(
            explicit: nil,
            isDebugBuild: true,
            environmentURL: "https://debug-env.example.test/",
            storedDefaultsURL: "https://stored.example.test"
        )
        XCTAssertEqual(debugEnvURL, "https://debug-env.example.test")

        let debugStoredURL = AppSessionController.resolveInitialServerURL(
            explicit: nil,
            isDebugBuild: true,
            environmentURL: nil,
            storedDefaultsURL: "https://stored.example.test/"
        )
        XCTAssertEqual(debugStoredURL, "https://stored.example.test")

        let explicitReleaseURL = AppSessionController.resolveInitialServerURL(
            explicit: "https://explicit.example.test/",
            isDebugBuild: false,
            environmentURL: nil,
            storedDefaultsURL: nil
        )
        XCTAssertEqual(explicitReleaseURL, "https://explicit.example.test")
    }

    func testP1_4_ApprovalCardUsesResolvedConnectorIconURLFallbackFromUIMeta() throws {
        let approvalJSON = Data(
            """
            {
              "id": "appr-meta-1",
              "operation_id": "op-meta-1",
              "run_id": "run-1",
              "bot_id": "bot-1",
              "message_id": "msg-1",
              "source": "chat",
              "source_key": "mcp:slack",
              "service_label": "Slack",
              "tool_call_id": "call-1",
              "tool_name": "slack_post_message",
              "human_title": "Post to Slack",
              "human_fields": [],
              "risk_level": "medium",
              "status": "pending",
              "connector_icon_url": null,
              "ui_meta": {
                "connector_icon_url": "/v1/connectors/oauth-apps/slack/icon?v=2"
              },
              "expires_at": "2026-12-30T01:00:00Z",
              "created_at": "2026-12-30T00:00:00Z",
              "updated_at": "2026-12-30T00:00:00Z"
            }
            """.utf8
        )
        let approval = try FairyJSON.decoder.decode(ToolApprovalDTO.self, from: approvalJSON)
        XCTAssertNil(approval.connectorIconURL)
        XCTAssertEqual(
            ApprovalCardView.connectorIconURL(for: approval),
            "/v1/connectors/oauth-apps/slack/icon?v=2"
        )
        XCTAssertTrue(ApprovalCardView.shouldShowConnectorIcon(for: approval))
    }

    func testP2_IconCooldownOverlayStylePendingRegisterEdgeZoneAndCustomHeaderHint() async throws {
        // P2-1: ConnectorIconCache transient failure cooldown + manual clearFailureCooldowns()
        do {
            let tempDir = try makeTempDir()
            defer { try? FileManager.default.removeItem(at: tempDir) }

            let pngData = makeTinyPNGData()
            final class ClockAndCalls: @unchecked Sendable {
                private let lock = NSLock()
                var now = Date(timeIntervalSince1970: 1_782_000_000)
                var calls = 0
                func nextCall() -> Int { lock.withLock { calls += 1; return calls } }
                func currentDate() -> Date { lock.withLock { now } }
                func advance(by seconds: TimeInterval) { lock.withLock { now = now.addingTimeInterval(seconds) } }
            }
            let state = ClockAndCalls()
            let transport = MockHTTPTransport { _ in
                let c = state.nextCall()
                if c == 1 {
                    throw FairyAPIError.transportError("transient")
                }
                return HTTPResponse(statusCode: 200, headers: ["Content-Type": "image/png"], body: pngData)
            }
            let auth = AuthTokenActor(store: Stage2TokenStore(initial: makeValidCredentials(userID: "u-cool")))
            let client = try FairyAPIClient(baseURLString: "https://fairy.example.test", transport: transport, authActor: auth)
            let cache = ConnectorIconCache(
                baseDirectory: tempDir,
                failureCooldownSeconds: 60,
                now: { state.currentDate() }
            )
            let iconPath = "/v1/connectors/oauth-apps/linear/icon?v=1"

            let failImg = await cache.loadIcon(urlPath: iconPath, client: client)
            XCTAssertNil(failImg)

            // Within 60s cooldown -> suppressed (no network call)
            state.advance(by: 10)
            let suppressedImg = await cache.loadIcon(urlPath: iconPath, client: client)
            XCTAssertNil(suppressedImg)
            XCTAssertEqual(state.calls, 1)

            // Manual clearFailureCooldowns() -> retries immediately and succeeds
            cache.clearFailureCooldowns()
            let recoveredImg = await cache.loadIcon(urlPath: iconPath, client: client)
            XCTAssertNotNil(recoveredImg)
            XCTAssertEqual(state.calls, 2)
        }

        // P2-2: HoldToTalkOverlayWindowManager falls back to WindowAppearanceController.currentStyle when hostWindow == nil
        WindowAppearanceController.apply(.dark)
        XCTAssertEqual(HoldToTalkOverlayWindowManager.resolveOverrideStyle(hostWindow: nil, in: nil), .dark)
        WindowAppearanceController.apply(.system)
        XCTAssertEqual(HoldToTalkOverlayWindowManager.resolveOverrideStyle(hostWindow: nil, in: nil), .unspecified)

        // P2-3: Pending registration routes directly into AuthGateView(.pending)
        do {
            let tempDir = try makeTempDir()
            defer { try? FileManager.default.removeItem(at: tempDir) }

            let pendingReg = try jsonEnvelope(
                RegisterResponse(
                    user: UserDTO(
                        id: "u-new-pend",
                        email: "newpend@fairy.test",
                        nickname: "New",
                        role: .user,
                        status: .pending
                    )
                )
            )
            let transport = MockHTTPTransport { req in
                if req.url.path.hasSuffix("/v1/auth/register") {
                    return HTTPResponse(statusCode: 200, body: pendingReg)
                }
                return HTTPResponse(statusCode: 200, body: Data("{\"ok\":true,\"data\":{}}".utf8))
            }
            let session = AppSessionController(
                tokenStore: Stage2TokenStore(),
                defaults: makeIsolatedDefaults(),
                cacheDirectory: tempDir,
                transport: transport,
                bindAppDelegateHooks: false
            )
            _ = try await session.register(email: "newpend@fairy.test", password: "password123", nickname: "New", signupNote: nil)
            XCTAssertEqual(session.rootRoute, FairyRootRoute.accountGate(.pending))
            XCTAssertEqual(session.blockedAccountEmail, "newpend@fairy.test")
        }

        // P2-4: HoldToTalkBarView left edge exclusion aligned to 28pt
        XCTAssertEqual(HoldToTalkBarView.leftEdgeExclusionWidth, 28)

        // P2-5: Bilingual custom headers keep hint
        XCTAssertEqual(
            FairyL10n.string("mcp.form.custom_headers_keep_hint", locale: "en"),
            "Leave empty to keep existing headers"
        )
        XCTAssertEqual(
            FairyL10n.string("mcp.form.custom_headers_keep_hint", locale: "zh-CN"),
            "留空将保留已有请求头"
        )
    }

    // MARK: - 7. R3 Regression Tests (2 P1 + 2 P2 Closure)

    func testR3_P1_1_RegisterPendingAutoLogsInAndRefreshStatusCallsAuthMe() async throws {
        let error403Body: @Sendable (String, String) -> Data = { code, message in
            Data("{\"ok\":false,\"error\":{\"code\":\"\(code)\",\"message\":\"\(message)\"}}".utf8)
        }

        // Path A: register(.pending) auto-calls POST /v1/auth/login -> persists pending token ->
        // after admin approval, refreshAccountStatus() calls GET /v1/auth/me -> transitions seamlessly to `.main`.
        do {
            let tempDir = try makeTempDir()
            defer { try? FileManager.default.removeItem(at: tempDir) }

            let pendingUser = UserDTO(
                id: "u-r3-pend",
                email: "r3pend@fairy.test",
                nickname: "R3Pending",
                role: .user,
                status: .pending
            )
            let activeUser = UserDTO(
                id: "u-r3-pend",
                email: "r3pend@fairy.test",
                nickname: "R3Pending",
                role: .user,
                status: .active
            )
            let defaultBot = makeBot(id: "bot-r3-1", userID: "u-r3-pend", name: "Fairy", isDefault: true)

            let registerBody = try jsonEnvelope(RegisterResponse(user: pendingUser))
            let loginBody = try jsonEnvelope(
                AuthResponse(
                    accessToken: "pending-access-token",
                    accessExpiresAt: Date().addingTimeInterval(3600),
                    refreshToken: "pending-refresh-token",
                    refreshExpiresAt: Date().addingTimeInterval(86400),
                    user: pendingUser
                )
            )
            let pendingMeBody = try jsonEnvelope(MeResponse(user: pendingUser, activeModelSupportsVision: true))
            let activeMeBody = try jsonEnvelope(MeResponse(user: activeUser, activeModelSupportsVision: true))
            let bootstrapBody = try jsonEnvelope(
                SyncBootstrapResponse(
                    user: activeUser,
                    bots: [defaultBot],
                    changeSeq: 7,
                    serverTime: Date()
                )
            )

            final class RequestRecorder: @unchecked Sendable {
                private let lock = NSLock()
                var paths: [String] = []
                var adminApproved = false

                func record(_ path: String) -> Bool {
                    lock.withLock {
                        paths.append(path)
                        return adminApproved
                    }
                }

                func approveAdmin() {
                    lock.withLock { adminApproved = true }
                }

                func recordedPaths() -> [String] {
                    lock.withLock { paths }
                }
            }

            let recorder = RequestRecorder()
            let store = Stage2TokenStore()
            let transport = MockHTTPTransport { req in
                let approved = recorder.record(req.url.path)
                if req.url.path.hasSuffix("/v1/auth/register") {
                    return HTTPResponse(statusCode: 200, body: registerBody)
                }
                if req.url.path.hasSuffix("/v1/auth/login") {
                    return HTTPResponse(statusCode: 200, body: loginBody)
                }
                if req.url.path.hasSuffix("/v1/auth/me") {
                    return HTTPResponse(statusCode: 200, body: approved ? activeMeBody : pendingMeBody)
                }
                if req.url.path.hasSuffix("/v1/sync/bootstrap") {
                    return HTTPResponse(statusCode: 200, body: bootstrapBody)
                }
                return HTTPResponse(statusCode: 200, body: Data("{\"ok\":true,\"data\":{}}".utf8))
            }

            let session = AppSessionController(
                tokenStore: store,
                defaults: makeIsolatedDefaults(),
                cacheDirectory: tempDir,
                transport: transport,
                bindAppDelegateHooks: false
            )

            let regResp = try await session.register(
                email: "r3pend@fairy.test",
                password: "password123",
                nickname: "R3Pending",
                signupNote: nil
            )
            XCTAssertEqual(regResp.user.status, .pending)
            XCTAssertEqual(session.rootRoute, FairyRootRoute.accountGate(.pending))
            XCTAssertTrue(session.isAuthenticated)
            XCTAssertEqual(session.currentUser?.id, "u-r3-pend")
            XCTAssertEqual(try store.load()?.accessToken, "pending-access-token")
            XCTAssertTrue(recorder.recordedPaths().contains(where: { $0.hasSuffix("/v1/auth/login") }))

            // Refresh while still pending -> must issue a genuine GET /v1/auth/me request
            let statusBeforeApproval = try await session.refreshAccountStatus()
            XCTAssertEqual(statusBeforeApproval, .pending)
            XCTAssertEqual(session.rootRoute, FairyRootRoute.accountGate(.pending))
            XCTAssertEqual(recorder.recordedPaths().filter { $0.hasSuffix("/v1/auth/me") }.count, 1)

            // Admin approves -> refreshAccountStatus() issues GET /v1/auth/me -> bootstraps directly to `.main`
            recorder.approveAdmin()
            let statusAfterApproval = try await session.refreshAccountStatus()
            XCTAssertEqual(statusAfterApproval, .active)
            XCTAssertEqual(session.rootRoute, FairyRootRoute.main)
            XCTAssertEqual(session.bots.map(\.id), ["bot-r3-1"])
            XCTAssertGreaterThanOrEqual(
                recorder.recordedPaths().filter { $0.hasSuffix("/v1/auth/me") }.count,
                2
            )
            XCTAssertTrue(recorder.recordedPaths().contains(where: { $0.hasSuffix("/v1/sync/bootstrap") }))

            await session.logout()
        }

        // Path B: register(.pending) -> auto login -> admin rejects -> refreshAccountStatus() hits 403 ERR_ACCOUNT_REJECTED
        do {
            let tempDir = try makeTempDir()
            defer { try? FileManager.default.removeItem(at: tempDir) }

            let pendingUser = UserDTO(
                id: "u-r3-rej",
                email: "r3rej@fairy.test",
                nickname: "R3Rej",
                role: .user,
                status: .pending
            )
            let registerBody = try jsonEnvelope(RegisterResponse(user: pendingUser))
            let loginBody = try jsonEnvelope(
                AuthResponse(
                    accessToken: "pending-rej-token",
                    accessExpiresAt: Date().addingTimeInterval(3600),
                    refreshToken: "pending-rej-refresh",
                    refreshExpiresAt: Date().addingTimeInterval(86400),
                    user: pendingUser
                )
            )
            let store = Stage2TokenStore()
            let transport = MockHTTPTransport { req in
                if req.url.path.hasSuffix("/v1/auth/register") {
                    return HTTPResponse(statusCode: 200, body: registerBody)
                }
                if req.url.path.hasSuffix("/v1/auth/login") {
                    return HTTPResponse(statusCode: 200, body: loginBody)
                }
                if req.url.path.hasSuffix("/v1/auth/me") {
                    return HTTPResponse(statusCode: 403, body: error403Body("ERR_ACCOUNT_REJECTED", "rejected"))
                }
                return HTTPResponse(statusCode: 200, body: Data("{\"ok\":true,\"data\":{}}".utf8))
            }

            let session = AppSessionController(
                tokenStore: store,
                defaults: makeIsolatedDefaults(),
                cacheDirectory: tempDir,
                transport: transport,
                bindAppDelegateHooks: false
            )

            _ = try await session.register(
                email: "r3rej@fairy.test",
                password: "password123",
                nickname: "R3Rej",
                signupNote: nil
            )
            XCTAssertEqual(session.rootRoute, FairyRootRoute.accountGate(.pending))
            XCTAssertNotNil(try store.load())

            let status = try await session.refreshAccountStatus()
            XCTAssertEqual(status, .rejected)
            XCTAssertEqual(session.rootRoute, FairyRootRoute.accountGate(.rejected))
            XCTAssertEqual(session.blockedAccountEmail, "r3rej@fairy.test")
            XCTAssertNil(try store.load())
        }
    }

    func testR3_P1_2_ChatViewBottomContentInsetAvoidsDoubleSafeAreaPadding() {
        // Under `.safeAreaInset(edge: .bottom, spacing: 0)`, SwiftUI already shrinks UICollectionView.frame
        // above ComposerBarView + safeAreaBottom. List bottom inset must stay a single lightweight 12pt
        // breathing margin — never duplicating 92pt + safeAreaBottom (~126pt) when keyboard is closed or open.
        XCTAssertEqual(
            ChatView.listBottomContentInset(
                usesBottomSafeAreaInset: true,
                hasQuotePreview: false,
                hasAttachments: false,
                safeAreaBottom: 34
            ),
            12
        )
        XCTAssertEqual(
            ChatView.listBottomContentInset(
                usesBottomSafeAreaInset: true,
                hasQuotePreview: true,
                hasAttachments: true,
                safeAreaBottom: 34
            ),
            12
        )
        XCTAssertEqual(
            ChatView.listBottomContentInset(
                usesBottomSafeAreaInset: true,
                hasQuotePreview: false,
                hasAttachments: false,
                safeAreaBottom: 0
            ),
            12
        )

        // Empty conversation hero must likewise avoid duplicating 84 + safeAreaBottom inside safeAreaInset.
        XCTAssertEqual(
            ChatView.emptyHeroBottomPadding(usesBottomSafeAreaInset: true, safeAreaBottom: 34),
            12
        )
        XCTAssertEqual(
            ChatView.emptyHeroBottomPadding(usesBottomSafeAreaInset: true, safeAreaBottom: 0),
            12
        )
    }

    func testR3_P2_1_DrawerEdgePanInstallerCancelsTouchesInView() {
        let coordinator = DrawerEdgePanInstaller.Coordinator(
            isDrawerOpen: false,
            drawerWidth: 290,
            onBegan: {},
            onChanged: { _ in },
            onEnded: { _, _ in }
        )
        let window = UIWindow(frame: CGRect(x: 0, y: 0, width: 393, height: 852))
        coordinator.attach(to: window)
        XCTAssertEqual(coordinator.installedPanRecognizer?.cancelsTouchesInView, true)
        coordinator.detach()
        XCTAssertNil(coordinator.installedPanRecognizer)
    }

    func testR3_P2_2_OfflineColdLaunchRecoversSessionOnForegroundOrNetworkRecovery() async throws {
        // Phase 1: Offline cold launch with persisted credentials stays out of `.main` while preserving tokens.
        // Phase 2: Network returns -> handleForegroundOrNetworkRecovery() invokes restoreSessionIfPossible()
        //          and transitions automatically into `.main`.
        do {
            let tempDir = try makeTempDir()
            defer { try? FileManager.default.removeItem(at: tempDir) }

            let user = UserDTO(
                id: "u-offline-rec",
                email: "offline@fairy.test",
                nickname: "Offline",
                role: .user,
                status: .active
            )
            let bot = makeBot(id: "bot-offline-1", userID: "u-offline-rec", name: "Fairy", isDefault: true)
            let bootstrapBody = try jsonEnvelope(
                SyncBootstrapResponse(
                    user: user,
                    bots: [bot],
                    changeSeq: 3,
                    serverTime: Date()
                )
            )
            let meBody = try jsonEnvelope(MeResponse(user: user, activeModelSupportsVision: false))

            final class NetworkState: @unchecked Sendable {
                private let lock = NSLock()
                var online = false
                var bootstrapAttempts = 0

                func attemptBootstrap() -> Bool {
                    lock.withLock {
                        bootstrapAttempts += 1
                        return online
                    }
                }

                func setOnline(_ value: Bool) {
                    lock.withLock { online = value }
                }

                func attempts() -> Int {
                    lock.withLock { bootstrapAttempts }
                }
            }

            let net = NetworkState()
            let store = Stage2TokenStore(initial: makeValidCredentials(userID: "u-offline-rec"))
            let transport = MockHTTPTransport { req in
                if req.url.path.hasSuffix("/v1/sync/bootstrap") {
                    if !net.attemptBootstrap() {
                        throw FairyAPIError.transportError("offline")
                    }
                    return HTTPResponse(statusCode: 200, body: bootstrapBody)
                }
                if req.url.path.hasSuffix("/v1/auth/me") {
                    return HTTPResponse(statusCode: 200, body: meBody)
                }
                return HTTPResponse(statusCode: 200, body: Data("{\"ok\":true,\"data\":{}}".utf8))
            }

            let session = AppSessionController(
                tokenStore: store,
                defaults: makeIsolatedDefaults(),
                cacheDirectory: tempDir,
                transport: transport,
                bindAppDelegateHooks: false
            )

            // Cold launch while offline
            await session.restoreSessionIfPossible()
            XCTAssertFalse(session.isAuthenticated)
            XCTAssertEqual(session.rootRoute, FairyRootRoute.auth)
            XCTAssertNotNil(try store.load())
            XCTAssertEqual(net.attempts(), 1)

            // Network recovers -> handleForegroundOrNetworkRecovery() auto-restores session
            net.setOnline(true)
            await session.handleForegroundOrNetworkRecovery()
            XCTAssertTrue(session.isAuthenticated)
            XCTAssertEqual(session.rootRoute, FairyRootRoute.main)
            XCTAssertEqual(session.currentUser?.id, "u-offline-rec")
            XCTAssertEqual(session.bots.map(\.id), ["bot-offline-1"])
            XCTAssertEqual(net.attempts(), 2)

            await session.logout()
        }

        // Logged-out session (no saved credentials) must NOT trigger network calls on recovery
        do {
            let tempDir = try makeTempDir()
            defer { try? FileManager.default.removeItem(at: tempDir) }

            final class CallCounter: @unchecked Sendable {
                private let lock = NSLock()
                var count = 0
                func inc() { lock.withLock { count += 1 } }
                func value() -> Int { lock.withLock { count } }
            }
            let counter = CallCounter()
            let transport = MockHTTPTransport { _ in
                counter.inc()
                return HTTPResponse(statusCode: 200, body: Data("{\"ok\":true,\"data\":{}}".utf8))
            }
            let session = AppSessionController(
                tokenStore: Stage2TokenStore(),
                defaults: makeIsolatedDefaults(),
                cacheDirectory: tempDir,
                transport: transport,
                bindAppDelegateHooks: false
            )
            await session.handleForegroundOrNetworkRecovery()
            XCTAssertEqual(counter.value(), 0)
            XCTAssertEqual(session.rootRoute, FairyRootRoute.auth)
        }
    }
}
