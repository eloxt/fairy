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
    case unsafeArchivePermissions(entry: String, mode: UInt32)
    case unsafeArchiveSymlink(entry: String, target: String)
    case unexpectedArchiveTopLevel(found: [String])
    case archiveExtractionFailed(detail: String)
    case extractedBundleMissing
    case filesystemInspectionFailed(path: String, errnoCode: Int32)
    case invalidBundleComponentType(path: String)
    case invalidInfoPlist
    case bundleIdentifierMismatch(expected: String, actual: String?)
    case bundleVersionMismatch(expected: String, actual: String?)
    case codesignVerificationFailed(detail: String)
    case codesignInspectionFailed(detail: String)
    case teamIdentifierDowngradeOrMismatch(expected: String, actual: String?)
    case invalidReplacementPlan(detail: String)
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
        case .unsafeArchivePermissions(let entry, let mode):
            return "Rejected special permission bits (0o\(String(mode, radix: 8))) on archive entry: \(entry)"
        case .unsafeArchiveSymlink(let entry, let target):
            return "Rejected escaping or cyclic symlink: \(entry) -> \(target)"
        case .unexpectedArchiveTopLevel(let found):
            return "Archive must contain strictly one top-level Fairy.app directory, found: \(found.joined(separator: ", "))"
        case .archiveExtractionFailed(let detail):
            return "Failed to extract update archive: \(detail)"
        case .extractedBundleMissing:
            return "Extracted Fairy.app bundle not found."
        case .filesystemInspectionFailed(let path, let errnoCode):
            return "Filesystem inspection failed at \(path) (errno \(errnoCode))."
        case .invalidBundleComponentType(let path):
            return "Bundle component has unexpected file type (symlink or non-regular): \(path)"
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
        case .invalidReplacementPlan(let detail):
            return "Invalid atomic replacement plan: \(detail)"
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
    public let relaunchExecutablePath: String
    public let statusFileURL: URL?

    public init(
        oldPID: Int32,
        oldAppURL: URL,
        newAppURL: URL,
        backupAppURL: URL,
        workDirectoryURL: URL,
        waitTimeoutSeconds: Int = 15,
        skipRelaunch: Bool = false,
        relaunchExecutablePath: String = "/usr/bin/open",
        statusFileURL: URL? = nil
    ) {
        self.oldPID = oldPID
        self.oldAppURL = oldAppURL
        self.newAppURL = newAppURL
        self.backupAppURL = backupAppURL
        self.workDirectoryURL = workDirectoryURL
        self.waitTimeoutSeconds = waitTimeoutSeconds
        self.skipRelaunch = skipRelaunch
        self.relaunchExecutablePath = relaunchExecutablePath
        self.statusFileURL = statusFileURL
    }
}

/// Handles same-volume safe tar extraction, triple bundle verification,
/// read-only/App Translocation DMG fallback, and detached `setsid` atomic replacement with rollback.
public struct AppBundleInstaller: Sendable {
    public static let stagingDirectoryPrefix = ".Fairy.update-"
    public static let backupDirectoryPrefix = ".Fairy.backup-"
    public static let expectedAppName = "Fairy.app"
    public static let expectedBundleIdentifier = "com.eloxt.fairy"
    public static let staleDirectoryMaxAge: TimeInterval = 24 * 60 * 60
    public static let maxSymlinkExpansionDepth = 32

    private static let specialPermissionMask: UInt32 = 0o7000 // setuid | setgid | sticky
    private static let maxTarMetadataPayloadBytes: UInt64 = 1 * 1024 * 1024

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

    /// Creates a same-volume staging directory `<parent>/.Fairy.update-<uuid>` and cleans up stale (>24h) artifacts.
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

    /// Removes `.Fairy.update-*` and `.Fairy.backup-*.app` directories in `parentDirectory` older than
    /// `olderThan` (default 24h), strictly skipping any symbolic links.
    @discardableResult
    public static func cleanupStaleStagingDirectories(
        in parentDirectory: URL,
        olderThan maxAge: TimeInterval = staleDirectoryMaxAge,
        now: Date = Date()
    ) -> Int {
        let fm = FileManager.default
        guard let entries = try? fm.contentsOfDirectory(
            at: parentDirectory,
            includingPropertiesForKeys: [.isDirectoryKey, .isSymbolicLinkKey, .contentModificationDateKey, .creationDateKey],
            options: []
        ) else {
            return 0
        }

        var removedCount = 0
        for entry in entries {
            let name = entry.lastPathComponent
            let isUpdateStaging = name.hasPrefix(stagingDirectoryPrefix)
            let isBackupBundle = name.hasPrefix(backupDirectoryPrefix) && name.hasSuffix(".app")
            guard isUpdateStaging || isBackupBundle else { continue }

            guard let values = try? entry.resourceValues(
                forKeys: [.isDirectoryKey, .isSymbolicLinkKey, .contentModificationDateKey, .creationDateKey]
            ) else {
                continue
            }
            // Never follow or remove symbolic links during cleanup.
            if values.isSymbolicLink == true {
                continue
            }
            var st = stat()
            guard Darwin.lstat(entry.path, &st) == 0,
                  (st.st_mode & S_IFMT) == S_IFDIR else {
                continue
            }

            let referenceDate = values.contentModificationDate ?? values.creationDate ?? Date.distantPast
            if now.timeIntervalSince(referenceDate) > maxAge {
                if (try? fm.removeItem(at: entry)) != nil {
                    removedCount += 1
                }
            }
        }
        return removedCount
    }

    // MARK: - Pure Swift Binary 512B POSIX/ustar/PAX Tar Audit & Safe Extraction

