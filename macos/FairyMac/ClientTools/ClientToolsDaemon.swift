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
        try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Void, Error>) in
            task.sendPing { error in
                if let error {
                    continuation.resume(throwing: error)
                } else {
                    continuation.resume(returning: ())
                }
            }
        }
    }

    public func close(code: URLSessionWebSocketTask.CloseCode, reason: String?) async {
        let reasonData = reason.map { Data($0.utf8) }
        task.cancel(with: code, reason: reasonData)
        session.finishTasksAndInvalidate()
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

    /// Enqueues a frame. When the queue is at capacity:
    /// - If the incoming frame is `tool_progress`, it is dropped immediately.
    /// - If the incoming frame is critical (`tool_result`, `hello`, `heartbeat`, `capabilities_update`),
    ///   the oldest buffered `tool_progress` frame is evicted to preserve delivery of critical frames.
    @discardableResult
    func enqueue(_ frame: OutboundFrame) -> Bool {
        let waiter: CheckedContinuation<OutboundFrame?, Never>? = state.withLock { s in
            guard !s.closed else { return nil }
            if !s.waiters.isEmpty {
                return s.waiters.removeFirst()
            }
            if s.buffer.count >= capacity {
                if frame.type.isProgressFrame {
                    return nil
                }
                if let progressIdx = s.buffer.firstIndex(where: { $0.type.isProgressFrame }) {
                    s.buffer.remove(at: progressIdx)
                } else {
                    return nil
                }
            }
            s.buffer.append(frame)
            return nil
        }

        if let waiter {
            waiter.resume(returning: frame)
            return true
        }
        return state.withLock { !$0.closed }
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
    public let initialBackoff: TimeInterval
    public let maxBackoff: TimeInterval
    public let callDedupeTTL: TimeInterval
    public let maximumMessageSize: Int
    public let outboundQueueCapacity: Int
    public let installSystemWakeHooks: Bool
    public let jitterProvider: @Sendable () -> Double

    public init(
        baseURL: String,
        instanceID: String,
        heartbeatInterval: TimeInterval = ClientToolsProtocolConstants.defaultHeartbeatIntervalSeconds,
        initialBackoff: TimeInterval = 1.0,
        maxBackoff: TimeInterval = 30.0,
        callDedupeTTL: TimeInterval = ClientToolsProtocolConstants.defaultCallDedupeTTLSeconds,
        maximumMessageSize: Int = ClientToolsProtocolConstants.maxMessageSizeBytes,
        outboundQueueCapacity: Int = ClientToolsProtocolConstants.defaultOutboundQueueCapacity,
        installSystemWakeHooks: Bool = true,
        jitterProvider: @escaping @Sendable () -> Double = { Double.random(in: 0.0...1.0) }
    ) {
        self.baseURL = baseURL
        self.instanceID = instanceID
        self.heartbeatInterval = max(0.05, heartbeatInterval)
        self.initialBackoff = max(0.005, initialBackoff)
        self.maxBackoff = max(self.initialBackoff, maxBackoff)
        self.callDedupeTTL = max(1.0, callDedupeTTL)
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
    private var isConnectedState = false
    private var loopTask: Task<Void, Never>?
    private var activeConnection: (any ClientToolsWebSocketConnection)?
    private var activeQueue: BoundedOutboundQueue?
    private var effectiveHeartbeatInterval: TimeInterval
    private var lastHelloAck: WSHelloAckPayload?

    private var recentCallIDs: [String: Date] = [:]
    private var inFlightCallTasks: [String: Task<Void, Never>] = [:]
    private var approvalToCallID: [String: String] = [:]

    private var backoffWakeContinuation: CheckedContinuation<Void, Never>?
    private var pendingKick = false
    private var systemHookCleanup: (@Sendable () -> Void)?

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

    /// Starts the persistent background WebSocket loop (idempotent).
    public func start() {
        guard !isStarted else { return }
        isStarted = true

        if config.installSystemWakeHooks {
            installWakeAndNetworkHooks()
        }

        loopTask = Task { [weak self] in
            await self?.runReconnectLoop()
        }
    }

    /// Stops the daemon, closes the active WebSocket, cancels foreground calls, and shuts down
    /// all managed tool/shell sessions cleanly.
    public func stop() async {
        guard isStarted || loopTask != nil else { return }
        isStarted = false

        removeSystemHooks()
        wakeBackoffWaiter()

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
        if let continuation = backoffWakeContinuation {
            backoffWakeContinuation = nil
            pendingKick = false
            continuation.resume()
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
                await sleepBackoffOrWake(seconds: delay)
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
                await sleepBackoffOrWake(seconds: delay)
                continue
            }

            let connection: any ClientToolsWebSocketConnection
            do {
                connection = try await wsFactory.connect(
                    request: request,
                    maximumMessageSize: config.maximumMessageSize
                )
            } catch let wsError as ClientToolsWebSocketError {
                if case .unauthorized = wsError {
                    if let refreshed = try? await tokenRefresher.refresh(), !refreshed.isEmpty {
                        overrideToken = refreshed
                        attempt = 0
                        continue
                    }
                }
                let delay = Self.reconnectDelay(
                    attempt: attempt,
                    initial: config.initialBackoff,
                    maxDelay: config.maxBackoff,
                    jitter: config.jitterProvider
                )
                attempt += 1
                await sleepBackoffOrWake(seconds: delay)
                continue
            } catch {
                let delay = Self.reconnectDelay(
                    attempt: attempt,
                    initial: config.initialBackoff,
                    maxDelay: config.maxBackoff,
                    jitter: config.jitterProvider
                )
                attempt += 1
                await sleepBackoffOrWake(seconds: delay)
                continue
            }

            // Connected! Reset backoff attempts.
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
                if let refreshed = try? await tokenRefresher.refresh(), !refreshed.isEmpty {
                    overrideToken = refreshed
                    attempt = 0
                    continue
                }
            }

            let delay = Self.reconnectDelay(
                attempt: attempt,
                initial: config.initialBackoff,
                maxDelay: config.maxBackoff,
                jitter: config.jitterProvider
            )
            attempt += 1
            await sleepBackoffOrWake(seconds: delay)
        }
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
        ) {
            queue.enqueue(OutboundFrame(type: .hello, data: helloData))
        }

        let writerTask = Task {
            while !Task.isCancelled {
                guard let frame = await queue.dequeue() else {
                    break
                }
                do {
                    try await connection.send(frame.data)
                } catch {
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
                if !sent { break }
                try? await connection.sendPing()
            }
        }

        var outcome: SessionOutcome = .disconnected
        while isStarted && !Task.isCancelled {
            do {
                let raw = try await connection.receive()
                await handleInboundFrame(raw, queue: queue)
            } catch let wsError as ClientToolsWebSocketError {
                if case .unauthorized = wsError {
                    outcome = .unauthorized
                }
                break
            } catch {
                break
            }
        }

        heartbeatTask.cancel()
        queue.close()
        writerTask.cancel()
        setConnected(false)
        _ = await writerTask.value
        _ = await heartbeatTask.value

        if activeQueue === queue {
            activeQueue = nil
        }
        activeConnection = nil
        await connection.close(code: .goingAway, reason: "session ended")
        return outcome
    }

    private func currentHeartbeatInterval() -> TimeInterval {
        effectiveHeartbeatInterval
    }

    private func enqueueHeartbeat(on queue: BoundedOutboundQueue) -> Bool {
        guard let data = try? ClientToolsWSEnvelope.encode(
            type: .heartbeat,
            callID: nil,
            payload: WSHeartbeatPayload(capabilities: capabilitiesProvider())
        ) else {
            return false
        }
        return queue.enqueue(OutboundFrame(type: .heartbeat, data: data))
    }

    // MARK: - Inbound Frame Handling

    private func handleInboundFrame(_ data: Data, queue: BoundedOutboundQueue) async {
        guard let envelope = try? ClientToolsWSEnvelope.decode(from: data) else {
            return
        }

        switch envelope.type {
        case .helloAck:
            if let ack = try? envelope.decodePayload(WSHelloAckPayload.self) {
                lastHelloAck = ack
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
                permissionMode: invoke.permissionMode
            )

            // Deduplicate retried call_id frames within 5-minute TTL.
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
                    ) {
                        queue.enqueue(OutboundFrame(type: .toolProgress, data: rawProgress))
                    }
                }

                var finalResult = result
                if finalResult.callID.isEmpty {
                    finalResult.callID = callID
                }
                if finalResult.approvalID == nil {
                    finalResult.approvalID = normalizedInvoke.approvalID
                }
                if finalResult.toolName == nil {
                    finalResult.toolName = normalizedInvoke.toolName
                }

                if let rawResult = try? ClientToolsWSEnvelope.encode(
                    type: .toolResult,
                    callID: finalResult.callID,
                    payload: finalResult
                ) {
                    queue.enqueue(OutboundFrame(type: .toolResult, data: rawResult))
                }
                await self?.finishInFlightCall(callID: callID, approvalID: normalizedInvoke.approvalID)
            }
            inFlightCallTasks[callID] = task

        case .toolCancel:
            let cancelPayload = (try? envelope.decodePayload(WSToolCancelPayload.self))
                ?? WSToolCancelPayload(callID: envelope.callID ?? "")
            let targetCallID = !cancelPayload.callID.isEmpty
                ? cancelPayload.callID
                : (cancelPayload.approvalID.flatMap { approvalToCallID[$0] } ?? "")

            if !targetCallID.isEmpty, let task = inFlightCallTasks[targetCallID] {
                task.cancel()
            }
            await executor.cancelCall(callID: targetCallID, approvalID: cancelPayload.approvalID)

        case .hello, .capabilitiesUpdate, .heartbeat, .toolProgress, .toolResult, .unknown:
            break
        }
    }

    private func markCallIfFresh(callID: String) -> Bool {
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
        for task in tasks {
            task.cancel()
        }
    }

    // MARK: - Backoff Sleep & System Wake Hooks

    private func sleepBackoffOrWake(seconds: TimeInterval) async {
        guard isStarted && !Task.isCancelled else { return }
        if pendingKick {
            pendingKick = false
            return
        }
        let sleepNs = UInt64(max(0.001, seconds) * 1_000_000_000.0)
        await withTaskCancellationHandler {
            await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
                if pendingKick || !isStarted || Task.isCancelled {
                    pendingKick = false
                    continuation.resume()
                    return
                }
                backoffWakeContinuation = continuation
                Task { [weak self] in
                    try? await Task.sleep(nanoseconds: sleepNs)
                    await self?.wakeBackoffWaiter()
                }
            }
        } onCancel: {
            Task { [weak self] in
                await self?.wakeBackoffWaiter()
            }
        }
    }

    private func wakeBackoffWaiter() {
        if let continuation = backoffWakeContinuation {
            backoffWakeContinuation = nil
            continuation.resume()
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
        let lastSatisfied = OSAllocatedUnfairLock(initialState: true)

        monitor.pathUpdateHandler = { [weak self] path in
            let nowSatisfied = path.status == .satisfied
            let recovered = lastSatisfied.withLock { prev -> Bool in
                let changedToSatisfied = !prev && nowSatisfied
                prev = nowSatisfied
                return changedToSatisfied
            }
            if recovered || nowSatisfied {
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
        systemHookCleanup = {
            box.cleanup()
        }
    }

    private func removeSystemHooks() {
        systemHookCleanup?()
        systemHookCleanup = nil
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
