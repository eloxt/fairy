import CryptoKit
import Darwin
import FairyCore
import Foundation
import Security
import os

// MARK: - Pairing Code & Auth Codec

/// Encodes and verifies compact versioned pairing codes (`FRY1-<base64url(port_u16_be || secret_32B)>`),
/// validates loopback HTTP `Host` / Chrome extension `Origin` headers, and computes constant-time
/// `HMAC-SHA256(secret, nonce + "|" + extension_id)` proofs.
public enum MV3PairingCodeCodec {
    public static let prefix = "FRY1-"
    public static let secretByteLength = 32
    public static let rawPayloadByteLength = 2 + secretByteLength // 34 bytes

    public static func generateRandomBytes(count: Int) -> Data {
        var bytes = Data(count: count)
        let status = bytes.withUnsafeMutableBytes { buf -> OSStatus in
            guard let base = buf.baseAddress else { return errSecParam }
            return SecRandomCopyBytes(kSecRandomDefault, count, base)
        }
        if status == errSecSuccess {
            return bytes
        }
        // Fallback using CryptoKit SymmetricKey if SecRandomCopyBytes ever fails unexpectedly.
        let key = SymmetricKey(size: SymmetricKeySize(bitCount: count * 8))
        return key.withUnsafeBytes { Data($0) }
    }

    public static func generateSecret() -> Data {
        generateRandomBytes(count: secretByteLength)
    }

    public static func generateNonceHex() -> String {
        hexEncode(generateRandomBytes(count: 32))
    }

    public static func encode(port: UInt16, secret: Data) -> String {
        precondition(port > 0, "Listening port must be > 0")
        precondition(secret.count == secretByteLength, "Secret must be 32 bytes")
        var raw = Data(capacity: rawPayloadByteLength)
        raw.append(UInt8((port >> 8) & 0xFF))
        raw.append(UInt8(port & 0xFF))
        raw.append(secret)
        return prefix + base64URLEncode(raw)
    }

    public static func decode(_ rawCode: String) -> (port: UInt16, secret: Data)? {
        let trimmed = rawCode.trimmingCharacters(in: .whitespacesAndNewlines)
        guard trimmed.hasPrefix(prefix) else { return nil }
        let body = String(trimmed.dropFirst(prefix.count))
        guard let decoded = base64URLDecode(body), decoded.count == rawPayloadByteLength else {
            return nil
        }
        let port = (UInt16(decoded[0]) << 8) | UInt16(decoded[1])
        guard port > 0 else { return nil }
        let secret = decoded.subdata(in: 2..<rawPayloadByteLength)
        return (port, secret)
    }

    public static func computeAuthHMAC(secret: Data, nonce: String, extensionID: String) -> String {
        let key = SymmetricKey(data: secret)
        let message = Data("\(nonce)|\(extensionID)".utf8)
        let mac = HMAC<SHA256>.authenticationCode(for: message, using: key)
        return hexEncode(Data(mac))
    }

    /// Constant-time byte comparison to prevent timing side-channels during HMAC verification.
    public static func constantTimeEqual(_ lhs: Data, _ rhs: Data) -> Bool {
        guard lhs.count == rhs.count else { return false }
        var diff: UInt8 = 0
        for i in 0..<lhs.count {
            diff |= lhs[lhs.index(lhs.startIndex, offsetBy: i)] ^ rhs[rhs.index(rhs.startIndex, offsetBy: i)]
        }
        return diff == 0
    }

    /// Validates `Origin` strictly matches `^chrome-extension://([a-p]{32})$` and returns the 32-char ID.
    public static func validatedExtensionID(fromOrigin origin: String) -> String? {
        let trimmed = origin.trimmingCharacters(in: .whitespacesAndNewlines)
        let schemePrefix = "chrome-extension://"
        guard trimmed.hasPrefix(schemePrefix) else { return nil }
        let extID = String(trimmed.dropFirst(schemePrefix.count))
        guard isValidExtensionID(extID) else { return nil }
        return extID
    }

    public static func isValidExtensionID(_ extID: String) -> Bool {
        let bytes = Array(extID.utf8)
        guard bytes.count == 32 else { return false }
        for b in bytes {
            if b < 0x61 || b > 0x70 { // strictly ASCII 'a'...'p'
                return false
            }
        }
        return true
    }

    /// Validates HTTP `Host` header strictly matches `127.0.0.1:<listeningPort>` (blocks DNS rebinding).
    public static func isValidLoopbackHostHeader(_ host: String, expectedPort: UInt16) -> Bool {
        host.trimmingCharacters(in: .whitespacesAndNewlines) == "127.0.0.1:\(expectedPort)"
    }

    public static func hexEncode(_ data: Data) -> String {
        let hexChars: [UInt8] = Array("0123456789abcdef".utf8)
        var out = [UInt8]()
        out.reserveCapacity(data.count * 2)
        for byte in data {
            out.append(hexChars[Int(byte >> 4)])
            out.append(hexChars[Int(byte & 0x0F)])
        }
        return String(decoding: out, as: UTF8.self)
    }

    public static func base64URLEncode(_ data: Data) -> String {
        data.base64EncodedString()
            .replacingOccurrences(of: "+", with: "-")
            .replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "=", with: "")
    }

    public static func base64URLDecode(_ input: String) -> Data? {
        guard !input.isEmpty else { return nil }
        for scalar in input.unicodeScalars {
            let v = scalar.value
            let ok = (v >= 0x41 && v <= 0x5A)
                || (v >= 0x61 && v <= 0x7A)
                || (v >= 0x30 && v <= 0x39)
                || v == 0x2D
                || v == 0x5F
            if !ok { return nil }
        }
        var padded = input
            .replacingOccurrences(of: "-", with: "+")
            .replacingOccurrences(of: "_", with: "/")
        let rem = padded.count % 4
        if rem == 2 {
            padded.append("==")
        } else if rem == 3 {
            padded.append("=")
        } else if rem == 1 {
            return nil
        }
        return Data(base64Encoded: padded)
    }
}

