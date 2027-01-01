import FairyCore
@testable import Fairy
import Foundation
import os
import XCTest

// MARK: - Deterministic Mock Transport & Token Provider

private final class MockWebSocketConnection: ClientToolsWebSocketConnection, @unchecked Sendable {
    private struct State {
        var inbound: [Result<Data, Error>] = []
        var inboundWaiters: [CheckedContinuation<Result<Data, Error>, Never>] = []
        var outbound: [Data] = []
        var outboundWaiters: [CheckedContinuation<Void, Never>] = []
        var pingCount: Int = 0
        var closed: Bool = false
        var pingHandler: (@Sendable () async throws -> Void)? = nil
        var sendHandler: (@Sendable (Data) async throws -> Void)? = nil
    }

    private let state = OSAllocatedUnfairLock(initialState: State())

    func setPingHandler(_ handler: (@Sendable () async throws -> Void)?) {
        state.withLock { $0.pingHandler = handler }
    }

    func setSendHandler(_ handler: (@Sendable (Data) async throws -> Void)?) {
        state.withLock { $0.sendHandler = handler }
    }

    func isClosed() -> Bool {
        state.withLock { $0.closed }
    }

    func pushInbound(_ data: Data) {
        let waiter: CheckedContinuation<Result<Data, Error>, Never>? = state.withLock { s in
            if !s.inboundWaiters.isEmpty {
                return s.inboundWaiters.removeFirst()
            }
            s.inbound.append(.success(data))
            return nil
        }
        waiter?.resume(returning: .success(data))
    }

    func pushInboundError(_ error: Error) {
        let waiter: CheckedContinuation<Result<Data, Error>, Never>? = state.withLock { s in
            if !s.inboundWaiters.isEmpty {
                return s.inboundWaiters.removeFirst()
            }
            s.inbound.append(.failure(error))
            return nil
        }
        waiter?.resume(returning: .failure(error))
    }

    func sentEnvelopes() -> [ClientToolsWSEnvelope] {
        let rawList = state.withLock { $0.outbound }
        return rawList.compactMap { try? ClientToolsWSEnvelope.decode(from: $0) }
    }

    func pingCount() -> Int {
        state.withLock { $0.pingCount }
    }

    func waitForOutbound(
        timeout: TimeInterval = 3.0,
        matching predicate: @escaping @Sendable ([ClientToolsWSEnvelope]) -> Bool
    ) async -> [ClientToolsWSEnvelope] {
        let deadline = Date().addingTimeInterval(timeout)
        while Date() < deadline {
            let current = sentEnvelopes()
            if predicate(current) {
                return current
            }
            try? await Task.sleep(nanoseconds: 15_000_000)
        }
        return sentEnvelopes()
    }

    func receive() async throws -> Data {
        let result: Result<Data, Error> = await withTaskCancellationHandler {
            await withCheckedContinuation { continuation in
                let immediate: Result<Data, Error>? = state.withLock { s in
                    if !s.inbound.isEmpty {
                        return s.inbound.removeFirst()
                    }
                    if s.closed {
                        return .failure(ClientToolsWebSocketError.disconnected(code: 1000, reason: "closed"))
                    }
                    s.inboundWaiters.append(continuation)
                    return nil
                }
                if let immediate {
                    continuation.resume(returning: immediate)
                }
            }
        } onCancel: {
            self.pushInboundError(CancellationError())
        }
        return try result.get()
    }

    func send(_ data: Data) async throws {
        let customHandler = state.withLock { $0.sendHandler }
        if let customHandler {
            try await customHandler(data)
        }
        let waiters: [CheckedContinuation<Void, Never>] = state.withLock { s in
            s.outbound.append(data)
            let list = s.outboundWaiters
            s.outboundWaiters.removeAll()
            return list
        }
        for w in waiters { w.resume() }
    }

    func sendPing() async throws {
        let customHandler: (@Sendable () async throws -> Void)? = state.withLock { s in
            s.pingCount += 1
            return s.pingHandler
        }
        if let customHandler {
            try await customHandler()
        }
    }

    func close(code: URLSessionWebSocketTask.CloseCode, reason: String?) async {
        let waiters: [CheckedContinuation<Result<Data, Error>, Never>] = state.withLock { s in
            s.closed = true
            let list = s.inboundWaiters
            s.inboundWaiters.removeAll()
            return list
        }
        for w in waiters {
            w.resume(returning: .failure(ClientToolsWebSocketError.disconnected(code: code.rawValue, reason: reason)))
        }
    }
}

private final class MockWebSocketFactory: ClientToolsWebSocketFactory, @unchecked Sendable {
    struct Attempt: Sendable {
        let request: URLRequest
        let maximumMessageSize: Int
    }

    private struct State {
        var attempts: [Attempt] = []
        var plannedResults: [Result<MockWebSocketConnection, Error>] = []
        var createdConnections: [MockWebSocketConnection] = []
    }

    private let state = OSAllocatedUnfairLock(initialState: State())

    func enqueueConnectSuccess(_ conn: MockWebSocketConnection = MockWebSocketConnection()) -> MockWebSocketConnection {
        state.withLock { $0.plannedResults.append(.success(conn)) }
        return conn
    }

    func enqueueConnectError(_ error: Error) {
        state.withLock { $0.plannedResults.append(.failure(error)) }
    }

    func attempts() -> [Attempt] {
        state.withLock { $0.attempts }
    }

    func waitForAttempts(count: Int, timeout: TimeInterval = 3.0) async -> [Attempt] {
        let deadline = Date().addingTimeInterval(timeout)
        while Date() < deadline {
            let list = attempts()
            if list.count >= count {
                return list
            }
            try? await Task.sleep(nanoseconds: 15_000_000)
        }
        return attempts()
    }

    func connect(
        request: URLRequest,
        maximumMessageSize: Int
    ) async throws -> any ClientToolsWebSocketConnection {
        let next: Result<MockWebSocketConnection, Error> = state.withLock { s in
            s.attempts.append(Attempt(request: request, maximumMessageSize: maximumMessageSize))
            if !s.plannedResults.isEmpty {
                let item = s.plannedResults.removeFirst()
                if case .success(let conn) = item {
                    s.createdConnections.append(conn)
                }
                return item
            }
            let fallback = MockWebSocketConnection()
            s.createdConnections.append(fallback)
            return .success(fallback)
        }
        return try next.get()
    }
}

