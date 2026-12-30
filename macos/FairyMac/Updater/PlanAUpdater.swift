import CryptoKit
import Foundation
import Observation

// MARK: - Plan A+ Manifest DTOs (aligned with scripts/release-tool/archive.go)

/// Channel-level Plan A+ metadata document (`latest.json`, signed by `latest.json.sig`).
public struct LatestManifest: Codable, Sendable, Equatable {
    public let schemaVersion: Int
    public let channel: String
    public let version: String
    public let minSupportedVersion: String?
    public let releasedAt: String?
    public let releaseNotes: [String]?
    public let downloadPageURL: String?
    public let platforms: [String: LatestPlatformEntry]

    public enum CodingKeys: String, CodingKey {
        case schemaVersion = "schema_version"
        case channel
        case version
        case minSupportedVersion = "min_supported_version"
        case releasedAt = "released_at"
        case releaseNotes = "release_notes"
        case downloadPageURL = "download_page_url"
        case platforms
    }

    public init(
        schemaVersion: Int,
        channel: String,
        version: String,
        minSupportedVersion: String? = nil,
        releasedAt: String? = nil,
        releaseNotes: [String]? = nil,
        downloadPageURL: String? = nil,
        platforms: [String: LatestPlatformEntry]
    ) {
        self.schemaVersion = schemaVersion
        self.channel = channel
        self.version = version
        self.minSupportedVersion = minSupportedVersion
        self.releasedAt = releasedAt
        self.releaseNotes = releaseNotes
        self.downloadPageURL = downloadPageURL
        self.platforms = platforms
    }
}

/// Platform entry inside `latest.json` (`platforms.<target>`).
public struct LatestPlatformEntry: Codable, Sendable, Equatable {
    public let mygoManifestURL: String
    public let installerURL: String?
    public let installerSize: Int64?
    public let installerSHA256: String?
    public let installerSig: String?

    public enum CodingKeys: String, CodingKey {
        case mygoManifestURL = "mygo_manifest_url"
        case installerURL = "installer_url"
        case installerSize = "installer_size"
        case installerSHA256 = "installer_sha256"
        case installerSig = "installer_sig"
    }

    public init(
        mygoManifestURL: String,
        installerURL: String? = nil,
        installerSize: Int64? = nil,
        installerSHA256: String? = nil,
        installerSig: String? = nil
    ) {
        self.mygoManifestURL = mygoManifestURL
        self.installerURL = installerURL
        self.installerSize = installerSize
        self.installerSHA256 = installerSHA256
        self.installerSig = installerSig
    }
}

/// Target-specific update manifest (`update-<target>.json`), matching `MyGoManifest` in `archive.go`.
public struct TargetUpdateManifest: Codable, Sendable, Equatable {
    public let version: String
    public let notes: String?
    public let date: String?
    public let url: String
    public let size: Int64
    public let signature: String
    public let signature2: String?
    public let deltas: [TargetUpdateDelta]?
    public let previous: [TargetUpdateHistoryEntry]?

    public init(
        version: String,
        notes: String? = nil,
        date: String? = nil,
        url: String,
        size: Int64,
        signature: String,
        signature2: String? = nil,
        deltas: [TargetUpdateDelta]? = nil,
        previous: [TargetUpdateHistoryEntry]? = nil
    ) {
        self.version = version
        self.notes = notes
        self.date = date
        self.url = url
        self.size = size
        self.signature = signature
        self.signature2 = signature2
        self.deltas = deltas
        self.previous = previous
    }
}

public struct TargetUpdateDelta: Codable, Sendable, Equatable {
    public let from: String
    public let url: String
    public let size: Int64
    public let signature: String
    public let signature2: String?
}

public struct TargetUpdateHistoryEntry: Codable, Sendable, Equatable {
    public let version: String
    public let url: String
    public let size: Int64
    public let signature: String
    public let signature2: String?
}

// MARK: - SemVer Comparator (anti-downgrade)

/// Strict Semantic Version 2.0.0 value supporting optional leading `"v"` and prerelease precedence.
public struct UpdaterSemVer: Comparable, Sendable, Equatable, Hashable, CustomStringConvertible {
    public enum PrereleaseIdentifier: Comparable, Sendable, Equatable, Hashable {
        case numeric(Int)
        case alphanumeric(String)

        public static func < (lhs: Self, rhs: Self) -> Bool {
            switch (lhs, rhs) {
            case (.numeric(let a), .numeric(let b)):
                return a < b
            case (.numeric, .alphanumeric):
                // SemVer 2.0.0 §11.4.3: numeric identifiers always have lower precedence than non-numeric.
                return true
            case (.alphanumeric, .numeric):
                return false
            case (.alphanumeric(let a), .alphanumeric(let b)):
                return a < b
            }
        }
    }

    public let major: Int
    public let minor: Int
    public let patch: Int
    public let prerelease: [PrereleaseIdentifier]
    public let buildMetadata: String?
    public let normalizedString: String

    public var description: String { normalizedString }

    public init?(_ rawString: String) {
        let trimmed = rawString.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return nil }

        let withoutV = trimmed.hasPrefix("v") ? String(trimmed.dropFirst()) : trimmed
        guard !withoutV.isEmpty else { return nil }

        // Split optional +build metadata.
        let beforeBuild: String
        if let plusIdx = withoutV.firstIndex(of: "+") {
            beforeBuild = String(withoutV[..<plusIdx])
            let meta = String(withoutV[withoutV.index(after: plusIdx)...])
            guard !meta.isEmpty, Self.isValidIdentifierSet(meta) else { return nil }
            self.buildMetadata = meta
        } else {
            beforeBuild = withoutV
            self.buildMetadata = nil
        }

        // Split optional -prerelease.
        let corePart: String
        let prereleasePart: String?
        if let hyphenIdx = beforeBuild.firstIndex(of: "-") {
            corePart = String(beforeBuild[..<hyphenIdx])
            let pre = String(beforeBuild[beforeBuild.index(after: hyphenIdx)...])
            guard !pre.isEmpty else { return nil }
            prereleasePart = pre
        } else {
            corePart = beforeBuild
            prereleasePart = nil
        }

        let corePieces = corePart.split(separator: ".", omittingEmptySubsequences: false)
        guard corePieces.count == 3 else { return nil }

        guard let maj = Self.parseCoreNumber(corePieces[0]),
              let min = Self.parseCoreNumber(corePieces[1]),
              let pat = Self.parseCoreNumber(corePieces[2]) else {
            return nil
        }

        var parsedPre = [PrereleaseIdentifier]()
        if let pre = prereleasePart {
            let ids = pre.split(separator: ".", omittingEmptySubsequences: false)
            for idSub in ids {
                let id = String(idSub)
                guard !id.isEmpty, Self.isValidIdentifier(id) else { return nil }
                if id.allSatisfy(\.isASCII) && id.allSatisfy(\.isNumber) {
                    if id.count > 1 && id.hasPrefix("0") {
                        return nil
                    }
                    guard let value = Int(id) else { return nil }
                    parsedPre.append(.numeric(value))
                } else {
                    parsedPre.append(.alphanumeric(id))
                }
            }
        }

