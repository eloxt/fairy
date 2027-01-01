import CryptoKit
import Darwin
import FairyCore
import Foundation
import Observation
import os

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
            ("Vivaldi", "Vivaldi.app", "Contents/MacOS/Vivaldi"),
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

        // Prefer highest numeric semver/dotted version folder that contains a valid executable.
        let sortedVersions = versionDirs.sorted { lhs, rhs in
            Self.compareVersionStrings(lhs.lastPathComponent, rhs.lastPathComponent) > 0
        }
        for versionDir in sortedVersions {
            let archDir = versionDir.appendingPathComponent(architecture, isDirectory: true)
            if let execPath = findCfTExecutable(in: archDir) {
                return (versionDir.lastPathComponent, execPath)
            }
        }
        return nil
    }

    public static func compareVersionStrings(_ lhs: String, _ rhs: String) -> Int {
        let lp = lhs.split(separator: ".").map { Int($0) ?? -1 }
        let rp = rhs.split(separator: ".").map { Int($0) ?? -1 }
        let count = max(lp.count, rp.count)
        for idx in 0..<count {
            let lv = idx < lp.count ? lp[idx] : 0
            let rv = idx < rp.count ? rp[idx] : 0
            if lv != rv {
                return lv < rv ? -1 : 1
            }
        }
        if lhs == rhs { return 0 }
        return lhs < rhs ? -1 : 1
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
    public static let defaultMaxArchiveBytes: Int64 = 512 * 1024 * 1024 // 512 MiB

    private let maxArchiveBytes: Int64
    private let dnsResolver: BrowserSSRFGuard.DNSResolver?

    public init(
        maxArchiveBytes: Int64 = URLSessionBrowserRuntimeDownloader.defaultMaxArchiveBytes,
        dnsResolver: BrowserSSRFGuard.DNSResolver? = nil
    ) {
        self.maxArchiveBytes = max(1024, maxArchiveBytes)
        self.dnsResolver = dnsResolver
    }

    public func downloadArchive(
        from url: URL,
        destinationFile: URL,
        onProgress: @escaping @Sendable (_ progress: Double, _ downloadedBytes: Int64, _ totalBytes: Int64) -> Void
    ) async throws {
        guard url.scheme?.lowercased() == "https" else {
            throw NSError(
                domain: "BrowserRuntimeDownloader",
                code: -10,
                userInfo: [NSLocalizedDescriptionKey: "Only HTTPS download sources are permitted."]
            )
        }
        try await BrowserSSRFGuard.validateURLAsync(url, resolveDNS: true, dnsResolver: dnsResolver)

        let config = URLSessionConfiguration.ephemeral
        config.timeoutIntervalForRequest = 30
        config.timeoutIntervalForResource = 1800
        let delegate = DownloadDelegate(
            destinationFile: destinationFile,
            maxBytes: maxArchiveBytes,
            dnsResolver: dnsResolver,
            onProgress: onProgress
        )
        let session = URLSession(configuration: config, delegate: delegate, delegateQueue: nil)
        defer { session.invalidateAndCancel() }

        let task = session.downloadTask(with: url)
        try await withTaskCancellationHandler {
            try await delegate.run(task: task)
        } onCancel: {
            task.cancel()
        }
    }

    private final class DownloadDelegate: NSObject, URLSessionDownloadDelegate, URLSessionTaskDelegate, @unchecked Sendable {
        private struct State {
            var continuation: CheckedContinuation<Void, Error>?
            var completed: Result<Void, Error>?
            var customError: Error?
            var lastReportedAt: Date = .distantPast
        }

        private let destinationFile: URL
        private let maxBytes: Int64
        private let dnsResolver: BrowserSSRFGuard.DNSResolver?
        private let onProgress: @Sendable (Double, Int64, Int64) -> Void
        private let state = OSAllocatedUnfairLock(initialState: State())

        init(
            destinationFile: URL,
            maxBytes: Int64,
            dnsResolver: BrowserSSRFGuard.DNSResolver?,
            onProgress: @escaping @Sendable (Double, Int64, Int64) -> Void
        ) {
            self.destinationFile = destinationFile
            self.maxBytes = maxBytes
            self.dnsResolver = dnsResolver
            self.onProgress = onProgress
        }

        func run(task: URLSessionDownloadTask) async throws {
            try await withCheckedThrowingContinuation { (cont: CheckedContinuation<Void, Error>) in
                let existing: Result<Void, Error>? = state.withLock { s in
                    if let done = s.completed {
                        return done
                    }
                    s.continuation = cont
                    return nil
                }
                if let existing {
                    cont.resume(with: existing)
                } else {
                    task.resume()
                }
            }
        }

        private func finish(with result: Result<Void, Error>) {
            let cont: CheckedContinuation<Void, Error>? = state.withLock { s in
                guard s.completed == nil else { return nil }
                s.completed = result
                let c = s.continuation
                s.continuation = nil
                return c
            }
            cont?.resume(with: result)
        }

        func urlSession(
            _ session: URLSession,
            task: URLSessionTask,
            willPerformHTTPRedirection response: HTTPURLResponse,
            newRequest request: URLRequest,
            completionHandler: @escaping (URLRequest?) -> Void
        ) {
            guard let nextURL = request.url, nextURL.scheme?.lowercased() == "https" else {
                let err = NSError(
                    domain: "BrowserRuntimeDownloader",
                    code: -11,
                    userInfo: [NSLocalizedDescriptionKey: "Blocked non-HTTPS redirect during component download."]
                )
                state.withLock { $0.customError = err }
                completionHandler(nil)
                task.cancel()
                return
            }
            do {
                try BrowserSSRFGuard.validateURL(nextURL, resolveDNS: true, dnsResolver: dnsResolver)
            } catch {
                let err = NSError(
                    domain: "BrowserRuntimeDownloader",
                    code: -13,
                    userInfo: [NSLocalizedDescriptionKey: "Blocked unsafe redirect during component download."]
                )
                state.withLock { $0.customError = err }
                completionHandler(nil)
                task.cancel()
                return
            }
            completionHandler(request)
        }

        func urlSession(
            _ session: URLSession,
            downloadTask: URLSessionDownloadTask,
            didWriteData bytesWritten: Int64,
            totalBytesWritten: Int64,
            totalBytesExpectedToWrite: Int64
        ) {
            if totalBytesWritten > maxBytes || (totalBytesExpectedToWrite > 0 && totalBytesExpectedToWrite > maxBytes) {
                let err = NSError(
                    domain: "BrowserRuntimeDownloader",
                    code: -12,
                    userInfo: [NSLocalizedDescriptionKey: "Component archive exceeded the 512 MB size limit."]
                )
                state.withLock { $0.customError = err }
                downloadTask.cancel()
                return
            }

            let now = Date()
            let shouldReport = state.withLock { s -> Bool in
                if now.timeIntervalSince(s.lastReportedAt) >= 0.15 {
                    s.lastReportedAt = now
                    return true
                }
                return false
            }
            if shouldReport {
                let expected = max(0, totalBytesExpectedToWrite)
                let fraction = expected > 0 ? min(0.99, Double(totalBytesWritten) / Double(expected)) : 0.0
                onProgress(fraction, totalBytesWritten, expected)
            }
        }

        func urlSession(
            _ session: URLSession,
            downloadTask: URLSessionDownloadTask,
            didFinishDownloadingTo location: URL
        ) {
            guard let http = downloadTask.response as? HTTPURLResponse, (200..<300).contains(http.statusCode) else {
                let status = (downloadTask.response as? HTTPURLResponse)?.statusCode ?? -1
                finish(with: .failure(NSError(
                    domain: "BrowserRuntimeDownloader",
                    code: status,
                    userInfo: [NSLocalizedDescriptionKey: "Download failed with HTTP status \(status)."]
                )))
                return
            }
            do {
                let attrs = try FileManager.default.attributesOfItem(atPath: location.path)
                let fileSize = (attrs[.size] as? NSNumber)?.int64Value ?? 0
                if fileSize > maxBytes {
                    finish(with: .failure(NSError(
                        domain: "BrowserRuntimeDownloader",
                        code: -12,
                        userInfo: [NSLocalizedDescriptionKey: "Component archive exceeded the 512 MB size limit."]
                    )))
                    return
                }
                let fm = FileManager.default
                if fm.fileExists(atPath: destinationFile.path) {
                    try fm.removeItem(at: destinationFile)
                }
                try fm.moveItem(at: location, to: destinationFile)
                onProgress(1.0, fileSize, fileSize)
                finish(with: .success(()))
            } catch {
                finish(with: .failure(error))
            }
        }

        func urlSession(_ session: URLSession, task: URLSessionTask, didCompleteWithError error: Error?) {
            if let custom = state.withLock({ $0.customError }) {
                finish(with: .failure(custom))
                return
            }
            if let error {
                if (error as NSError).code == NSURLErrorCancelled {
                    finish(with: .failure(CancellationError()))
                } else {
                    finish(with: .failure(error))
                }
            }
        }
    }
}

