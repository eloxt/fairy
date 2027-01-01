import AppKit
import ApplicationServices
import CoreGraphics
import FairyCore
import Foundation
import Observation

/// User-selectable browser control mode in Settings Section 5 (V4.4 Phase 2).
public enum BrowserControlMode: String, Sendable, Codable, Equatable, CaseIterable {
    case isolatedBrowser = "isolated_browser"
    case dailyBrowserExtension = "daily_browser_extension"
}

/// Per-user/per-device local tool permission configuration aligned 1:1 with `desktop/model/local_tools.go`.
/// Strictly preserves `actions_unified_v220` to prevent silent privilege escalation when migrating
/// pre-V2.20 configs where `allow_open_resource` or `allow_file_write` was true while `allow_shell_exec` was false.
public struct LocalToolsPermissionsConfig: Sendable, Codable, Equatable {
    public var permissionMode: ClientPermissionMode
    public var confirmHighRiskShell: Bool
    public var allowScreenCapture: Bool
    public var allowClipboard: Bool
    public var authorizedDirs: [String]
    public var allowFileWrite: Bool
    public var allowOpenResource: Bool
    public var allowShellExec: Bool
    public var allowBrowserAutomation: Bool
    public var allowBrowserAutomationSet: Bool
    public var browserControlMode: BrowserControlMode
    public var quickChatAutoContext: Bool
    public var actionsUnifiedV220: Bool

    enum CodingKeys: String, CodingKey {
        case permissionMode = "permission_mode"
        case confirmHighRiskShell = "confirm_high_risk_shell"
        case allowScreenCapture = "allow_screen_capture"
        case allowClipboard = "allow_clipboard"
        case authorizedDirs = "authorized_dirs"
        case allowFileWrite = "allow_file_write"
        case allowOpenResource = "allow_open_resource"
        case allowShellExec = "allow_shell_exec"
        case allowBrowserAutomation = "allow_browser_automation"
        case allowBrowserAutomationSet = "allow_browser_automation_set"
        case browserControlMode = "browser_control_mode"
        case quickChatAutoContext = "quickchat_auto_context"
        case actionsUnifiedV220 = "actions_unified_v220"
    }

    public init(
        permissionMode: ClientPermissionMode = .tiered,
        confirmHighRiskShell: Bool = true,
        allowScreenCapture: Bool = false,
        allowClipboard: Bool = false,
        authorizedDirs: [String] = [],
        allowFileWrite: Bool = false,
        allowOpenResource: Bool = false,
        allowShellExec: Bool = false,
        allowBrowserAutomation: Bool = false,
        allowBrowserAutomationSet: Bool? = nil,
        browserControlMode: BrowserControlMode = .isolatedBrowser,
        quickChatAutoContext: Bool = true,
        actionsUnifiedV220: Bool = false
    ) {
        self.permissionMode = permissionMode
        self.confirmHighRiskShell = confirmHighRiskShell
        self.allowScreenCapture = allowScreenCapture
        self.allowClipboard = allowClipboard
        self.authorizedDirs = Self.normalizeDirs(authorizedDirs)
        self.allowFileWrite = allowFileWrite
        self.allowOpenResource = allowOpenResource
        self.allowShellExec = allowShellExec
        self.allowBrowserAutomation = allowBrowserAutomation
        self.allowBrowserAutomationSet = allowBrowserAutomationSet ?? allowBrowserAutomation
        self.browserControlMode = browserControlMode
        self.quickChatAutoContext = quickChatAutoContext
        self.actionsUnifiedV220 = actionsUnifiedV220
    }

