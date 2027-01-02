import Foundation
import Testing
@testable import FairyCore

@Suite("V4.5 Skills Core Protocol, API, i18n & ZIP Packager")
struct V45SkillsTests {
    // MARK: - Helpers

    private final class MockTransport: HTTPTransport, @unchecked Sendable {
        private let lock = NSLock()
        private(set) var capturedRequests: [HTTPRequest] = []
        private let handler: @Sendable (HTTPRequest) throws -> HTTPResponse

        init(handler: @escaping @Sendable (HTTPRequest) throws -> HTTPResponse) {
            self.handler = handler
        }

        func send(_ request: HTTPRequest) async throws -> HTTPResponse {
            record(request)
            return try handler(request)
        }

        private func record(_ request: HTTPRequest) {
            lock.withLock {
                capturedRequests.append(request)
            }
        }

        func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
            try await send(request)
        }

        func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
            HTTPStreamResponse(statusCode: 200, headers: [:], chunks: AsyncThrowingStream { $0.finish() })
        }
    }

    private func makeClient(transport: any HTTPTransport) async throws -> FairyAPIClient {
        let store = InMemoryTokenStore()
        let creds = AuthCredentials(
            accessToken: "test-access-token",
            accessExpiresAt: Date().addingTimeInterval(3600),
            refreshToken: "test-refresh-token",
            refreshExpiresAt: Date().addingTimeInterval(86400),
            deviceID: "dev-skills-test",
            userID: "user-1"
        )
        try await store.save(creds)
        let actor = AuthTokenActor(store: store)
        return try FairyAPIClient(
            baseURLString: "https://fairy.example.com",
            transport: transport,
            authActor: actor,
            clientPlatform: .macos
        )
    }

    private func makeTempDir(_ name: String = UUID().uuidString) throws -> URL {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-skills-test-\(name)-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        return dir
    }

    // MARK: - 1. Wire DTO Decoding & Strict DisallowUnknownFields Encoding

    @Test("SkillSummaryDTO and SkillDetailDTO match Go wire contract exactly")
    func testSkillDTORoundTripAndWireParity() throws {
        let summaryJSON = """
        {
          "skills": [
            {
              "id": "sk-1",
              "scope": "bot",
              "bot_id": "bot-1",
              "slug": "meeting-notes",
              "name": "Meeting Notes",
              "description": "Format meeting transcripts into action items.",
              "file_count": 2,
              "asset_count": 1,
              "is_enabled": true,
              "sort_order": 0,
              "version": 3,
              "adaptation_hints": ["contains_local_scripts", "future_unknown_hint"],
              "created_by": "import",
              "created_at": "2026-05-01T10:00:00.123456Z",
              "updated_at": "2026-05-01T11:30:00Z"
            }
          ]
        }
        """
        let list = try FairyJSON.decoder.decode(SkillListResponse.self, from: Data(summaryJSON.utf8))
        #expect(list.skills.count == 1)
        let summary = try #require(list.skills.first)
        #expect(summary.id == "sk-1")
        #expect(summary.scope == .bot)
        #expect(summary.botID == "bot-1")
        #expect(summary.fileCount == 2)
        #expect(summary.assetCount == 1)
        #expect(summary.companionCount == 3)
        #expect(summary.version == 3)
        #expect(summary.createdBy == .import)
        #expect(summary.knownAdaptationHints == [.containsLocalScripts])

        // Ensure encoded SkillSummaryDTO does NOT include `frontmatter_meta`.
        let encodedSummary = try FairyJSON.encoder.encode(summary)
        let summaryObj = try #require(try JSONSerialization.jsonObject(with: encodedSummary) as? [String: Any])
        #expect(summaryObj["frontmatter_meta"] == nil)
        #expect(summaryObj["file_count"] as? Int == 2)
        #expect(summaryObj["asset_count"] as? Int == 1)

        // Detail payload with files & assets (no `created_at` on SkillAssetDTO).
        let detailJSON = """
        {
          "id": "sk-1",
          "scope": "bot",
          "bot_id": "bot-1",
          "slug": "meeting-notes",
          "name": "Meeting Notes",
          "description": "Format meeting transcripts into action items.",
          "file_count": 1,
          "asset_count": 1,
          "is_enabled": true,
          "sort_order": 0,
          "version": 4,
          "adaptation_hints": ["contains_host_paths"],
          "created_by": "ui",
          "created_at": "2026-05-01T10:00:00Z",
          "updated_at": "2026-05-01T12:00:00Z",
          "content": "# Meeting Notes\\nAlways produce owners and due dates.",
          "frontmatter_meta": {
            "allowed_tools": ["file_read"],
            "license": "MIT",
            "adaptation_hints": ["contains_package_install_commands"]
          },
          "files": [
            {"file_path": "references/style.md", "content": "Use concise bullets.", "size_bytes": 20}
          ],
          "assets": [
            {
              "id": "ast-1",
              "path": "assets/template.docx",
              "filename": "template.docx",
              "mime_type": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
              "size_bytes": 4096,
              "sha256": "deadbeef"
            }
          ]
        }
        """
        let detail = try FairyJSON.decoder.decode(SkillDetailDTO.self, from: Data(detailJSON.utf8))
        #expect(detail.files.count == 1)
        #expect(detail.assets.count == 1)
        #expect(detail.assets[0].sha256 == "deadbeef")
        #expect(detail.frontmatterMeta.license == "MIT")
        #expect(detail.effectiveAdaptationHints == [.containsHostPaths, .containsPackageInstallCommands])

        // Null-safe empty arrays.
        let nullListJSON = #"{"skills": null}"#
        let emptyList = try FairyJSON.decoder.decode(SkillListResponse.self, from: Data(nullListJSON.utf8))
        #expect(emptyList.skills.isEmpty)
    }

    @Test("CreateBotSkillRequest and UpdateBotSkillRequest omit nil fields for DisallowUnknownFields")
    func testRequestStrictKeyWhitelist() throws {
        let createReq = CreateBotSkillRequest(
            name: "Weekly Report",
            description: "Compile weekly team progress into structured report.",
            content: "# Steps\n1. Summarize highlights."
        )
        let createData = try FairyJSON.encoder.encode(createReq)
        let createDict = try #require(try JSONSerialization.jsonObject(with: createData) as? [String: Any])
        #expect(Set(createDict.keys) == ["name", "description", "content"])

        let updateReq = UpdateBotSkillRequest(
            expectedVersion: 3,
            excludeFilePaths: ["references/old.md"],
            deleteAssetPaths: ["assets/old.png"],
            isEnabled: false
        )
        let updateData = try FairyJSON.encoder.encode(updateReq)
        let updateDict = try #require(try JSONSerialization.jsonObject(with: updateData) as? [String: Any])
        #expect(Set(updateDict.keys) == ["expected_version", "exclude_file_paths", "delete_asset_paths", "is_enabled"])
    }

    // MARK: - 2. All 7 Bot Skills API Methods & Conflict Details

    @Test("All 7 FairyAPIClient Bot Skills methods build exact HTTP requests and decode responses")
    func testAllSevenBotSkillsAPIs() async throws {
        let sampleDetailJSON = """
        {
          "data": {
            "id": "sk-1",
            "scope": "bot",
            "bot_id": "bot-42",
            "slug": "report-writer",
            "name": "Report Writer",
            "description": "Write clear weekly status reports from notes.",
            "file_count": 0,
            "asset_count": 0,
            "is_enabled": true,
            "sort_order": 0,
            "version": 2,
            "created_by": "ui",
            "created_at": "2026-05-01T10:00:00Z",
            "updated_at": "2026-05-01T10:00:00Z",
            "content": "Write concise reports.",
            "frontmatter_meta": {},
            "files": [],
            "assets": []
          }
        }
        """
        let sampleListJSON = """
        {
          "data": {
            "skills": [
              {
                "id": "sk-1",
                "scope": "bot",
                "bot_id": "bot-42",
                "slug": "report-writer",
                "name": "Report Writer",
                "description": "Write clear weekly status reports from notes.",
                "file_count": 0,
                "asset_count": 0,
                "is_enabled": true,
                "sort_order": 0,
                "version": 2,
                "created_by": "ui",
                "created_at": "2026-05-01T10:00:00Z",
                "updated_at": "2026-05-01T10:00:00Z"
              }
            ]
          }
        }
        """
        let fakeZip = Data([0x50, 0x4B, 0x03, 0x04, 0x14, 0x00])

        let transport = MockTransport { req in
            let path = req.url.path
            switch (req.method, path) {
            case ("GET", "/v1/bots/bot-42/skills"):
                return HTTPResponse(statusCode: 200, body: Data(sampleListJSON.utf8))
            case ("GET", "/v1/bots/bot-42/skills/sk-1"):
                return HTTPResponse(statusCode: 200, body: Data(sampleDetailJSON.utf8))
            case ("POST", "/v1/bots/bot-42/skills"):
                return HTTPResponse(statusCode: 201, body: Data(sampleDetailJSON.utf8))
            case ("PATCH", "/v1/bots/bot-42/skills/sk-1"):
                return HTTPResponse(statusCode: 200, body: Data(sampleDetailJSON.utf8))
            case ("DELETE", "/v1/bots/bot-42/skills/sk-1"):
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"deleted":true}}"#.utf8))
            case ("POST", "/v1/bots/bot-42/skills/import"):
                return HTTPResponse(statusCode: 201, body: Data(sampleDetailJSON.utf8))
            case ("GET", "/v1/bots/bot-42/skills/sk-1/export"):
                return HTTPResponse(
                    statusCode: 200,
                    headers: [
                        "Content-Type": "application/zip",
                        "Content-Disposition": #"attachment; filename="report-writer.zip""#,
                    ],
                    body: fakeZip
                )
            default:
                return HTTPResponse(statusCode: 404, body: Data(#"{"error":{"code":"ERR_NOT_FOUND","message":"not found"}}"#.utf8))
            }
        }

        let client = try await makeClient(transport: transport)

        let list = try await client.listBotSkills(botID: "bot-42")
        #expect(list.skills.count == 1)

        let detail = try await client.getBotSkill(botID: "bot-42", skillID: "sk-1")
        #expect(detail.slug == "report-writer")

        let created = try await client.createBotSkill(
            botID: "bot-42",
            request: CreateBotSkillRequest(name: "Report Writer", description: "Write clear weekly status reports from notes.", content: "Write concise reports.")
        )
        #expect(created.id == "sk-1")

        let updated = try await client.updateBotSkill(
            botID: "bot-42",
            skillID: "sk-1",
            request: UpdateBotSkillRequest(expectedVersion: 1, isEnabled: false)
        )
        #expect(updated.version == 2)

        let deleted = try await client.deleteBotSkill(botID: "bot-42", skillID: "sk-1")
        #expect(deleted.deleted == true)

        let imported = try await client.importBotSkill(
            botID: "bot-42",
            data: Data("# SKILL".utf8),
            filename: "SKILL.md",
            mimeType: "text/markdown",
            isEnabled: true,
            overwrite: true
        )
        #expect(imported.id == "sk-1")

        let exported = try await client.exportBotSkillZip(botID: "bot-42", skillID: "sk-1", fallbackSlug: "fallback")
        #expect(exported.data == fakeZip)
        #expect(exported.filename == "report-writer.zip")

        // Verify multipart import request carried ?overwrite=true, multipart/form-data, is_enabled, and file field.
        let importReq = try #require(transport.capturedRequests.first { $0.url.path.hasSuffix("/skills/import") })
        #expect(importReq.url.query?.contains("overwrite=true") == true)
        #expect(importReq.headers["Content-Type"]?.hasPrefix("multipart/form-data; boundary=") == true)
        let importBodyStr = String(data: try #require(importReq.body), encoding: .utf8) ?? ""
        #expect(importBodyStr.contains(#"name="is_enabled""#))
        #expect(importBodyStr.contains(#"name="file"; filename="SKILL.md""#))

        // Verify export request carried Bearer auth and Cache-Control: no-store.
        let exportReq = try #require(transport.capturedRequests.first { $0.url.path.hasSuffix("/export") })
        #expect(exportReq.headers["Authorization"] == "Bearer test-access-token")
        #expect(exportReq.headers["Cache-Control"] == "no-store")
    }

    @Test("409 skill_slug_conflict and 409 ERR_CONFLICT error details decode accurately")
    func testConflictErrorDetailsDecoding() async throws {
        let slugConflictBody = """
        {
          "error": {
            "code": "skill_slug_conflict",
            "message": "skill already exists",
            "details": {
              "slug": "weekly-notes",
              "existing_id": "sk-old",
              "existing_name": "Weekly Notes"
            }
          }
        }
        """
        let versionConflictBody = """
        {
          "error": {
            "code": "ERR_CONFLICT",
            "message": "version mismatch",
            "details": {
              "current_version": 7,
              "current": {
                "id": "sk-1",
                "scope": "bot",
                "bot_id": "bot-1",
                "slug": "weekly-notes",
                "name": "Weekly Notes Latest",
                "description": "Latest description from another device.",
                "file_count": 0,
                "asset_count": 0,
                "is_enabled": true,
                "sort_order": 0,
                "version": 7,
                "created_by": "ui",
                "created_at": "2026-05-01T10:00:00Z",
                "updated_at": "2026-05-01T12:00:00Z",
                "content": "Latest content.",
                "frontmatter_meta": {},
                "files": [],
                "assets": []
              }
            }
          }
        }
        """

        let transport = MockTransport { req in
            if req.url.path.hasSuffix("/import") {
                return HTTPResponse(statusCode: 409, body: Data(slugConflictBody.utf8))
            }
            return HTTPResponse(statusCode: 409, body: Data(versionConflictBody.utf8))
        }
        let client = try await makeClient(transport: transport)

        do {
            _ = try await client.importBotSkill(botID: "bot-1", data: Data("# hi".utf8), filename: "SKILL.md", mimeType: "text/markdown")
            Issue.record("Expected 409 skill_slug_conflict error")
        } catch let error as FairyAPIError {
            #expect(error.isSkillSlugConflict)
            let details = try #require(error.skillSlugConflictDetails)
            #expect(details.slug == "weekly-notes")
            #expect(details.existingID == "sk-old")
            #expect(details.existingName == "Weekly Notes")
        }

        do {
            _ = try await client.updateBotSkill(botID: "bot-1", skillID: "sk-1", request: UpdateBotSkillRequest(expectedVersion: 5, name: "Draft"))
            Issue.record("Expected 409 version conflict error")
        } catch let error as FairyAPIError {
            #expect(error.isSkillVersionConflict)
            let details = try #require(error.skillVersionConflictDetails)
            #expect(details.currentVersion == 7)
            #expect(details.current?.name == "Weekly Notes Latest")
        }
    }

    // MARK: - 3. SSE `bot_skills_updated` & `sync_events` (`skill`)

    @Test("SSE bot_skills_updated and SyncEntityType.skill decode accurately")
    func testSSEAndSyncSkillEvents() throws {
        let sseJSON = """
        {
          "event": "bot_skills_updated",
          "user_id": "u-1",
          "change_seq": 99,
          "timestamp": "2026-05-01T10:00:00Z",
          "data": {
            "bot_id": "bot-1",
            "skill_id": "sk-1",
            "op": "upsert",
            "skill": {
              "id": "sk-1",
              "scope": "bot",
              "bot_id": "bot-1",
              "slug": "meeting-notes",
              "name": "Meeting Notes",
              "description": "Summarize notes cleanly.",
              "file_count": 1,
              "asset_count": 0,
              "is_enabled": true,
              "sort_order": 0,
              "version": 1,
              "created_by": "chat",
              "created_at": "2026-05-01T10:00:00Z",
              "updated_at": "2026-05-01T10:00:00Z"
            }
          }
        }
        """
        let envelope = try FairyJSON.decoder.decode(SyncEventEnvelope.self, from: Data(sseJSON.utf8))
        #expect(envelope.event == .botSkillsUpdated)
        let payload = try #require(envelope.data).decode(BotSkillsUpdatedEventData.self)
        #expect(payload.botID == "bot-1")
        #expect(payload.skillID == "sk-1")
        #expect(payload.op == .upsert)
        #expect(payload.skill?.name == "Meeting Notes")

        let syncEventJSON = """
        {
          "change_seq": 100,
          "user_id": "u-1",
          "entity_type": "skill",
          "entity_id": "sk-1",
          "op": "delete",
          "payload": {"bot_id": "bot-1", "skill_id": "sk-1", "op": "delete"},
          "created_at": "2026-05-01T10:05:00Z"
        }
        """
        let syncEvent = try FairyJSON.decoder.decode(SyncEventDTO.self, from: Data(syncEventJSON.utf8))
        #expect(syncEvent.entityType == .skill)
        #expect(syncEvent.op == .delete)
        let syncPayload = try #require(syncEvent.payload).decode(BotSkillsUpdatedEventData.self)
        #expect(syncPayload.botID == "bot-1")
        #expect(syncPayload.op == .delete)
    }

    // MARK: - 4. All 16 Skill Error Codes & 3 Adaptation Hints Bilingual Parity

    @Test("All 16 skill error codes and 3 adaptation hints localize cleanly in zh-Hans and en")
    func testSkillErrorCodesAndAdaptationHintsLocalization() {
        #expect(SkillErrorLocalizer.allSkillErrorCodes.count == 16)
        for code in SkillErrorLocalizer.allSkillErrorCodes {
            let zh = SkillErrorLocalizer.localize(code: code, locale: "zh-Hans")
            let en = SkillErrorLocalizer.localize(code: code, locale: "en")
            #expect(!zh.isEmpty)
            #expect(!en.isEmpty)
            #expect(FairyL10n.containsHan(zh), "ZH error for \(code.rawValue) must be Chinese")
            #expect(!FairyL10n.containsHan(en), "EN error for \(code.rawValue) must not contain Han characters")
            #expect(!zh.contains(code.rawValue), "ZH error must never leak raw code \(code.rawValue)")
            #expect(!en.contains(code.rawValue), "EN error must never leak raw code \(code.rawValue)")
        }

        // Verify exact §二.5 adaptation hints copy in both locales.
        for hint in SkillAdaptationHint.allKnownCases {
            let zh = hint.localizedMessage(locale: "zh-Hans")
            let en = hint.localizedMessage(locale: "en")
            #expect(zh != nil && FairyL10n.containsHan(zh!))
            #expect(en != nil && !FairyL10n.containsHan(en!))
        }
        #expect(SkillAdaptationHint.unknown("future_hint").localizedMessage(locale: "en") == nil)

        // Verify SkillPackageError maps through both SkillErrorLocalizer and FairyErrorLocalizer.
        let pkgErr = SkillPackageError.missingEntrypoint
        #expect(SkillErrorLocalizer.localize(pkgErr, locale: "zh-Hans") == "未在文件包中找到 SKILL.md 入口文件。")
        #expect(FairyErrorLocalizer.localize(pkgErr, locale: "en") == "No SKILL.md entry file was found in the package.")

        // Verify FairyToolLocalizer renders localized titles for tainted skill approvals.
        let approval = ToolApprovalDTO(
            id: "ap-1",
            botID: "bot-1",
            messageID: "m-1",
            toolName: "skill_save",
            humanTitle: "保存技能",
            riskLevel: .write,
            status: .pending
        )
        #expect(FairyToolLocalizer.title(for: approval, locale: "zh-Hans") == "保存技能")
        #expect(FairyToolLocalizer.title(for: approval, locale: "en") == "Save skill")
    }

    // MARK: - 5. Pure Swift SkillZipPackager (Compatible with Go `pkgparser.go`)

    @Test("SkillZipPackager packages valid directory, strips OS/build noise, preserves UTF-8, and passes standard ZIP verification")
    func testZipPackagerValidDirectoryAndNoiseStripping() throws {
        let dir = try makeTempDir("valid-skill")
        defer { try? FileManager.default.removeItem(at: dir) }

        let fm = FileManager.default
        try fm.createDirectory(at: dir.appendingPathComponent("references"), withIntermediateDirectories: true)
        try fm.createDirectory(at: dir.appendingPathComponent("assets"), withIntermediateDirectories: true)
        try fm.createDirectory(at: dir.appendingPathComponent("参考"), withIntermediateDirectories: true)
        // Noise directories and files that MUST be stripped:
        try fm.createDirectory(at: dir.appendingPathComponent("__MACOSX"), withIntermediateDirectories: true)
        try fm.createDirectory(at: dir.appendingPathComponent(".git"), withIntermediateDirectories: true)
        try fm.createDirectory(at: dir.appendingPathComponent("node_modules/left-pad"), withIntermediateDirectories: true)
        try fm.createDirectory(at: dir.appendingPathComponent("__pycache__"), withIntermediateDirectories: true)
        try fm.createDirectory(at: dir.appendingPathComponent(".venv/bin"), withIntermediateDirectories: true)

        let skillMD = """
        ---
        name: Meeting Notes
        description: Organize raw meeting transcripts into structured action items and decisions.
        ---
        # Instructions
        Always group action items by owner and due date.
        """ + String(repeating: "\nKeep summaries concise and factual.", count: 20)
        try Data(skillMD.utf8).write(to: dir.appendingPathComponent("SKILL.md"))
        try Data("Style guide content.".utf8).write(to: dir.appendingPathComponent("references/guide.md"))
        try Data("中文参考说明".utf8).write(to: dir.appendingPathComponent("参考/说明.md"))
        try Data([0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A]).write(to: dir.appendingPathComponent("assets/logo.png"))

        // Write noise items
        try Data("junk".utf8).write(to: dir.appendingPathComponent(".DS_Store"))
        try Data("junk".utf8).write(to: dir.appendingPathComponent("._SKILL.md"))
        try Data("junk".utf8).write(to: dir.appendingPathComponent("Thumbs.db"))
        try Data("junk".utf8).write(to: dir.appendingPathComponent(".gitignore"))
        try Data("junk".utf8).write(to: dir.appendingPathComponent("cache.pyc"))
        try Data("junk".utf8).write(to: dir.appendingPathComponent("__MACOSX/._SKILL.md"))
        try Data("ref: refs/heads/main".utf8).write(to: dir.appendingPathComponent(".git/HEAD"))
        try Data("module.exports = {}".utf8).write(to: dir.appendingPathComponent("node_modules/left-pad/index.js"))
        try Data("bytecode".utf8).write(to: dir.appendingPathComponent("__pycache__/helper.cpython-312.pyc"))
        try Data("venv".utf8).write(to: dir.appendingPathComponent(".venv/bin/python"))

        let packaged = try SkillZipPackager.packageDirectory(at: dir)
        #expect(packaged.mimeType == "application/zip")
        #expect(packaged.filename.hasSuffix(".zip"))
        #expect(packaged.entryCount == 4)

        // Verify ZIP magic bytes (Local File Header 0x04034b50) and EOCD signature (0x06054b50).
        #expect(packaged.data.prefix(4) == Data([0x50, 0x4B, 0x03, 0x04]))
        let eocdOffset = packaged.data.count - 22
        #expect(packaged.data[eocdOffset..<(eocdOffset + 4)] == Data([0x50, 0x4B, 0x05, 0x06]))

        // Verify independently via macOS system python3 zipfile (tests CRC-32, raw RFC 1951 Deflate, UTF-8 names, outer wrapper preservation, and noise exclusion).
        #if os(macOS)
        let zipFileURL = dir.appendingPathComponent("out.zip")
        try packaged.data.write(to: zipFileURL)
        let wrapper = dir.lastPathComponent
        let process = Process()
        process.executableURL = URL(fileURLWithPath: "/usr/bin/python3")
        process.arguments = [
            "-c",
            """
            import sys, zipfile
            wrapper = sys.argv[2]
            with zipfile.ZipFile(sys.argv[1], 'r') as zf:
                assert zf.testzip() is None, 'CRC or deflate check failed'
                names = sorted(zf.namelist())
                expected = sorted([
                    f'{wrapper}/SKILL.md',
                    f'{wrapper}/assets/logo.png',
                    f'{wrapper}/references/guide.md',
                    f'{wrapper}/参考/说明.md',
                ])
                assert names == expected, f'Unexpected entries: {names} != {expected}'
                assert 'Always group action items' in zf.read(f'{wrapper}/SKILL.md').decode('utf-8')
                assert zf.read(f'{wrapper}/参考/说明.md').decode('utf-8') == '中文参考说明'
            """,
            zipFileURL.path,
            wrapper,
        ]
        try process.run()
        process.waitUntilExit()
        #expect(process.terminationStatus == 0)
        #endif
    }

    @Test("SkillZipPackager rejects symlinks, missing SKILL.md, >200 entries, and oversized single files")
    func testZipPackagerSecurityAndLimitGuards() throws {
        // 1. Missing SKILL.md
        let noEntryDir = try makeTempDir("no-skill-md")
        defer { try? FileManager.default.removeItem(at: noEntryDir) }
        try Data("just a readme".utf8).write(to: noEntryDir.appendingPathComponent("README.md"))
        #expect(throws: SkillPackageError.missingEntrypoint) {
            _ = try SkillZipPackager.packageDirectory(at: noEntryDir)
        }

        // 2. Symlink rejection
        let symlinkDir = try makeTempDir("symlink-skill")
        defer { try? FileManager.default.removeItem(at: symlinkDir) }
        try Data("# Skill".utf8).write(to: symlinkDir.appendingPathComponent("SKILL.md"))
        try FileManager.default.createSymbolicLink(
            atPath: symlinkDir.appendingPathComponent("evil_link.txt").path,
            withDestinationPath: "/etc/hosts"
        )
        do {
            _ = try SkillZipPackager.packageDirectory(at: symlinkDir)
            Issue.record("Expected symlink rejection")
        } catch let error as SkillPackageError {
            #expect(error.errorCode == .skillUnsafeArchiveEntry)
        }

        // 2b. Directory / loop symlink rejection
        let dirSymlinkRoot = try makeTempDir("dir-symlink-skill")
        defer { try? FileManager.default.removeItem(at: dirSymlinkRoot) }
        try Data("# Skill".utf8).write(to: dirSymlinkRoot.appendingPathComponent("SKILL.md"))
        try FileManager.default.createSymbolicLink(
            atPath: dirSymlinkRoot.appendingPathComponent("loop").path,
            withDestinationPath: dirSymlinkRoot.path
        )
        do {
            _ = try SkillZipPackager.packageDirectory(at: dirSymlinkRoot)
            Issue.record("Expected directory loop symlink rejection")
        } catch let error as SkillPackageError {
            #expect(error.errorCode == .skillUnsafeArchiveEntry)
        }

        // 2c. Segment with leading/trailing whitespace rejection
        let wsDir = try makeTempDir("ws-skill")
        defer { try? FileManager.default.removeItem(at: wsDir) }
        try Data("# Skill".utf8).write(to: wsDir.appendingPathComponent("SKILL.md"))
        try Data("bad".utf8).write(to: wsDir.appendingPathComponent(" leading.md"))
        do {
            _ = try SkillZipPackager.packageDirectory(at: wsDir)
            Issue.record("Expected whitespace path segment rejection")
        } catch let error as SkillPackageError {
            #expect(error.errorCode == .skillUnsafeArchiveEntry)
        }

        // 3. > 200 entries
        let tooManyDir = try makeTempDir("too-many")
        defer { try? FileManager.default.removeItem(at: tooManyDir) }
        try Data("# Skill".utf8).write(to: tooManyDir.appendingPathComponent("SKILL.md"))
        for i in 1...200 {
            try Data("item \(i)".utf8).write(to: tooManyDir.appendingPathComponent("file_\(i).txt"))
        }
        do {
            _ = try SkillZipPackager.packageDirectory(at: tooManyDir)
            Issue.record("Expected tooManyEntries error")
        } catch let error as SkillPackageError {
            #expect(error.errorCode == .skillTooManyEntries)
        }

        // 4. Single wrapper directory containing SKILL.md succeeds without double-wrapping
        let wrappedDir = try makeTempDir("wrapped")
        defer { try? FileManager.default.removeItem(at: wrappedDir) }
        let inner = wrappedDir.appendingPathComponent("my-skill", isDirectory: true)
        try FileManager.default.createDirectory(at: inner, withIntermediateDirectories: true)
        try Data("# Wrapped Skill".utf8).write(to: inner.appendingPathComponent("SKILL.md"))
        let wrappedPkg = try SkillZipPackager.packageDirectory(at: wrappedDir)
        #expect(wrappedPkg.entryCount == 1)
        #if os(macOS)
        let wrappedZipURL = wrappedDir.appendingPathComponent("wrapped.zip")
        try wrappedPkg.data.write(to: wrappedZipURL)
        let p = Process()
        p.executableURL = URL(fileURLWithPath: "/usr/bin/python3")
        p.arguments = ["-c", "import sys, zipfile; zf = zipfile.ZipFile(sys.argv[1]); assert zf.namelist() == ['my-skill/SKILL.md'], zf.namelist()", wrappedZipURL.path]
        try p.run()
        p.waitUntilExit()
        #expect(p.terminationStatus == 0)
        #endif

        // 5. 0-byte single file rejected with missingEntrypoint
        let emptyFile = try makeTempDir("empty-file").appendingPathComponent("SKILL.md")
        defer { try? FileManager.default.removeItem(at: emptyFile.deletingLastPathComponent()) }
        try Data().write(to: emptyFile)
        #expect(throws: SkillPackageError.missingEntrypoint) {
            _ = try SkillZipPackager.prepareUpload(from: emptyFile)
        }

        // 6. Oversized file (> 20 MiB) rejected before loading
        let oversizedFile = try makeTempDir("oversized").appendingPathComponent("huge.zip")
        defer { try? FileManager.default.removeItem(at: oversizedFile.deletingLastPathComponent()) }
        FileManager.default.createFile(atPath: oversizedFile.path, contents: nil)
        let fh = try FileHandle(forWritingTo: oversizedFile)
        try fh.truncate(atOffset: UInt64(SkillValidationBounds.maxPackageBytes + 1))
        try fh.close()
        do {
            _ = try SkillZipPackager.prepareUpload(from: oversizedFile)
            Issue.record("Expected packageTooLarge error")
        } catch let error as SkillPackageError {
            #expect(error.errorCode == .skillPackageTooLarge)
        }
    }

    // MARK: - 6. R2 Red-Team Hardening (Filename, Multipart, Null Arrays, Bare HTTP, Tool Labels)

    @Test("Content-Disposition traversal/UTF-8/NUL, degenerate fallbackSlug, and multipart header injection are neutralized")
    func testContentDispositionAndMultipartHardening() {
        // Traversal stripped to basename
        #expect(FairyAPIClient.parseContentDispositionFilename(#"attachment; filename="../../etc/evil.zip""#) == "evil.zip")
        // RFC 5987 UTF-8 filename*
        #expect(FairyAPIClient.parseContentDispositionFilename(#"attachment; filename="fallback.zip"; filename*=UTF-8''%E6%8A%80%E8%83%BD.zip"#) == "技能.zip")
        // Embedded NUL (%00) and C0/DEL control characters stripped
        #expect(FairyAPIClient.parseContentDispositionFilename("attachment; filename*=UTF-8''safe%00name%07%7F.zip") == "safename.zip")
        // Pure control / dot / ".zip" rejected -> returns nil so fallback kicks in
        #expect(FairyAPIClient.parseContentDispositionFilename("attachment; filename*=UTF-8''%00.zip") == nil)
        #expect(FairyAPIClient.parseContentDispositionFilename(#"attachment; filename="..""#) == nil)

        // Degenerate fallbackSlug never produces ".zip"
        #expect(FairyAPIClient.sanitizedFallbackZipFilename(from: "..") == "skill.zip")
        #expect(FairyAPIClient.sanitizedFallbackZipFilename(from: ".\u{0000}") == "skill.zip")
        #expect(FairyAPIClient.sanitizedFallbackZipFilename(from: "///") == "skill.zip")
        #expect(FairyAPIClient.sanitizedFallbackZipFilename(from: ".zip") == "skill.zip")
        #expect(FairyAPIClient.sanitizedFallbackZipFilename(from: "weekly-notes") == "weekly-notes.zip")

        // Multipart body strips quotes, backslashes, and control chars in fieldName, filename, and textFields.name
        let body = FairyAPIClient.buildMultipartMemoryBody(
            data: Data("ok".utf8),
            fieldName: "fi\"le\\\r\n\u{0000}",
            filename: "a\"b\\c\r\n\u{0007}.zip",
            mimeType: "application/zip\r\nX-Injected: 1",
            textFields: [("is\"_en\\abled\u{0000}", "true")],
            boundary: "BOUND"
        )
        let text = String(data: body, encoding: .utf8) ?? ""
        #expect(text.contains(#"name="is__en_abled""#))
        #expect(text.contains(#"name="fi_le_"; filename="a_b_c.zip""#))
        #expect(!text.contains("\u{0000}"))
        #expect(!text.contains("X-Injected"))
    }

    @Test("SkillDetailDTO decodes null arrays, bare 404/409/413 and unreadableSource localize cleanly, and tool badges/fields cover Go tools.go")
    func testNullArraysBareHTTPFallbacksAndToolLocalizerSkills() throws {
        let nullArraysJSON = """
        {
          "id": "sk-null",
          "scope": "bot",
          "bot_id": "bot-1",
          "slug": "null-arrays",
          "name": "Null Arrays",
          "description": "Verifies null array resilience on wire decoding.",
          "file_count": 0,
          "asset_count": 0,
          "is_enabled": true,
          "sort_order": 0,
          "version": 1,
          "adaptation_hints": null,
          "created_by": "ui",
          "created_at": "2026-05-01T10:00:00Z",
          "updated_at": "2026-05-01T10:00:00Z",
          "content": "Body text.",
          "files": null,
          "assets": null
        }
        """
        let decoded = try FairyJSON.decoder.decode(SkillDetailDTO.self, from: Data(nullArraysJSON.utf8))
        #expect(decoded.files.isEmpty)
        #expect(decoded.assets.isEmpty)
        #expect(decoded.adaptationHints.isEmpty)

        // Bare HTTP 404 / 409 / 413 with nil APIErrorDTO
        #expect(SkillErrorLocalizer.localize(FairyAPIError.httpError(statusCode: 404, apiError: nil), locale: "zh-Hans") == "技能不存在或当前助手无权访问。")
        #expect(SkillErrorLocalizer.localize(FairyAPIError.httpError(statusCode: 404, apiError: nil), locale: "en") == "Skill not found or unavailable for this assistant.")
        #expect(SkillErrorLocalizer.localize(FairyAPIError.httpError(statusCode: 409, apiError: nil), locale: "zh-Hans") == "技能已被其他会话或设备更新，请先确认最新版本。")
        #expect(SkillErrorLocalizer.localize(FairyAPIError.httpError(statusCode: 413, apiError: nil), locale: "en") == "Skill package exceeds the 20 MB limit. Please reduce its size and try again.")

        // SkillPackageError.unreadableSource maps to error.invalid_file (not generic bad_request)
        let unreadable = SkillPackageError.unreadableSource("permission denied")
        #expect(SkillErrorLocalizer.localize(unreadable, locale: "zh-Hans") == "无法读取所选文件，请重新选择。")
        #expect(SkillErrorLocalizer.localize(unreadable, locale: "en") == "Unable to read the selected file. Please choose another file.")
        #expect(FairyErrorLocalizer.localize(unreadable, locale: "en") == "Unable to read the selected file. Please choose another file.")

        // FairyToolLocalizer: internal:skills source badge & Go tools.go field labels
        let skillApproval = ToolApprovalDTO(
            id: "ap-sk",
            botID: "bot-1",
            messageID: "m-1",
            sourceKey: "internal:skills",
            serviceLabel: "Skills",
            toolName: "skill_save",
            humanTitle: "保存技能",
            riskLevel: .write,
            status: .pending
        )
        #expect(FairyToolLocalizer.sourceBadge(for: skillApproval, locale: "zh-Hans") == "技能")
        #expect(FairyToolLocalizer.sourceBadge(for: skillApproval, locale: "en") == "Skills")

        let expectedFields: [(String, String, String)] = [
            ("目标技能", "目标技能", "Target Skill"),
            ("指令正文", "指令正文", "Instructions"),
            ("标识", "标识", "Slug"),
            ("导入附件", "导入附件", "Package Attachment"),
            ("移除附属文件", "移除附属文件", "Remove Companion Files"),
        ]
        for (raw, zhExpected, enExpected) in expectedFields {
            #expect(FairyToolLocalizer.fieldLabel(for: raw, locale: "zh-Hans") == zhExpected)
            #expect(FairyToolLocalizer.fieldLabel(for: raw, locale: "en") == enExpected)
        }
    }
}
