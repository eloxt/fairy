import Foundation
import Testing
@testable import FairyCore

@Suite("Ledger Module Tests")
struct LedgerTests {
    private func makeMessage(
        id: String,
        seq: Int64,
        role: MessageRole = .user,
        content: String = "hello",
        clientMsgID: String? = nil,
        status: MessageStatus = .completed,
        runID: String? = nil,
        bubbleIndex: Int? = nil,
        approvals: [ToolApprovalDTO]? = nil,
        questions: [QuestionDTO]? = nil,
        systemEvent: SystemEventDTO? = nil
    ) -> MessageDTO {
        MessageDTO(
            id: id,
            botID: "bot_1",
            userID: "usr_1",
            seq: seq,
            clientMsgID: clientMsgID,
            role: role,
            content: content,
            status: status,
            runID: runID,
            bubbleIndex: bubbleIndex,
            approvals: approvals,
            questions: questions,
            systemEvent: systemEvent,
            createdAt: Date(timeIntervalSince1970: Double(seq) * 10),
            updatedAt: Date(timeIntervalSince1970: Double(seq) * 10)
        )
    }

    @Test("RowKeys preserves identical stable ID across optimistic send -> server confirmation swap")
    func rowKeysOptimisticToServerSwap() {
        var ledger = ThreadLedger(botID: "bot_1")
        let optimistic = makeMessage(id: "local_tmp_1", seq: 0, role: .user, content: "你好", clientMsgID: "cmsg_123")
        ledger.recordOptimisticUserMessage(optimistic)
        let beforeID = ledger.keyedMessages.first?.id

        let serverConfirmed = makeMessage(id: "msg_srv_99", seq: 10, role: .user, content: "你好", clientMsgID: "cmsg_123")
        let resp = SendMessageResponse(userMessage: serverConfirmed, assistantMessage: nil, runID: "run_10")
        ledger.applySendResponse(resp)

        #expect(ledger.keyedMessages.count == 1)
        #expect(ledger.keyedMessages.first?.id == beforeID)
        #expect(ledger.keyedMessages.first?.message.id == "msg_srv_99")
        #expect(ledger.keyedMessages.first?.message.seq == 10)
    }

    @Test("ThreadLedger rejects stale FetchTicket snapshots and protects active streaming run from REST overwrite")
    func staleSnapshotAndActiveRunGuard() {
        var ledger = ThreadLedger(botID: "bot_1")

        let ticket1 = ledger.issueFetchTicket()
        let ticket2 = ledger.issueFetchTicket()

        // Apply newer ticket2 first
        let m1 = makeMessage(id: "m1", seq: 1, content: "newest snapshot")
        #expect(ledger.applySnapshot([m1], ticket: ticket2, hasMoreBefore: true) == .applied)

        // Stale ticket1 arrives late and MUST be ignored
        let staleMsg = makeMessage(id: "m1", seq: 1, content: "stale overwrite")
        #expect(ledger.applySnapshot([staleMsg], ticket: ticket1, hasMoreBefore: false) == .ignoredStaleTicket)
        #expect(ledger.orderedMessages.first?.content == "newest snapshot")

        // Start active streaming run with live delta + <fairy_status>
        let liveAssistant = makeMessage(id: "m_asst", seq: 2, role: .assistant, content: "", status: .streaming, runID: "run_live")
        ledger.beginRun(runID: "run_live", initialAssistantMessage: liveAssistant)
        ledger.applyStreamDelta(runID: "run_live", messageID: "m_asst", deltaText: "<fairy_status>正在检索记忆</fairy_status>\n正在流式生成前半段")
        #expect(ledger.activeStatusText == "正在检索记忆")

        // REST snapshot with an older/empty version of m_asst arrives while run_live is active
        let ticket3 = ledger.issueFetchTicket()
        let emptyServerCopy = makeMessage(id: "m_asst", seq: 2, role: .assistant, content: "", status: .streaming, runID: "run_live")
        #expect(ledger.applySnapshot([m1, emptyServerCopy], ticket: ticket3, hasMoreBefore: false) == .applied)

        let keyed = ledger.keyedMessages.first(where: { $0.message.id == "m_asst" })
        #expect(keyed?.displayContent == "正在流式生成前半段")
        #expect(keyed?.statusText == "正在检索记忆")
        #expect(ledger.activeStatusText == "正在检索记忆")
    }

