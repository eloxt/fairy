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

        // Double-click reset restores exact 268pt default.
        XCTAssertEqual(model.resetSidebarToDefault(), 268)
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

    func testRightInspectorAutoCollapseBelow1080ptPreservingCenterColumn() {
        var model = MainSplitLayoutModel(isInspectorCollapsed: false)
        XCTAssertFalse(model.isInspectorCollapsed)
        XCTAssertTrue(model.userPrefersInspectorOpen)

        // Window narrows below 1080pt -> auto-collapse right inspector.
        XCTAssertTrue(model.evaluateWindowWidth(1079))
        XCTAssertTrue(model.isInspectorCollapsed)

        // Attempting to toggle open while < 1080pt keeps inspector collapsed.
        XCTAssertTrue(model.toggleInspector(forWindowWidth: 960))
        XCTAssertTrue(model.isInspectorCollapsed)

        // Window widens back >= 1080pt -> restores user-preferred open inspector.
        XCTAssertFalse(model.evaluateWindowWidth(1080))
        XCTAssertFalse(model.isInspectorCollapsed)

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
}
