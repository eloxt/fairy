import CryptoKit
import Darwin
import FairyCore
import Foundation
import Observation

// MARK: - Runtime Install State & Snapshot

public enum BrowserRuntimeInstallState: Sendable, Equatable {
    case systemReady(browserName: String, executablePath: String)
    case managedReady(version: String, executablePath: String)
    case notInstalled
    case downloading(progress: Double, downloadedBytes: Int64, totalBytes: Int64)
    case verifying
    case failed(message: String)

    public var isReady: Bool {
        switch self {
        case .systemReady, .managedReady:
            return true
        case .notInstalled, .downloading, .verifying, .failed:
            return false
        }
    }

    public var isBusy: Bool {
        switch self {
        case .downloading, .verifying:
            return true
        case .systemReady, .managedReady, .notInstalled, .failed:
            return false
        }
    }
}

public struct BrowserRuntimeStatusSnapshot: Sendable, Equatable {
    public let engine: String
    public let mode: String
    public let runtimeInstalled: Bool
    public let runtimeVersion: String?
    public let detectedBrowserName: String?
    public let executablePath: String?
    public let profileDirectoryPath: String

    public init(
        engine: String,
        mode: String,
        runtimeInstalled: Bool,
        runtimeVersion: String? = nil,
        detectedBrowserName: String? = nil,
        executablePath: String? = nil,
        profileDirectoryPath: String
    ) {
        self.engine = engine
        self.mode = mode
        self.runtimeInstalled = runtimeInstalled
        self.runtimeVersion = runtimeVersion
        self.detectedBrowserName = detectedBrowserName
        self.executablePath = executablePath
        self.profileDirectoryPath = profileDirectoryPath
    }
}

// MARK: - Injectable Environment & Downloader Protocols

public struct DetectedSystemBrowser: Sendable, Equatable {
    public let displayName: String
    public let executablePath: String

    public init(displayName: String, executablePath: String) {
        self.displayName = displayName
        self.executablePath = executablePath
    }
}

public protocol BrowserRuntimeFileSystemProbing: Sendable {
    func detectSystemChromium() -> DetectedSystemBrowser?
    func detectManagedCfT(runtimeRoot: URL, architecture: String) -> (version: String, executablePath: String)?
    func currentArchitectureFolder() -> String
}

public struct DefaultBrowserRuntimeFileSystemProbe: BrowserRuntimeFileSystemProbing {
    private let searchRoots: [String]

    public init(searchRoots: [String]? = nil) {
        if let searchRoots {
            self.searchRoots = searchRoots
        } else {
            self.searchRoots = [
                "/Applications",
                (NSHomeDirectory() as NSString).appendingPathComponent("Applications"),
            ]
        }
    }

    public func currentArchitectureFolder() -> String {
        #if arch(arm64)
        return "mac-arm64"
        #else
        return "mac-x64"
        #endif
    }

    public func detectSystemChromium() -> DetectedSystemBrowser? {
        let candidates: [(name: String, appBundle: String, binaryRelPath: String)] = [
            ("Google Chrome", "Google Chrome.app", "Contents/MacOS/Google Chrome"),
            ("Microsoft Edge", "Microsoft Edge.app", "Contents/MacOS/Microsoft Edge"),
            ("Brave Browser", "Brave Browser.app", "Contents/MacOS/Brave Browser"),
            ("Arc", "Arc.app", "Contents/MacOS/Arc"),
        ]
        let fm = FileManager.default
        for root in searchRoots {
            for candidate in candidates {
                let execPath = ((root as NSString)
                    .appendingPathComponent(candidate.appBundle) as NSString)
                    .appendingPathComponent(candidate.binaryRelPath)
                if fm.isExecutableFile(atPath: execPath) {
                    return DetectedSystemBrowser(displayName: candidate.name, executablePath: execPath)
                }
            }
        }
        return nil
    }

    public func detectManagedCfT(runtimeRoot: URL, architecture: String) -> (version: String, executablePath: String)? {
        let fm = FileManager.default
        guard let versionDirs = try? fm.contentsOfDirectory(
            at: runtimeRoot,
            includingPropertiesForKeys: [.isDirectoryKey],
            options: [.skipsHiddenFiles]
        ) else {
            return nil
        }

        // Prefer highest lexicographical version folder that contains a valid executable.
        let sortedVersions = versionDirs.sorted { $0.lastPathComponent > $1.lastPathComponent }
        for versionDir in sortedVersions {
            let archDir = versionDir.appendingPathComponent(architecture, isDirectory: true)
            if let execPath = findCfTExecutable(in: archDir) {
                return (versionDir.lastPathComponent, execPath)
            }
        }
        return nil
    }

