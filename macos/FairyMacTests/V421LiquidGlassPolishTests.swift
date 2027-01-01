import AppKit
import FairyCore
@testable import Fairy
import Foundation
import UniformTypeIdentifiers
import XCTest

private actor V421MockTransport: HTTPTransport {
    private let handler: @Sendable (HTTPRequest) async throws -> HTTPResponse

    init(handler: @escaping @Sendable (HTTPRequest) async throws -> HTTPResponse) {
        self.handler = handler
    }

    func send(_ request: HTTPRequest) async throws -> HTTPResponse {
        try await handler(request)
    }

    func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
        HTTPResponse(statusCode: 200, body: Data())
    }

    func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
        HTTPStreamResponse(
            statusCode: 200,
            headers: ["Content-Type": "text/event-stream"],
            chunks: AsyncThrowingStream { $0.finish() }
        )
    }
}

final class V421LiquidGlassPolishTests: XCTestCase {
    @MainActor
    private func makeSession(
        language: FairyLanguagePreference = .en,
        transportHandler: (@Sendable (HTTPRequest) async throws -> HTTPResponse)? = nil
    ) -> (session: AppSessionController, defaults: UserDefaults, suite: String) {
        let suite = "com.eloxt.fairy.tests.v421.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        let l10n = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        l10n.setPreference(language)

        let transport: any HTTPTransport
        if let transportHandler {
            transport = V421MockTransport(handler: transportHandler)
        } else {
            transport = V421MockTransport { _ in
                HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
            }
        }

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: l10n,
            transport: transport,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        return (session, defaults, suite)
    }

    @MainActor
    private func settleAsyncUI(_ milliseconds: UInt64 = 250) async {
        try? await Task.sleep(nanoseconds: milliseconds * 1_000_000)
        await Task.yield()
    }

    @MainActor
    private func pumpRunLoop(_ seconds: TimeInterval = 0.08) {
        RunLoop.main.run(until: Date().addingTimeInterval(seconds))
    }

    private func srgbComponents(of color: NSColor, dark: Bool) -> (r: CGFloat, g: CGFloat, b: CGFloat, a: CGFloat) {
        let appearance = NSAppearance(named: dark ? .darkAqua : .aqua)!
        var result: (CGFloat, CGFloat, CGFloat, CGFloat) = (0, 0, 0, 0)
        appearance.performAsCurrentDrawingAppearance {
            if let c = color.usingColorSpace(.sRGB) {
                result = (c.redComponent, c.greenComponent, c.blueComponent, c.alphaComponent)
            }
        }
        return result
    }

    // MARK: - 1. Pure Neutral Gray Calibration (R == G == B) & Exact V4.2.1 Hexes