private final class MockTokenProvider: ClientToolsTokenProvider, @unchecked Sendable {
    private struct State {
        var currentToken: String
        var refreshedToken: String
        var refreshCallCount: Int = 0
        var refreshDelayNs: UInt64 = 0
    }

    private let state: OSAllocatedUnfairLock<State>

    init(initial: String, refreshed: String, refreshDelayNs: UInt64 = 0) {
        self.state = OSAllocatedUnfairLock(
            initialState: State(
                currentToken: initial,
                refreshedToken: refreshed,
                refreshDelayNs: refreshDelayNs
            )
        )
    }

    func refreshCount() -> Int {
        state.withLock { $0.refreshCallCount }
    }

    func currentAccessToken() async throws -> String {
        state.withLock { $0.currentToken }
    }

    func refreshAccessToken() async throws -> String {
        let delay = state.withLock { $0.refreshDelayNs }
        if delay > 0 {
            try? await Task.sleep(nanoseconds: delay)
        }
        return state.withLock { s in
            s.refreshCallCount += 1
            s.currentToken = s.refreshedToken
            return s.refreshedToken
        }
    }
}

// MARK: - Tests

final class ClientToolsDaemonAndCapabilitiesTests: XCTestCase {

    // MARK: - 1. 9-Frame Codec Byte-Level Parity

    func testAllNineFrameTypesRoundTripWithGoSnakeCaseKeys() throws {
        let expectedTypes: [(ClientToolsWSMessageType, String)] = [
            (.hello, "hello"),
            (.helloAck, "hello_ack"),
            (.capabilitiesUpdate, "capabilities_update"),
            (.heartbeat, "heartbeat"),
            (.heartbeatAck, "heartbeat_ack"),
            (.toolInvoke, "tool_invoke"),
            (.toolProgress, "tool_progress"),
            (.toolResult, "tool_result"),
            (.toolCancel, "tool_cancel"),
        ]

        for (msgType, wire) in expectedTypes {
            XCTAssertEqual(msgType.rawValue, wire)
            let data = try ClientToolsWSEnvelope.encode(
                type: msgType,
                callID: "call-1",
                payload: ["probe": "ok"]
            )
            let decoded = try ClientToolsWSEnvelope.decode(from: data)
            XCTAssertEqual(decoded.type, msgType)
            XCTAssertEqual(decoded.callID, "call-1")
        }

        // Verify unknown server fields in WSToolInvokePayload decode cleanly without failing.
        let serverFrameJSON = """
        {
          "type": "tool_invoke",
          "call_id": "c-42",
          "timestamp": "2026-12-30T10:20:30.123456789Z",
          "payload": {
            "call_id": "c-42",
            "approval_id": "apr-7",
            "approval_token": "tok-xyz",
            "bot_id": "bot-alpha",
            "run_id": "run-99",
            "tool_name": "shell_exec",
            "mode": "commit",
            "expected_hash": "abc123",
            "arguments": {"command": "echo hi"},
            "timeout_ms": 15000,
            "permission_mode": "tiered",
            "future_unknown_field": {"nested": true}
          }
        }
        """
        let env = try ClientToolsWSEnvelope.decode(from: Data(serverFrameJSON.utf8))
        XCTAssertEqual(env.type, .toolInvoke)
        let invoke = try env.decodePayload(WSToolInvokePayload.self)
        XCTAssertEqual(invoke.callID, "c-42")
        XCTAssertEqual(invoke.approvalID, "apr-7")
        XCTAssertEqual(invoke.approvalToken, "tok-xyz")
        XCTAssertEqual(invoke.botID, "bot-alpha")
        XCTAssertEqual(invoke.toolName, "shell_exec")
        XCTAssertEqual(invoke.mode, "commit")
        XCTAssertEqual(invoke.expectedHash, "abc123")
        XCTAssertEqual(invoke.timeoutMs, 15000)
        XCTAssertEqual(invoke.permissionMode, .tiered)
        XCTAssertEqual(invoke.arguments?["command"]?.stringValue, "echo hi")

        // Verify WSToolResultPayload snake_case wire keys match shared/protocol/client_tools.go.
        let result = WSToolResultPayload(
            callID: "c-42",
            approvalID: "apr-7",
            toolName: "file_write",
            ok: true,
            summary: "Wrote file",
            operationKind: "create",
            targetRelPath: "Projects/README.md",
            linesAdded: 3,
            linesRemoved: 0,
            diffTotalLines: 5,
            diffPreview: "+hello",
            expectedHash: "__absent__",
            exitCode: 0,
            sessionID: "sh_12345678",
            shellRiskTier: "read",
            outputPreview: "hello",
            outputTruncated: true,
            revealPath: "Projects/README.md",
            durationMs: 42
        )
        let encodedResult = try FairyJSON.encoder.encode(result)
        let dict = try XCTUnwrap(JSONSerialization.jsonObject(with: encodedResult) as? [String: Any])
        XCTAssertEqual(dict["call_id"] as? String, "c-42")
        XCTAssertEqual(dict["approval_id"] as? String, "apr-7")
        XCTAssertEqual(dict["tool_name"] as? String, "file_write")
        XCTAssertEqual(dict["ok"] as? Bool, true)
        XCTAssertEqual(dict["operation_kind"] as? String, "create")
        XCTAssertEqual(dict["target_rel_path"] as? String, "Projects/README.md")
        XCTAssertEqual(dict["lines_added"] as? Int, 3)
        XCTAssertEqual(dict["diff_total_lines"] as? Int, 5)
        XCTAssertEqual(dict["expected_hash"] as? String, "__absent__")
        XCTAssertEqual(dict["exit_code"] as? Int, 0)
        XCTAssertEqual(dict["session_id"] as? String, "sh_12345678")
        XCTAssertEqual(dict["shell_risk_tier"] as? String, "read")
        XCTAssertEqual(dict["output_truncated"] as? Bool, true)
        XCTAssertEqual(dict["reveal_path"] as? String, "Projects/README.md")
        XCTAssertEqual(dict["duration_ms"] as? Int, 42)
    }