    @Test("FairyStatusParser strips closed and unclosed streaming <fairy_status> tags cleanly")
    func fairyStatusParserStreamingTags() {
        let closed = FairyStatusParser.parse("<fairy_status>正在搜索网页</fairy_status>\n这是正文")
        #expect(closed.statusText == "正在搜索网页")
        #expect(closed.displayContent == "这是正文")

        let unclosed = FairyStatusParser.parse("正文内容<fairy_status>分析中")
        #expect(unclosed.statusText == "分析中")
        #expect(unclosed.displayContent == "正文内容")

        let partialTagPrefix = FairyStatusParser.parse("正文内容<fairy_sta")
        #expect(partialTagPrefix.statusText == nil)
        #expect(partialTagPrefix.displayContent == "正文内容")
    }

    @Test("V2.11 multi-bubble, V2.16 system_event schedule_changed, before_seq prepend dedup, and terminal card monotonicity")
    func multiBubbleSystemEventPrependAndTerminalCards() {
        var ledger = ThreadLedger(botID: "bot_1")

        // V2.11 multi-bubble under one run
        let b1 = makeMessage(id: "a1", seq: 20, role: .assistant, content: "先帮你查一下天气", runID: "run_mb", bubbleIndex: 0)
        let b2 = makeMessage(id: "a2", seq: 21, role: .assistant, content: "北京今天晴 22°C", runID: "run_mb", bubbleIndex: 1)
        ledger.applyMessageBubble(SSEMessageBubblePayload(message: b1, runID: "run_mb", bubbleIndex: 0, hasMoreToolWork: true))
        ledger.applyMessageBubble(SSEMessageBubblePayload(message: b2, runID: "run_mb", bubbleIndex: 1, hasMoreToolWork: false))
        #expect(ledger.orderedMessages.map(\.id) == ["a1", "a2"])

        // V2.16 + V3.2 system_event schedule_changed (bilingual reminder wording)
        let sysMsg = makeMessage(
            id: "sys_1",
            seq: 22,
            role: .systemEvent,
            content: "",
            systemEvent: SystemEventDTO(type: .scheduleChanged, action: .created, scheduleID: "s1", title: "周报提醒")
        )
        ledger.applySyncedMessage(sysMsg)
        #expect(SystemEventFormatter.displayText(for: sysMsg, locale: "zh-CN") == "已创建提醒 🕒 周报提醒")
        #expect(SystemEventFormatter.displayText(for: sysMsg, locale: "en") == "Created reminder 🕒 周报提醒")

        let sysUpdated = makeMessage(
            id: "sys_2",
            seq: 23,
            role: .systemEvent,
            content: "",
            systemEvent: SystemEventDTO(type: .scheduleChanged, action: .updated, scheduleID: "s1", title: "周报提醒")
        )
        #expect(SystemEventFormatter.displayText(for: sysUpdated, locale: "zh-CN") == "已更新提醒 🕒 周报提醒")
        #expect(SystemEventFormatter.displayText(for: sysUpdated, locale: "en") == "Updated reminder 🕒 周报提醒")

        let sysDeleted = makeMessage(
            id: "sys_3",
            seq: 24,
            role: .systemEvent,
            content: "",
            systemEvent: SystemEventDTO(type: .scheduleChanged, action: .deleted, scheduleID: "s1", title: "周报提醒")
        )
        #expect(SystemEventFormatter.displayText(for: sysDeleted, locale: "zh-CN") == "已删除提醒 🕒 周报提醒")
        #expect(SystemEventFormatter.displayText(for: sysDeleted, locale: "en") == "Deleted reminder 🕒 周报提醒")

        // P2-6: applyMessageBubble ignores stale bubbles from non-active runs
        let staleBubble = makeMessage(id: "stale_b", seq: 25, role: .assistant, content: "stale", runID: "run_other", bubbleIndex: 0)
        ledger.applyMessageBubble(SSEMessageBubblePayload(message: staleBubble, runID: "run_other", bubbleIndex: 0))
        #expect(ledger.orderedMessages.contains(where: { $0.id == "stale_b" }) == false)

        // Prepend older page with overlapping message a1 -> deduplicated cleanly
        let old1 = makeMessage(id: "m_old", seq: 5, role: .user, content: "历史消息")
        ledger.prependOlderPage([old1, b1], hasMoreBefore: false)
        #expect(ledger.orderedMessages.map(\.id) == ["m_old", "a1", "a2", "sys_1"])
        #expect(ledger.oldestPersistedSeq == 5)

        // Terminal convergence: once approval is `.succeeded`, stale `.pending` update MUST NOT revert it
        let succeededApproval = ToolApprovalDTO(
            id: "appr_1",
            botID: "bot_1",
            messageID: "a1",
            toolName: "shell",
            humanTitle: "Run ls",
            status: .succeeded
        )
        let stalePendingApproval = ToolApprovalDTO(
            id: "appr_1",
            botID: "bot_1",
            messageID: "a1",
            toolName: "shell",
            humanTitle: "Run ls",
            status: .pending
        )
        ledger.applyApprovalUpdate(succeededApproval)
        ledger.applyApprovalUpdate(stalePendingApproval)
        #expect(ledger.orderedMessages.first(where: { $0.id == "a1" })?.approvals?.first?.status == .succeeded)

        let answeredQ = QuestionDTO(id: "q_1", botID: "bot_1", messageID: "a2", status: .answered)
        let stalePendingQ = QuestionDTO(id: "q_1", botID: "bot_1", messageID: "a2", status: .pending)
        ledger.applyQuestionUpdate(answeredQ)
        ledger.applyQuestionUpdate(stalePendingQ)
        #expect(ledger.orderedMessages.first(where: { $0.id == "a2" })?.questions?.first?.status == .answered)
    }

