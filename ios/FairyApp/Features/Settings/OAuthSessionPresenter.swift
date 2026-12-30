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
        switch self {
        case .invalidAuthorizeURL: return "授权地址无效"
        case .userCancelled: return "已取消授权"
        case .invalidCallbackURL: return "授权回调地址无效"
        case .failed(let message): return message
        }
    }
}

/// Presents `ASWebAuthenticationSession` with `callbackURLScheme: "fairy"` and validates
/// the returned `fairy://oauth/callback` URL via `FairyCore.OAuthCallbackParser`.
@MainActor
public final class OAuthSessionPresenter: NSObject, ASWebAuthenticationPresentationContextProviding {
    private var activeSession: ASWebAuthenticationSession?

    public override init() {
        super.init()
    }

    public func authenticate(authorizeURLString: String) async throws -> OAuthCallbackResult {
        guard let url = URL(string: authorizeURLString),
              let scheme = url.scheme?.lowercased(),
              scheme == "https" || scheme == "http" else {
            throw OAuthSessionError.invalidAuthorizeURL
        }

        return try await withCheckedThrowingContinuation { continuation in
            let authSession = ASWebAuthenticationSession(
                url: url,
                callbackURLScheme: "fairy"
            ) { [weak self] callbackURL, error in
                Task { @MainActor in
                    self?.activeSession = nil
                    if let error {
                        let nsErr = error as NSError
                        if nsErr.domain == ASWebAuthenticationSessionErrorDomain,
                           nsErr.code == ASWebAuthenticationSessionError.canceledLogin.rawValue {
                            continuation.resume(throwing: OAuthSessionError.userCancelled)
                        } else {
                            continuation.resume(throwing: OAuthSessionError.failed(error.localizedDescription))
                        }
                        return
                    }
                    guard let callbackURL,
                          let parsed = OAuthCallbackParser.parse(url: callbackURL) else {
                        continuation.resume(throwing: OAuthSessionError.invalidCallbackURL)
                        return
                    }
                    continuation.resume(returning: parsed)
                }
            }
            authSession.presentationContextProvider = self
            authSession.prefersEphemeralWebBrowserSession = false
            self.activeSession = authSession
            if !authSession.start() {
                self.activeSession = nil
                continuation.resume(throwing: OAuthSessionError.failed("无法启动系统授权窗口"))
            }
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
