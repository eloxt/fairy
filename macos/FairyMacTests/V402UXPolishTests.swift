import AppKit
import FairyCore
@testable import Fairy
import SwiftUI
import XCTest

private actor V402MockTransport: HTTPTransport {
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

final class V402UXPolishTests: XCTestCase {
    @MainActor
    private final class ActiveKeyTestWindow: NSWindow {
        override var isKeyWindow: Bool { true }
        override var canBecomeKey: Bool { true }
    }

    @MainActor
    private func makeSession(
        language: FairyLanguagePreference = .en,
        transportHandler: (@Sendable (HTTPRequest) async throws -> HTTPResponse)? = nil
    ) -> (session: AppSessionController, defaults: UserDefaults, suite: String) {
        let suite = "com.eloxt.fairy.tests.v402.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        let l10n = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        l10n.setPreference(language)

        let transport: any HTTPTransport
        if let transportHandler {
            transport = V402MockTransport(handler: transportHandler)
        } else {
            transport = V402MockTransport { _ in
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
    private func pumpRunLoop(_ seconds: TimeInterval = 0.08) {
        RunLoop.main.run(until: Date().addingTimeInterval(seconds))
    }

    @MainActor
    private func settleAsyncUI(_ milliseconds: UInt64 = 350) async {
        try? await Task.sleep(nanoseconds: milliseconds * 1_000_000)
        await Task.yield()
    }

    // MARK: - Task 1: AuthGateWindowController Size Lock, Safe Area, Chrome Clearance & Disabled Contrast

    @MainActor
    func testTask1_AuthGateWindowLocks480x600ClearsSizingOptionsRestoresCollapsedAndContrast() throws {
        let (session, defaults, suite) = makeSession(language: .en)
        defer { defaults.removePersistentDomain(forName: suite) }

        let authWC = AuthGateWindowController(session: session)
        let window = try XCTUnwrap(authWC.window)

        XCTAssertTrue(authWC.hasEmptySizingOptionsForTesting, "AuthGate hostingController must clear sizingOptions")
        XCTAssertTrue(authWC.hasEmptySafeAreaRegionsForTesting, "AuthGate hostingController must clear safeAreaRegions")
        let initialContentSize = window.contentRect(forFrameRect: window.frame).size
        XCTAssertEqual(initialContentSize.width, 480, accuracy: 1.0)
        XCTAssertEqual(initialContentSize.height, 600, accuracy: 1.0)
        XCTAssertEqual(window.contentView?.bounds.width ?? 0, 480, accuracy: 1.0)
        XCTAssertEqual(window.contentView?.bounds.height ?? 0, 600, accuracy: 1.0)
        XCTAssertEqual(window.minSize, NSSize(width: 440, height: 520))
        XCTAssertEqual(window.maxSize, NSSize(width: 560, height: 720))

        // Verify AuthChromeControlsBar reserves >= 78pt leading traffic-light clearance at 44pt height
        // and aligns 26pt controls with standard macOS traffic-light vertical centerline (error <= 1pt).
        XCTAssertGreaterThanOrEqual(AuthChromeControlsBar.leadingTrafficLightClearance, 78)
        XCTAssertEqual(AuthChromeControlsBar.barHeight, 44)
        if let closeBtn = window.standardWindowButton(.closeButton) {
            let btnInWin = closeBtn.convert(closeBtn.bounds, to: nil)
            let trafficLightMidYFromTop = window.frame.height - btnInWin.midY
            let authControlMidY = AuthChromeControlsBar.controlRowTopOffset + AuthChromeControlsBar.controlHeight * 0.5
            let sidebarControlMidY = SidebarView.expandedTopBarButtonTopOffset + SidebarView.expandedTopBarButtonSize * 0.5
            XCTAssertLessThanOrEqual(abs(authControlMidY - trafficLightMidYFromTop), 1.0)
            XCTAssertLessThanOrEqual(abs(sidebarControlMidY - trafficLightMidYFromTop), 1.0)
        }

        // [P1-4] Verify native `.disabled(true)` + `.borderedProminent` keeps clear contrast
        // and reports AXEnabled == false whenever SwiftUI materializes accessibility elements.
        window.orderBack(nil)
        window.contentView?.layoutSubtreeIfNeeded()
        window.displayIfNeeded()
        pumpRunLoop(0.08)
        if let contentView = window.contentView {
            let signInTitle = session.languageCoordinator.localized("auth.sign_in.action")
            let matchingButtons = findAccessibilityElements(in: contentView) { element in
                (element.accessibilityRole() == .button)
                    && ((element.accessibilityLabel() == signInTitle) || (element.accessibilityTitle() == signInTitle))
            }
            for btn in matchingButtons {
                XCTAssertFalse(btn.isAccessibilityEnabled(), "Disabled primary Sign In button must report AXEnabled == false")
            }
        }
        // Verify native `.borderedProminent` button under `.fairyNativeAccentGuard()` renders cleanly
        // with zero system-blue leakage in Light mode.
        let prominentHost = NSHostingView(
            rootView: Button(action: {}) {
                Text("Sign In")
                    .foregroundStyle(FairyTheme.accentText)
                    .frame(maxWidth: .infinity)
            }
            .buttonStyle(.borderedProminent)
            .controlSize(.large)
            .fairyNativeAccentGuard()
            .frame(width: 240, height: 36)
        )
        prominentHost.frame = NSRect(x: 0, y: 0, width: 240, height: 36)
        prominentHost.appearance = NSAppearance(named: .aqua)
        prominentHost.layoutSubtreeIfNeeded()
        if let rep = prominentHost.bitmapImageRepForCachingDisplay(in: prominentHost.bounds) {
            prominentHost.cacheDisplay(in: prominentHost.bounds, to: rep)
            if let sampled = rep.colorAt(x: 12, y: 18)?.usingColorSpace(.sRGB) {
                let blueExcess = sampled.blueComponent - max(sampled.redComponent, sampled.greenComponent)
                XCTAssertLessThanOrEqual(blueExcess, 0.08, "Native .borderedProminent must stay monochrome with zero blue leak")
            }
        }

        // Simulate collapsed window below minSize -> presentWindow() must restore to 480x600 without foreground activation.
        window.minSize = NSSize(width: 120, height: 120)
        window.setContentSize(NSSize(width: 180, height: 220))
        XCTAssertLessThan(window.contentRect(forFrameRect: window.frame).width, AuthGateWindowController.minimumWindowSize.width)
        window.minSize = AuthGateWindowController.minimumWindowSize

        authWC.presentWindow()
        pumpRunLoop(0.05)
        let restoredContentSize = window.contentRect(forFrameRect: window.frame).size
        XCTAssertEqual(restoredContentSize.width, 480, accuracy: 1.0)
        XCTAssertEqual(restoredContentSize.height, 600, accuracy: 1.0)
        XCTAssertEqual(window.contentView?.bounds.width ?? 0, 480, accuracy: 1.0)
        XCTAssertEqual(window.contentView?.bounds.height ?? 0, 600, accuracy: 1.0)
        window.orderOut(nil)
        window.close()

        // [P1-7] Verify real rendered bitmap pixel contrast (>= 4.5:1 WCAG AA) for disabled Login primary CTA
        // (.buttonStyle(.borderedProminent) + .fairyProminentButtonLabel() + .disabled(true))
        // inside an active headless test window (`isKeyWindow == true`) in BOTH Light & Dark modes.
        for dark in [false, true] {
            let disabledButton = VStack {
                Button(action: {}) {
                    Text(session.languageCoordinator.localized("auth.sign_in.action"))
                        .font(FairyTheme.Typography.body14)
                        .fairyProminentButtonLabel()
                        .frame(maxWidth: .infinity)
                }
                .buttonStyle(.borderedProminent)
                .controlSize(.large)
                .tint(FairyTheme.disabledButtonBackground)
                .disabled(true)
                .frame(width: 240)
            }
            .frame(width: 280, height: 72)
            .background(FairyTheme.surfaceCanvas)
            .fairyNativeAccentGuard()

            let activeWin = ActiveKeyTestWindow(
                contentRect: NSRect(x: -2400, y: 200, width: 280, height: 72),
                styleMask: [.titled],
                backing: .buffered,
                defer: false
            )
            activeWin.isReleasedWhenClosed = false
            activeWin.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
            let host = NSHostingView(rootView: disabledButton)
            host.frame = NSRect(x: 0, y: 0, width: 280, height: 72)
            activeWin.contentView = host
            activeWin.orderBack(nil)
            host.layoutSubtreeIfNeeded()
            activeWin.displayIfNeeded()
            pumpRunLoop(0.08)

            let scale: CGFloat = 2.0
            let rep = try XCTUnwrap(
                NSBitmapImageRep(
                    bitmapDataPlanes: nil,
                    pixelsWide: Int(host.bounds.width * scale),
                    pixelsHigh: Int(host.bounds.height * scale),
                    bitsPerSample: 8,
                    samplesPerPixel: 4,
                    hasAlpha: true,
                    isPlanar: false,
                    colorSpaceName: .deviceRGB,
                    bytesPerRow: 0,
                    bitsPerPixel: 0
                )
            )
            rep.size = host.bounds.size
            host.cacheDisplay(in: host.bounds, to: rep)
            activeWin.orderOut(nil)
            activeWin.close()

            let midY = rep.pixelsHigh / 2
            var bezelLums: [Double] = []
            for y in (midY - 6)...(midY + 6) {
                for x in 68...96 {
                    if let c = rep.colorAt(x: x, y: y)?.usingColorSpace(.sRGB) {
                        bezelLums.append(relativeLuminance(of: c))
                    }
                }
            }
            bezelLums.sort()
            let bezelLum = bezelLums[bezelLums.count / 2]

            var glyphContrasts: [Double] = []
            for y in (midY - 14)...(midY + 14) {
                for x in (rep.pixelsWide / 2 - 120)...(rep.pixelsWide / 2 + 120) {
                    guard let c = rep.colorAt(x: x, y: y)?.usingColorSpace(.sRGB) else { continue }
                    let lum = relativeLuminance(of: c)
                    let ratio = (max(lum, bezelLum) + 0.05) / (min(lum, bezelLum) + 0.05)
                    if ratio > 1.2 {
                        glyphContrasts.append(ratio)
                    }
                }
            }
            XCTAssertGreaterThan(glyphContrasts.count, 16, "Disabled Login CTA must render visible glyph pixels")
            glyphContrasts.sort()
            let measuredRatio = glyphContrasts[min(glyphContrasts.count - 1, Int(Double(glyphContrasts.count) * 0.90))]
            XCTAssertGreaterThanOrEqual(
                measuredRatio,
                4.5,
                "Rendered \(dark ? "Dark" : "Light") disabled Login primary CTA contrast must be >= 4.5:1 (measured \(String(format: "%.2f", measuredRatio)):1)"
            )
        }
    }

    // MARK: - Task 2: Narrow Main Window Adaptive Inspector (Auto-Expand + Restore + 300pt Overlay Drawer + Esc)

    @MainActor
    func testTask2_NarrowMainWindowAutoExpandsRestoresFallsBackTo300ptDrawerAndDismissesViaScrimAndEsc() throws {
        let (session, defaults, suite) = makeSession(language: .en)
        defer { defaults.removePersistentDomain(forName: suite) }

        let now = Date()
        let bot = BotDTO(id: "b-main", userID: "u-1", name: "Design Critic", isPinned: true, isDefault: true, createdAt: now, updatedAt: now)
        let workspace = WorkspaceStore(session: session, defaults: defaults)
        workspace.seedForPreviewOrTest(bots: [bot], selectedBotID: bot.id)

        let mainWC = MainWindowController(session: session, workspaceStore: workspace, defaults: defaults)
        let window = try XCTUnwrap(mainWC.window)
        let splitVC = mainWC.splitViewController
        defer { mainWC.tearDownWorkspace() }

        // Start as a narrow 900x720 main window (< 1080pt).
        window.setFrame(NSRect(x: 100, y: 120, width: 900, height: 720), display: true)
        window.orderBack(nil)
        window.contentView?.layoutSubtreeIfNeeded()
        pumpRunLoop(0.08)

        XCTAssertEqual(splitVC.inspectorPresentationMode, .closed)
        XCTAssertTrue(splitVC.isInspectorItemCollapsedForTesting)

        // 1. Ample screen visibleFrame -> clicking top capsule / toggleInspector expands window rightward >= 1080pt.
        splitVC.screenVisibleFrameOverrideForTesting = CGRect(x: 0, y: 0, width: 1440, height: 900)
        splitVC.isFullScreenOverrideForTesting = false
        splitVC.toggleInspector()
        pumpRunLoop(0.12)

        guard case .splitExpanded(let savedFrame, let userResized) = splitVC.inspectorPresentationMode else {
            return XCTFail("Expected .splitExpanded mode, got \(splitVC.inspectorPresentationMode)")
        }
        XCTAssertEqual(savedFrame.width, 900, accuracy: 1.0)
        XCTAssertFalse(userResized)
        XCTAssertGreaterThanOrEqual(window.frame.width, 1080)
        XCTAssertFalse(splitVC.isInspectorItemCollapsedForTesting)
        XCTAssertFalse(splitVC.isOverlayDrawerVisibleForTesting)
        XCTAssertTrue(splitVC.inspectorViewController.view.isDescendant(of: splitVC.inlineSlotViewControllerForTesting.view))
        XCTAssertTrue(splitVC.inlineSlotViewControllerForTesting.view.isDescendant(of: splitVC.splitView))

        // Closing restores original 900pt width & origin.x.
        splitVC.toggleInspector()
        pumpRunLoop(0.12)
        XCTAssertEqual(splitVC.inspectorPresentationMode, .closed)
        XCTAssertEqual(window.frame.width, 900, accuracy: 1.0)
        XCTAssertEqual(window.frame.origin.x, 100, accuracy: 1.0)

        // 2. Constrained screen (cannot expand) -> opens 300pt right overlay drawer + translucent scrim while keeping center >= 424pt.
        splitVC.screenVisibleFrameOverrideForTesting = CGRect(x: 0, y: 0, width: 1000, height: 760)
        splitVC.toggleInspector()
        pumpRunLoop(0.12)

        XCTAssertEqual(splitVC.inspectorPresentationMode, .overlayDrawer)
        XCTAssertTrue(splitVC.isInspectorItemCollapsedForTesting, "Split item must stay collapsed in overlayDrawer mode")
        XCTAssertTrue(splitVC.isOverlayDrawerVisibleForTesting)
        XCTAssertTrue(splitVC.isOverlayScrimVisibleForTesting)
        XCTAssertEqual(splitVC.overlayDrawerFrameForTesting.width, 300, accuracy: 1.0)
        XCTAssertGreaterThanOrEqual(splitVC.chatPaneController.view.frame.width, MainSplitLayoutModel.centerMinWidth)
        // AppKit view tree safety: inlineSlotViewController.view remains attached to splitView even while Inspector moves to drawer.
        XCTAssertTrue(splitVC.inlineSlotViewControllerForTesting.view.isDescendant(of: splitVC.splitView))

        // Verify Esc key dismisses overlay drawer via cancelOperation(_:).
        window.cancelOperation(nil)
        pumpRunLoop(0.08)
        XCTAssertEqual(splitVC.inspectorPresentationMode, .closed)
        XCTAssertFalse(splitVC.isOverlayDrawerVisibleForTesting)
        XCTAssertFalse(splitVC.isOverlayScrimVisibleForTesting)

        // 3. Re-open overlay drawer via simulated full-screen, then dismiss by clicking scrim.
        splitVC.screenVisibleFrameOverrideForTesting = CGRect(x: 0, y: 0, width: 1440, height: 900)
        splitVC.isFullScreenOverrideForTesting = true
        splitVC.toggleInspector()
        pumpRunLoop(0.1)
        XCTAssertEqual(splitVC.inspectorPresentationMode, .overlayDrawer)
        XCTAssertTrue(splitVC.isOverlayScrimVisibleForTesting)

        // Appearance hot-switch refreshes scrim and drawer layers cleanly.
        window.appearance = NSAppearance(named: .darkAqua)
        splitVC.overlayScrimViewForTesting.viewDidChangeEffectiveAppearance()
        window.appearance = NSAppearance(named: .aqua)
        splitVC.overlayScrimViewForTesting.viewDidChangeEffectiveAppearance()

        let clickEvent = try XCTUnwrap(
            NSEvent.mouseEvent(
                with: .leftMouseDown,
                location: NSPoint(x: 100, y: 100),
                modifierFlags: [],
                timestamp: 0,
                windowNumber: window.windowNumber,
                context: nil,
                eventNumber: 0,
                clickCount: 1,
                pressure: 1.0
            )
        )
        splitVC.overlayScrimViewForTesting.mouseDown(with: clickEvent)
        pumpRunLoop(0.08)
        XCTAssertEqual(splitVC.inspectorPresentationMode, .closed)
        XCTAssertFalse(splitVC.isOverlayDrawerVisibleForTesting)

        // 4. Resize crossing 1080pt seamlessly transitions overlayDrawer <-> splitInline.
        splitVC.toggleInspector()
        pumpRunLoop(0.08)
        XCTAssertEqual(splitVC.inspectorPresentationMode, .overlayDrawer)

        splitVC.isFullScreenOverrideForTesting = false
        window.setFrame(NSRect(x: 100, y: 120, width: 1180, height: 720), display: true)
        splitVC.handleWindowDidResize(window.frame)
        pumpRunLoop(0.08)
        XCTAssertEqual(splitVC.inspectorPresentationMode, .splitInline)
        XCTAssertFalse(splitVC.isInspectorItemCollapsedForTesting)
        XCTAssertFalse(splitVC.isOverlayDrawerVisibleForTesting)

        window.setFrame(NSRect(x: 100, y: 120, width: 920, height: 720), display: true)
        splitVC.handleWindowDidResize(window.frame)
        pumpRunLoop(0.08)
        XCTAssertEqual(splitVC.inspectorPresentationMode, .overlayDrawer)
        XCTAssertTrue(splitVC.isInspectorItemCollapsedForTesting)
        XCTAssertTrue(splitVC.isOverlayDrawerVisibleForTesting)
    }

    // MARK: - Task 3 & Task 4: Pinned Grid Centered Chunk Geometry & Compact Sidebar Top Bar

    @MainActor
    func testTask3_Task4_PinnedBotChunkGeometryAndSidebarTopBarMetrics() {
        // 3-column breakpoint (>= 248pt, default 264pt): available = 264 - 20 = 244; tileW = floor((244 - 12) / 3) = 77.
        let threeColExpectedRows: [(Int, [Int])] = [
            (1, [1]),
            (2, [2]),
            (3, [3]),
            (4, [3, 1]),
            (5, [3, 2]),
        ]
        for (count, expectedRows) in threeColExpectedRows {
            let geo = SidebarPinnedGridGeometry.compute(sidebarWidth: 264, itemCount: count)
            XCTAssertEqual(geo.columns, 3)
            XCTAssertEqual(geo.avatarSize, 54)
            XCTAssertEqual(geo.tileWidth, 77)
            XCTAssertEqual(geo.rowCounts, expectedRows)
        }

        // 2-column breakpoint (< 248pt, min 240pt): available = 240 - 20 = 220; tileW = floor((220 - 6) / 2) = 107.
        let twoColExpectedRows: [(Int, [Int])] = [
            (1, [1]),
            (2, [2]),
            (3, [2, 1]),
            (4, [2, 2]),
            (5, [2, 2, 1]),
        ]
        for (count, expectedRows) in twoColExpectedRows {
            let geo = SidebarPinnedGridGeometry.compute(sidebarWidth: 240, itemCount: count)
            XCTAssertEqual(geo.columns, 2)
            XCTAssertEqual(geo.avatarSize, 58)
            XCTAssertEqual(geo.tileWidth, 107)
            XCTAssertEqual(geo.rowCounts, expectedRows)
        }

        // Task 4 top-bar metrics: merged 44pt expanded bar with 78pt clearance, 38pt narrow rail safe area,
        // and sidebarTopSafeArea preserved at 44pt for Settings alignment.
        XCTAssertEqual(MainSplitLayoutModel.sidebarTopSafeArea, 44)
        XCTAssertEqual(SidebarView.expandedTopBarHeight, 44)
        XCTAssertEqual(SidebarView.expandedTopBarLeadingClearance, 78)
        XCTAssertEqual(SidebarView.narrowRailTopSafeArea, 38)
    }

    // MARK: - Task 5: Single-Line 48pt r24 Pill Composer Geometry, Counter, Multiline, Dark Mode & Bilingual

    @MainActor
    func testTask5_SingleLinePillComposerGeometryAlignmentCounterMultilineAndThemes() {
        let (session, defaults, suite) = makeSession(language: .en)
        defer { defaults.removePersistentDomain(forName: suite) }

        let window = NSWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 720, height: 260),
            styleMask: [.titled, .closable],
            backing: .buffered,
            defer: false
        )
        window.isReleasedWhenClosed = false
        defer { window.close() }

        let composer = ComposerContainerView(session: session)
        composer.frame = NSRect(x: 0, y: 0, width: 720, height: 180)
        window.contentView = composer

        // 1. Default empty pill state: dockH == 48, totalH == 62, cornerRadius == 24, 32x32 buttons, midY aligned <= 1pt.
        composer.appearance = NSAppearance(named: .aqua)
        composer.updateState(draft: "", quotedMessage: nil, attachments: [], isStreaming: false, botName: "Grok Bot")
        composer.layoutSubtreeIfNeeded()

        let dock = composer.dockSurfaceForTesting
        let attachBtn = composer.attachButtonForTesting
        let textScroll = composer.textScrollViewForTesting
        let sendBtn = composer.sendOrStopButtonForTesting
        let counter = composer.counterLabelForTesting

        XCTAssertEqual(dock.frame.height, 48, accuracy: 0.5)
        XCTAssertEqual(composer.currentTotalHeight, 62, accuracy: 0.5)
        XCTAssertEqual(composer.currentCornerRadiusForTesting, 24, accuracy: 0.5)
        XCTAssertEqual(dock.layer?.cornerRadius ?? 0, 24, accuracy: 0.5)
        XCTAssertEqual(attachBtn.frame.size, NSSize(width: 32, height: 32))
        XCTAssertEqual(sendBtn.frame.size, NSSize(width: 32, height: 32))
        XCTAssertEqual(attachBtn.frame.minX, 8, accuracy: 0.5)
        XCTAssertEqual(textScroll.frame.minX, 48, accuracy: 0.5)
        XCTAssertTrue(counter.isHidden)
        XCTAssertFalse(sendBtn.isEnabled)
        // [P1-2] Prevent AppKit double-dimming on disabled circular buttons so WCAG AA contrast holds.
        XCTAssertEqual((sendBtn.cell as? NSButtonCell)?.imageDimsWhenDisabled, false)
        XCTAssertEqual((attachBtn.cell as? NSButtonCell)?.imageDimsWhenDisabled, false)
        XCTAssertGreaterThanOrEqual(
            wcagContrastRatio(
                foreground: FairyTheme.disabledButtonForegroundNS,
                background: FairyTheme.disabledButtonBackgroundNS,
                dark: false
            ),
            4.5
        )
        XCTAssertGreaterThanOrEqual(
            wcagContrastRatio(
                foreground: FairyTheme.disabledButtonForegroundNS,
                background: FairyTheme.disabledButtonBackgroundNS,
                dark: true
            ),
            4.5
        )

        // Single-line vertical centering: attachBtn, textScroll, placeholder draw rect, and sendBtn midY all within <= 1pt.
        XCTAssertLessThanOrEqual(abs(attachBtn.frame.midY - textScroll.frame.midY), 1.0)
        XCTAssertLessThanOrEqual(abs(sendBtn.frame.midY - textScroll.frame.midY), 1.0)
        let placeholderRect = composer.textView.placeholderDrawRect()
        XCTAssertLessThanOrEqual(abs(placeholderRect.midY - (FairyComposerTextView.minimumHeight * 0.5)), 1.0)
        XCTAssertLessThanOrEqual(attachBtn.frame.maxX, textScroll.frame.minX)
        XCTAssertLessThanOrEqual(textScroll.frame.maxX, sendBtn.frame.minX)

        // 2. Long draft (>= 350 chars & > 1000 chars): counter appears left of Send without overlap and NEVER blocks send.
        let longDraft = String(repeating: "a", count: 1050)
        composer.updateState(draft: longDraft, quotedMessage: nil, attachments: [], isStreaming: false, botName: "Grok Bot")
        composer.layoutSubtreeIfNeeded()

        XCTAssertFalse(counter.isHidden)
        XCTAssertEqual(counter.stringValue, "1050")
        XCTAssertTrue(sendBtn.isEnabled, "Long messages > 1000 chars must never be artificially blocked")
        XCTAssertLessThanOrEqual(textScroll.frame.maxX, counter.frame.minX)
        XCTAssertLessThanOrEqual(counter.frame.maxX, sendBtn.frame.minX)
        XCTAssertLessThanOrEqual(abs(counter.frame.midY - sendBtn.frame.midY), 1.5)
        XCTAssertEqual(composer.currentCornerRadiusForTesting, 20, accuracy: 0.5)

        // 3. Multi-line + Quote + Attachment: r = 20, buttons remain anchored to bottom edge, accessory strictly above text.
        let now = Date()
        let quote = MessageDTO(
            id: "q-v402",
            botID: "b-1",
            userID: "u-1",
            seq: 1,
            role: .assistant,
            content: "Please check this draft.",
            status: .completed,
            createdAt: now,
            updatedAt: now
        )
        let att = PendingAttachmentItem(
            filename: "spec.pdf",
            mimeType: "application/pdf",
            isImage: false,
            uploadedDTO: AttachmentDTO(
                id: "att-v402",
                botID: "b-1",
                kind: .document,
                filename: "spec.pdf",
                mimeType: "application/pdf",
                sizeBytes: 2048,
                contentURL: "/v1/files/att-v402"
            ),
            isUploading: false
        )
        composer.updateState(
            draft: "Line 1\nLine 2\nLine 3",
            quotedMessage: quote,
            attachments: [att],
            isStreaming: false,
            botName: "Grok Bot"
        )
        composer.layoutSubtreeIfNeeded()

        XCTAssertEqual(composer.currentCornerRadiusForTesting, 20, accuracy: 0.5)
        XCTAssertNotNil(composer.accessoryHostForTesting)
        if let acc = composer.accessoryHostForTesting {
            XCTAssertLessThanOrEqual(acc.frame.maxY, textScroll.frame.minY)
        }
        XCTAssertEqual(attachBtn.frame.maxY, dock.frame.height - 8, accuracy: 0.5)
        XCTAssertEqual(sendBtn.frame.maxY, dock.frame.height - 8, accuracy: 0.5)

        // 4. Appearance & bilingual hot-switch refresh tooltips, accessibility labels, and disabled tokens.
        composer.updateState(draft: "", quotedMessage: nil, attachments: [], isStreaming: false, botName: "Design Critic")
        let enAttachTip = attachBtn.toolTip
        let enSendTip = sendBtn.toolTip
        session.languageCoordinator.setPreference(.zhCN)
        composer.updateState(draft: "", quotedMessage: nil, attachments: [], isStreaming: false, botName: "设计评审")
        XCTAssertNotEqual(attachBtn.toolTip, enAttachTip)
        XCTAssertNotEqual(sendBtn.toolTip, enSendTip)
        XCTAssertEqual(composer.textView.placeholderText, "给 设计评审 发消息...")

        composer.appearance = NSAppearance(named: .darkAqua)
        composer.viewDidChangeEffectiveAppearance()
        XCTAssertEqual(
            FairyTheme.hexString(of: sendBtn.contentTintColor ?? .clear, dark: true),
            FairyTheme.hexString(of: FairyTheme.disabledButtonForegroundNS, dark: true)
        )
    }

    // MARK: - R2 Regressions: P1-1, P1-3, P2-2..P2-6

    @MainActor
    func testR2_P1_1_NarrowWindowAutoExpandClosePreservesSidebarAndUserDefaultsAcross760_820_900() throws {
        for initialWidth: CGFloat in [760, 820, 900] {
            let (session, defaults, suite) = makeSession(language: .en)
            defer { defaults.removePersistentDomain(forName: suite) }

            let now = Date()
            let bot = BotDTO(id: "b-p11", userID: "u-1", name: "Fairy", isPinned: true, isDefault: true, createdAt: now, updatedAt: now)
            let workspace = WorkspaceStore(session: session, defaults: defaults)
            workspace.seedForPreviewOrTest(bots: [bot], selectedBotID: bot.id)

            let mainWC = MainWindowController(session: session, workspaceStore: workspace, defaults: defaults)
            let window = try XCTUnwrap(mainWC.window)
            let splitVC = mainWC.splitViewController
            defer { mainWC.tearDownWorkspace() }

            window.setFrame(NSRect(x: 80, y: 120, width: initialWidth, height: 720), display: true)
            window.orderBack(nil)
            window.contentView?.layoutSubtreeIfNeeded()
            pumpRunLoop(0.08)

            let initialSidebarW = splitVC.layoutModel.sidebarWidth
            XCTAssertEqual(initialSidebarW, MainSplitLayoutModel.sidebarDefaultWidth, accuracy: 1.0)
            XCTAssertFalse(splitVC.layoutModel.isSidebarNarrow)

            // 1. Open Inspector on narrow window with ample screen -> expands rightward without corrupting sidebar.
            splitVC.screenVisibleFrameOverrideForTesting = CGRect(x: 0, y: 0, width: 1440, height: 900)
            splitVC.isFullScreenOverrideForTesting = false
            splitVC.toggleInspector()
            pumpRunLoop(0.08)

            XCTAssertGreaterThanOrEqual(window.frame.width, 1080, "Width \(initialWidth) must expand >= 1080pt")
            XCTAssertEqual(splitVC.sidebarViewController.view.frame.width, initialSidebarW, accuracy: 1.5)
            XCTAssertFalse(splitVC.layoutModel.isSidebarNarrow)

            // 2. Close Inspector -> collapses split item FIRST then restores saved width, preserving sidebar >= 240pt & UserDefaults.
            splitVC.toggleInspector()
            pumpRunLoop(0.08)

            XCTAssertEqual(splitVC.inspectorPresentationMode, .closed)
            XCTAssertEqual(window.frame.width, initialWidth, accuracy: 1.5, "Window width must restore to \(initialWidth)")
            XCTAssertEqual(window.frame.origin.x, 80, accuracy: 1.5)
            XCTAssertGreaterThanOrEqual(splitVC.sidebarViewController.view.frame.width, MainSplitLayoutModel.sidebarMinExpandedWidth)
            XCTAssertEqual(splitVC.sidebarViewController.view.frame.width, initialSidebarW, accuracy: 1.5)
            XCTAssertEqual(splitVC.layoutModel.sidebarWidth, initialSidebarW, accuracy: 1.0)
            XCTAssertFalse(splitVC.layoutModel.isSidebarNarrow)
            XCTAssertEqual(splitVC.layoutModel.inspectorWidth, MainSplitLayoutModel.inspectorDefaultWidth, accuracy: 1.0)
            XCTAssertEqual(defaults.double(forKey: "com.eloxt.fairy.split.sidebarWidth"), Double(initialSidebarW), accuracy: 1.0)
            XCTAssertFalse(defaults.bool(forKey: "com.eloxt.fairy.split.sidebarNarrow"))
            XCTAssertEqual(defaults.double(forKey: "com.eloxt.fairy.split.inspectorWidth"), Double(MainSplitLayoutModel.inspectorDefaultWidth), accuracy: 1.0)
            XCTAssertTrue(defaults.bool(forKey: "com.eloxt.fairy.split.inspectorCollapsed"))

            // 3. Re-open under constrained screen -> enters 300pt overlay drawer while sidebar remains >= 240pt.
            splitVC.screenVisibleFrameOverrideForTesting = CGRect(x: 0, y: 0, width: 980, height: 760)
            splitVC.toggleInspector()
            pumpRunLoop(0.08)
            XCTAssertEqual(splitVC.inspectorPresentationMode, .overlayDrawer)
            XCTAssertEqual(splitVC.overlayDrawerFrameForTesting.width, 300, accuracy: 1.0)
            XCTAssertGreaterThanOrEqual(splitVC.sidebarViewController.view.frame.width, MainSplitLayoutModel.sidebarMinExpandedWidth)
            XCTAssertEqual(splitVC.sidebarViewController.view.frame.width, initialSidebarW, accuracy: 1.5)
        }
    }

    @MainActor
    func testR2_P1_3_PopoutOverlayDrawerToSplitInlineClearsHostedViewAndKeepsInspectorRightOfChat() throws {
        let (session, defaults, suite) = makeSession(language: .en)
        defer { defaults.removePersistentDomain(forName: suite) }

        let now = Date()
        let bot = BotDTO(id: "b-pop", userID: "u-1", name: "Popout Critic", isPinned: true, isDefault: true, createdAt: now, updatedAt: now)
        let workspace = WorkspaceStore(session: session, defaults: defaults)
        workspace.seedForPreviewOrTest(bots: [bot], selectedBotID: bot.id)

        let popoutWC = PopoutBotWindowController(
            botID: bot.id,
            session: session,
            workspaceStore: workspace,
            initialFrame: CGRect(x: 100, y: 120, width: 760, height: 680)
        )
        let window = try XCTUnwrap(popoutWC.window)
        defer {
            window.orderOut(nil)
            window.close()
        }
        window.orderBack(nil)
        pumpRunLoop(0.06)

        // Open under constrained screen -> .overlayDrawer hosted inside overlayDrawerContainer.
        popoutWC.setInspectorOpen(true, screenVisibleFrameOverride: CGRect(x: 0, y: 0, width: 860, height: 720))
        pumpRunLoop(0.06)
        XCTAssertEqual(popoutWC.inspectorLayoutModel.mode, .overlayDrawer)
        XCTAssertTrue(popoutWC.inspectorViewController.view.superview === popoutWC.overlayDrawerContainerForTesting)

        // Widen popout >= 820pt -> transitions to .splitInline, clears overlay hostedView, and keeps Inspector strictly right of chat.
        window.setFrame(NSRect(x: 100, y: 120, width: 1040, height: 680), display: true)
        popoutWC.windowDidResize(Notification(name: NSWindow.didResizeNotification, object: window))
        popoutWC.contentRootViewForTesting.layoutSubtreeIfNeeded()
        popoutWC.overlayDrawerContainerForTesting.layoutSubtreeIfNeeded()
        pumpRunLoop(0.06)

        XCTAssertEqual(popoutWC.inspectorLayoutModel.mode, .splitInline)
        XCTAssertTrue(popoutWC.inspectorViewController.view.superview !== popoutWC.overlayDrawerContainerForTesting)
        XCTAssertTrue(popoutWC.inspectorViewController.view.superview === popoutWC.contentRootViewForTesting)
        XCTAssertGreaterThanOrEqual(
            popoutWC.inspectorViewController.view.frame.minX,
            popoutWC.chatPaneController.view.frame.maxX - 1.0,
            "Inline Inspector must never jump over the left chat area after drawer layout"
        )
    }

    @MainActor
    func testR2_P2_StateMachineBoundariesOverlayBlockingFocusEvictionAndAccessibility() throws {
        // [P2-4 #3] requiredWidth accounts for two 0.5pt split dividers (+1.0pt).
        var model = MainSplitLayoutModel(sidebarWidth: 340, isSidebarNarrow: false, inspectorWidth: 320, isInspectorCollapsed: true)
        let needed = 340 + MainSplitLayoutModel.centerMinWidth + 320 + 1.0 // 1085pt
        let decision = model.openInspector(
            currentFrame: CGRect(x: 100, y: 100, width: 760, height: 720),
            screenVisibleFrame: CGRect(x: 0, y: 0, width: 1440, height: 900)
        )
        XCTAssertEqual(decision.targetWindowFrame.width, needed, accuracy: 0.5)

        // [P2-4 #2] Height-only resize while .splitExpanded must NOT mark userResized = true.
        _ = model.handleWindowResize(newFrame: CGRect(x: 100, y: 100, width: needed, height: 820), isProgrammatic: false)
        guard case .splitExpanded(_, let afterHeightDrag) = model.inspectorPresentationMode else {
            return XCTFail("Expected .splitExpanded after height-only resize")
        }
        XCTAssertFalse(afterHeightDrag, "Height-only drag must not mark userResized = true")

        // Width resize (> 1pt) DOES mark userResized = true.
        _ = model.handleWindowResize(newFrame: CGRect(x: 100, y: 100, width: needed + 40, height: 820), isProgrammatic: false)
        guard case .splitExpanded(_, let afterWidthDrag) = model.inspectorPresentationMode else {
            return XCTFail("Expected .splitExpanded after width resize")
        }
        XCTAssertTrue(afterWidthDrag, "Width drag must mark userResized = true")

        // Full AppKit controller verification for P2-2, P2-3, P2-4 (#1/#4), P2-5, P2-6.
        let (session, defaults, suite) = makeSession(language: .en)
        defer { defaults.removePersistentDomain(forName: suite) }

        let now = Date()
        let bot = BotDTO(id: "b-p2", userID: "u-1", name: "Fairy", isPinned: true, isDefault: true, createdAt: now, updatedAt: now)
        let workspace = WorkspaceStore(session: session, defaults: defaults)
        workspace.seedForPreviewOrTest(bots: [bot], selectedBotID: bot.id)

        let mainWC = MainWindowController(session: session, workspaceStore: workspace, defaults: defaults)
        let window = try XCTUnwrap(mainWC.window)
        let splitVC = mainWC.splitViewController
        defer { mainWC.tearDownWorkspace() }

        window.setFrame(NSRect(x: 80, y: 120, width: 900, height: 720), display: true)
        window.orderBack(nil)
        window.contentView?.layoutSubtreeIfNeeded()
        pumpRunLoop(0.06)

        // [P2-4 #1] Simulate OS tiling / Stage Manager clamping window width below 1079pt -> auto-fallback to .overlayDrawer.
        splitVC.windowFrameApplierOverrideForTesting = { win, requested in
            var clamped = requested
            clamped.size.width = min(requested.width, 960)
            win.setFrame(clamped, display: true, animate: false)
        }
        splitVC.screenVisibleFrameOverrideForTesting = CGRect(x: 0, y: 0, width: 1440, height: 900)
        splitVC.isFullScreenOverrideForTesting = false
        // Focus underlying composer before opening drawer to test P2-5 focus eviction.
        window.makeFirstResponder(splitVC.chatPaneController.composerView.textView)
        splitVC.toggleInspector()
        pumpRunLoop(0.08)
        splitVC.windowFrameApplierOverrideForTesting = nil

        XCTAssertEqual(splitVC.inspectorPresentationMode, .overlayDrawer, "Clamped expansion < 1079pt must fall back to .overlayDrawer")
        XCTAssertTrue(splitVC.isSplitViewOverlayActiveForTesting)
        // [P2-5] First responder must have moved out of obscured composer textView.
        XCTAssertFalse(window.firstResponder === splitVC.chatPaneController.composerView.textView)

        // [P2-3] Hit-testing splitView at sidebar divider position routes to scrim (blocking divider drag).
        let dividerPoint = NSPoint(x: splitVC.sidebarViewController.view.frame.maxX, y: 200)
        let hitView = splitVC.splitView.hitTest(splitVC.splitView.convert(dividerPoint, to: splitVC.splitView.superview))
        XCTAssertTrue(hitView === splitVC.overlayScrimViewForTesting)

        // [P2-6] Scrim exposes button accessibility role and dismisses via accessibilityPerformPress().
        XCTAssertTrue(splitVC.overlayScrimViewForTesting.isAccessibilityElement())
        XCTAssertEqual(splitVC.overlayScrimViewForTesting.accessibilityRole(), .button)
        XCTAssertFalse((splitVC.overlayScrimViewForTesting.accessibilityLabel() ?? "").isEmpty)
        XCTAssertTrue(splitVC.overlayScrimViewForTesting.accessibilityPerformPress())
        pumpRunLoop(0.06)
        XCTAssertEqual(splitVC.inspectorPresentationMode, .closed)
        XCTAssertFalse(splitVC.isSplitViewOverlayActiveForTesting)

        // [P2-4 #4] Crossing 1080pt while open persists collapsed state to UserDefaults.
        splitVC.screenVisibleFrameOverrideForTesting = CGRect(x: 0, y: 0, width: 980, height: 760)
        splitVC.toggleInspector()
        pumpRunLoop(0.06)
        XCTAssertEqual(splitVC.inspectorPresentationMode, .overlayDrawer)
        XCTAssertTrue(defaults.bool(forKey: "com.eloxt.fairy.split.inspectorCollapsed"))

        window.setFrame(NSRect(x: 80, y: 120, width: 1180, height: 720), display: true)
        splitVC.handleWindowDidResize(window.frame)
        pumpRunLoop(0.06)
        XCTAssertEqual(splitVC.inspectorPresentationMode, .splitInline)
        XCTAssertFalse(defaults.bool(forKey: "com.eloxt.fairy.split.inspectorCollapsed"))
    }

    // MARK: - Background Non-Intrusive @2x Visual Proof Capture (9 PNGs, Always-On Window Assertions, Zero Activation)

    @MainActor
    func testCaptureV402VisualProofScreenshotsIfRequested() async throws {
        let env = ProcessInfo.processInfo.environment
        let rawDir = env["FAIRY_CAPTURE_V402_DIR"] ?? env["TEST_RUNNER_FAIRY_CAPTURE_V402_DIR"]
        let outputDir = rawDir?.trimmingCharacters(in: .whitespacesAndNewlines)
        let dirURL: URL? = (outputDir?.isEmpty == false) ? URL(fileURLWithPath: outputDir!, isDirectory: true) : nil
        if let dirURL {
            try FileManager.default.createDirectory(at: dirURL, withIntermediateDirectories: true)
        }
        let settleMs: UInt64 = dirURL != nil ? 450 : 40

        let now = Date()
        let loginData = try FairyJSON.encoder.encode(
            APIResponse(
                data: AuthResponse(
                    accessToken: "acc-v402",
                    accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-v402",
                    refreshExpiresAt: now.addingTimeInterval(86400),
                    user: UserDTO(
                        id: "u-v402",
                        email: "v402@fairy.test",
                        nickname: "Zane",
                        role: .user,
                        status: .active,
                        tokenVersion: 1,
                        createdAt: now,
                        updatedAt: now
                    )
                ),
                error: nil
            )
        )

        let (session, defaults, suite) = makeSession(language: .en) { req in
            if req.url.path == "/v1/auth/login" {
                return HTTPResponse(statusCode: 200, body: loginData)
            }
            if req.url.path.hasSuffix("/connectors") {
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"bot_id":"bot-design","connectors":[]}}"#.utf8))
            }
            if req.url.path.hasSuffix("/mcp-servers") {
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"bot_id":"bot-design","personal_policy":{"allow_personal_mcp":true,"max_per_user":10},"total_personal_count":0,"servers":[]}}"#.utf8))
            }
            if req.url.path.contains("/memories") {
                let memoriesJSON = """
                {
                  "data": {
                    "scope": "bot",
                    "bot_id": "bot-fairy",
                    "memories": [
                      {
                        "id": "mem-1",
                        "user_id": "u-v402",
                        "bot_id": "bot-fairy",
                        "scope": "bot",
                        "tier": "hot",
                        "status": "active",
                        "content": "Prefer concise macOS HIG geometry and crisp monochrome visual contrast.",
                        "source": "explicit",
                        "is_pinned": true,
                        "version": 1,
                        "content_hash": "hash-1",
                        "token_estimate": 16,
                        "created_at": "2026-12-30T08:00:00Z",
                        "updated_at": "2026-12-30T08:00:00Z"
                      },
                      {
                        "id": "mem-2",
                        "user_id": "u-v402",
                        "bot_id": "bot-fairy",
                        "scope": "bot",
                        "tier": "hot",
                        "status": "active",
                        "content": "Single-line composer capsule defaults to 48pt height with 24pt corner radius.",
                        "source": "auto",
                        "is_pinned": false,
                        "version": 1,
                        "content_hash": "hash-2",
                        "token_estimate": 15,
                        "created_at": "2026-12-30T09:00:00Z",
                        "updated_at": "2026-12-30T09:00:00Z"
                      }
                    ],
                    "budget": {
                      "used_tokens": 31,
                      "max_tokens": 4000,
                      "soft_max_tokens": 3200,
                      "used_count": 2,
                      "max_count": 100,
                      "soft_max_count": 80,
                      "usage_ratio": 0.02,
                      "warning": false,
                      "in_soft_buffer": false,
                      "auto_extract_paused": false
                    }
                  }
                }
                """
                return HTTPResponse(statusCode: 200, body: Data(memoriesJSON.utf8))
            }
            if req.url.path.contains("/schedules") {
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"schedules":[]}}"#.utf8))
            }
            return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }
        defer { defaults.removePersistentDomain(forName: suite) }

        // 01: Login window Light (480x600, full form, crisp disabled Sign In, zero traffic-light collision).
        let loginWC = AuthGateWindowController(session: session, initialLoginMode: .login)
        let loginWin = try XCTUnwrap(loginWC.window)
        loginWin.setFrameOrigin(NSPoint(x: 120, y: 180))
        loginWin.appearance = NSAppearance(named: .aqua)
        loginWin.orderBack(nil)
        await settleAsyncUI(settleMs)
        XCTAssertEqual(loginWin.contentRect(forFrameRect: loginWin.frame).size.width, 480, accuracy: 1.0)
        XCTAssertEqual(loginWin.contentRect(forFrameRect: loginWin.frame).size.height, 600, accuracy: 1.0)
        if let dirURL {
            try captureWindow(loginWin, to: dirURL.appendingPathComponent("01-login-window-light.png"))
        }
        loginWin.orderOut(nil)
        loginWin.close()

        // 02: Register window Dark (480x600, Back button >= 78pt clearing traffic lights).
        let registerWC = AuthGateWindowController(session: session, initialLoginMode: .register)
        let registerWin = try XCTUnwrap(registerWC.window)
        registerWin.setFrameOrigin(NSPoint(x: 140, y: 180))
        registerWin.appearance = NSAppearance(named: .darkAqua)
        registerWin.orderBack(nil)
        await settleAsyncUI(settleMs)
        XCTAssertEqual(registerWin.contentRect(forFrameRect: registerWin.frame).size.width, 480, accuracy: 1.0)
        XCTAssertEqual(registerWin.contentRect(forFrameRect: registerWin.frame).size.height, 600, accuracy: 1.0)
        if let dirURL {
            try captureWindow(registerWin, to: dirURL.appendingPathComponent("02-login-window-register-dark.png"))
        }
        registerWin.orderOut(nil)
        registerWin.close()

        // Authenticate session for main workspace captures.
        try await session.login(email: "v402@fairy.test", password: "password123")

        let botFairy = BotDTO(
            id: "bot-fairy",
            userID: "u-v402",
            name: "Fairy",
            avatarIcon: "clover",
            avatarColor: "graphite",
            sortOrder: 0,
            pinnedOrder: 0,
            isPinned: true,
            isDefault: true,
            lastMessageAt: now,
            lastMessagePreview: "V4.0.2 single-line pill composer is live.",
            unreadCount: 0,
            createdAt: now.addingTimeInterval(-3600),
            updatedAt: now
        )
        let botDesign = BotDTO(
            id: "bot-design",
            userID: "u-v402",
            name: "Design Critic",
            avatarIcon: "diamond",
            avatarColor: "cobalt",
            sortOrder: 1,
            pinnedOrder: 1,
            isPinned: false,
            isDefault: false,
            lastMessageAt: now.addingTimeInterval(-120),
            lastMessagePreview: "Top bar & centered pinned tiles look crisp.",
            unreadCount: 2,
            createdAt: now.addingTimeInterval(-7200),
            updatedAt: now.addingTimeInterval(-120)
        )
        let botOps = BotDTO(
            id: "bot-ops",
            userID: "u-v402",
            name: "Logistics Ops",
            avatarIcon: "cloud",
            avatarColor: "sage",
            sortOrder: 2,
            pinnedOrder: 2,
            isPinned: false,
            isDefault: false,
            lastMessageAt: now.addingTimeInterval(-600),
            lastMessagePreview: "Shanghai manifest route verified.",
            unreadCount: 0,
            createdAt: now.addingTimeInterval(-9000),
            updatedAt: now.addingTimeInterval(-600)
        )

        let workspace = WorkspaceStore(session: session, defaults: defaults)
        workspace.seedForPreviewOrTest(bots: [botFairy, botDesign, botOps], selectedBotID: botFairy.id)

        let seedConversation: (String) -> [MessageDTO] = { botID in
            let msgs: [MessageDTO] = [
                MessageDTO(
                    id: "m-u-\(botID)",
                    botID: botID,
                    userID: "u-v402",
                    seq: 1,
                    role: .user,
                    content: "Can you review the V4.0.2 macOS pill composer and sidebar spacing?",
                    status: .completed,
                    createdAt: now.addingTimeInterval(-180),
                    updatedAt: now.addingTimeInterval(-180)
                ),
                MessageDTO(
                    id: "m-a-\(botID)",
                    botID: botID,
                    userID: "u-v402",
                    seq: 2,
                    role: .assistant,
                    content: """
                    Everything aligns tightly now:
                    - The sidebar search and new-assistant buttons sit cleanly inside the `44pt` traffic-light row.
                    - Pinned bots center horizontally for 1, 2, or partial rows.
                    - The bottom composer renders as a crisp `48pt r24` single-line pill.
                    """,
                    status: .completed,
                    createdAt: now.addingTimeInterval(-120),
                    updatedAt: now.addingTimeInterval(-120)
                ),
            ]
            let thread = workspace.threadStore.state(for: botID)
            let ticket = thread.ledger.issueFetchTicket()
            thread.ledger.applySnapshot(msgs, ticket: ticket, hasMoreBefore: false)
            thread.hasLoadedInitial = true
            thread.draftText = ""
            thread.quotedMessage = nil
            thread.bumpVersion()
            return msgs
        }
        let fairyMsgs = seedConversation(botFairy.id)
        _ = seedConversation(botDesign.id)

        let mainWC = MainWindowController(session: session, workspaceStore: workspace, defaults: defaults)
        let mainWin = try XCTUnwrap(mainWC.window)
        defer { mainWC.tearDownWorkspace() }

        // 03: Main Light — 1 pinned bot strictly centered + merged 44pt top bar + empty 48pt r24 single-line pill composer.
        mainWin.setFrame(NSRect(x: 100, y: 120, width: 1180, height: 760), display: true)
        mainWin.appearance = NSAppearance(named: .aqua)
        mainWin.orderBack(nil)
        await settleAsyncUI(settleMs)
        XCTAssertEqual(mainWC.splitViewController.chatPaneController.composerView.dockSurfaceForTesting.frame.height, 48, accuracy: 0.5)
        if let dirURL {
            try captureWindow(mainWin, to: dirURL.appendingPathComponent("03-main-light-pill-composer-and-1pinned.png"))
        }

        // 04: Main Dark — 2 pinned bots strictly centered + empty dark 48pt r24 single-line pill composer.
        let botDesignPinned = BotDTO(
            id: botDesign.id,
            userID: botDesign.userID,
            name: botDesign.name,
            avatarIcon: botDesign.avatarIcon,
            avatarColor: botDesign.avatarColor,
            sortOrder: botDesign.sortOrder,
            pinnedOrder: 1,
            isPinned: true,
            isDefault: false,
            lastMessageAt: botDesign.lastMessageAt,
            lastMessagePreview: botDesign.lastMessagePreview,
            unreadCount: botDesign.unreadCount,
            createdAt: botDesign.createdAt,
            updatedAt: botDesign.updatedAt
        )
        workspace.seedForPreviewOrTest(bots: [botFairy, botDesignPinned, botOps], selectedBotID: botDesignPinned.id)
        mainWin.appearance = NSAppearance(named: .darkAqua)
        mainWin.contentView?.v402RefreshAppearanceSubtree()
        await settleAsyncUI(settleMs)
        if let dirURL {
            try captureWindow(mainWin, to: dirURL.appendingPathComponent("04-main-dark-pill-composer-and-2pinned.png"))
        }

        // 05: Expanded composer with quote preview + multi-line draft (r = 20, bottom-anchored circular buttons).
        mainWin.appearance = NSAppearance(named: .aqua)
        mainWin.contentView?.v402RefreshAppearanceSubtree()
        workspace.selectBot(botFairy.id)
        let fairyThread = workspace.threadStore.state(for: botFairy.id)
        fairyThread.quotedMessage = fairyMsgs[1]
        fairyThread.draftText = "Thanks! Let's verify how the capsule expands smoothly upward across multiple lines.\nSecond line stays cleanly separated from the bottom-anchored circular buttons.\nThird line confirms zero clipping."
        fairyThread.bumpVersion()
        await settleAsyncUI(settleMs)
        XCTAssertEqual(mainWC.splitViewController.chatPaneController.composerView.currentCornerRadiusForTesting, 20, accuracy: 0.5)
        if let dirURL {
            try captureWindow(mainWin, to: dirURL.appendingPathComponent("05-main-composer-multiline-and-quote.png"))
        }

        // Clear expanded draft for narrow-window Inspector proofs.
        fairyThread.quotedMessage = nil
        fairyThread.draftText = ""
        fairyThread.bumpVersion()

        // 06: Narrow 900x720 main window clicking top capsule -> auto-expands rightward >= 1080pt with inline Inspector.
        mainWin.setFrame(NSRect(x: 80, y: 120, width: 900, height: 720), display: true)
        mainWC.splitViewController.screenVisibleFrameOverrideForTesting = CGRect(x: 0, y: 0, width: 1440, height: 900)
        mainWC.splitViewController.isFullScreenOverrideForTesting = false
        await settleAsyncUI(settleMs)
        mainWC.splitViewController.toggleInspector()
        await settleAsyncUI(settleMs)
        XCTAssertGreaterThanOrEqual(mainWin.frame.width, 1080)
        XCTAssertGreaterThanOrEqual(mainWC.splitViewController.sidebarViewController.view.frame.width, MainSplitLayoutModel.sidebarMinExpandedWidth)
        if let dirURL {
            try captureWindow(mainWin, to: dirURL.appendingPathComponent("06-narrow-main-900pt-auto-expand-inspector.png"))
        }

        // Close Inspector -> restores 900x720 automatically WITHOUT squishing sidebar (< 240pt).
        mainWC.splitViewController.toggleInspector()
        await settleAsyncUI(settleMs)
        XCTAssertEqual(mainWin.frame.width, 900, accuracy: 2.0)
        XCTAssertGreaterThanOrEqual(mainWC.splitViewController.sidebarViewController.view.frame.width, MainSplitLayoutModel.sidebarMinExpandedWidth)

        // 07: Narrow 900x720 main window under constrained screen -> opens 300pt right overlay drawer + scrim while sidebar stays >= 240pt.
        mainWC.splitViewController.screenVisibleFrameOverrideForTesting = CGRect(x: 0, y: 0, width: 980, height: 760)
        mainWC.splitViewController.toggleInspector()
        await settleAsyncUI(settleMs)
        XCTAssertEqual(mainWC.splitViewController.inspectorPresentationMode, .overlayDrawer)
        XCTAssertEqual(mainWC.splitViewController.overlayDrawerFrameForTesting.width, 300, accuracy: 1.0)
        XCTAssertGreaterThanOrEqual(mainWC.splitViewController.sidebarViewController.view.frame.width, MainSplitLayoutModel.sidebarMinExpandedWidth)
        if let dirURL {
            try captureWindow(mainWin, to: dirURL.appendingPathComponent("07-narrow-main-900pt-overlay-drawer-inspector.png"))
        }

        // Close drawer & restore standard 1180x760 window for 08 & 09.
        mainWC.splitViewController.setInspectorOpen(false)
        mainWC.splitViewController.screenVisibleFrameOverrideForTesting = nil
        mainWin.setFrame(NSRect(x: 100, y: 120, width: 1180, height: 760), display: true)
        await settleAsyncUI(settleMs)

        // 08: 92pt narrow sidebar rail (compact 38pt top clearance, zero top buttons, bottom centered tool stack).
        mainWC.splitViewController.toggleSidebar()
        await settleAsyncUI(settleMs)
        XCTAssertEqual(mainWC.splitViewController.sidebarViewController.view.frame.width, 92, accuracy: 2.0)
        if let dirURL {
            try captureWindow(mainWin, to: dirURL.appendingPathComponent("08-main-narrow-sidebar-92pt.png"))
        }

        // 09: Simplified Chinese hot-switch with expanded sidebar and single-line Chinese pill placeholder.
        mainWC.splitViewController.toggleSidebar()
        session.languageCoordinator.setPreference(.zhCN)
        await settleAsyncUI(settleMs)
        XCTAssertGreaterThanOrEqual(mainWC.splitViewController.sidebarViewController.view.frame.width, MainSplitLayoutModel.sidebarMinExpandedWidth)
        if let dirURL {
            try captureWindow(mainWin, to: dirURL.appendingPathComponent("09-main-zh-cn-pill-composer.png"))
        }
        mainWin.orderOut(nil)
    }

    // MARK: - Helpers

    @MainActor
    private func findAccessibilityElements(
        in root: AnyObject,
        matching predicate: (any NSAccessibilityProtocol) -> Bool
    ) -> [any NSAccessibilityProtocol] {
        var results: [any NSAccessibilityProtocol] = []
        var stack: [AnyObject] = [root]
        var visited = Set<ObjectIdentifier>()

        while let current = stack.popLast() {
            let oid = ObjectIdentifier(current)
            guard visited.insert(oid).inserted else { continue }

            if let element = current as? any NSAccessibilityProtocol {
                if predicate(element) {
                    results.append(element)
                }
                if let children = element.accessibilityChildren() {
                    for child in children {
                        stack.append(child as AnyObject)
                    }
                }
                if let navChildren = element.accessibilityChildrenInNavigationOrder() {
                    for child in navChildren {
                        stack.append(child as AnyObject)
                    }
                }
            }
            if let view = current as? NSView {
                for sub in view.subviews {
                    stack.append(sub)
                }
            }
        }
        return results
    }

    private func wcagContrastRatio(foreground: NSColor, background: NSColor, dark: Bool) -> Double {
        let appearance = NSAppearance(named: dark ? .darkAqua : .aqua)!
        var l1 = 0.0
        var l2 = 0.0
        appearance.performAsCurrentDrawingAppearance {
            l1 = relativeLuminance(of: foreground)
            l2 = relativeLuminance(of: background)
        }
        let lighter = max(l1, l2)
        let darker = min(l1, l2)
        return (lighter + 0.05) / (darker + 0.05)
    }

    private func relativeLuminance(of color: NSColor) -> Double {
        guard let srgb = color.usingColorSpace(.sRGB) else { return 0 }
        func linearize(_ c: CGFloat) -> Double {
            let v = Double(c)
            return v <= 0.03928 ? (v / 12.92) : pow((v + 0.055) / 1.055, 2.4)
        }
        return 0.2126 * linearize(srgb.redComponent)
            + 0.7152 * linearize(srgb.greenComponent)
            + 0.0722 * linearize(srgb.blueComponent)
    }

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
    func v402RefreshAppearanceSubtree() {
        viewDidChangeEffectiveAppearance()
        for sub in subviews {
            sub.v402RefreshAppearanceSubtree()
        }
    }
}