    // MARK: - 2. Header Auth, Zero Query Token, Zero Origin, Instance ID Regex

    func testWebSocketRequestSecurityRedLines() throws {
        let req = try ClientToolsDaemon.buildWebSocketRequest(
            baseURL: "https://fairy.eloxt.cn/api/?token=should_strip#frag",
            instanceID: "inst_mac-01.prod:v4",
            accessToken: "secret-jwt-token",
            acceptLanguage: "zh-CN"
        )
        XCTAssertEqual(req.url?.scheme, "wss")
        XCTAssertEqual(req.url?.path, "/api/v1/client-tools/ws")
        XCTAssertNil(req.url?.query, "WS URL MUST contain zero query parameters or tokens")
        XCTAssertNil(req.url?.fragment)
        XCTAssertEqual(req.value(forHTTPHeaderField: "Authorization"), "Bearer secret-jwt-token")
        XCTAssertEqual(req.value(forHTTPHeaderField: "X-Fairy-Client-Instance-ID"), "inst_mac-01.prod:v4")
        XCTAssertEqual(req.value(forHTTPHeaderField: "Accept-Language"), "zh-CN")
        XCTAssertNil(req.value(forHTTPHeaderField: "Origin"), "Origin header MUST NOT be sent")

        let httpReq = try ClientToolsDaemon.buildWebSocketRequest(
            baseURL: "http://127.0.0.1:8080/",
            instanceID: "local-dev-1",
            accessToken: "tok",
            acceptLanguage: "en"
        )
        XCTAssertEqual(httpReq.url?.absoluteString, "ws://127.0.0.1:8080/v1/client-tools/ws")

        // Invalid instance IDs rejected by regex ^[A-Za-z0-9._:-]{1,128}$.
        XCTAssertThrowsError(try ClientToolsDaemon.buildWebSocketRequest(
            baseURL: "https://fairy.eloxt.cn",
            instanceID: "bad/id with spaces",
            accessToken: "tok",
            acceptLanguage: "en"
        ))
        XCTAssertThrowsError(try ClientToolsDaemon.buildWebSocketRequest(
            baseURL: "https://fairy.eloxt.cn",
            instanceID: String(repeating: "a", count: 129),
            accessToken: "tok",
            acceptLanguage: "en"
        ))
        XCTAssertThrowsError(try ClientToolsDaemon.buildWebSocketRequest(
            baseURL: "https://fairy.eloxt.cn",
            instanceID: "valid-id",
            accessToken: "   ",
            acceptLanguage: "en"
        ))
    }

    // MARK: - 3. Zero-Privacy CapabilitiesBuilder & Anti-Escalation

    func testZeroPrivacyCapabilitiesManifestAndAntiEscalation() throws {
        // Legacy partial config: allowFileWrite & allowOpenResource are true,
        // allowShellExec is false, actionsUnifiedV220 is false -> MUST NEVER escalate shell_exec!
        let legacyPolicy = LocalToolsRuntimePolicy(
            permissionMode: .tiered,
            confirmHighRiskShell: true,
            allowScreenCapture: true,
            allowClipboardRead: true,
            allowClipboardWrite: false,
            allowFileRead: true,
            allowFileWrite: true,
            allowOpenResource: true,
            allowShellExec: false,
            actionsUnifiedV220: false
        )

        let caps = CapabilitiesBuilder.build(
            instanceID: "inst_mac_test",
            deviceName: "Alice's MacBook Pro",
            appVersion: "4.0.0",
            policy: legacyPolicy
        )

        XCTAssertEqual(caps.platform, "macos")
        XCTAssertEqual(caps.deviceName, "Alice's MacBook Pro")
        XCTAssertEqual(caps.appVersion, "4.0.0")
        XCTAssertEqual(caps.permissionMode, .tiered)
        XCTAssertTrue(caps.screenCapture)
        XCTAssertTrue(caps.clipboardRead)
        XCTAssertFalse(caps.clipboardWrite)
        XCTAssertTrue(caps.fileRead)
        XCTAssertTrue(caps.fileWrite)
        XCTAssertTrue(caps.openResource)
        XCTAssertFalse(caps.shellExec, "Legacy partial config must NEVER escalate shell_exec to true")

        XCTAssertEqual(caps.authorizedDirCount, 0)
        XCTAssertTrue(caps.authorizedDirAliases.isEmpty)

        // Unified Local Actions OFF -> allowFileRead MUST be false (P0 hardcode trap fixed).
        let offConfig = LocalToolsPermissionsConfig()
        let offCaps = CapabilitiesBuilder.build(
            instanceID: "inst_mac_off",
            deviceName: "Mac",
            policy: LocalToolsRuntimePolicy(permissionsConfig: offConfig)
        )
        XCTAssertFalse(offCaps.fileRead, "allowFileRead must be false when Local Actions is OFF")
        XCTAssertFalse(offCaps.fileWrite)
        XCTAssertFalse(offCaps.openResource)
        XCTAssertFalse(offCaps.shellExec)
        XCTAssertFalse(offCaps.browserAutomation)

        // Unified Local Actions ON -> all 5 local action capabilities true.
        var onConfig = LocalToolsPermissionsConfig()
        onConfig.applyUnifiedActionsToggle(true)
        let onCaps = CapabilitiesBuilder.build(
            instanceID: "inst_mac_on",
            deviceName: "Mac",
            policy: LocalToolsRuntimePolicy(permissionsConfig: onConfig)
        )
        XCTAssertTrue(onCaps.fileRead)
        XCTAssertTrue(onCaps.fileWrite)
        XCTAssertTrue(onCaps.openResource)
        XCTAssertTrue(onCaps.shellExec)
        XCTAssertTrue(onCaps.browserAutomation)

        // Byte-level zero-privacy check: serialized JSON contains ZERO absolute paths or home dirs.
        let jsonData = try FairyJSON.encoder.encode(onCaps)
        let jsonText = String(decoding: jsonData, as: UTF8.self)
        XCTAssertFalse(jsonText.contains("/Users/"), "Serialized capabilities leaked home path: \(jsonText)")
        XCTAssertFalse(jsonText.contains("/Volumes/"), "Serialized capabilities leaked volume path: \(jsonText)")

        // Unsafe device names sanitize to fallback "Mac".
        XCTAssertEqual(CapabilitiesBuilder.sanitizeDeviceName("/Users/alice/Mac"), "Mac")
        XCTAssertEqual(CapabilitiesBuilder.sanitizeDeviceName("~/MyMac"), "Mac")
        XCTAssertEqual(CapabilitiesBuilder.sanitizeDeviceName("..secret"), "Mac")
        XCTAssertEqual(CapabilitiesBuilder.sanitizeDeviceName(String(repeating: "x", count: 100)).count, 64)
    }