public protocol BrowserArchiveExtracting: Sendable {
    func extractZip(archiveURL: URL, destinationDirectory: URL) throws
    func stripQuarantine(at directory: URL)
}

public struct MacBrowserArchiveExtractor: BrowserArchiveExtracting {
    public init() {}

    public func extractZip(archiveURL: URL, destinationDirectory: URL) throws {
        // Pre-validate ZIP central directory against Zip-Slip path traversal and escaping symlinks.
        try BrowserRuntimeManager.validateZipArchiveForExtraction(archiveURL: archiveURL)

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

        // Post-extraction symlink containment audit inside destinationDirectory.
        try BrowserRuntimeManager.verifyExtractedDirectoryContainment(directory: destinationDirectory)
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

    /// Hook invoked before destructive profile/component actions so any live browser process is terminated first.
    public var onBeforeStopBrowser: (@MainActor () async -> Void)?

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
                runtimeInstalled: false,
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

    /// Stops any running browser session before wiping `browser-profile/`.
    public func stopBrowserAndClearSiteData() async throws {
        if let onBeforeStopBrowser {
            await onBeforeStopBrowser()
        }
        try clearSiteData()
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

    /// Stops any running browser session before removing the managed browser component.
    public func stopBrowserAndRemoveManagedRuntime() async throws {
        if let onBeforeStopBrowser {
            await onBeforeStopBrowser()
        }
        try removeManagedRuntime()
    }

    /// Computes total disk usage in bytes under `browser-runtime/` (0 when absent).
    public func managedRuntimeDiskUsageBytes() -> Int64 {
        Self.computeManagedRuntimeDiskUsageBytes(under: appSupportRoot)
    }

    /// Thread-safe background-callable disk usage computation under `<appSupportRoot>/browser-runtime/`.
    public nonisolated static func computeManagedRuntimeDiskUsageBytes(under appSupportRoot: URL) -> Int64 {
        let fm = FileManager.default
        let root = appSupportRoot.appendingPathComponent("browser-runtime", isDirectory: true)
        guard fm.fileExists(atPath: root.path),
              let enumerator = fm.enumerator(
                  at: root,
                  includingPropertiesForKeys: [.isRegularFileKey, .totalFileAllocatedSizeKey, .fileSizeKey],
                  options: []
              )
        else {
            return 0
        }
        var total: Int64 = 0
        for case let fileURL as URL in enumerator {
            guard let values = try? fileURL.resourceValues(
                forKeys: [.isRegularFileKey, .totalFileAllocatedSizeKey, .fileSizeKey]
            ), values.isRegularFile == true else { continue }
            let size = values.totalFileAllocatedSize ?? values.fileSize ?? 0
            total += Int64(size)
        }
        return total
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

    /// Validates dotted numeric version strings (`^[0-9]+(\.[0-9]+){1,3}$`) to prevent path traversal.
    public nonisolated static func isValidVersion(_ raw: String) -> Bool {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty, trimmed.count <= 48 else { return false }
        let parts = trimmed.split(separator: ".", omittingEmptySubsequences: false)
        guard parts.count >= 2, parts.count <= 4 else { return false }
        for part in parts {
            guard !part.isEmpty, part.count <= 10, part.allSatisfy({ $0.isASCII && $0.isNumber }) else {
                return false
            }
        }
        return true
    }

    /// Validates a 64-character lowercase/uppercase ASCII hex SHA-256 digest.
    public nonisolated static func isValidSHA256Hex(_ raw: String?) -> Bool {
        guard let raw else { return false }
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard trimmed.count == 64 else { return false }
        return trimmed.unicodeScalars.allSatisfy { scalar in
            let v = scalar.value
            return (v >= 0x30 && v <= 0x39) || (v >= 0x61 && v <= 0x66) || (v >= 0x41 && v <= 0x46)
        }
    }

    /// Builds ordered candidate HTTPS archive URLs (mirror first when configured, then official fallback).
    public nonisolated static func candidateDownloadURLs(
        config: BrowserRuntimeConfigDTO,
        architecture: String
    ) -> [(url: URL, isMirror: Bool)] {
        let version = config.version.trimmingCharacters(in: .whitespacesAndNewlines)
        guard isValidVersion(version) else { return [] }
        let archiveRelPath = "\(version)/\(architecture)/chrome-\(architecture).zip"

        var urls: [(URL, Bool)] = []
        if let mirror = config.mirrorBaseURL?.trimmingCharacters(in: .whitespacesAndNewlines),
           !mirror.isEmpty
        {
            let trimmed = mirror.hasSuffix("/") ? String(mirror.dropLast()) : mirror
            if let url = URL(string: "\(trimmed)/\(archiveRelPath)"),
               url.scheme?.lowercased() == "https"
            {
                urls.append((url, true))
            }
        }
        let official = config.officialBaseURL.trimmingCharacters(in: .whitespacesAndNewlines)
        if !official.isEmpty {
            let trimmed = official.hasSuffix("/") ? String(official.dropLast()) : official
            if let url = URL(string: "\(trimmed)/\(archiveRelPath)"),
               url.scheme?.lowercased() == "https"
            {
                urls.append((url, false))
            }
        }
        return urls
    }

    /// Validates every entry in a ZIP archive's Central Directory before extraction:
    /// - Rejects absolute paths, backslashes, NUL bytes, and `..` traversal components.
    /// - Rejects any symlink whose target is absolute, compressed, or escapes the staging root.
    public nonisolated static func validateZipArchiveForExtraction(archiveURL: URL) throws {
        let handle = try FileHandle(forReadingFrom: archiveURL)
        defer { try? handle.close() }

        let fileSize = try handle.seekToEnd()
        guard fileSize >= 22 else {
            throw NSError(
                domain: "BrowserArchiveValidator",
                code: -1,
                userInfo: [NSLocalizedDescriptionKey: "Invalid or truncated browser component archive."]
            )
        }

        let searchLen = min(fileSize, UInt64(65_557))
        try handle.seek(toOffset: fileSize - searchLen)
        let tail = try handle.read(upToCount: Int(searchLen)) ?? Data()

        // Locate End of Central Directory record (0x06054b50) scanning backwards.
        var eocdOffsetInTail: Int?
        if tail.count >= 22 {
            var i = tail.count - 22
            while i >= 0 {
                if tail[i] == 0x50 && tail[i + 1] == 0x4B && tail[i + 2] == 0x05 && tail[i + 3] == 0x06 {
                    let commentLen = Int(readUInt16LE(tail, offset: i + 20))
                    if i + 22 + commentLen == tail.count {
                        eocdOffsetInTail = i
                        break
                    }
                }
                i -= 1
            }
        }
        guard let eocdIdx = eocdOffsetInTail else {
            throw NSError(
                domain: "BrowserArchiveValidator",
                code: -2,
                userInfo: [NSLocalizedDescriptionKey: "Unable to locate ZIP central directory."]
            )
        }

        let totalEntries = readUInt16LE(tail, offset: eocdIdx + 10)
        let cdSize32 = readUInt32LE(tail, offset: eocdIdx + 12)
        let cdOffset32 = readUInt32LE(tail, offset: eocdIdx + 16)
        guard totalEntries != 0xFFFF, cdSize32 != 0xFFFF_FFFF, cdOffset32 != 0xFFFF_FFFF else {
            throw NSError(
                domain: "BrowserArchiveValidator",
                code: -12,
                userInfo: [NSLocalizedDescriptionKey: "Unsupported ZIP64 archive format."]
            )
        }
        let cdSize = UInt64(cdSize32)
        let cdOffset = UInt64(cdOffset32)
        guard cdOffset <= fileSize, cdSize <= fileSize - cdOffset, cdSize <= 64 * 1024 * 1024 else {
            throw NSError(
                domain: "BrowserArchiveValidator",
                code: -3,
                userInfo: [NSLocalizedDescriptionKey: "Malformed ZIP central directory bounds."]
            )
        }

        try handle.seek(toOffset: cdOffset)
        let cdData = try handle.read(upToCount: Int(cdSize)) ?? Data()
        guard cdData.count == Int(cdSize) else {
            throw NSError(
                domain: "BrowserArchiveValidator",
                code: -3,
                userInfo: [NSLocalizedDescriptionKey: "Truncated ZIP central directory."]
            )
        }
        var pos = 0
        var entryCount = 0
        while pos + 46 <= cdData.count {
            guard cdData[pos] == 0x50 && cdData[pos + 1] == 0x4B
                && cdData[pos + 2] == 0x01 && cdData[pos + 3] == 0x02
            else {
                throw NSError(
                    domain: "BrowserArchiveValidator",
                    code: -4,
                    userInfo: [NSLocalizedDescriptionKey: "Corrupt ZIP central directory entry."]
                )
            }

            let versionMadeBy = readUInt16LE(cdData, offset: pos + 4)
            let compressionMethod = readUInt16LE(cdData, offset: pos + 10)
            let compressedSize32 = readUInt32LE(cdData, offset: pos + 20)
            let uncompressedSize32 = readUInt32LE(cdData, offset: pos + 24)
            let nameLen = Int(readUInt16LE(cdData, offset: pos + 28))
            let extraLen = Int(readUInt16LE(cdData, offset: pos + 30))
            let commentLen = Int(readUInt16LE(cdData, offset: pos + 32))
            let externalAttr = readUInt32LE(cdData, offset: pos + 38)
            let localHeaderOffset32 = readUInt32LE(cdData, offset: pos + 42)
            guard compressedSize32 != 0xFFFF_FFFF,
                  uncompressedSize32 != 0xFFFF_FFFF,
                  localHeaderOffset32 != 0xFFFF_FFFF
            else {
                throw NSError(
                    domain: "BrowserArchiveValidator",
                    code: -12,
                    userInfo: [NSLocalizedDescriptionKey: "Unsupported ZIP64 entry sentinel."]
                )
            }
            let compressedSize = UInt64(compressedSize32)
            let localHeaderOffset = UInt64(localHeaderOffset32)

            guard pos + 46 + nameLen + extraLen + commentLen <= cdData.count else {
                throw NSError(
                    domain: "BrowserArchiveValidator",
                    code: -5,
                    userInfo: [NSLocalizedDescriptionKey: "Truncated ZIP entry header."]
                )
            }

            let nameSlice = cdData.subdata(in: (pos + 46)..<(pos + 46 + nameLen))
            guard let entryPath = String(data: nameSlice, encoding: .utf8),
                  isSafeArchiveEntryPath(entryPath)
            else {
                throw NSError(
                    domain: "BrowserArchiveValidator",
                    code: -6,
                    userInfo: [NSLocalizedDescriptionKey: "Archive contains an unsafe path entry."]
                )
            }

            // Validate EVERY entry's Local File Header (LFH) and verify exact LFH vs CD filename equality
            // so dual-parser discrepancies (e.g., ditto reading LFH while validator reads CD) cannot bypass path checks.
            guard localHeaderOffset + 30 <= fileSize else {
                throw NSError(
                    domain: "BrowserArchiveValidator",
                    code: -8,
                    userInfo: [NSLocalizedDescriptionKey: "Malformed ZIP local file header offset."]
                )
            }
            try handle.seek(toOffset: localHeaderOffset)
            let localHeader = try handle.read(upToCount: 30) ?? Data()
            guard localHeader.count == 30,
                  localHeader[0] == 0x50 && localHeader[1] == 0x4B
                  && localHeader[2] == 0x03 && localHeader[3] == 0x04
            else {
                throw NSError(
                    domain: "BrowserArchiveValidator",
                    code: -8,
                    userInfo: [NSLocalizedDescriptionKey: "Invalid ZIP local file header signature."]
                )
            }
            let localNameLen = UInt64(readUInt16LE(localHeader, offset: 26))
            let localExtraLen = UInt64(readUInt16LE(localHeader, offset: 28))
            guard localHeaderOffset + 30 + localNameLen <= fileSize else {
                throw NSError(
                    domain: "BrowserArchiveValidator",
                    code: -8,
                    userInfo: [NSLocalizedDescriptionKey: "Truncated ZIP local file header name."]
                )
            }
            let localNameData = try handle.read(upToCount: Int(localNameLen)) ?? Data()
            guard localNameData.count == Int(localNameLen), localNameData == nameSlice else {
                throw NSError(
                    domain: "BrowserArchiveValidator",
                    code: -13,
                    userInfo: [NSLocalizedDescriptionKey: "ZIP local file header filename does not match central directory."]
                )
            }

            // Detect POSIX symlinks for Unix (creator OS == 3), Darwin/macOS (creator OS == 19),
            // and any entry whose external attributes carry S_IFLNK (0o120000).
            let creatorOS = versionMadeBy >> 8
            let unixMode = (externalAttr >> 16) & 0o170000
            if unixMode == 0o120000 || ((creatorOS == 3 || creatorOS == 19) && unixMode == 0o120000) {
                guard compressionMethod == 0, compressedSize <= 4096 else {
                    throw NSError(
                        domain: "BrowserArchiveValidator",
                        code: -7,
                        userInfo: [NSLocalizedDescriptionKey: "Archive contains an unsupported symlink entry."]
                    )
                }
                let payloadOffset = localHeaderOffset + 30 + localNameLen + localExtraLen
                guard payloadOffset + compressedSize <= fileSize else {
                    throw NSError(
                        domain: "BrowserArchiveValidator",
                        code: -8,
                        userInfo: [NSLocalizedDescriptionKey: "Truncated symlink payload."]
                    )
                }
                try handle.seek(toOffset: payloadOffset)
                let targetData = try handle.read(upToCount: Int(compressedSize)) ?? Data()
                guard targetData.count == Int(compressedSize),
                      let linkTarget = String(data: targetData, encoding: .utf8),
                      isSafeRelativeSymlink(entryPath: entryPath, target: linkTarget)
                else {
                    throw NSError(
                        domain: "BrowserArchiveValidator",
                        code: -9,
                        userInfo: [NSLocalizedDescriptionKey: "Archive contains a symlink escaping the extraction root."]
                    )
                }
            }

            entryCount += 1
            pos += 46 + nameLen + extraLen + commentLen
        }

        guard pos == cdData.count else {
            throw NSError(
                domain: "BrowserArchiveValidator",
                code: -5,
                userInfo: [NSLocalizedDescriptionKey: "Trailing malformed bytes in ZIP central directory."]
            )
        }

        guard entryCount > 0 else {
            throw NSError(
                domain: "BrowserArchiveValidator",
                code: -10,
                userInfo: [NSLocalizedDescriptionKey: "Archive contains no entries."]
            )
        }

        guard entryCount == Int(totalEntries) else {
            throw NSError(
                domain: "BrowserArchiveValidator",
                code: -14,
                userInfo: [NSLocalizedDescriptionKey: "ZIP central directory entry count does not match EOCD record."]
            )
        }
    }

    public nonisolated static func isSafeArchiveEntryPath(_ path: String) -> Bool {
        guard !path.isEmpty,
              !path.contains("\0"),
              !path.contains("\\"),
              !path.hasPrefix("/")
        else { return false }
        let components = path.split(separator: "/", omittingEmptySubsequences: false)
        for comp in components {
            if comp == ".." {
                return false
            }
        }
        return true
    }

    public nonisolated static func isSafeRelativeSymlink(entryPath: String, target: String) -> Bool {
        guard !target.isEmpty,
              !target.contains("\0"),
              !target.contains("\\"),
              !target.hasPrefix("/")
        else { return false }
        let virtualRoot = URL(fileURLWithPath: "/__fairy_zip_root__", isDirectory: true)
        let entryParent = virtualRoot.appendingPathComponent(entryPath).deletingLastPathComponent()
        let resolved = entryParent.appendingPathComponent(target).standardizedFileURL.path
        let rootPath = virtualRoot.standardizedFileURL.path
        return resolved == rootPath || resolved.hasPrefix(rootPath + "/")
    }

    public nonisolated static func verifyExtractedDirectoryContainment(directory: URL) throws {
        let fm = FileManager.default
        let canonicalRoot = directory.resolvingSymlinksInPath().standardizedFileURL.path
        let rootPrefix = canonicalRoot.hasSuffix("/") ? canonicalRoot : canonicalRoot + "/"

        guard let enumerator = fm.enumerator(
            at: directory,
            includingPropertiesForKeys: nil,
            options: []
        ) else {
            throw NSError(
                domain: "BrowserArchiveValidator",
                code: -11,
                userInfo: [NSLocalizedDescriptionKey: "Unable to enumerate extracted directory for safety verification."]
            )
        }

        for case let itemURL as URL in enumerator {
            var st = stat()
            guard Darwin.lstat(itemURL.path, &st) == 0 else {
                throw NSError(
                    domain: "BrowserArchiveValidator",
                    code: -11,
                    userInfo: [NSLocalizedDescriptionKey: "Unable to stat extracted archive entry."]
                )
            }
            if (st.st_mode & S_IFMT) == S_IFLNK {
                var buf = [CChar](repeating: 0, count: Int(PATH_MAX) + 1)
                let len = Darwin.readlink(itemURL.path, &buf, Int(PATH_MAX))
                guard len > 0 else {
                    throw NSError(
                        domain: "BrowserArchiveValidator",
                        code: -11,
                        userInfo: [NSLocalizedDescriptionKey: "Extracted archive contains an unreadable symlink."]
                    )
                }
                let linkTarget = String(
                    decoding: buf.prefix(Int(len)).map { UInt8(bitPattern: $0) },
                    as: UTF8.self
                )
                guard !linkTarget.isEmpty,
                      !linkTarget.hasPrefix("/"),
                      !linkTarget.contains("\0")
                else {
                    throw NSError(
                        domain: "BrowserArchiveValidator",
                        code: -11,
                        userInfo: [NSLocalizedDescriptionKey: "Extracted archive contains an absolute or invalid symlink."]
                    )
                }
                let parentResolved = itemURL.deletingLastPathComponent().resolvingSymlinksInPath().standardizedFileURL
                let lexicalTarget = parentResolved.appendingPathComponent(linkTarget).standardizedFileURL.path
                guard lexicalTarget == canonicalRoot || lexicalTarget.hasPrefix(rootPrefix) else {
                    throw NSError(
                        domain: "BrowserArchiveValidator",
                        code: -11,
                        userInfo: [NSLocalizedDescriptionKey: "Extracted archive contains a symlink escaping target directory."]
                    )
                }
                let resolvedPath = itemURL.resolvingSymlinksInPath().standardizedFileURL.path
                guard resolvedPath == canonicalRoot || resolvedPath.hasPrefix(rootPrefix) else {
                    throw NSError(
                        domain: "BrowserArchiveValidator",
                        code: -11,
                        userInfo: [NSLocalizedDescriptionKey: "Extracted archive contains a symlink escaping target directory."]
                    )
                }
            }
        }
    }

    private nonisolated static func readUInt16LE(_ data: Data, offset: Int) -> UInt16 {
        UInt16(data[offset]) | (UInt16(data[offset + 1]) << 8)
    }

    private nonisolated static func readUInt32LE(_ data: Data, offset: Int) -> UInt32 {
        UInt32(data[offset])
            | (UInt32(data[offset + 1]) << 8)
            | (UInt32(data[offset + 2]) << 16)
            | (UInt32(data[offset + 3]) << 24)
    }

    /// Computes lowercase hex SHA-256 of a local file without loading the full archive into RAM.
    public nonisolated static func sha256Hex(ofFile url: URL) throws -> String {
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
            installState = .failed(message: "browser.runtime.error.config_unavailable")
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
            installState = .failed(message: "browser.runtime.error.config_unavailable")
            return
        }

        let arch = probe.currentArchitectureFolder()
        let version = config.version.trimmingCharacters(in: .whitespacesAndNewlines)
        guard Self.isValidVersion(version) else {
            installState = .failed(message: "browser.runtime.error.invalid_version")
            return
        }

        // Fail-closed SHA-256 requirement: must have a valid 64-hex digest BEFORE downloading or unpacking.
        let configSHA256 = (arch == "mac-arm64") ? config.sha256MacArm64 : config.sha256MacX64
        let rawExpected = (expectedSHA256?.trimmingCharacters(in: .whitespacesAndNewlines)).flatMap { $0.isEmpty ? nil : $0 }
            ?? configSHA256?.trimmingCharacters(in: .whitespacesAndNewlines)
        guard Self.isValidSHA256Hex(rawExpected), let verifiedExpectedSHA256 = rawExpected?.lowercased() else {
            installState = .failed(message: "browser.runtime.error.checksum_missing")
            return
        }

        let targetVersionDir = runtimeRootDirectory.appendingPathComponent(version, isDirectory: true)
        let canonicalRoot = runtimeRootDirectory.standardizedFileURL.path
        let rootPrefix = canonicalRoot.hasSuffix("/") ? canonicalRoot : canonicalRoot + "/"
        guard targetVersionDir.standardizedFileURL.path.hasPrefix(rootPrefix) else {
            installState = .failed(message: "browser.runtime.error.invalid_path")
            return
        }

        let candidates = Self.candidateDownloadURLs(config: config, architecture: arch)
        guard !candidates.isEmpty else {
            installState = .failed(message: "browser.runtime.error.no_source")
            return
        }

        let fm = FileManager.default
        try? fm.createDirectory(at: runtimeRootDirectory, withIntermediateDirectories: true)
        let tempDir = runtimeRootDirectory
            .appendingPathComponent(".staging-\(UUID().uuidString)", isDirectory: true)
        try? fm.createDirectory(at: tempDir, withIntermediateDirectories: true)
        defer { try? fm.removeItem(at: tempDir) }

        let archiveFile = tempDir.appendingPathComponent("runtime.zip")
        var downloadSucceeded = false

        for candidate in candidates {
            if Task.isCancelled {
                installState = .notInstalled
                refreshDetection()
                return
            }
            try? fm.removeItem(at: archiveFile)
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
                continue
            }
        }

        guard downloadSucceeded else {
            installState = .failed(message: "browser.runtime.error.download_failed")
            return
        }

        if Task.isCancelled {
            installState = .notInstalled
            refreshDetection()
            return
        }

        installState = .verifying

        // Mandatory fail-closed SHA-256 verification BEFORE quarantine stripping or unpacking.
        do {
            let actual = try Self.sha256Hex(ofFile: archiveFile)
            guard actual == verifiedExpectedSHA256 else {
                installState = .failed(message: "browser.runtime.error.checksum_mismatch")
                return
            }
        } catch {
            installState = .failed(message: "browser.runtime.error.checksum_mismatch")
            return
        }

        let stagingDir = tempDir.appendingPathComponent("extracted", isDirectory: true)
        let targetArchDir = targetVersionDir.appendingPathComponent(arch, isDirectory: true)

        do {
            try extractor.extractZip(archiveURL: archiveFile, destinationDirectory: stagingDir)
            extractor.stripQuarantine(at: stagingDir)

            try fm.createDirectory(at: targetVersionDir, withIntermediateDirectories: true)
            if fm.fileExists(atPath: targetArchDir.path) {
                _ = try fm.replaceItemAt(targetArchDir, withItemAt: stagingDir)
            } else {
                try fm.moveItem(at: stagingDir, to: targetArchDir)
            }
        } catch is CancellationError {
            installState = .notInstalled
            refreshDetection()
            return
        } catch {
            installState = .failed(message: "browser.runtime.error.extract_failed")
            return
        }

        installState = .notInstalled
        refreshDetection()
        if !installState.isReady {
            installState = .failed(message: "browser.runtime.error.verify_failed")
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
