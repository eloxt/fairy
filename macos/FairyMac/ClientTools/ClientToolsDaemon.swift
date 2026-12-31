import AppKit
import FairyCore
import Foundation
import Network
import os

// MARK: - Production URLSession WebSocket Adapter

/// Production `URLSessionWebSocketTask` connection wrapper with 4 MiB frame cap and HTTP 401 detection.
public final class URLSessionClientToolsWebSocketConnection: ClientToolsWebSocketConnection, @unchecked Sendable {
    private let task: URLSessionWebSocketTask
    private let session: URLSession

    public init(task: URLSessionWebSocketTask, session: URLSession) {
        self.task = task
        self.session = session
    }

    public func receive() async throws -> Data {
        do {
            let message = try await task.receive()
            switch message {
            case .data(let data):
                return data
            case .string(let text):
                return Data(text.utf8)
            @unknown default:
                throw ClientToolsWebSocketError.transportFailure("Unsupported WebSocket frame type")
            }
        } catch {
            if let httpResponse = task.response as? HTTPURLResponse, httpResponse.statusCode == 401 {
                throw ClientToolsWebSocketError.unauthorized(statusCode: 401)
            }
            if let urlError = error as? URLError, urlError.code == .userAuthenticationRequired {
                throw ClientToolsWebSocketError.unauthorized(statusCode: 401)
            }
            throw error
        }
    }

    public func send(_ data: Data) async throws {
        if let text = String(data: data, encoding: .utf8) {
            try await task.send(.string(text))
        } else {
            try await task.send(.data(data))
        }
    }

    public func sendPing() async throws {
        let gate = OSAllocatedUnfairLock<CheckedContinuation<Void, Error>?>(initialState: nil)
        let settled = OSAllocatedUnfairLock(initialState: false)
        let resumeOnce: @Sendable (Result<Void, Error>) -> Void = { result in
            let cont: CheckedContinuation<Void, Error>? = gate.withLock { stored in
                let shouldSettle = settled.withLock { flag -> Bool in
                    if flag { return false }
                    flag = true
                    return true
                }
                guard shouldSettle else { return nil }
                let out = stored
                stored = nil
                return out
            }
            cont?.resume(with: result)
        }

        try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Void, Error>) in
                let alreadySettled = gate.withLock { stored -> Bool in
                    if settled.withLock({ $0 }) || Task.isCancelled {
                        return true
                    }
                    stored = continuation
                    return false
                }
                if alreadySettled {
                    continuation.resume(throwing: CancellationError())
                    return
                }
                task.sendPing { error in
                    if let error {
                        resumeOnce(.failure(error))
                    } else {
                        resumeOnce(.success(()))
                    }
                }
            }
        } onCancel: {
            resumeOnce(.failure(CancellationError()))
        }
    }

    public func close(code: URLSessionWebSocketTask.CloseCode, reason: String?) async {
        let reasonData = reason.map { Data($0.utf8) }
        task.cancel(with: code, reason: reasonData)
        if code == .normalClosure {
            session.finishTasksAndInvalidate()
        } else {
            // Abnormal/timeout closure: immediately abort any in-flight ping/read/write callbacks.
            session.invalidateAndCancel()
        }
    }
}

/// Production `ClientToolsWebSocketFactory` backed by ephemeral `URLSession` honoring system proxy settings
/// and strict header-only auth (zero `Origin` header, zero query token).
public final class URLSessionClientToolsWebSocketFactory: ClientToolsWebSocketFactory, @unchecked Sendable {
    private let configurationFactory: @Sendable () -> URLSessionConfiguration

    public init(
        configurationFactory: @escaping @Sendable () -> URLSessionConfiguration = {
            let config = URLSessionConfiguration.ephemeral
            config.httpShouldSetCookies = false
            config.httpCookieAcceptPolicy = .never
            config.waitsForConnectivity = false
            config.timeoutIntervalForRequest = 15
            config.timeoutIntervalForResource = 0
            return config
        }
    ) {
        self.configurationFactory = configurationFactory
    }

    public func connect(
        request: URLRequest,
        maximumMessageSize: Int
    ) async throws -> any ClientToolsWebSocketConnection {
        let config = configurationFactory()
        let delegate = HandshakeDelegate()
        let session = URLSession(configuration: config, delegate: delegate, delegateQueue: nil)
        let wsTask = session.webSocketTask(with: request)
        wsTask.maximumMessageSize = maximumMessageSize
        wsTask.resume()

        do {
            try await delegate.waitForOpen()
            return URLSessionClientToolsWebSocketConnection(task: wsTask, session: session)
        } catch {
            wsTask.cancel(with: .abnormalClosure, reason: nil)
            session.invalidateAndCancel()
            throw error
        }
    }

    private final class HandshakeDelegate: NSObject, URLSessionWebSocketDelegate, @unchecked Sendable {
        private struct State {
            var outcome: Result<Void, Error>?
            var continuation: CheckedContinuation<Void, Error>?
        }

        private let state = OSAllocatedUnfairLock(initialState: State())

        func waitForOpen() async throws {
            try await withTaskCancellationHandler {
                try await withCheckedThrowingContinuation { continuation in
                    let immediate: Result<Void, Error>? = state.withLock { s in
                        if let existing = s.outcome {
                            return existing
                        }
                        s.continuation = continuation
                        return nil
                    }
                    if let immediate {
                        continuation.resume(with: immediate)
                    }
                }
            } onCancel: {
                self.finish(with: .failure(CancellationError()))
            }
        }

        func urlSession(
            _ session: URLSession,
            webSocketTask: URLSessionWebSocketTask,
            didOpenWithProtocol protocol: String?
        ) {
            finish(with: .success(()))
        }

        func urlSession(
            _ session: URLSession,
            task: URLSessionTask,
            didCompleteWithError error: Error?
        ) {
            if let http = task.response as? HTTPURLResponse, http.statusCode == 401 {
                finish(with: .failure(ClientToolsWebSocketError.unauthorized(statusCode: 401)))
                return
            }
            if let urlError = error as? URLError, urlError.code == .userAuthenticationRequired {
                finish(with: .failure(ClientToolsWebSocketError.unauthorized(statusCode: 401)))
                return
            }
            if let error {
                finish(with: .failure(error))
            } else {
                finish(with: .failure(ClientToolsWebSocketError.disconnected(code: nil, reason: "Handshake closed")))
            }
        }

        private func finish(with result: Result<Void, Error>) {
            let cont: CheckedContinuation<Void, Error>? = state.withLock { s in
                guard s.outcome == nil else { return nil }
                s.outcome = result
                let waiting = s.continuation
                s.continuation = nil
                return waiting
            }
            cont?.resume(with: result)
        }
    }
}

// MARK: - Single-Flight Token Refresher