    // MARK: - 4. Exponential Backoff Bounds

    func testReconnectBackoffScheduleWithJitter() {
        let minDelays: [TimeInterval] = [1, 2, 4, 8, 16, 30, 30].map { $0 * 0.8 }
        let maxDelays: [TimeInterval] = [1, 2, 4, 8, 16, 30, 30].map { $0 * 1.2 }

        for attempt in 0..<7 {
            let low = ClientToolsDaemon.reconnectDelay(attempt: attempt, initial: 1.0, maxDelay: 30.0, jitter: { 0.0 })
            let high = ClientToolsDaemon.reconnectDelay(attempt: attempt, initial: 1.0, maxDelay: 30.0, jitter: { 1.0 })
            XCTAssertEqual(low, minDelays[attempt], accuracy: 0.001)
            XCTAssertEqual(high, maxDelays[attempt], accuracy: 0.001)
        }
    }

    // MARK: - 5. Hello, Heartbeat, Capabilities Update & 401 Single-Flight Refresh

    func testDaemonHelloHeartbeatCapabilitiesAnd401SingleFlightRefresh() async throws {
        let factory = MockWebSocketFactory()
        // Attempt 1 fails with HTTP 401 -> triggers single-flight refresh & immediate reconnect.
        factory.enqueueConnectError(ClientToolsWebSocketError.unauthorized(statusCode: 401))
        let secondConn = factory.enqueueConnectSuccess()

        let tokenProvider = MockTokenProvider(initial: "expired-token", refreshed: "fresh-token-v2")
        let policy = LocalToolsRuntimePolicy(
            permissionMode: .allowAll,
            allowScreenCapture: true,
            allowClipboardRead: true,
            allowClipboardWrite: true
        )
        let dispatcher = ToolDispatcher(policyProvider: { policy })
        let ackExpectation = expectation(description: "hello_ack received")

        let daemon = ClientToolsDaemon(
            config: ClientToolsDaemonConfig(
                baseURL: "https://fairy.eloxt.cn",
                instanceID: "inst_mac_401_test",
                heartbeatInterval: 0.08,
                initialBackoff: 0.02,
                maxBackoff: 0.1,
                installSystemWakeHooks: false
            ),
            tokenProvider: tokenProvider,
            wsFactory: factory,
            languageProvider: SystemClientToolsLanguageProvider(resolver: { "en" }),
            capabilitiesProvider: {
                CapabilitiesBuilder.build(
                    instanceID: "inst_mac_401_test",
                    deviceName: "TestMac",
                    policy: policy
                )
            },
            executor: dispatcher,
            onHelloAck: { ack in
                if ack.instanceID == "inst_mac_401_test" {
                    ackExpectation.fulfill()
                }
            }
        )

        // Verify single-flight coalescing under concurrent refresh calls.
        let slowProvider = MockTokenProvider(initial: "t0", refreshed: "t1", refreshDelayNs: 50_000_000)
        let sfDaemon = ClientToolsDaemon(
            config: ClientToolsDaemonConfig(
                baseURL: "https://fairy.eloxt.cn",
                instanceID: "inst_sf",
                installSystemWakeHooks: false
            ),
            tokenProvider: slowProvider,
            wsFactory: MockWebSocketFactory(),
            capabilitiesProvider: { ClientCapabilitiesDTO(instanceID: "inst_sf") },
            executor: dispatcher
        )
        async let r1 = sfDaemon.refreshTokenSingleFlight()
        async let r2 = sfDaemon.refreshTokenSingleFlight()
        async let r3 = sfDaemon.refreshTokenSingleFlight()
        let tokens = try await [r1, r2, r3]
        XCTAssertEqual(tokens, ["t1", "t1", "t1"])
        XCTAssertEqual(slowProvider.refreshCount(), 1, "Concurrent token refreshes must coalesce single-flight")

        await daemon.start()

        let attempts = await factory.waitForAttempts(count: 2)
        XCTAssertGreaterThanOrEqual(attempts.count, 2)
        XCTAssertEqual(attempts[0].request.value(forHTTPHeaderField: "Authorization"), "Bearer expired-token")
        XCTAssertEqual(attempts[1].request.value(forHTTPHeaderField: "Authorization"), "Bearer fresh-token-v2")
        XCTAssertEqual(attempts[1].maximumMessageSize, 4 * 1024 * 1024)
        XCTAssertEqual(tokenProvider.refreshCount(), 1)

        // Push hello_ack from mock server.
        let helloAckData = try ClientToolsWSEnvelope.encode(
            type: .helloAck,
            payload: WSHelloAckPayload(
                instanceID: "inst_mac_401_test",
                serverTime: Date(),
                heartbeatIntervalSeconds: 45,
                presenceTTLSeconds: 90
            )
        )
        secondConn.pushInbound(helloAckData)
        await fulfillment(of: [ackExpectation], timeout: 2.0)

        // Trigger live capabilities_update and wait for hello + capabilities_update + heartbeat.
        let updated = await daemon.updateCapabilities(
            CapabilitiesBuilder.build(
                instanceID: "inst_mac_401_test",
                deviceName: "TestMac",
                policy: LocalToolsRuntimePolicy(allowScreenCapture: false)
            )
        )
        XCTAssertTrue(updated)

        let frames = await secondConn.waitForOutbound(timeout: 2.0) { list in
            list.contains(where: { $0.type == .hello })
                && list.contains(where: { $0.type == .capabilitiesUpdate })
                && list.contains(where: { $0.type == .heartbeat })
        }
        XCTAssertTrue(frames.contains(where: { $0.type == .hello }))
        XCTAssertTrue(frames.contains(where: { $0.type == .capabilitiesUpdate }))
        XCTAssertTrue(frames.contains(where: { $0.type == .heartbeat }))
        XCTAssertGreaterThanOrEqual(secondConn.pingCount(), 1)

        await daemon.stop()
    }

