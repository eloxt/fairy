import AppKit
import FairyCore
import Foundation
import MarkdownView

/// Centralized safe link validation and opening policy for FairyMac Markdown content.
/// Combines `FairyCore.MarkdownBlockParser.isSafeLinkDestination` with a strict scheme allowlist
/// so dangerous schemes (`javascript:`, `file:`, `data:`, `vbscript:`, `applescript:`, `ssh:`,
/// `smb:`, `ftp:`, `about:`, etc.) are unconditionally rejected before touching `NSWorkspace`.
public enum FairyMacMarkdownLinkPolicy {
    public static let allowedSchemes: Set<String> = ["http", "https", "mailto", "tel", "fairy"]

    /// Validates a `MarkdownView.LinkPayload` and returns a safe `URL`, or `nil` if rejected.
    public static func validatedURL(from payload: LinkPayload) -> URL? {
        switch payload {
        case let .url(url):
            return validatedURL(from: url.absoluteString)
        case let .string(raw):
            return validatedURL(from: raw)
        }
    }

    /// Validates a raw Markdown link destination string against Fairy's security allowlist.
    public static func validatedURL(from rawDestination: String) -> URL? {
        let trimmed = rawDestination.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return nil }
        guard MarkdownBlockParser.isSafeLinkDestination(trimmed) else { return nil }
        guard let url = URL(string: trimmed),
              let scheme = url.scheme?.lowercased(),
              allowedSchemes.contains(scheme) else {
            return nil
        }
        if scheme == "http" || scheme == "https" {
            guard let host = url.host, !host.isEmpty else { return nil }
        }
        return url
    }

    /// Opens a validated link payload via `NSWorkspace.shared.open(_:)` (or an injected opener in tests).
    /// Returns `true` if the URL passed validation and was forwarded to the opener.
    @MainActor
    @discardableResult
    public static func open(
        _ payload: LinkPayload,
        opener: ((URL) -> Void)? = nil
    ) -> Bool {
        guard let safeURL = validatedURL(from: payload) else { return false }
        if let opener {
            opener(safeURL)
        } else {
            NSWorkspace.shared.open(safeURL)
        }
        return true
    }
}
