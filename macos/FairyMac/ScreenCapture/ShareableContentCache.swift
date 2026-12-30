import CoreGraphics
import Foundation
import ScreenCaptureKit

/// Value descriptor for a shareable display, enabling deterministic testing without
/// instantiating private `SCDisplay` objects.
public struct ShareableDisplayInfo: Sendable, Equatable {
    public let displayID: CGDirectDisplayID
    public let frame: CGRect
    public let width: Int
    public let height: Int

    public init(displayID: CGDirectDisplayID, frame: CGRect, width: Int, height: Int) {
        self.displayID = displayID
        self.frame = frame
        self.width = width
        self.height = height
    }

    public init(display: SCDisplay) {
        self.displayID = display.displayID
        self.frame = display.frame
        self.width = display.width
        self.height = display.height
    }
}

/// Value descriptor for a shareable window.
public struct ShareableWindowInfo: Sendable, Equatable {
    public let windowID: CGWindowID
    public let frame: CGRect
    public let title: String?
    public let owningApplicationBundleID: String?
    public let isOnScreen: Bool

    public init(
        windowID: CGWindowID,
        frame: CGRect,
        title: String? = nil,
        owningApplicationBundleID: String? = nil,
        isOnScreen: Bool = true
    ) {
        self.windowID = windowID
        self.frame = frame
        self.title = title
        self.owningApplicationBundleID = owningApplicationBundleID
        self.isOnScreen = isOnScreen
    }

    public init(window: SCWindow) {
        self.windowID = window.windowID
        self.frame = window.frame
        self.title = window.title
        self.owningApplicationBundleID = window.owningApplication?.bundleIdentifier
        self.isOnScreen = window.isOnScreen
    }
}

/// Immutable snapshot returned by `ShareableContentCache`.
public struct ShareableContentSnapshot: @unchecked Sendable {
    public let displays: [ShareableDisplayInfo]
    public let windows: [ShareableWindowInfo]
    public let rawContent: SCShareableContent?

    public init(
        displays: [ShareableDisplayInfo],
        windows: [ShareableWindowInfo],
        rawContent: SCShareableContent? = nil
    ) {
        self.displays = displays
        self.windows = windows
        self.rawContent = rawContent
    }

    public init(content: SCShareableContent) {
        self.displays = content.displays.map(ShareableDisplayInfo.init(display:))
        self.windows = content.windows.map(ShareableWindowInfo.init(window:))
        self.rawContent = content
    }

    public func scDisplay(for id: CGDirectDisplayID) -> SCDisplay? {
        rawContent?.displays.first(where: { $0.displayID == id })
    }

    public func scWindow(for id: CGWindowID) -> SCWindow? {
        rawContent?.windows.first(where: { $0.windowID == id })
    }
}

