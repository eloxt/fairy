import Foundation

/// Bilingual API & transport error localizer covering all 20 `FairyErrorCode` values (`PRD V3.2 §5.4`, Alma `PM-639`).
///
/// Guarantees:
/// - Never leaks Chinese raw server messages in English mode (and vice versa).
/// - All 13 auth/domain codes + `rateLimited`/`internal`/`notFound` always resolve from the client catalog.
/// - Context-carrying codes (`badRequest`, `validation`, `forbidden`, `conflict`) prefer a language-compatible
///   server message when present, and safely fall back to the localized catalog message otherwise.
public enum FairyErrorLocalizer {
    /// Complete canonical list of all 20 machine-readable `FairyErrorCode` values for validation & testing.
    public static let allErrorCodes: [FairyErrorCode] = [
        .badRequest,
        .validation,
        .unauthorized,
        .forbidden,
        .notFound,
        .conflict,
        .rateLimited,
        .internal,
        .accountPending,
        .accountDisabled,
        .accountRejected,
        .invalidCredentials,
        .emailExists,
        .invalidResetCode,
        .modelDisabled,
        .visionNotSupported,
        .botBusy,
        .defaultBotProtected,
        .memoryBudgetExceeded,
        .oauthConfigRequired,
    ]

    private static let contextPassthroughCodes: Set<FairyErrorCode> = [
        .badRequest,
        .validation,
        .forbidden,
        .conflict,
    ]

    /// Localizes a machine `FairyErrorCode`, optional HTTP status code, and optional server `rawMessage`.
    public static func localize(
        code: FairyErrorCode?,
        status: Int? = nil,
        rawMessage: String? = nil,
        locale: String? = nil
    ) -> String {
        let bundleCode = FairyLanguagePreference.normalizeBundleCode(locale)
        let trimmedRaw = rawMessage?.trimmingCharacters(in: .whitespacesAndNewlines)

        if FairyAPIError.isBrowserEpochStale(code: code, message: trimmedRaw) {
            return FairyL10n.string("browser.handoff.epoch_stale", locale: bundleCode)
        }
        if FairyAPIError.isBrowserExtensionNotConnected(code: code, message: trimmedRaw) {
            return FairyL10n.string("error.code.extension_not_connected", locale: bundleCode)
        }

        if let code {
            if contextPassthroughCodes.contains(code),
               let message = trimmedRaw,
               !message.isEmpty,
               isLanguageCompatible(message, bundleCode: bundleCode) {
                return message
            }
            let key = "error.code.\(code.rawValue)"
            if FairyL10nCatalog.lookup(key, bundleCode: bundleCode) != nil {
                return FairyL10n.string(key, locale: bundleCode)
            }
        }

        if let status {
            if let key = httpStatusKey(status) {
                return FairyL10n.string(key, locale: bundleCode)
            }
        }

        if let message = trimmedRaw,
           !message.isEmpty,
           isLanguageCompatible(message, bundleCode: bundleCode) {
            return message
        }

        return FairyL10n.string("error.unknown", locale: bundleCode)
    }

    /// Localizes a structured `FairyAPIError`.
    public static func localize(_ error: FairyAPIError, locale: String? = nil) -> String {
        let bundleCode = FairyLanguagePreference.normalizeBundleCode(locale)
        if error.isBrowserEpochStale {
            return FairyL10n.string("browser.handoff.epoch_stale", locale: bundleCode)
        }
        if error.isBrowserExtensionNotConnected {
            return FairyL10n.string("error.code.extension_not_connected", locale: bundleCode)
        }
        switch error {
        case .invalidServerURL:
            return FairyL10n.string("error.invalid_server_url", locale: bundleCode)
        case .invalidPathParameter:
            return FairyL10n.string("error.invalid_path", locale: bundleCode)
        case .unauthorized:
            return localize(code: .unauthorized, status: 401, rawMessage: nil, locale: bundleCode)
        case .httpError(let statusCode, let apiError):
            return localize(
                code: apiError?.code,
                status: statusCode,
                rawMessage: apiError?.message,
                locale: bundleCode
            )
        case .decodingError:
            return FairyL10n.string("error.decoding", locale: bundleCode)
        case .transportError:
            return FairyL10n.string("error.transport", locale: bundleCode)
        case .invalidMultipartFile:
            return FairyL10n.string("error.invalid_file", locale: bundleCode)
        case .missingCredentials:
            return FairyL10n.string("error.missing_credentials", locale: bundleCode)
        }
    }

    /// Localizes any `Error`, prioritizing `FairyAPIError` before falling back to localized transport/unknown copy.
    public static func localize(_ error: Error, locale: String? = nil) -> String {
        if let apiError = error as? FairyAPIError {
            return localize(apiError, locale: locale)
        }
        let bundleCode = FairyLanguagePreference.normalizeBundleCode(locale)
        if error is URLError {
            return FairyL10n.string("error.transport", locale: bundleCode)
        }
        let description = error.localizedDescription.trimmingCharacters(in: .whitespacesAndNewlines)
        if !description.isEmpty, isLanguageCompatible(description, bundleCode: bundleCode) {
            return description
        }
        return FairyL10n.string("error.unknown", locale: bundleCode)
    }

    private static func isLanguageCompatible(_ text: String, bundleCode: String) -> Bool {
        if bundleCode == "en" {
            return !FairyL10n.containsHan(text)
        }
        // In Chinese UI, only pass through raw server text when it is actually localized in Chinese
        // so raw English backend errors fall back cleanly to our Chinese catalog.
        return FairyL10n.containsHan(text)
    }

    private static func httpStatusKey(_ status: Int) -> String? {
        switch status {
        case 400: return "error.http.400"
        case 401: return "error.http.401"
        case 403: return "error.http.403"
        case 404: return "error.http.404"
        case 409: return "error.http.409"
        case 429: return "error.http.429"
        case 500...599: return "error.http.5xx"
        default: return nil
        }
    }
}

extension FairyAPIError: LocalizedError {
    public var errorDescription: String? {
        FairyErrorLocalizer.localize(self)
    }
}