    func test01_PureNeutralGrayTokensZeroBlueTintLightAndDark() {
        let markdownTheme = FairyMacMarkdownTheme.default
        let allSurfaceTokens: [(String, NSColor)] = FairyTheme.allPureNeutralGrayTokensForTesting + [
            ("md.codeBlockBackground", markdownTheme.colors.codeBlockBackground),
            ("md.codeBlockBarBackground", markdownTheme.colors.codeBlockBarBackground),
            ("md.tableHeaderBackground", markdownTheme.table.headerBackgroundColor),
            ("md.tableCellBackground", markdownTheme.table.cellBackgroundColor),
        ]

        for (name, color) in allSurfaceTokens {
            for dark in [false, true] {
                let c = srgbComponents(of: color, dark: dark)
                let modeLabel = dark ? "Dark" : "Light"
                XCTAssertLessThan(
                    abs(c.r - c.g),
                    0.002,
                    "\(name) (\(modeLabel)) must have pure neutral R==G, got R=\(c.r) G=\(c.g) B=\(c.b)"
                )
                XCTAssertLessThan(
                    abs(c.g - c.b),
                    0.002,
                    "\(name) (\(modeLabel)) must have pure neutral G==B (zero blue tint), got R=\(c.r) G=\(c.g) B=\(c.b)"
                )
            }
        }

        // Exact Light mode surface & bubble hexes.
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.surfaceSidebarFallbackNS, dark: false), "#F2F2F2")
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.surfaceCanvasNS, dark: false), "#FCFCFC")
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.assistantBubbleNS, dark: false), "#F0F0F0")
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.surfaceInspectorNS, dark: false), "#F3F3F3")
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.surfaceSettingsNS, dark: false), "#F3F3F3")
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.surfaceSettingsCardNS, dark: false), "#FFFFFF")
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.codeBlockBgNS, dark: false), "#F5F5F5")
        XCTAssertEqual(FairyTheme.hexString(of: FairyMacMarkdownTheme.codeBlockBarBackgroundNS, dark: false), "#EAEAEA")
        XCTAssertEqual(FairyTheme.hexString(of: FairyMacMarkdownTheme.tableHeaderBackgroundNS, dark: false), "#EFEFEF")
        XCTAssertEqual(FairyTheme.hexString(of: FairyMacMarkdownTheme.tableCellBackgroundNS, dark: false), "#FAFAFA")

        // Exact Dark mode surface & bubble hexes.
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.surfaceSidebarFallbackNS, dark: true), "#161616")
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.surfaceCanvasNS, dark: true), "#141414")
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.assistantBubbleNS, dark: true), "#202020")
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.surfaceInspectorNS, dark: true), "#1C1C1C")
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.surfaceSettingsNS, dark: true), "#1A1A1A")
        XCTAssertEqual(FairyTheme.hexString(of: FairyTheme.surfaceSettingsCardNS, dark: true), "#242424")
    }

    // MARK: - 2. All 4 Window Controllers Mount .unified NSToolbar & Align Traffic Lights

    @MainActor
    func test02_AllFourWindowControllersMountUnifiedToolbarAndAlignTrafficLights() throws {
        let (session, defaults, suite) = makeSession(language: .en)
        defer { defaults.removePersistentDomain(forName: suite) }

        let now = Date()
        let bot = BotDTO(id: "b-toolbar", userID: "u-1", name: "Fairy", isPinned: true, isDefault: true, createdAt: now, updatedAt: now)
        let workspace = WorkspaceStore(session: session, defaults: defaults)
        workspace.seedForPreviewOrTest(bots: [bot], selectedBotID: bot.id)

        // 1. MainWindowController
        let mainWC = MainWindowController(session: session, workspaceStore: workspace, defaults: defaults)
        let mainWin = try XCTUnwrap(mainWC.window)
        defer { mainWC.tearDownWorkspace() }
        XCTAssertNotNil(mainWin.toolbar, "MainWindowController must mount .unified NSToolbar")
        XCTAssertEqual(mainWin.toolbarStyle, .unified)
        XCTAssertEqual(mainWin.titlebarSeparatorStyle, .none)
        XCTAssertEqual(mainWC.splitViewController.sidebarItemBehaviorForTesting, .sidebar)
        XCTAssertEqual(mainWC.splitViewController.inspectorItemBehaviorForTesting, .inspector)

        mainWin.setFrame(NSRect(x: 100, y: 120, width: 1180, height: 760), display: true)
        mainWin.orderBack(nil)
        mainWin.contentView?.layoutSubtreeIfNeeded()
        pumpRunLoop(0.08)

        // Traffic light vertical center aligns with FloatingBotCapsuleView (<= 1.5pt).
        if let closeBtn = mainWin.standardWindowButton(.closeButton) {
            let btnInWin = closeBtn.convert(closeBtn.bounds, to: nil)
            let trafficMidYFromTop = mainWin.frame.height - btnInWin.midY
            let pillFrame = mainWC.splitViewController.chatPaneController.botCapsuleViewForTesting.frame
            let pillMidYFromTop = pillFrame.midY
            XCTAssertLessThanOrEqual(
                abs(pillMidYFromTop - trafficMidYFromTop),
                1.5,
                "FloatingBotCapsule midY (\(pillMidYFromTop)) must align with traffic lights (\(trafficMidYFromTop)) within 1.5pt"
            )
        }

        // Narrow rail hides sidebar toolbar Search/New buttons; expanding restores them.
        XCTAssertTrue(mainWin.toolbar?.items.contains(where: { $0.itemIdentifier == MainWindowController.searchToolbarItemIdentifier }) ?? false)
        XCTAssertTrue(mainWin.toolbar?.items.contains(where: { $0.itemIdentifier == MainWindowController.newAssistantToolbarItemIdentifier }) ?? false)
        mainWC.splitViewController.toggleSidebar()
        pumpRunLoop(0.06)
        XCTAssertFalse(mainWin.toolbar?.items.contains(where: { $0.itemIdentifier == MainWindowController.searchToolbarItemIdentifier }) ?? true)
        XCTAssertFalse(mainWin.toolbar?.items.contains(where: { $0.itemIdentifier == MainWindowController.newAssistantToolbarItemIdentifier }) ?? true)
        mainWC.splitViewController.toggleSidebar()
        pumpRunLoop(0.06)
        XCTAssertTrue(mainWin.toolbar?.items.contains(where: { $0.itemIdentifier == MainWindowController.searchToolbarItemIdentifier }) ?? false)
        XCTAssertTrue(mainWin.toolbar?.items.contains(where: { $0.itemIdentifier == MainWindowController.newAssistantToolbarItemIdentifier }) ?? false)

        // 2. PopoutBotWindowController
        let popoutWC = PopoutBotWindowController(
            botID: bot.id,
            session: session,
            workspaceStore: workspace,
            initialFrame: CGRect(x: 120, y: 120, width: 760, height: 680)
        )
        let popWin = try XCTUnwrap(popoutWC.window)
        defer {
            popWin.orderOut(nil)
            popWin.close()
        }
        XCTAssertNotNil(popWin.toolbar, "PopoutBotWindowController must mount .unified NSToolbar")
        XCTAssertEqual(popWin.toolbarStyle, .unified)
        XCTAssertEqual(popWin.titlebarSeparatorStyle, .none)

        // 3. AuthGateWindowController
        let authWC = AuthGateWindowController(session: session)
        let authWin = try XCTUnwrap(authWC.window)
        defer {
            authWin.orderOut(nil)
            authWin.close()
        }
        XCTAssertNotNil(authWin.toolbar, "AuthGateWindowController must mount .unified NSToolbar")
        XCTAssertEqual(authWin.toolbarStyle, .unified)
        XCTAssertEqual(authWin.titlebarSeparatorStyle, .none)

        // 4. ConnectionsModalController
        let connWC = ConnectionsModalController(session: session)
        let connWin = try XCTUnwrap(connWC.window)
        defer {
            connWin.orderOut(nil)
            connWin.close()
        }
        XCTAssertNotNil(connWin.toolbar, "ConnectionsModalController must mount .unified NSToolbar")
        XCTAssertEqual(connWin.toolbarStyle, .unified)
        XCTAssertEqual(connWin.titlebarSeparatorStyle, .none)
    }

    // MARK: - 3. Pure Inline Inspector (Zero Window Resize) & Divider Hysteresis (156/172pt)

    @MainActor
    func test03_PureInlineInspectorNeverResizesWindowAndDividerHysteresis() throws {
        // Hysteresis boundary check: [156, 172] deadband prevents oscillation.
        var model = MainSplitLayoutModel(sidebarWidth: 264, isSidebarNarrow: false)
        XCTAssertEqual(model.applyProposedSidebarWidth(158), 240)
        XCTAssertFalse(model.isSidebarNarrow)
        XCTAssertEqual(model.applyProposedSidebarWidth(155), 92)
        XCTAssertTrue(model.isSidebarNarrow)
        XCTAssertEqual(model.applyProposedSidebarWidth(170), 92, "Must stay narrow until > 172pt")
        XCTAssertTrue(model.isSidebarNarrow)
        XCTAssertEqual(model.applyProposedSidebarWidth(173), 240, "Dragging > 172pt must expand cleanly")
        XCTAssertFalse(model.isSidebarNarrow)

        // Main window 760pt pure inline squeeze.
        let (session, defaults, suite) = makeSession(language: .en)
        defer { defaults.removePersistentDomain(forName: suite) }

        let now = Date()
        let bot = BotDTO(id: "b-inline", userID: "u-1", name: "Fairy", isPinned: true, isDefault: true, createdAt: now, updatedAt: now)
        let workspace = WorkspaceStore(session: session, defaults: defaults)
        workspace.seedForPreviewOrTest(bots: [bot], selectedBotID: bot.id)

        let mainWC = MainWindowController(session: session, workspaceStore: workspace, defaults: defaults)
        let mainWin = try XCTUnwrap(mainWC.window)
        defer { mainWC.tearDownWorkspace() }

        let startFrame = NSRect(x: 90, y: 120, width: 760, height: 700)
        mainWin.setFrame(startFrame, display: true)
        mainWin.orderBack(nil)
        mainWin.contentView?.layoutSubtreeIfNeeded()
        pumpRunLoop(0.06)

        mainWC.splitViewController.toggleInspector()
        pumpRunLoop(0.08)
        XCTAssertEqual(mainWin.frame, startFrame, "Main window frame must NEVER mutate when toggling Inspector")
        XCTAssertEqual(mainWC.splitViewController.inspectorPresentationMode, .splitInline)
        XCTAssertTrue(mainWC.splitViewController.layoutModel.isSidebarNarrow)

        // Popout 540pt compact pure inline squeeze.
        let popFrame = NSRect(x: 120, y: 120, width: 540, height: 640)
        let popoutWC = PopoutBotWindowController(
            botID: bot.id,
            session: session,
            workspaceStore: workspace,
            initialFrame: popFrame
        )
        let popWin = try XCTUnwrap(popoutWC.window)
        defer {
            popWin.orderOut(nil)
            popWin.close()
        }
        popWin.orderBack(nil)
        pumpRunLoop(0.06)

        popoutWC.setInspectorOpen(true)
        pumpRunLoop(0.08)
        XCTAssertEqual(popWin.frame, popFrame, "Popout window frame must NEVER mutate when toggling Inspector")
        XCTAssertEqual(popoutWC.inspectorLayoutModel.mode, .splitInline)
        let inspectorW = popoutWC.inspectorViewController.view.frame.width
        XCTAssertGreaterThanOrEqual(inspectorW, 260)
        XCTAssertLessThanOrEqual(inspectorW, 300)
    }

    // MARK: - 4. 3D Avatar Zero-Flicker ZStack Handoff, Full-Row Hover Geometry & Single Active Driver

    @MainActor
    func test04_BotAvatarZeroFlickerHandoffFullRowHoverGeometryAndSingleActiveDriver() {
        // 1. Zero-flicker ZStack handoff state machine.
        let driver = BotAvatarMacLiveDriver(
            restPose: .lookUpRight,
            interactiveHover: true,
            mood: .idle,
            reduceMotion: false
        )
        XCTAssertFalse(driver.isMTKViewMounted)
        XCTAssertTrue(driver.isStaticImageVisible)

        // On mouse enter, MTKView mounts while static image stays visible until first GPU frame presents.
        driver.handleMouseEntered(normalizedX: 0.5, normalizedY: 0.0)
        XCTAssertTrue(driver.shouldMountMTKView)
        XCTAssertTrue(driver.isMTKViewMounted)
        XCTAssertFalse(driver.didPresentFirstFrame)
        XCTAssertTrue(driver.isStaticImageVisible, "Static image must stay visible before first Metal frame presents (0 blank flash)")

        // First Metal frame scheduled/presented -> handoff cleanly hides static underlay.
        driver.markFirstFramePresented()
        XCTAssertTrue(driver.didPresentFirstFrame)
        XCTAssertFalse(driver.isStaticImageVisible)

        // On mouse exit + settle, static image restores FIRST while MTKView is still mounted, then unmounts cleanly.
        driver.handleMouseExited()
        for _ in 0..<240 {
            _ = driver.stepFrame(
                shape: .clover,
                color: .graphite,
                mode: .light,
                dipSize: 44,
                canvasDip: 44,
                ringState: .none
            )
            if !driver.stateMachineShouldMountForTesting {
                break
            }
        }
        XCTAssertFalse(driver.stateMachineShouldMountForTesting)
        pumpRunLoop(0.05)
        XCTAssertTrue(driver.isStaticImageVisible)
        driver.completeDeferredUnmountIfPending()
        XCTAssertFalse(driver.isMTKViewMounted)

        // 2. Full-row hover geometry: NO min(halfW, hoverRadius) clamp bug!
        let avatarCenter = CGPoint(x: 32, y: 30)
        let nearRight = BotAvatarHoverGeometry.normalizedPointer(
            point: CGPoint(x: 68, y: 30),
            avatarCenter: avatarCenter,
            radiusX: 180,
            radiusY: 60
        )
        let farRight = BotAvatarHoverGeometry.normalizedPointer(
            point: CGPoint(x: 200, y: 30),
            avatarCenter: avatarCenter,
            radiusX: 180,
            radiusY: 60
        )
        XCTAssertEqual(nearRight.x, 0.2, accuracy: 0.01, "Cursor at x=68 must smoothly be 0.2, NOT clamped to 1.0")
        XCTAssertGreaterThan(farRight.x, nearRight.x + 0.6)
        XCTAssertLessThanOrEqual(farRight.x, 1.0)

        // 3. Single active driver invariant across sidebar rows.
        let coordinator = SidebarRowHoverCoordinator()
        coordinator.handlePointerEntered(botID: "bot-1", normalizedX: 0.2, normalizedY: 0.0)
        XCTAssertEqual(coordinator.activeBotID, "bot-1")
        XCTAssertTrue(coordinator.driver(for: "bot-1").shouldMountMTKView)

        coordinator.handlePointerEntered(botID: "bot-2", normalizedX: 0.4, normalizedY: 0.0)
        XCTAssertEqual(coordinator.activeBotID, "bot-2")
        XCTAssertFalse(coordinator.driver(for: "bot-1").isHoveringForTesting)
        XCTAssertTrue(coordinator.driver(for: "bot-2").isHoveringForTesting)

        coordinator.handlePointerExited(botID: "bot-2")
        XCTAssertNil(coordinator.activeBotID)
        XCTAssertFalse(coordinator.driver(for: "bot-2").isHoveringForTesting)
    }

    // MARK: - 5. Sidebar Drag & Drop Calculator, Optimistic Reorder & Automatic Failure Rollback

    @MainActor
    func test05_SidebarDragDropCalculatorOptimisticReorderAndRollback() async throws {
        // 1. Custom UTType & payload validation.
        let payload = BotDragPayload(botID: "bot-a")
        let encoded = try JSONEncoder().encode(payload)
        let decoded = try JSONDecoder().decode(BotDragPayload.self, from: encoded)
        XCTAssertEqual(decoded, payload)
        XCTAssertTrue(decoded.isValid)
        XCTAssertTrue(UTType.fairyBotDragItem.conforms(to: .data))
        XCTAssertFalse(UTType.fairyBotDragItem.conforms(to: .plainText))

        let now = Date()
        let botP1 = BotDTO(id: "p1", userID: "u", name: "Pinned 1", sortOrder: 0, pinnedOrder: 0, isPinned: true, isDefault: true, createdAt: now, updatedAt: now)
        let botA = BotDTO(id: "a", userID: "u", name: "A", sortOrder: 0, pinnedOrder: 0, isPinned: false, isDefault: false, createdAt: now, updatedAt: now)
        let botB = BotDTO(id: "b", userID: "u", name: "B", sortOrder: 1, pinnedOrder: 1, isPinned: false, isDefault: false, createdAt: now, updatedAt: now)
        let botC = BotDTO(id: "c", userID: "u", name: "C", sortOrder: 2, pinnedOrder: 2, isPinned: false, isDefault: false, createdAt: now, updatedAt: now)

        // 2. Drag row A onto bottom half (.after) of adjacent row B -> [B, A, C].
        XCTAssertEqual(SidebarBotDropCalculator.edge(forLocalY: 12, height: 60), .before)
        XCTAssertEqual(SidebarBotDropCalculator.edge(forLocalY: 42, height: 60), .after)
        let adjacentPlan = try XCTUnwrap(
            SidebarBotDropCalculator.computePlan(
                draggedBotID: "a",
                pinnedBots: [botP1],
                unpinnedBotsBySection: [nil: [botA, botB, botC]],
                target: .regularRow(botID: "b", sectionID: nil, edge: .after)
            )
        )
        XCTAssertEqual(adjacentPlan.orderedBotIDs, ["b", "a", "c"])
        XCTAssertEqual(adjacentPlan.targetIndex, 1)

        // 3. Drag row A onto bottom half (.after) of last row C -> [B, C, A].
        let endPlan = try XCTUnwrap(
            SidebarBotDropCalculator.computePlan(
                draggedBotID: "a",
                pinnedBots: [botP1],
                unpinnedBotsBySection: [nil: [botA, botB, botC]],
                target: .regularRow(botID: "c", sectionID: nil, edge: .after)
            )
        )
        XCTAssertEqual(endPlan.orderedBotIDs, ["b", "c", "a"])
        XCTAssertEqual(endPlan.targetIndex, 2)

        // 4. Drag pinned bot to empty ungrouped bottom drop zone -> unpins cleanly with clearSection == true.
        let unpinPlan = try XCTUnwrap(
            SidebarBotDropCalculator.computePlan(
                draggedBotID: "p1",
                pinnedBots: [botP1],
                unpinnedBotsBySection: [nil: []],
                target: .ungroupedEnd
            )
        )
        XCTAssertFalse(unpinPlan.isPinned)
        XCTAssertNil(unpinPlan.sectionID)
        XCTAssertEqual(unpinPlan.clearSection, true)
        XCTAssertEqual(unpinPlan.orderedBotIDs, ["p1"])

        // 5. 92pt narrow rail drop target reorders cleanly.
        let narrowPlan = try XCTUnwrap(
            SidebarBotDropCalculator.computePlan(
                draggedBotID: "a",
                pinnedBots: [botP1],
                unpinnedBotsBySection: [nil: [botA, botB, botC]],
                target: .narrowRow(botID: "c", edge: .after)
            )
        )
        XCTAssertEqual(narrowPlan.orderedBotIDs, ["b", "c", "a"])

        // 6. WorkspaceStore.reorderBot: optimistic immediate local reorder + automatic rollback on HTTP 500.
        let loginData = try FairyJSON.encoder.encode(
            APIResponse(
                data: AuthResponse(
                    accessToken: "acc-dnd",
                    accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-dnd",
                    refreshExpiresAt: now.addingTimeInterval(86400),
                    user: UserDTO(id: "u", email: "dnd@fairy.test", nickname: "DnD", role: .user, status: .active, tokenVersion: 1, createdAt: now, updatedAt: now)
                ),
                error: nil
            )
        )
        let (session, defaults, suite) = makeSession(language: .en) { req in
            if req.url.path == "/v1/auth/login" {
                return HTTPResponse(statusCode: 200, body: loginData)
            }
            if req.url.path.hasSuffix("/organize") {
                try? await Task.sleep(nanoseconds: 60_000_000)
                return HTTPResponse(statusCode: 500, body: Data(#"{"error":{"code":"internal_error","message":"boom"}}"#.utf8))
            }
            return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }
        defer { defaults.removePersistentDomain(forName: suite) }
        try await session.login(email: "dnd@fairy.test", password: "password123")

        let workspace = WorkspaceStore(session: session, defaults: defaults)
        workspace.seedForPreviewOrTest(bots: [botA, botB, botC], selectedBotID: botA.id)

        let task = Task { @MainActor in
            await workspace.reorderBot(
                "a",
                isPinned: false,
                sectionID: nil,
                clearSection: true,
                targetIndex: 1,
                orderedBotIDs: ["b", "a", "c"]
            )
        }
        // Optimistic update must be visible immediately before the 60ms server failure returns.
        try await Task.sleep(nanoseconds: 15_000_000)
        XCTAssertEqual(workspace.unpinnedBots(inSectionID: nil).map(\.id), ["b", "a", "c"])

        // After server 500, state automatically rolls back to exact original order.
        let succeeded = await task.value
        XCTAssertFalse(succeeded)
        XCTAssertEqual(workspace.unpinnedBots(inSectionID: nil).map(\.id), ["a", "b", "c"])
    }

    // MARK: - 6. Env-Gated @2x Background Visual Proof Capture (8 PNGs, Zero Focus Steal, Zero XCTSkip)

    @MainActor
    func test06_CaptureV421VisualProofScreenshotsIfRequested() async throws {
        let env = ProcessInfo.processInfo.environment
        let rawDir = env["FAIRY_CAPTURE_V421_DIR"] ?? env["TEST_RUNNER_FAIRY_CAPTURE_V421_DIR"]
        let outputDir = rawDir?.trimmingCharacters(in: .whitespacesAndNewlines)
        let dirURL: URL? = (outputDir?.isEmpty == false) ? URL(fileURLWithPath: outputDir!, isDirectory: true) : nil
        if let dirURL {
            try FileManager.default.createDirectory(at: dirURL, withIntermediateDirectories: true)
        }
        let settleMs: UInt64 = dirURL != nil ? 450 : 40

        let now = Date()
        let user = UserDTO(
            id: "u-v421",
            email: "zane@fairy.test",
            nickname: "Zane",
            role: .user,
            status: .active,
            tokenVersion: 1,
            createdAt: now,
            updatedAt: now
        )
        let loginData = try FairyJSON.encoder.encode(
            APIResponse(
                data: AuthResponse(
                    accessToken: "acc-v421",
                    accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-v421",
                    refreshExpiresAt: now.addingTimeInterval(86400),
                    user: user
                ),
                error: nil
            )
        )

        let (session, defaults, suite) = makeSession(language: .en) { req in
            if req.url.path == "/v1/auth/login" {
                return HTTPResponse(statusCode: 200, body: loginData)
            }
            if req.url.path.hasSuffix("/connectors") {
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"connectors":[]}}"#.utf8))
            }
            if req.url.path.hasSuffix("/mcp-servers") {
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"personal_policy":{"allow_personal_mcp":true,"max_per_user":10},"total_personal_count":0,"servers":[]}}"#.utf8))
            }
            if req.url.path.contains("/memories") {
                let json = """
                {
                  "data": {
                    "scope": "global",
                    "memories": [
                      {
                        "id": "gm-1",
                        "user_id": "u-v421",
                        "scope": "global",
                        "tier": "hot",
                        "status": "active",
                        "content": "Prefer pure neutral R=G=B grays and crisp native macOS 26 Liquid Glass floating chrome.",
                        "source": "explicit",
                        "is_pinned": true,
                        "version": 1,
                        "content_hash": "h1",
                        "token_estimate": 18,
                        "created_at": "2026-12-30T08:00:00Z",
                        "updated_at": "2026-12-30T08:00:00Z"
                      }
                    ],
                    "budget": {
                      "used_tokens": 18,
                      "max_tokens": 4000,
                      "soft_max_tokens": 3200,
                      "used_count": 1,
                      "max_count": 100,
                      "soft_max_count": 80,
                      "usage_ratio": 0.01,
                      "warning": false,
                      "in_soft_buffer": false,
                      "auto_extract_paused": false
                    }
                  }
                }
                """
                return HTTPResponse(statusCode: 200, body: Data(json.utf8))
            }
            if req.url.path.contains("/schedules") {
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"schedules":[]}}"#.utf8))
            }
            return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }
        defer { defaults.removePersistentDomain(forName: suite) }

        // 06: Login Light (.unified traffic lights + top-right Liquid Glass controls).
        let loginWC = AuthGateWindowController(session: session, initialLoginMode: .login)
        let loginWin = try XCTUnwrap(loginWC.window)
        loginWin.setFrameOrigin(NSPoint(x: 120, y: 180))
        loginWin.appearance = NSAppearance(named: .aqua)
        loginWin.orderBack(nil)
        await settleAsyncUI(settleMs)
        if let dirURL {
            try captureWindow(loginWin, to: dirURL.appendingPathComponent("06-login-light.png"))
        }
        loginWin.orderOut(nil)
        loginWin.close()

        // Authenticate for workspace, settings & connections captures.
        try await session.login(email: "zane@fairy.test", password: "password123")

        // 07: Connections Light (.unified toolbar + Liquid Glass Close/Add controls).
        let connWC = ConnectionsModalController(session: session)
        let connWin = try XCTUnwrap(connWC.window)
        connWin.setFrameOrigin(NSPoint(x: 140, y: 160))
        connWin.appearance = NSAppearance(named: .aqua)
        connWin.orderBack(nil)
        await settleAsyncUI(settleMs)
        if let dirURL {
            try captureWindow(connWin, to: dirURL.appendingPathComponent("07-connections-light.png"))
        }
        connWin.orderOut(nil)
        connWin.close()

        let botFairy = BotDTO(
            id: "bot-fairy",
            userID: "u-v421",
            name: "Fairy",
            avatarIcon: "clover",
            avatarColor: "graphite",
            sortOrder: 0,
            pinnedOrder: 0,
            isPinned: true,
            isDefault: true,
            lastMessageAt: now,
            lastMessagePreview: "macOS 26 Liquid Glass polish is ready.",
            unreadCount: 0,
            createdAt: now.addingTimeInterval(-3600),
            updatedAt: now
        )
        let botDesign = BotDTO(
            id: "bot-design",
            userID: "u-v421",
            name: "Design Critic",
            avatarIcon: "diamond",
            avatarColor: "cobalt",
            sortOrder: 1,
            pinnedOrder: 1,
            isPinned: true,
            isDefault: false,
            lastMessageAt: now.addingTimeInterval(-120),
            lastMessagePreview: "Pure neutral R=G=B palette verified.",
            unreadCount: 2,
            createdAt: now.addingTimeInterval(-7200),
            updatedAt: now.addingTimeInterval(-120)
        )
        let botOps = BotDTO(
            id: "bot-ops",
            userID: "u-v421",
            name: "Release Ops",
            avatarIcon: "cloud",
            avatarColor: "sage",
            sortOrder: 0,
            pinnedOrder: 0,
            isPinned: false,
            isDefault: false,
            lastMessageAt: now.addingTimeInterval(-300),
            lastMessagePreview: "Pure inline Inspector squeeze active.",
            unreadCount: 0,
            createdAt: now.addingTimeInterval(-8600),
            updatedAt: now.addingTimeInterval(-300)
        )
        let botArch = BotDTO(
            id: "bot-arch",
            userID: "u-v421",
            name: "Systems Architect",
            avatarIcon: "bolt",
            avatarColor: "amber",
            sortOrder: 1,
            pinnedOrder: 1,
            isPinned: false,
            isDefault: false,
            lastMessageAt: now.addingTimeInterval(-900),
            lastMessagePreview: "Divider hysteresis locked at 156/172pt.",
            unreadCount: 0,
            createdAt: now.addingTimeInterval(-10000),
            updatedAt: now.addingTimeInterval(-900)
        )

        let workspace = WorkspaceStore(session: session, defaults: defaults)
        workspace.seedForPreviewOrTest(bots: [botFairy, botDesign, botOps, botArch], selectedBotID: botFairy.id)

        let thread = workspace.threadStore.state(for: botFairy.id)
        let ticket = thread.ledger.issueFetchTicket()
        let msgs: [MessageDTO] = [
            MessageDTO(
                id: "m-v421-1",
                botID: botFairy.id,
                userID: "u-v421",
                seq: 1,
                role: .user,
                content: "Review the macOS 26 Liquid Glass floating chrome and pure neutral R=G=B palette.",
                status: .completed,
                createdAt: now.addingTimeInterval(-180),
                updatedAt: now.addingTimeInterval(-180)
            ),
            MessageDTO(
                id: "m-v421-2",
                botID: botFairy.id,
                userID: "u-v421",
                seq: 2,
                role: .assistant,
                content: """
                All **V4.2.1** polish items are active:

                - Pure neutral `R=G=B` surfaces (`#FCFCFC` canvas, `#F0F0F0` assistant bubble, `#F3F3F3` settings).
                - Native `.unified` toolbar aligning traffic lights, sidebar glass actions, and the floating bot capsule.
                - Liquid Glass composer dock with zero harsh borders.

                ```swift
                let canvas = FairyTheme.surfaceCanvasNS // #FCFCFC / #141414
                ```
                """,
                status: .completed,
                createdAt: now.addingTimeInterval(-90),
                updatedAt: now.addingTimeInterval(-90)
            ),
        ]
        thread.ledger.applySnapshot(msgs, ticket: ticket, hasMoreBefore: false)
        thread.hasLoadedInitial = true
        thread.bumpVersion()

        let mainWC = MainWindowController(session: session, workspaceStore: workspace, defaults: defaults)
        let mainWin = try XCTUnwrap(mainWC.window)
        defer { mainWC.tearDownWorkspace() }

        // 01: Main Light
        mainWin.setFrame(NSRect(x: 100, y: 120, width: 1180, height: 760), display: true)
        mainWin.appearance = NSAppearance(named: .aqua)
        mainWin.orderBack(nil)
        await settleAsyncUI(settleMs)
        if let dirURL {
            try captureWindow(mainWin, to: dirURL.appendingPathComponent("01-main-light.png"))
        }

        // 08: Sidebar monochrome 2pt drop indicator line + 5pt left dot
        mainWC.splitViewController.sidebarViewController.geometryModel.previewDropTargetForTesting =
            .regularRow(botID: botOps.id, sectionID: nil, edge: .after)
        await settleAsyncUI(settleMs)
        if let dirURL {
            try captureWindow(mainWin, to: dirURL.appendingPathComponent("08-sidebar-drop-indicator.png"))
        }
        mainWC.splitViewController.sidebarViewController.geometryModel.previewDropTargetForTesting = nil

        // 02: Main Dark
        mainWin.appearance = NSAppearance(named: .darkAqua)
        await settleAsyncUI(settleMs)
        if let dirURL {
            try captureWindow(mainWin, to: dirURL.appendingPathComponent("02-main-dark.png"))
        }

        // 03: Narrow 760pt Main + Inspector open (auto-narrow 92pt sidebar + pure inline squeeze)
        mainWin.appearance = NSAppearance(named: .aqua)
        mainWin.setFrame(NSRect(x: 100, y: 120, width: 760, height: 720), display: true)
        await settleAsyncUI(settleMs)
        mainWC.splitViewController.toggleInspector()
        await settleAsyncUI(settleMs)
        XCTAssertEqual(mainWin.frame.width, 760, accuracy: 1.0)
        XCTAssertTrue(mainWC.splitViewController.layoutModel.isSidebarNarrow)
        XCTAssertEqual(mainWC.splitViewController.inspectorPresentationMode, .splitInline)
        if let dirURL {
            try captureWindow(mainWin, to: dirURL.appendingPathComponent("03-main-narrow-760-inspector.png"))
        }
        mainWin.orderOut(nil)

        // 04 & 05: Settings General & Global Memory (#F3F3F3 backdrop + #FFFFFF grouped cards)
        let shortcuts = ShortcutCoordinator(defaults: defaults)
        let settingsWC = SettingsWindowController(
            session: session,
            shortcutCoordinator: shortcuts
        )
        let settingsWin = try XCTUnwrap(settingsWC.window)
        defer {
            settingsWin.orderOut(nil)
            settingsWin.close()
        }
        settingsWin.setFrameOrigin(NSPoint(x: 160, y: 160))
        settingsWin.appearance = NSAppearance(named: .aqua)
        settingsWC.selectTab(.general)
        settingsWin.orderBack(nil)
        await settleAsyncUI(settleMs)
        if let dirURL {
            try captureWindow(settingsWin, to: dirURL.appendingPathComponent("04-settings-general.png"))
        }

        settingsWC.selectTab(.memory)
        await settleAsyncUI(settleMs)
        if let dirURL {
            try captureWindow(settingsWin, to: dirURL.appendingPathComponent("05-settings-global-memory.png"))
        }
    }

    // MARK: - Helpers

    @MainActor
    private func captureWindow(_ window: NSWindow, to url: URL) throws {
        window.contentView?.layoutSubtreeIfNeeded()
        window.displayIfNeeded()

        guard let captureView = window.contentView?.superview ?? window.contentView else {
            return XCTFail("Window has no renderable view for \(url.lastPathComponent)")
        }
        let bounds = captureView.bounds
        let scale: CGFloat = 2.0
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
            return XCTFail("Failed to allocate @2x bitmap rep for \(url.lastPathComponent)")
        }
        rep.size = bounds.size
        captureView.cacheDisplay(in: bounds, to: rep)

        guard let pngData = rep.representation(using: .png, properties: [:]) else {
            return XCTFail("Failed to encode PNG for \(url.lastPathComponent)")
        }
        try pngData.write(to: url, options: .atomic)
        XCTAssertGreaterThan(pngData.count, 4_000, "Captured screenshot \(url.lastPathComponent) is unexpectedly small (\(pngData.count) bytes)")
    }

    // MARK: - 7. R2 [P1-1] First-Frame Forced-Light Code Block Bar Under Dark Host

    @MainActor
    func test07_ForcedLightCodeBlockBarRendersLightHexOnFirstFrameUnderDarkHost() async throws {
        let (session, defaults, suite) = makeSession(language: .en)
        defer { defaults.removePersistentDomain(forName: suite) }

        let now = Date()
        let bot = BotDTO(id: "b-codebar", userID: "u-1", name: "Fairy", isPinned: true, isDefault: true, createdAt: now, updatedAt: now)
        let workspace = WorkspaceStore(session: session, defaults: defaults)
        workspace.seedForPreviewOrTest(bots: [bot], selectedBotID: bot.id)

        let thread = workspace.threadStore.state(for: bot.id)
        let ticket = thread.ledger.issueFetchTicket()
        let codeMsg = MessageDTO(
            id: "m-codebar-1",
            botID: bot.id,
            userID: "u-1",
            seq: 1,
            role: .assistant,
            content: """
            Code block first-frame check:

            ```swift
            let canvas = FairyTheme.surfaceCanvasNS
            ```
            """,
            status: .completed,
            createdAt: now,
            updatedAt: now
        )
        thread.ledger.applySnapshot([codeMsg], ticket: ticket, hasMoreBefore: false)
        thread.hasLoadedInitial = true
        thread.bumpVersion()

        // Simulate a macOS Dark Mode host drawing context while forcing the window to Light (.aqua).
        let darkHost = try XCTUnwrap(NSAppearance(named: .darkAqua))
        var mainWC: MainWindowController!
        darkHost.performAsCurrentDrawingAppearance {
            mainWC = MainWindowController(session: session, workspaceStore: workspace, defaults: defaults)
            if let win = mainWC.window {
                win.setFrame(NSRect(x: 100, y: 120, width: 1000, height: 700), display: false)
                win.appearance = NSAppearance(named: .aqua)
                win.orderBack(nil)
                win.contentView?.layoutSubtreeIfNeeded()
                win.displayIfNeeded()
            }
        }
        defer { mainWC.tearDownWorkspace() }
        let mainWin = try XCTUnwrap(mainWC.window)
        await settleAsyncUI(180)
        mainWin.contentView?.layoutSubtreeIfNeeded()
        mainWin.displayIfNeeded()

        let scrollCtrl = mainWC.splitViewController.chatPaneController.messageScrollController
        let row = try XCTUnwrap(scrollCtrl.retainedRows.values.first)
        let assistantBubble = try XCTUnwrap(row.assistantBubbleViewForTesting)
        let codeView = try XCTUnwrap(assistantBubble.markdownStreamViewForTesting.embeddedCodeViewsForTesting.first)
        XCTAssertGreaterThan(codeView.bounds.width, 40)
        XCTAssertGreaterThan(codeView.bounds.height, 40)

        let lightSample = try sampleTopBarPixelRGB(of: codeView)
        // Expected Light codeBlockBarBackgroundNS = #EAEAEA (234/255 = 0.9176), NOT Dark #252525 (37/255 = 0.145).
        let expectedLight: CGFloat = 234.0 / 255.0
        XCTAssertLessThanOrEqual(
            abs(lightSample.r - expectedLight),
            4.0 / 255.0,
            "First-frame forced-light CodeView bar must render #EAEAEA (~0.918), got RGB=(\(lightSample.r), \(lightSample.g), \(lightSample.b))"
        )
        XCTAssertLessThanOrEqual(abs(lightSample.r - lightSample.g), 2.0 / 255.0)
        XCTAssertLessThanOrEqual(abs(lightSample.g - lightSample.b), 2.0 / 255.0)

        // Dynamic appearance switch to Dark -> #252525 (37/255 = 0.145) without manual subtree hacks.
        mainWin.appearance = NSAppearance(named: .darkAqua)
        await settleAsyncUI(120)
        mainWin.contentView?.layoutSubtreeIfNeeded()
        mainWin.displayIfNeeded()

        let darkCodeView = try XCTUnwrap(assistantBubble.markdownStreamViewForTesting.embeddedCodeViewsForTesting.first)
        let darkSample = try sampleTopBarPixelRGB(of: darkCodeView)
        let expectedDark: CGFloat = 37.0 / 255.0
        XCTAssertLessThanOrEqual(
            abs(darkSample.r - expectedDark),
            4.0 / 255.0,
            "Dark Mode CodeView bar must switch cleanly to #252525 (~0.145), got RGB=(\(darkSample.r), \(darkSample.g), \(darkSample.b))"
        )
    }

    @MainActor
    private func sampleTopBarPixelRGB(of codeView: NSView) throws -> (r: CGFloat, g: CGFloat, b: CGFloat) {
        let bounds = codeView.bounds
        let scale: CGFloat = 2.0
        let pixelW = max(2, Int((bounds.width * scale).rounded()))
        let pixelH = max(2, Int((bounds.height * scale).rounded()))
        guard let rep = NSBitmapImageRep(
            bitmapDataPlanes: nil,
            pixelsWide: pixelW,
            pixelsHigh: pixelH,
            bitsPerSample: 8,
            samplesPerPixel: 4,
            hasAlpha: true,
            isPlanar: false,
            colorSpaceName: .calibratedRGB,
            bytesPerRow: 0,
            bitsPerPixel: 0
        ) else {
            throw NSError(domain: "V421Tests", code: 1)
        }
        rep.size = bounds.size
        codeView.cacheDisplay(in: bounds, to: rep)

        // Sample the middle of the top header bar (horizontal midpoint, 10pt below top edge).
        let sampleX = min(pixelW - 1, max(0, pixelW / 2))
        let sampleY = min(pixelH - 1, max(0, Int((10.0 * scale).rounded())))
        let color = try XCTUnwrap(rep.colorAt(x: sampleX, y: sampleY)?.usingColorSpace(.sRGB))
        return (color.redComponent, color.greenComponent, color.blueComponent)
    }

    // MARK: - 8. R2 [P1-2] Login & Connections Top Bar Alignment With Traffic Lights (|ΔY| <= 1.5pt)

    @MainActor
    func test08_LoginAndConnectionsTopBarAlignWithTrafficLights() throws {
        let (session, defaults, suite) = makeSession(language: .en)
        defer { defaults.removePersistentDomain(forName: suite) }

        // 1. Login window
        let loginWC = AuthGateWindowController(session: session, initialLoginMode: .login)
        let loginWin = try XCTUnwrap(loginWC.window)
        defer {
            loginWin.orderOut(nil)
            loginWin.close()
        }
        loginWin.appearance = NSAppearance(named: .aqua)
        loginWin.orderBack(nil)
        loginWin.contentView?.layoutSubtreeIfNeeded()
        pumpRunLoop(0.10)

        let loginTrafficMidY = try trafficLightMidYFromTop(in: loginWin)
        let loginTopControlMidYs = collectTopBarControlMidYsFromTop(in: loginWin, maxTopY: 52)
        XCTAssertEqual(
            Set(loginTopControlMidYs.map(\.0)),
            Set(["auth.appearance", "auth.language"]),
            "Expected Appearance + Language controls in Login top bar"
        )
        for (label, midYFromTop) in loginTopControlMidYs {
            XCTAssertLessThanOrEqual(
                abs(midYFromTop - loginTrafficMidY),
                1.5,
                "Login top-bar control '\(label)' midY (\(midYFromTop)) must align with traffic lights (\(loginTrafficMidY)) within 1.5pt"
            )
        }

        // 2. Connections window
        let connWC = ConnectionsModalController(session: session)
        let connWin = try XCTUnwrap(connWC.window)
        defer {
            connWin.orderOut(nil)
            connWin.close()
        }
        connWin.appearance = NSAppearance(named: .aqua)
        connWin.orderBack(nil)
        connWin.contentView?.layoutSubtreeIfNeeded()
        pumpRunLoop(0.10)

        let connTrafficMidY = try trafficLightMidYFromTop(in: connWin)
        let connTopControlMidYs = collectTopBarControlMidYsFromTop(in: connWin, maxTopY: 52)
        XCTAssertEqual(
            Set(connTopControlMidYs.map(\.0)),
            Set(["connections.title", "connections.refresh"]),
            "Expected Title + Refresh controls in Connections top bar"
        )
        for (label, midYFromTop) in connTopControlMidYs {
            XCTAssertLessThanOrEqual(
                abs(midYFromTop - connTrafficMidY),
                1.5,
                "Connections top-bar control '\(label)' midY (\(midYFromTop)) must align with traffic lights (\(connTrafficMidY)) within 1.5pt"
            )
        }
    }

    @MainActor
    private func trafficLightMidYFromTop(in window: NSWindow) throws -> CGFloat {
        let closeBtn = try XCTUnwrap(window.standardWindowButton(.closeButton))
        let rectInWin = closeBtn.convert(closeBtn.bounds, to: nil)
        return window.frame.height - rectInWin.midY
    }

    @MainActor
    private func collectTopBarControlMidYsFromTop(in window: NSWindow, maxTopY: CGFloat) -> [(String, CGFloat)] {
        guard let root = window.contentView else { return [] }
        let winHeight = window.frame.height
        var hits: [(String, CGFloat)] = []

        func walk(_ view: NSView) {
            if let anchor = view as? TopBarLayoutAnchorNSView {
                let rectInWin = anchor.convert(anchor.bounds, to: nil)
                let midYFromTop = winHeight - rectInWin.midY
                if rectInWin.height > 8 && midYFromTop >= 0 && midYFromTop <= maxTopY {
                    hits.append((anchor.anchorID, midYFromTop))
                }
            }
            for subview in view.subviews {
                walk(subview)
            }
        }
        walk(root)
        return hits
    }

    // MARK: - 9. R2 [P1-4] SidebarRowHoverCoordinator Strict Single Active Metal Driver & Pruning

    @MainActor
    func test09_SidebarHoverCoordinatorSingleActiveDriverAcrossRapidSweepAndPruning() {
        let coordinator = SidebarRowHoverCoordinator()
        let botIDs = (1...6).map { "sweep-bot-\($0)" }

        for id in botIDs {
            coordinator.handlePointerEntered(botID: id, normalizedX: 0.35, normalizedY: -0.1)
            XCTAssertEqual(coordinator.activeBotID, id)
            XCTAssertLessThanOrEqual(
                coordinator.activeLiveDriverCountForTesting,
                1,
                "Rapidly sweeping across bots must NEVER leave > 1 active Metal driver (failed on \(id))"
            )
            XCTAssertTrue(coordinator.driver(for: id).isMTKViewMounted)
        }
        XCTAssertEqual(coordinator.driverCountForTesting, 6)

        coordinator.exitAll()
        XCTAssertNil(coordinator.activeBotID)
        XCTAssertEqual(coordinator.activeLiveDriverCountForTesting, 0)

        coordinator.pruneDrivers(keeping: Set(["sweep-bot-2", "sweep-bot-5"]))
        XCTAssertEqual(coordinator.driverCountForTesting, 2)

        coordinator.pruneDrivers(keeping: [])
        XCTAssertEqual(coordinator.driverCountForTesting, 0)
    }

    // MARK: - 10. R2 [P1-5] [P2-2] [P2-4] Popout 520pt Narrow Layout, Find Bar, Capsule Clearance & Soft Scroll Edge

    @MainActor
    func test10_Popout520ptNarrowLayoutFindBarCapsuleClearanceAndSoftScrollEdge() throws {
        let (session, defaults, suite) = makeSession(language: .en)
        defer { defaults.removePersistentDomain(forName: suite) }

        let now = Date()
        let bot = BotDTO(
            id: "b-pop-narrow",
            userID: "u-1",
            name: "Systems Architecture Review Assistant",
            isPinned: true,
            isDefault: true,
            createdAt: now,
            updatedAt: now
        )
        let workspace = WorkspaceStore(session: session, defaults: defaults)
        workspace.seedForPreviewOrTest(bots: [bot], selectedBotID: bot.id)

        let thread = workspace.threadStore.state(for: bot.id)
        let ticket = thread.ledger.issueFetchTicket()
        thread.ledger.applySnapshot(
            [
                MessageDTO(
                    id: "m-pop-1",
                    botID: bot.id,
                    userID: "u-1",
                    seq: 1,
                    role: .user,
                    content: "Check narrow 520pt Popout + Inspector layout without right-edge clipping.",
                    status: .completed,
                    createdAt: now.addingTimeInterval(-60),
                    updatedAt: now.addingTimeInterval(-60)
                ),
                MessageDTO(
                    id: "m-pop-2",
                    botID: bot.id,
                    userID: "u-1",
                    seq: 2,
                    role: .assistant,
                    content: "Everything adapts cleanly down to 240pt chat column width with zero horizontal overflow.",
                    status: .completed,
                    createdAt: now,
                    updatedAt: now
                ),
            ],
            ticket: ticket,
            hasMoreBefore: false
        )
        thread.hasLoadedInitial = true
        thread.bumpVersion()

        let popFrame = NSRect(x: 120, y: 120, width: 520, height: 520)
        let popoutWC = PopoutBotWindowController(
            botID: bot.id,
            session: session,
            workspaceStore: workspace,
            initialFrame: popFrame
        )
        let popWin = try XCTUnwrap(popoutWC.window)
        defer {
            popWin.orderOut(nil)
            popWin.close()
        }
        popWin.orderBack(nil)
        popWin.contentView?.layoutSubtreeIfNeeded()
        pumpRunLoop(0.06)

        popoutWC.setInspectorOpen(true)
        popoutWC.openInChatFind()
        popWin.contentView?.layoutSubtreeIfNeeded()
        pumpRunLoop(0.08)

        XCTAssertEqual(popWin.frame, popFrame, "Popout window must never resize when toggling Inspector")
        let chatW = popoutWC.chatPaneController.view.bounds.width
        XCTAssertLessThan(chatW, 320, "520pt Popout with 220pt Inspector should have ~299.5pt chat column")

        // Top Bot capsule must keep >= 88pt leading clearance from traffic lights and stay within chatW.
        let capsuleFrame = popoutWC.chatPaneController.botCapsuleViewForTesting.frame
        XCTAssertGreaterThanOrEqual(capsuleFrame.minX, 88.0, "Popout Bot capsule must never overlap the green zoom traffic light")
        XCTAssertLessThanOrEqual(capsuleFrame.maxX, chatW - 15.5, "Popout Bot capsule must not clip the right divider")

        // In-Chat Find Bar must fit cleanly inside narrow chatW with >= 16pt margins on both sides.
        let findFrame = popoutWC.chatPaneController.findBarController.view.frame
        XCTAssertLessThanOrEqual(findFrame.width, chatW - 31.5)
        XCTAssertGreaterThanOrEqual(findFrame.minX, 15.0)
        XCTAssertLessThanOrEqual(findFrame.maxX, chatW - 15.0)

        // Message rows and bubbles must fit strictly within chatW (zero right-edge clipping).
        let rows = Array(popoutWC.chatPaneController.messageScrollController.retainedRows.values)
        XCTAssertEqual(rows.count, 2)
        for row in rows {
            XCTAssertLessThanOrEqual(row.frame.width, chatW + 0.5)
            if let ab = row.assistantBubbleViewForTesting {
                XCTAssertLessThanOrEqual(ab.frame.maxX, chatW + 0.5, "Assistant bubble must not clip right edge at 299.5pt")
            }
            if let ubParent = row.userBubbleContainerForTesting?.superview {
                XCTAssertLessThanOrEqual(ubParent.frame.maxX, chatW + 0.5, "User bubble must not clip right edge at 299.5pt")
            }
        }

        // [P2-2] Composer textView has empty autoresizingMask so narrow transitions produce zero AL conflicts.
        XCTAssertEqual(popoutWC.chatPaneController.composerView.textView.autoresizingMask, [])

        // [P2-4] Popout mounts soft scroll-edge titlebar accessory on macOS 26.1+ without shifting traffic lights.
        if #available(macOS 26.1, *) {
            XCTAssertTrue(popoutWC.hasSoftScrollEdgeAccessoryForTesting)
        }
        let popTrafficMidY = try trafficLightMidYFromTop(in: popWin)
        XCTAssertLessThanOrEqual(abs(capsuleFrame.midY - popTrafficMidY), 1.5)
    }

    // MARK: - 11. R2 [P1-6] Bot-Switch Async Hydration Zero Entrance Animation & Shimmer Cleanup

    @MainActor
    func test11_BotSwitchAsyncHydrationZeroEntranceAnimationAndShimmerCleanup() async throws {
        let (session, defaults, suite) = makeSession(language: .en)
        defer { defaults.removePersistentDomain(forName: suite) }

        let now = Date()
        let botA = BotDTO(id: "bot-a", userID: "u-1", name: "Bot A", isPinned: false, isDefault: true, createdAt: now, updatedAt: now)
        let botB = BotDTO(id: "bot-b", userID: "u-1", name: "Bot B", isPinned: false, isDefault: false, createdAt: now, updatedAt: now)

        let scrollController = MessageScrollController(session: session)
        let win = NSWindow(
            contentRect: NSRect(x: 100, y: 120, width: 520, height: 220),
            styleMask: [.titled, .closable, .resizable],
            backing: .buffered,
            defer: false
        )
        win.isReleasedWhenClosed = false
        win.contentView = scrollController.view
        win.orderBack(nil)
        win.contentView?.layoutSubtreeIfNeeded()
        defer {
            win.orderOut(nil)
            win.close()
        }

        func makeKeyed(_ id: String, botID: String, seq: Int64, content: String) -> KeyedMessage {
            KeyedMessage(
                id: id,
                message: MessageDTO(
                    id: id,
                    botID: botID,
                    userID: "u-1",
                    seq: seq,
                    role: .assistant,
                    content: content,
                    status: .completed,
                    createdAt: now.addingTimeInterval(TimeInterval(seq)),
                    updatedAt: now.addingTimeInterval(TimeInterval(seq))
                ),
                displayContent: content
            )
        }

        // 1. Switch to uncached Bot A: frame 1 empty + hasLoadedInitial == false.
        scrollController.applySnapshot(
            bot: botA,
            messages: [],
            isStreaming: false,
            statusText: nil,
            hasMoreBefore: false,
            hasLoadedInitial: false,
            resetScrollToBottom: true
        )
        XCTAssertEqual(scrollController.liveEntranceAnimationCountForTesting, 0)

        // 2. Async history hydration arrives (2 messages) with hasLoadedInitial == true -> MUST play 0 entrance animations!
        let a1 = makeKeyed("a-1", botID: botA.id, seq: 1, content: "History message 1")
        let a2 = makeKeyed("a-2", botID: botA.id, seq: 2, content: "History message 2")
        scrollController.applySnapshot(
            bot: botA,
            messages: [a1, a2],
            isStreaming: false,
            statusText: nil,
            hasMoreBefore: false,
            hasLoadedInitial: true,
            resetScrollToBottom: false
        )
        XCTAssertEqual(
            scrollController.liveEntranceAnimationCountForTesting,
            0,
            "Async initial history hydration after switching to an uncached bot must NEVER trigger live entrance animation"
        )

        // 3. Subsequent live message on Bot A -> animates cleanly (count == 1).
        let a3 = makeKeyed("a-3", botID: botA.id, seq: 3, content: "Live message 3")
        scrollController.applySnapshot(
            bot: botA,
            messages: [a1, a2, a3],
            isStreaming: true,
            statusText: "Thinking...",
            hasMoreBefore: false,
            hasLoadedInitial: true,
            resetScrollToBottom: false
        )
        XCTAssertEqual(scrollController.liveEntranceAnimationCountForTesting, 1)
        XCTAssertFalse(scrollController.isShimmerTailHiddenForTesting)

        // 4. Switch from streaming Bot A to idle Bot B -> shimmer hides IMMEDIATELY (zero 0.16s cross-bot ghost fade).
        let b1 = makeKeyed("b-1", botID: botB.id, seq: 1, content: "Bot B message 1")
        let b2 = makeKeyed("b-2", botID: botB.id, seq: 2, content: "Bot B message 2")
        let b3 = makeKeyed("b-3", botID: botB.id, seq: 3, content: "Bot B message 3")
        scrollController.applySnapshot(
            bot: botB,
            messages: [b1, b2, b3],
            isStreaming: false,
            statusText: nil,
            hasMoreBefore: false,
            hasLoadedInitial: true,
            resetScrollToBottom: true
        )
        XCTAssertTrue(scrollController.isShimmerTailHiddenForTesting, "Shimmer must hide synchronously on bot switch")
        XCTAssertEqual(scrollController.shimmerTailAlphaForTesting, 0, accuracy: 0.001)
        XCTAssertEqual(scrollController.liveEntranceAnimationCountForTesting, 1)

        // 5. Stream on Bot B then stop -> fade-out completion must reclaim the 44pt shimmer height.
        scrollController.applySnapshot(
            bot: botB,
            messages: [b1, b2, b3],
            isStreaming: true,
            statusText: "Generating...",
            hasMoreBefore: false,
            hasLoadedInitial: true,
            resetScrollToBottom: false
        )
        XCTAssertFalse(scrollController.isShimmerTailHiddenForTesting)
        let docHeightStreaming = scrollController.documentHeightForTesting

        scrollController.applySnapshot(
            bot: botB,
            messages: [b1, b2, b3],
            isStreaming: false,
            statusText: nil,
            hasMoreBefore: false,
            hasLoadedInitial: true,
            resetScrollToBottom: false
        )
        await settleAsyncUI(260)
        XCTAssertTrue(scrollController.isShimmerTailHiddenForTesting)
        let docHeightAfterFade = scrollController.documentHeightForTesting
        XCTAssertLessThanOrEqual(
            docHeightAfterFade,
            docHeightStreaming - 38.0,
            "Finishing shimmer fade-out must relayout and reclaim the 44pt shimmer tail height"
        )
    }

    // MARK: - 12. R2 [P1-7] Concurrent Reorder Generation Guard & Ordering-Only Rollback Preserving SSE

    @MainActor
    func test12_ConcurrentReorderGenerationGuardAndOrderingOnlyRollbackPreservesSSE() async throws {
        actor Gate {
            private var continuations: [String: CheckedContinuation<Void, Never>] = [:]
            private var opened: Set<String> = []

            func wait(for key: String) async {
                if opened.contains(key) { return }
                await withCheckedContinuation { cont in
                    continuations[key] = cont
                }
            }

            func open(_ key: String) {
                opened.insert(key)
                continuations.removeValue(forKey: key)?.resume()
            }
        }

        let gate = Gate()
        let now = Date()
        let botA = BotDTO(id: "a", userID: "u", name: "A", sortOrder: 0, pinnedOrder: 0, isPinned: false, isDefault: true, unreadCount: 0, createdAt: now, updatedAt: now)
        let botB = BotDTO(id: "b", userID: "u", name: "B", sortOrder: 1, pinnedOrder: 0, isPinned: false, isDefault: false, unreadCount: 0, createdAt: now, updatedAt: now)
        let botC = BotDTO(id: "c", userID: "u", name: "C", sortOrder: 2, pinnedOrder: 0, isPinned: false, isDefault: false, unreadCount: 0, createdAt: now, updatedAt: now)

        let loginData = try FairyJSON.encoder.encode(
            APIResponse(
                data: AuthResponse(
                    accessToken: "acc-race",
                    accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-race",
                    refreshExpiresAt: now.addingTimeInterval(86400),
                    user: UserDTO(id: "u", email: "race@fairy.test", nickname: "Race", role: .user, status: .active, tokenVersion: 1, createdAt: now, updatedAt: now)
                ),
                error: nil
            )
        )

        // Response for fast Request 2 (/bots/b/organize): authoritative order [c, b, a].
        let req2Bots = [
            BotDTO(id: "c", userID: "u", name: "C", sortOrder: 0, pinnedOrder: 0, isPinned: false, isDefault: false, unreadCount: 0, createdAt: now, updatedAt: now),
            BotDTO(id: "b", userID: "u", name: "B", sortOrder: 1, pinnedOrder: 0, isPinned: false, isDefault: false, unreadCount: 0, createdAt: now, updatedAt: now),
            BotDTO(id: "a", userID: "u", name: "A", sortOrder: 2, pinnedOrder: 0, isPinned: false, isDefault: true, unreadCount: 0, createdAt: now, updatedAt: now),
        ]
        let req2Data = try FairyJSON.encoder.encode(
            APIResponse(data: OrganizeBotResponse(bot: req2Bots[1], bots: req2Bots), error: nil)
        )

        let (session, defaults, suite) = makeSession(language: .en) { req in
            if req.url.path == "/v1/auth/login" {
                return HTTPResponse(statusCode: 200, body: loginData)
            }
            if req.url.path == "/v1/bots/a/organize" {
                await gate.wait(for: "req1")
                return HTTPResponse(statusCode: 500, body: Data(#"{"error":{"code":"internal_error","message":"stale failure"}}"#.utf8))
            }
            if req.url.path == "/v1/bots/b/organize" {
                return HTTPResponse(statusCode: 200, body: req2Data)
            }
            if req.url.path == "/v1/bots/c/organize" {
                await gate.wait(for: "req3")
                return HTTPResponse(statusCode: 500, body: Data(#"{"error":{"code":"internal_error","message":"rollback failure"}}"#.utf8))
            }
            return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }
        defer { defaults.removePersistentDomain(forName: suite) }
        try await session.login(email: "race@fairy.test", password: "password123")

        let workspace = WorkspaceStore(session: session, defaults: defaults)
        workspace.seedForPreviewOrTest(bots: [botA, botB, botC], selectedBotID: botA.id)

        // Part A: Slow Request 1 followed by fast Request 2 -> stale Request 1 must NEVER overwrite Request 2!
        let slowReq1 = Task { @MainActor in
            await workspace.reorderBot("a", isPinned: false, clearSection: true, targetIndex: 1, orderedBotIDs: ["b", "a", "c"])
        }
        try await Task.sleep(nanoseconds: 20_000_000)

        let req2OK = await workspace.reorderBot("b", isPinned: false, clearSection: true, targetIndex: 1, orderedBotIDs: ["c", "b", "a"])
        XCTAssertTrue(req2OK)
        XCTAssertEqual(workspace.unpinnedBots(inSectionID: nil).map(\.id), ["c", "b", "a"])

        // Release stale Request 1 (HTTP 500) -> must be ignored without reverting [c, b, a] or setting lastError.
        await gate.open("req1")
        _ = await slowReq1.value
        XCTAssertEqual(
            workspace.unpinnedBots(inSectionID: nil).map(\.id),
            ["c", "b", "a"],
            "Stale earlier reorder failure must NEVER roll back a newer reorder"
        )
        XCTAssertNil(workspace.lastError)

        // Part B: Failing reorder rolls back ONLY ordering fields while preserving concurrent SSE unreadCount/preview!
        let slowReq3 = Task { @MainActor in
            await workspace.reorderBot("c", isPinned: false, clearSection: true, targetIndex: 2, orderedBotIDs: ["a", "b", "c"])
        }
        try await Task.sleep(nanoseconds: 20_000_000)
        XCTAssertEqual(workspace.unpinnedBots(inSectionID: nil).map(\.id), ["a", "b", "c"])

        // Concurrent SSE messageCreated arrives for non-selected bot "b".
        let incomingMsg = MessageDTO(
            id: "m-sse-1",
            botID: "b",
            userID: "u",
            seq: 42,
            role: .assistant,
            content: "Fresh SSE preview while reorder in flight",
            status: .completed,
            createdAt: now.addingTimeInterval(10),
            updatedAt: now.addingTimeInterval(10)
        )
        let msgJSON = String(decoding: try FairyJSON.encoder.encode(incomingMsg), as: UTF8.self)
        let envelopeJSON = #"{"event":"message_created","user_id":"u","change_seq":99,"timestamp":"2026-12-31T10:00:00Z","data":{"bot_id":"b","message":\#(msgJSON)}}"#
        await workspace.handleRawSyncSSEEvent(SSEEvent(id: "99", event: "message_created", data: envelopeJSON))
        XCTAssertEqual(workspace.bot(for: "b")?.unreadCount, 1)
        XCTAssertEqual(workspace.bot(for: "b")?.lastMessagePreview, "Fresh SSE preview while reorder in flight")

        // Release Request 3 (HTTP 500) -> order rolls back to [c, b, a], while SSE unreadCount & preview survive!
        await gate.open("req3")
        let req3OK = await slowReq3.value
        XCTAssertFalse(req3OK)
        XCTAssertEqual(workspace.unpinnedBots(inSectionID: nil).map(\.id), ["c", "b", "a"])
        XCTAssertEqual(workspace.bot(for: "b")?.unreadCount, 1, "Ordering rollback must NOT clobber concurrent SSE unreadCount")
        XCTAssertEqual(workspace.bot(for: "b")?.lastMessagePreview, "Fresh SSE preview while reorder in flight")
    }
}