    /// Streams raw tar bytes from `/usr/bin/gzip -dc` and audits every 512-byte POSIX/ustar/PAX/GNU
    /// header directly in binary, immune to `tar -tvzf` text/uname spoofing.
    /// Rejects absolute paths, `..`, NUL bytes, non-unique top-level entries, hardlinks/devices/FIFOs,
    /// special permission bits (setuid/setgid/sticky), and single or chained escaping symlinks.
    public func auditTarArchive(at archiveURL: URL) throws {
        let gzip = Process()
        gzip.executableURL = URL(fileURLWithPath: "/usr/bin/gzip")
        gzip.arguments = ["-dc", archiveURL.path]

        let stdoutPipe = Pipe()
        let stderrPipe = Pipe()
        gzip.standardOutput = stdoutPipe
        gzip.standardError = stderrPipe

        do {
            try gzip.run()
        } catch {
            throw AppBundleInstallerError.archiveListingFailed(detail: error.localizedDescription)
        }

        final class DataBox: @unchecked Sendable {
            var data = Data()
        }
        let errBox = DataBox()
        let errGroup = DispatchGroup()
        errGroup.enter()
        DispatchQueue.global(qos: .userInitiated).async {
            errBox.data = stderrPipe.fileHandleForReading.readDataToEndOfFile()
            errGroup.leave()
        }

        let auditError: Error?
        do {
            try Self.auditBinaryTarStream(from: stdoutPipe.fileHandleForReading)
            auditError = nil
        } catch {
            auditError = error
            gzip.terminate()
        }

        try? stdoutPipe.fileHandleForReading.close()
        gzip.waitUntilExit()
        errGroup.wait()

        if let auditError {
            throw auditError
        }

        guard gzip.terminationStatus == 0 else {
            let errText = String(decoding: errBox.data, as: UTF8.self)
            throw AppBundleInstallerError.archiveListingFailed(
                detail: errText.isEmpty ? "gzip exited with status \(gzip.terminationStatus)" : errText
            )
        }
    }

    /// Audits and safely extracts `archiveURL` into `stagingDirectoryURL/extracted` with
    /// `--no-same-owner --no-same-permissions`, then runs fail-closed iterative `lstat`/`readlink` verification.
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
            arguments: [
                "-xzf", archiveURL.path,
                "-C", extractRoot.path,
                "--no-same-owner",
                "--no-same-permissions"
            ]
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
        guard Darwin.lstat(extractedAppURL.path, &st) == 0 else {
            throw AppBundleInstallerError.filesystemInspectionFailed(path: extractedAppURL.path, errnoCode: errno)
        }
        guard (st.st_mode & S_IFMT) == S_IFDIR else {
            throw AppBundleInstallerError.extractedBundleMissing
        }

