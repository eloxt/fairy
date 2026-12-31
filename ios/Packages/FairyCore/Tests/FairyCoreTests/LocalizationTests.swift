import Foundation
import Testing
@testable import FairyCore

private actor L10nMockTransport: HTTPTransport {
    typealias Handler = @Sendable (HTTPRequest) async throws -> HTTPResponse
    typealias StreamHandler = @Sendable (HTTPRequest) async throws -> HTTPStreamResponse

    private let handler: Handler
    private let streamHandler: StreamHandler?
    private(set) var recordedRequests: [HTTPRequest] = []
    private(set) var recordedStreamRequests: [HTTPRequest] = []

    init(
        handler: @escaping Handler,
        streamHandler: StreamHandler? = nil
    ) {
        self.handler = handler
        self.streamHandler = streamHandler
    }

    func send(_ request: HTTPRequest) async throws -> HTTPResponse {
        recordedRequests.append(request)
        return try await handler(request)
    }

    func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
        try await send(request)
    }

    func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
        recordedStreamRequests.append(request)
        if let streamHandler {
            return try await streamHandler(request)
        }
        throw FairyAPIError.transportError("unused")
    }
}

@Suite("Localization & Stage 1 Protocol Tests")
struct LocalizationTests {
    private func makeIsolatedDefaults() -> (UserDefaults, String) {
        let suite = "com.fairy.core.l10n.tests.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defaults.removePersistentDomain(forName: suite)
        return (defaults, suite)
    }

    private func makeAuthActor() -> AuthTokenActor {
        let creds = AuthCredentials(
            accessToken: "tok_access",
            accessExpiresAt: Date().addingTimeInterval(3600),
            refreshToken: "tok_refresh",
            refreshExpiresAt: Date().addingTimeInterval(86400),
            deviceID: "dev_1",
            userID: "usr_1"
        )
        return AuthTokenActor(store: InMemoryTokenStore(initial: creds))
    }

    // MARK: - FairyLanguagePreference & FairyLanguageStore

    @Test("FairyLanguageStore resolves system locales (zh*, en, ja), persists raw values, and enforces endonyms")
    func languageStoreResolutionPersistenceAndEndonyms() {
        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let zhHansStore = FairyLanguageStore(defaults: defaults, preferredLanguagesProvider: { ["zh-Hans-CN"] })
        #expect(zhHansStore.preference == .system)
        #expect(zhHansStore.resolvedBundleCode == "zh-Hans")
        #expect(zhHansStore.resolvedAPILocale == "zh-CN")
        #expect(zhHansStore.displayTitle(for: .system) == "跟随系统")
        #expect(zhHansStore.displayTitle(for: .zhCN) == "简体中文")
        #expect(zhHansStore.displayTitle(for: .en) == "English")

        let zhTWStore = FairyLanguageStore(defaults: defaults, preferredLanguagesProvider: { ["zh-Hant-TW"] })
        #expect(zhTWStore.resolvedBundleCode == "zh-Hans")
        #expect(zhTWStore.resolvedAPILocale == "zh-CN")

        let enStore = FairyLanguageStore(defaults: defaults, preferredLanguagesProvider: { ["en-US"] })
        #expect(enStore.resolvedBundleCode == "en")
        #expect(enStore.resolvedAPILocale == "en")
        #expect(enStore.displayTitle(for: .system) == "System")
        #expect(enStore.displayTitle(for: .zhCN) == "简体中文")
        #expect(enStore.displayTitle(for: .en) == "English")

        let jaStore = FairyLanguageStore(defaults: defaults, preferredLanguagesProvider: { ["ja-JP"] })
        #expect(jaStore.resolvedBundleCode == "en")
        #expect(jaStore.resolvedAPILocale == "en")

        // Persistence round-trip
        zhHansStore.preference = .en
        #expect(defaults.string(forKey: FairyLanguageStore.storageKey) == "en")
        #expect(zhHansStore.resolvedBundleCode == "en")
        #expect(zhHansStore.resolvedAPILocale == "en")
        #expect(zhHansStore.effectiveLocale.identifier == "en")

        let reloaded = FairyLanguageStore(defaults: defaults, preferredLanguagesProvider: { ["zh-Hans-CN"] })
        #expect(reloaded.preference == .en)
        #expect(reloaded.resolvedAPILocale == "en")

        reloaded.preference = .zhCN
        #expect(defaults.string(forKey: FairyLanguageStore.storageKey) == "zh-CN")
        #expect(zhHansStore.reload() == .zhCN)
        #expect(zhHansStore.resolvedBundleCode == "zh-Hans")
        #expect(zhHansStore.resolvedAPILocale == "zh-CN")
    }