    public init(from decoder: any Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.permissionMode = try c.decodeIfPresent(ClientPermissionMode.self, forKey: .permissionMode) ?? .tiered
        self.confirmHighRiskShell = try c.decodeIfPresent(Bool.self, forKey: .confirmHighRiskShell) ?? true
        self.allowScreenCapture = try c.decodeIfPresent(Bool.self, forKey: .allowScreenCapture) ?? false
        self.allowClipboard = try c.decodeIfPresent(Bool.self, forKey: .allowClipboard) ?? false
        self.authorizedDirs = Self.normalizeDirs(try c.decodeIfPresent([String].self, forKey: .authorizedDirs) ?? [])
        self.allowFileWrite = try c.decodeIfPresent(Bool.self, forKey: .allowFileWrite) ?? false
        self.allowOpenResource = try c.decodeIfPresent(Bool.self, forKey: .allowOpenResource) ?? false
        self.allowShellExec = try c.decodeIfPresent(Bool.self, forKey: .allowShellExec) ?? false
        self.allowBrowserAutomation = try c.decodeIfPresent(Bool.self, forKey: .allowBrowserAutomation) ?? false
        if let explicit = try c.decodeIfPresent(Bool.self, forKey: .allowBrowserAutomationSet) {
            self.allowBrowserAutomationSet = explicit
        } else {
            // Upgraded pre-V4.4 configs lack both keys -> remains unset so first-run auto-enable applies once.
            self.allowBrowserAutomationSet = self.allowBrowserAutomation
        }
        self.browserControlMode = try c.decodeIfPresent(BrowserControlMode.self, forKey: .browserControlMode) ?? .isolatedBrowser
        self.quickChatAutoContext = try c.decodeIfPresent(Bool.self, forKey: .quickChatAutoContext) ?? true
        self.actionsUnifiedV220 = try c.decodeIfPresent(Bool.self, forKey: .actionsUnifiedV220) ?? false
    }

    /// Returns the UI switch state for the V2.20 unified "Open files and run tasks" toggle
    /// without silently escalating legacy configs where `allowShellExec` was false.
    public var actionsUnifiedEnabled: Bool {
        if actionsUnifiedV220 {
            return allowFileWrite && allowOpenResource && allowShellExec
        }
        return allowShellExec
    }

    /// True when a pre-V2.20 config has partial local action permissions enabled
    /// (`allowOpenResource` or `allowFileWrite`) while `allowShellExec` remains disabled.
    public var hasLegacyPartialActions: Bool {
        !actionsUnifiedV220 && !allowShellExec && (allowOpenResource || allowFileWrite)
    }

    /// Applies a user-confirmed unified toggle change.
    /// Enabling sets `actionsUnifiedV220 = true` and enables all 3 action capabilities;
    /// disabling sets `actionsUnifiedV220 = true` and disables all 3 action capabilities.
    public mutating func applyUnifiedActionsToggle(_ enabled: Bool) {
        actionsUnifiedV220 = true
        allowFileWrite = enabled
        allowOpenResource = enabled
        allowShellExec = enabled
    }

    /// Normalizes a legacy config on load without ever escalating `allowShellExec`.
    public mutating func normalizeLegacyWithoutEscalation() {
        authorizedDirs = Self.normalizeDirs(authorizedDirs)
        if !actionsUnifiedV220 && allowShellExec {
            actionsUnifiedV220 = true
            allowFileWrite = true
            allowOpenResource = true
        }
    }

    public static func normalizeDirs(_ rawDirs: [String]) -> [String] {
        var seen = Set<String>()
        var result: [String] = []
        for raw in rawDirs {
            let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !trimmed.isEmpty else { continue }
            let standardized = (trimmed as NSString).standardizingPath
            if seen.insert(standardized).inserted {
                result.append(standardized)
            }
        }
        return result
    }

    /// Formats an absolute directory path with `~/` home redaction for Settings display.
    public static func formatDisplayPath(_ absPath: String, homePath: String = NSHomeDirectory()) -> String {
        let cleaned = (absPath.trimmingCharacters(in: .whitespacesAndNewlines) as NSString).standardizingPath
        let cleanHome = (homePath as NSString).standardizingPath
        if cleaned == cleanHome {
            return "~"
        }
        let prefix = cleanHome.hasSuffix("/") ? cleanHome : cleanHome + "/"
        if cleaned.hasPrefix(prefix) {
            return "~/" + cleaned.dropFirst(prefix.count)
        }
        return cleaned
    }
}