/// Actor caching `SCShareableContent` enumerations with Single-Flight coalescing,
/// separate display/window TTLs, failure invalidation, and display-frame movement checks.
public actor ShareableContentCache {
    public static let shared = ShareableContentCache()
    public static let defaultDisplayTTL: TimeInterval = 30.0
    public static let defaultWindowTTL: TimeInterval = 2.0

    public let displayTTL: TimeInterval
    public let windowTTL: TimeInterval

    private let now: @Sendable () -> TimeInterval
    private let displayBoundsProvider: @Sendable (CGDirectDisplayID) -> CGRect
    private let provider: @Sendable () async throws -> ShareableContentSnapshot

    private var cachedSnapshot: ShareableContentSnapshot?
    private var fetchedAt: TimeInterval?
    private var inFlight: Task<ShareableContentSnapshot, Error>?
    private var settledDisplayBounds: [CGDirectDisplayID: CGRect] = [:]

    public private(set) var lastSuccessAt: TimeInterval?

    public init(
        displayTTL: TimeInterval = ShareableContentCache.defaultDisplayTTL,
        windowTTL: TimeInterval = ShareableContentCache.defaultWindowTTL,
        watch: SCKWatch = .shared,
        now: @escaping @Sendable () -> TimeInterval = SCKWatch.monotonicNow,
        displayBoundsProvider: @escaping @Sendable (CGDirectDisplayID) -> CGRect = { CGDisplayBounds($0) },
        provider: (@Sendable () async throws -> ShareableContentSnapshot)? = nil
    ) {
        self.displayTTL = max(0, displayTTL)
        self.windowTTL = max(0, windowTTL)
        self.now = now
        self.displayBoundsProvider = displayBoundsProvider
        if let provider {
            self.provider = provider
        } else {
            self.provider = {
                try await watch.withTimeoutCircuitBreaker(label: "enumerate_shareable_content") {
                    let content = try await SCShareableContent.current
                    return ShareableContentSnapshot(content: content)
                }
            }
        }
    }

    /// Drops the cached snapshot so the next request enumerates fresh state.
    public func invalidate() {
        cachedSnapshot = nil
        fetchedAt = nil
    }

    /// Returns a snapshot no older than `maxAge`, coalescing concurrent misses onto a
    /// single in-flight fetch (Single-Flight).
    public func freshSnapshot(maxAge: TimeInterval) async throws -> ShareableContentSnapshot {
        let current = now()
        if let cached = cachedSnapshot, let fetchedAt, current - fetchedAt < maxAge {
            return cached
        }
        if let existing = inFlight {
            return try await existing.value
        }

        let fetch = provider
        let task = Task<ShareableContentSnapshot, Error> {
            try await fetch()
        }
        inFlight = task

        do {
            let result = try await task.value
            if inFlight == task {
                inFlight = nil
            }
            cachedSnapshot = result
            let completedAt = now()
            fetchedAt = completedAt
            lastSuccessAt = completedAt
            return result
        } catch {
            if inFlight == task {
                inFlight = nil
            }
            invalidate()
            throw error
        }
    }

    /// Resolves a shareable display using `displayTTL`, invalidating and re-enumerating
    /// once when the display is missing or its `CGDisplayBounds` frame has moved.
    public func display(
        id: CGDirectDisplayID?
    ) async throws -> (display: ShareableDisplayInfo, snapshot: ShareableContentSnapshot) {
        func pick(from snap: ShareableContentSnapshot) -> ShareableDisplayInfo? {
            if let id {
                return snap.displays.first(where: { $0.displayID == id })
            }
            return snap.displays.first
        }

        let initial = try await freshSnapshot(maxAge: displayTTL)
        if let candidate = pick(from: initial), !hasMoved(candidate) {
            return (candidate, initial)
        }

        invalidate()
        let refreshed = try await freshSnapshot(maxAge: displayTTL)
        if let resolved = pick(from: refreshed) ?? refreshed.displays.first {
            settle(resolved)
            return (resolved, refreshed)
        }
        throw ScreenCaptureError.noShareableDisplay
    }

    /// Resolves a shareable window using `windowTTL`, re-enumerating once on a cache miss.
    public func window(
        id: CGWindowID
    ) async throws -> (window: ShareableWindowInfo, snapshot: ShareableContentSnapshot)? {
        let initial = try await freshSnapshot(maxAge: windowTTL)
        if let found = initial.windows.first(where: { $0.windowID == id }) {
            return (found, initial)
        }

        invalidate()
        let refreshed = try await freshSnapshot(maxAge: windowTTL)
        if let found = refreshed.windows.first(where: { $0.windowID == id }) {
            return (found, refreshed)
        }
        return nil
    }

    private func hasMoved(_ display: ShareableDisplayInfo) -> Bool {
        let liveBounds = displayBoundsProvider(display.displayID)
        guard !liveBounds.isEmpty else { return false }
        if liveBounds == display.frame {
            settledDisplayBounds.removeValue(forKey: display.displayID)
            return false
        }
        return settledDisplayBounds[display.displayID] != liveBounds
    }

    private func settle(_ display: ShareableDisplayInfo) {
        let liveBounds = displayBoundsProvider(display.displayID)
        if liveBounds != display.frame {
            settledDisplayBounds[display.displayID] = liveBounds
        } else {
            settledDisplayBounds.removeValue(forKey: display.displayID)
        }
    }
}
