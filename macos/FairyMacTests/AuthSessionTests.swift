import FairyCore
import Foundation
import XCTest
@testable import Fairy

final class AuthSessionTests: XCTestCase {
    // MARK: - Deterministic Mocks

    private actor MockHTTPTransport: HTTPTransport {
        typealias Handler = @Sendable (HTTPRequest) async throws -> HTTPResponse
        private var handler: Handler
        private(set) var requests: [HTTPRequest] = []

        init(handler: @escaping Handler) {
            self.handler = handler
        }

        func setHandler(_ newHandler: @escaping Handler) {
            self.handler = newHandler
        }

        func send(_ request: HTTPRequest) async throws -> HTTPResponse {
            requests.append(request)
            return try await handler(request)
        }

        func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
            requests.append(request)
            return try await handler(request)
        }

        func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
            requests.append(request)
            let stream = AsyncThrowingStream<Data, Error> { continuation in
                continuation.finish()
            }
            return HTTPStreamResponse(statusCode: 200, headers: [:], chunks: stream)
        }
    }

    private final class MockKeychainBackend: KeychainStorageBackend, @unchecked Sendable {
        private let lock = NSLock()
        private var storage: [String: Data] = [:]

        func seed(service: String, account: String, data: Data) {
            lock.lock()
            storage["\(service)::\(account)"] = data
            lock.unlock()
        }

        func readData(service: String, account: String) throws -> Data? {
            lock.lock()
            defer { lock.unlock() }
            return storage["\(service)::\(account)"]
        }

        func writeData(_ data: Data, service: String, account: String) throws {
            lock.lock()
            storage["\(service)::\(account)"] = data
            lock.unlock()
        }

        func deleteData(service: String, account: String) throws {
            lock.lock()
            storage.removeValue(forKey: "\(service)::\(account)")
            lock.unlock()
        }
    }

    private struct MockEnvelope<P: Encodable>: Encodable {
        let data: P
    }

    private func makeEnvelopeData<T: Encodable>(_ payload: T) throws -> Data {
        try FairyJSON.encoder.encode(MockEnvelope(data: payload))
    }

    private func makeAPIErrorData(code: String, message: String) throws -> Data {
        struct ErrBody: Encodable {
            struct Inner: Encodable {
                let code: String
                let message: String
            }
            let error: Inner
        }
        return try FairyJSON.encoder.encode(ErrBody(error: .init(code: code, message: message)))
    }

    private func makeUser(id: String = "user-1", email: String = "alice@fairy.test", status: UserStatus) -> UserDTO {
        UserDTO(
            id: id,
            email: email,
            nickname: "Alice",
            role: .user,
            status: status
        )
    }

    private func makeAuthResponse(user: UserDTO, accessToken: String = "acc-1", refreshToken: String = "ref-1") -> AuthResponse {
        AuthResponse(
            accessToken: accessToken,
            accessExpiresAt: Date().addingTimeInterval(3600),
            refreshToken: refreshToken,
            refreshExpiresAt: Date().addingTimeInterval(86400 * 30),
            user: user
        )
    }

    private func makeIsolatedDefaults() -> (UserDefaults, String) {
        let suite = "com.eloxt.fairy.tests.auth.\(UUID().uuidString)"
        return (UserDefaults(suiteName: suite)!, suite)
    }

    // MARK: - Tests

    @MainActor
    func testLoginActiveSucceedsAndSendsMacOSPlatformAndDynamicLanguage() async throws {
        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let activeUser = makeUser(status: .active)
        let authBody = try makeEnvelopeData(makeAuthResponse(user: activeUser))
        let meBody = try makeEnvelopeData(MeResponse(user: activeUser, activeModelSupportsVision: true))

        let transport = MockHTTPTransport { req in
            switch req.url.path {
            case "/v1/auth/login":
                return HTTPResponse(statusCode: 200, body: authBody)
            case "/v1/auth/me":
                return HTTPResponse(statusCode: 200, body: meBody)
            default:
                return HTTPResponse(statusCode: 404)
            }
        }

        let tokenStore = InMemoryTokenStore()
        let lang = LanguageCoordinator(defaults: defaults, syncSharedStore: false, preferredLanguagesProvider: { ["en"] })
        lang.setPreference(.zhCN)

        let session = AppSessionController(
            tokenStore: tokenStore,
            defaults: defaults,
            languageCoordinator: lang,
            transport: transport,
            serverURL: "https://fairy.eloxt.cn",
            isDebugBuild: true
        )

        try await session.login(email: "alice@fairy.test", password: "password123")

        XCTAssertEqual(session.rootRoute, .main)
        XCTAssertTrue(session.isAuthenticated)
        XCTAssertEqual(session.currentUser?.id, "user-1")
        XCTAssertTrue(session.activeModelSupportsVision)

        let savedCreds = try await tokenStore.load()
        XCTAssertEqual(savedCreds?.accessToken, "acc-1")

        let recorded = await transport.requests
        let loginReq = try XCTUnwrap(recorded.first(where: { $0.url.path == "/v1/auth/login" }))
        XCTAssertEqual(loginReq.headers["Accept-Language"], "zh-CN")
        let decodedLogin = try FairyJSON.decoder.decode(LoginRequest.self, from: try XCTUnwrap(loginReq.body))
        XCTAssertEqual(decodedLogin.platform, .macos)
    }

    @MainActor
    func testRegisterPendingAutoLoginsAndRefreshStatusTransitionsToActive() async throws {
        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let pendingUser = makeUser(status: .pending)
        let activeUser = makeUser(status: .active)
        let registerBody = try makeEnvelopeData(RegisterResponse(user: pendingUser))
        let pendingLoginBody = try makeEnvelopeData(makeAuthResponse(user: pendingUser, accessToken: "pending-acc"))
        let pendingMeBody = try makeEnvelopeData(MeResponse(user: pendingUser, activeModelSupportsVision: false))
        let activeMeBody = try makeEnvelopeData(MeResponse(user: activeUser, activeModelSupportsVision: true))

        actor ApprovalFlag {
            var approved = false
            func approve() { approved = true }
        }
        let flag = ApprovalFlag()

        let transport = MockHTTPTransport { req in
            switch req.url.path {
            case "/v1/auth/register":
                return HTTPResponse(statusCode: 201, body: registerBody)
            case "/v1/auth/login":
                return HTTPResponse(statusCode: 200, body: pendingLoginBody)
            case "/v1/auth/me":
                let isApproved = await flag.approved
                return HTTPResponse(statusCode: 200, body: isApproved ? activeMeBody : pendingMeBody)
            default:
                return HTTPResponse(statusCode: 404)
            }
        }

        let tokenStore = InMemoryTokenStore()
        let lang = LanguageCoordinator(defaults: defaults, syncSharedStore: false)
        let session = AppSessionController(
            tokenStore: tokenStore,
            defaults: defaults,
            languageCoordinator: lang,
            transport: transport,
            isDebugBuild: true
        )

        let regResp = try await session.register(
            email: "alice@fairy.test",
            password: "password123",
            nickname: "Alice"
        )
        XCTAssertEqual(regResp.user.status, .pending)
        XCTAssertEqual(session.rootRoute, .accountGate(.pending))

        // Token must be persisted via automatic login so Refresh Status calls GET /v1/auth/me.
        let pendingCreds = try await tokenStore.load()
        XCTAssertEqual(pendingCreds?.accessToken, "pending-acc")

        let firstCheck = try await session.refreshAccountStatus()
        XCTAssertEqual(firstCheck, .pending)
        XCTAssertEqual(session.rootRoute, .accountGate(.pending))

        // Admin approves the account -> next refresh enters .main automatically.
        await flag.approve()
        let secondCheck = try await session.refreshAccountStatus()
        XCTAssertEqual(secondCheck, .active)
        XCTAssertEqual(session.rootRoute, .main)
    }

    @MainActor
    func testHTTP403DisabledAndRejectedRouteToCorrespondingAccountGates() async throws {
        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let disabledBody = try makeAPIErrorData(code: "ERR_ACCOUNT_DISABLED", message: "Account disabled")
        let rejectedBody = try makeAPIErrorData(code: "ERR_ACCOUNT_REJECTED", message: "Account rejected")

        let transport = MockHTTPTransport { req in
            if req.url.path == "/v1/auth/login" {
                return HTTPResponse(statusCode: 403, body: disabledBody)
            }
            return HTTPResponse(statusCode: 403, body: rejectedBody)
        }

        let tokenStore = InMemoryTokenStore()
        let lang = LanguageCoordinator(defaults: defaults, syncSharedStore: false)
        let session = AppSessionController(
            tokenStore: tokenStore,
            defaults: defaults,
            languageCoordinator: lang,
            transport: transport,
            isDebugBuild: true
        )

        // Login returning HTTP 403 ERR_ACCOUNT_DISABLED routes to .accountGate(.disabled).
        try await session.login(email: "disabled@fairy.test", password: "password123")
        XCTAssertEqual(session.rootRoute, .accountGate(.disabled))
        XCTAssertEqual(session.blockedAccountEmail, "disabled@fairy.test")
        let credsAfterDisabled = try await tokenStore.load()
        XCTAssertNil(credsAfterDisabled)

        // Seed pending session and simulate admin rejecting account on GET /v1/auth/me -> .accountGate(.rejected).
        let pendingUser = makeUser(email: "rejected@fairy.test", status: .pending)
        let pendingLoginBody = try makeEnvelopeData(makeAuthResponse(user: pendingUser))
        await transport.setHandler { req in
            switch req.url.path {
            case "/v1/auth/login":
                return HTTPResponse(statusCode: 200, body: pendingLoginBody)
            case "/v1/auth/me":
                return HTTPResponse(statusCode: 403, body: rejectedBody)
            default:
                return HTTPResponse(statusCode: 404)
            }
        }

        try await session.login(email: "rejected@fairy.test", password: "password123")
        XCTAssertEqual(session.rootRoute, .accountGate(.pending))

        let status = try await session.refreshAccountStatus()
        XCTAssertEqual(status, .rejected)
        XCTAssertEqual(session.rootRoute, .accountGate(.rejected))
        let credsAfterRejected = try await tokenStore.load()
        XCTAssertNil(credsAfterRejected)
    }

    @MainActor
    func testLogoutClearsCredentialsAndConnectorIconsCache() async throws {
        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let tempCacheDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-connector-icons-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: tempCacheDir, withIntermediateDirectories: true)
        let iconFile = tempCacheDir.appendingPathComponent("github.png")
        try Data([0x89, 0x50, 0x4E, 0x47]).write(to: iconFile)
        XCTAssertTrue(FileManager.default.fileExists(atPath: iconFile.path))

        let activeUser = makeUser(status: .active)
        let authBody = try makeEnvelopeData(makeAuthResponse(user: activeUser))
        let meBody = try makeEnvelopeData(MeResponse(user: activeUser, activeModelSupportsVision: false))
        let okBody = try makeEnvelopeData(OKResponse(ok: true))

        let transport = MockHTTPTransport { req in
            switch req.url.path {
            case "/v1/auth/login": return HTTPResponse(statusCode: 200, body: authBody)
            case "/v1/auth/me": return HTTPResponse(statusCode: 200, body: meBody)
            case "/v1/auth/logout": return HTTPResponse(statusCode: 200, body: okBody)
            default: return HTTPResponse(statusCode: 200, body: okBody)
            }
        }

        let tokenStore = InMemoryTokenStore()
        let lang = LanguageCoordinator(defaults: defaults, syncSharedStore: false)
        let session = AppSessionController(
            tokenStore: tokenStore,
            defaults: defaults,
            languageCoordinator: lang,
            transport: transport,
            connectorIconsCacheDirectory: tempCacheDir,
            isDebugBuild: true
        )

        try await session.login(email: "alice@fairy.test", password: "password123")
        XCTAssertEqual(session.rootRoute, .main)

        await session.logout(allDevices: false)
        XCTAssertEqual(session.rootRoute, .auth)
        XCTAssertFalse(session.isAuthenticated)
        XCTAssertNil(session.currentUser)
        let remainingCreds = try await tokenStore.load()
        XCTAssertNil(remainingCreds)
        XCTAssertFalse(FileManager.default.fileExists(atPath: iconFile.path))
    }

    @MainActor
    func testOfflineColdLaunchPreservesMainSessionAndRefreshesOnForeground() async throws {
        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let activeUser = makeUser(status: .active)
        let authBody = try makeEnvelopeData(makeAuthResponse(user: activeUser))
        let meBody = try makeEnvelopeData(MeResponse(user: activeUser, activeModelSupportsVision: true))

        let transport = MockHTTPTransport { req in
            switch req.url.path {
            case "/v1/auth/login": return HTTPResponse(statusCode: 200, body: authBody)
            case "/v1/auth/me": return HTTPResponse(statusCode: 200, body: meBody)
            default: return HTTPResponse(statusCode: 404)
            }
        }

        let tokenStore = InMemoryTokenStore()
        let lang = LanguageCoordinator(defaults: defaults, syncSharedStore: false)

        // First launch signs in and caches the user profile.
        let initialSession = AppSessionController(
            tokenStore: tokenStore,
            defaults: defaults,
            languageCoordinator: lang,
            transport: transport,
            isDebugBuild: true
        )
        try await initialSession.login(email: "alice@fairy.test", password: "password123")
        XCTAssertEqual(initialSession.rootRoute, .main)

        // Cold launch offline: transport throws network error, session enters .main in offline mode.
        await transport.setHandler { _ in
            throw FairyAPIError.transportError("offline")
        }
        let coldLaunchSession = AppSessionController(
            tokenStore: tokenStore,
            defaults: defaults,
            languageCoordinator: lang,
            transport: transport,
            isDebugBuild: true
        )
        await coldLaunchSession.restoreSessionIfPossible()
        XCTAssertEqual(coldLaunchSession.rootRoute, .main)
        XCTAssertTrue(coldLaunchSession.isOfflineSession)

        // Network returns on foreground recovery: refreshes GET /v1/auth/me and exits offline state.
        await transport.setHandler { req in
            if req.url.path == "/v1/auth/me" {
                return HTTPResponse(statusCode: 200, body: meBody)
            }
            return HTTPResponse(statusCode: 404)
        }
        await coldLaunchSession.handleForegroundRecovery()
        XCTAssertEqual(coldLaunchSession.rootRoute, .main)
        XCTAssertFalse(coldLaunchSession.isOfflineSession)
    }

    @MainActor
    func testReleaseBuildLocksServerURLToProductionHost() throws {
        let resolvedRelease = AppSessionController.resolveInitialServerURL(
            explicit: "https://staging.example.com",
            isDebugBuild: false,
            environmentURL: "http://127.0.0.1:8080",
            storedDefaultsURL: "https://custom.example.com"
        )
        XCTAssertEqual(resolvedRelease, "https://fairy.eloxt.cn")

        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let releaseSession = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults, syncSharedStore: false),
            serverURL: "https://override.example.com",
            isDebugBuild: false
        )
        XCTAssertEqual(releaseSession.serverURLString, "https://fairy.eloxt.cn")
        let updated = try releaseSession.updateServerURL("http://127.0.0.1:8080")
        XCTAssertEqual(updated.absoluteString, "https://fairy.eloxt.cn")
        XCTAssertEqual(releaseSession.serverURLString, "https://fairy.eloxt.cn")
    }

    func testKeychainTokenStoreUsesPrimaryServiceAndFallsBackReadOnlyToLegacyFairyService() async throws {
        let backend = MockKeychainBackend()
        let store = KeychainTokenStore(
            service: KeychainTokenStore.primaryService,
            legacyFallbackService: KeychainTokenStore.legacyService,
            account: "session:https://fairy.eloxt.cn",
            fallbackDeviceID: "dev-mac-1",
            backend: backend
        )

        XCTAssertEqual(store.service, "com.eloxt.fairy")
        XCTAssertEqual(store.legacyFallbackService, "fairy")

        // Seed legacy MyGo refresh token under service "fairy" -> read-only fallback succeeds.
        backend.seed(
            service: "fairy",
            account: KeychainTokenStore.legacyRefreshAccount,
            data: Data("legacy-refresh-token-123".utf8)
        )
        let migrated = try await store.load()
        XCTAssertEqual(migrated?.refreshToken, "legacy-refresh-token-123")
        XCTAssertEqual(migrated?.deviceID, "dev-mac-1")

        // Saving writes to primary service "com.eloxt.fairy" and takes precedence over legacy.
        let fresh = AuthCredentials(
            accessToken: "new-acc",
            accessExpiresAt: Date().addingTimeInterval(3600),
            refreshToken: "new-ref",
            refreshExpiresAt: Date().addingTimeInterval(86400),
            deviceID: "dev-mac-1",
            userID: "u-99"
        )
        try await store.save(fresh)
        let loadedPrimary = try await store.load()
        XCTAssertEqual(loadedPrimary?.accessToken, "new-acc")
        XCTAssertNotNil(try backend.readData(service: "com.eloxt.fairy", account: "session:https://fairy.eloxt.cn"))

        // Clear removes primary entry without mutating legacy read-only entry.
        try await store.clear()
        XCTAssertNil(try backend.readData(service: "com.eloxt.fairy", account: "session:https://fairy.eloxt.cn"))
        XCTAssertNotNil(try backend.readData(service: "fairy", account: KeychainTokenStore.legacyRefreshAccount))
    }
}
