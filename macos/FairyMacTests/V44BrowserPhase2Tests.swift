import AppKit
import CryptoKit
import Darwin
import FairyCore
import Foundation
import os
import SwiftUI
import XCTest
@testable import Fairy

final class V44BrowserPhase2Tests: XCTestCase {
    // MARK: - Test Helpers

    @MainActor
    private final class ActiveKeyTestWindow: NSWindow {
        override var isKeyWindow: Bool { true }
        override var canBecomeKey: Bool { true }
    }

    private final class MockHTTPTransport: HTTPTransport, @unchecked Sendable {
        private let handler: @Sendable (HTTPRequest) throws -> HTTPResponse

        init(handler: @escaping @Sendable (HTTPRequest) throws -> HTTPResponse) {
            self.handler = handler
        }

        func send(_ request: HTTPRequest) async throws -> HTTPResponse {
            try handler(request)
        }

        func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
            HTTPResponse(statusCode: 200, body: Data())
        }

        func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
            HTTPStreamResponse(statusCode: 200, headers: [:], chunks: AsyncThrowingStream { $0.finish() })
        }
    }

    private final class MockMV3RelayTransport: MV3RelayTransport, @unchecked Sendable {
        struct RecordedCall: Sendable {
            let method: String
            let params: [String: JSONValue]
        }

        private let stateLock: OSAllocatedUnfairLock<State>
        private let handler: @Sendable (_ method: String, _ params: [String: JSONValue]) throws -> JSONValue

        struct State {
            var connected: Bool
            var calls: [RecordedCall] = []
        }

        init(
            connected: Bool = true,
            handler: @escaping @Sendable (_ method: String, _ params: [String: JSONValue]) throws -> JSONValue
        ) {
            self.stateLock = OSAllocatedUnfairLock(initialState: State(connected: connected))
            self.handler = handler
        }

        var isClientConnected: Bool {
            get async {
                stateLock.withLock { $0.connected }
            }
        }

        func setConnected(_ connected: Bool) {
            stateLock.withLock { $0.connected = connected }
        }

        var recordedCalls: [RecordedCall] {
            stateLock.withLock { $0.calls }
        }

        func sendRPC(
            method: String,
            params: [String: JSONValue],
            timeoutSeconds: TimeInterval
        ) async throws -> JSONValue {
            let isConn = stateLock.withLock { state -> Bool in
                state.calls.append(RecordedCall(method: method, params: params))
                return state.connected
            }
            guard isConn else {
                throw MV3RelayError.notConnected
            }
            return try handler(method, params)
        }

        nonisolated func stopSynchronously() {}
    }

    private final class StubIsolatedBackend: BrowserDriverBackend, @unchecked Sendable {
        private let calledLock = OSAllocatedUnfairLock<Int>(initialState: 0)

        var callCount: Int {
            calledLock.withLock { $0 }
        }

        func execute(_ request: WSToolInvokePayload, policy: LocalToolsRuntimePolicy) async -> WSToolResultPayload {
            calledLock.withLock { $0 += 1 }
            return WSToolResultPayload(
                callID: request.callID,
                toolName: request.toolName,
                ok: true,
                content: #"{"source":"isolated"}"#
            )
        }

        func captureEphemeralLoginQR(tabID: String?) async -> WSBrowserQRResponsePayload {
            WSBrowserQRResponsePayload(requestID: "", ok: false, errorCode: "not_used", errorMessage: "stub")
        }

        func currentSessionState() async -> (url: String, tabID: String, sessionEpoch: Int) {
            ("", "", 1)
        }

        func bumpSessionEpoch() async -> Int { 1 }
        func activateBrowserWindow() async {}
        func shutdown() async {}
        nonisolated func terminateProcessGroupSynchronously(gracePeriod: TimeInterval) {}
    }

    private final class BurstMockCDPTransport: CDPByteTransport, @unchecked Sendable {
        private let lock = OSAllocatedUnfairLock(initialState: State())

        struct State {
            var incoming: [Data] = []
            var pendingReader: CheckedContinuation<Data, Error>?
            var closed = false
        }

        func enqueue(_ data: Data) {
            let reader = lock.withLock { state -> CheckedContinuation<Data, Error>? in
                if let r = state.pendingReader {
                    state.pendingReader = nil
                    return r
                }
                state.incoming.append(data)
                return nil
            }
            reader?.resume(returning: data)
        }

        func writeFrame(_ framedData: Data) async throws {}

        func readChunk() async throws -> Data {
            try await withCheckedThrowingContinuation { cont in
                enum Action { case data(Data), closed, wait }
                let action = lock.withLock { state -> Action in
                    if !state.incoming.isEmpty {
                        return .data(state.incoming.removeFirst())
                    }
                    if state.closed {
                        return .closed
                    }
                    state.pendingReader = cont
                    return .wait
                }
                switch action {
                case .data(let d): cont.resume(returning: d)
                case .closed: cont.resume(returning: Data())
                case .wait: break
                }
            }
        }

        func close() async {
            let reader = lock.withLock { state -> CheckedContinuation<Data, Error>? in
                state.closed = true
                let r = state.pendingReader
                state.pendingReader = nil
                return r
            }
            reader?.resume(returning: Data())
        }
    }

    private struct FakeRuntimeProbe: BrowserRuntimeFileSystemProbing {
        var systemBrowser: DetectedSystemBrowser?
        var managedBrowser: (version: String, executablePath: String)?
        var arch: String = "mac-arm64"

        func detectSystemChromium() -> DetectedSystemBrowser? { systemBrowser }
        func detectManagedCfT(runtimeRoot: URL, architecture: String) -> (version: String, executablePath: String)? {
            managedBrowser
        }
        func currentArchitectureFolder() -> String { arch }
    }

    /// Minimal POSIX RFC 6455 loopback client for testing `MV3RelayServer` wire & security guarantees.
    private final class RawLoopbackWSClient {
        private var fd: Int32 = -1
        private var readBuffer = Data()

        init(port: UInt16) throws {
            let sock = Darwin.socket(AF_INET, SOCK_STREAM, 0)
            guard sock >= 0 else {
                throw NSError(domain: "RawLoopbackWSClient", code: Int(errno))
            }
            var tv = timeval(tv_sec: 3, tv_usec: 0)
            _ = withUnsafePointer(to: &tv) { ptr in
                Darwin.setsockopt(sock, SOL_SOCKET, SO_RCVTIMEO, ptr, socklen_t(MemoryLayout<timeval>.size))
            }
            var addr = sockaddr_in()
            addr.sin_len = UInt8(MemoryLayout<sockaddr_in>.size)
            addr.sin_family = sa_family_t(AF_INET)
            addr.sin_port = port.bigEndian
            addr.sin_addr = in_addr(s_addr: UInt32(INADDR_LOOPBACK).bigEndian)

            let rc = withUnsafePointer(to: &addr) { ptr in
                ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { sockPtr in
                    Darwin.connect(sock, sockPtr, socklen_t(MemoryLayout<sockaddr_in>.size))
                }
            }
            guard rc == 0 else {
                let err = errno
                Darwin.close(sock)
                throw NSError(domain: "RawLoopbackWSClient", code: Int(err))
            }
            self.fd = sock
        }

        deinit {
            close()
        }

        func close() {
            if fd >= 0 {
                _ = Darwin.shutdown(fd, SHUT_RDWR)
                _ = Darwin.close(fd)
                fd = -1
            }
        }

        func sendRaw(_ data: Data) throws {
            guard fd >= 0 else { throw NSError(domain: "RawLoopbackWSClient", code: -1) }
            try data.withUnsafeBytes { raw in
                guard let base = raw.baseAddress?.assumingMemoryBound(to: UInt8.self) else { return }
                var sent = 0
                while sent < raw.count {
                    let n = Darwin.send(fd, base.advanced(by: sent), raw.count - sent, 0)
                    if n > 0 {
                        sent += n
                    } else if n < 0 && errno == EINTR {
                        continue
                    } else {
                        throw NSError(domain: "RawLoopbackWSClient", code: Int(errno))
                    }
                }
            }
        }

        func sendHTTPHandshake(host: String, origin: String?, path: String = "/relay") throws -> String {
            var req = "GET \(path) HTTP/1.1\r\n"
            req += "Host: \(host)\r\n"
            req += "Upgrade: websocket\r\n"
            req += "Connection: Upgrade\r\n"
            req += "Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n"
            req += "Sec-WebSocket-Version: 13\r\n"
            if let origin {
                req += "Origin: \(origin)\r\n"
            }
            req += "\r\n"
            try sendRaw(Data(req.utf8))
            return try readHTTPHeaderBlock()
        }

        private func readHTTPHeaderBlock() throws -> String {
            let delimiter = Data("\r\n\r\n".utf8)
            var tmp = [UInt8](repeating: 0, count: 4096)
            while true {
                if let range = readBuffer.range(of: delimiter) {
                    let headerData = readBuffer.subdata(in: readBuffer.startIndex..<range.upperBound)
                    readBuffer.removeSubrange(readBuffer.startIndex..<range.upperBound)
                    return String(data: headerData, encoding: .utf8) ?? ""
                }
                let n = Darwin.recv(fd, &tmp, tmp.count, 0)
                if n > 0 {
                    readBuffer.append(contentsOf: tmp[0..<n])
                } else if n == 0 {
                    return String(data: readBuffer, encoding: .utf8) ?? ""
                } else {
                    throw NSError(domain: "RawLoopbackWSClient", code: Int(errno))
                }
            }
        }

        private func readExact(_ count: Int) throws -> Data? {
            var tmp = [UInt8](repeating: 0, count: 4096)
            while readBuffer.count < count {
                let n = Darwin.recv(fd, &tmp, tmp.count, 0)
                if n > 0 {
                    readBuffer.append(contentsOf: tmp[0..<n])
                } else if n == 0 {
                    return nil
                } else if errno == EINTR {
                    continue
                } else {
                    return nil
                }
            }
            let out = readBuffer.prefix(count)
            readBuffer.removeFirst(count)
            return Data(out)
        }

        func sendMaskedFrame(opcode: UInt8 = 0x1, payload: Data, fin: Bool = true) throws {
            let mask: [UInt8] = [0x12, 0x34, 0x56, 0x78]
            var frame = Data()
            frame.append((fin ? 0x80 : 0x00) | (opcode & 0x0F))
            let len = payload.count
            if len < 126 {
                frame.append(0x80 | UInt8(len))
            } else if len <= Int(UInt16.max) {
                frame.append(0x80 | 126)
                frame.append(UInt8((len >> 8) & 0xFF))
                frame.append(UInt8(len & 0xFF))
            } else {
                frame.append(0x80 | 127)
                let u64 = UInt64(len)
                for shift in stride(from: 56, through: 0, by: -8) {
                    frame.append(UInt8((u64 >> shift) & 0xFF))
                }
            }
            frame.append(contentsOf: mask)
            var masked = Data(count: len)
            for i in 0..<len {
                masked[i] = payload[payload.index(payload.startIndex, offsetBy: i)] ^ mask[i % 4]
            }
            frame.append(masked)
            try sendRaw(frame)
        }

        func sendJSON(_ obj: [String: Any]) throws {
            let data = try JSONSerialization.data(withJSONObject: obj)
            try sendMaskedFrame(opcode: 0x1, payload: data)
        }

        func readFrame() throws -> (opcode: UInt8, payload: Data)? {
            guard let hdr = try readExact(2) else { return nil }
            let opcode = hdr[0] & 0x0F
            let masked = (hdr[1] & 0x80) != 0
            var length = UInt64(hdr[1] & 0x7F)
            if length == 126 {
                guard let ext = try readExact(2) else { return nil }
                length = (UInt64(ext[0]) << 8) | UInt64(ext[1])
            } else if length == 127 {
                guard let ext = try readExact(8) else { return nil }
                var v: UInt64 = 0
                for b in ext { v = (v << 8) | UInt64(b) }
                length = v
            }
            var mask: Data?
            if masked {
                guard let m = try readExact(4) else { return nil }
                mask = m
            }
            guard var payload = try readExact(Int(length)) else { return nil }
            if let mask {
                for i in 0..<payload.count {
                    payload[i] ^= mask[i % 4]
                }
            }
            return (opcode, payload)
        }

        func readJSON() throws -> [String: Any]? {
            while let frame = try readFrame() {
                if frame.opcode == 0x8 {
                    return nil
                }
                if frame.opcode == 0x1 {
                    return try JSONSerialization.jsonObject(with: frame.payload) as? [String: Any]
                }
            }
            return nil
        }

        func waitForDisconnect() -> Bool {
            while true {
                guard let frame = try? readFrame() else {
                    return true
                }
                if frame.opcode == 0x8 {
                    return true
                }
            }
        }
    }

    @MainActor
    private func makeSession(language: FairyLanguagePreference) async throws -> (AppSessionController, UserDefaults, String) {
        let suite = "com.eloxt.fairy.tests.v44p2.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        let l10n = LanguageCoordinator(defaults: defaults, bundle: Bundle(for: AppDelegate.self))
        l10n.setPreference(language)

        let now = Date()
        let user = UserDTO(
            id: "u-v44-p2",
            email: "v44p2@fairy.test",
            nickname: "Phase 2 Tester",
            role: .user,
            status: .active,
            tokenVersion: 1,
            createdAt: now,
            updatedAt: now
        )
        let loginData = try FairyJSON.encoder.encode(
            APIResponse(
                data: AuthResponse(
                    accessToken: "acc-v44-p2",
                    accessExpiresAt: now.addingTimeInterval(3600),
                    refreshToken: "ref-v44-p2",
                    refreshExpiresAt: now.addingTimeInterval(86400),
                    user: user
                ),
                error: nil
            )
        )
        let transport = MockHTTPTransport { req in
            if req.url.path == "/v1/auth/login" {
                return HTTPResponse(statusCode: 200, body: loginData)
            }
            return HTTPResponse(statusCode: 200, body: Data(#"{"data":{}}"#.utf8))
        }
        let session = AppSessionController(
            tokenStore: InMemoryTokenStore(),
            defaults: defaults,
            languageCoordinator: l10n,
            transport: transport,
            isDebugBuild: true,
            enableNetworkMonitor: false
        )
        try await session.login(email: "v44p2@fairy.test", password: "password123")
        return (session, defaults, suite)
    }

    @MainActor
    private func pumpRunLoop(_ seconds: TimeInterval = 0.08) {
        RunLoop.main.run(until: Date().addingTimeInterval(seconds))
    }

    @MainActor
    private func makeRetinaBitmapRep(for view: NSView) throws -> NSBitmapImageRep {
        let bounds = view.bounds
        let scale: CGFloat = 2.0
        let pixelW = max(1, Int((bounds.width * scale).rounded()))
        let pixelH = max(1, Int((bounds.height * scale).rounded()))
        let rep = try XCTUnwrap(
            NSBitmapImageRep(
                bitmapDataPlanes: nil,
                pixelsWide: pixelW,
                pixelsHigh: pixelH,
                bitsPerSample: 8,
                samplesPerPixel: 4,
                hasAlpha: true,
                isPlanar: false,
                colorSpaceName: .deviceRGB,
                bytesPerRow: 0,
                bitsPerPixel: 0
            )
        )
        rep.size = bounds.size
        view.cacheDisplay(in: bounds, to: rep)
        return rep
    }

    /// 100% full-pixel scan (every single pixel, stride = 1) confirming 0 system-blue pixels.
    private func countSystemBluePixelsFullScan(in rep: NSBitmapImageRep) -> Int {
        var count = 0
        for y in 0..<rep.pixelsHigh {
            for x in 0..<rep.pixelsWide {
                guard let c = rep.colorAt(x: x, y: y)?.usingColorSpace(.sRGB) else { continue }
                guard c.alphaComponent > 0.2 else { continue }
                let blueExcess = c.blueComponent - max(c.redComponent, c.greenComponent)
                if blueExcess > 0.12 {
                    count += 1
                }
            }
        }
        return count
    }

    @MainActor
    private func renderOffscreenView<V: View>(
        _ view: V,
        size: NSSize,
        dark: Bool,
        saveTo outputURL: URL
    ) throws -> NSBitmapImageRep {
        let window = ActiveKeyTestWindow(
            contentRect: NSRect(x: -2400, y: 200, width: size.width, height: size.height),
            styleMask: [.titled],
            backing: .buffered,
            defer: false
        )
        window.isReleasedWhenClosed = false
        window.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
        let root = view
            .frame(width: size.width, height: size.height, alignment: .topLeading)
            .clipped()
            .fairyNativeAccentGuard()
        let host = NSHostingView(rootView: root)
        host.frame = NSRect(origin: .zero, size: size)
        window.contentView = host
        window.setContentSize(size)
        window.orderBack(nil)
        host.layoutSubtreeIfNeeded()
        window.displayIfNeeded()
        pumpRunLoop(0.14)

        let rep = try makeRetinaBitmapRep(for: host)
        try FileManager.default.createDirectory(at: outputURL.deletingLastPathComponent(), withIntermediateDirectories: true)
        let png = try XCTUnwrap(rep.representation(using: .png, properties: [:]))
        XCTAssertGreaterThan(png.count, 4_000, "Snapshot \(outputURL.lastPathComponent) unexpectedly small")
        try png.write(to: outputURL, options: .atomic)
        window.orderOut(nil)
        window.close()
        return rep
    }

    private func makeTinyPNGData(width: Int = 256, height: Int = 256) throws -> Data {
        let rep = try XCTUnwrap(
            NSBitmapImageRep(
                bitmapDataPlanes: nil,
                pixelsWide: width,
                pixelsHigh: height,
                bitsPerSample: 8,
                samplesPerPixel: 4,
                hasAlpha: true,
                isPlanar: false,
                colorSpaceName: .deviceRGB,
                bytesPerRow: 0,
                bitsPerPixel: 0
            )
        )
        NSGraphicsContext.saveGraphicsState()
        NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
        NSColor.white.setFill()
        NSRect(x: 0, y: 0, width: width, height: height).fill()
        NSColor.black.setFill()
        NSRect(x: width / 4, y: height / 4, width: width / 2, height: height / 2).fill()
        NSGraphicsContext.restoreGraphicsState()
        return try XCTUnwrap(rep.representation(using: .png, properties: [:]))
    }

    // MARK: - 1. Pairing Code & Codec Security Tests

    func testMV3PairingCodeCodecAndHeaderValidators() throws {
        let secret = MV3PairingCodeCodec.generateSecret()
        XCTAssertEqual(secret.count, 32)
        let code = MV3PairingCodeCodec.encode(port: 54321, secret: secret)
        XCTAssertTrue(code.hasPrefix("FRY1-"))

        let decoded = try XCTUnwrap(MV3PairingCodeCodec.decode(code))
        XCTAssertEqual(decoded.port, 54321)
        XCTAssertEqual(decoded.secret, secret)

        // Malformed pairing codes must fail closed
        XCTAssertNil(MV3PairingCodeCodec.decode(""))
        XCTAssertNil(MV3PairingCodeCodec.decode("FRY2-abc"))
        XCTAssertNil(MV3PairingCodeCodec.decode("FRY1-short"))
        XCTAssertNil(MV3PairingCodeCodec.decode("FRY1-invalid+chars/="))
        // Port 0 encoded in first 2 bytes must be rejected
        var zeroPortRaw = Data([0x00, 0x00])
        zeroPortRaw.append(secret)
        let zeroPortCode = "FRY1-" + MV3PairingCodeCodec.base64URLEncode(zeroPortRaw)
        XCTAssertNil(MV3PairingCodeCodec.decode(zeroPortCode))

        // Constant-time compare
        XCTAssertTrue(MV3PairingCodeCodec.constantTimeEqual(Data("abcdef".utf8), Data("abcdef".utf8)))
        XCTAssertFalse(MV3PairingCodeCodec.constantTimeEqual(Data("abcdef".utf8), Data("abcdeg".utf8)))
        XCTAssertFalse(MV3PairingCodeCodec.constantTimeEqual(Data("abc".utf8), Data("abcd".utf8)))

        // Host header strict loopback match (anti-DNS-rebinding)
        XCTAssertTrue(MV3PairingCodeCodec.isValidLoopbackHostHeader("127.0.0.1:54321", expectedPort: 54321))
        XCTAssertFalse(MV3PairingCodeCodec.isValidLoopbackHostHeader("localhost:54321", expectedPort: 54321))
        XCTAssertFalse(MV3PairingCodeCodec.isValidLoopbackHostHeader("127.0.0.1:54322", expectedPort: 54321))
        XCTAssertFalse(MV3PairingCodeCodec.isValidLoopbackHostHeader("evil.rebind.test:54321", expectedPort: 54321))
        XCTAssertFalse(MV3PairingCodeCodec.isValidLoopbackHostHeader("0.0.0.0:54321", expectedPort: 54321))

        // Origin header strict ^chrome-extension://[a-p]{32}$
        let validExtID = String(repeating: "a", count: 32)
        XCTAssertEqual(
            MV3PairingCodeCodec.validatedExtensionID(fromOrigin: "chrome-extension://\(validExtID)"),
            validExtID
        )
        let invalidOrigins = [
            "",
            "null",
            "http://127.0.0.1:54321",
            "https://evil.example.com",
            "file:///Users/test/index.html",
            "chrome-extension://\(String(repeating: "a", count: 31))",
            "chrome-extension://\(String(repeating: "a", count: 33))",
            "chrome-extension://\(String(repeating: "q", count: 32))",
            "chrome-extension://\(String(repeating: "A", count: 32))",
            "chrome-extension://\(validExtID)/popup.html",
            "moz-extension://\(validExtID)",
        ]
        for origin in invalidOrigins {
            XCTAssertNil(
                MV3PairingCodeCodec.validatedExtensionID(fromOrigin: origin),
                "Origin should be rejected: \(origin)"
            )
        }
    }

    // MARK: - 2. MV3RelayServer Hardened Loopback WebSocket Security & Wire Tests

    func testMV3RelayServerRejectsHostOriginTimeoutBadHMACMismatchAndLocksExtension() async throws {
        let server = MV3RelayServer(
            authTimeoutSeconds: 0.35,
            fetchCheckHandler: { url, _ in
                url.hasPrefix("https://example.com/")
            }
        )
        let pairingCode = try await server.start()
        defer {
            Task { await server.stop() }
        }
        let decoded = try XCTUnwrap(MV3PairingCodeCodec.decode(pairingCode))
        let port = await server.port
        XCTAssertGreaterThan(port, 0)
        XCTAssertEqual(decoded.port, port)

        let extA = "abcdefghijklmnopabcdefghijklmnop"
        let extB = "ponmlkjihgfedcbaponmlkjihgfedcba"
        let validHost = "127.0.0.1:\(port)"
        let validOriginA = "chrome-extension://\(extA)"
        let validOriginB = "chrome-extension://\(extB)"

        // 1. Bad Host header (DNS rebinding) -> 403 Forbidden, zero CORS headers
        do {
            let client = try RawLoopbackWSClient(port: port)
            let resp = try client.sendHTTPHandshake(host: "evil.rebind.test:\(port)", origin: validOriginA)
            XCTAssertTrue(resp.hasPrefix("HTTP/1.1 403"), "Expected 403 for bad Host, got: \(resp)")
            XCTAssertFalse(resp.lowercased().contains("access-control-allow-origin"))
            client.close()
        }

        // 2. Bad Origin headers (missing, http, https, file, null, malformed) -> 403 Forbidden, zero CORS headers
        let badOrigins: [String?] = [
            nil,
            "http://127.0.0.1:\(port)",
            "https://attacker.example.com",
            "file:///etc/passwd",
            "null",
            "chrome-extension://shortid",
        ]
        for badOrigin in badOrigins {
            let client = try RawLoopbackWSClient(port: port)
            let resp = try client.sendHTTPHandshake(host: validHost, origin: badOrigin)
            XCTAssertTrue(resp.hasPrefix("HTTP/1.1 403"), "Expected 403 for origin=\(badOrigin ?? "<nil>"), got: \(resp)")
            XCTAssertFalse(resp.lowercased().contains("access-control-allow-origin"))
            client.close()
        }

        // 3. Pre-auth timeout: connect validly, ignore challenge -> disconnected automatically
        do {
            let client = try RawLoopbackWSClient(port: port)
            let resp = try client.sendHTTPHandshake(host: validHost, origin: validOriginA)
            XCTAssertTrue(resp.hasPrefix("HTTP/1.1 101"), "Expected 101 upgrade, got: \(resp)")
            let challenge = try XCTUnwrap(try client.readJSON())
            XCTAssertEqual(challenge["type"] as? String, "auth_challenge")
            let nonce = try XCTUnwrap(challenge["nonce"] as? String)
            XCTAssertEqual(nonce.count, 64)
            // Wait for 0.35s timeout close
            XCTAssertTrue(client.waitForDisconnect(), "Server must close unauthenticated client after auth timeout")
            client.close()
        }

        // 4. Wrong HMAC signature -> auth_error + disconnect
        do {
            let client = try RawLoopbackWSClient(port: port)
            _ = try client.sendHTTPHandshake(host: validHost, origin: validOriginA)
            _ = try XCTUnwrap(try client.readJSON())
            try client.sendJSON([
                "type": "auth_response",
                "extension_id": extA,
                "browser_name": "Google Chrome",
                "version": "1.0.0",
                "hmac": String(repeating: "0", count: 64),
            ])
            let reply = try XCTUnwrap(try client.readJSON())
            XCTAssertEqual(reply["type"] as? String, "auth_error")
            XCTAssertTrue(client.waitForDisconnect())
            client.close()
        }

        // 5. extension_id mismatch against Origin -> auth_error + disconnect
        do {
            let client = try RawLoopbackWSClient(port: port)
            _ = try client.sendHTTPHandshake(host: validHost, origin: validOriginA)
            let challenge = try XCTUnwrap(try client.readJSON())
            let nonce = try XCTUnwrap(challenge["nonce"] as? String)
            let sig = MV3PairingCodeCodec.computeAuthHMAC(secret: decoded.secret, nonce: nonce, extensionID: extB)
            try client.sendJSON([
                "type": "auth_response",
                "extension_id": extB,
                "browser_name": "Google Chrome",
                "version": "1.0.0",
                "hmac": sig,
            ])
            let reply = try XCTUnwrap(try client.readJSON())
            XCTAssertEqual(reply["type"] as? String, "auth_error")
            XCTAssertTrue(client.waitForDisconnect())
            client.close()
        }

        // 6. Valid HMAC auth -> auth_ok, locks extension_id, supports fetch_check & RPC
        let clientA = try RawLoopbackWSClient(port: port)
        defer { clientA.close() }
        let upgradeA = try clientA.sendHTTPHandshake(host: validHost, origin: validOriginA)
        XCTAssertTrue(upgradeA.hasPrefix("HTTP/1.1 101"))
        let challengeA = try XCTUnwrap(try clientA.readJSON())
        let nonceA = try XCTUnwrap(challengeA["nonce"] as? String)
        let sigA = MV3PairingCodeCodec.computeAuthHMAC(secret: decoded.secret, nonce: nonceA, extensionID: extA)
        try clientA.sendJSON([
            "type": "auth_response",
            "extension_id": extA,
            "browser_name": "Google Chrome",
            "version": "1.0.0",
            "hmac": sigA,
        ])
        let authOK = try XCTUnwrap(try clientA.readJSON())
        XCTAssertEqual(authOK["type"] as? String, "auth_ok")

        let connected = await server.isClientConnected
        XCTAssertTrue(connected)
        let browserName = await server.connectedBrowserName
        XCTAssertEqual(browserName, "Google Chrome")
        let lockedExt = await server.connectedExtensionID
        XCTAssertEqual(lockedExt, extA)

        // 7. Extension ID lock: different extension extB using same secret MUST be rejected while locked to extA
        do {
            let clientB = try RawLoopbackWSClient(port: port)
            _ = try clientB.sendHTTPHandshake(host: validHost, origin: validOriginB)
            let challengeB = try XCTUnwrap(try clientB.readJSON())
            let nonceB = try XCTUnwrap(challengeB["nonce"] as? String)
            let sigB = MV3PairingCodeCodec.computeAuthHMAC(secret: decoded.secret, nonce: nonceB, extensionID: extB)
            try clientB.sendJSON([
                "type": "auth_response",
                "extension_id": extB,
                "browser_name": "Arc",
                "version": "1.0.0",
                "hmac": sigB,
            ])
            let replyB = try XCTUnwrap(try clientB.readJSON())
            XCTAssertEqual(replyB["type"] as? String, "auth_error")
            XCTAssertTrue(clientB.waitForDisconnect())
            clientB.close()
        }

        // 8. fetch_check -> fetch_decision SSRF callback
        try clientA.sendJSON([
            "type": "fetch_check",
            "check_id": "fc-allow",
            "url": "https://example.com/app",
            "resource_type": "Document",
        ])
        let allowDecision = try XCTUnwrap(try clientA.readJSON())
        XCTAssertEqual(allowDecision["type"] as? String, "fetch_decision")
        XCTAssertEqual(allowDecision["check_id"] as? String, "fc-allow")
        XCTAssertEqual(allowDecision["allow"] as? Bool, true)

        try clientA.sendJSON([
            "type": "fetch_check",
            "check_id": "fc-block",
            "url": "http://169.254.169.254/latest/meta-data/",
            "resource_type": "Document",
        ])
        let blockDecision = try XCTUnwrap(try clientA.readJSON())
        XCTAssertEqual(blockDecision["type"] as? String, "fetch_decision")
        XCTAssertEqual(blockDecision["check_id"] as? String, "fc-block")
        XCTAssertEqual(blockDecision["allow"] as? Bool, false)

        // 9. RPC round-trip
        let rpcTask = Task {
            try await server.sendRPC(method: "tabs.list", params: [:], timeoutSeconds: 3.0)
        }
        let rpcReq = try XCTUnwrap(try clientA.readJSON())
        XCTAssertEqual(rpcReq["type"] as? String, "rpc_request")
        XCTAssertEqual(rpcReq["method"] as? String, "tabs.list")
        let rpcID = try XCTUnwrap(rpcReq["id"] as? String)
        try clientA.sendJSON([
            "type": "rpc_response",
            "id": rpcID,
            "result": ["tabs": [["tab_id": "tab-1", "url": "https://example.com/", "title": "Example"]]],
        ])
        let rpcResult = try await rpcTask.value
        XCTAssertEqual(rpcResult.objectValue?["tabs"]?.arrayValue?.count, 1)

        // 10. Oversized frame (> 2 MiB) disconnects client cleanly
        let oversizedPayload = Data(repeating: 0x41, count: MV3RelayServer.maxFramePayloadBytes + 128)
        try? clientA.sendMaskedFrame(opcode: 0x1, payload: oversizedPayload)
        XCTAssertTrue(clientA.waitForDisconnect(), "Oversized >2MiB frame must trigger disconnect")

        // Wait briefly for server disconnect handler to update state
        try await Task.sleep(nanoseconds: 80_000_000)
        let stillConnected = await server.isClientConnected
        XCTAssertFalse(stillConnected)

        // 11. Refresh pairing code rotates secret and unlocks extB
        let rotatedCode = try await server.refreshPairingCode()
        XCTAssertNotEqual(rotatedCode, pairingCode)
        let rotatedDecoded = try XCTUnwrap(MV3PairingCodeCodec.decode(rotatedCode))
        XCTAssertEqual(rotatedDecoded.port, port)
        XCTAssertNotEqual(rotatedDecoded.secret, decoded.secret)

        await server.stop()
        let portAfterStop = await server.port
        XCTAssertEqual(portAfterStop, 0)
    }

    // MARK: - 3. MV3RelayBackend 12 Tools, Security Parity & Mode Routing Tests

    func testMV3RelayBackendDisconnectedErrorAll12ToolsEpochUploadAndSensitiveInput() async throws {
        let pngData = try makeTinyPNGData()
        let pngBase64 = pngData.base64EncodedString()
        let activeElementLock = OSAllocatedUnfairLock<String>(initialState: "")
        let currentURLLock = OSAllocatedUnfairLock<String>(initialState: "https://example.com/start")

        let transport = MockMV3RelayTransport(connected: false) { method, params in
            switch method {
            case "tabs.list":
                return .object([
                    "tabs": .array([
                        .object([
                            "tab_id": .string("tab-1"),
                            "url": .string(currentURLLock.withLock { $0 }),
                            "title": .string("Example"),
                            "active": .bool(true),
                        ]),
                    ]),
                ])
            case "tabs.create":
                let url = params["url"]?.stringValue ?? "about:blank"
                currentURLLock.withLock { $0 = url }
                return .object(["tab_id": .string("tab-2"), "url": .string(url), "title": .string("Tab 2")])
            case "tabs.activate":
                return .object(["ok": .bool(true)])
            case "tabs.close":
                return .object(["ok": .bool(true)])
            case "session.shutdown":
                return .object(["ok": .bool(true)])
            case "cdp.send":
                let cdpMethod = params["method"]?.stringValue ?? ""
                let cdpParams = params["params"]?.objectValue ?? [:]
                switch cdpMethod {
                case "Page.navigate":
                    let url = cdpParams["url"]?.stringValue ?? "https://example.com/"
                    currentURLLock.withLock { $0 = url }
                    return .object(["frameId": .string("f-1")])
                case "Page.getFrameTree":
                    return .object([
                        "frameTree": .object([
                            "frame": .object(["url": .string(currentURLLock.withLock { $0 })]),
                        ]),
                    ])
                case "Page.getNavigationHistory":
                    return .object([
                        "currentIndex": .int(1),
                        "entries": .array([
                            .object(["id": .int(10), "url": .string("https://example.com/prev")]),
                            .object(["id": .int(11), "url": .string(currentURLLock.withLock { $0 })]),
                        ]),
                    ])
                case "Page.navigateToHistoryEntry":
                    currentURLLock.withLock { $0 = "https://example.com/prev" }
                    return .object([:])
                case "Accessibility.getFullAXTree":
                    return .object([
                        "nodes": .array([
                            .object([
                                "nodeId": .string("n1"),
                                "backendDOMNodeId": .int(101),
                                "role": .object(["value": .string("textbox")]),
                                "name": .object(["value": .string("Search")]),
                                "value": .object(["value": .string("hello")]),
                            ]),
                            .object([
                                "nodeId": .string("n2"),
                                "backendDOMNodeId": .int(102),
                                "role": .object(["value": .string("textbox")]),
                                "name": .object(["value": .string("Card Expiry Month")]),
                                "value": .object(["value": .string("08")]),
                                "properties": .array([
                                    .object([
                                        "name": .string("autocomplete"),
                                        "value": .object(["value": .string("cc-exp-month")]),
                                    ]),
                                ]),
                            ]),
                            .object([
                                "nodeId": .string("n3"),
                                "backendDOMNodeId": .int(103),
                                "role": .object(["value": .string("combobox")]),
                                "name": .object(["value": .string("Country")]),
                            ]),
                            .object([
                                "nodeId": .string("n4"),
                                "backendDOMNodeId": .int(104),
                                "role": .object(["value": .string("button")]),
                                "name": .object(["value": .string("Upload File")]),
                            ]),
                        ]),
                    ])
                case "DOM.resolveNode":
                    return .object(["object": .object(["objectId": .string("obj-1")])])
                case "DOM.getBoxModel":
                    return .object([
                        "model": .object([
                            "content": .array([
                                .double(10), .double(10),
                                .double(110), .double(10),
                                .double(110), .double(50),
                                .double(10), .double(50),
                            ]),
                        ]),
                    ])
                case "DOM.setFileInputFiles":
                    return .object([:])
                case "Runtime.callFunctionOn":
                    let fn = cdpParams["functionDeclaration"]?.stringValue ?? ""
                    if fn.contains("autocomplete") {
                        return .object(["result": .object(["value": .string(activeElementLock.withLock { $0 })])])
                    }
                    if fn.contains("HTMLSelectElement") {
                        return .object(["result": .object(["value": .object(["ok": .bool(true), "selected": .string("US")])])])
                    }
                    return .object(["result": .object(["value": .bool(true)])])
                case "Runtime.evaluate":
                    let expr = cdpParams["expression"]?.stringValue ?? ""
                    if expr.contains("document.activeElement") {
                        return .object(["result": .object(["value": .string(activeElementLock.withLock { $0 })])])
                    }
                    if expr.contains("scrollBy") {
                        return .object(["result": .object(["value": .object(["scrollX": .int(0), "scrollY": .int(300)])])])
                    }
                    if expr.contains("innerText") {
                        return .object(["result": .object(["value": .bool(true)])])
                    }
                    return .object([
                        "result": .object([
                            "value": .object([
                                "url": .string(currentURLLock.withLock { $0 }),
                                "title": .string("Example"),
                            ]),
                        ]),
                    ])
                case "Page.captureScreenshot":
                    return .object(["data": .string(pngBase64)])
                default:
                    return .object([:])
                }
            default:
                return .object([:])
            }
        }

        let backend = MV3RelayBackend(
            transport: transport,
            dnsResolver: { host in
                if host == "example.com" { return ["93.184.216.34"] }
                return ["169.254.169.254"]
            }
        )

        let tmpRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-v44-p2-upload-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: tmpRoot, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tmpRoot) }

        let regularFile = tmpRoot.appendingPathComponent("doc.pdf")
        try Data("pdf-bytes".utf8).write(to: regularFile)
        let envFile = tmpRoot.appendingPathComponent(".env")
        try Data("SECRET=1".utf8).write(to: envFile)

        let policy = LocalToolsRuntimePolicy(
            permissionMode: .tiered,
            authorizedDirs: [tmpRoot.path],
            allowBrowserAutomation: true,
            browserEngine: BrowserEngineID.mv3Extension,
            browserMode: BrowserModeID.userExtension,
            browserRuntimeInstalled: true
        )

        // 1. Disconnected returns extension_not_connected without silent fallback
        let disconnRes = await backend.execute(
            WSToolInvokePayload(
                callID: "p2-disconn",
                toolName: "browser_navigate",
                arguments: .object(["url": .string("https://example.com")])
            ),
            policy: policy
        )
        XCTAssertFalse(disconnRes.ok)
        XCTAssertEqual(disconnRes.errorCode, "extension_not_connected")

        let disconnQR = await backend.captureEphemeralLoginQR(tabID: nil)
        XCTAssertFalse(disconnQR.ok)
        XCTAssertEqual(disconnQR.errorCode, "extension_not_connected")

        // 2. Connect transport and exercise all 12 browser_* tools + QR capture
        transport.setConnected(true)

        // (1) browser_navigate (public OK, private SSRF blocked)
        let ssrfRes = await backend.execute(
            WSToolInvokePayload(
                callID: "p2-ssrf",
                toolName: "browser_navigate",
                arguments: .object(["url": .string("http://127.0.0.1:8080/admin")])
            ),
            policy: policy
        )
        XCTAssertFalse(ssrfRes.ok)
        XCTAssertNotNil(ssrfRes.errorCode)

        let navRes = await backend.execute(
            WSToolInvokePayload(
                callID: "p2-nav",
                toolName: "browser_navigate",
                arguments: .object(["url": .string("https://example.com/dashboard"), "session_epoch": .int(1)])
            ),
            policy: policy
        )
        XCTAssertTrue(navRes.ok, "browser_navigate failed: \(navRes.errorMessage ?? "")")

        // (2) browser_snapshot (also verifies cc-exp-month AX redaction!)
        let snapRes = await backend.execute(
            WSToolInvokePayload(
                callID: "p2-snap",
                toolName: "browser_snapshot",
                arguments: .object(["session_epoch": .int(1)])
            ),
            policy: policy
        )
        XCTAssertTrue(snapRes.ok, "browser_snapshot failed: \(snapRes.errorMessage ?? "")")
        let snapTree = snapRes.content ?? ""
        XCTAssertTrue(snapTree.contains("[redacted]"), "cc-exp-month field must be redacted in AX snapshot")
        XCTAssertFalse(snapTree.contains("\"08\""), "Sensitive cc-exp-month value must never leak")

        // (3) browser_click
        let clickRes = await backend.execute(
            WSToolInvokePayload(
                callID: "p2-click",
                toolName: "browser_click",
                arguments: .object(["ref": .string("e1"), "session_epoch": .int(1)])
            ),
            policy: policy
        )
        XCTAssertTrue(clickRes.ok, "browser_click failed: \(clickRes.errorMessage ?? "")")

        // (4) browser_type: normal input OK, sensitive cc-exp-month (e2) blocked
        let typeOK = await backend.execute(
            WSToolInvokePayload(
                callID: "p2-type-ok",
                toolName: "browser_type",
                arguments: .object(["ref": .string("e1"), "text": .string("Fairy"), "session_epoch": .int(1)])
            ),
            policy: policy
        )
        XCTAssertTrue(typeOK.ok, "browser_type normal failed: \(typeOK.errorMessage ?? "")")

        let typeSensitive = await backend.execute(
            WSToolInvokePayload(
                callID: "p2-type-sens",
                toolName: "browser_type",
                arguments: .object(["ref": .string("e2"), "text": .string("12"), "session_epoch": .int(1)])
            ),
            policy: policy
        )
        XCTAssertFalse(typeSensitive.ok)
        XCTAssertEqual(typeSensitive.errorCode, "sensitive_input_requires_human")

        // (5) browser_press_key: blocked on cc-exp-year activeElement, allowed for Escape
        activeElementLock.withLock { $0 = "cc-exp-year" }
        let keyBlocked = await backend.execute(
            WSToolInvokePayload(
                callID: "p2-key-block",
                toolName: "browser_press_key",
                arguments: .object(["key": .string("Enter"), "session_epoch": .int(1)])
            ),
            policy: policy
        )
        XCTAssertFalse(keyBlocked.ok)
        XCTAssertEqual(keyBlocked.errorCode, "sensitive_input_requires_human")

        let keyEsc = await backend.execute(
            WSToolInvokePayload(
                callID: "p2-key-esc",
                toolName: "browser_press_key",
                arguments: .object(["key": .string("Escape"), "session_epoch": .int(1)])
            ),
            policy: policy
        )
        XCTAssertTrue(keyEsc.ok, "Escape must be allowed on sensitive input")
        activeElementLock.withLock { $0 = "" }

        // (6) browser_select
        let selRes = await backend.execute(
            WSToolInvokePayload(
                callID: "p2-select",
                toolName: "browser_select",
                arguments: .object(["ref": .string("e3"), "value": .string("US"), "session_epoch": .int(1)])
            ),
            policy: policy
        )
        XCTAssertTrue(selRes.ok, "browser_select failed: \(selRes.errorMessage ?? "")")

        // (7) browser_scroll
        let scrollRes = await backend.execute(
            WSToolInvokePayload(
                callID: "p2-scroll",
                toolName: "browser_scroll",
                arguments: .object(["direction": .string("down"), "amount": .int(300), "session_epoch": .int(1)])
            ),
            policy: policy
        )
        XCTAssertTrue(scrollRes.ok, "browser_scroll failed: \(scrollRes.errorMessage ?? "")")

        // (8) browser_wait_for
        let waitRes = await backend.execute(
            WSToolInvokePayload(
                callID: "p2-wait",
                toolName: "browser_wait_for",
                arguments: .object(["text": .string("Example"), "timeout_ms": .int(500), "session_epoch": .int(1)])
            ),
            policy: policy
        )
        XCTAssertTrue(waitRes.ok, "browser_wait_for failed: \(waitRes.errorMessage ?? "")")

        // (9) browser_back
        let backRes = await backend.execute(
            WSToolInvokePayload(
                callID: "p2-back",
                toolName: "browser_back",
                arguments: .object(["session_epoch": .int(1)])
            ),
            policy: policy
        )
        XCTAssertTrue(backRes.ok, "browser_back failed: \(backRes.errorMessage ?? "")")

        // (10) browser_screenshot (<= 500 KiB)
        let shotRes = await backend.execute(
            WSToolInvokePayload(
                callID: "p2-shot",
                toolName: "browser_screenshot",
                arguments: .object(["session_epoch": .int(1)])
            ),
            policy: policy
        )
        XCTAssertTrue(shotRes.ok, "browser_screenshot failed: \(shotRes.errorMessage ?? "")")
        let shotData = try XCTUnwrap(shotRes.imageBase64.flatMap { Data(base64Encoded: $0) })
        XCTAssertGreaterThan(shotData.count, 0)
        XCTAssertLessThanOrEqual(shotData.count, MV3RelayBackend.maxScreenshotBytes)

        // (11) browser_tabs (list / new / switch / close)
        let tabsListRes = await backend.execute(
            WSToolInvokePayload(
                callID: "p2-tabs-list",
                toolName: "browser_tabs",
                arguments: .object(["action": .string("list"), "session_epoch": .int(1)])
            ),
            policy: policy
        )
        XCTAssertTrue(tabsListRes.ok)

        let tabsNewRes = await backend.execute(
            WSToolInvokePayload(
                callID: "p2-tabs-new",
                toolName: "browser_tabs",
                arguments: .object(["action": .string("new"), "url": .string("https://example.com/new"), "session_epoch": .int(1)])
            ),
            policy: policy
        )
        XCTAssertTrue(tabsNewRes.ok)

        // Re-snapshot on tab-2 so ref e4 exists
        _ = await backend.execute(
            WSToolInvokePayload(callID: "p2-snap2", toolName: "browser_snapshot", arguments: .object(["session_epoch": .int(1)])),
            policy: policy
        )

        // (12) browser_upload_file: rejects .env, rejects origin mismatch, accepts valid authorized file
        let uploadEnv = await backend.execute(
            WSToolInvokePayload(
                callID: "p2-up-env",
                toolName: "browser_upload_file",
                arguments: .object([
                    "ref": .string("e4"),
                    "files": .array([.string(envFile.path)]),
                    "site_origin": .string("https://example.com"),
                    "session_epoch": .int(1),
                ])
            ),
            policy: policy
        )
        XCTAssertFalse(uploadEnv.ok)
        XCTAssertEqual(uploadEnv.errorCode, "sensitive_file_blocked")

        let uploadBadOrigin = await backend.execute(
            WSToolInvokePayload(
                callID: "p2-up-origin",
                toolName: "browser_upload_file",
                arguments: .object([
                    "ref": .string("e4"),
                    "files": .array([.string(regularFile.path)]),
                    "site_origin": .string("https://other.example.com"),
                    "session_epoch": .int(1),
                ])
            ),
            policy: policy
        )
        XCTAssertFalse(uploadBadOrigin.ok)
        XCTAssertEqual(uploadBadOrigin.errorCode, "origin_mismatch")

        let uploadOK = await backend.execute(
            WSToolInvokePayload(
                callID: "p2-up-ok",
                toolName: "browser_upload_file",
                arguments: .object([
                    "ref": .string("e4"),
                    "files": .array([.string(regularFile.path)]),
                    "site_origin": .string("https://example.com"),
                    "session_epoch": .int(1),
                ])
            ),
            policy: policy
        )
        XCTAssertTrue(uploadOK.ok, "browser_upload_file valid file failed: \(uploadOK.errorMessage ?? "")")

        // Ephemeral Login QR capture (in-memory <= 256 KiB)
        let qrRes = await backend.captureEphemeralLoginQR(tabID: nil)
        XCTAssertTrue(qrRes.ok, "captureEphemeralLoginQR failed: \(qrRes.errorMessage ?? "")")
        let qrDecoded = try XCTUnwrap(qrRes.imageBase64.flatMap { Data(base64Encoded: $0) })
        XCTAssertLessThanOrEqual(qrDecoded.count, MV3RelayBackend.maxEphemeralQRBytes)

        // Epoch fencing: bump epoch -> stale epoch 1 AND omitted epoch return EPOCH_STALE
        let nextEpoch = await backend.bumpSessionEpoch()
        XCTAssertEqual(nextEpoch, 2)
        let staleRes = await backend.execute(
            WSToolInvokePayload(
                callID: "p2-stale",
                toolName: "browser_click",
                arguments: .object(["ref": .string("e1"), "session_epoch": .int(1)])
            ),
            policy: policy
        )
        XCTAssertFalse(staleRes.ok)
        XCTAssertEqual(staleRes.errorCode, "EPOCH_STALE")

        let omittedEpochRes = await backend.execute(
            WSToolInvokePayload(
                callID: "p2-omitted-epoch",
                toolName: "browser_click",
                arguments: .object(["ref": .string("e1")])
            ),
            policy: policy
        )
        XCTAssertFalse(omittedEpochRes.ok)
        XCTAssertEqual(omittedEpochRes.errorCode, "EPOCH_STALE")

        // ToolDispatcher routes user_extension exclusively to extensionBrowserBackend (never falls back to isolated)
        transport.setConnected(false)
        let isolatedStub = StubIsolatedBackend()
        let extPolicyWaiting = LocalToolsRuntimePolicy(
            permissionMode: .tiered,
            authorizedDirs: [],
            allowBrowserAutomation: false,
            browserEngine: BrowserEngineID.mv3Extension,
            browserMode: BrowserModeID.userExtension,
            browserRuntimeInstalled: false
        )
        let dispatcher = ToolDispatcher(
            policyProvider: { extPolicyWaiting },
            browserBackend: isolatedStub,
            extensionBrowserBackend: backend
        )
        let dispatchRes = await dispatcher.execute(
            WSToolInvokePayload(
                callID: "p2-dispatch-ext",
                toolName: "browser_navigate",
                arguments: .object(["url": .string("https://example.com")])
            ),
            onProgress: { _ in }
        )
        XCTAssertFalse(dispatchRes.ok)
        XCTAssertEqual(dispatchRes.errorCode, "extension_not_connected")
        XCTAssertEqual(isolatedStub.callCount, 0, "Extension mode must NEVER silently fall back to isolated browser")

        await backend.shutdown()
    }

    func testCapabilitiesBuilderModeSwitchingMatrixAndStorePersistence() {
        let suite = "com.eloxt.fairy.tests.v44p2.caps.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        let isolatedReadyStatus = BrowserRuntimeStatusSnapshot(
            engine: BrowserEngineID.systemChromiumPipe,
            mode: BrowserModeID.systemChromium,
            runtimeInstalled: true,
            detectedBrowserName: "Google Chrome",
            executablePath: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
            profileDirectoryPath: "/tmp/profile"
        )

        // 1. Default mode is .isolatedBrowser (and legacy JSON without browserControlMode decodes to .isolatedBrowser)
        let legacyJSON = Data(#"{"permission_mode":"tiered","allow_browser_automation":true}"#.utf8)
        let decodedLegacy = try? JSONDecoder().decode(LocalToolsPermissionsConfig.self, from: legacyJSON)
        XCTAssertEqual(decodedLegacy?.browserControlMode, .isolatedBrowser)

        var cfg = LocalToolsPermissionsConfig()
        cfg.allowBrowserAutomation = true
        cfg.browserControlMode = .isolatedBrowser
        let isolatedPolicy = LocalToolsRuntimePolicy(
            permissionsConfig: cfg,
            browserStatus: isolatedReadyStatus,
            isExtensionConnected: false
        )
        let isolatedCaps = CapabilitiesBuilder.build(instanceID: "mac-p2-test", policy: isolatedPolicy)
        XCTAssertEqual(isolatedCaps.browserAutomation, true)
        XCTAssertEqual(isolatedCaps.browserMode, BrowserModeID.systemChromium)
        XCTAssertEqual(isolatedCaps.browserEngine, BrowserEngineID.systemChromiumPipe)

        // 2. .dailyBrowserExtension waiting -> browserAutomation=false, browserMode=user_extension, browserEngine=mv3_extension
        cfg.browserControlMode = .dailyBrowserExtension
        let extWaitingPolicy = LocalToolsRuntimePolicy(
            permissionsConfig: cfg,
            browserStatus: isolatedReadyStatus,
            isExtensionConnected: false
        )
        let extWaitingCaps = CapabilitiesBuilder.build(instanceID: "mac-p2-test", policy: extWaitingPolicy)
        XCTAssertEqual(extWaitingCaps.browserAutomation, false)
        XCTAssertEqual(extWaitingCaps.browserMode, BrowserModeID.userExtension)
        XCTAssertEqual(extWaitingCaps.browserEngine, BrowserEngineID.mv3Extension)

        // 3. .dailyBrowserExtension connected -> browserAutomation=true, browserMode=user_extension, browserEngine=mv3_extension
        let extConnectedPolicy = LocalToolsRuntimePolicy(
            permissionsConfig: cfg,
            browserStatus: isolatedReadyStatus,
            isExtensionConnected: true
        )
        let extConnectedCaps = CapabilitiesBuilder.build(instanceID: "mac-p2-test", policy: extConnectedPolicy)
        XCTAssertEqual(extConnectedCaps.browserAutomation, true)
        XCTAssertEqual(extConnectedCaps.browserMode, BrowserModeID.userExtension)
        XCTAssertEqual(extConnectedCaps.browserEngine, BrowserEngineID.mv3Extension)

        // 4. Master toggle OFF -> browserAutomation=false, browserMode=nil, browserEngine=nil
        cfg.allowBrowserAutomation = false
        let offPolicy = LocalToolsRuntimePolicy(
            permissionsConfig: cfg,
            browserStatus: isolatedReadyStatus,
            isExtensionConnected: true
        )
        let offCaps = CapabilitiesBuilder.build(instanceID: "mac-p2-test", policy: offPolicy)
        XCTAssertEqual(offCaps.browserAutomation, false)
        XCTAssertNil(offCaps.browserMode)
        XCTAssertNil(offCaps.browserEngine)
    }

    // MARK: - 4. Phase 1 R3 P2 Closures (P2-2 & P2-3)

    func testP2_2CardExpiryMonthAndYearRedaction() {
        // 1. ReadOnlyWebViewFallback JS script includes cc-exp-month & cc-exp-year
        XCTAssertTrue(ReadOnlyWebViewFallback.snapshotExtractionScript.contains("cc-exp-month"))
        XCTAssertTrue(ReadOnlyWebViewFallback.snapshotExtractionScript.contains("cc-exp-year"))

        // 2. BrowserAXSnapshotBuilder redacts both cc-exp-month and cc-exp-year
        let axTree: JSONValue = .object([
            "nodes": .array([
                .object([
                    "nodeId": .string("m1"),
                    "backendDOMNodeId": .int(201),
                    "role": .object(["value": .string("textbox")]),
                    "name": .object(["value": .string("Exp Month")]),
                    "value": .object(["value": .string("09")]),
                    "properties": .array([
                        .object([
                            "name": .string("autocomplete"),
                            "value": .object(["value": .string("cc-exp-month")]),
                        ]),
                    ]),
                ]),
                .object([
                    "nodeId": .string("y1"),
                    "backendDOMNodeId": .int(202),
                    "role": .object(["value": .string("textbox")]),
                    "name": .object(["value": .string("Exp Year")]),
                    "value": .object(["value": .string("2029")]),
                    "properties": .array([
                        .object([
                            "name": .string("autocomplete"),
                            "value": .object(["value": .string("cc-exp-year")]),
                        ]),
                    ]),
                ]),
            ]),
        ])
        let nodes = BrowserAXSnapshotBuilder.parseCDPAXTree(axTree)
        XCTAssertTrue(nodes.allSatisfy(\.isProtected))
        let built = BrowserAXSnapshotBuilder.build(nodes: nodes)
        XCTAssertFalse(built.tree.contains("09"))
        XCTAssertFalse(built.tree.contains("2029"))
        XCTAssertTrue(built.tree.contains("[redacted]"))
    }

    func testP2_3CDPPipeBoundedEventTaskConcurrencyAndZipEOCDCountCheck() async throws {
        // Part A: CDPPipeConnection bounded async event task concurrency
        let transport = BurstMockCDPTransport()
        let maxConcurrency = 4
        let conn = CDPPipeConnection(
            transport: transport,
            autoDismissDialogs: false,
            maxConcurrentEventTasks: maxConcurrency,
            maxPendingEventTasks: 64
        )
        let tracker = OSAllocatedUnfairLock(initialState: (active: 0, peak: 0, completed: 0))
        _ = await conn.addEventHandler { _ in
            tracker.withLock { state in
                state.active += 1
                if state.active > state.peak { state.peak = state.active }
            }
            try? await Task.sleep(nanoseconds: 25_000_000)
            tracker.withLock { state in
                state.active -= 1
                state.completed += 1
            }
        }
        await conn.start()

        let burstCount = 24
        for i in 0..<burstCount {
            let payload = try JSONSerialization.data(withJSONObject: [
                "method": "Test.burstEvent",
                "params": ["index": i],
            ])
            transport.enqueue(CDPFraming.encodeFrame(payload))
        }

        // Wait up to 2s for all queued events to finish
        for _ in 0..<80 {
            let done = tracker.withLock { $0.completed }
            if done >= burstCount { break }
            try await Task.sleep(nanoseconds: 25_000_000)
        }
        let metrics = tracker.withLock { $0 }
        XCTAssertEqual(metrics.completed, burstCount, "All queued events within pending bound must complete")
        XCTAssertLessThanOrEqual(metrics.peak, maxConcurrency, "Concurrent event tasks must never exceed cap \(maxConcurrency)")
        XCTAssertGreaterThanOrEqual(metrics.peak, 2, "Events should still process concurrently up to the cap")
        await conn.close()

        // Part B: ZIP EOCD entryCount == Int(totalEntries) cross-check
        func appendU16(_ d: inout Data, _ v: UInt16) {
            var le = v.littleEndian
            withUnsafeBytes(of: &le) { d.append(contentsOf: $0) }
        }
        func appendU32(_ d: inout Data, _ v: UInt32) {
            var le = v.littleEndian
            withUnsafeBytes(of: &le) { d.append(contentsOf: $0) }
        }

        let nameData = Data("safe/file.txt".utf8)
        let body = Data("ok".utf8)
        var local = Data()
        appendU32(&local, 0x04034B50)
        appendU16(&local, 20); appendU16(&local, 0); appendU16(&local, 0)
        appendU16(&local, 0); appendU16(&local, 0); appendU32(&local, 0)
        appendU32(&local, UInt32(body.count)); appendU32(&local, UInt32(body.count))
        appendU16(&local, UInt16(nameData.count)); appendU16(&local, 0)
        local.append(nameData)
        local.append(body)

        let cdOffset = UInt32(local.count)
        var cd = Data()
        appendU32(&cd, 0x02014B50)
        appendU16(&cd, (3 << 8) | 20); appendU16(&cd, 20)
        appendU16(&cd, 0); appendU16(&cd, 0)
        appendU16(&cd, 0); appendU16(&cd, 0); appendU32(&cd, 0)
        appendU32(&cd, UInt32(body.count)); appendU32(&cd, UInt32(body.count))
        appendU16(&cd, UInt16(nameData.count)); appendU16(&cd, 0); appendU16(&cd, 0)
        appendU16(&cd, 0); appendU16(&cd, 0)
        appendU32(&cd, UInt32(0o100644) << 16)
        appendU32(&cd, 0)
        cd.append(nameData)

        // Claim 2 totalEntries in EOCD while Central Directory only contains 1 entry
        var eocdMismatch = Data()
        appendU32(&eocdMismatch, 0x06054B50)
        appendU16(&eocdMismatch, 0); appendU16(&eocdMismatch, 0)
        appendU16(&eocdMismatch, 2); appendU16(&eocdMismatch, 2)
        appendU32(&eocdMismatch, UInt32(cd.count))
        appendU32(&eocdMismatch, cdOffset)
        appendU16(&eocdMismatch, 0)

        let tmpDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-v44-p2-eocd-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: tmpDir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tmpDir) }

        let badCountZip = tmpDir.appendingPathComponent("eocd-count-mismatch.zip")
        try (local + cd + eocdMismatch).write(to: badCountZip)
        XCTAssertThrowsError(try BrowserRuntimeManager.validateZipArchiveForExtraction(archiveURL: badCountZip)) { err in
            let nsErr = err as NSError
            XCTAssertEqual(nsErr.code, -14, "Expected EOCD entry count mismatch error code -14, got \(nsErr.code)")
        }
    }

    // MARK: - 5. Extension Bundle Export & 3-Way L10n / Zero-Jargon Audit

    @MainActor
    func testExtensionBundleExportStripsTestsAndBundledResourceExists() throws {
        let tmpOut = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-v44-p2-export-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: tmpOut, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tmpOut) }

        // Test app bundle resource directly when hosted inside Fairy.app
        let controller = MV3ExtensionRelayController()
        let bundled = controller.resolveBundledExtensionDirectory()
        XCTAssertNotNil(bundled, "Fairy.app must bundle FairyBrowserExtension/manifest.json")

        let exported = try controller.exportExtensionBundle(to: tmpOut)
        XCTAssertTrue(FileManager.default.fileExists(atPath: exported.appendingPathComponent("manifest.json").path))
        XCTAssertTrue(FileManager.default.fileExists(atPath: exported.appendingPathComponent("background.js").path))
        XCTAssertTrue(FileManager.default.fileExists(atPath: exported.appendingPathComponent("popup.html").path))
        XCTAssertFalse(
            FileManager.default.fileExists(atPath: exported.appendingPathComponent("tests").path),
            "Exported extension bundle must never include tests/"
        )
    }

    func testPhase2L10nZeroJargonAndNoHanInEnglish() {
        let phase2Keys = [
            "browser.settings.toggle",
            "browser.settings.footer",
            "browser.settings.footer.extension",
            "browser.settings.pill.connected",
            "browser.settings.pill.waiting",
            "browser.settings.mode_label",
            "browser.settings.mode.isolated",
            "browser.settings.mode.extension",
            "browser.settings.extension.guide_title",
            "browser.settings.extension.step1_title",
            "browser.settings.extension.step1_hint",
            "browser.settings.extension.export_action",
            "browser.settings.extension.exported_notice",
            "browser.settings.extension.step2_title",
            "browser.settings.extension.step2_hint",
            "browser.settings.extension.step3_title",
            "browser.settings.extension.status_connected",
            "browser.settings.extension.status_waiting",
            "browser.settings.extension.disconnect",
            "browser.settings.extension.relay_error",
            "browser.settings.extension.refresh_error",
            "browser.settings.extension.retry_action",
            "browser.settings.extension.bundle_missing",
            "error.code.extension_not_connected",
            "common.copy",
            "common.copied",
        ]
        let forbiddenPatterns = [
            "\\bcdp\\b",
            "\\bwebsocket\\b",
            "\\btoken\\b",
            "\\bhmac\\b",
            "\\bport\\b",
            "127\\.0\\.0\\.1",
            "\\bmv3\\b",
            "\\bloopback\\b",
        ]

        for key in phase2Keys {
            let zh = FairyL10nCatalog.lookup(key, bundleCode: "zh-Hans")
            let en = FairyL10nCatalog.lookup(key, bundleCode: "en")
            XCTAssertNotNil(zh, "Missing zh-Hans L10n key: \(key)")
            XCTAssertNotNil(en, "Missing en L10n key: \(key)")
            if let en {
                XCTAssertFalse(FairyL10n.containsHan(en), "English copy must contain 0 Han characters: \(key) = \(en)")
                for pattern in forbiddenPatterns {
                    XCTAssertNil(
                        en.range(of: pattern, options: [.regularExpression, .caseInsensitive]),
                        "Forbidden technical jargon '\(pattern)' in EN key \(key): \(en)"
                    )
                }
            }
            if let zh {
                for pattern in forbiddenPatterns {
                    XCTAssertNil(
                        zh.range(of: pattern, options: [.regularExpression, .caseInsensitive]),
                        "Forbidden technical jargon '\(pattern)' in ZH key \(key): \(zh)"
                    )
                }
            }
        }
    }

    // MARK: - 6. @2x Retina Visual Proofs (Strict Env-Var Isolation + 100% Full-Pixel Zero System-Blue Scan)

    @MainActor
    func testGenerateV44Phase2VisualProofPNGs() async throws {
        let env = ProcessInfo.processInfo.environment
        let explicitOutputDir = env["TEST_RUNNER_FAIRY_V44_P2_VISUAL_PROOF_DIR"]
            ?? env["FAIRY_V44_P2_VISUAL_PROOF_DIR"]
        let trimmedOutputDir = explicitOutputDir?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let usingTempFallback = trimmedOutputDir.isEmpty

        let outputDir: URL
        if usingTempFallback {
            outputDir = FileManager.default.temporaryDirectory
                .appendingPathComponent("fairy-v44-p2-visual-proof-\(UUID().uuidString)", isDirectory: true)
        } else {
            outputDir = URL(fileURLWithPath: trimmedOutputDir, isDirectory: true)
        }
        defer {
            if usingTempFallback {
                try? FileManager.default.removeItem(at: outputDir)
            }
        }

        let (zhSession, zhDefaults, zhSuite) = try await makeSession(language: .zhCN)
        let (enSession, enDefaults, enSuite) = try await makeSession(language: .en)
        defer {
            zhDefaults.removePersistentDomain(forName: zhSuite)
            enDefaults.removePersistentDomain(forName: enSuite)
        }

        let tmpRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-v44-p2-ui-rt-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tmpRoot) }

        let readyProbe = FakeRuntimeProbe(
            systemBrowser: DetectedSystemBrowser(
                displayName: "Google Chrome",
                executablePath: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
            ),
            managedBrowser: nil
        )
        let runtimeMgr = BrowserRuntimeManager(appSupportRoot: tmpRoot, probe: readyProbe)

        let sampleSecret = Data((0..<32).map { UInt8($0 + 17) })
        let samplePairingCode = MV3PairingCodeCodec.encode(port: 51842, secret: sampleSecret)

        // 01: Extension Waiting (ZH Light)
        let store1 = LocalPermissionsStore(defaults: zhDefaults)
        store1.setAllowBrowserAutomation(true)
        store1.setBrowserControlMode(.dailyBrowserExtension)
        let relayWaiting = MV3ExtensionRelayController()
        relayWaiting.pinStateForTesting(status: .waiting, pairingCode: samplePairingCode)

        let extSize = NSSize(width: 580, height: 470)
        let rep01 = try renderOffscreenView(
            PermissionsBrowserSectionPreviewView(
                session: zhSession,
                store: store1,
                browserRuntimeManager: runtimeMgr,
                mv3RelayController: relayWaiting,
                onExportExtension: {}
            ),
            size: extSize,
            dark: false,
            saveTo: outputDir.appendingPathComponent("01_mac_settings_extension_waiting_zh_light.png")
        )
        XCTAssertEqual(rep01.pixelsWide, Int(extSize.width) * 2)
        XCTAssertEqual(rep01.pixelsHigh, Int(extSize.height) * 2)
        XCTAssertEqual(countSystemBluePixelsFullScan(in: rep01), 0, "01 ZH Light waiting must have 0 system-blue pixels")

        // 02: Extension Connected (ZH Dark)
        let relayConnected = MV3ExtensionRelayController()
        relayConnected.pinStateForTesting(
            status: .connected(browserName: "Google Chrome", extensionID: String(repeating: "a", count: 32), managedTabCount: 2),
            pairingCode: samplePairingCode
        )
        let rep02 = try renderOffscreenView(
            PermissionsBrowserSectionPreviewView(
                session: zhSession,
                store: store1,
                browserRuntimeManager: runtimeMgr,
                mv3RelayController: relayConnected,
                onExportExtension: {}
            ),
            size: extSize,
            dark: true,
            saveTo: outputDir.appendingPathComponent("02_mac_settings_extension_connected_zh_dark.png")
        )
        XCTAssertEqual(rep02.pixelsWide, Int(extSize.width) * 2)
        XCTAssertEqual(rep02.pixelsHigh, Int(extSize.height) * 2)
        XCTAssertEqual(countSystemBluePixelsFullScan(in: rep02), 0, "02 ZH Dark connected must have 0 system-blue pixels")

        // 03: Extension Waiting (EN Light)
        let store3 = LocalPermissionsStore(defaults: enDefaults)
        store3.setAllowBrowserAutomation(true)
        store3.setBrowserControlMode(.dailyBrowserExtension)
        let rep03 = try renderOffscreenView(
            PermissionsBrowserSectionPreviewView(
                session: enSession,
                store: store3,
                browserRuntimeManager: runtimeMgr,
                mv3RelayController: relayWaiting,
                onExportExtension: {}
            ),
            size: extSize,
            dark: false,
            saveTo: outputDir.appendingPathComponent("03_mac_settings_extension_waiting_en_light.png")
        )
        XCTAssertEqual(rep03.pixelsWide, Int(extSize.width) * 2)
        XCTAssertEqual(rep03.pixelsHigh, Int(extSize.height) * 2)
        XCTAssertEqual(countSystemBluePixelsFullScan(in: rep03), 0, "03 EN Light waiting must have 0 system-blue pixels")

        // 04: Isolated Mode (ZH Light) — Phase 1 zero regression
        let store4 = LocalPermissionsStore(defaults: zhDefaults)
        store4.setAllowBrowserAutomation(true)
        store4.setBrowserControlMode(.isolatedBrowser)
        let isoSize = NSSize(width: 580, height: 270)
        let rep04 = try renderOffscreenView(
            PermissionsBrowserSectionPreviewView(
                session: zhSession,
                store: store4,
                browserRuntimeManager: runtimeMgr,
                mv3RelayController: relayWaiting,
                onExportExtension: {}
            ),
            size: isoSize,
            dark: false,
            saveTo: outputDir.appendingPathComponent("04_mac_settings_isolated_mode_zh_light.png")
        )
        XCTAssertEqual(rep04.pixelsWide, Int(isoSize.width) * 2)
        XCTAssertEqual(rep04.pixelsHigh, Int(isoSize.height) * 2)
        XCTAssertEqual(countSystemBluePixelsFullScan(in: rep04), 0, "04 ZH Light isolated must have 0 system-blue pixels")
    }

    // MARK: - 7. V4.4 Phase 2 R2 Hardening Regression Tests (P1-5..P1-10, P2-6..P2-13)

    func testV44Phase2R2_RelayServerHTTPParserPreAuthCapsAndFastFail() async throws {
        // P2-6: Strict HTTP/1.1 header parser rejects malformed, non-1.1, duplicate, and invalid key headers.
        let validRaw = "GET /relay HTTP/1.1\r\nHost: 127.0.0.1:5000\r\nOrigin: chrome-extension://aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\r\nUpgrade: websocket\r\nConnection: keep-alive, Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n"
        XCTAssertNotNil(MV3RelayServer.parseHTTPHeaderBlockForTesting(validRaw))

        let badRawRequests = [
            "GET /relay HTTP/1.0\r\nHost: 127.0.0.1:5000\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n",
            "GET /relay HTTP/1.1\r\nMalformedHeaderWithoutColon\r\nHost: 127.0.0.1:5000\r\n\r\n",
            "GET /relay HTTP/1.1\r\nBad Header: value\r\nHost: 127.0.0.1:5000\r\n\r\n",
            "GET /relay HTTP/1.1\r\nHost: 127.0.0.1:5000\r\nHost: 127.0.0.1:5000\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n",
            "GET /relay HTTP/1.1\r\nHost: 127.0.0.1:5000\r\nOrigin: chrome-extension://aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\r\nOrigin: chrome-extension://bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n",
        ]
        for raw in badRawRequests {
            XCTAssertNil(MV3RelayServer.parseHTTPHeaderBlockForTesting(raw), "Expected HTTP parser rejection for: \(raw)")
        }

        // P1-10: refreshPairingCode() throws .notRunning when relay server is stopped
        let stoppedServer = MV3RelayServer()
        do {
            _ = try await stoppedServer.refreshPairingCode()
            XCTFail("Expected refreshPairingCode() to throw .notRunning when stopped")
        } catch let err as MV3RelayError {
            XCTAssertEqual(err, .notRunning)
        }

        // P1-5: Pre-auth rejects fragmented frame (FIN=0), rejects >16KiB payload, caps concurrency at 8, and cleans up on stop()
        let server = MV3RelayServer(authTimeoutSeconds: 1.5, fetchCheckHandler: { _, _ in true })
        let code = try await server.start()
        let decoded = try XCTUnwrap(MV3PairingCodeCodec.decode(code))
        let port = decoded.port
        let validHost = "127.0.0.1:\(port)"
        let extA = "abcdefghijklmnopabcdefghijklmnop"
        let validOrigin = "chrome-extension://\(extA)"

        // (a) Fragmented pre-auth frame rejected immediately
        do {
            let c = try RawLoopbackWSClient(port: port)
            defer { c.close() }
            let resp = try c.sendHTTPHandshake(host: validHost, origin: validOrigin)
            XCTAssertTrue(resp.hasPrefix("HTTP/1.1 101"))
            _ = try c.readJSON()
            try c.sendMaskedFrame(opcode: 0x1, payload: Data("{\"type\":\"auth_response\"".utf8), fin: false)
            XCTAssertTrue(c.waitForDisconnect(), "Pre-auth fragmented frame must disconnect immediately")
        }

        // (b) >16KiB pre-auth payload rejected immediately
        do {
            let c = try RawLoopbackWSClient(port: port)
            defer { c.close() }
            let resp = try c.sendHTTPHandshake(host: validHost, origin: validOrigin)
            XCTAssertTrue(resp.hasPrefix("HTTP/1.1 101"))
            _ = try c.readJSON()
            try c.sendMaskedFrame(opcode: 0x1, payload: Data(repeating: 0x41, count: MV3RelayServer.maxPreAuthPayloadBytes + 64))
            XCTAssertTrue(c.waitForDisconnect(), "Pre-auth >16KiB frame must disconnect immediately")
        }

        // (c) Bad Connection header (substring trap "not-upgrade") and invalid 8-byte Sec-WebSocket-Key rejected with 400
        do {
            let c = try RawLoopbackWSClient(port: port)
            defer { c.close() }
            let badConnReq = "GET /relay HTTP/1.1\r\nHost: \(validHost)\r\nOrigin: \(validOrigin)\r\nUpgrade: websocket\r\nConnection: not-upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n"
            try c.sendRaw(Data(badConnReq.utf8))
            XCTAssertTrue(c.waitForDisconnect())
        }
        do {
            let c = try RawLoopbackWSClient(port: port)
            defer { c.close() }
            let badKeyReq = "GET /relay HTTP/1.1\r\nHost: \(validHost)\r\nOrigin: \(validOrigin)\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: c2hvcnRrZXk=\r\nSec-WebSocket-Version: 13\r\n\r\n"
            try c.sendRaw(Data(badKeyReq.utf8))
            XCTAssertTrue(c.waitForDisconnect())
        }

        // (d) Park 8 pre-auth sockets, verify 9th is rejected immediately, then stop() wakes and closes all promptly
        var parked: [RawLoopbackWSClient] = []
        defer { parked.forEach { $0.close() } }
        for _ in 0..<8 {
            let c = try RawLoopbackWSClient(port: port)
            let resp = try c.sendHTTPHandshake(host: validHost, origin: validOrigin)
            XCTAssertTrue(resp.hasPrefix("HTTP/1.1 101"))
            _ = try c.readJSON()
            parked.append(c)
        }
        let overflowClient = try RawLoopbackWSClient(port: port)
        defer { overflowClient.close() }
        let overflowResp = try? overflowClient.sendHTTPHandshake(host: validHost, origin: validOrigin)
        XCTAssertTrue(overflowResp == nil || overflowResp?.isEmpty == true || overflowResp?.hasPrefix("HTTP/1.1 101") == false)

        let stopStart = Date()
        await server.stop()
        XCTAssertLessThan(Date().timeIntervalSince(stopStart), 1.0, "stop() must promptly close all parked pre-auth sockets")

        // P2-7: Saturated fetch_check queue immediately replies allow:false
        let blockedServer = MV3RelayServer(authTimeoutSeconds: 2.0, fetchCheckHandler: { _, _ in
            try? await Task.sleep(nanoseconds: 1_500_000_000)
            return true
        })
        let code2 = try await blockedServer.start()
        defer {
            Task { await blockedServer.stop() }
        }
        let dec2 = try XCTUnwrap(MV3PairingCodeCodec.decode(code2))
        let client2 = try RawLoopbackWSClient(port: dec2.port)
        defer { client2.close() }
        let up2 = try client2.sendHTTPHandshake(host: "127.0.0.1:\(dec2.port)", origin: validOrigin)
        XCTAssertTrue(up2.hasPrefix("HTTP/1.1 101"))
        let ch2 = try XCTUnwrap(try client2.readJSON())
        let nonce2 = try XCTUnwrap(ch2["nonce"] as? String)
        let sig2 = MV3PairingCodeCodec.computeAuthHMAC(secret: dec2.secret, nonce: nonce2, extensionID: extA)
        try client2.sendJSON(["type": "auth_response", "extension_id": extA, "browser_name": "Chrome", "version": "1.0.0", "hmac": sig2])
        let ok2 = try XCTUnwrap(try client2.readJSON())
        XCTAssertEqual(ok2["type"] as? String, "auth_ok")

        // Fill all 16 in-flight + 256 queued slots (= 272) + 8 overflow that must fail fast with allow:false
        for i in 0..<280 {
            try client2.sendJSON([
                "type": "fetch_check",
                "check_id": "sat-\(i)",
                "url": "https://example.com/\(i)",
                "resource_type": "Document",
            ])
        }
        let fastFail = try XCTUnwrap(try client2.readJSON())
        XCTAssertEqual(fastFail["type"] as? String, "fetch_decision")
        XCTAssertEqual(fastFail["allow"] as? Bool, false)
        await blockedServer.stop()
    }

    @MainActor
    func testV44Phase2R2_BackendSecurityCacheEvictionCDPPriorityAndControllerLifecycle() async throws {
        // P1-8, P2-8, P2-9: MV3RelayBackend select protection, empty frameTree fail-closed, browser_back file:// block, TAB_NOT_MANAGED eviction
        let emptyFrameTreeLock = OSAllocatedUnfairLock<Bool>(initialState: false)
        let badHistoryURLLock = OSAllocatedUnfairLock<Bool>(initialState: false)
        let forceTabNotManagedLock = OSAllocatedUnfairLock<Bool>(initialState: false)

        let transport = MockMV3RelayTransport(connected: true) { method, params in
            switch method {
            case "tabs.list":
                return .object(["tabs": .array([.object(["tab_id": .string("tab-1"), "url": .string("https://example.com/form"), "title": .string("Form"), "active": .bool(true)])])])
            case "tabs.create":
                return .object(["tab_id": .string("tab-1"), "url": .string("https://example.com/form"), "title": .string("Form")])
            case "cdp.send":
                if forceTabNotManagedLock.withLock({ $0 }) {
                    throw MV3RelayError.rpcError(code: "TAB_NOT_MANAGED", message: "tab moved out")
                }
                let cdpMethod = params["method"]?.stringValue ?? ""
                switch cdpMethod {
                case "Page.getFrameTree":
                    if emptyFrameTreeLock.withLock({ $0 }) {
                        return .object(["frameTree": .object(["frame": .object(["url": .string("")])])])
                    }
                    return .object(["frameTree": .object(["frame": .object(["url": .string("https://example.com/form")])])])
                case "Page.getNavigationHistory":
                    let prevURL = badHistoryURLLock.withLock({ $0 }) ? "file:///etc/passwd" : "https://example.com/prev"
                    return .object([
                        "currentIndex": .int(1),
                        "entries": .array([
                            .object(["id": .int(1), "url": .string(prevURL)]),
                            .object(["id": .int(2), "url": .string("https://example.com/form")]),
                        ]),
                    ])
                case "Accessibility.getFullAXTree":
                    return .object([
                        "nodes": .array([
                            .object([
                                "nodeId": .string("sel1"),
                                "backendDOMNodeId": .int(301),
                                "role": .object(["value": .string("combobox")]),
                                "name": .object(["value": .string("Expiry Month")]),
                                "properties": .array([
                                    .object(["name": .string("autocomplete"), "value": .object(["value": .string("cc-exp-month")])]),
                                ]),
                            ]),
                            .object([
                                "nodeId": .string("up1"),
                                "backendDOMNodeId": .int(302),
                                "role": .object(["value": .string("button")]),
                                "name": .object(["value": .string("Upload")]),
                            ]),
                        ]),
                    ])
                default:
                    return .object([:])
                }
            default:
                return .object([:])
            }
        }

        let backend = MV3RelayBackend(
            transport: transport,
            dnsResolver: { host in host == "example.com" ? ["93.184.216.34"] : ["127.0.0.1"] }
        )

        let tmpRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-v44-r2-backend-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: tmpRoot, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tmpRoot) }
        let sampleFile = tmpRoot.appendingPathComponent("doc.txt")
        try Data("hello".utf8).write(to: sampleFile)

        let policy = LocalToolsRuntimePolicy(
            permissionMode: .tiered,
            authorizedDirs: [tmpRoot.path],
            allowBrowserAutomation: true,
            browserEngine: BrowserEngineID.mv3Extension,
            browserMode: BrowserModeID.userExtension,
            browserRuntimeInstalled: true
        )

        // Capture AX snapshot (e1 = protected cc-exp-month <select>, e2 = upload button)
        let snap = await backend.execute(
            WSToolInvokePayload(callID: "r2-snap", toolName: "browser_snapshot", arguments: .object(["session_epoch": .int(1)])),
            policy: policy
        )
        XCTAssertTrue(snap.ok)

        // P2-8: browser_select on protected cc-exp-month element must return sensitive_input_requires_human
        let selProtected = await backend.execute(
            WSToolInvokePayload(callID: "r2-sel", toolName: "browser_select", arguments: .object(["ref": .string("e1"), "value": .string("08"), "session_epoch": .int(1)])),
            policy: policy
        )
        XCTAssertFalse(selProtected.ok)
        XCTAssertEqual(selProtected.errorCode, "sensitive_input_requires_human")

        // P2-9(a): browser_upload_file fails closed when Page.getFrameTree returns empty URL
        emptyFrameTreeLock.withLock { $0 = true }
        let upEmpty = await backend.execute(
            WSToolInvokePayload(
                callID: "r2-up-empty",
                toolName: "browser_upload_file",
                arguments: .object([
                    "ref": .string("e2"),
                    "files": .array([.string(sampleFile.path)]),
                    "site_origin": .string("https://example.com"),
                    "session_epoch": .int(1),
                ])
            ),
            policy: policy
        )
        XCTAssertFalse(upEmpty.ok)
        XCTAssertEqual(upEmpty.errorCode, "origin_mismatch")
        emptyFrameTreeLock.withLock { $0 = false }

        // P2-9(b): browser_back blocks file:// history entry via SSRF guard
        badHistoryURLLock.withLock { $0 = true }
        let backBlocked = await backend.execute(
            WSToolInvokePayload(callID: "r2-back-file", toolName: "browser_back", arguments: .object(["session_epoch": .int(1)])),
            policy: policy
        )
        XCTAssertFalse(backBlocked.ok)
        XCTAssertEqual(backBlocked.errorCode, "forbidden_scheme")
        badHistoryURLLock.withLock { $0 = false }

        // P1-8: TAB_NOT_MANAGED evicts activeTabID cache & handleTabGroupRemoved clears all cached state
        let stateBefore = await backend.currentSessionState()
        XCTAssertEqual(stateBefore.tabID, "tab-1")
        forceTabNotManagedLock.withLock { $0 = true }
        _ = await backend.execute(
            WSToolInvokePayload(callID: "r2-not-managed", toolName: "browser_snapshot", arguments: .object(["session_epoch": .int(1)])),
            policy: policy
        )
        let stateAfterEvict = await backend.currentSessionState()
        XCTAssertEqual(stateAfterEvict.tabID, "", "TAB_NOT_MANAGED must evict cached activeTabID")
        forceTabNotManagedLock.withLock { $0 = false }
        await backend.handleTabGroupRemoved()
        let stateAfterGroupRemove = await backend.currentSessionState()
        XCTAssertEqual(stateAfterGroupRemove.tabID, "")

        // P1-9: ToolDispatcher.handleBrowserQRRequest returns extension_not_connected when disconnected in user_extension mode
        let isolatedStub = StubIsolatedBackend()
        let disconnectedExtPolicy = LocalToolsRuntimePolicy(
            permissionMode: .tiered,
            authorizedDirs: [],
            allowBrowserAutomation: false,
            browserEngine: BrowserEngineID.mv3Extension,
            browserMode: BrowserModeID.userExtension,
            browserRuntimeInstalled: false
        )
        let qrDispatcher = ToolDispatcher(
            policyProvider: { disconnectedExtPolicy },
            browserBackend: isolatedStub,
            extensionBrowserBackend: backend
        )
        let qrResp = await qrDispatcher.handleBrowserQRRequest(
            WSBrowserQRRequestPayload(requestID: "qr-r2-1", handoffID: "bh-1", tabID: nil, timeoutMs: 3000)
        )
        XCTAssertFalse(qrResp.ok)
        XCTAssertEqual(qrResp.errorCode, "extension_not_connected")

        // P2-10: CDPPipeConnection prioritizes critical events under storm of non-critical events
        let burstTransport = BurstMockCDPTransport()
        let pipeConn = CDPPipeConnection(
            transport: burstTransport,
            autoDismissDialogs: false,
            maxConcurrentEventTasks: 1,
            maxPendingEventTasks: 4
        )
        let criticalDelivered = OSAllocatedUnfairLock<Int>(initialState: 0)
        _ = await pipeConn.addEventHandler { event in
            if event.method == "Fetch.requestPaused" || event.method == "Target.attachedToTarget" {
                criticalDelivered.withLock { $0 += 1 }
            }
            try? await Task.sleep(nanoseconds: 15_000_000)
        }
        await pipeConn.start()
        for i in 0..<20 {
            let noise = try JSONSerialization.data(withJSONObject: ["method": "Network.dataReceived", "params": ["i": i]])
            burstTransport.enqueue(CDPFraming.encodeFrame(noise))
        }
        let crit1 = try JSONSerialization.data(withJSONObject: ["method": "Fetch.requestPaused", "params": ["requestId": "r1"]])
        let crit2 = try JSONSerialization.data(withJSONObject: ["method": "Target.attachedToTarget", "params": ["sessionId": "s1"]])
        burstTransport.enqueue(CDPFraming.encodeFrame(crit1))
        burstTransport.enqueue(CDPFraming.encodeFrame(crit2))
        for _ in 0..<60 {
            if criticalDelivered.withLock({ $0 }) >= 2 { break }
            try await Task.sleep(nanoseconds: 20_000_000)
        }
        XCTAssertEqual(criticalDelivered.withLock({ $0 }), 2, "Critical CDP events must not be evicted by non-critical event storm")
        await pipeConn.close()

        // P2-12: exportExtensionBundleAsync atomically replaces existing folder and throws localized l10nKey when absent
        let exportDest = tmpRoot.appendingPathComponent("exports", isDirectory: true)
        let existingDir = exportDest.appendingPathComponent("FairyBrowserExtension", isDirectory: true)
        try FileManager.default.createDirectory(at: existingDir, withIntermediateDirectories: true)
        try Data("stale".utf8).write(to: existingDir.appendingPathComponent("stale.txt"))

        let ctrl = MV3ExtensionRelayController()
        let exportedAsync = try await ctrl.exportExtensionBundleAsync(to: exportDest)
        XCTAssertTrue(FileManager.default.fileExists(atPath: exportedAsync.appendingPathComponent("manifest.json").path))
        XCTAssertFalse(FileManager.default.fileExists(atPath: exportedAsync.appendingPathComponent("stale.txt").path))

        let missingCtrl = MV3ExtensionRelayController(
            bundledExtensionSourceProvider: { tmpRoot.appendingPathComponent("does-not-exist") },
            allowMainBundleFallback: false
        )
        XCTAssertNil(missingCtrl.resolveBundledExtensionDirectory())
        do {
            _ = try await missingCtrl.exportExtensionBundleAsync(to: exportDest)
            XCTFail("Expected missing bundle error")
        } catch {
            let nsErr = error as NSError
            XCTAssertEqual(nsErr.userInfo["l10nKey"] as? String, "browser.settings.extension.bundle_missing")
        }

        // P1-10: Serialized lifecycle start -> stop -> refresh error + UI error banner has 0 system-blue pixels
        let lifeCtrl = MV3ExtensionRelayController()
        lifeCtrl.ensureRelayRunning()
        lifeCtrl.stopRelay()
        await lifeCtrl.waitForPendingLifecycleTransitions()
        XCTAssertEqual(lifeCtrl.status, .stopped)
        XCTAssertEqual(lifeCtrl.pairingCode, "")

        lifeCtrl.refreshPairingCode()
        await lifeCtrl.waitForPendingLifecycleTransitions()
        XCTAssertEqual(lifeCtrl.lastErrorMessage, "browser.settings.extension.refresh_error")

        let (zhSession, zhDefaults, zhSuite) = try await makeSession(language: .zhCN)
        defer { zhDefaults.removePersistentDomain(forName: zhSuite) }
        let errStore = LocalPermissionsStore(defaults: zhDefaults)
        errStore.setAllowBrowserAutomation(true)
        errStore.setBrowserControlMode(.dailyBrowserExtension)
        let errRelay = MV3ExtensionRelayController()
        errRelay.pinStateForTesting(
            status: .stopped,
            pairingCode: "",
            lastErrorMessage: "browser.settings.extension.relay_error"
        )
        let errRuntime = BrowserRuntimeManager(appSupportRoot: tmpRoot, probe: FakeRuntimeProbe(systemBrowser: nil, managedBrowser: nil))
        let errRep = try renderOffscreenView(
            PermissionsBrowserSectionPreviewView(
                session: zhSession,
                store: errStore,
                browserRuntimeManager: errRuntime,
                mv3RelayController: errRelay,
                onExportExtension: {}
            ),
            size: NSSize(width: 580, height: 520),
            dark: false,
            saveTo: tmpRoot.appendingPathComponent("r2_relay_error_banner_check.png")
        )
        XCTAssertEqual(countSystemBluePixelsFullScan(in: errRep), 0, "Section 5 relay error + retry view must have 0 system-blue pixels")
    }

    // MARK: - 8. V4.4 Phase 2 R3 Closure Regression Tests (R2-P1-3, R2-P2-3, R2-P2-4, R2-P2-5, R2-P2-7)

    func testV44Phase2R3_OwnedSocketFDBorrowCountNoDoubleOrPrematureClose() {
        // 1. Deterministic barrier test: borrower releases while requestShutdown() is mid-shutdown;
        //    closeImpl must NOT execute until shutdownImpl finishes and calls release(), and must run strictly once.
        let shutdownEntered = DispatchSemaphore(value: 0)
        let allowShutdownFinish = DispatchSemaphore(value: 0)
        let metrics = OSAllocatedUnfairLock(initialState: (shutdownActive: false, closeCount: 0, prematureClose: false))

        let owned = OwnedSocketFD(
            fd: 777,
            shutdownImpl: { _ in
                metrics.withLock { $0.shutdownActive = true }
                shutdownEntered.signal()
                _ = allowShutdownFinish.wait(timeout: .now() + 2.0)
                metrics.withLock { $0.shutdownActive = false }
                return 0
            },
            closeImpl: { _ in
                metrics.withLock { state in
                    if state.shutdownActive {
                        state.prematureClose = true
                    }
                    state.closeCount += 1
                }
                return 0
            }
        )

        let borrowed = owned.acquire()
        XCTAssertEqual(borrowed, 777)

        let shutdownThread = DispatchQueue(label: "test.ownedfd.shutdown")
        let shutdownDone = DispatchSemaphore(value: 0)
        shutdownThread.async {
            owned.requestShutdown()
            shutdownDone.signal()
        }

        XCTAssertEqual(shutdownEntered.wait(timeout: .now() + 2.0), .success)
        // Release active user while shutdownImpl is blocked -> must NOT close prematurely!
        owned.release()
        XCTAssertEqual(metrics.withLock { $0.closeCount }, 0, "FD must not close while requestShutdown() still holds its borrow")
        XCTAssertNil(owned.acquire(), "New acquire() after requestShutdown() must return nil")

        allowShutdownFinish.signal()
        XCTAssertEqual(shutdownDone.wait(timeout: .now() + 2.0), .success)
        let snapshot = metrics.withLock { $0 }
        XCTAssertEqual(snapshot.closeCount, 1, "FD must close strictly once")
        XCTAssertFalse(snapshot.prematureClose, "FD must never close while shutdown syscall is still in-flight")

        // Repeated requestShutdown() must never double-close
        owned.requestShutdown()
        XCTAssertEqual(metrics.withLock { $0.closeCount }, 1)

        // 2. High-concurrency stress across 40 iterations: zero double-close, zero premature close
        for iter in 0..<40 {
            let stressState = OSAllocatedUnfairLock(initialState: (activeInFlight: 0, closeCount: 0, prematureClose: false))
            let stressFD = OwnedSocketFD(
                fd: Int32(1000 + iter),
                shutdownImpl: { _ in
                    stressState.withLock { $0.activeInFlight += 1 }
                    usleep(50)
                    stressState.withLock { $0.activeInFlight -= 1 }
                    return 0
                },
                closeImpl: { _ in
                    stressState.withLock { s in
                        if s.activeInFlight > 0 { s.prematureClose = true }
                        s.closeCount += 1
                    }
                    return 0
                }
            )
            let group = DispatchGroup()
            let q = DispatchQueue(label: "test.ownedfd.stress.\(iter)", attributes: .concurrent)
            for _ in 0..<8 {
                group.enter()
                q.async {
                    for _ in 0..<4 {
                        if stressFD.acquire() != nil {
                            stressState.withLock { $0.activeInFlight += 1 }
                            usleep(20)
                            stressState.withLock { $0.activeInFlight -= 1 }
                            stressFD.release()
                        }
                    }
                    group.leave()
                }
            }
            for _ in 0..<8 {
                group.enter()
                q.async {
                    stressFD.requestShutdown()
                    group.leave()
                }
            }
            XCTAssertEqual(group.wait(timeout: .now() + 5.0), .success)
            let res = stressState.withLock { $0 }
            XCTAssertEqual(res.closeCount, 1, "Iteration \(iter): FD must close strictly once under concurrent shutdown/release")
            XCTAssertFalse(res.prematureClose, "Iteration \(iter): FD must never close while syscall/borrow is active")
        }
    }

    @MainActor
    func testV44Phase2R3_RevocationNotSupersededToolDispatcherOffVsDisconnectedCDPCriticalCapAndEmptyDirExport() async throws {
        // R2-P2-3: Rapid stopRelay() -> ensureRelayRunning() MUST NOT skip server.stop() and MUST rotate pairing code
        let ctrl = MV3ExtensionRelayController()
        let firstCode = try await ctrl.startRelayAndWait()
        XCTAssertFalse(firstCode.isEmpty)

        // Rapid OFF -> ON without awaiting in between
        ctrl.stopRelay()
        ctrl.ensureRelayRunning()
        await ctrl.waitForPendingLifecycleTransitions()
        let secondCode = ctrl.pairingCode
        XCTAssertFalse(secondCode.isEmpty)
        XCTAssertNotEqual(firstCode, secondCode, "Rapid OFF->ON must still execute server.stop() and rotate secret/code")

        // Rapid disconnectExtension() -> ensureRelayRunning() MUST still execute disconnectClient() and rotate code
        ctrl.disconnectExtension()
        ctrl.ensureRelayRunning()
        await ctrl.waitForPendingLifecycleTransitions()
        let thirdCode = ctrl.pairingCode
        XCTAssertFalse(thirdCode.isEmpty)
        XCTAssertNotEqual(secondCode, thirdCode, "Rapid disconnect->start must still revoke previous pairing code")
        await ctrl.stopRelayAndWait()

        // R2-P2-4: ToolDispatcher distinguishes master toggle OFF (browser_unavailable) vs ON+disconnected (extension_not_connected)
        var offCfg = LocalToolsPermissionsConfig()
        offCfg.allowBrowserAutomation = false
        offCfg.browserControlMode = .dailyBrowserExtension
        let masterOffPolicy = LocalToolsRuntimePolicy(permissionsConfig: offCfg, browserStatus: nil, isExtensionConnected: false)

        var extDisconnectedCfg = LocalToolsPermissionsConfig()
        extDisconnectedCfg.allowBrowserAutomation = true
        extDisconnectedCfg.browserControlMode = .dailyBrowserExtension
        let extDisconnectedPolicy = LocalToolsRuntimePolicy(permissionsConfig: extDisconnectedCfg, browserStatus: nil, isExtensionConnected: false)

        let offDispatcher = ToolDispatcher(policyProvider: { masterOffPolicy })
        let offQR = await offDispatcher.handleBrowserQRRequest(
            WSBrowserQRRequestPayload(requestID: "qr-off", handoffID: "bh-off", tabID: nil, timeoutMs: 2000)
        )
        XCTAssertFalse(offQR.ok)
        XCTAssertEqual(offQR.errorCode, "browser_unavailable", "Master toggle OFF must return browser_unavailable, not extension_not_connected")
        let offTool = await offDispatcher.execute(
            WSToolInvokePayload(callID: "nav-off", toolName: "browser_navigate", arguments: .object(["url": .string("https://example.com")])),
            onProgress: { _ in }
        )
        XCTAssertFalse(offTool.ok)
        XCTAssertEqual(offTool.errorCode, "browser_unavailable")

        let extDiscDispatcher = ToolDispatcher(policyProvider: { extDisconnectedPolicy })
        let extDiscQR = await extDiscDispatcher.handleBrowserQRRequest(
            WSBrowserQRRequestPayload(requestID: "qr-disc", handoffID: "bh-disc", tabID: nil, timeoutMs: 2000)
        )
        XCTAssertFalse(extDiscQR.ok)
        XCTAssertEqual(extDiscQR.errorCode, "extension_not_connected", "Master toggle ON + extension disconnected must return extension_not_connected")
        let extDiscTool = await extDiscDispatcher.execute(
            WSToolInvokePayload(callID: "nav-disc", toolName: "browser_navigate", arguments: .object(["url": .string("https://example.com")])),
            onProgress: { _ in }
        )
        XCTAssertFalse(extDiscTool.ok)
        XCTAssertEqual(extDiscTool.errorCode, "extension_not_connected")

        // R2-P2-5: CDPPipeConnection critical queue is self-contained (capped at maxPendingEventTasks, zero fallthrough to non-critical)
        let critTransport = BurstMockCDPTransport()
        let critConn = CDPPipeConnection(
            transport: critTransport,
            autoDismissDialogs: false,
            maxConcurrentEventTasks: 1,
            maxPendingEventTasks: 2
        )
        let blockFirst = OSAllocatedUnfairLock<Bool>(initialState: true)
        let handledCrit = OSAllocatedUnfairLock<Int>(initialState: 0)
        _ = await critConn.addEventHandler { _ in
            handledCrit.withLock { $0 += 1 }
            while blockFirst.withLock({ $0 }) {
                try? await Task.sleep(nanoseconds: 10_000_000)
            }
        }
        await critConn.start()
        for i in 0..<10 {
            let f = try JSONSerialization.data(withJSONObject: ["method": "Fetch.requestPaused", "params": ["requestId": "c\(i)"]])
            critTransport.enqueue(CDPFraming.encodeFrame(f))
        }
        for _ in 0..<40 {
            if await critConn.droppedCriticalEventCountForTesting >= 7 { break }
            try await Task.sleep(nanoseconds: 15_000_000)
        }
        let pendingCrit = await critConn.pendingCriticalEventCountForTesting
        let pendingLow = await critConn.pendingNonCriticalEventCountForTesting
        let droppedCrit = await critConn.droppedCriticalEventCountForTesting
        let droppedLow = await critConn.droppedNonCriticalEventCountForTesting
        XCTAssertLessThanOrEqual(pendingCrit, 2, "Critical queue must remain bounded by maxPendingEventTasks")
        XCTAssertEqual(pendingLow, 0, "Overflowing critical events must NEVER spill into non-critical queue")
        XCTAssertGreaterThan(droppedCrit, 0, "Overflowing critical events must increment critical drop counter")
        XCTAssertEqual(droppedLow, 0, "Overflowing critical events must NEVER be miscounted as non-critical drops")
        blockFirst.withLock { $0 = false }
        await critConn.close()

        // R2-P2-7: First-time export into brand-new empty directory exercises moveItem path with zero staging leftovers
        let tmpRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-v44-r3-export-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tmpRoot) }

        let emptyDest = tmpRoot.appendingPathComponent("brand-new-empty-dir", isDirectory: true)
        let exportCtrl = MV3ExtensionRelayController()
        let firstExported = try await exportCtrl.exportExtensionBundleAsync(to: emptyDest)
        XCTAssertEqual(firstExported.lastPathComponent, "FairyBrowserExtension")
        XCTAssertTrue(FileManager.default.fileExists(atPath: firstExported.appendingPathComponent("manifest.json").path))
        XCTAssertTrue(FileManager.default.fileExists(atPath: firstExported.appendingPathComponent("background.js").path))
        XCTAssertFalse(FileManager.default.fileExists(atPath: firstExported.appendingPathComponent("tests").path))
        let topEntries = try FileManager.default.contentsOfDirectory(atPath: emptyDest.path)
        XCTAssertEqual(topEntries, ["FairyBrowserExtension"], "First-time moveItem export must leave zero staging directories")

        // Unconditional bundle_missing check with allowMainBundleFallback: false (even inside Fairy.app test host)
        let noFallbackCtrl = MV3ExtensionRelayController(
            bundledExtensionSourceProvider: { tmpRoot.appendingPathComponent("absent-ext") },
            allowMainBundleFallback: false
        )
        XCTAssertNil(noFallbackCtrl.resolveBundledExtensionDirectory())
        XCTAssertThrowsError(try noFallbackCtrl.exportExtensionBundle(to: emptyDest)) { err in
            XCTAssertEqual((err as NSError).userInfo["l10nKey"] as? String, "browser.settings.extension.bundle_missing")
        }
    }
}
