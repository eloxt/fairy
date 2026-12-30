import Foundation

/// User-selectable UI language preference stored locally per device in App Group `UserDefaults`.
/// Raw values align 1:1 with Desktop (`desktop/model/store.go`) and PRD V3.2 (`"system"`, `"zh-CN"`, `"en"`).
public enum FairyLanguagePreference: String, CaseIterable, Sendable, Codable, Equatable, Hashable, Identifiable {
    case system = "system"
    case zhCN = "zh-CN"
    case en = "en"

    public var id: String { rawValue }

    /// Resolves this preference into an Apple bundle `.lproj` code (`"zh-Hans"` or `"en"`).
    public func resolvedBundleCode(preferredLanguages: [String] = Locale.preferredLanguages) -> String {
        switch self {
        case .zhCN:
            return "zh-Hans"
        case .en:
            return "en"
        case .system:
            if let first = preferredLanguages.first?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased(),
               first.hasPrefix("zh") {
                return "zh-Hans"
            }
            return "en"
        }
    }

    /// Resolves this preference into the wire API / `Accept-Language` / push-token locale (`"zh-CN"` or `"en"`).
    public func resolvedAPILocale(preferredLanguages: [String] = Locale.preferredLanguages) -> String {
        resolvedBundleCode(preferredLanguages: preferredLanguages) == "zh-Hans" ? "zh-CN" : "en"
    }

    /// Returns the `Locale` for SwiftUI `.environment(\.locale, ...)` and `DateFormatter`.
    public func effectiveLocale(preferredLanguages: [String] = Locale.preferredLanguages) -> Locale {
        Locale(identifier: resolvedBundleCode(preferredLanguages: preferredLanguages))
    }

    /// Returns the picker title honoring Endonym rules (Grok Bot ST21 / PRD V3.2 §2.1):
    /// - `.system`: `"跟随系统"` in Chinese UI, `"System"` in English UI.
    /// - `.zhCN`: always `"简体中文"`.
    /// - `.en`: always `"English"`.
    public func displayTitle(currentResolvedBundleCode: String) -> String {
        switch self {
        case .system:
            return Self.normalizeBundleCode(currentResolvedBundleCode) == "zh-Hans" ? "跟随系统" : "System"
        case .zhCN:
            return "简体中文"
        case .en:
            return "English"
        }
    }

    /// Convenience title resolved against `FairyLanguageStore.shared`.
    public var displayTitle: String {
        displayTitle(currentResolvedBundleCode: FairyLanguageStore.shared.resolvedBundleCode)
    }

    /// Normalizes arbitrary BCP-47 / Apple / wire locale tags (`"zh-CN"`, `"zh-Hans"`, `"zh-TW"`, `"en-US"`, etc.)
    /// into Fairy's two supported bundle codes (`"zh-Hans"` or `"en"`).
    public static func normalizeBundleCode(_ raw: String?) -> String {
        guard let raw else {
            return FairyLanguageStore.shared.resolvedBundleCode
        }
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard !trimmed.isEmpty else {
            return FairyLanguageStore.shared.resolvedBundleCode
        }
        if trimmed == "system" {
            return FairyLanguageStore.shared.resolvedBundleCode
        }
        if trimmed.hasPrefix("zh") {
            return "zh-Hans"
        }
        return "en"
    }

    /// Normalizes arbitrary locale tags into wire API locale (`"zh-CN"` or `"en"`).
    public static func normalizeAPILocale(_ raw: String?) -> String {
        normalizeBundleCode(raw) == "zh-Hans" ? "zh-CN" : "en"
    }
}

/// Thread-safe, per-device UI language preference store persisted in App Group `group.com.fairy.app`
/// under key `"ui_language"` (safely falling back to `UserDefaults.standard` when the suite is unavailable).
public final class FairyLanguageStore: @unchecked Sendable {
    public static let appGroupID = ShareInbox.defaultAppGroupID
    public static let storageKey = "ui_language"

    public static let shared = FairyLanguageStore()

    private let lock = NSLock()
    private let defaults: UserDefaults
    private let preferredLanguagesProvider: @Sendable () -> [String]
    private var cachedPreference: FairyLanguagePreference

    public init(
        defaults: UserDefaults? = nil,
        preferredLanguagesProvider: @escaping @Sendable () -> [String] = { Locale.preferredLanguages }
    ) {
        let resolvedDefaults = defaults
            ?? UserDefaults(suiteName: Self.appGroupID)
            ?? UserDefaults.standard
        self.defaults = resolvedDefaults
        self.preferredLanguagesProvider = preferredLanguagesProvider
        if let raw = resolvedDefaults.string(forKey: Self.storageKey),
           let parsed = FairyLanguagePreference(rawValue: raw) {
            self.cachedPreference = parsed
        } else {
            self.cachedPreference = .system
        }
    }

    /// Current persisted user language preference (`"system"`, `"zh-CN"`, `"en"`).
    public var preference: FairyLanguagePreference {
        get {
            lock.lock()
            defer { lock.unlock() }
            return cachedPreference
        }
        set {
            lock.lock()
            cachedPreference = newValue
            defaults.set(newValue.rawValue, forKey: Self.storageKey)
            lock.unlock()
        }
    }

    /// Reloads preference from underlying `UserDefaults` (useful across process boundaries such as `FairyShare`).
    @discardableResult
    public func reload() -> FairyLanguagePreference {
        lock.lock()
        defer { lock.unlock() }
        if let raw = defaults.string(forKey: Self.storageKey),
           let parsed = FairyLanguagePreference(rawValue: raw) {
            cachedPreference = parsed
        } else {
            cachedPreference = .system
        }
        return cachedPreference
    }

    /// Resolved Apple bundle localization code (`"zh-Hans"` or `"en"`).
    public var resolvedBundleCode: String {
        let pref = preference
        return pref.resolvedBundleCode(preferredLanguages: preferredLanguagesProvider())
    }

    /// Resolved API / `Accept-Language` / push-token locale (`"zh-CN"` or `"en"`).
    public var resolvedAPILocale: String {
        resolvedBundleCode == "zh-Hans" ? "zh-CN" : "en"
    }

    /// Resolved `Locale` for SwiftUI `.environment(\.locale, ...)` and `DateFormatter`.
    public var effectiveLocale: Locale {
        Locale(identifier: resolvedBundleCode)
    }

    /// Endonym-safe option title rendered in this store's current resolved language.
    public func displayTitle(for option: FairyLanguagePreference) -> String {
        option.displayTitle(currentResolvedBundleCode: resolvedBundleCode)
    }
}
