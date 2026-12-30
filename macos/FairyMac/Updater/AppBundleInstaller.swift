import AppKit
import Darwin
import Foundation

/// Reason why the current app bundle cannot be replaced in place and must fall back to a signed DMG.
public enum ReadOnlyInstallReason: String, Sendable, Equatable {
    case appTranslocation = "app_translocation"
    case readOnlyVolume = "read_only_volume"
    case mountedUnderVolumesReadOnly = "mounted_under_volumes_read_only"
    case parentDirectoryNotWritable = "parent_directory_not_writable"
}

/// Result of probing whether an `.app` bundle supports atomic in-place replacement.
public enum InstallationEnvironmentStatus: Sendable, Equatable {
    case writable
    case readOnly(ReadOnlyInstallReason)

    public var isWritable: Bool {
        if case .writable = self { return true }
        return false
    }

    public var readOnlyReason: ReadOnlyInstallReason? {
        if case .readOnly(let reason) = self { return reason }
        return nil
    }
}

/// Probes whether the running `.app` bundle is located in an in-place writable directory,
/// or on a read-only volume / unwritable directory / macOS App Translocation path.
public struct InstallationEnvironmentProbe: Sendable {
    public typealias VolumeReadOnlyChecker = @Sendable (URL) -> Bool
    public typealias ParentWritableChecker = @Sendable (URL) -> Bool

    private let volumeReadOnlyChecker: VolumeReadOnlyChecker
    private let parentWritableChecker: ParentWritableChecker

    public init(
        volumeReadOnlyChecker: @escaping VolumeReadOnlyChecker = InstallationEnvironmentProbe.defaultVolumeIsReadOnly,
        parentWritableChecker: @escaping ParentWritableChecker = InstallationEnvironmentProbe.defaultParentIsWritable
    ) {
        self.volumeReadOnlyChecker = volumeReadOnlyChecker
        self.parentWritableChecker = parentWritableChecker
    }

    public func probe(bundleURL: URL) -> InstallationEnvironmentStatus {
        let standardizedPath = bundleURL.standardizedFileURL.path

        // 1. Detect macOS App Translocation randomized read-only mount path.
        if Self.isAppTranslocationPath(standardizedPath) {
            return .readOnly(.appTranslocation)
        }

        // 2. Detect read-only volume (e.g., mounted .dmg under /Volumes/).
        if volumeReadOnlyChecker(bundleURL) {
            if standardizedPath.hasPrefix("/Volumes/") {
                return .readOnly(.mountedUnderVolumesReadOnly)
            }
            return .readOnly(.readOnlyVolume)
        }

        // 3. Detect missing write permission on the parent directory of the .app bundle.
        let parentDirectory = bundleURL.deletingLastPathComponent()
        if !parentWritableChecker(parentDirectory) {
            return .readOnly(.parentDirectoryNotWritable)
        }

        return .writable
    }

    public static func isAppTranslocationPath(_ path: String) -> Bool {
        if path.range(of: "/AppTranslocation/", options: .caseInsensitive) != nil {
            return true
        }
        let components = URL(fileURLWithPath: path).pathComponents
        return components.contains { $0.caseInsensitiveCompare("AppTranslocation") == .orderedSame }
    }

    public static func defaultVolumeIsReadOnly(_ url: URL) -> Bool {
        if let values = try? url.resourceValues(forKeys: [.volumeIsReadOnlyKey]),
           values.volumeIsReadOnly == true {
            return true
        }
        let parent = url.deletingLastPathComponent()
        if let values = try? parent.resourceValues(forKeys: [.volumeIsReadOnlyKey]),
           values.volumeIsReadOnly == true {
            return true
        }
        return false
    }

    public static func defaultParentIsWritable(_ parentDirectory: URL) -> Bool {
        let path = parentDirectory.path
        guard FileManager.default.isWritableFile(atPath: path) else {
            return false
        }
        return Darwin.access(path, W_OK) == 0
    }
}

/// Abstracts `/usr/bin/codesign` execution so unit tests can cover all signing rejection paths.
public protocol CodesignRunning: Sendable {
    func verifyStrict(bundleURL: URL) throws
    func teamIdentifier(for bundleURL: URL) throws -> String?
}

/// Default production `CodesignRunning` backed by `/usr/bin/codesign`.
public struct SystemCodesignRunner: CodesignRunning {
    public init() {}

    public func verifyStrict(bundleURL: URL) throws {
        let result = try ProcessRunner.run(
            executablePath: "/usr/bin/codesign",
            arguments: ["--verify", "--deep", "--strict", bundleURL.path]
        )
        guard result.exitCode == 0 else {
            throw AppBundleInstallerError.codesignVerificationFailed(detail: result.combinedOutput)
        }
    }

