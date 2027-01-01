import AppKit
import ApplicationServices
import CoreGraphics
import FairyCore
import Foundation
import Observation

/// Per-user/per-device local tool permission configuration.
/// Unifies local file read/write, open_resource, shell_exec, and controlled browser automation
/// under a single Local Actions switch while strictly preventing silent privilege escalation
/// during migration from legacy configs.
public struct LocalToolsPermissionsConfig: Sendable, Codable, Equatable {
    public var permissionMode: ClientPermissionMode
    public var confirmHighRiskShell: Bool
    public var allowScreenCapture: Bool
    public var allowClipboard: Bool
    public var allowFileWrite: Bool
    public var allowOpenResource: Bool
    public var allowShellExec: Bool
    public var allowBrowserAutomation: Bool
    public var quickChatAutoContext: Bool
    public var actionsUnifiedV220: Bool

    enum CodingKeys: String, CodingKey {
        case permissionMode = "permission_mode"
        case confirmHighRiskShell = "confirm_high_risk_shell"
        case allowScreenCapture = "allow_screen_capture"
        case allowClipboard = "allow_clipboard"
        case allowFileWrite = "allow_file_write"
        case allowOpenResource = "allow_open_resource"
        case allowShellExec = "allow_shell_exec"
        case allowBrowserAutomation = "allow_browser_automation"
        case quickChatAutoContext = "quickchat_auto_context"
        case actionsUnifiedV220 = "actions_unified_v220"
    }

    public init(
        permissionMode: ClientPermissionMode = .tiered,
        confirmHighRiskShell: Bool = true,
        allowScreenCapture: Bool = false,
        allowClipboard: Bool = false,
        allowFileWrite: Bool = false,
        allowOpenResource: Bool = false,
        allowShellExec: Bool = false,
        allowBrowserAutomation: Bool = false,
        quickChatAutoContext: Bool = true,
        actionsUnifiedV220: Bool = false
    ) {
        self.permissionMode = permissionMode
        self.confirmHighRiskShell = confirmHighRiskShell
        self.allowScreenCapture = allowScreenCapture
        self.allowClipboard = allowClipboard
        self.allowFileWrite = allowFileWrite
        self.allowOpenResource = allowOpenResource
        self.allowShellExec = allowShellExec
        self.allowBrowserAutomation = allowBrowserAutomation
        self.quickChatAutoContext = quickChatAutoContext
        self.actionsUnifiedV220 = actionsUnifiedV220
    }

    public init(from decoder: any Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.permissionMode = try c.decodeIfPresent(ClientPermissionMode.self, forKey: .permissionMode) ?? .tiered
        self.confirmHighRiskShell = try c.decodeIfPresent(Bool.self, forKey: .confirmHighRiskShell) ?? true
        self.allowScreenCapture = try c.decodeIfPresent(Bool.self, forKey: .allowScreenCapture) ?? false
        self.allowClipboard = try c.decodeIfPresent(Bool.self, forKey: .allowClipboard) ?? false
        self.allowFileWrite = try c.decodeIfPresent(Bool.self, forKey: .allowFileWrite) ?? false
        self.allowOpenResource = try c.decodeIfPresent(Bool.self, forKey: .allowOpenResource) ?? false
        self.allowShellExec = try c.decodeIfPresent(Bool.self, forKey: .allowShellExec) ?? false
        self.allowBrowserAutomation = try c.decodeIfPresent(Bool.self, forKey: .allowBrowserAutomation) ?? false
        // Legacy `authorized_dirs`, `browser_control_mode`, and `allow_browser_automation_set` keys
        // in saved JSON are silently ignored without throwing or wiping user config.
        self.quickChatAutoContext = try c.decodeIfPresent(Bool.self, forKey: .quickChatAutoContext) ?? true
        self.actionsUnifiedV220 = try c.decodeIfPresent(Bool.self, forKey: .actionsUnifiedV220) ?? false
    }

    /// Returns the UI switch state for the unified "Local Actions" toggle (covering local files,
    /// shell execution, resource opening, and controlled browser automation) without ever silently
    /// escalating legacy browser-only or partial-action configs.
    public var actionsUnifiedEnabled: Bool {
        allowFileWrite && allowOpenResource && allowShellExec
    }

    /// True when a pre-V2.20 config has partial local action permissions enabled
    /// (`allowOpenResource` or `allowFileWrite`) while `allowShellExec` remains disabled.
    public var hasLegacyPartialActions: Bool {
        !actionsUnifiedV220 && !allowShellExec && (allowOpenResource || allowFileWrite)
    }

    /// Applies a user-confirmed unified toggle change across all local action capabilities
    /// (local files read/write, open_resource, shell_exec, and controlled browser automation).
    public mutating func applyUnifiedActionsToggle(_ enabled: Bool) {
        actionsUnifiedV220 = true
        allowFileWrite = enabled
        allowOpenResource = enabled
        allowShellExec = enabled
        allowBrowserAutomation = enabled
    }

    /// Normalizes a legacy config on load strictly without silent privilege escalation:
    /// - Only configs that already explicitly enabled all 3 unified local actions
    ///   (`allowFileWrite && allowOpenResource && allowShellExec`) migrate to unified ON
    ///   (folding `allowBrowserAutomation = true`).
    /// - Fresh installs, legacy browser-only auto-enabled configs (`allowBrowserAutomation == true`
    ///   with local actions false), and legacy partial-action configs ALL migrate to unified OFF
    ///   with `allowBrowserAutomation = false`.
    public mutating func normalizeLegacyWithoutEscalation() {
        if allowFileWrite && allowOpenResource && allowShellExec {
            actionsUnifiedV220 = true
            allowBrowserAutomation = true
        } else if actionsUnifiedV220 {
            allowFileWrite = false
            allowOpenResource = false
            allowShellExec = false
            allowBrowserAutomation = false
        } else {
            allowShellExec = false
            allowBrowserAutomation = false
        }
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

    public func setActionsUnified(_ enabled: Bool) {
        config.applyUnifiedActionsToggle(enabled)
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
