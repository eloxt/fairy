import Foundation

/// Non-bypassable privacy & security blocklist combining Fairy's sensitive-app guard
/// with Alma's TCC/authentication/OS-chrome/password-manager blocklist and private-browsing
/// or password-vault window title detection.
public enum ForbiddenTargets {
    /// Exact lowercase bundle IDs that QuickChat context probing must never inspect.
    public static let bundleIDList: [String] = [
        // Fairy itself
        "com.eloxt.fairy",

        // Password managers & credential vaults
        "com.apple.passwords",
        "com.apple.keychainaccess",
        "com.1password.1password",
        "com.agilebits.onepassword7",
        "com.agilebits.onepassword-osx",
        "com.agilebits.onepassword-osx-helper",
        "com.bitwarden.desktop",
        "com.lastpass.lastpass",
        "org.keepassxc.keepassxc",
        "com.dashlane.dashlane",
        "com.dashlane.dashlanephonefinal",
        "me.proton.pass.electron",
        "in.sinew.enpass-desktop",

        // System authentication, security prompts & TCC daemons/dialogs
        "com.apple.loginwindow",
        "com.apple.securityagent",
        "com.apple.localauthentication",
        "com.apple.localauthentication.uiagent",
        "com.apple.localauthentication.remoteuihost",
        "com.apple.coreauthui",
        "com.apple.systempreferences",
        "com.apple.tccd",
        "com.apple.tcc.authorizationpromptservice",
        "com.apple.accessibility.universalaccessauthwarn",
        "com.apple.universalaccessauthwarn",
        "com.apple.passphraseagent",
        "com.apple.passwordbreachagent",
        "com.apple.security.keychain-circle-notification",
        "com.apple.security-notification",
        "com.apple.security.pluginkit",
        "com.apple.preference.general",
        "com.apple.coreservices.uiagent",
        "com.apple.coreservicesuiagent",
        "com.apple.screensaver.engine",
        "com.apple.screensaverengine",

        // Alma OS chrome / compositor surfaces (protects OTP/2FA notifications & Spotlight)
        "com.apple.windowserver",
        "com.apple.dock",
        "com.apple.launchpad",
        "com.apple.notificationcenterui",
        "com.apple.controlcenter",
        "com.apple.spotlight",
    ]

    /// Exact lowercase lookup set for O(1) bundle ID matching.
    public static let forbiddenBundleIDs: Set<String> = Set(bundleIDList.map { $0.lowercased() })

    /// Exact lowercase app names blocked even if a bundle ID is absent.
    private static let forbiddenExactAppNames: Set<String> = [
        "fairy",
        "passwords",
        "keychain access",
        "1password",
        "bitwarden",
        "keepassxc",
        "keepass",
        "lastpass",
        "dashlane",
        "proton pass",
        "enpass",
        // System authentication, TCC, OS chrome & autofill processes
        "securityagent",
        "coreauthui",
        "loginwindow",
        "universalaccessauthwarn",
        "windowserver",
        "localauthentication",
        "localauthenticationuiagent",
        "passphraseagent",
        "passwordbreachagent",
        "notificationcenter",
        "notification center",
        "controlcenter",
        "control center",
        "spotlight",
        "screensaverengine",
        "system settings",
        "system preferences",
        "touch id",
        "autofill",
        // Chinese exact app names encoded via Unicode scalar escapes
        "\u{5BC6}\u{7801}",
        "\u{94A5}\u{5319}\u{4E32}\u{8BBF}\u{95EE}",
        "\u{7CFB}\u{7EDF}\u{8BBE}\u{7F6E}",
        "\u{7CFB}\u{7EDF}\u{504F}\u{597D}\u{8BBE}\u{7F6E}",
        "\u{89E6}\u{63A7} id",
        "\u{89E6}\u{63A7}id",
        "\u{81EA}\u{52A8}\u{586B}\u{5145}",
        "\u{901A}\u{77E5}\u{4E2D}\u{5FC3}",
        "\u{63A7}\u{5236}\u{4E2D}\u{5FC3}",
        "\u{805A}\u{5149}",
    ]

