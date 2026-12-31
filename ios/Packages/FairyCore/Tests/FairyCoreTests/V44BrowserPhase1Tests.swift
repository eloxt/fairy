import Foundation
import Testing
@testable import FairyCore

private actor V44MockTransport: HTTPTransport {
    typealias Handler = @Sendable (HTTPRequest) async throws -> HTTPResponse

    private let handler: Handler
    private(set) var recordedRequests: [HTTPRequest] = []

    init(handler: @escaping Handler) {
        self.handler = handler
    }

    func send(_ request: HTTPRequest) async throws -> HTTPResponse {
        recordedRequests.append(request)
        return try await handler(request)
    }

    func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
        try await send(request)
    }

    func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
        throw FairyAPIError.transportError("unused")
    }
}

@Suite("V4.4 Phase 1 Browser Use FairyCore Tests")
struct V44BrowserPhase1Tests {
    private func makeClient(transport: V44MockTransport) throws -> FairyAPIClient {
        let creds = AuthCredentials(
            accessToken: "tok_v44_access",
            accessExpiresAt: Date().addingTimeInterval(3600),
            refreshToken: "tok_v44_refresh",
            refreshExpiresAt: Date().addingTimeInterval(86400),
            deviceID: "dev_v44",
            userID: "usr_v44"
        )
        let auth = AuthTokenActor(store: InMemoryTokenStore(initial: creds))
        return try FairyAPIClient(
            baseURLString: "https://api.fairy.test",
            transport: transport,
            authActor: auth
        )
    }

    @Test("Browser DTOs decode/encode with unknown forward-compatibility and capabilities fields")
    func browserDTOCodecAndUnknownFallback() throws {
        let capsJSON = """
        {
          "ui_rich": true,
          "browser_automation": true,
          "browser_engine": "system_chromium_pipe",
          "browser_mode": "system_chromium",
          "browser_runtime_installed": false,
          "browser_runtime_version": "135.0.7049.42"
        }
        """
        let caps = try FairyJSON.decoder.decode(ClientDeviceCapabilitiesDTO.self, from: Data(capsJSON.utf8))
        #expect(caps.browserAutomation == true)
        #expect(caps.browserEngine == BrowserEngineID.systemChromiumPipe)
        #expect(caps.browserMode == BrowserModeID.systemChromium)
        #expect(caps.browserRuntimeInstalled == false)
        #expect(caps.browserRuntimeVersion == "135.0.7049.42")

        let handoffJSON = """
        {
          "id": "bh_1",
          "bot_id": "bot_1",
          "message_id": "msg_1",
          "run_id": "run_1",
          "tool_call_id": "tc_1",
          "client_instance_id": "mac_1",
          "device_name": "MacBook Pro",
          "kind": "login",
          "reason": "Please scan the QR code to sign in.",
          "url_at_pause": "https://erp.example.com/login?next=/home",
          "tab_id": "tab_1",
          "session_epoch": 3,
          "status": "waiting_human",
          "expires_at": "2027-01-01T00:15:00Z",
          "created_at": "2027-01-01T00:00:00Z",
          "updated_at": "2027-01-01T00:00:00Z"
        }
        """
        let handoff = try FairyJSON.decoder.decode(BrowserHandoffDTO.self, from: Data(handoffJSON.utf8))
        #expect(handoff.id == "bh_1")
        #expect(handoff.kind == .login)
        #expect(handoff.status == .waitingHuman)
        #expect(!handoff.status.isTerminal)
        #expect(handoff.sessionEpoch == 3)
        #expect(handoff.siteOriginDisplay == "erp.example.com")

        // Unknown forward-compatible enum values
        #expect(BrowserHandoffKind(wireValue: "biometric_v2") == .unknown("biometric_v2"))
        #expect(BrowserHandoffStatus(wireValue: "deferred_v2") == .unknown("deferred_v2"))
        #expect(BrowserHandoffStatus.resumed.isTerminal)
        #expect(BrowserHandoffStatus.cancelled.isTerminal)
        #expect(BrowserHandoffStatus.expired.isTerminal)
        #expect(MessageStatus(wireValue: "awaiting_browser_human") == .awaitingBrowserHuman)
        #expect(SSEEventType(wireValue: "browser_handoff_required") == .browserHandoffRequired)
        #expect(SSEEventType(wireValue: "browser_handoff_updated") == .browserHandoffUpdated)
        #expect(SSEEventType(wireValue: "browser_handoff_resolved") == .browserHandoffResolved)
        #expect(UserEventType(wireValue: "browser_handoff_updated") == .browserHandoffUpdated)
        #expect(UserEventType(wireValue: "browser_handoff.required") == .browserHandoffRequired)
        #expect(UserEventType(wireValue: "browser_handoff.resolved") == .browserHandoffResolved)
        #expect(SyncEntityType(wireValue: "browser_handoff") == .browserHandoff)
    }

