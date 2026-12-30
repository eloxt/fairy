import CryptoKit
import FairyCore
import Foundation
import SwiftUI
import UIKit

/// Thread-safe memory + disk cache for OAuth connector icons (`icon_url` / `connector_icon_url`)
/// backed by `FairyAPIClient.fetchConnectorIcon(urlPath:etag:)` with ETag/304 reuse.
/// Shared across `ConnectionsSheet`, `BotDrawerView` bottom capsule, and `ApprovalCardView`.
@MainActor
public final class ConnectorIconCache: ObservableObject {
    public static let shared = ConnectorIconCache()

    @Published public private(set) var revision: UInt64 = 0

    private let baseDirectory: URL
    private let fileManager: FileManager
    private let nowProvider: () -> Date
    public var failureCooldownSeconds: TimeInterval
    private var imagesByPath: [String: UIImage] = [:]
    private var etagsByPath: [String: String] = [:]
    private var inFlightByPath: [String: Task<UIImage?, Never>] = [:]
    private var failedAtByPath: [String: Date] = [:]

    public init(
        baseDirectory: URL? = nil,
        fileManager: FileManager = .default,
        failureCooldownSeconds: TimeInterval = 60,
        now: @escaping () -> Date = Date.init
    ) {
        self.fileManager = fileManager
        self.failureCooldownSeconds = failureCooldownSeconds
        self.nowProvider = now
        if let baseDirectory {
            self.baseDirectory = baseDirectory
        } else {
            let caches = fileManager.urls(for: .cachesDirectory, in: .userDomainMask).first!
            self.baseDirectory = caches.appendingPathComponent("FairyConnectorIconCache", isDirectory: true)
        }
        try? fileManager.createDirectory(at: self.baseDirectory, withIntermediateDirectories: true)
    }

    public func cachedImage(for urlPath: String?) -> UIImage? {
        guard let key = Self.normalizePath(urlPath) else { return nil }
        if let mem = imagesByPath[key] {
            return mem
        }
        let (imgURL, etagURL) = diskPaths(for: key)
        if let data = try? Data(contentsOf: imgURL), let decoded = UIImage(data: data) {
            imagesByPath[key] = decoded
            if let etag = try? String(contentsOf: etagURL, encoding: .utf8) {
                let trimmed = etag.trimmingCharacters(in: .whitespacesAndNewlines)
                if !trimmed.isEmpty {
                    etagsByPath[key] = trimmed
                }
            }
            return decoded
        }
        return nil
    }

    public func cachedETag(for urlPath: String?) -> String? {
        guard let key = Self.normalizePath(urlPath) else { return nil }
        if let mem = etagsByPath[key] {
            return mem
        }
        let (_, etagURL) = diskPaths(for: key)
        if let etag = try? String(contentsOf: etagURL, encoding: .utf8) {
            let trimmed = etag.trimmingCharacters(in: .whitespacesAndNewlines)
            if !trimmed.isEmpty {
                etagsByPath[key] = trimmed
                return trimmed
            }
        }
        return nil
    }

    @discardableResult
    public func loadIcon(urlPath: String?, client: FairyAPIClient?, forceRefresh: Bool = false) async -> UIImage? {
        guard let key = Self.normalizePath(urlPath) else { return nil }
        if !forceRefresh, let existing = cachedImage(for: key) {
            return existing
        }
        if !forceRefresh,
           let failedAt = failedAtByPath[key],
           nowProvider().timeIntervalSince(failedAt) < failureCooldownSeconds {
            return nil
        }
        guard let client else { return cachedImage(for: key) }

        if let existingTask = inFlightByPath[key] {
            return await existingTask.value
        }

        let etag = cachedETag(for: key)
        let task = Task<UIImage?, Never> { @MainActor [weak self] in
            guard let self else { return nil }
            defer { self.inFlightByPath.removeValue(forKey: key) }
            do {
                let result = try await client.fetchConnectorIcon(urlPath: key, etag: etag)
                if result.statusCode == 304 {
                    if let newETag = result.etag, !newETag.isEmpty {
                        self.etagsByPath[key] = newETag
                        self.persistETag(newETag, for: key)
                    }
                    self.failedAtByPath.removeValue(forKey: key)
                    return self.cachedImage(for: key)
                }
                if !result.data.isEmpty, let decoded = UIImage(data: result.data) {
                    self.imagesByPath[key] = decoded
                    if let newETag = result.etag, !newETag.isEmpty {
                        self.etagsByPath[key] = newETag
                    }
                    self.failedAtByPath.removeValue(forKey: key)
                    self.persistToDisk(data: result.data, etag: result.etag, for: key)
                    self.revision &+= 1
                    return decoded
                }
                self.failedAtByPath[key] = self.nowProvider()
                return self.cachedImage(for: key)
            } catch {
                self.failedAtByPath[key] = self.nowProvider()
                return self.cachedImage(for: key)
            }
        }
        inFlightByPath[key] = task
        return await task.value
    }

