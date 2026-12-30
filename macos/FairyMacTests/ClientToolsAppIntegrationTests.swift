import AppKit
import CryptoKit
import Darwin
import FairyCore
@testable import Fairy
import Foundation
import os
import XCTest

// MARK: - Local Loopback RFC 6455 WebSocket Test Server (127.0.0.1, Zero External Network)

private struct CapturedWSUpgradeRequest: Sendable {
    let method: String
    let rawTarget: String
    let headers: [String: String] // lowercased keys

    var pathWithoutQuery: String {
        if let idx = rawTarget.firstIndex(of: "?") {
            return String(rawTarget[..<idx])
        }
        return rawTarget
    }

    var hasQuery: Bool {
        rawTarget.contains("?")
    }
}

private struct ReceivedWSFrame: Sendable {
    let connectionID: Int
    let envelope: ClientToolsWSEnvelope
    let rawText: String
}

private final class LoopbackWebSocketServer: @unchecked Sendable {
    private struct State {
        var stopped = false
        var listenFD: Int32 = -1
        var nextConnID = 1
        var activeClientFDs: [Int: Int32] = [:]
        var upgrades: [CapturedWSUpgradeRequest] = []
        var receivedFrames: [ReceivedWSFrame] = []
        var disconnectedConnIDs: Set<Int> = []
        var upgradeDecision: (@Sendable (CapturedWSUpgradeRequest, Int) -> Int?)?
        var autoHelloAck = true
    }

    private let state = OSAllocatedUnfairLock(initialState: State())
    private let acceptQueue = DispatchQueue(label: "com.eloxt.fairy.tests.loopback-ws.accept", qos: .userInitiated)
    private let ioQueue = DispatchQueue(label: "com.eloxt.fairy.tests.loopback-ws.io", qos: .userInitiated, attributes: .concurrent)

    let port: UInt16

    var baseHTTPURLString: String {
        "http://127.0.0.1:\(port)"
    }

    init(
        autoHelloAck: Bool = true,
        upgradeDecision: (@Sendable (CapturedWSUpgradeRequest, Int) -> Int?)? = nil
    ) throws {
        let fd = Darwin.socket(AF_INET, SOCK_STREAM, 0)
        guard fd >= 0 else {
            throw NSError(domain: NSPOSIXErrorDomain, code: Int(errno))
        }

        var reuse: Int32 = 1
        _ = Darwin.setsockopt(fd, SOL_SOCKET, SO_REUSEADDR, &reuse, socklen_t(MemoryLayout<Int32>.size))
        var noSigPipe: Int32 = 1
        _ = Darwin.setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &noSigPipe, socklen_t(MemoryLayout<Int32>.size))

        var addr = sockaddr_in()
        addr.sin_len = UInt8(MemoryLayout<sockaddr_in>.size)
        addr.sin_family = sa_family_t(AF_INET)
        addr.sin_port = 0
        addr.sin_addr = in_addr(s_addr: inet_addr("127.0.0.1"))

        let bindRC = withUnsafePointer(to: &addr) { ptr in
            ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { sa in
                Darwin.bind(fd, sa, socklen_t(MemoryLayout<sockaddr_in>.size))
            }
        }
        guard bindRC == 0 else {
            let err = errno
            _ = Darwin.close(fd)
            throw NSError(domain: NSPOSIXErrorDomain, code: Int(err))
        }

        guard Darwin.listen(fd, 16) == 0 else {
            let err = errno
            _ = Darwin.close(fd)
            throw NSError(domain: NSPOSIXErrorDomain, code: Int(err))
        }

        var boundAddr = sockaddr_in()
        var boundLen = socklen_t(MemoryLayout<sockaddr_in>.size)
        let nameRC = withUnsafeMutablePointer(to: &boundAddr) { ptr in
            ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { sa in
                Darwin.getsockname(fd, sa, &boundLen)
            }
        }
        guard nameRC == 0 else {
            let err = errno
            _ = Darwin.close(fd)
            throw NSError(domain: NSPOSIXErrorDomain, code: Int(err))
        }

        self.port = UInt16(bigEndian: boundAddr.sin_port)
        state.withLock { s in
            s.listenFD = fd
            s.autoHelloAck = autoHelloAck
            s.upgradeDecision = upgradeDecision
        }

        acceptQueue.async { [weak self] in
            self?.runAcceptLoop(listenFD: fd)
        }
    }

    deinit {
        stop()
    }

    func stop() {
        let toClose: (listenFD: Int32, clientFDs: [Int32]) = state.withLock { s in
            if s.stopped { return (-1, []) }
            s.stopped = true
            let lfd = s.listenFD
            s.listenFD = -1
            let clients = Array(s.activeClientFDs.values)
            s.activeClientFDs.removeAll()
            return (lfd, clients)
        }
        if toClose.listenFD >= 0 {
            _ = Darwin.shutdown(toClose.listenFD, SHUT_RDWR)
            _ = Darwin.close(toClose.listenFD)
        }
        for cfd in toClose.clientFDs {
            _ = Darwin.shutdown(cfd, SHUT_RDWR)
            _ = Darwin.close(cfd)
        }
    }

    var upgrades: [CapturedWSUpgradeRequest] {
        state.withLock { $0.upgrades }
    }

    var receivedFrames: [ReceivedWSFrame] {
        state.withLock { $0.receivedFrames }
    }

    var activeConnectionCount: Int {
        state.withLock { $0.activeClientFDs.count }
    }

    func isConnectionDisconnected(_ connID: Int) -> Bool {
        state.withLock { $0.disconnectedConnIDs.contains(connID) }
    }

    @discardableResult
    func sendEnvelope<P: Encodable>(
        connectionID: Int? = nil,
        type: ClientToolsWSMessageType,
        callID: String? = nil,
        payload: P
    ) -> Bool {
        guard let data = try? ClientToolsWSEnvelope.encode(type: type, callID: callID, payload: payload) else {
            return false
        }
        let targetFD: Int32? = state.withLock { s in
            if let connectionID {
                return s.activeClientFDs[connectionID]
            }
            return s.activeClientFDs.sorted(by: { $0.key > $1.key }).first?.value
        }
        guard let fd = targetFD else { return false }
        return Self.writeWSFrame(fd: fd, opcode: 0x01, payload: data)
    }

    // MARK: - Accept & Connection Loops

    private func runAcceptLoop(listenFD: Int32) {
        while true {
            var clientAddr = sockaddr_in()
            var addrLen = socklen_t(MemoryLayout<sockaddr_in>.size)
            let clientFD = withUnsafeMutablePointer(to: &clientAddr) { ptr in
                ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { sa in
                    Darwin.accept(listenFD, sa, &addrLen)
                }
            }
            if clientFD < 0 {
                let err = errno
                if err == EINTR { continue }
                break
            }

            var noSigPipe: Int32 = 1
            _ = Darwin.setsockopt(clientFD, SOL_SOCKET, SO_NOSIGPIPE, &noSigPipe, socklen_t(MemoryLayout<Int32>.size))

            ioQueue.async { [weak self] in
                self?.handleClient(fd: clientFD)
            }
        }
    }

    private func handleClient(fd: Int32) {
        guard let upgrade = Self.readHTTPUpgradeRequest(fd: fd) else {
            _ = Darwin.close(fd)
            return
        }

        let (connID, statusOverride, autoAck): (Int, Int?, Bool) = state.withLock { s in
            let attemptNumber = s.upgrades.count + 1
            s.upgrades.append(upgrade)
            let overrideStatus = s.upgradeDecision?(upgrade, attemptNumber)
            if overrideStatus != nil {
                return (-1, overrideStatus, s.autoHelloAck)
            }
            let id = s.nextConnID
            s.nextConnID += 1
            s.activeClientFDs[id] = fd
            return (id, nil, s.autoHelloAck)
        }

        if let statusOverride {
            let reason = statusOverride == 401 ? "Unauthorized" : "Forbidden"
            let resp = "HTTP/1.1 \(statusOverride) \(reason)\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
            _ = Self.writeAll(fd: fd, data: Data(resp.utf8))
            _ = Darwin.shutdown(fd, SHUT_RDWR)
            _ = Darwin.close(fd)
            return
        }

        defer {
            state.withLock { s in
                s.activeClientFDs.removeValue(forKey: connID)
                s.disconnectedConnIDs.insert(connID)
            }
            _ = Darwin.shutdown(fd, SHUT_RDWR)
            _ = Darwin.close(fd)
        }

        guard let wsKey = upgrade.headers["sec-websocket-key"], !wsKey.isEmpty else {
            return
        }
        let acceptValue = Self.computeWebSocketAccept(key: wsKey)
        let response =
            "HTTP/1.1 101 Switching Protocols\r\n" +
            "Upgrade: websocket\r\n" +
            "Connection: Upgrade\r\n" +
            "Sec-WebSocket-Accept: \(acceptValue)\r\n\r\n"
        guard Self.writeAll(fd: fd, data: Data(response.utf8)) else {
            return
        }

        while let frame = Self.readWSFrame(fd: fd) {
            switch frame.opcode {
            case 0x01, 0x02: // text / binary
                let rawText = String(data: frame.payload, encoding: .utf8) ?? ""
                if let env = try? ClientToolsWSEnvelope.decode(from: frame.payload) {
                    state.withLock { s in
                        s.receivedFrames.append(ReceivedWSFrame(connectionID: connID, envelope: env, rawText: rawText))
                    }
                    if autoAck, env.type == .hello,
                       let hello = try? env.decodePayload(WSHelloPayload.self)
                    {
                        let ack = WSHelloAckPayload(
                            instanceID: hello.capabilities.instanceID,
                            serverTime: Date(),
                            heartbeatIntervalSeconds: 45,
                            presenceTTLSeconds: 120
                        )
                        if let ackData = try? ClientToolsWSEnvelope.encode(type: .helloAck, callID: nil, payload: ack) {
                            _ = Self.writeWSFrame(fd: fd, opcode: 0x01, payload: ackData)
                        }
                    } else if env.type == .heartbeat {
                        let ack = WSHeartbeatAckPayload(serverTime: Date())
                        if let ackData = try? ClientToolsWSEnvelope.encode(type: .heartbeatAck, callID: nil, payload: ack) {
                            _ = Self.writeWSFrame(fd: fd, opcode: 0x01, payload: ackData)
                        }
                    }
                }
            case 0x08: // close
                _ = Self.writeWSFrame(fd: fd, opcode: 0x08, payload: Data())
                return
            case 0x09: // ping
                _ = Self.writeWSFrame(fd: fd, opcode: 0x0A, payload: frame.payload)
            case 0x0A: // pong
                continue
            default:
                continue
            }
        }
    }

    // MARK: - RFC 6455 Framing Helpers

    private static func computeWebSocketAccept(key: String) -> String {
        let magic = key.trimmingCharacters(in: .whitespacesAndNewlines) + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
        let digest = Insecure.SHA1.hash(data: Data(magic.utf8))
        return Data(digest).base64EncodedString()
    }

    private static func readHTTPUpgradeRequest(fd: Int32) -> CapturedWSUpgradeRequest? {
        var buffer = Data()
        let marker = Data("\r\n\r\n".utf8)
        var chunk = [UInt8](repeating: 0, count: 4096)

        while buffer.range(of: marker) == nil && buffer.count < 64 * 1024 {
            let n = chunk.withUnsafeMutableBytes { raw -> Int in
                guard let base = raw.baseAddress else { return 0 }
                while true {
                    let rc = Darwin.read(fd, base, raw.count)
                    if rc < 0 && errno == EINTR { continue }
                    return rc
                }
            }
            if n <= 0 { return nil }
            buffer.append(contentsOf: chunk[0..<n])
        }

        guard let headerEnd = buffer.range(of: marker),
              let headerText = String(data: buffer[..<headerEnd.lowerBound], encoding: .utf8)
        else {
            return nil
        }

        let lines = headerText.components(separatedBy: "\r\n")
        guard let requestLine = lines.first else { return nil }
        let parts = requestLine.split(separator: " ", omittingEmptySubsequences: true)
        guard parts.count >= 2 else { return nil }
        let method = String(parts[0])
        let rawTarget = String(parts[1])

        var headers: [String: String] = [:]
        for line in lines.dropFirst() {
            guard let colon = line.firstIndex(of: ":") else { continue }
            let key = line[..<colon].trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            let val = line[line.index(after: colon)...].trimmingCharacters(in: .whitespacesAndNewlines)
            headers[key] = val
        }
        return CapturedWSUpgradeRequest(method: method, rawTarget: rawTarget, headers: headers)
    }

    private static func readExact(fd: Int32, count: Int) -> Data? {
        guard count >= 0 else { return nil }
        if count == 0 { return Data() }
        var out = Data(count: count)
        var offset = 0
        let ok = out.withUnsafeMutableBytes { raw -> Bool in
            guard let base = raw.baseAddress else { return false }
            while offset < count {
                let rc = Darwin.read(fd, base.advanced(by: offset), count - offset)
                if rc < 0 && errno == EINTR { continue }
                if rc <= 0 { return false }
                offset += rc
            }
            return true
        }
        return ok ? out : nil
    }

    private static func readWSFrame(fd: Int32) -> (opcode: UInt8, payload: Data)? {
        guard let hdr = readExact(fd: fd, count: 2) else { return nil }
        let b0 = hdr[0]
        let b1 = hdr[1]
        let opcode = b0 & 0x0F
        let masked = (b1 & 0x80) != 0
        var length = Int(b1 & 0x7F)

        if length == 126 {
            guard let ext = readExact(fd: fd, count: 2) else { return nil }
            length = (Int(ext[0]) << 8) | Int(ext[1])
        } else if length == 127 {
            guard let ext = readExact(fd: fd, count: 8) else { return nil }
            var v: UInt64 = 0
            for byte in ext {
                v = (v << 8) | UInt64(byte)
            }
            guard v <= UInt64(ClientToolsProtocolConstants.maxMessageSizeBytes) else { return nil }
            length = Int(v)
        }

        let maskKey: Data?
        if masked {
            guard let mk = readExact(fd: fd, count: 4) else { return nil }
            maskKey = mk
        } else {
            maskKey = nil
        }

        guard var payload = readExact(fd: fd, count: length) else { return nil }
        if let mk = maskKey {
            for i in 0..<payload.count {
                payload[i] ^= mk[i & 3]
            }
        }
        return (opcode, payload)
    }

    private static func writeWSFrame(fd: Int32, opcode: UInt8, payload: Data) -> Bool {
        var frame = Data()
        frame.append(0x80 | (opcode & 0x0F))
        let count = payload.count
        if count < 126 {
            frame.append(UInt8(count))
        } else if count <= 0xFFFF {
            frame.append(126)
            frame.append(UInt8((count >> 8) & 0xFF))
            frame.append(UInt8(count & 0xFF))
        } else {
            frame.append(127)
            let len64 = UInt64(count)
            for shift in stride(from: 56, through: 0, by: -8) {
                frame.append(UInt8((len64 >> shift) & 0xFF))
            }
        }
        frame.append(payload)
        return writeAll(fd: fd, data: frame)
    }

    private static func writeAll(fd: Int32, data: Data) -> Bool {
        guard !data.isEmpty else { return true }
        return data.withUnsafeBytes { raw -> Bool in
            guard let base = raw.baseAddress else { return false }
            var written = 0
            while written < data.count {
                let rc = Darwin.write(fd, base.advanced(by: written), data.count - written)
                if rc < 0 && errno == EINTR { continue }
                if rc <= 0 { return false }
                written += rc
            }
            return true
        }
    }
}

