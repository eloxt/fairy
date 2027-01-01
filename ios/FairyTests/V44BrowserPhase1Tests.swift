import FairyCore
import SwiftUI
import UIKit
import XCTest
@testable import Fairy

@MainActor
final class V44BrowserPhase1Tests: XCTestCase {
    private func makeTinyPNGData() -> Data {
        let renderer = UIGraphicsImageRenderer(size: CGSize(width: 32, height: 32))
        return renderer.pngData { ctx in
            UIColor.white.setFill()
            ctx.fill(CGRect(x: 0, y: 0, width: 32, height: 32))
            UIColor.black.setFill()
            ctx.fill(CGRect(x: 8, y: 8, width: 16, height: 16))
        }
    }

    func testEphemeralLoginQRStateMemoryOnlyLifecycle() async throws {
        let state = EphemeralLoginQRState()
        let pngData = makeTinyPNGData()

        // 1. Refuses to load when handoff is not waiting_human
        state.expandAndLoad(
            handoffID: "ho-1",
            status: .resumed,
            locale: "en",
            loader: { _ in pngData }
        )
        XCTAssertFalse(state.isExpanded)
        XCTAssertNil(state.qrImage)

        // 2. Loads valid PNG into RAM only when waiting_human
        state.expandAndLoad(
            handoffID: "ho-1",
            status: .waitingHuman,
            locale: "en",
            loader: { _ in pngData }
        )
        try await Task.sleep(nanoseconds: 80_000_000)
        XCTAssertTrue(state.isExpanded)
        XCTAssertNotNil(state.qrImage)
        XCTAssertNil(state.errorMessage)

        // 3. Immediately clears RAM image on background / inactive scenePhase
        state.handleScenePhaseChanged(.inactive)
        XCTAssertNil(state.qrImage)
        XCTAssertFalse(state.isExpanded)

        // 4. Reload and clear on terminal handoff status transition
        state.expandAndLoad(
            handoffID: "ho-1",
            status: .waitingHuman,
            locale: "zh-Hans",
            loader: { _ in pngData }
        )
        try await Task.sleep(nanoseconds: 80_000_000)
        XCTAssertNotNil(state.qrImage)

        state.handleHandoffStatusChanged(.resumed)
        XCTAssertNil(state.qrImage)
        XCTAssertFalse(state.isExpanded)

        // 5. Reload and clear on manual collapse
        state.expandAndLoad(
            handoffID: "ho-1",
            status: .waitingHuman,
            locale: "en",
            loader: { _ in pngData }
        )
        try await Task.sleep(nanoseconds: 80_000_000)
        XCTAssertNotNil(state.qrImage)

        state.collapse()
        XCTAssertNil(state.qrImage)
        XCTAssertFalse(state.isExpanded)
    }

