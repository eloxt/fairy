import FairyCore
import Foundation

// MARK: - Local Tools Runtime Policy

/// Normalized runtime policy driving both zero-privacy capability reporting (`CapabilitiesBuilder`)
/// and local defense-in-depth enforcement (`ToolDispatcher` + 12 local tool engines).
///
/// Enforces the V2.20 anti-privilege-escalation invariant: when `actionsUnifiedV220 == false`
/// and `allowShellExec == false`, `allowShellExec` is NEVER escalated to `true`, even if
/// `allowFileWrite` or `allowOpenResource` is enabled.
public struct LocalToolsRuntimePolicy: Sendable, Codable, Equatable {
    public var permissionMode: ClientPermissionMode
    public var confirmHighRiskShell: Bool
    public var allowScreenCapture: Bool
    public var allowClipboardRead: Bool
    public var allowClipboardWrite: Bool
    public var authorizedDirs: [String]
    public var allowFileRead: Bool
    public var allowFileWrite: Bool
    public var allowOpenResource: Bool
    public var allowShellExec: Bool
    public var allowBrowserAutomation: Bool
    public var browserEngine: String?
    public var browserMode: String?
    public var browserRuntimeInstalled: Bool
    public var browserRuntimeVersion: String?
    public var actionsUnifiedV220: Bool

    public init(
        permissionMode: ClientPermissionMode = .tiered,
        confirmHighRiskShell: Bool = true,
        allowScreenCapture: Bool = false,
        allowClipboardRead: Bool = false,
        allowClipboardWrite: Bool = false,
        authorizedDirs: [String] = [],
        allowFileRead: Bool = true,
        allowFileWrite: Bool = false,
        allowOpenResource: Bool = false,
        allowShellExec: Bool = false,
        allowBrowserAutomation: Bool = false,
        browserEngine: String? = nil,
        browserMode: String? = nil,
        browserRuntimeInstalled: Bool = false,
        browserRuntimeVersion: String? = nil,
        actionsUnifiedV220: Bool = false
    ) {
        self.permissionMode = Self.normalizePermissionMode(permissionMode)
        self.confirmHighRiskShell = confirmHighRiskShell
        self.allowScreenCapture = allowScreenCapture
        self.allowClipboardRead = allowClipboardRead
        self.allowClipboardWrite = allowClipboardWrite
        self.authorizedDirs = Self.normalizeDirs(authorizedDirs)
        self.allowFileRead = allowFileRead
        self.allowFileWrite = allowFileWrite
        self.allowOpenResource = allowOpenResource
        self.allowShellExec = allowShellExec
        self.allowBrowserAutomation = allowBrowserAutomation
        self.browserEngine = browserEngine
        self.browserMode = browserMode
        self.browserRuntimeInstalled = browserRuntimeInstalled
        self.browserRuntimeVersion = browserRuntimeVersion
        self.actionsUnifiedV220 = actionsUnifiedV220
    }

    /// Converts a migrated `LegacyLocalToolsConfig` without ever escalating `allowShellExec`.
    public init(legacy: LegacyLocalToolsConfig) {
        let normalized = legacy.normalizedForV4Migration()
        self.init(
            permissionMode: normalized.permissionMode,
            confirmHighRiskShell: normalized.confirmHighRiskShell,
            allowScreenCapture: normalized.allowScreenCapture,
            allowClipboardRead: normalized.allowClipboardRead,
            allowClipboardWrite: normalized.allowClipboardWrite,
            authorizedDirs: normalized.authorizedDirs,
            allowFileRead: true,
            allowFileWrite: normalized.allowFileWrite,
            allowOpenResource: normalized.allowOpenResource,
            allowShellExec: normalized.allowShellExec,
            actionsUnifiedV220: normalized.actionsUnifiedV220
        )
    }