    // MARK: - 6. E2E Simulated iOS Remote Control Loop + Disconnect Keeps Background Shell

    func testE2ERemoteInvokeProgressCancelAndDisconnectPreservesBackgroundShell() async throws {
        let tempDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-e2e-daemon-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: tempDir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let factory = MockWebSocketFactory()
        let conn1 = factory.enqueueConnectSuccess()
        let conn2 = factory.enqueueConnectSuccess()

        let policy = LocalToolsRuntimePolicy(
            permissionMode: .allowAll,
            confirmHighRiskShell: false,
            allowFileRead: true,
            allowFileWrite: true,
            allowOpenResource: true,
            allowShellExec: true,
            actionsUnifiedV220: true
        )
        let dispatcher = ToolDispatcher(
            policyProvider: { policy },
            shellConfig: ShellToolManagerConfig(
                progressInterval: 0.04,
                silentHeartbeatInterval: 0.08
            )
        )

        let daemon = ClientToolsDaemon(
            config: ClientToolsDaemonConfig(
                baseURL: "https://fairy.eloxt.cn",
                instanceID: "inst_mac_e2e",
                heartbeatInterval: 30.0,
                initialBackoff: 5.0, // Long backoff to prove kickReconnect() wakes immediately!
                maxBackoff: 30.0,
                installSystemWakeHooks: false
            ),
            tokenProvider: MockTokenProvider(initial: "tok-e2e", refreshed: "tok-e2e-2"),
            wsFactory: factory,
            capabilitiesProvider: {
                CapabilitiesBuilder.build(instanceID: "inst_mac_e2e", deviceName: "E2EMac", policy: policy)
            },
            executor: dispatcher
        )
        await daemon.start()

        // Wait for initial hello frame.
        _ = await conn1.waitForOutbound { $0.contains(where: { $0.type == .hello }) }

        // 1. iOS remote invokes foreground shell_exec that streams progress then exits cleanly.
        let fgInvoke = WSToolInvokePayload(
            callID: "ios-call-fg-1",
            approvalID: "apr-fg-1",
            approvalToken: "tok-fg-1",
            botID: "bot-ios",
            toolName: "shell_exec",
            arguments: .object([
                "command": .string("echo step-1; sleep 0.12; echo step-2"),
                "timeout_seconds": .int(5),
            ])
        )
        conn1.pushInbound(try ClientToolsWSEnvelope.encode(type: .toolInvoke, callID: fgInvoke.callID, payload: fgInvoke))

        let fgFrames = await conn1.waitForOutbound(timeout: 4.0) { frames in
            frames.contains(where: { $0.type == .toolResult && $0.callID == "ios-call-fg-1" })
        }
        XCTAssertTrue(
            fgFrames.contains(where: { $0.type == .toolProgress && $0.callID == "ios-call-fg-1" }),
            "Foreground shell_exec should emit tool_progress frames"
        )
        let fgResultEnv = try XCTUnwrap(fgFrames.first(where: { $0.type == .toolResult && $0.callID == "ios-call-fg-1" }))
        let fgResult = try fgResultEnv.decodePayload(WSToolResultPayload.self)
        XCTAssertTrue(fgResult.ok)
        XCTAssertEqual(fgResult.exitCode, 0)
        XCTAssertTrue(fgResult.content?.contains("step-1") == true)
        XCTAssertTrue(fgResult.content?.contains("step-2") == true)

        // 2. Start a background shell session, then simulate transient WS disconnect while a
        //    separate foreground shell command is running.
        let bgInvoke = WSToolInvokePayload(
            callID: "ios-call-bg-1",
            approvalID: "apr-bg-1",
            approvalToken: "tok-bg-1",
            botID: "bot-ios",
            toolName: "shell_exec",
            arguments: .object([
                "command": .string("echo bg-alive; sleep 30"),
                "background": .bool(true),
            ])
        )
        conn1.pushInbound(try ClientToolsWSEnvelope.encode(type: .toolInvoke, callID: bgInvoke.callID, payload: bgInvoke))
        let bgFrames = await conn1.waitForOutbound(timeout: 3.0) { frames in
            frames.contains(where: { $0.type == .toolResult && $0.callID == "ios-call-bg-1" })
        }
        let bgResult = try XCTUnwrap(
            bgFrames.first(where: { $0.type == .toolResult && $0.callID == "ios-call-bg-1" })
        ).decodePayload(WSToolResultPayload.self)
        XCTAssertTrue(bgResult.ok)
        let bgSessionID = try XCTUnwrap(bgResult.sessionID)

        // Launch a long foreground shell_exec that MUST be canceled when WS drops.
        let longFgInvoke = WSToolInvokePayload(
            callID: "ios-call-long-fg",
            approvalID: "apr-long-fg",
            approvalToken: "tok-long-fg",
            botID: "bot-ios",
            toolName: "shell_exec",
            arguments: .object([
                "command": .string("sleep 30"),
                "timeout_seconds": .int(30),
            ])
        )
        conn1.pushInbound(try ClientToolsWSEnvelope.encode(type: .toolInvoke, callID: longFgInvoke.callID, payload: longFgInvoke))
        try? await Task.sleep(nanoseconds: 120_000_000)

        // Simulate transient network drop on conn1, then wake immediately via kickReconnect().
        conn1.pushInboundError(ClientToolsWebSocketError.disconnected(code: 1006, reason: "network drop"))
        try? await Task.sleep(nanoseconds: 120_000_000)
        await daemon.kickReconnect()

        let reconnAttempts = await factory.waitForAttempts(count: 2, timeout: 2.0)
        XCTAssertEqual(reconnAttempts.count, 2, "kickReconnect() should bypass 5s backoff immediately")
        _ = await conn2.waitForOutbound { $0.contains(where: { $0.type == .hello }) }

        // Background session MUST still be alive and queryable after reconnect!
        let activeCount = await dispatcher.shellManager.activeSessionCount()
        XCTAssertEqual(activeCount, 1, "Only the background shell session should survive transient WS disconnect")

        let outInvoke = WSToolInvokePayload(
            callID: "ios-call-bg-out",
            botID: "bot-ios",
            toolName: "shell_output",
            arguments: .object(["session_id": .string(bgSessionID), "cursor": .int(0)])
        )
        conn2.pushInbound(try ClientToolsWSEnvelope.encode(type: .toolInvoke, callID: outInvoke.callID, payload: outInvoke))
        let outFrames = await conn2.waitForOutbound(timeout: 3.0) { frames in
            frames.contains(where: { $0.type == .toolResult && $0.callID == "ios-call-bg-out" })
        }
        let outResult = try XCTUnwrap(
            outFrames.first(where: { $0.type == .toolResult && $0.callID == "ios-call-bg-out" })
        ).decodePayload(WSToolResultPayload.self)
        XCTAssertTrue(outResult.ok)
        XCTAssertTrue(outResult.content?.contains("bg-alive") == true)

        // 3. Verify tool_cancel terminates an active foreground command cleanly.
        let cancelTargetInvoke = WSToolInvokePayload(
            callID: "ios-call-cancel-me",
            approvalID: "apr-cancel-me",
            approvalToken: "tok-cancel-me",
            botID: "bot-ios",
            toolName: "shell_exec",
            arguments: .object(["command": .string("sleep 30"), "timeout_seconds": .int(30)])
        )
        conn2.pushInbound(try ClientToolsWSEnvelope.encode(type: .toolInvoke, callID: cancelTargetInvoke.callID, payload: cancelTargetInvoke))
        try? await Task.sleep(nanoseconds: 100_000_000)

        let cancelFrame = WSToolCancelPayload(callID: "ios-call-cancel-me", approvalID: "apr-cancel-me", reason: "user_stop")
        conn2.pushInbound(try ClientToolsWSEnvelope.encode(type: .toolCancel, callID: "ios-call-cancel-me", payload: cancelFrame))

        let cancelFrames = await conn2.waitForOutbound(timeout: 3.0) { frames in
            frames.contains(where: { $0.type == .toolResult && $0.callID == "ios-call-cancel-me" })
        }
        let cancelResult = try XCTUnwrap(
            cancelFrames.first(where: { $0.type == .toolResult && $0.callID == "ios-call-cancel-me" })
        ).decodePayload(WSToolResultPayload.self)
        XCTAssertFalse(cancelResult.ok)
        XCTAssertTrue(["stopped", "canceled"].contains(cancelResult.errorCode ?? ""))

        // Explicit stop() shuts down remaining background shell sessions cleanly (0 orphans).
        await daemon.stop()
        let finalActive = await dispatcher.shellManager.activeSessionCount()
        XCTAssertEqual(finalActive, 0)
    }

