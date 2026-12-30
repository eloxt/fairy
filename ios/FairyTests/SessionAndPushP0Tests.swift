import FairyCore
import Foundation
import UIKit
import XCTest
@testable import Fairy

/// Deterministic mock `HTTPTransport` for offline R2 P0/P1/P2 session, SSE, cache, and push tests.
private actor MockHTTPTransport: HTTPTransport {
    typealias SendHandler = @Sendable (HTTPRequest) async throws -> HTTPResponse
    typealias StreamHandler = @Sendable (HTTPRequest) async throws -> HTTPStreamResponse

    private var sendHandler: SendHandler
    private var streamHandler: StreamHandler
    private var recordedRequests: [HTTPRequest] = []
    private var recordedStreamRequests: [HTTPRequest] = []

    init(
        sendHandler: @escaping SendHandler = { _ in throw FairyAPIError.transportError("offline") },
        streamHandler: @escaping StreamHandler = { _ in throw FairyAPIError.transportError("offline") }
    ) {
        self.sendHandler = sendHandler
        self.streamHandler = streamHandler
    }

    func setSendHandler(_ handler: @escaping SendHandler) {
        self.sendHandler = handler
    }

    func setStreamHandler(_ handler: @escaping StreamHandler) {
        self.streamHandler = handler
    }

    func send(_ request: HTTPRequest) async throws -> HTTPResponse {
        recordedRequests.append(request)
        return try await sendHandler(request)
    }

    func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
        recordedRequests.append(request)
        return try await sendHandler(request)
    }

    func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
        recordedStreamRequests.append(request)
        return try await streamHandler(request)
    }

    func allRequests() -> [HTTPRequest] { recordedRequests }
    func allStreamRequests() -> [HTTPRequest] { recordedStreamRequests }
}

private final class AtomicCounter: @unchecked Sendable {
    private let lock = NSLock()
    private var value = 0

    func increment() -> Int {
        lock.lock()
        defer { lock.unlock() }
        value += 1
        return value
    }

    var current: Int {
        lock.lock()
        defer { lock.unlock() }
        return value
    }
}

private struct TestJSONEnvelopeBox<Inner: Encodable>: Encodable {
    let ok = true
    let data: Inner
}

private struct TestMessageCreatedPayload: Encodable {
    let botID: String
    let message: MessageDTO

    enum CodingKeys: String, CodingKey {
        case botID = "bot_id"
        case message
    }
}