// MARK: - Relay Errors & Events

public enum MV3RelayError: LocalizedError, Sendable, Equatable {
    case notRunning
    case notConnected
    case rpcError(code: String, message: String)
    case timeout(method: String)
    case invalidResponse(String)
    case socketError(String)

    public var errorDescription: String? {
        switch self {
        case .notRunning:
            return "Browser extension relay is not running."
        case .notConnected:
            return "Daily browser extension is not connected."
        case .rpcError(let code, let message):
            return message.isEmpty ? "Browser extension error (\(code))." : message
        case .timeout(let method):
            return "Browser extension request '\(method)' timed out."
        case .invalidResponse(let detail):
            return "Invalid browser extension response: \(detail)"
        case .socketError(let detail):
            return "Local relay socket error: \(detail)"
        }
    }
}

public enum MV3RelayEvent: Sendable, Equatable {
    case connected(browserName: String, extensionID: String, version: String)
    case disconnected
    case statusUpdated(managedTabCount: Int, activeTabID: String)
    case humanTakeover(reason: String, tabID: String)
    case tabClosed(tabID: String)
}

/// Abstract transport protocol implemented by `MV3RelayServer` so `MV3RelayBackend`
/// can be exercised both end-to-end over real loopback sockets and with deterministic test doubles.
public protocol MV3RelayTransport: Sendable {
    var isClientConnected: Bool { get async }
    func sendRPC(
        method: String,
        params: [String: JSONValue],
        timeoutSeconds: TimeInterval
    ) async throws -> JSONValue
    nonisolated func stopSynchronously()
}

// MARK: - Thread-Safe POSIX Socket Connection Handle

/// Encapsulates a single accepted client socket with serialized RFC 6455 frame writes
/// and safe idempotent close so reads/writes/teardown never race on file descriptors.
final class MV3RelayClientConnection: @unchecked Sendable {
    let id = UUID()
    let extensionID: String
    private let fdLock = OSAllocatedUnfairLock<Int32>(initialState: -1)
    private let writeLock = NSLock()

    init(fd: Int32, extensionID: String) {
        self.extensionID = extensionID
        self.fdLock.withLock { $0 = fd }
    }

    var fileDescriptor: Int32 {
        fdLock.withLock { $0 }
    }

    func sendTextJSON(_ dict: [String: JSONValue]) -> Bool {
        guard let payload = try? FairyJSON.encoder.encode(JSONValue.object(dict)) else {
            return false
        }
        return sendFrame(opcode: 0x1, payload: payload)
    }

    func sendPong(_ payload: Data) -> Bool {
        let capped = payload.count > 125 ? payload.prefix(125) : payload
        return sendFrame(opcode: 0xA, payload: Data(capped))
    }

    func sendClose(code: UInt16 = 1000) {
        var body = Data(capacity: 2)
        body.append(UInt8((code >> 8) & 0xFF))
        body.append(UInt8(code & 0xFF))
        _ = sendFrame(opcode: 0x8, payload: body)
    }

    func sendFrame(opcode: UInt8, payload: Data) -> Bool {
        writeLock.lock()
        defer { writeLock.unlock() }

        let fd = fdLock.withLock { $0 }
        guard fd >= 0 else { return false }

        var header = Data()
        header.append(0x80 | (opcode & 0x0F)) // FIN = 1
        let len = payload.count
        if len < 126 {
            header.append(UInt8(len))
        } else if len <= Int(UInt16.max) {
            header.append(126)
            header.append(UInt8((len >> 8) & 0xFF))
            header.append(UInt8(len & 0xFF))
        } else {
            header.append(127)
            let u64 = UInt64(len)
            for shift in stride(from: 56, through: 0, by: -8) {
                header.append(UInt8((u64 >> shift) & 0xFF))
            }
        }

        var frame = Data(capacity: header.count + payload.count)
        frame.append(header)
        frame.append(payload)
        return Self.writeAll(fd: fd, data: frame)
    }

    func close() {
        let fd = fdLock.withLock { current -> Int32 in
            let prev = current
            current = -1
            return prev
        }
        if fd >= 0 {
            _ = Darwin.shutdown(fd, SHUT_RDWR)
            _ = Darwin.close(fd)
        }
    }

    static func writeAll(fd: Int32, data: Data) -> Bool {
        guard !data.isEmpty else { return true }
        return data.withUnsafeBytes { rawBuf -> Bool in
            guard let base = rawBuf.baseAddress?.assumingMemoryBound(to: UInt8.self) else {
                return false
            }
            var sent = 0
            let total = rawBuf.count
            while sent < total {
                let n = Darwin.send(fd, base.advanced(by: sent), total - sent, 0)
                if n > 0 {
                    sent += n
                } else if n < 0 && errno == EINTR {
                    continue
                } else {
                    return false
                }
            }
            return true
        }
    }
}

// MARK: - MV3RelayServer (Fail-Closed Loopback WebSocket Relay)

