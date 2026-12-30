import Darwin
import FairyCore
import Foundation
import XCTest
@testable import Fairy

final class ShellRiskGoldenTests: XCTestCase {
    private struct GoldenSuite: Decodable {
        let version: Int
        let description: String
        let cases: [GoldenCase]
    }

    private struct GoldenCase: Decodable {
        let name: String
        let command: String
        let wantTier: ShellRiskTier

        enum CodingKeys: String, CodingKey {
            case name
            case command
            case wantTier = "want_tier"
        }
    }

    private static var goldenFileURL: URL {
        URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // FairyMacTests
            .deletingLastPathComponent() // macos
            .deletingLastPathComponent() // repo root
            .appendingPathComponent("shared/testdata/golden/shellrisk_golden.json")
    }

    func testShellRiskGoldenVectorsMatchGo100Percent() throws {
        let data = try Data(contentsOf: Self.goldenFileURL)
        let suite = try JSONDecoder().decode(GoldenSuite.self, from: data)

        XCTAssertGreaterThanOrEqual(suite.cases.count, 60, "Expected at least 60 ShellRisk golden vectors")

        for tc in suite.cases {
            let got = ShellRisk.analyze(tc.command)
            XCTAssertEqual(
                got.tier,
                tc.wantTier,
                "shellrisk/\(tc.name): cmd=\(tc.command) got=\(got.tier.rawValue) reasons=\(got.reasons) want=\(tc.wantTier.rawValue)"
            )
            XCTAssertEqual(got.label, ShellRisk.tierLabel(tc.wantTier), "shellrisk/\(tc.name) label mismatch")
            XCTAssertEqual(
                ShellRisk.isHighRisk(tc.command),
                tc.wantTier == .highRisk,
                "shellrisk/\(tc.name) isHighRisk mismatch"
            )
        }
    }

    func testShellExecutionGuardDualTokenValidation() throws {
        // High-risk command requires BOTH approvalID and approvalToken even in allowAll when confirmHighRiskShell is true.
        XCTAssertThrowsError(
            try ShellExecutionGuard.validateApproval(
                risk: .highRisk,
                approvalMode: .allowAll,
                approvalID: "appr_123",
                approvalToken: ""
            )
        ) { err in
            XCTAssertEqual(err as? ShellApprovalError, .highRiskApprovalRequired)
            XCTAssertEqual((err as? ShellApprovalError)?.protocolErrorCode, "high_risk_approval_required")
        }

        XCTAssertThrowsError(
            try ShellExecutionGuard.validateApproval(
                risk: .highRisk,
                approvalMode: .allowAll,
                approvalID: "   ",
                approvalToken: "tok_abc"
            )
        ) { err in
            XCTAssertEqual(err as? ShellApprovalError, .highRiskApprovalRequired)
        }

        XCTAssertNoThrow(
            try ShellExecutionGuard.validateApproval(
                risk: .highRisk,
                approvalMode: .allowAll,
                approvalID: "appr_123",
                approvalToken: "tok_abc"
            )
        )

        // Tiered mode requires BOTH tokens for read and write commands too.
        for tier in [ShellRiskTier.read, .write] {
            XCTAssertThrowsError(
                try ShellExecutionGuard.validateApproval(
                    risk: tier,
                    approvalMode: .tiered,
                    approvalID: nil,
                    approvalToken: "tok_abc"
                )
            ) { err in
                XCTAssertEqual(err as? ShellApprovalError, .approvalRequired)
                XCTAssertEqual((err as? ShellApprovalError)?.protocolErrorCode, "approval_required")
            }

            XCTAssertThrowsError(
                try ShellExecutionGuard.validateApproval(
                    risk: tier,
                    approvalMode: .tiered,
                    approvalID: "appr_123",
                    approvalToken: nil
                )
            ) { err in
                XCTAssertEqual(err as? ShellApprovalError, .approvalRequired)
            }

            XCTAssertNoThrow(
                try ShellExecutionGuard.validateApproval(
                    risk: tier,
                    approvalMode: .tiered,
                    approvalID: "appr_123",
                    approvalToken: "tok_abc"
                )
            )

            // allowAll permits read/write without approval tokens.
            XCTAssertNoThrow(
                try ShellExecutionGuard.validateApproval(
                    risk: tier,
                    approvalMode: .allowAll,
                    approvalID: nil,
                    approvalToken: nil
                )
            )
        }
    }

