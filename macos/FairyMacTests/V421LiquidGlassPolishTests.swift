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
        XCTAssertGreaterThanOrEqual(inspectorW, 220)
        XCTAssertLessThanOrEqual(inspectorW, 240)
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
        mainWin.contentView?.v421RefreshAppearanceSubtree()
        await settleAsyncUI(settleMs)
        if let dirURL {
            try captureWindow(mainWin, to: dirURL.appendingPathComponent("02-main-dark.png"))
        }

        // 03: Narrow 760pt Main + Inspector open (auto-narrow 92pt sidebar + pure inline squeeze)
        mainWin.appearance = NSAppearance(named: .aqua)
        mainWin.contentView?.v421RefreshAppearanceSubtree()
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
}

private extension NSView {
    func v421RefreshAppearanceSubtree() {
        viewDidChangeEffectiveAppearance()
        for sub in subviews {
            sub.v421RefreshAppearanceSubtree()
        }
    }
}
