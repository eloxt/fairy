import AppKit
import CoreGraphics
import FairyCore
import Foundation
import XCTest
@testable import Fairy

final class QuickChatPanelTests: XCTestCase {
    // MARK: - Test Doubles

    private final class MockTransport: HTTPTransport, @unchecked Sendable {
        private let lock = NSLock()
        private let handler: @Sendable (HTTPRequest) throws -> HTTPResponse
        private let streamHandler: (@Sendable (HTTPRequest) throws -> HTTPStreamResponse)?
        private var recordedRequests: [HTTPRequest] = []

        init(
            handler: @escaping @Sendable (HTTPRequest) throws -> HTTPResponse,
            streamHandler: (@Sendable (HTTPRequest) throws -> HTTPStreamResponse)? = nil
        ) {
            self.handler = handler
            self.streamHandler = streamHandler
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
            lock.withLock { recordedRequests.append(request) }
            if let streamHandler {
                return try streamHandler(request)
            }
            return HTTPStreamResponse(statusCode: 200, headers: [:], chunks: AsyncThrowingStream { $0.finish() })
        }
    }

    @MainActor
    private final class MockPermissionProbe: SystemPermissionProbing {
        var accessibilityGranted: Bool = true
        var screenRecordingGranted: Bool = true
        var openedPanes: [SystemPrivacyPane] = []

        func isAccessibilityTrusted() -> Bool { accessibilityGranted }
        func isScreenRecordingGranted() -> Bool { screenRecordingGranted }
        func openSystemSettingsPrivacyPane(_ pane: SystemPrivacyPane) {
            openedPanes.append(pane)
        }
    }

    private final class MockAXSession: AXProbeSession {
        var windowTitle: String?
        var browserURL: String?
        var role: AXStringReadResult = .value("AXTextArea")
        var subrole: AXStringReadResult = .unsupportedOrNoValue
        var selectedText: String?

        func readFocusedWindowTitle(timeout: Float) -> String? { windowTitle }
        func readBrowserURL(maxHopTimeout: Float, deadline: TimeInterval, now: @Sendable () -> TimeInterval) -> String? {
            browserURL
        }
        func acquireFocusedElement(timeout: Float) -> Bool { true }
        func readFocusedRole(timeout: Float) -> AXStringReadResult { role }
        func readFocusedSubrole(timeout: Float) -> AXStringReadResult { subrole }
        func readFocusedSelectedText(timeout: Float) -> String? { selectedText }
    }

    private final class MockAXReader: AXContextReading, @unchecked Sendable {
        let session: MockAXSession
        init(session: MockAXSession) { self.session = session }
        func openSession(pid: pid_t) -> (any AXProbeSession)? { session }
    }

    private static func makeSolidCGImage(width: Int = 64, height: Int = 48) -> CGImage {
        let colorSpace = CGColorSpaceCreateDeviceRGB()
        let ctx = CGContext(
            data: nil,
            width: width,
            height: height,
            bitsPerComponent: 8,
            bytesPerRow: width * 4,
            space: colorSpace,
            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
        )!
        ctx.setFillColor(red: 0.25, green: 0.5, blue: 0.75, alpha: 1.0)
        ctx.fill(CGRect(x: 0, y: 0, width: width, height: height))
        return ctx.makeImage()!
    }

