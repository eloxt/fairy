import Foundation

/// Pure Swift 6 Fairy API client covering all M1/M2/M3 user endpoints (strictly zero `/v1/admin/*` routes).
public final class FairyAPIClient: Sendable {
    public static let clientPlatformHeader = "X-Fairy-Client-Platform"
    public static let timezoneHeader = "X-Fairy-Timezone"
    public static let acceptLanguageHeader = "Accept-Language"
    public static let clientPlatformValue = "ios"

    public let baseURL: URL
    public let transport: any HTTPTransport
    public let authActor: AuthTokenActor
    public let timezoneIdentifier: String
    public let clientPlatform: DevicePlatform
    private let languageProvider: @Sendable () -> String

    public init(
        baseURLString: String,
        transport: any HTTPTransport = URLSessionHTTPTransport(),
        authActor: AuthTokenActor,
        timezoneIdentifier: String = TimeZone.current.identifier,
        languageProvider: @escaping @Sendable () -> String = { FairyLanguageStore.shared.resolvedAPILocale },
        clientPlatform: DevicePlatform = .ios,
        allowInsecureRemoteHTTP: Bool = false
    ) throws {
        self.baseURL = try ServerURLValidator.validateAndNormalize(
            baseURLString,
            allowInsecureRemoteHTTP: allowInsecureRemoteHTTP
        )
        self.transport = transport
        self.authActor = authActor
        self.timezoneIdentifier = timezoneIdentifier
        self.clientPlatform = clientPlatform
        self.languageProvider = languageProvider
    }

    /// Configures `authActor`'s refresh handler to call this client's `POST /v1/auth/refresh` endpoint.
    public func installDefaultRefreshHandler() async {
        let baseURL = self.baseURL
        let transport = self.transport
        let tz = self.timezoneIdentifier
        let platform = self.clientPlatform
        let languageProvider = self.languageProvider
        await authActor.setRefreshHandler { refreshToken, deviceID in
            let url = try Self.makeEndpointURL(baseURL: baseURL, path: "/v1/auth/refresh")
            let body = try FairyJSON.encoder.encode(
                RefreshRequest(refreshToken: refreshToken, deviceID: deviceID, platform: platform)
            )
            let req = HTTPRequest(
                method: "POST",
                url: url,
                headers: [
                    "Content-Type": "application/json",
                    "Accept": "application/json",
                    Self.acceptLanguageHeader: FairyLanguagePreference.normalizeAPILocale(languageProvider()),
                    Self.clientPlatformHeader: platform.rawValue,
                    Self.timezoneHeader: tz,
                ],
                body: body
            )
            let resp = try await transport.send(req)
            let authResp: AuthResponse = try Self.decodeEnvelope(resp)
            return AuthCredentials(
                accessToken: authResp.accessToken,
                accessExpiresAt: authResp.accessExpiresAt,
                refreshToken: authResp.refreshToken,
                refreshExpiresAt: authResp.refreshExpiresAt,
                deviceID: deviceID,
                userID: authResp.user.id
            )
        }
    }

    // MARK: - Auth

    public func login(_ request: LoginRequest) async throws -> AuthResponse {
        let resp: AuthResponse = try await requestJSON(
            method: "POST",
            path: "/v1/auth/login",
            body: request,
            authenticated: false
        )
        let deviceID = request.deviceID ?? UUID().uuidString
        try await authActor.updateCredentials(
            AuthCredentials(
                accessToken: resp.accessToken,
                accessExpiresAt: resp.accessExpiresAt,
                refreshToken: resp.refreshToken,
                refreshExpiresAt: resp.refreshExpiresAt,
                deviceID: deviceID,
                userID: resp.user.id
            )
        )
        return resp
    }

    public func register(_ request: RegisterRequest) async throws -> RegisterResponse {
        try await requestJSON(method: "POST", path: "/v1/auth/register", body: request, authenticated: false)
    }

    public func getMe() async throws -> MeResponse {
        try await requestJSON(method: "GET", path: "/v1/auth/me", authenticated: true)
    }

    public func changePassword(_ request: ChangePasswordRequest) async throws -> ChangePasswordResponse {
        try await requestJSON(method: "POST", path: "/v1/auth/change-password", body: request, authenticated: true)
    }

    public func resetPassword(_ request: ResetPasswordRequest) async throws -> OKResponse {
        try await requestJSON(method: "POST", path: "/v1/auth/reset-password", body: request, authenticated: false)
    }

    /// Best-effort clears push token first (`DELETE /v1/devices/push-token`), then calls `POST /v1/auth/logout`,
    /// and unconditionally wipes local credentials even if the server request fails or is offline.
    public func logout(pushToken: String? = nil) async throws {
        let creds = try? await authActor.currentCredentials()
        if clientPlatform == .ios || pushToken != nil {
            _ = try? await deletePushToken(DeletePushTokenRequest(platform: .ios, pushToken: pushToken))
        }
        let req = LogoutRequest(refreshToken: creds?.refreshToken, allDevices: false)
        do {
            let _: OKResponse = try await requestJSON(method: "POST", path: "/v1/auth/logout", body: req, authenticated: true)
        } catch {
            await authActor.clearCredentials()
            throw error
        }
        await authActor.clearCredentials()
    }

    public func logoutAll(pushToken: String? = nil) async throws {
        if clientPlatform == .ios || pushToken != nil {
            _ = try? await deletePushToken(DeletePushTokenRequest(platform: .ios, pushToken: pushToken))
        }
        do {
            let _: OKResponse = try await requestJSON(method: "POST", path: "/v1/auth/logout-all", authenticated: true)
        } catch {
            await authActor.clearCredentials()
            throw error
        }
        await authActor.clearCredentials()
    }

    // MARK: - User Avatar

    public func uploadMyAvatar(imageData: Data, contentType: String) async throws -> UserDTO {
        let endpointURL = try Self.makeEndpointURL(baseURL: baseURL, path: "/v1/me/avatar")
        let response = try await executeWithAuthRetry(authenticated: true) { token in
            var headers = self.baseHeaders(accessToken: token, accept: "application/json")
            headers["Content-Type"] = contentType
            let req = HTTPRequest(method: "PUT", url: endpointURL, headers: headers, body: imageData, timeoutInterval: 60)
            return try await self.transport.send(req)
        }
        return try Self.decodeEnvelope(response)
    }

    public func uploadMyAvatar(
        fileURL: URL,
        filename: String,
        mimeType: String,
        usePOST: Bool = false
    ) async throws -> UserDTO {
        let boundary = "FairyBoundary-\(UUID().uuidString.replacingOccurrences(of: "-", with: ""))"
        let tempMultipartURL = try Self.buildMultipartFile(
            sourceFileURL: fileURL,
            fieldName: "avatar",
            filename: filename,
            mimeType: mimeType,
            boundary: boundary
        )
        defer { try? FileManager.default.removeItem(at: tempMultipartURL) }

        let endpointURL = try Self.makeEndpointURL(baseURL: baseURL, path: "/v1/me/avatar")
        let method = usePOST ? "POST" : "PUT"
        let response = try await executeWithAuthRetry(authenticated: true) { token in
            var headers = self.baseHeaders(accessToken: token, accept: "application/json")
            headers["Content-Type"] = "multipart/form-data; boundary=\(boundary)"
            let req = HTTPRequest(method: method, url: endpointURL, headers: headers, timeoutInterval: 60)
            return try await self.transport.upload(req, fromFile: tempMultipartURL)
        }
        return try Self.decodeEnvelope(response)
    }

