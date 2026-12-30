import Darwin
import FairyCore
import Foundation
import os

// MARK: - Shell Risk Types

/// Deterministic 3-tier static shell risk classification aligned 1:1 with `shared/shellrisk`.
public enum ShellRiskTier: String, Sendable, Codable, Equatable, Hashable {
    case read = "read"
    case write = "write"
    case highRisk = "high_risk"

    public var label: String {
        ShellRisk.tierLabel(self)
    }

    fileprivate var rank: Int {
        switch self {
        case .read: return 1
        case .write: return 2
        case .highRisk: return 3
        }
    }
}

/// Deterministic static risk analysis result for a shell command.
public struct ShellRiskAnalysis: Sendable, Codable, Equatable {
    public let tier: ShellRiskTier
    public let label: String
    public let reasons: [String]

    enum CodingKeys: String, CodingKey {
        case tier = "shell_risk_tier"
        case label
        case reasons
    }

    public init(tier: ShellRiskTier, label: String, reasons: [String] = []) {
        self.tier = tier
        self.label = label
        self.reasons = reasons
    }
}

// MARK: - Client-Side Dual-Token Execution Guard

/// Structured rejection errors thrown by `ShellExecutionGuard.validateApproval`.
public enum ShellApprovalError: Error, Equatable, Sendable {
    case highRiskApprovalRequired
    case approvalRequired

    public var protocolErrorCode: String {
        switch self {
        case .highRiskApprovalRequired:
            return "high_risk_approval_required"
        case .approvalRequired:
            return "approval_required"
        }
    }

    public var userMessage: String {
        switch self {
        case .highRiskApprovalRequired:
            return "High-risk shell commands require explicit user confirmation before execution."
        case .approvalRequired:
            return "Tiered permission mode requires user confirmation before running local shell commands."
        }
    }
}

/// Client-side defense-in-depth dual-token approval guard executed immediately before `spawn`.
/// Mirrors `desktop/clienttools/shell.go:674-683`.
public enum ShellExecutionGuard {
    /// Validates that any `shell_exec` requiring approval carries BOTH non-empty `approvalID`
    /// and non-empty `approvalToken`. If either is empty or whitespace-only, throws a structured
    /// `ShellApprovalError`.
    public static func validateApproval(
        risk: ShellRiskTier,
        approvalMode: ClientPermissionMode,
        approvalID: String?,
        approvalToken: String?,
        confirmHighRiskShell: Bool = true
    ) throws {
        let trimmedID = approvalID?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let trimmedToken = approvalToken?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let hasApproval = !trimmedID.isEmpty && !trimmedToken.isEmpty

        if risk == .highRisk && confirmHighRiskShell && !hasApproval {
            throw ShellApprovalError.highRiskApprovalRequired
        }
        if approvalMode != .allowAll && !hasApproval {
            throw ShellApprovalError.approvalRequired
        }
    }
}

// MARK: - Environment Sanitization

/// Removes sensitive credentials, tokens, secrets, database URLs, dynamic loader injection vars,
/// and macOS `__CFBundleIdentifier` (preventing child processes from inheriting Fairy's TCC identity).
public func sanitizeShellEnv(_ env: [String: String]) -> [String: String] {
    ShellRisk.sanitizeShellEnv(env, scratchDir: nil)
}

// MARK: - Process Group Runner (`posix_spawn` + `POSIX_SPAWN_SETPGROUP` + `-pgid` Kill)

public enum ProcessGroupError: Error, Equatable, Sendable {
    case invalidExecutable(String)
    case spawnFailed(Int32)
}

/// Handle for a child process spawned as the leader of its own POSIX process group (`pgid == pid`).
/// Protects `leaderReaped` and `waitpid` transitions with `OSAllocatedUnfairLock` so a reaped PID
/// is never targeted by a stale `kill(pid, ...)` after OS PID recycling.
public final class SpawnedProcessGroup: Sendable, Equatable {
    public let pid: pid_t
    public let pgid: pid_t

    private struct ReapState: Sendable {
        var leaderReaped: Bool = false
        var groupTerminated: Bool = false
        var exitStatus: Int32?
    }

    private let state = OSAllocatedUnfairLock(initialState: ReapState())

    public init(pid: pid_t, pgid: pid_t? = nil) {
        self.pid = pid
        self.pgid = pgid ?? pid
    }

    public static func == (lhs: SpawnedProcessGroup, rhs: SpawnedProcessGroup) -> Bool {
        lhs.pid == rhs.pid && lhs.pgid == rhs.pgid
    }

    public var isLeaderReaped: Bool {
        state.withLock { $0.leaderReaped }
    }

    public var isGroupTerminated: Bool {
        state.withLock { $0.groupTerminated }
    }

    internal func markGroupTerminated() {
        state.withLock { $0.groupTerminated = true }
    }

    /// Non-blocking `waitpid(pid, &status, WNOHANG)` guarded by `OSAllocatedUnfairLock`.
    /// Never blocks while holding the lock.
    @discardableResult
    public func pollReapLeader() -> Bool {
        guard pid > 0 else { return false }
        return state.withLock { st in
            if st.leaderReaped {
                return true
            }
            var status: Int32 = 0
            let waited = Darwin.waitpid(pid, &status, WNOHANG)
            if waited == pid {
                st.leaderReaped = true
                st.exitStatus = status
                return true
            }
            if waited == -1 && errno == ECHILD {
                st.leaderReaped = true
                return true
            }
            return false
        }
    }

    /// Signals `pid` ONLY while `!leaderReaped`, preventing PID-reuse mis-signaling.
    internal func killLeaderIfUnreaped(_ signal: Int32) {
        guard pid > 0 else { return }
        state.withLock { st in
            guard !st.leaderReaped else { return }
            _ = Darwin.kill(pid, signal)
        }
    }

    /// Waits for `pid` to exit and reaps it without ever holding `OSAllocatedUnfairLock`
    /// during blocking waits (observes exit outside the lock via `kqueue` `EVFILT_PROC`/`NOTE_EXIT`
    /// with a short bounded timeout, and reaps solely via non-blocking `pollReapLeader()`).
    public func waitReapLeader() {
        guard pid > 0 else { return }
        while !pollReapLeader() {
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
                let rc = Darwin.kevent64(kq, &change, 1, &event, 1, 0, &timeout)
                if rc < 0 && errno == ESRCH {
                    continue
                }
            } else {
                Darwin.usleep(5_000)
            }
        }
    }
}

/// Spawns child commands into an isolated POSIX process group via `posix_spawn` + `POSIX_SPAWN_SETPGROUP`
/// (`pgroup = 0`) + `POSIX_SPAWN_CLOEXEC_DEFAULT` and terminates the entire process tree (`-pgid`) with
/// `SIGTERM` -> grace period -> `SIGKILL`.
public enum ProcessGroupRunner {
    public static let defaultGracePeriodNanoseconds: UInt64 = 350_000_000

    /// Spawns `executablePath` with `arguments` as its own process group leader (`pgid == pid`).
    /// All parent file descriptors are closed on exec via `POSIX_SPAWN_CLOEXEC_DEFAULT` except
    /// explicit `stdin` (`/dev/null`), `stdout` (`stdoutFD` or `/dev/null`), and `stderr` (`stderrFD` or `/dev/null`).
    public static func spawn(
        executablePath: String,
        arguments: [String],
        workingDirectory: String? = nil,
        environment: [String: String]? = nil,
        sanitizeEnvironment: Bool = true,
        stdoutFD: Int32? = nil,
        stderrFD: Int32? = nil
    ) throws -> SpawnedProcessGroup {
        let trimmedExec = executablePath.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmedExec.isEmpty else {
            throw ProcessGroupError.invalidExecutable(executablePath)
        }

        var attr: posix_spawnattr_t?
        let attrInitStatus = posix_spawnattr_init(&attr)
        guard attrInitStatus == 0 else {
            throw ProcessGroupError.spawnFailed(attrInitStatus)
        }
        defer { posix_spawnattr_destroy(&attr) }

        let setFlagsStatus = posix_spawnattr_setflags(
            &attr,
            Int16(POSIX_SPAWN_SETPGROUP | POSIX_SPAWN_CLOEXEC_DEFAULT)
        )
        guard setFlagsStatus == 0 else {
            throw ProcessGroupError.spawnFailed(setFlagsStatus)
        }
        let setPgroupStatus = posix_spawnattr_setpgroup(&attr, 0)
        guard setPgroupStatus == 0 else {
            throw ProcessGroupError.spawnFailed(setPgroupStatus)
        }

        var fileActions: posix_spawn_file_actions_t?
        let faInitStatus = posix_spawn_file_actions_init(&fileActions)
        guard faInitStatus == 0 else {
            throw ProcessGroupError.spawnFailed(faInitStatus)
        }
        defer { posix_spawn_file_actions_destroy(&fileActions) }

        if let cwd = workingDirectory?.trimmingCharacters(in: .whitespacesAndNewlines), !cwd.isEmpty {
            let chdirStatus = posix_spawn_file_actions_addchdir_np(&fileActions, cwd)
            guard chdirStatus == 0 else {
                throw ProcessGroupError.spawnFailed(chdirStatus)
            }
        }

        // Always bind STDIN to /dev/null so child commands never block on or read parent stdin.
        let stdinStatus = posix_spawn_file_actions_addopen(&fileActions, STDIN_FILENO, "/dev/null", O_RDONLY, 0)
        guard stdinStatus == 0 else {
            throw ProcessGroupError.spawnFailed(stdinStatus)
        }

        if let outFD = stdoutFD {
            let status: Int32
            if outFD == STDOUT_FILENO {
                status = posix_spawn_file_actions_addinherit_np(&fileActions, STDOUT_FILENO)
            } else {
                status = posix_spawn_file_actions_adddup2(&fileActions, outFD, STDOUT_FILENO)
            }
            guard status == 0 else {
                throw ProcessGroupError.spawnFailed(status)
            }
        } else {
            let status = posix_spawn_file_actions_addopen(&fileActions, STDOUT_FILENO, "/dev/null", O_WRONLY, 0)
            guard status == 0 else {
                throw ProcessGroupError.spawnFailed(status)
            }
        }

        if let errFD = stderrFD {
            let status: Int32
            if errFD == STDERR_FILENO {
                status = posix_spawn_file_actions_addinherit_np(&fileActions, STDERR_FILENO)
            } else {
                status = posix_spawn_file_actions_adddup2(&fileActions, errFD, STDERR_FILENO)
            }
            guard status == 0 else {
                throw ProcessGroupError.spawnFailed(status)
            }
        } else {
            let status = posix_spawn_file_actions_addopen(&fileActions, STDERR_FILENO, "/dev/null", O_WRONLY, 0)
            guard status == 0 else {
                throw ProcessGroupError.spawnFailed(status)
            }
        }

        let rawEnv = environment ?? ProcessInfo.processInfo.environment
        let effectiveEnv = sanitizeEnvironment ? sanitizeShellEnv(rawEnv) : rawEnv

        let argvStrings = [trimmedExec] + arguments
        var cArgv: [UnsafeMutablePointer<CChar>?] = argvStrings.map { strdup($0) }
        cArgv.append(nil)
        defer {
            for ptr in cArgv {
                if let ptr { free(ptr) }
            }
        }

        let envStrings = effectiveEnv.keys.sorted().map { "\($0)=\(effectiveEnv[$0] ?? "")" }
        var cEnvp: [UnsafeMutablePointer<CChar>?] = envStrings.map { strdup($0) }
        cEnvp.append(nil)
        defer {
            for ptr in cEnvp {
                if let ptr { free(ptr) }
            }
        }

        var childPID: pid_t = 0
        let spawnStatus = posix_spawn(&childPID, trimmedExec, &fileActions, &attr, &cArgv, &cEnvp)
        guard spawnStatus == 0 else {
            throw ProcessGroupError.spawnFailed(spawnStatus)
        }
        return SpawnedProcessGroup(pid: childPID, pgid: childPID)
    }

    /// Spawns a shell command (`shellPath -c command`) in an isolated process group.
    public static func spawnShell(
        command: String,
        shellPath: String = "/bin/sh",
        workingDirectory: String? = nil,
        environment: [String: String]? = nil,
        sanitizeEnvironment: Bool = true,
        stdoutFD: Int32? = nil,
        stderrFD: Int32? = nil
    ) throws -> SpawnedProcessGroup {
        try spawn(
            executablePath: shellPath,
            arguments: ["-c", command],
            workingDirectory: workingDirectory,
            environment: environment,
            sanitizeEnvironment: sanitizeEnvironment,
            stdoutFD: stdoutFD,
            stderrFD: stderrFD
        )
    }

    /// Reports whether any process in process group `pid` (`-pid`) still exists.
    public static func isProcessGroupAlive(pid: pid_t) -> Bool {
        guard pid > 0 else { return false }
        if Darwin.kill(-pid, 0) == 0 {
            return true
        }
        return errno == EPERM
    }

    /// Reports whether process `pid` still exists.
    public static func isProcessAlive(pid: pid_t) -> Bool {
        guard pid > 0 else { return false }
        if Darwin.kill(pid, 0) == 0 {
            return true
        }
        return errno == EPERM
    }

    /// Terminates the entire POSIX process group `-group.pgid` safely even inside a cancelled `Task`:
    /// sends `SIGTERM`, waits up to `gracePeriodNanoseconds` using an uncancellable timer (zero CPU spin),
    /// and escalates to `SIGKILL` on `-group.pgid` (only signalling `group.pid` when `!leaderReaped`),
    /// then reaps the leader cleanly.
    public static func terminateProcessGroup(
        _ group: SpawnedProcessGroup,
        gracePeriodNanoseconds: UInt64 = defaultGracePeriodNanoseconds
    ) async {
        let pgid = group.pgid
        guard group.pid > 0, pgid > 0 else { return }
        if group.isGroupTerminated {
            return
        }

        _ = Darwin.kill(-pgid, SIGTERM)

        let deadline = DispatchTime.now().uptimeNanoseconds &+ gracePeriodNanoseconds
        let pollStepNs: UInt64 = 15_000_000

        while true {
            let leaderReaped = group.pollReapLeader()
            if leaderReaped && !isProcessGroupAlive(pid: pgid) {
                group.markGroupTerminated()
                return
            }
            let now = DispatchTime.now().uptimeNanoseconds
            if now >= deadline {
                break
            }
            let sleepNs = min(pollStepNs, deadline - now)
            await uncancellableSleep(nanoseconds: sleepNs)
        }

        // Escalate to SIGKILL on the process group; only target leader PID directly if not yet reaped.
        if isProcessGroupAlive(pid: pgid) {
            _ = Darwin.kill(-pgid, SIGKILL)
        }
        group.killLeaderIfUnreaped(SIGKILL)

        if !group.isLeaderReaped {
            group.waitReapLeader()
        }

        // Brief uncancellable wait so kernel tears down any SIGKILLed grandchildren in the group.
        let killDeadline = DispatchTime.now().uptimeNanoseconds &+ 250_000_000
        while isProcessGroupAlive(pid: pgid) {
            let now = DispatchTime.now().uptimeNanoseconds
            if now >= killDeadline {
                break
            }
            await uncancellableSleep(nanoseconds: min(10_000_000, killDeadline - now))
        }
        if group.isLeaderReaped && !isProcessGroupAlive(pid: pgid) {
            group.markGroupTerminated()
        }
    }

