import AppKit
import FairyCore
import Foundation
import XCTest
@testable import Fairy

final class StreamingScrollAnchorTests: XCTestCase {
    // MARK: - 1. 5-State Scroll Anchor Machine

    func testScrollWheelUpDetachesImmediatelyAndStreamingNeverStealsScrollbar() {
        var machine = ScrollAnchorStateMachine()
        XCTAssertEqual(machine.mode, .pinnedToBottom)
        XCTAssertTrue(machine.isPinnedToBottom)
        XCTAssertFalse(machine.shouldShowScrollToBottomButton)

        // User scrolls upward slightly -> immediate detach.
        machine.handleScrollWheelUp(distanceFromBottom: 2.0)
        XCTAssertEqual(machine.mode, .userDetached(unreadSinceDetach: 0))
        XCTAssertTrue(machine.isUserDetached)
        XCTAssertTrue(machine.shouldShowScrollToBottomButton)

        // Incoming SSE deltas / messages arrive while detached -> unread count increments, NEVER re-pins.
        machine.recordIncomingMessage(count: 1)
        machine.recordIncomingMessage(count: 2)
        XCTAssertEqual(machine.mode, .userDetached(unreadSinceDetach: 3))
        XCTAssertFalse(machine.isPinnedToBottom)

        // Live scroll ends far from bottom (> 4pt tolerance) -> stays detached.
        machine.handleDidEndLiveScroll(distanceFromBottom: 4.5)
        XCTAssertEqual(machine.mode, .userDetached(unreadSinceDetach: 3))

        // Live scroll settles within <= 4pt tolerance -> re-pins to bottom and hides button.
        machine.handleDidEndLiveScroll(distanceFromBottom: 4.0)
        XCTAssertEqual(machine.mode, .pinnedToBottom)
        XCTAssertTrue(machine.isPinnedToBottom)
        XCTAssertEqual(machine.unreadSinceDetach, 0)
        XCTAssertFalse(machine.shouldShowScrollToBottomButton)
    }

    func testBeforeSeqPrependCompensatesScrollOriginWithZeroPixelJump() {
        var machine = ScrollAnchorStateMachine(initialMode: .userDetached(unreadSinceDetach: 0))

        // Before prepending older history: anchor row "s:msg-51" is at document Y = 120,
        // current scroll origin is Y = 40 -> anchor sits 80pt below viewport top.
        machine.beginPrependingHistory(
            anchorKey: "s:msg-51",
            anchorRowMinY: 120,
            currentScrollOriginY: 40
        )
        XCTAssertEqual(machine.mode, .prependingHistory(anchorKey: "s:msg-51", anchorOffsetFromTop: 80))

        // After prepending 50 older messages totaling 2400pt above it, "s:msg-51" moves to document Y = 2520.
        let compensatedOriginY = machine.completePrependingHistory(newAnchorRowMinY: 2520, topInset: 56)
        XCTAssertEqual(compensatedOriginY, 2440, "Anchor row must remain at exact same 80pt screen offset (2520 - 80 = 2440)")
        XCTAssertEqual(machine.mode, .userDetached(unreadSinceDetach: 0))
    }

    func testWindowResizeAndComposerGrowthPreservePinnedBottomState() {
        var pinnedMachine = ScrollAnchorStateMachine(initialMode: .pinnedToBottom)
        pinnedMachine.beginResizeOrInsetTransition()
        XCTAssertEqual(pinnedMachine.mode, .settlingAfterResize(wasPinnedToBottom: true))
        XCTAssertTrue(pinnedMachine.completeResizeOrInsetTransition())
        XCTAssertEqual(pinnedMachine.mode, .pinnedToBottom)

        // Verify pinned bottom origin moves upward smoothly when bottomInset grows (Composer 36pt -> 180pt).
        let beforeOrigin = ScrollAnchorStateMachine.pinnedBottomOriginY(
            documentHeight: 2000,
            viewportHeight: 600,
            topInset: 56,
            bottomInset: 100
        )
        let afterComposerGrowOrigin = ScrollAnchorStateMachine.pinnedBottomOriginY(
            documentHeight: 2000,
            viewportHeight: 600,
            topInset: 56,
            bottomInset: 244
        )
        XCTAssertEqual(afterComposerGrowOrigin - beforeOrigin, 144)

        // Detached state must remain detached across resize/composer growth.
        var detachedMachine = ScrollAnchorStateMachine(initialMode: .userDetached(unreadSinceDetach: 2))
        detachedMachine.beginResizeOrInsetTransition()
        XCTAssertFalse(detachedMachine.completeResizeOrInsetTransition())
        XCTAssertTrue(detachedMachine.isUserDetached)
    }

    // MARK: - 2. 16ms Delta & 150ms Status Streaming Throttle

    func testStreamingThrottleBatchesAt16msAndStatusAt150ms() {
        var throttle = StreamingThrottleState(deltaInterval: 0.016, statusInterval: 0.150)

        // First delta emits immediately at t = 1.000.
        XCTAssertEqual(throttle.receiveDelta("Hel", at: 1.000), "Hel")
        // Deltas within 16ms window coalesce without emitting.
        XCTAssertNil(throttle.receiveDelta("lo ", at: 1.005))
        XCTAssertNil(throttle.receiveDelta("wor", at: 1.012))
        // Delta at >= 16ms emits entire coalesced batch.
        XCTAssertEqual(throttle.receiveDelta("ld", at: 1.017), "lo world")

        // Status throttling at 150ms.
        XCTAssertEqual(throttle.receiveStatus("Searching...", at: 2.000), "Searching...")
        XCTAssertNil(throttle.receiveStatus("Reading files...", at: 2.080))
        XCTAssertEqual(throttle.receiveStatus("Summarizing...", at: 2.160), "Summarizing...")
    }

    // MARK: - 3. IME-Safe FairyComposerTextView

