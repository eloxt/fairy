import Foundation
import Testing
@testable import FairyCore

private actor PushMockTransport: HTTPTransport {
    typealias Handler = @Sendable (HTTPRequest) async throws -> HTTPResponse
    private let handler: Handler
    var requestPaths: [String] = []

    init(handler: @escaping Handler) {
        self.handler = handler
    }

    func send(_ request: HTTPRequest) async throws -> HTTPResponse {
        requestPaths.append("\(request.method) \(request.url.path)")
        return try await handler(request)
    }

    func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
        try await send(request)
    }

    func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
        throw FairyAPIError.transportError("unused")
    }
}

@Suite("Push Module Tests")
struct PushTests {
    @Test("FairyPushPayload parses standard APNs aps + fairy userInfo payloads")
    func parseAPNsPayload() throws {
        let json = """
        {
          "aps": {
            "alert": { "title": "需要你确认", "body": "允许执行 rm -rf /tmp/demo 吗？" },
            "badge": 3
          },
          "fairy": {
            "event_type": "approval_required",
            "bot_id": "bot_99",
            "message_id": "msg_77",
            "approval_id": "appr_55"
          }
        }
        """
        let payload = try #require(FairyPushPayload.parse(apnsJSONData: Data(json.utf8)))
        #expect(payload.eventType == .approvalRequired)
        #expect(payload.botID == "bot_99")
        #expect(payload.messageID == "msg_77")
        #expect(payload.approvalID == "appr_55")
        #expect(payload.title == "需要你确认")
        #expect(payload.badge == 3)

        // Malformed payload without bot_id returns nil
        let badJSON = #"{"fairy":{"event_type":"run_finished","bot_id":""}}"#
        #expect(FairyPushPayload.parse(apnsJSONData: Data(badJSON.utf8)) == nil)
    }

    @Test("DeepLinkRouter routes valid OAuth, Share UUID, Bot/Push links and rejects malicious URLs")
    func deepLinkRoutingAndSecurity() throws {
        let oauthURL = try #require(URL(string: "fairy://oauth/callback?status=success&app_id=notion"))
        #expect(DeepLinkRouter.route(url: oauthURL) == .oauthCallback(OAuthCallbackResult(status: .success, appID: "notion")))

        let validUUID = "550e8400-e29b-41d4-a716-446655440000"
        let shareURL = try #require(URL(string: "fairy://share?batch=\(validUUID)"))
        #expect(DeepLinkRouter.route(url: shareURL) == .shareBatch(batchID: validUUID))

        // Path traversal in share batch MUST be rejected
        let evilShare = try #require(URL(string: "fairy://share?batch=../../etc/passwd"))
        #expect(DeepLinkRouter.route(url: evilShare) == nil)

        let botURL = try #require(URL(string: "fairy://bot/bot_42?message_id=msg_9"))
        #expect(DeepLinkRouter.route(url: botURL) == .botChat(botID: "bot_42", messageID: "msg_9"))

        // Non-fairy scheme rejected
        let httpURL = try #require(URL(string: "https://fairy.example.com/bot/bot_42"))
        #expect(DeepLinkRouter.route(url: httpURL) == nil)

        // P2-4: userinfo, port, fragment, and trailing slash rejected
        let userinfoBot = try #require(URL(string: "fairy://evil@bot/bot_42"))
        #expect(DeepLinkRouter.route(url: userinfoBot) == nil)
        let portBot = try #require(URL(string: "fairy://bot:8080/bot_42"))
        #expect(DeepLinkRouter.route(url: portBot) == nil)
        let fragBot = try #require(URL(string: "fairy://bot/bot_42#frag"))
        #expect(DeepLinkRouter.route(url: fragBot) == nil)
        let trailingSlashBot = try #require(URL(string: "fairy://bot/bot_42/"))
        #expect(DeepLinkRouter.route(url: trailingSlashBot) == nil)

        // Push payload routing
        let qPayload = FairyPushPayload(eventType: .questionRequired, botID: "bot_1", messageID: "m1", questionID: "q_1")
        #expect(DeepLinkRouter.route(pushPayload: qPayload) == .botQuestion(botID: "bot_1", questionID: "q_1", messageID: "m1"))
    }