/// Pure-Swift 6 hardened loopback WebSocket server for Fairy's MV3 browser extension:
/// - Binds strictly to `127.0.0.1:0` (`INADDR_LOOPBACK` + `FD_CLOEXEC`).
/// - Generates a fresh 256-bit random pairing secret on start & refresh.
/// - Enforces 3-layer fail-closed auth:
///   1. HTTP `Host` strictly equals `127.0.0.1:<listeningPort>` (anti-DNS-rebinding).
///   2. HTTP `Origin` strictly matches `^chrome-extension://[a-p]{32}$` (anti-CSRF; 403 before upgrade, zero CORS).
///   3. Post-upgrade 256-bit random `nonce` challenge with 5s timeout and constant-time `HMAC-SHA256(secret, nonce|extension_id)`,
///      locking the pairing secret to the authenticated `extension_id` until refresh/disconnect.
/// - Enforces a strict `2 MiB` frame/message payload ceiling.
public actor MV3RelayServer: MV3RelayTransport {
    public static let maxFramePayloadBytes = 2 * 1024 * 1024 // 2 MiB
    public static let maxHTTPHeaderBytes = 16 * 1024         // 16 KiB
    public static let defaultAuthTimeoutSeconds: TimeInterval = 5.0
    public static let maxConcurrentFetchChecks = 16

    public typealias FetchCheckHandler = @Sendable (_ url: String, _ resourceType: String) async -> Bool
    public typealias EventHandler = @Sendable (MV3RelayEvent) -> Void

    private let authTimeoutSeconds: TimeInterval
    private let fetchCheckHandler: FetchCheckHandler
    private let listenFDLock = OSAllocatedUnfairLock<Int32>(initialState: -1)
    private let activeClientLock = OSAllocatedUnfairLock<MV3RelayClientConnection?>(initialState: nil)
    private let runningFlagLock = OSAllocatedUnfairLock<Bool>(initialState: false)

    private var listeningPort: UInt16 = 0
    private var currentSecret: Data = Data()
    private var currentPairingCode: String = ""
    private var lockedExtensionID: String?
    private var activeClient: MV3RelayClientConnection?
    private var activeBrowserName: String = ""
    private var activeExtensionID: String = ""
    private var rpcSeq: Int = 1
    private var pendingRPCs: [String: CheckedContinuation<JSONValue, Error>] = [:]
    private var eventHandler: EventHandler?
    private var inFlightFetchChecks: Int = 0
    private var pendingFetchQueue: [@Sendable () async -> Void] = []

    public init(
        authTimeoutSeconds: TimeInterval = MV3RelayServer.defaultAuthTimeoutSeconds,
        fetchCheckHandler: FetchCheckHandler? = nil,
        eventHandler: EventHandler? = nil
    ) {
        self.authTimeoutSeconds = max(0.2, authTimeoutSeconds)
        self.fetchCheckHandler = fetchCheckHandler ?? Self.defaultSSRFCheck
        self.eventHandler = eventHandler
    }

    public static func defaultSSRFCheck(url: String, resourceType: String) async -> Bool {
        let trimmed = url.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmed == "about:blank" {
            return true
        }
        if (trimmed.hasPrefix("data:") || trimmed.hasPrefix("blob:")) && resourceType != "Document" {
            return true
        }
        do {
            _ = try await BrowserSSRFGuard.validateURLStringAsync(trimmed, resolveDNS: true)
            return true
        } catch {
            return false
        }
    }

    public func setEventHandler(_ handler: EventHandler?) {
        self.eventHandler = handler
    }

    public var port: UInt16 { listeningPort }
    public var pairingCode: String { currentPairingCode }
    public var isRunning: Bool { listeningPort > 0 && listenFDLock.withLock { $0 >= 0 } }
    public var isClientConnected: Bool { activeClient != nil }
    public var connectedBrowserName: String { activeBrowserName }
    public var connectedExtensionID: String { activeExtensionID }

    /// Starts the loopback listener on `127.0.0.1:0` (idempotent if already running) and returns the pairing code.
    @discardableResult
    public func start() throws -> String {
        if isRunning, !currentPairingCode.isEmpty {
            return currentPairingCode
        }

        let fd = Darwin.socket(AF_INET, SOCK_STREAM, 0)
        guard fd >= 0 else {
            throw MV3RelayError.socketError("socket() failed with errno \(errno)")
        }
        _ = Darwin.fcntl(fd, F_SETFD, FD_CLOEXEC)

        var yes: Int32 = 1
        _ = Darwin.setsockopt(fd, SOL_SOCKET, SO_REUSEADDR, &yes, socklen_t(MemoryLayout<Int32>.size))
        _ = Darwin.setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &yes, socklen_t(MemoryLayout<Int32>.size))

        var addr = sockaddr_in()
        addr.sin_len = UInt8(MemoryLayout<sockaddr_in>.size)
        addr.sin_family = sa_family_t(AF_INET)
        addr.sin_port = 0
        addr.sin_addr = in_addr(s_addr: INADDR_LOOPBACK.bigEndian)

        let bindRes = withUnsafePointer(to: &addr) { ptr -> Int32 in
            ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { sockPtr in
                Darwin.bind(fd, sockPtr, socklen_t(MemoryLayout<sockaddr_in>.size))
            }
        }
        guard bindRes == 0 else {
            let err = errno
            _ = Darwin.close(fd)
            throw MV3RelayError.socketError("bind(127.0.0.1:0) failed with errno \(err)")
        }

        var boundAddr = sockaddr_in()
        var boundLen = socklen_t(MemoryLayout<sockaddr_in>.size)
        let nameRes = withUnsafeMutablePointer(to: &boundAddr) { ptr -> Int32 in
            ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { sockPtr in
                Darwin.getsockname(fd, sockPtr, &boundLen)
            }
        }
        guard nameRes == 0 else {
            let err = errno
            _ = Darwin.close(fd)
            throw MV3RelayError.socketError("getsockname() failed with errno \(err)")
        }
        let assignedPort = UInt16(bigEndian: boundAddr.sin_port)
        guard assignedPort > 0 else {
            _ = Darwin.close(fd)
            throw MV3RelayError.socketError("kernel assigned invalid port 0")
        }

        guard Darwin.listen(fd, 8) == 0 else {
            let err = errno
            _ = Darwin.close(fd)
            throw MV3RelayError.socketError("listen() failed with errno \(err)")
        }

        let secret = MV3PairingCodeCodec.generateSecret()
        self.listeningPort = assignedPort
        self.currentSecret = secret
        self.currentPairingCode = MV3PairingCodeCodec.encode(port: assignedPort, secret: secret)
        self.lockedExtensionID = nil
        self.listenFDLock.withLock { $0 = fd }
        self.runningFlagLock.withLock { $0 = true }

        startAcceptLoop(listenFD: fd, port: assignedPort)
        return self.currentPairingCode
    }

    /// Rotates the 256-bit secret, clears extension lock, disconnects any active client, and returns the new pairing code.
    @discardableResult
    public func refreshPairingCode() throws -> String {
        guard isRunning else {
            return try start()
        }
        disconnectClientInternal(sendRevokedFrame: true)
        let secret = MV3PairingCodeCodec.generateSecret()
        self.currentSecret = secret
        self.lockedExtensionID = nil
        self.currentPairingCode = MV3PairingCodeCodec.encode(port: listeningPort, secret: secret)
        return self.currentPairingCode
    }

    /// Disconnects the currently paired extension and rotates the pairing secret so the old code cannot silently reconnect.
    @discardableResult
    public func disconnectClient() -> String {
        disconnectClientInternal(sendRevokedFrame: true)
        if isRunning {
            let secret = MV3PairingCodeCodec.generateSecret()
            self.currentSecret = secret
            self.lockedExtensionID = nil
            self.currentPairingCode = MV3PairingCodeCodec.encode(port: listeningPort, secret: secret)
        }
        return self.currentPairingCode
    }

    /// Gracefully stops the listener and disconnects any active client, releasing the loopback port immediately.
    public func stop() {
        runningFlagLock.withLock { $0 = false }
        let fd = listenFDLock.withLock { current -> Int32 in
            let prev = current
            current = -1
            return prev
        }
        if fd >= 0 {
            _ = Darwin.shutdown(fd, SHUT_RDWR)
            _ = Darwin.close(fd)
        }
        disconnectClientInternal(sendRevokedFrame: false)
        listeningPort = 0
        currentSecret = Data()
        currentPairingCode = ""
        lockedExtensionID = nil
        pendingFetchQueue.removeAll()
    }

    /// Non-blocking synchronous socket teardown strictly for `applicationWillTerminate`.
    public nonisolated func stopSynchronously() {
        runningFlagLock.withLock { $0 = false }
        let fd = listenFDLock.withLock { current -> Int32 in
            let prev = current
            current = -1
            return prev
        }
        if fd >= 0 {
            _ = Darwin.shutdown(fd, SHUT_RDWR)
            _ = Darwin.close(fd)
        }
        let client = activeClientLock.withLock { current -> MV3RelayClientConnection? in
            let prev = current
            current = nil
            return prev
        }
        client?.close()
    }

    // MARK: - RPC Transport

    public func sendRPC(
        method: String,
        params: [String: JSONValue] = [:],
        timeoutSeconds: TimeInterval = 20.0
    ) async throws -> JSONValue {
        guard let client = activeClient else {
            throw MV3RelayError.notConnected
        }
        let reqID = "rpc_\(rpcSeq)"
        rpcSeq += 1

        let timeoutNs = UInt64(max(0.05, timeoutSeconds) * 1_000_000_000.0)
        let timeoutTask = Task { [weak self] in
            do {
                try await Task.sleep(nanoseconds: timeoutNs)
                await self?.failPendingRPC(id: reqID, error: MV3RelayError.timeout(method: method))
            } catch {
                // Cancelled when response arrives in time.
            }
        }
        defer { timeoutTask.cancel() }

        return try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { (cont: CheckedContinuation<JSONValue, Error>) in
                guard self.activeClient?.id == client.id else {
                    cont.resume(throwing: MV3RelayError.notConnected)
                    return
                }
                self.pendingRPCs[reqID] = cont
                let sent = client.sendTextJSON([
                    "type": .string("rpc_request"),
                    "id": .string(reqID),
                    "method": .string(method),
                    "params": .object(params),
                ])
                if !sent {
                    if let pending = self.pendingRPCs.removeValue(forKey: reqID) {
                        pending.resume(throwing: MV3RelayError.notConnected)
                    }
                }
            }
        } onCancel: {
            Task { [weak self] in
                await self?.failPendingRPC(id: reqID, error: CancellationError())
            }
        }
    }

    // MARK: - Accept Loop & Per-Connection Worker

    private func startAcceptLoop(listenFD: Int32, port: UInt16) {
        let runningLock = self.runningFlagLock
        let queue = DispatchQueue(label: "com.eloxt.fairy.mv3relay.accept", qos: .userInitiated)
        queue.async { [weak self] in
            while runningLock.withLock({ $0 }) {
                var pfd = pollfd(fd: listenFD, events: Int16(POLLIN), revents: 0)
                let ready = Darwin.poll(&pfd, 1, 100)
                if ready < 0 {
                    if errno == EINTR { continue }
                    break
                }
                if ready == 0 {
                    continue
                }
                if (pfd.revents & Int16(POLLERR | POLLHUP | POLLNVAL)) != 0 {
                    break
                }
                var peerAddr = sockaddr_in()
                var peerLen = socklen_t(MemoryLayout<sockaddr_in>.size)
                let clientFD = withUnsafeMutablePointer(to: &peerAddr) { ptr -> Int32 in
                    ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { sockPtr in
                        Darwin.accept(listenFD, sockPtr, &peerLen)
                    }
                }
                if clientFD < 0 {
                    if errno == EINTR || errno == EAGAIN { continue }
                    break
                }
                _ = Darwin.fcntl(clientFD, F_SETFD, FD_CLOEXEC)
                var yes: Int32 = 1
                _ = Darwin.setsockopt(clientFD, SOL_SOCKET, SO_NOSIGPIPE, &yes, socklen_t(MemoryLayout<Int32>.size))

                guard let server = self else {
                    _ = Darwin.close(clientFD)
                    break
                }
                let connQueue = DispatchQueue(
                    label: "com.eloxt.fairy.mv3relay.conn.\(clientFD)",
                    qos: .userInitiated
                )
                connQueue.async {
                    Self.handleClientSocket(fd: clientFD, expectedPort: port, server: server)
                }
            }
        }
    }

    private nonisolated static func handleClientSocket(
        fd: Int32,
        expectedPort: UInt16,
        server: MV3RelayServer
    ) {
        // 1. Read HTTP upgrade request with 5s timeout and 16 KiB cap.
        guard let httpRequest = readHTTPRequest(fd: fd, timeoutMs: 5_000, maxBytes: maxHTTPHeaderBytes) else {
            writeHTTPResponse(fd: fd, statusLine: "400 Bad Request")
            _ = Darwin.close(fd)
            return
        }

        // 2. Parse request line: strictly `GET /relay HTTP/1.1` (no query string allowed!).
        guard httpRequest.method == "GET",
              httpRequest.path == "/relay",
              httpRequest.httpVersion.hasPrefix("HTTP/1.1")
        else {
            writeHTTPResponse(fd: fd, statusLine: "403 Forbidden")
            _ = Darwin.close(fd)
            return
        }

        // Layer 1: Strict Host validation (`127.0.0.1:<listeningPort>`) — blocks DNS rebinding.
        guard let hostHeader = httpRequest.headers["host"],
              MV3PairingCodeCodec.isValidLoopbackHostHeader(hostHeader, expectedPort: expectedPort)
        else {
            writeHTTPResponse(fd: fd, statusLine: "403 Forbidden")
            _ = Darwin.close(fd)
            return
        }

        // Layer 2: Strict Origin validation (`^chrome-extension://[a-p]{32}$`) — blocks web/null/file CSRF.
        guard let originHeader = httpRequest.headers["origin"],
              let originExtensionID = MV3PairingCodeCodec.validatedExtensionID(fromOrigin: originHeader)
        else {
            writeHTTPResponse(fd: fd, statusLine: "403 Forbidden")
            _ = Darwin.close(fd)
            return
        }

        // Verify RFC 6455 WebSocket upgrade headers.
        let upgrade = (httpRequest.headers["upgrade"] ?? "").lowercased()
        let connection = (httpRequest.headers["connection"] ?? "").lowercased()
        let wsVersion = (httpRequest.headers["sec-websocket-version"] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        let wsKey = (httpRequest.headers["sec-websocket-key"] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        guard upgrade == "websocket",
              connection.contains("upgrade"),
              wsVersion == "13",
              !wsKey.isEmpty
        else {
            writeHTTPResponse(fd: fd, statusLine: "400 Bad Request")
            _ = Darwin.close(fd)
            return
        }

        // Complete WebSocket handshake (zero CORS headers!).
        let acceptKey = computeWebSocketAccept(key: wsKey)
        let upgradeResponse =
            "HTTP/1.1 101 Switching Protocols\r\n" +
            "Upgrade: websocket\r\n" +
            "Connection: Upgrade\r\n" +
            "Sec-WebSocket-Accept: \(acceptKey)\r\n\r\n"
        guard MV3RelayClientConnection.writeAll(fd: fd, data: Data(upgradeResponse.utf8)) else {
            _ = Darwin.close(fd)
            return
        }

        let conn = MV3RelayClientConnection(fd: fd, extensionID: originExtensionID)
        let nonce = MV3PairingCodeCodec.generateNonceHex()

        // Layer 3: Send 256-bit random challenge nonce; enforce strict pre-auth timeout.
        guard conn.sendTextJSON([
            "type": .string("auth_challenge"),
            "nonce": .string(nonce),
        ]) else {
            conn.close()
            return
        }

        let authDeadline = Date().addingTimeInterval(server.authTimeoutSeconds)
        var isAuthenticated = false
        var reader = WebSocketStreamReader(fd: fd, initialBuffer: httpRequest.remainder)

        while true {
            let pollTimeoutMs: Int32
            if !isAuthenticated {
                let remaining = authDeadline.timeIntervalSinceNow
                if remaining <= 0 {
                    _ = conn.sendTextJSON(["type": .string("auth_error"), "code": .string("auth_timeout")])
                    conn.sendClose(code: 4001)
                    break
                }
                pollTimeoutMs = max(10, Int32((remaining * 1000.0).rounded(.up)))
            } else {
                pollTimeoutMs = 200
            }

            let step = reader.readNextMessage(pollTimeoutMs: pollTimeoutMs, maxMessageBytes: maxFramePayloadBytes)
            switch step {
            case .timeout:
                if !isAuthenticated && Date() >= authDeadline {
                    _ = conn.sendTextJSON(["type": .string("auth_error"), "code": .string("auth_timeout")])
                    conn.sendClose(code: 4001)
                    conn.close()
                    return
                }
                if conn.fileDescriptor < 0 {
                    return
                }
                continue

            case .ping(let payload):
                _ = conn.sendPong(payload)
                continue

            case .pong:
                continue

            case .close:
                conn.sendClose(code: 1000)
                conn.close()
                if isAuthenticated {
                    Task { await server.handleAuthenticatedClientDisconnected(connID: conn.id) }
                }
                return

            case .protocolError(let closeCode):
                conn.sendClose(code: closeCode)
                conn.close()
                if isAuthenticated {
                    Task { await server.handleAuthenticatedClientDisconnected(connID: conn.id) }
                }
                return

            case .eof:
                conn.close()
                if isAuthenticated {
                    Task { await server.handleAuthenticatedClientDisconnected(connID: conn.id) }
                }
                return

            case .text(let payload):
                guard let root = try? FairyJSON.decoder.decode(JSONValue.self, from: payload),
                      case .object(let dict) = root,
                      let msgType = dict["type"]?.stringValue
                else {
                    if !isAuthenticated {
                        _ = conn.sendTextJSON(["type": .string("auth_error"), "code": .string("invalid_payload")])
                        conn.sendClose(code: 1002)
                        conn.close()
                        return
                    }
                    continue
                }

                if !isAuthenticated {
                    guard msgType == "auth_response" else {
                        _ = conn.sendTextJSON(["type": .string("auth_error"), "code": .string("unauthenticated")])
                        conn.sendClose(code: 4002)
                        conn.close()
                        return
                    }
                    let authSem = DispatchSemaphore(value: 0)
                    let authResultBox = OSAllocatedUnfairLock<AuthVerificationResult>(initialState: .failed("auth_failed"))
                    Task {
                        let result = await server.verifyAndPromoteClient(
                            conn: conn,
                            nonce: nonce,
                            originExtensionID: originExtensionID,
                            message: dict
                        )
                        authResultBox.withLock { $0 = result }
                        authSem.signal()
                    }
                    authSem.wait()

                    switch authResultBox.withLock({ $0 }) {
                    case .ok:
                        isAuthenticated = true
                    case .failed(let errCode):
                        _ = conn.sendTextJSON(["type": .string("auth_error"), "code": .string(errCode)])
                        conn.sendClose(code: 4003)
                        conn.close()
                        return
                    }
                } else {
                    Task {
                        await server.handleAuthenticatedMessage(conn: conn, type: msgType, dict: dict)
                    }
                }
            }
        }

        conn.close()
        if isAuthenticated {
            Task { await server.handleAuthenticatedClientDisconnected(connID: conn.id) }
        }
    }

    // MARK: - Auth Verification & Inbound Dispatch

    private enum AuthVerificationResult: Sendable {
        case ok
        case failed(String)
    }

    private func verifyAndPromoteClient(
        conn: MV3RelayClientConnection,
        nonce: String,
        originExtensionID: String,
        message: [String: JSONValue]
    ) -> AuthVerificationResult {
        guard isRunning, currentSecret.count == MV3PairingCodeCodec.secretByteLength else {
            return .failed("relay_stopped")
        }
        guard let claimedExtID = message["extension_id"]?.stringValue,
              claimedExtID == originExtensionID,
              MV3PairingCodeCodec.isValidExtensionID(claimedExtID)
        else {
            return .failed("extension_id_mismatch")
        }
        if let locked = lockedExtensionID, locked != claimedExtID {
            return .failed("extension_locked")
        }
        guard let providedHMAC = message["hmac"]?.stringValue?.lowercased(),
              providedHMAC.utf8.count == 64
        else {
            return .failed("invalid_hmac")
        }
        let expectedHMAC = MV3PairingCodeCodec.computeAuthHMAC(
            secret: currentSecret,
            nonce: nonce,
            extensionID: originExtensionID
        )
        guard MV3PairingCodeCodec.constantTimeEqual(Data(providedHMAC.utf8), Data(expectedHMAC.utf8)) else {
            return .failed("invalid_hmac")
        }

        // Replace any previous connection from the same locked extension cleanly.
        if let previous = activeClient, previous.id != conn.id {
            previous.sendClose(code: 1000)
            previous.close()
            failAllPendingRPCs(with: MV3RelayError.notConnected)
        }

        lockedExtensionID = originExtensionID
        activeClient = conn
        activeClientLock.withLock { $0 = conn }

        let browserName = sanitizeLabel(message["browser_name"]?.stringValue ?? "", fallback: "Chrome")
        let version = sanitizeLabel(message["version"]?.stringValue ?? "", fallback: "1.0.0")
        activeBrowserName = browserName
        activeExtensionID = originExtensionID

        _ = conn.sendTextJSON(["type": .string("auth_ok")])
        eventHandler?(.connected(browserName: browserName, extensionID: originExtensionID, version: version))
        return .ok
    }

    private func handleAuthenticatedClientDisconnected(connID: UUID) {
        guard activeClient?.id == connID else { return }
        activeClient = nil
        activeClientLock.withLock { current in
            if current?.id == connID { current = nil }
        }
        activeBrowserName = ""
        activeExtensionID = ""
        failAllPendingRPCs(with: MV3RelayError.notConnected)
        eventHandler?(.disconnected)
    }

    private func handleAuthenticatedMessage(
        conn: MV3RelayClientConnection,
        type: String,
        dict: [String: JSONValue]
    ) {
        guard activeClient?.id == conn.id else { return }

        switch type {
        case "ping":
            _ = conn.sendTextJSON(["type": .string("pong")])

        case "pong":
            break

        case "rpc_response":
            guard let reqID = dict["id"]?.stringValue,
                  let cont = pendingRPCs.removeValue(forKey: reqID)
            else { return }
            if case .object(let errObj) = dict["error"] {
                let code = errObj["code"]?.stringValue ?? "extension_error"
                let message = errObj["message"]?.stringValue ?? "Browser extension request failed."
                cont.resume(throwing: MV3RelayError.rpcError(code: code, message: message))
            } else {
                cont.resume(returning: dict["result"] ?? .object([:]))
            }

        case "fetch_check":
            guard let checkID = dict["check_id"]?.stringValue, !checkID.isEmpty else { return }
            let urlStr = dict["url"]?.stringValue ?? ""
            let resourceType = dict["resource_type"]?.stringValue ?? ""
            let handler = self.fetchCheckHandler
            enqueueFetchCheck { [weak conn] in
                let allow = await handler(urlStr, resourceType)
                _ = conn?.sendTextJSON([
                    "type": .string("fetch_decision"),
                    "check_id": .string(checkID),
                    "allow": .bool(allow),
                ])
            }

        case "status":
            let count = Int(dict["managed_tab_count"]?.intValue ?? 0)
            let activeTabID = dict["active_tab_id"]?.stringValue ?? ""
            eventHandler?(.statusUpdated(managedTabCount: max(0, count), activeTabID: activeTabID))

        case "human_takeover":
            let reason = dict["reason"]?.stringValue ?? "user_takeover"
            let tabID = dict["tab_id"]?.stringValue ?? ""
            eventHandler?(.humanTakeover(reason: reason, tabID: tabID))

        case "tab_closed":
            let tabID = dict["tab_id"]?.stringValue ?? ""
            eventHandler?(.tabClosed(tabID: tabID))

        default:
            break
        }
    }

    private func enqueueFetchCheck(_ work: @escaping @Sendable () async -> Void) {
        if inFlightFetchChecks < Self.maxConcurrentFetchChecks {
            launchFetchCheck(work)
        } else if pendingFetchQueue.count < 256 {
            pendingFetchQueue.append(work)
        }
    }

    private func launchFetchCheck(_ work: @escaping @Sendable () async -> Void) {
        inFlightFetchChecks += 1
        Task { [weak self] in
            await work()
            await self?.finishFetchCheck()
        }
    }

    private func finishFetchCheck() {
        inFlightFetchChecks = max(0, inFlightFetchChecks - 1)
        if !pendingFetchQueue.isEmpty && inFlightFetchChecks < Self.maxConcurrentFetchChecks {
            let next = pendingFetchQueue.removeFirst()
            launchFetchCheck(next)
        }
    }

    private func disconnectClientInternal(sendRevokedFrame: Bool) {
        let hadClient = activeClient != nil
        if let client = activeClient {
            if sendRevokedFrame {
                _ = client.sendTextJSON(["type": .string("auth_error"), "code": .string("disconnected_by_user")])
            }
            client.sendClose(code: 1000)
            client.close()
        }
        activeClient = nil
        activeClientLock.withLock { $0 = nil }
        activeBrowserName = ""
        activeExtensionID = ""
        failAllPendingRPCs(with: MV3RelayError.notConnected)
        if hadClient {
            eventHandler?(.disconnected)
        }
    }

    private func failPendingRPC(id: String, error: Error) {
        if let cont = pendingRPCs.removeValue(forKey: id) {
            cont.resume(throwing: error)
        }
    }

    private func failAllPendingRPCs(with error: Error) {
        let waiting = pendingRPCs
        pendingRPCs.removeAll()
        for (_, cont) in waiting {
            cont.resume(throwing: error)
        }
    }

    private func sanitizeLabel(_ raw: String, fallback: String) -> String {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return fallback }
        let scalars = trimmed.unicodeScalars.filter { $0.value >= 0x20 && $0.value != 0x7F }.prefix(48)
        let cleaned = String(String.UnicodeScalarView(scalars)).trimmingCharacters(in: .whitespacesAndNewlines)
        return cleaned.isEmpty ? fallback : cleaned
    }

    // MARK: - HTTP Upgrade & RFC 6455 Framing Helpers

    private struct ParsedHTTPRequest {
        let method: String
        let path: String
        let httpVersion: String
        let headers: [String: String]
        let remainder: Data
    }

    private nonisolated static func readHTTPRequest(
        fd: Int32,
        timeoutMs: Int32,
        maxBytes: Int
    ) -> ParsedHTTPRequest? {
        let delimiter = Data("\r\n\r\n".utf8)
        var buffer = Data()
        var scratch = [UInt8](repeating: 0, count: 4096)
        let deadline = Date().addingTimeInterval(Double(timeoutMs) / 1000.0)

        while true {
            if let range = buffer.range(of: delimiter) {
                let headerData = buffer.subdata(in: 0..<range.lowerBound)
                let remainder = buffer.subdata(in: range.upperBound..<buffer.count)
                return parseHTTPHeaderBlock(headerData, remainder: remainder)
            }
            if buffer.count >= maxBytes {
                return nil
            }
            let remaining = deadline.timeIntervalSinceNow
            if remaining <= 0 {
                return nil
            }
            var pfd = pollfd(fd: fd, events: Int16(POLLIN), revents: 0)
            let ready = Darwin.poll(&pfd, 1, max(10, Int32((remaining * 1000.0).rounded(.up))))
            if ready <= 0 {
                if ready < 0 && errno == EINTR { continue }
                return nil
            }
            let n = Darwin.recv(fd, &scratch, scratch.count, 0)
            if n <= 0 {
                if n < 0 && errno == EINTR { continue }
                return nil
            }
            buffer.append(contentsOf: scratch[0..<n])
        }
    }

    private nonisolated static func parseHTTPHeaderBlock(
        _ data: Data,
        remainder: Data
    ) -> ParsedHTTPRequest? {
        guard let text = String(data: data, encoding: .utf8) else { return nil }
        let lines = text.components(separatedBy: "\r\n")
        guard let requestLine = lines.first else { return nil }
        let parts = requestLine.split(separator: " ", omittingEmptySubsequences: false)
        guard parts.count == 3 else { return nil }

        var headers: [String: String] = [:]
        for line in lines.dropFirst() {
            guard let colon = line.firstIndex(of: ":") else { continue }
            let key = line[..<colon].trimmingCharacters(in: .whitespaces).lowercased()
            let value = line[line.index(after: colon)...].trimmingCharacters(in: .whitespaces)
            if !key.isEmpty {
                headers[key] = value
            }
        }
        return ParsedHTTPRequest(
            method: String(parts[0]),
            path: String(parts[1]),
            httpVersion: String(parts[2]),
            headers: headers,
            remainder: remainder
        )
    }

    private nonisolated static func writeHTTPResponse(fd: Int32, statusLine: String) {
        let resp =
            "HTTP/1.1 \(statusLine)\r\n" +
            "Content-Length: 0\r\n" +
            "Connection: close\r\n\r\n"
        _ = MV3RelayClientConnection.writeAll(fd: fd, data: Data(resp.utf8))
    }

    private nonisolated static func computeWebSocketAccept(key: String) -> String {
        let magic = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
        let digest = Insecure.SHA1.hash(data: Data((key + magic).utf8))
        return Data(digest).base64EncodedString()
    }

    private enum WebSocketReadResult {
        case text(Data)
        case ping(Data)
        case pong(Data)
        case close
        case timeout
        case eof
        case protocolError(UInt16)
    }

    private struct WebSocketStreamReader {
        let fd: Int32
        var buffer: Data
        private var fragmentedBuffer = Data()
        private var inFragmentedText = false

        init(fd: Int32, initialBuffer: Data) {
            self.fd = fd
            self.buffer = initialBuffer
        }

        mutating func readNextMessage(pollTimeoutMs: Int32, maxMessageBytes: Int) -> WebSocketReadResult {
            while true {
                if let parsed = tryConsumeOneFrame(maxMessageBytes: maxMessageBytes) {
                    switch parsed {
                    case .textFrame(let fin, let data):
                        if inFragmentedText {
                            return .protocolError(1002)
                        }
                        if fin {
                            return .text(data)
                        }
                        inFragmentedText = true
                        fragmentedBuffer = data
                        continue

                    case .continuationFrame(let fin, let data):
                        guard inFragmentedText else {
                            return .protocolError(1002)
                        }
                        guard fragmentedBuffer.count + data.count <= maxMessageBytes else {
                            return .protocolError(1009)
                        }
                        fragmentedBuffer.append(data)
                        if fin {
                            let assembled = fragmentedBuffer
                            fragmentedBuffer.removeAll(keepingCapacity: false)
                            inFragmentedText = false
                            return .text(assembled)
                        }
                        continue

                    case .ping(let data):
                        return .ping(data)
                    case .pong(let data):
                        return .pong(data)
                    case .close:
                        return .close
                    case .protocolError(let code):
                        return .protocolError(code)
                    }
                }

                var pfd = pollfd(fd: fd, events: Int16(POLLIN), revents: 0)
                let ready = Darwin.poll(&pfd, 1, pollTimeoutMs)
                if ready < 0 {
                    if errno == EINTR { continue }
                    return .eof
                }
                if ready == 0 {
                    return .timeout
                }
                var chunk = [UInt8](repeating: 0, count: 16384)
                let n = Darwin.recv(fd, &chunk, chunk.count, 0)
                if n <= 0 {
                    if n < 0 && errno == EINTR { continue }
                    return .eof
                }
                buffer.append(contentsOf: chunk[0..<n])
            }
        }

        private enum ParsedFrame {
            case textFrame(fin: Bool, data: Data)
            case continuationFrame(fin: Bool, data: Data)
            case ping(Data)
            case pong(Data)
            case close
            case protocolError(UInt16)
        }

        private mutating func tryConsumeOneFrame(maxMessageBytes: Int) -> ParsedFrame? {
            guard buffer.count >= 2 else { return nil }
            let b0 = buffer[buffer.startIndex]
            let b1 = buffer[buffer.startIndex + 1]
            let fin = (b0 & 0x80) != 0
            let rsv = b0 & 0x70
            let opcode = b0 & 0x0F
            let masked = (b1 & 0x80) != 0

            // Reject non-zero RSV bits and unmasked client-to-server frames per RFC 6455.
            guard rsv == 0, masked else {
                return .protocolError(1002)
            }

            var headerLen = 2
            var payloadLen: UInt64 = UInt64(b1 & 0x7F)
            if payloadLen == 126 {
                guard buffer.count >= 4 else { return nil }
                payloadLen = (UInt64(buffer[buffer.startIndex + 2]) << 8)
                    | UInt64(buffer[buffer.startIndex + 3])
                headerLen = 4
            } else if payloadLen == 127 {
                guard buffer.count >= 10 else { return nil }
                var len64: UInt64 = 0
                for i in 0..<8 {
                    len64 = (len64 << 8) | UInt64(buffer[buffer.startIndex + 2 + i])
                }
                if (len64 & 0x8000_0000_0000_0000) != 0 {
                    return .protocolError(1002)
                }
                payloadLen = len64
                headerLen = 10
            }

            // Enforce 2 MiB ceiling BEFORE buffering the payload.
            if payloadLen > UInt64(maxMessageBytes) {
                return .protocolError(1009)
            }
            let intPayloadLen = Int(payloadLen)
            let isControl = (opcode & 0x08) != 0
            if isControl && (!fin || intPayloadLen > 125) {
                return .protocolError(1002)
            }

            let totalFrameLen = headerLen + 4 + intPayloadLen
            guard buffer.count >= totalFrameLen else { return nil }

            let maskStart = buffer.startIndex + headerLen
            let mask: [UInt8] = [
                buffer[maskStart],
                buffer[maskStart + 1],
                buffer[maskStart + 2],
                buffer[maskStart + 3],
            ]
            var unmasked = Data(count: intPayloadLen)
            unmasked.withUnsafeMutableBytes { dst in
                buffer.withUnsafeBytes { src in
                    guard let dstPtr = dst.baseAddress?.assumingMemoryBound(to: UInt8.self),
                          let srcPtr = src.baseAddress?.assumingMemoryBound(to: UInt8.self)
                    else { return }
                    let baseOffset = headerLen + 4
                    for i in 0..<intPayloadLen {
                        dstPtr[i] = srcPtr[baseOffset + i] ^ mask[i & 3]
                    }
                }
            }
            buffer.removeFirst(totalFrameLen)

            switch opcode {
            case 0x0:
                return .continuationFrame(fin: fin, data: unmasked)
            case 0x1:
                return .textFrame(fin: fin, data: unmasked)
            case 0x8:
                return .close
            case 0x9:
                return .ping(unmasked)
            case 0xA:
                return .pong(unmasked)
            default:
                // Reject binary / unknown opcodes (relay uses UTF-8 JSON text frames only).
                return .protocolError(1003)
            }
        }
    }
}