    public func teamIdentifier(for bundleURL: URL) throws -> String? {
        let result = try ProcessRunner.run(
            executablePath: "/usr/bin/codesign",
            arguments: ["-dvv", bundleURL.path]
        )
        guard result.exitCode == 0 else {
            throw AppBundleInstallerError.codesignInspectionFailed(detail: result.combinedOutput)
        }
        return Self.parseTeamIdentifier(from: result.combinedOutput)
    }

    public static func parseTeamIdentifier(from output: String) -> String? {
        for line in output.split(whereSeparator: \.isNewline) {
            let trimmed = line.trimmingCharacters(in: .whitespaces)
            guard trimmed.hasPrefix("TeamIdentifier=") else { continue }
            let value = String(trimmed.dropFirst("TeamIdentifier=".count))
                .trimmingCharacters(in: .whitespacesAndNewlines)
            if value.isEmpty || value.caseInsensitiveCompare("not set") == .orderedSame {
                return nil
            }
            return value
        }
        return nil
    }
}

/// Structured errors for archive extraction, bundle verification, and detached atomic replacement.
public enum AppBundleInstallerError: Error, LocalizedError, Sendable, Equatable {
    case readOnlyEnvironment(ReadOnlyInstallReason)
    case stagingDirectoryFailed(detail: String)
    case archiveEmpty
    case archiveListingFailed(detail: String)
    case unsafeArchivePath(entry: String)
    case unsafeArchiveEntryType(entry: String)
    case unsafeArchiveSymlink(entry: String, target: String)
    case unexpectedArchiveTopLevel(found: [String])
    case archiveExtractionFailed(detail: String)
    case extractedBundleMissing
    case invalidInfoPlist
    case bundleIdentifierMismatch(expected: String, actual: String?)
    case bundleVersionMismatch(expected: String, actual: String?)
    case codesignVerificationFailed(detail: String)
    case codesignInspectionFailed(detail: String)
    case teamIdentifierDowngradeOrMismatch(expected: String, actual: String?)
    case helperSpawnFailed(errnoCode: Int32)
    case failedToOpenManualInstaller(path: String)

    public var errorDescription: String? {
        switch self {
        case .readOnlyEnvironment(let reason):
            return "Current app installation is read-only (\(reason.rawValue))."
        case .stagingDirectoryFailed(let detail):
            return "Failed to prepare staging directory: \(detail)"
        case .archiveEmpty:
            return "Update archive contains no entries."
        case .archiveListingFailed(let detail):
            return "Failed to inspect tar archive: \(detail)"
        case .unsafeArchivePath(let entry):
            return "Rejected unsafe archive entry path: \(entry)"
        case .unsafeArchiveEntryType(let entry):
            return "Rejected unsupported archive entry type: \(entry)"
        case .unsafeArchiveSymlink(let entry, let target):
            return "Rejected escaping symlink in archive: \(entry) -> \(target)"
        case .unexpectedArchiveTopLevel(let found):
            return "Archive must contain strictly one top-level Fairy.app directory, found: \(found.joined(separator: ", "))"
        case .archiveExtractionFailed(let detail):
            return "Failed to extract update archive: \(detail)"
        case .extractedBundleMissing:
            return "Extracted Fairy.app bundle not found."
        case .invalidInfoPlist:
            return "Candidate app bundle has missing or unreadable Contents/Info.plist."
        case .bundleIdentifierMismatch(let expected, let actual):
            return "Bundle identifier mismatch: expected \(expected), got \(actual ?? "<nil>")."
        case .bundleVersionMismatch(let expected, let actual):
            return "Bundle version mismatch: expected \(expected), got \(actual ?? "<nil>")."
        case .codesignVerificationFailed(let detail):
            return "Codesign strict verification failed: \(detail)"
        case .codesignInspectionFailed(let detail):
            return "Codesign inspection failed: \(detail)"
        case .teamIdentifierDowngradeOrMismatch(let expected, let actual):
            return "TeamIdentifier mismatch or downgrade rejected: expected \(expected), got \(actual ?? "not set")."
        case .helperSpawnFailed(let errnoCode):
            return "Failed to spawn detached replacement helper (errno \(errnoCode))."
        case .failedToOpenManualInstaller(let path):
            return "Failed to open verified DMG installer at \(path)."
        }
    }
}

/// Verified candidate `.app` bundle ready for detached atomic swap.
public struct VerifiedCandidateBundle: Sendable, Equatable {
    public let bundleURL: URL
    public let stagingDirectoryURL: URL
    public let bundleIdentifier: String
    public let shortVersion: String
    public let teamIdentifier: String?

    public init(
        bundleURL: URL,
        stagingDirectoryURL: URL,
        bundleIdentifier: String,
        shortVersion: String,
        teamIdentifier: String?
    ) {
        self.bundleURL = bundleURL
        self.stagingDirectoryURL = stagingDirectoryURL
        self.bundleIdentifier = bundleIdentifier
        self.shortVersion = shortVersion
        self.teamIdentifier = teamIdentifier
    }
}

