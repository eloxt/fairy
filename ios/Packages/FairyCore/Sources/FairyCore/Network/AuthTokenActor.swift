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
    private var authGeneration: UInt64 = 0
    private var inFlightRefresh: Task<AuthCredentials, Error>?
    private var inFlightRefreshGeneration: UInt64 = 0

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
        authGeneration &+= 1
        let gen = authGeneration
        inFlightRefresh?.cancel()
        inFlightRefresh = nil
        hasLoadedStore = true
        cachedCredentials = credentials
        try await store.save(credentials)
        // If another credential mutation happened while awaiting store.save, reconcile store to latest state.
        await reconcileStoreIfSuperseded(since: gen)
    }

    public func clearCredentials() async {
        authGeneration &+= 1
        let gen = authGeneration
        hasLoadedStore = true
        cachedCredentials = nil
        inFlightRefresh?.cancel()
        inFlightRefresh = nil
        try? await store.clear()
        await reconcileStoreIfSuperseded(since: gen)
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
    /// - Uses `authGeneration` fencing so an in-flight refresh can NEVER resurrect logged-out credentials
    ///   or overwrite a newly switched account's credentials.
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
            let joinedGen = authGeneration
            do {
                let refreshed = try await existing.value
                guard joinedGen == authGeneration, !Task.isCancelled else {
                    throw FairyAPIError.unauthorized
                }
                return refreshed.accessToken
            } catch {
                throw Self.classifiedRefreshFailure(error).propagatedError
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

        let gen = authGeneration
        let refreshToken = current.refreshToken
        let deviceID = current.deviceID

        let task = Task<AuthCredentials, Error> {
            try await handler(refreshToken, deviceID)
        }
        inFlightRefresh = task
        inFlightRefreshGeneration = gen

        do {
            let refreshed = try await task.value
            if inFlightRefreshGeneration == gen {
                inFlightRefresh = nil
            }
            guard gen == authGeneration, !Task.isCancelled else {
                throw FairyAPIError.unauthorized
            }
            // Commit credentials only when generation still matches.
            cachedCredentials = refreshed
            hasLoadedStore = true
            try? await store.save(refreshed)
            if gen != authGeneration {
                // Reconcile store if logout/switch occurred while store.save was awaiting.
                await reconcileStoreIfSuperseded(since: gen)
                throw FairyAPIError.unauthorized
            }
            return refreshed.accessToken
        } catch {
            if inFlightRefreshGeneration == gen {
                inFlightRefresh = nil
            }
            let classification = Self.classifiedRefreshFailure(error)
            // Preserve stored credentials on transient transport/offline/5xx/cancellation errors.
            // Only clear credentials on definitive auth invalidation (e.g. 401/403 account disabled/rejected).
            if classification.shouldClearCredentials, gen == authGeneration {
                authGeneration &+= 1
                let clearGen = authGeneration
                cachedCredentials = nil
                hasLoadedStore = true
                try? await store.clear()
                await reconcileStoreIfSuperseded(since: clearGen)
            }
            throw classification.propagatedError
        }
    }

    private struct RefreshErrorClassification {
        let shouldClearCredentials: Bool
        let propagatedError: Error
    }

    private static func classifiedRefreshFailure(_ error: Error) -> RefreshErrorClassification {
        if error is CancellationError {
            return RefreshErrorClassification(shouldClearCredentials: false, propagatedError: error)
        }
        if error is URLError {
            return RefreshErrorClassification(shouldClearCredentials: false, propagatedError: error)
        }
        if let apiError = error as? FairyAPIError {
            switch apiError {
            case .transportError:
                return RefreshErrorClassification(shouldClearCredentials: false, propagatedError: apiError)
            case .httpError(let statusCode, let apiErr):
                if statusCode == 403 {
                    let isAccountGate = apiErr?.code == .accountDisabled || apiErr?.code == .accountRejected
                    return RefreshErrorClassification(
                        shouldClearCredentials: isAccountGate,
                        propagatedError: apiError
                    )
                }
                if statusCode >= 500 || statusCode == 408 || statusCode == 429 {
                    return RefreshErrorClassification(shouldClearCredentials: false, propagatedError: apiError)
                }
                return RefreshErrorClassification(shouldClearCredentials: true, propagatedError: FairyAPIError.unauthorized)
            case .unauthorized, .missingCredentials:
                return RefreshErrorClassification(shouldClearCredentials: true, propagatedError: FairyAPIError.unauthorized)
            case .decodingError, .invalidServerURL, .invalidPathParameter, .invalidMultipartFile:
                return RefreshErrorClassification(shouldClearCredentials: false, propagatedError: apiError)
            }
        }
        return RefreshErrorClassification(shouldClearCredentials: true, propagatedError: FairyAPIError.unauthorized)
    }

    private func reconcileStoreIfSuperseded(since initialGen: UInt64) async {
        var lastSyncedGen = initialGen
        while lastSyncedGen != authGeneration {
            let targetGen = authGeneration
            let latest = cachedCredentials
            if let latest {
                try? await store.save(latest)
            } else {
                try? await store.clear()
            }
            lastSyncedGen = targetGen
        }
    }

    private func ensureLoaded() async throws {
        guard !hasLoadedStore else { return }
        let gen = authGeneration
        let loaded = try await store.load()
        guard gen == authGeneration, !hasLoadedStore else { return }
        cachedCredentials = loaded
        hasLoadedStore = true
    }
}
