import Darwin
import Foundation
import XCTest
@testable import Fairy

final class FileSecurityGoldenTests: XCTestCase {
    private struct GoldenSuite: Decodable {
        let version: Int
        let description: String
        let checkSensitivePath: [SensitiveCase]
        let isUnsafeRawPath: [UnsafeRawCase]
        let hasRelativeParentEscape: [ParentEscapeCase]
        let isWithinRoot: [WithinRootCase]
        let validateAuthorizedPath: [ValidateAuthCase]

        enum CodingKeys: String, CodingKey {
            case version
            case description
            case checkSensitivePath = "check_sensitive_path"
            case isUnsafeRawPath = "is_unsafe_raw_path"
            case hasRelativeParentEscape = "has_relative_parent_escape"
            case isWithinRoot = "is_within_root"
            case validateAuthorizedPath = "validate_authorized_path"
        }
    }

    private struct SensitiveCase: Decodable {
        let name: String
        let path: String
        let blocked: Bool
    }

    private struct UnsafeRawCase: Decodable {
        let name: String
        let path: String
        let unsafe: Bool
    }

    private struct ParentEscapeCase: Decodable {
        let name: String
        let path: String
        let escapes: Bool
    }

    private struct WithinRootCase: Decodable {
        let name: String
        let root: String
        let target: String
        let ok: Bool
        let rel: String
    }

    private struct ValidateAuthCase: Decodable {
        let name: String
        let roots: [String]
        let target: String
        let wantError: String
        let wantRel: String

        enum CodingKeys: String, CodingKey {
            case name
            case roots
            case target
            case wantError = "want_error"
            case wantRel = "want_rel"
        }
    }

    private static var goldenFileURL: URL {
        URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // FairyMacTests
            .deletingLastPathComponent() // macos
            .deletingLastPathComponent() // repo root
            .appendingPathComponent("shared/testdata/golden/filesecurity_golden.json")
    }

    func testFileSecurityGoldenVectorsMatchGo100Percent() throws {
        let data = try Data(contentsOf: Self.goldenFileURL)
        let suite = try JSONDecoder().decode(GoldenSuite.self, from: data)

        let total = suite.checkSensitivePath.count
            + suite.isUnsafeRawPath.count
            + suite.hasRelativeParentEscape.count
            + suite.isWithinRoot.count
            + suite.validateAuthorizedPath.count
        XCTAssertGreaterThanOrEqual(total, 60, "Expected at least 60 FileSecurity golden vectors")

        for tc in suite.checkSensitivePath {
            let (gotBlocked, reason) = FileSecurity.checkSensitivePath(tc.path)
            XCTAssertEqual(
                gotBlocked,
                tc.blocked,
                "check_sensitive_path/\(tc.name): path=\(tc.path) reason=\(reason)"
            )
        }

        for tc in suite.isUnsafeRawPath {
            let (gotUnsafe, reason) = FileSecurity.isUnsafeRawPath(tc.path)
            XCTAssertEqual(
                gotUnsafe,
                tc.unsafe,
                "is_unsafe_raw_path/\(tc.name): path=\(tc.path) reason=\(reason)"
            )
        }

        for tc in suite.hasRelativeParentEscape {
            let got = FileSecurity.hasRelativeParentEscape(tc.path)
            XCTAssertEqual(got, tc.escapes, "has_relative_parent_escape/\(tc.name): path=\(tc.path)")
        }

        for tc in suite.isWithinRoot {
            let (rel, ok) = FileSecurity.isWithinRoot(root: tc.root, target: tc.target)
            XCTAssertEqual(ok, tc.ok, "is_within_root/\(tc.name): root=\(tc.root) target=\(tc.target)")
            if ok {
                XCTAssertEqual(rel, tc.rel, "is_within_root/\(tc.name) rel mismatch")
            }
        }

        for tc in suite.validateAuthorizedPath {
            do {
                let (_, rel) = try FileSecurity.validateAuthorizedPath(realRoots: tc.roots, realTarget: tc.target)
                XCTAssertEqual(tc.wantError, "", "validate_authorized_path/\(tc.name): expected error \(tc.wantError)")
                XCTAssertEqual(rel, tc.wantRel, "validate_authorized_path/\(tc.name) rel mismatch")
            } catch let secErr as FileSecurityError {
                XCTAssertEqual(
                    secErr.goldenErrorCode,
                    tc.wantError,
                    "validate_authorized_path/\(tc.name): unexpected error \(secErr)"
                )
            }
        }
    }

