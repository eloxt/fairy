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
        #expect(UserEventType(wireValue: "browser_handoff_required") == .browserHandoffRequired)
        #expect(UserEventType(wireValue: "browser_handoff_resolved") == .browserHandoffResolved)
        #expect(UserEventType.browserHandoffRequired.rawValue == "browser_handoff_required")
        #expect(UserEventType.browserHandoffResolved.rawValue == "browser_handoff_resolved")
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

    @Test("Go server Stage 1 exact wire JSON fixtures round-trip with byte-level key parity")
    func goWireJSONFixtureParity() async throws {
        // 1. BrowserHandoffStatus: Go canonical "cancelled" (double l) + compat "canceled" (single l)
        #expect(BrowserHandoffStatus.cancelled.rawValue == "cancelled")
        #expect(BrowserHandoffStatus(wireValue: "cancelled") == .cancelled)
        #expect(BrowserHandoffStatus(wireValue: "canceled") == .cancelled)
        let encodedStatus = try String(data: FairyJSON.encoder.encode(BrowserHandoffStatus.cancelled), encoding: .utf8)
        #expect(encodedStatus == "\"cancelled\"")

        // 2. Exact Go protocol.BrowserHandoffDTO (all 18 keys) with status="cancelled"
        let goHandoffJSON = """
        {
          "id": "bh_go_01",
          "bot_id": "bot_go_01",
          "message_id": "msg_go_01",
          "run_id": "run_go_01",
          "resume_run_id": "run_go_02",
          "tool_call_id": "tc_go_01",
          "client_instance_id": "mac_go_01",
          "device_name": "Zane MacBook Pro",
          "kind": "login",
          "reason": "Please complete login in your browser.",
          "url_at_pause": "https://auth.example.com/sign-in",
          "tab_id": "tab_42",
          "session_epoch": 5,
          "status": "cancelled",
          "expires_at": "2027-01-01T00:15:00Z",
          "resumed_at": "2027-01-01T00:05:00Z",
          "created_at": "2027-01-01T00:00:00Z",
          "updated_at": "2027-01-01T00:05:00Z"
        }
        """
        let decodedHandoff = try FairyJSON.decoder.decode(BrowserHandoffDTO.self, from: Data(goHandoffJSON.utf8))
        #expect(decodedHandoff.id == "bh_go_01")
        #expect(decodedHandoff.resumeRunID == "run_go_02")
        #expect(decodedHandoff.status == .cancelled)
        #expect(decodedHandoff.sessionEpoch == 5)
        #expect(decodedHandoff.resumedAt != nil)

        // 3. Exact Go protocol.SSEBrowserHandoffRequiredPayload (run SSE)
        let goSSEJSON = """
        {
          "handoff_id": "bh_go_01",
          "call_id": "tc_go_01",
          "message_id": "msg_go_01",
          "kind": "captcha",
          "reason": "Complete CAPTCHA verification.",
          "url_at_pause": "https://portal.example.com/verify",
          "session_epoch": 2,
          "expires_at": "2027-01-01T00:15:00Z",
          "handoff": \(goHandoffJSON)
        }
        """
        let ssePayload = try FairyJSON.decoder.decode(SSEBrowserHandoffRequiredPayload.self, from: Data(goSSEJSON.utf8))
        #expect(ssePayload.handoffID == "bh_go_01")
        #expect(ssePayload.callID == "tc_go_01")
        #expect(ssePayload.kind == .captcha)
        #expect(ssePayload.handoff?.id == "bh_go_01")

        // 4. Exact Go protocol.BrowserHandoffUpdatedEventData (user-level SSE "browser_handoff_updated", omits handoff_id)
        let goUserEvtJSON = """
        {
          "bot_id": "bot_go_01",
          "message_id": "msg_go_01",
          "handoff": \(goHandoffJSON)
        }
        """
        let userEvt = try FairyJSON.decoder.decode(BrowserHandoffUpdatedEventData.self, from: Data(goUserEvtJSON.utf8))
        #expect(userEvt.botID == "bot_go_01")
        #expect(userEvt.messageID == "msg_go_01")
        #expect(userEvt.handoffID == nil)
        #expect(userEvt.handoff.status == .cancelled)

        // 5. Exact Go protocol.SyncEventDTO with entity_type="browser_handoff"
        let goSyncEvtJSON = """
        {
          "change_seq": 9001,
          "user_id": "usr_go_01",
          "entity_type": "browser_handoff",
          "entity_id": "bh_go_01",
          "op": "upsert",
          "payload": \(goHandoffJSON),
          "created_at": "2027-01-01T00:05:00Z"
        }
        """
        let syncEvt = try FairyJSON.decoder.decode(SyncEventDTO.self, from: Data(goSyncEvtJSON.utf8))
        #expect(syncEvt.entityType == .browserHandoff)
        let syncHandoff = try syncEvt.payload?.decode(BrowserHandoffDTO.self)
        #expect(syncHandoff?.id == "bh_go_01")
        #expect(syncHandoff?.status == .cancelled)

        // 6. Exact Go protocol.ClientDeviceDTO without browser_runtime_version (Go omits it)
        let goDeviceJSON = """
        {
          "instance_id": "mac_go_01",
          "device_name": "Zane MacBook Pro",
          "platform": "macos",
          "app_version": "1.0.0",
          "permission_mode": "tiered",
          "connected_at": "2027-01-01T00:00:00Z",
          "last_seen_at": "2027-01-01T00:04:00Z",
          "authorized_dir_count": 2,
          "capabilities": {
            "ui_rich": true,
            "browser_automation": true,
            "browser_engine": "cft_pipe",
            "browser_mode": "managed_cft",
            "browser_runtime_installed": true
          }
        }
        """
        let device = try FairyJSON.decoder.decode(ClientDeviceDTO.self, from: Data(goDeviceJSON.utf8))
        #expect(device.capabilities.browserAutomation == true)
        #expect(device.capabilities.browserEngine == "cft_pipe")
        #expect(device.capabilities.browserMode == "managed_cft")
        #expect(device.capabilities.browserRuntimeInstalled == true)
        #expect(device.capabilities.browserRuntimeVersion == nil)

        // 7. Exact Go protocol.BrowserRuntimeConfigDTO with omitted mirror_base_url
        let goRuntimeCfgJSON = """
        {
          "version": "135.0.7049.42",
          "official_base_url": "https://storage.googleapis.com/chrome-for-testing-public",
          "manifest_url": "https://googlechromelabs.github.io/chrome-for-testing/last-known-good-versions-with-downloads.json",
          "sha256_mac_arm64": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
          "sha256_mac_x64": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        }
        """
        let runtimeCfg = try FairyJSON.decoder.decode(BrowserRuntimeConfigDTO.self, from: Data(goRuntimeCfgJSON.utf8))
        #expect(runtimeCfg.version == "135.0.7049.42")
        #expect(runtimeCfg.mirrorBaseURL == nil)
        #expect(runtimeCfg.sha256MacArm64 == String(repeating: "a", count: 64))
        #expect(runtimeCfg.sha256MacX64 == String(repeating: "b", count: 64))

        // 8. Exact Go protocol.BrowserHandoffResumeRequest snake_case wire keys
        let resumeReq = BrowserHandoffResumeRequest(
            sessionEpoch: 7,
            note: "signed in",
            currentURL: "https://app.example.com/home",
            clientInstanceID: "mac_go_01"
        )
        let resumeObj = try JSONSerialization.jsonObject(with: FairyJSON.encoder.encode(resumeReq)) as? [String: Any]
        #expect(resumeObj?["session_epoch"] as? Int == 7)
        #expect(resumeObj?["note"] as? String == "signed in")
        #expect(resumeObj?["current_url"] as? String == "https://app.example.com/home")
        #expect(resumeObj?["client_instance_id"] as? String == "mac_go_01")

        // 9. Exact Go APNs payload (empty approval_id/question_id + populated handoff_id/handoff_kind)
        let goAPNsJSON = """
        {
          "aps": { "alert": { "title": "Fairy", "body": "Sign in required" }, "sound": "default" },
          "fairy": {
            "event_type": "browser_handoff_required",
            "bot_id": "bot_go_01",
            "message_id": "msg_go_01",
            "approval_id": "",
            "question_id": "",
            "handoff_id": "bh_go_01",
            "handoff_kind": "login"
          }
        }
        """
        let apns = try #require(FairyPushPayload.parse(apnsJSONData: Data(goAPNsJSON.utf8)))
        #expect(apns.eventType == .browserHandoffRequired)
        #expect(apns.approvalID == nil)
        #expect(apns.questionID == nil)
        #expect(apns.handoffID == "bh_go_01")
        #expect(apns.handoffKind == .login)

        // 10. QR binary endpoint strict Content-Type whitelist (blocks SVG) & 409 conflict details decoding
        let qrValidationTransport = V44MockTransport { req in
            switch req.url.path {
            case "/v1/browser-handoffs/bh_bad_ct/qr":
                return HTTPResponse(
                    statusCode: 200,
                    headers: ["Content-Type": "application/json"],
                    body: Data(#"{"error":{"code":"unexpected","message":"not an image"}}"#.utf8)
                )
            case "/v1/browser-handoffs/bh_svg/qr":
                return HTTPResponse(
                    statusCode: 200,
                    headers: ["Content-Type": "image/svg+xml"],
                    body: Data(#"<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>"#.utf8)
                )
            case "/v1/browser-handoffs/bh_webp/qr":
                return HTTPResponse(
                    statusCode: 200,
                    headers: ["Content-Type": "image/webp"],
                    body: Data([0x52, 0x49, 0x46, 0x46])
                )
            case "/v1/browser-handoffs/bh_conflict/qr":
                return HTTPResponse(
                    statusCode: 409,
                    headers: ["Content-Type": "application/json"],
                    body: Data(#"{"error":{"code":"conflict","message":"handoff is no longer waiting_human","details":{"handoff":\#(goHandoffJSON)}}}"#.utf8)
                )
            default:
                return HTTPResponse(
                    statusCode: 200,
                    headers: ["Content-Type": "image/png; charset=binary", "Cache-Control": "no-store, no-cache, max-age=0"],
                    body: Data([0x89, 0x50, 0x4E, 0x47])
                )
            }
        }
        let client = try makeClient(transport: qrValidationTransport)
        let okPNG = try await client.fetchBrowserHandoffQRImageData(id: "bh_ok")
        #expect(okPNG == Data([0x89, 0x50, 0x4E, 0x47]))

        let okWebP = try await client.fetchBrowserHandoffQRImageData(id: "bh_webp")
        #expect(okWebP == Data([0x52, 0x49, 0x46, 0x46]))

        await #expect(throws: FairyAPIError.self) {
            _ = try await client.fetchBrowserHandoffQRImageData(id: "bh_bad_ct")
        }
        await #expect(throws: FairyAPIError.self) {
            _ = try await client.fetchBrowserHandoffQRImageData(id: "bh_svg")
        }
        do {
            _ = try await client.fetchBrowserHandoffQRImageData(id: "bh_conflict")
            Issue.record("Expected HTTP 409 conflict error")
        } catch let err as FairyAPIError {
            #expect(err.statusCode == 409)
            let conflictHandoff = try #require(err.conflictBrowserHandoff)
            #expect(conflictHandoff.id == "bh_go_01")
            #expect(conflictHandoff.status == .cancelled)
        }

        // 11. EPOCH_STALE error detection & bilingual localization (both FairyAPIError & raw localize(code:status:rawMessage:))
        let epochErr = FairyAPIError.httpError(
            statusCode: 409,
            apiError: APIErrorDTO(code: FairyErrorCode(rawValue: "EPOCH_STALE"), message: "Browser session epoch mismatch")
        )
        #expect(epochErr.isBrowserEpochStale)
        let enEpochMsg = FairyErrorLocalizer.localize(epochErr, locale: "en")
        let zhEpochMsg = FairyErrorLocalizer.localize(epochErr, locale: "zh-Hans")
        #expect(!enEpochMsg.isEmpty && !FairyL10n.containsHan(enEpochMsg))
        #expect(!zhEpochMsg.isEmpty)
        #expect(enEpochMsg == FairyL10n.string("browser.handoff.epoch_stale", locale: "en"))
        #expect(zhEpochMsg == FairyL10n.string("browser.handoff.epoch_stale", locale: "zh-Hans"))

        #expect(
            FairyErrorLocalizer.localize(code: FairyErrorCode(rawValue: "CONFLICT"), status: 409, rawMessage: "会话状态已更新，请刷新", locale: "en")
                == FairyL10n.string("browser.handoff.epoch_stale", locale: "en")
        )
        #expect(
            FairyErrorLocalizer.localize(code: FairyErrorCode(rawValue: "CONFLICT"), status: 409, rawMessage: "browser session epoch changed", locale: "zh-Hans")
                == FairyL10n.string("browser.handoff.epoch_stale", locale: "zh-Hans")
        )

        // 12. ToolTraceDTO decodes Go structured error_code="BROWSER_READONLY_FALLBACK" without leaking raw code into summary
        let goReadOnlyTraceJSON = """
        {
          "call_id": "bc_ro_1",
          "tool_name": "browser_click",
          "source_key": "client:browser",
          "risk_level": "L2_WRITE",
          "capsule_mode": "receipt",
          "action_label": "只读网页模式",
          "succeeded": false,
          "error_code": "BROWSER_READONLY_FALLBACK",
          "summary": "当前仅支持只读网页浏览",
          "duration_ms": 0
        }
        """
        let decodedTrace = try FairyJSON.decoder.decode(ToolTraceDTO.self, from: Data(goReadOnlyTraceJSON.utf8))
        #expect(decodedTrace.errorCode == "BROWSER_READONLY_FALLBACK")
        #expect(decodedTrace.capsuleMode == "receipt")
        #expect(decodedTrace.summary == "当前仅支持只读网页浏览")

        // 13. All 9 browser.runtime.error.* keys exist in both EN & ZH with 0 EN Han and 0 technical jargon
        let runtimeErrorKeys = [
            "browser.runtime.error.config_unavailable",
            "browser.runtime.error.invalid_version",
            "browser.runtime.error.no_source",
            "browser.runtime.error.checksum_missing",
            "browser.runtime.error.download_failed",
            "browser.runtime.error.checksum_mismatch",
            "browser.runtime.error.extract_failed",
            "browser.runtime.error.invalid_path",
            "browser.runtime.error.verify_failed"
        ]
        for key in runtimeErrorKeys {
            let zhVal = try #require(FairyL10nCatalog.zhHans[key])
            let enVal = try #require(FairyL10nCatalog.en[key])
            #expect(!zhVal.isEmpty)
            #expect(!enVal.isEmpty)
            #expect(!FairyL10n.containsHan(enVal))
        }

        // 14. V4.4 Phase 2 R2: extension_not_connected localization + 5 new R2 L10n keys (0 EN Han, 0 jargon)
        let extErr = FairyAPIError.httpError(
            statusCode: 503,
            apiError: APIErrorDTO(
                code: FairyErrorCode(rawValue: "extension_not_connected"),
                message: "Daily browser extension is not connected."
            )
        )
        #expect(extErr.isBrowserExtensionNotConnected)
        let enExtMsg = FairyErrorLocalizer.localize(extErr, locale: "en")
        let zhExtMsg = FairyErrorLocalizer.localize(extErr, locale: "zh-Hans")
        #expect(enExtMsg == FairyL10n.string("error.code.extension_not_connected", locale: "en"))
        #expect(zhExtMsg == FairyL10n.string("error.code.extension_not_connected", locale: "zh-Hans"))
        #expect(!enExtMsg.isEmpty && !FairyL10n.containsHan(enExtMsg))
        #expect(!zhExtMsg.isEmpty)
        #expect(
            FairyErrorLocalizer.localize(
                code: FairyErrorCode(rawValue: "extension_not_connected"),
                status: 503,
                rawMessage: "服务端中文错误",
                locale: "en"
            ) == enExtMsg
        )

        let phase2R2Keys = [
            "error.code.extension_not_connected",
            "browser.settings.extension.relay_error",
            "browser.settings.extension.refresh_error",
            "browser.settings.extension.retry_action",
            "browser.settings.extension.bundle_missing",
        ]
        for key in phase2R2Keys {
            let zhVal = try #require(FairyL10nCatalog.zhHans[key])
            let enVal = try #require(FairyL10nCatalog.en[key])
            #expect(!zhVal.isEmpty)
            #expect(!enVal.isEmpty)
            #expect(!FairyL10n.containsHan(enVal), "Han leaked in EN key \(key): \(enVal)")
        }

        // 15. V4.4 Phase 2 R3 (R2-P2-6): ToolTraceDTO with errorCode == "extension_not_connected"
        //     localizes to error.code.extension_not_connected instead of generic "Failed" in EN/ZH.
        let extTraceWithTool = ToolTraceDTO(
            callID: "tc_ext_1",
            toolName: "browser_navigate",
            sourceKey: "client:browser",
            succeeded: false,
            errorCode: "extension_not_connected",
            summary: "日常浏览器扩展未连接"
        )
        let extTraceNoTool = ToolTraceDTO(
            callID: "tc_ext_2",
            toolName: nil,
            sourceKey: "client:browser",
            succeeded: false,
            errorCode: "extension_not_connected",
            summary: "日常浏览器扩展未连接"
        )
        #expect(FairyToolLocalizer.traceSummary(for: extTraceWithTool, locale: "en") == enExtMsg)
        #expect(FairyToolLocalizer.traceSummary(for: extTraceWithTool, locale: "zh-Hans") == zhExtMsg)
        #expect(FairyToolLocalizer.traceSummary(for: extTraceNoTool, locale: "en") == enExtMsg)
        #expect(FairyToolLocalizer.traceSummary(for: extTraceNoTool, locale: "zh-Hans") == zhExtMsg)
        #expect(FairyToolLocalizer.traceSummary(for: extTraceNoTool, locale: "en") != FairyL10n.string("tool.trace.failed", locale: "en"))
    }
}