    @Test("ToolApprovalDTO parses isTaintedByWeb and taintedOrigins robustly")
    func approvalWebTaintParsing() {
        let tainted = ToolApprovalDTO(
            id: "ap_1",
            botID: "bot_1",
            messageID: "msg_1",
            sourceKey: "client:browser",
            serviceLabel: "Browser",
            toolName: "browser_upload_file",
            humanTitle: "Upload file",
            riskLevel: .destructive,
            allowRememberForTurn: false,
            status: .pending,
            uiMeta: [
                "tainted_by_web": .bool(true),
                "tainted_origins": .array([
                    .string("https://untrusted.example.com"),
                    .string("https://untrusted.example.com"),
                    .string("https://cdn.example.net")
                ])
            ]
        )
        #expect(tainted.isTaintedByWeb)
        #expect(tainted.taintedOrigins == ["https://untrusted.example.com", "https://cdn.example.net"])

        let untainted = ToolApprovalDTO(
            id: "ap_2",
            botID: "bot_1",
            messageID: "msg_1",
            toolName: "file_write",
            humanTitle: "Write file",
            status: .pending,
            uiMeta: ["tainted_by_web": .bool(false)]
        )
        #expect(!untainted.isTaintedByWeb)
        #expect(untainted.taintedOrigins.isEmpty)
    }

    @Test("FairyPushPayload and DeepLinkRouter route browser_handoff_required")
    func pushAndDeepLinkRouting() throws {
        let apnsJSON = """
        {
          "aps": {
            "alert": { "title": "Fairy", "body": "Browser sign-in needed" },
            "badge": 2
          },
          "fairy": {
            "event_type": "browser_handoff_required",
            "bot_id": "bot_44",
            "message_id": "msg_44",
            "handoff_id": "bh_44",
            "handoff_kind": "login"
          }
        }
        """
        let payload = try #require(FairyPushPayload.parse(apnsJSONData: Data(apnsJSON.utf8)))
        #expect(payload.eventType == .browserHandoffRequired)
        #expect(payload.botID == "bot_44")
        #expect(payload.messageID == "msg_44")
        #expect(payload.handoffID == "bh_44")
        #expect(payload.handoffKind == .login)
        #expect(DeepLinkRouter.route(pushPayload: payload) == .botBrowserHandoff(botID: "bot_44", handoffID: "bh_44", messageID: "msg_44"))

        let url = URL(string: "fairy://bot/bot_44?handoff_id=bh_44&message_id=msg_44")!
        #expect(DeepLinkRouter.route(url: url) == .botBrowserHandoff(botID: "bot_44", handoffID: "bh_44", messageID: "msg_44"))
    }

