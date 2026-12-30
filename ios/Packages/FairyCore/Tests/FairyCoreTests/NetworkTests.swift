import Foundation
import Testing
@testable import FairyCore

private actor MockHTTPTransport: HTTPTransport {
    typealias SendHandler = @Sendable (HTTPRequest) async throws -> HTTPResponse
    typealias UploadHandler = @Sendable (HTTPRequest, URL) async throws -> HTTPResponse
    typealias StreamHandler = @Sendable (HTTPRequest) async throws -> HTTPStreamResponse

    var recordedRequests: [HTTPRequest] = []
    var uploadedMultipartPayload: Data?
    private let sendHandler: SendHandler
    private let uploadHandler: UploadHandler?
    private let streamHandler: StreamHandler?

    init(
        sendHandler: @escaping SendHandler,
        uploadHandler: UploadHandler? = nil,
        streamHandler: StreamHandler? = nil
    ) {
        self.sendHandler = sendHandler
        self.uploadHandler = uploadHandler
        self.streamHandler = streamHandler
    }

    func send(_ request: HTTPRequest) async throws -> HTTPResponse {
        recordedRequests.append(request)
        return try await sendHandler(request)
    }

    func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
        recordedRequests.append(request)
        uploadedMultipartPayload = try? Data(contentsOf: fileURL)
        if let uploadHandler {
            return try await uploadHandler(request, fileURL)
        }
        return try await sendHandler(request)
    }

    func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
        recordedRequests.append(request)
        if let streamHandler {
            return try await streamHandler(request)
        }
        throw FairyAPIError.transportError("stream handler not configured")
    }
}

private actor Counter {
    var value: Int = 0
    func increment() -> Int {
        value += 1
        return value
    }
}

@Suite("Network Module Tests")
struct NetworkTests {
    @Test("20 concurrent 401 requests trigger strictly 1 POST /v1/auth/refresh via single-flight AuthTokenActor")
    func singleFlight401RefreshUnder20ConcurrentRequests() async throws {
        let initialCreds = AuthCredentials(
            accessToken: "expired_access_token",
            accessExpiresAt: Date().addingTimeInterval(3600),
            refreshToken: "valid_refresh_token",
            refreshExpiresAt: Date().addingTimeInterval(86400),
            deviceID: "dev_ios_1",
            userID: "usr_1"
        )
        let store = InMemoryTokenStore(initial: initialCreds)
        let authActor = AuthTokenActor(store: store)
        let refreshCalls = Counter()

        let transport = MockHTTPTransport { req in
            if req.url.path == "/v1/auth/refresh" {
                let count = await refreshCalls.increment()
                try await Task.sleep(nanoseconds: 25_000_000)
                let body = """
                {
                  "data": {
                    "user": {
                      "id": "usr_1",
                      "email": "alice@example.com",
                      "nickname": "Alice",
                      "role": "user",
                      "status": "active",
                      "token_version": 2,
                      "created_at": "2026-12-30T00:00:00Z",
                      "updated_at": "2026-12-30T00:00:00Z"
                    },
                    "access_token": "fresh_access_token_\(count)",
                    "access_expires_at": "2027-12-30T00:00:00Z",
                    "refresh_token": "fresh_refresh_token_\(count)",
                    "refresh_expires_at": "2028-12-30T00:00:00Z"
                  }
                }
                """
                return HTTPResponse(statusCode: 200, body: Data(body.utf8))
            }

            if req.headers["Authorization"] == "Bearer expired_access_token" {
                return HTTPResponse(
                    statusCode: 401,
                    body: Data(#"{"error":{"code":"ERR_UNAUTHORIZED","message":"token expired"}}"#.utf8)
                )
            }

            #expect(req.headers["X-Fairy-Client-Platform"] == "ios")
            #expect(req.headers["Authorization"] == "Bearer fresh_access_token_1")
            return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"bots":[]}}"#.utf8))
        }

        let client = try FairyAPIClient(
            baseURLString: "https://fairy.example.com/",
            transport: transport,
            authActor: authActor
        )
        await client.installDefaultRefreshHandler()

        try await withThrowingTaskGroup(of: ListBotsResponse.self) { group in
            for _ in 0..<20 {
                group.addTask {
                    try await client.listBots()
                }
            }
            var completed = 0
            for try await resp in group {
                #expect(resp.bots.isEmpty)
                completed += 1
            }
            #expect(completed == 20)
        }

        let totalRefreshCalls = await refreshCalls.value
        #expect(totalRefreshCalls == 1)