    @Test("ApprovalActionCoordinator handles 401 refresh retry, 409 idempotent conflict, and 404/network fallback reminder")
    func approvalActionCoordinatorResilience() async throws {
        let creds = AuthCredentials(
            accessToken: "expired_tok",
            accessExpiresAt: Date().addingTimeInterval(3600),
            refreshToken: "ref_tok",
            refreshExpiresAt: Date().addingTimeInterval(86400),
            deviceID: "dev_1",
            userID: "usr_1"
        )

        // Case 1: 401 on approve -> single-flight refresh -> retry succeeds!
        let store1 = InMemoryTokenStore(initial: creds)
        let auth1 = AuthTokenActor(store: store1)
        let transport1 = PushMockTransport { req in
            if req.url.path == "/v1/auth/refresh" {
                let body = """
                {
                  "data": {
                    "user": {
                      "id": "usr_1",
                      "email": "u@example.com",
                      "nickname": "U",
                      "role": "user",
                      "status": "active",
                      "token_version": 2,
                      "created_at": "2026-12-30T00:00:00Z",
                      "updated_at": "2026-12-30T00:00:00Z"
                    },
                    "access_token": "fresh_tok",
                    "access_expires_at": "2027-12-30T00:00:00Z",
                    "refresh_token": "fresh_ref",
                    "refresh_expires_at": "2028-12-30T00:00:00Z"
                  }
                }
                """
                return HTTPResponse(statusCode: 200, body: Data(body.utf8))
            }
            if req.headers["Authorization"] == "Bearer expired_tok" {
                return HTTPResponse(statusCode: 401, body: Data(#"{"error":{"code":"ERR_UNAUTHORIZED","message":"expired"}}"#.utf8))
            }
            let decisionJSON = """
            {
              "data": {
                "approval": {
                  "id": "appr_1",
                  "operation_id": "op_1",
                  "bot_id": "bot_1",
                  "message_id": "msg_1",
                  "source": "chat",
                  "source_key": "client_tools",
                  "service_label": "Desktop",
                  "tool_call_id": "call_1",
                  "tool_name": "shell",
                  "human_title": "Run command",
                  "human_fields": [],
                  "risk_level": "write",
                  "status": "executing",
                  "expires_at": "2027-01-01T00:00:00Z",
                  "created_at": "2026-12-30T00:00:00Z",
                  "updated_at": "2026-12-30T00:00:00Z"
                },
                "run_id": "run_1"
              }
            }
            """
            return HTTPResponse(statusCode: 200, body: Data(decisionJSON.utf8))
        }
        let client1 = try FairyAPIClient(baseURLString: "https://fairy.example.com", transport: transport1, authActor: auth1)
        await client1.installDefaultRefreshHandler()
        let coord1 = ApprovalActionCoordinator(apiClient: client1)

        let outcome1 = await coord1.handleAction(.approve, approvalID: "appr_1", botID: "bot_1")
        if case .decided(let resp) = outcome1 {
            #expect(resp.approval.id == "appr_1")
            #expect(resp.approval.status == .executing)
        } else {
            Issue.record("Expected .decided after 401 refresh retry, got \(outcome1)")
        }

        // Case 2: 409 Conflict -> .alreadyResolvedIdempotent
        let auth2 = AuthTokenActor(store: InMemoryTokenStore(initial: creds))
        let transport2 = PushMockTransport { _ in
            HTTPResponse(statusCode: 409, body: Data(#"{"error":{"code":"ERR_CONFLICT","message":"already resolved"}}"#.utf8))
        }
        let client2 = try FairyAPIClient(baseURLString: "https://fairy.example.com", transport: transport2, authActor: auth2)
        let coord2 = ApprovalActionCoordinator(apiClient: client2)
        let outcome2 = await coord2.handleAction(.cancel, approvalID: "appr_2", botID: "bot_1")
        #expect(outcome2 == .alreadyResolvedIdempotent(approvalID: "appr_2"))

        // Case 3: 410 Gone -> .needsLocalReminder(reason: .expiredOrNotFound)
        let auth3 = AuthTokenActor(store: InMemoryTokenStore(initial: creds))
        let transport3 = PushMockTransport { _ in
            HTTPResponse(statusCode: 410, body: Data(#"{"error":{"code":"ERR_NOT_FOUND","message":"expired"}}"#.utf8))
        }
        let client3 = try FairyAPIClient(baseURLString: "https://fairy.example.com", transport: transport3, authActor: auth3)
        let coord3 = ApprovalActionCoordinator(apiClient: client3)
        let outcome3 = await coord3.handleAction(.approve, approvalID: "appr_3", botID: "bot_1")
        if case .needsLocalReminder(_, _, let botID, let approvalID, let reason) = outcome3 {
            #expect(botID == "bot_1")
            #expect(approvalID == "appr_3")
            #expect(reason == .expiredOrNotFound)
        } else {
            Issue.record("Expected .needsLocalReminder for 410, got \(outcome3)")
        }
    }
}
