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
        resultSummary: String? = nil,
        errorMessage: String? = nil
    ) -> ToolApprovalDTO {
        let body = [
            "Hi Alice and Bob,",
            "",
            "Attached is the Q3 board deck with updated ARR cohorts, gross margin breakdown, and Phase 1 Hosted Email integration milestones.",
            "Please review slides 7 through 14 before Thursday's 10:00 AM sync and leave inline comments on any open budget items.",
            "Highlights:",
            "- Net retention held steady at 118% across enterprise workspaces",
            "- Hosted Email IMAP/SMTP tools passed end-to-end SSRF and idempotency checks",
            "- Next step: finalize Q4 hiring plan and customer beta rollout schedule."
        ].joined(separator: "\n")

        return ToolApprovalDTO(
            id: "apr-email-\(status.rawValue)",
            botID: "bot-1",
            messageID: "msg-1",
            sourceKey: "email:acc-gmail-1",
            serviceLabel: "Work Gmail",
            toolName: "email_send",
            humanTitle: "Send email via Work Gmail",
            humanFields: [
                ToolApprovalFieldDTO(label: "to", value: "alice@example.com, bob@example.com"),
                ToolApprovalFieldDTO(label: "cc", value: "cfo@example.com"),
                ToolApprovalFieldDTO(label: "subject", value: "Q3 Board Deck Ready for Review"),
                ToolApprovalFieldDTO(label: "attachments", value: "Q3-Board-Deck.pdf (2.4 MB)"),
                ToolApprovalFieldDTO(label: "body", value: body, expandable: true),
            ],
            riskLevel: .write,
            allowRememberForTurn: allowRememberForTurn,
            status: status,
            resultSummary: resultSummary,
            errorMessage: errorMessage,
            executionTarget: executionTarget,
            createdAt: Date()
        )
    }

    // MARK: - 1. EmailAccountFormSubmission Request Mapping (Blank Password Omitted on PATCH)

    func testEmailAccountFormSubmissionCreateUpdateAndTestRequests() {
        let submission = EmailAccountFormSubmission(
            providerPreset: "qq",
            displayName: "QQ Work",
            emailAddress: "demo@qq.com",
            username: "demo@qq.com",
            password: "",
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
        XCTAssertEqual(updateReq.isDefault, true)

        let testReq = submission.toTestRequest(accountID: "acc-qq-1")
        XCTAssertEqual(testReq.accountID, "acc-qq-1")
        XCTAssertEqual(testReq.emailAddress, "demo@qq.com")

        let createSub = EmailAccountFormSubmission(
            providerPreset: "gmail",
            displayName: "",
            emailAddress: "alice@gmail.com",
            username: "",
            password: "app-password-16ch",
            imapHost: "imap.gmail.com",
            imapPort: 993,
            imapTLSMode: .tls,
            smtpHost: "smtp.gmail.com",
            smtpPort: 465,
            smtpTLSMode: .tls,
            allowPrivateIP: false,
            isDefault: false
        )
        let createReq = createSub.toCreateRequest()
        XCTAssertNil(createReq.displayName)
        XCTAssertNil(createReq.username)
        XCTAssertEqual(createReq.password, "app-password-16ch")
    }

    // MARK: - 2. ConnectionsModalViewModel Email CRUD & Real-time WS Event Refresh

    @MainActor
    func testConnectionsModalViewModelLoadsAndMutatesEmailAccounts() async throws {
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
                "display_name": "Work Gmail",
                "email_address": "alice@gmail.com",
                "username": "alice@gmail.com",
                "imap_host": "imap.gmail.com",
                "imap_port": 993,
                "imap_tls_mode": "tls",
                "smtp_host": "smtp.gmail.com",
                "smtp_port": 465,
                "smtp_tls_mode": "tls",
                "allow_private_ip": false,
                "is_default": true,
                "status": "connected",
                "consecutive_failures": 0,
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
                "display_name": "Gmail",
                "domains": ["gmail.com"],
                "imap_host": "imap.gmail.com",
                "imap_port": 993,
                "imap_tls_mode": "tls",
                "smtp_host": "smtp.gmail.com",
                "smtp_port": 465,
                "smtp_tls_mode": "tls",
                "auth_hint_zh": "请使用应用专用密码",
                "auth_hint_en": "Use a 16-character App Password",
                "requires_imap_id": false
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
            "smtp_ok": true,
            "imap_latency_ms": 42,
            "smtp_latency_ms": 35,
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

        final class DeletedBox: @unchecked Sendable {
            private let lock = NSLock()
            private var value = false
            var isDeleted: Bool { lock.withLock { value } }
            func markDeleted() { lock.withLock { value = true } }
        }
        let deletedBox = DeletedBox()

        let (session, transport, suite) = try await makeSession(language: .en) { req in
            switch (req.method, req.url.path) {
            case ("GET", "/v1/connections"):
                return HTTPResponse(statusCode: 200, body: deletedBox.isDeleted ? emptyOverviewJSON : overviewJSON)
            case ("GET", "/v1/connections/email-presets"):
                return HTTPResponse(statusCode: 200, body: presetsJSON)
            case ("POST", "/v1/connections/email-accounts/acc-gmail-1/test"):
                return HTTPResponse(statusCode: 200, body: testOKJSON)
            case ("DELETE", "/v1/connections/email-accounts/acc-gmail-1"):
                deletedBox.markDeleted()
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"deleted":true}}"#.utf8))
            default:
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
            }
        }
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        let vm = ConnectionsModalViewModel(session: session)
        await vm.loadOverview()
        XCTAssertEqual(vm.emailAccounts.count, 1)
        XCTAssertEqual(vm.emailAccounts.first?.emailAddress, "alice@gmail.com")
        XCTAssertEqual(vm.emailPresets.count, 1)

        await vm.testEmailAccount(vm.emailAccounts[0])
        XCTAssertTrue(transport.requests.contains(where: { $0.method == "POST" && $0.url.path == "/v1/connections/email-accounts/acc-gmail-1/test" }))
        XCTAssertNil(vm.errorMessage)
        XCTAssertNotNil(vm.statusBannerMessage)

        await vm.deleteEmailAccount(vm.emailAccounts[0])
        XCTAssertTrue(transport.requests.contains(where: { $0.method == "DELETE" && $0.url.path == "/v1/connections/email-accounts/acc-gmail-1" }))
        XCTAssertTrue(vm.emailAccounts.isEmpty)
    }

    // MARK: - 3. ToolApprovalCardView: Hide Remember Checkbox, Hide Server Stop, Frameless Zero-Retry Failed Receipt

    @MainActor
    func testToolApprovalCardEnforcesEmailSendGuardrails() throws {
        let suite = "com.eloxt.fairy.tests.v43approval.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }
        let l10n = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        l10n.setPreference(.en)

        // 3a. email_send with allowRememberForTurn == false MUST NOT render any checkbox button.
        let emailPending = makeSampleEmailSendApproval(status: .pending, allowRememberForTurn: false)
        let pendingWindow = ActiveKeyTestWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 460, height: 340),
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
        pendingHost.frame = NSRect(x: 0, y: 0, width: 460, height: 340)
        pendingWindow.contentView = pendingHost
        pendingWindow.orderBack(nil)
        pendingHost.layoutSubtreeIfNeeded()
        pumpRunLoop(0.08)

        let pendingButtons = findSubviews(ofType: NSButton.self, in: pendingHost)
        let checkboxes = pendingButtons.filter { $0.title.localizedCaseInsensitiveContains("turn") || $0.title.contains("本轮") }
        XCTAssertTrue(checkboxes.isEmpty, "email_send must never display the remember-for-turn checkbox")
        pendingWindow.orderOut(nil)
        pendingWindow.close()

        // 3b. email_send executing on server (executionTarget == "server") MUST hide the Stop button.
        let emailExecuting = makeSampleEmailSendApproval(status: .executing, allowRememberForTurn: false, executionTarget: "server")
        let execWindow = ActiveKeyTestWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 460, height: 260),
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
        execHost.frame = NSRect(x: 0, y: 0, width: 460, height: 260)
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
            errorMessage: "SMTP 535 Authentication failed"
        )
        let failedWindow = ActiveKeyTestWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 460, height: 64),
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
        failedHost.frame = NSRect(x: 0, y: 0, width: 460, height: 64)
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
                "display_name": "Work Gmail",
                "email_address": "alice@gmail.com",
                "username": "alice@gmail.com",
                "imap_host": "imap.gmail.com",
                "imap_port": 993,
                "imap_tls_mode": "tls",
                "smtp_host": "smtp.gmail.com",
                "smtp_port": 465,
                "smtp_tls_mode": "tls",
                "allow_private_ip": false,
                "is_default": true,
                "status": "connected",
                "consecutive_failures": 0,
                "created_at": "2026-12-31T08:00:00Z",
                "updated_at": "2026-12-31T08:00:00Z"
              },
              {
                "id": "acc-qq-2",
                "provider_preset": "qq",
                "display_name": "Personal QQ Mail",
                "email_address": "alice@qq.com",
                "username": "alice@qq.com",
                "imap_host": "imap.qq.com",
                "imap_port": 993,
                "imap_tls_mode": "tls",
                "smtp_host": "smtp.qq.com",
                "smtp_port": 465,
                "smtp_tls_mode": "tls",
                "allow_private_ip": false,
                "is_default": false,
                "status": "needs_reauth",
                "last_error": "IMAP login rejected: refresh your 16-char authorization code",
                "consecutive_failures": 2,
                "created_at": "2026-12-31T08:05:00Z",
                "updated_at": "2026-12-31T08:05:00Z"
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

        // 1. Connections Modal -> Email Section (Light & Dark)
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

        // 2. Add/Edit Email Account Sheet with QQ Preset Auth Hint (Light & Dark)
        let qqDraft = EmailAccountDTO(
            id: "acc-qq-preview",
            providerPreset: "qq",
            displayName: "QQ 邮箱",
            emailAddress: "alice@qq.com",
            username: "alice@qq.com",
            imapHost: "imap.qq.com",
            imapPort: 993,
            imapTLSMode: .tls,
            smtpHost: "smtp.qq.com",
            smtpPort: 465,
            smtpTLSMode: .tls,
            allowPrivateIP: false,
            isDefault: true,
            status: .connected,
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
                onDismiss: {}
            )
            let rep = try renderOffscreenView(
                editorView,
                size: NSSize(width: 520, height: 560),
                dark: dark,
                saveTo: outputDir?.appendingPathComponent(filename)
            )
            XCTAssertEqual(countSystemBluePixels(in: rep), 0, "Email editor sheet leaked system blue in \(filename)")
        }

        // 3. email_send Pending Approval Card (5-line collapsible body, monochrome Send CTA, NO remember checkbox)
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

        // 4. email_send Terminal Frameless Single-Line Receipts (Succeeded, Failed zero-retry, Expired, Canceled)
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
                    errorMessage: "SMTP 535 Authentication failed"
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
        .frame(width: 540, height: 220, alignment: .topLeading)
        .background(FairyTheme.surfaceCanvas)

        for (dark, filename) in [(false, "07-email-send-terminal-receipts-light.png"), (true, "08-email-send-terminal-receipts-dark.png")] {
            let rep = try renderOffscreenView(
                terminalScene,
                size: NSSize(width: 540, height: 220),
                dark: dark,
                saveTo: outputDir?.appendingPathComponent(filename)
            )
            XCTAssertEqual(countSystemBluePixels(in: rep), 0, "Terminal receipts leaked system blue in \(filename)")
        }
    }
}
