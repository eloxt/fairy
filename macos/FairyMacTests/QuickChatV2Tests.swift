import AppKit
import CoreGraphics
import FairyCore
import Foundation
import os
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
        private let windowTitleProvider: (@Sendable (pid_t, CGRect) -> String?)?
        private var _callCount: Int = 0
        private var _titleCallCount: Int = 0

        var callCount: Int { lock.withLock { _callCount } }
        var titleCallCount: Int { lock.withLock { _titleCallCount } }

        init(
            chainProvider: @escaping @Sendable (pid_t, CGPoint) -> [QuickChatAXNodeSnapshot],
            windowTitleProvider: (@Sendable (pid_t, CGRect) -> String?)? = nil
        ) {
            self.chainProvider = chainProvider
            self.windowTitleProvider = windowTitleProvider
        }

        func readElementChain(pid: pid_t, cgPoint: CGPoint, timeout: Float, maxDepth: Int) -> [QuickChatAXNodeSnapshot] {
            lock.withLock { _callCount += 1 }
            return chainProvider(pid, cgPoint)
        }

        func readWindowTitle(pid: pid_t, cgBounds: CGRect, timeout: Float) -> String? {
            lock.withLock { _titleCallCount += 1 }
            return windowTitleProvider?(pid, cgBounds)
        }
    }

    @MainActor
    private func waitUntil(
        timeoutSeconds: TimeInterval = 2.0,
        pollNanoseconds: UInt64 = 10_000_000,
        _ condition: @MainActor () -> Bool
    ) async -> Bool {
        let deadline = Date().addingTimeInterval(timeoutSeconds)
        while Date() < deadline {
            if condition() { return true }
            try? await Task.sleep(nanoseconds: pollNanoseconds)
        }
        return condition()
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
        extraBots: [BotDTO] = [],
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
            APIResponse(data: ListBotsResponse(bots: [bot, secondBot] + extraBots), error: nil)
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

        // Wait deterministically for async region capture (must succeed despite allowScreenCapture == false!)
        let capturedReady = await waitUntil(timeoutSeconds: 2.0) { coordinator.capturedScreenshot != nil }
        XCTAssertTrue(capturedReady, "User-initiated Stage 1 pick must capture even when AI tool allowScreenCapture == false")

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
        let returnedHidden = await waitUntil(timeoutSeconds: 2.0) { coordinator.stage == .hidden && pulseCount >= 1 }
        XCTAssertTrue(returnedHidden)
        XCTAssertGreaterThanOrEqual(pulseCount, 1)
    }

    // MARK: - 5. Direct-Type Escape Key Classifier

    func test05_DirectTypeEscapeClassifierRules() {
        XCTAssertEqual(QuickChatPickerGeometry.directTypeEscapeSeed(characters: "a", keyCode: 0, modifierFlags: []), "a")
        XCTAssertEqual(QuickChatPickerGeometry.directTypeEscapeSeed(characters: "你", keyCode: 0, modifierFlags: []), "你")
        XCTAssertEqual(QuickChatPickerGeometry.directTypeEscapeSeed(characters: " ", keyCode: 49, modifierFlags: []), "")
        XCTAssertEqual(QuickChatPickerGeometry.directTypeEscapeSeed(characters: "\r", keyCode: 36, modifierFlags: []), "")
        XCTAssertNil(QuickChatPickerGeometry.directTypeEscapeSeed(characters: "c", keyCode: 8, modifierFlags: [.command]))
        XCTAssertNil(QuickChatPickerGeometry.directTypeEscapeSeed(characters: " ", keyCode: 49, modifierFlags: [.option]), "Option+Space must not trigger direct-type escape")
        XCTAssertNil(QuickChatPickerGeometry.directTypeEscapeSeed(characters: "a", keyCode: 0, modifierFlags: [.option]))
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
        // Mid-screen non-menubar rect rejected (R1-P2-5)
        XCTAssertNil(StatusBarController.validatedStatusAnchorRect(CGRect(x: 700, y: 400, width: 28, height: 22), screenFrames: screens))

        // Fallback picks top-right menu zone of the screen containing startPoint (visibleFrame.maxX - 36, frame.maxY - 12: UI-P2-2)
        let fallbackOnSecondary = StatusBarController.resolvedFlyBackTargetPoint(
            anchorRect: nil,
            from: CGPoint(x: 2000, y: 500),
            screenFrames: screens
        )
        XCTAssertEqual(fallbackOnSecondary, CGPoint(x: secondary.maxX - 36, y: secondary.maxY - 12))
        XCTAssertEqual(QuickChatFlyBackTrajectory.spriteSize, 36.0)

        // Quadratic Bézier trajectory sanity & cross-screen topLimit (R1-P2-3)
        let p0 = CGPoint(x: 400, y: 350)
        let p2 = CGPoint(x: 1334, y: 887)
        let p1 = QuickChatFlyBackTrajectory.controlPoint(from: p0, to: p2, screenTopLimit: 900)
        XCTAssertEqual(QuickChatFlyBackTrajectory.point(at: 0, p0: p0, p1: p1, p2: p2), p0)
        XCTAssertEqual(QuickChatFlyBackTrajectory.point(at: 1, p0: p0, p1: p1, p2: p2), p2)
        XCTAssertLessThanOrEqual(p1.y, 892, "Control point must stay below screen top limit")
        let crossScreenTopLimit = QuickChatFlyBackTrajectory.resolvedScreenTopLimit(
            from: CGPoint(x: 400, y: 350),
            to: CGPoint(x: 2800, y: 1068),
            screenFrames: screens
        )
        XCTAssertEqual(crossScreenTopLimit, 1080, "Cross-screen top limit must take max maxY across start/target displays")
        let dur = QuickChatFlyBackTrajectory.duration(from: p0, to: p2)
        XCTAssertGreaterThanOrEqual(dur, 0.28)
        XCTAssertLessThanOrEqual(dur, 0.34)
    }

    // MARK: - 8. L10n Symmetry Check (`en` / `zh-Hans`) & Zero-Han Guard in `en`

    @MainActor
    func test08_QuickChatV2LocalizationKeysAre100PercentSymmetric() throws {
        let keys = [
            "quickchat.v2.action.clear",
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
            "quickchat.v2.source.empty_caption",
            "quickchat.v2.source.preview_title",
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
            let hasHanInEN = en.range(of: "\\p{Han}", options: .regularExpression) != nil
            XCTAssertFalse(hasHanInEN, "English localization for \(key) leaked CJK/Han characters: \(en)")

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

            // Stage 2: Real QuickChatFloatingLayout.capsuleFrame placement (empty disabled state + active state)
            let stage2Visible = CGRect(x: 0, y: 0, width: 560, height: 280)
            let lockedRect = CGRect(x: 76, y: 156, width: 408, height: 78)
            let realCapsuleFrame = QuickChatFloatingLayout.capsuleFrame(
                anchoredTo: lockedRect,
                size: CGSize(width: 400, height: QuickChatFloatingLayout.capsuleSingleLineHeight),
                in: stage2Visible
            )
            let dockedFrame = QuickChatPickerGeometry.dockedAvatarFrame(forLockedRect: lockedRect, inScreenFrame: stage2Visible)
            XCTAssertFalse(realCapsuleFrame.intersects(dockedFrame), "Stage 2 visual proof must use real capsuleFrame with 0 overlap")
            XCTAssertGreaterThanOrEqual(dockedFrame.minY - realCapsuleFrame.maxY, 8.0)

            for (shotName, draftText) in [("stage2-capsule-\(mode.suffix).png", ""), ("stage2-capsule-active-\(mode.suffix).png", "Summarize rollout risks and rollback steps")] {
                let stage2Host = NSView(frame: stage2Visible)
                stage2Host.wantsLayer = true
                stage2Host.appearance = mode.appearance
                stage2Host.layer?.backgroundColor = mode.bgColor.cgColor

                let stage2Mock = NSTextField(wrappingLabelWithString: "• Server-side auto-upgrade now supports asynchronous background execution with live progress queries and automatic rollback.")
                stage2Mock.font = NSFont.systemFont(ofSize: 13, weight: .regular)
                stage2Mock.textColor = mode.avatarMode == .dark ? NSColor(white: 0.84, alpha: 1) : NSColor(white: 0.18, alpha: 1)
                stage2Mock.frame = NSRect(x: 88, y: 164, width: 384, height: 56)
                stage2Host.addSubview(stage2Mock)

                let lockedCanvas = QuickChatPickerCanvasView(frame: stage2Host.bounds)
                lockedCanvas.appearance = mode.appearance
                lockedCanvas.setAvatarImage(avatarImg)
                lockedCanvas.updateHighlight(localRect: lockedRect, isProtected: false, animated: false)
                lockedCanvas.updateCursorAvatar(localFrame: dockedFrame, visible: true)
                stage2Host.addSubview(lockedCanvas)

                let capsule = QuickChatCapsuleView(l10n: session.languageCoordinator, frame: realCapsuleFrame)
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
                    initialText: draftText
                )
                stage2Host.addSubview(capsule)

                let stage2Win = NSWindow(
                    contentRect: NSRect(x: -3200, y: 200, width: stage2Visible.width, height: stage2Visible.height),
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
                try renderOffscreenView(stage2Host, appearance: mode.appearance, to: dirURL.appendingPathComponent(shotName))
                stage2Win.orderOut(nil)
            }

            // Stage 3: Floating 420×540 Mini Chat Window with Crisp Top Glass Chrome + 24pt Source Badge + Compact Composer
            let miniVC = QuickChatMiniChatViewController(session: session, workspaceStore: workspace)
            miniVC.loadViewIfNeeded()
            miniVC.view.appearance = mode.appearance
            miniVC.view.frame = NSRect(x: 0, y: 0, width: 420, height: 540)
            miniVC.setActiveBot(id: bot.id)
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

            // Stage 3 Narrow 360pt + Long Bot Name (UI-P0-2 zero collision visual proof)
            let longBot = BotDTO(
                id: "bot-qcv2-long",
                userID: "u-qcv2-1",
                name: "Autonomous Enterprise Research Assistant",
                avatarIcon: "prism",
                avatarColor: "graphite",
                createdAt: now,
                updatedAt: now
            )
            let (longCoord, longSession, longWorkspace, _, _, longSuite) = try await makeFixture(extraBots: [longBot])
            defer {
                longCoord.dismissImmediately()
                UserDefaults(suiteName: longSuite)?.removePersistentDomain(forName: longSuite)
            }
            let longThread = longWorkspace.threadStore.state(for: longBot.id)
            longWorkspace.threadStore.setSourceBadge(
                EphemeralMessageSourceBadge(
                    botID: longBot.id,
                    bundleID: "com.apple.mail",
                    appName: "Mail",
                    snippet: "Server-side auto-upgrade now supports async execution"
                ),
                forClientMsgID: "cid-proof-1"
            )
            longWorkspace.threadStore.associateSourceBadge(clientMsgID: "cid-proof-1", serverMessageID: "narrow-msg-proof-u1")
            let longTicket = longThread.ledger.issueFetchTicket()
            longThread.ledger.applySnapshot(messages.map {
                MessageDTO(
                    id: "narrow-\($0.id)",
                    botID: longBot.id,
                    userID: $0.userID,
                    seq: $0.seq,
                    clientMsgID: $0.clientMsgID,
                    role: $0.role,
                    content: $0.content,
                    status: $0.status,
                    createdAt: $0.createdAt,
                    updatedAt: $0.updatedAt
                )
            }, ticket: longTicket, hasMoreBefore: false)
            longThread.hasLoadedInitial = true
            longThread.bumpVersion()

            let narrowVC = QuickChatMiniChatViewController(session: longSession, workspaceStore: longWorkspace)
            narrowVC.loadViewIfNeeded()
            narrowVC.view.appearance = mode.appearance
            narrowVC.view.frame = NSRect(x: 0, y: 0, width: 360, height: 480)
            narrowVC.setActiveBot(id: longBot.id)
            let narrowWin = NSWindow(
                contentRect: NSRect(x: -3200, y: 200, width: 360, height: 480),
                styleMask: [.borderless],
                backing: .buffered,
                defer: false
            )
            narrowWin.isReleasedWhenClosed = false
            narrowWin.isOpaque = false
            narrowWin.backgroundColor = .clear
            narrowWin.appearance = mode.appearance
            narrowWin.contentView = narrowVC.view
            narrowWin.orderBack(nil)
            narrowVC.syncFromThread(resetScrollToBottom: true)
            try await Task.sleep(nanoseconds: 100_000_000)
            narrowVC.view.layoutSubtreeIfNeeded()
            try renderOffscreenView(narrowVC.view, appearance: mode.appearance, to: dirURL.appendingPathComponent("stage3-minichat-narrow360-\(mode.suffix).png"))
            narrowWin.orderOut(nil)
        }

        // Stage 3 Live Light <-> Dark Hot-Switch Proof on ONE SINGLE QuickChatMiniChatViewController instance (UI-P0-3)
        let hotVC = QuickChatMiniChatViewController(session: session, workspaceStore: workspace)
        hotVC.loadViewIfNeeded()
        hotVC.view.frame = NSRect(x: 0, y: 0, width: 420, height: 540)
        hotVC.setActiveBot(id: bot.id)
        let hotWin = NSWindow(
            contentRect: NSRect(x: -3200, y: 200, width: 420, height: 540),
            styleMask: [.borderless],
            backing: .buffered,
            defer: false
        )
        hotWin.isReleasedWhenClosed = false
        hotWin.isOpaque = false
        hotWin.backgroundColor = .clear
        hotWin.appearance = NSAppearance(named: .darkAqua)!
        hotWin.contentView = hotVC.view
        hotWin.orderBack(nil)
        hotVC.syncFromThread(resetScrollToBottom: true)
        try await Task.sleep(nanoseconds: 80_000_000)

        // Hot-switch Dark -> Light WITHOUT manually calling applyCanvasAppearance()!
        let lightApp = NSAppearance(named: .aqua)!
        hotWin.appearance = lightApp
        hotVC.view.appearance = lightApp
        try await Task.sleep(nanoseconds: 80_000_000)
        try renderOffscreenView(hotVC.view, appearance: lightApp, to: dirURL.appendingPathComponent("stage3-minichat-hotswitch-light.png"))

        // Hot-switch Light -> Dark on the EXACT same instance!
        let darkApp = NSAppearance(named: .darkAqua)!
        hotWin.appearance = darkApp
        hotVC.view.appearance = darkApp
        try await Task.sleep(nanoseconds: 80_000_000)
        try renderOffscreenView(hotVC.view, appearance: darkApp, to: dirURL.appendingPathComponent("stage3-minichat-hotswitch-dark.png"))
        hotWin.orderOut(nil)
    }

    // MARK: - 10. R2 Security Circuit Breakers (R1-P0-1, R1-P0-2, R1-P0-3, R1-P1-2, R1-P1-3)

    @MainActor
    func test10_R2SecurityCircuitBreakersPrivateWindowSubtreeHighLayerUnresolvedTranslucentAndAXTitle() async throws {
        let primaryH: CGFloat = 900

        // R1-P0-1: Private browsing window single-click MUST return kind == .protected & isProtected == true
        let safariPrivate = QuickChatWindowCandidate(
            windowID: 610,
            ownerPID: 6100,
            bundleID: "com.apple.Safari",
            appName: "Safari",
            windowTitle: "Banking — Private Browsing",
            cgBounds: CGRect(x: 100, y: 100, width: 800, height: 600)
        )
        let axPrivateReader = CountingAXReader { _, _ in
            XCTFail("Private browsing window must fail closed BEFORE AX IPC!")
            return []
        }
        let privateEngine = QuickChatElementProbeEngine(
            windowListProvider: StaticWindowListProvider(windows: [safariPrivate]),
            axReader: axPrivateReader,
            isAXTrusted: { true },
            ownPID: 99999
        )
        let privateResult = privateEngine.probeSync(atAppKitPoint: CGPoint(x: 300, y: 650), primaryScreenHeight: primaryH)
        XCTAssertEqual(privateResult?.kind, .protected)
        XCTAssertEqual(privateResult?.isProtected, true)
        XCTAssertEqual(privateResult?.privateBrowsingRedacted, true)
        XCTAssertEqual(axPrivateReader.callCount, 0)

        // Secondary defense in QuickChatCoordinator: privateBrowsingRedacted blocks capture & outbound context
        final class CaptureFlag: @unchecked Sendable {
            let lock = NSLock()
            var called = false
        }
        let capFlag = CaptureFlag()
        let fakeCache = ShareableContentCache(provider: {
            ShareableContentSnapshot(displays: [ShareableDisplayInfo(displayID: CGMainDisplayID(), frame: CGRect(x: 0, y: 0, width: 1440, height: 900), width: 1440, height: 900)], windows: [])
        })
        let spyCapture = ScreenCaptureService(
            watch: SCKWatch(),
            cache: fakeCache,
            preflightPermission: { true },
            rectCapturer: { _, _, _, _ in
                capFlag.lock.withLock { capFlag.called = true }
                return Self.makeSolidCGImage()
            }
        )
        let (coord, _, _, _, _, suite) = try await makeFixture(probeEngine: privateEngine, screenCaptureService: spyCapture)
        defer {
            coord.dismissImmediately()
            UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite)
        }
        let forgedPrivateSelection = QuickChatPickedSelection(
            appKitRect: CGRect(x: 100, y: 200, width: 400, height: 200),
            cgRect: CGRect(x: 100, y: 500, width: 400, height: 200),
            displayID: CGMainDisplayID(),
            isCustomRegion: false,
            isProtected: false, // Even if caller forgot isProtected, privateBrowsingRedacted must fail closed!
            snapshot: EphemeralContextSnapshot(appName: "Safari", privateBrowsingRedacted: true),
            appIcon: nil,
            snippet: ""
        )
        coord.enterStage2Capsule(selection: forgedPrivateSelection, initialText: "")
        XCTAssertNil(coord.buildOutboundEphemeralContext(), "Secondary defense must block outbound context when privateBrowsingRedacted == true")
        XCTAssertFalse(capFlag.lock.withLock { capFlag.called }, "Secondary defense must never capture private browsing window")

        // R1-P0-2: Form parent container with secure descendant OR timed-out security scan MUST fail closed!
        let normalWin = QuickChatWindowCandidate(
            windowID: 611,
            ownerPID: 6101,
            bundleID: "com.apple.Safari",
            appName: "Safari",
            windowTitle: "Login Portal",
            cgBounds: CGRect(x: 100, y: 100, width: 900, height: 600)
        )
        let secureDescendantOutcome = QuickChatAXSelectionPolicy.selectSemanticNode(
            chain: [
                QuickChatAXNodeSnapshot(role: "AXStaticText", cgFrame: CGRect(x: 200, y: 200, width: 30, height: 14), value: "Password"),
                QuickChatAXNodeSnapshot(role: "AXGroup", cgFrame: CGRect(x: 180, y: 180, width: 360, height: 120), containsSecureDescendant: true),
            ],
            windowBounds: normalWin.cgBounds
        )
        XCTAssertEqual(secureDescendantOutcome, .protectedSecureField)

        let scanTimeoutOutcome = QuickChatAXSelectionPolicy.selectSemanticNode(
            chain: [
                QuickChatAXNodeSnapshot(role: "AXGroup", cgFrame: CGRect(x: 180, y: 180, width: 360, height: 120), securityScanFailedOrTimedOut: true),
            ],
            windowBounds: normalWin.cgBounds
        )
        XCTAssertEqual(scanTimeoutOutcome, .protectedSecureField)

        // R1-P0-3: High-layer SecurityAgent / TouchID & unresolved PID caught BEFORE layer filter in both hitTest & marquee!
        let securityAgentHighLayer = QuickChatWindowCandidate(
            windowID: 612,
            ownerPID: 6102,
            bundleID: "",
            appName: "SecurityAgent",
            windowTitle: "Authentication",
            cgBounds: CGRect(x: 200, y: 200, width: 400, height: 220),
            layer: 1000
        )
        let unresolvedWin = QuickChatWindowCandidate(
            windowID: 613,
            ownerPID: 0,
            bundleID: "",
            appName: "",
            windowTitle: "",
            cgBounds: CGRect(x: 200, y: 200, width: 400, height: 220),
            layer: 500,
            isUnresolvedIdentity: true
        )
        XCTAssertTrue(securityAgentHighLayer.isForbidden)
        XCTAssertTrue(unresolvedWin.isForbidden)

        let hitHighLayer = QuickChatAXSelectionPolicy.hitTestTopWindow(
            at: CGPoint(x: 300, y: 300),
            windows: [securityAgentHighLayer, normalWin],
            excludingPID: 99999,
            excludingWindowIDs: []
        )
        XCTAssertEqual(hitHighLayer?.windowID, 612, "High-layer SecurityAgent must NOT be skipped past to reveal normalWin")

        let marqueeHighLayer = QuickChatAXSelectionPolicy.validateMarquee(
            cgRect: CGRect(x: 220, y: 220, width: 200, height: 150),
            windows: [unresolvedWin, normalWin],
            excludingPID: 99999,
            excludingWindowIDs: []
        )
        XCTAssertTrue(marqueeHighLayer.isProtected, "High-layer unresolved process window must fail closed in marquee")

        // R1-P1-2: Translucent overlay above 1Password must NOT subtract from uncoveredRects!
        let translucentOverlay = QuickChatWindowCandidate(
            windowID: 614,
            ownerPID: 6104,
            bundleID: "com.apple.Notes",
            appName: "Notes",
            windowTitle: "HUD",
            cgBounds: CGRect(x: 100, y: 100, width: 500, height: 500),
            layer: 0,
            alpha: 0.5
        )
        let vaultWin = QuickChatWindowCandidate(
            windowID: 615,
            ownerPID: 6105,
            bundleID: "com.1password.1password",
            appName: "1Password",
            windowTitle: "Vault",
            cgBounds: CGRect(x: 150, y: 150, width: 300, height: 300),
            layer: 0,
            alpha: 1.0
        )
        let marqueeThroughTranslucent = QuickChatAXSelectionPolicy.validateMarquee(
            cgRect: CGRect(x: 180, y: 180, width: 200, height: 200),
            windows: [translucentOverlay, vaultWin],
            excludingPID: 99999,
            excludingWindowIDs: []
        )
        XCTAssertTrue(marqueeThroughTranslucent.isProtected, "Translucent alpha < 0.99 window must not occlude underlying 1Password")

        // R1-P1-3: Empty kCGWindowName (Screen Recording denied) falls back to AXWindow title & protects private/vault windows
        let untitledBrowser = QuickChatWindowCandidate(
            windowID: 616,
            ownerPID: 6106,
            bundleID: "com.google.Chrome",
            appName: "Google Chrome",
            windowTitle: "",
            cgBounds: CGRect(x: 100, y: 100, width: 800, height: 600)
        )
        let axTitleReader = CountingAXReader(
            chainProvider: { _, _ in
                XCTFail("AX chain must NOT be queried once AXWindow title reveals Incognito")
                return []
            },
            windowTitleProvider: { _, _ in "Google Chrome — Incognito" }
        )
        let titleFallbackEngine = QuickChatElementProbeEngine(
            windowListProvider: StaticWindowListProvider(windows: [untitledBrowser]),
            axReader: axTitleReader,
            isAXTrusted: { true },
            ownPID: 99999
        )
        let incognitoHit = titleFallbackEngine.probeSync(atAppKitPoint: CGPoint(x: 300, y: 650), primaryScreenHeight: primaryH)
        XCTAssertEqual(incognitoHit?.kind, .protected)
        XCTAssertEqual(incognitoHit?.isProtected, true)
        XCTAssertEqual(incognitoHit?.privateBrowsingRedacted, true)
        XCTAssertEqual(axTitleReader.titleCallCount, 1)
        XCTAssertEqual(axTitleReader.callCount, 0)
    }

    // MARK: - 11. R2 ShareableContentCache Invalidation When Excluding New Window IDs (R1-P1-1)

    func test11_R2ShareableContentCacheInvalidatesWhenExcludingWindowIDMissingFromSnapshot() async throws {
        final class Counter: @unchecked Sendable {
            let lock = NSLock()
            var count = 0
        }
        let counter = Counter()
        let cache = ShareableContentCache(
            displayTTL: 60,
            windowTTL: 60,
            provider: {
                let n = counter.lock.withLock {
                    counter.count += 1
                    return counter.count
                }
                let windows: [ShareableWindowInfo] = n == 1
                    ? []
                    : [ShareableWindowInfo(windowID: 8888, frame: CGRect(x: 0, y: 0, width: 1440, height: 900), title: "Fairy Overlay", owningApplicationBundleID: "com.eloxt.fairy", isOnScreen: true)]
                return ShareableContentSnapshot(
                    displays: [ShareableDisplayInfo(displayID: 77, frame: CGRect(x: 0, y: 0, width: 1440, height: 900), width: 1440, height: 900)],
                    windows: windows
                )
            }
        )
        let service = ScreenCaptureService(
            watch: SCKWatch(),
            cache: cache,
            preflightPermission: { true },
            rectCapturer: { _, _, _, _ in Self.makeSolidCGImage(width: 120, height: 80) }
        )

        // Warm cache with snapshot #1 (does not contain windowID 8888)
        _ = try await cache.freshSnapshot(maxAge: 60)
        XCTAssertEqual(counter.lock.withLock { counter.count }, 1)

        // Capture excluding windowID 8888 -> MUST invalidate stale cache and re-fetch snapshot #2!
        _ = try await service.capture(region: .rect(CGRect(x: 100, y: 100, width: 300, height: 200), displayID: 77, excludingWindowIDs: [8888]))
        XCTAssertEqual(counter.lock.withLock { counter.count }, 2, "Missing excludedWindowID must force ShareableContentCache invalidation")
    }

    // MARK: - 12. R2 Probe Concurrency cancelEpoch Decoupling & Async MouseUp (R1-P1-4, R1-P1-6)

    @MainActor
    func test12_R2ProbeCancelEpochPreventsHoverStarvationAndGuardsStaleDelivery() async throws {
        let win = QuickChatWindowCandidate(
            windowID: 710,
            ownerPID: 7100,
            bundleID: "com.apple.TextEdit",
            appName: "TextEdit",
            windowTitle: "Notes.txt",
            cgBounds: CGRect(x: 100, y: 100, width: 800, height: 600)
        )
        let engine = QuickChatElementProbeEngine(
            windowListProvider: StaticWindowListProvider(windows: [win]),
            axReader: CountingAXReader { _, pt in
                [QuickChatAXNodeSnapshot(role: "AXRow", cgFrame: CGRect(x: pt.x - 40, y: pt.y - 20, width: 200, height: 48), value: "Row")]
            },
            isAXTrusted: { true },
            ownPID: 99999,
            throttleInterval: 0,
            minPointerDelta: 0
        )

        let deliveredCount = OSAllocatedUnfairLock(initialState: 0)
        for i in 0..<5 {
            engine.scheduleProbe(
                atAppKitPoint: CGPoint(x: 220 + CGFloat(i * 15), y: 600),
                primaryScreenHeight: 900,
                force: true
            ) { result in
                if result != nil {
                    deliveredCount.withLock { $0 += 1 }
                }
            }
        }
        let delivered = await waitUntil(timeoutSeconds: 2.0) { deliveredCount.withLock { $0 >= 1 } }
        XCTAssertTrue(delivered, "Continuous hover movement must not starve probe delivery")

        // Verify picker rejects stale probe results from an old cancelEpoch
        let (_, session, _, _, _, suite) = try await makeFixture()
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }
        let picker = QuickChatPickerOverlayController(
            probeEngine: engine,
            l10n: session.languageCoordinator,
            installSystemMonitors: false,
            asyncProbeOnMouseUp: true,
            screenFramesProvider: { [CGRect(x: 0, y: 0, width: 1440, height: 900)] }
        )
        defer { picker.hideImmediately() }
        picker.beginPicking(bot: nil, axGranted: true, screenRecordingGranted: true, initialPointerLocation: CGPoint(x: 220, y: 600))
        let oldEpoch = engine.currentCancelEpoch
        engine.cancelAll()
        let stale = QuickChatProbeResult(
            cancelEpoch: oldEpoch,
            generation: 999,
            kind: .element,
            appKitFrame: CGRect(x: 200, y: 500, width: 100, height: 50),
            cgFrame: CGRect(x: 200, y: 350, width: 100, height: 50),
            displayID: CGMainDisplayID(),
            windowID: 710,
            ownerPID: 7100,
            bundleID: "com.apple.TextEdit",
            appName: "TextEdit",
            windowTitle: "Notes.txt",
            snippet: "Stale",
            extractedText: "Stale",
            isProtected: false,
            axDegraded: false,
            privateBrowsingRedacted: false
        )
        picker.applyProbeResult(stale)
        XCTAssertNil(picker.lastProbeResult, "Stale probe result from superseded cancelEpoch must be rejected")

        // Async marquee validation on mouseUp (R1-P1-6)
        var asyncMarqueeReceived = false
        picker.onAction = { action in
            if case .completedMarquee = action {
                asyncMarqueeReceived = true
            }
        }
        picker.handleMouseDown(at: CGPoint(x: 200, y: 500))
        picker.handleMouseDragged(to: CGPoint(x: 340, y: 620))
        picker.handleMouseUp(at: CGPoint(x: 340, y: 620))
        let gotAsyncMarquee = await waitUntil(timeoutSeconds: 2.0) { asyncMarqueeReceived }
        XCTAssertTrue(gotAsyncMarquee, "asyncProbeOnMouseUp must complete marquee validation off-main and notify MainActor")
    }

    // MARK: - 13. R2 Stage 3 Live SSE Streaming, Bot Switch Re-Observation & All 8 Rich Card Callbacks (R1-P0-4, R1-P0-5, UI-P1-7)

    @MainActor
    func test13_R2Stage3LiveSSEReobservationAcrossBotSwitchAndAll8RichCardCallbacks() async throws {
        let now = Date()
        let (_, session, workspace, _, transport, suite) = try await makeFixture()
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        let miniVC = QuickChatMiniChatViewController(session: session, workspaceStore: workspace)
        // Critical R1-P0-4 reproduction: loadView() runs BEFORE setActiveBot (activeBotID == nil at loadView)
        miniVC.loadViewIfNeeded()
        miniVC.view.frame = NSRect(x: 0, y: 0, width: 420, height: 540)
        XCTAssertNil(miniVC.activeBotID)

        // Activate Bot 1 and stream a live SSE update into ThreadStore
        let bot1 = workspace.bots[0]
        let bot2 = workspace.bots[1]
        miniVC.setActiveBot(id: bot1.id)

        let thread1 = workspace.threadStore.state(for: bot1.id)
        let ticket1 = thread1.ledger.issueFetchTicket()
        thread1.ledger.applySnapshot([
            MessageDTO(id: "sse-b1-1", botID: bot1.id, userID: "u-qcv2-1", seq: 1, role: .assistant, content: "Live chunk 1", status: .streaming, createdAt: now, updatedAt: now),
        ], ticket: ticket1, hasMoreBefore: false)
        thread1.hasLoadedInitial = true
        thread1.bumpVersion()

        let bot1Observed = await waitUntil(timeoutSeconds: 2.0) {
            miniVC.messageScrollController.retainedRows["s:sse-b1-1"] != nil
        }
        XCTAssertTrue(bot1Observed, "Stage 3 must observe live SSE updates on Bot 1 even when loadView ran before setActiveBot")

        // Switch to Bot 2 and stream a live SSE update into Bot 2's ThreadStore
        miniVC.setActiveBot(id: bot2.id)
        let thread2 = workspace.threadStore.state(for: bot2.id)
        let ticket2 = thread2.ledger.issueFetchTicket()
        thread2.ledger.applySnapshot([
            MessageDTO(id: "sse-b2-1", botID: bot2.id, userID: "u-qcv2-1", seq: 1, role: .assistant, content: "Bot 2 live delta", status: .streaming, createdAt: now, updatedAt: now),
        ], ticket: ticket2, hasMoreBefore: false)
        thread2.hasLoadedInitial = true
        thread2.bumpVersion()

        let bot2Observed = await waitUntil(timeoutSeconds: 2.0) {
            miniVC.messageScrollController.retainedRows["s:sse-b2-1"] != nil
        }
        XCTAssertTrue(bot2Observed, "Stage 3 must restart observation on Bot switch and receive live SSE updates for Bot 2")

        // R1-P0-5 & UI-P1-7: Verify ALL 8 rich-card callbacks are wired and reach ThreadStore / API
        var browserOpened = false
        workspace.threadStore.onOpenBrowserWindow = { browserOpened = true }
        let cb = miniVC.messageScrollController.callbacks
        XCTAssertNotNil(cb.onOpenBrowserWindow)
        cb.onOpenBrowserWindow?()
        XCTAssertTrue(browserOpened)

        cb.onSubmitQuestion("q-1", [ToolQuestionAnswerDTO(questionID: "q-1", selectedOptionIDs: ["Yes"], otherText: nil)])
        cb.onSkipQuestion("q-2")
        cb.onApproveTool("ap-1", true)
        cb.onCancelTool("ap-2")
        cb.onStopTool("ap-3")
        cb.onResumeBrowserHandoff("bh-1")
        cb.onCancelBrowserHandoff("bh-2")

        let allHitTransport = await waitUntil(timeoutSeconds: 2.0) {
            let paths = transport.requests.map(\.url.path)
            return paths.contains(where: { $0.contains("/questions/q-1") })
                && paths.contains(where: { $0.contains("/questions/q-2") })
                && paths.contains(where: { $0.contains("/approvals/ap-1") })
                && paths.contains(where: { $0.contains("/approvals/ap-2") })
                && paths.contains(where: { $0.contains("/approvals/ap-3") })
                && paths.contains(where: { $0.contains("/browser-handoffs/bh-1") })
                && paths.contains(where: { $0.contains("/browser-handoffs/bh-2") })
        }
        XCTAssertTrue(allHitTransport, "All 7 backend rich-card callbacks + onOpenBrowserWindow must be wired in Stage 3")
    }

    // MARK: - 14. R2 Stage 2 Docked Avatar Clearance, Overlay Z-Order, Element +4pt Continuity & Chip Inset (UI-P0-1, UI-P1-6, UI-P2-3)

    @MainActor
    func test14_R2Stage2CapsuleDockedAvatarClearanceOverlayLevelAndChipInset() async throws {
        let visible = CGRect(x: 0, y: 0, width: 1440, height: 900)
        let picked = CGRect(x: 420, y: 360, width: 520, height: 140)
        let docked = QuickChatPickerGeometry.dockedAvatarFrame(forLockedRect: picked, inScreenFrame: visible)
        let capsule = QuickChatFloatingLayout.capsuleFrame(anchoredTo: picked, in: visible)

        XCTAssertFalse(capsule.intersects(docked), "Stage 2 capsule must never overlap the bottom-docked 28×28 sprite")
        XCTAssertGreaterThanOrEqual(docked.minY - capsule.maxY, 8.0, "Stage 2 capsule must keep >= 8pt clearance below docked sprite")

        // Verify Stage 2 overlay panel level is strictly below floating panel level
        let (coordinator, _, _, _, _, suite) = try await makeFixture()
        defer {
            coordinator.dismissImmediately()
            UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite)
        }
        let sel = QuickChatPickedSelection(
            appKitRect: picked,
            cgRect: CGRect(x: 420, y: 400, width: 520, height: 140),
            displayID: CGMainDisplayID(),
            isCustomRegion: false,
            isProtected: false,
            snapshot: EphemeralContextSnapshot(appName: "Mail", windowTitle: "Inbox"),
            appIcon: nil,
            snippet: "Inbox"
        )
        coordinator.enterStage2Capsule(selection: sel, initialText: "")
        let overlayLevels = coordinator.pickerController.panelLevelsForTesting
        XCTAssertFalse(overlayLevels.isEmpty)
        for lvl in overlayLevels {
            XCTAssertLessThan(lvl.rawValue, coordinator.floatingPanelController.panel.level.rawValue, "Stage 2 overlay panel must sit strictly below Stage 2 floating capsule")
        }

        // UI-P2-3: Chip flipped inside top-left near screen top must inset X by +8pt
        let nearTopSelection = CGRect(x: 100, y: 740, width: 400, height: 145)
        let chip = QuickChatPickerGeometry.chipFrame(
            forSelectionRect: nearTopSelection,
            chipSize: CGSize(width: 180, height: 30),
            inScreenFrame: visible
        )
        XCTAssertGreaterThanOrEqual(chip.minX, nearTopSelection.minX + 8.0, "Chip flipped inside selection must inset +8pt past left stroke")
    }

    // MARK: - 15. R2 Stage 3 Narrow 360-640pt Zero Collision, Live Appearance Hot-Switch, Soft Edge & Compact Composer (UI-P0-2, UI-P0-3, UI-P1-3, UI-P2-1)

    @MainActor
    func test15_R2Stage3Narrow360ZeroCollisionLiveAppearanceHotSwitchAndCompactComposer() async throws {
        let now = Date()
        let longBot = BotDTO(
            id: "bot-long-360",
            userID: "u-qcv2-1",
            name: "Autonomous Enterprise Research & Synthesis Assistant Pro",
            avatarIcon: "prism",
            avatarColor: "graphite",
            createdAt: now,
            updatedAt: now
        )
        let (_, session, workspace, _, _, suite) = try await makeFixture(extraBots: [longBot])
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        let miniVC = QuickChatMiniChatViewController(session: session, workspaceStore: workspace)
        miniVC.loadViewIfNeeded()
        miniVC.setActiveBot(id: longBot.id)

        // UI-P0-2: Sweep 360..640pt widths and assert >= 8pt clearance on both sides of botCapsule
        for width in [CGFloat(360), 380, 420, 500, 640] {
            miniVC.view.frame = NSRect(x: 0, y: 0, width: width, height: 500)
            miniVC.view.layoutSubtreeIfNeeded()
            let closeF = miniVC.closeButtonForTesting.frame
            let capF = miniVC.botCapsuleViewForTesting.frame
            let repickF = miniVC.repickButtonForTesting.frame
            XCTAssertFalse(capF.intersects(closeF), "Bot capsule collided with close button at width \(width)")
            XCTAssertFalse(capF.intersects(repickF), "Bot capsule collided with viewfinder button at width \(width)")
            XCTAssertGreaterThanOrEqual(capF.minX, closeF.maxX + 8.0, "Expected >= 8pt left gap at width \(width)")
            XCTAssertLessThanOrEqual(capF.maxX, repickF.minX - 8.0, "Expected >= 8pt right gap at width \(width)")
        }

        // UI-P0-3: Live Light <-> Dark hot-switch on same controller instance updates canvasRoot layer automatically
        let win = NSWindow(contentRect: NSRect(x: -3200, y: 200, width: 420, height: 540), styleMask: [.borderless], backing: .buffered, defer: false)
        win.isReleasedWhenClosed = false
        win.contentView = miniVC.view
        defer { win.orderOut(nil) }

        win.appearance = NSAppearance(named: .aqua)!
        miniVC.view.appearance = NSAppearance(named: .aqua)!
        let lightBG = NSColor(cgColor: miniVC.view.layer!.backgroundColor!)?.usingColorSpace(.sRGB)
        XCTAssertNotNil(lightBG)
        XCTAssertGreaterThan(lightBG?.redComponent ?? 0, 0.90, "Light appearance canvas must be #FCFCFC")

        win.appearance = NSAppearance(named: .darkAqua)!
        miniVC.view.appearance = NSAppearance(named: .darkAqua)!
        let darkBG = NSColor(cgColor: miniVC.view.layer!.backgroundColor!)?.usingColorSpace(.sRGB)
        XCTAssertNotNil(darkBG)
        XCTAssertLessThan(darkBG?.redComponent ?? 1, 0.15, "Dark appearance canvas must hot-switch to #141414")

        // UI-P1-3: Native soft scroll edge on macOS 26+
        if #available(macOS 26.0, *) {
            XCTAssertTrue(miniVC.usesNativeSoftScrollEdgeForTesting)
            if !FairyAccessibility.shouldReduceTransparency {
                XCTAssertTrue(miniVC.topFadeViewForTesting.isHidden, "Fallback topFadeView must be hidden under macOS 26 native soft edge")
            }
        }

        // UI-P2-1: Stage 3 compact composer metrics (46pt / r23 / 30×30)
        XCTAssertTrue(miniVC.composerView.isCompact)
        XCTAssertEqual(miniVC.composerView.currentCornerRadiusForTesting, 23, accuracy: 0.5)
        XCTAssertEqual(miniVC.composerView.attachButtonForTesting.frame.width, 30, accuracy: 0.5)
        XCTAssertEqual(miniVC.composerView.sendOrStopButtonForTesting.frame.width, 30, accuracy: 0.5)
        XCTAssertEqual(miniVC.composerView.dockSurfaceForTesting.frame.height, 46, accuracy: 0.5)
    }

    // MARK: - 16. R2 Stage 2 IME Blur Guard, In-Flight Capture Await, Disabled Send & OpenPrivacy Reset (R1-P1-7, R1-P1-8, R1-P2-9, UI-P1-2)

    @MainActor
    func test16_R2IMEBlurGuardInFlightCaptureAwaitDisabledSendAndOpenPrivacyReset() async throws {
        let now = Date()
        let sendRespBody = try FairyJSON.encoder.encode(
            APIResponse(
                data: SendMessageResponse(
                    userMessage: MessageDTO(id: "srv-await-1", botID: "bot-qcv2-1", userID: "u-qcv2-1", seq: 1, clientMsgID: "cid-await", role: .user, content: "Explain chart", status: .completed, createdAt: now, updatedAt: now),
                    assistantMessage: nil,
                    runID: ""
                ),
                error: nil
            )
        )
        let fakeCache = ShareableContentCache(provider: {
            ShareableContentSnapshot(displays: [ShareableDisplayInfo(displayID: CGMainDisplayID(), frame: CGRect(x: 0, y: 0, width: 1440, height: 900), width: 1440, height: 900)], windows: [])
        })
        let delayedCapture = ScreenCaptureService(
            watch: SCKWatch(),
            cache: fakeCache,
            preflightPermission: { true },
            rectCapturer: { _, _, _, _ in
                try? await Task.sleep(nanoseconds: 90_000_000)
                return Self.makeSolidCGImage(width: 240, height: 120)
            }
        )
        let (coordinator, _, _, _, transport, suite) = try await makeFixture(
            screenCaptureService: delayedCapture,
            nowProvider: { 200.0 },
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

        let sel = QuickChatPickedSelection(
            appKitRect: CGRect(x: 200, y: 400, width: 320, height: 140),
            cgRect: CGRect(x: 200, y: 360, width: 320, height: 140),
            displayID: CGMainDisplayID(),
            isCustomRegion: true,
            isProtected: false,
            snapshot: EphemeralContextSnapshot(appName: "Preview", windowTitle: "Chart.png"),
            appIcon: nil,
            snippet: "320 × 140"
        )
        coordinator.enterStage2Capsule(selection: sel, initialText: "")

        // UI-P1-2: Empty text keeps send button disabled (WCAG AA)
        XCTAssertFalse(coordinator.floatingPanelController.capsuleView.sendButtonForTesting.isEnabled)

        // R1-P1-8: Active IME markedText protects Stage 2 from outside-click & resignActive dismissal!
        coordinator.floatingPanelController.capsuleView.textView.setMarkedText(
            "ni",
            selectedRange: NSRange(location: 2, length: 0),
            replacementRange: NSRange(location: NSNotFound, length: 0)
        )
        XCTAssertTrue(coordinator.floatingPanelController.capsuleView.hasActiveIMEMarkedText)
        coordinator.handleOutsideClick(at: CGPoint(x: 5, y: 5))
        coordinator.handleApplicationDidResignActive()
        XCTAssertEqual(coordinator.stage, .composingCapsule, "Active IME composition must block Stage 2 outside-click / resignActive dismissal")
        coordinator.floatingPanelController.capsuleView.textView.unmarkText()

        // R1-P1-7: Submit immediately while 90ms capture is still in-flight -> must await capture and include screenshotBase64!
        XCTAssertTrue(coordinator.isCapturingRegion)
        await coordinator.submitStage2Draft("Explain chart", animated: false)
        let postReq = transport.requests.last(where: { $0.url.path == "/v1/bots/bot-qcv2-1/messages" && $0.method == "POST" })
        let postBodyString = postReq?.body.flatMap { String(data: $0, encoding: .utf8) } ?? ""
        XCTAssertTrue(postBodyString.contains("screenshot_base64"), "submitStage2Draft must await in-flight capture instead of silently dropping screenshot")

        // R1-P2-9: .openPrivacyPane while repicking from Stage 3 cleanly resets repick & panel state
        coordinator.startStage1Picking(returningToMiniChat: true, initialPointerLocation: CGPoint(x: 300, y: 300))
        XCTAssertTrue(coordinator.isReturningToMiniChatAfterRepick)
        coordinator.handlePickerAction(.openPrivacyPane(.screenCapture))
        XCTAssertEqual(coordinator.stage, .hidden)
        XCTAssertFalse(coordinator.isReturningToMiniChatAfterRepick)
        XCTAssertEqual(coordinator.floatingPanelController.mode, .hidden)
    }

    // MARK: - 17. R2 Source Badge Aspect Fill, 64-Entry Eviction, Empty Caption & Narrow HoverBar Avoidance (UI-P1-2, UI-P1-5, R1-P2-8, UI-P2-4)

    @MainActor
    func test17_R2SourceBadgeAspectFillEvictionEmptyCaptionAndNarrowHoverBarAvoidance() async throws {
        let (coordinator, session, workspace, _, _, suite) = try await makeFixture()
        defer {
            coordinator.dismissImmediately()
            UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite)
        }

        // UI-P1-5: Wide 400×100 image -> Aspect Fill Center Crop square 48×48 PNG (center color preserved, not stretched)
        let wideCG = Self.makeSolidCGImage(width: 400, height: 100, r: 0.2, g: 0.2, b: 0.2)
        let wideImg = NSImage(cgImage: wideCG, size: NSSize(width: 400, height: 100))
        let thumbPNG = coordinator.makeSmallBadgeThumbnailPNG(from: wideImg)
        XCTAssertNotNil(thumbPNG)
        let thumbRep = thumbPNG.flatMap { NSBitmapImageRep(data: $0) }
        XCTAssertEqual(thumbRep?.pixelsWide, 48)
        XCTAssertEqual(thumbRep?.pixelsHigh, 48)

        // Preview image > 256 KiB is capped to nil
        let oversized = EphemeralMessageSourceBadge(botID: "bot-qcv2-1", appName: "Mail", previewImageData: Data(repeating: 0xAA, count: 300 * 1024))
        XCTAssertNil(oversized.previewImageData)

        // R1-P2-8: ThreadStore 64-entry FIFO eviction & removeBotState cleanup
        let store = workspace.threadStore
        for i in 0..<70 {
            let b = EphemeralMessageSourceBadge(botID: "bot-evict", appName: "App\(i)", snippet: "S\(i)")
            store.setSourceBadge(b, forClientMsgID: "cid-\(i)")
            store.associateSourceBadge(clientMsgID: "cid-\(i)", serverMessageID: "srv-\(i)")
        }
        XCTAssertLessThanOrEqual(store.retainedSourceBadgeCountForTesting, ThreadStore.maxRetainedSourceBadges)
        store.removeBotState(botID: "bot-evict")
        XCTAssertEqual(store.retainedSourceBadgeCountForTesting, 0)

        // UI-P1-2: User bubble with empty content + sourceBadge renders localized non-empty caption
        let now = Date()
        let emptyContentMsg = MessageDTO(id: "srv-empty-cap", botID: "bot-qcv2-1", userID: "u-qcv2-1", seq: 1, role: .user, content: "", status: .completed, createdAt: now, updatedAt: now)
        let badge = EphemeralMessageSourceBadge(botID: "bot-qcv2-1", bundleID: "com.apple.mail", appName: "Mail", snippet: "Summary")
        let row = MessageRowView(rowKey: "srv-empty-cap", session: session, threadStore: store, callbacks: MessageRowCallbacks())
        _ = row.configure(keyedMessage: KeyedMessage(id: "srv-empty-cap", message: emptyContentMsg, displayContent: ""), botColor: .graphite, showGroupRetry: false, isHighlighted: false, containerWidth: 360, sourceBadge: badge)
        let renderedText = row.userBubbleTextViewForTesting?.string ?? ""
        XCTAssertFalse(renderedText.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty, "Empty user message with sourceBadge must render localized caption instead of blank bubble")

        // UI-P2-4: Long user bubble in 360pt width with sourceBadge hovered -> HoverActionBar must NOT intersect sourceBadge!
        let longMsg = MessageDTO(
            id: "srv-narrow-hover",
            botID: "bot-qcv2-1",
            userID: "u-qcv2-1",
            seq: 2,
            role: .user,
            content: "Please review this very long release checklist item and explain every rollout invariant carefully.",
            status: .completed,
            createdAt: now,
            updatedAt: now
        )
        let narrowRow = MessageRowView(rowKey: "srv-narrow-hover", session: session, threadStore: store, callbacks: MessageRowCallbacks())
        narrowRow.frame = NSRect(x: 0, y: 0, width: 360, height: 140)
        _ = narrowRow.configure(keyedMessage: KeyedMessage(id: "srv-narrow-hover", message: longMsg, displayContent: longMsg.content), botColor: .graphite, showGroupRetry: false, isHighlighted: false, containerWidth: 360, sourceBadge: badge)
        narrowRow.setHoverActive(true)
        XCTAssertTrue(narrowRow.isHoverBarVisibleForTesting)
        XCTAssertFalse(narrowRow.hoverActionBarFrameForTesting.intersects(narrowRow.userSourceBadgeFrameForTesting), "HoverActionBar must never overlap 24×24 source badge in 360pt narrow mini chat")
    }

    // MARK: - 18. R3 Stratified AX Climb Prevents Large Webpage/ScrollArea False Positives While Preserving Fail-Closed Security (R2-P1-1)

    func test18_R3StratifiedAXClimbDoesNotFalsePositiveLargeScrollWebAreaAndStillFailsClosedOnUnsafeTarget() {
        let windowBounds = CGRect(x: 100, y: 100, width: 1200, height: 850)

        // 1. Realistic webpage / scroll list: AXStaticText -> clean 4-child AXRow -> huge 400-child AXWebArea & AXScrollArea
        let leafText = QuickChatAXNodeSnapshot(
            role: "AXStaticText",
            cgFrame: CGRect(x: 180, y: 240, width: 180, height: 18),
            value: "Async auto-upgrade release notes"
        )
        let cleanRow = QuickChatAXNodeSnapshot(
            role: "AXRow",
            cgFrame: CGRect(x: 160, y: 228, width: 420, height: 48),
            descendantSnippets: ["Release 3.7.3", "Async auto-upgrade", "Live progress", "Auto rollback"]
        )
        let hugeWebArea = QuickChatAXNodeSnapshot(
            role: "AXWebArea",
            cgFrame: CGRect(x: 100, y: 100, width: 1180, height: 830),
            securityScanFailedOrTimedOut: true
        )
        let hugeScrollArea = QuickChatAXNodeSnapshot(
            role: "AXScrollArea",
            cgFrame: CGRect(x: 100, y: 100, width: 1200, height: 850),
            securityScanFailedOrTimedOut: true
        )

        let rowOutcome = QuickChatAXSelectionPolicy.selectSemanticNode(
            chain: [leafText, cleanRow, hugeWebArea, hugeScrollArea],
            windowBounds: windowBounds
        )
        guard case let .selected(selectedFrame, selectedSnippet, _, selectedRole) = rowOutcome else {
            XCTFail("Expected clean AXRow to be selected without false-positive .protectedSecureField, got \(rowOutcome)")
            return
        }
        XCTAssertEqual(selectedRole, "AXRow")
        XCTAssertEqual(selectedFrame, cleanRow.cgFrame)
        XCTAssertTrue(selectedSnippet.contains("Release 3.7.3"))

        // 2. Even when an upper container is < 92% of window and fails/times out or has a secure sibling branch,
        //    we must safely fall back to the already-verified clean lower AXRow instead of false-positiving.
        let cleanRowNoText = QuickChatAXNodeSnapshot(
            role: "AXRow",
            cgFrame: CGRect(x: 160, y: 228, width: 420, height: 48)
        )
        let subPageWebArea = QuickChatAXNodeSnapshot(
            role: "AXWebArea",
            cgFrame: CGRect(x: 140, y: 140, width: 700, height: 500),
            containsSecureDescendant: true
        )
        let fallbackToCleanRow = QuickChatAXSelectionPolicy.selectSemanticNode(
            chain: [
                QuickChatAXNodeSnapshot(role: "AXStaticText", cgFrame: CGRect(x: 180, y: 240, width: 120, height: 18)),
                cleanRowNoText,
                subPageWebArea,
            ],
            windowBounds: windowBounds
        )
        guard case let .selected(fbFrame, _, _, fbRole) = fallbackToCleanRow else {
            XCTFail("Expected safe fallback to lower clean AXRow, got \(fallbackToCleanRow)")
            return
        }
        XCTAssertEqual(fbRole, "AXRow")
        XCTAssertEqual(fbFrame, cleanRowNoText.cgFrame)

        // 3. Direct candidate with secure descendant when no lower clean candidate exists MUST fail closed!
        let unsafeSoleContainer = QuickChatAXSelectionPolicy.selectSemanticNode(
            chain: [
                QuickChatAXNodeSnapshot(role: "AXStaticText", cgFrame: CGRect(x: 200, y: 200, width: 28, height: 14), value: "Password"),
                QuickChatAXNodeSnapshot(role: "AXGroup", cgFrame: CGRect(x: 180, y: 180, width: 360, height: 120), containsSecureDescendant: true),
            ],
            windowBounds: windowBounds
        )
        XCTAssertEqual(unsafeSoleContainer, .protectedSecureField)

        // 4. Sole container whose security scan timed out MUST fail closed!
        let timedOutSoleContainer = QuickChatAXSelectionPolicy.selectSemanticNode(
            chain: [
                QuickChatAXNodeSnapshot(role: "AXGroup", cgFrame: CGRect(x: 180, y: 180, width: 360, height: 120), securityScanFailedOrTimedOut: true),
            ],
            windowBounds: windowBounds
        )
        XCTAssertEqual(timedOutSoleContainer, .protectedSecureField)

        // 5. Leaf inside a direct AXSecureTextField ancestor MUST fail closed!
        let insideSecureField = QuickChatAXSelectionPolicy.selectSemanticNode(
            chain: [
                QuickChatAXNodeSnapshot(role: "AXStaticText", cgFrame: CGRect(x: 200, y: 200, width: 80, height: 20), value: "••••"),
                QuickChatAXNodeSnapshot(role: "AXTextField", subrole: "AXSecureTextField", cgFrame: CGRect(x: 190, y: 195, width: 220, height: 30)),
            ],
            windowBounds: windowBounds
        )
        XCTAssertEqual(insideSecureField, .protectedSecureField)

        // 6. Lightweight candidate preference ordering excludes AXScrollArea and >= 92% AXWebArea completely.
        let ordered = QuickChatAXSelectionPolicy.candidateIndicesInPreferenceOrder(
            lightweightNodes: [
                ("AXStaticText", nil, leafText.cgFrame),
                ("AXRow", nil, cleanRow.cgFrame),
                ("AXWebArea", nil, hugeWebArea.cgFrame),
                ("AXScrollArea", nil, hugeScrollArea.cgFrame),
            ],
            windowBounds: windowBounds
        )
        XCTAssertEqual(ordered, [1, 0], "Two-phase live candidate list must only include AXRow and leaf, never >=92% AXWebArea or AXScrollArea")

        // 7. R4 (R3-P1-1): Split-pane < 92% large container regression:
        //    16pt AXStaticText (tiny leaf) -> clean 4-child AXRow (>= 48×28) -> 58%-area 300-child AXTable.
        //    Phase 2 MUST scan bottom-up (AXRow before AXTable), early-stop at AXRow once clean with text,
        //    and NEVER scan the outer 58%-area 300-child AXTable.
        let tinyLeafFrame = CGRect(x: 180, y: 242, width: 140, height: 16)
        let splitPaneRowFrame = CGRect(x: 160, y: 228, width: 420, height: 48)
        let splitPaneTableFrame = CGRect(x: 120, y: 120, width: 760, height: 780) // ~58.1% of 1200×850 window (< 92%)

        let splitPaneOrdered = QuickChatAXSelectionPolicy.candidateIndicesInPreferenceOrder(
            lightweightNodes: [
                ("AXStaticText", nil, tinyLeafFrame),
                ("AXRow", nil, splitPaneRowFrame),
                ("AXTable", nil, splitPaneTableFrame),
            ],
            windowBounds: windowBounds
        )
        XCTAssertEqual(splitPaneOrdered, [1, 2], "Bottom-up semantic priority must place inner AXRow (1) before outer 58% AXTable (2)")

        var scannedIndicesEarlyStop: [Int] = []
        let earlyStopChain = QuickChatAXSelectionPolicy.resolvePhase2VerifiedChain(
            lightweightNodes: [
                ("AXStaticText", nil, tinyLeafFrame, false),
                ("AXRow", nil, splitPaneRowFrame, false),
                ("AXTable", nil, splitPaneTableFrame, false),
            ],
            windowBounds: windowBounds
        ) { idx in
            scannedIndicesEarlyStop.append(idx)
            switch idx {
            case 0:
                return QuickChatAXNodeSnapshot(role: "AXStaticText", cgFrame: tinyLeafFrame, value: "PR #314 QuickChat V2")
            case 1:
                return QuickChatAXNodeSnapshot(
                    role: "AXRow",
                    cgFrame: splitPaneRowFrame,
                    descendantSnippets: ["PR #314 QuickChat V2", "4 checks passed", "Approved", "Updated 2m ago"]
                )
            default:
                XCTFail("Outer 58% 300-child AXTable (idx \(idx)) must NEVER be scanned after inner clean AXRow has text")
                return QuickChatAXNodeSnapshot(role: "AXTable", cgFrame: splitPaneTableFrame, securityScanFailedOrTimedOut: true)
            }
        }
        XCTAssertEqual(scannedIndicesEarlyStop, [0, 1], "Phase 2 must early-stop after verifying inner clean AXRow with text")
        let earlyStopOutcome = QuickChatAXSelectionPolicy.selectSemanticNode(chain: earlyStopChain, windowBounds: windowBounds)
        guard case let .selected(esFrame, esSnippet, _, esRole) = earlyStopOutcome else {
            XCTFail("Expected clean AXRow to be selected from Phase 2 early-stop chain, got \(earlyStopOutcome)")
            return
        }
        XCTAssertEqual(esRole, "AXRow")
        XCTAssertEqual(esFrame, splitPaneRowFrame)
        XCTAssertTrue(esSnippet.contains("PR #314"))

        // 8. R4 (R3-P1-1): When inner clean AXRow has no text and climbing to outer 58% AXTable hits
        //    scan timeout/node limit, Phase 2 must safely fall back to verified inner AXRow (no false positive).
        var scannedIndicesFallback: [Int] = []
        let fallbackChain = QuickChatAXSelectionPolicy.resolvePhase2VerifiedChain(
            lightweightNodes: [
                ("AXStaticText", nil, tinyLeafFrame, false),
                ("AXRow", nil, splitPaneRowFrame, false),
                ("AXTable", nil, splitPaneTableFrame, false),
            ],
            windowBounds: windowBounds
        ) { idx in
            scannedIndicesFallback.append(idx)
            switch idx {
            case 0:
                return QuickChatAXNodeSnapshot(role: "AXStaticText", cgFrame: tinyLeafFrame)
            case 1:
                return QuickChatAXNodeSnapshot(role: "AXRow", cgFrame: splitPaneRowFrame)
            default:
                return QuickChatAXNodeSnapshot(role: "AXTable", cgFrame: splitPaneTableFrame, securityScanFailedOrTimedOut: true)
            }
        }
        XCTAssertEqual(scannedIndicesFallback, [0, 1, 2])
        let fallbackChainOutcome = QuickChatAXSelectionPolicy.selectSemanticNode(chain: fallbackChain, windowBounds: windowBounds)
        guard case let .selected(fbcFrame, _, _, fbcRole) = fallbackChainOutcome else {
            XCTFail("Expected safe fallback to inner clean AXRow when outer 58% AXTable times out, got \(fallbackChainOutcome)")
            return
        }
        XCTAssertEqual(fbcRole, "AXRow")
        XCTAssertEqual(fbcFrame, splitPaneRowFrame)

        // 9. R4 (R3-P1-1): Strict fail-closed preserved — if inner sole container has a secure descendant
        //    (with tiny unselectable 16pt leaf), Phase 2 must stop immediately and NEVER climb past it to outer AXTable.
        var scannedIndicesFailClosed: [Int] = []
        let failClosedChain = QuickChatAXSelectionPolicy.resolvePhase2VerifiedChain(
            lightweightNodes: [
                ("AXStaticText", nil, tinyLeafFrame, false),
                ("AXGroup", nil, splitPaneRowFrame, false),
                ("AXTable", nil, splitPaneTableFrame, false),
            ],
            windowBounds: windowBounds
        ) { idx in
            scannedIndicesFailClosed.append(idx)
            switch idx {
            case 0:
                return QuickChatAXNodeSnapshot(role: "AXStaticText", cgFrame: tinyLeafFrame, value: "Password")
            case 1:
                return QuickChatAXNodeSnapshot(role: "AXGroup", cgFrame: splitPaneRowFrame, containsSecureDescendant: true)
            default:
                XCTFail("Must never climb past unsafe inner AXGroup (idx 1) to outer AXTable (idx \(idx))")
                return QuickChatAXNodeSnapshot(role: "AXTable", cgFrame: splitPaneTableFrame)
            }
        }
        XCTAssertEqual(scannedIndicesFailClosed, [0, 1])
        XCTAssertEqual(
            QuickChatAXSelectionPolicy.selectSemanticNode(chain: failClosedChain, windowBounds: windowBounds),
            .protectedSecureField
        )
    }

    // MARK: - 19. R3 Dedicated Async Click Isolation, Epoch Cancel Guard, Cache TOCTOU & Stage 3 Quote/Attachment Merge (R2-P1-2 + P2)

    @MainActor
    func test19_R3AsyncClickIsolatedFromHoverCoalescingEpochGuardTOCTOUAndStage3QuoteMerge() async throws {
        final class DynamicWindowProvider: QuickChatWindowListProviding, @unchecked Sendable {
            let lock = NSLock()
            var windows: [QuickChatWindowCandidate]
            init(windows: [QuickChatWindowCandidate]) { self.windows = windows }
            func onScreenWindows() -> [QuickChatWindowCandidate] {
                lock.withLock { windows }
            }
            func setWindows(_ next: [QuickChatWindowCandidate]) {
                lock.withLock { windows = next }
            }
        }

        let livePrimaryH = QuickChatCoordinateSpace.primaryScreenHeight()
        let clickAppKitPoint = CGPoint(x: 420, y: 520)
        let clickCGPoint = QuickChatCoordinateSpace.appKitToCG(point: clickAppKitPoint, primaryHeight: livePrimaryH)

        let normalWin = QuickChatWindowCandidate(
            windowID: 810,
            ownerPID: 8100,
            bundleID: "com.apple.Notes",
            appName: "Notes",
            windowTitle: "Sprint Plan",
            cgBounds: CGRect(x: 100, y: max(0, clickCGPoint.y - 250), width: 900, height: 650)
        )
        let dynamicWindows = DynamicWindowProvider(windows: [normalWin])

        // 1. Simulate in-flight hover probe + concurrent mouseUp click + rapid mouseMoved storm (R2-P1-2)
        let hoverStarted = DispatchSemaphore(value: 0)
        let releaseHover = DispatchSemaphore(value: 0)
        let blockFirstHover = OSAllocatedUnfairLock(initialState: true)

        let axReader = CountingAXReader { _, pt in
            let isHoverBlock = abs(pt.x - clickCGPoint.x) > 5 && blockFirstHover.withLock { flag -> Bool in
                if flag {
                    flag = false
                    return true
                }
                return false
            }
            if isHoverBlock {
                hoverStarted.signal()
                _ = releaseHover.wait(timeout: .now() + 2.0)
            }
            return [
                QuickChatAXNodeSnapshot(
                    role: "AXRow",
                    cgFrame: CGRect(x: pt.x - 40, y: pt.y - 20, width: 220, height: 48),
                    value: abs(pt.x - clickCGPoint.x) <= 5 ? "ClickedRow" : "HoverRow"
                )
            ]
        }

        let engine = QuickChatElementProbeEngine(
            windowListProvider: dynamicWindows,
            axReader: axReader,
            isAXTrusted: { true },
            ownPID: 99999,
            throttleInterval: 0,
            minPointerDelta: 0
        )

        let (_, session, _, _, _, suite) = try await makeFixture()
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        let picker = QuickChatPickerOverlayController(
            probeEngine: engine,
            l10n: session.languageCoordinator,
            installSystemMonitors: false,
            asyncProbeOnMouseUp: true,
            screenFramesProvider: { [CGRect(x: 0, y: 0, width: 1440, height: 900)] }
        )
        defer { picker.hideImmediately() }

        var clickedResults: [QuickChatProbeResult] = []
        picker.onAction = { action in
            if case let .clickedElement(res, _) = action {
                clickedResults.append(res)
            }
        }

        // Start picking at (240, 520) -> first hover probe blocks in-flight
        picker.beginPicking(bot: nil, axGranted: true, screenRecordingGranted: true, initialPointerLocation: CGPoint(x: 240, y: 520))
        let hoverEntered = await waitUntil(timeoutSeconds: 2.0) {
            hoverStarted.wait(timeout: .now()) == .success
        }
        XCTAssertTrue(hoverEntered, "Initial hover probe should be in flight")

        // Click at (420, 520) while hover is in-flight, THEN immediately flood mouseMoved events!
        picker.handleMouseDown(at: CGPoint(x: 420, y: 520))
        picker.handleMouseUp(at: CGPoint(x: 420, y: 520))
        for dx in 1...5 {
            picker.handlePointerMoved(to: CGPoint(x: 260 + CGFloat(dx * 12), y: 520), forceProbe: true)
        }
        releaseHover.signal()

        let clickDelivered = await waitUntil(timeoutSeconds: 2.0) {
            clickedResults.contains(where: { $0.snippet == "ClickedRow" })
        }
        XCTAssertTrue(clickDelivered, "Async single-click must NEVER be overwritten or dropped by concurrent mouseMoved hover requests")

        // 2. Stale click callback cancelled by beginPicking / hideImmediately (`clickGeneration` guard)
        let staleClickStarted = DispatchSemaphore(value: 0)
        let releaseStaleClick = DispatchSemaphore(value: 0)
        let blockStaleClick = OSAllocatedUnfairLock(initialState: false)
        let staleAXReader = CountingAXReader { _, pt in
            if blockStaleClick.withLock({ $0 }) {
                staleClickStarted.signal()
                _ = releaseStaleClick.wait(timeout: .now() + 2.0)
            }
            return [QuickChatAXNodeSnapshot(role: "AXRow", cgFrame: CGRect(x: pt.x - 40, y: pt.y - 20, width: 200, height: 48), value: "StaleClick")]
        }
        let staleEngine = QuickChatElementProbeEngine(
            windowListProvider: dynamicWindows,
            axReader: staleAXReader,
            isAXTrusted: { true },
            ownPID: 99999,
            throttleInterval: 0,
            minPointerDelta: 0
        )
        let stalePicker = QuickChatPickerOverlayController(
            probeEngine: staleEngine,
            l10n: session.languageCoordinator,
            installSystemMonitors: false,
            asyncProbeOnMouseUp: true,
            screenFramesProvider: { [CGRect(x: 0, y: 0, width: 1440, height: 900)] }
        )
        defer { stalePicker.hideImmediately() }

        var staleDeliveredCount = 0
        stalePicker.onAction = { action in
            if case .clickedElement = action {
                staleDeliveredCount += 1
            }
        }
        stalePicker.beginPicking(bot: nil, axGranted: true, screenRecordingGranted: true, initialPointerLocation: CGPoint(x: 200, y: 500))
        blockStaleClick.withLock { $0 = true }
        stalePicker.handleMouseDown(at: CGPoint(x: 420, y: 520))
        stalePicker.handleMouseUp(at: CGPoint(x: 420, y: 520))
        let staleStarted = await waitUntil(timeoutSeconds: 2.0) {
            staleClickStarted.wait(timeout: .now()) == .success
        }
        XCTAssertTrue(staleStarted)

        // Cancel & reopen Stage 1 before old click finishes!
        blockStaleClick.withLock { $0 = false }
        stalePicker.hideImmediately()
        stalePicker.beginPicking(bot: nil, axGranted: true, screenRecordingGranted: true, initialPointerLocation: CGPoint(x: 220, y: 500))
        releaseStaleClick.signal()
        try await Task.sleep(nanoseconds: 80_000_000)
        XCTAssertEqual(staleDeliveredCount, 0, "Stale async click from prior Stage 1 session must be discarded by clickGeneration")

        // 3. Cache-hit TOCTOU guard: SecurityAgent pops up right under cursor before mouseUp!
        let cachedSafe = QuickChatProbeResult(
            cancelEpoch: engine.currentCancelEpoch,
            generation: engine.currentGeneration + 10,
            kind: .element,
            appKitFrame: CGRect(x: 360, y: 480, width: 220, height: 80),
            cgFrame: CGRect(x: 360, y: 340, width: 220, height: 80),
            displayID: CGMainDisplayID(),
            windowID: normalWin.windowID,
            ownerPID: normalWin.ownerPID,
            bundleID: normalWin.bundleID,
            appName: normalWin.appName,
            windowTitle: normalWin.windowTitle,
            snippet: "CachedSafeRow",
            extractedText: "CachedSafeRow",
            isProtected: false,
            axDegraded: false,
            privateBrowsingRedacted: false
        )
        clickedResults.removeAll()
        picker.applyProbeResult(cachedSafe)

        let securityPopup = QuickChatWindowCandidate(
            windowID: 811,
            ownerPID: 8101,
            bundleID: "com.apple.SecurityAgent",
            appName: "SecurityAgent",
            windowTitle: "Touch ID",
            cgBounds: CGRect(x: 300, y: max(0, clickCGPoint.y - 100), width: 420, height: 220),
            layer: 1000
        )
        dynamicWindows.setWindows([securityPopup, normalWin])
        picker.handleMouseDown(at: CGPoint(x: 420, y: 520))
        picker.handleMouseUp(at: CGPoint(x: 420, y: 520))

        XCTAssertEqual(clickedResults.count, 1)
        XCTAssertEqual(clickedResults.first?.isProtected, true, "TOCTOU check on lastProbeResult cache hit must immediately fail closed when SecurityAgent appears")
        XCTAssertEqual(clickedResults.first?.windowID, 811)

        // 4. P2 checks: Stage 3 Bot capsule accessibility role & Stage 3 quote + attachment merge with repick context
        let now = Date()
        let sendRespBody = try FairyJSON.encoder.encode(
            APIResponse(
                data: SendMessageResponse(
                    userMessage: MessageDTO(id: "srv-r3-merge", botID: "bot-qcv2-1", userID: "u-qcv2-1", seq: 1, clientMsgID: "cid-r3", role: .user, content: "Follow up", status: .completed, createdAt: now, updatedAt: now),
                    assistantMessage: nil,
                    runID: ""
                ),
                error: nil
            )
        )
        let (coord, _, workspace, _, transport, suite2) = try await makeFixture(
            nowProvider: { 300.0 },
            transportHandler: { req in
                if req.url.path == "/v1/bots/bot-qcv2-1/messages", req.method == "POST" {
                    return HTTPResponse(statusCode: 200, body: sendRespBody)
                }
                return HTTPResponse(statusCode: 200, body: Data("{\"data\":{}}".utf8))
            }
        )
        defer {
            coord.dismissImmediately()
            UserDefaults(suiteName: suite2)?.removePersistentDomain(forName: suite2)
        }

        let mini = coord.floatingPanelController.miniChatController
        mini.loadViewIfNeeded()
        mini.setActiveBot(id: "bot-qcv2-1")
        XCTAssertEqual(mini.botCapsuleViewForTesting.accessibilityRole(), .popUpButton)
        XCTAssertFalse((mini.botCapsuleViewForTesting.accessibilityLabel() ?? "").isEmpty)
        XCTAssertFalse((mini.botCapsuleViewForTesting.toolTip ?? "").isEmpty)

        // Morph to Stage 3, attach a quote + uploaded attachment + repick context, and verify all 3 survive in POST body!
        coord.enterStage2Capsule(selection: nil, initialText: "Seed")
        await coord.submitStage2Draft("Seed", animated: false)
        XCTAssertEqual(coord.stage, .miniChatExpanded)

        let thread = workspace.threadStore.state(for: "bot-qcv2-1")
        thread.quotedMessage = MessageDTO(id: "msg-quote-42", botID: "bot-qcv2-1", userID: "u-qcv2-1", seq: 1, role: .assistant, content: "Original answer", status: .completed, createdAt: now, updatedAt: now)
        thread.pendingAttachments = [
            PendingAttachmentItem(
                filename: "spec.pdf",
                mimeType: "application/pdf",
                isImage: false,
                uploadedDTO: AttachmentDTO(
                    id: "att-99",
                    botID: "bot-qcv2-1",
                    kind: .document,
                    filename: "spec.pdf",
                    mimeType: "application/pdf",
                    sizeBytes: 1024,
                    contentURL: "/v1/attachments/att-99/content"
                ),
                isUploading: false
            )
        ]

        coord.startStage1Picking(returningToMiniChat: true, initialPointerLocation: CGPoint(x: 300, y: 300))
        coord.handlePickerAction(
            .clickedElement(
                QuickChatProbeResult(
                    generation: 1,
                    kind: .element,
                    appKitFrame: CGRect(x: 200, y: 400, width: 300, height: 120),
                    cgFrame: CGRect(x: 200, y: 380, width: 300, height: 120),
                    displayID: CGMainDisplayID(),
                    windowID: normalWin.windowID,
                    ownerPID: normalWin.ownerPID,
                    bundleID: normalWin.bundleID,
                    appName: "Notes",
                    windowTitle: "Sprint Plan",
                    snippet: "Sprint Plan",
                    extractedText: "Sprint Plan",
                    isProtected: false,
                    axDegraded: false,
                    privateBrowsingRedacted: false
                ),
                pointerAppKitPoint: CGPoint(x: 300, y: 450)
            )
        )
        XCTAssertEqual(coord.stage, .miniChatExpanded)

        await coord.submitStage3FollowUp("Follow up with quote, file, and context")
        let lastPost = transport.requests.last(where: { $0.url.path == "/v1/bots/bot-qcv2-1/messages" && $0.method == "POST" })
        let bodyStr = lastPost?.body.flatMap { String(data: $0, encoding: .utf8) } ?? ""
        XCTAssertTrue(bodyStr.contains("\"reply_to_message_id\":\"msg-quote-42\""), "Stage 3 repick send must preserve reply_to_message_id")
        XCTAssertTrue(bodyStr.contains("\"attachment_ids\":[\"att-99\"]"), "Stage 3 repick send must preserve attachment_ids")
        XCTAssertTrue(bodyStr.contains("\"ephemeral_context\""), "Stage 3 repick send must preserve ephemeral_context")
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