private actor SingleFlightTokenRefresher {
    private let provider: any ClientToolsTokenProvider
    private var inFlight: Task<String, Error>?

    init(provider: any ClientToolsTokenProvider) {
        self.provider = provider
    }

    func refresh() async throws -> String {
        if let existing = inFlight {
            return try await existing.value
        }
        let provider = self.provider
        let task = Task<String, Error> {
            try await provider.refreshAccessToken()
        }
        inFlight = task
        do {
            let token = try await task.value
            inFlight = nil
            return token
        } catch {
            inFlight = nil
            throw error
        }
    }
}

// MARK: - Bounded Outbound Frame Queue (Priority-Preserving 64-Frame Cap)

private struct OutboundFrame: Sendable {
    let type: ClientToolsWSMessageType
    let data: Data
}

private final class BoundedOutboundQueue: @unchecked Sendable {
    private struct State {
        var buffer: [OutboundFrame] = []
        var closed = false
        var waiters: [CheckedContinuation<OutboundFrame?, Never>] = []
    }

    let capacity: Int
    private let state = OSAllocatedUnfairLock(initialState: State())

    init(capacity: Int = ClientToolsProtocolConstants.defaultOutboundQueueCapacity) {
        self.capacity = max(1, capacity)
    }

    /// Enqueues a frame. Returns `true` ONLY when the frame was delivered or buffered, and `false`
    /// when dropped or rejected because the queue is closed or saturated with higher-priority frames.
    ///
    /// Eviction order when full:
    /// 1. Incoming `tool_progress` is dropped immediately (`false`).
    /// 2. Incoming critical frame evicts the oldest `tool_progress`.
    /// 3. If no `tool_progress` exists, evicts the oldest periodic frame (`heartbeat` / `capabilities_update`).
    /// 4. If still full (all slots hold `tool_result`/`hello`), returns `false` so caller can recycle the stalled socket.
    @discardableResult
    func enqueue(_ frame: OutboundFrame) -> Bool {
        let outcome: (accepted: Bool, waiter: CheckedContinuation<OutboundFrame?, Never>?) = state.withLock { s in
            guard !s.closed else { return (false, nil) }
            if !s.waiters.isEmpty {
                return (true, s.waiters.removeFirst())
            }
            if s.buffer.count >= capacity {
                if frame.type.isProgressFrame {
                    return (false, nil)
                }
                if let progressIdx = s.buffer.firstIndex(where: { $0.type.isProgressFrame }) {
                    s.buffer.remove(at: progressIdx)
                } else if let periodicIdx = s.buffer.firstIndex(where: {
                    $0.type == .heartbeat || $0.type == .capabilitiesUpdate
                }) {
                    s.buffer.remove(at: periodicIdx)
                } else {
                    return (false, nil)
                }
            }
            s.buffer.append(frame)
            return (true, nil)
        }

        if let waiter = outcome.waiter {
            waiter.resume(returning: frame)
        }
        return outcome.accepted
    }

    func dequeue() async -> OutboundFrame? {
        await withTaskCancellationHandler {
            await withCheckedContinuation { continuation in
                let immediate: (resume: Bool, frame: OutboundFrame?) = state.withLock { s in
                    if !s.buffer.isEmpty {
                        return (true, s.buffer.removeFirst())
                    }
                    if s.closed {
                        return (true, nil)
                    }
                    s.waiters.append(continuation)
                    return (false, nil)
                }
                if immediate.resume {
                    continuation.resume(returning: immediate.frame)
                }
            }
        } onCancel: {
            self.close()
        }
    }

    func close() {
        let pending: [CheckedContinuation<OutboundFrame?, Never>] = state.withLock { s in
            s.closed = true
            s.buffer.removeAll()
            let list = s.waiters
            s.waiters.removeAll()
            return list
        }
        for waiter in pending {
            waiter.resume(returning: nil)
        }
    }
}

// MARK: - Daemon Configuration & Connection State

public struct ClientToolsDaemonConfig: Sendable {
    public let baseURL: String
    public let instanceID: String
    public let heartbeatInterval: TimeInterval
    public let pingTimeout: TimeInterval
    public let initialBackoff: TimeInterval
    public let maxBackoff: TimeInterval
    public let maxConsecutiveUnauthorizedRefreshes: Int
    public let callDedupeTTL: TimeInterval
    public let preCancelTombstoneTTL: TimeInterval
    public let maximumMessageSize: Int
    public let outboundQueueCapacity: Int
    public let installSystemWakeHooks: Bool
    public let jitterProvider: @Sendable () -> Double

    public init(
        baseURL: String,
        instanceID: String,
        heartbeatInterval: TimeInterval = ClientToolsProtocolConstants.defaultHeartbeatIntervalSeconds,
        pingTimeout: TimeInterval = ClientToolsProtocolConstants.defaultPingTimeoutSeconds,
        initialBackoff: TimeInterval = 1.0,
        maxBackoff: TimeInterval = 30.0,
        maxConsecutiveUnauthorizedRefreshes: Int = 5,
        callDedupeTTL: TimeInterval = ClientToolsProtocolConstants.defaultCallDedupeTTLSeconds,
        preCancelTombstoneTTL: TimeInterval = ClientToolsProtocolConstants.defaultPreCancelTTLSeconds,
        maximumMessageSize: Int = ClientToolsProtocolConstants.maxMessageSizeBytes,
        outboundQueueCapacity: Int = ClientToolsProtocolConstants.defaultOutboundQueueCapacity,
        installSystemWakeHooks: Bool = true,
        jitterProvider: @escaping @Sendable () -> Double = { Double.random(in: 0.0...1.0) }
    ) {
        self.baseURL = baseURL
        self.instanceID = instanceID
        self.heartbeatInterval = max(0.05, heartbeatInterval)
        self.pingTimeout = max(0.05, pingTimeout)
        self.initialBackoff = max(0.005, initialBackoff)
        self.maxBackoff = max(self.initialBackoff, maxBackoff)
        self.maxConsecutiveUnauthorizedRefreshes = max(1, maxConsecutiveUnauthorizedRefreshes)
        self.callDedupeTTL = max(1.0, callDedupeTTL)
        self.preCancelTombstoneTTL = max(1.0, preCancelTombstoneTTL)
        self.maximumMessageSize = max(64 * 1024, maximumMessageSize)
        self.outboundQueueCapacity = max(4, outboundQueueCapacity)
        self.installSystemWakeHooks = installSystemWakeHooks
        self.jitterProvider = jitterProvider
    }
}

// MARK: - ClientToolsDaemon