/// Parameters for generating and executing the detached `setsid` atomic replacement script.
public struct AtomicReplacementPlan: Sendable, Equatable {
    public let oldPID: Int32
    public let oldAppURL: URL
    public let newAppURL: URL
    public let backupAppURL: URL
    public let workDirectoryURL: URL
    public let waitTimeoutSeconds: Int
    public let skipRelaunch: Bool
    public let statusFileURL: URL?

    public init(
        oldPID: Int32,
        oldAppURL: URL,
        newAppURL: URL,
        backupAppURL: URL,
        workDirectoryURL: URL,
        waitTimeoutSeconds: Int = 15,
        skipRelaunch: Bool = false,
        statusFileURL: URL? = nil
    ) {
        self.oldPID = oldPID
        self.oldAppURL = oldAppURL
        self.newAppURL = newAppURL
        self.backupAppURL = backupAppURL
        self.workDirectoryURL = workDirectoryURL
        self.waitTimeoutSeconds = max(1, waitTimeoutSeconds)
        self.skipRelaunch = skipRelaunch
        self.statusFileURL = statusFileURL
    }
}

/// Handles same-volume safe tar extraction, triple bundle verification,
/// read-only/App Translocation DMG fallback, and detached `setsid` atomic replacement with rollback.
public struct AppBundleInstaller: Sendable {
    public static let stagingDirectoryPrefix = ".Fairy.update-"
    public static let expectedAppName = "Fairy.app"
    public static let expectedBundleIdentifier = "com.eloxt.fairy"
    public static let staleDirectoryMaxAge: TimeInterval = 24 * 60 * 60

    public typealias ManualInstallerOpener = @Sendable (URL) -> Bool

    public let environmentProbe: InstallationEnvironmentProbe
    public let codesignRunner: any CodesignRunning
    public let manualInstallerOpener: ManualInstallerOpener

    public init(
        environmentProbe: InstallationEnvironmentProbe = InstallationEnvironmentProbe(),
        codesignRunner: any CodesignRunning = SystemCodesignRunner(),
        manualInstallerOpener: @escaping ManualInstallerOpener = AppBundleInstaller.defaultOpenManualInstaller
    ) {
        self.environmentProbe = environmentProbe
        self.codesignRunner = codesignRunner
        self.manualInstallerOpener = manualInstallerOpener
    }

    // MARK: - Environment & Staging Management

    public func probeEnvironment(for appBundleURL: URL) -> InstallationEnvironmentStatus {
        environmentProbe.probe(bundleURL: appBundleURL)
    }

    /// Creates a same-volume staging directory `<parent>/.Fairy.update-<uuid>` and cleans up stale (>24h) ones.
    public func createSameVolumeStagingDirectory(
        nextTo currentAppURL: URL,
        now: Date = Date()
    ) throws -> URL {
        let parentDir = currentAppURL.deletingLastPathComponent()
        _ = Self.cleanupStaleStagingDirectories(in: parentDir, olderThan: Self.staleDirectoryMaxAge, now: now)

        let stagingURL = parentDir.appendingPathComponent(
            "\(Self.stagingDirectoryPrefix)\(UUID().uuidString.lowercased())",
            isDirectory: true
        )
        do {
            try FileManager.default.createDirectory(
                at: stagingURL,
                withIntermediateDirectories: true,
                attributes: [.posixPermissions: 0o700]
            )
            return stagingURL
        } catch {
            throw AppBundleInstallerError.stagingDirectoryFailed(detail: error.localizedDescription)
        }
    }

    /// Removes `.Fairy.update-*` directories in `parentDirectory` older than `olderThan` (default 24h).
    @discardableResult
    public static func cleanupStaleStagingDirectories(
        in parentDirectory: URL,
        olderThan maxAge: TimeInterval = staleDirectoryMaxAge,
        now: Date = Date()
    ) -> Int {
        let fm = FileManager.default
        guard let entries = try? fm.contentsOfDirectory(
            at: parentDirectory,
            includingPropertiesForKeys: [.isDirectoryKey, .contentModificationDateKey, .creationDateKey],
            options: []
        ) else {
            return 0
        }

        var removedCount = 0
        for entry in entries {
            guard entry.lastPathComponent.hasPrefix(stagingDirectoryPrefix) else { continue }
            guard let values = try? entry.resourceValues(
                forKeys: [.isDirectoryKey, .contentModificationDateKey, .creationDateKey]
            ) else {
                continue
            }
            guard values.isDirectory == true else { continue }
            let referenceDate = values.contentModificationDate ?? values.creationDate ?? Date.distantPast
            if now.timeIntervalSince(referenceDate) > maxAge {
                if (try? fm.removeItem(at: entry)) != nil {
                    removedCount += 1
                }
            }
        }
        return removedCount
    }

