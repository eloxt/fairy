import AppKit
import FairyCore
import Foundation
import SwiftUI
import XCTest
@testable import Fairy

final class V43EmailPhase2Tests: XCTestCase {
    @MainActor
    private final class ActiveKeyTestWindow: NSWindow {
        override var isKeyWindow: Bool { true }
        override var canBecomeKey: Bool { true }
    }

    private final class MockTransport: HTTPTransport, @unchecked Sendable {
        private let lock = NSLock()
        private let handler: @Sendable (HTTPRequest) throws -> HTTPResponse
        private var recorded: [HTTPRequest] = []

        init(handler: @escaping @Sendable (HTTPRequest) throws -> HTTPResponse) {
            self.handler = handler
        }

        var requests: [HTTPRequest] {
            lock.withLock { recorded }
        }

        func send(_ request: HTTPRequest) async throws -> HTTPResponse {
            lock.withLock { recorded.append(request) }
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
        language: FairyLanguagePreference = .en,
        handler: @escaping @Sendable (HTTPRequest) throws -> HTTPResponse = { _ in
            HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }
    ) async throws -> (AppSessionController, MockTransport, String) {
        let suite = "com.eloxt.fairy.tests.v43p2.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        let l10n = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        l10n.setPreference(language)

        let now = Date()
        let user = UserDTO(
            id: "u-v43-p2",
            email: "p2@fairy.test",
            nickname: "Phase 2 Tester",
            role: .user,
            status: .active,
            tokenVersion: 1,
            createdAt: now,
            updatedAt: now
        )
        let loginData = try FairyJSON.encoder.encode(
            APIResponse(
                data: AuthResponse(
                    accessToken: "acc-p2",
                    accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-p2",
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
            languageCoordinator: l10n,
            transport: transport,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        try await session.login(email: "p2@fairy.test", password: "password123")
        return (session, transport, suite)
    }

    @MainActor
    private func pumpRunLoop(_ seconds: TimeInterval = 0.08) {
        RunLoop.main.run(until: Date().addingTimeInterval(seconds))
    }

    @MainActor
    private func makeRetinaBitmapRep(for view: NSView) throws -> NSBitmapImageRep {
        let bounds = view.bounds
        let scale: CGFloat = 2.0
        let pixelW = max(1, Int((bounds.width * scale).rounded()))
        let pixelH = max(1, Int((bounds.height * scale).rounded()))
        let rep = try XCTUnwrap(
            NSBitmapImageRep(
                bitmapDataPlanes: nil,
                pixelsWide: pixelW,
                pixelsHigh: pixelH,
                bitsPerSample: 8,
                samplesPerPixel: 4,
                hasAlpha: true,
                isPlanar: false,
                colorSpaceName: .deviceRGB,
                bytesPerRow: 0,
                bitsPerPixel: 0
            )
        )
        rep.size = bounds.size
        view.cacheDisplay(in: bounds, to: rep)
        return rep
    }

    private func countSystemBluePixels(in rep: NSBitmapImageRep) -> Int {
        var count = 0
        for y in stride(from: 0, to: rep.pixelsHigh, by: 2) {
            for x in stride(from: 0, to: rep.pixelsWide, by: 2) {
                guard let c = rep.colorAt(x: x, y: y)?.usingColorSpace(.sRGB) else { continue }
                guard c.alphaComponent > 0.2 else { continue }
                let blueExcess = c.blueComponent - max(c.redComponent, c.greenComponent)
                if blueExcess > 0.12 {
                    count += 1
                }
            }
        }
        return count
    }

    @MainActor
    private func renderOffscreenView<V: View>(
        _ view: V,
        size: NSSize,
        dark: Bool,
        saveTo outputURL: URL? = nil
    ) throws -> NSBitmapImageRep {
        let window = ActiveKeyTestWindow(
            contentRect: NSRect(x: -2400, y: 200, width: size.width, height: size.height),
            styleMask: [.titled],
            backing: .buffered,
            defer: false
        )
        window.isReleasedWhenClosed = false
        window.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
        let host = NSHostingView(rootView: view.fairyNativeAccentGuard())
        host.frame = NSRect(origin: .zero, size: size)
        window.contentView = host
        window.orderBack(nil)
        host.layoutSubtreeIfNeeded()
        window.displayIfNeeded()
        pumpRunLoop(0.14)

        let rep = try makeRetinaBitmapRep(for: host)
        if let outputURL {
            try FileManager.default.createDirectory(at: outputURL.deletingLastPathComponent(), withIntermediateDirectories: true)
            let png = try XCTUnwrap(rep.representation(using: .png, properties: [:]))
            XCTAssertGreaterThan(png.count, 4_000, "Snapshot \(outputURL.lastPathComponent) unexpectedly small")
            try png.write(to: outputURL, options: .atomic)
        }
        window.orderOut(nil)
        window.close()
        return rep
    }

    // MARK: - 1. Editor Draft Request Mapping & R3-P2-2 Receive-Only clearSMTPPassword Closure

    func testEmailAutomationEditorDraftAndR3P2Closures() {
        let sample = EmailAutomationDTO(
            id: "auto-1",
            botID: "bot-1",
            accountID: "acc-1",
            accountEmail: "alice@gmail.com",
            title: "VIP 客户报价单",
            folder: "INBOX",
            fromFilters: ["@vip.com", "ceo@client.io"],
            subjectContains: ["报价", "合同"],
            conditionPrompt: "金额大于 10 万",
            instruction: "汇总要点并标出截止日期",
            silentIfNoChange: true,
            status: .paused,
            pauseReason: .unreadSpendGuard
        )
        var draft = EmailAutomationEditorDraft(automation: sample)
        let initialDraft = draft
        XCTAssertTrue(draft.canSave)
        XCTAssertEqual(draft, initialDraft)
        draft.fromFiltersText = " @vip.com，finance@partner.com;\n@VIP.COM；ops@partner.com , "
        draft.subjectContainsText = "发票, 付款；合同\n发票"
        draft.folder = "  "
        XCTAssertNotEqual(draft, initialDraft)
        let req = draft.toUpdateRequest()
        XCTAssertEqual(req.title, "VIP 客户报价单")
        XCTAssertEqual(req.folder, "INBOX")
        XCTAssertEqual(req.fromFilters, ["@vip.com", "finance@partner.com", "ops@partner.com"])
        XCTAssertEqual(req.subjectContains, ["发票", "付款", "合同"])
        XCTAssertEqual(req.silentIfNoChange, true)
        XCTAssertEqual(EmailAutomationPauseReason(wireValue: "user_paused"), .userPaused)
        XCTAssertEqual(EmailAutomationPauseReason(wireValue: "manual"), .userPaused)

        draft.title = "   "
        XCTAssertFalse(draft.canSave)

        // R3-P2-2: Receive-only account (sendEnabled == false) must NEVER serialize clear_smtp_password=true.
        let recvOnlyWithStaleClear = EmailAccountFormSubmission(
            providerPreset: "custom",
            displayName: "Archive",
            emailAddress: "archive@corp.example",
            username: "archive@corp.example",
            password: "",
            sendEnabled: false,
            imapHost: "imap.corp.example",
            imapPort: 993,
            imapTLSMode: .tls,
            smtpHost: "",
            smtpPort: 0,
            smtpTLSMode: .tls,
            smtpUsername: "",
            smtpPassword: "",
            clearSMTPPassword: true,
            allowPrivateIP: false,
            isDefault: false
        )
        let recvOnlyPatch = recvOnlyWithStaleClear.toUpdateRequest()
        XCTAssertNil(recvOnlyPatch.clearSMTPPassword)
        let existingAcct = EmailAccountDTO(id: "acc-1", emailAddress: "archive@corp.example", hasSMTPPassword: true)
        XCTAssertTrue(
            EmailAccountEditorSheetView.shouldPreTestBeforeSave(
                existingAccount: existingAcct,
                submission: recvOnlyWithStaleClear
            )
        )
    }

    // MARK: - 2. ReminderInspectorViewModel CRUD & WorkspaceStore SSE email_automation_updated Dispatch

    @MainActor
    func testReminderInspectorViewModelEmailAutomationsCRUDAndSSEDispatch() async throws {
        let schedulesJSON = Data("""
        {
          "data": {
            "active": [
              {
                "id": "sch-1",
                "user_id": "u-v43-p2",
                "bot_id": "bot-1",
                "title": "每日晨间简报",
                "instruction": "汇总今日待办",
                "kind": "daily",
                "timezone": "Asia/Shanghai",
                "time_of_day": "09:00",
                "status": "active",
                "consecutive_failures": 0,
                "created_by": "assistant",
                "created_at": "2026-12-31T08:00:00Z",
                "updated_at": "2026-12-31T08:00:00Z"
              }
            ],
            "paused": [],
            "completed": []
          }
        }
        """.utf8)
        let automationsJSON = Data("""
        {
          "data": {
            "active": [
              {
                "id": "auto-1",
                "bot_id": "bot-1",
                "account_id": "acc-gmail-1",
                "account_email": "alice@gmail.com",
                "title": "重要账单提醒",
                "folder": "INBOX",
                "from_filters": ["@stripe.com"],
                "subject_contains": ["Invoice"],
                "condition_prompt": "",
                "instruction": "提取金额和到期日",
                "silent_if_no_change": false,
                "status": "active",
                "pause_reason": "",
                "created_at": "2026-12-31T08:00:00Z",
                "updated_at": "2026-12-31T08:00:00Z"
              }
            ],
            "paused": [
              {
                "id": "auto-2",
                "bot_id": "bot-1",
                "account_id": "acc-gmail-1",
                "account_email": "alice@gmail.com",
                "title": "客户工单监控",
                "folder": "INBOX",
                "from_filters": [],
                "subject_contains": ["Urgent"],
                "condition_prompt": "需要立即回复的故障升级",
                "instruction": "给出应急排查步骤",
                "silent_if_no_change": true,
                "status": "paused",
                "pause_reason": "unread_spend_guard",
                "unread_streak": 3,
                "created_at": "2026-12-31T08:00:00Z",
                "updated_at": "2026-12-31T08:00:00Z"
              }
            ]
          }
        }
        """.utf8)
        let accountsJSON = Data("""
        {
          "data": {
            "email_accounts": [
              {
                "id": "acc-gmail-1",
                "provider_preset": "gmail",
                "display_name": "alice@gmail.com",
                "email_address": "alice@gmail.com",
                "username": "alice@gmail.com",
                "has_password": true,
                "imap_host": "imap.gmail.com",
                "imap_port": 993,
                "imap_tls_mode": "tls",
                "send_enabled": true,
                "smtp_host": "smtp.gmail.com",
                "smtp_port": 465,
                "smtp_tls_mode": "tls",
                "allow_private_ip": false,
                "is_default": true,
                "status": "connected",
                "created_at": "2026-12-31T08:00:00Z",
                "updated_at": "2026-12-31T08:00:00Z"
              }
            ],
            "max_per_user": 10
          }
        }
        """.utf8)
        let resumedAuto2JSON = Data("""
        {
          "data": {
            "id": "auto-2",
            "bot_id": "bot-1",
            "account_id": "acc-gmail-1",
            "account_email": "alice@gmail.com",
            "title": "客户工单监控",
            "folder": "INBOX",
            "from_filters": [],
            "subject_contains": ["Urgent"],
            "condition_prompt": "需要立即回复的故障升级",
            "instruction": "给出应急排查步骤",
            "silent_if_no_change": true,
            "status": "active",
            "pause_reason": "",
            "unread_streak": 0,
            "created_at": "2026-12-31T08:00:00Z",
            "updated_at": "2026-12-31T09:00:00Z"
          }
        }
        """.utf8)

        let (session, transport, suite) = try await makeSession(language: .zhCN) { req in
            switch (req.method, req.url.path) {
            case ("GET", "/v1/schedules"):
                return HTTPResponse(statusCode: 200, body: schedulesJSON)
            case ("GET", "/v1/email-automations"):
                return HTTPResponse(statusCode: 200, body: automationsJSON)
            case ("GET", "/v1/connections/email-accounts"):
                return HTTPResponse(statusCode: 200, body: accountsJSON)
            case ("PATCH", "/v1/email-automations/auto-2"):
                return HTTPResponse(statusCode: 200, body: resumedAuto2JSON)
            case ("DELETE", "/v1/email-automations/auto-1"):
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"deleted":true}}"#.utf8))
            default:
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
            }
        }
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        let vm = ReminderInspectorViewModel(session: session, botID: "bot-1")
        await vm.loadAll()
        XCTAssertEqual(vm.schedules.count, 1)
        XCTAssertEqual(vm.emailAutomations.count, 2)
        XCTAssertTrue(vm.hasConnectedEmailAccount)
        XCTAssertEqual(vm.emailAutomations[1].pauseReason, .unreadSpendGuard)

        let resumed = await vm.setEmailAutomationActive(vm.emailAutomations[1], isActive: true)
        XCTAssertTrue(resumed)
        XCTAssertEqual(vm.emailAutomations[1].status, .active)
        XCTAssertEqual(vm.emailAutomations[1].pauseReason, .none)

        let deleted = await vm.deleteEmailAutomation(vm.emailAutomations[0])
        XCTAssertTrue(deleted)
        XCTAssertEqual(vm.emailAutomations.count, 1)
        XCTAssertTrue(transport.requests.contains { $0.method == "DELETE" && $0.url.path == "/v1/email-automations/auto-1" })

        // Verify WorkspaceStore SSE dispatch posts .fairyEmailAutomationsDidUpdate with bot_id
        let workspace = WorkspaceStore(session: session)
        let exp = expectation(description: "SSE email_automation_updated posts notification")
        let token = NotificationCenter.default.addObserver(
            forName: .fairyEmailAutomationsDidUpdate,
            object: nil,
            queue: .main
        ) { note in
            if (note.userInfo?["bot_id"] as? String) == "bot-1" {
                exp.fulfill()
            }
        }
        defer { NotificationCenter.default.removeObserver(token) }

        let envJSON = Data("""
        {
          "event": "email_automation_updated",
          "user_id": "u-v43-p2",
          "change_seq": 99,
          "timestamp": "2026-12-31T10:00:00Z",
          "data": {
            "automation_id": "auto-2",
            "bot_id": "bot-1",
            "deleted": false
          }
        }
        """.utf8)
        let env = try FairyJSON.decoder.decode(SyncEventEnvelope.self, from: envJSON)
        await workspace.applySyncEnvelope(env)
        await fulfillment(of: [exp], timeout: 2.0)
    }

    // MARK: - 3. Offscreen @2x Visual Proof Capture (6 Snapshots, Zero System-Blue Leakage, Background Only)

    @MainActor
    func testV43Phase2VisualProof6RetinaSnapshotsZeroSystemBlue() async throws {
        let outputDir: URL? = (
            ProcessInfo.processInfo.environment["TEST_RUNNER_FAIRY_V43_P2_VISUAL_PROOF_DIR"]
                ?? ProcessInfo.processInfo.environment["FAIRY_V43_P2_VISUAL_PROOF_DIR"]
        ).flatMap { $0.isEmpty ? nil : URL(fileURLWithPath: $0, isDirectory: true) }

        let dualSchedulesZH = Data("""
        {
          "data": {
            "active": [
              {
                "id": "sch-zh-1",
                "user_id": "u-v43-p2",
                "bot_id": "bot-1",
                "title": "每日工作日报",
                "instruction": "整理今天完成的任务和明天计划",
                "kind": "weekdays",
                "timezone": "Asia/Shanghai",
                "time_of_day": "18:00",
                "status": "active",
                "consecutive_failures": 0,
                "created_by": "assistant",
                "created_at": "2026-12-31T08:00:00Z",
                "updated_at": "2026-12-31T08:00:00Z"
              }
            ],
            "paused": [],
            "completed": []
          }
        }
        """.utf8)
        let dualAutomationsZH = Data("""
        {
          "data": {
            "active": [
              {
                "id": "auto-zh-1",
                "bot_id": "bot-1",
                "account_id": "acc-1",
                "account_email": "alice@gmail.com",
                "title": "Stripe 账单与扣款监控",
                "folder": "INBOX",
                "from_filters": ["@stripe.com"],
                "subject_contains": ["Invoice", "Receipt"],
                "condition_prompt": "",
                "instruction": "提取金额、币种和扣款日期并提醒我核对",
                "silent_if_no_change": false,
                "status": "active",
                "pause_reason": "",
                "created_at": "2026-12-31T08:00:00Z",
                "updated_at": "2026-12-31T08:00:00Z"
              }
            ],
            "paused": [
              {
                "id": "auto-zh-2",
                "bot_id": "bot-1",
                "account_id": "acc-1",
                "account_email": "alice@gmail.com",
                "title": "VIP 客户报价询盘",
                "folder": "INBOX",
                "from_filters": ["@vip-client.com"],
                "subject_contains": ["报价", "SLA"],
                "condition_prompt": "客户询问紧急交付或合同续约",
                "instruction": "提取客户诉求并起草回复要点",
                "silent_if_no_change": true,
                "status": "paused",
                "pause_reason": "unread_spend_guard",
                "unread_streak": 3,
                "created_at": "2026-12-31T08:00:00Z",
                "updated_at": "2026-12-31T08:00:00Z"
              }
            ]
          }
        }
        """.utf8)
        let dualSchedulesEN = Data("""
        {
          "data": {
            "active": [
              {
                "id": "sch-en-1",
                "user_id": "u-v43-p2",
                "bot_id": "bot-1",
                "title": "Morning Standup Digest",
                "instruction": "Summarize priorities and blockers for the day",
                "kind": "weekdays",
                "timezone": "America/Los_Angeles",
                "time_of_day": "09:00",
                "status": "active",
                "consecutive_failures": 0,
                "created_by": "assistant",
                "created_at": "2026-12-31T08:00:00Z",
                "updated_at": "2026-12-31T08:00:00Z"
              }
            ],
            "paused": [],
            "completed": []
          }
        }
        """.utf8)
        let dualAutomationsEN = Data("""
        {
          "data": {
            "active": [
              {
                "id": "auto-en-1",
                "bot_id": "bot-1",
                "account_id": "acc-1",
                "account_email": "alice@gmail.com",
                "title": "Stripe Billing Alerts",
                "folder": "INBOX",
                "from_filters": ["@stripe.com"],
                "subject_contains": ["Invoice", "Receipt"],
                "condition_prompt": "",
                "instruction": "Extract amount, currency, and due date",
                "silent_if_no_change": false,
                "status": "active",
                "pause_reason": "",
                "created_at": "2026-12-31T08:00:00Z",
                "updated_at": "2026-12-31T08:00:00Z"
              }
            ],
            "paused": [
              {
                "id": "auto-en-2",
                "bot_id": "bot-1",
                "account_id": "acc-1",
                "account_email": "alice@gmail.com",
                "title": "Enterprise Escalation Watch",
                "folder": "INBOX",
                "from_filters": ["@enterprise.io"],
                "subject_contains": ["Urgent", "SLA"],
                "condition_prompt": "Customer reporting production outage",
                "instruction": "Summarize impact and draft triage response",
                "silent_if_no_change": true,
                "status": "paused",
                "pause_reason": "unread_spend_guard",
                "unread_streak": 3,
                "created_at": "2026-12-31T08:00:00Z",
                "updated_at": "2026-12-31T08:00:00Z"
              }
            ]
          }
        }
        """.utf8)
        let connectedAccountsJSON = Data("""
        {
          "data": {
            "email_accounts": [
              {
                "id": "acc-1",
                "provider_preset": "gmail",
                "display_name": "alice@gmail.com",
                "email_address": "alice@gmail.com",
                "username": "alice@gmail.com",
                "has_password": true,
                "imap_host": "imap.gmail.com",
                "imap_port": 993,
                "imap_tls_mode": "tls",
                "send_enabled": true,
                "smtp_host": "smtp.gmail.com",
                "smtp_port": 465,
                "smtp_tls_mode": "tls",
                "allow_private_ip": false,
                "is_default": true,
                "status": "connected",
                "created_at": "2026-12-31T08:00:00Z",
                "updated_at": "2026-12-31T08:00:00Z"
              }
            ],
            "max_per_user": 10
          }
        }
        """.utf8)
        let emptySchedulesJSON = Data(#"{"data":{"active":[],"paused":[],"completed":[]}}"#.utf8)
        let emptyAccountsJSON = Data(#"{"data":{"email_accounts":[],"max_per_user":10}}"#.utf8)
        let emptyAutomationsJSON = Data(#"{"data":{"active":[],"paused":[]}}"#.utf8)

        // 1. 01-inspector-reminders-dual-light-zh.png
        do {
            let (session, _, suite) = try await makeSession(language: .zhCN) { req in
                switch req.url.path {
                case "/v1/schedules": return HTTPResponse(statusCode: 200, body: dualSchedulesZH)
                case "/v1/email-automations": return HTTPResponse(statusCode: 200, body: dualAutomationsZH)
                case "/v1/connections/email-accounts": return HTTPResponse(statusCode: 200, body: connectedAccountsJSON)
                default: return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
                }
            }
            defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

            let vm = ReminderInspectorViewModel(session: session, botID: "bot-1")
            await vm.loadAll()
            XCTAssertEqual(vm.schedules.count, 1)
            XCTAssertEqual(vm.emailAutomations.count, 2)
            XCTAssertTrue(vm.hasConnectedEmailAccount)

            let view = ReminderInspectorView(session: session, botID: "bot-1", viewModel: vm)
                .frame(width: 320, height: 500)
                .background(FairyTheme.surfaceInspector)
                .environment(\.locale, session.languageCoordinator.locale)
            let rep = try renderOffscreenView(
                view,
                size: NSSize(width: 320, height: 500),
                dark: false,
                saveTo: outputDir?.appendingPathComponent("01-inspector-reminders-dual-light-zh.png")
            )
            XCTAssertEqual(countSystemBluePixels(in: rep), 0, "01 leaked system blue")
        }

        // 2. 02-inspector-reminders-dual-dark-en.png
        do {
            let (session, _, suite) = try await makeSession(language: .en) { req in
                switch req.url.path {
                case "/v1/schedules": return HTTPResponse(statusCode: 200, body: dualSchedulesEN)
                case "/v1/email-automations": return HTTPResponse(statusCode: 200, body: dualAutomationsEN)
                case "/v1/connections/email-accounts": return HTTPResponse(statusCode: 200, body: connectedAccountsJSON)
                default: return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
                }
            }
            defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

            let vm = ReminderInspectorViewModel(session: session, botID: "bot-1")
            await vm.loadAll()
            XCTAssertEqual(vm.schedules.count, 1)
            XCTAssertEqual(vm.emailAutomations.count, 2)
            XCTAssertTrue(vm.hasConnectedEmailAccount)

            let view = ReminderInspectorView(session: session, botID: "bot-1", viewModel: vm)
                .frame(width: 320, height: 500)
                .background(FairyTheme.surfaceInspector)
                .environment(\.locale, session.languageCoordinator.locale)
            let rep = try renderOffscreenView(
                view,
                size: NSSize(width: 320, height: 500),
                dark: true,
                saveTo: outputDir?.appendingPathComponent("02-inspector-reminders-dual-dark-en.png")
            )
            XCTAssertEqual(countSystemBluePixels(in: rep), 0, "02 leaked system blue")
        }

        // 3. 03-inspector-reminders-progressive-disclosure-light-zh.png
        // Proves 4-state progressive disclosure:
        // Left: schedules only (no Email Triggers section, no Connect Email bar -> 0px delta).
        // Right: email triggers only (empty Scheduled section hidden).
        do {
            let (sessionSchedOnly, _, suiteA) = try await makeSession(language: .zhCN) { req in
                switch req.url.path {
                case "/v1/schedules": return HTTPResponse(statusCode: 200, body: dualSchedulesZH)
                case "/v1/email-automations": return HTTPResponse(statusCode: 200, body: emptyAutomationsJSON)
                case "/v1/connections/email-accounts": return HTTPResponse(statusCode: 200, body: emptyAccountsJSON)
                default: return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
                }
            }
            defer { UserDefaults(suiteName: suiteA)?.removePersistentDomain(forName: suiteA) }

            let (sessionEmailOnly, _, suiteB) = try await makeSession(language: .zhCN) { req in
                switch req.url.path {
                case "/v1/schedules": return HTTPResponse(statusCode: 200, body: emptySchedulesJSON)
                case "/v1/email-automations": return HTTPResponse(statusCode: 200, body: dualAutomationsZH)
                case "/v1/connections/email-accounts": return HTTPResponse(statusCode: 200, body: connectedAccountsJSON)
                default: return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
                }
            }
            defer { UserDefaults(suiteName: suiteB)?.removePersistentDomain(forName: suiteB) }

            let vmSchedOnly = ReminderInspectorViewModel(session: sessionSchedOnly, botID: "bot-1")
            await vmSchedOnly.loadAll()
            XCTAssertEqual(vmSchedOnly.schedules.count, 1)
            XCTAssertTrue(vmSchedOnly.emailAutomations.isEmpty)

            let vmEmailOnly = ReminderInspectorViewModel(session: sessionEmailOnly, botID: "bot-1")
            await vmEmailOnly.loadAll()
            XCTAssertTrue(vmEmailOnly.schedules.isEmpty)
            XCTAssertEqual(vmEmailOnly.emailAutomations.count, 2)

            let combined = HStack(spacing: 12) {
                ReminderInspectorView(session: sessionSchedOnly, botID: "bot-1", viewModel: vmSchedOnly)
                    .frame(width: 310, height: 420)
                    .background(FairyTheme.surfaceInspector, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                    .overlay(
                        RoundedRectangle(cornerRadius: 10, style: .continuous)
                            .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
                    )
                    .environment(\.locale, sessionSchedOnly.languageCoordinator.locale)

                ReminderInspectorView(session: sessionEmailOnly, botID: "bot-1", viewModel: vmEmailOnly)
                    .frame(width: 310, height: 420)
                    .background(FairyTheme.surfaceInspector, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                    .overlay(
                        RoundedRectangle(cornerRadius: 10, style: .continuous)
                            .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
                    )
                    .environment(\.locale, sessionEmailOnly.languageCoordinator.locale)
            }
            .padding(14)
            .frame(width: 660, height: 448)
            .background(FairyTheme.surfaceCanvas)

            let rep = try renderOffscreenView(
                combined,
                size: NSSize(width: 660, height: 448),
                dark: false,
                saveTo: outputDir?.appendingPathComponent("03-inspector-reminders-progressive-disclosure-light-zh.png")
            )
            XCTAssertEqual(countSystemBluePixels(in: rep), 0, "03 leaked system blue")
        }

        // 4. 04-email-automation-editor-spend-guard-light-zh.png
        do {
            let (session, _, suite) = try await makeSession(language: .zhCN)
            defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }
            let vm = ReminderInspectorViewModel(session: session, botID: "bot-1")
            let autoZH = EmailAutomationDTO(
                id: "auto-zh-2",
                botID: "bot-1",
                accountID: "acc-1",
                accountEmail: "alice@gmail.com",
                title: "VIP 客户报价询盘",
                folder: "INBOX",
                fromFilters: ["@vip-client.com"],
                subjectContains: ["报价", "SLA"],
                conditionPrompt: "客户询问紧急交付或合同续约",
                instruction: "提取客户诉求、涉及产品及截止时间，并起草 3 条回复要点。",
                silentIfNoChange: true,
                status: .paused,
                pauseReason: .unreadSpendGuard,
                unreadStreak: 3,
                lastTriggeredAt: Date(timeIntervalSince1970: 1_767_168_000)
            )
            let editor = EmailAutomationEditorSheetView(
                automation: autoZH,
                viewModel: vm,
                l10n: session.languageCoordinator,
                onDismiss: {}
            )
            let rep = try renderOffscreenView(
                editor,
                size: NSSize(width: 440, height: 656),
                dark: false,
                saveTo: outputDir?.appendingPathComponent("04-email-automation-editor-spend-guard-light-zh.png")
            )
            XCTAssertEqual(countSystemBluePixels(in: rep), 0, "04 leaked system blue")
        }

        // 5. 05-email-automation-editor-spend-guard-dark-en.png
        do {
            let (session, _, suite) = try await makeSession(language: .en)
            defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }
            let vm = ReminderInspectorViewModel(session: session, botID: "bot-1")
            let autoEN = EmailAutomationDTO(
                id: "auto-en-2",
                botID: "bot-1",
                accountID: "acc-1",
                accountEmail: "alice@gmail.com",
                title: "Enterprise Escalation Watch",
                folder: "INBOX",
                fromFilters: ["@enterprise.io"],
                subjectContains: ["Urgent", "SLA"],
                conditionPrompt: "Customer reporting production outage or SLA breach",
                instruction: "Summarize customer impact, affected services, and draft a concise triage reply.",
                silentIfNoChange: true,
                status: .paused,
                pauseReason: .unreadSpendGuard,
                unreadStreak: 3,
                lastTriggeredAt: Date(timeIntervalSince1970: 1_767_168_000)
            )
            let editor = EmailAutomationEditorSheetView(
                automation: autoEN,
                viewModel: vm,
                l10n: session.languageCoordinator,
                onDismiss: {}
            )
            let rep = try renderOffscreenView(
                editor,
                size: NSSize(width: 440, height: 656),
                dark: true,
                saveTo: outputDir?.appendingPathComponent("05-email-automation-editor-spend-guard-dark-en.png")
            )
            XCTAssertEqual(countSystemBluePixels(in: rep), 0, "05 leaked system blue")
        }

        // 6. 06-system-events-envelope-vs-clock-light-dark.png
        do {
            let emailCreatedMsg = MessageDTO(
                id: "m-ev-1", botID: "bot-1", userID: "u-1", seq: 1,
                role: .systemEvent, content: "", status: .completed,
                systemEvent: SystemEventDTO(type: .emailAutomationChanged, action: .created, automationID: "a-1", title: "Stripe 账单监控")
            )
            let emailPausedZHMsg = MessageDTO(
                id: "m-ev-2", botID: "bot-1", userID: "u-1", seq: 2,
                role: .systemEvent, content: "", status: .completed,
                systemEvent: SystemEventDTO(type: .emailAutomationChanged, action: .paused, automationID: "a-2", title: "VIP 客户报价询盘", reason: "unread_spend_guard")
            )
            let emailPausedENMsg = MessageDTO(
                id: "m-ev-3", botID: "bot-1", userID: "u-1", seq: 3,
                role: .systemEvent, content: "", status: .completed,
                systemEvent: SystemEventDTO(type: .emailAutomationChanged, action: .paused, automationID: "a-3", title: "Enterprise Escalation Watch", reason: "unread_spend_guard")
            )
            let scheduleMsg = MessageDTO(
                id: "m-ev-4", botID: "bot-1", userID: "u-1", seq: 4,
                role: .systemEvent, content: "", status: .completed,
                systemEvent: SystemEventDTO(type: .scheduleChanged, action: .created, scheduleID: "s-1", title: "Morning Standup Digest")
            )

            XCTAssertEqual(SystemEventFormatter.systemImageName(for: emailCreatedMsg), "envelope")
            XCTAssertEqual(SystemEventFormatter.systemImageName(for: emailPausedZHMsg), "envelope")
            XCTAssertEqual(SystemEventFormatter.systemImageName(for: scheduleMsg), "clock")

            let scene = VStack(spacing: 14) {
                VStack(spacing: 8) {
                    SystemEventRowSwiftUIView(
                        text: SystemEventFormatter.displayText(for: emailCreatedMsg, locale: "zh-Hans"),
                        iconName: SystemEventFormatter.systemImageName(for: emailCreatedMsg)
                    )
                    SystemEventRowSwiftUIView(
                        text: SystemEventFormatter.displayText(for: emailPausedZHMsg, locale: "zh-Hans"),
                        iconName: SystemEventFormatter.systemImageName(for: emailPausedZHMsg)
                    )
                    SystemEventRowSwiftUIView(
                        text: SystemEventFormatter.displayText(for: emailPausedENMsg, locale: "en"),
                        iconName: SystemEventFormatter.systemImageName(for: emailPausedENMsg)
                    )
                    SystemEventRowSwiftUIView(
                        text: SystemEventFormatter.displayText(for: scheduleMsg, locale: "en"),
                        iconName: SystemEventFormatter.systemImageName(for: scheduleMsg)
                    )
                }
                .padding(16)
                .background(FairyTheme.surfaceCanvas, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                .environment(\.colorScheme, .light)

                VStack(spacing: 8) {
                    SystemEventRowSwiftUIView(
                        text: SystemEventFormatter.displayText(for: emailCreatedMsg, locale: "zh-Hans"),
                        iconName: SystemEventFormatter.systemImageName(for: emailCreatedMsg)
                    )
                    SystemEventRowSwiftUIView(
                        text: SystemEventFormatter.displayText(for: emailPausedZHMsg, locale: "zh-Hans"),
                        iconName: SystemEventFormatter.systemImageName(for: emailPausedZHMsg)
                    )
                    SystemEventRowSwiftUIView(
                        text: SystemEventFormatter.displayText(for: emailPausedENMsg, locale: "en"),
                        iconName: SystemEventFormatter.systemImageName(for: emailPausedENMsg)
                    )
                    SystemEventRowSwiftUIView(
                        text: SystemEventFormatter.displayText(for: scheduleMsg, locale: "en"),
                        iconName: SystemEventFormatter.systemImageName(for: scheduleMsg)
                    )
                }
                .padding(16)
                .background(Color(nsColor: NSColor(calibratedWhite: 0.08, alpha: 1.0)), in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                .environment(\.colorScheme, .dark)
            }
            .padding(16)
            .frame(width: 620, height: 360)
            .background(FairyTheme.surfaceInspector)

            let rep = try renderOffscreenView(
                scene,
                size: NSSize(width: 620, height: 360),
                dark: false,
                saveTo: outputDir?.appendingPathComponent("06-system-events-envelope-vs-clock-light-dark.png")
            )
            XCTAssertEqual(countSystemBluePixels(in: rep), 0, "06 leaked system blue")
        }
    }
}
