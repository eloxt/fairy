import FairyCore
import UIKit

/// Bounded LRU offscreen static image cache (max 256 entries, matching desktop `bot3DCacheMaxEntries`)
/// keyed by `FairyCore.BotAvatarStaticCacheKey` (including `restPose`) plus ring/canvas geometry.
/// Automatically clears on `UIApplication.didReceiveMemoryWarningNotification`.
@MainActor
public final class BotAvatarStaticCache {
    public static let shared = BotAvatarStaticCache()
    public static let maxEntries = 256

    public struct CacheKey: Hashable, Sendable {
        public let base: BotAvatarStaticCacheKey
        public let dipSizeX10: Int
        public let canvasDipX10: Int
        public let ringState: BotAvatarRingState

        public init(
            shape: BotAvatarShape,
            color: BotAvatarColorID,
            mode: BotAvatarColorMode,
            dipSize: CGFloat,
            canvasDip: CGFloat,
            displayScale: CGFloat,
            mood: BotAvatarMood,
            ringState: BotAvatarRingState,
            restPose: BotAvatarRestPose = .center
        ) {
            let pixelSize = max(1, Int((canvasDip * max(1.0, displayScale)).rounded()))
            self.base = BotAvatarStaticCacheKey(
                shape: shape,
                color: color,
                colorMode: mode,
                pixelSize: pixelSize,
                mood: mood,
                restPose: restPose
            )
            self.dipSizeX10 = Int((dipSize * 10.0).rounded())
            self.canvasDipX10 = Int((canvasDip * 10.0).rounded())
            self.ringState = ringState
        }
    }

    private let capacity: Int
    private var entries: [CacheKey: UIImage] = [:]
    private var lruOrder: [CacheKey] = []
    public private(set) var hitCount: Int = 0
    public private(set) var missCount: Int = 0
    nonisolated(unsafe) private var memoryWarningObserver: NSObjectProtocol?

    public init(capacity: Int = BotAvatarStaticCache.maxEntries) {
        self.capacity = max(1, capacity)
        memoryWarningObserver = NotificationCenter.default.addObserver(
            forName: UIApplication.didReceiveMemoryWarningNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor in
                self?.clearAll()
            }
        }
    }

    deinit {
        if let observer = memoryWarningObserver {
            NotificationCenter.default.removeObserver(observer)
        }
    }

    public var count: Int { entries.count }

    public func image(
        shape: BotAvatarShape,
        color: BotAvatarColorID,
        mode: BotAvatarColorMode,
        dipSize: CGFloat,
        canvasDip: CGFloat? = nil,
        displayScale: CGFloat,
        mood: BotAvatarMood = .idle,
        ringState: BotAvatarRingState = .none,
        restPose: BotAvatarRestPose = .center
    ) -> UIImage {
        let resolvedCanvas = max(dipSize, canvasDip ?? dipSize)
        let key = CacheKey(
            shape: shape,
            color: color,
            mode: mode,
            dipSize: dipSize,
            canvasDip: resolvedCanvas,
            displayScale: displayScale,
            mood: mood,
            ringState: ringState,
            restPose: restPose
        )

        if let cached = entries[key] {
            touch(key)
            hitCount += 1
            return cached
        }

        missCount += 1
        let pose = BotAvatarPose.staticPose(for: mood, restPose: restPose)
        let params = BotAvatarRenderParams(
            shape: shape,
            color: color,
            mode: mode,
            dipSize: dipSize,
            canvasDip: resolvedCanvas,
            pose: pose,
            ringState: ringState
        )
        let rendered = BotAvatarMetalRenderer.shared.renderOffscreenImage(params: params, displayScale: displayScale)
        insert(rendered, for: key)
        return rendered
    }

    public func clearAll() {
        entries.removeAll()
        lruOrder.removeAll()
    }

    public func resetCounters() {
        hitCount = 0
        missCount = 0
    }

    private func touch(_ key: CacheKey) {
        lruOrder.removeAll { $0 == key }
        lruOrder.append(key)
    }

    private func insert(_ image: UIImage, for key: CacheKey) {
        entries[key] = image
        touch(key)
        while lruOrder.count > capacity {
            let oldest = lruOrder.removeFirst()
            entries.removeValue(forKey: oldest)
        }
    }
}
