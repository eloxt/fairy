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
}