        self.major = maj
        self.minor = min
        self.patch = pat
        self.prerelease = parsedPre
        self.normalizedString = withoutV
    }

    public static func == (lhs: Self, rhs: Self) -> Bool {
        lhs.major == rhs.major &&
            lhs.minor == rhs.minor &&
            lhs.patch == rhs.patch &&
            lhs.prerelease == rhs.prerelease
    }

    public func hash(into hasher: inout Hasher) {
        hasher.combine(major)
        hasher.combine(minor)
        hasher.combine(patch)
        hasher.combine(prerelease)
    }

    public static func < (lhs: Self, rhs: Self) -> Bool {
        if lhs.major != rhs.major { return lhs.major < rhs.major }
        if lhs.minor != rhs.minor { return lhs.minor < rhs.minor }
        if lhs.patch != rhs.patch { return lhs.patch < rhs.patch }

        switch (lhs.prerelease.isEmpty, rhs.prerelease.isEmpty) {
        case (true, true):
            return false
        case (false, true):
            return true
        case (true, false):
            return false
        case (false, false):
            for (a, b) in zip(lhs.prerelease, rhs.prerelease) {
                if a != b { return a < b }
            }
            return lhs.prerelease.count < rhs.prerelease.count
        }
    }

    private static func parseCoreNumber(_ sub: Substring) -> Int? {
        guard !sub.isEmpty, sub.allSatisfy({ $0.isASCII && $0.isNumber }) else { return nil }
        if sub.count > 1 && sub.hasPrefix("0") {
            return nil
        }
        return Int(sub)
    }

    private static func isValidIdentifier(_ id: String) -> Bool {
        id.allSatisfy { ch in
            ch.isASCII && (ch.isLetter || ch.isNumber || ch == "-")
        }
    }

    private static func isValidIdentifierSet(_ str: String) -> Bool {
        let parts = str.split(separator: ".", omittingEmptySubsequences: false)
        return !parts.isEmpty && parts.allSatisfy { !$0.isEmpty && isValidIdentifier(String($0)) }
    }
}

// MARK: - Configuration & State Models

/// Configuration injected from `Bundle.main.infoDictionary` or overridden in tests / canary builds.
public struct UpdaterConfiguration: Sendable, Equatable {
    public let feedBaseURL: String
    public let channel: String
    public let ed25519PublicKey: String
    public let currentVersion: String
    public let platformTarget: String
    public let allowLoopbackHTTP: Bool

    public init(
        feedBaseURL: String,
        channel: String,
        ed25519PublicKey: String,
        currentVersion: String,
        platformTarget: String = UpdaterConfiguration.currentPlatformTarget,
        allowLoopbackHTTP: Bool = false
    ) {
        self.feedBaseURL = feedBaseURL.trimmingCharacters(in: .whitespacesAndNewlines)
        self.channel = channel.trimmingCharacters(in: .whitespacesAndNewlines)
        self.ed25519PublicKey = ed25519PublicKey.trimmingCharacters(in: .whitespacesAndNewlines)
        self.currentVersion = currentVersion.trimmingCharacters(in: .whitespacesAndNewlines)
        self.platformTarget = platformTarget.trimmingCharacters(in: .whitespacesAndNewlines)
        self.allowLoopbackHTTP = allowLoopbackHTTP
    }

    /// Reads update configuration from `bundle.infoDictionary`.
    /// Checks `FAIRY_UPDATE_*` keys first and falls back to `UPDATE_*` keys mapped in `Info.plist`.
    public static func fromBundle(
        _ bundle: Bundle = .main,
        platformTarget: String = currentPlatformTarget,
        allowLoopbackHTTP: Bool = false
    ) -> UpdaterConfiguration {
        let info = bundle.infoDictionary ?? [:]

        func readKey(_ primary: String, fallback: String) -> String {
            if let v = info[primary] as? String {
                let trimmed = v.trimmingCharacters(in: .whitespacesAndNewlines)
                if !trimmed.isEmpty { return trimmed }
            }
            if let v = info[fallback] as? String {
                return v.trimmingCharacters(in: .whitespacesAndNewlines)
            }
            return ""
        }

        let feedBaseURL = readKey("FAIRY_UPDATE_FEED_BASE_URL", fallback: "UPDATE_FEED_BASE_URL")
        let channelRaw = readKey("FAIRY_UPDATE_CHANNEL", fallback: "UPDATE_CHANNEL")
        let channel = channelRaw.isEmpty ? "stable" : channelRaw
        let pubKey = readKey("FAIRY_UPDATE_ED25519_PUBKEY", fallback: "UPDATE_ED25519_PUBKEY")
        let version = (info["CFBundleShortVersionString"] as? String)?
            .trimmingCharacters(in: .whitespacesAndNewlines) ?? "0.0.0"

        return UpdaterConfiguration(
            feedBaseURL: feedBaseURL,
            channel: channel,
            ed25519PublicKey: pubKey,
            currentVersion: version,
            platformTarget: platformTarget,
            allowLoopbackHTTP: allowLoopbackHTTP
        )
    }

    public var isConfigured: Bool {
        !feedBaseURL.isEmpty && !channel.isEmpty && !ed25519PublicKey.isEmpty
    }

    public static var currentPlatformTarget: String {
        #if arch(arm64)
        return "darwin-arm64"
        #elseif arch(x86_64)
        return "darwin-amd64"
        #else
        return "darwin-arm64"
        #endif
    }
}

/// Metadata for an available update discovered from a verified `latest.json` and `update-<target>.json`.
public struct UpdateRelease: Sendable, Equatable {
    public let version: String
    public let channel: String
    public let target: String
    public let releasedAt: String?
    public let releaseNotes: [String]
    public let mandatory: Bool
    public let downloadPageURL: String?
    public let manifest: LatestManifest
    public let platformEntry: LatestPlatformEntry
    public let targetManifest: TargetUpdateManifest?

    public init(
        version: String,
        channel: String,
        target: String,
        releasedAt: String?,
        releaseNotes: [String],
        mandatory: Bool,
        downloadPageURL: String?,
        manifest: LatestManifest,
        platformEntry: LatestPlatformEntry,
        targetManifest: TargetUpdateManifest?
    ) {
        self.version = version
        self.channel = channel
        self.target = target
        self.releasedAt = releasedAt
        self.releaseNotes = releaseNotes
        self.mandatory = mandatory
        self.downloadPageURL = downloadPageURL
        self.manifest = manifest
        self.platformEntry = platformEntry
        self.targetManifest = targetManifest
    }
}

/// Downloaded and cryptographically verified update archive staged on the same volume as the app.
public struct PreparedUpdate: Sendable, Equatable {
    public let version: String
    public let target: String
    public let archiveURL: URL
    public let sha256Hex: String
    public let stagingDirectoryURL: URL
    public let candidateBundle: VerifiedCandidateBundle?

    public init(
        version: String,
        target: String,
        archiveURL: URL,
        sha256Hex: String,
        stagingDirectoryURL: URL,
        candidateBundle: VerifiedCandidateBundle? = nil
    ) {
        self.version = version
        self.target = target
        self.archiveURL = archiveURL
        self.sha256Hex = sha256Hex
        self.stagingDirectoryURL = stagingDirectoryURL
        self.candidateBundle = candidateBundle
    }
}

/// Verified `.dmg` manual installer metadata produced when running on a read-only or translocated volume.
public struct DMGInstallerInfo: Sendable, Equatable {
    public let version: String
    public let target: String
    public let dmgURL: URL
    public let sha256Hex: String
    public let reason: ReadOnlyInstallReason

    public init(
        version: String,
        target: String,
        dmgURL: URL,
        sha256Hex: String,
        reason: ReadOnlyInstallReason
    ) {
        self.version = version
        self.target = target
        self.dmgURL = dmgURL
        self.sha256Hex = sha256Hex
        self.reason = reason
    }
}

