import AppKit
import FairyCore
import Foundation
import XCTest
@testable import Fairy

final class V45SkillsPhase2Tests: XCTestCase {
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
        language: FairyLanguagePreference = .en,
        handler: @escaping @Sendable (HTTPRequest) throws -> HTTPResponse
    ) async throws -> (AppSessionController, MockTransport, String) {
        let suite = "com.eloxt.fairy.tests.v45skills.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        let l10n = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        l10n.setPreference(language)

        let now = Date()
        let user = UserDTO(
            id: "u-skills-1",
            email: "skills@fairy.test",
            nickname: "Skills Tester",
            role: .user,
            status: .active,
            tokenVersion: 1,
            createdAt: now,
            updatedAt: now
        )
        let loginData = try FairyJSON.encoder.encode(
            APIResponse(
                data: AuthResponse(
                    accessToken: "acc-skills",
                    accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-skills",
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
            languageCoordinator: l10n,
            transport: transport,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        try await session.login(email: "skills@fairy.test", password: "password123")
        return (session, transport, suite)
    }

    // MARK: - 1. Bot-Only Skills Filtering, Optimistic Toggle, Rollback & 409 Refresh

    @MainActor
    func testBotSettingsViewModelSkillsFilterToggleRollbackAnd409Refresh() async throws {
        let now = Date()
        let botSkillV1 = SkillSummaryDTO(
            id: "sk-bot-1",
            scope: .bot,
            botID: "bot-1",
            slug: "meeting-notes",
            name: "Meeting Notes",
            description: "Organize raw notes into clear action items.",
            fileCount: 2,
            assetCount: 1,
            isEnabled: true,
            sortOrder: 0,
            version: 1,
            createdBy: .ui,
            createdAt: now,
            updatedAt: now
        )
        let botSkillV2 = SkillSummaryDTO(
            id: "sk-bot-1",
            scope: .bot,
            botID: "bot-1",
            slug: "meeting-notes",
            name: "Meeting Notes",
            description: "Organize raw notes into clear action items.",
            fileCount: 2,
            assetCount: 1,
            isEnabled: false,
            sortOrder: 0,
            version: 2,
            createdBy: .ui,
            createdAt: now,
            updatedAt: now
        )
        // Even if a buggy response ever returned a global skill, client must strictly filter it out.
        let globalSkill = SkillSummaryDTO(
            id: "sk-global-1",
            scope: .global,
            botID: nil,
            slug: "global-helper",
            name: "Global Helper",
            description: "Platform-wide global skill.",
            isEnabled: true,
            version: 1,
            createdBy: .admin,
            createdAt: now,
            updatedAt: now
        )

        final class MockState: @unchecked Sendable {
            private let lock = NSLock()
            private var listVersion = 1
            private var patchShould409 = true

            func currentVersion() -> Int {
                lock.withLock { listVersion }
            }

            func consumePatchConflict() -> Bool {
                lock.withLock {
                    let prev = patchShould409
                    patchShould409 = false
                    listVersion = 2
                    return prev
                }
            }
        }
        let state = MockState()

        let (session, transport, suite) = try await makeAuthenticatedSession { req in
            if req.url.path == "/v1/bots/bot-1/skills", req.method == "GET" {
                let currentSkill = state.currentVersion() == 1 ? botSkillV1 : botSkillV2
                let payload = try FairyJSON.encoder.encode(
                    APIResponse(data: SkillListResponse(skills: [currentSkill, globalSkill]), error: nil)
                )
                return HTTPResponse(statusCode: 200, body: payload)
            }
            if req.url.path == "/v1/bots/bot-1/connectors" {
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"bot_id":"bot-1","connectors":[]}}"#.utf8))
            }
            if req.url.path == "/v1/bots/bot-1/mcp-servers" {
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"bot_id":"bot-1","personal_policy":{"allow_personal_mcp":true,"max_per_user":10},"servers":[],"total_personal_count":0}}"#.utf8))
            }
            if req.url.path == "/v1/bots/bot-1/skills/sk-bot-1", req.method == "PATCH" {
                if state.consumePatchConflict() {
                    let errJSON = #"{"error":{"code":"ERR_CONFLICT","message":"version mismatch","details":{"current_version":2}}}"#
                    return HTTPResponse(statusCode: 409, body: Data(errJSON.utf8))
                }
                let updated = SkillDetailDTO(
                    id: "sk-bot-1",
                    scope: .bot,
                    botID: "bot-1",
                    slug: "meeting-notes",
                    name: "Meeting Notes",
                    description: "Organize raw notes into clear action items.",
                    fileCount: 2,
                    assetCount: 1,
                    isEnabled: true,
                    sortOrder: 0,
                    version: 3,
                    createdBy: .ui,
                    createdAt: now,
                    updatedAt: now,
                    content: "# Steps\nList owners."
                )
                let body = try FairyJSON.encoder.encode(APIResponse(data: updated, error: nil))
                return HTTPResponse(statusCode: 200, body: body)
            }
            return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        let vm = BotSettingsInspectorViewModel(session: session, botID: "bot-1")
        await vm.loadAll()

        // Strictly bot-scoped only (global skill filtered out).
        XCTAssertEqual(vm.skills.count, 1)
        XCTAssertEqual(vm.skills.first?.id, "sk-bot-1")

        // First toggle triggers 409 -> rolls back & auto-reloads latest version 2 from server.
        await vm.setSkillEnabled(botSkillV1, enabled: false)
        XCTAssertNotNil(vm.skillErrorMessage)
        XCTAssertEqual(vm.skills.first?.version, 2)
        XCTAssertEqual(vm.skills.first?.isEnabled, false)

        // Verify PATCH carried `expected_version: 1`.
        let firstPatch = try XCTUnwrap(transport.requests.first { $0.method == "PATCH" })
        let patchDict = try XCTUnwrap(try JSONSerialization.jsonObject(with: firstPatch.body ?? Data()) as? [String: Any])
        XCTAssertEqual(patchDict["expected_version"] as? Int, 1)
        XCTAssertEqual(patchDict["is_enabled"] as? Bool, false)

        // Second toggle with refreshed version 2 succeeds -> version 3 enabled.
        await vm.setSkillEnabled(try XCTUnwrap(vm.skills.first), enabled: true)
        XCTAssertNil(vm.skillErrorMessage)
        XCTAssertEqual(vm.skills.first?.version, 3)
        XCTAssertEqual(vm.skills.first?.isEnabled, true)
    }

    // MARK: - 2. Folder ZIP Import, 409 Slug Conflict Overwrite, Export & Delete

    @MainActor
    func testFolderImport409OverwriteExportAndDelete() async throws {
        let now = Date()
        let importedDetail = SkillDetailDTO(
            id: "sk-imp-1",
            scope: .bot,
            botID: "bot-1",
            slug: "demo-skill",
            name: "Demo Skill",
            description: "Imported folder skill with local scripts hint.",
            fileCount: 1,
            assetCount: 0,
            isEnabled: true,
            sortOrder: 0,
            version: 1,
            adaptationHints: ["contains_local_scripts"],
            createdBy: .import,
            createdAt: now,
            updatedAt: now,
            content: "# Demo\nRun helper script."
        )
        let importedBody = try FairyJSON.encoder.encode(APIResponse(data: importedDetail, error: nil))
        let conflictBody = Data(#"{"error":{"code":"skill_slug_conflict","message":"exists","details":{"slug":"demo-skill","existing_id":"sk-old","existing_name":"Demo Skill"}}}"#.utf8)
        let fakeZip = Data([0x50, 0x4B, 0x03, 0x04, 0x14, 0x00])

        let (session, transport, suite) = try await makeAuthenticatedSession { req in
            if req.url.path == "/v1/bots/bot-1/skills/import", req.method == "POST" {
                if req.url.query?.contains("overwrite=true") == true {
                    return HTTPResponse(statusCode: 200, body: importedBody)
                }
                return HTTPResponse(statusCode: 409, body: conflictBody)
            }
            if req.url.path == "/v1/bots/bot-1/skills/sk-imp-1/export", req.method == "GET" {
                return HTTPResponse(
                    statusCode: 200,
                    headers: [
                        "Content-Type": "application/zip",
                        "Content-Disposition": #"attachment; filename="demo-skill.zip""#,
                    ],
                    body: fakeZip
                )
            }
            if req.url.path == "/v1/bots/bot-1/skills/sk-imp-1", req.method == "DELETE" {
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"deleted":true}}"#.utf8))
            }
            return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        let tempDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("demo-skill-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: tempDir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tempDir) }
        try Data("# Demo Skill\nSteps here.".utf8).write(to: tempDir.appendingPathComponent("SKILL.md"))
        try Data("junk".utf8).write(to: tempDir.appendingPathComponent(".DS_Store"))

        let vm = BotSettingsInspectorViewModel(session: session, botID: "bot-1")
        let firstOutcome = await vm.importSkill(from: tempDir)
        guard case .slugConflict(let upload, let details) = firstOutcome else {
            XCTFail("Expected slugConflict, got \(firstOutcome)")
            return
        }
        XCTAssertEqual(details.slug, "demo-skill")
        XCTAssertEqual(details.existingName, "Demo Skill")
        XCTAssertEqual(upload.entryCount, 1) // .DS_Store stripped

        let overwriteOutcome = await vm.confirmOverwriteImport(upload: upload)
        guard case .imported(let detail) = overwriteOutcome else {
            XCTFail("Expected imported after overwrite, got \(overwriteOutcome)")
            return
        }
        XCTAssertEqual(detail.id, "sk-imp-1")
        XCTAssertEqual(vm.skills.count, 1)
        XCTAssertEqual(vm.skillAdaptationHints, [.containsLocalScripts])
        XCTAssertTrue(transport.requests.contains { $0.url.query?.contains("overwrite=true") == true })

        let exportRes = await vm.exportSkillZip(detail.summary)
        if case .success(let payload) = exportRes {
            XCTAssertEqual(payload.filename, "demo-skill.zip")
            XCTAssertEqual(payload.data, fakeZip)
        } else {
            XCTFail("Expected export success")
        }

        await vm.deleteSkill(detail.summary)
        XCTAssertTrue(vm.skills.isEmpty)
    }

    // MARK: - 3. Silent SSE `bot_skills_updated` Never Bumps Unread or Reorders Sidebar

    @MainActor
    func testSilentSSEBotSkillsUpdatedDoesNotBumpUnreadOrReorderBots() async throws {
        let (session, _, suite) = try await makeAuthenticatedSession { _ in
            HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }

        let now = Date()
        let botA = BotDTO(id: "bot-a", userID: "u-skills-1", name: "Alpha", isDefault: true, unreadCount: 0, createdAt: now, updatedAt: now)
        let botB = BotDTO(id: "bot-b", userID: "u-skills-1", name: "Beta", isDefault: false, unreadCount: 0, createdAt: now.addingTimeInterval(-60), updatedAt: now.addingTimeInterval(-60))

        let workspace = WorkspaceStore(session: session)
        workspace.seedForPreviewOrTest(bots: [botA, botB], selectedBotID: botA.id)

        final class NotificationCapture: @unchecked Sendable {
            private let lock = NSLock()
            private var value: String?
            var botID: String? {
                get { lock.withLock { value } }
                set { lock.withLock { value = newValue } }
            }
        }
        let capture = NotificationCapture()
        let token = NotificationCenter.default.addObserver(
            forName: .fairyBotSkillsDidUpdate,
            object: nil,
            queue: .main
        ) { note in
            capture.botID = note.userInfo?["bot_id"] as? String
        }
        defer { NotificationCenter.default.removeObserver(token) }

        let envelope = SyncEventEnvelope(
            event: .botSkillsUpdated,
            userID: "u-skills-1",
            changeSeq: 42,
            timestamp: now,
            data: .object([
                "bot_id": .string("bot-b"),
                "skill_id": .string("sk-new"),
                "op": .string("upsert"),
            ])
        )
        await workspace.applySyncEnvelope(envelope)

        XCTAssertEqual(capture.botID, "bot-b")
        XCTAssertEqual(workspace.bots.map(\.id), ["bot-a", "bot-b"], "SSE bot_skills_updated must never reorder bots")
        XCTAssertEqual(workspace.bots.map(\.unreadCount), [0, 0], "SSE bot_skills_updated must never trigger unread dots")
    }

    // MARK: - 4. SkillEditorDraft Validation, Alerts & Static HIG Compliance

    @MainActor
    func testSkillEditorDraftAlertsSubtitleAndZeroRunModal() throws {
        var draft = SkillEditorDraft(name: "Weekly Notes", description: "Too short", content: "# Body")
        XCTAssertFalse(draft.canSubmit, "Description < 10 chars must block submit")

        draft.description = "Summarize weekly engineering progress cleanly."
        XCTAssertTrue(draft.canSubmit)

        let createReq = draft.toCreateRequest()
        XCTAssertNil(createReq.slug, "User client must never expose or submit slug on create")
        let createJSON = try JSONSerialization.jsonObject(with: try FairyJSON.encoder.encode(createReq)) as? [String: Any]
        XCTAssertEqual(Set(try XCTUnwrap(createJSON).keys), ["name", "description", "content", "is_enabled"])

        draft.expectedVersion = 4
        draft.excludedFilePaths = ["references/old.md"]
        draft.deletedAssetPaths = ["assets/old.png"]
        let updateReq = draft.toUpdateRequest()
        let updateJSON = try JSONSerialization.jsonObject(with: try FairyJSON.encoder.encode(updateReq)) as? [String: Any]
        XCTAssertEqual(
            Set(try XCTUnwrap(updateJSON).keys),
            ["expected_version", "name", "description", "content", "exclude_file_paths", "delete_asset_paths"]
        )

        // Verify NSAlert factories lock Cancel to "\r" and mark destructive action properly.
        let suite = "com.eloxt.fairy.tests.v45alerts.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }
        let l10n = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        l10n.setPreference(.zhCN)

        let deleteAlert = SkillAlertFactory.makeDeleteAlert(skillName: "Meeting Notes", l10n: l10n)
        XCTAssertEqual(deleteAlert.buttons.first?.keyEquivalent, "\r")
        XCTAssertEqual(deleteAlert.buttons.last?.keyEquivalent, "")
        XCTAssertTrue(deleteAlert.buttons.last?.hasDestructiveAction == true)

        let overwriteAlert = SkillAlertFactory.makeOverwriteConflictAlert(existingName: "Meeting Notes", l10n: l10n)
        XCTAssertEqual(overwriteAlert.buttons.first?.keyEquivalent, "\r")
        XCTAssertTrue(overwriteAlert.buttons.last?.hasDestructiveAction == true)

        // Verify bilingual subtitle formatting (zero badges).
        let now = Date()
        let withFiles = SkillSummaryDTO(
            id: "s1", scope: .bot, botID: "b1", slug: "s1",
            name: "Notes", description: "Format notes.", fileCount: 1, assetCount: 1,
            createdAt: now, updatedAt: now
        )
        XCTAssertEqual(BotSettingsInspectorView.skillSubtitle(for: withFiles, l10n: l10n), "Format notes. · 2 个附属文件")
        l10n.setPreference(.en)
        XCTAssertEqual(BotSettingsInspectorView.skillSubtitle(for: withFiles, l10n: l10n), "Format notes. · 2 files")

        // Static guard: zero app-modal .runModal() in new/modified Inspector files.
        let inspectorDir = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("FairyMac/Inspector")
        for filename in ["BotSettingsInspectorView.swift", "SkillEditorSheet.swift"] {
            let source = try String(contentsOf: inspectorDir.appendingPathComponent(filename), encoding: .utf8)
            XCTAssertFalse(source.contains(".runModal()"), "Forbidden .runModal() found in \(filename)")
        }
    }

    // MARK: - 5. R2 Regression: Scalar Length Parity & Import Reentrancy Guard

    @MainActor
    func testR2ScalarLengthParityAndImportReentrancyGuard() async throws {
        // 1. Go utf8.RuneCountInString(strings.TrimSpace(...)) parity:
        // Each regional-indicator flag is 1 Character (grapheme) but 2 Unicode scalars.
        let flag = "\u{1F1E8}\u{1F1F3}"
        let sixFlags = String(repeating: flag, count: 6) // 6 graphemes, 12 scalars
        let sixtyFiveFlags = String(repeating: flag, count: 65) // 65 graphemes, 130 scalars (> 128)

        var draft = SkillEditorDraft(
            name: "  " + String(repeating: "a", count: 128) + "\n",
            description: "  " + sixFlags + "\n",
            content: "\n  " + String(repeating: "x", count: SkillValidationBounds.maxContentLength) + "  \n"
        )
        XCTAssertEqual(draft.trimmedNameCount, 128)
        XCTAssertFalse(draft.isNameOverLimit)
        XCTAssertTrue(draft.isNameValid)
        XCTAssertEqual(draft.trimmedDescriptionCount, 12)
        XCTAssertEqual(draft.descriptionCountLabel, "12 / 1,024")
        XCTAssertTrue(draft.isDescriptionValid)
        XCTAssertEqual(draft.trimmedContentCount, SkillValidationBounds.maxContentLength)
        XCTAssertEqual(draft.contentCountLabel, "60,000 / 60,000")
        XCTAssertFalse(draft.isContentOverLimit)
        XCTAssertTrue(draft.canSubmit)

        draft.name = sixtyFiveFlags
        XCTAssertEqual(draft.trimmedNameCount, 130)
        XCTAssertTrue(draft.isNameOverLimit)
        XCTAssertFalse(draft.isNameValid)
        XCTAssertFalse(draft.canSubmit)

        // 2. Concurrent import reentrancy guard: second call while in-flight returns .busy with 0 duplicate HTTP POSTs.
        let now = Date()
        let imported = SkillDetailDTO(
            id: "sk-reent-1",
            scope: .bot,
            botID: "bot-1",
            slug: "reent",
            name: "Reentrancy Test",
            description: "Verifies single-flight import guard.",
            isEnabled: true,
            version: 1,
            createdBy: .import,
            createdAt: now,
            updatedAt: now,
            content: "# Body"
        )
        let importedBody = try FairyJSON.encoder.encode(APIResponse(data: imported, error: nil))
        actor ImportGate {
            private var enteredContinuation: CheckedContinuation<Void, Never>?
            private var hasEntered = false
            private var releaseContinuation: CheckedContinuation<Void, Never>?
            private var isReleased = false

            func markEnteredAndWaitForRelease() async {
                hasEntered = true
                enteredContinuation?.resume()
                enteredContinuation = nil
                if !isReleased {
                    await withCheckedContinuation { cont in
                        releaseContinuation = cont
                    }
                }
            }

            func waitUntilEntered() async {
                if hasEntered { return }
                await withCheckedContinuation { cont in
                    enteredContinuation = cont
                }
            }

            func release() {
                isReleased = true
                releaseContinuation?.resume()
                releaseContinuation = nil
            }
        }
        final class AsyncGateTransport: HTTPTransport, @unchecked Sendable {
            private let lock = NSLock()
            private let loginBody: Data
            private let importedBody: Data
            private let gate: ImportGate
            private var recordedPaths: [String] = []

            init(loginBody: Data, importedBody: Data, gate: ImportGate) {
                self.loginBody = loginBody
                self.importedBody = importedBody
                self.gate = gate
            }

            var importRequestCount: Int {
                lock.withLock { recordedPaths.filter { $0 == "/v1/bots/bot-1/skills/import" }.count }
            }

            func send(_ request: HTTPRequest) async throws -> HTTPResponse {
                lock.withLock { recordedPaths.append(request.url.path) }
                if request.url.path == "/v1/auth/login" {
                    return HTTPResponse(statusCode: 200, body: loginBody)
                }
                if request.url.path == "/v1/bots/bot-1/skills/import", request.method == "POST" {
                    await gate.markEnteredAndWaitForRelease()
                    return HTTPResponse(statusCode: 200, body: importedBody)
                }
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
            }

            func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
                HTTPResponse(statusCode: 200, body: Data())
            }

            func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
                HTTPStreamResponse(statusCode: 200, headers: [:], chunks: AsyncThrowingStream { $0.finish() })
            }
        }

        let suite = "com.eloxt.fairy.tests.v45reent.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { UserDefaults(suiteName: suite)?.removePersistentDomain(forName: suite) }
        let l10n = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        l10n.setPreference(.en)
        let user = UserDTO(
            id: "u-skills-1", email: "skills@fairy.test", nickname: "Skills Tester",
            role: .user, status: .active, tokenVersion: 1, createdAt: now, updatedAt: now
        )
        let loginBody = try FairyJSON.encoder.encode(
            APIResponse(
                data: AuthResponse(
                    accessToken: "acc-skills", accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-skills", refreshExpiresAt: now.addingTimeInterval(86400),
                    user: user
                ),
                error: nil
            )
        )
        let gate = ImportGate()
        let transport = AsyncGateTransport(loginBody: loginBody, importedBody: importedBody, gate: gate)
        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: l10n,
            transport: transport,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        try await session.login(email: "skills@fairy.test", password: "password123")

        let tempFile = FileManager.default.temporaryDirectory
            .appendingPathComponent("reent-\(UUID().uuidString).md")
        try Data("# Reentrancy\nBody.".utf8).write(to: tempFile)
        defer { try? FileManager.default.removeItem(at: tempFile) }

        let vm = BotSettingsInspectorViewModel(session: session, botID: "bot-1")
        let firstTask = Task { @MainActor in
            await vm.importSkill(from: tempFile)
        }
        await gate.waitUntilEntered()

        let secondOutcome = await vm.importSkill(from: tempFile)
        XCTAssertEqual(secondOutcome, .busy)
        await gate.release()

        let firstOutcome = await firstTask.value
        guard case .imported(let detail) = firstOutcome else {
            XCTFail("Expected first import to succeed, got \(firstOutcome)")
            return
        }
        XCTAssertEqual(detail.id, "sk-reent-1")
        XCTAssertEqual(transport.importRequestCount, 1)
    }
}