    @Test("FairyToolLocalizer localizes all 13 browser tools, source badges, fields, and zero jargon")
    func toolLocalizerAndZeroJargon() {
        let tools = [
            "browser_navigate", "browser_snapshot", "browser_screenshot", "browser_scroll",
            "browser_click", "browser_type", "browser_press_key", "browser_select",
            "browser_wait_for", "browser_back", "browser_tabs", "browser_upload_file",
            "browser_request_human"
        ]
        for tool in tools {
            let approval = ToolApprovalDTO(
                id: "ap_\(tool)",
                botID: "bot_1",
                messageID: "msg_1",
                sourceKey: "client:browser",
                serviceLabel: "浏览器操作",
                toolName: tool,
                humanTitle: "",
                status: .pending
            )
            let zh = FairyToolLocalizer.title(for: approval, locale: "zh-Hans")
            let en = FairyToolLocalizer.title(for: approval, locale: "en")
            #expect(!zh.isEmpty)
            #expect(!en.isEmpty)
            #expect(!FairyL10n.containsHan(en))
            #expect(FairyToolLocalizer.sourceBadge(for: approval, locale: "zh-Hans") == "浏览器操作")
            #expect(FairyToolLocalizer.sourceBadge(for: approval, locale: "en") == "Browser")
        }

        let localApproval = ToolApprovalDTO(
            id: "ap_local",
            botID: "bot_1",
            messageID: "msg_1",
            sourceKey: "client:local",
            serviceLabel: "本机工具",
            toolName: "file_write",
            humanTitle: "",
            status: .pending
        )
        #expect(FairyToolLocalizer.sourceBadge(for: localApproval, locale: "zh-Hans") == "本机工具")
        #expect(FairyToolLocalizer.sourceBadge(for: localApproval, locale: "en") == "Local Tools")

        #expect(FairyToolLocalizer.fieldLabel(for: "site_origin", locale: "en") == "Site")
        #expect(FairyToolLocalizer.fieldLabel(for: "files", locale: "en") == "Files")
        #expect(FairyToolLocalizer.fieldLabel(for: "site_origin", locale: "zh-Hans") == "目标站点")
        #expect(FairyToolLocalizer.fieldLabel(for: "files", locale: "zh-Hans") == "上传文件")

        let forbiddenJargon = ["CDP", "Chromium", "Chrome for Testing", "Sandbox", "WebKit", "FD 3/4"]
        let allBrowserKeys = FairyL10nCatalog.zhHans.keys.filter {
            $0.hasPrefix("browser.") || $0.contains("tainted") || $0.hasPrefix("tool.title.browser_") || $0 == "tool.source.browser"
        }
        #expect(!allBrowserKeys.isEmpty)
        for key in allBrowserKeys {
            let zhVal = FairyL10nCatalog.zhHans[key] ?? ""
            let enVal = FairyL10nCatalog.en[key] ?? ""
            #expect(!zhVal.isEmpty, "Missing zh-Hans value for \(key)")
            #expect(!enVal.isEmpty, "Missing en value for \(key)")
            #expect(!FairyL10n.containsHan(enVal), "Han characters leaked in EN key \(key): \(enVal)")
            for banned in forbiddenJargon {
                #expect(!zhVal.localizedCaseInsensitiveContains(banned), "Forbidden jargon \(banned) in zh \(key)")
                #expect(!enVal.localizedCaseInsensitiveContains(banned), "Forbidden jargon \(banned) in en \(key)")
            }
        }
    }