/// Structured error surface for `PlanAUpdater`.
public enum UpdaterError: Error, LocalizedError, Sendable, Equatable {
    case notConfigured
    case operationInProgress
    case cancelled
    case invalidChannel(String)
    case invalidFeedURL(String)
    case insecureURLRejected(String)
    case insecureRedirectDowngrade(from: String, to: String)
    case tooManyRedirects(limit: Int)
    case invalidHTTPResponse
    case networkError(detail: String)
    case httpStatusError(statusCode: Int, url: String)
    case responseTooLarge(limitBytes: Int64)
    case invalidArtifactSize(Int64)
    case invalidManifestFormat(detail: String)
    case unsupportedSchemaVersion(Int)
    case channelMismatch(expected: String, actual: String)
    case invalidVersion(String)
    case platformNotFound(String)
    case manifestVersionMismatch(latest: String, target: String)
    case downgradeRejected(current: String, target: String)
    case verificationFailed(UpdaterVerificationError)
    case missingArchiveSignature2
    case downloadedSizeMismatch(expected: Int64, actual: Int64)
    case sha256Mismatch(expected: String, actual: String)
    case manualInstallerMetadataMissing
    case installerError(AppBundleInstallerError)
    case fileIOError(detail: String)

    public var errorDescription: String? {
        switch self {
        case .notConfigured:
            return "Update feed is not configured."
        case .operationInProgress:
            return "Another update operation is already in progress."
        case .cancelled:
            return "Update operation was cancelled."
        case .invalidChannel(let channel):
            return "Invalid update channel name: \(channel)"
        case .invalidFeedURL(let url):
            return "Invalid update URL: \(url)"
        case .insecureURLRejected(let url):
            return "Disallowed non-HTTPS update URL: \(url)"
        case .insecureRedirectDowngrade(let from, let to):
            return "Blocked HTTPS downgrade redirect from \(from) to \(to)."
        case .tooManyRedirects(let limit):
            return "Update request exceeded maximum redirect limit of \(limit)."
        case .invalidHTTPResponse:
            return "Received non-HTTP response for update request."
        case .networkError(let detail):
            return "Update network request failed: \(detail)"
        case .httpStatusError(let statusCode, let url):
            return "Unexpected HTTP \(statusCode) from \(url)"
        case .responseTooLarge(let limitBytes):
            return "Update response exceeded size limit of \(limitBytes) bytes."
        case .invalidArtifactSize(let size):
            return "Invalid expected artifact size in manifest: \(size)"
        case .invalidManifestFormat(let detail):
            return "Failed to decode update manifest: \(detail)"
        case .unsupportedSchemaVersion(let version):
            return "Unsupported latest manifest schema_version: \(version)"
        case .channelMismatch(let expected, let actual):
            return "Update channel mismatch: expected \(expected), got \(actual)."
        case .invalidVersion(let version):
            return "Invalid semantic version string: \(version)"
        case .platformNotFound(let target):
            return "Target platform \(target) not found in latest.json."
        case .manifestVersionMismatch(let latest, let target):
            return "Target manifest version \(target) does not match latest.json version \(latest)."
        case .downgradeRejected(let current, let target):
            return "Update downgrade rejected: target \(target) is not newer than current \(current)."
        case .verificationFailed(let err):
            return err.localizedDescription
        case .missingArchiveSignature2:
            return "Target manifest is missing required Domain 5 signature2."
        case .downloadedSizeMismatch(let expected, let actual):
            return "Downloaded artifact size mismatch: expected \(expected) bytes, got \(actual)."
        case .sha256Mismatch(let expected, let actual):
            return "Downloaded artifact SHA-256 mismatch: expected \(expected), got \(actual)."
        case .manualInstallerMetadataMissing:
            return "Read-only environment requires installer_url, installer_size, installer_sha256, and installer_sig."
        case .installerError(let err):
            return err.localizedDescription
        case .fileIOError(let detail):
            return "Local file I/O error during update: \(detail)"
        }
    }
}

/// Observable state machine driving FairyMac's Plan A+ self-updater.
public enum UpdaterState: Sendable, Equatable {
    case idle
    case checking
    case upToDate(currentVersion: String)
    case available(UpdateRelease)
    case downloading(progress: Double)
    case verifying
    case readyToInstall(PreparedUpdate)
    case requiresManualInstaller(DMGInstallerInfo)
    case installing
    case failed(UpdaterError)

    public var isBusy: Bool {
        switch self {
        case .checking, .downloading, .verifying, .installing:
            return true
        case .idle, .upToDate, .available, .readyToInstall, .requiresManualInstaller, .failed:
            return false
        }
    }
}

// MARK: - PlanAUpdater State Machine

@MainActor
@Observable
public final class PlanAUpdater {
    public static let latestManifestMaxBytes: Int64 = 1 * 1024 * 1024
    public static let latestSigMaxBytes: Int64 = 4 * 1024
    public static let targetManifestMaxBytes: Int64 = 1 * 1024 * 1024
    public static let artifactMaxBytes: Int64 = 512 * 1024 * 1024
    public static let maxRedirects = 10

    public private(set) var state: UpdaterState = .idle

    public let configuration: UpdaterConfiguration
    public let installer: AppBundleInstaller
    public let appBundleURL: URL
    public let manualDownloadDirectoryURL: URL

    private let urlSessionConfiguration: URLSessionConfiguration
    private let nowProvider: @Sendable () -> Date

    /// Monotonically increasing operation token preventing stale async callbacks from overwriting state.
    private var activeOperationID: UInt64 = 0
    private var isOperationActive: Bool = false
    private var activeCancelAction: (@Sendable () -> Void)?

    public init(
        configuration: UpdaterConfiguration = .fromBundle(),
        installer: AppBundleInstaller = AppBundleInstaller(),
        appBundleURL: URL = Bundle.main.bundleURL,
        manualDownloadDirectoryURL: URL? = nil,
        urlSessionConfiguration: URLSessionConfiguration = PlanAUpdater.defaultSessionConfiguration(),
        nowProvider: @escaping @Sendable () -> Date = { Date() }
    ) {
        self.configuration = configuration
        self.installer = installer
        self.appBundleURL = appBundleURL
        if let providedDir = manualDownloadDirectoryURL {
            self.manualDownloadDirectoryURL = providedDir
        } else if let downloads = FileManager.default.urls(for: .downloadsDirectory, in: .userDomainMask).first {
            self.manualDownloadDirectoryURL = downloads
        } else {
            self.manualDownloadDirectoryURL = FileManager.default.temporaryDirectory
        }
        self.urlSessionConfiguration = urlSessionConfiguration
        self.nowProvider = nowProvider
    }

    public static func defaultSessionConfiguration() -> URLSessionConfiguration {
        let cfg = URLSessionConfiguration.ephemeral
        cfg.requestCachePolicy = .reloadIgnoringLocalAndRemoteCacheData
        cfg.urlCache = nil
        cfg.timeoutIntervalForRequest = 30
        cfg.timeoutIntervalForResource = 15 * 60
        return cfg
    }

    // MARK: - Public Operations

    /// Cancels any active check/download operation immediately and resets state to `.idle`.
    public func cancel() {
        activeOperationID &+= 1
        let cancelAction = activeCancelAction
        activeCancelAction = nil
        isOperationActive = false
        cancelAction?()
        state = .idle
    }

    /// Removes stale `.Fairy.update-*` and `.Fairy.backup-*.app` directories older than 24h next to `appBundleURL`.
    @discardableResult
    public func cleanupStaleStagingDirectories() -> Int {
        AppBundleInstaller.cleanupStaleStagingDirectories(
            in: appBundleURL.deletingLastPathComponent(),
            olderThan: AppBundleInstaller.staleDirectoryMaxAge,
            now: nowProvider()
        )
    }