    public func findCfTExecutable(in directory: URL) -> String? {
        let fm = FileManager.default
        let knownRelativePaths = [
            "chrome-\(currentArchitectureFolder())/Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing",
            "Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing",
            "chrome-mac-arm64/Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing",
            "chrome-mac-x64/Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing",
        ]
        for rel in knownRelativePaths {
            let path = directory.appendingPathComponent(rel).path
            if fm.isExecutableFile(atPath: path) {
                return path
            }
        }
        return nil
    }
}

public struct BrowserArchiveDownloadResult: Sendable {
    public let archiveURL: URL
    public let expectedSHA256: String?
    public let usedMirror: Bool

    public init(archiveURL: URL, expectedSHA256: String? = nil, usedMirror: Bool = false) {
        self.archiveURL = archiveURL
        self.expectedSHA256 = expectedSHA256
        self.usedMirror = usedMirror
    }
}

public protocol BrowserRuntimeDownloading: Sendable {
    func downloadArchive(
        from url: URL,
        destinationFile: URL,
        onProgress: @escaping @Sendable (_ progress: Double, _ downloadedBytes: Int64, _ totalBytes: Int64) -> Void
    ) async throws
}

public final class URLSessionBrowserRuntimeDownloader: BrowserRuntimeDownloading, @unchecked Sendable {
    public init() {}

    public func downloadArchive(
        from url: URL,
        destinationFile: URL,
        onProgress: @escaping @Sendable (_ progress: Double, _ downloadedBytes: Int64, _ totalBytes: Int64) -> Void
    ) async throws {
        let config = URLSessionConfiguration.ephemeral
        config.timeoutIntervalForRequest = 30
        config.timeoutIntervalForResource = 1800
        let session = URLSession(configuration: config)
        defer { session.invalidateAndCancel() }

        let (asyncBytes, response) = try await session.bytes(from: url)
        guard let http = response as? HTTPURLResponse, (200..<300).contains(http.statusCode) else {
            let status = (response as? HTTPURLResponse)?.statusCode ?? -1
            throw NSError(
                domain: "BrowserRuntimeDownloader",
                code: status,
                userInfo: [NSLocalizedDescriptionKey: "Download failed with HTTP status \(status)."]
            )
        }

        let expectedTotal = http.expectedContentLength > 0 ? http.expectedContentLength : 0
        FileManager.default.createFile(atPath: destinationFile.path, contents: nil)
        let handle = try FileHandle(forWritingTo: destinationFile)
        defer { try? handle.close() }

        var buffer = Data()
        buffer.reserveCapacity(128 * 1024)
        var downloaded: Int64 = 0
        var lastReportedAt = Date.distantPast

        for try await byte in asyncBytes {
            try Task.checkCancellation()
            buffer.append(byte)
            if buffer.count >= 64 * 1024 {
                try handle.write(contentsOf: buffer)
                downloaded += Int64(buffer.count)
                buffer.removeAll(keepingCapacity: true)
                let now = Date()
                if now.timeIntervalSince(lastReportedAt) >= 0.15 {
                    lastReportedAt = now
                    let fraction = expectedTotal > 0
                        ? min(0.99, Double(downloaded) / Double(expectedTotal))
                        : 0.0
                    onProgress(fraction, downloaded, expectedTotal)
                }
            }
        }
        if !buffer.isEmpty {
            try handle.write(contentsOf: buffer)
            downloaded += Int64(buffer.count)
        }
        onProgress(1.0, downloaded, max(expectedTotal, downloaded))
    }
}

public protocol BrowserArchiveExtracting: Sendable {
    func extractZip(archiveURL: URL, destinationDirectory: URL) throws
    func stripQuarantine(at directory: URL)
}

public struct MacBrowserArchiveExtractor: BrowserArchiveExtracting {
    public init() {}

    public func extractZip(archiveURL: URL, destinationDirectory: URL) throws {
        try FileManager.default.createDirectory(at: destinationDirectory, withIntermediateDirectories: true)
        let process = Process()
        process.executableURL = URL(fileURLWithPath: "/usr/bin/ditto")
        process.arguments = ["-xk", archiveURL.path, destinationDirectory.path]
        try process.run()
        process.waitUntilExit()
        guard process.terminationStatus == 0 else {
            throw NSError(
                domain: "BrowserArchiveExtractor",
                code: Int(process.terminationStatus),
                userInfo: [NSLocalizedDescriptionKey: "Failed to unpack browser component archive."]
            )
        }
    }

