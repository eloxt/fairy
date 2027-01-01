import FairyCore
import Foundation
import os

// MARK: - NUL-Delimited CDP Pipe Framing

/// Pure NUL (`0x00`) framing codec for Chromium `--remote-debugging-pipe` (FD 3 / FD 4).
public enum CDPFraming {
    /// Encodes a JSON message payload with a single trailing NUL (`0x00`) delimiter.
    public static func encodeFrame(_ payload: Data) -> Data {
        var out = Data()
        out.reserveCapacity(payload.count + 1)
        out.append(payload)
        out.append(0x00)
        return out
    }

    /// Stateful streaming NUL-delimited frame decoder handling arbitrary chunk splits and coalesced frames.
    /// Uses a read cursor index (avoiding O(N^2) buffer slicing) and enforces a strict 32 MiB frame cap.
    public struct FrameDecoder: Sendable {
        public static let defaultMaxFrameBytes = 32 * 1024 * 1024

        private var buffer: [UInt8] = []
        private var readOffset: Int = 0
        public let maxFrameBytes: Int

        public init(maxFrameBytes: Int = defaultMaxFrameBytes) {
            self.maxFrameBytes = max(1, maxFrameBytes)
        }

        /// Appends raw bytes read from FD 4 and extracts all complete JSON message payloads.
        /// Throws `CDPError.frameTooLarge` if any frame (or unterminated buffered frame) exceeds `maxFrameBytes`.
        public mutating func append(_ chunk: Data) throws -> [Data] {
            guard !chunk.isEmpty else { return [] }
            buffer.append(contentsOf: chunk)

            var frames: [Data] = []
            while readOffset < buffer.count {
                guard let nulIndex = buffer[readOffset...].firstIndex(of: 0x00) else {
                    let pendingLength = buffer.count - readOffset
                    if pendingLength > maxFrameBytes {
                        buffer.removeAll(keepingCapacity: false)
                        readOffset = 0
                        throw CDPError.frameTooLarge(maxBytes: maxFrameBytes)
                    }
                    break
                }

                let frameLength = nulIndex - readOffset
                if frameLength > maxFrameBytes {
                    buffer.removeAll(keepingCapacity: false)
                    readOffset = 0
                    throw CDPError.frameTooLarge(maxBytes: maxFrameBytes)
                }

                if frameLength > 0 {
                    frames.append(Data(buffer[readOffset..<nulIndex]))
                }
                readOffset = nulIndex + 1
            }

            // Compact buffer amortized O(1) when consumed prefix is empty or large.
            if readOffset == buffer.count {
                buffer.removeAll(keepingCapacity: buffer.capacity <= 256 * 1024)
                readOffset = 0
            } else if readOffset >= 65_536 && readOffset * 2 >= buffer.count {
                buffer.removeFirst(readOffset)
                readOffset = 0
            }

            return frames
        }

        public var bufferedByteCount: Int {
            max(0, buffer.count - readOffset)
        }
    }
}

// MARK: - CDP Errors & Transport Abstraction

public enum CDPError: Error, Sendable, Equatable, LocalizedError {
    case closed
    case timeout(method: String, seconds: TimeInterval)
    case protocolError(code: Int, message: String)
    case invalidResponse(String)
    case transportError(String)
    case frameTooLarge(maxBytes: Int)

    public var errorDescription: String? {
        switch self {
        case .closed:
            return "Browser CDP pipe connection is closed."
        case .timeout(let method, let seconds):
            return "Browser CDP call '\(method)' timed out after \(Int(seconds))s."
        case .protocolError(let code, let message):
            return "Browser CDP error (\(code)): \(message)"
        case .invalidResponse(let detail):
            return "Invalid browser CDP response: \(detail)"
        case .transportError(let detail):
            return "Browser CDP transport error: \(detail)"
        case .frameTooLarge(let maxBytes):
            return "Browser CDP frame exceeded maximum size of \(maxBytes) bytes."
        }
    }
}

/// Abstract byte-stream transport for `CDPPipeConnection` (backed by `POSIXPipeProcess` in production
/// and an in-memory mock pipe in deterministic unit tests).
public protocol CDPByteTransport: Sendable {
    func writeFrame(_ framedData: Data) async throws
    func readChunk() async throws -> Data
    func close() async
}

/// Production `CDPByteTransport` backed by `POSIXPipeProcess` FD 3 / FD 4.
public final class POSIXPipeCDPTransport: CDPByteTransport, @unchecked Sendable {
    private let process: POSIXPipeProcess
    private let writeQueue = DispatchQueue(label: "com.eloxt.fairy.cdp.write")
    private let readQueue = DispatchQueue(label: "com.eloxt.fairy.cdp.read")