    // MARK: - Safe Tar Audit & Extraction

    /// Inspects tar archive entries prior to extraction, rejecting Zip-Slip (`..`), absolute paths,
    /// escaping symlinks, unsafe device/hardlink entries, and anything other than a unique top-level `Fairy.app`.
    public func auditTarArchive(at archiveURL: URL) throws {
        let namesResult = try ProcessRunner.run(
            executablePath: "/usr/bin/tar",
            arguments: ["-tzf", archiveURL.path]
        )
        guard namesResult.exitCode == 0 else {
            throw AppBundleInstallerError.archiveListingFailed(detail: namesResult.combinedOutput)
        }

        let verboseResult = try ProcessRunner.run(
            executablePath: "/usr/bin/tar",
            arguments: ["-tvzf", archiveURL.path]
        )
        guard verboseResult.exitCode == 0 else {
            throw AppBundleInstallerError.archiveListingFailed(detail: verboseResult.combinedOutput)
        }

        let rawNames = namesResult.stdout
            .split(whereSeparator: \.isNewline)
            .map(String.init)
            .filter { !$0.isEmpty }
        let verboseLines = verboseResult.stdout
            .split(whereSeparator: \.isNewline)
            .map(String.init)
            .filter { !$0.isEmpty }

        guard !rawNames.isEmpty else {
            throw AppBundleInstallerError.archiveEmpty
        }

        var topLevels = Set<String>()

        for (index, rawEntry) in rawNames.enumerated() {
            let normalized = try Self.validateArchiveEntryPath(rawEntry)
            if let first = normalized.first {
                topLevels.insert(first)
            }

            if index < verboseLines.count {
                let verboseLine = verboseLines[index]
                try Self.validateVerboseTarLine(
                    verboseLine,
                    rawEntry: rawEntry,
                    normalizedComponents: normalized
                )
            }
        }

        let sortedTopLevels = topLevels.sorted()
        guard sortedTopLevels == [Self.expectedAppName] else {
            throw AppBundleInstallerError.unexpectedArchiveTopLevel(found: sortedTopLevels)
        }
    }

    /// Audits and safely extracts `archiveURL` into `stagingDirectoryURL/extracted`, then re-validates symlinks on disk.
    public func extractArchiveSafely(
        at archiveURL: URL,
        into stagingDirectoryURL: URL
    ) throws -> URL {
        try auditTarArchive(at: archiveURL)

        let extractRoot = stagingDirectoryURL.appendingPathComponent("extracted", isDirectory: true)
        let fm = FileManager.default
        if fm.fileExists(atPath: extractRoot.path) {
            try fm.removeItem(at: extractRoot)
        }
        try fm.createDirectory(at: extractRoot, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])

        let extractResult = try ProcessRunner.run(
            executablePath: "/usr/bin/tar",
            arguments: ["-xzf", archiveURL.path, "-C", extractRoot.path, "--no-same-owner"]
        )
        guard extractResult.exitCode == 0 else {
            throw AppBundleInstallerError.archiveExtractionFailed(detail: extractResult.combinedOutput)
        }

        let topItems = try fm.contentsOfDirectory(atPath: extractRoot.path).sorted()
        guard topItems == [Self.expectedAppName] else {
            throw AppBundleInstallerError.unexpectedArchiveTopLevel(found: topItems)
        }

        let extractedAppURL = extractRoot.appendingPathComponent(Self.expectedAppName, isDirectory: true)
        var st = stat()
        guard Darwin.lstat(extractedAppURL.path, &st) == 0,
              (st.st_mode & S_IFMT) == S_IFDIR else {
            throw AppBundleInstallerError.extractedBundleMissing
        }