    public func stripQuarantine(at directory: URL) {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: "/usr/bin/xattr")
        process.arguments = ["-dr", "com.apple.quarantine", directory.path]
        try? process.run()
        process.waitUntilExit()
    }
}

// MARK: - BrowserRuntimeManager

/// `@MainActor @Observable` manager implementing Fairy V4.4's 3-tier macOS browser engine strategy:
/// 1. `system_chromium` (Chrome / Edge / Brave / Arc detected locally; isolated profile + FD 3/4 pipe)
/// 2. `managed_cft` (on-demand download via `mirror_base_url` -> `official_base_url` fallback, SHA-256 verify, quarantine removal)
/// 3. `readonly_fallback` (non-persistent `WKWebView` when no full engine is installed)
@MainActor
@Observable
public final class BrowserRuntimeManager {
    public typealias ConfigFetcher = @Sendable () async throws -> BrowserRuntimeConfigDTO

    public private(set) var installState: BrowserRuntimeInstallState = .notInstalled
    public private(set) var status: BrowserRuntimeStatusSnapshot
    public private(set) var lastUsedMirror: Bool = false

    public let appSupportRoot: URL
    public let runtimeRootDirectory: URL
    public let profileDirectory: URL

    private let probe: any BrowserRuntimeFileSystemProbing
    private let downloader: any BrowserRuntimeDownloading
    private let extractor: any BrowserArchiveExtracting
    private var configFetcher: ConfigFetcher?
    private var activeInstallTask: Task<Void, Never>?
    private var statusObservers: [UUID: @MainActor (BrowserRuntimeStatusSnapshot) -> Void] = [:]
    private var isInstallStatePinnedForTesting: Bool = false

    public init(
        appSupportRoot: URL? = nil,
        probe: any BrowserRuntimeFileSystemProbing = DefaultBrowserRuntimeFileSystemProbe(),
        downloader: any BrowserRuntimeDownloading = URLSessionBrowserRuntimeDownloader(),
        extractor: any BrowserArchiveExtracting = MacBrowserArchiveExtractor(),
        configFetcher: ConfigFetcher? = nil
    ) {
        let resolvedAppSupport: URL
        if let appSupportRoot {
            resolvedAppSupport = appSupportRoot
        } else {
            let base = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first
                ?? URL(fileURLWithPath: (NSHomeDirectory() as NSString).appendingPathComponent("Library/Application Support"))
            resolvedAppSupport = base.appendingPathComponent("Fairy", isDirectory: true)
        }

        self.appSupportRoot = resolvedAppSupport
        self.runtimeRootDirectory = resolvedAppSupport
            .appendingPathComponent("browser-runtime", isDirectory: true)
            .appendingPathComponent("chrome-for-testing", isDirectory: true)
        self.profileDirectory = resolvedAppSupport
            .appendingPathComponent("browser-profile", isDirectory: true)
        self.probe = probe
        self.downloader = downloader
        self.extractor = extractor
        self.configFetcher = configFetcher

        self.status = BrowserRuntimeStatusSnapshot(
            engine: BrowserEngineID.wkWebViewReadOnly,
            mode: BrowserModeID.readOnlyFallback,
            runtimeInstalled: false,
            profileDirectoryPath: self.profileDirectory.path
        )
        refreshDetection()
    }

    public func setConfigFetcher(_ fetcher: @escaping ConfigFetcher) {
        self.configFetcher = fetcher
    }

    @discardableResult
    public func addStatusObserver(
        _ observer: @escaping @MainActor (BrowserRuntimeStatusSnapshot) -> Void
    ) -> UUID {
        let id = UUID()
        statusObservers[id] = observer
        return id
    }

    public func removeStatusObserver(id: UUID) {
        statusObservers.removeValue(forKey: id)
    }