    /// Converts a `LocalToolsPermissionsConfig` from Settings without ever escalating `allowShellExec`.
    public init(
        permissionsConfig: LocalToolsPermissionsConfig,
        browserStatus: BrowserRuntimeStatusSnapshot? = nil,
        isExtensionConnected: Bool = false
    ) {
        var copy = permissionsConfig
        copy.normalizeLegacyWithoutEscalation()

        let effectiveBrowserAutomation: Bool
        let effectiveBrowserEngine: String?
        let effectiveBrowserMode: String?
        if !copy.allowBrowserAutomation {
            effectiveBrowserAutomation = false
            effectiveBrowserEngine = nil
            effectiveBrowserMode = nil
        } else if copy.browserControlMode == .dailyBrowserExtension {
            // When user selects daily browser extension mode, NEVER silently fall back to isolated browser:
            // report `user_extension` / `mv3_extension` with `browserAutomation = isExtensionConnected`.
            effectiveBrowserAutomation = isExtensionConnected
            effectiveBrowserEngine = BrowserEngineID.mv3Extension
            effectiveBrowserMode = BrowserModeID.userExtension
        } else {
            effectiveBrowserAutomation = true
            effectiveBrowserEngine = browserStatus?.engine
            effectiveBrowserMode = browserStatus?.mode
        }

        self.init(
            permissionMode: copy.permissionMode,
            confirmHighRiskShell: copy.confirmHighRiskShell,
            allowScreenCapture: copy.allowScreenCapture,
            allowClipboardRead: copy.allowClipboard,
            allowClipboardWrite: copy.allowClipboard,
            authorizedDirs: copy.authorizedDirs,
            allowFileRead: true,
            allowFileWrite: copy.allowFileWrite,
            allowOpenResource: copy.allowOpenResource,
            allowShellExec: copy.allowShellExec,
            allowBrowserAutomation: effectiveBrowserAutomation,
            browserEngine: effectiveBrowserEngine,
            browserMode: effectiveBrowserMode,
            browserRuntimeInstalled: browserStatus?.runtimeInstalled ?? false,
            browserRuntimeVersion: browserStatus?.runtimeVersion,
            actionsUnifiedV220: copy.actionsUnifiedV220
        )
    }

    /// Normalized permission mode (`.allowAll` or `.tiered`; strictly fail-closed so unknown
    /// or legacy values such as `"never"` or `"always"` always fall back to `.tiered`).
    public var normalizedPermissionMode: ClientPermissionMode {
        Self.normalizePermissionMode(permissionMode)
    }

    /// True when the local policy requires explicit user approval for L2 write/action tools.
    public var requiresApprovalForWriteTools: Bool {
        normalizedPermissionMode != .allowAll
    }

    /// True strictly when the master browser toggle is ON, the user chose daily browser extension mode,
    /// and the extension is not currently connected (`browserMode == "user_extension"` and
    /// `browserEngine == "mv3_extension"` while `allowBrowserAutomation == false`).
    /// When the master toggle is OFF, `browserMode` and `browserEngine` are `nil`, so this is `false`.
    public var isWaitingForBrowserExtension: Bool {
        !allowBrowserAutomation
            && browserMode == BrowserModeID.userExtension
            && browserEngine == BrowserEngineID.mv3Extension
    }

    /// Applies the V2.20 anti-privilege-escalation normalization without modifying `allowShellExec`
    /// when `actionsUnifiedV220 == false && allowShellExec == false`.
    public func normalizedWithoutEscalation() -> LocalToolsRuntimePolicy {
        var out = self
        out.permissionMode = Self.normalizePermissionMode(out.permissionMode)
        out.authorizedDirs = Self.normalizeDirs(out.authorizedDirs)
        if !out.actionsUnifiedV220 && !out.allowShellExec {
            out.actionsUnifiedV220 = false
        } else if out.allowOpenResource && out.allowFileWrite && out.allowShellExec {
            out.actionsUnifiedV220 = true
        }
        return out
    }

    /// Returns deduplicated `AuthorizedDir` entries with collision-disambiguated zero-privacy aliases.
    public var resolvedAuthorizedDirs: [AuthorizedDir] {
        CapabilitiesBuilder.assignAuthorizedDirAliases(authorizedDirs)
    }

    public static func normalizePermissionMode(_ mode: ClientPermissionMode) -> ClientPermissionMode {
        switch mode {
        case .allowAll:
            return .allowAll
        case .tiered:
            return .tiered
        case .unknown(let raw):
            let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            if trimmed == "allow_all" {
                return .allowAll
            }
            return .tiered
        }
    }

    public static func normalizeDirs(_ rawDirs: [String]) -> [String] {
        var seen: Set<String> = []
        var clean: [String] = []
        clean.reserveCapacity(rawDirs.count)
        for raw in rawDirs {
            let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !trimmed.isEmpty else { continue }
            let cleaned = FileSecurity.posixPathClean(trimmed)
            if seen.insert(cleaned).inserted {
                clean.append(cleaned)
            }
        }
        return clean
    }
}

// MARK: - Zero-Privacy Capability Builder

/// Constructs zero-privacy `ClientCapabilitiesDTO` manifests for `/v1/client-tools/ws`.
///
/// Privacy guarantees:
/// - `platform` is always `"macos"`.
/// - `authorized_dir_aliases` contains at most 32 sanitized, collision-disambiguated top-level
///   folder basenames (e.g., `"Projects"`, `"Projects (2)"`).
/// - NEVER leaks user home directories, usernames, drive letters, or absolute paths.
/// - Enforces strict `actions_unified_v220` anti-escalation semantics.
public enum CapabilitiesBuilder {
    public static let defaultPlatform = "macos"
    public static let defaultAppVersion = "4.0.0"
    public static let defaultDeviceName = "Mac"
    private static let cachedLocalDeviceName: String = {
        let hostName = Host.current().localizedName ?? defaultDeviceName
        return sanitizeDeviceName(hostName)
    }()

