import FairyCore
import Foundation
import UniformTypeIdentifiers
import XCTest
@testable import Fairy

final class V45SkillsPhase2Tests: XCTestCase {
    private final class StubTransport: HTTPTransport, @unchecked Sendable {
        private let lock = NSLock()
        private let botsPayload: Data
        private var recordedPaths: [String] = []

        init(botsPayload: Data = Data(#"{"data":{"bots":[]}}"#.utf8)) {
            self.botsPayload = botsPayload
        }

        var paths: [String] {
            lock.withLock { recordedPaths }
        }

        func send(_ request: HTTPRequest) async throws -> HTTPResponse {
            lock.withLock { recordedPaths.append(request.url.path) }
            if request.url.path == "/v1/bots" {
                return HTTPResponse(statusCode: 200, body: botsPayload)
            }
            if request.url.path == "/v1/bot-sections" {
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"sections":[]}}"#.utf8))
            }
            return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }

        func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
            HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }

        func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
            HTTPStreamResponse(statusCode: 200, headers: [:], chunks: AsyncThrowingStream { $0.finish() })
        }
    }

    func testIOSSkillEditorDraftValidationAndStrictWhitelistJSON() throws {
        var draft = IOSSkillEditorDraft(
            name: "Weekly Review",
            description: "Too short",
            content: "# Steps\nList outcomes."
        )
        XCTAssertFalse(draft.isDescriptionValid)
        XCTAssertFalse(draft.canSubmit)

        draft.description = "Summarize weekly updates into clean bullet points."
        XCTAssertTrue(draft.isNameValid)
        XCTAssertTrue(draft.isDescriptionValid)
        XCTAssertTrue(draft.isContentValid)
        XCTAssertTrue(draft.canSubmit)

        let createReq = draft.toCreateRequest()
        XCTAssertNil(createReq.slug, "iOS client must never expose or send slug")
        let createData = try FairyJSON.encoder.encode(createReq)
        let createObj = try XCTUnwrap(try JSONSerialization.jsonObject(with: createData) as? [String: Any])
        XCTAssertEqual(Set(createObj.keys), ["name", "description", "content", "is_enabled"])

        draft.expectedVersion = 5
        draft.excludedFilePaths = ["references/a.md"]
        draft.deletedAssetPaths = ["assets/template.docx"]
        let updateReq = draft.toUpdateRequest()
        let updateData = try FairyJSON.encoder.encode(updateReq)
        let updateObj = try XCTUnwrap(try JSONSerialization.jsonObject(with: updateData) as? [String: Any])
        XCTAssertEqual(
            Set(updateObj.keys),
            ["expected_version", "name", "description", "content", "exclude_file_paths", "delete_asset_paths"]
        )
        XCTAssertEqual(updateObj["expected_version"] as? Int, 5)
    }

    @MainActor
    func testBotDetailSheetFiltersPrivateSkillsZeroBadgeSubtitleAndImporterTypes() {
        let now = Date()
        let botSkill = SkillSummaryDTO(
            id: "sk-1",
            scope: .bot,
            botID: "bot-1",
            slug: "notes",
            name: "Notes",
            description: "Format raw notes.",
            fileCount: 2,
            assetCount: 1,
            isEnabled: true,
            version: 1,
            createdBy: .ui,
            createdAt: now,
            updatedAt: now
        )
        let globalSkill = SkillSummaryDTO(
            id: "sk-g",
            scope: .global,
            botID: nil,
            slug: "global",
            name: "Global",
            description: "Platform global skill.",
            isEnabled: true,
            version: 1,
            createdBy: .admin,
            createdAt: now,
            updatedAt: now
        )

        let filtered = BotDetailSheet.filterBotScopedSkills([botSkill, globalSkill])
        XCTAssertEqual(filtered.map(\.id), ["sk-1"])

        XCTAssertEqual(
            BotDetailSheet.skillSubtitle(for: botSkill, locale: "zh-Hans"),
            "Format raw notes. · 3 个附属文件"
        )
        XCTAssertEqual(
            BotDetailSheet.skillSubtitle(for: botSkill, locale: "en"),
            "Format raw notes. · 3 files"
        )

        let noAttachments = SkillSummaryDTO(
            id: "sk-2",
            scope: .bot,
            botID: "bot-1",
            slug: "plain",
            name: "Plain",
            description: "Plain skill description.",
            fileCount: 0,
            assetCount: 0,
            createdAt: now,
            updatedAt: now
        )
        XCTAssertEqual(BotDetailSheet.skillSubtitle(for: noAttachments, locale: "en"), "Plain skill description.")

        let importerTypes = BotDetailSheet.skillImportContentTypes
        XCTAssertTrue(importerTypes.contains(.plainText))
        XCTAssertTrue(importerTypes.contains(.zip))
        XCTAssertTrue(importerTypes.contains(.data), ".data fallback must stay present so Files app never greys out .skill")
    }

    @MainActor
    func testChatDocumentPickerAndMIMEMappingSupportZipAndSkill() throws {
        let pickerTypes = DocumentPickerSheet.supportedContentTypes
        XCTAssertTrue(pickerTypes.contains(.zip), "Chat document picker must allow .zip packages")
        if let skillUT = UTType(filenameExtension: "skill") {
            XCTAssertTrue(pickerTypes.contains(skillUT), "Chat document picker must allow .skill packages")
        }

        XCTAssertEqual(AttachmentUploader.resolveDocumentMIMEType(forExtension: "skill"), "application/zip")
        XCTAssertEqual(AttachmentUploader.resolveDocumentMIMEType(forExtension: "ZIP"), "application/zip")
        XCTAssertEqual(AttachmentUploader.resolveDocumentMIMEType(forExtension: "md"), "text/markdown")

        // Verify Info.plist declares imported UTType for `.skill`.
        let infoPlistURL = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("FairyApp/Resources/Info.plist")
        let plistData = try Data(contentsOf: infoPlistURL)
        let plist = try XCTUnwrap(try PropertyListSerialization.propertyList(from: plistData, format: nil) as? [String: Any])
        let imported = try XCTUnwrap(plist["UTImportedTypeDeclarations"] as? [[String: Any]])
        let skillDecl = try XCTUnwrap(imported.first { ($0["UTTypeIdentifier"] as? String) == "com.eloxt.fairy.skill" })
        let conforms = try XCTUnwrap(skillDecl["UTTypeConformsTo"] as? [String])
        XCTAssertTrue(conforms.contains("public.zip-archive"))
        let tags = try XCTUnwrap(skillDecl["UTTypeTagSpecification"] as? [String: Any])
        let exts = try XCTUnwrap(tags["public.filename-extension"] as? [String])
        XCTAssertTrue(exts.contains("skill"))
    }

    @MainActor
    func testSilentBotSkillsUpdatedSSENeverBumpsUnreadOrReordersBots() async throws {
        let suite = "com.fairy.tests.v45skills.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        let tempDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-v45-ios-test-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: tempDir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let now = Date()
        let botA = BotDTO(id: "bot-a", userID: "u-1", name: "Alpha", isDefault: true, unreadCount: 0, createdAt: now, updatedAt: now)
        let botB = BotDTO(id: "bot-b", userID: "u-1", name: "Beta", isDefault: false, unreadCount: 0, createdAt: now.addingTimeInterval(-60), updatedAt: now.addingTimeInterval(-60))
        let botsBody = try FairyJSON.encoder.encode(APIResponse(data: ListBotsResponse(bots: [botA, botB]), error: nil))
        let transport = StubTransport(botsPayload: botsBody)

        let creds = AuthCredentials(
            accessToken: "acc-ios",
            accessExpiresAt: now.addingTimeInterval(3600),
            refreshToken: "ref-ios",
            refreshExpiresAt: now.addingTimeInterval(86400),
            deviceID: "dev-1",
            userID: "u-1"
        )
        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(initial: creds),
            defaults: defaults,
            cacheDirectory: tempDir,
            transport: transport,
            bindAppDelegateHooks: false
        )
        _ = try session.ensureAPIClient()
        await session.refreshBotsAndSections()
        XCTAssertEqual(session.bots.map(\.id), ["bot-a", "bot-b"])
        let requestsBeforeSSE = transport.paths.count

        final class Capture: @unchecked Sendable {
            private let lock = NSLock()
            private var botIDValue: String?
            private var opValue: String?
            var botID: String? {
                get { lock.withLock { botIDValue } }
                set { lock.withLock { botIDValue = newValue } }
            }
            var op: String? {
                get { lock.withLock { opValue } }
                set { lock.withLock { opValue = newValue } }
            }
        }
        let capture = Capture()
        let token = NotificationCenter.default.addObserver(
            forName: Notification.Name("FairyBotSkillsDidUpdate"),
            object: nil,
            queue: nil
        ) { note in
            capture.botID = note.userInfo?["bot_id"] as? String
            capture.op = note.userInfo?["op"] as? String
        }
        defer { NotificationCenter.default.removeObserver(token) }

        let payloadJSON = """
        {"event":"bot_skills_updated","user_id":"u-1","change_seq":88,"timestamp":"2027-01-02T12:00:00Z","data":{"bot_id":"bot-b","skill_id":"sk-9","op":"upsert"}}
        """
        session.handleRawSyncSSEEvent(SSEEvent(id: "88", event: "bot_skills_updated", data: payloadJSON))

        XCTAssertEqual(capture.botID, "bot-b")
        XCTAssertEqual(capture.op, "upsert")
        XCTAssertEqual(session.latestChangeSeq, 88)
        XCTAssertEqual(session.bots.map(\.id), ["bot-a", "bot-b"], "bot_skills_updated must never reorder bots")
        XCTAssertEqual(session.bots.map(\.unreadCount), [0, 0], "bot_skills_updated must never trigger unread dots")
        XCTAssertEqual(transport.paths.count, requestsBeforeSSE, "bot_skills_updated must not trigger sidebar/bot refresh")
    }

    @MainActor
    func testR2DeleteDialogTitleExportCleanupScalarParityAndSharePlist() throws {
        // [P1-1] Bilingual delete dialog title must interpolate skill name with zero leaked placeholders.
        let zhTitle = BotDetailSheet.skillDeleteDialogTitle(skillName: "Meeting Notes", locale: "zh-Hans")
        XCTAssertEqual(zhTitle, "删除技能「Meeting Notes」？")
        XCTAssertFalse(zhTitle.contains("{{"))
        XCTAssertFalse(zhTitle.contains("}}"))

        let enTitle = BotDetailSheet.skillDeleteDialogTitle(skillName: "Meeting Notes", locale: "en")
        XCTAssertEqual(enTitle, #"Delete skill "Meeting Notes"?"#)
        XCTAssertFalse(enTitle.contains("{{"))
        XCTAssertFalse(enTitle.contains("}}"))

        XCTAssertFalse(BotDetailSheet.skillDeleteDialogMessage(locale: "zh-Hans").contains("{{"))
        XCTAssertFalse(BotDetailSheet.skillDeleteDialogMessage(locale: "en").contains("{{"))

        // [P1-2] Export safeName guard + full temp directory idempotent cleanup.
        XCTAssertEqual(
            SkillEditorSheet.resolveExportFilename(payloadFilename: "", fallbackSlug: "weekly-notes"),
            "weekly-notes.zip"
        )
        XCTAssertEqual(
            SkillEditorSheet.resolveExportFilename(payloadFilename: "..", fallbackSlug: ".."),
            "skill.zip"
        )
        XCTAssertEqual(
            SkillEditorSheet.resolveExportFilename(payloadFilename: ".zip", fallbackSlug: ".\u{0000}"),
            "skill.zip"
        )
        XCTAssertEqual(
            SkillEditorSheet.resolveExportFilename(payloadFilename: "../../safe-name.zip", fallbackSlug: "x"),
            "safe-name.zip"
        )

        let payload = SkillExportPayload(data: Data([0x50, 0x4B, 0x03, 0x04]), filename: ".zip")
        let staged = try SkillEditorSheet.stageExportZip(payload: payload, fallbackSlug: "weekly-notes")
        XCTAssertEqual(staged.fileURL.lastPathComponent, "weekly-notes.zip")
        XCTAssertTrue(FileManager.default.fileExists(atPath: staged.directoryURL.path))
        XCTAssertTrue(FileManager.default.fileExists(atPath: staged.fileURL.path))

        var trackedDir: URL? = staged.directoryURL
        SkillEditorSheet.cleanupExportDirectory(&trackedDir)
        XCTAssertNil(trackedDir)
        XCTAssertFalse(FileManager.default.fileExists(atPath: staged.directoryURL.path))
        // Second call is idempotent.
        SkillEditorSheet.cleanupExportDirectory(&trackedDir)
        XCTAssertNil(trackedDir)

        // [P1-3] Unicode scalar length parity with Go utf8.RuneCountInString(strings.TrimSpace(...)).
        let flag = "\u{1F1E8}\u{1F1F3}"
        let sixFlags = String(repeating: flag, count: 6) // 6 graphemes, 12 scalars
        let sixtyFiveFlags = String(repeating: flag, count: 65) // 65 graphemes, 130 scalars

        var draft = IOSSkillEditorDraft(
            name: "  " + String(repeating: "a", count: 128) + "\n",
            description: "  " + sixFlags + "\n",
            content: "\n  " + String(repeating: "x", count: SkillValidationBounds.maxContentLength) + "  \n"
        )
        XCTAssertEqual(draft.nameCount, 128)
        XCTAssertFalse(draft.isNameOverLimit)
        XCTAssertTrue(draft.isNameValid)
        XCTAssertEqual(draft.descriptionCount, 12)
        XCTAssertTrue(draft.isDescriptionValid)
        XCTAssertEqual(draft.contentCount, SkillValidationBounds.maxContentLength)
        XCTAssertTrue(draft.canSubmit)

        draft.name = sixtyFiveFlags
        XCTAssertEqual(draft.nameCount, 130)
        XCTAssertTrue(draft.isNameOverLimit)
        XCTAssertFalse(draft.isNameValid)
        XCTAssertFalse(draft.canSubmit)

        // [P2-5] Verify FairyShare Info.plist declares UTImportedTypeDeclarations for .skill.
        let sharePlistURL = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("FairyShare/Info.plist")
        let shareData = try Data(contentsOf: sharePlistURL)
        let sharePlist = try XCTUnwrap(try PropertyListSerialization.propertyList(from: shareData, format: nil) as? [String: Any])
        let shareImported = try XCTUnwrap(sharePlist["UTImportedTypeDeclarations"] as? [[String: Any]])
        let skillDecl = try XCTUnwrap(shareImported.first { ($0["UTTypeIdentifier"] as? String) == "com.eloxt.fairy.skill" })
        let conforms = try XCTUnwrap(skillDecl["UTTypeConformsTo"] as? [String])
        XCTAssertTrue(conforms.contains("public.zip-archive"))
    }
}