    @Test("FairyAPIClient calls V4.4 endpoints with no-store QR caching semantics")
    func apiClientBrowserEndpoints() async throws {
        let fakeQRBytes = Data([0xFF, 0xD8, 0xFF, 0xE0, 0x01, 0x02])
        let transport = V44MockTransport { req in
            switch req.url.path {
            case "/v1/client-tools/browser-runtime-config":
                let body = """
                {"data":{"version":"135.0.7049.42","mirror_base_url":"https://mirror.fairy.test/cft","official_base_url":"https://storage.googleapis.com/chrome-for-testing-public","manifest_url":"https://googlechromelabs.github.io/chrome-for-testing/last-known-good-versions-with-downloads.json"}}
                """
                return HTTPResponse(statusCode: 200, body: Data(body.utf8))
            case "/v1/browser-handoffs/bh_9/resume":
                let body = """
                {"data":{"handoff":{"id":"bh_9","bot_id":"b1","message_id":"m1","tool_call_id":"tc1","kind":"login","reason":"Sign in","session_epoch":2,"status":"resumed","expires_at":"2027-01-01T00:15:00Z","created_at":"2027-01-01T00:00:00Z","updated_at":"2027-01-01T00:01:00Z"},"run_id":"run_resume_9"}}
                """
                return HTTPResponse(statusCode: 200, body: Data(body.utf8))
            case "/v1/browser-handoffs/bh_9/cancel":
                let body = """
                {"data":{"handoff":{"id":"bh_9","bot_id":"b1","message_id":"m1","tool_call_id":"tc1","kind":"login","reason":"Sign in","session_epoch":2,"status":"cancelled","expires_at":"2027-01-01T00:15:00Z","created_at":"2027-01-01T00:00:00Z","updated_at":"2027-01-01T00:01:00Z"}}}
                """
                return HTTPResponse(statusCode: 200, body: Data(body.utf8))
            case "/v1/browser-handoffs/bh_9/qr":
                return HTTPResponse(
                    statusCode: 200,
                    headers: ["Content-Type": "image/jpeg", "Cache-Control": "no-store, no-cache, max-age=0"],
                    body: fakeQRBytes
                )
            default:
                return HTTPResponse(statusCode: 404, body: Data())
            }
        }
        let client = try makeClient(transport: transport)

        let cfg = try await client.fetchBrowserRuntimeConfig()
        #expect(cfg.version == "135.0.7049.42")
        #expect(cfg.mirrorBaseURL == "https://mirror.fairy.test/cft")

        let resumed = try await client.resumeBrowserHandoff(id: "bh_9", sessionEpoch: 2, note: "done")
        #expect(resumed.handoff.status == .resumed)
        #expect(resumed.runID == "run_resume_9")

        let cancelled = try await client.cancelBrowserHandoff(id: "bh_9")
        #expect(cancelled.handoff.status == .cancelled)

        let qrData = try await client.fetchBrowserHandoffQRImageData(id: "bh_9")
        #expect(qrData == fakeQRBytes)

        let requests = await transport.recordedRequests
        let qrReq = try #require(requests.first(where: { $0.url.path == "/v1/browser-handoffs/bh_9/qr" }))
        #expect(qrReq.headers["Cache-Control"]?.contains("no-store") == true)
        #expect(qrReq.headers["Pragma"] == "no-cache")
    }

    @Test("ThreadLedger merges browserHandoffs with terminal monotonicity")
    func threadLedgerBrowserHandoffMonotonicity() {
        var ledger = ThreadLedger(botID: "bot_1")
        let waiting = BrowserHandoffDTO(
            id: "bh_1",
            botID: "bot_1",
            messageID: "msg_1",
            kind: .login,
            reason: "Please sign in",
            status: .waitingHuman
        )
        let msg = MessageDTO(
            id: "msg_1",
            botID: "bot_1",
            userID: "u1",
            seq: 10,
            role: .assistant,
            content: "",
            status: .awaitingBrowserHuman,
            browserHandoffs: [waiting]
        )
        ledger.applySyncedMessage(msg)
        #expect(ledger.orderedMessages.first?.browserHandoffs?.first?.status == .waitingHuman)

        let resumed = BrowserHandoffDTO(
            id: "bh_1",
            botID: "bot_1",
            messageID: "msg_1",
            kind: .login,
            reason: "Please sign in",
            status: .resumed
        )
        ledger.applyBrowserHandoffUpdate(resumed)
        #expect(ledger.orderedMessages.first?.browserHandoffs?.first?.status == .resumed)

        // Stale waiting update must NOT regress terminal resumed status!
        ledger.applyBrowserHandoffUpdate(waiting)
        #expect(ledger.orderedMessages.first?.browserHandoffs?.first?.status == .resumed)
    }
}