    /// Checks the Plan A+ feed (`latest.json`, `latest.json.sig`, and `update-<target>.json`),
    /// verifies Domain 1 Ed25519 signature before parsing JSON, enforces SemVer anti-downgrade,
    /// and updates `state`. Rejects concurrent re-entry with `.operationInProgress`.
    @discardableResult
    public func checkForUpdates() async throws -> UpdaterState {
        guard !isOperationActive && !state.isBusy else {
            throw UpdaterError.operationInProgress
        }
        guard configuration.isConfigured else {
            let err = UpdaterError.notConfigured
            state = .failed(err)
            throw err
        }

        let opID = beginOperation(initialState: .checking)
        defer { finishOperationIfCurrent(opID) }

        do {
            try Self.validateChannel(configuration.channel)
            let verifier = try makeVerifier()
            let baseURL = try Self.validateURL(
                configuration.feedBaseURL,
                allowLoopbackHTTP: configuration.allowLoopbackHTTP
            )

            guard let currentSemVer = UpdaterSemVer(configuration.currentVersion) else {
                throw UpdaterError.invalidVersion(configuration.currentVersion)
            }

            let trimmedBase = baseURL.absoluteString.trimmingCharacters(in: CharacterSet(charactersIn: "/"))
            let latestURL = try Self.validateURL(
                "\(trimmedBase)/\(configuration.channel)/latest.json",
                allowLoopbackHTTP: configuration.allowLoopbackHTTP
            )
            let latestSigURL = try Self.validateURL(
                "\(trimmedBase)/\(configuration.channel)/latest.json.sig",
                allowLoopbackHTTP: configuration.allowLoopbackHTTP
            )

            let rawLatestJSON = try await fetchBoundedData(
                from: latestURL,
                maxBytes: Self.latestManifestMaxBytes,
                cacheBust: true,
                opID: opID
            )
            try ensureCurrentOperation(opID)

            let rawLatestSig = try await fetchBoundedData(
                from: latestSigURL,
                maxBytes: Self.latestSigMaxBytes,
                cacheBust: true,
                opID: opID
            )
            try ensureCurrentOperation(opID)

            guard let sigText = String(data: rawLatestSig, encoding: .utf8) else {
                throw UpdaterError.verificationFailed(.invalidSignatureFormat)
            }

            // Verify Domain 1 signature strictly BEFORE parsing latest.json.
            do {
                try verifier.verifyLatestManifest(rawJSON: rawLatestJSON, signature: sigText)
            } catch let vErr as UpdaterVerificationError {
                throw UpdaterError.verificationFailed(vErr)
            }

            let latestManifest: LatestManifest
            do {
                latestManifest = try JSONDecoder().decode(LatestManifest.self, from: rawLatestJSON)
            } catch {
                throw UpdaterError.invalidManifestFormat(detail: error.localizedDescription)
            }

            guard latestManifest.schemaVersion == 1 else {
                throw UpdaterError.unsupportedSchemaVersion(latestManifest.schemaVersion)
            }
            let manifestChannel = latestManifest.channel.trimmingCharacters(in: .whitespacesAndNewlines)
            try Self.validateChannel(manifestChannel)
            guard manifestChannel == configuration.channel else {
                throw UpdaterError.channelMismatch(
                    expected: configuration.channel,
                    actual: latestManifest.channel
                )
            }
            guard let latestSemVer = UpdaterSemVer(latestManifest.version) else {
                throw UpdaterError.invalidVersion(latestManifest.version)
            }

            // Anti-downgrade guard: reject latest < current; report upToDate when latest == current.
            if latestSemVer < currentSemVer {
                throw UpdaterError.downgradeRejected(
                    current: currentSemVer.normalizedString,
                    target: latestSemVer.normalizedString
                )
            }
            if latestSemVer == currentSemVer {
                try transitionState(.upToDate(currentVersion: currentSemVer.normalizedString), opID: opID)
                return state
            }

            var mandatory = false
            if let minStr = latestManifest.minSupportedVersion?.trimmingCharacters(in: .whitespacesAndNewlines),
               !minStr.isEmpty {
                guard let minSemVer = UpdaterSemVer(minStr) else {
                    throw UpdaterError.invalidVersion(minStr)
                }
                if currentSemVer < minSemVer {
                    mandatory = true
                }
            }

            if let dp = latestManifest.downloadPageURL?.trimmingCharacters(in: .whitespacesAndNewlines),
               !dp.isEmpty {
                _ = try Self.validateURL(dp, allowLoopbackHTTP: configuration.allowLoopbackHTTP)
            }

            guard let platformEntry = latestManifest.platforms[configuration.platformTarget] else {
                throw UpdaterError.platformNotFound(configuration.platformTarget)
            }

            let targetManifestURL = try Self.validateURL(
                platformEntry.mygoManifestURL,
                allowLoopbackHTTP: configuration.allowLoopbackHTTP
            )
            if let instURL = platformEntry.installerURL?.trimmingCharacters(in: .whitespacesAndNewlines),
               !instURL.isEmpty {
                _ = try Self.validateURL(instURL, allowLoopbackHTTP: configuration.allowLoopbackHTTP)
            }

            // Fetch target manifest (update-<target>.json) and enforce CDN refresh version consistency.
            let rawTargetManifest = try await fetchBoundedData(
                from: targetManifestURL,
                maxBytes: Self.targetManifestMaxBytes,
                cacheBust: true,
                opID: opID
            )
            try ensureCurrentOperation(opID)

            let targetManifest: TargetUpdateManifest
            do {
                targetManifest = try JSONDecoder().decode(TargetUpdateManifest.self, from: rawTargetManifest)
            } catch {
                throw UpdaterError.invalidManifestFormat(detail: error.localizedDescription)
            }

            guard let targetSemVer = UpdaterSemVer(targetManifest.version) else {
                throw UpdaterError.invalidVersion(targetManifest.version)
            }
            guard targetSemVer == latestSemVer else {
                throw UpdaterError.manifestVersionMismatch(
                    latest: latestSemVer.normalizedString,
                    target: targetSemVer.normalizedString
                )
            }
            guard targetSemVer > currentSemVer else {
                throw UpdaterError.downgradeRejected(
                    current: currentSemVer.normalizedString,
                    target: targetSemVer.normalizedString
                )
            }
            _ = try Self.validateURL(
                targetManifest.url,
                allowLoopbackHTTP: configuration.allowLoopbackHTTP
            )

            let release = UpdateRelease(
                version: latestSemVer.normalizedString,
                channel: configuration.channel,
                target: configuration.platformTarget,
                releasedAt: latestManifest.releasedAt,
                releaseNotes: latestManifest.releaseNotes ?? [],
                mandatory: mandatory,
                downloadPageURL: latestManifest.downloadPageURL,
                manifest: latestManifest,
                platformEntry: platformEntry,
                targetManifest: targetManifest
            )
            try transitionState(.available(release), opID: opID)
            return state
        } catch {
            throw handleFailure(error, opID: opID)
        }
    }