    /// Re-evaluates the 3-tier runtime priority (system browser -> managed component -> read-only fallback).
    public func refreshDetection() {
        guard !installState.isBusy && !isInstallStatePinnedForTesting else { return }

        if let system = probe.detectSystemChromium() {
            installState = .systemReady(browserName: system.displayName, executablePath: system.executablePath)
            updateStatus(BrowserRuntimeStatusSnapshot(
                engine: BrowserEngineID.systemChromiumPipe,
                mode: BrowserModeID.systemChromium,
                runtimeInstalled: true,
                runtimeVersion: nil,
                detectedBrowserName: system.displayName,
                executablePath: system.executablePath,
                profileDirectoryPath: profileDirectory.path
            ))
            return
        }

        let arch = probe.currentArchitectureFolder()
        if let managed = probe.detectManagedCfT(runtimeRoot: runtimeRootDirectory, architecture: arch) {
            installState = .managedReady(version: managed.version, executablePath: managed.executablePath)
            updateStatus(BrowserRuntimeStatusSnapshot(
                engine: BrowserEngineID.cftPipe,
                mode: BrowserModeID.managedCfT,
                runtimeInstalled: true,
                runtimeVersion: managed.version,
                detectedBrowserName: nil,
                executablePath: managed.executablePath,
                profileDirectoryPath: profileDirectory.path
            ))
            return
        }

        installState = .notInstalled
        updateStatus(BrowserRuntimeStatusSnapshot(
            engine: BrowserEngineID.wkWebViewReadOnly,
            mode: BrowserModeID.readOnlyFallback,
            runtimeInstalled: false,
            runtimeVersion: nil,
            detectedBrowserName: nil,
            executablePath: nil,
            profileDirectoryPath: profileDirectory.path
        ))
    }

    /// Ensures the isolated browser profile directory exists with `0700` permissions.
    @discardableResult
    public func ensureIsolatedProfileDirectory() throws -> URL {
        let fm = FileManager.default
        if !fm.fileExists(atPath: profileDirectory.path) {
            try fm.createDirectory(
                at: profileDirectory,
                withIntermediateDirectories: true,
                attributes: [.posixPermissions: 0o700]
            )
        } else {
            try? fm.setAttributes([.posixPermissions: 0o700], ofItemAtPath: profileDirectory.path)
        }
        return profileDirectory
    }

    /// Clears all site data (cookies, localStorage, session state) inside `browser-profile/`
    /// without touching the user's personal system browser profile.
    public func clearSiteData() throws {
        let fm = FileManager.default
        if fm.fileExists(atPath: profileDirectory.path) {
            try fm.removeItem(at: profileDirectory)
        }
        _ = try ensureIsolatedProfileDirectory()
    }

    /// Removes the managed built-in browser component from Application Support and refreshes detection.
    public func removeManagedRuntime() throws {
        cancelManagedInstall()
        let fm = FileManager.default
        if fm.fileExists(atPath: runtimeRootDirectory.path) {
            try fm.removeItem(at: runtimeRootDirectory)
        }
        refreshDetection()
    }

    /// Starts an on-demand managed browser component download with `mirror_base_url` -> `official_base_url` fallback.
    public func startManagedInstall(expectedSHA256: String? = nil) {
        guard !installState.isBusy else { return }
        activeInstallTask?.cancel()
        installState = .downloading(progress: 0.0, downloadedBytes: 0, totalBytes: 0)

        let task = Task { @MainActor [weak self] in
            guard let self else { return }
            await self.performManagedInstall(expectedSHA256: expectedSHA256)
        }
        activeInstallTask = task
    }

    /// Cancels an active managed download and restores the prior detected state cleanly.
    public func cancelManagedInstall() {
        activeInstallTask?.cancel()
        activeInstallTask = nil
        if installState.isBusy {
            installState = .notInstalled
            refreshDetection()
        }
    }

    /// Builds ordered candidate archive URLs (mirror first when configured, then official fallback).
    public static func candidateDownloadURLs(
        config: BrowserRuntimeConfigDTO,
        architecture: String
    ) -> [(url: URL, isMirror: Bool)] {
        let version = config.version.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !version.isEmpty else { return [] }
        let archiveRelPath = "\(version)/\(architecture)/chrome-\(architecture).zip"

        var urls: [(URL, Bool)] = []
        if let mirror = config.mirrorBaseURL?.trimmingCharacters(in: .whitespacesAndNewlines),
           !mirror.isEmpty
        {
            let trimmed = mirror.hasSuffix("/") ? String(mirror.dropLast()) : mirror
            if let url = URL(string: "\(trimmed)/\(archiveRelPath)") {
                urls.append((url, true))
            }
        }
        let official = config.officialBaseURL.trimmingCharacters(in: .whitespacesAndNewlines)
        if !official.isEmpty {
            let trimmed = official.hasSuffix("/") ? String(official.dropLast()) : official
            if let url = URL(string: "\(trimmed)/\(archiveRelPath)") {
                urls.append((url, false))
            }
        }
        return urls
    }