/// Persistent pure-Swift 6 WebSocket daemon for `/v1/client-tools/ws`.
///
/// Protocol & security guarantees:
/// - Header-only authentication: `Authorization: Bearer <token>`, `X-Fairy-Client-Instance-ID`,
///   dynamic `Accept-Language`. Zero query tokens; `Origin` header is explicitly stripped.
/// - `maximumMessageSize = 4 MiB`; bounded 64-frame outbound queue prioritizing critical frames.
/// - Automatic `hello` -> `hello_ack`, live `capabilities_update`, 45s `heartbeat` + WS Ping.
/// - Exponential backoff `1s -> 2s -> 4s -> 8s -> 16s -> 30s` (`+/- 20%` jitter).
/// - HTTP 401 triggers single-flight token refresh followed by immediate reconnect.
/// - System wake (`NSWorkspace.didWakeNotification`), app activation
///   (`NSApplication.didBecomeActiveNotification`), and `NWPathMonitor` recovery trigger
///   `kickReconnect()` with zero backoff wait.
/// - On transient disconnect: cancels in-flight foreground `tool_invoke` calls while preserving
///   background `shell_exec` sessions (10-minute TTL) so `shell_output` / `shell_kill` continue
///   to function after reconnect. Full `stop()` shuts down all sessions.
public actor ClientToolsDaemon {
    private let config: ClientToolsDaemonConfig
    private let tokenProvider: any ClientToolsTokenProvider
    private let tokenRefresher: SingleFlightTokenRefresher
    private let wsFactory: any ClientToolsWebSocketFactory
    private let languageProvider: any ClientToolsLanguageProvider
    private let capabilitiesProvider: @Sendable () -> ClientCapabilitiesDTO
    private let executor: any ClientToolsToolExecutor
    private let onConnectedChange: (@Sendable (Bool) -> Void)?
    private let onHelloAck: (@Sendable (WSHelloAckPayload) -> Void)?

    private var isStarted = false
    private var isStopping = false
    private var stoppingTask: Task<Void, Never>?
    private var isConnectedState = false
    private var loopTask: Task<Void, Never>?
    private var activeConnection: (any ClientToolsWebSocketConnection)?
    private var activeQueue: BoundedOutboundQueue?
    private var effectiveHeartbeatInterval: TimeInterval
    private var lastHelloAck: WSHelloAckPayload?
    private var consecutiveUnauthorizedRefreshes = 0

    private var recentCallIDs: [String: Date] = [:]
    private var preCanceledCallIDs: [String: Date] = [:]
    private var preCanceledApprovalIDs: [String: Date] = [:]
    private var inFlightCallTasks: [String: Task<Void, Never>] = [:]
    private var inFlightQRTasks: [String: (token: UUID, task: Task<Void, Never>)] = [:]
    private var approvalToCallID: [String: String] = [:]

    private var backoffWakeContinuation: CheckedContinuation<Bool, Never>?
    private var backoffTimerTask: Task<Void, Never>?
    private var backoffGeneration: UInt64 = 0
    private var pendingKick = false
    private let hookHolder = OSAllocatedUnfairLock<HookCleanupBox?>(initialState: nil)

    deinit {
        let box = hookHolder.withLock { stored -> HookCleanupBox? in
            let current = stored
            stored = nil
            return current
        }
        box?.cleanup()
    }

    public init(
        config: ClientToolsDaemonConfig,
        tokenProvider: any ClientToolsTokenProvider,
        wsFactory: any ClientToolsWebSocketFactory = URLSessionClientToolsWebSocketFactory(),
        languageProvider: any ClientToolsLanguageProvider = SystemClientToolsLanguageProvider(),
        capabilitiesProvider: @escaping @Sendable () -> ClientCapabilitiesDTO,
        executor: any ClientToolsToolExecutor,
        onConnectedChange: (@Sendable (Bool) -> Void)? = nil,
        onHelloAck: (@Sendable (WSHelloAckPayload) -> Void)? = nil
    ) {
        self.config = config
        self.tokenProvider = tokenProvider
        self.tokenRefresher = SingleFlightTokenRefresher(provider: tokenProvider)
        self.wsFactory = wsFactory
        self.languageProvider = languageProvider
        self.capabilitiesProvider = capabilitiesProvider
        self.executor = executor
        self.onConnectedChange = onConnectedChange
        self.onHelloAck = onHelloAck
        self.effectiveHeartbeatInterval = config.heartbeatInterval
    }

    // MARK: - URL, Request & Backoff Pure Builders

    /// Converts an `http(s)` or `ws(s)` base URL into `/v1/client-tools/ws` with zero query params
    /// or fragment (strictly preventing any credential leakage in URLs).
    public static func buildWebSocketURL(baseURL: String) throws -> URL {
        let trimmed = baseURL.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty, var components = URLComponents(string: trimmed) else {
            throw ClientToolsWebSocketError.invalidServerURL(baseURL)
        }
        guard let host = components.host, !host.isEmpty else {
            throw ClientToolsWebSocketError.invalidServerURL(baseURL)
        }
        switch components.scheme?.lowercased() {
        case "http", "ws":
            components.scheme = "ws"
        case "https", "wss":
            components.scheme = "wss"
        default:
            throw ClientToolsWebSocketError.invalidServerURL(baseURL)
        }

        var path = components.path
        while path.hasSuffix("/") {
            path.removeLast()
        }
        if path.hasSuffix(ClientToolsProtocolConstants.wsEndpointPath) {
            components.path = path
        } else {
            components.path = path + ClientToolsProtocolConstants.wsEndpointPath
        }
        components.query = nil
        components.fragment = nil

        guard let url = components.url else {
            throw ClientToolsWebSocketError.invalidServerURL(baseURL)
        }
        return url
    }

    /// Builds the authenticated WebSocket upgrade `URLRequest` with header-only credentials,
    /// regex-validated `X-Fairy-Client-Instance-ID`, dynamic `Accept-Language`, and NO `Origin`.
    public static func buildWebSocketRequest(
        baseURL: String,
        instanceID: String,
        accessToken: String,
        acceptLanguage: String
    ) throws -> URLRequest {
        let trimmedID = instanceID.trimmingCharacters(in: .whitespacesAndNewlines)
        guard CapabilitiesBuilder.validateInstanceID(trimmedID) else {
            throw ClientToolsWebSocketError.invalidInstanceID(instanceID)
        }
        let trimmedToken = accessToken.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmedToken.isEmpty else {
            throw ClientToolsWebSocketError.missingAccessToken
        }

        let wsURL = try buildWebSocketURL(baseURL: baseURL)
        var request = URLRequest(url: wsURL)
        request.httpMethod = "GET"
        request.setValue("Bearer \(trimmedToken)", forHTTPHeaderField: ClientToolsProtocolConstants.headerAuthorization)
        request.setValue(trimmedID, forHTTPHeaderField: ClientToolsProtocolConstants.headerClientInstanceID)
        let lang = acceptLanguage.trimmingCharacters(in: .whitespacesAndNewlines)
        request.setValue(lang.isEmpty ? "en" : lang, forHTTPHeaderField: ClientToolsProtocolConstants.headerAcceptLanguage)
        // Explicitly strip Origin so desktop clients are never treated as browser cross-origin upgrades.
        request.setValue(nil, forHTTPHeaderField: ClientToolsProtocolConstants.headerOrigin)
        return request
    }

    /// Computes exponential backoff (`1s -> 2s -> 4s -> 8s -> 16s -> 30s`) with `+/- 20%` jitter.
    public static func reconnectDelay(
        attempt: Int,
        initial: TimeInterval = 1.0,
        maxDelay: TimeInterval = 30.0,
        jitter: @Sendable () -> Double = { Double.random(in: 0.0...1.0) }
    ) -> TimeInterval {
        let safeInitial = max(0.001, initial)
        let safeMax = max(safeInitial, maxDelay)
        let clampedAttempt = max(0, min(attempt, 30))

        var delay = safeInitial
        for _ in 0..<clampedAttempt {
            if delay >= safeMax / 2.0 {
                delay = safeMax
                break
            }
            delay *= 2.0
        }
        delay = min(delay, safeMax)

        let rawJitter = min(1.0, max(0.0, jitter()))
        let factor = 0.8 + (0.4 * rawJitter)
        return max(0.001, delay * factor)
    }

    // MARK: - Lifecycle

    public var isConnected: Bool {
        isConnectedState
    }

    public var currentHelloAck: WSHelloAckPayload? {
        lastHelloAck
    }

    /// Starts the persistent background WebSocket loop (idempotent, safe against stop/start races).
    public func start() {
        guard !isStarted, !isStopping else { return }
        if let existing = loopTask, !existing.isCancelled {
            return
        }
        isStarted = true
        pendingKick = false
        consecutiveUnauthorizedRefreshes = 0

        if config.installSystemWakeHooks {
            installWakeAndNetworkHooks()
        }

        loopTask = Task { [weak self] in
            await self?.runReconnectLoop()
        }
    }

    /// Stops the daemon, closes the active WebSocket, cancels foreground calls, and shuts down
    /// all managed tool/shell sessions cleanly. Concurrent callers await the same in-flight stop
    /// task so an immediately subsequent `start()` is never silently dropped.
    public func stop() async {
        if let existingStop = stoppingTask {
            await existingStop.value
            return
        }
        guard isStarted || loopTask != nil else { return }
        isStopping = true
        let task = Task { [self] in
            await self.performStop()
        }
        stoppingTask = task
        await task.value
    }

    private func performStop() async {
        defer {
            consecutiveUnauthorizedRefreshes = 0
            isStopping = false
            stoppingTask = nil
        }

        isStarted = false
        pendingKick = false
        lastHelloAck = nil
        recentCallIDs.removeAll()
        preCanceledCallIDs.removeAll()
        preCanceledApprovalIDs.removeAll()

        removeSystemHooks()
        wakeBackoffWaiter(wokenByKick: false)

        let task = loopTask
        loopTask = nil
        task?.cancel()

        let conn = activeConnection
        activeConnection = nil
        let queue = activeQueue
        activeQueue = nil

        queue?.close()
        if let conn {
            await conn.close(code: .normalClosure, reason: "client stopping")
        }

        await cancelAllInFlightCalls()
        await executor.shutdown()
        setConnected(false)

        if let task {
            await task.value
        }
    }

    /// Wakes a sleeping backoff timer immediately (e.g. after macOS sleep/wake, app activation,
    /// or `NWPathMonitor` network recovery).
    public func kickReconnect() {
        guard isStarted, !isConnectedState else { return }
        if backoffWakeContinuation != nil {
            pendingKick = false
            wakeBackoffWaiter(wokenByKick: true)
        } else {
            pendingKick = true
        }
    }

    /// Pushes an immediate `capabilities_update` frame over the active WebSocket connection.
    /// Safe to invoke when offline (the next `hello` handshake reports the latest manifest).
    @discardableResult
    public func updateCapabilities(_ capabilities: ClientCapabilitiesDTO? = nil) -> Bool {
        guard isConnectedState, let queue = activeQueue else {
            return false
        }
        let manifest = capabilities ?? capabilitiesProvider()
        guard let data = try? ClientToolsWSEnvelope.encode(
            type: .capabilitiesUpdate,
            callID: nil,
            payload: manifest
        ) else {
            return false
        }
        return queue.enqueue(OutboundFrame(type: .capabilitiesUpdate, data: data))
    }

    /// Pushes a `browser_session_event` frame over the active WebSocket connection.
    @discardableResult
    public func sendBrowserSessionEvent(_ event: WSBrowserSessionEventPayload) -> Bool {
        guard isConnectedState, let queue = activeQueue else {
            return false
        }
        guard let data = try? ClientToolsWSEnvelope.encode(
            type: .browserSessionEvent,
            callID: nil,
            payload: event
        ), data.count <= ClientToolsProtocolConstants.maxOutboundPayloadBytes else {
            return false
        }
        return queue.enqueue(OutboundFrame(type: .browserSessionEvent, data: data))
    }

    /// Triggers an immediate single-flight access token refresh (used both internally on HTTP 401
    /// and externally if needed).
    public func refreshTokenSingleFlight() async throws -> String {
        try await tokenRefresher.refresh()
    }

    // MARK: - Main Reconnect Loop

    private func runReconnectLoop() async {
        var attempt = 0
        var overrideToken: String?

        while isStarted && !Task.isCancelled {
            let token: String
            do {
                if let refreshed = overrideToken {
                    token = refreshed
                    overrideToken = nil
                } else {
                    token = try await tokenProvider.currentAccessToken()
                }
            } catch {
                let delay = Self.reconnectDelay(
                    attempt: attempt,
                    initial: config.initialBackoff,
                    maxDelay: config.maxBackoff,
                    jitter: config.jitterProvider
                )
                attempt += 1
                if await sleepBackoffOrWake(seconds: delay) {
                    attempt = 0
                }
                continue
            }

            let request: URLRequest
            do {
                request = try Self.buildWebSocketRequest(
                    baseURL: config.baseURL,
                    instanceID: config.instanceID,
                    accessToken: token,
                    acceptLanguage: languageProvider.acceptLanguageHeader()
                )
            } catch {
                // Fatal config error (invalid URL or instance ID) -> retry slowly or stop if cancelled.
                let delay = Self.reconnectDelay(
                    attempt: attempt,
                    initial: config.initialBackoff,
                    maxDelay: config.maxBackoff,
                    jitter: config.jitterProvider
                )
                attempt += 1
                if await sleepBackoffOrWake(seconds: delay) {
                    attempt = 0
                }
                continue
            }

            let connection: any ClientToolsWebSocketConnection
            do {
                connection = try await wsFactory.connect(
                    request: request,
                    maximumMessageSize: config.maximumMessageSize
                )
            } catch let wsError as ClientToolsWebSocketError {
                guard isStarted && !Task.isCancelled else { break }
                if case .unauthorized = wsError {
                    let retryAction = await handleUnauthorizedBackoff(attempt: &attempt)
                    overrideToken = retryAction.overrideToken
                    continue
                }
                let delay = Self.reconnectDelay(
                    attempt: attempt,
                    initial: config.initialBackoff,
                    maxDelay: config.maxBackoff,
                    jitter: config.jitterProvider
                )
                attempt += 1
                if await sleepBackoffOrWake(seconds: delay) {
                    attempt = 0
                }
                continue
            } catch {
                guard isStarted && !Task.isCancelled else { break }
                let delay = Self.reconnectDelay(
                    attempt: attempt,
                    initial: config.initialBackoff,
                    maxDelay: config.maxBackoff,
                    jitter: config.jitterProvider
                )
                attempt += 1
                if await sleepBackoffOrWake(seconds: delay) {
                    attempt = 0
                }
                continue
            }

            guard isStarted && !Task.isCancelled else {
                await connection.close(code: .normalClosure, reason: "client stopping")
                break
            }

            // Connected! Reset backoff attempts (consecutiveUnauthorizedRefreshes resets ONLY on hello_ack).
            attempt = 0
            let sessionOutcome = await runActiveSession(connection: connection)

            // Mark disconnected immediately so UI and kickReconnect() observe offline state
            // before foreground teardown completes.
            setConnected(false)

            // Transient disconnect cleanup: cancel foreground calls, preserve background shell sessions.
            await cancelAllInFlightCalls()
            await executor.cancelForegroundCalls()

            guard isStarted && !Task.isCancelled else { break }

            if case .unauthorized = sessionOutcome {
                let retryAction = await handleUnauthorizedBackoff(attempt: &attempt)
                overrideToken = retryAction.overrideToken
                continue
            }

            let delay = Self.reconnectDelay(
                attempt: attempt,
                initial: config.initialBackoff,
                maxDelay: config.maxBackoff,
                jitter: config.jitterProvider
            )
            attempt += 1
            if await sleepBackoffOrWake(seconds: delay) {
                attempt = 0
            }
        }
    }

    /// Prevents 0ms tight-loop refresh storms when the server persistently rejects HTTP 401.
    /// - First 401 since last `hello_ack`: single-flight refresh & immediate reconnect once.
    /// - Subsequent consecutive 401s: strictly obey exponential backoff before refreshing,
    ///   and stop calling `refreshAccessToken()` once `maxConsecutiveUnauthorizedRefreshes` is reached.
    private func handleUnauthorizedBackoff(attempt: inout Int) async -> (overrideToken: String?, Void) {
        guard isStarted && !Task.isCancelled else { return (nil, ()) }
        if consecutiveUnauthorizedRefreshes == 0 {
            consecutiveUnauthorizedRefreshes = 1
            if let refreshed = try? await tokenRefresher.refresh(), !refreshed.isEmpty {
                attempt = 0
                return (refreshed, ())
            }
        } else {
            let delay = Self.reconnectDelay(
                attempt: attempt,
                initial: config.initialBackoff,
                maxDelay: config.maxBackoff,
                jitter: config.jitterProvider
            )
            attempt += 1
            let woken = await sleepBackoffOrWake(seconds: delay)
            if woken {
                attempt = 0
            }
            guard isStarted && !Task.isCancelled else { return (nil, ()) }
            if consecutiveUnauthorizedRefreshes < config.maxConsecutiveUnauthorizedRefreshes {
                consecutiveUnauthorizedRefreshes += 1
                if let refreshed = try? await tokenRefresher.refresh(), !refreshed.isEmpty {
                    return (refreshed, ())
                }
            }
            return (nil, ())
        }

        guard isStarted && !Task.isCancelled else { return (nil, ()) }
        // First refresh failed or returned empty token -> back off before retrying.
        let delay = Self.reconnectDelay(
            attempt: attempt,
            initial: config.initialBackoff,
            maxDelay: config.maxBackoff,
            jitter: config.jitterProvider
        )
        attempt += 1
        if await sleepBackoffOrWake(seconds: delay) {
            attempt = 0
        }
        return (nil, ())
    }

    private enum SessionOutcome: Sendable {
        case disconnected
        case unauthorized
    }

    private func runActiveSession(connection: any ClientToolsWebSocketConnection) async -> SessionOutcome {
        let queue = BoundedOutboundQueue(capacity: config.outboundQueueCapacity)
        activeConnection = connection
        activeQueue = queue
        effectiveHeartbeatInterval = config.heartbeatInterval
        setConnected(true)

        // Immediately send `hello` frame carrying zero-privacy capabilities.
        if let helloData = try? ClientToolsWSEnvelope.encode(
            type: .hello,
            callID: nil,
            payload: WSHelloPayload(capabilities: capabilitiesProvider())
        ), helloData.count <= ClientToolsProtocolConstants.maxOutboundPayloadBytes {
            queue.enqueue(OutboundFrame(type: .hello, data: helloData))
        }

        let pingTimeout = config.pingTimeout

        let writerTask = Task {
            while !Task.isCancelled {
                guard let frame = await queue.dequeue() else {
                    break
                }
                do {
                    try await connection.send(frame.data)
                } catch {
                    // Synchronously tear down queue & socket so read loop unblocks immediately.
                    queue.close()
                    await connection.close(code: .goingAway, reason: "write failed")
                    break
                }
            }
        }

        let heartbeatTask = Task { [weak self] in
            while !Task.isCancelled {
                guard let self else { break }
                let interval = await self.currentHeartbeatInterval()
                let sleepNs = UInt64(max(0.01, interval) * 1_000_000_000.0)
                do {
                    try await Task.sleep(nanoseconds: sleepNs)
                } catch {
                    break
                }
                guard !Task.isCancelled else { break }
                let sent = await self.enqueueHeartbeat(on: queue)
                if !sent {
                    queue.close()
                    await connection.close(code: .goingAway, reason: "heartbeat enqueue failed")
                    break
                }
                do {
                    try await Self.sendPingWithTimeout(connection: connection, timeout: pingTimeout)
                } catch {
                    queue.close()
                    await connection.close(code: .goingAway, reason: "ping timeout or error")
                    break
                }
            }
        }

        var outcome: SessionOutcome = .disconnected
        while isStarted && !Task.isCancelled {
            do {
                let raw = try await connection.receive()
                await handleInboundFrame(raw, queue: queue, connection: connection)
            } catch let wsError as ClientToolsWebSocketError {
                if case .unauthorized = wsError {
                    outcome = .unauthorized
                }
                break
            } catch {
                break
            }
        }

        // Strict teardown order to prevent deadlocks:
        // 1. Mark disconnected, clear active refs, close queue, and close socket FIRST so every
        //    blocked underlying send/receive/ping callback wakes immediately.
        setConnected(false)
        if activeQueue === queue {
            activeQueue = nil
        }
        activeConnection = nil
        queue.close()
        await connection.close(code: .goingAway, reason: "session ended")

        // 2. Cancel & await background writer and heartbeat tasks cleanly.
        heartbeatTask.cancel()
        writerTask.cancel()
        _ = await writerTask.value
        _ = await heartbeatTask.value

        return outcome
    }

    private static func sendPingWithTimeout(
        connection: any ClientToolsWebSocketConnection,
        timeout: TimeInterval
    ) async throws {
        let timeoutNs = UInt64(max(0.02, timeout) * 1_000_000_000.0)
        try await withThrowingTaskGroup(of: Void.self) { group in
            group.addTask {
                try await connection.sendPing()
            }
            group.addTask {
                try await Task.sleep(nanoseconds: timeoutNs)
                throw ClientToolsWebSocketError.transportFailure("WebSocket ping timed out after \(timeout)s")
            }
            defer { group.cancelAll() }
            try await group.next()
        }
    }

    private func currentHeartbeatInterval() -> TimeInterval {
        effectiveHeartbeatInterval
    }

    private func enqueueHeartbeat(on queue: BoundedOutboundQueue) -> Bool {
        guard let data = try? ClientToolsWSEnvelope.encode(
            type: .heartbeat,
            callID: nil,
            payload: WSHeartbeatPayload(capabilities: capabilitiesProvider())
        ), data.count <= ClientToolsProtocolConstants.maxOutboundPayloadBytes else {
            return false
        }
        return queue.enqueue(OutboundFrame(type: .heartbeat, data: data))
    }

    // MARK: - Inbound Frame Handling

    private func handleInboundFrame(
        _ data: Data,
        queue: BoundedOutboundQueue,
        connection: any ClientToolsWebSocketConnection
    ) async {
        guard let envelope = try? ClientToolsWSEnvelope.decode(from: data) else {
            return
        }

        switch envelope.type {
        case .helloAck:
            if let ack = try? envelope.decodePayload(WSHelloAckPayload.self) {
                lastHelloAck = ack
                // Authentication & session handshake succeeded: reset 401 refresh counter.
                consecutiveUnauthorizedRefreshes = 0
                if ack.heartbeatIntervalSeconds > 0 {
                    // Only adopt server interval when configured with production-scale intervals,
                    // preserving tight test intervals when explicitly configured shorter.
                    if config.heartbeatInterval >= 5.0 {
                        effectiveHeartbeatInterval = TimeInterval(ack.heartbeatIntervalSeconds)
                    }
                }
                onHelloAck?(ack)
            }

        case .heartbeatAck:
            break

        case .toolInvoke:
            guard let invoke = try? envelope.decodePayload(WSToolInvokePayload.self) else {
                return
            }
            let callID = invoke.callID.isEmpty ? (envelope.callID ?? "") : invoke.callID
            guard !callID.isEmpty else { return }

            let normalizedInvoke = WSToolInvokePayload(
                callID: callID,
                approvalID: invoke.approvalID,
                approvalToken: invoke.approvalToken,
                botID: invoke.botID,
                runID: invoke.runID,
                toolName: invoke.toolName,
                mode: invoke.mode,
                expectedHash: invoke.expectedHash,
                arguments: invoke.arguments,
                timeoutMs: invoke.timeoutMs,
                permissionMode: invoke.permissionMode,
                sessionEpoch: invoke.sessionEpoch
            )

            // Reject late tool_invoke frames that were already canceled by an earlier tool_cancel tombstone.
            if isPreCanceled(callID: callID, approvalID: normalizedInvoke.approvalID) {
                let canceledResult = WSToolResultPayload.failure(
                    for: normalizedInvoke,
                    code: "canceled",
                    message: "Local tool invocation was canceled before start."
                )
                await Self.encodeAndEnqueueToolResult(
                    canceledResult,
                    callID: callID,
                    approvalID: normalizedInvoke.approvalID,
                    toolName: normalizedInvoke.toolName,
                    on: queue,
                    connection: connection
                )
                return
            }

            // Deduplicate retried call_id frames within 5-minute TTL and while still in flight.
            guard markCallIfFresh(callID: callID) else {
                return
            }

            if let approvalID = normalizedInvoke.approvalID?.trimmingCharacters(in: .whitespacesAndNewlines),
               !approvalID.isEmpty
            {
                approvalToCallID[approvalID] = callID
            }

            let executor = self.executor
            let task = Task { [weak self] in
                let result = await executor.execute(normalizedInvoke) { progress in
                    let enriched = WSToolProgressPayload(
                        callID: progress.callID.isEmpty ? callID : progress.callID,
                        approvalID: progress.approvalID ?? normalizedInvoke.approvalID,
                        toolName: progress.toolName ?? normalizedInvoke.toolName,
                        status: progress.status,
                        message: progress.message,
                        outputTail: progress.outputTail,
                        elapsedMs: progress.elapsedMs,
                        percent: progress.percent
                    )
                    if let rawProgress = try? ClientToolsWSEnvelope.encode(
                        type: .toolProgress,
                        callID: enriched.callID,
                        payload: enriched
                    ), rawProgress.count <= ClientToolsProtocolConstants.maxOutboundPayloadBytes {
                        queue.enqueue(OutboundFrame(type: .toolProgress, data: rawProgress))
                    }
                }

                await Self.encodeAndEnqueueToolResult(
                    result,
                    callID: callID,
                    approvalID: normalizedInvoke.approvalID,
                    toolName: normalizedInvoke.toolName,
                    on: queue,
                    connection: connection
                )
                await self?.finishInFlightCall(callID: callID, approvalID: normalizedInvoke.approvalID)
            }
            inFlightCallTasks[callID] = task

        case .toolCancel:
            let cancelPayload = (try? envelope.decodePayload(WSToolCancelPayload.self))
                ?? WSToolCancelPayload(callID: envelope.callID ?? "")
            let targetCallID = !cancelPayload.callID.isEmpty
                ? cancelPayload.callID
                : (cancelPayload.approvalID.flatMap { approvalToCallID[$0] } ?? "")

            recordPreCancelTombstone(callID: targetCallID, approvalID: cancelPayload.approvalID)

            if !targetCallID.isEmpty, let task = inFlightCallTasks[targetCallID] {
                task.cancel()
            }
            await executor.cancelCall(callID: targetCallID, approvalID: cancelPayload.approvalID)

        case .browserQRRequest:
            guard let qrReq = try? envelope.decodePayload(WSBrowserQRRequestPayload.self) else {
                return
            }
            let effectiveRequestID = !qrReq.requestID.isEmpty ? qrReq.requestID : (envelope.callID ?? "")
            guard !effectiveRequestID.isEmpty else {
                return
            }
            // Deduplicate concurrent QR capture requests with the same request_id.
            guard inFlightQRTasks[effectiveRequestID] == nil else {
                return
            }

            let clampedTimeoutMs = max(1_000, min(15_000, qrReq.timeoutMs ?? 5_000))
            let normalizedQRReq = WSBrowserQRRequestPayload(
                requestID: effectiveRequestID,
                handoffID: qrReq.handoffID,
                tabID: qrReq.tabID,
                timeoutMs: clampedTimeoutMs
            )

            let executor = self.executor
            let qrTaskToken = UUID()
            let qrTask = Task { [weak self] in
                defer {
                    Task { [weak self] in
                        await self?.finishInFlightQRTask(requestID: effectiveRequestID, token: qrTaskToken)
                    }
                }
                let timeoutNs = UInt64(clampedTimeoutMs) * 1_000_000
                let response: WSBrowserQRResponsePayload = await withTaskGroup(of: WSBrowserQRResponsePayload?.self) { group in
                    group.addTask {
                        var resp = await executor.handleBrowserQRRequest(normalizedQRReq)
                        resp.requestID = effectiveRequestID
                        if resp.handoffID == nil {
                            resp.handoffID = normalizedQRReq.handoffID
                        }
                        return resp
                    }
                    group.addTask {
                        do {
                            try await Task.sleep(nanoseconds: timeoutNs)
                            return WSBrowserQRResponsePayload(
                                requestID: effectiveRequestID,
                                handoffID: normalizedQRReq.handoffID,
                                ok: false,
                                errorCode: "timeout",
                                errorMessage: "Login QR capture timed out after \(clampedTimeoutMs)ms."
                            )
                        } catch {
                            return nil
                        }
                    }
                    while let next = await group.next() {
                        if let resolved = next {
                            group.cancelAll()
                            return resolved
                        }
                    }
                    group.cancelAll()
                    return WSBrowserQRResponsePayload(
                        requestID: effectiveRequestID,
                        handoffID: normalizedQRReq.handoffID,
                        ok: false,
                        errorCode: "canceled",
                        errorMessage: "Login QR capture was canceled."
                    )
                }

                await Self.encodeAndEnqueueBrowserQRResponse(
                    response,
                    requestID: effectiveRequestID,
                    handoffID: qrReq.handoffID,
                    on: queue,
                    connection: connection
                )
            }
            inFlightQRTasks[effectiveRequestID] = (token: qrTaskToken, task: qrTask)

        case .hello, .capabilitiesUpdate, .heartbeat, .toolProgress, .toolResult, .browserSessionEvent, .browserQRResponse, .unknown:
            break
        }
    }

    /// Encodes and enqueues a `tool_result` frame with strict 4 MiB - 4 KiB frame size guard.
    /// Never swallows encode errors or oversized results; if the outbound queue is saturated with
    /// critical frames and cannot accept the result, actively closes the stalled connection.
    private static func encodeAndEnqueueToolResult(
        _ result: WSToolResultPayload,
        callID: String,
        approvalID: String?,
        toolName: String,
        on queue: BoundedOutboundQueue,
        connection: any ClientToolsWebSocketConnection
    ) async {
        var finalResult = result
        if finalResult.callID.isEmpty {
            finalResult.callID = callID
        }
        if finalResult.approvalID == nil {
            finalResult.approvalID = approvalID
        }
        if finalResult.toolName == nil {
            finalResult.toolName = toolName
        }

        let wireData: Data
        do {
            let encoded = try ClientToolsWSEnvelope.encode(
                type: .toolResult,
                callID: finalResult.callID,
                payload: finalResult
            )
            if encoded.count > ClientToolsProtocolConstants.maxOutboundPayloadBytes {
                let oversized = WSToolResultPayload(
                    callID: finalResult.callID,
                    approvalID: finalResult.approvalID,
                    toolName: finalResult.toolName,
                    ok: false,
                    errorCode: "payload_too_large",
                    errorMessage: "Tool result payload (\(encoded.count) bytes) exceeded maximum WebSocket frame budget."
                )
                wireData = (try? ClientToolsWSEnvelope.encode(
                    type: .toolResult,
                    callID: oversized.callID,
                    payload: oversized
                )) ?? Data()
            } else {
                wireData = encoded
            }
        } catch {
            let encodeErr = WSToolResultPayload(
                callID: finalResult.callID,
                approvalID: finalResult.approvalID,
                toolName: finalResult.toolName,
                ok: false,
                errorCode: "encode_failed",
                errorMessage: "Failed to encode tool result payload."
            )
            wireData = (try? ClientToolsWSEnvelope.encode(
                type: .toolResult,
                callID: encodeErr.callID,
                payload: encodeErr
            )) ?? Data()
        }

        guard !wireData.isEmpty else { return }
        if !queue.enqueue(OutboundFrame(type: .toolResult, data: wireData)) {
            // Queue is closed or completely saturated with critical frames -> close blocked socket to converge via reconnect.
            queue.close()
            await connection.close(code: .goingAway, reason: "outbound queue saturated")
        }
    }

    private static func encodeAndEnqueueBrowserQRResponse(
        _ response: WSBrowserQRResponsePayload,
        requestID: String,
        handoffID: String?,
        on queue: BoundedOutboundQueue,
        connection: any ClientToolsWebSocketConnection
    ) async {
        var finalResp = response
        if finalResp.requestID.isEmpty {
            finalResp.requestID = requestID
        }
        if finalResp.handoffID == nil {
            finalResp.handoffID = handoffID
        }

        let wireData: Data
        do {
            let encoded = try ClientToolsWSEnvelope.encode(
                type: .browserQRResponse,
                callID: finalResp.requestID,
                payload: finalResp
            )
            if encoded.count > ClientToolsProtocolConstants.maxOutboundPayloadBytes {
                let oversized = WSBrowserQRResponsePayload(
                    requestID: finalResp.requestID,
                    handoffID: finalResp.handoffID,
                    ok: false,
                    errorCode: "payload_too_large",
                    errorMessage: "Login QR payload exceeded maximum WebSocket frame budget."
                )
                wireData = (try? ClientToolsWSEnvelope.encode(
                    type: .browserQRResponse,
                    callID: oversized.requestID,
                    payload: oversized
                )) ?? Data()
            } else {
                wireData = encoded
            }
        } catch {
            let encodeErr = WSBrowserQRResponsePayload(
                requestID: finalResp.requestID,
                handoffID: finalResp.handoffID,
                ok: false,
                errorCode: "encode_failed",
                errorMessage: "Failed to encode login QR response payload."
            )
            wireData = (try? ClientToolsWSEnvelope.encode(
                type: .browserQRResponse,
                callID: encodeErr.requestID,
                payload: encodeErr
            )) ?? Data()
        }

        guard !wireData.isEmpty else { return }
        if !queue.enqueue(OutboundFrame(type: .browserQRResponse, data: wireData)) {
            queue.close()
            await connection.close(code: .goingAway, reason: "outbound queue saturated")
        }
    }

    private func finishInFlightQRTask(requestID: String, token: UUID) {
        if inFlightQRTasks[requestID]?.token == token {
            inFlightQRTasks.removeValue(forKey: requestID)
        }
    }

    private func recordPreCancelTombstone(callID: String, approvalID: String?) {
        let now = Date()
        prunePreCancelTombstones(now: now)
        let trimmedCall = callID.trimmingCharacters(in: .whitespacesAndNewlines)
        if !trimmedCall.isEmpty {
            preCanceledCallIDs[trimmedCall] = now
        }
        if let trimmedApproval = approvalID?.trimmingCharacters(in: .whitespacesAndNewlines),
           !trimmedApproval.isEmpty
        {
            preCanceledApprovalIDs[trimmedApproval] = now
        }
    }

    private func isPreCanceled(callID: String, approvalID: String?) -> Bool {
        let now = Date()
        prunePreCancelTombstones(now: now)
        let trimmedCall = callID.trimmingCharacters(in: .whitespacesAndNewlines)
        if !trimmedCall.isEmpty && preCanceledCallIDs[trimmedCall] != nil {
            return true
        }
        if let trimmedApproval = approvalID?.trimmingCharacters(in: .whitespacesAndNewlines),
           !trimmedApproval.isEmpty,
           preCanceledApprovalIDs[trimmedApproval] != nil
        {
            return true
        }
        return false
    }

    private func prunePreCancelTombstones(now: Date) {
        let cutoff = now.addingTimeInterval(-config.preCancelTombstoneTTL)
        preCanceledCallIDs = preCanceledCallIDs.filter { $0.value >= cutoff }
        preCanceledApprovalIDs = preCanceledApprovalIDs.filter { $0.value >= cutoff }
    }

    private func markCallIfFresh(callID: String) -> Bool {
        if inFlightCallTasks[callID] != nil {
            return false
        }
        let now = Date()
        let cutoff = now.addingTimeInterval(-config.callDedupeTTL)
        recentCallIDs = recentCallIDs.filter { $0.value >= cutoff }
        if recentCallIDs[callID] != nil {
            return false
        }
        recentCallIDs[callID] = now
        return true
    }

    private func finishInFlightCall(callID: String, approvalID: String?) {
        inFlightCallTasks.removeValue(forKey: callID)
        if let approvalID, approvalToCallID[approvalID] == callID {
            approvalToCallID.removeValue(forKey: approvalID)
        }
    }

    private func cancelAllInFlightCalls() async {
        let tasks = Array(inFlightCallTasks.values)
        inFlightCallTasks.removeAll()
        approvalToCallID.removeAll()
        let qrEntries = Array(inFlightQRTasks.values)
        inFlightQRTasks.removeAll()
        for task in tasks {
            task.cancel()
        }
        for entry in qrEntries {
            entry.task.cancel()
        }
    }

    // MARK: - Backoff Sleep & System Wake Hooks

    /// Sleeps for `seconds` or until woken early by `kickReconnect()` / `stop()`.
    /// Returns `true` when woken by `kickReconnect()` so the reconnect loop resets backoff attempt to 0.
    private func sleepBackoffOrWake(seconds: TimeInterval) async -> Bool {
        guard isStarted && !Task.isCancelled else { return false }
        if pendingKick {
            pendingKick = false
            return true
        }
        let sleepNs = UInt64(max(0.001, seconds) * 1_000_000_000.0)
        backoffGeneration &+= 1
        let gen = backoffGeneration
        backoffTimerTask?.cancel()
        backoffTimerTask = nil

        return await withTaskCancellationHandler {
            await withCheckedContinuation { (continuation: CheckedContinuation<Bool, Never>) in
                if pendingKick {
                    pendingKick = false
                    continuation.resume(returning: true)
                    return
                }
                if !isStarted || Task.isCancelled {
                    continuation.resume(returning: false)
                    return
                }
                backoffWakeContinuation = continuation
                backoffTimerTask = Task { [weak self] in
                    do {
                        try await Task.sleep(nanoseconds: sleepNs)
                    } catch {
                        return
                    }
                    await self?.wakeBackoffWaiter(expectedGeneration: gen, wokenByKick: false)
                }
            }
        } onCancel: {
            Task { [weak self] in
                await self?.wakeBackoffWaiter(expectedGeneration: gen, wokenByKick: false)
            }
        }
    }

    private func wakeBackoffWaiter(expectedGeneration: UInt64? = nil, wokenByKick: Bool) {
        if let expectedGeneration, expectedGeneration != backoffGeneration {
            return
        }
        backoffTimerTask?.cancel()
        backoffTimerTask = nil
        if let continuation = backoffWakeContinuation {
            backoffWakeContinuation = nil
            continuation.resume(returning: wokenByKick)
        }
    }

    private func setConnected(_ connected: Bool) {
        guard isConnectedState != connected else { return }
        isConnectedState = connected
        onConnectedChange?(connected)
    }

    private func installWakeAndNetworkHooks() {
        removeSystemHooks()

        let monitor = NWPathMonitor()
        let monitorQueue = DispatchQueue(label: "com.eloxt.fairy.clienttools.nwpath", qos: .utility)

        struct NetworkBaseline: Sendable {
            var initialized = false
            var satisfied = false
            var interfaceTypes: Set<NWInterface.InterfaceType> = []
        }
        let baseline = OSAllocatedUnfairLock(initialState: NetworkBaseline())

        monitor.pathUpdateHandler = { [weak self] path in
            let nowSatisfied = path.status == .satisfied
            let nowInterfaces = Set(path.availableInterfaces.map(\.type))
            let shouldKick = baseline.withLock { prev -> Bool in
                if !prev.initialized {
                    prev.initialized = true
                    prev.satisfied = nowSatisfied
                    prev.interfaceTypes = nowInterfaces
                    return false
                }
                let recoveredFromOffline = !prev.satisfied && nowSatisfied
                let switchedActiveInterface = prev.satisfied && nowSatisfied
                    && !nowInterfaces.isEmpty
                    && prev.interfaceTypes != nowInterfaces
                prev.satisfied = nowSatisfied
                prev.interfaceTypes = nowInterfaces
                return recoveredFromOffline || switchedActiveInterface
            }
            if shouldKick {
                Task { [weak self] in
                    await self?.kickReconnect()
                }
            }
        }
        monitor.start(queue: monitorQueue)

        let wakeToken = NSWorkspace.shared.notificationCenter.addObserver(
            forName: NSWorkspace.didWakeNotification,
            object: nil,
            queue: nil
        ) { [weak self] _ in
            Task { [weak self] in
                await self?.kickReconnect()
            }
        }

        let activeToken = NotificationCenter.default.addObserver(
            forName: NSApplication.didBecomeActiveNotification,
            object: nil,
            queue: nil
        ) { [weak self] _ in
            Task { [weak self] in
                await self?.kickReconnect()
            }
        }

        let box = HookCleanupBox(
            monitor: monitor,
            wakeToken: wakeToken,
            activeToken: activeToken
        )
        let previous = hookHolder.withLock { stored -> HookCleanupBox? in
            let old = stored
            stored = box
            return old
        }
        previous?.cleanup()
    }

    private func removeSystemHooks() {
        let box = hookHolder.withLock { stored -> HookCleanupBox? in
            let old = stored
            stored = nil
            return old
        }
        box?.cleanup()
    }
}

private final class HookCleanupBox: @unchecked Sendable {
    private let monitor: NWPathMonitor
    private let wakeToken: any NSObjectProtocol
    private let activeToken: any NSObjectProtocol
    private let cleaned = OSAllocatedUnfairLock(initialState: false)

    init(
        monitor: NWPathMonitor,
        wakeToken: any NSObjectProtocol,
        activeToken: any NSObjectProtocol
    ) {
        self.monitor = monitor
        self.wakeToken = wakeToken
        self.activeToken = activeToken
    }

    func cleanup() {
        let shouldClean = cleaned.withLock { flag -> Bool in
            if flag { return false }
            flag = true
            return true
        }
        guard shouldClean else { return }
        monitor.cancel()
        NSWorkspace.shared.notificationCenter.removeObserver(wakeToken)
        NotificationCenter.default.removeObserver(activeToken)
    }
}
