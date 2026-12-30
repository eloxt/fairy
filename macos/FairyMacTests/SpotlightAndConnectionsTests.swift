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
                    return HTTPResponse(
                        statusCode: 200,
                        headers: ["ETag": "\"v1-etag\"", "Content-Type": "image/png"],
                        body: pngData
                    )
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
        let cachedETag = await iconCache.cachedETag(for: iconPath)
        XCTAssertEqual(cachedETag, "\"v1-etag\"")

        // Quota enforcement: 1/1 personal MCP -> canAddPersonalMCP == false.
        XCTAssertEqual(vm.effectivePersonalCount, 1)
        XCTAssertFalse(vm.canAddPersonalMCP)

        // Second icon load sends If-None-Match and reuses disk image cleanly on HTTP 304.
        iconCache.clearMemoryCache()
        let client = try session.activeAPIClient()
        let revalidated = await iconCache.loadIcon(urlPath: iconPath, client: client)
        XCTAssertNotNil(revalidated)
        XCTAssertEqual(box.receivedIfNoneMatch, "\"v1-etag\"")

        // OAuth start sends client_platform="desktop" & return_scheme="fairy://oauth/callback".
        let authURL = try await vm.requestOAuthStartURL(appID: "google-workspace")
        XCTAssertEqual(authURL.host, "accounts.google.com")
        XCTAssertEqual(box.receivedStartBody?.clientPlatform, "desktop")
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
        await iconCache.waitForPendingDiskOperations()
        XCTAssertNil(iconCache.cachedImage(for: iconPath))
        XCTAssertFalse(FileManager.default.fileExists(atPath: iconCache.imageFileURL(for: iconPath).path))
    }

    // MARK: - 3. R2 P1-4: Raster Whitelist & In-Flight Logout Race Guard

    @MainActor
    func testConnectorIconCacheRejectsNonRasterAndGuardsLogoutInFlightRace() async throws {
        // Strict MIME + magic-bytes raster whitelist checks.
        let pngBytes = Data([0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00])
        let jpegBytes = Data([0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10])
        let webpBytes = Data([0x52, 0x49, 0x46, 0x46, 0x10, 0x00, 0x00, 0x00, 0x57, 0x45, 0x42, 0x50])
        let svgBytes = Data("<svg xmlns=\"http://www.w3.org/2000/svg\"></svg>".utf8)
        let htmlBytes = Data("<html><body>not an icon</body></html>".utf8)
        let pdfBytes = Data("%PDF-1.7\n".utf8)

        XCTAssertTrue(ConnectorIconValidator.isValidRaster(data: pngBytes, contentType: "image/png"))
        XCTAssertTrue(ConnectorIconValidator.isValidRaster(data: pngBytes, contentType: "image/png; charset=binary"))
        XCTAssertTrue(ConnectorIconValidator.isValidRaster(data: jpegBytes, contentType: "image/jpeg"))
        XCTAssertTrue(ConnectorIconValidator.isValidRaster(data: webpBytes, contentType: "image/webp"))

        XCTAssertFalse(ConnectorIconValidator.isValidRaster(data: svgBytes, contentType: "image/svg+xml"))
        XCTAssertFalse(ConnectorIconValidator.isValidRaster(data: svgBytes, contentType: "image/png"))
        XCTAssertFalse(ConnectorIconValidator.isValidRaster(data: htmlBytes, contentType: "text/html"))
        XCTAssertFalse(ConnectorIconValidator.isValidRaster(data: pdfBytes, contentType: "application/pdf"))
        XCTAssertFalse(ConnectorIconValidator.isValidRaster(data: jpegBytes, contentType: "image/png"))

        // Real valid 2x2 PNG bytes for in-flight logout race test.
        let pngImage = NSImage(size: NSSize(width: 2, height: 2))
        pngImage.lockFocus()
        NSColor.black.setFill()
        NSRect(x: 0, y: 0, width: 2, height: 2).fill()
        pngImage.unlockFocus()
        let tiff = try XCTUnwrap(pngImage.tiffRepresentation)
        let rep = try XCTUnwrap(NSBitmapImageRep(data: tiff))
        let validPNG = try XCTUnwrap(rep.representation(using: .png, properties: [:]))

        let tempDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-icon-r2-test-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempDir) }

        actor Gate {
            private var startedContinuation: CheckedContinuation<Void, Never>?
            private var releaseContinuation: CheckedContinuation<Void, Never>?
            private var didStart = false
            private var didRelease = false

            func markStartedAndWaitForRelease() async {
                didStart = true
                startedContinuation?.resume()
                startedContinuation = nil
                if !didRelease {
                    await withCheckedContinuation { (cont: CheckedContinuation<Void, Never>) in
                        releaseContinuation = cont
                    }
                }
            }

            func waitUntilStarted() async {
                if didStart { return }
                await withCheckedContinuation { (cont: CheckedContinuation<Void, Never>) in
                    startedContinuation = cont
                }
            }

            func release() {
                didRelease = true
                releaseContinuation?.resume()
                releaseContinuation = nil
            }
        }

        final class AsyncGateTransport: HTTPTransport, @unchecked Sendable {
            let gate: Gate
            let loginBody: Data
            let validPNG: Data
            let svgData: Data

            init(gate: Gate, loginBody: Data, validPNG: Data, svgData: Data) {
                self.gate = gate
                self.loginBody = loginBody
                self.validPNG = validPNG
                self.svgData = svgData
            }

            func send(_ request: HTTPRequest) async throws -> HTTPResponse {
                if request.url.path == "/v1/auth/login" {
                    return HTTPResponse(statusCode: 200, body: loginBody)
                }
                if request.url.path.contains("svg-app") {
                    return HTTPResponse(statusCode: 200, headers: ["Content-Type": "image/svg+xml"], body: svgData)
                }
                if request.url.path.contains("slow-app") {
                    await gate.markStartedAndWaitForRelease()
                    return HTTPResponse(
                        statusCode: 200,
                        headers: ["ETag": "\"slow-v1\"", "Content-Type": "image/png"],
                        body: validPNG
                    )
                }
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
            }

            func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
                HTTPResponse(statusCode: 200, body: Data())
            }

            func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
                HTTPStreamResponse(statusCode: 200, headers: [:], chunks: AsyncThrowingStream { $0.finish() })
            }
        }

        let suite = "com.eloxt.fairy.tests.icon.r2.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        let now = Date()
        let user = UserDTO(
            id: "u-icon-r2",
            email: "icon@fairy.test",
            nickname: "Icon Tester",
            role: .user,
            status: .active,
            tokenVersion: 1,
            createdAt: now,
            updatedAt: now
        )
        let loginBody = try FairyJSON.encoder.encode(
            APIResponse(
                data: AuthResponse(
                    accessToken: "acc-icon",
                    accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-icon",
                    refreshExpiresAt: now.addingTimeInterval(86400),
                    user: user
                ),
                error: nil
            )
        )

        let gate = Gate()
        let transport = AsyncGateTransport(gate: gate, loginBody: loginBody, validPNG: validPNG, svgData: svgBytes)
        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self)),
            transport: transport,
            connectorIconsCacheDirectory: tempDir,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        try await session.login(email: "icon@fairy.test", password: "password123")
        let client = try session.activeAPIClient()
        let cache = session.connectorIconCache

        // SVG response is rejected without populating memory or disk.
        let svgPath = "/v1/connectors/oauth-apps/svg-app/icon"
        let svgImg = await cache.loadIcon(urlPath: svgPath, client: client)
        XCTAssertNil(svgImg)
        XCTAssertNil(cache.cachedImage(for: svgPath))
        XCTAssertFalse(FileManager.default.fileExists(atPath: cache.imageFileURL(for: svgPath).path))

        // In-flight loadIcon interrupted by clearAll() must NEVER write back to memory or disk.
        let slowPath = "/v1/connectors/oauth-apps/slow-app/icon"
        let loadTask = Task { @MainActor in
            await cache.loadIcon(urlPath: slowPath, client: client)
        }
        await gate.waitUntilStarted()
        cache.clearAll()
        await gate.release()
        let staleResult = await loadTask.value
        await cache.waitForPendingDiskOperations()

        XCTAssertNil(staleResult, "In-flight icon fetch started before clearAll() must be discarded")
        XCTAssertNil(cache.cachedImage(for: slowPath))
        XCTAssertFalse(FileManager.default.fileExists(atPath: cache.imageFileURL(for: slowPath).path))
    }

    // MARK: - 4. R2 P1-5: Spotlight Out-of-Order Race Guard & Reused Panel Shortcuts

    @MainActor
    func testSpotlightOutOfOrderRaceGuardAndPanelReuseKeyEquivalents() async throws {
        actor SearchGate {
            private var alphaStarted: CheckedContinuation<Void, Never>?
            private var alphaRelease: CheckedContinuation<Void, Never>?
            private var betaStarted: CheckedContinuation<Void, Never>?
            private var betaRelease: CheckedContinuation<Void, Never>?
            private var didAlphaStart = false
            private var didAlphaRelease = false
            private var didBetaStart = false
            private var didBetaRelease = false

            func waitAlpha() async {
                didAlphaStart = true
                alphaStarted?.resume()
                alphaStarted = nil
                if !didAlphaRelease {
                    await withCheckedContinuation { alphaRelease = $0 }
                }
            }

            func waitUntilAlphaStarted() async {
                if didAlphaStart { return }
                await withCheckedContinuation { alphaStarted = $0 }
            }

            func releaseAlpha() {
                didAlphaRelease = true
                alphaRelease?.resume()
                alphaRelease = nil
            }

            func waitBeta() async {
                didBetaStart = true
                betaStarted?.resume()
                betaStarted = nil
                if !didBetaRelease {
                    await withCheckedContinuation { betaRelease = $0 }
                }
            }

            func waitUntilBetaStarted() async {
                if didBetaStart { return }
                await withCheckedContinuation { betaStarted = $0 }
            }

            func releaseBeta() {
                didBetaRelease = true
                betaRelease?.resume()
                betaRelease = nil
            }
        }

        let now = Date()
        let alphaResp = try FairyJSON.encoder.encode(
            APIResponse(
                data: SearchMessagesResponse(
                    query: "alpha",
                    hits: [
                        MessageSearchHitDTO(
                            message: MessageDTO(
                                id: "msg-alpha",
                                botID: "bot-1",
                                userID: "u-modal-1",
                                seq: 1,
                                role: .assistant,
                                content: "Stale alpha result",
                                status: .completed,
                                createdAt: now,
                                updatedAt: now
                            ),
                            botName: "Fairy",
                            snippet: "Stale alpha result"
                        )
                    ]
                ),
                error: nil
            )
        )
        let betaResp = try FairyJSON.encoder.encode(
            APIResponse(
                data: SearchMessagesResponse(
                    query: "beta",
                    hits: [
                        MessageSearchHitDTO(
                            message: MessageDTO(
                                id: "msg-beta",
                                botID: "bot-1",
                                userID: "u-modal-1",
                                seq: 2,
                                role: .assistant,
                                content: "Fresh beta result",
                                status: .completed,
                                createdAt: now,
                                updatedAt: now
                            ),
                            botName: "Fairy",
                            snippet: "Fresh beta result"
                        )
                    ]
                ),
                error: nil
            )
        )

        final class AsyncSearchTransport: HTTPTransport, @unchecked Sendable {
            let gate: SearchGate
            let loginBody: Data
            let alphaBody: Data
            let betaBody: Data

            init(gate: SearchGate, loginBody: Data, alphaBody: Data, betaBody: Data) {
                self.gate = gate
                self.loginBody = loginBody
                self.alphaBody = alphaBody
                self.betaBody = betaBody
            }

            func send(_ request: HTTPRequest) async throws -> HTTPResponse {
                if request.url.path == "/v1/auth/login" {
                    return HTTPResponse(statusCode: 200, body: loginBody)
                }
                if request.url.path == "/v1/search/messages" {
                    let q = URLComponents(url: request.url, resolvingAgainstBaseURL: false)?
                        .queryItems?.first(where: { $0.name == "q" })?.value
                    if q == "alpha" {
                        await gate.waitAlpha()
                        return HTTPResponse(statusCode: 200, body: alphaBody)
                    }
                    if q == "beta" {
                        await gate.waitBeta()
                        return HTTPResponse(statusCode: 200, body: betaBody)
                    }
                }
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
            }

            func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
                HTTPResponse(statusCode: 200, body: Data())
            }

            func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
                HTTPStreamResponse(statusCode: 200, headers: [:], chunks: AsyncThrowingStream { $0.finish() })
            }
        }

        let suite = "com.eloxt.fairy.tests.spotlight.r2.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        let user = UserDTO(
            id: "u-modal-1",
            email: "modal@fairy.test",
            nickname: "Modal Tester",
            role: .user,
            status: .active,
            tokenVersion: 1,
            createdAt: now,
            updatedAt: now
        )
        let loginBody = try FairyJSON.encoder.encode(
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
        let gate = SearchGate()
        let transport = AsyncSearchTransport(gate: gate, loginBody: loginBody, alphaBody: alphaResp, betaBody: betaResp)
        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self)),
            transport: transport,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        try await session.login(email: "modal@fairy.test", password: "password123")

        let workspace = WorkspaceStore(session: session)
        let bot = BotDTO(id: "bot-1", userID: "u-modal-1", name: "Fairy", isDefault: true, createdAt: now, updatedAt: now)
        workspace.seedForPreviewOrTest(bots: [bot], selectedBotID: bot.id)

        let engine = SpotlightSearchEngine(session: session, workspace: workspace, debounceNanoseconds: 0)

        // Start slow search A ("alpha"), then start newer search B ("beta") while A is still in flight.
        engine.updateQuery("alpha")
        await gate.waitUntilAlphaStarted()

        engine.updateQuery("beta")
        await gate.waitUntilBetaStarted()

        // Release stale A FIRST while B is still running: A must NOT overwrite hits or clear isSearchingMessages!
        await gate.releaseAlpha()
        try await Task.sleep(nanoseconds: 30_000_000)
        XCTAssertTrue(engine.isSearchingMessages, "Stale search A finishing must not clear loading state of newer search B")
        XCTAssertTrue(engine.messageHits.isEmpty, "Stale search A must not populate messageHits")

        // Now release B -> B populates hits and clears isSearchingMessages cleanly.
        await gate.releaseBeta()
        for _ in 0..<40 where engine.isSearchingMessages {
            try await Task.sleep(nanoseconds: 10_000_000)
        }
        XCTAssertFalse(engine.isSearchingMessages)
        XCTAssertEqual(engine.messageHits.map(\.message.id), ["msg-beta"])

        // Reused SpotlightSearchPanel handles Cmd+1 and Esc at the panel level even on 2nd open.
        let panelController = SpotlightSearchPanel(session: session, workspace: workspace)
        var selectedBotID: String?
        panelController.onSelectBot = { selectedBotID = $0 }

        panelController.present(relativeTo: nil)
        panelController.dismiss()
        panelController.present(relativeTo: nil)

        let cmd1Event = try XCTUnwrap(
            NSEvent.keyEvent(
                with: .keyDown,
                location: .zero,
                modifierFlags: [.command],
                timestamp: 0,
                windowNumber: panelController.window?.windowNumber ?? 0,
                context: nil,
                characters: "1",
                charactersIgnoringModifiers: "1",
                isARepeat: false,
                keyCode: 18
            )
        )
        let handled = panelController.window?.performKeyEquivalent(with: cmd1Event) ?? false
        XCTAssertTrue(handled, "SpotlightFloatingPanel must handle Cmd+1 on reused open")
        XCTAssertEqual(selectedBotID, "bot-1")

        // Panel-level Esc (cancelOperation) dismisses cleanly.
        panelController.present(relativeTo: nil)
        panelController.window?.cancelOperation(nil)
        XCTAssertFalse(panelController.window?.isVisible ?? true)
    }
}