// MARK: - Deterministic Test Doubles (Zero Keychain, Zero TCC, Zero Carbon)

@MainActor
private final class IntegrationPermissionProbe: SystemPermissionProbing {
    var accessibility = false
    var screenRecording = false
    func isAccessibilityTrusted() -> Bool { accessibility }
    func isScreenRecordingGranted() -> Bool { screenRecording }
    func openSystemSettingsPrivacyPane(_ pane: SystemPrivacyPane) {}
}

private final class IntegrationScreenCapturer: ClientToolsScreenCapturer, Sendable {
    func hasScreenRecordingPermission() -> Bool { false }
    func listShareableWindows() async throws -> [ClientToolsWindowDescriptor] { [] }
    func capture(region: ScreenCaptureRegion) async throws -> ScreenCaptureResult {
        throw ScreenCaptureError.permissionRequired
    }
}

private final class IntegrationClipboardProvider: ClientToolsClipboardProvider, @unchecked Sendable {
    private let valueLock: OSAllocatedUnfairLock<String>

    init(initial: String = "clipboard-test-value") {
        self.valueLock = OSAllocatedUnfairLock(initialState: initial)
    }

    func readText() async -> String? {
        valueLock.withLock { $0 }
    }

    func readImageData() async -> Data? {
        nil
    }

    func writeText(_ text: String) async -> Bool {
        valueLock.withLock { $0 = text }
        return true
    }
}

private final class IntegrationWorkspaceOpener: ClientToolsWorkspaceOpener, @unchecked Sendable {
    func openURL(_ url: URL) async throws {}
    func openFile(at url: URL) async throws {}
    func revealFile(at url: URL) async throws {}
    func launchApplication(named appName: String) async throws {}
}

private final class IntegrationMockHTTPTransport: HTTPTransport, @unchecked Sendable {
    private let handler: @Sendable (HTTPRequest) async throws -> HTTPResponse

    init(handler: @escaping @Sendable (HTTPRequest) async throws -> HTTPResponse) {
        self.handler = handler
    }

    func send(_ request: HTTPRequest) async throws -> HTTPResponse {
        try await handler(request)
    }

    func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
        HTTPResponse(statusCode: 200, body: Data())
    }

    func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
        HTTPStreamResponse(statusCode: 200, headers: [:], chunks: AsyncThrowingStream { $0.finish() })
    }
}

@MainActor
private final class IntegrationHotKeyBackend: HotKeyBackend {
    var failSlots: Set<GlobalHotKeySlot> = []
    var failKeyCodeBySlot: [GlobalHotKeySlot: UInt32] = [:]
    private(set) var registered: [GlobalHotKeySlot: GlobalHotKeyDescriptor] = [:]

    func installHandler(_ onTrigger: @escaping @MainActor (GlobalHotKeySlot) -> Void) throws {}

    func register(slot: GlobalHotKeySlot, descriptor: GlobalHotKeyDescriptor) throws {
        if failSlots.contains(slot) || failKeyCodeBySlot[slot] == descriptor.keyCode {
            throw GlobalHotKeyError.conflictingShortcut(existingSlot: slot)
        }
        registered[slot] = descriptor
    }

    func unregister(slot: GlobalHotKeySlot) {
        registered.removeValue(forKey: slot)
    }

    func unregisterAll() {
        registered.removeAll()
    }

    func teardown() {
        registered.removeAll()
    }
}

// MARK: - End-to-End Integration Test Suite

final class ClientToolsAppIntegrationTests: XCTestCase {

    // MARK: - Helpers

    private func makeIsolatedDefaults() -> (UserDefaults, String) {
        let suite = "com.eloxt.fairy.tests.ct.integration.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        return (defaults, suite)
    }

    private func makeAuthLoginData(userID: String, email: String, accessToken: String, refreshToken: String) throws -> Data {
        let now = Date()
        let user = UserDTO(
            id: userID,
            email: email,
            nickname: "Integration User",
            role: .user,
            status: .active,
            createdAt: now,
            updatedAt: now
        )
        let resp = AuthResponse(
            accessToken: accessToken,
            accessExpiresAt: now.addingTimeInterval(3600),
            refreshToken: refreshToken,
            refreshExpiresAt: now.addingTimeInterval(86400),
            user: user
        )
        return try FairyJSON.encoder.encode(APIResponse(data: resp, error: nil))
    }

    private func makeMeData(userID: String, email: String) throws -> Data {
        let now = Date()
        let user = UserDTO(
            id: userID,
            email: email,
            nickname: "Integration User",
            role: .user,
            status: .active,
            createdAt: now,
            updatedAt: now
        )
        let me = MeResponse(user: user, activeModelSupportsVision: true)
        return try FairyJSON.encoder.encode(APIResponse(data: me, error: nil))
    }

    @MainActor
    private func waitUntil(
        timeout: TimeInterval = 5.0,
        pollIntervalNs: UInt64 = 15_000_000,
        condition: @MainActor () -> Bool
    ) async -> Bool {
        let deadline = Date().addingTimeInterval(timeout)
        while Date() < deadline {
            if condition() {
                return true
            }
            try? await Task.sleep(nanoseconds: pollIntervalNs)
        }
        return condition()
    }

    @MainActor
    private func makeCoordinator(
        session: AppSessionController,
        defaults: UserDefaults,
        clipboard: any ClientToolsClipboardProvider = IntegrationClipboardProvider(),
        deviceNameOverride: String? = "Zane/Mac..Studio"
    ) -> ClientToolsCoordinator {
        ClientToolsCoordinator(
            session: session,
            defaults: defaults,
            permissionProbe: IntegrationPermissionProbe(),
            wsFactory: URLSessionClientToolsWebSocketFactory(),
            screenCapturer: IntegrationScreenCapturer(),
            clipboard: clipboard,
            workspaceOpener: IntegrationWorkspaceOpener(),
            shellConfig: ShellToolManagerConfig(
                progressInterval: 0.05,
                silentHeartbeatInterval: 0.2,
                completedSessionTTL: 60.0
            ),
            installSystemWakeHooks: false,
            daemonTiming: ClientToolsCoordinatorDaemonTiming(
                heartbeatInterval: 10.0,
                pingTimeout: 2.0,
                initialBackoff: 0.05,
                maxBackoff: 0.2
            ),
            deviceNameOverride: deviceNameOverride,
            appVersionOverride: "4.0.0-test",
            autoManageSessionLifecycle: true
        )
    }