    /// Downloads and cryptographically verifies `release`.
    /// Rejects concurrent re-entry with `.operationInProgress`.
    /// Cleans up any staged directory on every error/cancellation path via `defer`.
    @discardableResult
    public func downloadAndVerify(
        release: UpdateRelease,
        verifyBundleImmediately: Bool = false
    ) async throws -> UpdaterState {
        guard !isOperationActive && !state.isBusy else {
            throw UpdaterError.operationInProgress
        }

        let opID = beginOperation(initialState: .downloading(progress: 0.0))
        defer { finishOperationIfCurrent(opID) }

        do {
            let verifier = try makeVerifier()
            guard let currentSemVer = UpdaterSemVer(configuration.currentVersion) else {
                throw UpdaterError.invalidVersion(configuration.currentVersion)
            }
            guard let targetSemVer = UpdaterSemVer(release.version) else {
                throw UpdaterError.invalidVersion(release.version)
            }
            guard targetSemVer > currentSemVer else {
                throw UpdaterError.downgradeRejected(
                    current: currentSemVer.normalizedString,
                    target: targetSemVer.normalizedString
                )
            }

            let envStatus = installer.probeEnvironment(for: appBundleURL)
            if case .readOnly(let reason) = envStatus {
                return try await downloadAndVerifyManualInstaller(
                    release: release,
                    reason: reason,
                    verifier: verifier,
                    opID: opID
                )
            }

            guard let targetManifest = release.targetManifest else {
                throw UpdaterError.invalidManifestFormat(detail: "Missing update-<target>.json metadata.")
            }
            guard let sig2 = targetManifest.signature2?.trimmingCharacters(in: .whitespacesAndNewlines),
                  !sig2.isEmpty else {
                throw UpdaterError.missingArchiveSignature2
            }
            guard targetManifest.size > 0 && targetManifest.size <= Self.artifactMaxBytes else {
                throw UpdaterError.invalidArtifactSize(targetManifest.size)
            }

            let archiveDownloadURL = try Self.validateURL(
                targetManifest.url,
                allowLoopbackHTTP: configuration.allowLoopbackHTTP
            )

            let stagingDir = try installer.createSameVolumeStagingDirectory(
                nextTo: appBundleURL,
                now: nowProvider()
            )
            var shouldKeepStagingDir = false
            defer {
                if !shouldKeepStagingDir {
                    try? FileManager.default.removeItem(at: stagingDir)
                }
            }

            let fileName = Self.safeFilename(
                from: archiveDownloadURL,
                fallback: "Fairy-\(release.version)-\(release.target).tar.gz"
            )
            let stagedArchiveURL = stagingDir.appendingPathComponent(fileName, isDirectory: false)

            try transitionState(.downloading(progress: 0.0), opID: opID)
            let tightMaxBytes = min(targetManifest.size, Self.artifactMaxBytes)
            let downloadResult = try await streamDownloadToDisk(
                from: archiveDownloadURL,
                destinationURL: stagedArchiveURL,
                expectedBytes: targetManifest.size,
                maxBytes: tightMaxBytes,
                opID: opID
            )
            try ensureCurrentOperation(opID)

            try transitionState(.verifying, opID: opID)
            guard downloadResult.bytesWritten == targetManifest.size else {
                throw UpdaterError.downloadedSizeMismatch(
                    expected: targetManifest.size,
                    actual: downloadResult.bytesWritten
                )
            }

            do {
                try verifier.verifyArchiveV2(
                    kind: "archive",
                    target: release.target,
                    version: targetManifest.version,
                    from: "",
                    sha256Digest32: downloadResult.sha256Digest,
                    signature: sig2
                )

                let trimmedSig1 = targetManifest.signature.trimmingCharacters(in: .whitespacesAndNewlines)
                if !trimmedSig1.isEmpty {
                    try verifier.verifyLegacyArchiveV1(
                        sha256Digest32: downloadResult.sha256Digest,
                        signature: trimmedSig1
                    )
                }
            } catch let vErr as UpdaterVerificationError {
                throw UpdaterError.verificationFailed(vErr)
            }

            try ensureCurrentOperation(opID)
            var verifiedCandidate: VerifiedCandidateBundle?
            if verifyBundleImmediately {
                let capturedInstaller = installer
                let capturedArchiveURL = stagedArchiveURL
                let capturedAppURL = appBundleURL
                let capturedVersion = release.version
                let capturedStagingDir = stagingDir
                verifiedCandidate = try await Task.detached(priority: .userInitiated) {
                    try capturedInstaller.prepareAndVerifyCandidate(
                        archiveURL: capturedArchiveURL,
                        currentAppURL: capturedAppURL,
                        expectedVersion: capturedVersion,
                        stagingDirectoryURL: capturedStagingDir
                    )
                }.value
            }

            try ensureCurrentOperation(opID)
            let prepared = PreparedUpdate(
                version: release.version,
                target: release.target,
                archiveURL: stagedArchiveURL,
                sha256Hex: downloadResult.sha256Hex,
                stagingDirectoryURL: stagingDir,
                candidateBundle: verifiedCandidate
            )
            try transitionState(.readyToInstall(prepared), opID: opID)
            shouldKeepStagingDir = true
            return state
        } catch {
            throw handleFailure(error, opID: opID)
        }
    }

    /// Extracts (if not already extracted), verifies triple bundle gates, and launches the detached
    /// `setsid` atomic replacement helper.
    @discardableResult
    public func installPreparedUpdate(
        _ prepared: PreparedUpdate,
        oldPID: Int32 = ProcessInfo.processInfo.processIdentifier,
        skipRelaunch: Bool = false,
        relaunchExecutablePath: String = "/usr/bin/open",
        statusFileURL: URL? = nil
    ) throws -> pid_t {
        guard !isOperationActive && !state.isBusy else {
            throw UpdaterError.operationInProgress
        }

        let opID = beginOperation(initialState: .installing)
        defer { finishOperationIfCurrent(opID) }

        do {
            let candidate: VerifiedCandidateBundle
            if let alreadyVerified = prepared.candidateBundle {
                candidate = alreadyVerified
            } else {
                candidate = try installer.prepareAndVerifyCandidate(
                    archiveURL: prepared.archiveURL,
                    currentAppURL: appBundleURL,
                    expectedVersion: prepared.version,
                    stagingDirectoryURL: prepared.stagingDirectoryURL
                )
            }

            let plan = installer.makeReplacementPlan(
                verifiedCandidate: candidate,
                currentAppURL: appBundleURL,
                oldPID: oldPID,
                skipRelaunch: skipRelaunch,
                relaunchExecutablePath: relaunchExecutablePath,
                statusFileURL: statusFileURL
            )
            return try installer.launchDetachedReplacement(plan)
        } catch {
            throw handleFailure(error, opID: opID)
        }
    }

    /// Opens a verified `.dmg` manual installer using the configured opener (`NSWorkspace.shared.open`).
    public func openManualInstaller(_ info: DMGInstallerInfo) throws {
        do {
            try installer.openManualInstaller(at: info.dmgURL)
        } catch let installerError as AppBundleInstallerError {
            let wrapped = UpdaterError.installerError(installerError)
            state = .failed(wrapped)
            throw wrapped
        }
    }

    // MARK: - Operation Concurrency Guard Helpers

    private func beginOperation(initialState: UpdaterState) -> UInt64 {
        activeOperationID &+= 1
        let opID = activeOperationID
        isOperationActive = true
        activeCancelAction = nil
        state = initialState
        return opID
    }

    private func finishOperationIfCurrent(_ opID: UInt64) {
        if activeOperationID == opID {
            isOperationActive = false
            activeCancelAction = nil
        }
    }

    private func ensureCurrentOperation(_ opID: UInt64) throws {
        if Task.isCancelled || activeOperationID != opID {
            throw UpdaterError.cancelled
        }
    }

    private func transitionState(_ next: UpdaterState, opID: UInt64) throws {
        try ensureCurrentOperation(opID)
        state = next
    }

    private func handleFailure(_ error: Error, opID: UInt64) -> UpdaterError {
        let mapped: UpdaterError
        if error is CancellationError {
            mapped = .cancelled
        } else if let updaterErr = error as? UpdaterError {
            mapped = updaterErr
        } else if let installerErr = error as? AppBundleInstallerError {
            mapped = .installerError(installerErr)
        } else if let verifyErr = error as? UpdaterVerificationError {
            mapped = .verificationFailed(verifyErr)
        } else {
            mapped = .networkError(detail: error.localizedDescription)
        }

        if activeOperationID == opID {
            if mapped == .cancelled {
                state = .idle
            } else {
                state = .failed(mapped)
            }
        }
        return mapped
    }

    // MARK: - Private Read-Only DMG Fallback