    public func getMyAvatar(ifNoneMatch: String? = nil) async throws -> BinaryHTTPPayload {
        try await requestBinary(path: "/v1/me/avatar", ifNoneMatch: ifNoneMatch, authenticated: true)
    }

    public func deleteMyAvatar() async throws -> UserDTO {
        try await requestJSON(method: "DELETE", path: "/v1/me/avatar", authenticated: true)
    }

    public func getUserAvatar(userID: String, ifNoneMatch: String? = nil) async throws -> BinaryHTTPPayload {
        try await requestBinary(
            path: "/v1/users/\(try escapePathSegment(userID))/avatar",
            ifNoneMatch: ifNoneMatch,
            authenticated: true
        )
    }

    // MARK: - Bots & Sections

    public func listBots(query: String? = nil) async throws -> ListBotsResponse {
        var items: [URLQueryItem] = []
        if let query, !query.isEmpty {
            items.append(URLQueryItem(name: "q", value: query))
        }
        return try await requestJSON(method: "GET", path: "/v1/bots", queryItems: items, authenticated: true)
    }

    public func getBot(id: String) async throws -> BotDTO {
        try await requestJSON(method: "GET", path: "/v1/bots/\(try escapePathSegment(id))", authenticated: true)
    }

    public func createBot(_ request: CreateBotRequest) async throws -> BotDTO {
        try await requestJSON(method: "POST", path: "/v1/bots", body: request, authenticated: true)
    }

    public func updateBot(id: String, _ request: UpdateBotRequest) async throws -> BotDTO {
        try await requestJSON(method: "PATCH", path: "/v1/bots/\(try escapePathSegment(id))", body: request, authenticated: true)
    }

    public func deleteBot(id: String) async throws -> DeletedResponse {
        try await requestJSON(method: "DELETE", path: "/v1/bots/\(try escapePathSegment(id))", authenticated: true)
    }

    public func markBotRead(id: String, lastReadSeq: Int64) async throws -> BotDTO {
        try await requestJSON(
            method: "POST",
            path: "/v1/bots/\(try escapePathSegment(id))/read",
            body: MarkBotReadRequest(lastReadSeq: lastReadSeq),
            authenticated: true
        )
    }