    /// Computes lowercase hex SHA-256 of a local file without loading the full archive into RAM.
    public static func sha256Hex(ofFile url: URL) throws -> String {
        let handle = try FileHandle(forReadingFrom: url)
        defer { try? handle.close() }
        var hasher = SHA256()
        while true {
            let chunk = try handle.read(upToCount: 256 * 1024) ?? Data()
            if chunk.isEmpty { break }
            hasher.update(data: chunk)
        }
        return hasher.finalize().map { String(format: "%02x", $0) }.joined()
    }

    // MARK: - Test & Preview Injection

    /// Sets explicit state for deterministic UI preview & snapshot tests.
    public func applyPreviewState(_ state: BrowserRuntimeInstallState, status overrideStatus: BrowserRuntimeStatusSnapshot? = nil) {
        self.installState = state
        if let overrideStatus {
            self.status = overrideStatus
        }
    }

    // MARK: - Internal Download & Install Pipeline

    private func performManagedInstall(expectedSHA256: String?) async {
        defer { activeInstallTask = nil }

        guard let fetcher = configFetcher else {
            installState = .failed(message: "Unable to load component configuration.")
            return
        }

        let config: BrowserRuntimeConfigDTO
        do {
            config = try await fetcher()
        } catch is CancellationError {
            installState = .notInstalled
            refreshDetection()
            return
        } catch {
            installState = .failed(message: error.localizedDescription)
            return
        }

        let arch = probe.currentArchitectureFolder()
        let candidates = Self.candidateDownloadURLs(config: config, architecture: arch)
        guard !candidates.isEmpty else {
            installState = .failed(message: "No download source available.")
            return
        }

        let tempDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-browser-install-\(UUID().uuidString)", isDirectory: true)
        try? FileManager.default.createDirectory(at: tempDir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let archiveFile = tempDir.appendingPathComponent("runtime.zip")
        var downloadSucceeded = false
        var lastError: Error?

        for candidate in candidates {
            if Task.isCancelled {
                installState = .notInstalled
                refreshDetection()
                return
            }
            try? FileManager.default.removeItem(at: archiveFile)
            do {
                try await downloader.downloadArchive(from: candidate.url, destinationFile: archiveFile) { [weak self] progress, down, total in
                    Task { @MainActor [weak self] in
                        guard let self, case .downloading = self.installState else { return }
                        self.installState = .downloading(progress: progress, downloadedBytes: down, totalBytes: total)
                    }
                }
                lastUsedMirror = candidate.isMirror
                downloadSucceeded = true
                break
            } catch is CancellationError {
                installState = .notInstalled
                refreshDetection()
                return
            } catch {
                lastError = error
                continue
            }
        }

        guard downloadSucceeded else {
            installState = .failed(message: lastError?.localizedDescription ?? "Download failed.")
            return
        }

        if Task.isCancelled {
            installState = .notInstalled
            refreshDetection()
            return
        }

        installState = .verifying

        // Verify SHA-256 integrity if expected digest was provided.
        if let expected = expectedSHA256?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased(),
           !expected.isEmpty
        {
            do {
                let actual = try Self.sha256Hex(ofFile: archiveFile)
                guard actual == expected else {
                    installState = .failed(message: "Downloaded package verification failed.")
                    return
                }
            } catch {
                installState = .failed(message: error.localizedDescription)
                return
            }
        }

        let stagingDir = tempDir.appendingPathComponent("extracted", isDirectory: true)
        let targetVersionDir = runtimeRootDirectory.appendingPathComponent(config.version, isDirectory: true)
        let targetArchDir = targetVersionDir.appendingPathComponent(arch, isDirectory: true)

        do {
            try extractor.extractZip(archiveURL: archiveFile, destinationDirectory: stagingDir)
            extractor.stripQuarantine(at: stagingDir)

            let fm = FileManager.default
            try fm.createDirectory(at: targetVersionDir, withIntermediateDirectories: true)
            if fm.fileExists(atPath: targetArchDir.path) {
                try fm.removeItem(at: targetArchDir)
            }
            try fm.moveItem(at: stagingDir, to: targetArchDir)
        } catch is CancellationError {
            installState = .notInstalled
            refreshDetection()
            return
        } catch {
            installState = .failed(message: error.localizedDescription)
            return
        }

        installState = .notInstalled
        refreshDetection()
        if !installState.isReady {
            installState = .failed(message: "Installed browser component could not be verified.")
        }
    }

    private func updateStatus(_ next: BrowserRuntimeStatusSnapshot) {
        let changed = (status != next)
        status = next
        if changed {
            for observer in statusObservers.values {
                observer(next)
            }
        }
    }

    internal func pinInstallStateForTesting(_ state: BrowserRuntimeInstallState) {
        isInstallStatePinnedForTesting = true
        installState = state
    }
}