    func testConnectionsSheetBrowserCapabilityPills() {
        let fullBrowserDevice = ClientDeviceDTO(
            instanceID: "mac-1",
            deviceName: "MacBook Pro",
            platform: "macos",
            permissionMode: .tiered,
            capabilities: ClientDeviceCapabilitiesDTO(
                browserAutomation: true,
                browserEngine: BrowserEngineID.systemChromiumPipe,
                browserMode: BrowserModeID.systemChromium,
                browserRuntimeInstalled: true
            )
        )
        XCTAssertEqual(
            ConnectionsSheet.browserCapabilityPillText(for: fullBrowserDevice, locale: "zh-Hans"),
            "浏览器操作"
        )
        XCTAssertEqual(
            ConnectionsSheet.browserCapabilityPillText(for: fullBrowserDevice, locale: "en"),
            "Browser control"
        )

        let readOnlyDevice = ClientDeviceDTO(
            instanceID: "mac-2",
            deviceName: "Mac mini",
            platform: "macos",
            permissionMode: .tiered,
            capabilities: ClientDeviceCapabilitiesDTO(
                browserAutomation: true,
                browserEngine: BrowserEngineID.wkWebViewReadOnly,
                browserMode: BrowserModeID.readOnlyFallback,
                browserRuntimeInstalled: false
            )
        )
        XCTAssertEqual(
            ConnectionsSheet.browserCapabilityPillText(for: readOnlyDevice, locale: "zh-Hans"),
            "仅只读网页"
        )
        XCTAssertEqual(
            ConnectionsSheet.browserCapabilityPillText(for: readOnlyDevice, locale: "en"),
            "Read-only web"
        )

        let disabledDevice = ClientDeviceDTO(
            instanceID: "mac-3",
            deviceName: "iMac",
            platform: "macos",
            permissionMode: .tiered,
            capabilities: ClientDeviceCapabilitiesDTO(
                browserAutomation: false
            )
        )
        XCTAssertNil(ConnectionsSheet.browserCapabilityPillText(for: disabledDevice, locale: "en"))

        // Defensive check: browserAutomation == true with browserMode == "disabled" must still return nil
        let explicitDisabledModeDevice = ClientDeviceDTO(
            instanceID: "mac-4",
            deviceName: "Mac Studio",
            platform: "macos",
            permissionMode: .tiered,
            capabilities: ClientDeviceCapabilitiesDTO(
                browserAutomation: true,
                browserMode: "disabled"
            )
        )
        XCTAssertNil(ConnectionsSheet.browserCapabilityPillText(for: explicitDisabledModeDevice, locale: "en"))
        XCTAssertNil(ConnectionsSheet.browserCapabilityPillText(for: explicitDisabledModeDevice, locale: "zh-Hans"))

        // V4.4 Phase 2: user_extension + mv3_extension connected vs waiting
        let extensionConnectedDevice = ClientDeviceDTO(
            instanceID: "mac-5",
            deviceName: "MacBook Air",
            platform: "macos",
            permissionMode: .tiered,
            capabilities: ClientDeviceCapabilitiesDTO(
                browserAutomation: true,
                browserEngine: BrowserEngineID.mv3Extension,
                browserMode: BrowserModeID.userExtension,
                browserRuntimeInstalled: true
            )
        )
        XCTAssertEqual(
            ConnectionsSheet.browserCapabilityPillText(for: extensionConnectedDevice, locale: "zh-Hans"),
            "浏览器操作"
        )
        XCTAssertEqual(
            ConnectionsSheet.browserCapabilityPillText(for: extensionConnectedDevice, locale: "en"),
            "Browser control"
        )
        XCTAssertFalse(
            FairyL10n.containsHan(
                ConnectionsSheet.browserCapabilityPillText(for: extensionConnectedDevice, locale: "en") ?? ""
            )
        )

        let extensionWaitingDevice = ClientDeviceDTO(
            instanceID: "mac-6",
            deviceName: "MacBook Air",
            platform: "macos",
            permissionMode: .tiered,
            capabilities: ClientDeviceCapabilitiesDTO(
                browserAutomation: false,
                browserEngine: BrowserEngineID.mv3Extension,
                browserMode: BrowserModeID.userExtension,
                browserRuntimeInstalled: false
            )
        )
        XCTAssertNil(ConnectionsSheet.browserCapabilityPillText(for: extensionWaitingDevice, locale: "en"))
        XCTAssertNil(ConnectionsSheet.browserCapabilityPillText(for: extensionWaitingDevice, locale: "zh-Hans"))
    }

