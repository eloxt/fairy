import AppKit
import FairyCore
import Foundation
import XCTest
@testable import Fairy

final class SidebarAndShellTests: XCTestCase {
    // MARK: - 1. Split Layout Thresholds (<148pt -> 92pt, 248pt Q3 Breakpoint, <1080pt Inspector Auto-Collapse)

    func testSidebarSnapThresholdTo92ptAndCmdBackslashToggle() {
        var model = MainSplitLayoutModel(sidebarWidth: 280, isSidebarNarrow: false)
        XCTAssertEqual(model.sidebarWidth, 280)
        XCTAssertFalse(model.isSidebarNarrow)

        // Dragging below 148pt snaps directly to 92pt icon-only narrow rail (never 0pt).
        let snapped = model.applyProposedSidebarWidth(147.5)
        XCTAssertEqual(snapped, 92)
        XCTAssertTrue(model.isSidebarNarrow)
        XCTAssertEqual(model.lastExpandedSidebarWidth, 280)

        // Cmd+\ restores lastExpandedSidebarWidth cleanly.
        let expanded = model.toggleSidebar()
        XCTAssertEqual(expanded, 280)
        XCTAssertFalse(model.isSidebarNarrow)

        // Expanded range strictly clamped to [240, 400pt].
        XCTAssertEqual(model.applyProposedSidebarWidth(180), 240)
        XCTAssertEqual(model.applyProposedSidebarWidth(480), 400)

        // Double-click reset restores exact 264pt default.
        XCTAssertEqual(model.resetSidebarToDefault(), 264)
    }

    func testPinnedGridExact248ptQ3Breakpoint() {
        let twoCol = MainSplitLayoutModel.pinnedGridLayout(forSidebarWidth: 247.9)
        XCTAssertEqual(twoCol.columns, 2)
        XCTAssertEqual(twoCol.avatarSize, 58)

        let threeCol = MainSplitLayoutModel.pinnedGridLayout(forSidebarWidth: 248.0)
        XCTAssertEqual(threeCol.columns, 3)
        XCTAssertEqual(threeCol.avatarSize, 54)

        XCTAssertTrue(MainSplitLayoutModel.didCrossPinnedGridBreakpoint(from: 247.0, to: 248.0))
        XCTAssertTrue(MainSplitLayoutModel.didCrossPinnedGridBreakpoint(from: 268.0, to: 240.0))
        XCTAssertFalse(MainSplitLayoutModel.didCrossPinnedGridBreakpoint(from: 268.0, to: 300.0))
    }