    func testResolveAndValidateFS_SymlinksNonExistentAndSiblingTrap() throws {
        let fm = FileManager.default
        let base = fm.temporaryDirectory.appendingPathComponent("fairy-fs-test-\(UUID().uuidString)", isDirectory: true)
        defer { try? fm.removeItem(at: base) }

        let authDir = base.appendingPathComponent("authorized", isDirectory: true)
        let subDir = authDir.appendingPathComponent("sub", isDirectory: true)
        let outsideDir = base.appendingPathComponent("outside", isDirectory: true)
        try fm.createDirectory(at: subDir, withIntermediateDirectories: true)
        try fm.createDirectory(at: outsideDir, withIntermediateDirectories: true)

        let okFile = subDir.appendingPathComponent("hello.txt")
        try Data("hi".utf8).write(to: okFile)
        try Data("SECRET=1".utf8).write(to: authDir.appendingPathComponent(".env"))
        try Data("SECRET=".utf8).write(to: authDir.appendingPathComponent(".env.example"))
        let outsideSecret = outsideDir.appendingPathComponent("secret.txt")
        try Data("top-secret".utf8).write(to: outsideSecret)

        let dirs = [AuthorizedDir(alias: "工作区", path: authDir.path)]

        // 1. Valid alias relative path
        let resolved = try FileSecurity.resolveAndValidateFS(dirs: dirs, rawPath: "工作区/sub/hello.txt")
        XCTAssertEqual(resolved.displayPath, "工作区/sub/hello.txt")
        XCTAssertEqual(resolved.relPath, "sub/hello.txt")

        // 2. Non-existent nested write path allowed with allowNonExistent = true
        let resolvedNew = try FileSecurity.resolveAndValidateFS(
            dirs: dirs,
            rawPath: "newdir/nested/note.md",
            options: ResolveOptions(allowNonExistent: true)
        )
        XCTAssertEqual(resolvedNew.relPath, "newdir/nested/note.md")

        // 3. requireDir rejects regular file and accepts directory
        XCTAssertThrowsError(
            try FileSecurity.resolveAndValidateFS(
                dirs: dirs,
                rawPath: "sub/hello.txt",
                options: ResolveOptions(requireDir: true)
            )
        ) { err in
            XCTAssertEqual(err as? FileSecurityError, .directoryRequired)
        }
        _ = try FileSecurity.resolveAndValidateFS(
            dirs: dirs,
            rawPath: "sub",
            options: ResolveOptions(requireDir: true)
        )

        // 4. .env blocked vs .env.example allowed
        XCTAssertThrowsError(try FileSecurity.resolveAndValidateFS(dirs: dirs, rawPath: ".env")) { err in
            guard case .sensitiveFileBlocked = err as? FileSecurityError else {
                return XCTFail("Expected sensitiveFileBlocked, got \(err)")
            }
        }
        _ = try FileSecurity.resolveAndValidateFS(dirs: dirs, rawPath: ".env.example")

        // 5. Parent traversal blocked
        XCTAssertThrowsError(try FileSecurity.resolveAndValidateFS(dirs: dirs, rawPath: "../outside/secret.txt")) { err in
            XCTAssertEqual(err as? FileSecurityError, .pathOutsideAuthorizedDirs)
        }

        // 6. Symlink pointing outside authorized root (file + dir + dangling)
        let escFile = authDir.appendingPathComponent("escape.txt")
        try fm.createSymbolicLink(atPath: escFile.path, withDestinationPath: outsideSecret.path)
        XCTAssertThrowsError(try FileSecurity.resolveAndValidateFS(dirs: dirs, rawPath: "escape.txt")) { err in
            XCTAssertEqual(err as? FileSecurityError, .pathOutsideAuthorizedDirs)
        }

        let escDir = authDir.appendingPathComponent("escape_dir")
        try fm.createSymbolicLink(atPath: escDir.path, withDestinationPath: outsideDir.path)
        XCTAssertThrowsError(
            try FileSecurity.resolveAndValidateFS(
                dirs: dirs,
                rawPath: "escape_dir/new_pwn.txt",
                options: ResolveOptions(allowNonExistent: true)
            )
        ) { err in
            XCTAssertEqual(err as? FileSecurityError, .pathOutsideAuthorizedDirs)
        }

        let danglingOut = authDir.appendingPathComponent("dangling_out.txt")
        try fm.createSymbolicLink(
            atPath: danglingOut.path,
            withDestinationPath: outsideDir.appendingPathComponent("nonexistent.txt").path
        )
        XCTAssertThrowsError(
            try FileSecurity.resolveAndValidateFS(
                dirs: dirs,
                rawPath: "dangling_out.txt",
                options: ResolveOptions(allowNonExistent: true)
            )
        ) { err in
            XCTAssertEqual(err as? FileSecurityError, .pathOutsideAuthorizedDirs)
        }

        let danglingSens = authDir.appendingPathComponent("dangling_sens")
        try fm.createSymbolicLink(
            atPath: danglingSens.path,
            withDestinationPath: outsideDir.appendingPathComponent(".ssh/id_rsa").path
        )
        XCTAssertThrowsError(
            try FileSecurity.resolveAndValidateFS(
                dirs: dirs,
                rawPath: "dangling_sens",
                options: ResolveOptions(allowNonExistent: true)
            )
        ) { err in
            guard case .sensitiveFileBlocked = err as? FileSecurityError else {
                return XCTFail("Expected sensitiveFileBlocked for dangling sensitive symlink, got \(err)")
            }
        }

        // 7. Sibling prefix collision blocked
        let siblingDir = base.appendingPathComponent("authorized-other", isDirectory: true)
        try fm.createDirectory(at: siblingDir, withIntermediateDirectories: true)
        let siblingFile = siblingDir.appendingPathComponent("nope.txt")
        try Data("no".utf8).write(to: siblingFile)
        XCTAssertThrowsError(try FileSecurity.resolveAndValidateFS(dirs: dirs, rawPath: siblingFile.path)) { err in
            XCTAssertEqual(err as? FileSecurityError, .pathOutsideAuthorizedDirs)
        }
    }