    // MARK: - 1. Full Login -> Loopback WS Connect -> Handshake & `hello` Protocol Parity + 401 Refresh

    @MainActor
    func test01_FullLoginLoopbackWSConnectHelloProtocolAnd401SingleFlightRefresh() async throws {
        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-ct-t1-\(UUID().uuidString)", isDirectory: true)
        let projectDir = tempRoot.appendingPathComponent("SecretProject", isDirectory: true)
        try FileManager.default.createDirectory(at: projectDir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        // Pre-seed migrated client_instance_id and pre-V2.20 partial legacy permissions
        // (allowFileWrite = true, allowOpenResource = true, allowShellExec = false, actionsUnifiedV220 = false).
        let migratedID = "mygo-migrated-inst_01"
        defaults.set(migratedID, forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey)
        let legacyConfig = LegacyLocalToolsConfig(
            permissionMode: .tiered,
            confirmHighRiskShell: true,
            allowScreenCapture: false,
            allowClipboardRead: false,
            allowClipboardWrite: false,
            authorizedDirs: [projectDir.path],
            allowFileWrite: true,
            allowOpenResource: true,
            allowShellExec: false,
            quickChatContextEnabled: true,
            actionsUnifiedV220: false
        )
        defaults.set(
            try JSONEncoder().encode(legacyConfig),
            forKey: LegacyMyGoMigrator.localToolsDefaultsKey(forUserID: "u-alpha")
        )

        // First WS upgrade returns 401 Unauthorized to prove real single-flight refresh;
        // second WS upgrade accepts 101 Switching Protocols.
        let server = try LoopbackWebSocketServer(
            autoHelloAck: true,
            upgradeDecision: { _, attempt in
                attempt == 1 ? 401 : nil
            }
        )
        defer { server.stop() }

        let loginBody = try makeAuthLoginData(
            userID: "u-alpha",
            email: "alpha@fairy.test",
            accessToken: "token-initial-01",
            refreshToken: "refresh-initial-01"
        )
        let refreshBody = try makeAuthLoginData(
            userID: "u-alpha",
            email: "alpha@fairy.test",
            accessToken: "token-refreshed-02",
            refreshToken: "refresh-rotated-02"
        )
        let meBody = try makeMeData(userID: "u-alpha", email: "alpha@fairy.test")

        let refreshCount = OSAllocatedUnfairLock(initialState: 0)
        let transport = IntegrationMockHTTPTransport { req in
            switch req.url.path {
            case "/v1/auth/login":
                return HTTPResponse(statusCode: 200, body: loginBody)
            case "/v1/auth/me":
                return HTTPResponse(statusCode: 200, body: meBody)
            case "/v1/auth/refresh":
                refreshCount.withLock { $0 += 1 }
                return HTTPResponse(statusCode: 200, body: refreshBody)
            default:
                return HTTPResponse(statusCode: 200, body: Data("{}".utf8))
            }
        }

        let language = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        language.setPreference(.zhCN)

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: language,
            transport: transport,
            serverURL: server.baseHTTPURLString,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        let coordinator = makeCoordinator(
            session: session,
            defaults: defaults,
            deviceNameOverride: "Zane/Mac..Studio" // Unsafe separators -> must sanitize to "Mac"
        )
        defer { coordinator.stopForTermination() }

        try await session.login(email: "alpha@fairy.test", password: "password123")

        let connected = await waitUntil(timeout: 5.0) {
            coordinator.isConnected && server.receivedFrames.contains(where: { $0.envelope.type == .hello })
        }
        XCTAssertTrue(connected, "Coordinator must connect to loopback WS after login + 401 refresh")
        XCTAssertEqual(refreshCount.withLock { $0 }, 1, "Single-flight refresh should fire exactly once on 401")

        let upgrades = server.upgrades
        XCTAssertGreaterThanOrEqual(upgrades.count, 2)

        // Verify both upgrade handshakes follow zero-query-token, zero-Origin, header-only auth rules.
        let firstUpgrade = upgrades[0]
        XCTAssertEqual(firstUpgrade.pathWithoutQuery, "/v1/client-tools/ws")
        XCTAssertFalse(firstUpgrade.hasQuery, "WS URL must never contain query parameters or tokens")
        XCTAssertNil(firstUpgrade.headers["origin"], "Desktop WS upgrade must never send Origin header")
        XCTAssertEqual(firstUpgrade.headers["authorization"], "Bearer token-initial-01")
        XCTAssertEqual(firstUpgrade.headers["x-fairy-client-instance-id"], migratedID)
        XCTAssertEqual(firstUpgrade.headers["accept-language"], "zh-CN")

        let secondUpgrade = upgrades[1]
        XCTAssertEqual(secondUpgrade.pathWithoutQuery, "/v1/client-tools/ws")
        XCTAssertFalse(secondUpgrade.hasQuery)
        XCTAssertNil(secondUpgrade.headers["origin"])
        XCTAssertEqual(secondUpgrade.headers["authorization"], "Bearer token-refreshed-02")
        XCTAssertEqual(secondUpgrade.headers["x-fairy-client-instance-id"], migratedID)

        // Validate `hello` frame fields and zero-privacy + V2.20 anti-escalation guarantees.
        let helloFrame = try XCTUnwrap(server.receivedFrames.first(where: { $0.envelope.type == .hello }))
        let helloPayload = try helloFrame.envelope.decodePayload(WSHelloPayload.self)
        let caps = helloPayload.capabilities

        XCTAssertEqual(caps.instanceID, migratedID)
        XCTAssertEqual(caps.platform, "macos")
        XCTAssertEqual(caps.deviceName, "Mac", "Unsafe separators in host name must sanitize to default Mac")
        XCTAssertEqual(caps.appVersion, "4.0.0-test")
        XCTAssertEqual(caps.authorizedDirCount, 1)
        XCTAssertEqual(caps.authorizedDirAliases, ["SecretProject"])
        XCTAssertTrue(caps.fileRead)
        XCTAssertTrue(caps.fileWrite)
        XCTAssertTrue(caps.openResource)
        XCTAssertFalse(
            caps.shellExec,
            "V2.20 anti-escalation: actionsUnifiedV220==false && allowShellExec==false MUST NEVER declare shell_exec"
        )
        XCTAssertFalse(
            helloFrame.rawText.contains(tempRoot.path),
            "hello wire JSON must NEVER leak absolute local filesystem paths"
        )
        XCTAssertFalse(helloFrame.rawText.contains(NSHomeDirectory()))
        XCTAssertEqual(coordinator.lastHelloAck?.instanceID, migratedID)

        await coordinator.stop()
    }

    // MARK: - 2. Real-Time Permissions / Directory Changes Push `capabilities_update`

    @MainActor
    func test02_PermissionsAndDirectoryChangesPushLiveCapabilitiesUpdate() async throws {
        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-ct-t2-\(UUID().uuidString)", isDirectory: true)
        let dirA = tempRoot.appendingPathComponent("workA/Projects", isDirectory: true)
        let dirB = tempRoot.appendingPathComponent("workB/Projects", isDirectory: true)
        try FileManager.default.createDirectory(at: dirA, withIntermediateDirectories: true)
        try FileManager.default.createDirectory(at: dirB, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let server = try LoopbackWebSocketServer(autoHelloAck: true)
        defer { server.stop() }

        let loginBody = try makeAuthLoginData(userID: "u-caps", email: "caps@fairy.test", accessToken: "tok-caps", refreshToken: "ref-caps")
        let meBody = try makeMeData(userID: "u-caps", email: "caps@fairy.test")
        let transport = IntegrationMockHTTPTransport { req in
            if req.url.path == "/v1/auth/login" { return HTTPResponse(statusCode: 200, body: loginBody) }
            if req.url.path == "/v1/auth/me" { return HTTPResponse(statusCode: 200, body: meBody) }
            return HTTPResponse(statusCode: 200, body: Data("{}".utf8))
        }

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self)),
            transport: transport,
            serverURL: server.baseHTTPURLString,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        let coordinator = makeCoordinator(session: session, defaults: defaults, deviceNameOverride: "StudioMac")
        defer { coordinator.stopForTermination() }

        // Wire via AppDelegate to verify WindowRegistry shares the exact coordinator.permissionsStore.
        let delegate = AppDelegate(
            session: session,
            shortcutCoordinator: ShortcutCoordinator(defaults: defaults),
            clientToolsCoordinator: coordinator,
            defaults: defaults,
            installSystemStatusItem: false
        )
        try await session.login(email: "caps@fairy.test", password: "password123")
        delegate.applyRootRoute(.main)
        XCTAssertTrue(delegate.windowRegistry?.permissionsStore === coordinator.permissionsStore)

        let ready = await waitUntil(timeout: 5.0) { coordinator.isConnected }
        XCTAssertTrue(ready)

        // 1) Add two directories with colliding basenames -> aliases must disambiguate with zero absolute paths.
        coordinator.permissionsStore.addAuthorizedDirectory(dirA.path)
        coordinator.permissionsStore.addAuthorizedDirectory(dirB.path)

        let sawTwoAliases = await waitUntil(timeout: 5.0) {
            server.receivedFrames.contains { frame in
                guard frame.envelope.type == .capabilitiesUpdate,
                      let caps = try? frame.envelope.decodePayload(ClientCapabilitiesDTO.self)
                else { return false }
                return caps.authorizedDirCount == 2 && caps.authorizedDirAliases == ["Projects", "Projects (2)"]
            }
        }
        XCTAssertTrue(sawTwoAliases, "Adding colliding directories must push deduplicated aliases via capabilities_update")

        // 2) Enable V2.20 unified actions -> file_write, open_resource, and shell_exec all flip to true.
        coordinator.permissionsStore.setActionsUnified(true)
        let sawUnifiedEnabled = await waitUntil(timeout: 5.0) {
            server.receivedFrames.contains { frame in
                guard frame.envelope.type == .capabilitiesUpdate,
                      let caps = try? frame.envelope.decodePayload(ClientCapabilitiesDTO.self)
                else { return false }
                return caps.shellExec && caps.fileWrite && caps.openResource
            }
        }
        XCTAssertTrue(sawUnifiedEnabled, "Enabling unified actions must push capabilities_update with shell_exec=true")

        // 3) Remove dirA -> count drops to 1, alias reverts to ["Projects"].
        coordinator.permissionsStore.removeAuthorizedDirectory(dirA.path)
        let sawRemoval = await waitUntil(timeout: 5.0) {
            server.receivedFrames.last(where: { $0.envelope.type == .capabilitiesUpdate }).flatMap { frame in
                try? frame.envelope.decodePayload(ClientCapabilitiesDTO.self)
            }.map { caps in
                caps.authorizedDirCount == 1 && caps.authorizedDirAliases == ["Projects"]
            } ?? false
        }
        XCTAssertTrue(sawRemoval, "Removing a directory must immediately push updated capabilities_update")

        // Verify ZERO absolute paths leaked in ANY frame sent to the server.
        for frame in server.receivedFrames {
            XCTAssertFalse(frame.rawText.contains(tempRoot.path), "Absolute path leaked in frame: \(frame.envelope.type.rawValue)")
            XCTAssertFalse(frame.rawText.contains("workA/Projects"))
            XCTAssertFalse(frame.rawText.contains("workB/Projects"))
        }

        delegate.windowRegistry?.tearDownForLogout()
        await coordinator.stop()
    }