    func testRightInspectorAdaptiveBelow1080ptExpandRestoreDrawerAndResizeTransitions() {
        let wideScreen = CGRect(x: 0, y: 0, width: 1440, height: 900)
        let constrainedScreen = CGRect(x: 0, y: 0, width: 1020, height: 760)
        var model = MainSplitLayoutModel(isInspectorCollapsed: true)
        XCTAssertTrue(model.isInspectorCollapsed)
        XCTAssertFalse(model.isInspectorOpen)
        XCTAssertEqual(model.inspectorPresentationMode, .closed)

        // 1. Wide window (>= 1080pt) opens inline without resizing.
        let wideFrame = CGRect(x: 100, y: 80, width: 1180, height: 760)
        let wideOpen = model.openInspector(currentFrame: wideFrame, screenVisibleFrame: wideScreen)
        XCTAssertEqual(wideOpen.mode, .splitInline)
        XCTAssertEqual(wideOpen.targetWindowFrame, wideFrame)
        XCTAssertFalse(wideOpen.isSplitItemCollapsed)
        XCTAssertFalse(model.isInspectorCollapsed)

        // Narrowing below 1080pt while open seamlessly transitions to overlayDrawer (keeping split item collapsed).
        XCTAssertEqual(
            model.handleWindowResize(newFrame: CGRect(x: 100, y: 80, width: 960, height: 760), isProgrammatic: false),
            .overlayDrawer
        )
        XCTAssertTrue(model.isInspectorCollapsed)
        XCTAssertTrue(model.isInspectorOpen)

        // Widening back >= 1080pt transitions seamlessly back to splitInline.
        XCTAssertEqual(
            model.handleWindowResize(newFrame: CGRect(x: 100, y: 80, width: 1120, height: 760), isProgrammatic: false),
            .splitInline
        )
        XCTAssertFalse(model.isInspectorCollapsed)

        // Close from splitInline.
        let closedFromInline = model.closeInspector(currentFrame: wideFrame, screenVisibleFrame: wideScreen)
        XCTAssertEqual(closedFromInline.mode, .closed)
        XCTAssertTrue(closedFromInline.isSplitItemCollapsed)

        // 2. Narrow window (< 1080pt) on ample screen auto-expands rightward and restores on close.
        let narrowFrame = CGRect(x: 120, y: 80, width: 900, height: 720)
        let expandedOpen = model.openInspector(currentFrame: narrowFrame, screenVisibleFrame: wideScreen)
        XCTAssertEqual(expandedOpen.mode, .splitExpanded(savedFrame: narrowFrame, userResized: false))
        XCTAssertGreaterThanOrEqual(expandedOpen.targetWindowFrame.width, 1080)
        XCTAssertEqual(expandedOpen.targetWindowFrame.width, 1220, accuracy: 0.5)
        XCTAssertFalse(expandedOpen.isSplitItemCollapsed)

        let restoredClose = model.closeInspector(
            currentFrame: expandedOpen.targetWindowFrame,
            screenVisibleFrame: wideScreen
        )
        XCTAssertEqual(restoredClose.mode, .closed)
        XCTAssertEqual(restoredClose.targetWindowFrame.width, 900, accuracy: 0.5)
        XCTAssertEqual(restoredClose.targetWindowFrame.origin.x, 120, accuracy: 0.5)

        // 3. Manual user resize while splitExpanded marks userResized=true and prevents forced shrink on close.
        let expandedAgain = model.openInspector(currentFrame: narrowFrame, screenVisibleFrame: wideScreen)
        let userWidenedFrame = CGRect(x: 120, y: 80, width: 1300, height: 720)
        XCTAssertEqual(
            model.handleWindowResize(newFrame: userWidenedFrame, isProgrammatic: false),
            .splitExpanded(savedFrame: narrowFrame, userResized: true)
        )
        let closeAfterUserResize = model.closeInspector(currentFrame: userWidenedFrame, screenVisibleFrame: wideScreen)
        XCTAssertEqual(closeAfterUserResize.targetWindowFrame.width, 1300, accuracy: 0.5)
        _ = expandedAgain

        // 4. Constrained screen or full-screen falls back to 300pt overlay drawer.
        let drawerDecision = model.openInspector(currentFrame: narrowFrame, screenVisibleFrame: constrainedScreen)
        XCTAssertEqual(drawerDecision.mode, .overlayDrawer)
        XCTAssertEqual(drawerDecision.targetWindowFrame, narrowFrame)
        XCTAssertTrue(drawerDecision.isSplitItemCollapsed)
        XCTAssertEqual(drawerDecision.inspectorWidth, 300)
        _ = model.closeInspector(currentFrame: narrowFrame, screenVisibleFrame: constrainedScreen)

        let fullScreenDecision = model.openInspector(
            currentFrame: narrowFrame,
            screenVisibleFrame: wideScreen,
            isFullScreen: true
        )
        XCTAssertEqual(fullScreenDecision.mode, .overlayDrawer)
        XCTAssertEqual(fullScreenDecision.inspectorWidth, 300)
        _ = model.closeInspector(currentFrame: narrowFrame, screenVisibleFrame: wideScreen)

        // Double-click inspector divider resets to 320pt.
        _ = model.applyProposedInspectorWidth(390)
        XCTAssertEqual(model.inspectorWidth, 390)
        XCTAssertEqual(model.resetInspectorToDefault(), 320)
    }

    // MARK: - 2. PreviewMarkdownStripper Full Edge Cases