    func testSanitizeShellEnvStripsSecretsAndCFBundleIdentifier() {
        let input: [String: String] = [
            "PATH": "/usr/bin:/bin",
            "HOME": "/Users/tester",
            "LANG": "en_US.UTF-8",
            "TERM": "xterm-256color",
            "__CFBundleIdentifier": "com.eloxt.fairy",
            "__cfbundleidentifier": "com.eloxt.fairy",
            "AWS_ACCESS_KEY_ID": "AKIA123",
            "AWS_SECRET_ACCESS_KEY": "secret",
            "OPENAI_API_KEY": "sk-openai",
            "ANTHROPIC_API_KEY": "sk-ant",
            "FAIRY_SERVER_URL": "https://fairy.eloxt.cn",
            "GITHUB_TOKEN": "ghp_123",
            "CUSTOM_TOKEN": "tok",
            "MY_SECRET": "sec",
            "DB_PASSWORD": "pw",
            "SERVICE_API_KEY": "k",
            "DATABASE_URL": "postgres://user:pass@localhost/db",
            "REDIS_URL": "redis://localhost",
            "DYLD_INSERT_LIBRARIES": "/tmp/evil.dylib",
            "LD_PRELOAD": "/tmp/evil.so",
            "BASH_ENV": "/tmp/inject.sh",
            "ENV": "/tmp/inject_sh.sh",
            "PROMPT_COMMAND": "id",
            "IFS": ":",
            "ZDOTDIR": "/tmp/zdot",
            "PYTHONSTARTUP": "/tmp/pystart.py",
            "PYTHONPATH": "/tmp/pylib",
            "NODE_OPTIONS": "--require=/tmp/hook.js",
            "RUBYOPT": "-r/tmp/hook",
            "PERL5OPT": "-M/tmp/hook",
            "TMPDIR": "/tmp/original",
        ]

        let clean = sanitizeShellEnv(input)
        XCTAssertEqual(clean["PATH"], "/usr/bin:/bin")
        XCTAssertEqual(clean["HOME"], "/Users/tester")
        XCTAssertEqual(clean["LANG"], "en_US.UTF-8")
        XCTAssertEqual(clean["TERM"], "xterm-256color")
        XCTAssertEqual(clean["TMPDIR"], "/tmp/original")

        let forbiddenKeys = [
            "__CFBundleIdentifier", "__cfbundleidentifier",
            "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY",
            "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "FAIRY_SERVER_URL",
            "GITHUB_TOKEN", "CUSTOM_TOKEN", "MY_SECRET", "DB_PASSWORD",
            "SERVICE_API_KEY", "DATABASE_URL", "REDIS_URL",
            "DYLD_INSERT_LIBRARIES", "LD_PRELOAD",
            "BASH_ENV", "ENV", "PROMPT_COMMAND", "IFS", "ZDOTDIR",
            "PYTHONSTARTUP", "PYTHONPATH", "NODE_OPTIONS", "RUBYOPT", "PERL5OPT",
        ]
        for key in forbiddenKeys {
            XCTAssertNil(clean[key], "Expected sensitive env var \(key) to be stripped")
        }

        // Scratch dir override sets TMPDIR/TMP/TEMP cleanly.
        let withScratch = ShellRisk.sanitizeShellEnv(input, scratchDir: "/tmp/fairy-scratch")
        XCTAssertEqual(withScratch["TMPDIR"], "/tmp/fairy-scratch")
        XCTAssertEqual(withScratch["TMP"], "/tmp/fairy-scratch")
        XCTAssertEqual(withScratch["TEMP"], "/tmp/fairy-scratch")
    }

