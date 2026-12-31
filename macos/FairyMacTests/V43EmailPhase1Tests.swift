import AppKit
import FairyCore
import Foundation
import SwiftUI
import XCTest
@testable import Fairy

final class V43EmailPhase1Tests: XCTestCase {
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
        let suite = "com.eloxt.fairy.tests.v43email.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        let l10n = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        l10n.setPreference(language)

        let now = Date()
        let user = UserDTO(
            id: "u-v43-1",
            email: "v43@fairy.test",
            nickname: "Email Tester",
            role: .user,
            status: .active,
            tokenVersion: 1,
            createdAt: now,
            updatedAt: now
        )
        let loginData = try FairyJSON.encoder.encode(
            APIResponse(
                data: AuthResponse(
                    accessToken: "acc-v43",
                    accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-v43",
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
        try await session.login(email: "v43@fairy.test", password: "password123")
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
    private func findSubviews<T: NSView>(ofType type: T.Type, in root: NSView) -> [T] {
        var result: [T] = []
        if let typed = root as? T {
            result.append(typed)
        }
        for sub in root.subviews {
            result.append(contentsOf: findSubviews(ofType: type, in: sub))
        }
        return result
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
        pumpRunLoop(0.10)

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

    private func makeSampleEmailSendApproval(
        status: ToolApprovalStatus,
        allowRememberForTurn: Bool? = false,
        executionTarget: String? = "server",
        mode: String? = nil,
        resultSummary: String? = nil,
        errorMessage: String? = nil
    ) -> ToolApprovalDTO {
        // 135 Chinese chars (< 180 chars) to prove CJK-aware expand toggle triggers for 5-line Chinese emails.
        let zhBody = [
            "各位好，附件是 Q3 董事会汇报材料终版，包含最新的 ARR 留存曲线、毛利率拆解与 V4.3 托管邮箱一期上线里程碑。",
            "烦请在周四上午 10:00 同步会前审阅第 7 至第 14 页预算条目，并在文档批注区留下修订意见，我们会在会前统一汇总确认。"
        ].joined(separator: "\n")

        var uiMeta: [String: JSONValue] = ["connector_icon": .string("envelope")]
        if let mode {
            uiMeta["mode"] = .string(mode)
        }

        return ToolApprovalDTO(
            id: "apr-email-\(status.rawValue)",
            botID: "bot-1",
            messageID: "msg-1",
            sourceKey: "email:acc-gmail-1",
            serviceLabel: "alice@gmail.com",
            toolName: "email_send",
            humanTitle: "发送邮件",
            humanFields: [
                ToolApprovalFieldDTO(label: "from", value: "alice@gmail.com"),
                ToolApprovalFieldDTO(label: "to", value: "alice@example.com, bob@example.com"),
                ToolApprovalFieldDTO(label: "cc", value: "cfo@example.com"),
                ToolApprovalFieldDTO(label: "subject", value: "[紧急] Q3 财报审批（请周四前确认）"),
                ToolApprovalFieldDTO(label: "body", value: zhBody, expandable: true),
                ToolApprovalFieldDTO(label: "attachments", value: "Q3-Board-Deck.pdf (2.4 MB)"),
            ],
            riskLevel: .write,
            allowRememberForTurn: allowRememberForTurn,
            status: status,
            resultSummary: resultSummary,
            errorMessage: errorMessage,
            executionTarget: executionTarget,
            uiMeta: uiMeta,
            createdAt: Date()
        )
    }

    // MARK: - 1. EmailAccountFormSubmission Request Mapping (Blank Password, Receive-Only, Independent SMTP Auth)

    func testEmailAccountFormSubmissionCreateUpdateAndTestRequests() {
        let submission = EmailAccountFormSubmission(
            providerPreset: "qq",
            displayName: "QQ Work",
            emailAddress: "demo@qq.com",
            username: "demo@qq.com",
            password: "",
            sendEnabled: false,
            imapHost: "imap.qq.com",
            imapPort: 993,
            imapTLSMode: .tls,
            smtpHost: "smtp.qq.com",
            smtpPort: 465,
            smtpTLSMode: .tls,
            allowPrivateIP: false,
            isDefault: true
        )

        let updateReq = submission.toUpdateRequest()
        XCTAssertNil(updateReq.password, "Blank password must be omitted on PATCH to preserve stored SecretBox credential")
        XCTAssertEqual(updateReq.providerPreset, "qq")
        XCTAssertEqual(updateReq.imapPort, 993)
        XCTAssertEqual(updateReq.sendEnabled, false)
        XCTAssertEqual(updateReq.smtpPort, 0)
        XCTAssertEqual(updateReq.isDefault, true)

        let testReq = submission.toTestRequest(accountID: "acc-qq-1")
        XCTAssertEqual(testReq.accountID, "acc-qq-1")
        XCTAssertEqual(testReq.emailAddress, "demo@qq.com")
        XCTAssertEqual(testReq.sendEnabled, false)

        let createSub = EmailAccountFormSubmission(
            providerPreset: "custom",
            displayName: "",
            emailAddress: "alice@corp.example",
            username: "imap-user",
            password: "imap-password-16ch",
            sendEnabled: true,
            imapHost: "imap.corp.example",
            imapPort: 993,
            imapTLSMode: .tls,
            smtpHost: "smtp.corp.example",
            smtpPort: 465,
            smtpTLSMode: .tls,
            smtpUsername: "smtp-relay-user",
            smtpPassword: "smtp-relay-password",
            allowPrivateIP: false,
            isDefault: false
        )
        let createReq = createSub.toCreateRequest()
        XCTAssertNil(createReq.displayName)
        XCTAssertEqual(createReq.username, "imap-user")
        XCTAssertEqual(createReq.password, "imap-password-16ch")
        XCTAssertEqual(createReq.smtpUsername, "smtp-relay-user")
        XCTAssertEqual(createReq.smtpPassword, "smtp-relay-password")
        XCTAssertFalse(createReq.skipTest)

        // R2-P2-8: New account creation skips redundant /test pre-call (server tests once inside createEmailAccount).
        XCTAssertFalse(EmailAccountEditorSheetView.shouldPreTestBeforeSave(existingAccount: nil, submission: createSub))
        let existingAcct = EmailAccountDTO(id: "acc-1", emailAddress: "alice@corp.example", hasSMTPPassword: true)
        XCTAssertTrue(EmailAccountEditorSheetView.shouldPreTestBeforeSave(existingAccount: existingAcct, submission: submission))

        // R2-P2-11: Clear custom SMTP password maps clear_smtp_password=true, omits smtpPassword, and relies on server update test.
        let clearSMTPSub = EmailAccountFormSubmission(
            providerPreset: "custom",
            displayName: "Corp",
            emailAddress: "alice@corp.example",
            username: "alice@corp.example",
            password: "",
            sendEnabled: true,
            imapHost: "imap.corp.example",
            imapPort: 993,
            imapTLSMode: .tls,
            smtpHost: "smtp.corp.example",
            smtpPort: 465,
            smtpTLSMode: .tls,
            smtpUsername: "",
            smtpPassword: "should-be-omitted",
            clearSMTPPassword: true,
            allowPrivateIP: false,
            isDefault: true
        )
        let clearUpdateReq = clearSMTPSub.toUpdateRequest()
        XCTAssertEqual(clearUpdateReq.clearSMTPPassword, true)
        XCTAssertNil(clearUpdateReq.smtpPassword)
        XCTAssertFalse(EmailAccountEditorSheetView.shouldPreTestBeforeSave(existingAccount: existingAcct, submission: clearSMTPSub))
    }

    // MARK: - 2. Real Go Wire Contract, ConnectionsModalViewModel CRUD & WS connection_updated Refresh

    @MainActor
    func testConnectionsModalViewModelRealGoWireContractAndWSRefresh() async throws {
        // Real Go JSON: omits consecutive_failures (zero/omitted), uses name_zh/name_en, omits requires_imap_id on Gmail.
        let overviewJSON = Data("""
        {
          "data": {
            "oauth_connectors": [],
            "shared_mcp_servers": [],
            "personal_mcp_servers": [],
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
                "automation_count": 2,
                "created_at": "2026-12-31T08:00:00Z",
                "updated_at": "2026-12-31T08:00:00Z"
              }
            ],
            "personal_policy": {
              "allow_personal_mcp": true,
              "max_per_user": 10
            },
            "total_personal_mcp_count": 0
          }
        }
        """.utf8)
        let presetsJSON = Data("""
        {
          "data": {
            "presets": [
              {
                "preset_id": "gmail",
                "name_zh": "Gmail",
                "name_en": "Gmail",
                "domains": ["gmail.com"],
                "imap_host": "imap.gmail.com",
                "imap_port": 993,
                "imap_tls_mode": "tls",
                "smtp_host": "smtp.gmail.com",
                "smtp_port": 465,
                "smtp_tls_mode": "tls",
                "auth_hint_zh": "请使用应用专用密码",
                "auth_hint_en": "Use a 16-character App Password"
              }
            ]
          }
        }
        """.utf8)
        let testOKJSON = Data("""
        {
          "data": {
            "ok": true,
            "imap_ok": true,
            "smtp_ok": false,
            "smtp_skipped": true,
            "imap_latency_ms": 42,
            "folder_count": 7
          }
        }
        """.utf8)
        let emptyOverviewJSON = Data("""
        {
          "data": {
            "oauth_connectors": [],
            "shared_mcp_servers": [],
            "personal_mcp_servers": [],
            "email_accounts": [],
            "personal_policy": {
              "allow_personal_mcp": true,
              "max_per_user": 10
            },
            "total_personal_mcp_count": 0
          }
        }
        """.utf8)

        final class StateBox: @unchecked Sendable {
            private let lock = NSLock()
            private var deleted = false
            private var overviewCalls = 0
            var isDeleted: Bool { lock.withLock { deleted } }
            var getOverviewCount: Int { lock.withLock { overviewCalls } }
            func markDeleted() { lock.withLock { deleted = true } }
            func recordOverviewCall() { lock.withLock { overviewCalls += 1 } }
        }
        let stateBox = StateBox()

        let (session, transport, suite) = try await makeSession(language: .en) { req in
            switch (req.method, req.url.path) {
            case ("GET", "/v1/connections"):
                stateBox.recordOverviewCall()
                return HTTPResponse(statusCode: 200, body: stateBox.isDeleted ? emptyOverviewJSON : overviewJSON)
            case ("GET", "/v1/connections/email-presets"):
                return HTTPResponse(statusCode: 200, body: presetsJSON)
            case ("POST", "/v1/connections/email-accounts/acc-gmail-1/test"):
                return HTTPResponse(statusCode: 200, body: testOKJSON)
            case ("DELETE", "/v1/connections/email-accounts/acc-gmail-1"):
                stateBox.markDeleted()
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"deleted":true}}"#.utf8))
            default:
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
            }
        }
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        let controller = ConnectionsModalController(session: session)
        let vm = controller.viewModel
        await vm.loadOverview()
        XCTAssertEqual(vm.emailAccounts.count, 1)
        let acct = try XCTUnwrap(vm.emailAccounts.first)
        XCTAssertEqual(acct.emailAddress, "alice@gmail.com")
        XCTAssertEqual(acct.consecutiveFailures, 0)
        XCTAssertEqual(acct.automationCount, 2)
        XCTAssertEqual(acct.primaryTitle, "alice@gmail.com")
        XCTAssertNil(acct.secondarySubtitle)
        XCTAssertEqual(vm.emailPresets.count, 1)
        XCTAssertFalse(vm.emailPresets[0].requiresIMAPID)

        // Cascade warning check for automationCount > 0 (P2-9)
        let cascadeMsg = ConnectionsModalController.deleteEmailAccountMessage(for: acct, l10n: session.languageCoordinator)
        XCTAssertTrue(cascadeMsg.contains("2"))

        // WS connection_updated notification must trigger live reload when window is visible
        let win = try XCTUnwrap(controller.window)
        win.setFrame(NSRect(x: -2400, y: 120, width: 760, height: 640), display: true)
        win.orderBack(nil)
        XCTAssertTrue(win.isVisible)
        let beforeWSCount = stateBox.getOverviewCount
        NotificationCenter.default.post(name: .fairyConnectionsDidUpdate, object: nil)
        try await Task.sleep(nanoseconds: 200_000_000)
        XCTAssertGreaterThan(stateBox.getOverviewCount, beforeWSCount, "connection_updated must trigger Connections overview reload")
        win.orderOut(nil)
        controller.closeModal()

        await vm.testEmailAccount(acct)
        XCTAssertTrue(transport.requests.contains(where: { $0.method == "POST" && $0.url.path == "/v1/connections/email-accounts/acc-gmail-1/test" }))
        XCTAssertNil(vm.errorMessage)
        XCTAssertTrue(vm.statusBannerMessage?.contains("Read-only") == true)

        await vm.deleteEmailAccount(acct)
        XCTAssertTrue(transport.requests.contains(where: { $0.method == "DELETE" && $0.url.path == "/v1/connections/email-accounts/acc-gmail-1" }))
        XCTAssertTrue(vm.emailAccounts.isEmpty)
    }

    // MARK: - 3. ToolApprovalCardView: Guardrails, Formatter Bypass, Nil AllowRemember, Preset Guard

    @MainActor
    func testToolApprovalCardEnforcesEmailSendGuardrailsAndFormatterBypass() throws {
        let suite = "com.eloxt.fairy.tests.v43approval.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }
        let l10n = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        l10n.setPreference(.en)

        // P1-10: Email fields bypass ToolApprovalFieldFormatter so bracketed subjects & templates stay verbatim.
        let bracketSubject = ToolApprovalFieldDTO(label: "subject", value: "[紧急] 财务审批")
        let braceTemplate = ToolApprovalFieldDTO(label: "subject", value: "{模板} 月报通知")
        XCTAssertEqual(
            ToolApprovalCardView.displayFieldValue(for: bracketSubject, isEmailApproval: true, locale: "zh-Hans"),
            "[紧急] 财务审批"
        )
        XCTAssertEqual(
            ToolApprovalCardView.displayFieldValue(for: braceTemplate, isEmailApproval: true, locale: "zh-Hans"),
            "{模板} 月报通知"
        )
        // Non-email JSON field still gets formatted.
        let jsonField = ToolApprovalFieldDTO(label: "target", value: #"{"fileName":"report.pdf","id":"11111111-1111-1111-1111-111111111111"}"#)
        XCTAssertEqual(
            ToolApprovalCardView.displayFieldValue(for: jsonField, isEmailApproval: false, locale: "en"),
            "report.pdf"
        )

        // R2-P1-3: Snapshot-based preset guard survives async SwiftUI .onChange echoes while still locking genuine manual edits.
        let gmailPreset = try XCTUnwrap(EmailProviderPresetDTO.builtInFallbackPresets.first { $0.presetID == "gmail" })
        var presetGuard = EmailFormPresetGuard(
            isEditingExisting: false,
            initialPresetID: gmailPreset.presetID,
            initialSnapshot: .init(preset: gmailPreset)
        )
        let inferredQQ = try XCTUnwrap(presetGuard.inferredPresetOnEmailChange(email: "foo@qq.com", currentPresetID: "gmail"))
        XCTAssertEqual(inferredQQ.presetID, "qq")
        let qqSnap = EmailFormPresetGuard.ServerSnapshot(preset: inferredQQ)
        presetGuard.recordProgrammaticPresetApply(presetID: "qq", snapshot: qqSnap)
        XCTAssertFalse(presetGuard.handlePresetSelectionChange(newPresetID: "qq"))
        XCTAssertFalse(presetGuard.handleServerFieldChange(current: qqSnap))
        XCTAssertEqual(presetGuard.inferredPresetOnEmailChange(email: "foo@163.com", currentPresetID: "qq")?.presetID, "netease_163")
        var editedSnap = qqSnap
        editedSnap.imapHost = "imap.manual.local"
        XCTAssertTrue(presetGuard.handleServerFieldChange(current: editedSnap))
        XCTAssertNil(presetGuard.inferredPresetOnEmailChange(email: "u@gmail.com", currentPresetID: "qq"))

        // R2-P2-10: .unknown terminal receipt exposes sanitized detail (suppressing Han in EN).
        let unknownReceipt = makeSampleEmailSendApproval(
            status: .unknown("uncertain"),
            allowRememberForTurn: false,
            errorMessage: "Connection dropped after SMTP DATA; check your Sent folder before retrying."
        )
        XCTAssertEqual(
            ToolApprovalCardView.terminalReceiptDetail(for: unknownReceipt, locale: "en"),
            "Connection dropped after SMTP DATA; check your Sent folder before retrying."
        )

        // 3a. email_send with allowRememberForTurn == nil OR false MUST NOT render any checkbox button.
        for rememberFlag in [nil as Bool?, false] {
            let emailPending = makeSampleEmailSendApproval(status: .pending, allowRememberForTurn: rememberFlag)
            let pendingWindow = ActiveKeyTestWindow(
                contentRect: NSRect(x: -2400, y: 200, width: 460, height: 360),
                styleMask: [.titled],
                backing: .buffered,
                defer: false
            )
            pendingWindow.isReleasedWhenClosed = false
            let pendingHost = NSHostingView(
                rootView: ToolApprovalCardView(
                    approval: emailPending,
                    session: nil,
                    threadStore: nil,
                    l10n: l10n,
                    onApprove: { _ in },
                    onCancel: {},
                    onStop: {}
                )
                .frame(width: 440)
                .padding(10)
            )
            pendingHost.frame = NSRect(x: 0, y: 0, width: 460, height: 360)
            pendingWindow.contentView = pendingHost
            pendingWindow.orderBack(nil)
            pendingHost.layoutSubtreeIfNeeded()
            pumpRunLoop(0.08)

            let pendingButtons = findSubviews(ofType: NSButton.self, in: pendingHost)
            let checkboxes = pendingButtons.filter { $0.title.localizedCaseInsensitiveContains("turn") || $0.title.contains("本轮") }
            XCTAssertTrue(checkboxes.isEmpty, "email_send (allowRememberForTurn=\(String(describing: rememberFlag))) must never show remember checkbox")
            pendingWindow.orderOut(nil)
            pendingWindow.close()
        }

        // 3b. email_send executing on server (executionTarget == "server") MUST hide the Stop button.
        let emailExecuting = makeSampleEmailSendApproval(status: .executing, allowRememberForTurn: false, executionTarget: "server")
        let execWindow = ActiveKeyTestWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 460, height: 280),
            styleMask: [.titled],
            backing: .buffered,
            defer: false
        )
        execWindow.isReleasedWhenClosed = false
        let execHost = NSHostingView(
            rootView: ToolApprovalCardView(
                approval: emailExecuting,
                session: nil,
                threadStore: nil,
                l10n: l10n,
                onApprove: { _ in },
                onCancel: {},
                onStop: {}
            )
            .frame(width: 440)
            .padding(10)
        )
        execHost.frame = NSRect(x: 0, y: 0, width: 460, height: 280)
        execWindow.contentView = execHost
        execWindow.orderBack(nil)
        execHost.layoutSubtreeIfNeeded()
        pumpRunLoop(0.08)

        let execButtons = findSubviews(ofType: NSButton.self, in: execHost)
        let stopButtons = execButtons.filter { $0.title == l10n.localized("chat.approval.stop") }
        XCTAssertTrue(stopButtons.isEmpty, "Server-side email_send execution must not display a Stop button")
        execWindow.orderOut(nil)
        execWindow.close()

        // 3c. Failed email_send terminal receipt MUST be frameless with ZERO retry buttons.
        let emailFailed = makeSampleEmailSendApproval(
            status: .failed,
            allowRememberForTurn: false,
            errorMessage: "SMTP 535 Authentication failed: authorization code expired or revoked by provider"
        )
        let failedWindow = ActiveKeyTestWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 460, height: 80),
            styleMask: [.titled],
            backing: .buffered,
            defer: false
        )
        failedWindow.isReleasedWhenClosed = false
        let failedHost = NSHostingView(
            rootView: ToolApprovalCardView(
                approval: emailFailed,
                session: nil,
                threadStore: nil,
                l10n: l10n,
                onApprove: { _ in },
                onCancel: {},
                onStop: {}
            )
            .frame(width: 440)
            .padding(10)
        )
        failedHost.frame = NSRect(x: 0, y: 0, width: 460, height: 80)
        failedWindow.contentView = failedHost
        failedWindow.orderBack(nil)
        failedHost.layoutSubtreeIfNeeded()
        pumpRunLoop(0.08)