    /// PID-based convenience overload delegating to the lock-protected `SpawnedProcessGroup` teardown.
    public static func terminateProcessGroup(
        pid: pid_t,
        gracePeriodNanoseconds: UInt64 = defaultGracePeriodNanoseconds
    ) async {
        guard pid > 0 else { return }
        await terminateProcessGroup(
            SpawnedProcessGroup(pid: pid, pgid: pid),
            gracePeriodNanoseconds: gracePeriodNanoseconds
        )
    }

    /// Sleeps for `nanoseconds` without short-circuiting when the calling Swift `Task` is cancelled.
    private static func uncancellableSleep(nanoseconds: UInt64) async {
        guard nanoseconds > 0 else { return }
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            let clamped = Int(min(nanoseconds, UInt64(Int.max)))
            DispatchQueue.global(qos: .userInitiated).asyncAfter(
                deadline: .now() + DispatchTimeInterval.nanoseconds(clamped)
            ) {
                continuation.resume()
            }
        }
    }
}

// MARK: - 1:1 ShellRisk Static Analyzer (`shared/shellrisk/shellrisk.go`)

private struct CompiledRegex: @unchecked Sendable {
    let regex: NSRegularExpression

    init(_ pattern: String) {
        do {
            self.regex = try NSRegularExpression(pattern: pattern, options: [])
        } catch {
            fatalError("Invalid static ShellRisk regex pattern: \(pattern) -> \(error)")
        }
    }

    func matches(_ text: String) -> Bool {
        let range = NSRange(location: 0, length: (text as NSString).length)
        return regex.firstMatch(in: text, options: [], range: range) != nil
    }

    func replacingMatches(in text: String, with template: String) -> String {
        let range = NSRange(location: 0, length: (text as NSString).length)
        return regex.stringByReplacingMatches(in: text, options: [], range: range, withTemplate: template)
    }
}

public enum ShellRisk {
    private static let maxAnalyzeDepth = 4
    private static let maxGroupNestingDepth = 32

    // Environment sanitization tables (exact mirror of desktop/clienttools/shell.go).
    private static let shellEnvBlockedPrefixes: [String] = [
        "AWS_",
        "OPENAI_",
        "ANTHROPIC_",
        "GEMINI_",
        "GOOGLE_",
        "AZURE_",
        "GITHUB_",
        "GITLAB_",
        "SLACK_",
        "STRIPE_",
        "FAIRY_",
        "VALKEY_",
        "DYLD_",
        "LD_",
    ]

    private static let shellEnvBlockedExact: Set<String> = [
        "DATABASE_URL",
        "REDIS_URL",
        "PGPASSWORD",
        "MYSQL_PWD",
        "__CFBUNDLEIDENTIFIER",
        // Defense-in-depth shell startup and interpreter hook injection variables.
        "BASH_ENV",
        "ENV",
        "PROMPT_COMMAND",
        "IFS",
        "ZDOTDIR",
        "PYTHONSTARTUP",
        "PYTHONPATH",
        "NODE_OPTIONS",
        "RUBYOPT",
        "PERL5OPT",
    ]

    private static let shellEnvBlockedSubstrings: [String] = [
        "_KEY",
        "_TOKEN",
        "_SECRET",
        "_PASSWORD",
        "_PASSWD",
        "_CREDENTIAL",
        "_PRIVATE",
        "APIKEY",
        "AUTH_TOKEN",
        "SESSION_SECRET",
    ]