    @Test("FairyLanguageStore is thread-safe under concurrent reads and writes (TSan)")
    func languageStoreConcurrencySafety() async {
        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let store = FairyLanguageStore(defaults: defaults, preferredLanguagesProvider: { ["en-US"] })
        await withTaskGroup(of: Void.self) { group in
            for idx in 0..<24 {
                group.addTask {
                    let prefs: [FairyLanguagePreference] = [.system, .zhCN, .en]
                    for step in 0..<50 {
                        store.preference = prefs[(idx + step) % prefs.count]
                        _ = store.resolvedBundleCode
                        _ = store.resolvedAPILocale
                        _ = store.effectiveLocale
                        _ = FairyL10n.string("chat.thinking", store: store)
                    }
                }
            }
        }
        #expect(["zh-Hans", "en"].contains(store.resolvedBundleCode))
    }

    // MARK: - FairyL10nCatalog Integrity Gate

    @Test("FairyL10nCatalog enforces 100% key parity, placeholder parity, non-empty values, and zero Han in English")
    func catalogIntegrityAndParityGate() {
        let zhKeys = Set(FairyL10nCatalog.zhHans.keys)
        let enKeys = Set(FairyL10nCatalog.en.keys)
        #expect(zhKeys == enKeys, "Missing or orphan keys: \(zhKeys.symmetricDifference(enKeys))")
        #expect(!zhKeys.isEmpty)

        for key in zhKeys.sorted() {
            let zhVal = FairyL10nCatalog.zhHans[key] ?? ""
            let enVal = FairyL10nCatalog.en[key] ?? ""

            #expect(!zhVal.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty, "Empty zh-Hans value for \(key)")
            #expect(!enVal.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty, "Empty en value for \(key)")

            let zhPlaceholders = FairyL10n.placeholders(in: zhVal)
            let enPlaceholders = FairyL10n.placeholders(in: enVal)
            #expect(
                zhPlaceholders == enPlaceholders,
                "Placeholder mismatch for \(key): zh=\(zhPlaceholders) en=\(enPlaceholders)"
            )

            if !FairyL10nCatalog.endonymKeys.contains(key) {
                #expect(!FairyL10n.containsHan(enVal), "Unexpected Han character in English catalog for \(key): \(enVal)")
            }
        }