        let failedButtons = findSubviews(ofType: NSButton.self, in: failedHost)
        XCTAssertTrue(failedButtons.isEmpty, "Terminal failed email receipt must have zero retry/action buttons")
        failedWindow.orderOut(nil)
        failedWindow.close()
    }

    // MARK: - 4. Offscreen @2x Visual Proof Capture (Light & Dark, Zero System-Blue Leakage, Background Only)

    @MainActor
    func testV43Phase1VisualProofRetinaCaptureLightAndDark() async throws {
        let outputDir: URL? = (
            ProcessInfo.processInfo.environment["TEST_RUNNER_FAIRY_VISUAL_PROOF_DIR"]
                ?? ProcessInfo.processInfo.environment["FAIRY_VISUAL_PROOF_DIR"]
        ).flatMap { $0.isEmpty ? nil : URL(fileURLWithPath: $0, isDirectory: true) }

        let sampleOverview = Data("""
        {
          "data": {
            "oauth_connectors": [],
            "shared_mcp_servers": [],
            "personal_mcp_servers": [],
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
              },
              {
                "id": "acc-qq-2",
                "provider_preset": "qq",
                "display_name": "QQ 个人邮箱",
                "email_address": "alice@qq.com",
                "username": "alice@qq.com",
                "has_password": true,
                "imap_host": "imap.qq.com",
                "imap_port": 993,
                "imap_tls_mode": "tls",
                "send_enabled": true,
                "smtp_host": "smtp.qq.com",
                "smtp_port": 465,
                "smtp_tls_mode": "tls",
                "allow_private_ip": false,
                "is_default": false,
                "status": "needs_reauth",
                "last_error": "邮箱认证失败，请检查账号密码或客户端授权码后重试。",
                "consecutive_failures": 2,
                "automation_count": 2,
                "created_at": "2026-12-31T08:05:00Z",
                "updated_at": "2026-12-31T08:05:00Z"
              },
              {
                "id": "acc-yeah-3",
                "provider_preset": "netease_yeah",
                "display_name": "账单通知收件箱",
                "email_address": "alerts@yeah.net",
                "username": "alerts@yeah.net",
                "has_password": true,
                "imap_host": "imap.yeah.net",
                "imap_port": 993,
                "imap_tls_mode": "tls",
                "send_enabled": false,
                "smtp_host": "",
                "smtp_port": 0,
                "smtp_tls_mode": "tls",
                "allow_private_ip": false,
                "is_default": false,
                "status": "connected",
                "created_at": "2026-12-31T08:10:00Z",
                "updated_at": "2026-12-31T08:10:00Z"
              }
            ],
            "personal_policy": {
              "allow_personal_mcp": true,
              "max_per_user": 10
            },
            "total_personal_mcp_count": 0
          }
        }
        """.utf8)

        let (session, _, suite) = try await makeSession(language: .zhCN) { req in
            if req.url.path == "/v1/connections" {
                return HTTPResponse(statusCode: 200, body: sampleOverview)
            }
            return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }
        let l10n = session.languageCoordinator

        // 1. Connections Modal -> Email Section (Light & Dark): de-noised rows, non-duplicating title, .borderless +
        let connectionsWC = ConnectionsModalController(session: session)
        let connectionsWin = try XCTUnwrap(connectionsWC.window)
        connectionsWin.setFrame(NSRect(x: -2400, y: 120, width: 760, height: 640), display: true)
        await connectionsWC.viewModel.loadOverview()
        for (dark, filename) in [(false, "01-connections-email-light.png"), (true, "02-connections-email-dark.png")] {
            connectionsWin.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
            connectionsWin.orderBack(nil)
            connectionsWin.contentView?.layoutSubtreeIfNeeded()
            connectionsWin.displayIfNeeded()
            pumpRunLoop(0.14)
            let captureView = try XCTUnwrap(connectionsWin.contentView)
            let rep = try makeRetinaBitmapRep(for: captureView)
            XCTAssertEqual(countSystemBluePixels(in: rep), 0, "Connections email modal leaked system blue in \(filename)")
            if let outputDir {
                try FileManager.default.createDirectory(at: outputDir, withIntermediateDirectories: true)
                let png = try XCTUnwrap(rep.representation(using: .png, properties: [:]))
                try png.write(to: outputDir.appendingPathComponent(filename), options: .atomic)
            }
        }
        connectionsWin.orderOut(nil)
        connectionsWC.closeModal()

        // 2. Edit Email Account Sheet with QQ Preset, Reauth Banner, Eye Toggle, Dynamic Height & Merged Primary CTA (Light & Dark)
        let qqDraft = EmailAccountDTO(
            id: "acc-qq-preview",
            providerPreset: "qq",
            displayName: "QQ 个人邮箱",
            emailAddress: "alice@qq.com",
            username: "alice@qq.com",
            imapHost: "imap.qq.com",
            imapPort: 993,
            imapTLSMode: .tls,
            sendEnabled: true,
            smtpHost: "smtp.qq.com",
            smtpPort: 465,
            smtpTLSMode: .tls,
            allowPrivateIP: false,
            isDefault: true,
            status: .needsReauth,
            lastError: "邮箱认证失败，请前往 QQ 邮箱网页版重新生成 16 位授权码并粘贴到下方密码框。",
            automationCount: 2,
            createdAt: Date(),
            updatedAt: Date()
        )
        for (dark, filename) in [(false, "03-email-editor-qq-preset-light.png"), (true, "04-email-editor-qq-preset-dark.png")] {
            let editorView = EmailAccountEditorSheetView(
                existingAccount: qqDraft,
                presets: EmailProviderPresetDTO.builtInFallbackPresets,
                l10n: l10n,
                onTest: { _ in .success(TestEmailAccountResponse(ok: true, imapOK: true, smtpOK: true, imapLatencyMs: 38, smtpLatencyMs: 41)) },
                onSave: { _ in nil },
                onDelete: { _ in },
                onDismiss: {}
            )
            let measureHost = NSHostingView(rootView: editorView.fairyNativeAccentGuard())
            measureHost.layoutSubtreeIfNeeded()
            let fitHeight = max(360, ceil(measureHost.fittingSize.height))
            let rep = try renderOffscreenView(
                editorView,
                size: NSSize(width: 440, height: fitHeight),
                dark: dark,
                saveTo: outputDir?.appendingPathComponent(filename)
            )
            XCTAssertEqual(countSystemBluePixels(in: rep), 0, "Email editor sheet leaked system blue in \(filename)")
        }

        // 3. email_send Pending Approval Card (canonical field order, bracket subject bypass, CJK expand toggle, paperclip, NO remember checkbox)
        let pendingEmailApproval = makeSampleEmailSendApproval(status: .pending, allowRememberForTurn: false)
        for (dark, filename) in [(false, "05-email-send-approval-pending-light.png"), (true, "06-email-send-approval-pending-dark.png")] {
            let cardScene = VStack(alignment: .leading, spacing: 12) {
                ToolApprovalCardView(
                    approval: pendingEmailApproval,
                    session: session,
                    threadStore: nil,
                    l10n: l10n,
                    onApprove: { _ in },
                    onCancel: {},
                    onStop: {}
                )
            }
            .padding(20)
            .frame(width: 540, height: 390, alignment: .topLeading)
            .background(FairyTheme.surfaceCanvas)

            let rep = try renderOffscreenView(
                cardScene,
                size: NSSize(width: 540, height: 390),
                dark: dark,
                saveTo: outputDir?.appendingPathComponent(filename)
            )
            XCTAssertEqual(countSystemBluePixels(in: rep), 0, "Pending email_send approval card leaked system blue in \(filename)")
        }

        // 4. email_send Terminal Frameless Receipts (envelope icon, Succeeded, Failed multi-line wrapping reason, Unknown, Expired, Canceled)
        let terminalScene = VStack(alignment: .leading, spacing: 14) {
            ToolApprovalCardView(
                approval: makeSampleEmailSendApproval(
                    status: .succeeded,
                    allowRememberForTurn: false,
                    resultSummary: "已发送邮件至 alice@example.com, bob@example.com"
                ),
                session: session,
                threadStore: nil,
                l10n: l10n,
                onApprove: { _ in },
                onCancel: {},
                onStop: {}
            )
            ToolApprovalCardView(
                approval: makeSampleEmailSendApproval(
                    status: .failed,
                    allowRememberForTurn: false,
                    errorMessage: "邮箱认证失败：SMTP 535 授权码已失效，请前往外部连接更新该邮箱的客户端授权码后重新发起发送。"
                ),
                session: session,
                threadStore: nil,
                l10n: l10n,
                onApprove: { _ in },
                onCancel: {},
                onStop: {}
            )
            ToolApprovalCardView(
                approval: makeSampleEmailSendApproval(
                    status: .unknown("uncertain"),
                    allowRememberForTurn: false,
                    errorMessage: "邮件已提交至 SMTP 服务器后网络中断，无法确认对方是否收到，请先检查发件箱后再决定是否重发。"
                ),
                session: session,
                threadStore: nil,
                l10n: l10n,
                onApprove: { _ in },
                onCancel: {},
                onStop: {}
            )
            ToolApprovalCardView(
                approval: makeSampleEmailSendApproval(status: .expired, allowRememberForTurn: false),
                session: session,
                threadStore: nil,
                l10n: l10n,
                onApprove: { _ in },
                onCancel: {},
                onStop: {}
            )
            ToolApprovalCardView(
                approval: makeSampleEmailSendApproval(status: .canceled, allowRememberForTurn: false),
                session: session,
                threadStore: nil,
                l10n: l10n,
                onApprove: { _ in },
                onCancel: {},
                onStop: {}
            )
        }
        .padding(20)
        .frame(width: 540, height: 330, alignment: .topLeading)
        .background(FairyTheme.surfaceCanvas)

        for (dark, filename) in [(false, "07-email-send-terminal-receipts-light.png"), (true, "08-email-send-terminal-receipts-dark.png")] {
            let rep = try renderOffscreenView(
                terminalScene,
                size: NSSize(width: 540, height: 330),
                dark: dark,
                saveTo: outputDir?.appendingPathComponent(filename)
            )
            XCTAssertEqual(countSystemBluePixels(in: rep), 0, "Terminal receipts leaked system blue in \(filename)")
        }
    }
}