    // Compiled regexes (1:1 mirror of shared/shellrisk/shellrisk.go).
    private static let reLineContinuation = CompiledRegex(#"\\\r?\n"#)
    private static let reSQLDestructive = CompiledRegex(
        #"(?i)\b(drop\s+(table|database|schema|index|view|trigger|function)|truncate\s+(table\s+)?[a-z0-9_."`]+|delete\s+from\s+[a-z0-9_."`]+\s*(?:$|;|"|'|\\))"#
    )
    private static let rePSDownloadExec = CompiledRegex(
        #"(?i)(invoke-expression|\biex\b|downloadstring|downloadfile|frombase64string|-enc(?:odedcommand)?\b)"#
    )
    private static let reSensitiveRawPath = CompiledRegex(
        #"(?i)(?:^|[\s"'=:@/\\])(~?/\.ssh\b|~/.aws\b|~/.kube\b|~/.gnupg\b|/etc/shadow\b|/etc/sudoers\b|/etc/passwd\b|%userprofile%[\\/]\.ssh\b|%appdata%[\\/].*keychain)"#
    )
    private static let reObfuscationPattern = CompiledRegex(
        #"(?i)(\$\{ifs\}|\$'[^']*\\(x[0-9a-f]{2}|u[0-9a-f]{4}|[0-7]{3})|\bbase64\b[^|;\n]*(-d|--decode|-D)[^;\n]*\|\s*(?:sh|bash|zsh|dash|ksh|fish|ash|eval|python[0-9.]*|perl[0-9.]*|ruby[0-9.]*|php[0-9.]*|node(?:js)?[0-9.]*)\b)"#
    )
    private static let reProcessSubExec = CompiledRegex(
        #"(?i)\b(bash|sh|zsh|dash|ash|source|\.)\s+<\(\s*(curl|wget|fetch)\b"#
    )
    private static let reWinRegHive = CompiledRegex(
        #"(?i)^(hklm|hkcu|hkcr|hku|hkcc|hkey_local_machine|hkey_current_user)[:\\]"#
    )
    private static let reEnvAssign = CompiledRegex(#"^[A-Za-z_][A-Za-z0-9_]*="#)
    private static let reRedirectNum = CompiledRegex(#"^[0-9&]*>>?\|?$"#)
    private static let reAwkDangerous = CompiledRegex(#"(?i)(\bsystem\s*\(|\bgetline\b|\|&?|\>\>?)"#)
    private static let reVerPython3 = CompiledRegex(#"^python3\.[0-9]+$"#)
    private static let reVerPython2 = CompiledRegex(#"^python2(\.[0-9]+)?$"#)
    private static let reVerPerl = CompiledRegex(#"^perl[0-9]+(\.[0-9]+)*$"#)
    private static let reVerRuby = CompiledRegex(#"^ruby[0-9]+(\.[0-9]+)*$"#)
    private static let reVerPHP = CompiledRegex(#"^php[0-9]+(\.[0-9]+)*$"#)
    private static let reVerNode = CompiledRegex(#"^node(?:js)?[0-9]*(\.[0-9]+)*$"#)

    private static let readOnlyCommands: Set<String> = [
        // POSIX read-only utilities
        "ls", "ll", "la", "pwd", "cat", "head", "tail",
        "less", "more", "wc", "grep", "egrep", "fgrep",
        "rg", "ag", "ack", "fd", "which", "whereis", "type",
        "file", "stat", "readlink", "realpath", "basename", "dirname",
        "uname", "hostname", "whoami", "id", "date", "cal",
        "uptime", "df", "du", "free", "ps",
        "echo", "printf", "true", "false", "test", "[",
        "uniq", "cut", "tr", "jq", "yq",
        "diff", "cmp", "comm", "md5", "md5sum", "sha256sum",
        "shasum", "tree", "hexdump", "strings", "nl", "fold",
        "column", "rev", "seq", "expr", "bc", "man", "help",
        "bat", "lsof", "ifconfig", "ip", "dig", "nslookup", "ping",
        // Windows cmd & PowerShell read-only utilities
        "dir", "ver", "where", "findstr", "fc", "comp",
        "get-childitem", "gci", "get-content", "gc", "get-location", "gl",
        "get-item", "gi", "select-string", "sls", "select-object", "select",
        "where-object", "measure-object", "measure", "format-table", "ft",
        "format-list", "fl", "sort-object", "test-path", "get-date",
        "get-process", "gps", "get-service", "gsv", "write-output", "write-host",
    ]

    // MARK: - Public API

    /// Returns the canonical risk tier label (`"read_only"`, `"file_write"`, `"high_risk"`).
    public static func tierLabel(_ tier: ShellRiskTier) -> String {
        switch tier {
        case .read: return "Read-only command"
        case .write: return "File-modifying command"
        case .highRisk: return "High-risk command"
        }
    }

    /// Reports whether `command` is classified as `high_risk`.
    public static func isHighRisk(_ command: String) -> Bool {
        analyze(command).tier == .highRisk
    }

    /// Performs deterministic, conservative static analysis over POSIX shell,
    /// Windows PowerShell, and Windows cmd commands.
    public static func analyze(_ command: String) -> ShellRiskAnalysis {
        analyzeDepth(command, depth: 0)
    }

    /// Reports whether an environment variable key is sensitive and must be stripped before spawn.
    public static func isSensitiveShellEnvKey(_ key: String) -> Bool {
        let upper = key.trimmingCharacters(in: .whitespacesAndNewlines).uppercased()
        if upper.isEmpty {
            return true
        }
        if shellEnvBlockedExact.contains(upper) {
            return true
        }
        for prefix in shellEnvBlockedPrefixes where upper.hasPrefix(prefix) {
            return true
        }
        for sub in shellEnvBlockedSubstrings where upper.contains(sub) {
            return true
        }
        return false
    }

    /// Strips sensitive variables and `__CFBundleIdentifier`, optionally overriding `TMPDIR`/`TMP`/`TEMP`.
    public static func sanitizeShellEnv(
        _ env: [String: String],
        scratchDir: String? = nil
    ) -> [String: String] {
        var out: [String: String] = [:]
        out.reserveCapacity(env.count + 3)
        let effectiveScratch = scratchDir?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""

        for (key, value) in env {
            if isSensitiveShellEnvKey(key) {
                continue
            }
            if !effectiveScratch.isEmpty {
                let upper = key.trimmingCharacters(in: .whitespacesAndNewlines).uppercased()
                if upper == "TMPDIR" || upper == "TMP" || upper == "TEMP" {
                    continue
                }
            }
            out[key] = value
        }
        if !effectiveScratch.isEmpty {
            out["TMPDIR"] = effectiveScratch
            out["TMP"] = effectiveScratch
            out["TEMP"] = effectiveScratch
        }
        return out
    }

    // MARK: - Core Analyzer

    private static func maxTier(_ a: ShellRiskTier, _ b: ShellRiskTier) -> ShellRiskTier {
        b.rank > a.rank ? b : a
    }

    private static func analyzeDepth(_ command: String, depth: Int) -> ShellRiskAnalysis {
        var tier: ShellRiskTier = .read
        var reasons: [String] = []

        func addRisk(_ t: ShellRiskTier, _ reason: String) {
            tier = maxTier(tier, t)
            if !reason.isEmpty && !reasons.contains(reason) {
                reasons.append(reason)
            }
        }

        if depth > maxAnalyzeDepth {
            addRisk(.highRisk, "excessive nested command substitution depth")
            return ShellRiskAnalysis(tier: tier, label: tierLabel(tier), reasons: reasons)
        }

        let trimmed = command.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmed.isEmpty {
            return ShellRiskAnalysis(tier: tier, label: tierLabel(tier), reasons: reasons)
        }

        // Control characters / NUL bytes suggest evasion or binary payload injection.
        for scalar in trimmed.unicodeScalars {
            let v = scalar.value
            if v == 0 || (v < 0x20 && v != 0x09 && v != 0x0A && v != 0x0D) || v == 0x7f {
                addRisk(.highRisk, "contains NUL or control characters")
                break
            }
        }

        // Normalize backslash-newline line continuations on a copy for raw pattern checks.
        let joinedRaw = reLineContinuation.replacingMatches(in: trimmed, with: "")

        if reObfuscationPattern.matches(trimmed) || reObfuscationPattern.matches(joinedRaw) {
            addRisk(.highRisk, "obfuscated or decoded shell execution")
        }
        if reProcessSubExec.matches(trimmed) || reProcessSubExec.matches(joinedRaw) {
            addRisk(.highRisk, "remote download executed via process substitution")
        }
        if reSQLDestructive.matches(trimmed) || reSQLDestructive.matches(joinedRaw) {
            addRisk(.highRisk, "destructive SQL statement (DROP/TRUNCATE/unfiltered DELETE)")
        }
        if rePSDownloadExec.matches(trimmed) || rePSDownloadExec.matches(joinedRaw) {
            addRisk(.highRisk, "PowerShell dynamic/encoded execution (IEX/EncodedCommand)")
        }
        if reSensitiveRawPath.matches(trimmed) || reSensitiveRawPath.matches(joinedRaw) {
            addRisk(.highRisk, "references sensitive system or credential path")
        }

        let lex = tokenizeShell(trimmed)
        if !lex.syntaxErr.isEmpty {
            addRisk(.highRisk, "malformed or unclosed shell syntax: \(lex.syntaxErr)")
        }
        for af in lex.arithFlags {
            addRisk(.highRisk, af)
        }

        for sub in lex.subshells {
            let subRes = analyzeDepth(sub, depth: depth + 1)
            if subRes.tier != .read {
                for r in subRes.reasons {
                    addRisk(subRes.tier, "subshell: \(r)")
                }
                addRisk(subRes.tier, "")
            }
        }

        for ps in lex.procSubs {
            addRisk(.highRisk, "process substitution <(...) or >(...)")
            if !ps.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                let subRes = analyzeDepth(ps, depth: depth + 1)
                for r in subRes.reasons {
                    addRisk(maxTier(.highRisk, subRes.tier), "process substitution: \(r)")
                }
            }
        }

        let (streamTier, streamReasons, _) = analyzeTokenStream(lex.tokens, depth: depth, groupDepth: 0)
        for r in streamReasons {
            addRisk(streamTier, r)
        }
        if streamTier != .read {
            addRisk(streamTier, "")
        }

        return ShellRiskAnalysis(tier: tier, label: tierLabel(tier), reasons: reasons)
    }

    // MARK: - Lexer / Tokenizer (UTF-8 Byte Isomorphic to Go)

    private enum TokenKind {
        case word
        case op
    }

    private struct ShellToken {
        let kind: TokenKind
        let raw: String
        let text: String
        let quoted: Bool
    }

    private struct LexResult {
        let tokens: [ShellToken]
        let subshells: [String]
        let procSubs: [String]
        let arithFlags: [String]
        let syntaxErr: String
    }

    private static func bytesToString(_ bytes: [UInt8]) -> String {
        String(decoding: bytes, as: UTF8.self)
    }

    private static func sliceToString(_ bytes: [UInt8], _ start: Int, _ end: Int) -> String {
        guard start < end else { return "" }
        return String(decoding: bytes[start..<end], as: UTF8.self)
    }

    private static func tokenizeShell(_ input: String) -> LexResult {
        let bytes = Array(input.utf8)
        let n = bytes.count

        var tokens: [ShellToken] = []
        var subshells: [String] = []
        var procSubs: [String] = []
        var arithFlags: [String] = []
        var syntaxErr = ""

        var cur: [UInt8] = []
        var curRaw: [UInt8] = []
        var inWord = false
        var wordQuoted = false

        func flushWord() {
            if !inWord { return }
            tokens.append(ShellToken(
                kind: .word,
                raw: bytesToString(curRaw),
                text: bytesToString(cur),
                quoted: wordQuoted
            ))
            cur.removeAll(keepingCapacity: true)
            curRaw.removeAll(keepingCapacity: true)
            inWord = false
            wordQuoted = false
        }

        var i = 0
        while i < n {
            let c = bytes[i]

            // Whitespace separates words; newline acts as a command separator.
            if c == UInt8(ascii: " ") || c == UInt8(ascii: "\t") || c == UInt8(ascii: "\r") {
                flushWord()
                i += 1
                continue
            }
            if c == UInt8(ascii: "\n") {
                flushWord()
                tokens.append(ShellToken(kind: .op, raw: "\n", text: "\n", quoted: false))
                i += 1
                continue
            }

            // Shell comment starting at word boundary (# ... until newline).
            if c == UInt8(ascii: "#") && !inWord {
                while i < n && bytes[i] != UInt8(ascii: "\n") {
                    i += 1
                }
                continue
            }

            // Operators (outside quotes).
            if c == UInt8(ascii: ";") {
                flushWord()
                tokens.append(ShellToken(kind: .op, raw: ";", text: ";", quoted: false))
                i += 1
                continue
            }
            if c == UInt8(ascii: "|") {
                flushWord()
                if i + 1 < n && bytes[i + 1] == UInt8(ascii: "|") {
                    tokens.append(ShellToken(kind: .op, raw: "||", text: "||", quoted: false))
                    i += 2
                } else if i + 1 < n && bytes[i + 1] == UInt8(ascii: "&") {
                    tokens.append(ShellToken(kind: .op, raw: "|&", text: "|&", quoted: false))
                    i += 2
                } else {
                    tokens.append(ShellToken(kind: .op, raw: "|", text: "|", quoted: false))
                    i += 1
                }
                continue
            }
            if c == UInt8(ascii: "&") {
                if inWord && cur.last == UInt8(ascii: ">") {
                    cur.append(c)
                    curRaw.append(c)
                    i += 1
                    continue
                }
                flushWord()
                if i + 1 < n && bytes[i + 1] == UInt8(ascii: "&") {
                    tokens.append(ShellToken(kind: .op, raw: "&&", text: "&&", quoted: false))
                    i += 2
                } else if i + 1 < n && bytes[i + 1] == UInt8(ascii: ">") {
                    if i + 2 < n && bytes[i + 2] == UInt8(ascii: ">") {
                        tokens.append(ShellToken(kind: .op, raw: "&>>", text: "&>>", quoted: false))
                        i += 3
                    } else {
                        tokens.append(ShellToken(kind: .op, raw: "&>", text: "&>", quoted: false))
                        i += 2
                    }
                } else {
                    tokens.append(ShellToken(kind: .op, raw: "&", text: "&", quoted: false))
                    i += 1
                }
                continue
            }

            // Process substitution <(...) or >(...) outside quotes.
            if (c == UInt8(ascii: "<") || c == UInt8(ascii: ">")) && i + 1 < n && bytes[i + 1] == UInt8(ascii: "(") {
                let (subs, _, nextIdx, ok) = extractDollarSubshell(bytes, start: i)
                if !ok && syntaxErr.isEmpty {
                    syntaxErr = "unclosed process substitution"
                }
                if !subs.isEmpty {
                    procSubs.append(contentsOf: subs)
                } else {
                    procSubs.append("")
                }
                inWord = true
                cur.append(contentsOf: bytes[i..<nextIdx])
                curRaw.append(contentsOf: bytes[i..<nextIdx])
                i = nextIdx
                continue
            }

            // Read-write redirection <> (including numeric fd prefix like 3<>file).
            if c == UInt8(ascii: "<") && i + 1 < n && bytes[i + 1] == UInt8(ascii: ">") {
                if inWord && isAllDigits(cur) {
                    let fd = bytesToString(cur)
                    cur.removeAll(keepingCapacity: true)
                    curRaw.removeAll(keepingCapacity: true)
                    inWord = false
                    wordQuoted = false
                    tokens.append(ShellToken(kind: .op, raw: fd + "<>", text: fd + "<>", quoted: false))
                    i += 2
                    continue
                }
                flushWord()
                tokens.append(ShellToken(kind: .op, raw: "<>", text: "<>", quoted: false))
                i += 2
                continue
            }

            if c == UInt8(ascii: ">") {
                if inWord && isAllDigits(cur) {
                    let fd = bytesToString(cur)
                    cur.removeAll(keepingCapacity: true)
                    curRaw.removeAll(keepingCapacity: true)
                    inWord = false
                    wordQuoted = false
                    let (op, adv) = consumeRedirectOp(bytes, i)
                    tokens.append(ShellToken(kind: .op, raw: fd + op, text: fd + op, quoted: false))
                    i += adv
                    continue
                }
                flushWord()
                let (op, adv) = consumeRedirectOp(bytes, i)
                tokens.append(ShellToken(kind: .op, raw: op, text: op, quoted: false))
                i += adv
                continue
            }

            // Array assignment like arr=(a b) or arr+=(a b).
            if c == UInt8(ascii: "(") && inWord {
                let curStr = bytesToString(cur)
                let isArrAssign = reEnvAssign.matches(curStr)
                    || (curStr.hasSuffix("+=") && reEnvAssign.matches(String(curStr.dropLast(2)) + "="))
                if isArrAssign {
                    cur.append(UInt8(ascii: "("))
                    curRaw.append(UInt8(ascii: "("))
                    i += 1
                    var arrDepth = 1
                    var arrInSingle = false
                    var arrInDouble = false
                    while i < n && arrDepth > 0 {
                        let ch = bytes[i]
                        if arrInSingle {
                            if ch == UInt8(ascii: "'") {
                                arrInSingle = false
                            }
                            cur.append(ch)
                            curRaw.append(ch)
                            i += 1
                            continue
                        }
                        if arrInDouble {
                            if ch == UInt8(ascii: "\\") && i + 1 < n {
                                cur.append(contentsOf: bytes[i..<(i + 2)])
                                curRaw.append(contentsOf: bytes[i..<(i + 2)])
                                i += 2
                                continue
                            }
                            if ch == UInt8(ascii: "\"") {
                                arrInDouble = false
                                cur.append(ch)
                                curRaw.append(ch)
                                i += 1
                                continue
                            }
                            if ch == UInt8(ascii: "$") && i + 1 < n && bytes[i + 1] == UInt8(ascii: "(") {
                                let (subs, af, nextIdx, ok) = extractDollarSubshell(bytes, start: i)
                                if !ok && syntaxErr.isEmpty {
                                    syntaxErr = "unclosed $(...) subshell"
                                }
                                subshells.append(contentsOf: subs)
                                arithFlags.append(contentsOf: af)
                                cur.append(contentsOf: bytes[i..<nextIdx])
                                curRaw.append(contentsOf: bytes[i..<nextIdx])
                                i = nextIdx
                                continue
                            }
                            if ch == UInt8(ascii: "`") {
                                let (sub, nextIdx, ok) = extractBacktickSubshell(bytes, start: i)
                                if !ok && syntaxErr.isEmpty {
                                    syntaxErr = "unclosed backtick subshell"
                                }
                                if !sub.isEmpty {
                                    subshells.append(sub)
                                }
                                cur.append(contentsOf: bytes[i..<nextIdx])
                                curRaw.append(contentsOf: bytes[i..<nextIdx])
                                i = nextIdx
                                continue
                            }
                            cur.append(ch)
                            curRaw.append(ch)
                            i += 1
                            continue
                        }
                        if ch == UInt8(ascii: "\\") && i + 1 < n {
                            cur.append(contentsOf: bytes[i..<(i + 2)])
                            curRaw.append(contentsOf: bytes[i..<(i + 2)])
                            i += 2
                            continue
                        }
                        if ch == UInt8(ascii: "'") {
                            arrInSingle = true
                            cur.append(ch)
                            curRaw.append(ch)
                            i += 1
                            continue
                        }
                        if ch == UInt8(ascii: "\"") {
                            arrInDouble = true
                            cur.append(ch)
                            curRaw.append(ch)
                            i += 1
                            continue
                        }
                        if ch == UInt8(ascii: "$") && i + 1 < n && bytes[i + 1] == UInt8(ascii: "(") {
                            let (subs, af, nextIdx, ok) = extractDollarSubshell(bytes, start: i)
                            if !ok && syntaxErr.isEmpty {
                                syntaxErr = "unclosed $(...) subshell"
                            }
                            subshells.append(contentsOf: subs)
                            arithFlags.append(contentsOf: af)
                            cur.append(contentsOf: bytes[i..<nextIdx])
                            curRaw.append(contentsOf: bytes[i..<nextIdx])
                            i = nextIdx
                            continue
                        }
                        if ch == UInt8(ascii: "`") {
                            let (sub, nextIdx, ok) = extractBacktickSubshell(bytes, start: i)
                            if !ok && syntaxErr.isEmpty {
                                syntaxErr = "unclosed backtick subshell"
                            }
                            if !sub.isEmpty {
                                subshells.append(sub)
                            }
                            cur.append(contentsOf: bytes[i..<nextIdx])
                            curRaw.append(contentsOf: bytes[i..<nextIdx])
                            i = nextIdx
                            continue
                        }
                        if ch == UInt8(ascii: "(") {
                            arrDepth += 1
                        } else if ch == UInt8(ascii: ")") {
                            arrDepth -= 1
                        }
                        cur.append(ch)
                        curRaw.append(ch)
                        i += 1
                    }
                    if arrDepth != 0 && syntaxErr.isEmpty {
                        syntaxErr = "unclosed array assignment"
                    }
                    continue
                }
            }

            // Unquoted subshell grouping parentheses '(' and ')'.
            if c == UInt8(ascii: "(") {
                flushWord()
                tokens.append(ShellToken(kind: .op, raw: "(", text: "(", quoted: false))
                i += 1
                continue
            }
            if c == UInt8(ascii: ")") {
                flushWord()
                tokens.append(ShellToken(kind: .op, raw: ")", text: ")", quoted: false))
                i += 1
                continue
            }

            // Start or continue a word.
            inWord = true

            // Single quote: literal until matching '.
            if c == UInt8(ascii: "'") {
                wordQuoted = true
                curRaw.append(c)
                i += 1
                var closed = false
                while i < n {
                    if bytes[i] == UInt8(ascii: "'") {
                        curRaw.append(UInt8(ascii: "'"))
                        i += 1
                        closed = true
                        break
                    }
                    cur.append(bytes[i])
                    curRaw.append(bytes[i])
                    i += 1
                }
                if !closed && syntaxErr.isEmpty {
                    syntaxErr = "unclosed single quote"
                }
                continue
            }

            // Double quote: allows backslash escapes, $(...) and `...` subshells.
            if c == UInt8(ascii: "\"") {
                wordQuoted = true
                curRaw.append(c)
                i += 1
                var closed = false
                while i < n {
                    let ch = bytes[i]
                    if ch == UInt8(ascii: "\\") && i + 1 < n {
                        let next = bytes[i + 1]
                        if next == UInt8(ascii: "\n") {
                            i += 2
                            continue
                        }
                        if next == UInt8(ascii: "\r") && i + 2 < n && bytes[i + 2] == UInt8(ascii: "\n") {
                            i += 3
                            continue
                        }
                        if next == UInt8(ascii: "\"") || next == UInt8(ascii: "\\")
                            || next == UInt8(ascii: "$") || next == UInt8(ascii: "`")
                        {
                            cur.append(next)
                            curRaw.append(ch)
                            curRaw.append(next)
                            i += 2
                            continue
                        }
                    }
                    if ch == UInt8(ascii: "\"") {
                        curRaw.append(UInt8(ascii: "\""))
                        i += 1
                        closed = true
                        break
                    }
                    if ch == UInt8(ascii: "$") && i + 1 < n && bytes[i + 1] == UInt8(ascii: "(") {
                        let (subs, af, nextIdx, ok) = extractDollarSubshell(bytes, start: i)
                        if !ok && syntaxErr.isEmpty {
                            syntaxErr = "unclosed $(...) subshell"
                        }
                        subshells.append(contentsOf: subs)
                        arithFlags.append(contentsOf: af)
                        cur.append(contentsOf: bytes[i..<nextIdx])
                        curRaw.append(contentsOf: bytes[i..<nextIdx])
                        i = nextIdx
                        continue
                    }
                    if ch == UInt8(ascii: "`") {
                        let (sub, nextIdx, ok) = extractBacktickSubshell(bytes, start: i)
                        if !ok && syntaxErr.isEmpty {
                            syntaxErr = "unclosed backtick subshell"
                        }
                        if !sub.isEmpty {
                            subshells.append(sub)
                        }
                        cur.append(contentsOf: bytes[i..<nextIdx])
                        curRaw.append(contentsOf: bytes[i..<nextIdx])
                        i = nextIdx
                        continue
                    }
                    cur.append(ch)
                    curRaw.append(ch)
                    i += 1
                }
                if !closed && syntaxErr.isEmpty {
                    syntaxErr = "unclosed double quote"
                }
                continue
            }

            // Subshell $(...) or arithmetic $((...))
            if c == UInt8(ascii: "$") && i + 1 < n && bytes[i + 1] == UInt8(ascii: "(") {
                let (subs, af, nextIdx, ok) = extractDollarSubshell(bytes, start: i)
                if !ok && syntaxErr.isEmpty {
                    syntaxErr = "unclosed $(...) subshell"
                }
                subshells.append(contentsOf: subs)
                arithFlags.append(contentsOf: af)
                cur.append(contentsOf: bytes[i..<nextIdx])
                curRaw.append(contentsOf: bytes[i..<nextIdx])
                i = nextIdx
                continue
            }

            // Backtick subshell `...`
            if c == UInt8(ascii: "`") {
                let (sub, nextIdx, ok) = extractBacktickSubshell(bytes, start: i)
                if !ok && syntaxErr.isEmpty {
                    syntaxErr = "unclosed backtick subshell"
                }
                if !sub.isEmpty {
                    subshells.append(sub)
                }
                cur.append(contentsOf: bytes[i..<nextIdx])
                curRaw.append(contentsOf: bytes[i..<nextIdx])
                i = nextIdx
                continue
            }

            // Unquoted backslash
            if c == UInt8(ascii: "\\") {
                if i + 1 >= n {
                    if syntaxErr.isEmpty {
                        syntaxErr = "trailing backslash"
                    }
                    cur.append(c)
                    curRaw.append(c)
                    i += 1
                    continue
                }
                let next = bytes[i + 1]
                if looksLikeWindowsPathInProgress(cur) {
                    cur.append(c)
                    curRaw.append(c)
                    i += 1
                    continue
                }
                if next == UInt8(ascii: "\n") {
                    i += 2
                    continue
                }
                if next == UInt8(ascii: "\r") && i + 2 < n && bytes[i + 2] == UInt8(ascii: "\n") {
                    i += 3
                    continue
                }
                cur.append(next)
                curRaw.append(c)
                curRaw.append(next)
                i += 2
                continue
            }

            cur.append(c)
            curRaw.append(c)
            i += 1
        }
        flushWord()
        return LexResult(
            tokens: tokens,
            subshells: subshells,
            procSubs: procSubs,
            arithFlags: arithFlags,
            syntaxErr: syntaxErr
        )
    }

    private static func looksLikeWindowsPathInProgress(_ bytes: [UInt8]) -> Bool {
        if bytes.count >= 2 {
            let b0 = bytes[0]
            let isLetter = (b0 >= UInt8(ascii: "A") && b0 <= UInt8(ascii: "Z"))
                || (b0 >= UInt8(ascii: "a") && b0 <= UInt8(ascii: "z"))
            if isLetter && bytes[1] == UInt8(ascii: ":") {
                return true
            }
            if b0 == UInt8(ascii: "\\") && bytes[1] == UInt8(ascii: "\\") {
                return true
            }
        }
        if bytes.first == UInt8(ascii: "%") {
            return true
        }
        return false
    }

    private static func isAllDigits(_ bytes: [UInt8]) -> Bool {
        if bytes.isEmpty { return false }
        for b in bytes {
            if b < UInt8(ascii: "0") || b > UInt8(ascii: "9") {
                return false
            }
        }
        return true
    }

    private static func consumeRedirectOp(_ bytes: [UInt8], _ i: Int) -> (String, Int) {
        let n = bytes.count
        if i + 2 < n && bytes[i] == UInt8(ascii: ">") && bytes[i + 1] == UInt8(ascii: "&")
            && bytes[i + 2] >= UInt8(ascii: "0") && bytes[i + 2] <= UInt8(ascii: "9")
        {
            return (sliceToString(bytes, i, i + 3), 3)
        }
        if i + 1 < n && bytes[i] == UInt8(ascii: ">")
            && (bytes[i + 1] == UInt8(ascii: ">") || bytes[i + 1] == UInt8(ascii: "|") || bytes[i + 1] == UInt8(ascii: "&"))
        {
            return (sliceToString(bytes, i, i + 2), 2)
        }
        return (">", 1)
    }

    private static func extractDollarSubshell(
        _ bytes: [UInt8],
        start: Int,
        arithDepth: Int = 0
    ) -> (subs: [String], arithFlags: [String], nextIdx: Int, ok: Bool) {
        let n = bytes.count
        let depthExceededReason = "excessive nested arithmetic/command substitution depth"
        if arithDepth > maxGroupNestingDepth {
            return ([], [depthExceededReason], n, false)
        }
        var subs: [String] = []
        let arithFlags: [String] = []

        // Arithmetic expansion $(( ... )) with POSIX backtracking fallback to $( ... ).
        if start < n && bytes[start] == UInt8(ascii: "$") && start + 2 < n && bytes[start + 2] == UInt8(ascii: "(") {
            var arithSubs: [String] = []
            var localAF: [String] = []
            var innerDepth = 0
            var inSingle = false
            var inDouble = false
            var matchedArith = false
            var i = start + 3
            while i < n {
                let ch = bytes[i]
                if inSingle {
                    if ch == UInt8(ascii: "'") {
                        inSingle = false
                    }
                    i += 1
                    continue
                }
                if inDouble {
                    if ch == UInt8(ascii: "\\") && i + 1 < n {
                        i += 2
                        continue
                    }
                    if ch == UInt8(ascii: "\"") {
                        inDouble = false
                        i += 1
                        continue
                    }
                    if ch == UInt8(ascii: "$") && i + 1 < n && bytes[i + 1] == UInt8(ascii: "(") {
                        let isArithNested = i + 2 < n && bytes[i + 2] == UInt8(ascii: "(")
                        if !isArithNested {
                            localAF.append("arithmetic expansion contains nested command substitution")
                        }
                        let (nestedSubs, nestedAF, nIdx, nOK) = extractDollarSubshell(
                            bytes,
                            start: i,
                            arithDepth: arithDepth + 1
                        )
                        if !nOK && nestedAF.contains(depthExceededReason) {
                            return ([], [depthExceededReason], n, false)
                        }
                        if isArithNested && !nestedSubs.isEmpty {
                            localAF.append("arithmetic expansion contains nested command substitution")
                        }
                        arithSubs.append(contentsOf: nestedSubs)
                        localAF.append(contentsOf: nestedAF)
                        if !nOK { break }
                        i = nIdx
                        continue
                    }
                    if ch == UInt8(ascii: "`") {
                        localAF.append("arithmetic expansion contains backtick command substitution")
                        let (btSub, nIdx, nOK) = extractBacktickSubshell(bytes, start: i)
                        if !btSub.isEmpty {
                            arithSubs.append(btSub)
                        }
                        if !nOK { break }
                        i = nIdx
                        continue
                    }
                    i += 1
                    continue
                }
                if ch == UInt8(ascii: "\\") && i + 1 < n {
                    i += 2
                    continue
                }
                if ch == UInt8(ascii: "'") {
                    inSingle = true
                    i += 1
                    continue
                }
                if ch == UInt8(ascii: "\"") {
                    inDouble = true
                    i += 1
                    continue
                }
                if ch == UInt8(ascii: "$") && i + 1 < n && bytes[i + 1] == UInt8(ascii: "(") {
                    let isArithNested = i + 2 < n && bytes[i + 2] == UInt8(ascii: "(")
                    if !isArithNested {
                        localAF.append("arithmetic expansion contains nested command substitution")
                    }
                    let (nestedSubs, nestedAF, nIdx, nOK) = extractDollarSubshell(
                        bytes,
                        start: i,
                        arithDepth: arithDepth + 1
                    )
                    if !nOK && nestedAF.contains(depthExceededReason) {
                        return ([], [depthExceededReason], n, false)
                    }
                    if isArithNested && !nestedSubs.isEmpty {
                        localAF.append("arithmetic expansion contains nested command substitution")
                    }
                    arithSubs.append(contentsOf: nestedSubs)
                    localAF.append(contentsOf: nestedAF)
                    if !nOK { break }
                    i = nIdx
                    continue
                }
                if ch == UInt8(ascii: "`") {
                    localAF.append("arithmetic expansion contains backtick command substitution")
                    let (btSub, nIdx, nOK) = extractBacktickSubshell(bytes, start: i)
                    if !btSub.isEmpty {
                        arithSubs.append(btSub)
                    }
                    if !nOK { break }
                    i = nIdx
                    continue
                }
                if ch == UInt8(ascii: ";") || ch == UInt8(ascii: "\n") {
                    break
                }
                if ch == UInt8(ascii: "[") {
                    localAF.append("arithmetic expansion contains array subscript evaluation")
                    i += 1
                    continue
                }
                if ch == UInt8(ascii: "(") {
                    innerDepth += 1
                    i += 1
                    continue
                }
                if ch == UInt8(ascii: ")") {
                    if innerDepth > 0 {
                        innerDepth -= 1
                        i += 1
                        continue
                    }
                    if i + 1 < n && bytes[i + 1] == UInt8(ascii: ")") {
                        matchedArith = true
                        i += 2
                    }
                    break
                }
                i += 1
            }
            if matchedArith {
                return (arithSubs, localAF, i, true)
            }
        }

        var depth = 1
        var i = start + 2
        var inSingle = false
        var inDouble = false
        while i < n && depth > 0 {
            let ch = bytes[i]
            if inSingle {
                if ch == UInt8(ascii: "'") {
                    inSingle = false
                }
                i += 1
                continue
            }
            if inDouble {
                if ch == UInt8(ascii: "\\") && i + 1 < n {
                    i += 2
                    continue
                }
                if ch == UInt8(ascii: "\"") {
                    inDouble = false
                }
                i += 1
                continue
            }
            switch ch {
            case UInt8(ascii: "\\"):
                if i + 1 < n {
                    i += 2
                    continue
                }
            case UInt8(ascii: "'"):
                inSingle = true
            case UInt8(ascii: "\""):
                inDouble = true
            case UInt8(ascii: "("):
                depth += 1
            case UInt8(ascii: ")"):
                depth -= 1
            default:
                break
            }
            i += 1
        }
        if depth != 0 {
            let inner = sliceToString(bytes, start + 2, n).trimmingCharacters(in: .whitespacesAndNewlines)
            if !inner.isEmpty {
                subs.append(inner)
            }
            return (subs, arithFlags, n, false)
        }
        let inner = sliceToString(bytes, start + 2, i - 1).trimmingCharacters(in: .whitespacesAndNewlines)
        if !inner.isEmpty {
            subs.append(inner)
        }
        return (subs, arithFlags, i, true)
    }

    private static func extractBacktickSubshell(
        _ bytes: [UInt8],
        start: Int
    ) -> (inner: String, nextIdx: Int, ok: Bool) {
        let n = bytes.count
        var i = start + 1
        while i < n {
            if bytes[i] == UInt8(ascii: "\\") && i + 1 < n {
                i += 2
                continue
            }
            if bytes[i] == UInt8(ascii: "`") {
                let inner = sliceToString(bytes, start + 1, i).trimmingCharacters(in: .whitespacesAndNewlines)
                return (inner, i + 1, true)
            }
            i += 1
        }
        return (sliceToString(bytes, start + 1, n), n, false)
    }

    // MARK: - Chain / Pipeline / Compound Group Analysis

    private static func isPipeOpToken(_ tok: ShellToken) -> Bool {
        tok.kind == .op && (tok.text == "|" || tok.text == "|&")
    }

    private static func isChainSepOpToken(_ tok: ShellToken) -> Bool {
        tok.kind == .op && (tok.text == "&&" || tok.text == "||" || tok.text == ";" || tok.text == "&" || tok.text == "\n")
    }

    private static func isGroupOpenToken(_ tok: ShellToken) -> Bool {
        (tok.kind == .op && tok.text == "(") || (tok.kind == .word && !tok.quoted && tok.text == "{")
    }

    private static func isGroupCloseToken(_ tok: ShellToken) -> Bool {
        (tok.kind == .op && tok.text == ")") || (tok.kind == .word && !tok.quoted && tok.text == "}")
    }

    private static func closesIntoPipe(_ tokens: [ShellToken], start: Int) -> Bool {
        var j = start
        while j < tokens.count {
            let tok = tokens[j]
            if isPipeOpToken(tok) {
                return true
            }
            if isGroupCloseToken(tok) {
                j += 1
                continue
            }
            if tok.kind == .op && (tok.text == ";" || tok.text == "\n") {
                if j + 1 < tokens.count && isGroupCloseToken(tokens[j + 1]) {
                    j += 1
                    continue
                }
                return false
            }
            return false
        }
        return false
    }

    private static func splitLogicalChains(_ tokens: [ShellToken]) -> [[ShellToken]] {
        var chains: [[ShellToken]] = []
        var cur: [ShellToken] = []
        var groupStack: [UInt8] = []
        var atCmdStart = true

        func flush() {
            if !cur.isEmpty {
                chains.append(cur)
                cur.removeAll(keepingCapacity: true)
            }
        }

        for (i, tok) in tokens.enumerated() {
            if tok.kind == .op && tok.text == "(" {
                if groupStack.isEmpty && !atCmdStart {
                    flush()
                }
                groupStack.append(UInt8(ascii: "("))
                cur.append(tok)
                atCmdStart = true
                continue
            }
            if tok.kind == .word && !tok.quoted && tok.text == "{" && atCmdStart {
                groupStack.append(UInt8(ascii: "{"))
                cur.append(tok)
                atCmdStart = true
                continue
            }
            if tok.kind == .op && tok.text == ")" {
                if groupStack.last == UInt8(ascii: "(") {
                    groupStack.removeLast()
                    cur.append(tok)
                    atCmdStart = false
                    continue
                }
                if !closesIntoPipe(tokens, start: i + 1) {
                    flush()
                    atCmdStart = true
                }
                continue
            }
            if tok.kind == .word && !tok.quoted && tok.text == "}" && groupStack.last == UInt8(ascii: "{") {
                groupStack.removeLast()
                cur.append(tok)
                atCmdStart = false
                continue
            }
            if isChainSepOpToken(tok) {
                if !groupStack.isEmpty {
                    cur.append(tok)
                    atCmdStart = true
                    continue
                }
                if (tok.text == ";" || tok.text == "\n") && closesIntoPipe(tokens, start: i + 1) {
                    continue
                }
                flush()
                atCmdStart = true
                continue
            }
            if isPipeOpToken(tok) {
                cur.append(tok)
                atCmdStart = true
                continue
            }
            if tok.kind == .word && !tok.quoted && tok.text == "!" && atCmdStart {
                cur.append(tok)
                continue
            }
            cur.append(tok)
            atCmdStart = false
        }
        flush()
        return chains
    }

    private static func splitPipelineStages(_ chain: [ShellToken]) -> [[ShellToken]] {
        var stages: [[ShellToken]] = []
        var cur: [ShellToken] = []
        var groupStack: [UInt8] = []
        var atCmdStart = true

        for tok in chain {
            if tok.kind == .op && tok.text == "(" {
                groupStack.append(UInt8(ascii: "("))
                cur.append(tok)
                atCmdStart = true
                continue
            }
            if tok.kind == .word && !tok.quoted && tok.text == "{" && atCmdStart {
                groupStack.append(UInt8(ascii: "{"))
                cur.append(tok)
                atCmdStart = true
                continue
            }
            if tok.kind == .op && tok.text == ")" && groupStack.last == UInt8(ascii: "(") {
                groupStack.removeLast()
                cur.append(tok)
                atCmdStart = false
                continue
            }
            if tok.kind == .word && !tok.quoted && tok.text == "}" && groupStack.last == UInt8(ascii: "{") {
                groupStack.removeLast()
                cur.append(tok)
                atCmdStart = false
                continue
            }
            if isPipeOpToken(tok) {
                if groupStack.isEmpty {
                    if !cur.isEmpty {
                        stages.append(cur)
                        cur.removeAll(keepingCapacity: true)
                    }
                    atCmdStart = true
                    continue
                }
                cur.append(tok)
                atCmdStart = true
                continue
            }
            if isChainSepOpToken(tok) {
                cur.append(tok)
                atCmdStart = true
                continue
            }
            if tok.kind == .word && !tok.quoted && tok.text == "!" && atCmdStart {
                cur.append(tok)
                continue
            }
            cur.append(tok)
            atCmdStart = false
        }
        if !cur.isEmpty {
            stages.append(cur)
        }
        return stages
    }

    private static func appendUniqueCmd(_ cmds: inout [String], _ name: String) {
        if name.isEmpty || cmds.contains(name) {
            return
        }
        cmds.append(name)
    }

    private static func splitOuterCompoundGroup(
        _ tokens: [ShellToken]
    ) -> (inner: [ShellToken], trailing: [ShellToken], matched: Bool) {
        guard let first = tokens.first, isGroupOpenToken(first) else {
            return ([], [], false)
        }
        let openKind: UInt8 = first.kind == .word ? UInt8(ascii: "{") : UInt8(ascii: "(")
        var stack: [UInt8] = [openKind]
        var atCmdStart = true

        for i in 1..<tokens.count {
            let tok = tokens[i]
            if tok.kind == .op && tok.text == "(" {
                stack.append(UInt8(ascii: "("))
                atCmdStart = true
                continue
            }
            if tok.kind == .word && !tok.quoted && tok.text == "{" && atCmdStart {
                stack.append(UInt8(ascii: "{"))
                atCmdStart = true
                continue
            }
            if tok.kind == .op && tok.text == ")" && stack.last == UInt8(ascii: "(") {
                stack.removeLast()
                atCmdStart = false
                if stack.isEmpty {
                    return (Array(tokens[1..<i]), Array(tokens[(i + 1)...]), true)
                }
                continue
            }
            if tok.kind == .word && !tok.quoted && tok.text == "}" && stack.last == UInt8(ascii: "{") {
                stack.removeLast()
                atCmdStart = false
                if stack.isEmpty {
                    return (Array(tokens[1..<i]), Array(tokens[(i + 1)...]), true)
                }
                continue
            }
            if isChainSepOpToken(tok) || isPipeOpToken(tok) {
                atCmdStart = true
                continue
            }
            if tok.kind == .word && !tok.quoted && tok.text == "!" && atCmdStart {
                continue
            }
            atCmdStart = false
        }
        return (Array(tokens.dropFirst()), [], false)
    }

    private struct StageInfo {
        var cmdName: String = ""
        var cmdNames: [String] = []
        var tier: ShellRiskTier = .read
        var reasons: [String] = []
    }

    private static func analyzeTokenStream(
        _ tokens: [ShellToken],
        depth: Int,
        groupDepth: Int
    ) -> (ShellRiskTier, [String], [String]) {
        if groupDepth > maxGroupNestingDepth {
            return (.highRisk, ["excessive command grouping nesting depth"], [])
        }
        var tier: ShellRiskTier = .read
        var reasons: [String] = []
        var allCmds: [String] = []

        func add(_ t: ShellRiskTier, _ r: String) {
            tier = maxTier(tier, t)
            if !r.isEmpty && !reasons.contains(r) {
                reasons.append(r)
            }
        }

        let chains = splitLogicalChains(tokens)
        for chain in chains {
            let stages = splitPipelineStages(chain)
            if stages.isEmpty { continue }

            var stageInfos: [StageInfo] = []
            stageInfos.reserveCapacity(stages.count)

            for st in stages {
                let info = analyzePipelineStage(st, depth: depth, groupDepth: groupDepth)
                stageInfos.append(info)
                for c in info.cmdNames {
                    appendUniqueCmd(&allCmds, c)
                }
                if info.tier != .read {
                    for r in info.reasons {
                        add(info.tier, r)
                    }
                    add(info.tier, "")
                }
            }

            if stageInfos.count > 1 {
                for i in 0..<(stageInfos.count - 1) {
                    let src = stageInfos[i]
                    let dst = stageInfos[i + 1]
                    for srcCmd in src.cmdNames {
                        for dstCmd in dst.cmdNames {
                            if isDownloaderCmd(srcCmd) && isInterpreterOrShellCmd(dstCmd) {
                                add(.highRisk, "remote download piped to interpreter/shell")
                            }
                            if isDecoderOrTextEmitter(srcCmd) && isInterpreterOrShellCmd(dstCmd) {
                                add(.highRisk, "piped data executed by interpreter/shell")
                            }
                        }
                    }
                    for dstCmd in dst.cmdNames {
                        if isShellOrEvalCmd(dstCmd) {
                            add(.highRisk, "piped output into shell/eval interpreter")
                        }
                        if dstCmd == "sudo" || dstCmd == "su" || dstCmd == "doas" {
                            add(.highRisk, "piped into privilege escalation command")
                        }
                        if dstCmd == "tee" {
                            add(.write, "pipeline writes via tee")
                        }
                    }
                }
            }
        }

        return (tier, reasons, allCmds)
    }

    private static func analyzePipelineStage(
        _ tokens: [ShellToken],
        depth: Int,
        groupDepth: Int
    ) -> StageInfo {
        var idx = 0
        while idx < tokens.count && tokens[idx].kind == .word && !tokens[idx].quoted && tokens[idx].text == "!" {
            idx += 1
        }
        if idx >= tokens.count {
            return StageInfo()
        }
        let trimmed = Array(tokens[idx...])
        if isGroupOpenToken(trimmed[0]) {
            let (inner, trailing, _) = splitOuterCompoundGroup(trimmed)
            var info = StageInfo()
            func merge(_ t: ShellRiskTier, _ rs: [String], _ cmds: [String]) {
                info.tier = maxTier(info.tier, t)
                for r in rs where !r.isEmpty {
                    info.reasons.append(r)
                }
                for c in cmds {
                    appendUniqueCmd(&info.cmdNames, c)
                }
            }
            if !inner.isEmpty {
                let (t, rs, cmds) = analyzeTokenStream(inner, depth: depth, groupDepth: groupDepth + 1)
                merge(t, rs, cmds)
            }
            if !trailing.isEmpty {
                let (t, rs, cmds) = analyzeTokenStream(trailing, depth: depth, groupDepth: groupDepth + 1)
                merge(t, rs, cmds)
            }
            if let firstCmd = info.cmdNames.first {
                info.cmdName = firstCmd
            }
            return info
        }
        return analyzeStage(trimmed, depth: depth)
    }

    // MARK: - Single Stage Analysis

    private static func analyzeStage(_ tokens: [ShellToken], depth: Int) -> StageInfo {
        var info = StageInfo()
        func add(_ t: ShellRiskTier, _ r: String) {
            info.tier = maxTier(info.tier, t)
            if !r.isEmpty {
                info.reasons.append(r)
            }
        }

        // Extract redirections and collect clean command words.
        var words: [ShellToken] = []
        var i = 0
        while i < tokens.count {
            let tok = tokens[i]
            if tok.kind == .op && isOutputRedirectOp(tok.text) {
                // Check fd-duplication like 2>&1 (not a file write).
                if tok.text.contains(">&"),
                   tok.text.utf8.count >= 3,
                   let lastByte = tok.text.utf8.last,
                   lastByte >= UInt8(ascii: "0") && lastByte <= UInt8(ascii: "9")
                {
                    i += 1
                    continue
                }
                var target = ""
                if i + 1 < tokens.count && tokens[i + 1].kind == .word {
                    target = tokens[i + 1].text
                    i += 1
                }
                let normTarget = target.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
                if normTarget == "/dev/null" || normTarget == "nul" || normTarget == "$null" {
                    i += 1
                    continue
                }
                if normTarget.isEmpty {
                    add(.highRisk, "missing or ambiguous output redirection target")
                    i += 1
                    continue
                }
                if isSensitiveOrSystemTarget(target) {
                    add(.highRisk, "output redirection to sensitive or system path: \(target)")
                } else {
                    add(.write, "output redirection to file: \(target)")
                }
                i += 1
                continue
            }
            if tok.kind == .word {
                words.append(tok)
            }
            i += 1
        }

        // Check every word for sensitive credential/key path access.
        for w in words {
            if touchesSensitiveCredentialArg(w.text) {
                add(.highRisk, "accesses sensitive credential or key file: \(w.text)")
            }
        }

        // Strip leading unquoted '{', '!', and env variable assignments.
        var startIdx = 0
        while startIdx < words.count {
            let w = words[startIdx]
            if !w.quoted && (w.text == "{" || w.text == "!") {
                startIdx += 1
                continue
            }
            if !w.quoted && reEnvAssign.matches(w.text) {
                if isDangerousEnvAssignment(w.text) {
                    add(.highRisk, "dangerous environment variable injection: \(w.text)")
                }
                startIdx += 1
                continue
            }
            break
        }
        words = Array(words[startIdx...])

        // Ignore trailing/isolated unquoted closing '}' tokens.
        while let last = words.last, !last.quoted && last.text == "}" {
            words.removeLast()
        }
        if words.isEmpty {
            return info
        }

        // Dynamic command name via command substitution.
        if words[0].text.contains("$(") || words[0].text.contains("`") {
            add(.highRisk, "dynamic command execution via command substitution in command position")
        }

        let cmd = normalizeCmdName(words[0].text)
        let tailWords = Array(words.dropFirst())
        let args = tailWords.map(\.text)
        info.cmdName = cmd
        if !cmd.isEmpty {
            info.cmdNames = [cmd]
        }

        // Handle transparent wrappers (env, command, nohup, time, nice, timeout).
        if cmd == "env" {
            for idx in 0..<tailWords.count {
                let t = tailWords[idx].text
                if isDangerousEnvAssignment(t) {
                    add(.highRisk, "env sets dangerous variable: \(t)")
                }
                if t == "-S" || t == "--split-string" || t.hasPrefix("--split-string=") {
                    let payload: String
                    if t.hasPrefix("--split-string=") {
                        payload = String(t.dropFirst("--split-string=".count))
                    } else if idx + 1 < tailWords.count {
                        payload = tailWords[idx + 1].text
                    } else {
                        payload = ""
                    }
                    if !payload.isEmpty {
                        let sub = analyzeDepth(payload, depth: depth + 1)
                        for r in sub.reasons {
                            add(sub.tier, "env -S: \(r)")
                        }
                        add(maxTier(.write, sub.tier), "env -S split-string execution")
                    } else {
                        add(.highRisk, "env -S split-string execution")
                    }
                    return info
                }
            }
        }

        if let unwrapped = peelTransparentWrapper(cmd, rest: tailWords) {
            if unwrapped.isEmpty {
                if cmd == "env" {
                    add(.write, "bare env prints process environment variables")
                }
                return info
            }
            let sub = analyzeStage(unwrapped, depth: depth + 1)
            info.cmdName = sub.cmdName
            info.cmdNames = sub.cmdNames
            for r in sub.reasons {
                add(sub.tier, r)
            }
            add(sub.tier, "")
            return info
        }

        // Handle xargs.
        if cmd == "xargs" {
            let subWords = extractXargsSubcommand(tailWords)
            if subWords.isEmpty {
                return info
            }
            let sub = analyzeStage(subWords, depth: depth + 1)
            info.cmdName = sub.cmdName
            info.cmdNames = sub.cmdNames
            if sub.cmdName == "rm" {
                add(.highRisk, "xargs invokes bulk file deletion via rm")
            }
            for r in sub.reasons {
                add(sub.tier, r)
            }
            add(sub.tier, "")
            return info
        }

        // Handle shell wrappers: sh -c, bash -c, zsh -c, cmd /c, powershell -Command.
        if isShellWrapperCmd(cmd) {
            if cmd == "powershell" || cmd == "pwsh" {
                for a in args {
                    if isPowerShellEncodedFlag(a) {
                        add(.highRisk, "PowerShell encoded command flag: \(a)")
                        return info
                    }
                }
            }
            if let payload = extractShellWrapperPayload(cmd, args: args) {
                if payload.contains("$(") || payload.contains("`") {
                    add(.highRisk, "\(cmd) wrapper executes dynamic command substitution")
                }
                let sub = analyzeDepth(payload, depth: depth + 1)
                for r in sub.reasons {
                    add(sub.tier, "\(cmd) wrapper: \(r)")
                }
                add(sub.tier, "")
                if sub.tier == .read && (payload.contains("$") || payload.contains("%")) {
                    add(.write, "\(cmd) wrapper with variable expansion")
                }
                return info
            }
            add(.write, "invokes shell interpreter: \(cmd)")
            return info
        }

        // Always high-risk commands.
        if let reason = checkAlwaysHighRiskCmd(cmd, args: args) {
            add(.highRisk, reason)
            return info
        }

        // Context-sensitive command rules.
        switch cmd {
        case "rm":
            if hasRmHighRiskFlagsOrTargets(args) {
                add(.highRisk, "destructive rm with recursive/force flags or external/glob target")
            } else {
                add(.write, "file removal via rm")
            }
            return info

        case "remove-item", "ri":
            if hasPSRecursiveOrForce(args) || hasDangerousTargetArg(args) {
                add(.highRisk, "PowerShell Remove-Item with -Recurse/-Force or external target")
            } else {
                add(.write, "PowerShell Remove-Item")
            }
            return info

        case "del", "erase":
            if hasCmdFlag(args, ["/s", "/f", "/q"]) || hasDangerousTargetArg(args) {
                add(.highRisk, "Windows del/erase with recursive/force flags")
            } else {
                add(.write, "Windows file deletion")
            }
            return info

        case "rd", "rmdir":
            if hasCmdFlag(args, ["/s"]) || hasAnyFlag(args, ["-r", "-rf", "--recursive"]) || hasDangerousTargetArg(args) {
                add(.highRisk, "recursive directory removal")
            } else {
                add(.write, "directory removal")
            }
            return info

        case "kill":
            if hasKillForceFlag(args) {
                add(.highRisk, "forceful process termination (kill -9/KILL)")
            } else {
                add(.write, "process signal via kill")
            }
            return info

        case "git":
            let (t, r) = classifyGitCommand(args)
            add(t, r)
            return info

        case "find":
            let (t, r) = classifyFindCommand(tailWords, depth: depth)
            add(t, r)
            return info

        case "sed":
            let (t, r) = classifySedCommand(args)
            add(t, r)
            return info

        case "awk", "gawk", "mawk", "nawk":
            let (t, r) = classifyAwkCommand(cmd, args: args)
            add(t, r)
            return info

        case "sort":
            let (t, r) = classifySortCommand(args)
            add(t, r)
            return info

        case "cd", "pushd":
            let (t, r) = classifyCdCommand(cmd, args: args)
            add(t, r)
            return info

        case "printenv", "set", "export", "declare":
            for a in args where isDangerousEnvAssignment(a) {
                add(.highRisk, "\(cmd) sets dangerous variable: \(a)")
            }
            add(.write, "reads or modifies shell environment via \(cmd)")
            return info

        case "curl", "wget", "invoke-webrequest", "iwr", "invoke-restmethod", "irm":
            let (t, r) = classifyHTTPClientCommand(cmd, args: args)
            add(t, r)
            return info

        case "docker", "kubectl", "helm", "terraform":
            let (t, r) = classifyInfraCommand(cmd, args: args)
            add(t, r)
            return info

        case "go", "npm", "pnpm", "yarn", "cargo", "python", "python2", "python3", "node", "ruby", "perl", "php", "rustc":
            if cmd == "go" && hasGoToolexecFlag(args) {
                add(.highRisk, "go -toolexec executes arbitrary binary")
                return info
            }
            if isReadOnlyToolVersionOrQuery(cmd, args: args) {
                return info
            }
            if let reason = checkInlineScriptEval(cmd, args: args) {
                add(.highRisk, reason)
                return info
            }
            add(.write, "build/runtime command: \(cmd)")
            return info

        case "cp", "mv", "touch", "mkdir", "ln", "install", "rsync",
            "copy", "xcopy", "robocopy", "move", "ren", "rename",
            "copy-item", "move-item", "new-item", "set-content", "add-content", "out-file", "tee":
            if hasDangerousTargetArg(args) {
                add(.highRisk, "\(cmd) targeting sensitive, system, or parent-escape path")
            } else {
                add(.write, "filesystem modification via \(cmd)")
            }
            return info

        default:
            break
        }

        if readOnlyCommands.contains(cmd) {
            return info
        }

        add(.write, "command may modify files or state: \(cmd)")
        return info
    }

    // MARK: - Command Normalization & Predicates

    private static func normalizeCmdName(_ raw: String) -> String {
        let s = raw.trimmingCharacters(in: .whitespacesAndNewlines).replacingOccurrences(of: "\\", with: "/")
        let base = posixPathBase(s)
        var lower = base.lowercased()
        for suffix in [".exe", ".cmd", ".bat", ".com"] {
            if lower.hasSuffix(suffix) {
                lower = String(lower.dropLast(suffix.count))
            }
        }
        if reVerPython3.matches(lower) { return "python3" }
        if reVerPython2.matches(lower) { return "python2" }
        if reVerPerl.matches(lower) { return "perl" }
        if reVerRuby.matches(lower) { return "ruby" }
        if reVerPHP.matches(lower) { return "php" }
        if reVerNode.matches(lower) { return "node" }
        return lower
    }

    /// Mirrors Go's `path.Base` using UTF-8 bytes (immune to Unicode combining marks after `/`).
    private static func posixPathBase(_ path: String) -> String {
        if path.isEmpty { return "." }
        var bytes = Array(path.utf8)
        while bytes.count > 1 && bytes.last == UInt8(ascii: "/") {
            bytes.removeLast()
        }
        if bytes.count == 1 && bytes[0] == UInt8(ascii: "/") { return "/" }
        if let idx = bytes.lastIndex(of: UInt8(ascii: "/")) {
            return String(decoding: bytes[(idx + 1)...], as: UTF8.self)
        }
        return String(decoding: bytes, as: UTF8.self)
    }

    private static func isOutputRedirectOp(_ op: String) -> Bool {
        reRedirectNum.matches(op) || op.hasPrefix(">") || op.hasPrefix("&>") || op.contains(">")
    }

    private static func isSensitiveOrSystemTarget(_ target: String) -> Bool {
        if FileSecurity.checkSensitivePath(target).blocked {
            return true
        }
        if FileSecurity.hasRelativeParentEscape(target) {
            return true
        }
        let norm = FileSecurity.normalizeSlash(target).lowercased()
        let systemPrefixes = [
            "/dev/", "/etc/", "/private/etc/", "/usr/", "/bin/", "/sbin/", "/boot/", "/sys/", "/proc/",
            "/system/", "/library/", "/root/", "/var/root/", "/private/var/root/", "/var/db/", "/private/var/db/",
            "c:/windows/", "c:/program files/", "c:/programdata/",
        ]
        for p in systemPrefixes {
            let trimmedPrefix = String(p.dropLast())
            if norm.utf8.starts(with: p.utf8) || norm == trimmedPrefix {
                return true
            }
        }
        return false
    }

    private static func touchesSensitiveCredentialArg(_ arg: String) -> Bool {
        var trimmed = arg.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmed.isEmpty || trimmed.hasPrefix("-") {
            if let eqIdx = trimmed.firstIndex(of: "="), eqIdx > trimmed.startIndex {
                trimmed = String(trimmed[trimmed.index(after: eqIdx)...])
            } else {
                return false
            }
        }
        while let first = trimmed.first, first == "@" || first == "<" {
            trimmed.removeFirst()
        }
        if trimmed.isEmpty {
            return false
        }
        let lower = trimmed.lowercased()
        if lower.hasPrefix("http://") || lower.hasPrefix("https://") {
            return false
        }
        if FileSecurity.checkSensitivePath(trimmed).blocked {
            return true
        }
        if lower.contains("/etc/shadow") || lower.contains("/etc/sudoers") {
            return true
        }
        return false
    }

    private static func hasDangerousTargetArg(_ args: [String]) -> Bool {
        for a in args {
            if a.isEmpty || a.hasPrefix("-") { continue }
            if isSensitiveOrSystemTarget(a) || reWinRegHive.matches(a) {
                return true
            }
            let norm = FileSecurity.normalizeSlash(a)
            if norm == "/" || norm == "/*" || norm == "~" || norm == "~/" || norm == "~/*" {
                return true
            }
        }
        return false
    }

    private static func isDownloaderCmd(_ cmd: String) -> Bool {
        switch cmd {
        case "curl", "wget", "fetch", "http", "xh", "invoke-webrequest", "iwr",
            "invoke-restmethod", "irm", "bitsadmin", "certutil":
            return true
        default:
            return false
        }
    }

    private static func isDecoderOrTextEmitter(_ cmd: String) -> Bool {
        switch cmd {
        case "base64", "xxd", "od", "openssl", "printf", "echo", "cat", "gzip", "gunzip", "zcat":
            return true
        default:
            return false
        }
    }

    private static func isShellOrEvalCmd(_ cmd: String) -> Bool {
        switch cmd {
        case "sh", "bash", "zsh", "dash", "ksh", "fish", "ash", "csh", "tcsh",
            "cmd", "powershell", "pwsh", "eval", "source", ".", "invoke-expression", "iex":
            return true
        default:
            return false
        }
    }

    private static func isInterpreterOrShellCmd(_ cmd: String) -> Bool {
        if isShellOrEvalCmd(cmd) { return true }
        switch cmd {
        case "python", "python2", "python3", "perl", "ruby", "node", "php", "osascript", "wscript", "cscript":
            return true
        default:
            return false
        }
    }

    private static func isShellWrapperCmd(_ cmd: String) -> Bool {
        switch cmd {
        case "sh", "bash", "zsh", "dash", "ksh", "fish", "ash", "cmd", "powershell", "pwsh":
            return true
        default:
            return false
        }
    }

    private static func extractShellWrapperPayload(_ cmd: String, args: [String]) -> String? {
        switch cmd {
        case "cmd":
            for i in 0..<args.count {
                let al = args[i].lowercased()
                if al == "/c" || al == "/k" {
                    if i + 1 < args.count {
                        return args[(i + 1)...].joined(separator: " ")
                    }
                }
                if (al.hasPrefix("/c") || al.hasPrefix("/k")) && args[i].count > 2 {
                    var rest = String(args[i].dropFirst(2)).trimmingCharacters(in: .whitespacesAndNewlines)
                    if i + 1 < args.count {
                        rest += " " + args[(i + 1)...].joined(separator: " ")
                    }
                    return rest.trimmingCharacters(in: .whitespacesAndNewlines)
                }
            }
        case "powershell", "pwsh":
            for i in 0..<args.count {
                let al = args[i].lowercased()
                if al == "-c" || al == "-command" {
                    if i + 1 < args.count {
                        return args[(i + 1)...].joined(separator: " ")
                    }
                }
            }
        default:
            for i in 0..<args.count {
                let a = args[i]
                if a == "-c" || a == "-lc" || a == "-ec" || a == "-xc"
                    || (a.hasPrefix("-") && !a.hasPrefix("--") && a.contains("c"))
                {
                    if i + 1 < args.count {
                        return args[i + 1]
                    }
                }
            }
        }
        return nil
    }

    private static func peelTransparentWrapper(_ cmd: String, rest: [ShellToken]) -> [ShellToken]? {
        switch cmd {
        case "env":
            var i = 0
            while i < rest.count {
                let t = rest[i].text
                if t == "-u" && i + 1 < rest.count {
                    i += 2
                    continue
                }
                if t.hasPrefix("-") || reEnvAssign.matches(t) {
                    i += 1
                    continue
                }
                break
            }
            return Array(rest[i...])
        case "command", "nohup", "time":
            var i = 0
            while i < rest.count && rest[i].text.hasPrefix("-") {
                i += 1
            }
            return Array(rest[i...])
        case "nice":
            var i = 0
            while i < rest.count {
                let t = rest[i].text
                if t == "-n" && i + 1 < rest.count {
                    i += 2
                    continue
                }
                if t.hasPrefix("-") {
                    i += 1
                    continue
                }
                break
            }
            return Array(rest[i...])
        case "timeout":
            var i = 0
            while i < rest.count && rest[i].text.hasPrefix("-") {
                if (rest[i].text == "-s" || rest[i].text == "-k") && i + 1 < rest.count {
                    i += 2
                    continue
                }
                i += 1
            }
            if i < rest.count {
                i += 1
            }
            return Array(rest[i...])
        default:
            return nil
        }
    }

    private static func extractXargsSubcommand(_ rest: [ShellToken]) -> [ShellToken] {
        var i = 0
        while i < rest.count {
            let t = rest[i].text
            if !t.hasPrefix("-") {
                break
            }
            if t == "--" {
                i += 1
                break
            }
            if (t == "-I" || t == "-n" || t == "-P" || t == "-L" || t == "-d" || t == "-s") && i + 1 < rest.count {
                i += 2
                continue
            }
            i += 1
        }
        guard i < rest.count else { return [] }
        return Array(rest[i...])
    }

    private static func checkAlwaysHighRiskCmd(_ cmd: String, args: [String]) -> String? {
        switch cmd {
        case "sudo", "su", "doas", "pkexec", "runas":
            return "privilege escalation via \(cmd)"
        case "eval", "exec", "source", ".":
            return "dynamic shell evaluation/execution via \(cmd)"
        case "osascript", "wscript", "cscript", "mshta":
            return "OS automation/script host execution via \(cmd)"
        case "invoke-expression", "iex":
            return "PowerShell Invoke-Expression dynamic execution"
        case "dd", "mkfs", "fdisk", "parted", "gdisk", "diskutil", "diskpart", "format",
            "bcdedit", "wipefs", "shred", "srm", "mount", "umount":
            return "disk/partition/bootloader command: \(cmd)"
        case "clear-disk", "initialize-disk", "format-volume", "remove-partition", "set-executionpolicy":
            return "high-risk Windows PowerShell system command: \(cmd)"
        case "shutdown", "reboot", "halt", "poweroff", "init", "telinit", "stop-computer", "restart-computer":
            return "system power/state control: \(cmd)"
        case "systemctl", "launchctl", "service", "sc":
            if let first = args.first?.lowercased(),
               ["status", "is-active", "is-enabled", "list-units", "query", "list"].contains(first)
            {
                return nil
            }
            return "system service management: \(cmd)"
        case "iptables", "ip6tables", "nft", "ufw", "pfctl", "firewall-cmd", "netsh":
            return "firewall/network security configuration: \(cmd)"
        case "chmod", "chown", "chgrp", "chattr", "setfacl", "icacls", "takeown", "cacls":
            return "permission/ownership modification: \(cmd)"
        case "useradd", "userdel", "usermod", "groupadd", "groupdel", "passwd", "visudo", "dscl":
            return "system user/account modification: \(cmd)"
        case "ssh-keygen", "ssh-add", "ssh-copy-id", "security":
            return "SSH key or system keychain operation: \(cmd)"
        case "pkill", "killall", "taskkill", "stop-process":
            return "process termination via \(cmd)"
        case "insmod", "rmmod", "modprobe", "sysctl", "nvram", "csrutil", "spctl":
            return "kernel/system security modification: \(cmd)"
        case "regedit":
            return "Windows registry editor"
        case "reg":
            if let first = args.first?.lowercased(), first == "query" {
                return nil
            }
            return "Windows registry modification via reg"
        case "defaults":
            if let first = args.first?.lowercased(), first == "read" || first == "domains" {
                return nil
            }
            return "macOS system defaults modification"
        case "crontab":
            if args.count == 1 && args[0] == "-l" {
                return nil
            }
            return "crontab modification or removal"
        case "start-process", "saps", "start":
            if hasPSRunAsVerb(args) {
                return "Windows UAC privilege elevation via \(cmd) -Verb RunAs"
            }
            return nil
        case "set-itemproperty", "remove-itemproperty":
            for a in args where reWinRegHive.matches(a) {
                return "PowerShell registry modification"
            }
            return nil
        default:
            break
        }
        if cmd.hasPrefix("mkfs.") {
            return "filesystem format command: \(cmd)"
        }
        return nil
    }

    private static func hasRmHighRiskFlagsOrTargets(_ args: [String]) -> Bool {
        for a in args {
            if a == "--" { break }
            if a.hasPrefix("--") {
                if a == "--recursive" || a == "--force" || a == "--no-preserve-root" {
                    return true
                }
                continue
            }
            if a.hasPrefix("-") && a.count > 1 {
                let flags = a.dropFirst()
                if flags.contains(where: { $0 == "r" || $0 == "R" || $0 == "f" }) {
                    return true
                }
            }
        }
        for a in args {
            if a.hasPrefix("-") { continue }
            if isSensitiveOrSystemTarget(a) || a == "/" || a == "/*" || a == "*" || a == "." || a == ".." {
                return true
            }
        }
        return false
    }

    private static func hasPSRecursiveOrForce(_ args: [String]) -> Bool {
        for a in args {
            let al = a.lowercased()
            if al == "-recurse" || al == "-rec" || al == "-r" || al == "-force" || al == "-fo" {
                return true
            }
        }
        return false
    }

    private static func hasCmdFlag(_ args: [String], _ flags: [String]) -> Bool {
        for a in args {
            if flags.contains(a.lowercased()) {
                return true
            }
        }
        return false
    }

    private static func hasAnyFlag(_ args: [String], _ flags: [String]) -> Bool {
        for a in args {
            if flags.contains(a) {
                return true
            }
        }
        return false
    }

    private static func hasKillForceFlag(_ args: [String]) -> Bool {
        for (i, a) in args.enumerated() {
            let au = a.uppercased()
            if au == "-9" || au == "-KILL" || au == "-SIGKILL" {
                return true
            }
            if (a == "-s" || a == "--signal") && i + 1 < args.count {
                let sig = args[i + 1].uppercased()
                if sig == "9" || sig == "KILL" || sig == "SIGKILL" {
                    return true
                }
            }
            if a == "-1" {
                return true
            }
        }
        return false
    }

    private static func classifyGitCommand(_ args: [String]) -> (ShellRiskTier, String) {
        var minTier: ShellRiskTier = .read
        var minReason = ""
        var i = 0
        while i < args.count && args[i].hasPrefix("-") {
            let a = args[i]
            if a == "-c" {
                if i + 1 >= args.count {
                    return (.highRisk, "git -c with missing config argument")
                }
                let (key, high) = inspectGitConfigKV(args[i + 1])
                if high {
                    return (.highRisk, "git -c sets execution config key: \(key)")
                } else {
                    minTier = maxTier(minTier, .write)
                    if minReason.isEmpty {
                        minReason = "git -c overrides config: \(key)"
                    }
                }
                i += 2
                continue
            } else if a.hasPrefix("-c=") || (a.hasPrefix("-c") && a.count > 2) {
                let kv: String
                if a.hasPrefix("-c=") {
                    kv = String(a.dropFirst(3))
                } else {
                    kv = String(a.dropFirst(2))
                }
                let (key, high) = inspectGitConfigKV(kv)
                if high {
                    return (.highRisk, "git -c sets execution config key: \(key)")
                }
                minTier = maxTier(minTier, .write)
                if minReason.isEmpty {
                    minReason = "git -c overrides config: \(kv)"
                }
                i += 1
                continue
            } else if a == "--config-env" || a.hasPrefix("--config-env=") {
                let kv: String
                if a.hasPrefix("--config-env=") {
                    kv = String(a.dropFirst("--config-env=".count))
                    i += 1
                } else if i + 1 < args.count {
                    kv = args[i + 1]
                    i += 2
                } else {
                    return (.highRisk, "git --config-env with missing argument")
                }
                let (key, high) = inspectGitConfigKV(kv)
                if high {
                    return (.highRisk, "git --config-env sets execution config key: \(key)")
                }
                minTier = maxTier(minTier, .write)
                if minReason.isEmpty {
                    minReason = "git --config-env overrides config"
                }
                continue
            } else if (a == "-C" || a == "--git-dir" || a == "--work-tree") && i + 1 < args.count {
                if isSensitiveOrSystemTarget(args[i + 1]) {
                    return (.highRisk, "git targets sensitive or system directory: \(args[i + 1])")
                }
                i += 2
                continue
            } else if a.hasPrefix("--git-dir=") || a.hasPrefix("--work-tree="),
                      let eq = a.firstIndex(of: "=")
            {
                let val = String(a[a.index(after: eq)...])
                if isSensitiveOrSystemTarget(val) {
                    return (.highRisk, "git targets sensitive or system directory: \(val)")
                }
                i += 1
                continue
            }
            i += 1
        }

        if i >= args.count {
            return (minTier, minReason)
        }
        let sub = args[i].lowercased()
        let subArgs = Array(args[(i + 1)...])

        func combine(_ t: ShellRiskTier, _ r: String) -> (ShellRiskTier, String) {
            if minTier.rank > t.rank {
                return (minTier, minReason)
            }
            return (t, r.isEmpty ? minReason : r)
        }

        switch sub {
        case "status", "log", "diff", "show", "rev-parse", "describe", "ls-files", "ls-tree",
            "blame", "shortlog", "grep", "version", "help":
            return combine(.read, "")
        case "remote":
            if subArgs.isEmpty || (subArgs.count == 1 && (subArgs[0] == "-v" || subArgs[0] == "--verbose")) {
                return combine(.read, "")
            }
            return combine(.write, "git remote mutation")
        case "branch":
            for a in subArgs {
                if a == "-D" {
                    return (.highRisk, "git branch force delete (-D)")
                }
                if ["-d", "-m", "-M", "-f", "--delete", "--move", "--force"].contains(a) {
                    return combine(.write, "git branch modification")
                }
            }
            for a in subArgs where !a.hasPrefix("-") {
                return combine(.write, "git branch creation")
            }
            return combine(.read, "")
        case "tag":
            for a in subArgs {
                if ["-d", "-f", "--delete", "--force"].contains(a) || !a.hasPrefix("-") {
                    return combine(.write, "git tag modification")
                }
            }
            return combine(.read, "")
        case "stash":
            if let first = subArgs.first {
                if first == "list" || first == "show" {
                    return combine(.read, "")
                }
                if first == "clear" || first == "drop" {
                    return (.highRisk, "git stash destructive \(first)")
                }
            }
            return combine(.write, "git stash mutation")
        case "push":
            for a in subArgs {
                if a == "--force" || a == "-f" || a == "--force-with-lease"
                    || a.hasPrefix("--force-with-lease=") || a == "--mirror" || a == "--delete"
                {
                    return (.highRisk, "git push destructive/force flag: \(a)")
                }
                if a.hasPrefix("+") && a.count > 1 {
                    return (.highRisk, "git force refspec push")
                }
            }
            return combine(.write, "git push")
        case "reset":
            for a in subArgs where a == "--hard" {
                return (.highRisk, "git reset --hard discards local changes")
            }
            return combine(.write, "git reset")
        case "clean":
            for a in subArgs {
                if a.hasPrefix("-") && (a.contains("f") || a == "--force") {
                    return (.highRisk, "git clean -f removes untracked files")
                }
            }
            return combine(.read, "")
        case "filter-branch", "filter-repo":
            return (.highRisk, "git history rewrite via \(sub)")
        case "config":
            let isReadFlag = hasAnyFlag(subArgs, ["--list", "-l", "--get", "--get-all"])
            for a in subArgs where a == "--global" || a == "--system" {
                if isReadFlag {
                    return combine(.read, "")
                }
                return (.highRisk, "modifies global/system git config")
            }
            if isReadFlag {
                return combine(.read, "")
            }
            return combine(.write, "git config modification")
        default:
            return combine(.write, "git \(sub)")
        }
    }

    private static func inspectGitConfigKV(_ kv: String) -> (key: String, highRisk: Bool) {
        let rawKey: String
        if let eq = kv.firstIndex(of: "=") {
            rawKey = String(kv[..<eq])
        } else {
            rawKey = kv
        }
        let key = rawKey.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if key.isEmpty {
            return (kv, true)
        }
        switch key {
        case "core.fsmonitor", "core.pager", "core.sshcommand", "core.editor",
            "core.hookspath", "core.askpass", "core.gitproxy",
            "diff.external", "credential.helper", "sequence.editor",
            "merge.tool", "diff.tool", "gpg.program", "gpg.ssh.program",
            "http.proxy", "https.proxy", "sendemail.sendmailcmd":
            return (key, true)
        default:
            break
        }
        for prefix in [
            "difftool.", "mergetool.", "alias.", "filter.",
            "uploadpack.", "receivepack.", "credential.", "pager.",
        ] where key.hasPrefix(prefix) {
            return (key, true)
        }
        for suffix in [
            ".textconv", ".command", ".cmd", ".helper",
            ".sshcommand", ".fsmonitor", ".askpass", ".editor", ".pager", ".hookspath",
        ] where key.hasSuffix(suffix) {
            return (key, true)
        }
        return (key, false)
    }

    private static func hasPSRunAsVerb(_ args: [String]) -> Bool {
        func isRunAs(_ v: String) -> Bool {
            var s = v.trimmingCharacters(in: .whitespacesAndNewlines)
            while let first = s.first, first == "\"" || first == "'" { s.removeFirst() }
            while let last = s.last, last == "\"" || last == "'" { s.removeLast() }
            let lv = s.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            return lv == "runas" || lv == "runasuser"
        }
        func isVerbFlag(_ flag: String) -> Bool {
            flag == "-v" || flag == "-ve" || flag == "-ver" || flag == "-verb"
        }
        for (i, a) in args.enumerated() {
            let al = a.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            if isVerbFlag(al) && i + 1 < args.count {
                if isRunAs(args[i + 1]) { return true }
                continue
            }
            if let sep = al.firstIndex(where: { $0 == ":" || $0 == "=" }), sep > al.startIndex {
                if isVerbFlag(String(al[..<sep])) && isRunAs(String(al[al.index(after: sep)...])) {
                    return true
                }
            }
        }
        return false
    }

    private static func hasGoToolexecFlag(_ args: [String]) -> Bool {
        for a in args {
            let al = a.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            if al == "-toolexec" || al.hasPrefix("-toolexec=")
                || al == "--toolexec" || al.hasPrefix("--toolexec=")
            {
                return true
            }
        }
        return false
    }

    private static func classifyAwkCommand(_ cmd: String, args: [String]) -> (ShellRiskTier, String) {
        for a in args {
            if a == "--" { break }
            if a == "-f" || a == "--file" || a.hasPrefix("--file=")
                || (a.hasPrefix("-f") && a.count > 2)
                || a == "-i" || a.hasPrefix("-i") || a == "--include" || a.hasPrefix("--include=")
                || a == "-l" || a.hasPrefix("-l") || a == "--load" || a.hasPrefix("--load=")
            {
                return (.highRisk, "\(cmd) loads external script/extension (\(a))")
            }
        }
        let joined = args.joined(separator: " ")
        if reAwkDangerous.matches(joined) {
            return (.highRisk, "\(cmd) uses system/getline/pipe/redirection execution")
        }
        return (.write, "\(cmd) script execution")
    }

    private static func classifySedCommand(_ args: [String]) -> (ShellRiskTier, String) {
        var tier: ShellRiskTier = .read
        var reason = ""
        func upgrade(_ t: ShellRiskTier, _ r: String) {
            if t.rank > tier.rank {
                tier = t
                reason = r
            }
        }

        if hasSedInPlace(args) {
            if hasDangerousTargetArg(args) {
                return (.highRisk, "in-place sed on sensitive/system/parent path")
            }
            upgrade(.write, "in-place file edit via sed -i")
        }

        var exprs: [String] = []
        var hasExplicitExpr = false
        var i = 0
        while i < args.count {
            let a = args[i]
            if a == "--" {
                if !hasExplicitExpr && i + 1 < args.count {
                    exprs.append(args[i + 1])
                }
                break
            }
            if a == "--file" || a.hasPrefix("--file=") {
                return (.highRisk, "sed loads external script file (\(a))")
            }
            if a == "--expression" {
                hasExplicitExpr = true
                if i + 1 < args.count {
                    exprs.append(args[i + 1])
                    i += 1
                }
                i += 1
                continue
            }
            if a.hasPrefix("--expression=") {
                hasExplicitExpr = true
                exprs.append(String(a.dropFirst("--expression=".count)))
                i += 1
                continue
            }
            if a.hasPrefix("--") {
                i += 1
                continue
            }
            if a.hasPrefix("-") && a.count > 1 {
                let aBytes = Array(a.utf8)
                var idx = 1
                while idx < aBytes.count {
                    switch aBytes[idx] {
                    case UInt8(ascii: "f"):
                        return (.highRisk, "sed loads external script file (\(a))")
                    case UInt8(ascii: "e"):
                        hasExplicitExpr = true
                        if idx + 1 < aBytes.count {
                            exprs.append(sliceToString(aBytes, idx + 1, aBytes.count))
                        } else if i + 1 < args.count {
                            exprs.append(args[i + 1])
                            i += 1
                        }
                        idx = aBytes.count
                    case UInt8(ascii: "i"):
                        if idx + 1 < aBytes.count {
                            idx = aBytes.count
                        } else if i + 1 < args.count && (args[i + 1].isEmpty || args[i + 1].hasPrefix(".")) {
                            i += 1
                        }
                    default:
                        break
                    }
                    idx += 1
                }
                i += 1
                continue
            }
            if !hasExplicitExpr {
                hasExplicitExpr = true
                exprs.append(a)
            }
            i += 1
        }

        for expr in exprs {
            let (hasExec, hasWrite, writeTarget) = inspectSedExpression(expr)
            if hasExec {
                return (.highRisk, "sed executes shell command via 'e' command/flag")
            }
            if hasWrite {
                if !writeTarget.isEmpty && isSensitiveOrSystemTarget(writeTarget) {
                    return (.highRisk, "sed writes to sensitive/system path: \(writeTarget)")
                }
                upgrade(.write, "sed writes file via 'w' command/flag")
            }
        }
        return (tier, reason)
    }

    private static func inspectSedExpression(
        _ expr: String
    ) -> (hasExec: Bool, hasWrite: Bool, writeTarget: String) {
        var hasWrite = false
        var writeTarget = ""
        // Split strictly on UTF-8 bytes `;` and `\n` so CRLF (`\r\n`) is NEVER fused into a single
        // Swift Character grapheme cluster that would bypass `\n` statement splitting.
        let exprBytes = Array(expr.utf8)
        let stmts = exprBytes.split(
            omittingEmptySubsequences: false,
            whereSeparator: { $0 == UInt8(ascii: ";") || $0 == UInt8(ascii: "\n") }
        )
        for rawSlice in stmts {
            let s = String(decoding: rawSlice, as: UTF8.self)
                .trimmingCharacters(in: .whitespacesAndNewlines)
            if s.isEmpty || s.utf8.first == UInt8(ascii: "#") { continue }
            let sBytes = Array(s.utf8)
            let idx = skipSedAddress(sBytes)
            if idx >= sBytes.count { continue }
            let cmdChar = sBytes[idx]
            let rest = Array(sBytes[(idx + 1)...])
            switch cmdChar {
            case UInt8(ascii: "e"):
                return (true, hasWrite, writeTarget)
            case UInt8(ascii: "w"), UInt8(ascii: "W"):
                hasWrite = true
                let t = bytesToString(rest).trimmingCharacters(in: .whitespacesAndNewlines)
                if !t.isEmpty && writeTarget.isEmpty {
                    writeTarget = t
                }
            case UInt8(ascii: "s"):
                if rest.isEmpty { continue }
                let delim = rest[0]
                var delimsFound = 0
                var flagsStart = -1
                var j = 1
                while j < rest.count {
                    if rest[j] == UInt8(ascii: "\\") && j + 1 < rest.count {
                        j += 2
                        continue
                    }
                    if rest[j] == delim {
                        delimsFound += 1
                        if delimsFound == 2 {
                            flagsStart = j + 1
                            break
                        }
                    }
                    j += 1
                }
                if flagsStart >= 0 && flagsStart <= rest.count {
                    let flags = Array(rest[flagsStart...])
                    var k = 0
                    while k < flags.count {
                        switch flags[k] {
                        case UInt8(ascii: "e"):
                            return (true, hasWrite, writeTarget)
                        case UInt8(ascii: "w"):
                            hasWrite = true
                            let t = sliceToString(flags, k + 1, flags.count)
                                .trimmingCharacters(in: .whitespacesAndNewlines)
                            if !t.isEmpty && writeTarget.isEmpty {
                                writeTarget = t
                            }
                            k = flags.count
                        default:
                            break
                        }
                        k += 1
                    }
                }
            default:
                break
            }
        }
        return (false, hasWrite, writeTarget)
    }

    private static func skipSedAddress(_ s: [UInt8]) -> Int {
        let n = s.count
        var i = 0
        while i < n {
            while i < n
                && (s[i] == UInt8(ascii: " ") || s[i] == UInt8(ascii: "\t")
                    || s[i] == UInt8(ascii: ",") || s[i] == UInt8(ascii: "!") || s[i] == UInt8(ascii: "{"))
            {
                i += 1
            }
            if i >= n { break }
            if s[i] >= UInt8(ascii: "0") && s[i] <= UInt8(ascii: "9") {
                while i < n && s[i] >= UInt8(ascii: "0") && s[i] <= UInt8(ascii: "9") {
                    i += 1
                }
                continue
            }
            if s[i] == UInt8(ascii: "$") {
                i += 1
                continue
            }
            if s[i] == UInt8(ascii: "/") {
                i += 1
                while i < n {
                    if s[i] == UInt8(ascii: "\\") && i + 1 < n {
                        i += 2
                        continue
                    }
                    if s[i] == UInt8(ascii: "/") {
                        i += 1
                        break
                    }
                    i += 1
                }
                while i < n && (s[i] == UInt8(ascii: "I") || s[i] == UInt8(ascii: "M")) {
                    i += 1
                }
                continue
            }
            if s[i] == UInt8(ascii: "\\") && i + 1 < n {
                let delim = s[i + 1]
                i += 2
                while i < n {
                    if s[i] == UInt8(ascii: "\\") && i + 1 < n {
                        i += 2
                        continue
                    }
                    if s[i] == delim {
                        i += 1
                        break
                    }
                    i += 1
                }
                while i < n && (s[i] == UInt8(ascii: "I") || s[i] == UInt8(ascii: "M")) {
                    i += 1
                }
                continue
            }
            break
        }
        return i
    }

    private static func classifySortCommand(_ args: [String]) -> (ShellRiskTier, String) {
        var tier: ShellRiskTier = .read
        var reason = ""
        var i = 0
        while i < args.count {
            let a = args[i]
            if a == "--" { break }
            let al = a.lowercased()
            if al == "--compress-program" || al.hasPrefix("--compress-program=") {
                return (.highRisk, "sort --compress-program executes arbitrary binary")
            }
            if a == "--output" {
                var target = ""
                if i + 1 < args.count {
                    target = args[i + 1]
                    i += 1
                }
                if !target.isEmpty && isSensitiveOrSystemTarget(target) {
                    return (.highRisk, "sort --output writes to sensitive/system path: \(target)")
                }
                tier = maxTier(tier, .write)
                reason = "sort writes output file (--output)"
                i += 1
                continue
            }
            if a.hasPrefix("--output=") {
                let target = String(a.dropFirst("--output=".count))
                if !target.isEmpty && isSensitiveOrSystemTarget(target) {
                    return (.highRisk, "sort --output writes to sensitive/system path: \(target)")
                }
                tier = maxTier(tier, .write)
                reason = "sort writes output file (--output)"
                i += 1
                continue
            }
            if a.hasPrefix("-") && !a.hasPrefix("--") && a.count > 1 {
                let aBytes = Array(a.utf8)
                var idx = 1
                while idx < aBytes.count {
                    switch aBytes[idx] {
                    case UInt8(ascii: "o"):
                        var target = ""
                        if idx + 1 < aBytes.count {
                            target = sliceToString(aBytes, idx + 1, aBytes.count)
                        } else if i + 1 < args.count {
                            target = args[i + 1]
                            i += 1
                        }
                        if !target.isEmpty && isSensitiveOrSystemTarget(target) {
                            return (.highRisk, "sort -o writes to sensitive/system path: \(target)")
                        }
                        tier = maxTier(tier, .write)
                        reason = "sort writes output file (-o)"
                        idx = aBytes.count
                    case UInt8(ascii: "k"), UInt8(ascii: "t"), UInt8(ascii: "T"), UInt8(ascii: "S"):
                        if idx == aBytes.count - 1 && i + 1 < args.count {
                            i += 1
                        }
                        idx = aBytes.count
                    default:
                        break
                    }
                    idx += 1
                }
                i += 1
                continue
            }
            i += 1
        }
        return (tier, reason)
    }

    private static func isSensitiveOrSystemDir(_ target: String) -> Bool {
        if FileSecurity.checkSensitivePath(target).blocked {
            return true
        }
        let norm = FileSecurity.normalizeSlash(target).lowercased()
        let systemPrefixes = [
            "/dev/", "/etc/", "/private/etc/", "/usr/", "/bin/", "/sbin/", "/boot/", "/sys/", "/proc/",
            "/system/", "/library/", "/root/", "/var/root/", "/private/var/root/", "/var/db/", "/private/var/db/",
            "c:/windows/", "c:/program files/", "c:/programdata/",
        ]
        for p in systemPrefixes {
            let trimmedPrefix = String(p.dropLast())
            if norm.utf8.starts(with: p.utf8) || norm == trimmedPrefix {
                return true
            }
        }
        return false
    }

    private static func classifyCdCommand(_ cmd: String, args: [String]) -> (ShellRiskTier, String) {
        var targets: [String] = []
        for a in args {
            if a == "--" || a == "-L" || a == "-P" || a == "-e" || a == "-@" { continue }
            targets.append(a)
        }
        if targets.isEmpty {
            return (.write, "\(cmd) without target changes directory to home")
        }
        var tier: ShellRiskTier = .read
        var reason = ""
        for t in targets {
            if isSensitiveOrSystemDir(t) {
                return (.highRisk, "\(cmd) targets sensitive or system directory: \(t)")
            }
            let norm = FileSecurity.normalizeSlash(t)
            let normBytes = Array(norm.utf8)
            let hasDrive = normBytes.count >= 2
                && ((normBytes[0] >= UInt8(ascii: "A") && normBytes[0] <= UInt8(ascii: "Z"))
                    || (normBytes[0] >= UInt8(ascii: "a") && normBytes[0] <= UInt8(ascii: "z")))
                && normBytes[1] == UInt8(ascii: ":")
            if norm == "-" || norm.contains("..") || norm.utf8.starts(with: "/".utf8) || hasDrive
                || norm.utf8.starts(with: "~".utf8) || norm.contains("$") || norm.contains("%")
            {
                tier = maxTier(tier, .write)
                reason = "\(cmd) navigates outside local relative workspace: \(t)"
            }
        }
        return (tier, reason)
    }

    private static func isDangerousEnvAssignment(_ assign: String) -> Bool {
        guard let eq = assign.firstIndex(of: "="), eq > assign.startIndex else {
            return false
        }
        let name = String(assign[..<eq]).trimmingCharacters(in: .whitespacesAndNewlines).uppercased()
        switch name {
        case "LD_PRELOAD", "LD_LIBRARY_PATH", "DYLD_INSERT_LIBRARIES", "DYLD_LIBRARY_PATH",
            "BASH_ENV", "ENV", "PROMPT_COMMAND", "IFS",
            "PYTHONSTARTUP", "NODE_OPTIONS", "RUBYOPT", "PERL5OPT":
            return true
        default:
            return false
        }
    }

    private static func isPowerShellEncodedFlag(_ arg: String) -> Bool {
        let al = arg.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let alBytes = Array(al.utf8)
        guard alBytes.count >= 2,
              alBytes[0] == UInt8(ascii: "-") || alBytes[0] == UInt8(ascii: "/")
        else {
            return false
        }
        let norm = "-" + String(decoding: alBytes[1...], as: UTF8.self)
        return norm == "-ec" || "-encodedcommand".hasPrefix(norm)
    }

    private static func checkInlineScriptEval(_ cmd: String, args: [String]) -> String? {
        for a in args {
            if a == "--" { break }
            let al = a.lowercased()
            switch cmd {
            case "python", "python2", "python3":
                if a == "-c" || (a.hasPrefix("-c") && !a.hasPrefix("--")) {
                    return "inline Python execution via \(cmd) -c"
                }
            case "node":
                if al == "-e" || al == "--eval" || al == "-p" || al == "--print"
                    || al.hasPrefix("--eval=") || al.hasPrefix("--print=")
                {
                    return "inline Node.js execution via node \(a)"
                }
            case "ruby":
                if a == "-e" || (a.hasPrefix("-") && !a.hasPrefix("--") && a.dropFirst().contains("e")) {
                    return "inline Ruby execution via ruby -e"
                }
            case "perl":
                if a == "-e" || a == "-E"
                    || (a.hasPrefix("-") && !a.hasPrefix("--") && a.dropFirst().contains(where: { $0 == "e" || $0 == "E" }))
                {
                    return "inline Perl execution via perl -e"
                }
            case "php":
                if a == "-r" || a == "-R" {
                    return "inline PHP execution via php \(a)"
                }
            default:
                break
            }
        }
        return nil
    }

    private static func classifyFindCommand(
        _ argTokens: [ShellToken],
        depth: Int
    ) -> (ShellRiskTier, String) {
        var tier: ShellRiskTier = .read
        var reason = ""
        var i = 0
        while i < argTokens.count {
            let a = argTokens[i].text
            if a == "-delete" {
                return (.highRisk, "find -delete removes files")
            }
            if a == "-exec" || a == "-execdir" || a == "-ok" || a == "-okdir" {
                var subTokens: [ShellToken] = []
                var j = i + 1
                while j < argTokens.count {
                    let t = argTokens[j].text
                    if t == ";" || t == "+" { break }
                    subTokens.append(argTokens[j])
                    j += 1
                }
                i = j
                if subTokens.isEmpty {
                    return (.highRisk, "find -exec with empty subcommand")
                }
                let subCmd = normalizeCmdName(subTokens[0].text)
                if subCmd == "rm" {
                    return (.highRisk, "find -exec invokes high-risk command: rm")
                }
                let subInfo = analyzeStage(subTokens, depth: depth + 1)
                if subInfo.tier == .highRisk {
                    let subReason = subInfo.reasons.first.map { "find -exec: \($0)" }
                        ?? "find -exec invokes high-risk command: \(subCmd)"
                    return (.highRisk, subReason)
                }
                if ShellRiskTier.write.rank > tier.rank {
                    tier = .write
                    reason = "find -exec invokes subcommand: \(subCmd)"
                }
            }
            i += 1
        }
        return (tier, reason)
    }

    private static func hasSedInPlace(_ args: [String]) -> Bool {
        var i = 0
        while i < args.count {
            let a = args[i]
            if a == "--" { break }
            if a == "--in-place" || a.hasPrefix("--in-place=") {
                return true
            }
            if a == "-e" || a == "--expression" || a == "-f" || a == "--file" {
                i += 2
                continue
            }
            if a.hasPrefix("-") && !a.hasPrefix("--") && a.count > 1 {
                let aBytes = Array(a.utf8)
                var idx = 1
                while idx < aBytes.count {
                    switch aBytes[idx] {
                    case UInt8(ascii: "i"):
                        return true
                    case UInt8(ascii: "e"), UInt8(ascii: "f"):
                        if idx == aBytes.count - 1 {
                            i += 1
                        }
                        idx = aBytes.count
                    default:
                        break
                    }
                    idx += 1
                }
            }
            i += 1
        }
        return false
    }

    private static func classifyHTTPClientCommand(_ cmd: String, args: [String]) -> (ShellRiskTier, String) {
        for a in args {
            let al = a.lowercased()
            if al == "-o" || al == "--output" || al == "--remote-name" || al == "-outfile"
                || al == "-d" || al == "--data" || al == "--data-binary" || al == "--data-raw"
                || al == "-f" || al == "--form"
                || al == "-t" || al == "--upload-file"
                || al == "-x" || al == "--request" || al == "-method"
            {
                return (.write, "\(cmd) writes file or sends mutating HTTP request")
            }
        }
        return (.read, "")
    }

    private static func classifyInfraCommand(_ cmd: String, args: [String]) -> (ShellRiskTier, String) {
        guard let first = args.first else {
            return (.read, "")
        }
        let sub = first.lowercased()
        switch sub {
        case "ps", "images", "logs", "inspect", "get", "describe", "version", "info",
            "list", "status", "plan", "show", "output":
            return (.read, "")
        case "delete", "destroy", "prune", "drain", "cordon", "rm", "rmi":
            if hasAnyFlag(args, ["-f", "--force", "--all", "-a"])
                || sub == "destroy" || sub == "delete" || sub == "prune"
            {
                return (.highRisk, "\(cmd) destructive action: \(sub)")
            }
            return (.write, "\(cmd) \(sub)")
        case "system":
            if args.count > 1 && args[1].lowercased() == "prune" {
                return (.highRisk, "docker system prune")
            }
        default:
            break
        }
        for a in args where a == "--privileged" {
            return (.highRisk, "\(cmd) --privileged")
        }
        return (.write, "\(cmd) \(sub)")
    }

    private static func isReadOnlyToolVersionOrQuery(_ cmd: String, args: [String]) -> Bool {
        guard let rawFirst = args.first else { return false }
        let first = rawFirst.lowercased()
        if first == "-v" || first == "--version" || first == "version"
            || first == "--help" || first == "-h" || first == "help"
        {
            return true
        }
        if cmd == "go" && (first == "env" || first == "list" || first == "doc") {
            if first == "env" {
                for a in args.dropFirst() where a == "-w" || a == "-u" {
                    return false
                }
            }
            return true
        }
        return false
    }
}
