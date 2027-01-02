import Foundation

/// Exact 16-code bilingual localizer for V4.5 Skills errors (UI&UX §四),
/// ensuring zero raw technical error codes or language mismatches ever reach users.
public enum SkillErrorLocalizer {
    /// All 16 canonical skill error codes (14 domain codes + `conflict` + `notFound`).
    public static let allSkillErrorCodes: [FairyErrorCode] = [
        .skillPackageTooLarge,
        .skillUncompressedTooLarge,
        .skillTooManyEntries,
        .skillMissingEntrypoint,
        .skillInvalidFrontmatter,
        .skillContentInvalid,
        .skillCompanionFileInvalid,
        .skillAssetInvalid,
        .skillExecutableForbidden,
        .skillUnsafeArchiveEntry,
        .skillMissingReferencedFile,
        .skillContainsCredentials,
        .globalSkillReadOnly,
        .notFound,
        .skillSlugConflict,
        .conflict,
    ]

    public static func localize(
        code: FairyErrorCode?,
        status: Int? = nil,
        locale: String? = nil
    ) -> String {
        let bundleCode = FairyLanguagePreference.normalizeBundleCode(locale)
        if let code {
            if code == .notFound {
                return FairyL10n.string("skill.error.not_found", locale: bundleCode)
            }
            if code == .conflict {
                return FairyL10n.string("skill.error.conflict", locale: bundleCode)
            }
            let key = "error.code.\(code.rawValue)"
            if FairyL10nCatalog.lookup(key, bundleCode: bundleCode) != nil {
                return FairyL10n.string(key, locale: bundleCode)
            }
        }
        if let status {
            switch status {
            case 404:
                return FairyL10n.string("skill.error.not_found", locale: bundleCode)
            case 409:
                return FairyL10n.string("skill.error.conflict", locale: bundleCode)
            case 413:
                return FairyL10n.string("error.code.skill_package_too_large", locale: bundleCode)
            default:
                break
            }
        }
        return FairyErrorLocalizer.localize(code: code, status: status, rawMessage: nil, locale: bundleCode)
    }

    public static func localize(_ error: Error, locale: String? = nil) -> String {
        let bundleCode = FairyLanguagePreference.normalizeBundleCode(locale)
        if let pkgError = error as? SkillPackageError {
            if case .unreadableSource = pkgError {
                return FairyL10n.string("error.invalid_file", locale: bundleCode)
            }
            return localize(code: pkgError.errorCode, status: nil, locale: bundleCode)
        }
        if let apiError = error as? FairyAPIError {
            if case .httpError(let statusCode, let apiErr) = apiError {
                if let code = apiErr?.code, allSkillErrorCodes.contains(code) {
                    return localize(code: code, status: statusCode, locale: bundleCode)
                }
                if statusCode == 404 || statusCode == 409 || statusCode == 413 {
                    return localize(code: apiErr?.code, status: statusCode, locale: bundleCode)
                }
            }
            return FairyErrorLocalizer.localize(apiError, locale: bundleCode)
        }
        return FairyErrorLocalizer.localize(error, locale: bundleCode)
    }
}