    /// Case-insensitive app-name substrings identifying password managers, keychain utilities, or OS auth chrome.
    private static let forbiddenAppNameFragments: [String] = [
        "1password",
        "bitwarden",
        "keepass",
        "lastpass",
        "dashlane",
        "proton pass",
        "enpass",
        "keychain access",
        "securityagent",
        "coreauthui",
        "loginwindow",
        "universalaccessauthwarn",
        "windowserver",
        "localauthentication",
        "passphraseagent",
        "passwordbreachagent",
        "autofill",
        "touch id",
        "\u{94A5}\u{5319}\u{4E32}",
        "\u{89E6}\u{63A7} id",
        "\u{89E6}\u{63A7}id",
        "\u{81EA}\u{52A8}\u{586B}\u{5145}",
    ]

    /// Case-insensitive executable path markers resolved via `proc_pidpath` when `NSRunningApplication` is nil.
    private static let forbiddenExecutablePathMarkers: [String] = [
        "/securityagent.app/",
        "/coreauthui.app/",
        "/loginwindow.app/",
        "/universalaccessauthwarn.app/",
        "/windowserver",
        "/localauthentication",
        "/passphraseagent",
        "/passwordbreachagent",
        "/notificationcenter.app/",
        "/controlcenter.app/",
        "/spotlight.app/",
        "/screensaverengine.app/",
        "/keychain access.app/",
        "/passwords.app/",
        "/system settings.app/",
        "/system preferences.app/",
        "/1password",
        "/bitwarden",
        "/keepass",
        "/lastpass",
        "/dashlane",
        "/proton pass",
        "/enpass",
        "/fairy.app/",
    ]

    /// Case-insensitive fragments indicating private/incognito browsing windows.
    /// Non-ASCII patterns use Unicode scalar escapes to satisfy strict source-code lint gates.
    public static let privateBrowsingTitleMarkers: [String] = [
        "private browsing",
        "incognito",
        "inprivate",
        "private window",
        "\u{65E0}\u{75D5}",
        "\u{9690}\u{79C1}\u{6D4F}\u{89C8}",
        "\u{9690}\u{79C1}\u{7A97}\u{53E3}",
        "\u{79C1}\u{4EBA}\u{6D4F}\u{89C8}",
        "\u{79C1}\u{5BC6}\u{6D4F}\u{89C8}",
    ]

    /// Case-insensitive fragments indicating password manager or web vault window titles.
    public static let sensitiveVaultTitleMarkers: [String] = [
        "1password",
        "bitwarden",
        "keepassxc",
        "keepass",
        "lastpass",
        "dashlane",
        "proton pass",
        "enpass",
        "keychain access",
        "\u{94A5}\u{5319}\u{4E32}\u{8BBF}\u{95EE}",
    ]

    /// Returns true if `bundleID` matches the exact lowercase forbidden bundle set.
    public static func isForbiddenBundleID(_ bundleID: String?) -> Bool {
        guard let raw = bundleID else { return false }
        let normalized = raw.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard !normalized.isEmpty else { return false }
        return forbiddenBundleIDs.contains(normalized)
    }

    /// Returns true if either `bundleID` or `appName` hits the forbidden list.
    public static func isForbiddenApp(bundleID: String?, appName: String? = nil) -> Bool {
        if isForbiddenBundleID(bundleID) {
            return true
        }
        guard let rawName = appName else { return false }
        let normalized = rawName.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard !normalized.isEmpty else { return false }
        if forbiddenExactAppNames.contains(normalized) {
            return true
        }
        return forbiddenAppNameFragments.contains { normalized.contains($0) }
    }

    /// Returns true when a process executable path (resolved via `proc_pidpath`) belongs to a
    /// forbidden system authentication daemon, OS chrome surface, or credential manager.
    public static func isForbiddenExecutablePath(_ path: String?) -> Bool {
        guard let raw = path else { return false }
        let normalized = raw.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard !normalized.isEmpty else { return false }
        return forbiddenExecutablePathMarkers.contains { normalized.contains($0) }
    }

    /// Returns true when a window title indicates private/incognito browsing mode.
    public static func isPrivateBrowsingTitle(_ title: String?) -> Bool {
        guard let raw = title else { return false }
        let normalized = raw.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard !normalized.isEmpty else { return false }
        return privateBrowsingTitleMarkers.contains { normalized.contains($0) }
    }

    /// Returns true when a window title belongs to a password manager or web password vault.
    public static func isSensitiveVaultTitle(_ title: String?) -> Bool {
        guard let raw = title else { return false }
        let normalized = raw.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard !normalized.isEmpty else { return false }
        return sensitiveVaultTitleMarkers.contains { normalized.contains($0) }
    }
}
