import AppKit
import CoreGraphics
import FairyCore
import Foundation
import XCTest
@testable import Fairy

final class QuickChatV2Tests: XCTestCase {
    // MARK: - Test Doubles

    private final class MockTransport: HTTPTransport, @unchecked Sendable {
        private let lock = NSLock()
        private let handler: @Sendable (HTTPRequest) throws -> HTTPResponse
        private var recordedRequests: [HTTPRequest] = []

        init(handler: @escaping @Sendable (HTTPRequest) throws -> HTTPResponse) {
            self.handler = handler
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
            return HTTPStreamResponse(statusCode: 200, headers: [:], chunks: AsyncThrowingStream { $0.finish() })
        }
    }

    private struct StaticWindowListProvider: QuickChatWindowListProviding {
        let windows: [QuickChatWindowCandidate]
        func onScreenWindows() -> [QuickChatWindowCandidate] { windows }
    }

    private final class CountingAXReader: QuickChatAXElementAtPositionReading, @unchecked Sendable {
        private let lock = NSLock()
        private let chainProvider: @Sendable (pid_t, CGPoint) -> [QuickChatAXNodeSnapshot]
        private var _callCount: Int = 0

        var callCount: Int { lock.withLock { _callCount } }

        init(chainProvider: @escaping @Sendable (pid_t, CGPoint) -> [QuickChatAXNodeSnapshot]) {
            self.chainProvider = chainProvider
        }

        func readElementChain(pid: pid_t, cgPoint: CGPoint, timeout: Float, maxDepth: Int) -> [QuickChatAXNodeSnapshot] {
            lock.withLock { _callCount += 1 }
            return chainProvider(pid, cgPoint)
        }
    }

    private static func makeSolidCGImage(width: Int = 120, height: Int = 80, r: CGFloat = 0.28, g: CGFloat = 0.30, b: CGFloat = 0.34) -> CGImage {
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
        ctx.setFillColor(red: r, green: g, blue: b, alpha: 1.0)
        ctx.fill(CGRect(x: 0, y: 0, width: width, height: height))
        return ctx.makeImage()!
    }