    // MARK: - 7. Red-Team #1: Half-Open WS sendPing Timeout & Teardown Without Deadlock

    func testRedTeamHalfOpenPingTimeoutAndTeardownWithoutDeadlock() async throws {
        let factory = MockWebSocketFactory()
        let stalledConn = factory.enqueueConnectSuccess()
        stalledConn.setPingHandler {
            // Simulate half-open TCP connection where ping never receives PONG.
            try await Task.sleep(nanoseconds: 30_000_000_000)
        }
        let healthyConn = factory.enqueueConnectSuccess()

        let policy = LocalToolsRuntimePolicy()
        let dispatcher = ToolDispatcher(policyProvider: { policy })
        let daemon = ClientToolsDaemon(
            config: ClientToolsDaemonConfig(
                baseURL: "https://fairy.eloxt.cn",
                instanceID: "inst_mac_ping_timeout",
                heartbeatInterval: 0.05,
                pingTimeout: 0.12,
                initialBackoff: 0.02,
                maxBackoff: 0.05,
                installSystemWakeHooks: false
            ),
            tokenProvider: MockTokenProvider(initial: "tok-1", refreshed: "tok-2"),
            wsFactory: factory,
            capabilitiesProvider: { ClientCapabilitiesDTO(instanceID: "inst_mac_ping_timeout") },
            executor: dispatcher
        )

        let start = Date()
        await daemon.start()

        let attempts = await factory.waitForAttempts(count: 2, timeout: 2.0)
        let elapsed = Date().timeIntervalSince(start)
        XCTAssertGreaterThanOrEqual(attempts.count, 2, "Stalled ping must trigger timeout and reconnect")
        XCTAssertLessThan(elapsed, 2.0, "Half-open ping timeout must not deadlock teardown")
        XCTAssertTrue(stalledConn.isClosed(), "Half-open connection must be closed on ping timeout")

        let healthyFrames = await healthyConn.waitForOutbound(timeout: 2.0) { $0.contains(where: { $0.type == .hello }) }
        XCTAssertTrue(healthyFrames.contains(where: { $0.type == .hello }))

        await daemon.stop()
    }

    // MARK: - 8. Red-Team #2: Persistent HTTP 401 Refresh Backoff Throttling (No 0ms Loop)