        try Self.verifyNoEscapingSymlinksOnDisk(rootURL: extractedAppURL)
        return extractedAppURL
    }

    // MARK: - Triple Bundle Strong Verification

    /// Performs triple verification on an extracted candidate `.app` bundle:
    /// 1. `lstat` confirms `candidateAppURL` (dir), `Contents` (dir), and `Info.plist` (regular file, not symlink),
    ///    and `CFBundleIdentifier == "com.eloxt.fairy"`
    /// 2. `CFBundleShortVersionString == expectedVersion`
    /// 3. `codesign --verify --deep --strict` succeeds AND `TeamIdentifier` matches current running bundle
    ///    whenever the current running bundle carries a formal (non-ad-hoc) `TeamIdentifier`.
    public func verifyCandidateBundle(
        at candidateAppURL: URL,
        againstCurrentApp currentAppURL: URL,
        expectedVersion: String,
        expectedBundleIdentifier: String = AppBundleInstaller.expectedBundleIdentifier
    ) throws -> VerifiedCandidateBundle {
        let contentsDir = candidateAppURL.appendingPathComponent("Contents", isDirectory: true)
        let infoPlistURL = contentsDir.appendingPathComponent("Info.plist", isDirectory: false)

        try Self.requireLstatFileType(atPath: candidateAppURL.path, expectedType: S_IFDIR)
        try Self.requireLstatFileType(atPath: contentsDir.path, expectedType: S_IFDIR)
        try Self.requireLstatFileType(atPath: infoPlistURL.path, expectedType: S_IFREG)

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

    /// Validates all paths, PID, timeout, and naming invariants of an `AtomicReplacementPlan`.
    public static func validateReplacementPlan(_ plan: AtomicReplacementPlan) throws {
        guard plan.oldPID > 1 else {
            throw AppBundleInstallerError.invalidReplacementPlan(detail: "oldPID must be > 1, got \(plan.oldPID)")
        }
        guard plan.waitTimeoutSeconds >= 1 else {
            throw AppBundleInstallerError.invalidReplacementPlan(detail: "waitTimeoutSeconds must be >= 1")
        }

        func validateAbsolutePath(_ path: String, label: String) throws {
            guard !path.isEmpty,
                  path.hasPrefix("/"),
                  path != "/",
                  !path.contains("\0") else {
                throw AppBundleInstallerError.invalidReplacementPlan(detail: "\(label) must be a non-root absolute path")
            }
            let pieces = path.split(separator: "/")
            if pieces.contains("..") {
                throw AppBundleInstallerError.invalidReplacementPlan(detail: "\(label) must not contain '..'")
            }
        }

        let oldPath = plan.oldAppURL.path
        let newPath = plan.newAppURL.path
        let backupPath = plan.backupAppURL.path
        let workPath = plan.workDirectoryURL.path

        try validateAbsolutePath(oldPath, label: "oldAppURL")
        try validateAbsolutePath(newPath, label: "newAppURL")
        try validateAbsolutePath(backupPath, label: "backupAppURL")
        try validateAbsolutePath(workPath, label: "workDirectoryURL")
        try validateAbsolutePath(plan.relaunchExecutablePath, label: "relaunchExecutablePath")

        guard plan.oldAppURL.lastPathComponent.hasSuffix(".app") else {
            throw AppBundleInstallerError.invalidReplacementPlan(detail: "oldAppURL must end with .app")
        }
        guard plan.newAppURL.lastPathComponent.hasSuffix(".app") else {
            throw AppBundleInstallerError.invalidReplacementPlan(detail: "newAppURL must end with .app")
        }
        let backupName = plan.backupAppURL.lastPathComponent
        guard backupName.hasPrefix(backupDirectoryPrefix) && backupName.hasSuffix(".app") else {
            throw AppBundleInstallerError.invalidReplacementPlan(detail: "backupAppURL must match .Fairy.backup-*.app")
        }
        guard plan.workDirectoryURL.lastPathComponent.hasPrefix(stagingDirectoryPrefix) else {
            throw AppBundleInstallerError.invalidReplacementPlan(detail: "workDirectoryURL must match .Fairy.update-*")
        }
        guard oldPath != backupPath, oldPath != newPath, backupPath != newPath else {
            throw AppBundleInstallerError.invalidReplacementPlan(detail: "old, new, and backup paths must be distinct")
        }
        if let statusURL = plan.statusFileURL {
            try validateAbsolutePath(statusURL.path, label: "statusFileURL")
        }
    }

    /// Builds the POSIX `/bin/sh` atomic swap + rollback script.
    /// Validates arguments in shell, aborts safely if `OLD_PID` remains alive after timeout,
    /// guards every `mv`/`rm` with `--`, preserves failed new bundle before rollback on relaunch error,
    /// and passes all paths strictly via environment variables with single-quoted defaults.
    public func generateReplacementScript(for plan: AtomicReplacementPlan) -> String {
        let qOldPID = Self.shellSingleQuote(String(plan.oldPID))
        let qOldApp = Self.shellSingleQuote(plan.oldAppURL.path)
        let qNewApp = Self.shellSingleQuote(plan.newAppURL.path)
        let qBackupApp = Self.shellSingleQuote(plan.backupAppURL.path)
        let qWorkDir = Self.shellSingleQuote(plan.workDirectoryURL.path)
        let qWaitLimit = Self.shellSingleQuote(String(plan.waitTimeoutSeconds))
        let qSkipRelaunch = Self.shellSingleQuote(plan.skipRelaunch ? "1" : "0")
        let qRelaunchBin = Self.shellSingleQuote(plan.relaunchExecutablePath)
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
        RELAUNCH_BIN=${FAIRY_RELAUNCH_BIN:-\(qRelaunchBin)}
        STATUS_FILE=${FAIRY_STATUS_FILE:-\(qStatusFile)}

        write_status() {
            if [ -n "$STATUS_FILE" ]; then
                printf '%s\\n' "$1" > "$STATUS_FILE"
            fi
        }

        fail_invalid() {
            write_status "invalid_arguments"
            exit 1
        }

        case "$OLD_PID" in ''|*[!0-9]*) fail_invalid ;; esac
        if [ "$OLD_PID" -le 1 ]; then fail_invalid; fi

        case "$WAIT_LIMIT" in ''|*[!0-9]*) fail_invalid ;; esac
        if [ "$WAIT_LIMIT" -lt 1 ]; then fail_invalid; fi

        validate_path() {
            p="$1"
            case "$p" in
                ""|"/") fail_invalid ;;
                /*) ;;
                *) fail_invalid ;;
            esac
            case "/$p/" in
                */../*) fail_invalid ;;
            esac
        }

        validate_path "$OLD_APP"
        validate_path "$NEW_APP"
        validate_path "$BACKUP_APP"
        validate_path "$WORK_DIR"
        validate_path "$RELAUNCH_BIN"

        case "$OLD_APP" in *.app) ;; *) fail_invalid ;; esac
        case "$NEW_APP" in *.app) ;; *) fail_invalid ;; esac
        case "$BACKUP_APP" in */.Fairy.backup-*.app) ;; *) fail_invalid ;; esac
        case "$WORK_DIR" in */.Fairy.update-*) ;; *) fail_invalid ;; esac

        elapsed=0
        max_ticks=$((WAIT_LIMIT * 10))
        while kill -0 "$OLD_PID" 2>/dev/null; do
            if [ "$elapsed" -ge "$max_ticks" ]; then
                break
            fi
            sleep 0.1
            elapsed=$((elapsed + 1))
        done

        if kill -0 "$OLD_PID" 2>/dev/null; then
            write_status "timeout_old_pid_alive"
            exit 1
        fi

        rollback() {
            if [ -d "$BACKUP_APP" ] && [ ! -e "$OLD_APP" ] && [ ! -L "$OLD_APP" ]; then
                mv -- "$BACKUP_APP" "$OLD_APP" >/dev/null 2>&1 || true
            fi
            if [ "$SKIP_RELAUNCH" != "1" ] && [ -e "$OLD_APP" ]; then
                "$RELAUNCH_BIN" -n "$OLD_APP" >/dev/null 2>&1 || true
            fi
            write_status "rolled_back"
            exit 1
        }

        if [ -e "$BACKUP_APP" ] || [ -L "$BACKUP_APP" ]; then
            rm -rf -- "$BACKUP_APP" || rollback
        fi

        if ! mv -- "$OLD_APP" "$BACKUP_APP"; then
            rollback
        fi

        if ! mv -- "$NEW_APP" "$OLD_APP"; then
            rollback
        fi

        if [ "$SKIP_RELAUNCH" != "1" ]; then
            if ! "$RELAUNCH_BIN" -n "$OLD_APP" >/dev/null 2>&1; then
                if [ -d "$BACKUP_APP" ]; then
                    FAILED_NEW="$WORK_DIR/failed-new.app"
                    if [ -e "$FAILED_NEW" ] || [ -L "$FAILED_NEW" ]; then
                        rm -rf -- "$FAILED_NEW" >/dev/null 2>&1 || true
                    fi
                    if ! mv -- "$OLD_APP" "$FAILED_NEW" >/dev/null 2>&1; then
                        rm -rf -- "$OLD_APP" >/dev/null 2>&1 || true
                    fi
                fi
                rollback
            fi
        fi

        rm -rf -- "$BACKUP_APP" "$WORK_DIR" >/dev/null 2>&1 || true
        write_status "succeeded"
        exit 0
        """
    }

    /// Validates `plan`, writes the replacement script into `plan.workDirectoryURL`, and launches it in
    /// a detached POSIX session (`posix_spawn` + `POSIX_SPAWN_SETSID | POSIX_SPAWN_CLOEXEC_DEFAULT`).
    @discardableResult
    public func launchDetachedReplacement(_ plan: AtomicReplacementPlan) throws -> pid_t {
        try Self.validateReplacementPlan(plan)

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
            "FAIRY_RELAUNCH_BIN": plan.relaunchExecutablePath,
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
        relaunchExecutablePath: String = "/usr/bin/open",
        statusFileURL: URL? = nil
    ) -> AtomicReplacementPlan {
        let backupURL = currentAppURL
            .deletingLastPathComponent()
            .appendingPathComponent("\(Self.backupDirectoryPrefix)\(UUID().uuidString.lowercased()).app", isDirectory: true)
        return AtomicReplacementPlan(
            oldPID: oldPID,
            oldAppURL: currentAppURL,
            newAppURL: verifiedCandidate.bundleURL,
            backupAppURL: backupURL,
            workDirectoryURL: verifiedCandidate.stagingDirectoryURL,
            waitTimeoutSeconds: waitTimeoutSeconds,
            skipRelaunch: skipRelaunch,
            relaunchExecutablePath: relaunchExecutablePath,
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

    internal static let defaultMaxDecompressedTarBytes: UInt64 = 2 * 1024 * 1024 * 1024

    // MARK: - Binary 512B POSIX/ustar/PAX Tar Stream Auditor

    internal static func auditBinaryTarStream(
        from handle: FileHandle,
        maxDecompressedBytes: UInt64 = defaultMaxDecompressedTarBytes
    ) throws {
        var reader = TarStreamReader(handle: handle, maxDecompressedBytes: maxDecompressedBytes)
        var topLevels = Set<String>()
        var entryCount = 0

        // Pending metadata overrides from PAX ('x'/'g') and GNU ('L'/'K') headers.
        var globalPAXPath: String?
        var globalPAXLinkPath: String?
        var globalPAXSize: UInt64?

        var nextPAXPath: String?
        var nextPAXLinkPath: String?
        var nextPAXSize: UInt64?
        var nextGNULongName: String?
        var nextGNULongLink: String?

        // Track symlinks declared in the archive to detect chained symlink escapes pre-extraction.
        var declaredSymlinks: [String: String] = [:]
        var consecutiveZeroBlocks = 0

        while let header = try reader.readBlockOrEOF() {
            if header.allSatisfy({ $0 == 0 }) {
                consecutiveZeroBlocks += 1
                if consecutiveZeroBlocks >= 2 {
                    try reader.drainTrailingZeroPaddingToEOF()
                    break
                }
                continue
            }
            consecutiveZeroBlocks = 0

            guard verifyTarHeaderChecksum(header) else {
                throw AppBundleInstallerError.archiveListingFailed(detail: "Invalid tar header checksum")
            }

            let typeflag = header[156]
            let headerMode = try parseTarOctalOrBase256(header, offset: 100, length: 8)
            let headerSize = try parseTarOctalOrBase256(header, offset: 124, length: 12)
            let effectiveSize = nextPAXSize ?? globalPAXSize ?? headerSize

            // Handle PAX / GNU extended metadata headers first.
            switch typeflag {
            case 120, 103: // 'x' (per-file PAX), 'g' (global PAX)
                guard headerSize <= maxTarMetadataPayloadBytes else {
                    throw AppBundleInstallerError.archiveListingFailed(detail: "PAX extended header exceeds size limit")
                }
                let payload = try reader.readExact(Int(headerSize))
                try reader.skipPadding(for: headerSize)
                let records = try parsePAXRecords(payload)
                if typeflag == 120 {
                    if let p = records["path"] { nextPAXPath = p }
                    if let l = records["linkpath"] { nextPAXLinkPath = l }
                    if let s = records["size"] {
                        guard let parsed = UInt64(s) else {
                            throw AppBundleInstallerError.archiveListingFailed(detail: "Invalid PAX size record")
                        }
                        nextPAXSize = parsed
                    }
                } else {
                    if let p = records["path"] { globalPAXPath = p }
                    if let l = records["linkpath"] { globalPAXLinkPath = l }
                    if let s = records["size"] {
                        guard let parsed = UInt64(s) else {
                            throw AppBundleInstallerError.archiveListingFailed(detail: "Invalid global PAX size record")
                        }
                        globalPAXSize = parsed
                    }
                }
                continue

            case 76, 75: // 'L' (GNU long name), 'K' (GNU long linkname)
                guard headerSize <= maxTarMetadataPayloadBytes else {
                    throw AppBundleInstallerError.archiveListingFailed(detail: "GNU long header exceeds size limit")
                }
                let payload = try reader.readExact(Int(headerSize))
                try reader.skipPadding(for: headerSize)
                let text = try decodeGNULongString(payload)
                if typeflag == 76 {
                    nextGNULongName = text
                } else {
                    nextGNULongLink = text
                }
                continue

            default:
                break
            }

            // Build effective entry name and linkname with precedence: PAX 'x' > GNU 'L'/'K' > PAX 'g' > ustar/header.
            let rawHeaderName = readTarCString(header, offset: 0, length: 100)
            let rawHeaderPrefix = readTarUstarPrefix(header)
            let combinedHeaderName = rawHeaderPrefix.isEmpty ? rawHeaderName : "\(rawHeaderPrefix)/\(rawHeaderName)"
            let rawHeaderLink = readTarCString(header, offset: 157, length: 100)

            let entryName = nextPAXPath ?? nextGNULongName ?? globalPAXPath ?? combinedHeaderName
            let linkTarget = nextPAXLinkPath ?? nextGNULongLink ?? globalPAXLinkPath ?? rawHeaderLink

            // Reset per-entry overrides immediately.
            nextPAXPath = nil
            nextPAXLinkPath = nil
            nextPAXSize = nil
            nextGNULongName = nil
            nextGNULongLink = nil

            // Reject embedded NUL bytes in entry path.
            if entryName.utf8.contains(0) {
                throw AppBundleInstallerError.unsafeArchivePath(entry: entryName)
            }

            // Only allow regular files ('0' or '\0'), directories ('5'), and symlinks ('2').
            let isRegularFile = (typeflag == 0 || typeflag == 48)
            let isDirectory = (typeflag == 53)
            let isSymlink = (typeflag == 50)
            guard isRegularFile || isDirectory || isSymlink else {
                throw AppBundleInstallerError.unsafeArchiveEntryType(entry: entryName)
            }

            // Reject special permission bits: setuid (0o4000), setgid (0o2000), sticky (0o1000).
            let mode32 = UInt32(truncatingIfNeeded: headerMode)
            if (mode32 & specialPermissionMask) != 0 {
                throw AppBundleInstallerError.unsafeArchivePermissions(entry: entryName, mode: mode32)
            }

            let normalizedComponents = try validateArchiveEntryPath(entryName)
            guard let top = normalizedComponents.first else {
                // Skip bare "." root directory entry if present.
                try reader.skipPayloadAndPadding(byteCount: effectiveSize)
                continue
            }
            topLevels.insert(top)
            entryCount += 1

            // Validate ancestor and symlink containment for Fairy.app entries;
            // any non-Fairy.app top-level is rejected after scanning all top-level names.
            if top == expectedAppName {
                let parentComponents = Array(normalizedComponents.dropLast())
                if !parentComponents.isEmpty {
                    try resolveVirtualPathInsideBundle(
                        startingAt: [],
                        traversing: parentComponents,
                        symlinks: declaredSymlinks,
                        entryLabel: entryName
                    )
                }

                if isSymlink {
                    if linkTarget.isEmpty || linkTarget.hasPrefix("/") || linkTarget.utf8.contains(0) {
                        throw AppBundleInstallerError.unsafeArchiveSymlink(entry: entryName, target: linkTarget)
                    }
                    let normalizedKey = normalizedComponents.joined(separator: "/")
                    declaredSymlinks[normalizedKey] = linkTarget

                    // Re-validate ALL declared symlinks so order-independent chained and ancestor
                    // symlink escapes are caught immediately during streaming pre-audit.
                    for symKey in declaredSymlinks.keys.sorted() {
                        guard let symTarget = declaredSymlinks[symKey] else { continue }
                        let rawSymParent = Array(symKey.split(separator: "/").map(String.init).dropLast())
                        let resolvedSymParent = try resolveVirtualPathInsideBundle(
                            startingAt: [],
                            traversing: rawSymParent,
                            symlinks: declaredSymlinks,
                            entryLabel: symKey,
                            rawTarget: symTarget
                        )
                        let targetParts = symTarget.split(separator: "/", omittingEmptySubsequences: false).map(String.init)
                        try resolveVirtualPathInsideBundle(
                            startingAt: resolvedSymParent,
                            traversing: targetParts,
                            symlinks: declaredSymlinks,
                            entryLabel: symKey,
                            rawTarget: symTarget
                        )
                    }
                }
            } else if isSymlink {
                if linkTarget.isEmpty || linkTarget.hasPrefix("/") || linkTarget.utf8.contains(0) {
                    throw AppBundleInstallerError.unsafeArchiveSymlink(entry: entryName, target: linkTarget)
                }
            }

            try reader.skipPayloadAndPadding(byteCount: effectiveSize)
        }

        guard entryCount > 0 else {
            throw AppBundleInstallerError.archiveEmpty
        }

        let sortedTopLevels = topLevels.sorted()
        guard sortedTopLevels == [expectedAppName] else {
            throw AppBundleInstallerError.unexpectedArchiveTopLevel(found: sortedTopLevels)
        }
    }

    /// Resolves a path lexically through `symlinks` up to `maxSymlinkExpansionDepth`, ensuring
    /// every step and the final landing point stays strictly inside `expectedAppName`, and returns
    /// the expanded canonical path components inside the bundle.
    @discardableResult
    private static func resolveVirtualPathInsideBundle(
        startingAt initialComponents: [String],
        traversing targetComponents: [String],
        symlinks: [String: String],
        entryLabel: String,
        rawTarget: String? = nil
    ) throws -> [String] {
        var current = initialComponents
        var queue = targetComponents
        var expansions = 0

        while !queue.isEmpty {
            let part = queue.removeFirst()
            if part.isEmpty || part == "." {
                continue
            }
            if part == ".." {
                if current.count <= 1 {
                    // Attempting to step above `Fairy.app`.
                    throw AppBundleInstallerError.unsafeArchiveSymlink(
                        entry: entryLabel,
                        target: rawTarget ?? targetComponents.joined(separator: "/")
                    )
                }
                current.removeLast()
                continue
            }

            current.append(part)
            let key = current.joined(separator: "/")
            if let linkedTarget = symlinks[key] {
                expansions += 1
                if expansions > maxSymlinkExpansionDepth {
                    throw AppBundleInstallerError.unsafeArchiveSymlink(
                        entry: entryLabel,
                        target: rawTarget ?? linkedTarget
                    )
                }
                if linkedTarget.isEmpty || linkedTarget.hasPrefix("/") {
                    throw AppBundleInstallerError.unsafeArchiveSymlink(
                        entry: entryLabel,
                        target: linkedTarget
                    )
                }
                current.removeLast()
                let expandedParts = linkedTarget.split(separator: "/", omittingEmptySubsequences: false).map(String.init)
                queue.insert(contentsOf: expandedParts, at: 0)
            }
        }

        guard current.first == expectedAppName else {
            throw AppBundleInstallerError.unsafeArchiveSymlink(
                entry: entryLabel,
                target: rawTarget ?? targetComponents.joined(separator: "/")
            )
        }
        return current
    }

    private static func verifyTarHeaderChecksum(_ header: [UInt8]) -> Bool {
        guard header.count == 512 else { return false }
        guard let stored = try? parseTarOctalOrBase256(header, offset: 148, length: 8) else {
            return false
        }
        var unsignedSum: UInt64 = 0
        var signedSum: Int64 = 0
        for idx in 0..<512 {
            let byte: UInt8 = (idx >= 148 && idx < 156) ? 32 : header[idx]
            unsignedSum += UInt64(byte)
            signedSum += Int64(Int8(bitPattern: byte))
        }
        return stored == unsignedSum || (signedSum >= 0 && stored == UInt64(signedSum))
    }

    private static func parseTarOctalOrBase256(_ header: [UInt8], offset: Int, length: Int) throws -> UInt64 {
        guard offset + length <= header.count else {
            throw AppBundleInstallerError.archiveListingFailed(detail: "Tar numeric field out of bounds")
        }
        let first = header[offset]
        if (first & 0x80) != 0 {
            // GNU base-256 positive integer (reject negative 0xFF sign extension).
            guard first == 0x80 else {
                throw AppBundleInstallerError.archiveListingFailed(detail: "Unsupported negative base-256 tar field")
            }
            var value: UInt64 = 0
            for idx in (offset + 1)..<(offset + length) {
                if value > (UInt64.max >> 8) {
                    throw AppBundleInstallerError.archiveListingFailed(detail: "Tar base-256 integer overflow")
                }
                value = (value << 8) | UInt64(header[idx])
            }
            return value
        }

        var slice = Array(header[offset..<(offset + length)])
        if let nulIndex = slice.firstIndex(of: 0) {
            slice = Array(slice[..<nulIndex])
        }
        let text = String(decoding: slice, as: UTF8.self).trimmingCharacters(in: CharacterSet(charactersIn: " \t\r\n"))
        if text.isEmpty {
            return 0
        }
        guard let parsed = UInt64(text, radix: 8) else {
            throw AppBundleInstallerError.archiveListingFailed(detail: "Invalid octal tar header field: \(text)")
        }
        return parsed
    }

    private static func readTarCString(_ header: [UInt8], offset: Int, length: Int) -> String {
        let end = min(header.count, offset + length)
        let slice = header[offset..<end]
        if let nulIdx = slice.firstIndex(of: 0) {
            return String(decoding: slice[..<nulIdx], as: UTF8.self)
        }
        return String(decoding: slice, as: UTF8.self)
    }

    private static func readTarUstarPrefix(_ header: [UInt8]) -> String {
        // ustar magic is "ustar\0" at offset 257..262.
        let magic = Array(header[257..<263])
        if magic == [117, 115, 116, 97, 114, 0] {
            return readTarCString(header, offset: 345, length: 155)
        }
        return ""
    }

    private static func decodeGNULongString(_ data: Data) throws -> String {
        var bytes = Array(data)
        if bytes.last == 0 {
            bytes.removeLast()
        }
        if bytes.contains(0) {
            throw AppBundleInstallerError.unsafeArchivePath(entry: "<nul-in-gnu-long-name>")
        }
        return String(decoding: bytes, as: UTF8.self)
    }

    internal static func parsePAXRecords(_ data: Data) throws -> [String: String] {
        let bytes = Array(data)
        var records: [String: String] = [:]
        var cursor = 0

        while cursor < bytes.count {
            guard let spaceIdx = bytes[cursor...].firstIndex(of: 32) else { // ' '
                throw AppBundleInstallerError.archiveListingFailed(detail: "Malformed PAX record (missing space)")
            }
            let lengthStr = String(decoding: bytes[cursor..<spaceIdx], as: UTF8.self)
            guard let recordLen = Int(lengthStr),
                  recordLen > (spaceIdx - cursor + 1),
                  recordLen <= bytes.count - cursor else {
                throw AppBundleInstallerError.archiveListingFailed(detail: "Malformed PAX record length: \(lengthStr)")
            }
            let recordEnd = cursor + recordLen
            guard bytes[recordEnd - 1] == 10 else { // '\n'
                throw AppBundleInstallerError.archiveListingFailed(detail: "Malformed PAX record bounds/newline")
            }

            let bodySlice = bytes[(spaceIdx + 1)..<(recordEnd - 1)]
            guard let eqIdx = bodySlice.firstIndex(of: 61) else { // '='
                throw AppBundleInstallerError.archiveListingFailed(detail: "Malformed PAX record (missing '=')")
            }
            let key = String(decoding: bodySlice[..<eqIdx], as: UTF8.self)
            let valBytes = bodySlice[(eqIdx + 1)...]
            if valBytes.contains(0) {
                throw AppBundleInstallerError.unsafeArchivePath(entry: "<nul-in-pax-\(key)>")
            }
            let value = String(decoding: valBytes, as: UTF8.self)
            records[key] = value
            cursor = recordEnd
        }
        return records
    }

    // MARK: - Fail-Closed Iterative On-Disk Symlink & File-Type Verifier

    private static func requireLstatFileType(atPath path: String, expectedType: mode_t) throws {
        var st = stat()
        guard Darwin.lstat(path, &st) == 0 else {
            throw AppBundleInstallerError.filesystemInspectionFailed(path: path, errnoCode: errno)
        }
        guard (st.st_mode & S_IFMT) == expectedType else {
            throw AppBundleInstallerError.invalidBundleComponentType(path: path)
        }
    }

    private static func canonicalRealPath(_ path: String) throws -> String {
        guard let resolvedPtr = Darwin.realpath(path, nil) else {
            throw AppBundleInstallerError.filesystemInspectionFailed(path: path, errnoCode: errno)
        }
        defer { free(resolvedPtr) }
        return String(cString: resolvedPtr)
    }

    private static func readSymbolicLinkTarget(_ path: String) throws -> String {
        var bufferSize = Int(PATH_MAX)
        while bufferSize <= 65536 {
            var buffer = [CChar](repeating: 0, count: bufferSize)
            let count = Darwin.readlink(path, &buffer, bufferSize - 1)
            if count < 0 {
                throw AppBundleInstallerError.filesystemInspectionFailed(path: path, errnoCode: errno)
            }
            if count < bufferSize - 1 {
                buffer[count] = 0
                let bytes = buffer.prefix(count).map { UInt8(bitPattern: $0) }
                return String(decoding: bytes, as: UTF8.self)
            }
            bufferSize *= 2
        }
        throw AppBundleInstallerError.unsafeArchiveSymlink(entry: path, target: "<oversized-symlink>")
    }

    /// Walks the extracted `.app` directory fail-closed using POSIX `lstat` + iterative per-component
    /// `readlink` resolution bounded strictly inside `canonicalRoot`.
    /// Never calls `URL.standardizedFileURL` prior to symlink resolution and never skips `lstat` errors.
    internal static func verifyNoEscapingSymlinksOnDisk(rootURL: URL) throws {
        let canonicalRoot = try canonicalRealPath(rootURL.path)
        try walkDirectoryFailClosed(directoryPath: canonicalRoot, canonicalRoot: canonicalRoot)
    }

    private static func walkDirectoryFailClosed(directoryPath: String, canonicalRoot: String) throws {
        guard let dir = Darwin.opendir(directoryPath) else {
            throw AppBundleInstallerError.filesystemInspectionFailed(path: directoryPath, errnoCode: errno)
        }
        defer { Darwin.closedir(dir) }

        while true {
            errno = 0
            guard let entryPtr = Darwin.readdir(dir) else {
                if errno != 0 {
                    throw AppBundleInstallerError.filesystemInspectionFailed(path: directoryPath, errnoCode: errno)
                }
                break
            }

            let name = withUnsafePointer(to: entryPtr.pointee.d_name) { ptr in
                ptr.withMemoryRebound(to: CChar.self, capacity: Int(entryPtr.pointee.d_namlen) + 1) { cStr in
                    String(cString: cStr)
                }
            }
            if name == "." || name == ".." {
                continue
            }

            let childPath = directoryPath == "/" ? "/\(name)" : "\(directoryPath)/\(name)"
            var st = stat()
            guard Darwin.lstat(childPath, &st) == 0 else {
                throw AppBundleInstallerError.filesystemInspectionFailed(path: childPath, errnoCode: errno)
            }

            let fileType = st.st_mode & S_IFMT
            let permBits = UInt32(st.st_mode) & specialPermissionMask

            switch fileType {
            case S_IFDIR:
                if permBits != 0 {
                    throw AppBundleInstallerError.unsafeArchivePermissions(entry: childPath, mode: UInt32(st.st_mode))
                }
                try walkDirectoryFailClosed(directoryPath: childPath, canonicalRoot: canonicalRoot)

            case S_IFREG:
                if st.st_nlink != 1 {
                    throw AppBundleInstallerError.unsafeArchiveEntryType(entry: childPath)
                }
                if permBits != 0 {
                    throw AppBundleInstallerError.unsafeArchivePermissions(entry: childPath, mode: UInt32(st.st_mode))
                }

            case S_IFLNK:
                try resolveAndValidateSymlinkOnDisk(
                    symlinkPath: childPath,
                    canonicalRoot: canonicalRoot,
                    maxDepth: maxSymlinkExpansionDepth
                )

            default:
                throw AppBundleInstallerError.unsafeArchiveEntryType(entry: childPath)
            }
        }
    }

    /// Iteratively expands a symlink component-by-component via `readlink`, enforcing that every
    /// intermediate step (including dangling tails) and the final landing point remain strictly inside `canonicalRoot`.
    private static func resolveAndValidateSymlinkOnDisk(
        symlinkPath: String,
        canonicalRoot: String,
        maxDepth: Int
    ) throws {
        let rootPrefix = canonicalRoot.hasSuffix("/") ? canonicalRoot : canonicalRoot + "/"
        guard symlinkPath.hasPrefix(rootPrefix) else {
            throw AppBundleInstallerError.unsafeArchiveSymlink(entry: symlinkPath, target: "<outside-root>")
        }

        let initialTarget = try readSymbolicLinkTarget(symlinkPath)
        if initialTarget.isEmpty || initialTarget.hasPrefix("/") {
            throw AppBundleInstallerError.unsafeArchiveSymlink(entry: symlinkPath, target: initialTarget)
        }

        let relativeSymlinkPath = String(symlinkPath.dropFirst(rootPrefix.count))
        var currentComponents = relativeSymlinkPath.split(separator: "/").map(String.init)
        guard !currentComponents.isEmpty else {
            throw AppBundleInstallerError.unsafeArchiveSymlink(entry: symlinkPath, target: initialTarget)
        }
        // Start resolution from the symlink's parent directory inside `canonicalRoot`.
        currentComponents.removeLast()

        var queue = initialTarget.split(separator: "/", omittingEmptySubsequences: false).map(String.init)
        var expansions = 1

        while !queue.isEmpty {
            let component = queue.removeFirst()
            if component.isEmpty || component == "." {
                continue
            }
            if component == ".." {
                if currentComponents.isEmpty {
                    // Attempting to escape above `canonicalRoot`.
                    throw AppBundleInstallerError.unsafeArchiveSymlink(entry: symlinkPath, target: initialTarget)
                }
                currentComponents.removeLast()
                continue
            }

            currentComponents.append(component)
            let probePath = rootPrefix + currentComponents.joined(separator: "/")

            var probeStat = stat()
            if Darwin.lstat(probePath, &probeStat) == 0 {
                let kind = probeStat.st_mode & S_IFMT
                if kind == S_IFLNK {
                    expansions += 1
                    if expansions > maxDepth {
                        throw AppBundleInstallerError.unsafeArchiveSymlink(entry: symlinkPath, target: initialTarget)
                    }
                    let nextTarget = try readSymbolicLinkTarget(probePath)
                    if nextTarget.isEmpty || nextTarget.hasPrefix("/") {
                        throw AppBundleInstallerError.unsafeArchiveSymlink(entry: symlinkPath, target: nextTarget)
                    }
                    // Step back to this symlink's parent directory and prepend its target components.
                    currentComponents.removeLast()
                    let nextParts = nextTarget.split(separator: "/", omittingEmptySubsequences: false).map(String.init)
                    queue.insert(contentsOf: nextParts, at: 0)
                } else if kind != S_IFDIR && kind != S_IFREG {
                    throw AppBundleInstallerError.unsafeArchiveEntryType(entry: probePath)
                }
            } else {
                let err = errno
                if err == ENOENT || err == ENOTDIR {
                    // Dangling tail component: continue advancing lexically so any subsequent `..` escape is still caught.
                    continue
                }
                throw AppBundleInstallerError.filesystemInspectionFailed(path: probePath, errnoCode: err)
            }
        }
    }

    // MARK: - Internal Path & Detached Spawn Helpers

    private static func normalizeVersionString(_ raw: String) -> String {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.hasPrefix("v") ? String(trimmed.dropFirst()) : trimmed
    }

    private static func validateArchiveEntryPath(_ rawEntry: String) throws -> [String] {
        var entry = rawEntry
        if entry.hasPrefix("/") || entry.utf8.contains(0) {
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

    private static func spawnDetachedShell(
        scriptPath: String,
        environment: [String: String]
    ) throws -> pid_t {
        var fileActions: posix_spawn_file_actions_t?
        let faInitRC = posix_spawn_file_actions_init(&fileActions)
        guard faInitRC == 0 else {
            throw AppBundleInstallerError.helperSpawnFailed(errnoCode: faInitRC)
        }
        defer { posix_spawn_file_actions_destroy(&fileActions) }

        let openStdinRC = posix_spawn_file_actions_addopen(&fileActions, STDIN_FILENO, "/dev/null", O_RDONLY, 0)
        guard openStdinRC == 0 else {
            throw AppBundleInstallerError.helperSpawnFailed(errnoCode: openStdinRC)
        }
        let openStdoutRC = posix_spawn_file_actions_addopen(&fileActions, STDOUT_FILENO, "/dev/null", O_WRONLY, 0)
        guard openStdoutRC == 0 else {
            throw AppBundleInstallerError.helperSpawnFailed(errnoCode: openStdoutRC)
        }
        let openStderrRC = posix_spawn_file_actions_addopen(&fileActions, STDERR_FILENO, "/dev/null", O_WRONLY, 0)
        guard openStderrRC == 0 else {
            throw AppBundleInstallerError.helperSpawnFailed(errnoCode: openStderrRC)
        }

        var spawnAttrs: posix_spawnattr_t?
        let attrInitRC = posix_spawnattr_init(&spawnAttrs)
        guard attrInitRC == 0 else {
            throw AppBundleInstallerError.helperSpawnFailed(errnoCode: attrInitRC)
        }
        defer { posix_spawnattr_destroy(&spawnAttrs) }

        let flags: Int16 = Int16(POSIX_SPAWN_SETSID | POSIX_SPAWN_CLOEXEC_DEFAULT)
        let setFlagsRC = posix_spawnattr_setflags(&spawnAttrs, flags)
        guard setFlagsRC == 0 else {
            throw AppBundleInstallerError.helperSpawnFailed(errnoCode: setFlagsRC)
        }

        let argvStrings = ["/bin/sh", scriptPath]
        let envStrings = environment.map { "\($0.key)=\($0.value)" }

        var cArgv: [UnsafeMutablePointer<CChar>?] = []
        cArgv.reserveCapacity(argvStrings.count + 1)
        var cEnvp: [UnsafeMutablePointer<CChar>?] = []
        cEnvp.reserveCapacity(envStrings.count + 1)
        defer {
            for ptr in cArgv { free(ptr) }
            for ptr in cEnvp { free(ptr) }
        }

        for arg in argvStrings {
            guard let dup = strdup(arg) else {
                throw AppBundleInstallerError.helperSpawnFailed(errnoCode: ENOMEM)
            }
            cArgv.append(dup)
        }
        cArgv.append(nil)

        for entry in envStrings {
            guard let dup = strdup(entry) else {
                throw AppBundleInstallerError.helperSpawnFailed(errnoCode: ENOMEM)
            }
            cEnvp.append(dup)
        }
        cEnvp.append(nil)

        var childPID: pid_t = 0
        let spawnRC = posix_spawn(
            &childPID,
            "/bin/sh",
            &fileActions,
            &spawnAttrs,
            cArgv,
            cEnvp
        )
        guard spawnRC == 0 else {
            throw AppBundleInstallerError.helperSpawnFailed(errnoCode: spawnRC)
        }
        return childPID
    }
}

// MARK: - Streaming Tar Reader & Subprocess Helper

private struct TarStreamReader {
    private let handle: FileHandle
    private let maxDecompressedBytes: UInt64
    private var totalBytesRead: UInt64 = 0
    private var buffer = Data()
    private var offset = 0

    init(handle: FileHandle, maxDecompressedBytes: UInt64 = AppBundleInstaller.defaultMaxDecompressedTarBytes) {
        self.handle = handle
        self.maxDecompressedBytes = maxDecompressedBytes
    }

    mutating func readBlockOrEOF() throws -> [UInt8]? {
        var out = [UInt8]()
        out.reserveCapacity(512)
        while out.count < 512 {
            if offset >= buffer.count {
                let chunk = try readMore()
                if chunk.isEmpty {
                    if out.isEmpty {
                        return nil
                    }
                    throw AppBundleInstallerError.archiveListingFailed(detail: "Truncated 512-byte tar header block")
                }
                buffer = chunk
                offset = 0
            }
            let take = min(512 - out.count, buffer.count - offset)
            out.append(contentsOf: buffer[offset..<(offset + take)])
            offset += take
        }
        return out
    }

    mutating func readExact(_ count: Int) throws -> Data {
        var out = Data()
        out.reserveCapacity(count)
        while out.count < count {
            if offset >= buffer.count {
                let chunk = try readMore()
                if chunk.isEmpty {
                    throw AppBundleInstallerError.archiveListingFailed(detail: "Unexpected EOF reading tar entry")
                }
                buffer = chunk
                offset = 0
            }
            let take = min(count - out.count, buffer.count - offset)
            out.append(buffer[offset..<(offset + take)])
            offset += take
        }
        return out
    }

    mutating func skipPadding(for payloadSize: UInt64) throws {
        let remainder = payloadSize % 512
        if remainder == 0 { return }
        try skipExact(512 - remainder)
    }

    mutating func skipPayloadAndPadding(byteCount: UInt64) throws {
        let padded: UInt64
        let rem = byteCount % 512
        if rem == 0 {
            padded = byteCount
        } else {
            let (sum, overflow) = byteCount.addingReportingOverflow(512 - rem)
            guard !overflow else {
                throw AppBundleInstallerError.archiveListingFailed(detail: "Tar entry size overflow")
            }
            padded = sum
        }
        try skipExact(padded)
    }

    private mutating func skipExact(_ count: UInt64) throws {
        var remaining = count
        while remaining > 0 {
            if offset >= buffer.count {
                let chunk = try readMore()
                if chunk.isEmpty {
                    throw AppBundleInstallerError.archiveListingFailed(detail: "Unexpected EOF skipping tar payload")
                }
                buffer = chunk
                offset = 0
            }
            let available = UInt64(buffer.count - offset)
            let take = min(remaining, available)
            offset += Int(take)
            remaining -= take
        }
    }

    /// Drains any trailing zero-filled blocking-factor padding to EOF so `gzip -dc`
    /// never hits EPIPE and always validates the gzip CRC32/ISIZE trailer.
    /// Rejects any non-zero trailing byte after the two-block EOF marker while enforcing
    /// the cumulative decompressed byte cap.
    mutating func drainTrailingZeroPaddingToEOF() throws {
        if offset < buffer.count {
            let remainingSlice = buffer[offset...]
            guard remainingSlice.allSatisfy({ $0 == 0 }) else {
                throw AppBundleInstallerError.archiveListingFailed(
                    detail: "Unexpected non-zero trailing bytes after tar EOF marker"
                )
            }
            offset = buffer.count
        }
        while true {
            let chunk = try readMore()
            if chunk.isEmpty {
                break
            }
            guard chunk.allSatisfy({ $0 == 0 }) else {
                throw AppBundleInstallerError.archiveListingFailed(
                    detail: "Unexpected non-zero trailing bytes after tar EOF marker"
                )
            }
        }
    }

    private mutating func readMore() throws -> Data {
        do {
            let chunk = try handle.read(upToCount: 32 * 1024) ?? Data()
            if !chunk.isEmpty {
                let (nextTotal, overflow) = totalBytesRead.addingReportingOverflow(UInt64(chunk.count))
                if overflow || nextTotal > maxDecompressedBytes {
                    throw AppBundleInstallerError.archiveListingFailed(
                        detail: "Decompressed tar stream exceeds maximum allowed size (\(maxDecompressedBytes) bytes)"
                    )
                }
                totalBytesRead = nextTotal
            }
            return chunk
        } catch let installerError as AppBundleInstallerError {
            throw installerError
        } catch {
            throw AppBundleInstallerError.archiveListingFailed(detail: error.localizedDescription)
        }
    }
}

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
