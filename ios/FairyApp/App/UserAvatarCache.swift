import CryptoKit
import FairyCore
import Foundation
import UIKit

/// Thread-safe memory + disk cache for the signed-in user's avatar (`GET /v1/me/avatar`)
/// with ETag/304 conditional requests and instant UI propagation across `BotDrawerView` and `SettingsSheet`.
@MainActor
public final class UserAvatarCache: ObservableObject {
    public static let shared = UserAvatarCache()

    @Published public private(set) var image: UIImage?
    @Published public private(set) var revision: UInt64 = 0

    private let baseDirectory: URL
    private let fileManager: FileManager
    private var cachedUserID: String?
    private var cachedETag: String?
    private var cachedAvatarUpdatedAt: Date?
    private var inFlightTask: Task<UIImage?, Never>?

    public init(baseDirectory: URL? = nil, fileManager: FileManager = .default) {
        self.fileManager = fileManager
        if let baseDirectory {
            self.baseDirectory = baseDirectory
        } else {
            let caches = fileManager.urls(for: .cachesDirectory, in: .userDomainMask).first!
            self.baseDirectory = caches.appendingPathComponent("FairyUserAvatarCache", isDirectory: true)
        }
        try? fileManager.createDirectory(at: self.baseDirectory, withIntermediateDirectories: true)
    }

    public func loadIfNeeded(user: UserDTO?, client: FairyAPIClient?) async {
        guard let user else {
            clearAll()
            return
        }
        guard let avatarURL = user.avatarURL, !avatarURL.isEmpty else {
            if cachedUserID == user.id {
                clearInMemoryAndDisk(for: user.id)
            } else {
                image = nil
                cachedUserID = user.id
                cachedETag = nil
                cachedAvatarUpdatedAt = nil
                revision &+= 1
            }
            return
        }

        if cachedUserID != user.id {
            image = nil
            cachedETag = nil
            cachedAvatarUpdatedAt = nil
            cachedUserID = user.id
            hydrateFromDisk(userID: user.id)
        }

        if image != nil,
           let cachedUpdated = cachedAvatarUpdatedAt,
           let incomingUpdated = user.avatarUpdatedAt,
           cachedUpdated == incomingUpdated {
            return
        }

        guard let client else { return }
        if let existing = inFlightTask {
            _ = await existing.value
            return
        }

        let etag = cachedETag
        let userID = user.id
        let expectedUpdatedAt = user.avatarUpdatedAt
        let task = Task<UIImage?, Never> { @MainActor [weak self] in
            guard let self else { return nil }
            defer { self.inFlightTask = nil }
            do {
                let result = try await client.getMyAvatar(ifNoneMatch: etag)
                guard self.cachedUserID == userID else { return nil }
                if result.statusCode == 304 {
                    self.cachedAvatarUpdatedAt = expectedUpdatedAt
                    if let newETag = result.etag, !newETag.isEmpty {
                        self.cachedETag = newETag
                        self.persistETag(newETag, userID: userID)
                    }
                    return self.image
                }
                if !result.data.isEmpty, let decoded = UIImage(data: result.data) {
                    self.image = decoded
                    self.cachedETag = result.etag
                    self.cachedAvatarUpdatedAt = expectedUpdatedAt
                    self.persistToDisk(data: result.data, etag: result.etag, userID: userID)
                    self.revision &+= 1
                    return decoded
                }
            } catch {
                // Keep any disk-hydrated fallback image on transient network error.
            }
            return self.image
        }
        inFlightTask = task
        _ = await task.value
    }

    /// Immediately updates the cached avatar after `PUT /v1/me/avatar` succeeds so both
    /// `SettingsSheet` and `BotDrawerView` reflect the new image on the same frame.
    public func storeUploadedAvatar(_ data: Data, for userID: String, updatedAt: Date? = Date()) {
        guard let decoded = UIImage(data: data) else { return }
        cachedUserID = userID
        image = decoded
        cachedETag = nil
        cachedAvatarUpdatedAt = updatedAt
        persistToDisk(data: data, etag: nil, userID: userID)
        revision &+= 1
    }

    public func removeAvatar(for userID: String) {
        clearInMemoryAndDisk(for: userID)
    }

    public func clearAll() {
        inFlightTask?.cancel()
        inFlightTask = nil
        cachedUserID = nil
        cachedETag = nil
        cachedAvatarUpdatedAt = nil
        image = nil
        revision &+= 1
        try? fileManager.removeItem(at: baseDirectory)
        try? fileManager.createDirectory(at: baseDirectory, withIntermediateDirectories: true)
    }

    // MARK: - Disk Helpers

    private func clearInMemoryAndDisk(for userID: String) {
        image = nil
        cachedETag = nil
        cachedAvatarUpdatedAt = nil
        let (imgURL, etagURL) = diskPaths(for: userID)
        try? fileManager.removeItem(at: imgURL)
        try? fileManager.removeItem(at: etagURL)
        revision &+= 1
    }

    private func hydrateFromDisk(userID: String) {
        let (imgURL, etagURL) = diskPaths(for: userID)
        if let data = try? Data(contentsOf: imgURL), let decoded = UIImage(data: data) {
            image = decoded
            revision &+= 1
        }
        if let etag = try? String(contentsOf: etagURL, encoding: .utf8) {
            let trimmed = etag.trimmingCharacters(in: .whitespacesAndNewlines)
            cachedETag = trimmed.isEmpty ? nil : trimmed
        }
    }

    private func persistToDisk(data: Data, etag: String?, userID: String) {
        let (imgURL, etagURL) = diskPaths(for: userID)
        try? fileManager.createDirectory(at: baseDirectory, withIntermediateDirectories: true)
        try? data.write(to: imgURL, options: [.atomic])
        if let etag, !etag.isEmpty {
            try? etag.write(to: etagURL, atomically: true, encoding: .utf8)
        } else {
            try? fileManager.removeItem(at: etagURL)
        }
    }

    private func persistETag(_ etag: String, userID: String) {
        let (_, etagURL) = diskPaths(for: userID)
        try? fileManager.createDirectory(at: baseDirectory, withIntermediateDirectories: true)
        try? etag.write(to: etagURL, atomically: true, encoding: .utf8)
    }

    private func diskPaths(for userID: String) -> (URL, URL) {
        let digest = SHA256.hash(data: Data(userID.utf8)).map { String(format: "%02x", $0) }.joined()
        return (
            baseDirectory.appendingPathComponent("\(digest).img", isDirectory: false),
            baseDirectory.appendingPathComponent("\(digest).etag", isDirectory: false)
        )
    }
}