    func testProcessGroupRunnerTerminatesChildAndGrandchildWithZeroOrphans() async throws {
        let fm = FileManager.default
        let workDir = fm.temporaryDirectory.appendingPathComponent("fairy-pgid-test-\(UUID().uuidString)", isDirectory: true)
        try fm.createDirectory(at: workDir, withIntermediateDirectories: true)
        defer { try? fm.removeItem(at: workDir) }

        let pidFile = workDir.appendingPathComponent("grandchild.pid")
        // Spawn a shell that launches a background grandchild `sleep 30` and waits on it.
        let cmd = "sleep 30 & echo $! > '\(pidFile.path)'; wait"
        let spawned = try ProcessGroupRunner.spawnShell(
            command: cmd,
            shellPath: "/bin/sh",
            workingDirectory: workDir.path,
            environment: ["PATH": "/usr/bin:/bin", "__CFBundleIdentifier": "com.eloxt.fairy"]
        )

        // Wait up to 2s for grandchild PID to be written.
        var grandchildPID: pid_t = 0
        for _ in 0..<100 {
            if let text = try? String(contentsOf: pidFile, encoding: .utf8)
                .trimmingCharacters(in: .whitespacesAndNewlines),
               let parsed = pid_t(text),
               parsed > 0
            {
                grandchildPID = parsed
                break
            }
            try await Task.sleep(nanoseconds: 20_000_000)
        }
        XCTAssertGreaterThan(grandchildPID, 0, "Expected grandchild sleep PID to be recorded")

        // Confirm child is its own process group leader and grandchild shares the same pgid.
        XCTAssertEqual(Darwin.getpgid(spawned.pid), spawned.pid)
        XCTAssertEqual(Darwin.getpgid(grandchildPID), spawned.pid)
        XCTAssertTrue(ProcessGroupRunner.isProcessAlive(pid: spawned.pid))
        XCTAssertTrue(ProcessGroupRunner.isProcessAlive(pid: grandchildPID))

        // Kill entire process group (-pgid) and confirm zero orphans survive.
        await ProcessGroupRunner.terminateProcessGroup(pid: spawned.pid, gracePeriodNanoseconds: 350_000_000)

        XCTAssertFalse(ProcessGroupRunner.isProcessAlive(pid: spawned.pid), "Child shell must be terminated")
        XCTAssertFalse(ProcessGroupRunner.isProcessAlive(pid: grandchildPID), "Grandchild sleep must be terminated (zero orphans)")
        XCTAssertFalse(ProcessGroupRunner.isProcessGroupAlive(pid: spawned.pid), "Process group must be empty")
    }

    func testProcessGroupRunnerEscalatesToSIGKILLWhenSIGTERMIsIgnored() async throws {
        let fm = FileManager.default
        let workDir = fm.temporaryDirectory.appendingPathComponent("fairy-pgid-sigkill-\(UUID().uuidString)", isDirectory: true)
        try fm.createDirectory(at: workDir, withIntermediateDirectories: true)
        defer { try? fm.removeItem(at: workDir) }

        let pidFile = workDir.appendingPathComponent("stubborn.pid")
        // Ignore SIGTERM in both parent shell and grandchild subshell so SIGKILL escalation is exercised.
        let cmd = "trap '' TERM; (trap '' TERM; sleep 30) & echo $! > '\(pidFile.path)'; wait"
        let spawned = try ProcessGroupRunner.spawnShell(
            command: cmd,
            shellPath: "/bin/sh",
            workingDirectory: workDir.path,
            environment: ["PATH": "/usr/bin:/bin"]
        )

        var grandchildPID: pid_t = 0
        for _ in 0..<100 {
            if let text = try? String(contentsOf: pidFile, encoding: .utf8)
                .trimmingCharacters(in: .whitespacesAndNewlines),
               let parsed = pid_t(text),
               parsed > 0
            {
                grandchildPID = parsed
                break
            }
            try await Task.sleep(nanoseconds: 20_000_000)
        }
        XCTAssertGreaterThan(grandchildPID, 0)
        XCTAssertTrue(ProcessGroupRunner.isProcessAlive(pid: grandchildPID))

        await ProcessGroupRunner.terminateProcessGroup(spawned, gracePeriodNanoseconds: 150_000_000)

        XCTAssertTrue(spawned.isLeaderReaped)
        XCTAssertFalse(ProcessGroupRunner.isProcessAlive(pid: spawned.pid))
        XCTAssertFalse(ProcessGroupRunner.isProcessAlive(pid: grandchildPID))
        XCTAssertFalse(ProcessGroupRunner.isProcessGroupAlive(pid: spawned.pid))
    }