    @MainActor
    func testComposerTextViewDoesNotSubmitOnReturnWhileIMEMarkedTextActive() throws {
        let textView = FairyComposerTextView()
        var submitCount = 0
        textView.onSubmitRequested = {
            submitCount += 1
        }

        let returnEvent = try XCTUnwrap(
            NSEvent.keyEvent(
                with: .keyDown,
                location: .zero,
                modifierFlags: [],
                timestamp: 0,
                windowNumber: 0,
                context: nil,
                characters: "\r",
                charactersIgnoringModifiers: "\r",
                isARepeat: false,
                keyCode: 36
            )
        )

        // 1. Simulate active CJK IME composition -> Return MUST NOT submit.
        textView.simulatedMarkedTextForTesting = true
        XCTAssertTrue(textView.hasMarkedText())
        textView.keyDown(with: returnEvent)
        XCTAssertEqual(submitCount, 0, "Return while IME marked text is active must never submit")

        // 2. End IME composition -> Shift+Return inserts newline and does NOT submit.
        textView.simulatedMarkedTextForTesting = false
        XCTAssertFalse(textView.hasMarkedText())
        let shiftReturnEvent = try XCTUnwrap(
            NSEvent.keyEvent(
                with: .keyDown,
                location: .zero,
                modifierFlags: [.shift],
                timestamp: 0,
                windowNumber: 0,
                context: nil,
                characters: "\r",
                charactersIgnoringModifiers: "\r",
                isARepeat: false,
                keyCode: 36
            )
        )
        textView.keyDown(with: shiftReturnEvent)
        XCTAssertEqual(submitCount, 0, "Shift+Return must insert newline without submitting")
        XCTAssertTrue(textView.string.contains("\n"))

        // 3. Plain Return outside IME composition -> submits cleanly.
        textView.keyDown(with: returnEvent)
        XCTAssertEqual(submitCount, 1)

        // 4. Focus ring strictly disabled (V6.3 monochrome focus ring iron law).
        XCTAssertEqual(textView.focusRingType, .none)
    }

    // MARK: - 4. Main Chat Long Message (>1,000 Chars Allowed) & Memory Character Guard (350 / 1,000)

    @MainActor
    func testMemoryCharacterCountGuardThresholdsAndMainChatAllowsLongMessages() async throws {
        // Memory editor retains exact 350 / 1,000 Unicode scalar guard.
        let below = MemoryCharacterGuard(text: String(repeating: "a", count: 349))
        XCTAssertEqual(below.status, .normal)
        XCTAssertFalse(below.shouldDisplayCounter)
        XCTAssertFalse(below.isSaveBlocked)

        let atSoft = MemoryCharacterGuard(text: String(repeating: "a", count: 350))
        XCTAssertEqual(atSoft.status, .warning)
        XCTAssertTrue(atSoft.shouldDisplayCounter)
        XCTAssertFalse(atSoft.isSaveBlocked)
        XCTAssertEqual(atSoft.formattedCounter, "350/1000")

        let atHard = MemoryCharacterGuard(text: String(repeating: "a", count: 1000))
        XCTAssertEqual(atHard.status, .warning)
        XCTAssertTrue(atHard.shouldDisplayCounter)
        XCTAssertFalse(atHard.isSaveBlocked)

        let overHard = MemoryCharacterGuard(text: String(repeating: "a", count: 1001))
        XCTAssertEqual(overHard.status, .overLimit)
        XCTAssertTrue(overHard.shouldDisplayCounter)
        XCTAssertTrue(overHard.isSaveBlocked)
        XCTAssertEqual(overHard.formattedCounter, "1001/1000")

        // Count strictly uses unicodeScalars.count (e.g. ZWJ family emoji has >1 scalars).
        let zwjEmoji = "👨‍👩‍👧‍👦"
        XCTAssertGreaterThan(zwjEmoji.unicodeScalars.count, 1)
        XCTAssertEqual(MemoryCharacterGuard(text: zwjEmoji).count, zwjEmoji.unicodeScalars.count)

        // Main chat Composer MUST allow sending >1,000-char messages with zero client truncation/block.
        final class LongMessageTransport: HTTPTransport, @unchecked Sendable {
            private let lock = NSLock()
            private var _lastSentContent: String?
            let loginData: Data
            let sendRespData: Data

            init(loginData: Data, sendRespData: Data) {
                self.loginData = loginData
                self.sendRespData = sendRespData
            }

            var lastSentContent: String? {
                lock.withLock { _lastSentContent }
            }

            func send(_ request: HTTPRequest) async throws -> HTTPResponse {
                if request.url.path == "/v1/auth/login" {
                    return HTTPResponse(statusCode: 200, body: loginData)
                }
                if request.url.path.hasSuffix("/messages"), request.method == "POST" {
                    if let body = request.body,
                       let decoded = try? FairyJSON.decoder.decode(SendMessageRequest.self, from: body) {
                        lock.withLock { _lastSentContent = decoded.content }
                    }
                    return HTTPResponse(statusCode: 200, body: sendRespData)
                }
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"messages":[],"has_more_before":false}}"#.utf8))
            }