/// Abstraction over macOS TCC status probes so unit tests can run deterministically without OS state coupling.
@MainActor
public protocol SystemPermissionProbing: AnyObject {
    func isAccessibilityTrusted() -> Bool
    func isScreenRecordingGranted() -> Bool
    func openSystemSettingsPrivacyPane(_ pane: SystemPrivacyPane)
}

public enum SystemPrivacyPane: String, Sendable {
    case accessibility = "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility"
    case screenCapture = "x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture"

    public var url: URL {
        URL(string: rawValue)!
    }
}

/// Production macOS TCC probe strictly adhering to zero-side-effect rules:
/// - Accessibility uses `AXIsProcessTrusted()` with ZERO prompt (never calls `AXIsProcessTrustedWithOptions` prompt).
/// - Screen Recording uses `CGPreflightScreenCaptureAccess()`.
@MainActor
public final class MacSystemPermissionProbe: SystemPermissionProbing {
    public init() {}

    public func isAccessibilityTrusted() -> Bool {
        AXIsProcessTrusted()
    }

    public func isScreenRecordingGranted() -> Bool {
        CGPreflightScreenCaptureAccess()
    }

    public func openSystemSettingsPrivacyPane(_ pane: SystemPrivacyPane) {
        NSWorkspace.shared.open(pane.url)
    }
}

/// `@MainActor @Observable` store for the 4-section V2.20 Permissions Settings tab.
@MainActor
@Observable
public final class LocalPermissionsStore {
    private static let configDefaultsKeyPrefix = "com.eloxt.fairy.localPermissions.v1."

    public private(set) var config: LocalToolsPermissionsConfig
    public private(set) var isAccessibilityTrusted: Bool = false
    public private(set) var isScreenRecordingGranted: Bool = false

    private let defaults: UserDefaults
    private let probe: any SystemPermissionProbing
    private var activeUserID: String
    private var configObservers: [UUID: @MainActor (LocalToolsPermissionsConfig) -> Void] = [:]

    public var currentUserID: String {
        activeUserID
    }

    @discardableResult
    public func addConfigObserver(
        _ observer: @escaping @MainActor (LocalToolsPermissionsConfig) -> Void
    ) -> UUID {
        let id = UUID()
        configObservers[id] = observer
        return id
    }

    public func removeConfigObserver(id: UUID) {
        configObservers.removeValue(forKey: id)
    }

    public init(
        userID: String = "default",
        defaults: UserDefaults = .standard,
        probe: any SystemPermissionProbing = MacSystemPermissionProbe()
    ) {
        let resolvedID = userID.isEmpty ? "default" : userID
        self.defaults = defaults
        self.probe = probe
        self.activeUserID = resolvedID
        self.config = Self.loadConfig(forUserID: resolvedID, defaults: defaults)
        refreshSystemPermissionStatus()
    }

    public func switchUser(userID: String?) {
        let resolved = (userID?.trimmingCharacters(in: .whitespacesAndNewlines)).flatMap { $0.isEmpty ? nil : $0 } ?? "default"
        guard resolved != activeUserID else { return }
        activeUserID = resolved
        config = Self.loadConfig(forUserID: resolved, defaults: defaults)
        refreshSystemPermissionStatus()
        notifyConfigObservers()
    }

    public func reloadForCurrentUser() {
        config = Self.loadConfig(forUserID: activeUserID, defaults: defaults)
        refreshSystemPermissionStatus()
        notifyConfigObservers()
    }

    public func refreshSystemPermissionStatus() {
        isAccessibilityTrusted = probe.isAccessibilityTrusted()
        isScreenRecordingGranted = probe.isScreenRecordingGranted()
    }

    public func openPrivacyPane(_ pane: SystemPrivacyPane) {
        probe.openSystemSettingsPrivacyPane(pane)
    }

    public func setPermissionMode(_ mode: ClientPermissionMode) {
        config.permissionMode = mode
        persist()
    }

    public func setConfirmHighRiskShell(_ enabled: Bool) {
        config.confirmHighRiskShell = enabled
        persist()
    }

    public func setQuickChatAutoContext(_ enabled: Bool) {
        config.quickChatAutoContext = enabled
        persist()
    }