    func testPreviewMarkdownStripperPreservesPlaceholdersSnakeCaseArithmeticAndGenerics() {
        XCTAssertEqual(PreviewMarkdownStripper.strip("**Hello** _world_ `code`"), "Hello world code")
        XCTAssertEqual(PreviewMarkdownStripper.strip("# Heading\n> Quote\n- [x] Done"), "Heading Quote Done")
        XCTAssertEqual(PreviewMarkdownStripper.strip("See [Fairy Docs](https://fairy.eloxt.cn/docs)"), "See Fairy Docs")
        XCTAssertEqual(PreviewMarkdownStripper.strip("```swift\nlet x = 1\n```"), "let x = 1")
        XCTAssertEqual(PreviewMarkdownStripper.strip("Check `allow_shell_exec` and foo_bar_baz"), "Check allow_shell_exec and foo_bar_baz")
        XCTAssertEqual(PreviewMarkdownStripper.strip("Compute 2 * 3 = 6"), "Compute 2 * 3 = 6")
        XCTAssertEqual(PreviewMarkdownStripper.strip("Types: Vec<A>, Map<K, V>, Box<B>, Pin<P>"), "Types: Vec<A>, Map<K, V>, Box<B>, Pin<P>")

        // Bilingual bracket placeholders strictly preserved.
        XCTAssertEqual(PreviewMarkdownStripper.strip("[Image] sunset.png"), "[Image] sunset.png")
        XCTAssertEqual(PreviewMarkdownStripper.strip("[Document] spec.pdf"), "[Document] spec.pdf")
        XCTAssertEqual(PreviewMarkdownStripper.strip("[Pending question]"), "[Pending question]")
        XCTAssertEqual(PreviewMarkdownStripper.strip("[图片] sunset.png"), "[图片] sunset.png")
        XCTAssertEqual(PreviewMarkdownStripper.strip("[文档] spec.pdf"), "[文档] spec.pdf")
        XCTAssertEqual(PreviewMarkdownStripper.strip("[待回答]"), "[待回答]")

        // Hidden protocol tags stripped cleanly.
        XCTAssertEqual(PreviewMarkdownStripper.strip("<fairy_status>Thinking</fairy_status>Answer ready"), "Answer ready")

        // O(n) pathological stream with 100KB unpaired emphasis completes fast.
        let pathological = String(repeating: "*word ", count: 16_000)
        let start = CFAbsoluteTimeGetCurrent()
        let stripped = PreviewMarkdownStripper.strip(pathological)
        let elapsed = CFAbsoluteTimeGetCurrent() - start
        XCTAssertFalse(stripped.isEmpty)
        XCTAssertLessThan(elapsed, 1.0, "PreviewMarkdownStripper must run in linear O(n) time")
    }

    // MARK: - 3. Q4 Cross-Viewport Tall Bubble Hover Action Bar Clamping

    func testHoverActionBarClampsOutsideCrossViewportTallAssistantBubble() throws {
        let barSize = CGSize(width: 56, height: 26)
        let containerWidth: CGFloat = 760

        // Short bubble completely inside visible viewport -> aligned to bubble bottom edge, outside right.
        let shortBubble = CGRect(x: 30, y: 100, width: 520, height: 140)
        let visibleRect = CGRect(x: 0, y: 0, width: 760, height: 600)
        let shortLayout = try XCTUnwrap(
            HoverActionBarLayout.calculate(
                bubbleFrame: shortBubble,
                visibleRect: visibleRect,
                barSize: barSize,
                isUserMessage: false,
                containerWidth: containerWidth
            )
        )
        XCTAssertFalse(shortLayout.isClampedToViewport)
        XCTAssertEqual(shortLayout.origin.x, shortBubble.maxX + HoverActionBarLayout.horizontalGap)
        XCTAssertEqual(shortLayout.origin.y, shortBubble.maxY - barSize.height)

        // Tall assistant bubble spanning 1400pt across a 600pt viewport -> clamped to visible bottom edge, strictly OUTSIDE bubble.
        let tallBubble = CGRect(x: 30, y: 40, width: 540, height: 1400)
        let tallLayout = try XCTUnwrap(
            HoverActionBarLayout.calculate(
                bubbleFrame: tallBubble,
                visibleRect: visibleRect,
                barSize: barSize,
                isUserMessage: false,
                containerWidth: containerWidth
            )
        )
        XCTAssertTrue(tallLayout.isClampedToViewport)
        XCTAssertGreaterThanOrEqual(tallLayout.origin.x, tallBubble.maxX + HoverActionBarLayout.horizontalGap)
        let barRect = CGRect(origin: tallLayout.origin, size: barSize)
        XCTAssertFalse(barRect.intersects(tallBubble), "Hover action bar must NEVER overlap bubble text")
        XCTAssertEqual(tallLayout.origin.y, visibleRect.maxY - barSize.height - HoverActionBarLayout.viewportEdgePadding)

        // User bubble places action bar strictly to the LEFT outside bubble.
        let userBubble = CGRect(x: 240, y: 200, width: 480, height: 80)
        let userLayout = try XCTUnwrap(
            HoverActionBarLayout.calculate(
                bubbleFrame: userBubble,
                visibleRect: visibleRect,
                barSize: barSize,
                isUserMessage: true,
                containerWidth: containerWidth
            )
        )
        XCTAssertEqual(userLayout.origin.x, userBubble.minX - HoverActionBarLayout.horizontalGap - barSize.width)
        XCTAssertFalse(CGRect(origin: userLayout.origin, size: barSize).intersects(userBubble))
    }