@MainActor
final class SessionAndPushP0Tests: XCTestCase {
    private func makeTempDir() throws -> URL {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("FairyP0Tests-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        return dir
    }

    private func makeIsolatedDefaults() -> UserDefaults {
        let suite = "com.fairy.tests.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defaults.removePersistentDomain(forName: suite)
        return defaults
    }

    private func makeValidCredentials(userID: String = "user-1") -> AuthCredentials {
        AuthCredentials(
            accessToken: "access-token-\(userID)",
            accessExpiresAt: Date().addingTimeInterval(3600),
            refreshToken: "refresh-token-\(userID)",
            refreshExpiresAt: Date().addingTimeInterval(86400),
            deviceID: "dev-1",
            userID: userID
        )
    }

    private func jsonEnvelope<T: Encodable>(_ payload: T) throws -> Data {
        try FairyJSON.encoder.encode(TestJSONEnvelopeBox(data: payload))
    }

    private func jsonValue<T: Encodable>(_ payload: T) throws -> JSONValue {
        let data = try FairyJSON.encoder.encode(payload)
        return try FairyJSON.decoder.decode(JSONValue.self, from: data)
    }

    private func runSSEFrame<T: Encodable>(
        id: String,
        event: SSEEventType,
        runID: String,
        payload: T
    ) throws -> String {
        let envelope = RunSSEEnvelope(
            id: id,
            event: event,
            runID: runID,
            timestamp: Date(timeIntervalSince1970: 1_781_524_800),
            data: try jsonValue(payload)
        )
        let json = String(decoding: try FairyJSON.encoder.encode(envelope), as: UTF8.self)
        return "id: \(id)\nevent: \(event.rawValue)\ndata: \(json)\n\n"
    }

    private func syncSSEEvent<T: Encodable>(
        id: String,
        event: UserEventType,
        userID: String,
        changeSeq: Int64,
        payload: T
    ) throws -> SSEEvent {
        let envelope = SyncEventEnvelope(
            event: event,
            userID: userID,
            changeSeq: changeSeq,
            timestamp: Date(timeIntervalSince1970: 1_781_525_400),
            data: try jsonValue(payload)
        )
        let json = String(decoding: try FairyJSON.encoder.encode(envelope), as: UTF8.self)
        return SSEEvent(id: id, event: event.rawValue, data: json)
    }

    // MARK: - P0-1: Run SSE Last-Event-ID Persistence, Reconnect & Pre-Status Pacer Flush

    func testP0_1_RunStreamFlushesPacerBeforeStatusSwitchAndResumesWithLastEventID() async throws {
        let tempDir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let emptyMessagesData = try jsonEnvelope(
            ListMessagesResponse(messages: [], hasMoreBefore: false, hasMoreAfter: false)
        )
        let attempt1Payload = try [
            runSSEFrame(id: "evt-1", event: .delta, runID: "run-1", payload: SSEDeltaPayload(text: "Hello ")),
            runSSEFrame(id: "evt-2", event: .delta, runID: "run-1", payload: SSEDeltaPayload(text: "bubble1")),
            runSSEFrame(
                id: "evt-3",
                event: .status,
                runID: "run-1",
                payload: SSEStatusPayload(botID: "bot-1", messageID: "msg-b2", text: "思考第二段")
            ),
            runSSEFrame(id: "evt-4", event: .delta, runID: "run-1", payload: SSEDeltaPayload(text: "Second bubble")),
        ].joined()
        let attempt2Payload = try runSSEFrame(
            id: "evt-5",
            event: .done,
            runID: "run-1",
            payload: SSEDonePayload(
                message: MessageDTO(
                    id: "msg-b2",
                    botID: "bot-1",
                    userID: "user-1",
                    seq: 2,
                    role: .assistant,
                    content: "Second bubble",
                    status: .completed,
                    runID: "run-1"
                )
            )
        )

        let streamAttempt = AtomicCounter()
        let transport = MockHTTPTransport(
            sendHandler: { req in
                if req.url.path.contains("/messages") {
                    return HTTPResponse(statusCode: 200, body: emptyMessagesData)
                }
                return HTTPResponse(statusCode: 200, body: #"{"ok":true,"data":{"ok":true}}"#.data(using: .utf8)!)
            },
            streamHandler: { req in
                guard req.url.path.contains("/runs/run-1/stream") else {
                    throw FairyAPIError.transportError("unexpected stream")
                }
                let attempt = streamAttempt.increment()
                let chunks = AsyncThrowingStream<Data, Error> { continuation in
                    if attempt == 1 {
                        continuation.yield(Data(attempt1Payload.utf8))
                        continuation.finish()
                    } else {
                        continuation.yield(Data(attempt2Payload.utf8))
                        continuation.finish()
                    }
                }
                return HTTPStreamResponse(statusCode: 200, headers: ["Content-Type": "text/event-stream"], chunks: chunks)
            }
        )

        let store = InMemoryTokenStore(initial: makeValidCredentials(userID: "user-1"))
        let session = AppSessionController(
            tokenStore: store,
            defaults: makeIsolatedDefaults(),
            cacheDirectory: tempDir,
            transport: transport,
            bindAppDelegateHooks: false
        )
        _ = try session.ensureAPIClient()

        session.attachRunStream(botID: "bot-1", runID: "run-1", maxAttempts: 3, baseBackoffNanoseconds: 5_000_000)

        for _ in 0..<50 {
            if streamAttempt.current >= 2, session.ledgersByBotID["bot-1"]?.activeRunID == nil {
                break
            }
            try? await Task.sleep(nanoseconds: 20_000_000)
        }

        let streamReqs = await transport.allStreamRequests()
        XCTAssertEqual(streamReqs.count, 2, "Expected bounded reconnect after EOF")
        XCTAssertNil(streamReqs[0].headers["Last-Event-ID"])
        XCTAssertEqual(streamReqs[1].headers["Last-Event-ID"], "evt-4", "Reconnect MUST carry saved Last-Event-ID")

        let ledger = try XCTUnwrap(session.ledgersByBotID["bot-1"])
        let bubble1 = ledger.messagesByKey.values.first { $0.id == "run-run-1" }
        let bubble2 = ledger.messagesByKey.values.first { $0.id == "msg-b2" }
        XCTAssertEqual(bubble1?.content, "Hello bubble1", "Buffered deltas before `.status` must stay in bubble 1")
        XCTAssertEqual(bubble2?.content, "Second bubble", "Bubble 2 must not contain leaked deltas from bubble 1")
        XCTAssertNil(ledger.activeRunID)
        XCTAssertNil(session.runLastEventIDByKey[AppSessionController.runStreamKey(botID: "bot-1", runID: "run-1")])
    }

    func testP0_1_BackgroundTransitionCancelsStreamsWhilePreservingLastEventID() async throws {
        let tempDir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let initialChunk = try [
            runSSEFrame(
                id: "evt-bg-98",
                event: .status,
                runID: "run-bg",
                payload: SSEStatusPayload(botID: "bot-bg", messageID: "msg-bg-live", text: "执行中")
            ),
            runSSEFrame(id: "evt-bg-99", event: .delta, runID: "run-bg", payload: SSEDeltaPayload(text: "Streaming...")),
        ].joined()
        let resumeChunk = try [
            runSSEFrame(id: "evt-bg-100", event: .delta, runID: "run-bg", payload: SSEDeltaPayload(text: " resumed")),
            runSSEFrame(
                id: "evt-bg-101",
                event: .done,
                runID: "run-bg",
                payload: SSEDonePayload(
                    message: MessageDTO(
                        id: "msg-bg-live",
                        botID: "bot-bg",
                        userID: "user-1",
                        seq: 1,
                        role: .assistant,
                        content: "Streaming... resumed",
                        status: .completed,
                        runID: "run-bg"
                    )
                )
            ),
        ].joined()

        let streamAttempt = AtomicCounter()
        let transport = MockHTTPTransport(
            streamHandler: { _ in
                let attempt = streamAttempt.increment()
                let chunks = AsyncThrowingStream<Data, Error> { continuation in
                    if attempt == 1 {
                        continuation.yield(Data(initialChunk.utf8))
                        // Intentionally keep stream open until cancelled by background transition.
                    } else {
                        continuation.yield(Data(resumeChunk.utf8))
                        continuation.finish()
                    }
                }
                return HTTPStreamResponse(statusCode: 200, headers: ["Content-Type": "text/event-stream"], chunks: chunks)
            }
        )

        let store = InMemoryTokenStore(initial: makeValidCredentials(userID: "user-1"))
        let session = AppSessionController(
            tokenStore: store,
            defaults: makeIsolatedDefaults(),
            cacheDirectory: tempDir,
            transport: transport,
            bindAppDelegateHooks: false
        )
        _ = try session.ensureAPIClient()

        session.attachRunStream(botID: "bot-bg", runID: "run-bg", maxAttempts: 2, baseBackoffNanoseconds: 5_000_000)

        let key = AppSessionController.runStreamKey(botID: "bot-bg", runID: "run-bg")
        for _ in 0..<40 where session.runLastEventIDByKey[key] != "evt-bg-99" {
            try? await Task.sleep(nanoseconds: 15_000_000)
        }
        // Let the 33ms pacer flush "Streaming..." into `msg-bg-live` before backgrounding.
        try? await Task.sleep(nanoseconds: 50_000_000)
        XCTAssertEqual(session.runLastEventIDByKey[key], "evt-bg-99")
        XCTAssertEqual(session.runActiveMessageIDByKey[key], "msg-bg-live")

        session.handleBackgroundTransition()
        XCTAssertEqual(
            session.runLastEventIDByKey[key],
            "evt-bg-99",
            "Background transition must preserve Last-Event-ID for foreground resume"
        )
        XCTAssertEqual(
            session.runActiveMessageIDByKey[key],
            "msg-bg-live",
            "Background transition must preserve activeMessageID for direct `.delta` resume (R2-P2-5)"
        )

        // Foreground resume: first event is directly `.delta` (no `.status` header) and must append to `msg-bg-live`.
        session.attachRunStream(botID: "bot-bg", runID: "run-bg", maxAttempts: 2, baseBackoffNanoseconds: 5_000_000)
        for _ in 0..<40 where session.ledgersByBotID["bot-bg"]?.activeRunID != nil || streamAttempt.current < 2 {
            try? await Task.sleep(nanoseconds: 15_000_000)
        }
        let ledger = try XCTUnwrap(session.ledgersByBotID["bot-bg"])
        XCTAssertNil(ledger.messagesByKey.values.first { $0.id == "run-run-bg" }, "Resumed `.delta` must reuse existing `msg-bg-live` rather than creating `run-run-bg`")
        XCTAssertEqual(ledger.messagesByKey.values.first { $0.id == "msg-bg-live" }?.content, "Streaming... resumed")
    }

    // MARK: - P0-2: Background Cache Overwrite & Concurrent Load Race

    func testP0_2_UnloadedBotMessageCreatedMergesWithDiskCacheInsteadOfTruncatingToOne() async throws {
        let tempDir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let store = InMemoryTokenStore(initial: makeValidCredentials(userID: "user-cache"))
        let session = AppSessionController(
            tokenStore: store,
            defaults: makeIsolatedDefaults(),
            cacheDirectory: tempDir,
            transport: MockHTTPTransport(),
            bindAppDelegateHooks: false
        )
        await session.restoreSessionIfPossible()
        XCTAssertEqual(session.effectiveUserID, "user-cache")

        // Seed 10 cached messages on disk for `bot-bg` (unloaded in memory).
        let history: [MessageDTO] = (1...10).map { seq in
            MessageDTO(
                id: "m-\(seq)",
                botID: "bot-bg",
                userID: "user-cache",
                seq: Int64(seq),
                role: seq.isMultiple(of: 2) ? .assistant : .user,
                content: "msg \(seq)",
                status: .completed
            )
        }
        try await session.threadCache.save(userID: "user-cache", botID: "bot-bg", messages: history)
        session.threadCache.purgeMemory()

        // Deliver a Sync SSE `message_created` (wire value uses underscore) for unloaded `bot-bg`.
        let sse = try syncSSEEvent(
            id: "sync-11",
            event: .messageCreated,
            userID: "user-cache",
            changeSeq: 11,
            payload: TestMessageCreatedPayload(
                botID: "bot-bg",
                message: MessageDTO(
                    id: "m-11",
                    botID: "bot-bg",
                    userID: "user-cache",
                    seq: 11,
                    role: .assistant,
                    content: "fresh background message",
                    status: .completed
                )
            )
        )
        session.handleRawSyncSSEEvent(sse)
        await session.drainBotCacheMergeQueue(for: "bot-bg")

        let loaded = await session.threadCache.load(userID: "user-cache", botID: "bot-bg") ?? []
        XCTAssertEqual(loaded.count, 11, "Disk cache must merge into all 10 existing messages rather than truncating to 1")
        XCTAssertTrue(loaded.contains { $0.id == "m-11" })
    }

    // MARK: - R2-P1-1: Concurrent Unloaded `.messageCreated` Serialization & Logout Generation Fencing

    func testR2_P1_1_ConcurrentUnloadedMessageCreatedPreservesAllMessagesWithoutOverwrite() async throws {
        let tempDir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let store = InMemoryTokenStore(initial: makeValidCredentials(userID: "user-fifo"))
        let session = AppSessionController(
            tokenStore: store,
            defaults: makeIsolatedDefaults(),
            cacheDirectory: tempDir,
            transport: MockHTTPTransport(),
            bindAppDelegateHooks: false
        )
        await session.restoreSessionIfPossible()

        let history: [MessageDTO] = (1...10).map { seq in
            MessageDTO(
                id: "m-\(seq)",
                botID: "bot-b",
                userID: "user-fifo",
                seq: Int64(seq),
                role: seq.isMultiple(of: 2) ? .assistant : .user,
                content: "history \(seq)",
                status: .completed
            )
        }
        try await session.threadCache.save(userID: "user-fifo", botID: "bot-b", messages: history)
        session.threadCache.purgeMemory()

        // Fire two `.messageCreated` events (`m-11` and `m-12`) back-to-back for unloaded `bot-b`.
        let sse11 = try syncSSEEvent(
            id: "sync-11",
            event: .messageCreated,
            userID: "user-fifo",
            changeSeq: 11,
            payload: TestMessageCreatedPayload(
                botID: "bot-b",
                message: MessageDTO(
                    id: "m-11",
                    botID: "bot-b",
                    userID: "user-fifo",
                    seq: 11,
                    role: .assistant,
                    content: "concurrent 11",
                    status: .completed
                )
            )
        )
        let sse12 = try syncSSEEvent(
            id: "sync-12",
            event: .messageCreated,
            userID: "user-fifo",
            changeSeq: 12,
            payload: TestMessageCreatedPayload(
                botID: "bot-b",
                message: MessageDTO(
                    id: "m-12",
                    botID: "bot-b",
                    userID: "user-fifo",
                    seq: 12,
                    role: .assistant,
                    content: "concurrent 12",
                    status: .completed
                )
            )
        )
        session.handleRawSyncSSEEvent(sse11)
        session.handleRawSyncSSEEvent(sse12)
        await session.drainBotCacheMergeQueue(for: "bot-b")

        let loaded = await session.threadCache.load(userID: "user-fifo", botID: "bot-b") ?? []
        XCTAssertEqual(loaded.count, 12, "Per-bot FIFO merge queue must preserve both m-11 and m-12 on disk")
        XCTAssertTrue(loaded.contains { $0.id == "m-11" })
        XCTAssertTrue(loaded.contains { $0.id == "m-12" })
    }

    func testR2_P1_1_LogoutFencesInFlightLoadAndMessageCreatedFromResurrectingCaches() async throws {
        let tempDir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let oldUserMsg = MessageDTO(
            id: "secret-1",
            botID: "bot-secret",
            userID: "user-old",
            seq: 1,
            role: .assistant,
            content: "top secret old account text",
            status: .completed
        )
        let listResponseData = try jsonEnvelope(
            ListMessagesResponse(messages: [oldUserMsg], hasMoreBefore: false, hasMoreAfter: false)
        )

        let transport = MockHTTPTransport(
            sendHandler: { req in
                if req.url.path.contains("/messages") {
                    // Delay network response so logout completes while `loadInitialMessages` is in flight.
                    try? await Task.sleep(nanoseconds: 140_000_000)
                    return HTTPResponse(statusCode: 200, body: listResponseData)
                }
                return HTTPResponse(statusCode: 200, body: #"{"ok":true,"data":{"ok":true}}"#.data(using: .utf8)!)
            }
        )

        let store = InMemoryTokenStore(initial: makeValidCredentials(userID: "user-old"))
        let session = AppSessionController(
            tokenStore: store,
            defaults: makeIsolatedDefaults(),
            cacheDirectory: tempDir,
            transport: transport,
            bindAppDelegateHooks: false
        )
        await session.restoreSessionIfPossible()
        XCTAssertEqual(session.effectiveUserID, "user-old")

        // Start in-flight `loadInitialMessages` and enqueue a background `.messageCreated` for the old user.
        let loadTask = Task { @MainActor in
            await session.loadInitialMessages(for: "bot-secret")
        }
        let sse = try syncSSEEvent(
            id: "sync-99",
            event: .messageCreated,
            userID: "user-old",
            changeSeq: 99,
            payload: TestMessageCreatedPayload(
                botID: "bot-secret-bg",
                message: MessageDTO(
                    id: "secret-bg-1",
                    botID: "bot-secret-bg",
                    userID: "user-old",
                    seq: 99,
                    role: .assistant,
                    content: "old account background sse",
                    status: .completed
                )
            )
        )
        session.handleRawSyncSSEEvent(sse)

        // Immediately logout while `loadInitialMessages` and `.messageCreated` merge are still in flight.
        try? await Task.sleep(nanoseconds: 15_000_000)
        await session.logout()

        // Wait for the delayed in-flight network response to finish.
        await loadTask.value
        await session.drainBotCacheMergeQueue(for: "bot-secret")
        await session.drainBotCacheMergeQueue(for: "bot-secret-bg")

        XCTAssertFalse(session.isAuthenticated)
        XCTAssertNil(session.effectiveUserID)
        XCTAssertTrue(session.ledgersByBotID.isEmpty, "In-flight load must NOT resurrect ledgersByBotID after logout")
        XCTAssertFalse(session.isBotLoadedInMemory("bot-secret"), "In-flight load must NOT resurrect loadedBotIDs after logout")

        let cachedSecret = await session.threadCache.load(userID: "user-old", botID: "bot-secret")
        let cachedBg = await session.threadCache.load(userID: "user-old", botID: "bot-secret-bg")
        XCTAssertNil(cachedSecret, "In-flight load must NOT write old-user plaintext back to ThreadCache disk after logout")
        XCTAssertNil(cachedBg, "In-flight `.messageCreated` must NOT resurrect old-user ThreadCache disk after logout")
    }

    func testP0_2_LoadInitialMessagesPreservesConcurrentOptimisticWrite() async throws {
        let tempDir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let store = InMemoryTokenStore(initial: makeValidCredentials(userID: "user-race"))
        let session = AppSessionController(
            tokenStore: store,
            defaults: makeIsolatedDefaults(),
            cacheDirectory: tempDir,
            transport: MockHTTPTransport(),
            bindAppDelegateHooks: false
        )
        await session.restoreSessionIfPossible()

        let diskHistory: [MessageDTO] = (1...3).map { seq in
            MessageDTO(
                id: "disk-\(seq)",
                botID: "bot-race",
                userID: "user-race",
                seq: Int64(seq),
                role: .assistant,
                content: "disk \(seq)",
                status: .completed
            )
        }
        try await session.threadCache.save(userID: "user-race", botID: "bot-race", messages: diskHistory)
        session.threadCache.purgeMemory()

        // Simulate an optimistic user message already recorded before disk hydration completes.
        var preExistingLedger = ThreadLedger(botID: "bot-race")
        preExistingLedger.recordOptimisticUserMessage(
            MessageDTO(
                id: "local-cid-1",
                botID: "bot-race",
                userID: "user-race",
                seq: 0,
                clientMsgID: "cid-1",
                role: .user,
                content: "optimistic send",
                status: .completed
            )
        )
        session.ledgersByBotID["bot-race"] = preExistingLedger

        await session.loadInitialMessages(for: "bot-race")

        let finalLedger = try XCTUnwrap(session.ledgersByBotID["bot-race"])
        XCTAssertEqual(finalLedger.orderedMessages.count, 4, "Must keep both 3 disk messages and 1 concurrent optimistic message")
        XCTAssertTrue(finalLedger.orderedMessages.contains { $0.clientMsgID == "cid-1" })
    }

    // MARK: - P0-3: Logout Teardown, Cancelled Bot PATCH & Offline UserID

    func testP0_3_LogoutClearsAllCachesPendingSeqAndCancelsQueuedBotUpdate() async throws {
        let tempDir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let patchCount = AtomicCounter()
        let transport = MockHTTPTransport(
            sendHandler: { req in
                if req.method == "PATCH" && req.url.path.contains("/v1/bots/") {
                    _ = patchCount.increment()
                    try? await Task.sleep(nanoseconds: 120_000_000)
                    let bot = BotDTO(id: "b1", userID: "u1", name: "Updated")
                    struct Box: Encodable { let ok = true; let data: BotDTO }
                    return HTTPResponse(statusCode: 200, body: try FairyJSON.encoder.encode(Box(data: bot)))
                }
                return HTTPResponse(statusCode: 200, body: #"{"ok":true,"data":{"ok":true}}"#.data(using: .utf8)!)
            }
        )

        let store = InMemoryTokenStore(initial: makeValidCredentials(userID: "u1"))
        let session = AppSessionController(
            tokenStore: store,
            defaults: makeIsolatedDefaults(),
            cacheDirectory: tempDir,
            transport: transport,
            bindAppDelegateHooks: false
        )
        _ = try session.ensureAPIClient()
        session.pendingTargetAroundSeq["b1"] = 42

        // Populate ProseLayoutCache so we can verify logout wipes it.
        ProseLayoutCache.shared.resetStats()
        let probeKey = ProseLeafCacheKey(
            blockID: "logout-probe",
            contentHash: 99,
            width: 240,
            isDark: false,
            baseFontSize: 15,
            roleTag: "p"
        )
        _ = ProseLayoutCache.shared.entry(for: probeKey, constrainedWidth: 240) {
            NSAttributedString(string: "sensitive user text")
        }

        // Enqueue two serialized bot updates, then immediately logout while the first is in flight.
        session.enqueueBotUpdate(botID: "b1", request: UpdateBotRequest(name: "First"))
        session.enqueueBotUpdate(botID: "b1", request: UpdateBotRequest(name: "SecondShouldCancel"))
        try? await Task.sleep(nanoseconds: 20_000_000)
        await session.logout()
        try? await Task.sleep(nanoseconds: 180_000_000)

        XCTAssertTrue(session.pendingTargetAroundSeq.isEmpty)
        XCTAssertNil(session.authenticatedUserID)
        XCTAssertFalse(session.isAuthenticated)
        XCTAssertLessThanOrEqual(patchCount.current, 1, "Queued second PATCH must be cancelled and never hit the network after logout")

        // Verify ProseLayoutCache was wiped (re-querying probeKey is a cache miss).
        let missesBefore = ProseLayoutCache.shared.misses
        _ = ProseLayoutCache.shared.entry(for: probeKey, constrainedWidth: 240) {
            NSAttributedString(string: "sensitive user text")
        }
        XCTAssertEqual(ProseLayoutCache.shared.misses, missesBefore + 1, "ProseLayoutCache must be cleared on logout")
    }

    // MARK: - P0-4: Cold-Launch DeepLink Buffer, SingleShotBackgroundCompletion & Coordinator Outcome

    func testP0_4_ColdLaunchDeepLinkBufferedAndConsumedAfterBootstrap() async throws {
        let tempDir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let user = UserDTO(id: "u-dl", email: "dl@fairy.app", nickname: "DL", role: .user)
        let bot = BotDTO(id: "bot-deep", userID: "u-dl", name: "DeepBot")
        let bootstrapData = try jsonEnvelope(
            SyncBootstrapResponse(user: user, bots: [bot], botSections: [], changeSeq: 5, serverTime: Date())
        )
        let devicesData = try jsonEnvelope(ListClientDevicesResponse(devices: []))

        let transport = MockHTTPTransport(
            sendHandler: { req in
                if req.url.path.hasSuffix("/v1/sync/bootstrap") {
                    return HTTPResponse(statusCode: 200, body: bootstrapData)
                }
                if req.url.path.hasSuffix("/v1/client-tools/devices") {
                    return HTTPResponse(statusCode: 200, body: devicesData)
                }
                throw FairyAPIError.transportError("skip optional")
            }
        )

        let store = InMemoryTokenStore(initial: makeValidCredentials(userID: "u-dl"))
        let session = AppSessionController(
            tokenStore: store,
            defaults: makeIsolatedDefaults(),
            cacheDirectory: tempDir,
            transport: transport,
            bindAppDelegateHooks: false
        )

        let deepRoute = DeepLinkRoute.botApproval(botID: "bot-deep", approvalID: "ap-9", messageID: "m-9")
        session.handleDeepLinkRoute(deepRoute)
        XCTAssertNil(session.activeBotID)
        XCTAssertEqual(session.pendingDeepLinkRoute, deepRoute)

        await session.restoreSessionIfPossible()

        XCTAssertNil(session.pendingDeepLinkRoute)
        XCTAssertEqual(session.activeBotID, "bot-deep")
        XCTAssertFalse(session.isDrawerOpen)
        await session.logout()

        // R2-P2-5(a): Unauthenticated cold launch clears pendingDeepLinkRoute to prevent cross-account jump.
        let anonSession = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: makeIsolatedDefaults(),
            cacheDirectory: tempDir,
            transport: MockHTTPTransport(),
            bindAppDelegateHooks: false
        )
        anonSession.handleDeepLinkRoute(deepRoute)
        XCTAssertEqual(anonSession.pendingDeepLinkRoute, deepRoute)
        await anonSession.restoreSessionIfPossible()
        XCTAssertNil(anonSession.pendingDeepLinkRoute, "Unauthenticated restore must clear buffered deep link")
    }

    func testP0_4_SingleShotBackgroundCompletionFiresStrictlyOnceUnderExpirationRace() {
        let completionCalls = AtomicCounter()
        let endTaskCalls = AtomicCounter()
        var capturedExpiration: (@Sendable () -> Void)?

        let guardObj = SingleShotBackgroundCompletion(
            beginBackgroundTask: { expiration in
                capturedExpiration = expiration
                return UIBackgroundTaskIdentifier(rawValue: 77)
            },
            endBackgroundTask: { id in
                XCTAssertEqual(id.rawValue, 77)
                _ = endTaskCalls.increment()
            },
            completion: {
                _ = completionCalls.increment()
            }
        )

        guardObj.finishOnce()
        capturedExpiration?()
        guardObj.finishOnce()

        XCTAssertTrue(guardObj.isFinished)
        XCTAssertEqual(completionCalls.current, 1, "UNUserNotificationCenter completionHandler must fire strictly once")
        XCTAssertEqual(endTaskCalls.current, 1, "UIApplication.endBackgroundTask must fire strictly once")
    }

    func testP0_4_ApprovalCoordinatorReminderOutcomeSchedulesLocalReminder() async throws {
        let tempDir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: makeIsolatedDefaults(),
            cacheDirectory: tempDir,
            transport: MockHTTPTransport(),
            bindAppDelegateHooks: false
        )

        var recordedReminder: (title: String, body: String, botID: String?, approvalID: String)?
        await session.applyApprovalCoordinatorOutcome(
            .needsLocalReminder(
                title: "审批操作待确认",
                body: "网络不可用，请打开应用完成确认。",
                botID: "bot-rem",
                approvalID: "ap-rem",
                reason: .networkOrServerError
            ),
            botID: "bot-rem"
        ) { title, body, botID, approvalID in
            recordedReminder = (title, body, botID, approvalID)
        }

        XCTAssertEqual(recordedReminder?.title, "审批操作待确认")
        XCTAssertEqual(recordedReminder?.botID, "bot-rem")
        XCTAssertEqual(recordedReminder?.approvalID, "ap-rem")
    }

    // MARK: - P2-1, P2-7, P2-8: Keychain Scoping, Quiet Hours Validation, OAuth URL Policy

    func testP2_KeychainScopingQuietHoursValidationAndOAuthURLPolicy() async throws {
        // P2-1: Distinct server URLs map to distinct Keychain account keys.
        let keyA = KeychainTokenStore.accountKey(forServerURL: "https://a.fairy.app/")
        let keyB = KeychainTokenStore.accountKey(forServerURL: "https://b.fairy.app")
        let keyANorm = KeychainTokenStore.accountKey(forServerURL: "https://A.FAIRY.APP")
        XCTAssertNotEqual(keyA, keyB)
        XCTAssertEqual(keyA, keyANorm)

        // P2-7: Equal quiet hours start/end is rejected with user-visible error.
        let tempDir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempDir) }
        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: makeIsolatedDefaults(),
            cacheDirectory: tempDir,
            transport: MockHTTPTransport(),
            bindAppDelegateHooks: false
        )
        session.quietHoursEnabled = true
        session.quietStartHour = 22
        session.quietEndHour = 22
        let ok = await session.syncPushPreferences()
        XCTAssertFalse(ok)
        XCTAssertNotNil(session.pushSyncError)