    func testChatViewFormattedDeviceSubtitleForBrowserCapabilities() {
        let fullDevice = ClientDeviceDTO(
            instanceID: "mac-1",
            deviceName: "MacBook Pro",
            platform: "macos",
            permissionMode: .tiered,
            capabilities: ClientDeviceCapabilitiesDTO(
                browserAutomation: true,
                browserEngine: BrowserEngineID.systemChromiumPipe,
                browserMode: BrowserModeID.systemChromium,
                browserRuntimeInstalled: false
            )
        )
        XCTAssertEqual(ChatView.formattedDeviceSubtitle(for: fullDevice, locale: "zh-Hans"), "MACOS · 分级审批 · 浏览器")
        XCTAssertEqual(ChatView.formattedDeviceSubtitle(for: fullDevice, locale: "en"), "MACOS · Ask Approval · Browser")
        XCTAssertFalse(FairyL10n.containsHan(ChatView.formattedDeviceSubtitle(for: fullDevice, locale: "en")))

        let extensionConnectedDevice = ClientDeviceDTO(
            instanceID: "mac-ext-1",
            deviceName: "MacBook Pro",
            platform: "macos",
            permissionMode: .tiered,
            capabilities: ClientDeviceCapabilitiesDTO(
                browserAutomation: true,
                browserEngine: BrowserEngineID.mv3Extension,
                browserMode: BrowserModeID.userExtension,
                browserRuntimeInstalled: true
            )
        )
        XCTAssertEqual(ChatView.formattedDeviceSubtitle(for: extensionConnectedDevice, locale: "zh-Hans"), "MACOS · 分级审批 · 浏览器")
        XCTAssertEqual(ChatView.formattedDeviceSubtitle(for: extensionConnectedDevice, locale: "en"), "MACOS · Ask Approval · Browser")
        XCTAssertFalse(FairyL10n.containsHan(ChatView.formattedDeviceSubtitle(for: extensionConnectedDevice, locale: "en")))

        let extensionWaitingDevice = ClientDeviceDTO(
            instanceID: "mac-ext-2",
            deviceName: "MacBook Pro",
            platform: "macos",
            permissionMode: .tiered,
            capabilities: ClientDeviceCapabilitiesDTO(
                browserAutomation: false,
                browserEngine: BrowserEngineID.mv3Extension,
                browserMode: BrowserModeID.userExtension,
                browserRuntimeInstalled: false
            )
        )
        XCTAssertEqual(ChatView.formattedDeviceSubtitle(for: extensionWaitingDevice, locale: "en"), "MACOS · Ask Approval")
        XCTAssertEqual(ChatView.formattedDeviceSubtitle(for: extensionWaitingDevice, locale: "zh-Hans"), "MACOS · 分级审批")

        let readOnlyDevice = ClientDeviceDTO(
            instanceID: "mac-2",
            deviceName: "Mac mini",
            platform: "macos",
            permissionMode: .tiered,
            capabilities: ClientDeviceCapabilitiesDTO(
                browserAutomation: true,
                browserEngine: BrowserEngineID.wkWebViewReadOnly,
                browserMode: BrowserModeID.readOnlyFallback,
                browserRuntimeInstalled: false
            )
        )
        XCTAssertEqual(ChatView.formattedDeviceSubtitle(for: readOnlyDevice, locale: "zh-Hans"), "MACOS · 分级审批 · 只读网页")
        XCTAssertEqual(ChatView.formattedDeviceSubtitle(for: readOnlyDevice, locale: "en"), "MACOS · Ask Approval · Read-only web")

        let disabledModeDevice = ClientDeviceDTO(
            instanceID: "mac-3",
            deviceName: "iMac",
            platform: "macos",
            permissionMode: .tiered,
            capabilities: ClientDeviceCapabilitiesDTO(
                browserAutomation: true,
                browserMode: "disabled"
            )
        )
        XCTAssertEqual(ChatView.formattedDeviceSubtitle(for: disabledModeDevice, locale: "en"), "MACOS · Ask Approval")
    }