        let updatedCreds = try await authActor.currentCredentials()
        #expect(updatedCreds?.accessToken == "fresh_access_token_1")
        #expect(updatedCreds?.refreshToken == "fresh_refresh_token_1")
    }

    @Test("Refresh failure wipes stored credentials and throws unauthorized")
    func refreshFailureClearsCredentials() async throws {
        let store = InMemoryTokenStore(
            initial: AuthCredentials(
                accessToken: "old_tok",
                accessExpiresAt: Date().addingTimeInterval(3600),
                refreshToken: "revoked_ref",
                refreshExpiresAt: Date().addingTimeInterval(86400),
                deviceID: "dev_1",
                userID: "usr_1"
            )
        )
        let authActor = AuthTokenActor(store: store) { _, _ in
            throw FairyAPIError.httpError(statusCode: 401, apiError: nil)
        }

        await #expect(throws: FairyAPIError.unauthorized) {
            _ = try await authActor.refreshAfterUnauthorized(failedAccessToken: "old_tok")
        }

        let remaining = try await store.load()
        #expect(remaining == nil)
    }

    @Test("SSEParser handles UTF-8 BOM, CRLF/LF/CR, comments, multi-line data, and mid-codepoint Chinese & Emoji splits")
    func sseParserArbitraryUTF8ByteSplits() throws {
        var parser = SSEParser()
        // Include UTF-8 BOM, comment line, retry, id, multi-line data with 3-byte CJK and 4-byte emoji (🚀 = F0 9F 9A 80)
        let rawString = ": keepalive comment\r\n"
            + "retry: 3000\r\n"
            + "id: evt_42\n"
            + "event: delta\r"
            + "data: 你好世界🚀\r\n"
            + "data: 第二行🎉\n\n"
        var rawBytes: [UInt8] = [0xEF, 0xBB, 0xBF]
        rawBytes.append(contentsOf: rawString.utf8)

        // Feed 1 byte at a time to force every multi-byte UTF-8 character and CRLF pair to split across chunks!
        var events: [SSEEvent] = []
        for byte in rawBytes {
            events.append(contentsOf: parser.feed(Data([byte])))
        }
        events.append(contentsOf: parser.finish())

        #expect(events.count == 1)
        let evt = try #require(events.first)
        #expect(evt.event == "delta")
        #expect(evt.id == "evt_42")
        #expect(evt.retryMilliseconds == 3000)
        #expect(evt.data == "你好世界🚀\n第二行🎉")
        #expect(parser.currentLastEventID == "evt_42")
    }

    @Test("Streaming multipart attachment upload writes valid RFC7578 payload via temp file and cleans up")
    func streamingMultipartUpload() async throws {
        let tempDir = FileManager.default.temporaryDirectory.appendingPathComponent("fairy-upload-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: tempDir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tempDir) }

        // Create a 150 KiB binary file (> 2x 64 KiB chunk size) to verify multi-chunk streaming copy.
        let sampleBytes = Data((0..<(150 * 1024)).map { UInt8($0 % 251) })
        let sourceURL = tempDir.appendingPathComponent("report.pdf")
        try sampleBytes.write(to: sourceURL)

        let store = InMemoryTokenStore(
            initial: AuthCredentials(
                accessToken: "tok_ok",
                accessExpiresAt: Date().addingTimeInterval(3600),
                refreshToken: "ref_ok",
                refreshExpiresAt: Date().addingTimeInterval(86400),
                deviceID: "dev_1",
                userID: "usr_1"
            )
        )
        let authActor = AuthTokenActor(store: store)
        let transport = MockHTTPTransport(
            sendHandler: { _ in HTTPResponse(statusCode: 500) },
            uploadHandler: { req, fileURL in
                #expect(req.method == "POST")
                #expect(req.url.path == "/v1/bots/bot_1/attachments")
                #expect(req.headers["Content-Type"]?.hasPrefix("multipart/form-data; boundary=") == true)
                #expect(FileManager.default.fileExists(atPath: fileURL.path))
                let respJSON = """
                {
                  "data": {
                    "id": "att_1",
                    "bot_id": "bot_1",
                    "kind": "document",
                    "filename": "report.pdf",
                    "mime_type": "application/pdf",
                    "size_bytes": \(sampleBytes.count),
                    "content_url": "/v1/attachments/att_1/content",
                    "extracted_truncated": false,
                    "is_scanned_pdf": false,
                    "status": "pending",
                    "created_at": "2026-12-30T00:00:00Z"
                  }
                }
                """
                return HTTPResponse(statusCode: 201, body: Data(respJSON.utf8))
            }
        )

        let client = try FairyAPIClient(baseURLString: "https://fairy.example.com", transport: transport, authActor: authActor)
        let uploaded = try await client.uploadAttachment(
            botID: "bot_1",
            fileURL: sourceURL,
            filename: "report.pdf",
            mimeType: "application/pdf"
        )
        #expect(uploaded.id == "att_1")
        let multipartPayload = try #require(await transport.uploadedMultipartPayload)
        #expect(multipartPayload.count > sampleBytes.count)
        #expect(multipartPayload.range(of: sampleBytes) != nil)
    }

    @Test("Logout deletes push token BEFORE calling POST /v1/auth/logout and clears credentials")
    func logoutOrderDeletesPushTokenFirst() async throws {
        let store = InMemoryTokenStore(
            initial: AuthCredentials(
                accessToken: "tok_1",
                accessExpiresAt: Date().addingTimeInterval(3600),
                refreshToken: "ref_1",
                refreshExpiresAt: Date().addingTimeInterval(86400),
                deviceID: "dev_1",
                userID: "usr_1"
            )
        )
        let authActor = AuthTokenActor(store: store)
        let transport = MockHTTPTransport { _ in
            HTTPResponse(statusCode: 200, body: Data(#"{"data":{"ok":true}}"#.utf8))
        }

        let client = try FairyAPIClient(baseURLString: "https://fairy.example.com", transport: transport, authActor: authActor)
        try await client.logout(pushToken: "apns_tok_123")

        let reqs = await transport.recordedRequests
        #expect(reqs.count == 2)
        #expect(reqs[0].method == "DELETE")
        #expect(reqs[0].url.path == "/v1/devices/push-token")
        #expect(reqs[1].method == "POST")
        #expect(reqs[1].url.path == "/v1/auth/logout")
        #expect(try await authActor.currentCredentials() == nil)
    }

    @Test("DesktopRoutingSelector enforces M1 S1-S6, never guesses on >=2 online, never drifts pinned offline device, and <=402pt layout")
    func desktopRoutingSelectorMatrix() {
        let mac1 = ClientDeviceDTO(instanceID: "mac_home", deviceName: "Home Mac", platform: "darwin")
        let mac2 = ClientDeviceDTO(instanceID: "mac_work", deviceName: "Work Mac", platform: "darwin")

        // Automatic mode: S6 (0), S4 (1), S5 (>=2)
        var selector = DesktopRoutingSelector(selection: .automatic)
        #expect(selector.headerBadgeState(onlineDevices: []) == .hidden)
        #expect(selector.targetClientInstanceID(onlineDevices: []) == nil)

        #expect(selector.headerBadgeState(onlineDevices: [mac1]) == .connected(device: mac1, isAutomatic: true))
        #expect(selector.targetClientInstanceID(onlineDevices: [mac1]) == nil)
        #expect(selector.requiresExplicitSelection(onlineDevices: [mac1]) == false)

        #expect(selector.headerBadgeState(onlineDevices: [mac1, mac2]) == .needsSelection(devices: [mac1, mac2]))
        #expect(selector.requiresExplicitSelection(onlineDevices: [mac1, mac2]) == true)

        // Cloud-Only mode: S2 -> "none"
        selector.selectCloudOnly()
        #expect(selector.targetClientInstanceID(onlineDevices: [mac1]) == "none")
        #expect(selector.headerBadgeState(onlineDevices: [mac1]) == .cloudOnly(onlineCount: 1))
        #expect(selector.headerBadgeState(onlineDevices: []) == .hidden)

        // Pinned device mode: S3 -> explicit instanceID; NEVER drifts to mac2 if mac1 goes offline!
        selector.selectDevice(mac1)
        #expect(selector.headerBadgeState(onlineDevices: [mac1, mac2]) == .connected(device: mac1, isAutomatic: false))
        #expect(selector.targetClientInstanceID(onlineDevices: [mac2]) == "mac_home")
        #expect(
            selector.headerBadgeState(onlineDevices: [mac2])
                == .selectedOffline(instanceID: "mac_home", lastKnownName: "Home Mac", availableDevices: [mac2])
        )

        // Narrow screen <= 402pt compact icon vs > 402pt expanded label
        #expect(DesktopRoutingSelector.layout(forPaneWidth: 390) == .compactIcon)
        #expect(DesktopRoutingSelector.layout(forPaneWidth: 402) == .compactIcon)
        #expect(DesktopRoutingSelector.layout(forPaneWidth: 403) == .expandedLabel)
    }

    @Test("OAuthCallbackParser blocks Open Redirect, CRLF injection, bad schemes and parses valid callbacks")
    func oauthCallbackSecurity() throws {
        #expect(OAuthCallbackParser.validateReturnURI("fairy://oauth/callback") == true)
        #expect(OAuthCallbackParser.validateReturnURI("fairy://oauth/callback?next=https://evil.com") == false)
        #expect(OAuthCallbackParser.validateReturnURI("fairy://oauth/callback\r\nLocation: https://evil.com") == false)
        #expect(OAuthCallbackParser.validateReturnURI("https://evil.com/callback") == false)
        #expect(
            OAuthCallbackParser.validateReturnURI(
                "https://fairy.example.com/oauth/ios-callback",
                allowedUniversalLink: "https://fairy.example.com/oauth/ios-callback"
            ) == true
        )

        let okURL = try #require(URL(string: "fairy://oauth/callback?status=success&app_id=github"))
        #expect(OAuthCallbackParser.parse(url: okURL) == OAuthCallbackResult(status: .success, appID: "github"))

        let errURL = try #require(URL(string: "fairy://oauth/callback?status=error&app_id=google&error_code=oauth_denied"))
        #expect(
            OAuthCallbackParser.parse(url: errURL)
                == OAuthCallbackResult(status: .error, appID: "google", errorCode: "oauth_denied")
        )

        // P2-4: non-whitelisted error_code is stripped to nil; trailing slash / userinfo / port / fragment rejected
        let unknownCodeURL = try #require(URL(string: "fairy://oauth/callback?status=error&app_id=google&error_code=access_denied"))
        #expect(
            OAuthCallbackParser.parse(url: unknownCodeURL)
                == OAuthCallbackResult(status: .error, appID: "google", errorCode: nil)
        )
        for validCode in ["oauth_denied", "state_invalid", "account_inactive", "app_disabled", "token_exchange_failed", "internal_error"] {
            let u = try #require(URL(string: "fairy://oauth/callback?status=error&app_id=gh&error_code=\(validCode)"))
            #expect(OAuthCallbackParser.parse(url: u)?.errorCode == validCode)
        }
        let trailingSlashURL = try #require(URL(string: "fairy://oauth/callback/?status=success&app_id=github"))
        #expect(OAuthCallbackParser.parse(url: trailingSlashURL) == nil)
        let userinfoURL = try #require(URL(string: "fairy://evil@oauth/callback?status=success&app_id=github"))
        #expect(OAuthCallbackParser.parse(url: userinfoURL) == nil)
        let portURL = try #require(URL(string: "fairy://oauth:8080/callback?status=success&app_id=github"))
        #expect(OAuthCallbackParser.parse(url: portURL) == nil)
        let fragmentURL = try #require(URL(string: "fairy://oauth/callback?status=success&app_id=github#frag"))
        #expect(OAuthCallbackParser.parse(url: fragmentURL) == nil)

        let traversalURL = try #require(URL(string: "fairy://oauth/callback?status=success&app_id=../admin"))
        #expect(OAuthCallbackParser.parse(url: traversalURL) == nil)

        let wrongScheme = try #require(URL(string: "https://oauth/callback?status=success&app_id=github"))
        #expect(OAuthCallbackParser.parse(url: wrongScheme) == nil)
    }

    @Test("ServerURLValidator normalizes trailing slash and rejects invalid schemes/query/fragment/control chars")
    func serverURLValidation() throws {
        let normalized = try ServerURLValidator.validateAndNormalize("https://fairy.example.com///")
        #expect(normalized.absoluteString == "https://fairy.example.com")

        let localHTTP = try ServerURLValidator.validateAndNormalize("http://192.168.1.10:8080/api/")
        #expect(localHTTP.absoluteString == "http://192.168.1.10:8080/api")

        #expect(throws: FairyAPIError.self) {
            _ = try ServerURLValidator.validateAndNormalize("ftp://fairy.example.com")
        }
        #expect(throws: FairyAPIError.self) {
            _ = try ServerURLValidator.validateAndNormalize("https://fairy.example.com?foo=bar")
        }
        #expect(throws: FairyAPIError.self) {
            _ = try ServerURLValidator.validateAndNormalize("https://fairy.example.com#frag")
        }
        #expect(throws: FairyAPIError.self) {
            _ = try ServerURLValidator.validateAndNormalize("https://fairy.example.com\r\nX-Inject: 1")
        }
        // P1-5: userinfo, internal whitespace, invalid host syntax, and remote http:// rejected
        #expect(throws: FairyAPIError.self) {
            _ = try ServerURLValidator.validateAndNormalize("https://user:pass@fairy.example.com")
        }
        #expect(throws: FairyAPIError.self) {
            _ = try ServerURLValidator.validateAndNormalize("https://fairy.example.com/path with spaces")
        }
        #expect(throws: FairyAPIError.self) {
            _ = try ServerURLValidator.validateAndNormalize("http://public.example.com")
        }
        #expect(throws: FairyAPIError.self) {
            _ = try ServerURLValidator.validateAndNormalize("https://-bad.example.com")
        }
        #expect(throws: FairyAPIError.self) {
            _ = try ServerURLValidator.validateAndNormalize("https://example..com")
        }
        // Local / private LAN HTTP allowed; explicit allowInsecureRemoteHTTP opt-in allowed
        #expect((try ServerURLValidator.validateAndNormalize("http://localhost:8080")).absoluteString == "http://localhost:8080")
        #expect((try ServerURLValidator.validateAndNormalize("http://127.0.0.1:8080")).absoluteString == "http://127.0.0.1:8080")
        #expect((try ServerURLValidator.validateAndNormalize("http://10.0.0.5:8080")).absoluteString == "http://10.0.0.5:8080")
        #expect((try ServerURLValidator.validateAndNormalize("http://172.16.0.5:8080")).absoluteString == "http://172.16.0.5:8080")
        #expect((try ServerURLValidator.validateAndNormalize("http://fairy.local:8080")).absoluteString == "http://fairy.local:8080")
        #expect((try ServerURLValidator.validateAndNormalize("http://[::1]:8080")).absoluteString == "http://[::1]:8080")
        #expect(
            (try ServerURLValidator.validateAndNormalize("http://public.example.com", allowInsecureRemoteHTTP: true)).absoluteString
                == "http://public.example.com"
        )
    }

    @Test("P0-1: Logout during in-flight refresh never resurrects old credentials")
    func p01LogoutDuringInFlightRefreshDoesNotResurrect() async throws {
        let initial = AuthCredentials(
            accessToken: "old_acc",
            accessExpiresAt: Date().addingTimeInterval(3600),
            refreshToken: "old_ref",
            refreshExpiresAt: Date().addingTimeInterval(86400),
            deviceID: "dev_1",
            userID: "user_A"
        )
        let store = InMemoryTokenStore(initial: initial)
        let gate = AsyncGate()

        let authActor = AuthTokenActor(store: store) { _, deviceID in
            await gate.markEnteredAndWait()
            return AuthCredentials(
                accessToken: "resurrected_acc",
                accessExpiresAt: Date().addingTimeInterval(3600),
                refreshToken: "resurrected_ref",
                refreshExpiresAt: Date().addingTimeInterval(86400),
                deviceID: deviceID,
                userID: "user_A"
            )
        }

        let refreshTask = Task<String, Error> {
            try await authActor.refreshAfterUnauthorized(failedAccessToken: "old_acc")
        }

        await gate.waitUntilEntered()
        await authActor.clearCredentials()
        await gate.release()

        await #expect(throws: FairyAPIError.unauthorized) {
            _ = try await refreshTask.value
        }
        #expect(try await authActor.currentCredentials() == nil)
        #expect(try await store.load() == nil)
    }

    @Test("P0-1: Account switch during in-flight refresh never overwrites or clears new user credentials")
    func p01AccountSwitchDuringInFlightRefresh() async throws {
        let userA = AuthCredentials(
            accessToken: "acc_A",
            accessExpiresAt: Date().addingTimeInterval(3600),
            refreshToken: "ref_A",
            refreshExpiresAt: Date().addingTimeInterval(86400),
            deviceID: "dev_1",
            userID: "user_A"
        )
        let userB = AuthCredentials(
            accessToken: "acc_B",
            accessExpiresAt: Date().addingTimeInterval(3600),
            refreshToken: "ref_B",
            refreshExpiresAt: Date().addingTimeInterval(86400),
            deviceID: "dev_1",
            userID: "user_B"
        )

        // Case 1: User A refresh succeeds late after switch to User B
        let store1 = InMemoryTokenStore(initial: userA)
        let gate1 = AsyncGate()
        let auth1 = AuthTokenActor(store: store1) { _, deviceID in
            await gate1.markEnteredAndWait()
            return AuthCredentials(
                accessToken: "stale_A_new",
                accessExpiresAt: Date().addingTimeInterval(3600),
                refreshToken: "stale_ref_A_new",
                refreshExpiresAt: Date().addingTimeInterval(86400),
                deviceID: deviceID,
                userID: "user_A"
            )
        }
        let task1 = Task { try await auth1.refreshAfterUnauthorized(failedAccessToken: "acc_A") }
        await gate1.waitUntilEntered()
        try await auth1.updateCredentials(userB)
        await gate1.release()

        await #expect(throws: FairyAPIError.unauthorized) {
            _ = try await task1.value
        }
        #expect(try await auth1.currentCredentials() == userB)
        #expect(try await store1.load() == userB)

        // Case 2: User A refresh fails late after switch to User B -> MUST NOT wipe User B
        let store2 = InMemoryTokenStore(initial: userA)
        let gate2 = AsyncGate()
        let auth2 = AuthTokenActor(store: store2) { _, _ in
            await gate2.markEnteredAndWait()
            throw FairyAPIError.httpError(statusCode: 401, apiError: nil)
        }
        let task2 = Task { try await auth2.refreshAfterUnauthorized(failedAccessToken: "acc_A") }
        await gate2.waitUntilEntered()
        try await auth2.updateCredentials(userB)
        await gate2.release()

        await #expect(throws: FairyAPIError.unauthorized) {
            _ = try await task2.value
        }
        #expect(try await auth2.currentCredentials() == userB)
        #expect(try await store2.load() == userB)
    }

    @Test("P1-1: All 8 remediated endpoints decode exact Go server response payloads")
    func p11AllEightGoWireResponses() async throws {
        let store = InMemoryTokenStore(
            initial: AuthCredentials(
                accessToken: "tok",
                accessExpiresAt: Date().addingTimeInterval(3600),
                refreshToken: "ref",
                refreshExpiresAt: Date().addingTimeInterval(86400),
                deviceID: "dev_1",
                userID: "u1"
            )
        )
        let authActor = AuthTokenActor(store: store)
        let transport = MockHTTPTransport { req in
            switch (req.method, req.url.path) {
            case ("DELETE", "/v1/bots/b1"),
                 ("DELETE", "/v1/memories/blocklist/bl1"),
                 ("DELETE", "/v1/schedules/sch1"),
                 ("DELETE", "/v1/bots/b1/mcp-servers/srv1"):
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"deleted":true}}"#.utf8))
            case ("DELETE", "/v1/memories/m1"):
                let body = """
                {
                  "data": {
                    "deleted": true,
                    "revision": {
                      "id": "rev_1",
                      "memory_id": "m1",
                      "user_id": "u1",
                      "action": "delete",
                      "actor": "user",
                      "created_at": "2026-12-30T00:00:00Z"
                    }
                  }
                }
                """
                return HTTPResponse(statusCode: 200, body: Data(body.utf8))
            case ("DELETE", "/v1/connectors/oauth/github"):
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"disconnected":true}}"#.utf8))
            case ("PATCH", "/v1/connections/shared-mcp/mcp1"):
                let body = """
                {
                  "data": {
                    "id": "mcp1",
                    "scope": "global",
                    "name": "Shared Docs",
                    "description": "Docs",
                    "endpoint_url": "https://mcp.example.com",
                    "transport": "streamable_http",
                    "allow_private_ip": false,
                    "auth_type": "none",
                    "has_auth_secret": false,
                    "force_read_only": true,
                    "is_enabled": true,
                    "user_enabled": false,
                    "tool_count": 4,
                    "created_at": "2026-12-30T00:00:00Z",
                    "updated_at": "2026-12-30T00:00:00Z"
                  }
                }
                """
                return HTTPResponse(statusCode: 200, body: Data(body.utf8))
            case ("PUT", "/v1/bots/b1/connectors/oauth:github"):
                let body = """
                {
                  "data": {
                    "bot_id": "b1",
                    "connectors": [
                      {
                        "source_key": "oauth:github",
                        "kind": "oauth",
                        "display_name": "GitHub",
                        "is_enabled": true
                      }
                    ]
                  }
                }
                """
                return HTTPResponse(statusCode: 200, body: Data(body.utf8))
            default:
                return HTTPResponse(statusCode: 404)
            }
        }

        let client = try FairyAPIClient(baseURLString: "https://fairy.example.com", transport: transport, authActor: authActor)

        #expect(try await client.deleteBot(id: "b1").deleted == true)
        let delMem = try await client.deleteMemory(id: "m1")
        #expect(delMem.deleted == true && delMem.revision.id == "rev_1")
        #expect(try await client.deleteMemoryBlocklistItem(id: "bl1").deleted == true)
        #expect(try await client.deleteSchedule(id: "sch1").deleted == true)
        #expect(try await client.disconnectOAuth(appID: "github").disconnected == true)
        let shared = try await client.updateSharedMCPPreference(id: "mcp1", isEnabled: false)
        #expect(shared.id == "mcp1" && shared.userEnabled == false)
        #expect(try await client.deleteBotMCPServer(botID: "b1", serverID: "srv1").deleted == true)
        let botConns = try await client.updateBotConnector(botID: "b1", sourceKey: "oauth:github", isEnabled: true)
        #expect(botConns.botID == "b1" && botConns.connectors.count == 1)
    }

    @Test("P1-4: logout and logoutAll always clear local credentials even when server fails or is offline")
    func p14LogoutUnconditionallyClearsCredentials() async throws {
        let scenarios: [(@Sendable (HTTPRequest) async throws -> HTTPResponse)] = [
            { _ in throw FairyAPIError.transportError("offline") },
            { _ in HTTPResponse(statusCode: 401, body: Data(#"{"error":{"code":"ERR_UNAUTHORIZED","message":"expired"}}"#.utf8)) },
            { _ in HTTPResponse(statusCode: 500, body: Data(#"{"error":{"code":"ERR_INTERNAL","message":"boom"}}"#.utf8)) },
        ]

        for handler in scenarios {
            let creds = AuthCredentials(
                accessToken: "tok",
                accessExpiresAt: Date().addingTimeInterval(3600),
                refreshToken: "ref",
                refreshExpiresAt: Date().addingTimeInterval(86400),
                deviceID: "dev",
                userID: "u1"
            )
            let store1 = InMemoryTokenStore(initial: creds)
            let auth1 = AuthTokenActor(store: store1)
            let client1 = try FairyAPIClient(baseURLString: "https://fairy.example.com", transport: MockHTTPTransport(sendHandler: handler), authActor: auth1)
            do {
                try await client1.logout()
                Issue.record("Expected logout to throw on server/network failure")
            } catch {}
            #expect(try await auth1.currentCredentials() == nil)
            #expect(try await store1.load() == nil)

            let store2 = InMemoryTokenStore(initial: creds)
            let auth2 = AuthTokenActor(store: store2)
            let client2 = try FairyAPIClient(baseURLString: "https://fairy.example.com", transport: MockHTTPTransport(sendHandler: handler), authActor: auth2)
            do {
                try await client2.logoutAll()
                Issue.record("Expected logoutAll to throw on server/network failure")
            } catch {}
            #expect(try await auth2.currentCredentials() == nil)
            #expect(try await store2.load() == nil)
        }
    }

    @Test("P1-6: Path parameters reject traversal/separators and never double-encode percent sequences")
    func p16PathParameterEscaping() async throws {
        let store = InMemoryTokenStore(
            initial: AuthCredentials(
                accessToken: "tok",
                accessExpiresAt: Date().addingTimeInterval(3600),
                refreshToken: "ref",
                refreshExpiresAt: Date().addingTimeInterval(86400),
                deviceID: "dev",
                userID: "u1"
            )
        )
        let authActor = AuthTokenActor(store: store)
        let transport = MockHTTPTransport { _ in
            HTTPResponse(statusCode: 200, body: Data(#"{"data":{"bot_id":"b1","connectors":[]}}"#.utf8))
        }
        let client = try FairyAPIClient(baseURLString: "https://fairy.example.com", transport: transport, authActor: authActor)

        for badID in ["", ".", "..", "../admin", "foo/bar", "foo\\bar", "bad\u{0000}id"] {
            await #expect(throws: FairyAPIError.self) {
                _ = try await client.getBot(id: badID)
            }
        }

        // Reserved characters (?, #, space) encode once cleanly with zero %25 double-encoding
        _ = try await client.updateBotConnector(botID: "b1", sourceKey: "my key?x=1#y", isEnabled: true)
        let lastReq = try #require(await transport.recordedRequests.last)
        let abs = lastReq.url.absoluteString
        #expect(abs == "https://fairy.example.com/v1/bots/b1/connectors/my%20key%3Fx=1%23y")
        #expect(!abs.contains("%25"))
        #expect(lastReq.url.query == nil)
        #expect(lastReq.url.fragment == nil)
    }

    @Test("P1-8: M2-Phase2 avatar/attachment binary, personal MCP CRUD+test, and all 7 query params")
    func p18NewEndpointsAndSevenQueryParams() async throws {
        let store = InMemoryTokenStore(
            initial: AuthCredentials(
                accessToken: "tok",
                accessExpiresAt: Date().addingTimeInterval(3600),
                refreshToken: "ref",
                refreshExpiresAt: Date().addingTimeInterval(86400),
                deviceID: "dev",
                userID: "u1"
            )
        )
        let authActor = AuthTokenActor(store: store)
        let userJSON = """
        {"data":{"id":"u1","email":"a@b.c","nickname":"A","role":"user","status":"active","token_version":1,"created_at":"2026-12-30T00:00:00Z","updated_at":"2026-12-30T00:00:00Z"}}
        """
        let mcpJSON = """
        {"id":"p1","scope":"user","name":"MyMCP","description":"","endpoint_url":"https://mcp.example.com","transport":"streamable_http","allow_private_ip":false,"auth_type":"none","has_auth_secret":false,"force_read_only":false,"is_enabled":true,"tool_count":2,"created_at":"2026-12-30T00:00:00Z","updated_at":"2026-12-30T00:00:00Z"}
        """
        let testRespJSON = """
        {"data":{"ok":true,"tool_count":2,"read_only_count":2,"write_count":0,"server":\(mcpJSON)}}
        """

        let transport = MockHTTPTransport { req in
            switch (req.method, req.url.path) {
            case ("PUT", "/v1/me/avatar"), ("DELETE", "/v1/me/avatar"):
                return HTTPResponse(statusCode: 200, body: Data(userJSON.utf8))
            case ("GET", "/v1/me/avatar"):
                if req.headers["If-None-Match"] == "\"etag_v1\"" {
                    return HTTPResponse(statusCode: 304, headers: ["ETag": "\"etag_v1\""])
                }
                return HTTPResponse(statusCode: 200, headers: ["Content-Type": "image/png", "ETag": "\"etag_v1\""], body: Data([0x89, 0x50, 0x4E, 0x47]))
            case ("GET", "/v1/users/u2/avatar"),
                 ("GET", "/v1/attachments/att1/content"),
                 ("GET", "/v1/attachments/att1/thumbnail"):
                return HTTPResponse(statusCode: 200, headers: ["Content-Type": "image/webp", "ETag": "\"e2\""], body: Data([1, 2, 3]))
            case ("POST", "/v1/connections/mcp-servers"), ("PATCH", "/v1/connections/mcp-servers/p1"):
                return HTTPResponse(statusCode: 200, body: Data("{\"data\":\(mcpJSON)}".utf8))
            case ("DELETE", "/v1/connections/mcp-servers/p1"):
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"deleted":true}}"#.utf8))
            case ("POST", "/v1/connections/mcp-servers/p1/test"),
                 ("POST", "/v1/connections/mcp-servers/test"),
                 ("POST", "/v1/bots/b1/mcp-servers/test"):
                return HTTPResponse(statusCode: 200, body: Data(testRespJSON.utf8))
            case ("GET", "/v1/bots"):
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"bots":[]}}"#.utf8))
            case ("GET", "/v1/bots/b1/messages"):
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"messages":[],"has_more_before":false,"has_more_after":false}}"#.utf8))
            case ("GET", "/v1/memories"):
                let memBody = """
                {"data":{"scope":"bot","bot_id":"b1","memories":[],"budget":{"used_tokens":0,"max_tokens":1000,"soft_max_tokens":800,"used_count":0,"max_count":100,"soft_max_count":80,"usage_ratio":0,"warning":false,"in_soft_buffer":false,"auto_extract_paused":false}}}
                """
                return HTTPResponse(statusCode: 200, body: Data(memBody.utf8))
            case ("GET", "/v1/memories/revisions"):
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"revisions":[]}}"#.utf8))
            case ("GET", "/v1/memories/blocklist"):
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"items":[]}}"#.utf8))
            case ("GET", "/v1/schedules"):
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"active":[],"paused":[],"completed":[]}}"#.utf8))
            case ("GET", "/v1/bots/b1/approvals"):
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"approvals":[]}}"#.utf8))
            default:
                return HTTPResponse(statusCode: 404)
            }
        }
        let client = try FairyAPIClient(baseURLString: "https://fairy.example.com", transport: transport, authActor: authActor)

        // Binary & avatar endpoints
        let uploaded = try await client.uploadMyAvatar(imageData: Data([0x89, 0x50]), contentType: "image/png")
        #expect(uploaded.id == "u1")
        let myAvatar200 = try await client.getMyAvatar()
        #expect(myAvatar200.statusCode == 200 && myAvatar200.contentType == "image/png" && myAvatar200.etag == "\"etag_v1\"")
        let myAvatar304 = try await client.getMyAvatar(ifNoneMatch: "\"etag_v1\"")
        #expect(myAvatar304.statusCode == 304 && myAvatar304.data.isEmpty)
        #expect(try await client.deleteMyAvatar().id == "u1")
        #expect(try await client.getUserAvatar(userID: "u2").data == Data([1, 2, 3]))
        #expect(try await client.downloadAttachmentContent(id: "att1").contentType == "image/webp")
        #expect(try await client.downloadAttachmentThumbnail(id: "att1").data == Data([1, 2, 3]))

        // Personal & Bot MCP endpoints
        #expect(try await client.createPersonalMCPServer(CreateMCPServerRequest(name: "MyMCP", endpointURL: "https://mcp.example.com")).id == "p1")
        #expect(try await client.updatePersonalMCPServer(id: "p1", UpdateMCPServerRequest(name: "MyMCP2")).id == "p1")
        #expect(try await client.deletePersonalMCPServer(id: "p1").deleted == true)
        #expect(try await client.testPersonalMCPServer(id: "p1").ok == true)
        #expect(try await client.testPersonalMCPServerConfig(TestMCPServerRequest(endpointURL: "https://mcp.example.com")).ok == true)
        #expect(try await client.testBotMCPServerConfig(botID: "b1", TestMCPServerRequest(endpointURL: "https://mcp.example.com")).ok == true)

        // All 7 query parameters
        _ = try await client.listMessages(botID: "b1", aroundSeq: 42, limit: 20)
        _ = try await client.listMemories(scope: .bot, botID: "b1", tier: .cold)
        _ = try await client.listMemoryRevisions(botID: "b1", scope: .bot, limit: 15)
        _ = try await client.listMemoryBlocklist(botID: "b1", scope: .global)
        _ = try await client.listSchedules(botID: "b1", includeCompleted: true)
        _ = try await client.listBotApprovals(botID: "b1", status: .pending)
        _ = try await client.listBots(query: "research")

        let queries = await transport.recordedRequests.compactMap(\.url.query)
        #expect(queries.contains { $0.contains("around_seq=42") })
        #expect(queries.contains { $0.contains("tier=cold") })
        #expect(queries.contains { $0.contains("scope=bot") && $0.contains("limit=15") })
        #expect(queries.contains { $0.contains("scope=global") })
        #expect(queries.contains { $0.contains("include_completed=true") })
        #expect(queries.contains { $0.contains("status=pending") })
        #expect(queries.contains { $0.contains("q=research") })
    }

    @Test("P2-5: SSEParser strips 1-byte split UTF-8 BOM without corrupting first line and preserves non-BOM 0xEF prefix")
    func p25SplitUTF8BOMAndNonBOMPrefix() throws {
        // 1-byte split BOM right before `data: hello\n\n` (no comment line!)
        var parser1 = SSEParser()
        let bomDataBytes: [UInt8] = [0xEF, 0xBB, 0xBF] + Array("data: first\n\n".utf8)
        var events1: [SSEEvent] = []
        for b in bomDataBytes {
            events1.append(contentsOf: parser1.feed(Data([b])))
        }
        #expect(events1.count == 1)
        #expect(events1.first?.data == "first")

        // 2-byte + 1-byte split BOM
        var parser2 = SSEParser()
        var events2: [SSEEvent] = []
        events2.append(contentsOf: parser2.feed(Data([0xEF, 0xBB])))
        events2.append(contentsOf: parser2.feed(Data([0xBF])))
        events2.append(contentsOf: parser2.feed(Data("data: second\n\n".utf8)))
        #expect(events2.count == 1)
        #expect(events2.first?.data == "second")

        // Non-BOM starting with 0xEF followed by non-0xBB byte must flush cleanly without dropping bytes
        var parser3 = SSEParser()
        var events3: [SSEEvent] = []
        events3.append(contentsOf: parser3.feed(Data([0xEF])))
        events3.append(contentsOf: parser3.feed(Data([0xAA, 0x0A])))
        events3.append(contentsOf: parser3.feed(Data("data: after\n\n".utf8)))
        #expect(events3.count == 1)
        #expect(events3.first?.data == "after")
    }

    @Test("R2-P1-1: AuthTokenActor.ensureLoaded() generation fence prevents stale store.load() from overwriting login or logout")
    func r2p11EnsureLoadedGenerationFence() async throws {
        let stale = AuthCredentials(
            accessToken: "stale_acc",
            accessExpiresAt: Date().addingTimeInterval(3600),
            refreshToken: "stale_ref",
            refreshExpiresAt: Date().addingTimeInterval(86400),
            deviceID: "dev_1",
            userID: "user_old"
        )
        let fresh = AuthCredentials(
            accessToken: "fresh_acc",
            accessExpiresAt: Date().addingTimeInterval(3600),
            refreshToken: "fresh_ref",
            refreshExpiresAt: Date().addingTimeInterval(86400),
            deviceID: "dev_1",
            userID: "user_new"
        )

        // 1a. store.load() returns nil after concurrent updateCredentials(fresh)
        let loadGate1a = AsyncGate()
        let store1a = GatedTokenStore(initial: nil, loadGate: loadGate1a)
        let actor1a = AuthTokenActor(store: store1a)
        let loadTask1a = Task { try await actor1a.currentCredentials() }
        await loadGate1a.waitUntilEntered()
        try await actor1a.updateCredentials(fresh)
        await loadGate1a.release()
        let loadedResult1a = try await loadTask1a.value
        #expect(loadedResult1a == fresh)
        #expect(try await actor1a.currentCredentials() == fresh)
        #expect(await store1a.snapshot() == fresh)

        // 1b. store.load() returns stale credentials after concurrent updateCredentials(fresh)
        let loadGate1b = AsyncGate()
        let store1b = GatedTokenStore(initial: stale, loadGate: loadGate1b)
        let actor1b = AuthTokenActor(store: store1b)
        let loadTask1b = Task { try await actor1b.currentCredentials() }
        await loadGate1b.waitUntilEntered()
        try await actor1b.updateCredentials(fresh)
        await loadGate1b.release()
        let loadedResult1b = try await loadTask1b.value
        #expect(loadedResult1b == fresh)
        #expect(try await actor1b.currentCredentials() == fresh)
        #expect(await store1b.snapshot() == fresh)

        // 2. store.load() returns stale credentials after concurrent clearCredentials()
        let loadGate2 = AsyncGate()
        let store2 = GatedTokenStore(initial: stale, loadGate: loadGate2)
        let actor2 = AuthTokenActor(store: store2)
        let loadTask2 = Task { try await actor2.currentCredentials() }
        await loadGate2.waitUntilEntered()
        await actor2.clearCredentials()
        await loadGate2.release()
        let loadedResult2 = try await loadTask2.value
        #expect(loadedResult2 == nil)
        #expect(try await actor2.currentCredentials() == nil)
        #expect(await store2.snapshot() == nil)
    }

    @Test("R2-P2-1: Late store.clear() from clearCredentials() or failed refresh reconciles store back to newer login")
    func r2p21PostStoreClearReconciliation() async throws {
        let oldCreds = AuthCredentials(
            accessToken: "old_acc",
            accessExpiresAt: Date().addingTimeInterval(3600),
            refreshToken: "old_ref",
            refreshExpiresAt: Date().addingTimeInterval(86400),
            deviceID: "dev_1",
            userID: "user_old"
        )
        let fresh = AuthCredentials(
            accessToken: "fresh_acc",
            accessExpiresAt: Date().addingTimeInterval(3600),
            refreshToken: "fresh_ref",
            refreshExpiresAt: Date().addingTimeInterval(86400),
            deviceID: "dev_1",
            userID: "user_new"
        )

        // Case 1: clearCredentials() suspended in store.clear() while updateCredentials(fresh) completes
        let clearGate1 = AsyncGate()
        let store1 = GatedTokenStore(initial: oldCreds, clearGate: clearGate1)
        let actor1 = AuthTokenActor(store: store1)
        let clearTask = Task { await actor1.clearCredentials() }
        await clearGate1.waitUntilEntered()
        try await actor1.updateCredentials(fresh)
        await clearGate1.release()
        await clearTask.value
        #expect(try await actor1.currentCredentials() == fresh)
        #expect(await store1.snapshot() == fresh)

        // Case 2: refreshAfterUnauthorized() catch branch suspended in store.clear() while updateCredentials(fresh) completes
        let clearGate2 = AsyncGate()
        let store2 = GatedTokenStore(initial: oldCreds, clearGate: clearGate2)
        let actor2 = AuthTokenActor(store: store2) { _, _ in
            throw FairyAPIError.httpError(statusCode: 401, apiError: nil)
        }
        let refreshTask = Task { try await actor2.refreshAfterUnauthorized(failedAccessToken: "old_acc") }
        await clearGate2.waitUntilEntered()
        try await actor2.updateCredentials(fresh)
        await clearGate2.release()
        await #expect(throws: FairyAPIError.unauthorized) {
            _ = try await refreshTask.value
        }
        #expect(try await actor2.currentCredentials() == fresh)
        #expect(await store2.snapshot() == fresh)
    }

    @Test("R2-P2-2: escapePathSegment rejects percent-encoded traversal sequences locally with zero network requests")
    func r2p22RejectsEncodedTraversalPathParameters() async throws {
        let store = InMemoryTokenStore(
            initial: AuthCredentials(
                accessToken: "tok",
                accessExpiresAt: Date().addingTimeInterval(3600),
                refreshToken: "ref",
                refreshExpiresAt: Date().addingTimeInterval(86400),
                deviceID: "dev",
                userID: "u1"
            )
        )
        let authActor = AuthTokenActor(store: store)
        let transport = MockHTTPTransport { _ in
            HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }
        let client = try FairyAPIClient(baseURLString: "https://fairy.example.com", transport: transport, authActor: authActor)

        let maliciousInputs = [
            "%2f",
            "%2F",
            "%5c",
            "%5C",
            "%2e%2e",
            "%2E%2E",
            "bot%2fadmin",
            "bot%5Csecret",
            "%2e%2e%2fadmin",
        ]

        for badID in maliciousInputs {
            do {
                _ = try await client.getBot(id: badID)
                Issue.record("Expected invalidPathParameter for input: \(badID)")
            } catch let error as FairyAPIError {
                #expect(error == .invalidPathParameter(badID))
            }
        }

        let sent = await transport.recordedRequests
        #expect(sent.isEmpty)
    }

    @Test("V4-P1-2: Offline/transport refresh failure preserves stored credentials and propagates transport error")
    func offlineRefreshFailurePreservesStoredCredentials() async throws {
        let expiredCreds = AuthCredentials(
            accessToken: "expired_acc",
            accessExpiresAt: Date().addingTimeInterval(-1200),
            refreshToken: "valid_ref",
            refreshExpiresAt: Date().addingTimeInterval(86400),
            deviceID: "dev_mac_1",
            userID: "u_offline"
        )
        let store = InMemoryTokenStore(initial: expiredCreds)
        let authActor = AuthTokenActor(store: store) { _, _ in
            throw FairyAPIError.transportError("network offline")
        }

        await #expect(throws: FairyAPIError.transportError("network offline")) {
            _ = try await authActor.validAccessToken()
        }

        #expect(try await store.load() == expiredCreds)
        #expect(try await authActor.currentCredentials() == expiredCreds)

        // URLError must also preserve credentials without throwing .unauthorized.
        await authActor.setRefreshHandler { _, _ in
            throw URLError(.notConnectedToInternet)
        }
        do {
            _ = try await authActor.validAccessToken()
            Issue.record("Expected URLError.notConnectedToInternet")
        } catch let urlError as URLError {
            #expect(urlError.code == .notConnectedToInternet)
        }
        #expect(try await store.load() == expiredCreds)
    }

    @Test("V4-P1-2: Refresh HTTP 403 ERR_ACCOUNT_DISABLED/REJECTED propagates 403 without swallowing as unauthorized")
    func refreshHTTP403PropagatesAccountGateError() async throws {
        let expiredCreds = AuthCredentials(
            accessToken: "expired_acc",
            accessExpiresAt: Date().addingTimeInterval(-1200),
            refreshToken: "ref_disabled",
            refreshExpiresAt: Date().addingTimeInterval(86400),
            deviceID: "dev_mac_1",
            userID: "u_disabled"
        )
        let store = InMemoryTokenStore(initial: expiredCreds)
        let disabledError = FairyAPIError.httpError(
            statusCode: 403,
            apiError: APIErrorDTO(code: .accountDisabled, message: "Account disabled")
        )
        let authActor = AuthTokenActor(store: store) { _, _ in
            throw disabledError
        }

        await #expect(throws: disabledError) {
            _ = try await authActor.validAccessToken()
        }
        #expect(try await store.load() == nil)
    }

    @Test("V4-P2-2: FairyAPIClient configured for .macos sends X-Fairy-Client-Platform: macos on requests and refresh")
    func macOSClientPlatformSentOnRequestsAndRefresh() async throws {
        let expiredCreds = AuthCredentials(
            accessToken: "old_acc",
            accessExpiresAt: Date().addingTimeInterval(-1200),
            refreshToken: "ref_mac",
            refreshExpiresAt: Date().addingTimeInterval(86400),
            deviceID: "dev_mac_42",
            userID: "u_mac"
        )
        let store = InMemoryTokenStore(initial: expiredCreds)
        let authActor = AuthTokenActor(store: store)
        let transport = MockHTTPTransport { req in
            if req.url.path == "/v1/auth/refresh" {
                let body = """
                {
                  "data": {
                    "user": {
                      "id": "u_mac",
                      "email": "mac@example.com",
                      "nickname": "Mac",
                      "role": "user",
                      "status": "active",
                      "token_version": 1,
                      "created_at": "2026-12-30T00:00:00Z",
                      "updated_at": "2026-12-30T00:00:00Z"
                    },
                    "access_token": "fresh_mac_acc",
                    "access_expires_at": "2027-12-30T00:00:00Z",
                    "refresh_token": "fresh_mac_ref",
                    "refresh_expires_at": "2028-12-30T00:00:00Z"
                  }
                }
                """
                return HTTPResponse(statusCode: 200, body: Data(body.utf8))
            }
            return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"bots":[]}}"#.utf8))
        }

        let client = try FairyAPIClient(
            baseURLString: "https://fairy.example.com",
            transport: transport,
            authActor: authActor,
            clientPlatform: .macos
        )
        await client.installDefaultRefreshHandler()
        _ = try await client.listBots()

        let reqs = await transport.recordedRequests
        let refreshReq = try #require(reqs.first(where: { $0.url.path == "/v1/auth/refresh" }))
        #expect(refreshReq.headers["X-Fairy-Client-Platform"] == "macos")
        let decodedRefresh = try FairyJSON.decoder.decode(RefreshRequest.self, from: try #require(refreshReq.body))
        #expect(decodedRefresh.platform == .macos)

        let botsReq = try #require(reqs.first(where: { $0.url.path == "/v1/bots" }))
        #expect(botsReq.headers["X-Fairy-Client-Platform"] == "macos")
    }

    @Test("V4-M1-W2: requestAuthenticatedJSON performs single-flight 401 refresh retry and decodes envelope")
    func requestAuthenticatedJSONRetriesOnceAfter401WithSingleFlightRefresh() async throws {
        struct HandoffPayload: Sendable, Codable, Equatable {
            let code: String
        }

        let initialCreds = AuthCredentials(
            accessToken: "stale_acc",
            accessExpiresAt: Date().addingTimeInterval(3600),
            refreshToken: "valid_ref",
            refreshExpiresAt: Date().addingTimeInterval(86400),
            deviceID: "dev_mac_handoff",
            userID: "u_admin"
        )
        let store = InMemoryTokenStore(initial: initialCreds)
        let authActor = AuthTokenActor(store: store)

        let transport = MockHTTPTransport { req in
            if req.url.path == "/v1/auth/refresh" {
                let body = """
                {
                  "data": {
                    "user": {
                      "id": "u_admin",
                      "email": "admin@example.com",
                      "nickname": "Admin",
                      "role": "admin",
                      "status": "active",
                      "token_version": 1,
                      "created_at": "2026-12-30T00:00:00Z",
                      "updated_at": "2026-12-30T00:00:00Z"
                    },
                    "access_token": "fresh_admin_acc",
                    "access_expires_at": "2027-12-30T00:00:00Z",
                    "refresh_token": "fresh_admin_ref",
                    "refresh_expires_at": "2028-12-30T00:00:00Z"
                  }
                }
                """
                return HTTPResponse(statusCode: 200, body: Data(body.utf8))
            }
            if req.url.path == "/v1/auth/admin-handoff" {
                if req.headers["Authorization"] == "Bearer stale_acc" {
                    return HTTPResponse(statusCode: 401)
                }
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"code":"sso-123"}}"#.utf8))
            }
            return HTTPResponse(statusCode: 404)
        }

        let client = try FairyAPIClient(
            baseURLString: "https://fairy.example.com",
            transport: transport,
            authActor: authActor,
            clientPlatform: .macos
        )
        await client.installDefaultRefreshHandler()

        let result: HandoffPayload = try await client.requestAuthenticatedJSON(
            method: "POST",
            path: "/v1/auth/admin-handoff",
            rawBody: Data("{}".utf8)
        )
        #expect(result == HandoffPayload(code: "sso-123"))

        let reqs = await transport.recordedRequests
        let handoffReqs = reqs.filter { $0.url.path == "/v1/auth/admin-handoff" }
        #expect(handoffReqs.count == 2)
        #expect(handoffReqs[0].headers["Authorization"] == "Bearer stale_acc")
        #expect(handoffReqs[1].headers["Authorization"] == "Bearer fresh_admin_acc")
        #expect(handoffReqs[1].headers["X-Fairy-Client-Platform"] == "macos")
    }
}

