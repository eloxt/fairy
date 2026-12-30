import Foundation

public struct AuthCredentials: Sendable, Codable, Equatable {
    public let accessToken: String
    public let accessExpiresAt: Date
    public let refreshToken: String
    public let refreshExpiresAt: Date
    public let deviceID: String
    public let userID: String

    public init(
        accessToken: String,
        accessExpiresAt: Date,
        refreshToken: String,
        refreshExpiresAt: Date,
        deviceID: String,
        userID: String
    ) {
        self.accessToken = accessToken
        self.accessExpiresAt = accessExpiresAt
        self.refreshToken = refreshToken
        self.refreshExpiresAt = refreshExpiresAt
        self.deviceID = deviceID
        self.userID = userID
    }
}

/// Injectable token persistence protocol.
/// `FairyApp` implements this with Keychain (`kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly`).
public protocol SecureTokenStore: Sendable {
    func load() async throws -> AuthCredentials?
    func save(_ credentials: AuthCredentials) async throws
    func clear() async throws
}

/// In-memory token store for deterministic unit tests.
public actor InMemoryTokenStore: SecureTokenStore {
    private var credentials: AuthCredentials?

    public init(initial: AuthCredentials? = nil) {
        self.credentials = initial
    }

    public func load() async throws -> AuthCredentials? {
        credentials
    }

    public func save(_ credentials: AuthCredentials) async throws {
        self.credentials = credentials
    }

    public func clear() async throws {
        credentials = nil
    }
}

/// Manages access/refresh tokens with strict single-flight refresh semantics:
/// N concurrent 401 responses trigger strictly 1 `POST /v1/auth/refresh` call.
public actor AuthTokenActor {
    public typealias RefreshHandler = @Sendable (_ refreshToken: String, _ deviceID: String) async throws -> AuthCredentials

    private let store: any SecureTokenStore
    private var refreshHandler: RefreshHandler?
    private var cachedCredentials: AuthCredentials?
    private var hasLoadedStore = false
    private var inFlightRefresh: Task<AuthCredentials, Error>?

    public init(store: any SecureTokenStore, refreshHandler: RefreshHandler? = nil) {
        self.store = store
        self.refreshHandler = refreshHandler
    }

    public func setRefreshHandler(_ handler: @escaping RefreshHandler) {
        self.refreshHandler = handler
    }

    public func currentCredentials() async throws -> AuthCredentials? {
        try await ensureLoaded()
        return cachedCredentials
    }

    public func updateCredentials(_ credentials: AuthCredentials) async throws {
        hasLoadedStore = true
        cachedCredentials = credentials
        try await store.save(credentials)
    }

    public func clearCredentials() async {
        hasLoadedStore = true
        cachedCredentials = nil
        inFlightRefresh?.cancel()
        inFlightRefresh = nil
        try? await store.clear()
    }

    /// Returns a valid access token, triggering a single-flight refresh if within `leewaySeconds` of expiry.
    public func validAccessToken(now: Date = Date(), leewaySeconds: TimeInterval = 30) async throws -> String {
        try await ensureLoaded()
        guard let creds = cachedCredentials else {
            throw FairyAPIError.unauthorized
        }
        if creds.accessExpiresAt.timeIntervalSince(now) > leewaySeconds && !creds.accessToken.isEmpty {
            return creds.accessToken
        }
        return try await refreshAfterUnauthorized(failedAccessToken: creds.accessToken)
    }

    /// Performs single-flight token refresh after a 401 response.
    /// - If another task already rotated the token away from `failedAccessToken`, returns the new token immediately.
    /// - If a refresh is currently in flight, awaits the shared task without issuing another network request.
    /// - On failure, clears stale credentials and throws `FairyAPIError.unauthorized`.
    public func refreshAfterUnauthorized(failedAccessToken: String?) async throws -> String {
        try await ensureLoaded()

        // If another concurrent caller already succeeded and rotated the access token, reuse it immediately.
        if let current = cachedCredentials,
           let failed = failedAccessToken,
           !current.accessToken.isEmpty,
           current.accessToken != failed {
            return current.accessToken
        }

        // Join existing single-flight refresh if one is already running.
        if let existing = inFlightRefresh {
            do {
                let refreshed = try await existing.value
                return refreshed.accessToken
            } catch {
                throw FairyAPIError.unauthorized
            }
        }

        guard let current = cachedCredentials, !current.refreshToken.isEmpty else {
            await clearCredentials()
            throw FairyAPIError.unauthorized
        }
        guard let handler = refreshHandler else {
            await clearCredentials()
            throw FairyAPIError.unauthorized
        }

        let refreshToken = current.refreshToken
        let deviceID = current.deviceID

        let task = Task<AuthCredentials, Error> {
            try await handler(refreshToken, deviceID)
        }
        inFlightRefresh = task

        do {
            let refreshed = try await task.value
            // Commit credentials BEFORE clearing inFlightRefresh so late-arriving 401s see the rotated token.
            cachedCredentials = refreshed
            hasLoadedStore = true
            try? await store.save(refreshed)
            inFlightRefresh = nil
            return refreshed.accessToken
        } catch {
            cachedCredentials = nil
            hasLoadedStore = true
            try? await store.clear()
            inFlightRefresh = nil
            throw FairyAPIError.unauthorized
        }
    }

    private func ensureLoaded() async throws {
        guard !hasLoadedStore else { return }
        cachedCredentials = try await store.load()
        hasLoadedStore = true
    }
}