    /// Validates `X-Fairy-Client-Instance-ID` against server rule `^[A-Za-z0-9._:-]{1,128}$`.
    public static func validateInstanceID(_ raw: String) -> Bool {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty, trimmed.utf8.count <= 128 else {
            return false
        }
        for byte in trimmed.utf8 {
            let isAlpha = (byte >= 0x41 && byte <= 0x5A) || (byte >= 0x61 && byte <= 0x7A)
            let isDigit = byte >= 0x30 && byte <= 0x39
            let isAllowedPunct = byte == 0x2E || byte == 0x5F || byte == 0x3A || byte == 0x2D
            if !(isAlpha || isDigit || isAllowedPunct) {
                return false
            }
        }
        return true
    }

    /// Sanitizes a human-readable device name (`<= 64` Unicode scalars, no control chars,
    /// no path separators or traversal tokens), falling back to `"Mac"` if unsafe or empty.
    public static func sanitizeDeviceName(_ raw: String) -> String {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else {
            return defaultDeviceName
        }

        var filtered = String.UnicodeScalarView()
        for scalar in trimmed.unicodeScalars {
            let v = scalar.value
            if v < 0x20 || v == 0x7F || v == 0x2028 || v == 0x2029 {
                continue
            }
            filtered.append(scalar)
        }
        let cleaned = String(filtered).trimmingCharacters(in: .whitespacesAndNewlines)
        guard !cleaned.isEmpty else {
            return defaultDeviceName
        }
        if cleaned.hasPrefix("~")
            || cleaned.contains("..")
            || cleaned.contains("/")
            || cleaned.contains("\\")
            || cleaned.contains("<")
            || cleaned.contains(">")
        {
            return defaultDeviceName
        }
        return truncateUnicodeScalars(cleaned, maxCount: ClientToolsProtocolConstants.maxDeviceNameRunes)
    }

    /// Extracts ONLY the sanitized top-level folder basename from an absolute directory path,
    /// strictly stripping separators, home prefixes, drive prefixes, traversal tokens, and control chars.
    public static func sanitizeTopLevelDirAlias(_ absDir: String) -> String {
        let trimmed = absDir.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return "" }

        var norm = trimmed.replacingOccurrences(of: "\\", with: "/")
        while norm.hasSuffix("/") {
            norm.removeLast()
        }
        guard !norm.isEmpty else { return "" }

        let base: String
        if let lastSlash = norm.lastIndex(of: "/") {
            base = String(norm[norm.index(after: lastSlash)...])
        } else {
            base = norm
        }

        let trimmedBase = base.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmedBase.isEmpty
            || trimmedBase == "."
            || trimmedBase == ".."
            || trimmedBase.contains("..")
            || trimmedBase.hasPrefix("~")
            || trimmedBase.contains("/")
            || trimmedBase.contains("\\")
            || trimmedBase.contains(":")
        {
            return ""
        }

        var filtered = String.UnicodeScalarView()
        for scalar in trimmedBase.unicodeScalars {
            let v = scalar.value
            if v < 0x20 || v == 0x7F || v == 0x2028 || v == 0x2029 {
                continue
            }
            filtered.append(scalar)
        }