        // P2-8: OAuth authorize URL requires HTTPS for remote hosts and allows HTTP only for localhost/LAN.
        XCTAssertNoThrow(try OAuthSessionPresenter.validateAuthorizeURL("https://auth.example.com/oauth/authorize?client_id=1"))
        XCTAssertNoThrow(try OAuthSessionPresenter.validateAuthorizeURL("http://localhost:8080/oauth/authorize"))
        XCTAssertThrowsError(try OAuthSessionPresenter.validateAuthorizeURL("http://remote.example.com/oauth/authorize"))
        XCTAssertThrowsError(try OAuthSessionPresenter.validateAuthorizeURL("javascript:alert(1)"))
    }

    // MARK: - M3 AC-17: APNs 4-Event Payload Routing, PushEnvironmentDetector & Badge Sync

    func testM3_AC17_FourAPNsEventPayloadsRoutingAndPushEnvironmentDetector() throws {
        let replyUserInfo: [AnyHashable: Any] = [
            "fairy": [
                "event_type": "run_finished",
                "bot_id": "bot-1",
                "message_id": "msg-10",
            ],
        ]
        let approvalUserInfo: [AnyHashable: Any] = [
            "fairy": [
                "event_type": "approval_required",
                "bot_id": "bot-2",
                "approval_id": "ap-22",
                "message_id": "msg-22",
            ],
        ]
        let questionUserInfo: [AnyHashable: Any] = [
            "fairy": [
                "event_type": "question_required",
                "bot_id": "bot-3",
                "question_id": "q-33",
                "message_id": "msg-33",
            ],
        ]
        let scheduleUserInfo: [AnyHashable: Any] = [
            "fairy": [
                "event_type": "schedule_triggered",
                "bot_id": "bot-4",
                "message_id": "msg-44",
            ],
        ]

        let p1 = try XCTUnwrap(AppDelegate.parsePayload(from: replyUserInfo))
        let p2 = try XCTUnwrap(AppDelegate.parsePayload(from: approvalUserInfo))
        let p3 = try XCTUnwrap(AppDelegate.parsePayload(from: questionUserInfo))
        let p4 = try XCTUnwrap(AppDelegate.parsePayload(from: scheduleUserInfo))

        XCTAssertEqual(DeepLinkRouter.route(pushPayload: p1), .botChat(botID: "bot-1", messageID: "msg-10"))
        XCTAssertEqual(DeepLinkRouter.route(pushPayload: p2), .botApproval(botID: "bot-2", approvalID: "ap-22", messageID: "msg-22"))
        XCTAssertEqual(DeepLinkRouter.route(pushPayload: p3), .botQuestion(botID: "bot-3", questionID: "q-33", messageID: "msg-33"))
        XCTAssertEqual(DeepLinkRouter.route(pushPayload: p4), .botChat(botID: "bot-4", messageID: "msg-44"))

        // PushEnvironmentDetector parses embedded.mobileprovision aps-environment accurately
        let devProvision = Data("<plist><dict><key>Entitlements</key><dict><key>aps-environment</key><string>development</string></dict></dict></plist>".utf8)
        let prodProvision = Data("<plist><dict><key>Entitlements</key><dict><key>aps-environment</key><string>production</string></dict></dict></plist>".utf8)
        XCTAssertEqual(PushEnvironmentDetector.detect(mobileProvisionData: devProvision, isDebugBuild: false), .sandbox)
        XCTAssertEqual(PushEnvironmentDetector.detect(mobileProvisionData: prodProvision, isDebugBuild: true), .production)
        XCTAssertEqual(PushEnvironmentDetector.detect(mobileProvisionData: nil, isDebugBuild: true), .sandbox)
        XCTAssertEqual(PushEnvironmentDetector.detect(mobileProvisionData: nil, isDebugBuild: false), .production)
    }

    func testM3_AC17_PushDeepLinkBuffersColdLaunchAndAnchorsMessageIDWithBadgeSync() async throws {
        let tempDir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let user = UserDTO(id: "user-push", email: "u@fairy.test", nickname: "Tester")
        let bot = BotDTO(
            id: "bot-push",
            userID: "user-push",
            name: "PushBot",
            lastMessageSeq: 8,
            lastReadSeq: 5,
            unreadCount: 3
        )
        let bootstrapData = try jsonEnvelope(
            SyncBootstrapResponse(
                user: user,
                bots: [bot],
                botSections: [],
                changeSeq: 12,
                serverTime: Date()
            )
        )
        let botsData = try jsonEnvelope(ListBotsResponse(bots: [bot]))
        let sectionsData = try jsonEnvelope(ListBotSectionsResponse(sections: []))

        let transport = MockHTTPTransport(sendHandler: { req in
            if req.url.path.contains("/sync/bootstrap") {
                return HTTPResponse(statusCode: 200, body: bootstrapData)
            }
            if req.url.path.contains("/bot-sections") {
                return HTTPResponse(statusCode: 200, body: sectionsData)
            }
            if req.url.path.contains("/bots") {
                return HTTPResponse(statusCode: 200, body: botsData)
            }
            return HTTPResponse(statusCode: 200, body: #"{"ok":true,"data":{"ok":true}}"#.data(using: .utf8)!)
        })

        let recordedBadges = AtomicCounter()
        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(initial: makeValidCredentials(userID: "user-push")),
            defaults: makeIsolatedDefaults(),
            cacheDirectory: tempDir,
            transport: transport,
            bindAppDelegateHooks: false
        )
        session.badgeCountUpdater = { (count: Int) in
            if count == 3 {
                _ = recordedBadges.increment()
            }
        }

        // Cold launch: push arrives before authentication completes
        let expectedRoute = DeepLinkRoute.botApproval(botID: "bot-push", approvalID: "ap-9", messageID: "msg-9")
        session.handleDeepLinkRoute(expectedRoute)
        XCTAssertNil(session.activeBotID)
        XCTAssertEqual(session.pendingDeepLinkRoute, expectedRoute)

        await session.restoreSessionIfPossible()
        try? await Task.sleep(nanoseconds: 50_000_000)

        XCTAssertEqual(session.activeBotID, "bot-push")
        XCTAssertFalse(session.isDrawerOpen)
        XCTAssertEqual(session.pendingTargetMessageIDByBotID["bot-push"], "msg-9")
        XCTAssertGreaterThanOrEqual(recordedBadges.current, 1, "Badge count must sync with total unread count (3)")
    }

    // MARK: - M3 AC-18: Notification Category Security, 401 Refresh Retry & Delivered Banner Removal

    func testM3_AC18_ApprovalCategoryRequiresUnlockAndRemovesDeliveredNotificationOnSuccess() async throws {
        let categories = AppDelegate.buildNotificationCategories()
        let approvalCat = try XCTUnwrap(categories.first { $0.identifier == AppDelegate.approvalCategoryIdentifier })
        XCTAssertEqual(approvalCat.actions.count, 2)

        let approveAction = try XCTUnwrap(approvalCat.actions.first { $0.identifier == AppDelegate.approveActionIdentifier })
        let cancelAction = try XCTUnwrap(approvalCat.actions.first { $0.identifier == AppDelegate.cancelActionIdentifier })
        XCTAssertTrue(approveAction.options.contains(.authenticationRequired))
        XCTAssertTrue(cancelAction.options.contains(.authenticationRequired))
        XCTAssertTrue(cancelAction.options.contains(.destructive))

        let tempDir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let refreshedUser = UserDTO(id: "user-ap", email: "ap@fairy.test", nickname: "AP")
        let refreshedTokens = try jsonEnvelope(
            AuthResponse(
                accessToken: "fresh-access-token",
                accessExpiresAt: Date().addingTimeInterval(3600),
                refreshToken: "fresh-refresh-token",
                refreshExpiresAt: Date().addingTimeInterval(86400),
                user: refreshedUser
            )
        )
        let decidedResp = try jsonEnvelope(
            ApprovalDecisionResponse(
                approval: ToolApprovalDTO(
                    id: "ap-401",
                    botID: "bot-ap",
                    messageID: "msg-ap-401",
                    toolCallID: "tc-1",
                    toolName: "shell_exec",
                    humanTitle: "执行 Shell 命令",
                    riskLevel: .destructive,
                    status: .succeeded
                ),
                runID: "run-ap-401"
            )
        )

        let approveAttempts = AtomicCounter()
        let transport = MockHTTPTransport(sendHandler: { req in
            if req.url.path.contains("/auth/refresh") {
                return HTTPResponse(statusCode: 200, body: refreshedTokens)
            }
            if req.url.path.contains("/approvals/ap-401/approve") {
                let attempt = approveAttempts.increment()
                if attempt == 1 {
                    return HTTPResponse(statusCode: 401, body: #"{"ok":false,"error":{"code":"UNAUTHORIZED","message":"expired"}}"#.data(using: .utf8)!)
                }
                XCTAssertEqual(req.headers["Authorization"], "Bearer fresh-access-token")
                return HTTPResponse(statusCode: 200, body: decidedResp)
            }
            return HTTPResponse(statusCode: 200, body: #"{"ok":true,"data":{"ok":true}}"#.data(using: .utf8)!)
        })

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(initial: makeValidCredentials(userID: "user-ap")),
            defaults: makeIsolatedDefaults(),
            cacheDirectory: tempDir,
            transport: transport,
            bindAppDelegateHooks: false
        )

        final class CapturedIDsBox: @unchecked Sendable {
            private let lock = NSLock()
            private var values: [String] = []
            func append(_ ids: [String]) { lock.withLock { values.append(contentsOf: ids) } }
            func snapshot() -> [String] { lock.withLock { values } }
        }
        let removedIDsBox = CapturedIDsBox()
        session.deliveredNotificationRemover = { (ids: [String]) in
            removedIDsBox.append(ids)
        }

        let finished = expectation(description: "quick approval finished")
        session.handleQuickApprovalAction(
            approvalID: "ap-401",
            approve: true,
            botID: "bot-ap",
            notificationIdentifier: "notif-ap-401"
        ) {
            finished.fulfill()
        }

        await fulfillment(of: [finished], timeout: 3.0)
        XCTAssertEqual(approveAttempts.current, 2, "401 must trigger single-flight refresh and retry exactly once")
        XCTAssertEqual(removedIDsBox.snapshot(), ["notif-ap-401"], "Decided quick approval must remove delivered notification banner")
    }

    // MARK: - M3 R3 Polish (R3-P2-1, R3-P2-2, R3-P2-3)

    func testR3_P2_1_ListHoldDoesNotSpawnSettleTaskDuringActiveDrag() {
        final class FakeScrollView: UIScrollView {
            var fakeDragging = false
            var fakeDecelerating = false
            override var isDragging: Bool { fakeDragging }
            override var isDecelerating: Bool { fakeDecelerating }
        }

        var heldStates: [Bool] = []
        let coordinator = HandWatchRepresentable.Coordinator { held in
            heldStates.append(held)
        }
        let sv = FakeScrollView()
        sv.fakeDragging = true
        sv.fakeDecelerating = false

        // Repeated contentOffset ticks while actively dragging must NOT churn settleTask.
        for i in 0..<10 {
            coordinator.handleObservedScrollOffsetChange(in: sv, now: TimeInterval(i) * 0.016)
        }
        XCTAssertEqual(heldStates, [true])
        XCTAssertFalse(coordinator.hasActiveSettleTask, "Active finger drag must not create settleTask")

        // Transition to decelerating after finger lifts -> spawns deceleration settle watcher.
        sv.fakeDragging = false
        sv.fakeDecelerating = true
        coordinator.handleObservedScrollOffsetChange(in: sv, now: 0.20)
        XCTAssertTrue(coordinator.hasActiveSettleTask, "Deceleration must start settleTask")
    }

    func testR3_P2_2_SecondaryWritePathsFenceStaleResponsesAfterLogout() async throws {
        let tempDir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let oldBot = BotDTO(id: "bot-old", userID: "user-old", name: "OldBot", isPinned: false, lastMessageSeq: 5, lastReadSeq: 1)
        let pinnedBot = BotDTO(id: "bot-old", userID: "user-old", name: "OldBot", isPinned: true)
        let pinnedResp = try jsonEnvelope(
            OrganizeBotResponse(bot: pinnedBot, bots: [pinnedBot])
        )
        let readResp = try jsonEnvelope(
            BotDTO(id: "bot-old", userID: "user-old", name: "OldBot", lastMessageSeq: 5, lastReadSeq: 5)
        )

        let transport = MockHTTPTransport(sendHandler: { req in
            // Artificial delay so logout completes before responses return
            try? await Task.sleep(nanoseconds: 80_000_000)
            if req.url.path.contains("/organize") {
                return HTTPResponse(statusCode: 200, body: pinnedResp)
            }
            if req.url.path.contains("/read") {
                return HTTPResponse(statusCode: 200, body: readResp)
            }
            return HTTPResponse(statusCode: 200, body: #"{"ok":true,"data":{"ok":true}}"#.data(using: .utf8)!)
        })

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(initial: makeValidCredentials(userID: "user-old")),
            defaults: makeIsolatedDefaults(),
            cacheDirectory: tempDir,
            transport: transport,
            bindAppDelegateHooks: false
        )
        _ = try session.ensureAPIClient()

        let pinTask = Task { await session.togglePinBot(oldBot) }
        let readTask = Task { await session.markBotRead(oldBot) }

        // Logout immediately bumps sessionGeneration and clears bots
        try? await Task.sleep(nanoseconds: 15_000_000)
        await session.logout()

        await pinTask.value
        await readTask.value

        XCTAssertTrue(session.bots.isEmpty, "Stale organize/read responses arriving after logout must be discarded by sessionGeneration")
    }

    func testR3_P2_3_BotAvatarLiveDriverEndTouchIsNoOpWhenNotTouching() {
        let driver = BotAvatarLiveDriver()
        driver.configure(slot: .interactiveList(radius: 64), signals: BotAvatarMoodSignals(), reduceMotion: false)
        XCTAssertFalse(driver.isLiveActive)

        // Calling endTouch() without an active touch must not wake Metal or spin CADisplayLink.
        driver.endTouch()
        XCTAssertFalse(driver.isLiveActive)
    }

    // MARK: - R2 Regression Tests (P1-2, P1-4, P2-1)

    func testR2_P1_2_ListHoldZeroVelocityFingerLiftUnsticksBackToFalse() async {
        final class FakeScrollView: UIScrollView {
            var fakeDragging = false
            var fakeDecelerating = false
            override var isDragging: Bool { fakeDragging }
            override var isDecelerating: Bool { fakeDecelerating }
        }

        var heldStates: [Bool] = []
        let coordinator = HandWatchRepresentable.Coordinator { held in
            heldStates.append(held)
        }
        let sv = FakeScrollView()
        coordinator.attach(to: sv)

        // Finger drags slowly, then lifts at zero velocity while UIKit momentarily still reports `isDragging == true`
        sv.fakeDragging = true
        sv.fakeDecelerating = false
        coordinator.handlePanState(.began)
        XCTAssertEqual(heldStates.last, true)

        coordinator.handlePanState(.ended)
        XCTAssertTrue(coordinator.hasActiveSettleTask, "handlePan(.ended) with isDragging==true MUST start settle watcher")

        // Next tick: UIKit finishes clearing `isDragging` with zero deceleration
        sv.fakeDragging = false
        sv.fakeDecelerating = false
        for _ in 0..<20 where heldStates.last == true {
            try? await Task.sleep(nanoseconds: 25_000_000)
        }

        XCTAssertEqual(heldStates.last, false, "Zero-velocity finger lift must release isHeld back to false")
        XCTAssertFalse(coordinator.hasActiveSettleTask)
        coordinator.detach()
    }

    func testR2_P1_4_ChatScrollControllerBuffersMessageIDAndSeqBeforeMount() {
        let bot = BotDTO(id: "bot-scroll", userID: "u-scroll", name: "ScrollBot")
        let scrollController = ChatScrollController()
        let draftStore = QuestionDraftStore()

        // 1) Request scrollToMessage(id:) BEFORE BottomAnchoredChatList mounts (empty cold-launch view)
        scrollController.scrollToMessage(id: "msg-cold-42")
        XCTAssertEqual(scrollController.bufferedMessageID, "msg-cold-42")

        let listView = BottomAnchoredChatList(
            bot: bot,
            messages: [],
            activeStatusText: nil,
            isRunning: false,
            moodSignals: BotAvatarMoodSignals(),
            hasMoreBefore: false,
            draftStore: draftStore,
            scrollController: scrollController,
            bottomInset: 0,
            topInset: 0,
            onLoadOlder: { 0 },
            onQuoteReply: { _ in },
            onRetryFailed: { _ in },
            onDecideApproval: { _, _, _ in nil },
            onSubmitQuestion: { _, _ in nil },
            onSummaryAction: { _ in },
            onAwayFromBottomChanged: { _, _ in }
        )
        let coordinator = listView.makeCoordinator()
        var listConfig = UICollectionLayoutListConfiguration(appearance: .plain)
        listConfig.showsSeparators = false
        let cv = UICollectionView(
            frame: CGRect(x: 0, y: 0, width: 390, height: 800),
            collectionViewLayout: UICollectionViewCompositionalLayout.list(using: listConfig)
        )
        coordinator.configure(collectionView: cv)

        XCTAssertNil(scrollController.bufferedMessageID, "Buffered messageID must drain immediately on configure")
        XCTAssertEqual(
            coordinator.pendingScrollToMessageID,
            "msg-cold-42",
            "Coordinator must retain pendingScrollToMessageID until snapshot contains target message"
        )

        // 2) Also verify seq buffering before mount
        let seqController = ChatScrollController()
        seqController.scrollToMessage(seq: 77)
        XCTAssertEqual(seqController.bufferedSeq, 77)
        var drainedSeq: Int64?
        seqController.bind(
            scrollToBottom: { _ in },
            scrollToSeq: { drainedSeq = $0 },
            scrollToMessageID: { _ in }
        )
        XCTAssertNil(seqController.bufferedSeq)
        XCTAssertEqual(drainedSeq, 77)
    }

    func testR2_P2_1_PushEnvironmentDetectorSafelyHandlesMalformedReversedPlistMarkers() {
        let reversedMarkers = Data("</plist>corrupted-middle<plist>".utf8)
        XCTAssertNil(PushEnvironmentDetector.extractAPSEnvironment(from: reversedMarkers))
        XCTAssertEqual(
            PushEnvironmentDetector.detect(mobileProvisionData: reversedMarkers, isDebugBuild: true),
            .sandbox
        )
        XCTAssertEqual(
            PushEnvironmentDetector.detect(mobileProvisionData: reversedMarkers, isDebugBuild: false),
            .production
        )

        let truncated = Data("<plist><dict><key>Entitlements</key>".utf8)
        XCTAssertNil(PushEnvironmentDetector.extractAPSEnvironment(from: truncated))

        let randomBytes = Data([0x00, 0xFF, 0xFE, 0x3C, 0x2F, 0x70, 0x6C, 0x69, 0x73, 0x74, 0x3E])
        XCTAssertNil(PushEnvironmentDetector.extractAPSEnvironment(from: randomBytes))
    }
}
