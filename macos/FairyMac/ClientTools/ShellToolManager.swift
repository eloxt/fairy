import Darwin
import FairyCore
import Foundation
import os

// MARK: - ANSI Escape Sequence Stripper (1:1 port of desktop/clienttools/ansi.go)

public enum ShellANSIStripper {
    public static let stderrLinePrefix = "[stderr] "

    private final class RegexBox: @unchecked Sendable {
        let regex: NSRegularExpression
        init(_ pattern: String) {
            self.regex = try! NSRegularExpression(pattern: pattern, options: [])
        }
        func replacing(in text: String) -> String {
            let range = NSRange(location: 0, length: (text as NSString).length)
            return regex.stringByReplacingMatches(in: text, options: [], range: range, withTemplate: "")
        }
    }

    private static let reOSC = RegexBox(#"\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)"#)
    private static let reDCS = RegexBox(#"\x1b[PX^_][^\x1b]*\x1b\\"#)
    private static let reCSI = RegexBox(#"\x1b\[[0-?]*[ -/]*[@-~]"#)
    private static let reCharset = RegexBox(#"\x1b[()*+\-./][0-9A-Za-z]"#)
    private static let reTwoByte = RegexBox(#"\x1b[@-Z\\-_]"#)

    public static func strip(_ input: String) -> String {
        guard !input.isEmpty else { return "" }
        var s = input

        if s.utf8.contains(0x1B) {
            s = reOSC.replacing(in: s)
            s = reDCS.replacing(in: s)
            s = reCSI.replacing(in: s)
            s = reCharset.replacing(in: s)
            s = reTwoByte.replacing(in: s)
        }

        if s.utf8.contains(0x0D) {
            s = s.replacingOccurrences(of: "\r\n", with: "\n")
            if s.utf8.contains(0x0D) {
                var lines = s.split(separator: "\n", omittingEmptySubsequences: false).map(String.init)
                for i in lines.indices where lines[i].utf8.contains(0x0D) {
                    let segs = lines[i].split(separator: "\r", omittingEmptySubsequences: false)
                    var chosen = ""
                    for seg in segs.reversed() where !seg.isEmpty {
                        chosen = String(seg)
                        break
                    }
                    lines[i] = chosen
                }
                s = lines.joined(separator: "\n")
            }
        }

        let hasCtrl = s.utf8.contains { byte in
            (byte < 0x20 && byte != 0x0A && byte != 0x09) || byte == 0x7F
        }
        guard hasCtrl else { return s }

        var cleaned: [UInt8] = []
        cleaned.reserveCapacity(s.utf8.count)
        for byte in s.utf8 {
            if (byte < 0x20 && byte != 0x0A && byte != 0x09) || byte == 0x7F {
                continue
            }
            cleaned.append(byte)
        }
        return String(decoding: cleaned, as: UTF8.self)
    }
}

// MARK: - 2 MiB Bounded Ring Buffer & Stderr Line Tagger

/// Lock-protected 2 MiB bounded ring buffer tracking absolute byte cursors for `shell_output`.
public final class ShellRingBuffer: Sendable {
    public static let defaultCapacityBytes = 2 * 1024 * 1024
    public static let defaultReadLimitBytes = 64 * 1024
    public static let maxReadLimitBytes = 256 * 1024

    private struct State: Sendable {
        var storage: [UInt8]
        var head: Int = 0
        var count: Int = 0
        var totalWritten: Int64 = 0
        var startOffset: Int64 = 0

        init(capacity: Int) {
            self.storage = [UInt8](repeating: 0, count: max(1024, capacity))
        }
    }

    public let capacity: Int
    private let state: OSAllocatedUnfairLock<State>

    public init(capacity: Int = ShellRingBuffer.defaultCapacityBytes) {
        let safeCap = max(1024, capacity)
        self.capacity = safeCap
        self.state = OSAllocatedUnfairLock(initialState: State(capacity: safeCap))
    }

    public var totalWritten: Int64 {
        state.withLock { $0.totalWritten }
    }

    public func append(_ bytes: [UInt8], count: Int? = nil) {
        let incomingCount = min(count ?? bytes.count, bytes.count)
        guard incomingCount > 0 else { return }
        state.withLock { s in
            let cap = s.storage.count
            s.totalWritten += Int64(incomingCount)

            if incomingCount >= cap {
                let dropCount = incomingCount - cap
                for i in 0..<cap {
                    s.storage[i] = bytes[dropCount + i]
                }
                s.head = 0
                s.count = cap
                s.startOffset = s.totalWritten - Int64(cap)
                return
            }

            let overflow = max(0, s.count + incomingCount - cap)
            if overflow > 0 {
                s.head = (s.head + overflow) % cap
                s.count -= overflow
                s.startOffset += Int64(overflow)
            }

            var writePos = (s.head + s.count) % cap
            for i in 0..<incomingCount {
                s.storage[writePos] = bytes[i]
                writePos += 1
                if writePos == cap { writePos = 0 }
            }
            s.count += incomingCount
        }
    }

    public func append(_ data: Data) {
        guard !data.isEmpty else { return }
        append([UInt8](data))
    }

    public func append(_ string: String) {
        append(Data(string.utf8))
    }

    public func readFrom(cursor: Int64, limitBytes: Int) -> (chunk: String, nextCursor: Int64, truncatedHead: Bool) {
        let effectiveLimit: Int
        if limitBytes <= 0 {
            effectiveLimit = Self.defaultReadLimitBytes
        } else {
            effectiveLimit = min(Self.maxReadLimitBytes, limitBytes)
        }

        let extracted: (bytes: [UInt8], nextCursor: Int64, truncatedHead: Bool) = state.withLock { s in
            let cap = s.storage.count
            var truncatedHead = false
            var effectiveCursor = cursor
            if effectiveCursor < 0 { effectiveCursor = 0 }
            if effectiveCursor < s.startOffset {
                truncatedHead = true
                effectiveCursor = s.startOffset
            }
            if effectiveCursor >= s.totalWritten {
                return ([], s.totalWritten, truncatedHead)
            }

            let relStart = Int(effectiveCursor - s.startOffset)
            let available = s.count - relStart
            let toRead = min(available, effectiveLimit)
            guard toRead > 0 else {
                return ([], effectiveCursor, truncatedHead)
            }

            var out = [UInt8](repeating: 0, count: toRead)
            var readPos = (s.head + relStart) % cap
            for i in 0..<toRead {
                out[i] = s.storage[readPos]
                readPos += 1
                if readPos == cap { readPos = 0 }
            }
            return (out, effectiveCursor + Int64(toRead), truncatedHead)
        }

        return (
            String(decoding: extracted.bytes, as: UTF8.self),
            extracted.nextCursor,
            extracted.truncatedHead
        )
    }

    public func tailString(maxBytes: Int) -> String {
        guard maxBytes > 0 else { return "" }
        let bytes: [UInt8] = state.withLock { s in
            let cap = s.storage.count
            let toRead = min(s.count, maxBytes)
            guard toRead > 0 else { return [] }
            let relStart = s.count - toRead
            var out = [UInt8](repeating: 0, count: toRead)
            var readPos = (s.head + relStart) % cap
            for i in 0..<toRead {
                out[i] = s.storage[readPos]
                readPos += 1
                if readPos == cap { readPos = 0 }
            }
            return out
        }
        return String(decoding: bytes, as: UTF8.self)
    }

    public func snapshotString() -> String {
        tailString(maxBytes: capacity)
    }
}

/// Prefixes every line written from stderr with `[stderr] ` before appending to `ShellRingBuffer`.
private final class StderrTagLineWriter: Sendable {
    private let ring: ShellRingBuffer
    private let atLineStart = OSAllocatedUnfairLock(initialState: true)
    private let prefixBytes = Array(ShellANSIStripper.stderrLinePrefix.utf8)

    init(ring: ShellRingBuffer) {
        self.ring = ring
    }

    func write(_ bytes: [UInt8], count: Int) {
        guard count > 0 else { return }
        let out: [UInt8] = atLineStart.withLock { startFlag in
            var tagged: [UInt8] = []
            tagged.reserveCapacity(count + 32)
            for i in 0..<count {
                let b = bytes[i]
                if startFlag && b != 0x0A && b != 0x0D {
                    tagged.append(contentsOf: prefixBytes)
                    startFlag = false
                }
                tagged.append(b)
                if b == 0x0A {
                    startFlag = true
                }
            }
            return tagged
        }
        if !out.isEmpty {
            ring.append(out)
        }
    }
}

// MARK: - Managed Shell Session

private final class ManagedShellSession: Sendable {
    let id: String
    let botID: String
    let callID: String
    let approvalID: String
    let command: String
    let cwdDisplay: String
    let riskTier: ShellRiskTier
    let background: Bool
    let startedAt: Date
    let group: SpawnedProcessGroup
    let ring: ShellRingBuffer

    struct SessionState: Sendable {
        var status: String = "running" // "running" | "exited" | "stopped" | "timed_out"
        var exitCode: Int? = nil
        var finishedAt: Date? = nil
        var stopRequestedReason: String? = nil
        var completionWaiters: [CheckedContinuation<Void, Never>] = []
    }

    private let state = OSAllocatedUnfairLock(initialState: SessionState())
    private let reapLock = OSAllocatedUnfairLock(initialState: false)

    init(
        id: String,
        botID: String,
        callID: String,
        approvalID: String,
        command: String,
        cwdDisplay: String,
        riskTier: ShellRiskTier,
        background: Bool,
        startedAt: Date = Date(),
        group: SpawnedProcessGroup,
        ring: ShellRingBuffer
    ) {
        self.id = id
        self.botID = botID
        self.callID = callID
        self.approvalID = approvalID
        self.command = command
        self.cwdDisplay = cwdDisplay
        self.riskTier = riskTier
        self.background = background
        self.startedAt = startedAt
        self.group = group
        self.ring = ring
    }

    var isRunning: Bool {
        state.withLock { $0.status == "running" }
    }

    var finishedAt: Date? {
        state.withLock { $0.finishedAt }
    }

    func snapshotState() -> (status: String, exitCode: Int?, durationMs: Int64, running: Bool) {
        state.withLock { s in
            let end = s.finishedAt ?? Date()
            let elapsed = max(0, Int64((end.timeIntervalSince(startedAt) * 1000.0).rounded()))
            return (s.status, s.exitCode, elapsed, s.status == "running")
        }
    }

    /// Reaps the child leader via `waitpid(..., WNOHANG)` while capturing exact exit status
    /// and syncing `SpawnedProcessGroup.isLeaderReaped` without modifying `ShellRisk.swift`.
    func tryReapExitCodeNonBlocking() -> (reaped: Bool, exitCode: Int?) {
        reapLock.withLock { _ in
            if group.isLeaderReaped {
                return (true, nil)
            }
            var rawStatus: Int32 = 0
            let rc = Darwin.waitpid(group.pid, &rawStatus, WNOHANG)
            if rc == group.pid {
                // Synchronize SpawnedProcessGroup's internal leaderReaped flag (waitpid returns ECHILD).
                _ = group.pollReapLeader()
                return (true, Self.decodeWaitStatus(rawStatus))
            }
            if rc == -1 && errno == ECHILD {
                _ = group.pollReapLeader()
                return (true, nil)
            }
            return (false, nil)
        }
    }

    func markFinished(exitCode: Int?) {
        let waiters: [CheckedContinuation<Void, Never>] = state.withLock { s in
            guard s.finishedAt == nil else { return [] }
            s.finishedAt = Date()
            if let stopReason = s.stopRequestedReason {
                s.status = (stopReason == "timed_out") ? "timed_out" : "stopped"
                s.exitCode = exitCode ?? -1
            } else {
                s.status = "exited"
                s.exitCode = exitCode ?? 0
            }
            let list = s.completionWaiters
            s.completionWaiters.removeAll()
            return list
        }
        for waiter in waiters {
            waiter.resume()
        }
    }

    func stop(reason: String) async {
        let alreadyFinished: Bool = state.withLock { s in
            if s.finishedAt != nil {
                return true
            }
            if s.stopRequestedReason == nil {
                s.stopRequestedReason = reason
            }
            return false
        }
        guard !alreadyFinished else { return }

        await ProcessGroupRunner.terminateProcessGroup(group)
        await waitUntilDone()
    }

    func waitUntilDone() async {
        await withCheckedContinuation { continuation in
            let doneNow: Bool = state.withLock { s in
                if s.finishedAt != nil {
                    return true
                }
                s.completionWaiters.append(continuation)
                return false
            }
            if doneNow {
                continuation.resume()
            }
        }
    }

    private static func decodeWaitStatus(_ status: Int32) -> Int {
        let sig = status & 0x7F
        if sig == 0 {
            return Int((status >> 8) & 0xFF)
        }
        return -Int(sig)
    }
}

// MARK: - ShellToolManager (3 of 12: shell_exec, shell_output, shell_kill)

public struct ShellToolManagerConfig: Sendable {
    public let maxActiveSessions: Int
    public let ringBufferCapacityBytes: Int
    public let progressInterval: TimeInterval
    public let silentHeartbeatInterval: TimeInterval
    public let completedSessionTTL: TimeInterval
    public let defaultTimeoutSeconds: Int
    public let maxTimeoutSeconds: Int
    public let scratchDir: String?

    public init(
        maxActiveSessions: Int = 4,
        ringBufferCapacityBytes: Int = ShellRingBuffer.defaultCapacityBytes,
        progressInterval: TimeInterval = 0.25,
        silentHeartbeatInterval: TimeInterval = 1.0,
        completedSessionTTL: TimeInterval = 600.0,
        defaultTimeoutSeconds: Int = 30,
        maxTimeoutSeconds: Int = 600,
        scratchDir: String? = nil
    ) {
        self.maxActiveSessions = max(1, maxActiveSessions)
        self.ringBufferCapacityBytes = max(4096, ringBufferCapacityBytes)
        self.progressInterval = max(0.01, progressInterval)
        self.silentHeartbeatInterval = max(0.02, silentHeartbeatInterval)
        self.completedSessionTTL = max(0.5, completedSessionTTL)
        self.defaultTimeoutSeconds = max(1, defaultTimeoutSeconds)
        self.maxTimeoutSeconds = max(self.defaultTimeoutSeconds, maxTimeoutSeconds)
        self.scratchDir = scratchDir
    }
}

/// Manages `shell_exec`, `shell_output`, and `shell_kill` with:
/// - Default `/bin/zsh` (`-c`) plus `auto`/`zsh`/`bash`/`sh` selection
/// - `FileSecurity` cwd containment (`requireDir: true`)
/// - `ShellRisk.analyze` + `ShellExecutionGuard.validateApproval` dual-token gate
/// - `ShellRisk.sanitizeShellEnv` (strips secrets & `__CFBundleIdentifier`)
/// - Concurrent stdout + stderr POSIX pipe draining (zero 64 KiB pipe deadlock)
/// - Max 4 active sessions, 2 MiB ring buffer, `[stderr] ` tagging, ANSI stripping
/// - 250ms throttled `tool_progress` + 1s silent heartbeat
/// - Strict `bot_id` ownership isolation + `-pgid` process tree kill + 10-minute completed TTL
public actor ShellToolManager {
    public static let progressTailMaxBytes = 4 * 1024
    public static let outputPreviewMaxRunes = 4_000

    private let config: ShellToolManagerConfig
    private var sessions: [String: ManagedShellSession] = [:]

    public init(config: ShellToolManagerConfig = ShellToolManagerConfig()) {
        self.config = config
    }

    // MARK: - Session Inspection & Lifecycle

    public func activeSessionCount() -> Int {
        pruneExpiredSessions()
        return sessions.values.filter(\.isRunning).count
    }

    public func totalTrackedSessionCount() -> Int {
        pruneExpiredSessions()
        return sessions.count
    }

    /// Cancels only foreground `shell_exec` sessions (used on transient WS disconnects so
    /// background sessions remain alive and queryable via `shell_output` after reconnect).
    public func cancelForegroundSessions() async {
        let foreground = sessions.values.filter { !$0.background && $0.isRunning }
        for sess in foreground {
            await sess.stop(reason: "canceled")
        }
    }

    /// Cancels active sessions matching `callID` or `approvalID`.
    @discardableResult
    public func killMatching(callID: String?, approvalID: String?) async -> Bool {
        let trimmedCall = callID?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let trimmedApproval = approvalID?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        var matched: [ManagedShellSession] = []
        for sess in sessions.values {
            if !trimmedApproval.isEmpty && sess.approvalID == trimmedApproval {
                matched.append(sess)
            } else if !trimmedCall.isEmpty && sess.callID == trimmedCall {
                matched.append(sess)
            }
        }
        guard !matched.isEmpty else { return false }
        for sess in matched {
            await sess.stop(reason: "canceled")
        }
        return true
    }

    /// Terminates ALL foreground and background shell sessions and waits for `-pgid` exit
    /// (zero orphan processes).
    public func shutdownAll() async {
        let all = Array(sessions.values)
        sessions.removeAll()
        for sess in all {
            await sess.stop(reason: "shutdown")
        }
    }

    // MARK: - 10. shell_exec

    public func executeShellExec(
        policy: LocalToolsRuntimePolicy,
        request: WSToolInvokePayload,
        onProgress: @escaping @Sendable (WSToolProgressPayload) -> Void
    ) async -> WSToolResultPayload {
        pruneExpiredSessions()

        if Task.isCancelled {
            return .failure(for: request, code: "canceled", message: "Shell execution was canceled.")
        }
        guard policy.allowShellExec else {
            return .failure(
                for: request,
                code: "permission_denied",
                message: "Local shell execution is disabled in Settings."
            )
        }

        struct ShellExecArgs: Decodable {
            let command: String?
            let cwd: String?
            let timeoutSeconds: Int?
            let background: Bool?
            let shell: String?

            enum CodingKeys: String, CodingKey {
                case command
                case cwd
                case timeoutSeconds = "timeout_seconds"
                case background
                case shell
            }
        }

        let args: ShellExecArgs
        do {
            args = try request.decodeArguments(ShellExecArgs.self)
        } catch {
            return .failure(for: request, code: "invalid_args", message: "Invalid shell_exec arguments.")
        }

        let command = (args.command ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        guard !command.isEmpty else {
            return .failure(for: request, code: "invalid_args", message: "Missing required argument: command.")
        }

        // 1. Static risk analysis + client-side dual-token execution guard.
        let analysis = ShellRisk.analyze(command)
        do {
            try ShellExecutionGuard.validateApproval(
                risk: analysis.tier,
                approvalMode: policy.normalizedPermissionMode,
                approvalID: request.approvalID,
                approvalToken: request.approvalToken,
                confirmHighRiskShell: policy.confirmHighRiskShell
            )
        } catch let approvalError as ShellApprovalError {
            return .failure(
                for: request,
                code: approvalError.protocolErrorCode,
                message: approvalError.userMessage
            )
        } catch {
            return .failure(
                for: request,
                code: "approval_required",
                message: "Explicit user approval is required to run local shell commands."
            )
        }

        // 2. Working directory containment validation via FileSecurity (requireDir: true).
        let (absCWD, relCWD): (String, String)
        switch resolveWorkingDirectory(policy: policy, rawCWD: args.cwd) {
        case .success(let resolved):
            absCWD = resolved.abs
            relCWD = resolved.display
        case .failure(let cwdFailure):
            return .failure(for: request, code: cwdFailure.code, message: cwdFailure.message)
        }

        // 3. Enforce max active session quota (4 sessions max).
        let runningCount = sessions.values.filter(\.isRunning).count
        if runningCount >= config.maxActiveSessions {
            return .failure(
                for: request,
                code: "session_limit_exceeded",
                message: "Maximum concurrent shell session limit (\(config.maxActiveSessions)) reached."
            )
        }

        // 4. Resolve shell executable (defaults to /bin/zsh).
        let (shellPath, shellName): (String, String)
        switch Self.resolveShellExecutable(requested: args.shell) {
        case .success(let pair):
            shellPath = pair.path
            shellName = pair.name
        case .failure(let reason):
            return .failure(for: request, code: "shell_unavailable", message: reason.message)
        }

        // 5. Create independent POSIX pipes for stdout and stderr (with FD_CLOEXEC) so both
        //    streams drain concurrently without ever hitting the 64 KiB OS pipe buffer deadlock.
        let stdoutPipe: (readFD: Int32, writeFD: Int32)
        let stderrPipe: (readFD: Int32, writeFD: Int32)
        do {
            stdoutPipe = try Self.makePipe()
            do {
                stderrPipe = try Self.makePipe()
            } catch {
                _ = Darwin.close(stdoutPipe.readFD)
                _ = Darwin.close(stdoutPipe.writeFD)
                throw error
            }
        } catch {
            return .failure(for: request, code: "exec_start_failed", message: "Failed to create process output pipes.")
        }

        let sanitizedEnv = ShellRisk.sanitizeShellEnv(
            ProcessInfo.processInfo.environment,
            scratchDir: config.scratchDir
        )

        let group: SpawnedProcessGroup
        do {
            group = try ProcessGroupRunner.spawnShell(
                command: command,
                shellPath: shellPath,
                workingDirectory: absCWD,
                environment: sanitizedEnv,
                sanitizeEnvironment: false, // Already sanitized with scratchDir above.
                stdoutFD: stdoutPipe.writeFD,
                stderrFD: stderrPipe.writeFD
            )
        } catch {
            _ = Darwin.close(stdoutPipe.readFD)
            _ = Darwin.close(stdoutPipe.writeFD)
            _ = Darwin.close(stderrPipe.readFD)
            _ = Darwin.close(stderrPipe.writeFD)
            return .failure(for: request, code: "exec_start_failed", message: "Failed to spawn shell process.")
        }

        // Close parent write ends immediately so EOF is observed promptly when child process exits.
        _ = Darwin.close(stdoutPipe.writeFD)
        _ = Darwin.close(stderrPipe.writeFD)

        let ring = ShellRingBuffer(capacity: config.ringBufferCapacityBytes)
        let sessionID = "sh_" + UUID().uuidString.replacingOccurrences(of: "-", with: "").prefix(8).lowercased()
        let isBackground = args.background ?? false
        let session = ManagedShellSession(
            id: sessionID,
            botID: request.botID?.trimmingCharacters(in: .whitespacesAndNewlines) ?? "",
            callID: request.callID.trimmingCharacters(in: .whitespacesAndNewlines),
            approvalID: request.approvalID?.trimmingCharacters(in: .whitespacesAndNewlines) ?? "",
            command: command,
            cwdDisplay: relCWD,
            riskTier: analysis.tier,
            background: isBackground,
            startedAt: Date(),
            group: group,
            ring: ring
        )

        sessions[sessionID] = session
        Self.startConcurrentPipeDrainersAndReaper(
            session: session,
            stdoutReadFD: stdoutPipe.readFD,
            stderrReadFD: stderrPipe.readFD
        )

        // Background mode returns session handle immediately and keeps session tracked for 10 min TTL.
        if isBackground {
            let summary = "Started background shell session \(sessionID) (\(shellName))"
            let payloadDict: [String: JSONValue] = [
                "ok": .bool(true),
                "session_id": .string(sessionID),
                "status": .string("running"),
                "cwd": .string(relCWD),
                "shell": .string(shellName),
                "shell_risk_tier": .string(analysis.tier.rawValue),
                "summary": .string(summary),
            ]
            let jsonContent = Self.encodeJSONString(payloadDict)
            return WSToolResultPayload(
                callID: request.callID,
                approvalID: request.approvalID,
                toolName: request.toolName,
                ok: true,
                summary: summary,
                content: jsonContent,
                sessionID: sessionID,
                shellRiskTier: analysis.tier.rawValue,
                durationMs: session.snapshotState().durationMs
            )
        }

        // Foreground mode: stream throttled 250ms tool_progress (+ 1s silent heartbeat), enforce timeout & cancel.
        defer {
            sessions.removeValue(forKey: sessionID)
        }

        let effectiveTimeoutSec: Int
        if let explicitSec = args.timeoutSeconds, explicitSec > 0 {
            effectiveTimeoutSec = min(config.maxTimeoutSeconds, explicitSec)
        } else if let timeoutMs = request.timeoutMs, timeoutMs > 0 {
            effectiveTimeoutSec = min(config.maxTimeoutSeconds, max(1, (timeoutMs + 999) / 1000))
        } else {
            effectiveTimeoutSec = config.defaultTimeoutSeconds
        }

        let stoppedReason = await monitorForegroundSession(
            session: session,
            request: request,
            timeoutSeconds: effectiveTimeoutSec,
            onProgress: onProgress
        )

        let snap = session.snapshotState()
        let rawOutput = ShellANSIStripper.strip(ring.snapshotString())
        let (truncatedContent, contentTruncated) = FileTextUtilities.truncateUTF83070(
            rawOutput,
            maxRunes: FileTextUtilities.maxLocalRawOutputRunes
        )
        let (outputPreview, previewTruncated) = FileTextUtilities.truncateUTF83070(
            rawOutput,
            maxRunes: Self.outputPreviewMaxRunes
        )
        let anyTruncated = contentTruncated || previewTruncated

        if stoppedReason == "timed_out" || snap.status == "timed_out" {
            let msg = "Command exceeded timeout of \(effectiveTimeoutSec)s and process tree was terminated."
            return WSToolResultPayload(
                callID: request.callID,
                approvalID: request.approvalID,
                toolName: request.toolName,
                ok: false,
                errorCode: "timeout",
                errorMessage: msg,
                summary: msg,
                content: truncatedContent.isEmpty ? msg : truncatedContent,
                exitCode: snap.exitCode,
                shellRiskTier: analysis.tier.rawValue,
                outputPreview: outputPreview,
                outputTruncated: anyTruncated,
                durationMs: snap.durationMs
            )
        }

        if stoppedReason == "canceled" || snap.status == "stopped" {
            let msg = "Command execution was stopped."
            return WSToolResultPayload(
                callID: request.callID,
                approvalID: request.approvalID,
                toolName: request.toolName,
                ok: false,
                errorCode: "stopped",
                errorMessage: msg,
                summary: "Stopped",
                content: truncatedContent.isEmpty ? msg : truncatedContent,
                exitCode: snap.exitCode,
                shellRiskTier: analysis.tier.rawValue,
                outputPreview: outputPreview,
                outputTruncated: anyTruncated,
                durationMs: snap.durationMs
            )
        }

        let codeVal = snap.exitCode ?? 0
        if codeVal != 0 {
            let msg = "Command failed (exit code \(codeVal), duration \(snap.durationMs)ms)"
            return WSToolResultPayload(
                callID: request.callID,
                approvalID: request.approvalID,
                toolName: request.toolName,
                ok: false,
                errorCode: "non_zero_exit",
                errorMessage: msg,
                summary: msg,
                content: truncatedContent.isEmpty ? msg : truncatedContent,
                exitCode: snap.exitCode,
                shellRiskTier: analysis.tier.rawValue,
                outputPreview: outputPreview,
                outputTruncated: anyTruncated,
                durationMs: snap.durationMs
            )
        }

        let summary = "Command succeeded (exit code 0, duration \(snap.durationMs)ms)"
        return WSToolResultPayload(
            callID: request.callID,
            approvalID: request.approvalID,
            toolName: request.toolName,
            ok: true,
            summary: summary,
            content: truncatedContent.isEmpty ? "(command completed with no output)" : truncatedContent,
            exitCode: snap.exitCode,
            shellRiskTier: analysis.tier.rawValue,
            outputPreview: outputPreview,
            outputTruncated: anyTruncated,
            durationMs: snap.durationMs
        )
    }

    // MARK: - 11. shell_output

    public func executeShellOutput(
        policy: LocalToolsRuntimePolicy,
        request: WSToolInvokePayload
    ) -> WSToolResultPayload {
        pruneExpiredSessions()

        guard policy.allowShellExec else {
            return .failure(for: request, code: "permission_denied", message: "Local shell execution is disabled in Settings.")
        }

        struct OutputArgs: Decodable {
            let sessionID: String?
            let cursor: Int64?
            let limitBytes: Int?

            enum CodingKeys: String, CodingKey {
                case sessionID = "session_id"
                case cursor
                case limitBytes = "limit_bytes"
            }
        }

        let args: OutputArgs
        do {
            args = try request.decodeArguments(OutputArgs.self)
        } catch {
            return .failure(for: request, code: "invalid_args", message: "Invalid shell_output arguments.")
        }

        let sessionID = (args.sessionID ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        guard !sessionID.isEmpty else {
            return .failure(for: request, code: "invalid_args", message: "Missing required argument: session_id.")
        }

        guard let session = sessions[sessionID] else {
            return .failure(for: request, code: "session_not_found", message: "Shell session \(sessionID) was not found or expired.")
        }

        if !isAuthorizedOwner(session: session, callerBotID: request.botID) {
            return .failure(
                for: request,
                code: "permission_denied",
                message: "Cannot read output from a shell session owned by another bot."
            )
        }

        let cursor = args.cursor ?? 0
        let limitBytes = args.limitBytes ?? ShellRingBuffer.defaultReadLimitBytes
        let (rawChunk, nextCursor, truncatedHead) = session.ring.readFrom(cursor: cursor, limitBytes: limitBytes)
        let cleanChunk = ShellANSIStripper.strip(rawChunk)
        let snap = session.snapshotState()

        var payload: [String: JSONValue] = [
            "ok": .bool(true),
            "session_id": .string(session.id),
            "status": .string(snap.status),
            "running": .bool(snap.running),
            "cursor": .int(cursor),
            "next_cursor": .int(nextCursor),
            "truncated_head": .bool(truncatedHead),
            "output": .string(cleanChunk),
            "elapsed_ms": .int(snap.durationMs),
        ]
        if let code = snap.exitCode {
            payload["exit_code"] = .int(Int64(code))
        }

        return WSToolResultPayload(
            callID: request.callID,
            approvalID: request.approvalID,
            toolName: request.toolName,
            ok: true,
            summary: "Read output from shell session \(session.id) (status: \(snap.status))",
            content: Self.encodeJSONString(payload),
            exitCode: snap.exitCode,
            sessionID: session.id,
            durationMs: snap.durationMs
        )
    }

    // MARK: - 12. shell_kill

    public func executeShellKill(
        policy: LocalToolsRuntimePolicy,
        request: WSToolInvokePayload
    ) async -> WSToolResultPayload {
        pruneExpiredSessions()

        guard policy.allowShellExec else {
            return .failure(for: request, code: "permission_denied", message: "Local shell execution is disabled in Settings.")
        }

        struct KillArgs: Decodable {
            let sessionID: String?

            enum CodingKeys: String, CodingKey {
                case sessionID = "session_id"
            }
        }

        let args: KillArgs
        do {
            args = try request.decodeArguments(KillArgs.self)
        } catch {
            return .failure(for: request, code: "invalid_args", message: "Invalid shell_kill arguments.")
        }

        let sessionID = (args.sessionID ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        guard !sessionID.isEmpty else {
            return .failure(for: request, code: "invalid_args", message: "Missing required argument: session_id.")
        }

        guard let session = sessions[sessionID] else {
            return .failure(for: request, code: "session_not_found", message: "Shell session \(sessionID) was not found or already cleaned up.")
        }

        if !isAuthorizedOwner(session: session, callerBotID: request.botID) {
            return .failure(
                for: request,
                code: "permission_denied",
                message: "Cannot terminate a shell session owned by another bot."
            )
        }

        await session.stop(reason: "stopped")
        let snap = session.snapshotState()

        var payload: [String: JSONValue] = [
            "ok": .bool(true),
            "session_id": .string(session.id),
            "stopped": .bool(true),
            "status": .string(snap.status),
            "elapsed_ms": .int(snap.durationMs),
        ]
        if let code = snap.exitCode {
            payload["exit_code"] = .int(Int64(code))
        }

        return WSToolResultPayload(
            callID: request.callID,
            approvalID: request.approvalID,
            toolName: request.toolName,
            ok: true,
            summary: "Stopped shell session \(session.id)",
            content: Self.encodeJSONString(payload),
            exitCode: snap.exitCode,
            sessionID: session.id,
            durationMs: snap.durationMs
        )
    }

    // MARK: - Foreground Progress & Timeout Monitor

    private func monitorForegroundSession(
        session: ManagedShellSession,
        request: WSToolInvokePayload,
        timeoutSeconds: Int,
        onProgress: @escaping @Sendable (WSToolProgressPayload) -> Void
    ) async -> String {
        let progressInterval = min(config.progressInterval, config.silentHeartbeatInterval)
        let silentHeartbeat = config.silentHeartbeatInterval
        let deadline = Date().addingTimeInterval(TimeInterval(timeoutSeconds))

        let progressTracker = OSAllocatedUnfairLock(
            initialState: (lastWritten: Int64(-1), lastEmit: session.startedAt)
        )

        func emitProgress(force: Bool) {
            let now = Date()
            let written = session.ring.totalWritten
            let shouldEmit = progressTracker.withLock { st -> Bool in
                if !force && written == st.lastWritten {
                    if now.timeIntervalSince(st.lastEmit) < silentHeartbeat {
                        return false
                    }
                }
                st.lastWritten = written
                st.lastEmit = now
                return true
            }
            guard shouldEmit else { return }

            let tail = ShellANSIStripper.strip(session.ring.tailString(maxBytes: Self.progressTailMaxBytes))
            let elapsedMs = max(0, Int64((now.timeIntervalSince(session.startedAt) * 1000.0).rounded()))
            onProgress(WSToolProgressPayload(
                callID: request.callID,
                approvalID: request.approvalID,
                toolName: request.toolName,
                status: "running",
                outputTail: tail,
                elapsedMs: elapsedMs
            ))
        }

        let tickerTask = Task {
            let stepNs = UInt64(max(0.01, progressInterval) * 1_000_000_000.0)
            while !Task.isCancelled && session.isRunning {
                do {
                    try await Task.sleep(nanoseconds: stepNs)
                } catch {
                    break
                }
                guard !Task.isCancelled && session.isRunning else { break }
                emitProgress(force: false)
            }
        }

        let outcome = await withTaskGroup(of: String.self) { group -> String in
            group.addTask {
                await session.waitUntilDone()
                return ""
            }
            group.addTask {
                let remaining = max(0.01, deadline.timeIntervalSinceNow)
                do {
                    try await Task.sleep(nanoseconds: UInt64(remaining * 1_000_000_000.0))
                    return "timed_out"
                } catch {
                    return "canceled"
                }
            }
            let first = await group.next() ?? ""
            group.cancelAll()
            return first
        }

        tickerTask.cancel()
        _ = await tickerTask.value

        var stoppedReason = outcome
        if Task.isCancelled && stoppedReason.isEmpty {
            stoppedReason = "canceled"
        }

        if stoppedReason == "timed_out" || stoppedReason == "canceled" {
            await session.stop(reason: stoppedReason)
        } else {
            let snap = session.snapshotState()
            let written = session.ring.totalWritten
            let lastWritten = progressTracker.withLock { $0.lastWritten }
            if snap.status == "exited" && written > 0 && written > lastWritten {
                emitProgress(force: true)
            }
        }
        return stoppedReason
    }

    // MARK: - Concurrent Pipe Draining & Process Reaping (Anti-64 KiB Deadlock)

    private static func startConcurrentPipeDrainersAndReaper(
        session: ManagedShellSession,
        stdoutReadFD: Int32,
        stderrReadFD: Int32
    ) {
        let ioGroup = DispatchGroup()
        let ring = session.ring

        // Dedicated concurrent stdout reader thread.
        ioGroup.enter()
        DispatchQueue.global(qos: .userInitiated).async {
            defer {
                _ = Darwin.close(stdoutReadFD)
                ioGroup.leave()
            }
            var buf = [UInt8](repeating: 0, count: 16 * 1024)
            while true {
                let n: Int = buf.withUnsafeMutableBytes { raw in
                    guard let base = raw.baseAddress else { return 0 }
                    while true {
                        let rc = Darwin.read(stdoutReadFD, base, raw.count)
                        if rc < 0 && errno == EINTR { continue }
                        return rc
                    }
                }
                if n <= 0 { break }
                ring.append(buf, count: n)
            }
        }

        // Dedicated concurrent stderr reader thread (simultaneous with stdout to prevent pipe deadlock).
        ioGroup.enter()
        DispatchQueue.global(qos: .userInitiated).async {
            defer {
                _ = Darwin.close(stderrReadFD)
                ioGroup.leave()
            }
            let tagger = StderrTagLineWriter(ring: ring)
            var buf = [UInt8](repeating: 0, count: 16 * 1024)
            while true {
                let n: Int = buf.withUnsafeMutableBytes { raw in
                    guard let base = raw.baseAddress else { return 0 }
                    while true {
                        let rc = Darwin.read(stderrReadFD, base, raw.count)
                        if rc < 0 && errno == EINTR { continue }
                        return rc
                    }
                }
                if n <= 0 { break }
                tagger.write(buf, count: n)
            }
        }

        // Process reaper waits for child exit (via kqueue NOTE_EXIT + waitpid WNOHANG) AND
        // waits for both pipe readers to flush EOF before marking the session done.
        DispatchQueue.global(qos: .userInitiated).async {
            var capturedExitCode: Int?
            while true {
                let attempt = session.tryReapExitCodeNonBlocking()
                if attempt.reaped {
                    capturedExitCode = attempt.exitCode
                    break
                }
                Self.waitForProcessExitEvent(pid: session.group.pid)
            }
            // Wait for both stdout and stderr pipes to reach EOF so zero tail bytes are lost.
            ioGroup.wait()
            session.markFinished(exitCode: capturedExitCode)
        }
    }

    private static func waitForProcessExitEvent(pid: pid_t) {
        let kq = Darwin.kqueue()
        if kq >= 0 {
            defer { _ = Darwin.close(kq) }
            var change = kevent64_s(
                ident: UInt64(pid),
                filter: Int16(EVFILT_PROC),
                flags: UInt16(EV_ADD | EV_ONESHOT),
                fflags: UInt32(NOTE_EXIT),
                data: 0,
                udata: 0,
                ext: (0, 0)
            )
            var event = kevent64_s()
            var timeout = timespec(tv_sec: 0, tv_nsec: 25_000_000)
            _ = Darwin.kevent64(kq, &change, 1, &event, 1, 0, &timeout)
        } else {
            Darwin.usleep(5_000)
        }
    }

    // MARK: - Private Helpers

    private struct CWDError: Error {
        let code: String
        let message: String
    }

    private struct ShellError: Error {
        let message: String
    }

    private func resolveWorkingDirectory(
        policy: LocalToolsRuntimePolicy,
        rawCWD: String?
    ) -> Result<(abs: String, display: String), CWDError> {
        let dirs = policy.resolvedAuthorizedDirs
        guard !dirs.isEmpty else {
            return .failure(CWDError(code: "no_authorized_dirs", message: FileSecurityError.noAuthorizedDirs.userMessage))
        }

        if let trimmed = rawCWD?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty {
            do {
                let res = try FileSecurity.resolveAndValidateFS(
                    dirs: dirs,
                    rawPath: trimmed,
                    options: ResolveOptions(allowNonExistent: false, requireDir: true)
                )
                return .success((abs: res.realPath, display: res.displayPath))
            } catch let secError as FileSecurityError {
                return .failure(CWDError(code: secError.protocolErrorCode, message: secError.userMessage))
            } catch {
                return .failure(CWDError(code: "path_denied", message: "Working directory validation failed."))
            }
        }

        // Default cwd: first existing authorized directory.
        for dir in dirs {
            if let res = try? FileSecurity.resolveAndValidateFS(
                dirs: dirs,
                rawPath: dir.alias,
                options: ResolveOptions(allowNonExistent: false, requireDir: true)
            ) {
                return .success((abs: res.realPath, display: res.displayPath))
            }
        }
        return .failure(CWDError(
            code: "directory_required",
            message: "No accessible authorized directory is available for shell working directory."
        ))
    }

    private static func resolveShellExecutable(requested: String?) -> Result<(path: String, name: String), ShellError> {
        let choice = (requested ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let candidates: [(path: String, name: String)]
        switch choice {
        case "", "auto", "zsh":
            candidates = [("/bin/zsh", "zsh"), ("/bin/bash", "bash"), ("/bin/sh", "sh")]
        case "bash":
            candidates = [("/bin/bash", "bash"), ("/bin/sh", "sh")]
        case "sh":
            candidates = [("/bin/sh", "sh")]
        default:
            return .failure(ShellError(message: "Unsupported shell on macOS: \(choice)."))
        }

        for candidate in candidates where Darwin.access(candidate.path, X_OK) == 0 {
            return .success(candidate)
        }
        return .failure(ShellError(message: "No executable POSIX shell found on this host."))
    }

    private static func makePipe() throws -> (readFD: Int32, writeFD: Int32) {
        var fds: [Int32] = [0, 0]
        guard Darwin.pipe(&fds) == 0 else {
            throw ProcessGroupError.spawnFailed(errno)
        }
        _ = Darwin.fcntl(fds[0], F_SETFD, FD_CLOEXEC)
        _ = Darwin.fcntl(fds[1], F_SETFD, FD_CLOEXEC)
        return (fds[0], fds[1])
    }

    private func isAuthorizedOwner(session: ManagedShellSession, callerBotID: String?) -> Bool {
        let owner = session.botID.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !owner.isEmpty else { return true }
        let caller = callerBotID?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        return owner == caller
    }

    private func pruneExpiredSessions() {
        let cutoff = Date().addingTimeInterval(-config.completedSessionTTL)
        for (id, sess) in sessions {
            if let finishedAt = sess.finishedAt, finishedAt < cutoff {
                sessions.removeValue(forKey: id)
            }
        }
    }

    private static func encodeJSONString(_ dict: [String: JSONValue]) -> String {
        guard let data = try? FairyJSON.encoder.encode(JSONValue.object(dict)),
              let str = String(data: data, encoding: .utf8)
        else {
            return "{}"
        }
        return str
    }
}
