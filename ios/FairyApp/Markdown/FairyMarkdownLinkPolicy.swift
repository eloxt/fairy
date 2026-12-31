import FairyCore
import Foundation
import MarkdownView
import UIKit

/// Strict link destination allowlist policy for Markdown links rendered in Fairy iOS.
/// Validates destinations with `FairyCore.MarkdownBlockParser.isSafeLinkDestination(_:)` and
/// additionally enforces an explicit scheme allowlist (`http`, `https`, `mailto`, `tel`, `fairy`).
public enum FairyMarkdownLinkPolicy {
    public static let allowedSchemes: Set<String> = ["http", "https", "mailto", "tel", "fairy"]

    private static let quoteTrimSet = CharacterSet(charactersIn: "\"'\u{201C}\u{201D}")
        .union(.whitespacesAndNewlines)

    /// Returns a validated URL when the raw destination string passes both `FairyCore` safety checks
    /// and the explicit scheme allowlist; returns `nil` for dangerous or unsupported schemes.
    public static func safeURL(for destination: String) -> URL? {
        let cleaned = destination.trimmingCharacters(in: quoteTrimSet)
        guard !cleaned.isEmpty else { return nil }
        guard MarkdownBlockParser.isSafeLinkDestination(cleaned) else { return nil }
        guard let url = URL(string: cleaned),
              let scheme = url.scheme?.lowercased(),
              allowedSchemes.contains(scheme)
        else {
            return nil
        }
        if scheme == "http" || scheme == "https" {
            guard let host = url.host, !host.isEmpty else { return nil }
        }
        return url
    }

    /// Resolves and validates a `MarkdownView.LinkPayload`.
    public static func safeURL(for payload: LinkPayload) -> URL? {
        switch payload {
        case let .url(url):
            return safeURL(for: url.absoluteString)
        case let .string(raw):
            return safeURL(for: raw)
        }
    }

    /// Convenience predicate indicating whether a raw destination string is allowed.
    public static func isAllowed(_ destination: String) -> Bool {
        safeURL(for: destination) != nil
    }

    /// Validates `payload` and opens safe URLs via `opener` (defaults to `UIApplication.shared.open`).
    /// Returns `true` if the URL was allowed and handed to `opener`; `false` when blocked.
    @MainActor
    @discardableResult
    public static func open(
        _ payload: LinkPayload,
        opener: ((URL) -> Void)? = nil
    ) -> Bool {
        guard let url = safeURL(for: payload) else { return false }
        if let opener {
            opener(url)
        } else {
            UIApplication.shared.open(url)
        }
        return true
    }
}