    private func downloadAndVerifyManualInstaller(
        release: UpdateRelease,
        reason: ReadOnlyInstallReason,
        verifier: Ed25519Verifier,
        opID: UInt64
    ) async throws -> UpdaterState {
        let plat = release.platformEntry
        guard let rawInstallerURL = plat.installerURL?.trimmingCharacters(in: .whitespacesAndNewlines),
              !rawInstallerURL.isEmpty,
              let expectedSize = plat.installerSize,
              let expectedSHA = plat.installerSHA256?.trimmingCharacters(in: .whitespacesAndNewlines),
              !expectedSHA.isEmpty,
              let installerSig = plat.installerSig?.trimmingCharacters(in: .whitespacesAndNewlines),
              !installerSig.isEmpty else {
            throw UpdaterError.manualInstallerMetadataMissing
        }

        guard expectedSize > 0 && expectedSize <= Self.artifactMaxBytes else {
            throw UpdaterError.invalidArtifactSize(expectedSize)
        }

        let installerURL = try Self.validateURL(
            rawInstallerURL,
            allowLoopbackHTTP: configuration.allowLoopbackHTTP
        )

        let fm = FileManager.default
        do {
            try fm.createDirectory(at: manualDownloadDirectoryURL, withIntermediateDirectories: true)
        } catch {
            throw UpdaterError.fileIOError(detail: error.localizedDescription)
        }

        let tempFileURL = manualDownloadDirectoryURL.appendingPathComponent(
            ".fairy-dmg-\(UUID().uuidString.lowercased()).tmp",
            isDirectory: false
        )
        defer {
            if fm.fileExists(atPath: tempFileURL.path) {
                try? fm.removeItem(at: tempFileURL)
            }
        }

        try transitionState(.downloading(progress: 0.0), opID: opID)
        let tightMaxBytes = min(expectedSize, Self.artifactMaxBytes)
        let downloadResult = try await streamDownloadToDisk(
            from: installerURL,
            destinationURL: tempFileURL,
            expectedBytes: expectedSize,
            maxBytes: tightMaxBytes,
            opID: opID
        )
        try ensureCurrentOperation(opID)

        try transitionState(.verifying, opID: opID)
        guard downloadResult.bytesWritten == expectedSize else {
            throw UpdaterError.downloadedSizeMismatch(
                expected: expectedSize,
                actual: downloadResult.bytesWritten
            )
        }

        if downloadResult.sha256Hex.caseInsensitiveCompare(expectedSHA) != .orderedSame {
            throw UpdaterError.sha256Mismatch(
                expected: expectedSHA.lowercased(),
                actual: downloadResult.sha256Hex
            )
        }

        do {
            try verifier.verifyInstaller(
                target: release.target,
                version: release.version,
                sha256Hex: downloadResult.sha256Hex,
                signature: installerSig
            )
        } catch let vErr as UpdaterVerificationError {
            throw UpdaterError.verificationFailed(vErr)
        }

        try ensureCurrentOperation(opID)
        let finalName = Self.safeDMGFilename(
            from: installerURL,
            fallback: "Fairy-\(release.version)-\(release.target).dmg"
        )
        let finalURL = manualDownloadDirectoryURL.appendingPathComponent(finalName, isDirectory: false)
        do {
            if fm.fileExists(atPath: finalURL.path) {
                try fm.removeItem(at: finalURL)
            }
            try fm.moveItem(at: tempFileURL, to: finalURL)
        } catch {
            throw UpdaterError.fileIOError(detail: error.localizedDescription)
        }

        let info = DMGInstallerInfo(
            version: release.version,
            target: release.target,
            dmgURL: finalURL,
            sha256Hex: downloadResult.sha256Hex,
            reason: reason
        )
        try transitionState(.requiresManualInstaller(info), opID: opID)
        return state
    }

    // MARK: - Private Networking & Validation Helpers

    private func makeVerifier() throws -> Ed25519Verifier {
        do {
            return try Ed25519Verifier(publicKeyString: configuration.ed25519PublicKey)
        } catch let vErr as UpdaterVerificationError {
            throw UpdaterError.verificationFailed(vErr)
        }
    }

    /// Validates that `channel` strictly matches `^[A-Za-z0-9._-]+$` and contains no `..` traversal.
    nonisolated public static func validateChannel(_ channel: String) throws {
        guard !channel.isEmpty, channel != ".", channel != "..", !channel.contains("..") else {
            throw UpdaterError.invalidChannel(channel)
        }
        let valid = channel.utf8.allSatisfy { b in
            (b >= 65 && b <= 90) ||  // A-Z
            (b >= 97 && b <= 122) || // a-z
            (b >= 48 && b <= 57) ||  // 0-9
            b == 46 || b == 95 || b == 45 // '.', '_', '-'
        }
        guard valid else {
            throw UpdaterError.invalidChannel(channel)
        }
    }

    /// Validates that `rawURL` uses `https://` (or loopback `http://127.0.0.1|localhost|::1` when
    /// `allowLoopbackHTTP == true` for local test harnesses).
    nonisolated public static func validateURL(_ rawURL: String, allowLoopbackHTTP: Bool) throws -> URL {
        let trimmed = rawURL.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty,
              let components = URLComponents(string: trimmed),
              let scheme = components.scheme?.lowercased(),
              let host = components.host?.lowercased(),
              !host.isEmpty,
              let url = components.url else {
            throw UpdaterError.invalidFeedURL(rawURL)
        }

        if scheme == "https" {
            return url
        }
        if allowLoopbackHTTP && scheme == "http" && isLoopbackHost(host) {
            return url
        }
        throw UpdaterError.insecureURLRejected(rawURL)
    }

    nonisolated private static func isLoopbackHost(_ host: String) -> Bool {
        host == "127.0.0.1" || host == "localhost" || host == "::1" || host == "[::1]"
    }

    private static func safeFilename(from url: URL, fallback: String) -> String {
        let candidate = url.lastPathComponent
        if candidate.isEmpty || candidate == "/" || candidate == "." || candidate == ".." || candidate.contains("/") {
            return fallback
        }
        return candidate
    }

    private static func safeDMGFilename(from url: URL, fallback: String) -> String {
        let name = safeFilename(from: url, fallback: fallback)
        if name.lowercased().hasSuffix(".dmg") {
            return name
        }
        return fallback
    }

    private func makeNoCacheRequest(url: URL, cacheBust: Bool) -> URLRequest {
        var finalURL = url
        if cacheBust, var components = URLComponents(url: url, resolvingAgainstBaseURL: false) {
            var items = components.queryItems ?? []
            if !items.contains(where: { $0.name == "_ts" }) {
                let millis = Int64(nowProvider().timeIntervalSince1970 * 1000)
                items.append(URLQueryItem(name: "_ts", value: String(millis)))
                components.queryItems = items
                if let updated = components.url {
                    finalURL = updated
                }
            }
        }
        var request = URLRequest(url: finalURL)
        request.httpMethod = "GET"
        request.cachePolicy = .reloadIgnoringLocalAndRemoteCacheData
        request.setValue("no-cache, no-store, must-revalidate", forHTTPHeaderField: "Cache-Control")
        request.setValue("no-cache", forHTTPHeaderField: "Pragma")
        return request
    }

    private func fetchBoundedData(
        from url: URL,
        maxBytes: Int64,
        cacheBust: Bool,
        opID: UInt64
    ) async throws -> Data {
        let request = makeNoCacheRequest(url: url, cacheBust: cacheBust)
        let delegate = BoundedMemoryFetchDelegate(
            maxBytes: maxBytes,
            maxRedirects: Self.maxRedirects,
            allowLoopbackHTTP: configuration.allowLoopbackHTTP
        )
        let session = URLSession(configuration: urlSessionConfiguration, delegate: delegate, delegateQueue: nil)
        activeCancelAction = { [weak delegate] in
            delegate?.cancelActiveRequest()
        }
        defer {
            if activeOperationID == opID {
                activeCancelAction = nil
            }
            session.finishTasksAndInvalidate()
        }
        return try await delegate.run(request: request, on: session)
    }

