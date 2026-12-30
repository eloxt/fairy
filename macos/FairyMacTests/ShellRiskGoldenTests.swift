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

        await ProcessGroupRunner.terminateProcessGroup(pid: spawned.pid, gracePeriodNanoseconds: 150_000_000)

        XCTAssertFalse(ProcessGroupRunner.isProcessAlive(pid: spawned.pid))
        XCTAssertFalse(ProcessGroupRunner.isProcessAlive(pid: grandchildPID))
        XCTAssertFalse(ProcessGroupRunner.isProcessGroupAlive(pid: spawned.pid))
    }
}