    @Test("ThreadCache enforces 24-bot RAM LRU, 40-bot x 60-msg disk LRU, purgeMemory(), and logout user wipe")
    func threadCacheTiersAndEviction() async throws {
        let baseDir = FileManager.default.temporaryDirectory.appendingPathComponent("fairy-cache-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: baseDir) }

        let cache = ThreadCache(baseDirectory: baseDir)

        // Save 80 messages for bot_0 -> trimmed to newest 60
        let eightyMessages = (1...80).map { makeMessage(id: "m_\($0)", seq: Int64($0), content: "msg \($0)") }
        try await cache.save(userID: "user_A", botID: "bot_0", messages: eightyMessages)
        let hot0 = cache.hotMessages(userID: "user_A", botID: "bot_0")
        #expect(hot0?.count == 60)
        #expect(hot0?.first?.seq == 21)
        #expect(hot0?.last?.seq == 80)

        // Save 45 bots -> RAM capped at 24, Disk capped at 40
        for i in 1...44 {
            try await cache.save(userID: "user_A", botID: "bot_\(i)", messages: [makeMessage(id: "m_\(i)", seq: Int64(i))])
        }
        #expect(cache.memoryBotCount == 24)
        #expect(await cache.diskBotCount(userID: "user_A") == 40)
        // Earliest bots (bot_0..bot_4) evicted from disk; latest bot_44 present
        #expect(await cache.load(userID: "user_A", botID: "bot_0") == nil)
        #expect(cache.hotMessages(userID: "user_A", botID: "bot_44")?.count == 1)

        // purgeMemory() clears RAM but preserves disk
        cache.purgeMemory()
        #expect(cache.memoryBotCount == 0)
        #expect(cache.hotMessages(userID: "user_A", botID: "bot_44") == nil)
        let rehydrated = await cache.load(userID: "user_A", botID: "bot_44")
        #expect(rehydrated?.count == 1)
        #expect(cache.memoryBotCount == 1)

        // Logout clears user directory completely without affecting user_B
        try await cache.save(userID: "user_B", botID: "bot_b", messages: [makeMessage(id: "mb", seq: 1)])
        let userADir = await cache.userDirectoryURL(for: "user_A")
        #expect(FileManager.default.fileExists(atPath: userADir.path))

        await cache.clearUser(userID: "user_A")
        #expect(!FileManager.default.fileExists(atPath: userADir.path))
        #expect(await cache.load(userID: "user_B", botID: "bot_b")?.count == 1)
    }

    @Test("SendOutbox persists atomically, auto-purges >7d entries, preserves clientMsgID on retry, and removes on sync echo")
    func sendOutboxLifecycle() async throws {
        let baseDir = FileManager.default.temporaryDirectory.appendingPathComponent("fairy-outbox-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: baseDir) }

        let t0 = Date(timeIntervalSince1970: 1_700_000_000)
        let outbox1 = SendOutbox(baseDirectory: baseDir, userID: "usr_1", nowProvider: { t0 })

        let e1 = try await outbox1.enqueue(botID: "bot_1", text: "离线消息1", clientMsgID: "cmsg_retry_1")
        let e2 = try await outbox1.enqueue(botID: "bot_1", text: "离线消息2", clientMsgID: "cmsg_echo_2")

        _ = try await outbox1.markFailed(clientMsgID: e1.clientMsgID, error: "offline")
        let retried = try #require(try await outbox1.prepareRetry(clientMsgID: e1.clientMsgID))
        #expect(retried.clientMsgID == "cmsg_retry_1")
        #expect(retried.retryCount == 1)
        #expect(retried.status == .sending)

        // Sync echo removes cmsg_echo_2
        let echoed = makeMessage(id: "srv_2", seq: 5, role: .user, content: "离线消息2", clientMsgID: e2.clientMsgID)
        let removed = try await outbox1.reconcileWithServerMessages([echoed])
        #expect(removed == ["cmsg_echo_2"])

        // New instance loaded 8 days later automatically purges remaining >7d entry
        let t8DaysLater = t0.addingTimeInterval(8 * 24 * 60 * 60)
        let outbox2 = SendOutbox(baseDirectory: baseDir, userID: "usr_1", nowProvider: { t8DaysLater })
        let remaining = try await outbox2.entries()
        #expect(remaining.isEmpty)
    }

    @Test("P1-7: Concurrent ThreadCache.load racing against clearUser never resurrects cleared user data into RAM")
    func p17ThreadCacheLoadVsClearUserNoResurrection() async throws {
        let baseDir = FileManager.default.temporaryDirectory.appendingPathComponent("fairy-cache-race-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: baseDir) }

        let gate = LedgerAsyncGate()
        let cache = ThreadCache(baseDirectory: baseDir) {
            await gate.markEnteredAndWait()
        }

        // Persist message to disk then evict RAM so next load must read from disk.
        try await cache.save(userID: "user_race", botID: "bot_1", messages: [makeMessage(id: "m1", seq: 1, content: "secret")])
        cache.purgeMemory()
        #expect(cache.memoryBotCount == 0)

        let loadTask = Task {
            await cache.load(userID: "user_race", botID: "bot_1")
        }

        // Wait until disk read has finished reading bytes, then clear user before load finishes hydrating RAM.
        await gate.waitUntilEntered()
        await cache.clearUser(userID: "user_race")
        await gate.release()

        let result = await loadTask.value
        #expect(result == nil)
        #expect(cache.hotMessages(userID: "user_race", botID: "bot_1") == nil)
        #expect(cache.memoryBotCount == 0)
        let userDir = await cache.userDirectoryURL(for: "user_race")
        #expect(!FileManager.default.fileExists(atPath: userDir.path))
    }
}

private actor LedgerAsyncGate {
    private var entered = false
    private var released = false
    private var enteredWaiters: [CheckedContinuation<Void, Never>] = []
    private var releaseWaiters: [CheckedContinuation<Void, Never>] = []

    func markEnteredAndWait() async {
        entered = true
        for w in enteredWaiters { w.resume() }
        enteredWaiters.removeAll()
        if !released {
            await withCheckedContinuation { cont in
                releaseWaiters.append(cont)
            }
        }
    }

    func waitUntilEntered() async {
        if entered { return }
        await withCheckedContinuation { cont in
            enteredWaiters.append(cont)
        }
    }

    func release() {
        released = true
        for w in releaseWaiters { w.resume() }
        releaseWaiters.removeAll()
    }
}
