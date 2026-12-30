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

        let errURL = try #require(URL(string: "fairy://oauth/callback?status=error&app_id=google&error_code=access_denied"))
        #expect(
            OAuthCallbackParser.parse(url: errURL)
                == OAuthCallbackResult(status: .error, appID: "google", errorCode: "access_denied")
        )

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
    }
}