    func testBottomAnchoredChatListHashTracksBrowserHandoffAndTaintMutations() {
        let now = Date(timeIntervalSince1970: 1_750_000_000)
        let baseHandoff = BrowserHandoffDTO(
            id: "ho-diff-1",
            botID: "bot-1",
            messageID: "msg-diff-1",
            deviceName: "MacBook Pro",
            kind: .login,
            reason: "Please sign in.",
            urlAtPause: "https://portal.example.com",
            sessionEpoch: 1,
            status: .waitingHuman,
            createdAt: now,
            updatedAt: now
        )
        let baseApproval = ToolApprovalDTO(
            id: "apr-diff-1",
            botID: "bot-1",
            messageID: "msg-diff-1",
            sourceKey: "client_tools",
            serviceLabel: "Local Tools",
            toolName: "shell_exec",
            humanTitle: "Run command",
            riskLevel: .write,
            status: .pending,
            uiMeta: ["tainted_by_web": .bool(false)]
        )

        func makeHash(handoff: BrowserHandoffDTO, approval: ToolApprovalDTO) -> Int {
            let msg = MessageDTO(
                id: "msg-diff-1",
                botID: "bot-1",
                userID: "u-ios-1",
                role: .assistant,
                content: "Working on it",
                status: .completed,
                approvals: [approval],
                browserHandoffs: [handoff],
                createdAt: now
            )
            let keyed = KeyedMessage(id: msg.id, message: msg, displayContent: msg.content)
            return BottomAnchoredChatList.computeMessageHash(
                keyed: keyed,
                showTimestamp: false,
                groupPosition: .standalone,
                botColorRaw: "mono",
                localeCode: "en"
            )
        }

        let initialHash = makeHash(handoff: baseHandoff, approval: baseApproval)

        // Status transition waiting_human -> resumed must change hash
        let resumedHandoff = BrowserHandoffDTO(
            id: baseHandoff.id,
            botID: baseHandoff.botID,
            messageID: baseHandoff.messageID,
            deviceName: baseHandoff.deviceName,
            kind: baseHandoff.kind,
            reason: baseHandoff.reason,
            urlAtPause: baseHandoff.urlAtPause,
            sessionEpoch: baseHandoff.sessionEpoch,
            status: .resumed,
            createdAt: now,
            updatedAt: now.addingTimeInterval(5)
        )
        XCTAssertNotEqual(makeHash(handoff: resumedHandoff, approval: baseApproval), initialHash)

        // Session epoch bump must change hash
        let bumpedEpochHandoff = BrowserHandoffDTO(
            id: baseHandoff.id,
            botID: baseHandoff.botID,
            messageID: baseHandoff.messageID,
            deviceName: baseHandoff.deviceName,
            kind: baseHandoff.kind,
            reason: baseHandoff.reason,
            urlAtPause: baseHandoff.urlAtPause,
            sessionEpoch: 2,
            status: .waitingHuman,
            createdAt: now,
            updatedAt: now
        )
        XCTAssertNotEqual(makeHash(handoff: bumpedEpochHandoff, approval: baseApproval), initialHash)

        // Approval taint flag mutation must change hash
        let taintedApproval = ToolApprovalDTO(
            id: baseApproval.id,
            botID: baseApproval.botID,
            messageID: baseApproval.messageID,
            sourceKey: baseApproval.sourceKey,
            serviceLabel: baseApproval.serviceLabel,
            toolName: baseApproval.toolName,
            humanTitle: baseApproval.humanTitle,
            riskLevel: baseApproval.riskLevel,
            status: baseApproval.status,
            uiMeta: [
                "tainted_by_web": .bool(true),
                "tainted_origins": .array([.string("https://untrusted.example.com")]),
            ]
        )
        XCTAssertNotEqual(makeHash(handoff: baseHandoff, approval: taintedApproval), initialHash)
    }

    func testBrowserHandoffCardRemoteHeaderAndDynamicTypeStacking() {
        let withDevice = BrowserHandoffDTO(
            id: "ho-rem-1",
            botID: "bot-1",
            messageID: "msg-1",
            deviceName: "MacBook Pro",
            kind: .login,
            reason: "Sign in to continue.",
            urlAtPause: "https://portal.example.com",
            sessionEpoch: 1,
            status: .waitingHuman,
            createdAt: Date()
        )
        XCTAssertEqual(
            BrowserHandoffCardView.remoteHeaderTitle(for: withDevice, locale: "en"),
            "Waiting for action on MacBook Pro"
        )
        XCTAssertEqual(
            BrowserHandoffCardView.remoteHeaderTitle(for: withDevice, locale: "zh-Hans"),
            "等待你在「MacBook Pro」上完成操作"
        )

        let noDevice = BrowserHandoffDTO(
            id: "ho-rem-2",
            botID: "bot-1",
            messageID: "msg-1",
            deviceName: nil,
            kind: .login,
            reason: "",
            urlAtPause: nil,
            sessionEpoch: 1,
            status: .waitingHuman,
            createdAt: Date()
        )
        XCTAssertEqual(
            BrowserHandoffCardView.remoteHeaderTitle(for: noDevice, locale: "en"),
            "Waiting for action on your computer"
        )

        XCTAssertFalse(BrowserHandoffCardView.shouldStackActionButtons(for: .large))
        XCTAssertFalse(BrowserHandoffCardView.shouldStackActionButtons(for: .xxxLarge))
        XCTAssertTrue(BrowserHandoffCardView.shouldStackActionButtons(for: .accessibility1))
        XCTAssertTrue(BrowserHandoffCardView.shouldStackActionButtons(for: .accessibility5))
    }