    func testDeeplyNestedArithmeticExpansionFailsClosedWithoutStackOverflow() {
        let depth = 200
        let nested = "echo " + String(repeating: "$((", count: depth) + "1" + String(repeating: "))", count: depth)
        let result = ShellRisk.analyze(nested)
        XCTAssertEqual(
            result.tier,
            .highRisk,
            "200-level nested $(( must fail-closed as high_risk without crashing; reasons=\(result.reasons)"
        )
    }

    func testProcessGroupRunnerIsolatesParentFileDescriptorsWithCLOEXEC() async throws {
        // Open an unrelated extra pipe in the parent that MUST NOT be inherited by the child.
        var extraPipe: [Int32] = [-1, -1]
        XCTAssertEqual(Darwin.pipe(&extraPipe), 0)
        let extraRead = extraPipe[0]
        let extraWrite = extraPipe[1]
        defer { _ = Darwin.close(extraRead) }

        // Open a stdout pipe to capture child output.
        var outPipe: [Int32] = [-1, -1]
        XCTAssertEqual(Darwin.pipe(&outPipe), 0)
        let outRead = outPipe[0]
        let outWrite = outPipe[1]
        defer { _ = Darwin.close(outRead) }

        // Spawn a long-lived child that prints a marker and sleeps; also verifies stdin is /dev/null (EOF).
        let spawned = try ProcessGroupRunner.spawnShell(
            command: "cat; echo ready; sleep 30",
            shellPath: "/bin/sh",
            environment: ["PATH": "/usr/bin:/bin"],
            stdoutFD: outWrite
        )

        // Close parent's write ends immediately after spawn.
        _ = Darwin.close(extraWrite)
        _ = Darwin.close(outWrite)

        // If extraWrite leaked to the child, read(extraRead) would block forever!
        // With POSIX_SPAWN_CLOEXEC_DEFAULT, read(extraRead) returns 0 (EOF) immediately.
        var buf = [UInt8](repeating: 0, count: 16)
        let nExtra = Darwin.read(extraRead, &buf, buf.count)
        XCTAssertEqual(nExtra, 0, "Parent extra pipe write FD must NOT be inherited by child process")

        // Also confirm child's stdin was bound to /dev/null (so `cat` immediately hit EOF) and stdout emitted `ready`.
        var outBuf = [UInt8](repeating: 0, count: 64)
        let nOut = Darwin.read(outRead, &outBuf, outBuf.count)
        XCTAssertGreaterThan(nOut, 0)
        let output = String(decoding: outBuf.prefix(nOut), as: UTF8.self)
            .trimmingCharacters(in: .whitespacesAndNewlines)
        XCTAssertEqual(output, "ready")

        await ProcessGroupRunner.terminateProcessGroup(spawned, gracePeriodNanoseconds: 200_000_000)
        XCTAssertTrue(spawned.isLeaderReaped)
        XCTAssertFalse(ProcessGroupRunner.isProcessGroupAlive(pid: spawned.pgid))
    }