    func testThreeStageTOCTOUDefenseBlocksSymlinkSwapAtEveryStage() throws {
        let fm = FileManager.default
        let base = fm.temporaryDirectory.appendingPathComponent("fairy-toctou-test-\(UUID().uuidString)", isDirectory: true)
        defer { try? fm.removeItem(at: base) }

        let authDir = base.appendingPathComponent("authorized", isDirectory: true)
        let outsideDir = base.appendingPathComponent("outside", isDirectory: true)
        try fm.createDirectory(at: authDir, withIntermediateDirectories: true)
        try fm.createDirectory(at: outsideDir, withIntermediateDirectories: true)

        let outsideTarget = outsideDir.appendingPathComponent("victim.txt")
        try Data("original-outside-content".utf8).write(to: outsideTarget)

        // Happy-path atomic write creates nested directories and writes atomically with zero temp leftovers.
        let goodPath = authDir.appendingPathComponent("nested/deep/hello.txt").path
        let written = try FileSecurity.atomicWriteWithinAuthorizedRoots(
            targetPath: goodPath,
            data: Data("safe-v1".utf8),
            authorizedRoots: [authDir.path]
        )
        XCTAssertEqual(try String(contentsOfFile: written.realPath, encoding: .utf8), "safe-v1")
        let parentContents = try fm.contentsOfDirectory(atPath: (written.realPath as NSString).deletingLastPathComponent)
        XCTAssertEqual(parentContents, ["hello.txt"])

        // Overwrite existing file atomically.
        _ = try FileSecurity.atomicWriteWithinAuthorizedRoots(
            targetPath: goodPath,
            data: Data("safe-v2".utf8),
            authorizedRoots: [authDir.path]
        )
        XCTAssertEqual(try String(contentsOfFile: written.realPath, encoding: .utf8), "safe-v2")

        // Stage 1 race: ancestor swapped to escaping symlink right before createDirectory.
        let stage1ParentPath = authDir.appendingPathComponent("race1").path
        let stage1TargetPath = (stage1ParentPath as NSString).appendingPathComponent("sub/file.txt")
        let outsideDirPath = outsideDir.path
        XCTAssertThrowsError(
            try FileSecurity.atomicWriteWithinAuthorizedRoots(
                targetPath: stage1TargetPath,
                data: Data("pwned-stage1".utf8),
                authorizedRoots: [authDir.path],
                testStageHook: { stage in
                    if stage == .beforeCreateDirectory {
                        try FileManager.default.createSymbolicLink(atPath: stage1ParentPath, withDestinationPath: outsideDirPath)
                    }
                }
            )
        ) { err in
            XCTAssertEqual(err as? FileSecurityError, .pathOutsideAuthorizedDirs)
        }
        XCTAssertFalse(fm.fileExists(atPath: outsideDir.appendingPathComponent("sub/file.txt").path))

        // Stage 2 race: target swapped to escaping symlink right before temp file write.
        let stage2Dir = authDir.appendingPathComponent("race2", isDirectory: true)
        try fm.createDirectory(at: stage2Dir, withIntermediateDirectories: true)
        let stage2TargetPath = stage2Dir.appendingPathComponent("target.txt").path
        let outsideTargetPath = outsideTarget.path
        XCTAssertThrowsError(
            try FileSecurity.atomicWriteWithinAuthorizedRoots(
                targetPath: stage2TargetPath,
                data: Data("pwned-stage2".utf8),
                authorizedRoots: [authDir.path],
                testStageHook: { stage in
                    if stage == .beforeTempWrite {
                        try FileManager.default.createSymbolicLink(atPath: stage2TargetPath, withDestinationPath: outsideTargetPath)
                    }
                }
            )
        ) { err in
            XCTAssertEqual(err as? FileSecurityError, .pathOutsideAuthorizedDirs)
        }
        XCTAssertEqual(try String(contentsOf: outsideTarget, encoding: .utf8), "original-outside-content")

        // Stage 3 race: target swapped to escaping symlink right before POSIX rename(tmp, target).
        let stage3Dir = authDir.appendingPathComponent("race3", isDirectory: true)
        try fm.createDirectory(at: stage3Dir, withIntermediateDirectories: true)
        let stage3TargetPath = stage3Dir.appendingPathComponent("target.txt").path
        XCTAssertThrowsError(
            try FileSecurity.atomicWriteWithinAuthorizedRoots(
                targetPath: stage3TargetPath,
                data: Data("pwned-stage3".utf8),
                authorizedRoots: [authDir.path],
                testStageHook: { stage in
                    if stage == .beforeRename {
                        try FileManager.default.createSymbolicLink(atPath: stage3TargetPath, withDestinationPath: outsideTargetPath)
                    }
                }
            )
        ) { err in
            XCTAssertEqual(err as? FileSecurityError, .pathOutsideAuthorizedDirs)
        }
        // Verify outside victim untouched and temp file cleaned up.
        XCTAssertEqual(try String(contentsOf: outsideTarget, encoding: .utf8), "original-outside-content")
        let stage3Files = try fm.contentsOfDirectory(atPath: stage3Dir.path)
        XCTAssertFalse(stage3Files.contains(where: { $0.hasPrefix(".fairy-tmp-") }))

        // Verify default created file permissions are strictly 0o600 (respecting user umask, never world/group-readable).
        var writtenStat = stat()
        XCTAssertEqual(Darwin.lstat(written.realPath, &writtenStat), 0)
        XCTAssertEqual(writtenStat.st_mode & 0o777, 0o600, "Default atomicWriteWithinAuthorizedRoots permissions must be 0o600")
    }

