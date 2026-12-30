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

    // MARK: - P0-1: Run SSE Last-Event-ID Persistence, Reconnect & Pre-Status Pacer Flush

    func testP0_1_RunStreamFlushesPacerBeforeStatusSwitchAndResumesWithLastEventID() async throws {
        let tempDir = try makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let streamAttempt = AtomicCounter()
        let transport = MockHTTPTransport(
            sendHandler: { req in
                if req.url.path.contains("/messages") {
                    let body = #"{"ok":true,"data":{"messages":[],"has_more_before":false}}"#.data(using: .utf8)!
                    return HTTPResponse(statusCode: 200, body: body)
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
                        // Emit two deltas within 33ms pacer window, then switch bubble via `status`,
                        // then emit bubble-2 delta and disconnect before `.done`.
                        let payload = """
                        id: evt-1
                        event: delta
                        data: {"event":"delta","data":{"text":"Hello "}}

                        id: evt-2
                        event: delta
                        data: {"event":"delta","data":{"text":"bubble1"}}

                        id: evt-3
                        event: status
                        data: {"event":"status","data":{"message_id":"msg-b2","text":"思考第二段"}}

                        id: evt-4
                        event: delta
                        data: {"event":"delta","data":{"text":"Second bubble"}}

                        """
                        continuation.yield(Data(payload.utf8))
                        continuation.finish()
                    } else {
                        let donePayload = """
                        id: evt-5
                        event: done
                        data: {"event":"done","data":{"message":{"id":"msg-b2","bot_id":"bot-1","user_id":"user-1","seq":2,"role":"assistant","content":"Second bubble","status":"completed","run_id":"run-1","created_at":"2026-06-15T12:00:00Z","updated_at":"2026-06-15T12:00:01Z"}}}

                        """
                        continuation.yield(Data(donePayload.utf8))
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

        let transport = MockHTTPTransport(
            streamHandler: { _ in
                let chunks = AsyncThrowingStream<Data, Error> { continuation in
                    let first = """
                    id: evt-bg-99
                    event: delta
                    data: {"event":"delta","data":{"text":"Streaming..."}}

                    """
                    continuation.yield(Data(first.utf8))
                    // Intentionally keep stream open until cancelled by background transition.
                }
                return HTTPStreamResponse(statusCode: 200, headers: [:], chunks: chunks)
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
        for _ in 0..<30 where session.runLastEventIDByKey[key] == nil {
            try? await Task.sleep(nanoseconds: 15_000_000)
        }
        XCTAssertEqual(session.runLastEventIDByKey[key], "evt-bg-99")

        session.handleBackgroundTransition()
        XCTAssertEqual(
            session.runLastEventIDByKey[key],
            "evt-bg-99",
            "Background transition must preserve Last-Event-ID for foreground resume"
        )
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

        // Deliver a Sync SSE `message.created` for `bot-bg` while it is NOT open/loaded in memory.
        let sseJSON = """
        {
          "event": "message.created",
          "change_seq": 11,
          "data": {
            "bot_id": "bot-bg",
            "message": {
              "id": "m-11",
              "bot_id": "bot-bg",
              "user_id": "user-cache",
              "seq": 11,
              "role": "assistant",
              "content": "fresh background message",
              "status": "completed",
              "created_at": "2026-06-15T12:10:00Z",
              "updated_at": "2026-06-15T12:10:00Z"
            }
          }
        }
        """
        session.handleRawSyncSSEEvent(SSEEvent(id: "sync-11", event: "message.created", data: sseJSON))

        // Wait for async merge to finish saving to disk.
        var mergedCount = 0
        for _ in 0..<30 {
            let loaded = await session.threadCache.load(userID: "user-cache", botID: "bot-bg") ?? []
            mergedCount = loaded.count
            if mergedCount == 11 { break }
            try? await Task.sleep(nanoseconds: 20_000_000)
        }
        XCTAssertEqual(mergedCount, 11, "Disk cache must merge into all 10 existing messages rather than truncating to 1")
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
        XCTAssertTrue(session.navigationPath.isEmpty)
        XCTAssertEqual(session.pendingDeepLinkRoute, deepRoute)

        await session.restoreSessionIfPossible()

        XCTAssertNil(session.pendingDeepLinkRoute)
        XCTAssertEqual(session.navigationPath, ["bot-deep"])
        await session.logout()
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
}
