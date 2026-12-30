import AppKit
import FairyCore
import Foundation
import XCTest
@testable import Fairy

final class SpotlightAndConnectionsTests: XCTestCase {
    private final class MockTransport: HTTPTransport, @unchecked Sendable {
        private let lock = NSLock()
        private let handler: @Sendable (HTTPRequest) throws -> HTTPResponse
        private var recordedRequests: [HTTPRequest] = []

        init(handler: @escaping @Sendable (HTTPRequest) throws -> HTTPResponse) {
            self.handler = handler
        }

        var requests: [HTTPRequest] {
            lock.withLock { recordedRequests }
        }

        func send(_ request: HTTPRequest) async throws -> HTTPResponse {
            lock.withLock { recordedRequests.append(request) }
            return try handler(request)
        }

        func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
            HTTPResponse(statusCode: 200, body: Data())
        }

        func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
            HTTPStreamResponse(statusCode: 200, headers: [:], chunks: AsyncThrowingStream { $0.finish() })
        }
    }

    @MainActor
    private func makeSession(
        role: UserRole = .user,
        iconCacheDirectory: URL? = nil,
        handler: @escaping @Sendable (HTTPRequest) throws -> HTTPResponse
    ) async throws -> (AppSessionController, MockTransport, String) {
        let suite = "com.eloxt.fairy.tests.modals.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        let now = Date()
        let user = UserDTO(
            id: "u-modal-1",
            email: "modal@fairy.test",
            nickname: "Modal Tester",
            role: role,
            status: .active,
            tokenVersion: 1,
            createdAt: now,
            updatedAt: now
        )
        let loginData = try FairyJSON.encoder.encode(
            APIResponse(
                data: AuthResponse(
                    accessToken: "acc-modal",
                    accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-modal",
                    refreshExpiresAt: now.addingTimeInterval(86400),
                    user: user
                ),
                error: nil
            )
        )
        let transport = MockTransport { req in
            if req.url.path == "/v1/auth/login" {
                return HTTPResponse(statusCode: 200, body: loginData)
            }
            return try handler(req)
        }
        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self)),
            transport: transport,
            connectorIconsCacheDirectory: iconCacheDirectory,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        try await session.login(email: "modal@fairy.test", password: "password123")
        return (session, transport, suite)
    }

    // MARK: - 1. Spotlight Layout, Empty State, Debounced Message Search & Cmd+1..9

    @MainActor
    func testSpotlightLayoutEmptyStateFuzzyMatchDebouncedSearchAndQuickSelect() async throws {
        // Layout: 16% from top, min(620, winW - 32) wide.
        let screen = CGRect(x: 0, y: 0, width: 1600, height: 1000)
        let hostWide = CGRect(x: 100, y: 100, width: 1200, height: 800)
        let widePanel = SpotlightPanelLayout.panelFrame(relativeTo: hostWide, screenVisibleFrame: screen)
        XCTAssertEqual(widePanel.width, 620)
        XCTAssertEqual(widePanel.height, 500)
        XCTAssertEqual(widePanel.maxY, hostWide.maxY - floor(hostWide.height * 0.16), accuracy: 1.0)

        let hostNarrow = CGRect(x: 100, y: 100, width: 520, height: 700)
        let narrowPanel = SpotlightPanelLayout.panelFrame(relativeTo: hostNarrow, screenVisibleFrame: screen)
        XCTAssertEqual(narrowPanel.width, 488)

        let now = Date()
        let hitMessage = MessageDTO(
            id: "msg-hit-1",
            botID: "bot-design",
            userID: "u-modal-1",
            seq: 42,
            role: .assistant,
            content: "**Roadmap** milestone `v4.0` ready",
            status: .completed,
            createdAt: now,
            updatedAt: now
        )
        let searchRespData = try FairyJSON.encoder.encode(
            APIResponse(
                data: SearchMessagesResponse(
                    query: "Roadmap",
                    hits: [
                        MessageSearchHitDTO(
                            message: hitMessage,
                            botName: "Design Critic",
                            snippet: "Roadmap milestone v4.0 ready"
                        )
                    ]
                ),
                error: nil
            )
        )

        let (session, transport, suite) = try await makeSession(role: .admin) { req in
            if req.url.path == "/v1/search/messages" {
                return HTTPResponse(statusCode: 200, body: searchRespData)
            }
            return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        let workspace = WorkspaceStore(session: session)
        let bot1 = BotDTO(id: "bot-fairy", userID: "u-modal-1", name: "Fairy", isDefault: true, createdAt: now, updatedAt: now)
        let bot2 = BotDTO(id: "bot-design", userID: "u-modal-1", name: "Design Critic", createdAt: now, updatedAt: now)
        workspace.seedForPreviewOrTest(bots: [bot1, bot2], selectedBotID: bot1.id)

        let engine = SpotlightSearchEngine(
            session: session,
            workspace: workspace,
            debounceNanoseconds: 20_000_000
        )

        // Empty state shows recent bots + all 4 admin quick actions (including Admin Console).
        XCTAssertEqual(engine.botMatches.count, 2)
        let expectedActions: [SpotlightQuickActionKind] = [.newAssistant, .openConnections, .openSettings, .openAdminConsole]
        XCTAssertEqual(engine.quickActions, expectedActions)

        // Keyboard navigation wraps and Cmd+1..9 indexes flattenedItems cleanly.
        engine.moveSelection(delta: 1)
        XCTAssertEqual(engine.selectedIndex, 1)
        XCTAssertEqual(engine.itemForQuickSelectDigit(1), engine.flattenedItems.first)
        XCTAssertNil(engine.itemForQuickSelectDigit(0))
        XCTAssertNil(engine.itemForQuickSelectDigit(10))

        // Typing query triggers debounced remote `/v1/search/messages`.
        engine.updateQuery("Roadmap")
        for _ in 0..<40 where engine.isSearchingMessages {
            try await Task.sleep(nanoseconds: 10_000_000)
        }
        XCTAssertTrue(transport.requests.contains(where: { $0.url.path == "/v1/search/messages" }))
        XCTAssertEqual(engine.messageHits.count, 1)
        XCTAssertEqual(engine.messageHits.first?.message.seq, 42)
        XCTAssertEqual(PreviewMarkdownStripper.strip(engine.messageHits.first?.message.content ?? ""), "Roadmap milestone v4.0 ready")
    }

    // MARK: - 2. Connections Modal Lazy Load, OAuth macOS Callback, Quota & ETag 304 Disk Cache

    @MainActor
    func testConnectionsModalLazyLoadOAuthCallbackPersonalQuotaAndETagDiskCache() async throws {
        // Create a valid 1x1 PNG icon payload.
        let pngImage = NSImage(size: NSSize(width: 2, height: 2))
        pngImage.lockFocus()
        NSColor.black.setFill()
        NSRect(x: 0, y: 0, width: 2, height: 2).fill()
        pngImage.unlockFocus()
        let tiff = try XCTUnwrap(pngImage.tiffRepresentation)
        let rep = try XCTUnwrap(NSBitmapImageRep(data: tiff))
        let pngData = try XCTUnwrap(rep.representation(using: .png, properties: [:]))

        let tempDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-icon-cache-test-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let iconPath = "/v1/connectors/oauth-apps/google-workspace/icon?v=1"
        let overviewResp = Data("""
        {
          "data": {
            "oauth_connectors": [
              {
                "app_id": "google-workspace",
                "source_key": "google_workspace",
                "name": "Google Workspace",
                "description": "",
                "icon": "globe",
                "color": "graphite",
                "icon_url": "\(iconPath)",
                "allow_private_ip": false,
                "force_read_only": false,
                "status": "not_connected",
                "tool_count": 0
              }
            ],
            "shared_mcp_servers": [],
            "personal_mcp_servers": [
              {
                "id": "mcp-1",
                "scope": "personal",
                "name": "Linear",
                "description": "",
                "endpoint_url": "https://mcp.linear.app",
                "transport": "streamable_http",
                "allow_private_ip": false,
                "auth_type": "bearer",
                "has_auth_secret": true,
                "force_read_only": false,
                "is_enabled": true,
                "tool_count": 12,
                "created_at": "2026-12-30T10:00:00Z",
                "updated_at": "2026-12-30T10:00:00Z"
              }
            ],
            "personal_policy": {
              "allow_personal_mcp": true,
              "max_per_user": 1
            },
            "total_personal_mcp_count": 1
          }
        }
        """.utf8)
        let oauthStartResp = Data("""
        {
          "data": {
            "app_id": "google-workspace",
            "authorize_url": "https://accounts.google.com/o/oauth2/auth?state=xyz",
            "expires_at": "2026-12-30T11:00:00Z",
            "allow_private_ip": false
          }
        }
        """.utf8)

        final class FlagBox: @unchecked Sendable {
            private let lock = NSLock()
            var receivedIfNoneMatch: String?
            var receivedStartBody: StartOAuthRequest?
            var iconFetchCount: Int = 0
            func recordStart(_ req: StartOAuthRequest) { lock.lock(); receivedStartBody = req; lock.unlock() }
            func recordIcon(_ etag: String?) -> Int {
                lock.lock()
                defer { lock.unlock() }
                iconFetchCount += 1
                receivedIfNoneMatch = etag
                return iconFetchCount
            }
        }
        let box = FlagBox()

        let (session, transport, suite) = try await makeSession(iconCacheDirectory: tempDir) { req in
            if req.url.path == "/v1/connections", req.method == "GET" {
                return HTTPResponse(statusCode: 200, body: overviewResp)
            }
            if req.url.path == "/v1/connectors/oauth-apps/google-workspace/icon" {
                let count = box.recordIcon(req.headers["If-None-Match"])
                if count == 1 {
                    return HTTPResponse(statusCode: 200, headers: ["ETag": "\"v1-etag\""], body: pngData)
                }
                return HTTPResponse(statusCode: 304, headers: ["ETag": "\"v1-etag\""], body: Data())
            }
            if req.url.path == "/v1/connectors/oauth/google-workspace/start", req.method == "POST" {
                if let body = req.body, let parsed = try? FairyJSON.decoder.decode(StartOAuthRequest.self, from: body) {
                    box.recordStart(parsed)
                }
                return HTTPResponse(statusCode: 200, body: oauthStartResp)
            }
            return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }
        let iconCache = session.connectorIconCache

        // Strict lazy load: instantiating ConnectionsModalViewModel does NOT call GET /v1/connections.
        let vm = ConnectionsModalViewModel(session: session)
        XCTAssertFalse(vm.hasLoadedOnce)
        XCTAssertFalse(transport.requests.contains(where: { $0.url.path == "/v1/connections" }))

        // Opening modal triggers loadOverview() -> fetches connections & populates ETag disk icon cache.
        await vm.loadOverview()
        XCTAssertTrue(vm.hasLoadedOnce)
        XCTAssertEqual(vm.oauthConnectors.count, 1)
        XCTAssertNotNil(vm.iconImagesByAppID["google-workspace"])
        XCTAssertEqual(iconCache.cachedETag(for: iconPath), "\"v1-etag\"")

        // Quota enforcement: 1/1 personal MCP -> canAddPersonalMCP == false.
        XCTAssertEqual(vm.effectivePersonalCount, 1)
        XCTAssertFalse(vm.canAddPersonalMCP)

        // Second icon load sends If-None-Match and reuses disk image cleanly on HTTP 304.
        iconCache.clearMemoryCache()
        let client = try session.activeAPIClient()
        let revalidated = await iconCache.loadIcon(urlPath: iconPath, client: client)
        XCTAssertNotNil(revalidated)
        XCTAssertEqual(box.receivedIfNoneMatch, "\"v1-etag\"")

        // OAuth start sends client_platform="macos" & return_scheme="fairy://oauth/callback".
        let authURL = try await vm.requestOAuthStartURL(appID: "google-workspace")
        XCTAssertEqual(authURL.host, "accounts.google.com")
        XCTAssertEqual(box.receivedStartBody?.clientPlatform, "macos")
        XCTAssertEqual(box.receivedStartBody?.returnScheme, "fairy://oauth/callback")

        // OAuth callback parser handles success, error, and invalid URLs cleanly.
        let okRes = await vm.processOAuthCallback(url: URL(string: "fairy://oauth/callback?status=success&app_id=google-workspace")!)
        XCTAssertEqual(okRes?.status, OAuthCallbackStatus.success)
        XCTAssertEqual(okRes?.appID, "google-workspace")
        XCTAssertNil(vm.errorMessage)

        let errRes = await vm.processOAuthCallback(url: URL(string: "fairy://oauth/callback?status=error&app_id=google-workspace&error_code=oauth_denied")!)
        XCTAssertEqual(errRes?.status, OAuthCallbackStatus.error)
        XCTAssertEqual(errRes?.errorCode, "oauth_denied")
        XCTAssertNotNil(vm.errorMessage)

        let invalidRes = await vm.processOAuthCallback(url: URL(string: "https://evil.example/callback?status=success")!)
        XCTAssertNil(invalidRes)

        // Logout strictly clears connector icon disk cache to prevent cross-account leakage.
        await session.logout()
        XCTAssertNil(iconCache.cachedImage(for: iconPath))
        XCTAssertFalse(FileManager.default.fileExists(atPath: iconCache.imageFileURL(for: iconPath).path))
    }
}