    public init(process: POSIXPipeProcess) {
        self.process = process
    }

    public func writeFrame(_ framedData: Data) async throws {
        let proc = self.process
        try await withCheckedThrowingContinuation { (cont: CheckedContinuation<Void, Error>) in
            writeQueue.async {
                do {
                    try proc.writeAll(framedData)
                    cont.resume(returning: ())
                } catch {
                    cont.resume(throwing: error)
                }
            }
        }
    }

    public func readChunk() async throws -> Data {
        let proc = self.process
        return try await withCheckedThrowingContinuation { (cont: CheckedContinuation<Data, Error>) in
            readQueue.async {
                do {
                    let data = try proc.readChunk()
                    cont.resume(returning: data)
                } catch {
                    cont.resume(throwing: error)
                }
            }
        }
    }

    public func close() async {
        process.terminateProcessGroupSynchronously(gracePeriod: 0.2)
    }
}

// MARK: - CDP Event & Connection Actor

public struct CDPEvent: Sendable, Equatable {
    public let method: String
    public let sessionId: String?
    public let params: JSONValue

    public init(method: String, sessionId: String? = nil, params: JSONValue = .object([:])) {
        self.method = method
        self.sessionId = sessionId
        self.params = params
    }
}

/// Swift 6 actor implementing Chromium DevTools Protocol (CDP) JSON-RPC multiplexing over NUL-framed pipes.
///
/// Features:
/// - Strict NUL (`0x00`) framing over FD 3/4.
/// - Multiplexed `sessionId` support for multi-tab target sessions (`Target.attachToTarget` with `flatten: true`).
/// - Per-call timeout and Swift task cancellation safety (every `CheckedContinuation` resolves exactly once).
/// - Automatic dismissal of `Page.javascriptDialogOpening` so JS `alert`/`confirm`/`prompt` never hangs CDP.
public actor CDPPipeConnection {
    public typealias EventHandler = @Sendable (CDPEvent) async -> Void
    public static let defaultMaxConcurrentEventTasks = 32
    public static let defaultMaxPendingEventTasks = 256
    private static let logger = Logger(subsystem: "com.eloxt.fairy.mac", category: "CDPPipeConnection")
    private static let criticalEventMethods: Set<String> = [
        "Page.javascriptDialogOpening",
        "Fetch.requestPaused",
        "Target.attachedToTarget",
    ]

    private let transport: any CDPByteTransport
    private var nextID: Int = 1
    private var isClosed: Bool = false
    private var pending: [Int: CheckedContinuation<JSONValue, Error>] = [:]
    private var eventHandlers: [UUID: EventHandler] = [:]
    private var activeEventTasks: [UUID: Task<Void, Never>] = [:]
    private var pendingCriticalEventOperations: [@Sendable () async -> Void] = []
    private var pendingEventOperations: [@Sendable () async -> Void] = []
    private var droppedCriticalEventCountSinceLastLog: Int = 0
    private var lastCriticalDropLogTime: Date = .distantPast
    private var totalDroppedCriticalEvents: Int = 0
    private var droppedEventCountSinceLastLog: Int = 0
    private var lastDropLogTime: Date = .distantPast
    private var totalDroppedNonCriticalEvents: Int = 0
    private var readLoopTask: Task<Void, Never>?
    private let autoDismissDialogs: Bool
    private let maxConcurrentEventTasks: Int
    private let maxPendingEventTasks: Int

    public init(
        transport: any CDPByteTransport,
        autoDismissDialogs: Bool = true,
        maxConcurrentEventTasks: Int = CDPPipeConnection.defaultMaxConcurrentEventTasks,
        maxPendingEventTasks: Int = CDPPipeConnection.defaultMaxPendingEventTasks
    ) {
        self.transport = transport
        self.autoDismissDialogs = autoDismissDialogs
        self.maxConcurrentEventTasks = max(1, maxConcurrentEventTasks)
        self.maxPendingEventTasks = max(1, maxPendingEventTasks)
    }

    internal var activeEventTaskCountForTesting: Int {
        activeEventTasks.count
    }

    internal var pendingEventTaskCountForTesting: Int {
        pendingCriticalEventOperations.count + pendingEventOperations.count
    }

    internal var pendingCriticalEventCountForTesting: Int {
        pendingCriticalEventOperations.count
    }

    internal var pendingNonCriticalEventCountForTesting: Int {
        pendingEventOperations.count
    }

    internal var droppedCriticalEventCountForTesting: Int {
        totalDroppedCriticalEvents
    }

    internal var droppedNonCriticalEventCountForTesting: Int {
        totalDroppedNonCriticalEvents
    }

    /// Starts the background reader loop for NUL-framed JSON responses and events.
    public func start() {
        guard !isClosed, readLoopTask == nil else { return }
        readLoopTask = Task { [weak self] in
            await self?.runReadLoop()
        }
    }

    /// Registers a listener for inbound CDP events. Returns a token for `removeEventHandler(id:)`.
    @discardableResult
    public func addEventHandler(_ handler: @escaping EventHandler) -> UUID {
        let id = UUID()
        eventHandlers[id] = handler
        return id
    }

    public func removeEventHandler(id: UUID) {
        eventHandlers.removeValue(forKey: id)
    }

    /// Sends a CDP JSON-RPC command and awaits its `result` payload (or throws `CDPError`).
    public func send(
        method: String,
        params: [String: JSONValue] = [:],
        sessionId: String? = nil,
        timeoutSeconds: TimeInterval = 20.0
    ) async throws -> JSONValue {
        guard !isClosed else {
            throw CDPError.closed
        }
        if readLoopTask == nil {
            start()
        }

        let requestID = nextID
        nextID += 1

        var body: [String: JSONValue] = [
            "id": .int(Int64(requestID)),
            "method": .string(method),
            "params": .object(params),
        ]
        if let sessionId, !sessionId.isEmpty {
            body["sessionId"] = .string(sessionId)
        }

        let jsonData: Data
        do {
            jsonData = try FairyJSON.encoder.encode(JSONValue.object(body))
        } catch {
            throw CDPError.transportError("Failed to encode CDP request '\(method)': \(error.localizedDescription)")
        }
        let framed = CDPFraming.encodeFrame(jsonData)

        let timeoutNs = UInt64(max(0.05, timeoutSeconds) * 1_000_000_000.0)
        let timeoutTask = Task { [weak self] in
            do {
                try await Task.sleep(nanoseconds: timeoutNs)
                await self?.failPending(
                    id: requestID,
                    error: CDPError.timeout(method: method, seconds: timeoutSeconds)
                )
            } catch {
                // Cancelled when response arrives in time.
            }
        }
        defer { timeoutTask.cancel() }

        return try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<JSONValue, Error>) in
                if self.isClosed {
                    continuation.resume(throwing: CDPError.closed)
                    return
                }
                self.pending[requestID] = continuation
                let transport = self.transport
                Task { [weak self] in
                    do {
                        try await transport.writeFrame(framed)
                    } catch {
                        await self?.failPending(
                            id: requestID,
                            error: CDPError.transportError(error.localizedDescription)
                        )
                    }
                }
            }
        } onCancel: {
            Task { [weak self] in
                await self?.failPending(id: requestID, error: CancellationError())
            }
        }
    }

    /// Closes the transport and fails all pending JSON-RPC requests cleanly.
    public func close() async {
        guard !isClosed else { return }
        isClosed = true

        let task = readLoopTask
        readLoopTask = nil
        task?.cancel()

        let spawned = activeEventTasks
        activeEventTasks.removeAll()
        pendingCriticalEventOperations.removeAll()
        pendingEventOperations.removeAll()
        for (_, eventTask) in spawned {
            eventTask.cancel()
        }

        let waiting = pending
        pending.removeAll()
        for (_, cont) in waiting {
            cont.resume(throwing: CDPError.closed)
        }
        eventHandlers.removeAll()

        await transport.close()
    }

    // MARK: - Internal Read Loop & Dispatch

    private func runReadLoop() async {
        var decoder = CDPFraming.FrameDecoder()
        while !isClosed && !Task.isCancelled {
            let chunk: Data
            do {
                chunk = try await transport.readChunk()
            } catch {
                break
            }
            if chunk.isEmpty {
                break
            }
            let frames: [Data]
            do {
                frames = try decoder.append(chunk)
            } catch {
                await close(with: error)
                return
            }
            for frame in frames {
                await handleInboundFrame(frame)
            }
        }

        if !isClosed {
            await close()
        }
    }

    private func close(with error: Error) async {
        guard !isClosed else { return }
        isClosed = true

        let task = readLoopTask
        readLoopTask = nil
        task?.cancel()

        let spawned = activeEventTasks
        activeEventTasks.removeAll()
        pendingCriticalEventOperations.removeAll()
        pendingEventOperations.removeAll()
        for (_, eventTask) in spawned {
            eventTask.cancel()
        }

        let waiting = pending
        pending.removeAll()
        for (_, cont) in waiting {
            cont.resume(throwing: error)
        }
        eventHandlers.removeAll()

        await transport.close()
    }

    private func handleInboundFrame(_ frame: Data) async {
        guard let root = try? FairyJSON.decoder.decode(JSONValue.self, from: frame),
              case .object(let dict) = root
        else {
            return
        }

        // Response to a pending command
        if let idVal = dict["id"]?.intValue {
            let reqID = Int(idVal)
            guard let cont = pending.removeValue(forKey: reqID) else {
                return
            }
            if case .object(let errObj) = dict["error"] {
                let code = Int(errObj["code"]?.intValue ?? -1)
                let msg = errObj["message"]?.stringValue ?? "Unknown CDP error"
                cont.resume(throwing: CDPError.protocolError(code: code, message: msg))
            } else {
                cont.resume(returning: dict["result"] ?? .object([:]))
            }
            return
        }

        // Asynchronous CDP event
        if let method = dict["method"]?.stringValue, !method.isEmpty {
            let sessionId = dict["sessionId"]?.stringValue
            let params = dict["params"] ?? .object([:])
            let event = CDPEvent(method: method, sessionId: sessionId, params: params)

            let isCritical = Self.criticalEventMethods.contains(method)

            if autoDismissDialogs && method == "Page.javascriptDialogOpening" {
                let dialogType = params["type"]?.stringValue ?? "alert"
                let accept = (dialogType == "alert" || dialogType == "beforeunload")
                spawnTrackedEventTask(isCritical: true) { [weak self] in
                    _ = try? await self?.send(
                        method: "Page.handleJavaScriptDialog",
                        params: ["accept": .bool(accept)],
                        sessionId: sessionId,
                        timeoutSeconds: 5.0
                    )
                }
            }

            let handlers = Array(eventHandlers.values)
            for handler in handlers {
                // Dispatch event handlers asynchronously so handlers can safely invoke CDP commands
                // (e.g., Fetch.continueRequest / Fetch.failRequest) without deadlocking runReadLoop,
                // while tracking every spawned Task so close() cancels all in-flight handlers cleanly.
                spawnTrackedEventTask(isCritical: isCritical) {
                    await handler(event)
                }
            }
        }
    }

    private func spawnTrackedEventTask(
        isCritical: Bool = false,
        _ operation: @escaping @Sendable () async -> Void
    ) {
        guard !isClosed else { return }
        if activeEventTasks.count < maxConcurrentEventTasks {
            launchTrackedEventTask(operation)
            return
        }
        if isCritical {
            if pendingCriticalEventOperations.count < maxPendingEventTasks {
                pendingCriticalEventOperations.append(operation)
            } else {
                droppedCriticalEventCountSinceLastLog += 1
                totalDroppedCriticalEvents += 1
                let now = Date()
                if now.timeIntervalSince(lastCriticalDropLogTime) >= 5.0 {
                    let dropped = droppedCriticalEventCountSinceLastLog
                    droppedCriticalEventCountSinceLastLog = 0
                    lastCriticalDropLogTime = now
                    Self.logger.warning("CDPPipeConnection critical event queue full; dropped \(dropped, privacy: .public) critical events")
                }
            }
            return
        }
        // Bounded FIFO queue protects memory under event storms while preserving critical events.
        if pendingEventOperations.count < maxPendingEventTasks {
            pendingEventOperations.append(operation)
        } else {
            droppedEventCountSinceLastLog += 1
            totalDroppedNonCriticalEvents += 1
            let now = Date()
            if now.timeIntervalSince(lastDropLogTime) >= 5.0 {
                let dropped = droppedEventCountSinceLastLog
                droppedEventCountSinceLastLog = 0
                lastDropLogTime = now
                Self.logger.warning("CDPPipeConnection event queue full; dropped \(dropped, privacy: .public) non-critical events")
            }
        }
    }

    private func launchTrackedEventTask(_ operation: @escaping @Sendable () async -> Void) {
        let taskID = UUID()
        let task = Task { [weak self] in
            defer {
                Task { [weak self] in
                    await self?.removeTrackedEventTask(id: taskID)
                }
            }
            await operation()
        }
        activeEventTasks[taskID] = task
    }

    private func removeTrackedEventTask(id: UUID) {
        activeEventTasks.removeValue(forKey: id)
        guard !isClosed else {
            pendingCriticalEventOperations.removeAll()
            pendingEventOperations.removeAll()
            return
        }
        while activeEventTasks.count < maxConcurrentEventTasks {
            if !pendingCriticalEventOperations.isEmpty {
                let nextCritical = pendingCriticalEventOperations.removeFirst()
                launchTrackedEventTask(nextCritical)
            } else if !pendingEventOperations.isEmpty {
                let nextOperation = pendingEventOperations.removeFirst()
                launchTrackedEventTask(nextOperation)
            } else {
                break
            }
        }
    }

    private func failPending(id: Int, error: Error) {
        if let cont = pending.removeValue(forKey: id) {
            cont.resume(throwing: error)
        }
    }
}
