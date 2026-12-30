import AuthenticationServices
import FairyCore
import Foundation
import UIKit

public enum OAuthSessionError: Error, LocalizedError, Sendable {
    case invalidAuthorizeURL
    case userCancelled
    case invalidCallbackURL
    case failed(String)

    public var errorDescription: String? {
        let locale = FairyLanguageStore.shared.resolvedBundleCode
        switch self {
        case .invalidAuthorizeURL: return FairyL10n.string("oauth.error.invalid_url", locale: locale)
        case .userCancelled: return FairyL10n.string("oauth.error.cancelled", locale: locale)
        case .invalidCallbackURL: return FairyL10n.string("oauth.error.invalid_callback", locale: locale)
        case .failed(let message): return message
        }
    }
}

/// Presents `ASWebAuthenticationSession` with `callbackURLScheme: "fairy"` and validates
/// the returned `fairy://oauth/callback` URL via `FairyCore.OAuthCallbackParser`.
/// Enforces HTTPS for remote authorize URLs (permitting HTTP only for localhost/private LAN hosts)
/// and supports explicit cancellation via `cancel()` on view disappear (P2-8).
@MainActor
public final class OAuthSessionPresenter: NSObject, ASWebAuthenticationPresentationContextProviding {
    private var activeSession: ASWebAuthenticationSession?
    private var pendingContinuation: CheckedContinuation<OAuthCallbackResult, Error>?

    public override init() {
        super.init()
    }

    /// Validates that `authorizeURLString` uses HTTPS for remote hosts (HTTP permitted only for localhost/private LAN).
    public static func validateAuthorizeURL(_ raw: String) throws -> URL {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty,
              let components = URLComponents(string: trimmed),
              components.user == nil,
              components.password == nil,
              let scheme = components.scheme?.lowercased(),
              let host = components.host, !host.isEmpty,
              let url = components.url else {
            throw OAuthSessionError.invalidAuthorizeURL
        }
        if scheme == "https" {
            return url
        }
        if scheme == "http" && ServerURLValidator.isLocalOrPrivateHost(host) {
            return url
        }
        throw OAuthSessionError.invalidAuthorizeURL
    }

    public func authenticate(authorizeURLString: String) async throws -> OAuthCallbackResult {
        let url = try Self.validateAuthorizeURL(authorizeURLString)

        // Cancel any previously dangling session before starting a new one.
        cancel()

        return try await withCheckedThrowingContinuation { continuation in
            self.pendingContinuation = continuation
            let authSession = ASWebAuthenticationSession(
                url: url,
                callbackURLScheme: "fairy"
            ) { [weak self] callbackURL, error in
                Task { @MainActor in
                    guard let self, let cont = self.pendingContinuation else { return }
                    self.pendingContinuation = nil
                    self.activeSession = nil
                    if let error {
                        let nsErr = error as NSError
                        if nsErr.domain == ASWebAuthenticationSessionErrorDomain,
                           nsErr.code == ASWebAuthenticationSessionError.canceledLogin.rawValue {
                            cont.resume(throwing: OAuthSessionError.userCancelled)
                        } else {
                            cont.resume(throwing: OAuthSessionError.failed(error.localizedDescription))
                        }
                        return
                    }
                    guard let callbackURL,
                          let parsed = OAuthCallbackParser.parse(url: callbackURL) else {
                        cont.resume(throwing: OAuthSessionError.invalidCallbackURL)
                        return
                    }
                    cont.resume(returning: parsed)
                }
            }
            authSession.presentationContextProvider = self
            authSession.prefersEphemeralWebBrowserSession = false
            self.activeSession = authSession
            if !authSession.start() {
                self.activeSession = nil
                if let cont = self.pendingContinuation {
                    self.pendingContinuation = nil
                    cont.resume(throwing: OAuthSessionError.failed(
                        FairyL10n.string("oauth.error.cannot_start", locale: FairyLanguageStore.shared.resolvedBundleCode)
                    ))
                }
            }
        }
    }

    /// Cancels any active `ASWebAuthenticationSession` and cleanly resumes its continuation (P2-8).
    public func cancel() {
        let session = activeSession
        activeSession = nil
        session?.cancel()
        if let cont = pendingContinuation {
            pendingContinuation = nil
            cont.resume(throwing: OAuthSessionError.userCancelled)
        }
    }

    public func presentationAnchor(for session: ASWebAuthenticationSession) -> ASPresentationAnchor {
        let scenes = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }
        if let key = scenes.flatMap(\.windows).first(where: \.isKeyWindow) {
            return key
        }
        if let first = scenes.flatMap(\.windows).first {
            return first
        }
        return ASPresentationAnchor()
    }
}
