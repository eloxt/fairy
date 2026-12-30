import Foundation

/// Pure Swift 6 Fairy API client covering all M1/M2/M3 user endpoints (strictly zero `/v1/admin/*` routes).
public final class FairyAPIClient: Sendable {
    public static let clientPlatformHeader = "X-Fairy-Client-Platform"
    public static let timezoneHeader = "X-Fairy-Timezone"
    public static let clientPlatformValue = "ios"

    public let baseURL: URL
    public let transport: any HTTPTransport
    public let authActor: AuthTokenActor
    public let timezoneIdentifier: String

    public init(
        baseURLString: String,
        transport: any HTTPTransport = URLSessionHTTPTransport(),
        authActor: AuthTokenActor,
        timezoneIdentifier: String = TimeZone.current.identifier
    ) throws {
        self.baseURL = try ServerURLValidator.validateAndNormalize(baseURLString)
        self.transport = transport
        self.authActor = authActor
        self.timezoneIdentifier = timezoneIdentifier
    }

    /// Configures `authActor`'s refresh handler to call this client's `POST /v1/auth/refresh` endpoint.
    public func installDefaultRefreshHandler() async {
        let baseURL = self.baseURL
        let transport = self.transport
        let tz = self.timezoneIdentifier
        await authActor.setRefreshHandler { refreshToken, deviceID in
            let url = try Self.makeEndpointURL(baseURL: baseURL, path: "/v1/auth/refresh")
            let body = try FairyJSON.encoder.encode(
                RefreshRequest(refreshToken: refreshToken, deviceID: deviceID, platform: .ios)
            )
            let req = HTTPRequest(
                method: "POST",
                url: url,
                headers: [
                    "Content-Type": "application/json",
                    "Accept": "application/json",
                    Self.clientPlatformHeader: Self.clientPlatformValue,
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
    /// and finally wipes local credentials.
    public func logout(pushToken: String? = nil) async throws {
        let creds = try? await authActor.currentCredentials()
        _ = try? await deletePushToken(DeletePushTokenRequest(platform: .ios, pushToken: pushToken))
        let req = LogoutRequest(refreshToken: creds?.refreshToken, allDevices: false)
        let _: OKResponse = try await requestJSON(method: "POST", path: "/v1/auth/logout", body: req, authenticated: true)
        await authActor.clearCredentials()
    }

    public func logoutAll(pushToken: String? = nil) async throws {
        _ = try? await deletePushToken(DeletePushTokenRequest(platform: .ios, pushToken: pushToken))
        let _: OKResponse = try await requestJSON(method: "POST", path: "/v1/auth/logout-all", authenticated: true)
        await authActor.clearCredentials()
    }

    // MARK: - Bots & Sections

    public func listBots() async throws -> ListBotsResponse {
        try await requestJSON(method: "GET", path: "/v1/bots", authenticated: true)
    }

    public func getBot(id: String) async throws -> BotDTO {
        try await requestJSON(method: "GET", path: "/v1/bots/\(escapePath(id))", authenticated: true)
    }

    public func createBot(_ request: CreateBotRequest) async throws -> BotDTO {
        try await requestJSON(method: "POST", path: "/v1/bots", body: request, authenticated: true)
    }

    public func updateBot(id: String, _ request: UpdateBotRequest) async throws -> BotDTO {
        try await requestJSON(method: "PATCH", path: "/v1/bots/\(escapePath(id))", body: request, authenticated: true)
    }

    public func deleteBot(id: String) async throws -> OKResponse {
        try await requestJSON(method: "DELETE", path: "/v1/bots/\(escapePath(id))", authenticated: true)
    }

    public func markBotRead(id: String, lastReadSeq: Int64) async throws -> BotDTO {
        try await requestJSON(
            method: "POST",
            path: "/v1/bots/\(escapePath(id))/read",
            body: MarkBotReadRequest(lastReadSeq: lastReadSeq),
            authenticated: true
        )
    }

    public func organizeBot(id: String, _ request: OrganizeBotRequest) async throws -> OrganizeBotResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/bots/\(escapePath(id))/organize",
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
            path: "/v1/bot-sections/\(escapePath(id))",
            body: request,
            authenticated: true
        )
    }

    public func deleteBotSection(id: String) async throws -> DeleteBotSectionResponse {
        try await requestJSON(method: "DELETE", path: "/v1/bot-sections/\(escapePath(id))", authenticated: true)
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
            path: "/v1/bots/\(escapePath(botID))/messages",
            body: request,
            authenticated: true
        )
    }

    public func listMessages(
        botID: String,
        beforeSeq: Int64? = nil,
        afterSeq: Int64? = nil,
        limit: Int? = nil
    ) async throws -> ListMessagesResponse {
        var query: [URLQueryItem] = []
        if let beforeSeq { query.append(URLQueryItem(name: "before_seq", value: String(beforeSeq))) }
        if let afterSeq { query.append(URLQueryItem(name: "after_seq", value: String(afterSeq))) }
        if let limit { query.append(URLQueryItem(name: "limit", value: String(limit))) }
        return try await requestJSON(
            method: "GET",
            path: "/v1/bots/\(escapePath(botID))/messages",
            queryItems: query,
            authenticated: true
        )
    }

    public func retryMessage(botID: String, messageID: String) async throws -> SendMessageResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/bots/\(escapePath(botID))/messages/\(escapePath(messageID))/retry",
            authenticated: true
        )
    }

    public func stopRun(runID: String) async throws -> StopRunResponse {
        try await requestJSON(method: "POST", path: "/v1/runs/\(escapePath(runID))/stop", authenticated: true)
    }

    public func searchMessages(query: String, botID: String? = nil, limit: Int? = nil) async throws -> SearchMessagesResponse {
        var items = [URLQueryItem(name: "q", value: query)]
        if let botID { items.append(URLQueryItem(name: "bot_id", value: botID)) }
        if let limit { items.append(URLQueryItem(name: "limit", value: String(limit))) }
        return try await requestJSON(method: "GET", path: "/v1/search/messages", queryItems: items, authenticated: true)
    }

    public func streamRun(runID: String, lastEventID: String? = nil) async throws -> AsyncThrowingStream<SSEEvent, Error> {
        try await openSSEStream(path: "/v1/runs/\(escapePath(runID))/stream", lastEventID: lastEventID)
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

        let endpointURL = try Self.makeEndpointURL(baseURL: baseURL, path: "/v1/bots/\(escapePath(botID))/attachments")
        let response = try await executeWithAuthRetry(authenticated: true) { token in
            var headers = self.baseHeaders(accessToken: token, accept: "application/json")
            headers["Content-Type"] = "multipart/form-data; boundary=\(boundary)"
            let req = HTTPRequest(method: "POST", url: endpointURL, headers: headers, timeoutInterval: 120)
            return try await self.transport.upload(req, fromFile: tempMultipartURL)
        }
        return try Self.decodeEnvelope(response)
    }

    public func deleteAttachment(id: String) async throws -> OKResponse {
        try await requestJSON(method: "DELETE", path: "/v1/attachments/\(escapePath(id))", authenticated: true)
    }

    // MARK: - Approvals & Questions

    public func listBotApprovals(botID: String) async throws -> ListBotApprovalsResponse {
        try await requestJSON(method: "GET", path: "/v1/bots/\(escapePath(botID))/approvals", authenticated: true)
    }

    public func approveToolApproval(
        id: String,
        request: ApproveToolApprovalRequest = ApproveToolApprovalRequest()
    ) async throws -> ApprovalDecisionResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/approvals/\(escapePath(id))/approve",
            body: request,
            authenticated: true
        )
    }

    public func cancelToolApproval(id: String) async throws -> ApprovalDecisionResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/approvals/\(escapePath(id))/cancel",
            authenticated: true
        )
    }

    public func stopToolApproval(id: String) async throws -> ApprovalDecisionResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/approvals/\(escapePath(id))/stop",
            authenticated: true
        )
    }

    public func answerToolQuestion(id: String, request: AnswerToolQuestionRequest) async throws -> QuestionDecisionResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/questions/\(escapePath(id))/answer",
            body: request,
            authenticated: true
        )
    }

    public func cancelToolQuestion(id: String) async throws -> QuestionDecisionResponse {
        try await requestJSON(method: "POST", path: "/v1/questions/\(escapePath(id))/cancel", authenticated: true)
    }

    // MARK: - Memories

    public func listMemories(scope: MemoryScope, botID: String? = nil) async throws -> ListMemoriesResponse {
        var items = [URLQueryItem(name: "scope", value: scope.rawValue)]
        if let botID { items.append(URLQueryItem(name: "bot_id", value: botID)) }
        return try await requestJSON(method: "GET", path: "/v1/memories", queryItems: items, authenticated: true)
    }

    public func createMemory(_ request: CreateMemoryRequest) async throws -> CreateMemoryResponse {
        try await requestJSON(method: "POST", path: "/v1/memories", body: request, authenticated: true)
    }

    public func updateMemory(id: String, _ request: UpdateMemoryRequest) async throws -> MemoryDTO {
        try await requestJSON(method: "PATCH", path: "/v1/memories/\(escapePath(id))", body: request, authenticated: true)
    }

    public func deleteMemory(id: String) async throws -> OKResponse {
        try await requestJSON(method: "DELETE", path: "/v1/memories/\(escapePath(id))", authenticated: true)
    }

    public func listMemoryRevisions(botID: String? = nil) async throws -> ListMemoryRevisionsResponse {
        var items: [URLQueryItem] = []
        if let botID { items.append(URLQueryItem(name: "bot_id", value: botID)) }
        return try await requestJSON(method: "GET", path: "/v1/memories/revisions", queryItems: items, authenticated: true)
    }

    public func revertMemoryRevision(id: String) async throws -> RevertMemoryRevisionResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/memories/revisions/\(escapePath(id))/revert",
            authenticated: true
        )
    }

    public func listMemoryBlocklist(botID: String? = nil) async throws -> ListMemoryBlocklistResponse {
        var items: [URLQueryItem] = []
        if let botID { items.append(URLQueryItem(name: "bot_id", value: botID)) }
        return try await requestJSON(method: "GET", path: "/v1/memories/blocklist", queryItems: items, authenticated: true)
    }

    public func deleteMemoryBlocklistItem(id: String) async throws -> OKResponse {
        try await requestJSON(method: "DELETE", path: "/v1/memories/blocklist/\(escapePath(id))", authenticated: true)
    }

    // MARK: - Schedules

    public func listSchedules(botID: String? = nil) async throws -> ListSchedulesResponse {
        var items: [URLQueryItem] = []
        if let botID { items.append(URLQueryItem(name: "bot_id", value: botID)) }
        return try await requestJSON(method: "GET", path: "/v1/schedules", queryItems: items, authenticated: true)
    }

    public func updateSchedule(id: String, _ request: UpdateScheduleRequest) async throws -> ScheduleDTO {
        try await requestJSON(method: "PATCH", path: "/v1/schedules/\(escapePath(id))", body: request, authenticated: true)
    }

    public func deleteSchedule(id: String) async throws -> OKResponse {
        try await requestJSON(method: "DELETE", path: "/v1/schedules/\(escapePath(id))", authenticated: true)
    }

    // MARK: - User Connectors & MCP (Zero Admin Routes)

    public func getConnectionsOverview() async throws -> ConnectionsOverviewResponse {
        try await requestJSON(method: "GET", path: "/v1/connections", authenticated: true)
    }

    public func startOAuth(
        appID: String,
        request: StartOAuthRequest = StartOAuthRequest()
    ) async throws -> StartOAuthResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/connectors/oauth/\(escapePath(appID))/start",
            body: request,
            authenticated: true
        )
    }

    public func syncOAuthTools(appID: String) async throws -> SyncOAuthConnectorToolsResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/connectors/oauth/\(escapePath(appID))/sync",
            authenticated: true
        )
    }

    public func disconnectOAuth(appID: String) async throws -> OKResponse {
        try await requestJSON(
            method: "DELETE",
            path: "/v1/connectors/oauth/\(escapePath(appID))",
            authenticated: true
        )
    }

    public func updateSharedMCPPreference(id: String, isEnabled: Bool) async throws -> OKResponse {
        try await requestJSON(
            method: "PATCH",
            path: "/v1/connections/shared-mcp/\(escapePath(id))",
            body: UpdateSharedMCPPreferenceRequest(isEnabled: isEnabled),
            authenticated: true
        )
    }

    public func listBotMCPServers(botID: String) async throws -> BotMCPServersResponse {
        try await requestJSON(method: "GET", path: "/v1/bots/\(escapePath(botID))/mcp-servers", authenticated: true)
    }

    public func createBotMCPServer(botID: String, _ request: CreateMCPServerRequest) async throws -> UserMCPServerDTO {
        try await requestJSON(
            method: "POST",
            path: "/v1/bots/\(escapePath(botID))/mcp-servers",
            body: request,
            authenticated: true
        )
    }

    public func updateBotMCPServer(botID: String, serverID: String, _ request: UpdateMCPServerRequest) async throws -> UserMCPServerDTO {
        try await requestJSON(
            method: "PATCH",
            path: "/v1/bots/\(escapePath(botID))/mcp-servers/\(escapePath(serverID))",
            body: request,
            authenticated: true
        )
    }

    public func deleteBotMCPServer(botID: String, serverID: String) async throws -> OKResponse {
        try await requestJSON(
            method: "DELETE",
            path: "/v1/bots/\(escapePath(botID))/mcp-servers/\(escapePath(serverID))",
            authenticated: true
        )
    }

    public func testBotMCPServer(botID: String, serverID: String) async throws -> TestMCPServerResponse {
        try await requestJSON(
            method: "POST",
            path: "/v1/bots/\(escapePath(botID))/mcp-servers/\(escapePath(serverID))/test",
            authenticated: true
        )
    }

    public func listBotConnectors(botID: String) async throws -> BotConnectorsResponse {
        try await requestJSON(method: "GET", path: "/v1/bots/\(escapePath(botID))/connectors", authenticated: true)
    }

    public func updateBotConnector(botID: String, sourceKey: String, isEnabled: Bool) async throws -> OKResponse {
        try await requestJSON(
            method: "PUT",
            path: "/v1/bots/\(escapePath(botID))/connectors/\(escapePath(sourceKey))",
            body: UpdateBotConnectorRequest(isEnabled: isEnabled),
            authenticated: true
        )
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
            Self.clientPlatformHeader: Self.clientPlatformValue,
            Self.timezoneHeader: timezoneIdentifier,
        ]
        if let accessToken, !accessToken.isEmpty {
            headers["Authorization"] = "Bearer \(accessToken)"
        }
        return headers
    }

    private func escapePath(_ raw: String) -> String {
        raw.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? raw
    }

    private static func makeEndpointURL(
        baseURL: URL,
        path: String,
        queryItems: [URLQueryItem] = []
    ) throws -> URL {
        guard var components = URLComponents(url: baseURL, resolvingAgainstBaseURL: false) else {
            throw FairyAPIError.invalidServerURL(baseURL.absoluteString)
        }
        let basePath = components.path.hasSuffix("/") ? String(components.path.dropLast()) : components.path
        let cleanPath = path.hasPrefix("/") ? path : "/\(path)"
        components.path = basePath + cleanPath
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
}
