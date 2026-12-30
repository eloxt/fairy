import AppKit
import FairyCore
import Foundation
import XCTest
@testable import Fairy

final class InspectorAndMemoryTests: XCTestCase {
    private final class MockTransport: HTTPTransport, @unchecked Sendable {
        private let lock = NSLock()
        private let handler: @Sendable (HTTPRequest) throws -> HTTPResponse
        private var recordedRequests: [HTTPRequest] = []

        init(handler: @escaping @Sendable (HTTPRequest) throws -> HTTPResponse) {
            self.handler = handler
        }

        var requests: [HTTPRequest] {
            lock.withLock { recordedRequests }
        }

        func send(_ request: HTTPRequest) async throws -> HTTPResponse {
            lock.withLock { recordedRequests.append(request) }
            return try handler(request)
        }

        func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
            HTTPResponse(statusCode: 200, body: Data())
        }

        func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
            HTTPStreamResponse(statusCode: 200, headers: [:], chunks: AsyncThrowingStream { $0.finish() })
        }
    }

    @MainActor
    private func makeAuthenticatedSession(
        role: UserRole = .user,
        handler: @escaping @Sendable (HTTPRequest) throws -> HTTPResponse
    ) async throws -> (AppSessionController, MockTransport, String) {
        let suite = "com.eloxt.fairy.tests.inspector.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        let now = Date()
        let user = UserDTO(
            id: "u-insp-1",
            email: "insp@fairy.test",
            nickname: "Inspector Tester",
            role: role,
            status: .active,
            tokenVersion: 1,
            createdAt: now,
            updatedAt: now
        )
        let loginData = try FairyJSON.encoder.encode(
            APIResponse(
                data: AuthResponse(
                    accessToken: "acc-insp",
                    accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-insp",
                    refreshExpiresAt: now.addingTimeInterval(86400),
                    user: user
                ),
                error: nil
            )
        )
        let transport = MockTransport { req in
            if req.url.path == "/v1/auth/login" {
                return HTTPResponse(statusCode: 200, body: loginData)
            }
            return try handler(req)
        }
        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self)),
            transport: transport,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        try await session.login(email: "insp@fairy.test", password: "password123")
        return (session, transport, suite)
    }

    // MARK: - 1. Memory 350/1,000 Guard & HTTP 409 Optimistic Lock Conflict Recovery

    @MainActor
    func testMemoryViewModelGuardAndHTTP409ConflictRecoveryFlows() async throws {
        func decodeMemory(_ json: String) throws -> MemoryDTO {
            try FairyJSON.decoder.decode(MemoryDTO.self, from: Data(json.utf8))
        }

        let initialMem = try decodeMemory("""
        {
          "id": "mem-1", "user_id": "u-insp-1", "bot_id": "bot-1", "scope": "bot",
          "content": "Prefers concise Swift answers.", "tier": "hot", "is_pinned": false,
          "status": "active", "source": "user_manual", "content_hash": "h1", "token_estimate": 8,
          "version": 2,
          "created_at": "2026-12-30T10:00:00Z", "updated_at": "2026-12-30T10:00:00Z"
        }
        """)
        let serverLatest = try decodeMemory("""
        {
          "id": "mem-1", "user_id": "u-insp-1", "bot_id": "bot-1", "scope": "bot",
          "content": "Prefers concise Swift 6 answers on macOS.", "tier": "hot", "is_pinned": true,
          "status": "active", "source": "user_manual", "content_hash": "h2", "token_estimate": 10,
          "version": 5,
          "created_at": "2026-12-30T10:00:00Z", "updated_at": "2026-12-30T10:00:30Z"
        }
        """)
        let updatedMem = try decodeMemory("""
        {
          "id": "mem-1", "user_id": "u-insp-1", "bot_id": "bot-1", "scope": "bot",
          "content": "User edited draft content.", "tier": "hot", "is_pinned": false,
          "status": "active", "source": "user_manual", "content_hash": "h3", "token_estimate": 8,
          "version": 6,
          "created_at": "2026-12-30T10:00:00Z", "updated_at": "2026-12-30T10:01:00Z"
        }
        """)
        let coldMem = try decodeMemory("""
        {
          "id": "mem-cold", "user_id": "u-insp-1", "bot_id": "bot-1", "scope": "bot",
          "content": "Archived note", "tier": "cold", "is_pinned": false,
          "status": "active", "source": "user_manual", "content_hash": "h4", "token_estimate": 4,
          "version": 1,
          "created_at": "2026-12-30T10:00:00Z", "updated_at": "2026-12-30T10:00:00Z"
        }
        """)
        let restoredColdMem = try decodeMemory("""
        {
          "id": "mem-cold", "user_id": "u-insp-1", "bot_id": "bot-1", "scope": "bot",
          "content": "Archived note", "tier": "hot", "is_pinned": false,
          "status": "active", "source": "user_manual", "content_hash": "h4", "token_estimate": 4,
          "version": 2,
          "created_at": "2026-12-30T10:00:00Z", "updated_at": "2026-12-30T10:00:10Z"
        }
        """)

        let conflictPayload = try FairyJSON.encoder.encode(
            APIResponse<MemoryDTO>(
                data: nil,
                error: APIErrorDTO(
                    code: .conflict,
                    message: "Version conflict",
                    details: .object([
                        "expected_version": .int(5),
                        "latest": try JSONValue(encoding: serverLatest)
                    ])
                )
            )
        )
        let updatedPayload = try FairyJSON.encoder.encode(APIResponse(data: updatedMem, error: nil))
        let restoredPayload = try FairyJSON.encoder.encode(APIResponse(data: restoredColdMem, error: nil))
        let deletedPayload = Data("""
        {
          "data": {
            "deleted": true,
            "revision": {
              "id": "rev-del-1", "user_id": "u-insp-1", "bot_id": "bot-1",
              "memory_id": "mem-1", "action": "delete", "actor": "user",
              "created_at": "2026-12-30T10:02:00Z"
            }
          }
        }
        """.utf8)

        let (session, transport, suite) = try await makeAuthenticatedSession { req in
            if req.url.path == "/v1/memories/mem-1", req.method == "PATCH" {
                let body = try FairyJSON.decoder.decode(UpdateMemoryRequest.self, from: req.body ?? Data())
                if body.version == 2 {
                    return HTTPResponse(statusCode: 409, body: conflictPayload)
                }
                if body.version == 5 {
                    return HTTPResponse(statusCode: 200, body: updatedPayload)
                }
            }
            if req.url.path == "/v1/memories/mem-cold", req.method == "PATCH" {
                return HTTPResponse(statusCode: 200, body: restoredPayload)
            }
            if req.url.path == "/v1/memories/mem-1", req.method == "DELETE" {
                return HTTPResponse(statusCode: 200, body: deletedPayload)
            }
            return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"memories":[]}}"#.utf8))
        }
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        let vm = MemoryListViewModel(session: session, scope: .bot, botID: "bot-1")
        vm.seedForTest([initialMem, coldMem])
        vm.beginEditing(initialMem)

        // >1,000 scalar guard blocks save without hitting network.
        vm.draftContent = String(repeating: "x", count: 1001)
        XCTAssertTrue(vm.characterGuard.isSaveBlocked)
        XCTAssertFalse(vm.canSaveEdit)
        let blockedResult = await vm.saveEdit()
        XCTAssertFalse(blockedResult)
        XCTAssertFalse(transport.requests.contains(where: { $0.url.path == "/v1/memories/mem-1" }))

        // Valid edit triggers HTTP 409 conflict -> activeConflict populated with latest version 5.
        vm.draftContent = "User edited draft content."
        let conflictResult = await vm.saveEdit()
        XCTAssertFalse(conflictResult)
        XCTAssertEqual(vm.activeConflict?.expectedVersion, 5)
        XCTAssertEqual(vm.activeConflict?.latest?.version, 5)

        // Option A: Rebase keeps draft content and updates editingVersion to 5.
        await vm.rebaseDraftOnConflictLatest()
        XCTAssertNil(vm.activeConflict)
        XCTAssertEqual(vm.editingVersion, 5)
        XCTAssertEqual(vm.draftContent, "User edited draft content.")

        // Trigger conflict again with version 2 to verify overwriteConflictWithDraft uses latest version 5.
        vm.editingVersion = 2
        _ = await vm.saveEdit()
        XCTAssertNotNil(vm.activeConflict)
        let overwriteOK = await vm.overwriteConflictWithDraft()
        XCTAssertTrue(overwriteOK)
        XCTAssertNil(vm.editingMemory)
        XCTAssertEqual(vm.filteredHotMemories.first(where: { $0.id == "mem-1" })?.version, 6)

        // Cold memory restore moves mem-cold into hot tier.
        XCTAssertEqual(vm.filteredColdMemories.count, 1)
        await vm.restoreColdMemory(coldMem)
        XCTAssertEqual(vm.filteredColdMemories.count, 0)
        XCTAssertTrue(vm.filteredHotMemories.contains(where: { $0.id == "mem-cold" }))

        // Forget memory removes mem-1 cleanly.
        if let latest = vm.memories.first(where: { $0.id == "mem-1" }) {
            await vm.forgetMemory(latest)
        }
        XCTAssertFalse(vm.memories.contains(where: { $0.id == "mem-1" }))
    }

    // MARK: - 1b. R2 P2-1: HTTP 409 Without `latest` Re-fetches Real Server Version

    @MainActor
    func testMemoryConflictWithoutLatestRefetchesAuthoritativeServerVersion() async throws {
        func decodeMemory(_ json: String) throws -> MemoryDTO {
            try FairyJSON.decoder.decode(MemoryDTO.self, from: Data(json.utf8))
        }

        let initialMem = try decodeMemory("""
        {
          "id": "mem-1", "user_id": "u-insp-1", "bot_id": "bot-1", "scope": "bot",
          "content": "Initial draft", "tier": "hot", "is_pinned": false,
          "status": "active", "source": "user_manual", "content_hash": "h1", "token_estimate": 4,
          "version": 2,
          "created_at": "2026-12-30T10:00:00Z", "updated_at": "2026-12-30T10:00:00Z"
        }
        """)
        let savedAfterOverwrite = try decodeMemory("""
        {
          "id": "mem-1", "user_id": "u-insp-1", "bot_id": "bot-1", "scope": "bot",
          "content": "My new content", "tier": "hot", "is_pinned": false,
          "status": "active", "source": "user_manual", "content_hash": "h10", "token_estimate": 6,
          "version": 10,
          "created_at": "2026-12-30T10:00:00Z", "updated_at": "2026-12-30T10:06:00Z"
        }
        """)

        // Conflict payload with expected_version == client's stale 2 and NO latest object.
        let conflictNoLatest = try FairyJSON.encoder.encode(
            APIResponse<MemoryDTO>(
                data: nil,
                error: APIErrorDTO(
                    code: .conflict,
                    message: "Version conflict",
                    details: .object(["expected_version": .int(2)])
                )
            )
        )
        let listBody = Data("""
        {
          "data": {
            "scope": "bot",
            "bot_id": "bot-1",
            "memories": [
              {
                "id": "mem-1", "user_id": "u-insp-1", "bot_id": "bot-1", "scope": "bot",
                "content": "Server updated elsewhere", "tier": "hot", "is_pinned": true,
                "status": "active", "source": "user_manual", "content_hash": "h9", "token_estimate": 6,
                "version": 9,
                "created_at": "2026-12-30T10:00:00Z", "updated_at": "2026-12-30T10:05:00Z"
              }
            ],
            "budget": {
              "used_tokens": 6, "max_tokens": 4000, "soft_max_tokens": 3200,
              "used_count": 1, "max_count": 100, "soft_max_count": 80,
              "usage_ratio": 0.01, "warning": false, "in_soft_buffer": false, "auto_extract_paused": false
            }
          }
        }
        """.utf8)
        let savedBody = try FairyJSON.encoder.encode(APIResponse(data: savedAfterOverwrite, error: nil))

        let (session, transport, suite) = try await makeAuthenticatedSession { req in
            if req.url.path == "/v1/memories", req.method == "GET" {
                return HTTPResponse(statusCode: 200, body: listBody)
            }
            if req.url.path == "/v1/memories/mem-1", req.method == "PATCH" {
                let body = try FairyJSON.decoder.decode(UpdateMemoryRequest.self, from: req.body ?? Data())
                if body.version == 2 {
                    return HTTPResponse(statusCode: 409, body: conflictNoLatest)
                }
                if body.version == 9 {
                    return HTTPResponse(statusCode: 200, body: savedBody)
                }
            }
            return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        let vm = MemoryListViewModel(session: session, scope: .bot, botID: "bot-1")
        vm.seedForTest([initialMem])
        vm.beginEditing(initialMem)
        vm.draftContent = "My new content"

        // First save hits 409 without latest.
        let firstSave = await vm.saveEdit()
        XCTAssertFalse(firstSave)
        XCTAssertNotNil(vm.activeConflict)
        XCTAssertNil(vm.activeConflict?.latest)

        // Rebase re-fetches /v1/memories and adopts authoritative version 9 (never stale expectedVersion 2).
        await vm.rebaseDraftOnConflictLatest()
        XCTAssertNil(vm.activeConflict)
        XCTAssertEqual(vm.editingVersion, 9)
        XCTAssertEqual(vm.draftContent, "My new content")
        XCTAssertTrue(transport.requests.contains(where: { $0.url.path == "/v1/memories" && $0.method == "GET" }))

        // Trigger 409 without latest again and verify overwriteConflictWithDraft re-fetches version 9 and succeeds!
        vm.editingVersion = 2
        let secondSave = await vm.saveEdit()
        XCTAssertFalse(secondSave)
        XCTAssertNil(vm.activeConflict?.latest)

        let overwriteOK = await vm.overwriteConflictWithDraft()
        XCTAssertTrue(overwriteOK)
        XCTAssertEqual(vm.memories.first(where: { $0.id == "mem-1" })?.version, 10)
    }

    // MARK: - 2. Reminders Formatting, Active Toggle, Instruction-Only Update & Delete

    @MainActor
    func testReminderInspectorFormatterToggleInstructionAndDelete() async throws {
        func decodeSchedule(_ json: String) throws -> ScheduleDTO {
            try FairyJSON.decoder.decode(ScheduleDTO.self, from: Data(json.utf8))
        }

        let activeSchedule = try decodeSchedule("""
        {
          "id": "sched-1", "user_id": "u-insp-1", "bot_id": "bot-1",
          "title": "Morning Inbox", "instruction": "Summarize morning inbox", "kind": "daily",
          "timezone": "Asia/Shanghai", "time_of_day": "09:00",
          "status": "active", "next_run_at": "2026-12-31T01:00:00Z",
          "consecutive_failures": 0, "created_by": "u-insp-1",
          "created_at": "2026-12-30T10:00:00Z", "updated_at": "2026-12-30T10:00:00Z"
        }
        """)
        let pausedSchedule = try decodeSchedule("""
        {
          "id": "sched-1", "user_id": "u-insp-1", "bot_id": "bot-1",
          "title": "Morning Inbox", "instruction": "Summarize morning inbox", "kind": "daily",
          "timezone": "Asia/Shanghai", "time_of_day": "09:00",
          "status": "paused", "consecutive_failures": 0, "created_by": "u-insp-1",
          "created_at": "2026-12-30T10:00:00Z", "updated_at": "2026-12-30T10:00:00Z"
        }
        """)
        let editedSchedule = try decodeSchedule("""
        {
          "id": "sched-1", "user_id": "u-insp-1", "bot_id": "bot-1",
          "title": "Morning Inbox", "instruction": "Summarize morning inbox and calendar", "kind": "daily",
          "timezone": "Asia/Shanghai", "time_of_day": "09:00",
          "status": "paused", "consecutive_failures": 0, "created_by": "u-insp-1",
          "created_at": "2026-12-30T10:00:00Z", "updated_at": "2026-12-30T10:00:00Z"
        }
        """)

        let listBody = try FairyJSON.encoder.encode(
            APIResponse(data: ListSchedulesResponse(active: [activeSchedule], paused: [], completed: []), error: nil)
        )
        let pausedBody = try FairyJSON.encoder.encode(APIResponse(data: pausedSchedule, error: nil))
        let editedBody = try FairyJSON.encoder.encode(APIResponse(data: editedSchedule, error: nil))
        let deleteBody = Data(#"{"data":{"deleted":true}}"#.utf8)

        let (session, _, suite) = try await makeAuthenticatedSession { req in
            if req.url.path == "/v1/schedules", req.method == "GET" {
                return HTTPResponse(statusCode: 200, body: listBody)
            }
            if req.url.path == "/v1/schedules/sched-1", req.method == "PATCH" {
                let patch = try FairyJSON.decoder.decode(UpdateScheduleRequest.self, from: req.body ?? Data())
                if patch.status == .paused {
                    return HTTPResponse(statusCode: 200, body: pausedBody)
                }
                if patch.instruction != nil {
                    return HTTPResponse(statusCode: 200, body: editedBody)
                }
            }
            if req.url.path == "/v1/schedules/sched-1", req.method == "DELETE" {
                return HTTPResponse(statusCode: 200, body: deleteBody)
            }
            return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        let l10n = session.languageCoordinator
        l10n.setPreference(.en)
        XCTAssertEqual(ScheduleSummaryFormatter.cadenceDescription(for: activeSchedule, l10n: l10n), "Daily at 09:00")
        XCTAssertEqual(ScheduleSummaryFormatter.nextRunDescription(for: pausedSchedule, l10n: l10n), "Paused")

        let vm = ReminderInspectorViewModel(session: session, botID: "bot-1")
        await vm.loadSchedules()
        XCTAssertEqual(vm.schedules.count, 1)

        await vm.setScheduleActive(activeSchedule, isActive: false)
        XCTAssertEqual(vm.schedules.first?.status, ScheduleStatus.paused)

        let updatedOK = await vm.updateInstruction(for: pausedSchedule, instruction: "Summarize morning inbox and calendar")
        XCTAssertTrue(updatedOK)
        XCTAssertEqual(vm.schedules.first?.instruction, "Summarize morning inbox and calendar")

        let deletedOK = await vm.deleteSchedule(editedSchedule)
        XCTAssertTrue(deletedOK)
        XCTAssertTrue(vm.schedules.isEmpty)
    }

    // MARK: - 3. Default Bot Protection & M1-W2 R3 Hardening (Strict Total Order + Pulse Task Cancel)

    @MainActor
    func testDefaultBotDeleteProtectionAndR3Hardening() async throws {
        let (session, _, suite) = try await makeAuthenticatedSession { _ in
            HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        let now = Date()
        let defaultBot = BotDTO(
            id: "bot-default",
            userID: "u-insp-1",
            name: "Fairy",
            avatarIcon: "clover",
            avatarColor: "graphite",
            isDefault: true,
            createdAt: now,
            updatedAt: now
        )
        let workspace = WorkspaceStore(session: session)
        workspace.seedForPreviewOrTest(bots: [defaultBot], selectedBotID: defaultBot.id)

        do {
            try await workspace.deleteBot(id: defaultBot.id)
            XCTFail("Deleting default Fairy assistant must throw .defaultBotProtected")
        } catch let FairyAPIError.httpError(statusCode, dto) {
            XCTAssertEqual(statusCode, 403)
            XCTAssertEqual(dto?.code, .defaultBotProtected)
        }

        // R3-1: ActiveQuestionHotkeyRegistry strict total order:
        // (messageSeq == 0 ? Int64.max : messageSeq, timestamp, registrationOrder)
        let registry = ActiveQuestionHotkeyRegistry()
        let win = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 320, height: 240),
            styleMask: [.titled],
            backing: .buffered,
            defer: false
        )
        let t1 = UUID()
        let t2 = UUID()
        let t3 = UUID()
        let t4 = UUID()
        let baseDate = Date(timeIntervalSince1970: 1_700_000_000)

        registry.register(token: t1, window: win, messageSeq: 5, timestamp: baseDate)
        registry.register(token: t2, window: win, messageSeq: 5, timestamp: baseDate) // Same seq & timestamp -> higher registrationOrder wins!
        XCTAssertFalse(registry.isActiveOwner(token: t1, in: win))
        XCTAssertTrue(registry.isActiveOwner(token: t2, in: win))

        registry.register(token: t3, window: win, messageSeq: 8, timestamp: baseDate.addingTimeInterval(-100))
        XCTAssertTrue(registry.isActiveOwner(token: t3, in: win), "Higher messageSeq must beat earlier seq")

        // Streaming message (seq == 0 -> Int64.max) beats committed seq 8.
        registry.register(token: t4, window: win, messageSeq: 0, timestamp: baseDate.addingTimeInterval(-500))
        XCTAssertTrue(registry.isActiveOwner(token: t4, in: win), "Active streaming seq==0 maps to Int64.max")
        XCTAssertFalse(registry.isActiveOwner(token: t3, in: win))

        // R3-2: MessageRowView.pulseHighlight cancels pending task on setHighlighted(false).
        let row = MessageRowView(rowKey: "m-pulse", session: session, callbacks: MessageRowCallbacks())
        row.pulseHighlight(durationNanoseconds: 2_000_000_000)
        XCTAssertTrue(row.isHighlighted)
        row.setHighlighted(false)
        XCTAssertFalse(row.isHighlighted)
        // Re-triggering pulse replaces prior task cleanly without leaving stale highlight off prematurely.
        row.pulseHighlight(durationNanoseconds: 50_000_000)
        XCTAssertTrue(row.isHighlighted)
        try await Task.sleep(nanoseconds: 150_000_000)
        XCTAssertFalse(row.isHighlighted)
    }
}

private extension JSONValue {
    init<T: Encodable>(encoding value: T) throws {
        let data = try FairyJSON.encoder.encode(value)
        self = try FairyJSON.decoder.decode(JSONValue.self, from: data)
    }
}