    // MARK: - 3. Remote `tool_invoke` -> Real `ToolDispatcher` Respecting Live Policy & FileSecurity

    @MainActor
    func test03_RemoteToolInvokeExecutesRealToolDispatcherWithLivePolicyAndFileSecurity() async throws {
        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-ct-t3-\(UUID().uuidString)", isDirectory: true)
        let allowedDir = tempRoot.appendingPathComponent("AllowedDocs", isDirectory: true)
        let forbiddenDir = tempRoot.appendingPathComponent("OutsideSecret", isDirectory: true)
        try FileManager.default.createDirectory(at: allowedDir, withIntermediateDirectories: true)
        try FileManager.default.createDirectory(at: forbiddenDir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let allowedFile = allowedDir.appendingPathComponent("readme.txt")
        let forbiddenFile = forbiddenDir.appendingPathComponent("secret.txt")
        try "hello-from-authorized-dir".write(to: allowedFile, atomically: true, encoding: .utf8)
        try "top-secret-outside".write(to: forbiddenFile, atomically: true, encoding: .utf8)

        let server = try LoopbackWebSocketServer(autoHelloAck: true)
        defer { server.stop() }

        let loginBody = try makeAuthLoginData(userID: "u-exec", email: "exec@fairy.test", accessToken: "tok-exec", refreshToken: "ref-exec")
        let meBody = try makeMeData(userID: "u-exec", email: "exec@fairy.test")
        let transport = IntegrationMockHTTPTransport { req in
            if req.url.path == "/v1/auth/login" { return HTTPResponse(statusCode: 200, body: loginBody) }
            if req.url.path == "/v1/auth/me" { return HTTPResponse(statusCode: 200, body: meBody) }
            return HTTPResponse(statusCode: 200, body: Data("{}".utf8))
        }

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self)),
            transport: transport,
            serverURL: server.baseHTTPURLString,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        let clipboard = IntegrationClipboardProvider(initial: "live-clipboard-payload")
        let coordinator = makeCoordinator(session: session, defaults: defaults, clipboard: clipboard)
        defer { coordinator.stopForTermination() }

        try await session.login(email: "exec@fairy.test", password: "password123")
        let isConnected = await waitUntil(timeout: 5.0) { coordinator.isConnected }
        XCTAssertTrue(isConnected)

        coordinator.permissionsStore.addAuthorizedDirectory(allowedDir.path)

        func invokeAndAwaitResult(_ payload: WSToolInvokePayload) async throws -> WSToolResultPayload {
            XCTAssertTrue(server.sendEnvelope(type: .toolInvoke, callID: payload.callID, payload: payload))
            let arrived = await waitUntil(timeout: 5.0) {
                server.receivedFrames.contains { $0.envelope.type == .toolResult && $0.envelope.callID == payload.callID }
            }
            XCTAssertTrue(arrived, "Expected tool_result for callID \(payload.callID)")
            let frame = try XCTUnwrap(
                server.receivedFrames.first { $0.envelope.type == .toolResult && $0.envelope.callID == payload.callID }
            )
            return try frame.envelope.decodePayload(WSToolResultPayload.self)
        }

        // (a) Authorized file_read via alias path -> succeeds with file contents.
        let readOK = try await invokeAndAwaitResult(WSToolInvokePayload(
            callID: "call-read-ok",
            botID: "bot-1",
            toolName: "file_read",
            arguments: .object(["path": .string("AllowedDocs/readme.txt")])
        ))
        XCTAssertTrue(readOK.ok)
        XCTAssertTrue(readOK.content?.contains("hello-from-authorized-dir") == true)

        // (b) Outside authorized directory (absolute path + traversal) -> rejected by FileSecurity.
        let readOutside = try await invokeAndAwaitResult(WSToolInvokePayload(
            callID: "call-read-outside",
            botID: "bot-1",
            toolName: "file_read",
            arguments: .object(["path": .string(forbiddenFile.path)])
        ))
        XCTAssertFalse(readOutside.ok)
        XCTAssertNotNil(readOutside.errorCode)
        XCTAssertFalse(readOutside.content?.contains("top-secret-outside") == true)

        let readTraversal = try await invokeAndAwaitResult(WSToolInvokePayload(
            callID: "call-read-traversal",
            botID: "bot-1",
            toolName: "file_read",
            arguments: .object(["path": .string("AllowedDocs/../OutsideSecret/secret.txt")])
        ))
        XCTAssertFalse(readTraversal.ok)
        XCTAssertNotNil(readTraversal.errorCode)

        // (c) Unauthorized tool (`clipboard_read` disabled) -> denied by policy.
        let clipDenied = try await invokeAndAwaitResult(WSToolInvokePayload(
            callID: "call-clip-denied",
            botID: "bot-1",
            toolName: "clipboard_read",
            arguments: .object([:])
        ))
        XCTAssertFalse(clipDenied.ok)
        XCTAssertEqual(clipDenied.errorCode, "disabled")

        // (d) Enable clipboard live via LocalPermissionsStore -> ToolDispatcher immediately allows it.
        coordinator.permissionsStore.setAllowClipboard(true)
        let clipAllowed = try await invokeAndAwaitResult(WSToolInvokePayload(
            callID: "call-clip-allowed",
            botID: "bot-1",
            toolName: "clipboard_read",
            arguments: .object([:])
        ))
        XCTAssertTrue(clipAllowed.ok)
        XCTAssertTrue(clipAllowed.content?.contains("live-clipboard-payload") == true)

        // (e) Unauthorized `shell_exec` while disabled -> denied by policy.
        let shellDenied = try await invokeAndAwaitResult(WSToolInvokePayload(
            callID: "call-shell-denied",
            botID: "bot-1",
            toolName: "shell_exec",
            arguments: .object(["command": .string("echo hi")])
        ))
        XCTAssertFalse(shellDenied.ok)
        XCTAssertEqual(shellDenied.errorCode, "permission_denied")