    func testApprovalCardNeverShowsAllowForTurnOnBrowserUploadDefenseInDepth() {
        let untaintedWriteUpload = ToolApprovalDTO(
            id: "apr-upload-def-1",
            botID: "bot-1",
            messageID: "msg-1",
            sourceKey: "client:browser",
            serviceLabel: "Browser",
            toolName: "browser_upload_file",
            humanTitle: "",
            riskLevel: .write,
            allowRememberForTurn: true,
            status: .pending,
            executionTarget: "client",
            uiMeta: ["tainted_by_web": .bool(false)]
        )
        XCTAssertFalse(ApprovalCardView.shouldShowAllowForTurn(for: untaintedWriteUpload))

        let normalWriteTool = ToolApprovalDTO(
            id: "apr-normal-write-1",
            botID: "bot-1",
            messageID: "msg-1",
            sourceKey: "client_tools",
            serviceLabel: "Local Tools",
            toolName: "write_file",
            humanTitle: "Write file",
            riskLevel: .write,
            allowRememberForTurn: true,
            status: .pending,
            executionTarget: "client",
            uiMeta: ["tainted_by_web": .bool(false)]
        )
        XCTAssertTrue(ApprovalCardView.shouldShowAllowForTurn(for: normalWriteTool))
    }

    func testAppSessionControllerDecideBrowserHandoffConverges409AndMapsEpochStale() async throws {
        final class StubTransport: HTTPTransport, @unchecked Sendable {
            private let lock = NSLock()
            private var _resumeBodies: [String: Data] = [:]
            private let handler: @Sendable (HTTPRequest) throws -> HTTPResponse
            init(_ handler: @escaping @Sendable (HTTPRequest) throws -> HTTPResponse) {
                self.handler = handler
            }
            func resumeBody(for path: String) -> Data? {
                lock.withLock { _resumeBodies[path] }
            }
            private func recordResumeBody(_ body: Data, for path: String) {
                lock.withLock { _resumeBodies[path] = body }
            }
            func send(_ request: HTTPRequest) async throws -> HTTPResponse {
                if request.url.path.hasSuffix("/resume"), let body = request.body {
                    recordResumeBody(body, for: request.url.path)
                }
                return try handler(request)
            }
            func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
                HTTPResponse(statusCode: 200, body: Data())
            }
            func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
                HTTPStreamResponse(statusCode: 200, headers: [:], chunks: AsyncThrowingStream { $0.finish() })
            }
        }

        let suite = "com.eloxt.fairy.ios.tests.v44handoff.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        let now = Date()
        let user = UserDTO(
            id: "u-ios-1",
            email: "ios@fairy.test",
            nickname: "iOS Tester",
            role: .user,
            status: .active,
            tokenVersion: 1,
            createdAt: now,
            updatedAt: now
        )
        let loginBody = try FairyJSON.encoder.encode(
            APIResponse(
                data: AuthResponse(
                    accessToken: "acc-ios",
                    accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-ios",
                    refreshExpiresAt: now.addingTimeInterval(86400),
                    user: user
                ),
                error: nil
            )
        )

        let conflict409Body = Data("""
        {
          "error": {
            "code": "CONFLICT",
            "message": "handoff already resolved",
            "details": {
              "handoff": {
                "id": "ho-409",
                "bot_id": "bot-1",
                "message_id": "msg-409",
                "tool_call_id": "tc-409",
                "kind": "login",
                "reason": "Sign in",
                "session_epoch": 2,
                "status": "resumed",
                "expires_at": "2026-06-01T10:15:00Z",
                "created_at": "2026-06-01T10:00:00Z",
                "updated_at": "2026-06-01T10:01:00Z"
              }
            }
          }
        }
        """.utf8)

        let staleEpochBody = Data("""
        {
          "error": {
            "code": "EPOCH_STALE",
            "message": "session epoch changed"
          }
        }
        """.utf8)

        let bootstrapBody = try FairyJSON.encoder.encode(
            APIResponse(
                data: SyncBootstrapResponse(
                    user: user,
                    bots: [],
                    botSections: [],
                    models: [],
                    globalMemories: [],
                    changeSeq: 1,
                    serverTime: now
                ),
                error: nil
            )
        )

        let transport = StubTransport { req in
            if req.url.path == "/v1/auth/login" {
                return HTTPResponse(statusCode: 200, body: loginBody)
            }
            if req.url.path == "/v1/sync/bootstrap" {
                return HTTPResponse(statusCode: 200, body: bootstrapBody)
            }
            if req.url.path == "/v1/browser-handoffs/ho-409/resume" {
                return HTTPResponse(statusCode: 409, body: conflict409Body)
            }
            if req.url.path == "/v1/browser-handoffs/ho-stale/resume" {
                return HTTPResponse(statusCode: 409, body: staleEpochBody)
            }
            if req.url.path == "/v1/bots" {
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"bots":[]}}"#.utf8))
            }
            return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }

        let langStore = FairyLanguageStore(defaults: defaults)
        langStore.preference = .en
        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageStore: langStore,
            transport: transport,
            serverURL: "https://fairy.test",
            bindAppDelegateHooks: false
        )
        try await session.login(email: "ios@fairy.test", password: "password123")

        // Seed ledger with waiting_human handoff
        let initialHandoff = BrowserHandoffDTO(
            id: "ho-409",
            botID: "bot-1",
            messageID: "msg-409",
            deviceName: "MacBook Pro",
            kind: .login,
            reason: "Sign in",
            sessionEpoch: 1,
            status: .waitingHuman,
            createdAt: now
        )
        var ledger = ThreadLedger(botID: "bot-1")
        ledger.applySyncedMessage(
            MessageDTO(
                id: "msg-409",
                botID: "bot-1",
                userID: "u-ios-1",
                role: .assistant,
                content: "Waiting for sign in",
                status: .completed,
                browserHandoffs: [initialHandoff],
                createdAt: now
            )
        )
        session.ledgersByBotID["bot-1"] = ledger

        // 409 with embedded terminal handoff converges ledger immediately and returns nil (no error alert)
        let conflictErr = await session.decideBrowserHandoff(botID: "bot-1", handoffID: "ho-409", resume: true)
        XCTAssertNil(conflictErr)
        XCTAssertEqual(session.ledgersByBotID["bot-1"]?.orderedMessages.first?.browserHandoffs?.first?.status, .resumed)

        // Verify iOS AppSessionController automatically forwarded session_epoch=1 from ledger!
        let capturedBody = try XCTUnwrap(transport.resumeBody(for: "/v1/browser-handoffs/ho-409/resume"))
        let capturedJSON = try XCTUnwrap(try JSONSerialization.jsonObject(with: capturedBody) as? [String: Any])
        XCTAssertEqual(capturedJSON["session_epoch"] as? Int, 1)

        // 409 EPOCH_STALE returns localized epoch_stale banner copy
        let staleErr = await session.decideBrowserHandoff(botID: "bot-1", handoffID: "ho-stale", resume: true)
        XCTAssertEqual(staleErr, FairyL10n.string("browser.handoff.epoch_stale", locale: "en"))
    }

    func testBrowserHandoffCardAllKindsAndStatusesLayoutCleanly() {
        let kinds: [BrowserHandoffKind] = [.login, .captcha, .payment, .confirm, .other]
        let statuses: [BrowserHandoffStatus] = [.waitingHuman, .resumed, .cancelled, .expired]

        for kind in kinds {
            for status in statuses {
                let handoff = BrowserHandoffDTO(
                    id: "ho-\(kind.rawValue)-\(status.rawValue)",
                    botID: "bot-1",
                    messageID: "msg-1",
                    deviceName: "MacBook Pro",
                    kind: kind,
                    reason: "Complete this step in your browser to continue.",
                    urlAtPause: "https://portal.example.com",
                    sessionEpoch: 1,
                    status: status,
                    createdAt: Date()
                )
                let view = BrowserHandoffCardView(handoff: handoff) { _ in nil }
                let host = UIHostingController(rootView: view)
                host.view.frame = CGRect(x: 0, y: 0, width: 358, height: 420)
                host.view.setNeedsLayout()
                host.view.layoutIfNeeded()
                let fitting = host.sizeThatFits(in: CGSize(width: 358, height: UIView.layoutFittingExpandedSize.height))
                XCTAssertGreaterThan(fitting.height, 16)
                if status.isTerminal {
                    XCTAssertLessThan(fitting.height, 80, "Terminal handoff receipt must remain compact")
                }
            }
        }
    }

    func testTaintedApprovalAndBrowserUploadCardLayoutAndLocalizedCopy() {
        let uploadApproval = ToolApprovalDTO(
            id: "apr-ios-upload-1",
            botID: "bot-1",
            messageID: "msg-1",
            sourceKey: "client:browser",
            serviceLabel: "Browser",
            toolName: "browser_upload_file",
            humanTitle: "",
            humanFields: [
                ToolApprovalFieldDTO(label: "site_origin", value: "https://hr-portal.example.com"),
                ToolApprovalFieldDTO(label: "files", value: "Q3-Report.pdf (1.8 MB)"),
            ],
            riskLevel: .write,
            allowRememberForTurn: true,
            status: .pending,
            executionTarget: "client",
            uiMeta: [
                "tainted_by_web": .bool(true),
                "tainted_origins": .array([.string("https://hr-portal.example.com")]),
            ],
            createdAt: Date()
        )

        XCTAssertEqual(FairyToolLocalizer.title(for: uploadApproval, locale: "zh-Hans"), "上传本地文件到网页")
        XCTAssertEqual(FairyToolLocalizer.title(for: uploadApproval, locale: "en"), "Upload Local File to Web Page")
        XCTAssertEqual(FairyToolLocalizer.confirmButtonTitle(for: uploadApproval, locale: "zh-Hans"), "确认上传")
        XCTAssertEqual(FairyToolLocalizer.confirmButtonTitle(for: uploadApproval, locale: "en"), "Confirm Upload")
        XCTAssertFalse(FairyL10n.containsHan(FairyToolLocalizer.title(for: uploadApproval, locale: "en")))
        XCTAssertEqual(ApprovalCardView.systemIconName(for: uploadApproval), "arrow.up.doc")

        let destructiveUpload = ToolApprovalDTO(
            id: "apr-ios-upload-2",
            botID: "bot-1",
            messageID: "msg-1",
            sourceKey: "client:browser",
            serviceLabel: "Browser",
            toolName: "browser_upload_file",
            humanTitle: "",
            riskLevel: .destructive,
            allowRememberForTurn: false,
            status: .pending
        )
        XCTAssertEqual(ApprovalCardView.systemIconName(for: destructiveUpload), "arrow.up.doc")

        let browserClick = ToolApprovalDTO(
            id: "apr-ios-click-1",
            botID: "bot-1",
            messageID: "msg-1",
            sourceKey: "client:browser",
            serviceLabel: "Browser",
            toolName: "browser_click",
            humanTitle: "",
            riskLevel: .write,
            status: .pending
        )
        XCTAssertEqual(ApprovalCardView.systemIconName(for: browserClick), "globe")

        let view = ApprovalCardView(approval: uploadApproval, apiClient: nil) { _, _ in nil }
        let host = UIHostingController(rootView: view)
        host.view.frame = CGRect(x: 0, y: 0, width: 358, height: 520)
        host.view.setNeedsLayout()
        host.view.layoutIfNeeded()
        let fitting = host.sizeThatFits(in: CGSize(width: 358, height: UIView.layoutFittingExpandedSize.height))
        XCTAssertGreaterThan(fitting.height, 120)
    }
}