    func testRedTeamPersistent401BackoffThrottlingNoTightLoop() async throws {
        let factory = MockWebSocketFactory()
        for _ in 0..<20 {
            factory.enqueueConnectError(ClientToolsWebSocketError.unauthorized(statusCode: 401))
        }

        let tokenProvider = MockTokenProvider(initial: "bad-tok", refreshed: "still-bad-tok")
        let dispatcher = ToolDispatcher(policyProvider: { LocalToolsRuntimePolicy() })
        let daemon = ClientToolsDaemon(
            config: ClientToolsDaemonConfig(
                baseURL: "https://fairy.eloxt.cn",
                instanceID: "inst_mac_401_loop",
                initialBackoff: 0.18,
                maxBackoff: 0.5,
                maxConsecutiveUnauthorizedRefreshes: 2,
                installSystemWakeHooks: false
            ),
            tokenProvider: tokenProvider,
            wsFactory: factory,
            capabilitiesProvider: { ClientCapabilitiesDTO(instanceID: "inst_mac_401_loop") },
            executor: dispatcher
        )

        await daemon.start()
        try? await Task.sleep(nanoseconds: 550_000_000)
        await daemon.stop()

        XCTAssertGreaterThanOrEqual(
            tokenProvider.refreshCount(),
            1,
            "Persistent 401 must attempt at least one token refresh"
        )
        XCTAssertLessThanOrEqual(
            tokenProvider.refreshCount(),
            2,
            "Persistent 401 must stop calling refreshAccessToken() past maxConsecutiveUnauthorizedRefreshes"
        )
        XCTAssertGreaterThanOrEqual(
            factory.attempts().count,
            2,
            "Persistent 401 must perform at least two connection attempts"
        )
        XCTAssertLessThanOrEqual(
            factory.attempts().count,
            5,
            "Persistent 401 must obey exponential backoff rather than looping at 0ms"
        )
    }

    // MARK: - 9. Red-Team #3: Outbound Queue Full Closes Stalled Socket + 4 MiB Payload Guard + Pre-Cancel

    private final class OversizedResultExecutor: ClientToolsToolExecutor, @unchecked Sendable {
        let payloadBytes: Int
        init(payloadBytes: Int) { self.payloadBytes = payloadBytes }

        func execute(
            _ request: WSToolInvokePayload,
            onProgress: @escaping @Sendable (WSToolProgressPayload) -> Void
        ) async -> WSToolResultPayload {
            if request.toolName == "emit_many_progress" {
                for i in 0..<10 {
                    onProgress(WSToolProgressPayload(
                        callID: request.callID,
                        toolName: request.toolName,
                        status: "running",
                        outputTail: "chunk-\(i)",
                        elapsedMs: Int64(i * 10)
                    ))
                }
                return WSToolResultPayload(
                    callID: request.callID,
                    toolName: request.toolName,
                    ok: true,
                    summary: "done",
                    content: "ok"
                )
            }
            return WSToolResultPayload(
                callID: request.callID,
                toolName: request.toolName,
                ok: true,
                summary: "huge",
                content: String(repeating: "Z", count: payloadBytes)
            )
        }

        func cancelCall(callID: String, approvalID: String?) async {}
        func cancelForegroundCalls() async {}
        func shutdown() async {}
    }

    func testRedTeamOutboundQueueFullClosesSocketAnd4MiBPayloadGuardAndPreCancel() async throws {
        // 3a. 4 MiB - 4 KiB outbound frame payload guard + pre-cancel tombstone.
        let factory = MockWebSocketFactory()
        let conn = factory.enqueueConnectSuccess()
        let oversizedExec = OversizedResultExecutor(payloadBytes: 4 * 1024 * 1024 + 64 * 1024)

        let daemon = ClientToolsDaemon(
            config: ClientToolsDaemonConfig(
                baseURL: "https://fairy.eloxt.cn",
                instanceID: "inst_mac_4mib",
                heartbeatInterval: 30.0,
                installSystemWakeHooks: false
            ),
            tokenProvider: MockTokenProvider(initial: "tok", refreshed: "tok2"),
            wsFactory: factory,
            capabilitiesProvider: { ClientCapabilitiesDTO(instanceID: "inst_mac_4mib") },
            executor: oversizedExec
        )

        await daemon.start()
        _ = await conn.waitForOutbound { $0.contains(where: { $0.type == .hello }) }

        let hugeInvoke = WSToolInvokePayload(callID: "call-huge", toolName: "huge_tool")
        conn.pushInbound(try ClientToolsWSEnvelope.encode(type: .toolInvoke, callID: "call-huge", payload: hugeInvoke))

        let hugeFrames = await conn.waitForOutbound(timeout: 2.0) { frames in
            frames.contains(where: { $0.type == .toolResult && $0.callID == "call-huge" })
        }
        let hugeEnv = try XCTUnwrap(hugeFrames.first(where: { $0.type == .toolResult && $0.callID == "call-huge" }))
        let hugeRes = try hugeEnv.decodePayload(WSToolResultPayload.self)
        XCTAssertFalse(hugeRes.ok)
        XCTAssertEqual(hugeRes.errorCode, "payload_too_large")

        // Pre-cancel arriving BEFORE tool_invoke must reject late invoke with canceled.
        let preCancel = WSToolCancelPayload(callID: "call-late", reason: "user_stop")
        conn.pushInbound(try ClientToolsWSEnvelope.encode(type: .toolCancel, callID: "call-late", payload: preCancel))
        try? await Task.sleep(nanoseconds: 50_000_000)

        let lateInvoke = WSToolInvokePayload(callID: "call-late", toolName: "huge_tool")
        conn.pushInbound(try ClientToolsWSEnvelope.encode(type: .toolInvoke, callID: "call-late", payload: lateInvoke))
        let lateFrames = await conn.waitForOutbound(timeout: 2.0) { frames in
            frames.contains(where: { $0.type == .toolResult && $0.callID == "call-late" })
        }
        let lateRes = try XCTUnwrap(
            lateFrames.first(where: { $0.type == .toolResult && $0.callID == "call-late" })
        ).decodePayload(WSToolResultPayload.self)
        XCTAssertFalse(lateRes.ok)
        XCTAssertEqual(lateRes.errorCode, "canceled")

        await daemon.stop()

        // 3b. Stalled writer + saturated queue with critical tool_result frames closes stalled socket.
        let stalledFactory = MockWebSocketFactory()
        let stalledConn = stalledFactory.enqueueConnectSuccess()
        stalledConn.setSendHandler { _ in
            try await Task.sleep(nanoseconds: 10_000_000_000)
        }
        let normalExec = OversizedResultExecutor(payloadBytes: 16)
        let stalledDaemon = ClientToolsDaemon(
            config: ClientToolsDaemonConfig(
                baseURL: "https://fairy.eloxt.cn",
                instanceID: "inst_mac_qfull",
                heartbeatInterval: 30.0,
                outboundQueueCapacity: 2,
                installSystemWakeHooks: false
            ),
            tokenProvider: MockTokenProvider(initial: "tok", refreshed: "tok2"),
            wsFactory: stalledFactory,
            capabilitiesProvider: { ClientCapabilitiesDTO(instanceID: "inst_mac_qfull") },
            executor: normalExec
        )

        await stalledDaemon.start()
        try? await Task.sleep(nanoseconds: 60_000_000)

        // Push 5 concurrent invokes whose tool_result frames exceed capacity=2 while writer is stalled.
        for i in 1...5 {
            let inv = WSToolInvokePayload(callID: "qfull-\(i)", toolName: "small")
            stalledConn.pushInbound(try ClientToolsWSEnvelope.encode(type: .toolInvoke, callID: "qfull-\(i)", payload: inv))
        }

        let deadline = Date().addingTimeInterval(2.0)
        while Date() < deadline && !stalledConn.isClosed() {
            try? await Task.sleep(nanoseconds: 25_000_000)
        }
        XCTAssertTrue(stalledConn.isClosed(), "Saturated outbound queue dropping critical tool_result must close stalled socket")
        await stalledDaemon.stop()
    }

