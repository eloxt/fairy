import AppKit
import FairyCore
@testable import Fairy
import Foundation
import SwiftUI
import XCTest

private actor StandaloneTableMockTransport: HTTPTransport {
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

final class StandaloneTableCardTests: XCTestCase {
    @MainActor
    private func makeSession(
        language: FairyLanguagePreference = .en,
        transportHandler: (@Sendable (HTTPRequest) async throws -> HTTPResponse)? = nil
    ) -> (session: AppSessionController, defaults: UserDefaults, suite: String) {
        let suite = "com.eloxt.fairy.tests.standalone-table.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        let l10n = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        l10n.setPreference(language)

        let resolvedTransport: any HTTPTransport
        if let transportHandler {
            resolvedTransport = StandaloneTableMockTransport(handler: transportHandler)
        } else {
            resolvedTransport = StandaloneTableMockTransport { _ in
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
    private func settleAsyncUI(_ milliseconds: UInt64 = 250) async {
        try? await Task.sleep(nanoseconds: milliseconds * 1_000_000)
        await Task.yield()
    }

    @MainActor
    private func pumpRunLoop(_ seconds: TimeInterval = 0.08) {
        RunLoop.main.run(until: Date().addingTimeInterval(seconds))
    }

    private func makeMessage(
        id: String,
        botID: String = "bot-1",
        seq: Int64,
        role: MessageRole = .assistant,
        content: String,
        status: MessageStatus = .completed,
        replyToPreview: QuoteReplyPreviewDTO? = nil,
        attachments: [AttachmentDTO]? = nil,
        createdAt: Date = Date()
    ) -> MessageDTO {
        MessageDTO(
            id: id,
            botID: botID,
            userID: "u-1",
            seq: seq,
            role: role,
            content: content,
            status: status,
            replyToPreview: replyToPreview,
            attachments: attachments,
            createdAt: createdAt,
            updatedAt: createdAt
        )
    }

    private func layerAlpha(_ cgColor: CGColor?) -> CGFloat {
        guard let cgColor else { return 0 }
        return cgColor.alpha
    }

    @MainActor
    private func findSubview(named typeName: String, in root: NSView) -> NSView? {
        if String(describing: type(of: root)) == typeName {
            return root
        }
        for sub in root.subviews {
            if let hit = findSubview(named: typeName, in: sub) {
                return hit
            }
        }
        return nil
    }

    @MainActor
    private func retainedRow(forMessageID messageID: String, in scrollCtrl: MessageScrollController) -> MessageRowView? {
        if let exact = scrollCtrl.retainedRows[messageID] {
            return exact
        }
        return scrollCtrl.retainedRows.first(where: { $0.key.hasSuffix(":\(messageID)") || $0.key.contains(messageID) })?.value
    }

    // MARK: - 1. Pure Single Table Standalone Card Chrome, Widened Width & Streaming Transitions

    @MainActor
    func test01_PureSingleTableRendersAsStandaloneCardWithZeroBubbleChromeAndStreamingTransitions() throws {
        let (session, defaults, suite) = makeSession()
        defer { defaults.removePersistentDomain(forName: suite) }

        // Spec token check: TableView corner radius upgraded to r12.
        XCTAssertEqual(FairyMacMarkdownTheme.default.table.cornerRadius, 12, accuracy: 0.01)

        let pureTableMarkdown = """
        | Region | P50 Latency | P99 Latency | Uptime | Active Nodes |
        | --- | ---: | ---: | ---: | ---: |
        | us-west-2 | 18 ms | 42 ms | 99.99% | 48 |
        | eu-central-1 | 24 ms | 57 ms | 99.98% | 36 |
        | ap-northeast-1 | 21 ms | 49 ms | 99.99% | 32 |
        """

        let window = NSWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 960, height: 600),
            styleMask: [.titled, .closable],
            backing: .buffered,
            defer: false
        )
        window.isReleasedWhenClosed = false
        window.appearance = NSAppearance(named: .aqua)
        let root = FlippedNSView(frame: NSRect(x: 0, y: 0, width: 960, height: 600))
        window.contentView = root
        defer {
            window.orderOut(nil)
            window.close()
        }

        let row = MessageRowView(rowKey: "msg-pure-table", session: session, callbacks: MessageRowCallbacks())
        let msg = makeMessage(id: "msg-pure-table", seq: 1, content: pureTableMarkdown)
        _ = row.configure(
            keyedMessage: KeyedMessage(id: msg.id, message: msg, displayContent: msg.content),
            botColor: .graphite,
            showGroupRetry: false,
            isHighlighted: false,
            containerWidth: 924
        )
        row.frame = NSRect(x: 0, y: 0, width: 924, height: row.measuredHeight)
        root.addSubview(row)
        root.layoutSubtreeIfNeeded()

        let bubble = try XCTUnwrap(row.assistantBubbleViewForTesting)
        XCTAssertTrue(bubble.isStandaloneTableCard, "Pure single Markdown table must render as standalone card")
        XCTAssertTrue(bubble.markdownStreamViewForTesting.isSingleTableDocument)
        XCTAssertEqual(bubble.markdownStreamViewForTesting.embeddedTableViewsForTesting.count, 1)

        // Outer gray bubble shell and padding must be completely stripped.
        XCTAssertEqual(layerAlpha(bubble.bubbleContainerForTesting.layer?.backgroundColor), 0, accuracy: 0.001)
        XCTAssertEqual(bubble.bubbleContainerForTesting.layer?.cornerRadius ?? -1, 0, accuracy: 0.001)
        XCTAssertEqual(bubble.bubbleContainerForTesting.layer?.borderWidth ?? -1, 0, accuracy: 0.001)
        XCTAssertEqual(bubble.markdownStreamViewForTesting.frame.origin.x, 0, accuracy: 0.5)
        XCTAssertEqual(bubble.markdownStreamViewForTesting.frame.origin.y, 0, accuracy: 0.5)

        // Wide viewport widens standalone table card beyond 560pt up to readingColumnMaxWidth (700pt).
        XCTAssertGreaterThan(bubble.frame.width, AssistantBubbleRowView.maxBubbleWidth)
        XCTAssertEqual(bubble.frame.width, MessageScrollController.readingColumnMaxWidth, accuracy: 1.0)

        // Hover bar sits strictly outside the widened card with zero overlap and zero right-edge clip.
        row.setHoverActive(true)
        XCTAssertTrue(row.isHoverBarVisibleForTesting)
        let bubbleFrame = row.bubbleFrameInRowForTesting
        let hoverFrame = row.hoverActionBarFrameForTesting
        XCTAssertFalse(hoverFrame.intersects(bubbleFrame), "Hover bar must never overlap standalone table card")
        XCTAssertGreaterThanOrEqual(hoverFrame.minX, bubbleFrame.maxX + 7.5)
        XCTAssertLessThanOrEqual(hoverFrame.maxX, 924 - 7.5)

        // Streaming lifecycle transitions on same row:
        // Phase A: single incomplete header line -> standard gray bubble (not standalone).
        let streamRow = MessageRowView(rowKey: "msg-stream-table", session: session, callbacks: MessageRowCallbacks())
        let phaseA = makeMessage(id: "msg-stream-table", seq: 2, content: "| Metric | Value |", status: .streaming)
        _ = streamRow.configure(
            keyedMessage: KeyedMessage(id: phaseA.id, message: phaseA, displayContent: phaseA.content),
            botColor: .graphite,
            showGroupRetry: false,
            isHighlighted: false,
            containerWidth: 924
        )
        streamRow.frame = NSRect(x: 0, y: 260, width: 924, height: streamRow.measuredHeight)
        root.addSubview(streamRow)
        root.layoutSubtreeIfNeeded()

        let streamBubble = try XCTUnwrap(streamRow.assistantBubbleViewForTesting)
        XCTAssertFalse(streamBubble.isStandaloneTableCard, "Single header line must stay standard gray bubble")
        XCTAssertGreaterThan(layerAlpha(streamBubble.bubbleContainerForTesting.layer?.backgroundColor), 0.9)
        XCTAssertEqual(streamBubble.bubbleContainerForTesting.layer?.cornerRadius ?? 0, AssistantBubbleRowView.bubbleCornerRadius, accuracy: 0.5)

        // Phase B: complete pure table arrives -> promotes cleanly to widened standalone card.
        let phaseB = makeMessage(id: "msg-stream-table", seq: 2, content: pureTableMarkdown, status: .streaming)
        _ = streamRow.configure(
            keyedMessage: KeyedMessage(id: phaseB.id, message: phaseB, displayContent: phaseB.content),
            botColor: .graphite,
            showGroupRetry: false,
            isHighlighted: false,
            containerWidth: 924
        )
        pumpRunLoop(0.05)
        streamRow.layoutSubtreeIfNeeded()
        XCTAssertTrue(streamBubble.isStandaloneTableCard, "Complete streamed pure table must promote to standalone card")
        XCTAssertEqual(layerAlpha(streamBubble.bubbleContainerForTesting.layer?.backgroundColor), 0, accuracy: 0.001)
        XCTAssertGreaterThan(streamBubble.frame.width, AssistantBubbleRowView.maxBubbleWidth)

        // Phase C: trailing prose arrives -> reverts cleanly to standard gray bubble (<= 560pt, r16, 14/11 padding).
        let phaseCContent = pureTableMarkdown + "\n\nAll regions remain within SLO targets."
        let phaseC = makeMessage(id: "msg-stream-table", seq: 2, content: phaseCContent, status: .completed)
        _ = streamRow.configure(
            keyedMessage: KeyedMessage(id: phaseC.id, message: phaseC, displayContent: phaseC.content),
            botColor: .graphite,
            showGroupRetry: false,
            isHighlighted: false,
            containerWidth: 924
        )
        pumpRunLoop(0.05)
        streamRow.layoutSubtreeIfNeeded()
        XCTAssertFalse(streamBubble.isStandaloneTableCard, "Trailing prose must revert standalone card back to gray bubble")
        XCTAssertGreaterThan(layerAlpha(streamBubble.bubbleContainerForTesting.layer?.backgroundColor), 0.9)
        XCTAssertEqual(streamBubble.bubbleContainerForTesting.layer?.cornerRadius ?? 0, AssistantBubbleRowView.bubbleCornerRadius, accuracy: 0.5)
        XCTAssertEqual(streamBubble.markdownStreamViewForTesting.frame.origin.x, AssistantBubbleRowView.bubblePaddingH, accuracy: 0.5)
        XCTAssertEqual(streamBubble.markdownStreamViewForTesting.frame.origin.y, AssistantBubbleRowView.bubblePaddingV, accuracy: 0.5)
        XCTAssertLessThanOrEqual(streamBubble.frame.width, AssistantBubbleRowView.maxBubbleWidth + 0.5)
    }

    // MARK: - 2. Narrow-Window Hover Clearance (340pt centerMinWidth & 299.5pt Popout+Inspector)

    @MainActor
    func test02_NarrowWindowHoverClearanceZeroOverlapZeroClip() throws {
        let (session, defaults, suite) = makeSession()
        defer { defaults.removePersistentDomain(forName: suite) }

        let tableMarkdown = """
        | Service | Status | Latency | Owner |
        | --- | --- | ---: | --- |
        | Gateway | Healthy | 14 ms | Platform |
        | Realtime | Healthy | 19 ms | Core |
        """

        let window = NSWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 420, height: 500),
            styleMask: [.titled, .closable],
            backing: .buffered,
            defer: false
        )
        window.isReleasedWhenClosed = false
        let root = FlippedNSView(frame: NSRect(x: 0, y: 0, width: 420, height: 500))
        window.contentView = root
        defer {
            window.orderOut(nil)
            window.close()
        }

        // Check both 340pt (centerMinWidth) and 299.5pt (520pt Popout + 220pt inline Inspector).
        for containerWidth in [CGFloat(340), CGFloat(299.5), CGFloat(760)] {
            let row = MessageRowView(rowKey: "narrow-\(Int(containerWidth))", session: session, callbacks: MessageRowCallbacks())
            let msg = makeMessage(id: "narrow-\(Int(containerWidth))", seq: 1, content: tableMarkdown)
            _ = row.configure(
                keyedMessage: KeyedMessage(id: msg.id, message: msg, displayContent: msg.content),
                botColor: .graphite,
                showGroupRetry: false,
                isHighlighted: false,
                containerWidth: containerWidth
            )
            row.frame = NSRect(x: 0, y: 0, width: containerWidth, height: row.measuredHeight)
            root.addSubview(row)
            row.setHoverActive(true)
            root.layoutSubtreeIfNeeded()

            let bubble = try XCTUnwrap(row.assistantBubbleViewForTesting)
            XCTAssertTrue(bubble.isStandaloneTableCard, "Standalone table must stay active at width \(containerWidth)")
            XCTAssertTrue(row.isHoverBarVisibleForTesting, "Hover bar must remain visible at width \(containerWidth)")

            let bubbleFrame = row.bubbleFrameInRowForTesting
            let hoverFrame = row.hoverActionBarFrameForTesting
            XCTAssertGreaterThanOrEqual(bubbleFrame.width, 180, "Table card width must remain readable at \(containerWidth)")
            XCTAssertFalse(
                hoverFrame.intersects(bubbleFrame),
                "Hover bar \(hoverFrame) must not overlap standalone table card \(bubbleFrame) at width \(containerWidth)"
            )
            XCTAssertGreaterThanOrEqual(
                hoverFrame.minX,
                bubbleFrame.maxX + 7.5,
                "Must keep >= 8pt gap between standalone table card and hover bar at width \(containerWidth)"
            )
            XCTAssertLessThanOrEqual(
                hoverFrame.maxX,
                containerWidth - 7.5,
                "Hover bar must not clip right viewport edge at width \(containerWidth)"
            )
            if containerWidth == 340 {
                XCTAssertGreaterThanOrEqual(bubbleFrame.width, 240, "340pt centerMinWidth should yield >= 240pt table width (248pt)")
            }

            row.removeFromSuperview()
        }
    }

    // MARK: - 3. Non-Pure, Reply-Quoted, Attachment & QuickChat Guards

    @MainActor
    func test03_MixedReplyAttachmentAndQuickChatGuardsPreserveStandardGrayBubble() throws {
        let (session, defaults, suite) = makeSession()
        defer { defaults.removePersistentDomain(forName: suite) }

        let now = Date()
        let pureTable = """
        | Env | Release | Result |
        | --- | --- | --- |
        | Staging | v4.3.0 | Pass |
        | Prod | v4.3.0 | Pass |
        """
        let mixedProseAndTable = "Here is the rollout status:\n\n" + pureTable
        let twoTables = pureTable + "\n\n" + pureTable

        let window = NSWindow(
            contentRect: NSRect(x: -2400, y: 200, width: 960, height: 600),
            styleMask: [.titled, .closable],
            backing: .buffered,
            defer: false
        )
        window.isReleasedWhenClosed = false
        window.appearance = NSAppearance(named: .aqua)
        let root = FlippedNSView(frame: NSRect(x: 0, y: 0, width: 960, height: 600))
        window.contentView = root
        defer {
            window.orderOut(nil)
            window.close()
        }

        let quotePreview = QuoteReplyPreviewDTO(
            messageID: "msg-user-0",
            seq: 1,
            role: .user,
            snippet: "Can you confirm staging and prod status?",
            createdAt: now.addingTimeInterval(-30)
        )
        let attachment = AttachmentDTO(
            id: "att-1",
            botID: "bot-1",
            kind: .image,
            filename: "metrics.png",
            mimeType: "image/png",
            sizeBytes: 12_345,
            contentURL: "https://example.com/metrics.png",
            status: .attached,
            createdAt: now
        )

        let guardedCases: [(name: String, message: MessageDTO, expectQuoteLabel: Bool)] = [
            ("mixed-prose-table", makeMessage(id: "g-mixed", seq: 2, content: mixedProseAndTable), false),
            ("two-tables", makeMessage(id: "g-two", seq: 3, content: twoTables), false),
            ("pure-table-with-reply", makeMessage(id: "g-reply", seq: 4, content: pureTable, replyToPreview: quotePreview), true),
            ("pure-table-with-attachment", makeMessage(id: "g-att", seq: 5, content: pureTable, attachments: [attachment]), false),
        ]

        for testCase in guardedCases {
            let row = MessageRowView(rowKey: testCase.message.id, session: session, callbacks: MessageRowCallbacks())
            _ = row.configure(
                keyedMessage: KeyedMessage(
                    id: testCase.message.id,
                    message: testCase.message,
                    displayContent: testCase.message.content
                ),
                botColor: .graphite,
                showGroupRetry: false,
                isHighlighted: false,
                containerWidth: 924
            )
            row.frame = NSRect(x: 0, y: 0, width: 924, height: row.measuredHeight)
            root.addSubview(row)
            root.layoutSubtreeIfNeeded()

            let bubble = try XCTUnwrap(row.assistantBubbleViewForTesting, "Missing bubble for \(testCase.name)")
            XCTAssertFalse(bubble.isStandaloneTableCard, "\(testCase.name) must NEVER strip standard gray bubble")
            XCTAssertGreaterThan(
                layerAlpha(bubble.bubbleContainerForTesting.layer?.backgroundColor),
                0.9,
                "\(testCase.name) must preserve opaque gray bubble background"
            )
            XCTAssertEqual(
                bubble.bubbleContainerForTesting.layer?.cornerRadius ?? 0,
                AssistantBubbleRowView.bubbleCornerRadius,
                accuracy: 0.5,
                "\(testCase.name) must keep r16 bubble corner radius"
            )
            XCTAssertLessThanOrEqual(
                bubble.frame.width,
                AssistantBubbleRowView.maxBubbleWidth + 0.5,
                "\(testCase.name) must stay capped at 560pt standard bubble width"
            )
            XCTAssertEqual(
                bubble.markdownStreamViewForTesting.frame.origin.x,
                AssistantBubbleRowView.bubblePaddingH,
                accuracy: 0.5,
                "\(testCase.name) must keep 14pt horizontal bubble padding"
            )
            if testCase.expectQuoteLabel {
                let quoteLabel = try XCTUnwrap(bubble.quoteLabelForTesting, "Reply-quoted table bubble must render quote preview")
                XCTAssertEqual(quoteLabel.stringValue, quotePreview.snippet)
                XCTAssertLessThan(quoteLabel.frame.maxY, bubble.markdownStreamViewForTesting.frame.minY)
            }
            row.removeFromSuperview()
        }

        // Direct opt-out via allowsStandaloneTableCard == false also preserves gray bubble.
        let optedOut = AssistantBubbleRowView(session: session)
        optedOut.configure(
            messageID: "g-opt-out",
            markdown: pureTable,
            isStreaming: false,
            maxWidth: 700,
            allowsStandaloneTableCard: false,
            onAsyncRelayout: {}
        )
        XCTAssertFalse(optedOut.isStandaloneTableCard)
        XCTAssertLessThanOrEqual(optedOut.measuredSize.width, AssistantBubbleRowView.maxBubbleWidth + 0.5)

        // QuickChat compact fallback stays completely separate (SwiftUI compact bubble, zero AssistantBubbleRowView).
        let bot = BotDTO(id: "b-qc", userID: "u-1", name: "Fairy", isPinned: true, isDefault: true, createdAt: now, updatedAt: now)
        let workspace = WorkspaceStore(session: session, defaults: defaults)
        workspace.seedForPreviewOrTest(bots: [bot], selectedBotID: bot.id)
        let thread = workspace.threadStore.state(for: bot.id)
        let ticket = thread.ledger.issueFetchTicket()
        let qcMsg = makeMessage(id: "qc-table", botID: bot.id, seq: 1, content: pureTable)
        thread.ledger.applySnapshot([qcMsg], ticket: ticket, hasMoreBefore: false)
        thread.hasLoadedInitial = true
        thread.bumpVersion()

        let qcController = QuickChatSessionController(
            session: session,
            workspaceStore: workspace,
            permissionsStore: LocalPermissionsStore()
        )
        qcController.selectBot(id: bot.id)
        let hosting = NSHostingView(rootView: QuickChatContentView(controller: qcController, onOpenInMainWindow: { _ in }))
        hosting.frame = NSRect(x: 0, y: 0, width: 640, height: 360)
        root.addSubview(hosting)
        root.layoutSubtreeIfNeeded()
        XCTAssertNil(findSubview(named: "AssistantBubbleRowView", in: hosting), "QuickChat must keep its standard compact SwiftUI bubble fallback")
    }

    // MARK: - 4. First-Frame Forced-Light & Dynamic Dark Pure Neutral Gray Pixel Verification

    @MainActor
    func test04_FirstFrameLightAndDarkStandaloneTablePureNeutralGrayPixels() async throws {
        let (session, defaults, suite) = makeSession(language: .en)
        defer { defaults.removePersistentDomain(forName: suite) }

        let now = Date()
        let bot = BotDTO(id: "b-pixel", userID: "u-1", name: "Fairy", isPinned: true, isDefault: true, createdAt: now, updatedAt: now)
        let workspace = WorkspaceStore(session: session, defaults: defaults)
        workspace.seedForPreviewOrTest(bots: [bot], selectedBotID: bot.id)

        let thread = workspace.threadStore.state(for: bot.id)
        let ticket = thread.ledger.issueFetchTicket()
        // Short cell labels leave generous right-half background area inside GridView for exact pixel sampling.
        let pixelTableMsg = makeMessage(
            id: "m-pixel-table",
            botID: bot.id,
            seq: 1,
            content: """
            | A | B |
            | --- | --- |
            | 1 | 2 |
            """,
            createdAt: now
        )
        thread.ledger.applySnapshot([pixelTableMsg], ticket: ticket, hasMoreBefore: false)
        thread.hasLoadedInitial = true
        thread.bumpVersion()

        // Simulate a macOS Dark Mode host drawing context while forcing window to Light (.aqua).
        let darkHost = try XCTUnwrap(NSAppearance(named: .darkAqua))
        var mainWC: MainWindowController!
        darkHost.performAsCurrentDrawingAppearance {
            mainWC = MainWindowController(session: session, workspaceStore: workspace, defaults: defaults)
            if let win = mainWC.window {
                win.setFrame(NSRect(x: 100, y: 120, width: 1080, height: 700), display: false)
                win.appearance = NSAppearance(named: .aqua)
                win.orderBack(nil)
                win.contentView?.layoutSubtreeIfNeeded()
                win.displayIfNeeded()
            }
        }
        defer { mainWC.tearDownWorkspace() }
        let mainWin = try XCTUnwrap(mainWC.window)
        await settleAsyncUI(200)
        mainWin.contentView?.layoutSubtreeIfNeeded()
        mainWin.displayIfNeeded()

        let scrollCtrl = mainWC.splitViewController.chatPaneController.messageScrollController
        let row = try XCTUnwrap(retainedRow(forMessageID: "m-pixel-table", in: scrollCtrl))
        let assistantBubble = try XCTUnwrap(row.assistantBubbleViewForTesting)
        XCTAssertTrue(assistantBubble.isStandaloneTableCard)
        let tableView = try XCTUnwrap(assistantBubble.markdownStreamViewForTesting.embeddedTableViewsForTesting.first)
        let gridView = try XCTUnwrap(findSubview(named: "GridView", in: tableView), "Expected GridView inside TableView")

        let lightPixels = try sampleGridHeaderAndCellPixels(of: gridView)
        // Expected Light tokens: header #EFEFEF (239/255), cell #FAFAFA (250/255), pure neutral R==G==B.
        let expectedLightHeader: CGFloat = 239.0 / 255.0
        let expectedLightCell: CGFloat = 250.0 / 255.0
        XCTAssertLessThanOrEqual(
            abs(lightPixels.header.r - expectedLightHeader),
            4.0 / 255.0,
            "First-frame Light table header must render #EFEFEF (~0.937), got RGB=\(lightPixels.header)"
        )
        XCTAssertLessThanOrEqual(abs(lightPixels.header.r - lightPixels.header.g), 2.0 / 255.0)
        XCTAssertLessThanOrEqual(abs(lightPixels.header.g - lightPixels.header.b), 2.0 / 255.0)

        XCTAssertLessThanOrEqual(
            abs(lightPixels.cell.r - expectedLightCell),
            4.0 / 255.0,
            "First-frame Light table cell must render #FAFAFA (~0.980), got RGB=\(lightPixels.cell)"
        )
        XCTAssertLessThanOrEqual(abs(lightPixels.cell.r - lightPixels.cell.g), 2.0 / 255.0)
        XCTAssertLessThanOrEqual(abs(lightPixels.cell.g - lightPixels.cell.b), 2.0 / 255.0)

        // Dynamic appearance switch to Dark -> header #272727 (39/255), cell #1B1B1B (27/255).
        mainWin.appearance = NSAppearance(named: .darkAqua)
        await settleAsyncUI(180)
        mainWin.contentView?.layoutSubtreeIfNeeded()
        mainWin.displayIfNeeded()

        let darkTableView = try XCTUnwrap(assistantBubble.markdownStreamViewForTesting.embeddedTableViewsForTesting.first)
        let darkGridView = try XCTUnwrap(findSubview(named: "GridView", in: darkTableView))
        let darkPixels = try sampleGridHeaderAndCellPixels(of: darkGridView)
        let expectedDarkHeader: CGFloat = 39.0 / 255.0
        let expectedDarkCell: CGFloat = 27.0 / 255.0
        XCTAssertLessThanOrEqual(
            abs(darkPixels.header.r - expectedDarkHeader),
            4.0 / 255.0,
            "Dark table header must render #272727 (~0.153), got RGB=\(darkPixels.header)"
        )
        XCTAssertLessThanOrEqual(abs(darkPixels.header.r - darkPixels.header.g), 2.0 / 255.0)
        XCTAssertLessThanOrEqual(abs(darkPixels.header.g - darkPixels.header.b), 2.0 / 255.0)

        XCTAssertLessThanOrEqual(
            abs(darkPixels.cell.r - expectedDarkCell),
            4.0 / 255.0,
            "Dark table cell must render #1B1B1B (~0.106), got RGB=\(darkPixels.cell)"
        )
        XCTAssertLessThanOrEqual(abs(darkPixels.cell.r - darkPixels.cell.g), 2.0 / 255.0)
        XCTAssertLessThanOrEqual(abs(darkPixels.cell.g - darkPixels.cell.b), 2.0 / 255.0)
    }

    @MainActor
    private func sampleGridHeaderAndCellPixels(
        of gridView: NSView
    ) throws -> (
        header: (r: CGFloat, g: CGFloat, b: CGFloat),
        cell: (r: CGFloat, g: CGFloat, b: CGFloat)
    ) {
        let bounds = gridView.bounds
        XCTAssertGreaterThan(bounds.width, 80)
        XCTAssertGreaterThan(bounds.height, 44)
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
            throw NSError(domain: "StandaloneTableTests", code: 1)
        }
        rep.size = bounds.size
        gridView.cacheDisplay(in: bounds, to: rep)

        // Sample near right side (14pt inset from right edge) away from short left-aligned cell text.
        // Header row sits in the top quarter; data row sits in the bottom quarter (2-row grid).
        let sampleX = min(pixelW - 1, max(0, pixelW - Int((14.0 * scale).rounded())))
        let headerY = min(pixelH - 1, max(0, pixelH / 4))
        let cellY = min(pixelH - 1, max(0, (pixelH * 3) / 4))

        let headerColor = try XCTUnwrap(rep.colorAt(x: sampleX, y: headerY)?.usingColorSpace(.sRGB))
        let cellColor = try XCTUnwrap(rep.colorAt(x: sampleX, y: cellY)?.usingColorSpace(.sRGB))
        return (
            header: (headerColor.redComponent, headerColor.greenComponent, headerColor.blueComponent),
            cell: (cellColor.redComponent, cellColor.greenComponent, cellColor.blueComponent)
        )
    }

    // MARK: - 5. Env-Gated @2x Offscreen Visual Proof Capture (4 PNGs, Zero Focus Steal, Zero XCTSkip)

    @MainActor
    func test05_CaptureStandaloneTableVisualProofScreenshotsIfRequested() async throws {
        let env = ProcessInfo.processInfo.environment
        let rawDir = env["FAIRY_CAPTURE_STANDALONE_TABLE_DIR"] ?? env["TEST_RUNNER_FAIRY_CAPTURE_STANDALONE_TABLE_DIR"]
        let outputDir = rawDir?.trimmingCharacters(in: .whitespacesAndNewlines)
        let dirURL: URL? = (outputDir?.isEmpty == false) ? URL(fileURLWithPath: outputDir!, isDirectory: true) : nil
        if let dirURL {
            try FileManager.default.createDirectory(at: dirURL, withIntermediateDirectories: true)
        }
        let settleMs: UInt64 = dirURL != nil ? 450 : 60

        let now = Date()
        let user = UserDTO(
            id: "u-table-proof",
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
                    accessToken: "acc-table-proof",
                    accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-table-proof",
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
            if req.url.path.contains("/memories") {
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"scope":"bot","memories":[],"budget":{"used_tokens":0,"max_tokens":4000,"soft_max_tokens":3200,"used_count":0,"max_count":100,"soft_max_count":80,"usage_ratio":0,"warning":false,"in_soft_buffer":false,"auto_extract_paused":false}}}"#.utf8))
            }
            if req.url.path.contains("/schedules") {
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"schedules":[]}}"#.utf8))
            }
            return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }
        defer { defaults.removePersistentDomain(forName: suite) }
        try await session.login(email: "zane@fairy.test", password: "password123")

        let botPrimary = BotDTO(
            id: "bot-table-primary",
            userID: user.id,
            name: "Fairy",
            avatarIcon: "clover",
            avatarColor: "graphite",
            sortOrder: 0,
            pinnedOrder: 0,
            isPinned: true,
            isDefault: true,
            lastMessageAt: now,
            lastMessagePreview: "All regions meet the Q4 latency target.",
            unreadCount: 0,
            createdAt: now.addingTimeInterval(-3600),
            updatedAt: now
        )
        let botGuard = BotDTO(
            id: "bot-table-guard",
            userID: user.id,
            name: "Release Guard",
            avatarIcon: "diamond",
            avatarColor: "cobalt",
            sortOrder: 1,
            pinnedOrder: 1,
            isPinned: true,
            isDefault: false,
            lastMessageAt: now.addingTimeInterval(-120),
            lastMessagePreview: "Reply-quoted and mixed tables stay in gray bubbles.",
            unreadCount: 0,
            createdAt: now.addingTimeInterval(-7200),
            updatedAt: now.addingTimeInterval(-120)
        )

        let workspace = WorkspaceStore(session: session, defaults: defaults)
        workspace.seedForPreviewOrTest(bots: [botPrimary, botGuard], selectedBotID: botPrimary.id)

        let standaloneTableMD = """
        | Cluster Region | P50 Latency | P99 Latency | Throughput | Availability | Monthly Cost |
        | --- | ---: | ---: | ---: | ---: | ---: |
        | us-west-2 (Oregon) | 18 ms | 42 ms | 14.2k req/s | 99.99% | $4,120 |
        | eu-central-1 (Frankfurt) | 24 ms | 57 ms | 11.8k req/s | 99.98% | $3,890 |
        | ap-northeast-1 (Tokyo) | 21 ms | 49 ms | 10.6k req/s | 99.99% | $3,640 |
        | us-east-1 (Virginia) | 16 ms | 39 ms | 16.4k req/s | 99.99% | $4,480 |
        """

        // Thread 1: 3-bubble same-turn rhythm (lead-in gray bubble -> standalone r12 table card -> follow-up gray bubble).
        let primaryThread = workspace.threadStore.state(for: botPrimary.id)
        let ticket1 = primaryThread.ledger.issueFetchTicket()
        let primaryMsgs: [MessageDTO] = [
            makeMessage(
                id: "s2-u1",
                botID: botPrimary.id,
                seq: 1,
                role: .user,
                content: "Compare Q4 production cluster latency, throughput, and monthly cost across all four regions.",
                createdAt: now.addingTimeInterval(-120)
            ),
            makeMessage(
                id: "s2-a1-lead",
                botID: botPrimary.id,
                seq: 2,
                role: .assistant,
                content: "Here is the Q4 regional cluster breakdown pulled from the latest production telemetry.",
                createdAt: now.addingTimeInterval(-110)
            ),
            makeMessage(
                id: "s2-a2-table",
                botID: botPrimary.id,
                seq: 3,
                role: .assistant,
                content: standaloneTableMD,
                createdAt: now.addingTimeInterval(-105)
            ),
            makeMessage(
                id: "s2-a3-tail",
                botID: botPrimary.id,
                seq: 4,
                role: .assistant,
                content: "**Takeaway:** `us-east-1` leads on raw throughput while `ap-northeast-1` delivers the lowest cost per thousand requests. All four clusters remain well within our 60 ms P99 SLO.",
                createdAt: now.addingTimeInterval(-100)
            ),
        ]
        primaryThread.ledger.applySnapshot(primaryMsgs, ticket: ticket1, hasMoreBefore: false)
        primaryThread.hasLoadedInitial = true
        primaryThread.bumpVersion()

        // Thread 2: Guard controls (reply-quoted pure table + mixed prose/table bubble, both keeping #F0F0F0 gray shell).
        let guardThread = workspace.threadStore.state(for: botGuard.id)
        let ticket2 = guardThread.ledger.issueFetchTicket()
        let guardUserMsg = makeMessage(
            id: "s2-g-u1",
            botID: botGuard.id,
            seq: 1,
            role: .user,
            content: "Confirm the reply-quoted table and mixed prose+table guard behaviors.",
            createdAt: now.addingTimeInterval(-90)
        )
        let guardQuote = QuoteReplyPreviewDTO(
            messageID: guardUserMsg.id,
            seq: guardUserMsg.seq,
            role: .user,
            snippet: "Confirm the reply-quoted table and mixed prose+table guard behaviors.",
            createdAt: guardUserMsg.createdAt
        )
        let compactTable = """
        | Check | Expected Shell | Status |
        | --- | --- | --- |
        | Reply-quoted pure table | Gray bubble (#F0F0F0) | Verified |
        | Mixed prose + table | Gray bubble (#F0F0F0) | Verified |
        """
        let guardMsgs: [MessageDTO] = [
            guardUserMsg,
            makeMessage(
                id: "s2-g-reply-table",
                botID: botGuard.id,
                seq: 2,
                role: .assistant,
                content: compactTable,
                replyToPreview: guardQuote,
                createdAt: now.addingTimeInterval(-60)
            ),
            makeMessage(
                id: "s2-g-mixed",
                botID: botGuard.id,
                seq: 3,
                role: .assistant,
                content: "Mixed prose and table inside one message intentionally preserves the standard assistant gray bubble:\n\n" + compactTable,
                createdAt: now.addingTimeInterval(-30)
            ),
        ]
        guardThread.ledger.applySnapshot(guardMsgs, ticket: ticket2, hasMoreBefore: false)
        guardThread.hasLoadedInitial = true
        guardThread.bumpVersion()

        let mainWC = MainWindowController(session: session, workspaceStore: workspace, defaults: defaults)
        let mainWin = try XCTUnwrap(mainWC.window)
        defer { mainWC.tearDownWorkspace() }

        // 01: Multi-bubble Light (1180x760)
        mainWin.setFrame(NSRect(x: 100, y: 120, width: 1180, height: 760), display: true)
        mainWin.appearance = NSAppearance(named: .aqua)
        mainWin.orderBack(nil)
        await settleAsyncUI(settleMs)

        let scrollCtrl = mainWC.splitViewController.chatPaneController.messageScrollController
        let tableRow = try XCTUnwrap(retainedRow(forMessageID: "s2-a2-table", in: scrollCtrl))
        let leadRow = try XCTUnwrap(retainedRow(forMessageID: "s2-a1-lead", in: scrollCtrl))
        let tailRow = try XCTUnwrap(retainedRow(forMessageID: "s2-a3-tail", in: scrollCtrl))
        XCTAssertEqual(tableRow.assistantBubbleViewForTesting?.isStandaloneTableCard, true)
        XCTAssertEqual(leadRow.assistantBubbleViewForTesting?.isStandaloneTableCard, false)
        XCTAssertEqual(tailRow.assistantBubbleViewForTesting?.isStandaloneTableCard, false)
        XCTAssertGreaterThan(
            tableRow.bubbleFrameInRowForTesting.width,
            AssistantBubbleRowView.maxBubbleWidth,
            "Wide 1180pt window must widen standalone table card beyond 560pt"
        )
        if let dirURL {
            try captureWindow(mainWin, to: dirURL.appendingPathComponent("01-standalone-table-multi-bubble-light.png"))
        }

        // 02: Multi-bubble Dark (1180x760)
        mainWin.appearance = NSAppearance(named: .darkAqua)
        await settleAsyncUI(settleMs)
        if let dirURL {
            try captureWindow(mainWin, to: dirURL.appendingPathComponent("02-standalone-table-multi-bubble-dark.png"))
        }

        // 03: Narrow 760pt window + Inspector open -> ~340pt center pane + active Hover bar on standalone table row.
        mainWin.appearance = NSAppearance(named: .aqua)
        mainWin.setFrame(NSRect(x: 100, y: 120, width: 760, height: 740), display: true)
        await settleAsyncUI(settleMs)
        mainWC.splitViewController.toggleInspector()
        await settleAsyncUI(max(settleMs, 300))
        mainWin.contentView?.layoutSubtreeIfNeeded()

        let chatPaneW = mainWC.splitViewController.chatPaneController.view.bounds.width
        XCTAssertLessThanOrEqual(chatPaneW, 430, "760pt window with Inspector open should squeeze chat column narrowly")
        let narrowTableRow = try XCTUnwrap(retainedRow(forMessageID: "s2-a2-table", in: scrollCtrl))
        narrowTableRow.setHoverActive(true)
        await settleAsyncUI(120)
        XCTAssertTrue(narrowTableRow.isHoverBarVisibleForTesting)
        XCTAssertFalse(
            narrowTableRow.hoverActionBarFrameForTesting.intersects(narrowTableRow.bubbleFrameInRowForTesting),
            "Narrow window hover bar must not overlap standalone table card"
        )
        XCTAssertLessThanOrEqual(
            narrowTableRow.hoverActionBarFrameForTesting.maxX,
            narrowTableRow.frame.width - 7.5,
            "Narrow window hover bar must not clip right edge"
        )
        if let dirURL {
            try captureWindow(mainWin, to: dirURL.appendingPathComponent("03-standalone-table-narrow-340-light.png"))
        }
        narrowTableRow.setHoverActive(false)

        // 04: Guard controls Light (reply-quoted pure table + mixed prose+table bubble).
        mainWC.splitViewController.toggleInspector()
        mainWin.setFrame(NSRect(x: 100, y: 120, width: 1180, height: 760), display: true)
        workspace.selectBot(botGuard.id)
        await settleAsyncUI(settleMs)

        let replyRow = try XCTUnwrap(retainedRow(forMessageID: "s2-g-reply-table", in: scrollCtrl))
        let mixedRow = try XCTUnwrap(retainedRow(forMessageID: "s2-g-mixed", in: scrollCtrl))
        XCTAssertEqual(replyRow.assistantBubbleViewForTesting?.isStandaloneTableCard, false)
        XCTAssertEqual(mixedRow.assistantBubbleViewForTesting?.isStandaloneTableCard, false)
        XCTAssertNotNil(replyRow.assistantBubbleViewForTesting?.quoteLabelForTesting)
        if let dirURL {
            try captureWindow(mainWin, to: dirURL.appendingPathComponent("04-standalone-table-reply-mixed-guard-light.png"))
        }
    }

    // MARK: - Capture Helper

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