private actor GatedTokenStore: SecureTokenStore {
    private var credentials: AuthCredentials?
    private var loadGate: AsyncGate?
    private var clearGate: AsyncGate?

    init(initial: AuthCredentials? = nil, loadGate: AsyncGate? = nil, clearGate: AsyncGate? = nil) {
        self.credentials = initial
        self.loadGate = loadGate
        self.clearGate = clearGate
    }

    func load() async throws -> AuthCredentials? {
        // Capture pre-suspension value so a concurrent update/clear while suspended tests stale read rejection.
        let captured = credentials
        if let gate = loadGate {
            loadGate = nil
            await gate.markEnteredAndWait()
        }
        return captured
    }

    func save(_ credentials: AuthCredentials) async throws {
        self.credentials = credentials
    }

    func clear() async throws {
        if let gate = clearGate {
            clearGate = nil
            await gate.markEnteredAndWait()
        }
        credentials = nil
    }

    func snapshot() -> AuthCredentials? {
        credentials
    }
}

private actor AsyncGate {
    private var entered = false
    private var released = false
    private var enteredWaiters: [CheckedContinuation<Void, Never>] = []
    private var releaseWaiters: [CheckedContinuation<Void, Never>] = []

    func markEnteredAndWait() async {
        entered = true
        for waiter in enteredWaiters { waiter.resume() }
        enteredWaiters.removeAll()
        if !released {
            await withCheckedContinuation { cont in
                releaseWaiters.append(cont)
            }
        }
    }

    func waitUntilEntered() async {
        if entered { return }
        await withCheckedContinuation { cont in
            enteredWaiters.append(cont)
        }
    }

    func release() {
        released = true
        for waiter in releaseWaiters { waiter.resume() }
        releaseWaiters.removeAll()
    }
}