    // MARK: - 10. P2-1 Capabilities Fail-Closed "never", ".." Filter & 64-Scalar Collision Suffix Cap

    func testCapabilitiesFailClosedNeverAndAliasLengthCap() {
        XCTAssertEqual(LocalToolsRuntimePolicy.normalizePermissionMode(.unknown("never")), .tiered)
        XCTAssertEqual(LocalToolsRuntimePolicy.normalizePermissionMode(.unknown("unknown_mode")), .tiered)
        XCTAssertEqual(LocalToolsRuntimePolicy.normalizePermissionMode(.unknown("allow_all")), .allowAll)

        // Top-level aliases with "..", ".", or embedded ".." are rejected (return empty and are filtered out).
        XCTAssertEqual(CapabilitiesBuilder.sanitizeTopLevelDirAlias(".."), "")
        XCTAssertEqual(CapabilitiesBuilder.sanitizeTopLevelDirAlias("."), "")
        XCTAssertEqual(CapabilitiesBuilder.sanitizeTopLevelDirAlias("/tmp/evil..name"), "")
        XCTAssertTrue(CapabilitiesBuilder.assignAuthorizedDirAliases(["/", "/tmp/evil..name"]).isEmpty)

        // Colliding 64-char directory names must stay <= 64 Unicode scalars after adding " (2)".
        let longName = String(repeating: "A", count: 64)
        let assigned = CapabilitiesBuilder.assignAuthorizedDirAliases(
            ["/tmp/dir1/\(longName)", "/tmp/dir2/\(longName)"]
        )
        XCTAssertEqual(assigned.count, 2)
        XCTAssertNotEqual(assigned[0].alias, assigned[1].alias)
        XCTAssertLessThanOrEqual(assigned[0].alias.unicodeScalars.count, 64)
        XCTAssertLessThanOrEqual(assigned[1].alias.unicodeScalars.count, 64)
        XCTAssertTrue(assigned[1].alias.hasSuffix(" (2)"))
    }

    // MARK: - 11. R3 P2-1: Concurrent stop() Awaits stoppingTask So Immediate start() Never Drops

    private final class SlowShutdownExecutor: ClientToolsToolExecutor, @unchecked Sendable {
        let shutdownDelayNs: UInt64
        init(shutdownDelayNs: UInt64) { self.shutdownDelayNs = shutdownDelayNs }

        func execute(
            _ request: WSToolInvokePayload,
            onProgress: @escaping @Sendable (WSToolProgressPayload) -> Void
        ) async -> WSToolResultPayload {
            WSToolResultPayload(callID: request.callID, toolName: request.toolName, ok: true, summary: "ok")
        }

        func cancelCall(callID: String, approvalID: String?) async {}
        func cancelForegroundCalls() async {}
        func shutdown() async {
            try? await Task.sleep(nanoseconds: shutdownDelayNs)
        }
    }

    func testR3ConcurrentStopAwaitsStoppingTaskAndAllowsImmediateRestart() async throws {
        let factory = MockWebSocketFactory()
        let conn1 = factory.enqueueConnectSuccess()
        let conn2 = factory.enqueueConnectSuccess()

        let daemon = ClientToolsDaemon(
            config: ClientToolsDaemonConfig(
                baseURL: "https://fairy.eloxt.cn",
                instanceID: "inst_mac_stop_race",
                heartbeatInterval: 30.0,
                installSystemWakeHooks: false
            ),
            tokenProvider: MockTokenProvider(initial: "tok-1", refreshed: "tok-2"),
            wsFactory: factory,
            capabilitiesProvider: { ClientCapabilitiesDTO(instanceID: "inst_mac_stop_race") },
            executor: SlowShutdownExecutor(shutdownDelayNs: 120_000_000)
        )

        await daemon.start()
        _ = await conn1.waitForOutbound(timeout: 2.0) { $0.contains(where: { $0.type == .hello }) }

        // Fire two concurrent stop() calls; the second must await stoppingTask until isStopping == false.
        let stopTask1 = Task { await daemon.stop() }
        try? await Task.sleep(nanoseconds: 25_000_000)
        await daemon.stop()
        // Immediately restart after second stop() returns — must NOT be silently dropped!
        await daemon.start()
        await stopTask1.value

        let attempts = await factory.waitForAttempts(count: 2, timeout: 2.0)
        XCTAssertEqual(attempts.count, 2, "Immediate start() after concurrent stop() must reconnect cleanly")
        let hello2 = await conn2.waitForOutbound(timeout: 2.0) { $0.contains(where: { $0.type == .hello }) }
        XCTAssertTrue(hello2.contains(where: { $0.type == .hello }))

        await daemon.stop()
    }
}