    public func organizeBot(id: String, _ request: OrganizeBotRequest) async throws -> OrganizeBotResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/bots/\(try escapePathSegment(id))/organize",
            body: request,
            authenticated: true
        )
    }

    public func listBotSections() async throws -> ListBotSectionsResponse {
        try await requestJSON(method: "GET", path: "/v1/bot-sections", authenticated: true)
    }

    public func createBotSection(name: String) async throws -> BotSectionDTO {
        try await requestJSON(
            method: "POST",
            path: "/v1/bot-sections",
            body: CreateBotSectionRequest(name: name),
            authenticated: true
        )
    }

    public func updateBotSection(id: String, _ request: UpdateBotSectionRequest) async throws -> BotSectionDTO {
        try await requestJSON(
            method: "PATCH",
            path: "/v1/bot-sections/\(try escapePathSegment(id))",
            body: request,
            authenticated: true
        )
    }

    public func deleteBotSection(id: String) async throws -> DeleteBotSectionResponse {
        try await requestJSON(method: "DELETE", path: "/v1/bot-sections/\(try escapePathSegment(id))", authenticated: true)
    }

    public func reorderBotSections(sectionIDs: [String]) async throws -> ListBotSectionsResponse {
        try await requestJSON(
            method: "PUT",
            path: "/v1/bot-sections/reorder",
            body: ReorderBotSectionsRequest(sectionIDs: sectionIDs),
            authenticated: true
        )
    }

    // MARK: - Chat & Search

    public func sendMessage(botID: String, _ request: SendMessageRequest) async throws -> SendMessageResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/bots/\(try escapePathSegment(botID))/messages",
            body: request,
            authenticated: true
        )
    }

    public func listMessages(
        botID: String,
        beforeSeq: Int64? = nil,
        afterSeq: Int64? = nil,
        aroundSeq: Int64? = nil,
        limit: Int? = nil
    ) async throws -> ListMessagesResponse {
        var query: [URLQueryItem] = []
        if let beforeSeq { query.append(URLQueryItem(name: "before_seq", value: String(beforeSeq))) }
        if let afterSeq { query.append(URLQueryItem(name: "after_seq", value: String(afterSeq))) }
        if let aroundSeq { query.append(URLQueryItem(name: "around_seq", value: String(aroundSeq))) }
        if let limit { query.append(URLQueryItem(name: "limit", value: String(limit))) }
        return try await requestJSON(
            method: "GET",
            path: "/v1/bots/\(try escapePathSegment(botID))/messages",
            queryItems: query,
            authenticated: true
        )
    }

    public func retryMessage(botID: String, messageID: String) async throws -> SendMessageResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/bots/\(try escapePathSegment(botID))/messages/\(try escapePathSegment(messageID))/retry",
            authenticated: true
        )
    }

    public func stopRun(runID: String) async throws -> StopRunResponse {
        try await requestJSON(method: "POST", path: "/v1/runs/\(try escapePathSegment(runID))/stop", authenticated: true)
    }

    public func searchMessages(query: String, botID: String? = nil, limit: Int? = nil) async throws -> SearchMessagesResponse {
        var items = [URLQueryItem(name: "q", value: query)]
        if let botID { items.append(URLQueryItem(name: "bot_id", value: botID)) }
        if let limit { items.append(URLQueryItem(name: "limit", value: String(limit))) }
        return try await requestJSON(method: "GET", path: "/v1/search/messages", queryItems: items, authenticated: true)
    }

    public func streamRun(runID: String, lastEventID: String? = nil) async throws -> AsyncThrowingStream<SSEEvent, Error> {
        try await openSSEStream(path: "/v1/runs/\(try escapePathSegment(runID))/stream", lastEventID: lastEventID)
    }

    // MARK: - Sync

    public func syncBootstrap() async throws -> SyncBootstrapResponse {
        try await requestJSON(method: "GET", path: "/v1/sync/bootstrap", authenticated: true)
    }

    public func syncChanges(sinceSeq: Int64, limit: Int? = nil) async throws -> SyncChangesResponse {
        var items = [URLQueryItem(name: "since_seq", value: String(sinceSeq))]
        if let limit { items.append(URLQueryItem(name: "limit", value: String(limit))) }
        return try await requestJSON(method: "GET", path: "/v1/sync/changes", queryItems: items, authenticated: true)
    }

    public func streamSyncEvents(lastEventID: String? = nil) async throws -> AsyncThrowingStream<SSEEvent, Error> {
        try await openSSEStream(path: "/v1/sync/events", lastEventID: lastEventID)
    }

    // MARK: - Attachments (Streaming Multipart to Temporary File)

    /// Streams multipart/form-data to a temporary file on disk in 64 KiB chunks and uploads via `transport.upload(_:fromFile:)`,
    /// avoiding loading the entire attachment file into RAM.
    public func uploadAttachment(
        botID: String,
        fileURL: URL,
        filename: String,
        mimeType: String
    ) async throws -> AttachmentDTO {
        let boundary = "FairyBoundary-\(UUID().uuidString.replacingOccurrences(of: "-", with: ""))"
        let tempMultipartURL = try Self.buildMultipartFile(
            sourceFileURL: fileURL,
            fieldName: "file",
            filename: filename,
            mimeType: mimeType,
            boundary: boundary
        )
        defer { try? FileManager.default.removeItem(at: tempMultipartURL) }

        let endpointURL = try Self.makeEndpointURL(
            baseURL: baseURL,
            path: "/v1/bots/\(try escapePathSegment(botID))/attachments"
        )
        let response = try await executeWithAuthRetry(authenticated: true) { token in
            var headers = self.baseHeaders(accessToken: token, accept: "application/json")
            headers["Content-Type"] = "multipart/form-data; boundary=\(boundary)"
            let req = HTTPRequest(method: "POST", url: endpointURL, headers: headers, timeoutInterval: 120)
            return try await self.transport.upload(req, fromFile: tempMultipartURL)
        }
        return try Self.decodeEnvelope(response)
    }

    public func downloadAttachmentContent(id: String, ifNoneMatch: String? = nil) async throws -> BinaryHTTPPayload {
        try await requestBinary(
            path: "/v1/attachments/\(try escapePathSegment(id))/content",
            ifNoneMatch: ifNoneMatch,
            authenticated: true
        )
    }

    public func downloadAttachmentThumbnail(id: String, ifNoneMatch: String? = nil) async throws -> BinaryHTTPPayload {
        try await requestBinary(
            path: "/v1/attachments/\(try escapePathSegment(id))/thumbnail",
            ifNoneMatch: ifNoneMatch,
            authenticated: true
        )
    }

    public func deleteAttachment(id: String) async throws -> OKResponse {
        try await requestJSON(method: "DELETE", path: "/v1/attachments/\(try escapePathSegment(id))", authenticated: true)
    }

    // MARK: - Approvals & Questions

    public func listBotApprovals(botID: String, status: ToolApprovalStatus? = nil) async throws -> ListBotApprovalsResponse {
        var items: [URLQueryItem] = []
        if let status { items.append(URLQueryItem(name: "status", value: status.rawValue)) }
        return try await requestJSON(
            method: "GET",
            path: "/v1/bots/\(try escapePathSegment(botID))/approvals",
            queryItems: items,
            authenticated: true
        )
    }

    public func approveToolApproval(
        id: String,
        request: ApproveToolApprovalRequest = ApproveToolApprovalRequest()
    ) async throws -> ApprovalDecisionResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/approvals/\(try escapePathSegment(id))/approve",
            body: request,
            authenticated: true
        )
    }

    public func cancelToolApproval(id: String) async throws -> ApprovalDecisionResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/approvals/\(try escapePathSegment(id))/cancel",
            authenticated: true
        )
    }

    public func stopToolApproval(id: String) async throws -> ApprovalDecisionResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/approvals/\(try escapePathSegment(id))/stop",
            authenticated: true
        )
    }

    public func answerToolQuestion(id: String, request: AnswerToolQuestionRequest) async throws -> QuestionDecisionResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/questions/\(try escapePathSegment(id))/answer",
            body: request,
            authenticated: true
        )
    }

    public func cancelToolQuestion(id: String) async throws -> QuestionDecisionResponse {
        try await requestJSON(method: "POST", path: "/v1/questions/\(try escapePathSegment(id))/cancel", authenticated: true)
    }

    // MARK: - Browser Use & Human Handoff (V4.4 Phase 1)

    /// Fetches managed browser component version and mirror/official download URLs.
    public func fetchBrowserRuntimeConfig() async throws -> BrowserRuntimeConfigDTO {
        try await requestJSON(
            method: "GET",
            path: "/v1/client-tools/browser-runtime-config",
            authenticated: true
        )
    }

    /// Atomically resumes a paused `waiting_human` browser handoff turn.
    public func resumeBrowserHandoff(
        id: String,
        sessionEpoch: Int? = nil,
        note: String? = nil,
        currentURL: String? = nil,
        clientInstanceID: String? = nil
    ) async throws -> BrowserHandoffDecisionResponse {
        let req = BrowserHandoffResumeRequest(
            sessionEpoch: sessionEpoch,
            note: note,
            currentURL: currentURL,
            clientInstanceID: clientInstanceID
        )
        return try await requestJSON(
            method: "POST",
            path: "/v1/browser-handoffs/\(try escapePathSegment(id))/resume",
            body: req,
            authenticated: true
        )
    }

    /// Cancels a paused `waiting_human` browser handoff turn.
    public func cancelBrowserHandoff(id: String) async throws -> BrowserHandoffDecisionResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/browser-handoffs/\(try escapePathSegment(id))/cancel",
            authenticated: true
        )
    }

    /// Strictly allowed raster image MIME types for ephemeral login QR previews (blocks SVG/HTML).
    private static let allowedBrowserQRImageMIMETypes: Set<String> = [
        "image/jpeg",
        "image/png",
        "image/webp",
    ]

    /// Fetches an ephemeral, memory-only login QR preview frame for a waiting `login` browser handoff.
    /// Uses `Cache-Control: no-store` and `.reloadIgnoringLocalAndRemoteCacheData`; never writes to `URLCache` or disk.
    public func fetchBrowserHandoffQRImageData(id: String) async throws -> Data {
        let escapedID = try escapePathSegment(id)
        let url = try Self.makeEndpointURL(baseURL: baseURL, path: "/v1/browser-handoffs/\(escapedID)/qr")
        let response = try await executeWithAuthRetry(authenticated: true) { token in
            var headers = self.baseHeaders(accessToken: token, accept: "image/jpeg, image/png, image/webp")
            headers["Cache-Control"] = "no-store, no-cache, max-age=0"
            headers["Pragma"] = "no-cache"
            let req = HTTPRequest(method: "GET", url: url, headers: headers, timeoutInterval: 20)
            return try await self.transport.send(req)
        }
        guard (200..<300).contains(response.statusCode) else {
            let apiErr = (try? FairyJSON.decoder.decode(APIResponse<EmptyResponseData>.self, from: response.body))?.error
            throw FairyAPIError.httpError(statusCode: response.statusCode, apiError: apiErr)
        }
        let rawContentType = Self.headerValue(named: "Content-Type", in: response.headers) ?? ""
        let mimeType = rawContentType
            .split(separator: ";", maxSplits: 1)
            .first?
            .trimmingCharacters(in: .whitespacesAndNewlines)
            .lowercased() ?? ""
        guard Self.allowedBrowserQRImageMIMETypes.contains(mimeType), !response.body.isEmpty else {
            throw FairyAPIError.decodingError("Invalid browser QR preview response (Content-Type: \(rawContentType))")
        }
        return response.body
    }

    // MARK: - Memories

    public func listMemories(
        scope: MemoryScope,
        botID: String? = nil,
        tier: MemoryTier? = nil
    ) async throws -> ListMemoriesResponse {
        var items = [URLQueryItem(name: "scope", value: scope.rawValue)]
        if let botID { items.append(URLQueryItem(name: "bot_id", value: botID)) }
        if let tier { items.append(URLQueryItem(name: "tier", value: tier.rawValue)) }
        return try await requestJSON(method: "GET", path: "/v1/memories", queryItems: items, authenticated: true)
    }

    public func createMemory(_ request: CreateMemoryRequest) async throws -> CreateMemoryResponse {
        try await requestJSON(method: "POST", path: "/v1/memories", body: request, authenticated: true)
    }

    public func updateMemory(id: String, _ request: UpdateMemoryRequest) async throws -> MemoryDTO {
        try await requestJSON(method: "PATCH", path: "/v1/memories/\(try escapePathSegment(id))", body: request, authenticated: true)
    }

    /// Restores a cold memory back to `.hot` tier via `PATCH /v1/memories/{id}`.
    public func restoreMemory(id: String, version: Int) async throws -> MemoryDTO {
        try await updateMemory(id: id, UpdateMemoryRequest(tier: .hot, version: version))
    }

    public func deleteMemory(id: String) async throws -> DeleteMemoryResponse {
        try await requestJSON(method: "DELETE", path: "/v1/memories/\(try escapePathSegment(id))", authenticated: true)
    }

    public func listMemoryRevisions(
        botID: String? = nil,
        scope: MemoryScope? = nil,
        limit: Int? = nil
    ) async throws -> ListMemoryRevisionsResponse {
        var items: [URLQueryItem] = []
        if let botID { items.append(URLQueryItem(name: "bot_id", value: botID)) }
        if let scope { items.append(URLQueryItem(name: "scope", value: scope.rawValue)) }
        if let limit { items.append(URLQueryItem(name: "limit", value: String(limit))) }
        return try await requestJSON(method: "GET", path: "/v1/memories/revisions", queryItems: items, authenticated: true)
    }

    public func revertMemoryRevision(id: String) async throws -> RevertMemoryRevisionResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/memories/revisions/\(try escapePathSegment(id))/revert",
            authenticated: true
        )
    }

    public func listMemoryBlocklist(
        botID: String? = nil,
        scope: MemoryScope? = nil
    ) async throws -> ListMemoryBlocklistResponse {
        var items: [URLQueryItem] = []
        if let botID { items.append(URLQueryItem(name: "bot_id", value: botID)) }
        if let scope { items.append(URLQueryItem(name: "scope", value: scope.rawValue)) }
        return try await requestJSON(method: "GET", path: "/v1/memories/blocklist", queryItems: items, authenticated: true)
    }

    public func deleteMemoryBlocklistItem(id: String) async throws -> DeletedResponse {
        try await requestJSON(method: "DELETE", path: "/v1/memories/blocklist/\(try escapePathSegment(id))", authenticated: true)
    }

    // MARK: - Schedules

    public func listSchedules(
        botID: String? = nil,
        includeCompleted: Bool? = nil
    ) async throws -> ListSchedulesResponse {
        var items: [URLQueryItem] = []
        if let botID { items.append(URLQueryItem(name: "bot_id", value: botID)) }
        if let includeCompleted {
            items.append(URLQueryItem(name: "include_completed", value: includeCompleted ? "true" : "false"))
        }
        return try await requestJSON(method: "GET", path: "/v1/schedules", queryItems: items, authenticated: true)
    }

    public func updateSchedule(id: String, _ request: UpdateScheduleRequest) async throws -> ScheduleDTO {
        try await requestJSON(method: "PATCH", path: "/v1/schedules/\(try escapePathSegment(id))", body: request, authenticated: true)
    }

    public func deleteSchedule(id: String) async throws -> DeletedResponse {
        try await requestJSON(method: "DELETE", path: "/v1/schedules/\(try escapePathSegment(id))", authenticated: true)
    }

    // MARK: - User Connectors & MCP (Zero Admin Routes)

    public func getConnectionsOverview() async throws -> ConnectionsOverviewResponse {
        try await requestJSON(method: "GET", path: "/v1/connections", authenticated: true)
    }

    /// Fetches a connector custom icon from a server-supplied relative `icon_url` path
    /// (e.g. `/v1/connectors/oauth-apps/{id}/icon?v=...`) with `If-None-Match` / `304 Not Modified` support.
    public func fetchConnectorIcon(
        urlPath: String,
        etag: String? = nil
    ) async throws -> BinaryHTTPPayload {
        let (path, queryItems) = try Self.parseRelativeIconPath(urlPath)
        return try await requestBinary(
            path: path,
            queryItems: queryItems,
            ifNoneMatch: etag,
            authenticated: true
        )
    }

    /// Fetches an OAuth connector's uploaded icon by `appID` with optional cache-busting `version` and `If-None-Match`.
    public func getOAuthConnectorIcon(
        appID: String,
        version: String? = nil,
        ifNoneMatch: String? = nil
    ) async throws -> BinaryHTTPPayload {
        var items: [URLQueryItem] = []
        if let version, !version.isEmpty {
            items.append(URLQueryItem(name: "v", value: version))
        }
        return try await requestBinary(
            path: "/v1/connectors/oauth-apps/\(try escapePathSegment(appID))/icon",
            queryItems: items,
            ifNoneMatch: ifNoneMatch,
            authenticated: true
        )
    }

    public func startOAuth(
        appID: String,
        request: StartOAuthRequest = StartOAuthRequest()
    ) async throws -> StartOAuthResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/connectors/oauth/\(try escapePathSegment(appID))/start",
            body: request,
            authenticated: true
        )
    }

    public func syncOAuthTools(appID: String) async throws -> SyncOAuthConnectorToolsResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/connectors/oauth/\(try escapePathSegment(appID))/sync",
            authenticated: true
        )
    }

    public func disconnectOAuth(appID: String) async throws -> DisconnectedResponse {
        try await requestJSON(
            method: "DELETE",
            path: "/v1/connectors/oauth/\(try escapePathSegment(appID))",
            authenticated: true
        )
    }

    public func updateSharedMCPPreference(id: String, isEnabled: Bool) async throws -> UserMCPServerDTO {
        try await requestJSON(
            method: "PATCH",
            path: "/v1/connections/shared-mcp/\(try escapePathSegment(id))",
            body: UpdateSharedMCPPreferenceRequest(isEnabled: isEnabled),
            authenticated: true
        )
    }

    public func createPersonalMCPServer(_ request: CreateMCPServerRequest) async throws -> UserMCPServerDTO {
        try await requestJSON(
            method: "POST",
            path: "/v1/connections/mcp-servers",
            body: request,
            authenticated: true
        )
    }

    public func updatePersonalMCPServer(id: String, _ request: UpdateMCPServerRequest) async throws -> UserMCPServerDTO {
        try await requestJSON(
            method: "PATCH",
            path: "/v1/connections/mcp-servers/\(try escapePathSegment(id))",
            body: request,
            authenticated: true
        )
    }

    public func deletePersonalMCPServer(id: String) async throws -> DeletedResponse {
        try await requestJSON(
            method: "DELETE",
            path: "/v1/connections/mcp-servers/\(try escapePathSegment(id))",
            authenticated: true
        )
    }

    public func testPersonalMCPServer(id: String) async throws -> TestMCPServerResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/connections/mcp-servers/\(try escapePathSegment(id))/test",
            authenticated: true
        )
    }

    public func testPersonalMCPServerConfig(_ request: TestMCPServerRequest) async throws -> TestMCPServerResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/connections/mcp-servers/test",
            body: request,
            authenticated: true
        )
    }

    // MARK: - Hosted Email Connections (V4.3 Phase 1)

    public func listEmailPresets() async throws -> ListEmailPresetsResponse {
        try await requestJSON(method: "GET", path: "/v1/connections/email-presets", authenticated: true)
    }

    public func listEmailAccounts() async throws -> ListEmailAccountsResponse {
        try await requestJSON(method: "GET", path: "/v1/connections/email-accounts", authenticated: true)
    }

    public func createEmailAccount(_ request: CreateEmailAccountRequest) async throws -> EmailAccountDTO {
        try await requestJSON(
            method: "POST",
            path: "/v1/connections/email-accounts",
            body: request,
            authenticated: true
        )
    }

    public func updateEmailAccount(id: String, _ request: UpdateEmailAccountRequest) async throws -> EmailAccountDTO {
        try await requestJSON(
            method: "PATCH",
            path: "/v1/connections/email-accounts/\(try escapePathSegment(id))",
            body: request,
            authenticated: true
        )
    }

    public func deleteEmailAccount(id: String) async throws -> DeletedResponse {
        try await requestJSON(
            method: "DELETE",
            path: "/v1/connections/email-accounts/\(try escapePathSegment(id))",
            authenticated: true
        )
    }

    public func testEmailAccountConfig(_ request: TestEmailAccountRequest) async throws -> TestEmailAccountResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/connections/email-accounts/test",
            body: request,
            authenticated: true
        )
    }

    public func testEmailAccount(id: String) async throws -> TestEmailAccountResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/connections/email-accounts/\(try escapePathSegment(id))/test",
            authenticated: true
        )
    }

    // MARK: - Email Arrival Automations (V4.3 Phase 2)

    public func listEmailAutomations(botID: String? = nil, includePaused: Bool = true) async throws -> ListEmailAutomationsResponse {
        var queryItems: [URLQueryItem] = []
        if let botID = botID?.trimmingCharacters(in: .whitespacesAndNewlines), !botID.isEmpty {
            queryItems.append(URLQueryItem(name: "bot_id", value: botID))
        }
        queryItems.append(URLQueryItem(name: "include_paused", value: includePaused ? "true" : "false"))
        return try await requestJSON(
            method: "GET",
            path: "/v1/email-automations",
            queryItems: queryItems,
            authenticated: true
        )
    }

    public func createEmailAutomation(_ request: CreateEmailAutomationRequest) async throws -> EmailAutomationDTO {
        try await requestJSON(
            method: "POST",
            path: "/v1/email-automations",
            body: request,
            authenticated: true
        )
    }

    public func updateEmailAutomation(id: String, _ request: UpdateEmailAutomationRequest) async throws -> EmailAutomationDTO {
        try await requestJSON(
            method: "PATCH",
            path: "/v1/email-automations/\(try escapePathSegment(id))",
            body: request,
            authenticated: true
        )
    }

    public func deleteEmailAutomation(id: String) async throws -> DeletedResponse {
        try await requestJSON(
            method: "DELETE",
            path: "/v1/email-automations/\(try escapePathSegment(id))",
            authenticated: true
        )
    }

    public func listBotMCPServers(botID: String) async throws -> BotMCPServersResponse {
        try await requestJSON(method: "GET", path: "/v1/bots/\(try escapePathSegment(botID))/mcp-servers", authenticated: true)
    }

    public func createBotMCPServer(botID: String, _ request: CreateMCPServerRequest) async throws -> UserMCPServerDTO {
        try await requestJSON(
            method: "POST",
            path: "/v1/bots/\(try escapePathSegment(botID))/mcp-servers",
            body: request,
            authenticated: true
        )
    }

    public func updateBotMCPServer(botID: String, serverID: String, _ request: UpdateMCPServerRequest) async throws -> UserMCPServerDTO {
        try await requestJSON(
            method: "PATCH",
            path: "/v1/bots/\(try escapePathSegment(botID))/mcp-servers/\(try escapePathSegment(serverID))",
            body: request,
            authenticated: true
        )
    }

    public func deleteBotMCPServer(botID: String, serverID: String) async throws -> DeletedResponse {
        try await requestJSON(
            method: "DELETE",
            path: "/v1/bots/\(try escapePathSegment(botID))/mcp-servers/\(try escapePathSegment(serverID))",
            authenticated: true
        )
    }

    public func testBotMCPServer(botID: String, serverID: String) async throws -> TestMCPServerResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/bots/\(try escapePathSegment(botID))/mcp-servers/\(try escapePathSegment(serverID))/test",
            authenticated: true
        )
    }

    public func testBotMCPServerConfig(botID: String, _ request: TestMCPServerRequest) async throws -> TestMCPServerResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/bots/\(try escapePathSegment(botID))/mcp-servers/test",
            body: request,
            authenticated: true
        )
    }

    public func listBotConnectors(botID: String) async throws -> BotConnectorsResponse {
        try await requestJSON(method: "GET", path: "/v1/bots/\(try escapePathSegment(botID))/connectors", authenticated: true)
    }

    public func updateBotConnector(botID: String, sourceKey: String, isEnabled: Bool) async throws -> BotConnectorsResponse {
        try await requestJSON(
            method: "PUT",
            path: "/v1/bots/\(try escapePathSegment(botID))/connectors/\(try escapePathSegment(sourceKey))",
            body: UpdateBotConnectorRequest(isEnabled: isEnabled),
            authenticated: true
        )
    }

    // MARK: - Bot Skills (V4.5)

    public func listBotSkills(botID: String) async throws -> SkillListResponse {
        try await requestJSON(
            method: "GET",
            path: "/v1/bots/\(try escapePathSegment(botID))/skills",
            authenticated: true
        )
    }

    public func getBotSkill(botID: String, skillID: String) async throws -> SkillDetailDTO {
        try await requestJSON(
            method: "GET",
            path: "/v1/bots/\(try escapePathSegment(botID))/skills/\(try escapePathSegment(skillID))",
            authenticated: true
        )
    }

    public func createBotSkill(botID: String, request: CreateBotSkillRequest) async throws -> SkillDetailDTO {
        try await requestJSON(
            method: "POST",
            path: "/v1/bots/\(try escapePathSegment(botID))/skills",
            body: request,
            authenticated: true
        )
    }

    public func updateBotSkill(botID: String, skillID: String, request: UpdateBotSkillRequest) async throws -> SkillDetailDTO {
        try await requestJSON(
            method: "PATCH",
            path: "/v1/bots/\(try escapePathSegment(botID))/skills/\(try escapePathSegment(skillID))",
            body: request,
            authenticated: true
        )
    }

    public func deleteBotSkill(botID: String, skillID: String) async throws -> DeletedResponse {
        try await requestJSON(
            method: "DELETE",
            path: "/v1/bots/\(try escapePathSegment(botID))/skills/\(try escapePathSegment(skillID))",
            authenticated: true
        )
    }

    public func importBotSkill(
        botID: String,
        data: Data,
        filename: String,
        mimeType: String,
        isEnabled: Bool? = nil,
        overwrite: Bool = false
    ) async throws -> SkillDetailDTO {
        var queryItems: [URLQueryItem] = []
        if overwrite {
            queryItems.append(URLQueryItem(name: "overwrite", value: "true"))
        }
        let endpointURL = try Self.makeEndpointURL(
            baseURL: baseURL,
            path: "/v1/bots/\(try escapePathSegment(botID))/skills/import",
            queryItems: queryItems
        )
        let boundary = "FairySkillBoundary-\(UUID().uuidString.replacingOccurrences(of: "-", with: ""))"
        var formFields: [(String, String)] = []
        if let isEnabled {
            formFields.append(("is_enabled", isEnabled ? "true" : "false"))
        }
        let bodyData = Self.buildMultipartMemoryBody(
            data: data,
            fieldName: "file",
            filename: filename,
            mimeType: mimeType,
            textFields: formFields,
            boundary: boundary
        )
        let response = try await executeWithAuthRetry(authenticated: true) { token in
            var headers = self.baseHeaders(accessToken: token, accept: "application/json")
            headers["Content-Type"] = "multipart/form-data; boundary=\(boundary)"
            let req = HTTPRequest(
                method: "POST",
                url: endpointURL,
                headers: headers,
                body: bodyData,
                timeoutInterval: 120
            )
            return try await self.transport.send(req)
        }
        return try Self.decodeEnvelope(response)
    }

    public func exportBotSkillZip(
        botID: String,
        skillID: String,
        fallbackSlug: String? = nil
    ) async throws -> SkillExportPayload {
        let endpointURL = try Self.makeEndpointURL(
            baseURL: baseURL,
            path: "/v1/bots/\(try escapePathSegment(botID))/skills/\(try escapePathSegment(skillID))/export"
        )
        let response = try await executeWithAuthRetry(authenticated: true) { token in
            var headers = self.baseHeaders(accessToken: token, accept: "application/zip")
            headers["Cache-Control"] = "no-store"
            let req = HTTPRequest(method: "GET", url: endpointURL, headers: headers, timeoutInterval: 60)
            return try await self.transport.send(req)
        }
        guard (200..<300).contains(response.statusCode) else {
            let apiErr = (try? FairyJSON.decoder.decode(APIResponse<EmptyResponseData>.self, from: response.body))?.error
            throw FairyAPIError.httpError(statusCode: response.statusCode, apiError: apiErr)
        }
        let contentType = Self.headerValue(named: "Content-Type", in: response.headers) ?? "application/zip"
        let disposition = Self.headerValue(named: "Content-Disposition", in: response.headers)
        let fallbackName = Self.sanitizedFallbackZipFilename(from: fallbackSlug)
        let resolvedFilename = Self.parseContentDispositionFilename(disposition) ?? fallbackName
        return SkillExportPayload(data: response.body, filename: resolvedFilename, contentType: contentType)
    }

    // MARK: - Usage

    public func getMyUsage() async throws -> UsageSummaryDTO {
        try await requestJSON(method: "GET", path: "/v1/usage/me", authenticated: true)
    }

    // MARK: - Push Tokens & Online Desktop Devices

    public func registerPushToken(_ request: RegisterPushTokenRequest) async throws -> PushTokenStatusResponse {
        try await requestJSON(method: "POST", path: "/v1/devices/push-token", body: request, authenticated: true)
    }

    public func deletePushToken(_ request: DeletePushTokenRequest = DeletePushTokenRequest()) async throws -> OKResponse {
        try await requestJSON(method: "DELETE", path: "/v1/devices/push-token", body: request, authenticated: true)
    }

    public func listOnlineDesktopDevices() async throws -> ListClientDevicesResponse {
        try await requestJSON(method: "GET", path: "/v1/client-tools/devices", authenticated: true)
    }

    /// Executes an authenticated JSON request through the unified single-flight 401 refresh retry pipeline.
    public func requestAuthenticatedJSON<Response: Sendable & Codable>(
        method: String,
        path: String,
        queryItems: [URLQueryItem] = [],
        rawBody: Data? = nil
    ) async throws -> Response {
        let url = try Self.makeEndpointURL(baseURL: baseURL, path: path, queryItems: queryItems)
        let response = try await executeWithAuthRetry(authenticated: true) { token in
            var headers = self.baseHeaders(accessToken: token, accept: "application/json")
            if rawBody != nil {
                headers["Content-Type"] = "application/json"
            }
            let req = HTTPRequest(method: method, url: url, headers: headers, body: rawBody)
            return try await self.transport.send(req)
        }
        return try Self.decodeEnvelope(response)
    }

    // MARK: - Internal Request Machinery

    private func requestJSON<Response: Sendable & Codable>(
        method: String,
        path: String,
        queryItems: [URLQueryItem] = [],
        authenticated: Bool
    ) async throws -> Response {
        let url = try Self.makeEndpointURL(baseURL: baseURL, path: path, queryItems: queryItems)
        let response = try await executeWithAuthRetry(authenticated: authenticated) { token in
            let req = HTTPRequest(
                method: method,
                url: url,
                headers: self.baseHeaders(accessToken: token, accept: "application/json")
            )
            return try await self.transport.send(req)
        }
        return try Self.decodeEnvelope(response)
    }

    private func requestJSON<Body: Encodable, Response: Sendable & Codable>(
        method: String,
        path: String,
        queryItems: [URLQueryItem] = [],
        body: Body,
        authenticated: Bool
    ) async throws -> Response {
        let url = try Self.makeEndpointURL(baseURL: baseURL, path: path, queryItems: queryItems)
        let encodedBody = try FairyJSON.encoder.encode(body)
        let response = try await executeWithAuthRetry(authenticated: authenticated) { token in
            var headers = self.baseHeaders(accessToken: token, accept: "application/json")
            headers["Content-Type"] = "application/json"
            let req = HTTPRequest(method: method, url: url, headers: headers, body: encodedBody)
            return try await self.transport.send(req)
        }
        return try Self.decodeEnvelope(response)
    }

    private func executeWithAuthRetry(
        authenticated: Bool,
        operation: @Sendable (String?) async throws -> HTTPResponse
    ) async throws -> HTTPResponse {
        if !authenticated {
            return try await operation(nil)
        }

        let initialToken = try await authActor.validAccessToken()
        let firstResponse = try await operation(initialToken)
        if firstResponse.statusCode != 401 {
            return firstResponse
        }

        // Single-flight 401 refresh, strictly max 1 retry.
        let refreshedToken = try await authActor.refreshAfterUnauthorized(failedAccessToken: initialToken)
        return try await operation(refreshedToken)
    }

    private func openSSEStream(path: String, lastEventID: String?) async throws -> AsyncThrowingStream<SSEEvent, Error> {
        let url = try Self.makeEndpointURL(baseURL: baseURL, path: path)
        let initialToken = try await authActor.validAccessToken()

        func makeReq(token: String) -> HTTPRequest {
            var headers = baseHeaders(accessToken: token, accept: "text/event-stream")
            headers["Cache-Control"] = "no-cache"
            if let lastEventID, !lastEventID.isEmpty {
                headers["Last-Event-ID"] = lastEventID
            }
            return HTTPRequest(method: "GET", url: url, headers: headers, timeoutInterval: 300)
        }

        var streamResp = try await transport.stream(makeReq(token: initialToken))
        if streamResp.statusCode == 401 {
            let refreshedToken = try await authActor.refreshAfterUnauthorized(failedAccessToken: initialToken)
            streamResp = try await transport.stream(makeReq(token: refreshedToken))
        }
        guard (200..<300).contains(streamResp.statusCode) else {
            throw FairyAPIError.httpError(statusCode: streamResp.statusCode, apiError: nil)
        }

        let rawChunks = streamResp.chunks
        return AsyncThrowingStream<SSEEvent, Error> { continuation in
            let task = Task {
                var parser = SSEParser()
                do {
                    for try await chunk in rawChunks {
                        let events = parser.feed(chunk)
                        for event in events {
                            continuation.yield(event)
                        }
                    }
                    for event in parser.finish() {
                        continuation.yield(event)
                    }
                    continuation.finish()
                } catch {
                    continuation.finish(throwing: error)
                }
            }
            continuation.onTermination = { _ in
                task.cancel()
            }
        }
    }

    private func baseHeaders(accessToken: String?, accept: String) -> [String: String] {
        var headers: [String: String] = [
            "Accept": accept,
            Self.acceptLanguageHeader: FairyLanguagePreference.normalizeAPILocale(languageProvider()),
            Self.clientPlatformHeader: clientPlatform.rawValue,
            Self.timezoneHeader: timezoneIdentifier,
        ]
        if let accessToken, !accessToken.isEmpty {
            headers["Authorization"] = "Bearer \(accessToken)"
        }
        return headers
    }

    private func requestBinary(
        method: String = "GET",
        path: String,
        queryItems: [URLQueryItem] = [],
        ifNoneMatch: String? = nil,
        authenticated: Bool
    ) async throws -> BinaryHTTPPayload {
        let url = try Self.makeEndpointURL(baseURL: baseURL, path: path, queryItems: queryItems)
        let response = try await executeWithAuthRetry(authenticated: authenticated) { token in
            var headers = self.baseHeaders(accessToken: token, accept: "*/*")
            if let ifNoneMatch, !ifNoneMatch.isEmpty {
                headers["If-None-Match"] = ifNoneMatch
            }
            let req = HTTPRequest(method: method, url: url, headers: headers, timeoutInterval: 60)
            return try await self.transport.send(req)
        }
        guard (200..<300).contains(response.statusCode) || response.statusCode == 304 else {
            let apiErr = (try? FairyJSON.decoder.decode(APIResponse<EmptyResponseData>.self, from: response.body))?.error
            throw FairyAPIError.httpError(statusCode: response.statusCode, apiError: apiErr)
        }
        let contentType = Self.headerValue(named: "Content-Type", in: response.headers) ?? "application/octet-stream"
        let etag = Self.headerValue(named: "ETag", in: response.headers)
        return BinaryHTTPPayload(
            data: response.statusCode == 304 ? Data() : response.body,
            contentType: contentType,
            etag: etag,
            statusCode: response.statusCode
        )
    }

    private static func headerValue(named target: String, in headers: [String: String]) -> String? {
        let lowered = target.lowercased()
        for (key, value) in headers where key.lowercased() == lowered {
            return value
        }
        return nil
    }

    private static let pathSegmentAllowed: CharacterSet = CharacterSet.urlPathAllowed
        .subtracting(CharacterSet(charactersIn: "/\\?#%;"))

    public static func escapePathSegment(_ raw: String) throws -> String {
        guard !raw.isEmpty, raw != ".", raw != ".." else {
            throw FairyAPIError.invalidPathParameter("Path parameter must not be empty or dot segment")
        }
        if raw.contains("/") || raw.contains("\\") {
            throw FairyAPIError.invalidPathParameter("Path parameter must not contain path separators")
        }
        let lower = raw.lowercased()
        if lower.contains("%2f") || lower.contains("%5c") || lower.contains("%2e%2e") {
            throw FairyAPIError.invalidPathParameter(raw)
        }
        for scalar in raw.unicodeScalars {
            if scalar.value == 0 || scalar.value < 0x20 || scalar.value == 0x7F {
                throw FairyAPIError.invalidPathParameter("Path parameter contains control characters")
            }
        }
        guard let encoded = raw.addingPercentEncoding(withAllowedCharacters: Self.pathSegmentAllowed),
              !encoded.isEmpty else {
            throw FairyAPIError.invalidPathParameter("Failed to encode path parameter")
        }
        return encoded
    }

    private func escapePathSegment(_ raw: String) throws -> String {
        try Self.escapePathSegment(raw)
    }

    private static func parseRelativeIconPath(_ raw: String) throws -> (String, [URLQueryItem]) {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty,
              trimmed.hasPrefix("/"),
              !trimmed.hasPrefix("//"),
              !trimmed.contains("://"),
              !trimmed.contains("\\"),
              !trimmed.contains("..") else {
            throw FairyAPIError.invalidPathParameter("Connector icon path must be a safe relative path")
        }
        guard let components = URLComponents(string: trimmed),
              components.scheme == nil,
              components.host == nil else {
            throw FairyAPIError.invalidPathParameter("Connector icon path must not contain scheme or host")
        }
        let path = components.percentEncodedPath
        guard path.hasPrefix("/v1/connectors/"), !path.contains("..") else {
            throw FairyAPIError.invalidPathParameter("Connector icon path must stay under /v1/connectors/")
        }
        return (path, components.queryItems ?? [])
    }

    private static func makeEndpointURL(
        baseURL: URL,
        path: String,
        queryItems: [URLQueryItem] = []
    ) throws -> URL {
        guard var components = URLComponents(url: baseURL, resolvingAgainstBaseURL: false) else {
            throw FairyAPIError.invalidServerURL(baseURL.absoluteString)
        }
        let basePercentPath = components.percentEncodedPath.hasSuffix("/")
            ? String(components.percentEncodedPath.dropLast())
            : components.percentEncodedPath
        let cleanPath = path.hasPrefix("/") ? path : "/\(path)"
        components.percentEncodedPath = basePercentPath + cleanPath
        if !queryItems.isEmpty {
            components.queryItems = queryItems
        }
        guard let url = components.url else {
            throw FairyAPIError.invalidServerURL(path)
        }
        return url
    }

    private static func decodeEnvelope<T: Sendable & Codable>(_ response: HTTPResponse) throws -> T {
        if !(200..<300).contains(response.statusCode) {
            let apiErr = (try? FairyJSON.decoder.decode(APIResponse<EmptyResponseData>.self, from: response.body))?.error
            if response.statusCode == 401 {
                throw FairyAPIError.httpError(statusCode: 401, apiError: apiErr)
            }
            throw FairyAPIError.httpError(statusCode: response.statusCode, apiError: apiErr)
        }

        do {
            let envelope = try FairyJSON.decoder.decode(APIResponse<T>.self, from: response.body)
            if let apiErr = envelope.error {
                throw FairyAPIError.httpError(statusCode: response.statusCode, apiError: apiErr)
            }
            if let data = envelope.data {
                return data
            }
            // Fallback: some endpoints may return payload directly without wrapping in `data`.
            return try FairyJSON.decoder.decode(T.self, from: response.body)
        } catch let apiError as FairyAPIError {
            throw apiError
        } catch {
            throw FairyAPIError.decodingError(error.localizedDescription)
        }
    }

    /// Streams source file into a multipart/form-data temporary file in 64 KiB chunks.
    public static func buildMultipartFile(
        sourceFileURL: URL,
        fieldName: String,
        filename: String,
        mimeType: String,
        boundary: String
    ) throws -> URL {
        guard FileManager.default.fileExists(atPath: sourceFileURL.path) else {
            throw FairyAPIError.invalidMultipartFile("Source file does not exist: \(sourceFileURL.path)")
        }

        let safeFilename = filename
            .replacingOccurrences(of: "\"", with: "_")
            .replacingOccurrences(of: "\r", with: "")
            .replacingOccurrences(of: "\n", with: "")
        let safeMime = mimeType
            .replacingOccurrences(of: "\r", with: "")
            .replacingOccurrences(of: "\n", with: "")

        let tempURL = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-multipart-\(UUID().uuidString).tmp")
        FileManager.default.createFile(atPath: tempMultipartPath(tempURL), contents: nil)

        do {
            let outHandle = try FileHandle(forWritingTo: tempURL)
            defer { try? outHandle.close() }

            let header = "--\(boundary)\r\n"
                + "Content-Disposition: form-data; name=\"\(fieldName)\"; filename=\"\(safeFilename)\"\r\n"
                + "Content-Type: \(safeMime)\r\n\r\n"
            try outHandle.write(contentsOf: Data(header.utf8))

            let inHandle = try FileHandle(forReadingFrom: sourceFileURL)
            defer { try? inHandle.close() }

            let chunkSize = 64 * 1024
            while true {
                guard let chunk = try inHandle.read(upToCount: chunkSize), !chunk.isEmpty else {
                    break
                }
                try outHandle.write(contentsOf: chunk)
            }

            let footer = "\r\n--\(boundary)--\r\n"
            try outHandle.write(contentsOf: Data(footer.utf8))
            return tempURL
        } catch {
            try? FileManager.default.removeItem(at: tempURL)
            throw FairyAPIError.invalidMultipartFile(error.localizedDescription)
        }
    }

    private static func tempMultipartPath(_ url: URL) -> String {
        url.path
    }

    public static func buildMultipartMemoryBody(
        data: Data,
        fieldName: String,
        filename: String,
        mimeType: String,
        textFields: [(String, String)] = [],
        boundary: String
    ) -> Data {
        let safeFieldName = sanitizeMultipartQuotedParam(fieldName, fallback: "file")
        let safeFilename = sanitizeMultipartQuotedParam(filename, fallback: "upload.bin")
        // Truncate MIME type at the first CR/LF scalar so CRLF header-injection payloads are dropped cleanly.
        let firstMimeLine = String(
            mimeType.unicodeScalars.prefix(while: { $0 != "\r" && $0 != "\n" })
        )
        let safeMime = stripControlCharacters(firstMimeLine)
            .trimmingCharacters(in: .whitespacesAndNewlines)
        let resolvedMime = safeMime.isEmpty ? "application/octet-stream" : safeMime

        var body = Data()
        for (name, value) in textFields {
            let safeName = sanitizeMultipartQuotedParam(name, fallback: "field")
            let part = "--\(boundary)\r\n"
                + "Content-Disposition: form-data; name=\"\(safeName)\"\r\n\r\n"
                + "\(value)\r\n"
            body.append(Data(part.utf8))
        }
        let fileHeader = "--\(boundary)\r\n"
            + "Content-Disposition: form-data; name=\"\(safeFieldName)\"; filename=\"\(safeFilename)\"\r\n"
            + "Content-Type: \(resolvedMime)\r\n\r\n"
        body.append(Data(fileHeader.utf8))
        body.append(data)
        body.append(Data("\r\n--\(boundary)--\r\n".utf8))
        return body
    }

    private static func stripControlCharacters(_ raw: String) -> String {
        String(
            raw.unicodeScalars.filter { scalar in
                scalar.value >= 0x20 && scalar.value != 0x7F
            }
        )
    }

    private static func sanitizeMultipartQuotedParam(_ raw: String, fallback: String) -> String {
        let cleaned = stripControlCharacters(raw)
            .replacingOccurrences(of: "\\", with: "_")
            .replacingOccurrences(of: "\"", with: "_")
            .trimmingCharacters(in: .whitespacesAndNewlines)
        return cleaned.isEmpty ? fallback : cleaned
    }

    public static func sanitizedFallbackZipFilename(from fallbackSlug: String?) -> String {
        guard let raw = fallbackSlug else { return "skill.zip" }
        let stripped = stripControlCharacters(raw)
            .trimmingCharacters(in: .whitespacesAndNewlines)
        if stripped.lowercased() == ".zip" {
            return "skill.zip"
        }
        let normalized = stripped
            .replacingOccurrences(of: "/", with: "-")
            .replacingOccurrences(of: "\\", with: "-")
            .trimmingCharacters(in: CharacterSet(charactersIn: ".- \t"))
        guard !normalized.isEmpty else { return "skill.zip" }
        let lower = normalized.lowercased()
        if lower == "zip" && stripped.hasPrefix(".") {
            return "skill.zip"
        }
        let candidate = lower.hasSuffix(".zip") ? normalized : "\(normalized).zip"
        guard let validated = sanitizeDownloadFilename(candidate),
              validated.lowercased() != ".zip" else {
            return "skill.zip"
        }
        return validated
    }

    public static func parseContentDispositionFilename(_ header: String?) -> String? {
        guard let header, !header.isEmpty else { return nil }
        let parts = header.split(separator: ";").map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }
        var fallbackQuoted: String?
        for part in parts {
            let lower = part.lowercased()
            if lower.hasPrefix("filename*=") {
                let rawValue = String(part.dropFirst("filename*=".count))
                    .trimmingCharacters(in: CharacterSet(charactersIn: "\" "))
                let encodedPart: String
                if let range = rawValue.range(of: "''") {
                    encodedPart = String(rawValue[range.upperBound...])
                } else {
                    encodedPart = rawValue
                }
                let decoded = encodedPart.removingPercentEncoding ?? encodedPart
                if let clean = sanitizeDownloadFilename(decoded) {
                    return clean
                }
            } else if lower.hasPrefix("filename=") {
                let rawValue = String(part.dropFirst("filename=".count))
                    .trimmingCharacters(in: CharacterSet(charactersIn: "\" "))
                fallbackQuoted = sanitizeDownloadFilename(rawValue)
            }
        }
        return fallbackQuoted
    }

    private static func sanitizeDownloadFilename(_ raw: String) -> String? {
        let stripped = stripControlCharacters(raw)
            .trimmingCharacters(in: .whitespacesAndNewlines)
        guard !stripped.isEmpty else { return nil }
        let lastComponent = stripped
            .replacingOccurrences(of: "\\", with: "/")
            .split(separator: "/")
            .last
            .map(String.init)?
            .trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        guard !lastComponent.isEmpty,
              lastComponent != ".",
              lastComponent != "..",
              lastComponent.lowercased() != ".zip" else {
            return nil
        }
        // Reject hidden dot-only filenames (e.g. "...") or leading-dot ".zip".
        if lastComponent.allSatisfy({ $0 == "." }) {
            return nil
        }
        return lastComponent
    }
}