    @MainActor
    private func makeFixture(
        screenFrame: CGRect = CGRect(x: 0, y: 0, width: 1440, height: 900),
        probeEngine: QuickChatElementProbeEngine? = nil,
        screenCaptureService: ScreenCaptureService? = nil,
        isAXTrusted: @escaping @Sendable () -> Bool = { true },
        isScreenRecordingGranted: @escaping @Sendable () -> Bool = { true },
        nowProvider: @escaping @Sendable () -> TimeInterval = { 100.0 },
        transportHandler: (@Sendable (HTTPRequest) throws -> HTTPResponse)? = nil
    ) async throws -> (
        QuickChatCoordinator,
        AppSessionController,
        WorkspaceStore,
        LocalPermissionsStore,
        MockTransport,
        String
    ) {
        let suite = "com.eloxt.fairy.tests.quickchatv2.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        let now = Date()
        let user = UserDTO(
            id: "u-qcv2-1",
            email: "qcv2@fairy.test",
            nickname: "QuickChat V2",
            role: .user,
            status: .active,
            tokenVersion: 1,
            createdAt: now,
            updatedAt: now
        )
        let bot = BotDTO(
            id: "bot-qcv2-1",
            userID: user.id,
            name: "Fairy",
            avatarIcon: "clover",
            avatarColor: "graphite",
            createdAt: now,
            updatedAt: now
        )
        let secondBot = BotDTO(
            id: "bot-qcv2-2",
            userID: user.id,
            name: "Researcher",
            avatarIcon: "prism",
            avatarColor: "graphite",
            createdAt: now,
            updatedAt: now
        )

        let loginBody = try FairyJSON.encoder.encode(
            APIResponse(
                data: AuthResponse(
                    accessToken: "acc-qcv2",
                    accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-qcv2",
                    refreshExpiresAt: now.addingTimeInterval(86400),
                    user: user
                ),
                error: nil
            )
        )
        let botsBody = try FairyJSON.encoder.encode(
            APIResponse(data: ListBotsResponse(bots: [bot, secondBot]), error: nil)
        )
        let sectionsBody = try FairyJSON.encoder.encode(
            APIResponse(data: ListBotSectionsResponse(sections: []), error: nil)
        )
        let emptyMsgsBody = try FairyJSON.encoder.encode(
            APIResponse(data: ListMessagesResponse(messages: [], hasMoreBefore: false), error: nil)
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
            if req.url.path.hasSuffix("/messages"), req.method == "GET" {
                return HTTPResponse(statusCode: 200, body: emptyMsgsBody)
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
        try await session.login(email: "qcv2@fairy.test", password: "password123")

        let workspace = WorkspaceStore(session: session, defaults: defaults)
        await workspace.refreshWorkspace()

        let permissions = LocalPermissionsStore(userID: user.id, defaults: defaults)

        let engine = probeEngine ?? QuickChatElementProbeEngine(
            windowListProvider: StaticWindowListProvider(windows: []),
            axReader: CountingAXReader { _, _ in [] },
            isAXTrusted: isAXTrusted,
            ownPID: 99999
        )
        let capture = screenCaptureService ?? ScreenCaptureService(preflightPermission: { false })

        let coordinator = QuickChatCoordinator(
            session: session,
            workspaceStore: workspace,
            permissionsStore: permissions,
            screenCaptureService: capture,
            probeEngine: engine,
            defaults: defaults,
            installSystemEventMonitors: false,
            isAXTrustedProvider: isAXTrusted,
            isScreenRecordingGrantedProvider: isScreenRecordingGranted,
            activeScreenVisibleFrameProvider: { _ in screenFrame },
            screenFramesProvider: { [screenFrame] },
            nowProvider: nowProvider
        )
        return (coordinator, session, workspace, permissions, transport, suite)
    }

    // MARK: - 1. Multi-Display / Negative-Origin / Mixed-Retina Coordinate Math

    func test01_MultiDisplayNegativeOriginAndMixedRetinaCoordinateMath() {
        let primaryHeight: CGFloat = 900

        // Primary display (0,0,1440,900) AppKit -> CG
        let ptPrimary = ScreenCaptureCoordinateMath.appKitPointToCG(
            CGPoint(x: 300, y: 700),
            primaryScreenHeight: primaryHeight
        )
        XCTAssertEqual(ptPrimary, CGPoint(x: 300, y: 200))

        // Secondary display positioned ABOVE primary: AppKit y ∈ [900, 1980] => CG y ∈ [-1080, 0]
        let aboveDisplayBounds = CGRect(x: 0, y: -1080, width: 1920, height: 1080)
        let appKitRectAbove = CGRect(x: 200, y: 1200, width: 400, height: 250)
        let cgRectAbove = ScreenCaptureCoordinateMath.appKitRectToCG(
            appKitRectAbove,
            primaryScreenHeight: primaryHeight
        )
        // cgY = 900 - 1200 - 250 = -550
        XCTAssertEqual(cgRectAbove, CGRect(x: 200, y: -550, width: 400, height: 250))

        // Round-trip CG -> AppKit must be exact
        let roundTrip = ScreenCaptureCoordinateMath.cgRectToAppKit(
            cgRectAbove,
            primaryScreenHeight: primaryHeight
        )
        XCTAssertEqual(roundTrip, appKitRectAbove)

        // Display-local sourceRect on display above primary: localY = -550 - (-1080) = 530
        let localAbove = ScreenCaptureCoordinateMath.displayLocalSourceRect(
            forAppKitRect: appKitRectAbove,
            primaryScreenHeight: primaryHeight,
            displayBounds: aboveDisplayBounds
        )
        XCTAssertEqual(localAbove, CGRect(x: 200, y: 530, width: 400, height: 250))

        // Secondary display to the LEFT of primary (negative X): CG bounds (-2560, 0, 2560, 1440)
        let leftDisplayBounds = CGRect(x: -2560, y: 0, width: 2560, height: 1440)
        let straddlingCGRect = CGRect(x: -2600, y: 100, width: 500, height: 300) // 40pt past left edge
        let clampedLeft = ScreenCaptureCoordinateMath.displayLocalSourceRect(
            forCGRect: straddlingCGRect,
            displayBounds: leftDisplayBounds
        )
        XCTAssertEqual(clampedLeft, CGRect(x: 0, y: 100, width: 460, height: 300))

        // Mixed Retina pixel scaling + 1920px long-edge cap
        let retinaSmall = ScreenCaptureCoordinateMath.pixelDimensions(
            forLocalRect: CGRect(x: 0, y: 0, width: 400, height: 250),
            backingScale: 2.0
        )
        XCTAssertEqual(retinaSmall.width, 800)
        XCTAssertEqual(retinaSmall.height, 500)

        let retinaLarge = ScreenCaptureCoordinateMath.pixelDimensions(
            forLocalRect: CGRect(x: 0, y: 0, width: 1600, height: 1000),
            backingScale: 2.0
        )
        XCTAssertEqual(retinaLarge.width, 1920)
        XCTAssertEqual(retinaLarge.height, 1200)

        let nonRetina = ScreenCaptureCoordinateMath.pixelDimensions(
            forLocalRect: CGRect(x: 0, y: 0, width: 640, height: 360),
            backingScale: 1.0
        )
        XCTAssertEqual(nonRetina.width, 640)
        XCTAssertEqual(nonRetina.height, 360)
    }

    // MARK: - 2. ScreenCaptureService.CaptureMode.rect Exclusion & Crop

    func test02_ScreenCaptureRectModePassesExcludingWindowIDsAndClampsSourceRect() async throws {
        let displayBounds = CGRect(x: -1920, y: 0, width: 1920, height: 1080)
        let fakeCache = ShareableContentCache(
            provider: {
                ShareableContentSnapshot(
                    displays: [
                        ShareableDisplayInfo(
                            displayID: 77,
                            frame: displayBounds,
                            width: 1920,
                            height: 1080
                        ),
                    ],
                    windows: []
                )
            }
        )

        final class CaptureRecorder: @unchecked Sendable {
            let lock = NSLock()
            var receivedLocalRect: CGRect?
            var receivedExcluded: [CGWindowID] = []
        }
        let recorder = CaptureRecorder()
        let img = Self.makeSolidCGImage(width: 240, height: 160)

        let service = ScreenCaptureService(
            watch: SCKWatch(),
            cache: fakeCache,
            preflightPermission: { true },
            rectCapturer: { localRect, _, excludingIDs, _ in
                recorder.lock.withLock {
                    recorder.receivedLocalRect = localRect
                    recorder.receivedExcluded = excludingIDs
                }
                return img
            }
        )

        let globalCGRect = CGRect(x: -1720, y: 120, width: 420, height: 240)
        let mode: ScreenCaptureService.CaptureMode = .rect(
            globalCGRect,
            displayID: 77,
            excludingWindowIDs: [1001, 1002]
        )
        let result = try await service.capture(region: mode)

        XCTAssertEqual(result.regionActual, .rect)
        XCTAssertEqual(result.mediaType, "image/jpeg")
        XCTAssertLessThanOrEqual(result.data.count, 500 * 1024)
        XCTAssertEqual(recorder.lock.withLock { recorder.receivedLocalRect }, CGRect(x: 200, y: 120, width: 420, height: 240))
        XCTAssertEqual(recorder.lock.withLock { recorder.receivedExcluded }, [1001, 1002])
    }

    // MARK: - 3. QuickChatElementProbeEngine Heuristics, ForbiddenTargets, AXSecureTextField & Marquee Overlap

    func test03_ElementProbeEngineAncestorClimbWindowClampForbiddenAndSecureFieldCircuitBreakers() {
        let primaryH: CGFloat = 900
        let mailWindow = QuickChatWindowCandidate(
            windowID: 501,
            ownerPID: 4200,
            bundleID: "com.apple.mail",
            appName: "Mail",
            windowTitle: "Inbox — Fastmail",
            cgBounds: CGRect(x: 100, y: 80, width: 1000, height: 700)
        )
        let fairyOverlay = QuickChatWindowCandidate(
            windowID: 901,
            ownerPID: 99999,
            bundleID: "com.eloxt.fairy",
            appName: "Fairy",
            windowTitle: "",
            cgBounds: CGRect(x: 0, y: 0, width: 1440, height: 900)
        )
        let passwordWindow = QuickChatWindowCandidate(
            windowID: 502,
            ownerPID: 4300,
            bundleID: "com.1password.1password",
            appName: "1Password",
            windowTitle: "Personal Vault",
            cgBounds: CGRect(x: 1120, y: 80, width: 300, height: 500)
        )

        // A. Semantic ancestor climb (tiny leaf -> AXRow) + window bounds clamp + < 92% cap
        let axReader = CountingAXReader { _, _ in
            [
                QuickChatAXNodeSnapshot(
                    role: "AXStaticText",
                    cgFrame: CGRect(x: 200, y: 200, width: 22, height: 14),
                    value: "Server-side auto-upgrade"
                ),
                // AXRow partially overflows right edge of window -> must be clamped to window maxX (1100)
                QuickChatAXNodeSnapshot(
                    role: "AXRow",
                    cgFrame: CGRect(x: 180, y: 190, width: 1020, height: 64),
                    descendantSnippets: ["Server-side auto-upgrade now supports async execution"]
                ),
                // Huge AXGroup >= 92% of window area -> must NOT replace AXRow
                QuickChatAXNodeSnapshot(
                    role: "AXGroup",
                    cgFrame: CGRect(x: 100, y: 80, width: 990, height: 690)
                ),
            ]
        }

        let engine = QuickChatElementProbeEngine(
            windowListProvider: StaticWindowListProvider(windows: [fairyOverlay, mailWindow, passwordWindow]),
            axReader: axReader,
            isAXTrusted: { true },
            ownPID: 99999
        )
        engine.setExcludedWindowIDs([901])

        // AppKit y = 900 - 210 = 690 -> CG y = 210 (inside Mail window)
        let mailResult = engine.probeSync(atAppKitPoint: CGPoint(x: 220, y: 690), primaryScreenHeight: primaryH)
        XCTAssertNotNil(mailResult)
        XCTAssertEqual(mailResult?.kind, .element)
        XCTAssertEqual(mailResult?.appName, "Mail")
        XCTAssertEqual(mailResult?.cgFrame, CGRect(x: 180, y: 190, width: 920, height: 64), "Must climb to AXRow and clamp to window bounds")
        XCTAssertTrue(mailResult?.snippet.contains("Server-side auto-upgrade") == true)
        XCTAssertEqual(axReader.callCount, 1)

        // B. ForbiddenTargets pre-check: hovering 1Password MUST NOT invoke AX IPC!
        let pwResult = engine.probeSync(atAppKitPoint: CGPoint(x: 1200, y: 690), primaryScreenHeight: primaryH)
        XCTAssertNotNil(pwResult)
        XCTAssertEqual(pwResult?.kind, .protected)
        XCTAssertTrue(pwResult?.isProtected == true)
        XCTAssertEqual(axReader.callCount, 1, "ForbiddenTargets must short-circuit BEFORE any AX IPC call")

        // C. AXSecureTextField circuit breaker
        let secureReader = CountingAXReader { _, _ in
            [
                QuickChatAXNodeSnapshot(
                    role: "AXTextField",
                    subrole: "AXSecureTextField",
                    cgFrame: CGRect(x: 200, y: 200, width: 220, height: 30),
                    value: "super-secret-password"
                ),
            ]
        }
        let secureEngine = QuickChatElementProbeEngine(
            windowListProvider: StaticWindowListProvider(windows: [mailWindow]),
            axReader: secureReader,
            isAXTrusted: { true },
            ownPID: 99999
        )
        let secureResult = secureEngine.probeSync(atAppKitPoint: CGPoint(x: 240, y: 690), primaryScreenHeight: primaryH)
        XCTAssertEqual(secureResult?.kind, .protected)
        XCTAssertTrue(secureResult?.isProtected == true)
        XCTAssertEqual(secureResult?.extractedText, "")

        // D. Accessibility denied -> graceful window fallback (zero AX IPC calls)
        let degradedReader = CountingAXReader { _, _ in
            XCTFail("AX reader must not be invoked when AXIsProcessTrusted() == false")
            return []
        }
        let degradedEngine = QuickChatElementProbeEngine(
            windowListProvider: StaticWindowListProvider(windows: [mailWindow]),
            axReader: degradedReader,
            isAXTrusted: { false },
            ownPID: 99999
        )
        let degradedResult = degradedEngine.probeSync(atAppKitPoint: CGPoint(x: 240, y: 690), primaryScreenHeight: primaryH)
        XCTAssertEqual(degradedResult?.kind, .window)
        XCTAssertTrue(degradedResult?.axDegraded == true)
        XCTAssertEqual(degradedResult?.cgFrame, mailWindow.cgBounds)

        // E. Marquee overlap with unoccluded vs occluded ForbiddenTargets window
        let overlappingUnoccluded = QuickChatAXSelectionPolicy.validateMarquee(
            cgRect: CGRect(x: 1050, y: 100, width: 200, height: 200),
            windows: [mailWindow, passwordWindow],
            excludingPID: 99999,
            excludingWindowIDs: []
        )
        XCTAssertTrue(overlappingUnoccluded.isProtected, "Marquee touching unoccluded 1Password must fail closed")

        let coveringWindow = QuickChatWindowCandidate(
            windowID: 503,
            ownerPID: 4400,
            bundleID: "com.apple.Safari",
            appName: "Safari",
            windowTitle: "Docs",
            cgBounds: CGRect(x: 1100, y: 60, width: 340, height: 540)
        )
        let overlappingOccluded = QuickChatAXSelectionPolicy.validateMarquee(
            cgRect: CGRect(x: 1150, y: 120, width: 200, height: 200),
            windows: [coveringWindow, passwordWindow],
            excludingPID: 99999,
            excludingWindowIDs: []
        )
        XCTAssertFalse(overlappingOccluded.isProtected, "Fully occluded forbidden window beneath Safari should not block marquee")
        XCTAssertEqual(overlappingOccluded.primaryWindow?.appName, "Safari")
    }

    // MARK: - 4. Full 4-Stage FSM, Direct-Type Escape, Outside-Click Rules & Mid-Flight Interruption

    @MainActor
    func test04_FullFourStageFSMDirectTypeEscapePersistentMiniChatAndFlyBackInterrupt() async throws {
        final class TestClock: @unchecked Sendable {
            var now: TimeInterval = 100.0
        }
        let clock = TestClock()
        let now = Date()
        let sendRespBody = try FairyJSON.encoder.encode(
            APIResponse(
                data: SendMessageResponse(
                    userMessage: MessageDTO(
                        id: "srv-user-1",
                        botID: "bot-qcv2-1",
                        userID: "u-qcv2-1",
                        seq: 1,
                        clientMsgID: "client-1",
                        role: .user,
                        content: "Summarize this",
                        status: .completed,
                        createdAt: now,
                        updatedAt: now
                    ),
                    assistantMessage: MessageDTO(
                        id: "srv-asst-1",
                        botID: "bot-qcv2-1",
                        userID: "u-qcv2-1",
                        seq: 2,
                        role: .assistant,
                        content: "Here is a concise summary.",
                        status: .completed,
                        runID: "run-qcv2-1",
                        createdAt: now,
                        updatedAt: now
                    ),
                    runID: "run-qcv2-1"
                ),
                error: nil
            )
        )

        let mailWindow = QuickChatWindowCandidate(
            windowID: 700,
            ownerPID: 5000,
            bundleID: "com.apple.mail",
            appName: "Mail",
            windowTitle: "Release 3.7.3",
            cgBounds: CGRect(x: 200, y: 120, width: 800, height: 600)
        )
        let probeEngine = QuickChatElementProbeEngine(
            windowListProvider: StaticWindowListProvider(windows: [mailWindow]),
            axReader: CountingAXReader { _, _ in
                [
                    QuickChatAXNodeSnapshot(
                        role: "AXRow",
                        cgFrame: CGRect(x: 240, y: 200, width: 500, height: 80),
                        value: "Server-side auto-upgrade"
                    ),
                ]
            },
            isAXTrusted: { true },
            ownPID: 99999
        )

        let fakeCache = ShareableContentCache(
            provider: {
                ShareableContentSnapshot(
                    displays: [
                        ShareableDisplayInfo(
                            displayID: CGMainDisplayID(),
                            frame: CGRect(x: 0, y: 0, width: 1440, height: 900),
                            width: 1440,
                            height: 900
                        ),
                    ],
                    windows: []
                )
            }
        )
        let sampleImg = Self.makeSolidCGImage(width: 200, height: 100)
        let captureService = ScreenCaptureService(
            watch: SCKWatch(),
            cache: fakeCache,
            preflightPermission: { true },
            rectCapturer: { _, _, _, _ in sampleImg }
        )

        let (coordinator, _, workspace, permissions, _, suite) = try await makeFixture(
            probeEngine: probeEngine,
            screenCaptureService: captureService,
            nowProvider: { clock.now },
            transportHandler: { req in
                if req.url.path == "/v1/bots/bot-qcv2-1/messages", req.method == "POST" {
                    return HTTPResponse(statusCode: 200, body: sendRespBody)
                }
                return HTTPResponse(statusCode: 200, body: Data("{\"data\":{}}".utf8))
            }
        )
        defer {
            coordinator.dismissImmediately()
            UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite)
        }

        // Critical permission boundary: turning OFF allowScreenCapture & quickChatAutoContext
        // MUST NOT block user-initiated Stage 1 pick capture!
        permissions.setAllowScreenCapture(false)
        permissions.setQuickChatAutoContext(false)

        var pulseCount = 0
        coordinator.statusBarAnchorRectProvider = { CGRect(x: 1320, y: 876, width: 28, height: 22) }
        coordinator.onStatusBarArrivalPulse = { pulseCount += 1 }

        // 1. Toggle from hidden -> picking(.hovering)
        XCTAssertEqual(coordinator.stage, .hidden)
        coordinator.toggle(initialPointerLocation: CGPoint(x: 300, y: 660))
        XCTAssertEqual(coordinator.stage, .picking(.hovering))

        // 2. Direct-type escape hatch in Stage 1 (printable char 'H' -> centered Stage 2 with 'H' preserved)
        let handledH = coordinator.pickerController.handleKeyDown(characters: "H", keyCode: 4, modifierFlags: [])
        XCTAssertTrue(handledH)
        XCTAssertEqual(coordinator.stage, .composingCapsule)
        XCTAssertNil(coordinator.activeSelection)
        XCTAssertEqual(coordinator.floatingPanelController.capsuleView.currentDraftText, "H")

        // Stage 2 blur grace period (150ms): click outside at +50ms must NOT dismiss
        clock.now = 100.05
        coordinator.handleOutsideClick(at: CGPoint(x: 10, y: 10))
        XCTAssertEqual(coordinator.stage, .composingCapsule)

        // Stage 2 outside click after 150ms grace -> Stage 4 fly-back!
        clock.now = 100.25
        coordinator.handleOutsideClick(at: CGPoint(x: 10, y: 10))
        XCTAssertEqual(coordinator.stage, .flyingBackToStatusBar)

        // Mid-flight hotkey interruption -> immediately cancels Stage 4 and re-enters Stage 1!
        coordinator.toggle(initialPointerLocation: CGPoint(x: 300, y: 660))
        XCTAssertEqual(coordinator.stage, .picking(.hovering))
        XCTAssertFalse(coordinator.flyBackAnimator.isAnimating)

        // 3. Stage 1 marquee drag: mouseDown -> drag >= 5pt -> picking(.dragging) -> mouseUp -> Stage 2
        coordinator.pickerController.handleMouseDown(at: CGPoint(x: 260, y: 500))
        coordinator.pickerController.handleMouseDragged(to: CGPoint(x: 460, y: 620))
        XCTAssertEqual(coordinator.stage, .picking(.dragging))
        coordinator.pickerController.handleMouseUp(at: CGPoint(x: 460, y: 620))
        XCTAssertEqual(coordinator.stage, .composingCapsule)
        XCTAssertNotNil(coordinator.activeSelection)
        XCTAssertTrue(coordinator.activeSelection?.isCustomRegion == true)

        // Wait briefly for async region capture (must succeed despite allowScreenCapture == false!)
        try await Task.sleep(nanoseconds: 120_000_000)
        XCTAssertNotNil(coordinator.capturedScreenshot, "User-initiated Stage 1 pick must capture even when AI tool allowScreenCapture == false")

        // 4. Submit Stage 2 -> morphs into Stage 3 persistent mini chat + wipes ephemeral memory + indexes source badge
        await coordinator.submitStage2Draft("Summarize this", animated: false)
        XCTAssertEqual(coordinator.stage, .miniChatExpanded)
        XCTAssertNil(coordinator.activeSelection, "Ephemeral selection must be wiped after send")
        XCTAssertNil(coordinator.capturedScreenshot, "Ephemeral screenshot must be wiped after send")

        // Verify source badge was indexed on ThreadStore under server message ID
        let serverMsg = MessageDTO(
            id: "srv-user-1",
            botID: "bot-qcv2-1",
            userID: "u-qcv2-1",
            seq: 1,
            role: .user,
            content: "Summarize this",
            status: .completed,
            createdAt: now,
            updatedAt: now
        )
        XCTAssertNotNil(workspace.threadStore.sourceBadge(for: serverMsg))

        // 5. Stage 3 persistence: outside click & app resign active MUST NOT close Stage 3!
        clock.now = 105.0
        coordinator.handleOutsideClick(at: CGPoint(x: 10, y: 10))
        coordinator.handleApplicationDidResignActive()
        XCTAssertEqual(coordinator.stage, .miniChatExpanded, "Stage 3 mini chat must stay open on outside click")

        // 6. Stage 3 Esc -> Stage 4 fly-back -> ReduceMotion completion triggers arrival pulse & returns to hidden
        coordinator.cancelAndFlyBack(reduceMotionOverride: true)
        XCTAssertEqual(coordinator.stage, .flyingBackToStatusBar)
        XCTAssertTrue(coordinator.flyBackAnimator.lastFlightUsedReduceMotion)
        try await Task.sleep(nanoseconds: 200_000_000)
        XCTAssertEqual(coordinator.stage, .hidden)
        XCTAssertGreaterThanOrEqual(pulseCount, 1)
    }

    // MARK: - 5. Direct-Type Escape Key Classifier

    func test05_DirectTypeEscapeClassifierRules() {
        XCTAssertEqual(QuickChatPickerGeometry.directTypeEscapeSeed(characters: "a", keyCode: 0, modifierFlags: []), "a")
        XCTAssertEqual(QuickChatPickerGeometry.directTypeEscapeSeed(characters: "你", keyCode: 0, modifierFlags: []), "你")
        XCTAssertEqual(QuickChatPickerGeometry.directTypeEscapeSeed(characters: " ", keyCode: 49, modifierFlags: []), "")
        XCTAssertEqual(QuickChatPickerGeometry.directTypeEscapeSeed(characters: "\r", keyCode: 36, modifierFlags: []), "")
        XCTAssertNil(QuickChatPickerGeometry.directTypeEscapeSeed(characters: "c", keyCode: 8, modifierFlags: [.command]))
        XCTAssertNil(QuickChatPickerGeometry.directTypeEscapeSeed(characters: "\u{1B}", keyCode: 53, modifierFlags: []))
        XCTAssertNil(QuickChatPickerGeometry.directTypeEscapeSeed(characters: nil, keyCode: 123, modifierFlags: []))
    }

    // MARK: - 6. ThreadStore EphemeralMessageSourceBadge & MessageRowView 420pt Narrow Layout

    @MainActor
    func test06_ThreadStoreSourceBadgeReindexClearAndMessageRowViewNarrowLayout() async throws {
        let (_, session, workspace, _, _, suite) = try await makeFixture()
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        let store = workspace.threadStore
        let badge = EphemeralMessageSourceBadge(
            bundleID: "com.apple.mail",
            appName: "Mail",
            snippet: "Server-side auto-upgrade",
            isCustomRegion: false,
            thumbnailPNGData: nil
        )
        store.setSourceBadge(badge, forClientMsgID: "cid-42")
        store.associateSourceBadge(clientMsgID: "cid-42", serverMessageID: "srv-42")

        let now = Date()
        let userMsg = MessageDTO(
            id: "srv-42",
            botID: "bot-qcv2-1",
            userID: "u-qcv2-1",
            seq: 1,
            clientMsgID: "cid-42",
            role: .user,
            content: "What does this release note say?",
            status: .completed,
            createdAt: now,
            updatedAt: now
        )
        XCTAssertEqual(store.sourceBadge(for: userMsg), badge)

        let row = MessageRowView(
            rowKey: "srv-42",
            session: session,
            threadStore: store,
            callbacks: MessageRowCallbacks()
        )
        let km = KeyedMessage(id: "srv-42", message: userMsg, displayContent: userMsg.content)
        let changed = row.configure(
            keyedMessage: km,
            botColor: .graphite,
            showGroupRetry: false,
            isHighlighted: false,
            containerWidth: 420,
            sourceBadge: badge
        )
        XCTAssertTrue(changed)
        XCTAssertNotNil(row.userSourceBadgeViewForTesting)
        let badgeFrame = row.userSourceBadgeFrameForTesting
        let bubbleFrame = row.userBubbleFrameForTesting
        XCTAssertEqual(badgeFrame.width, 24, accuracy: 0.5)
        XCTAssertEqual(badgeFrame.height, 24, accuracy: 0.5)
        XCTAssertGreaterThanOrEqual(badgeFrame.minX, 0, "Source badge must never overflow left edge at 420pt")
        XCTAssertLessThanOrEqual(badgeFrame.maxX, bubbleFrame.minX - 7.5, "Source badge must sit 8pt left of user bubble with zero overlap")

        // Second configure with identical badge short-circuits cleanly
        let unchanged = row.configure(
            keyedMessage: km,
            botColor: .graphite,
            showGroupRetry: false,
            isHighlighted: false,
            containerWidth: 420,
            sourceBadge: badge
        )
        XCTAssertFalse(unchanged)

        // Logout / cancelAllStreams clears all memory-only badges
        store.cancelAllStreams()
        XCTAssertNil(store.sourceBadge(for: userMsg))
    }

    // MARK: - 7. StatusBarController Anchor Validation, Fallback & Fly-Back Trajectory

    @MainActor
    func test07_StatusBarAnchorValidationFallbackAndFlyBackTrajectory() {
        let primary = CGRect(x: 0, y: 0, width: 1440, height: 900)
        let secondary = CGRect(x: 1440, y: 0, width: 1920, height: 1080)
        let screens = [primary, secondary]

        // Valid visible menu bar status item rect
        let validRect = CGRect(x: 1320, y: 876, width: 28, height: 22)
        XCTAssertEqual(StatusBarController.validatedStatusAnchorRect(validRect, screenFrames: screens), validRect)

        // Degenerate zero/tiny rect (< 4pt) rejected
        XCTAssertNil(StatusBarController.validatedStatusAnchorRect(CGRect(x: 1320, y: 876, width: 2, height: 22), screenFrames: screens))

        // Off-screen / notch-hidden rect above top of screen rejected
        XCTAssertNil(StatusBarController.validatedStatusAnchorRect(CGRect(x: 1320, y: 920, width: 28, height: 22), screenFrames: screens))

        // Fallback picks top-right menu zone of the screen containing startPoint
        let fallbackOnSecondary = StatusBarController.resolvedFlyBackTargetPoint(
            anchorRect: nil,
            from: CGPoint(x: 2000, y: 500),
            screenFrames: screens
        )
        XCTAssertEqual(fallbackOnSecondary, CGPoint(x: secondary.maxX - 96, y: secondary.maxY - 12))

        // Quadratic Bézier trajectory sanity
        let p0 = CGPoint(x: 400, y: 350)
        let p2 = CGPoint(x: 1334, y: 887)
        let p1 = QuickChatFlyBackTrajectory.controlPoint(from: p0, to: p2, screenTopLimit: 900)
        XCTAssertEqual(QuickChatFlyBackTrajectory.point(at: 0, p0: p0, p1: p1, p2: p2), p0)
        XCTAssertEqual(QuickChatFlyBackTrajectory.point(at: 1, p0: p0, p1: p1, p2: p2), p2)
        XCTAssertLessThanOrEqual(p1.y, 892, "Control point must stay below screen top limit")
        let dur = QuickChatFlyBackTrajectory.duration(from: p0, to: p2)
        XCTAssertGreaterThanOrEqual(dur, 0.28)
        XCTAssertLessThanOrEqual(dur, 0.34)
    }

    // MARK: - 8. L10n Symmetry Check (`en` / `zh-Hans`)

    @MainActor
    func test08_QuickChatV2LocalizationKeysAre100PercentSymmetric() throws {
        let keys = [
            "quickchat.v2.action.close",
            "quickchat.v2.action.repick_screen",
            "quickchat.v2.action.switch_bot",
            "quickchat.v2.capsule.placeholder_named",
            "quickchat.v2.picker.hint_accessibility",
            "quickchat.v2.picker.hint_permissions",
            "quickchat.v2.picker.hint_screen_recording",
            "quickchat.v2.picker.protected_marquee",
            "quickchat.v2.picker.protected_target",
            "quickchat.v2.picker.protected_window",
            "quickchat.v2.picker.screen_region",
        ]

        let suite = "com.eloxt.fairy.tests.qcv2.l10n.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        let l10n = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        for key in keys {
            l10n.setPreference(.en)
            let en = l10n.localized(key)
            XCTAssertNotEqual(en, key, "Missing English translation for \(key)")
            XCTAssertFalse(en.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)

            l10n.setPreference(.zhCN)
            let zh = l10n.localized(key)
            XCTAssertNotEqual(zh, key, "Missing zh-Hans translation for \(key)")
            XCTAssertFalse(zh.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
        }

        // Verify placeholder interpolation uses {{name}} cleanly in both languages
        l10n.setPreference(.en)
        let enPlaceholder = l10n.localized("quickchat.v2.capsule.placeholder_named", args: ["name": "Fairy"])
        XCTAssertTrue(enPlaceholder.contains("Fairy"), "Expected interpolated bot name in EN placeholder, got: \(enPlaceholder)")
        XCTAssertFalse(enPlaceholder.contains("{{"), "Uninterpolated token in EN placeholder: \(enPlaceholder)")
        XCTAssertFalse(enPlaceholder.contains("%{"), "Wrong token syntax in EN placeholder: \(enPlaceholder)")

        l10n.setPreference(.zhCN)
        let zhPlaceholder = l10n.localized("quickchat.v2.capsule.placeholder_named", args: ["name": "Fairy"])
        XCTAssertTrue(zhPlaceholder.contains("Fairy"), "Expected interpolated bot name in ZH placeholder, got: \(zhPlaceholder)")
        XCTAssertFalse(zhPlaceholder.contains("{{"), "Uninterpolated token in ZH placeholder: \(zhPlaceholder)")
        XCTAssertFalse(zhPlaceholder.contains("%{"), "Wrong token syntax in ZH placeholder: \(zhPlaceholder)")
    }

    // MARK: - 9. Opt-In Non-Focusing @2x Visual Proof Renderer (Light & Dark)

    @MainActor
    func test09_RenderQuickChatV2VisualProofShotsWhenRequested() async throws {
        guard let outputDir = ProcessInfo.processInfo.environment["FAIRY_CAPTURE_QUICKCHAT_V2_SHOTS"],
              !outputDir.isEmpty
        else {
            return
        }

        let dirURL = URL(fileURLWithPath: outputDir, isDirectory: true)
        try FileManager.default.createDirectory(at: dirURL, withIntermediateDirectories: true)

        let (_, session, workspace, _, _, suite) = try await makeFixture()
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        let bot = workspace.bots.first!
        let mailIcon = NSWorkspace.shared.urlForApplication(withBundleIdentifier: "com.apple.mail")
            .map { NSWorkspace.shared.icon(forFile: $0.path) }
            ?? NSImage(systemSymbolName: "envelope.fill", accessibilityDescription: "Mail")

        let now = Date()
        let thread = workspace.threadStore.state(for: bot.id)
        let ticket = thread.ledger.issueFetchTicket()
        let badge = EphemeralMessageSourceBadge(
            bundleID: "com.apple.mail",
            appName: "Mail",
            snippet: "Server-side auto-upgrade now supports async execution",
            isCustomRegion: false,
            thumbnailPNGData: nil
        )
        workspace.threadStore.setSourceBadge(badge, forClientMsgID: "cid-proof-1")
        workspace.threadStore.associateSourceBadge(clientMsgID: "cid-proof-1", serverMessageID: "msg-proof-u1")

        let messages: [MessageDTO] = [
            MessageDTO(
                id: "msg-proof-a0",
                botID: bot.id,
                userID: "u-qcv2-1",
                seq: 1,
                role: .assistant,
                content: "Community notes highlight that async upgrades keep the previous service online until the replacement passes health checks.",
                status: .completed,
                createdAt: now.addingTimeInterval(-90),
                updatedAt: now.addingTimeInterval(-90)
            ),
            MessageDTO(
                id: "msg-proof-u1",
                botID: bot.id,
                userID: "u-qcv2-1",
                seq: 2,
                clientMsgID: "cid-proof-1",
                role: .user,
                content: "What changed in Release 3.7.3?",
                status: .completed,
                createdAt: now.addingTimeInterval(-30),
                updatedAt: now.addingTimeInterval(-30)
            ),
            MessageDTO(
                id: "msg-proof-a1",
                botID: bot.id,
                userID: "u-qcv2-1",
                seq: 3,
                role: .assistant,
                content: "Release **3.7.3** introduces server-side async auto-upgrade with live progress polling, pre-restart cancellation, and automatic rollback if replacement fails.",
                status: .completed,
                createdAt: now,
                updatedAt: now
            ),
        ]
        thread.ledger.applySnapshot(messages, ticket: ticket, hasMoreBefore: false)
        thread.hasLoadedInitial = true
        thread.bumpVersion()

        let modes: [(suffix: String, appearance: NSAppearance, avatarMode: BotAvatarColorMode, bgColor: NSColor)] = [
            ("light", NSAppearance(named: .aqua)!, .light, NSColor(srgbRed: 0.94, green: 0.94, blue: 0.94, alpha: 1)),
            ("dark", NSAppearance(named: .darkAqua)!, .dark, NSColor(srgbRed: 0.11, green: 0.11, blue: 0.11, alpha: 1)),
        ]

        for mode in modes {
            let avatarImg = BotAvatarMacStaticCache.shared.image(
                shape: bot.normalizedShape,
                color: bot.normalizedColor,
                mode: mode.avatarMode,
                dipSize: 28,
                displayScale: 2.0
            )

            // Stage 1: Picker Overlay (Rounded neutral highlight + top-left Liquid Glass chip + 28pt 3D avatar)
            let stage1Host = NSView(frame: NSRect(x: 0, y: 0, width: 640, height: 340))
            stage1Host.wantsLayer = true
            stage1Host.appearance = mode.appearance
            stage1Host.layer?.backgroundColor = mode.bgColor.cgColor

            let headingLabel = NSTextField(labelWithString: "3.7.3  New Features")
            headingLabel.font = NSFont.systemFont(ofSize: 15, weight: .semibold)
            headingLabel.textColor = mode.avatarMode == .dark ? NSColor(white: 0.92, alpha: 1) : NSColor(white: 0.12, alpha: 1)
            headingLabel.frame = NSRect(x: 72, y: 244, width: 496, height: 22)
            stage1Host.addSubview(headingLabel)

            let mockContent = NSTextField(wrappingLabelWithString: "• Server-side auto-upgrade now supports asynchronous background execution, with real-time progress queries and the ability to cancel before restart; if replacing with the new version fails, it automatically rolls back and keeps the old service online.")
            mockContent.font = NSFont.systemFont(ofSize: 13.5, weight: .regular)
            mockContent.textColor = mode.avatarMode == .dark ? NSColor(white: 0.86, alpha: 1) : NSColor(white: 0.16, alpha: 1)
            mockContent.frame = NSRect(x: 72, y: 92, width: 496, height: 74)
            stage1Host.addSubview(mockContent)

            let canvas = QuickChatPickerCanvasView(frame: stage1Host.bounds)
            canvas.appearance = mode.appearance
            canvas.setAvatarImage(avatarImg)
            let highlightRect = CGRect(x: 64, y: 86, width: 512, height: 88)
            canvas.updateHighlight(localRect: highlightRect, isProtected: false, animated: false)
            canvas.updateChip(
                appIcon: mailIcon,
                appName: "Mail",
                snippet: "Server-side auto-upgrade…",
                isProtected: false,
                isMonospaceDimensions: false,
                selectionLocalRect: highlightRect
            )
            let avatarFrame = QuickChatPickerGeometry.cursorAvatarFrame(
                forPointer: CGPoint(x: 260, y: 126),
                inScreenFrame: stage1Host.bounds
            )
            canvas.updateCursorAvatar(localFrame: avatarFrame, visible: true)
            stage1Host.addSubview(canvas)

            let stage1Win = NSWindow(
                contentRect: NSRect(x: -3200, y: 200, width: 640, height: 340),
                styleMask: [.borderless],
                backing: .buffered,
                defer: false
            )
            stage1Win.isReleasedWhenClosed = false
            stage1Win.isOpaque = false
            stage1Win.backgroundColor = .clear
            stage1Win.appearance = mode.appearance
            stage1Win.contentView = stage1Host
            stage1Win.orderBack(nil)
            stage1Host.layoutSubtreeIfNeeded()
            try await Task.sleep(nanoseconds: 60_000_000)
            try renderOffscreenView(stage1Host, appearance: mode.appearance, to: dirURL.appendingPathComponent("stage1-picker-\(mode.suffix).png"))
            stage1Win.orderOut(nil)

            // Stage 2: Native Liquid Glass Single-Line Input Capsule + locked highlight + docked 3D avatar
            let stage2Host = NSView(frame: NSRect(x: 0, y: 0, width: 560, height: 260))
            stage2Host.wantsLayer = true
            stage2Host.appearance = mode.appearance
            stage2Host.layer?.backgroundColor = mode.bgColor.cgColor

            let stage2Mock = NSTextField(wrappingLabelWithString: "• Server-side auto-upgrade now supports asynchronous background execution with live progress queries and automatic rollback.")
            stage2Mock.font = NSFont.systemFont(ofSize: 13, weight: .regular)
            stage2Mock.textColor = mode.avatarMode == .dark ? NSColor(white: 0.84, alpha: 1) : NSColor(white: 0.18, alpha: 1)
            stage2Mock.frame = NSRect(x: 88, y: 138, width: 384, height: 54)
            stage2Host.addSubview(stage2Mock)

            let lockedCanvas = QuickChatPickerCanvasView(frame: stage2Host.bounds)
            lockedCanvas.appearance = mode.appearance
            lockedCanvas.setAvatarImage(avatarImg)
            let lockedRect = CGRect(x: 76, y: 130, width: 408, height: 74)
            lockedCanvas.updateHighlight(localRect: lockedRect, isProtected: false, animated: false)
            let dockedFrame = QuickChatPickerGeometry.dockedAvatarFrame(forLockedRect: lockedRect, inScreenFrame: stage2Host.bounds)
            lockedCanvas.updateCursorAvatar(localFrame: dockedFrame, visible: true)
            stage2Host.addSubview(lockedCanvas)

            let capsule = QuickChatCapsuleView(l10n: session.languageCoordinator, frame: NSRect(x: 80, y: 42, width: 400, height: 52))
            capsule.appearance = mode.appearance
            capsule.configure(
                botName: bot.name,
                context: QuickChatCapsuleContextDisplay(
                    appIcon: mailIcon,
                    appName: "Mail",
                    snippet: "Server-side auto-upgrade…",
                    isCustomRegion: false
                ),
                hasReadyScreenshot: true,
                initialText: ""
            )
            stage2Host.addSubview(capsule)

            let stage2Win = NSWindow(
                contentRect: NSRect(x: -3200, y: 200, width: 560, height: 260),
                styleMask: [.borderless],
                backing: .buffered,
                defer: false
            )
            stage2Win.isReleasedWhenClosed = false
            stage2Win.isOpaque = false
            stage2Win.backgroundColor = .clear
            stage2Win.appearance = mode.appearance
            stage2Win.contentView = stage2Host
            stage2Win.orderBack(nil)
            stage2Host.layoutSubtreeIfNeeded()
            try await Task.sleep(nanoseconds: 60_000_000)
            try renderOffscreenView(stage2Host, appearance: mode.appearance, to: dirURL.appendingPathComponent("stage2-capsule-\(mode.suffix).png"))
            stage2Win.orderOut(nil)

            // Stage 3: Floating 420×540 Mini Chat Window with Top Glass Chrome + 24pt Source Badge + Composer
            let miniVC = QuickChatMiniChatViewController(session: session, workspaceStore: workspace)
            miniVC.loadViewIfNeeded()
            miniVC.view.appearance = mode.appearance
            miniVC.view.frame = NSRect(x: 0, y: 0, width: 420, height: 540)
            miniVC.setActiveBot(id: bot.id)
            miniVC.applyCanvasAppearance()
            miniVC.view.layoutSubtreeIfNeeded()

            let stage3Win = NSWindow(
                contentRect: NSRect(x: -3200, y: 200, width: 420, height: 540),
                styleMask: [.borderless],
                backing: .buffered,
                defer: false
            )
            stage3Win.isReleasedWhenClosed = false
            stage3Win.isOpaque = false
            stage3Win.backgroundColor = .clear
            stage3Win.appearance = mode.appearance
            stage3Win.contentView = miniVC.view
            stage3Win.orderBack(nil)
            miniVC.syncFromThread(resetScrollToBottom: true)
            try await Task.sleep(nanoseconds: 120_000_000)
            miniVC.view.layoutSubtreeIfNeeded()
            try renderOffscreenView(miniVC.view, appearance: mode.appearance, to: dirURL.appendingPathComponent("stage3-minichat-\(mode.suffix).png"))
            stage3Win.orderOut(nil)
        }
    }

    @MainActor
    private func renderOffscreenView(_ view: NSView, appearance: NSAppearance, to url: URL) throws {
        view.appearance = appearance
        view.layoutSubtreeIfNeeded()

        let scale: CGFloat = 2.0
        let bounds = view.bounds
        let pixelW = max(1, Int((bounds.width * scale).rounded()))
        let pixelH = max(1, Int((bounds.height * scale).rounded()))

        guard let rep = NSBitmapImageRep(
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
        ) else {
            throw NSError(domain: "QuickChatV2VisualProof", code: 1)
        }
        rep.size = bounds.size

        appearance.performAsCurrentDrawingAppearance {
            view.cacheDisplay(in: bounds, to: rep)
        }

        guard let png = rep.representation(using: .png, properties: [:]) else {
            throw NSError(domain: "QuickChatV2VisualProof", code: 2)
        }
        try png.write(to: url, options: .atomic)
    }
}