    @MainActor
    private func makeFixture(
        screenFrame: @escaping @MainActor () -> CGRect = { CGRect(x: 0, y: 0, width: 1440, height: 900) },
        probeService: ContextProbeService? = nil,
        screenCaptureService: ScreenCaptureService? = nil,
        transportHandler: (@Sendable (HTTPRequest) throws -> HTTPResponse)? = nil
    ) async throws -> (
        QuickChatPanelController,
        AppSessionController,
        WorkspaceStore,
        MockTransport,
        String
    ) {
        let suite = "com.eloxt.fairy.tests.quickchat.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        let now = Date()
        let user = UserDTO(
            id: "u-qc-1",
            email: "qc@fairy.test",
            nickname: "QuickChat Tester",
            role: .user,
            status: .active,
            tokenVersion: 1,
            createdAt: now,
            updatedAt: now
        )
        let bot = BotDTO(
            id: "bot-qc-1",
            userID: user.id,
            name: "Fairy Assistant",
            avatarIcon: "clover",
            avatarColor: "graphite",
            createdAt: now,
            updatedAt: now
        )

        let loginBody = try FairyJSON.encoder.encode(
            APIResponse(
                data: AuthResponse(
                    accessToken: "acc-qc",
                    accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-qc",
                    refreshExpiresAt: now.addingTimeInterval(86400),
                    user: user
                ),
                error: nil
            )
        )
        let botsBody = try FairyJSON.encoder.encode(
            APIResponse(data: ListBotsResponse(bots: [bot]), error: nil)
        )
        let sectionsBody = try FairyJSON.encoder.encode(
            APIResponse(data: ListBotSectionsResponse(sections: []), error: nil)
        )

        let transport = MockTransport { req in
            if req.url.path == "/v1/auth/login" {
                return HTTPResponse(statusCode: 200, body: loginBody)
            }
            if req.url.path == "/v1/bots", req.method == "GET" {
                return HTTPResponse(statusCode: 200, body: botsBody)
            }
            if req.url.path == "/v1/bot-sections", req.method == "GET" {
                return HTTPResponse(statusCode: 200, body: sectionsBody)
            }
            if let transportHandler {
                return try transportHandler(req)
            }
            return HTTPResponse(statusCode: 200, body: Data("{\"data\":{}}".utf8))
        }

        let l10n = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: l10n,
            transport: transport,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        try await session.login(email: "qc@fairy.test", password: "password123")

        let workspace = WorkspaceStore(session: session, defaults: defaults)
        await workspace.refreshWorkspace()

        let permissions = LocalPermissionsStore(
            userID: user.id,
            defaults: defaults,
            probe: MockPermissionProbe()
        )
        permissions.setQuickChatAutoContext(true)

        let defaultProbe = ContextProbeService(
            isAXTrusted: { false },
            identityProvider: { nil }
        )

        let controller = QuickChatPanelController(
            session: session,
            workspaceStore: workspace,
            permissionsStore: permissions,
            contextProbeService: probeService ?? defaultProbe,
            screenCaptureService: screenCaptureService ?? ScreenCaptureService(
                preflightPermission: { false }
            ),
            defaults: defaults,
            activeScreenVisibleFrameProvider: screenFrame,
            installSystemEventMonitors: false
        )
        return (controller, session, workspace, transport, suite)
    }

    // MARK: - 1. Native NSPanel Configuration & Reduce Transparency Fallback

    @MainActor
    func testQuickChatPanelNativeAttributesAndReduceTransparencyFallback() {
        let panel = QuickChatPanel(contentRect: NSRect(x: 0, y: 0, width: 600, height: 116))
        XCTAssertTrue(panel.styleMask.contains(.nonactivatingPanel))
        XCTAssertTrue(panel.styleMask.contains(.titled))
        XCTAssertTrue(panel.styleMask.contains(.fullSizeContentView))
        XCTAssertEqual(panel.titleVisibility, .hidden)
        XCTAssertTrue(panel.titlebarAppearsTransparent)
        XCTAssertTrue(panel.isFloatingPanel)
        XCTAssertEqual(panel.level, .floating)
        XCTAssertFalse(panel.hidesOnDeactivate)
        XCTAssertTrue(panel.collectionBehavior.contains(.canJoinAllSpaces))
        XCTAssertTrue(panel.collectionBehavior.contains(.fullScreenAuxiliary))
        XCTAssertTrue(panel.collectionBehavior.contains(.ignoresCycle))
        XCTAssertTrue(panel.canBecomeKey)
        XCTAssertFalse(panel.canBecomeMain)
        XCTAssertEqual(panel.glassContainerView.visualEffectView.material, .hudWindow)
        XCTAssertEqual(panel.glassContainerView.visualEffectView.blendingMode, .behindWindow)

        panel.glassContainerView.refreshMaterialAndBorder(reduceTransparencyOverride: false)
        XCTAssertFalse(panel.glassContainerView.isUsingSolidFallback)
        if #available(macOS 26.0, *) {
            XCTAssertTrue(panel.glassContainerView.isUsingLiquidGlass)
            XCTAssertTrue(panel.glassContainerView.visualEffectView.isHidden)
        } else {
            XCTAssertFalse(panel.glassContainerView.visualEffectView.isHidden)
        }