        let cleaned = String(filtered).trimmingCharacters(in: .whitespacesAndNewlines)
        guard !cleaned.isEmpty,
              cleaned != ".",
              cleaned != "..",
              !cleaned.contains(".."),
              !cleaned.hasPrefix("~")
        else {
            return ""
        }
        return truncateUnicodeScalars(cleaned, maxCount: ClientToolsProtocolConstants.maxAliasRunes)
    }

    /// Assigns deterministic, collision-disambiguated top-level aliases (`"Projects"`, `"Projects (2)"`, ...)
    /// shared between cloud capability reporting and local `FileSecurity` path resolution,
    /// guaranteeing every alias remains `<= 64` Unicode scalars even after collision suffixes.
    public static func assignAuthorizedDirAliases(_ rawDirs: [String]) -> [AuthorizedDir] {
        let cleanDirs = LocalToolsRuntimePolicy.normalizeDirs(rawDirs)
        guard !cleanDirs.isEmpty else { return [] }

        var counts: [String: Int] = [:]
        var usedAliases: Set<String> = []
        var result: [AuthorizedDir] = []
        result.reserveCapacity(cleanDirs.count)

        for dir in cleanDirs {
            let base = sanitizeTopLevelDirAlias(dir)
            guard !base.isEmpty else { continue }
            var nextCount = (counts[base] ?? 0) + 1
            var alias = formatAliasWithLimit(base: base, index: nextCount)
            while !usedAliases.insert(alias).inserted {
                nextCount += 1
                alias = formatAliasWithLimit(base: base, index: nextCount)
            }
            counts[base] = nextCount
            result.append(AuthorizedDir(alias: alias, path: dir))
        }
        return result
    }

    private static func formatAliasWithLimit(base: String, index: Int) -> String {
        let maxRunes = ClientToolsProtocolConstants.maxAliasRunes
        if index <= 1 {
            return truncateUnicodeScalars(base, maxCount: maxRunes)
        }
        let suffix = " (\(index))"
        let suffixLen = suffix.unicodeScalars.count
        let allowedBaseLen = max(1, maxRunes - suffixLen)
        let prefix = truncateUnicodeScalars(base, maxCount: allowedBaseLen)
        return prefix + suffix
    }

    /// Builds the wire-ready zero-privacy `ClientCapabilitiesDTO` for macOS.
    public static func build(
        instanceID: String,
        deviceName: String? = nil,
        appVersion: String? = nil,
        policy: LocalToolsRuntimePolicy
    ) -> ClientCapabilitiesDTO {
        let normalizedPolicy = policy.normalizedWithoutEscalation()
        let assigned = assignAuthorizedDirAliases(normalizedPolicy.authorizedDirs)
        let cappedAliases = Array(
            assigned.prefix(ClientToolsProtocolConstants.maxAuthorizedDirAliases).map(\.alias)
        )
        let hasDirs = !normalizedPolicy.authorizedDirs.isEmpty

        let safeDeviceName: String
        if let explicitDeviceName = deviceName {
            safeDeviceName = sanitizeDeviceName(explicitDeviceName)
        } else {
            safeDeviceName = cachedLocalDeviceName
        }

        let resolvedVersion: String
        if let explicit = appVersion?.trimmingCharacters(in: .whitespacesAndNewlines), !explicit.isEmpty {
            resolvedVersion = explicit
        } else if let bundleVersion = Bundle.main.infoDictionary?["CFBundleShortVersionString"] as? String,
                  !bundleVersion.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        {
            resolvedVersion = bundleVersion.trimmingCharacters(in: .whitespacesAndNewlines)
        } else {
            resolvedVersion = defaultAppVersion
        }

        // Anti-escalation guard: if legacy config has actionsUnifiedV220 == false && allowShellExec == false,
        // shellExec MUST remain false regardless of allowFileWrite / allowOpenResource.
        let effectiveShellExec: Bool
        if !normalizedPolicy.actionsUnifiedV220 && !normalizedPolicy.allowShellExec {
            effectiveShellExec = false
        } else {
            effectiveShellExec = hasDirs && normalizedPolicy.allowShellExec
        }

        let advertiseBrowserMeta = normalizedPolicy.allowBrowserAutomation
            || normalizedPolicy.browserMode == BrowserModeID.userExtension

        return ClientCapabilitiesDTO(
            instanceID: instanceID.trimmingCharacters(in: .whitespacesAndNewlines),
            deviceName: safeDeviceName,
            platform: defaultPlatform,
            appVersion: resolvedVersion,
            permissionMode: normalizedPolicy.normalizedPermissionMode,
            confirmHighRiskShell: normalizedPolicy.confirmHighRiskShell,
            uiRich: true,
            askUserQuestion: true,
            todoWrite: false,
            screenCapture: normalizedPolicy.allowScreenCapture,
            clipboardRead: normalizedPolicy.allowClipboardRead,
            clipboardWrite: normalizedPolicy.allowClipboardWrite,
            openResource: normalizedPolicy.allowOpenResource,
            fileRead: hasDirs && normalizedPolicy.allowFileRead,
            fileWrite: hasDirs && normalizedPolicy.allowFileWrite,
            shellExec: effectiveShellExec,
            browserAutomation: normalizedPolicy.allowBrowserAutomation,
            browserEngine: advertiseBrowserMeta ? normalizedPolicy.browserEngine : nil,
            browserMode: advertiseBrowserMeta ? normalizedPolicy.browserMode : nil,
            browserRuntimeInstalled: normalizedPolicy.browserRuntimeInstalled,
            browserRuntimeVersion: normalizedPolicy.browserRuntimeVersion,
            authorizedDirCount: normalizedPolicy.authorizedDirs.count,
            authorizedDirAliases: cappedAliases
        )
    }

    private static func truncateUnicodeScalars(_ input: String, maxCount: Int) -> String {
        guard maxCount > 0 else { return "" }
        let scalars = input.unicodeScalars
        if scalars.count <= maxCount {
            return input
        }
        return String(String.UnicodeScalarView(scalars.prefix(maxCount)))
    }
}