            func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
                HTTPResponse(statusCode: 200, body: Data())
            }

            func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
                let sse = "id: 1\nevent: done\ndata: {\"event\":\"done\",\"run_id\":\"run-long\",\"timestamp\":\"2026-12-30T10:00:00Z\",\"data\":{}}\n\n"
                return HTTPStreamResponse(
                    statusCode: 200,
                    headers: [:],
                    chunks: AsyncThrowingStream { cont in
                        cont.yield(Data(sse.utf8))
                        cont.finish()
                    }
                )
            }
        }

        let suite = "com.eloxt.fairy.tests.longmsg.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        let now = Date()
        let longText = String(repeating: "Long chat message content ", count: 80) // >2,000 chars
        XCTAssertGreaterThan(longText.unicodeScalars.count, 1000)

        let user = UserDTO(
            id: "u-long",
            email: "long@fairy.test",
            nickname: "Long",
            role: .user,
            status: .active,
            tokenVersion: 1,
            createdAt: now,
            updatedAt: now
        )
        let loginData = try FairyJSON.encoder.encode(
            APIResponse(
                data: AuthResponse(
                    accessToken: "acc-long",
                    accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-long",
                    refreshExpiresAt: now.addingTimeInterval(86400),
                    user: user
                ),
                error: nil
            )
        )
        let userMessage = MessageDTO(
            id: "m-long-1",
            botID: "bot-long",
            userID: "u-long",
            seq: 1,
            role: .user,
            content: longText,
            status: .completed,
            createdAt: now,
            updatedAt: now
        )
        let assistantMessage = MessageDTO(
            id: "m-long-asst",
            botID: "bot-long",
            userID: "u-long",
            seq: 2,
            role: .assistant,
            content: "",
            status: .streaming,
            createdAt: now,
            updatedAt: now
        )
        let sendRespData = try FairyJSON.encoder.encode(
            APIResponse(
                data: SendMessageResponse(
                    userMessage: userMessage,
                    assistantMessage: assistantMessage,
                    runID: "run-long"
                ),
                error: nil
            )
        )

        let transport = LongMessageTransport(loginData: loginData, sendRespData: sendRespData)
        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults),
            transport: transport,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        try await session.login(email: "long@fairy.test", password: "password123")

        let threadStore = ThreadStore(session: session)
        await threadStore.sendMessage(botID: "bot-long", contentOverride: longText)

        XCTAssertEqual(transport.lastSentContent, longText.trimmingCharacters(in: .whitespacesAndNewlines))
    }

    // MARK: - 5. P0-2 Zero-Rebuild Unchanged Rows & Incremental Assistant Blocks

    @MainActor
    func testMessageScrollControllerZeroRebuildForUnchangedRowsAndIncrementalAssistantBlocks() throws {
        let suite = "com.eloxt.fairy.tests.scroll.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults),
            enableNetworkMonitor: false
        )
        let scrollController = MessageScrollController(session: session)
        scrollController.loadView()
        scrollController.view.frame = NSRect(x: 0, y: 0, width: 760, height: 600)
        scrollController.view.layoutSubtreeIfNeeded()

        let now = Date()
        let bot = BotDTO(
            id: "bot-1",
            userID: "u-1",
            name: "Fairy",
            avatarIcon: "clover",
            avatarColor: "graphite",
            createdAt: now,
            updatedAt: now
        )
        let userMsg = MessageDTO(
            id: "m-user-1",
            botID: "bot-1",
            userID: "u-1",
            seq: 1,
            role: .user,
            content: "Explain Swift actors",
            status: .completed,
            createdAt: now,
            updatedAt: now
        )
        let streamMsg1 = MessageDTO(
            id: "m-asst-1",
            botID: "bot-1",
            userID: "u-1",
            seq: 2,
            role: .assistant,
            content: "First paragraph.\n\nSecond",
            status: .streaming,
            createdAt: now,
            updatedAt: now
        )

        scrollController.applySnapshot(
            bot: bot,
            messages: [
                KeyedMessage(id: "s:m-user-1", message: userMsg, displayContent: userMsg.content),
                KeyedMessage(id: "s:m-asst-1", message: streamMsg1, displayContent: streamMsg1.content)
            ],
            isStreaming: true,
            statusText: "Writing...",
            hasMoreBefore: false
        )

        let userRow = try XCTUnwrap(scrollController.retainedRows["s:m-user-1"])
        let asstRow = try XCTUnwrap(scrollController.retainedRows["s:m-asst-1"])
        XCTAssertEqual(userRow.contentConfigureCount, 1)
        XCTAssertEqual(asstRow.contentConfigureCount, 1)

        // Simulate 10 streaming delta ticks updating ONLY the assistant row.
        for tick in 1...10 {
            let updatedAsst = MessageDTO(
                id: "m-asst-1",
                botID: "bot-1",
                userID: "u-1",
                seq: 2,
                role: .assistant,
                content: "First paragraph.\n\nSecond paragraph token \(tick)",
                status: .streaming,
                createdAt: now,
                updatedAt: now
            )
            scrollController.applySnapshot(
                bot: bot,
                messages: [
                    KeyedMessage(id: "s:m-user-1", message: userMsg, displayContent: userMsg.content),
                    KeyedMessage(id: "s:m-asst-1", message: updatedAsst, displayContent: updatedAsst.content)
                ],
                isStreaming: true,
                statusText: "Writing...",
                hasMoreBefore: false
            )
        }

        // Unchanged historical user row MUST have zero rebuilds across all 10 streaming ticks.
        XCTAssertEqual(userRow.contentConfigureCount, 1)
        XCTAssertEqual(asstRow.contentConfigureCount, 11)

        // Re-applying identical snapshot must short-circuit BOTH rows.
        let finalAsst = MessageDTO(
            id: "m-asst-1",
            botID: "bot-1",
            userID: "u-1",
            seq: 2,
            role: .assistant,
            content: "First paragraph.\n\nSecond paragraph token 10",
            status: .streaming,
            createdAt: now,
            updatedAt: now
        )
        scrollController.applySnapshot(
            bot: bot,
            messages: [
                KeyedMessage(id: "s:m-user-1", message: userMsg, displayContent: userMsg.content),
                KeyedMessage(id: "s:m-asst-1", message: finalAsst, displayContent: finalAsst.content)
            ],
            isStreaming: true,
            statusText: "Writing...",
            hasMoreBefore: false
        )
        XCTAssertEqual(userRow.contentConfigureCount, 1)
        XCTAssertEqual(asstRow.contentConfigureCount, 11)
    }

    // MARK: - 6. P0-3 Prepend Failure/Zero-Items Recovery & P1-1 Non-Programmatic Scroll Detach

    @MainActor
    func testBeforeSeqPrependFailureAndZeroItemsCancelPendingPrependState() {
        var machine = ScrollAnchorStateMachine(initialMode: .userDetached(unreadSinceDetach: 0))
        machine.beginPrependingHistory(anchorKey: "s:m-10", anchorRowMinY: 120, currentScrollOriginY: 40)
        XCTAssertEqual(machine.mode, .prependingHistory(anchorKey: "s:m-10", anchorOffsetFromTop: 80))

        // Failure or 0-item page must release `.prependingHistory` cleanly.
        machine.cancelPrependingHistory(distanceFromBottom: 300)
        XCTAssertEqual(machine.mode, .userDetached(unreadSinceDetach: 0))

        // If already near bottom on cancel, returns to `.pinnedToBottom`.
        machine.beginPrependingHistory(anchorKey: "s:m-10", anchorRowMinY: 120, currentScrollOriginY: 40)
        machine.cancelPrependingHistory(distanceFromBottom: 2.0)
        XCTAssertEqual(machine.mode, .pinnedToBottom)

        // P1-1: Non-programmatic scrollbar thumb drag / PageUp (isLiveScrolling == false) detaches immediately.
        machine.handleScrollOffsetChanged(distanceFromBottom: 120, isLiveScrolling: false, isProgrammatic: true)
        XCTAssertEqual(machine.mode, .pinnedToBottom, "Programmatic scroll must never falsely detach")
        machine.handleScrollOffsetChanged(distanceFromBottom: 120, isLiveScrolling: false, isProgrammatic: false)
        XCTAssertEqual(machine.mode, .userDetached(unreadSinceDetach: 0), "Scrollbar thumb drag must detach immediately")
    }

    // MARK: - 7. P0-4 SSE Last-Event-ID Resume & Reconciliation + P0-5 Status Flush & Decoupled Timers + P1-10 Rollback

    @MainActor
    func testThreadStoreSSEResumeLastEventIDStatusFlushDecoupledTimersAndSendRollback() async throws {
        final class StreamMockTransport: HTTPTransport, @unchecked Sendable {
            private let lock = NSLock()
            private var _sendHandler: @Sendable (HTTPRequest) async throws -> HTTPResponse
            private var _streamHandler: @Sendable (HTTPRequest, Int) async throws -> HTTPStreamResponse
            private var _streamRequests: [HTTPRequest] = []
            private var _streamCallCount: Int = 0

            init(
                send: @escaping @Sendable (HTTPRequest) async throws -> HTTPResponse,
                stream: @escaping @Sendable (HTTPRequest, Int) async throws -> HTTPStreamResponse
            ) {
                self._sendHandler = send
                self._streamHandler = stream
            }

            var streamRequests: [HTTPRequest] {
                lock.withLock { _streamRequests }
            }

            func setSendHandler(_ handler: @escaping @Sendable (HTTPRequest) async throws -> HTTPResponse) {
                lock.withLock { _sendHandler = handler }
            }

            func setStreamHandler(_ handler: @escaping @Sendable (HTTPRequest, Int) async throws -> HTTPStreamResponse) {
                lock.withLock {
                    _streamHandler = handler
                    _streamCallCount = 0
                    _streamRequests.removeAll()
                }
            }

            func send(_ request: HTTPRequest) async throws -> HTTPResponse {
                let h = lock.withLock { _sendHandler }
                return try await h(request)
            }

            func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
                try await send(request)
            }

            func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
                let (h, callIdx) = lock.withLock { () -> (@Sendable (HTTPRequest, Int) async throws -> HTTPStreamResponse, Int) in
                    _streamRequests.append(request)
                    _streamCallCount += 1
                    return (_streamHandler, _streamCallCount)
                }
                return try await h(request, callIdx)
            }
        }

        let suite = "com.eloxt.fairy.tests.thread.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        let now = Date()
        let user = UserDTO(
            id: "u-stream",
            email: "stream@fairy.test",
            nickname: "Stream",
            role: .user,
            status: .active,
            tokenVersion: 1,
            createdAt: now,
            updatedAt: now
        )
        let loginData = try FairyJSON.encoder.encode(
            APIResponse(
                data: AuthResponse(
                    accessToken: "acc-stream",
                    accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-stream",
                    refreshExpiresAt: now.addingTimeInterval(86400),
                    user: user
                ),
                error: nil
            )
        )
        let reconciledAssistant = MessageDTO(
            id: "msg-reconcile",
            botID: "bot-1",
            userID: "u-stream",
            seq: 2,
            role: .assistant,
            content: "Final server reconciled text",
            status: .completed,
            runID: "run-eof",
            createdAt: now,
            updatedAt: now
        )
        let listRespData = try FairyJSON.encoder.encode(
            APIResponse(data: ListMessagesResponse(messages: [reconciledAssistant], hasMoreBefore: false), error: nil)
        )

        let transport = StreamMockTransport(
            send: { req in
                switch req.url.path {
                case "/v1/auth/login":
                    return HTTPResponse(statusCode: 200, body: loginData)
                case "/v1/bots/bot-1/messages":
                    if req.method == "POST" {
                        return HTTPResponse(statusCode: 500, body: Data(#"{"error":{"code":"ERR_INTERNAL","message":"boom"}}"#.utf8))
                    }
                    return HTTPResponse(statusCode: 200, body: listRespData)
                default:
                    return HTTPResponse(statusCode: 404)
                }
            },
            stream: { _, attempt in
                if attempt == 1 {
                    let sse = """
                    id: ev-1
                    event: status
                    data: {"event":"status","run_id":"run-resume","timestamp":"2026-12-30T10:00:00Z","data":{"bot_id":"bot-1","message_id":"msg-b1","text":"Thinking"}}

                    id: ev-2
                    event: delta
                    data: {"event":"delta","run_id":"run-resume","timestamp":"2026-12-30T10:00:01Z","data":{"text":"Bubble1-"}}

                    id: ev-3
                    event: delta
                    data: {"event":"delta","run_id":"run-resume","timestamp":"2026-12-30T10:00:02Z","data":{"text":"Part2"}}

                    id: ev-4
                    event: status
                    data: {"event":"status","run_id":"run-resume","timestamp":"2026-12-30T10:00:03Z","data":{"bot_id":"bot-1","message_id":"msg-b2","text":"Step 2"}}

                    id: ev-5
                    event: delta
                    data: {"event":"delta","run_id":"run-resume","timestamp":"2026-12-30T10:00:04Z","data":{"text":"Bubble2"}}
                    """ + "\n\n"
                    return HTTPStreamResponse(
                        statusCode: 200,
                        headers: [:],
                        chunks: AsyncThrowingStream { cont in
                            cont.yield(Data(sse.utf8))
                            cont.finish(throwing: FairyAPIError.transportError("transient drop"))
                        }
                    )
                } else {
                    let doneSSE = """
                    id: ev-6
                    event: done
                    data: {"event":"done","run_id":"run-resume","timestamp":"2026-12-30T10:00:05Z","data":{}}
                    """ + "\n\n"
                    return HTTPStreamResponse(
                        statusCode: 200,
                        headers: [:],
                        chunks: AsyncThrowingStream { cont in
                            cont.yield(Data(doneSSE.utf8))
                            cont.finish()
                        }
                    )
                }
            }
        )

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults),
            transport: transport,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        try await session.login(email: "stream@fairy.test", password: "password123")

        let threadStore = ThreadStore(
            session: session,
            deltaThrottleIntervalSeconds: 0.016,
            statusThrottleIntervalSeconds: 0.150,
            maxStreamReconnectAttempts: 3,
            streamReconnectBaseBackoffNanoseconds: 5_000_000
        )

        // 1. P0-4 + P0-5: Stream drops after ev-5, resumes with Last-Event-ID: ev-5,
        // and buffered "Part2" flushes into msg-b1 BEFORE switching to msg-b2!
        threadStore.attachToActiveRunIfNeeded(botID: "bot-1", runID: "run-resume")
        for _ in 0..<50 where threadStore.state(for: "bot-1").isStreaming {
            try await Task.sleep(nanoseconds: 10_000_000)
        }
        let reqs = transport.streamRequests
        XCTAssertEqual(reqs.count, 2)
        XCTAssertNil(reqs[0].headers["Last-Event-ID"])
        XCTAssertEqual(reqs[1].headers["Last-Event-ID"], "ev-5")

        let msgs = threadStore.state(for: "bot-1").ledger.orderedMessages
        let b1 = try XCTUnwrap(msgs.first(where: { $0.id == "msg-b1" }))
        let b2 = try XCTUnwrap(msgs.first(where: { $0.id == "msg-b2" }))
        XCTAssertEqual(b1.content, "Bubble1-Part2", "Buffered delta must flush to Bubble 1 before .status switches activeStreamingMessageID")
        XCTAssertEqual(b2.content, "Bubble2")

        // 2. P0-4 EOF without terminal event reconciles via refreshMessages instead of sticking in .streaming.
        transport.setStreamHandler { _, _ in
            let sse = """
            id: eof-1
            event: delta
            data: {"event":"delta","run_id":"run-eof","timestamp":"2026-12-30T10:01:00Z","data":{"text":"Partial"}}
            """ + "\n\n"
            return HTTPStreamResponse(
                statusCode: 200,
                headers: [:],
                chunks: AsyncThrowingStream { cont in
                    cont.yield(Data(sse.utf8))
                    cont.finish()
                }
            )
        }
        threadStore.attachToActiveRunIfNeeded(botID: "bot-1", runID: "run-eof")
        for _ in 0..<60 where threadStore.state(for: "bot-1").isStreaming
            || threadStore.state(for: "bot-1").isLoadingInitial
            || !threadStore.state(for: "bot-1").ledger.orderedMessages.contains(where: { $0.id == "msg-reconcile" }) {
            try await Task.sleep(nanoseconds: 10_000_000)
        }
        XCTAssertFalse(threadStore.state(for: "bot-1").isStreaming)
        XCTAssertTrue(
            threadStore.state(for: "bot-1").ledger.orderedMessages.contains(where: {
                $0.id == "msg-reconcile" && $0.status == .completed && $0.content == "Final server reconciled text"
            })
        )

        // 3. P1-10 Send failure rolls back optimistic bubble and restores draft, quote, and attachments.
        let thread = threadStore.state(for: "bot-1")
        let quoteMsg = reconciledAssistant
        let pendingAtt = PendingAttachmentItem(
            filename: "photo.png",
            mimeType: "image/png",
            isImage: true,
            uploadedDTO: AttachmentDTO(
                id: "att-1",
                botID: "bot-1",
                kind: .image,
                filename: "photo.png",
                mimeType: "image/png",
                sizeBytes: 128,
                contentURL: "/v1/attachments/att-1/content",
                createdAt: now
            ),
            isUploading: false
        )
        thread.draftText = "Will fail once"
        thread.quotedMessage = quoteMsg
        thread.pendingAttachments = [pendingAtt]
        let countBefore = thread.ledger.orderedMessages.count

        await threadStore.sendMessage(botID: "bot-1")

        XCTAssertEqual(thread.ledger.orderedMessages.count, countBefore, "Optimistic bubble must be rolled back on send failure")
        XCTAssertEqual(thread.draftText, "Will fail once")
        XCTAssertEqual(thread.quotedMessage?.id, quoteMsg.id)
        XCTAssertEqual(thread.pendingAttachments, [pendingAtt])
    }

    // MARK: - 8. P1-9 Paste Image Intent + P2-9 Option+Enter & [36pt, 180pt] Composer Height Clamp

    @MainActor
    func testComposerOptionEnterHeightClampAndBrowserImagePasteIntent() throws {
        let textView = FairyComposerTextView()
        var submitCount = 0
        textView.onSubmitRequested = { submitCount += 1 }

        // Option+Enter inserts newline without submitting.
        let optionReturn = try XCTUnwrap(
            NSEvent.keyEvent(
                with: .keyDown,
                location: .zero,
                modifierFlags: [.option],
                timestamp: 0,
                windowNumber: 0,
                context: nil,
                characters: "\r",
                charactersIgnoringModifiers: "\r",
                isARepeat: false,
                keyCode: 36
            )
        )
        textView.keyDown(with: optionReturn)
        XCTAssertEqual(submitCount, 0)
        XCTAssertTrue(textView.string.contains("\n"))

        // Empty text clamps to minimum 32pt; 30 lines clamp strictly to maximum 160pt.
        textView.setTextProgrammatically("")
        XCTAssertEqual(textView.recomputePreferredHeight(), FairyComposerTextView.minimumHeight)
        XCTAssertEqual(textView.recomputePreferredHeight(), 32)
        textView.setTextProgrammatically(Array(repeating: "Line of text", count: 30).joined(separator: "\n"))
        XCTAssertEqual(textView.recomputePreferredHeight(), FairyComposerTextView.maximumHeight)
        XCTAssertEqual(textView.recomputePreferredHeight(), 160)

        // P1-9: Pasteboard carrying BOTH TIFF image AND image URL string (Browser "Copy Image") resolves to .image.
        let pb = NSPasteboard(name: NSPasteboard.Name("com.eloxt.fairy.test.pb.\(UUID().uuidString)"))
        defer { pb.releaseGlobally() }
        pb.clearContents()

        let img = NSImage(size: NSSize(width: 16, height: 16))
        img.lockFocus()
        NSColor.systemGreen.setFill()
        NSRect(x: 0, y: 0, width: 16, height: 16).fill()
        img.unlockFocus()
        let tiff = try XCTUnwrap(img.tiffRepresentation)
        pb.declareTypes([.tiff, .string, .html], owner: nil)
        pb.setData(tiff, forType: .tiff)
        pb.setString("https://example.com/photo.png", forType: .string)
        pb.setString("<img src=\"https://example.com/photo.png\">", forType: .html)

        switch FairyComposerTextView.resolvePasteIntent(from: pb) {
        case .image:
            break
        default:
            XCTFail("Expected .image paste intent for browser Copy Image pasteboard with accompanying URL string")
        }
    }

    // MARK: - 9. P0-5 16ms Delta Not Starved By 150ms Status + P1-5 Highlight Pulse + P1-11 Background Refresh

    @MainActor
    func testDeltaFlushNotStarvedByPending150msStatusAndHighlightPulseAndBackgroundRefresh() async throws {
        // 1. Verify 16ms delta flushes well before 150ms status timer expires.
        final class DelayedSSETransport: HTTPTransport, @unchecked Sendable {
            let loginData: Data
            init(loginData: Data) { self.loginData = loginData }

            func send(_ request: HTTPRequest) async throws -> HTTPResponse {
                if request.url.path == "/v1/auth/login" {
                    return HTTPResponse(statusCode: 200, body: loginData)
                }
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"messages":[],"has_more_before":false}}"#.utf8))
            }

            func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
                try await send(request)
            }

            func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
                let chunks = AsyncThrowingStream<Data, Error> { cont in
                    Task {
                        // Emit initial status + delta (flushed immediately), then another status (starts 150ms timer)
                        // and immediately a second delta (starts 16ms timer) while stream stays open for 260ms.
                        let burst1 = """
                        id: s1
                        event: status
                        data: {"event":"status","run_id":"run-fast","timestamp":"2026-12-30T10:02:00Z","data":{"bot_id":"bot-fast","message_id":"m-fast","text":"S1"}}

                        id: d1
                        event: delta
                        data: {"event":"delta","run_id":"run-fast","timestamp":"2026-12-30T10:02:01Z","data":{"text":"A"}}

                        id: s2
                        event: status
                        data: {"event":"status","run_id":"run-fast","timestamp":"2026-12-30T10:02:02Z","data":{"bot_id":"bot-fast","message_id":"m-fast","text":"S2"}}

                        id: d2
                        event: delta
                        data: {"event":"delta","run_id":"run-fast","timestamp":"2026-12-30T10:02:03Z","data":{"text":"B"}}
                        """ + "\n\n"
                        cont.yield(Data(burst1.utf8))
                        try? await Task.sleep(nanoseconds: 250_000_000)
                        let done = """
                        id: end
                        event: done
                        data: {"event":"done","run_id":"run-fast","timestamp":"2026-12-30T10:02:04Z","data":{}}
                        """ + "\n\n"
                        cont.yield(Data(done.utf8))
                        cont.finish()
                    }
                }
                return HTTPStreamResponse(statusCode: 200, headers: [:], chunks: chunks)
            }
        }

        let suite = "com.eloxt.fairy.tests.p05.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        let now = Date()
        let user = UserDTO(
            id: "u-fast",
            email: "fast@fairy.test",
            nickname: "Fast",
            role: .user,
            status: .active,
            tokenVersion: 1,
            createdAt: now,
            updatedAt: now
        )
        let loginData = try FairyJSON.encoder.encode(
            APIResponse(
                data: AuthResponse(
                    accessToken: "acc-fast",
                    accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-fast",
                    refreshExpiresAt: now.addingTimeInterval(86400),
                    user: user
                ),
                error: nil
            )
        )
        let transport = DelayedSSETransport(loginData: loginData)
        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults),
            transport: transport,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        try await session.login(email: "fast@fairy.test", password: "password123")

        let threadStore = ThreadStore(
            session: session,
            deltaThrottleIntervalSeconds: 0.016,
            statusThrottleIntervalSeconds: 0.150
        )
        threadStore.attachToActiveRunIfNeeded(botID: "bot-fast", runID: "run-fast")

        // Check at ~75ms: well AFTER 16ms delta window and well BEFORE 150ms status window.
        try await Task.sleep(nanoseconds: 75_000_000)
        let midContent = threadStore.state(for: "bot-fast").ledger.orderedMessages.first(where: { $0.id == "m-fast" })?.content
        XCTAssertEqual(midContent, "AB", "16ms delta 'B' must flush promptly without being starved by pending 150ms status timer")
        threadStore.cancelAllStreams()

        // 2. P1-5: pulseHighlight fades out cleanly and switching rows clears previous highlight.
        let scroll = MessageScrollController(session: session)
        scroll.loadView()
        scroll.view.frame = NSRect(x: 0, y: 0, width: 700, height: 500)
        let m1 = MessageDTO(id: "m1", botID: "b", userID: "u", seq: 1, role: .user, content: "one", status: .completed, createdAt: now, updatedAt: now)
        let m2 = MessageDTO(id: "m2", botID: "b", userID: "u", seq: 2, role: .assistant, content: "two", status: .completed, createdAt: now, updatedAt: now)
        scroll.applySnapshot(
            bot: nil,
            messages: [
                KeyedMessage(id: "s:m1", message: m1, displayContent: m1.content),
                KeyedMessage(id: "s:m2", message: m2, displayContent: m2.content)
            ],
            isStreaming: false,
            statusText: nil,
            hasMoreBefore: false
        )
        let row1 = try XCTUnwrap(scroll.retainedRows["s:m1"])
        let row2 = try XCTUnwrap(scroll.retainedRows["s:m2"])

        scroll.jumpToMessage(rowKey: "s:m1")
        XCTAssertTrue(row1.isHighlighted)
        scroll.jumpToMessage(rowKey: "s:m2", highlightDurationNanoseconds: 40_000_000)
        XCTAssertFalse(row1.isHighlighted, "Switching Cmd+F match must immediately clear previous row highlight")
        XCTAssertTrue(row2.isHighlighted)
        XCTAssertEqual(scroll.highlightedRowKey, "s:m2")

        // R2-P1-2: After 1.2s (40ms in test) fade-out completes, highlightedRowKey resets to nil
        // and subsequent applySnapshot while Find Bar stays open must NEVER re-light the faded row.
        try await Task.sleep(nanoseconds: 90_000_000)
        XCTAssertFalse(row2.isHighlighted, "pulseHighlight must auto-fade after duration")
        XCTAssertNil(scroll.highlightedRowKey, "highlightedRowKey must clear when pulse fade-out completes")
        scroll.applySnapshot(
            bot: nil,
            messages: [
                KeyedMessage(id: "s:m1", message: m1, displayContent: m1.content),
                KeyedMessage(id: "s:m2", message: m2, displayContent: m2.content)
            ],
            isStreaming: false,
            statusText: nil,
            hasMoreBefore: false
        )
        XCTAssertFalse(row2.isHighlighted, "Subsequent applySnapshot after pulse fade-out must keep row unhighlighted")

        // 3. P1-11: Background bot .runFinished marks needsRefresh = true.
        let ws = WorkspaceStore(session: session, threadStore: threadStore, defaults: defaults)
        let botA = BotDTO(id: "bot-A", userID: "u-fast", name: "A", avatarIcon: "clover", avatarColor: "graphite", createdAt: now, updatedAt: now)
        let botB = BotDTO(id: "bot-B", userID: "u-fast", name: "B", avatarIcon: "sparkle", avatarColor: "cobalt", createdAt: now, updatedAt: now)
        ws.seedForPreviewOrTest(bots: [botA, botB], selectedBotID: "bot-A")
        let finishedJSON = #"{"event":"run_finished","user_id":"u-fast","change_seq":10,"timestamp":"2026-12-30T10:03:00Z","data":{"bot_id":"bot-B","run_id":"r-bg","status":"completed","preview":"Done!"}}"#
        await ws.handleRawSyncSSEEvent(SSEEvent(id: "10", event: "run_finished", data: finishedJSON))
        XCTAssertTrue(threadStore.state(for: "bot-B").needsRefresh)
    }

    // MARK: - 10. R2-P1-1 Question & Approval Failure Releases In-Flight Lock + R2-P2-1 Unauthorized Stream Cleanup/Resume

    @MainActor
    func testQuestionAndApprovalFailureReleasesInFlightLockAndAllowsRetry() async throws {
        struct MockQuestionDecisionPayload: Codable {
            let question: QuestionDTO
            let runID: String?
            enum CodingKeys: String, CodingKey {
                case question
                case runID = "run_id"
            }
        }

        final class FlakyCardTransport: HTTPTransport, @unchecked Sendable {
            private let lock = NSLock()
            private let loginData: Data
            private let questionSuccessData: Data
            private let approvalSuccessData: Data
            private var questionAttempts = 0
            private var approvalAttempts = 0

            init(loginData: Data, questionSuccessData: Data, approvalSuccessData: Data) {
                self.loginData = loginData
                self.questionSuccessData = questionSuccessData
                self.approvalSuccessData = approvalSuccessData
            }

            func send(_ request: HTTPRequest) async throws -> HTTPResponse {
                switch request.url.path {
                case "/v1/auth/login":
                    return HTTPResponse(statusCode: 200, body: loginData)
                case "/v1/questions/q-1/answer":
                    let attempt = lock.withLock {
                        questionAttempts += 1
                        return questionAttempts
                    }
                    if attempt == 1 {
                        return HTTPResponse(statusCode: 500, body: Data(#"{"error":{"code":"ERR_INTERNAL","message":"server error"}}"#.utf8))
                    }
                    return HTTPResponse(statusCode: 200, body: questionSuccessData)
                case "/v1/approvals/a-1/approve":
                    let attempt = lock.withLock {
                        approvalAttempts += 1
                        return approvalAttempts
                    }
                    if attempt == 1 {
                        throw FairyAPIError.transportError("network offline")
                    }
                    return HTTPResponse(statusCode: 200, body: approvalSuccessData)
                default:
                    return HTTPResponse(statusCode: 404)
                }
            }

            func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
                try await send(request)
            }

            func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
                HTTPStreamResponse(statusCode: 200, headers: [:], chunks: AsyncThrowingStream { $0.finish() })
            }
        }

        let suite = "com.eloxt.fairy.tests.cards.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        let now = Date()
        let user = UserDTO(
            id: "u-card",
            email: "card@fairy.test",
            nickname: "Card",
            role: .user,
            status: .active,
            tokenVersion: 1,
            createdAt: now,
            updatedAt: now
        )
        let loginData = try FairyJSON.encoder.encode(
            APIResponse(
                data: AuthResponse(
                    accessToken: "acc-card",
                    accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-card",
                    refreshExpiresAt: now.addingTimeInterval(86400),
                    user: user
                ),
                error: nil
            )
        )

        let pendingQuestion = QuestionDTO(id: "q-1", botID: "bot-1", messageID: "m-card", status: .pending, createdAt: now, updatedAt: now)
        let answeredQuestion = QuestionDTO(id: "q-1", botID: "bot-1", messageID: "m-card", status: .answered, createdAt: now, updatedAt: now)
        let pendingApproval = ToolApprovalDTO(
            id: "a-1",
            botID: "bot-1",
            messageID: "m-card",
            toolName: "run_cmd",
            humanTitle: "Run command",
            riskLevel: .write,
            status: .pending,
            createdAt: now,
            updatedAt: now
        )
        let approvedApproval = ToolApprovalDTO(
            id: "a-1",
            botID: "bot-1",
            messageID: "m-card",
            toolName: "run_cmd",
            humanTitle: "Run command",
            riskLevel: .write,
            status: .succeeded,
            createdAt: now,
            updatedAt: now
        )

        let questionSuccessData = try FairyJSON.encoder.encode(
            APIResponse(data: MockQuestionDecisionPayload(question: answeredQuestion, runID: nil), error: nil)
        )
        let approvalSuccessData = try FairyJSON.encoder.encode(
            APIResponse(data: ApprovalDecisionResponse(approval: approvedApproval, runID: nil), error: nil)
        )

        let transport = FlakyCardTransport(
            loginData: loginData,
            questionSuccessData: questionSuccessData,
            approvalSuccessData: approvalSuccessData
        )
        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults),
            transport: transport,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        try await session.login(email: "card@fairy.test", password: "password123")

        let threadStore = ThreadStore(session: session)
        let initialMsg = MessageDTO(
            id: "m-card",
            botID: "bot-1",
            userID: "u-card",
            seq: 1,
            role: .assistant,
            content: "Need input",
            status: .completed,
            approvals: [pendingApproval],
            questions: [pendingQuestion],
            createdAt: now,
            updatedAt: now
        )
        threadStore.applySyncedMessage(initialMsg)

        // 1. Question submit: attempt 1 fails with 500 -> inFlightQuestionIDs clears immediately; attempt 2 succeeds.
        await threadStore.submitQuestionAnswer(botID: "bot-1", questionID: "q-1", answers: [])
        XCTAssertFalse(threadStore.inFlightQuestionIDs.contains("q-1"), "Failed question submit must clear inFlightQuestionIDs immediately")
        XCTAssertEqual(threadStore.state(for: "bot-1").ledger.orderedMessages.first?.questions?.first?.status, ToolQuestionStatus.pending)

        await threadStore.submitQuestionAnswer(botID: "bot-1", questionID: "q-1", answers: [])
        XCTAssertFalse(threadStore.inFlightQuestionIDs.contains("q-1"))
        XCTAssertEqual(threadStore.state(for: "bot-1").ledger.orderedMessages.first?.questions?.first?.status, ToolQuestionStatus.answered)

        // 2. Approval decision: attempt 1 fails with transport error -> inFlightApprovalIDs clears immediately; attempt 2 succeeds.
        await threadStore.approveToolApproval(botID: "bot-1", approvalID: "a-1", rememberForTurn: false)
        XCTAssertFalse(threadStore.inFlightApprovalIDs.contains("a-1"), "Failed approval decision must clear inFlightApprovalIDs immediately")
        XCTAssertEqual(threadStore.state(for: "bot-1").ledger.orderedMessages.first?.approvals?.first?.status, ToolApprovalStatus.pending)

        await threadStore.approveToolApproval(botID: "bot-1", approvalID: "a-1", rememberForTurn: false)
        XCTAssertFalse(threadStore.inFlightApprovalIDs.contains("a-1"))
        XCTAssertEqual(threadStore.state(for: "bot-1").ledger.orderedMessages.first?.approvals?.first?.status, ToolApprovalStatus.succeeded)
    }

    @MainActor
    func testConsumeRunStreamUnauthorizedRecoversOrClearsStreamingState() async throws {
        final class UnauthStreamTransport: HTTPTransport, @unchecked Sendable {
            private let lock = NSLock()
            private var _send: @Sendable (HTTPRequest) async throws -> HTTPResponse
            private var _stream: @Sendable (HTTPRequest, Int) async throws -> HTTPStreamResponse
            private var streamCount = 0

            init(
                send: @escaping @Sendable (HTTPRequest) async throws -> HTTPResponse,
                stream: @escaping @Sendable (HTTPRequest, Int) async throws -> HTTPStreamResponse
            ) {
                self._send = send
                self._stream = stream
            }

            func reset(
                send: @escaping @Sendable (HTTPRequest) async throws -> HTTPResponse,
                stream: @escaping @Sendable (HTTPRequest, Int) async throws -> HTTPStreamResponse
            ) {
                lock.withLock {
                    _send = send
                    _stream = stream
                    streamCount = 0
                }
            }

            func send(_ request: HTTPRequest) async throws -> HTTPResponse {
                let h = lock.withLock { _send }
                return try await h(request)
            }

            func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
                try await send(request)
            }

            func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
                let (h, idx) = lock.withLock { () -> (@Sendable (HTTPRequest, Int) async throws -> HTTPStreamResponse, Int) in
                    streamCount += 1
                    return (_stream, streamCount)
                }
                return try await h(request, idx)
            }
        }

        let suite = "com.eloxt.fairy.tests.unauthstream.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        let now = Date()
        let user = UserDTO(
            id: "u-unauth",
            email: "unauth@fairy.test",
            nickname: "Unauth",
            role: .user,
            status: .active,
            tokenVersion: 1,
            createdAt: now,
            updatedAt: now
        )
        let loginData = try FairyJSON.encoder.encode(
            APIResponse(
                data: AuthResponse(
                    accessToken: "acc-u",
                    accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-u",
                    refreshExpiresAt: now.addingTimeInterval(86400),
                    user: user
                ),
                error: nil
            )
        )
        let meData = try FairyJSON.encoder.encode(
            APIResponse(data: MeResponse(user: user, activeModelSupportsVision: true), error: nil)
        )

        // Case A: stream throws .unauthorized once, foreground recovery keeps session authenticated -> reconnects & completes cleanly.
        let transport = UnauthStreamTransport(
            send: { req in
                switch req.url.path {
                case "/v1/auth/login": return HTTPResponse(statusCode: 200, body: loginData)
                case "/v1/auth/me": return HTTPResponse(statusCode: 200, body: meData)
                default: return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"messages":[],"has_more_before":false}}"#.utf8))
                }
            },
            stream: { _, attempt in
                if attempt == 1 {
                    throw FairyAPIError.unauthorized
                }
                let sse = """
                id: u-1
                event: status
                data: {"event":"status","run_id":"run-recover","timestamp":"2026-12-30T10:10:00Z","data":{"bot_id":"bot-u","message_id":"m-rec","text":"Resumed"}}

                id: u-2
                event: delta
                data: {"event":"delta","run_id":"run-recover","timestamp":"2026-12-30T10:10:01Z","data":{"text":"Recovered!"}}

                id: u-3
                event: done
                data: {"event":"done","run_id":"run-recover","timestamp":"2026-12-30T10:10:02Z","data":{}}
                """ + "\n\n"
                return HTTPStreamResponse(
                    statusCode: 200,
                    headers: [:],
                    chunks: AsyncThrowingStream { cont in
                        cont.yield(Data(sse.utf8))
                        cont.finish()
                    }
                )
            }
        )

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults),
            transport: transport,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        try await session.login(email: "unauth@fairy.test", password: "password123")

        let threadStore = ThreadStore(
            session: session,
            maxStreamReconnectAttempts: 3,
            streamReconnectBaseBackoffNanoseconds: 5_000_000
        )
        threadStore.attachToActiveRunIfNeeded(botID: "bot-u", runID: "run-recover")
        for _ in 0..<60 where threadStore.state(for: "bot-u").isStreaming {
            try await Task.sleep(nanoseconds: 10_000_000)
        }
        XCTAssertTrue(session.isAuthenticated)
        XCTAssertFalse(threadStore.state(for: "bot-u").isStreaming)
        XCTAssertEqual(threadStore.state(for: "bot-u").ledger.orderedMessages.first(where: { $0.id == "m-rec" })?.content, "Recovered!")

        // Case B: stream throws .unauthorized and session is revoked (401 on /auth/me & /auth/refresh) -> clears activeRunID & activeStreamingMessageID.
        transport.reset(
            send: { _ in HTTPResponse(statusCode: 401) },
            stream: { _, _ in throw FairyAPIError.unauthorized }
        )
        threadStore.state(for: "bot-u").activeStreamingMessageID = "m-zombie"
        threadStore.attachToActiveRunIfNeeded(botID: "bot-u", runID: "run-revoked")
        for _ in 0..<60 where threadStore.state(for: "bot-u").isStreaming {
            try await Task.sleep(nanoseconds: 10_000_000)
        }
        XCTAssertFalse(session.isAuthenticated)
        XCTAssertFalse(threadStore.state(for: "bot-u").isStreaming, "Logged-out unauthorized stream must clear activeRunID")
        XCTAssertNil(threadStore.state(for: "bot-u").activeStreamingMessageID, "Logged-out unauthorized stream must clear activeStreamingMessageID")
    }
}
