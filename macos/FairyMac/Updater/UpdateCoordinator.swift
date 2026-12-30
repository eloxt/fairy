import AppKit
import Foundation
import Observation

/// `@MainActor @Observable` application-level coordinator wrapping `PlanAUpdater` and `AppBundleInstaller`.
/// - Runs non-blocking background startup cleanup (`cleanupStaleStagingDirectories()`) for >24h staging/backup dirs.
/// - Exposes reactive update state to `GeneralSettingsView`, `StatusBarController`, and `WorkspaceStore`
///   (driving the `6pt` red update indicator dot on the left sidebar user avatar).
/// - Supports automatic read-only / App Translocation `.dmg` fallback and full unit-test dependency injection.
@MainActor
@Observable
public final class UpdateCoordinator {
    public let updater: PlanAUpdater
    public let currentVersion: String
    public let currentBuild: String

    public private(set) var lastDiscoveredRelease: UpdateRelease?
    public private(set) var environmentStatus: InstallationEnvironmentStatus
    public private(set) var hasScheduledStartupCleanup: Bool = false

    public var onUpdateAvailabilityChanged: ((Bool) -> Void)?

    private var lastPublishedAvailability: Bool = false
    private let terminateAppAction: @MainActor () -> Void

    public init(
        updater: PlanAUpdater = PlanAUpdater(),
        currentVersion: String? = nil,
        currentBuild: String? = nil,
        terminateAppAction: @escaping @MainActor () -> Void = { NSApp.terminate(nil) }
    ) {
        self.updater = updater
        self.currentVersion = currentVersion
            ?? (Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String)
            ?? updater.configuration.currentVersion
        self.currentBuild = currentBuild
            ?? (Bundle.main.object(forInfoDictionaryKey: "CFBundleVersion") as? String)
            ?? "1"
        self.environmentStatus = updater.installer.probeEnvironment(for: updater.appBundleURL)
        self.terminateAppAction = terminateAppAction
    }

    public var state: UpdaterState {
        updater.state
    }

    public var isBusy: Bool {
        updater.state.isBusy
    }

    public var isReadOnlyEnvironment: Bool {
        !environmentStatus.isWritable
    }

    public var readOnlyReason: ReadOnlyInstallReason? {
        environmentStatus.readOnlyReason
    }

    /// True whenever a newer verified version is available, downloading, verifying, ready to install,
    /// or waiting for manual `.dmg` launch.
    public var hasUpdateAvailable: Bool {
        switch updater.state {
        case .available, .downloading, .verifying, .readyToInstall, .requiresManualInstaller:
            return true
        case .idle, .checking, .upToDate, .installing, .failed:
            return false
        }
    }

    public var activeRelease: UpdateRelease? {
        if case .available(let release) = updater.state {
            return release
        }
        return lastDiscoveredRelease
    }

    /// Re-probes whether the running bundle sits on a writable directory or read-only/translocated volume.
    public func refreshEnvironmentStatus() {
        environmentStatus = updater.installer.probeEnvironment(for: updater.appBundleURL)
    }

    /// Launches a non-blocking background utility task to clean up `.Fairy.update-*` and
    /// `.Fairy.backup-*.app` directories older than 24h adjacent to the running `.app` bundle.
    public func scheduleNonBlockingStartupCleanup() {
        guard !hasScheduledStartupCleanup else { return }
        hasScheduledStartupCleanup = true
        let parentDir = updater.appBundleURL.deletingLastPathComponent()
        Task.detached(priority: .utility) {
            _ = AppBundleInstaller.cleanupStaleStagingDirectories(
                in: parentDir,
                olderThan: AppBundleInstaller.staleDirectoryMaxAge
            )
        }
    }

    @discardableResult
    public func checkForUpdates() async -> UpdaterState {
        refreshEnvironmentStatus()
        do {
            let next = try await updater.checkForUpdates()
            if case .available(let release) = next {
                lastDiscoveredRelease = release
            } else if case .upToDate = next {
                lastDiscoveredRelease = nil
            }
            notifyAvailabilityIfNeeded()
            return next
        } catch {
            notifyAvailabilityIfNeeded()
            return updater.state
        }
    }

    @discardableResult
    public func downloadAvailableUpdate(verifyBundleImmediately: Bool = true) async -> UpdaterState {
        guard let release = activeRelease else {
            return updater.state
        }
        refreshEnvironmentStatus()
        do {
            let next = try await updater.downloadAndVerify(
                release: release,
                verifyBundleImmediately: verifyBundleImmediately
            )
            notifyAvailabilityIfNeeded()
            return next
        } catch {
            notifyAvailabilityIfNeeded()
            return updater.state
        }
    }

    @discardableResult
    public func installPreparedUpdateAndRestart(
        skipRelaunch: Bool = false
    ) -> Bool {
        guard case .readyToInstall(let prepared) = updater.state else {
            return false
        }
        do {
            _ = try updater.installPreparedUpdate(prepared, skipRelaunch: skipRelaunch)
            notifyAvailabilityIfNeeded()
            terminateAppAction()
            return true
        } catch {
            notifyAvailabilityIfNeeded()
            return false
        }
    }

    @discardableResult
    public func openManualDMG(_ info: DMGInstallerInfo) -> Bool {
        do {
            try updater.openManualInstaller(info)
            notifyAvailabilityIfNeeded()
            return true
        } catch {
            notifyAvailabilityIfNeeded()
            return false
        }
    }

    public func cancelCurrentOperation() {
        updater.cancel()
        notifyAvailabilityIfNeeded()
    }

    public func localizedReadOnlyMessage(for reason: ReadOnlyInstallReason, l10n: LanguageCoordinator) -> String {
        switch reason {
        case .appTranslocation:
            return l10n.localized("updates.readonly.app_translocation")
        case .readOnlyVolume, .mountedUnderVolumesReadOnly, .parentDirectoryNotWritable:
            return l10n.localized("updates.readonly.volume_or_permissions")
        }
    }

    public func localizedErrorMessage(for error: UpdaterError, l10n: LanguageCoordinator) -> String {
        switch error {
        case .notConfigured:
            return l10n.localized("updates.error.not_configured")
        case .operationInProgress:
            return l10n.localized("updates.error.busy")
        case .cancelled:
            return l10n.localized("updates.error.cancelled")
        case .verificationFailed, .missingArchiveSignature2, .sha256Mismatch, .downloadedSizeMismatch, .downgradeRejected:
            return l10n.localized("updates.error.verification_failed")
        case .manualInstallerMetadataMissing:
            return l10n.localized("updates.error.manual_installer_unavailable")
        case .installerError:
            return l10n.localized("updates.error.install_failed")
        case .networkError, .httpStatusError, .invalidHTTPResponse, .tooManyRedirects, .insecureURLRejected, .insecureRedirectDowngrade:
            return l10n.localized("updates.error.network_failed")
        default:
            return l10n.localized("updates.error.generic")
        }
    }

    private func notifyAvailabilityIfNeeded() {
        let current = hasUpdateAvailable
        if current != lastPublishedAvailability {
            lastPublishedAvailability = current
            onUpdateAvailabilityChanged?(current)
        }
    }
}