    private func streamDownloadToDisk(
        from url: URL,
        destinationURL: URL,
        expectedBytes: Int64,
        maxBytes: Int64,
        opID: UInt64
    ) async throws -> StreamingDownloadResult {
        let request = makeNoCacheRequest(url: url, cacheBust: false)
        let delegate = StreamingFileDownloadDelegate(
            destinationURL: destinationURL,
            expectedBytes: expectedBytes,
            maxBytes: maxBytes,
            maxRedirects: Self.maxRedirects,
            allowLoopbackHTTP: configuration.allowLoopbackHTTP
        ) { [weak self] progress in
            Task { @MainActor [weak self] in
                guard let self else { return }
                guard self.activeOperationID == opID, case .downloading = self.state else { return }
                self.state = .downloading(progress: progress)
            }
        }
        let session = URLSession(configuration: urlSessionConfiguration, delegate: delegate, delegateQueue: nil)
        activeCancelAction = { [weak delegate] in
            delegate?.cancelActiveRequest()
        }
        defer {
            if activeOperationID == opID {
                activeCancelAction = nil
            }
            session.finishTasksAndInvalidate()
        }
        return try await delegate.run(request: request, on: session)
    }
}

// MARK: - Redirect Validation Helper

private enum RedirectPolicy {
    static func validateHop(
        redirectCount: Int,
        maxRedirects: Int,
        startedHTTPS: Bool,
        response: HTTPURLResponse,
        nextRequest: URLRequest,
        allowLoopbackHTTP: Bool
    ) throws -> URLRequest {
        guard redirectCount <= maxRedirects else {
            throw UpdaterError.tooManyRedirects(limit: maxRedirects)
        }
        guard let nextURL = nextRequest.url else {
            throw UpdaterError.invalidFeedURL("")
        }
        _ = try PlanAUpdater.validateURL(nextURL.absoluteString, allowLoopbackHTTP: allowLoopbackHTTP)

        let prevScheme = response.url?.scheme?.lowercased()
        let nextScheme = nextURL.scheme?.lowercased()
        if (startedHTTPS || prevScheme == "https") && nextScheme != "https" {
            throw UpdaterError.insecureRedirectDowngrade(
                from: response.url?.absoluteString ?? "https",
                to: nextURL.absoluteString
            )
        }

        // Scrub sensitive headers when crossing origins.
        var sanitized = nextRequest
        if let prevURL = response.url,
           prevURL.scheme?.lowercased() != nextScheme ||
           prevURL.host?.lowercased() != nextURL.host?.lowercased() ||
           prevURL.port != nextURL.port {
            sanitized.setValue(nil, forHTTPHeaderField: "Authorization")
            sanitized.setValue(nil, forHTTPHeaderField: "Cookie")
            sanitized.setValue(nil, forHTTPHeaderField: "Proxy-Authorization")
        }
        return sanitized
    }
}

// MARK: - Streaming URLSession Delegates (zero full-file memory buffering)

private struct StreamingDownloadResult: Sendable {
    let bytesWritten: Int64
    let sha256Digest: Data
    let sha256Hex: String
}

private final class BoundedMemoryFetchDelegate: NSObject, URLSessionDataDelegate, @unchecked Sendable {
    private let maxBytes: Int64
    private let maxRedirects: Int
    private let allowLoopbackHTTP: Bool

    private let lock = NSLock()
    private var buffer = Data()
    private var continuation: CheckedContinuation<Data, Error>?
    private var terminalError: Error?
    private var requestURLString: String = ""
    private var startedHTTPS: Bool = false
    private var redirectCount: Int = 0
    private weak var activeTask: URLSessionDataTask?
    private weak var activeSession: URLSession?
    private var cancelled: Bool = false

    init(maxBytes: Int64, maxRedirects: Int, allowLoopbackHTTP: Bool) {
        self.maxBytes = maxBytes
        self.maxRedirects = maxRedirects
        self.allowLoopbackHTTP = allowLoopbackHTTP
    }

    func cancelActiveRequest() {
        lock.lock()
        cancelled = true
        if terminalError == nil {
            terminalError = UpdaterError.cancelled
        }
        let task = activeTask
        let session = activeSession
        lock.unlock()

        task?.cancel()
        session?.invalidateAndCancel()
    }

    func run(request: URLRequest, on session: URLSession) async throws -> Data {
        lock.withLock {
            requestURLString = request.url?.absoluteString ?? ""
            startedHTTPS = request.url?.scheme?.lowercased() == "https"
            activeSession = session
        }

        return try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { cont in
                lock.lock()
                if cancelled || Task.isCancelled {
                    cancelled = true
                    lock.unlock()
                    session.invalidateAndCancel()
                    cont.resume(throwing: UpdaterError.cancelled)
                    return
                }
                self.continuation = cont
                let task = session.dataTask(with: request)
                self.activeTask = task
                lock.unlock()
                task.resume()
            }
        } onCancel: {
            self.cancelActiveRequest()
        }
    }

    func urlSession(
        _ session: URLSession,
        task: URLSessionTask,
        willPerformHTTPRedirection response: HTTPURLResponse,
        newRequest request: URLRequest,
        completionHandler: @escaping (URLRequest?) -> Void
    ) {
        lock.lock()
        redirectCount += 1
        let count = redirectCount
        let isHTTPS = startedHTTPS
        lock.unlock()

        do {
            let sanitized = try RedirectPolicy.validateHop(
                redirectCount: count,
                maxRedirects: maxRedirects,
                startedHTTPS: isHTTPS,
                response: response,
                nextRequest: request,
                allowLoopbackHTTP: allowLoopbackHTTP
            )
            completionHandler(sanitized)
        } catch {
            recordErrorAndCancel(error, task: task)
            completionHandler(nil)
        }
    }

    func urlSession(
        _ session: URLSession,
        dataTask: URLSessionDataTask,
        didReceive response: URLResponse,
        completionHandler: @escaping (URLSession.ResponseDisposition) -> Void
    ) {
        guard let http = response as? HTTPURLResponse else {
            recordErrorAndCancel(UpdaterError.invalidHTTPResponse, task: dataTask)
            completionHandler(.cancel)
            return
        }
        if http.statusCode != 200 {
            recordErrorAndCancel(
                UpdaterError.httpStatusError(statusCode: http.statusCode, url: requestURLString),
                task: dataTask
            )
            completionHandler(.cancel)
            return
        }
        if http.expectedContentLength > maxBytes {
            recordErrorAndCancel(UpdaterError.responseTooLarge(limitBytes: maxBytes), task: dataTask)
            completionHandler(.cancel)
            return
        }
        completionHandler(.allow)
    }

    func urlSession(_ session: URLSession, dataTask: URLSessionDataTask, didReceive data: Data) {
        lock.lock()
        defer { lock.unlock() }
        if terminalError != nil { return }
        if Int64(buffer.count) + Int64(data.count) > maxBytes {
            terminalError = UpdaterError.responseTooLarge(limitBytes: maxBytes)
            dataTask.cancel()
            return
        }
        buffer.append(data)
    }

    func urlSession(_ session: URLSession, task: URLSessionTask, didCompleteWithError error: Error?) {
        lock.lock()
        let cont = continuation
        continuation = nil
        let recordedErr = terminalError
        let wasCancelled = cancelled
        let resultData = buffer
        lock.unlock()

        guard let cont else { return }
        if let recordedErr {
            cont.resume(throwing: recordedErr)
        } else if wasCancelled {
            cont.resume(throwing: UpdaterError.cancelled)
        } else if let error {
            if let urlErr = error as? URLError, urlErr.code == .cancelled {
                cont.resume(throwing: UpdaterError.cancelled)
            } else {
                cont.resume(throwing: UpdaterError.networkError(detail: error.localizedDescription))
            }
        } else {
            cont.resume(returning: resultData)
        }
    }

    private func recordErrorAndCancel(_ error: Error, task: URLSessionTask) {
        lock.lock()
        if terminalError == nil {
            terminalError = error
        }
        lock.unlock()
        task.cancel()
    }
}