    // MARK: - 4. MainWindowController Resident Close Protection & Window Chrome

    @MainActor
    func testMainWindowControllerResidentCloseProtectionAndGeometry() throws {
        let suite = "com.eloxt.fairy.tests.mainwin.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults),
            enableNetworkMonitor: false
        )
        let controller = MainWindowController(session: session, defaults: defaults)
        let window = try XCTUnwrap(controller.window)

        XCTAssertEqual(window.minSize, NSSize(width: 760, height: 600))
        XCTAssertEqual(window.tabbingMode, .disallowed)
        XCTAssertTrue(window.titlebarAppearsTransparent)
        XCTAssertEqual(window.titleVisibility, .hidden)
        XCTAssertFalse(window.isMovableByWindowBackground)
        XCTAssertTrue(window.styleMask.contains(.fullSizeContentView))

        // Resident close protection: clicking red traffic light hides window and returns false.
        let shouldClose = controller.windowShouldClose(window)
        XCTAssertFalse(shouldClose, "MainWindowController must intercept close and hide window instead of exiting")
        controller.tearDownWorkspace()
    }

    // MARK: - 5. P0-1 FairySplitView Top 32pt Three-Column Hit Testing

    @MainActor
    func testFairySplitViewTop32ptHitTestResolvesAllThreeColumnsWithoutDoubleConversion() {
        final class PassThroughView: NSView {
            override func hitTest(_ point: NSPoint) -> NSView? { nil }
        }

        let container = NSView(frame: NSRect(x: 0, y: 0, width: 1220, height: 760))
        let split = FairySplitView(frame: container.bounds)
        split.isVertical = true
        container.addSubview(split)

        let col0 = NSView(frame: NSRect(x: 0, y: 0, width: 268, height: 760))
        let col1 = NSView(frame: NSRect(x: 268, y: 0, width: 632, height: 760))
        let col2 = NSView(frame: NSRect(x: 900, y: 0, width: 320, height: 760))
        let passThroughOverlay = PassThroughView(frame: NSRect(x: 0, y: 0, width: 1220, height: 32))

        split.addSubview(col0)
        split.addSubview(col1)
        split.addSubview(col2)
        split.addSubview(passThroughOverlay)

        // Note: container is non-flipped while split is flipped; convert(point, from: superview) converts from container.
        // Test hitTest at local y = 16pt (inside top 32pt safe strip) across all 3 columns.
        let p0 = split.convert(NSPoint(x: 40, y: 16), to: container)
        let p1 = split.convert(NSPoint(x: 420, y: 16), to: container)
        let p2 = split.convert(NSPoint(x: 1050, y: 16), to: container)

        XCTAssertTrue(split.hitTest(p0) === col0, "Column 0 at origin.x = 0 must resolve cleanly at y = 16pt")
        XCTAssertTrue(split.hitTest(p1) === col1, "Column 1 at origin.x = 268 must resolve cleanly at y = 16pt")
        XCTAssertTrue(split.hitTest(p2) === col2, "Column 2 at origin.x = 900 must resolve cleanly at y = 16pt")
    }

    // MARK: - 6. P1-2 Q4 Hover Action Bar Deducts Top & Bottom Floating Insets

    func testHoverActionBarDeductsSafeTopAndBottomInsetsForTallBubble() throws {
        let barSize = CGSize(width: 56, height: 26)
        let visibleRect = CGRect(x: 0, y: 0, width: 760, height: 600)
        let tallBubble = CGRect(x: 30, y: 20, width: 540, height: 1200)

        let layout = try XCTUnwrap(
            HoverActionBarLayout.calculate(
                bubbleFrame: tallBubble,
                visibleRect: visibleRect,
                barSize: barSize,
                isUserMessage: false,
                containerWidth: 760,
                safeTopInset: 56,
                safeBottomInset: 116
            )
        )
        XCTAssertTrue(layout.isClampedToViewport)
        // Effective safe bottom is 600 - 116 = 484; clamped Y = 484 - 26 - 8 = 450.
        XCTAssertEqual(layout.origin.y, 450)
        XCTAssertLessThanOrEqual(layout.origin.y + barSize.height, 600 - 116)
    }

    // MARK: - 7. P1-6 AskUserQuestion Hotkey Guard & Active Card Ownership

    @MainActor
    func testAskUserQuestionHotkeyGuardChecksWindowModalFocusIMEAndSingleActiveOwner() {
        ActiveQuestionHotkeyRegistry.shared.resetForTesting()
        defer { ActiveQuestionHotkeyRegistry.shared.resetForTesting() }

        let mainWindow = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 600, height: 400),
            styleMask: [.titled],
            backing: .buffered,
            defer: false
        )
        let otherWindow = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 400, height: 300),
            styleMask: [.titled],
            backing: .buffered,
            defer: false
        )

        let card1 = UUID()
        let card2 = UUID()
        ActiveQuestionHotkeyRegistry.shared.register(token: card1, window: mainWindow)
        ActiveQuestionHotkeyRegistry.shared.register(token: card2, window: mainWindow)
        XCTAssertFalse(ActiveQuestionHotkeyRegistry.shared.isActiveOwner(token: card1, in: mainWindow))
        XCTAssertTrue(ActiveQuestionHotkeyRegistry.shared.isActiveOwner(token: card2, in: mainWindow))

        // Allowed when keyWindow matches, no modalWindow, no text input focus, and card is active owner.
        XCTAssertTrue(
            QuestionHotkeyGuard.shouldIntercept(
                modifierFlags: [],
                hostWindow: mainWindow,
                keyWindow: mainWindow,
                modalWindow: nil,
                isActiveCardOwner: true
            )
        )

        // Blocked when another window is key, modal window is open, modifier pressed, or not active owner.
        XCTAssertFalse(
            QuestionHotkeyGuard.shouldIntercept(
                modifierFlags: [],
                hostWindow: mainWindow,
                keyWindow: otherWindow,
                modalWindow: nil,
                isActiveCardOwner: true
            )
        )
        XCTAssertFalse(
            QuestionHotkeyGuard.shouldIntercept(
                modifierFlags: [],
                hostWindow: mainWindow,
                keyWindow: mainWindow,
                modalWindow: otherWindow,
                isActiveCardOwner: true
            )
        )
        XCTAssertFalse(
            QuestionHotkeyGuard.shouldIntercept(
                modifierFlags: [.command],
                hostWindow: mainWindow,
                keyWindow: mainWindow,
                modalWindow: nil,
                isActiveCardOwner: true
            )
        )
        XCTAssertFalse(
            QuestionHotkeyGuard.shouldIntercept(
                modifierFlags: [],
                hostWindow: mainWindow,
                keyWindow: mainWindow,
                modalWindow: nil,
                isActiveCardOwner: false
            )
        )

        // Blocked when host view is hidden or inside a hidden ancestor (R2-P2-3).
        XCTAssertFalse(
            QuestionHotkeyGuard.shouldIntercept(
                modifierFlags: [],
                hostWindow: mainWindow,
                keyWindow: mainWindow,
                modalWindow: nil,
                isActiveCardOwner: true,
                isHostHidden: true
            )
        )

        // R2-P2-3: Historical before_seq question mounted AFTER bottom latest pending card must NOT steal hotkeys.
        ActiveQuestionHotkeyRegistry.shared.resetForTesting()
        let latestCard = UUID()
        let olderHistoryCard = UUID()
        let liveStreamingCard = UUID()
        let tOld = Date(timeIntervalSince1970: 1_700_000_000)
        let tNew = Date(timeIntervalSince1970: 1_700_000_500)
        let tLive = Date(timeIntervalSince1970: 1_700_001_000)

        ActiveQuestionHotkeyRegistry.shared.register(token: latestCard, window: mainWindow, messageSeq: 42, timestamp: tNew)
        ActiveQuestionHotkeyRegistry.shared.register(token: olderHistoryCard, window: mainWindow, messageSeq: 10, timestamp: tOld)
        XCTAssertTrue(ActiveQuestionHotkeyRegistry.shared.isActiveOwner(token: latestCard, in: mainWindow))
        XCTAssertFalse(ActiveQuestionHotkeyRegistry.shared.isActiveOwner(token: olderHistoryCard, in: mainWindow))

        // Live streaming card (seq == 0, newer timestamp) also beats older persisted history card mounted after it.
        ActiveQuestionHotkeyRegistry.shared.resetForTesting()
        ActiveQuestionHotkeyRegistry.shared.register(token: liveStreamingCard, window: mainWindow, messageSeq: 0, timestamp: tLive)
        ActiveQuestionHotkeyRegistry.shared.register(token: olderHistoryCard, window: mainWindow, messageSeq: 10, timestamp: tOld)
        XCTAssertTrue(ActiveQuestionHotkeyRegistry.shared.isActiveOwner(token: liveStreamingCard, in: mainWindow))
        XCTAssertFalse(ActiveQuestionHotkeyRegistry.shared.isActiveOwner(token: olderHistoryCard, in: mainWindow))

        // Blocked when firstResponder is an NSTextView (e.g., Composer or Find field).
        let editor = FairyComposerTextView()
        mainWindow.contentView?.addSubview(editor)
        _ = mainWindow.makeFirstResponder(editor)
        XCTAssertFalse(
            QuestionHotkeyGuard.shouldIntercept(
                modifierFlags: [],
                hostWindow: mainWindow,
                keyWindow: mainWindow,
                modalWindow: nil,
                isActiveCardOwner: true
            )
        )
    }

    // MARK: - 8. P1-12 Admin Handoff SSO URL Assembly & 401 Refresh Retry + P2-9 Reorder / Default Bot Protection

    @MainActor
    func testAdminHandoffURLAssemblyReorderAndDefaultBotDeleteProtection() async throws {
        final class ShellMockTransport: HTTPTransport, @unchecked Sendable {
            private let lock = NSLock()
            private var _handler: @Sendable (HTTPRequest) async throws -> HTTPResponse
            private var _requests: [HTTPRequest] = []

            init(_ handler: @escaping @Sendable (HTTPRequest) async throws -> HTTPResponse) {
                self._handler = handler
            }

            var requests: [HTTPRequest] {
                lock.withLock { _requests }
            }

            func send(_ request: HTTPRequest) async throws -> HTTPResponse {
                lock.withLock { _requests.append(request) }
                let h = lock.withLock { _handler }
                return try await h(request)
            }

            func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
                try await send(request)
            }

            func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
                HTTPStreamResponse(statusCode: 200, headers: [:], chunks: AsyncThrowingStream { $0.finish() })
            }
        }

        let suite = "com.eloxt.fairy.tests.ws.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        let now = Date()
        let adminUser = UserDTO(
            id: "u-admin",
            email: "admin@fairy.test",
            nickname: "Admin",
            role: .admin,
            status: .active,
            tokenVersion: 1,
            createdAt: now,
            updatedAt: now
        )
        let defaultBot = BotDTO(
            id: "bot-default",
            userID: "u-admin",
            name: "Fairy",
            avatarIcon: "clover",
            avatarColor: "graphite",
            sortOrder: 0,
            pinnedOrder: 0,
            isPinned: true,
            isDefault: true,
            createdAt: now,
            updatedAt: now
        )
        let customBot = BotDTO(
            id: "bot-custom",
            userID: "u-admin",
            name: "Research",
            avatarIcon: "sparkle",
            avatarColor: "cobalt",
            sortOrder: 1,
            pinnedOrder: 1,
            isPinned: false,
            isDefault: false,
            createdAt: now,
            updatedAt: now
        )

        let authResp = AuthResponse(
            accessToken: "stale-admin-token",
            accessExpiresAt: now.addingTimeInterval(3600),
            refreshToken: "admin-refresh-token",
            refreshExpiresAt: now.addingTimeInterval(86400),
            user: adminUser
        )
        let refreshedAuthResp = AuthResponse(
            accessToken: "fresh-admin-token",
            accessExpiresAt: now.addingTimeInterval(3600),
            refreshToken: "admin-refresh-token-2",
            refreshExpiresAt: now.addingTimeInterval(86400),
            user: adminUser
        )
        let loginData = try FairyJSON.encoder.encode(APIResponse(data: authResp, error: nil))
        let refreshData = try FairyJSON.encoder.encode(APIResponse(data: refreshedAuthResp, error: nil))
        let reorderedBot = BotDTO(
            id: "bot-custom",
            userID: "u-admin",
            name: "Research",
            avatarIcon: "sparkle",
            avatarColor: "cobalt",
            sortOrder: 0,
            pinnedOrder: 0,
            isPinned: true,
            isDefault: false,
            createdAt: now,
            updatedAt: now
        )
        let reorderedDefaultBot = BotDTO(
            id: "bot-default",
            userID: "u-admin",
            name: "Fairy",
            avatarIcon: "clover",
            avatarColor: "graphite",
            sortOrder: 1,
            pinnedOrder: 1,
            isPinned: true,
            isDefault: true,
            createdAt: now,
            updatedAt: now
        )
        let organizeData = try FairyJSON.encoder.encode(
            APIResponse(data: OrganizeBotResponse(bot: reorderedBot, bots: [reorderedBot, reorderedDefaultBot]), error: nil)
        )
        let deletedData = try FairyJSON.encoder.encode(APIResponse(data: DeletedResponse(deleted: true), error: nil))

        let transport = ShellMockTransport { req in
            switch req.url.path {
            case "/v1/auth/login":
                return HTTPResponse(statusCode: 200, body: loginData)
            case "/v1/auth/refresh":
                return HTTPResponse(statusCode: 200, body: refreshData)
            case "/v1/auth/admin-handoff":
                if req.headers["Authorization"] == "Bearer stale-admin-token" {
                    return HTTPResponse(statusCode: 401)
                }
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"code":"one-time-sso-xyz","expires_in":30}}"#.utf8))
            case "/v1/admin/users":
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"users":[{"id":"u-p1","email":"p1@fairy.test","nickname":"P1","role":"user","status":"pending","token_version":1,"created_at":"2026-12-30T00:00:00Z","updated_at":"2026-12-30T00:00:00Z"}]}}"#.utf8))
            case "/v1/bots/bot-custom/organize":
                return HTTPResponse(statusCode: 200, body: organizeData)
            case "/v1/bots/bot-custom":
                return HTTPResponse(statusCode: 200, body: deletedData)
            default:
                return HTTPResponse(statusCode: 404)
            }
        }

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults),
            transport: transport,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        try await session.login(email: "admin@fairy.test", password: "password123")

        var openedURLs: [URL] = []
        let workspace = WorkspaceStore(
            session: session,
            defaults: defaults,
            externalURLOpener: { url in
                openedURLs.append(url)
                return true
            }
        )
        workspace.seedForPreviewOrTest(bots: [defaultBot, customBot], selectedBotID: defaultBot.id)

        // 1. Admin handoff transparently handles 401 refresh retry and opens exact /admin/sso#code=... URL.
        let url = try await workspace.openAdminConsole()
        XCTAssertEqual(url.absoluteString, "https://fairy.eloxt.cn/admin/sso#code=one-time-sso-xyz")
        XCTAssertEqual(openedURLs, [url])

        // 2. Pending admin user badge count queries via FairyAPIClient.
        await workspace.refreshPendingAdminUserCount()
        XCTAssertEqual(workspace.pendingAdminUserCount, 1)

        // 3. Drag-drop reorder updates pinned bots order.
        await workspace.reorderBot(customBot.id, isPinned: true, targetIndex: 0, orderedBotIDs: [customBot.id, defaultBot.id])
        XCTAssertEqual(workspace.pinnedBots.first?.id, customBot.id)

        // 4. Default Fairy bot is strictly protected from deletion.
        do {
            try await workspace.deleteBot(id: defaultBot.id)
            XCTFail("Deleting default bot must throw defaultBotProtected")
        } catch let apiError as FairyAPIError {
            if case .httpError(let status, let dto) = apiError {
                XCTAssertEqual(status, 403)
                XCTAssertEqual(dto?.code, .defaultBotProtected)
            } else {
                XCTFail("Unexpected error: \(apiError)")
            }
        }

        // 5. Non-default bot deletes cleanly.
        try await workspace.deleteBot(id: customBot.id)
        XCTAssertFalse(workspace.bots.contains(where: { $0.id == customBot.id }))
    }
}
