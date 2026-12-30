import FairyCore
import Foundation
import Observation

public extension Notification.Name {
    /// Posted on the main actor whenever `LanguageCoordinator` switches UI language.
    static let fairyMacLanguageDidChange = Notification.Name("com.eloxt.fairy.macLanguageDidChange")
}

/// `@MainActor @Observable` zero-restart bilingual coordinator for FairyMac.
/// - Binds strictly to `UserDefaults.standard` (or injected defaults) via `FairyLanguageStore(defaults:)`.
///   Never writes to `FairyLanguageStore.shared` (`group.com.fairy.app`) on non-sandboxed macOS.
/// - Resolves strings from the app bundle's dynamic `.lproj` sub-bundle first (compiled `Localizable.xcstrings`),
///   falling back seamlessly to `FairyCore.FairyL10n`.
/// - Broadcasts live updates across all 5 macOS host surfaces (main window, popout windows, QuickChat,
///   main menu bar, and status bar menu) with zero process restart.
@MainActor
@Observable
public final class LanguageCoordinator {
    public enum Surface: String, CaseIterable, Sendable, Hashable {
        case mainWindow
        case popoutWindows
        case quickChat
        case mainMenu
        case statusBar
    }

    public let store: FairyLanguageStore
    public let bundle: Bundle

    public private(set) var preference: FairyLanguagePreference
    public private(set) var locale: Locale
    public private(set) var resolvedBundleCode: String
    public private(set) var acceptLanguageHeader: String
    public private(set) var revision: UInt64 = 0

    private struct SurfaceObserver {
        let id: UUID
        let surface: Surface
        let handler: @MainActor (LanguageCoordinator) -> Void
    }

    private var surfaceObservers: [SurfaceObserver] = []

    public init(
        defaults: UserDefaults = .standard,
        bundle: Bundle = .main,
        preferredLanguagesProvider: @escaping @Sendable () -> [String] = { Locale.preferredLanguages }
    ) {
        let languageStore = FairyLanguageStore(
            defaults: defaults,
            preferredLanguagesProvider: preferredLanguagesProvider
        )
        self.store = languageStore
        self.bundle = bundle

        let initialPref = languageStore.preference
        self.preference = initialPref
        self.resolvedBundleCode = languageStore.resolvedBundleCode
        self.acceptLanguageHeader = languageStore.resolvedAPILocale
        self.locale = languageStore.effectiveLocale
    }

    /// Reloads the saved language preference from `defaults` (e.g. immediately after `LegacyMyGoMigrator` runs).
    public func reloadFromDefaults(_ defaults: UserDefaults) {
        guard let raw = defaults.string(forKey: FairyLanguageStore.storageKey),
              let parsed = FairyLanguagePreference(rawValue: raw) else {
            return
        }
        if parsed != preference {
            setPreference(parsed)
        }
    }

    /// Switches UI language immediately with zero process restart, updating `locale`,
    /// `acceptLanguageHeader`, `revision`, and broadcasting to all registered surfaces.
    public func setPreference(_ newPreference: FairyLanguagePreference) {
        store.preference = newPreference

        preference = newPreference
        resolvedBundleCode = store.resolvedBundleCode
        acceptLanguageHeader = store.resolvedAPILocale
        locale = store.effectiveLocale
        revision &+= 1

        for observer in surfaceObservers {
            observer.handler(self)
        }

        NotificationCenter.default.post(
            name: .fairyMacLanguageDidChange,
            object: self,
            userInfo: [
                "bundleCode": resolvedBundleCode,
                "acceptLanguage": acceptLanguageHeader,
                "revision": revision,
            ]
        )
    }

    /// Registers a live update callback for one of the 5 macOS host surfaces.
    @discardableResult
    public func registerSurfaceObserver(
        _ surface: Surface,
        id: UUID = UUID(),
        handler: @escaping @MainActor (LanguageCoordinator) -> Void
    ) -> UUID {
        surfaceObservers.removeAll { $0.id == id }
        surfaceObservers.append(SurfaceObserver(id: id, surface: surface, handler: handler))
        return id
    }

    public func removeSurfaceObserver(id: UUID) {
        surfaceObservers.removeAll { $0.id == id }
    }

    /// Resolves `key` dynamically from the active `.lproj` bundle (`Localizable.xcstrings`),
    /// falling back to `FairyCore.FairyL10n`. Reading `revision` ensures SwiftUI views observing
    /// `LanguageCoordinator` re-evaluate immediately upon language switch.
    public func localized(_ key: String, args: [String: String] = [:]) -> String {
        _ = revision
        let targetCode = resolvedBundleCode
        if let hit = lookupInBundle(key: key, bundleCode: targetCode) {
            return args.isEmpty ? hit : FairyL10n.interpolate(hit, args: args)
        }
        return FairyL10n.string(key, locale: targetCode, args: args, bundles: [bundle])
    }

    /// Endonym-compliant option display title (System localized, Simplified Chinese endonym, English).
    public func displayTitle(for option: FairyLanguagePreference) -> String {
        switch option {
        case .system:
            return localized("language.option.system")
        case .zhCN:
            return localized("language.option.zh_cn")
        case .en:
            return localized("language.option.en")
        }
    }

    private func lookupInBundle(key: String, bundleCode: String) -> String? {
        let missingSentinel = "__FAIRY_MAC_L10N_MISSING__"
        if let sub = FairyL10n.localizedSubBundle(in: bundle, bundleCode: bundleCode) {
            let value = sub.localizedString(forKey: key, value: missingSentinel, table: nil)
            if value != missingSentinel {
                return value
            }
        }
        return nil
    }
}