        // Named placeholder interpolation
        #expect(FairyL10n.string("chat.input.placeholder", locale: "zh-CN", args: ["name": "Fairy"]) == "发消息给 Fairy…")
        #expect(FairyL10n.string("chat.input.placeholder", locale: "en", args: ["name": "Fairy"]) == "Ask Fairy…")
    }

    // MARK: - FairyErrorLocalizer (All 20 Error Codes + PM-639 Guard)

    @Test("FairyErrorLocalizer maps all 20 FairyErrorCode values in zh-CN and en with zero Chinese leakage in en")
    func allTwentyErrorCodesLocalizedAndNoLeakage() {
        #expect(FairyErrorLocalizer.allErrorCodes.count == 20)

        for code in FairyErrorLocalizer.allErrorCodes {
            let zhMsg = FairyErrorLocalizer.localize(code: code, status: 400, rawMessage: nil, locale: "zh-CN")
            let enMsg = FairyErrorLocalizer.localize(code: code, status: 400, rawMessage: nil, locale: "en")
            #expect(!zhMsg.isEmpty, "Missing zh-CN copy for \(code.rawValue)")
            #expect(!enMsg.isEmpty, "Missing en copy for \(code.rawValue)")
            #expect(!FairyL10n.containsHan(enMsg), "Han leaked in en copy for \(code.rawValue): \(enMsg)")

            // PM-639: Chinese rawMessage from server MUST NEVER leak when UI is English
            let enWithChineseRaw = FairyErrorLocalizer.localize(
                code: code,
                status: 400,
                rawMessage: "服务端中文错误细节",
                locale: "en"
            )
            #expect(!FairyL10n.containsHan(enWithChineseRaw), "Chinese rawMessage leaked for \(code.rawValue): \(enWithChineseRaw)")

            // English rawMessage from server MUST NEVER leak raw English into Chinese UI
            let zhWithEnglishRaw = FairyErrorLocalizer.localize(
                code: code,
                status: 400,
                rawMessage: "raw english backend error",
                locale: "zh-CN"
            )
            #expect(zhWithEnglishRaw != "raw english backend error", "Raw English leaked into zh-CN for \(code.rawValue)")
        }

        // Context-carrying code passes through language-compatible server validation message
        #expect(
            FairyErrorLocalizer.localize(
                code: .validation,
                status: 400,
                rawMessage: "Email address is required.",
                locale: "en"
            ) == "Email address is required."
        )
        #expect(
            FairyErrorLocalizer.localize(
                code: .validation,
                status: 400,
                rawMessage: "邮箱地址不能为空",
                locale: "zh-CN"
            ) == "邮箱地址不能为空"
        )

        // FairyAPIError LocalizedError conformance
        let apiErr = FairyAPIError.httpError(
            statusCode: 403,
            apiError: APIErrorDTO(code: .defaultBotProtected, message: "默认助手不可删除")
        )
        #expect(FairyErrorLocalizer.localize(apiErr, locale: "en") == "The default Fairy assistant cannot be deleted.")
        #expect(FairyErrorLocalizer.localize(apiErr, locale: "zh-CN") == "默认 Fairy 助手不可删除。")
        #expect(!(apiErr.errorDescription ?? "").isEmpty)
    }

    // MARK: - BotAvatarShape (14) & BotAvatarColorID (11)

    @Test("All 14 BotAvatarShape and 11 BotAvatarColorID display names localize cleanly with zero Han in English")
    func avatarShapesAndColorsBilingual() {
        #expect(BotAvatarShape.allCases.count == 14)
        for shape in BotAvatarShape.allCases {
            let zh = shape.displayName(locale: "zh-CN")
            let en = shape.displayName(locale: "en")
            #expect(!zh.isEmpty)
            #expect(!en.isEmpty)
            #expect(!FairyL10n.containsHan(en), "Han leaked in shape \(shape.rawValue): \(en)")
        }
        #expect(BotAvatarShape.blob.displayName(locale: "zh-CN") == "柔豆")
        #expect(BotAvatarShape.blob.displayName(locale: "en") == "Bean")
        #expect(BotAvatarShape.clover.displayName(locale: "zh-CN") == "四叶草")
        #expect(BotAvatarShape.clover.displayName(locale: "en") == "Clover")

        #expect(BotAvatarColorID.allCases.count == 11)
        for color in BotAvatarColorID.allCases {
            let zh = color.displayName(locale: "zh-CN")
            let en = color.displayName(locale: "en")
            #expect(!zh.isEmpty)
            #expect(!en.isEmpty)
            #expect(!FairyL10n.containsHan(en), "Han leaked in color \(color.rawValue): \(en)")
        }
    }

    // MARK: - FairyToolLocalizer & ApprovalActionCoordinator

    @Test("FairyToolLocalizer renders structured titles, badges, field labels, destructive verbs, and traces without Han in en")
    func toolLocalizerStructuredRendering() {
        let approval = ToolApprovalDTO(
            id: "appr_1",
            botID: "bot_1",
            messageID: "msg_1",
            sourceKey: "client_tools",
            serviceLabel: "本机工具",
            toolName: "shell_exec",
            humanTitle: "执行本机命令（删除目录）",
            riskLevel: .destructive,
            status: .pending,
            uiMeta: ["operation_kind": .string("delete")]
        )

        #expect(FairyToolLocalizer.title(for: approval, locale: "en") == "Run local command")
        #expect(FairyToolLocalizer.title(for: approval, locale: "zh-CN") == "执行本机命令")
        #expect(FairyToolLocalizer.sourceBadge(for: approval, locale: "en") == "Local Tools")
        #expect(FairyToolLocalizer.sourceBadge(for: approval, locale: "zh-CN") == "本机工具")
        #expect(FairyToolLocalizer.confirmButtonTitle(for: approval, locale: "en") == "Confirm Delete")
        #expect(FairyToolLocalizer.confirmButtonTitle(for: approval, locale: "zh-CN") == "确认删除")

        #expect(FairyToolLocalizer.fieldLabel(for: "target_rel_path", locale: "en") == "Target file")
        #expect(FairyToolLocalizer.fieldLabel(for: "目标文件", locale: "en") == "Target file")
        #expect(FairyToolLocalizer.fieldLabel(for: "working_directory", locale: "en") == "Working directory")
        #expect(FairyToolLocalizer.fieldLabel(for: "command", locale: "zh-CN") == "执行命令")

        let trace = ToolTraceDTO(
            callID: "c1",
            toolName: "file_edit",
            sourceKey: "client_tools",
            riskLevel: "write",
            capsuleMode: nil,
            runningLabel: nil,
            actionLabel: nil,
            stepIndex: 1,
            succeeded: true,
            summary: "已修改文件",
            durationMs: 420,
            exitCode: 0,
            linesAdded: 12,
            linesRemoved: 3,
            diffPreview: nil,
            outputPreview: nil,
            outputTruncated: nil,
            revealPath: nil,
            citations: nil
        )
        let enTrace = FairyToolLocalizer.traceSummary(for: trace, locale: "en")
        #expect(enTrace.contains("Edit file"))
        #expect(enTrace.contains("+12 / -3 lines"))
        #expect(!FairyL10n.containsHan(enTrace))
    }

    @Test("FairyToolLocalizer strips mcp_<hex>_ prefixes and humanizes external tool names and camelCase field labels")
    func toolLocalizerFormatsExternalMCPNamesAndFieldLabels() {
        #expect(
            FairyToolLocalizer.formatExternalToolName("mcp_42b92d0d_buddy-cangdan_manifest_send_route")
                == "Buddy Cangdan · Manifest Send Route"
        )
        #expect(
            FairyToolLocalizer.formatExternalToolName("mcp_9f00aa11_send_email")
                == "Send Email"
        )
        #expect(
            !FairyToolLocalizer.formatExternalToolName("mcp_42b92d0d_buddy-cangdan_manifest_send_route").contains("42b92d0d")
        )

        let mcpApproval = ToolApprovalDTO(
            id: "appr_mcp_1",
            botID: "bot_1",
            messageID: "msg_1",
            sourceKey: "mcp:42b92d0d",
            serviceLabel: "buddy-cangdan",
            toolName: "mcp_42b92d0d_buddy-cangdan_manifest_send_route",
            humanTitle: "",
            riskLevel: .write,
            status: .pending
        )
        let enTitle = FairyToolLocalizer.title(for: mcpApproval, locale: "en")
        #expect(enTitle.contains("Buddy Cangdan · Manifest Send Route"))
        #expect(!enTitle.contains("mcp_42b92d0d"))
        #expect(!FairyL10n.containsHan(enTitle))

        let zhTitle = FairyToolLocalizer.title(for: mcpApproval, locale: "zh-CN")
        #expect(zhTitle.contains("Buddy Cangdan · Manifest Send Route"))
        #expect(!zhTitle.contains("mcp_42b92d0d"))

        let rawHumanTitleApproval = ToolApprovalDTO(
            id: "appr_mcp_2",
            botID: "bot_1",
            messageID: "msg_2",
            sourceKey: "mcp:42b92d0d",
            serviceLabel: "mcp_42b92d0d_buddy-cangdan",
            toolName: "mcp_42b92d0d_buddy-cangdan_manifest_send_route",
            humanTitle: "mcp_42b92d0d_buddy-cangdan_manifest_send_route",
            riskLevel: .write,
            status: .pending
        )
        #expect(FairyToolLocalizer.title(for: rawHumanTitleApproval, locale: "en") == "Buddy Cangdan · Manifest Send Route")
        #expect(FairyToolLocalizer.sourceBadge(for: rawHumanTitleApproval, locale: "en") == "Buddy Cangdan")

        #expect(FairyToolLocalizer.fieldLabel(for: "DocumentText", locale: "en") == "Document Text")
        #expect(FairyToolLocalizer.fieldLabel(for: "ProductCode", locale: "en") == "Product Code")
        #expect(FairyToolLocalizer.fieldLabel(for: "shipping_port", locale: "en") == "Shipping Port")
    }

    @Test("FairyToolLocalizer strips embedded/trailing-less MCP hex hashes without stripping 6-letter English words")
    func toolLocalizerMcpHexEdgeCases() {
        // Embedded mcp_<hex>_ inside humanTitle (English & Chinese, with or without leading space)
        let embeddedEn = ToolApprovalDTO(
            id: "appr_emb_1",
            botID: "bot_1",
            messageID: "msg_1",
            sourceKey: "mcp:42b92d0d",
            serviceLabel: "buddy-cangdan",
            toolName: "mcp_42b92d0d_buddy-cangdan_manifest_send_route",
            humanTitle: "Run mcp_42b92d0d_buddy-cangdan_manifest_send_route now",
            riskLevel: .write,
            status: .pending
        )
        #expect(FairyToolLocalizer.title(for: embeddedEn, locale: "en") == "Run Buddy Cangdan · Manifest Send Route now")

        let embeddedZh = ToolApprovalDTO(
            id: "appr_emb_2",
            botID: "bot_1",
            messageID: "msg_2",
            sourceKey: "mcp:42b92d0d",
            serviceLabel: "buddy-cangdan",
            toolName: "mcp_42b92d0d_send_email",
            humanTitle: "调用mcp_42b92d0d_send_email",
            riskLevel: .write,
            status: .pending
        )
        let zhEmbeddedTitle = FairyToolLocalizer.title(for: embeddedZh, locale: "zh-CN")
        #expect(zhEmbeddedTitle.contains("Send Email"))
        #expect(!zhEmbeddedTitle.contains("42b92d0d"))

        // Trailing-less mcp_<hex>_ never leaks raw hex hash
        #expect(FairyToolLocalizer.formatExternalToolName("mcp_42b92d0d_") == "")
        let trailingLessApproval = ToolApprovalDTO(
            id: "appr_trail",
            botID: "bot_1",
            messageID: "msg_3",
            sourceKey: "mcp:42b92d0d",
            serviceLabel: "mcp_42b92d0d_",
            toolName: "mcp_42b92d0d_",
            humanTitle: "mcp_42b92d0d_",
            riskLevel: .write,
            status: .pending
        )
        let fallbackTitle = FairyToolLocalizer.title(for: trailingLessApproval, locale: "en")
        #expect(!fallbackTitle.contains("42b92d0d"))
        #expect(!fallbackTitle.isEmpty)
        let fallbackBadge = FairyToolLocalizer.sourceBadge(for: trailingLessApproval, locale: "en")
        #expect(fallbackBadge == "External Extension")

        // Tightened hex matching: pure 6-letter English words (facade, decade, coffee) are NOT stripped
        #expect(FairyToolLocalizer.formatExternalToolName("mcp_facade_open") == "MCP Facade Open")
        #expect(FairyToolLocalizer.formatExternalToolName("mcp_decade_sync") == "MCP Decade Sync")
        #expect(FairyToolLocalizer.formatExternalToolName("mcp_coffee_brew") == "MCP Coffee Brew")

        // 6-char hex containing a digit and >=8-char pure-letter hex ARE stripped
        #expect(FairyToolLocalizer.formatExternalToolName("mcp_9f00aa_send_email") == "Send Email")
        #expect(FairyToolLocalizer.formatExternalToolName("mcp_deadbeef_send_email") == "Send Email")
    }

    @Test("ApprovalActionCoordinator produces bilingual fallback reminders with unified Allow/Cancel verbs")
    func approvalActionCoordinatorBilingualReminders() async throws {
        let auth = makeAuthActor()
        let transport = L10nMockTransport { _ in
            HTTPResponse(statusCode: 503, body: Data())
        }
        let client = try FairyAPIClient(baseURLString: "https://fairy.eloxt.cn", transport: transport, authActor: auth)

        let enCoord = ApprovalActionCoordinator(apiClient: client, localeProvider: { "en" })
        let enOutcome = await enCoord.handleAction(.cancel, approvalID: "appr_9", botID: "bot_1")
        if case .needsLocalReminder(let title, let body, _, _, let reason) = enOutcome {
            #expect(reason == .networkOrServerError)
            #expect(title == "Approval Not Delivered")
            #expect(body.contains("\"Cancel\""))
            #expect(!FairyL10n.containsHan(title))
            #expect(!FairyL10n.containsHan(body))
        } else {
            Issue.record("Expected .needsLocalReminder in en, got \(enOutcome)")
        }

        let zhCoord = ApprovalActionCoordinator(apiClient: client, localeProvider: { "zh-CN" })
        let zhOutcome = await zhCoord.handleAction(.cancel, approvalID: "appr_9", botID: "bot_1")
        if case .needsLocalReminder(let title, let body, _, _, _) = zhOutcome {
            #expect(title == "审批操作未送达")
            #expect(body.contains("「取消」"))
        } else {
            Issue.record("Expected .needsLocalReminder in zh-CN, got \(zhOutcome)")
        }
    }

    // MARK: - Protocol DTOs & FairyAPIClient Extensions

    @Test("ConnectorAppDTO, BotConnectorItemDTO, ToolApprovalDTO, and Push DTOs decode both legacy and V2.20/V3.2 fields")
    func protocolDTOBackwardAndForwardCompatibility() throws {
        // Legacy ConnectorAppDTO without icon_url/icon_updated_at
        let legacyConnectorJSON = """
        {
          "app_id": "app_1",
          "source_key": "oauth:notion",
          "name": "Notion",
          "description": "Docs",
          "icon": "doc",
          "color": "#000000",
          "allow_private_ip": false,
          "force_read_only": false,
          "status": "connected",
          "tool_count": 4
        }
        """
        let legacyApp = try FairyJSON.decoder.decode(ConnectorAppDTO.self, from: Data(legacyConnectorJSON.utf8))
        #expect(legacyApp.iconURL == nil)
        #expect(legacyApp.iconUpdatedAt == nil)

        // New V2.20 ConnectorAppDTO with icon_url & icon_updated_at
        let newConnectorJSON = """
        {
          "app_id": "app_2",
          "source_key": "oauth:linear",
          "name": "Linear",
          "description": "Issues",
          "icon": "bolt",
          "color": "#5E6AD2",
          "icon_url": "/v1/connectors/oauth-apps/app_2/icon?v=1735540000",
          "icon_updated_at": "2026-12-30T00:00:00Z",
          "allow_private_ip": false,
          "force_read_only": true,
          "status": "connected",
          "tool_count": 8
        }
        """
        let newApp = try FairyJSON.decoder.decode(ConnectorAppDTO.self, from: Data(newConnectorJSON.utf8))
        #expect(newApp.iconURL == "/v1/connectors/oauth-apps/app_2/icon?v=1735540000")
        #expect(newApp.iconUpdatedAt == "2026-12-30T00:00:00Z")

        // BotConnectorItemDTO with icon_url
        let botConnJSON = """
        {
          "source_key": "oauth:linear",
          "kind": "oauth",
          "display_name": "Linear",
          "icon_url": "/v1/connectors/oauth-apps/app_2/icon?v=2",
          "icon_updated_at": "2026-12-30T01:00:00Z",
          "is_enabled": true
        }
        """
        let botConn = try FairyJSON.decoder.decode(BotConnectorItemDTO.self, from: Data(botConnJSON.utf8))
        #expect(botConn.iconURL == "/v1/connectors/oauth-apps/app_2/icon?v=2")
        #expect(botConn.iconUpdatedAt == "2026-12-30T01:00:00Z")

        // ToolApprovalDTO resolvedConnectorIconURL direct vs uiMeta fallback
        let approvalFromMeta = ToolApprovalDTO(
            id: "a1",
            botID: "b1",
            messageID: "m1",
            toolName: "linear_create",
            humanTitle: "Create issue",
            status: .pending,
            uiMeta: ["connector_icon_url": .string("/v1/connectors/oauth-apps/app_2/icon?v=3")]
        )
        #expect(approvalFromMeta.resolvedConnectorIconURL == "/v1/connectors/oauth-apps/app_2/icon?v=3")

        // RegisterPushTokenRequest & PushTokenStatusResponse locale field
        let pushReq = RegisterPushTokenRequest(pushToken: "deadbeef", timezone: "Asia/Shanghai", locale: "en")
        let encoded = try FairyJSON.encoder.encode(pushReq)
        let dict = try JSONSerialization.jsonObject(with: encoded) as? [String: Any]
        #expect(dict?["locale"] as? String == "en")

        let pushRespJSON = #"{"ok":true,"quiet_hours_enabled":false,"quiet_start_hour":23,"quiet_end_hour":8,"timezone":"Asia/Shanghai","locale":"en"}"#
        let pushResp = try FairyJSON.decoder.decode(PushTokenStatusResponse.self, from: Data(pushRespJSON.utf8))
        #expect(pushResp.locale == "en")
    }

    @Test("FairyAPIClient sends dynamic Accept-Language on HTTP and SSE, fetches connector icons with 304 ETag, and restores cold memories")
    func apiClientAcceptLanguageIconFetchAndRestoreMemory() async throws {
        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let langStore = FairyLanguageStore(defaults: defaults, preferredLanguagesProvider: { ["zh-Hans-CN"] })
        langStore.preference = .zhCN

        let auth = makeAuthActor()
        let transport = L10nMockTransport(
            handler: { req in
                if req.url.path == "/v1/connectors/oauth-apps/app_2/icon" {
                    if req.headers["If-None-Match"] == "\"etag-v1\"" {
                        return HTTPResponse(statusCode: 304, headers: ["ETag": "\"etag-v1\""], body: Data())
                    }
                    return HTTPResponse(
                        statusCode: 200,
                        headers: ["Content-Type": "image/png", "ETag": "\"etag-v1\""],
                        body: Data([0x89, 0x50, 0x4E, 0x47])
                    )
                }
                if req.url.path == "/v1/memories/mem_1" {
                    let memJSON = """
                    {
                      "data": {
                        "id": "mem_1",
                        "user_id": "usr_1",
                        "scope": "global",
                        "tier": "hot",
                        "status": "active",
                        "content": "Restored memory",
                        "source": "manual",
                        "is_pinned": false,
                        "version": 3,
                        "content_hash": "abc",
                        "token_estimate": 10,
                        "created_at": "2026-12-30T00:00:00Z",
                        "updated_at": "2026-12-30T00:00:00Z"
                      }
                    }
                    """
                    return HTTPResponse(statusCode: 200, body: Data(memJSON.utf8))
                }
                return HTTPResponse(statusCode: 200, body: Data(#"{"data":{"bots":[],"sections":[]}}"#.utf8))
            },
            streamHandler: { _ in
                let stream = AsyncThrowingStream<Data, Error> { $0.finish() }
                return HTTPStreamResponse(statusCode: 200, headers: ["Content-Type": "text/event-stream"], chunks: stream)
            }
        )

        let client = try FairyAPIClient(
            baseURLString: "https://fairy.eloxt.cn",
            transport: transport,
            authActor: auth,
            languageProvider: { langStore.resolvedAPILocale }
        )

        // 1. Initial zh-CN request + icon 200
        let icon200 = try await client.fetchConnectorIcon(urlPath: "/v1/connectors/oauth-apps/app_2/icon?v=123")
        #expect(icon200.statusCode == 200)
        #expect(icon200.etag == "\"etag-v1\"")
        #expect(icon200.data == Data([0x89, 0x50, 0x4E, 0x47]))

        // 2. Hot switch language to English -> next HTTP & SSE requests immediately carry Accept-Language: en
        langStore.preference = .en

        let icon304 = try await client.fetchConnectorIcon(
            urlPath: "/v1/connectors/oauth-apps/app_2/icon?v=123",
            etag: "\"etag-v1\""
        )
        #expect(icon304.statusCode == 304)
        #expect(icon304.data.isEmpty)

        // Reject unsafe connector icon URLs (absolute URL / traversal / outside /v1/connectors/)
        await #expect(throws: FairyAPIError.self) {
            _ = try await client.fetchConnectorIcon(urlPath: "https://evil.example.com/icon.png")
        }
        await #expect(throws: FairyAPIError.self) {
            _ = try await client.fetchConnectorIcon(urlPath: "/v1/connectors/../../etc/passwd")
        }

        // 3. restoreMemory sends PATCH with tier: "hot" & version
        let restored = try await client.restoreMemory(id: "mem_1", version: 2)
        #expect(restored.tier == .hot)

        // 4. SSE stream carries Accept-Language: en
        let sseStream = try await client.streamSyncEvents()
        for try await _ in sseStream {}

        let reqs = await transport.recordedRequests
        #expect(reqs.count == 3)
        #expect(reqs[0].headers[FairyAPIClient.acceptLanguageHeader] == "zh-CN")
        #expect(reqs[0].url.query == "v=123")
        #expect(reqs[1].headers[FairyAPIClient.acceptLanguageHeader] == "en")
        #expect(reqs[1].headers["If-None-Match"] == "\"etag-v1\"")
        #expect(reqs[2].method == "PATCH")
        #expect(reqs[2].headers[FairyAPIClient.acceptLanguageHeader] == "en")
        if let body = reqs[2].body,
           let json = try JSONSerialization.jsonObject(with: body) as? [String: Any] {
            #expect(json["tier"] as? String == "hot")
            #expect(json["version"] as? Int == 2)
        } else {
            Issue.record("Expected JSON body for restoreMemory")
        }

        let streamReqs = await transport.recordedStreamRequests
        #expect(streamReqs.count == 1)
        #expect(streamReqs[0].headers[FairyAPIClient.acceptLanguageHeader] == "en")
    }
}