    /// Clears transient icon fetch failure cooldowns so manual refresh or SSE reconnect retries immediately (`P2-1`).
    public func clearFailureCooldowns() {
        failedAtByPath.removeAll()
    }

    public func clearAll() {
        for (_, task) in inFlightByPath { task.cancel() }
        inFlightByPath.removeAll()
        imagesByPath.removeAll()
        etagsByPath.removeAll()
        failedAtByPath.removeAll()
        revision &+= 1
        try? fileManager.removeItem(at: baseDirectory)
        try? fileManager.createDirectory(at: baseDirectory, withIntermediateDirectories: true)
    }

    public static func fallbackInitial(for displayName: String?) -> String? {
        guard let trimmed = displayName?.trimmingCharacters(in: .whitespacesAndNewlines),
              !trimmed.isEmpty,
              let first = trimmed.first else {
            return nil
        }
        return String(first).uppercased()
    }

    private static func normalizePath(_ raw: String?) -> String? {
        guard let trimmed = raw?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else {
            return nil
        }
        return trimmed
    }

    private func persistToDisk(data: Data, etag: String?, for key: String) {
        let (imgURL, etagURL) = diskPaths(for: key)
        try? fileManager.createDirectory(at: baseDirectory, withIntermediateDirectories: true)
        try? data.write(to: imgURL, options: [.atomic])
        if let etag, !etag.isEmpty {
            try? etag.write(to: etagURL, atomically: true, encoding: .utf8)
        } else {
            try? fileManager.removeItem(at: etagURL)
        }
    }

    private func persistETag(_ etag: String, for key: String) {
        let (_, etagURL) = diskPaths(for: key)
        try? fileManager.createDirectory(at: baseDirectory, withIntermediateDirectories: true)
        try? etag.write(to: etagURL, atomically: true, encoding: .utf8)
    }

    private func diskPaths(for key: String) -> (URL, URL) {
        let digest = SHA256.hash(data: Data(key.utf8)).map { String(format: "%02x", $0) }.joined()
        return (
            baseDirectory.appendingPathComponent("\(digest).img", isDirectory: false),
            baseDirectory.appendingPathComponent("\(digest).etag", isDirectory: false)
        )
    }
}

/// Reusable connector icon badge displaying the cached OAuth icon (`icon_url`) with a
/// `0.5pt hairlineSubtle` protective stroke and semantic fallback (uppercase initial or `link`).
public struct ConnectorIconBadge: View {
    public let iconURL: String?
    public let displayName: String?
    public let size: CGFloat
    public let cornerRadius: CGFloat
    public let client: FairyAPIClient?

    @ObservedObject private var cache = ConnectorIconCache.shared
    @Environment(\.colorScheme) private var colorScheme

    public init(
        iconURL: String?,
        displayName: String?,
        size: CGFloat,
        cornerRadius: CGFloat,
        client: FairyAPIClient? = nil
    ) {
        self.iconURL = iconURL
        self.displayName = displayName
        self.size = size
        self.cornerRadius = cornerRadius
        self.client = client
    }

    private var fallbackBackground: Color {
        colorScheme == .dark
            ? Color(red: 0x2A / 255.0, green: 0x2A / 255.0, blue: 0x2E / 255.0)
            : Color(red: 0xEF / 255.0, green: 0xEF / 255.0, blue: 0xF2 / 255.0)
    }

    public var body: some View {
        let _ = cache.revision
        let image = cache.cachedImage(for: iconURL)
        Group {
            if let image {
                Image(uiImage: image)
                    .resizable()
                    .interpolation(.high)
                    .scaledToFill()
                    .frame(width: size, height: size)
                    .clipShape(RoundedRectangle(cornerRadius: cornerRadius, style: .continuous))
            } else {
                ZStack {
                    RoundedRectangle(cornerRadius: cornerRadius, style: .continuous)
                        .fill(fallbackBackground)
                    if let initial = ConnectorIconCache.fallbackInitial(for: displayName) {
                        Text(initial)
                            .font(.system(size: size <= 20 ? 10.5 : (size <= 24 ? 11.5 : 15), weight: .semibold))
                            .foregroundStyle(MonochromeTokens.inkPrimary)
                    } else {
                        Image(systemName: "link")
                            .font(.system(size: size <= 20 ? 10 : (size <= 24 ? 11 : 16), weight: .medium))
                            .foregroundStyle(MonochromeTokens.inkSecondary)
                    }
                }
                .frame(width: size, height: size)
            }
        }
        .overlay(
            RoundedRectangle(cornerRadius: cornerRadius, style: .continuous)
                .stroke(MonochromeTokens.hairlineSubtle, lineWidth: 0.5)
        )
        .task(id: iconURL ?? "") {
            guard let iconURL, !iconURL.isEmpty, let client else { return }
            await cache.loadIcon(urlPath: iconURL, client: client)
        }
    }
}