        try Self.verifyNoEscapingSymlinksOnDisk(rootURL: extractedAppURL)
        return extractedAppURL
    }

    // MARK: - Triple Bundle Strong Verification

    /// Performs triple verification on an extracted candidate `.app` bundle:
    /// 1. `CFBundleIdentifier == "com.eloxt.fairy"`
    /// 2. `CFBundleShortVersionString == expectedVersion`
    /// 3. `codesign --verify --deep --strict` succeeds AND `TeamIdentifier` matches current running bundle
    ///    whenever the current running bundle carries a formal (non-ad-hoc) `TeamIdentifier`.
    public func verifyCandidateBundle(
        at candidateAppURL: URL,
        againstCurrentApp currentAppURL: URL,
        expectedVersion: String,
        expectedBundleIdentifier: String = AppBundleInstaller.expectedBundleIdentifier
    ) throws -> VerifiedCandidateBundle {
        let infoPlistURL = candidateAppURL
            .appendingPathComponent("Contents", isDirectory: true)
            .appendingPathComponent("Info.plist", isDirectory: false)

        guard let plistData = try? Data(contentsOf: infoPlistURL),
              let plistObject = try? PropertyListSerialization.propertyList(from: plistData, format: nil),
              let infoDict = plistObject as? [String: Any] else {
            throw AppBundleInstallerError.invalidInfoPlist
        }

        // Check 1: CFBundleIdentifier
        let actualBundleID = (infoDict["CFBundleIdentifier"] as? String)?
            .trimmingCharacters(in: .whitespacesAndNewlines)
        guard actualBundleID == expectedBundleIdentifier else {
            throw AppBundleInstallerError.bundleIdentifierMismatch(
                expected: expectedBundleIdentifier,
                actual: actualBundleID
            )
        }

        // Check 2: CFBundleShortVersionString
        let cleanExpectedVersion = Self.normalizeVersionString(expectedVersion)
        let actualShortVersion = (infoDict["CFBundleShortVersionString"] as? String)?
            .trimmingCharacters(in: .whitespacesAndNewlines)
        let normalizedActualVersion = actualShortVersion.map(Self.normalizeVersionString)
        guard !cleanExpectedVersion.isEmpty, normalizedActualVersion == cleanExpectedVersion else {
            throw AppBundleInstallerError.bundleVersionMismatch(
                expected: cleanExpectedVersion,
                actual: actualShortVersion
            )
        }

        // Check 3: codesign --verify --deep --strict + TeamIdentifier continuity
        try codesignRunner.verifyStrict(bundleURL: candidateAppURL)

        let currentTeamID = try codesignRunner.teamIdentifier(for: currentAppURL)
        let candidateTeamID = try codesignRunner.teamIdentifier(for: candidateAppURL)

        if let requiredTeamID = currentTeamID, !requiredTeamID.isEmpty {
            guard candidateTeamID == requiredTeamID else {
                throw AppBundleInstallerError.teamIdentifierDowngradeOrMismatch(
                    expected: requiredTeamID,
                    actual: candidateTeamID
                )
            }
        }

        return VerifiedCandidateBundle(
            bundleURL: candidateAppURL,
            stagingDirectoryURL: candidateAppURL.deletingLastPathComponent().deletingLastPathComponent(),
            bundleIdentifier: expectedBundleIdentifier,
            shortVersion: actualShortVersion ?? cleanExpectedVersion,
            teamIdentifier: candidateTeamID
        )
    }

    /// Full staging pipeline: probes writable environment, extracts archive safely on the same volume,
    /// and executes triple bundle strong verification.
    public func prepareAndVerifyCandidate(
        archiveURL: URL,
        currentAppURL: URL,
        expectedVersion: String,
        stagingDirectoryURL: URL? = nil
    ) throws -> VerifiedCandidateBundle {
        let status = probeEnvironment(for: currentAppURL)
        if case .readOnly(let reason) = status {
            throw AppBundleInstallerError.readOnlyEnvironment(reason)
        }

        let stagingDir: URL
        if let provided = stagingDirectoryURL {
            stagingDir = provided
        } else {
            stagingDir = try createSameVolumeStagingDirectory(nextTo: currentAppURL)
        }

        let extractedApp = try extractArchiveSafely(at: archiveURL, into: stagingDir)
        let verified = try verifyCandidateBundle(
            at: extractedApp,
            againstCurrentApp: currentAppURL,
            expectedVersion: expectedVersion
        )
        return VerifiedCandidateBundle(
            bundleURL: verified.bundleURL,
            stagingDirectoryURL: stagingDir,
            bundleIdentifier: verified.bundleIdentifier,
            shortVersion: verified.shortVersion,
            teamIdentifier: verified.teamIdentifier
        )
    }

    // MARK: - Detached setsid Atomic Replacement & Rollback

    /// Escapes an arbitrary string safely as a single-quoted POSIX shell literal.
    public static func shellSingleQuote(_ value: String) -> String {
        "'" + value.replacingOccurrences(of: "'", with: "'\\''") + "'"
    }

    /// Builds the POSIX `/bin/sh` atomic swap + rollback script.
    /// All dynamic paths are passed via environment variables (with single-quoted defaults) and
    /// referenced strictly inside double quotes, preventing shell injection even for paths with
    /// spaces, quotes, `$`, or backticks.
    public func generateReplacementScript(for plan: AtomicReplacementPlan) -> String {
        let qOldPID = Self.shellSingleQuote(String(plan.oldPID))
        let qOldApp = Self.shellSingleQuote(plan.oldAppURL.path)
        let qNewApp = Self.shellSingleQuote(plan.newAppURL.path)
        let qBackupApp = Self.shellSingleQuote(plan.backupAppURL.path)
        let qWorkDir = Self.shellSingleQuote(plan.workDirectoryURL.path)
        let qWaitLimit = Self.shellSingleQuote(String(plan.waitTimeoutSeconds))
        let qSkipRelaunch = Self.shellSingleQuote(plan.skipRelaunch ? "1" : "0")
        let qStatusFile = Self.shellSingleQuote(plan.statusFileURL?.path ?? "")

        return """
        #!/bin/sh
        set -u

        OLD_PID=${FAIRY_OLD_PID:-\(qOldPID)}
        OLD_APP=${FAIRY_OLD_APP:-\(qOldApp)}
        NEW_APP=${FAIRY_NEW_APP:-\(qNewApp)}
        BACKUP_APP=${FAIRY_BACKUP_APP:-\(qBackupApp)}
        WORK_DIR=${FAIRY_WORK_DIR:-\(qWorkDir)}
        WAIT_LIMIT=${FAIRY_WAIT_SECONDS:-\(qWaitLimit)}
        SKIP_RELAUNCH=${FAIRY_SKIP_RELAUNCH:-\(qSkipRelaunch)}
        STATUS_FILE=${FAIRY_STATUS_FILE:-\(qStatusFile)}

        write_status() {
            if [ -n "$STATUS_FILE" ]; then
                printf '%s\\n' "$1" > "$STATUS_FILE"
            fi
        }

        if [ -n "$OLD_PID" ] && [ "$OLD_PID" -gt 0 ] 2>/dev/null; then
            elapsed=0
            max_ticks=$((WAIT_LIMIT * 10))
            while kill -0 "$OLD_PID" 2>/dev/null; do
                if [ "$elapsed" -ge "$max_ticks" ]; then
                    break
                fi
                sleep 0.1
                elapsed=$((elapsed + 1))
            done
        fi

        rollback() {
            if [ -e "$BACKUP_APP" ] && [ ! -e "$OLD_APP" ]; then
                mv "$BACKUP_APP" "$OLD_APP" >/dev/null 2>&1 || true
            fi
            if [ "$SKIP_RELAUNCH" != "1" ] && [ -e "$OLD_APP" ]; then
                open -n "$OLD_APP" >/dev/null 2>&1 || true
            fi
            write_status "rolled_back"
            exit 1
        }

        if [ -e "$BACKUP_APP" ]; then
            rm -rf "$BACKUP_APP" || rollback
        fi

        if ! mv "$OLD_APP" "$BACKUP_APP"; then
            rollback
        fi

        if ! mv "$NEW_APP" "$OLD_APP"; then
            rollback
        fi

        if [ "$SKIP_RELAUNCH" != "1" ]; then
            if ! open -n "$OLD_APP" >/dev/null 2>&1; then
                rm -rf "$OLD_APP" >/dev/null 2>&1 || true
                rollback
            fi
        fi

        rm -rf "$BACKUP_APP" "$WORK_DIR" >/dev/null 2>&1 || true
        write_status "succeeded"
        exit 0
        """
    }

    /// Writes the replacement script into `plan.workDirectoryURL` and launches it in a detached
    /// POSIX session (`posix_spawn` + `POSIX_SPAWN_SETSID`), passing all paths via environment variables.
    @discardableResult
    public func launchDetachedReplacement(_ plan: AtomicReplacementPlan) throws -> pid_t {
        let scriptURL = plan.workDirectoryURL.appendingPathComponent("fairy-replace.sh", isDirectory: false)
        let scriptContent = generateReplacementScript(for: plan)
        try scriptContent.write(to: scriptURL, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: scriptURL.path)

        let envDict: [String: String] = [
            "PATH": "/usr/bin:/bin:/usr/sbin:/sbin",
            "FAIRY_OLD_PID": String(plan.oldPID),
            "FAIRY_OLD_APP": plan.oldAppURL.path,
            "FAIRY_NEW_APP": plan.newAppURL.path,
            "FAIRY_BACKUP_APP": plan.backupAppURL.path,
            "FAIRY_WORK_DIR": plan.workDirectoryURL.path,
            "FAIRY_WAIT_SECONDS": String(plan.waitTimeoutSeconds),
            "FAIRY_SKIP_RELAUNCH": plan.skipRelaunch ? "1" : "0",
            "FAIRY_STATUS_FILE": plan.statusFileURL?.path ?? ""
        ]

        return try Self.spawnDetachedShell(scriptPath: scriptURL.path, environment: envDict)
    }

    /// Convenience helper creating a standard `AtomicReplacementPlan` for a verified candidate bundle.
    public func makeReplacementPlan(
        verifiedCandidate: VerifiedCandidateBundle,
        currentAppURL: URL,
        oldPID: Int32 = ProcessInfo.processInfo.processIdentifier,
        waitTimeoutSeconds: Int = 15,
        skipRelaunch: Bool = false,
        statusFileURL: URL? = nil
    ) -> AtomicReplacementPlan {
        let backupURL = currentAppURL
            .deletingLastPathComponent()
            .appendingPathComponent(".Fairy.backup-\(UUID().uuidString.lowercased()).app", isDirectory: true)
        return AtomicReplacementPlan(
            oldPID: oldPID,
            oldAppURL: currentAppURL,
            newAppURL: verifiedCandidate.bundleURL,
            backupAppURL: backupURL,
            workDirectoryURL: verifiedCandidate.stagingDirectoryURL,
            waitTimeoutSeconds: waitTimeoutSeconds,
            skipRelaunch: skipRelaunch,
            statusFileURL: statusFileURL
        )
    }

    /// Opens a verified `.dmg` installer (read-only / App Translocation fallback path).
    public func openManualInstaller(at dmgURL: URL) throws {
        guard manualInstallerOpener(dmgURL) else {
            throw AppBundleInstallerError.failedToOpenManualInstaller(path: dmgURL.path)
        }
    }

    public static func defaultOpenManualInstaller(_ url: URL) -> Bool {
        if Thread.isMainThread {
            return MainActor.assumeIsolated {
                NSWorkspace.shared.open(url)
            }
        }
        return DispatchQueue.main.sync {
            MainActor.assumeIsolated {
                NSWorkspace.shared.open(url)
            }
        }
    }

    // MARK: - Internal Security & Spawn Helpers

    private static func normalizeVersionString(_ raw: String) -> String {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.hasPrefix("v") ? String(trimmed.dropFirst()) : trimmed
    }

    private static func validateArchiveEntryPath(_ rawEntry: String) throws -> [String] {
        var entry = rawEntry
        if entry.hasPrefix("/") {
            throw AppBundleInstallerError.unsafeArchivePath(entry: rawEntry)
        }
        while entry.hasPrefix("./") {
            entry = String(entry.dropFirst(2))
        }
        if entry.isEmpty || entry == "." {
            return []
        }
        if entry.hasPrefix("/") {
            throw AppBundleInstallerError.unsafeArchivePath(entry: rawEntry)
        }

        let components = entry
            .split(separator: "/", omittingEmptySubsequences: false)
            .map(String.init)

        var normalized = [String]()
        for (idx, component) in components.enumerated() {
            if component.isEmpty {
                // Allow a single trailing slash for directories.
                if idx == components.count - 1 {
                    continue
                }
                throw AppBundleInstallerError.unsafeArchivePath(entry: rawEntry)
            }
            if component == ".." {
                throw AppBundleInstallerError.unsafeArchivePath(entry: rawEntry)
            }
            if component == "." {
                continue
            }
            normalized.append(component)
        }

        if normalized.isEmpty {
            throw AppBundleInstallerError.unsafeArchivePath(entry: rawEntry)
        }
        return normalized
    }

    private static func validateVerboseTarLine(
        _ line: String,
        rawEntry: String,
        normalizedComponents: [String]
    ) throws {
        guard let typeChar = line.first else {
            return
        }
        switch typeChar {
        case "-", "d":
            return
        case "l":
            // Symlink entry: extract target after `<rawEntry> -> ` (or fallback to last ` -> `).
            let marker = "\(rawEntry) -> "
            let target: String
            if let range = line.range(of: marker) {
                target = String(line[range.upperBound...])
            } else if let range = line.range(of: " -> ", options: .backwards) {
                target = String(line[range.upperBound...])
            } else {
                throw AppBundleInstallerError.unsafeArchiveSymlink(entry: rawEntry, target: "<unparsed>")
            }

            if target.isEmpty || target.hasPrefix("/") {
                throw AppBundleInstallerError.unsafeArchiveSymlink(entry: rawEntry, target: target)
            }

            // Resolve symlink lexically relative to its parent inside the archive root.
            var resolvedStack = Array(normalizedComponents.dropLast())
            for part in target.split(separator: "/").map(String.init) {
                if part == "." || part.isEmpty {
                    continue
                }
                if part == ".." {
                    if resolvedStack.isEmpty {
                        throw AppBundleInstallerError.unsafeArchiveSymlink(entry: rawEntry, target: target)
                    }
                    resolvedStack.removeLast()
                } else {
                    resolvedStack.append(part)
                }
            }
            guard resolvedStack.first == expectedAppName else {
                throw AppBundleInstallerError.unsafeArchiveSymlink(entry: rawEntry, target: target)
            }
        default:
            // Reject hardlinks ('h'), block/char devices ('b', 'c'), FIFOs ('p'), etc.
            throw AppBundleInstallerError.unsafeArchiveEntryType(entry: rawEntry)
        }
    }

    private static func verifyNoEscapingSymlinksOnDisk(rootURL: URL) throws {
        let canonicalRoot = rootURL.standardizedFileURL.resolvingSymlinksInPath().path
        let rootPrefix = canonicalRoot.hasSuffix("/") ? canonicalRoot : canonicalRoot + "/"

        guard let enumerator = FileManager.default.enumerator(
            at: rootURL,
            includingPropertiesForKeys: [.isSymbolicLinkKey],
            options: []
        ) else {
            return
        }

        for case let itemURL as URL in enumerator {
            var st = stat()
            guard Darwin.lstat(itemURL.path, &st) == 0 else { continue }
            guard (st.st_mode & S_IFMT) == S_IFLNK else { continue }

            let destination = try FileManager.default.destinationOfSymbolicLink(atPath: itemURL.path)
            if destination.hasPrefix("/") {
                throw AppBundleInstallerError.unsafeArchiveSymlink(
                    entry: itemURL.path,
                    target: destination
                )
            }

            let resolvedURL = URL(fileURLWithPath: destination, relativeTo: itemURL.deletingLastPathComponent())
                .standardizedFileURL
                .resolvingSymlinksInPath()
            let resolvedPath = resolvedURL.path
            if resolvedPath != canonicalRoot && !resolvedPath.hasPrefix(rootPrefix) {
                throw AppBundleInstallerError.unsafeArchiveSymlink(
                    entry: itemURL.path,
                    target: destination
                )
            }
        }
    }

    private static func spawnDetachedShell(
        scriptPath: String,
        environment: [String: String]
    ) throws -> pid_t {
        var fileActions: posix_spawn_file_actions_t?
        posix_spawn_file_actions_init(&fileActions)
        defer { posix_spawn_file_actions_destroy(&fileActions) }

        posix_spawn_file_actions_addopen(&fileActions, STDIN_FILENO, "/dev/null", O_RDONLY, 0)
        posix_spawn_file_actions_addopen(&fileActions, STDOUT_FILENO, "/dev/null", O_WRONLY, 0)
        posix_spawn_file_actions_addopen(&fileActions, STDERR_FILENO, "/dev/null", O_WRONLY, 0)

        var spawnAttrs: posix_spawnattr_t?
        posix_spawnattr_init(&spawnAttrs)
        defer { posix_spawnattr_destroy(&spawnAttrs) }

        let flags: Int16 = Int16(POSIX_SPAWN_SETSID)
        posix_spawnattr_setflags(&spawnAttrs, flags)

        let argvStrings = ["/bin/sh", scriptPath]
        let envStrings = environment.map { "\($0.key)=\($0.value)" }

        let cArgv: [UnsafeMutablePointer<CChar>?] = argvStrings.map { strdup($0) } + [nil]
        let cEnvp: [UnsafeMutablePointer<CChar>?] = envStrings.map { strdup($0) } + [nil]
        defer {
            for ptr in cArgv { free(ptr) }
            for ptr in cEnvp { free(ptr) }
        }

        var childPID: pid_t = 0
        let rc = posix_spawn(
            &childPID,
            "/bin/sh",
            &fileActions,
            &spawnAttrs,
            cArgv,
            cEnvp
        )
        guard rc == 0 else {
            throw AppBundleInstallerError.helperSpawnFailed(errnoCode: rc)
        }
        return childPID
    }
}