    func testTerminateProcessGroupHonorsGracePeriodInsideCancelledTask() async throws {
        let fm = FileManager.default
        let workDir = fm.temporaryDirectory.appendingPathComponent("fairy-pgid-cancelled-\(UUID().uuidString)", isDirectory: true)
        try fm.createDirectory(at: workDir, withIntermediateDirectories: true)
        defer { try? fm.removeItem(at: workDir) }

        let pidFile = workDir.appendingPathComponent("stubborn_cancel.pid")
        let cmd = "trap '' TERM; (trap '' TERM; sleep 30) & echo $! > '\(pidFile.path)'; wait"
        let spawned = try ProcessGroupRunner.spawnShell(
            command: cmd,
            shellPath: "/bin/sh",
            workingDirectory: workDir.path,
            environment: ["PATH": "/usr/bin:/bin"]
        )

        var grandchildPID: pid_t = 0
        for _ in 0..<100 {
            if let text = try? String(contentsOf: pidFile, encoding: .utf8)
                .trimmingCharacters(in: .whitespacesAndNewlines),
               let parsed = pid_t(text),
               parsed > 0
            {
                grandchildPID = parsed
                break
            }
            try await Task.sleep(nanoseconds: 20_000_000)
        }
        XCTAssertGreaterThan(grandchildPID, 0)

        let graceNs: UInt64 = 180_000_000
        let cancelledTask = Task<UInt64, Never> {
            // Ensure this task is already cancelled before entering terminateProcessGroup.
            withUnsafeCurrentTask { $0?.cancel() }
            XCTAssertTrue(Task.isCancelled)
            let start = DispatchTime.now().uptimeNanoseconds
            await ProcessGroupRunner.terminateProcessGroup(spawned, gracePeriodNanoseconds: graceNs)
            return DispatchTime.now().uptimeNanoseconds &- start
        }

        let elapsedNs = await cancelledTask.value
        XCTAssertGreaterThanOrEqual(
            elapsedNs,
            140_000_000,
            "Grace period must wait in real time inside a cancelled Task (no 0ms busy-spin short-circuit)"
        )
        XCTAssertTrue(spawned.isLeaderReaped)
        XCTAssertFalse(ProcessGroupRunner.isProcessAlive(pid: spawned.pid))
        XCTAssertFalse(ProcessGroupRunner.isProcessAlive(pid: grandchildPID))
        XCTAssertFalse(ProcessGroupRunner.isProcessGroupAlive(pid: spawned.pgid))
    }

    func testConcurrentWaitReapLeaderAndTerminateProcessGroupDoesNotDeadlock() async throws {
        // Spawn a child that ignores SIGTERM so terminateProcessGroup MUST escalate to SIGKILL.
        let spawned = try ProcessGroupRunner.spawnShell(
            command: "trap '' TERM; sleep 30",
            shellPath: "/bin/sh",
            environment: ["PATH": "/usr/bin:/bin"]
        )
        XCTAssertTrue(ProcessGroupRunner.isProcessAlive(pid: spawned.pid))

        let enteredWait = DispatchSemaphore(value: 0)
        let finishedWait = DispatchSemaphore(value: 0)
        DispatchQueue.global(qos: .userInitiated).async {
            enteredWait.signal()
            spawned.waitReapLeader()
            finishedWait.signal()
        }

        XCTAssertEqual(enteredWait.wait(timeout: .now() + 1.0), .success)
        // Give the background thread a moment to enter waitReapLeader() before concurrent termination.
        try await Task.sleep(nanoseconds: 30_000_000)

        let start = DispatchTime.now().uptimeNanoseconds
        await ProcessGroupRunner.terminateProcessGroup(spawned, gracePeriodNanoseconds: 120_000_000)
        let elapsedNs = DispatchTime.now().uptimeNanoseconds &- start

        XCTAssertLessThan(
            elapsedNs,
            500_000_000,
            "Concurrent waitReapLeader() must never deadlock terminateProcessGroup() SIGKILL escalation"
        )
        XCTAssertEqual(finishedWait.wait(timeout: .now() + 0.5), .success)
        XCTAssertTrue(spawned.isLeaderReaped)
        XCTAssertTrue(spawned.isGroupTerminated)
        XCTAssertFalse(ProcessGroupRunner.isProcessAlive(pid: spawned.pid))
        XCTAssertFalse(ProcessGroupRunner.isProcessGroupAlive(pid: spawned.pgid))

        // Second terminateProcessGroup call must immediately short-circuit on groupTerminated.
        let secondStart = DispatchTime.now().uptimeNanoseconds
        await ProcessGroupRunner.terminateProcessGroup(spawned, gracePeriodNanoseconds: 500_000_000)
        let secondElapsedNs = DispatchTime.now().uptimeNanoseconds &- secondStart
        XCTAssertLessThan(secondElapsedNs, 50_000_000, "Repeated terminateProcessGroup must return immediately")
    }
}
