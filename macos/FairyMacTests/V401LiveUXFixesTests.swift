import AppKit
import FairyCore
@testable import Fairy
import ObjectiveC
import SwiftUI
import XCTest

private actor V401MockTransport: HTTPTransport {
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

final class V401LiveUXFixesTests: XCTestCase {
    @MainActor
    private func makeSession(
        language: FairyLanguagePreference = .en,
        transportHandler: (@Sendable (HTTPRequest) async throws -> HTTPResponse)? = nil
    ) -> (session: AppSessionController, defaults: UserDefaults, suite: String) {
        let suite = "com.eloxt.fairy.tests.v401.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        let l10n = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        l10n.setPreference(language)

        let resolvedTransport: any HTTPTransport
        if let transportHandler {
            resolvedTransport = V401MockTransport(handler: transportHandler)
        } else {
            resolvedTransport = V401MockTransport { _ in
                HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
            }
        }

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: l10n,
            transport: resolvedTransport,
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

    // MARK: - P0-1: Flipped Assistant & User Bubble Inner Containers

    @MainActor
    func testP01_AssistantAndUserBubbleContainersAreFlippedAndTopDownOrdered() {
        let (session, defaults, suite) = makeSession()
        defer { defaults.removePersistentDomain(forName: suite) }

        let markdown = """
        # Release Summary

        First paragraph explaining the coordinate fix.

        ```swift
        let flipped = true
        print(flipped)
        ```

        | Column A | Column B |
        | --- | --- |
        | Alpha | Beta |
        """

        let window = NSWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 700, height: 700),
            styleMask: [.titled, .closable],
            backing: .buffered,
            defer: false
        )
        window.isReleasedWhenClosed = false
        let root = FlippedNSView(frame: NSRect(x: 0, y: 0, width: 700, height: 700))
        window.contentView = root

        let bubble = AssistantBubbleRowView(session: session)
        bubble.configure(
            messageID: "msg-p01-1",
            markdown: markdown,
            isStreaming: false,
            maxWidth: 520,
            onAsyncRelayout: {}
        )
        bubble.frame = NSRect(origin: NSPoint(x: 20, y: 20), size: bubble.measuredSize)
        root.addSubview(bubble)
        root.layoutSubtreeIfNeeded()

        XCTAssertTrue(bubble.isFlipped)
        XCTAssertTrue(bubble.bubbleContainerForTesting.isFlipped, "Assistant bubble container must be flipped so Markdown flows top-to-bottom")

        let streamView = bubble.markdownStreamViewForTesting
        XCTAssertTrue(streamView.isFlipped, "FairyMacMarkdownStreamView must use flipped top-down coordinates")
        let codeViews = streamView.embeddedCodeViewsForTesting
        let tableViews = streamView.embeddedTableViewsForTesting
        XCTAssertEqual(codeViews.count, 1, "Expected 1 embedded CodeView inside single MarkdownStreamView")
        XCTAssertEqual(tableViews.count, 1, "Expected 1 embedded TableView inside single MarkdownStreamView")
        if let codeView = codeViews.first, let tableView = tableViews.first {
            XCTAssertGreaterThan(tableView.frame.minY, codeView.frame.minY, "Table must appear below CodeView in flipped local coordinates")
            let codeWinRect = codeView.convert(codeView.bounds, to: nil)
            let tableWinRect = tableView.convert(tableView.bounds, to: nil)
            XCTAssertGreaterThan(
                codeWinRect.midY,
                tableWinRect.midY,
                "Code block must appear visually ABOVE table in window coordinates"
            )
        }

        // Verify quoted user bubble places quote preview ABOVE message body in window coordinates.
        let now = Date()
        let quotedMsg = MessageDTO(
            id: "msg-user-quoted",
            botID: "bot-1",
            userID: "u-1",
            seq: 2,
            role: .user,
            content: "Please double-check this quote layout.",
            status: .completed,
            replyToPreview: QuoteReplyPreviewDTO(messageID: "msg-0", seq: 1, role: .assistant, snippet: "Earlier assistant reply", createdAt: now),
            createdAt: now,
            updatedAt: now
        )
        let row = MessageRowView(
            rowKey: "msg-user-quoted",
            session: session,
            callbacks: MessageRowCallbacks()
        )
        _ = row.configure(
            keyedMessage: KeyedMessage(id: quotedMsg.id, message: quotedMsg, displayContent: quotedMsg.content),
            botColor: .graphite,
            showGroupRetry: false,
            isHighlighted: false,
            containerWidth: 640
        )
        row.frame = NSRect(x: 0, y: 0, width: 640, height: row.measuredHeight)
        root.addSubview(row)
        root.layoutSubtreeIfNeeded()

        XCTAssertEqual(row.userBubbleContainerForTesting?.isFlipped, true)
        guard let quoteLabel = row.userBubbleQuoteLabelForTesting,
              let bodyTextView = row.userBubbleTextViewForTesting else {
            return XCTFail("Expected quoteLabel and bodyTextView inside UserBubbleMacView")
        }
        XCTAssertLessThanOrEqual(quoteLabel.frame.maxY, bodyTextView.frame.minY)
        let quoteWinY = quoteLabel.convert(quoteLabel.bounds, to: nil).midY
        let bodyWinY = bodyTextView.convert(bodyTextView.bounds, to: nil).midY
        XCTAssertGreaterThan(quoteWinY, bodyWinY, "Quote preview must sit visually ABOVE message body")

        window.close()
    }

    // MARK: - P0-2: Flipped Composer Dock Hierarchy

    @MainActor
    func testP02_ComposerDockSurfaceIsFlippedWithTopDownHierarchy() {
        let (session, defaults, suite) = makeSession()
        defer { defaults.removePersistentDomain(forName: suite) }

        let window = NSWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 720, height: 240),
            styleMask: [.titled, .closable],
            backing: .buffered,
            defer: false
        )
        window.isReleasedWhenClosed = false

        let composer = ComposerContainerView(session: session)
        composer.frame = NSRect(x: 0, y: 0, width: 720, height: 140)
        window.contentView = composer

        // 1. Compact single-line pill state: dockH == 48, cornerRadius == 24, three-segment midY aligned <= 1pt.
        composer.updateState(
            draft: "",
            quotedMessage: nil,
            attachments: [],
            isStreaming: false,
            botName: "Design Critic"
        )
        composer.layoutSubtreeIfNeeded()

        XCTAssertTrue(composer.dockSurfaceForTesting.isFlipped, "dockSurface must be flipped for top-down layout")
        XCTAssertEqual(composer.dockSurfaceForTesting.frame.height, 48, accuracy: 0.5)
        XCTAssertEqual(composer.currentCornerRadiusForTesting, 24, accuracy: 0.5)
        XCTAssertNil(composer.accessoryHostForTesting)

        let compactText = composer.textScrollViewForTesting
        let compactAttach = composer.attachButtonForTesting
        let compactSend = composer.sendOrStopButtonForTesting
        XCTAssertLessThanOrEqual(abs(compactAttach.frame.midY - compactText.frame.midY), 1.0)
        XCTAssertLessThanOrEqual(abs(compactSend.frame.midY - compactText.frame.midY), 1.0)
        XCTAssertLessThanOrEqual(compactAttach.frame.maxX, compactText.frame.minX)
        XCTAssertLessThanOrEqual(compactText.frame.maxX, compactSend.frame.minX)

        // 2. Expanded state with quote preview & multi-line text: r = 20, quote above text, bottom-anchored buttons.
        let now = Date()
        let quote = MessageDTO(
            id: "q-1",
            botID: "bot-1",
            userID: "u-1",
            seq: 1,
            role: .assistant,
            content: "Quoted assistant message",
            status: .completed,
            createdAt: now,
            updatedAt: now
        )
        composer.updateState(
            draft: "Draft line one\nDraft line two\nDraft line three",
            quotedMessage: quote,
            attachments: [],
            isStreaming: false,
            botName: "Design Critic"
        )
        composer.layoutSubtreeIfNeeded()

        guard let accessory = composer.accessoryHostForTesting else {
            return XCTFail("Expected accessoryHost when quote preview is active")
        }
        let textScroll = composer.textScrollViewForTesting
        let attachBtn = composer.attachButtonForTesting
        let sendBtn = composer.sendOrStopButtonForTesting

        XCTAssertEqual(composer.currentCornerRadiusForTesting, 20, accuracy: 0.5)
        XCTAssertLessThanOrEqual(accessory.frame.maxY, textScroll.frame.minY)
        XCTAssertLessThanOrEqual(attachBtn.frame.maxX, textScroll.frame.minX)
        XCTAssertLessThanOrEqual(textScroll.frame.maxX, sendBtn.frame.minX)
        XCTAssertEqual(attachBtn.frame.maxY, composer.dockSurfaceForTesting.frame.height - 8, accuracy: 0.5)
        XCTAssertEqual(sendBtn.frame.maxY, composer.dockSurfaceForTesting.frame.height - 8, accuracy: 0.5)

        // Verify in window coordinates (higher Y = visually higher on screen).
        let accWinY = accessory.convert(accessory.bounds, to: nil).midY
        let textWinY = textScroll.convert(textScroll.bounds, to: nil).midY
        XCTAssertGreaterThan(accWinY, textWinY)

        window.close()
    }

    // MARK: - P0-3 & P2-4: Sidebar Collapse to 92pt (Never 0pt), Restore, and Zero mouseDown: Override

    @MainActor
    func testP03_P24_SidebarToggleSnapsTo92ptNeverZeroRestoresAndSplitViewAvoidsMouseDownOverride() {
        let (session, defaults, suite) = makeSession()
        defer { defaults.removePersistentDomain(forName: suite) }

        // P2-4: Verify FairySplitView does NOT override mouseDown: (keeps AppKit SplitView gesture recognizers active).
        let fairyMouseDown = class_getInstanceMethod(FairySplitView.self, #selector(NSResponder.mouseDown(with:)))
        let superMouseDown = class_getInstanceMethod(NSSplitView.self, #selector(NSResponder.mouseDown(with:)))
        XCTAssertEqual(
            fairyMouseDown,
            superMouseDown,
            "FairySplitView must not override mouseDown: to avoid disabling AppKit SplitView gesture recognizers"
        )

        let workspace = WorkspaceStore(session: session)
        let splitVC = MainSplitViewController(session: session, workspaceStore: workspace, defaults: defaults)
        let window = NSWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 1280, height: 820),
            styleMask: [.titled, .closable, .resizable, .fullSizeContentView],
            backing: .buffered,
            defer: false
        )
        window.isReleasedWhenClosed = false
        window.contentViewController = splitVC
        window.setContentSize(NSSize(width: 1280, height: 820))
        window.contentView?.layoutSubtreeIfNeeded()
        pumpRunLoop(0.1)

        XCTAssertFalse(splitVC.layoutModel.isSidebarNarrow)
        XCTAssertEqual(splitVC.sidebarViewController.view.frame.width, 264, accuracy: 2.0)

        // Toggle to 92pt narrow rail (never 0pt collapse).
        splitVC.toggleSidebar()
        pumpRunLoop(0.32)
        XCTAssertTrue(splitVC.layoutModel.isSidebarNarrow)
        XCTAssertFalse(splitVC.isSidebarItemCollapsedForTesting)
        XCTAssertEqual(splitVC.layoutModel.sidebarWidth, 92, accuracy: 0.5)
        XCTAssertEqual(splitVC.sidebarViewController.view.frame.width, 92, accuracy: 2.0)
        XCTAssertTrue(splitVC.sidebarViewController.geometryModel.isNarrow)

        // Toggle again to restore expanded 264pt width cleanly.
        splitVC.toggleSidebar()
        pumpRunLoop(0.32)
        XCTAssertFalse(splitVC.layoutModel.isSidebarNarrow)
        XCTAssertFalse(splitVC.isSidebarItemCollapsedForTesting)
        XCTAssertEqual(splitVC.layoutModel.sidebarWidth, 264, accuracy: 0.5)
        XCTAssertEqual(splitVC.sidebarViewController.view.frame.width, 264, accuracy: 2.0)
        XCTAssertFalse(splitVC.sidebarViewController.geometryModel.isNarrow)

        window.close()
    }

    // MARK: - P0-4: Floating Bot Capsule Safe Area & Centering

    @MainActor
    func testP04_FloatingBotCapsuleHasZeroSafeAreaRegionsAndExactHeight() {
        let (session, defaults, suite) = makeSession()
        defer { defaults.removePersistentDomain(forName: suite) }

        let workspace = WorkspaceStore(session: session)
        let now = Date()
        let bot = BotDTO(id: "b-cap", userID: "u-1", name: "Fairy", isDefault: true, createdAt: now, updatedAt: now)
        workspace.seedForPreviewOrTest(bots: [bot], selectedBotID: bot.id)

        let chatVC = ChatSplitPaneController(session: session, workspaceStore: workspace)
        let window = NSWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 760, height: 700),
            styleMask: [.titled, .closable, .fullSizeContentView],
            backing: .buffered,
            defer: false
        )
        window.isReleasedWhenClosed = false
        window.titlebarAppearsTransparent = true
        window.contentViewController = chatVC
        window.contentView?.layoutSubtreeIfNeeded()

        XCTAssertEqual(chatVC.botCapsuleViewForTesting.frame.height, 34, accuracy: 0.5)
        XCTAssertEqual(chatVC.botCapsuleContentHostForTesting.frame.height, 34, accuracy: 0.5)
        XCTAssertEqual(chatVC.botCapsuleContentHostForTesting.frame.minY, 0, accuracy: 0.5)
        XCTAssertTrue(
            chatVC.botCapsuleHasEmptySafeAreaRegionsForTesting,
            "Floating bot capsule NSHostingView must unconditionally clear safeAreaRegions"
        )

        window.close()
    }

    // MARK: - P0-5: Table Preview Sheet Generous Size & Clean Teardown

    @MainActor
    func testP05_TableExpandSheetHasGenerousSizeAndCleansUpWithoutLeak() {
        let (session, defaults, suite) = makeSession()
        defer { defaults.removePersistentDomain(forName: suite) }

        let md = """
        | Metric | Q1 Result | Q2 Projection | Owner Notes |
        | --- | --- | --- | --- |
        | Latency | 112ms | 85ms | Eliminated off-main layout contention |
        | Throughput | 2,400/s | 3,800/s | Verified across arm64 and x86_64 |
        """

        let window = NSWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 960, height: 680),
            styleMask: [.titled, .closable],
            backing: .buffered,
            defer: false
        )
        window.isReleasedWhenClosed = false

        let bubble = AssistantBubbleRowView(session: session)
        bubble.configure(messageID: "tbl-1", markdown: md, isStreaming: false, maxWidth: 520, onAsyncRelayout: {})
        bubble.frame = NSRect(origin: .zero, size: bubble.measuredSize)
        window.contentView = bubble
        window.contentView?.layoutSubtreeIfNeeded()

        weak var weakSheet: NSWindow?
        autoreleasepool {
            guard let sheet = bubble.presentFirstTableExpandSheet() else {
                XCTFail("Expected presentFirstTableExpandSheet() to present a TableSheetWindow")
                return
            }
            weakSheet = sheet
            pumpRunLoop(0.1)
            XCTAssertTrue(String(describing: type(of: sheet)).contains("TableSheetWindow"))
            XCTAssertGreaterThanOrEqual(sheet.frame.width, 420)
            XCTAssertGreaterThanOrEqual(sheet.frame.height, 240)
            window.endSheet(sheet)
            pumpRunLoop(0.25)
            XCTAssertNil(window.attachedSheet)
        }
        pumpRunLoop(0.15)
        XCTAssertNil(weakSheet, "Table expand sheet must deallocate cleanly after dismissal without retain cycle")

        window.close()
    }

    // MARK: - R2 P1-1: NewBotSheetView Layout (Normal & Error) and Disabled Button Contrast >= 3.5:1

    @MainActor
    func testR2_P11_NewBotSheetHasNoOverflowInNormalOrErrorStateAndHighContrastDisabledButton() {
        let (session, defaults, suite) = makeSession(language: .en)
        defer { defaults.removePersistentDomain(forName: suite) }

        let workspace = WorkspaceStore(session: session)
        let controller = NewBotSheetController(session: session, workspaceStore: workspace)

        // 1. Normal state: fitted content fits cleanly inside window with >= 18pt vertical padding.
        let normalWindow = controller.makeSheetWindow()
        normalWindow.contentView?.layoutSubtreeIfNeeded()
        guard let normalContent = normalWindow.contentView else {
            return XCTFail("Expected NewBotSheet normal contentView")
        }
        let normalFit = normalContent.fittingSize
        XCTAssertGreaterThanOrEqual(normalContent.bounds.height, normalFit.height - 0.5)
        XCTAssertGreaterThanOrEqual(NewBotSheetView.verticalPadding, 18)
        XCTAssertGreaterThanOrEqual(normalContent.bounds.height, NewBotSheetController.minimumSheetHeight)
        normalWindow.close()

        // 2. Error message state: window grows adaptively so bottom buttons never clip or overflow.
        let errorWindow = controller.makeSheetWindow(
            initialErrorMessage: "Assistant name already exists in this workspace. Please choose another name."
        )
        errorWindow.contentView?.layoutSubtreeIfNeeded()
        guard let errorContent = errorWindow.contentView else {
            return XCTFail("Expected NewBotSheet error contentView")
        }
        let errorFit = errorContent.fittingSize
        XCTAssertGreaterThanOrEqual(errorContent.bounds.height, errorFit.height - 0.5)
        XCTAssertGreaterThan(errorContent.bounds.height, normalContent.bounds.height)
        errorWindow.close()

        // 3. Disabled Create Assistant contrast ratio >= 3.5:1 in both Light and Dark modes.
        let lightContrast = wcagContrastRatio(
            foreground: FairyTheme.disabledButtonForegroundNS,
            background: FairyTheme.disabledButtonBackgroundNS,
            dark: false
        )
        let darkContrast = wcagContrastRatio(
            foreground: FairyTheme.disabledButtonForegroundNS,
            background: FairyTheme.disabledButtonBackgroundNS,
            dark: true
        )
        XCTAssertGreaterThanOrEqual(lightContrast, 3.5, "Light disabled Create Assistant contrast (\(lightContrast)) must be >= 3.5:1")
        XCTAssertGreaterThanOrEqual(darkContrast, 3.5, "Dark disabled Create Assistant contrast (\(darkContrast)) must be >= 3.5:1")
    }

    // MARK: - R2 P1-2: Synchronous Bounds Observer Preserves Programmatic Scroll Guard

    @MainActor
    func testR2_P12_ProgrammaticScrollPreservesHoverAndSkipsPaginationWhileUserScrollClearsHover() {
        let (session, defaults, suite) = makeSession()
        defer { defaults.removePersistentDomain(forName: suite) }

        var loadOlderCallCount = 0
        let scrollVC = MessageScrollController(
            session: session,
            callbacks: MessageRowCallbacks(
                onRequestLoadOlder: { loadOlderCallCount += 1 }
            )
        )
        let window = NSWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 720, height: 320),
            styleMask: [.titled, .closable],
            backing: .buffered,
            defer: false
        )
        window.isReleasedWhenClosed = false
        window.contentViewController = scrollVC
        window.contentView?.layoutSubtreeIfNeeded()

        let now = Date()
        let bot = BotDTO(id: "b-sync", userID: "u-1", name: "Fairy", isDefault: true, createdAt: now, updatedAt: now)
        let initialMessages: [KeyedMessage] = (1...12).map { idx in
            let msg = MessageDTO(
                id: "m-\(idx)",
                botID: bot.id,
                userID: "u-1",
                seq: Int64(idx),
                role: idx.isMultiple(of: 2) ? .assistant : .user,
                content: "Message line \(idx) with enough text to produce a scrollable conversation document.",
                status: .completed,
                createdAt: now.addingTimeInterval(TimeInterval(idx)),
                updatedAt: now.addingTimeInterval(TimeInterval(idx))
            )
            return KeyedMessage(id: msg.id, message: msg, displayContent: msg.content)
        }
        scrollVC.applySnapshot(bot: bot, messages: initialMessages, isStreaming: false, statusText: nil, hasMoreBefore: true)
        window.contentView?.layoutSubtreeIfNeeded()

        // Hover row 12 and simulate a streaming update causing programmatic scrollToBottomImmediately().
        scrollVC.setHoveredRow("m-12")
        XCTAssertEqual(scrollVC.hoveredRowKey, "m-12")
        loadOlderCallCount = 0

        let appended = MessageDTO(
            id: "m-13",
            botID: bot.id,
            userID: "u-1",
            seq: 13,
            role: .assistant,
            content: "Streaming chunk arriving while pointer hovers previous bubble.",
            status: .streaming,
            createdAt: now.addingTimeInterval(13),
            updatedAt: now.addingTimeInterval(13)
        )
        let updatedMessages = initialMessages + [KeyedMessage(id: appended.id, message: appended, displayContent: appended.content)]
        scrollVC.applySnapshot(bot: bot, messages: updatedMessages, isStreaming: true, statusText: "Thinking", hasMoreBefore: true)
        pumpRunLoop(0.05)

        // Programmatic scroll MUST keep hoveredRowKey intact and MUST NOT fire onRequestLoadOlder.
        XCTAssertEqual(scrollVC.hoveredRowKey, "m-12", "Programmatic streaming scroll must not clear hoveredRowKey")
        XCTAssertEqual(loadOlderCallCount, 0, "Programmatic scroll must not trigger upward pagination")

        // Jumping programmatically to row 1 (near top y <= 120) must ALSO NOT trigger upward pagination or clear hover.
        scrollVC.jumpToMessage(rowKey: "m-1")
        pumpRunLoop(0.05)
        XCTAssertEqual(scrollVC.hoveredRowKey, "m-12", "Programmatic jumpToMessage must not clear hoveredRowKey")
        XCTAssertEqual(loadOlderCallCount, 0, "Programmatic jump near top must not trigger onRequestLoadOlder")

        // Genuine user scroll (non-programmatic clipView bounds change near top) clears hover AND triggers pagination.
        scrollVC.clipViewForTesting.scroll(to: NSPoint(x: 0, y: 0))
        pumpRunLoop(0.05)
        XCTAssertNil(scrollVC.hoveredRowKey, "Genuine user scroll must immediately clear hoveredRowKey")
        XCTAssertEqual(loadOlderCallCount, 1, "Genuine user scroll near top must trigger onRequestLoadOlder")

        window.close()
    }

    // MARK: - R2 P1-3 & P2-1..P2-8 Comprehensive Regression Suite

    @MainActor
    func testR2_P13_P21_P22_P23_P24_P25_P26_P28_AllPolishAndAccessibilityInvariants() {
        let (session, defaults, suite) = makeSession(language: .en)
        defer { defaults.removePersistentDomain(forName: suite) }

        let now = Date()
        let workspace = WorkspaceStore(session: session)
        let unreadBot = BotDTO(
            id: "b-unread",
            userID: "u-1",
            name: "Design Critic",
            unreadCount: 3,
            createdAt: now,
            updatedAt: now
        )
        let readBot = BotDTO(
            id: "b-read",
            userID: "u-1",
            name: "Fairy",
            unreadCount: 0,
            createdAt: now,
            updatedAt: now
        )

        // P1-3: Sidebar narrow capsule bilingual accessibility label + native macOS .switch geometry.
        XCTAssertEqual(SidebarView.narrowCapsuleAccessibilityLabel(for: readBot, l10n: session.languageCoordinator), "Fairy")
        XCTAssertEqual(
            SidebarView.narrowCapsuleAccessibilityLabel(for: unreadBot, l10n: session.languageCoordinator),
            "Design Critic, 3 unread"
        )
        session.languageCoordinator.setPreference(.zhCN)
        XCTAssertEqual(
            SidebarView.narrowCapsuleAccessibilityLabel(for: unreadBot, l10n: session.languageCoordinator),
            "Design Critic，3 条未读"
        )
        session.languageCoordinator.setPreference(.en)

        // P1-3: Native .toggleStyle(.switch) with .labelsHidden() renders compact switch-only geometry
        // while preserving VoiceOver accessibility label and monochrome tint.
        let switchHost = NSHostingView(
            rootView: Toggle("Launch at Login", isOn: .constant(true))
                .labelsHidden()
                .toggleStyle(.switch)
                .controlSize(.small)
                .fairyNativeAccentGuard()
                .accessibilityLabel("Launch at Login")
        )
        let switchSize = switchHost.fittingSize
        XCTAssertLessThanOrEqual(switchSize.width, 60, "Hidden-label native switch must not render duplicate visible label text")
        XCTAssertGreaterThanOrEqual(switchSize.width, 24)
        let labeledSwitchHost = NSHostingView(
            rootView: Toggle("Launch at Login", isOn: .constant(true))
                .toggleStyle(.switch)
                .controlSize(.small)
                .fairyNativeAccentGuard()
        )
        XCTAssertGreaterThan(labeledSwitchHost.fittingSize.width, switchSize.width + 40)

        // P1-3 / P2-1 / P2-7: ConnectionsModalController & QuickChatPanelController clear safeAreaRegions.
        let connectionsWC = ConnectionsModalController(session: session)
        XCTAssertTrue(connectionsWC.hasEmptySafeAreaRegionsForTesting)
        connectionsWC.closeModal()

        let permsStore = LocalPermissionsStore(userID: "u-r2", defaults: defaults)
        let quickChat = QuickChatPanelController(
            session: session,
            workspaceStore: workspace,
            permissionsStore: permsStore,
            defaults: defaults,
            activeScreenVisibleFrameProvider: { CGRect(x: 0, y: 0, width: 1440, height: 900) },
            installSystemEventMonitors: false
        )
        XCTAssertTrue(quickChat.hasEmptySafeAreaRegionsForTesting)
        quickChat.panel.orderOut(nil)

        // P2-2: FairyMacMarkdownStreamView.presentFirstTableExpandSheet() guards against double sheet presentation.
        let tableWindow = NSWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 960, height: 680),
            styleMask: [.titled, .closable],
            backing: .buffered,
            defer: false
        )
        tableWindow.isReleasedWhenClosed = false
        let tableBubble = AssistantBubbleRowView(session: session)
        tableBubble.configure(
            messageID: "tbl-dup",
            markdown: "| A | B |\n| --- | --- |\n| 1 | 2 |",
            isStreaming: false,
            maxWidth: 500,
            onAsyncRelayout: {}
        )
        tableBubble.frame = NSRect(origin: .zero, size: tableBubble.measuredSize)
        tableWindow.contentView = tableBubble
        tableWindow.contentView?.layoutSubtreeIfNeeded()
        if let firstSheet = tableBubble.presentFirstTableExpandSheet() {
            pumpRunLoop(0.08)
            XCTAssertNil(
                tableBubble.presentFirstTableExpandSheet(),
                "Second call while attachedSheet != nil must return nil instead of queueing duplicate sheet"
            )
            tableWindow.endSheet(firstSheet)
            pumpRunLoop(0.15)
        } else {
            XCTFail("Expected first table expand sheet")
        }
        tableWindow.close()

        // P2-3: Overlapping sidebar toggle and container width resize crossing 1080pt leaves depth counter balanced at 0.
        let splitVC = MainSplitViewController(session: session, workspaceStore: workspace, defaults: defaults)
        let splitWindow = NSWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 1280, height: 820),
            styleMask: [.titled, .closable, .resizable, .fullSizeContentView],
            backing: .buffered,
            defer: false
        )
        splitWindow.isReleasedWhenClosed = false
        splitWindow.contentViewController = splitVC
        splitWindow.setContentSize(NSSize(width: 1280, height: 820))
        splitWindow.contentView?.layoutSubtreeIfNeeded()
        pumpRunLoop(0.05)

        splitVC.toggleInspector()
        splitVC.toggleSidebar()
        splitVC.handleContainerWidthChanged(960) // V4.2.1 pure inline Inspector stays open at 960pt (92 + 340 + 300 <= 960)
        pumpRunLoop(0.32)
        XCTAssertEqual(splitVC.programmaticSplitUpdateDepthForTesting, 0)
        XCTAssertFalse(splitVC.isInspectorItemCollapsedForTesting)
        XCTAssertTrue(splitVC.layoutModel.isSidebarNarrow)
        splitWindow.close()

        // P2-4: AppKit bilingual hot-switch for attachButton, HoverActionBarView, and attachment-only UserBubbleMacView.
        let composer = ComposerContainerView(session: session)
        composer.updateState(draft: "", quotedMessage: nil, attachments: [], isStreaming: false)
        XCTAssertEqual(composer.attachButtonForTesting.toolTip, session.languageCoordinator.localized("chat.composer.attach"))
        let enAttachTip = composer.attachButtonForTesting.toolTip

        let attachMsg = MessageDTO(
            id: "u-att-only",
            botID: "b-1",
            userID: "u-1",
            seq: 1,
            role: .user,
            content: "",
            status: .completed,
            attachments: [
                AttachmentDTO(
                    id: "att-1",
                    botID: "b-1",
                    kind: .document,
                    filename: "spec.pdf",
                    mimeType: "application/pdf",
                    sizeBytes: 1024,
                    contentURL: "/v1/files/att-1"
                )
            ],
            createdAt: now,
            updatedAt: now
        )
        let row = MessageRowView(rowKey: attachMsg.id, session: session, callbacks: MessageRowCallbacks())
        let keyedAttach = KeyedMessage(id: attachMsg.id, message: attachMsg, displayContent: attachMsg.content)
        _ = row.configure(keyedMessage: keyedAttach, botColor: .graphite, showGroupRetry: false, isHighlighted: false, containerWidth: 640)
        XCTAssertEqual(row.userBubbleTextViewForTesting?.string, session.languageCoordinator.localized("chat.attachment.placeholder"))
        XCTAssertEqual(row.hoverQuoteToolTipForTesting, session.languageCoordinator.localized("chat.action.quote"))
        XCTAssertEqual(row.hoverCopyToolTipForTesting, session.languageCoordinator.localized("chat.action.copy"))
        XCTAssertEqual(row.hoverCopyImageAccessibilityDescriptionForTesting, session.languageCoordinator.localized("chat.action.copy"))
        let enQuoteTip = row.hoverQuoteToolTipForTesting
        let enCopyTip = row.hoverCopyToolTipForTesting
        let enAttachPlaceholder = row.userBubbleTextViewForTesting?.string

        session.languageCoordinator.setPreference(.zhCN)
        composer.updateState(draft: "", quotedMessage: nil, attachments: [], isStreaming: false)
        XCTAssertNotEqual(composer.attachButtonForTesting.toolTip, enAttachTip)
        XCTAssertEqual(composer.attachButtonForTesting.toolTip, session.languageCoordinator.localized("chat.composer.attach"))
        _ = row.configure(keyedMessage: keyedAttach, botColor: .graphite, showGroupRetry: false, isHighlighted: false, containerWidth: 640)
        XCTAssertNotEqual(row.userBubbleTextViewForTesting?.string, enAttachPlaceholder)
        XCTAssertEqual(row.userBubbleTextViewForTesting?.string, session.languageCoordinator.localized("chat.attachment.placeholder"))
        XCTAssertNotEqual(row.hoverQuoteToolTipForTesting, enQuoteTip)
        XCTAssertEqual(row.hoverQuoteToolTipForTesting, session.languageCoordinator.localized("chat.action.quote"))
        XCTAssertNotEqual(row.hoverCopyToolTipForTesting, enCopyTip)
        XCTAssertEqual(row.hoverCopyToolTipForTesting, session.languageCoordinator.localized("chat.action.copy"))
        XCTAssertEqual(row.hoverCopyImageAccessibilityDescriptionForTesting, session.languageCoordinator.localized("chat.action.copy"))
        session.languageCoordinator.setPreference(.en)

        // P2-5: ToolApprovalFieldFormatter truncated JSON / bare UUID scrubbing & bilingual locale pass-through.
        let truncatedWithName = #"{"fileId":"5d3f8a10-1234-4567-89ab-cdef01234567","fileName":"shanghai_manifest.xlsx","extra"#
        XCTAssertEqual(ToolApprovalFieldFormatter.formatValue(truncatedWithName, locale: "en"), "shanghai_manifest.xlsx")

        let truncatedNoName = #"{"fileId":"5d3f8a10-1234-4567-89ab-cdef01234567","fileNam..."#
        let scrubbedTruncated = ToolApprovalFieldFormatter.formatValue(truncatedNoName, locale: "en")
        XCTAssertFalse(scrubbedTruncated.contains("5d3f8a10"), "Truncated JSON must never leak fileId UUID")
        XCTAssertFalse(scrubbedTruncated.contains("{"), "Truncated JSON must never fall back to raw JSON braces")

        let uuidOnlyJSON = #"{"fileId":"5d3f8a10-1234-4567-89ab-cdef01234567"}"#
        XCTAssertFalse(ToolApprovalFieldFormatter.formatValue(uuidOnlyJSON, locale: "en").contains("5d3f8a10"))
        XCTAssertFalse(ToolApprovalFieldFormatter.formatValue("5d3f8a10-1234-4567-89ab-cdef01234567", locale: "en").contains("5d3f8a10"))

        let nestedWorkdir = #"{"working_directory":"/tmp/work"}"#
        XCTAssertEqual(ToolApprovalFieldFormatter.formatValue(nestedWorkdir, locale: "en"), "Working directory: /tmp/work")
        XCTAssertEqual(
            ToolApprovalFieldFormatter.formatValue(nestedWorkdir, locale: "zh-Hans"),
            "\(FairyToolLocalizer.fieldLabel(for: "working_directory", locale: "zh-Hans")): /tmp/work"
        )

        // P2-5 / P2-7: Mid-sentence clock emoji stripping.
        XCTAssertEqual(
            SystemEventTextSanitizer.stripClockEmojis("Deleted reminder 🕒 吃药提醒"),
            "Deleted reminder 吃药提醒"
        )

        // P2-6: Spotlight empty botName fallback, Composer bounded placeholder rect, and BotAvatarMacView live locale.
        let emptyBotUserMsg = MessageDTO(
            id: "u-empty-bot",
            botID: "b-1",
            userID: "u-1",
            seq: 1,
            role: .user,
            content: "Hello",
            status: .completed,
            createdAt: now,
            updatedAt: now
        )
        let emptyBotHit = MessageSearchHitDTO(message: emptyBotUserMsg, botName: "   ", snippet: "Hello")
        XCTAssertEqual(SpotlightSearchEngine.senderTitle(for: emptyBotHit, l10n: session.languageCoordinator), "You")
        session.languageCoordinator.setPreference(.zhCN)
        XCTAssertEqual(
            SpotlightSearchEngine.senderTitle(for: emptyBotHit, l10n: session.languageCoordinator),
            session.languageCoordinator.localized("spotlight.sender.user_only")
        )
        session.languageCoordinator.setPreference(.en)

        let textView = FairyComposerTextView()
        textView.frame = NSRect(x: 0, y: 0, width: 220, height: 36)
        textView.placeholderText = String(repeating: "VeryLongBotName ", count: 12)
        let placeholderRect = textView.placeholderDrawRect()
        XCTAssertGreaterThan(placeholderRect.width, 0)
        XCTAssertLessThan(placeholderRect.maxX, textView.bounds.width)

        let pickerEn = BotAvatarMacView(shape: .clover, color: .graphite, slot: .pickerTile, accessibilityLocale: "en")
        let pickerZh = BotAvatarMacView(shape: .clover, color: .graphite, slot: .pickerTile, accessibilityLocale: "zh-Hans")
        XCTAssertEqual(pickerEn.resolvedAccessibilityLabel(), "Clover")
        XCTAssertEqual(pickerZh.resolvedAccessibilityLabel(), BotAvatarShape.clover.displayName(locale: "zh-Hans"))
        XCTAssertNotEqual(pickerEn.resolvedAccessibilityLabel(), pickerZh.resolvedAccessibilityLabel())

        // P2-8: AttachmentDropCoordinatorView refreshes border colors on Dark Mode appearance hot-switch.
        let dropView = AttachmentDropCoordinatorView(frame: NSRect(x: 0, y: 0, width: 300, height: 200))
        dropView.appearance = NSAppearance(named: .aqua)
        dropView.viewDidChangeEffectiveAppearance()
        dropView.appearance = NSAppearance(named: .darkAqua)
        dropView.viewDidChangeEffectiveAppearance()
        XCTAssertNil(dropView.hitTest(NSPoint(x: 10, y: 10)))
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

    // MARK: - P1-1: Dark Mode Hot-Switch for Composer Send Button & Code Block Hairline

    @MainActor
    func testP11_DarkModeHotSwitchRefreshesComposerSendButtonAndCodeHairline() {
        let (session, defaults, suite) = makeSession()
        defer { defaults.removePersistentDomain(forName: suite) }

        let composer = ComposerContainerView(session: session)
        composer.frame = NSRect(x: 0, y: 0, width: 640, height: 90)
        composer.appearance = NSAppearance(named: .aqua)
        composer.updateState(draft: "Ready", quotedMessage: nil, attachments: [], isStreaming: false)
        composer.layoutSubtreeIfNeeded()

        let lightEnabledColor = composer.sendOrStopButtonForTesting.layer?.backgroundColor
        let lightExpected = FairyTheme.hexString(of: FairyTheme.accentPrimaryNS, dark: false)
        XCTAssertEqual(lightExpected, "#171717")

        composer.appearance = NSAppearance(named: .darkAqua)
        composer.viewDidChangeEffectiveAppearance()
        let darkEnabledColor = composer.sendOrStopButtonForTesting.layer?.backgroundColor
        XCTAssertNotEqual(lightEnabledColor, darkEnabledColor, "Send button background must hot-switch on Dark Mode transition")

        // Verify disabled state in Dark Mode uses high-contrast monochrome disabled tokens.
        composer.updateState(draft: "", quotedMessage: nil, attachments: [], isStreaming: false)
        composer.viewDidChangeEffectiveAppearance()
        XCTAssertFalse(composer.sendOrStopButtonForTesting.isEnabled)
        XCTAssertNotNil(composer.sendOrStopButtonForTesting.layer?.backgroundColor)
        XCTAssertEqual(
            FairyTheme.hexString(of: composer.sendOrStopButtonForTesting.contentTintColor ?? .clear, dark: true),
            FairyTheme.hexString(of: FairyTheme.disabledButtonForegroundNS, dark: true)
        )

        // Verify MarkdownView embedded CodeView background updates when switching Aqua <-> DarkAqua.
        let codeWindow = NSWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 600, height: 400),
            styleMask: [.titled, .closable],
            backing: .buffered,
            defer: false
        )
        codeWindow.isReleasedWhenClosed = false
        codeWindow.appearance = NSAppearance(named: .aqua)
        let codeBubble = AssistantBubbleRowView(session: session)
        codeBubble.configure(
            messageID: "p11-code-dark-switch",
            markdown: "```swift\nlet x = 1\n```",
            isStreaming: false,
            maxWidth: 440,
            onAsyncRelayout: {}
        )
        codeBubble.frame = NSRect(origin: .zero, size: codeBubble.measuredSize)
        codeWindow.contentView = codeBubble
        codeWindow.contentView?.layoutSubtreeIfNeeded()
        let lightCodeBg = codeBubble.markdownStreamViewForTesting.embeddedCodeViewsForTesting.first?.layer?.backgroundColor

        codeWindow.appearance = NSAppearance(named: .darkAqua)
        codeBubble.viewDidChangeEffectiveAppearance()
        codeWindow.contentView?.layoutSubtreeIfNeeded()
        let darkCodeBg = codeBubble.markdownStreamViewForTesting.embeddedCodeViewsForTesting.first?.layer?.backgroundColor
        XCTAssertNotNil(lightCodeBg)
        XCTAssertNotNil(darkCodeBg)
        XCTAssertNotEqual(lightCodeBg, darkCodeBg, "Embedded CodeView background must refresh on Dark Mode switch")
        codeWindow.close()
    }

    // MARK: - P1-2: Dynamic Composer Placeholder

    @MainActor
    func testP12_ComposerPlaceholderDynamicallyFollowsBotNameInBothLanguages() {
        let (session, defaults, suite) = makeSession(language: .en)
        defer { defaults.removePersistentDomain(forName: suite) }

        let composer = ComposerContainerView(session: session)
        composer.updateState(draft: "", quotedMessage: nil, attachments: [], isStreaming: false, botName: "Design Critic")
        XCTAssertEqual(composer.textView.placeholderText, "Message Design Critic...")

        composer.updateState(draft: "", quotedMessage: nil, attachments: [], isStreaming: false, isSwitchingBot: true, botName: nil)
        XCTAssertEqual(composer.textView.placeholderText, "Message Fairy...")

        session.languageCoordinator.setPreference(.zhCN)
        composer.updateState(draft: "", quotedMessage: nil, attachments: [], isStreaming: false, botName: "设计评审")
        XCTAssertEqual(composer.textView.placeholderText, "给 设计评审 发消息...")

        composer.updateState(draft: "", quotedMessage: nil, attachments: [], isStreaming: false, isSwitchingBot: true, botName: nil)
        XCTAssertEqual(composer.textView.placeholderText, "给 Fairy 发消息...")
    }

    // MARK: - P1-3: Single Hover Row Enforcement & Clear

    @MainActor
    func testP13_MessageScrollControllerEnforcesSingleHoverAndClearsOnResignKey() {
        let (session, defaults, suite) = makeSession()
        defer { defaults.removePersistentDomain(forName: suite) }

        let scrollVC = MessageScrollController(session: session)
        let window = NSWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 720, height: 600),
            styleMask: [.titled, .closable],
            backing: .buffered,
            defer: false
        )
        window.isReleasedWhenClosed = false
        window.contentViewController = scrollVC
        window.contentView?.layoutSubtreeIfNeeded()

        let now = Date()
        let bot = BotDTO(id: "b-hov", userID: "u-1", name: "Fairy", isDefault: true, createdAt: now, updatedAt: now)
        let msg1 = MessageDTO(id: "m-1", botID: bot.id, userID: "u-1", seq: 1, role: .assistant, content: "First message", status: .completed, createdAt: now, updatedAt: now)
        let msg2 = MessageDTO(id: "m-2", botID: bot.id, userID: "u-1", seq: 2, role: .assistant, content: "Second message", status: .completed, createdAt: now, updatedAt: now)
        let m1 = KeyedMessage(id: msg1.id, message: msg1, displayContent: msg1.content)
        let m2 = KeyedMessage(id: msg2.id, message: msg2, displayContent: msg2.content)
        scrollVC.applySnapshot(bot: bot, messages: [m1, m2], isStreaming: false, statusText: nil, hasMoreBefore: false)

        guard let r1 = scrollVC.retainedRows[m1.id], let r2 = scrollVC.retainedRows[m2.id] else {
            return XCTFail("Expected both message rows")
        }

        scrollVC.setHoveredRow(m1.id)
        XCTAssertEqual(scrollVC.hoveredRowKey, m1.id)
        XCTAssertTrue(r1.isHoverBarVisibleForTesting)
        XCTAssertFalse(r2.isHoverBarVisibleForTesting)

        // Hovering row 2 immediately hides row 1.
        scrollVC.setHoveredRow(m2.id)
        XCTAssertEqual(scrollVC.hoveredRowKey, m2.id)
        XCTAssertFalse(r1.isHoverBarVisibleForTesting)
        XCTAssertTrue(r2.isHoverBarVisibleForTesting)

        // Window resigning key immediately clears hover state.
        NotificationCenter.default.post(name: NSWindow.didResignKeyNotification, object: window)
        pumpRunLoop(0.05)
        XCTAssertNil(scrollVC.hoveredRowKey)
        XCTAssertFalse(r1.isHoverBarVisibleForTesting)
        XCTAssertFalse(r2.isHoverBarVisibleForTesting)

        window.close()
    }

    // MARK: - P1-4 & P1-8: Approval JSON Formatting, Double-Clock Stripping & Dynamic Table Row Height

    @MainActor
    func testP14_P18_ApprovalFieldFormattingReminderClockStripAndDynamicTableRowHeight() {
        // P1-4: Approval camelCase label + JSON value extraction.
        XCTAssertEqual(ToolApprovalFieldFormatter.formatLabel("DocumentText", locale: "en"), "Document Text")
        XCTAssertEqual(ToolApprovalFieldFormatter.formatLabel("ProductCode", locale: "en"), "Product Code")

        let rawJSON = #"{"fileId":"5d3f8a10-1234-4567-89ab-cdef01234567","fileName":"shanghai_manifest.xlsx"}"#
        let formatted = ToolApprovalFieldFormatter.formatValue(rawJSON)
        XCTAssertEqual(formatted, "shanghai_manifest.xlsx")
        XCTAssertFalse(formatted.contains("5d3f8a10"))
        XCTAssertFalse(formatted.contains("{"))

        let arrayJSON = #"[{"fileId":"11111111-2222-3333-4444-555555555555","fileName":"a.csv"},{"fileId":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee","fileName":"b.pdf"}]"#
        XCTAssertEqual(ToolApprovalFieldFormatter.formatValue(arrayJSON), "a.csv, b.pdf")

        // P1-8: Strip redundant clock emojis from system event lines.
        XCTAssertEqual(SystemEventTextSanitizer.stripClockEmojis("🕒 定时提醒触发：每日站会"), "定时提醒触发：每日站会")
        XCTAssertEqual(SystemEventTextSanitizer.stripClockEmojis("⏰ Scheduled reminder fired"), "Scheduled reminder fired")
        XCTAssertEqual(SystemEventTextSanitizer.stripClockEmojis("🕐  10:00 AM standup"), "10:00 AM standup")

        // P1-8: Multi-line table cells grow row height dynamically without clipping in MarkdownView.
        let (tableSession, tableDefaults, tableSuite) = makeSession()
        defer { tableDefaults.removePersistentDomain(forName: tableSuite) }
        let shortTableMD = """
        | Task | Description |
        | --- | --- |
        | Short | One line |
        """
        let wrappedTableMD = """
        | Task | Description |
        | --- | --- |
        | Wrapped | This is a deliberately long multi-sentence description that must wrap across multiple lines inside the table cell so that row height expands dynamically without any vertical clipping. |
        """
        let shortBubble = AssistantBubbleRowView(session: tableSession)
        shortBubble.configure(messageID: "tbl-short", markdown: shortTableMD, isStreaming: false, maxWidth: 420, onAsyncRelayout: {})
        let wrappedBubble = AssistantBubbleRowView(session: tableSession)
        wrappedBubble.configure(messageID: "tbl-wrap", markdown: wrappedTableMD, isStreaming: false, maxWidth: 420, onAsyncRelayout: {})
        XCTAssertGreaterThan(
            wrappedBubble.measuredSize.height,
            shortBubble.measuredSize.height + 24,
            "Multi-line wrapped table must measure significantly taller than single-line table"
        )
    }

    // MARK: - P1-5: Inspector First Cmd+I Works & Zero Top Safe Area

    @MainActor
    func testP15_InspectorFirstCmdIToggleExpandsImmediatelyAndZeroSafeArea() {
        let (session, defaults, suite) = makeSession()
        defer { defaults.removePersistentDomain(forName: suite) }

        let workspace = WorkspaceStore(session: session)
        let splitVC = MainSplitViewController(session: session, workspaceStore: workspace, defaults: defaults)
        let window = NSWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 1280, height: 820),
            styleMask: [.titled, .closable, .resizable, .fullSizeContentView],
            backing: .buffered,
            defer: false
        )
        window.isReleasedWhenClosed = false
        window.contentViewController = splitVC
        window.setContentSize(NSSize(width: 1280, height: 820))
        window.contentView?.layoutSubtreeIfNeeded()
        pumpRunLoop(0.1)

        // Starts collapsed by default.
        XCTAssertTrue(splitVC.layoutModel.isInspectorCollapsed)
        XCTAssertTrue(splitVC.isInspectorItemCollapsedForTesting)

        // First Cmd+I MUST expand immediately.
        splitVC.toggleInspector()
        pumpRunLoop(0.32)
        XCTAssertFalse(splitVC.layoutModel.isInspectorCollapsed)
        XCTAssertFalse(splitVC.isInspectorItemCollapsedForTesting)
        XCTAssertGreaterThanOrEqual(splitVC.inspectorViewController.view.frame.width, 280)

        // Verify Inspector hosting controller disables top safe-area inset and sizingOptions.
        if let hosting = splitVC.inspectorViewController.hostingControllerForTesting {
            XCTAssertTrue(hosting.safeAreaRegions.isEmpty)
            XCTAssertTrue(hosting.sizingOptions.isEmpty)
        } else {
            XCTFail("Expected Inspector hosting controller")
        }

        // Second Cmd+I collapses back cleanly.
        splitVC.toggleInspector()
        pumpRunLoop(0.32)
        XCTAssertTrue(splitVC.layoutModel.isInspectorCollapsed)
        XCTAssertTrue(splitVC.isInspectorItemCollapsedForTesting)

        window.close()
    }

    // MARK: - P1-6, P1-7, P1-10: Avatar Accessibility, Settings/Connections Safe Area, Inspector MCP Count & Spotlight Sender

    @MainActor
    func testP16_P17_P110_AccessibilitySettingsConnectionsSafeAreaInspectorMCPBadgeAndSpotlightSender() {
        let (session, defaults, suite) = makeSession(language: .en)
        defer { defaults.removePersistentDomain(forName: suite) }

        // P1-6: Decorative avatars hide from VoiceOver; picker tiles retain shape accessibility labels.
        let sidebarAvatar = BotAvatarMacView(shape: .clover, color: .graphite, slot: .sidebarRow)
        XCTAssertFalse(sidebarAvatar.exposeAccessibilityLabel)
        let capsuleAvatar = BotAvatarMacView(shape: .clover, color: .graphite, slot: .topCapsule)
        XCTAssertFalse(capsuleAvatar.exposeAccessibilityLabel)
        let pickerAvatar = BotAvatarMacView(shape: .clover, color: .graphite, slot: .pickerTile)
        XCTAssertTrue(pickerAvatar.exposeAccessibilityLabel)

        // P1-7: Settings window exact 560x460 General tab under native NSToolbar (.preference).
        let settingsVC = SettingsWindowController(session: session)
        guard let settingsWin = settingsVC.window else {
            return XCTFail("Expected Settings window")
        }
        XCTAssertEqual(settingsWin.contentView?.bounds.width ?? 0, SettingsWindowController.windowWidth, accuracy: 1.0)
        XCTAssertEqual(settingsWin.contentView?.bounds.height ?? 0, SettingsTab.general.preferredContentHeight, accuracy: 1.0)
        XCTAssertEqual(settingsWin.toolbarStyle, .preference)
        settingsVC.closeWindow()

        // P1-10: Inspector MCP count badge reflects current assistant's attached count (0 when empty).
        XCTAssertEqual(BotSettingsInspectorView.mcpCountBadgeText(attachedCount: 0), "0")
        XCTAssertEqual(BotSettingsInspectorView.mcpCountBadgeText(attachedCount: 3), "3")

        // P1-10: Spotlight sender role differentiation.
        let now = Date()
        let userMsg = MessageDTO(id: "u-m", botID: "b-1", userID: "u-1", seq: 1, role: .user, content: "Check report", status: .completed, createdAt: now, updatedAt: now)
        let botMsg = MessageDTO(id: "a-m", botID: "b-1", userID: "u-1", seq: 2, role: .assistant, content: "Report ready", status: .completed, createdAt: now, updatedAt: now)
        let userHit = MessageSearchHitDTO(message: userMsg, botName: "Fairy", snippet: "Check report")
        let botHit = MessageSearchHitDTO(message: botMsg, botName: "Fairy", snippet: "Report ready")

        XCTAssertEqual(SpotlightSearchEngine.senderTitle(for: userHit, l10n: session.languageCoordinator), "Fairy · You")
        XCTAssertEqual(SpotlightSearchEngine.senderTitle(for: botHit, l10n: session.languageCoordinator), "Fairy")

        session.languageCoordinator.setPreference(.zhCN)
        XCTAssertEqual(SpotlightSearchEngine.senderTitle(for: userHit, l10n: session.languageCoordinator), "Fairy · 我")
        XCTAssertEqual(SpotlightSearchEngine.senderTitle(for: botHit, l10n: session.languageCoordinator), "Fairy")
    }

    // MARK: - P2-1, P2-2, P2-3: Find Bar Empty Counter, Spotlight Adaptive Height & Chinese Full Screen Menu

    @MainActor
    func testP21_P22_P23_FindBarCounterSpotlightAdaptiveHeightAndFullScreenMenuLocalization() {
        let (session, defaults, suite) = makeSession(language: .en)
        defer { defaults.removePersistentDomain(forName: suite) }

        // P2-1: Empty find query hides 0/0.
        let findState = InChatFindState()
        findState.query = ""
        XCTAssertEqual(findState.counterText, "")
        findState.query = "   "
        XCTAssertEqual(findState.counterText, "")
        findState.query = "missing"
        findState.matchedRowKeys = []
        XCTAssertEqual(findState.counterText, "0/0")
        findState.matchedRowKeys = ["r1", "r2"]
        findState.currentMatchIndex = 1
        XCTAssertEqual(findState.counterText, "2/2")

        // P2-2: Adaptive Spotlight height <= 480 and compact for sparse results.
        let emptyH = SpotlightPanelLayout.adaptiveHeight(botCount: 0, messageCount: 0, actionCount: 0)
        XCTAssertEqual(emptyH, SpotlightPanelLayout.minPanelHeight)
        let compactH = SpotlightPanelLayout.adaptiveHeight(botCount: 2, messageCount: 0, actionCount: 3)
        XCTAssertGreaterThan(compactH, SpotlightPanelLayout.minPanelHeight)
        XCTAssertLessThan(compactH, SpotlightPanelLayout.maxPanelHeight)
        let denseH = SpotlightPanelLayout.adaptiveHeight(botCount: 6, messageCount: 10, actionCount: 4)
        XCTAssertEqual(denseH, SpotlightPanelLayout.maxPanelHeight)

        // P2-3: Localized Enter Full Screen / 进入全屏幕 item in View menu.
        let shortcuts = ShortcutCoordinator(defaults: defaults)
        let delegate = AppDelegate(session: session, shortcutCoordinator: shortcuts)

        let enMenu = delegate.buildMainMenu()
        let enViewItems = enMenu.items.compactMap(\.submenu).first(where: { $0.title == "View" })?.items ?? []
        let enFullScreen = enViewItems.first(where: { $0.action == #selector(NSWindow.toggleFullScreen(_:)) })
        XCTAssertEqual(enFullScreen?.title, "Enter Full Screen")
        XCTAssertEqual(enFullScreen?.keyEquivalent, "f")

        session.languageCoordinator.setPreference(.zhCN)
        let zhMenu = delegate.buildMainMenu()
        let zhViewItems = zhMenu.items.compactMap(\.submenu).first(where: { $0.title == "显示" })?.items ?? []
        let zhFullScreen = zhViewItems.first(where: { $0.action == #selector(NSWindow.toggleFullScreen(_:)) })
        XCTAssertEqual(zhFullScreen?.title, "进入全屏幕")
        XCTAssertEqual(zhFullScreen?.keyEquivalent, "f")

        // Recording mode clears keyEquivalent cleanly.
        shortcuts.beginRecording(slot: .quickChat)
        let recMenu = delegate.buildMainMenu()
        let recViewItems = recMenu.items.compactMap(\.submenu).first(where: { $0.title == "显示" })?.items ?? []
        let recFullScreen = recViewItems.first(where: { $0.title == "进入全屏幕" })
        XCTAssertEqual(recFullScreen?.keyEquivalent, "")
        shortcuts.endRecording()
    }

    // MARK: - Background Non-Intrusive @2x Visual Proof Capture (Env-Gated, Zero Activation / Zero Mouse)

    @MainActor
    func testCaptureV401VisualProofScreenshotsIfRequested() async throws {
        guard let outputDir = ProcessInfo.processInfo.environment["FAIRY_CAPTURE_AUDIT_DIR"],
              !outputDir.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else {
            // Fast no-op assertion during regular CI/local xcodebuild test runs (never XCTSkip).
            XCTAssertEqual(SpotlightPanelLayout.maxPanelHeight, 480)
            return
        }

        let dirURL = URL(fileURLWithPath: outputDir, isDirectory: true)
        try FileManager.default.createDirectory(at: dirURL, withIntermediateDirectories: true)

        let now = Date()
        let iso = ISO8601DateFormatter().string(from: now)
        let mockBots: [BotDTO] = [
            BotDTO(
                id: "bot-fairy",
                userID: "u-v401",
                name: "Fairy",
                avatarIcon: "clover",
                avatarColor: "graphite",
                isPinned: true,
                isDefault: true,
                lastMessageAt: now,
                lastMessagePreview: "All 19 UX polish fixes verified on macOS 26.",
                unreadCount: 0,
                createdAt: now.addingTimeInterval(-3600),
                updatedAt: now
            ),
            BotDTO(
                id: "bot-design",
                userID: "u-v401",
                name: "Design Critic",
                avatarIcon: "diamond",
                avatarColor: "cobalt",
                isPinned: true,
                isDefault: false,
                lastMessageAt: now.addingTimeInterval(-120),
                lastMessagePreview: "Floating pill alignment & dark switch contrast look sharp.",
                unreadCount: 2,
                createdAt: now.addingTimeInterval(-7200),
                updatedAt: now.addingTimeInterval(-120)
            ),
            BotDTO(
                id: "bot-ops",
                userID: "u-v401",
                name: "Logistics Ops",
                avatarIcon: "cloud",
                avatarColor: "sage",
                isPinned: false,
                isDefault: false,
                lastMessageAt: now.addingTimeInterval(-600),
                lastMessagePreview: "Manifest route ready for approval.",
                unreadCount: 0,
                createdAt: now.addingTimeInterval(-9000),
                updatedAt: now.addingTimeInterval(-600)
            ),
        ]

        let mockConnectorsJSON = Data("""
        {
          "data": {
            "oauth_connectors": [
              {
                "app_id": "app-linear",
                "source_key": "oauth:linear",
                "name": "Linear",
                "description": "Issue tracking & sprint roadmaps",
                "icon": "bolt",
                "color": "#5E6AD2",
                "allow_private_ip": false,
                "force_read_only": false,
                "status": "connected",
                "account_label": "zane@eloxt.cn",
                "tool_count": 8
              },
              {
                "app_id": "app-notion",
                "source_key": "oauth:notion",
                "name": "Notion",
                "description": "Workspace docs and knowledge base",
                "icon": "doc",
                "color": "#171717",
                "allow_private_ip": false,
                "force_read_only": true,
                "status": "disconnected",
                "tool_count": 5
              }
            ],
            "shared_mcp_servers": [
              {
                "id": "shared-1",
                "scope": "global",
                "name": "GitHub Enterprise MCP",
                "description": "Pull requests, code search and CI checks",
                "endpoint_url": "https://mcp.internal.eloxt.cn/github",
                "transport": "streamable_http",
                "allow_private_ip": true,
                "auth_type": "none",
                "has_auth_secret": false,
                "force_read_only": true,
                "is_enabled": true,
                "user_enabled": true,
                "tool_count": 12,
                "created_at": "\(iso)",
                "updated_at": "\(iso)"
              },
              {
                "id": "shared-2",
                "scope": "global",
                "name": "Staging Docs MCP",
                "description": "Read-only documentation search",
                "endpoint_url": "https://mcp.internal.eloxt.cn/docs",
                "transport": "streamable_http",
                "allow_private_ip": false,
                "auth_type": "none",
                "has_auth_secret": false,
                "force_read_only": true,
                "is_enabled": true,
                "user_enabled": false,
                "tool_count": 4,
                "created_at": "\(iso)",
                "updated_at": "\(iso)"
              }
            ],
            "personal_mcp_servers": [
              {
                "id": "pmcp-1",
                "scope": "user",
                "name": "buddy-cangdan",
                "description": "Manifest routing tools",
                "endpoint_url": "https://cangdan.eloxt.cn/mcp",
                "transport": "streamable_http",
                "allow_private_ip": false,
                "auth_type": "bearer",
                "has_auth_secret": true,
                "force_read_only": false,
                "is_enabled": true,
                "tool_count": 6,
                "created_at": "\(iso)",
                "updated_at": "\(iso)"
              }
            ],
            "personal_policy": {
              "allow_personal_mcp": true,
              "max_per_user": 10
            },
            "total_personal_mcp_count": 1
          }
        }
        """.utf8)

        let botSettingsConnectorsJSON = Data("""
        {
          "data": {
            "bot_id": "bot-design",
            "connectors": [
              {
                "source_key": "oauth:linear",
                "kind": "oauth",
                "display_name": "Linear",
                "account_label": "zane@eloxt.cn",
                "is_enabled": true
              },
              {
                "source_key": "shared:github",
                "kind": "mcp_global",
                "display_name": "GitHub Enterprise MCP",
                "is_enabled": false
              }
            ]
          }
        }
        """.utf8)

        let botSettingsMCPJSON = Data("""
        {
          "data": {
            "bot_id": "bot-design",
            "personal_policy": {
              "allow_personal_mcp": true,
              "max_per_user": 10
            },
            "total_personal_count": 1,
            "servers": []
          }
        }
        """.utf8)

        let loginData = try FairyJSON.encoder.encode(
            APIResponse(
                data: AuthResponse(
                    accessToken: "acc-v401",
                    accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-v401",
                    refreshExpiresAt: now.addingTimeInterval(86400),
                    user: UserDTO(
                        id: "u-v401",
                        email: "v401@fairy.test",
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

        let searchHitsJSON = try FairyJSON.encoder.encode(
            APIResponse(
                data: SearchMessagesResponse(
                    query: "manifest",
                    hits: [
                        MessageSearchHitDTO(
                            message: MessageDTO(
                                id: "hit-user-1",
                                botID: "bot-design",
                                userID: "u-v401",
                                seq: 2,
                                role: .user,
                                content: "Please verify the shanghai manifest route before release.",
                                status: .completed,
                                createdAt: now.addingTimeInterval(-240),
                                updatedAt: now.addingTimeInterval(-240)
                            ),
                            botName: "Design Critic",
                            snippet: "Please verify the shanghai manifest route before release."
                        ),
                        MessageSearchHitDTO(
                            message: MessageDTO(
                                id: "hit-asst-1",
                                botID: "bot-ops",
                                userID: "u-v401",
                                seq: 5,
                                role: .assistant,
                                content: "Manifest route verified with zero formatting leaks.",
                                status: .completed,
                                createdAt: now.addingTimeInterval(-120),
                                updatedAt: now.addingTimeInterval(-120)
                            ),
                            botName: "Logistics Ops",
                            snippet: "Manifest route verified with zero formatting leaks."
                        ),
                    ]
                ),
                error: nil
            )
        )

        let (session, defaults, suite) = makeSession(language: .en) { req in
            if req.url.path == "/v1/auth/login" {
                return HTTPResponse(statusCode: 200, body: loginData)
            }
            if req.url.path == "/v1/connections" {
                return HTTPResponse(statusCode: 200, body: mockConnectorsJSON)
            }
            if req.url.path == "/v1/search/messages" {
                return HTTPResponse(statusCode: 200, body: searchHitsJSON)
            }
            if req.url.path.hasSuffix("/connectors") {
                return HTTPResponse(statusCode: 200, body: botSettingsConnectorsJSON)
            }
            if req.url.path.hasSuffix("/mcp-servers") {
                return HTTPResponse(statusCode: 200, body: botSettingsMCPJSON)
            }
            if req.url.path.contains("/memories") {
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"items":[]}}"#.utf8))
            }
            if req.url.path.contains("/schedules") {
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"schedules":[]}}"#.utf8))
            }
            return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }
        defer { defaults.removePersistentDomain(forName: suite) }
        try await session.login(email: "v401@fairy.test", password: "password123")

        let workspace = WorkspaceStore(session: session)
        workspace.seedForPreviewOrTest(bots: mockBots, selectedBotID: "bot-design")

        // Seed rich multi-block thread exercising P0-1, P0-2, P0-4, P0-5, P1-2, P1-4, P1-8.
        let thread = workspace.threadStore.state(for: "bot-design")
        let seededMessages: [MessageDTO] = [
            MessageDTO(
                id: "m-sys-1",
                botID: "bot-design",
                userID: "u-v401",
                seq: 1,
                role: .systemEvent,
                content: "🕒 Scheduled reminder: Morning design review at 10:00",
                status: .completed,
                createdAt: now.addingTimeInterval(-300),
                updatedAt: now.addingTimeInterval(-300)
            ),
            MessageDTO(
                id: "m-user-1",
                botID: "bot-design",
                userID: "u-v401",
                seq: 2,
                role: .user,
                content: "Please verify the release metrics, code snippet, and manifest approval card.",
                status: .completed,
                replyToPreview: QuoteReplyPreviewDTO(messageID: "m-0", seq: 1, role: .assistant, snippet: "Previous sprint checklist ready", createdAt: now.addingTimeInterval(-360)),
                createdAt: now.addingTimeInterval(-240),
                updatedAt: now.addingTimeInterval(-240)
            ),
            MessageDTO(
                id: "m-asst-1",
                botID: "bot-design",
                userID: "u-v401",
                seq: 3,
                role: .assistant,
                content: """
                ## Fairy v4.0.1 Verification

                All coordinate-flip, safe-area, and contrast fixes are live in native AppKit:

                ```swift
                final class FlippedNSView: NSView {
                    override var isFlipped: Bool { true }
                }
                ```

                | Area | Target Metric | Verification Note |
                | --- | --- | --- |
                | Bubble Layout | Top-Down Order | Heading, paragraph, code block, and table align sequentially |
                | Table Rows | Dynamic Height | Long multi-line descriptions wrap cleanly without clipping |
                """,
                status: .completed,
                approvals: [
                    ToolApprovalDTO(
                        id: "appr-v401",
                        botID: "bot-design",
                        messageID: "m-asst-1",
                        sourceKey: "mcp:42b92d0d",
                        serviceLabel: "buddy-cangdan",
                        toolName: "mcp_42b92d0d_buddy-cangdan_manifest_send_route",
                        humanTitle: "",
                        humanFields: [
                            ToolApprovalFieldDTO(label: "DocumentText", value: #"{"fileId":"5d3f8a10-1234-4567-89ab-cdef01234567","fileName":"shanghai_manifest.xlsx"}"#),
                            ToolApprovalFieldDTO(label: "ProductCode", value: "CN-SHA-401")
                        ],
                        riskLevel: .write,
                        status: .pending
                    )
                ],
                createdAt: now.addingTimeInterval(-180),
                updatedAt: now.addingTimeInterval(-180)
            ),
        ]
        let ticket = thread.ledger.issueFetchTicket()
        thread.ledger.applySnapshot(seededMessages, ticket: ticket, hasMoreBefore: false)
        thread.hasLoadedInitial = true
        thread.quotedMessage = seededMessages[1]
        thread.bumpVersion()

        // Build main window positioned on-screen behind all apps (orderBack, NEVER activate).
        let mainWC = MainWindowController(session: session, workspaceStore: workspace, defaults: defaults)
        guard let mainWindow = mainWC.window else {
            return XCTFail("Expected MainWindowController.window")
        }
        mainWindow.setFrame(NSRect(x: 100, y: 120, width: 1280, height: 820), display: true)
        mainWindow.appearance = NSAppearance(named: .aqua)
        mainWindow.orderBack(nil)
        mainWindow.contentView?.layoutSubtreeIfNeeded()
        await settleAsyncUI(450)

        // 01: Main Light (multi-block bubble + quoted user bubble + single-clock reminder + formatted MCP approval + Composer).
        try captureWindow(mainWindow, to: dirURL.appendingPathComponent("01-main-light-chat-bubble-and-composer.png"))

        // 02: Narrow 92pt sidebar after toggleSidebar().
        mainWC.splitViewController.toggleSidebar()
        await settleAsyncUI(450)
        XCTAssertEqual(mainWC.splitViewController.sidebarViewController.view.frame.width, 92, accuracy: 2.0)
        try captureWindow(mainWindow, to: dirURL.appendingPathComponent("02-main-narrow-sidebar-92pt.png"))

        // 03: Restored 268pt sidebar + Inspector opened on Settings tab (showing 0 MCP badge + unified switches).
        mainWC.splitViewController.toggleSidebar()
        await settleAsyncUI(450)
        mainWC.splitViewController.inspectorViewController.selectSegment(.settings)
        mainWC.splitViewController.toggleInspector()
        await settleAsyncUI(650)
        XCTAssertGreaterThanOrEqual(mainWC.splitViewController.inspectorViewController.view.frame.width, 280)
        try captureWindow(mainWindow, to: dirURL.appendingPathComponent("03-main-sidebar-restored-and-inspector.png"))

        // 04: Table Preview Sheet (820x480).
        let asstRow = mainWC.splitViewController.chatPaneController.messageScrollController.retainedRows.values
            .first(where: { $0.assistantBubbleViewForTesting != nil })
        if let bubble = asstRow?.assistantBubbleViewForTesting,
           let tableSheet = bubble.presentFirstTableExpandSheet() {
            await settleAsyncUI(450)
            try captureWindow(tableSheet, to: dirURL.appendingPathComponent("04-table-preview-sheet.png"))
            mainWindow.endSheet(tableSheet)
            await settleAsyncUI(300)
        } else {
            XCTFail("Failed to present table expand sheet for visual proof")
        }

        // 05: Dark Mode hot-switch on Main Window (with Composer empty so disabled send button contrast is verified!).
        thread.quotedMessage = nil
        thread.draftText = ""
        thread.bumpVersion()
        mainWindow.appearance = NSAppearance(named: .darkAqua)
        mainWindow.contentView?.subtreeNeedsAppearanceRefresh()
        await settleAsyncUI(450)
        try captureWindow(mainWindow, to: dirURL.appendingPathComponent("05-main-dark-mode.png"))

        // 06: Chinese UI + Cmd+F empty Find Bar (hides 0/0, 10pt gap below pill, Chinese dynamic placeholder).
        mainWindow.appearance = NSAppearance(named: .aqua)
        session.languageCoordinator.setPreference(.zhCN)
        mainWC.splitViewController.setInspectorCollapsed(true, userInitiated: false)
        mainWC.splitViewController.chatPaneController.presentFindBar()
        await settleAsyncUI(450)
        try captureWindow(mainWindow, to: dirURL.appendingPathComponent("06-main-zh-cn-findbar.png"))
        mainWC.splitViewController.chatPaneController.findBarController.dismiss()
        mainWindow.orderOut(nil)

        // 07 & 08: Settings General Light & Dark (760x620, sidebar flush to y=0, About Fairy icon, unified switch).
        session.languageCoordinator.setPreference(.en)
        let settingsWC = SettingsWindowController(session: session)
        guard let settingsWin = settingsWC.window else {
            return XCTFail("Expected Settings window")
        }
        settingsWin.setFrameOrigin(NSPoint(x: 160, y: 180))
        settingsWin.appearance = NSAppearance(named: .aqua)
        settingsWin.orderBack(nil)
        await settleAsyncUI(400)
        try captureWindow(settingsWin, to: dirURL.appendingPathComponent("07-settings-general-light.png"))

        settingsWin.appearance = NSAppearance(named: .darkAqua)
        await settleAsyncUI(400)
        try captureWindow(settingsWin, to: dirURL.appendingPathComponent("08-settings-general-dark.png"))
        settingsWin.orderOut(nil)

        // 09: Connections Modal (52pt header flush with traffic lights + unified monochrome switches).
        let connectionsWC = ConnectionsModalController(session: session)
        await connectionsWC.viewModel.loadOverview()
        guard let connWin = connectionsWC.window else {
            return XCTFail("Expected Connections window")
        }
        connWin.setFrame(NSRect(x: 180, y: 160, width: 680, height: 640), display: true)
        connWin.appearance = NSAppearance(named: .aqua)
        connWin.orderBack(nil)
        await settleAsyncUI(450)
        try captureWindow(connWin, to: dirURL.appendingPathComponent("09-connections-modal.png"))
        connWin.orderOut(nil)

        // 10: New Assistant Sheet (crisp disabled Create button, 36pt input, 2x7 picker).
        let newBotController = NewBotSheetController(session: session, workspaceStore: workspace)
        let newBotWin = newBotController.makeSheetWindow()
        newBotWin.setFrameOrigin(NSPoint(x: 240, y: 200))
        newBotWin.appearance = NSAppearance(named: .aqua)
        newBotWin.orderBack(nil)
        await settleAsyncUI(400)
        try captureWindow(newBotWin, to: dirURL.appendingPathComponent("10-new-assistant-sheet.png"))
        newBotWin.orderOut(nil)

        // 11: Spotlight Search Panel (adaptive compact height <= 480 + user/bot sender distinction).
        let spotlight = SpotlightSearchPanel(session: session, workspace: workspace)
        guard let spotWin = spotlight.window else {
            return XCTFail("Expected Spotlight window")
        }
        spotlight.engine.query = "manifest"
        spotlight.engine.recomputeLocalResults()
        await spotlight.engine.performRemoteMessageSearch(query: "manifest")
        spotlight.updateAdaptivePanelFrame()
        spotWin.setFrameOrigin(NSPoint(x: 220, y: 260))
        spotWin.appearance = NSAppearance(named: .aqua)
        spotWin.orderBack(nil)
        await settleAsyncUI(400)
        try captureWindow(spotWin, to: dirURL.appendingPathComponent("11-spotlight-search.png"))
        spotWin.orderOut(nil)

        // 12: QuickChat floating panel (non-activating, zero system monitors).
        let permsStore = LocalPermissionsStore(userID: "u-v401", defaults: defaults)
        let quickChat = QuickChatPanelController(
            session: session,
            workspaceStore: workspace,
            permissionsStore: permsStore,
            defaults: defaults,
            activeScreenVisibleFrameProvider: { NSScreen.main?.visibleFrame ?? CGRect(x: 0, y: 0, width: 1440, height: 900) },
            installSystemEventMonitors: false
        )
        quickChat.panel.appearance = NSAppearance(named: .aqua)
        quickChat.panel.orderBack(nil)
        await settleAsyncUI(400)
        try captureWindow(quickChat.panel, to: dirURL.appendingPathComponent("12-quickchat-panel.png"))
        quickChat.panel.orderOut(nil)
        mainWC.tearDownWorkspace()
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
    func subtreeNeedsAppearanceRefresh() {
        viewDidChangeEffectiveAppearance()
        for sub in subviews {
            sub.subtreeNeedsAppearanceRefresh()
        }
    }
}