/// Lightweight synchronous subprocess helper used internally for `tar` and `codesign`.
private struct ProcessExecutionResult: Sendable {
    let exitCode: Int32
    let stdout: String
    let stderr: String

    var combinedOutput: String {
        if stdout.isEmpty { return stderr }
        if stderr.isEmpty { return stdout }
        return stdout + "\n" + stderr
    }
}

private enum ProcessRunner {
    static func run(executablePath: String, arguments: [String]) throws -> ProcessExecutionResult {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: executablePath)
        process.arguments = arguments

        let stdoutPipe = Pipe()
        let stderrPipe = Pipe()
        process.standardOutput = stdoutPipe
        process.standardError = stderrPipe

        try process.run()

        // Drain stdout and stderr concurrently to avoid pipe buffer deadlocks.
        let group = DispatchGroup()
        final class DataBox: @unchecked Sendable {
            var data = Data()
        }
        let outBox = DataBox()
        let errBox = DataBox()

        group.enter()
        DispatchQueue.global(qos: .userInitiated).async {
            outBox.data = stdoutPipe.fileHandleForReading.readDataToEndOfFile()
            group.leave()
        }

        group.enter()
        DispatchQueue.global(qos: .userInitiated).async {
            errBox.data = stderrPipe.fileHandleForReading.readDataToEndOfFile()
            group.leave()
        }

        process.waitUntilExit()
        group.wait()

        return ProcessExecutionResult(
            exitCode: process.terminationStatus,
            stdout: String(decoding: outBox.data, as: UTF8.self),
            stderr: String(decoding: errBox.data, as: UTF8.self)
        )
    }
}