    func testUnicodeCombiningMarkUTF8BoundarySafety() {
        XCTAssertTrue(
            FileSecurity.hasRelativeParentEscape("../\u{0301}secret"),
            "Combining acute accent after '/' must not mask '../' parent escape"
        )
        XCTAssertTrue(
            FileSecurity.checkSensitivePath("/etc/\u{0301}file").blocked,
            "Combining acute accent after '/etc/' must not bypass system directory blocklist"
        )
        XCTAssertTrue(
            FileSecurity.checkSensitivePath("/Users/alice/.ssh/\u{0301}config").blocked,
            "Combining acute accent after '.ssh/' must not bypass sensitive directory blocklist"
        )
        XCTAssertEqual(
            FileSecurity.posixDirname("/Users/alice/work/\u{0301}file"),
            "/Users/alice/work",
            "posixDirname must split on UTF-8 '/' even when followed by a combining mark"
        )
        let cleanedAbs = FileSecurity.posixPathClean("/\u{0301}etc/passwd")
        XCTAssertEqual(cleanedAbs, "/\u{0301}etc/passwd")
        XCTAssertEqual(cleanedAbs.utf8.first, UInt8(ascii: "/"), "Leading '/' must be preserved as absolute path")
    }

    func testUnresolvedMacOSSymlinkRootsAndRelativeDotRoot() throws {
        let fm = FileManager.default

        // 1. Raw un-realpathed /tmp/... (where /tmp -> private/tmp on macOS)
        let rawTmpAuth = "/tmp/fairy-rawtmp-\(UUID().uuidString)"
        try fm.createDirectory(atPath: rawTmpAuth, withIntermediateDirectories: true)
        defer { try? fm.removeItem(atPath: rawTmpAuth) }

        let rawTmpTarget = rawTmpAuth + "/sub/notes.txt"
        XCTAssertNoThrow(
            try FileSecurity.rejectEscapingSymlinkAncestors(
                path: rawTmpTarget,
                authorizedRoots: [rawTmpAuth]
            ),
            "Un-realpathed /tmp authorized root must stop before OS /tmp symlink"
        )
        let writtenTmp = try FileSecurity.atomicWriteWithinAuthorizedRoots(
            targetPath: rawTmpTarget,
            data: Data("tmp-ok".utf8),
            authorizedRoots: [rawTmpAuth]
        )
        XCTAssertEqual(try String(contentsOfFile: writtenTmp.realPath, encoding: .utf8), "tmp-ok")

        // 2. Raw un-realpathed /var/folders/... (FileManager.default.temporaryDirectory on macOS)
        let rawVarAuth = fm.temporaryDirectory
            .appendingPathComponent("fairy-rawvar-\(UUID().uuidString)", isDirectory: true)
            .path
        try fm.createDirectory(atPath: rawVarAuth, withIntermediateDirectories: true)
        defer { try? fm.removeItem(atPath: rawVarAuth) }

        let rawVarTarget = rawVarAuth + "/nested/data.txt"
        XCTAssertNoThrow(
            try FileSecurity.rejectEscapingSymlinkAncestors(
                path: rawVarTarget,
                authorizedRoots: [rawVarAuth]
            ),
            "Un-realpathed /var/folders authorized root must stop before OS /var symlink"
        )
        let writtenVar = try FileSecurity.atomicWriteWithinAuthorizedRoots(
            targetPath: rawVarTarget,
            data: Data("var-ok".utf8),
            authorizedRoots: [rawVarAuth]
        )
        XCTAssertEqual(try String(contentsOfFile: writtenVar.realPath, encoding: .utf8), "var-ok")

        // 3. Escaping symlink inside un-realpathed /tmp root MUST still be blocked!
        let escapingLink = rawTmpAuth + "/escape"
        try fm.createSymbolicLink(atPath: escapingLink, withDestinationPath: "/etc")
        XCTAssertThrowsError(
            try FileSecurity.rejectEscapingSymlinkAncestors(
                path: escapingLink + "/passwd",
                authorizedRoots: [rawTmpAuth]
            )
        ) { err in
            XCTAssertTrue(
                err as? FileSecurityError == .pathOutsideAuthorizedDirs
                    || {
                        if case .sensitiveFileBlocked = err as? FileSecurityError { return true }
                        return false
                    }()
            )
        }

        // 4. Relative authorized root "." resolves against current working directory like Go.
        let prevCWD = fm.currentDirectoryPath
        XCTAssertTrue(fm.changeCurrentDirectoryPath(rawVarAuth))
        defer { _ = fm.changeCurrentDirectoryPath(prevCWD) }

        let dotResolved = try FileSecurity.resolveAndValidateFS(
            dirs: [AuthorizedDir(alias: "cwd", path: ".")],
            rawPath: "nested/data.txt"
        )
        XCTAssertEqual(dotResolved.relPath, "nested/data.txt")
        XCTAssertEqual(dotResolved.displayPath, "cwd/nested/data.txt")
    }
}
