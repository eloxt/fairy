import AppKit
import FairyCore
import Foundation
import Observation

/// Lightweight `@MainActor @Observable` cache for the signed-in user's profile avatar
/// (`GET /v1/me/avatar` with ETag support) shared by Sidebar and Account Settings.
@MainActor
@Observable
public final class UserAvatarStore {
    public private(set) var avatarImage: NSImage?
    private var cachedETag: String?
    private var loadedUserID: String?
    private var loadedAvatarStamp: Date?

    public init() {}

    public func clear() {
        avatarImage = nil
        cachedETag = nil
        loadedUserID = nil
        loadedAvatarStamp = nil
    }

    public func setUploadedImage(_ image: NSImage?, userID: String?, updatedAt: Date?) {
        avatarImage = image
        cachedETag = nil
        loadedUserID = userID
        loadedAvatarStamp = updatedAt
    }

    public func refreshIfNeeded(session: AppSessionController, force: Bool = false) async {
        guard let user = session.currentUser else {
            clear()
            return
        }
        guard let avatarURL = user.avatarURL, !avatarURL.isEmpty else {
            clear()
            return
        }
        if !force,
           loadedUserID == user.id,
           loadedAvatarStamp == user.avatarUpdatedAt,
           avatarImage != nil {
            return
        }
        guard let client = try? session.activeAPIClient() else { return }
        do {
            let payload = try await client.getMyAvatar(ifNoneMatch: force ? nil : cachedETag)
            if payload.statusCode == 304 {
                loadedUserID = user.id
                loadedAvatarStamp = user.avatarUpdatedAt
                return
            }
            if !payload.data.isEmpty, let img = NSImage(data: payload.data) {
                avatarImage = img
                cachedETag = payload.etag
                loadedUserID = user.id
                loadedAvatarStamp = user.avatarUpdatedAt
            }
        } catch {
            // Keep existing avatar or fallback initial circle on transient failure.
        }
    }
}