    public func setAllowScreenCapture(_ enabled: Bool) {
        config.allowScreenCapture = enabled
        persist()
    }

    public func setAllowClipboard(_ enabled: Bool) {
        config.allowClipboard = enabled
        persist()
    }

    public func setAllowBrowserAutomation(_ enabled: Bool) {
        config.allowBrowserAutomation = enabled
        config.allowBrowserAutomationSet = true
        persist()
    }

    public func setBrowserControlMode(_ mode: BrowserControlMode) {
        guard config.browserControlMode != mode else { return }
        config.browserControlMode = mode
        persist()
    }

    /// Initializes `allowBrowserAutomation` to `true` when a system browser is detected
    /// and this user has never explicitly set a browser automation preference (including upgrades
    /// from pre-V4.4 configs and newly switched users).
    public func applyInitialBrowserDefaultIfUnset(systemBrowserDetected: Bool) {
        guard !config.allowBrowserAutomationSet, systemBrowserDetected, !config.allowBrowserAutomation else {
            return
        }
        config.allowBrowserAutomation = true
        config.allowBrowserAutomationSet = true
        persist()
    }

    public func setActionsUnified(_ enabled: Bool) {
        config.applyUnifiedActionsToggle(enabled)
        persist()
    }

    public func addAuthorizedDirectory(_ path: String) {
        var next = config.authorizedDirs
        next.append(path)
        config.authorizedDirs = LocalToolsPermissionsConfig.normalizeDirs(next)
        persist()
    }

    public func removeAuthorizedDirectory(_ path: String) {
        config.authorizedDirs.removeAll { $0 == path }
        persist()
    }

    /// Loads an externally supplied config (e.g. from legacy migration or tests) safely without privilege escalation.
    public func importLegacyConfig(_ legacy: LocalToolsPermissionsConfig) {
        var normalized = legacy
        normalized.normalizeLegacyWithoutEscalation()
        config = normalized
        persist()
    }

    private func persist() {
        if let data = try? JSONEncoder().encode(config) {
            defaults.set(data, forKey: Self.storageKey(forUserID: activeUserID))
        }
        notifyConfigObservers()
    }

    private func notifyConfigObservers() {
        let snapshot = config
        for observer in configObservers.values {
            observer(snapshot)
        }
    }

    private static func storageKey(forUserID userID: String) -> String {
        "\(configDefaultsKeyPrefix)\(userID)"
    }

    private static func loadConfig(forUserID userID: String, defaults: UserDefaults) -> LocalToolsPermissionsConfig {
        if let data = defaults.data(forKey: storageKey(forUserID: userID)),
           var decoded = try? JSONDecoder().decode(LocalToolsPermissionsConfig.self, from: data) {
            decoded.normalizeLegacyWithoutEscalation()
            return decoded
        }
        // Fallback to migrated legacy MyGo `local_tool_settings` without silent privilege escalation.
        if let migrated = LegacyMyGoMigrator.loadMigratedLocalToolsConfig(forUserID: userID, defaults: defaults) {
            let normalizedLegacy = migrated.normalizedForV4Migration()
            var converted = LocalToolsPermissionsConfig(
                permissionMode: normalizedLegacy.permissionMode,
                confirmHighRiskShell: normalizedLegacy.confirmHighRiskShell,
                allowScreenCapture: normalizedLegacy.allowScreenCapture,
                allowClipboard: normalizedLegacy.allowClipboardRead || normalizedLegacy.allowClipboardWrite,
                authorizedDirs: normalizedLegacy.authorizedDirs,
                allowFileWrite: normalizedLegacy.allowFileWrite,
                allowOpenResource: normalizedLegacy.allowOpenResource,
                allowShellExec: normalizedLegacy.allowShellExec,
                quickChatAutoContext: normalizedLegacy.quickChatContextEnabled,
                actionsUnifiedV220: normalizedLegacy.actionsUnifiedV220
            )
            converted.normalizeLegacyWithoutEscalation()
            return converted
        }
        return LocalToolsPermissionsConfig()
    }
}