private final class StreamingFileDownloadDelegate: NSObject, URLSessionDataDelegate, @unchecked Sendable {
    private let destinationURL: URL
    private let expectedBytesFromManifest: Int64
    private let maxBytes: Int64
    private let maxRedirects: Int
    private let allowLoopbackHTTP: Bool
    private let progressHandler: @Sendable (Double) -> Void

    private let lock = NSLock()
    private var fileHandle: FileHandle?
    private var hasher = SHA256()
    private var bytesWritten: Int64 = 0
    private var effectiveExpectedBytes: Int64 = 0
    private var continuation: CheckedContinuation<StreamingDownloadResult, Error>?
    private var terminalError: Error?
    private var requestURLString: String = ""
    private var startedHTTPS: Bool = false
    private var redirectCount: Int = 0
    private weak var activeTask: URLSessionDataTask?
    private weak var activeSession: URLSession?
    private var cancelled: Bool = false

    init(
        destinationURL: URL,
        expectedBytes: Int64,
        maxBytes: Int64,
        maxRedirects: Int,
        allowLoopbackHTTP: Bool,
        progressHandler: @escaping @Sendable (Double) -> Void
    ) {
        self.destinationURL = destinationURL
        self.expectedBytesFromManifest = expectedBytes
        self.maxBytes = maxBytes
        self.maxRedirects = maxRedirects
        self.allowLoopbackHTTP = allowLoopbackHTTP
        self.progressHandler = progressHandler
    }

    func cancelActiveRequest() {
        lock.lock()
        cancelled = true
        if terminalError == nil {
            terminalError = UpdaterError.cancelled
        }
        let task = activeTask
        let session = activeSession
        lock.unlock()

        task?.cancel()
        session?.invalidateAndCancel()
    }

    func run(request: URLRequest, on session: URLSession) async throws -> StreamingDownloadResult {
        let fm = FileManager.default
        if fm.fileExists(atPath: destinationURL.path) {
            try fm.removeItem(at: destinationURL)
        }
        guard fm.createFile(atPath: destinationURL.path, contents: nil, attributes: [.posixPermissions: 0o600]) else {
            throw UpdaterError.fileIOError(detail: "Unable to create download file at \(destinationURL.path)")
        }
        let handle: FileHandle
        do {
            handle = try FileHandle(forWritingTo: destinationURL)
        } catch {
            try? fm.removeItem(at: destinationURL)
            throw UpdaterError.fileIOError(detail: error.localizedDescription)
        }

        lock.withLock {
            requestURLString = request.url?.absoluteString ?? ""
            startedHTTPS = request.url?.scheme?.lowercased() == "https"
            fileHandle = handle
            effectiveExpectedBytes = expectedBytesFromManifest
            activeSession = session
        }

        return try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { cont in
                lock.lock()
                if cancelled || Task.isCancelled {
                    cancelled = true
                    let h = fileHandle
                    fileHandle = nil
                    lock.unlock()
                    try? h?.close()
                    try? FileManager.default.removeItem(at: destinationURL)
                    session.invalidateAndCancel()
                    cont.resume(throwing: UpdaterError.cancelled)
                    return
                }
                self.continuation = cont
                let task = session.dataTask(with: request)
                self.activeTask = task
                lock.unlock()
                task.resume()
            }
        } onCancel: {
            self.cancelActiveRequest()
        }
    }

    func urlSession(
        _ session: URLSession,
        task: URLSessionTask,
        willPerformHTTPRedirection response: HTTPURLResponse,
        newRequest request: URLRequest,
        completionHandler: @escaping (URLRequest?) -> Void
    ) {
        lock.lock()
        redirectCount += 1
        let count = redirectCount
        let isHTTPS = startedHTTPS
        lock.unlock()

        do {
            let sanitized = try RedirectPolicy.validateHop(
                redirectCount: count,
                maxRedirects: maxRedirects,
                startedHTTPS: isHTTPS,
                response: response,
                nextRequest: request,
                allowLoopbackHTTP: allowLoopbackHTTP
            )
            completionHandler(sanitized)
        } catch {
            recordErrorAndCancel(error, task: task)
            completionHandler(nil)
        }
    }

    func urlSession(
        _ session: URLSession,
        dataTask: URLSessionDataTask,
        didReceive response: URLResponse,
        completionHandler: @escaping (URLSession.ResponseDisposition) -> Void
    ) {
        guard let http = response as? HTTPURLResponse else {
            recordErrorAndCancel(UpdaterError.invalidHTTPResponse, task: dataTask)
            completionHandler(.cancel)
            return
        }
        if http.statusCode != 200 {
            recordErrorAndCancel(
                UpdaterError.httpStatusError(statusCode: http.statusCode, url: requestURLString),
                task: dataTask
            )
            completionHandler(.cancel)
            return
        }
        if http.expectedContentLength > maxBytes {
            recordErrorAndCancel(UpdaterError.responseTooLarge(limitBytes: maxBytes), task: dataTask)
            completionHandler(.cancel)
            return
        }
        completionHandler(.allow)
    }

    func urlSession(_ session: URLSession, dataTask: URLSessionDataTask, didReceive data: Data) {
        var progressToEmit: Double?
        lock.lock()
        if terminalError == nil && !cancelled {
            let nextTotal = bytesWritten + Int64(data.count)
            if nextTotal > maxBytes {
                terminalError = UpdaterError.responseTooLarge(limitBytes: maxBytes)
                dataTask.cancel()
            } else if let handle = fileHandle {
                do {
                    try handle.write(contentsOf: data)
                    hasher.update(data: data)
                    bytesWritten = nextTotal
                    if effectiveExpectedBytes > 0 {
                        progressToEmit = min(1.0, Double(bytesWritten) / Double(effectiveExpectedBytes))
                    }
                } catch {
                    terminalError = UpdaterError.fileIOError(detail: error.localizedDescription)
                    dataTask.cancel()
                }
            }
        }
        lock.unlock()

        if let progressToEmit {
            progressHandler(progressToEmit)
        }
    }

    func urlSession(_ session: URLSession, task: URLSessionTask, didCompleteWithError error: Error?) {
        lock.lock()
        let cont = continuation
        continuation = nil
        let handle = fileHandle
        fileHandle = nil
        let recordedErr = terminalError
        let wasCancelled = cancelled
        let totalWritten = bytesWritten
        let digestData = Data(hasher.finalize())
        lock.unlock()

        try? handle?.close()

        guard let cont else { return }
        if let recordedErr {
            try? FileManager.default.removeItem(at: destinationURL)
            cont.resume(throwing: recordedErr)
            return
        }
        if wasCancelled {
            try? FileManager.default.removeItem(at: destinationURL)
            cont.resume(throwing: UpdaterError.cancelled)
            return
        }
        if let error {
            try? FileManager.default.removeItem(at: destinationURL)
            if let urlErr = error as? URLError, urlErr.code == .cancelled {
                cont.resume(throwing: UpdaterError.cancelled)
            } else {
                cont.resume(throwing: UpdaterError.networkError(detail: error.localizedDescription))
            }
            return
        }

        progressHandler(1.0)
        let result = StreamingDownloadResult(
            bytesWritten: totalWritten,
            sha256Digest: digestData,
            sha256Hex: Ed25519Domain.encodeLowercaseHex(digestData)
        )
        cont.resume(returning: result)
    }

    private func recordErrorAndCancel(_ error: Error, task: URLSessionTask) {
        lock.lock()
        if terminalError == nil {
            terminalError = error
        }
        lock.unlock()
        task.cancel()
    }
}