        await coordinator.stop()
    }

    // MARK: - 4. Logout / Account Switch / Termination Kills Active Shell Process Groups & Isolates Users

    @MainActor
    func test04_LogoutAccountSwitchAndTerminationKillBackgroundShellsWithZeroOrphansAndUserIsolation() async throws {
        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-ct-t4-\(UUID().uuidString)", isDirectory: true)
        let user1Dir = tempRoot.appendingPathComponent("UserOneWorkspace", isDirectory: true)
        try FileManager.default.createDirectory(at: user1Dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let server = try LoopbackWebSocketServer(autoHelloAck: true)
        defer { server.stop() }

        let user1Login = try makeAuthLoginData(userID: "u-one", email: "one@fairy.test", accessToken: "tok-user-1", refreshToken: "ref-1")
        let user1Me = try makeMeData(userID: "u-one", email: "one@fairy.test")
        let user2Login = try makeAuthLoginData(userID: "u-two", email: "two@fairy.test", accessToken: "tok-user-2", refreshToken: "ref-2")
        let user2Me = try makeMeData(userID: "u-two", email: "two@fairy.test")

        let currentMockUser = OSAllocatedUnfairLock(initialState: 1)
        let transport = IntegrationMockHTTPTransport { req in
            let which = currentMockUser.withLock { $0 }
            switch req.url.path {
            case "/v1/auth/login":
                return HTTPResponse(statusCode: 200, body: which == 1 ? user1Login : user2Login)
            case "/v1/auth/me":
                return HTTPResponse(statusCode: 200, body: which == 1 ? user1Me : user2Me)
            case "/v1/auth/logout":
                return HTTPResponse(statusCode: 200, body: Data("{\"ok\":true}".utf8))
            default:
                return HTTPResponse(statusCode: 200, body: Data("{}".utf8))
            }
        }

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self)),
            transport: transport,
            serverURL: server.baseHTTPURLString,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        let coordinator = makeCoordinator(session: session, defaults: defaults, deviceNameOverride: "CleanMac")
        defer { coordinator.stopForTermination() }

        // --- Part A: User 1 logs in, launches background shell, then logs out ---
        try await session.login(email: "one@fairy.test", password: "password123")
        let user1Connected = await waitUntil(timeout: 5.0) { coordinator.isConnected }
        XCTAssertTrue(user1Connected)

        coordinator.permissionsStore.addAuthorizedDirectory(user1Dir.path)
        coordinator.permissionsStore.setActionsUnified(true)
        coordinator.permissionsStore.setPermissionMode(.allowAll)
        coordinator.permissionsStore.setConfirmHighRiskShell(false)

        func invokeShellAndGetPID(callPrefix: String) async throws -> pid_t {
            let pidFile = user1Dir.appendingPathComponent("\(callPrefix).pid")
            let execCallID = "\(callPrefix)-exec"
            let execPayload = WSToolInvokePayload(
                callID: execCallID,
                approvalID: "appr-\(callPrefix)",
                approvalToken: "tok-appr-\(callPrefix)",
                botID: "bot-shell",
                toolName: "shell_exec",
                arguments: .object([
                    "command": .string("echo $$ > \(pidFile.lastPathComponent); exec sleep 60"),
                    "cwd": .string("UserOneWorkspace"),
                    "background": .bool(true),
                ])
            )
            XCTAssertTrue(server.sendEnvelope(type: .toolInvoke, callID: execCallID, payload: execPayload))
            let execArrived = await waitUntil(timeout: 5.0) {
                server.receivedFrames.contains { $0.envelope.type == .toolResult && $0.envelope.callID == execCallID }
            }
            XCTAssertTrue(execArrived)
            let execFrame = try XCTUnwrap(
                server.receivedFrames.first { $0.envelope.type == .toolResult && $0.envelope.callID == execCallID }
            )
            let execRes = try execFrame.envelope.decodePayload(WSToolResultPayload.self)
            XCTAssertTrue(execRes.ok, "Background shell_exec must succeed: \(execRes.errorMessage ?? "")")

            let pidWritten = await waitUntil(timeout: 5.0) {
                (try? String(contentsOf: pidFile, encoding: .utf8))?
                    .trimmingCharacters(in: .whitespacesAndNewlines)
                    .isEmpty == false
            }
            XCTAssertTrue(pidWritten, "Background shell must write its PID")
            let pidText = try String(contentsOf: pidFile, encoding: .utf8).trimmingCharacters(in: .whitespacesAndNewlines)
            let pid = try XCTUnwrap(pid_t(pidText))
            XCTAssertEqual(Darwin.kill(pid, 0), 0, "Background shell PID \(pid) must be running prior to teardown")
            return pid
        }

        let pid1 = try await invokeShellAndGetPID(callPrefix: "logout-bg")
        defer { _ = Darwin.kill(-pid1, SIGKILL); _ = Darwin.kill(pid1, SIGKILL) }

        // Logout User 1 -> must immediately disconnect WS AND kill background shell process group.
        await session.logout(allDevices: false)

        XCTAssertFalse(coordinator.isRunning)
        XCTAssertFalse(coordinator.isConnected)
        XCTAssertEqual(Darwin.kill(pid1, 0), -1, "Background shell PID \(pid1) must be dead after logout (0 orphans)")
        XCTAssertEqual(errno, ESRCH)

        let wsDisconnectedAfterLogout = await waitUntil(timeout: 5.0) {
            server.activeConnectionCount == 0
        }
        XCTAssertTrue(wsDisconnectedAfterLogout, "Loopback WS must disconnect immediately upon logout")

        // --- Part B: Switch to User 2 -> isolated LocalPermissionsStore, zero User 1 leakage ---
        currentMockUser.withLock { $0 = 2 }
        try await session.login(email: "two@fairy.test", password: "password123")

        let user2HelloArrived = await waitUntil(timeout: 5.0) {
            coordinator.isConnected
                && server.upgrades.contains(where: { $0.headers["authorization"] == "Bearer tok-user-2" })
                && server.receivedFrames.filter({ $0.envelope.type == .hello }).count >= 2
        }
        XCTAssertTrue(user2HelloArrived, "User 2 must connect cleanly with its own auth token")

        XCTAssertEqual(coordinator.permissionsStore.currentUserID, "u-two")
        XCTAssertTrue(
            coordinator.permissionsStore.config.authorizedDirs.isEmpty,
            "User 2 must NOT inherit User 1's authorized directories"
        )
        XCTAssertFalse(
            coordinator.permissionsStore.config.allowShellExec,
            "User 2 must NOT inherit User 1's shell execution permission"
        )

        let user2Hello = try XCTUnwrap(server.receivedFrames.last(where: { $0.envelope.type == .hello }))
        let user2Caps = try user2Hello.envelope.decodePayload(WSHelloPayload.self).capabilities
        XCTAssertEqual(user2Caps.authorizedDirCount, 0)
        XCTAssertTrue(user2Caps.authorizedDirAliases.isEmpty)
        XCTAssertFalse(user2Caps.shellExec)

        // --- Part C: AppDelegate.applicationWillTerminate -> synchronous stopForTermination kills background shell ---
        coordinator.permissionsStore.addAuthorizedDirectory(user1Dir.path)
        coordinator.permissionsStore.setActionsUnified(true)
        coordinator.permissionsStore.setPermissionMode(.allowAll)
        coordinator.permissionsStore.setConfirmHighRiskShell(false)

        let pid2 = try await invokeShellAndGetPID(callPrefix: "terminate-bg")
        defer { _ = Darwin.kill(-pid2, SIGKILL); _ = Darwin.kill(pid2, SIGKILL) }

        let delegate = AppDelegate(
            session: session,
            shortcutCoordinator: ShortcutCoordinator(defaults: defaults),
            clientToolsCoordinator: coordinator,
            defaults: defaults,
            installSystemStatusItem: false
        )
        delegate.applicationWillTerminate(Notification(name: NSApplication.willTerminateNotification))

        // Immediately upon return of synchronous applicationWillTerminate, PID 2 must already be terminated.
        XCTAssertFalse(coordinator.isRunning)
        XCTAssertEqual(Darwin.kill(pid2, 0), -1, "Background shell PID \(pid2) must be dead synchronously after stopForTermination")
        XCTAssertEqual(errno, ESRCH)

        await coordinator.waitForPendingLifecycleTransitions()
        let wsClosedAfterTerminate = await waitUntil(timeout: 5.0) {
            server.activeConnectionCount == 0
        }
        XCTAssertTrue(wsClosedAfterTerminate, "Loopback WS must close after stopForTermination")
    }

    // MARK: - 5. `client_instance_id` Persistence & Invalid-Value Fallback

    @MainActor
    func test05_ClientInstanceIDPersistenceAndInvalidValueFallback() {
        // (a) Valid migrated ID in LegacyMyGoMigrator key is preserved verbatim and mirrored to `client_instance_id`.
        do {
            let (defaults, suite) = makeIsolatedDefaults()
            defer { defaults.removePersistentDomain(forName: suite) }

            defaults.set("legacy_mac.inst:01-ok", forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey)
            let resolved = ClientToolsCoordinator.resolveOrCreateClientInstanceID(defaults: defaults)
            XCTAssertEqual(resolved, "legacy_mac.inst:01-ok")
            XCTAssertEqual(defaults.string(forKey: ClientToolsCoordinator.clientInstanceIDDefaultsKey), "legacy_mac.inst:01-ok")
            XCTAssertEqual(defaults.string(forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey), "legacy_mac.inst:01-ok")
        }

        // (b) Valid ID in `client_instance_id` is preserved verbatim across repeated calls.
        do {
            let (defaults, suite) = makeIsolatedDefaults()
            defer { defaults.removePersistentDomain(forName: suite) }

            defaults.set("macos-stable-1234", forKey: ClientToolsCoordinator.clientInstanceIDDefaultsKey)
            let first = ClientToolsCoordinator.resolveOrCreateClientInstanceID(defaults: defaults)
            let second = ClientToolsCoordinator.resolveOrCreateClientInstanceID(defaults: defaults)
            XCTAssertEqual(first, "macos-stable-1234")
            XCTAssertEqual(second, "macos-stable-1234")
            XCTAssertEqual(defaults.string(forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey), "macos-stable-1234")
        }

        // (c) Missing / empty value generates a valid stable `macos-<uuid>` and persists it.
        do {
            let (defaults, suite) = makeIsolatedDefaults()
            defer { defaults.removePersistentDomain(forName: suite) }

            defaults.set("   ", forKey: ClientToolsCoordinator.clientInstanceIDDefaultsKey)
            let generated = ClientToolsCoordinator.resolveOrCreateClientInstanceID(defaults: defaults)
            XCTAssertTrue(generated.hasPrefix("macos-"))
            XCTAssertTrue(CapabilitiesBuilder.validateInstanceID(generated))
            XCTAssertEqual(defaults.string(forKey: ClientToolsCoordinator.clientInstanceIDDefaultsKey), generated)
            XCTAssertEqual(defaults.string(forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey), generated)
            // Subsequent call reuses the exact persisted ID.
            XCTAssertEqual(ClientToolsCoordinator.resolveOrCreateClientInstanceID(defaults: defaults), generated)
        }

        // (d) Illegal characters or >128 bytes are rejected and replaced with a valid persisted ID.
        for badValue in ["bad id with spaces", "../traversal/path", "inst?token=secret", String(repeating: "a", count: 129)] {
            let (defaults, suite) = makeIsolatedDefaults()
            defer { defaults.removePersistentDomain(forName: suite) }

            defaults.set(badValue, forKey: ClientToolsCoordinator.clientInstanceIDDefaultsKey)
            defaults.set(badValue, forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey)

            let regenerated = ClientToolsCoordinator.resolveOrCreateClientInstanceID(defaults: defaults)
            XCTAssertNotEqual(regenerated, badValue)
            XCTAssertTrue(regenerated.hasPrefix("macos-"))
            XCTAssertTrue(CapabilitiesBuilder.validateInstanceID(regenerated))
            XCTAssertEqual(defaults.string(forKey: ClientToolsCoordinator.clientInstanceIDDefaultsKey), regenerated)
            XCTAssertEqual(defaults.string(forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey), regenerated)
        }
    }

    // MARK: - 6a. Optimization Regression: Cold-Start HotKey Failure Preserves UserDefaults Shortcut

    @MainActor
    func test06a_ColdStartHotKeyFailurePreservesSavedShortcutAndNeverPersistsCleared() {
        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        // Save custom shortcuts into UserDefaults before cold start.
        let initialShortcuts = ShortcutCoordinator(defaults: defaults)
        let savedQuickChat = ShortcutCombo(
            keyCode: 40, // K
            modifiers: [.command, .shift]
        )
        let savedToggleMain = ShortcutCombo(
            keyCode: 46, // M
            modifiers: [.command, .shift]
        )
        initialShortcuts.setShortcut(savedQuickChat, for: .quickChat)
        initialShortcuts.setShortcut(savedToggleMain, for: .toggleMainWindow)

        // Simulate cold start where another app temporarily occupies the QuickChat shortcut.
        let coldStartShortcuts = ShortcutCoordinator(defaults: defaults)
        let backend = IntegrationHotKeyBackend()
        backend.failSlots = [.quickChat]
        let hotKeyManager = GlobalHotKeyManager(backend: backend)

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self)),
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        let delegate = AppDelegate(
            session: session,
            shortcutCoordinator: coldStartShortcuts,
            hotKeyManager: hotKeyManager,
            defaults: defaults,
            installSystemStatusItem: false
        )
        delegate.wireGlobalHotKeys()

        // Cold-start failure must surface in-memory error key WITHOUT clearing saved shortcut or setting cleared=true.
        XCTAssertEqual(coldStartShortcuts.slotErrorKeys[.quickChat], "settings.shortcuts.error.conflict")
        XCTAssertEqual(coldStartShortcuts.quickChatShortcut, savedQuickChat)
        XCTAssertFalse(
            defaults.bool(forKey: "com.eloxt.fairy.shortcut.quickChat.cleared"),
            "Cold-start hotkey registration failure must NEVER persist cleared=true to UserDefaults"
        )
        // Reloading a brand-new ShortcutCoordinator from defaults still restores the user's saved shortcut.
        let reloaded = ShortcutCoordinator(defaults: defaults)
        XCTAssertEqual(reloaded.quickChatShortcut, savedQuickChat)
        XCTAssertEqual(reloaded.toggleMainWindowShortcut, savedToggleMain)

        // Active user edit via Settings STILL rolls back to previous registered binding while preserving error.
        backend.failSlots = []
        backend.failKeyCodeBySlot = [.toggleMainWindow: 35] // Only reject the newly chosen conflicting key (P)
        let conflictingEdit = ShortcutCombo(
            keyCode: 35, // P
            modifiers: [.command, .option]
        )
        coldStartShortcuts.setShortcut(conflictingEdit, for: .toggleMainWindow)
        XCTAssertEqual(coldStartShortcuts.slotErrorKeys[.toggleMainWindow], "settings.shortcuts.error.conflict")
        XCTAssertEqual(
            coldStartShortcuts.toggleMainWindowShortcut,
            savedToggleMain,
            "Active user edit failure must still roll back to the previous active binding"
        )
    }

    // MARK: - 6b. Optimization Regression: QuickChatSessionController.sendCurrentDraft Cancellation Resets isSending

    @MainActor
    func test06b_QuickChatSendCurrentDraftCancellationAlwaysResetsIsSending() async throws {
        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let now = Date()
        let bot = BotDTO(
            id: "bot-qc-cancel",
            userID: "u-qc",
            name: "QuickBot",
            avatarIcon: "clover",
            avatarColor: "graphite",
            createdAt: now,
            updatedAt: now
        )
        let userMsg = MessageDTO(
            id: "msg-u-1",
            botID: bot.id,
            userID: "u-qc",
            seq: 1,
            clientMsgID: "cid-1",
            role: .user,
            content: "retry ok",
            status: .completed,
            createdAt: now,
            updatedAt: now
        )
        let sendRespData = try FairyJSON.encoder.encode(
            APIResponse(
                data: SendMessageResponse(
                    userMessage: userMsg,
                    assistantMessage: nil,
                    runID: ""
                ),
                error: nil
            )
        )
        let botsData = try FairyJSON.encoder.encode(
            APIResponse(data: ListBotsResponse(bots: [bot]), error: nil)
        )
        let sectionsData = try FairyJSON.encoder.encode(
            APIResponse(data: ListBotSectionsResponse(sections: []), error: nil)
        )
        let loginData = try makeAuthLoginData(userID: "u-qc", email: "qc@fairy.test", accessToken: "tok-qc", refreshToken: "ref-qc")
        let meData = try makeMeData(userID: "u-qc", email: "qc@fairy.test")

        let requestStarted = OSAllocatedUnfairLock(initialState: false)
        let shouldBlock = OSAllocatedUnfairLock(initialState: true)

        let transport = IntegrationMockHTTPTransport { req in
            if req.url.path == "/v1/auth/login" {
                return HTTPResponse(statusCode: 200, body: loginData)
            }
            if req.url.path == "/v1/auth/me" {
                return HTTPResponse(statusCode: 200, body: meData)
            }
            if req.url.path == "/v1/bots", req.method == "GET" {
                return HTTPResponse(statusCode: 200, body: botsData)
            }
            if req.url.path == "/v1/bot-sections", req.method == "GET" {
                return HTTPResponse(statusCode: 200, body: sectionsData)
            }
            if req.url.path == "/v1/bots/\(bot.id)/messages", req.method == "POST" {
                requestStarted.withLock { $0 = true }
                if shouldBlock.withLock({ $0 }) {
                    // Wait until task cancellation triggers CancellationError.
                    try await Task.sleep(nanoseconds: 10_000_000_000)
                }
                return HTTPResponse(statusCode: 200, body: sendRespData)
            }
            return HTTPResponse(statusCode: 200, body: Data("{\"data\":{}}".utf8))
        }

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self)),
            transport: transport,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        try await session.login(email: "qc@fairy.test", password: "password123")

        let workspace = WorkspaceStore(session: session, defaults: defaults)
        await workspace.refreshWorkspace()

        let permissions = LocalPermissionsStore(
            userID: "u-qc",
            defaults: defaults,
            probe: IntegrationPermissionProbe()
        )
        let controller = QuickChatSessionController(
            session: session,
            workspaceStore: workspace,
            permissionsStore: permissions,
            defaults: defaults
        )
        controller.selectBot(id: bot.id)
        controller.draftText = "Cancel me mid-flight"

        let sendTask = Task { @MainActor in
            await controller.sendCurrentDraft()
        }

        let started = await waitUntil(timeout: 3.0) {
            controller.isSending && requestStarted.withLock { $0 }
        }
        XCTAssertTrue(started, "sendCurrentDraft must enter isSending=true and start HTTP request")

        sendTask.cancel()
        await sendTask.value

        XCTAssertFalse(
            controller.isSending,
            "Defensive defer in sendCurrentDraft() must reset isSending=false when task is cancelled"
        )

        // Verify QuickChat is NOT wedged and can immediately send a subsequent draft.
        shouldBlock.withLock { $0 = false }
        controller.draftText = "retry ok"
        await controller.sendCurrentDraft()
        XCTAssertFalse(controller.isSending)
        XCTAssertTrue(controller.sessionMessages.contains(where: { $0.message.id == "msg-u-1" }))
    }

    // MARK: - 7. P0-1: ShellToolManager liveSessionsLock Cleanup & Clean-Exit Group Termination

    func test07_P0_1_ShellToolManagerCleansLiveSessionsAndMarksGroupTerminatedOnCleanExit() async throws {
        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-ct-p01-\(UUID().uuidString)", isDirectory: true)
        let workDir = tempRoot.appendingPathComponent("ShellWork", isDirectory: true)
        try FileManager.default.createDirectory(at: workDir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let manager = ShellToolManager(
            config: ShellToolManagerConfig(
                progressInterval: 0.05,
                silentHeartbeatInterval: 0.2,
                completedSessionTTL: 60.0
            )
        )
        let policy = LocalToolsRuntimePolicy(
            permissionMode: .allowAll,
            confirmHighRiskShell: false,
            authorizedDirs: [workDir.path],
            allowFileRead: true,
            allowFileWrite: true,
            allowOpenResource: true,
            allowShellExec: true,
            actionsUnifiedV220: true
        )

        // Part A: Multiple foreground executions must remove entries from liveSessionsLock and mark group terminated.
        for idx in 1...3 {
            let fgRes = await manager.executeShellExec(
                policy: policy,
                request: WSToolInvokePayload(
                    callID: "fg-clean-\(idx)",
                    approvalID: "appr-fg-\(idx)",
                    approvalToken: "tok-fg-\(idx)",
                    botID: "bot-p01",
                    toolName: "shell_exec",
                    arguments: .object([
                        "command": .string("echo fg-ok-\(idx)"),
                        "cwd": .string("ShellWork"),
                        "background": .bool(false),
                    ])
                ),
                onProgress: { _ in }
            )
            XCTAssertTrue(fgRes.ok, "Foreground shell_exec \(idx) must succeed: \(fgRes.errorMessage ?? "")")
            XCTAssertEqual(
                manager.trackedLiveSessionCountForTesting,
                0,
                "Foreground shell_exec must remove session from liveSessionsLock on exit"
            )
            let fgTerminated = await manager.lastCompletedForegroundGroupTerminatedForTesting()
            XCTAssertEqual(
                fgTerminated,
                true,
                "Completed foreground shell must mark SpawnedProcessGroup terminated"
            )
        }

        // Part B: Background clean exit removes session from liveSessionsLock and marks group terminated,
        // while keeping buffered output readable via shell_output within completedSessionTTL.
        let bgStart = await manager.executeShellExec(
            policy: policy,
            request: WSToolInvokePayload(
                callID: "bg-clean-1",
                approvalID: "appr-bg-1",
                approvalToken: "tok-bg-1",
                botID: "bot-p01",
                toolName: "shell_exec",
                arguments: .object([
                    "command": .string("echo bg-clean-output"),
                    "cwd": .string("ShellWork"),
                    "background": .bool(true),
                ])
            ),
            onProgress: { _ in }
        )
        XCTAssertTrue(bgStart.ok)
        let sessionID = try XCTUnwrap(bgStart.sessionID)

        let deadline = Date().addingTimeInterval(5.0)
        var bgExitedAndReaped = false
        while Date() < deadline {
            let active = await manager.activeSessionCount()
            if active == 0 && manager.trackedLiveSessionCountForTesting == 0 {
                bgExitedAndReaped = true
                break
            }
            try? await Task.sleep(nanoseconds: 15_000_000)
        }
        XCTAssertTrue(bgExitedAndReaped, "Cleanly exited background shell must leave liveSessionsLock promptly")

        let bgGroupTerminated = await manager.isSessionGroupTerminatedForTesting(sessionID: sessionID)
        XCTAssertEqual(
            bgGroupTerminated,
            true,
            "Cleanly exited background shell must mark SpawnedProcessGroup terminated to prevent PGID reuse kills"
        )

        let outRes = await manager.executeShellOutput(
            policy: policy,
            request: WSToolInvokePayload(
                callID: "bg-out-1",
                botID: "bot-p01",
                toolName: "shell_output",
                arguments: .object([
                    "session_id": .string(sessionID),
                    "cursor": .int(0),
                ])
            )
        )
        XCTAssertTrue(outRes.ok, "shell_output must still read completed background session within TTL")
        XCTAssertTrue(outRes.content?.contains("bg-clean-output") == true)
    }

    // MARK: - 8. P1-1: ClientToolsCoordinator.init Never Pre-Writes client_instance_id Before Legacy Migration

    @MainActor
    func test08_P1_1_CoordinatorInitDoesNotBlockLegacyMyGoClientInstanceIDMigration() {
        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self)),
            isDebugBuild: true,
            enableNetworkMonitor: false
        )

        // Instantiate ClientToolsCoordinator BEFORE LegacyMyGoMigrator runs (same order as AppDelegate.init).
        let coordinator = ClientToolsCoordinator(
            session: session,
            defaults: defaults,
            permissionProbe: IntegrationPermissionProbe(),
            wsFactory: NoOpTestClientToolsWebSocketFactory(),
            installSystemWakeHooks: false,
            autoManageSessionLifecycle: false
        )

        XCTAssertEqual(coordinator.clientInstanceID, "")
        XCTAssertNil(
            defaults.string(forKey: ClientToolsCoordinator.clientInstanceIDDefaultsKey),
            "ClientToolsCoordinator.init must NOT pre-write client_instance_id before LegacyMyGoMigrator"
        )
        XCTAssertNil(
            defaults.string(forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey),
            "ClientToolsCoordinator.init must NOT pre-write LegacyMyGoMigrator key before migration"
        )

        // Simulate LegacyMyGoMigrator writing migrated ID only when target key is still absent/empty.
        if (defaults.string(forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey) ?? "").isEmpty {
            defaults.set("legacy-mygo-id-001", forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey)
        }

        // AppDelegate.applicationDidFinishLaunching calls reloadClientInstanceID() right after migration.
        let adopted = coordinator.reloadClientInstanceID()
        XCTAssertEqual(adopted, "legacy-mygo-id-001")
        XCTAssertEqual(coordinator.clientInstanceID, "legacy-mygo-id-001")
        XCTAssertEqual(defaults.string(forKey: ClientToolsCoordinator.clientInstanceIDDefaultsKey), "legacy-mygo-id-001")
        XCTAssertEqual(defaults.string(forKey: LegacyMyGoMigrator.clientInstanceIDDefaultsKey), "legacy-mygo-id-001")
    }

    // MARK: - 9. P1-2: stopForTermination Kills Background Shell Held by Retiring ToolDispatcher

    @MainActor
    func test09_P1_2_StopForTerminationKillsBackgroundShellInRetiringDispatcherSynchronously() async throws {
        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-ct-p12-\(UUID().uuidString)", isDirectory: true)
        let workDir = tempRoot.appendingPathComponent("RetireWork", isDirectory: true)
        try FileManager.default.createDirectory(at: workDir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let server = try LoopbackWebSocketServer(autoHelloAck: true)
        defer { server.stop() }

        let loginBody = try makeAuthLoginData(userID: "u-retire", email: "retire@fairy.test", accessToken: "tok-retire", refreshToken: "ref-retire")
        let meBody = try makeMeData(userID: "u-retire", email: "retire@fairy.test")
        let transport = IntegrationMockHTTPTransport { req in
            if req.url.path == "/v1/auth/login" { return HTTPResponse(statusCode: 200, body: loginBody) }
            if req.url.path == "/v1/auth/me" { return HTTPResponse(statusCode: 200, body: meBody) }
            return HTTPResponse(statusCode: 200, body: Data("{}".utf8))
        }

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self)),
            transport: transport,
            serverURL: server.baseHTTPURLString,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        let coordinator = makeCoordinator(session: session, defaults: defaults, deviceNameOverride: "RetireMac")
        defer { coordinator.stopForTermination() }

        try await session.login(email: "retire@fairy.test", password: "password123")
        let connected = await waitUntil(timeout: 5.0) { coordinator.isConnected }
        XCTAssertTrue(connected)

        coordinator.permissionsStore.addAuthorizedDirectory(workDir.path)
        coordinator.permissionsStore.setActionsUnified(true)
        coordinator.permissionsStore.setPermissionMode(.allowAll)
        coordinator.permissionsStore.setConfirmHighRiskShell(false)

        let pidFile = workDir.appendingPathComponent("retiring.pid")
        let execPayload = WSToolInvokePayload(
            callID: "retire-bg-exec",
            approvalID: "appr-retire-1",
            approvalToken: "tok-retire-1",
            botID: "bot-retire",
            toolName: "shell_exec",
            arguments: .object([
                "command": .string("echo $$ > \(pidFile.lastPathComponent); exec sleep 60"),
                "cwd": .string("RetireWork"),
                "background": .bool(true),
            ])
        )
        XCTAssertTrue(server.sendEnvelope(type: .toolInvoke, callID: "retire-bg-exec", payload: execPayload))

        let pidReady = await waitUntil(timeout: 5.0) {
            (try? String(contentsOf: pidFile, encoding: .utf8))?
                .trimmingCharacters(in: .whitespacesAndNewlines)
                .isEmpty == false
        }
        XCTAssertTrue(pidReady)
        let pid = try XCTUnwrap(pid_t(try String(contentsOf: pidFile, encoding: .utf8).trimmingCharacters(in: .whitespacesAndNewlines)))
        defer { _ = Darwin.kill(-pid, SIGKILL); _ = Darwin.kill(pid, SIGKILL) }
        XCTAssertEqual(Darwin.kill(pid, 0), 0, "Background shell must be alive before retiring stop")

        // Start async stop() so activeToolDispatcher synchronously becomes nil and moves into retiringDispatchers.
        let asyncStopTask = Task { @MainActor in
            await coordinator.stop()
        }
        await Task.yield()
        XCTAssertNil(coordinator.activeToolDispatcher, "Dispatcher should have entered retiringDispatchers")

        // Immediately invoke synchronous stopForTermination() before async stop finishes.
        coordinator.stopForTermination()

        XCTAssertEqual(
            Darwin.kill(pid, 0),
            -1,
            "stopForTermination() must synchronously terminate retiring dispatcher shells (0 orphans)"
        )
        XCTAssertEqual(errno, ESRCH)

        await asyncStopTask.value
        await coordinator.waitForPendingLifecycleTransitions()
    }

    // MARK: - 10. P1-3: Runtime Permission Revocation Kills Running Background Shells While Keeping WS Connected

    @MainActor
    func test10_P1_3_RuntimePermissionRevocationKillsBackgroundShellsWithoutDisconnectingWS() async throws {
        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-ct-p13-\(UUID().uuidString)", isDirectory: true)
        let dirA = tempRoot.appendingPathComponent("RevokeDirA", isDirectory: true)
        let dirB = tempRoot.appendingPathComponent("RevokeDirB", isDirectory: true)
        try FileManager.default.createDirectory(at: dirA, withIntermediateDirectories: true)
        try FileManager.default.createDirectory(at: dirB, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let server = try LoopbackWebSocketServer(autoHelloAck: true)
        defer { server.stop() }

        let loginBody = try makeAuthLoginData(userID: "u-revoke", email: "revoke@fairy.test", accessToken: "tok-revoke", refreshToken: "ref-revoke")
        let meBody = try makeMeData(userID: "u-revoke", email: "revoke@fairy.test")
        let transport = IntegrationMockHTTPTransport { req in
            if req.url.path == "/v1/auth/login" { return HTTPResponse(statusCode: 200, body: loginBody) }
            if req.url.path == "/v1/auth/me" { return HTTPResponse(statusCode: 200, body: meBody) }
            return HTTPResponse(statusCode: 200, body: Data("{}".utf8))
        }

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self)),
            transport: transport,
            serverURL: server.baseHTTPURLString,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        let coordinator = makeCoordinator(session: session, defaults: defaults, deviceNameOverride: "RevokeMac")
        defer { coordinator.stopForTermination() }

        try await session.login(email: "revoke@fairy.test", password: "password123")
        let connected = await waitUntil(timeout: 5.0) { coordinator.isConnected }
        XCTAssertTrue(connected)

        coordinator.permissionsStore.addAuthorizedDirectory(dirA.path)
        coordinator.permissionsStore.addAuthorizedDirectory(dirB.path)
        coordinator.permissionsStore.setActionsUnified(true)
        coordinator.permissionsStore.setPermissionMode(.allowAll)
        coordinator.permissionsStore.setConfirmHighRiskShell(false)

        func spawnBackgroundSleep(callID: String, pidFileName: String) async throws -> pid_t {
            let pidFile = dirA.appendingPathComponent(pidFileName)
            let payload = WSToolInvokePayload(
                callID: callID,
                approvalID: "appr-\(callID)",
                approvalToken: "tok-\(callID)",
                botID: "bot-revoke",
                toolName: "shell_exec",
                arguments: .object([
                    "command": .string("echo $$ > \(pidFileName); exec sleep 60"),
                    "cwd": .string("RevokeDirA"),
                    "background": .bool(true),
                ])
            )
            XCTAssertTrue(server.sendEnvelope(type: .toolInvoke, callID: callID, payload: payload))
            let ready = await waitUntil(timeout: 5.0) {
                (try? String(contentsOf: pidFile, encoding: .utf8))?
                    .trimmingCharacters(in: .whitespacesAndNewlines)
                    .isEmpty == false
            }
            XCTAssertTrue(ready, "Expected background PID file \(pidFileName)")
            let pid = try XCTUnwrap(pid_t(try String(contentsOf: pidFile, encoding: .utf8).trimmingCharacters(in: .whitespacesAndNewlines)))
            XCTAssertEqual(Darwin.kill(pid, 0), 0)
            return pid
        }

        // Part A: Revoke allowShellExec via setActionsUnified(false).
        let pid1 = try await spawnBackgroundSleep(callID: "revoke-shell-1", pidFileName: "revoke1.pid")
        defer { _ = Darwin.kill(-pid1, SIGKILL); _ = Darwin.kill(pid1, SIGKILL) }

        coordinator.permissionsStore.setActionsUnified(false)

        let pid1Dead = await waitUntil(timeout: 5.0) {
            Darwin.kill(pid1, 0) == -1 && errno == ESRCH
        }
        XCTAssertTrue(pid1Dead, "Revoking allowShellExec must immediately kill surviving background shell")

        let sawShellFalseUpdate = await waitUntil(timeout: 5.0) {
            server.receivedFrames.last(where: { $0.envelope.type == .capabilitiesUpdate }).flatMap { frame in
                try? frame.envelope.decodePayload(ClientCapabilitiesDTO.self)
            }.map { !$0.shellExec } ?? false
        }
        XCTAssertTrue(sawShellFalseUpdate, "capabilities_update with shell_exec=false must be pushed")
        XCTAssertTrue(coordinator.isConnected, "WS daemon must stay connected on runtime permission revocation")
        XCTAssertEqual(server.activeConnectionCount, 1)

        // Part B: Re-enable unified actions, start second background shell, then remove authorized dirA.
        coordinator.permissionsStore.setActionsUnified(true)
        let pid2 = try await spawnBackgroundSleep(callID: "revoke-dir-2", pidFileName: "revoke2.pid")
        defer { _ = Darwin.kill(-pid2, SIGKILL); _ = Darwin.kill(pid2, SIGKILL) }

        coordinator.permissionsStore.removeAuthorizedDirectory(dirA.path)

        let pid2Dead = await waitUntil(timeout: 5.0) {
            Darwin.kill(pid2, 0) == -1 && errno == ESRCH
        }
        XCTAssertTrue(pid2Dead, "Removing an authorized directory must immediately kill surviving background shell")

        let sawDirRemovedUpdate = await waitUntil(timeout: 5.0) {
            server.receivedFrames.last(where: { $0.envelope.type == .capabilitiesUpdate }).flatMap { frame in
                try? frame.envelope.decodePayload(ClientCapabilitiesDTO.self)
            }.map { $0.authorizedDirCount == 1 } ?? false
        }
        XCTAssertTrue(sawDirRemovedUpdate, "capabilities_update with updated authorizedDirCount must be pushed")
        XCTAssertTrue(coordinator.isConnected, "WS daemon must stay connected after directory removal")
        XCTAssertEqual(server.activeConnectionCount, 1)

        await coordinator.stop()
    }

    // MARK: - 11. P1-4: Terminal WS 401/403 Auth Failure Stops Daemon and Transitions Session Route

    @MainActor
    func test11_P1_4_TerminalWSAuthFailureStopsDaemonAndTransitionsSession() async throws {
        // Subcase A: WS 401 -> /v1/auth/refresh returns 401 -> session returns to .auth and daemon stops.
        do {
            let (defaults, suite) = makeIsolatedDefaults()
            defer { defaults.removePersistentDomain(forName: suite) }

            let server = try LoopbackWebSocketServer(
                autoHelloAck: true,
                upgradeDecision: { _, _ in 401 }
            )
            defer { server.stop() }

            let loginBody = try makeAuthLoginData(userID: "u-term-401", email: "t401@fairy.test", accessToken: "tok-expired", refreshToken: "ref-revoked")
            let meBody = try makeMeData(userID: "u-term-401", email: "t401@fairy.test")
            let unauthorizedBody = Data(#"{"error":{"code":"ERR_UNAUTHORIZED","message":"Refresh token revoked"}}"#.utf8)

            let transport = IntegrationMockHTTPTransport { req in
                switch req.url.path {
                case "/v1/auth/login":
                    return HTTPResponse(statusCode: 200, body: loginBody)
                case "/v1/auth/me":
                    return HTTPResponse(statusCode: 200, body: meBody)
                case "/v1/auth/refresh":
                    return HTTPResponse(statusCode: 401, body: unauthorizedBody)
                default:
                    return HTTPResponse(statusCode: 200, body: Data("{}".utf8))
                }
            }

            let session = AppSessionController(
                tokenStore: InMemoryTokenStore(),
                defaults: defaults,
                languageCoordinator: LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self)),
                transport: transport,
                serverURL: server.baseHTTPURLString,
                isDebugBuild: true,
                enableNetworkMonitor: false
            )
            let coordinator = makeCoordinator(session: session, defaults: defaults, deviceNameOverride: "Term401Mac")
            defer { coordinator.stopForTermination() }

            try await session.login(email: "t401@fairy.test", password: "password123")

            let transitioned = await waitUntil(timeout: 5.0) {
                session.rootRoute == .auth && !coordinator.isRunning
            }
            XCTAssertTrue(transitioned, "Terminal 401 refresh failure must exit .main to .auth and stop coordinator")
            await coordinator.waitForPendingLifecycleTransitions()
            XCTAssertFalse(coordinator.isRunning)
            XCTAssertFalse(coordinator.isConnected)

            let countAfterStop = server.upgrades.count
            try await Task.sleep(nanoseconds: 250_000_000)
            XCTAssertEqual(
                server.upgrades.count,
                countAfterStop,
                "Stopped coordinator must NOT keep issuing WS reconnect attempts after terminal 401"
            )
        }

        // Subcase B: WS 401 -> /v1/auth/refresh returns 403 ERR_ACCOUNT_DISABLED -> .accountGate(.disabled).
        do {
            let (defaults, suite) = makeIsolatedDefaults()
            defer { defaults.removePersistentDomain(forName: suite) }

            let server = try LoopbackWebSocketServer(
                autoHelloAck: true,
                upgradeDecision: { _, _ in 401 }
            )
            defer { server.stop() }

            let loginBody = try makeAuthLoginData(userID: "u-term-403", email: "t403@fairy.test", accessToken: "tok-expired-403", refreshToken: "ref-disabled")
            let meBody = try makeMeData(userID: "u-term-403", email: "t403@fairy.test")
            let disabledBody = Data(#"{"error":{"code":"ERR_ACCOUNT_DISABLED","message":"Account disabled"}}"#.utf8)

            let transport = IntegrationMockHTTPTransport { req in
                switch req.url.path {
                case "/v1/auth/login":
                    return HTTPResponse(statusCode: 200, body: loginBody)
                case "/v1/auth/me":
                    return HTTPResponse(statusCode: 200, body: meBody)
                case "/v1/auth/refresh":
                    return HTTPResponse(statusCode: 403, body: disabledBody)
                default:
                    return HTTPResponse(statusCode: 200, body: Data("{}".utf8))
                }
            }

            let session = AppSessionController(
                tokenStore: InMemoryTokenStore(),
                defaults: defaults,
                languageCoordinator: LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self)),
                transport: transport,
                serverURL: server.baseHTTPURLString,
                isDebugBuild: true,
                enableNetworkMonitor: false
            )
            let coordinator = makeCoordinator(session: session, defaults: defaults, deviceNameOverride: "Term403Mac")
            defer { coordinator.stopForTermination() }

            try await session.login(email: "t403@fairy.test", password: "password123")

            let gated = await waitUntil(timeout: 5.0) {
                session.rootRoute == .accountGate(.disabled) && !coordinator.isRunning
            }
            XCTAssertTrue(gated, "Terminal 403 ERR_ACCOUNT_DISABLED must route to .accountGate(.disabled) and stop coordinator")
            await coordinator.waitForPendingLifecycleTransitions()
            XCTAssertFalse(coordinator.isRunning)
            XCTAssertFalse(coordinator.isConnected)

            let countAfterStop = server.upgrades.count
            try await Task.sleep(nanoseconds: 250_000_000)
            XCTAssertEqual(
                server.upgrades.count,
                countAfterStop,
                "Stopped coordinator must NOT keep issuing WS reconnect attempts after 403 ERR_ACCOUNT_DISABLED"
            )
        }
    }

    // MARK: - 12. P2-2: Concurrent Two-Phase Batch Synchronous Termination of 4 Sessions (< 1.0s)

    @MainActor
    func test12_P2_2_TerminateAllProcessGroupsSynchronouslyKills4SessionsConcurrentlyUnder1Second() async throws {
        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-ct-p22-\(UUID().uuidString)", isDirectory: true)
        let workDir = tempRoot.appendingPathComponent("BatchKillWork", isDirectory: true)
        try FileManager.default.createDirectory(at: workDir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let manager = ShellToolManager(
            config: ShellToolManagerConfig(
                maxActiveSessions: 4,
                progressInterval: 0.05,
                silentHeartbeatInterval: 0.2,
                completedSessionTTL: 60.0
            )
        )
        let policy = LocalToolsRuntimePolicy(
            permissionMode: .allowAll,
            confirmHighRiskShell: false,
            authorizedDirs: [workDir.path],
            allowFileRead: true,
            allowFileWrite: true,
            allowOpenResource: true,
            allowShellExec: true,
            actionsUnifiedV220: true
        )

        var pids: [pid_t] = []
        defer {
            for pid in pids {
                _ = Darwin.kill(-pid, SIGKILL)
                _ = Darwin.kill(pid, SIGKILL)
            }
        }

        for idx in 1...4 {
            let pidFile = workDir.appendingPathComponent("batch-\(idx).pid")
            let res = await manager.executeShellExec(
                policy: policy,
                request: WSToolInvokePayload(
                    callID: "batch-kill-\(idx)",
                    approvalID: "appr-bk-\(idx)",
                    approvalToken: "tok-bk-\(idx)",
                    botID: "bot-batch",
                    toolName: "shell_exec",
                    arguments: .object([
                        // Trap SIGTERM so all 4 sessions require grace + SIGKILL, proving concurrent batch timing.
                        "command": .string("trap '' TERM; echo $$ > \(pidFile.lastPathComponent); while true; do sleep 1; done"),
                        "cwd": .string("BatchKillWork"),
                        "background": .bool(true),
                    ])
                ),
                onProgress: { _ in }
            )
            XCTAssertTrue(res.ok, "Batch session \(idx) must start: \(res.errorMessage ?? "")")

            let written = await waitUntil(timeout: 5.0) {
                (try? String(contentsOf: pidFile, encoding: .utf8))?
                    .trimmingCharacters(in: .whitespacesAndNewlines)
                    .isEmpty == false
            }
            XCTAssertTrue(written)
            let pid = try XCTUnwrap(pid_t(try String(contentsOf: pidFile, encoding: .utf8).trimmingCharacters(in: .whitespacesAndNewlines)))
            XCTAssertEqual(Darwin.kill(pid, 0), 0)
            pids.append(pid)
        }

        let startedAt = Date()
        manager.terminateAllProcessGroupsSynchronously(gracePeriod: 0.2)
        let elapsed = Date().timeIntervalSince(startedAt)

        for pid in pids {
            XCTAssertEqual(Darwin.kill(pid, 0), -1, "PID \(pid) must be dead after synchronous batch kill")
            XCTAssertEqual(errno, ESRCH)
        }
        XCTAssertLessThan(
            elapsed,
            1.0,
            "Batch two-phase synchronous kill of 4 SIGTERM-trapping sessions must complete in < 1.0s (actual: \(elapsed)s)"
        )
    }

    // MARK: - 13. P2-4: Recording Resume Preserves Cold-Start Error on Unregistered HotKey Slot

    @MainActor
    func test13_P2_4_RecordingResumePreservesColdStartErrorOnUnregisteredSlot() {
        let (defaults, suite) = makeIsolatedDefaults()
        defer { defaults.removePersistentDomain(forName: suite) }

        let initial = ShortcutCoordinator(defaults: defaults)
        initial.setShortcut(ShortcutCombo(keyCode: 40, modifiers: [.command, .shift]), for: .quickChat)
        initial.setShortcut(ShortcutCombo(keyCode: 46, modifiers: [.command, .shift]), for: .toggleMainWindow)

        let shortcuts = ShortcutCoordinator(defaults: defaults)
        let backend = IntegrationHotKeyBackend()
        backend.failSlots = [.quickChat]
        let hotKeyManager = GlobalHotKeyManager(backend: backend)

        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self)),
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        let delegate = AppDelegate(
            session: session,
            shortcutCoordinator: shortcuts,
            hotKeyManager: hotKeyManager,
            defaults: defaults,
            installSystemStatusItem: false
        )
        delegate.wireGlobalHotKeys()

        XCTAssertEqual(shortcuts.slotErrorKeys[.quickChat], "settings.shortcuts.error.conflict")
        XCTAssertNil(shortcuts.slotErrorKeys[.toggleMainWindow])
        XCTAssertNil(hotKeyManager.shortcut(for: .quickChat))
        XCTAssertNotNil(hotKeyManager.shortcut(for: .toggleMainWindow))

        // Enter recording mode (suspendAll) and exit recording mode (resumeAll).
        shortcuts.beginRecording(slot: .toggleMainWindow)
        shortcuts.endRecording()

        // Cold-start error on unregistered .quickChat must be preserved while bound .toggleMainWindow remains clean.
        XCTAssertEqual(
            shortcuts.slotErrorKeys[.quickChat],
            "settings.shortcuts.error.conflict",
            "Resuming bound hotkeys after recording must NOT clear cold-start error on unregistered slot"
        )
        XCTAssertNil(shortcuts.slotErrorKeys[.toggleMainWindow])
    }
}
