import Foundation

/// Thread-safe, zero-restart bilingual lookup engine shared across `FairyCore`, `FairyApp`, and `FairyShare`.
///
/// Resolution order:
/// 1. Explicit `.lproj` sub-bundle lookup in any caller-supplied `bundles` (cached via `NSLock`).
/// 2. Embedded `FairyL10nCatalog` for the normalized target bundle code (`"zh-Hans"` or `"en"`).
/// 3. Fallback to `FairyL10nCatalog` `"en"`.
/// 4. Fallback to the raw `key` itself (never returns an unexpected empty string for an unknown key).
public enum FairyL10n {
    private static let missingSentinel = "__FAIRY_L10N_MISSING__"
    private static let bundleCache = LocalizedBundleCache()

    /// Resolves `key` in `locale` (defaulting to `FairyLanguageStore.shared.resolvedBundleCode`),
    /// substituting named `{{placeholder}}` arguments.
    public static func string(
        _ key: String,
        locale: String? = nil,
        args: [String: String] = [:],
        bundles: [Bundle] = []
    ) -> String {
        let bundleCode = FairyLanguagePreference.normalizeBundleCode(locale)
        let template = resolveTemplate(key: key, bundleCode: bundleCode, bundles: bundles)
        guard !args.isEmpty else { return template }
        return interpolate(template, args: args)
    }

    /// Convenience lookup bound to a specific `FairyLanguageStore` instance (useful in isolated tests).
    public static func string(
        _ key: String,
        store: FairyLanguageStore,
        args: [String: String] = [:],
        bundles: [Bundle] = []
    ) -> String {
        string(key, locale: store.resolvedBundleCode, args: args, bundles: bundles)
    }

    /// Named `{{placeholder}}` substitution (never positional `fmt`).
    public static func interpolate(_ template: String, args: [String: String]) -> String {
        var output = template
        for (name, value) in args {
            output = output.replacingOccurrences(of: "{{\(name)}}", with: value)
        }
        return output
    }

    /// Extracts all `{{name}}` placeholder names from a template string.
    public static func placeholders(in template: String) -> Set<String> {
        var result: Set<String> = []
        var cursor = template.startIndex
        while let open = template.range(of: "{{", range: cursor..<template.endIndex),
              let close = template.range(of: "}}", range: open.upperBound..<template.endIndex) {
            let name = String(template[open.upperBound..<close.lowerBound])
                .trimmingCharacters(in: .whitespacesAndNewlines)
            if !name.isEmpty {
                result.insert(name)
            }
            cursor = close.upperBound
        }
        return result
    }

    /// Returns `true` if `text` contains any Unicode Han (CJK ideograph) scalar.
    /// Used both to guard English UI against untranslated Chinese leakage (`PM-639`) and in CI tests.
    public static func containsHan(_ text: String) -> Bool {
        for scalar in text.unicodeScalars {
            let v = scalar.value
            if (0x4E00...0x9FFF).contains(v)
                || (0x3400...0x4DBF).contains(v)
                || (0xF900...0xFAFF).contains(v)
                || (0x20000...0x2A6DF).contains(v)
                || (0x2A700...0x2B73F).contains(v)
                || (0x2B740...0x2B81F).contains(v)
                || (0x2B820...0x2CEAF).contains(v)
                || (0x2CEB0...0x2EBEF).contains(v)
                || (0x30000...0x3134F).contains(v) {
                return true
            }
        }
        return false
    }

    /// Returns the cached `.lproj` sub-bundle for a given parent `Bundle` and normalized bundle code, if present.
    public static func localizedSubBundle(in parent: Bundle, bundleCode: String) -> Bundle? {
        bundleCache.subBundle(in: parent, bundleCode: bundleCode)
    }

    private static func resolveTemplate(key: String, bundleCode: String, bundles: [Bundle]) -> String {
        for parent in bundles {
            if let sub = bundleCache.subBundle(in: parent, bundleCode: bundleCode) {
                let candidate = sub.localizedString(forKey: key, value: missingSentinel, table: nil)
                if candidate != missingSentinel {
                    return candidate
                }
            }
        }
        if let hit = FairyL10nCatalog.lookup(key, bundleCode: bundleCode) {
            return hit
        }
        if let fallback = FairyL10nCatalog.lookup(key, bundleCode: "en") {
            return fallback
        }
        return key
    }
}

private final class LocalizedBundleCache: @unchecked Sendable {
    private let lock = NSLock()
    private var cache: [String: Bundle?] = [:]

    func subBundle(in parent: Bundle, bundleCode: String) -> Bundle? {
        let cacheKey = "\(parent.bundlePath)#\(bundleCode)"
        lock.lock()
        if let existing = cache[cacheKey] {
            lock.unlock()
            return existing
        }
        lock.unlock()

        let resolved: Bundle?
        if let path = parent.path(forResource: bundleCode, ofType: "lproj"),
           let sub = Bundle(path: path) {
            resolved = sub
        } else {
            resolved = nil
        }

        lock.lock()
        cache[cacheKey] = resolved
        lock.unlock()
        return resolved
    }
}