        panel.glassContainerView.refreshMaterialAndBorder(reduceTransparencyOverride: true)
        XCTAssertTrue(panel.glassContainerView.isUsingSolidFallback)
        XCTAssertFalse(panel.glassContainerView.isUsingLiquidGlass)
        XCTAssertTrue(panel.glassContainerView.visualEffectView.isHidden)
    }

    // MARK: - 2. Q6 Anchor Positioning, Drag Preservation & Reset on Reopen / Screen Switch

    @MainActor
    func testQ6LayoutHeightsAnchorAndResetOnReopenOrScreenSwitch() async throws {
        let primaryScreen = CGRect(x: 0, y: 0, width: 1440, height: 900)
        let secondaryScreen = CGRect(x: 1440, y: 0, width: 1920, height: 1080)
        final class ScreenBox: @unchecked Sendable {
            var frame: CGRect
            init(_ frame: CGRect) { self.frame = frame }
        }
        let activeScreenBox = ScreenBox(primaryScreen)

        // Pure Q6 geometry checks
        let compact = QuickChatLayoutCalculator.anchoredFrame(for: .compact, in: primaryScreen)
        XCTAssertEqual(compact.width, 600)
        XCTAssertEqual(compact.height, 116)
        XCTAssertEqual(compact.minX, 420) // (1440 - 600) / 2
        XCTAssertEqual(compact.maxY, 900 - floor(900 * 0.22)) // 22% from top

        let withChips = QuickChatLayoutCalculator.anchoredFrame(for: .withChips, in: primaryScreen)
        XCTAssertEqual(withChips.height, 146)

        let expanded = QuickChatLayoutCalculator.anchoredFrame(for: .expanded, in: primaryScreen)
        XCTAssertEqual(expanded.height, 500) // min(500, round(900 * 0.66))

        let smallScreen = CGRect(x: 0, y: 0, width: 640, height: 600)
        let smallExpanded = QuickChatLayoutCalculator.anchoredFrame(for: .expanded, in: smallScreen)
        XCTAssertEqual(smallExpanded.width, floor(640 * 0.9))
        XCTAssertEqual(smallExpanded.height, round(600 * 0.66))

        let (controller, _, _, _, suite) = try await makeFixture(
            screenFrame: { activeScreenBox.frame }
        )
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        XCTAssertEqual(controller.phase, .hidden)
        await controller.present()
        XCTAssertEqual(controller.phase, .presented(expanded: false))
        XCTAssertEqual(controller.panel.frame.height, 116)
        XCTAssertEqual(controller.panel.frame.minX, 420)

        // Simulate user dragging the panel during open session
        let draggedOrigin = NSPoint(x: 100, y: 300)
        controller.panel.setFrameOrigin(draggedOrigin)
        XCTAssertEqual(controller.panel.frame.origin, draggedOrigin)

        // Dismiss and reopen on same screen -> resets back to centered 22% anchor
        controller.dismiss()
        XCTAssertEqual(controller.phase, .hidden)

        await controller.present()
        XCTAssertEqual(controller.panel.frame.minX, 420)
        XCTAssertEqual(controller.panel.frame.maxY, 900 - floor(900 * 0.22))

        // Dismiss and reopen on secondary monitor -> centers on secondary monitor at 22%
        controller.dismiss()
        activeScreenBox.frame = secondaryScreen
        await controller.present()
        XCTAssertEqual(controller.panel.frame.minX, 1440 + floor((1920 - 600) * 0.5))
        XCTAssertEqual(controller.panel.frame.maxY, 1080 - floor(1080 * 0.22))
        controller.dismiss()
    }

    // MARK: - 3. Single-Row Chips, Single Expansion Latch & Zero Streaming Resize

    @MainActor
    func testChipRemovalHeightTransitionAndSingleExpansionZeroStreamingResize() async throws {
        let axSession = MockAXSession()
        axSession.windowTitle = "Architecture Spec"
        axSession.browserURL = "https://docs.example.com/guide"
        axSession.selectedText = "Important highlighted excerpt"

        let probe = ContextProbeService(
            isAXTrusted: { true },
            identityProvider: {
                FrontmostAppIdentity(bundleID: "com.apple.Safari", appName: "Safari", pid: 4242)
            },
            windowInfoProvider: { _ in TopWindowInfo(windowID: 99, fallbackWindowTitle: "Architecture Spec") },
            axReader: MockAXReader(session: axSession)
        )

        let (controller, _, workspace, _, suite) = try await makeFixture(
            probeService: probe
        )
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        await controller.present()
        XCTAssertEqual(controller.sessionController.activeChips.count, 4)
        XCTAssertEqual(controller.sessionController.currentHeightTier, .withChips)
        XCTAssertEqual(controller.panel.frame.height, 146)

        // Remove chips one by one until empty -> collapses cleanly to 116pt
        controller.sessionController.removeChip(.app)
        controller.sessionController.removeChip(.windowTitle)
        controller.sessionController.removeChip(.browserURL)
        XCTAssertEqual(controller.sessionController.activeChips.count, 1)
        controller.syncHeightTierIfNeeded()
        XCTAssertEqual(controller.panel.frame.height, 146)

        controller.sessionController.removeChip(.selectedText)
        XCTAssertTrue(controller.sessionController.activeChips.isEmpty)
        controller.syncHeightTierIfNeeded()
        XCTAssertEqual(controller.panel.frame.height, 116)

        // Simulate receiving first assistant streaming bubble -> expands ONCE to 500pt
        let botID = "bot-qc-1"
        controller.sessionController.registerSessionRunForTesting("run-qc-1")
        let thread = workspace.threadStore.state(for: botID)
        let now = Date()
        let firstReply = MessageDTO(
            id: "msg-a-1",
            botID: botID,
            userID: "u-qc-1",
            seq: 10,
            role: .assistant,
            content: "<fairy_status>Analyzing...</fairy_status>First bubble answer",
            status: .streaming,
            runID: "run-qc-1",
            createdAt: now,
            updatedAt: now
        )
        thread.ledger.applySyncedMessage(firstReply)
        thread.bumpVersion()
        controller.sessionController.evaluateExpansionLatch()
        controller.syncHeightTierIfNeeded()

        XCTAssertEqual(controller.phase, .presented(expanded: true))
        let expandedFrame = controller.panel.frame
        XCTAssertEqual(expandedFrame.height, 500)

        // Second & third streaming bubbles must NEVER resize the panel frame
        let secondReply = MessageDTO(
            id: "msg-a-2",
            botID: botID,
            userID: "u-qc-1",
            seq: 11,
            role: .assistant,
            content: "Second formal assistant bubble.",
            status: .completed,
            runID: "run-qc-1",
            createdAt: now,
            updatedAt: now
        )
        thread.ledger.applySyncedMessage(secondReply)
        thread.bumpVersion()
        controller.sessionController.evaluateExpansionLatch()
        controller.syncHeightTierIfNeeded()

        XCTAssertEqual(controller.panel.frame, expandedFrame, "Panel height/frame must never jump during streaming")
        XCTAssertEqual(controller.expandedStreamingResizeCount, 0)

        // Copy Answer copies the last formal assistant bubble with <fairy_status> stripped
        let testPB = NSPasteboard.withUniqueName()
        XCTAssertTrue(controller.sessionController.copyLastAssistantAnswer(pasteboard: testPB))
        XCTAssertEqual(testPB.string(forType: .string), "Second formal assistant bubble.")
        XCTAssertTrue(controller.sessionController.copyFeedbackActive)

        controller.dismiss()
    }

    // MARK: - 4. Ephemeral Context Wire Serialization & Immediate Wipe on Send & Dismiss

    @MainActor
    func testEphemeralContextWirePayloadAndMemoryWipeAfterSendAndDismiss() async throws {
        let axSession = MockAXSession()
        axSession.windowTitle = "Notes Window"
        axSession.selectedText = "Hello QuickChat"

        let probe = ContextProbeService(
            isAXTrusted: { true },
            identityProvider: {
                FrontmostAppIdentity(bundleID: "com.apple.Notes", appName: "Notes", pid: 5001)
            },
            windowInfoProvider: { _ in TopWindowInfo(windowID: 12, fallbackWindowTitle: "Notes Window") },
            axReader: MockAXReader(session: axSession)
        )

        let now = Date()
        let sendRespBody = try FairyJSON.encoder.encode(
            APIResponse(
                data: SendMessageResponse(
                    userMessage: MessageDTO(
                        id: "msg-u-1",
                        botID: "bot-qc-1",
                        userID: "u-qc-1",
                        seq: 1,
                        role: .user,
                        content: "Summarize this",
                        status: .completed,
                        createdAt: now,
                        updatedAt: now
                    ),
                    assistantMessage: nil,
                    runID: "run-ephemeral-1"
                ),
                error: nil
            )
        )

        let (controller, _, _, transport, suite) = try await makeFixture(
            probeService: probe,
            transportHandler: { req in
                if req.url.path == "/v1/bots/bot-qc-1/messages", req.method == "POST" {
                    return HTTPResponse(statusCode: 200, body: sendRespBody)
                }
                return HTTPResponse(statusCode: 200, body: Data("{\"data\":{}}".utf8))
            }
        )
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        await controller.present()
        XCTAssertEqual(controller.sessionController.ephemeralSnapshot.appName, "Notes")
        XCTAssertEqual(controller.sessionController.ephemeralSnapshot.selectedText, "Hello QuickChat")

        controller.sessionController.draftText = "Summarize this"
        await controller.sessionController.sendCurrentDraft()

        // Verify wire JSON contained ephemeral_context fields
        let postReq = transport.requests.first { $0.url.path == "/v1/bots/bot-qc-1/messages" && $0.method == "POST" }
        XCTAssertNotNil(postReq)
        let decoded = try FairyJSON.decoder.decode(QuickChatSendMessageRequest.self, from: postReq!.body!)
        XCTAssertEqual(decoded.content, "Summarize this")
        XCTAssertEqual(decoded.ephemeralContext?.appName, "Notes")
        XCTAssertEqual(decoded.ephemeralContext?.windowTitle, "Notes Window")
        XCTAssertEqual(decoded.ephemeralContext?.selectedText, "Hello QuickChat")

        // Verify immediate memory wipe right after send
        XCTAssertTrue(controller.sessionController.ephemeralSnapshot.isEmpty)
        XCTAssertNil(controller.sessionController.attachedScreenshot)
        XCTAssertTrue(controller.sessionController.activeChips.isEmpty)

        // Dismiss also wipes any freshly attached snapshot
        controller.dismiss()
        await controller.present()
        XCTAssertEqual(controller.sessionController.ephemeralSnapshot.appName, "Notes")
        controller.dismiss()
        XCTAssertTrue(controller.sessionController.ephemeralSnapshot.isEmpty)
        XCTAssertNil(controller.sessionController.attachedScreenshot)
    }

    // MARK: - 5. holdOpen Screen Capture Guard, Permission/Busy Inline Notice, IME Guard & Bilingual Hot-Switch

    @MainActor
    func testHoldOpenCaptureGuardIMEProtectionAndBilingualHotSwitchPreservesState() async throws {
        let axSession = MockAXSession()
        axSession.windowTitle = "Draft Doc"
        let probe = ContextProbeService(
            isAXTrusted: { true },
            identityProvider: {
                FrontmostAppIdentity(bundleID: "com.apple.TextEdit", appName: "TextEdit", pid: 777)
            },
            windowInfoProvider: { _ in TopWindowInfo(windowID: 88, fallbackWindowTitle: "Draft Doc") },
            axReader: MockAXReader(session: axSession)
        )

        // Screen capture configured to report permissionRequired cleanly
        let deniedCapture = ScreenCaptureService(preflightPermission: { false })
        let (controller, session, _, _, suite) = try await makeFixture(
            probeService: probe,
            screenCaptureService: deniedCapture
        )
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        await controller.present()
        controller.sessionController.draftText = "Keep my draft safe"

        // holdOpen blocks Escape, outside clicks, and didResignActive
        controller.sessionController.holdOpen = true
        XCTAssertFalse(controller.handleEscapeKey())
        controller.handleOutsideClick(at: NSPoint(x: 1, y: 1))
        controller.handleApplicationDidResignActive()
        XCTAssertTrue(controller.phase.isPresented)
        controller.sessionController.holdOpen = false

        // Screen recording denied produces gentle inline notice with Settings deep link (no blocking alert)
        await controller.sessionController.attachCurrentScreen()
        XCTAssertFalse(controller.sessionController.holdOpen, "holdOpen must reset after capture finishes")
        XCTAssertEqual(
            controller.sessionController.inlineCaptureNotice?.messageKey,
            "quickchat.capture.permission_required"
        )
        XCTAssertEqual(controller.sessionController.inlineCaptureNotice?.showScreenRecordingSettingsAction, true)

        // IME marked text guard blocks Escape dismissal until composition ends
        controller.sessionController.isComposerComposingMarkedText = true
        XCTAssertFalse(controller.handleEscapeKey(), "Escape must not dismiss QuickChat during CJK IME composition")
        XCTAssertTrue(controller.phase.isPresented)

        // Bilingual hot-switch refreshes QuickChat in-place while 100% preserving draft and chips
        let beforeNonce = controller.sessionController.languageRefreshNonce
        session.languageCoordinator.setPreference(.zhCN)
        XCTAssertGreaterThan(controller.sessionController.languageRefreshNonce, beforeNonce)
        XCTAssertTrue(controller.phase.isPresented)
        XCTAssertEqual(controller.sessionController.draftText, "Keep my draft safe")
        XCTAssertEqual(controller.sessionController.ephemeralSnapshot.appName, "TextEdit")
        XCTAssertEqual(controller.sessionController.activeChips.count, 2)

        session.languageCoordinator.setPreference(.en)
        XCTAssertEqual(controller.sessionController.draftText, "Keep my draft safe")
        XCTAssertEqual(controller.sessionController.activeChips.count, 2)

        // End IME composition -> Escape dismisses cleanly
        controller.sessionController.isComposerComposingMarkedText = false
        XCTAssertTrue(controller.handleEscapeKey())
        XCTAssertEqual(controller.phase, .hidden)
    }

    // MARK: - 6. Successful Screen Capture Attachment Uses Memory-Only Screenshot Chip

    @MainActor
    func testAttachCurrentScreenAddsMemoryOnlyScreenshotChipAndRespectsBusyError() async throws {
        let testCGImage = Self.makeSolidCGImage()
        let fakeCache = ShareableContentCache(
            provider: {
                ShareableContentSnapshot(
                    displays: [
                        ShareableDisplayInfo(
                            displayID: 1,
                            frame: CGRect(x: 0, y: 0, width: 1440, height: 900),
                            width: 1440,
                            height: 900
                        )
                    ],
                    windows: []
                )
            }
        )
        let okCapture = ScreenCaptureService(
            watch: SCKWatch(),
            cache: fakeCache,
            preflightPermission: { true },
            displayCapturer: { _, _ in testCGImage }
        )

        let (controller, _, _, _, suite) = try await makeFixture(screenCaptureService: okCapture)
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        await controller.present()
        XCTAssertEqual(controller.panel.frame.height, 116)

        await controller.sessionController.attachCurrentScreen()
        XCTAssertNotNil(controller.sessionController.attachedScreenshot)
        XCTAssertLessThanOrEqual(controller.sessionController.attachedScreenshot!.data.count, 500 * 1024)
        XCTAssertTrue(controller.sessionController.activeChips.contains { $0.kind == .screenshot })

        controller.syncHeightTierIfNeeded()
        XCTAssertEqual(controller.panel.frame.height, 146)

        let dto = controller.sessionController.buildOutboundEphemeralContext()
        XCTAssertNotNil(dto?.screenshotBase64)
        XCTAssertEqual(dto?.screenshotMimeType, "image/jpeg")

        controller.dismiss()
        XCTAssertNil(controller.sessionController.attachedScreenshot)
    }

    // MARK: - 7. [R2 P1-1] Slow 80ms Probe Cancelled By dismiss(force:) & Second toggle()

    @MainActor
    func testR2_P1_1_SlowProbeCancelledByDismissAndSecondToggleStaysHidden() async throws {
        let slowProbe = ContextProbeService(
            isAXTrusted: { false },
            identityProvider: {
                Thread.sleep(forTimeInterval: 0.06)
                return FrontmostAppIdentity(bundleID: "com.apple.TextEdit", appName: "TextEdit", pid: 7777)
            },
            windowInfoProvider: { _ in TopWindowInfo(windowID: 1, fallbackWindowTitle: "Draft") }
        )

        let (controller, _, _, _, suite) = try await makeFixture(probeService: slowProbe)
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        // Scenario A: toggle() starts slow probe -> immediate dismiss(force: true) cancels it
        controller.toggle()
        try await Task.sleep(nanoseconds: 10_000_000)
        controller.dismiss(force: true)
        try await Task.sleep(nanoseconds: 120_000_000)
        XCTAssertEqual(controller.phase, .hidden, "Panel must stay hidden after dismiss(force: true) cancels in-flight probe")

        // Scenario B: toggle() starts slow probe -> second toggle() mid-probe cancels without showing
        controller.toggle()
        try await Task.sleep(nanoseconds: 10_000_000)
        controller.toggle()
        try await Task.sleep(nanoseconds: 120_000_000)
        XCTAssertEqual(controller.phase, .hidden, "Second toggle() during probe must cancel presentation")
    }

    // MARK: - 8. [R2 P1-2] Local Mouse Monitor Dismisses On External Window Click, Ignores Panel/Child/holdOpen

    @MainActor
    func testR2_P1_2_LocalMouseDownDismissesOutsideWindowAndProtectsPanelChildAndHoldOpen() async throws {
        let (controller, _, _, _, suite) = try await makeFixture()
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        await controller.present()
        XCTAssertEqual(controller.phase, .presented(expanded: false))

        let insidePoint = NSPoint(x: controller.panel.frame.midX, y: controller.panel.frame.midY)
        let outsidePoint = NSPoint(x: 10, y: 10)

        // Click on panel itself -> must NOT dismiss
        controller.handleLocalMouseDown(eventWindow: controller.panel, screenPoint: insidePoint)
        XCTAssertEqual(controller.phase, .presented(expanded: false))

        // Click on a child window (e.g. popup Menu attached to panel) -> must NOT dismiss
        let childWin = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 100, height: 100),
            styleMask: [.borderless],
            backing: .buffered,
            defer: false
        )
        controller.panel.addChildWindow(childWin, ordered: .above)
        defer {
            controller.panel.removeChildWindow(childWin)
            childWin.orderOut(nil)
        }
        controller.handleLocalMouseDown(eventWindow: childWin, screenPoint: outsidePoint)
        XCTAssertEqual(controller.phase, .presented(expanded: false))

        // Click on an unrelated app window while holdOpen == true -> must NOT dismiss
        let otherWindow = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 200, height: 200),
            styleMask: [.titled],
            backing: .buffered,
            defer: false
        )
        defer { otherWindow.orderOut(nil) }

        controller.sessionController.holdOpen = true
        controller.handleLocalMouseDown(eventWindow: otherWindow, screenPoint: outsidePoint)
        XCTAssertEqual(controller.phase, .presented(expanded: false))

        // Click on unrelated app window when holdOpen == false -> dismisses cleanly
        controller.sessionController.holdOpen = false
        controller.handleLocalMouseDown(eventWindow: otherWindow, screenPoint: outsidePoint)
        XCTAssertEqual(controller.phase, .hidden)
    }

    // MARK: - 9. [R2 P2-1] In-Flight Capture & Send Do Not Pollute Dismissed Or Reopened Session

    @MainActor
    func testR2_P2_1_InFlightCaptureAndSendDoNotWriteBackAfterDismissOrReopen() async throws {
        let testCGImage = Self.makeSolidCGImage()
        let fakeCache = ShareableContentCache(
            provider: {
                ShareableContentSnapshot(
                    displays: [
                        ShareableDisplayInfo(
                            displayID: 1,
                            frame: CGRect(x: 0, y: 0, width: 1440, height: 900),
                            width: 1440,
                            height: 900
                        )
                    ],
                    windows: []
                )
            }
        )
        let slowCapture = ScreenCaptureService(
            watch: SCKWatch(),
            cache: fakeCache,
            preflightPermission: { true },
            displayCapturer: { _, _ in
                try await Task.sleep(nanoseconds: 60_000_000)
                return testCGImage
            }
        )

        let (controller, _, _, _, suite) = try await makeFixture(
            screenCaptureService: slowCapture,
            transportHandler: { req in
                if req.url.path == "/v1/bots/bot-qc-1/messages", req.method == "POST" {
                    Thread.sleep(forTimeInterval: 0.06)
                    return HTTPResponse(statusCode: 500, body: Data("{\"error\":{\"code\":\"ERR_INTERNAL\",\"message\":\"stale\"}}".utf8))
                }
                return HTTPResponse(statusCode: 200, body: Data("{\"data\":{}}".utf8))
            }
        )
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        await controller.present()

        // Start slow capture, then force-dismiss and reopen before capture finishes
        let captureTask = Task { @MainActor in
            await controller.sessionController.attachCurrentScreen()
        }
        try await Task.sleep(nanoseconds: 15_000_000)
        controller.dismiss(force: true)
        await controller.present()
        await captureTask.value

        XCTAssertNil(controller.sessionController.attachedScreenshot, "Stale capture must not populate reopened session")
        XCTAssertFalse(controller.sessionController.isCapturingScreen)
        XCTAssertFalse(controller.sessionController.holdOpen)

        // Start slow failing send, then dismiss & reopen -> stale failure must not restore old draft or sendError
        controller.sessionController.draftText = "Old session draft"
        let sendTask = Task { @MainActor in
            await controller.sessionController.sendCurrentDraft()
        }
        try await Task.sleep(nanoseconds: 15_000_000)
        controller.dismiss(force: true)
        await controller.present()
        controller.sessionController.draftText = "Fresh session draft"
        await sendTask.value

        XCTAssertEqual(controller.sessionController.draftText, "Fresh session draft")
        XCTAssertNil(controller.sessionController.sendError)
        controller.dismiss()
    }

    // MARK: - 10. [R2 P2-2] Historical Messages Never Leak Into Compact Session Stream

    @MainActor
    func testR2_P2_2_HistoricalMessagesNeverLeakIntoQuickChatSessionMessages() async throws {
        let (controller, _, workspace, _, suite) = try await makeFixture()
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        await controller.present()
        let botID = "bot-qc-1"
        let thread = workspace.threadStore.state(for: botID)
        let now = Date()

        // Register a session run + inject 1 real session assistant message
        controller.sessionController.registerSessionRunForTesting("run-active-qc")
        let activeReply = MessageDTO(
            id: "msg-active-1",
            botID: botID,
            userID: "u-qc-1",
            seq: 200,
            role: .assistant,
            content: "Active session reply",
            status: .completed,
            runID: "run-active-qc",
            createdAt: now,
            updatedAt: now
        )
        thread.ledger.applySyncedMessage(activeReply)

        // Now backfill 50 unrelated historical messages into the shared thread ledger
        for i in 1...50 {
            let historical = MessageDTO(
                id: "hist-msg-\(i)",
                botID: botID,
                userID: "u-qc-1",
                seq: Int64(i),
                role: i % 2 == 0 ? .assistant : .user,
                content: "Historical message #\(i)",
                status: .completed,
                runID: "old-run-\(i)",
                createdAt: now.addingTimeInterval(Double(-1000 + i)),
                updatedAt: now.addingTimeInterval(Double(-1000 + i))
            )
            thread.ledger.applySyncedMessage(historical)
        }
        thread.bumpVersion()

        let visible = controller.sessionController.sessionMessages
        XCTAssertEqual(visible.count, 1, "50 historical messages must never leak into QuickChat sessionMessages")
        XCTAssertEqual(visible.first?.message.id, "msg-active-1")
        controller.dismiss()
    }

    // MARK: - 11. [R2 P2-4] Expansion Preserves Anchored Screen Without Cross-Monitor Jump

    @MainActor
    func testR2_P2_4_ExpansionPreservesAnchoredScreenWhenMouseMovesToOtherDisplay() async throws {
        let primaryScreen = CGRect(x: 0, y: 0, width: 1440, height: 900)
        let secondaryScreen = CGRect(x: 1440, y: 0, width: 1920, height: 1080)
        final class ScreenBox: @unchecked Sendable {
            var frame: CGRect
            init(_ frame: CGRect) { self.frame = frame }
        }
        let mouseScreenBox = ScreenBox(primaryScreen)

        let (controller, _, workspace, _, suite) = try await makeFixture(
            screenFrame: { mouseScreenBox.frame }
        )
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        await controller.present()
        XCTAssertEqual(controller.panel.frame.minX, 420)

        // Mouse moves to secondary display BEFORE first assistant reply arrives
        mouseScreenBox.frame = secondaryScreen

        let botID = "bot-qc-1"
        controller.sessionController.registerSessionRunForTesting("run-anchor-1")
        let thread = workspace.threadStore.state(for: botID)
        let now = Date()
        thread.ledger.applySyncedMessage(
            MessageDTO(
                id: "msg-anchor-1",
                botID: botID,
                userID: "u-qc-1",
                seq: 1,
                role: .assistant,
                content: "Reply on primary screen",
                status: .completed,
                runID: "run-anchor-1",
                createdAt: now,
                updatedAt: now
            )
        )
        thread.bumpVersion()
        controller.sessionController.evaluateExpansionLatch()
        controller.syncHeightTierIfNeeded()

        XCTAssertEqual(controller.phase, .presented(expanded: true))
        XCTAssertEqual(controller.panel.frame.minX, 420, "Expanding must remain on anchored primary screen without jumping")
        XCTAssertEqual(controller.panel.frame.height, 500)
        controller.dismiss()
    }
}
